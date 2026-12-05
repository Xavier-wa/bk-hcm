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
	"testing"
	"time"

	"hcm/pkg/criteria/constant"

	"github.com/stretchr/testify/assert"
)

func TestPoolSnapshot(t *testing.T) {
	cases := []struct {
		name      string
		maxProcs  int
		maxLeases int
		procs     []procSpec
		want      PoolSnapshot
	}{
		{
			name: "free slots, unbound processes and deduplicated idle instances", maxProcs: 6, maxLeases: 4,
			procs: []procSpec{
				{id: 1, state: stateStarting},
				{id: 2, state: stateRunning},
				{id: 3, state: stateRunning, insKey: "ins-b", key: "C1"},
				{id: 4, state: stateRunning, insKey: "ins-a", key: "C2"},
				{id: 5, state: stateRunning, insKey: "ins-a"}, // drainUnbind 后保留实例归属、清空配置
			},
			want: PoolSnapshot{
				IdleProcess:   3,
				IdleInstances: []string{"ins-a", "ins-b"},
				Identities:    map[string]int{"C1": 0, "C2": 0},
				Drainable:     false,
			},
		},
		{
			name: "same config takes highest reusable inflight, skipping full and draining", maxProcs: 4, maxLeases: 3,
			procs: []procSpec{
				{id: 1, state: stateRunning, insKey: "ins-a", key: "C1", inflight: 1},
				{id: 2, state: stateRunning, insKey: "ins-b", key: "C1", inflight: 2},
				{id: 3, state: stateRunning, insKey: "ins-c", key: "C1", inflight: 3},
				{id: 4, state: stateRunning, insKey: "ins-d", key: "C2", inflight: 1, drain: drainUnbind},
			},
			want: PoolSnapshot{
				IdleProcess: 0,
				Identities:  map[string]int{"C1": 2},
				Drainable:   false, // 4*0.33=1，已被 proc 4 占满腾位名额
			},
		},
		{
			name: "preparing processes include unexpired and exclude expired", maxProcs: 4, maxLeases: 4,
			procs: []procSpec{
				{id: 1, state: stateRunning, insKey: "ins-a", key: "C1", inflight: 2},
				{id: 2, state: stateConfiguring, insKey: "ins-b", key: "C1", prepLeft: time.Minute},
				{id: 3, state: stateStarting, insKey: "ins-c", key: "C2", prepLeft: time.Minute},
				{id: 4, state: stateStarting, insKey: "ins-d", key: "C3", prepLeft: -time.Second},
			},
			want: PoolSnapshot{
				IdleProcess: 0,
				Identities:  map[string]int{"C1": 2, "C2": 0},
				Drainable:   true,
			},
		},
		{
			name: "young busy process and closing rebuild affect drainable", maxProcs: 3, maxLeases: 2,
			procs: []procSpec{
				{id: 1, state: stateRunning, insKey: "ins-a", key: "C1", inflight: 1, created: time.Hour},
				{id: 2, state: stateClosing},
			},
			want: PoolSnapshot{
				IdleProcess: 1,
				Identities:  map[string]int{"C1": 1},
				Drainable:   false,
			},
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := pickPool(t, c.maxProcs, c.maxLeases, c.procs...)
			p.cfg.DrainRatio = constant.DefaultTFPluginPoolDrainRatio
			p.poolLock.Lock()
			got := p.buildSnapshotLocked(p.now())
			p.poolLock.Unlock()
			assert.Equal(t, c.want, got)
		})
	}
}

func TestPoolSnapshotRefreshOnExpiry(t *testing.T) {
	now := testNow
	p := pickPool(t, 2, 2,
		procSpec{id: 1, state: stateRunning, insKey: "ins-a", key: "C1", inflight: 1, created: time.Hour},
		procSpec{id: 2, state: stateConfiguring, insKey: "ins-b", key: "C2", prepLeft: 30 * time.Second},
	)
	p.cfg.DrainRatio = constant.DefaultTFPluginPoolDrainRatio
	p.now = func() time.Time { return now }

	p.refreshSnapshot()
	assert.Equal(t, map[string]int{"C1": 1, "C2": 0}, p.snapshot.Load().Identities)
	assert.False(t, p.snapshot.Load().Drainable)

	now = now.Add(time.Minute)
	p.refreshSnapshot()
	assert.Equal(t, map[string]int{"C1": 1}, p.snapshot.Load().Identities)
	assert.True(t, p.snapshot.Load().Drainable)
}
