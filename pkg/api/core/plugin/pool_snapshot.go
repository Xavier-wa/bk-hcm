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

package plugin

// PoolSnapshot 是单个插件进程池的只读路由快照，不包含原始配置或凭据。
type PoolSnapshot struct {
	// IdleProcess 未占槽数加上可认领的未绑定进程数。
	IdleProcess int `json:"idle_process"`
	// IdleInstances 存在可重配空闲进程的绑定实例 key 列表（已去重、已排序）。
	IdleInstances []string `json:"idle_instances,omitempty"`
	// Identities 可复用或未过期准备中的有效配置 key 到最高 inflight 的映射（准备中计 0）。
	Identities map[string]int `json:"identities,omitempty"`
	// Drainable 表示当前是否满足 P5 腾位资格。
	Drainable bool `json:"drainable"`
	// Inflight 为池内各进程 inflight 之和，仅供副本汇总 total_requests，不序列化。
	Inflight int `json:"-"`
}

// ReplicaSnapshot 是一个 hc-service 副本的进程池路由快照。
type ReplicaSnapshot struct {
	// UID 为副本服务注册使用的 uid，也是 etcd 快照键的后缀。
	UID string `json:"uid"`
	// Seq 在同一个 UID 内单调递增，初始值取进程启动时刻的纳秒时间戳。
	Seq int64 `json:"seq"`
	// URL 为副本地址，与服务发现注册的地址一致。
	URL string `json:"url"`
	// TotalRequests 为副本所有池的 inflight 之和。
	TotalRequests int `json:"total_requests"`
	// Pools 键为插件名。
	Pools map[string]PoolSnapshot `json:"pools"`
}
