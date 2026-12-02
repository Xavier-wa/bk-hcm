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
	"io"
	"mime"
	"net/http"
	"strings"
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
	"hcm/pkg/iacparser"
	"hcm/pkg/kit"
	"hcm/pkg/logs"
	"hcm/pkg/rest"
)

// parsedUploadInput 汇总双模式（multipart 压缩包与 JSON modules）解析后的标准化上传参数。
type parsedUploadInput struct {
	version string
	memo    *string
	modules map[string]map[string]string
}

// UploadSpec 实现不可变 Spec 版本的双模式上传、一次 Inspect 静态预检与 Provider 绑定、
// 三态防并发分批落库及单表顺序生效完整编排。
func (svc *service) UploadSpec(cts *rest.Contexts) (any, error) {
	bkBizID, err := capability.ParseAndAuthorizeBiz(cts, svc.authorizer)
	if err != nil {
		return nil, err
	}

	repositoryID := cts.PathParameter("repository_id").String()
	if len(repositoryID) == 0 {
		return nil, errf.New(errf.InvalidParameter, "repository_id is required")
	}

	// 1. 校验目标仓库存在且归属当前业务。
	if _, err := svc.getBizRepository(cts.Kit, bkBizID, repositoryID); err != nil {
		return nil, err
	}

	cfg := cc.IacServer().IacSpec

	// 2. 按 Content-Type 解析 multipart/form-data 或 application/json 并完成流式安全过滤。
	input, err := parseUploadInput(cts.Request.Request, cfg)
	if err != nil {
		logs.Errorf("parse upload spec input failed, err: %v, repository_id: %s, rid: %s",
			err, repositoryID, cts.Kit.Rid)
		return nil, err
	}

	// 3. 在任何数据库写入之前，对过滤后的源码只调用一次 iacparser.Inspect，同步完成静态预检与 Provider 绑定解析。
	inspectRes, err := iacparser.Inspect(&iacparser.InspectReq{
		Modules: stringModulesToBytes(input.modules),
	})
	if err != nil {
		logs.Errorf("inspect iac spec failed, err: %v, repository_id: %s, version: %s, rid: %s",
			err, repositoryID, input.version, cts.Kit.Rid)
		return nil, errf.Newf(errf.InvalidParameter, "static inspection failed: %v", err)
	}
	logs.V(3).Infof("inspect iac spec success, repository_id: %s, version: %s, provider_bindings: %d, rid: %s",
		repositoryID, input.version, len(inspectRes.ProviderBindings), cts.Kit.Rid)

	// 4. 在内存中从根目录递归构建完整目录树，确保结构合法后再进入写库阶段。
	tree, err := iacspec.BuildTree(input.modules)
	if err != nil {
		return nil, err
	}

	// 5. 前置校验版本冲突与活跃并发上传，并对历史 upload_failed 及超期 uploading 残留执行兜底清理。
	if err := svc.checkConflictsAndCleanHistory(cts.Kit, repositoryID, input.version, cfg); err != nil {
		return nil, err
	}

	// 6. 创建 status="uploading" 的版本占位记录（同版本并发由数据库唯一索引兜底返回 RecordDuplicated）。
	specID, err := svc.createUploadingSpec(cts.Kit, bkBizID, repositoryID, input.version, input.memo)
	if err != nil {
		return nil, err
	}

	// 7. 绑定写库硬超时上下文，自顶向下按层批量创建节点并回填目录 children_node_ids；
	//    任一步失败、超时或客户端断连均用独立 10s 上下文置 upload_failed 并即时清理已写节点。
	if err := svc.writeSpecTreeWithTimeout(cts.Kit, repositoryID, specID, tree, cfg); err != nil {
		cleanupKit, cancelCleanup := newDetachedCleanupKit(cts.Kit)
		defer cancelCleanup()
		MarkFailedAndCleanArtifacts(cleanupKit, svc.client, specID)
		return nil, err
	}

	// 8. 全部节点与目录回填成功后，先确认仍为 uploading，再顺序更新 spec.status=uploaded 与 repository.latest_version。
	if err := svc.activateUploadedSpec(cts.Kit, bkBizID, repositoryID, specID, input.version); err != nil {
		return nil, err
	}

	logs.Infof("upload iac spec success, repository_id: %s, spec_id: %s, version: %s, rid: %s",
		repositoryID, specID, input.version, cts.Kit.Rid)
	return &iacproto.UploadSpecResp{
		SpecID:             specID,
		RepositoryID:       repositoryID,
		Version:            input.version,
		LatestVersion:      input.version,
		Status:             enumor.IacSpecStatusUploaded,
		ImportedStateCount: 0,
	}, nil
}

