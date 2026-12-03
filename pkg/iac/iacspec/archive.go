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

// Package iacspec 提供 IaC Spec 压缩包与 JSON 源码过滤以及目录树构建和还原能力。
package iacspec

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"errors"
	"io"
	"os"
	"path"
	"strings"

	"hcm/pkg/criteria/constant"
	"hcm/pkg/criteria/errf"
)

// ExtractOptions 定义压缩包提取与 JSON modules 规范化的体积上限参数。
type ExtractOptions struct {
	// MaxArchiveBytes 总请求体与有效解压内容字节上限，未设置时取默认值 200MB。
	MaxArchiveBytes int64
	// MaxSingleFileBytes 单个 .tf 文件字节上限，未设置时取默认值 1MB。
	MaxSingleFileBytes int64
	// MaxTfstateBytes 单份根目录 terraform.tfstate 字节上限，未设置时取默认值 32MB。
	MaxTfstateBytes int64
}

// withDefaults 返回填充默认体积上限后的 ExtractOptions 副本。
func (o ExtractOptions) withDefaults() ExtractOptions {
	if o.MaxArchiveBytes <= 0 {
		o.MaxArchiveBytes = constant.DefaultIacSpecMaxArchiveBytes
	}
	if o.MaxSingleFileBytes <= 0 {
		o.MaxSingleFileBytes = constant.DefaultIacSpecMaxSingleFileBytes
	}
	if o.MaxTfstateBytes <= 0 {
		o.MaxTfstateBytes = constant.DefaultIacSpecMaxTfstateBytes
	}
	return o
}

// ArchiveExtractResult 汇总压缩包流式提取后的有效 .tf 模块映射及可选的根目录 terraform.tfstate 原文。
type ArchiveExtractResult struct {
	// Modules 规范化后的模块源码映射（根为 "."，子目录为 "./<dir>"），不包含任何 .tfstate 文件。
	Modules map[string]map[string]string
	// Tfstate 剥离单层外包目录后位于根目录的 terraform.tfstate 原文；未携带时为 nil。
	Tfstate []byte
}

// pathClass 表示单个路径经安全与白名单规则分类后的处理方式。
type pathClass uint8

const (
	pathClassIgnore pathClass = iota
	pathClassTF
	pathClassTfstateCandidate
)

// extractedFile 表示从压缩包中初步提取出的单个候选 .tf 文件。
type extractedFile struct {
	// relPath 清理后的相对路径（使用 '/' 分隔，不含前导 "./"）。
	relPath string
	// content 文件完整文本内容。
	content string
}

// extractedTfstate 表示压缩包流式遍历期间暂存的候选 terraform.tfstate 条目。
type extractedTfstate struct {
	rawPath string
	relPath string
	content []byte
}

// ExtractFromArchive 流式解析 .zip 或 .tar.gz/.tgz 压缩包并按安全与白名单规则过滤，
// 最终返回规范化的模块源码映射（根目录 key 为 "."，子目录 key 为 "./modules/net"）。
func ExtractFromArchive(filename string, reader io.Reader, opt ExtractOptions) (map[string]map[string]string, error) {
	res, err := ExtractSpecFromArchive(filename, reader, opt)
	if err != nil {
		return nil, err
	}
	return res.Modules, nil
}

