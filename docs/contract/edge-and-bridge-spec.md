# MediaHub-Go Stage 0 Edge、Webhook Bridge 与容器入口协议规范

> 审计时间：2026-12-15 | 审计方式：严格只读直连 NAS（读取 `/volume2/docker/mediahub/runtime/edge/mediahub_edge.py`、`/volume2/docker/mediahub/runtime/webhook-bridge/webhook_bridge.py`、`/opt/ep-audit-fixes-entrypoint.sh`、`/opt/ep-official-entrypoint.sh`、`/workspace/overlay/media_stat.py`、`/workspace/overlay/playback_snapshot.py`、`/workspace/overlay/remediation_security.py`、`/workspace/overlay/request_limits.py`、`/workspace/overlay/private_mode.py` 及 `app/main.pyc` 静态分析）。本文档不含任何明文密码、API Key、Token 或 Cookie。

---

## 1. 现有三容器网络拓扑与 Go 三合一目标映射

线上 3 个容器全部运行在 `NetworkMode=host`，共享宿主机环回与网络栈：

```text
公网 HTTPS (Nginx TLS 终结, 127.0.0.1)
  └─ FRP Tunnel (transport.proxyProtocolVersion="v2")
       └─► [mediahub-edge] 127.0.0.2:19298  (PROXY v2 源 IP 校验)
             └─► [mediahub 用户门户] 127.0.0.1:10308 (user_portal_app 白名单防火墙)

Emby Webhooks 插件 (同机 loopback, 仅支持 query ?token=)
  └─► [mediahub-webhook-bridge] 127.0.0.1:10309 (token 校验 + 剥离 query + 注入 X-Webhook-Token)
        └─► [mediahub 管理/全量口] 127.0.0.1:10307 (POST /api/v1/webhook)

LAN / 本地管理访问
  └─► [mediahub 管理/全量口] 0.0.0.0:10307 (完整管理后台 + OpenAPI + /health + /ready)

容器内特权伴生进程 (root)
  ├─► [media_stat.py] Unix Socket /run/ep-media-stat.sock (0660, SO_PEERCRED uid ∈ {0, embyuser})
  └─► [playback_snapshot.py] 每 30s 将 /emby-data/playback_reporting.db 原子快照至 /workspace/data/playback-reporting.snapshot.db
```

**Go 三合一单二进制目标**：在单个 `mediahub-go` 进程内同时启动 4 个 Listener（均支持 `net.Listen` + Graceful Shutdown，配置可独立开关）：
1. **Admin HTTP Listener** (`0.0.0.0:10307`)：完整管理端、API、Webhook、`/health`、`/ready`。
2. **User Portal HTTP Listener** (`0.0.0.0:10308`)：复用核心 Handler，外层包裹 1:1 `PortalAllowlistMiddleware` + `RequestBodyLimitMiddleware`。
3. **FRP Edge Guard TCP Listener** (`127.0.0.2:19298`)：复用 Go `net.Listener` 包装层解析 PROXY Protocol v2，校验 `MH_EDGE_TRUSTED` 后直接交由 Portal HTTP Server（或 TCP 转发 `127.0.0.1:10308`），保留 `server=127.0.0.2` 语义供 HTTPS 强制中间件识别。
4. **Loopback Webhook Bridge Listener** (`127.0.0.1:10309`)：仅绑定 loopback，完成 Emby query-token 到 `X-Webhook-Token` Header 的兼容桥接。

---

## 2. `mediahub-edge`（FRP Edge Guard）1:1 协议规范

源文件：`/volume2/docker/mediahub/runtime/edge/mediahub_edge.py`

### 2.1 环境变量与线上配置
| 环境变量 | 默认值 | 线上容器实际值 | 说明 |
|---|---|---|---|
| `MH_EDGE_LISTEN` | `127.0.0.2:19298` | `127.0.0.2:19298` | TCP 监听地址（`reuse_address=True`） |
| `MH_EDGE_UPSTREAM` | `127.0.0.1:10308` | `127.0.0.1:10308` | 转发目标（用户门户口） |
| `MH_EDGE_TRUSTED` | `127.0.0.1` | `127.0.0.1/32,::1/128` | 允许的 PROXY v2 原始源 IP/CIDR 列表（逗号分隔）；**为空或格式非法时拒绝启动并返回退出码 `2`** |
| `MH_EDGE_HEADER_TIMEOUT` | `5` | `5`（默认） | 等待读取完整 PROXY v2 头部的超时（秒） |

