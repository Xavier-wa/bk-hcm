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
	"hcm/pkg/dal/dao/tools"
	"hcm/pkg/kit"
	"hcm/pkg/logs"
)

// CleanExpiredAndFailedSpecs 扫描全量 upload_failed 与超期的 uploading 记录并幂等清理其残留节点、
// 关联暂存 iac_state 及版本记录；单条清理失败记录 Warnf 后继续，不影响其余记录回收。
// 仅删除 import_from_spec_id 等于目标 spec_id 的暂存 iac_state，已生效状态（import_from_spec_id 为空）绝不删除。
func CleanExpiredAndFailedSpecs(kt *kit.Kit, cli *client.ClientSet) error {
	if cli == nil || cli.DataService() == nil || cli.DataService().Global == nil {
		logs.Errorf("clean expired iac specs failed, data-service client is nil, rid: %s", kt.Rid)
		return nil
	}

	cfg := cc.IacServer().IacSpec
	cutoff := time.Now().Add(-time.Duration(cfg.UploadingExpireSec) * time.Second)

	// 1. 分页拉取所有非 uploaded 状态的候选版本（upload_failed 与 uploading）。
	candidates, err := listCleanupCandidateSpecs(kt, cli)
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
		if err := CleanupSingleSpecResidue(kt, cli, sp); err != nil {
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

// CleanupSingleSpecResidue 清理单个失败或超期 Spec 版本的全部残留数据：
//  1. 若当前状态仍为 uploading，先将其标记为 upload_failed，防止状态竞争；
//  2. 按 spec_id 分批删除全部 iac_spec_node；
//  3. 按 import_from_spec_id = spec_id 分批删除暂存 iac_state（不触碰已生效状态）；
//  4. 最后删除 iac_spec 主记录。
func CleanupSingleSpecResidue(kt *kit.Kit, cli *client.ClientSet, sp *coreiac.IacSpec) error {
	if sp == nil || sp.ID == "" {
		return nil
	}

	if sp.Status == enumor.IacSpecStatusUploading {
		err := cli.DataService().Global.IacSpec.BatchUpdate(kt, &dataiac.IacSpecBatchUpdateReq{
			Items: []dataiac.IacSpecUpdateField{{
				ID:     sp.ID,
				Status: enumor.IacSpecStatusUploadFailed,
			}},
		})
		if err != nil {
			logs.Errorf("mark expired uploading spec as upload_failed failed, err: %v, spec_id: %s, rid: %s",
				err, sp.ID, kt.Rid)
			return err
		}
	}

	if err := deleteSpecNodesBySpecID(kt, cli, sp.ID); err != nil {
		return err
	}
	if err := deleteStagingStatesBySpecID(kt, cli, sp.ID); err != nil {
		return err
	}

	err := cli.DataService().Global.IacSpec.BatchDelete(kt, &dataiac.IacSpecBatchDeleteReq{
		Filter: tools.EqualExpression("id", sp.ID),
	})
	if err != nil {
		logs.Errorf("delete iac spec record failed, err: %v, spec_id: %s, rid: %s", err, sp.ID, kt.Rid)
		return err
	}
	return nil
}

// MarkFailedAndCleanArtifacts 用于上传写库中途失败/超时后的即时清理：
// 先将本次 iac_spec.status 置为 upload_failed，再即时清理已写入的 iac_spec_node 与暂存 iac_state（保留失败记录供追溯或后续巡检回收）。
func MarkFailedAndCleanArtifacts(kt *kit.Kit, cli *client.ClientSet, specID string) {
	if specID == "" || cli == nil || cli.DataService() == nil || cli.DataService().Global == nil {
		return
	}

	err := cli.DataService().Global.IacSpec.BatchUpdate(kt, &dataiac.IacSpecBatchUpdateReq{
		Items: []dataiac.IacSpecUpdateField{{
			ID:     specID,
			Status: enumor.IacSpecStatusUploadFailed,
		}},
	})
	if err != nil {
		logs.Warnf("mark spec upload_failed during immediate cleanup failed, spec_id: %s, err: %v, rid: %s",
			specID, err, kt.Rid)
	}

	if err := deleteSpecNodesBySpecID(kt, cli, specID); err != nil {
		logs.Warnf("delete spec nodes during immediate cleanup failed, spec_id: %s, err: %v, rid: %s",
			specID, err, kt.Rid)
	}
	if err := deleteStagingStatesBySpecID(kt, cli, specID); err != nil {
		logs.Warnf("delete staging states during immediate cleanup failed, spec_id: %s, err: %v, rid: %s",
			specID, err, kt.Rid)
	}
}

// listCleanupCandidateSpecs 分页查询全量处于 upload_failed 或 uploading 状态的 iac_spec 记录。
func listCleanupCandidateSpecs(kt *kit.Kit, cli *client.ClientSet) ([]coreiac.IacSpec, error) {
	expr := tools.ContainersExpression("status", []string{
		string(enumor.IacSpecStatusUploadFailed),
		string(enumor.IacSpecStatusUploading),
	})

	result := make([]coreiac.IacSpec, 0)
	var start uint32
	for {
		res, err := cli.DataService().Global.IacSpec.List(kt, &dataiac.IacSpecListReq{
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

// deleteSpecNodesBySpecID 按批（每批最多 100 行）删除指定 spec_id 下的全部 iac_spec_node。
func deleteSpecNodesBySpecID(kt *kit.Kit, cli *client.ClientSet, specID string) error {
	for {
		res, err := cli.DataService().Global.IacSpecNode.List(kt, &dataiac.IacSpecNodeListReq{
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
		err = cli.DataService().Global.IacSpecNode.BatchDelete(kt, &dataiac.IacSpecNodeBatchDeleteReq{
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
func deleteStagingStatesBySpecID(kt *kit.Kit, cli *client.ClientSet, specID string) error {
	if specID == "" {
		return nil
	}
	for {
		res, err := cli.DataService().Global.IacState.List(kt, &dataiac.IacStateListReq{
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
		err = cli.DataService().Global.IacState.BatchDelete(kt, &dataiac.IacStateBatchDeleteReq{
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
