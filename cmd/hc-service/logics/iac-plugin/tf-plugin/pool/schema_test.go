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

package pool

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	pluginschema "hcm/cmd/hc-service/logics/iac-plugin/schema"
	"hcm/cmd/hc-service/logics/tfruntime/codec"
	"hcm/cmd/hc-service/logics/tfruntime/executor"
	coreplugin "hcm/pkg/api/core/plugin"
	dataplugin "hcm/pkg/api/data-service/plugin"
	dsset "hcm/pkg/client/data-service"
	"hcm/pkg/criteria/errf"
	tableplugin "hcm/pkg/dal/table/plugin"
	tabletypes "hcm/pkg/dal/table/types"
	"hcm/pkg/kit"
	"hcm/pkg/plugin/tfplugin5"
	restcli "hcm/pkg/rest/client"

	tfjson "github.com/hashicorp/terraform-json"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/zclconf/go-cty/cty"
)

type staticDiscovery struct{}

func (staticDiscovery) GetServers() ([]string, error) {
	return []string{"http://127.0.0.1"}, nil
}

type handlerHTTPClient struct {
	handler http.HandlerFunc
}

func (c *handlerHTTPClient) Do(req *http.Request) (*http.Response, error) {
	rec := httptest.NewRecorder()
	c.handler(rec, req)
	return rec.Result(), nil
}

func newMockSchemaManager(t *testing.T, current **coreplugin.PluginSchema, mu *sync.RWMutex) *pluginschema.SchemaManager {
	t.Helper()

	cli := dsset.NewClient(&restcli.Capability{
		Client: &handlerHTTPClient{handler: func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			req := new(dataplugin.IacPluginSchemaListReq)
			_ = json.NewDecoder(r.Body).Decode(req)

			mu.RLock()
			s := *current
			mu.RUnlock()

			var details []tableplugin.IacPluginSchemaTable
			if s != nil {
				row := tableplugin.IacPluginSchemaTable{
					ID:            "1",
					PluginName:    s.Plugin.Name,
					PluginVersion: s.Plugin.Version,
					SchemaHash:    s.SchemaHash,
				}
				if len(req.Fields) == 0 {
					raw, _ := json.Marshal(s.SchemaDetail)
					row.SchemaDetail = tabletypes.JsonField(raw)
				}
				details = []tableplugin.IacPluginSchemaTable{row}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code":    errf.OK,
				"message": "",
				"data":    &dataplugin.IacPluginSchemaListResult{Details: details},
			})
		}},
		Discover: staticDiscovery{},
	}, "v1")

	mgr := pluginschema.NewSchemaManager(cli, 0)
	t.Cleanup(mgr.Close)
	return mgr
}

