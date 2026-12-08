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

package iacplugin

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	coreplugin "hcm/pkg/api/core/plugin"
	proto "hcm/pkg/api/hc-service/iac-plugin"
	"hcm/pkg/criteria/constant"
	"hcm/pkg/criteria/enumor"
	"hcm/pkg/criteria/errf"
	"hcm/pkg/kit"
	"hcm/pkg/rest"
	restcli "hcm/pkg/rest/client"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type testDiscovery struct {
	server string
}

func (d testDiscovery) GetServers() ([]string, error) {
	return []string{d.server}, nil
}

func newTestNorthboundClient(t *testing.T, handler http.HandlerFunc) (*Client, *httptest.Server) {
	t.Helper()
	srv := httptest.NewServer(handler)
	httpCli, err := restcli.NewClient(nil)
	assert.NoError(t, err)
	cap := &restcli.Capability{
		Client:   httpCli,
		Discover: testDiscovery{server: srv.URL},
	}
	return NewClient(rest.NewClient(cap, "/api/v1/hc/iac_plugins")), srv
}

func writeJSONOK(w http.ResponseWriter, data any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"code":    errf.OK,
		"message": "",
		"data":    data,
	})
}

func TestNorthboundClient_GetEndpoints(t *testing.T) {
	cli, srv := newTestNorthboundClient(t, func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodGet, r.Method)
		switch r.URL.Path {
		case "/api/v1/hc/iac_plugins/health":
			assert.Equal(t, "bkcmdb", r.URL.Query().Get("plugin"))
			writeJSONOK(w, &proto.HealthResult{PluginVersion: "1.2.0"})
		case "/api/v1/hc/iac_plugins/schema":
			assert.Equal(t, "bkcmdb", r.URL.Query().Get("plugin"))
			assert.Equal(t, "1.2.0", r.URL.Query().Get("plugin_version"))
			writeJSONOK(w, &coreplugin.PluginSchema{
				Plugin:     coreplugin.PluginInfo{Name: "bkcmdb", Version: "1.2.0"},
				SchemaHash: "sha256:abc",
			})
		default:
			t.Fatalf("unexpected path: %s", r.URL.Path)
		}
	})
	defer srv.Close()

	kt := kit.New()
	health, err := cli.Health(kt, "bkcmdb")
	assert.NoError(t, err)
	assert.Equal(t, "1.2.0", health.PluginVersion)

	schema, err := cli.GetSchema(kt, "bkcmdb", "1.2.0")
	assert.NoError(t, err)
	assert.Equal(t, "bkcmdb", schema.Plugin.Name)
	assert.Equal(t, "1.2.0", schema.Plugin.Version)
}

func TestNorthboundClient_PostLifecycleEndpoints(t *testing.T) {
	cli, srv := newTestNorthboundClient(t, func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodPost, r.Method)
		switch r.URL.Path {
		case "/api/v1/hc/iac_plugins/execute",
			"/api/v1/hc/iac_plugins/result",
			"/api/v1/hc/iac_plugins/stop":
			writeJSONOK(w, &proto.ExecuteResult{
				Status: enumor.IaCPluginTaskStatusSucceeded,
				State:  map[string]any{"bk_host_id": float64(10086)},
			})
		case "/api/v1/hc/iac_plugins/plan":
			writeJSONOK(w, &proto.PlanResult{
				State:        map[string]any{"bk_host_id": float64(10086)},
				ReplacePaths: []string{"bk_host_innerip"},
			})
		case "/api/v1/hc/iac_plugins/validate":
			writeJSONOK(w, &proto.ValidateResult{
				Diagnostics: []coreplugin.Diagnostic{{Message: "ok"}},
			})
		default:
			t.Fatalf("unexpected path: %s", r.URL.Path)
		}
	})
	defer srv.Close()

	kt := kit.New()
	commonReq := proto.CommonInstanceReq{Plugin: "bkcmdb", PluginInstanceID: "inst-1", TypeName: "bkcmdb_host"}

	execRes, err := cli.Execute(kt, &proto.ExecuteReq{
		CommonInstanceReq: commonReq,
		Config:            map[string]any{"bk_biz_id": 213},
	})
	assert.NoError(t, err)
	assert.Equal(t, enumor.IaCPluginTaskStatusSucceeded, execRes.Status)

	resResult, err := cli.GetResult(kt, &proto.GetResultReq{CommonInstanceReq: commonReq, ApplyID: "ap-1"})
	assert.NoError(t, err)
	assert.Equal(t, enumor.IaCPluginTaskStatusSucceeded, resResult.Status)

	stopRes, err := cli.Stop(kt, &proto.StopReq{CommonInstanceReq: commonReq, ApplyID: "ap-1"})
	assert.NoError(t, err)
	assert.Equal(t, enumor.IaCPluginTaskStatusSucceeded, stopRes.Status)

	planRes, err := cli.Plan(kt, &proto.PlanReq{
		CommonInstanceReq: commonReq,
		Config:            map[string]any{"bk_biz_id": 213},
	})
	assert.NoError(t, err)
	assert.Equal(t, []string{"bk_host_innerip"}, planRes.ReplacePaths)

	valRes, err := cli.Validate(kt, &proto.ValidateReq{
		CommonInstanceReq: commonReq,
		ConfigType:        proto.ConfigTypeResource,
		Config:            map[string]any{"bk_biz_id": 213},
	})
	assert.NoError(t, err)
	assert.Len(t, valRes.Diagnostics, 1)
}

