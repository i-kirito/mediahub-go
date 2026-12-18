# MediaHub 更新日志

## v2.0.2 (2026-12-18)

> 细节修复版本：修复历史 Emby 用户榜单名称与影巢资源中心 CMS 账号展示，自动接单复用 CMS 授权状态，并优化插件弹窗高度。

- **优化 · 影巢资源中心弹窗自适应高度** 弹窗由固定高度改为按内容自适应（上限 82vh），概览页消除底部大片空白，内容较长时自动滚动。
- **修复 · 自动接单「影巢未授权」提示** 自动接单能力检测改为复用 CMS 的 RE0 授权状态（`/api/hdhive/info`），设置浮窗直接显示影巢「已就绪」；影巢资源中心在 CMS 账号存在时隐藏本地「添加账号」入口，不再重复提示授权。
- **修复 · 影巢资源中心卡片账号信息** 通过 CMS `/api/hdhive/info` 拉取 RE0 账号快照，概览与账号卡片直接显示昵称、积分、等级、每周免费额度、累计签到与 VIP 状态，不再显示本地失效账号。
- **修复 · 榜单「未知用户」** 修正只读数据目录下 Emby `users.db` 无法打开的问题（SQLite 改用 `immutable=1` 只读模式），观影榜、播放历史与用户详情可正确还原历史 Emby 用户 ID 对应的用户名。
- **修复 · 媒体服务器客户端准入拦截** Emby/FBZ 请求显式携带 `MediaHub-Go/<版本>` User-Agent，并识别 FBZ 的 `403 CLIENT_BLOCKED` 响应，登录失败时返回明确的客户端准入提示，不再误报为用户名或密码错误。
- **优化 · 仪表盘卡片刷新速度** 取消天气、本周入库、今日待处理等非核心卡片的人为 2 秒延迟，改为并行立即加载；天气刷新直接复用刷新接口响应，页面刷新后这些卡片约 0.1 秒内完成填充。
- **优化 · 机器人统一为单 Token** 移除「公开机器人 / 用户机器人」双 Token 配置，统一使用一个 Telegram Bot（`tg_bot_token`），通知、测试与群聊/频道配置共用同一机器人；旧配置中的 `tg_user_bot_token` 会自动忽略/迁移，页面不再展示第二个 Token 输入框。
- **新增 · 统一 Telegram 机器人运行时** 补齐 Go 版机器人：getUpdates 长轮询与 `/api/bot/webhook` 入口，支持 `/start /help /bind /unbind /profile /checkin /points /rank /shop /transfer /gift /rob /pk /upk /lottery /scratch /hb /grab /history /stats /request /myrequests /notify /server /library /bind115 /register /code /renew /password` 以及管理员 `/check /search /now /latest /recent /calendar /weekly /monthly /yearly /whois /emby_restart`；支持群聊指令白名单、黑名单、入群限制、开放注册名额、每日签到积分与彩票定时开奖。
- **修复 · 机器人配置与安全** `/api/bot/settings` 脱敏 `webhook_token`，不再把未修改密钥重复写入 SQLite；修复注册名额状态字段、保存时清零批次计数、TG 用户名同步、开放注册通知、企业微信测试与媒体库类型显示。
- **修复 · 历史积分数据恢复** 从旧库恢复 `users_meta` 积分/有效期/线路配置 34 条，机器人签到、排行榜、转赠与个人中心显示真实历史积分。

## v2.0.1 (2026-12-18)

> 体验与稳定性更新：清理已下线模块残留，修复 FBZ 头像/用户/海报、洗版转存与 TG 监控链路，并显著提升仪表盘加载速度与卡片自适应表现。

