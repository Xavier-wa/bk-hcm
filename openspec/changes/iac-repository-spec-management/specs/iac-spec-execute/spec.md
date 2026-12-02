# Spec Delta

## Purpose

对已上传的 Spec 版本提供执行入口：还原目录树并调用现有 HCL 解析器。DAG 编排提交尚未实现，调用处保留 TODO。

## ADDED Requirements

### Requirement: 按已上传版本触发 ExecuteSpec
系统 SHALL 通过 `POST /api/v1/iac/bizs/{bk_biz_id}/repository/{repository_id}/spec/execute` 触发执行。请求体 MUST 包含 `version`，MAY 包含 `vars`。系统 MUST 校验业务权限与仓库归属，且目标版本 `status` 为 `uploaded`。系统 MUST 分页读取该版本全部节点，从 `level=0` 沿 `children_node_ids` 还原 `Modules`，把 `vars` 放入 `ParseReq` 后调用 `iacparser.Parse`。没有 `default` 且未传入的变量 MUST 返回错误。

#### Scenario: 已上传版本还原目录树并完成 Parse
- **WHEN** 目标版本 `status="uploaded"`，请求传入该版本所需的 `vars`
- **THEN** 系统还原出与上传时一致的模块目录，`iacparser.Parse` 返回按依赖排好序的 `Blocks`

#### Scenario: 未生效版本或缺少必填变量被拒绝
- **WHEN** 目标版本不是 `uploaded`，或根模块存在无 `default` 的 `variable` 且请求未提供对应 `vars`
- **THEN** 系统返回参数错误，不写 `last_run_id` 与 `last_exec_version`

### Requirement: DAG 编排提交保留 TODO
系统在 `iacparser.Parse` 成功之后 MUST 把 `ParseResult` 交给 DAG 编排并取得 `run_id`。编排模块、`iac_run` 创建和 Plan Flow 提交当前不存在，该调用点 MUST 保留 TODO，并返回明确错误。在取得 `run_id` 之前，系统 MUST NOT 更新 `iac_spec.last_run_id` 或 `iac_repository.last_exec_version`。

#### Scenario: 编排未实现时不回写执行版本
- **WHEN** `Parse` 已经成功，DAG 编排提交仍是 TODO
- **THEN** 接口返回错误，`last_run_id` 与 `last_exec_version` 保持原值
