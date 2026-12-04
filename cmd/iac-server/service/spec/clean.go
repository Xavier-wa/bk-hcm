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
	"time"

	"hcm/pkg/api/core"
	coreiac "hcm/pkg/api/core/iac"
	dataiac "hcm/pkg/api/data-service/iac"
	"hcm/pkg/cc"
	"hcm/pkg/client"
	"hcm/pkg/criteria/constant"
	"hcm/pkg/criteria/enumor"
	"hcm/pkg/criteria/errf"
	"hcm/pkg/dal/dao/tools"
	"hcm/pkg/kit"
	"hcm/pkg/logs"
)

// specCleaner 负责 IaC Spec 失败与超期数据（节点、暂存状态及主记录）的幂等回收。
type specCleaner struct {
	client *client.ClientSet
}

// newSpecCleaner 创建 Spec 清理器实例。
func newSpecCleaner(cli *client.ClientSet) *specCleaner {
	return &specCleaner{client: cli}
}

// CleanExpiredAndFailedSpecs 扫描全量 upload_failed 与超期的 uploading 记录并幂等清理其残留数据。
func CleanExpiredAndFailedSpecs(kt *kit.Kit, cli *client.ClientSet) error {
	return newSpecCleaner(cli).CleanExpiredAndFailed(kt)
}

// CleanExpiredAndFailed 扫描全量 upload_failed 与超期 uploading 记录并逐条回收；
// 单条失败记录 Warnf 后跳过，不影响其余记录清理。
func (c *specCleaner) CleanExpiredAndFailed(kt *kit.Kit) error {
	if c == nil || c.client == nil || c.client.DataService() == nil || c.client.DataService().Global == nil {
		logs.Errorf("clean expired iac specs failed, data-service client is nil, rid: %s", kt.Rid)
		return nil
	}

	cfg := cc.IacServer().IacSpec
	cutoff := time.Now().Add(-time.Duration(cfg.UploadingExpireSec) * time.Second)

	candidates, err := c.listCandidates(kt)
	if err != nil {
		logs.Errorf("list cleanup candidate iac specs failed, err: %v, rid: %s", err, kt.Rid)
		return err
	}

	cleanedCount := 0
	for i := range candidates {
		sp := &candidates[i]
		// 未超期的 uploading 版本属于正常上传中，必须跳过。
		if sp.Status == enumor.IacSpecStatusUploading && !isSpecExpired(sp, cutoff) {
			continue
		}
		if err := c.CleanSingle(kt, sp); err != nil {
			logs.Warnf("cleanup single iac spec residue failed, skip, spec_id: %s, status: %s, err: %v, rid: %s",
				sp.ID, sp.Status, err, kt.Rid)
			continue
		}
		cleanedCount++
	}

	logs.Infof("clean expired and failed iac specs success, candidates: %d, cleaned: %d, rid: %s",
		len(candidates), cleanedCount, kt.Rid)
	return nil
}

// CleanSingle 清理单个失败或超期 Spec 版本的全部残留数据：
// 对超期 uploading 记录先通过 CAS 原子切换为 upload_failed（若状态已变化则中止清理），
// 再删除节点与暂存 iac_state（不触碰已生效状态），最后仅在 status=upload_failed 条件下删除 iac_spec 主记录。
func (c *specCleaner) CleanSingle(kt *kit.Kit, sp *coreiac.IacSpec) error {
	if sp == nil || sp.ID == "" {
		return nil
	}

	if sp.Status == enumor.IacSpecStatusUploading {
		err := c.client.DataService().Global.IacSpec.BatchUpdate(kt, &dataiac.IacSpecBatchUpdateReq{
			Items: []dataiac.IacSpecUpdateField{{
				ID:             sp.ID,
				ExpectedStatus: enumor.IacSpecStatusUploading,
				Status:         enumor.IacSpecStatusUploadFailed,
			}},
		})
		if err != nil {
			if ef := errf.Error(err); ef != nil && ef.Code == errf.RecordNotUpdate {
				// 状态已变化（可能已被并发清理、或原上传刚好转正为 uploaded），属于正常并发跳过，
				// 返回 nil 避免误中断调用方的正常上传流程（若同版本已转正，后续建占位记录会由唯一索引兜底拦截）。
				logs.Warnf("skip cleaning expired uploading spec because status changed, spec_id: %s, rid: %s",
					sp.ID, kt.Rid)
				return nil
			}
			logs.Errorf("mark expired uploading spec as upload_failed failed, err: %v, spec_id: %s, rid: %s",
				err, sp.ID, kt.Rid)
			return err
		}
	}

	if err := c.deleteNodesBySpecID(kt, sp.ID); err != nil {
		return err
	}
	if err := c.deleteStagingStatesBySpecID(kt, sp.ID); err != nil {
		return err
	}

	err := c.client.DataService().Global.IacSpec.BatchDelete(kt, &dataiac.IacSpecBatchDeleteReq{
		Filter: tools.ExpressionAnd(
			tools.RuleEqual("id", sp.ID),
			tools.RuleEqual("status", enumor.IacSpecStatusUploadFailed),
		),
	})
	if err != nil {
		logs.Errorf("delete iac spec record failed, err: %v, spec_id: %s, rid: %s", err, sp.ID, kt.Rid)
		return err
	}
	return nil
}

