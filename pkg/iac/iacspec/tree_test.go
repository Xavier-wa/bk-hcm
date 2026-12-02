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
	"fmt"
	"testing"

	coreiac "hcm/pkg/api/core/iac"
	"hcm/pkg/criteria/enumor"
	"hcm/pkg/dal/table/types"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBuildTreeAndRestoreRoundTrip(t *testing.T) {
	modules := map[string]map[string]string{
		".": {
			"variables.tf": `variable "env" {}`,
			"main.tf":      `resource "tencentcloud_vpc" "main" {}`,
		},
		"./modules/net/sub": {
			"vpc.tf": `resource "tencentcloud_subnet" "s" {}`,
		},
		"./alpha": {
			"a.tf": `locals { a = 1 }`,
		},
	}

	tree, err := BuildTree(modules)
	require.NoError(t, err)
	require.NotNil(t, tree.Root)

	// 验证 level=0 根节点
	assert.Equal(t, ".", tree.Root.NodeName)
	assert.Equal(t, 0, tree.Root.Level)
	assert.Equal(t, enumor.IacSpecNodeTypeDir, tree.Root.NodeType)

	// 验证根目录子节点排序：dir(alpha, modules) 在前，file(main.tf, variables.tf) 在后
	require.Len(t, tree.Root.Children, 4)
	assert.Equal(t, "alpha", tree.Root.Children[0].NodeName)
	assert.Equal(t, enumor.IacSpecNodeTypeDir, tree.Root.Children[0].NodeType)
	assert.Equal(t, "modules", tree.Root.Children[1].NodeName)
	assert.Equal(t, enumor.IacSpecNodeTypeDir, tree.Root.Children[1].NodeType)
	assert.Equal(t, "main.tf", tree.Root.Children[2].NodeName)
	assert.Equal(t, enumor.IacSpecNodeTypeFile, tree.Root.Children[2].NodeType)
	assert.Equal(t, "variables.tf", tree.Root.Children[3].NodeName)
	assert.Equal(t, enumor.IacSpecNodeTypeFile, tree.Root.Children[3].NodeType)

	// 模拟自顶向下按层写入数据库并生成主键 ID
	nodeIDByPath := make(map[string]string)
	dbNodes := make(map[string]coreiac.IacSpecNode)
	nextID := 1
	for lvl := range tree.Levels {
		batches := tree.SplitLevelBatches(lvl, BatchPlanOptions{MaxBatchFiles: 2, MaxBatchBytes: 64})
		for _, batch := range batches {
			for _, n := range batch {
				id := fmt.Sprintf("node-%d", nextID)
				nextID++
				nodeIDByPath[n.Path] = id
				parentID := ""
				if n.ParentPath != "" {
					parentID = nodeIDByPath[n.ParentPath]
					require.NotEmpty(t, parentID)
				}
				var contentPtr *string
				if n.NodeType == enumor.IacSpecNodeTypeFile {
					c := n.Content
					contentPtr = &c
				}
				dbNodes[id] = coreiac.IacSpecNode{
					ID:       id,
					ParentID: parentID,
					Level:    n.Level,
					NodeType: n.NodeType,
					NodeName: n.NodeName,
					FileSize: n.FileSize,
					Content:  contentPtr,
				}
			}
		}
	}

	// 回填所有目录节点的 children_node_ids
	backfills, err := tree.BuildDirBackfills(nodeIDByPath)
	require.NoError(t, err)
	assert.Len(t, backfills, 5) // ".", "alpha", "modules", "modules/net", "modules/net/sub"
	for _, bf := range backfills {
		raw, err := json.Marshal(bf.ChildrenNodeIDs)
		require.NoError(t, err)
		jf := types.JsonField(raw)
		rec := dbNodes[bf.NodeID]
		rec.ChildrenNodeIDs = &jf
		dbNodes[bf.NodeID] = rec
	}

	allNodes := make([]coreiac.IacSpecNode, 0, len(dbNodes))
	for _, rec := range dbNodes {
		allNodes = append(allNodes, rec)
	}

	// 验证从已落库节点沿 children_node_ids 还原出与原始完全一致的 modules
	restored, err := RestoreModulesFromNodes(allNodes)
	require.NoError(t, err)
	assert.Equal(t, map[string]map[string][]byte{
		".": {
			"main.tf":      []byte(`resource "tencentcloud_vpc" "main" {}`),
			"variables.tf": []byte(`variable "env" {}`),
		},
		"./alpha": {
			"a.tf": []byte(`locals { a = 1 }`),
		},
		"./modules/net/sub": {
			"vpc.tf": []byte(`resource "tencentcloud_subnet" "s" {}`),
		},
	}, restored)
}

func TestSplitLevelBatchesByBytesAndCount(t *testing.T) {
	modules := map[string]map[string]string{
		".": {
			"a.tf": "1234567890", // 10 bytes
			"b.tf": "1234567890", // 10 bytes
			"c.tf": "1234567890", // 10 bytes
			"d.tf": "1234567890", // 10 bytes
		},
	}
	tree, err := BuildTree(modules)
	require.NoError(t, err)

	// 按字节上限 25 切片：每批最多 2 个文件（20 <= 25, 30 > 25）
	byBytes := tree.SplitLevelBatches(1, BatchPlanOptions{MaxBatchFiles: 100, MaxBatchBytes: 25})
	require.Len(t, byBytes, 2)
	assert.Len(t, byBytes[0], 2)
	assert.Len(t, byBytes[1], 2)

	// 按行数上限 3 切片：3 + 1
	byCount := tree.SplitLevelBatches(1, BatchPlanOptions{MaxBatchFiles: 3, MaxBatchBytes: 1024})
	require.Len(t, byCount, 2)
	assert.Len(t, byCount[0], 3)
	assert.Len(t, byCount[1], 1)
}
