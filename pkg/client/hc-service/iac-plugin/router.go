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
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"hcm/pkg/api/core"
	proto "hcm/pkg/api/hc-service/iac-plugin"
	"hcm/pkg/cc"
	"hcm/pkg/client/common"
	"hcm/pkg/criteria/constant"
	"hcm/pkg/criteria/errf"
	"hcm/pkg/kit"
	"hcm/pkg/logs"
	"hcm/pkg/rest"
	restcli "hcm/pkg/rest/client"
	"hcm/pkg/runtime/shutdown"
)

// routeTarget 描述一次 TF 插件请求副本选址所需的目标标识。
type routeTarget struct {
	plugin            string
	providerInsKey    string
	providerConfigKey string
}

// keyResolver 延迟解析 TF 插件的 provider 实例与配置标识。
// 仅当选址器确认该插件存在进程池快照时才按需调用，HTTP 插件或无快照兜底路径不会触发额外 RPC。
type keyResolver func(ctx context.Context) (routeTarget, error)

// attemptFunc 向指定 hc-service 副本 url 发起一次请求；triggerDrain 为 true 时需携带 X-Trigger-Drain 请求头。
// 无论请求成功或失败，只要收到 HTTP 响应，均应返回响应头供选址器更新进程池快照。
type attemptFunc func(url string, triggerDrain bool) (http.Header, error)

type routerLoader struct {
	selector atomic.Pointer[replicaSelector]
	mu       sync.Mutex
	failAt   time.Time
}

var defaultRouter routerLoader

func (l *routerLoader) get() *replicaSelector {
	if s := l.selector.Load(); s != nil {
		return s
	}

	l.mu.Lock()
	defer l.mu.Unlock()

	if s := l.selector.Load(); s != nil {
		return s
	}
	// etcdCfg.ToConfig() 开启了 grpc.WithBlock()，建连失败后冷却一段时间，避免后续每次请求都卡在建连超时上。
	if !l.failAt.IsZero() && time.Since(l.failAt) < constant.IaCPluginReplicaInitRetryInterval {
		return nil
	}

	etcdCfg, ok := cc.ServiceEtcd()
	if !ok {
		return nil
	}

	cfg, err := etcdCfg.ToConfig()
	if err != nil {
		l.failAt = time.Now()
		logs.Errorf("build etcd config for iac plugin replica selector failed, err: %v", err)
		return nil
	}

	selector, err := newReplicaSelector(cfg)
	if err != nil {
		l.failAt = time.Now()
		logs.Errorf("init iac plugin replica selector failed, err: %v", err)
		return nil
	}

	notifier := shutdown.AddNotifier()
	go func() {
		<-notifier.Signal
		defer notifier.Done()
		selector.Close()
	}()

	l.selector.Store(selector)
	return selector
}

// requestWithRouter 统一转发北向执行类请求：存在副本选址器时交由选址器路由或兜底发送，否则直接走原有轮询。
func requestWithRouter[Req, Resp any](c *Client, kt *kit.Kit, commonReq *proto.CommonInstanceReq,
	req *Req, subPath string) (*Resp, error) {

	selector := defaultRouter.get()
	if selector == nil {
		return common.Request[Req, Resp](c.client, rest.POST, kt, req, subPath)
	}

	return requestViaRouter[Req, Resp](c, selector, kt, commonReq, req, subPath)
}

func (c *Client) discoverReplicas() (*rest.Client, []string, error) {
	rc, ok := c.client.(*rest.Client)
	if !ok || rc == nil || rc.Capability() == nil || rc.Capability().Discover == nil {
		return nil, nil, errors.New("rest client discovery capability is required for replica routing")
	}

	servers, err := rc.Capability().Discover.GetServers()
	if err != nil {
		return nil, nil, fmt.Errorf("discover hc-service servers failed, err: %v", err)
	}
	if len(servers) == 0 {
		return nil, nil, errors.New("no available hc-service servers")
	}
	return rc, servers, nil
}

