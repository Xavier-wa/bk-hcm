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

package repository

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"hcm/cmd/iac-server/service/capability"
	"hcm/pkg/api/core"
	coreiac "hcm/pkg/api/core/iac"
	dataiac "hcm/pkg/api/data-service/iac"
	"hcm/pkg/cc"
	"hcm/pkg/client"
	"hcm/pkg/criteria/constant"
	"hcm/pkg/criteria/enumor"
	"hcm/pkg/criteria/errf"
	"hcm/pkg/iam/auth"
	"hcm/pkg/iam/meta"
	"hcm/pkg/kit"
	"hcm/pkg/runtime/filter"
	"hcm/pkg/serviced"
	cvt "hcm/pkg/tools/converter"

	"github.com/emicklei/go-restful/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fakeDiscover struct{}

func (fakeDiscover) Discover(_ cc.Name) ([]string, error)               { return []string{"http://127.0.0.1"}, nil }
func (fakeDiscover) Services() []cc.Name                                { return []cc.Name{cc.DataServiceName} }
func (f fakeDiscover) ByLabels(_ []string) serviced.Discover            { return f }
func (fakeDiscover) GetServiceAllNodeKeys(_ cc.Name) ([]string, error)  { return nil, nil }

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

type mockRepoBackend struct {
	repos      map[string]coreiac.IacRepository
	specs      map[string]coreiac.IacSpec
	nodes      map[string]coreiac.IacSpecNode
	states     []coreiac.IacState
	nextID     int
	deleteSeq  []string
}

func newMockRepoBackend() *mockRepoBackend {
	return &mockRepoBackend{
		repos: make(map[string]coreiac.IacRepository),
		specs: make(map[string]coreiac.IacSpec),
		nodes: make(map[string]coreiac.IacSpecNode),
	}
}

func newTestContainer(b *mockRepoBackend, allowedBiz map[int64]bool) *restful.Container {
	cc.InitService(cc.IacServerName)
	cc.InitRuntime(&cc.IacServerSetting{})
	cli := client.NewClientSet(&memHTTPClient{handler: b.serveHTTP}, fakeDiscover{})
	ws := new(restful.WebService)
	ws.Path("/api/v1/iac")
	ws.Produces(restful.MIME_JSON)
	InitService(&capability.Capability{
		WebService: ws,
		ApiClient:  cli,
		Authorizer: &stubAuthorizer{allowedBiz: allowedBiz},
	})
	return restful.NewContainer().Add(ws)
}

