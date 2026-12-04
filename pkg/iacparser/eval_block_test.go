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

package iacparser

import (
	"testing"

	"hcm/pkg/criteria/constant"
	"hcm/pkg/iac/specialvalue"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// buildHostEvalReq 构造 bkcmdb_host 节点的 EvalBlock 测试请求。
func buildHostEvalReq() *EvalReq {
	return &EvalReq{
		Config: map[string]any{
			"operator": "user",
			"tags": []any{
				map[string]any{"key": "subnet_id", "value": nil},
			},
		},
		PendingExprs: map[string]string{
			"bk_host_innerip": "module.app.tencentcloud_instance.web.private_ip",
			"bk_biz_id":       "tostring(data.bkcmdb_biz.target.bk_biz_id)",
			"tags[0].value":   "module.network.tencentcloud_subnet.app.id",
		},
		DependencyStates: map[string]map[string]any{
			"data.bkcmdb_biz.target":                 {"bk_biz_id": float64(213)},
			"module.network.tencentcloud_subnet.app": {"id": "subnet-demo-01"},
			"module.app.tencentcloud_instance.web":   {"id": "ins-001", "private_ip": "127.0.0.1"},
		},
	}
}

// buildMultiInstanceEvalReq 构造带 count/for_each 实例下标引用和嵌套 slice/map 路径回填的 EvalReq。
func buildMultiInstanceEvalReq() *EvalReq {
	return &EvalReq{
		Config: map[string]any{
			"fields": []map[string]any{
				{"key": "vpc_gz", "value": nil},
			},
			"arr_leaf": []any{"placeholder"},
		},
		PendingExprs: map[string]string{
			"subnets":         "[tencentcloud_subnet.sub[0].id, tencentcloud_subnet.sub[1].id]",
			"fields[0].value": `module.vpc["gz"].tencentcloud_vpc.main.id`,
			"biz_num":         "data.bkcmdb_biz.target.bk_biz_id",
			"arr_leaf[0]":     "tencentcloud_subnet.sub[0].id",
		},
		DependencyStates: map[string]map[string]any{
			"tencentcloud_subnet.sub[0]":             {"id": "sub-0"},
			"tencentcloud_subnet.sub[1]":             {"id": "sub-1"},
			`module.vpc["gz"].tencentcloud_vpc.main`: {"id": "vpc-gz-001"},
			"data.bkcmdb_biz.target":                 {"bk_biz_id": 213},
		},
	}
}

// buildMapPathsEvalReq 构造含 '.'、纯数字、转义字符与嵌套 Map 对象的 EvalReq。
func buildMapPathsEvalReq() *EvalReq {
	return &EvalReq{
		Config: map[string]any{
			"tags": map[string]any{
				"app.k8s.io/name": nil,
				"8080":            nil,
				`a"b\c`:           nil,
				"${literal}":      nil,
			},
			"labels_map": map[string]any{
				"env.prod": map[string]any{
					"value": nil,
				},
			},
		},
		PendingExprs: map[string]string{
			`tags["app.k8s.io/name"]`:         "tencentcloud_vpc.main.id",
			`tags["8080"]`:                    "tencentcloud_vpc.main.id",
			`tags["a\"b\\c"]`:                 "tencentcloud_vpc.main.id",
			`tags["${literal}"]`:              "tencentcloud_vpc.main.id",
			`labels_map["env.prod"]["value"]`: "tencentcloud_vpc.main.id",
		},
		DependencyStates: map[string]map[string]any{
			"tencentcloud_vpc.main": {"id": "vpc-special"},
		},
	}
}

// TestParser_EvalBlock_MapPaths 测试含 '.'、纯数字、转义字符及嵌套 Map 对象的回填，以及非法 Map/Slice 路径报错。
func TestParser_EvalBlock_MapPaths(t *testing.T) {
	parser := NewParser()
	out, err := parser.EvalBlock(buildMapPathsEvalReq())
	assert.NoError(t, err)
	require.NotNil(t, out)
	assert.Empty(t, out.UnknownPaths)
	assert.Equal(t, map[string]any{
		"tags": map[string]any{
			"app.k8s.io/name": "vpc-special",
			"8080":            "vpc-special",
			`a"b\c`:           "vpc-special",
			"${literal}":      "vpc-special",
		},
		"labels_map": map[string]any{
			"env.prod": map[string]any{"value": "vpc-special"},
		},
	}, out.Config)

	vpcDeps := map[string]map[string]any{"tencentcloud_vpc.main": {"id": "vpc-1"}}
	errCases := []struct {
		name        string
		req         *EvalReq
		errContains string
	}{
		{
			name: "field path slice index on map container rejected",
			req: &EvalReq{
				Config:           map[string]any{"labels_map": map[string]any{"0": nil}},
				PendingExprs:     map[string]string{"labels_map[0]": "tencentcloud_vpc.main.id"},
				DependencyStates: vpcDeps,
			},
			errContains: "expected []any",
		},
		{
			name: "field path map key on slice container rejected",
			req: &EvalReq{
				Config:           map[string]any{"tags": []any{map[string]any{"value": nil}}},
				PendingExprs:     map[string]string{`tags["0"].value`: "tencentcloud_vpc.main.id"},
				DependencyStates: vpcDeps,
			},
			errContains: "expected map",
		},
		{
			name: "field path with invalid bracket syntax rejected",
			req: &EvalReq{
				Config:           map[string]any{"tags": map[string]any{}},
				PendingExprs:     map[string]string{`tags["unclosed`: "tencentcloud_vpc.main.id"},
				DependencyStates: vpcDeps,
			},
			errContains: "invalid bracket",
		},
	}
	for _, tc := range errCases {
		t.Run(tc.name, func(t *testing.T) {
			res, e := parser.EvalBlock(tc.req)
			assert.Error(t, e)
			assert.Nil(t, res)
			assert.Contains(t, e.Error(), tc.errContains)
		})
	}
}

// TestParser_EvalBlock 测试阶段二根据上游输出计算 PendingExprs、按路径回填 Config，以及不修改入参 req.Config。
func TestParser_EvalBlock(t *testing.T) {
	testCases := []struct {
		name       string
		req        *EvalReq
		wantConfig map[string]any
		verifyFn   func(t *testing.T, req *EvalReq, out map[string]any)
	}{
		{
			name: "eval pending expressions with builtin tostring, structured-path backfill, and deep-copy isolation",
			req:  buildHostEvalReq(),
			wantConfig: map[string]any{
				"bk_host_innerip": "127.0.0.1",
				"bk_biz_id":       "213",
				"operator":        "user",
				"tags": []any{
					map[string]any{"key": "subnet_id", "value": "subnet-demo-01"},
				},
			},
			verifyFn: func(t *testing.T, req *EvalReq, out map[string]any) {
				// 确认 EvalBlock 不会改掉调用方传进来的 req.Config
				origTags := req.Config["tags"].([]any)
				origItem := origTags[0].(map[string]any)
				assert.Nil(t, origItem["value"])
				_, existsInOrig := req.Config["bk_host_innerip"]
				assert.False(t, existsInOrig)
			},
		},
		{
			name: "eval cross-module reference with modules and resources named module",
			req: &EvalReq{
				Config:       map[string]any{"name": "app-subnet"},
				PendingExprs: map[string]string{"vpc_id": "module.network.module.module.tencentcloud_vpc.module.id"},
				DependencyStates: map[string]map[string]any{
					"module.network.module.module.tencentcloud_vpc.module": {"id": "vpc-mod-001"},
				},
			},
			wantConfig: map[string]any{"name": "app-subnet", "vpc_id": "vpc-mod-001"},
		},
		{
			name: "eval multi-instance count and for_each subscripts with slice map backfill",
			req:  buildMultiInstanceEvalReq(),
			wantConfig: map[string]any{
				"subnets":  []any{"sub-0", "sub-1"},
				"biz_num":  int64(213),
				"arr_leaf": []any{"sub-0"},
				"fields": []map[string]any{
					{"key": "vpc_gz", "value": "vpc-gz-001"},
				},
			},
		},
		{
			name:       "empty PendingExprs returns deep-copied Config immediately",
			req:        &EvalReq{Config: map[string]any{"a": "b"}, PendingExprs: nil},
			wantConfig: map[string]any{"a": "b"},
		},
	}

	parser := NewParser()
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			res, err := parser.EvalBlock(tc.req)
			assert.NoError(t, err)
			require.NotNil(t, res)
			assert.Equal(t, tc.wantConfig, res.Config)
			assert.Empty(t, res.UnknownPaths)
			if tc.verifyFn != nil {
				tc.verifyFn(t, tc.req, res.Config)
			}
		})
	}
}

