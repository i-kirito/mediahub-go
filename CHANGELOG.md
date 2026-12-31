# MediaHub 更新日志

## [2.1.64] - 2026-12-31

> 2.1.64 版本：优化订阅追更与 PT RSS 链路，确立「网盘（影巢 / 115）有资源优先入库，已转存在途或命中网盘时不再重复推 PT」的统一防重机制，并自带 30 分钟负缓存与平滑数据库迁移（PR #140）。

- **优化 · 网盘（影巢 / 115）优先入库与防 PT 重复下载（PR #140）**：新增 `subscription_cloud_transfers` 在途转存预留表（MediaHub 真实转存后写入 24 小时预留并在 `completeSubscription` 时自动清理）与 `subscription_fbz_links.fbz_fulfilled_at` 精确时间戳语义（电影 48 小时 / 剧集 4 小时，仅状态转入在途或消息变更时刷新，防止周期同步无限续期）；在 `ptsub.RunRSS` 推种前优先核对 FBZ `fulfilled` / 在途预留，实跑且 `cloud_first_enabled` 开启时先触发 45 秒 bounded 网盘检索与转存（按 `subscription:season:ep-epEnd` 提供 30 分钟内存负缓存避免多站重复请求，剧集按集隔离不误拦同季未转存新集；`dry-run` 仅检测不触发真实转存），命中即记录 `skipped_cloud` 并标记已见不再推送 qBittorrent；`fbz_sync` 新建/关联非在途订阅时主动唤醒巡检并在 `activeContentIDs` 中优先排队，且 `runContentOnce` 自动跳过 FBZ 已 `fulfilled` 在途条目避免重复扣分。
- **兼容性 · 平滑数据库迁移与前端展示（PR #140）**：`EnsureSchema` 事务化幂等重建老版本 `pt_dispatch_history` CHECK 约束以支持 `'skipped_cloud'` 并 100% 保留全部历史行与唯一索引，`pt_engine_config` 幂等新增 `cloud_first_enabled` 列（默认 `true`）；订阅中心 PT 推种记录、RSS 执行摘要与仪表盘详情弹窗同步展示「网盘优先」状态徽标（资产版本追加 `-cloudfirst1`，零新增活跃 `backdrop-filter`）。

## [2.1.63] - 2026-12-31

> 2.1.63 版本：洗版策略全面升级，新增双版本 / 4K / 1080p 最高画质与 REMUX 完成条件、确立 REMUX 为洗版最高优先级并在入库唤醒时达标自动完成（PR #138）；同时移除订阅中心冗余的「榜单自动订阅」页签与后端调度，统一交由 FBZ 发现页整榜订阅经双向同步承担（PR #139）。

- **功能 · 洗版完成条件、REMUX 最高级与入库达标自动完成（PR #138）**：洗版目标新增 `dual_remux`（双版本 REMUX）、`dual_best`（双版本最高画质）、`best_4k`（4K 最高画质）、`best_1080p`（1080p 最高画质），与既有 `4k_remux` / `1080p_remux` / `4k` / `any_higher` 保持完全向后兼容；确立显式画质阶梯 `REMUX (3) > BluRay (2) > WEB-DL (1)`，在网盘与 PT 双通道合格候选排序中使用 `sort.SliceStable` 确保 REMUX 永远优先；扩展 `LibraryQuality`、`SeasonInventory.EpisodeQualities` 与 Emby/Web 适配器按 1080p / 4K 槽位精确判定画质（支持已有 4K 时安全补齐 1080p 槽位不误报降级）；在 `reconcileOnWake` 中新增零搜索零下载的 `reconcileWashPendingCompletion`，媒体入库唤醒后达标条目立即自动流转为 `completed`，前端 `#sc-wash-card` 同步更新选择与摘要展示。
- **精简 · 移除冗余榜单自动订阅并统一由 FBZ 发现页承担（PR #139）**：移除订阅中心 Tab 3「榜单自动订阅」页签、面板、`#sc-pop-run-modal` 弹窗与对应 JS/CSS（资产版本递增 `-nopop1`，旧 `?tab=popular` / `#popular` 链接安全回落至内容追更页签，保持 `subscriptions.css` 零活跃 `backdrop-filter`）；清理后端 `/api/subscription-center/popular/*` 路由、榜单调度引擎及无外部调用方的 `fbz_rankings.go`，同时零破坏保留 SQLite 历史表、完整保留 `fbz_sync` 与 FBZ `/api/resource-sources/subscriptions` 双向同步及既有 `source_tag='popular'` 存量订阅的读取与筛选兼容。

## [2.1.62] - 2026-12-31

> 2.1.62 版本：订阅中心 Tab 3 榜单运行记录标题与详情弹窗直接展示具体榜单名称并支持历史记录中文回填，同时修复爱影引擎时钟接线消除时间敏感测试偶发失败（PR #137）。

- **功能 · Tab 3 榜单运行记录标题展示榜单名称（PR #137）**：在 `popular_subscription_runs` 通过幂等 `EnsureSchema` 迁移新增 `source_keys_json` 与 `source_names_json` 列，持久化每次执行覆盖的榜单键与显示名称（含 0 命中运行）；`ListPopularRuns` 与 `GetPopularRun` 对历史记录执行单次批量 SQL 回填（无 N+1），优先取缓存的 FBZ 榜单名称并提供 `tmdb_trending_*`、`douban_*`、`bangumi_calendar` 等内置中文兜底；Tab 3 运行列表行直接展示 `#id 榜单名称` / `A · B` / `A · B 等 N 榜`（悬停 `title` 查看完整清单），详情弹窗同步展示榜单名称与元数据胶囊，静态资源版本号递增 `-poptitle1` 且保持 `subscriptions.css` 零活跃 `backdrop-filter`。
- **修复 · 爱影引擎时钟接线（PR #137）**：为 `internal/gateway/aiying/engine.go` 新增 `Engine.SetClock`，并在 `internal/domain/plugins/service.go` 应用全部 Option 后将 `Service.nowFn` 同步写入引擎时钟，修复 `TestPingAiyingStates` 在 `2026-12-31 10:15 UTC` 后因使用真实系统时间导致的失败。

## [2.1.61] - 2026-12-31

> 2.1.61 版本：精简系统设置移除「排行黑名单」卡片、实现顶部操作栏自然自适应同行排布并将全部 4 个页签双栏卡片统一为 780px 断点严格 50/50 等宽等高对齐（PR #135）；同时移除仪表盘「下载概览」弹窗与卡片中重复的 PT 推种展示并统一美化顶部「订阅概览 / 下载概览」两张 Apple Bento 卡片（PR #136）。

- **优化 · 系统设置移除排行黑名单与全页签等宽等高对齐（PR #135）**：彻底移除 `/settings`「排行黑名单」卡片（`#ranking-blacklist-card`）、`.st-col-stack` 外层包装及 `settings.js` 关联死代码与冗余 `/api/users/directory` 请求（`saveSettings()` 省略 `hidden_users` 无损保留既有配置，保留 `toggleCustomSelect` 供本地角色弹窗使用）；将 `.st-header-top` 改为自然 `flex-wrap: wrap` 贴右同行排布（不再锁死在 `980px` 后才同行）；将「核心与门户」「外部联动」「安全与运维」统一收口至 `@container st-stage (min-width: 780px)` 下严格 `repeat(2, minmax(0, 1fr))` + `align-items: stretch` 与 `.st-card` 等高伸展（消除 `5fr / 7fr` 一大一小，同时保持「下载与 115」通栏堆叠自然定高并对齐其内部双栏子卡）。
- **美化 · 仪表盘顶部两卡视觉升级与下载概览去重（PR #136）**：移除仪表盘「下载概览」详情弹窗右侧重复的「近期 PT 推种」切换页签，直接以标准标题栏展示「近期上传历史」（完整保留左侧「订阅概览」弹窗中的「近期 PT 推送命中」、115 直传原地进度更新、失败重试与脱敏），同步移除「下载概览」卡片重复的 `推种` 胶囊与无意义 `暂停 0` 噪声并下调第 3 条任务行隐藏门槛至 `205px` 消除底部留白；修复 `.dash-bento-pill` 覆盖 `.hidden` 导致的「订阅概览」顶部幽灵空橙点，将两卡顶栏徽标柔和化为浅色 Apple Bento 风格，放大 KPI/速率数字，去掉 2×2 订阅微卡重复的 `追更` 胶囊改以等宽集数胶囊与 `2px` 底部进度细线呈现。

## [2.1.60] - 2026-12-31

> 2.1.60 版本：重写系统设置（`/settings`）前端为顶部 4 分类胶囊页签 Apple Bento 布局，并引入作用域 `@container` 自适应排版，彻底消除卡片乱序重排、互拉空白、滚动高度跳变与侧边栏拖拽错位（PR #134）。

- **重构 · 系统设置 4 分类胶囊页签与 `@container` 自适应（PR #134）**：接入 `requests-admin.css` 原生 Apple Bento `--ra-*` 浅/深双主题视觉变量，将系统设置拆分为「核心与门户」「下载与 115」「外部联动」「安全与运维」4 个独立顶对齐页签分区（`#st-panel-core` / `#st-panel-storage` / `#st-panel-integrations` / `#st-panel-system`）；仅在 `.st-header-shell`（`st-hd`）与 `.st-stage-shell`（`st-stage`）作用域内启用 `container-type: inline-size` 以跟随可拖拽侧边栏宽度自适应，同时将全部既有弹窗、`#floating-save-btn` 与 `#settings-toast` 置于容器外确保 `position: fixed` 不受影响；彻底移除 `grid-flow-row-dense`、`content-visibility: auto`、`items-stretch` / `h-full`、大卡悬停上移抖动与活跃 `backdrop-filter`，完整保留全部 206 个既有元素 ID、4 个 `name`、53 个 `onclick` 与全部弹窗功能。
- **优化 · 页签状态协调与深链锚点直达（PR #134）**：新增 `window.SettingsTabs` 统一管理页签切换与 `mh_settings_active_tab` 会话记忆（优先级 `?tab=` > `#hash` > `sessionStorage` > 默认 `core`），支持 `hashchange` 动态跳转与进入「安全与运维」页签时按需懒加载数据库健康状态；联动 `settings-downloaders.js`、`settings-cloud115.js`、`settings-upload115.js`，在点击内层页签、跨卡片「去修改目录」或访问 `#downloader-clients`、`#upload115-settings-card`、`#cloud115-unified-card` 等锚点时自动切到外层「下载与 115」页签，且不劫持首次默认落地页。

## [2.1.59] - 2026-12-31

> 2.1.59 版本：合并系统设置「数据库管理中心」与「系统神经感知 (Webhook)」卡片并修复 `/api/db/*` 状态检测、备份恢复与 Webhook Token 原子落盘热生效（PR #132）；同时将「115 本地直传」迁入「下载器配置」双页签卡片并适配窄栏排版（PR #133）。

- **修复 · 合并数据库管理中心与 Webhook 卡片并修齐前后端契约（PR #132）**：将系统设置两张相邻卡片合并为单张紧凑 Apple Bento 卡片（`#db-webhook-center-card`），补齐 `GET /api/db/health`、`POST /api/db/backup`、`GET /api/db/backups`、`POST /api/db/restore` 兼容返回字段与前端契约（修复误报不存在/卡在检测中/备份误报失败/备份列表为空/恢复 400），深度检测展示 `summary.issues` 并移除卡片内过时的旧库迁移按钮；新增 `WebhookTokenStore` 支持 `webhook_token` 原子写入 `config.json`（`0600` 保留其他字段）与 `notify.WebhookAuthConfig.TokenProvider` 免重启热生效，识别 `EP_WEBHOOK_TOKEN` 只读锁定，修复前端纯净端点预览（不再拼 `?token=****`）并补齐一键复制地址、显隐切换与安全随机 Token 生成。
- **优化 · 将「115 本地直传」迁入「下载器配置」双页签卡片（PR #133）**：将 `#upload115-settings-card` 从「115 网盘与默认存储路由」迁入「下载器配置」（`#downloader-clients`）形成「下载器列表 / 115 本地直传」双页签并适配 1 列窄栏 2×2 状态卡与单列开关布局（切到直传页签自动隐藏「新增下载器」按钮）；「115 网盘与默认存储路由」收敛为「默认存储路由 / 账号与备用中转」双页签，完整保留 `#upload115-settings-card` 锚点路由、跨卡片「去修改目录」跳转及保存路由后自动刷新直传继承目录。

## [2.1.58] - 2026-12-31

> 2.1.58 版本：按全部 10 个资源站实际能力隔离配置弹窗字段，消除聚影字段误入癫影弹窗问题；为 Cookie 类站点增加匹配浏览器的 User-Agent 配置与一键填充，并收紧 HTTP 200 下的 Cloudflare 误判与诊断提示（PR #131）。

- **修复 · 资源站配置弹窗按站点能力精准显隐字段（PR #131）**：替换原有的单一 `hhkan` 判断，改为覆盖 10 个资源站的显式能力表（癫影仅展示 `Cookie` 与 `User-Agent`，聚影才展示 `API ID / API Key` 与 `App Token`，蜜柑隐藏整个凭据区），保存时仅提交当前站点允许的字段，避免隐藏字段误清空既有密文。
- **优化 · Cookie 类资源站支持匹配浏览器 User-Agent 与精准 HTTP 200 诊断（PR #131）**：新增 `extra.user_agent` 字段（后端 `effectiveUserAgent` 严格剔除 CR/LF 与控制字符并限制长度）及前端「使用当前浏览器 UA」一键填充按钮，避免固定写死 UA 导致合法 `cf_clearance` Cookie 失效；收紧无 `cf-mitigated` 的 `HTTP 200` 响应下对宽泛脚本/文案子串的拦截误判，并输出更清晰的脱敏诊断信号（不含任何自动解题或人机验证绕过）。

## [2.1.57] - 2026-12-31

> 2.1.57 版本：精简订阅中心 Tab 5 移除聚合检索与 115 验活并将「PT 站点」拆分为独立页签（PR #129）；将 115 网盘配置与默认存储路由统一迁入系统设置三合一面板、隐藏插件中心 115 卡片并让本地直传默认自动继承目录（PR #130）。

- **优化 · 订阅中心 Tab 5 瘦身与「PT 站点」独立分 Tab（PR #129）**：完整移除 Tab 5 底部「聚合多站检索与 115 验活」卡片（含折叠择优决策快照区），上方资源源卡片启用即默认作为全站搜索与入库来源；将原 Tab 4 中的「PT 站点管理」独立拆分为「PT 站点」页签（共 6 个页签），原 Tab 4 精简为「PT 订阅」（搜种、原生引擎、推送与 115 直传队列）。
- **整合 · 115 网盘与默认存储路由三合一统一至系统设置（PR #130）**：从 `/plugins` 插件中心列表隐藏 `cloud115` 卡片（保留全部后端 `/api/plugins/cloud115/*` 接口与加密凭据能力零退化）；在 `/settings` 系统设置推出通栏三页签「115 网盘与默认存储路由」（默认存储路由 / 账号与备用 VIP 中转 / 本地直传），保存存储路由自动同步 `cloud115` 叶子分类目录（避免嵌套分类目录）与 `upload115` 默认继承目录（高级折叠区保留自定义 CID 覆盖），并将影巢设置中的重复路由表单精简为一行状态摘要与直达链接。

## [2.1.56] - 2026-12-31

> 2.1.56 版本：将爱影（Aiying）从插件中心迁入订阅中心 Tab 5 原地配置并双向同步启停与优先级（PR #127）；为原生 115 本地直传引擎新增 2 秒幂等免重启限速热同步以配合 UU 远程自动退让（PR #128）。

