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
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	actcli "hcm/cmd/task-server/logics/action/cli"
	coreiac "hcm/pkg/api/core/iac"
	dataiac "hcm/pkg/api/data-service/iac"
	proto "hcm/pkg/api/hc-service/iac-plugin"
	taskserver "hcm/pkg/api/task-server"
	"hcm/pkg/cc"
	"hcm/pkg/client"
	dataservice "hcm/pkg/client/data-service"
	"hcm/pkg/criteria/enumor"
	"hcm/pkg/criteria/errf"
	tabletypes "hcm/pkg/dal/table/types"
	"hcm/pkg/iac/iacstate"
	"hcm/pkg/iac/specialvalue"
	"hcm/pkg/iacparser"
	"hcm/pkg/kit"
	restcli "hcm/pkg/rest/client"
	"hcm/pkg/serviced"
	cvt "hcm/pkg/tools/converter"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type stubDiscover struct{}

func (stubDiscover) Discover(_ cc.Name) ([]string, error) { return []string{"http://127.0.0.1"}, nil }
func (stubDiscover) Services() []cc.Name {
	return []cc.Name{cc.HCServiceName, cc.DataServiceName}
}
func (s stubDiscover) ByLabels(_ []string) serviced.Discover           { return s }
func (stubDiscover) GetServiceAllNodeKeys(_ cc.Name) ([]string, error) { return nil, nil }

type stubHTTPClient struct {
	handler http.HandlerFunc
}

func (c *stubHTTPClient) Do(req *http.Request) (*http.Response, error) {
	rec := httptest.NewRecorder()
	c.handler(rec, req)
	return rec.Result(), nil
}

type mockNorthboundCounter struct {
	planCalls     atomic.Int32
	readDataCalls atomic.Int32
	importCalls   atomic.Int32
	executeCalls  atomic.Int32
	stateWrites   atomic.Int32
	lastPlanReq   *proto.PlanReq
	lastReadReq   *proto.ReadDataReq
	lastImportReq *proto.ImportReq
}

func setupMockActClient(t *testing.T) *mockNorthboundCounter {
	t.Helper()
	prev := actcli.GetClientSet()
	t.Cleanup(func() { actcli.SetClientSet(prev) })

	cnt := &mockNorthboundCounter{}
	handler := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/iac_plugins/plan"):
			cnt.planCalls.Add(1)
			req := new(proto.PlanReq)
			_ = json.NewDecoder(r.Body).Decode(req)
			cnt.lastPlanReq = req
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": errf.OK,
				"data": &proto.PlanResult{
					State: map[string]any{
						"id":            specialvalue.NewUnknown(),
						"instance_name": req.Config["instance_name"],
					},
					ReplacePaths: []string{},
				},
			})
		case strings.HasSuffix(r.URL.Path, "/iac_plugins/read_data"):
			cnt.readDataCalls.Add(1)
			req := new(proto.ReadDataReq)
			_ = json.NewDecoder(r.Body).Decode(req)
			cnt.lastReadReq = req
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": errf.OK,
				"data": &proto.ReadDataResult{State: map[string]any{"id": specialvalue.NewUnknown()}},
			})
		case strings.HasSuffix(r.URL.Path, "/iac_plugins/import"):
			cnt.importCalls.Add(1)
			req := new(proto.ImportReq)
			_ = json.NewDecoder(r.Body).Decode(req)
			cnt.lastImportReq = req
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": errf.OK,
				"data": &proto.StateResult{State: map[string]any{"id": req.ImportID}},
			})
		case strings.HasSuffix(r.URL.Path, "/iac_plugins/execute"):
			cnt.executeCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": errf.OK,
				"data": &proto.ExecuteResult{Status: enumor.IaCPluginTaskStatusSucceeded},
			})
		case strings.Contains(r.URL.Path, "/iac_state"):
			cnt.stateWrites.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": errf.OK, "data": map[string]any{}})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"code": errf.OK, "data": map[string]any{}})
		}
	}
	actcli.SetClientSet(client.NewClientSet(&stubHTTPClient{handler: handler}, stubDiscover{}))
	return cnt
}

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

	createReq := buildResourcePlanReq(&taskserver.PlanNodeTaskParam{
		Block: &iacparser.Block{Plugin: "tencentcloud", PluginInstanceID: "inst-1", TypeName: "tencentcloud_instance"},
	}, cfg, nil)
	assert.Nil(t, createReq.ProviderConfig)
	assert.Nil(t, createReq.PriorState)
	assert.Nil(t, createReq.Recompute)
}

