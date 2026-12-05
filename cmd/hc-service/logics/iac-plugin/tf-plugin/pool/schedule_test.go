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
	"context"
	"errors"
	"testing"
	"time"

	"hcm/cmd/hc-service/logics/tfruntime/executor"
	"hcm/pkg/criteria/constant"
	"hcm/pkg/criteria/enumor"
	"hcm/pkg/kit"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var baseTime = time.Date(2026, 10, 23, 10, 0, 0, 0, time.UTC)

// testNow 用例里的当前时间。
var testNow = baseTime.Add(time.Hour)

// procSpec 手工构造的进程。idle 为空闲起始相对 baseTime 的偏移；
// starting / configuring 且有 key 时视为正在为请求准备，prepLeft 为距准备截止时间的剩余时长（<=0 表示已过期）。
type procSpec struct {
	id       uint64
	state    procState
	insKey   string
	key      string // 空表示未配置
	inflight int
	draining bool
	prepLeft time.Duration
	idle     time.Duration
}

const testInsKey = "owner"

func pickPool(t *testing.T, maxProcs, maxLeases int, specs ...procSpec) *PluginPool {
	t.Helper()

	// 不经过 NewPluginPool，避免后台巡检修改手工构造的进程表。
	p := &PluginPool{
		cfg:   PoolConfig{MaxProcesses: maxProcs, MaxLeasesPerProcess: maxLeases},
		now:   func() time.Time { return testNow },
		ctx:   context.Background(),
		procs: make(map[uint64]*pluginProcess),
	}

	for _, s := range specs {
		proc := &pluginProcess{id: s.id, state: s.state, inflight: s.inflight, draining: s.draining,
			providerInsKey: s.insKey, idleSince: baseTime.Add(s.idle)}
		if s.key != "" {
			if proc.providerInsKey == "" {
				proc.providerInsKey = testInsKey
			}
			switch s.state {
			case stateRunning:
				proc.providerConfigKey = s.key
			case stateStarting, stateConfiguring:
				proc.prep = newPrepare(testNow.Add(s.prepLeft), s.key, nil)
			}
		}
		p.procs[s.id] = proc
		p.procSeq = max(p.procSeq, s.id)
	}
	return p
}

