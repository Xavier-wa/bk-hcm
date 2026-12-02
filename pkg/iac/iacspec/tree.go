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

package iacspec

import (
	"encoding/json"
	"sort"
	"strings"

	coreiac "hcm/pkg/api/core/iac"
	"hcm/pkg/criteria/constant"
	"hcm/pkg/criteria/enumor"
	"hcm/pkg/criteria/errf"
	"hcm/pkg/dal/table/types"
)

// TreeNode 表示内存目录树上的单个目录或文件节点。
type TreeNode struct {
	// Path 节点逻辑路径，根目录为 "."，子目录或文件为 "modules"、"modules/net/vpc.tf" 形式。
	Path string
	// ParentPath 父目录逻辑路径，根目录为空字符串。
	ParentPath string
	// Level 节点层级，根目录为 0，逐层递增。
	Level int
	// NodeType 节点类型（dir 或 file）。
	NodeType enumor.IacSpecNodeType
	// NodeName 当前节点名称，根目录为 "."。
	NodeName string
	// FileSize 文件字节数，目录节点为 0。
	FileSize int64
	// Content 文件文本内容，目录节点为空字符串。
	Content string
	// Children 直接子节点列表，已按目录在前、文件在后、同类型按名称升序排列。
	Children []*TreeNode
}

// NodeTree 保存完整的内存目录树及按层级展开的节点切片。
type NodeTree struct {
	// Root level=0 的根目录节点（node_name="."）。
	Root *TreeNode
	// Levels 按层级 0..N 组织的节点切片，便于自顶向下按层批量落库。
	Levels [][]*TreeNode
}

// BatchPlanOptions 定义按层切分节点写入批次的行数与字节上限。
type BatchPlanOptions struct {
	// MaxBatchFiles 单批最大节点行数，未设置时取默认值 100。
	MaxBatchFiles int
	// MaxBatchBytes 单批最大节点内容总字节数，未设置时取默认值 4MB。
	MaxBatchBytes int64
}

// withDefaults 返回填充默认值后的 BatchPlanOptions。
func (o BatchPlanOptions) withDefaults() BatchPlanOptions {
	if o.MaxBatchFiles <= 0 {
		o.MaxBatchFiles = constant.DefaultIacSpecMaxBatchFiles
	}
	if o.MaxBatchBytes <= 0 {
		o.MaxBatchBytes = constant.DefaultIacSpecMaxBatchBytes
	}
	return o
}

// DirChildrenBackfill 表示单个目录节点待回填的直接子节点 ID 列表。
type DirChildrenBackfill struct {
	// NodeID 目录节点在数据库中的主键 ID。
	NodeID string
	// ChildrenNodeIDs 按目录在前、文件在后、名称升序排列的直接子节点主键 ID 列表。
	ChildrenNodeIDs []string
}

// BuildTree 从规范化后的 modules（key 为 "." 或 "./sub/dir"）自根目录递归构建完整内存目录树，
// 自动补齐 level=0 根目录 "." 及所有缺失的中间祖先目录，并按层级汇总到 NodeTree.Levels。
func BuildTree(modules map[string]map[string]string) (*NodeTree, error) {
	if len(modules) == 0 {
		return nil, errf.New(errf.InvalidParameter, "modules cannot be empty")
	}

	// 1. 将所有模块路径与文件整理成「目录 -> 直接子目录集合」与「目录 -> 文件内容映射」，补齐全部中间祖先目录。
	subDirs := make(map[string]map[string]struct{})
	dirFiles := make(map[string]map[string]string)
	ensureDir := func(dirPath string) {
		if _, ok := subDirs[dirPath]; !ok {
			subDirs[dirPath] = make(map[string]struct{})
		}
		if _, ok := dirFiles[dirPath]; !ok {
			dirFiles[dirPath] = make(map[string]string)
		}
	}
	ensureDir(constant.IacSpecRootNodeName)

	// 2. 从根目录 "." 递归构建整棵内存目录树并按规则排序子节点。
	fileCount := 0
	for modKey, files := range modules {
		if len(files) == 0 {
			continue
		}
		trimmed := strings.TrimPrefix(strings.TrimSpace(modKey), "./")
		curPath := constant.IacSpecRootNodeName
		if trimmed != "" && trimmed != "." {
			segs := strings.Split(trimmed, "/")
			for _, seg := range segs {
				if seg == "" || seg == "." {
					continue
				}
				nextPath := seg
				if curPath != constant.IacSpecRootNodeName {
					nextPath = curPath + "/" + seg
				}
				ensureDir(curPath)
				ensureDir(nextPath)
				subDirs[curPath][seg] = struct{}{}
				curPath = nextPath
			}
		}

		ensureDir(curPath)
		for fileName, content := range files {
			dirFiles[curPath][fileName] = content
			fileCount++
		}
	}
	if fileCount == 0 {
		return nil, errf.New(errf.InvalidParameter, "modules contain no files")
	}

	// 2. 从根目录 "." 递归构建整棵内存目录树并按规则排序子节点。
	root := buildDirNodeRecursive(constant.IacSpecRootNodeName, "", constant.IacSpecRootNodeName, 0, subDirs, dirFiles)

	// 3. 按层级收集节点，供上游自顶向下分批调用 BatchCreate。
	tree := &NodeTree{Root: root}
	collectLevelsRecursive(root, tree)
	return tree, nil
}

