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

package constant

import "time"

const (
	// TFPluginCoreProtocolVersion 是 go-plugin 自身的握手版本，与 Terraform 插件协议版本无关
	TFPluginCoreProtocolVersion = 1
	// TFPluginProtocolVersion 是当前接受的 Terraform 插件协议主版本
	// 协议 6 接入时另加常量
	TFPluginProtocolVersion = 5
	// TFPluginSchemaProtocolVersion 是 GetProviderSchema 对外文档的 protocol_version，不是插件握手主版本
	TFPluginSchemaProtocolVersion = "1.0"
	// TFPluginProviderName 是插件进程内的 dispense 名称
	// 协议 5 和协议 6 使用同一个名字，版本由 VersionedPlugins 的键区分
	// 该值必须与插件二进制注册的名字一致，官方 Provider 固定为 provider
	TFPluginProviderName = "provider"

	// TFPluginMagicCookieKey 与 TFPluginMagicCookieValue 是插件握手常量
	TFPluginMagicCookieKey   = "TF_PLUGIN_MAGIC_COOKIE"
	TFPluginMagicCookieValue = "d602bf8f470bc67ca7faa0386276bbdd4330efaf76d1a219cb4d6991ca9872b2"

	// TFPluginMaxGRPCMsgSize 是 gRPC 收发消息上限。
	TFPluginMaxGRPCMsgSize = 256 << 20

	// TFPluginStopProviderTimeout 是 StopProvider 的等待时间。超时后仍 Kill 进程，避免卡住服务退出。
	TFPluginStopProviderTimeout = 5 * time.Second

	// TFPluginDefaultMinPort 与 TFPluginDefaultMaxPort 是未配置端口范围时的握手端口。
	TFPluginDefaultMinPort = 40000
	TFPluginDefaultMaxPort = 40999

	// TFPluginDiagNoImportedResource 导入资源时插件返回空 Imported 列表的错误诊断文案。
	TFPluginDiagNoImportedResource = "provider returned no imported resource"
	// TFPluginDiagImportNonExistent 导入资源后 ReadResource 返回空状态（远端对象不存在）的错误诊断文案。
	TFPluginDiagImportNonExistent = "cannot import non-existent remote object"
	// TFPluginDiagNullDataSourceState 读取数据源时插件返回空状态的错误诊断文案。
	TFPluginDiagNullDataSourceState = "provider produced a null state for data source"
	// TFPluginDiagStateNotWhollyKnown 读取数据源返回的状态中仍包含未知值时的错误诊断文案。
	TFPluginDiagStateNotWhollyKnown = "provider produced a state value that is not wholly known"
)

// TF 插件进程池默认配置与超时常量
const (
	// DefaultTFPluginPoolMaxProcesses 进程池默认最大进程数
	DefaultTFPluginPoolMaxProcesses = 4
	// DefaultTFPluginPoolMaxLeasesPerProcess 单进程默认最大并发 lease 数
	DefaultTFPluginPoolMaxLeasesPerProcess = 4
	// DefaultTFPluginPoolStartTimeout 拉起插件进程默认超时时间
	DefaultTFPluginPoolStartTimeout = 30 * time.Second
	// DefaultTFPluginPoolConfigureTimeout 配置插件进程默认超时时间
	DefaultTFPluginPoolConfigureTimeout = 30 * time.Second
	// DefaultTFPluginPoolIdleReclaimTimeout 空闲进程回收默认超时时间
	DefaultTFPluginPoolIdleReclaimTimeout = 10 * time.Minute
	// DefaultTFPluginPoolCheckInterval 进程池内部巡检默认周期
	DefaultTFPluginPoolCheckInterval = 30 * time.Second
	// DefaultTFPluginPoolMinProcessAge is the minimum age for replacement or draining.
	DefaultTFPluginPoolMinProcessAge = 10 * time.Second
	// DefaultTFPluginPoolMaxProcessAge is the process rotation age before jitter.
	DefaultTFPluginPoolMaxProcessAge = 8 * time.Hour
	// DefaultTFPluginPoolGraceCloseTimeout is the grace period for in-flight RPCs to finish.
	DefaultTFPluginPoolGraceCloseTimeout = 10 * time.Second
	// DefaultTFPluginPoolDrainRatio is the fraction of occupied slots that may drain.
	DefaultTFPluginPoolDrainRatio = 0.33
	// DefaultTFPluginPoolSyncSeconds 同步已启用插件并建池/关池的默认周期（秒）
	DefaultTFPluginPoolSyncSeconds = 5

	// TFPluginPoolCloseTimeout 关闭进程池的最长等待时间
	TFPluginPoolCloseTimeout = 20 * time.Second
)

// TF 插件进程池副本快照与上报常量
const (
	// TFPluginPoolSnapshotKeyPrefix 各副本进程池快照在 etcd 中的路径前缀
	TFPluginPoolSnapshotKeyPrefix = "/hcm/iac-plugin/pool-snapshot/"
	// TFPluginPoolSnapshotLeaseTTL 快照在 etcd 中的租约秒数
	TFPluginPoolSnapshotLeaseTTL = 10
	// TFPluginPoolSnapshotReportInterval 周期性刷新并上报快照的间隔
	TFPluginPoolSnapshotReportInterval = time.Second
	// TFPluginPoolSnapshotRequestTimeout 快照上报单次 etcd 请求超时时间
	TFPluginPoolSnapshotRequestTimeout = 3 * time.Second
	// TFPluginPoolSnapshotReportSuccess 快照上报成功结果标签值
	TFPluginPoolSnapshotReportSuccess = "success"
	// TFPluginPoolSnapshotReportFailure 快照上报失败结果标签值
	TFPluginPoolSnapshotReportFailure = "failure"
)

// IaC 插件调用方副本路由常量
const (
	// IaCPluginReplicaRetryWindow 请求未执行时换副本重试的窗口，从第一次尝试开始计时
	IaCPluginReplicaRetryWindow = 10 * time.Second
	// IaCPluginReplicaBackoffMin 一轮副本都未执行时的指数退避初始基准时间
	IaCPluginReplicaBackoffMin = 50 * time.Millisecond
	// IaCPluginReplicaBackoffMax 一轮副本都未执行时的指数退避上限时间
	IaCPluginReplicaBackoffMax = time.Second
	// IaCPluginReplicaLoadTimeout 全量读取 etcd 快照的超时时间
	IaCPluginReplicaLoadTimeout = 3 * time.Second
	// IaCPluginReplicaReloadInterval 监听中断或全量读取失败后，重新读取并重建监听前的等待时间
	IaCPluginReplicaReloadInterval = time.Second
	// IaCPluginReplicaInitRetryInterval 路由器初始化 etcd 建连失败后的冷却时间
	IaCPluginReplicaInitRetryInterval = 5 * time.Second
	// IaCPluginReplicaOverloadMinRequests 副本总并发达到该阈值且超过集群均值 1.25 倍时，同配置亲和选址视为过载并尝试分流
	IaCPluginReplicaOverloadMinRequests = 100
)
