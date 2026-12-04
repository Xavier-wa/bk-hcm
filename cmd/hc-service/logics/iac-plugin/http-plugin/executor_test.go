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

package httpplugin

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	iacplugin "hcm/cmd/hc-service/logics/iac-plugin"
	coreplugin "hcm/pkg/api/core/plugin"
	proto "hcm/pkg/api/hc-service/iac-plugin"
	"hcm/pkg/criteria/constant"
	"hcm/pkg/criteria/enumor"
	"hcm/pkg/criteria/errf"
	"hcm/pkg/dal/table/types"
	"hcm/pkg/iac/specialvalue"
	"hcm/pkg/kit"
	"hcm/pkg/logs"
	"hcm/pkg/thirdparty/api-gateway/plugin"

	tfjson "github.com/hashicorp/terraform-json"
	"github.com/stretchr/testify/assert"
	"github.com/zclconf/go-cty/cty"
)

var (
	rsaKeyOnce    sync.Once
	sharedPrivKey *rsa.PrivateKey
	sharedPubPEM  string
)

func generateTestRSAKeyPair(t testing.TB) (*rsa.PrivateKey, string) {
	t.Helper()
	rsaKeyOnce.Do(func() {
		priv, err := rsa.GenerateKey(rand.Reader, 3072)
		if err != nil {
			t.Fatalf("generate rsa key failed: %v", err)
		}
		der, err := x509.MarshalPKIXPublicKey(&priv.PublicKey)
		if err != nil {
			t.Fatalf("marshal public key failed: %v", err)
		}
		sharedPrivKey = priv
		sharedPubPEM = string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}))
	})
	return sharedPrivKey, sharedPubPEM
}

func decryptLaunchConfig(t testing.TB, priv *rsa.PrivateKey, launchConfig string) map[string]any {
	t.Helper()
	cipherBytes, err := base64.StdEncoding.DecodeString(launchConfig)
	assert.NoError(t, err)
	plainBytes, err := rsa.DecryptOAEP(sha256.New(), rand.Reader, priv, cipherBytes, nil)
	assert.NoError(t, err)
	var out map[string]any
	assert.NoError(t, json.Unmarshal(plainBytes, &out))
	return out
}

func buildCMDBHostBlock() *tfjson.SchemaBlock {
	return &tfjson.SchemaBlock{
		Attributes: map[string]*tfjson.SchemaAttribute{
			"bk_biz_id": {
				AttributeType: cty.Number,
				Required:      true,
			},
			"operator": {
				AttributeType: cty.String,
				Optional:      true,
			},
			"bk_cloud_id": {
				AttributeType: cty.Number,
				Optional:      true,
				Computed:      true,
			},
			"bk_module_id": {
				AttributeType: cty.Number,
				Optional:      true,
				Computed:      true,
			},
			"bk_host_id": {
				AttributeType: cty.Number,
				Computed:      true,
			},
		},
	}
}

type testPluginFixture struct {
	Plugin     *coreplugin.IaCPlugin
	Schema     *coreplugin.PluginSchema
	Properties map[string]any
}

func buildTestRouteContext(pubPEM string, props map[string]any) *testPluginFixture {
	extBytes, _ := json.Marshal(coreplugin.HTTPExtension{
		APIPath:      "/api/bkcmdb",
		CryptoType:   "RSA",
		CryptoConfig: &coreplugin.HTTPCryptoConfig{PublicKey: pubPEM},
	})
	detail := coreplugin.SchemaDetail{
		ProtocolVersion: "1.0",
		Capabilities: coreplugin.Capabilities{
			Apply: true, Plan: true, Refresh: true, ReadData: true,
			AsyncApply: true, Stop: true, Validate: true, Import: true, List: true,
		},
		ProviderSchema: tfjson.ProviderSchema{
			ConfigSchema: &tfjson.Schema{Block: &tfjson.SchemaBlock{}},
			ResourceSchemas: map[string]*tfjson.Schema{
				"bkcmdb_host": {Block: buildCMDBHostBlock()},
			},
			DataSourceSchemas: map[string]*tfjson.Schema{
				"bkcmdb_biz": {
					Block: &tfjson.SchemaBlock{
						Attributes: map[string]*tfjson.SchemaAttribute{
							"name":              {AttributeType: cty.String, Optional: true},
							"security_group_id": {AttributeType: cty.String, Optional: true},
							"bk_biz_id":         {AttributeType: cty.Number, Computed: true},
							"vpc_id":            {AttributeType: cty.String, Optional: true, Computed: true},
						},
					},
				},
			},
		},
	}
	info := coreplugin.PluginInfo{Name: "bkcmdb", Version: "1.2.0"}
	hash, _ := coreplugin.ComputeSchemaHash(info, &detail)
	return &testPluginFixture{
		Plugin: &coreplugin.IaCPlugin{
			ID: "p1", PluginName: "bkcmdb", PluginVersion: "1.2.0",
			Protocol: enumor.IaCPluginProtocolHTTP, State: enumor.IaCPluginStateEnabled,
			Extension: types.JsonField(extBytes),
		},
		Schema: &coreplugin.PluginSchema{
			Plugin: info, SchemaHash: hash, SchemaDetail: detail,
		},
		Properties: props,
	}
}

func TestComposeProposedState_PositiveAndRecompute(t *testing.T) {
	block := buildCMDBHostBlock()

	// Delete (config == nil) -> proposed_state == nil
	delState, err := iacplugin.ComposeProposedState(block, map[string]any{"bk_host_id": 10086}, nil, nil)
	assert.NoError(t, err)
	assert.Nil(t, delState)

	// Create (priorState == nil) -> computed & unset optional+computed become unknown, pure optional stays nil
	createProposed, err := iacplugin.ComposeProposedState(block, nil, map[string]any{"bk_biz_id": 213}, nil)
	assert.NoError(t, err)
	assert.Equal(t, map[string]any{
		"bk_biz_id":    213,
		"bk_cloud_id":  specialvalue.NewUnknown(),
		"bk_module_id": specialvalue.NewUnknown(),
		"operator":     nil,
		"bk_host_id":   specialvalue.NewUnknown(),
	}, createProposed)

	// AC-009: Update with 4 attribute categories + recompute=["bk_module_id"]
	prior := map[string]any{
		"bk_biz_id":    213,
		"bk_cloud_id":  0,
		"bk_module_id": 5001,
		"operator":     "old",
		"bk_host_id":   10086,
	}
	cfg := map[string]any{"bk_biz_id": 213}
	proposed, err := iacplugin.ComposeProposedState(block, prior, cfg, []string{"bk_module_id"})
	assert.NoError(t, err)
	assert.Equal(t, map[string]any{
		"bk_biz_id":    213,
		"bk_cloud_id":  0,
		"bk_module_id": specialvalue.NewUnknown(),
		"operator":     nil,
		"bk_host_id":   10086,
	}, proposed)
}

