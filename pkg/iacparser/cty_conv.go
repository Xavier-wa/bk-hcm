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

package iacparser

import (
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"sort"
	"strconv"
	"strings"

	"hcm/pkg/criteria/constant"
	"hcm/pkg/iac/specialvalue"
	cvt "hcm/pkg/tools/converter"
	"hcm/pkg/tools/maps"

	"github.com/zclconf/go-cty/cty"
)

// checkNoReservedKey 递归检查外部输入的 Go 数据结构中不包含系统保留键 constant.IaCSpecialValueKey。
func checkNoReservedKey(path string, v any) error {
	switch cur := v.(type) {
	case map[string]any:
		for k, child := range cur {
			if k == constant.IaCSpecialValueKey {
				return fmt.Errorf("%s: reserved key %q is not allowed", path, constant.IaCSpecialValueKey)
			}
			if err := checkNoReservedKey(joinDotPath(path, k), child); err != nil {
				return err
			}
		}
	case map[string]string:
		if _, exists := cur[constant.IaCSpecialValueKey]; exists {
			return fmt.Errorf("%s: reserved key %q is not allowed", path, constant.IaCSpecialValueKey)
		}
	case []any:
		for i, item := range cur {
			if err := checkNoReservedKey(fmt.Sprintf("%s[%d]", path, i), item); err != nil {
				return err
			}
		}
	case []map[string]any:
		for i, item := range cur {
			if err := checkNoReservedKey(fmt.Sprintf("%s[%d]", path, i), item); err != nil {
				return err
			}
		}
	}
	return nil
}

// validateCtyNoReservedKey 递归检查静态求值产出的 cty.Value 中不包含保留键 constant.IaCSpecialValueKey。
func validateCtyNoReservedKey(val cty.Value) error {
	if val == cty.NilVal || !val.IsKnown() || val.IsNull() {
		return nil
	}
	ty := val.Type()
	if ty.IsObjectType() || ty.IsMapType() {
		if !val.Length().IsKnown() {
			return nil
		}
		it := val.ElementIterator()
		for it.Next() {
			kVal, vVal := it.Element()
			if kVal.IsKnown() && kVal.AsString() == constant.IaCSpecialValueKey {
				return fmt.Errorf("reserved key %q is not allowed", constant.IaCSpecialValueKey)
			}
			if err := validateCtyNoReservedKey(vVal); err != nil {
				return err
			}
		}
		return nil
	}
	if ty.IsTupleType() || ty.IsListType() || ty.IsSetType() {
		if !val.Length().IsKnown() {
			return nil
		}
		it := val.ElementIterator()
		for it.Next() {
			_, elem := it.Element()
			if err := validateCtyNoReservedKey(elem); err != nil {
				return err
			}
		}
	}
	return nil
}

// goToCty 把 Go 值转成 HCL 求值需要的 cty.Value；
// allowUnknown 为 true 时仅允许合法 unknown 标记对象转为 cty.DynamicVal，
// 其余包含保留键 constant.IaCSpecialValueKey 的 map 一律报错。
func goToCty(val any, allowUnknown bool) (cty.Value, error) {
	if val == nil {
		return cty.NullVal(cty.DynamicPseudoType), nil
	}
	if cv, ok := val.(cty.Value); ok {
		return cv, nil
	}
	switch v := val.(type) {
	case bool:
		return cty.BoolVal(v), nil
	case *bool:
		if v == nil {
			return cty.NullVal(cty.Bool), nil
		}
		return cty.BoolVal(cvt.PtrToVal(v)), nil
	case string:
		return cty.StringVal(v), nil
	case *string:
		if v == nil {
			return cty.NullVal(cty.String), nil
		}
		return cty.StringVal(cvt.PtrToVal(v)), nil
	case int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64, float32, float64, json.Number, *int64:
		return goNumericToCty(v)
	default:
		return goCollectionToCty(v, allowUnknown)
	}
}

