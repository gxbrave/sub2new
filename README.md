# sub2new

`sub2new` 是一个纯 Go 的兼容转换层：给只认识 New API 的客户端提供一个 New API 形状的入口，后端连接已有的 [Sub2API](https://github.com/Wei-Shaw/sub2api)，把用户认证、用户资料、分组、模型、渠道和供应商查询转换为 Sub2API 能处理的请求。

在客户端中填写转换层地址和用户自己的 **Sub2API API Key**。分组、供应商、渠道和模型查询统一显示为 `Others`，模型范围由这枚 Key 实际绑定的分组决定。代理不需要配置共享 token，也不存储或修改用户 Key。

普通用户只需要“调用地址 + API Key”，无需登录、JWT 或管理员 token。部署方仅需配置 `SUB2API_URL`，每次请求均使用客户端自己的 Key 查询和调用。

## 已覆盖的首版接口

- `GET /api/user/self`、`/api/user/groups`、`/api/user/self/groups`、`/api/user/models`
- `GET /api/models`、`/api/models/`、`/api/channel/models`、`/api/channel/models_enabled`
- `GET /api/channel/`、`/api/group/`、`/api/vendors/` 的基础查询转换
- `GET /v1/models`、`/models` 返回当前 Key 的模型列表，模型 `owned_by` 统一为 `Others`
- `GET /api/usage/token/`、`/api/user/token/status`、`/dashboard/billing/subscription`、`/dashboard/billing/usage` 提供余额和已用额度兼容格式
- `GET /api/channel/update_balance/1` 查询当前 Key 的余额
- 浏览器和 WebView 可以携带 API Key 跨域读取上述兼容查询和 `/api/status`，sub2new 在本地处理对应的 GET 预检
- 未命中兼容规则的路径、方法和 OPTIONS 请求均透传到 Sub2API，包括原生 `/api/v1/*` 面板、网页资源和上传请求
- SSE 即时转发、WebSocket 升级和双向通信
- `GET /health`、`/api/status`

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

Codex 的 `/models`、`/v1/models` 请求携带非空 `client_version` 或 `format=codex` 时，路径、查询参数和模型 manifest 原样透传；`/backend-api/*` 同样直通。普通模型列表请求继续转换为 `Others`。

```bash
curl http://127.0.0.1:8080/api/user/groups \
  -H "Authorization: Bearer $SUB2API_API_KEY"
curl 'http://127.0.0.1:8080/api/user/models?group=Others' \
  -H "Authorization: Bearer $SUB2API_API_KEY"
```

### Gemini 生图

当模型名含有 `image` 或 `banana`（忽略大小写）时，sub2new 会在发送请求前移除 `generationConfig` 或 `generation_config` 中的 `temperature` 和 `topP`（含 `top_p`、`topp` 写法）。例如 `vendor-Image-v2`、`NanoBanana-Pro` 都会匹配。尺寸、提示词、原图、参考图和其他参数保持不变。无需维护模型名单，插件和 NGINX 无需额外配置。

此规则适用于 `POST /v1beta/models/{模型}:generateContent` 和 `:streamGenerateContent`，也支持 `/v1/models/` 与 `/antigravity/v1beta/models/` 前缀。只检查路径中的模型名。聊天、批处理和其他模型的请求保持原样。响应继续由反向代理转发，支持 SSE，不会因参数报错自动重试。

匹配的未压缩 JSON 请求受 `SUB2NEW_MAX_BODY_BYTES` 限制（默认 32 MiB，含 Base64 数据）。如上传多张大图时遇到 413，可根据可用内存和并发量调高该值。压缩请求原样透传。

### 余额查询

余额接口统一使用同一枚 API Key 请求 Sub2API 的 `GET /v1/usage`，无需 JWT。New API 的余额额度按 `1 USD = 500000 quota` 转换，`/api/status` 返回对应的 `quota_per_unit`。

| 客户端接口 | 返回内容 |
| --- | --- |
| `/api/usage/token/` | `data.total_available` 为剩余额度，已知时同时返回 `total_used`、`total_granted`；`code` 为布尔值 |
| `/api/user/self` | 当前 Key 可查询的 `quota`、`group:Others`，已知时提供 `used_quota` 和 `request_count` |
| `/api/user/token/status` | `credit_summary` 格式的额度，过期时间为毫秒 |
| `/dashboard/billing/subscription`、`/v1/dashboard/billing/subscription` | USD 格式的额度上限与有效期 |
| `/dashboard/billing/usage`、`/v1/dashboard/billing/usage` | 已用金额（美分）；与上限接口组合可计算剩余额度 |
| `/api/channel/update_balance`、`/api/channel/update_balance/1` | 当前 Key 的余额（USD） |

优先采用 Sub2API 返回的 `remaining`，缺失时使用 Key 总额度、钱包余额或最紧的周期额度。`balance_source` 用于区分钱包（`wallet`）、Key 总额度（`key_quota`）、订阅（`subscription`）和周期额度（`rate_limit`）；周期额度代表当前窗口剩余可用额。

余额摘要中的已用金额来自 Key 配额或 `usage.total.actual_cost`。后端未提供已用信息时省略对应字段，旧版 billing 接口会报告缺失；后端未提供有限余额或返回不限额订阅时会明确报错。所有查询按请求隔离，鉴权和限流错误会保留。

```bash
curl http://127.0.0.1:8080/api/usage/token/ \
  -H "Authorization: Bearer $SUB2API_API_KEY"
```

## Docker 部署

在 Linux amd64 服务器的任意空目录中，将下面内容保存为 `docker-compose.yml`。使用预构建镜像即可部署。

```yaml
services:
  sub2new:
    image: ghcr.io/gxbrave/sub2new:latest
    platform: linux/amd64
    restart: unless-stopped
    ports:
      - "${SUB2NEW_PORT:-8080}:${SUB2NEW_PORT:-8080}"
    environment:
      SUB2API_URL: "${SUB2API_URL:?set the existing Sub2API base URL}"
      SUB2NEW_LISTEN_ADDR: ":${SUB2NEW_PORT:-8080}"
      SUB2NEW_REQUEST_TIMEOUT: "${SUB2NEW_REQUEST_TIMEOUT:-60s}"
      SUB2NEW_MAX_BODY_BYTES: "${SUB2NEW_MAX_BODY_BYTES:-33554432}"
```

在同一目录创建 `.env`，设置入口端口和后端地址。例如，入口使用 `8081` 端口：

```dotenv
SUB2NEW_PORT=8081
SUB2API_URL=https://你的-sub2api-域名
```

`SUB2NEW_PORT` 同时控制宿主机映射端口与容器内服务监听端口。`SUB2API_URL` 填写容器可以访问的 Sub2API 域名或 IP，不包含 `/v1`；容器中的 `127.0.0.1` 指向 sub2new 容器自身。

启动并检查：

```bash
docker compose pull
docker compose up -d
docker compose logs --tail=50 sub2new
curl http://127.0.0.1:8081/health
```

健康检查应返回 `{"status":"ok"}`。如果更改了 `SUB2NEW_PORT`，同步修改检查命令中的端口。客户端调用地址填写 `http://服务器IP:8081`，API Key 使用用户自己的 Sub2API Key；要求填写 OpenAI Base URL 的客户端使用 `http://服务器IP:8081/v1`。

修改 `.env` 后执行 `docker compose up -d` 应用配置。更新镜像时执行：

```bash
docker compose pull
docker compose up -d
```

`latest` 指向最新发布版本，也可以将镜像标签固定为 `ghcr.io/gxbrave/sub2new:0.1.4`。发布文件和版本说明见 [Releases](https://github.com/gxbrave/sub2new/releases)。

### 浏览器与 Photoshop 插件

在 Photoshop 插件的 Others 设置中填写站点根地址（例如 `https://new-api.example.com`）和自己的 API Key。插件会自行追加 `/v1/models`，地址末尾无需填写 `/v1`。如果面板只显示部分模型，请检查插件自身的图像模型筛选条件。

从 v0.1.2 起，只要前置代理将 OPTIONS 和 GET 请求转发给 sub2new，就无需单独配置 NGINX 跨域规则。对于模型、分组、渠道、供应商、余额和状态兼容查询，sub2new 直接为 GET 预检返回 204，允许 `Authorization`、`X-Api-Key`、`X-Goog-Api-Key` 和 `Content-Type`。实际响应（含鉴权错误）允许任意来源读取，包括 WebView 的 `Origin: null`，不启用跨域 Cookie 凭据。模型和余额查询仍由 Sub2API 校验 Key。

普通 OPTIONS、登录、原生 Codex 模型发现以及 Gemini 生图请求保留后端的跨域策略。

### NGINX 与客户端 IP

新域名可以将整个 `location /` 反代到 sub2new。兼容规则命中时转换，其余 HTTP 请求使用完整反向代理转发，保留原始路径（含转义字符）、查询参数、请求体、Host、认证头、Cookie、响应状态、重定向、响应体和 Trailer；HTTP 逐跳头按协议处理，WebSocket 的 Upgrade 会正确转发。`GET /health` 是 sub2new 自身的健康检查。

完整 NGINX 示例见 [deploy/nginx.conf](deploy/nginx.conf)。下面的 `map` 放在 `http` 中，`location` 放在新域名现有的 `server` 中：

```nginx
map $http_upgrade $sub2new_connection_upgrade {
    default upgrade;
    '' close;
}

# Inside the server for the new domain:
location / {
    proxy_pass http://127.0.0.1:8081;
    proxy_http_version 1.1;
    proxy_set_header Host $http_host;
    proxy_set_header Authorization $http_authorization;
    proxy_set_header X-Real-IP $remote_addr;
    proxy_set_header X-Forwarded-For $remote_addr;
    proxy_set_header X-Forwarded-Host $http_host;
    proxy_set_header X-Forwarded-Proto $scheme;
    proxy_set_header X-Forwarded-Port $server_port;
    proxy_set_header Upgrade $http_upgrade;
    proxy_set_header Connection $sub2new_connection_upgrade;
    proxy_buffering off;
    proxy_request_buffering off;
    proxy_cache off;
    proxy_read_timeout 3600s;
    proxy_send_timeout 3600s;
}
```

sub2new 保留 NGINX 传入的 `X-Real-IP`、`X-Forwarded-Proto`、`X-Forwarded-Host`、`X-Forwarded-Port`、`Forwarded` 和自定义头；已有 `X-Forwarded-For` 链保留，并追加直接连接 sub2new 的代理 IP（不带端口）。没有转发头时，根据连接来源、Host 和 TLS 补充基础信息。该行为同时适用于兼容查询和直接透传，无需在 sub2new 配置可信代理列表。

Sub2API 最终如何识别客户端 IP，取决于它自身的配置。如果它已经读取 `X-Real-IP` 等转发头，通常无需修改；如果启用了可信代理限制，需将 sub2new 的实际来源地址纳入信任范围，并使 `X-Forwarded-For` 中的代理链与其可信代理配置一致。后端 TCP 连接来源是 sub2new，原始客户端 IP 通过转发头提供。

示例中的 NGINX 作为公网入口，用 `$remote_addr` 重建客户端 IP 头。如果 NGINX 前还有 CDN 或其他代理，先用 NGINX 的 `real_ip` 配置解析它们提供的真实客户端地址。使用 Docker 时，`proxy_pass` 和 `SUB2API_URL` 均填写各容器实际可访问的地址。

### 二进制部署

从 Release 下载已编译的 Linux amd64 二进制：

```bash
curl -fL https://github.com/gxbrave/sub2new/releases/latest/download/sub2new-linux-amd64.tar.gz -o sub2new-linux-amd64.tar.gz
tar -xzf sub2new-linux-amd64.tar.gz
SUB2API_URL=http://127.0.0.1:8080 SUB2NEW_LISTEN_ADDR=:8081 ./sub2new
```

Release 同时提供 `checksums.txt`、`docker-compose.yml`、`nginx.conf` 和 `env.example`（下载后保存为 `.env`）。自行编译可执行 `make linux-amd64`。

### 发布新版本

推送版本标签后，GitHub Actions 会运行测试、构建并推送镜像，然后创建包含二进制和部署配置的 Release。例如：

```bash
git tag v0.1.4
git push origin v0.1.4
```

该版本发布的镜像标签为 `0.1.4`、`v0.1.4` 和 `latest`，目标平台为 `linux/amd64`。

## 配置

| 变量 | 必填 | 默认值 | 说明 |
| --- | --- | --- | --- |
| `SUB2API_URL` | 是 | 无 | 已部署 Sub2API 的地址 |
| `SUB2NEW_PORT` | 否 | `8080` | Docker Compose 使用的入口端口，同时设置容器监听端口 |
| `SUB2NEW_LISTEN_ADDR` | 否 | `:8080` | 二进制部署的监听地址；Compose 根据 `SUB2NEW_PORT` 自动设置 |
| `SUB2NEW_REQUEST_TIMEOUT` | 否 | `60s` | 兼容查询总超时、透传等待响应头的超时；已开始的 SSE/WebSocket 不受此总时长限制 |
| `SUB2NEW_MAX_BODY_BYTES` | 否 | `33554432` | 转换接口请求/响应体上限 |

## 设计边界

主要兼容已有 API Key 的客户端查询和模型调用。模型调用能力由后端 Sub2API 与 Key 绑定的真实分组决定；`/api/user/self` 是基于 Key 的余额摘要，不包含账户 ID、邮箱等个人资料。未适配的 New API 接口会按原路径交给 Sub2API，其能力和鉴权由后端决定；完整账户管理、Key 创建、支付和插件管理尚未实现 New API 格式转换。

请在已获授权的内部部署和合法服务条款范围内使用，并为转换端点配置 HTTPS、访问日志脱敏和入口限流。

## 参考

- [New API API 参考](https://docs.newapi.ai/zh/docs/api)
- [Sub2API](https://github.com/Wei-Shaw/sub2api/)
