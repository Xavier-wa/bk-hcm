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
	"time"

	"hcm/cmd/hc-service/logics/tfruntime"
	"hcm/cmd/hc-service/logics/tfruntime/codec"
	"hcm/cmd/hc-service/logics/tfruntime/executor"
	"hcm/pkg/api/core"
	"hcm/pkg/criteria/constant"
	"hcm/pkg/kit"
	"hcm/pkg/logs"
)

func (p *PluginPool) startCreateLocked(prep *prepare) {
	p.procSeq++
	proc := &pluginProcess{id: p.procSeq, state: stateStarting, prep: prep, createdAt: p.now()}
	p.procs[proc.id] = proc

	p.wg.Add(1)
	go p.runCreate(proc)
}

func (p *PluginPool) startConfigureLocked(proc *pluginProcess, req AcquireRequest) {
	proc.provCfgKey = ""
	proc.state = stateConfiguring
	proc.prep = newPrepare(p.now().Add(p.cfg.ConfigureTimeout), req)
	p.wg.Add(1)
	go p.runConfigure(proc, proc.exec, proc.prep.providerConfig)
}

func (p *PluginPool) finishPrepareLocked(proc *pluginProcess, err error) {
	if proc.prep == nil {
		return
	}
	proc.prep.err = err
	proc.prep.providerConfig = nil
	close(proc.prep.done)
	proc.prep = nil
}

func (p *PluginPool) runCreate(proc *pluginProcess) {
	defer p.wg.Done()

	kt, cancel := p.taskKit(p.cfg.StartTimeout)
	defer cancel()

	manager, exec, err := p.startProcess(kt)
	p.finishCreate(proc, manager, exec, err, kt)
}

func (p *PluginPool) startProcess(kt *kit.Kit) (*tfruntime.ProcessManager, executor.Executor, error) {
	schemas, err := p.getRuntimeSchemas(kt)
	if err != nil {
		return nil, nil, err
	}

	manager := tfruntime.NewProcessManager(p.pluginName, p.execPath, nil, "", "")
	manager.SetValueCodec(codec.Codec{})
	manager.SetSchemas(schemas)
	manager.DisableShutdownWatch()

	exec, err := manager.Start(kt.Ctx)
	if err == nil && exec == nil {
		err = errors.New("start returned nil executor")
	}
	return manager, exec, err
}

func (p *PluginPool) finishCreate(proc *pluginProcess, manager *tfruntime.ProcessManager, exec executor.Executor,
	err error, kt *kit.Kit) {

	p.poolLock.Lock()
	defer p.poolLock.Unlock()

	proc.manager = manager
	proc.exec = exec

	switch {
	case err != nil:
		logs.Errorf("start plugin %s process %d failed, err: %v, rid: %s", p.pluginName, proc.id, err, kt.Rid)
		p.finishPrepareLocked(proc, fmt.Errorf("%w: start plugin %s process failed: %w", ErrPrepareFailed,
			p.pluginName, err))
		delete(p.procs, proc.id)

	case p.closed:
		p.finishPrepareLocked(proc, ErrPoolClosed)
		p.closeProcessLocked(proc)

	case proc.prep == nil:
		proc.state = stateRunning
		proc.idleSince = p.now()

	default:
		proc.state = stateConfiguring
		p.wg.Add(1)
		go p.runConfigure(proc, proc.exec, proc.prep.providerConfig)
	}
}

func (p *PluginPool) runConfigure(proc *pluginProcess, exec executor.Executor, providerConfig map[string]any) {
	defer p.wg.Done()

	kt, cancel := p.taskKit(p.cfg.ConfigureTimeout)
	defer cancel()

	_, err := exec.ConfigureProvider(kt.Ctx, providerConfig)
	p.finishConfigure(proc, err, kt)
}

func (p *PluginPool) finishConfigure(proc *pluginProcess, err error, kt *kit.Kit) {
	p.poolLock.Lock()
	defer p.poolLock.Unlock()

	if p.procs[proc.id] != proc {
		return
	}

	switch {
	case p.closed:
		p.finishPrepareLocked(proc, ErrPoolClosed)
		p.closeProcessLocked(proc)

	case err != nil:
		logs.Errorf("configure plugin %s process %d failed, err: %v, instance: %s, rid: %s", p.pluginName,
			proc.id, err, proc.prep.providerInsID, kt.Rid)
		p.finishPrepareLocked(proc, fmt.Errorf("configure plugin %s failed: %w", p.pluginName, err))
		p.closeProcessLocked(proc)

	default:
		if proc.provInsKey == "" {
			proc.provInsKey = proc.prep.provInsKey
			proc.providerInsID = proc.prep.providerInsID
		}
		proc.provCfgKey = proc.prep.provCfgKey
		proc.state = stateRunning
		proc.idleSince = p.now()
		p.finishPrepareLocked(proc, nil)
		logs.Infof("plugin %s process %d configured, instance: %s, rid: %s", p.pluginName, proc.id,
			proc.providerInsID, kt.Rid)
	}
}

func (p *PluginPool) closeProcessLocked(proc *pluginProcess) {
	if proc.state == stateClosing {
		return
	}
	proc.state = stateClosing
	proc.provCfgKey = ""

	if proc.manager == nil {
		p.finishClosedLocked(proc)
		return
	}

	p.wg.Add(1)
	go p.runClose(proc)
}

func (p *PluginPool) runClose(proc *pluginProcess) {
	defer p.wg.Done()

	kt := kit.New()
	err := proc.manager.CloseWithTimeout(p.cfg.GraceCloseTimeout)
	if !proc.exited() {
		logs.Warnf("close plugin process did not confirm exit, err: %v, plugin: %s, process: %d, rid: %s",
			err, p.pluginName, proc.id, kt.Rid)
		return
	}

	p.poolLock.Lock()
	defer p.poolLock.Unlock()

	if p.finishClosedLocked(proc) {
		logs.Infof("close plugin process success, plugin: %s, process: %d, rid: %s", p.pluginName, proc.id, kt.Rid)
	}
}

func (p *PluginPool) finishClosedLocked(proc *pluginProcess) bool {
	if p.procs[proc.id] != proc {
		return false
	}
	delete(p.procs, proc.id)

	if p.closed {
		p.finishPrepareLocked(proc, ErrPoolClosed)
		return true
	}
	// 关闭进程后重建
	if proc.state == stateClosing && (proc.prep != nil || proc.drain == drainRebuild) {
		p.startCreateLocked(proc.prep)
		proc.prep = nil
		return true
	}
	// 准备期间意外退出，通知请求
	if proc.prep != nil {
		p.finishPrepareLocked(proc, fmt.Errorf("%w: plugin %s process exited while preparing", ErrPrepareFailed,
			p.pluginName))
	}
	return true
}

func (p *PluginPool) taskKit(timeout time.Duration) (*kit.Kit, context.CancelFunc) {
	kt := core.NewBackendKit()
	ctx, cancel := context.WithTimeout(p.ctx, timeout)
	kt.Ctx = context.WithValue(ctx, constant.RidKey, kt.Rid)
	return kt, cancel
}
