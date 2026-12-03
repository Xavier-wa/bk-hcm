/*
 * TencentBlueKing is pleased to support the open source community by making
 * 蓝鲸智云 - 混合云管理平台 (BlueKing - Hybrid Cloud Management System) available.
 * Copyright (C) 2022 THL A29 Limited,
 * a Tencent company. All rights reserved.
 * Licensed under the MIT License (the "License");
 * you may not use this file except in compliance with the License.
 * You may obtain a copy of the License at http://opensource.org/licenses/MIT
 * Unless required by applicable law or agreed to in writing,
 * either express or implied. See the License for the
 * specific language governing permissions and limitations under the License.
 *
 * We undertake not to change the open source license (MIT license) applicable
 *
 * to the current version of the project delivered to anyone in the future.
 */

package tfstate

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"hcm/pkg/criteria/enumor"
	"hcm/pkg/criteria/errf"
	"hcm/pkg/iac/iacstate"
	"hcm/pkg/iacparser"
)

// converter 封装单次 .tfstate 转换过程中的共享索引与中间状态，避免在各步骤间透传多个 map。
type converter struct {
	bindings         map[iacparser.ProviderBindingKey]iacparser.ProviderBinding
	importTargetSet  map[string]struct{}
	stateMap         map[string]*ConvertedState
	rawDepsByBlockID map[string][]string
}

// Convert 将原生 Terraform State v4 (.tfstate) 转换为平台 iac_state 实例记录列表。
// 仅做纯内存计算，不触碰数据库或远程 RPC；转换结果按 block_id 字典序稳定排列。
func Convert(input *ConvertInput) (*ConvertResult, error) {
	if input == nil || len(bytes.TrimSpace(input.RawTfstate)) == 0 {
		return nil, errf.New(errf.InvalidParameter, "tfstate content is empty")
	}

	raw, err := decodeRawTfstateV4(input.RawTfstate)
	if err != nil {
		return nil, err
	}
	// 空 resources 允许上传通过并保持空状态仓库。
	if len(raw.Resources) == 0 {
		return &ConvertResult{Records: make([]*ConvertedState, 0)}, nil
	}

	staConverter := newConverter(input.ProviderBindings, input.ImportTargets)

	// 第一趟扫描：校验格式、反查 Provider 绑定、拆行构建 stateMap 并暂存原始块级 dependencies。
	if err := staConverter.collectResources(raw.Resources); err != nil {
		return nil, err
	}

	// 第二趟扫描：将块级 dependencies 展开为实例级 depends_on。
	expandDependencies(staConverter.stateMap, staConverter.rawDepsByBlockID)

	// 第三步：对展开后的实例级依赖图执行 Kahn 静态拓扑判环。
	if err := detectStaticDependencyCycle(staConverter.stateMap); err != nil {
		return nil, err
	}

	return &ConvertResult{Records: staConverter.sortedRecords()}, nil
}

// newConverter 初始化单次转换工作区，并预先将 HCL import 目标地址建表以便 O(1) 冲突检查。
func newConverter(bindings map[iacparser.ProviderBindingKey]iacparser.ProviderBinding,
	importTargets []string) *converter {

	targetSet := make(map[string]struct{}, len(importTargets))
	for _, target := range importTargets {
		if target != "" {
			targetSet[target] = struct{}{}
		}
	}
	return &converter{
		bindings:         bindings,
		importTargetSet:  targetSet,
		stateMap:         make(map[string]*ConvertedState),
		rawDepsByBlockID: make(map[string][]string),
	}
}

