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

// Package tfstate 提供 Terraform State v4 (.tfstate) 到平台 iac_state 记录的纯逻辑解析、
// 异常状态拦截、Provider 绑定反查、块级依赖展开与静态判环能力。
package tfstate

import (
	"encoding/json"

	"hcm/pkg/criteria/enumor"
	"hcm/pkg/iac/iacstate"
	"hcm/pkg/iacparser"
)

const (
	// tfstateVersionV4 是当前支持的 Terraform State 格式版本号（Terraform 0.12 ~ 1.x）。
	tfstateVersionV4 = 4
	// tfstateStatusTainted 标记已损坏待重建的实例状态，导入阶段直接拦截。
	tfstateStatusTainted = "tainted"
	// builtinProviderSource 是 Terraform CLI 内置虚拟 Provider 地址，平台不支持。
	builtinProviderSource = "terraform.io/builtin/terraform"
)

// ConvertInput 是将原始 v4 .tfstate 转换为平台状态记录的输入参数。
type ConvertInput struct {
	// RawTfstate 原始 terraform.tfstate JSON 字节流。
	RawTfstate []byte
	// ProviderBindings 同次上传由 iacparser.Inspect 提取出的 HCL Provider 绑定表。
	ProviderBindings map[iacparser.ProviderBindingKey]iacparser.ProviderBinding
	// ImportTargets 同次上传由 iacparser.Inspect 提取出的 HCL import 块目标资源地址列表。
	ImportTargets []string
}

// ConvertedState 表示拆行并展开依赖后的单条待落库 iac_state 记录。
type ConvertedState struct {
	// BlockID 标准实例级地址，如 `module.net["gz"].tencentcloud_subnet.app[0]`。
	BlockID string
	// Kind 状态类型（resource 或 data）。
	Kind enumor.IacStateKind
	// Current 正常生效实例的 StateObject（含 state、depends_on、plugin、plugin_instance_id 等）。
	Current *iacstate.StateObject
}

// ConvertResult 汇总转换后的全部实例状态记录（按 BlockID 字典序排列，保证落库顺序确定）。
type ConvertResult struct {
	Records []*ConvertedState
}

// rawTfstate 对应原生 Terraform State v4 顶层结构。
// 顶层的 outputs、check_results、serial、lineage、terraform_version 不进入平台 iac_state，解析时直接忽略。
type rawTfstate struct {
	Version   *int          `json:"version"`
	Resources []rawResource `json:"resources"`
}

// rawResource 对应 v4 .tfstate 中 resources 数组的单个资源块。
type rawResource struct {
	Module    string                `json:"module"`
	Mode      enumor.IacTfstateMode `json:"mode"`
	Type      string                `json:"type"`
	Name      string                `json:"name"`
	Provider  string                `json:"provider"`
	Instances []rawInstance         `json:"instances"`
}

// rawInstance 对应 resources[i].instances 中的单个资源实例。
type rawInstance struct {
	IndexKey       any             `json:"index_key"`
	SchemaVersion  uint64          `json:"schema_version"`
	Attributes     json.RawMessage `json:"attributes"`
	AttributesFlat json.RawMessage `json:"attributes_flat"`
	Private        string          `json:"private"`
	Identity       json.RawMessage `json:"identity"`
	Dependencies   []string        `json:"dependencies"`
	Status         string          `json:"status"`
	Deposed        string          `json:"deposed"`
}
