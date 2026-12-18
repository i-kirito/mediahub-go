# MediaHub-Go v2.0.4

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

## Docker Image

预构建镜像发布在 Docker Hub：`ikirito/mediahub:v2.0.4`（同时提供 `latest`），已内置后端二进制、页面模板、静态资源与 `CHANGELOG.md`。

```bash
docker pull ikirito/mediahub:v2.0.4

docker run -d --name mediahub \
  --network host \
  -v /path/to/config:/app/config \
  -v /path/to/data:/app/data \
  -e EMBY_HOST=http://192.168.1.100:8096 \
  -e EMBY_API_KEY=your-emby-api-key \
  -e EP_EMBY_LINK_BASE=http://192.168.1.100:8096 \
  ikirito/mediahub:v2.0.4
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
