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
	"context"
	"encoding/json"
	"net/http"
	"time"

	"hcm/cmd/iac-server/service/capability"
	"hcm/pkg/api/core"
	coreiac "hcm/pkg/api/core/iac"
	dataiac "hcm/pkg/api/data-service/iac"
	iacproto "hcm/pkg/api/iac-server"
	"hcm/pkg/cc"
	"hcm/pkg/criteria/constant"
	"hcm/pkg/criteria/enumor"
	"hcm/pkg/criteria/errf"
	"hcm/pkg/dal/dao/tools"
	"hcm/pkg/dal/table/types"
	"hcm/pkg/iac/iacspec"
	"hcm/pkg/iac/iacstate/tfstate"
	"hcm/pkg/iacparser"
	"hcm/pkg/kit"
	"hcm/pkg/logs"
	"hcm/pkg/rest"
)

// specUploader 封装单次 Spec 上传请求的上下文与阶段产物（每次请求独立创建，天然并发安全）。
type specUploader struct {
	svc *service
	cfg cc.IacSpecConfig

	bkBizID         int64
	repositoryID    string
	payload         *uploadPayload
	tree            *iacspec.NodeTree
	convertedStates []*tfstate.ConvertedState
	specID          string
	createdStateIDs []string
}

// newUploader 为单次上传请求创建独立的 specUploader 实例。
func (svc *service) newUploader(bkBizID int64, repositoryID string) *specUploader {
	return &specUploader{
		svc:          svc,
		cfg:          cc.IacServer().IacSpec,
		bkBizID:      bkBizID,
		repositoryID: repositoryID,
	}
}

func (u *specUploader) cleaner() *specCleaner {
	return u.svc.cleaner
}

func (u *specUploader) importer() *tfstateImporter {
	return u.svc.tfstateImporter
}

// UploadSpec 实现不可变 Spec 版本的双模式上传、一次 Inspect 静态预检与 Provider 绑定、
// 可选 .tfstate 导入、三态防并发分批落库及单表顺序生效完整编排。
func (svc *service) UploadSpec(cts *rest.Contexts) (any, error) {
	bkBizID, err := capability.ParseAndAuthorizeBiz(cts, svc.authorizer)
	if err != nil {
		return nil, err
	}

	repositoryID := cts.PathParameter("repository_id").String()
	if len(repositoryID) == 0 {
		return nil, errf.New(errf.InvalidParameter, "repository_id is required")
	}

	if _, err := svc.getBizRepository(cts.Kit, bkBizID, repositoryID); err != nil {
		return nil, err
	}

	return svc.newUploader(bkBizID, repositoryID).Upload(cts.Kit, cts.Request.Request)
}

// Upload 按 prepare -> checkConflicts -> reserve -> write -> activate 顺序驱动单次 Spec 上传。
func (u *specUploader) Upload(kt *kit.Kit, req *http.Request) (*iacproto.UploadSpecResp, error) {
	// 在任何写库之前完成输入解析、单次 Inspect 静态预检、可选 .tfstate 校验与内存目录树构建。
	if err := u.prepare(kt, req); err != nil {
		return nil, err
	}

	// 校验版本冲突与并发上传，顺带清理历史 upload_failed 与超期 uploading 残留以支持原版本号重传。
	if err := u.checkConflictsAndCleanHistory(kt); err != nil {
		return nil, err
	}

	// 创建 status="uploading" 占位记录（同版本并发由数据库唯一索引兜底返回 RecordDuplicated）。
	if err := u.reserveUploadingSpec(kt); err != nil {
		return nil, err
	}

	// 写库硬超时保护；失败或客户端断连时使用独立 10s 后台上下文即时清理已写节点与暂存状态。
	if err := u.writeTreeWithTimeout(kt); err != nil {
		cleanupKit, cancelCleanup := newDetachedCleanupKit(kt)
		defer cancelCleanup()
		u.cleaner().MarkFailedAndClean(cleanupKit, u.specID)
		return nil, err
	}

	// 按固定顺序生效： iac_state（清除 import_from_spec_id） -> iac_spec 置 uploaded -> iac_repository 推进 latest_version。
	if err := u.activate(kt); err != nil {
		return nil, err
	}

	logs.Infof("upload iac spec success, repository_id: %s, spec_id: %s, version: %s, imported_states: %d, rid: %s",
		u.repositoryID, u.specID, u.payload.version, len(u.createdStateIDs), kt.Rid)
	return &iacproto.UploadSpecResp{
		SpecID:             u.specID,
		RepositoryID:       u.repositoryID,
		Version:            u.payload.version,
		LatestVersion:      u.payload.version,
		Status:             enumor.IacSpecStatusUploaded,
		ImportedStateCount: len(u.createdStateIDs),
	}, nil
}