func TestNorthboundClient_PostStateAndQueryEndpoints(t *testing.T) {
	cli, srv := newTestNorthboundClient(t, func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodPost, r.Method)
		switch r.URL.Path {
		case "/api/v1/hc/iac_plugins/import", "/api/v1/hc/iac_plugins/refresh":
			writeJSONOK(w, &proto.StateResult{
				State: map[string]any{"bk_host_id": float64(10086)},
			})
		case "/api/v1/hc/iac_plugins/read_data":
			writeJSONOK(w, &proto.ReadDataResult{
				State: map[string]any{"bk_biz_id": float64(213)},
			})
		case "/api/v1/hc/iac_plugins/list":
			writeJSONOK(w, &proto.ListResult{
				Items:         []coreplugin.ListItem{{ImportID: "10086", State: map[string]any{"id": float64(1)}}},
				NextPageToken: "next-tok",
			})
		case "/api/v1/hc/iac_plugins/tf/config_keys":
			writeJSONOK(w, &proto.TFConfigKeysResult{
				ProviderInsKey:    "ins-key-hash",
				ProviderConfigKey: "cfg-key-hash",
			})
		default:
			t.Fatalf("unexpected path: %s", r.URL.Path)
		}
	})
	defer srv.Close()

	kt := kit.New()
	commonReq := proto.CommonInstanceReq{Plugin: "bkcmdb", PluginInstanceID: "inst-1", TypeName: "bkcmdb_host"}

	impRes, err := cli.Import(kt, &proto.ImportReq{CommonInstanceReq: commonReq, ImportID: "10086"})
	assert.NoError(t, err)
	assert.Equal(t, float64(10086), impRes.State["bk_host_id"])

	refRes, err := cli.Refresh(kt, &proto.RefreshReq{
		CommonInstanceReq: commonReq,
		State:             map[string]any{"bk_host_id": 10086},
	})
	assert.NoError(t, err)
	assert.Equal(t, float64(10086), refRes.State["bk_host_id"])

	readRes, err := cli.ReadData(kt, &proto.ReadDataReq{
		CommonInstanceReq: commonReq,
		Config:            map[string]any{"bk_biz_name": "demo"},
	})
	assert.NoError(t, err)
	assert.Equal(t, float64(213), readRes.State["bk_biz_id"])

	listRes, err := cli.List(kt, &proto.ListReq{CommonInstanceReq: commonReq, Limit: 10})
	assert.NoError(t, err)
	assert.Len(t, listRes.Items, 1)
	assert.Equal(t, "next-tok", listRes.NextPageToken)

	keysRes, err := cli.GetTFConfigKeys(kt, &proto.TFConfigKeysReq{
		PluginName:       "tencentcloud",
		PluginInstanceID: "inst-1",
		ProviderConfig:   map[string]any{"region": "ap-guangzhou"},
	})
	assert.NoError(t, err)
	assert.Equal(t, "ins-key-hash", keysRes.ProviderInsKey)
	assert.Equal(t, "cfg-key-hash", keysRes.ProviderConfigKey)
}