- **整合 · 爱影（Aiying）迁出插件中心并内置订阅中心 Tab 5（PR #127）**：从 `/plugins` 插件中心列表隐藏爱影卡片（保留全部 `/api/plugins/aiying/*` 与 `/api/plugin-center/panels/aiying` 后端接口零退化）；在 Tab 5 资源源总控原地打开爱影配置面板，支持启停状态与优先级双向同步、启动自动对账、零开销连通检测及多站检索芯片栏接入。
- **优化 · 115 本地直传令牌桶 2 秒免重启热同步限速（PR #128）**：`upload115` 令牌桶新增幂等 `SetLimitKBPS` 动态调速，`workerLoop` 每 2 秒将 SQLite `upload115_config.speed_limit_kbps` 变更无重启同步至在途分片上传，配合 UU 远程 4 档自动退让脚本实现秒级限速生效与零中断续传。

## [2.1.55] - 2026-12-31

> 2.1.55 版本：订阅中心 Tab 3 榜单自动订阅默认展示「已开启」、重构历史运行记录并止血空跑、全链路统一北京时间；将影巢（HDHive）从插件中心迁入订阅中心 Tab 5 原地配置，并合并底部聚合检索与择优决策快照为单一卡片（PR #126）。

- **优化 · 订阅中心 Tab 3 榜单自动订阅与历史运行记录（PR #126）**：榜单筛选默认定位至「已开启」并优化零开启空态一键引导；后端调度器无已开启榜单时不再写入全 0 空跑记录；全链路统一按北京时间（`Asia/Shanghai`）展示同步时间、运行时间与耗时；精简历史记录为 4 列、默认折叠既有空跑并支持「仅有效 / 全部」切换、全中文化状态与明细判定并补齐规则过滤计数。
- **整合 · 影巢（HDHive）迁出插件中心并内置订阅中心 Tab 5（PR #126）**：从 `/plugins` 插件中心列表移除影巢卡片（保留全部后端 `/api/plugins/hdhive/*` 接口、自动签到与求片/缺集能力零退化）；在 Tab 5 资源源总控原地打开完整「影巢资源中心」配置面板并支持启停与优先级同步，无需再跳转插件中心。
- **合并 · Tab 5 聚合检索与择优决策快照一体化并纳入影巢开关（PR #126）**：将「择优决策快照」合并为「聚合多站检索与 115 验活」卡片底部紧凑可折叠区块，清理内部术语并中文化判定标签；将「影巢（HDHive）」纳入检索站点芯片栏，统一支持启停勾选、单站验活、聚合检索、积分上限护栏解锁与快照回溯。

## [2.1.54] - 2026-12-31

> 2.1.54 版本：适配 FBZ v0.2.71 新能力联动，新增连载剧集最新季完结护栏以兼容发现页已入库「+ 追更」，并加固 10 分钟宽限兜底剧集入库通知解析（PR #125）。

- **增强 · 连载剧集最新季完结护栏（PR #125）**：`TVSeasonProgress` 新增 `IsLatestSeason` 判定并忽略 `Season 0` 特别篇，`SeasonInventory` 新增向后兼容 `Ongoing` 标记；当 FBZ v0.2.71 发现页管理员对已入库连载剧集开启「+ 追更」且 TMDB 尚未录入后续集数时，订阅中心保持 `active` 继续追更，不再误标 `wash_pending` 或反向暂停 FBZ 侧订阅，待剧集完结或存在已完结旧季时再正常结单。
- **加固 · FBZ v0.2.71 10 分钟宽限兜底剧集通知解析（PR #125）**：保留 `dedupeKeys` 与 `episodeRange` 既有优先级，在单集元数据暂缺的降级放行场景下依次兜底解析 `episodeNumber`、`displayTitle`/`title` 中的 `SxxExx` 以及单数 `itemId`；当 `seriesTitle` 缺失时自动剥离 `SeriesName` 尾部集号，确保单条/防抖聚合通知卡片与入库回调均不重复拼接 `SxxExx`。

## [2.1.53] - 2026-12-31

> 2.1.53 版本：新增 FBZ 资源源订阅双向联动（PR #121）、统一将订阅中心已开启全部资源源接入工单大厅/缺集/洗版（PR #122）、根治好好看（HHKan）磁力日限额误报与后台空耗配额（PR #123），并彻底移除不再需要的 Web 前台用户中心代码同时保留微信小程序、企微回调与邀请注册（PR #124）。

- **新增 · FBZ 资源源订阅双向联动（PR #121）**：对接 FBZ `/api/resource-sources/subscriptions` 全套 List/Patch/Delete 接口，无损扩展 `fbz_subscription` 来源标签并新建 `subscription_fbz_links` 与 `subscription_fbz_pending_deletes` 持久化关联/待补偿表；启动 5 秒后及每 5 分钟自动正向同步（导入零改动保留 FBZ「已订阅」标记），并支持在入库完成及人工暂停/恢复/删除时反向同步 FBZ（含防并发 TOCTOU 复活与在途去重），订阅中心前端同步新增来源筛选、手动同步按钮与联动徽章。
- **增强 · 统一对接订阅中心已开启资源源至工单大厅、缺集与洗版（PR #122）**：工单大厅（`/requests_admin`）、缺集管理（`/gaps`）与画质洗版（`/refine` + 订阅中心洗版）全部动态读取并并发检索/转存订阅中心「资源源总控」已开启的所有资源源，告别硬编码四源与单源局限；同步修复动态来源名与 `detail_url` XSS 防护、手动搜片积分限制作用域、自动分发候选校验及磁力/ED2K 协议精准区分。
- **修复 · 好好看（HHKan）按需懒解析磁力与日限额熔断（PR #123）**：取消后台搜索时批量预拉最多 20 条磁力详情，改为仅在转存前按需懒解析并写入 SQLite `hhkan_magnet_cache` 持久缓存；精确识别上游 toast 日限额响应（收紧关键词并区分传输故障与业务限额），透传真实报错并在北京时间次日 0 点前自动熔断，同时补齐 `MagnetID` 修剪、非法链接拦截与 `NativeClient` 读写锁保护。
- **重构 · 移除 Web 前台用户中心代码（PR #124）**：删除 19 个 Web 前台专属前端文件（`request.html`、`request/`、`request_login.html`、`request_app.js`、`request-ai-assistant.js`、`request.css`）及 3 个专属后端文件，移除管理后台「前往前台」按钮并收紧 `:10308` 精确路径防火墙与 `/invite` 参数 `|tojson` 转义；完整保留微信小程序 `/api/user/bot/*`、企业微信回调、邀请注册（`/invite`）、后台复用的 `quick_link_files_modal.html`、`GET /api/requests/search` 及全部管理后台页面与数据库历史表。

## [2.1.52] - 2026-12-31

> 2.1.52 版本：彻底移除影巢（HDHive）插件中已废弃的 Symedia 复用账号来源，并全面精简影巢「解锁设置」界面与重复配置项（PR #120），同时确保历史配置平滑回落至 FBZ 来源。

- **重构 · 移除影巢（HDHive）Symedia 复用来源（PR #120）**：删除 `adapters_hdhive_symedia*.go` 及对应前端表单、来源卡片与后端配置路由（完整保留非影巢业务的 Symedia 引用），仅保留「复用 FBZ 影巢（推荐）」与「直连影巢」两种账号来源；历史 SQLite 配置中的 `symedia`/`cms` 来源在读取与保存时自动归一化回落至 `fbz` 并静默剥离旧版 `symedia_*` 字段，确保无感升级与零凭据残留。
- **优化 · 精简影巢「解锁设置」界面并消除重复配置（PR #120）**：在 FBZ 模式下自动隐藏与 FBZ 侧重复的本地「自动签到」和直连「授权到期提醒」卡片（仅直连模式展示）；将「Dry-Run 演练模式」与「解锁速率」等低频项收纳进默认折叠的「高级选项」面板；默认存储路由折叠未绑定空通道并新增 `.hdhive-settings-chip.hidden` 显隐与高级面板下拉菜单防裁切修复，同步升级静态资源缓存版本号至 `cover-studio-v6-fbz0270-hdhive2` 并补齐 178 项前端自动化测试。

## [2.1.51] - 2026-12-31

> 2.1.51 版本：全面对接 FBZ `v0.2.70` 核心新能力（PR #119），涵盖影巢（HDHive）多账号槽位与普通/赌狗错峰自动签到、默认存储路由（收件箱模式）与云盘目录浏览选择弹窗、全链路 ED2K 支持与 0 积分文件列表预览、整理器 `dedupeIdenticalSha1` 透传、缺集按季忽略透传及国内榜单精简命名回归验证。

- **新增 · 影巢（HDHive）多账号槽位与错峰自动签到（PR #119）**：对接 FBZ `v0.2.70` `/api/resource-sources/{plugin_id}/slots` 全套接口，新增 `/api/plugins/hdhive/fbz-slots*` 管理员路由与影巢「账号」Tab 多槽位管理卡片（支持新增槽位、主号切换、优先级、OAuth 弹窗授权/轮询/解绑、单号普通/赌狗签到、一键全槽位签到、每日错峰自动签到时间与通知开关），FBZ 侧开启自动签到时 MediaHub 本地自动避让防重复签到。
- **新增 · 默认存储路由（收件箱模式）与云盘目录浏览弹窗（PR #119）**：对接 FBZ `/storage-routing`、`/accounts/{refKind}/{accountId}/dirs` 与 `/default-target-dir`，`FulfillHDHive` 优先遵循 `save_inbox` 将资源落盘至收件箱目录（如 `/115转存/{电影,剧集}`）交由 FBZ 实时整理接管并在异常账号或仅分享账号下平滑回退 `direct_library`；影巢「解锁设置」新增可视化云盘目录选择弹窗与面包屑导航。
- **新增 · 全链路 ED2K 支持与 0 积分文件列表预览（PR #119）**：打通 `ed2k` 资源识别与 `offline_ed2k` 离线入库链路，新增 `POST /api/plugins/hdhive/preview-files` 接口，影巢搜索预览与求片管理均支持「0 积分预览文件」查看文件体积与识别集数后再决定是否扣分解锁。
- **增强 · 整理器去重副本字段、缺集按季忽略与安全加固（PR #119）**：`FBZOrganizerMapping` 透传 `dedupeIdenticalSha1`，缺集源整季忽略同步透传 FBZ `/series/{seriesID}/ignore-season`；同步补齐路径段穿越防线、OAuth 弹窗 `opener=null` 与并发轮询互斥、上游响应全量脱敏、国内精简榜单命名回归测试及 176+ 前端自动化测试。

## [2.1.50] - 2026-12-31

> 2.1.50 版本：新增 MediaHub 原生 115 本地直传引擎与全套进度/历史/配置前端界面（PR #115、PR #118），升级仪表盘「下载概览」为无闪烁无感刷新（PR #114），修复影巢 FBZ 资源源搜索与解锁分发（PR #116），并支持全局搜索「本地库」同步查 TMDB 未上映条目一键订阅（PR #117）。

- **新增 · MediaHub 原生 115 本地直传引擎与安全护栏（PR #115）**：新增纯 Go 原生 115 v4 秒传、`sign_check` 与阿里云 OSS 分片断点续传上传引擎（`internal/domain/upload115`、`0011_upload115.sql`，默认 `enabled=false`），支持令牌桶限速、STS 临期刷新、qB 已完成任务与孤立文件监控、查库优先电影/剧集分类、严格路径围栏自动删种清理，以及 `/api/upload115/*` 管理接口与 PT 推送历史批量关联 `upload_job`。
- **新增 · 115 上传历史与实时进度前端界面（PR #118）**：仪表盘下载概览弹窗升级为默认「近期上传历史」/「近期 PT 推种」无闪烁双标签；订阅中心「推送历史」新增顶部 115 实时上传状态条、115 上传队列切换及行内进度条/重试/取消操作；设置页新增「115 本地直传」配置卡片（对齐后端校验边界、暗黑模式对比度修复与敏感信息自动脱敏）。
- **优化 · 仪表盘「下载概览」无闪烁无感刷新（PR #114）**：为下载概览卡片与详情弹窗引入去 `updated_at` 噪点快照指纹、keyed DOM 原地差量更新、`AbortController` 与请求序号防乱序及 `tabular-nums` 等宽数字，消除 10 秒轮询与手动刷新时的加载闪屏与滚动条跳动。
- **修复 · 影巢（FBZ 资源源）搜索解析与求片管理解锁分发（PR #116）**：兼容 FBZ `community.source.hdhive` v1.0.2 字符串 `tmdbId`、直出响应及 `type` 字段，接入 FBZ `/unlock` 与 115/夸克/磁力自动分发，根治「FBZ 资源源搜索响应格式无效」与「no magnet link on this resource」报错。
- **新增 · 全局搜索「本地库」支持 TMDB 未上映/未入库一键订阅（PR #117）**：默认本地库搜索同步补查 TMDB（含未上映影片/剧集），按 `(tmdb_id, media_type)` 去重区分已入库/未上映/未入库/已订阅状态，管理员可直接一键加入 MediaHub 订阅中心（零 MoviePilot 依赖）。

## [2.1.49] - 2026-12-30

> 2.1.49 版本：升级订阅中心 Tab 1 全屏/宽屏海报墙为每页 3 行（`36` 条/页）与自适应列数断点（PR #112），并精简 Tab 3「榜单自动订阅」与 Tab 5「资源源总控」界面及并发交互保护（PR #113）。

- **优化 · 订阅中心 Tab 1 全屏/宽屏海报墙升级每页 3 行（PR #112）**：订阅中心（`/subscriptions`）海报墙分页升级为每页 3 行（`36` 条/页），优化 `@container sc-wall` 容器响应式列数断点为 `2 / 3 / 4 / 6 / 9 / 12`（全部整除 `36` 保持满行整齐），并紧凑化待洗版操作区；静态资源后缀递增至 `-bento-v12`。
- **优化 · 精简订阅中心 Tab 3「榜单自动订阅」与交互并发保护（PR #113）**：默认收起单榜阈值输入框改为按需展开抽屉，新增 `popularParamDrafts` 草稿隔离以及 `savePopularChartParams` 互斥锁与并发防乱序保护，避免快速编辑与并发保存相互覆盖。
- **优化 · 精简订阅中心 Tab 5「资源源总控」视觉与配置交互（PR #113）**：已启用资源源自动置顶展示、已停用源收入默认折叠栏，优先级编辑移入配置弹窗并清除卡片冗余徽章与报错红字噪声；静态资源后缀递增至 `-bento-v13`。

## [2.1.48] - 2026-12-30

> 2.1.48 版本：优化全屏与宽屏分辨率下订阅中心（`/subscriptions`）及玩家社区（`/request`）海报墙的响应式列数与卡片尺寸，消除宽屏海报异常膨胀与高密度窄卡按钮溢出（PR #111）。

- **优化 · 订阅中心宽屏自适应海报墙（PR #111）**：`@container sc-wall` 响应式列数扩展为 `2 / 3 / 4 / 6 / 8 / 12` 列（全部整除 `pageSize=24`，保持整页无尾行留白），8 列断点下调至 `1140px`、新增 `1620px` 12 列断点与紧凑待洗版操作栏，并为 `.sc-page` 设置 `max-width: 2440px` 居中上限；静态资源递增至 `bento-v11`（零活跃 `backdrop-filter`）。
- **修复 · 玩家社区海报墙响应式列数与样式补齐（PR #111）**：新增 `.request-poster-grid` 自包含响应式网格（`3 / 4 / 5 / 7` 列）并移除 5 处未编译的 `lg:grid-cols-7`，全站大厅与搜索结果大屏稳定显示 7 列合理尺寸卡片；静态资源递增至 `poster-grid-v540`（`CSS MISSING 0`）。
- **测试 · 多分辨率响应式回归覆盖（PR #111）**：更新 `subscriptions.test.cjs` 断点与版本断言，新增 `fullscreen_poster_responsive.test.cjs` 守护多分辨率网格与零横向溢出。

## [2.1.47] - 2026-12-30

> 2.1.47 版本：修复天空（`hdsky.me`）等 NexusPHP 站点搜索页采用表单 POST 下载种子导致命中后报错的问题，并补齐受控 POST 种子下载、bencode 校验与敏感参数脱敏规则（PR #110）。

