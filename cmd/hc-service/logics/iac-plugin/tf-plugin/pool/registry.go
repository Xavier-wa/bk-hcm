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
	"fmt"
	"sync"
	"time"

	pluginschema "hcm/cmd/hc-service/logics/iac-plugin/schema"
	"hcm/cmd/hc-service/logics/iac-plugin/tf-plugin/discovery"
	"hcm/pkg/api/core"
	coreplugin "hcm/pkg/api/core/plugin"
	dsset "hcm/pkg/client/data-service"
	"hcm/pkg/criteria/constant"
	"hcm/pkg/criteria/enumor"
	"hcm/pkg/dal/dao/tools"
	"hcm/pkg/iacplugin"
	"hcm/pkg/kit"
	"hcm/pkg/logs"
	cvt "hcm/pkg/tools/converter"
)

// PluginRegistryOptions defines options for creating a PluginRegistry.
type PluginRegistryOptions struct {
	Pool              PoolConfig
	Overrides         map[string]PoolOverride
	CheckInterval     time.Duration
	MaxTotalProcesses int
	// UID 与 URL 是本副本服务注册使用的 uid 与地址，写入副本快照。
	UID string
	URL string
}

func (o PluginRegistryOptions) poolConfig(pluginName string) PoolConfig {
	if override, ok := o.Overrides[pluginName]; ok {
		return o.Pool.Override(override)
	}
	return o.Pool
}

func (o *PluginRegistryOptions) applyDefaultsAndValidate(entries map[string]discovery.PluginEntry) error {
	if o.CheckInterval <= 0 {
		return errors.New("registry check interval should be greater than 0")
	}
	if o.MaxTotalProcesses <= 0 {
		return errors.New("maxTotalProcesses should be greater than 0")
	}

	o.Pool.trySetDefault()
	if err := o.Pool.Validate(); err != nil {
		return fmt.Errorf("invalid pool config: %w", err)
	}
	for name := range o.Overrides {
		cfg := o.poolConfig(name)
		cfg.trySetDefault()
		if err := cfg.Validate(); err != nil {
			return fmt.Errorf("invalid pool config of plugin %s: %w", name, err)
		}
	}

	remaining := o.MaxTotalProcesses
	for name := range entries {
		maxProcesses := o.poolConfig(name).MaxProcesses
		if maxProcesses > remaining {
			return fmt.Errorf("sum of local plugin pool capacities exceeds maxTotalProcesses %d",
				o.MaxTotalProcesses)
		}
		remaining -= maxProcesses
	}
	return nil
}

// PluginRegistry manages process pools for all enabled local Terraform plugins on this replica.
type PluginRegistry struct {
	dataCli   *dsset.Client
	schemaMgr *pluginschema.SchemaManager
	entries   map[string]discovery.PluginEntry
	opts      PluginRegistryOptions

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup

	mu     sync.RWMutex
	pools  map[string]*PluginPool
	closed bool

	snapshot *snapshotManager
}

// NewPluginRegistry validates pool options and creates a PluginRegistry.
func NewPluginRegistry(dataCli *dsset.Client, schemaMgr *pluginschema.SchemaManager,
	entries map[string]discovery.PluginEntry, opts PluginRegistryOptions) (*PluginRegistry, error) {

	if dataCli == nil {
		return nil, errors.New("data service client should not be nil")
	}
	if schemaMgr == nil {
		return nil, errors.New("schema manager should not be nil")
	}
	if err := opts.applyDefaultsAndValidate(entries); err != nil {
		return nil, err
	}

	snapMgr, err := newSnapshotManager(opts.UID, opts.URL)
	if err != nil {
		return nil, fmt.Errorf("build initial pool snapshot failed: %w", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	return &PluginRegistry{
		dataCli:   dataCli,
		schemaMgr: schemaMgr,
		entries:   entries,
		opts:      opts,
		ctx:       ctx,
		cancel:    cancel,
		pools:     make(map[string]*PluginPool),
		snapshot:  snapMgr,
	}, nil
}

// Snapshot returns the cached replica snapshot seq and encoded JSON bytes.
// Callers must not modify the returned byte slice.
func (r *PluginRegistry) Snapshot() (int64, []byte) {
	return r.snapshot.get()
}

// RefreshSnapshot collects current pool snapshots, updates the cached replica snapshot if changed,
// and returns the latest seq and encoded JSON bytes.
func (r *PluginRegistry) RefreshSnapshot() (int64, []byte, error) {
	r.mu.RLock()
	snaps := make(map[string]coreplugin.PoolSnapshot, len(r.pools))
	for name, p := range r.pools {
		snaps[name] = p.Snapshot()
	}
	r.mu.RUnlock()

	return r.snapshot.rebuild(snaps)
}

// StartSync runs an initial sync and starts the background loop that creates or closes pools based on enabled plugins.
func (r *PluginRegistry) StartSync() {
	r.syncOnce()

	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return
	}

	r.wg.Add(1)
	go r.syncLoop()
}

// HasPlugin reports whether pluginName is a local Terraform plugin managed by this registry.
func (r *PluginRegistry) HasPlugin(pluginName string) bool {
	_, ok := r.entries[pluginName]
	return ok
}

// GetPool returns the process pool for pluginName, or ErrPluginNotEnabled if unavailable.
func (r *PluginRegistry) GetPool(pluginName string) (*PluginPool, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()

	p, ok := r.pools[pluginName]
	if !ok || p.isClosed() {
		return nil, ErrPluginNotEnabled
	}
	return p, nil
}

// Close stops background sync and closes all pools.
func (r *PluginRegistry) Close(ctx context.Context) error {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return nil
	}
	r.closed = true
	pools := r.pools
	r.pools = make(map[string]*PluginPool)
	r.mu.Unlock()

	r.cancel()
	r.wg.Wait()

	return r.closePools(ctx, pools)
}