func TestPluginPoolRuntimeSchemas(t *testing.T) {
	var mu sync.RWMutex
	cur := &coreplugin.PluginSchema{
		Plugin:     coreplugin.PluginInfo{Name: "tcloud", Version: "1.0.0"},
		SchemaHash: "sha256:v1",
		SchemaDetail: coreplugin.SchemaDetail{
			ProviderSchema: tfjson.ProviderSchema{
				ConfigSchema: &tfjson.Schema{
					Block: &tfjson.SchemaBlock{
						Attributes: map[string]*tfjson.SchemaAttribute{
							"secret_id": {AttributeType: cty.String, Required: true, Sensitive: true},
						},
					},
				},
				ResourceSchemas: map[string]*tfjson.Schema{
					"tcloud_vpc": {
						Block: &tfjson.SchemaBlock{
							Attributes: map[string]*tfjson.SchemaAttribute{
								"name": {AttributeType: cty.String, Optional: true},
							},
							NestedBlocks: map[string]*tfjson.SchemaBlockType{
								"subnet": {
									NestingMode: tfjson.SchemaNestingModeList,
									Block: &tfjson.SchemaBlock{
										Attributes: map[string]*tfjson.SchemaAttribute{
											"cidr": {AttributeType: cty.String, Required: true},
										},
									},
								},
							},
						},
					},
				},
				DataSourceSchemas: map[string]*tfjson.Schema{
					"tcloud_zones": {
						Block: &tfjson.SchemaBlock{
							Attributes: map[string]*tfjson.SchemaAttribute{
								"region": {AttributeType: cty.String, Optional: true},
							},
						},
					},
				},
			},
		},
	}

	p := pickPool(t, 2, 1)
	p.pluginName = "tcloud"
	p.pluginVersion = "1.0.0"
	p.execPath = "/bin/fake"
	p.schemaMgr = newMockSchemaManager(t, &cur, &mu)

	// 1. 同池并发与重复获取共享同一个只读 RuntimeSchemas 实例，并可直接用于 codec 编码。
	const workers = 6
	got := make([]*executor.RuntimeSchemas, workers)
	var wg sync.WaitGroup
	wg.Add(workers)
	for i := 0; i < workers; i++ {
		go func(idx int) {
			defer wg.Done()
			schemas, err := p.getRuntimeSchemas(kit.New())
			require.NoError(t, err)
			got[idx] = schemas
		}(i)
	}
	wg.Wait()

	first := got[0]
	require.NotNil(t, first)
	for i := 1; i < workers; i++ {
		assert.Same(t, first, got[i], "same pool should reuse the same RuntimeSchemas instance")
	}
	again, err := p.getRuntimeSchemas(kit.New())
	require.NoError(t, err)
	assert.Same(t, first, again)

	_, err = (codec.Codec{}).Encode(first.Provider, map[string]any{"secret_id": "ak"})
	require.NoError(t, err)
	_, err = (codec.Codec{}).Encode(first.Resources["tcloud_vpc"], map[string]any{
		"name":   "vpc-1",
		"subnet": []any{map[string]any{"cidr": "10.0.0.0/24"}},
	})
	require.NoError(t, err)
	_, err = (codec.Codec{}).Encode(first.DataSources["tcloud_zones"], map[string]any{"region": "ap-guangzhou"})
	require.NoError(t, err)

	// 2. 适配失败时不启动进程、不回退插件 RPC，且不缓存损坏结果。
	brokenPool := pickPool(t, 2, 1)
	brokenPool.pluginName = "tcloud"
	brokenPool.pluginVersion = "1.0.0"
	brokenPool.execPath = "/bin/fake"
	brokenPool.schemaMgr = p.schemaMgr

	mu.Lock()
	cur = &coreplugin.PluginSchema{
		Plugin:     coreplugin.PluginInfo{Name: "tcloud", Version: "1.0.0"},
		SchemaHash: "sha256:broken",
		SchemaDetail: coreplugin.SchemaDetail{
			ProviderSchema: tfjson.ProviderSchema{
				ConfigSchema: &tfjson.Schema{
					Block: &tfjson.SchemaBlock{
						NestedBlocks: map[string]*tfjson.SchemaBlockType{
							"bad": {NestingMode: "unknown", Block: &tfjson.SchemaBlock{}},
						},
					},
				},
			},
		},
	}
	mu.Unlock()

	manager, exec, err := brokenPool.startProcess(kit.New())
	require.Error(t, err)
	assert.ErrorContains(t, err, "adapt runtime schemas")
	assert.Nil(t, manager)
	assert.Nil(t, exec)
	assert.Nil(t, brokenPool.schemas)

	// 3. Schema 缺失时 startProcess 直接失败，不启动进程、不回退插件 RPC。
	mu.Lock()
	cur = nil
	mu.Unlock()

	manager, exec, err = brokenPool.startProcess(kit.New())
	require.Error(t, err)
	assert.ErrorContains(t, err, "get plugin schema")
	assert.Nil(t, manager)
	assert.Nil(t, exec)
}

