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

package actioniac

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	coreiac "hcm/pkg/api/core/iac"
	dataiac "hcm/pkg/api/data-service/iac"
	proto "hcm/pkg/api/hc-service/iac-plugin"
	taskserver "hcm/pkg/api/task-server"
	dataservice "hcm/pkg/client/data-service"
	"hcm/pkg/criteria/enumor"
	"hcm/pkg/criteria/errf"
	tabletypes "hcm/pkg/dal/table/types"
	"hcm/pkg/iac/iacstate"
	"hcm/pkg/iacparser"
	"hcm/pkg/kit"
	restcli "hcm/pkg/rest/client"
	cvt "hcm/pkg/tools/converter"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBuildResourcePlanReq(t *testing.T) {
	provCfg := map[string]any{"region": "ap-nanjing"}
	block := &iacparser.Block{
		Plugin:           "tencentcloud",
		PluginInstanceID: "inst-1",
		TypeName:         "tencentcloud_instance",
		ProviderConfig:   provCfg,
		Lifecycle:        &iacparser.Lifecycle{Recompute: []string{"instance_name"}},
	}
	prior := &iacstate.StateObject{
		State:    map[string]any{"id": "ins-1"},
		Private:  "sample-meta",
		Identity: map[string]any{"uid": "u-1"},
	}
	cfg := map[string]any{"availability_zone": "ap-guangzhou-6"}

	// 普通存量更新：透传 Prior、Recompute 与 Block.ProviderConfig
	updateReq := buildResourcePlanReq(&taskserver.PlanNodeTaskParam{
		Block: block,
		Prior: prior,
	}, cfg, nil)
	assert.Equal(t, provCfg, updateReq.ProviderConfig)
	assert.Equal(t, prior.State, updateReq.PriorState)
	assert.Equal(t, cvt.ValToPtr(prior.Private), updateReq.PriorPrivate)
	assert.Equal(t, prior.Identity, updateReq.PriorIdentity)
	assert.Equal(t, []string{"instance_name"}, updateReq.Recompute)

	// 命中 replace_triggered_by：按新建资源规划，Prior 与 Recompute 全部置空，ProviderConfig 仍正常透传
	replaceReq := buildResourcePlanReq(&taskserver.PlanNodeTaskParam{
		Block: block,
		Prior: prior,
	}, cfg, []string{"tencentcloud_security_group.sg.id"})
	assert.Equal(t, provCfg, replaceReq.ProviderConfig)
	assert.Nil(t, replaceReq.PriorState)
	assert.Nil(t, replaceReq.PriorPrivate)
	assert.Nil(t, replaceReq.PriorIdentity)
	assert.Nil(t, replaceReq.Recompute)

	// 首次新建（Prior == nil）：Prior 与 Recompute 均为空
	createReq := buildResourcePlanReq(&taskserver.PlanNodeTaskParam{
		Block: &iacparser.Block{Plugin: "tencentcloud", PluginInstanceID: "inst-1", TypeName: "tencentcloud_instance"},
	}, cfg, nil)
	assert.Nil(t, createReq.ProviderConfig)
	assert.Nil(t, createReq.PriorState)
	assert.Nil(t, createReq.Recompute)
}

func TestExtractImportID(t *testing.T) {
	id, err := extractImportID(map[string]any{"import_id": "vpc-001"})
	require.NoError(t, err)
	assert.Equal(t, "vpc-001", id)

	for _, cfg := range []map[string]any{
		nil,
		{},
		{"import_id": ""},
		{"import_id": "   "},
		{"import_id": 123},
	} {
		_, err = extractImportID(cfg)
		require.Error(t, err)
	}
}

