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

package iacproto

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"

	"hcm/pkg/api/core"
	coreiac "hcm/pkg/api/core/iac"
	"hcm/pkg/criteria/constant"
	"hcm/pkg/criteria/enumor"
	"hcm/pkg/criteria/validator"
	"hcm/pkg/runtime/filter"
)

var specVersionRegexp = regexp.MustCompile(constant.IacSpecVersionPattern)

// UploadSpecJSONReq application/json 模式上传 IaC Spec 请求。
type UploadSpecJSONReq struct {
	// Version Spec 版本号，长度 1-64，仅允许 [A-Za-z0-9._-]。
	Version string `json:"version" validate:"required"`
	// Memo 版本备注，可选，不超过 255 字符。
	Memo *string `json:"memo"`
	// Modules 模块源码映射，key 为模块目录（如 "."、"./modules/net"），value 为文件名到 .tf 内容映射。
	Modules map[string]map[string]string `json:"modules" validate:"required,min=1"`
	// Tfstate 可选的初始导入 v4 terraform.tfstate JSON 对象，仅空状态仓库允许携带。
	Tfstate json.RawMessage `json:"tfstate,omitempty"`
}

// Validate 校验 UploadSpecJSONReq。
func (req *UploadSpecJSONReq) Validate() error {
	if err := validator.Validate.Struct(req); err != nil {
		return err
	}
	if err := ValidateSpecVersion(req.Version); err != nil {
		return err
	}
	if err := ValidateSpecMemo(req.Memo); err != nil {
		return err
	}
	return req.validateTfstateFormat()
}

// HasTfstate 判断请求是否携带了非空且非 null 的 tfstate 载荷。
func (req *UploadSpecJSONReq) HasTfstate() bool {
	trimmed := bytes.TrimSpace(req.Tfstate)
	return len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null"))
}

// ValidateTfstateSize 校验可选 tfstate 载荷字节数不超过指定上限（maxBytes <= 0 时使用默认 32MB）。
func (req *UploadSpecJSONReq) ValidateTfstateSize(maxBytes int64) error {
	if !req.HasTfstate() {
		return nil
	}
	if maxBytes <= 0 {
		maxBytes = constant.DefaultIacSpecMaxTfstateBytes
	}
	if int64(len(req.Tfstate)) > maxBytes {
		return fmt.Errorf("tfstate size %d exceeds max limit %d", len(req.Tfstate), maxBytes)
	}
	return nil
}

// validateTfstateFormat 校验可选 tfstate 字段必须为合法 JSON 对象（不允许数组、字符串等非对象类型）。
func (req *UploadSpecJSONReq) validateTfstateFormat() error {
	if !req.HasTfstate() {
		return nil
	}
	trimmed := bytes.TrimSpace(req.Tfstate)
	if !json.Valid(trimmed) {
		return errors.New("tfstate must be valid json")
	}
	if trimmed[0] != '{' {
		return errors.New("tfstate must be a json object")
	}
	return nil
}

// ValidateSpecVersion 校验 Spec 版本号长度（1-64）及允许字符集（[A-Za-z0-9._-]）。
func ValidateSpecVersion(version string) error {
	if len(version) < constant.IacSpecVersionMinLen || len(version) > constant.IacSpecVersionMaxLen {
		return fmt.Errorf("version length must be between %d and %d characters",
			constant.IacSpecVersionMinLen, constant.IacSpecVersionMaxLen)
	}
	if !specVersionRegexp.MatchString(version) {
		return fmt.Errorf("version %q contains illegal characters, only [A-Za-z0-9._-] are allowed", version)
	}
	return nil
}

// ValidateSpecMemo 校验 Spec 版本备注长度不超过 255 字符。
func ValidateSpecMemo(memo *string) error {
	return validateOptionalMemo(memo)
}

// UploadSpecResp Spec 上传成功响应数据。
type UploadSpecResp struct {
	SpecID             string               `json:"spec_id"`
	RepositoryID       string               `json:"repository_id"`
	Version            string               `json:"version"`
	LatestVersion      string               `json:"latest_version"`
	Status             enumor.IacSpecStatus `json:"status"`
	ImportedStateCount int                  `json:"imported_state_count"`
}

// ListSpecReq 业务视角分页查询仓库下 Spec 版本列表请求。
type ListSpecReq struct {
	Filter *filter.Expression `json:"filter"`
	Page   *core.BasePage     `json:"page" validate:"required"`
}