func (b *mockRepoBackend) serveHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	switch {
	case strings.HasSuffix(r.URL.Path, "/iac_repository/batch/create"):
		req := new(dataiac.IacRepositoryBatchCreateReq)
		_ = json.NewDecoder(r.Body).Decode(req)
		ids := make([]string, 0, len(req.Items))
		for _, item := range req.Items {
			for _, existing := range b.repos {
				if existing.BkBizID == item.BkBizID && existing.Name == item.Name {
					_ = json.NewEncoder(w).Encode(map[string]any{
						"code":    errf.RecordDuplicated,
						"message": "duplicate repository name",
					})
					return
				}
			}
			b.nextID++
			id := fmt.Sprintf("repo-%d", b.nextID)
			b.repos[id] = coreiac.IacRepository{
				ID:      id,
				BkBizID: item.BkBizID,
				Name:    item.Name,
				Memo:    item.Memo,
			}
			ids = append(ids, id)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": errf.OK,
			"data": &core.BatchCreateResult{IDs: ids},
		})

	case strings.HasSuffix(r.URL.Path, "/iac_repository/batch/update"):
		req := new(dataiac.IacRepositoryBatchUpdateReq)
		_ = json.NewDecoder(r.Body).Decode(req)
		for _, item := range req.Items {
			cur := b.repos[item.ID]
			if item.Name != "" {
				cur.Name = item.Name
			}
			if item.Memo != nil {
				cur.Memo = item.Memo
			}
			b.repos[item.ID] = cur
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"code": errf.OK})

	case strings.HasSuffix(r.URL.Path, "/iac_repository/list"):
		req := new(dataiac.IacRepositoryListReq)
		_ = json.NewDecoder(r.Body).Decode(req)
		matched := make([]coreiac.IacRepository, 0)
		for _, repo := range b.repos {
			if matchRepoFilter(repo, req.Filter) {
				matched = append(matched, repo)
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": errf.OK,
			"data": &dataiac.IacRepositoryListResult{Count: uint64(len(matched)), Details: matched},
		})

	case strings.HasSuffix(r.URL.Path, "/iac_repository/batch"):
		b.deleteSeq = append(b.deleteSeq, "repo")
		req := new(dataiac.IacRepositoryBatchDeleteReq)
		_ = json.NewDecoder(r.Body).Decode(req)
		for id, repo := range b.repos {
			if matchRepoFilter(repo, req.Filter) {
				delete(b.repos, id)
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"code": errf.OK})

	case strings.HasSuffix(r.URL.Path, "/iac_state/list"):
		req := new(dataiac.IacStateListReq)
		_ = json.NewDecoder(r.Body).Decode(req)
		raw, _ := json.Marshal(req.Filter)
		matched := make([]coreiac.IacState, 0)
		for _, st := range b.states {
			if st.ImportFromSpecID == "" && strings.Contains(string(raw), `"`+st.RepositoryID+`"`) {
				matched = append(matched, st)
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": errf.OK,
			"data": &dataiac.IacStateListResult{Count: uint64(len(matched)), Details: matched},
		})

	case strings.HasSuffix(r.URL.Path, "/iac_spec/list"):
		req := new(dataiac.IacSpecListReq)
		_ = json.NewDecoder(r.Body).Decode(req)
		raw, _ := json.Marshal(req.Filter)
		fs := string(raw)
		matched := make([]coreiac.IacSpec, 0)
		for _, sp := range b.specs {
			if !strings.Contains(fs, `"`+sp.RepositoryID+`"`) {
				continue
			}
			if strings.Contains(fs, `"status"`) && !strings.Contains(fs, `"`+string(sp.Status)+`"`) {
				continue
			}
			matched = append(matched, sp)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": errf.OK,
			"data": &dataiac.IacSpecListResult{Count: uint64(len(matched)), Details: matched},
		})

	case strings.HasSuffix(r.URL.Path, "/iac_spec/batch"):
		b.deleteSeq = append(b.deleteSeq, "spec")
		req := new(dataiac.IacSpecBatchDeleteReq)
		_ = json.NewDecoder(r.Body).Decode(req)
		raw, _ := json.Marshal(req.Filter)
		for id := range b.specs {
			if strings.Contains(string(raw), `"`+id+`"`) {
				delete(b.specs, id)
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"code": errf.OK})

	case strings.HasSuffix(r.URL.Path, "/iac_spec_node/list"):
		req := new(dataiac.IacSpecNodeListReq)
		_ = json.NewDecoder(r.Body).Decode(req)
		raw, _ := json.Marshal(req.Filter)
		matched := make([]coreiac.IacSpecNode, 0)
		for _, n := range b.nodes {
			if strings.Contains(string(raw), `"`+n.RepositoryID+`"`) {
				matched = append(matched, n)
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": errf.OK,
			"data": &dataiac.IacSpecNodeListResult{Count: uint64(len(matched)), Details: matched},
		})

	case strings.HasSuffix(r.URL.Path, "/iac_spec_node/batch"):
		b.deleteSeq = append(b.deleteSeq, "node")
		req := new(dataiac.IacSpecNodeBatchDeleteReq)
		_ = json.NewDecoder(r.Body).Decode(req)
		raw, _ := json.Marshal(req.Filter)
		for id := range b.nodes {
			if strings.Contains(string(raw), `"`+id+`"`) {
				delete(b.nodes, id)
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"code": errf.OK})
	}
}

func matchRepoFilter(repo coreiac.IacRepository, expr *filter.Expression) bool {
	if expr == nil {
		return true
	}
	raw, _ := json.Marshal(expr)
	s := string(raw)
	if strings.Contains(s, `"field":"bk_biz_id"`) &&
		!strings.Contains(s, fmt.Sprintf(`"value":%d`, repo.BkBizID)) {
		return false
	}
	if strings.Contains(s, `"field":"id"`) && !strings.Contains(s, `"`+repo.ID+`"`) {
		return false
	}
	return true
}