func requestViaRouter[Req, Resp any](c *Client, selector *replicaSelector, kt *kit.Kit,
	commonReq *proto.CommonInstanceReq, req *Req, subPath string) (*Resp, error) {

	if kt == nil {
		return nil, errors.New("kit is nil")
	}

	rc, servers, err := c.discoverReplicas()
	if err != nil {
		return nil, err
	}

	body, err := json.Marshal(req)
	if err != nil {
		return nil, fmt.Errorf("marshal request failed, err: %v", err)
	}

	httpCli := rc.Capability().Client
	if httpCli == nil {
		httpCli = http.DefaultClient
	}

	ctx := kt.Ctx
	if ctx == nil {
		ctx = context.Background()
	}

	resolveKeys := func(resolveCtx context.Context) (routeTarget, error) {
		keyKit := kt
		if resolveCtx != nil {
			keyKit = kt.NewSubKitWithCtx(resolveCtx)
		}
		keys, keyErr := c.GetTFConfigKeys(keyKit, &proto.TFConfigKeysReq{
			PluginName:       commonReq.Plugin,
			PluginInstanceID: commonReq.PluginInstanceID,
			ProviderConfig:   commonReq.ProviderConfig,
		})
		if keyErr != nil {
			return routeTarget{}, keyErr
		}
		return routeTarget{
			plugin:            commonReq.Plugin,
			providerInsKey:    keys.ProviderInsKey,
			providerConfigKey: keys.ProviderConfigKey,
		}, nil
	}

	var result *Resp
	err = selector.Do(ctx, servers, commonReq.Plugin, resolveKeys,
		func(replicaURL string, triggerDrain bool) (http.Header, error) {
			resp, header, callErr := postReplica[Resp](kt, replicaPostReq{
				httpCli:      httpCli,
				targetURL:    strings.TrimRight(replicaURL, "/") + rc.BaseURL() + strings.TrimLeft(subPath, "/"),
				body:         body,
				triggerDrain: triggerDrain,
			})
			if callErr != nil {
				return header, callErr
			}
			result = resp
			return header, nil
		})
	if err != nil {
		return nil, err
	}
	return result, nil
}

type replicaPostReq struct {
	httpCli      restcli.HTTPClient
	targetURL    string
	body         []byte
	triggerDrain bool
}

// postReplica 向单个 hc-service 副本发起一次无隐式重试的 POST 请求，不打印请求体明文。
func postReplica[Resp any](kt *kit.Kit, req replicaPostReq) (*Resp, http.Header, error) {
	ctx := kt.Ctx
	if ctx == nil {
		ctx = context.Background()
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, req.targetURL, bytes.NewReader(req.body))
	if err != nil {
		return nil, nil, fmt.Errorf("create http request failed, err: %v", err)
	}

	httpReq.Header = kt.Header()
	httpReq.Header.Set("Content-Type", "application/json")
	if req.triggerDrain {
		httpReq.Header.Set(constant.TriggerDrainKey, "true")
	}

	resp, err := req.httpCli.Do(httpReq)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, resp.Header, fmt.Errorf("read response body failed, err: %v", err)
	}

	if len(respBody) == 0 {
		if resp.StatusCode >= http.StatusMultipleChoices {
			return nil, resp.Header, fmt.Errorf("http request failed, status: %s", resp.Status)
		}
		return nil, resp.Header, nil
	}

	baseResp := new(core.BaseResp[*Resp])
	if err := json.Unmarshal(respBody, baseResp); err != nil {
		if resp.StatusCode >= http.StatusMultipleChoices {
			return nil, resp.Header, fmt.Errorf("http request err, status: %s, body: %s",
				resp.Status, string(respBody))
		}
		return nil, resp.Header, fmt.Errorf("decode response body failed, err: %v", err)
	}

	if baseResp.Code != errf.OK {
		return nil, resp.Header, errf.New(baseResp.Code, baseResp.Message)
	}
	if resp.StatusCode >= http.StatusMultipleChoices {
		return nil, resp.Header, fmt.Errorf("http request failed, status: %s", resp.Status)
	}
	return baseResp.Data, resp.Header, nil
}
