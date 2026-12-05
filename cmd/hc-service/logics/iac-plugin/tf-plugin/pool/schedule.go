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
	"cmp"
	"time"

	"hcm/pkg/logs"
	"hcm/pkg/metrics"
)

// 本文件的 pick* 方法只读进程表，不自行加锁；调用方必须持有 poolLock。

// pickReuse 优先复用在途请求最多且未满的进程，避免请求分散到多个进程。
func (p *PluginPool) pickReuse(configKey string) *pluginProcess {
	var best *pluginProcess
	for _, proc := range p.procs {
		if !proc.Reusable(configKey, p.cfg.MaxLeasesPerProcess) {
			continue
		}
		if best == nil || betterReuse(proc, best) {
			best = proc
		}
	}
	return best
}

func betterReuse(a, b *pluginProcess) bool {
	if a.inflight != b.inflight {
		return a.inflight > b.inflight
	}
	return a.id < b.id
}

// pickReusePreparing 选择同配置的正在准备的进程，不比较绑定实例。
func (p *PluginPool) pickReusePreparing(now time.Time, configKey string) *pluginProcess {
	var best *pluginProcess
	for _, proc := range p.procs {
		prep := proc.prep
		if prep == nil || prep.providerConfigKey != configKey || !now.Before(prep.deadline) {
			continue
		}
		if best == nil || proc.id < best.id {
			best = proc
		}
	}
	return best
}

// pickConfigCandidate 依次选择同实例空闲、未绑定空闲、未绑定正在启动的进程。
func (p *PluginPool) pickConfigCandidate(insKey string) *pluginProcess {
	var ready, starting *pluginProcess
	for _, proc := range p.procs {
		if proc.state == stateStarting && proc.unbound() {
			if starting == nil || proc.id < starting.id {
				starting = proc
			}
			continue
		}
		if !proc.idle() || (proc.providerInsKey != insKey && !proc.unbound()) {
			continue
		}
		if ready == nil || betterIdle(proc, ready) {
			ready = proc
		}
	}
	if ready != nil {
		return ready
	}
	return starting
}

// betterIdle 优先选已绑定的候选；其他实例已在选候选时排除。
func betterIdle(a, b *pluginProcess) bool {
	aBound := a.providerInsKey != ""
	bBound := b.providerInsKey != ""
	if aBound && !bBound {
		return true
	}
	if !aBound && bBound {
		return false
	}
	return compareIdle(a, b) < 0
}

// compareIdle sorts by longest idle time, then by lowest process ID.
func compareIdle(a, b *pluginProcess) int {
	if order := a.idleSince.Compare(b.idleSince); order != 0 {
		return order
	}
	return cmp.Compare(a.id, b.id)
}

// pickReplace 选择满足最小驻留时长、空闲最久的其他实例进程。
func (p *PluginPool) pickReplace(now time.Time, insKey string) *pluginProcess {
	var best *pluginProcess
	for _, proc := range p.procs {
		if !proc.idle() || proc.providerInsKey == "" || proc.providerInsKey == insKey {
			continue
		}
		if now.Sub(proc.createdAt) < p.cfg.MinProcessAge {
			continue
		}
		if best == nil || compareIdle(proc, best) < 0 {
			best = proc
		}
	}
	return best
}

func (p *PluginPool) newLeaseLocked(proc *pluginProcess) *Lease {
	proc.inflight++
	return &Lease{pool: p, procID: proc.id, exec: proc.exec, acquiredAt: p.now()}
}

// triggerDrainLocked 标记腾位模式：在途归零后，同实例只清配置，跨实例关闭并重建。
func (p *PluginPool) triggerDrainLocked(insKey string) {
	proc := p.pickDrain(p.now())
	if proc != nil {
		if proc.providerInsKey == insKey {
			proc.drain = drainUnbind
		} else {
			proc.drain = drainRebuild
		}
		logs.Infof("plugin %s process %d starts draining, identity: %s, inflight: %d", p.pluginName, proc.id,
			proc.providerInsID, proc.inflight)
	}
	metrics.IncPluginPoolDrain(p.pluginName)
}

// pickDrain 优先选在途最少的进程；正在关闭的腾位进程仍占名额。
func (p *PluginPool) pickDrain(now time.Time) *pluginProcess {
	remaining := p.cfg.drainLimit(len(p.procs))
	if remaining == 0 {
		return nil
	}

	var best *pluginProcess
	for _, proc := range p.procs {
		if proc.drain != drainNone {
			remaining--
			if remaining == 0 {
				return nil
			}
			continue
		}
		if proc.state != stateRunning || proc.inflight == 0 || now.Sub(proc.createdAt) < p.cfg.MinProcessAge {
			continue
		}
		if best == nil || betterDrain(proc, best) {
			best = proc
		}
	}
	return best
}

func betterDrain(a, b *pluginProcess) bool {
	if a.inflight != b.inflight {
		return a.inflight < b.inflight
	}
	return a.id < b.id
}
