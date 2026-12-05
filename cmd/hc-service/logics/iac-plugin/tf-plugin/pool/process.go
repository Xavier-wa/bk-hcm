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
	"time"

	"hcm/cmd/hc-service/logics/tfruntime"
	"hcm/cmd/hc-service/logics/tfruntime/executor"
)

type procState string

const (
	stateStarting    procState = "starting"
	stateConfiguring procState = "configuring"
	stateRunning     procState = "running"
	stateClosing     procState = "closing"
)

type drainMode uint8

const (
	drainNone drainMode = iota
	drainUnbind
	drainRebuild
)

// prepare signals completion of a process start/configure operation.
type prepare struct {
	done              chan struct{}
	err               error
	deadline          time.Time
	providerInsKey    string
	providerInsID     string
	providerConfigKey string
	providerConfig    map[string]any
}

func newPrepare(deadline time.Time, req AcquireRequest) *prepare {
	return &prepare{
		done:              make(chan struct{}),
		deadline:          deadline,
		providerInsKey:    req.ProviderInsKey,
		providerInsID:     req.ProviderInsID,
		providerConfigKey: req.ProviderConfigKey,
		providerConfig:    req.Config,
	}
}

// pluginProcess represents a managed plugin process in the pool, guarded by poolLock.
type pluginProcess struct {
	id    uint64
	state procState
	// 绑定实例在首次配置成功后写入，即使清空当前配置也不变。实例 ID 只用于排查。
	providerInsKey    string
	providerInsID     string
	providerConfigKey string

	inflight  int
	drain     drainMode
	prep      *prepare
	createdAt time.Time
	idleSince time.Time
	manager   *tfruntime.ProcessManager
	exec      executor.Executor
}

func (proc *pluginProcess) Reusable(configKey string, maxLeases int) bool {
	return proc.state == stateRunning && proc.drain == drainNone && proc.inflight < maxLeases &&
		proc.providerConfigKey == configKey
}

func (proc *pluginProcess) idle() bool {
	return proc.state == stateRunning && proc.inflight == 0 && proc.drain == drainNone
}

func (proc *pluginProcess) unbound() bool {
	return proc.providerInsKey == "" && proc.prep == nil && proc.drain == drainNone &&
		(proc.state == stateStarting || proc.state == stateRunning)
}

func (proc *pluginProcess) exited() bool {
	exec, ok := proc.exec.(*executor.PluginExecutor)
	return ok && exec.Exited()
}
