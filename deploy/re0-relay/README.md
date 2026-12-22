# MediaHub RE0 Relay Gateway (`re0-relay`)

轻量级 RE0 OpenAPI 中转网关（纯 Go 标准库，零外部依赖，静态编译产物约 6–7 MB）。

## 用途与原理
- **开发者 Secret 严格驻留服务端**：只在固定出口 IP 的中转服务端通过环境变量配置自己的 `RE0_CLIENT_ID` 与 `RE0_API_KEY`（`X-API-Key`），绝不下发给任何客户端。
- **用户级 OAuth 2.0 隔离**：每位 MediaHub 用户通过标准 RE0 OAuth 2.0 授权登录自己的 RE0 账号，请求 `/re0/api/*` 时必须携带个人 `Authorization: Bearer <access_token>`。
- **内置防护**：按客户端 IP 限流（`RE0_RELAY_RATE_LIMIT_RPM`）、路径穿越拦截、请求体大小上限、可选共享访问令牌（`RE0_RELAY_SHARED_TOKEN`）、不跟随重定向防止凭据外泄。

## 接口列表
| 路径 | 方法 | 说明 |
| :--- | :--- | :--- |
| `/health` | `GET` | 健康检查，返回 `client_id` 与上游地址（绝不返回 `APIKey`） |
| `/re0/info` | `GET` | 客户端自动发现 `client_id`、`authorize_url_base`、`oauth_base`、`api_base` |
| `/re0/oauth/token` | `POST` | 服务端注入 `X-API-Key` + `client_id` 换取用户 OAuth Token |
| `/re0/oauth/refresh` | `POST` | 服务端注入 `X-API-Key` + `client_id` 刷新过期 Access Token |
| `/re0/api/{path}` | `GET/POST/PUT/DELETE` | 校验用户 `Bearer` Token 后转发至 `https://re0.me/api/open/{path}` |

## 快速部署（方式一：Docker Compose）
```bash
cd deploy/re0-relay
cat > .env <<'EOF'
RE0_CLIENT_ID=app_your_client_id
RE0_API_KEY=your_re0_app_secret
RE0_RELAY_PUBLIC_URL=https://re0-relay.example.com
RE0_RELAY_TRUST_PROXY=true
# 可选：私有部署时设置访问令牌；公开给 MediaHub 用户使用时留空
RE0_RELAY_SHARED_TOKEN=
EOF

docker compose up -d --build
```

## 快速部署（方式二：单二进制直接运行）
```bash
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags="-s -w" -o re0-relay ./cmd/re0-relay

RE0_CLIENT_ID="app_your_client_id" \
RE0_API_KEY="your_re0_app_secret" \
RE0_RELAY_PUBLIC_URL="https://re0-relay.example.com" \
RE0_RELAY_TRUST_PROXY="true" \
./re0-relay
```

建议在公网环境前置 Nginx / Caddy 提供 HTTPS（反代至 `127.0.0.1:8787`）。

## MediaHub 端接入
在 MediaHub **插件中心 → 影巢资源中心 → 解锁设置** 中：
1. 复用来源选择 **「本地 / 原生直连」**；
2. 仅填写 **RE0 中转网关地址**（如 `https://re0-relay.example.com`，若设置了共享令牌则一并填写 **中转访问令牌**），`Client ID` 与 `应用 Secret` 留空；
3. 点击 **「保存设置」**，再点 **「OAuth 2.0 一键授权（RE0）」** 登录自己的 RE0 账号即可自动保存并续期 Token。

也可通过 MediaHub 容器环境变量直接指定默认中转网关：`EP_HDHIVE_RELAY_URL`（以及可选 `EP_HDHIVE_RELAY_TOKEN`）。
