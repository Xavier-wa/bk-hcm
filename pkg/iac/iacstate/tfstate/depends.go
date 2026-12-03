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
	"sort"
	"strings"

	"hcm/pkg/criteria/errf"
)

// expandDependencies 将实例的块级 dependencies 展开为实例级 depends_on：
//   - 基于 stateMap 建立剥离下标的 blockIndex；
//   - 对每条实例的块级 dependencies 逐项查表展开、收窄、清洗无效与自引用并去重排序写回 Current.DependsOn。
func expandDependencies(stateMap map[string]*ConvertedState, rawDepsByBlockID map[string][]string) {
	blockIndex := buildBlockIndex(stateMap)

	for blockID, rec := range stateMap {
		rawDeps := rawDepsByBlockID[blockID]
		if len(rawDeps) == 0 {
			continue
		}
		if expanded := expandInstanceDeps(blockID, rawDeps, stateMap, blockIndex); len(expanded) > 0 {
			rec.Current.DependsOn = expanded
		}
	}
}

// buildBlockIndex 构建块级索引：key 为剥离全部 [...] 下标后的块级地址，value 为该块全部存量实例 block_id。
// 例：blockIndex["module.net.tencentcloud_vpc.main"] = [
//
//	`module.net["gz"].tencentcloud_vpc.main`,
//	`module.net["sh"].tencentcloud_vpc.main`,
//
// ]
func buildBlockIndex(stateMap map[string]*ConvertedState) map[string][]string {
	blockIndex := make(map[string][]string, len(stateMap))
	for blockID := range stateMap {
		stripped := stripBlockIndices(blockID)
		blockIndex[stripped] = append(blockIndex[stripped], blockID)
	}
	return blockIndex
}

// expandInstanceDeps 将单条实例的块级 dependencies 展开为去重、有序的实例级 depends_on 列表。
func expandInstanceDeps(blockID string, rawDeps []string, stateMap map[string]*ConvertedState,
	blockIndex map[string][]string) []string {

	prefixes := extractModulePrefixes(blockID)
	seen := make(map[string]struct{}, len(rawDeps))
	expanded := make([]string, 0, len(rawDeps))

	for _, dep := range rawDeps {
		dep = strings.TrimSpace(dep)
		if dep == "" {
			continue
		}

		for _, target := range resolveDepTargets(dep, prefixes, stateMap, blockIndex) {
			if target == blockID {
				continue
			}
			if _, dup := seen[target]; dup {
				continue
			}
			seen[target] = struct{}{}
			expanded = append(expanded, target)
		}
	}

	sort.Strings(expanded)
	return expanded
}

// resolveDepTargets 解析单条块级依赖地址：精确命中单实例直接返回，否则按块级索引查表并按模块前缀由深到浅收窄。
func resolveDepTargets(dep string, prefixes []string, stateMap map[string]*ConvertedState,
	blockIndex map[string][]string) []string {

	if _, ok := stateMap[dep]; ok {
		return []string{dep}
	}
	candidates := blockIndex[dep]
	if len(candidates) == 0 {
		return nil
	}
	return filterByModulePrefix(candidates, prefixes)
}

// filterByModulePrefix 按当前资源的非空模块前缀由深到浅过滤候选实例：
//   - 一旦某级前缀命中非空子集立即返回该子集（同模块实例收窄，避免跨实例串台）；
//   - 若全部前缀均未命中（如子模块依赖根模块/兄弟模块，或当前资源本身在根模块），兜底返回完整 candidates。
//
// 举例：
//   - 当前项 `module.net["gz"].module.tier[0].tencentcloud_route_table.rt["pub"]`
//     prefixes = [`module.net["gz"].module.tier[0].`, `module.net["gz"].`]
//     候选 `[module.net["gz"].tencentcloud_vpc.main, module.net["sh"].tencentcloud_vpc.main]`
//     第 1 级前缀未命中，第 2 级前缀命中 gz，最终收窄为 `[module.net["gz"].tencentcloud_vpc.main]`。
func filterByModulePrefix(candidates, prefixes []string) []string {
	for _, prefix := range prefixes {
		subset := make([]string, 0, len(candidates))
		for _, cand := range candidates {
			if strings.HasPrefix(cand, prefix) {
				subset = append(subset, cand)
			}
		}
		if len(subset) > 0 {
			return subset
		}
	}
	return candidates
}

// stripBlockIndices 剥离标准 block_id 中全部模块下标与实例下标 [...]，还原为块级地址。
// 扫描时感知双引号与反斜杠转义，避免字符串 key 中的 ']' 提前闭合。
//
// 举例：
//   - `module.net["gz"].tencentcloud_subnet.app[0]` -> `module.net.tencentcloud_subnet.app`
//   - `tencentcloud_security_group.sg["a]b"]`       -> `tencentcloud_security_group.sg`
func stripBlockIndices(blockID string) string {
	if !strings.ContainsRune(blockID, '[') {
		return blockID
	}
	var b strings.Builder
	b.Grow(len(blockID))

	for i := 0; i < len(blockID); {
		if blockID[i] == '[' {
			i = skipBracketIndex(blockID, i)
			continue
		}
		b.WriteByte(blockID[i])
		i++
	}
	return b.String()
}

