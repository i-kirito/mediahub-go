# MediaHub-Go Stage 0 数据库 Schema 与双库归并映射表

> 审计时间：2026-12-15 | 导出方式：严格只读 URI (`mode=ro`) 仅导出 `sqlite_master` DDL 与 `COUNT(*)` 行数，**零业务行数据导出**。完整建表与索引 SQL 见同目录 `db-schemas.sql`。

## 1. 数据库总览与存储体量

| 分组 | 源库名称 | 容器路径 | 文件大小 | 表数 | 总行数 | 归并目标策略 |
|---|---|---|---:|---:|---:|---|
| `core` | `mediahub.db` | `/workspace/data/mediahub.db` | 127.25 MB | 122 | 150,278 | 拆分归并：核心状态留 `mediahub.db`，日志/审计/缓存迁 `telemetry.db` |
| `aux` | `mediahub-115-gates.sqlite3` | `/workspace/data/mediahub-115-gates.sqlite3` | 56.0 KB | 2 | 9 | 并入 `mediahub.db`（强一致门禁/草稿状态） |
| `aux` | `mediahub-115-gates.sqlite3.playback.sqlite3` | `/workspace/data/mediahub-115-gates.sqlite3.playback.sqlite3` | 12.0 KB | 1 | 2 | 并入 `mediahub.db`（强一致门禁/草稿状态） |
| `aux` | `cms-115-health.sqlite3` | `/workspace/data/cms-115-health.sqlite3` | 12.0 KB | 1 | 20 | 迁入 `telemetry.db`（高写/日志/作业/健康态，启用 TTL 轮转） |
| `aux` | `gaps-quick-import.sqlite3` | `/workspace/data/gaps-quick-import.sqlite3` | 44.0 KB | 1 | 30 | 迁入 `telemetry.db`（高写/日志/作业/健康态，启用 TTL 轮转） |
| `aux` | `gaps-ai-import.sqlite3` | `/workspace/data/gaps-ai-import.sqlite3` | 16.0 KB | 1 | 0 | 迁入 `telemetry.db`（高写/日志/作业/健康态，启用 TTL 轮转） |
| `aux` | `request-ai-assistant.sqlite3` | `/workspace/data/request-ai-assistant.sqlite3` | 1.02 MB | 4 | 75 | 按表拆分：配置/规则/实体进 `mediahub.db`，流水/日志/缓存进 `telemetry.db` |
| `aux` | `download-cleanup.sqlite3` | `/workspace/data/download-cleanup.sqlite3` | 1.49 MB | 3 | 3,817 | 迁入 `telemetry.db`（高写/日志/作业/健康态，启用 TTL 轮转） |
| `aux` | `ep_library_notification_deletes.sqlite3` | `/workspace/data/ep_library_notification_deletes.sqlite3` | 76.0 KB | 1 | 7 | 迁入 `telemetry.db`（高写/日志/作业/健康态，启用 TTL 轮转） |
| `aux` | `emby-scrape-history.sqlite3` | `/workspace/data/emby-scrape-history.sqlite3` | 794.43 MB | 7 | 1,676,593 | 迁入 `telemetry.db`（795MB 最大膨胀源，必须加 TTL/压缩） |
| `aux` | `app/data/quark115/jobs.db` | `/workspace/app/data/quark115/jobs.db` | 76.0 KB | 2 | 116 | 迁入 `telemetry.db`（高写/日志/作业/健康态，启用 TTL 轮转） |
| `aux` | `app/data/tg_channel_monitor/state.db` | `/workspace/app/data/tg_channel_monitor/state.db` | 260.0 KB | 4 | 185 | 按表拆分：配置/规则/实体进 `mediahub.db`，流水/日志/缓存进 `telemetry.db` |
| `aux` | `tg115-cid-drafts.sqlite3` | `/workspace/data/tg115-cid-drafts.sqlite3` | 12.0 KB | 1 | 4 | 并入 `mediahub.db`（强一致门禁/草稿状态） |
| `extra_active` | `refiner/refiner.db` | `/workspace/data/refiner/refiner.db` | 27.67 MB | 15 | 29,014 | 按表拆分：配置/规则/实体进 `mediahub.db`，流水/日志/缓存进 `telemetry.db` |
| `extra_active` | `app/data/metadata_translate/translations.sqlite3` | `/workspace/app/data/metadata_translate/translations.sqlite3` | 1.35 MB | 3 | 3,183 | 按表拆分：配置/规则/实体进 `mediahub.db`，流水/日志/缓存进 `telemetry.db` |
| `extra_active` | `playback.db` | `/workspace/data/playback.db` | 2.72 MB | 1 | 15,265 | 迁入 `telemetry.db`（高写/日志/作业/健康态，启用 TTL 轮转） |
| `extra_active` | `playback-reporting.snapshot.db` | `/workspace/data/playback-reporting.snapshot.db` | 3.54 MB | 20 | 9,983 | 保持外部只读（Emby 30s 原子快照，不写回自管主库） |

