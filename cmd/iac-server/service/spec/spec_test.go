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

package spec

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"hcm/cmd/iac-server/logics/orchestrator"
	"hcm/cmd/iac-server/service/capability"
	"hcm/pkg/api/core"
	coreiac "hcm/pkg/api/core/iac"
	coreplugin "hcm/pkg/api/core/plugin"
	dataiac "hcm/pkg/api/data-service/iac"
	dataplugin "hcm/pkg/api/data-service/plugin"
	"hcm/pkg/cc"
	"hcm/pkg/client"
	"hcm/pkg/criteria/constant"
	"hcm/pkg/criteria/enumor"
	"hcm/pkg/criteria/errf"
	croncore "hcm/pkg/cron/core"
	"hcm/pkg/iam/auth"
	"hcm/pkg/iam/meta"
	"hcm/pkg/kit"
	"hcm/pkg/runtime/filter"
	"hcm/pkg/serviced"

	"github.com/emicklei/go-restful/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fakeDiscover struct{}

func (fakeDiscover) Discover(_ cc.Name) ([]string, error) { return []string{"http://127.0.0.1"}, nil }
func (fakeDiscover) Services() []cc.Name {
	return []cc.Name{cc.DataServiceName, cc.HCServiceName}
}
func (f fakeDiscover) ByLabels(_ []string) serviced.Discover           { return f }
func (fakeDiscover) GetServiceAllNodeKeys(_ cc.Name) ([]string, error) { return nil, nil }

type memHTTPClient struct{ handler http.HandlerFunc }

func (c *memHTTPClient) Do(req *http.Request) (*http.Response, error) {
	rec := httptest.NewRecorder()
	c.handler(rec, req)
	return rec.Result(), nil
}

type stubAuthorizer struct {
	auth.Authorizer
	allowedBiz map[int64]bool
}

func (a *stubAuthorizer) AuthorizeWithPerm(_ *kit.Kit, resources ...meta.ResourceAttribute) error {
	for _, r := range resources {
		if !a.allowedBiz[r.BizID] {
			return errf.Newf(errf.PermissionDenied, "no permission for biz %d", r.BizID)
		}
	}
	return nil
}

type stubOrchestrator struct {
	mu      sync.Mutex
	calls   int
	lastReq *orchestrator.ExecuteReq
	resp    *orchestrator.ExecuteResp
	err     error
}

func (s *stubOrchestrator) Execute(_ *kit.Kit, req *orchestrator.ExecuteReq) (*orchestrator.ExecuteResp, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls++
	s.lastReq = req
	if s.err != nil {
		return nil, s.err
	}
	if s.resp != nil {
		return s.resp, nil
	}
	return &orchestrator.ExecuteResp{
		RunID:                fmt.Sprintf("run-%d", s.calls),
		Phase:                enumor.RunPhasePlanRunning,
		PlanTaskManagementID: fmt.Sprintf("tm-%d", s.calls),
		PlanFlowID:           fmt.Sprintf("flow-%d", s.calls),
	}, nil
}

type mockSpecBackend struct {
	mu                    sync.Mutex
	repos                 map[string]coreiac.IacRepository
	specs                 map[string]coreiac.IacSpec
	nodes                 map[string]coreiac.IacSpecNode
	states                map[string]coreiac.IacState
	runs                  map[string]coreiac.Run
	orch                  *stubOrchestrator
	pluginInstances       map[string]coreplugin.IacPluginInstance
	plugins               []coreplugin.IaCPlugin
	pluginSchemas         map[string]*coreplugin.PluginSchema
	nextID                int
	failNodeAtCall        int
	nodeCreateCalls       int
	failStateCreateAtCall int
	stateCreateCalls      int
	failStateUpdateAtCall int
	stateUpdateCalls      int
	pluginInstListCalls   int
	pluginSchemaGetCalls  int
	updateSeq             []string
	lastNodeFields        []string
}

func newMockSpecBackend() *mockSpecBackend {
	return &mockSpecBackend{
		repos:           make(map[string]coreiac.IacRepository),
		specs:           make(map[string]coreiac.IacSpec),
		nodes:           make(map[string]coreiac.IacSpecNode),
		states:          make(map[string]coreiac.IacState),
		runs:            make(map[string]coreiac.Run),
		orch:            &stubOrchestrator{},
		pluginInstances: make(map[string]coreplugin.IacPluginInstance),
		pluginSchemas:   make(map[string]*coreplugin.PluginSchema),
	}
}

func initDefaultIacRuntime() {
	cc.InitService(cc.IacServerName)
	cc.InitRuntime(&cc.IacServerSetting{
		IacSpec: cc.IacSpecConfig{
			MaxArchiveBytes:       constant.DefaultIacSpecMaxArchiveBytes,
			MaxSingleFileBytes:    constant.DefaultIacSpecMaxSingleFileBytes,
			MaxTfstateBytes:       constant.DefaultIacSpecMaxTfstateBytes,
			MaxBatchBytes:         constant.DefaultIacSpecMaxBatchBytes,
			MaxBatchFiles:         constant.DefaultIacSpecMaxBatchFiles,
			UploadWriteTimeoutSec: constant.DefaultIacSpecUploadWriteTimeoutSec,
			UploadingExpireSec:    constant.DefaultIacSpecUploadingExpireSec,
			CleanupIntervalSec:    constant.DefaultIacSpecCleanupIntervalSec,
		},
	})
}

type stubCleanupTask struct{}

func (stubCleanupTask) Name() string             { return string(enumor.CronTaskIacSpecCleanup) }
func (stubCleanupTask) Next() (time.Time, error) { return time.Now().Add(time.Minute), nil }
func (stubCleanupTask) Do(_ *kit.Kit) error      { return nil }
func (stubCleanupTask) GetURL() string           { return "/iac_spec/cleanup" }