func TestExtractImportID(t *testing.T) {
	validCases := []struct {
		cfg  map[string]any
		want string
	}{
		{cfg: map[string]any{"import_id": "vpc-001"}, want: "vpc-001"},
		{cfg: map[string]any{"import_id": 123}, want: "123"},
		{cfg: map[string]any{"import_id": int64(10086)}, want: "10086"},
		{cfg: map[string]any{"import_id": float64(10086)}, want: "10086"},
		{cfg: map[string]any{"import_id": float64(12.5)}, want: "12.5"},
		{cfg: map[string]any{"import_id": json.Number("10086")}, want: "10086"},
		{cfg: map[string]any{"import_id": true}, want: "true"},
	}
	for _, tc := range validCases {
		id, err := extractImportID(tc.cfg)
		require.NoError(t, err)
		assert.Equal(t, tc.want, id)
	}

	for _, cfg := range []map[string]any{
		nil,
		{},
		{"import_id": nil},
		{"import_id": ""},
		{"import_id": "   "},
		{"import_id": []any{1, 2}},
		{"import_id": map[string]any{"a": 1}},
		{"import_id": math.NaN()},
		{"import_id": math.Inf(1)},
	} {
		_, err := extractImportID(cfg)
		require.Error(t, err)
	}
}

func TestEvalPlanPendingExprs_UnknownPropagationAndRealErrors(t *testing.T) {
	upstream := map[string]*UpstreamPlanInfo{
		"data.bkcmdb_biz.target": {
			Result: &taskserver.PlanTaskResult{
				BlockID:      "data.bkcmdb_biz.target",
				PlannedState: map[string]any{"bk_biz_id": float64(213)},
			},
		},
		"tencentcloud_security_group.sg": {
			Result: &taskserver.PlanTaskResult{
				BlockID:      "tencentcloud_security_group.sg",
				PlannedState: map[string]any{"id": specialvalue.NewUnknown(), "name": "web-sg"},
			},
		},
	}

	evalRes, err := evalPlanPendingExprs(
		map[string]any{},
		map[string]string{
			"bk_biz_id":     "data.bkcmdb_biz.target.bk_biz_id",
			"instance_name": `"cvm-${tencentcloud_security_group.sg.id}"`,
			"desc":          "tencentcloud_security_group.sg.name",
		},
		upstream,
	)
	require.NoError(t, err)
	assert.Equal(t, int64(213), evalRes.Config["bk_biz_id"])
	assert.Equal(t, specialvalue.NewUnknown(), evalRes.Config["instance_name"])
	assert.Equal(t, "web-sg", evalRes.Config["desc"])
	assert.Equal(t, []string{"instance_name"}, evalRes.UnknownPaths)

	// Real error (non-existent attribute) fails immediately without skipping
	_, err = evalPlanPendingExprs(
		map[string]any{},
		map[string]string{"bad": "tencentcloud_security_group.sg.non_existent"},
		upstream,
	)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "non_existent")
}