// prepare 解析上传请求体、执行单次 Inspect 预检、校验可选 .tfstate 并在内存中构建完整目录树。
func (u *specUploader) prepare(kt *kit.Kit, req *http.Request) error {
	payload, err := selectInputParser(req).Parse(req, u.cfg)
	if err != nil {
		logs.Errorf("parse upload spec input failed, err: %v, repository_id: %s, rid: %s",
			err, u.repositoryID, kt.Rid)
		return err
	}
	u.payload = payload

	// 对过滤后的源码只调用一次 Inspect，同时产出静态预检结果、Provider 绑定表与 HCL import 目标地址。
	inspectRes, err := iacparser.Inspect(&iacparser.InspectReq{
		Modules: stringModulesToBytes(payload.modules),
	})
	if err != nil {
		logs.Errorf("inspect iac spec failed, err: %v, repository_id: %s, version: %s, rid: %s",
			err, u.repositoryID, payload.version, kt.Rid)
		return errf.Newf(errf.InvalidParameter, "static inspection failed: %v", err)
	}
	logs.V(3).Infof("inspect iac spec success, repository_id: %s, version: %s, provider_bindings: %d, rid: %s",
		u.repositoryID, payload.version, len(inspectRes.ProviderBindings), kt.Rid)

	// 若携带 .tfstate，在此完成空状态准入检查、状态转换与三层元数据校验，确保不合规时零写库。
	if len(payload.tfstate) > 0 {
		convertedStates, err := u.importer().Prepare(kt, u.repositoryID, payload.tfstate, inspectRes)
		if err != nil {
			return err
		}
		u.convertedStates = convertedStates
	}

	tree, err := iacspec.BuildTree(payload.modules)
	if err != nil {
		logs.Errorf("build iac spec node tree failed, err: %v, repository_id: %s, version: %s, rid: %s",
			err, u.repositoryID, payload.version, kt.Rid)
		return err
	}
	u.tree = tree
	return nil
}

// checkConflictsAndCleanHistory 校验目标版本是否已生效、仓库是否存在未超期上传中版本，
// 并顺带清理历史 upload_failed 与超期 uploading 残留以支持原版本号重传。
func (u *specUploader) checkConflictsAndCleanHistory(kt *kit.Kit) error {
	specs, err := u.listRepoSpecs(kt)
	if err != nil {
		return err
	}

	cutoff := time.Now().Add(-time.Duration(u.cfg.UploadingExpireSec) * time.Second)
	toClean := make([]*coreiac.IacSpec, 0)
	for i := range specs {
		sp := &specs[i]
		switch sp.Status {
		case enumor.IacSpecStatusUploaded:
			if sp.Version == u.payload.version {
				return errf.Newf(errf.RecordDuplicated, "spec version %q already uploaded", u.payload.version)
			}
		case enumor.IacSpecStatusUploading:
			if !isSpecExpired(sp, cutoff) {
				return errf.Newf(errf.Aborted, "repository %s already has an active uploading spec %q",
					u.repositoryID, sp.Version)
			}
			toClean = append(toClean, sp)
		case enumor.IacSpecStatusUploadFailed:
			toClean = append(toClean, sp)
		}
	}

	for _, sp := range toClean {
		if err := u.cleaner().CleanSingle(kt, sp); err != nil {
			logs.Errorf("cleanup history spec residue before upload failed, err: %v, spec_id: %s, rid: %s",
				err, sp.ID, kt.Rid)
			return err
		}
	}
	return nil
}