func newTestSpecContainer(b *mockSpecBackend, allowedBiz map[int64]bool) *restful.Container {
	initDefaultIacRuntime()
	cli := client.NewClientSet(&memHTTPClient{handler: b.serveHTTP}, fakeDiscover{})
	ws := new(restful.WebService)
	ws.Path("/api/v1/iac")
	ws.Produces(restful.MIME_JSON)
	InitService(&capability.Capability{
		WebService: ws,
		ApiClient:  cli,
		Authorizer: &stubAuthorizer{allowedBiz: allowedBiz},
		Tasks: map[enumor.CronTask]croncore.Task{
			enumor.CronTaskIacSpecCleanup: stubCleanupTask{},
		},
		Orchestrator: b.orch,
	})
	return restful.NewContainer().Add(ws)
}

func (b *mockSpecBackend) serveHTTP(w http.ResponseWriter, r *http.Request) {
	b.mu.Lock()
	defer b.mu.Unlock()

	w.Header().Set("Content-Type", "application/json")
	switch {
	case strings.HasSuffix(r.URL.Path, "/iac_repository/list"):
		req := new(dataiac.IacRepositoryListReq)
		_ = json.NewDecoder(r.Body).Decode(req)
		matched := make([]coreiac.IacRepository, 0)
		for _, repo := range b.repos {
			if matchFilterValues(req.Filter, map[string]any{"id": repo.ID, "bk_biz_id": repo.BkBizID}) {
				matched = append(matched, repo)
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": errf.OK,
			"data": &dataiac.IacRepositoryListResult{Count: uint64(len(matched)), Details: matched},
		})

	case strings.HasSuffix(r.URL.Path, "/iac_repository/batch/update"):
		req := new(dataiac.IacRepositoryBatchUpdateReq)
		_ = json.NewDecoder(r.Body).Decode(req)
		b.updateSeq = append(b.updateSeq, "repo")
		for _, item := range req.Items {
			cur := b.repos[item.ID]
			if item.LatestVersion != "" {
				cur.LatestVersion = item.LatestVersion
			}
			if item.LastExecVersion != "" {
				cur.LastExecVersion = item.LastExecVersion
			}
			b.repos[item.ID] = cur
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"code": errf.OK})

	case strings.HasSuffix(r.URL.Path, "/iac_spec/batch/create"):
		req := new(dataiac.IacSpecBatchCreateReq)
		_ = json.NewDecoder(r.Body).Decode(req)
		ids := make([]string, 0, len(req.Items))
		for _, item := range req.Items {
			for _, ex := range b.specs {
				if ex.RepositoryID == item.RepositoryID && ex.Version == item.Version {
					_ = json.NewEncoder(w).Encode(map[string]any{
						"code":    errf.RecordDuplicated,
						"message": "duplicate spec version",
					})
					return
				}
			}
			b.nextID++
			id := fmt.Sprintf("spec-%d", b.nextID)
			b.specs[id] = coreiac.IacSpec{
				ID:           id,
				BkBizID:      item.BkBizID,
				RepositoryID: item.RepositoryID,
				Version:      item.Version,
				Status:       item.Status,
				Memo:         item.Memo,
				Revision:     &core.Revision{UpdatedAt: time.Now().Format(time.RFC3339)},
			}
			ids = append(ids, id)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": errf.OK,
			"data": &core.BatchCreateResult{IDs: ids},
		})

	case strings.HasSuffix(r.URL.Path, "/iac_spec/batch/update"):
		req := new(dataiac.IacSpecBatchUpdateReq)
		_ = json.NewDecoder(r.Body).Decode(req)
		b.updateSeq = append(b.updateSeq, "spec")
		for _, item := range req.Items {
			cur, ok := b.specs[item.ID]
			if item.ExpectedStatus != "" && (!ok || cur.Status != item.ExpectedStatus) {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"code":    errf.RecordNotUpdate,
					"message": fmt.Sprintf("iac spec %s status mismatch", item.ID),
				})
				return
			}
			if item.Status != "" {
				cur.Status = item.Status
			}
			if item.LastRunID != "" {
				cur.LastRunID = item.LastRunID
			}
			b.specs[item.ID] = cur
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"code": errf.OK})

	case strings.HasSuffix(r.URL.Path, "/iac_spec/batch"):
		req := new(dataiac.IacSpecBatchDeleteReq)
		_ = json.NewDecoder(r.Body).Decode(req)
		for id, sp := range b.specs {
			if matchFilterValues(req.Filter, map[string]any{"id": sp.ID, "status": string(sp.Status)}) {
				delete(b.specs, id)
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"code": errf.OK})

	case strings.HasSuffix(r.URL.Path, "/iac_spec/list"):
		req := new(dataiac.IacSpecListReq)
		_ = json.NewDecoder(r.Body).Decode(req)
		matched := make([]coreiac.IacSpec, 0)
		for _, sp := range b.specs {
			if matchFilterValues(req.Filter, map[string]any{
				"id":            sp.ID,
				"bk_biz_id":     sp.BkBizID,
				"repository_id": sp.RepositoryID,
				"version":       sp.Version,
				"status":        string(sp.Status),
			}) {
				matched = append(matched, sp)
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": errf.OK,
			"data": &dataiac.IacSpecListResult{Count: uint64(len(matched)), Details: matched},
		})

	case strings.HasSuffix(r.URL.Path, "/iac_spec_node/batch/create"):
		b.nodeCreateCalls++
		if b.failNodeAtCall > 0 && b.nodeCreateCalls == b.failNodeAtCall {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code":    errf.Aborted,
				"message": "injected node write failure",
			})
			return
		}
		req := new(dataiac.IacSpecNodeBatchCreateReq)
		_ = json.NewDecoder(r.Body).Decode(req)
		ids := make([]string, 0, len(req.Items))
		for _, item := range req.Items {
			b.nextID++
			id := fmt.Sprintf("node-%d", b.nextID)
			b.nodes[id] = coreiac.IacSpecNode{
				ID:              id,
				RepositoryID:    item.RepositoryID,
				SpecID:          item.SpecID,
				ParentID:        item.ParentID,
				Level:           item.Level,
				NodeType:        item.NodeType,
				NodeName:        item.NodeName,
				ChildrenNodeIDs: item.ChildrenNodeIDs,
				FileSize:        item.FileSize,
				Content:         item.Content,
			}
			ids = append(ids, id)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": errf.OK,
			"data": &core.BatchCreateResult{IDs: ids},
		})

	case strings.HasSuffix(r.URL.Path, "/iac_spec_node/batch/update"):
		req := new(dataiac.IacSpecNodeBatchUpdateReq)
		_ = json.NewDecoder(r.Body).Decode(req)
		for _, item := range req.Items {
			cur := b.nodes[item.ID]
			if item.ChildrenNodeIDs != nil {
				cur.ChildrenNodeIDs = item.ChildrenNodeIDs
			}
			b.nodes[item.ID] = cur
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"code": errf.OK})

	case strings.HasSuffix(r.URL.Path, "/iac_spec_node/batch"):
		req := new(dataiac.IacSpecNodeBatchDeleteReq)
		_ = json.NewDecoder(r.Body).Decode(req)
		for id, n := range b.nodes {
			if matchFilterValues(req.Filter, map[string]any{"id": n.ID, "spec_id": n.SpecID}) {
				delete(b.nodes, id)
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"code": errf.OK})

	case strings.HasSuffix(r.URL.Path, "/iac_spec_node/list"):
		req := new(dataiac.IacSpecNodeListReq)
		_ = json.NewDecoder(r.Body).Decode(req)
		b.lastNodeFields = append([]string(nil), req.Fields...)
		matched := make([]coreiac.IacSpecNode, 0)
		for _, n := range b.nodes {
			if matchFilterValues(req.Filter, map[string]any{
				"id":            n.ID,
				"repository_id": n.RepositoryID,
				"spec_id":       n.SpecID,
				"level":         n.Level,
			}) {
				copied := n
				if len(req.Fields) > 0 && !containsStr(req.Fields, "content") {
					copied.Content = nil
				}
				matched = append(matched, copied)
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": errf.OK,
			"data": &dataiac.IacSpecNodeListResult{Count: uint64(len(matched)), Details: matched},
		})

	case strings.HasSuffix(r.URL.Path, "/iac_runs/list"):
		req := new(dataiac.IacRunListReq)
		_ = json.NewDecoder(r.Body).Decode(req)
		matched := make([]coreiac.Run, 0)
		for _, run := range b.runs {
			if matchFilterValues(req.Filter, map[string]any{
				"id":      run.ID,
				"repo_id": run.RepoID,
				"phase":   string(run.Phase),
			}) {
				matched = append(matched, run)
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": errf.OK,
			"data": &dataiac.IacRunListResult{Count: uint64(len(matched)), Details: matched},
		})

	case strings.HasSuffix(r.URL.Path, "/iac_state/list"):
		req := new(dataiac.IacStateListReq)
		_ = json.NewDecoder(r.Body).Decode(req)
		matched := make([]coreiac.IacState, 0)
		for _, st := range b.states {
			if matchFilterValues(req.Filter, map[string]any{
				"id":                  st.ID,
				"repository_id":       st.RepositoryID,
				"import_from_spec_id": st.ImportFromSpecID,
			}) {
				matched = append(matched, st)
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": errf.OK,
			"data": &dataiac.IacStateListResult{Count: uint64(len(matched)), Details: matched},
		})

	case strings.HasSuffix(r.URL.Path, "/iac_state/batch/create"):
		b.stateCreateCalls++
		if b.failStateCreateAtCall > 0 && b.stateCreateCalls == b.failStateCreateAtCall {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code":    errf.Aborted,
				"message": "injected state create failure",
			})
			return
		}
		req := new(dataiac.IacStateBatchCreateReq)
		_ = json.NewDecoder(r.Body).Decode(req)
		ids := make([]string, 0, len(req.Items))
		for _, item := range req.Items {
			b.nextID++
			id := fmt.Sprintf("state-%d", b.nextID)
			curVal := item.Current
			b.states[id] = coreiac.IacState{
				ID:               id,
				RepositoryID:     item.RepositoryID,
				BlockID:          item.BlockID,
				Kind:             item.Kind,
				Current:          &curVal,
				Deposed:          item.Deposed,
				LastFlowID:       item.LastFlowID,
				ImportFromSpecID: item.ImportFromSpecID,
			}
			ids = append(ids, id)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": errf.OK,
			"data": &core.BatchCreateResult{IDs: ids},
		})

	case strings.HasSuffix(r.URL.Path, "/iac_state/batch/update"):
		b.stateUpdateCalls++
		if b.failStateUpdateAtCall > 0 && b.stateUpdateCalls == b.failStateUpdateAtCall {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code":    errf.Aborted,
				"message": "injected state activate failure",
			})
			return
		}
		req := new(dataiac.IacStateBatchUpdateReq)
		_ = json.NewDecoder(r.Body).Decode(req)
		b.updateSeq = append(b.updateSeq, "state")
		for _, item := range req.Items {
			cur := b.states[item.ID]
			if item.ImportFromSpecID != nil {
				cur.ImportFromSpecID = *item.ImportFromSpecID
			}
			if item.Current != "" {
				curVal := item.Current
				cur.Current = &curVal
			}
			if item.Deposed != "" {
				cur.Deposed = item.Deposed
			}
			b.states[item.ID] = cur
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"code": errf.OK})

	case strings.HasSuffix(r.URL.Path, "/iac_state/batch"):
		req := new(dataiac.IacStateBatchDeleteReq)
		_ = json.NewDecoder(r.Body).Decode(req)
		for id, st := range b.states {
			if matchFilterValues(req.Filter, map[string]any{
				"id":                  st.ID,
				"import_from_spec_id": st.ImportFromSpecID,
			}) {
				delete(b.states, id)
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"code": errf.OK})

	case strings.HasSuffix(r.URL.Path, "/iac_plugin_instance/list"):
		b.pluginInstListCalls++
		req := new(dataplugin.IacPluginInstanceListReq)
		_ = json.NewDecoder(r.Body).Decode(req)
		matched := make([]coreplugin.IacPluginInstance, 0)
		for _, inst := range b.pluginInstances {
			if matchFilterValues(req.Filter, map[string]any{
				"id":          inst.ID,
				"plugin_name": inst.PluginName,
			}) {
				matched = append(matched, inst)
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": errf.OK,
			"data": &dataplugin.IacPluginInstanceListResult{Count: uint64(len(matched)), Details: matched},
		})

	case strings.HasSuffix(r.URL.Path, "/iac_plugins/list"):
		req := new(core.ListReq)
		_ = json.NewDecoder(r.Body).Decode(req)
		matched := make([]coreplugin.IaCPlugin, 0)
		for _, p := range b.plugins {
			if matchFilterValues(req.Filter, map[string]any{
				"plugin_name": p.PluginName,
				"state":       string(p.State),
			}) {
				matched = append(matched, p)
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": errf.OK,
			"data": &dataplugin.IaCPluginListResult{Count: uint64(len(matched)), Details: matched},
		})

	case strings.HasSuffix(r.URL.Path, "/iac_plugins/schema"):
		b.pluginSchemaGetCalls++
		pluginName := r.URL.Query().Get("plugin")
		schema, ok := b.pluginSchemas[pluginName]
		if !ok || schema == nil {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code":    errf.RecordNotFound,
				"message": "schema not found",
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": errf.OK,
			"data": schema,
		})
	}
}