// TestParser_EvalBlock_ValidationAndPathErrors 测试 DependencyStates 缺少依赖节点或属性、回填路径越界或容器类型不匹配的报错。
func TestParser_EvalBlock_ValidationAndPathErrors(t *testing.T) {
	subDeps := map[string]map[string]any{"module.network.tencentcloud_subnet.app": {"id": "subnet-1"}}
	testCases := []struct {
		name        string
		req         *EvalReq
		errContains string
	}{
		{name: "nil EvalReq rejected", req: nil, errContains: "nil"},
		{
			name: "missing dependency block_id in DependencyStates",
			req: &EvalReq{
				Config:           map[string]any{"name": "app"},
				PendingExprs:     map[string]string{"vpc_id": "module.network.import.tencentcloud_vpc.existing.id"},
				DependencyStates: map[string]map[string]any{},
			},
			errContains: "module.network.import.tencentcloud_vpc.existing",
		},
		{
			name: "missing attribute in dependency state",
			req: &EvalReq{
				Config:       map[string]any{"name": "app"},
				PendingExprs: map[string]string{"vpc_id": "module.network.import.tencentcloud_vpc.existing.id"},
				DependencyStates: map[string]map[string]any{
					"module.network.import.tencentcloud_vpc.existing": {"name": "only-name-no-id"},
				},
			},
			errContains: "id",
		},
		{
			name: "field path slice index out of bounds",
			req: &EvalReq{
				Config:           map[string]any{"tags": []any{map[string]any{"key": "subnet_id", "value": nil}}},
				PendingExprs:     map[string]string{"tags[5].value": "module.network.tencentcloud_subnet.app.id"},
				DependencyStates: subDeps,
			},
			errContains: "out of bounds",
		},
		{
			name: "field path container type mismatch",
			req: &EvalReq{
				Config:           map[string]any{"tags": "not-a-slice"},
				PendingExprs:     map[string]string{"tags[0].value": "module.network.tencentcloud_subnet.app.id"},
				DependencyStates: subDeps,
			},
			errContains: "expected slice",
		},
	}

	parser := NewParser()
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			out, err := parser.EvalBlock(tc.req)
			assert.Error(t, err)
			assert.Nil(t, out)
			assert.Contains(t, err.Error(), tc.errContains)
		})
	}
}