// TestAdaptRuntimeSchemasRoundTrip 验证 tfplugin5 -> tfjson(JSON 落库格式) -> adaptRuntimeSchemas 的完整往返，
// 确保所有属性类型与 5 种嵌套块经适配后产出的 msgpack 字节与原始 tfplugin5.Schema 完全一致。
func TestAdaptRuntimeSchemasRoundTrip(t *testing.T) {
	origProvider := &tfplugin5.Schema{
		Version: 1,
		Block: &tfplugin5.Schema_Block{
			Attributes: []*tfplugin5.Schema_Attribute{
				{Name: "secret_id", Type: []byte(`"string"`), Required: true, Sensitive: true},
				{Name: "timeout", Type: []byte(`"number"`), Optional: true},
				{Name: "debug", Type: []byte(`"bool"`), Optional: true},
			},
		},
	}
	origResource := &tfplugin5.Schema{
		Version: 2,
		Block: &tfplugin5.Schema_Block{
			Attributes: []*tfplugin5.Schema_Attribute{
				{Name: "name", Type: []byte(`"string"`), Required: true},
				{Name: "count", Type: []byte(`"number"`), Optional: true},
				{Name: "enabled", Type: []byte(`"bool"`), Optional: true},
				{Name: "zones", Type: []byte(`["list","string"]`), Optional: true},
				{Name: "ports", Type: []byte(`["set","number"]`), Optional: true},
				{Name: "tags", Type: []byte(`["map","string"]`), Optional: true},
				{Name: "meta", Type: []byte(`["object",{"env":"string","tier":"number"}]`), Optional: true},
				{Name: "pair", Type: []byte(`["tuple",["string","bool"]]`), Optional: true},
				{Name: "rules", Type: []byte(`["list",["object",{"cidr":"string","labels":["map","string"]}]]`), Optional: true},
			},
			BlockTypes: []*tfplugin5.Schema_NestedBlock{
				{
					TypeName: "single_cfg",
					Nesting:  tfplugin5.Schema_NestedBlock_SINGLE,
					MinItems: 1,
					MaxItems: 1,
					Block: &tfplugin5.Schema_Block{
						Attributes: []*tfplugin5.Schema_Attribute{
							{Name: "id", Type: []byte(`"string"`), Required: true},
						},
						BlockTypes: []*tfplugin5.Schema_NestedBlock{
							{
								TypeName: "inner",
								Nesting:  tfplugin5.Schema_NestedBlock_LIST,
								Block: &tfplugin5.Schema_Block{
									Attributes: []*tfplugin5.Schema_Attribute{
										{Name: "key", Type: []byte(`"string"`), Optional: true},
									},
								},
							},
						},
					},
				},
				{
					TypeName: "list_cfg",
					Nesting:  tfplugin5.Schema_NestedBlock_LIST,
					Block: &tfplugin5.Schema_Block{
						Attributes: []*tfplugin5.Schema_Attribute{{Name: "v", Type: []byte(`"string"`)}},
					},
				},
				{
					TypeName: "set_cfg",
					Nesting:  tfplugin5.Schema_NestedBlock_SET,
					Block: &tfplugin5.Schema_Block{
						Attributes: []*tfplugin5.Schema_Attribute{{Name: "v", Type: []byte(`"string"`)}},
					},
				},
				{
					TypeName: "map_cfg",
					Nesting:  tfplugin5.Schema_NestedBlock_MAP,
					Block: &tfplugin5.Schema_Block{
						Attributes: []*tfplugin5.Schema_Attribute{{Name: "v", Type: []byte(`"string"`)}},
					},
				},
				{
					TypeName: "group_cfg",
					Nesting:  tfplugin5.Schema_NestedBlock_GROUP,
					Block: &tfplugin5.Schema_Block{
						Attributes: []*tfplugin5.Schema_Attribute{{Name: "v", Type: []byte(`"string"`)}},
					},
				},
				{
					TypeName: "empty_nested",
					Nesting:  tfplugin5.Schema_NestedBlock_SINGLE,
					Block:    &tfplugin5.Schema_Block{},
				},
			},
		},
	}

	// 模拟注册落库后的 JSON 载荷（含 unrelated dynamic 资源和空 block 嵌套块）。
	rawJSON := `{
		"provider": {
			"version": 1,
			"block": {
				"attributes": {
					"secret_id": {"type": "string", "required": true, "sensitive": true},
					"timeout": {"type": "number", "optional": true},
					"debug": {"type": "bool", "optional": true}
				}
			}
		},
		"resource_schemas": {
			"tcloud_complex": {
				"version": 2,
				"block": {
					"attributes": {
						"name": {"type": "string", "required": true},
						"count": {"type": "number", "optional": true},
						"enabled": {"type": "bool", "optional": true},
						"zones": {"type": ["list", "string"], "optional": true},
						"ports": {"type": ["set", "number"], "optional": true},
						"tags": {"type": ["map", "string"], "optional": true},
						"meta": {"type": ["object", {"env": "string", "tier": "number"}], "optional": true},
						"pair": {"type": ["tuple", ["string", "bool"]], "optional": true},
						"rules": {"type": ["list", ["object", {"cidr": "string", "labels": ["map", "string"]}]], "optional": true}
					},
					"block_types": {
						"single_cfg": {
							"nesting_mode": "single",
							"min_items": 1,
							"max_items": 1,
							"block": {
								"attributes": {"id": {"type": "string", "required": true}},
								"block_types": {
									"inner": {
										"nesting_mode": "list",
										"block": {"attributes": {"key": {"type": "string", "optional": true}}}
									}
								}
							}
						},
						"list_cfg": {"nesting_mode": "list", "block": {"attributes": {"v": {"type": "string"}}}},
						"set_cfg": {"nesting_mode": "set", "block": {"attributes": {"v": {"type": "string"}}}},
						"map_cfg": {"nesting_mode": "map", "block": {"attributes": {"v": {"type": "string"}}}},
						"group_cfg": {"nesting_mode": "group", "block": {"attributes": {"v": {"type": "string"}}}},
						"empty_nested": {"nesting_mode": "single"}
					}
				}
			},
			"tcloud_dynamic": {
				"version": 0,
				"block": {
					"attributes": {"raw": {"type": "dynamic", "optional": true}}
				}
			}
		}
	}`

	var detail coreplugin.SchemaDetail
	require.NoError(t, json.Unmarshal([]byte(rawJSON), &detail))

	adapted, err := adaptRuntimeSchemas(&coreplugin.PluginSchema{
		Plugin:       coreplugin.PluginInfo{Name: "tcloud", Version: "1.0.0"},
		SchemaHash:   "sha256:roundtrip",
		SchemaDetail: detail,
	})
	require.NoError(t, err)

	providerVal := map[string]any{"secret_id": "ak", "timeout": 30, "debug": true}
	origProvBytes, err := (codec.Codec{}).Encode(origProvider, providerVal)
	require.NoError(t, err)
	adaptedProvBytes, err := (codec.Codec{}).Encode(adapted.Provider, providerVal)
	require.NoError(t, err)
	assert.Equal(t, origProvBytes.GetMsgpack(), adaptedProvBytes.GetMsgpack())

	resVal := map[string]any{
		"name":    "res-1",
		"count":   3,
		"enabled": true,
		"zones":   []any{"ap-guangzhou-1", "ap-guangzhou-2"},
		"ports":   []any{80, 443},
		"tags":    map[string]any{"env": "prod"},
		"meta":    map[string]any{"env": "prod", "tier": 1},
		"pair":    []any{"ok", true},
		"rules":   []any{map[string]any{"cidr": "10.0.0.0/24", "labels": map[string]any{"k": "v"}}},
		"single_cfg": map[string]any{
			"id":    "s-1",
			"inner": []any{map[string]any{"key": "k1"}},
		},
		"list_cfg":     []any{map[string]any{"v": "l1"}},
		"set_cfg":      []any{map[string]any{"v": "s1"}},
		"map_cfg":      map[string]any{"m": map[string]any{"v": "m1"}},
		"group_cfg":    map[string]any{"v": "g1"},
		"empty_nested": map[string]any{},
	}
	origResBytes, err := (codec.Codec{}).Encode(origResource, resVal)
	require.NoError(t, err)
	adaptedResBytes, err := (codec.Codec{}).Encode(adapted.Resources["tcloud_complex"], resVal)
	require.NoError(t, err)
	assert.Equal(t, origResBytes.GetMsgpack(), adaptedResBytes.GetMsgpack())

	origDecoded, err := (codec.Codec{}).Decode(origResource, adaptedResBytes)
	require.NoError(t, err)
	adaptedDecoded, err := (codec.Codec{}).Decode(adapted.Resources["tcloud_complex"], origResBytes)
	require.NoError(t, err)
	assert.Equal(t, origDecoded, adaptedDecoded)

	// 无关资源的 dynamic 类型不阻断整个插件的适配，但在真正编码该资源时仍按 codec 规则拒绝。
	_, err = (codec.Codec{}).Encode(adapted.Resources["tcloud_dynamic"], map[string]any{})
	require.Error(t, err)
	assert.ErrorContains(t, err, "dynamic")
}