func TestBuildResourcePlanTaskResult(t *testing.T) {
	param := &taskserver.PlanNodeTaskParam{
		BlockID: "tencentcloud_vpc.main",
		Kind:    enumor.BlockKindResource,
		Prior:   &iacstate.StateObject{State: map[string]any{"id": "vpc-1", "port": int64(80)}},
	}

	noDiff := buildResourcePlanTaskResult(param, &proto.PlanResult{
		State: map[string]any{"id": "vpc-1", "port": float64(80)},
	}, nil)
	assert.False(t, cvt.PtrToVal(noDiff.HasDiff))

	changed := buildResourcePlanTaskResult(param, &proto.PlanResult{
		State: map[string]any{"id": "vpc-1", "port": float64(443)},
	}, nil)
	assert.True(t, cvt.PtrToVal(changed.HasDiff))

	// Unknown value in PlannedState must always set HasDiff = true
	unkDiff := buildResourcePlanTaskResult(param, &proto.PlanResult{
		State: map[string]any{"id": specialvalue.NewUnknown(), "port": float64(80)},
	}, nil)
	assert.True(t, cvt.PtrToVal(unkDiff.HasDiff))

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
	execReq := buildResourceExecuteReq(&taskserver.ApplyNodeTaskParam{Block: blk},
		map[string]any{"cidr": "10.0.0.0/16"})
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
	act := ActionIaCApplyNode{stateMgr: newMockApplyStateMgr(t, "data.bkcmdb_set.cluster",
		map[string]any{"region": "ap-nanjing"})}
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

func TestProviderConfigUnknownBlockedInPlanAndApply(t *testing.T) {
	cnt := setupMockActClient(t)
	kt := kit.New()
	kt.TenantID = "t-1"
	const provSecret = "PROVIDER_CREDENTIAL_SECRET_999"

	upstream := map[string]*UpstreamPlanInfo{
		"tencentcloud_tke.new": {
			Result: &taskserver.PlanTaskResult{
				BlockID:      "tencentcloud_tke.new",
				PlannedState: map[string]any{"endpoint": specialvalue.NewUnknown()},
			},
		},
	}

	// Plan: dynamic provider_config evaluating to unknown must fail immediately without leaking secret
	_, err := evalPlanProviderConfig(&iacparser.Block{
		ProviderConfig:       map[string]any{"token": provSecret},
		ProviderPendingExprs: map[string]string{"host": `"https://${tencentcloud_tke.new.endpoint}"`},
	}, upstream)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "host")
	assert.NotContains(t, err.Error(), provSecret)

	// Plan: static provider_config containing unknown must also fail immediately
	_, err = evalPlanProviderConfig(&iacparser.Block{
		ProviderConfig: map[string]any{"host": specialvalue.NewUnknown(), "token": provSecret},
	}, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "host")
	assert.NotContains(t, err.Error(), provSecret)

	// Apply & async reentry: dynamic provider_config evaluating to unknown from state
	// must fail without calling northbound
	act := ActionIaCApplyNode{
		stateMgr: newMockApplyStateMgr(t, "tencentcloud_tke.new",
			map[string]any{"endpoint": specialvalue.NewUnknown()}),
	}
	applyParam := &taskserver.ApplyNodeTaskParam{
		BlockID: "kubernetes_deployment.web", Kind: enumor.BlockKindResource,
		Op: enumor.ApplyOpApply, RepositoryID: "repo-1", TaskDetailID: "td-prov-unk",
		Block: &iacparser.Block{
			BlockID: "kubernetes_deployment.web", Kind: enumor.BlockKindResource,
			Plugin: "kubernetes", PluginInstanceID: "k8s-1", TypeName: "kubernetes_deployment",
			DependsOn:            []string{"tencentcloud_tke.new"},
			Config:               map[string]any{"name": "nginx"},
			ProviderConfig:       map[string]any{"token": provSecret},
			ProviderPendingExprs: map[string]string{"host": `"https://${tencentcloud_tke.new.endpoint}"`},
		},
	}
	_, err = act.executeApplyOpNode(kt, "flow-1", applyParam)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "host")
	assert.NotContains(t, err.Error(), provSecret)
	assert.Equal(t, int32(0), cnt.executeCalls.Load())

	err = act.evalAsyncProviderConfig(kt, applyParam)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "host")
	assert.NotContains(t, err.Error(), provSecret)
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

func newPlanDispatchUpstream() map[string]*UpstreamPlanInfo {
	return map[string]*UpstreamPlanInfo{
		"tencentcloud_security_group.sg": {
			Prior: &iacstate.StateObject{State: map[string]any{"id": "sg-old"}},
			Result: &taskserver.PlanTaskResult{
				BlockID:      "tencentcloud_security_group.sg",
				PlannedState: map[string]any{"id": specialvalue.NewUnknown(), "name": "web-sg"},
				HasDiff:      cvt.ValToPtr(true),
			},
		},
		"data.tencentcloud_vpc.q": {
			Result: &taskserver.PlanTaskResult{
				BlockID:      "data.tencentcloud_vpc.q",
				PlannedState: map[string]any{"id": "vpc-known-999"},
			},
		},
		"data.bkcmdb_host.h": {
			Result: &taskserver.PlanTaskResult{
				BlockID:      "data.bkcmdb_host.h",
				PlannedState: map[string]any{"bk_host_id": int64(10086)},
			},
		},
	}
}