type multiServerDiscovery struct {
	servers []string
}

func (d multiServerDiscovery) GetServers() ([]string, error) {
	return d.servers, nil
}

func TestRequestViaRouter_FallbackAndReplicaRouting(t *testing.T) {
	httpCli, err := restcli.NewClient(nil)
	require.NoError(t, err)

	t.Run("fallback skips config key resolution", func(t *testing.T) {
		fallbackSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			assert.Equal(t, "/api/v1/hc/iac_plugins/execute", r.URL.Path)
			writeJSONOK(w, &proto.ExecuteResult{Status: enumor.IaCPluginTaskStatusSucceeded})
		}))
		defer fallbackSrv.Close()

		fallbackCap := &restcli.Capability{
			Client:   httpCli,
			Discover: multiServerDiscovery{servers: []string{fallbackSrv.URL}},
		}
		fallbackCli := NewClient(rest.NewClient(fallbackCap, "/api/v1/hc/iac_plugins"))
		selector := &replicaSelector{view: newSnapshotView()}

		req := &proto.ExecuteReq{
			CommonInstanceReq: proto.CommonInstanceReq{
				Plugin:           "bkcmdb",
				PluginInstanceID: "inst-1",
				TypeName:         "bkcmdb_host",
			},
			Config: map[string]any{"a": 1},
		}
		res, err := requestViaRouter[proto.ExecuteReq, proto.ExecuteResult](
			fallbackCli, selector, kit.New(), &req.CommonInstanceReq, req, "/execute")
		require.NoError(t, err)
		assert.Equal(t, enumor.IaCPluginTaskStatusSucceeded, res.Status)
	})

	t.Run("tf routing retries with trigger drain and merges snapshot header", func(t *testing.T) {
		var rep1URL string
		rep1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/api/v1/hc/iac_plugins/tf/config_keys":
				writeJSONOK(w, &proto.TFConfigKeysResult{
					ProviderInsKey:    "ins-key-1",
					ProviderConfigKey: "cfg-key-1",
				})
			case "/api/v1/hc/iac_plugins/execute":
				w.Header().Set(constant.PoolSnapshotKey,
					`{"uid":"rep-1","seq":10,"url":"`+rep1URL+`","pools":{"tencentcloud":{}}}`)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"code":    errf.IaCPluginPoolNotExecuted,
					"message": "pool busy",
				})
			default:
				t.Fatalf("unexpected path on rep1: %s", r.URL.Path)
			}
		}))
		defer rep1.Close()
		rep1URL = rep1.URL

		rep2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/v1/hc/iac_plugins/tf/config_keys":
				writeJSONOK(w, &proto.TFConfigKeysResult{
					ProviderInsKey:    "ins-key-1",
					ProviderConfigKey: "cfg-key-1",
				})
			case "/api/v1/hc/iac_plugins/execute":
				assert.Equal(t, "true", r.Header.Get(constant.TriggerDrainKey))
				writeJSONOK(w, &proto.ExecuteResult{Status: enumor.IaCPluginTaskStatusSucceeded})
			default:
				t.Fatalf("unexpected path on rep2: %s", r.URL.Path)
			}
		}))
		defer rep2.Close()

		cap := &restcli.Capability{
			Client:   httpCli,
			Discover: multiServerDiscovery{servers: []string{rep1.URL, rep2.URL}},
		}
		cli := NewClient(rest.NewClient(cap, "/api/v1/hc/iac_plugins"))

		selector := &replicaSelector{view: newSnapshotView()}
		selector.view.apply(&coreplugin.ReplicaSnapshot{
			UID: "rep-1", Seq: 1, URL: rep1.URL,
			Pools: map[string]coreplugin.PoolSnapshot{"tencentcloud": {Identities: map[string]int{"cfg-key-1": 1}}},
		})
		selector.view.apply(&coreplugin.ReplicaSnapshot{
			UID: "rep-2", Seq: 1, URL: rep2.URL,
			Pools: map[string]coreplugin.PoolSnapshot{"tencentcloud": {Drainable: true}},
		})

		req := &proto.ExecuteReq{
			CommonInstanceReq: proto.CommonInstanceReq{
				Plugin:           "tencentcloud",
				PluginInstanceID: "inst-1",
				TypeName:         "tencentcloud_instance",
				ProviderConfig:   map[string]any{"region": "ap-guangzhou"},
			},
			Config: map[string]any{"name": "demo"},
		}
		res, err := requestViaRouter[proto.ExecuteReq, proto.ExecuteResult](
			cli, selector, kit.New(), &req.CommonInstanceReq, req, "/execute")
		require.NoError(t, err)
		assert.Equal(t, enumor.IaCPluginTaskStatusSucceeded, res.Status)
		assert.Equal(t, int64(10), selector.view.latestByURL()[rep1.URL].Seq)
	})
}

