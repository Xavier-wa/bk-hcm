### 描述

- 该接口提供版本：v9.9.9+。
- 该接口所需权限：业务访问权限。
- 该接口功能描述：删除指定业务下的 IaC 仓库。

### URL

DELETE /api/v1/iac/bizs/{bk_biz_id}/repository/{repository_id}

### 路径参数

| 参数名称 | 参数类型 | 必选 | 描述 |
| --- | --- | --- | --- |
| bk_biz_id | int64 | 是 | 业务 ID（须大于 0） |
| repository_id | string | 是 | 仓库 ID |

**注意：**
- 仓库存在已生效受管资源状态，或存在未超期的 `uploading` 版本时，不允许删除。

### 响应示例

```json
{
  "code": 0,
  "message": "",
  "data": null
}
```

### 响应参数说明

| 参数名称 | 参数类型 | 描述 |
| --- | --- | --- |
| code | int32 | 状态码，0 表示成功 |
| message | string | 错误信息 |
| data | null | 无返回载荷 |