- **修复 · HDSky 等 NexusPHP 站点表单 POST 种子解析（PR #110）**：修复天空（`hdsky.me`）等 NexusPHP 站点搜索页使用 `<form action="...download.php..." method="POST">` 而非 `<a href>` 导致命中后报「缺少有效的种子下载链接或磁力链接」的问题，保持原有 `<a href>` 与 `magnet:` 解析优先级不变。
- **新增 · 受控 HTTP POST 种子下载与 bencode 校验（PR #110）**：种子下载链路新增受控 HTTP POST 支持（空请求体、同源 Referer 与跨域重定向防泄露）及完整 bencode 种子字典校验，拦截非种子 HTML 错误页/登录页；`download_method` 透传与服务端 `dlCache` 恢复完全向后兼容，无数据库迁移。
- **加固 · PT/RSS 错误脱敏与回归测试（PR #110）**：补齐 PT 下载与自定义 RSS 错误脱敏规则（覆盖 `par=`、`sign=` 及 Cookie 键值对），并新增 HDSky 表单解析、POST 下载、GET 回归与脱敏单元测试。

## [2.1.46] - 2026-12-30

> 2.1.46 版本：优化订阅中心「洗版策略设置」卡片展示时机，改为默认隐藏、仅在选中「待洗版」筛选时显示并同步响应浏览器历史状态（PR #109）。

- **优化 · 洗版策略卡片按「待洗版」筛选按需显隐（PR #109）**：订阅中心（`/subscriptions`）的 `#sc-wash-card` 默认保持 `hidden` + `aria-hidden="true"` 隐藏状态，仅当点击「待洗版」KPI 卡片或将状态下拉切换为 `wash_pending` 时显示并展开，切回其他筛选条件时自动收起并隐藏，减少首屏干扰。
- **增强 · 浏览器回退联动与样式兜底（PR #109）**：新增 `syncWashCardVisibility` / `applyURLFiltersAndSync` 与 `popstate` 监听以在深链跳转及前进/后退时同步筛选与洗版卡片显隐，补齐 `[hidden]` / `#sc-wash-card.hidden` 显式隐藏样式与回归测试，静态资源版本递增至 `bento-v10`（CSS）/ `bento-v11`（JS）（零活跃 `backdrop-filter`）。

## [2.1.45] - 2026-12-30

> 2.1.45 版本：将影巢插件（HDHive）从旧 CMS 对接切换为默认对接 FBZ 原生资源源插件（`community.source.hdhive`），并加固 R18 隔离、积分解析与演练/并发保护（PR #108）。

- **变更 · 影巢插件（HDHive）切换对接 FBZ 原生插件（PR #108）**：移除影巢插件对 CMS 的旧对接逻辑，默认切换为对接 FBZ `community.source.hdhive` 资源源插件（复用现有 Emby/FBZ 地址与 `X-Emby-Token`，支持状态检查、账户看板、积分签到、搜索与原子解锁转存入库）；保留 `symedia` 与 `direct` 次选模式，旧配置中的 `account_source: "cms"` 自动平滑兼容为 `"fbz"`，且不影响非影巢的 CMS 常规功能。
- **加固 · R18 隔离与入库保护（PR #108）**：FBZ 目标媒体库选择严格跳过成人库（`isAdult` 与 R18 名称双重判定，无匹配非成人库时 fail-closed 拒绝入库）；统一规范化网盘类型并限制 115 `targetDirId` 仅透传给 115 转存/离线模式。
- **修复 · 积分解析、嵌套错误与并发冷却（PR #108）**：未知积分不再伪造为 `0` 积分（前端显示「未知积分」且后端不绕过未知积分限制），优先采用 `effectivePoints`（如 VIP/每周免费额度）；补齐 FBZ 响应嵌套 `data.ok`/`data.success`/`data.error` 异常与积分不足识别、在途去重锁、积分不足冷却及断连安全落库。
- **修复 · FBZ 演练开关与目录解析时机（PR #108）**：FBZ 模式下演练开关独立绑定 `hdhive.dry_run`（不再被本地 `cloud115.dry_run` 锁死）；延迟目标目录解析至全部门禁校验通过后执行，避免被拒时产生 115 空目录。

## [2.1.43] - 2026-12-30

> 2.1.43 版本：精简订阅中心 Tab 2「115 自动追更」为单行极简卡片并移除高级参数折叠栏，同时修复 Tab 1「内容订阅」全部视图海报墙空白白底框问题（PR #107）。

- **优化 · 订阅中心「115 自动追更」极简单行化（PR #107）**：移除 Tab 2（`规则与导入`）中「115 自动巡检」下方的「高级巡检参数」折叠栏及间隔/上限/冷却 3 个手动输入框与保存按钮，内置默认参数（`30 分钟 / 10 条 / 冷却 120 分钟`），精简为单行「115 自动追更」开关与「立即执行」按钮并清理 140 行冗余 CSS。
- **修复 · 订阅中心海报墙全部视图空白白底框问题（PR #107）**：为 `.sc-poster-wall` 补充 `align-items: start` 防止 CSS Grid 默认拉伸普通海报卡片，并将待洗版底部「立即洗版 / 完成」操作栏限定在「待洗版」专用筛选视图展示（混合视图保留右上角紫色「待洗版」徽标与表格视图按钮，海报墙全行保持纯净等高 `2:3`），静态资源同步递增至 `bento-v9` / `bento-v10`（零活跃 `backdrop-filter`）。

## [2.1.42] - 2026-12-30

> 2.1.42 版本：修复动态封面工坊「媒体库」缩略图在生成封面后仍因浏览器缓存显示旧图的问题，并消除轮询期间动图重播闪烁（PR #106）。

- **修复 · 动态封面工坊媒体库缩略图版本化去缓存与条件校验（PR #106）**：为 `LibraryRunStatus` 新增单调递增 `thumb_version`，在批量/单库生成及备份恢复成功上传封面后自动递增并在 `/api/plugins/cover_studio/page-state` 缩略图地址附带 `?v=` 版本参数（存量库自动回退至最新历史记录 ID），确保封面更新后立即可见新图；同步为 `/api/plugins/cover_studio/libraries/{id}/thumb` 与 `/cover` 补齐 SHA-256 `ETag` 与 `If-None-Match -> 304 Not Modified`，无版本参数或手动点击「刷新」（`?rt=`）时下发 `Cache-Control: private, no-cache` 强制实时校验。
- **优化 · 媒体库列表轮询防重绘闪烁与静态资源递增（PR #106）**：前端 `cover-studio.js` 为媒体库卡片列表增加确定性渲染键守卫，2.5 秒轮询数据未变更时跳过 `innerHTML` 重写，避免动态 GIF 反复从第 1 帧重启闪烁；点击右上角「刷新」同步递增刷新令牌强刷缩略图，并将静态资源版本递增至 `cover-studio-v6`（零活跃 `backdrop-filter`）。

## [2.1.41] - 2026-12-30

> 2.1.41 版本：封面工坊移除 SubX 并严格 1:1 完整复刻 MoviePilot 动态封面插件（PR #104）；插件中心日志时间统一转为北京时间，并修复 115 中转异步转存误报失败与限制接收风控熔断（PR #105）。

- **重构 · 封面工坊移除 SubX 并 1:1 完整复刻 MoviePilot 动态封面插件（PR #104）**：彻底移除 SubX 封面模式、布局与精选主题，严格 1:1 复刻 MoviePilot `MediaCoverGenerator`（`ANIMATED COVER STUDIO`）：暗金 Hero 横幅与 4 项统计、详情页 4 页签（风格 / 媒体库 / 历史 / 维护，支持按库单独风格、真实媒体库预览、单条删除历史、运行检查与二次确认清缓存）及齿轮切换设置页 6 页签（基础 / 风格 / 标题 YAML / 字体排版 9 套搭配预览与精细参数 / GIF 动图 / 目录与历史），补齐路径与符号链接安全校验、每库独立历史保留（支持 1–500 条分页）、锁外拉库防阻塞及静态资源版本 `cover-studio-v5`（零活跃 `backdrop-filter`）。
- **修复与优化 · 插件日志改为北京时间与 115 中转异步核验及风控熔断（PR #105）**：插件中心运行日志抽屉统一格式化为北京时间（`Asia/Shanghai` `YYYY-MM-DD HH:mm:ss`）；将 115 `errno=4200041`（「你已被限制接收」/「已被限制」）纳入风控熔断立即触发冷却保护；主号已 `HTTP 200` 受理的慢速 115 异步中转超 45s 不再误报红叉 `error` 诱发重复投递，改为异步受理态并交由服务托管的有界去重后台任务持续核验（最长 45 分钟），确认落盘后自动撤销临时分享并清理中转目录（未确认前严格保留不误删）。

## [2.1.40] - 2026-12-30

> 2.1.40 版本：资源中心聚影源新增个人 API Key 鉴权、TMDB 精准查询与每日签到修复（PR #102）；插件中心全面重构为紧凑 Apple Bento 高密度布局并移除冗余开发噪声（PR #103）。

- **新增与修复 · 聚影资源站支持个人 API Key、TMDB 查询与签到状态修复（PR #102）**：支持个人 API Key 走 `/api/read/v1` 与 `/api/key/v1/checkin` 接口、支持按 TMDB 精准查询并修复 `checked_today` 状态判断；同步加固同源 Token 刷新校验、非幂等请求禁止重定向、关闭共享 CookieJar 与全路径敏感凭据脱敏。
- **优化 · 插件中心前端重构为紧凑 Apple Bento 高密度布局（PR #103）**：移除插件卡片上冗余的「权限 / 兼容版本 / 最后运行 / 下次运行」与「24h 日志 / 共享进程资源」等开发期噪声，升级为响应容器查询（`@container`）的高密度多列卡片墙并新增顶部状态筛选胶囊（全部 / 已启用 / 未启用）与实时搜索；同步加固属性转义（`escapeAttr`）、日志抽屉高亮交互与 `aria-expanded` 无障碍状态（零活跃 `backdrop-filter`）。

## [2.1.39] - 2026-12-30

> 2.1.39 版本：完成订阅中心全 5 个 Tab 与各弹窗极简减噪及待洗版交互打磨（PR #100），并对封面工坊 MP/FBZ 8 款动态封面算法、真实动图预览卡与完整参数进行 1:1 完整复刻（PR #101）。

- **优化 · 订阅中心全 5 个 Tab 与弹窗极简减噪及待洗版交互打磨（PR #100）**：订阅中心（`/subscriptions`）全 5 个 Tab 与各弹窗完成极简减噪改造（非必要参数内置默认或折叠进默认关闭的「高级选项」，移除洗版预演试跑与英文枚举后缀），美化待洗版卡片底部「立即洗版 / 完成」胶囊按钮，并在切换其他筛选时自动收起洗版策略设置。
- **新增 · 封面工坊 MP/FBZ 动态封面 8 款算法 1:1 复刻与真实动图预览（PR #101）**：封面工坊 1:1 完整复刻 MoviePilot/FBZ 8 款动态封面算法（`covers`/`framing`/`typography`/`color_helper` 全量对齐），新增真实引擎渲染的 `/api/plugins/cover_studio/fbz-previews/{style_id}` 动图预览卡，补齐完整 MP 参数（动画时长、降色、配色模式、强调色与比例、标题 Y 偏移）及 9 套 OFL 预设字体自动映射。

## [2.1.38] - 2026-12-30

> 2.1.38 版本：修复剧集满集自动转入「待洗版」（`wash_pending`）逻辑并提供存量满集 `active` 订阅幂等迁移，新增可配置洗版策略与双通道防降级洗版引擎及订阅中心 Apple Bento 洗版设置卡片（PR #99）。

- **修复 · 剧集满集自动转入「待洗版」与存量幂等迁移（PR #99）**：修复剧集满集自动转入「待洗版」（`wash_pending`）逻辑，只要当前季 `start..total_episodes` 全部集数已入库即自动转入待洗版（不再被多季续订剧或超前点播日期的 `inv.Ended` 拦截），入库核销独立于 115 自动巡检总开关，并提供存量满集 `active` 订阅幂等迁移。
- **新增 · 可配置洗版策略、双通道防降级洗版引擎与订阅中心快捷操作（PR #99）**：新增可配置洗版策略与双通道防降级洗版引擎（`GET/PUT /api/subscription-center/wash/config`、`POST /api/subscription-center/wash/run`），支持「仅网盘 (115) / 仅 PT / 网盘优先 / PT 优先」来源选择、目标画质档位（4K / 4K 原盘 REMUX / 1080p+ 高码率 / 任意更高画质）、定时洗版开关、fail-closed 画质核验、升级去重与已达标自动转 `completed`，并在订阅中心提供 Apple Bento 洗版设置卡片及单条「立即洗版 / 标记已完成」快捷操作。

## [2.1.37] - 2026-12-30

> 2.1.37 版本：封面工坊（`cover_studio`）FBZ 模式默认输出并实时播放多帧循环动态 GIF 封面、增强全套动效渲染，并将封面工坊弹窗重构为左右均衡 sticky Apple Bento 双栏专业工坊（PR #98）。

- **新增 · 封面工坊 FBZ 模式默认输出动态 GIF 与全套动效增强（PR #98）**：封面工坊（`cover_studio`）FBZ 模式默认输出并实时播放多帧循环动态 GIF（`animated=true` / `format=gif` / `LoopCount=0`），增强全部 8 款 FBZ 样式与动画 SubX 布局的连续像素动效，消除 `fbz_detail` 尾帧跑马灯右侧空白断层与 `fbz_prologue` 底部圆角裁切。
- **重构 · 封面工坊弹窗升级为 sticky Apple Bento 双栏专业工坊（PR #98）**：封面工坊弹窗重构为左右均衡 sticky Apple Bento 双栏专业工坊：16:9 影院实时监看舞台（统一 flex 顶部控制条防窄宽重叠）、8 款带 CSS 实时微缩动效的样式卡片、4 分页专业检查器（动效与网格 / 标题与角标 / 背景与滤镜 / 海报与图层）、颜色色块胶囊+快捷调色板与滑块数值胶囊（对齐 `NormalizeDesign` 步长与范围），并清理 `cover-studio-v3` 静态资源版本号重复后缀。

## [2.1.36] - 2026-12-29

> 2.1.36 版本：将订阅中心 Tab 4 PT 站点管理全面重构为 MoviePilot 风格 Apple Bento 高密度多列卡片墙，并新增站点图标安全缓存与 MoviePilot 同步增强（PR #97）。

- **重构 · PT 站点管理重构为 MoviePilot 风格多列卡片墙（PR #97）**：订阅中心 Tab 4 PT 站点管理全新升级为 Apple Bento 高密度多列卡片墙（桌面 4–5 列、移动端单列，支持亮/暗双主题、零活跃 `backdrop-filter`），展示真实站点图标（缺失时自动确定性首字徽标回退）、站点链接、对数比例青/琥珀双色上传/下载流量进度条、停用站点暗化区分、未读消息红点与顶部总览统计胶囊（启用数/总上传/总下载/做种数与体积），支持按名称/域名搜索、启用/停用/走代理筛选与多维排序。
- **新增 · 站点图标安全缓存与 MP 同步增强（PR #97）**：新增 `0010_pt_site_icons.sql` 幂等迁移与严格光栅图标校验（仅放行 PNG/JPEG/WebP/GIF/ICO 且 `<= 256 KiB`，严格拦截 SVG/HTML/脚本），提供仅管理员可访问的 `/api/subscription-center/pt/sites/{id}/icon` 接口（带 `ETag`/`304`/`nosniff` 且 `10308` 门户隔离 `404`）；支持从 MoviePilot 同步站点图标、实时流量快照及可选导入停用站点（`include_inactive`），快捷切换代理/启停严格保留加密凭据不覆盖。

## [2.1.35] - 2026-12-29

> 2.1.35 版本：完成内置「封面工坊（`cover_studio`）」Alpine 中文字体解析修复、预览状态机加速与全套交互功能闭环（PR #95）；修复仪表盘追剧日历弹窗、卡片与 `/calendar` 页面海报全链路加载及代理路由问题（PR #96）；并将订阅中心热门榜单改为实时对接 FBZ 排行榜且支持开启即自动订阅（PR #94）。

