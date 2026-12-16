# MediaHub 更新日志

## v2.0.0 (2026-12-15)

> 架构大版本发布：MediaHub 全量重构为 Go 单二进制三合一引擎，常驻内存由 ~1.0 GiB 降至 ~25 MiB（降幅 >97%），完整 1:1 承接全部业务域与插件，支持零停机 Strangler Fig 动态热切换与即时回滚。

- **架构 · 三合一单二进制替代三容器** 合并原 `mediahub`（:10307）、独立门户（:10308）、`mediahub-edge`（PROXY Protocol v2 :19298）与 `mediahub-webhook-bridge`（:10309）为单一静态 Go 二进制（~16 MiB），冷启动耗时毫秒级。
- **存储 · 双 SQLite WAL 收口与 30 天遥测回收** 统一收口为 `mediahub.db`（核心业务，平滑兼容升级旧库至 Schema `0004`）与 `telemetry.db`（30 天自动 TTL 清理 + `incremental_vacuum`，替代原 813 MB 刮削日志库），读写连接池严格分离消除 `SQLITE_BUSY`。
- **Stage 1 · 认证、通知、Webhook 与观影快照** 完整实现 Emby/本地登录、JWT/Session、RFC 6238 TOTP、CSRF、Cospuri 媒体库入库通知默认拦截、300s 剧集防抖、1800s 自动撤回，以及纯 Go 30s 原子同步 `/emby-data/playback_reporting.db` 只读快照。
- **Stage 2 · 缺集、去重、洗版、下载清理与 115 防风控** 落地服务端权威去重计划、115 单点分批防风控节流器、CMS `.strm` 重建联动、假种/死种清理、AES-256-GCM 凭据加密、115 播放门禁与追剧日历缓存。
- **Stage 3 · 社区门户、14 插件中心与系统治理** 落地求片/投票/公告/收件箱/MOMO 番号积分防双花、`EP_PRIVATE_MODE` 门禁、14 插件注册表（`re0_to_fcloudpan` 强制退役、`tg_channel_monitor`/`quark115`/`hdhive`/`auto_expire`/`emby_restart`/`user_backup`/`view_report`/`smart_collections`）、并发风控、画质洞察及 `VACUUM INTO` 在线热备恢复。
- **安全 · 门户物理隔离与零明文泄露** `:10308` 门户严格维持 23 前缀白名单物理阻断后台路径，`MH_ROUTES_FILE` 支持 2 秒无重启热切换与秒级回滚。