### 2.2 PROXY Protocol v2 解析与校验规则（严格二进制契约）
每个新 TCP 连接在透传任何 HTTP 字节之前，必须通过以下校验，否则**立即关闭 TCP 连接（不返回 HTTP 响应）**：
1. **固定 16 字节头部**（超时 `MH_EDGE_HEADER_TIMEOUT`，默认 5s）：
   - `head[0:12]` 必须严格等于签名 `\r\n\r\n\x00\r\nQUIT\n`（12 字节）。
   - `version = head[12] >> 4` 必须等于 `2`。
   - `command = head[12] & 0x0F` 必须等于 `1`（**仅接受 `PROXY` 命令，明确拒绝 `LOCAL (0)`**）。
   - `length = uint16_be(head[14:16])` 必须 `<= 512`（防大包/DoS）。
2. **载荷读取**（同样受 `MH_EDGE_HEADER_TIMEOUT` 限制，读满 `length` 字节）：
   - `proto = head[13] >> 4`：
     - `proto == 1`（AF_INET）：要求 `len(payload) >= 12`，取 `payload[0:4]` 为源 IPv4。
     - `proto == 2`（AF_INET6）：要求 `len(payload) >= 36`，取 `payload[0:16]` 为源 IPv6。
     - 其他 `proto` 一律拒绝（`reason=missing-proxy-header`）。
3. **地址归一化与白名单匹配**：
   - 若解析出的 IPv6 地址为 IPv4-mapped（如 `::ffff:127.0.0.1`），先归一化为纯 IPv4 字符串（`127.0.0.1`）。
   - 校验归一化后的 IP 是否命中 `MH_EDGE_TRUSTED` 中任一 CIDR；未命中记录 `reject reason=untrusted-source src=<ip>` 并关闭连接。
4. **上游连接与全双工透传**：
   - 连接 `MH_EDGE_UPSTREAM` 超时 **5 秒**，失败记录 `reject reason=upstream-error src=<ip> error=<type>` 并关闭客户端连接。
   - 成功后剥离 PROXY v2 头（上游看到的是干净 TCP/HTTP 流），以 64KiB buffer 双向 `pump`（半关闭传递 `CloseWrite` / `write_eof`），记录 `accept src=<ip>`。
5. **健康检查**：无 HTTP 健康端点；容器 `Healthcheck: None`，依赖 TCP 端口存活探测。

---

## 3. `mediahub-webhook-bridge`（Emby Webhook 兼容桥）1:1 协议规范

源文件：`/volume2/docker/mediahub/runtime/webhook-bridge/webhook_bridge.py`（配套测试 `test_webhook_bridge.py`）

### 3.1 环境变量与线上配置
| 环境变量 | 默认值 | 线上容器实际值 | 说明 |
|---|---|---|---|
| `MH_BRIDGE_LISTEN` | `127.0.0.1:10309` | `127.0.0.1:10309` | 监听地址；**启动强校验 host 必须 ∈ `{"127.0.0.1", "::1"}`，否则退出码 `2`** |
| `MH_BRIDGE_UPSTREAM` | `127.0.0.1:10307` | `127.0.0.1:10307` | 转发目标（主应用管理口） |
| `MH_BRIDGE_CONFIG` | `/workspace/config/config.json` | `/workspace/config/config.json` | 每次请求实时读取其中 `webhook_token` 字段（支持热更新，无需重启） |

### 3.2 鉴权、白名单与 HTTP 请求改写规则
1. **来源 IP 强校验**：客户端 `peername` 必须属于 `{"127.0.0.1", "::1"}`，否则返回 `403 Forbidden` 并记录 `reject reason=non-loopback`。
2. **HTTP 头部读取限制**：
   - 读到 `\r\n\r\n` 超时 **10 秒**（超时或 EOF 直接关闭连接）。
   - 头部总字节数 `> 65536`（64KiB）返回 `400 Bad Request` (`Header too large`)。
   - 请求行格式非 `<METHOD> <TARGET> <VERSION>` 或存在无冒号头部行，返回 `400 Bad Request` (`Malformed request`)。