// ExtractSpecFromArchive 流式解析压缩包，提取有效 .tf 模块源码与可选的根目录 terraform.tfstate 原文。
//
// 处理流程：
//  1. 单遍流式解压：普通 .tf 按 MaxSingleFileBytes 限流提取，备份与锁文件静默跳过，
//     非 terraform.tfstate 命名的 *.tfstate 或深度超过 2 层的路径直接报错拦截；
//  2. 遍历结束后根据顶层布局剥离最多一层唯一外包目录；
//  3. 仅当剥离后的候选状态路径恰好为根目录 "terraform.tfstate" 时提取为 Tfstate，子目录一律拒绝。
func ExtractSpecFromArchive(filename string, reader io.Reader, opt ExtractOptions) (*ArchiveExtractResult, error) {
	if reader == nil {
		return nil, errf.New(errf.InvalidParameter, "archive reader is nil")
	}
	opt = opt.withDefaults()

	lowerName := strings.ToLower(strings.TrimSpace(filename))
	var state *archiveExtractState
	var err error
	switch {
	case strings.HasSuffix(lowerName, ".zip"):
		state, err = extractZipFiles(reader, opt)
	case strings.HasSuffix(lowerName, ".tar.gz") || strings.HasSuffix(lowerName, ".tgz"):
		state, err = extractTarGzFiles(reader, opt)
	default:
		return nil, errf.Newf(errf.InvalidParameter, "unsupported archive format: %s, only .zip and .tar.gz are allowed",
			filename)
	}
	if err != nil {
		return nil, err
	}

	// 1. 剥离单层外包目录后校验候选 terraform.tfstate 必须位于工程根目录。
	tfstate, err := state.resolveTfstate()
	if err != nil {
		return nil, err
	}

	// 2. 组装有效 .tf 模块映射，确保 terraform.tfstate 原文绝不进入 Modules。
	modules, err := assembleModules(state.strippedFiles())
	if err != nil {
		return nil, err
	}

	return &ArchiveExtractResult{
		Modules: modules,
		Tfstate: tfstate,
	}, nil
}

