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

package schema

import (
	"fmt"

	"hcm/pkg/criteria/constant"
	"hcm/pkg/criteria/errf"
	"hcm/pkg/iac/specialvalue"
	"hcm/pkg/tools/assert"

	tfjson "github.com/hashicorp/terraform-json"
	"github.com/zclconf/go-cty/cty"
)

// IsComputedOnly 判断 SchemaAttribute 是否为只读的纯 computed 属性（computed=true, optional=false, required=false）。
func IsComputedOnly(attr *tfjson.SchemaAttribute) bool {
	return attr != nil && attr.Computed && !attr.Optional && !attr.Required
}

// ToSyntheticBlockType 将 Plugin Framework 的 AttributeNestedType 包装为等价的 SchemaBlockType，
// 便于与 SDKv2 的 NestedBlocks 共用按 NestingMode 分发的嵌套块校验与处理逻辑。
func ToSyntheticBlockType(nested *tfjson.SchemaNestedAttributeType) *tfjson.SchemaBlockType {
	if nested == nil {
		return nil
	}
	return &tfjson.SchemaBlockType{
		NestingMode: nested.NestingMode,
		MinItems:    nested.MinItems,
		MaxItems:    nested.MaxItems,
		Block: &tfjson.SchemaBlock{
			Attributes: nested.Attributes,
		},
	}
}

// JoinFieldPath 拼接带点号分隔的层级属性路径。
func JoinFieldPath(prefix, key string) string {
	if len(prefix) == 0 {
		return key
	}
	return prefix + "." + key
}

// ValidateCtyType 递归校验 JSON 值是否符合声明的 cty.Type（支持标量、List/Set、Map、Object、Tuple）。
// allowUnknown 为 true 时允许合法的协议 unknown 标记对象原位放行，为 false 时严格拒绝 unknown。
func ValidateCtyType(ty cty.Type, val any, fieldPath string, allowUnknown bool) error {
	if allowUnknown && specialvalue.IsUnknown(val) {
		return nil
	}
	// 未声明具体类型或为动态类型时不限制值类型，只检查其中是否有非法的特殊值。
	if ty == cty.NilType || ty == cty.DynamicPseudoType {
		if err := specialvalue.ValidateSpecialValue(fieldPath, val, allowUnknown); err != nil {
			return errf.NewFromErr(errf.InvalidParameter, err)
		}
		return nil
	}

	switch {
	case ty == cty.String:
		if _, ok := val.(string); !ok {
			return errf.Newf(errf.InvalidParameter, "property %q expects string value", fieldPath)
		}
	case ty == cty.Bool:
		if _, ok := val.(bool); !ok {
			return errf.Newf(errf.InvalidParameter, "property %q expects bool value", fieldPath)
		}
	case ty == cty.Number:
		if !assert.IsNumeric(val) {
			return errf.Newf(errf.InvalidParameter, "property %q expects number value", fieldPath)
		}
	case ty.IsListType() || ty.IsSetType():
		return validateCtySlice(ty.ElementType(), val, fieldPath, allowUnknown)
	case ty.IsMapType():
		return validateCtyMap(ty.ElementType(), val, fieldPath, allowUnknown)
	case ty.IsObjectType():
		return validateCtyObject(ty, val, fieldPath, allowUnknown)
	case ty.IsTupleType():
		return validateCtyTuple(ty, val, fieldPath, allowUnknown)
	default:
		return nil
	}

	return nil
}

// validateCtyObject 校验 cty.Object 结构体的非可选字段必填性、未知字段拦截及各子字段类型。
func validateCtyObject(ty cty.Type, val any, fieldPath string, allowUnknown bool) error {
	objMap, ok := val.(map[string]any)
	if !ok {
		return errf.Newf(errf.InvalidParameter, "property %q expects object value", fieldPath)
	}
	if err := rejectSpecialValueMap(objMap, fieldPath, allowUnknown); err != nil {
		return err
	}
	attrTypes := ty.AttributeTypes()
	for k := range attrTypes {
		if ty.AttributeOptional(k) {
			continue
		}
		itemVal, exists := objMap[k]
		if !exists || itemVal == nil {
			return errf.Newf(errf.InvalidParameter,
				"required property %q is missing", JoinFieldPath(fieldPath, k))
		}
	}
	for k, itemVal := range objMap {
		itemPath := JoinFieldPath(fieldPath, k)
		attrTy, exists := attrTypes[k]
		if !exists {
			return errf.Newf(errf.InvalidParameter,
				"unknown property %q is not defined in schema", itemPath)
		}
		if itemVal == nil {
			continue
		}
		if err := ValidateCtyType(attrTy, itemVal, itemPath, allowUnknown); err != nil {
			return err
		}
	}
	return nil
}

// validateCtyTuple 校验 cty.Tuple 定长数组的长度与各位置元素类型。
func validateCtyTuple(ty cty.Type, val any, fieldPath string, allowUnknown bool) error {
	sliceVal, ok := val.([]any)
	if !ok {
		return errf.Newf(errf.InvalidParameter, "property %q expects tuple/array value", fieldPath)
	}
	elemTypes := ty.TupleElementTypes()
	if len(sliceVal) != len(elemTypes) {
		return errf.Newf(errf.InvalidParameter,
			"property %q expects %d tuple elements, got %d", fieldPath, len(elemTypes), len(sliceVal))
	}
	for i, elemTy := range elemTypes {
		if sliceVal[i] == nil {
			continue
		}
		itemPath := fmt.Sprintf("%s[%d]", fieldPath, i)
		if err := ValidateCtyType(elemTy, sliceVal[i], itemPath, allowUnknown); err != nil {
			return err
		}
	}
	return nil
}

func validateCtySlice(elemType cty.Type, val any, fieldPath string, allowUnknown bool) error {
	sliceVal, ok := val.([]any)
	if !ok {
		return errf.Newf(errf.InvalidParameter, "property %q expects list/array value", fieldPath)
	}
	for i, item := range sliceVal {
		itemPath := fmt.Sprintf("%s[%d]", fieldPath, i)
		if err := ValidateCtyType(elemType, item, itemPath, allowUnknown); err != nil {
			return err
		}
	}
	return nil
}

func validateCtyMap(elemType cty.Type, val any, fieldPath string, allowUnknown bool) error {
	mapVal, ok := val.(map[string]any)
	if !ok {
		return errf.Newf(errf.InvalidParameter, "property %q expects map/object value", fieldPath)
	}
	if err := rejectSpecialValueMap(mapVal, fieldPath, allowUnknown); err != nil {
		return err
	}
	for k, item := range mapVal {
		itemPath := JoinFieldPath(fieldPath, k)
		if err := ValidateCtyType(elemType, item, itemPath, allowUnknown); err != nil {
			return err
		}
	}
	return nil
}

// rejectSpecialValueMap 拦截含协议保留键的对象，避免在 Map/Object 校验路径中漏放畸形特殊值或非法 unknown。
func rejectSpecialValueMap(m map[string]any, fieldPath string, allowUnknown bool) error {
	if _, hasSpecial := m[constant.IaCSpecialValueKey]; !hasSpecial {
		return nil
	}
	if err := specialvalue.ValidateSpecialValue(fieldPath, m, allowUnknown); err != nil {
		return errf.NewFromErr(errf.InvalidParameter, err)
	}
	return errf.Newf(errf.InvalidParameter, "property %q contains invalid special value object", fieldPath)
}