// decodeRawTfstateV4 反序列化原生 v4 .tfstate 并校验 version == 4，
// 启用 UseNumber 保证整数 index_key 不丢失精度；顶层 outputs/serial/lineage 等无关字段自动忽略。
func decodeRawTfstateV4(rawBytes []byte) (*rawTfstate, error) {
	dec := json.NewDecoder(bytes.NewReader(rawBytes))
	dec.UseNumber()
	raw := new(rawTfstate)
	if err := dec.Decode(raw); err != nil {
		return nil, errf.Newf(errf.InvalidParameter, "invalid tfstate json: %v", err)
	}
	if raw.Version == nil || *raw.Version != tfstateVersionV4 {
		ver := -1
		if raw.Version != nil {
			ver = *raw.Version
		}
		return nil, errf.Newf(errf.InvalidParameter,
			"unsupported tfstate version %d, only version 4 is supported", ver)
	}
	return raw, nil
}

// collectResources 遍历 resources 块并拆行构建实例映射，同时暂存各实例的原始块级 dependencies。
func (c *converter) collectResources(resources []rawResource) error {
	for _, res := range resources {
		kind, err := res.Mode.ToStateKind()
		if err != nil {
			return errf.NewFromErr(errf.InvalidParameter, err)
		}
		if strings.TrimSpace(res.Type) == "" || strings.TrimSpace(res.Name) == "" {
			return errf.New(errf.InvalidParameter, "tfstate resource type and name are required")
		}

		resBlockAddr := buildResourceBlockAddr(res.Module, kind, res.Type, res.Name)
		provider, err := resolveProviderBinding(resBlockAddr, res.Provider, c.bindings)
		if err != nil {
			return err
		}

		for _, inst := range res.Instances {
			rec, err := c.buildInstance(res, kind, resBlockAddr, provider, inst)
			if err != nil {
				return err
			}
			if _, dup := c.stateMap[rec.BlockID]; dup {
				return errf.Newf(errf.InvalidParameter, "duplicate resource instance %q in tfstate", rec.BlockID)
			}
			c.stateMap[rec.BlockID] = rec
			if len(inst.Dependencies) > 0 {
				c.rawDepsByBlockID[rec.BlockID] = inst.Dependencies
			}
		}
	}
	return nil
}

// buildInstance 校验并转换单个tfstate中resource实例。
func (c *converter) buildInstance(res rawResource, kind enumor.IacStateKind, resBlockAddr string,
	provider *resolvedProvider, inst rawInstance) (*ConvertedState, error) {

	idxSuffix, err := formatIndexKey(inst.IndexKey)
	if err != nil {
		return nil, errf.Newf(errf.InvalidParameter, "resource %s: %v", resBlockAddr, err)
	}
	blockID := resBlockAddr + idxSuffix

	// 拦截损坏态（tainted）、未完成态（deposed）以及与同次 HCL import 块地址冲突的实例。
	if strings.EqualFold(strings.TrimSpace(inst.Status), tfstateStatusTainted) {
		return nil, errf.Newf(errf.InvalidParameter,
			"tainted instance %q is not supported, fix or untaint it in terraform before import", blockID)
	}
	if strings.TrimSpace(inst.Deposed) != "" {
		return nil, errf.Newf(errf.InvalidParameter,
			"deposed instance %q (key=%q) is not supported, complete terraform apply before import",
			blockID, inst.Deposed)
	}
	if _, conflict := c.importTargetSet[blockID]; conflict {
		return nil, errf.Newf(errf.InvalidParameter,
			"resource %q conflicts with HCL import block, remove duplicate import block before import", blockID)
	}

	// 要求 attributes 为非 null 的 JSON 对象（拒绝旧版 attributes_flat），identity 为可选 JSON 对象。
	attrs, err := decodeAttributesObject(blockID, inst.Attributes, inst.AttributesFlat)
	if err != nil {
		return nil, err
	}
	identity, err := decodeOptionalJSONObject(blockID, "identity", inst.Identity)
	if err != nil {
		return nil, err
	}

	return &ConvertedState{
		BlockID: blockID,
		Kind:    kind,
		Current: &iacstate.StateObject{
			Plugin:           provider.plugin,
			PluginInstanceID: provider.pluginInstanceID,
			Type:             res.Type,
			State:            attrs,
			Private:          inst.Private,
			Identity:         identity,
			ProviderConfig:   cloneMap(provider.providerConfig),
		},
	}, nil
}

