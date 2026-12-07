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

package spec

import (
	"hcm/cmd/iac-server/logics/orchestrator"
	"hcm/cmd/iac-server/service/capability"
	"hcm/pkg/api/core"
	coreiac "hcm/pkg/api/core/iac"
	dataiac "hcm/pkg/api/data-service/iac"
	iacproto "hcm/pkg/api/iac-server"
	"hcm/pkg/criteria/enumor"
	"hcm/pkg/criteria/errf"
	"hcm/pkg/dal/dao/tools"
	"hcm/pkg/iac/iacspec"
	"hcm/pkg/iacparser"
	"hcm/pkg/kit"
	"hcm/pkg/logs"
	"hcm/pkg/rest"
)

// specExecutor 封装单次 Spec 执行请求的上下文与阶段产物（每次请求独立创建，天然并发安全）。
type specExecutor struct {
	svc          *service
	bkBizID      int64
	repositoryID string
	req          *iacproto.ExecuteSpecReq

	spec    *coreiac.IacSpec
	modules map[string]map[string][]byte
}

// newExecutor 为单次执行请求创建独立的 specExecutor 实例。
func (svc *service) newExecutor(bkBizID int64, repositoryID string, req *iacproto.ExecuteSpecReq) *specExecutor {
	return &specExecutor{
		svc:          svc,
		bkBizID:      bkBizID,
		repositoryID: repositoryID,
		req:          req,
	}
}

// ExecuteSpec 按已上传版本号触发 Spec 执行：校验业务权限、仓库归属、status=uploaded 及无并发运行任务，
// 沿目录树 children_node_ids 还原模块源码并调用 iacparser.Parse，随后提交 DAG 编排并回写最近执行记录。
func (svc *service) ExecuteSpec(cts *rest.Contexts) (any, error) {
	bkBizID, err := capability.ParseAndAuthorizeBiz(cts, svc.authorizer)
	if err != nil {
		return nil, err
	}

	repositoryID := cts.PathParameter("repository_id").String()
	if len(repositoryID) == 0 {
		return nil, errf.New(errf.InvalidParameter, "repository_id is required")
	}

	req := new(iacproto.ExecuteSpecReq)
	if err := cts.DecodeInto(req); err != nil {
		logs.Errorf("execute iac spec decode request failed, err: %v, rid: %s", err, cts.Kit.Rid)
		return nil, errf.NewFromErr(errf.DecodeRequestFailed, err)
	}
	if err := req.Validate(); err != nil {
		logs.Errorf("execute iac spec validate request failed, err: %v, rid: %s", err, cts.Kit.Rid)
		return nil, errf.NewFromErr(errf.InvalidParameter, err)
	}

	if _, err := svc.getBizRepository(cts.Kit, bkBizID, repositoryID); err != nil {
		return nil, err
	}

	return svc.newExecutor(bkBizID, repositoryID, req).Execute(cts.Kit)
}

// Execute 按 loadUploadedSpec -> checkNoActiveRun -> restoreModules -> parseSpec -> orchestrator.Execute
// 顺序驱动单次 Spec 执行，提交成功后回写 iac_spec.last_run_id 与 iac_repository.last_exec_version。
func (e *specExecutor) Execute(kt *kit.Kit) (*iacproto.ExecuteSpecResp, error) {
	if err := e.loadUploadedSpec(kt); err != nil {
		return nil, err
	}
	if err := checkNoActiveRun(kt, e.svc.client, e.repositoryID); err != nil {
		return nil, err
	}
	if err := e.restoreModules(kt); err != nil {
		return nil, err
	}
	parseRes, err := e.parseSpec(kt)
	if err != nil {
		return nil, err
	}

	mode := e.req.Mode
	if mode == "" {
		mode = enumor.RunModePlanAndApply
	}

	execResp, err := e.svc.orchestrator.Execute(kt, &orchestrator.ExecuteReq{
		BkBizID:      e.bkBizID,
		RepositoryID: e.repositoryID,
		SpecID:       e.spec.ID,
		SpecVersion:  e.spec.Version,
		Mode:         mode,
		Blocks:       parseRes.Blocks,
	})
	if err != nil {
		logs.Errorf("submit iac spec execution failed, err: %v, repository_id: %s, spec_id: %s, version: %s, rid: %s",
			err, e.repositoryID, e.spec.ID, e.spec.Version, kt.Rid)
		return nil, err
	}

	e.recordLastExecution(kt, execResp.RunID)

	return &iacproto.ExecuteSpecResp{
		RunID:                execResp.RunID,
		Phase:                execResp.Phase,
		RepositoryID:         e.repositoryID,
		SpecID:               e.spec.ID,
		Version:              e.spec.Version,
		PlanTaskManagementID: execResp.PlanTaskManagementID,
		PlanFlowID:           execResp.PlanFlowID,
	}, nil
}

