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

	pluginschema "hcm/cmd/hc-service/logics/iac-plugin/schema"
	"hcm/cmd/hc-service/logics/tfruntime/executor"
	"hcm/pkg/kit"
	"hcm/pkg/logs"
	"hcm/pkg/metrics"
)

// Options defines options for creating a PluginPool.
type Options struct {
	PluginName    string
	PluginVersion string
	ExecPath      string
	Config        PoolConfig
	SchemaManager *pluginschema.SchemaManager
}

// Validate checks required fields of Options.
func (o Options) Validate() error {
	if o.PluginName == "" {
		return errors.New("plugin name should not be empty")
	}
	if o.PluginVersion == "" {
		return errors.New("plugin version should not be empty")
	}
	if o.ExecPath == "" {
		return errors.New("plugin exec path should not be empty")
	}
	if o.SchemaManager == nil {
		return errors.New("schema manager should not be nil")
	}
	return nil
}

// PluginPool manages plugin processes for a single Terraform provider plugin.
type PluginPool struct {
	pluginName    string
	pluginVersion string
	execPath      string
	cfg           PoolConfig
	schemaMgr     *pluginschema.SchemaManager
	now           func() time.Time

	ctx       context.Context
	cancel    context.CancelFunc
	wg        sync.WaitGroup
	closeDone chan struct{}

	poolLock sync.Mutex
	procs    map[uint64]*pluginProcess
	schemas  *executor.RuntimeSchemas
	closed   bool
	procSeq  uint64
}

// NewPluginPool creates a plugin process pool and starts its health/idle check loop.
func NewPluginPool(opts Options) (*PluginPool, error) {
	if err := opts.Validate(); err != nil {
		return nil, err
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
		schemaMgr:     opts.SchemaManager,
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

type triggerDrainCtxKey struct{}

// WithTriggerDrain 在 context 中标记本次请求在进程池无空位时允许触发驱逐腾位。
func WithTriggerDrain(ctx context.Context, enabled bool) context.Context {
	if !enabled {
		return ctx
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, triggerDrainCtxKey{}, true)
}

// TriggerDrainFromContext 读取 context 中是否允许在进程池无空位时触发驱逐腾位。
func TriggerDrainFromContext(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	enabled, _ := ctx.Value(triggerDrainCtxKey{}).(bool)
	return enabled
}

// Acquire acquires a configured process lease without queueing; returns ErrPoolBusy if no slot is available.
func (p *PluginPool) Acquire(kt *kit.Kit, req AcquireRequest) (*Lease, error) {
	if kt == nil {
		return nil, errors.New("kit should not be nil")
	}
	if !req.TriggerDrain && TriggerDrainFromContext(kt.Ctx) {
		req.TriggerDrain = true
	}

	lease, prep, err := p.tryAcquireLease(req)
	if err == nil && lease == nil {
		lease, err = p.waitPrepare(kt, prep)
	}
	metrics.IncPluginPoolAcquire(p.pluginName, acquireMetricResult(err))
	return lease, err
}

// tryAcquireLease 在池锁内分配 lease 或返回准备信号。调用方在锁外等准备完成，不等其他 lease 归还。
//
// 以请求 (insKey=A, configKey=C1) 为例，按顺序尝试：
//  1. 直接复用：只看 configKey。(B, C1) 可接新请求时，直接交付 lease，绑定实例仍是 B。
//  2. 共用准备：已有未超时的准备任务以 C1 为目标时，返回同一个准备信号。
//  3. 改配或认领：依次选同实例空闲进程（如 (A, C2)）、未绑定的空闲进程、未绑定且正在启动的进程。
//     空闲进程立即开始配置；正在启动的进程启动完成后再配置。
//  4. 新建：有空槽就启动新进程，按 (A, C1) 配置。
//  5. 重建：池满时，从达到最小驻留时长的其他实例进程中选空闲最久的；确认旧进程退出后再建 (A, C1)。
//  6. 返回池忙：以上都不可用时，只在请求带标记时尝试腾位，不等待腾位完成。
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
	//1. 复用同配置进程
	if proc := p.pickReuse(req.ProviderConfigKey); proc != nil {
		return p.newLeaseLocked(proc), nil, nil
	}
	//2. 等待同配置的正在准备的进程
	if proc := p.pickReusePreparing(now, req.ProviderConfigKey); proc != nil {
		return nil, proc.prep, nil
	}

	timeout := p.cfg.StartTimeout + p.cfg.ConfigureTimeout
	//3. 选择进程来配置：同实例空闲进程->未绑定空闲进程->未绑定正在启动的进程
	if proc := p.pickConfigCandidate(req.ProviderInsKey); proc != nil {
		if proc.state == stateStarting {
			proc.prep = newPrepare(now.Add(timeout), req)
		} else {
			p.startConfigureLocked(proc, req)
		}
		return nil, proc.prep, nil
	}
	//4. 新建进程
	if len(p.procs) < p.cfg.MaxProcesses {
		prep := newPrepare(now.Add(timeout), req)
		p.startCreateLocked(prep)
		return nil, prep, nil
	}
	//5. 重建进程
	if proc := p.pickReplace(now, req.ProviderInsKey); proc != nil {
		prep := newPrepare(now.Add(p.cfg.GraceCloseTimeout+timeout), req)
		//进程退出时，如果挂载了准备信号，说明是重建，旧进程关闭后会同时拉起一个新进程
		proc.prep = prep
		p.closeProcessLocked(proc)
		return nil, prep, nil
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

	return p.prepareFinish(prep.provCfgKey)
}

func (p *PluginPool) prepareFinish(configKey string) (*Lease, error) {
	p.poolLock.Lock()
	defer p.poolLock.Unlock()

	if p.closed {
		return nil, ErrPoolClosed
	}

	proc := p.pickReuse(configKey)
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

	switch proc.drain {
	case drainUnbind:
		logs.Infof("plugin %s process %d drained, cleared config for instance %s", p.pluginName, proc.id,
			proc.providerInsID)
		proc.drain = drainNone
		proc.provCfgKey = ""
	case drainRebuild:
		p.closeProcessLocked(proc)
		return
	}
	proc.idleSince = p.now()
}

// Close stops accepting new requests and closes all processes in the pool.
func (p *PluginPool) Close(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}

	done := p.beginClose()

	select {
	case <-done:
		p.poolLock.Lock()
		for id, proc := range p.procs {
			if proc.exited() {
				delete(p.procs, id)
			}
		}
		remaining := len(p.procs)
		p.poolLock.Unlock()
		if remaining > 0 {
			return fmt.Errorf("close plugin %s process pool incomplete, %d processes did not confirm exit",
				p.pluginName, remaining)
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (p *PluginPool) isClosed() bool {
	p.poolLock.Lock()
	defer p.poolLock.Unlock()
	return p.closed
}

func (p *PluginPool) beginClose() <-chan struct{} {
	p.poolLock.Lock()
	defer p.poolLock.Unlock()

	if p.closed {
		return p.closeDone
	}
	p.closed = true
	p.closeDone = make(chan struct{})
	logs.Infof("plugin %s process pool is closing", p.pluginName)
	if p.cancel != nil {
		p.cancel()
	}

	for _, proc := range p.procs {
		p.finishPrepareLocked(proc, ErrPoolClosed)
		if proc.state == stateRunning {
			p.closeProcessLocked(proc)
		}
	}

	done := p.closeDone
	go func() {
		p.wg.Wait()
		close(done)
	}()
	return done
}