3. **方法与路径白名单**：
   - **仅放行 `POST /api/v1/webhook`**（忽略 query string 后精确匹配 `path == "/api/v1/webhook"`）。
   - 任何其他 Method 或 Path 返回 `403 Forbidden` 并记录 `reject reason=path path=<p> method=<m>`。
4. **Query Token 校验（防泄露 + 恒定时间比对）**：
   - 解析 query string（`keep_blank_values=True`），提取第一个 `key == "token"` 的值；收集其余所有 `key != "token"` 的参数保留。
   - 从 `MH_BRIDGE_CONFIG` JSON 读取 `webhook_token`（读取失败记录 `reject reason=config-error` 返回 403）。
   - 任一为空或 `hmac.compare_digest(token, expected)` 为假，记录 `reject reason=bad-token src=<ip>`（**严禁打印 token**）并返回 `403 Forbidden`。
5. **请求改写与转发**：
   - 重建请求目标：`new_target = "/api/v1/webhook" + ("?" + urlencode(kept) if kept else "")`（彻底移除 query 中的 `token`）。
   - 头部过滤：剔除客户端提交的 `x-webhook-token`、`connection`、`keep-alive`、`proxy-connection`（大小写不敏感），防止伪造或连接复用污染。
   - 头部追加：`X-Webhook-Token: <expected_token>`、`Connection: close`。
   - 请求行固定为 `POST <new_target> HTTP/1.1`。
   - 连接上游 `MH_BRIDGE_UPSTREAM` 超时 **5 秒**（失败返回 `403 Forbidden`，日志 `reject reason=upstream-error`）。
   - 写入改写后的请求头后，64KiB 双向流式透传 Body 与响应，结束关闭双端连接。
6. **错误响应格式（统一规范）**：
   - Header：`content-type: application/json; charset=utf-8`、`content-length: <N>`、`connection: close`、`cache-control: no-store`。
   - Body：`{"status": "error", "message": "<Forbidden|Bad Request|Header too large|Malformed request>"}`。
7. **日志安全契约**：`test_webhook_bridge.py` 明确断言日志中绝对不得出现任何明文 token；成功日志仅打印 `accept path=/api/v1/webhook src=<ip>`。

---

## 4. 主应用双端口隔离、安全中间件与健康检查（Go 1:1 必迁清单）

来源：`app/main.pyc`、`overlay/remediation_security.py`、`overlay/request_limits.py`、`overlay/private_mode.py`、`overlay/portal_routes_patch.py`、`overlay/portal_poster_patch.py`、`overlay/portal_service_worker_patch.py`

### 4.1 10308 用户社区门户物理隔离防火墙 (`user_portal_app`)
端口由 `REQUEST_PORT` 控制（默认 `10308`，绑定 `APP_BIND_HOST` 默认 `0.0.0.0`）：
1. **根路径 `/` 改写规则**：
   - 若 query 包含 `code=`，改写为 `/invite/<url_quote(code)>`。
   - 否则改写为 `/request`。
2. **放行前缀白名单（23 条原厂 + 2 条 Overlay 精确豁免）**：
   - 原厂前缀白名单：
     `/request`, `/request_login`, `/static`, `/favicon.ico`, `/invite`, `/api/requests/`, `/api/register`, `/api/auth/settings`, `/api/auth/avatar/`, `/api/user/`, `/api/proxy/`, `/api/stats/`, `/api/points/`, `/api/slot/`, `/api/scratch/`, `/api/wheel/`, `/api/guess/`, `/api/lottery/`, `/api/calendar/weekly`, `/api/wallpaper`, `/api/pwa/`, `/api/announcements`, `/api/ping`
   - `portal_poster_patch.py` 精确放行：`^/api/library/image/[A-Za-z0-9_-]{1,128}$`（单段 ID，交主路由鉴权）
   - `portal_service_worker_patch.py` 精确放行：`GET /sw.js`