// listRepoSpecs 分页拉取目标仓库下的全部 iac_spec 记录。
func (u *specUploader) listRepoSpecs(kt *kit.Kit) ([]coreiac.IacSpec, error) {
	result := make([]coreiac.IacSpec, 0)
	var start uint32
	for {
		res, err := u.svc.client.DataService().Global.IacSpec.List(kt, &dataiac.IacSpecListReq{
			Filter: tools.EqualExpression("repository_id", u.repositoryID),
			Page:   &core.BasePage{Start: start, Limit: core.DefaultMaxPageLimit},
		})
		if err != nil {
			logs.Errorf("list repo specs failed, err: %v, repository_id: %s, rid: %s", err, u.repositoryID, kt.Rid)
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

// reserveUploadingSpec 创建 status="uploading" 的版本占位记录并记录生成的 spec_id。
func (u *specUploader) reserveUploadingSpec(kt *kit.Kit) error {
	res, err := u.svc.client.DataService().Global.IacSpec.BatchCreate(kt, &dataiac.IacSpecBatchCreateReq{
		Items: []dataiac.IacSpecCreateField{{
			BkBizID:      u.bkBizID,
			RepositoryID: u.repositoryID,
			Version:      u.payload.version,
			Status:       enumor.IacSpecStatusUploading,
			Memo:         u.payload.memo,
		}},
	})
	if err != nil {
		logs.Errorf("create uploading iac spec failed, err: %v, repository_id: %s, version: %s, rid: %s",
			err, u.repositoryID, u.payload.version, kt.Rid)
		return err
	}
	if res == nil || len(res.IDs) == 0 {
		return errf.New(errf.Aborted, "create uploading iac spec returned empty id")
	}
	u.specID = res.IDs[0]
	return nil
}

// writeTreeWithTimeout 在 uploadWriteTimeoutSec 硬超时保护下完成二次并发检查、
// 自顶向下按层写入节点、目录节点回填以及暂存 iac_state 批次写入。
func (u *specUploader) writeTreeWithTimeout(kt *kit.Kit) error {
	writeCtx, cancel := context.WithTimeout(kt.Ctx, time.Duration(u.cfg.UploadWriteTimeoutSec)*time.Second)
	defer cancel()

	writeKit := kt.NewSubKit()
	writeKit.Ctx = writeCtx

	// 写库前二次确认无其他活跃 uploading 记录，防止不同版本号并发竞争。
	if err := u.checkConcurrentUploading(writeKit); err != nil {
		return err
	}

	// 自顶向下按层写入节点，全部落库后再回填目录节点的 children_node_ids。
	nodeIDByPath, err := u.writeNodesByLevel(writeKit)
	if err != nil {
		return err
	}
	if err := u.backfillDirChildren(writeKit, nodeIDByPath); err != nil {
		return err
	}

	// 在同一写库硬超时保护下分批写入暂存态 iac_state（import_from_spec_id = spec_id）。
	stateIDs, err := u.importer().WriteStaging(writeKit, u.repositoryID, u.specID, u.convertedStates, u.cfg)
	if err != nil {
		logs.Errorf("write staging iac states failed, err: %v, repository_id: %s, spec_id: %s, rid: %s",
			err, u.repositoryID, u.specID, writeKit.Rid)
		return err
	}
	u.createdStateIDs = stateIDs
	return nil
}

// checkConcurrentUploading 检查仓库内是否存在除本次 specID 外的其他未超期 uploading 记录。
func (u *specUploader) checkConcurrentUploading(writeKit *kit.Kit) error {
	cutoff := time.Now().Add(-time.Duration(u.cfg.UploadingExpireSec) * time.Second)
	uploadingRes, err := u.svc.client.DataService().Global.IacSpec.List(writeKit, &dataiac.IacSpecListReq{
		Filter: tools.ExpressionAnd(
			tools.RuleEqual("repository_id", u.repositoryID),
			tools.RuleEqual("status", enumor.IacSpecStatusUploading),
		),
		Page: &core.BasePage{Start: 0, Limit: core.DefaultMaxPageLimit},
	})
	if err != nil {
		logs.Errorf("check concurrent uploading specs failed, err: %v, repository_id: %s, spec_id: %s, rid: %s",
			err, u.repositoryID, u.specID, writeKit.Rid)
		return err
	}
	if uploadingRes == nil {
		return nil
	}
	for i := range uploadingRes.Details {
		sp := &uploadingRes.Details[i]
		if sp.ID != u.specID && !isSpecExpired(sp, cutoff) {
			logs.Errorf("concurrent uploading spec detected, repository_id: %s, spec_id: %s, active_spec_id: %s, rid: %s",
				u.repositoryID, u.specID, sp.ID, writeKit.Rid)
			return errf.Newf(errf.Aborted, "concurrent uploading spec %q detected in repository %s",
				sp.Version, u.repositoryID)
		}
	}
	return nil
}

// writeNodesByLevel 自顶向下按层分批创建所有 dir 与 file 节点，返回逻辑路径到数据库主键 ID 的映射。
func (u *specUploader) writeNodesByLevel(writeKit *kit.Kit) (map[string]string, error) {
	nodeIDByPath := make(map[string]string)
	batchOpt := iacspec.BatchPlanOptions{
		MaxBatchFiles: u.cfg.MaxBatchFiles,
		MaxBatchBytes: u.cfg.MaxBatchBytes,
	}
	emptyChildren := types.JsonField("[]")

	for level := range u.tree.Levels {
		batches := u.tree.SplitLevelBatches(level, batchOpt)
		for _, batch := range batches {
			if ctxErr := writeKit.Ctx.Err(); ctxErr != nil {
				logs.Errorf("upload spec write timed out or canceled, err: %v, spec_id: %s, level: %d, rid: %s",
					ctxErr, u.specID, level, writeKit.Rid)
				return nil, errf.Newf(errf.Aborted, "upload spec write timed out or canceled: %v", ctxErr)
			}

			items := buildSpecNodeCreateItems(u.repositoryID, u.specID, batch, nodeIDByPath, emptyChildren)
			createRes, err := u.svc.client.DataService().Global.IacSpecNode.BatchCreate(writeKit,
				&dataiac.IacSpecNodeBatchCreateReq{Items: items})
			if err != nil {
				logs.Errorf("batch create iac spec nodes failed, err: %v, spec_id: %s, level: %d, rid: %s",
					err, u.specID, level, writeKit.Rid)
				return nil, err
			}
			if createRes == nil || len(createRes.IDs) != len(batch) {
				logs.Errorf("batch create iac spec nodes id count mismatch, spec_id: %s, level: %d, expected: %d, rid: %s",
					u.specID, level, len(batch), writeKit.Rid)
				return nil, errf.Newf(errf.Aborted,
					"batch create iac spec nodes id count mismatch at level %d", level)
			}
			for i, n := range batch {
				nodeIDByPath[n.Path] = createRes.IDs[i]
			}
		}
	}
	return nodeIDByPath, nil
}

// buildSpecNodeCreateItems 将同层待写批次节点转换为 data-service 批量创建字段切片。
func buildSpecNodeCreateItems(repositoryID, specID string, batch []*iacspec.TreeNode,
	nodeIDByPath map[string]string, emptyChildren types.JsonField) []dataiac.IacSpecNodeCreateField {

	items := make([]dataiac.IacSpecNodeCreateField, 0, len(batch))
	for _, n := range batch {
		parentID := ""
		if n.ParentPath != "" {
			parentID = nodeIDByPath[n.ParentPath]
		}
		field := dataiac.IacSpecNodeCreateField{
			RepositoryID: repositoryID,
			SpecID:       specID,
			ParentID:     parentID,
			Level:        n.Level,
			NodeType:     n.NodeType,
			NodeName:     n.NodeName,
			FileSize:     n.FileSize,
		}
		if n.NodeType == enumor.IacSpecNodeTypeDir {
			childIDs := emptyChildren
			field.ChildrenNodeIDs = &childIDs
		} else {
			content := n.Content
			field.Content = &content
		}
		items = append(items, field)
	}
	return items
}

// backfillDirChildren 在所有节点落库完成后，仅针对目录节点（dir）分批回填 children_node_ids。
func (u *specUploader) backfillDirChildren(writeKit *kit.Kit, nodeIDByPath map[string]string) error {
	backfills, err := u.tree.BuildDirBackfills(nodeIDByPath)
	if err != nil {
		logs.Errorf("build iac spec dir backfills failed, err: %v, spec_id: %s, rid: %s",
			err, u.specID, writeKit.Rid)
		return err
	}
	for start := 0; start < len(backfills); start += u.cfg.MaxBatchFiles {
		if ctxErr := writeKit.Ctx.Err(); ctxErr != nil {
			logs.Errorf("upload spec dir backfill timed out or canceled, err: %v, spec_id: %s, rid: %s",
				ctxErr, u.specID, writeKit.Rid)
			return errf.Newf(errf.Aborted, "upload spec dir backfill timed out or canceled: %v", ctxErr)
		}
		end := start + u.cfg.MaxBatchFiles
		if end > len(backfills) {
			end = len(backfills)
		}

		updateItems := make([]dataiac.IacSpecNodeUpdateField, 0, end-start)
		for _, bf := range backfills[start:end] {
			rawIDs, marshalErr := json.Marshal(bf.ChildrenNodeIDs)
			if marshalErr != nil {
				logs.Errorf("marshal dir children_node_ids failed, err: %v, spec_id: %s, node_id: %s, rid: %s",
					marshalErr, u.specID, bf.NodeID, writeKit.Rid)
				return errf.NewFromErr(errf.Aborted, marshalErr)
			}
			childIDs := types.JsonField(rawIDs)
			updateItems = append(updateItems, dataiac.IacSpecNodeUpdateField{
				ID:              bf.NodeID,
				ChildrenNodeIDs: &childIDs,
			})
		}

		err := u.svc.client.DataService().Global.IacSpecNode.BatchUpdate(writeKit,
			&dataiac.IacSpecNodeBatchUpdateReq{Items: updateItems})
		if err != nil {
			logs.Errorf("batch update iac spec dir children_node_ids failed, err: %v, spec_id: %s, rid: %s",
				err, u.specID, writeKit.Rid)
			return err
		}
	}
	return nil
}

// activate 生效前复查当前版本仍处于 uploading，随后按固定顺序执行单表更新：
// 先将本次暂存 iac_state 转正，再更新 iac_spec.status=uploaded，最后更新 iac_repository.latest_version。
func (u *specUploader) activate(kt *kit.Kit) error {
	sp, err := u.svc.getBizSpec(kt, u.bkBizID, u.specID)
	if err != nil {
		return err
	}
	if sp.Status != enumor.IacSpecStatusUploading {
		logs.Errorf("unexpected iac spec status before activation, spec_id: %s, status: %s, rid: %s",
			u.specID, sp.Status, kt.Rid)
		return errf.Newf(errf.Aborted, "iac spec %s status is %s, expected uploading before activation",
			u.specID, sp.Status)
	}

	if err := u.importer().Activate(kt, u.repositoryID, u.specID, u.createdStateIDs); err != nil {
		return err
	}

	err = u.svc.client.DataService().Global.IacSpec.BatchUpdate(kt, &dataiac.IacSpecBatchUpdateReq{
		Items: []dataiac.IacSpecUpdateField{{
			ID:             u.specID,
			ExpectedStatus: enumor.IacSpecStatusUploading,
			Status:         enumor.IacSpecStatusUploaded,
		}},
	})
	if err != nil {
		logs.Errorf("update iac spec status to uploaded failed, err: %v, spec_id: %s, rid: %s",
			err, u.specID, kt.Rid)
		return err
	}

	err = u.svc.client.DataService().Global.IacRepository.BatchUpdate(kt, &dataiac.IacRepositoryBatchUpdateReq{
		Items: []dataiac.IacRepositoryUpdateField{{
			ID:            u.repositoryID,
			LatestVersion: u.payload.version,
		}},
	})
	if err != nil {
		logs.Errorf("update iac repository latest_version failed, err: %v, repository_id: %s, version: %s, rid: %s",
			err, u.repositoryID, u.payload.version, kt.Rid)
		return err
	}
	return nil
}

// newDetachedCleanupKit 构造脱离原请求取消信号的独立后台 Kit（10s 超时），保留 rid、tenant_id 与用户信息。
func newDetachedCleanupKit(src *kit.Kit) (*kit.Kit, context.CancelFunc) {
	cleanupKit := src.NewSubKit()
	ctx, cancel := context.WithTimeout(context.Background(),
		time.Duration(constant.IacSpecImmediateCleanupTimeoutSec)*time.Second)
	cleanupKit.Ctx = ctx
	return cleanupKit, cancel
}

// stringModulesToBytes 将 string 形式的 modules 转换为 iacparser 所需的 []byte 映射。
func stringModulesToBytes(in map[string]map[string]string) map[string]map[string][]byte {
	out := make(map[string]map[string][]byte, len(in))
	for dir, files := range in {
		byteFiles := make(map[string][]byte, len(files))
		for fn, content := range files {
			byteFiles[fn] = []byte(content)
		}
		out[dir] = byteFiles
	}
	return out
}
