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
	"hcm/cmd/iac-server/service/capability"
	"hcm/pkg/api/core"
	coreiac "hcm/pkg/api/core/iac"
	dataiac "hcm/pkg/api/data-service/iac"
	iacproto "hcm/pkg/api/iac-server"
	"hcm/pkg/criteria/enumor"
	"hcm/pkg/criteria/errf"
	"hcm/pkg/dal/dao/tools"
	"hcm/pkg/iac/iacspec"
	"hcm/pkg/kit"
	"hcm/pkg/logs"
	"hcm/pkg/rest"
	"hcm/pkg/runtime/filter"
)

// specNodeMetaFields 用于节点列表查询，显式跳过 content 大字段以控制单层载荷体积。
var specNodeMetaFields = []string{
	"id",
	"parent_id",
	"level",
	"node_type",
	"node_name",
	"children_node_ids",
	"file_size",
}

// ListSpec 分页查询指定仓库下的 Spec 版本列表，未显式指定 status 过滤时默认仅返回 status="uploaded" 的生效版本。
func (svc *service) ListSpec(cts *rest.Contexts) (any, error) {
	bkBizID, err := capability.ParseAndAuthorizeBiz(cts, svc.authorizer)
	if err != nil {
		return nil, err
	}

	repositoryID := cts.PathParameter("repository_id").String()
	if len(repositoryID) == 0 {
		return nil, errf.New(errf.InvalidParameter, "repository_id is required")
	}

	req := new(iacproto.ListSpecReq)
	if err := cts.DecodeInto(req); err != nil {
		logs.Errorf("list iac spec decode request failed, err: %v, rid: %s", err, cts.Kit.Rid)
		return nil, errf.NewFromErr(errf.DecodeRequestFailed, err)
	}
	if err := req.Validate(); err != nil {
		logs.Errorf("list iac spec validate request failed, err: %v, rid: %s", err, cts.Kit.Rid)
		return nil, errf.NewFromErr(errf.InvalidParameter, err)
	}

	if _, err := svc.getBizRepository(cts.Kit, bkBizID, repositoryID); err != nil {
		return nil, err
	}

	baseRules := []filter.RuleFactory{
		tools.RuleEqual("bk_biz_id", bkBizID),
		tools.RuleEqual("repository_id", repositoryID),
	}
	if !filterHasField(req.Filter, "status") {
		baseRules = append(baseRules, tools.RuleEqual("status", enumor.IacSpecStatusUploaded))
	}

	expr := capability.MergeAndFilter(baseRules, req.Filter)
	res, err := svc.client.DataService().Global.IacSpec.List(cts.Kit, &dataiac.IacSpecListReq{
		Filter: expr,
		Page:   req.Page,
	})
	if err != nil {
		logs.Errorf("list iac spec via data-service failed, err: %v, repository_id: %s, rid: %s",
			err, repositoryID, cts.Kit.Rid)
		return nil, preserveErrCode(err)
	}

	if req.Page.Count {
		return &iacproto.ListSpecResp{Count: res.Count}, nil
	}
	return &iacproto.ListSpecResp{Details: res.Details}, nil
}

// GetSpec 单行查询指定 Spec 版本的元数据详情（不扫描 iac_spec_node），强制校验业务归属。
func (svc *service) GetSpec(cts *rest.Contexts) (any, error) {
	bkBizID, err := capability.ParseAndAuthorizeBiz(cts, svc.authorizer)
	if err != nil {
		return nil, err
	}

	specID := cts.PathParameter("spec_id").String()
	if len(specID) == 0 {
		return nil, errf.New(errf.InvalidParameter, "spec_id is required")
	}

	return svc.getBizSpec(cts.Kit, bkBizID, specID)
}