func TestSnapshotView_MonotonicSeqAndHeader(t *testing.T) {
	v := newSnapshotView()
	v.apply(&coreplugin.ReplicaSnapshot{UID: "u1", Seq: 10, URL: "http://rep-1"})
	v.apply(&coreplugin.ReplicaSnapshot{UID: "u1", Seq: 5, URL: "http://rep-1"})
	assert.Equal(t, int64(10), v.latestByURL()["http://rep-1"].Seq)

	header := http.Header{}
	header.Set(constant.PoolSnapshotKey, `{"uid":"u1","seq":20,"url":"http://rep-1"}`)
	v.applyHeader(header)
	assert.Equal(t, int64(20), v.latestByURL()["http://rep-1"].Seq)

	v.remove("u1")
	assert.Nil(t, v.latestByURL())
}

func TestPickReplica_PriorityAndOverload(t *testing.T) {
	target := routeTarget{plugin: "tcloud", providerInsKey: "ins-a", providerConfigKey: "cfg-a"}
	servers := []string{"http://r1", "http://r2"}
	hrwWinner, hrwLoser := "http://r1", "http://r2"
	if rendezvousScore(target.providerConfigKey, hrwLoser) > rendezvousScore(target.providerConfigKey, hrwWinner) {
		hrwWinner, hrwLoser = hrwLoser, hrwWinner
	}
	mkSnap := func(url string, reqs int, pool coreplugin.PoolSnapshot) *coreplugin.ReplicaSnapshot {
		return &coreplugin.ReplicaSnapshot{URL: url, TotalRequests: reqs, Pools: map[string]coreplugin.PoolSnapshot{"tcloud": pool}}
	}
	overload := constant.IaCPluginReplicaOverloadMinRequests

	cases := []struct {
		name    string
		snaps   map[string]*coreplugin.ReplicaSnapshot
		wantURL string
	}{
		{
			name: "same config ignores overload filter",
			snaps: map[string]*coreplugin.ReplicaSnapshot{
				"http://r1": mkSnap("http://r1", overload, coreplugin.PoolSnapshot{Identities: map[string]int{"cfg-a": 2}}),
				"http://r2": mkSnap("http://r2", 0, coreplugin.PoolSnapshot{IdleInstances: []string{"ins-a"}, IdleProcess: 2}),
			},
			wantURL: "http://r1",
		},
		{
			name: "same instance idle beats free slot",
			snaps: map[string]*coreplugin.ReplicaSnapshot{
				"http://r1": mkSnap("http://r1", 0, coreplugin.PoolSnapshot{IdleProcess: 4}),
				"http://r2": mkSnap("http://r2", 0, coreplugin.PoolSnapshot{IdleInstances: []string{"ins-a"}}),
			},
			wantURL: "http://r2",
		},
		{
			name: "overload filter skips overloaded replica when other candidate exists",
			snaps: map[string]*coreplugin.ReplicaSnapshot{
				"http://r1": mkSnap("http://r1", overload, coreplugin.PoolSnapshot{IdleInstances: []string{"ins-a"}, IdleProcess: 4}),
				"http://r2": mkSnap("http://r2", 0, coreplugin.PoolSnapshot{IdleProcess: 1}),
			},
			wantURL: "http://r2",
		},
		{
			name: "cancels overload filter when no non-overloaded candidate matches",
			snaps: map[string]*coreplugin.ReplicaSnapshot{
				"http://r1": mkSnap("http://r1", overload, coreplugin.PoolSnapshot{IdleProcess: 2}),
				"http://r2": mkSnap("http://r2", 0, coreplugin.PoolSnapshot{}),
			},
			wantURL: "http://r1",
		},
		{
			name: "free slot uses pure HRW",
			snaps: map[string]*coreplugin.ReplicaSnapshot{
				hrwWinner: mkSnap(hrwWinner, 5, coreplugin.PoolSnapshot{IdleProcess: 1}),
				hrwLoser:  mkSnap(hrwLoser, 0, coreplugin.PoolSnapshot{IdleProcess: 4}),
			},
			wantURL: hrwWinner,
		},
		{
			name: "other instance idle uses pure HRW",
			snaps: map[string]*coreplugin.ReplicaSnapshot{
				hrwWinner: mkSnap(hrwWinner, 5, coreplugin.PoolSnapshot{IdleInstances: []string{"ins-other"}}),
				hrwLoser:  mkSnap(hrwLoser, 0, coreplugin.PoolSnapshot{IdleInstances: []string{"ins-other"}}),
			},
			wantURL: hrwWinner,
		},
		{
			name: "unknown snapshot fallback runs before drain",
			snaps: map[string]*coreplugin.ReplicaSnapshot{
				"http://r1": mkSnap("http://r1", 0, coreplugin.PoolSnapshot{Drainable: true}),
			},
			wantURL: "http://r2",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.wantURL, pickReplica(tc.snaps, servers, nil, target))
		})
	}

	drainSnaps := map[string]*coreplugin.ReplicaSnapshot{
		"http://r1": mkSnap("http://r1", 20, coreplugin.PoolSnapshot{Drainable: true}),
		"http://r2": mkSnap("http://r2", 5, coreplugin.PoolSnapshot{Drainable: true}),
	}
	assert.Equal(t, "http://r2", pickDrainReplica(drainSnaps, servers, target))
}