3. **越界拦截响应**：未命中白名单（包括 `/health`、`/ready`、`/openapi.json` 及所有管理路由）返回 `HTTP 404` HTML：`<h1>404 Not Found</h1><p>非法越界，后台管理界面已被物理阻断。</p>`。
4. **管理口（10307）反向分流** (`portal_routes_patch.py`)：
   - `GET /dashboard` → `307 Temporary Redirect` 到 `/`。
   - 在非 10308 端口访问 `GET /request` 或 `GET /request_login` → `307` 重定向到用户门户基址（按优先级读取 `config.user_bot_portal_url` / `user_portal_url` / `pulse_url` → 私网 Host 用 `:{REQUEST_PORT}` → `EP_PUBLIC_BASE_URL`）。

### 4.2 应用层安全中间件（双端口统一）
| 中间件 | 作用域 | 1:1 行为契约 |
|---|---|---|
| `RequestBodyLimitMiddleware` | 10307 + 10308 | Pre-parse 拦截非法 `Content-Length` (`400`) 与超限请求体 (`413 payload_too_large`，流式防伪造 chunked)。5 档限额：<br>- `backup-upload` (`/api/plugins/user_backup/upload`, `/api/db/restore`): `512 MiB` (`EP_BACKUP_UPLOAD_MAX_BYTES`)<br>- `upload` (路径含 `/avatar`, `/upload`, `/icon`): `16 MiB` (`EP_UPLOAD_MAX_BYTES`)<br>- `webhook` (`/api/v1/webhook`, `/api/bot/`): `16 MiB` (`EP_WEBHOOK_MAX_BYTES`)<br>- `default-write` (`POST`/`PUT`/`PATCH`): `8 MiB` (`EP_REQUEST_MAX_BYTES`)<br>- `read` (其他方法): `1 MiB` (`EP_READ_MAX_BYTES`) |
| `HttpsEnforcementMiddleware` | 主应用 | 识别本地监听 socket 地址是否为 `127.0.0.2`（FRP 边缘入口）。非 LAN 且非配置公网 TLS Host (`config.pulse_url`)：<br>- 写请求命中认证路径（`/api/login`, `/api/register`, `/api/requests/auth`, `/api/community/login`, `/api/auth/login`, `/api/auth/register`, `/api/auth/totp/verify` 或含 `/login`/`/register`/`/auth`/`/password`/`/token`）→ `403 https_required`<br>- `GET`/`HEAD` HTML 或非 `/api/` 路径 → `308 Permanent Redirect` 到 `pulse_url + path + query`（无 `pulse_url` 返回 403）<br>- 所有安全/本地连接响应若无 HSTS 头，自动追加 `Strict-Transport-Security: max-age=31536000` |
| `WebhookAuthMiddleware` | `POST /api/v1/webhook` | 读取 `config.webhook_token`（未配置返回 `503`）。支持 3 种鉴权方式：<br>1) Header `X-Webhook-Token` 恒定时间比对 (`mode=header`)<br>2) HMAC 签名 `X-Webhook-Signature` + `X-Webhook-Timestamp`（±300s 窗口，签名为 `HMAC-SHA256(token, "{ts}.{sha256(body)}")`，`mode=signature`）<br>3) Query `?token=` 仅当 `EP_WEBHOOK_ALLOW_QUERY_TOKEN` 非关闭值且 `server_ip ∈ {127.0.0.1, ::1}` 且 `client_ip ∈ {127.0.0.1, ::1}` 时允许 (`mode=query`)，并剥离 query 中 `token`。<br>鉴权通过后统一重写 `X-Webhook-Token` 并注入 `X-EP-Webhook-Auth-Mode`；失败返回 `403 Invalid Token`。 |
| `CSRFMiddleware` | `/api/*` 非安全方法 | 豁免精确路径：`/api/health`, `/api/v1/webhook`, `/api/status`, `/api/webhook`, `/api/bot/webhook`, `/api/telegram`。其余非安全方法要求：`Origin`/`Referer` 主机名必须等于 `Host` 主机名；若缺少 `Origin`/`Referer` 且携带 `session_id` Cookie，返回 `403`。 |
| `RateLimitMiddleware` | 敏感端点 | 超限返回 `429` JSON (`error=rate_limited`) + `Retry-After` Header；正常响应附带 `X-RateLimit-Limit`。敏感限流表含 `/api/login`(10/60s)、`/api/register`(5/60s)、`/api/v1/webhook`(50/1s)、`/restart`(2/300s)、`/api/db/restore`(3/300s) 等。 |
| `PrivateModeMiddleware` | `EP_PRIVATE_MODE=true` | 线上当前为 `false`。开启时将 `/points`、`/shop`、`/api/points/*`、`/api/pro/*`、`/api/shop/*`、`/api/store/*`、`/api/redeem/*`、`/api/renew/*`、`/api/user/points/*`、`/api/user/redeem/*`、`/api/slot/*`、`/api/scratch/*`、`/api/wheel/*`、`/api/guess/*`、`/api/lottery/*` 拦截为 `404 Not Found`。 |

