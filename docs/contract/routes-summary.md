# MediaHub-Go Stage 0 路由与插件全量契约摘要

> 审计时间：2026-12-15 | 审计方式：严格只读直连 NAS（`http://127.0.0.1:10307/openapi.json` + `app/routers/*.pyc` 字节码静态反汇编 + `overlay/*.py` AST 全量扫描） | 线上版本：`APP_VERSION=1.1.5`

## 1. 全局路由统计

| 指标 | 数量 | 说明 |
|---|---:|---|
| 合并全量路由数（Method+Path） | **712** | 详见同目录 `routes-inventory.json` |
| OpenAPI 运行时操作数 | **661** | 覆盖 612 个唯一 Path |
| 非 OpenAPI 补充路由数 | **51** | `include_in_schema=False` 页面、健康探针、静态挂载、Overlay 隐藏 API |
| 页面路由（`page` + `redirect`） | **42** | HTML 页面 40 + 重定向 2 |
| API 路由（`api`） | **654** | JSON/文件流业务接口 |
| 静态/挂载/健康（`asset`/`mount`/`health`） | **16** | 资源 9 / Mount 3 / Health 4 |
| 10308 用户门户白名单放行路由 | **138** | 由 `user_portal_app` + `portal_poster_patch` + `portal_service_worker_patch` 放行 |
| `EP_PRIVATE_MODE=true` 屏蔽路由 | **38** | 生产当前 `EP_PRIVATE_MODE=false`；开启时返回 404 |

### 按 HTTP Method 分布

| Method | 数量 |
|---|---:|
| `GET` | 363 |
| `POST` | 313 |
| `DELETE` | 26 |
| `PUT` | 7 |
| `MOUNT` | 3 |

### 按迁移阶段（Stage 1 / 2 / 3）分布

| 迁移阶段 | 路由数 | 核心边界说明 |
|---|---:|---|
| **Stage 1** | 171 | Go 三合一入口、鉴权会话、用户/邀请码、115 绑定门禁、Webhook、基础视图渲染、图片代理、PWA、系统基础配置与健康探针 |
| **Stage 2** | 391 | 求片社区、缺集补缺与洗版（Refiner）、下载中心、去重、统计与观看历史、追剧日历、通知/Bot、核心资源插件（hdhive/cloud115/quark115/tg_channel_monitor/emby_restart/notify_template/auto_expire） |
| **Stage 3** | 111 | AI 求片助手、刮削历史观测、审计日志、质量盘点、批量运维、并发风控、DB 运维工具、MOMO 番号搜索及剩余可选插件 |
| **Stage 3 (Optional/Private-Blocked)** | 39 | 积分商城/抽奖与原厂 Pro 接口（私人模式可屏蔽，低优先级或可选剔除） |

## 2. 35 个原厂路由模块功能映射表（`app/routers/*.pyc`）