- **必审 13 库（`core` 1 + `aux` 12）合计**：**150 张业务表**，总计 **1,831,136 行**。
- **额外发现活跃 4 库（`extra_active`：`refiner.db`、`translations.sqlite3`、`playback.db`、`playback-reporting.snapshot.db`）合计**：**39 张业务表**，总计 **57,445 行**。
- **全量活跃 17 库合计**：**189 张业务表**，总计 **1,888,581 行**。
- **与 `db-schemas.sql` DDL 计数核对说明**：
  - `db-schemas.sql` 共导出 **190 条 `CREATE TABLE` 语句** = **189 张业务表** + **1 张 SQLite 内部统计表 `sqlite_stat1`**（位于 `playback-reporting.snapshot.db`，由 SQLite `ANALYZE` 自动维护）；本归并映射表已显式排除 SQLite 内部系统表 `sqlite_stat1`。
  - `db-schemas.sql` 共导出 **100 条索引 DDL** = **93 条普通索引 (`CREATE INDEX`)** + **7 条唯一索引 (`CREATE UNIQUE INDEX`)**。
- **历史空残留库（不迁移，可归档清理）**：`quark115-jobs.db` (2 表 0 行)、`emby-pulse-115-gates.sqlite3` (2 表 0 行)，以及 0B 占位空文件（`emby_pulse.db`、`app.db`、`gate.sqlite3`、`system.db`、`refiner.db` 根目录空文件）。

## 2. 目标库归属统计（Go 双库架构 `mediahub.db` + `telemetry.db`）

| 目标归属 | 表数量 | 架构原则 |
|---|---:|---|
| `external-readonly (Emby snapshot)` | **20** | Emby `playback_reporting.db` 30 秒原子只读快照，仅查询不写入 |
| `mediahub.db` | **119** | 低频高价值强一致业务状态（WAL + 单写队列 + 定期在线备份） |
| `telemetry.db` | **50** | 高频日志/审计/抓取历史/作业流水/缓存（独立 WAL 文件 + 定时 TTL 轮转 + 防止写锁拖慢主库） |

- 需要 TTL 轮转的表：**54 张**；常驻无 TTL 的表：**135 张**。

## 3. 必审 13 库逐表映射清册（150 张表）