// TestParser_EvalBlock_ForbiddenFunctions 测试 EvalBlock 阶段拦截 file、templatefile 等禁用函数。
func TestParser_EvalBlock_ForbiddenFunctions(t *testing.T) {
	testCases := []struct {
		name        string
		req         *EvalReq
		errContains string
	}{
		{
			name: "forbidden file function call rejected",
			req: &EvalReq{
				Config:           map[string]any{},
				PendingExprs:     map[string]string{"content": `file("config.txt")`},
				DependencyStates: map[string]map[string]any{},
			},
			errContains: "file",
		},
		{
			name: "forbidden templatefile function call rejected",
			req: &EvalReq{
				Config:           map[string]any{},
				PendingExprs:     map[string]string{"content": `templatefile("config.tpl", {})`},
				DependencyStates: map[string]map[string]any{},
			},
			errContains: "templatefile",
		},
	}

	parser := NewParser()
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			out, err := parser.EvalBlock(tc.req)
			assert.Error(t, err)
			assert.Nil(t, out)
			assert.Contains(t, err.Error(), tc.errContains)
		})
	}
}

func TestParser_EvalBlock_UnknownPropagationAndLeafPaths(t *testing.T) {
	req := &EvalReq{
		Config: map[string]any{"static_field": "keep"},
		PendingExprs: map[string]string{
			"instance_name":      `"cvm-${tencentcloud_security_group.sg.id}"`,
			"security_group_ids": `["sg-keep", tencentcloud_security_group.sg.id]`,
			"tags":               `{ env = "prod", sg = tencentcloud_security_group.sg.id }`,
			"desc":               `tencentcloud_security_group.sg.name`,
			"nested_attr":        `tencentcloud_security_group.sg.ext.env`,
			"nested_idx":         `tencentcloud_security_group.sg.ids[0]`,
			"cond_val":           `tencentcloud_security_group.sg.ready ? "yes" : "no"`,
		},
		DependencyStates: map[string]map[string]any{
			"tencentcloud_security_group.sg": {
				"id":    specialvalue.NewUnknown(),
				"name":  "web-sg",
				"ext":   specialvalue.NewUnknown(),
				"ids":   specialvalue.NewUnknown(),
				"ready": specialvalue.NewUnknown(),
			},
		},
	}

	res, err := NewParser().EvalBlock(req)
	require.NoError(t, err)
	assert.Equal(t, specialvalue.NewUnknown(), res.Config["instance_name"])
	assert.Equal(t, []any{"sg-keep", specialvalue.NewUnknown()}, res.Config["security_group_ids"])
	assert.Equal(t, map[string]any{"env": "prod", "sg": specialvalue.NewUnknown()}, res.Config["tags"])
	assert.Equal(t, "web-sg", res.Config["desc"])
	assert.Equal(t, specialvalue.NewUnknown(), res.Config["nested_attr"])
	assert.Equal(t, specialvalue.NewUnknown(), res.Config["nested_idx"])
	assert.Equal(t, specialvalue.NewUnknown(), res.Config["cond_val"])
	assert.Equal(t, []string{
		"cond_val",
		"instance_name",
		"nested_attr",
		"nested_idx",
		"security_group_ids[1]",
		"tags.sg",
	}, res.UnknownPaths)
}

