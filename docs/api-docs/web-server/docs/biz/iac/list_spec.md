### 描述

- 该接口提供版本：v9.9.9+。
- 该接口所需权限：业务访问权限（`biz_access`）。
- 该接口功能描述：分页查询指定仓库下的 IaC Spec 版本元数据列表。当未显式指定 `status` 过滤条件时，默认仅返回 `status="uploaded"` 的已生效版本。

### URL

POST /api/v1/iac/bizs/{bk_biz_id}/repository/{repository_id}/specs/list

### 路径参数

| 参数名称 | 参数类型 | 必选 | 描述 |
| --- | --- | --- | --- |
| bk_biz_id | int64 | 是 | 业务 ID（须大于 0） |
| repository_id | string | 是 | 仓库 ID |

### 输入参数

| 参数名称 | 参数类型 | 必选 | 描述 |
| --- | --- | --- | --- |
| filter | object | 否 | 过滤条件表达式 |
| page | object | 是 | 分页参数（`count`、`start`、`limit`、`sort`、`order`） |

### 调用示例

```json
{
  "page": {
    "count": false,
    "start": 0,
    "limit": 20
  }
}
```

### 响应示例

```json
{
  "code": 0,
  "message": "",
  "data": {
    "details": [
      {
        "id": "00000001",
        "bk_biz_id": 213,
        "repository_id": "00000001",
        "version": "v1.0.0",
        "status": "uploaded",
        "last_run_id": "",
        "memo": "首次发布",
        "creator": "admin",
        "reviser": "admin",
        "created_at": "2026-11-30T10:00:00Z",
        "updated_at": "2026-11-30T10:00:00Z"
      }
    ]
  }
}
```

### 响应参数说明

| 参数名称 | 参数类型 | 描述 |
| --- | --- | --- |
| code | int32 | 状态码，0 表示成功 |
| message | string | 错误信息 |
| data | object | 响应数据 |

#### data

| 参数名称 | 参数类型 | 描述 |
| --- | --- | --- |
| count | uint64 | 总数（`page.count=true` 时返回） |
| details | array | Spec 版本元数据列表（`page.count=false` 时返回） |
