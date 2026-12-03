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

package tfstate

import (
	"testing"

	"hcm/pkg/criteria/enumor"
	"hcm/pkg/iacparser"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func defaultTestBindings() map[iacparser.ProviderBindingKey]iacparser.ProviderBinding {
	return map[iacparser.ProviderBindingKey]iacparser.ProviderBinding{
		{Module: "", Plugin: "tencentcloud", Alias: ""}: {
			PluginInstanceID: "00000001",
			ProviderConfig:   map[string]any{"region": "ap-guangzhou"},
		},
		{Module: "", Plugin: "tencentcloud", Alias: "prod"}: {
			PluginInstanceID: "00000009",
			ProviderConfig:   map[string]any{"region": "ap-shanghai"},
		},
		{Module: "module.net", Plugin: "tencentcloud", Alias: ""}: {
			PluginInstanceID: "00000010",
		},
	}
}

func TestConvertEmptyResourcesAndIgnoreTopFields(t *testing.T) {
	raw := `{
		"version": 4,
		"terraform_version": "1.6.5",
		"serial": 12,
		"lineage": "abc-def",
		"outputs": {"vpc_id": {"value": "vpc-1"}},
		"check_results": [],
		"resources": []
	}`
	res, err := Convert(&ConvertInput{
		RawTfstate:       []byte(raw),
		ProviderBindings: defaultTestBindings(),
	})
	require.NoError(t, err)
	assert.Empty(t, res.Records)
}

func TestConvertFormatAndConflictRejections(t *testing.T) {
	cases := []struct {
		name          string
		raw           string
		importTargets []string
		keyword       string
	}{
		{
			name:    "reject non-v4 version",
			raw:     `{"version":3,"resources":[]}`,
			keyword: "only version 4 is supported",
		},
		{
			name: "reject legacy attributes_flat",
			raw: `{
				"version": 4,
				"resources": [{
					"mode": "managed", "type": "tencentcloud_vpc", "name": "main",
					"provider": "provider[\"registry.terraform.io/tencentcloudstack/tencentcloud\"]",
					"instances": [{"attributes_flat": {"id": "vpc-1"}}]
				}]
			}`,
			keyword: "attributes_flat",
		},
		{
			name: "reject unsupported mode",
			raw: `{
				"version": 4,
				"resources": [{
					"mode": "ephemeral", "type": "tencentcloud_vpc", "name": "main",
					"provider": "provider[\"registry.terraform.io/tencentcloudstack/tencentcloud\"]",
					"instances": [{"attributes": {"id": "vpc-1"}}]
				}]
			}`,
			keyword: "unsupported iac tfstate mode",
		},
		{
			name: "reject tainted instance",
			raw: `{
				"version": 4,
				"resources": [{
					"mode": "managed", "type": "tencentcloud_vpc", "name": "main",
					"provider": "provider[\"registry.terraform.io/tencentcloudstack/tencentcloud\"]",
					"instances": [{"status": "tainted", "attributes": {"id": "vpc-1"}}]
				}]
			}`,
			keyword: "tainted instance",
		},
		{
			name: "reject deposed instance",
			raw: `{
				"version": 4,
				"resources": [{
					"mode": "managed", "type": "tencentcloud_vpc", "name": "main",
					"provider": "provider[\"registry.terraform.io/tencentcloudstack/tencentcloud\"]",
					"instances": [{"deposed": "a1b2c3d4", "attributes": {"id": "vpc-1"}}]
				}]
			}`,
			keyword: "deposed instance",
		},
		{
			name: "reject duplicate block_id",
			raw: `{
				"version": 4,
				"resources": [{
					"mode": "managed", "type": "tencentcloud_vpc", "name": "main",
					"provider": "provider[\"registry.terraform.io/tencentcloudstack/tencentcloud\"]",
					"instances": [
						{"index_key": 0, "attributes": {"id": "vpc-1"}},
						{"index_key": 0, "attributes": {"id": "vpc-2"}}
					]
				}]
			}`,
			keyword: "duplicate resource instance",
		},
		{
			name: "reject conflict with HCL import block",
			raw: `{
				"version": 4,
				"resources": [{
					"mode": "managed", "type": "tencentcloud_vpc", "name": "main",
					"provider": "provider[\"registry.terraform.io/tencentcloudstack/tencentcloud\"]",
					"instances": [{"attributes": {"id": "vpc-1"}}]
				}]
			}`,
			importTargets: []string{"tencentcloud_vpc.main"},
			keyword:       "conflicts with HCL import block",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Convert(&ConvertInput{
				RawTfstate:       []byte(tc.raw),
				ProviderBindings: defaultTestBindings(),
				ImportTargets:    tc.importTargets,
			})
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.keyword)
		})
	}
}