| # | 模块 | 标题 | 前缀 | `.pyc` 声明数 | 运行时归属数 | 迁移归属 | 核心职责 |
|---:|---|---|---|---:|---:|---|---|
| 1 | `api_tokens` | API Token 管理 | - | 4 | 4 | Stage 1 | 对外 API Key 签发、列表与吊销 |
| 2 | `audit` | 审计日志 | `/api/audit` | 4 | 4 | Stage 3 | 管理员操作审计日志查询、筛选与审计页面 |
| 3 | `auth` | 认证与会话 | - | 19 | 19 | Stage 1 | 本地/Emby 登录登出、TOTP 2FA、头像、本地子账号与安全设置 |
| 4 | `bot` | Telegram 机器人 | - | 25 | 25 | Stage 2 | 主机器人/用户机器人配置、Webhook、推送与测试 |
| 5 | `calendar` | 追剧日历 | - | 3 | 3 | Stage 2 | 每周剧集播出日历数据与排期 |
| 6 | `calendar_notify` | 日历通知 | `/api/calendar/notify` | 4 | 4 | Stage 2 | 每日追剧日历定时推送配置与触发 |
| 7 | `clients` | 客户端与设备 | - | 10 | 10 | Stage 2 | 播放客户端统计、黑名单与设备会话控制 |
| 8 | `db_tools` | 数据库管理 | `/api/db` | 12 | 12 | Stage 3 | SQLite 备份、恢复、健康检查、迁移与修复工具 |
| 9 | `dedupe` | 媒体去重管理 | `/api/dedupe` | 11 | 10 | Stage 2 | 同库/跨版本重复影片扫描、比对与清理 |
| 10 | `download_center` | 下载中心 | `/api/download-center` | 11 | 11 | Stage 2 | qBittorrent/Transmission 等下载器聚合状态与任务控制 |
| 11 | `gaps` | 缺集管理（原厂） | `/api/gaps` | 24 | 24 | Stage 2 | 剧集/电影合集缺失检测与补缺（运行时大部分被 refiner_engine 接管） |
| 12 | `history` | 观看历史 | - | 2 | 2 | Stage 2 | 基于 playback_reporting.db 快照的用户观看历史分页检索 |
| 13 | `insight` | 质量盘点/洞察 | - | 5 | 5 | Stage 3 | 全库视频编码/分辨率/码率质量洞察与盘点 |
| 14 | `media_request` | 求片与用户社区 | - | 41 | 54 | Stage 2 | TMDB 搜索、用户求片提交/投票、审批入库、社区认证与注册 |
| 15 | `messages` | 消息与公告 | - | 34 | 34 | Stage 2 | 站内信、反馈工单、系统公告发布与已读状态 |
| 16 | `notifications` | 系统通知 | `/api/notifications` | 8 | 9 | Stage 2 | 站内系统告警与通知中心读写 |
| 17 | `notify_admin` | 入库通知管理 | - | 6 | 6 | Stage 2 | 新片入库通知模板、媒体库过滤与卡片预览 |
| 18 | `notify_rules` | 通知规则引擎 | `/api/notify_rules` | 3 | 3 | Stage 2 | 按事件/条件触发自定义通知分发规则 |
| 19 | `operations` | 批量运维操作 | - | 17 | 17 | Stage 3 | 用户批量续期/禁用/策略同步等运营批处理 |
| 20 | `plugins` | 插件中心 API | - | 10 | 8 | Stage 3 | 插件发现、启停、配置读写、日志与安全状态管理 |
| 21 | `points` | 积分与娱乐商城 | - | 36 | 36 | Stage 3 (Optional/Private-Blocked) | 签到、积分兑换、抽奖/刮刮乐/大转盘（Private 模式默认 404 禁用） |
| 22 | `pro` | Pro 授权接口 | - | 3 | 3 | Stage 3 (Optional/Private-Blocked) | 商业授权校验接口（overlay private_pro_free_patch 已本地豁免/Private 屏蔽） |
| 23 | `proxy` | 图片与外部代理 | - | 4 | 4 | Stage 1 | Emby 海报/背景图代理、壁纸与 TMDB 图片转发（带速度优化补丁） |
| 24 | `pwa` | PWA 与推送 | - | 10 | 10 | Stage 1 | Web Push 订阅、VAPID 公钥、PWA manifest 与缓存控制 |
| 25 | `report` | 观影海报报告 | - | 2 | 2 | Stage 2 | 用户/全局观影海报卡片数据与图片生成 |
| 26 | `risk` | 并发风控 | `/api/risk` | 9 | 9 | Stage 3 | 多设备并发播放检测、越界告警与自动封禁规则 |
| 27 | `search` | 全局媒体搜索 | - | 3 | 3 | Stage 2 | Emby 库内影片/剧集快速聚合检索 |
| 28 | `stats` | 统计与仪表盘 | - | 23 | 23 | Stage 2 | 仪表盘总览、热门影片/用户排行、实时会话、媒体库概览与系统监控 |
| 29 | `system` | 系统基础配置 | - | 12 | 15 | Stage 1 | Emby 连接配置、站点设置、仪表盘布局与通用系统项 |
| 30 | `system_tools` | 系统运维工具 | `/api/system` | 9 | 9 | Stage 1 | 日志查看、缓存清理、服务重启与环境诊断 |
| 31 | `tasks` | 定时任务调度 | - | 8 | 8 | Stage 2 | 内置定时任务状态查看、手动触发与周期调整 |
| 32 | `user_operations` | 用户运营视图（已禁用） | - | 10 | 0 | Removed (overlay) | 原厂用户分层运营模块；已被 overlay/remove_user_operations_patch.py 全部移除 |
| 33 | `users` | 用户与邀请码管理 | - | 39 | 39 | Stage 1 | Emby 用户 CRUD、到期时间、权限策略、邀请码生成与自助续期 |
| 34 | `views` | HTML 页面视图 | - | 35 | 33 | Stage 1 | 全部 Jinja2 SSR 页面路由、静态图标/manifest 与旧注册入口 |
| 35 | `webhook` | Emby Webhook 接收 | - | 1 | 1 | Stage 1 | POST /api/v1/webhook 入库与播放事件接收入口 |

