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

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestInspectUnassignedVariablesPass(t *testing.T) {
	modules := map[string]map[string][]byte{
		".": {
			"main.tf": []byte(`
variable "env" {}
variable "region" {}

provider "tencentcloud" {
  plugin_instance_id = "tc-inst-1"
  region             = var.region
}

resource "tencentcloud_vpc" "main" {
  name       = var.env
  cidr_block = "10.0.0.0/16"
}
`),
		},
	}

	res, err := Inspect(&InspectReq{Modules: modules})
	require.NoError(t, err)
	require.NotNil(t, res)

	// 确认 Parse 契约不变：不传必填变量时仍报错 missing required variable。
	_, parseErr := NewParser().Parse(&ParseReq{Modules: modules})
	require.Error(t, parseErr)
	assert.Contains(t, parseErr.Error(), "missing required variable")
}

func TestInspectMissingRootModuleRejected(t *testing.T) {
	_, err := Inspect(&InspectReq{
		Modules: map[string]map[string][]byte{
			"./my-repo": {"main.tf": []byte(`locals { a = 1 }`)},
		},
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "root module")

	_, err = Inspect(&InspectReq{
		Modules: map[string]map[string][]byte{
			".": {"README.md": []byte("hello")},
		},
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "root module")
}

func TestInspectMissingLiteralSubmoduleRejected(t *testing.T) {
	_, err := Inspect(&InspectReq{
		Modules: map[string]map[string][]byte{
			".": {
				"main.tf": []byte(`
module "net" {
  source = "./modules/not-found"
}
`),
			},
		},
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not found")
}

func TestInspectDynamicModuleSourceNotExpanded(t *testing.T) {
	res, err := Inspect(&InspectReq{
		Modules: map[string]map[string][]byte{
			".": {
				"main.tf": []byte(`
variable "mod_path" {}

module "dyn" {
  source = var.mod_path
}
`),
			},
		},
	})
	require.NoError(t, err)
	assert.Empty(t, res.ProviderBindings)
}

func TestInspectCircularModuleDependencyRejected(t *testing.T) {
	_, err := Inspect(&InspectReq{
		Modules: map[string]map[string][]byte{
			".": {
				"main.tf": []byte(`module "a" { source = "./modules/a" }`),
			},
			"./modules/a": {
				"main.tf": []byte(`module "b" { source = "../b" }`),
			},
			"./modules/b": {
				"main.tf": []byte(`module "a" { source = "../a" }`),
			},
		},
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "circular module dependency")
}

func TestInspectSyntaxErrorRejected(t *testing.T) {
	_, err := Inspect(&InspectReq{
		Modules: map[string]map[string][]byte{
			".": {
				"broken.tf": []byte(`resource "tencentcloud_vpc" "main" {`),
			},
		},
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "hcl syntax error")
}

func TestInspectForbiddenFunctionsRejected(t *testing.T) {
	forbiddenExprs := []struct {
		name string
		expr string
	}{
		{"file", `file("/etc/passwd")`},
		{"templatefile", `templatefile("a.tmpl", {})`},
		{"filemd5", `filemd5("a.txt")`},
		{"filesha1", `filesha1("a.txt")`},
		{"filesha256", `filesha256("a.txt")`},
		{"filesha512", `filesha512("a.txt")`},
	}

	for _, tc := range forbiddenExprs {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Inspect(&InspectReq{
				Modules: map[string]map[string][]byte{
					".": {
						"main.tf": []byte(`locals { x = ` + tc.expr + ` }`),
					},
				},
			})
			require.Error(t, err)
			assert.Contains(t, err.Error(), "forbidden function")
			assert.Contains(t, err.Error(), tc.name)
		})
	}
}

func TestProviderBindingRootAliasAndSubmodule(t *testing.T) {
	res, err := Inspect(&InspectReq{
		Modules: map[string]map[string][]byte{
			".": {
				"main.tf": []byte(`
variable "secret" {}

provider "tencentcloud" {
  plugin_instance_id = "tc-default-01"
  region             = "ap-guangzhou"
  endpoint           = tencentcloud_vpc.main.id
  nested = {
    static_k = "v1"
    dyn_k    = var.secret
  }
}

provider "tencentcloud" {
  alias              = "prod"
  plugin_instance_id = "tc-prod-01"
  region             = "ap-shanghai"
}

module "net" {
  source = "./modules/net"
}
`),
			},
			"./modules/net": {
				"main.tf": []byte(`
provider "tencentcloud" {
  plugin_instance_id = var.sub_inst_id
  alias              = var.sub_alias
  region             = "ap-beijing"
}
`),
			},
		},
	})
	require.NoError(t, err)
	require.Len(t, res.ProviderBindings, 3)

	// 1. 根模块默认 provider
	rootDefault, ok := res.ProviderBindings[ProviderBindingKey{Module: "", Plugin: "tencentcloud", Alias: ""}]
	require.True(t, ok)
	assert.Equal(t, "tc-default-01", rootDefault.PluginInstanceID)
	assert.Equal(t, "ap-guangzhou", rootDefault.ProviderConfig["region"])
	assert.Equal(t, map[string]any{"static_k": "v1", "dyn_k": nil}, rootDefault.ProviderConfig["nested"])
	assert.Equal(t, "tencentcloud_vpc.main.id", rootDefault.ProviderPendingExprs["endpoint"])
	assert.Equal(t, "var.secret", rootDefault.ProviderPendingExprs["nested.dyn_k"])

	// 2. 根模块带别名 provider
	rootProd, ok := res.ProviderBindings[ProviderBindingKey{Module: "", Plugin: "tencentcloud", Alias: "prod"}]
	require.True(t, ok)
	assert.Equal(t, "tc-prod-01", rootProd.PluginInstanceID)
	assert.Equal(t, "ap-shanghai", rootProd.ProviderConfig["region"])
	assert.Empty(t, rootProd.ProviderPendingExprs)

	// 3. 子模块插件名取 provider 标签，表达式形式的 plugin_instance_id 与 alias 不求值
	subNet, ok := res.ProviderBindings[ProviderBindingKey{Module: "module.net", Plugin: "tencentcloud", Alias: ""}]
	require.True(t, ok)
	assert.Equal(t, "", subNet.PluginInstanceID)
	assert.Equal(t, "ap-beijing", subNet.ProviderConfig["region"])
	assert.Equal(t, "var.sub_inst_id", subNet.ProviderPendingExprs["plugin_instance_id"])
	assert.Equal(t, "var.sub_alias", subNet.ProviderPendingExprs["alias"])
}

func TestProviderBindingDuplicateKeyRejected(t *testing.T) {
	_, err := Inspect(&InspectReq{
		Modules: map[string]map[string][]byte{
			".": {
				"main.tf": []byte(`
provider "tencentcloud" {
  plugin_instance_id = "tc-1"
}
provider "tencentcloud" {
  plugin_instance_id = "tc-2"
}
`),
			},
		},
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "duplicate provider declaration")
}

func TestInspectImportTargetsCollectedAcrossModules(t *testing.T) {
	res, err := Inspect(&InspectReq{
		Modules: map[string]map[string][]byte{
			".": {
				"main.tf": []byte(`
import {
  to = tencentcloud_vpc.main
  id = "vpc-123"
}

import {
  to = tencentcloud_security_group.sg
  id = "sg-456"
}

module "net" {
  source = "./modules/net"
}
`),
			},
			"./modules/net": {
				"subnet.tf": []byte(`
import {
  to = tencentcloud_subnet.app
  id = "subnet-789"
}
`),
			},
		},
	})
	require.NoError(t, err)
	assert.Equal(t, []string{
		"module.net.tencentcloud_subnet.app",
		"tencentcloud_security_group.sg",
		"tencentcloud_vpc.main",
	}, res.ImportTargets)
}

func TestInspectInvalidImportTargetRejected(t *testing.T) {
	_, err := Inspect(&InspectReq{
		Modules: map[string]map[string][]byte{
			".": {
				"main.tf": []byte(`
import {
  to = invalid_single_segment
  id = "id-1"
}
`),
			},
		},
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "import 'to'")
}
