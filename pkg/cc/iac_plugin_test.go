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

package cc

import (
	"testing"

	cvt "hcm/pkg/tools/converter"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

func TestIaCPluginPoolConfig_DrainRatio(t *testing.T) {
	tests := []struct {
		name string
		yaml string
		want float64
	}{
		{name: "omitted uses default", yaml: "{}", want: 0.33},
		{name: "explicit zero is preserved", yaml: "drainRatio: 0", want: 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := IaCPluginPoolConfig{}
			require.NoError(t, yaml.Unmarshal([]byte(tt.yaml), &cfg))
			cfg.trySetDefault()
			require.NoError(t, cfg.Validate())
			require.Equal(t, tt.want, cvt.PtrToVal(cfg.DrainRatio))
		})
	}
}
