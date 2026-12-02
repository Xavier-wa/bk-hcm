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

// Package repository 提供 iac-server 业务视角下的 IaC 仓库创建、更新、分页查询与安全删除接口。
package repository

import (
	"net/http"
	"time"

	"hcm/cmd/iac-server/service/capability"
	"hcm/pkg/api/core"
	coreiac "hcm/pkg/api/core/iac"
	dataiac "hcm/pkg/api/data-service/iac"
	iacproto "hcm/pkg/api/iac-server"
	"hcm/pkg/cc"
	"hcm/pkg/client"
	"hcm/pkg/criteria/constant"
	"hcm/pkg/criteria/enumor"
	"hcm/pkg/criteria/errf"
	"hcm/pkg/dal/dao/tools"
	"hcm/pkg/iac/iacstate"
	"hcm/pkg/iam/auth"
	"hcm/pkg/kit"
	"hcm/pkg/logs"
	"hcm/pkg/rest"
	"hcm/pkg/runtime/filter"
)

type service struct {
	client     *client.ClientSet
	authorizer auth.Authorizer
}

// InitService 初始化并注册业务视角 IaC 仓库管理路由。
func InitService(cap *capability.Capability) {
	svc := &service{
		client:     cap.ApiClient,
		authorizer: cap.Authorizer,
	}

	h := rest.NewHandler()
	h.Add("CreateRepository", http.MethodPost, "/bizs/{bk_biz_id}/repository/create", svc.CreateRepository)
	h.Add("UpdateRepository", http.MethodPatch, "/bizs/{bk_biz_id}/repository/{repository_id}", svc.UpdateRepository)
	h.Add("ListRepository", http.MethodPost, "/bizs/{bk_biz_id}/repositories/list", svc.ListRepository)
	h.Add("DeleteRepository", http.MethodDelete, "/bizs/{bk_biz_id}/repository/{repository_id}", svc.DeleteRepository)
	h.Load(cap.WebService)
}

// CreateRepository 在指定业务下创建新的 IaC 仓库，并返回生成的仓库 ID。
func (svc *service) CreateRepository(cts *rest.Contexts) (any, error) {
	bkBizID, err := capability.ParseAndAuthorizeBiz(cts, svc.authorizer)
	if err != nil {
		return nil, err
	}

	req := new(iacproto.CreateRepositoryReq)
	if err := cts.DecodeInto(req); err != nil {
		logs.Errorf("create iac repository decode request failed, err: %v, rid: %s", err, cts.Kit.Rid)
		return nil, errf.NewFromErr(errf.DecodeRequestFailed, err)
	}
	if err := req.Validate(); err != nil {
		logs.Errorf("create iac repository validate request failed, err: %v, rid: %s", err, cts.Kit.Rid)
		return nil, errf.NewFromErr(errf.InvalidParameter, err)
	}

	res, err := svc.client.DataService().Global.IacRepository.BatchCreate(cts.Kit,
		&dataiac.IacRepositoryBatchCreateReq{
			Items: []dataiac.IacRepositoryCreateField{{
				BkBizID: bkBizID,
				Name:    req.Name,
				Memo:    req.Memo,
			}},
		})
	if err != nil {
		logs.Errorf("create iac repository via data-service failed, err: %v, bk_biz_id: %d, name: %s, rid: %s",
			err, bkBizID, req.Name, cts.Kit.Rid)
		return nil, preserveErrCode(err)
	}
	if res == nil || len(res.IDs) == 0 {
		return nil, errf.New(errf.Aborted, "create iac repository returned empty id")
	}

	return &core.CreateResult{ID: res.IDs[0]}, nil
}

