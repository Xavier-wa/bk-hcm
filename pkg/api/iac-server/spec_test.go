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
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"hcm/pkg/api/core"
	cvt "hcm/pkg/tools/converter"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestUploadSpecJSONReqValidate(t *testing.T) {
	validModules := map[string]map[string]string{".": {"main.tf": `locals {}`}}
	require.NoError(t, (&UploadSpecJSONReq{Version: "v1.0.0_rc-1", Modules: validModules}).Validate())

	assert.Error(t, (&UploadSpecJSONReq{Version: "", Modules: validModules}).Validate())
	assert.Error(t, (&UploadSpecJSONReq{Version: strings.Repeat("a", 65), Modules: validModules}).Validate())
	assert.Error(t, (&UploadSpecJSONReq{Version: "v1/bad", Modules: validModules}).Validate())
	assert.Error(t, (&UploadSpecJSONReq{Version: "v1", Memo: cvt.ValToPtr(strings.Repeat("x", 256)),
		Modules: validModules}).Validate())
	assert.Error(t, (&UploadSpecJSONReq{Version: "v1"}).Validate())

	// 可选 tfstate：合法 JSON 对象与 null 放行，数组/字符串/非法 JSON 与超限体积拒绝。
	validWithState := &UploadSpecJSONReq{
		Version: "v1",
		Modules: validModules,
		Tfstate: json.RawMessage(`{"version":4,"resources":[]}`),
	}
	require.NoError(t, validWithState.Validate())
	assert.True(t, validWithState.HasTfstate())
	require.NoError(t, validWithState.ValidateTfstateSize(1024))
	assert.Error(t, validWithState.ValidateTfstateSize(10))

	nullState := &UploadSpecJSONReq{
		Version: "v1",
		Modules: validModules,
		Tfstate: json.RawMessage(`null`),
	}
	require.NoError(t, nullState.Validate())
	assert.False(t, nullState.HasTfstate())

	assert.Error(t, (&UploadSpecJSONReq{
		Version: "v1",
		Modules: validModules,
		Tfstate: json.RawMessage(`[1,2,3]`),
	}).Validate())
	assert.Error(t, (&UploadSpecJSONReq{
		Version: "v1",
		Modules: validModules,
		Tfstate: json.RawMessage(`{invalid`),
	}).Validate())
}

func TestListSpecAndNodesReqValidate(t *testing.T) {
	require.NoError(t, (&ListSpecReq{Page: &core.BasePage{Start: 0, Limit: 20}}).Validate())
	assert.Error(t, (&ListSpecReq{}).Validate())

	// level=0 合法
	require.NoError(t, (&ListSpecNodesReq{Level: cvt.ValToPtr(0)}).Validate())
	require.NoError(t, (&ListSpecNodesReq{Level: cvt.ValToPtr(1), NodeIDs: []string{"n1", "n2"}}).Validate())

	// 缺少 level、level < 0、node_ids 超 100 或含空串均非法
	assert.Error(t, (&ListSpecNodesReq{}).Validate())
	assert.Error(t, (&ListSpecNodesReq{Level: cvt.ValToPtr(-1)}).Validate())
	assert.Error(t, (&ListSpecNodesReq{Level: cvt.ValToPtr(0), NodeIDs: []string{""}}).Validate())

	tooMany := make([]string, 101)
	for i := range tooMany {
		tooMany[i] = fmt.Sprintf("id-%d", i)
	}
	assert.Error(t, (&ListSpecNodesReq{Level: cvt.ValToPtr(0), NodeIDs: tooMany}).Validate())
}

func TestExecuteSpecReqValidate(t *testing.T) {
	require.NoError(t, (&ExecuteSpecReq{Version: "v1.0.0"}).Validate())
	require.NoError(t, (&ExecuteSpecReq{Version: "v1.0.0", Vars: map[string]any{"env": "prod"}}).Validate())

	assert.Error(t, (&ExecuteSpecReq{}).Validate())
	assert.Error(t, (&ExecuteSpecReq{Version: "bad/ver"}).Validate())
	assert.Error(t, (&ExecuteSpecReq{Version: strings.Repeat("v", 65)}).Validate())
}
