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
	"os"
	"testing"
	"time"

	"hcm/cmd/hc-service/logics/tfruntime"
	"hcm/pkg/cc"
	"hcm/pkg/criteria/constant"
	"hcm/pkg/criteria/enumor"
	"hcm/pkg/kit"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMain(m *testing.M) {
	cc.InitRuntime(new(cc.HCServiceSetting))
	os.Exit(m.Run())
}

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
	drain    drainMode
	prepLeft time.Duration
	idle     time.Duration
	created  time.Duration
}

const testInsKey = "owner"

func pickPool(t *testing.T, maxProcs, maxLeases int, specs ...procSpec) *PluginPool {
	t.Helper()

	// 不经过 NewPluginPool，避免后台巡检修改手工构造的进程表。
	p := &PluginPool{
		cfg:   PoolConfig{MaxProcesses: maxProcs, MaxLeasesPerProcess: maxLeases, MinProcessAge: time.Minute},
		now:   func() time.Time { return testNow },
		ctx:   context.Background(),
		procs: make(map[uint64]*pluginProcess),
	}

	for _, s := range specs {
		proc := &pluginProcess{id: s.id, state: s.state, inflight: s.inflight, drain: s.drain,
			provInsKey: s.insKey, idleSince: baseTime.Add(s.idle), createdAt: baseTime.Add(s.created)}
		if s.key != "" {
			insKey := s.insKey
			if insKey == "" {
				insKey = testInsKey
			}
			switch s.state {
			case stateRunning:
				proc.provInsKey = insKey
				proc.provCfgKey = s.key
			case stateStarting, stateConfiguring:
				proc.provInsKey = ""
				proc.prep = newPrepare(testNow.Add(s.prepLeft), AcquireRequest{
					ProviderInsKey:    insKey,
					ProviderConfigKey: s.key,
				})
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
				{id: 1, state: stateRunning, key: "A", inflight: 1, drain: drainUnbind},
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
				assert.Equal(t, req.ProviderConfigKey, prep.provCfgKey)
				assert.True(t, prep.deadline.After(testNow))
			default:
				assert.ErrorIs(t, err, ErrPoolBusy)
				assert.Nil(t, lease)
				assert.Nil(t, prep)
			}
		})
	}
}

func TestPickConfigCandidate(t *testing.T) {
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
			name: "prefers ready unbound over starting and another instance's idle process",
			procs: []procSpec{
				{id: 1, state: stateRunning, key: "B", insKey: "other", idle: -time.Hour},
				{id: 2, state: stateRunning},
				{id: 3, state: stateStarting},
			},
			wantProc: 2,
		},
		{
			name: "claims a starting process instead of reconfiguring another instance",
			procs: []procSpec{
				{id: 1, state: stateRunning, key: "B", insKey: "other"},
				{id: 2, state: stateStarting},
			},
			wantProc: 2,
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
			proc := p.pickConfigCandidate(testInsKey)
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
			name: "six occupied slots allow one drain, including closing rebuilds", maxProcs: 10,
			procs: []procSpec{
				{id: 1, state: stateClosing, drain: drainRebuild},
				{id: 2, state: stateStarting},
				{id: 3, state: stateRunning, key: "C", inflight: 9},
				{id: 4, state: stateStarting},
				{id: 5, state: stateClosing},
				{id: 6, state: stateStarting},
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
			name: "seven occupied slots allow a second drain, skipping young and unavailable processes", maxProcs: 10,
			procs: []procSpec{
				{id: 1, state: stateRunning, key: "A", inflight: 1, drain: drainUnbind},
				{id: 2, state: stateConfiguring, key: "B", prepLeft: time.Minute},
				{id: 3, state: stateClosing, inflight: 1},
				{id: 4, state: stateRunning, key: "D", insKey: "other", inflight: 7},
				{id: 5, state: stateRunning, key: "E", inflight: 1, created: time.Hour},
				{id: 6, state: stateStarting},
				{id: 7, state: stateStarting},
			},
			wantProc: 4,
		},
		{
			name: "no candidate", maxProcs: 2,
			procs: []procSpec{
				{id: 1, state: stateStarting, key: "A", prepLeft: time.Minute},
				{id: 2, state: stateRunning, key: "B"},
			},
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := pickPool(t, c.maxProcs, 10, c.procs...)
			if !c.noDrain {
				p.cfg.DrainRatio = constant.DefaultTFPluginPoolDrainRatio
			}

			proc := p.pickDrain(testNow)
			if c.wantProc == 0 {
				assert.Nil(t, proc)
				return
			}
			require.NotNil(t, proc)
			assert.Equal(t, c.wantProc, proc.id)
		})
	}
}

// TestReleaseFinishesDrain 最后一个 lease 归还后清除配置，但保留绑定实例。
func TestReleaseFinishesDrain(t *testing.T) {
	p := pickPool(t, 1, 3, procSpec{id: 1, state: stateRunning, key: "A", inflight: 2})
	proc := p.procs[1]
	p.cfg.DrainRatio = constant.DefaultTFPluginPoolDrainRatio
	p.triggerDrainLocked(testInsKey)

	first := &Lease{pool: p, procID: 1, acquiredAt: testNow}
	second := &Lease{pool: p, procID: 1, acquiredAt: testNow}

	first.Release()
	assert.Equal(t, 1, proc.inflight)
	assert.Equal(t, drainUnbind, proc.drain)
	assert.Equal(t, "A", proc.provCfgKey)

	second.Release()
	second.Release()
	assert.Equal(t, 0, proc.inflight, "repeated release is ignored")
	assert.Equal(t, drainNone, proc.drain)
	assert.Empty(t, proc.provCfgKey)
	assert.True(t, proc.idle())
	assert.False(t, proc.unbound())

	assert.Same(t, proc, p.pickConfigCandidate(testInsKey), "the owner can reconfigure the drained process")
	assert.Nil(t, p.pickConfigCandidate("other"), "another instance cannot reconfigure the drained process")
}

