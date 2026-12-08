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

	"hcm/pkg/api/core"
	proto "hcm/pkg/api/hc-service/iac-plugin"
	"hcm/pkg/cc"
	"hcm/pkg/client/common"
	"hcm/pkg/criteria/constant"
	"hcm/pkg/criteria/errf"
	"hcm/pkg/kit"
	"hcm/pkg/rest"
	restcli "hcm/pkg/rest/client"
)

// RouteTarget 描述一次 TF 插件请求副本选址所需的目标标识。
type RouteTarget struct {
	Plugin            string
	ProviderInsKey    string
	ProviderConfigKey string
}

// KeyResolver 延迟解析 TF 插件的 provider 实例与配置标识。
// 仅当路由器确认该插件存在进程池快照时才按需调用，HTTP 插件或无快照兜底路径不会触发额外 RPC。
type KeyResolver func(ctx context.Context) (RouteTarget, error)

// Attempt 向指定 hc-service 副本 url 发起一次请求；triggerDrain 为 true 时需携带 X-Trigger-Drain 请求头。
// 无论请求成功或失败，只要收到 HTTP 响应，均应返回响应头供路由器更新进程池快照。
type Attempt func(url string, triggerDrain bool) (http.Header, error)

// ReplicaRouter 负责为北向插件请求选择目标 hc-service 副本，并在找不到快照时执行兜底发送或未执行时重试。
// HTTP 与 TF 插件统一经过该入口，路由器按本地快照自然区分，无需调用方传入协议类型。
type ReplicaRouter interface {
	Do(ctx context.Context, servers []string, plugin string, resolveKeys KeyResolver, attempt Attempt) error
}

var (
	replicaRouterMu sync.Mutex
	Router   ReplicaRouter
)

func getReplicaRouter() ReplicaRouter {
	replicaRouterMu.Lock()
	defer replicaRouterMu.Unlock()

	if Router != nil {
		return Router
	}

	etcdCfg, ok := cc.ServiceEtcd()
	if !ok {
		return nil
	}

	// TODO: 路由模块实现完成后，在此基于 etcdCfg 懒初始化进程级 ReplicaRouter 并注册退出关闭。
	_ = etcdCfg
	return nil
}

// WithReplicaRouter 返回挂载指定副本路由器的 Client 浅拷贝，优先于进程级路由器（主要用于单测注入）。
func (c *Client) WithReplicaRouter(router ReplicaRouter) *Client {
	if c == nil {
		return nil
	}
	clone := *c
	clone.router = router
	return &clone
}

func (c *Client) resolveRouter() ReplicaRouter {
	if c.router != nil {
		return c.router
	}
	return getReplicaRouter()
}

// requestWithRouter 统一转发北向执行类请求：存在路由器时交由路由器选址或兜底发送，否则直接走原有轮询。
func requestWithRouter[Req, Resp any](c *Client, kt *kit.Kit, commonReq *proto.CommonInstanceReq,
	req *Req, subPath string) (*Resp, error) {

	router := c.resolveRouter()
	if router == nil {
		return common.Request[Req, Resp](c.client, rest.POST, kt, req, subPath)
	}

	return requestViaRouter[Req, Resp](c, router, kt, commonReq, req, subPath)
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

func requestViaRouter[Req, Resp any](c *Client, router ReplicaRouter, kt *kit.Kit,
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

	resolveKeys := func(resolveCtx context.Context) (RouteTarget, error) {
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
			return RouteTarget{}, keyErr
		}
		return RouteTarget{
			Plugin:            commonReq.Plugin,
			ProviderInsKey:    keys.ProviderInsKey,
			ProviderConfigKey: keys.ProviderConfigKey,
		}, nil
	}

	var result *Resp
	err = router.Do(ctx, servers, commonReq.Plugin, resolveKeys,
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
