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

// Package pool manages Terraform provider plugin process pools.
package pool

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"hcm/pkg/kit"
	"hcm/pkg/logs"
	"hcm/pkg/metrics"
	cvt "hcm/pkg/tools/converter"
)

// Options defines options for creating a PluginPool.
type Options struct {
	PluginName    string
	PluginVersion string
	ExecPath      string
	Config        PoolConfig
}

// PluginPool manages plugin processes for a single Terraform provider plugin.
type PluginPool struct {
	pluginName    string
	pluginVersion string
	execPath      string
	cfg           PoolConfig
	now           func() time.Time

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup

	poolLock sync.Mutex
	procs    map[uint64]*pluginProcess
	closed   bool
	procSeq  uint64
}

// NewPluginPool creates a plugin process pool and starts its health/idle check loop.
func NewPluginPool(opts Options) (*PluginPool, error) {
	if opts.PluginName == "" {
		return nil, errors.New("plugin name should not be empty")
	}
	if opts.ExecPath == "" {
		return nil, errors.New("plugin exec path should not be empty")
	}

	cfg := opts.Config
	cfg.trySetDefault()
	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("invalid pool config: %w", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	p := &PluginPool{
		pluginName:    opts.PluginName,
		pluginVersion: opts.PluginVersion,
		execPath:      opts.ExecPath,
		cfg:           cfg,
		now:           time.Now,
		ctx:           ctx,
		cancel:        cancel,
		procs:         make(map[uint64]*pluginProcess),
	}

	if err := metrics.RegisterPluginPoolStats(p.pluginName, p.stats); err != nil {
		logs.Errorf("register plugin %s pool stats metrics failed, err: %v", p.pluginName, err)
	}

	p.wg.Add(1)
	go p.checkLoop()
	return p, nil
}

// AcquireRequest carries the resolved keys and configuration for acquiring a lease.
type AcquireRequest struct {
	ProviderInsID     string
	ProviderInsKey    string
	ProviderConfigKey string
	// Config is read asynchronously and must not be modified after submission.
	Config       map[string]any
	TriggerDrain bool
}

// Acquire acquires a configured process lease without queueing; returns ErrPoolBusy if no slot is available.
func (p *PluginPool) Acquire(kt *kit.Kit, req AcquireRequest) (*Lease, error) {
	if kt == nil {
		return nil, errors.New("kit should not be nil")
	}

	lease, prep, err := p.tryAcquireLease(req)
	if err == nil && lease == nil {
		lease, err = p.waitPrepare(kt, prep)
	}
	metrics.IncPluginPoolAcquire(p.pluginName, acquireMetricResult(err))
	return lease, err
}

// tryAcquireLease 在池锁内拿 lease 或取得准备信号，不等待业务请求释放 lease。
// configKey 标识完整配置，用于复用和等待；insKey 标识进程归属，用于判断能否原地改配。
//
// 例如，请求的 (insKey, configKey) 为 (A, C1)，依次尝试：
//  1. 复用已配置为 C1 且还能接请求的进程。
//  2. 没有可复用进程时，取得正在准备 C1 且未超时的进程的准备信号。
//  3. 否则，优先把空闲的 (A, C2) 改配为 (A, C1)，跳过 (B, C2)。
//     没有同归属空闲进程时，尝试认领未绑定的空闲进程。
//  4. 都选不到时，有空槽就新建进程，池满就返回池忙。
func (p *PluginPool) tryAcquireLease(req AcquireRequest) (*Lease, *prepare, error) {
	if req.ProviderInsID == "" || req.ProviderInsKey == "" || req.ProviderConfigKey == "" {
		return nil, nil, fmt.Errorf("%w: provider instance id, instance key and config key are required", ErrInvalidRequest)
	}

	p.poolLock.Lock()
	defer p.poolLock.Unlock()

	if p.closed {
		return nil, nil, ErrPoolClosed
	}

	now := p.now()
	if proc := p.pickReuseLocked(req.ProviderConfigKey); proc != nil {
		return p.newLeaseLocked(proc), nil, nil
	}
	if proc := p.pickPreparingLocked(now, req.ProviderConfigKey); proc != nil {
		return nil, proc.prep, nil
	}
	if proc := p.pickIdleLocked(req.ProviderInsKey); proc != nil {
		p.startConfigureLocked(proc, req)
		return nil, proc.prep, nil
	}
	if len(p.procs) < p.cfg.MaxProcesses {
		return nil, p.startCreateLocked(cvt.ValToPtr(req)).prep, nil
	}
	if req.TriggerDrain {
		p.triggerDrainLocked(req.ProviderInsKey)
	}
	return nil, nil, ErrPoolBusy
}

func (p *PluginPool) waitPrepare(kt *kit.Kit, prep *prepare) (*Lease, error) {
	ctx := kt.Ctx
	if ctx == nil {
		ctx = context.Background()
	}

	waitCtx, cancel := context.WithTimeout(ctx, prep.deadline.Sub(p.now()))
	defer cancel()

	select {
	case <-prep.done:
	case <-waitCtx.Done():
	}

	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if waitCtx.Err() != nil {
		return nil, fmt.Errorf("%w, plugin: %s", ErrWaitPrepareTimeout, p.pluginName)
	}
	if prep.err != nil {
		return nil, prep.err
	}

	return p.prepareFinish(prep.providerConfigKey)
}

func (p *PluginPool) prepareFinish(configKey string) (*Lease, error) {
	p.poolLock.Lock()
	defer p.poolLock.Unlock()

	if p.closed {
		return nil, ErrPoolClosed
	}

	proc := p.pickReuseLocked(configKey)
	if proc == nil {
		return nil, ErrPoolBusy
	}
	return p.newLeaseLocked(proc), nil
}

func (p *PluginPool) release(l *Lease) {
	metrics.ObservePluginPoolLeaseHold(p.pluginName, p.now().Sub(l.acquiredAt))

	p.poolLock.Lock()
	defer p.poolLock.Unlock()

	proc := p.procs[l.procID]
	if proc == nil {
		return
	}
	if proc.inflight <= 0 {
		logs.Errorf("release plugin %s process %d lease failed, no inflight lease, state: %s", p.pluginName, proc.id,
			proc.state)
		return
	}

	proc.inflight--
	if proc.state != stateRunning || proc.inflight > 0 {
		return
	}

	if proc.draining {
		logs.Infof("plugin %s process %d drained, cleared config for instance %s", p.pluginName, proc.id,
			proc.providerInsID)
		proc.draining = false
		proc.providerConfigKey = ""
	}
	proc.idleSince = p.now()
}

// Close stops accepting new requests and closes all processes in the pool.
func (p *PluginPool) Close(ctx context.Context) error {
	if !p.shutdown() {
		return nil
	}
	logs.Infof("plugin %s process pool is closing", p.pluginName)

	done := make(chan struct{})
	go func() {
		p.wg.Wait()
		close(done)
	}()

	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (p *PluginPool) shutdown() bool {
	p.poolLock.Lock()
	defer p.poolLock.Unlock()

	if p.closed {
		return false
	}
	p.closed = true
	if p.cancel != nil {
		p.cancel()
	}

	for _, proc := range p.procs {
		switch proc.state {
		case stateRunning:
			p.closeProcessLocked(proc)
		case stateStarting, stateConfiguring:
			p.finishPrepareLocked(proc, ErrPoolClosed)
		}
	}
	return true
}