// goNumericToCty 把 Go 整数、浮点数和 json.Number 转成 cty.Number。
func goNumericToCty(val any) (cty.Value, error) {
	switch v := val.(type) {
	case int:
		return cty.NumberIntVal(int64(v)), nil
	case int8:
		return cty.NumberIntVal(int64(v)), nil
	case int16:
		return cty.NumberIntVal(int64(v)), nil
	case int32:
		return cty.NumberIntVal(int64(v)), nil
	case int64:
		return cty.NumberIntVal(v), nil
	case *int64:
		if v == nil {
			return cty.NullVal(cty.Number), nil
		}
		return cty.NumberIntVal(cvt.PtrToVal(v)), nil
	case uint:
		return cty.NumberUIntVal(uint64(v)), nil
	case uint8:
		return cty.NumberUIntVal(uint64(v)), nil
	case uint16:
		return cty.NumberUIntVal(uint64(v)), nil
	case uint32:
		return cty.NumberUIntVal(uint64(v)), nil
	case uint64:
		return cty.NumberUIntVal(v), nil
	case float32:
		return goFloat64ToCty(float64(v)), nil
	case float64:
		return goFloat64ToCty(v), nil
	case json.Number:
		if i64, err := v.Int64(); err == nil {
			return cty.NumberIntVal(i64), nil
		}
		return cty.ParseNumberVal(v.String())
	default:
		return cty.NilVal, fmt.Errorf("unsupported numeric type %T", val)
	}
}

// goFloat64ToCty 把 float64 转成 cty.Number。
// JSON 反序列化到 any 时数字默认是 float64（比如业务 ID 213 会变成 float64(213)），
// 这里如果发现没有小数部分且在 int64 范围内，就转回整数，避免拼字符串时带出小数点。
// 注意 float64(math.MaxInt64) 会进位成 2^63 导致 int64 溢出，所以上界要用小于号。
func goFloat64ToCty(v float64) cty.Value {
	if !math.IsNaN(v) && !math.IsInf(v, 0) && math.Trunc(v) == v &&
		v >= float64(math.MinInt64) && v < float64(math.MaxInt64) {
		return cty.NumberIntVal(int64(v))
	}
	return cty.NumberFloatVal(v)
}

// goCollectionToCty 把 Go 切片或 map 转成 cty.Tuple 或 cty.Object。
func goCollectionToCty(val any, allowUnknown bool) (cty.Value, error) {
	switch v := val.(type) {
	case []any:
		return sliceAnyToCtyTuple(v, allowUnknown)
	case []string:
		elems := make([]cty.Value, len(v))
		for i, s := range v {
			elems[i] = cty.StringVal(s)
		}
		return cty.TupleVal(elems), nil
	case []map[string]any:
		elems := make([]cty.Value, len(v))
		for i, m := range v {
			cv, err := mapAnyToCtyObject(m, allowUnknown)
			if err != nil {
				return cty.NilVal, err
			}
			elems[i] = cv
		}
		return cty.TupleVal(elems), nil
	case map[string]any:
		return mapAnyToCtyObject(v, allowUnknown)
	case map[string]string:
		if _, exists := v[constant.IaCSpecialValueKey]; exists {
			return cty.NilVal, fmt.Errorf("reserved key %q is not allowed", constant.IaCSpecialValueKey)
		}
		obj := make(map[string]cty.Value, len(v))
		for k, s := range v {
			obj[k] = cty.StringVal(s)
		}
		return cty.ObjectVal(obj), nil
	default:
		return cty.NilVal, fmt.Errorf("unsupported Go type %T for cty conversion", val)
	}
}

// sliceAnyToCtyTuple 把 []any 递归转成 cty.Tuple，支持切片里混放不同类型元素。
func sliceAnyToCtyTuple(s []any, allowUnknown bool) (cty.Value, error) {
	if len(s) == 0 {
		return cty.EmptyTupleVal, nil
	}
	elems := make([]cty.Value, len(s))
	for i, item := range s {
		cv, err := goToCty(item, allowUnknown)
		if err != nil {
			return cty.NilVal, err
		}
		elems[i] = cv
	}
	return cty.TupleVal(elems), nil
}