### 4.3 健康检查与就绪检查契约（仅 10307 暴露，10308 返回 404）
实测（2026-12-15）：
- `GET http://127.0.0.1:10307/health` → `200 OK`：`{"status":"ok","checks":{"db":"ok"}}`
  - 逻辑：以只读 URI `file:<SYSTEM_DB_PATH>?mode=ro`（timeout 3s）执行 `SELECT 1`。失败返回 `503` `{"status":"degraded","checks":{"db":"unavailable"}}`。
- `GET http://127.0.0.1:10307/ready` → `200 OK`（`Cache-Control: no-store`）：`{"status":"ready","checks":{"db":"ok","emby":"ok"}}`
  - 逻辑：在 `_db_ok()` 基础上探测 `GET {emby_host}/System/Info/Public`（timeout 2s，状态码 `< 500` 视为 `ok`，结果进程内缓存 **60 秒**）。任一不满足返回 `503` `status="not_ready"`。
- `GET http://127.0.0.1:10308/health` & `/ready` → `404 Not Found`（被 10308 门户防火墙拦截）。

---

## 5. 容器入口脚本与特权伴生服务（`/opt/ep-audit-fixes-entrypoint.sh`）

### 5.1 启动链时序
1. **`/opt/ep-audit-fixes-entrypoint.sh`**（以 root 运行）：
   - `mkdir -p` 并 `chown embyuser:embyuser`：`/workspace/app/data`、`/workspace/public`、`/workspace/static`、`/workspace/templates`。
   - 后台启动特权 Broker：`python3 /workspace/overlay/media_stat.py &`，轮询等待 `/run/ep-media-stat.sock` 就绪（最多 10 秒，同时 `kill -0` 检测进程存活）。
   - `exec /bin/sh /opt/ep-official-entrypoint.sh "$@"`。
2. **`/opt/ep-official-entrypoint.sh`**（仍以 root 运行）：
   - `mkdir -p /workspace/config/fonts /workspace/data ...` 并递归 `chown -R embyuser:embyuser /workspace/config /workspace/data`（绝不修改只读挂载 `/emby-data` 属主）。
   - 若未显式设置 `DB_PATH`，默认指向 `EP_PLAYBACK_DB_SNAPSHOT`（`/workspace/data/playback-reporting.snapshot.db`）。
   - 当 `DB_PATH == snapshot_path` 时：同步执行一次 `python3 /workspace/overlay/playback_snapshot.py`（若首次失败且无历史非空快照则退出码 `1` 终止启动），随后拉起后台死循环每 `EP_PLAYBACK_DB_SNAPSHOT_INTERVAL`（默认 `30s`）静默刷新快照。
   - 检查 `gosu embyuser test -r "$DB_PATH"` 可读性（仅告警）。
   - 若主命令为 `uvicorn` 且参数未含 `--host`，自动追加 `--host "${APP_BIND_HOST:-0.0.0.0}"`。
   - 通过 `exec gosu embyuser "$@"` 降权至 `embyuser` 启动应用进程。

