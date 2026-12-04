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

import (
	"testing"

	"hcm/pkg/iac/specialvalue"

	"github.com/stretchr/testify/assert"
)

func TestListDataValidateResponse(t *testing.T) {
	clean := map[string]any{"id": "sg-1", "tags": map[string]any{"env": "prod"}}

	var nilList *ListData
	assert.NoError(t, nilList.ValidateResponse())
	assert.NoError(t, (&ListData{Items: []ListItem{{ImportID: "1", State: clean}}}).ValidateResponse())

	dirtyList := &ListData{Items: []ListItem{{ImportID: "1", State: map[string]any{"id": specialvalue.NewUnknown()}}}}
	err := dirtyList.ValidateResponse()
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "items[0].state.id")
}
