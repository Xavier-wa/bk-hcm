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

func (p *PluginPool) pickReuseLocked(configKey string) *pluginProcess {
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

func (p *PluginPool) pickPreparingLocked(now time.Time, configKey string) *pluginProcess {
	var best *pluginProcess
	for _, proc := range p.procs {
		if proc.prep == nil || !now.Before(proc.prep.deadline) || proc.prep.providerConfigKey != configKey {
			continue
		}
		if best == nil || proc.id < best.id {
			best = proc
		}
	}
	return best
}

func (p *PluginPool) pickIdleLocked(insKey string) *pluginProcess {
	var best *pluginProcess
	for _, proc := range p.procs {
		if !proc.idle() || (proc.providerInsKey != insKey && !proc.unbound()) {
			continue
		}
		if best == nil || betterIdle(proc, best) {
			best = proc
		}
	}
	return best
}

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

func compareIdle(a, b *pluginProcess) int {
	return cmp.Or(a.idleSince.Compare(b.idleSince), cmp.Compare(a.id, b.id))
}

func (p *PluginPool) newLeaseLocked(proc *pluginProcess) *Lease {
	proc.inflight++
	return &Lease{pool: p, procID: proc.id, exec: proc.exec, acquiredAt: p.now()}
}

func (p *PluginPool) triggerDrainLocked(insKey string) {
	proc := p.pickDrainLocked(insKey)
	if proc != nil {
		proc.draining = true
		logs.Infof("plugin %s process %d starts draining, identity: %s, inflight: %d", p.pluginName, proc.id,
			proc.providerInsID, proc.inflight)
	}
	metrics.IncPluginPoolDrain(p.pluginName)
}

func (p *PluginPool) pickDrainLocked(insKey string) *pluginProcess {
	draining := 0
	var target *pluginProcess
	for _, proc := range p.procs {
		if proc.draining {
			draining++
			continue
		}
		if proc.state != stateRunning || proc.inflight == 0 || proc.providerInsKey != insKey {
			continue
		}
		if target == nil || betterDrain(proc, target) {
			target = proc
		}
	}

	if draining >= p.cfg.drainLimit() {
		return nil
	}
	return target
}

func betterDrain(a, b *pluginProcess) bool {
	if a.inflight != b.inflight {
		return a.inflight < b.inflight
	}
	return a.id < b.id
}