// parseUploadInput 按请求 Content-Type 分发至 multipart 压缩包模式或 application/json 模式并完成过滤校验。
func parseUploadInput(req *http.Request, cfg cc.IacSpecConfig) (*parsedUploadInput, error) {
	if req == nil || req.Body == nil {
		return nil, errf.New(errf.InvalidParameter, "request body is empty")
	}

	extractOpt := iacspec.ExtractOptions{
		MaxArchiveBytes:    cfg.MaxArchiveBytes,
		MaxSingleFileBytes: cfg.MaxSingleFileBytes,
	}

	mediaType, _, _ := mime.ParseMediaType(req.Header.Get(constant.ContentTypeHeaderKey))
	if strings.EqualFold(mediaType, constant.ContentTypeMultipartForm) {
		return parseMultipartUpload(req, cfg.MaxArchiveBytes, extractOpt)
	}
	return parseJSONUpload(req, cfg.MaxArchiveBytes, extractOpt)
}

// parseMultipartUpload 解析 multipart/form-data（version、可选 memo、file 压缩包）并流式过滤提取 .tf 文件。
func parseMultipartUpload(req *http.Request, maxBodyBytes int64,
	extractOpt iacspec.ExtractOptions) (*parsedUploadInput, error) {

	// 使用 LimitReader 限制 multipart 总请求体大小，超限时返回 InvalidParameter。
	limitedBody := &io.LimitedReader{R: req.Body, N: maxBodyBytes + 1}
	req.Body = io.NopCloser(limitedBody)

	// file 字段在 maxMemory 内留在内存，超出部分由标准库写入临时文件。
	if err := req.ParseMultipartForm(constant.IacSpecMultipartFormMaxMemory); err != nil {
		if limitedBody.N == 0 {
			return nil, errf.Newf(errf.InvalidParameter, "upload request body exceeds max limit %d", maxBodyBytes)
		}
		return nil, errf.Newf(errf.InvalidParameter, "parse multipart form failed: %v", err)
	}
	if req.MultipartForm != nil {
		defer func() { _ = req.MultipartForm.RemoveAll() }()
	}
	if limitedBody.N == 0 {
		return nil, errf.Newf(errf.InvalidParameter, "upload request body exceeds max limit %d", maxBodyBytes)
	}

	version := strings.TrimSpace(req.FormValue("version"))
	if err := iacproto.ValidateSpecVersion(version); err != nil {
		return nil, errf.NewFromErr(errf.InvalidParameter, err)
	}

	var memoPtr *string
	if vals, ok := req.MultipartForm.Value["memo"]; ok && len(vals) > 0 {
		m := vals[0]
		memoPtr = &m
		if err := iacproto.ValidateSpecMemo(memoPtr); err != nil {
			return nil, errf.NewFromErr(errf.InvalidParameter, err)
		}
	}

	file, header, err := req.FormFile("file")
	if err != nil {
		return nil, errf.Newf(errf.InvalidParameter, "form field 'file' is required: %v", err)
	}
	defer func() { _ = file.Close() }()

	modules, err := iacspec.ExtractFromArchive(header.Filename, file, extractOpt)
	if err != nil {
		return nil, err
	}

	return &parsedUploadInput{
		version: version,
		memo:    memoPtr,
		modules: modules,
	}, nil
}