// recordLastExecution 在编排提交成功后回写 iac_spec.last_run_id 与 iac_repository.last_exec_version；
// 因执行任务已入库并异步推进，回写失败仅记录告警日志而不中断响应返回。
func (e *specExecutor) recordLastExecution(kt *kit.Kit, runID string) {
	err := e.svc.client.DataService().Global.IacSpec.BatchUpdate(kt, &dataiac.IacSpecBatchUpdateReq{
		Items: []dataiac.IacSpecUpdateField{{
			ID:        e.spec.ID,
			LastRunID: runID,
		}},
	})
	if err != nil {
		logs.Warnf("update iac spec last_run_id failed, err: %v, spec_id: %s, run_id: %s, rid: %s",
			err, e.spec.ID, runID, kt.Rid)
	}

	err = e.svc.client.DataService().Global.IacRepository.BatchUpdate(kt, &dataiac.IacRepositoryBatchUpdateReq{
		Items: []dataiac.IacRepositoryUpdateField{{
			ID:              e.repositoryID,
			LastExecVersion: e.spec.Version,
		}},
	})
	if err != nil {
		logs.Warnf("update iac repository last_exec_version failed, err: %v, repository_id: %s, version: %s, rid: %s",
			err, e.repositoryID, e.spec.Version, kt.Rid)
	}
}

// loadUploadedSpec 按 (bk_biz_id, repository_id, version) 定位目标 Spec 并确认其已处于 uploaded 状态。
func (e *specExecutor) loadUploadedSpec(kt *kit.Kit) error {
	res, err := e.svc.client.DataService().Global.IacSpec.List(kt, &dataiac.IacSpecListReq{
		Filter: tools.ExpressionAnd(
			tools.RuleEqual("bk_biz_id", e.bkBizID),
			tools.RuleEqual("repository_id", e.repositoryID),
			tools.RuleEqual("version", e.req.Version),
		),
		Page: &core.BasePage{Start: 0, Limit: 1},
	})
	if err != nil {
		logs.Errorf("get iac spec by version failed, err: %v, repository_id: %s, version: %s, rid: %s",
			err, e.repositoryID, e.req.Version, kt.Rid)
		return err
	}
	if res == nil || len(res.Details) == 0 {
		return errf.Newf(errf.RecordNotFound, "iac spec version %q not found", e.req.Version)
	}

	sp := &res.Details[0]
	if sp.Status != enumor.IacSpecStatusUploaded {
		return errf.Newf(errf.InvalidParameter,
			"iac spec version %q status is %s, only uploaded version can be executed", e.req.Version, sp.Status)
	}
	e.spec = sp
	return nil
}

// restoreModules 分页拉取该版本全部节点，并从 level=0 根节点沿 children_node_ids 还原模块源码。
func (e *specExecutor) restoreModules(kt *kit.Kit) error {
	allNodes, err := e.listAllSpecNodes(kt)
	if err != nil {
		return err
	}
	modules, err := iacspec.RestoreModulesFromNodes(allNodes)
	if err != nil {
		logs.Errorf("restore modules from spec nodes failed, err: %v, spec_id: %s, rid: %s",
			err, e.spec.ID, kt.Rid)
		return err
	}
	e.modules = modules
	return nil
}

// listAllSpecNodes 分页拉取目标 spec_id 的全部目录与文件节点（含正文 content）。
func (e *specExecutor) listAllSpecNodes(kt *kit.Kit) ([]coreiac.IacSpecNode, error) {
	result := make([]coreiac.IacSpecNode, 0)
	var start uint32
	for {
		res, err := e.svc.client.DataService().Global.IacSpecNode.List(kt, &dataiac.IacSpecNodeListReq{
			Filter: tools.EqualExpression("spec_id", e.spec.ID),
			Page:   &core.BasePage{Start: start, Limit: core.DefaultMaxPageLimit},
		})
		if err != nil {
			logs.Errorf("list all spec nodes failed, err: %v, spec_id: %s, rid: %s", err, e.spec.ID, kt.Rid)
			return nil, err
		}
		if res == nil || len(res.Details) == 0 {
			break
		}
		result = append(result, res.Details...)
		if uint(len(res.Details)) < core.DefaultMaxPageLimit {
			break
		}
		start += uint32(core.DefaultMaxPageLimit)
	}
	return result, nil
}

// parseSpec 调用 iacparser.Parse 展开多模块与变量绑定（缺失必填变量由解析器返回 missing required variable）。
func (e *specExecutor) parseSpec(kt *kit.Kit) (*iacparser.ParseResult, error) {
	parseRes, err := iacparser.NewParser().Parse(&iacparser.ParseReq{
		Modules: e.modules,
		Vars:    e.req.Vars,
	})
	if err != nil {
		logs.Errorf("parse iac spec for execution failed, err: %v, spec_id: %s, version: %s, rid: %s",
			err, e.spec.ID, e.req.Version, kt.Rid)
		return nil, errf.Newf(errf.InvalidParameter, "parse spec failed: %v", err)
	}
	logs.Infof("parse iac spec for execution success, spec_id: %s, version: %s, blocks: %d, rid: %s",
		e.spec.ID, e.req.Version, len(parseRes.Blocks), kt.Rid)
	return parseRes, nil
}