func TestComposeProposedState_NegativeValidation(t *testing.T) {
	block := buildCMDBHostBlock()
	prior := map[string]any{"bk_biz_id": 213}

	cases := []struct {
		name      string
		config    map[string]any
		recompute []string
	}{
		{
			name:   "config contains pure computed attribute",
			config: map[string]any{"bk_biz_id": 213, "bk_host_id": 10086},
		},
		{
			name:   "config contains unknown attribute",
			config: map[string]any{"bk_biz_id": 213, "unknown": 1},
		},
		{
			name:      "recompute contains required attribute",
			config:    map[string]any{"bk_biz_id": 213},
			recompute: []string{"bk_biz_id"},
		},
		{
			name:      "recompute contains pure computed attribute",
			config:    map[string]any{"bk_biz_id": 213},
			recompute: []string{"bk_host_id"},
		},
		{
			name:      "recompute contains unknown attribute",
			config:    map[string]any{"bk_biz_id": 213},
			recompute: []string{"unknown_field"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := iacplugin.ComposeProposedState(block, prior, tc.config, tc.recompute)
			assert.Error(t, err)
			assert.Equal(t, errf.InvalidParameter, errf.Error(err).Code)
		})
	}
}

func buildNestedResourceBlock() *tfjson.SchemaBlock {
	return &tfjson.SchemaBlock{
		Attributes: map[string]*tfjson.SchemaAttribute{
			"id":            {AttributeType: cty.String, Computed: true},
			"instance_name": {AttributeType: cty.String, Required: true},
			"network": {
				Optional: true,
				Computed: true,
				AttributeNestedType: &tfjson.SchemaNestedAttributeType{
					NestingMode: tfjson.SchemaNestingModeSingle,
					Attributes: map[string]*tfjson.SchemaAttribute{
						"subnet_id":   {AttributeType: cty.String, Required: true},
						"private_ip":  {AttributeType: cty.String, Optional: true, Computed: true},
						"mac_address": {AttributeType: cty.String, Computed: true},
					},
				},
			},
		},
		NestedBlocks: map[string]*tfjson.SchemaBlockType{
			"system_disk": {
				NestingMode: tfjson.SchemaNestingModeSingle,
				Block: &tfjson.SchemaBlock{
					Attributes: map[string]*tfjson.SchemaAttribute{
						"disk_size": {AttributeType: cty.Number, Required: true},
						"disk_type": {AttributeType: cty.String, Optional: true, Computed: true},
						"disk_id":   {AttributeType: cty.String, Computed: true},
					},
				},
			},
			"forward_balancer_ids": {
				NestingMode: tfjson.SchemaNestingModeList,
				Block: &tfjson.SchemaBlock{
					Attributes: map[string]*tfjson.SchemaAttribute{
						"load_balancer_id": {AttributeType: cty.String, Required: true},
						"rule_id":          {AttributeType: cty.String, Optional: true, Computed: true},
						"kms_key_id":       {AttributeType: cty.String, Optional: true, Computed: true},
						"attachment_id":    {AttributeType: cty.String, Computed: true},
					},
					NestedBlocks: map[string]*tfjson.SchemaBlockType{
						"target_attribute": {
							NestingMode: tfjson.SchemaNestingModeList,
							Block: &tfjson.SchemaBlock{
								Attributes: map[string]*tfjson.SchemaAttribute{
									"port":      {AttributeType: cty.Number, Required: true},
									"weight":    {AttributeType: cty.Number, Optional: true, Computed: true},
									"target_id": {AttributeType: cty.String, Computed: true},
								},
							},
						},
						"labels_map": {
							NestingMode: tfjson.SchemaNestingModeMap,
							Block: &tfjson.SchemaBlock{
								Attributes: map[string]*tfjson.SchemaAttribute{
									"value":  {AttributeType: cty.String, Required: true},
									"tag_id": {AttributeType: cty.String, Optional: true, Computed: true},
								},
							},
						},
					},
				},
			},
			"labels_map": {
				NestingMode: tfjson.SchemaNestingModeMap,
				Block: &tfjson.SchemaBlock{
					Attributes: map[string]*tfjson.SchemaAttribute{
						"value":  {AttributeType: cty.String, Required: true},
						"tag_id": {AttributeType: cty.String, Optional: true, Computed: true},
					},
				},
			},
		},
	}
}

func buildNestedPriorAndCfg() (map[string]any, map[string]any) {
	prior := map[string]any{
		"id":            "ins-10001",
		"instance_name": "web-prod-01",
		"network": map[string]any{
			"subnet_id":   "subnet-01",
			"private_ip":  "10.0.1.10",
			"mac_address": "52:54:00:12:34:56",
		},
		"system_disk": map[string]any{
			"disk_id":   "disk-sys-01",
			"disk_size": 50,
			"disk_type": "CLOUD_PREMIUM",
		},
		"forward_balancer_ids": []any{
			map[string]any{
				"load_balancer_id": "lb-01",
				"rule_id":          "loc-01",
				"kms_key_id":       "kms-old",
				"attachment_id":    "att-01",
				"target_attribute": []any{
					map[string]any{"port": 80, "weight": 10, "target_id": "tgt-01"},
				},
			},
		},
		"labels_map": map[string]any{
			"env":                 map[string]any{"value": "prod", "tag_id": "tag-01"},
			"app.k8s.io/instance": map[string]any{"value": "web", "tag_id": "tag-02"},
		},
	}
	cfg := map[string]any{
		"instance_name": "web-prod-01-new",
		"network":       map[string]any{"subnet_id": "subnet-01"},
		"system_disk":   map[string]any{"disk_size": 100},
		"forward_balancer_ids": []any{
			map[string]any{
				"load_balancer_id": "lb-01",
				"target_attribute": []any{map[string]any{"port": 80}},
			},
			map[string]any{
				"load_balancer_id": "lb-02",
				"target_attribute": []any{map[string]any{"port": 8080, "weight": 20}},
			},
		},
		"labels_map": map[string]any{
			"env":                 map[string]any{"value": "staging"},
			"app.k8s.io/instance": map[string]any{"value": "web-v2"},
		},
	}
	return prior, cfg
}

func TestComposeProposedState_NestedBlocksAndRecompute(t *testing.T) {
	block := buildNestedResourceBlock()
	prior, cfg := buildNestedPriorAndCfg()

	recompute := []string{
		"forward_balancer_ids[0].kms_key_id",
		`labels_map["app.k8s.io/instance"].tag_id`,
	}
	proposed, err := iacplugin.ComposeProposedState(block, prior, cfg, recompute)
	assert.NoError(t, err)
	assert.Equal(t, map[string]any{
		"id":            "ins-10001",
		"instance_name": "web-prod-01-new",
		"network": map[string]any{
			"subnet_id":   "subnet-01",
			"private_ip":  "10.0.1.10",
			"mac_address": "52:54:00:12:34:56",
		},
		"system_disk": map[string]any{
			"disk_id":   "disk-sys-01",
			"disk_size": 100,
			"disk_type": "CLOUD_PREMIUM",
		},
		"forward_balancer_ids": []any{
			map[string]any{
				"load_balancer_id": "lb-01",
				"rule_id":          "loc-01",
				"kms_key_id":       specialvalue.NewUnknown(),
				"attachment_id":    "att-01",
				"target_attribute": []any{
					map[string]any{"port": 80, "weight": 10, "target_id": "tgt-01"},
				},
			},
			map[string]any{
				"load_balancer_id": "lb-02",
				"rule_id":          specialvalue.NewUnknown(),
				"kms_key_id":       specialvalue.NewUnknown(),
				"attachment_id":    specialvalue.NewUnknown(),
				"target_attribute": []any{
					map[string]any{"port": 8080, "weight": 20, "target_id": specialvalue.NewUnknown()},
				},
			},
		},
		"labels_map": map[string]any{
			"env":                 map[string]any{"value": "staging", "tag_id": "tag-01"},
			"app.k8s.io/instance": map[string]any{"value": "web-v2", "tag_id": specialvalue.NewUnknown()},
		},
	}, proposed)
}