func TestTrialEvalPlanPendingExprs(t *testing.T) {
	upstream := map[string]*UpstreamPlanInfo{
		"data.bkcmdb_biz.target": {
			Result: &taskserver.PlanTaskResult{
				BlockID:      "data.bkcmdb_biz.target",
				PlannedState: map[string]any{"bk_biz_id": float64(213)},
			},
		},
		"tencentcloud_subnet.app": {
			Result: &taskserver.PlanTaskResult{
				BlockID:      "tencentcloud_subnet.app",
				PlannedState: map[string]any{"id": nil},
			},
		},
	}

	// 已知数据源属性正常回填；引用新建上游未生成属性导致求值报错时跳过并保留原占位
	cfg := map[string]any{"bk_biz_id": nil, "subnet_name": nil}
	pending := map[string]string{
		"bk_biz_id":   "data.bkcmdb_biz.target.bk_biz_id",
		"subnet_name": `"web-${tencentcloud_subnet.app.id}"`,
	}
	got := trialEvalPlanPendingExprs(kit.New(), cfg, pending, upstream)
	assert.Equal(t, int64(213), got["bk_biz_id"])
	assert.Nil(t, got["subnet_name"])
}

func TestBuildResourcePlanTaskResult(t *testing.T) {
	param := &taskserver.PlanNodeTaskParam{
		BlockID: "tencentcloud_vpc.main",
		Kind:    enumor.BlockKindResource,
		Prior:   &iacstate.StateObject{State: map[string]any{"id": "vpc-1", "port": int64(80)}},
	}

	// 存量无差异（含 int/float64 数字类型一致）
	noDiff := buildResourcePlanTaskResult(param, &proto.PlanResult{
		State: map[string]any{"id": "vpc-1", "port": float64(80)},
	}, nil)
	assert.False(t, cvt.PtrToVal(noDiff.HasDiff))

	// 存量字段变化
	changed := buildResourcePlanTaskResult(param, &proto.PlanResult{
		State: map[string]any{"id": "vpc-1", "port": float64(443)},
	}, nil)
	assert.True(t, cvt.PtrToVal(changed.HasDiff))

	// 命中 replace_triggered_by 或 ReplacePaths
	replaced := buildResourcePlanTaskResult(param, &proto.PlanResult{
		State:        map[string]any{"id": "vpc-1", "port": float64(80)},
		ReplacePaths: []string{"cidr_block"},
	}, []string{"tencentcloud_security_group.sg.id"})
	assert.True(t, cvt.PtrToVal(replaced.HasDiff))
	assert.Equal(t, []string{"cidr_block"}, replaced.ReplacePaths)
	assert.Equal(t, []string{"tencentcloud_security_group.sg.id"}, replaced.TriggeredBy)
}

