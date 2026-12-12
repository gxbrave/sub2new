# sub2new

`sub2new` 是一个纯 Go 的兼容转换层：给只认识 New API 的客户端提供一个 New API 形状的入口，后端连接已有的 [Sub2API](https://github.com/Wei-Shaw/sub2api)，把用户认证、用户资料、分组、模型、渠道和供应商查询转换为 Sub2API 能处理的请求。

在客户端中填写转换层地址和用户自己的 **Sub2API API Key**。分组、供应商、渠道和模型查询统一显示为 `Others`，模型范围由这枚 Key 实际绑定的分组决定。代理不需要配置共享 token，也不存储或修改用户 Key。

账户登录等面板接口仍可转发给 Sub2API，使用的是用户 JWT；JWT 与调用模型使用的 API Key 属于两种凭据。下面的分组和模型查询需要使用 API Key。

## 已覆盖的首版接口

- `POST /api/user/login`、`POST /api/user/login/2fa`、`POST /api/user/auth/refresh`、`POST /api/user/auth/logout`
- `GET /api/user/self`、`/api/user/groups`、`/api/user/self/groups`、`/api/user/models`
- `GET /api/models`、`/api/models/`、`/api/channel/models`、`/api/channel/models_enabled`
- `GET /api/channel/`、`/api/group/`、`/api/vendors/` 的基础查询转换
- `GET /v1/models`、`/models` 返回当前 Key 的模型列表，模型 `owned_by` 统一为 `Others`
- 其余 `/v1/*`、`/v1beta/*` 和 `/backend-api/*` 请求透传
- `GET /health`

Sub2API 没有与 New API 完全相同的渠道余额刷新语义，`/api/channel/update_balance` 会经过后端管理员鉴权后返回兼容成功响应；实际供应商账号和余额由 Sub2API 自己管理。

### 分组和模型

`Others` 是当前 API Key 所绑定分组的显示别名。所有查询均通过请求中的 API Key 访问 Sub2API 的 `GET /v1/models`，不依赖模型广场、可用渠道展示或管理员权限。

| 客户端接口 | 返回内容 |
| --- | --- |
| `/api/user/groups`、`/api/user/self/groups` | 仅 `Others`，格式为 `{"Others":{"ratio":1,"desc":"Others"}}` |
| `/api/group/` | `["Others"]` |
| `/api/user/models?group=Others` | 当前 Key 的模型 ID 数组 |
| `/api/models` | `{"Others":["模型 ID", ...]}` |
| `/api/models/`、`/api/models/search` | 当前 Key 的模型元数据，供应商 ID 为 `1`、分组为 `Others` |
| `/v1/models`、`/models`、`/api/channel/models` | 当前 Key 的模型对象列表，`owned_by` 为 `Others` |
| `/api/channel/models_enabled` | 当前 Key 的模型 ID 数组 |
| `/api/vendors/` | 仅一个供应商 `Others`（ID `1`） |
| `/api/channel/` | 仅一个渠道 `Others`，包含当前 Key 的模型 |

省略 `group` 与指定 `group=Others` 返回相同的模型范围；指定其他分组（包括 `auto`）返回空模型列表。展示的 `ratio:1` 是兼容字段，实际计费倍率仍由 Sub2API 决定。列表按每次请求独立获取，不在用户间共享缓存；后端鉴权失败会保留失败结果。

例如，Key A 绑定的分组只有 `gpt-a`，Key B 绑定的分组只有 `claude-b`：两者看到的分组名都为 `Others`，模型分别为 `["gpt-a"]` 和 `["claude-b"]`。

聊天等实际调用继续携带原 API Key，由 Sub2API 按这枚 Key 的真实分组调度。转换层不会修改 Key 的分组或创建额外 Key。

```bash
curl http://127.0.0.1:8080/api/user/groups \
  -H "Authorization: Bearer $SUB2API_API_KEY"
curl 'http://127.0.0.1:8080/api/user/models?group=Others' \
  -H "Authorization: Bearer $SUB2API_API_KEY"
```

## Docker 部署

```bash
cp .env.example .env
# 修改 .env 中的 SUB2API_URL
docker compose up -d --build
curl http://127.0.0.1:8080/health
```

上面的镜像默认按 Linux `amd64` 构建。也可以直接编译二进制：

```bash
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o sub2new ./cmd/sub2new
SUB2API_URL=http://127.0.0.1:8080 ./sub2new
```

## 配置

| 变量 | 必填 | 默认值 | 说明 |
| --- | --- | --- | --- |
| `SUB2API_URL` | 是 | 无 | 已部署 Sub2API 的地址 |
| `SUB2NEW_LISTEN_ADDR` | 否 | `:8080` | 监听地址 |
| `SUB2NEW_REQUEST_TIMEOUT` | 否 | `60s` | 单次后端请求超时 |
| `SUB2NEW_MAX_BODY_BYTES` | 否 | `33554432` | 转换接口请求/响应体上限 |

## 设计边界

New API 的账户密码登录通常使用用户名，而 Sub2API 登录接口使用邮箱；首版把 New API 的 `username` 映射为 Sub2API 的 `email`。登录返回的 JWT 用于面板接口，不能代替分组和模型查询所需的 API Key。管理 API 的写操作和 New API 专有的 access token、支付、插件等接口仍需按实际客户端请求逐步增加映射。

请在已获授权的内部部署和合法服务条款范围内使用，并为转换端点配置 HTTPS、访问日志脱敏和入口限流。

## 参考

- [New API API 参考](https://docs.newapi.ai/zh/docs/api)
- [Sub2API](https://github.com/Wei-Shaw/sub2api/)