func doJSONReq(t *testing.T, c *restful.Container, method, url string, body any) map[string]any {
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

func TestRepositoryCreateUpdateListAndIsolation(t *testing.T) {
	b := newMockRepoBackend()
	c := newTestContainer(b, map[int64]bool{213: true, 999: true})

	// 1. 创建仓库成功
	resp := doJSONReq(t, c, http.MethodPost, "/api/v1/iac/bizs/213/repository/create", map[string]any{
		"name": "prod-web",
		"memo": "init",
	})
	assert.Equal(t, float64(errf.OK), resp["code"])
	data := resp["data"].(map[string]any)
	repoID := data["id"].(string)
	require.NotEmpty(t, repoID)

	// 2. 同业务重名返回 RecordDuplicated
	dupResp := doJSONReq(t, c, http.MethodPost, "/api/v1/iac/bizs/213/repository/create", map[string]any{
		"name": "prod-web",
	})
	assert.Equal(t, float64(errf.RecordDuplicated), dupResp["code"])

	// 3. 仅清空备注（memo=""），原 name 保持不变
	updResp := doJSONReq(t, c, http.MethodPatch, "/api/v1/iac/bizs/213/repository/"+repoID, map[string]any{
		"memo": "",
	})
	assert.Equal(t, float64(errf.OK), updResp["code"])
	assert.Equal(t, "prod-web", b.repos[repoID].Name)
	require.NotNil(t, b.repos[repoID].Memo)
	assert.Equal(t, "", *b.repos[repoID].Memo)

	// 4. 跨业务更新被拦截返回 RecordNotFound
	crossResp := doJSONReq(t, c, http.MethodPatch, "/api/v1/iac/bizs/999/repository/"+repoID, map[string]any{
		"name": "hack",
	})
	assert.Equal(t, float64(errf.RecordNotFound), crossResp["code"])

	// 5. 无业务权限被拒绝
	noPermResp := doJSONReq(t, c, http.MethodPost, "/api/v1/iac/bizs/888/repositories/list", map[string]any{
		"page": map[string]any{"start": 0, "limit": 20},
	})
	assert.Equal(t, float64(errf.PermissionDenied), noPermResp["code"])

	// 6. 业务隔离分页查询
	b.repos["repo-other"] = coreiac.IacRepository{ID: "repo-other", BkBizID: 999, Name: "other"}
	listResp := doJSONReq(t, c, http.MethodPost, "/api/v1/iac/bizs/213/repositories/list", map[string]any{
		"page": map[string]any{"start": 0, "limit": 20},
	})
	assert.Equal(t, float64(errf.OK), listResp["code"])
	details := listResp["data"].(map[string]any)["details"].([]any)
	assert.Len(t, details, 1)
}

func TestRepositoryDeleteProtectionAndCascade(t *testing.T) {
	b := newMockRepoBackend()
	b.repos["repo-1"] = coreiac.IacRepository{ID: "repo-1", BkBizID: 213, Name: "stack-1"}
	b.specs["spec-1"] = coreiac.IacSpec{
		ID: "spec-1", BkBizID: 213, RepositoryID: "repo-1", Version: "v1",
		Status: enumor.IacSpecStatusUploading,
		Revision: &core.Revision{UpdatedAt: time.Now().Format(time.RFC3339)},
	}
	b.nodes["node-1"] = coreiac.IacSpecNode{ID: "node-1", RepositoryID: "repo-1", SpecID: "spec-1"}
	b.states = []coreiac.IacState{{ID: "st-1", RepositoryID: "repo-1", BlockID: "vpc.main"}}

	c := newTestContainer(b, map[int64]bool{213: true})

	// 1. 存在已生效受管状态拒绝删除
	resp1 := doJSONReq(t, c, http.MethodDelete, "/api/v1/iac/bizs/213/repository/repo-1", nil)
	assert.Equal(t, float64(errf.InvalidParameter), resp1["code"])

	// 2. 清空受管状态后，存在未超期 uploading 版本拒绝删除
	b.states = nil
	resp2 := doJSONReq(t, c, http.MethodDelete, "/api/v1/iac/bizs/213/repository/repo-1", nil)
	assert.Equal(t, float64(errf.Aborted), resp2["code"])

	// 3. 将 uploading 置为已超期后允许删除，按 node -> spec -> repo 顺序级联删除
	sp := b.specs["spec-1"]
	sp.Revision = &core.Revision{UpdatedAt: time.Now().Add(-2 * time.Minute).Format(time.RFC3339)}
	b.specs["spec-1"] = sp

	resp3 := doJSONReq(t, c, http.MethodDelete, "/api/v1/iac/bizs/213/repository/repo-1", nil)
	assert.Equal(t, float64(errf.OK), resp3["code"])
	assert.Equal(t, []string{"node", "spec", "repo"}, b.deleteSeq)
	assert.Empty(t, b.nodes)
	assert.Empty(t, b.specs)
	assert.Empty(t, b.repos)
	_ = cvt.ValToPtr("")
}