| 源库 | 表名 | 当前行数 | 目标库 | 是否需要 TTL 轮转 |
|---|---|---:|---|---|
| `mediahub.db` | `UserList` | 0 | `mediahub.db` | 否（核心业务/配置状态） |
| `mediahub.db` | `announcement_reads` | 27 | `mediahub.db` | 否（核心业务/配置状态） |
| `mediahub.db` | `announcements` | 1 | `mediahub.db` | 否（核心业务状态） |
| `mediahub.db` | `api_tokens` | 0 | `mediahub.db` | 否（核心业务状态） |
| `mediahub.db` | `audit_logs` | 1,526 | `telemetry.db` | 是（建议 90 天 TTL） |
| `mediahub.db` | `bot_notify_mutes` | 1 | `mediahub.db` | 否（核心业务/配置状态） |
| `mediahub.db` | `calendar_missing_subscribe_runs` | 1,280 | `mediahub.db` | 否（核心业务/配置状态） |
| `mediahub.db` | `calendar_missing_subscribe_state` | 1 | `mediahub.db` | 否（核心业务/配置状态） |
| `mediahub.db` | `calendar_notify_config` | 1 | `mediahub.db` | 否（核心业务/配置状态） |
| `mediahub.db` | `client_blacklist` | 0 | `mediahub.db` | 否（核心业务/配置状态） |
| `mediahub.db` | `client_whitelist` | 0 | `mediahub.db` | 否（核心业务/配置状态） |
| `mediahub.db` | `code_search_pushes` | 3 | `mediahub.db` | 否（核心业务/配置状态） |
| `mediahub.db` | `code_search_unlocks` | 6 | `mediahub.db` | 否（核心业务状态） |
| `mediahub.db` | `dashboard_layout` | 2 | `mediahub.db` | 否（核心业务/配置状态） |
| `mediahub.db` | `dedupe_config` | 0 | `mediahub.db` | 否（核心业务/配置状态） |
| `mediahub.db` | `dedupe_results` | 0 | `mediahub.db` | 否（核心业务/配置状态） |
| `mediahub.db` | `dedupe_whitelist` | 0 | `mediahub.db` | 否（核心业务/配置状态） |
| `mediahub.db` | `download_clients` | 1 | `mediahub.db` | 否（核心业务状态） |
| `mediahub.db` | `download_task_events` | 1 | `telemetry.db` | 是（建议 30~90 天 TTL） |
| `mediahub.db` | `download_task_links` | 2 | `mediahub.db` | 否（核心业务/配置状态） |
| `mediahub.db` | `download_traffic_samples` | 29,600 | `mediahub.db` | 否（核心业务/配置状态） |
| `mediahub.db` | `emby_restart_history` | 105 | `telemetry.db` | 是（建议 90 天 TTL） |
| `mediahub.db` | `ep_calendar_series` | 54,459 | `mediahub.db` | 否（核心业务/配置状态） |
| `mediahub.db` | `ep_calendar_weeks` | 11 | `mediahub.db` | 否（核心业务/配置状态） |
| `mediahub.db` | `frontend_events` | 136 | `telemetry.db` | 是（建议 30~90 天 TTL） |
| `mediahub.db` | `gap_config` | 3 | `mediahub.db` | 否（核心业务/配置状态） |
| `mediahub.db` | `gap_perfect_series` | 3,738 | `mediahub.db` | 否（核心业务/配置状态） |
| `mediahub.db` | `gap_records` | 54 | `mediahub.db` | 否（核心业务/配置状态） |
| `mediahub.db` | `gap_scan_cache` | 1 | `telemetry.db` | 是（建议 90 天 TTL） |
| `mediahub.db` | `gap_series_settings` | 2 | `mediahub.db` | 否（核心业务/配置状态） |
| `mediahub.db` | `hdhive_account_cache` | 4 | `telemetry.db` | 是（建议 90 天 TTL） |
| `mediahub.db` | `hdhive_accounts` | 1 | `mediahub.db` | 否（核心业务/配置状态） |
| `mediahub.db` | `hdhive_checkin_history` | 106 | `telemetry.db` | 是（建议 90 天 TTL） |
| `mediahub.db` | `hdhive_oauth_states` | 5 | `mediahub.db` | 否（核心业务/配置状态） |
| `mediahub.db` | `hdhive_request_links` | 149 | `mediahub.db` | 否（核心业务/配置状态） |
| `mediahub.db` | `hdhive_unlock_jobs` | 816 | `mediahub.db` | 否（核心业务/配置状态） |
| `mediahub.db` | `insight_ignores` | 15 | `mediahub.db` | 否（核心业务/配置状态） |
| `mediahub.db` | `invitations` | 8 | `mediahub.db` | 否（核心业务状态） |
| `mediahub.db` | `keep_alive_violations` | 0 | `mediahub.db` | 否（核心业务/配置状态） |
| `mediahub.db` | `local_users` | 2 | `mediahub.db` | 否（核心业务状态） |
| `mediahub.db` | `login_failures` | 0 | `telemetry.db` | 是（建议 30~90 天 TTL） |
| `mediahub.db` | `lottery_results` | 90 | `mediahub.db` | 否（核心业务/配置状态） |
| `mediahub.db` | `lottery_tickets` | 0 | `mediahub.db` | 否（核心业务/配置状态） |
| `mediahub.db` | `lottery_winners` | 0 | `mediahub.db` | 否（核心业务/配置状态） |
| `mediahub.db` | `media_feedback` | 4 | `mediahub.db` | 否（核心业务/配置状态） |
| `mediahub.db` | `media_request_events` | 1,479 | `telemetry.db` | 是（建议 30~90 天 TTL） |
| `mediahub.db` | `media_requests` | 283 | `mediahub.db` | 否（核心业务状态） |
| `mediahub.db` | `msg_conversations` | 23 | `mediahub.db` | 否（核心业务/配置状态） |
| `mediahub.db` | `msg_items` | 26 | `mediahub.db` | 否（核心业务/配置状态） |
| `mediahub.db` | `msg_notify_block` | 0 | `mediahub.db` | 否（核心业务/配置状态） |
| `mediahub.db` | `notification_deliveries` | 5,006 | `mediahub.db` | 否（核心业务/配置状态） |
| `mediahub.db` | `notify_msg_links` | 94 | `mediahub.db` | 否（核心业务/配置状态） |
| `mediahub.db` | `notify_mutes` | 0 | `mediahub.db` | 否（核心业务/配置状态） |
| `mediahub.db` | `notify_rules` | 4 | `mediahub.db` | 否（核心业务状态） |
| `mediahub.db` | `pk_invitations` | 0 | `mediahub.db` | 否（核心业务/配置状态） |
| `mediahub.db` | `pk_logs` | 0 | `telemetry.db` | 是（建议 30~90 天 TTL） |
| `mediahub.db` | `plugin_logs` | 18,479 | `telemetry.db` | 是（强烈建议 30~90 天 TTL；当前 18,479 行） |
| `mediahub.db` | `plugin_state` | 14 | `mediahub.db` | 否（核心业务状态） |
| `mediahub.db` | `point_checkin_streak` | 23 | `mediahub.db` | 否（核心业务/配置状态） |
| `mediahub.db` | `point_config` | 107 | `mediahub.db` | 否（核心业务状态） |
| `mediahub.db` | `point_logs` | 415 | `telemetry.db` | 是（建议 90 天 TTL） |
| `mediahub.db` | `point_red_packet_logs` | 0 | `telemetry.db` | 是（建议 30~90 天 TTL） |
| `mediahub.db` | `point_red_packets` | 0 | `mediahub.db` | 否（核心业务/配置状态） |
| `mediahub.db` | `point_redemptions` | 0 | `mediahub.db` | 否（核心业务/配置状态） |
| `mediahub.db` | `point_rob_logs` | 15 | `telemetry.db` | 是（建议 30~90 天 TTL） |
| `mediahub.db` | `point_transfer_logs` | 0 | `telemetry.db` | 是（建议 90 天 TTL） |
| `mediahub.db` | `pwa_config` | 0 | `mediahub.db` | 否（核心业务/配置状态） |
| `mediahub.db` | `rate_limit_records` | 1 | `telemetry.db` | 是（建议 90 天 TTL） |
| `mediahub.db` | `renewal_code_receipts` | 0 | `mediahub.db` | 否（核心业务/配置状态） |
| `mediahub.db` | `request_auto_jobs` | 224 | `mediahub.db` | 否（核心业务/配置状态） |
| `mediahub.db` | `request_auto_settings` | 1 | `mediahub.db` | 否（核心业务/配置状态） |
| `mediahub.db` | `request_overdue_auto_checks` | 0 | `mediahub.db` | 否（核心业务/配置状态） |
| `mediahub.db` | `request_overdue_auto_runs` | 0 | `mediahub.db` | 否（核心业务/配置状态） |
| `mediahub.db` | `request_quick_approvals` | 57 | `mediahub.db` | 否（核心业务/配置状态） |
| `mediahub.db` | `request_users` | 286 | `mediahub.db` | 否（核心业务/配置状态） |
| `mediahub.db` | `risk_logs` | 4 | `telemetry.db` | 是（建议 90 天 TTL） |
| `mediahub.db` | `scratch_card_slots` | 0 | `mediahub.db` | 否（核心业务/配置状态） |
| `mediahub.db` | `scratch_cards` | 0 | `mediahub.db` | 否（核心业务/配置状态） |
| `mediahub.db` | `season_poster_cache` | 0 | `telemetry.db` | 是（建议 90 天 TTL） |
| `mediahub.db` | `season_poster_logs` | 0 | `telemetry.db` | 是（建议 30~90 天 TTL） |
| `mediahub.db` | `sessions` | 6,247 | `mediahub.db` | 否（核心业务状态） |
| `mediahub.db` | `smart_collection_items` | 0 | `mediahub.db` | 否（核心业务/配置状态） |
| `mediahub.db` | `smart_collection_sync_logs` | 0 | `telemetry.db` | 是（建议 90 天 TTL） |
| `mediahub.db` | `smart_collections` | 0 | `mediahub.db` | 否（核心业务状态） |
| `mediahub.db` | `studio_checkin_runs` | 2 | `mediahub.db` | 否（核心业务/配置状态） |
| `mediahub.db` | `studio_forward_jobs` | 68 | `mediahub.db` | 否（核心业务/配置状态） |
| `mediahub.db` | `studio_rss_items` | 200 | `mediahub.db` | 否（核心业务/配置状态） |
| `mediahub.db` | `studio_rss_runs` | 3 | `mediahub.db` | 否（核心业务/配置状态） |
| `mediahub.db` | `studio_rss_schedule` | 3 | `mediahub.db` | 否（核心业务/配置状态） |
| `mediahub.db` | `studio_tg_channels` | 2 | `mediahub.db` | 否（核心业务/配置状态） |
| `mediahub.db` | `studio_tg_claims` | 23 | `mediahub.db` | 否（核心业务/配置状态） |
| `mediahub.db` | `studio_tg_items` | 24 | `mediahub.db` | 否（核心业务/配置状态） |
| `mediahub.db` | `studio_tg_migrations` | 1 | `mediahub.db` | 否（核心业务/配置状态） |
| `mediahub.db` | `studio_tg_source_migrations` | 1 | `mediahub.db` | 否（核心业务/配置状态） |
| `mediahub.db` | `sys_dashboard` | 0 | `mediahub.db` | 否（核心业务/配置状态） |
| `mediahub.db` | `sys_license` | 1 | `mediahub.db` | 否（核心业务状态） |
| `mediahub.db` | `sys_notifications` | 1,959 | `mediahub.db` | 否（核心业务/配置状态） |
| `mediahub.db` | `task_config` | 1 | `mediahub.db` | 否（核心业务/配置状态） |
| `mediahub.db` | `task_translations` | 0 | `mediahub.db` | 否（核心业务/配置状态） |
| `mediahub.db` | `temp_account_password_history` | 0 | `telemetry.db` | 是（建议 90 天 TTL） |
| `mediahub.db` | `temp_accounts` | 0 | `mediahub.db` | 否（核心业务状态） |
| `mediahub.db` | `tg_bot_users` | 19 | `mediahub.db` | 否（核心业务/配置状态） |
| `mediahub.db` | `tg_channel_bindings` | 2 | `mediahub.db` | 否（核心业务/配置状态） |
| `mediahub.db` | `tg_rebind_requests` | 2 | `mediahub.db` | 否（核心业务/配置状态） |
| `mediahub.db` | `tg_reg_logs` | 9 | `telemetry.db` | 是（建议 30~90 天 TTL） |
| `mediahub.db` | `tg_user_bindings` | 18 | `mediahub.db` | 否（核心业务/配置状态） |
| `mediahub.db` | `tg_user_blacklist` | 0 | `mediahub.db` | 否（核心业务/配置状态） |
| `mediahub.db` | `tv_calendar_cache` | 4,185 | `telemetry.db` | 是（建议 90 天 TTL） |
| `mediahub.db` | `tv_calendar_refresh_receipts` | 8 | `mediahub.db` | 否（核心业务/配置状态） |
| `mediahub.db` | `tv_calendar_sync_state` | 0 | `mediahub.db` | 否（核心业务/配置状态） |
| `mediahub.db` | `tv_series_status` | 5,247 | `mediahub.db` | 否（核心业务/配置状态） |
| `mediahub.db` | `user_achievement_unlocks` | 60 | `mediahub.db` | 否（核心业务/配置状态） |
| `mediahub.db` | `user_audit_logs` | 51 | `telemetry.db` | 是（建议 90 天 TTL） |
| `mediahub.db` | `user_health_snapshots` | 3,266 | `telemetry.db` | 是（建议 90 天 TTL） |
| `mediahub.db` | `user_mutes` | 0 | `mediahub.db` | 否（核心业务/配置状态） |
| `mediahub.db` | `user_operations_alert_state` | 62 | `mediahub.db` | 否（核心业务/配置状态） |
| `mediahub.db` | `user_operations_settings` | 0 | `mediahub.db` | 否（核心业务/配置状态） |
| `mediahub.db` | `user_operations_views` | 0 | `mediahub.db` | 否（核心业务/配置状态） |
| `mediahub.db` | `user_tags` | 0 | `mediahub.db` | 否（核心业务/配置状态） |
| `mediahub.db` | `users_meta` | 34 | `mediahub.db` | 否（核心业务/配置状态） |
| `mediahub.db` | `webhook_dispatches` | 5,000 | `mediahub.db` | 否（核心业务/配置状态） |
| `mediahub.db` | `webhook_events` | 5,078 | `telemetry.db` | 是（建议 30~90 天 TTL） |
| `mediahub-115-gates.sqlite3` | `gate_notification_state` | 0 | `mediahub.db` | 否（核心 115 门禁/播放限制/CID 草稿强一致状态；仅过期草稿/令牌惰性清理） |
| `mediahub-115-gates.sqlite3` | `gate_records` | 9 | `mediahub.db` | 否（核心 115 门禁/播放限制/CID 草稿强一致状态；仅过期草稿/令牌惰性清理） |
| `mediahub-115-gates.sqlite3.playback.sqlite3` | `playback_modes` | 2 | `mediahub.db` | 否（核心 115 门禁/播放限制/CID 草稿强一致状态；仅过期草稿/令牌惰性清理） |
| `cms-115-health.sqlite3` | `binding_health` | 20 | `telemetry.db` | 是（建议 30 天 TTL；115 绑定健康巡检状态/事件） |
| `gaps-quick-import.sqlite3` | `jobs` | 30 | `telemetry.db` | 是（建议 30 天 TTL；缺集快捷/AI 导入任务记录） |
| `gaps-ai-import.sqlite3` | `ai_jobs` | 0 | `telemetry.db` | 是（建议 30 天 TTL；缺集快捷/AI 导入任务记录） |
| `request-ai-assistant.sqlite3` | `ai_analyses` | 58 | `mediahub.db` | 是（建议 90~180 天 TTL 归档旧对话，配置/索引保留） |
| `request-ai-assistant.sqlite3` | `ai_delete_approvals` | 0 | `mediahub.db` | 是（建议 90~180 天 TTL 归档旧对话，配置/索引保留） |
| `request-ai-assistant.sqlite3` | `ai_transfer_jobs` | 2 | `mediahub.db` | 是（建议 90~180 天 TTL 归档旧对话，配置/索引保留） |
| `request-ai-assistant.sqlite3` | `ai_transfer_plans` | 15 | `mediahub.db` | 是（建议 90~180 天 TTL 归档旧对话，配置/索引保留） |
| `download-cleanup.sqlite3` | `cleanup_runs` | 2,948 | `telemetry.db` | 是（建议 30~90 天 TTL；下载清理流水与决策日志） |
| `download-cleanup.sqlite3` | `history` | 721 | `telemetry.db` | 是（建议 30~90 天 TTL；下载清理流水与决策日志） |
| `download-cleanup.sqlite3` | `observations` | 148 | `telemetry.db` | 是（建议 30~90 天 TTL；下载清理流水与决策日志） |
| `ep_library_notification_deletes.sqlite3` | `library_notification_deletes` | 7 | `telemetry.db` | 是（建议 7~14 天 TTL；已删除入库通知防重复队列） |
| `emby-scrape-history.sqlite3` | `bulk_items` | 0 | `telemetry.db` | 是（建议 30 天 TTL；批量作业记录） |
| `emby-scrape-history.sqlite3` | `bulk_runs` | 0 | `telemetry.db` | 是（建议 30 天 TTL；批量作业记录） |
| `emby-scrape-history.sqlite3` | `events` | 1,347,898 | `telemetry.db` | 是（强烈建议 30~90 天 TTL 或按 item 压缩；当前库 795MB / 167.6万行） |
| `emby-scrape-history.sqlite3` | `history_episode_totals` | 5,104 | `telemetry.db` | 是（强烈建议 30~90 天 TTL 或按 item 压缩；当前库 795MB / 167.6万行） |
| `emby-scrape-history.sqlite3` | `jobs` | 2 | `telemetry.db` | 是（强烈建议 30~90 天 TTL 或按 item 压缩；当前库 795MB / 167.6万行） |
| `emby-scrape-history.sqlite3` | `meta` | 9 | `telemetry.db` | 是（强烈建议 30~90 天 TTL 或按 item 压缩；当前库 795MB / 167.6万行） |
| `emby-scrape-history.sqlite3` | `observations` | 323,580 | `telemetry.db` | 是（强烈建议 30~90 天 TTL 或按 item 压缩；当前库 795MB / 167.6万行） |
| `app/data/quark115/jobs.db` | `items` | 103 | `telemetry.db` | 是（建议 30~60 天 TTL；夸克→115 转存异步任务记录） |
| `app/data/quark115/jobs.db` | `jobs` | 13 | `telemetry.db` | 是（建议 30~60 天 TTL；夸克→115 转存异步任务记录） |
| `app/data/tg_channel_monitor/state.db` | `channels` | 2 | `mediahub.db` | 否（频道监控规则与游标状态） |
| `app/data/tg_channel_monitor/state.db` | `messages` | 171 | `telemetry.db` | 是（建议 30~60 天 TTL；频道消息去重与命中流水） |
| `app/data/tg_channel_monitor/state.db` | `meta` | 1 | `mediahub.db` | 否（频道监控规则与游标状态） |
| `app/data/tg_channel_monitor/state.db` | `movie_jobs` | 11 | `mediahub.db` | 否（频道监控规则与游标状态） |
| `tg115-cid-drafts.sqlite3` | `drafts` | 4 | `mediahub.db` | 否（核心 115 门禁/播放限制/CID 草稿强一致状态；仅过期草稿/令牌惰性清理） |

