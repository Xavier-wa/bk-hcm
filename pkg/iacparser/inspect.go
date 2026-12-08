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
	"errors"
	"fmt"
	"path"
	"sort"
	"strings"

	"hcm/pkg/criteria/constant"
	"hcm/pkg/tools/maps"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"
)

// InspectReq 上传阶段的静态预检与 Provider 绑定解析请求参数。
type InspectReq struct {
	// Modules 按模块路径存放对应的 .tf 文件内容，"." 表示根模块，子模块如 "./modules/net"。
	Modules map[string]map[string][]byte `json:"modules"`
}

// Validate 检查静态预检请求是否合法，根模块 "." 必须存在且至少包含一个 .tf 文件。
func (req *InspectReq) Validate() error {
	if req == nil {
		return errors.New("inspect request is nil")
	}
	if len(req.Modules) == 0 {
		return errors.New("inspect request modules is empty")
	}
	rootFiles, ok := req.Modules[constant.RootModuleKey]
	if !ok || !rootModuleHasTFFile(rootFiles) {
		return errors.New("missing or empty root module \".\"")
	}
	return nil
}

// rootModuleHasTFFile 判断根模块文件表里是否至少有一个 .tf 文件。
func rootModuleHasTFFile(files map[string][]byte) bool {
	for name := range files {
		if strings.EqualFold(path.Ext(name), constant.TFFileSuffix) {
			return true
		}
	}
	return false
}

// ProviderBindingKey 唯一标识模块内声明的一个 Provider 绑定。
type ProviderBindingKey struct {
	// Module 模块地址前缀，根模块为 ""，子模块为 "module.<name>" 形式。
	Module string `json:"module"`
	// Plugin provider 块上的插件名标签。
	Plugin string `json:"plugin"`
	// Alias Provider 别名，未声明或非常量表达式时为 ""。
	Alias string `json:"alias"`
}

// ProviderBinding 描述单个 provider 块拆分出的插件实例绑定、静态配置与未决表达式。
type ProviderBinding struct {
	// PluginInstanceID 静态字面量形式的插件实例 ID；若为表达式则留空并写入 ProviderPendingExprs。
	PluginInstanceID string `json:"plugin_instance_id,omitempty"`
	// ProviderConfig 静态字面量扩展属性，嵌套对象/列表中的未决叶子使用 nil 占位。
	ProviderConfig map[string]any `json:"provider_config,omitempty"`
	// ProviderPendingExprs 非常量表达式属性映射，key 为属性名或点号路径，value 为原始表达式源码。
	ProviderPendingExprs map[string]string `json:"provider_pending_exprs,omitempty"`
}

// InspectResult 静态预检与 Provider 绑定解析的联合返回结果。
type InspectResult struct {
	// ProviderBindings 全工程所有已遍历模块的 Provider 绑定映射表。
	ProviderBindings map[ProviderBindingKey]ProviderBinding `json:"provider_bindings"`
	// ImportTargets 全工程所有 import 块声明的目标资源地址列表（如 "tencentcloud_vpc.main"），已去重并按字典序排序。
	ImportTargets []string `json:"import_targets,omitempty"`
}

// inspectExtraForbiddenFunctions 在 forbiddenFunctions 基础上补充拦截读文件哈希类宿主机函数。
var inspectExtraForbiddenFunctions = map[string]bool{
	"filemd5":    true,
	"filesha1":   true,
	"filesha256": true,
	"filesha512": true,
}

// Inspect 在不传入外部变量（vars）的条件下执行一次静态预检，同步返回全工程的 ProviderBindings。
// 预检流程按以下顺序执行：
//  1. 复用 parseModuleFiles 与 findModuleFiles 从根模块 "." 解析语法与顶层块；
//  2. 遍历已解析 AST 检查禁用函数，不进行变量绑定与表达式求值；
//  3. 在同一轮遍历中拆分原始 provider 块属性，填充 ProviderBindings 并拦截重复声明；
//  4. 仅沿纯字符串字面量 source 递归检查本地子模块（含循环引用与深度限制），非常量 source 不展开。
func Inspect(req *InspectReq) (*InspectResult, error) {
	if err := req.Validate(); err != nil {
		return nil, err
	}

	exp := newExpander(req.Modules)
	bindings, importTargets, err := exp.inspectModule(constant.RootModuleKey, "", 0, nil)
	if err != nil {
		return nil, err
	}

	return &InspectResult{
		ProviderBindings: bindings,
		ImportTargets:    dedupAndSortStrings(importTargets),
	}, nil
}