func (r *PluginRegistry) syncLoop() {
	defer r.wg.Done()

	ticker := time.NewTicker(r.opts.CheckInterval)
	defer ticker.Stop()

	for {
		select {
		case <-r.ctx.Done():
			return
		case <-ticker.C:
			r.syncOnce()
		}
	}
}

func (r *PluginRegistry) syncOnce() {
	if len(r.entries) == 0 {
		return
	}

	kt := core.NewBackendKit()
	kt.Ctx = r.ctx

	expr := tools.ExpressionAnd(
		tools.RuleEqual("protocol", enumor.IaCPluginProtocolTFProvider),
		tools.RuleIn("plugin_name", cvt.MapKeyToSlice(r.entries)),
	)
	records, err := r.dataCli.Global.IaCPlugin.ListAll(kt, expr, nil)
	if err != nil {
		logs.Warnf("list tf plugins failed, skip pool sync this round, err: %v, rid: %s", err, kt.Rid)
		return
	}

	enabled, err := collectEnabledPlugins(records)
	if err != nil {
		logs.Warnf("find enabled tf plugins failed, skip pool sync this round, err: %v, rid: %s", err, kt.Rid)
		return
	}

	if err = r.syncPools(kt, enabled); err != nil {
		logs.Errorf("close pools failed, err: %v, rid: %s", err, kt.Rid)
	}
}

func (r *PluginRegistry) syncPools(kt *kit.Kit, enabled map[string]bool) error {
	r.createEnabledPools(kt, enabled)

	toClose := r.collectPoolsToClose(enabled)
	if len(toClose) == 0 {
		return nil
	}

	closeCtx, cancel := context.WithTimeout(r.ctx, constant.TFPluginPoolCloseTimeout)
	defer cancel()
	return r.closePools(closeCtx, toClose)
}

func (r *PluginRegistry) createEnabledPools(kt *kit.Kit, enabled map[string]bool) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.closed {
		return
	}

	for _, entry := range r.entries {
		if !enabled[entry.PluginName] || r.pools[entry.PluginName] != nil {
			continue
		}
		p, err := NewPluginPool(Options{
			PluginName:    entry.PluginName,
			PluginVersion: entry.PluginVersion,
			ExecPath:      entry.ExecPath,
			Config:        r.opts.poolConfig(entry.PluginName),
			SchemaManager: r.schemaMgr,
		})
		if err != nil {
			logs.Errorf("create pool of plugin %s failed, err: %v, rid: %s", entry.PluginName, err, kt.Rid)
			continue
		}

		r.pools[entry.PluginName] = p
		logs.Infof("created process pool of plugin %s@%s, rid: %s", entry.PluginName, entry.PluginVersion, kt.Rid)
	}
}

func (r *PluginRegistry) collectPoolsToClose(enabled map[string]bool) map[string]*PluginPool {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.closed {
		return nil
	}

	toClose := make(map[string]*PluginPool)
	for name, p := range r.pools {
		if !enabled[name] || p.isClosed() {
			toClose[name] = p
		}
	}
	return toClose
}

func (r *PluginRegistry) closePools(ctx context.Context, pools map[string]*PluginPool) error {
	if len(pools) == 0 {
		return nil
	}

	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		errs []error
	)
	for name, p := range pools {
		wg.Add(1)
		go func(name string, p *PluginPool) {
			defer wg.Done()
			if err := p.Close(ctx); err != nil {
				mu.Lock()
				errs = append(errs, fmt.Errorf("close pool of plugin %s: %w", name, err))
				mu.Unlock()
				return
			}
			r.mu.Lock()
			if r.pools[name] == p {
				delete(r.pools, name)
			}
			r.mu.Unlock()
		}(name, p)
	}
	wg.Wait()
	return errors.Join(errs...)
}

func collectEnabledPlugins(records []coreplugin.IaCPlugin) (map[string]bool, error) {
	completed := make(map[string][]coreplugin.IaCPlugin)
	for _, rec := range records {
		if rec.Protocol != enumor.IaCPluginProtocolTFProvider {
			continue
		}
		if rec.State != enumor.IaCPluginStateEnabled && rec.State != enumor.IaCPluginStateDisabled {
			continue
		}
		completed[rec.PluginName] = append(completed[rec.PluginName], rec)
	}

	enabled := make(map[string]bool)
	for name, recs := range completed {
		highest, err := iacplugin.Latest(recs)
		if err != nil {
			return nil, fmt.Errorf("plugin %s: %w", name, err)
		}
		if highest.State == enumor.IaCPluginStateEnabled {
			enabled[name] = true
		}
	}
	return enabled, nil
}
