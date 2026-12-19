# MediaHub-Go v2.0.11

Single-binary, low-memory (`<= 120 MiB` RSS target) Go rewrite foundation for MediaHub (35 routes + 14 plugins), built with a **Strangler Fig** reverse proxy so routes can be migrated incrementally with 5-second canary rollout and instant rollback.

## Architecture Overview

```text
cmd/mediahub/            3-in-1 entry point (Main :10317 + optional Edge + optional Webhook Bridge)
internal/platform/
  ├── config/            Legacy config.json (read-only) + YAML routes + Env override + RedactedSummary
  ├── db/                Dual SQLite WAL manager (mediahub.db + telemetry.db), R/W split, migrations, TTL vacuum
  ├── queue/             SQLite persistent job queue with plan_hash idempotency & graceful stop
  ├── throttle/          115 anti-risk batch throttler (batch cap + cooldown + rate-limit circuit breaker)
  ├── logx/              slog structured JSON/text logger + automatic secret redaction + per-key flood limiter
  └── httpserver/        Managed HTTP server group with streaming-safe timeouts & panic recovery
internal/gateway/        External service adapters (emby, cms, moviepilot, tmdb, cloud115, quark, telegram, wecom)
internal/domain/         Domain modules (auth, analytics, library, ingestion, community, notify, ops)
internal/web/            chi router, /healthz, /readyz, /api/go/status, StranglerProxy fallback
migrations/              Embedded SQL migrations for mediahub.db and telemetry.db
web/                     Embedded static assets & HTML templates placeholder
frontend/                Full page templates, static assets and CHANGELOG (baked into the release image)
```

## Quick Start (Local Development)

```bash
# Run static analysis and race-enabled unit tests
make vet
make test

# Build native binary or cross-compile static linux/amd64 binary
make build
make build-linux

# Run locally (defaults to :10317, proxying unmigrated paths to http://127.0.0.1:10307)
MH_DATA_DIR=/tmp/mediahub-go-data make run
```

Inspect runtime status (guaranteed secret-free):

```bash
curl -s http://127.0.0.1:10317/healthz
curl -s http://127.0.0.1:10317/readyz
curl -s http://127.0.0.1:10317/api/go/status | jq .
```

## 影巢原生账号与企业微信转存

在「影巢资源中心 → 设置」选择「本地 / 原生直连」，填写影巢 Open API 应用 Secret 与已授权的用户 Access Token。服务地址默认为 `https://re0.me`，也可填写自定义 HTTPS 地址。用户授权应覆盖查询、签到和解锁。使用每周免费额度接口时还需相应 VIP 权限。Token 到期后可在这里更新。CMS 仍是默认来源。

在「通知中心 → 渠道配置 → 企业微信应用回调」保存企业应用凭据和管理员 UserID 白名单，再到企业微信自建应用的「接收消息」页面填写公网 HTTPS 回调地址 `/api/v1/wecom/callback`、Token 和 EncodingAESKey。回调默认关闭。配置文件与容器环境变量也支持这些字段，已保存的设置覆盖启动默认值。

| `config.json` | 环境变量或 Compose 环境文件 |
| --- | --- |
| `wecom_callback_enabled` | `WECOM_CALLBACK_ENABLED` |
| `wecom_callback_token` | `WECOM_CALLBACK_TOKEN` |
| `wecom_callback_aes_key` | `WECOM_CALLBACK_AES_KEY` |
| `wecom_admin_users` | `WECOM_ADMIN_USERS` |

管理员可以在应用会话发送一条或多条 115 分享链接。转存使用 `cloud115` 的默认目录或唯一配置的文件夹。开启 `auto_offline` 后也可提交磁力或 ed2k 链接，优先使用配置的离线目录。结果由企业应用回复发送者。消息和链接的去重记录在当前进程内保留 15 分钟。全局预演模式下回调会正常应答，转存和应用推送均暂停。

## Docker Image

预构建镜像发布在 Docker Hub：`ikirito/mediahub:v2.0.11`（同时提供 `latest`），已内置后端二进制、页面模板、静态资源与 `CHANGELOG.md`。

```bash
docker pull ikirito/mediahub:v2.0.11

docker run -d --name mediahub \
  --network host \
  -v /path/to/config:/app/config \
  -v /path/to/data:/app/data \
  -e EMBY_HOST=http://192.168.1.100:8096 \
  -e EMBY_API_KEY=your-emby-api-key \
  -e EP_EMBY_LINK_BASE=http://192.168.1.100:8096 \
  ikirito/mediahub:v2.0.11
```

- 管理端口：`10307`；社区/用户门户：`10308`（容器内监听 `127.0.0.1:10308`，由内置 Edge `:19298` 转发）；Webhook 桥：`10309`。
- 必须持久化 `/app/config` 与 `/app/data`，否则重启后配置、绑定与任务记录都会丢失。
- 完整环境变量示例见 `docker-compose.prod.yml`，版本变更见 [CHANGELOG.md](CHANGELOG.md)。

## Shadow Mode & Strangler Fig Canary Rollout

Use `docker-compose.shadow.yml` to run MediaHub-Go on `:10317` alongside existing MediaHub (`:10307`) with read-only legacy config mounts and isolated SQLite databases:

```bash
docker compose -f docker-compose.shadow.yml up -d --build
```

- Every response includes `X-MediaHub-Handler: go` or `X-MediaHub-Handler: legacy-proxy`.
- All unmigrated routes transparently proxy to `MH_LEGACY_UPSTREAM` with cookies, headers, SSE (`FlushInterval: -1`), and WebSocket upgrades preserved.
- Toggle Go-handled route prefixes via `MH_TAKEOVER_PREFIXES` (comma-separated), `config.json` (`go_takeover_prefixes`), or `MH_ROUTES_FILE` (YAML `takeover_prefixes`). Clear the prefix list to roll back immediately to Python.

## Key Environment Variables

| Variable | Default | Description |
| --- | --- | --- |
| `MH_HOST` / `MH_PORT` | `0.0.0.0` / `10317` | Main HTTP listener |
| `MH_LEGACY_UPSTREAM` | `http://127.0.0.1:10307` | Legacy Python MediaHub upstream for Strangler fallback |
| `MH_TAKEOVER_PREFIXES` | *(empty)* | Comma-separated route prefixes handled by Go |
| `MH_EDGE_LISTEN` | *(disabled)* | Optional built-in Edge listener address |
| `MH_WEBHOOK_BRIDGE_LISTEN` | *(disabled)* | Optional built-in Webhook Bridge listener address |
| `MH_CONFIG_DIR` / `MH_DATA_DIR` | `./config` / `./data` | Config (read-only) and SQLite data directories |
| `MH_TELEMETRY_RETENTION_DAYS` | `30` | Daily `telemetry.db` retention window before TTL cleanup + incremental vacuum |
| `MH_CLOUD115_BATCH_SIZE` | `5` | Max 115 operations per batch before mandatory cooldown |
| `MH_CLOUD115_BATCH_COOLDOWN` | `60s` | Mandatory pause between 115 batches |
| `MH_CLOUD115_CIRCUIT_BREAK` | `10m` | Base circuit-breaker pause on 115 rate-limit signals |