// parseJSONUpload 解析 application/json 请求体并按与压缩包一致的规则规范化过滤 modules。
func parseJSONUpload(req *http.Request, maxBodyBytes int64,
	extractOpt iacspec.ExtractOptions) (*parsedUploadInput, error) {

	bodyBytes, err := io.ReadAll(io.LimitReader(req.Body, maxBodyBytes+1))
	if err != nil {
		return nil, errf.NewFromErr(errf.DecodeRequestFailed, err)
	}
	if int64(len(bodyBytes)) > maxBodyBytes {
		return nil, errf.Newf(errf.InvalidParameter, "upload request body exceeds max limit %d", maxBodyBytes)
	}

	jsonReq := new(iacproto.UploadSpecJSONReq)
	if err := json.Unmarshal(bodyBytes, jsonReq); err != nil {
		return nil, errf.NewFromErr(errf.DecodeRequestFailed, err)
	}
	if err := jsonReq.Validate(); err != nil {
		return nil, errf.NewFromErr(errf.InvalidParameter, err)
	}

	modules, err := iacspec.NormalizeModules(jsonReq.Modules, extractOpt)
	if err != nil {
		return nil, err
	}

	return &parsedUploadInput{
		version: jsonReq.Version,
		memo:    jsonReq.Memo,
		modules: modules,
	}, nil
}

// checkConflictsAndCleanHistory 校验目标版本是否已生效、仓库是否存在未超期上传中版本，
// 并顺带清理历史 upload_failed 与超期 uploading 残留以支持原版本号重传。
func (svc *service) checkConflictsAndCleanHistory(kt *kit.Kit, repositoryID, version string,
	cfg cc.IacSpecConfig) error {

	specs, err := svc.listRepoSpecs(kt, repositoryID)
	if err != nil {
		return err
	}

	cutoff := time.Now().Add(-time.Duration(cfg.UploadingExpireSec) * time.Second)
	toClean := make([]*coreiac.IacSpec, 0)
	for i := range specs {
		sp := &specs[i]
		switch sp.Status {
		case enumor.IacSpecStatusUploaded:
			if sp.Version == version {
				return errf.Newf(errf.RecordDuplicated, "spec version %q already uploaded", version)
			}
		case enumor.IacSpecStatusUploading:
			if !isSpecExpired(sp, cutoff) {
				return errf.Newf(errf.Aborted, "repository %s already has an active uploading spec %q",
					repositoryID, sp.Version)
			}
			toClean = append(toClean, sp)
		case enumor.IacSpecStatusUploadFailed:
			toClean = append(toClean, sp)
		}
	}

	// 兜底清理历史失败与超期残留记录（若包含同版本号，清理后可安全沿用原版本号重传）。
	for _, sp := range toClean {
		if err := CleanupSingleSpecResidue(kt, svc.client, sp); err != nil {
			logs.Errorf("cleanup history spec residue before upload failed, err: %v, spec_id: %s, rid: %s",
				err, sp.ID, kt.Rid)
			return preserveErrCode(err)
		}
	}

	return nil
}

