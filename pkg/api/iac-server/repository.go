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
	"errors"
	"fmt"
	"unicode/utf8"

	"hcm/pkg/api/core"
	coreiac "hcm/pkg/api/core/iac"
	"hcm/pkg/criteria/constant"
	"hcm/pkg/criteria/validator"
	"hcm/pkg/runtime/filter"
)

// CreateRepositoryReq 业务视角创建 IaC 仓库请求。
type CreateRepositoryReq struct {
	// Name 仓库名称，长度 1-128 字符，同业务内唯一。
	Name string `json:"name" validate:"required"`
	// Memo 仓库备注，可选，不超过 255 字符。
	Memo *string `json:"memo"`
}

// Validate 校验 CreateRepositoryReq。
func (req *CreateRepositoryReq) Validate() error {
	if err := validator.Validate.Struct(req); err != nil {
		return err
	}
	if err := validateRepoName(req.Name); err != nil {
		return err
	}
	return validateOptionalMemo(req.Memo)
}

// UpdateRepositoryReq 业务视角更新 IaC 仓库元数据请求。
type UpdateRepositoryReq struct {
	// Name 新仓库名称，可选；传入时长度须为 1-128 字符。
	Name *string `json:"name"`
	// Memo 新仓库备注，指针区分未传（nil 不改）与空串（"" 清空），长度不超过 255 字符。
	Memo *string `json:"memo"`
}

// Validate 校验 UpdateRepositoryReq，要求 name 与 memo 至少传入一项。
func (req *UpdateRepositoryReq) Validate() error {
	if req.Name == nil && req.Memo == nil {
		return errors.New("at least one of name or memo must be provided")
	}
	if req.Name != nil {
		if err := validateRepoName(*req.Name); err != nil {
			return err
		}
	}
	return validateOptionalMemo(req.Memo)
}

// ListRepositoryReq 业务视角分页查询 IaC 仓库列表请求。
type ListRepositoryReq struct {
	Filter *filter.Expression `json:"filter"`
	Page   *core.BasePage     `json:"page" validate:"required"`
}

// Validate 校验 ListRepositoryReq。
func (req *ListRepositoryReq) Validate() error {
	if err := validator.Validate.Struct(req); err != nil {
		return err
	}
	return req.Page.Validate(core.NewDefaultPageOption())
}

// ListRepositoryResp 业务视角分页查询 IaC 仓库列表响应数据。
type ListRepositoryResp struct {
	Count   uint64                  `json:"count,omitempty"`
	Details []coreiac.IacRepository `json:"details,omitempty"`
}

// validateRepoName 校验仓库名称长度在 [1, 128] 字符范围内。
func validateRepoName(name string) error {
	n := utf8.RuneCountInString(name)
	if n < constant.IacRepoNameMinLen || n > constant.IacRepoNameMaxLen {
		return fmt.Errorf("name length must be between %d and %d characters",
			constant.IacRepoNameMinLen, constant.IacRepoNameMaxLen)
	}
	return nil
}

// validateOptionalMemo 校验可选备注长度不超过 255 字符（允许 nil 或空串）。
func validateOptionalMemo(memo *string) error {
	if memo == nil {
		return nil
	}
	if utf8.RuneCountInString(*memo) > constant.IacMemoMaxLen {
		return fmt.Errorf("memo length must not exceed %d characters", constant.IacMemoMaxLen)
	}
	return nil
}