// UpdateRepository 更新指定业务下 IaC 仓库的名称或备注，禁止跨业务修改。
func (svc *service) UpdateRepository(cts *rest.Contexts) (any, error) {
	bkBizID, err := capability.ParseAndAuthorizeBiz(cts, svc.authorizer)
	if err != nil {
		return nil, err
	}

	repositoryID := cts.PathParameter("repository_id").String()
	if len(repositoryID) == 0 {
		return nil, errf.New(errf.InvalidParameter, "repository_id is required")
	}

	req := new(iacproto.UpdateRepositoryReq)
	if err := cts.DecodeInto(req); err != nil {
		logs.Errorf("update iac repository decode request failed, err: %v, rid: %s", err, cts.Kit.Rid)
		return nil, errf.NewFromErr(errf.DecodeRequestFailed, err)
	}
	if err := req.Validate(); err != nil {
		logs.Errorf("update iac repository validate request failed, err: %v, rid: %s", err, cts.Kit.Rid)
		return nil, errf.NewFromErr(errf.InvalidParameter, err)
	}

	// 校验仓库存在且归属路径指定的 bk_biz_id，拦截跨业务更新。
	if _, err := svc.getBizRepository(cts.Kit, bkBizID, repositoryID); err != nil {
		return nil, err
	}

	updateField := dataiac.IacRepositoryUpdateField{
		ID:   repositoryID,
		Memo: req.Memo,
	}
	if req.Name != nil {
		updateField.Name = *req.Name
	}

	err = svc.client.DataService().Global.IacRepository.BatchUpdate(cts.Kit, &dataiac.IacRepositoryBatchUpdateReq{
		Items: []dataiac.IacRepositoryUpdateField{updateField},
	})
	if err != nil {
		logs.Errorf("update iac repository via data-service failed, err: %v, id: %s, rid: %s",
			err, repositoryID, cts.Kit.Rid)
		return nil, preserveErrCode(err)
	}
	return nil, nil
}

// ListRepository 分页查询指定业务下的 IaC 仓库元数据列表，强制附加路径 bk_biz_id 隔离条件。
func (svc *service) ListRepository(cts *rest.Contexts) (any, error) {
	bkBizID, err := capability.ParseAndAuthorizeBiz(cts, svc.authorizer)
	if err != nil {
		return nil, err
	}

	req := new(iacproto.ListRepositoryReq)
	if err := cts.DecodeInto(req); err != nil {
		logs.Errorf("list iac repository decode request failed, err: %v, rid: %s", err, cts.Kit.Rid)
		return nil, errf.NewFromErr(errf.DecodeRequestFailed, err)
	}
	if err := req.Validate(); err != nil {
		logs.Errorf("list iac repository validate request failed, err: %v, rid: %s", err, cts.Kit.Rid)
		return nil, errf.NewFromErr(errf.InvalidParameter, err)
	}

	expr := capability.MergeAndFilter([]filter.RuleFactory{tools.RuleEqual("bk_biz_id", bkBizID)}, req.Filter)
	res, err := svc.client.DataService().Global.IacRepository.List(cts.Kit, &dataiac.IacRepositoryListReq{
		Filter: expr,
		Page:   req.Page,
	})
	if err != nil {
		logs.Errorf("list iac repository via data-service failed, err: %v, bk_biz_id: %d, rid: %s",
			err, bkBizID, cts.Kit.Rid)
		return nil, preserveErrCode(err)
	}

	if req.Page.Count {
		return &iacproto.ListRepositoryResp{Count: res.Count}, nil
	}
	return &iacproto.ListRepositoryResp{Details: res.Details}, nil
}

