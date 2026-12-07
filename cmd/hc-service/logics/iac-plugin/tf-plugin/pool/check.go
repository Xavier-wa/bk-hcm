/*
 * TencentBlueKing is pleased to support the open source community by making
 * 蓝鲸智云 - 混合云管理平台 (BlueKing - Hybrid Cloud Management System) available.
 * Copyright (C) 2022 THL A29 Limited,
 * a Tencent company. All rights reserved.
 * Licensed under the MIT License (the "License");
 * you may not use this file except in compliance with the License.
 * You may obtain a copy of the License at http://opensource.org/licenses/MIT
 * Unless required by applicable law or agreed to in writing,
 * software distributed under the License is distributed on
 * an "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND,
 * either express or implied. See the License for the
 * specific language governing permissions and limitations under the License.
 *
 * We undertake not to change the open source license (MIT license) applicable
 *
 * to the current version of the project delivered to anyone in the future.
 */

package pool

import (
	"slices"
	"time"

	"hcm/pkg/logs"
)

const rotationJitterPercent = 15

func (p *PluginPool) checkLoop() {
	defer p.wg.Done()

	ticker := time.NewTicker(p.cfg.PoolCheckInterval)
	defer ticker.Stop()

	p.checkOnce()
	for {
		select {
		case <-p.ctx.Done():
			return
		case <-ticker.C:
			p.checkOnce()
		}
	}
}

// checkOnce 一轮巡检，锁外检查退出与探活，锁内按顺序执行 5 个巡检任务。
func (p *PluginPool) checkOnce() {
	exited, unhealthy := p.probeProcesses()

	p.poolLock.Lock()
	defer p.poolLock.Unlock()

	if p.closed {
		return
	}

	now := p.now()
	p.cleanExitedLocked(exited)
	p.closeUnhealthyLocked(unhealthy)
	p.rotateExpiredLocked(now)
	p.recycleIdleLocked(now)
	p.ensureMinUnboundLocked()
}

func (p *PluginPool) probeProcesses() (exited, unhealthy []*pluginProcess) {
	var running []*pluginProcess
	p.poolLock.Lock()
	if !p.closed {
		for _, proc := range p.procs {
			if proc.manager == nil {
				continue
			}
			if proc.exited() {
				exited = append(exited, proc)
				continue
			}
			if proc.state == stateRunning {
				running = append(running, proc)
			}
		}
	}
	p.poolLock.Unlock()

	for _, proc := range running {
		if p.ctx.Err() != nil {
			return nil, nil
		}
		if proc.exited() {
			exited = append(exited, proc)
			continue
		}
		if err := proc.manager.CheckHealth(); err != nil {
			logs.Warnf("check plugin %s process %d health failed, err: %v", p.pluginName, proc.id, err)
			unhealthy = append(unhealthy, proc)
		}
	}
	return exited, unhealthy
}

func (p *PluginPool) cleanExitedLocked(exited []*pluginProcess) {
	for _, proc := range exited {
		if p.finishClosedLocked(proc) {
			logs.Warnf("plugin %s process %d exited in state %s", p.pluginName, proc.id, proc.state)
			if proc.state != stateClosing && proc.manager != nil {
				p.wg.Add(1)
				go p.closeExited(proc)
			}
		}
	}
}

func (p *PluginPool) closeExited(proc *pluginProcess) {
	defer p.wg.Done()

	if err := proc.manager.Close(); err != nil {
		logs.Warnf("close exited plugin %s process %d failed, err: %v", p.pluginName, proc.id, err)
	}
}

func (p *PluginPool) closeUnhealthyLocked(unhealthy []*pluginProcess) {
	for _, proc := range unhealthy {
		if p.procs[proc.id] == proc && proc.state == stateRunning {
			p.closeProcessLocked(proc)
		}
	}
}

// rotateExpiredLocked 轮转超龄的已绑定进程：空闲直接关闭，忙碌标记为 drainRebuild。
func (p *PluginPool) rotateExpiredLocked(now time.Time) {
	for _, proc := range p.procs {
		if proc.state != stateRunning || proc.provInsKey == "" || proc.drain != drainNone {
			continue
		}
		maxAge := p.maxProcessAge(proc.id)
		if maxAge <= 0 || now.Sub(proc.createdAt) < maxAge {
			continue
		}
		if proc.inflight == 0 {
			logs.Infof("plugin %s process %d reached max age, closing idle process for instance %s",
				p.pluginName, proc.id, proc.providerInsID)
			p.closeProcessLocked(proc)
			continue
		}
		proc.drain = drainRebuild
		logs.Infof("plugin %s process %d reached max age, draining busy process for instance %s, inflight: %d",
			p.pluginName, proc.id, proc.providerInsID, proc.inflight)
	}
}

func (p *PluginPool) maxProcessAge(procID uint64) time.Duration {
	if p.cfg.MaxProcessAge <= 0 {
		return 0
	}
	// 按进程 ID 映射到 [-15%, +15%]，避免同批创建的进程同时轮转。
	offset := int64(procID%(rotationJitterPercent*2+1)) - rotationJitterPercent
	return p.cfg.MaxProcessAge + time.Duration(float64(p.cfg.MaxProcessAge)*float64(offset)/100)
}

// recycleIdleLocked 回收超时空闲进程，保留未绑定保底数。
func (p *PluginPool) recycleIdleLocked(now time.Time) {
	unbound := 0
	var expired []*pluginProcess
	for _, proc := range p.procs {
		if proc.unbound() {
			unbound++
		}
		if proc.idle() && now.Sub(proc.idleSince) >= p.cfg.IdleReclaimTimeout {
			expired = append(expired, proc)
		}
	}

	slices.SortFunc(expired, compareIdle)
	for _, proc := range expired {
		if proc.unbound() {
			if unbound <= p.cfg.MinUnbindProcesses {
				continue
			}
			unbound--
		}
		p.closeProcessLocked(proc)
	}
}

// ensureMinUnboundLocked 补齐未绑定保底进程数，不超过容量上限。
func (p *PluginPool) ensureMinUnboundLocked() {
	unbound := 0
	for _, proc := range p.procs {
		if proc.unbound() {
			unbound++
		}
	}

	n := min(p.cfg.MinUnbindProcesses-unbound, p.cfg.MaxProcesses-len(p.procs))
	for i := 0; i < n; i++ {
		p.startCreateLocked(nil)
	}
}