// mapAnyToCtyObject 把 map[string]any 递归转成 cty.Object。
// 遇到保留键 constant.IaCSpecialValueKey 时，仅当 allowUnknown 为 true 且是合法 unknown 标记对象才转为 cty.DynamicVal，
// 其余一律报错。
func mapAnyToCtyObject(m map[string]any, allowUnknown bool) (cty.Value, error) {
	if _, exists := m[constant.IaCSpecialValueKey]; exists {
		if allowUnknown && specialvalue.IsUnknown(m) {
			return cty.DynamicVal, nil
		}
		return cty.NilVal, fmt.Errorf("reserved key %q is not allowed", constant.IaCSpecialValueKey)
	}
	if len(m) == 0 {
		return cty.EmptyObjectVal, nil
	}
	obj := make(map[string]cty.Value, len(m))
	for k, item := range m {
		cv, err := goToCty(item, allowUnknown)
		if err != nil {
			return cty.NilVal, err
		}
		obj[k] = cv
	}
	return cty.ObjectVal(obj), nil
}

// ctyToGo 把求值后的 cty.Value 转回 Go 类型；
// allowUnknown 为 true 时将未知值转为协议 unknown 标记对象，为 false 时遇到未知值报错；
// 转换对象/Map 时拦截保留键 constant.IaCSpecialValueKey。
func ctyToGo(val cty.Value, allowUnknown bool) (any, error) {
	if !val.IsKnown() {
		if allowUnknown {
			return specialvalue.NewUnknown(), nil
		}
		return nil, fmt.Errorf("cannot convert unknown cty.Value to Go value")
	}
	if val.IsNull() {
		return nil, nil
	}
	ty := val.Type()
	switch {
	case ty == cty.String:
		return val.AsString(), nil
	case ty == cty.Bool:
		return val.True(), nil
	case ty == cty.Number:
		return ctyNumberToGo(val), nil
	case ty.IsTupleType() || ty.IsListType() || ty.IsSetType():
		return ctySequenceToGoSlice(val, allowUnknown)
	case ty.IsObjectType() || ty.IsMapType():
		return ctyMappingToGoMap(val, allowUnknown)
	default:
		return nil, fmt.Errorf("unsupported cty.Type %s", ty.FriendlyName())
	}
}

// ctyNumberToGo 把 cty.Number 转成 Go 数字：能精确转成 int64 的就返回 int64，否则返回 float64。
func ctyNumberToGo(val cty.Value) any {
	bf := val.AsBigFloat()
	if bf.IsInt() {
		if i64, acc := bf.Int64(); acc == big.Exact {
			return i64
		}
	}
	f64, _ := bf.Float64()
	return f64
}

// ctySequenceToGoSlice 把 cty 的列表、元组或集合转成 []any；含未知元素的 Set 整体转为协议 unknown。
func ctySequenceToGoSlice(val cty.Value, allowUnknown bool) (any, error) {
	if !val.Length().IsKnown() {
		if allowUnknown {
			return specialvalue.NewUnknown(), nil
		}
		return nil, fmt.Errorf("cannot convert unknown-length collection to Go slice")
	}
	length := val.LengthInt()
	if length == 0 {
		return []any{}, nil
	}
	res := make([]any, 0, length)
	it := val.ElementIterator()
	for it.Next() {
		_, elemVal := it.Element()
		gv, err := ctyToGo(elemVal, allowUnknown)
		if err != nil {
			return nil, err
		}
		res = append(res, gv)
	}
	return res, nil
}

