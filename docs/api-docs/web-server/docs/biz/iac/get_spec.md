### 描述

- 该接口提供版本：v9.9.9+。
- 该接口所需权限：业务访问权限（`biz_access`）。
- 该接口功能描述：单行查询指定 Spec 版本的元数据详情（不扫描节点表），强制校验业务归属。

### URL

GET /api/v1/iac/bizs/{bk_biz_id}/spec/{spec_id}

### 路径参数

| 参数名称 | 参数类型 | 必选 | 描述 |
| --- | --- | --- | --- |
| bk_biz_id | int64 | 是 | 业务 ID（须大于 0） |
| spec_id | string | 是 | Spec 版本 ID |

### 响应示例

```json
{
  "code": 0,
  "message": "",
  "data": {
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
}
```

### 响应参数说明

| 参数名称 | 参数类型 | 描述 |
| --- | --- | --- |
| code | int32 | 状态码，0 表示成功 |
| message | string | 错误信息 |
| data | object | Spec 版本元数据对象 |
