# sub2new

`sub2new` 是一个纯 Go 的兼容转换层：给只认识 New API 的客户端提供一个 New API 形状的入口，后端连接已有的 [Sub2API](https://github.com/Wei-Shaw/sub2api)，把用户认证、用户资料、分组、模型、渠道和供应商查询转换为 Sub2API 能处理的请求。

项目的鉴权按用户隔离。代理不配置共享的 Sub2API token：用户通过 `/api/user/login` 登录时，凭据转发给 Sub2API；Sub2API 返回的用户 access token 再由客户端携带到后续请求，代理逐请求转发。因此不同用户不会被合并成一个后端身份。

## 已覆盖的首版接口

- `POST /api/user/login`、`POST /api/user/login/2fa`、`POST /api/user/auth/refresh`、`POST /api/user/auth/logout`
- `GET /api/user/self`、`/api/user/groups`、`/api/user/self/groups`、`/api/user/models`
- `GET /api/models`、`/api/models/`、`/api/channel/models`、`/api/channel/models_enabled`
- `GET /api/channel/`、`/api/group/`、`/api/vendors/` 的基础查询转换
- `/v1/*`、`/v1beta/*` 和 `/backend-api/*` 透明透传，支持流式响应
- `GET /health`

Sub2API 没有与 New API 完全相同的渠道余额刷新语义，`/api/channel/update_balance` 会经过后端管理员鉴权后返回兼容成功响应；实际供应商账号和余额由 Sub2API 自己管理。

模型广场和可用渠道接口受 Sub2API 自身的功能开关控制；如果对应接口返回空列表，请在 Sub2API 管理端启用模型广场或可用渠道展示。

### 分组和模型

`/api/user/groups` 使用用户自己的 JWT 获取可见分组；`/api/user/models?group=名称` 使用模型广场数据筛选该分组的模型，省略 `group` 时返回所有可见分组的模型并集。

`/v1/models` 和聊天请求携带的是 Sub2API API Key。Sub2API API Key 固定绑定一个分组，因此这一类请求只能看到和使用该 Key 对应分组的模型。代理不会把多个分组合并成一枚 Key，也不会把一个分组名伪装成另一个分组。要兼容 New API 的 `auto` 多分组路由，需要后续增加虚拟 Key、分组到多枚 Sub2API Key 的映射，以及按模型选择和失败重试逻辑。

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

New API 的账户密码登录通常使用用户名，而 Sub2API 登录接口使用邮箱；首版把 New API 的 `username` 映射为 Sub2API 的 `email`。登录成功后客户端必须使用返回的 Sub2API Bearer token。管理 API 的写操作和 New API 专有的 access token、支付、插件等接口仍需按实际客户端请求逐步增加映射。

请在已获授权的内部部署和合法服务条款范围内使用，并为转换端点配置 HTTPS、访问日志脱敏和入口限流。

## 参考

- [New API API 参考](https://docs.newapi.ai/zh/docs/api)
- [Sub2API](https://github.com/Wei-Shaw/sub2api/)