// inspectModule 递归预检单个模块并返回该模块及其子模块的 ProviderBindings 与 ImportTargets。
func (e *expander) inspectModule(sourcePath, modulePrefix string, depth int,
	callStack []string) (map[ProviderBindingKey]ProviderBinding, []string, error) {

	if depth > constant.MaxModuleDepth {
		return nil, nil, fmt.Errorf("module recursion depth %d exceeds maximum limit of %d",
			depth, constant.MaxModuleDepth)
	}

	rawMod, resolvedKey, err := e.getOrParseModule(sourcePath)
	if err != nil {
		return nil, nil, err
	}

	// 检测模块循环引用（如 A -> B -> A）。
	for _, seen := range callStack {
		if seen == resolvedKey {
			return nil, nil, fmt.Errorf("circular module dependency detected: %s -> %s",
				strings.Join(callStack, " -> "), resolvedKey)
		}
	}
	nextStack := append(append([]string(nil), callStack...), resolvedKey)

	// 1. 静态扫描当前模块全部表达式中的禁用函数调用。
	if err := checkModuleForbiddenFunctions(rawMod); err != nil {
		return nil, nil, err
	}

	// 2. 在同一次遍历中提取当前模块的 ProviderBindings。
	fileSources := buildModuleFileSources(resolvedKey, e.modules[resolvedKey])
	bindings, err := collectModuleProviderBindings(rawMod, fileSources, modulePrefix)
	if err != nil {
		return nil, nil, err
	}

	// 3. 在同一次遍历中提取当前模块所有 import 块的目标资源地址，供 .tfstate 导入冲突校验使用。
	importTargets, err := collectModuleImportTargets(rawMod, modulePrefix)
	if err != nil {
		return nil, nil, err
	}

	// 4. 仅沿纯字符串字面量 source 递归检查本地子模块；非字面量 source 不展开也不报错。
	for _, modBlk := range rawMod.modules {
		srcAttr, ok := modBlk.Body.Attributes["source"]
		if !ok {
			continue
		}
		literalSource, isLiteral := extractStaticString(srcAttr.Expr)
		if !isLiteral {
			continue
		}

		childModPath, err := resolveInspectChildPath(resolvedKey, literalSource)
		if err != nil {
			return nil, nil, fmt.Errorf("module %q invalid source %q: %w", modBlk.Labels[0], literalSource, err)
		}
		childPrefix := joinModulePrefix(modulePrefix, "module."+modBlk.Labels[0])
		childBindings, childImports, err := e.inspectModule(childModPath, childPrefix, depth+1, nextStack)
		if err != nil {
			return nil, nil, err
		}
		for k, v := range childBindings {
			if _, dup := bindings[k]; dup {
				return nil, nil, fmt.Errorf("duplicate provider declaration for module=%q plugin=%q alias=%q",
					k.Module, k.Plugin, k.Alias)
			}
			bindings[k] = v
		}
		importTargets = append(importTargets, childImports...)
	}

	return bindings, importTargets, nil
}

// collectModuleImportTargets 提取模块内所有 import 块的 to 目标资源地址并拼上模块前缀。
//
// 举例：
//   - 根模块 import { to = tencentcloud_vpc.main } -> "tencentcloud_vpc.main"
//   - 子模块 module.net 内 import { to = tencentcloud_subnet.app } -> "module.net.tencentcloud_subnet.app"
func collectModuleImportTargets(rawMod *rawModule, modulePrefix string) ([]string, error) {
	if len(rawMod.imports) == 0 {
		return nil, nil
	}
	targets := make([]string, 0, len(rawMod.imports))
	for _, imp := range rawMod.imports {
		toAttr, ok := imp.Body.Attributes["to"]
		if !ok {
			continue
		}
		typeName, resName, err := parseImportTarget(toAttr.Expr)
		if err != nil {
			return nil, err
		}
		targets = append(targets, joinModulePrefix(modulePrefix, typeName+"."+resName))
	}
	return targets, nil
}

// resolveInspectChildPath 基于当前模块路径解析子模块的相对 source 路径，拦截向上逃逸出根目录的路径。
func resolveInspectChildPath(curModPath, literalSource string) (string, error) {
	trimmed := strings.TrimSpace(literalSource)
	if trimmed == "" {
		return "", fmt.Errorf("empty module source")
	}
	joined := path.Clean(path.Join(curModPath, trimmed))
	if joined == ".." || strings.HasPrefix(joined, "../") {
		return "", fmt.Errorf("module source %q escapes root directory", literalSource)
	}
	return joined, nil
}

