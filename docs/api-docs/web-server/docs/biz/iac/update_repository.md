### 描述

- 该接口提供版本：v9.9.9+。
- 该接口所需权限：业务访问权限（`biz_access`）。
- 该接口功能描述：更新指定业务下 IaC 仓库的名称或备注。`name` 与 `memo` 至少传入一项；`memo` 未传不改，传空字符串 `""` 时清空备注。不允许跨业务修改。

### URL

PATCH /api/v1/iac/bizs/{bk_biz_id}/repository/{repository_id}

### 路径参数

| 参数名称 | 参数类型 | 必选 | 描述 |
| --- | --- | --- | --- |
| bk_biz_id | int64 | 是 | 业务 ID（须大于 0） |
| repository_id | string | 是 | 仓库 ID |

### 输入参数

| 参数名称 | 参数类型 | 必选 | 描述 |
| --- | --- | --- | --- |
| name | string | 否 | 新仓库名称，传入时长度须为 1–128 字符 |
| memo | string | 否 | 新仓库备注，未传不改，传空串清空，长度不超过 255 字符 |

### 调用示例

```json
{
  "memo": ""
}
```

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