// ctyMappingToGoMap 把 cty 的 Object 或 Map 转成 map[string]any，并拦截任意表达式自造保留键 constant.IaCSpecialValueKey。
func ctyMappingToGoMap(val cty.Value, allowUnknown bool) (any, error) {
	if !val.Length().IsKnown() {
		if allowUnknown {
			return specialvalue.NewUnknown(), nil
		}
		return nil, fmt.Errorf("cannot convert unknown-length map to Go map")
	}
	length := val.LengthInt()
	if length == 0 {
		return map[string]any{}, nil
	}
	res := make(map[string]any, length)
	it := val.ElementIterator()
	for it.Next() {
		kVal, vVal := it.Element()
		if !kVal.IsKnown() {
			if allowUnknown {
				return specialvalue.NewUnknown(), nil
			}
			return nil, fmt.Errorf("cannot convert unknown map key to Go map")
		}
		key := kVal.AsString()
		if key == constant.IaCSpecialValueKey {
			return nil, fmt.Errorf("reserved key %q is not allowed", constant.IaCSpecialValueKey)
		}
		gv, err := ctyToGo(vVal, allowUnknown)
		if err != nil {
			return nil, err
		}
		res[key] = gv
	}
	return res, nil
}

// ctyValueToHCLString 把阶段一已经算出来的静态 cty.Value 格式化成 HCL 字面量字符串。
// 当一个表达式里既有静态值又有动态引用时（比如 format("%s-%s", var.env, tencentcloud_vpc.main.id)），
// 需要把静态的 var.env 先替换成 "prod" 这种字面量写进 PendingExprs。
//
// 举例：
//   - cty.StringVal("prod") -> "\"prod\""
//   - cty.NumberIntVal(213) -> "213"
//   - cty.TupleVal(["a", "b"]) -> "[\"a\", \"b\"]"
//   - cty.ObjectVal({"env": "prod"}) -> "{\"env\" = \"prod\"}"
func ctyValueToHCLString(val cty.Value) (string, error) {
	if !val.IsKnown() {
		return "", fmt.Errorf("cannot format unknown cty.Value as HCL literal")
	}
	if val.IsNull() {
		return "null", nil
	}
	ty := val.Type()
	switch {
	case ty == cty.String:
		return strconv.Quote(val.AsString()), nil
	case ty == cty.Bool:
		if val.True() {
			return "true", nil
		}
		return "false", nil
	case ty == cty.Number:
		gv := ctyNumberToGo(val)
		if i64, ok := gv.(int64); ok {
			return strconv.FormatInt(i64, 10), nil
		}
		return strconv.FormatFloat(gv.(float64), 'f', -1, 64), nil
	case ty.IsTupleType() || ty.IsListType() || ty.IsSetType():
		return ctySeqToHCLString(val)
	case ty.IsObjectType() || ty.IsMapType():
		return ctyMapToHCLString(val)
	default:
		return "", fmt.Errorf("unsupported cty.Type %s for HCL literal", ty.FriendlyName())
	}
}

// ctySeqToHCLString 把列表或元组格式化成 [elem1, elem2] 形式的 HCL 字符串。
func ctySeqToHCLString(val cty.Value) (string, error) {
	parts := make([]string, 0, val.LengthInt())
	it := val.ElementIterator()
	for it.Next() {
		_, elem := it.Element()
		s, err := ctyValueToHCLString(elem)
		if err != nil {
			return "", err
		}
		parts = append(parts, s)
	}
	return "[" + strings.Join(parts, ", ") + "]", nil
}

// ctyMapToHCLString 把对象或 map 按 key 字典序格式化成 {"k1" = v1, "k2" = v2} 形式的 HCL 字符串。
func ctyMapToHCLString(val cty.Value) (string, error) {
	elemMap := val.AsValueMap()
	if len(elemMap) == 0 {
		return "{}", nil
	}
	keys := maps.Keys(elemMap)
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		if k == constant.IaCSpecialValueKey {
			return "", fmt.Errorf("reserved key %q is not allowed", constant.IaCSpecialValueKey)
		}
		s, err := ctyValueToHCLString(elemMap[k])
		if err != nil {
			return "", err
		}
		parts = append(parts, fmt.Sprintf("%s = %s", strconv.Quote(k), s))
	}
	return "{" + strings.Join(parts, ", ") + "}", nil
}

// deepCopyMap 对 map[string]any 做递归深拷贝，防止阶段二 EvalBlock 修改调用方传入的原始 Config。
func deepCopyMap(src map[string]any) map[string]any {
	if src == nil {
		return map[string]any{}
	}
	return maps.DeepCopyMap(src)
}