- **修复与增强 · 内置「封面工坊（`cover_studio`）」修复与功能闭环（PR #95）**：新增纯 Go 4 字节对齐 TTC 重打包器彻底解决 Alpine 容器内 `wqy-zenhei.ttc` 中文字体无法加载问题（`has_cjk_font: true`）；4 并发海报拉取 + 5 分钟 TTL 缓存与快速预览档；新增同源预览 URL 投递免 `blob:` CSP 风险；补全现有封面预览、刷新海报、重置单库配置、自选素材入槽、定时任务立即执行与范围选择、异步进度轮询、旧封面备份与历史下载及 `/emby` 路径兼容。
- **修复 · 追剧日历海报全链路修复（PR #96）**：补齐后端 `OpsCalendarAdapter` FBZ/Emby 代理海报（`/api/proxy/image/<id>/primary`）与本地库/TMDB 双向回填，修复仪表盘追剧日历弹窗、卡片与 `/calendar` 页面默认占位图及代理路由拼错问题。
- **新增 · 订阅中心热门榜单实时对接 FBZ 排行榜（PR #94）**：移除硬编码默认榜单，改为实时获取 FBZ 排行榜榜单并支持开启即自动订阅。

## [2.1.34] - 2026-12-29

> 2.1.34 版本：内置「封面工坊」插件（`cover_studio`），提供纯 Go 零 CGO 双引擎封面渲染（FBZ 动态/静态引擎 + SubX Cover Studio 引擎）、直接复用 MediaHub 媒体服务器凭据并优先走 FBZ 原生封面上传接口自动回退 Emby/Jellyfin，以及 `/plugins` 独立 Apple Bento 浅/深双主题面板（PR #93）。

- **新增 · 纯 Go 零 CGO 双引擎封面渲染（PR #93）**：内置「封面工坊」插件（`cover_studio`），原生适配 `linux/amd64` + `linux/arm64`，容器镜像内置 `font-wqy-zenhei` 与 `font-dejavu` 中英文字体并支持 9 套字体预设及自定义 TTF/OTF 上传；融合 FBZ 动态/静态引擎（8 款构图，支持静态 PNG/JPEG 与严格 `<= 8 MiB` 自适应 256 色抖动动态 GIF）与 SubX Cover Studio 引擎（8 款布局 × 16 套精选主题与 Design Schema v1、自动统计条目数角标及离线几何占位兜底）。
- **新增 · 复用凭据自动回退上传与定时备份回滚（PR #93）**：直接复用 MediaHub 现有媒体服务器客户端与加密凭据，优先走 FBZ 原生封面上传接口并自动回退标准 Emby/Jellyfin 接口；支持单库持久化配置、实时预览/下载/批量应用、模板保存与 JSON 导入导出、自定义素材上传、5 段 `Asia/Shanghai` Cron 定时刷新，以及覆盖前自动备份旧封面与一键回滚。
- **新增 · `/plugins` 独立「封面工坊」面板（PR #93）**：新增 `/plugins` 独立 Apple Bento 浅/深双主题「封面工坊」面板（`cover-studio.js`/`cover-studio.css`/`cover_studio.html`），零活跃 `backdrop-filter` 与零水平溢出。

## [2.1.33] - 2026-12-29

> 2.1.33 版本：新增管理员严格白名单与防 SSRF 外部海报代理接口 `GET /api/proxy/external_poster`，恢复豆瓣与 Bangumi 封面正常加载且保留 TMDB 优先（PR #91）；适配 qBittorrent v5.3+ 推种 JSON 成功响应与 `HTTP 409 Conflict` 只读去重核验，终止自定义 RSS 30 分钟循环失败（PR #92）。

- **新增 · 豆瓣与 Bangumi 外部海报代理（PR #91）**：新增管理员严格白名单与防 SSRF 外部海报代理接口 `GET /api/proxy/external_poster`（放行 `img[1-9].doubanio.com` 携带 Referer 与 `lain.bgm.tv` 封面并自动将 `http://lain.bgm.tv` 规范化升级为 `https://`，禁重定向、拨号期私网拦截、带内存与磁盘缓存并接入 `clear_cache`），同步更新订阅中心海报墙、仪表盘卡片/详情浮窗与热门引擎，恢复豆瓣与 Bangumi 封面正常加载且保留 TMDB 优先。
- **修复 · qBittorrent v5.3+ 推种兼容与 HTTP 409 去重（PR #92）**：适配 qBittorrent v5.3+ `/api/v2/torrents/add` JSON 成功响应（校验 `failure_count == 0` 且含新增/挂起成功计数，异常严格 fail-closed），遇到 `HTTP 409 Conflict` 时复用同一会话只读核验 `/api/v2/torrents/info`（兼容 BitTorrent v1/v2 与混合磁链 `infohash`），确认客户端已存在后记为重复跳过并同步自定义 RSS 状态，终止 30 分钟循环失败。

## [2.1.32] - 2026-12-29

> 2.1.32 版本：恢复独立「缺失管理」（`/gaps`）桌面侧边栏、移动端导航、全局搜索与仪表盘入口，取消默认跳往 `/subscriptions?tab=gaps` 并从订阅中心移出合并页签（保留 `/subscriptions?tab=gaps` 安全 302 跳转至 `/gaps` 并收紧 `/subscriptions` 管理员权限）；完整对齐并默认启用 FBZ 原生缺集对接（`fbz_native`），补齐分页游标保护、数据源切换、FBZ 库 UUID 排除过滤、显式扫描与缓存强制刷新、单集/整季批量忽略恢复，并清理 `gaps` 相关页面全部活跃 `backdrop-filter`（PR #90）。

- **优化 · 恢复独立「缺失管理」入口并移出订阅中心合并页签（PR #90）**：恢复独立「缺失管理」（`/gaps`）桌面侧边栏、移动端导航、全局搜索与仪表盘入口，取消默认跳往 `/subscriptions?tab=gaps` 并从订阅中心移出合并页签，同时保留 `/subscriptions?tab=gaps` 安全 302 跳转至 `/gaps` 并收紧 `/subscriptions` 管理员权限。
- **新增 · 完整对齐并默认启用 FBZ 原生缺集对接与页面渲染清理（PR #90）**：默认启用 FBZ 原生缺集对接（`fbz_native`），兼容线上 `/api/admin/missing-episodes/summary` 与 `?status=missing&limit=200` 全量字段及分页游标保护，新增数据源切换、按 FBZ 库 UUID 排除过滤（安全忽略旧 Emby ID）、显式触发 FBZ 扫描与缓存强制刷新、单集/整季批量忽略恢复，并清理 `gaps` 相关页面全部活跃 `backdrop-filter`。

## [2.1.31] - 2026-12-29

> 2.1.31 版本：精简订阅中心 Tab 2（「规则与导入」）生产环境交互，移除「规则测试沙盒」卡片及规则模板「沙盒试跑」按钮并将副标题更新为「规则模板与导入」；同时将「规则模板库」升级为全宽卡片与自适应多列 Apple Bento 网格布局，并清理沙盒相关前端死代码与样式（PR #89）。

- **优化 · 订阅中心 Tab 2 移除规则测试沙盒并精简交互（PR #89）**：订阅中心 Tab 2（「规则与导入」）移除「规则测试沙盒」卡片及规则模板卡片上的「沙盒试跑」按钮，页头副标题更新为「规则模板与导入」，面向生产环境精简交互。
- **优化 · 规则模板库升级全宽自适应 Bento 网格与前端清理（PR #89）**：「规则模板库」升级为全宽卡片与自适应多列 Apple Bento 网格布局（桌面端双/多列等高且底栏对齐、移动端单列零溢出），并清理沙盒相关前端死代码与样式。

## [2.1.30] - 2026-12-29

> 2.1.30 版本：恢复独立「工单大厅」（`/requests_admin`）侧边栏/移动端/全局搜索/仪表盘入口、取消默认 302 跳转并从订阅中心移出合并页签（保留「库内缺集」与全状态计数修复，PR #87）；修复 RSS HTML 描述清洗剥离显式 TMDB 链接的问题，并补全 WEB 制作组识别与同分辨率未知来源（`SourceRank=0`）横向防重复洗版护栏（PR #88）。

- **优化 · 恢复独立「工单大厅」入口并移出订阅中心合并页签（PR #87）**：恢复独立「工单大厅」（`/requests_admin`）侧边栏、移动端、全局搜索与仪表盘入口，取消默认 302 跳转并从订阅中心移出合并页签（保留「库内缺集」与全状态计数修复）。
- **修复 · 保留 RSS HTML 显式 TMDB 链接与防未知来源横向洗版（PR #88）**：修复 RSS HTML 描述清洗时剥离 `<a href="...themoviedb.org/...">` 显式 TMDB 链接的问题（规范化保留且不受 400 字符截断丢失），并补全 WEB 制作组识别及同分辨率未知来源（`SourceRank=0`）横向防重复洗版护栏。

## [2.1.29] - 2026-12-29

> 2.1.29 版本：修复自定义 RSS 择优洗版（`quality_wash`）3 项 MoviePilot 对齐缺陷（PR #84），补齐无画质标签 `.strm` 剧集/电影 `skip_exists` 命中与媒体流基线兜底、RSS 描述显式 TMDB 链接锁定及 MP 挂起池键规范化；修复求片请求中「追新」与「求片」按 `request_type` 跨全状态计数偏差（PR #85）；并将订阅中心 Tab 1 默认筛选调整为「追更中（active）」且默认按最新更新排序（PR #86）。

- **修复 · 自定义 RSS 择优洗版 3 项 MoviePilot 对齐缺陷（PR #84）**：修复无画质标签 `.strm` 剧集/电影正确命中 `skip_exists`（优先读取 Emby/FBZ `MediaStreams` 补全基线并清理陈旧挂起池），优先提取 RSS 描述内显式 TMDB 链接锁定媒体 ID 防止同名错配，并在导入与运行时规范化 MP 挂起池 `release_key`/`item_key`。
- **修复 · 求片请求「追新」与「求片」跨全状态准确计数（PR #85）**：修复求片请求列表中「追新」与「求片」按 `request_type` 跨全状态统计不准确的问题。
- **优化 · 订阅中心 Tab 1 默认筛选与排序策略（PR #86）**：将订阅中心 Tab 1 默认筛选调整为「追更中（active）」，并默认按最新更新排序。

## [2.1.28] - 2026-12-29

> 2.1.28 版本：完成订阅中心 Phase 2 升级（PR #80），统一缺集自动补齐（`gap_autofill` 13 源统一流水线）、新增订阅中心缺集/求片双视图、旧菜单重定向与仪表盘摘要升级；同时将「好好看 (HHKan)」无损迁入订阅中心「资源站 (Tab 5)」原生管理并移出插件中心（PR #82），支持配置单源落库、旧密钥加密 Token 幂等迁移（`WithLegacyPluginSecretKey`）、SSRF 安全外部 sidecar 客户端与并发搜索优化。

- **新增 · 缺集自动补齐统一流水线与订阅中心 Phase 2 升级（PR #80）**：统一缺集自动补齐（`gap_autofill` 13 源统一流水线），新增订阅中心缺集/求片双视图，完善旧菜单重定向与仪表盘摘要升级。
- **重构 · 好好看 (HHKan) 无损迁入订阅中心资源站 Tab 5（PR #82）**：将「好好看 (HHKan)」无损迁入订阅中心「资源站 (Tab 5)」原生管理并移出插件中心，实现配置单源落库、旧密钥加密 Token 幂等迁移（`WithLegacyPluginSecretKey`）、SSRF 安全外部 sidecar 客户端与并发搜索优化。

## [2.1.27] - 2026-12-29

> 2.1.27 版本：新增 `mediahub custom-rss` 服务端运维子命令（`list` / `upsert` / `import-mp` / `run`，PR #81），支持标准输入（`--file -`）无明文迁移与运维自定义 RSS 择优洗版 / 自定义订阅任务，具备全脱敏 JSON 输出、AES-256-GCM 加密落库、默认 `--dry-run=true` 安全演练、输入体积上限校验与零 HTTP / 后台调度副作用。

- **新增 · `mediahub custom-rss` 服务端运维子命令（PR #81）**：新增 `list` / `upsert` / `import-mp` / `run` 子命令，支持标准输入（`--file -`）无明文迁移与运维自定义 RSS 择优洗版 / 自定义订阅任务。
- **加固 · 全脱敏输出与安全演练机制（PR #81）**：支持全脱敏 JSON 输出、AES-256-GCM 加密落库、默认 `--dry-run=true` 安全演练、输入体积上限校验与零 HTTP / 后台调度副作用。

## [2.1.26] - 2026-12-29

> 2.1.26 版本：原生迁移 MoviePilot 双 RSS 订阅任务（`RssQualitySubscribe v1.2.0` 与 `RssSubscribe v2.1`，PR #79），补齐统一画质评分 v2、电影双槽位与 REMUX 保护、跨库剧集全分页防降级基线校验、首下择优等待池、5 段 Cron 独立调度、MP 存量脱敏导入 API 与订阅中心 Tab 4 Apple Bento 管理界面。

- **新增 · 原生迁移 MoviePilot 双 RSS 订阅底座（PR #79）**：新增 `0009_custom_rss_tasks.sql` 数据表结构与 AES-256-GCM 加密存储及 fail-closed 挂起池，完整承载 `RssQualitySubscribe v1.2.0` 与 `RssSubscribe v2.1` 双任务模型。
- **新增 · 统一画质评分 v2、双槽位与严格防降级引擎（PR #79）**：内置统一画质评分 v2 与硬门槛拦截，支持电影 `1080p + 4K` 双槽位共存与 REMUX 保护、严格防降级判定及跨库剧集季集全分页基线校验。
- **新增 · 首下等待择优池与 5 段 Cron 异步独立调度（PR #79）**：支持首下等待择优池与同发布第 3 轮兜底机制，配备 5 段 Cron 异步独立调度器，避免多任务阻塞主订阅链路。
- **新增 · MP 存量脱敏导入与 Tab 4 Apple Bento 管理界面（PR #79）**：提供 MoviePilot 存量配置、记录与历史脱敏导入 API，并在订阅中心 Tab 4 新增独立前端模块 `pt-custom-rss.js` 的 Apple Bento 卡片化管理界面。

## [2.1.25] - 2026-12-29

> 2.1.25 版本：上线订阅中心 Tab 1/4/5 三项体验升级（PR #75），完成订阅中心「已完成」归入「待洗版」队列与全链路状态筛选对齐（PR #77）及「115 自动巡检」工具条迁移（PR #74），大幅加速仪表盘「我的媒体库」接口（PR #78），并修复桌面端侧边栏窄屏与缩放排版问题（PR #76）。

- **增强 · 订阅中心 Tab 1/4/5 三项体验升级（PR #75）**：Tab 1 海报墙来源角标移至左上角，新增追更缺集角标、3 位数集数防截断与百分比 + `5px` 渐变进度条；Tab 4 刷新保留当前页签与脱敏 PT 搜索结果并新增「仅看还差集」智能比对筛选；Tab 5 新增多源资源站工具栏、勾选保存与并发实测连通验证。
- **优化 · 仪表盘「我的媒体库」接口加速（PR #78）**：解耦 `/api/stats/libraries` 与重型 `GetOverview` 聚合，新增 10 分钟轻量缓存与陈旧兜底，显著提升首页媒体库卡片加载速度。
- **增强 · 订阅中心「已完成」归入「待洗版」队列与全链路对齐（PR #77）**：将「已完成」订阅归入「待洗版」队列，并统一全链路状态筛选、5 卡 KPI 统计与批量状态切换体验。
- **重构 · 订阅中心「115 自动巡检」工具条迁移（PR #74）**：将「115 自动巡检」工具条从内容订阅页迁移至「规则与导入」页签，进一步精简主订阅视图操作密度。
- **修复 · 桌面端侧边栏窄屏与缩放排版修复（PR #76）**：修复桌面端侧边栏在窄屏与浏览器缩放场景下的排版异常、徽标换行错位，以及搜索框与收起按钮被裁剪的问题。