func TestTryAcquireLease(t *testing.T) {
	cases := []struct {
		name        string
		maxProcs    int
		maxLeases   int
		procs       []procSpec
		wantLease   uint64
		wantPrep    uint64
		wantNewPrep bool
	}{
		{
			name: "empty pool creates", maxProcs: 2, maxLeases: 1,
			wantNewPrep: true,
		},
		{
			name: "rule 1 reuses matching config from another owner", maxProcs: 2, maxLeases: 2,
			procs: []procSpec{
				{id: 1, state: stateRunning, insKey: "other", key: "A", inflight: 1},
				{id: 2, state: stateRunning, key: "B"},
			},
			wantLease: 1,
		},
		{
			name: "rule 1 prefers higher inflight to concentrate", maxProcs: 3, maxLeases: 3,
			procs: []procSpec{
				{id: 1, state: stateRunning, key: "A", inflight: 1},
				{id: 2, state: stateRunning, key: "A", inflight: 2},
			},
			wantLease: 2,
		},
		{
			name: "rule 1 skips full process when concentrating", maxProcs: 3, maxLeases: 3,
			procs: []procSpec{
				{id: 1, state: stateRunning, key: "A", inflight: 3},
				{id: 2, state: stateRunning, key: "A", inflight: 1},
			},
			wantLease: 2,
		},
		{
			name: "rule 1 tie breaks by id", maxProcs: 3, maxLeases: 3,
			procs: []procSpec{
				{id: 3, state: stateRunning, key: "A", inflight: 1},
				{id: 2, state: stateRunning, key: "A", inflight: 1},
			},
			wantLease: 2,
		},
		{
			name: "rule 1 beats idle unbound", maxProcs: 3, maxLeases: 2,
			procs: []procSpec{
				{id: 1, state: stateRunning},
				{id: 2, state: stateRunning, key: "A", inflight: 1},
			},
			wantLease: 2,
		},
		{
			name: "rule 1 beats waiting for preparing same key", maxProcs: 3, maxLeases: 2,
			procs: []procSpec{
				{id: 1, state: stateConfiguring, key: "A", prepLeft: time.Minute},
				{id: 2, state: stateRunning, key: "A", inflight: 1},
			},
			wantLease: 2,
		},
		{
			name: "draining same key process is not delivered", maxProcs: 1, maxLeases: 3,
			procs: []procSpec{
				{id: 1, state: stateRunning, key: "A", inflight: 1, draining: true},
			},
		},
		{
			name: "full process with matching config is busy", maxProcs: 1, maxLeases: 1,
			procs: []procSpec{
				{id: 1, state: stateRunning, key: "A", inflight: 1},
			},
		},
		{
			name: "rule 2 waits for matching config from another owner", maxProcs: 2, maxLeases: 2,
			procs: []procSpec{
				{id: 1, state: stateConfiguring, insKey: "other", key: "A", prepLeft: time.Minute},
				{id: 2, state: stateRunning},
			},
			wantPrep: 1,
		},
		{
			name: "rule 2 prefers smaller id", maxProcs: 2, maxLeases: 1,
			procs: []procSpec{
				{id: 2, state: stateStarting, key: "A", prepLeft: time.Minute},
				{id: 1, state: stateConfiguring, key: "A", prepLeft: time.Minute},
			},
			wantPrep: 1,
		},
		{
			name: "rule 2 skips preparation past deadline", maxProcs: 2, maxLeases: 1,
			procs: []procSpec{
				{id: 1, state: stateStarting, key: "A", prepLeft: -time.Second},
			},
			wantNewPrep: true,
		},
		{
			name: "rule 2 ignores preparing other key", maxProcs: 1, maxLeases: 1,
			procs: []procSpec{
				{id: 1, state: stateConfiguring, key: "B", prepLeft: time.Minute},
			},
		},
		{
			name: "closing process occupies capacity", maxProcs: 1, maxLeases: 1,
			procs: []procSpec{{id: 1, state: stateClosing}},
		},
	}

	req := AcquireRequest{ProviderInsID: "inst-1", ProviderInsKey: testInsKey, ProviderConfigKey: "A"}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := pickPool(t, c.maxProcs, c.maxLeases, c.procs...)
			p.cfg.StartTimeout = time.Minute
			t.Cleanup(p.wg.Wait)

			var wantPrep *prepare
			if c.wantPrep != 0 {
				wantPrep = p.procs[c.wantPrep].prep
				require.NotNil(t, wantPrep)
			}
			lease, prep, err := p.tryAcquireLease(req)
			switch {
			case c.wantLease != 0:
				require.NoError(t, err)
				require.NotNil(t, lease)
				assert.Equal(t, c.wantLease, lease.procID)
				assert.Nil(t, prep)
			case wantPrep != nil:
				require.NoError(t, err)
				assert.Nil(t, lease)
				assert.Same(t, wantPrep, prep)
			case c.wantNewPrep:
				require.NoError(t, err)
				assert.Nil(t, lease)
				require.NotNil(t, prep)
				assert.Equal(t, req.ProviderConfigKey, prep.providerConfigKey)
				assert.True(t, prep.deadline.After(testNow))
			default:
				assert.ErrorIs(t, err, ErrPoolBusy)
				assert.Nil(t, lease)
				assert.Nil(t, prep)
			}
		})
	}
}

func TestPickIdleProcess(t *testing.T) {
	cases := []struct {
		name     string
		procs    []procSpec
		wantProc uint64
	}{
		{
			name: "prefers idle from the same instance over unbound",
			procs: []procSpec{
				{id: 1, state: stateRunning, key: "B", idle: time.Minute},
				{id: 2, state: stateRunning},
			},
			wantProc: 1,
		},
		{
			name: "prefers longest idle",
			procs: []procSpec{
				{id: 1, state: stateRunning, idle: time.Minute},
				{id: 2, state: stateRunning, idle: 0},
			},
			wantProc: 2,
		},
		{
			name: "prefers longest idle from the same instance",
			procs: []procSpec{
				{id: 1, state: stateRunning, key: "B", idle: time.Minute},
				{id: 2, state: stateRunning, key: "C", idle: 0},
			},
			wantProc: 2,
		},
		{
			name: "uses an unbound process instead of another instance's idle process",
			procs: []procSpec{
				{id: 1, state: stateRunning, key: "B", insKey: "other", idle: -time.Hour},
				{id: 2, state: stateRunning},
			},
			wantProc: 2,
		},
		{
			name: "skips another instance and a starting process",
			procs: []procSpec{
				{id: 1, state: stateRunning, key: "B", insKey: "other"},
				{id: 2, state: stateStarting},
			},
		},
		{
			name: "busy process with other config is not reconfigured",
			procs: []procSpec{
				{id: 1, state: stateRunning, key: "B", inflight: 1},
			},
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := pickPool(t, len(c.procs), 1, c.procs...)
			proc := p.pickIdleLocked(testInsKey)
			if c.wantProc == 0 {
				assert.Nil(t, proc)
				return
			}
			assert.Same(t, p.procs[c.wantProc], proc)
		})
	}
}