### 5.2 特权 Unix Socket Broker（`overlay/media_stat.py`）协议清单
- **Socket 路径**：`/run/ep-media-stat.sock`（`AF_UNIX` + `SOCK_STREAM`，属主 `embyuser:embyuser`，权限 `0660`）。
- **调用方鉴权**：服务端通过 `SO_PEERCRED` 校验对端 UID，仅允许 `uid in (0, embyuser_uid)`；单行 JSON 请求上限 `8 MiB`，单次连接超时 `20s`，响应为单行 JSON + `\n`。
- **支持的操作（8 类）**：
  1. 默认（无 `operation`，传 `{"path": "..."}`）：安全 `O_NOFOLLOW` `stat` `/media/*` 文件元信息（拒绝符号链接与路径穿越），返回 `{"is_file": bool, "size": int}`。
  2. `auth_identity`：只读查询 `/emby-data/authentication.db` (`Tokens_2`) 与 `/emby-data/users.db` (`LocalUsersv2`)，校验 Emby AccessToken 并返回规范化 32 位 hex `identity`（或 `"service"` / `null`）。
  3. `strm_directory` / `strm_stat`：委托 `scrape_history_source.dispatch` 分页扫描/读取媒体目录。
  4. `strm_rebuild`：仅允许在 `/media/115/115影视` 下以 `O_NOFOLLOW` + 临时文件 `fsync` + `os.replace` 原子写入 `.strm` 文件（单文件 ≤ 16KiB，已存在非空文件返回 `existing`）。
  5. `cms_localize` / `cms_localize_batch`（批量上限 2000 条）：以 `mode=rw` 打开 `/cms-config/cms-online.db`，更新 `cloud_data` 表中 `action='STRM'` 且 `pick_code` 非空记录的 `local_path`、`local_name`、`status=1`、`sync_time`。
  6. `empty_dirs_scan` / `empty_dir_remove`：仅在 `/media/*` 且排除 `/media/115` 下的可写目录中扫描/清理仅含 `.ds_store`/`thumbs.db`/`desktop.ini` 的本地空目录（受 `min_age_seconds=300` 与 `protected` 列表保护）。

### 5.3 Playback Snapshot 守护（`overlay/playback_snapshot.py`）协议清单
- 源：`/emby-data/playback_reporting.db`（只读挂载）+ `-wal`；目标：`/workspace/data/playback-reporting.snapshot.db`（`0600`，`embyuser`）。
- 签名跳过：比对 `(source, source-wal)` 的 `(path, st_size, st_mtime_ns)` 缓存于 `.signature` 文件，无变化直接跳过。
- 原子性保证：使用 `.lock` (`fcntl.LOCK_EX`) 防重入；复制到临时目录后二次比对源签名防拷贝期间脏写；执行 `PRAGMA quick_check` → `PRAGMA wal_checkpoint(TRUNCATE)` → `PRAGMA journal_mode=DELETE` → 二次 `quick_check` → 校验 `PlaybackActivity` 行数 → `os.replace` 原子替换并清理目标 `-wal`/`-shm`；最多重试 5 次。

---

## 6. Go 三合一架构迁移落地建议

1. **网络三合一**：将 `mediahub-edge`、`mediahub-webhook-bridge`、`mediahub`（10307 + 10308）合并至单一 Go 进程，消除 2 个 Python 容器与跨容器回环转发开销；对外端口矩阵保持 **100% 字节级兼容**（`0.0.0.0:10307`、`0.0.0.0:10308`、`127.0.0.2:19298`、`127.0.0.1:10309`）。
2. **后台快照内聚**：Go 进程内用单个 goroutine（`time.Ticker(30s)`）复刻 `playback_snapshot.py` 逻辑（文件锁 + 签名比对 + SQLite `VACUUM INTO` 或 copy+checkpoint 原子替换），不再依赖 shell while 循环。
3. **特权边界保留选项**：若 Go 容器继续沿用 `gosu embyuser` 最小权限模型，可保留极简 Go 子命令 `mediahub-go broker` 在启动前以 root 监听 `/run/ep-media-stat.sock`（复用同一二进制、零 Python 依赖）；若容器内文件系统权限已按挂载卷精确授予 `embyuser`，则可将 `auth_identity`/`strm_rebuild`/`cms_localize`/`empty_dirs` 内联为受路径白名单约束的 Go package。
