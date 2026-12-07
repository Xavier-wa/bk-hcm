/*
 * TencentBlueKing is pleased to support the open source community by making
 * 蓝鲸智云 - 混合云管理平台 (BlueKing - Hybrid Cloud Management System) available.
 * Copyright (C) 2022 THL A29 Limited,
 * a Tencent company. All rights reserved.
 * Licensed under the MIT License (the "License");
 * you may not use this file except in compliance with the License.
 * You may obtain a copy of the License at http://opensource.org/licenses/MIT
 * Unless required by applicable law or agreed to in writing,
 * either express or implied. See the License for the
 * specific language governing permissions and limitations under the License.
 *
 * We undertake not to change the open source license (MIT license) applicable
 *
 * to the current version of the project delivered to anyone in the future.
 */

package spec

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	coreiac "hcm/pkg/api/core/iac"
	coreplugin "hcm/pkg/api/core/plugin"
	"hcm/pkg/criteria/constant"
	"hcm/pkg/criteria/enumor"
	"hcm/pkg/criteria/errf"
	"hcm/pkg/iac/iacstate"

	tfjson "github.com/hashicorp/terraform-json"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testTfstateHCL = `
provider "tencentcloud" {
  plugin_instance_id = "inst-tc-01"
  region             = "ap-guangzhou"
}

resource "tencentcloud_vpc" "main" {
  name       = "demo-vpc"
  cidr_block = "10.0.0.0/16"
}

resource "tencentcloud_subnet" "app" {
  vpc_id     = tencentcloud_vpc.main.id
  cidr_block = "10.0.1.0/24"
}
`

const testSampleTfstate = `{
  "version": 4,
  "terraform_version": "1.6.0",
  "serial": 3,
  "lineage": "abc-123",
  "outputs": {"vpc_id": {"value": "vpc-1"}},
  "resources": [
    {
      "mode": "managed",
      "type": "tencentcloud_vpc",
      "name": "main",
      "provider": "provider[\"registry.terraform.io/tencentcloudstack/tencentcloud\"]",
      "instances": [
        {
          "schema_version": 0,
          "attributes": {"id": "vpc-1", "cidr_block": "10.0.0.0/16"}
        }
      ]
    },
    {
      "mode": "managed",
      "type": "tencentcloud_subnet",
      "name": "app",
      "provider": "provider[\"registry.terraform.io/tencentcloudstack/tencentcloud\"]",
      "instances": [
        {
          "index_key": 0,
          "schema_version": 0,
          "attributes": {"id": "subnet-0", "vpc_id": "vpc-1"},
          "dependencies": ["tencentcloud_vpc.main"]
        }
      ]
    }
  ]
}`

// seedStandardTfstateBackend 初始化带有标准仓库、合法插件实例与启用插件 Schema 的内存测试后端。
func seedStandardTfstateBackend() *mockSpecBackend {
	b := newMockSpecBackend()
	b.repos["repo-1"] = coreiac.IacRepository{ID: "repo-1", BkBizID: 100, Name: "demo-repo"}
	b.pluginInstances["inst-tc-01"] = coreplugin.IacPluginInstance{
		ID:         "inst-tc-01",
		PluginName: "tencentcloud",
		Name:       "default-tc",
	}
	b.plugins = []coreplugin.IaCPlugin{
		{PluginName: "tencentcloud", PluginVersion: "1.81.0", State: enumor.IaCPluginStateEnabled},
	}
	b.pluginSchemas["tencentcloud"] = &coreplugin.PluginSchema{
		Plugin: coreplugin.PluginInfo{Name: "tencentcloud", Version: "1.81.0"},
		SchemaDetail: coreplugin.SchemaDetail{
			ProviderSchema: tfjson.ProviderSchema{
				ResourceSchemas: map[string]*tfjson.Schema{
					"tencentcloud_vpc":    {Block: &tfjson.SchemaBlock{}},
					"tencentcloud_subnet": {Block: &tfjson.SchemaBlock{}},
				},
				DataSourceSchemas: map[string]*tfjson.Schema{
					"tencentcloud_availability_zones": {Block: &tfjson.SchemaBlock{}},
				},
			},
		},
	}
	return b
}