func TestReleaseRebuildsAfterExit(t *testing.T) {
	for _, closed := range []bool{false, true} {
		name := "open pool replenishes"
		if closed {
			name = "closed pool does not replenish"
		}
		t.Run(name, func(t *testing.T) {
			p := pickPool(t, 1, 1, procSpec{id: 1, state: stateRunning, key: "A", inflight: 1})
			p.cfg.DrainRatio = constant.DefaultTFPluginPoolDrainRatio
			t.Cleanup(p.wg.Wait)
			old := p.procs[1]
			old.manager = tfruntime.NewProcessManager("test", "", nil, "", "")
			p.triggerDrainLocked("other")
			l := Lease{pool: p, procID: 1, acquiredAt: testNow}
			l.Release()
			p.wg.Wait()
			assert.Same(t, old, p.procs[1], "the closing process still occupies the slot")
			assert.Equal(t, stateClosing, old.state)
			assert.Equal(t, drainRebuild, old.drain)
			if closed {
				p.beginClose()
			}

			p.poolLock.Lock()
			p.finishClosedLocked(old)
			proc := p.procs[2]
			unbound := proc != nil && proc.unbound()
			p.poolLock.Unlock()

			if closed {
				assert.Nil(t, proc)
				return
			}
			assert.True(t, unbound, "the replacement is not reserved for the drain requester")
		})
	}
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
	require.Empty(t, proc.provCfgKey)

	kt := kit.New()
	p.finishConfigure(proc, nil, kt)
	assert.Equal(t, testInsKey, proc.provInsKey)
	assert.Equal(t, "A", proc.provCfgKey)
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
	p := pickPool(t, 1, 1, procSpec{id: 1, state: stateConfiguring, key: "A", prepLeft: time.Minute})
	p.pluginName = "tcloud"
	proc := p.procs[1]
	prep := proc.prep

	p.finishConfigure(proc, context.DeadlineExceeded, kit.New())
	assert.ErrorIs(t, prep.err, context.DeadlineExceeded)
	assert.NotErrorIs(t, prep.err, ErrPoolBusy)
	assert.NotErrorIs(t, prep.err, ErrPrepareFailed)
	assert.False(t, IsNotExecuted(prep.err))
	assert.Equal(t, enumor.TFPluginAcquireOther, acquireMetricResult(prep.err))

	prepFailed := errors.Join(ErrPrepareFailed, context.DeadlineExceeded)
	assert.NotErrorIs(t, prepFailed, ErrPoolBusy)
	assert.True(t, IsNotExecuted(prepFailed))
	assert.Equal(t, enumor.TFPluginAcquireOther, acquireMetricResult(prepFailed))

	assert.Equal(t, enumor.TFPluginAcquireSuccess, acquireMetricResult(nil))
	assert.Equal(t, enumor.TFPluginAcquireBusy, acquireMetricResult(ErrPoolBusy))
	assert.Equal(t, enumor.TFPluginAcquireOther, acquireMetricResult(ErrPoolClosed))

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
	assert.Equal(t, 0, one.drainLimit(0))
	assert.Equal(t, 1, one.drainLimit(1))

	negative := PoolConfig{MaxProcesses: 4, StartTimeout: -time.Second}
	negative.trySetDefault()
	assert.Error(t, negative.Validate())
}

func TestRecycleIdleLockedKeepsUnboundMinimum(t *testing.T) {
	p := pickPool(t, 2, 1, procSpec{id: 1, state: stateRunning}, procSpec{id: 2, state: stateRunning})
	p.cfg.MinUnbindProcesses = 1
	p.cfg.IdleReclaimTimeout = time.Minute
	p.procs[2].provInsKey = testInsKey

	p.recycleIdleLocked(testNow)

	assert.Contains(t, p.procs, uint64(1))
	assert.NotContains(t, p.procs, uint64(2))
}

func TestClose(t *testing.T) {
	t.Run("repeated close waits for same completion", func(t *testing.T) {
		p := pickPool(t, 1, 1)
		p.wg.Add(1)

		expired, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
		defer cancel()
		assert.ErrorIs(t, p.Close(expired), context.DeadlineExceeded)

		expired2, cancel2 := context.WithTimeout(context.Background(), 10*time.Millisecond)
		defer cancel2()
		assert.ErrorIs(t, p.Close(expired2), context.DeadlineExceeded)

		p.wg.Done()
		assert.NoError(t, p.Close(context.Background()))
	})

	t.Run("reports remaining processes that did not confirm exit", func(t *testing.T) {
		p := pickPool(t, 1, 1, procSpec{id: 1, state: stateRunning, key: "A"})
		p.procs[1].manager = tfruntime.NewProcessManager("test", "", nil, "", "")

		err := p.Close(context.Background())
		require.Error(t, err)
		assert.Contains(t, err.Error(), "1 processes did not confirm exit")
	})
}