// ListSpecNodes 按层级与可选 node_ids 投影查询已生效 Spec 的目录树节点（跳过 content 字段），
// 支持空 node_ids 返回整层与非空 node_ids 精确点查，结果统一按目录在前、文件在后、名称升序排列。
func (svc *service) ListSpecNodes(cts *rest.Contexts) (any, error) {
	bkBizID, err := capability.ParseAndAuthorizeBiz(cts, svc.authorizer)
	if err != nil {
		return nil, err
	}

	specID := cts.PathParameter("spec_id").String()
	if len(specID) == 0 {
		return nil, errf.New(errf.InvalidParameter, "spec_id is required")
	}

	req := new(iacproto.ListSpecNodesReq)
	if err := cts.DecodeInto(req); err != nil {
		logs.Errorf("list iac spec nodes decode request failed, err: %v, rid: %s", err, cts.Kit.Rid)
		return nil, errf.NewFromErr(errf.DecodeRequestFailed, err)
	}
	if err := req.Validate(); err != nil {
		logs.Errorf("list iac spec nodes validate request failed, err: %v, rid: %s", err, cts.Kit.Rid)
		return nil, errf.NewFromErr(errf.InvalidParameter, err)
	}

	sp, err := svc.getBizSpec(cts.Kit, bkBizID, specID)
	if err != nil {
		return nil, err
	}
	if sp.Status != enumor.IacSpecStatusUploaded {
		return nil, errf.Newf(errf.InvalidParameter,
			"iac spec %s status is %s, only uploaded spec can be browsed", specID, sp.Status)
	}

	// 有 node_ids 时单次精确点查，空 node_ids 时分页拉取整层节点。
	var nodes []coreiac.IacSpecNode
	if len(req.NodeIDs) > 0 {
		nodes, err = svc.listSpecNodesByIDs(cts.Kit, specID, *req.Level, req.NodeIDs)
	} else {
		nodes, err = svc.listSpecNodesByLevel(cts.Kit, specID, *req.Level)
	}
	if err != nil {
		return nil, err
	}

	details, err := convertSpecNodeMetas(nodes)
	if err != nil {
		return nil, err
	}

	return &iacproto.ListSpecNodesResp{Details: details}, nil
}

// listSpecNodesByIDs 按 spec_id、层级与指定 node_ids 单次精确点查节点元数据（跳过 content）。
func (svc *service) listSpecNodesByIDs(kt *kit.Kit, specID string, level int,
	nodeIDs []string) ([]coreiac.IacSpecNode, error) {

	res, err := svc.client.DataService().Global.IacSpecNode.List(kt, &dataiac.IacSpecNodeListReq{
		Fields: specNodeMetaFields,
		Filter: tools.ExpressionAnd(
			tools.RuleEqual("spec_id", specID),
			tools.RuleEqual("level", level),
			tools.RuleIn("id", nodeIDs),
		),
		Page: &core.BasePage{Start: 0, Limit: uint(len(nodeIDs))},
	})
	if err != nil {
		logs.Errorf("list iac spec nodes by ids failed, err: %v, spec_id: %s, rid: %s", err, specID, kt.Rid)
		return nil, preserveErrCode(err)
	}
	if res == nil {
		return nil, nil
	}
	return res.Details, nil
}

// listSpecNodesByLevel 分页拉取指定 spec_id 下某一层级的全部节点元数据（跳过 content）。
func (svc *service) listSpecNodesByLevel(kt *kit.Kit, specID string, level int) ([]coreiac.IacSpecNode, error) {
	nodes := make([]coreiac.IacSpecNode, 0)
	var start uint32
	for {
		res, err := svc.client.DataService().Global.IacSpecNode.List(kt, &dataiac.IacSpecNodeListReq{
			Fields: specNodeMetaFields,
			Filter: tools.ExpressionAnd(
				tools.RuleEqual("spec_id", specID),
				tools.RuleEqual("level", level),
			),
			Page: &core.BasePage{Start: start, Limit: core.DefaultMaxPageLimit},
		})
		if err != nil {
			logs.Errorf("list iac spec nodes by level failed, err: %v, spec_id: %s, level: %d, rid: %s",
				err, specID, level, kt.Rid)
			return nil, preserveErrCode(err)
		}
		if res == nil || len(res.Details) == 0 {
			break
		}
		nodes = append(nodes, res.Details...)
		if uint(len(res.Details)) < core.DefaultMaxPageLimit {
			break
		}
		start += uint32(core.DefaultMaxPageLimit)
	}
	return nodes, nil
}