func TestConvertProviderResolutionAndRejections(t *testing.T) {
	t.Run("resolve root default, aliased passthrough, submodule provider and orphan resource", func(t *testing.T) {
		raw := `{
			"version": 4,
			"resources": [
				{
					"mode": "managed", "type": "tencentcloud_vpc", "name": "orphan_vpc",
					"provider": "provider[\"registry.terraform.io/tencentcloudstack/tencentcloud\"]",
					"instances": [{"attributes": {"id": "vpc-001"}, "private": "bnVsbA=="}]
				},
				{
					"module": "module.app",
					"mode": "data", "type": "tencentcloud_availability_zones", "name": "az",
					"provider": "provider[\"registry.terraform.io/tencentcloudstack/tencentcloud\"].prod",
					"instances": [{"attributes": {"zones": ["ap-shanghai-1"]}}]
				},
				{
					"module": "module.net",
					"mode": "managed", "type": "tencentcloud_subnet", "name": "sub",
					"provider": "module.net.provider[\"registry.terraform.io/tencentcloudstack/tencentcloud\"]",
					"instances": [{"attributes": {"id": "subnet-1"}, "identity": {"id": "subnet-1"}}]
				}
			]
		}`
		res, err := Convert(&ConvertInput{
			RawTfstate:       []byte(raw),
			ProviderBindings: defaultTestBindings(),
		})
		require.NoError(t, err)
		require.Len(t, res.Records, 3)

		byID := make(map[string]*ConvertedState, len(res.Records))
		for _, r := range res.Records {
			byID[r.BlockID] = r
		}

		vpc := byID["tencentcloud_vpc.orphan_vpc"]
		require.NotNil(t, vpc)
		assert.Equal(t, enumor.IacStateKindResource, vpc.Kind)
		assert.Equal(t, "tencentcloud", vpc.Current.Plugin)
		assert.Equal(t, "00000001", vpc.Current.PluginInstanceID)
		assert.Equal(t, "bnVsbA==", vpc.Current.Private)
		assert.Equal(t, map[string]any{"region": "ap-guangzhou"}, vpc.Current.ProviderConfig)

		az := byID["module.app.data.tencentcloud_availability_zones.az"]
		require.NotNil(t, az)
		assert.Equal(t, enumor.IacStateKindData, az.Kind)
		assert.Equal(t, "00000009", az.Current.PluginInstanceID)

		sub := byID["module.net.tencentcloud_subnet.sub"]
		require.NotNil(t, sub)
		assert.Equal(t, "00000010", sub.Current.PluginInstanceID)
		assert.Equal(t, map[string]any{"id": "subnet-1"}, sub.Current.Identity)
	})

	t.Run("reject builtin provider", func(t *testing.T) {
		raw := `{
			"version": 4,
			"resources": [{
				"mode": "managed", "type": "terraform_data", "name": "trigger",
				"provider": "provider[\"terraform.io/builtin/terraform\"]",
				"instances": [{"attributes": {"id": "1"}}]
			}]
		}`
		_, err := Convert(&ConvertInput{
			RawTfstate:       []byte(raw),
			ProviderBindings: defaultTestBindings(),
		})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "builtin provider")
	})

	t.Run("reject missing provider binding or dynamic plugin_instance_id", func(t *testing.T) {
		rawMissingAlias := `{
			"version": 4,
			"resources": [{
				"mode": "managed", "type": "tencentcloud_vpc", "name": "main",
				"provider": "provider[\"registry.terraform.io/tencentcloudstack/tencentcloud\"].unknown",
				"instances": [{"attributes": {"id": "vpc-1"}}]
			}]
		}`
		_, err := Convert(&ConvertInput{
			RawTfstate:       []byte(rawMissingAlias),
			ProviderBindings: defaultTestBindings(),
		})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "no matching provider block")

		dynBindings := map[iacparser.ProviderBindingKey]iacparser.ProviderBinding{
			{Module: "", Plugin: "tencentcloud", Alias: ""}: {
				PluginInstanceID:     "",
				ProviderPendingExprs: map[string]string{"plugin_instance_id": "var.inst_id"},
			},
		}
		rawDefault := `{
			"version": 4,
			"resources": [{
				"mode": "managed", "type": "tencentcloud_vpc", "name": "main",
				"provider": "provider[\"registry.terraform.io/tencentcloudstack/tencentcloud\"]",
				"instances": [{"attributes": {"id": "vpc-1"}}]
			}]
		}`
		_, err = Convert(&ConvertInput{
			RawTfstate:       []byte(rawDefault),
			ProviderBindings: dynBindings,
		})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "plugin_instance_id is missing or non-static")
	})
}