// MarkFailedAndClean 将本次 iac_spec 置为 upload_failed 并即时删除已写入的节点与暂存 iac_state，
// 保留失败主记录供追溯或后续巡检回收。
func (c *specCleaner) MarkFailedAndClean(kt *kit.Kit, specID string) {
	if specID == "" || c == nil || c.client == nil || c.client.DataService() == nil ||
		c.client.DataService().Global == nil {
		return
	}

	err := c.client.DataService().Global.IacSpec.BatchUpdate(kt, &dataiac.IacSpecBatchUpdateReq{
		Items: []dataiac.IacSpecUpdateField{{
			ID:     specID,
			Status: enumor.IacSpecStatusUploadFailed,
		}},
	})
	if err != nil {
		logs.Warnf("mark spec upload_failed during immediate cleanup failed, spec_id: %s, err: %v, rid: %s",
			specID, err, kt.Rid)
	}

	if err := c.deleteNodesBySpecID(kt, specID); err != nil {
		logs.Warnf("delete spec nodes during immediate cleanup failed, spec_id: %s, err: %v, rid: %s",
			specID, err, kt.Rid)
	}
	if err := c.deleteStagingStatesBySpecID(kt, specID); err != nil {
		logs.Warnf("delete staging states during immediate cleanup failed, spec_id: %s, err: %v, rid: %s",
			specID, err, kt.Rid)
	}
}

// listCandidates 分页查询全量处于 upload_failed 或 uploading 状态的 iac_spec 记录。
func (c *specCleaner) listCandidates(kt *kit.Kit) ([]coreiac.IacSpec, error) {
	expr := tools.ContainersExpression("status", []string{
		string(enumor.IacSpecStatusUploadFailed),
		string(enumor.IacSpecStatusUploading),
	})

	result := make([]coreiac.IacSpec, 0)
	var start uint32
	for {
		res, err := c.client.DataService().Global.IacSpec.List(kt, &dataiac.IacSpecListReq{
			Filter: expr,
			Page:   &core.BasePage{Start: start, Limit: core.DefaultMaxPageLimit},
		})
		if err != nil {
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

// deleteNodesBySpecID 按批（每批最多 100 行）删除指定 spec_id 下的全部 iac_spec_node。
func (c *specCleaner) deleteNodesBySpecID(kt *kit.Kit, specID string) error {
	for {
		res, err := c.client.DataService().Global.IacSpecNode.List(kt, &dataiac.IacSpecNodeListReq{
			Fields: []string{"id"},
			Filter: tools.EqualExpression("spec_id", specID),
			Page:   &core.BasePage{Start: 0, Limit: constant.BatchOperationMaxLimit},
		})
		if err != nil {
			logs.Errorf("list spec nodes for cleanup failed, err: %v, spec_id: %s, rid: %s", err, specID, kt.Rid)
			return err
		}
		if res == nil || len(res.Details) == 0 {
			return nil
		}

		ids := make([]string, 0, len(res.Details))
		for i := range res.Details {
			ids = append(ids, res.Details[i].ID)
		}
		err = c.client.DataService().Global.IacSpecNode.BatchDelete(kt, &dataiac.IacSpecNodeBatchDeleteReq{
			Filter: tools.ContainersExpression("id", ids),
		})
		if err != nil {
			logs.Errorf("batch delete spec nodes failed, err: %v, spec_id: %s, count: %d, rid: %s",
				err, specID, len(ids), kt.Rid)
			return err
		}
		if len(res.Details) < constant.BatchOperationMaxLimit {
			return nil
		}
	}
}

// deleteStagingStatesBySpecID 仅按 import_from_spec_id = spec_id 分批删除关联的暂存 iac_state，
// 绝不删除 import_from_spec_id 为空的已生效受管状态。
func (c *specCleaner) deleteStagingStatesBySpecID(kt *kit.Kit, specID string) error {
	if specID == "" {
		return nil
	}
	for {
		res, err := c.client.DataService().Global.IacState.List(kt, &dataiac.IacStateListReq{
			Fields: []string{"id"},
			Filter: tools.EqualExpression("import_from_spec_id", specID),
			Page:   &core.BasePage{Start: 0, Limit: constant.BatchOperationMaxLimit},
		})
		if err != nil {
			logs.Errorf("list staging iac states for cleanup failed, err: %v, spec_id: %s, rid: %s",
				err, specID, kt.Rid)
			return err
		}
		if res == nil || len(res.Details) == 0 {
			return nil
		}

		ids := make([]string, 0, len(res.Details))
		for i := range res.Details {
			ids = append(ids, res.Details[i].ID)
		}
		err = c.client.DataService().Global.IacState.BatchDelete(kt, &dataiac.IacStateBatchDeleteReq{
			Filter: tools.ExpressionAnd(
				tools.RuleEqual("import_from_spec_id", specID),
				tools.RuleIn("id", ids),
			),
		})
		if err != nil {
			logs.Errorf("batch delete staging iac states failed, err: %v, spec_id: %s, count: %d, rid: %s",
				err, specID, len(ids), kt.Rid)
			return err
		}
		if len(res.Details) < constant.BatchOperationMaxLimit {
			return nil
		}
	}
}
