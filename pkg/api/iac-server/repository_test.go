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
	"strings"
	"testing"

	"hcm/pkg/api/core"
	cvt "hcm/pkg/tools/converter"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCreateRepositoryReqValidate(t *testing.T) {
	require.NoError(t, (&CreateRepositoryReq{Name: "prod-web-stack", Memo: cvt.ValToPtr("memo")}).Validate())
	require.NoError(t, (&CreateRepositoryReq{Name: "a", Memo: cvt.ValToPtr("")}).Validate())
	require.NoError(t, (&CreateRepositoryReq{Name: strings.Repeat("a", 128)}).Validate())

	assert.Error(t, (&CreateRepositoryReq{Name: ""}).Validate())
	assert.Error(t, (&CreateRepositoryReq{Name: strings.Repeat("a", 129)}).Validate())
	assert.Error(t, (&CreateRepositoryReq{Name: "ok", Memo: cvt.ValToPtr(strings.Repeat("m", 256))}).Validate())
}

func TestUpdateRepositoryReqValidate(t *testing.T) {
	// 至少传一项
	assert.Error(t, (&UpdateRepositoryReq{}).Validate())
	// 仅传空串 memo 清空备注合法
	require.NoError(t, (&UpdateRepositoryReq{Memo: cvt.ValToPtr("")}).Validate())
	// 仅传合法 name 合法
	require.NoError(t, (&UpdateRepositoryReq{Name: cvt.ValToPtr("new-name")}).Validate())
	// name 传空串或超长非法
	assert.Error(t, (&UpdateRepositoryReq{Name: cvt.ValToPtr("")}).Validate())
	assert.Error(t, (&UpdateRepositoryReq{Name: cvt.ValToPtr(strings.Repeat("x", 129))}).Validate())
	// memo 超长非法
	assert.Error(t, (&UpdateRepositoryReq{Memo: cvt.ValToPtr(strings.Repeat("x", 256))}).Validate())
}

func TestListRepositoryReqValidate(t *testing.T) {
	require.NoError(t, (&ListRepositoryReq{Page: &core.BasePage{Start: 0, Limit: 20}}).Validate())
	assert.Error(t, (&ListRepositoryReq{}).Validate())
}