func TestComposeProposedState_ListToMapWildcardRecompute(t *testing.T) {
	block := buildNestedResourceBlock()
	prior := map[string]any{
		"id":            "ins-1",
		"instance_name": "web-01",
		"forward_balancer_ids": []any{
			map[string]any{
				"load_balancer_id": "lb-01",
				"labels_map": map[string]any{
					"env.prod": map[string]any{"value": "v1", "tag_id": "t-0-1"},
					"team":     map[string]any{"value": "t1", "tag_id": "t-0-2"},
				},
			},
			map[string]any{
				"load_balancer_id": "lb-02",
				"labels_map": map[string]any{
					"env.prod": map[string]any{"value": "v2", "tag_id": "t-1-1"},
				},
			},
		},
	}
	cfg := map[string]any{
		"instance_name": "web-01",
		"forward_balancer_ids": []any{
			map[string]any{
				"load_balancer_id": "lb-01",
				"labels_map": map[string]any{
					"env.prod": map[string]any{"value": "v1"},
					"team":     map[string]any{"value": "t1"},
				},
			},
			map[string]any{
				"load_balancer_id": "lb-02",
				"labels_map": map[string]any{
					"env.prod": map[string]any{"value": "v2"},
				},
			},
		},
	}

	// List 通配 + Map 通配：命中所有列表项下所有 map key 的 tag_id
	proposedAll, err := iacplugin.ComposeProposedState(block, prior, cfg,
		[]string{"forward_balancer_ids.labels_map.tag_id"})
	assert.NoError(t, err)
	balancers := proposedAll["forward_balancer_ids"].([]any)
	assert.Equal(t, specialvalue.NewUnknown(),
		balancers[0].(map[string]any)["labels_map"].(map[string]any)["env.prod"].(map[string]any)["tag_id"])
	assert.Equal(t, specialvalue.NewUnknown(),
		balancers[0].(map[string]any)["labels_map"].(map[string]any)["team"].(map[string]any)["tag_id"])
	assert.Equal(t, specialvalue.NewUnknown(),
		balancers[1].(map[string]any)["labels_map"].(map[string]any)["env.prod"].(map[string]any)["tag_id"])

	// List 通配 + Map 精确含 '.' key：仅命中 env.prod，保留 team
	proposedDotKey, err := iacplugin.ComposeProposedState(block, prior, cfg,
		[]string{`forward_balancer_ids.labels_map["env.prod"].tag_id`})
	assert.NoError(t, err)
	balancers2 := proposedDotKey["forward_balancer_ids"].([]any)
	assert.Equal(t, specialvalue.NewUnknown(),
		balancers2[0].(map[string]any)["labels_map"].(map[string]any)["env.prod"].(map[string]any)["tag_id"])
	assert.Equal(t, "t-0-2",
		balancers2[0].(map[string]any)["labels_map"].(map[string]any)["team"].(map[string]any)["tag_id"])
	assert.Equal(t, specialvalue.NewUnknown(),
		balancers2[1].(map[string]any)["labels_map"].(map[string]any)["env.prod"].(map[string]any)["tag_id"])
}

func TestComposeProposedState_NestedNegativeValidation(t *testing.T) {
	block := buildNestedResourceBlock()
	prior := map[string]any{"instance_name": "web-01"}

	cases := []struct {
		name      string
		config    map[string]any
		recompute []string
	}{
		{
			name: "unknown attribute in 2nd-level nested block",
			config: map[string]any{
				"instance_name": "web-01",
				"forward_balancer_ids": []any{
					map[string]any{
						"load_balancer_id": "lb-01",
						"target_attribute": []any{map[string]any{"port": 80, "bad_field": 1}},
					},
				},
			},
		},
		{
			name: "pure computed attribute in nested block",
			config: map[string]any{
				"instance_name": "web-01",
				"system_disk":   map[string]any{"disk_size": 50, "disk_id": "disk-manual"},
			},
		},
		{
			name: "pure computed attribute in AttributeNestedType",
			config: map[string]any{
				"instance_name": "web-01",
				"network":       map[string]any{"subnet_id": "s-1", "mac_address": "00:11"},
			},
		},
		{
			name: "nested list block given non-slice value",
			config: map[string]any{
				"instance_name":        "web-01",
				"forward_balancer_ids": "not-a-slice",
			},
		},
		{
			name:      "recompute references pure computed nested attribute",
			config:    map[string]any{"instance_name": "web-01"},
			recompute: []string{"system_disk.disk_id"},
		},
		{
			name:      "recompute uses slice index on single nested block",
			config:    map[string]any{"instance_name": "web-01"},
			recompute: []string{"system_disk[0].disk_type"},
		},
		{
			name:      "recompute has invalid slice index syntax",
			config:    map[string]any{"instance_name": "web-01"},
			recompute: []string{"forward_balancer_ids[abc].rule_id"},
		},
		{
			name:      "recompute uses unquoted map key instead of bracketed syntax",
			config:    map[string]any{"instance_name": "web-01"},
			recompute: []string{"labels_map.env.tag_id"},
		},
		{
			name:      "recompute uses map key syntax on list block",
			config:    map[string]any{"instance_name": "web-01"},
			recompute: []string{`forward_balancer_ids["0"].rule_id`},
		},
		{
			name:      "recompute uses slice index on map block",
			config:    map[string]any{"instance_name": "web-01"},
			recompute: []string{"labels_map[0].tag_id"},
		},
		{
			name: "attribute cty type mismatch in config",
			config: map[string]any{
				"instance_name": 12345,
			},
		},
		{
			name: "nested attribute cty type mismatch in config",
			config: map[string]any{
				"instance_name": "web-01",
				"system_disk":   map[string]any{"disk_size": "not-a-number"},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := iacplugin.ComposeProposedState(block, prior, tc.config, tc.recompute)
			assert.Error(t, err)
			assert.Equal(t, errf.InvalidParameter, errf.Error(err).Code)
		})
	}
}

type mockSouthbound struct {
	mu             sync.Mutex
	refreshCalls   int32
	applyCalls     int32
	planCalls      int32
	validateCalls  int32
	readDataCalls  int32
	lastLaunch     string
	lastApplyReq   *plugin.ApplyReq
	lastPlanReq    *plugin.PlanReq
	refreshState   map[string]any
	refreshErr     error
	applyData      *plugin.ApplyData
	applyErr       error
	planData       *plugin.PlanData
	planErr        error
	validateData   *plugin.ValidateData
	validateErr    error
	getResultData  *plugin.ApplyData
	stopData       *plugin.ApplyData
	importData     *plugin.StateData
	readDataResult *plugin.StateData
	listData       *plugin.ListData
}

func (m *mockSouthbound) Health(_ *kit.Kit) (*plugin.HealthData, error) {
	return &plugin.HealthData{PluginVersion: "1.2.0"}, nil
}

func (m *mockSouthbound) GetSchema(_ *kit.Kit) (*plugin.PluginSchema, error) {
	return nil, errors.New("unexpected GetSchema call")
}

