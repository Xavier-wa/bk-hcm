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

package capability

import (
	"hcm/pkg/criteria/errf"
	"hcm/pkg/iam/auth"
	"hcm/pkg/iam/meta"
	"hcm/pkg/logs"
	"hcm/pkg/rest"
	"hcm/pkg/runtime/filter"
)

// ParseAndAuthorizeBiz 解析路径参数 bk_biz_id（必须 > 0）并校验调用方是否具备该业务的访问权限。
func ParseAndAuthorizeBiz(cts *rest.Contexts, authorizer auth.Authorizer) (int64, error) {
	bkBizID, err := cts.PathParameter("bk_biz_id").Int64()
	if err != nil {
		return 0, errf.NewFromErr(errf.InvalidParameter, err)
	}
	if bkBizID <= 0 {
		return 0, errf.New(errf.InvalidParameter, "bk_biz_id must be greater than 0")
	}

	if authorizer == nil {
		return 0, errf.New(errf.Aborted, "authorizer is not initialized")
	}
	authRes := meta.ResourceAttribute{
		Basic: &meta.Basic{
			Type:   meta.Biz,
			Action: meta.Access,
		},
		BizID: bkBizID,
	}
	if err := authorizer.AuthorizeWithPerm(cts.Kit, authRes); err != nil {
		logs.Errorf("authorize biz access failed, bk_biz_id: %d, err: %v, rid: %s", bkBizID, err, cts.Kit.Rid)
		return 0, err
	}
	return bkBizID, nil
}

// MergeAndFilter 将强制业务/资源隔离条件与用户自定义过滤表达式按 AND 合并。
func MergeAndFilter(baseRules []filter.RuleFactory, userFilter *filter.Expression) *filter.Expression {
	if userFilter == nil || len(userFilter.Rules) == 0 {
		return &filter.Expression{
			Op:    filter.And,
			Rules: baseRules,
		}
	}
	rules := make([]filter.RuleFactory, 0, len(baseRules)+1)
	rules = append(rules, baseRules...)
	rules = append(rules, userFilter)
	return &filter.Expression{
		Op:    filter.And,
		Rules: rules,
	}
}