func TestReplicaSelector_DrainReopensTriedAndBacksOff(t *testing.T) {
	servers := []string{"http://r1", "http://r2"}
	s := &replicaSelector{view: newSnapshotView()}
	s.view.apply(&coreplugin.ReplicaSnapshot{
		UID: "u1", Seq: 1, URL: "http://r1", TotalRequests: 5,
		Pools: map[string]coreplugin.PoolSnapshot{"tcloud": {Identities: map[string]int{"cfg-1": 1}, Drainable: true}},
	})
	s.view.apply(&coreplugin.ReplicaSnapshot{
		UID: "u2", Seq: 1, URL: "http://r2", TotalRequests: 10,
		Pools: map[string]coreplugin.PoolSnapshot{"tcloud": {}},
	})

	type call struct {
		url   string
		drain bool
	}
	var calls []call
	err := s.Do(context.Background(), servers, "tcloud",
		func(context.Context) (routeTarget, error) {
			return routeTarget{plugin: "tcloud", providerInsKey: "ins-1", providerConfigKey: "cfg-1"}, nil
		},
		func(url string, triggerDrain bool) (http.Header, error) {
			calls = append(calls, call{url: url, drain: triggerDrain})
			switch len(calls) {
			case 1:
				h := http.Header{}
				h.Set(constant.PoolSnapshotKey,
					`{"uid":"u1","seq":2,"url":"http://r1","total_requests":5,"pools":{"tcloud":{"drainable":true}}}`)
				return h, errf.New(errf.IaCPluginPoolNotExecuted, "busy")
			case 2:
				h := http.Header{}
				h.Set(constant.PoolSnapshotKey,
					`{"uid":"u1","seq":3,"url":"http://r1","total_requests":4,"pools":{"tcloud":{"idle_process":1}}}`)
				return h, errf.New(errf.IaCPluginPoolNotExecuted, "draining")
			default:
				return nil, nil
			}
		},
	)
	require.NoError(t, err)
	assert.Equal(t, []call{
		{url: "http://r1", drain: false},
		{url: "http://r1", drain: true},
		{url: "http://r1", drain: false},
	}, calls)
}