// buildDirNodeRecursive 递归构造指定目录及其所有直接子目录和文件节点。
func buildDirNodeRecursive(dirPath, parentPath, nodeName string, level int,
	subDirs map[string]map[string]struct{}, dirFiles map[string]map[string]string) *TreeNode {

	node := &TreeNode{
		Path:       dirPath,
		ParentPath: parentPath,
		Level:      level,
		NodeType:   enumor.IacSpecNodeTypeDir,
		NodeName:   nodeName,
	}

	children := make([]*TreeNode, 0, len(subDirs[dirPath])+len(dirFiles[dirPath]))

	// 先构建子目录节点并递归向下展开。
	for childDirName := range subDirs[dirPath] {
		childPath := childDirName
		if dirPath != constant.IacSpecRootNodeName {
			childPath = dirPath + "/" + childDirName
		}
		childNode := buildDirNodeRecursive(childPath, dirPath, childDirName, level+1, subDirs, dirFiles)
		children = append(children, childNode)
	}

	// 再挂接当前目录下的文件节点。
	for fileName, content := range dirFiles[dirPath] {
		filePath := fileName
		if dirPath != constant.IacSpecRootNodeName {
			filePath = dirPath + "/" + fileName
		}
		children = append(children, &TreeNode{
			Path:       filePath,
			ParentPath: dirPath,
			Level:      level + 1,
			NodeType:   enumor.IacSpecNodeTypeFile,
			NodeName:   fileName,
			FileSize:   int64(len(content)),
			Content:    content,
		})
	}

	// 统一按目录在前、文件在后、同类型按名称升序排列。
	sort.Slice(children, func(i, j int) bool {
		return compareNodeOrder(children[i].NodeType, children[i].NodeName,
			children[j].NodeType, children[j].NodeName)
	})
	node.Children = children
	return node
}

// collectLevelsRecursive 递归将节点按层级归类到 NodeTree.Levels 中。
func collectLevelsRecursive(node *TreeNode, tree *NodeTree) {
	for len(tree.Levels) <= node.Level {
		tree.Levels = append(tree.Levels, nil)
	}
	tree.Levels[node.Level] = append(tree.Levels[node.Level], node)
	for _, child := range node.Children {
		collectLevelsRecursive(child, tree)
	}
}

// SplitLevelBatches 将指定层级的节点按行数上限（MaxBatchFiles）和内容字节上限（MaxBatchBytes）切分为多批。
func (t *NodeTree) SplitLevelBatches(level int, opt BatchPlanOptions) [][]*TreeNode {
	if t == nil || level < 0 || level >= len(t.Levels) || len(t.Levels[level]) == 0 {
		return nil
	}
	opt = opt.withDefaults()

	nodes := t.Levels[level]
	batches := make([][]*TreeNode, 0, (len(nodes)+opt.MaxBatchFiles-1)/opt.MaxBatchFiles)
	curBatch := make([]*TreeNode, 0, opt.MaxBatchFiles)
	var curBytes int64

	for _, n := range nodes {
		nodeBytes := n.FileSize
		// 当前批次非空且追加本节点会超过行数或字节上限时，先落定当前批次再开新批。
		if len(curBatch) > 0 && (len(curBatch) >= opt.MaxBatchFiles || curBytes+nodeBytes > opt.MaxBatchBytes) {
			batches = append(batches, curBatch)
			curBatch = make([]*TreeNode, 0, opt.MaxBatchFiles)
			curBytes = 0
		}
		curBatch = append(curBatch, n)
		curBytes += nodeBytes
	}
	if len(curBatch) > 0 {
		batches = append(batches, curBatch)
	}
	return batches
}

// BuildDirBackfills 根据「节点逻辑路径 -> 数据库主键 ID」映射，生成所有目录节点的 children_node_ids 回填列表。
func (t *NodeTree) BuildDirBackfills(nodeIDByPath map[string]string) ([]DirChildrenBackfill, error) {
	if t == nil || t.Root == nil {
		return nil, errf.New(errf.InvalidParameter, "node tree is empty")
	}

	backfills := make([]DirChildrenBackfill, 0)
	for _, levelNodes := range t.Levels {
		for _, n := range levelNodes {
			if n.NodeType != enumor.IacSpecNodeTypeDir {
				continue
			}
			dirID, ok := nodeIDByPath[n.Path]
			if !ok || dirID == "" {
				return nil, errf.Newf(errf.Aborted, "missing created node id for dir %q", n.Path)
			}
			childIDs := make([]string, 0, len(n.Children))
			for _, child := range n.Children {
				childID, ok := nodeIDByPath[child.Path]
				if !ok || childID == "" {
					return nil, errf.Newf(errf.Aborted, "missing created node id for child %q", child.Path)
				}
				childIDs = append(childIDs, childID)
			}
			backfills = append(backfills, DirChildrenBackfill{
				NodeID:          dirID,
				ChildrenNodeIDs: childIDs,
			})
		}
	}
	return backfills, nil
}

