### 描述

- 该接口提供版本：v9.9.9+。
- 该接口所需权限：业务访问权限（`biz_access`）。
- 该接口功能描述：按目录层级（`level`）与可选节点 ID（`node_ids`）投影查询已生效 Spec 版本的目录树节点元数据。查询自动跳过 `content` 大字段，结果统一按目录在前、文件在后、名称升序排列。

### URL

POST /api/v1/iac/bizs/{bk_biz_id}/spec/{spec_id}/nodes/list

### 路径参数

| 参数名称 | 参数类型 | 必选 | 描述 |
| --- | --- | --- | --- |
| bk_biz_id | int64 | 是 | 业务 ID（须大于 0） |
| spec_id | string | 是 | 已生效的 Spec 版本 ID |

### 输入参数

| 参数名称 | 参数类型 | 必选 | 描述 |
| --- | --- | --- | --- |
| level | int | 是 | 目录层级（根目录为 `0`，须 `>= 0`） |
| node_ids | array | 否 | 可选点查节点 ID 列表（最多 100 个）；不传或为空时返回该层全部节点 |

### 调用示例

```json
{
  "level": 0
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
        "id": "00000010",
        "parent_id": "",
        "level": 0,
        "node_type": "dir",
        "node_name": ".",
        "children_node_ids": ["00000011", "00000012"],
        "file_size": 0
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

#### data.details[]

| 参数名称 | 参数类型 | 描述 |
| --- | --- | --- |
| id | string | 节点主键 ID |
| parent_id | string | 父目录节点 ID（根目录为空） |
| level | int | 目录层级 |
| node_type | string | 节点类型（`dir` 或 `file`） |
| node_name | string | 目录名或文件名 |
| children_node_ids | array | 直接子节点 ID 列表（仅目录节点返回） |
| file_size | int64 | 文件字节数（目录为 0） |