func (m *mockSouthbound) Apply(_ *kit.Kit, req *plugin.ApplyReq) (*plugin.ApplyData, error) {
	atomic.AddInt32(&m.applyCalls, 1)
	m.mu.Lock()
	m.lastLaunch = req.LaunchConfig
	m.lastApplyReq = req
	data, err := m.applyData, m.applyErr
	m.mu.Unlock()
	return data, err
}

func (m *mockSouthbound) GetResult(_ *kit.Kit, req *plugin.GetResultReq) (*plugin.ApplyData, error) {
	m.mu.Lock()
	m.lastLaunch = req.LaunchConfig
	data := m.getResultData
	m.mu.Unlock()
	if data != nil {
		return data, nil
	}
	return &plugin.ApplyData{Status: enumor.IaCPluginTaskStatusSucceeded, ApplyID: req.ApplyID}, nil
}

func (m *mockSouthbound) Stop(_ *kit.Kit, req *plugin.StopReq) (*plugin.ApplyData, error) {
	m.mu.Lock()
	m.lastLaunch = req.LaunchConfig
	data := m.stopData
	m.mu.Unlock()
	if data != nil {
		return data, nil
	}
	return &plugin.ApplyData{Status: enumor.IaCPluginTaskStatusFailed, Message: "stopped"}, nil
}

func (m *mockSouthbound) Plan(_ *kit.Kit, req *plugin.PlanReq) (*plugin.PlanData, error) {
	atomic.AddInt32(&m.planCalls, 1)
	m.mu.Lock()
	m.lastLaunch = req.LaunchConfig
	m.lastPlanReq = req
	data, err := m.planData, m.planErr
	m.mu.Unlock()
	return data, err
}

func (m *mockSouthbound) Validate(_ *kit.Kit, req *plugin.ValidateReq) (*plugin.ValidateData, error) {
	atomic.AddInt32(&m.validateCalls, 1)
	m.mu.Lock()
	m.lastLaunch = req.LaunchConfig
	data, err := m.validateData, m.validateErr
	m.mu.Unlock()
	if err != nil {
		return nil, err
	}
	if data != nil {
		return data, nil
	}
	return &plugin.ValidateData{
		Diagnostics: []plugin.Diagnostic{{Message: "invalid field",
			Path: []plugin.PathStep{plugin.NewAttributeStep("bk_biz_id")}}},
	}, nil
}

func (m *mockSouthbound) Import(_ *kit.Kit, req *plugin.ImportReq) (*plugin.StateData, error) {
	m.mu.Lock()
	m.lastLaunch = req.LaunchConfig
	data := m.importData
	m.mu.Unlock()
	if data != nil {
		return data, nil
	}
	return &plugin.StateData{State: map[string]any{"import_id": req.ImportID}}, nil
}

func (m *mockSouthbound) Refresh(_ *kit.Kit, req *plugin.RefreshReq) (*plugin.StateData, error) {
	atomic.AddInt32(&m.refreshCalls, 1)
	m.mu.Lock()
	m.lastLaunch = req.LaunchConfig
	state, err := m.refreshState, m.refreshErr
	m.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return &plugin.StateData{State: state}, nil
}

func (m *mockSouthbound) ReadData(_ *kit.Kit, req *plugin.ReadDataReq) (*plugin.StateData, error) {
	atomic.AddInt32(&m.readDataCalls, 1)
	m.mu.Lock()
	m.lastLaunch = req.LaunchConfig
	data := m.readDataResult
	m.mu.Unlock()
	if data != nil {
		return data, nil
	}
	return &plugin.StateData{State: map[string]any{"biz_id": 213}}, nil
}

func (m *mockSouthbound) List(_ *kit.Kit, req *plugin.ListReq) (*plugin.ListData, error) {
	m.mu.Lock()
	m.lastLaunch = req.LaunchConfig
	data := m.listData
	m.mu.Unlock()
	if data != nil {
		return data, nil
	}
	return &plugin.ListData{Items: []plugin.ListItem{{ImportID: "1"}}}, nil
}

func newTestExecutor(sb plugin.Client) *Service {
	svc := New(nil, nil, nil, nil, Options{Enabled: true})
	svc.pluginCliMap.Store(pluginClientInfo{pluginName: "bkcmdb", apiPath: "/api/bkcmdb"}, sb)
	return svc
}

func TestExecutor_DriftDetectionShortCircuitAndConvertToCreate(t *testing.T) {
	priv, pubPEM := generateTestRSAKeyPair(t)
	routeCtx := buildTestRouteContext(pubPEM, map[string]any{"token": "tok_123"})
	sb := &mockSouthbound{
		refreshState: nil,
		applyData: &plugin.ApplyData{Status: enumor.IaCPluginTaskStatusSucceeded,
			State: map[string]any{"bk_host_id": 1}},
		planData: &plugin.PlanData{State: map[string]any{"bk_host_id": nil}, ReplacePaths: []string{}},
	}
	exec := newTestExecutor(sb)
	kt := kit.New()

	// AC-007: Delete when Refresh returns state=nil -> short-circuit without calling Apply or Plan
	delExecRes, err := exec.Execute(kt, routeCtx.Plugin, routeCtx.Schema, routeCtx.Properties, &proto.ExecuteReq{
		CommonInstanceReq: proto.CommonInstanceReq{Plugin: "bkcmdb", PluginInstanceID: "i1", TypeName: "bkcmdb_host"},
		PriorState:        map[string]any{"bk_host_id": 10086},
		Config:            nil,
	})
	assert.NoError(t, err)
	assert.Equal(t, enumor.IaCPluginTaskStatusSucceeded, delExecRes.Status)
	assert.Nil(t, delExecRes.State)
	assert.Equal(t, int32(0), atomic.LoadInt32(&sb.applyCalls))

	delPlanRes, err := exec.Plan(kt, routeCtx.Plugin, routeCtx.Schema, routeCtx.Properties, &proto.PlanReq{
		CommonInstanceReq: proto.CommonInstanceReq{Plugin: "bkcmdb", PluginInstanceID: "i1", TypeName: "bkcmdb_host"},
		PriorState:        map[string]any{"bk_host_id": 10086},
		Config:            nil,
	})
	assert.NoError(t, err)
	assert.Nil(t, delPlanRes.State)
	assert.Empty(t, delPlanRes.ReplacePaths)
	assert.Equal(t, int32(0), atomic.LoadInt32(&sb.planCalls))

	// AC-008: Update when Refresh returns state=nil -> converted to Create (PriorState=nil in southbound Apply)
	updExecRes, err := exec.Execute(kt, routeCtx.Plugin, routeCtx.Schema, routeCtx.Properties, &proto.ExecuteReq{
		CommonInstanceReq: proto.CommonInstanceReq{Plugin: "bkcmdb", PluginInstanceID: "i1", TypeName: "bkcmdb_host"},
		PriorState:        map[string]any{"bk_biz_id": 213, "bk_cloud_id": 0, "bk_host_id": 10086},
		Config:            map[string]any{"bk_biz_id": 213},
	})
	assert.NoError(t, err)
	assert.Equal(t, enumor.IaCPluginTaskStatusSucceeded, updExecRes.Status)
	assert.Equal(t, int32(1), atomic.LoadInt32(&sb.applyCalls))
	assert.Nil(t, sb.lastApplyReq.PriorState)
	assert.Equal(t, specialvalue.NewUnknown(), sb.lastApplyReq.ProposedState["bk_cloud_id"])
	assert.Equal(t, specialvalue.NewUnknown(), sb.lastApplyReq.ProposedState["bk_host_id"])
	decrypted := decryptLaunchConfig(t, priv, sb.lastLaunch)
	assert.Equal(t, "tok_123", decrypted["token"])
}