## v2.1.24 (2026-12-29)

> 2.1.24 版本：新增桌面端侧边栏自由调宽（PR #71），上线统一 115 多源订阅流水线与求片桥接一期（PR #70），并完成订阅中心交互减负与 Apple Bento / M3 视觉全面升级（PR #72）。

### 新增与优化
- **桌面端侧边栏自由调宽（PR #71）**：支持拖拽侧边栏右边缘自由调节宽度（`180–380px`、自适应页面缩放与 `45%` 视口上限、本地记忆持久化、双击重置、键盘微调及 `180px` 极窄模式防溢出排版）。
- **统一 115 多源订阅流水线与求片桥接一期（PR #70）**：新增局域网/回环代理安全校验（阻断云元数据与 DNS 重绑定 SSRF）、13 源统一「资源源总控」（4 个插件源 + 9 个原生资源站排序/开关/积分上限管理）、订阅中心 115 自动巡检调度器与 FBZ/Emby 实时入库核销、FBZ 与门户求片统一桥接防双跑及人工工单隔离，并加固影巢 `max_credit=0` 免费/已解锁放行、115 `/电影` `/剧集` 分类与 `{Title} ({Year}) {tmdbid=X}` TMDB 锚点目录解析及求片重置/删除/手动结单解除托管闭环。
- **订阅中心交互减负与 Apple Bento / M3 视觉全面升级（PR #72）**：将内容订阅工具栏 4 枚管理按钮迁至「规则与导入」顶部快捷操作卡片，全面精修顶栏与 Tabs 2–5（规则双栏并排、榜单 3×3 胶囊开关与平台品牌色、PT 双区胶囊与搜索对齐、资源源总控 13 源渐变首字卡片），保持 `24 % N === 0` 满格海报墙与零 `backdrop-filter` 60fps 流畅滚动。

## v2.1.23 (2026-12-29)

> 2.1.23 版本：修复多架构 Docker 镜像 `linux/arm64` 误嵌 `amd64` 二进制的构建问题并新增 ELF 架构校验；修复仪表盘 Bento 卡片在窄屏与浏览器缩放场景下的状态胶囊溢出与卡片底部裁切。

### 修复
- **Docker 多架构原生交叉编译与 ELF 校验**：`builder` 阶段改用 `FROM --platform=$BUILDPLATFORM golang:1.24-alpine` 原生交叉编译，移除 `ARG TARGETOS` / `ARG TARGETARCH` 硬编码默认值避免覆盖 BuildKit 自动平台参数，并在 `Dockerfile` 及 `release-build.yml` 静态二进制发布流程中新增 ELF `e_machine` 校验（`amd64=3e00` / `arm64=b700`），彻底杜绝 `linux/arm64` 镜像误嵌 `amd64` 二进制。
- **仪表盘 Bento 缩放与窄屏排版**：解除 `@container dash-bento (max-height: 235px)` 对 `.dash-dl-bar` 与 `.dash-subs-kpis` 的固定 `height: 46px` 覆盖，统一改为 `height: auto; min-height: 46px`，并上调下载概览换行断点至 `470px`、优化状态胶囊紧凑横向滚动，避免缩放换行后胶囊溢出撞击任务行；补齐窄屏 1 列（`max-width: 379px`）及 2×2 KPI（`max-width: 340px`）组合下的按高行截断档位，消除订阅与下载卡片底部半截裁切，同时保持桌面端标准视口 `0px` 双栏等高。

## v2.1.22 (2026-12-29)

> 2.1.22 版本：优化订阅中心海报墙响应式列数彻底消除底部留白，并升级 PT 搜索结果为 MoviePilot 风格 7 维多选筛选工具栏与综合筛选面板（PR #66，维持 60fps 零新增 `backdrop-filter`）。

- **优化 · 订阅中心海报墙消除底部留白（PR #66）** 将 `@container sc-wall` 列数断点调整为整除 `24` 的 `2/3/4/6/8` 列（移除 `5` 列与 `7` 列断点），固定 `state.pageSize = 24` 确保非末页行行满排且缩放无重拉闪烁，收敛桌面端 `#sc-root` 底部间距为 `pb-28 md:pb-8`，并新增 `24 % N === 0` 单测护栏。
- **增强 · MoviePilot 风格 PT 搜索多维筛选工具栏（PR #66）** 升级订阅中心 PT 搜索结果筛选条，支持左侧紫色资源总数胶囊、默认排序下拉（默认/做种数/文件大小/发布时间/评分/站点）、站点/季/促销状态/视频编码/质量/分辨率/制作组 7 维多选胶囊（同维 OR / 跨维 AND）、综合筛选双向同步面板与一键重置，完整适配浅/深双主题并维持 60fps 零新增 `backdrop-filter`。

## v2.1.21 (2026-12-28)

> 2.1.21 版本：全面重构订阅中心为 MoviePilot 交互风格（PR #64），升级满幅纯净海报卡与点击弹窗全功能设置，合并「规则模板」与「MP 订阅导入」为统一的「规则与导入」工作区并精修视觉，同时支持 MP 风格单一站点与多站点 PT 搜种及直推下载（完整保留 60fps 零模糊滚动性能）。

- **交互 · MP 风格纯净海报卡与点击弹窗全功能设置（PR #64）** 订阅中心海报墙卡片精简为满幅 `2:3` 海报，底部仅展示标题与季/集数进度（剧集附带底部 `3px` 细进度条、电影显示类型与年份），移除卡片内模板/目录文本、命中来源徽章与三个内联操作按钮（悬停或批量选择时浮现多选框，表格视图完整保留）；点击整张卡片（或键盘回车）打开订阅编辑弹窗，顶部新增带小海报的订阅摘要条与可选起始/总集数输入，底部集成「立即搜索」「PT 搜种」「删除订阅」与「保存订阅」闭环操作。
- **合并 · 「规则与导入」一体化页签与前端视觉精修（PR #64）** 订阅中心顶栏由 6 页签精简为 5 页签，将原「规则模板」与「MP 订阅导入」合并为「规则与导入」（兼容 `mp-import` 旧别名）；上方采用 `5:7` Apple Bento 双栏重构规则模板库（标题独立成行不挤压、媒体类型中文化、底部独立操作条）与规则测试沙盒（模板下拉占满整行不截断、清理多余反引号），下方紧接紧凑化的 MoviePilot 离线 JSON / 只读 API 订阅导入与防重预览卡片。
- **增强 · MP 风格单一站点 / 多站点 PT 资源搜索与直推下载（PR #64）** 将「PT 资源搜索与下载」卡片提至「PT 订阅与站点」页签顶部，新增单站/全站/自定义站点下拉与站点胶囊一键「单搜」、全选/清空/反选、PT 站点表行内「搜资源」快捷跳转、媒体类型筛选及回车即搜；搜索结果支持点击站点状态标签秒切单站、客户端即时筛选（规则命中/免费/关键词）与多维排序（评分/做种/体积），并支持折叠面板覆盖本次推送的下载器、保存路径与分类，推送后实时标记「已推送」。

## v2.1.20 (2026-12-28)

> 2.1.20 版本：彻底解决订阅中心（`/subscriptions`）滚动卡顿问题（PR #62），消除 96+ 并发 `backdrop-filter` 合成层风暴、优化隐藏全局 Toast 合成开销与 `app-runtime.js` 图片类变更全页重扫，实测滚动帧率由 28.3 FPS 提升至满帧 60.0 FPS。

- **性能 · 订阅中心海报墙与页面滚动合成层优化（PR #62）** 移除海报墙卡片内勾选框、状态徽章与底部微角标共 96 处 `backdrop-filter: blur`，显式覆写吸顶工具栏 `.sc-toolbar` 的模糊与 `will-change: transform`，并在 `/subscriptions` 页面作用域内关闭吸顶顶栏、移动端底部 Dock、侧边栏底部及表格工具栏/表头的实时模糊改用高对比微透实色表面；将 `.sc-poster-card` 的 `content-visibility: auto` 替换为 `contain: layout style paint`，精简卡片阴影与悬停动效（移除滚动中频繁触发的 `translateY`、`box-shadow` 过渡与图片 `scale(1.03)`），GPU 合成层由 137 层降至 14–18 层，实测滚轮滑动稳定 60.0 FPS、零丢帧。
- **性能 · 全局隐藏 Toast 与 `app-runtime.js` DOM 监听减负（PR #62）** `#global-toast.app-toast-card` 在隐藏态默认关闭 `backdrop-filter` 并设为 `visibility: hidden`（仅 `.is-visible` 展示态恢复毛玻璃与可见性），消除全站常驻不可见模糊层；优化 `app-runtime.js` 全局 `MutationObserver` 与 `scheduleDomSync`，跳过懒加载海报 `<img>` 切换 `is-loaded` 等非弹窗属性变更触发的全文档按钮/弹窗重扫，同时保留弹窗 `syncDialogs()` 与新增节点无障碍规范化行为。

## v2.1.19 (2026-12-28)

> 2.1.19 版本：精简移除系统设置页「天气服务」卡片（PR #60），同时将订阅中心海报墙升级为 6–8 列紧凑排版并完成 TMDB 海报代理全链路加速（PR #60）。

- **精简 · 移除系统设置页「天气服务」卡片（PR #60）** 移除 `/settings` 页面「天气服务」配置卡片及 `settings.js` 中 `toggleQweatherHost`、回显逻辑与 `weather_*` 保存字段，防止无对应 DOM 时触发前端报错（保留后端兼容接口以维持既有契约测试）。
- **优化 · 订阅中心紧凑海报墙与 TMDB 海报代理全链路加速（PR #60）** 海报墙 `@container` 断点加密为桌面 6–8 列紧凑卡片（移动端 2 列、`pageSize=24` 整除列数不留空位、操作按钮单行不换行）；前端海报墙切换为 `size=w185`（体积缩减约 3 倍），前 6 张首屏 `loading="eager" fetchpriority="high"`，其余 `loading="lazy"` + `content-visibility: auto` 平滑淡入。后端 `proxy_pwa.go` 新增高并发连接池（`MaxIdleConnsPerHost=24`）、`512` 条内存缓存、`7` 天原子落盘持久化磁盘缓存（`X-Proxy-Cache: DISK`）、`single-flight` 并发去重、`10` 分钟 `404` 负缓存与 `private, max-age=604800, immutable` 浏览器缓存。

## v2.1.18 (2026-12-28)

> 2.1.18 版本：修复 FBZ 原生用户头像代理识别与观影榜跳转详情页 15s N+1 卡死（PR #57），同时升级订阅中心 Apple Bento 海报墙双视图并全面移除 Dry-Run 限制进入实测可用态（PR #58）。

- **修复 · FBZ 原生用户头像代理与观影榜详情页秒开（PR #57）** `serveUserImage` 优先对接 FBZ 原生 `/api/users/{uuid}/avatar`（兼容 36 位连字符与 32 位 hex UUID 规范化，明确 404 增加 60s 短负缓存并跳过无效的 Emby `/Users/.../Images/Primary` 回退）；`EmbyAnalyticsAdapter.ResolveRecentPosters` 切断批量空返回后的串行 `GetItemDetail` N+1 回退（仅在无批量接口或报错时受限于最多 8 条 / `2.5s` 超时），`handleUserDetails` 仅解析 `top_fav` 单张海报（`2s` 超时）；`/details` 首屏非阻塞直出、增加防竞态序号与大小写/连字符无关 UUID 匹配，并将饼图容器固定为 `h-60 md:h-64` 消除高度抖动。
- **美化 · 订阅中心 Apple Bento 海报墙与移除 Dry-Run（PR #58）** 「内容订阅」页签新增默认「海报墙」与「表格（行首缩略海报）」双视图切换（`localStorage` 持久化）并升级 4 枚语义微色差 KPI 卡与下拉控件；同步修复仪表盘白金观影榜头像因 `naturalWidth === naturalHeight` 误隐藏非正方形 FBZ 头像的问题。前后端全面移除 Dry-Run 开关、试运行按钮、筛选与仪表盘 `Dry-Run` 徽章（保留历史数据库列与 `would_push` 审计行不删库），缺省 `dry_run` 直接进入真实执行模式（后台定时轮询开关仍保持默认关闭防撞车）。

## v2.1.17 (2026-12-28)

> 2.1.17 版本：全面美化仪表盘「订阅概览」与「下载概览」Apple Bento 双卡并新增管理员专用安全海报代理（PR #54），同时修复白金观影榜「未知用户」并按当前 FBZ 用户体系合并统计（PR #55）。

- **美化 · 仪表盘「订阅概览」与「下载概览」Apple Bento 双卡升级（PR #54）** 统一双卡内边距、顶栏交互与 `52px`/`46px` 顶部指标带（误差 `0px`），订阅概览新增语义微色差 KPI 瓷砖与 2 列 TMDB 海报迷你卡网格（新增管理员专用 SSRF 安全缓存代理 `/api/proxy/tmdb_poster` 并支持集数进度展示），下载概览新增智能种子标题清洗（`parseTorrentDisplay`）与分辨率/季数微徽章、零值状态降权与精致渐变进度条，并同步优化两张卡片的详情浮窗及浅/深双主题与移动端适配。
- **修复 · 白金观影榜「未知用户」与 FBZ 实时播放合并对照（PR #55）** `LegacyEmbyUserDirectory` 新增 `mediahub.db` 6 张历史绑定表只读兜底并在主程序常驻挂载（不依赖已停用 Emby 的 `users.db`）；`PlaybackAnalyticsAdapter.GetTopUsers` 合并旧 Emby 快照与 FBZ 实时播放活动；`analytics.Service.GetTopUsers` 在 FBZ 模式下按当前 FBZ UUID/用户名规范化聚合时长与次数、剔除不在当前 FBZ 的孤立旧账号，同步恢复用户头像与详情页钻取。

## v2.1.16 (2026-12-28)

> 2.1.16 版本：修复仪表盘 2x3 自适应排版（PR #47）与下载器旧版 ENC2 凭据兼容/防封禁退避（PR #48），新增癫影纯 Go Cookie 适配器（PR #49）与系统设置原生下载器配置卡片（PR #50），并精简移除订阅中心自动化模块（PR #51）及 Emby 自动重启与已归档插件（PR #52）。

- **修复 · 仪表盘 2x3 自适应 Bento 排版（PR #47）** 校准订阅概览与下载概览卡片的 `@container` content-box 高度断点与选择器权重，修复 `2x3` 卡片首尾行裁切、3 位数电影/剧集统计截断、拖拽手柄压住徽章与右下角浮动图标遮挡问题，并保障移动端自由高度不塌陷。
- **修复 · 下载器旧版 ENC2 凭据兼容、qB 5.3.0 登录与防封禁退避（PR #48）** `ingestion.Store` 原生支持以 `MH_LEGACY_SECRET_KEY*` 解密旧版 `ENC2:` 凭据且解密失败严格闭锁拒发密文；补齐 qBittorrent 请求 `Referer` 与 `ptsub` 对 qB 5.3.0 `HTTP 204` 登录响应的兼容；仪表盘下载探测新增按凭据指纹隔离的 90 秒鉴权失败退避，杜绝轮询触发 qBittorrent IP 封禁。
- **新增 · 癫影（dian115）纯 Go Cookie 模式资源站适配器（PR #49）** 在订阅中心资源站新增第 9 个站点「癫影 (Dian115 · Cookie)」（默认关闭，AES-256-GCM 加密存储 Cookie），支持连通检测、HTML/JSON 搜索与同站最多 6 页详情展开、标准签到/解锁及严格 `max_credit` 未知价格闭锁与截断响应防重试保护（严禁闭源 SDK、TLS 伪装与反爬绕过）。
- **新增 · 系统设置页精简与原生下载器配置卡片（PR #50）** 移除 `/settings` 已迁入插件中心的「媒体转存」与「附加安全事件订阅」卡片并补齐空值保存保护；新增原生 Apple Bento「下载器配置」管理卡片（`#downloader-clients`）支持 qBittorrent / Transmission 增删改查与连接测试（新增默认校验 TLS、留空密码测试仅在同 `EscapedPath` 目标回填），并打通仪表盘弹窗与洗版配置页跳转。
- **重构 · 移除订阅中心「自动化」页签与 SubX 二期自动化模块（PR #51）** 清理订阅中心 Tab 7 前端、`/api/subscription-center/automation*` 路由与 `internal/domain/automation` 后端模块（TG 自动监控入库统一由插件中心承接），完整保留迁移 `0008`、历史日志与前 6 个订阅页签。
- **重构 · 插件中心移除 Emby 自动重启与已归档插件（PR #52）** 移除 `emby_restart`、`smart_collections` 与 `re0_to_fcloudpan` 注册项、面板模板/脚本与专用路由，插件中心收口为 9 个活跃插件并不再展示「已下线 / 已归档插件」区域（历史 SQLite 库表保持不动）。