func TestParser_EvalBlock_BuiltinFunctionsWithUnknown(t *testing.T) {
	req := &EvalReq{
		Config: map[string]any{},
		PendingExprs: map[string]string{
			"idx_unk":            `index(["sg-a", tencentcloud_security_group.sg.id], "sg-b")`,
			"idx_hit":            `index(["sg-a", tencentcloud_security_group.sg.id], "sg-a")`,
			"idx_unk_before_hit": `index([tencentcloud_security_group.sg.id, "sg-b"], "sg-b")`,
			"idx_list":           `index(tencentcloud_security_group.sg.ids, "sg-a")`,
			"len_list":           `length(["sg-a", tencentcloud_security_group.sg.id])`,
			"len_unk":            `length(tencentcloud_security_group.sg.id)`,
			"len_set_unk":        `length(toset(["sg-a", tencentcloud_security_group.sg.id]))`,
			"can_unk":            `can(tencentcloud_security_group.sg.id)`,
			"can_ok":             `can("known")`,
			"try_unk":            `try(tencentcloud_security_group.sg.id, "fallback")`,
		},
		DependencyStates: map[string]map[string]any{
			"tencentcloud_security_group.sg": {
				"id":  specialvalue.NewUnknown(),
				"ids": specialvalue.NewUnknown(),
			},
		},
	}

	res, err := NewParser().EvalBlock(req)
	require.NoError(t, err)
	assert.Equal(t, specialvalue.NewUnknown(), res.Config["idx_unk"])
	assert.Equal(t, int64(0), res.Config["idx_hit"])
	assert.Equal(t, specialvalue.NewUnknown(), res.Config["idx_unk_before_hit"])
	assert.Equal(t, specialvalue.NewUnknown(), res.Config["idx_list"])
	assert.Equal(t, int64(2), res.Config["len_list"])
	assert.Equal(t, specialvalue.NewUnknown(), res.Config["len_unk"])
	assert.Equal(t, specialvalue.NewUnknown(), res.Config["len_set_unk"])
	assert.Equal(t, specialvalue.NewUnknown(), res.Config["can_unk"])
	assert.Equal(t, true, res.Config["can_ok"])
	assert.Equal(t, specialvalue.NewUnknown(), res.Config["try_unk"])
	assert.Equal(t, []string{
		"can_unk",
		"idx_list",
		"idx_unk",
		"idx_unk_before_hit",
		"len_set_unk",
		"len_unk",
		"try_unk",
	}, res.UnknownPaths)
}

