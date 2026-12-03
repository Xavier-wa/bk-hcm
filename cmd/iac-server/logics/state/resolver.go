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

// Package state 实现 iac-server 状态查询的插件 Schema 定位与敏感属性递归脱敏逻辑。
package state

import (
	"strconv"
	"strings"

	"hcm/pkg/api/core"
	coreplugin "hcm/pkg/api/core/plugin"
	"hcm/pkg/client"
	"hcm/pkg/criteria/enumor"
	"hcm/pkg/criteria/errf"
	"hcm/pkg/dal/dao/tools"
	"hcm/pkg/kit"
	"hcm/pkg/logs"

	tfjson "github.com/hashicorp/terraform-json"
)

// SchemaResolver 负责在每次状态详情查询时定位插件当前启用版本并向 hc-service 获取 SchemaBlock。
type SchemaResolver struct {
	client *client.ClientSet
}

// NewSchemaResolver 创建基于 ClientSet 的 SchemaResolver。cliSet 为空时返回错误。
func NewSchemaResolver(cliSet *client.ClientSet) (*SchemaResolver, error) {
	if cliSet == nil {
		return nil, errf.New(errf.InvalidParameter, "api client set is required")
	}
	return &SchemaResolver{client: cliSet}, nil
}

// ResolveProviderSchema 定位指定插件最新且处于 enabled 状态的版本，并向 hc-service 拉取完整 ProviderSchema。
// 当同一插件存在多个 enabled 版本时，优先按语义化版本号（semver）降序选取最新，非 semver 兜底按创建时间降序。
func (r *SchemaResolver) ResolveProviderSchema(kt *kit.Kit, pluginName string) (*tfjson.ProviderSchema, error) {
	if r == nil || r.client == nil || r.client.DataService() == nil || r.client.HCService() == nil {
		return nil, errf.New(errf.Aborted, "schema resolver clients are not initialized")
	}
	if len(pluginName) == 0 {
		return nil, errf.New(errf.InvalidParameter, "plugin is required for schema lookup")
	}

	// 1. 拉取该插件全部处于 enabled 状态的版本，选取最新版本（避免无序 Limit=1 命中老版本）。
	pluginRes, err := r.client.DataService().Global.IaCPlugin.List(kt, &core.ListReq{
		Filter: tools.ExpressionAnd(tools.RuleEqual("plugin_name", pluginName),
			tools.RuleEqual("state", enumor.IaCPluginStateEnabled)),
		Page: &core.BasePage{
			Start: 0,
			Limit: core.DefaultMaxPageLimit,
		},
	})
	if err != nil {
		logs.Errorf("list enabled iac plugin failed, plugin: %s, err: %v, rid: %s", pluginName, err, kt.Rid)
		return nil, errf.NewFromErr(errf.Aborted, err)
	}
	if pluginRes == nil || len(pluginRes.Details) == 0 {
		logs.Errorf("enabled iac plugin not found, plugin: %s, rid: %s", pluginName, kt.Rid)
		return nil, errf.Newf(errf.RecordNotFound, "enabled plugin %q not found", pluginName)
	}

	latest := selectLatestEnabledPlugin(pluginRes.Details)

	// 2. 向 hc-service 拉取该版本的完整 Schema。
	schema, err := r.client.HCService().IaCPlugin.GetSchema(kt, pluginName, latest.PluginVersion)
	if err != nil {
		logs.Errorf("get plugin schema from hc-service failed, plugin: %s, version: %s, err: %v, rid: %s",
			pluginName, latest.PluginVersion, err, kt.Rid)
		return nil, errf.NewFromErr(errf.Aborted, err)
	}
	if schema == nil {
		return nil, errf.Newf(errf.RecordNotFound, "schema for plugin %q version %q is empty",
			pluginName, latest.PluginVersion)
	}

	return &schema.ProviderSchema, nil
}