func containsStr(list []string, target string) bool {
	for _, s := range list {
		if s == target {
			return true
		}
	}
	return false
}

// matchFilterValues 递归求值常用 AND/EQ/IN 过滤表达式，用于内存测试桩精确过滤。
func matchFilterValues(expr *filter.Expression, row map[string]any) bool {
	if expr == nil || len(expr.Rules) == 0 {
		return true
	}
	for _, rf := range expr.Rules {
		switch r := rf.(type) {
		case *filter.Expression:
			if !matchFilterValues(r, row) {
				return false
			}
		case *filter.AtomRule:
			val, exists := row[r.Field]
			if !exists {
				continue
			}
			switch r.Op {
			case filter.Equal.Factory():
				if fmt.Sprint(val) != fmt.Sprint(r.Value) {
					return false
				}
			case filter.In.Factory():
				if !matchInValue(val, r.Value) {
					return false
				}
			}
		}
	}
	return true
}

func matchInValue(target any, listVal any) bool {
	raw, _ := json.Marshal(listVal)
	var items []any
	if err := json.Unmarshal(raw, &items); err != nil {
		return false
	}
	targetStr := fmt.Sprint(target)
	for _, it := range items {
		if fmt.Sprint(it) == targetStr {
			return true
		}
	}
	return false
}

