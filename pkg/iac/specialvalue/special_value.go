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

// Package specialvalue provides IaC protocol special value marker helpers and validation.
package specialvalue

import (
	"fmt"
	"sort"

	"hcm/pkg/criteria/constant"
)

// NewUnknown 返回一个新的 unknown 标记对象。
func NewUnknown() map[string]any {
	return map[string]any{constant.IaCSpecialValueKey: constant.IaCSpecialValueUnknown}
}

// IsUnknown 判断 v 是否为 map[string]any{constant.IaCSpecialValueKey: constant.IaCSpecialValueUnknown}。
func IsUnknown(v any) bool {
	m, ok := v.(map[string]any)
	if !ok || len(m) != 1 {
		return false
	}
	val, exists := m[constant.IaCSpecialValueKey]
	if !exists {
		return false
	}
	strVal, ok := val.(string)
	return ok && strVal == constant.IaCSpecialValueUnknown
}

// ContainsUnknown 递归检查 v 中是否包含 unknown 标记对象。
func ContainsUnknown(v any) bool {
	switch cur := v.(type) {
	case map[string]any:
		if IsUnknown(cur) {
			return true
		}
		for _, child := range cur {
			if ContainsUnknown(child) {
				return true
			}
		}
		return false
	case []any:
		for _, item := range cur {
			if ContainsUnknown(item) {
				return true
			}
		}
		return false
	case []map[string]any:
		for _, item := range cur {
			if ContainsUnknown(item) {
				return true
			}
		}
		return false
	default:
		return false
	}
}

// ValidateSpecialValue 递归校验 v 中所有带 constant.IaCSpecialValueKey 键的 map：
// 非合法 unknown 对象（包括 map[string]string）直接报错；
// 合法 unknown 对象在 allowUnknown 为 false 时报错。
func ValidateSpecialValue(fieldPath string, v any, allowUnknown bool) error {
	if v == nil {
		return nil
	}
	switch cur := v.(type) {
	case map[string]any:
		return validateSpecialMap(fieldPath, cur, allowUnknown)
	case map[string]string:
		return validateSpecialStringMap(fieldPath, cur)
	case []any:
		return validateSpecialSlice(fieldPath, cur, allowUnknown)
	case []map[string]any:
		return validateSpecialMapSlice(fieldPath, cur, allowUnknown)
	default:
		return nil
	}
}

func validateSpecialMap(fieldPath string, m map[string]any, allowUnknown bool) error {
	raw, exists := m[constant.IaCSpecialValueKey]
	if exists {
		strVal, ok := raw.(string)
		if !ok || strVal != constant.IaCSpecialValueUnknown || len(m) != 1 {
			return fmt.Errorf("%s contains invalid special value object", fieldPath)
		}
		if !allowUnknown {
			return fmt.Errorf("%s must not contain unknown special value", fieldPath)
		}
		return nil
	}
	for k, child := range m {
		if err := ValidateSpecialValue(joinSpecialFieldPath(fieldPath, k), child, allowUnknown); err != nil {
			return err
		}
	}
	return nil
}

func validateSpecialStringMap(fieldPath string, m map[string]string) error {
	if _, exists := m[constant.IaCSpecialValueKey]; exists {
		return fmt.Errorf("%s contains invalid special value object", fieldPath)
	}
	return nil
}

func validateSpecialSlice(fieldPath string, s []any, allowUnknown bool) error {
	for i, item := range s {
		if err := ValidateSpecialValue(fmt.Sprintf("%s[%d]", fieldPath, i), item, allowUnknown); err != nil {
			return err
		}
	}
	return nil
}

func validateSpecialMapSlice(fieldPath string, s []map[string]any, allowUnknown bool) error {
	for i, item := range s {
		if err := ValidateSpecialValue(fmt.Sprintf("%s[%d]", fieldPath, i), item, allowUnknown); err != nil {
			return err
		}
	}
	return nil
}

func joinSpecialFieldPath(base, key string) string {
	if base == "" {
		return key
	}
	return base + "." + key
}

// CollectUnknownPaths 递归扫描 root 中所有合法 unknown 叶子路径（点分与下标格式，如 disks[0].id，字典序去重）。
func CollectUnknownPaths(root map[string]any) []string {
	if len(root) == 0 {
		return nil
	}
	var paths []string
	walkUnknownPaths("", root, &paths)
	if len(paths) == 0 {
		return nil
	}
	sort.Strings(paths)
	out := paths[:0]
	for _, p := range paths {
		if len(out) == 0 || out[len(out)-1] != p {
			out = append(out, p)
		}
	}
	return out
}

func walkUnknownPaths(prefix string, v any, out *[]string) {
	if IsUnknown(v) {
		if prefix != "" {
			*out = append(*out, prefix)
		}
		return
	}
	switch cur := v.(type) {
	case map[string]any:
		for k, child := range cur {
			walkUnknownPaths(joinSpecialFieldPath(prefix, k), child, out)
		}
	case []any:
		for i, item := range cur {
			walkUnknownPaths(fmt.Sprintf("%s[%d]", prefix, i), item, out)
		}
	case []map[string]any:
		for i, item := range cur {
			walkUnknownPaths(fmt.Sprintf("%s[%d]", prefix, i), item, out)
		}
	}
}