> 注：`gaps` 原厂路由中大部分 `/api/gaps/*` 在启动时被 `overlay/refiner_native.py` 替换为 `refiner_engine` 缺集实现（仅保留 `/api/gaps/115/folders` 与 `official_gap_adapter.GROUP_PATHS`）；`user_operations` 全部 10 条路由在启动时被 `overlay/remove_user_operations_patch.py` 物理移除；`route_hygiene.py` 移除了 3 条重复/未鉴权影子路由（`GET/POST /api/dashboard/layout` in `system`、`GET /api/stats/top_movies` in `stats._get_top_movies`）。

## 3. 14 个插件功能映射表

> 说明：`/workspace/app/plugins/` 下共 **13 个**独立插件目录，另含 1 个位于 `overlay/re0_to_fcloudpan_plugin.py` 的下线转发插件（共 **14 个**）。`mediahub.db` 的 `plugin_state` 表共记录 14 条插件状态（其中 `keep_alive` 与 `temp_account` 未入 `plugin_state` 表，另有已下线历史记录 `calendar_missing_subscribe` 与 `fcloudpan`）。

| # | Plugin ID | 名称 | 版本 | 线上启用 | 运行时路由数 | 迁移归属 | 位置与核心功能 |
|---:|---|---|---|---|---:|---|---|
| 1 | `auto_expire` | 用户到期提醒 | `1.3.0` | 启用 | 5 | Stage 2 | `app/plugins/auto_expire` — 到期前自动提醒用户续费并通知管理员 |
| 2 | `cloud115` | 115 网盘转存 | `1.0.0` | 启用 | 3 | Stage 2 | `app/plugins/cloud115` — 管理员发送 115 链接到主机器人，自动转存到指定文件夹 |
| 3 | `emby_restart` | Emby 自动重启 | `1.2.0` | 启用 | 7 | Stage 2 | `app/plugins/emby_restart` — 定时重启 Emby 服务器，避免内存溢出，支持多台服务器 |
| 4 | `hdhive` | 影巢资源中心 | `3.0.0` | 启用 | 23 | Stage 2 | `app/plugins/hdhive` — 搜索影巢资源、解锁下载链接、账户管理、每日自动签到（OpenAPI OAuth + CMS 中继） |
| 5 | `keep_alive` | 保号规则 | `2.0.0` | 停用 | 0 | Stage 3 | `app/plugins/keep_alive` — 设定每月最低播放要求，不达标自动警告或禁用（plugin_state 未启用） |
| 6 | `metadata_translate` | 元数据中文翻译 | `1.1.0` | 停用 | 0 | Stage 3 | `app/plugins/metadata_translate` — 优先复用 TMDB 中文资料，使用 LLM 翻译外文简介，保留原文和处理记录（独立 translations.sqlite3） |
| 7 | `notify_template` | 自定义通知模板 | `1.1.0` | 启用 | 2 | Stage 2 | `app/plugins/notify_template` — 自定义机器人入库通知和播放通知的文字排版风格 |
| 8 | `quark115` | 夸克转 115 | `1.0.1` | 启用 | 11 | Stage 2 | `app/plugins/quark115` — 夸克分享解析、分段下载、写入 115、CMS/STRM 入库并刷新 Emby（独立 jobs.db） |
| 9 | `smart_collections` | 智能合集 | `2.0.0` | 启用 | 10 | Stage 3 | `app/plugins/smart_collections` — 自定义合集管理，支持热播榜单、高分经典等多种类型自动维护 |
| 10 | `temp_account` | 临时账号管理 | `1.0.0` | 停用 | 0 | Stage 3 | `app/plugins/temp_account` — 创建临时观影账号，密码定时自动更新并推送通知 |
| 11 | `tg_channel_monitor` | TG 频道监控补缺 | `1.0.0` | 启用 | 7 | Stage 2 | `app/plugins/tg_channel_monitor` — 监控公开 Telegram 频道，命中缺失管理、未完成求片或库内无资源时自动补齐（独立 state.db） |
| 12 | `user_backup` | 用户信息备份 | `1.1.0` | 启用 | 11 | Stage 3 | `app/plugins/user_backup` — 导出用户信息到 Excel，支持本地/WebDAV 备份、增量/覆盖恢复与定时备份（带路径遍历防护补丁） |
| 13 | `view_report` | 观影报告 | `1.0.0` | 启用 | 10 | Stage 3 | `app/plugins/view_report` — 自动生成日报/周报/月报/年报，支持自定义推送时间与报告内容（带管理/登录鉴权补丁） |
| 14 | `re0_to_fcloudpan` | 影巢→FCloudPan 转发（Overlay 已下线） | `overlay` | 停用 | 0 | Stage 3 (Retired) | `overlay/re0_to_fcloudpan_plugin.py` — Studio/FCloudPan 私人版已停用并移除注册，仅保留源码与 plugin_state 历史记录（另 plugin_state 中尚有已下线历史记录 calendar_missing_subscribe / fcloudpan） |