// checkModuleForbiddenFunctions 遍历模块内所有顶层块的 AST 表达式，拦截 forbiddenFunctions 中的函数调用。
func checkModuleForbiddenFunctions(rawMod *rawModule) error {
	// 按固定顺序扫描各类块，保证报错确定性。
	varNames := maps.Keys(rawMod.variables)
	sort.Strings(varNames)
	for _, name := range varNames {
		if err := checkBodyForbiddenFunctions(rawMod.variables[name].Body); err != nil {
			return err
		}
	}

	localNames := maps.Keys(rawMod.locals)
	sort.Strings(localNames)
	for _, name := range localNames {
		if err := checkExprForbiddenFunctions(rawMod.locals[name]); err != nil {
			return err
		}
	}

	outputNames := maps.Keys(rawMod.outputs)
	sort.Strings(outputNames)
	for _, name := range outputNames {
		if err := checkExprForbiddenFunctions(rawMod.outputs[name]); err != nil {
			return err
		}
	}

	blockGroups := [][]*hclsyntax.Block{
		rawMod.providers,
		rawMod.modules,
		rawMod.resources,
		rawMod.datas,
		rawMod.imports,
	}
	for _, group := range blockGroups {
		for _, blk := range group {
			if err := checkBodyForbiddenFunctions(blk.Body); err != nil {
				return err
			}
		}
	}
	return nil
}

// checkBodyForbiddenFunctions 递归扫描 HCL Body 下的所有属性及嵌套子块中的禁用函数调用。
func checkBodyForbiddenFunctions(body *hclsyntax.Body) error {
	attrNames := maps.Keys(body.Attributes)
	sort.Strings(attrNames)
	for _, name := range attrNames {
		if err := checkExprForbiddenFunctions(body.Attributes[name].Expr); err != nil {
			return err
		}
	}
	for _, sub := range body.Blocks {
		if err := checkBodyForbiddenFunctions(sub.Body); err != nil {
			return err
		}
	}
	return nil
}

// checkExprForbiddenFunctions 使用 hclsyntax.VisitAll 深度遍历表达式节点，检查是否调用禁用函数。
func checkExprForbiddenFunctions(expr hclsyntax.Expression) error {
	var forbiddenErr error
	_ = hclsyntax.VisitAll(expr, func(node hclsyntax.Node) hcl.Diagnostics {
		if forbiddenErr != nil {
			return nil
		}
		if fc, ok := node.(*hclsyntax.FunctionCallExpr); ok {
			if forbiddenFunctions[fc.Name] || inspectExtraForbiddenFunctions[fc.Name] {
				forbiddenErr = fmt.Errorf("forbidden function %q called at %s", fc.Name, fc.Range().String())
			}
		}
		return nil
	})
	return forbiddenErr
}

// buildModuleFileSources 按 parseModuleFiles 的 fullPath 规则（"<modPath>/<fileName>"）组装原始源码映射，
// 供 sliceExprSource 按表达式 Range 截取原文。
func buildModuleFileSources(modPath string, files map[string][]byte) map[string][]byte {
	sources := make(map[string][]byte, len(files))
	for fn, data := range files {
		sources[modPath+"/"+fn] = data
	}
	return sources
}

