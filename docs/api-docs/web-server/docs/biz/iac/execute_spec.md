# 执行 IaC Spec 版本

- API: POST /api/v1/iac/bizs/{bk_biz_id}/repository/{repository_id}/spec/execute
- API名称: execute_spec
- 功能说明：
  - 中文：按指定版本触发 IaC Spec 执行
  - English：Execute an IaC Spec version
- 权限要求：业务下 IaC 操作权限
- 版本支持：v9.9.9+

## 请求参数

### Path 参数

| 字段 | 类型 | 必选 | 描述 |
|---|---|---|---|
| bk_biz_id | int64 | 是 | 业务 ID |
| repository_id | string | 是 | IaC 仓库 ID |

### Body 参数

| 字段 | 类型 | 必选 | 描述 |
|---|---|---|---|
| version | string | 是 | Spec 版本号，最长 64 字符，仅允许 `[A-Za-z0-9._-]` |
| mode | string | 否 | 执行模式，可选值 `plan_only` / `plan_and_apply`，默认 `plan_and_apply` |
| vars | object | 否 | 执行时传入的根模块输入变量 |

**注意：**
- 仅 `status=uploaded` 的版本可以执行。
- 若目标仓库存在未结束（非终态）的 `iac_run`，本次执行将被拒绝。

### 请求示例

```json
{
  "version": "v1.0.0",
  "mode": "plan_and_apply",
  "vars": {
    "vpc_name": "prod-vpc",
    "cidr_block": "10.0.0.0/16"
  }
}
```

## 响应参数

| 字段 | 类型 | 描述 |
|---|---|---|
| code | int | 状态码，`0` 表示成功 |
| message | string | 错误信息 |
| data | object | 响应数据 |
| data.run_id | string | 触发生成的执行记录 ID |
| data.phase | string | 当前执行阶段（如 `plan_running`、`plan_building`） |
| data.repository_id | string | IaC 仓库 ID |
| data.spec_id | string | Spec 版本 ID |
| data.version | string | Spec 版本号 |
| data.plan_task_mgmt_id | string | Plan 阶段任务管理 ID（空 Plan 图时省略） |
| data.plan_flow_id | string | Plan 阶段异步任务流 ID（空 Plan 图时省略） |

### 响应示例

```json
{
  "code": 0,
  "message": "ok",
  "data": {
    "run_id": "run-123456",
    "phase": "plan_running",
    "repository_id": "repo-1",
    "spec_id": "spec-1",
    "version": "v1.0.0",
    "plan_task_mgmt_id": "tm-123456",
    "plan_flow_id": "flow-123456"
  }
}
```