func makeJSONUploadReq(t *testing.T, url string, payload map[string]any) *http.Request {
	t.Helper()
	raw, err := json.Marshal(payload)
	require.NoError(t, err)
	req := httptest.NewRequest(http.MethodPost, url, bytes.NewReader(raw))
	req.Header.Set(constant.ContentTypeHeaderKey, "application/json")
	req.Header.Set(constant.RidKey, "test-rid-tfstate")
	req.Header.Set(constant.UserKey, "tester")
	req.Header.Set(constant.AppCodeKey, "test-app")
	return req
}

func makeZipUploadReq(t *testing.T, url, version string, files map[string]string) *http.Request {
	t.Helper()
	var zipBuf bytes.Buffer
	zw := zip.NewWriter(&zipBuf)
	for name, content := range files {
		w, err := zw.Create(name)
		require.NoError(t, err)
		_, err = w.Write([]byte(content))
		require.NoError(t, err)
	}
	require.NoError(t, zw.Close())

	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	require.NoError(t, mw.WriteField("version", version))
	fw, err := mw.CreateFormFile("file", "bundle.zip")
	require.NoError(t, err)
	_, err = fw.Write(zipBuf.Bytes())
	require.NoError(t, err)
	require.NoError(t, mw.Close())

	req := httptest.NewRequest(http.MethodPost, url, &body)
	req.Header.Set(constant.ContentTypeHeaderKey, mw.FormDataContentType())
	req.Header.Set(constant.RidKey, "test-rid-tfstate-zip")
	req.Header.Set(constant.UserKey, "tester")
	req.Header.Set(constant.AppCodeKey, "test-app")
	return req
}