// convertSpecNodeMetas 将节点统一按目录在前、文件在后、名称升序排列并转换为接口响应 DTO。
func convertSpecNodeMetas(nodes []coreiac.IacSpecNode) ([]iacproto.SpecNodeMeta, error) {
	iacspec.SortSpecNodes(nodes)

	details := make([]iacproto.SpecNodeMeta, 0, len(nodes))
	for i := range nodes {
		n := &nodes[i]
		metaItem := iacproto.SpecNodeMeta{
			ID:       n.ID,
			ParentID: n.ParentID,
			Level:    n.Level,
			NodeType: n.NodeType,
			NodeName: n.NodeName,
			FileSize: n.FileSize,
		}
		if n.NodeType == enumor.IacSpecNodeTypeDir {
			childIDs, err := iacspec.ParseChildrenNodeIDs(n.ChildrenNodeIDs)
			if err != nil {
				return nil, err
			}
			metaItem.ChildrenNodeIDs = childIDs
		}
		details = append(details, metaItem)
	}
	return details, nil
}

// GetSpecNodeFile 按节点主键点查单个已生效 Spec 的 .tf 文件正文，拒绝目录节点或跨版本节点访问。
func (svc *service) GetSpecNodeFile(cts *rest.Contexts) (any, error) {
	bkBizID, err := capability.ParseAndAuthorizeBiz(cts, svc.authorizer)
	if err != nil {
		return nil, err
	}

	specID := cts.PathParameter("spec_id").String()
	nodeID := cts.PathParameter("id").String()
	if len(specID) == 0 || len(nodeID) == 0 {
		return nil, errf.New(errf.InvalidParameter, "spec_id and id are required")
	}

	sp, err := svc.getBizSpec(cts.Kit, bkBizID, specID)
	if err != nil {
		return nil, err
	}
	if sp.Status != enumor.IacSpecStatusUploaded {
		return nil, errf.Newf(errf.RecordNotFound, "iac spec %s is not uploaded", specID)
	}

	res, err := svc.client.DataService().Global.IacSpecNode.List(cts.Kit, &dataiac.IacSpecNodeListReq{
		Filter: tools.EqualExpression("id", nodeID),
		Page:   &core.BasePage{Start: 0, Limit: 1},
	})
	if err != nil {
		logs.Errorf("get iac spec node file failed, err: %v, spec_id: %s, node_id: %s, rid: %s",
			err, specID, nodeID, cts.Kit.Rid)
		return nil, preserveErrCode(err)
	}
	if res == nil || len(res.Details) == 0 {
		return nil, errf.Newf(errf.RecordNotFound, "iac spec file node %s not found", nodeID)
	}

	row := &res.Details[0]
	// 严格校验节点归属当前 spec_id 且为 file 类型，目录节点或跨版本节点一律返回 RecordNotFound。
	if row.SpecID != specID || row.NodeType != enumor.IacSpecNodeTypeFile {
		return nil, errf.Newf(errf.RecordNotFound, "iac spec file node %s not found", nodeID)
	}

	var content string
	if row.Content != nil {
		content = *row.Content
	}
	return &iacproto.GetSpecNodeFileResp{
		SpecID:   row.SpecID,
		ID:       row.ID,
		ParentID: row.ParentID,
		Level:    row.Level,
		NodeType: row.NodeType,
		NodeName: row.NodeName,
		FileSize: row.FileSize,
		Content:  content,
	}, nil
}

// filterHasField 递归检查用户过滤表达式中是否已显式指定目标字段名。
func filterHasField(expr *filter.Expression, field string) bool {
	if expr == nil {
		return false
	}
	for _, rf := range expr.Rules {
		switch r := rf.(type) {
		case *filter.AtomRule:
			if r.Field == field {
				return true
			}
		case *filter.Expression:
			if filterHasField(r, field) {
				return true
			}
		}
	}
	return false
}