func TestPickDrain(t *testing.T) {
	cases := []struct {
		name     string
		maxProcs int
		noDrain  bool
		procs    []procSpec
		wantProc uint64
	}{
		{
			name: "zero drain ratio disables draining", maxProcs: 1, noDrain: true,
			procs: []procSpec{{id: 1, state: stateRunning, key: "A", inflight: 3}},
		},
		{
			name: "picks lowest inflight", maxProcs: 4,
			procs: []procSpec{
				{id: 1, state: stateRunning, key: "A", inflight: 5},
				{id: 2, state: stateRunning, key: "B", inflight: 2},
				{id: 3, state: stateRunning, key: "C", inflight: 9},
				{id: 4, state: stateRunning, key: "D", inflight: 2},
			},
			wantProc: 2,
		},
		{
			name: "limited at half of max processes", maxProcs: 4,
			procs: []procSpec{
				{id: 1, state: stateRunning, key: "A", inflight: 5, draining: true},
				{id: 2, state: stateRunning, key: "B", inflight: 2, draining: true},
				{id: 3, state: stateRunning, key: "C", inflight: 9},
			},
		},
		{
			name: "single process pool can drain", maxProcs: 1,
			procs: []procSpec{
				{id: 1, state: stateRunning, key: "A", inflight: 3},
			},
			wantProc: 1,
		},
		{
			name: "skips draining and non running processes", maxProcs: 4,
			procs: []procSpec{
				{id: 1, state: stateRunning, key: "A", inflight: 1, draining: true},
				{id: 2, state: stateConfiguring, key: "B", prepLeft: time.Minute},
				{id: 3, state: stateClosing, inflight: 1},
				{id: 4, state: stateRunning, key: "D", inflight: 7},
			},
			wantProc: 4,
		},
		{
			name: "no candidate", maxProcs: 2,
			procs: []procSpec{
				{id: 1, state: stateStarting, key: "A", prepLeft: time.Minute},
				{id: 2, state: stateRunning, key: "B", insKey: "other", inflight: 1},
			},
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := pickPool(t, c.maxProcs, 10, c.procs...)
			if !c.noDrain {
				p.cfg.DrainRatio = constant.DefaultTFPluginPoolDrainRatio
			}

			proc := p.pickDrainLocked(testInsKey)
			if c.wantProc == 0 {
				assert.Nil(t, proc)
				return
			}
			require.NotNil(t, proc)
			assert.Equal(t, c.wantProc, proc.id)
		})
	}
}

// TestReleaseFinishesDrain 最后一个 lease 归还后清除配置，但保留实例归属。
func TestReleaseFinishesDrain(t *testing.T) {
	p := pickPool(t, 1, 3, procSpec{id: 1, state: stateRunning, key: "A", inflight: 2,
		draining: true})
	proc := p.procs[1]

	first := &Lease{pool: p, procID: 1, acquiredAt: testNow}
	second := &Lease{pool: p, procID: 1, acquiredAt: testNow}

	first.Release()
	assert.Equal(t, 1, proc.inflight)
	assert.True(t, proc.draining)
	assert.Equal(t, "A", proc.providerConfigKey)

	second.Release()
	second.Release()
	assert.Equal(t, 0, proc.inflight, "repeated release is ignored")
	assert.False(t, proc.draining)
	assert.Empty(t, proc.providerConfigKey)
	assert.True(t, proc.idle())
	assert.False(t, proc.unbound())

	assert.Same(t, proc, p.pickIdleLocked(testInsKey), "the owner can reconfigure the drained process")
	assert.Nil(t, p.pickIdleLocked("other"), "another instance cannot reconfigure the drained process")
}