func TestExecutor_FailedApplyPreservesRefreshedStateAndAllEndpoints(t *testing.T) {
	priv, pubPEM := generateTestRSAKeyPair(t)
	routeCtx := buildTestRouteContext(pubPEM, map[string]any{"token": "tok_abc"})
	driftedState := map[string]any{"bk_biz_id": 213, "bk_cloud_id": 9, "bk_host_id": 10086}
	sb := &mockSouthbound{
		refreshState: driftedState,
		applyData: &plugin.ApplyData{
			Status:  enumor.IaCPluginTaskStatusFailed,
			Message: "apply err",
			State:   nil,
		},
	}
	exec := newTestExecutor(sb)
	kt := kit.New()
	commonReq := proto.CommonInstanceReq{Plugin: "bkcmdb", PluginInstanceID: "i1", TypeName: "bkcmdb_host"}

	// AC-011: Execute failed with nil state returns drifted state from pre-Refresh and outer error is nil
	execRes, err := exec.Execute(kt, routeCtx.Plugin, routeCtx.Schema, routeCtx.Properties, &proto.ExecuteReq{
		CommonInstanceReq: commonReq,
		PriorState:        map[string]any{"bk_biz_id": 213, "bk_cloud_id": 0, "bk_host_id": 10086},
		Config:            map[string]any{"bk_biz_id": 213},
	})
	assert.NoError(t, err)
	assert.Equal(t, enumor.IaCPluginTaskStatusFailed, execRes.Status)
	assert.Equal(t, "apply err", execRes.Message)
	assert.Equal(t, driftedState, execRes.State)

	// Health + Remaining 7 endpoints + RSA decrypt verification
	hRes, err := exec.Health(kt, routeCtx.Plugin)
	assert.NoError(t, err)
	assert.Equal(t, "1.2.0", hRes.PluginVersion)

	valRes, err := exec.Validate(kt, routeCtx.Plugin, routeCtx.Properties, &proto.ValidateReq{
		CommonInstanceReq: commonReq,
		ConfigType:        proto.ConfigTypeResource,
		Config:            map[string]any{},
	})
	assert.NoError(t, err)
	assert.Len(t, valRes.Diagnostics, 1)

	_, err = exec.GetResult(kt, routeCtx.Plugin, routeCtx.Properties,
		&proto.GetResultReq{CommonInstanceReq: commonReq, ApplyID: "ap-1"})
	assert.NoError(t, err)
	_, err = exec.Stop(kt, routeCtx.Plugin, routeCtx.Properties,
		&proto.StopReq{CommonInstanceReq: commonReq, ApplyID: "ap-1"})
	assert.NoError(t, err)
	_, err = exec.Import(kt, routeCtx.Plugin, routeCtx.Properties,
		&proto.ImportReq{CommonInstanceReq: commonReq, ImportID: "imp-1"})
	assert.NoError(t, err)
	_, err = exec.Refresh(kt, routeCtx.Plugin, routeCtx.Properties,
		&proto.RefreshReq{CommonInstanceReq: commonReq, State: map[string]any{"id": 1}})
	assert.NoError(t, err)
	_, err = exec.ReadData(kt, routeCtx.Plugin, routeCtx.Schema, routeCtx.Properties,
		&proto.ReadDataReq{CommonInstanceReq: commonReq, Config: map[string]any{}})
	assert.NoError(t, err)
	_, err = exec.List(kt, routeCtx.Plugin, routeCtx.Properties,
		&proto.ListReq{CommonInstanceReq: commonReq, Limit: 10})
	assert.NoError(t, err)
	assert.Equal(t, "tok_abc", decryptLaunchConfig(t, priv, sb.lastLaunch)["token"])
}

func TestExecutor_GatewayFailureAndRSAPayloadLimit(t *testing.T) {
	_, pubPEM := generateTestRSAKeyPair(t)
	sb := &mockSouthbound{
		applyErr: errors.New("gateway 503"),
	}
	exec := newTestExecutor(sb)
	kt := kit.New()
	commonReq := proto.CommonInstanceReq{Plugin: "bkcmdb", PluginInstanceID: "i1", TypeName: "bkcmdb_host"}

	// AC-012: Southbound gateway failure -> errf.Aborted (2000006)
	routeCtx := buildTestRouteContext(pubPEM, map[string]any{"token": "short"})
	_, err := exec.Execute(kt, routeCtx.Plugin, routeCtx.Schema, routeCtx.Properties, &proto.ExecuteReq{
		CommonInstanceReq: commonReq,
		Config:            map[string]any{"bk_biz_id": 213},
	})
	assert.Error(t, err)
	assert.Equal(t, errf.Aborted, errf.Error(err).Code)

	// RSA payload > keyBytes - 66 (318 bytes) -> errf.InvalidParameter (2000001) and 0 additional southbound calls
	callsBefore := atomic.LoadInt32(&sb.applyCalls)
	oversizedCtx := buildTestRouteContext(pubPEM, map[string]any{"big": strings.Repeat("x", 400)})
	_, err = exec.Execute(kt, oversizedCtx.Plugin, oversizedCtx.Schema, oversizedCtx.Properties, &proto.ExecuteReq{
		CommonInstanceReq: commonReq,
		Config:            map[string]any{"bk_biz_id": 213},
	})
	assert.Error(t, err)
	assert.Equal(t, errf.InvalidParameter, errf.Error(err).Code)
	assert.Equal(t, callsBefore, atomic.LoadInt32(&sb.applyCalls))
}

type nilDataSouthbound struct{}

func (nilDataSouthbound) Health(*kit.Kit) (*plugin.HealthData, error) { return nil, nil }
func (nilDataSouthbound) GetSchema(*kit.Kit) (*plugin.PluginSchema, error) {
	return nil, nil
}
func (nilDataSouthbound) Apply(*kit.Kit, *plugin.ApplyReq) (*plugin.ApplyData, error) {
	return nil, nil
}
func (nilDataSouthbound) GetResult(*kit.Kit, *plugin.GetResultReq) (*plugin.ApplyData, error) {
	return nil, nil
}
func (nilDataSouthbound) Stop(*kit.Kit, *plugin.StopReq) (*plugin.ApplyData, error) {
	return nil, nil
}
func (nilDataSouthbound) Plan(*kit.Kit, *plugin.PlanReq) (*plugin.PlanData, error) {
	return nil, nil
}
func (nilDataSouthbound) Validate(*kit.Kit, *plugin.ValidateReq) (*plugin.ValidateData, error) {
	return nil, nil
}
func (nilDataSouthbound) Import(*kit.Kit, *plugin.ImportReq) (*plugin.StateData, error) {
	return nil, nil
}
func (nilDataSouthbound) Refresh(*kit.Kit, *plugin.RefreshReq) (*plugin.StateData, error) {
	return nil, nil
}
func (nilDataSouthbound) ReadData(*kit.Kit, *plugin.ReadDataReq) (*plugin.StateData, error) {
	return nil, nil
}
func (nilDataSouthbound) List(*kit.Kit, *plugin.ListReq) (*plugin.ListData, error) {
	return nil, nil
}