## 4. 额外活跃 4 库逐表映射清册（39 张表，供 Stage 2/3 对齐）

| 源库 | 表名 | 当前行数 | 目标库 | 是否需要 TTL 轮转 |
|---|---|---:|---|---|
| `refiner/refiner.db` | `download_tasks` | 0 | `mediahub.db` | 否（洗版订阅规则、待审核队列与忽略清单） |
| `refiner/refiner.db` | `gap_auto_fill_jobs` | 927 | `mediahub.db` | 否（洗版订阅规则、待审核队列与忽略清单） |
| `refiner/refiner.db` | `gap_download_bindings` | 328 | `mediahub.db` | 否（洗版订阅规则、待审核队列与忽略清单） |
| `refiner/refiner.db` | `gap_ignores` | 170 | `mediahub.db` | 否（洗版订阅规则、待审核队列与忽略清单） |
| `refiner/refiner.db` | `gap_scan_cache` | 1 | `telemetry.db` | 是（建议 30~90 天 TTL；洗版扫描缓存/执行计划/历史） |
| `refiner/refiner.db` | `gap_transfer_marks` | 826 | `mediahub.db` | 否（洗版订阅规则、待审核队列与忽略清单） |
| `refiner/refiner.db` | `ignore_items` | 0 | `mediahub.db` | 否（洗版订阅规则、待审核队列与忽略清单） |
| `refiner/refiner.db` | `quality_cache` | 1 | `telemetry.db` | 是（建议 30~90 天 TTL；洗版扫描缓存/执行计划/历史） |
| `refiner/refiner.db` | `rejected_results` | 263 | `mediahub.db` | 否（洗版订阅规则、待审核队列与忽略清单） |
| `refiner/refiner.db` | `scan_config` | 5 | `telemetry.db` | 是（建议 30~90 天 TTL；洗版扫描缓存/执行计划/历史） |
| `refiner/refiner.db` | `subscribe_ignore` | 150 | `mediahub.db` | 否（洗版订阅规则、待审核队列与忽略清单） |
| `refiner/refiner.db` | `subscribe_logs` | 25,906 | `telemetry.db` | 是（建议 30~90 天 TTL；洗版扫描缓存/执行计划/历史） |
| `refiner/refiner.db` | `subscribe_reviews` | 402 | `mediahub.db` | 否（洗版订阅规则、待审核队列与忽略清单） |
| `refiner/refiner.db` | `subscribe_rules` | 2 | `mediahub.db` | 否（洗版订阅规则、待审核队列与忽略清单） |
| `refiner/refiner.db` | `upgrade_plans` | 33 | `telemetry.db` | 是（建议 30~90 天 TTL；洗版扫描缓存/执行计划/历史） |
| `app/data/metadata_translate/translations.sqlite3` | `cache` | 52 | `mediahub.db` | 否（翻译结果与原文持久映射） |
| `app/data/metadata_translate/translations.sqlite3` | `jobs` | 123 | `telemetry.db` | 是（建议 30 天 TTL） |
| `app/data/metadata_translate/translations.sqlite3` | `state` | 3,008 | `mediahub.db` | 否（翻译结果与原文持久映射） |
| `playback.db` | `PlaybackActivity` | 15,265 | `telemetry.db` | 是（建议 180~365 天 TTL；历史播放缓存副本） |
| `playback-reporting.snapshot.db` | `PlaybackActivity` | 9,983 | `external-readonly (Emby snapshot)` | 否（Emby 源只读 30s 覆盖快照） |
| `playback-reporting.snapshot.db` | `UserList` | 0 | `external-readonly (Emby snapshot)` | 否（Emby 源只读 30s 覆盖快照） |
| `playback-reporting.snapshot.db` | `gap_records` | 0 | `external-readonly (Emby snapshot)` | 否（Emby 源只读 30s 覆盖快照） |
| `playback-reporting.snapshot.db` | `insight_ignores` | 0 | `external-readonly (Emby snapshot)` | 否（Emby 源只读 30s 覆盖快照） |
| `playback-reporting.snapshot.db` | `invitations` | 0 | `external-readonly (Emby snapshot)` | 否（Emby 源只读 30s 覆盖快照） |
| `playback-reporting.snapshot.db` | `media_requests` | 0 | `external-readonly (Emby snapshot)` | 否（Emby 源只读 30s 覆盖快照） |
| `playback-reporting.snapshot.db` | `plugin_state` | 0 | `external-readonly (Emby snapshot)` | 否（Emby 源只读 30s 覆盖快照） |
| `playback-reporting.snapshot.db` | `point_config` | 0 | `external-readonly (Emby snapshot)` | 否（Emby 源只读 30s 覆盖快照） |
| `playback-reporting.snapshot.db` | `point_logs` | 0 | `external-readonly (Emby snapshot)` | 否（Emby 源只读 30s 覆盖快照） |
| `playback-reporting.snapshot.db` | `request_users` | 0 | `external-readonly (Emby snapshot)` | 否（Emby 源只读 30s 覆盖快照） |
| `playback-reporting.snapshot.db` | `risk_logs` | 0 | `external-readonly (Emby snapshot)` | 否（Emby 源只读 30s 覆盖快照） |
| `playback-reporting.snapshot.db` | `sys_dashboard` | 0 | `external-readonly (Emby snapshot)` | 否（Emby 源只读 30s 覆盖快照） |
| `playback-reporting.snapshot.db` | `sys_license` | 0 | `external-readonly (Emby snapshot)` | 否（Emby 源只读 30s 覆盖快照） |
| `playback-reporting.snapshot.db` | `sys_notifications` | 0 | `external-readonly (Emby snapshot)` | 否（Emby 源只读 30s 覆盖快照） |
| `playback-reporting.snapshot.db` | `tg_rebind_requests` | 0 | `external-readonly (Emby snapshot)` | 否（Emby 源只读 30s 覆盖快照） |
| `playback-reporting.snapshot.db` | `tg_reg_logs` | 0 | `external-readonly (Emby snapshot)` | 否（Emby 源只读 30s 覆盖快照） |
| `playback-reporting.snapshot.db` | `tg_user_bindings` | 0 | `external-readonly (Emby snapshot)` | 否（Emby 源只读 30s 覆盖快照） |
| `playback-reporting.snapshot.db` | `tg_user_blacklist` | 0 | `external-readonly (Emby snapshot)` | 否（Emby 源只读 30s 覆盖快照） |
| `playback-reporting.snapshot.db` | `tv_calendar_cache` | 0 | `external-readonly (Emby snapshot)` | 否（Emby 源只读 30s 覆盖快照） |
| `playback-reporting.snapshot.db` | `users_meta` | 0 | `external-readonly (Emby snapshot)` | 否（Emby 源只读 30s 覆盖快照） |

