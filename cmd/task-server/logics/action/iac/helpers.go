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
	"fmt"

	taskserver "hcm/pkg/api/task-server"
	"hcm/pkg/iacparser"
	"hcm/pkg/kit"
	cvt "hcm/pkg/tools/converter"
	toolsjson "hcm/pkg/tools/json"
)

// evalPendingExprsFromState 从状态库读取上游真实输出，一次性全量求值待决表达式，任一报错即中断。
func (a ActionIaCApplyNode) evalPendingExprsFromState(kt *kit.Kit, param *taskserver.ApplyNodeTaskParam,
	config map[string]any, pendingExprs map[string]string) (map[string]any, error) {

	if len(pendingExprs) == 0 {
		return config, nil
	}
	depStates, err := a.stateMgr.GetDependencyStates(kt, param.RepositoryID, param.Block.DependsOn)
	if err != nil {
		return nil, fmt.Errorf("load dependency states failed: %w", err)
	}
	// TODO: 待 iacparser.EvalBlock 返回 *EvalResult{Config, UnknownPaths} 后，
	// Apply 阶段若 len(evalRes.UnknownPaths) > 0 说明上游状态或求值异常，应直接返回错误中断执行。
	return iacparser.NewParser().EvalBlock(&iacparser.EvalReq{
		Config:           config,
		PendingExprs:     pendingExprs,
		DependencyStates: depStates,
	})
}

// deepEqualJSON 按规范化 JSON 字符串（按键排序）比对两个值，避免 int/float64 反序列化类型差异导致误判。
func deepEqualJSON(a, b any) bool {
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