- **移除 · 下线模块与残留入口** 移除保号规则（`keep_alive`）、用户到期提醒（`auto_expire`）、元数据翻译（`metadata_translate`）、临时账号（`temp_account`）、刮削记录、任务中心（`/tasks`）及其权限项与导航入口，清理对应数据表与孤儿用户数据。
- **适配 · 用户管理改为 FBZ 数据源** 用户管理直接读取 FBZ 用户列表（34 个用户与 API 对齐），自动忽略仅有元数据的孤儿账号。
- **修复 · FBZ 头像无法显示** FBZ 不提供用户头像且旧默认头像外链已失效；默认头像改为本地静态资源，Emby/FBZ 账号现可上传并保存自定义头像。
- **修复 · 海报封面缺失** 内容排行、缺失管理与历史记录中的失效条目 ID 通过标题回退解析；缺失管理封面自动携带剧集名并支持回源重试，代理图片并发与超时优化（冷启动 20 并发 20/20 成功）。
- **修复 · 洗版管理不可用** 重建影巢资源搜索→解锁→115 转存完整链路，支持真实转存与目标目录配置，扫描结果分页/汇总与异常识别恢复正常。
- **修复 · TG 频道监控补缺** 公开频道预览页抓取与 Telegraph 二级页解析、真实分享链接过滤、代理支持及逐频道扫描状态（游标/扫描数/命中数/时间）恢复；监控默认开启真实转存。
- **优化 · 仪表盘首屏加载** 概览、排行、趋势、媒体库计数并行聚合与启动预热缓存，`/api/dashboard/init` 冷启动 46.7s 降至约 2.6s、命中缓存约 4ms；最近入库缓存延长至 3 分钟。
- **优化 · 「我的媒体库」卡片自适应** 媒体库网格按可见行数拉伸铺满卡片高度，消除卡片下方空白；手动拉高时自动展示更多行。
- **优化 · 设置与导航** 媒体服务器类型新增 FBZ 适配选项；AI 助手卡片样式统一并移除内置默认密钥；GitHub、TG 频道与交流群链接统一指向项目作者；更新公告弹窗正确解析 Markdown 条目并展示版本历史。

## v2.0.0 (2026-12-15)

> 架构大版本发布：MediaHub 全量重构为 Go 单二进制三合一引擎，常驻内存由 ~1.0 GiB 降至 ~25 MiB（降幅 >97%），完整 1:1 承接全部业务域与插件，支持零停机 Strangler Fig 动态热切换与即时回滚。

- **架构 · 三合一单二进制替代三容器** 合并原 `mediahub`（:10307）、独立门户（:10308）、`mediahub-edge`（PROXY Protocol v2 :19298）与 `mediahub-webhook-bridge`（:10309）为单一静态 Go 二进制（~16 MiB），冷启动耗时毫秒级。
- **存储 · 双 SQLite WAL 收口与 30 天遥测回收** 统一收口为 `mediahub.db`（核心业务，平滑兼容升级旧库至 Schema `0004`）与 `telemetry.db`（30 天自动 TTL 清理 + `incremental_vacuum`，替代原 813 MB 刮削日志库），读写连接池严格分离消除 `SQLITE_BUSY`。
- **Stage 1 · 认证、通知、Webhook 与观影快照** 完整实现 Emby/本地登录、JWT/Session、RFC 6238 TOTP、CSRF、Cospuri 媒体库入库通知默认拦截、300s 剧集防抖、1800s 自动撤回，以及纯 Go 30s 原子同步 `/emby-data/playback_reporting.db` 只读快照。
- **Stage 2 · 缺集、去重、洗版、下载清理与 115 防风控** 落地服务端权威去重计划、115 单点分批防风控节流器、CMS `.strm` 重建联动、假种/死种清理、AES-256-GCM 凭据加密、115 播放门禁与追剧日历缓存。
- **Stage 3 · 社区门户、14 插件中心与系统治理** 落地求片/投票/公告/收件箱/MOMO 番号积分防双花、`EP_PRIVATE_MODE` 门禁、14 插件注册表（`re0_to_fcloudpan` 强制退役、`tg_channel_monitor`/`quark115`/`hdhive`/`auto_expire`/`emby_restart`/`user_backup`/`view_report`/`smart_collections`）、并发风控、画质洞察及 `VACUUM INTO` 在线热备恢复。
- **安全 · 门户物理隔离与零明文泄露** `:10308` 门户严格维持 23 前缀白名单物理阻断后台路径，`MH_ROUTES_FILE` 支持 2 秒无重启热切换与秒级回滚。