## 4. Overlay 扩展模块与非 OpenAPI 路由归属

| Overlay 模块 | 运行时路由数 | 迁移归属 | 关键路径与说明 |
|---|---:|---|---|
| `app.main` | 2 | Stage 1 | 静态目录挂载：`/static`、`/public` |
| `overlay.115_binding` | 30 | Stage 1 | 115 强制绑定门禁、扫码/Cookie 绑定会话、管理与用户侧 115 状态与播放拦截（`/api/115-binding/*`、`/api/manage/115-binding/*`、`/api/user/115-binding/*`、`/api/115-playback-guard`） |
| `overlay.dedupe_scan_patch` | 1 | Stage 3 | 去重结果加速补丁 `GET /api/dedupe/results` |
| `overlay.download_center_patches` | 4 | Stage 2 | 下载自动清理状态/历史/触发及假种检测接口 |
| `overlay.gaps_extensions` | 8 | Stage 2 | 缺集快捷导入、AI 导入、转存标记与元数据轻轮询（`/api/gaps/quick-import/*`、`/api/gaps/ai-import/*`、`/api/gaps/transfer-marks`、`/api/gaps/scan/meta`） |
| `overlay.momo_code_search` | 5 | Stage 3 | MOMO 番号搜索、积分付费墙解锁与一键推送 CloudDrive2→115（`/api/requests/code-search*`） |
| `overlay.notify_filter_patches` | 6 | Stage 2 | 媒体库入库通知白/黑名单与播放通知媒体库过滤配置 |
| `overlay.other` | 4 | Stage 3 | 其余零散补丁接口 |
| `overlay.portal_routes_patch` | 3 | Stage 1 | `/dashboard` -> `/` 重定向；`/request`、`/request_login` 在 10307/10308 分流 |
| `overlay.pwa_cache_reset_patch` | 1 | Stage 1 | `GET /sw.js` 旧版 Service Worker 清理 |
| `overlay.refiner_engine` | 73 | Stage 2 | 原生洗版与高级缺集子系统（`/refine*`、`/refiner-ui/*`、`/gaps/advanced`、`/refiner-static`、`/api/refiner/*`、接管的 `/api/gaps/*`） |
| `overlay.remediation_security` | 2 | Stage 1 | `GET /health`、`GET /ready` 探针（仅 10307 可达，10308 返回 404） |
| `overlay.request_patches` | 8 | Stage 2 | 求片快速入库/审批、HDHive 链接关联、Emby 库链接与管理端海报代理 |
| `overlay.scrape_history` | 12 | Stage 3 | Emby 刮削历史观测页 `/scrape-history` 与全套 `/api/scrape-history/*` 接口 |
| `overlay.transfer_settings_patch` | 3 | Stage 2 | 统一转存配置与连通性测试（`/api/system/transfer-settings*`） |
| `overlay.ui_integration` | 2 | Stage 1 | 动态注入脚本 `/api/manage/115-binding/ui.js`、`/api/user/115-binding/ui.js` |

