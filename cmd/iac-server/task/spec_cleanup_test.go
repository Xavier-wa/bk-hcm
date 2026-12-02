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

package task

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	dataiac "hcm/pkg/api/data-service/iac"
	"hcm/pkg/cc"
	"hcm/pkg/client"
	"hcm/pkg/criteria/enumor"
	"hcm/pkg/criteria/errf"
	"hcm/pkg/kit"
	"hcm/pkg/serviced"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type stubState struct {
	serviced.State
	master bool
}

func (s stubState) IsMaster() bool { return s.master }

type fakeDiscover struct{}

func (fakeDiscover) Discover(_ cc.Name) ([]string, error)              { return []string{"http://127.0.0.1"}, nil }
func (fakeDiscover) Services() []cc.Name                               { return []cc.Name{cc.DataServiceName} }
func (f fakeDiscover) ByLabels(_ []string) serviced.Discover           { return f }
func (fakeDiscover) GetServiceAllNodeKeys(_ cc.Name) ([]string, error) { return nil, nil }

type countingHTTPClient struct {
	calls atomic.Int32
}

func (c *countingHTTPClient) Do(_ *http.Request) (*http.Response, error) {
	c.calls.Add(1)
	rec := httptest.NewRecorder()
	rec.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(rec).Encode(map[string]any{
		"code": errf.OK,
		"data": &dataiac.IacSpecListResult{},
	})
	return rec.Result(), nil
}

func TestIacSpecCleanupTaskNextAndMetadata(t *testing.T) {
	cc.InitService(cc.IacServerName)
	cc.InitRuntime(&cc.IacServerSetting{
		IacSpec: cc.IacSpecConfig{
			CleanupIntervalSec: 120,
		},
	})

	tsk := NewIacSpecCleanupTask(nil, stubState{master: false})
	assert.Equal(t, string(enumor.CronTaskIacSpecCleanup), tsk.Name())
	assert.Equal(t, "/iac_spec/cleanup", tsk.GetURL())

	before := time.Now()
	next, err := tsk.Next()
	require.NoError(t, err)
	delta := next.Sub(before)
	assert.True(t, delta >= 119*time.Second && delta <= 122*time.Second, "unexpected next delta: %v", delta)
}

func TestIacSpecCleanupTaskDoMasterOnly(t *testing.T) {
	cc.InitService(cc.IacServerName)
	cc.InitRuntime(&cc.IacServerSetting{})

	httpCli := &countingHTTPClient{}
	cli := client.NewClientSet(httpCli, fakeDiscover{})

	// 非 master 节点不触发任何 data-service 调用
	nonMasterTask := NewIacSpecCleanupTask(cli, stubState{master: false})
	require.NoError(t, nonMasterTask.Do(kit.New()))
	assert.Equal(t, int32(0), httpCli.calls.Load())

	// master 节点正常触发清理查询
	masterTask := NewIacSpecCleanupTask(cli, stubState{master: true})
	require.NoError(t, masterTask.Do(kit.New()))
	assert.GreaterOrEqual(t, httpCli.calls.Load(), int32(1))
}