// listRepoSpecs 分页拉取目标仓库下的全部 iac_spec 记录。
func (svc *service) listRepoSpecs(kt *kit.Kit, repositoryID string) ([]coreiac.IacSpec, error) {
	result := make([]coreiac.IacSpec, 0)
	var start uint32
	for {
		res, err := svc.client.DataService().Global.IacSpec.List(kt, &dataiac.IacSpecListReq{
			Filter: tools.EqualExpression("repository_id", repositoryID),
			Page:   &core.BasePage{Start: start, Limit: core.DefaultMaxPageLimit},
		})
		if err != nil {
			logs.Errorf("list repo specs failed, err: %v, repository_id: %s, rid: %s", err, repositoryID, kt.Rid)
			return nil, preserveErrCode(err)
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

// createUploadingSpec 创建 status="uploading" 的版本占位记录并返回生成的 spec_id。
func (svc *service) createUploadingSpec(kt *kit.Kit, bkBizID int64, repositoryID, version string,
	memo *string) (string, error) {

	res, err := svc.client.DataService().Global.IacSpec.BatchCreate(kt, &dataiac.IacSpecBatchCreateReq{
		Items: []dataiac.IacSpecCreateField{{
			BkBizID:      bkBizID,
			RepositoryID: repositoryID,
			Version:      version,
			Status:       enumor.IacSpecStatusUploading,
			Memo:         memo,
		}},
	})
	if err != nil {
		logs.Errorf("create uploading iac spec failed, err: %v, repository_id: %s, version: %s, rid: %s",
			err, repositoryID, version, kt.Rid)
		return "", preserveErrCode(err)
	}
	if res == nil || len(res.IDs) == 0 {
		return "", errf.New(errf.Aborted, "create uploading iac spec returned empty id")
	}
	return res.IDs[0], nil
}

// writeSpecTreeWithTimeout 在 uploadWriteTimeoutSec 硬超时保护下完成二次并发检查、
// 自顶向下按层分批写入节点以及目录节点 children_node_ids 回填。
func (svc *service) writeSpecTreeWithTimeout(kt *kit.Kit, repositoryID, specID string, tree *iacspec.NodeTree,
	cfg cc.IacSpecConfig) error {

	writeCtx, cancel := context.WithTimeout(kt.Ctx, time.Duration(cfg.UploadWriteTimeoutSec)*time.Second)
	defer cancel()

	writeKit := kt.NewSubKit()
	writeKit.Ctx = writeCtx

	// 1. 写节点前二次检查仓库内是否存在其他未超期的 uploading 记录，防止不同版本号并发竞争。
	cutoff := time.Now().Add(-time.Duration(cfg.UploadingExpireSec) * time.Second)
	uploadingRes, err := svc.client.DataService().Global.IacSpec.List(writeKit, &dataiac.IacSpecListReq{
		Filter: tools.ExpressionAnd(
			tools.RuleEqual("repository_id", repositoryID),
			tools.RuleEqual("status", enumor.IacSpecStatusUploading),
		),
		Page: &core.BasePage{Start: 0, Limit: core.DefaultMaxPageLimit},
	})
	if err != nil {
		return preserveErrCode(err)
	}
	if uploadingRes != nil {
		for i := range uploadingRes.Details {
			sp := &uploadingRes.Details[i]
			if sp.ID != specID && !isSpecExpired(sp, cutoff) {
				return errf.Newf(errf.Aborted, "concurrent uploading spec %q detected in repository %s",
					sp.Version, repositoryID)
			}
		}
	}

	// 2. 自顶向下按层分批创建所有 dir 与 file 节点，记录逻辑路径到数据库主键 ID 的映射。
	nodeIDByPath := make(map[string]string)
	batchOpt := iacspec.BatchPlanOptions{
		MaxBatchFiles: cfg.MaxBatchFiles,
		MaxBatchBytes: cfg.MaxBatchBytes,
	}
	emptyChildren := types.JsonField("[]")

	for level := range tree.Levels {
		batches := tree.SplitLevelBatches(level, batchOpt)
		for _, batch := range batches {
			if ctxErr := writeCtx.Err(); ctxErr != nil {
				return errf.Newf(errf.Aborted, "upload spec write timed out or canceled: %v", ctxErr)
			}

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
					jf := emptyChildren
					field.ChildrenNodeIDs = &jf
				} else {
					content := n.Content
					field.Content = &content
				}
				items = append(items, field)
			}

			createRes, err := svc.client.DataService().Global.IacSpecNode.BatchCreate(writeKit,
				&dataiac.IacSpecNodeBatchCreateReq{Items: items})
			if err != nil {
				logs.Errorf("batch create iac spec nodes failed, err: %v, spec_id: %s, level: %d, rid: %s",
					err, specID, level, kt.Rid)
				return preserveErrCode(err)
			}
			if createRes == nil || len(createRes.IDs) != len(batch) {
				return errf.Newf(errf.Aborted, "batch create iac spec nodes id count mismatch at level %d", level)
			}
			for i, n := range batch {
				nodeIDByPath[n.Path] = createRes.IDs[i]
			}
		}
	}

	// 3. 所有节点落库完成后，仅针对目录节点（dir）分批回填 children_node_ids。
	backfills, err := tree.BuildDirBackfills(nodeIDByPath)
	if err != nil {
		return err
	}
	for start := 0; start < len(backfills); start += cfg.MaxBatchFiles {
		if ctxErr := writeCtx.Err(); ctxErr != nil {
			return errf.Newf(errf.Aborted, "upload spec dir backfill timed out or canceled: %v", ctxErr)
		}
		end := start + cfg.MaxBatchFiles
		if end > len(backfills) {
			end = len(backfills)
		}

		updateItems := make([]dataiac.IacSpecNodeUpdateField, 0, end-start)
		for _, bf := range backfills[start:end] {
			rawIDs, marshalErr := json.Marshal(bf.ChildrenNodeIDs)
			if marshalErr != nil {
				return errf.NewFromErr(errf.Aborted, marshalErr)
			}
			jf := types.JsonField(rawIDs)
			updateItems = append(updateItems, dataiac.IacSpecNodeUpdateField{
				ID:              bf.NodeID,
				ChildrenNodeIDs: &jf,
			})
		}

		err := svc.client.DataService().Global.IacSpecNode.BatchUpdate(writeKit,
			&dataiac.IacSpecNodeBatchUpdateReq{Items: updateItems})
		if err != nil {
			logs.Errorf("batch update iac spec dir children_node_ids failed, err: %v, spec_id: %s, rid: %s",
				err, specID, kt.Rid)
			return preserveErrCode(err)
		}
	}

	return nil
}

// activateUploadedSpec 生效前复查当前版本仍处于 uploading，随后按固定顺序执行两次单表更新：
// 先将 iac_spec.status 更新为 uploaded，再将 iac_repository.latest_version 更新为本次 version。
func (svc *service) activateUploadedSpec(kt *kit.Kit, bkBizID int64, repositoryID, specID, version string) error {
	sp, err := svc.getBizSpec(kt, bkBizID, specID)
	if err != nil {
		return err
	}
	if sp.Status != enumor.IacSpecStatusUploading {
		return errf.Newf(errf.Aborted, "iac spec %s status is %s, expected uploading before activation",
			specID, sp.Status)
	}

	// 第一步：将 spec 状态由 uploading 切换为 uploaded。
	err = svc.client.DataService().Global.IacSpec.BatchUpdate(kt, &dataiac.IacSpecBatchUpdateReq{
		Items: []dataiac.IacSpecUpdateField{{
			ID:     specID,
			Status: enumor.IacSpecStatusUploaded,
		}},
	})
	if err != nil {
		logs.Errorf("update iac spec status to uploaded failed, err: %v, spec_id: %s, rid: %s",
			err, specID, kt.Rid)
		return preserveErrCode(err)
	}

	// 第二步：更新仓库 latest_version 指向已生效的新版本。
	err = svc.client.DataService().Global.IacRepository.BatchUpdate(kt, &dataiac.IacRepositoryBatchUpdateReq{
		Items: []dataiac.IacRepositoryUpdateField{{
			ID:            repositoryID,
			LatestVersion: version,
		}},
	})
	if err != nil {
		logs.Errorf("update iac repository latest_version failed, err: %v, repository_id: %s, version: %s, rid: %s",
			err, repositoryID, version, kt.Rid)
		return preserveErrCode(err)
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