// DeleteRepository 在完成受管状态保护与未超期上传中版本检查后，按节点 -> 版本 -> 仓库顺序分批级联删除。
func (svc *service) DeleteRepository(cts *rest.Contexts) (any, error) {
	bkBizID, err := capability.ParseAndAuthorizeBiz(cts, svc.authorizer)
	if err != nil {
		return nil, err
	}

	repositoryID := cts.PathParameter("repository_id").String()
	if len(repositoryID) == 0 {
		return nil, errf.New(errf.InvalidParameter, "repository_id is required")
	}

	// 1. 校验仓库存在且归属目标业务。
	if _, err := svc.getBizRepository(cts.Kit, bkBizID, repositoryID); err != nil {
		return nil, err
	}

	// 2. 保护一：存在已生效受管资源状态时拒绝删除。
	stateMgr, err := iacstate.NewStateManager(svc.client.DataService())
	if err != nil {
		logs.Errorf("init iac state manager failed, err: %v, rid: %s", err, cts.Kit.Rid)
		return nil, errf.NewFromErr(errf.Aborted, err)
	}
	states, err := stateMgr.GetRepositoryStates(cts.Kit, repositoryID, nil)
	if err != nil {
		logs.Errorf("get repository states failed, err: %v, repository_id: %s, rid: %s",
			err, repositoryID, cts.Kit.Rid)
		return nil, errf.NewFromErr(errf.Aborted, err)
	}
	if len(states) > 0 {
		return nil, errf.Newf(errf.InvalidParameter,
			"cannot delete repository %s: %d active managed states exist", repositoryID, len(states))
	}

	// 3. 保护二：存在未超期的 uploading 版本时拒绝删除。
	hasActiveUploading, err := svc.hasUnexpiredUploadingSpec(cts.Kit, repositoryID)
	if err != nil {
		return nil, err
	}
	if hasActiveUploading {
		return nil, errf.Newf(errf.Aborted,
			"cannot delete repository %s: an active spec upload is in progress", repositoryID)
	}

	// 4. 上游编排级联清理：先分批删 iac_spec_node，再分批删 iac_spec，最后删 iac_repository。
	if err := svc.deleteAllRepoSpecNodes(cts.Kit, repositoryID); err != nil {
		return nil, err
	}
	if err := svc.deleteAllRepoSpecs(cts.Kit, repositoryID); err != nil {
		return nil, err
	}
	err = svc.client.DataService().Global.IacRepository.BatchDelete(cts.Kit, &dataiac.IacRepositoryBatchDeleteReq{
		Filter: tools.ExpressionAnd(tools.RuleEqual("id", repositoryID), tools.RuleEqual("bk_biz_id", bkBizID)),
	})
	if err != nil {
		logs.Errorf("delete iac repository failed, err: %v, id: %s, rid: %s", err, repositoryID, cts.Kit.Rid)
		return nil, preserveErrCode(err)
	}

	logs.Infof("delete iac repository success, id: %s, bk_biz_id: %d, rid: %s", repositoryID, bkBizID, cts.Kit.Rid)
	return nil, nil
}

// getBizRepository 查询指定业务下的仓库元数据，不存在或跨业务统一返回 RecordNotFound。
func (svc *service) getBizRepository(kt *kit.Kit, bkBizID int64, repositoryID string) (*coreiac.IacRepository, error) {
	res, err := svc.client.DataService().Global.IacRepository.List(kt, &dataiac.IacRepositoryListReq{
		Filter: tools.ExpressionAnd(tools.RuleEqual("id", repositoryID), tools.RuleEqual("bk_biz_id", bkBizID)),
		Page:   &core.BasePage{Start: 0, Limit: 1},
	})
	if err != nil {
		logs.Errorf("get iac repository failed, err: %v, id: %s, bk_biz_id: %d, rid: %s",
			err, repositoryID, bkBizID, kt.Rid)
		return nil, preserveErrCode(err)
	}
	if res == nil || len(res.Details) == 0 {
		return nil, errf.Newf(errf.RecordNotFound, "iac repository %s not found", repositoryID)
	}
	return &res.Details[0], nil
}

// hasUnexpiredUploadingSpec 检查仓库是否存在更新时间在 uploadingExpireSec 以内的 uploading 版本。
func (svc *service) hasUnexpiredUploadingSpec(kt *kit.Kit, repositoryID string) (bool, error) {
	expireSec := cc.IacServer().IacSpec.UploadingExpireSec
	if expireSec <= 0 {
		expireSec = constant.DefaultIacSpecUploadingExpireSec
	}
	cutoff := time.Now().Add(-time.Duration(expireSec) * time.Second)

	res, err := svc.client.DataService().Global.IacSpec.List(kt, &dataiac.IacSpecListReq{
		Filter: tools.ExpressionAnd(
			tools.RuleEqual("repository_id", repositoryID),
			tools.RuleEqual("status", enumor.IacSpecStatusUploading),
		),
		Page: &core.BasePage{Start: 0, Limit: core.DefaultMaxPageLimit},
	})
	if err != nil {
		logs.Errorf("list uploading iac specs failed, err: %v, repository_id: %s, rid: %s",
			err, repositoryID, kt.Rid)
		return false, preserveErrCode(err)
	}
	if res == nil || len(res.Details) == 0 {
		return false, nil
	}

	for i := range res.Details {
		if !isSpecExpired(&res.Details[i], cutoff) {
			return true, nil
		}
	}
	return false, nil
}