// Validate 校验 ListSpecReq。
func (req *ListSpecReq) Validate() error {
	if err := validator.Validate.Struct(req); err != nil {
		return err
	}
	return req.Page.Validate(core.NewDefaultPageOption())
}

// ListSpecResp 业务视角分页查询仓库下 Spec 版本列表响应数据。
type ListSpecResp struct {
	Count   uint64            `json:"count,omitempty"`
	Details []coreiac.IacSpec `json:"details,omitempty"`
}

// GetSpecResp 查询单个 Spec 版本元数据详情响应数据。
type GetSpecResp = coreiac.IacSpec

// ListSpecNodesReq 按层级与可选节点 ID 投影查询 Spec 目录树节点请求。
type ListSpecNodesReq struct {
	// Level 目录层级（必填，根目录为 0，须 >= 0）。
	Level *int `json:"level" validate:"required"`
	// NodeIDs 可选点查节点 ID 列表，为空时返回该层全部节点，单次最多 100 个。
	NodeIDs []string `json:"node_ids"`
}

// Validate 校验 ListSpecNodesReq。
func (req *ListSpecNodesReq) Validate() error {
	if req.Level == nil {
		return errors.New("level is required")
	}
	if *req.Level < 0 {
		return fmt.Errorf("level must be >= 0, got %d", *req.Level)
	}
	if len(req.NodeIDs) > constant.IacSpecListNodesMaxIDs {
		return fmt.Errorf("node_ids count %d exceeds max limit %d",
			len(req.NodeIDs), constant.IacSpecListNodesMaxIDs)
	}
	for _, id := range req.NodeIDs {
		if id == "" {
			return errors.New("node_ids must not contain empty string")
		}
	}
	return nil
}

// SpecNodeMeta Spec 目录树节点投影元数据（不含 content 大字段）。
type SpecNodeMeta struct {
	ID              string                 `json:"id"`
	ParentID        string                 `json:"parent_id"`
	Level           int                    `json:"level"`
	NodeType        enumor.IacSpecNodeType `json:"node_type"`
	NodeName        string                 `json:"node_name"`
	ChildrenNodeIDs []string               `json:"children_node_ids,omitempty"`
	FileSize        int64                  `json:"file_size"`
}

// ListSpecNodesResp 按层级查询 Spec 目录树节点响应数据。
type ListSpecNodesResp struct {
	Details []SpecNodeMeta `json:"details"`
}

// GetSpecNodeFileResp 按节点主键读取单个 .tf 文件正文的响应数据。
type GetSpecNodeFileResp struct {
	SpecID   string                 `json:"spec_id"`
	ID       string                 `json:"id"`
	ParentID string                 `json:"parent_id"`
	Level    int                    `json:"level"`
	NodeType enumor.IacSpecNodeType `json:"node_type"`
	NodeName string                 `json:"node_name"`
	FileSize int64                  `json:"file_size"`
	Content  string                 `json:"content"`
}

// ExecuteSpecReq 业务视角按已上传版本触发 Spec 执行请求。
type ExecuteSpecReq struct {
	// Version 目标 Spec 版本号（必填，长度 1-64 且仅含 [A-Za-z0-9._-]）。
	Version string `json:"version" validate:"required"`
	// Mode 执行模式（可选，默认 plan_and_apply；枚举值：plan_only / plan_and_apply）。
	Mode enumor.RunMode `json:"mode,omitempty"`
	// Vars 传入根模块 variable 的运行期变量字典（可选）。
	Vars map[string]any `json:"vars,omitempty"`
}

// Validate 校验 ExecuteSpecReq。
func (req *ExecuteSpecReq) Validate() error {
	if err := validator.Validate.Struct(req); err != nil {
		return err
	}
	if err := ValidateSpecVersion(req.Version); err != nil {
		return err
	}
	if req.Mode != "" {
		return req.Mode.Validate()
	}
	return nil
}

// ExecuteSpecResp Spec 执行响应数据。
type ExecuteSpecResp struct {
	RunID                string          `json:"run_id"`
	Phase                enumor.RunPhase `json:"phase"`
	RepositoryID         string          `json:"repository_id"`
	SpecID               string          `json:"spec_id"`
	Version              string          `json:"version"`
	PlanTaskManagementID string          `json:"plan_task_mgmt_id,omitempty"`
	PlanFlowID           string          `json:"plan_flow_id,omitempty"`
}