// TestFinishPrepareOnce 完成信号只关闭一次，后到的结果不覆盖先到的。
func TestFinishPrepareOnce(t *testing.T) {
	p := pickPool(t, 1, 1, procSpec{id: 1, state: stateConfiguring, key: "A", prepLeft: time.Minute})
	proc := p.procs[1]
	prep := proc.prep

	first := errors.New("process exited")
	p.finishPrepareLocked(proc, first)
	p.finishPrepareLocked(proc, nil)

	select {
	case <-prep.done:
	default:
		t.Fatal("prepare should be done")
	}
	assert.Same(t, first, prep.err)
	assert.Nil(t, proc.prep)
}

func TestWaitPreparePublishesOnlyReadyConfig(t *testing.T) {
	p := pickPool(t, 1, 1, procSpec{id: 1, state: stateConfiguring, key: "A", prepLeft: time.Minute})
	proc := p.procs[1]
	prep := proc.prep
	require.Empty(t, proc.providerConfigKey)

	kt := kit.New()
	p.finishConfigure(proc, nil, kt)
	lease, err := p.waitPrepare(kt, prep)
	require.NoError(t, err)
	require.NotNil(t, lease)
	lease.Release()

	p.now = func() time.Time { return prep.deadline }
	lease, err = p.waitPrepare(kt, prep)
	assert.ErrorIs(t, err, ErrWaitPrepareTimeout)
	assert.NotErrorIs(t, err, ErrPoolBusy)
	assert.True(t, IsNotExecuted(err))
	assert.Equal(t, enumor.TFPluginAcquireWaitTimeout, acquireMetricResult(err))
	assert.Nil(t, lease)
}

func TestErrorClassification(t *testing.T) {
	p := &PluginPool{pluginName: "tcloud"}

	unavailable := p.unavailableError("configure", context.DeadlineExceeded)
	assert.ErrorIs(t, unavailable, ErrPoolBusy)
	assert.ErrorIs(t, unavailable, context.DeadlineExceeded)
	assert.True(t, IsNotExecuted(unavailable))
	assert.Equal(t, enumor.TFPluginAcquireOther, acquireMetricResult(unavailable))

	assert.Equal(t, enumor.TFPluginAcquireSuccess, acquireMetricResult(nil))
	assert.Equal(t, enumor.TFPluginAcquireBusy, acquireMetricResult(ErrPoolBusy))
	assert.Equal(t, enumor.TFPluginAcquireOther, acquireMetricResult(ErrPoolClosed))

	business := errors.Join(errors.New("configure plugin tcloud failed"), executor.ErrDiagnostic)
	assert.NotErrorIs(t, business, ErrPoolBusy)
	assert.False(t, IsNotExecuted(business))
	assert.Equal(t, enumor.TFPluginAcquireOther, acquireMetricResult(business))

	_, err := p.Acquire(kit.New(), AcquireRequest{ProviderInsID: "inst-1", ProviderInsKey: testInsKey})
	assert.ErrorIs(t, err, ErrInvalidRequest)
	assert.NotErrorIs(t, err, ErrPoolBusy)
}

func TestPoolConfigDefaults(t *testing.T) {
	cfg := PoolConfig{MaxProcesses: 4}
	cfg.trySetDefault()
	require.NoError(t, cfg.Validate())
	assert.Equal(t, constant.DefaultTFPluginPoolStartTimeout, cfg.StartTimeout)
	assert.Zero(t, cfg.DrainRatio)

	one := PoolConfig{MaxProcesses: 1, MinUnbindProcesses: 1, DrainRatio: constant.DefaultTFPluginPoolDrainRatio}
	one.trySetDefault()
	require.NoError(t, one.Validate())
	assert.Equal(t, 1, one.drainLimit())

	negative := PoolConfig{MaxProcesses: 4, StartTimeout: -time.Second}
	negative.trySetDefault()
	assert.Error(t, negative.Validate())
}

func TestRecycleIdleLockedKeepsUnboundMinimum(t *testing.T) {
	p := pickPool(t, 2, 1, procSpec{id: 1, state: stateRunning}, procSpec{id: 2, state: stateRunning})
	p.cfg.MinUnbindProcesses = 1
	p.cfg.IdleReclaimTimeout = time.Minute
	p.procs[2].providerInsKey = testInsKey

	p.recycleIdleLocked(testNow)

	assert.Contains(t, p.procs, uint64(1))
	assert.NotContains(t, p.procs, uint64(2))
}