func TestParser_EvalBlock_EmptyPendingExprsWithNestedUnknown(t *testing.T) {
	cases := []struct {
		name         string
		pendingExprs map[string]string
	}{
		{name: "nil PendingExprs", pendingExprs: nil},
		{name: "empty PendingExprs map", pendingExprs: map[string]string{}},
	}

	parser := NewParser()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := &EvalReq{
				Config: map[string]any{
					"top_unknown": specialvalue.NewUnknown(),
					"tags": map[string]any{
						"env": "prod",
						"sg":  specialvalue.NewUnknown(),
					},
					"ids": []any{"sg-keep", specialvalue.NewUnknown()},
					"disks": []map[string]any{
						{"id": specialvalue.NewUnknown(), "size": 50},
					},
				},
				PendingExprs: tc.pendingExprs,
			}

			res, err := parser.EvalBlock(req)
			require.NoError(t, err)
			require.NotNil(t, res)
			assert.Equal(t, []string{
				"disks[0].id",
				"ids[1]",
				"tags.sg",
				"top_unknown",
			}, res.UnknownPaths)

			// 验证修改返回 res.Config 不会污染原始 req.Config（含嵌套容器与 unknown 标记对象）。
			res.Config["top_unknown"] = "mutated"
			resTags := res.Config["tags"].(map[string]any)
			resTags["env"] = "dev"
			resTags["sg"].(map[string]any)["extra"] = "polluted"
			res.Config["ids"].([]any)[0] = "sg-mutated"
			res.Config["disks"].([]map[string]any)[0]["size"] = 999

			assert.Equal(t, specialvalue.NewUnknown(), req.Config["top_unknown"])
			origTags := req.Config["tags"].(map[string]any)
			assert.Equal(t, "prod", origTags["env"])
			assert.Equal(t, specialvalue.NewUnknown(), origTags["sg"])
			assert.Equal(t, "sg-keep", req.Config["ids"].([]any)[0])
			assert.Equal(t, 50, req.Config["disks"].([]map[string]any)[0]["size"])
		})
	}
}

func TestParser_EvalBlock_RejectMalformedAndForgedReservedKey(t *testing.T) {
	cases := []struct {
		name string
		req  *EvalReq
	}{
		{
			name: "malformed special value in DependencyStates",
			req: &EvalReq{
				Config:       map[string]any{},
				PendingExprs: map[string]string{"x": "tencentcloud_vpc.v.id"},
				DependencyStates: map[string]map[string]any{
					"tencentcloud_vpc.v": {"id": map[string]any{constant.IaCSpecialValueKey: "bad"}},
				},
			},
		},
		{
			name: "malformed special value with extra key in Config",
			req: &EvalReq{
				Config: map[string]any{"x": map[string]any{constant.IaCSpecialValueKey: "unknown", "extra": 1}},
			},
		},
		{
			name: "forged reserved key literal in pending expression",
			req: &EvalReq{
				Config:           map[string]any{},
				PendingExprs:     map[string]string{"x": `{ "__hcm_special__" = "unknown" }`},
				DependencyStates: map[string]map[string]any{},
			},
		},
		{
			name: "forged reserved key via jsondecode in pending expression",
			req: &EvalReq{
				Config:           map[string]any{},
				PendingExprs:     map[string]string{"x": `jsondecode("{\"__hcm_special__\":\"unknown\"}")`},
				DependencyStates: map[string]map[string]any{},
			},
		},
		{
			name: "index not found when all elements known",
			req: &EvalReq{
				Config:           map[string]any{},
				PendingExprs:     map[string]string{"x": `index(["sg-a", "sg-b"], "sg-c")`},
				DependencyStates: map[string]map[string]any{},
			},
		},
	}

	parser := NewParser()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res, err := parser.EvalBlock(tc.req)
			assert.Error(t, err)
			assert.Nil(t, res)
		})
	}
}

func TestParser_EvalBlock_MapPathsWithUnknown(t *testing.T) {
	req := &EvalReq{
		Config: map[string]any{
			"tags": map[string]any{
				"app.k8s.io/name": nil,
				"static":          "ok",
			},
			"items": []any{
				map[string]any{"val": nil},
			},
		},
		PendingExprs: map[string]string{
			`tags["app.k8s.io/name"]`: "tencentcloud_vpc.main.id",
			`items[0]["val"]`:         `"prefix-${tencentcloud_vpc.main.id}"`,
		},
		DependencyStates: map[string]map[string]any{
			"tencentcloud_vpc.main": {"id": specialvalue.NewUnknown()},
		},
	}

	res, err := NewParser().EvalBlock(req)
	require.NoError(t, err)
	assert.Equal(t, map[string]any{
		"tags": map[string]any{
			"app.k8s.io/name": specialvalue.NewUnknown(),
			"static":          "ok",
		},
		"items": []any{
			map[string]any{"val": specialvalue.NewUnknown()},
		},
	}, res.Config)
	assert.Equal(t, []string{"items[0].val", "tags.app.k8s.io/name"}, res.UnknownPaths)
}