## 5. Top 15 高行数热点表（TTL 优先治理对象）

| 排名 | 源库 | 表名 | 当前行数 | 目标库 | 建议 TTL 策略 |
|---:|---|---|---:|---|---|
| 1 | `emby-scrape-history.sqlite3` | `events` | **1,347,898** | `telemetry.db` | 是（强烈建议 30~90 天 TTL 或按 item 压缩；当前库 795MB / 167.6万行） |
| 2 | `emby-scrape-history.sqlite3` | `observations` | **323,580** | `telemetry.db` | 是（强烈建议 30~90 天 TTL 或按 item 压缩；当前库 795MB / 167.6万行） |
| 3 | `mediahub.db` | `ep_calendar_series` | **54,459** | `mediahub.db` | 否（核心业务/配置状态） |
| 4 | `mediahub.db` | `download_traffic_samples` | **29,600** | `mediahub.db` | 否（核心业务/配置状态） |
| 5 | `refiner/refiner.db` | `subscribe_logs` | **25,906** | `telemetry.db` | 是（建议 30~90 天 TTL；洗版扫描缓存/执行计划/历史） |
| 6 | `mediahub.db` | `plugin_logs` | **18,479** | `telemetry.db` | 是（强烈建议 30~90 天 TTL；当前 18,479 行） |
| 7 | `playback.db` | `PlaybackActivity` | **15,265** | `telemetry.db` | 是（建议 180~365 天 TTL；历史播放缓存副本） |
| 8 | `playback-reporting.snapshot.db` | `PlaybackActivity` | **9,983** | `external-readonly (Emby snapshot)` | 否（Emby 源只读 30s 覆盖快照） |
| 9 | `mediahub.db` | `sessions` | **6,247** | `mediahub.db` | 否（核心业务状态） |
| 10 | `mediahub.db` | `tv_series_status` | **5,247** | `mediahub.db` | 否（核心业务/配置状态） |
| 11 | `emby-scrape-history.sqlite3` | `history_episode_totals` | **5,104** | `telemetry.db` | 是（强烈建议 30~90 天 TTL 或按 item 压缩；当前库 795MB / 167.6万行） |
| 12 | `mediahub.db` | `webhook_events` | **5,078** | `telemetry.db` | 是（建议 30~90 天 TTL） |
| 13 | `mediahub.db` | `notification_deliveries` | **5,006** | `mediahub.db` | 否（核心业务/配置状态） |
| 14 | `mediahub.db` | `webhook_dispatches` | **5,000** | `mediahub.db` | 否（核心业务/配置状态） |
| 15 | `mediahub.db` | `tv_calendar_cache` | **4,185** | `telemetry.db` | 是（建议 90 天 TTL） |