// ResolveBlock 定位指定插件最新启用版本并解析对应资源或数据源类型的 SchemaBlock。
// 任意环节缺失或失败均返回错误，确保调用方按 Fail-Closed 策略阻断明文返回。
func (r *SchemaResolver) ResolveBlock(kt *kit.Kit, kind enumor.IacStateKind, pluginName, typeName string) (
	*tfjson.SchemaBlock, error) {

	if len(pluginName) == 0 || len(typeName) == 0 {
		return nil, errf.New(errf.InvalidParameter, "plugin and type are required for schema lookup")
	}

	providerSchema, err := r.ResolveProviderSchema(kt, pluginName)
	if err != nil {
		return nil, err
	}

	var target *tfjson.Schema
	switch kind {
	case enumor.IacStateKindResource:
		target = providerSchema.ResourceSchemas[typeName]
	case enumor.IacStateKindData:
		target = providerSchema.DataSourceSchemas[typeName]
	default:
		return nil, errf.Newf(errf.InvalidParameter, "unsupported iac state kind: %s", kind)
	}

	if target == nil || target.Block == nil {
		logs.Errorf("schema block not found, plugin: %s, kind: %s, type: %s, rid: %s",
			pluginName, kind, typeName, kt.Rid)
		return nil, errf.Newf(errf.RecordNotFound,
			"schema block not found for plugin %q kind %q type %q", pluginName, kind, typeName)
	}

	return target.Block, nil
}

// selectLatestEnabledPlugin 从同一插件的多个 enabled 记录中选出最新版本。
// 优先按语义化版本号（如 1.10.0 > 1.2.0）比较，无法按 semver 解析时兜底按创建时间与版本号字典序比较。
func selectLatestEnabledPlugin(plugins []coreplugin.IaCPlugin) coreplugin.IaCPlugin {
	best := plugins[0]
	for i := 1; i < len(plugins); i++ {
		if isNewerPlugin(plugins[i], best) {
			best = plugins[i]
		}
	}
	return best
}

// isNewerPlugin 判断 cand 是否比 cur 更新。
func isNewerPlugin(cand, cur coreplugin.IaCPlugin) bool {
	if cmp, ok := compareSemver(cand.PluginVersion, cur.PluginVersion); ok {
		if cmp != 0 {
			return cmp > 0
		}
	}
	if cand.CreatedAt != cur.CreatedAt {
		return cand.CreatedAt > cur.CreatedAt
	}
	return cand.PluginVersion > cur.PluginVersion
}

// compareSemver 按数字段比较两个语义化版本号（支持可选 v 前缀，如 "1.10.0" > "1.2.0"）。
// 若任一版本不符合数字点分格式，返回 (0, false) 交由调用方走兜底排序。
func compareSemver(a, b string) (int, bool) {
	va, preA, okA := parseSemverParts(a)
	vb, preB, okB := parseSemverParts(b)
	if !okA || !okB {
		return 0, false
	}
	maxLen := len(va)
	if len(vb) > maxLen {
		maxLen = len(vb)
	}
	for i := 0; i < maxLen; i++ {
		var na, nb int
		if i < len(va) {
			na = va[i]
		}
		if i < len(vb) {
			nb = vb[i]
		}
		if na != nb {
			if na > nb {
				return 1, true
			}
			return -1, true
		}
	}
	// 主版本号相同时，正式版（无预发布后缀）高于预发布版（如 1.0.0 > 1.0.0-rc1）。
	if preA == preB {
		return 0, true
	}
	if preA == "" {
		return 1, true
	}
	if preB == "" {
		return -1, true
	}
	if preA > preB {
		return 1, true
	}
	return -1, true
}

// parseSemverParts 拆解形如 "v1.10.2-rc1" 的版本号为数字切片 [1, 10, 2] 与预发布后缀 "rc1"。
func parseSemverParts(raw string) ([]int, string, bool) {
	s := strings.TrimSpace(raw)
	s = strings.TrimPrefix(s, "v")
	s = strings.TrimPrefix(s, "V")
	if s == "" {
		return nil, "", false
	}
	// 忽略 build metadata（+ 之后的部分）。
	if plusIdx := strings.IndexByte(s, '+'); plusIdx >= 0 {
		s = s[:plusIdx]
	}
	pre := ""
	if dashIdx := strings.IndexByte(s, '-'); dashIdx >= 0 {
		pre = s[dashIdx+1:]
		s = s[:dashIdx]
	}
	segs := strings.Split(s, ".")
	if len(segs) == 0 {
		return nil, "", false
	}
	nums := make([]int, len(segs))
	for i, seg := range segs {
		n, err := strconv.Atoi(seg)
		if err != nil || n < 0 {
			return nil, "", false
		}
		nums[i] = n
	}
	return nums, pre, true
}