func TestExecutor_NilSouthboundResponseReturnsAborted(t *testing.T) {
	_, pubPEM := generateTestRSAKeyPair(t)
	routeCtx := buildTestRouteContext(pubPEM, map[string]any{"token": "tok"})
	exec := newTestExecutor(nilDataSouthbound{})
	kt := kit.New()
	commonReq := proto.CommonInstanceReq{Plugin: "bkcmdb", PluginInstanceID: "i1", TypeName: "bkcmdb_host"}

	// Delete with pre-Refresh returning nil data MUST fail with Aborted instead of short-circuiting as deleted.
	_, err := exec.Execute(kt, routeCtx.Plugin, routeCtx.Schema, routeCtx.Properties, &proto.ExecuteReq{
		CommonInstanceReq: commonReq,
		PriorState:        map[string]any{"bk_host_id": 10086},
		Config:            nil,
	})
	assert.Error(t, err)
	assert.Equal(t, errf.Aborted, errf.Error(err).Code)

	// Create (no pre-Refresh) with Apply/Plan returning nil data must return Aborted without panicking.
	_, err = exec.Execute(kt, routeCtx.Plugin, routeCtx.Schema, routeCtx.Properties, &proto.ExecuteReq{
		CommonInstanceReq: commonReq,
		Config:            map[string]any{"bk_biz_id": 213},
	})
	assert.Error(t, err)
	assert.Equal(t, errf.Aborted, errf.Error(err).Code)

	_, err = exec.Plan(kt, routeCtx.Plugin, routeCtx.Schema, routeCtx.Properties, &proto.PlanReq{
		CommonInstanceReq: commonReq,
		Config:            map[string]any{"bk_biz_id": 213},
	})
	assert.Error(t, err)
	assert.Equal(t, errf.Aborted, errf.Error(err).Code)

	_, err = exec.GetResult(kt, routeCtx.Plugin, routeCtx.Properties,
		&proto.GetResultReq{CommonInstanceReq: commonReq, ApplyID: "ap-1"})
	assert.Equal(t, errf.Aborted, errf.Error(err).Code)
	_, err = exec.Stop(kt, routeCtx.Plugin, routeCtx.Properties,
		&proto.StopReq{CommonInstanceReq: commonReq, ApplyID: "ap-1"})
	assert.Equal(t, errf.Aborted, errf.Error(err).Code)
	_, err = exec.Validate(kt, routeCtx.Plugin, routeCtx.Properties,
		&proto.ValidateReq{CommonInstanceReq: commonReq, Config: map[string]any{}})
	assert.Equal(t, errf.Aborted, errf.Error(err).Code)
	_, err = exec.Import(kt, routeCtx.Plugin, routeCtx.Properties,
		&proto.ImportReq{CommonInstanceReq: commonReq, ImportID: "imp-1"})
	assert.Equal(t, errf.Aborted, errf.Error(err).Code)
	_, err = exec.Refresh(kt, routeCtx.Plugin, routeCtx.Properties,
		&proto.RefreshReq{CommonInstanceReq: commonReq, State: map[string]any{"id": 1}})
	assert.Equal(t, errf.Aborted, errf.Error(err).Code)
	_, err = exec.ReadData(kt, routeCtx.Plugin, routeCtx.Schema, routeCtx.Properties,
		&proto.ReadDataReq{CommonInstanceReq: commonReq, Config: map[string]any{}})
	assert.Equal(t, errf.Aborted, errf.Error(err).Code)
	_, err = exec.List(kt, routeCtx.Plugin, routeCtx.Properties,
		&proto.ListReq{CommonInstanceReq: commonReq, Limit: 10})
	assert.Equal(t, errf.Aborted, errf.Error(err).Code)
}

func TestZeroSecretLeakAnd50GoroutineConcurrency(t *testing.T) {
	const secretMarker = "SK_SUPER_SECRET_12345"
	logDir := t.TempDir()
	logs.InitLogger(logs.LogConfig{
		LogDir:         logDir,
		LogMaxSize:     500,
		LogLineMaxSize: 2,
		LogMaxNum:      5,
		ToStdErr:       false,
		AlsoToStdErr:   false,
		Verbosity:      3,
	})

	_, pubPEM := generateTestRSAKeyPair(t)
	sb := &mockSouthbound{
		refreshState: map[string]any{"bk_biz_id": 213, "bk_host_id": 10086},
		applyData: &plugin.ApplyData{Status: enumor.IaCPluginTaskStatusSucceeded,
			State: map[string]any{"bk_host_id": 10086}},
		planData: &plugin.PlanData{State: map[string]any{"bk_host_id": 10086}, ReplacePaths: []string{}},
	}
	exec := newTestExecutor(sb)
	routeCtx := buildTestRouteContext(pubPEM, map[string]any{
		"host":       "https://cmdb.example.com",
		"secret_key": secretMarker,
	})

	// 1. 50 goroutines concurrently invoking all runtime endpoints + Health
	run50GoroutinesAllEndpoints(t, exec, routeCtx)

	// 2. Trigger failure and oversized paths to verify secret never leaks in errors or logs
	kt := kit.New()
	sb.mu.Lock()
	sb.applyErr = errors.New("gateway down")
	sb.mu.Unlock()
	_, failErr := exec.Execute(kt, routeCtx.Plugin, routeCtx.Schema, routeCtx.Properties, &proto.ExecuteReq{
		CommonInstanceReq: proto.CommonInstanceReq{Plugin: "bkcmdb", PluginInstanceID: "inst-1",
			TypeName: "bkcmdb_host"},
		Config: map[string]any{"bk_biz_id": 213},
	})
	assert.Error(t, failErr)
	assert.NotContains(t, failErr.Error(), secretMarker)

	logs.CloseLogs()
	entries, _ := os.ReadDir(logDir)
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		content, readErr := os.ReadFile(filepath.Join(logDir, entry.Name()))
		assert.NoError(t, readErr)
		assert.NotContains(t, string(content), secretMarker)
	}
}