// sortedRecords 按 block_id 字典序输出转换结果，确保分批落库顺序确定、测试可复现。
func (c *converter) sortedRecords() []*ConvertedState {
	blockIDs := make([]string, 0, len(c.stateMap))
	for blockID := range c.stateMap {
		blockIDs = append(blockIDs, blockID)
	}
	sort.Strings(blockIDs)

	records := make([]*ConvertedState, 0, len(blockIDs))
	for _, blockID := range blockIDs {
		records = append(records, c.stateMap[blockID])
	}
	return records
}

// buildResourceBlockAddr 拼装不含实例下标的块级资源地址（与 iacparser 输出格式对齐）。
//
// 举例：
//   - module="", kind="resource", type="tencentcloud_vpc", name="main" -> "tencentcloud_vpc.main"
//   - module=`module.net["gz"]`, kind="data", type="tencentcloud_vpc", name="main"
//     -> `module.net["gz"].data.tencentcloud_vpc.main`
func buildResourceBlockAddr(module string, kind enumor.IacStateKind, resType, resName string) string {
	var b strings.Builder
	if module != "" {
		b.WriteString(module)
		b.WriteByte('.')
	}
	if kind == enumor.IacStateKindData {
		b.WriteString("data.")
	}
	b.WriteString(resType)
	b.WriteByte('.')
	b.WriteString(resName)
	return b.String()
}

// formatIndexKey 将 .tfstate 实例的 index_key 格式化为标准地址后缀。
//   - nil        -> ""
//   - 整数 0     -> "[0]"
//   - 字符串 "gz" -> `["gz"]`（按标准双引号转义）
func formatIndexKey(indexKey any) (string, error) {
	if indexKey == nil {
		return "", nil
	}
	switch v := indexKey.(type) {
	case json.Number:
		i, err := v.Int64()
		if err != nil {
			return "", fmt.Errorf("invalid numeric index_key %q: %w", v.String(), err)
		}
		return fmt.Sprintf("[%d]", i), nil
	case string:
		return fmt.Sprintf("[%s]", strconv.Quote(v)), nil
	default:
		return "", fmt.Errorf("unsupported index_key type %T", indexKey)
	}
}

// decodeAttributesObject 解析实例的 attributes 字段为 JSON 对象，拒绝含旧版 attributes_flat 或为 null。
func decodeAttributesObject(blockID string, rawAttrs, rawFlat json.RawMessage) (map[string]any, error) {
	if flat := bytes.TrimSpace(rawFlat); len(flat) > 0 && !bytes.Equal(flat, []byte("null")) {
		return nil, errf.Newf(errf.InvalidParameter,
			"resource %q uses legacy attributes_flat format, upgrade tfstate to v4 before import", blockID)
	}

	attrs, err := decodeOptionalJSONObject(blockID, "attributes", rawAttrs)
	if err != nil {
		return nil, err
	}
	if attrs == nil {
		return nil, errf.Newf(errf.InvalidParameter, "resource %q attributes must be a non-null json object", blockID)
	}
	return attrs, nil
}

// decodeOptionalJSONObject 解析可选 JSON 对象字段（如 identity），为空或 null 时返回 nil。
func decodeOptionalJSONObject(blockID, fieldName string, raw json.RawMessage) (map[string]any, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, nil
	}
	if trimmed[0] != '{' {
		return nil, errf.Newf(errf.InvalidParameter, "resource %q %s must be a json object", blockID, fieldName)
	}
	var obj map[string]any
	if err := json.Unmarshal(trimmed, &obj); err != nil {
		return nil, errf.Newf(errf.InvalidParameter, "decode %s for %q failed: %v", fieldName, blockID, err)
	}
	return obj, nil
}