// RestoreModulesFromNodes 从已落库的全部 iac_spec_node 记录中，自 level=0 根节点沿 children_node_ids 递归还原
// 可直接传给 iacparser.Parse 的 modules（根目录 key 为 "."，子目录 key 为 "./sub/dir"）。
func RestoreModulesFromNodes(nodes []coreiac.IacSpecNode) (map[string]map[string][]byte, error) {
	if len(nodes) == 0 {
		return nil, errf.New(errf.InvalidParameter, "spec nodes cannot be empty")
	}

	nodeByID := make(map[string]coreiac.IacSpecNode, len(nodes))
	var root *coreiac.IacSpecNode
	for i := range nodes {
		n := nodes[i]
		nodeByID[n.ID] = n
		if n.Level == 0 && n.NodeType == enumor.IacSpecNodeTypeDir && n.NodeName == constant.IacSpecRootNodeName {
			copied := n
			root = &copied
		}
	}
	if root == nil {
		return nil, errf.New(errf.Aborted, "root spec node (level=0, name='.') not found")
	}

	modules := make(map[string]map[string][]byte)
	visited := make(map[string]bool, len(nodes))
	if err := restoreDirRecursive(*root, constant.IacSpecRootNodeName, nodeByID, visited, modules); err != nil {
		return nil, err
	}
	if len(modules) == 0 {
		return nil, errf.New(errf.Aborted, "no file nodes restored from spec tree")
	}
	return modules, nil
}

// restoreDirRecursive 沿目录节点的 children_node_ids 递归遍历并将文件正文收集到 modules 对应目录键下。
func restoreDirRecursive(dirNode coreiac.IacSpecNode, modKey string, nodeByID map[string]coreiac.IacSpecNode,
	visited map[string]bool, modules map[string]map[string][]byte) error {

	if visited[dirNode.ID] {
		return errf.Newf(errf.Aborted, "cycle detected in spec node tree at id %q", dirNode.ID)
	}
	visited[dirNode.ID] = true

	childIDs, err := ParseChildrenNodeIDs(dirNode.ChildrenNodeIDs)
	if err != nil {
		return err
	}

	for _, childID := range childIDs {
		child, ok := nodeByID[childID]
		if !ok {
			return errf.Newf(errf.Aborted, "missing child spec node %q referenced by dir %q", childID, dirNode.ID)
		}
		switch child.NodeType {
		case enumor.IacSpecNodeTypeDir:
			nextKey := "./" + child.NodeName
			if modKey != constant.IacSpecRootNodeName {
				nextKey = modKey + "/" + child.NodeName
			}
			if err := restoreDirRecursive(child, nextKey, nodeByID, visited, modules); err != nil {
				return err
			}
		case enumor.IacSpecNodeTypeFile:
			if _, exists := modules[modKey]; !exists {
				modules[modKey] = make(map[string][]byte)
			}
			var content string
			if child.Content != nil {
				content = *child.Content
			}
			modules[modKey][child.NodeName] = []byte(content)
		default:
			return errf.Newf(errf.Aborted, "unknown spec node type %q for id %q", child.NodeType, child.ID)
		}
	}
	return nil
}

// ParseChildrenNodeIDs 解析目录节点的 children_node_ids JSON 数组字段。
func ParseChildrenNodeIDs(raw *types.JsonField) ([]string, error) {
	if raw == nil {
		return []string{}, nil
	}
	s := strings.TrimSpace(string(*raw))
	if s == "" || s == "null" {
		return []string{}, nil
	}
	var ids []string
	if err := json.Unmarshal([]byte(s), &ids); err != nil {
		return nil, errf.Newf(errf.Aborted, "unmarshal children_node_ids failed: %v", err)
	}
	if ids == nil {
		return []string{}, nil
	}
	return ids, nil
}

// SortSpecNodes 将节点切片统一按目录在前、文件在后、同类型按 node_name 字典升序排列。
func SortSpecNodes(nodes []coreiac.IacSpecNode) {
	sort.Slice(nodes, func(i, j int) bool {
		return compareNodeOrder(nodes[i].NodeType, nodes[i].NodeName, nodes[j].NodeType, nodes[j].NodeName)
	})
}

// compareNodeOrder 定义节点统一排序规则：目录优先于文件，同类型按名称字典升序。
func compareNodeOrder(typeA enumor.IacSpecNodeType, nameA string, typeB enumor.IacSpecNodeType, nameB string) bool {
	if typeA != typeB {
		return typeA == enumor.IacSpecNodeTypeDir
	}
	return nameA < nameB
}