func doSpecJSONReq(t *testing.T, c *restful.Container, method, url string, body any) map[string]any {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		require.NoError(t, json.NewEncoder(&buf).Encode(body))
	}
	req := httptest.NewRequest(method, url, &buf)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(constant.RidKey, "test-rid-1234567890")
	req.Header.Set(constant.UserKey, "tester")
	req.Header.Set(constant.AppCodeKey, "test-app")
	rec := httptest.NewRecorder()
	c.ServeHTTP(rec, req)
	resp := make(map[string]any)
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	return resp
}

func doSpecZipUploadReq(t *testing.T, c *restful.Container, url, version string,
	files map[string]string) map[string]any {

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
	fw, err := mw.CreateFormFile("file", "spec.zip")
	require.NoError(t, err)
	_, err = fw.Write(zipBuf.Bytes())
	require.NoError(t, err)
	require.NoError(t, mw.Close())

	req := httptest.NewRequest(http.MethodPost, url, &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set(constant.RidKey, "test-rid-1234567890")
	req.Header.Set(constant.UserKey, "tester")
	req.Header.Set(constant.AppCodeKey, "test-app")
	rec := httptest.NewRecorder()
	c.ServeHTTP(rec, req)
	resp := make(map[string]any)
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	return resp
}

func TestUploadSpecJSONAndMultipartSuccess(t *testing.T) {
	b := newMockSpecBackend()
	b.repos["repo-1"] = coreiac.IacRepository{ID: "repo-1", BkBizID: 213, Name: "web"}
	c := newTestSpecContainer(b, map[int64]bool{213: true})

	// 1. JSON 模式上传 v1.0.0 成功（含无默认值的 variable，验证 Inspect 通过）
	resp1 := doSpecJSONReq(t, c, http.MethodPost, "/api/v1/iac/bizs/213/repository/repo-1/spec/upload", map[string]any{
		"version": "v1.0.0",
		"modules": map[string]any{
			".": map[string]string{
				"main.tf": `
variable "env" {}
provider "tencentcloud" {
  plugin_instance_id = "tc-1"
  region = "ap-guangzhou"
}
resource "tencentcloud_vpc" "main" {
  name = var.env
}
`,
			},
		},
	})
	assert.Equal(t, float64(errf.OK), resp1["code"])
	d1 := resp1["data"].(map[string]any)
	assert.Equal(t, "v1.0.0", d1["version"])
	assert.Equal(t, "v1.0.0", d1["latest_version"])
	assert.Equal(t, float64(0), d1["imported_state_count"])
	assert.Equal(t, "uploaded", d1["status"])
	assert.Equal(t, []string{"spec", "repo"}, b.updateSeq)
	assert.Equal(t, "v1.0.0", b.repos["repo-1"].LatestVersion)

	// 2. 同版本号重复上传被拒绝
	dupResp := doSpecJSONReq(t, c, http.MethodPost, "/api/v1/iac/bizs/213/repository/repo-1/spec/upload", map[string]any{
		"version": "v1.0.0",
		"modules": map[string]any{".": map[string]string{"main.tf": `locals { a = 1 }`}},
	})
	assert.Equal(t, float64(errf.RecordDuplicated), dupResp["code"])

	// 3. multipart zip 模式上传 v2.0.0 成功
	resp2 := doSpecZipUploadReq(t, c, "/api/v1/iac/bizs/213/repository/repo-1/spec/upload", "v2.0.0",
		map[string]string{
			"main.tf":            `module "net" { source = "./modules/net" }`,
			"modules/net/vpc.tf": `resource "tencentcloud_vpc" "v" { name = "v" }`,
			"terraform.tfvars":   `ignored = true`,
		})
	assert.Equal(t, float64(errf.OK), resp2["code"])
	assert.Equal(t, "v2.0.0", b.repos["repo-1"].LatestVersion)
}

func TestUploadSpecConcurrencyRollbackAndRetry(t *testing.T) {
	b := newMockSpecBackend()
	b.repos["repo-1"] = coreiac.IacRepository{ID: "repo-1", BkBizID: 213, Name: "web"}
	c := newTestSpecContainer(b, map[int64]bool{213: true})

	// 1. 活跃 uploading 并发冲突拦截
	b.specs["spec-active"] = coreiac.IacSpec{
		ID: "spec-active", BkBizID: 213, RepositoryID: "repo-1", Version: "v0",
		Status:   enumor.IacSpecStatusUploading,
		Revision: &core.Revision{UpdatedAt: time.Now().Format(time.RFC3339)},
	}
	conflictResp := doSpecJSONReq(t, c, http.MethodPost, "/api/v1/iac/bizs/213/repository/repo-1/spec/upload",
		map[string]any{
			"version": "v1",
			"modules": map[string]any{".": map[string]string{"main.tf": `locals { a = 1 }`}},
		})
	assert.Equal(t, float64(errf.Aborted), conflictResp["code"])
	delete(b.specs, "spec-active")

	// 2. 注入第 2 批节点写入失败：触发即时回滚（置 upload_failed 并删除已写入的第 1 批节点）
	b.failNodeAtCall = 2
	failResp := doSpecJSONReq(t, c, http.MethodPost, "/api/v1/iac/bizs/213/repository/repo-1/spec/upload",
		map[string]any{
			"version": "v1",
			"modules": map[string]any{".": map[string]string{"main.tf": `locals { a = 1 }`}},
		})
	assert.Equal(t, float64(errf.Aborted), failResp["code"])
	assert.Empty(t, b.nodes, "nodes written before failure must be cleaned immediately")
	require.Len(t, b.specs, 1)
	for _, sp := range b.specs {
		assert.Equal(t, enumor.IacSpecStatusUploadFailed, sp.Status)
	}

	// 3. 解除故障后沿用原版本号 v1 重传：前置自动清理旧 upload_failed 记录并成功生效
	b.failNodeAtCall = 0
	retryResp := doSpecJSONReq(t, c, http.MethodPost, "/api/v1/iac/bizs/213/repository/repo-1/spec/upload",
		map[string]any{
			"version": "v1",
			"modules": map[string]any{".": map[string]string{"main.tf": `locals { a = 1 }`}},
		})
	assert.Equal(t, float64(errf.OK), retryResp["code"])
	assert.Equal(t, "v1", b.repos["repo-1"].LatestVersion)
}

func TestUploadSpecInspectFailureZeroWrites(t *testing.T) {
	b := newMockSpecBackend()
	b.repos["repo-1"] = coreiac.IacRepository{ID: "repo-1", BkBizID: 213, Name: "web"}
	c := newTestSpecContainer(b, map[int64]bool{213: true})

	resp := doSpecJSONReq(t, c, http.MethodPost, "/api/v1/iac/bizs/213/repository/repo-1/spec/upload", map[string]any{
		"version": "v1",
		"modules": map[string]any{".": map[string]string{"main.tf": `locals { x = file("/etc/passwd") }`}},
	})
	assert.Equal(t, float64(errf.InvalidParameter), resp["code"])
	assert.Empty(t, b.specs)
	assert.Empty(t, b.nodes)
}

func TestQuerySpecListGetNodesAndFile(t *testing.T) {
	b := newMockSpecBackend()
	b.repos["repo-1"] = coreiac.IacRepository{ID: "repo-1", BkBizID: 213, Name: "web"}
	c := newTestSpecContainer(b, map[int64]bool{213: true, 999: true})

	// 上传一个多目录版本 v1.0.0
	upResp := doSpecJSONReq(t, c, http.MethodPost, "/api/v1/iac/bizs/213/repository/repo-1/spec/upload", map[string]any{
		"version": "v1.0.0",
		"modules": map[string]any{
			".":             map[string]string{"variables.tf": `variable "a" {}`, "main.tf": `locals { a = 1 }`},
			"./modules/net": map[string]string{"vpc.tf": `locals { b = 2 }`},
		},
	})
	require.Equal(t, float64(errf.OK), upResp["code"])
	specID := upResp["data"].(map[string]any)["spec_id"].(string)

	// 额外放入一条 upload_failed 记录，验证 ListSpec 默认只返回 uploaded
	b.specs["spec-failed"] = coreiac.IacSpec{
		ID: "spec-failed", BkBizID: 213, RepositoryID: "repo-1", Version: "v0.9",
		Status: enumor.IacSpecStatusUploadFailed,
	}

	listResp := doSpecJSONReq(t, c, http.MethodPost, "/api/v1/iac/bizs/213/repository/repo-1/specs/list", map[string]any{
		"page": map[string]any{"start": 0, "limit": 20},
	})
	assert.Equal(t, float64(errf.OK), listResp["code"])
	listDetails := listResp["data"].(map[string]any)["details"].([]any)
	assert.Len(t, listDetails, 1)

	// GetSpec 正常返回 & 跨业务拦截返回 RecordNotFound
	getResp := doSpecJSONReq(t, c, http.MethodGet, "/api/v1/iac/bizs/213/spec/"+specID, nil)
	assert.Equal(t, float64(errf.OK), getResp["code"])
	crossGet := doSpecJSONReq(t, c, http.MethodGet, "/api/v1/iac/bizs/999/spec/"+specID, nil)
	assert.Equal(t, float64(errf.RecordNotFound), crossGet["code"])

	// ListSpecNodes 查询 level=0（不传 node_ids）
	lvl0Resp := doSpecJSONReq(t, c, http.MethodPost, "/api/v1/iac/bizs/213/spec/"+specID+"/nodes/list", map[string]any{
		"level": 0,
	})
	assert.Equal(t, float64(errf.OK), lvl0Resp["code"])
	assert.NotContains(t, b.lastNodeFields, "content")
	lvl0Details := lvl0Resp["data"].(map[string]any)["details"].([]any)
	require.Len(t, lvl0Details, 1)
	rootDir := lvl0Details[0].(map[string]any)
	rootDirID := rootDir["id"].(string)
	assert.Equal(t, ".", rootDir["node_name"])

	// ListSpecNodes 查询 level=1 全层，验证排序（dir "modules" 在前，file "main.tf" / "variables.tf" 在后）
	lvl1Resp := doSpecJSONReq(t, c, http.MethodPost, "/api/v1/iac/bizs/213/spec/"+specID+"/nodes/list", map[string]any{
		"level": 1,
	})
	assert.Equal(t, float64(errf.OK), lvl1Resp["code"])
	lvl1Details := lvl1Resp["data"].(map[string]any)["details"].([]any)
	require.Len(t, lvl1Details, 3)
	assert.Equal(t, "modules", lvl1Details[0].(map[string]any)["node_name"])
	assert.Equal(t, "main.tf", lvl1Details[1].(map[string]any)["node_name"])
	assert.Equal(t, "variables.tf", lvl1Details[2].(map[string]any)["node_name"])

	mainFileID := lvl1Details[1].(map[string]any)["id"].(string)

	// ListSpecNodes 非空 node_ids 精确点查
	pointResp := doSpecJSONReq(t, c, http.MethodPost, "/api/v1/iac/bizs/213/spec/"+specID+"/nodes/list", map[string]any{
		"level":    1,
		"node_ids": []string{mainFileID},
	})
	assert.Equal(t, float64(errf.OK), pointResp["code"])
	assert.Len(t, pointResp["data"].(map[string]any)["details"].([]any), 1)

	// 未生效版本拒绝 ListSpecNodes
	unreadyResp := doSpecJSONReq(t, c, http.MethodPost, "/api/v1/iac/bizs/213/spec/spec-failed/nodes/list",
		map[string]any{"level": 0})
	assert.Equal(t, float64(errf.InvalidParameter), unreadyResp["code"])

	// GetSpecNodeFile 读取文件正文成功
	fileResp := doSpecJSONReq(t, c, http.MethodGet, "/api/v1/iac/bizs/213/spec/"+specID+"/node/"+mainFileID, nil)
	assert.Equal(t, float64(errf.OK), fileResp["code"])
	fileData := fileResp["data"].(map[string]any)
	assert.Equal(t, `locals { a = 1 }`, fileData["content"])
	assert.Equal(t, "main.tf", fileData["node_name"])

	// GetSpecNodeFile 拒绝目录节点（返回 RecordNotFound）
	dirResp := doSpecJSONReq(t, c, http.MethodGet, "/api/v1/iac/bizs/213/spec/"+specID+"/node/"+rootDirID, nil)
	assert.Equal(t, float64(errf.RecordNotFound), dirResp["code"])
}

func TestCleanExpiredAndFailedSpecs(t *testing.T) {
	initDefaultIacRuntime()

	b := newMockSpecBackend()
	cli := client.NewClientSet(&memHTTPClient{handler: b.serveHTTP}, fakeDiscover{})

	// 1. 已失败版本 + 残留节点 + 关联暂存 state
	b.specs["spec-failed"] = coreiac.IacSpec{
		ID: "spec-failed", BkBizID: 213, RepositoryID: "repo-1", Version: "v1",
		Status:   enumor.IacSpecStatusUploadFailed,
		Revision: &core.Revision{UpdatedAt: time.Now().Format(time.RFC3339)},
	}
	b.nodes["node-failed"] = coreiac.IacSpecNode{ID: "node-failed", RepositoryID: "repo-1", SpecID: "spec-failed"}
	b.states["st-staging-1"] = coreiac.IacState{
		ID: "st-staging-1", RepositoryID: "repo-1", BlockID: "vpc.a", ImportFromSpecID: "spec-failed",
	}

	// 2. 超期 uploading 版本（updated_at 距今 2 分钟 > 默认 45s）+ 残留节点 + 关联暂存 state
	b.specs["spec-expired"] = coreiac.IacSpec{
		ID: "spec-expired", BkBizID: 213, RepositoryID: "repo-1", Version: "v2",
		Status:   enumor.IacSpecStatusUploading,
		Revision: &core.Revision{UpdatedAt: time.Now().Add(-2 * time.Minute).Format(time.RFC3339)},
	}
	b.nodes["node-expired"] = coreiac.IacSpecNode{ID: "node-expired", RepositoryID: "repo-1", SpecID: "spec-expired"}
	b.states["st-staging-2"] = coreiac.IacState{
		ID: "st-staging-2", RepositoryID: "repo-1", BlockID: "vpc.b", ImportFromSpecID: "spec-expired",
	}

	// 3. 未超期的活跃 uploading 版本（不可误删）
	b.specs["spec-active"] = coreiac.IacSpec{
		ID: "spec-active", BkBizID: 213, RepositoryID: "repo-1", Version: "v3",
		Status:   enumor.IacSpecStatusUploading,
		Revision: &core.Revision{UpdatedAt: time.Now().Format(time.RFC3339)},
	}
	b.nodes["node-active"] = coreiac.IacSpecNode{ID: "node-active", RepositoryID: "repo-1", SpecID: "spec-active"}

	// 4. 已生效的受管状态（import_from_spec_id 为空，绝不可误删）
	b.states["st-active"] = coreiac.IacState{
		ID: "st-active", RepositoryID: "repo-1", BlockID: "vpc.prod", ImportFromSpecID: "",
	}

	kt := kit.New()
	require.NoError(t, CleanExpiredAndFailedSpecs(kt, cli))

	// 验证失败与超期记录及其节点、暂存 state 全部清除
	assert.NotContains(t, b.specs, "spec-failed")
	assert.NotContains(t, b.specs, "spec-expired")
	assert.NotContains(t, b.nodes, "node-failed")
	assert.NotContains(t, b.nodes, "node-expired")
	assert.NotContains(t, b.states, "st-staging-1")
	assert.NotContains(t, b.states, "st-staging-2")

	// 验证超期 uploading 清理前曾被更新为 upload_failed
	assert.Contains(t, b.updateSeq, "spec")

	// 验证未超期上传与已生效状态完好无损
	assert.Contains(t, b.specs, "spec-active")
	assert.Contains(t, b.nodes, "node-active")
	assert.Contains(t, b.states, "st-active")

	// 验证重复执行幂等
	require.NoError(t, CleanExpiredAndFailedSpecs(kt, cli))
	assert.Contains(t, b.specs, "spec-active")
	assert.Contains(t, b.states, "st-active")
}

func TestExecuteSpec(t *testing.T) {
	b := newMockSpecBackend()
	b.repos["repo-1"] = coreiac.IacRepository{ID: "repo-1", BkBizID: 213, Name: "web"}
	c := newTestSpecContainer(b, map[int64]bool{213: true})

	// 上传一个包含无默认值变量的已生效版本 v1.0.0
	upResp := doSpecJSONReq(t, c, http.MethodPost, "/api/v1/iac/bizs/213/repository/repo-1/spec/upload", map[string]any{
		"version": "v1.0.0",
		"modules": map[string]any{
			".": map[string]string{
				"main.tf": `
variable "vpc_name" {}
provider "tencentcloud" {
  plugin_instance_id = "tc-inst-1"
}
resource "tencentcloud_vpc" "main" {
  name       = var.vpc_name
  cidr_block = "10.0.0.0/16"
}
`,
			},
		},
	})
	require.Equal(t, float64(errf.OK), upResp["code"])
	specID := upResp["data"].(map[string]any)["spec_id"].(string)

	// 放入一条非 uploaded 状态的版本 v2.0.0-failed
	b.specs["spec-failed"] = coreiac.IacSpec{
		ID: "spec-failed", BkBizID: 213, RepositoryID: "repo-1", Version: "v2.0.0-failed",
		Status: enumor.IacSpecStatusUploadFailed,
	}

	// 1. 未上传生效版本被拒绝
	unreadyResp := doSpecJSONReq(t, c, http.MethodPost, "/api/v1/iac/bizs/213/repository/repo-1/spec/execute",
		map[string]any{"version": "v2.0.0-failed"})
	assert.Equal(t, float64(errf.InvalidParameter), unreadyResp["code"])

	// 2. 缺少必填变量由 iacparser.Parse 返回 missing required variable
	missingVarResp := doSpecJSONReq(t, c, http.MethodPost, "/api/v1/iac/bizs/213/repository/repo-1/spec/execute",
		map[string]any{"version": "v1.0.0"})
	assert.Equal(t, float64(errf.InvalidParameter), missingVarResp["code"])
	assert.Contains(t, missingVarResp["message"], "missing required variable")

	// 3. 非法 mode 参数被拒绝
	invalidModeResp := doSpecJSONReq(t, c, http.MethodPost, "/api/v1/iac/bizs/213/repository/repo-1/spec/execute",
		map[string]any{
			"version": "v1.0.0",
			"mode":    "invalid_mode",
			"vars":    map[string]any{"vpc_name": "prod-vpc"},
		})
	assert.Equal(t, float64(errf.InvalidParameter), invalidModeResp["code"])

	// 4. 仓库存在非终态 iac_run 时拒绝并发执行，且不触发编排也不回写记录
	b.runs["run-active"] = coreiac.Run{
		ID:     "run-active",
		RepoID: "repo-1",
		Phase:  enumor.RunPhasePlanRunning,
	}
	b.updateSeq = nil
	activeRunResp := doSpecJSONReq(t, c, http.MethodPost, "/api/v1/iac/bizs/213/repository/repo-1/spec/execute",
		map[string]any{
			"version": "v1.0.0",
			"vars":    map[string]any{"vpc_name": "prod-vpc"},
		})
	assert.Equal(t, float64(errf.InvalidParameter), activeRunResp["code"])
	assert.Equal(t, 0, b.orch.calls)
	assert.Empty(t, b.updateSeq)
	delete(b.runs, "run-active")

	// 5. 编排提交失败时返回错误，且不回写 last_run_id 与 last_exec_version
	b.orch.err = errf.New(errf.Aborted, "injected orchestrator error")
	b.updateSeq = nil
	orchErrResp := doSpecJSONReq(t, c, http.MethodPost, "/api/v1/iac/bizs/213/repository/repo-1/spec/execute",
		map[string]any{
			"version": "v1.0.0",
			"vars":    map[string]any{"vpc_name": "prod-vpc"},
		})
	assert.Equal(t, float64(errf.Aborted), orchErrResp["code"])
	assert.Empty(t, b.updateSeq)
	assert.Equal(t, "", b.specs[specID].LastRunID)
	assert.Equal(t, "", b.repos["repo-1"].LastExecVersion)
	b.orch.err = nil

	// 6. 终态 iac_run 不阻断执行；缺省 mode 默认使用 plan_and_apply，成功后回写 last_run_id 与 last_exec_version
	b.runs["run-done"] = coreiac.Run{
		ID:     "run-done",
		RepoID: "repo-1",
		Phase:  enumor.RunPhaseSucceeded,
	}
	b.updateSeq = nil
	okResp := doSpecJSONReq(t, c, http.MethodPost, "/api/v1/iac/bizs/213/repository/repo-1/spec/execute",
		map[string]any{
			"version": "v1.0.0",
			"vars":    map[string]any{"vpc_name": "prod-vpc"},
		})
	assert.Equal(t, float64(errf.OK), okResp["code"])
	okData := okResp["data"].(map[string]any)
	assert.Equal(t, "run-2", okData["run_id"])
	assert.Equal(t, string(enumor.RunPhasePlanRunning), okData["phase"])
	assert.Equal(t, "repo-1", okData["repository_id"])
	assert.Equal(t, specID, okData["spec_id"])
	assert.Equal(t, "v1.0.0", okData["version"])
	assert.Equal(t, "tm-2", okData["plan_task_mgmt_id"])
	assert.Equal(t, "flow-2", okData["plan_flow_id"])
	require.NotNil(t, b.orch.lastReq)
	assert.Equal(t, enumor.RunModePlanAndApply, b.orch.lastReq.Mode)
	assert.Equal(t, specID, b.orch.lastReq.SpecID)
	assert.Equal(t, "v1.0.0", b.orch.lastReq.SpecVersion)
	assert.NotEmpty(t, b.orch.lastReq.Blocks)
	assert.Equal(t, []string{"spec", "repo"}, b.updateSeq)
	assert.Equal(t, "run-2", b.specs[specID].LastRunID)
	assert.Equal(t, "v1.0.0", b.repos["repo-1"].LastExecVersion)

	// 7. 显式传入 mode=plan_only 时透传给编排器
	planOnlyResp := doSpecJSONReq(t, c, http.MethodPost, "/api/v1/iac/bizs/213/repository/repo-1/spec/execute",
		map[string]any{
			"version": "v1.0.0",
			"mode":    "plan_only",
			"vars":    map[string]any{"vpc_name": "prod-vpc"},
		})
	assert.Equal(t, float64(errf.OK), planOnlyResp["code"])
	assert.Equal(t, enumor.RunModePlanOnly, b.orch.lastReq.Mode)
}

func TestCleanSingleSkipsWhenUploadingAlreadyActivated(t *testing.T) {
	initDefaultIacRuntime()
	b := newMockSpecBackend()
	cli := client.NewClientSet(&memHTTPClient{handler: b.serveHTTP}, fakeDiscover{})
	cleaner := newSpecCleaner(cli)

	// 模拟数据库中的记录已经并发转正为 uploaded，而清理协程手里仍是旧快照（status=uploading）。
	b.specs["spec-race"] = coreiac.IacSpec{
		ID: "spec-race", BkBizID: 213, RepositoryID: "repo-1", Version: "v1.0.0",
		Status: enumor.IacSpecStatusUploaded,
	}
	b.nodes["node-race"] = coreiac.IacSpecNode{
		ID: "node-race", RepositoryID: "repo-1", SpecID: "spec-race", NodeType: enumor.IacSpecNodeTypeFile,
	}

	staleSnapshot := &coreiac.IacSpec{
		ID: "spec-race", BkBizID: 213, RepositoryID: "repo-1", Version: "v1.0.0",
		Status: enumor.IacSpecStatusUploading,
	}
	err := cleaner.CleanSingle(kit.New(), staleSnapshot)
	require.NoError(t, err)

	// CAS 检测到状态已变化，必须跳过清理：已生效的 spec 与节点均完整保留。
	sp, ok := b.specs["spec-race"]
	require.True(t, ok)
	assert.Equal(t, enumor.IacSpecStatusUploaded, sp.Status)
	_, nodeExists := b.nodes["node-race"]
	assert.True(t, nodeExists)
}