// collectModuleProviderBindings 从模块原始 provider 块中提取 ProviderBindingKey 与 ProviderBinding，
// 同一 (module, plugin, alias) 重复声明时返回错误。
func collectModuleProviderBindings(rawMod *rawModule, fileSources map[string][]byte,
	modulePrefix string) (map[ProviderBindingKey]ProviderBinding, error) {

	bindings := make(map[ProviderBindingKey]ProviderBinding, len(rawMod.providers))
	for _, blk := range rawMod.providers {
		rawPlugin := blk.Labels[0]

		binding := ProviderBinding{}
		pendingExprs := make(map[string]string)

		// 1. 解析 plugin_instance_id：纯字符串字面量直接赋值，表达式原样写入 ProviderPendingExprs。
		if attr, ok := blk.Body.Attributes["plugin_instance_id"]; ok {
			if lit, isLit := extractStaticString(attr.Expr); isLit {
				binding.PluginInstanceID = lit
			} else {
				pendingExprs["plugin_instance_id"] = sliceExprSource(fileSources, attr.Expr)
			}
		}

		// 2. 解析 alias：纯字符串字面量写入 Key.Alias，表达式不求值且写入 ProviderPendingExprs。
		alias := ""
		if attr, ok := blk.Body.Attributes["alias"]; ok {
			if lit, isLit := extractStaticString(attr.Expr); isLit {
				alias = lit
			} else {
				pendingExprs["alias"] = sliceExprSource(fileSources, attr.Expr)
			}
		}

		// 3. 拆分 provider 块内其余扩展属性及嵌套子块。
		config, bodyPending, err := decomposeProviderBody(fileSources, blk.Body, "", true)
		if err != nil {
			return nil, fmt.Errorf("provider %q in module %q: %w", rawPlugin, modulePrefix, err)
		}
		for k, v := range bodyPending {
			pendingExprs[k] = v
		}

		if len(config) > 0 {
			binding.ProviderConfig = config
		}
		if len(pendingExprs) > 0 {
			binding.ProviderPendingExprs = pendingExprs
		}

		key := ProviderBindingKey{
			Module: modulePrefix,
			Plugin: rawPlugin,
			Alias:  alias,
		}
		if _, dup := bindings[key]; dup {
			return nil, fmt.Errorf("duplicate provider declaration for module=%q plugin=%q alias=%q",
				key.Module, key.Plugin, key.Alias)
		}
		bindings[key] = binding
	}
	return bindings, nil
}

// decomposeProviderBody 拆分 provider 块的属性和嵌套子块，返回静态配置 map 与未决表达式 map：
// 静态字面量进入 config，非常量表达式记入 pendingExprs，嵌套结构中的未决叶子用 nil 占位。
//
// 举例（顶层调用，isTopLevel=true，跳过 plugin_instance_id 和 alias）：
//
//	输入 HCL：
//	  region   = "ap-guangzhou"
//	  endpoint = tencentcloud_vpc.main.id
//	  nested   = { static_k = "v1", dyn_k = var.secret }
//	  assume_role {
//	    role_arn = var.role_arn
//	  }
//	返回：
//	  config: {
//	      "region":      "ap-guangzhou",
//	      "nested":      {"static_k": "v1", "dyn_k": nil},
//	      "assume_role": [{"role_arn": nil}],
//	  }
//	  pendingExprs: {
//	      "endpoint":               "tencentcloud_vpc.main.id",
//	      "nested.dyn_k":           "var.secret",
//	      "assume_role.0.role_arn": "var.role_arn",
//	  }
func decomposeProviderBody(fileSources map[string][]byte, body *hclsyntax.Body, dotPrefix string,
	isTopLevel bool) (map[string]any, map[string]string, error) {

	config := make(map[string]any)
	pendingExprs := make(map[string]string)

	// 1. 按属性名字典序遍历当前层属性，顶层跳过已单独处理的 plugin_instance_id 和 alias。
	attrNames := maps.Keys(body.Attributes)
	sort.Strings(attrNames)
	for _, name := range attrNames {
		if isTopLevel && (name == "plugin_instance_id" || name == "alias") {
			continue
		}
		attr := body.Attributes[name]
		fieldPath := joinDotPath(dotPrefix, name)

		// 2. 先尝试按内联对象 {...} 或对象列表 [{...}] 拆解，命中则合并其静态结构与未决表达式。
		val, attrPending, handled, err := tryDecomposeStaticStructuredAttr(fileSources, attr.Expr, fieldPath)
		if err != nil {
			return nil, nil, err
		}
		if handled {
			config[name] = val
			for k, v := range attrPending {
				pendingExprs[k] = v
			}
			continue
		}

		// 3. 再尝试按纯字面量求值，命中则直接写入静态配置。
		if goVal, isLit, err := evalStaticValue(attr.Expr); err != nil {
			return nil, nil, err
		} else if isLit {
			config[name] = goVal
			continue
		}

		// 4. 其余动态表达式截取原文记入 pendingExprs；嵌套子块内需在 config 中以 nil 占位以便后续回填。
		if dotPrefix != "" {
			config[name] = nil
		}
		pendingExprs[fieldPath] = sliceExprSource(fileSources, attr.Expr)
	}

	// 5. 把嵌套子块（如 assume_role {}）按块名分组，用 blockOrder 记住出现顺序，避免遍历 map 乱序。
	var blockOrder []string
	grouped := make(map[string][]*hclsyntax.Block)
	for _, sub := range body.Blocks {
		if _, exists := grouped[sub.Type]; !exists {
			blockOrder = append(blockOrder, sub.Type)
		}
		grouped[sub.Type] = append(grouped[sub.Type], sub)
	}

	// 6. 逐个递归拆解子块：同名子块收成列表挂到 config[块名]，未决表达式带上 "<块名>.<下标>" 前缀合并进 pendingExprs。
	for _, blkType := range blockOrder {
		blks := grouped[blkType]
		sliceOut := make([]any, 0, len(blks))
		for idx, sub := range blks {
			// 这里 subPrefix 是 "<blkType>.<idx>"，比如 "assume_role.0"、"assume_role.1"
			// TODO：根据语法解析的改动可能需要调整为 "<blkType>[idx]""<blkType>[key]"/。
			subPrefix := fmt.Sprintf("%s.%d", joinDotPath(dotPrefix, blkType), idx)
			subMap, subPending, err := decomposeProviderBody(fileSources, sub.Body, subPrefix, false)
			if err != nil {
				return nil, nil, err
			}
			for k, v := range subPending {
				pendingExprs[k] = v
			}
			sliceOut = append(sliceOut, subMap)
		}
		config[blkType] = sliceOut
	}
	return config, pendingExprs, nil
}

