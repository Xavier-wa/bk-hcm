# 执行 IaC Spec 版本

- API: POST /api/v1/iac/bizs/{bk_biz_id}/repository/{repository_id}/spec/execute
- API名称: execute_spec
- 功能说明：
  - 中文：基于仓库内已上传生效（`status=uploaded`）的指定版本 Spec 还原源码并触发执行编排
  - English：Restore source modules from an uploaded IaC Spec version and trigger execution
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
| version | string | 是 | 已上传生效（`status=uploaded`）的 Spec 版本号，最长 64 字符 |
| vars | object | 否 | 执行时传入的根模块输入变量映射（`map[string]any`） |

### 请求示例

```json
{
  "version": "v1.0.0",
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
| data.run_id | string | 触发生成的执行流 ID（当前 Plan 编排接入前返回明确错误且不回写 `last_run_id` 与 `last_exec_version`） |

### 响应示例

```json
{
  "code": 0,
  "message": "ok",
  "data": {
    "run_id": "run-123456"
  }
}
```
