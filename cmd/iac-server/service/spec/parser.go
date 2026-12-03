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
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"strings"

	iacproto "hcm/pkg/api/iac-server"
	"hcm/pkg/cc"
	"hcm/pkg/criteria/constant"
	"hcm/pkg/criteria/errf"
	"hcm/pkg/iac/iacspec"
)

// uploadPayload 汇总双模式（multipart 压缩包与 JSON modules）解析后的标准化上传参数。
type uploadPayload struct {
	version string
	memo    *string
	modules map[string]map[string]string
	tfstate []byte
}

// inputParser 定义 Spec 上传请求体的解析与安全过滤策略接口。
type inputParser interface {
	Parse(req *http.Request, cfg cc.IacSpecConfig) (*uploadPayload, error)
}

// selectInputParser 按请求 Content-Type 选择对应的请求解析器。
func selectInputParser(req *http.Request) inputParser {
	if req == nil {
		return jsonInputParser{}
	}
	mediaType, _, _ := mime.ParseMediaType(req.Header.Get(constant.ContentTypeHeaderKey))
	if strings.EqualFold(mediaType, constant.ContentTypeMultipartForm) {
		return multipartInputParser{}
	}
	return jsonInputParser{}
}

// multipartInputParser 解析 multipart/form-data（version、可选 memo、file 压缩包）并流式提取 .tf 与可选根目录 .tfstate。
type multipartInputParser struct{}

// Parse 解析并安全过滤 multipart 压缩包上传请求。
func (multipartInputParser) Parse(req *http.Request, cfg cc.IacSpecConfig) (*uploadPayload, error) {
	if req == nil || req.Body == nil {
		return nil, errf.New(errf.InvalidParameter, "request body is empty")
	}

	// 使用 LimitReader 限制 multipart 总请求体大小，超限时返回 InvalidParameter。
	limitedBody := &io.LimitedReader{R: req.Body, N: cfg.MaxArchiveBytes + 1}
	req.Body = io.NopCloser(limitedBody)

	if err := req.ParseMultipartForm(constant.IacSpecMultipartFormMaxMemory); err != nil {
		if limitedBody.N == 0 {
			return nil, errf.Newf(errf.InvalidParameter,
				"upload request body exceeds max limit %d", cfg.MaxArchiveBytes)
		}
		return nil, errf.Newf(errf.InvalidParameter, "parse multipart form failed: %v", err)
	}
	if req.MultipartForm != nil {
		defer func() { _ = req.MultipartForm.RemoveAll() }()
	}
	if limitedBody.N == 0 {
		return nil, errf.Newf(errf.InvalidParameter, "upload request body exceeds max limit %d", cfg.MaxArchiveBytes)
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

	extractOpt := iacspec.ExtractOptions{
		MaxArchiveBytes:    cfg.MaxArchiveBytes,
		MaxSingleFileBytes: cfg.MaxSingleFileBytes,
		MaxTfstateBytes:    cfg.MaxTfstateBytes,
	}
	extractRes, err := iacspec.ExtractSpecFromArchive(header.Filename, file, extractOpt)
	if err != nil {
		return nil, err
	}

	return &uploadPayload{
		version: version,
		memo:    memoPtr,
		modules: extractRes.Modules,
		tfstate: extractRes.Tfstate,
	}, nil
}

// jsonInputParser 解析 application/json 请求体并按与压缩包一致的规则规范化过滤 modules，
// 同时校验可选 tfstate 字段的体积上限。
type jsonInputParser struct{}

// Parse 解析并规范化过滤 JSON 模式上传请求。
func (jsonInputParser) Parse(req *http.Request, cfg cc.IacSpecConfig) (*uploadPayload, error) {
	if req == nil || req.Body == nil {
		return nil, errf.New(errf.InvalidParameter, "request body is empty")
	}

	bodyBytes, err := io.ReadAll(io.LimitReader(req.Body, cfg.MaxArchiveBytes+1))
	if err != nil {
		return nil, errf.NewFromErr(errf.DecodeRequestFailed, err)
	}
	if int64(len(bodyBytes)) > cfg.MaxArchiveBytes {
		return nil, errf.Newf(errf.InvalidParameter, "upload request body exceeds max limit %d", cfg.MaxArchiveBytes)
	}

	jsonReq := new(iacproto.UploadSpecJSONReq)
	if err := json.Unmarshal(bodyBytes, jsonReq); err != nil {
		return nil, errf.NewFromErr(errf.DecodeRequestFailed, err)
	}
	if err := jsonReq.Validate(); err != nil {
		return nil, errf.NewFromErr(errf.InvalidParameter, err)
	}
	if err := jsonReq.ValidateTfstateSize(cfg.MaxTfstateBytes); err != nil {
		return nil, errf.NewFromErr(errf.InvalidParameter, err)
	}

	extractOpt := iacspec.ExtractOptions{
		MaxArchiveBytes:    cfg.MaxArchiveBytes,
		MaxSingleFileBytes: cfg.MaxSingleFileBytes,
		MaxTfstateBytes:    cfg.MaxTfstateBytes,
	}
	modules, err := iacspec.NormalizeModules(jsonReq.Modules, extractOpt)
	if err != nil {
		return nil, err
	}

	var tfstateBytes []byte
	if jsonReq.HasTfstate() {
		tfstateBytes = []byte(jsonReq.Tfstate)
	}

	return &uploadPayload{
		version: jsonReq.Version,
		memo:    jsonReq.Memo,
		modules: modules,
		tfstate: tfstateBytes,
	}, nil
}