## 5. 非 OpenAPI 页面/资源/隐藏 API 清单（`include_in_schema=False`）

| Method | Path | Kind | 模块 | 10308放行 | Stage | 说明 |
|---|---|---|---|---|---|---|
| `GET` | `/api/115-playback-guard` | `api` | `overlay.115_binding` | 否 | Stage 1 | 115 playback binding gate status check |
| `GET` | `/api/bot/library-block-notify/libraries` | `api` | `overlay.notify_filter_patches` | 否 | Stage 2 | Get library-new notification blocklist |
| `POST` | `/api/bot/library-block-notify/libraries` | `api` | `overlay.notify_filter_patches` | 否 | Stage 2 | Save library-new notification blocklist |
| `GET` | `/api/bot/library-notify/libraries` | `api` | `overlay.notify_filter_patches` | 否 | Stage 2 | Get library-new notification allowlist |
| `POST` | `/api/bot/library-notify/libraries` | `api` | `overlay.notify_filter_patches` | 否 | Stage 2 | Save library-new notification allowlist |
| `GET` | `/api/bot/playback-notify/libraries` | `api` | `overlay.notify_filter_patches` | 否 | Stage 2 | Get playback notification library filter |
| `POST` | `/api/bot/playback-notify/libraries` | `api` | `overlay.notify_filter_patches` | 否 | Stage 2 | Save playback notification library filter |
| `GET` | `/api/dedupe/results` | `api` | `overlay.dedupe_scan_patch` | 否 | Stage 3 | Patched dedupe scan results endpoint |
| `GET` | `/api/download-center/cleanup-history` | `api` | `overlay.download_center_patches` | 否 | Stage 2 | Download cleanup execution history |
| `POST` | `/api/download-center/cleanup-run` | `api` | `overlay.download_center_patches` | 否 | Stage 2 | Trigger manual download cleanup run |
| `GET` | `/api/download-center/cleanup-status` | `api` | `overlay.download_center_patches` | 否 | Stage 2 | Download cleanup scheduler status |
| `GET` | `/api/download-center/fake-seeds` | `api` | `overlay.download_center_patches` | 否 | Stage 2 | List detected fake/stalled seeds |
| `GET` | `/api/gaps/transfer-marks` | `api` | `overlay.gaps_extensions` | 否 | Stage 2 | Gap transfer mark records |
| `GET` | `/api/manage/115-binding/ui.js` | `asset` | `overlay.ui_integration` | 否 | Stage 1 | Admin 115 binding UI script injected into /users and /users_manage |
| `GET` | `/api/manage/requests/hdhive-links` | `api` | `overlay.request_patches` | 否 | Stage 2 | Get HDHive links attached to media request |
| `POST` | `/api/manage/requests/hdhive-links` | `api` | `overlay.request_patches` | 否 | Stage 2 | Save HDHive links for media request |
| `GET` | `/api/manage/requests/library-links` | `api` | `overlay.request_patches` | 否 | Stage 2 | Get Emby library links for requests |
| `GET` | `/api/manage/requests/poster/{media_type}/{tmdb_id}` | `api` | `overlay.request_patches` | 否 | Stage 2 | TMDB poster proxy for admin request table |
| `GET` | `/api/manage/requests/{tmdb_id}/{season}/quick-import-files` | `api` | `overlay.request_patches` | 否 | Stage 2 | Preview quick-import files for request season |
| `GET` | `/api/refiner/health` | `health` | `overlay.refiner_engine` | 否 | Stage 2 | Refiner subsystem health endpoint |
| `GET` | `/api/requests/code-search` | `api` | `overlay.momo_code_search` | 是 | Stage 3 | MOMO code search (metadata + masked magnet count) |
| `GET` | `/api/requests/code-search/cover` | `api` | `overlay.momo_code_search` | 是 | Stage 3 | MOMO code search cover image proxy |
| `POST` | `/api/requests/code-search/push` | `api` | `overlay.momo_code_search` | 是 | Stage 3 | Push unlocked magnet to MOMO CloudDrive2->115 |
| `POST` | `/api/requests/code-search/unlock` | `api` | `overlay.momo_code_search` | 是 | Stage 3 | Spend points to unlock magnets for a code |
| `GET` | `/api/requests/code-search/unlock-state` | `api` | `overlay.momo_code_search` | 是 | Stage 3 | Check user unlock state for a code |
| `POST` | `/api/requests/quick-transfer` | `api` | `overlay.request_patches` | 是 | Stage 2 | Quick-import transfer from request page |
| `GET` | `/api/system/transfer-settings` | `api` | `overlay.transfer_settings_patch` | 否 | Stage 2 | Get unified transfer settings (115/CD2/CMS/MP) |
| `POST` | `/api/system/transfer-settings` | `api` | `overlay.transfer_settings_patch` | 否 | Stage 2 | Save unified transfer settings |
| `POST` | `/api/system/transfer-settings/test` | `api` | `overlay.transfer_settings_patch` | 否 | Stage 2 | Test transfer backend connectivity |
| `GET` | `/api/user/115-binding/login-reminder` | `api` | `overlay.115_binding` | 是 | Stage 1 | Community 115 binding login reminder banner check |
| `GET` | `/api/user/115-binding/ui.js` | `asset` | `overlay.ui_integration` | 是 | Stage 1 | User 115 binding UI script injected into /request |
| `GET` | `/dashboard` | `redirect` | `overlay.portal_routes_patch` | 否 | Stage 1 | Redirect /dashboard -> / (307) |
| `GET` | `/gaps/advanced` | `page` | `overlay.refiner_engine` | 否 | Stage 2 | Advanced gaps management HTML page |
| `GET` | `/health` | `health` | `overlay.remediation_security` | 否 | Stage 1 | Liveness probe (SQLite SELECT 1) |
| `MOUNT` | `/public` | `mount` | `app.main` | 否 | Stage 3 | StaticFiles mount (/workspace/public) |
| `GET` | `/ready` | `health` | `overlay.remediation_security` | 否 | Stage 1 | Readiness probe (SQLite + Emby /System/Info/Public 60s cache) |
| `GET` | `/refine` | `page` | `overlay.refiner_engine` | 否 | Stage 2 | Media Refiner main dashboard HTML |
| `GET` | `/refine/config` | `page` | `overlay.refiner_engine` | 否 | Stage 2 | Media Refiner config page HTML |
| `GET` | `/refine/history` | `page` | `overlay.refiner_engine` | 否 | Stage 2 | Media Refiner history page HTML |
| `GET` | `/refine/items` | `page` | `overlay.refiner_engine` | 否 | Stage 2 | Media Refiner items page HTML |
| `MOUNT` | `/refiner-static` | `mount` | `overlay.refiner_engine` | 否 | Stage 2 | StaticFiles mount (/workspace/overlay/refiner_engine/static) |
| `GET` | `/refiner-ui/config` | `page` | `overlay.refiner_engine` | 否 | Stage 2 | Refiner config UI alias |
| `GET` | `/refiner-ui/history` | `page` | `overlay.refiner_engine` | 否 | Stage 2 | Refiner history UI alias |
| `GET` | `/refiner-ui/items` | `page` | `overlay.refiner_engine` | 否 | Stage 2 | Refiner items UI alias |
| `GET` | `/refiner-ui/plans` | `page` | `overlay.refiner_engine` | 否 | Stage 2 | Refiner plans UI alias |
| `GET` | `/request` | `page` | `overlay.portal_routes_patch` | 是 | Stage 1 | User portal request page (on 10308) or redirect to portal base (on 10307) |
| `GET` | `/request_login` | `page` | `overlay.portal_routes_patch` | 是 | Stage 1 | User portal login page (on 10308) or redirect to portal base (on 10307) |
| `GET` | `/scrape-history` | `page` | `overlay.scrape_history` | 否 | Stage 3 | Emby scrape history admin HTML page |
| `GET` | `/scrape-history-assets/{name}` | `asset` | `overlay.scrape_history` | 否 | Stage 3 | Scrape history static JS/CSS asset |
| `MOUNT` | `/static` | `mount` | `app.main` | 是 | Stage 3 | StaticFiles mount (/workspace/static) |
| `GET` | `/sw.js` | `asset` | `overlay.pwa_cache_reset_patch` | 是 | Stage 3 | Legacy PWA service worker reset script |

