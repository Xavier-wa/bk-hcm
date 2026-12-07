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

package pool

import (
	"errors"
	"fmt"
	"maps"
	"slices"

	"hcm/cmd/hc-service/logics/tfruntime/executor"
	coreplugin "hcm/pkg/api/core/plugin"
	"hcm/pkg/kit"
	"hcm/pkg/plugin/tfplugin5"

	tfjson "github.com/hashicorp/terraform-json"
	"github.com/zclconf/go-cty/cty"
)

// getRuntimeSchemas 首次通过 SchemaManager 按本地插件版本取并适配 Schema，之后在池生命周期内复用同一份只读运行时结构。
func (p *PluginPool) getRuntimeSchemas(kt *kit.Kit) (*executor.RuntimeSchemas, error) {
	p.poolLock.Lock()
	schemas := p.schemas
	p.poolLock.Unlock()
	if schemas != nil {
		return schemas, nil
	}

	if p.schemaMgr == nil {
		return nil, errors.New("schema manager should not be nil")
	}

	ps, err := p.schemaMgr.GetSchema(kt, coreplugin.PluginInfo{
		Name:    p.pluginName,
		Version: p.pluginVersion,
	})
	if err != nil {
		return nil, fmt.Errorf("get plugin schema for %s@%s failed: %w", p.pluginName, p.pluginVersion, err)
	}

	adapted, err := adaptRuntimeSchemas(ps)
	if err != nil {
		return nil, fmt.Errorf("adapt runtime schemas for %s@%s failed: %w", p.pluginName, p.pluginVersion, err)
	}

	p.poolLock.Lock()
	if p.schemas == nil {
		p.schemas = adapted
	}
	schemas = p.schemas
	p.poolLock.Unlock()
	return schemas, nil
}

// adaptRuntimeSchemas 将持久化缓存的 Terraform JSON Schema 适配为执行器共享的只读协议 Schema。
func adaptRuntimeSchemas(in *coreplugin.PluginSchema) (*executor.RuntimeSchemas, error) {
	if in == nil {
		return nil, errors.New("plugin schema is nil")
	}

	provider, err := adaptTFSchema(in.ConfigSchema, "provider")
	if err != nil {
		return nil, err
	}
	resources, err := adaptTFSchemaMap(in.ResourceSchemas, "resource_schemas")
	if err != nil {
		return nil, err
	}
	dataSources, err := adaptTFSchemaMap(in.DataSourceSchemas, "data_source_schemas")
	if err != nil {
		return nil, err
	}

	return &executor.RuntimeSchemas{
		Provider:    provider,
		Resources:   resources,
		DataSources: dataSources,
	}, nil
}

func adaptTFSchemaMap(in map[string]*tfjson.Schema, prefix string) (map[string]*tfplugin5.Schema, error) {
	out := make(map[string]*tfplugin5.Schema, len(in))
	for _, name := range slices.Sorted(maps.Keys(in)) {
		adapted, err := adaptTFSchema(in[name], prefix+"."+name)
		if err != nil {
			return nil, err
		}
		out[name] = adapted
	}
	return out, nil
}

func adaptTFSchema(in *tfjson.Schema, path string) (*tfplugin5.Schema, error) {
	if in == nil || in.Block == nil {
		return nil, fmt.Errorf("%s block is required", path)
	}
	block, err := adaptTFBlock(in.Block, path)
	if err != nil {
		return nil, err
	}
	return &tfplugin5.Schema{
		Version: int64(in.Version),
		Block:   block,
	}, nil
}

func adaptTFBlock(in *tfjson.SchemaBlock, path string) (*tfplugin5.Schema_Block, error) {
	if in == nil {
		return &tfplugin5.Schema_Block{}, nil
	}

	attrs := make([]*tfplugin5.Schema_Attribute, 0, len(in.Attributes))
	for _, name := range slices.Sorted(maps.Keys(in.Attributes)) {
		attrPath := path + "." + name
		if name == "" {
			return nil, fmt.Errorf("attribute %s: name is empty", attrPath)
		}
		attr := in.Attributes[name]
		if attr == nil {
			return nil, fmt.Errorf("attribute %s: schema is nil", attrPath)
		}
		if attr.AttributeType == cty.NilType {
			return nil, fmt.Errorf("attribute %s: type is required", attrPath)
		}
		rawType, err := attr.AttributeType.MarshalJSON()
		if err != nil {
			return nil, fmt.Errorf("attribute %s: marshal type failed: %w", attrPath, err)
		}
		attrs = append(attrs, &tfplugin5.Schema_Attribute{
			Name:        name,
			Type:        rawType,
			Description: attr.Description,
			Required:    attr.Required,
			Optional:    attr.Optional,
			Computed:    attr.Computed,
			Sensitive:   attr.Sensitive,
			Deprecated:  attr.Deprecated,
			WriteOnly:   attr.WriteOnly,
		})
	}

	blockTypes := make([]*tfplugin5.Schema_NestedBlock, 0, len(in.NestedBlocks))
	for _, name := range slices.Sorted(maps.Keys(in.NestedBlocks)) {
		blockPath := path + "." + name
		if name == "" {
			return nil, fmt.Errorf("nested block %s: name is empty", blockPath)
		}
		if _, exists := in.Attributes[name]; exists {
			return nil, fmt.Errorf("nested block %s: conflicts with attribute", blockPath)
		}
		nested := in.NestedBlocks[name]
		if nested == nil {
			return nil, fmt.Errorf("nested block %s: schema is nil", blockPath)
		}
		mode, err := adaptNestingMode(nested.NestingMode, blockPath)
		if err != nil {
			return nil, err
		}
		block, err := adaptTFBlock(nested.Block, blockPath)
		if err != nil {
			return nil, err
		}
		blockTypes = append(blockTypes, &tfplugin5.Schema_NestedBlock{
			TypeName: name,
			Block:    block,
			Nesting:  mode,
			MinItems: int64(nested.MinItems),
			MaxItems: int64(nested.MaxItems),
		})
	}

	return &tfplugin5.Schema_Block{
		Attributes:  attrs,
		BlockTypes:  blockTypes,
		Description: in.Description,
		Deprecated:  in.Deprecated,
	}, nil
}

func adaptNestingMode(mode tfjson.SchemaNestingMode, path string) (tfplugin5.Schema_NestedBlock_NestingMode, error) {
	switch mode {
	case tfjson.SchemaNestingModeSingle:
		return tfplugin5.Schema_NestedBlock_SINGLE, nil
	case tfjson.SchemaNestingModeList:
		return tfplugin5.Schema_NestedBlock_LIST, nil
	case tfjson.SchemaNestingModeSet:
		return tfplugin5.Schema_NestedBlock_SET, nil
	case tfjson.SchemaNestingModeMap:
		return tfplugin5.Schema_NestedBlock_MAP, nil
	case tfjson.SchemaNestingModeGroup:
		return tfplugin5.Schema_NestedBlock_GROUP, nil
	default:
		return tfplugin5.Schema_NestedBlock_INVALID, fmt.Errorf("nested block %s: invalid nesting mode %q", path, mode)
	}
}
