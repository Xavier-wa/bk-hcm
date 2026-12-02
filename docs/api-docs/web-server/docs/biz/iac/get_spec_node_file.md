### 描述

- 该接口提供版本：v9.9.9+。
- 该接口所需权限：业务访问权限（`biz_access`）。
- 该接口功能描述：按节点主键点查已生效 Spec 版本中单个 `.tf` 文件节点的完整正文与文件大小。若节点不存在、归属其他 Spec 版本或节点类型为目录（`dir`），统一返回 `RecordNotFound`（`2000003`）。

### URL

GET /api/v1/iac/bizs/{bk_biz_id}/spec/{spec_id}/node/{id}

### 路径参数

| 参数名称 | 参数类型 | 必选 | 描述 |
| --- | --- | --- | --- |
| bk_biz_id | int64 | 是 | 业务 ID（须大于 0） |
| spec_id | string | 是 | 已生效的 Spec 版本 ID |
| id | string | 是 | 文件节点主键 ID |

### 响应示例

```json
{
  "code": 0,
  "message": "",
  "data": {
    "spec_id": "00000001",
    "id": "00000012",
    "parent_id": "00000010",
    "level": 1,
    "node_type": "file",
    "node_name": "main.tf",
    "file_size": 68,
    "content": "provider \"tencentcloud\" {\n  plugin_instance_id = \"tc-1\"\n}\n"
  }
}
```

### 响应参数说明

| 参数名称 | 参数类型 | 描述 |
| --- | --- | --- |
| code | int32 | 状态码，0 表示成功 |
| message | string | 错误信息 |
| data | object | 文件节点详情 |

#### data

| 参数名称 | 参数类型 | 描述 |
| --- | --- | --- |
| spec_id | string | 所属 Spec 版本 ID |
| id | string | 文件节点主键 ID |
| parent_id | string | 父目录节点 ID |
| level | int | 目录层级 |
| node_type | string | 节点类型（固定为 `file`） |
| node_name | string | 文件名 |
| file_size | int64 | 文件字节数 |
| content | string | `.tf` 文件完整源码内容 |