func run50GoroutinesAllEndpoints(t *testing.T, exec *Service, routeCtx *testPluginFixture) {
	t.Helper()
	const workers = 50
	var wg sync.WaitGroup
	wg.Add(workers)

	commonRes := proto.CommonInstanceReq{Plugin: "bkcmdb", PluginInstanceID: "inst-1", TypeName: "bkcmdb_host"}
	commonDS := proto.CommonInstanceReq{Plugin: "bkcmdb", PluginInstanceID: "inst-1", TypeName: "bkcmdb_biz"}

	for i := 0; i < workers; i++ {
		go func() {
			defer wg.Done()
			kt := kit.New()
			_, err := exec.Health(kt, routeCtx.Plugin)
			assert.NoError(t, err)
			_, err = exec.Execute(kt, routeCtx.Plugin, routeCtx.Schema, routeCtx.Properties,
				&proto.ExecuteReq{CommonInstanceReq: commonRes, Config: map[string]any{"bk_biz_id": 213}})
			assert.NoError(t, err)
			_, err = exec.Plan(kt, routeCtx.Plugin, routeCtx.Schema, routeCtx.Properties,
				&proto.PlanReq{CommonInstanceReq: commonRes, Config: map[string]any{"bk_biz_id": 213}})
			assert.NoError(t, err)
			_, err = exec.GetResult(kt, routeCtx.Plugin, routeCtx.Properties,
				&proto.GetResultReq{CommonInstanceReq: commonRes, ApplyID: "ap-1"})
			assert.NoError(t, err)
			_, err = exec.Stop(kt, routeCtx.Plugin, routeCtx.Properties,
				&proto.StopReq{CommonInstanceReq: commonRes, ApplyID: "ap-1"})
			assert.NoError(t, err)
			_, err = exec.Validate(kt, routeCtx.Plugin, routeCtx.Properties, &proto.ValidateReq{
				CommonInstanceReq: commonRes,
				ConfigType:        proto.ConfigTypeResource,
				Config:            map[string]any{"bk_biz_id": 213},
			})
			assert.NoError(t, err)
			_, err = exec.Import(kt, routeCtx.Plugin, routeCtx.Properties,
				&proto.ImportReq{CommonInstanceReq: commonRes, ImportID: "imp-1"})
			assert.NoError(t, err)
			_, err = exec.Refresh(kt, routeCtx.Plugin, routeCtx.Properties,
				&proto.RefreshReq{CommonInstanceReq: commonRes, State: map[string]any{"bk_host_id": 1}})
			assert.NoError(t, err)
			_, err = exec.ReadData(kt, routeCtx.Plugin, routeCtx.Schema, routeCtx.Properties,
				&proto.ReadDataReq{CommonInstanceReq: commonDS, Config: map[string]any{}})
			assert.NoError(t, err)
			_, err = exec.List(kt, routeCtx.Plugin, routeCtx.Properties,
				&proto.ListReq{CommonInstanceReq: commonRes, Limit: 10})
			assert.NoError(t, err)
		}()
	}
	wg.Wait()
}

func TestComposeProposedState_UnknownNestedBlocksAndPureComputedReject(t *testing.T) {
	block := buildNestedResourceBlock()

	// Whole nested block & nested attribute as unknown, plus element-level unknown in list/map
	cfg := map[string]any{
		"instance_name": "vm-1",
		"network":       specialvalue.NewUnknown(),
		"system_disk":   specialvalue.NewUnknown(),
		"forward_balancer_ids": []any{
			map[string]any{"load_balancer_id": "lb-1"},
			specialvalue.NewUnknown(),
		},
		"labels_map": map[string]any{
			"env": specialvalue.NewUnknown(),
		},
	}
	proposed, err := iacplugin.ComposeProposedState(block, nil, cfg, nil)
	assert.NoError(t, err)
	assert.Equal(t, specialvalue.NewUnknown(), proposed["id"])
	assert.Equal(t, specialvalue.NewUnknown(), proposed["network"])
	assert.Equal(t, specialvalue.NewUnknown(), proposed["system_disk"])
	balancers := proposed["forward_balancer_ids"].([]any)
	assert.Equal(t, specialvalue.NewUnknown(), balancers[1])
	labels := proposed["labels_map"].(map[string]any)
	assert.Equal(t, specialvalue.NewUnknown(), labels["env"])

	// Pure computed attribute set to unknown must still be rejected
	_, err = iacplugin.ComposeProposedState(block, nil, map[string]any{
		"instance_name": "vm-1",
		"id":            specialvalue.NewUnknown(),
	}, nil)
	assert.Error(t, err)
	assert.Equal(t, errf.InvalidParameter, errf.Error(err).Code)
}

func TestComposeProposedState_ScalarAndCollectionUnknownCtyValidation(t *testing.T) {
	block := &tfjson.SchemaBlock{
		Attributes: map[string]*tfjson.SchemaAttribute{
			"id":    {AttributeType: cty.String, Computed: true},
			"name":  {AttributeType: cty.String, Required: true},
			"count": {AttributeType: cty.Number, Optional: true},
			"sg_ids": {
				AttributeType: cty.List(cty.String),
				Optional:      true,
			},
			"tags": {
				AttributeType: cty.Map(cty.String),
				Optional:      true,
			},
			"meta": {
				AttributeType: cty.Object(map[string]cty.Type{"env": cty.String, "port": cty.Number}),
				Optional:      true,
			},
			"pair": {
				AttributeType: cty.Tuple([]cty.Type{cty.String, cty.Number}),
				Optional:      true,
			},
		},
	}

	cfg := map[string]any{
		"name":   specialvalue.NewUnknown(),
		"count":  specialvalue.NewUnknown(),
		"sg_ids": []any{"sg-1", specialvalue.NewUnknown()},
		"tags":   map[string]any{"env": "prod", "sg": specialvalue.NewUnknown()},
		"meta":   map[string]any{"env": specialvalue.NewUnknown(), "port": 80},
		"pair":   []any{specialvalue.NewUnknown(), 443},
	}
	proposed, err := iacplugin.ComposeProposedState(block, nil, cfg, nil)
	assert.NoError(t, err)
	assert.Equal(t, specialvalue.NewUnknown(), proposed["id"])
	assert.Equal(t, specialvalue.NewUnknown(), proposed["name"])
	assert.Equal(t, []any{"sg-1", specialvalue.NewUnknown()}, proposed["sg_ids"])

	// Whole object/list/map unknown also passes cty validation
	wholeUnk := map[string]any{
		"name":   "vm-1",
		"sg_ids": specialvalue.NewUnknown(),
		"tags":   specialvalue.NewUnknown(),
		"meta":   specialvalue.NewUnknown(),
		"pair":   specialvalue.NewUnknown(),
	}
	_, err = iacplugin.ComposeProposedState(block, nil, wholeUnk, nil)
	assert.NoError(t, err)

	// Malformed special value or wrong concrete type must still be rejected
	_, err = iacplugin.ComposeProposedState(block, nil, map[string]any{
		"name": map[string]any{constant.IaCSpecialValueKey: "bad"},
	}, nil)
	assert.Error(t, err)
	assert.Equal(t, errf.InvalidParameter, errf.Error(err).Code)
}

func TestComposeProposedState_MapAndDynamicSpecialValueValidation(t *testing.T) {
	block := &tfjson.SchemaBlock{
		Attributes: map[string]*tfjson.SchemaAttribute{
			"tags":     {AttributeType: cty.Map(cty.String), Optional: true},
			"dyn":      {AttributeType: cty.DynamicPseudoType, Optional: true},
			"dyn_list": {AttributeType: cty.List(cty.DynamicPseudoType), Optional: true},
			"dyn_map":  {AttributeType: cty.Map(cty.DynamicPseudoType), Optional: true},
		},
	}
	unk := specialvalue.NewUnknown()
	bad := map[string]any{constant.IaCSpecialValueKey: "bad"}
	extra := map[string]any{constant.IaCSpecialValueKey: constant.IaCSpecialValueUnknown, "env": "prod"}

	validCfg := map[string]any{
		"tags":     map[string]any{"env": "prod", "k": unk},
		"dyn":      unk,
		"dyn_list": []any{"ok", unk},
		"dyn_map":  map[string]any{"k": unk},
	}
	_, err := iacplugin.ComposeProposedState(block, nil, validCfg, nil)
	assert.NoError(t, err)

	invalidCfgs := []map[string]any{
		{"tags": bad},
		{"tags": extra},
		{"dyn": bad},
		{"dyn": extra},
		{"dyn_list": []any{bad}},
		{"dyn_list": []any{extra}},
		{"dyn_map": bad},
		{"dyn_map": extra},
		{"dyn_map": map[string]any{"k": bad}},
	}
	for _, cfg := range invalidCfgs {
		_, err := iacplugin.ComposeProposedState(block, nil, cfg, nil)
		assert.Error(t, err)
		assert.Equal(t, errf.InvalidParameter, errf.Error(err).Code)
	}
}