func TestDispatchPlanNorthbound_ResourceAndDataWithUnknown(t *testing.T) {
	cnt := setupMockActClient(t)
	kt := kit.New()
	kt.TenantID = "t-1"
	upstream := newPlanDispatchUpstream()

	// 1. CVM references SG.id (unknown) + replace_triggered_by=[sg.id] -> create-mode Plan,
	// HasDiff=true, 0 state writes
	cvmParam := &taskserver.PlanNodeTaskParam{
		BlockID:      "tencentcloud_instance.web",
		Kind:         enumor.BlockKindResource,
		Prior:        &iacstate.StateObject{State: map[string]any{"id": "cvm-old", "instance_name": "old"}},
		TaskDetailID: "td-cvm",
		Block: &iacparser.Block{
			BlockID: "tencentcloud_instance.web", Kind: enumor.BlockKindResource,
			Plugin: "tencentcloud", PluginInstanceID: "inst-1", TypeName: "tencentcloud_instance",
			Config:       map[string]any{},
			PendingExprs: map[string]string{"instance_name": `"cvm-${tencentcloud_security_group.sg.id}"`},
			Lifecycle: &iacparser.Lifecycle{
				IgnoreChanges:      []string{"instance_name"},
				ReplaceTriggeredBy: []string{"tencentcloud_security_group.sg.id"},
			},
		},
	}
	evalRes, err := evalPlanPendingExprs(cvmParam.Block.Config, cvmParam.Block.PendingExprs, upstream)
	require.NoError(t, err)
	cvmPlanRes, err := dispatchPlanNorthbound(kt, cvmParam, evalRes, upstream)
	require.NoError(t, err)
	assert.True(t, cvt.PtrToVal(cvmPlanRes.HasDiff))
	assert.Equal(t, []string{"id", "instance_name"}, cvmPlanRes.UnknownPaths)
	assert.Equal(t, []string{"tencentcloud_security_group.sg.id"}, cvmPlanRes.TriggeredBy)
	assert.Nil(t, cnt.lastPlanReq.PriorState)
	assert.Equal(t, specialvalue.NewUnknown(), cnt.lastPlanReq.Config["instance_name"])
	assert.Equal(t, int32(0), cnt.stateWrites.Load())

	// 2. Data node with unknown calls northbound ReadData carrying inline unknown
	dsParam := &taskserver.PlanNodeTaskParam{
		BlockID: "data.tencentcloud_sg.info", Kind: enumor.BlockKindData, TaskDetailID: "td-ds",
		Block: &iacparser.Block{
			Plugin: "tencentcloud", PluginInstanceID: "inst-1", TypeName: "tencentcloud_sg",
			Config: map[string]any{"sg_id": specialvalue.NewUnknown()},
		},
	}
	dsEval, err := evalPlanPendingExprs(dsParam.Block.Config, nil, upstream)
	require.NoError(t, err)
	dsRes, err := dispatchPlanNorthbound(kt, dsParam, dsEval, upstream)
	require.NoError(t, err)
	assert.Equal(t, enumor.PlanTaskStatusSucceeded, dsRes.Status)
	assert.Equal(t, []string{"id"}, dsRes.UnknownPaths)
	assert.Equal(t, int32(1), cnt.readDataCalls.Load())
	assert.Equal(t, specialvalue.NewUnknown(), cnt.lastReadReq.Config["sg_id"])
}