func TestEvalPlanProviderConfigAndApplyProviderWiring(t *testing.T) {
	upstream := map[string]*UpstreamPlanInfo{
		"data.bkcmdb_set.cluster": {
			Result: &taskserver.PlanTaskResult{
				BlockID:      "data.bkcmdb_set.cluster",
				PlannedState: map[string]any{"region": "ap-nanjing", "opt_zone": nil},
			},
		},
	}

	// Static provider_config passes through without evaluating upstream
	staticCfg, err := evalPlanProviderConfig(&iacparser.Block{
		ProviderConfig: map[string]any{"region": "ap-guangzhou"},
	}, nil)
	require.NoError(t, err)
	assert.Equal(t, map[string]any{"region": "ap-guangzhou"}, staticCfg)

	// Dynamic provider_pending_exprs (including true null value) evaluates against upstream PlannedState
	dynCfg, err := evalPlanProviderConfig(&iacparser.Block{
		ProviderConfig: map[string]any{"protocol": "HTTPS"},
		ProviderPendingExprs: map[string]string{
			"region": "data.bkcmdb_set.cluster.region",
			"zone":   "data.bkcmdb_set.cluster.opt_zone",
		},
	}, upstream)
	require.NoError(t, err)
	assert.Equal(t, map[string]any{"protocol": "HTTPS", "region": "ap-nanjing", "zone": nil}, dynCfg)

	// Unresolvable dynamic provider expression blocks Plan immediately instead of skipping
	_, err = evalPlanProviderConfig(&iacparser.Block{
		ProviderPendingExprs: map[string]string{"host": `"https://${tencentcloud_tke.new.endpoint}"`},
	}, upstream)
	require.Error(t, err)

	// Apply state snapshot persists evaluated ProviderConfig; destroy & deposed destroy use Prior.ProviderConfig
	evalProv := map[string]any{"region": "ap-nanjing"}
	blk := &iacparser.Block{
		Plugin: "tencentcloud", PluginInstanceID: "tc-1", TypeName: "tencentcloud_vpc",
		DependsOn:      []string{"data.bkcmdb_set.cluster"},
		ProviderConfig: evalProv,
	}
	execReq := buildResourceExecuteReq(&taskserver.ApplyNodeTaskParam{Block: blk}, map[string]any{"cidr": "10.0.0.0/16"})
	assert.Equal(t, evalProv, execReq.ProviderConfig)

	savedObj := buildStateObjectFromExecute(&taskserver.ApplyNodeTaskParam{Block: blk},
		&proto.ExecuteResult{State: map[string]any{"id": "vpc-nj"}})
	assert.Equal(t, evalProv, savedObj.ProviderConfig)

	destroyParam := &taskserver.ApplyNodeTaskParam{
		Op:         enumor.ApplyOpDestroy,
		DeposedKey: "deposed-01",
		Prior: &iacstate.StateObject{
			Plugin: "tencentcloud", PluginInstanceID: "tc-1", Type: "tencentcloud_vpc",
			ProviderConfig: map[string]any{"region": "ap-guangzhou"},
		},
	}
	destroyInst := resolveApplyCommonInstanceReq(destroyParam)
	assert.Equal(t, map[string]any{"region": "ap-guangzhou"}, destroyInst.ProviderConfig)

	// Async reentry/cancel re-evaluates dynamic ProviderPendingExprs from iac_state without persisting to checkpoint
	act := ActionIaCApplyNode{stateMgr: newMockApplyStateMgr(t, "data.bkcmdb_set.cluster", map[string]any{"region": "ap-nanjing"})}
	reentryParam := &taskserver.ApplyNodeTaskParam{
		Op: enumor.ApplyOpApply, RepositoryID: "repo-1",
		Block: &iacparser.Block{
			Plugin: "tencentcloud", PluginInstanceID: "tc-1", TypeName: "tencentcloud_vpc",
			DependsOn:            []string{"data.bkcmdb_set.cluster"},
			ProviderConfig:       map[string]any{"protocol": "HTTPS"},
			ProviderPendingExprs: map[string]string{"region": "data.bkcmdb_set.cluster.region"},
		},
	}
	require.NoError(t, act.evalAsyncProviderConfig(kit.New(), reentryParam))
	assert.Equal(t, map[string]any{"protocol": "HTTPS", "region": "ap-nanjing"},
		resolveApplyCommonInstanceReq(reentryParam).ProviderConfig)
}

type mockStateHTTP struct{ handler http.HandlerFunc }

func (m mockStateHTTP) Do(req *http.Request) (*http.Response, error) {
	rec := httptest.NewRecorder()
	m.handler(rec, req)
	return rec.Result(), nil
}

type mockStateDisc struct{}

func (mockStateDisc) GetServers() ([]string, error) { return []string{"http://127.0.0.1"}, nil }

func newMockApplyStateMgr(t *testing.T, blockID string, state map[string]any) *iacstate.StateManager {
	curJSON, err := tabletypes.NewJsonField(&iacstate.StateObject{State: state})
	require.NoError(t, err)
	cli := dataservice.NewClient(&restcli.Capability{
		Client: mockStateHTTP{handler: func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": errf.OK,
				"data": dataiac.IacStateListResult{Details: []coreiac.IacState{{
					ID: "s-1", RepositoryID: "repo-1", BlockID: blockID, Current: cvt.ValToPtr(curJSON), Deposed: "{}",
				}}},
			})
		}},
		Discover: mockStateDisc{},
	}, "v1")
	mgr, err := iacstate.NewStateManager(cli)
	require.NoError(t, err)
	return mgr
}