// tryDecomposeStaticStructuredAttr 对内联对象 {...} 或对象列表 [{...}] 进行逐字段静态/未决拆分，
// 返回拆解后的静态结构、未决表达式映射以及是否命中；其他类型（如标量、普通数组）返回 handled=false。
//
// 举例 1（内联对象）：
//
//	输入：fieldPath="tags", expr=`{ env = "prod", name = var.app }`
//	返回：
//	  val          = {"env": "prod", "name": nil}
//	  pendingExprs = {"tags.name": "var.app"}
//	  handled      = true
//
// 举例 2（对象列表）：
//
//	输入：fieldPath="rules", expr=`[{ port = 80 }, { port = var.https_port }]`
//	返回：
//	  val          = [{"port": 80}, {"port": nil}]
//	  pendingExprs = {"rules.1.port": "var.https_port"}
//	  handled      = true
func tryDecomposeStaticStructuredAttr(fileSources map[string][]byte, expr hclsyntax.Expression,
	fieldPath string) (any, map[string]string, bool, error) {

	if objExpr, ok := expr.(*hclsyntax.ObjectConsExpr); ok {
		subMap, pendingExprs, err := decomposeStaticObjectCons(fileSources, objExpr, fieldPath)
		if err != nil {
			return nil, nil, false, err
		}
		return subMap, pendingExprs, true, nil
	}

	tupExpr, ok := expr.(*hclsyntax.TupleConsExpr)
	if !ok || len(tupExpr.Exprs) == 0 {
		return nil, nil, false, nil
	}
	for _, elem := range tupExpr.Exprs {
		if _, isObj := elem.(*hclsyntax.ObjectConsExpr); !isObj {
			return nil, nil, false, nil
		}
	}

	sliceVal := make([]any, 0, len(tupExpr.Exprs))
	pendingExprs := make(map[string]string)
	for i, elem := range tupExpr.Exprs {
		elemPath := fmt.Sprintf("%s.%d", fieldPath, i)
		subMap, elemPending, err := decomposeStaticObjectCons(fileSources, elem.(*hclsyntax.ObjectConsExpr), elemPath)
		if err != nil {
			return nil, nil, false, err
		}
		for k, v := range elemPending {
			pendingExprs[k] = v
		}
		sliceVal = append(sliceVal, subMap)
	}
	return sliceVal, pendingExprs, true, nil
}

// decomposeStaticObjectCons 拆解单个内联对象表达式：字面量填值，非常量表达式填 nil 占位并返回对应的 pendingExprs。
//
// 举例：
//
//	输入：prefix="nested", objExpr=`{ static_k = "v1", dyn_k = var.secret }`
//	返回：
//	  subMap       = {"static_k": "v1", "dyn_k": nil}
//	  pendingExprs = {"nested.dyn_k": "var.secret"}
func decomposeStaticObjectCons(fileSources map[string][]byte, objExpr *hclsyntax.ObjectConsExpr,
	prefix string) (map[string]any, map[string]string, error) {

	subMap := make(map[string]any, len(objExpr.Items))
	pendingExprs := make(map[string]string)
	for _, item := range objExpr.Items {
		keyStr, ok := extractStaticObjectKey(item.KeyExpr)
		if !ok {
			return nil, nil, fmt.Errorf("provider object key must be a static string at %s",
				item.KeyExpr.Range().String())
		}
		leafPath := joinDotPath(prefix, keyStr)
		if goVal, isLit, err := evalStaticValue(item.ValueExpr); err != nil {
			return nil, nil, err
		} else if isLit {
			subMap[keyStr] = goVal
			continue
		}
		subMap[keyStr] = nil
		pendingExprs[leafPath] = sliceExprSource(fileSources, item.ValueExpr)
	}
	return subMap, pendingExprs, nil
}