func TestExecutor_ReadDataDeferredAndValidation(t *testing.T) {
	_, pubPEM := generateTestRSAKeyPair(t)
	kt := kit.New()
	commonDS := proto.CommonInstanceReq{Plugin: "bkcmdb", PluginInstanceID: "i1", TypeName: "bkcmdb_biz"}
	unkCfg := map[string]any{"name": "web-sg", "security_group_id": specialvalue.NewUnknown()}

	// 1. Capabilities.Validate == true and /validate passes -> 1 validate, 0 read_data, composed deferred state
	sbPass := &mockSouthbound{validateData: &plugin.ValidateData{Diagnostics: []plugin.Diagnostic{}}}
	ctxPass := buildTestRouteContext(pubPEM, map[string]any{"endpoint": "https://cmdb.example.com"})
	resPass, err := newTestExecutor(sbPass).ReadData(kt, ctxPass.Plugin, ctxPass.Schema, ctxPass.Properties,
		&proto.ReadDataReq{CommonInstanceReq: commonDS, Config: unkCfg})
	assert.NoError(t, err)
	assert.Equal(t, int32(1), atomic.LoadInt32(&sbPass.validateCalls))
	assert.Equal(t, int32(0), atomic.LoadInt32(&sbPass.readDataCalls))
	assert.Equal(t, "web-sg", resPass.State["name"])
	assert.Equal(t, specialvalue.NewUnknown(), resPass.State["bk_biz_id"])
	assert.Equal(t, specialvalue.NewUnknown(), resPass.State["vpc_id"])

	// 2. Capabilities.Validate == true and /validate returns Error diagnostic -> State nil, 0 read_data
	sbFail := &mockSouthbound{validateData: &plugin.ValidateData{
		Diagnostics: []plugin.Diagnostic{{Message: "invalid name"}},
	}}
	resFail, err := newTestExecutor(sbFail).ReadData(kt, ctxPass.Plugin, ctxPass.Schema, ctxPass.Properties,
		&proto.ReadDataReq{CommonInstanceReq: commonDS, Config: unkCfg})
	assert.NoError(t, err)
	assert.Nil(t, resFail.State)
	assert.Len(t, resFail.Diagnostics, 1)
	assert.Equal(t, int32(0), atomic.LoadInt32(&sbFail.readDataCalls))

	// 3. Capabilities.Validate == false -> 0 validate, 0 read_data, direct deferred state
	sbNoVal := &mockSouthbound{}
	ctxNoVal := buildTestRouteContext(pubPEM, map[string]any{"endpoint": "https://cmdb.example.com"})
	ctxNoVal.Schema.Capabilities.Validate = false
	resNoVal, err := newTestExecutor(sbNoVal).ReadData(kt, ctxNoVal.Plugin, ctxNoVal.Schema, ctxNoVal.Properties,
		&proto.ReadDataReq{CommonInstanceReq: commonDS, Config: unkCfg})
	assert.NoError(t, err)
	assert.Equal(t, int32(0), atomic.LoadInt32(&sbNoVal.validateCalls))
	assert.Equal(t, int32(0), atomic.LoadInt32(&sbNoVal.readDataCalls))
	assert.Equal(t, specialvalue.NewUnknown(), resNoVal.State["bk_biz_id"])
}

func TestExecutor_ResponseBoundaryValidationAndRedaction(t *testing.T) {
	const maskedVal = "MASKED_SENSITIVE_MARKER_9981"
	_, pubPEM := generateTestRSAKeyPair(t)
	kt := kit.New()
	ctx := buildTestRouteContext(pubPEM, map[string]any{"masked_cred": maskedVal})
	commonRes := proto.CommonInstanceReq{Plugin: "bkcmdb", PluginInstanceID: "i1", TypeName: "bkcmdb_host"}
	commonDS := proto.CommonInstanceReq{Plugin: "bkcmdb", PluginInstanceID: "i1", TypeName: "bkcmdb_biz"}
	unkState := map[string]any{"bk_host_id": specialvalue.NewUnknown()}
	badState := map[string]any{"bk_host_id": map[string]any{constant.IaCSpecialValueKey: "bad"}}

	sb := &mockSouthbound{
		planData:       &plugin.PlanData{State: badState},
		applyData:      &plugin.ApplyData{Status: enumor.IaCPluginTaskStatusSucceeded, State: unkState},
		getResultData:  &plugin.ApplyData{Status: enumor.IaCPluginTaskStatusSucceeded, State: unkState},
		stopData:       &plugin.ApplyData{Status: enumor.IaCPluginTaskStatusFailed, State: unkState},
		importData:     &plugin.StateData{State: unkState},
		refreshState:   unkState,
		readDataResult: &plugin.StateData{State: unkState},
		listData:       &plugin.ListData{Items: []plugin.ListItem{{ImportID: "1", State: unkState}}},
	}
	exec := newTestExecutor(sb)

	errs := []error{}
	_, err := exec.Plan(kt, ctx.Plugin, ctx.Schema, ctx.Properties,
		&proto.PlanReq{CommonInstanceReq: commonRes, Config: map[string]any{"bk_biz_id": 1}})
	errs = append(errs, err)
	_, err = exec.Execute(kt, ctx.Plugin, ctx.Schema, ctx.Properties,
		&proto.ExecuteReq{CommonInstanceReq: commonRes, Config: map[string]any{"bk_biz_id": 1}})
	errs = append(errs, err)
	_, err = exec.Execute(kt, ctx.Plugin, ctx.Schema, ctx.Properties,
		&proto.ExecuteReq{CommonInstanceReq: commonRes, PriorState: map[string]any{"bk_biz_id": 1},
			Config: map[string]any{"bk_biz_id": 1}})
	errs = append(errs, err)
	_, err = exec.GetResult(kt, ctx.Plugin, ctx.Properties,
		&proto.GetResultReq{CommonInstanceReq: commonRes, ApplyID: "ap-1"})
	errs = append(errs, err)
	_, err = exec.Stop(kt, ctx.Plugin, ctx.Properties, &proto.StopReq{CommonInstanceReq: commonRes, ApplyID: "ap-1"})
	errs = append(errs, err)
	_, err = exec.Import(kt, ctx.Plugin, ctx.Properties, &proto.ImportReq{CommonInstanceReq: commonRes, ImportID: "1"})
	errs = append(errs, err)
	_, err = exec.Refresh(kt, ctx.Plugin, ctx.Properties,
		&proto.RefreshReq{CommonInstanceReq: commonRes, State: map[string]any{"bk_host_id": 1}})
	errs = append(errs, err)
	_, err = exec.ReadData(kt, ctx.Plugin, ctx.Schema, ctx.Properties,
		&proto.ReadDataReq{CommonInstanceReq: commonDS, Config: map[string]any{"name": "sg"}})
	errs = append(errs, err)
	_, err = exec.List(kt, ctx.Plugin, ctx.Properties, &proto.ListReq{CommonInstanceReq: commonRes, Limit: 10})
	errs = append(errs, err)

	for _, e := range errs {
		assert.Error(t, e)
		assert.Equal(t, errf.Aborted, errf.Error(e).Code)
		assert.NotContains(t, e.Error(), maskedVal)
	}
}
