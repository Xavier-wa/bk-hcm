### 描述

- 该接口提供版本：v9.9.9+。
- 该接口所需权限：业务访问权限（`biz_access`）。
- 该接口功能描述：向指定 IaC 仓库上传不可变 Spec 新版本。同时支持 `multipart/form-data`（`.zip`/`.tar.gz` 压缩包）与 `application/json`（`modules` 源码映射）两种上传模式，自动执行安全路径过滤、HCL 静态预检与目录树分批落库。

### URL

POST /api/v1/iac/bizs/{bk_biz_id}/repository/{repository_id}/spec/upload

### 路径参数

| 参数名称 | 参数类型 | 必选 | 描述 |
| --- | --- | --- | --- |
| bk_biz_id | int64 | 是 | 业务 ID（须大于 0） |
| repository_id | string | 是 | 仓库 ID |

### 输入参数

#### 模式一：`application/json`

| 参数名称 | 参数类型 | 必选 | 描述 |
| --- | --- | --- | --- |
| version | string | 是 | 版本号，长度 1–64 字符，仅允许 `[A-Za-z0-9._-]` |
| memo | string | 否 | 版本备注，长度不超过 255 字符 |
| modules | object | 是 | 模块源码映射，key 为目录（如 `"."`、`"./modules/net"`），value 为文件名到 `.tf` 源码的映射 |

#### 模式二：`multipart/form-data`

| 参数名称 | 参数类型 | 必选 | 描述 |
| --- | --- | --- | --- |
| version | string | 是 | 版本号，长度 1–64 字符，仅允许 `[A-Za-z0-9._-]` |
| memo | string | 否 | 版本备注，长度不超过 255 字符 |
| file | file | 是 | `.zip` 或 `.tar.gz`/`.tgz` 压缩包文件 |

### 调用示例

```json
{
  "version": "v1.0.0",
  "memo": "首次发布",
  "modules": {
    ".": {
      "main.tf": "provider \"tencentcloud\" {\n  plugin_instance_id = \"tc-1\"\n}\n"
    }
  }
}
```

### 响应示例

```json
{
  "code": 0,
  "message": "",
  "data": {
    "spec_id": "00000001",
    "repository_id": "00000001",
    "version": "v1.0.0",
    "latest_version": "v1.0.0",
    "status": "uploaded",
    "imported_state_count": 0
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
| spec_id | string | 新上传的 Spec 版本 ID |
| repository_id | string | 仓库 ID |
| version | string | 本次上传的版本号 |
| latest_version | string | 仓库当前最新生效版本号 |
| status | string | 版本状态（成功为 `uploaded`） |
| imported_state_count | int | 初始导入状态条数 |
