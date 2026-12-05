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
	"fmt"
	"slices"
	"time"

	"hcm/pkg/logs"
)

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

// checkOnce 一轮巡检：
//  1. 锁外检查进程是否退出、连接是否可用；
//  2. 删除已退出的进程（准备中的以"未执行"结束这次准备），关闭连接不可用的 running 进程；
//  3. 对齐保底进程数并回收超时空闲进程。
func (p *PluginPool) checkOnce() {
	procs := p.processesWithManager()

	var exited, unhealthy []*pluginProcess
	for _, proc := range procs {
		if proc.manager.Exited() {
			exited = append(exited, proc)
			continue
		}
		if err := proc.manager.CheckHealth(); err != nil {
			logs.Warnf("check plugin %s process %d health failed, err: %v", p.pluginName, proc.id, err)
			unhealthy = append(unhealthy, proc)
		}
	}

	p.poolLock.Lock()
	defer p.poolLock.Unlock()

	if p.closed {
		return
	}

	for _, proc := range exited {
		if p.procs[proc.id] != proc {
			continue
		}
		logs.Warnf("plugin %s process %d exited in state %s", p.pluginName, proc.id, proc.state)
		delete(p.procs, proc.id)
		p.finishPrepareLocked(proc, fmt.Errorf("%w: plugin %s process exited while preparing", ErrPoolBusy,
			p.pluginName))
	}
	for _, proc := range unhealthy {
		if p.procs[proc.id] == proc && proc.state == stateRunning {
			p.closeProcessLocked(proc)
		}
	}

	p.recycleIdleLocked(p.now())
}

func (p *PluginPool) processesWithManager() []*pluginProcess {
	p.poolLock.Lock()
	defer p.poolLock.Unlock()

	if p.closed {
		return nil
	}

	procs := make([]*pluginProcess, 0, len(p.procs))
	for _, proc := range p.procs {
		if proc.manager != nil {
			procs = append(procs, proc)
		}
	}
	return procs
}

// recycleIdleLocked 回收超时空闲进程，并为尚未被认领的进程保底。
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

	n := min(p.cfg.MinUnbindProcesses-unbound, p.cfg.MaxProcesses-len(p.procs))
	for i := 0; i < n; i++ {
		p.startCreateLocked(nil)
	}
}