## v2.1.15 (2026-12-28)

> 2.1.15 版本：合入订阅中心原生 Apple Bento 全量重写（PR #43）、SubX 二期自动化中心（PR #42）及仪表盘订阅与下载概览卡片（PR #45），并永久移除运行事件中心（PR #44）。

- **重绘 · 订阅中心原生 Apple Bento 重写（PR #43）** 订阅中心前端彻底移除外部 M3 样式，按 MediaHub 原生 Apple Bento 体系全量重写，覆盖 7 个功能页签与 11 个弹窗/抽屉的浅/深双主题统一、零缺失 Tailwind 样式类、原生 `window.showConfirm` 确认框与移动端底栏安全区适配。
- **新增 · SubX 二期自动化中心（PR #42）** 新增数据库迁移 `0008`（全部自动化开关默认关闭），上线 Telegram 定时 Bot 任务、Telegram 关键词与数值迟滞阈值触发、纯 Go 4 源多数票企微动态公网 IP 探测告警与 CookieCloud 摘要校验；内置共享账号单会话租约锁、断线重连/凭据热重载/风控熔断及 AES-256-GCM 凭据（含代理 URL）加密存储与脱敏回显，64 位 `access_hash` 全程字符串无损透传。
- **新增 · 仪表盘订阅与下载概览卡片（PR #45）** 移除首页「当地天气」卡片与天气轮询并自动迁移旧布局，新增原生 Apple Bento「订阅概览」与「下载概览」卡片、详情弹窗及只读汇总接口（实时展示已配置下载器速率与任务进度，离线时平滑回退近期 PT 推种动态，不恢复独立 `/downloads` 页面）。
- **重构 · 移除运行事件中心（PR #44）** 永久移除无用的「运行事件中心」（`/operations` 页面、19 个 `/api/operations*` 接口与全部导航/搜索/权限入口），完整保留既有数据库迁移与其他模块依赖的共享底层逻辑。

## v2.1.14 (2026-12-28)

> 2.1.14 版本：合入 SubX Phase 1B 多源资源站中枢（PR #40），新增 8 站纯 Go 适配器（默认全关，不含 dian115）、115 分享链接批量验活、白名单外链展开、规则门控打分与选择快照及 M3「资源站」标签页，并完成跨站凭据/降级剥离、解锁积分上限与防 DoS 安全加固。

- **新增 · 多源资源站适配器中枢与 115 批量验活（PR #40）** 迁移 `0007_resource_providers.sql` 新增 `resource_provider_configs`（全凭据 AES-256-GCM 加密，默认全关）与 `resource_selection_snapshots`；洁净室实现 `mikan`、`guanying`（含平方取模 PoW 与 JS 对象解析）、`wn4k`、`framehdr`（CSRF 签到与解锁）、`quanyibao`（RPC 与 `#__NUXT_DATA__` 纯 Go 解码）、`juying`（零内置密钥）、`sidhub`、`gimy` 共 8 站适配器（明确不含 `dian115`，零反爬绕过）；同步落地 `check_115_link` 批量免登验活与 `telegra.ph`/`graph.org`/`tgraph.xyz` 严格白名单外链展开。
- **新增 · 规则门控打分、选择快照与入盘核验（PR #40）** 复用 Phase 1A 规则引擎（默认放行单文件 ISO、拦截 `/BDMV/`/`/VIDEO_TS/`/`.m2ts`/`.vob` 碎片与赌博词），持久化候选 `selected`/`skipped` 决策快照，接入 `ShareTransferVerifier` / `OfflineTransferVerifier` 入盘核验，并在 `/subscriptions` 新增 Material Design 3「资源站」标签页（全接口 `RequireAdmin` RBAC 保护）。
- **加固 · 安全边界与防 DoS 保护（PR #40）** 重定向按严格同源剥离 `x-app-id` 等敏感头并防 HTTPS->HTTP 降级泄密；强制默认 `max_credit=0` 拦截付费解锁并禁止请求体抬高上限；补齐 PoW hex/迭代/`ctx` 取消、JS 扫描防二次复杂度、NUXT DAG 步数预算与记忆化、瞬时 115 错误不误缓存、代理凭据脱敏及外链 `Content-Type`/总页数上限。

## v2.1.13 (2026-12-28)

> 2.1.13 版本：合入洁净室重构的统一内容订阅中心（PR #35）与原生 PT 订阅引擎（PR #37），并启用 GitHub Actions 云端 CI 与多架构镜像/静态二进制发布流水线（PR #36、PR #38）。

- **新增 · 统一内容订阅中心与榜单自动订阅（PR #35）** 洁净室实现统一内容订阅管理、可复用规则模板与测试沙盒（默认放行单文件 ISO、拦截 BDMV/VIDEO_TS/.m2ts/.vob 多文件原盘碎片与赌博词）、TMDB/豆瓣/Bangumi 热门榜单自动订阅与 FBZ 库内去重、MoviePilot 订阅预览导入、多通道搜索与 115 目标目录直转闭环及 Material Design 3 管理界面。
- **新增 · 原生 PT 订阅与站点管理引擎（PR #37）** 支持 AES-256-GCM 站点凭据加密存储、RSS 2.0/Atom 与 M-Team v2 / NexusPHP 站点适配、MoviePilot 活跃站点导入与只读状态快照、qBittorrent multipart 推种与跨源/分集防重，并完成跨站凭据/重定向剥离、SSRF 与单集追更防误跳过加固。
- **工程 · GitHub Actions 云端 CI 与多架构发布流水线（PR #36、PR #38）** 新增自动化 Go Vet/Race Test/前端测试 CI 及 Tag 驱动的云端多架构镜像（GHCR + Docker Hub，含 `io.mediahub.version` / `io.mediahub.changelog_b64` 标签）与 Linux amd64/arm64 静态二进制 Release 资产发布流程。

## v2.1.12 (2026-12-28)

> 2.1.12 版本：进一步加固 115 备用小号离线中转在「离线任务已存在」场景下的安全复用与同级目录防护（PR #32），杜绝误分享父目录或临时根目录，完善 10008 错误码识别与失败态优先判定。

- **加固 · 115 备用小号离线中转已存在任务恢复与同级目录安全防护（PR #32）** 兜底分享严格拦截父目录 `existingTargetCID` 与临时根目录 `tempRootCID`，并在 `FileID` 缺失/为 `"0"` 时禁止回退返回父目录 `CID`，防止误分享同级无关文件及误删托管目录；独立识别 `errNo`/`errno`/`errcode == 10008` 及非 2xx JSON 错误体（保留 Cookie 脱敏），并在轮询中优先判定失败态 `Status == -1` 于 `PercentDone >= 100` 之前，补全并发竞态与边界回归单测。

## v2.1.11 (2026-12-28)

> 2.1.11 版本：合入自动追更防误抓与防重复转存全链路修复（PR #31），新增好好看（HHKan）115 回落集数覆盖硬校验、稳定资源去重标识与播出日 20:00 宽限窗口；同步修复 115 备用小号离线「任务已存在」复用、求片工单管理直达详情页及追剧日历海报回退与剧名合并问题。

- **修复 · 自动追更误抓旧分集包、降级覆盖与重复转存（PR #31）** 新增 `episode_coverage.go` 集数覆盖硬校验，严格拒绝不含任何缺集的候选包并防止低画质回落覆盖已入库高画质剧集；修复好好看资源去重标识生成 `hhkan:0:0` 的缺陷，改为稳定非零 slug 并联动 `last_dispatched_slug` / `gap_transfer_marks` / 历史事件去重；接入 `Asia/Shanghai` 播出日 20:00 宽限窗口避免零点空跑，并修正通知仅上报实际命中集数。
- **修复 · 115 备用小号中转离线「任务已存在」复用** 在中转离线返回任务已存在错误时复用现有离线任务而非直接失败（`f35dc2e`）。
- **修复 · 求片工单管理跳转与追剧日历海报/缓存归并** 求片工单管理页（`/requests`）支持直达媒体详情页而非搜索页（`a787b8c`）；追剧日历（`/calendar`）新增剧集海报代理回退并按剧名归并旧缓存与 FBZ 条目（`e8a07e7`）。

## v2.1.10 (2026-12-25)

> 2.1.10 版本：上线追剧日历（`/calendar`）同日同剧集合并卡片与桌面端 `4:5` 毛玻璃悬停预览（PR #29），支持连续/跳集精确分段、跨季严格隔离与缺失集定向检索；同步修复洗版管理（`/refine`）顶栏标题与操作按钮在窄屏下的挤压与溢出问题。

- **新增 · 追剧日历（`/calendar`）同日同剧集合并显示与桌面端毛玻璃悬停预览（PR #29）** 同日多集自动归并为单张卡片并精确分段显示集数（连续集 `S01E19-E20`、跳集 `S01E19, E21`），列头同步去重统计剧集部数，跨季/同名异 ID 严格隔离；部分入库自动定向检索缺失集；桌面端支持零抖动 `4:5` 毛玻璃悬停预览与完整键盘无障碍交互，弹窗新增分集明细列表。
- **修复 · 洗版管理（`/refine`）顶栏标题与操作按钮自适应防挤压** 优化顶栏窄屏堆叠与操作按钮换行布局，移除多余 `flex-basis: 280px` 占位，消除按钮挤压标题与溢出卡片边界问题。

## v2.1.9 (2026-12-25)

> 2.1.9 版本：合入 15 项核心功能升级与全栈修复（PR #13–#27），上线「统一洗版工作台」与「纯 Go MKV/MP4 容器头 Range 探测」，新增内容排行「禁 R18」双层过滤与关于页紧凑 Bento 更新时间轴，加固管理员专属后台登录与全量 12 插件契约安全，并完成追剧日历、用户管理、机器人助手、播放历史、去重管理、仪表盘卡片及 TG/115/Docker 发版全链路优化。

- **新增 · 统一洗版工作台（PR #24）** 合并原 `/insight` 质量盘点与 `/refine` 洗版管理为一体化洗版工作台，整合画质总览、忽略列表与批量洗版操作，精简导航结构并保留旧路径兼容跳转。
- **新增 · 纯 Go MKV/MP4 容器头字节 Range 探测与数字/外文片名匹配（PR #21）** 零外部依赖实现 MKV/MP4 文件头 Range 字节解析（精准识别编码/分辨率/HDR/杜比视界），补齐数字与外文目录名匹配及跨季防串片保护，解决 115 未转码原画与外文目录导致的 118 条 `unknown` 探测异常。
- **新增 · 内容排行「禁 R18」正交筛选与双层媒体库屏蔽（PR #16）** `/content` 内容排行页新增「禁 R18」正交过滤开关，结合后端双层媒体库屏蔽策略精准剔除成人库条目，兼顾全库排行与纯净浏览体验。
- **新增 · 关于页版本更新概括时间轴与防 XSS Markdown 渲染（PR #17）** `/about` 页面上线紧凑 Bento 版本更新概括时间轴，自动解析 `CHANGELOG.md` 展示各版本核心变更并通过白名单安全 Markdown 渲染阻断 XSS 风险。
- **加固 · 后台登录仅限管理员与媒体服务器动态文案适配（PR #23）** 媒体服务器后台登录严格校验管理员权限、拒绝普通观众账号越权进入管理端，并按当前配置动态适配 **FBZ / Jellyfin / Emby** 登录与界面文案。
- **优化 · M3 / Apple Bento 多页界面与交互升级（PR #14 / #18 / #20 / #22）** 追剧日历升级紧凑卡片、海报角标与动态副标题（PR #14）；播放历史修复表格横向撑爆并接入视口自适应分页（PR #18）；用户管理列表与分页重绘为 M3/Bento 视觉风格（PR #20）；机器人助手重构为双列均衡 Bento 布局与紧凑表单网格（PR #22）。
- **修复 · 去重管理异步全库扫描与实时状态进度（PR #19）** `/dedupe` 改为后台异步全库扫描并提供实时扫描状态进度回报，同步补齐屏蔽媒体库过滤与白名单前后端契约。
- **修复 · 仪表盘「全站最近播放」同剧集拆卡与 FBZ 跳转降级（PR #15 / #26）** 修复同剧集多集播放被拆分为多张重复卡片的问题，修正最近播放 FBZ 剧集卡片跳转目标并对未映射旧记录做死链安全降级。
- **修复 · 插件中心全量 12 插件前后端契约与安全收敛（PR #25）** 完成 `/plugins` 全部 12 个插件的全量审计与修复，统一前后端接口契约、补齐 115 备用小号中转配置 UI，并修复多处 XSS 与 CSS 样式缺陷。
- **修复 · TG 推送中文集标兼容、115 目录延迟创建与 Docker 标签透传（PR #27 / #13）** 兼容 TG 资源中同集重复中文标签（避免误判跳过），将 115 目标目录创建延后至预检通过后执行避免空目录残留；修复 `Dockerfile` 运行阶段重声明 `VERSION` / `CHANGELOG_B64` 构建参数以确保镜像标签完整注入。

## v2.1.8 (2026-12-24)

> 2.1.8 版本：围绕生产稳定性与安全防线全面收敛，修复洗版 115 原生探测串片匹配与 FBZ `SeriesId`/`ParentId` 过滤偏差、升级 8 万+ 大库自适应完整分页拉取、加固 115 备用小号离线中转异步落盘校验、合入 15 项全仓安全/并发/前端稳定性修复，并完善小程序门户兼容接口与项目文档。

- **修复与增强 · 洗版管理 115 原生探测精准匹配与全量批探维护（PR #11 + FBZ 热修）** 严格拆分文件名/片名/季集匹配分与清晰度破平项杜绝串片误匹配，支持清洗片名与目录回退检索；修复 FBZ `/emby/Items` 仅传 `SeriesId` 忽略过滤导致串剧的问题（自动补传 `ParentId` 并在分集探查与自动重扫路径校验 `SeriesId`）；禁止未探测出有效分辨率时永久锁死缓存并自动失效历史脏缓存；保留 `Season` 整季总体积并按单集计算码率；画质评分统一钳制 `[0, 100]`；新增全量异常流式批探、115 限流熔断暂停续探与安全脏/串片缓存清理面板。
- **修复 · 大型媒体库自适应完整分页拉取（`emby_paging`）** 修复 8 万+ 条目媒体库全量扫描与自动重扫时单页响应超限（`response body too large`）或单页截断问题，统一改为基于 `TotalRecordCount` 的自适应完整分页拉取（遇超限响应自动折半页宽重试并支持上下文取消与防死循环上限保护）。
- **加固 · 115 备用小号离线中转异步落盘校验（`relay_offline` / `cloud115_relay`）** 针对 115 `/share/receive` 异步拷贝机制，在主号接收前建立目标目录快照（含瞬时失败重试）并轮询确认真实落盘新文件后再撤销临时分享与清理中转小号临时目录；若预快照失败或轮询超时，均保底保留分享与临时目录并抛出 `ErrRelayReceiveUnverified`，避免误删与中止拷贝。
- **加固 · 全项目安全、鉴权、并发与前端稳定性修复（PR #10 15 项修复）** 涵盖公开登录接口 TOTP 两步验证门控与权限同步、Telegram Bot Webhook 空 Token Fail-Closed 与常量时间比较、HDHive OAuth state 并发防重放、头像 SVG 存储型 XSS 防护、Bot 回调空指针与锁表清理、自动删除队列恢复防单写者自锁、115 批量探测锁粒度优化、前端爱影面板 XSS 转义与夸克二维码轮询/ObjectURL 释放、`Dockerfile.shadow` 根证书与时区补齐等。
- **优化 · 小程序/用户门户接口兼容与仓库文档重绘（`user_portal_compat` & `README.md`）** 新增小程序免登录 FBZ 实时统计兼容代理接口 `/api/user/bot/fbz-public-stats`（支持 `MH_FBZ_PUBLIC_STATS_URL` 覆盖、禁止跟随上游重定向、HTML/异常错误统一收敛为 JSON 502），并全面重绘 GitHub `README.md` 架构图与部署指南。