// NormalizeModules 对 JSON 上传模式的 modules 映射执行与压缩包模式一致的安全校验与过滤，
// 返回规范化的模块源码映射（根目录 key 为 "."，子目录 key 为 "./sub/dir"）。
func NormalizeModules(rawModules map[string]map[string]string,
	opt ExtractOptions) (map[string]map[string]string, error) {

	opt = opt.withDefaults()
	if len(rawModules) == 0 {
		return nil, errf.New(errf.InvalidParameter, "modules cannot be empty")
	}

	var totalBytes int64
	files := make([]extractedFile, 0)
	for rawDir, fileMap := range rawModules {
		cleanDir, err := sanitizeModuleDirKey(rawDir)
		if err != nil {
			return nil, err
		}

		for rawName, content := range fileMap {
			if strings.ContainsAny(rawName, `/\`) {
				return nil, errf.Newf(errf.InvalidParameter, "invalid file name %q in module %q: must not contain path separator",
					rawName, rawDir)
			}
			relPath := rawName
			if cleanDir != "" {
				relPath = cleanDir + "/" + rawName
			}

			// 执行路径段安全校验、忽略项过滤与禁止文件拦截（JSON 模式 modules 内禁止传入任何 *.tfstate）。
			segs, err := splitAndValidateRelPath(relPath)
			if err != nil {
				return nil, err
			}
			cls, err := classifyPath(relPath, segs, false)
			if err != nil {
				return nil, err
			}
			if cls != pathClassTF {
				continue
			}

			// 校验单文件与总有效内容体积上限。
			fileSize := int64(len(content))
			if fileSize > opt.MaxSingleFileBytes {
				return nil, errf.Newf(errf.InvalidParameter, "file %q size %d exceeds max single file limit %d",
					relPath, fileSize, opt.MaxSingleFileBytes)
			}
			totalBytes += fileSize
			if totalBytes > opt.MaxArchiveBytes {
				return nil, errf.Newf(errf.InvalidParameter, "total extracted size exceeds max archive limit %d",
					opt.MaxArchiveBytes)
			}

			files = append(files, extractedFile{
				relPath: strings.Join(segs, "/"),
				content: content,
			})
		}
	}

	return assembleModules(files)
}

// archiveExtractState 维护压缩包流式遍历期间的已提取文件、候选状态文件、累计解压字节与顶层布局状态。
type archiveExtractState struct {
	files             []extractedFile
	tfstateCandidates []extractedTfstate
	totalExtracted    int64
	opt               ExtractOptions
	// hasRootFile 表示压缩包根目录是否存在任意非忽略文件（含非 .tf 文件，如 README.md、terraform.tfvars）。
	hasRootFile bool
	// topDirs 记录压缩包顶层出现过的非忽略目录名集合。
	topDirs map[string]struct{}
}

// newArchiveExtractState 初始化压缩包流式提取状态。
func newArchiveExtractState(opt ExtractOptions, initCap int) *archiveExtractState {
	return &archiveExtractState{
		files:   make([]extractedFile, 0, initCap),
		opt:     opt,
		topDirs: make(map[string]struct{}),
	}
}

// extractZipFiles 限流读取 .zip 压缩包并流式过滤出有效 .tf 文件及顶层布局信息。
func extractZipFiles(reader io.Reader, opt ExtractOptions) (*archiveExtractState, error) {
	// 限制原始压缩包读取字节数，防止超大请求体耗尽内存。
	rawBytes, err := readAllWithLimit(reader, opt.MaxArchiveBytes)
	if err != nil {
		return nil, errf.Newf(errf.InvalidParameter, "archive size exceeds max limit %d", opt.MaxArchiveBytes)
	}

	zr, err := zip.NewReader(bytes.NewReader(rawBytes), int64(len(rawBytes)))
	if err != nil {
		return nil, errf.Newf(errf.InvalidParameter, "invalid zip archive: %v", err)
	}

	state := newArchiveExtractState(opt, len(zr.File))
	for _, zf := range zr.File {
		// 硬拦截软链接，防止路径逃逸。
		if zf.Mode()&os.ModeSymlink != 0 {
			return nil, errf.Newf(errf.InvalidParameter, "symlink is not allowed: %s", zf.Name)
		}

		// 即使为目录条目也需校验路径安全性（如拦截含 ".." 的危险目录），并记录非忽略顶层目录。
		if zf.FileInfo().IsDir() {
			if err := state.recordDirEntry(zf.Name); err != nil {
				return nil, err
			}
			continue
		}

		if err := state.appendAllowedSpecFile(zf.Name, zf.Open); err != nil {
			return nil, err
		}
	}
	return state, nil
}

// extractTarGzFiles 限流解压 .tar.gz/.tgz 流并逐条目过滤有效 .tf 文件及顶层布局信息。
func extractTarGzFiles(reader io.Reader, opt ExtractOptions) (*archiveExtractState, error) {
	// 1. 限制压缩流本身的读取量。多读 1 字节用来区分“刚好等于上限”和“已经超过上限”。
	limited := &io.LimitedReader{R: reader, N: opt.MaxArchiveBytes + 1}
	// 2. 先解 gzip，再按 tar 条目顺序读取。关闭 gzip 只释放解压器，不关闭原始输入流。
	gz, err := gzip.NewReader(limited)
	if err != nil {
		return nil, errf.Newf(errf.InvalidParameter, "invalid gzip archive: %v", err)
	}
	defer func() { _ = gz.Close() }()

	tr := tar.NewReader(gz)
	state := newArchiveExtractState(opt, 0)

	for {
		// 3. 取下一条目。正常结束返回 EOF；额度耗尽时把读取失败视为压缩包超限，其余视为包损坏。
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			if limited.N == 0 {
				return nil, errf.Newf(errf.InvalidParameter, "archive size exceeds max limit %d", opt.MaxArchiveBytes)
			}
			return nil, errf.Newf(errf.InvalidParameter, "invalid tar archive: %v", err)
		}
		// 当前条目头刚好把多读的那 1 字节用完，说明压缩包大于上限。
		if limited.N == 0 {
			return nil, errf.Newf(errf.InvalidParameter, "archive size exceeds max limit %d", opt.MaxArchiveBytes)
		}

		// 4. 按条目类型处理：软链接和硬链接拒绝，目录校验路径并记录顶层布局，扩展头跳过，普通文件进入下一步。
		switch hdr.Typeflag {
		case tar.TypeSymlink, tar.TypeLink:
			return nil, errf.Newf(errf.InvalidParameter, "symlink or hardlink is not allowed: %s", hdr.Name)
		case tar.TypeDir:
			if err := state.recordDirEntry(hdr.Name); err != nil {
				return nil, err
			}
			continue
		// PAX 扩展头和 GNU 长文件名头只记录元数据，跳过
		case tar.TypeXHeader, tar.TypeXGlobalHeader, tar.TypeGNULongName, tar.TypeGNULongLink:
			continue
		case tar.TypeReg, tar.TypeRegA:
			// 普通文件继续走过滤与读取流程。
		default:
			continue
		}

		// 5. 校验路径、记录顶层布局并按白名单读取内容。NopCloser 只满足 Close 接口，不会关闭整个 tar 流。
		err = state.appendAllowedSpecFile(hdr.Name, func() (io.ReadCloser, error) {
			return io.NopCloser(tr), nil
		})
		if err != nil {
			return nil, err
		}
	}

	return state, nil
}

// recordDirEntry 校验压缩包目录条目的路径安全性，并将非忽略的顶层目录名记入 topDirs。
func (s *archiveExtractState) recordDirEntry(rawPath string) error {
	if err := validateDirEntryPath(rawPath); err != nil {
		return err
	}
	normalized := strings.ReplaceAll(rawPath, `\`, "/")
	for strings.HasPrefix(normalized, "./") {
		normalized = strings.TrimPrefix(normalized, "./")
	}
	normalized = strings.TrimSuffix(normalized, "/")
	if normalized == "" || normalized == "." {
		return nil
	}
	topSeg := normalized
	if idx := strings.IndexByte(normalized, '/'); idx >= 0 {
		topSeg = normalized[:idx]
	}
	if topSeg == "" || topSeg == "." {
		return nil
	}
	if _, ignored := constant.IacSpecIgnoredDirs[topSeg]; !ignored {
		s.topDirs[topSeg] = struct{}{}
	}
	return nil
}

// recordTopLevelFile 记录普通文件条目对应的顶层布局：
//   - 位于压缩包根目录的任意文件（如 main.tf、README.md、terraform.tfvars）均标记 hasRootFile=true；
//   - 位于子目录下的文件若其顶层目录不在忽略集合（.git/.terraform/__MACOSX）中，则记入 topDirs。
func (s *archiveExtractState) recordTopLevelFile(segs []string) {
	if len(segs) == 0 {
		return
	}
	if len(segs) == 1 {
		s.hasRootFile = true
		return
	}
	if _, ignored := constant.IacSpecIgnoredDirs[segs[0]]; !ignored {
		s.topDirs[segs[0]] = struct{}{}
	}
}

// appendAllowedSpecFile 校验归档条目路径并记录顶层布局，仅在命中允许的 .tf 后缀时打开并读取内容。
// 读取结果追加到 s.files，并累计解压字节；超过单文件或总解压上限时返回错误。未命中白名单时不调用 open。
func (s *archiveExtractState) appendAllowedSpecFile(name string, open func() (io.ReadCloser, error)) error {
	// 1. 校验相对路径：拒绝绝对路径、".." 穿越和超长路径段。
	segs, err := splitAndValidateRelPath(name)
	if err != nil {
		return err
	}
	// 2. 在非 .tf 文件被白名单跳过之前记录顶层非忽略条目，避免漏算 README.md、docs/ 等同级文件或目录。
	s.recordTopLevelFile(segs)

	// 3. 按忽略目录、禁止文件、候选 terraform.tfstate 与允许后缀决定处理方式。未保留时不调用 open。
	cls, err := classifyPath(name, segs, true)
	if err != nil {
		return err
	}
	if cls == pathClassIgnore {
		return nil
	}

	// 4. 打开条目正文。zip 打开独立文件句柄，tar 复用当前条目的读取流。
	rc, err := open()
	if err != nil {
		return errf.Newf(errf.InvalidParameter, "open archive entry %q failed: %v", name, err)
	}
	defer func() { _ = rc.Close() }()

	// 5. 按文件类型采用各自的体积上限（.tf 使用 MaxSingleFileBytes，terraform.tfstate 使用 MaxTfstateBytes）。
	limit := s.opt.MaxSingleFileBytes
	limitLabel := "max single file size"
	if cls == pathClassTfstateCandidate {
		limit = s.opt.MaxTfstateBytes
		limitLabel = "max tfstate size"
	}
	data, readErr := readAllWithLimit(rc, limit)
	if readErr != nil {
		if errors.Is(readErr, errSizeLimitExceeded) {
			return errf.Newf(errf.InvalidParameter, "file %q exceeds %s %d", name, limitLabel, limit)
		}
		return errf.Newf(errf.InvalidParameter, "read archive entry %q failed: %v", name, readErr)
	}

	// 6. 把本文件字节数累加到已解压总量，超过压缩包解压上限则拒绝。
	s.totalExtracted += int64(len(data))
	if s.totalExtracted > s.opt.MaxArchiveBytes {
		return errf.Newf(errf.InvalidParameter,
			"extracted content size exceeds max archive limit %d", s.opt.MaxArchiveBytes)
	}

	// 7. 分流存储：候选 terraform.tfstate 暂存等待剥离单层外包目录后终审，.tf 加入源码列表。
	relPath := strings.Join(segs, "/")
	if cls == pathClassTfstateCandidate {
		s.tfstateCandidates = append(s.tfstateCandidates, extractedTfstate{
			rawPath: name,
			relPath: relPath,
			content: data,
		})
		return nil
	}
	s.files = append(s.files, extractedFile{
		relPath: relPath,
		content: string(data),
	})
	return nil
}

var errSizeLimitExceeded = errors.New("size limit exceeded")

// readAllWithLimit 最多读取 limit 字节，一旦检测到超出 limit 则立即返回 errSizeLimitExceeded。
func readAllWithLimit(r io.Reader, limit int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, errSizeLimitExceeded
	}
	return data, nil
}

// validateDirEntryPath 校验压缩包内目录条目的路径安全性（拦截绝对路径与 ".." 穿越）。
func validateDirEntryPath(rawPath string) error {
	// 统一更换成/分隔符，避免不同操作系统之间的差异。
	normalized := strings.ReplaceAll(rawPath, `\`, "/")
	if strings.HasPrefix(normalized, "/") {
		return errf.Newf(errf.InvalidParameter, "absolute path is not allowed: %s", rawPath)
	}
	// 去除末尾的/，避免路径拼接时出现//。
	trimmed := strings.TrimSuffix(normalized, "/")
	if trimmed == "" || trimmed == "." {
		return nil
	}
	// 分割路径段，逐段校验是否包含 ".."。
	for _, seg := range strings.Split(trimmed, "/") {
		if seg == ".." {
			return errf.Newf(errf.InvalidParameter, "path traversal '..' is not allowed: %s", rawPath)
		}
	}
	return nil
}

// sanitizeModuleDirKey 规范化 JSON modules 的目录 key，允许 "."、""、"modules/net"、"./modules/net"，
// 返回不带前导 "./" 的相对目录路径（根目录返回 ""）。
func sanitizeModuleDirKey(rawDir string) (string, error) {
	trimmed := strings.TrimSpace(rawDir)
	if trimmed == "" || trimmed == "." || trimmed == "./" {
		return "", nil
	}
	if strings.Contains(trimmed, `\`) {
		return "", errf.Newf(errf.InvalidParameter, "invalid module path %q: backslash is not allowed", rawDir)
	}
	if strings.HasPrefix(trimmed, "/") {
		return "", errf.Newf(errf.InvalidParameter, "absolute module path is not allowed: %s", rawDir)
	}
	segs, err := splitAndValidateRelPath(trimmed)
	if err != nil {
		return "", err
	}
	return strings.Join(segs, "/"), nil
}

// splitAndValidateRelPath 清洗相对路径并返回有效路径段，拦截绝对路径、".." 穿越与超长段名（> 256）。
func splitAndValidateRelPath(rawPath string) ([]string, error) {
	normalized := strings.ReplaceAll(rawPath, `\`, "/")
	if strings.HasPrefix(normalized, "/") {
		return nil, errf.Newf(errf.InvalidParameter, "absolute path is not allowed: %s", rawPath)
	}
	// 去除重复的前导 "./"
	for strings.HasPrefix(normalized, "./") {
		normalized = strings.TrimPrefix(normalized, "./")
	}
	normalized = strings.TrimSuffix(normalized, "/")
	if normalized == "" || normalized == "." {
		return nil, errf.Newf(errf.InvalidParameter, "empty file path is not allowed: %s", rawPath)
	}

	rawSegs := strings.Split(normalized, "/")
	segs := make([]string, 0, len(rawSegs))
	for _, seg := range rawSegs {
		if seg == "" || seg == "." {
			continue
		}
		if seg == ".." {
			return nil, errf.Newf(errf.InvalidParameter, "path traversal '..' is not allowed: %s", rawPath)
		}
		if len(seg) > constant.IacSpecNodeNameMaxLen {
			return nil, errf.Newf(errf.InvalidParameter, "path segment %q exceeds max length %d in %q",
				seg, constant.IacSpecNodeNameMaxLen, rawPath)
		}
		segs = append(segs, seg)
	}
	if len(segs) == 0 {
		return nil, errf.Newf(errf.InvalidParameter, "empty file path is not allowed: %s", rawPath)
	}
	return segs, nil
}

// classifyPath 根据安全规则与白名单判断文件类别：
//   - 命中静默忽略目录或 Terraform 状态备份/锁文件返回 (pathClassIgnore, nil)；
//   - 命中禁止文件类型（.tf.json、override.tf、*_override.tf）或非法 *.tfstate 返回错误；
//   - 压缩包模式（allowRootTfstate=true）下深度 <= 2 的 terraform.tfstate 返回 pathClassTfstateCandidate，
//     待扫完压缩包并剥离唯一外包目录后确认位于根目录；
//   - 其余命中允许后缀的 .tf 文件返回 (pathClassTF, nil)，其他杂项文件静默跳过。
func classifyPath(rawPath string, segs []string, allowRootTfstate bool) (pathClass, error) {
	// 1. 任意祖先目录属于忽略目录（如 .git/.terraform/__MACOSX）则整棵子树静默跳过。
	for i := 0; i < len(segs)-1; i++ {
		if _, ignored := constant.IacSpecIgnoredDirs[segs[i]]; ignored {
			return pathClassIgnore, nil
		}
	}

	lowerName := strings.ToLower(segs[len(segs)-1])

	// 2. 静默跳过 Terraform 自动生成的备份与锁文件，避免直接压缩工作目录时误触拦截。
	if isIgnoredTfstateAuxFile(lowerName) {
		return pathClassIgnore, nil
	}

	// 3. 硬拦截禁止的 Terraform 覆盖文件与 JSON 格式配置。
	if strings.HasSuffix(lowerName, constant.IacSpecTFJSONFileSuffix) {
		return pathClassIgnore, errf.Newf(errf.InvalidParameter, ".tf.json file is not supported: %s", rawPath)
	}
	if lowerName == constant.IacSpecOverrideFileName ||
		strings.HasSuffix(lowerName, constant.IacSpecOverrideFileSuffix) {
		return pathClassIgnore, errf.Newf(errf.InvalidParameter, "override .tf file is not supported: %s", rawPath)
	}

	// 4. 分流处理 *.tfstate：JSON modules 禁止携带；压缩包仅允许最多两层路径的 terraform.tfstate 进入候选。
	if strings.HasSuffix(lowerName, constant.IacSpecTfstateFileSuffix) {
		if !allowRootTfstate {
			return pathClassIgnore, errf.Newf(errf.InvalidParameter,
				".tfstate file %q is not allowed in modules, pass it via top-level tfstate field", rawPath)
		}
		if lowerName != constant.IacSpecTfstateFileName {
			return pathClassIgnore, errf.Newf(errf.InvalidParameter,
				"custom named .tfstate file is not supported: %s, only root terraform.tfstate is allowed", rawPath)
		}
		// 压缩包最多只剥离一层唯一外包目录，路径段数 > 2 时剥离后仍处于子目录，提前拒绝避免无谓读取。
		if len(segs) > 2 {
			return pathClassIgnore, errf.Newf(errf.InvalidParameter,
				"subdirectory .tfstate file is not supported: %s, only root terraform.tfstate is allowed", rawPath)
		}
		return pathClassTfstateCandidate, nil
	}

	// 5. 仅保留允许后缀的配置文件，其他杂项文件静默跳过。
	if !hasAllowedSpecSuffix(lowerName) {
		return pathClassIgnore, nil
	}
	return pathClassTF, nil
}

// isIgnoredTfstateAuxFile 判断文件名是否为需要静默跳过的 Terraform 状态备份或锁文件。
// 覆盖 terraform.tfstate.backup、*.tfstate.*.backup 以及 .terraform.tfstate.lock.info。
func isIgnoredTfstateAuxFile(lowerName string) bool {
	if lowerName == constant.IacSpecTfstateBackupFileName || lowerName == constant.IacSpecTfstateLockFileName {
		return true
	}
	return strings.HasSuffix(lowerName, constant.IacSpecTfstateBackupSuffix) &&
		strings.Contains(lowerName, constant.IacSpecTfstateFileSuffix+".")
}

// singleWrapperPrefix 返回需要剥离的唯一外层包装目录前缀（如 "demo/"）；不满足剥离条件时返回空串。
func (s *archiveExtractState) singleWrapperPrefix() string {
	if s == nil || s.hasRootFile || len(s.topDirs) != 1 {
		return ""
	}
	for dir := range s.topDirs {
		return dir + "/"
	}
	return ""
}

// resolveTfstate 在剥离唯一外层包装目录后校验候选状态文件，仅允许根目录存在至多一份 terraform.tfstate。
func (s *archiveExtractState) resolveTfstate() ([]byte, error) {
	if s == nil || len(s.tfstateCandidates) == 0 {
		return nil, nil
	}

	prefix := s.singleWrapperPrefix()
	var rootTfstate []byte
	for _, cand := range s.tfstateCandidates {
		effectivePath := cand.relPath
		if prefix != "" {
			effectivePath = strings.TrimPrefix(effectivePath, prefix)
		}
		if effectivePath != constant.IacSpecTfstateFileName {
			return nil, errf.Newf(errf.InvalidParameter,
				"subdirectory .tfstate file is not supported: %s, only root terraform.tfstate is allowed",
				cand.rawPath)
		}
		if rootTfstate != nil {
			return nil, errf.New(errf.InvalidParameter, "duplicate root terraform.tfstate found in archive")
		}
		rootTfstate = cand.content
	}
	return rootTfstate, nil
}

// hasAllowedSpecSuffix 判断文件名最后一段扩展名是否在允许入库的集合中。
func hasAllowedSpecSuffix(lowerName string) bool {
	_, ok := constant.IacSpecTFFileSuffixes[path.Ext(lowerName)]
	return ok
}

// strippedFiles 根据压缩包顶层条目的整体布局，决定是否剥离最外层的唯一包装目录：
//   - 当且仅当压缩包根目录不存在任何文件（包含 README.md、terraform.tfvars 等非 .tf 文件），
//     且压缩包顶层恰好只有 1 个非忽略目录时（例如 zip -r demo.zip demo/ 打包产生的单层外包目录），
//     仅剥离这一层顶层目录前缀，使剥离后的目录成为工程根；
//   - 若压缩包根目录存在任意文件，或顶层存在多个非忽略目录（含非 .tf 所在目录），
//     说明压缩包外层并非单一包装目录，原样保留全部路径，由后续静态预检统一校验根模块 "." 是否包含 .tf；
//   - 只剥离一层而不递归剥多层，确保诸如 demo/modules/net/main.tf 这种缺少根模块 .tf 的包不会被误提升为根模块。
//
// 注意：.git、.terraform、__MACOSX 等忽略目录不计入顶层目录统计；
// JSON 上传模式已显式指定模块路径 key，不经过本逻辑。
func (s *archiveExtractState) strippedFiles() []extractedFile {
	if s == nil || len(s.files) == 0 {
		return s.files
	}
	prefix := s.singleWrapperPrefix()
	if prefix == "" {
		return s.files
	}
	stripped := make([]extractedFile, len(s.files))
	for i, f := range s.files {
		stripped[i] = extractedFile{
			relPath: strings.TrimPrefix(f.relPath, prefix),
			content: f.content,
		}
	}
	return stripped
}

// assembleModules 将规范化后的文件列表组装为 modules 映射（根为 "."，子目录为 "./<dir>"），
// 并校验非空与同目录下无重名文件。
func assembleModules(files []extractedFile) (map[string]map[string]string, error) {
	if len(files) == 0 {
		return nil, errf.New(errf.InvalidParameter, "no valid .tf files found in uploaded spec")
	}

	modules := make(map[string]map[string]string)
	for _, f := range files {
		dir := path.Dir(f.relPath)
		base := path.Base(f.relPath)

		modKey := constant.RootModuleKey
		if dir != "." && dir != "" {
			modKey = "./" + dir
		}

		if _, ok := modules[modKey]; !ok {
			modules[modKey] = make(map[string]string)
		}
		if _, dup := modules[modKey][base]; dup {
			return nil, errf.Newf(errf.InvalidParameter, "duplicate file %q in module %q", base, modKey)
		}
		modules[modKey][base] = f.content
	}
	return modules, nil
}