// extractStaticObjectKey 提取对象字面量项的静态键名（支持裸标识符与纯字符串字面量）。
//
// 举例：
//   - `static_k = "v1"`         -> ("static_k", true)   // 裸标识符键
//   - `"region" = "ap-guangzhou"` -> ("region", true)   // 字符串字面量键
//   - `(var.name) = "v1"`       -> ("", false)          // 动态键不支持
func extractStaticObjectKey(keyExpr hclsyntax.Expression) (string, bool) {
	if objKey, ok := keyExpr.(*hclsyntax.ObjectConsKeyExpr); ok {
		keyExpr = objKey.Wrapped
	}
	if kw := hcl.ExprAsKeyword(keyExpr); kw != "" {
		return kw, true
	}
	return extractStaticString(keyExpr)
}

// extractStaticString 判断表达式是否为纯字符串字面量（不含插值、变量或函数调用），若是则返回其值。
//
// 举例：
//   - `"./modules/net"` -> ("./modules/net", true)
//   - `123`             -> ("", false)  // 非字符串类型
//   - `var.alias`       -> ("", false)  // 变量引用
//   - `upper("a")`      -> ("", false)  // 函数调用
func extractStaticString(expr hclsyntax.Expression) (string, bool) {
	if !isStaticExpr(expr) {
		return "", false
	}
	val, diags := expr.Value(nil)
	if diags.HasErrors() || !val.IsKnown() || val.IsNull() || val.Type() != cty.String {
		return "", false
	}
	return val.AsString(), true
}

// evalStaticValue 当表达式不包含任何变量引用或函数调用时，将其转为 Go 值；否则返回 isLit=false。
//
// 举例：
//   - `"ap-guangzhou"` -> ("ap-guangzhou", true, nil)
//   - `80`             -> (80, true, nil)
//   - `["a", "b"]`     -> ([]any{"a", "b"}, true, nil)
//   - `var.secret`     -> (nil, false, nil)
func evalStaticValue(expr hclsyntax.Expression) (any, bool, error) {
	if !isStaticExpr(expr) {
		return nil, false, nil
	}
	val, diags := expr.Value(nil)
	if diags.HasErrors() || !val.IsKnown() {
		return nil, false, nil
	}
	goVal, err := ctyToGo(val, false)
	if err != nil {
		return nil, false, err
	}
	return goVal, true, nil
}

// isStaticExpr 检查表达式 AST 是否为纯字面量（不包含变量引用、函数调用、for/splat 等动态节点）。
//
// 举例：
//   - `"v1"`、`80`、`true`、`["a", "b"]`           -> true
//   - `var.secret`、`local.env`                     -> false（变量引用）
//   - `upper("a")`、`cond ? "a" : "b"`、`list.*.id` -> false（函数/条件/splat 表达式）
func isStaticExpr(expr hclsyntax.Expression) bool {
	if len(expr.Variables()) > 0 {
		return false
	}
	static := true
	_ = hclsyntax.VisitAll(expr, func(node hclsyntax.Node) hcl.Diagnostics {
		if !static {
			return nil
		}
		switch node.(type) {
		case *hclsyntax.FunctionCallExpr, *hclsyntax.ScopeTraversalExpr,
			*hclsyntax.ForExpr, *hclsyntax.SplatExpr, *hclsyntax.ConditionalExpr:
			static = false
		}
		return nil
	})
	return static
}

// sliceExprSource 从原始 .tf 源码中按表达式 Range 截取原始表达式文本。
//
// 举例：
//   - 源码 `dyn_k = var.secret`               -> 返回 "var.secret"
//   - 源码 `endpoint = tencentcloud_vpc.a.id` -> 返回 "tencentcloud_vpc.a.id"
func sliceExprSource(fileSources map[string][]byte, expr hclsyntax.Expression) string {
	rng := expr.Range()
	if src, ok := fileSources[rng.Filename]; ok && rng.Start.Byte >= 0 && rng.End.Byte <= len(src) {
		return strings.TrimSpace(string(rng.SliceBytes(src)))
	}
	return strings.TrimSpace(rng.String())
}
