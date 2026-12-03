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

package tfstate

import (
	"fmt"
	"strings"

	"hcm/pkg/criteria/errf"
	"hcm/pkg/iacparser"
)

// parsedProviderAddr 表示从 .tfstate 的 provider 字段解析出的三要素与源地址。
type parsedProviderAddr struct {
	moduleAddr string
	source     string
	plugin     string
	alias      string
}

// resolvedProvider 是按 .tfstate provider 地址反查到的静态插件绑定。
type resolvedProvider struct {
	// plugin 标准插件名，如 tencentcloud。
	plugin string
	// pluginInstanceID HCL provider 块中的静态插件实例 ID。
	pluginInstanceID string
	// providerConfig HCL provider 块中的静态扩展配置副本。
	providerConfig map[string]any
}

// parseProviderAddr 解析 Terraform State v4 的 provider 地址，抽出 (module_addr, plugin, alias)。
// 标准语法固定为：[<module_addr>.]provider["<registry>/<namespace>/<plugin>"][.<alias>]
//
// 举例：
//   - `provider["registry.terraform.io/tencentcloudstack/tencentcloud"]`
//     -> moduleAddr="", plugin="tencentcloud", alias=""
//   - `provider["registry.terraform.io/tencentcloudstack/tencentcloud"].prod`
//     -> moduleAddr="", plugin="tencentcloud", alias="prod"
//   - `module.net.provider["registry.terraform.io/tencentcloudstack/tencentcloud"]`
//     -> moduleAddr="module.net", plugin="tencentcloud", alias=""
func parseProviderAddr(raw string) (*parsedProviderAddr, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, errf.New(errf.InvalidParameter, "tfstate resource provider address is empty")
	}

	// 1. 定位 provider[" 标记，拆出模块前缀与后续部分。
	const marker = `provider["`
	idx := strings.Index(trimmed, marker)
	if idx < 0 {
		return nil, errf.Newf(errf.InvalidParameter, "invalid tfstate provider address %q", raw)
	}

	moduleAddr := ""
	if idx > 0 {
		prefix := trimmed[:idx]
		if !strings.HasSuffix(prefix, ".") {
			return nil, errf.Newf(errf.InvalidParameter, "invalid tfstate provider module prefix in %q", raw)
		}
		moduleAddr = strings.TrimSuffix(prefix, ".")
		if moduleAddr == "" {
			return nil, errf.Newf(errf.InvalidParameter, "empty module prefix in provider address %q", raw)
		}
	}

	// 2. 定位闭合的 "]，提取引号内的完整 provider source 与可选 alias 后缀。
	rest := trimmed[idx+len(marker):]
	closeIdx := strings.Index(rest, `"]`)
	if closeIdx <= 0 {
		return nil, errf.Newf(errf.InvalidParameter, "unterminated provider source in %q", raw)
	}

	source := rest[:closeIdx]
	tail := rest[closeIdx+2:]

	// 3. 拦截 Terraform 内置虚拟 Provider（如 terraform_data / terraform_remote_state）。
	if strings.EqualFold(source, builtinProviderSource) {
		return nil, errf.Newf(errf.InvalidParameter,
			"builtin provider %q is not supported, remove builtin resources from tfstate before import", source)
	}

	// 4. 取 source 路径的最后一段作为标准插件名。
	parts := strings.Split(source, "/")
	plugin := strings.TrimSpace(parts[len(parts)-1])
	if plugin == "" {
		return nil, errf.Newf(errf.InvalidParameter, "empty plugin name in provider address %q", raw)
	}

	// 5. 解析可选的 .<alias> 后缀。
	alias := ""
	if tail != "" {
		if !strings.HasPrefix(tail, ".") || len(tail) == 1 {
			return nil, errf.Newf(errf.InvalidParameter, "invalid provider alias suffix in %q", raw)
		}
		alias = tail[1:]
		if strings.Contains(alias, ".") {
			return nil, errf.Newf(errf.InvalidParameter, "invalid provider alias %q in %q", alias, raw)
		}
	}

	return &parsedProviderAddr{
		moduleAddr: moduleAddr,
		source:     source,
		plugin:     plugin,
		alias:      alias,
	}, nil
}

// resolveProviderBinding 根据 .tfstate 中的 provider 地址反查 HCL ProviderBindings，
// 返回标准插件名、静态插件实例 ID 及静态扩展配置。
// 若 HCL 中未声明对应 (module, plugin, alias) 或 plugin_instance_id 为动态未决表达式，返回 400 错误。
func resolveProviderBinding(resourceAddr, rawProvider string,
	bindings map[iacparser.ProviderBindingKey]iacparser.ProviderBinding) (*resolvedProvider, error) {

	addr, err := parseProviderAddr(rawProvider)
	if err != nil {
		return nil, errf.Newf(errf.InvalidParameter, "resource %s: %v", resourceAddr, err)
	}

	key := iacparser.ProviderBindingKey{
		Module: addr.moduleAddr,
		Plugin: addr.plugin,
		Alias:  addr.alias,
	}
	binding, ok := bindings[key]
	if !ok {
		return nil, errf.Newf(errf.InvalidParameter,
			"resource %s references provider %s, but no matching provider block found in HCL",
			resourceAddr, formatProviderKey(key))
	}
	if strings.TrimSpace(binding.PluginInstanceID) == "" {
		return nil, errf.Newf(errf.InvalidParameter,
			"resource %s references provider %s, whose plugin_instance_id is missing or non-static in HCL",
			resourceAddr, formatProviderKey(key))
	}

	return &resolvedProvider{
		plugin:           addr.plugin,
		pluginInstanceID: binding.PluginInstanceID,
		providerConfig:   cloneMap(binding.ProviderConfig),
	}, nil
}

// formatProviderKey 格式化 ProviderBindingKey 便于错误消息展示。
func formatProviderKey(k iacparser.ProviderBindingKey) string {
	label := k.Plugin
	if k.Alias != "" {
		label += "." + k.Alias
	}
	if k.Module != "" {
		return fmt.Sprintf("%s (module=%s)", label, k.Module)
	}
	return label
}

// cloneMap 对浅层 map 做副本拷贝，避免多个实例共享同一 map 引用导致意外串改。
func cloneMap(src map[string]any) map[string]any {
	if len(src) == 0 {
		return nil
	}
	dst := make(map[string]any, len(src))
	for k, v := range src {
		dst[k] = v
	}
	return dst
}
