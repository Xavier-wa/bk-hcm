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

package actioniac

import (
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"

	proto "hcm/pkg/api/hc-service/iac-plugin"
	taskserver "hcm/pkg/api/task-server"
	"hcm/pkg/criteria/errf"
	"hcm/pkg/iac/specialvalue"
	"hcm/pkg/iacparser"
	"hcm/pkg/kit"
	cvt "hcm/pkg/tools/converter"
	toolsjson "hcm/pkg/tools/json"
)

// evalPendingExprsFromState 从状态库读取上游真实输出，一次性全量求值待决表达式；任一报错或存在 unknown 路径即阻断。
func (a ActionIaCApplyNode) evalPendingExprsFromState(kt *kit.Kit, param *taskserver.ApplyNodeTaskParam,
	config map[string]any, pendingExprs map[string]string) (map[string]any, error) {

	if len(config) == 0 && len(pendingExprs) == 0 {
		return config, nil
	}
	var depStates map[string]map[string]any
	if len(pendingExprs) > 0 {
		var err error
		depStates, err = a.stateMgr.GetDependencyStates(kt, param.RepositoryID, param.Block.DependsOn)
		if err != nil {
			return nil, fmt.Errorf("load dependency states failed: %w", err)
		}
	}
	evalRes, err := iacparser.NewParser().EvalBlock(&iacparser.EvalReq{
		Config:           config,
		PendingExprs:     pendingExprs,
		DependencyStates: depStates,
	})
	if err != nil {
		return nil, err
	}
	if len(evalRes.UnknownPaths) > 0 {
		return nil, fmt.Errorf("apply config contains unknown values at paths: %s",
			strings.Join(evalRes.UnknownPaths, ", "))
	}
	return evalRes.Config, nil
}

// deepEqualJSON 按规范化 JSON 字符串（按键排序）比对两个值；任一侧包含 unknown 时一律判不相等。
func deepEqualJSON(a, b any) bool {
	if specialvalue.ContainsUnknown(a) || specialvalue.ContainsUnknown(b) {
		return false
	}
	na := cvt.NormalizeNil(a)
	nb := cvt.NormalizeNil(b)
	if na == nil || nb == nil {
		return na == nil && nb == nil
	}
	sa, errA := toolsjson.MarshalToString(na)
	sb, errB := toolsjson.MarshalToString(nb)
	if errA != nil || errB != nil {
		return fmt.Sprintf("%v", na) == fmt.Sprintf("%v", nb)
	}
	return sa == sb
}

func blockCommonInstanceReq(block *iacparser.Block) proto.CommonInstanceReq {
	return proto.CommonInstanceReq{
		Plugin:           block.Plugin,
		PluginInstanceID: block.PluginInstanceID,
		TypeName:         block.TypeName,
		ProviderConfig:   block.ProviderConfig,
	}
}

func extractImportID(evalConfig map[string]any) (string, error) {
	rawID, exists := evalConfig["import_id"]
	if !exists || rawID == nil {
		return "", errf.New(errf.InvalidParameter, "block.config.import_id must be a non-empty string")
	}
	importID, ok := formatPrimitiveImportID(rawID)
	if !ok || strings.TrimSpace(importID) == "" {
		return "", errf.New(errf.InvalidParameter, "block.config.import_id must be a non-empty string")
	}
	return importID, nil
}

// formatPrimitiveImportID 将 string、number、bool 按 Terraform 隐式规则转为字符串，集合/对象等其他类型返回 false。
func formatPrimitiveImportID(raw any) (string, bool) {
	var f float64
	bitSize := 64
	switch v := raw.(type) {
	case string:
		return v, true
	case bool, int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64:
		return fmt.Sprint(v), true
	case float32:
		f, bitSize = float64(v), 32
	case float64:
		f = v
	case json.Number:
		if _, err := v.Int64(); err == nil {
			return v.String(), true
		}
		parsed, err := v.Float64()
		if err != nil {
			return "", false
		}
		f = parsed
	default:
		return "", false
	}
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return "", false
	}
	return strconv.FormatFloat(f, 'f', -1, bitSize), true
}
