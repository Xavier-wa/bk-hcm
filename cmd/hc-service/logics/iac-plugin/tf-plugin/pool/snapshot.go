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
	"encoding/json"
	"maps"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	coreplugin "hcm/pkg/api/core/plugin"
	cvt "hcm/pkg/tools/converter"
)

// Snapshot returns the current read-only routing snapshot of this plugin pool.
func (p *PluginPool) Snapshot() coreplugin.PoolSnapshot {
	p.poolLock.Lock()
	defer p.poolLock.Unlock()
	return p.buildSnapshotLocked(p.now())
}

func (p *PluginPool) buildSnapshotLocked(now time.Time) coreplugin.PoolSnapshot {
	if p.closed {
		return coreplugin.PoolSnapshot{}
	}

	s := coreplugin.PoolSnapshot{
		IdleProcess: max(0, p.cfg.MaxProcesses-len(p.procs)),
		Identities:  make(map[string]int),
	}
	idleInstances := make(map[string]struct{})

	for _, proc := range p.procs {
		s.Inflight += proc.inflight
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

func poolSnapshotEqual(a, b coreplugin.PoolSnapshot) bool {
	return a.IdleProcess == b.IdleProcess &&
		a.Drainable == b.Drainable &&
		a.Inflight == b.Inflight &&
		slices.Equal(a.IdleInstances, b.IdleInstances) &&
		maps.Equal(a.Identities, b.Identities)
}

type encodedSnapshot struct {
	seq  int64
	data []byte
}

// snapshotManager 维护副本级池快照的缓存与单调递增序号。
type snapshotManager struct {
	uid string
	url string

	mu        sync.Mutex
	seq       int64
	lastPools map[string]coreplugin.PoolSnapshot
	cache     atomic.Pointer[encodedSnapshot]
}

func newSnapshotManager(uid, url string) (*snapshotManager, error) {
	m := &snapshotManager{
		uid: uid,
		url: url,
		seq: time.Now().UnixNano(),
	}
	if _, _, err := m.rebuild(nil); err != nil {
		return nil, err
	}
	return m, nil
}

func (m *snapshotManager) get() (int64, []byte) {
	s := m.cache.Load()
	return s.seq, s.data
}

// rebuild 汇总各池快照并按需更新缓存。仅当内容相比上次实际变化（或首次初始化）时才递增 seq 并重新编码。
func (m *snapshotManager) rebuild(poolSnaps map[string]coreplugin.PoolSnapshot) (int64, []byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if cur := m.cache.Load(); cur != nil && maps.EqualFunc(m.lastPools, poolSnaps, poolSnapshotEqual) {
		return cur.seq, cur.data, nil
	}

	snap := coreplugin.ReplicaSnapshot{
		UID:   m.uid,
		URL:   m.url,
		Pools: make(map[string]coreplugin.PoolSnapshot, len(poolSnaps)),
	}
	for name, ps := range poolSnaps {
		snap.TotalRequests += ps.Inflight
		snap.Pools[name] = ps
	}

	m.seq++
	snap.Seq = m.seq
	data, err := json.Marshal(snap)
	if err != nil {
		return 0, nil, err
	}
	m.lastPools = snap.Pools
	m.cache.Store(&encodedSnapshot{seq: snap.Seq, data: data})
	return snap.Seq, data, nil
}
