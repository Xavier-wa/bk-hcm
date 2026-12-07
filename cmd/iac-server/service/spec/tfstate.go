/*
 * TencentBlueKing is pleased to support the open source community by making
 * 蓝鲸智云 - 混合云管理平台 (BlueKing - Hybrid Cloud Management System) available.
 * Copyright (C) 2022 THL A29 Limited,
 * a Tencent company. All rights reserved.
 * Licensed under the MIT License (the "License");
 * you may not use this file except in compliance with the License.
 * You may obtain a copy of the License at http://opensource.org/licenses/MIT
 * Unless required by applicable law or agreed to in writing,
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
	"sort"

	"hcm/pkg/api/core"
	dataiac "hcm/pkg/api/data-service/iac"
	dataplugin "hcm/pkg/api/data-service/plugin"
	"hcm/pkg/cc"
	"hcm/pkg/client"
	"hcm/pkg/criteria/constant"
	"hcm/pkg/criteria/enumor"
	"hcm/pkg/criteria/errf"
	"hcm/pkg/dal/dao/tools"
	"hcm/pkg/dal/table/types"
	"hcm/pkg/iac/iacstate/tfstate"
	"hcm/pkg/iacparser"
	"hcm/pkg/kit"
	"hcm/pkg/logs"

	tfjson "github.com/hashicorp/terraform-json"
)

// providerSchemaResolver 定义按插件名解析最新启用版本完整 ProviderSchema 的最小接口。
type providerSchemaResolver interface {
	ResolveProviderSchema(kt *kit.Kit, pluginName string) (*tfjson.ProviderSchema, error)
}

// tfstateImporter 负责 .tfstate 导入全生命周期：空状态准入、转换与三层元数据校验、暂存写库及转正回滚。
type tfstateImporter struct {
	client   *client.ClientSet
	resolver providerSchemaResolver
	cleaner  *specCleaner
}

// newTfstateImporter 创建 .tfstate 导入协作器。
func newTfstateImporter(cli *client.ClientSet, resolver providerSchemaResolver,
	cleaner *specCleaner) *tfstateImporter {

	return &tfstateImporter{
		client:   cli,
		resolver: resolver,
		cleaner:  cleaner,
	}
}

// Prepare 在任何数据库写入之前完成空状态准入、v4 .tfstate 转换与去重三层元数据校验。
// 若 .tfstate 的 resources 为空，直接返回 nil 且不写入任何 iac_state。
func (imp *tfstateImporter) Prepare(kt *kit.Kit, repositoryID string, rawTfstate []byte,
	inspectRes *iacparser.InspectResult) ([]*tfstate.ConvertedState, error) {

	// 空状态准入检查（即便本次 resources 为空，非空仓库也不允许携带 .tfstate 导入）。
	if err := imp.checkEmptyStateAdmission(kt, repositoryID); err != nil {
		return nil, err
	}

	convertRes, err := tfstate.Convert(&tfstate.ConvertInput{
		RawTfstate:       rawTfstate,
		ProviderBindings: inspectRes.ProviderBindings,
		ImportTargets:    inspectRes.ImportTargets,
	})
	if err != nil {
		logs.Errorf("convert tfstate failed, err: %v, repository_id: %s, rid: %s", err, repositoryID, kt.Rid)
		return nil, err
	}
	if convertRes == nil || len(convertRes.Records) == 0 {
		return nil, nil
	}

	if err := imp.validateMetadata(kt, convertRes.Records); err != nil {
		return nil, err
	}

	return convertRes.Records, nil
}

// checkEmptyStateAdmission 校验仓库内无已生效受管状态（import_from_spec_id == ""）且无活跃执行任务。
func (imp *tfstateImporter) checkEmptyStateAdmission(kt *kit.Kit, repositoryID string) error {
	count, err := imp.countActiveRepoStates(kt, repositoryID)
	if err != nil {
		return err
	}
	if count > 0 {
		return errf.Newf(errf.InvalidParameter,
			"repository %s already has %d active state records, tfstate import is only allowed on empty state",
			repositoryID, count)
	}
	return imp.checkNoActiveRun(kt, repositoryID)
}

// countActiveRepoStates 统计指定仓库下已生效（import_from_spec_id == ""）的 iac_state 数量。
func (imp *tfstateImporter) countActiveRepoStates(kt *kit.Kit, repositoryID string) (uint64, error) {
	res, err := imp.client.DataService().Global.IacState.List(kt, &dataiac.IacStateListReq{
		Filter: tools.ExpressionAnd(
			tools.RuleEqual("repository_id", repositoryID),
			tools.RuleEqual("import_from_spec_id", ""),
		),
		Page: &core.BasePage{Count: true},
	})
	if err != nil {
		logs.Errorf("count active iac states failed, err: %v, repository_id: %s, rid: %s", err, repositoryID, kt.Rid)
		return 0, err
	}
	if res == nil {
		return 0, nil
	}
	return res.Count, nil
}

// checkNoActiveRun 校验目标仓库是否存在未结束的执行任务。
func (imp *tfstateImporter) checkNoActiveRun(kt *kit.Kit, repositoryID string) error {
	return checkNoActiveRun(kt, imp.client, repositoryID)
}

// checkNoActiveRun 查询目标仓库是否存在非终态 iac_run，存在时返回 InvalidParameter 拒绝并发执行或状态导入。
func checkNoActiveRun(kt *kit.Kit, cli *client.ClientSet, repositoryID string) error {
	res, err := cli.DataService().Global.IacRun.List(kt, &dataiac.IacRunListReq{
		Filter: tools.ExpressionAnd(
			tools.RuleEqual("repo_id", repositoryID),
			tools.RuleIn("phase", enumor.NonTerminalRunPhases()),
		),
		Page: &core.BasePage{Count: true},
	})
	if err != nil {
		logs.Errorf("count active iac runs failed, err: %v, repository_id: %s, rid: %s", err, repositoryID, kt.Rid)
		return err
	}
	if res != nil && res.Count > 0 {
		return errf.Newf(errf.InvalidParameter,
			"repository %s already has %d active run(s), concurrent execution or state import is not allowed",
			repositoryID, res.Count)
	}
	return nil
}

// validateMetadata 对转换后的全部状态实例执行三层去重元数据校验，任一不通过即在写库前拒绝：
// 插件实例租户归属与 plugin_name 匹配 -> 最新 enabled 插件 Schema 获取 -> type_name 存在性（不校验 schema_version）。
func (imp *tfstateImporter) validateMetadata(kt *kit.Kit, records []*tfstate.ConvertedState) error {
	expectedPluginsByInstID := make(map[string]map[string]struct{})
	pluginSet := make(map[string]struct{})
	for _, rec := range records {
		if rec == nil || rec.Current == nil || rec.Current.PluginInstanceID == "" || rec.Current.Plugin == "" {
			return errf.Newf(errf.InvalidParameter, "block %q has empty plugin or plugin_instance_id", rec.BlockID)
		}
		instID := rec.Current.PluginInstanceID
		pluginName := rec.Current.Plugin
		if expectedPluginsByInstID[instID] == nil {
			expectedPluginsByInstID[instID] = make(map[string]struct{})
		}
		expectedPluginsByInstID[instID][pluginName] = struct{}{}
		pluginSet[pluginName] = struct{}{}
	}

	if err := imp.validatePluginInstances(kt, expectedPluginsByInstID); err != nil {
		return err
	}

	schemasByPlugin, err := imp.loadPluginSchemas(kt, pluginSet)
	if err != nil {
		return err
	}

	for _, rec := range records {
		providerSchema := schemasByPlugin[rec.Current.Plugin]
		var found bool
		switch rec.Kind {
		case enumor.IacStateKindResource:
			_, found = providerSchema.ResourceSchemas[rec.Current.Type]
		case enumor.IacStateKindData:
			_, found = providerSchema.DataSourceSchemas[rec.Current.Type]
		default:
			return errf.Newf(errf.InvalidParameter, "block %q has unsupported state kind %q", rec.BlockID, rec.Kind)
		}
		if !found {
			return errf.Newf(errf.InvalidParameter,
				"block %q references unknown %s type %q in plugin %q",
				rec.BlockID, rec.Kind, rec.Current.Type, rec.Current.Plugin)
		}
	}
	return nil
}

// validatePluginInstances 分批（每批 <= 100）查询去重后的插件实例 ID，确认均归属当前租户且 plugin_name 匹配。
func (imp *tfstateImporter) validatePluginInstances(kt *kit.Kit,
	expectedPluginsByInstID map[string]map[string]struct{}) error {

	instIDs := make([]string, 0, len(expectedPluginsByInstID))
	for id := range expectedPluginsByInstID {
		instIDs = append(instIDs, id)
	}
	sort.Strings(instIDs)

	foundPluginByID := make(map[string]string, len(instIDs))
	for start := 0; start < len(instIDs); start += constant.BatchOperationMaxLimit {
		end := start + constant.BatchOperationMaxLimit
		if end > len(instIDs) {
			end = len(instIDs)
		}
		batch := instIDs[start:end]

		res, err := imp.client.DataService().Global.IacPluginInstance.List(kt, &dataplugin.IacPluginInstanceListReq{
			Fields: []string{"id", "plugin_name"},
			Filter: tools.ContainersExpression("id", batch),
			Page:   &core.BasePage{Start: 0, Limit: uint(len(batch))},
		})
		if err != nil {
			logs.Errorf("list iac plugin instances failed during tfstate validation, err: %v, count: %d, rid: %s",
				err, len(batch), kt.Rid)
			return err
		}
		if res != nil {
			for i := range res.Details {
				foundPluginByID[res.Details[i].ID] = res.Details[i].PluginName
			}
		}
	}

	for _, id := range instIDs {
		actualPlugin, ok := foundPluginByID[id]
		if !ok {
			return errf.Newf(errf.InvalidParameter, "plugin_instance_id %q not found in current tenant", id)
		}
		for expectedPlugin := range expectedPluginsByInstID[id] {
			if actualPlugin != expectedPlugin {
				return errf.Newf(errf.InvalidParameter,
					"plugin_instance_id %q belongs to plugin %q, expected %q", id, actualPlugin, expectedPlugin)
			}
		}
	}
	return nil
}

// loadPluginSchemas 按去重插件名依次解析最新 enabled 版本的完整 ProviderSchema。
func (imp *tfstateImporter) loadPluginSchemas(kt *kit.Kit,
	pluginSet map[string]struct{}) (map[string]*tfjson.ProviderSchema, error) {

	plugins := make([]string, 0, len(pluginSet))
	for p := range pluginSet {
		plugins = append(plugins, p)
	}
	sort.Strings(plugins)

	schemas := make(map[string]*tfjson.ProviderSchema, len(plugins))
	for _, pluginName := range plugins {
		providerSchema, err := imp.resolver.ResolveProviderSchema(kt, pluginName)
		if err != nil {
			// 插件不存在或未启用属于元数据不满足导入前提，统一转译为 400 InvalidParameter。
			if ef, ok := err.(*errf.ErrorF); ok && ef.Code == errf.RecordNotFound {
				return nil, errf.Newf(errf.InvalidParameter, "enabled plugin %q not found", pluginName)
			}
			return nil, err
		}
		schemas[pluginName] = providerSchema
	}
	return schemas, nil
}

// WriteStaging 在写库硬超时上下文下，按条数上限与字节上限双阈值分批写入 iac_state 暂存态
// （import_from_spec_id = specID），返回生成的全部主键 ID。
func (imp *tfstateImporter) WriteStaging(writeKit *kit.Kit, repositoryID, specID string,
	records []*tfstate.ConvertedState, cfg cc.IacSpecConfig) ([]string, error) {

	if len(records) == 0 {
		return nil, nil
	}

	maxItems := cfg.MaxBatchFiles
	if maxItems <= 0 || maxItems > constant.BatchOperationMaxLimit {
		maxItems = constant.BatchOperationMaxLimit
	}
	maxBytes := cfg.MaxBatchBytes
	if maxBytes <= 0 {
		maxBytes = constant.DefaultIacSpecMaxBatchBytes
	}

	emptyDeposed := types.JsonField("{}")
	stateIDs := make([]string, 0, len(records))
	idx := 0
	for idx < len(records) {
		if ctxErr := writeKit.Ctx.Err(); ctxErr != nil {
			return stateIDs, errf.Newf(errf.Aborted, "upload spec state write timed out or canceled: %v", ctxErr)
		}

		// 按条数上限与估算字节上限切分当前批次（单条超大时仍保证每批至少写入 1 条）。
		batchItems := make([]dataiac.IacStateCreateField, 0, maxItems)
		var batchBytes int64
		for idx < len(records) && len(batchItems) < maxItems {
			rec := records[idx]
			currentRaw, marshalErr := json.Marshal(rec.Current)
			if marshalErr != nil {
				return stateIDs, errf.NewFromErr(errf.Aborted, marshalErr)
			}
			itemBytes := int64(len(rec.BlockID) + len(currentRaw) + len(emptyDeposed))
			if len(batchItems) > 0 && batchBytes+itemBytes > maxBytes {
				break
			}
			batchItems = append(batchItems, dataiac.IacStateCreateField{
				RepositoryID:     repositoryID,
				BlockID:          rec.BlockID,
				Kind:             rec.Kind,
				Current:          types.JsonField(currentRaw),
				Deposed:          emptyDeposed,
				ImportFromSpecID: specID,
			})
			batchBytes += itemBytes
			idx++
		}

		createRes, err := imp.client.DataService().Global.IacState.BatchCreate(writeKit,
			&dataiac.IacStateBatchCreateReq{Items: batchItems})
		if err != nil {
			logs.Errorf("batch create staging iac states failed, err: %v, spec_id: %s, count: %d, rid: %s",
				err, specID, len(batchItems), writeKit.Rid)
			return stateIDs, err
		}
		if createRes == nil || len(createRes.IDs) != len(batchItems) {
			return stateIDs, errf.Newf(errf.Aborted,
				"batch create staging iac states id count mismatch, spec_id: %s", specID)
		}
		stateIDs = append(stateIDs, createRes.IDs...)
	}
	return stateIDs, nil
}

// Activate 复核仓库仍为空状态后，分批清空本次暂存状态行的 import_from_spec_id 完成转正；
// 任意批次失败时立即使用独立后台上下文回滚清理本次 stateIDs 并标记 Spec 失败，避免半生效残留。
func (imp *tfstateImporter) Activate(kt *kit.Kit, repositoryID, specID string, stateIDs []string) error {
	if len(stateIDs) == 0 {
		return nil
	}

	activeCount, err := imp.countActiveRepoStates(kt, repositoryID)
	if err != nil {
		return err
	}
	if activeCount > 0 {
		imp.rollbackFailedActivation(kt, specID, stateIDs)
		return errf.Newf(errf.Aborted,
			"repository %s became non-empty before tfstate activation, active count: %d", repositoryID, activeCount)
	}

	emptySpecID := ""
	for start := 0; start < len(stateIDs); start += constant.BatchOperationMaxLimit {
		end := start + constant.BatchOperationMaxLimit
		if end > len(stateIDs) {
			end = len(stateIDs)
		}

		items := make([]dataiac.IacStateUpdateField, 0, end-start)
		for _, id := range stateIDs[start:end] {
			items = append(items, dataiac.IacStateUpdateField{
				ID:               id,
				ImportFromSpecID: &emptySpecID,
			})
		}
		err := imp.client.DataService().Global.IacState.BatchUpdate(kt, &dataiac.IacStateBatchUpdateReq{
			Items: items,
		})
		if err != nil {
			logs.Errorf("activate staging iac states failed, err: %v, spec_id: %s, offset: %d, rid: %s",
				err, specID, start, kt.Rid)
			imp.rollbackFailedActivation(kt, specID, stateIDs)
			return err
		}
	}
	return nil
}

// rollbackFailedActivation 使用独立 10s 后台上下文回滚本次写入的全部 stateIDs（含已置空与暂存态行）并标记 Spec 失败。
func (imp *tfstateImporter) rollbackFailedActivation(kt *kit.Kit, specID string, stateIDs []string) {
	cleanupKit, cancelCleanup := newDetachedCleanupKit(kt)
	defer cancelCleanup()

	for start := 0; start < len(stateIDs); start += constant.BatchOperationMaxLimit {
		end := start + constant.BatchOperationMaxLimit
		if end > len(stateIDs) {
			end = len(stateIDs)
		}
		err := imp.client.DataService().Global.IacState.BatchDelete(cleanupKit, &dataiac.IacStateBatchDeleteReq{
			Filter: tools.ContainersExpression("id", stateIDs[start:end]),
		})
		if err != nil {
			logs.Warnf("rollback iac states during failed activation failed, spec_id: %s, count: %d, err: %v, rid: %s",
				specID, end-start, err, cleanupKit.Rid)
		}
	}

	imp.cleaner.MarkFailedAndClean(cleanupKit, specID)
}