## v2.1.7 (2026-12-24)

> 2.1.7 版本：新增「电影 1080p + 4K 双槽位智能洗版去重」「115 备用小号离线中转兜底」「115 分享按目标缺失集精选转存」「洗版管理 Webhook 防抖自动重扫与已探测优先排序」及「小程序 FBZ 个人 115 账号自助绑定」，同步美化全局浮层通知卡与洗版搜片弹窗，并实现工单大厅 FBZ / Emby / Jellyfin 动态服务器文案适配。

- **新增 · 电影 1080p + 4K 双槽位智能洗版与去重（`movie_dual_wash`）** 同目录电影支持最优 4K 与最优 1080p 双版本和平共存，自动识别同槽位冗余低分副本及伴随高画质存在的 `<=720p` 版本并标记清理/安全回收，避免单版本一刀切误删。
- **新增 · 115 备用 VIP 小号离线中转兜底（`cloud115_relay`）** 当主号 115 离线配额不足时，自动无缝切换备用中转小号在临时目录完成离线下载、生成分享并秒传回主号目标目录（含配额/防重校验、Cookie 加密落盘与脱敏保护）。
- **新增 · 115 分享按缺失目标集精选转存（`share_episode_filter`）** 递归解析 115 分享快照并按目标缺失集号精确筛选，仅转存缺失分集；若分享包内无所需目标集则抛出 `ErrShareMissingTargetEpisodes`，自动跳过陈旧合集包并尝试下一候选资源。
- **新增 · 洗版管理 Webhook 防抖自动重扫与已探测优先排序** 新增 `refiner_auto_rescan` 协调器，结合 `notify` 媒体入库/删片/洗版信号自动触发快速增量同步或防抖全量重扫；列表默认将已探测条目排在未探测（`unknown`）之前，首屏直显真实低画质待洗版媒体。
- **新增 · 小程序 FBZ 115 自助绑定与临时会话安全清理** 打通微信小程序通过专用临时设备标识（`MiniProgram-115`）自助绑定/管理 FBZ 个人 115 账号；所有需要短时令牌的密码/账号操作均接入 `AuthenticateSession` + `CleanupEphemeralSession`，用完即销不残留幽灵设备。
- **优化 · M3 / Apple Bento 浮层通知卡片与洗版搜片弹窗美化** 全面重构全局 `#global-toast`（短提示保持紧凑胶囊，长通知升级为圆角语义卡片，含图标徽章、清晰标题/正文分层、等宽路径胶囊 Chips 与悬停暂停进度条）；洗版搜片弹窗顶部新增目标海报与当前画质对比卡，片源卡片升级三段式 2 行可读标题。
- **修复 · 工单大厅与缺集管理媒体服务器动态文案适配** 后端时间线（`status=7`/`8`）、MoviePilot 自动状态及前端 `EmbyLinks.serverLabel` 均按当前配置的 `server_type` 动态展示 **FBZ** / **Jellyfin** / **Emby**，消除 FBZ 环境下残留的「等待 Emby 入库」与「Emby Webhook」硬编码提示。

## v2.1.6 (2026-12-23)

> 2.1.6 版本：洗版管理全面升级为「剧集整季聚合洗版 + 115 原生探测与四源并发转存 + FBZ 原生接管 / STRM 双条件门控」，引入仅由 Webhook 变更失效的持久探测缓存，并打通管理端封面智能跳转与海报回查修复。

- **新增 · 剧集整季洗版聚合（告别数万单集刷屏）** 全库同步与 Webhook 增量更新将剧集分集自动按 `(剧集 + 季号)` 聚合为整季洗版条目（展示 `整季 S01`、集数统计、季总大小与最低短板画质），搜片自动附带季号并优先检索整季合集；封面图与跳转直连父剧集 `SeriesId`，彻底消除单集重复展示与多余探测。
- **新增 · 洗版 115 原生视频探测与四源并发洗版** 接入 115 原生 `/files/video` 与 `/files/search`（解码 `vdi`/`play_long`/体积/码率）支持单条与批量后台补全画质；洗版搜片升级为 **影巢 / 爱影 / 好好看 / TG 频道** 四源并发，并统一接入 115 原生「电影/剧集」分类目录与 `{Title} ({Year}) {tmdbid=X}` TMDB 锚点目录转存。
- **新增 · FBZ 原生接管（免 STRM）与 STRM 兜底双条件门控** 洗版设置新增「FBZ 原生接管洗版（免 STRM）」开关：仅当系统设置选择 FBZ 媒体服务器、开启原生接管且目标条目非 `.strm` 时，跳过 CMS `RebuildSTRM` 直转 115 并刷新 FBZ 云媒体库；选择 Emby/Jellyfin、未开启接管或操作 `.strm` 条目时全部自动回退至 STRM 兜底重建。
- **新增 · 持久探测缓存（仅 Webhook 变更时失效）** 新增 `refiner_probe_cache` 持久化表（按 `item_id` 与去扩展名路径 `path_key` 双键索引），探测结果在重启、再次批量探测与全库重扫（含 `.strm` 迁移 `.mkv`）期间永久保留、零重复探测；收到 `library.new` / `item.deleted` / 洗版换源 Webhook 时精准失效并增量刷新受影响条目。
- **修复 · 封面智能跳转、管理端海报回查与误报「待探测」** 新增 `GET /api/library/open/{item_id}` 服务端智能跳转（自动将分集归位到父剧集 `/tv/<series_id>`、按 TMDB+片名回查旧 UUID、已删条目回退 FBZ 搜索）并升级 `EmbyLinks` 类型路由；修复管理端 `/api/library/image` 误用门户成人过滤拦截正常库影片海报及剧集单集 TMDB ID 偏差；识别蓝光 `.iso`/`BDMV`（`蓝光目录`）与 `480p` 文件名，修正已探测出分辨率但无编码时的误报「待探测」。

## v2.1.5 (2026-12-23)

> 2.1.5 版本：全面打通 FBZ 实时播放流水/海报与本地时区统计，洗版管理查询性能提升 300 倍（5.4s → 15ms），升级用户管理开服模板（VIP全库/正经库/涩涩库）与机器人助手 Apple Bento 界面，三大列表页升级全屏铺满自适应分页并移除 AI 助手入口，同步收敛 Carbon 独立审查全部 P1/P2 问题。

- **新增 · FBZ 播放流水、海报与本地时区全链路对齐** 接入 FBZ `/api/admin/activity-logs?category=playback` 自动配对 `started`/`stopped` 播放会话，并与历史库按时间融合（独立合成 ID、单飞合并请求与深翻页下推）；修复数据洞察流水账、播放历史与缺失/洗版剧集海报对不上 FBZ 条目的问题；内置 `time/tzdata` 修正容器 CST 时区与 `/api/history/stats` 本地零点统计。
- **优化 · 洗版管理毫秒级查询与筛选条重构** 为 `refiner_items` 新增 `(score, item_id)` 复合索引、优化屏蔽库过滤 SQL、引入带代数版本号与 5 分钟 TTL 的汇总/计数缓存及媒体库目录缓存，8 万+ 媒体列表翻页耗时由 5.4s 降至 ~15ms；修复 DV+HDR 双减导致的 SDR 统计偏差，并将筛选区压缩为紧凑单行自适应分段条。
- **重绘 · 用户管理开服模板与机器人助手 Apple Bento 升级** 用户管理接入 FBZ `/api/admin/libraries` 权威 `isAdult` 标记，将 KPI 与行内标签升级为「全部库 · VIP / 正经库 / 涩涩库」开服模板并修复空表挤压与排版异常；重构 `/bot` 机器人助手页面为均衡 Bento 布局，消除底部空白断层并新增锚点导航、Webhook 一键复制与弹窗 `Escape` 快捷键。
- **优化 · 三大核心列表全屏铺满自适应分页与 AI 助手下线** 解除缺失管理、洗版管理、工单大厅 `1640px` 宽度限制并扩展 4/5 列超宽屏容器网格，接入应用缩放壳（`ep-zoom-change`）与 `ResizeObserver` 联动，缩放或收起侧边栏自动重算 `列数 × 行数` 铺满整屏（滚动与移动端地址栏伸缩不误重置页码与勾选）；修复未编入 Tailwind 的半像素字号类导致路径中文退化为 16px 等宽字体的问题；全面移除系统设置、缺集快速入库与工单大厅中的 AI 助手 UI 入口。
- **加固 · Carbon 独立代码审查全量收敛** 修复视口自动分页滚动偏移误判、`/api/history/stats` UTC 零点统计、FBZ 用户筛选 60s 目录缓存与原始 UUID 上下文保留、洗版缓存并发代数版本号防脏读、成人库启发式词边界与测试脱敏。

## v2.1.4 (2026-12-22)

> 2.1.4 版本：合入好好看生产命名与防误冷却增强（PR #8），将缺失管理与洗版管理全面升级为工单大厅同款 Apple Bento 设计并接入容器自适应，新增影巢（RE0）标准 OAuth 2.0、代理与自建轻量中转网关 `re0-relay`，并修复插件图标隐身与公开仓库脱敏清理。

- **合入 · 好好看生产补集匹配与防误冷却加固（PR #8）** 适配内置 `hhkan` 网关 `Type == ""` 常规剧集/动漫卡片并严格拦截电影（区分支柱剧集分类与通用流派标签）；支持按季拆分 VOD 排序、Emby `OriginalTitle` 单次分页预拉取与按季隔离缓存；扩展 `[连载分集]`/`[第XX集]`、中文单集/区间及磁力 `dn` 开头发布站水印前缀核验；同剧已有成功提交且触发 `ProbeMax` 截断时跳过误写 `no_resource` 冷却，并新增纯数字汇总日志 `hhkan gap autofill summary`。
- **重绘 · 缺失管理与洗版管理 Apple Bento 升级** 统一复用工单大厅设计底座，拆出独立可点击 KPI 速览卡、吸顶毛玻璃筛选工具栏与大屏 3 列响应式 Bento 卡片网格（洗版管理支持卡片/列表双视图切换并记忆偏好）；基于 CSS Container Queries（`@container`）解决侧边栏展开及任意窗口宽度下的挤压与底栏裁切问题。
- **新增 · 影巢（RE0）标准 OAuth 2.0 与自建轻量中转网关 `re0-relay`** 原生直连模式升级为标准 `re0.me` OAuth 2.0 一键授权、401 单飞自动续期及可选 HTTP/SOCKS5 代理（带账密加密落盘与脱敏展示）；同时提供零第三方依赖的独立 Go 中转网关 `cmd/re0-relay`（`deploy/re0-relay`），支持服务端托管 `X-API-Key`、客户端仅填网关地址即可 OAuth 自动发现与免 Secret 授权。
- **修复 · 插件中心图标显示与公开仓库清理** 修复预编译 Tailwind 缺失 `sky` 渐变类导致爱影资源中心图标隐身、TG 监控图标渐变断层的问题并补充回归单测；通用化 `EmbyLinks` 域名映射并完成配置、脚本、文档与测试脱敏。

## v2.1.3 (2026-12-22)

> 2.1.3 版本：合入四源自动补集闭环（PR #6 TG 频道监控三源兜底 + PR #7 内置好好看四源兜底），上线 FBZ 求片实时 Webhook 联动、未完结剧集「追更中」自动跟进与影巢 1 小时错峰缓存，并修复 CMS 鉴权重入死锁及 Carbon P2 安全加固。

- **合入 · 四源自动补集闭环（PR #6 + PR #7）** 完整打通 **爱影 → 影巢 → TG 频道 → 好好看** 四级自动补集链路：修通 TG 频道监控后台定时巡检、HTTP/SOCKS5 代理抓取、`/share/snap` 单集精确核验与 Quark 0 条目异常分类；内置好好看接入第 4 兜底源，支持单轮 3 次上限、事务预占去重、`BatchThrottle` 单点记账、预检失败原因保留及全局 115 `剧集` 目录自动复用。
- **新增 · FBZ 求片实时联动与未完结剧集「追更中」** 移除冗余定时同步开关与配置面板，工单大厅精简为内置自动联动并保留单键「检验」；未完结连载剧集部分入库后自动转入「追更中」状态持续跟踪缺集，不触发超时告警且防止被 FBZ 状态覆写。
- **优化 · MP 状态后台缓存与影巢 1 小时串行错峰检测** 工单大厅 MoviePilot 状态改为内存缓存与后台预热，影巢自动状态改为按片 1 小时缓存 + 15 秒串行错峰探测，彻底消除高频重复搜索与状态闪烁。
- **修复 · CMS 鉴权重入死锁与主源不可用自动接力** 修复 `cloud-media-sync` 登录失败触发 `authMu` 重入自锁的问题；当主源临时不可用时，FBZ 已批准工单自动接力多源调度器或设置冷却重试，避免静默掉队。
- **加固 · Carbon 独立代码审查 P2 收敛** 含凭据代理 URL 落盘加密存储、补齐 `TGChannelAdapter` 空 fetcher 明确报错、收紧 `hhkanConfigBool` 显式 `null` fail-closed 行为与全局 115 目录解析空值防护。

## v2.1.2 (2026-12-21)

> 2.1.2 版本：内置好好看协议与全局 115 离线目录复用，合入爱影/影巢并集补集与自动降级（PR #5），新增 TMDB 锚点目录闭环、洗版前后画质通知与 TG 频道监控后台实跑。

- **新增 · 好好看（hhkan）协议内置与全局 115 复用** 将好好看 HTTPS/TLS 签名与 AES-256-CBC 解密协议直接内置于 Go 进程中，不再依赖外部 `hhkan-api` 容器；离线下载自动复用全局 115 目标目录、演练开关及分类/TMDB 锚点子目录。
- **合入 · 爱影/影巢并集补集与自动降级（PR #5）** 单剧缺集支持首选源无资源/部分覆盖/受限时无缝降级并集补齐；移除爱影本地日配额硬锁，支持月度配额跨月自动恢复；打通 Symedia 影巢直转与 `INSUFFICIENT_POINTS` 免费资源兜底；同步修复 Carbon 审查指出的全源限流后游标提前推进与多季求片冷却时间被覆写两处边界问题。
- **新增 · TMDB 锚点子目录与待入库偏差巡检** 115 转存与离线任务支持自动创建 `{Title} ({Year}) {tmdbid=X}` 锚点目录，并定期核对待入库工单的 MoviePilot 整理结果，发现 TMDB 识别偏差立即推送告警。
- **优化 · 洗版替换画质对比通知** 解析被替换旧版文件规格并反查媒体库保留新版，洗版通知清晰展示前后画质变化。
- **修复 · TG 频道监控补缺后台轮询实跑** 补齐独立定时轮询器与空链接预过滤、单频道超时隔离及去重键重试修复，真正进入生产自动巡检转存。

## v2.1.1 (2026-12-20)

> 2.1.1 版本：上线求片批量「自动接单」与「待审批自动审批」网盘优先调度引擎、115 转存自动按电影/剧集分类、内外网 FBZ 卡片跳转自适应及工单大厅 Toast/工具栏交互修复。