// extractModulePrefixes 提取 block_id 的全部非空模块前缀（末尾带 '.'），并按由深到浅排序返回。
// 根模块资源没有模块前缀，返回 nil。
//
// 举例：
//   - `module.net["gz"].module.tier[0].tencentcloud_vpc.main`
//     -> [`module.net["gz"].module.tier[0].`, `module.net["gz"].`]
//   - `tencentcloud_vpc.main[0]` -> nil
func extractModulePrefixes(blockID string) []string {
	segs := splitAddressSegments(blockID)
	var prefixes []string
	var cur strings.Builder

	// 模块路径成对出现："module" + "<name>[idx]"，扫描至首个非 "module" 段为止。
	for i := 0; i+1 < len(segs); i += 2 {
		if segs[i] != "module" {
			break
		}
		cur.WriteString("module.")
		cur.WriteString(segs[i+1])
		cur.WriteByte('.')
		prefixes = append(prefixes, cur.String())
	}

	// 反转为由深到浅，优先尝试最近祖先模块前缀。
	for left, right := 0, len(prefixes)-1; left < right; left, right = left+1, right-1 {
		prefixes[left], prefixes[right] = prefixes[right], prefixes[left]
	}
	return prefixes
}

// splitAddressSegments 按顶层 '.' 拆分资源地址，忽略 [...] 下标内部出现的 '.'（如 module.net["a.b"]）。
func splitAddressSegments(addr string) []string {
	var segs []string
	start := 0

	for i := 0; i < len(addr); {
		switch addr[i] {
		case '[':
			i = skipBracketIndex(addr, i)
		case '.':
			segs = append(segs, addr[start:i])
			start = i + 1
			i++
		default:
			i++
		}
	}
	if start <= len(addr) {
		segs = append(segs, addr[start:])
	}
	return segs
}

// skipBracketIndex 从 '[' 所在位置 openIdx 开始跳过整个 [...] 下标片段，返回闭合 ']' 之后的下一个字节下标。
// 扫描期间感知双引号字符串与反斜杠转义（如 \"、\\），防止字符串 key 内的 ']' 提前结束；未闭合时返回 len(s)。
func skipBracketIndex(s string, openIdx int) int {
	// inQuote 标记当前是否位于下标的双引号字符串内部，字符串内的 ']' 不视为下标结束。
	inQuote := false
	for i := openIdx + 1; i < len(s); i++ {
		ch := s[i]
		if inQuote {
			if ch == '\\' {
				// 跳过紧随反斜杠的转义字符，避免 \" 被误判为引号闭合。
				i++
				continue
			}
			if ch == '"' {
				inQuote = false
			}
			continue
		}
		switch ch {
		case '"':
			inQuote = true
		case ']':
			return i + 1
		default:
		}
	}
	return len(s)
}

// detectStaticDependencyCycle 使用 Kahn 拓扑排序检测实例级 depends_on 是否存在静态依赖环。
// 若 A 依赖 B（B ∈ A.DependsOn），构造有向边 B -> A；遍历结束后若仍有入度 > 0 的节点则判定成环。
func detectStaticDependencyCycle(stateMap map[string]*ConvertedState) error {
	inDegree := make(map[string]int, len(stateMap))
	adj := make(map[string][]string, len(stateMap))

	for blockID := range stateMap {
		inDegree[blockID] = 0
	}
	for blockID, rec := range stateMap {
		for _, dep := range rec.Current.DependsOn {
			adj[dep] = append(adj[dep], blockID)
			inDegree[blockID]++
		}
	}

	queue := make([]string, 0, len(stateMap))
	for blockID, deg := range inDegree {
		if deg == 0 {
			queue = append(queue, blockID)
		}
	}

	visited := 0
	for len(queue) > 0 {
		curr := queue[0]
		queue = queue[1:]
		visited++
		for _, next := range adj[curr] {
			inDegree[next]--
			if inDegree[next] == 0 {
				queue = append(queue, next)
			}
		}
	}

	if visited < len(stateMap) {
		cyclic := make([]string, 0, len(stateMap)-visited)
		for blockID, deg := range inDegree {
			if deg > 0 {
				cyclic = append(cyclic, blockID)
			}
		}
		// map 遍历顺序随机，排序以保证错误信息中的资源列表输出稳定。
		sort.Strings(cyclic)
		return errf.Newf(errf.InvalidParameter,
			"static dependency cycle detected in tfstate involving resources: %s", strings.Join(cyclic, ", "))
	}
	return nil
}