func TestConvertDependenciesExpansionAndCycleDetection(t *testing.T) {
	t.Run("narrow by module prefix from deep to shallow and fallback to full set across modules", func(t *testing.T) {
		raw := `{
			"version": 4,
			"resources": [
				{
					"mode": "managed", "type": "tencentcloud_security_group", "name": "sg",
					"provider": "provider[\"registry.terraform.io/tencentcloudstack/tencentcloud\"]",
					"instances": [
						{"index_key": 0, "attributes": {"id": "sg-0"}},
						{"index_key": 1, "attributes": {"id": "sg-1"}}
					]
				},
				{
					"module": "module.net[\"gz\"]",
					"mode": "managed", "type": "tencentcloud_vpc", "name": "main",
					"provider": "provider[\"registry.terraform.io/tencentcloudstack/tencentcloud\"]",
					"instances": [{"attributes": {"id": "vpc-gz"}}]
				},
				{
					"module": "module.net[\"sh\"]",
					"mode": "managed", "type": "tencentcloud_vpc", "name": "main",
					"provider": "provider[\"registry.terraform.io/tencentcloudstack/tencentcloud\"]",
					"instances": [{"attributes": {"id": "vpc-sh"}}]
				},
				{
					"module": "module.net[\"gz\"]",
					"mode": "managed", "type": "tencentcloud_subnet", "name": "app",
					"provider": "provider[\"registry.terraform.io/tencentcloudstack/tencentcloud\"]",
					"instances": [{
						"index_key": "az1",
						"attributes": {"id": "sub-gz-az1"},
						"dependencies": [
							"module.net.tencentcloud_vpc.main",
							"tencentcloud_security_group.sg",
							"nonexistent.resource.ghost"
						]
					}]
				},
				{
					"module": "module.net[\"gz\"].module.tier[0]",
					"mode": "managed", "type": "tencentcloud_route_table", "name": "rt",
					"provider": "provider[\"registry.terraform.io/tencentcloudstack/tencentcloud\"]",
					"instances": [{
						"index_key": "pub",
						"attributes": {"id": "rt-gz-pub"},
						"dependencies": ["module.net.tencentcloud_vpc.main"]
					}]
				},
				{
					"mode": "managed", "type": "tencentcloud_instance", "name": "web",
					"provider": "provider[\"registry.terraform.io/tencentcloudstack/tencentcloud\"]",
					"instances": [{
						"index_key": 0,
						"attributes": {"id": "ins-0"},
						"dependencies": ["module.net.tencentcloud_vpc.main", "tencentcloud_instance.web"]
					}]
				}
			]
		}`

		res, err := Convert(&ConvertInput{
			RawTfstate:       []byte(raw),
			ProviderBindings: defaultTestBindings(),
		})
		require.NoError(t, err)

		byID := make(map[string]*ConvertedState, len(res.Records))
		for _, r := range res.Records {
			byID[r.BlockID] = r
		}

		// 1. 同模块收窄到 gz，跨根模块 sg 兜底全集，不存在的 ghost 被清洗。
		sub := byID[`module.net["gz"].tencentcloud_subnet.app["az1"]`]
		require.NotNil(t, sub)
		assert.Equal(t, []string{
			`module.net["gz"].tencentcloud_vpc.main`,
			`tencentcloud_security_group.sg[0]`,
			`tencentcloud_security_group.sg[1]`,
		}, sub.Current.DependsOn)

		// 2. 嵌套子模块由深到浅回退命中祖先前缀 module.net["gz"].。
		rt := byID[`module.net["gz"].module.tier[0].tencentcloud_route_table.rt["pub"]`]
		require.NotNil(t, rt)
		assert.Equal(t, []string{`module.net["gz"].tencentcloud_vpc.main`}, rt.Current.DependsOn)

		// 3. 根模块跨模块引用兜底全展开，且指向自身的 tencentcloud_instance.web[0] 被剔除。
		web := byID[`tencentcloud_instance.web[0]`]
		require.NotNil(t, web)
		assert.Equal(t, []string{
			`module.net["gz"].tencentcloud_vpc.main`,
			`module.net["sh"].tencentcloud_vpc.main`,
		}, web.Current.DependsOn)
	})

	t.Run("detect static dependency cycle", func(t *testing.T) {
		raw := `{
			"version": 4,
			"resources": [
				{
					"mode": "managed", "type": "tencentcloud_vpc", "name": "a",
					"provider": "provider[\"registry.terraform.io/tencentcloudstack/tencentcloud\"]",
					"instances": [{"attributes": {"id": "vpc-a"}, "dependencies": ["tencentcloud_vpc.b"]}]
				},
				{
					"mode": "managed", "type": "tencentcloud_vpc", "name": "b",
					"provider": "provider[\"registry.terraform.io/tencentcloudstack/tencentcloud\"]",
					"instances": [{"attributes": {"id": "vpc-b"}, "dependencies": ["tencentcloud_vpc.a"]}]
				}
			]
		}`
		_, err := Convert(&ConvertInput{
			RawTfstate:       []byte(raw),
			ProviderBindings: defaultTestBindings(),
		})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "static dependency cycle")
	})
}