// isSpecExpired 判断 uploading 状态的 Spec 记录是否早于 cutoff（无法解析时间时保守视为未超期）。
func isSpecExpired(spec *coreiac.IacSpec, cutoff time.Time) bool {
	if spec == nil || spec.Revision == nil || spec.Revision.UpdatedAt == "" {
		return false
	}
	updatedAt, err := parseRevisionTime(spec.Revision.UpdatedAt)
	if err != nil {
		return false
	}
	return updatedAt.Before(cutoff)
}

// parseRevisionTime 兼容解析 DB Revision 字段常见的 RFC3339 与标准时间戳格式。
func parseRevisionTime(raw string) (time.Time, error) {
	layouts := []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02 15:04:05",
		"2006-01-02T15:04:05Z",
	}
	for _, layout := range layouts {
		if t, err := time.Parse(layout, raw); err == nil {
			return t, nil
		}
	}
	return time.Time{}, errf.Newf(errf.InvalidParameter, "invalid revision time %q", raw)
}

// deleteAllRepoSpecNodes 按批（每批最多 100 行）删除目标仓库下的全部 iac_spec_node 记录。
func (svc *service) deleteAllRepoSpecNodes(kt *kit.Kit, repositoryID string) error {
	for {
		res, err := svc.client.DataService().Global.IacSpecNode.List(kt, &dataiac.IacSpecNodeListReq{
			Fields: []string{"id"},
			Filter: tools.EqualExpression("repository_id", repositoryID),
			Page:   &core.BasePage{Start: 0, Limit: constant.BatchOperationMaxLimit},
		})
		if err != nil {
			logs.Errorf("list iac spec node ids for delete failed, err: %v, repository_id: %s, rid: %s",
				err, repositoryID, kt.Rid)
			return preserveErrCode(err)
		}
		if res == nil || len(res.Details) == 0 {
			return nil
		}

		ids := make([]string, 0, len(res.Details))
		for i := range res.Details {
			ids = append(ids, res.Details[i].ID)
		}
		err = svc.client.DataService().Global.IacSpecNode.BatchDelete(kt, &dataiac.IacSpecNodeBatchDeleteReq{
			Filter: tools.ContainersExpression("id", ids),
		})
		if err != nil {
			logs.Errorf("batch delete iac spec nodes failed, err: %v, repository_id: %s, count: %d, rid: %s",
				err, repositoryID, len(ids), kt.Rid)
			return preserveErrCode(err)
		}
		if len(res.Details) < constant.BatchOperationMaxLimit {
			return nil
		}
	}
}

// deleteAllRepoSpecs 按批（每批最多 100 行）删除目标仓库下的全部 iac_spec 记录。
func (svc *service) deleteAllRepoSpecs(kt *kit.Kit, repositoryID string) error {
	for {
		res, err := svc.client.DataService().Global.IacSpec.List(kt, &dataiac.IacSpecListReq{
			Fields: []string{"id"},
			Filter: tools.EqualExpression("repository_id", repositoryID),
			Page:   &core.BasePage{Start: 0, Limit: constant.BatchOperationMaxLimit},
		})
		if err != nil {
			logs.Errorf("list iac spec ids for delete failed, err: %v, repository_id: %s, rid: %s",
				err, repositoryID, kt.Rid)
			return preserveErrCode(err)
		}
		if res == nil || len(res.Details) == 0 {
			return nil
		}

		ids := make([]string, 0, len(res.Details))
		for i := range res.Details {
			ids = append(ids, res.Details[i].ID)
		}
		err = svc.client.DataService().Global.IacSpec.BatchDelete(kt, &dataiac.IacSpecBatchDeleteReq{
			Filter: tools.ContainersExpression("id", ids),
		})
		if err != nil {
			logs.Errorf("batch delete iac specs failed, err: %v, repository_id: %s, count: %d, rid: %s",
				err, repositoryID, len(ids), kt.Rid)
			return preserveErrCode(err)
		}
		if len(res.Details) < constant.BatchOperationMaxLimit {
			return nil
		}
	}
}

// preserveErrCode 若错误已为带业务错误码的 errf.ErrorF 则原样返回，否则包装为 Aborted。
func preserveErrCode(err error) error {
	if err == nil {
		return nil
	}
	if _, ok := err.(*errf.ErrorF); ok {
		return err
	}
	return errf.NewFromErr(errf.Aborted, err)
}