- **新增 · 批量自动接单与待审批自动审批** 工单大厅多选悬浮栏新增「自动接单」，工具栏与策略弹窗新增「待审批自动审批」联动开关；后台统一调度器按 **影巢 / 爱影 → 好好看 → TG 频道监控** 顺序优先检索网盘资源转存 115（标为待入库并发送带跳转按钮的 Telegram 通知），无匹配资源时自动兜底推送 MoviePilot 订阅（含幂等去重与 FBZ 原生工单状态同步）。
- **修复 · 115 转存与离线自动分类目录** 影巢手动/自动转存、爱影转存、好好看 115 离线与 TG 频道转存未指定自定义目录时，自动在 115 默认入库目录下按 `media_type` 解析/创建 `电影` 或 `剧集` 子目录（带并发 singleflight 与目录搜索兜底），彻底解决文件落入根目录导致 MoviePilot 无法自动整理的问题。
- **优化 · 内外网 FBZ 卡片跳转自适应** `EmbyLinks` 根据当前访问域名自动路由跳转目标：内网 `mh.example.com`（及局域网地址）跳转 `https://fbz.example.com`，外网 `admin.example.net` / `portal.example.net` 跳转 `https://fbz.example.net`，并支持 FBZ 搜索与路径解析。
- **修复 · 工单大厅 Toast 弹窗与工具栏自适应** 移除 `.ra-toast` 上覆盖 Alpine `x-show` 的 `display: inline-flex !important`（消除页面刷新后残留空绿勾胶囊的问题），媒体库检测未入库改为中性 `info` 轻提示并增加防抖；优化筛选标签栏换行布局，解决「已超时」标签被挤压裁切的问题。
- **加固 · Carbon 独立代码审查全量修复** 修复 TG 监控表真实表结构查询与防误转存别片/错季/单集匹配校验，补齐自动接单影巢积分上限、频控与最低评分/体积门槛，串行化 FBZ 回写并收紧子管理员对全局自动接单配置的写权限。

## v2.1.0 (2026-12-20)

> 2.1.0 版本：全面升级工单大厅、洗版管理、用户管理与爱影面板 UI 体验，精简下线冗余模块，并修复 TG 频道监控补缺实跑转存与机器人指令对齐。

- **重绘 · 工单大厅 Bento 升级** 全新统一日/夜 Bento 视觉规范，新增可点击 5 列求片 / 4 列报错指标速览卡、大屏 3 列响应式卡片网格与紧凑型 FBZ 原生求片同步条，重绘 6 大业务弹窗并消除预编译 Tailwind 缺失类；同步修复批量选择跨视图锁死、批量删除双重确认、通知设置按钮子元素点击与自动接单开关滑块不显示问题。
- **重绘 · 爱影资源中心面板** 参照影巢资源中心视觉结构完整重写，支持概览、账号授权、搜索设置与测试搜索四标签页及统一暗色质感。
- **优化 · 洗版管理与用户管理** 洗版管理新增「屏蔽媒体库」配置入口（支持后端查询过滤与扫描裁剪）并统一暗色弹窗/徽章质感；用户管理 10 张统计卡升级为桌面端 5×2 Bento 网格。
- **修复 · TG 频道监控补缺实跑模式** 移除强制 dry-run 覆盖，改由界面「自动入库总开关」直接控制真实转存，自动回退 `cloud115` 默认目标目录，并支持历史试跑记录一键重试转存。
- **优化 · 机器人内置指令速查与菜单** 后台「内置指令速查」1:1 对齐当前 Go 机器人真实指令并修复长命令排版重叠，同步优化 Telegram 帮助与管理员卡片交互。
- **下线 · 精简冗余模块** 正式移除「消息中心」「风险管控」页面入口及「智能合集」插件，保持管理后台侧边栏与插件中心清爽简洁。

## v2.0.16 (2026-12-19)

> 2.0.16 版本：本地子账号权限严格按 local_users.permissions 校验，并修复工单大厅子账号操作。

- **修复 · 子账号越权访问** 补齐管理员接口的页面权限 scope：未授权的 /api/settings、/api/users、插件、审计、风险等接口统一返回 403；仪表盘与工单页改用只读的公开设置子集与最小用户目录接口。
- **修复 · 工单大厅子账号操作** requests_admin / requests_approve 子账号可正常使用 FBZ 原生求片同步、多源搜片/转存与删除审核，按钮与接口权限保持一致。
- **修复 · 会话与权限同步** 本地账号权限在每次请求时按数据库刷新，角色变更/禁用立即生效；启动时清理历史无效 session 残留。

## v2.0.15 (2026-12-19)

> 2.0.15 版本：机器人个人中心去掉积分区块，只保留账号与播放信息。

- **下线 · 个人中心积分信息** 机器人 /profile 不再显示积分余额、排名、累计获得/消费与签到天数；这些数据仍保留在库中。

## v2.0.14 (2026-12-19)

> 2.0.14 版本：机器人播放数据改为读媒体服务器（FBZ）实时数据。

- **修复 · 机器人播放数据来源** 个人中心与 /history 改为读取 FBZ 的已看条目（按最近播放排序），不再显示冻结在 12-16 的旧 Emby 播放库；FBZ 不提供累计观看时长时不再展示该字段。

## v2.0.13 (2026-12-19)

> 2.0.13 版本：积分功能下线，机器人移除全部积分/娱乐类命令。

- **下线 · 积分与娱乐指令** 机器人不再提供 /checkin、/points、/rank、/shop、/transfer、/gift、/rob、/pk、/upk、/lottery、/scratch、/hb、/grab；帮助菜单、命令列表与个人中心按钮同步移除，签到不再发放积分，历史积分数据保留不删除。

## v2.0.12 (2026-12-19)

> 2.0.12 版本：Telegram 绑定与媒体服务器（FBZ）共用同一份数据，解绑可真正清除。

- **修复 · TG 绑定双写** 机器人 /bind 成功后写入 FBZ 用户档案的 Telegram ID，/unbind 用空值清除（FBZ 把 null 视为不修改）；媒体服务器上手工设置的 Telegram ID 会在机器人启动时导入本地绑定表。

## v2.0.11 (2026-12-19)

> 2.0.11 版本：Telegram 绑定与媒体服务器（FBZ）共用同一份数据。

- **修复 · TG 绑定双写** 机器人 /bind 成功后同步写入 FBZ 用户档案的 Telegram ID，/unbind 一并清除；媒体服务器上手工设置的 Telegram ID 会在机器人启动时导入本地绑定表，两边不再各存一份。

## v2.0.10 (2026-12-19)

> 2.0.10 版本：115 绑定状态改为读媒体服务器（FBZ），不再依赖本地空表。

- **修复 · 115 绑定状态来源** 用户管理与「未绑定 115」统计改为读取 FBZ `/api/admin/users` 的 `preferredCloud115AccountId`（即「仅使用小号播放」的 115 账号），本地绑定表降级为缓存；FBZ 不可用时自动回退本地数据并给出告警。

## v2.0.9 (2026-12-19)

> 2.0.9 版本：接入影巢账密同步，兼容企业微信官方 AES 密钥，并修复媒体库封面不刷新。

- **新增 · 影巢账密同步** 影巢资源中心支持填写 Symedia 登录账密，同步账号名、到期时间、今日签到与签到历史，并可在 MediaHub 内触发签到；未填账密时保持原有 Open API 行为。
- **修复 · 企业微信 EncodingAESKey** 兼容企业微信后台随机生成的 43 位密钥（末位字符可能带非零填充位），修复真实回调校验返回 503 的问题。
- **修复 · 媒体库封面缓存** 没有版本参数的封面图片改用 5 分钟短缓存，动态封面工坊重新生成后无需硬刷新即可看到新封面。

## v2.0.8 (2026-12-18)

> 2.0.8 版本：修复剧集卡片封面缺失。

- **修复 · 剧集封面缺失** 年度海报与播放记录中的剧集条目改用所属剧集封面；海报兜底搜索会自动去掉 `SxxExx` 后缀再查剧名，避免只显示占位图。

## v2.0.7 (2026-12-18)

> 2.0.7 版本：修复用户中心画像统计为空的问题。

- **修复 · 用户中心画像统计为空** 门户用户 ID 为 FBZ UUID，而播放记录仍使用旧 Emby 32 位 ID；新增按用户名映射到历史播放 ID，恢复观影时长、趋势、设备/客户端、生物钟、徽章与年度海报等统计数据。

## v2.0.6 (2026-12-18)

> 2.0.6 版本：新增影巢原生直连、企业微信双向回调与 115 自动转存，并修复公网回调路由和 Cloud115 dry-run 兼容。

- **新增 · 影巢原生直连接入** 影巢资源中心新增「本地 / 原生直连」账号模式，支持配置影巢 Open API 应用 Secret 与用户 Access Token；可直接读取昵称、积分、签到、每周额度、等级和 VIP 状态，并打通搜索、解锁与自动签到。
- **新增 · 企业微信双向回调** 新增公网 `GET/POST /api/v1/wecom/callback`，实现企微签名校验、AES 加解密、CorpID 校验、管理员 UserID 白名单与消息去重。
- **新增 · 微信 115 自动转存** 管理员在企微应用发送 115 分享链接、磁力或 ed2k 链接后，自动转存到 `cloud115` 默认目录或唯一配置文件夹，并通过企微应用回推结果。
- **修复 · 公网门户回调路由** 企微回调同时挂载到主服务与用户门户，并加入门户 allowlist，避免公网 edge 转发到 `10308` 后 404。
- **修复 · Cloud115 dry-run 兼容** 转存与离线下载改为遵循 `cloud115` 插件自身的 dry-run 配置，关闭 dry-run 后可正常真实转存。

## v2.0.5 (2026-12-18)

> 2.0.5 版本：优化影巢解锁设置界面，并清理历史签到记录与解锁队列。

- **优化 · 影巢解锁设置界面** 账号复用、自动签到、积分保护、解锁速率与到期提醒改为卡片式布局，新增状态标签、统一输入控件与更清晰的保存操作区。
- **维护 · 清理影巢历史数据** 清理旧签到记录（保留最近有效签到）与历史解锁队列，减少面板历史数据加载。

## v2.0.4 (2026-12-18)

> 2.0.4 版本：新增云端版本检查，恢复影巢自动签到接口与调度器，并修正插件 dry-run 配置。

- **新增 · 云端版本检查** 更新日志弹窗新增「云端检查」按钮，可对比 Docker Hub 最新标签并直接展示对应版本的更新日志；结果缓存 10 分钟，支持手动刷新。
- **修复 · 影巢自动签到** 补回自动签到接口与调度器：`POST /api/plugins/hdhive/auto-checkin`，每天 00:00～00:30 自动执行；CMS 复用账号支持签到，面板新增自动签到开关、模式与立即执行按钮。
- **修复 · 插件 dry-run 配置** 影巢签到与解锁现在遵循插件自身的 dry_run 设置，不再被全局强制 dry-run 跳过。
- **优化 · DockerHub 更新日志标签** 发布镜像内置 `io.mediahub.changelog_b64` 标签，云端检查可直接读取对应版本更新日志。
- **修复 · Symedia 授权状态兼容** 兼容 Symedia Open API 的 `configured: true` + `reauth_required: false` 字段，未返回 `authorized` 时也能正确识别为已授权，避免面板误报未授权影响搜片。

## v2.0.3 (2026-12-18)

> 2.0.3 版本：补齐统一 Telegram 机器人运行时，打通用户中心与 FBZ / 历史积分账本，影巢资源中心支持 CMS / Symedia 复用，并优化用户中心海报布局。

- **新增 · 统一 Telegram 机器人运行时** 补齐 Go 版机器人：getUpdates 长轮询与 `/api/bot/webhook` 入口，支持 `/start /help /bind /unbind /profile /checkin /points /rank /shop /transfer /gift /rob /pk /upk /lottery /scratch /hb /grab /history /stats /request /myrequests /server /library /bind115 /register /code /renew /password` 以及管理员 `/check /search /now /latest /recent /calendar /weekly /monthly /yearly /whois /emby_restart`；支持群聊指令白名单、黑名单、入群限制、开放注册名额、每日签到积分与彩票定时开奖。
- **修复 · 机器人配置与安全** `/api/bot/settings` 脱敏 `webhook_token`，不再把未修改密钥重复写入 SQLite；修复注册名额状态字段、保存时清零批次计数、TG 用户名同步、开放注册通知、企业微信测试与媒体库类型显示。
- **修复 · 历史积分数据恢复** 从旧库恢复 `users_meta` 积分/有效期/线路配置 34 条，机器人签到、排行榜、转赠与个人中心显示真实历史积分。
- **修复 · 用户中心与机器人积分同步** 用户中心（门户）积分余额、签到与管理员积分调整统一读写旧版积分账本（`users_meta` + `point_logs`），按用户名映射历史 Emby 账号，与机器人签到、排行榜、转赠余额保持一致；同时移除已下线「用户到期提醒」的 `/notify` 机器人指令。
- **新增 · 影巢资源中心可选复用来源** 影巢（RE0）账号支持在 CMS 与 Symedia 之间切换复用：面板新增「账号复用来源」设置，Symedia 模式通过 Open API（`X-API-Key`）读取授权状态并复用 Symedia 的影巢账号；账号卡片、帮助文案与自动接单能力检测随来源动态显示。
- **优化 · 用户中心海报布局** 用户中心海报卡片缩小并改为每行 7 个（响应式 3/4/5/7 列），最新收录资源、镇站之宝、电影/剧集热播榜与搜索结果排列更紧凑。
- **修复 · 用户中心账号与 FBZ 对齐** 用户中心登录/注册/改密直接对接 FBZ（小A猪崽）：注册创建媒体服务器账号，改密同步到 FBZ，登录允许无密码账号；界面文案由 Emby 改为动态读取的媒体服务器名称（当前为 小A猪崽）。

## v2.0.2 (2026-12-18)

> 细节修复版本：修复历史 Emby 用户榜单名称与影巢资源中心 CMS 账号展示，自动接单复用 CMS 授权状态，并优化插件弹窗高度。

- **优化 · 影巢资源中心弹窗自适应高度** 弹窗由固定高度改为按内容自适应（上限 82vh），概览页消除底部大片空白，内容较长时自动滚动。
- **修复 · 自动接单「影巢未授权」提示** 自动接单能力检测改为复用 CMS 的 RE0 授权状态（`/api/hdhive/info`），设置浮窗直接显示影巢「已就绪」；影巢资源中心在 CMS 账号存在时隐藏本地「添加账号」入口，不再重复提示授权。
- **修复 · 影巢资源中心卡片账号信息** 通过 CMS `/api/hdhive/info` 拉取 RE0 账号快照，概览与账号卡片直接显示昵称、积分、等级、每周免费额度、累计签到与 VIP 状态，不再显示本地失效账号。
- **修复 · 榜单「未知用户」** 修正只读数据目录下 Emby `users.db` 无法打开的问题（SQLite 改用 `immutable=1` 只读模式），观影榜、播放历史与用户详情可正确还原历史 Emby 用户 ID 对应的用户名。
- **修复 · 媒体服务器客户端准入拦截** Emby/FBZ 请求显式携带 `MediaHub-Go/<版本>` User-Agent，并识别 FBZ 的 `403 CLIENT_BLOCKED` 响应，登录失败时返回明确的客户端准入提示，不再误报为用户名或密码错误。
- **优化 · 仪表盘卡片刷新速度** 取消天气、本周入库、今日待处理等非核心卡片的人为 2 秒延迟，改为并行立即加载；天气刷新直接复用刷新接口响应，页面刷新后这些卡片约 0.1 秒内完成填充。
- **优化 · 机器人统一为单 Token** 移除「公开机器人 / 用户机器人」双 Token 配置，统一使用一个 Telegram Bot（`tg_bot_token`），通知、测试与群聊/频道配置共用同一机器人；旧配置中的 `tg_user_bot_token` 会自动忽略/迁移，页面不再展示第二个 Token 输入框。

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