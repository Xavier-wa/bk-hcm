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

// Package spec 提供 iac-server 业务视角下的 IaC Spec 上传、查询浏览、执行与异常残留清理能力。
package spec

import (
	"net/http"
	"time"

	"hcm/cmd/iac-server/logics/orchestrator"
	logicstate "hcm/cmd/iac-server/logics/state"
	"hcm/cmd/iac-server/service/capability"
	"hcm/pkg/api/core"
	coreiac "hcm/pkg/api/core/iac"
	dataiac "hcm/pkg/api/data-service/iac"
	"hcm/pkg/client"
	"hcm/pkg/criteria/enumor"
	"hcm/pkg/criteria/errf"
	"hcm/pkg/dal/dao/tools"
	"hcm/pkg/iam/auth"
	"hcm/pkg/kit"
	"hcm/pkg/logs"
	"hcm/pkg/rest"
)

type service struct {
	client          *client.ClientSet
	authorizer      auth.Authorizer
	cleaner         *specCleaner
	tfstateImporter *tfstateImporter
	orchestrator    orchestrator.Interface
}

// InitService 初始化并注册业务视角 IaC Spec 上传、查询浏览、执行及内部清理触发路由。
func InitService(cap *capability.Capability) {
	cleaner := newSpecCleaner(cap.ApiClient)
	resolver, err := logicstate.NewSchemaResolver(cap.ApiClient)
	if err != nil {
		logs.Warnf("init schema resolver in spec service failed, err: %v", err)
	}
	svc := &service{
		client:          cap.ApiClient,
		authorizer:      cap.Authorizer,
		cleaner:         cleaner,
		tfstateImporter: newTfstateImporter(cap.ApiClient, resolver, cleaner),
		orchestrator:    cap.Orchestrator,
	}

	h := rest.NewHandler()
	h.Add("UploadSpec", http.MethodPost, "/bizs/{bk_biz_id}/repository/{repository_id}/spec/upload", svc.UploadSpec)
	h.Add("ListSpec", http.MethodPost, "/bizs/{bk_biz_id}/repository/{repository_id}/specs/list", svc.ListSpec)
	h.Add("GetSpec", http.MethodGet, "/bizs/{bk_biz_id}/spec/{spec_id}", svc.GetSpec)
	h.Add("ListSpecNodes", http.MethodPost, "/bizs/{bk_biz_id}/spec/{spec_id}/nodes/list", svc.ListSpecNodes)
	h.Add("GetSpecNodeFile", http.MethodGet, "/bizs/{bk_biz_id}/spec/{spec_id}/node/{id}", svc.GetSpecNodeFile)
	h.Add("ExecuteSpec", http.MethodPost, "/bizs/{bk_biz_id}/repository/{repository_id}/spec/execute", svc.ExecuteSpec)

	h.Add("CleanExpiredSpecs", http.MethodPost,
		cap.Tasks[enumor.CronTaskIacSpecCleanup].GetURL(), svc.CleanExpiredSpecs)
	h.Load(cap.WebService)
}

// CleanExpiredSpecs 内部触发路由：立即执行一轮 IaC Spec 失败与超期残留清理，与定时任务共用同一实现。
func (svc *service) CleanExpiredSpecs(cts *rest.Contexts) (any, error) {
	if err := svc.cleaner.CleanExpiredAndFailed(cts.Kit); err != nil {
		return nil, err
	}
	return nil, nil
}

// getBizRepository 查询归属目标业务的仓库，不存在或跨业务统一返回 RecordNotFound。
func (svc *service) getBizRepository(kt *kit.Kit, bkBizID int64, repositoryID string) (*coreiac.IacRepository, error) {
	res, err := svc.client.DataService().Global.IacRepository.List(kt, &dataiac.IacRepositoryListReq{
		Filter: tools.ExpressionAnd(tools.RuleEqual("id", repositoryID), tools.RuleEqual("bk_biz_id", bkBizID)),
		Page:   &core.BasePage{Start: 0, Limit: 1},
	})
	if err != nil {
		logs.Errorf("get iac repository failed, err: %v, id: %s, bk_biz_id: %d, rid: %s",
			err, repositoryID, bkBizID, kt.Rid)
		return nil, err
	}
	if res == nil || len(res.Details) == 0 {
		return nil, errf.Newf(errf.RecordNotFound, "iac repository %s not found", repositoryID)
	}
	return &res.Details[0], nil
}

// getBizSpec 查询归属目标业务的 Spec 版本元数据，不存在或跨业务统一返回 RecordNotFound。
func (svc *service) getBizSpec(kt *kit.Kit, bkBizID int64, specID string) (*coreiac.IacSpec, error) {
	res, err := svc.client.DataService().Global.IacSpec.List(kt, &dataiac.IacSpecListReq{
		Filter: tools.ExpressionAnd(tools.RuleEqual("id", specID), tools.RuleEqual("bk_biz_id", bkBizID)),
		Page:   &core.BasePage{Start: 0, Limit: 1},
	})
	if err != nil {
		logs.Errorf("get iac spec failed, err: %v, spec_id: %s, bk_biz_id: %d, rid: %s",
			err, specID, bkBizID, kt.Rid)
		return nil, err
	}
	if res == nil || len(res.Details) == 0 {
		return nil, errf.Newf(errf.RecordNotFound, "iac spec %s not found", specID)
	}
	return &res.Details[0], nil
}

// isSpecExpired 判断 uploading 状态记录的 updated_at 是否早于 cutoff（无法解析时间时保守视为未超期）。
func isSpecExpired(sp *coreiac.IacSpec, cutoff time.Time) bool {
	if sp == nil || sp.Revision == nil || sp.Revision.UpdatedAt == "" {
		return false
	}
	layouts := []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02 15:04:05",
		"2006-01-02T15:04:05Z",
	}
	for _, layout := range layouts {
		if t, err := time.Parse(layout, sp.Revision.UpdatedAt); err == nil {
			return t.Before(cutoff)
		}
	}
	return false
}