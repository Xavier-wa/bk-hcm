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

package constant

// IaC 仓库与 Spec 元数据长度、格式与查询上限常量。
const (
	// IacRepoNameMinLen 仓库名称最小长度。
	IacRepoNameMinLen = 1
	// IacRepoNameMaxLen 仓库名称最大长度。
	IacRepoNameMaxLen = 128
	// IacSpecVersionMinLen Spec 版本号最小长度。
	IacSpecVersionMinLen = 1
	// IacSpecVersionMaxLen Spec 版本号最大长度。
	IacSpecVersionMaxLen = 64
	// IacSpecVersionPattern Spec 版本号合法字符正则表达式。
	IacSpecVersionPattern = `^[A-Za-z0-9._-]+$`
	// IacMemoMaxLen 仓库与 Spec 备注最大长度。
	IacMemoMaxLen = 255
	// IacSpecNodeNameMaxLen 目录名与文件名的最大长度。
	IacSpecNodeNameMaxLen = 256
	// IacSpecListNodesMaxIDs 节点列表接口单次允许指定的最大 node_ids 数量。
	IacSpecListNodesMaxIDs = 100
)

// IaC Spec 上传体积、分批与超时配置默认值常量。
const (
	// DefaultIacSpecMaxArchiveBytes 上传请求体与解压有效内容默认上限（200MB）。
	DefaultIacSpecMaxArchiveBytes int64 = 200 * 1024 * 1024
	// DefaultIacSpecMaxSingleFileBytes 单个 .tf 文件默认大小上限（1MB）。
	DefaultIacSpecMaxSingleFileBytes int64 = 1 * 1024 * 1024
	// DefaultIacSpecMaxTfstateBytes 单份初始导入 terraform.tfstate 默认大小上限（32MB）。
	DefaultIacSpecMaxTfstateBytes int64 = 32 * 1024 * 1024
	// DefaultIacSpecMaxBatchBytes 节点单批写入默认字节上限（4MB）。
	DefaultIacSpecMaxBatchBytes int64 = 4 * 1024 * 1024
	// DefaultIacSpecMaxBatchFiles 节点单批写入默认行数上限。
	DefaultIacSpecMaxBatchFiles = 100
	// DefaultIacSpecUploadWriteTimeoutSec 节点写库阶段默认硬超时时间（秒）。
	DefaultIacSpecUploadWriteTimeoutSec = 30
	// DefaultIacSpecUploadingExpireSec 上传中版本默认超期阈值（秒）。
	DefaultIacSpecUploadingExpireSec = 45
	// DefaultIacSpecCleanupIntervalSec 后台残留清理任务默认巡检间隔（秒）。
	DefaultIacSpecCleanupIntervalSec = 300
	// IacSpecImmediateCleanupTimeoutSec 上传失败或超时后的即时清理上下文超时（秒）。
	IacSpecImmediateCleanupTimeoutSec = 10
)

// IaC Spec 文件过滤与目录树构建相关常量。
const (
	// IacSpecRootNodeName 目录树根节点名称。
	IacSpecRootNodeName = "."
	// IacSpecTFJSONFileSuffix 明确拒绝的 JSON 格式 Terraform 配置文件后缀。
	IacSpecTFJSONFileSuffix = ".tf.json"
	// IacSpecOverrideFileName 明确拒绝的覆盖配置文件名。
	IacSpecOverrideFileName = "override.tf"
	// IacSpecOverrideFileSuffix 明确拒绝的带前缀覆盖配置文件后缀。
	IacSpecOverrideFileSuffix = "_override.tf"
	// IacSpecTfstateFileName 压缩包根目录允许提取的默认状态文件名。
	IacSpecTfstateFileName = "terraform.tfstate"
	// IacSpecTfstateFileSuffix Terraform 状态文件后缀。
	IacSpecTfstateFileSuffix = ".tfstate"
	// IacSpecTfstateBackupFileName Terraform 默认备份状态文件名（静默跳过）。
	IacSpecTfstateBackupFileName = "terraform.tfstate.backup"
	// IacSpecTfstateBackupSuffix Terraform 状态备份文件后缀（配合含 .tfstate. 的文件名静默跳过）。
	IacSpecTfstateBackupSuffix = ".backup"
	// IacSpecTfstateLockFileName Terraform 状态锁文件名（静默跳过）。
	IacSpecTfstateLockFileName = ".terraform.tfstate.lock.info"
	// IacSpecMultipartFormMaxMemory 是 ParseMultipartForm 的 maxMemory（32MB）。
	// file 字段在该上限内保留在内存中，超出部分由标准库写入临时文件，解析结束后删除。
	IacSpecMultipartFormMaxMemory int64 = 32 * 1024 * 1024
)

// IacSpecTFFileSuffixes 允许入库的 Terraform 配置文件最后一段扩展名。
// 调用方用 path.Ext 取出扩展名后在此集合中查找。后续支持新的单段扩展名时追加到此集合。
var IacSpecTFFileSuffixes = map[string]struct{}{
	TFFileSuffix: {},
}

// IacSpecIgnoredDirs 上传过滤时静默跳过的目录名集合。
var IacSpecIgnoredDirs = map[string]struct{}{
	".git":       {},
	".terraform": {},
	"__MACOSX":   {},
}
