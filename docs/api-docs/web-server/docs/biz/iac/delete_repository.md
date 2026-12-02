### 描述

- 该接口提供版本：v9.9.9+。
- 该接口所需权限：业务访问权限（`biz_access`）。
- 该接口功能描述：安全删除指定业务下的 IaC 仓库。删除前强制校验仓库不存在已生效受管资源状态，且不存在未超期的 `uploading` 版本；校验通过后依次分批清理关联节点、版本记录并删除仓库主记录。

### URL

DELETE /api/v1/iac/bizs/{bk_biz_id}/repository/{repository_id}

### 路径参数

| 参数名称 | 参数类型 | 必选 | 描述 |
| --- | --- | --- | --- |
| bk_biz_id | int64 | 是 | 业务 ID（须大于 0） |
| repository_id | string | 是 | 仓库 ID |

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
