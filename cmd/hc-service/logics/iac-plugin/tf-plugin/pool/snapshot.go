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

	cvt "hcm/pkg/tools/converter"
)

const snapshotRefreshInterval = time.Second

// PoolSnapshot 是单个插件进程池的只读路由快照，不包含原始配置或凭据。
type PoolSnapshot struct {
	// IdleProcess 未占槽数加上可认领的未绑定进程数。
	IdleProcess int `json:"idle_process"`
	// IdleInstances 存在可重配空闲进程的绑定实例 key 列表（已去重）。
	IdleInstances []string `json:"idle_instances,omitempty"`
	// Identities 可复用或未过期准备中的有效配置 key 到最高 inflight 的映射（准备中计 0）。
	Identities map[string]int `json:"identities,omitempty"`
	// Drainable 表示当前是否满足 P5 腾位资格。
	Drainable bool `json:"drainable"`
}

func (p *PluginPool) snapshotLoop() {
	defer p.wg.Done()

	ticker := time.NewTicker(snapshotRefreshInterval)
	defer ticker.Stop()

	for {
		select {
		case <-p.ctx.Done():
			return
		case <-ticker.C:
			p.refreshSnapshot()
		}
	}
}

func (p *PluginPool) refreshSnapshot() {
	p.poolLock.Lock()
	s := p.buildSnapshotLocked(p.now())
	p.poolLock.Unlock()

	p.snapshot.Store(&s)
}

func (p *PluginPool) buildSnapshotLocked(now time.Time) PoolSnapshot {
	if p.closed {
		return PoolSnapshot{}
	}

	s := PoolSnapshot{
		IdleProcess: max(0, p.cfg.MaxProcesses-len(p.procs)),
		Identities:  make(map[string]int),
	}
	idleInstances := make(map[string]struct{})

	for _, proc := range p.procs {
		if proc.unbound() {
			s.IdleProcess++
		}
		if proc.idle() && proc.provInsKey != "" {
			idleInstances[proc.provInsKey] = struct{}{}
		}
		switch {
		case proc.provCfgKey != "" && proc.Reusable(proc.provCfgKey, p.cfg.MaxLeasesPerProcess):
			s.Identities[proc.provCfgKey] = max(s.Identities[proc.provCfgKey], proc.inflight)
		case proc.prep != nil && proc.prep.provCfgKey != "" && now.Before(proc.prep.deadline):
			s.Identities[proc.prep.provCfgKey] = max(s.Identities[proc.prep.provCfgKey], 0)
		}
	}

	if len(idleInstances) > 0 {
		s.IdleInstances = cvt.MapKeyToSlice(idleInstances)
		slices.Sort(s.IdleInstances)
	}
	if len(s.Identities) == 0 {
		s.Identities = nil
	}

	s.Drainable = p.pickDrain(now) != nil
	return s
}