func TestDispatchPlanNorthbound_DynamicImportKnownAndUnknown(t *testing.T) {
	cnt := setupMockActClient(t)
	kt := kit.New()
	kt.TenantID = "t-1"
	upstream := newPlanDispatchUpstream()

	impKnown := &taskserver.PlanNodeTaskParam{
		BlockID: "import.tencentcloud_vpc.existing", Kind: enumor.BlockKindImport, TaskDetailID: "td-imp-ok",
		Block: &iacparser.Block{
			Plugin: "tencentcloud", PluginInstanceID: "inst-1", TypeName: "tencentcloud_vpc",
			Config: map[string]any{}, PendingExprs: map[string]string{"import_id": "data.tencentcloud_vpc.q.id"},
		},
	}
	impKnownEval, err := evalPlanPendingExprs(impKnown.Block.Config, impKnown.Block.PendingExprs, upstream)
	require.NoError(t, err)
	impRes, err := dispatchPlanNorthbound(kt, impKnown, impKnownEval, upstream)
	require.NoError(t, err)
	assert.Equal(t, enumor.PlanTaskStatusSucceeded, impRes.Status)
	assert.Equal(t, "vpc-known-999", cnt.lastImportReq.ImportID)
	assert.Equal(t, int32(1), cnt.importCalls.Load())

	impNum := &taskserver.PlanNodeTaskParam{
		BlockID: "import.bkcmdb_host.existing", Kind: enumor.BlockKindImport, TaskDetailID: "td-imp-num",
		Block: &iacparser.Block{
			Plugin: "bkcmdb", PluginInstanceID: "inst-1", TypeName: "bkcmdb_host",
			Config: map[string]any{}, PendingExprs: map[string]string{"import_id": "data.bkcmdb_host.h.bk_host_id"},
		},
	}
	impNumEval, err := evalPlanPendingExprs(impNum.Block.Config, impNum.Block.PendingExprs, upstream)
	require.NoError(t, err)
	impNumRes, err := dispatchPlanNorthbound(kt, impNum, impNumEval, upstream)
	require.NoError(t, err)
	assert.Equal(t, enumor.PlanTaskStatusSucceeded, impNumRes.Status)
	assert.Equal(t, "10086", cnt.lastImportReq.ImportID)
	assert.Equal(t, int32(2), cnt.importCalls.Load())

	impUnk := &taskserver.PlanNodeTaskParam{
		BlockID: "import.tencentcloud_sg.dyn", Kind: enumor.BlockKindImport, TaskDetailID: "td-imp-unk",
		Block: &iacparser.Block{
			Plugin: "tencentcloud", PluginInstanceID: "inst-1", TypeName: "tencentcloud_sg",
			Config: map[string]any{}, PendingExprs: map[string]string{"import_id": "tencentcloud_security_group.sg.id"},
		},
	}
	impUnkEval, err := evalPlanPendingExprs(impUnk.Block.Config, impUnk.Block.PendingExprs, upstream)
	require.NoError(t, err)
	_, err = dispatchPlanNorthbound(kt, impUnk, impUnkEval, upstream)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "import_id")
	assert.Equal(t, int32(2), cnt.importCalls.Load())
}

func TestApplyNode_UnknownPathsBlockedAcrossAllNodeKinds(t *testing.T) {
	cnt := setupMockActClient(t)
	kt := kit.New()
	kt.TenantID = "t-1"
	const maskedMeta = "MASKED_PRIOR_META_VALUE"

	applyAct := ActionIaCApplyNode{}
	kinds := []enumor.BlockKind{enumor.BlockKindResource, enumor.BlockKindData, enumor.BlockKindImport}
	for _, kind := range kinds {
		t.Run(string(kind), func(t *testing.T) {
			param := &taskserver.ApplyNodeTaskParam{
				BlockID:      "node." + string(kind),
				Kind:         kind,
				Op:           enumor.ApplyOpApply,
				RepositoryID: "repo-1",
				TaskDetailID: "td-1",
				Prior:        &iacstate.StateObject{Private: maskedMeta},
				Block: &iacparser.Block{
					BlockID:          "node." + string(kind),
					Kind:             kind,
					Plugin:           "tencentcloud",
					PluginInstanceID: "inst-1",
					TypeName:         "tencentcloud_instance",
					Config:           map[string]any{"import_id": specialvalue.NewUnknown()},
				},
			}
			_, err := applyAct.executeApplyOpNode(kt, "flow-1", param)
			require.Error(t, err)
			assert.Contains(t, err.Error(), "import_id")
			assert.NotContains(t, err.Error(), maskedMeta)
		})
	}
	assert.Equal(t, int32(0), cnt.executeCalls.Load())
	assert.Equal(t, int32(0), cnt.readDataCalls.Load())
	assert.Equal(t, int32(0), cnt.importCalls.Load())
}