func decodeAPIResp(t *testing.T, rec *httptest.ResponseRecorder) (int32, map[string]any, string) {
	t.Helper()
	var out struct {
		Code    int32          `json:"code"`
		Message string         `json:"message"`
		Data    map[string]any `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &out), "raw body: %s", rec.Body.String())
	return out.Code, out.Data, out.Message
}

func TestUploadSpecTfstateDualModeSuccess(t *testing.T) {
	t.Run("JSON mode imports tfstate and activates in strict order", func(t *testing.T) {
		b := seedStandardTfstateBackend()
		container := newTestSpecContainer(b, map[int64]bool{100: true})

		req := makeJSONUploadReq(t, "/api/v1/iac/bizs/100/repository/repo-1/spec/upload", map[string]any{
			"version": "v1.0.0",
			"modules": map[string]map[string]string{
				".": {"main.tf": testTfstateHCL},
			},
			"tfstate": json.RawMessage(testSampleTfstate),
		})
		rec := httptest.NewRecorder()
		container.ServeHTTP(rec, req)

		code, data, msg := decodeAPIResp(t, rec)
		require.Equal(t, int32(errf.OK), code, "msg: %s", msg)
		assert.Equal(t, float64(2), data["imported_state_count"])
		assert.Equal(t, "v1.0.0", b.repos["repo-1"].LatestVersion)
		assert.Equal(t, []string{"state", "spec", "repo"}, b.updateSeq)

		// 验证 iac_spec_node 不包含任何 .tfstate 文件。
		for _, n := range b.nodes {
			assert.NotContains(t, n.NodeName, ".tfstate")
		}
		// 验证 iac_state 全部转正且 deposed 为 {}，依赖已展开。
		require.Len(t, b.states, 2)
		byBlock := make(map[string]coreiac.IacState)
		for _, st := range b.states {
			assert.Empty(t, st.ImportFromSpecID)
			assert.Equal(t, "{}", string(st.Deposed))
			byBlock[st.BlockID] = st
		}
		subnetState, ok := byBlock["tencentcloud_subnet.app[0]"]
		require.True(t, ok)
		require.NotNil(t, subnetState.Current)
		var obj iacstate.StateObject
		require.NoError(t, json.Unmarshal([]byte(*subnetState.Current), &obj))
		assert.Equal(t, "tencentcloud", obj.Plugin)
		assert.Equal(t, "inst-tc-01", obj.PluginInstanceID)
		assert.Equal(t, []string{"tencentcloud_vpc.main"}, obj.DependsOn)
	})

	t.Run("Zip archive mode strips wrapper dir, ignores backup and imports root terraform.tfstate", func(t *testing.T) {
		b := seedStandardTfstateBackend()
		container := newTestSpecContainer(b, map[int64]bool{100: true})

		req := makeZipUploadReq(t, "/api/v1/iac/bizs/100/repository/repo-1/spec/upload", "v1.0.1", map[string]string{
			"project/main.tf":                      testTfstateHCL,
			"project/terraform.tfstate":            testSampleTfstate,
			"project/terraform.tfstate.backup":     `{"version":4,"resources":[]}`,
			"project/.terraform.tfstate.lock.info": `{"ID":"lock"}`,
		})
		rec := httptest.NewRecorder()
		container.ServeHTTP(rec, req)

		code, data, msg := decodeAPIResp(t, rec)
		require.Equal(t, int32(errf.OK), code, "msg: %s", msg)
		assert.Equal(t, float64(2), data["imported_state_count"])
		assert.Len(t, b.states, 2)
		for _, n := range b.nodes {
			assert.NotContains(t, n.NodeName, "tfstate")
		}
	})
}

func TestUploadSpecTfstateEmptyResourcesAndNonEmptyRepoRejection(t *testing.T) {
	t.Run("empty resources passes with imported_state_count=0 and zero state rows", func(t *testing.T) {
		b := seedStandardTfstateBackend()
		container := newTestSpecContainer(b, map[int64]bool{100: true})

		req := makeJSONUploadReq(t, "/api/v1/iac/bizs/100/repository/repo-1/spec/upload", map[string]any{
			"version": "v1.0.0",
			"modules": map[string]map[string]string{
				".": {"main.tf": testTfstateHCL},
			},
			"tfstate": json.RawMessage(`{"version":4,"resources":[]}`),
		})
		rec := httptest.NewRecorder()
		container.ServeHTTP(rec, req)

		code, data, msg := decodeAPIResp(t, rec)
		require.Equal(t, int32(errf.OK), code, "msg: %s", msg)
		assert.Equal(t, float64(0), data["imported_state_count"])
		assert.Empty(t, b.states)
	})

	t.Run("non-empty repo rejects tfstate import with zero DB writes even for empty resources", func(t *testing.T) {
		b := seedStandardTfstateBackend()
		b.states["existing-1"] = coreiac.IacState{
			ID:               "existing-1",
			RepositoryID:     "repo-1",
			BlockID:          "tencentcloud_vpc.old",
			Kind:             enumor.IacStateKindResource,
			ImportFromSpecID: "",
		}
		container := newTestSpecContainer(b, map[int64]bool{100: true})

		req := makeJSONUploadReq(t, "/api/v1/iac/bizs/100/repository/repo-1/spec/upload", map[string]any{
			"version": "v1.0.0",
			"modules": map[string]map[string]string{
				".": {"main.tf": testTfstateHCL},
			},
			"tfstate": json.RawMessage(`{"version":4,"resources":[]}`),
		})
		rec := httptest.NewRecorder()
		container.ServeHTTP(rec, req)

		code, _, _ := decodeAPIResp(t, rec)
		assert.Equal(t, int32(errf.InvalidParameter), code)
		assert.Empty(t, b.specs)
		assert.Empty(t, b.nodes)
		assert.Len(t, b.states, 1)
	})

	t.Run("active non-terminal run rejects tfstate import with zero DB writes", func(t *testing.T) {
		b := seedStandardTfstateBackend()
		b.runs["run-active"] = coreiac.Run{
			ID:     "run-active",
			RepoID: "repo-1",
			Phase:  enumor.RunPhasePlanRunning,
		}
		container := newTestSpecContainer(b, map[int64]bool{100: true})

		req := makeJSONUploadReq(t, "/api/v1/iac/bizs/100/repository/repo-1/spec/upload", map[string]any{
			"version": "v1.0.0",
			"modules": map[string]map[string]string{
				".": {"main.tf": testTfstateHCL},
			},
			"tfstate": json.RawMessage(testSampleTfstate),
		})
		rec := httptest.NewRecorder()
		container.ServeHTTP(rec, req)

		code, _, _ := decodeAPIResp(t, rec)
		assert.Equal(t, int32(errf.InvalidParameter), code)
		assert.Empty(t, b.specs)
		assert.Empty(t, b.nodes)
		assert.Empty(t, b.states)
	})

	t.Run("terminal run does not block tfstate import", func(t *testing.T) {
		b := seedStandardTfstateBackend()
		b.runs["run-done"] = coreiac.Run{
			ID:     "run-done",
			RepoID: "repo-1",
			Phase:  enumor.RunPhaseSucceeded,
		}
		container := newTestSpecContainer(b, map[int64]bool{100: true})

		req := makeJSONUploadReq(t, "/api/v1/iac/bizs/100/repository/repo-1/spec/upload", map[string]any{
			"version": "v1.0.0",
			"modules": map[string]map[string]string{
				".": {"main.tf": testTfstateHCL},
			},
			"tfstate": json.RawMessage(testSampleTfstate),
		})
		rec := httptest.NewRecorder()
		container.ServeHTTP(rec, req)

		code, data, msg := decodeAPIResp(t, rec)
		require.Equal(t, int32(errf.OK), code, "msg: %s", msg)
		assert.Equal(t, float64(2), data["imported_state_count"])
		assert.Len(t, b.states, 2)
	})
}

func TestUploadSpecTfstateMetadataValidationZeroWrites(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(b *mockSpecBackend)
	}{
		{
			name: "missing plugin_instance_id in tenant",
			mutate: func(b *mockSpecBackend) {
				delete(b.pluginInstances, "inst-tc-01")
			},
		},
		{
			name: "plugin_instance plugin_name mismatch",
			mutate: func(b *mockSpecBackend) {
				b.pluginInstances["inst-tc-01"] = coreplugin.IacPluginInstance{
					ID:         "inst-tc-01",
					PluginName: "aws",
				}
			},
		},
		{
			name: "plugin disabled or missing",
			mutate: func(b *mockSpecBackend) {
				b.plugins = []coreplugin.IaCPlugin{
					{PluginName: "tencentcloud", PluginVersion: "1.81.0", State: enumor.IaCPluginStateDisabled},
				}
			},
		},
		{
			name: "unknown resource type in plugin schema",
			mutate: func(b *mockSpecBackend) {
				delete(b.pluginSchemas["tencentcloud"].ResourceSchemas, "tencentcloud_subnet")
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			b := seedStandardTfstateBackend()
			tc.mutate(b)
			container := newTestSpecContainer(b, map[int64]bool{100: true})

			req := makeJSONUploadReq(t, "/api/v1/iac/bizs/100/repository/repo-1/spec/upload", map[string]any{
				"version": "v1.0.0",
				"modules": map[string]map[string]string{
					".": {"main.tf": testTfstateHCL},
				},
				"tfstate": json.RawMessage(testSampleTfstate),
			})
			rec := httptest.NewRecorder()
			container.ServeHTTP(rec, req)

			code, _, _ := decodeAPIResp(t, rec)
			assert.Equal(t, int32(errf.InvalidParameter), code)
			assert.Empty(t, b.specs, "metadata validation failure must not create iac_spec")
			assert.Empty(t, b.nodes, "metadata validation failure must not create iac_spec_node")
			assert.Empty(t, b.states, "metadata validation failure must not create iac_state")
		})
	}
}

// buildLargeTfstate 生成包含 count 个实例的合法 v4 .tfstate，用于批量写入、回滚与性能测试。
func buildLargeTfstate(t *testing.T, count int) json.RawMessage {
	t.Helper()
	instances := make([]map[string]any, 0, count)
	for i := 0; i < count; i++ {
		instances = append(instances, map[string]any{
			"index_key":      i,
			"schema_version": 0,
			"attributes": map[string]any{
				"id":         fmt.Sprintf("subnet-%d", i),
				"cidr_block": fmt.Sprintf("10.0.%d.0/24", i%256),
			},
		})
	}
	raw, err := json.Marshal(map[string]any{
		"version": 4,
		"resources": []map[string]any{{
			"mode":      "managed",
			"type":      "tencentcloud_subnet",
			"name":      "app",
			"provider":  `provider["registry.terraform.io/tencentcloudstack/tencentcloud"]`,
			"instances": instances,
		}},
	})
	require.NoError(t, err)
	return raw
}

func TestUploadSpecTfstateWriteAndActivationFailureCleanup(t *testing.T) {
	t.Run("mid-write state batch failure immediately cleans spec nodes and staging states", func(t *testing.T) {
		b := seedStandardTfstateBackend()
		b.failStateCreateAtCall = 2
		container := newTestSpecContainer(b, map[int64]bool{100: true})

		req := makeJSONUploadReq(t, "/api/v1/iac/bizs/100/repository/repo-1/spec/upload", map[string]any{
			"version": "v1.0.0",
			"modules": map[string]map[string]string{
				".": {"main.tf": testTfstateHCL},
			},
			"tfstate": buildLargeTfstate(t, 120),
		})
		rec := httptest.NewRecorder()
		container.ServeHTTP(rec, req)

		code, _, _ := decodeAPIResp(t, rec)
		assert.Equal(t, int32(errf.Aborted), code)
		assert.Empty(t, b.nodes, "spec nodes must be cleaned immediately")
		assert.Empty(t, b.states, "staging states must be cleaned immediately")
		require.Len(t, b.specs, 1)
		for _, sp := range b.specs {
			assert.Equal(t, enumor.IacSpecStatusUploadFailed, sp.Status)
		}
		assert.Empty(t, b.repos["repo-1"].LatestVersion)
	})

	t.Run("mid-activation state BatchUpdate failure rolls back all created stateIDs", func(t *testing.T) {
		b := seedStandardTfstateBackend()
		b.failStateUpdateAtCall = 2
		container := newTestSpecContainer(b, map[int64]bool{100: true})

		req := makeJSONUploadReq(t, "/api/v1/iac/bizs/100/repository/repo-1/spec/upload", map[string]any{
			"version": "v1.0.0",
			"modules": map[string]map[string]string{
				".": {"main.tf": testTfstateHCL},
			},
			"tfstate": buildLargeTfstate(t, 120),
		})
		rec := httptest.NewRecorder()
		container.ServeHTTP(rec, req)

		code, _, _ := decodeAPIResp(t, rec)
		assert.Equal(t, int32(errf.Aborted), code)
		assert.Empty(t, b.nodes, "spec nodes must be cleaned on activation rollback")
		assert.Empty(t, b.states, "both cleared and staging states must be rolled back")
		require.Len(t, b.specs, 1)
		for _, sp := range b.specs {
			assert.Equal(t, enumor.IacSpecStatusUploadFailed, sp.Status)
		}
		assert.Empty(t, b.repos["repo-1"].LatestVersion)
	})
}

func TestUploadSpecTfstate500InstancesBatchAndPerformance(t *testing.T) {
	b := seedStandardTfstateBackend()
	container := newTestSpecContainer(b, map[int64]bool{100: true})

	start := time.Now()
	req := makeJSONUploadReq(t, "/api/v1/iac/bizs/100/repository/repo-1/spec/upload", map[string]any{
		"version": "v1.0.0",
		"modules": map[string]map[string]string{
			".": {"main.tf": testTfstateHCL},
		},
		"tfstate": buildLargeTfstate(t, 500),
	})
	rec := httptest.NewRecorder()
	container.ServeHTTP(rec, req)
	elapsed := time.Since(start)

	code, data, msg := decodeAPIResp(t, rec)
	require.Equal(t, int32(errf.OK), code, "msg: %s", msg)
	assert.Equal(t, float64(500), data["imported_state_count"])
	assert.Len(t, b.states, 500)
	assert.Equal(t, 5, b.stateCreateCalls, "500 states should be created in 5 batches of 100")
	assert.Equal(t, 5, b.stateUpdateCalls, "500 states should be activated in 5 batches of 100")
	assert.Equal(t, 1, b.pluginInstListCalls, "plugin instance lookup must be deduplicated")
	assert.Equal(t, 1, b.pluginSchemaGetCalls, "plugin schema lookup must be deduplicated")
	assert.Less(t, elapsed, 10*time.Second, "500-instance import must complete well within 10s")
	for _, st := range b.states {
		assert.Empty(t, st.ImportFromSpecID)
	}
}
