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

## v1.1.5 (2026-12-11)

> 正式发布：完全免费解锁版，补齐 TG 频道监控、频道面板与 quark115 跨盘转存能力。

- **新增 · 完全免费解锁版** 移除残留 Pro 授权校验与失效通知，所有功能直接开放。
- **新增 · TG 频道监控补缺** 电影 1080p + 4K 双版本/洗版（REMUX 最高 > 特效字幕 > 普通；1080 补 4K、4K 补 1080 BluRay），剧集整季高画质洗版。
- **优化 · TG 频道面板** 概览按最新排序记录，频道 + 状态胶囊筛选与搜索，频道页自主增减管理。
- **新增 · `/gaps` 与 `/refine` 接入 quark115** 全面接入夸克直接跨盘转存，解锁后进入现有转存队列并推进 CMS/STRM 与 Emby 刷新。
- **新增 · 用户中心 115 绑定** 普通用户 115 绑定入口、TG 用户机器人 `/bind115`，普通用户可调整已授权媒体库显示/隐藏。
- **优化 · `/gaps` 卡片紧凑化** 卡片高度统一压缩到 206px。

## v1.1.4 (2026-12-10)

> 新增「TG 频道监控补缺」独立插件，支持公开 Telegram 频道自动巡检与按规则精准入库，同时固化页面缩放防滚偏修复。

- **新增 · TG 频道监控补缺插件（`tg_channel_monitor`）** 默认监控 `@Lsp115` 与 `@QukanMovie` 公开频道，支持自定义频道、轮询间隔、dry-run 巡检、SQLite 游标去重与监控/配置/日志面板。
- **新增 · 精准补缺与库内无资源直入规则** 命中缺失管理或未完成求片工单自动入库（115 优先、`quark115` 兜底）；新增「库内无资源自动入库」独立开关，电影无库直入、剧集仅含 `S01` 起直入，库内缺 `S01` 时自动拦截 `S02+` 防残缺。
- **修复 · 页面缩放防滚偏与底部白边** `html[data-ep-zoom]` 与 `body` 改用 `overflow: clip` 并将 `#ep-zoom-shell` 固定在视口左上角，彻底消除焦点滚动导致顶部 Logo 被顶出及底部白边问题。
- **修复 · lsp115 Telegraph 二级页读取抖动** 频道巡检改为游标前置过滤，只对游标之后的新消息展开 Telegraph 二级页，首次初始化不再强展开历史；单篇读取加入 3 次短退避重试（0.5s/1.5s）并保留脱敏后的异常类型、地址与原因；单篇失败只延后本条消息（最多 2 轮）并在状态库留痕，不再因 1 篇拖垮同批其他消息。
- **修复 · 115 建目录返回体解析** 115 `files/add` 把 `cid`/`file_id` 放在响应顶层而非 `data` 内，原实现只读 `data` 导致「电影直转」在创建暂存目录时必定失败；现同时兼容顶层与 `data` 两种返回，并在缺失时回查父目录同名目录兜底。
- **修复 · 电影入库 CMS 目录行字段** 目录行的 `local_path` 应为其父目录、`local_name` 为目录名（`action=DIR`），原实现把目录自身写入 `local_path`，导致 CMS 同步把 STRM 归档进同名嵌套子目录；修正后与库内既有目录行约定一致。
- **优化 · TG 单季剧季号推定与 TMDB 瞬时重试** 剧集标题与分享文件名均未带 `Sxx`/`第x季`/`Season x` 且 TMDB 正片季数确定为 1 时，推定 `S01` 并提取 `E01`/`EP01`/`第01集`/纯集号/`E01-E08`/多文件集号，过滤样片、花絮、预告、ED/OP、特典等非正片文件；多季剧缺季号、BDMV/ISO、系列合集与 DeadLink 仍严格跳过。TMDB 外部查询增加 0.5s/1.5s 两次短退避，覆盖瞬时 `RuntimeError`、超时、连接与 JSON 解析错误，业务结果（未找到/不唯一）不重试。
- **修复 · 无库新剧仅整季从 S01E01 入库** 「库内无资源自动入库」的剧集分支新增严格门槛：分享必须可解析到 `S01E01`、至少 2 集且不能是单文件；单集、单文件、仅 `E02+` 或半截集一律记录 `new_tv_single_episode` / `new_tv_not_from_e01` 并跳过。已有库剧集（`series_id` 非空）的缺失管理与求片工单单集补缺不受影响。

## v1.1.3 (2026-12-09)

> 仪表盘与缩放体验全面升级：消除中等宽度 3 列断层留白，瘦身核心指标卡片，修复缩放下注释框偏移与右侧裁切，并同步完成后端 PlaybackInfo 500 与运维瘦身治理。

- **优化 · 仪表盘 4 列等比自适应缩放** 移除 1024px–1365px 的 3 列断层断点，桌面端 >=960px 始终保持 4 列零留白排布并平滑等比缩放，768px–959px 保持 2 列。
- **优化 · 核心数据卡片瘦身** 「媒体库储量」与「核心运营指标」默认尺寸由 `2x3` 压缩至 `2x2`，同步收紧数字字号与内边距。
- **修复 · 页面缩放注释偏移与右侧裁切** 将 `ep_page_zoom` 的 `transform: scale()` 迁至 `#ep-zoom-shell`，保持 `body` 为 `100vw/100vh` 且 `transform: none`。
- **新增 · 夸克转 115 跨盘入库插件** 支持夸克分享解析、分段下载、写入 115 及 CMS/STRM 自动入库刷新。
- **修复 · Emby PlaybackInfo 500 刷屏与运维瘦身** 质量扫描跳过 `Series/Season` 容器条目并加失败缓存与日志限流；清理历史备份与废弃归档释放 37+ GB NAS 空间。

## v1.1.2-snapshot (2026-12-07)

> 快照完成态修复：已验收的冻结快照不再显示为待执行，实时核验 Emby 存在性，并阻止同一 plan 重复执行。

- **修复 · 完成态快照同步** `ticket-state` 按 `plan_id`/`plan_hash` 关联已完成任务，实时查询 Emby 并返回 `snapshot_status`、已入库集数、缺失/错配数量、Emby 条目与核验时间。
- **修复 · 防重复执行** 同一冻结快照已有 completed 任务时，执行接口返回 `PLAN_ALREADY_COMPLETED`，不创建新任务、不重复转存。
- **修复 · 重新预览实时预过滤** 重新生成预览时按当前 Emby 已有集强制跳过，`prefiltered_existing` / `pre_filtered_count` 反映真实已存在数量。
- **优化 · 抽屉完成态卡片** 完成/已核验快照显示「已完成入库并验收（任务 #id）」、最新入库集数与禁用主按钮，并提供「重新核验 Emby」「重新生成新预览」入口。

## v1.1.2 (2026-12-07)

> 版本发布：应用版本同步到 1.1.2，包含 request-ai 助手 v5 的任务错误持久化、重试上限与阶段进度显示。

- **优化 · 版本来源统一** `APP_VERSION` 环境变量在启动时同步到 `views.APP_VERSION`，About 页面、页脚与模板上下文统一显示 1.1.2，避免代码默认值与部署环境不一致。
- **修复 · request-ai 失败可追溯** 任务失败时持久化 `error_details`（阶段、HTTP 状态、115 错误码、脱敏请求 URL）与 `terminal_reason`，不再只保留一行摘要。
- **修复 · request-ai 重试上限** 后台任务达到重试上限后停止自动重试并写入终止原因，避免无限空转。
- **优化 · request-ai 阶段进度** `stages_json` 逐阶段保存状态、详情与耗时，任务详情接口可返回完整的转存、归档、CMS 同步、Emby 刷新进度。
- **校验 · 铁甲小宝同步完整** Emby 条目实测 52/52 集齐全。

## v1.1.1 (2026-11-26)

> 正式版发布：单层精简镜像重构，全面优化仪表盘、工单大厅与缺失管理界面交互，修复影巢自动转存目录定位。

- **修复 · 自动接单 115 转存分类目录** 修复影巢自动接单解锁任务缺少 `media_type` 导致落入 `/115转存` 根目录的问题，自动按电影/剧集精准路由至监听目录。
- **修复 · 仪表盘趋势图缩放与卡片排版** 修复页面缩放模式下 Chart.js 趋势图二次缩小留白的问题（全站图表 100% 铺满）；优化“最近入库媒体 / 全站最近播放”海报列宽与顶部间距，双行标题完整无遮挡。
- **优化 · 工单大厅与缺失管理交互** 工单大厅升级极简大封面卡片与一体化分段式批量选择栏；缺失管理新增自定义磨砂排序菜单，媒体库筛选改为鼠标友好的多行胶囊，移除非必要的夸克弹窗提醒。
- **架构 · 单层镜像瘦身与空库首启兼容** 压层重构为单文件系统层，清理历史备份与废弃模块，完善全新空数据目录首次启动兼容。

## v1.3.86 (2026-11-08)

> 私有版修复：补齐 MoviePilot 搜索与 qBittorrent 连接测试，并保留缺失管理排序偏好。

- **修复 · MoviePilot 搜索兼容** 兼容平铺与嵌套资源格式，过滤异常条目与异常数值，避免循环引用导致搜索结果无法返回。
- **修复 · qBittorrent 连接测试** 兼容新版登录响应，区分账号、权限、反代、路径和限流错误，并校验真实版本接口。
- **优化 · 缺失管理排序** 排序选项持久化保存，刷新页面后继续使用上次选择。


## v1.3.84 (2026-10-26)

> 正式版发布：修复积分商城续期可能覆盖剩余有效期的问题，统一网页与 TG 的原子兑换、日期校验及订单追溯。

- **修复 · 商城有效期叠加** 网页与 TG 天卡、周卡、半月卡、月卡及随机续期统一按原到期日与今天的较晚日期叠加；兼容 ISO 日期时间、时区和首尾空格，日期无效时停止兑换，回滚积分与有效期。
- **安全 · TG 商城原子兑换** TG 与网页共用短事务兑换流程，按最新到期日计算；重复回调沿用持久化订单编号，不重复扣分或续期。权限恢复遵守管理员禁用，失败后台重试，外部通知与权限请求不占用数据库事务。
- **优化 · 续期订单追溯** 新订单回执保存原始到期值、计算基准、增加天数和新到期日，流水补充前后日期，方便核对；历史已损失天数不自动推测或覆盖，需结合备份与流水确认。

## v1.3.83 (2026-10-26)

> 正式版发布：修复缺集管理手动剧集组未按自定义集序匹配的问题，新增自动跟随 Emby 剧集组，保留手动覆盖与强制默认模式。

- **修复 · 缺集剧集组生效** 手动剧集组按分组季号和集序匹配 Emby 库存，不再使用原始季集编号误判；保留 TMDB 原始编号供核对，单剧与全量扫描共用规则。
- **新增 · 自动跟随 Emby 剧集组** 未设置手动覆盖时读取 Emby 返回的 TMDB 剧集组 ID，验证有效性及所属剧集后自动扫描；未设置或确认无效时回退默认季集，网络与认证故障保留旧结果，不视为无效 ID。
- **优化 · 集序来源设置** 提供自动跟随、强制默认、手动剧集组三种选择，手动设置优先；卡片显示组名及来源，无效自动配置显示回退提示；保存时避免与扫描并发覆盖，剧集组条目不再因完结免检而跳过更新。

## v1.3.82 (2026-10-14)

> 正式版发布：重点修复追剧日历排期、后台刷新与缺集扫描并发问题，完善续期码自动解禁及失败重试，增强用户数据库升级兼容与日志安全。

- **修复 · 追剧日历排期判断** 修复本周、下周排期误显示为空的问题；TMDB 超时或错误响应不再视为正常无排期，部分失败保留对应剧集旧数据，无可用缓存时明确提示查询失败。
- **优化 · 日历缓存与完结复核** 缓存按实际周起始日期保存并记录查询时间，避免跨周错位与旧数据长期不更新；刷新时重新核验完结状态，目标周已有播出记录仍可展示。
- **优化 · 日历后台刷新** 页面先返回可用旧排期，全量查询改为后台任务，降低长请求触发反向代理超时的风险；完整日历、详情浮窗与今日卡片展示阶段及完成数量，离开页面任务继续。
- **修复 · 日历重复全量核对** 持久化每周查询回执和有效期，刷新网页不再无条件重扫全部剧集；部分失败保留已查结果，全量失败采用短期冷却，手动刷新仍可重新查询。
- **修复 · 日历多集聚合** 恢复同日、同剧、同季多集更新的单卡片展示，本地缓存、后台刷新与旧数据回退使用统一规则；保留入库状态优先级，不合并不同日期或不同季。
- **优化 · 日历提示与错误诊断** 查询失败显示 HTTP 状态或网络异常类型，区分查询不完整与暂无已公布排期；失败提示支持手动关闭并记住当前会话状态，快速切换周次不再被旧请求结果覆盖。
- **优化 · 缺集扫描与日历协调** 后台只读请求采用有界排队，共用每服务最多六个连接，减少同时扫描和刷新时的连接冲突；支持等待超时与取消，停止缺集扫描不影响日历同地址请求，诊断增加等待连接数量。
- **安全 · 日历旧数据保留** Emby 剧集或单集读取失败不清空已有排期及入库状态，避免将已有单集误显示为缺失；仅更新成功查询的剧集，外部请求期间不持有数据库写事务。
- **修复 · 续期码自动解禁** 网页与 TG 共用续期流程，到期自动禁用账号续费后尝试恢复 Emby 权限，写入后回读确认；网络失败保存待同步状态，后台自动重试，重启后继续。
- **修复 · 续期码消费与防重** 续期日期、使用次数与回执在同一短事务提交，重复提交同一码不重复延长日期；多次使用码按真实额度消费，修复使用一次就提前失效的问题。
- **安全 · 续期禁用边界** 保留管理员、风控禁用及其他播放权限，不修改登录失败锁定阈值；到期扫描执行前复核最新有效期，并协调续期与禁用操作，避免旧名单再次禁用刚续费的用户。
- **修复 · 用户媒体库字段迁移** 新建表、启动升级与统一迁移补齐管理员媒体库权限及用户隐藏媒体库字段，合并重复迁移配置；无损保留已有权限、积分及到期数据，迁移失败不再静默忽略。
- **修复 · 访问日志兼容** 修复访问日志格式化反复出现参数解包异常的问题；凭证脱敏保留 Uvicorn 所需参数和状态码类型，继续保护请求地址中的密钥。

## v1.3.81 (2026-10-10)

> 正式版发布：重点增强数据库与 WAL 维护、备份恢复、大量用户管理、积分兑换和去重删除的可靠性，完善缺集扫描、外部服务隔离、Webhook 分发及日志隐私保护。

- **修复 · 积分续期写锁** 积分扣减、到期时间、流水与订单回执在同一短事务提交，Emby 权限同步移到事务外；同步失败持久化等待后台重试，遵守管理员禁用状态，不因网络失败重复扣费。
- **新增 · 兑换请求防重** 浏览器保存按用户和商品隔离的请求编号，网络结果未知时沿用编号重试；服务端按用户与请求编号保存回执，相同请求返回原兑换结果及当前余额，随机续期不会重新抽取，主动再次购买才创建新编号。
- **安全 · 去重删除再核验** 删除预览绑定操作账号与清单，五分钟有效且只能使用一次；执行前及逐项删除前重新检查实际媒体源、路径、大小与保留版本。阻止删光一组、删除多版本主条目和受保护合并集，超时或结果未知停止后续删除，逐项返回结果。
- **优化 · 请求线程边界** 求片提交、单集/批量追新与积分配置只在异步入口读取请求体，数据库及同步 HTTP 在工作线程执行；去重同步接口与积分娱乐接口移到线程池，同用户内存游戏状态串行操作，减少全站事件循环阻塞。
- **安全 · 统一凭证脱敏** 日志记录工厂保护后续创建的日志处理器及异常堆栈；统一过滤 URL 凭证、TG Bot 路径、授权头、Cookie、JSON 密钥及短密钥，前端事件、Webhook 与通知台账复用规则，保留正常用户与媒体 ID。
- **优化 · Webhook 逐处理器分发** 事件处理器任务原子持久化，队列繁忙时后台继续执行，已完成项不因同事件重试重复执行；重启中断的在途任务标记结果未知，不盲目重跑。运行事件详情展示执行记录，媒体入库事件可核实后只重试失败处理器；新增待执行上限和完成记录保留期限。
- **修复 · 缺集扫描 TMDB 404** 单个剧集、季或剧集组不存在时跳过该剧并继续扫描，保留其上次缺集结果；页面展示跳过数量、剧名和原因，通知中心明确提示未完成校验。单剧重扫失败不覆盖旧结果，认证失败或服务故障仍保留整轮旧结果；TMDB 请求异常不再输出含 API Key 的完整 URL。
- **安全 · 数据库维护边界** 健康检测、深度检测、修复和迁移改为工作线程执行；修复、迁移与恢复统一互斥，安全备份失败立即停止修改，维护过程展示备份与执行阶段。
- **修复 · 覆盖迁移原子性** 源数据库只读打开、迁移表名使用白名单；目标按表事务导入，清空与插入任一步失败整表回滚，正确处理复合主键并如实返回失败结果。
- **安全 · 保守结构修复** 自动修复不再删除和重建存量表；仅创建缺失表及执行已定义的字段升级，无法安全修复的核心字段保留原数据并明确提示兼容备份恢复或人工迁移。
- **优化 · 缺集扫描生命周期** 手动与定时扫描统一互斥，增加停止扫描、阶段与心跳状态、重启中断识别；任务提交数量有上限，失败或取消保留上次完整结果，手动任务结束写入通知中心。
- **优化 · 外部服务故障隔离** 媒体服务器、追剧日历、缺集渠道和系统连接诊断接入并发限制、默认超时、相同只读请求合并与连续故障冷却；仅公开系统信息与媒体库目录明确允许短期旧数据回退，授权和用户权限不使用此回退；写请求不自动重试。
- **安全 · 副管理员业务权限** 页面与业务 API 使用统一校验，增加查看、编辑及独立删除授权，支持缺集、下载、质量盘点、去重、日历及用户/历史只读访问；旧页面授权保留查看编辑，删除须单独授权，本地角色和权限撤销即时生效。
- **优化 · 后台队列容量** 机器人命令、普通事件和封面任务使用有界独立队列，通知优先处理；队列满时明确记录投递失败并提示重试，不再无限堆积。运行事件中心诊断摘要增加队列容量、服务冷却、维护与扫描状态，不包含令牌或消息正文。

- **优化 · 安全恢复数据库** 恢复前暂存并校验数据库完整性、表字段及版本，检查磁盘空间并强制生成当前数据库备份；使用 SQLite 事务式备份接口恢复，不直接覆盖主库或删除 WAL；繁忙时停止、恢复后校验失败时尝试回退，回退失败保持维护状态；成功后旧会话和 API Token 失效，提示重新登录及重启建议
- **优化 · 用户列表后台性能** 汇总数据短期单次构建，缓存有限数量的筛选排序结果，切页复用；Emby 用户拉取合并并发请求，修改后失效缓存；权限恢复改为独立单实例后台同步，网络调用不持有数据库事务，回读确认后才更新本地状态
- **优化 · 用户列表整页展示** 取消用户管理表格内部的高度限制和纵向滚动，每页按设置数量完整展示，统一随页面滚动；保留分页、横向滚动、列设置和显示密度
- **修复 · 数据库事务释放** 通用查询与 Session 操作使用短生命周期连接，异常回滚并释放连接；用户权限恢复的外部请求移出写事务，运营快照分批提交，避免异常事务残留和长时间写锁
- **新增 · WAL 后台维护** 定期执行低干扰检查点，记录合并进度；大文件在检查点完成后尝试短超时回收，繁忙时稍后重试；设置自动检查点和空闲日志保留大小，不手动删除数据库日志
- **新增 · 数据库空间预警** 按 WAL 大小及持续增长状态分级提示，通知中心带持久化冷却；系统与网络诊断展示主库/WAL 大小、最近检查及回收时间、合并页数与失败原因
- **修复 · 数据库备份完整性** 使用 SQLite 在线备份接口包含已提交的 WAL 数据，备份在工作线程中执行，支持超时与临时文件清理
- **优化 · 安全退出** 关闭时停止后台刷新、限流定时器、风控和插件任务，尽力完成数据库检查点；其他实例或在途任务繁忙时保留 WAL，不强行清理
- **优化 · 大量用户管理** 表格与移动端保留服务端分页，默认每页 20 位、最多 100 位；迁移旧“全部”偏好并始终显示分页控件；模板选项仅在首次加载或刷新时返回，模板下拉支持搜索且最多渲染 100 位；快速切页/搜索取消旧请求，手机页码精简适配
- **验证 · 数据库与用户列表回归** 覆盖长读事务阻塞、持续写入、回收后数据完整性、提交失败、Session 并发、在线备份和大量用户分页场景

## v1.3.80 (2026-09-16)

> 正式版发布：集中完善仪表盘沉浸式详情、数据洞察与后台交互规范，增强媒体库封面自动更新和增量替换能力，并修复用户模板家长控制、SQLite 并发锁、移动端适配及多项页面状态问题。

- **新增 · 封面增量替换模式** 媒体库封面自动更新可选择“增量替换”或“随机重组”；增量模式按媒体库持久化素材槽位，新电影和新剧集依次替换旧槽位，其余海报与背景保持稳定，同批多个内容可连续替换且仅在 Emby 上传成功后保存状态
- **修复 · 入库自动更新媒体库封面** 入库事件改为延迟后解析所属媒体库并自动重试，兼容 ItemAdded、LibraryNew 与 LibraryUpdated 事件变体，以及仅提供 ParentId、父目录链或媒体路径的 Emby Webhook；同批剧集事件合并处理，新电影或新剧集素材优先进入封面，避免 Emby 尚未完成索引或随机素材池未包含新内容时封面长期不变
- **修复 · 用户模板家长控制** 套用模板时改为整组替换分级、未分级规则及标签，修复模板用字段缺失表示“不限制”时目标用户旧分级残留的问题；编辑套用、新建用户、默认模板和批量套用均增加 Emby 写入状态检查与写后回读校验
- **优化 · 数据洞察全宽布局** 页面恢复铺满侧栏后的完整可用宽度，保留均衡双栏并针对宽屏提升卡片信息密度，避免两侧大面积留白
- **新增 · 洞察摘要指标** 使用现有数据增加记录日均、主力设备、常用客户端和黄金时段卡片；全服基线、趋势结论、成就与内容偏好同步补充量化摘要，不增加后台接口与轮询压力
- **优化 · 仪表盘媒体库卡片** 放大“我的媒体库”封面卡片并按组件实际宽度自动调整列数，宽屏减少单行卡片数量、增加封面高度和行间距；组件高度继续按完整内容自动扩展，手机端同步扩大横滑卡片
- **修复 · 仪表盘自定义高度** 修复媒体库等内容型卡片拖小后松手又被自动撑大的问题；用户手动高度优先于内容自适应，超出内容改为卡片内部滚动并同步保存到当前设备布局

- **优化 · 全站微动效规范** 统一按钮反馈、浮窗进入、局部更新和重复通知动效时长与缓动曲线，保留系统“减少动态效果”降级
- **优化 · 骨架与局部刷新** 增加共享骨架屏、区域忙碌状态和无闪烁更新能力；用户运营首次进入显示骨架，手动刷新保留已有内容
- **优化 · 全站无障碍** 共享浮窗自动补充标题关联、关闭按钮标签、焦点约束、Esc 关闭和焦点返回；常见纯图标按钮自动生成屏幕阅读器名称
- **优化 · 通知实现收敛** 下载中心移除独立右侧 Toast 和废弃样式，统一使用顶部全局通知；相同通知短时间重复触发时合并展示并延长停留
- **新增 · 浏览器 UI 回归** 增加基于 Edge/Chromium 的真实浏览器交互测试，覆盖 390px 手机、768px 平板与 1440px 电脑宽度，以及横向溢出、浮窗焦点、Esc、骨架状态和缓存迁移

- **优化 · 用户卡片头像取色** 用户运营卡片从对应 Emby 头像提取柔和主色，在卡片左上角形成低浓度晕染；无头像时使用稳定回退色，深浅主题均保持文字清晰
- **优化 · 取色性能与隐私** 头像仅在浏览器端以 16×16 像素采样，不上传、不保存图片内容；只缓存最多 240 条匿名颜色值，并优先在浏览器空闲时计算
- **优化 · 偏好缓存兼容** 列表筛选状态增加缓存结构版本，升级后可兼容旧记录，遇到未来不兼容缓存会自动回退默认值；用户运营不再在列表计算期间重复写入本地存储
- **优化 · 键盘与动效体验** 用户运营卡片支持 Enter、空格键打开并提供清晰焦点环；系统开启“减少动态效果”后，共享浮窗和后台交互自动关闭非必要动画

- **优化 · 全站操作浮窗** 下载中心、运行事件、积分引擎、系统设置、任务中心、用户运营、临时账号和插件面板移除浏览器原生确认框与输入框，统一使用项目浮窗
- **安全 · 弹窗内容渲染** 共享确认浮窗改为 DOM 文本节点渲染，标题、消息、统计数据和输入默认不解析 HTML，避免动态名称或接口内容形成脚本注入
- **新增 · 统一输入浮窗** 支持普通文本、密码、默认值、长度限制、回车确认、Esc 关闭和焦点恢复，替代任务别名、筛选名称及本地账号密码的原生输入框
- **优化 · 浮窗移动适配** 共享确认浮窗统一深浅色主题、危险操作语义、数据摘要卡片和手机底部导航安全区，并正确支持仅确认模式

- **修复 · 下载任务即时状态** 暂停、继续和删除成功后立即更新任务卡片，并在后台分阶段核对下载器最终状态，不再需要手动刷新
- **优化 · 下载中心反馈布局** 空结果跨越完整任务区域居中展示，操作阶段与完成结果统一使用顶部居中气泡
- **修复 · 去重搜索稳定性** 搜索没有匹配项时保留搜索框和分类控制，支持直接修改或清空关键词，不再出现数据与搜索框一起消失

### ✨ 仪表盘沉浸式详情

- **新增 · 五类卡片详情** 媒体库储量、核心运营指标、服务器状态、本周入库汇总和正在热播支持点击展开，原卡片轻量展示与深度详情形成清晰层级
- **新增 · 媒体库详情** 汇总电影、剧集、单集和馆藏总量，并集中展示媒体库清单与最近入库海报
- **优化 · 媒体库封面分布** 详情直接展示各媒体库封面、媒体库名称及顶层资源数量，点击可进入对应 Emby 媒体库；逐库统计采用按需并发和 5 分钟缓存
- **新增 · 天气详情** 天气卡片支持点击展开，集中查看当前温度、体感、湿度、风向风速、能见度、气压及数据源提供的未来天气预报
- **优化 · 媒体库与封面联动** “我的媒体库”空白区域可打开储量详情，每个媒体库可直接进入 Emby 或按需打开封面生成插件并自动选中对应媒体库
- **修复 · 媒体库刷新布局** 修复手动刷新后仅显示一排、拖动卡片尺寸仍无法恢复其余媒体库的问题，首次加载、缓存恢复与手动刷新统一使用完整网格自适应
- **修复 · SQLite 并发锁** 用户运营预警不再持有数据库事务发送外部通知，避免通知台账、Session、签到和机器人记录互相阻塞
- **优化 · Session 并发隔离** Session 改为按请求独立保存，数据库等待移出 ASGI 事件循环；持续繁忙时返回可重试的 503 提示，不再抛出整页 500
- **优化 · Pro 授权容灾** 新增第二备用授权节点，主服务器及第一备用节点不可用时自动顺序切换，覆盖启动校验、定时心跳和授权激活；公告日志不公开节点地址
- **优化 · 活跃用户头像** 核心运营指标详情的活跃用户排行增加 Emby 用户头像、名次、播放次数与观看时长，用户识别更直观
- **新增 · 追剧日历详情** 今日追剧日历支持点击展开周视图，可切换上周、本周和下周，集中查看每日更新、剧集海报、集号、简介及入库、缺失、待播状态
- **修复 · 追剧日历切周** 上周、本周和下周切换改为读取对应周缓存，不再误触发多轮 TMDB 与 Emby 全库强制扫描；手动刷新仍可按需重新获取，避免长时间加载及反向代理超时
- **修复 · 外部服务卡片** 将仪表盘轻量连通性摘要与工具箱完整配置体检拆分，修复接口结构变化和旧缓存导致卡片一直加载的问题
- **新增 · 运营趋势分析** 支持近 7 天、近 30 天及全部周期切换，展示播放、观看时长、活跃用户排行、热门内容和每日趋势
- **新增 · 服务器实时监控** 使用环形仪表展示 CPU、内存及磁盘占用，详情开启期间以 5 秒间隔绘制轻量 CPU 变化曲线并提示高负载
- **新增 · 入库过程洞察** 展示本周每日入库柱状图、单日峰值、活跃入库日和最近内容海报
- **新增 · 实时播放会话** 展示播放用户、内容海报、设备、进度、播放时长及直连、直通或转码状态
- **优化 · 共享浮窗设计** 五张卡片统一使用主题渐变、毛玻璃遮罩、固定标题栏、快捷入口和细腻的原位展开动画，支持点击遮罩与 Esc 关闭
- **优化 · 手机端详情** 采用接近全屏的安全区详情层，标题、刷新和关闭按钮始终可见，内容与底部入口避开移动导航栏
- **优化 · 按需加载** 详情数据仅在点击卡片后请求，普通详情使用短缓存；实时监控和播放会话只在浮窗打开期间轮询，关闭后立即停止
- **优化 · 无障碍与动效降级** 卡片支持键盘打开和焦点返回，并在系统启用“减少动态效果”时自动停用复杂过渡动画
- **优化 · 内容排行页头** 标题、当前周期和导出操作统一收纳进圆角卡片，图标、层级、阴影及深色主题与用户管理等后台页面保持一致
- **优化 · 排行筛选控制台** 时间范围、内容类型、排序方式和高级筛选整合为独立卡片，底部实时摘要明确展示当前筛选条件；手机端改为三列时间分段和避让导航栏的筛选浮层
- **修复 · 数据洞察移动端宽度** 限制网格项、统计卡和 Chart.js 画布的最小宽度，并裁切越界装饰层，修复页面右侧空白及横向超出屏幕的问题
- **优化 · 运行事件中心页头** 标题、说明与功能标签统一收纳进圆角卡片，使用独立渐变图标、轻量光晕和深色模式样式
- **优化 · 前端异常口径** 明确事件中心展示的是全站浏览器异常而非当前页面报错；脱敏诊断包增加最近五类异常摘要，后续可直接定位来源页面、脚本和重复次数
- **修复 · 代理诊断首屏报错** 运行事件中心加载代理信息前不再读取空对象字段，修复 `proxyDiag.direct_ip`、`direct_is_trusted` 等 Alpine 表达式重复报错
- **新增 · 页面状态记忆** 页面刷新后恢复原标签页与滚动位置，运行事件、通知设置、风险管控、去重管理及影巢资源中心率先接入；不会保存表单、密码、Token 或其他敏感输入
- **优化 · 操作颜色语义** 删除、移除、封禁等危险操作统一使用红色，重启、强制执行等警示操作统一使用橙色，并覆盖后续动态加载的按钮
- **优化 · 移动浮窗规范** 全站浮窗统一补充顶部与底部安全区、内容最大高度、圆角和底部操作区吸附规则，减少按钮被手机导航栏遮挡
- **优化 · 空状态指引** 新增共享空状态与错误状态组件，支持同时展示原因、重试操作和下一步入口，并限制跳转为站内安全地址
- **新增 · 前端诊断编号** 公共请求失败时生成可追踪的短诊断码并随异常记录上报，错误通知提供一键复制，便于管理员在运行事件中心快速定位同一次故障
- **新增 · 列表工作区记忆** 下载中心保存搜索、下载器、状态、高级筛选、排序及当前详情；用户运营保存分层、筛选、排序和详情标签；运行事件中心保存各标签下的查询条件
- **安全 · 偏好数据过滤** 列表状态只在当前浏览器保存，并递归排除密码、Token、Cookie、API Key、授权码和凭据字段，批量勾选等危险操作状态不会恢复
- **新增 · 后台表格视图** 三列以上的后台表格自动提供列显示与紧凑、标准、宽松密度设置，表头滚动吸附；每张表独立记忆且至少保留一列
- **优化 · 异步阶段反馈** 下载任务添加、单项/批量操作、删除及 Emby 后台任务启动和中止展示明确执行阶段，不再只有笼统的“处理中”
- **新增 · 长任务离页提醒** Emby 后台任务提交后明确提示可离开页面，任务继续由服务端监控，完成或失败后通过现有通知中心提醒
- **优化 · 数据新鲜度** 下载中心和任务中心页头展示最近更新时间，手动刷新期间明确显示刷新状态；失败及空数据状态提供原因、重试和配置入口

## v1.3.79 (2026-09-14)

> 正式版发布：重点完善媒体库封面生成、入库自动更新、Pro 授权自恢复与系统配置体检，并修复大型媒体库及外部数据目录兼容问题。

### 🔄 封面自动更新与授权自恢复

- **新增 · 四套封面风格** 增加全景典藏、流光玻璃、胶片长廊和海报之墙，媒体库封面现提供 8 种构图选择
- **优化 · 风格一致性** 新风格统一使用 16:9 构图、Emby 原生背景图、竖版海报前景和自适应标题颜色，并兼容现有字体与背景配置
- **修复 · 概念图还原度** 降低新风格的背景模糊、扩大海报主体并重新校准标题与海报安全区，消除局部铺图和大块留白
- **优化 · 概念图构图还原** 流光玻璃使用前大后小的右上纵深叠卡，胶片长廊加入地面倒影，海报之墙使用六列双层弧形屏幕
- **优化 · 真实毛玻璃** 流光玻璃与海报之墙标题框均截取并高斯模糊下层画面，再叠加半透明染色和高光描边，不再只是透明色块
- **优化 · 电影级渲染材质** 四套新风格增加统一电影调色、暗角、细颗粒、环境辉光和多层阴影，降低不同年代、不同配色海报混排时的割裂感
- **优化 · 空间透视构图** 流光玻璃海报改为四点透视扇形叠放，胶片长廊改为近大远小的透视胶片，海报之墙按十二张海报构建双层弧形影院屏幕
- **新增 · 全景典藏** 替换影院聚光风格，移除电影机和前景海报拼贴，使用完整横版背景、宽银幕黑边、电影调色和留白衬线标题
- **修复 · 流光玻璃层级** 调整海报堆叠方向和绘制顺序，左侧主海报位于最前，后续海报向右上逐张缩小退后，不再出现右侧卡片反向覆盖
- **优化 · 风格专属字体** 内置 Noto Serif SC 中文衬线字体并附带开源许可证，新电影风格在 Windows 与 Docker 中保持相同的标题排版
- **修复 · 封面自动更新** “自动更新”不再只是配置开关；插件启用后会监听 Emby 新入库 Webhook，并自动更新对应媒体库封面
- **优化 · 入库事件合并** 同一媒体库短时间内连续入库的电影、剧集和单集会合并为一个延迟任务，避免一批剧集触发几十次重复生成
- **优化 · 原生背景图** 生成封面时优先读取 Emby 媒体自带的 Backdrop 横版背景，前景卡片继续使用 Primary 海报；缺少背景图时再降级到 Thumb、Banner、TMDB 和海报裁剪
- **新增 · 环境变量授权** 支持 `PRO_LICENSE_KEY` 托管 Pro 激活码，容器启动时自动激活或校验，后续每小时自动心跳与失败重试
- **修复 · Pro 状态掉线** 移除重复运行的第二套授权心跳；主备授权服务器全部尝试后再判定，临时网络故障不会直接降级，本地状态变为免费版后也可在启动时自动恢复校验
- **安全 · 激活码脱敏** 环境变量激活码不返回前端、不输出日志；手动激活日志同步改为脱敏显示

### 🖼️ 媒体库封面

- **修复 · 插件加载** 封面生成与封面管理的文件目录统一迁移到 EmbyPulse 自有的持久化数据目录，避免应用降权运行后因目录不可写导致插件中心不显示
- **修复 · 大型媒体库统计** 媒体库封面生成改为分页读取电影和剧集，实际数量超过 1000 部时不再固定显示 1000
- **优化 · 异常容错** 封面目录暂时不可用时保留插件入口并记录明确日志，不再因初始化目录失败让整个插件消失

### 🩺 系统配置体检

- **新增 · 一键配置体检** 右上角工具箱“系统与网络诊断”升级为完整配置体检，集中检查外部服务、授权凭据、Webhook、反向代理、数据库、下载器和运行环境
- **新增 · 外部服务诊断** 支持 Emby、MoviePilot、TMDB、TG 管理/用户机器人、企业微信、影巢及全部已配置下载器的连通性与认证状态检查
- **新增 · 网络配置诊断** 检查 Webhook 公网地址和 Token 完整性，并根据当前访问请求判断 Lucky 是否正确传递真实客户端 IP
- **新增 · 数据库结构诊断** 以只读连接执行 SQLite 完整性、系统表、关键索引和 PlaybackActivity 数据源检查，明确提示缺表、缺索引与外部数据库读取异常
- **新增 · 下载目录提示** 汇总启用的下载器并提示 MoviePilot、下载器与媒体服务器容器路径需要保持一致，避免转存成功后无法识别入库
- **新增 · 环境与时间诊断** 检查当前功能所需关键环境变量、容器时间、时区与 UTC 偏移，不展示任何变量内容
- **优化 · 诊断结果界面** 新增通过、提醒、异常、未启用统计，按外部服务、网络、数据库、运行环境分组展示诊断依据、耗时和处理建议，电脑与手机端均可滚动查看
- **安全 · 全程只读** 移除旧版通过写入临时记录测试数据库权限的逻辑；体检不会发送 TG/企业微信消息、刷新 OAuth、创建下载任务、修改配置或写入数据库
- **安全 · 凭据脱敏** API 只返回配置状态和脱敏后的服务主机，不返回 Token、Cookie、密码、OAuth 内容或带密钥的完整 URL

## v1.3.78 (2026-09-13)

### 👥 用户健康与成长运营

- **新增 · 用户健康度** 综合最近活跃、播放频率趋势、求片参与、账号期限、登录失败、风控违规、积分行为和通知触达八个维度生成 100 分健康画像
- **新增 · 流失与风险分层** 自动划分核心用户、普通活跃、即将流失、沉睡用户、风险用户和即将到期，并给出每位用户需要关注的具体原因
- **新增 · 用户成就体系** 展示连续活跃、电影探索、剧集追更、求片贡献、社区签到和无违规天数六类成就与完成进度
- **新增 · 月度会员等级** 根据本月观影、活跃天数、求片与签到生成青铜至钻石等级，并预览下一等级和建议权益，不自动改变现有权限或积分
- **优化 · 低负载聚合** 用户运营数据采用批量查询、内存合并和 60 秒短缓存，不为每个用户单独查询，也不新增高频后台扫描
- **安全 · 最小信息展示** 运营页面仅管理员可访问，不展示设备 IP、TG ID 等敏感标识；通知触达明确按绑定状态与通道健康判断，避免误报单用户送达状态
- **优化 · 健康算法透明化** 新增计算方式浮窗，公开八项权重、六类用户判定顺序，并统一核心用户为无预警且健康度达到 85 分
- **修复 · 播放统计兼容** 拆分播放基础、周期、活跃天数和媒体类型查询，旧播放库或 API 穿透模式中单项不兼容不再导致 30 天播放数据整体为空
- **新增 · 运营快捷筛选** 用户总数、核心与活跃、需要关注汇总卡片可直接筛选对应用户
- **新增 · 用户详情扩展** 展示用户头像、账号时间线、7/30 天与累计播放、活跃天数、观看时长、求片入库率、积分收支等维度
- **优化 · 月度等级 XP** 观看时长正式计入月度等级，并展示播放、活跃、时长、求片、签到及风险扣减的积分构成
- **优化 · 手机端操作区** 重新计算与计算方式按钮使用独立操作行，避免与首张统计卡片发生遮挡
- **修复 · 旧播放库字段兼容** 用户运营播放统计不再依赖部分 Playback Reporting 数据库不存在的 `UserName` 列，统一按 `UserId` 聚合并兼容 ID 大小写
- **优化 · 详情横向排版** 本月等级与运营指标改为各自独占整行的横向卡片，等级构成横向展开，消除指标较多时左侧大片留白
- **修复 · 运营页头按钮遮挡** 页面标题不再使用可能受全局组件影响的通用页头结构；手机端计算方式与重新计算改为独立分段工具条，始终占据正常布局空间
- **优化 · 用户运营视觉统一** 页头改用与用户管理一致的白色圆角标题卡、图标规格和操作区布局，保持后台页面风格统一
- **新增 · 排序偏好记忆** 用户运营排序升级为项目风格自定义下拉菜单，并记住管理员最后一次选择，刷新后无需重复设置
- **优化 · 用户卡片画像** 用户列表直接展示头像，健康分重构为等级徽章与彩色进度条，分值状态更容易识别
- **新增 · 用户联动入口** 用户详情增加数据洞察和播放历史快捷入口，跳转后自动筛选当前用户
- **优化 · 运营标题卡** 用户运营页头增加独立圆角底板、边界与轻阴影，在浅色和深色主题下都能与页面背景清晰区分
- **优化 · 观看时长经验** 月度等级的观看时长改为按实际完整观看小时折算，每观看 1 小时获得 1 XP，不同观看时长不再因中间取整或固定档位显示相同贡献
- **优化 · 计算说明精简** 移除针对旧版 90 分分类规则的历史说明，仅保留当前有效的健康维度和分层规则
- **修复 · 月度等级口径** 本月等级统一按自然月计算播放次数、活跃天数、观看时长、求片、签到与违规，不再混用滚动 30 天和近 90 天数据
- **修复 · 单用户通知健康** TG 通知触达按每个绑定账号的实际送达记录独立计算，不再把全站通知成功率套用给所有用户
- **优化 · 观看数据保护** 单条异常播放时长不再计入观看经验，并为观看时长经验增加合理月度上限，避免异常记录拉高等级
- **新增 · 健康趋势快照** 每日保存用户健康度、分层、等级和关键指标，可在详情中查看趋势，并汇总近 7 天改善与降级人数
- **新增 · 自动运营预警** 用户进入风险、流失、沉睡、即将到期分层或健康度明显下降时可通知管理员，支持阈值和冷却时间配置并自动去重
- **新增 · 永久成就档案** 成就首次解锁时间持久保存，后续指标变化不会收回；可选机器人提醒与一次性积分奖励，并提供每日奖励上限
- **新增 · 详情场景标签** 用户详情按概览、活跃、互动、风险和成就分组，减少长页面堆叠，并保留数据洞察、播放历史、消息和账号管理快捷入口
- **新增 · 运营组合筛选** 支持等级、最低健康度、未活跃天数、到期天数和 TG 触达状态组合筛选，筛选偏好可在本机记忆
- **新增 · 保存运营名单** 可将当前组合条件保存为运营名单，随时恢复或删除，便于反复跟进即将流失、即将到期等人群
- **新增 · 运营结果导出** 当前筛选结果可导出 CSV，包含健康度、分层、等级、播放、时长、到期、通知和风险数据
- **优化 · 大用户量接口** 用户运营列表接口增加服务端筛选和分页能力，限制单次返回规模，为大规模用户场景保留性能余量
- **优化 · 用户概览视觉** 用户详情概览改为环形健康分、轻量健康构成和紧凑快捷入口，减少大面积高饱和底色，信息层级更清爽
- **修复 · 趋势起始状态** 健康快照不足两天时展示明确的记录起点提示，不再将单条数据拉伸成整块色块；累计后自动绘制真实折线趋势
- **优化 · 消息发送浮窗** 单人及批量消息统一使用项目风格居中浮窗，展示接收人数、用户标签和字数，不再调用浏览器原生输入与确认框
- **新增 · 灵活批量续期** 提供 7、30、90、180、365 天快捷选项及 1–3650 天自定义续期，执行前在浮窗内展示影响人数、用户名和风险提示

### 🧭 运营追踪与快捷管理

- **新增 · 全局任务追踪** 运行事件中心把求片、自动接单、MoviePilot/影巢处理、下载关联和媒体入库串成五阶段链路，可按处理中、需关注和已完成筛选
- **新增 · 卡点自动说明** 对排队过久、外部渠道处理超时、等待入库超时、失败与转人工任务直接给出卡点原因，并可跳转对应工单或下载任务
- **新增 · 异常诊断助手** 聚合自动接单、通知送达、前端异常和登录限制，按严重程度给出证据、处理建议和准确入口，诊断过程只读不修改配置
- **新增 · 通知收件箱** 历史通知升级为按全部、未读、风险、工单、系统和已归档分类查看的收件箱，支持稍后一天提醒、单条归档和一键归档已读，归档不物理删除历史数据
- **新增 · 工具箱快捷操作** 右上角工具箱增加用户管理、添加下载、处理工单、缺集扫描、任务中心和任务追踪六个高频入口
- **优化 · 下载快捷唤起** 从工具箱进入添加下载时可直接打开添加任务浮窗，减少页面内二次查找
- **修复 · 快捷添加弹窗竞争** 下载中心初始化增加单次执行保护，快捷添加不会再先弹下载器管理后叠加添加任务，两个配置浮窗保持互斥
- **优化 · 通知视觉识别** 风险、工单、系统、消息、用户、积分和下载通知使用独立图标与配色；插件通知优先展示插件自身图标和品牌色

### 📈 分析能力与管理体验

- **新增 · 内容排行环比** 今日、本周、本月、季度和年度排行同步对比上一周期，内容卡片展示涨跌幅、新上榜标识和 Top 50 汇总变化
- **新增 · 排行筛选记忆与导出** 内容排行可保存用户、类型、周期、排序和排除项，并可将当前完整排行导出为 CSV
- **新增 · 用户分组对比** 数据洞察支持单用户与全服人均的播放频次、沉浸时长和单次时长对比
- **新增 · 波动解释与功能边界** 数据洞察自动说明最近周期异常涨跌，并明确行为洞察与媒体文件质量盘点的职责边界及跳转入口
- **新增 · 播放会话聚合** 播放历史可把同一用户、内容、设备、客户端和网络在 45 分钟内的连续记录合并为会话
- **新增 · 历史筛选与导出** 播放历史支持保存筛选、恢复分页设置、导出 CSV；高频或异常短会话可直接跳转风险管控
- **新增 · 用户生命周期** 用户编辑页新增生命周期时间线，集中展示账号创建、最近活跃、到期策略、求片、积分与管理操作
- **新增 · 批量操作预览** 启停、删除、续期、权限模板、线路和求片权限在执行前展示影响账号及管理员、永久有效等风险提示
- **新增 · 到期策略模板** 批量续期提供体验、月卡、季卡、半年、年卡和永久有效等快捷策略
- **新增 · 积分经济分析** 积分引擎展示近 30 天发行、消耗、净变化趋势，并检测近 7 天高频或大额异常账户
- **新增 · 配置保存模拟** 积分配置落库前展示改动项数、近期经济规模和供需影响提示，取消确认不会产生任何写入
- **新增 · 插件运行画像** 插件中心展示权限范围、兼容版本、最后运行、下次运行、24 小时日志/错误数和接口资源规模
- **说明 · 插件资源统计** 插件与主程序共用进程时不伪造单插件内存或 CPU，页面明确展示可准确采集的接口与日志指标

### ⚡ 性能与使用体验

- **新增 · 今日待处理** 仪表盘集中展示待处理工单、自动处理待介入任务、异常下载和最近通知失败，点击即可进入对应页面
- **优化 · 下载中心自适应刷新** 活动下载保持快速更新，异常任务适度跟踪，空闲及纯做种状态自动降低刷新频率，兼顾实时性与资源占用
- **优化 · 工单页面预加载** 取消侧栏悬停时一次预取 200 条工单，避免与页面正式请求重复并降低 SQLite 和浏览器压力
- **优化 · 去重结果分页** 去重结果按重复组分页加载并支持服务端关键词检索，大型媒体库不再一次渲染全部结果
- **安全 · 删除计划预览** 物理删除前展示文件清单、文件数量和预计释放空间，确认后仍需管理员密码验证

### 🔐 安全与稳定性

- **安全 · 外部 Emby 数据只读** 容器启动不再递归修改 `/emby-data`、`/config` 或 `/data` 的 UID/GID，避免破坏宿主机 Emby 的数据库写入权限
- **安全 · 播放库写入隔离** 显式配置的 Playback Reporting 数据库统一以 SQLite 只读模式连接，不再切换 WAL、创建系统表、修改字段或创建索引
- **优化 · 自有目录精准授权** 启动时仅修复 EmbyPulse 自己的配置与数据目录权限；外部目录不可读时输出明确诊断，由管理员在宿主机授予读取权限
- **修复 · 追剧缓存库路由** `tv_calendar_cache` 固定保存在 EmbyPulse 系统库，不再被误路由到外部播放数据库
- **修复 · 统计接口重复注册** 清理未鉴权的内部播放排行路由，只保留经过登录校验的正式接口
- **修复 · 仪表盘布局冲突** 移除旧版全局布局接口，统一使用按用户、按设备保存的布局实现
- **新增 · 路由回归检查** 对播放排行和仪表盘布局等关键接口检查重复注册与登录鉴权，防止同类问题再次出现
- **优化 · 前端安全渲染** 增加统一文本及安全模板工具，并优先加固通知确认框、仪表盘待办和全局热播等动态内容

## v1.3.77 (2026-09-10)

### 🎬 缺集管理与 TMDB 剧集组

- **新增 · TMDB 剧集组** 每部剧可独立选择 TMDB 默认季集、首播顺序、绝对顺序、DVD 顺序等剧集组，适配不同发行版和特殊集序
- **新增 · 编号映射预览** 配置剧集组时可预览分组集序与原始 `SxxExx` 的对应关系，选择前即可确认扫描依据
- **安全 · 原始季集兼容** 剧集组只决定应有单集，下载、缺集截胡和入库核销继续使用原始季集编号，避免影响现有自动化流程
- **兼容 · 自动安全回退** 剧集组无数据、读取失败或剧集 TMDB 绑定变化时自动回退默认季集，不套用失效配置
- **新增 · 单剧重新扫描** 缺集卡片新增独立刷新按钮，只读取当前剧集及其本地单集，无需重新扫描整个媒体库
- **优化 · 扫描任务保护** 单剧扫描与全库扫描互斥执行，失败时保留原卡片和缓存，避免网络超时被误判为已补全

### 🎲 机器人娱乐与风控

- **优化 · 掷骰子响应** 移除 Telegram 已返回点数后的固定动画等待，机器人 PK 和用户 PK 更快给出结果
- **优化 · 数据库占用** 骰子网络请求期间不再持续占用 SQLite 写事务，降低娱乐功能对其他页面和任务的影响
- **安全 · 异常积分退还** 骰子发送、网络调用或结算发生异常时自动退还预扣积分，避免用户积分无故损失
- **新增 · 风控播放详情** 账号并发越界通知增加每台设备正在播放的电影或剧集、季集编号和单集名称
- **新增 · 风控设备 IP** 并发越界通知增加各播放会话的设备 IP，便于管理员判断共享账号和异常来源
- **安全 · 通知内容转义** 用户名、设备和播放内容发送到机器人前统一转义，避免特殊字符破坏 Telegram 消息格式

## v1.3.76 (2026-09-04)

### 🌐 影巢新域名适配

- **适配 · OAuth 授权地址** 影巢账号授权页面由旧域名切换至 `https://re0.me`，插件新增绑定和重新授权均使用新地址
- **适配 · OpenAPI 上游** 统一中转网关的 OAuth Token、刷新、撤销及 OpenAPI 请求上游切换至 `https://re0.me`
- **兼容 · 新旧分享链接** TG 机器人支持识别 `re0.me/resource/...` 新链接，同时保留 `hdhive.com` 历史分享链接的解析能力
- **安全 · 中转架构保持不变** EmbyPulse 客户端继续访问自建中转域名，应用 Secret 仍只保存在 VPS，不会下发到安装实例或浏览器
- **优化 · 网关诊断** 中转网关升级为 2.1，健康检查增加实际 `upstream_origin`，便于确认服务是否已经切换到新上游
- **文档 · VPS 迁移说明** 补充 `HDHIVE_ORIGIN=https://re0.me` 配置、服务重启、健康检查及本地覆盖中转程序的操作说明

### 📊 下载中心流量统计

- **修复 · 日期切换后图表消失** 图表容器在筛选期间保持可见，避免 Chart.js 在隐藏节点中取得零宽高
- **修复 · 筛选后图表不更新** 每次查询成功后根据新时间范围重新创建画布，横轴、柱状数据和日期范围标识同步变化
- **优化 · 快速切换保护** 连续切换今日、7天、30天、90天或自定义日期时，只接受最后一次请求结果，避免旧请求覆盖新筛选
- **优化 · 查询范围提示** 趋势图右上角直接显示本次统计的实际起止日期，便于确认筛选是否生效

## v1.3.75 (2026-09-02)

### 🎫 工单自动接单

- **新增 · 工单自动接单** 工单大厅新增可自由开启或关闭的自动接单模式，用户提交电影、剧集或追新后可自动进入处理队列
- **新增 · 双渠道处理策略** 支持 MoviePilot 优先、影巢优先、仅 MoviePilot、仅影巢四种模式，主渠道明确失败后可按配置切换备用渠道
- **新增 · MoviePilot 自动订阅** 自动识别 MoviePilot 的真实提交结果；订阅成功后进入等待下载与入库状态，不再继续调用影巢
- **新增 · 影巢智能选源** 自动过滤非 115、季集不匹配、积分超限、体积超限及 DV、DoVi、杜比视界等屏蔽资源，再按官方度、解锁状态、积分、分辨率、来源、编码和体积综合评分
- **新增 · 自动接单设置** 支持配置电影、剧集、追新范围、处理顺序、选源偏好、最低评分、屏蔽词、体积上限、失败重试及未知季集安全策略
- **新增 · 处理队列与选源过程** 后台可查看排队、渠道调用、影巢候选资源、评分、命中特征、过滤结果、选中依据、提交结果和等待入库全过程
- **新增 · 自动任务状态** 工单卡片及生命周期时间线展示资源匹配、MoviePilot 订阅、影巢转存、等待入库和转人工状态，失败任务支持一键重试
- **新增 · 自动处理通知** 自动接单开始、MoviePilot 提交、影巢选源、等待入库及转人工等关键节点向管理机器人发送消息，并同步求片者状态
- **优化 · 同片合并处理** 相同 TMDB 与季数只保留一个活动任务，多位用户请求同一资源时共享处理结果，避免重复订阅、解锁和转存
- **优化 · 持久化与恢复** 自动任务写入 SQLite，并使用目标唯一约束与任务租约；服务重启后可安全恢复，外部调用不会长期占用 Web 请求线程
- **安全 · 自动转人工** 外部服务不可用、资源评分不足、季集无法确认或触发安全规则时，不误报成功并保留完整原因，自动转入人工处理
- **修复 · MoviePilot 重复订阅** 兼容不同版本成功响应；读取超时按“已提交待确认”处理并停止重试和影巢回退，避免出现两次订阅或双渠道同时下载
- **修复 · 工单通知异常** 补齐机器人编排层状态通知入口，修复自动处理及影巢队列通知时报方法不存在的问题
- **修复 · 队列展开状态** 自动刷新处理队列时保留每条任务的展开状态和页面滚动位置，不再每次刷新自动收起

### ⬇️ 全新下载中心

- **新增 · 系统级下载中心** 侧边栏新增下载中心，统一管理 qBittorrent 与 Transmission，集中展示实时速度、磁盘空间、下载、排队、暂停、做种、完成和异常任务
- **新增 · 多下载器管理** 支持添加多台下载器、设置默认客户端、启停、连接测试、HTTPS 证书校验、默认分类和无配置引导
- **新增 · 完整任务控制** 支持添加 Magnet 或种子链接、暂停、恢复、强制开始、重新校验、Tracker 汇报、限速、文件取舍及安全删除
- **新增 · 批量任务操作** 支持多选任务后统一暂停、恢复、校验、汇报或删除，并在手机端使用避让导航栏的悬浮操作区
- **新增 · 完整筛选与排序** 支持按下载器、任务状态、工单关联、分类、标签和关键词筛选，并可按添加时间、速度、进度、大小、上传量、分享率、完成时间及名称排序
- **新增 · 任务详情** 展示站点、做种状态、进度、上下行速度、累计上传下载、文件大小、分享率、限速、分类标签、保存目录和文件列表
- **新增 · 生命周期信息** 任务详情增加完成时间、做种时长、活动时长、Tracker 信息和关联工单，电脑与手机端均可直接管理
- **新增 · 工单下载进度** 通过 EmbyPulse 标签精确关联工单，并兼容 MoviePilot 片名与年份唯一匹配；工单卡片可查看实时进度并跳转下载中心
- **新增 · 可选缺集截胡** 每台下载器可单独设置是否参与缺集截胡轮询，配置页面明确说明作用范围，未勾选的下载器不会被连接或修改
- **优化 · 精确任务定位** 缺集截胡由“轮询猜测任务”升级为优先使用返回任务 ID；没有 ID 时仅比较提交前后的新增任务，再按名称与大小安全确认
- **优化 · 缺集配置迁移** 原缺集管理中的 qBittorrent、Transmission 配置自动迁移到下载中心统一维护，避免重复配置
- **优化 · 下载任务同步** 下载器按客户端批量拉取并使用短时共享缓存，多客户端受控并行，页面隐藏时暂停轮询，任务详情按需加载
- **优化 · 实时刷新体验** 任务列表约每 3 秒轻量刷新，页面不可见时停止请求；详情刷新保留当前任务和交互状态
- **安全 · 下载器凭据** 旧配置首次使用时自动迁移并加密密码，管理接口不向浏览器返回真实凭据；配置变更、文件删除和任务操作进入审计日志
- **修复 · 下载中心空白页** 补齐页面独立 Alpine.js 依赖，修复下载中心打开后只显示空白内容的问题
- **修复 · 旧数据库兼容** 下载器配置同步使用兼容主键，修复旧数据库出现 `no such column: id` 后无法加载任务的问题
- **修复 · 转存状态误报** 兼容同步成功和异步排队返回，修复资源实际已转存但前端提示失败的问题

### 📊 上传下载流量统计

- **新增 · 流量统计面板** 支持今日分时、近 7 天、近 30 天、近 90 天及自定义日期范围，展示累计下载、累计上传、总传输量和上传下载比
- **新增 · 趋势与明细** 柱状图展示每小时或每日流量趋势，下方提供准确明细及各下载器贡献占比
- **优化 · 连续后台采样** 后台每 5 分钟轻量读取累计计数器，不依赖统计页面保持打开；按增量聚合并安全处理下载器重启或计数器归零
- **优化 · 数据保留策略** 流量记录保留 400 天，在控制数据库体积的同时满足长期趋势查看
- **修复 · 图表切换消失** 图表改为内容恢复显示后再重绘，并只接受最后一次筛选请求，快速切换时间范围时不再消失或被旧结果覆盖

### 🎨 下载中心界面与交互

- **优化 · 桌面客户端布局** 桌面端任务卡片改为双列紧凑布局，顶部状态、筛选、统计和操作区域统一圆角、底色和视觉层级
- **优化 · 移动端 App 体验** 手机端任务标题自动换行或省略，详情支持返回下载中心，底部操作区避让系统安全区和项目导航栏
- **优化 · 卡片关键信息** 任务卡片直接展示站点、状态、上传下载量、文件大小、标签及限速情况，减少进入详情的次数
- **优化 · 详情居中浮窗** 电脑端任务详情改为居中展示，分区卡片补充底色；手机端使用可滚动详情并保留悬浮操作入口
- **优化 · 添加任务浮窗** 电脑与手机端统一使用居中卡片，增加下载器选择、链接安全提示、分类及保存目录分区
- **优化 · 下载器管理浮窗** 手机端不再使用铺满底部的抽屉，改为居中弹窗；下载器列表、连接信息和运行选项采用独立卡片布局
- **优化 · 配置页面** 下载器类型、地址、账号、分类、缺集轮询、HTTPS 校验、连接测试和保存操作重新分组，浅色与深色主题统一适配
- **优化 · 顶部操作图标** 手机端流量统计、添加任务和下载器管理图标使用独立方形点击区并严格水平、垂直居中
- **优化 · 二级浮窗层级** 下载中心所有弹窗显示在全局顶栏与侧栏之上，短屏电脑自动缩减外边距并保持内部滚动
- **修复 · 手机端按钮遮挡** 打开任务详情、流量统计或下载器管理时自动隐藏底部导航，删除确认与操作按钮不再被遮挡
- **修复 · 手机端按钮无响应** 调整悬浮操作区点击层级和触控行为，修复详情页暂停、校验、汇报、删除等按钮无法点击
- **修复 · 流量统计返回入口** 手机端统计页标题和“返回下载中心”固定显示在浮窗顶部，不再被全局顶栏覆盖

### ⚡ 性能、内存与会话

- **优化 · 常驻内存** 封面预览原图缓存增加十分钟过期、八条上限与应用后释放；图片生成结束主动关闭中间图像和缓冲区，批量生成不再重复解码
- **优化 · 缓存治理** 日历完整集数、用户机器人状态及影巢资源报价缓存增加 TTL、主动淘汰和容量上限，降低长期运行后的内存增长
- **优化 · 重型依赖延迟加载** NumPy 与 OpenPyXL 仅在实际生成封面或执行 Excel 备份时加载，减少未使用相关功能时的启动内存
- **安全 · 重启会话清理** 容器每次启动清除现有登录会话，所有账号需要重新登录，避免重启后旧 Session 长期保留
- **修复 · 登录失效页面** 浏览器刷新已失效的后台页面时直接跳转正式登录页，不再显示简陋的未登录白页

## v1.3.74 (2026-08-31)

- **新增 · 运行诊断** 运行事件中心新增前端异常、慢接口统计和脱敏诊断快照下载
- **新增 · 工单效率** 新增负责人、接给我、等待时长、24 小时 SLA、超时筛选和站内提醒
- **新增 · 快捷搜索** Cmd/Ctrl+K 支持搜索用户、工单、插件和常用后台页面
- **新增 · 更新引导** 升级后首次进入后台展示当前版本的新特性说明
- **新增 · 更新日志入口** 右上角工具箱可随时查看当前及历史版本，内容自动同步自 CHANGELOG.md
- **优化 · 更新日志弹窗** 桌面端限制弹窗尺寸并固定标题、关闭按钮和底部操作区，内容支持独立滚动并按变更类型分组展示
- **修复 · 更新日志点击无响应** 为更新日志脚本增加独立缓存修订号与加载失败降级提示
- **优化 · 页面性能** 统一请求超时、GET 自动重试和智能轮询，隐藏页面或离线时暂停刷新
- **优化 · 加载体验** 数据洞察、消息中心等核心页面补充明确的失败状态和一键重试
- **优化 · 手机端** 统一弹窗焦点、ESC 关闭、背景滚动锁定、触控尺寸和安全区适配
- **优化 · 工程结构** 拆分消息、积分和缺集页面的大型内联 CSS/JS，统一静态资源版本号
- **安全 · 前端输出** 加固消息中心和全局搜索的动态内容转义，降低存储型 XSS 风险
- **安全 · 影巢公共应用** 应用 Secret 移出项目与 Docker 镜像，统一由 HTTPS 中转网关保管和注入
- **新增 · 影巢统一网关** 影巢资源中心支持零配置 OAuth 接入，所有安装实例共享统一 Client ID，并由网关完成授权、Token 刷新和 OpenAPI 调用
- **修复 · 影巢中转假死** 回调服务改为并发处理并增加连接超时，避免单个异常连接阻塞全部用户
- **安全 · OAuth 回调** state 改为网关生成、十分钟有效且一次性消费，敏感查询参数不再写入服务日志
- **修复 · 影巢代理兼容** OAuth 与 OpenAPI 中转请求固定直连，不再因系统全局代理触发 TLS 握手失败
- **修复 · 缺集影巢搜索** 适配新版影巢分页参数，修复筛选出 115 资源后结果汇总失败的问题
- **重构 · 影巢资源中心** 全新 Pro 专享管理面板，账号、签到、解锁保护与任务记录统一收敛到插件面板
- **新增 · 影巢多账号** 支持绑定多个 OAuth 账号、设置主账号及重新授权；搜索、解锁和转存固定使用主账号
- **新增 · 多账号签到** 每个账号可独立开启普通或赌狗签到，每天北京时间 00:00～00:30 随机执行并保留签到记录
- **新增 · 积分保护** 支持设置自动解锁积分上限、隐藏超限资源，并可选择是否允许积分未知的资源
- **新增 · 解锁队列** 网页、工单、缺集、日历和机器人统一进入后台队列，支持速率限制、429 自动等待及任务状态查询
- **新增 · 授权提醒** Refresh Token 剩余 3 天或失效时发送机器人与通知中心提醒，提醒间隔支持 3/6/12/24 小时
- **优化 · 影巢配额** 插件面板优先读取本地缓存，仅在过期或手动刷新时访问远端 API，减少重复打开造成的配额消耗
- **优化 · 工单联动** 影巢任务在真实解锁并转存成功后才将关联工单更新为待入库，避免排队阶段误报成功
- **迁移 · 旧签到插件** 自动迁移可用签到记录并删除旧版 Cookie 登录签到插件及敏感配置
- **安全 · Pro 权限统一** 影巢面板、配置、日志、搜索、缺集、日历、工单和机器人入口统一执行服务端 Pro 校验
- **优化 · 影巢面板适配** 收紧桌面端弹窗高度，按手机真实可视区域动态避让浏览器顶栏、底栏和安全区，额外预留移动端顶部工具栏空间，并将签到模式、限速窗口和提醒间隔统一为项目风格下拉菜单
- **修复 · 影巢积分识别** 兼容资源积分的嵌套及多版本字段，并让机器人使用服务端搜索报价校验队列，避免有积分资源被误判为未知
- **修复 · 影巢转存流程** 恢复解锁后的免费/积分消耗与资源标题提示，并重新交由115插件显示目标文件夹选择，不再默认转存到第一个目录
- **修复 · TG链接任务详情** 直接转发影巢链接解锁后自动回填真实资源名称与实际积分，队列面板同时兼容展示已有任务的解锁结果
- **优化 · 插件中心按需加载** 插件中心只加载通用外壳，11 个插件的面板、脚本和样式改为首次打开时独立加载并在页面内复用缓存
- **优化 · 插件工程结构** 原 4000 余行插件总脚本和 1400 余行总模板按插件拆分，后续修改单个插件不再直接影响其他插件面板
- **安全 · 插件面板加载** 面板接口增加管理员、启用状态和 Pro 服务端校验，模板及静态资源使用可信白名单和同源路径校验，阻止任意路径与跨域脚本加载
- **安全 · 插件注册** 插件目录名与插件 ID 必须一致且仅允许字母、数字和下划线，降低恶意标识引发路由或前端注入的风险
- **重构 · 插件面板协议** 11 个插件的面板元数据迁入各自插件类，由 PluginBase 统一校验并按插件 ID 生成固定同源资源路径，新增插件不再需要维护中央面板表
- **优化 · 插件后端结构** 影巢、临时账号、用户备份和观影报告的 HTTP 路由从核心业务文件中独立拆出，保留原 API 地址、参数、函数体、配置和调度行为
- **安全 · 插件资源约束** 面板按钮样式、图标和插件标识增加服务端允许规则，浏览器只接收展示所需元数据，不暴露服务端模板路径
- **修复 · 缺集影巢转存提示** 修复影巢任务已成功加入队列却被旧前端误报“转存失败”的问题，并兼容同步成功与异步队列两种返回状态
- **优化 · 静态资源更新** 业务 JS/CSS 改用内容指纹自动更新缓存地址，同一 beta 版本连续发布也能立即加载新脚本；旧链接使用 ETag 重新校验
- **优化 · 影巢签到提示** 手动签到结果改在插件面板内显示并支持关闭，不再被插件弹窗遮挡，同时防止按钮重复提交
- **新增 · 签到结果通知** 影巢手动及自动签到完成后向管理机器人发送账号、签到状态、积分变化和当前积分
- **新增 · 下次签到时间** 影巢账号面板按账号展示下一次北京时间随机自动签到时间
- **新增 · 观影报告海报** 新增流光玻璃、典藏杂志、黑金剧院和电影票根 4 套封面排名主题，以 TOP 封面为主体并减少文字数据干扰
- **优化 · 海报主题选择** 观影报告面板改用可视化主题卡片，切换时直接预览；新主题并行获取且复用封面，兼顾生成速度
- **修复 · 瀑布流主题** 修复前端主题值与后端配置不一致、选择瀑布流却回退到默认胶片样式的问题，并兼容旧配置值
- **修复 · 海报主题状态** 修复 Font Awesome 样式覆盖隐藏规则、导致所有主题卡片同时显示选中勾的问题，选中状态统一由单一主题值控制

## v1.3.73 (2026-08-28)

- **新增** 工单生命周期时间线，记录网页、机器人、下载和自动入库操作
- **新增** 运行事件中心，支持 Webhook 事件查询、脱敏详情和受限安全重放
- **新增** 登录封禁管理与 Lucky/反向代理真实 IP 诊断
- **新增** TG 管理机器人、TG 用户机器人和企业微信通知送达记录与安全重试
- **优化** 插件中心、设置页、用户管理和工单大厅的首屏加载与后台轮询
- **优化** Alpine.js 改为本地加载，运行事件中心并行预取首屏数据并即时显示加载骨架
- **优化** 运行事件中心与工单时间线适配手机端，修复二级弹窗被浏览器底栏遮挡
- **优化** 统一手机底部导航和抽屉菜单的图标尺寸、位置及激活态，并支持快捷进入运行事件中心
- **优化** 后台轮询按面板状态自适应降频，实时播放增加服务端短时共享缓存
- **优化** 工单红点改用轻量计数接口，避免每次加载完整工单列表
- **优化** 工单大厅改为服务端分页、筛选、搜索与排序，大量工单下只加载当前页
- **优化** Chart.js、Font Awesome、海报和富文本组件改为本地按页面加载，减少公共 CDN 对首屏的影响
- **优化** API 缓存按接口实时性设置有效期，实时数据不再沿用统一 5 分钟缓存
- **优化** 仪表盘统计移入线程池并启用单次刷新保护，后台预热不再阻塞其他页面请求
- **优化** 消息中心改为增量拉取新消息并自动降频，空轮询不再重复渲染完整会话
- **优化** 数据洞察改用 SQLite 聚合统计，仅返回最近 100 条明细，减少大数据量下的 Python 循环
- **优化** 用户管理改为服务端分页、筛选和排序，账号到期检查改为统一后台任务
- **优化** 公共布局及插件、用户、设置、机器人、工单页面的 CSS/JS 静态化复用，头像和海报延迟加载
- **优化** 静态资源增加分级浏览器缓存，第三方本地资源启用长期不可变缓存
- **修复** 限流持久化由重复追加改为快照覆盖，避免 `rate_limit_records` 长期重复膨胀
- **修复** Service Worker 不再缓存含用户会话信息的后台 HTML，避免更新后显示旧页面
- **安全** Webhook 请求体限制、通知重试内容 AES-GCM 加密及敏感日志脱敏

## v1.3.72 (2026-07-01)

- **重构** 统一登录封禁系统，合并双端口重复逻辑（删除约290行）
- **新增** 临时账号密码类型改为每账号独立设置，支持在面板中编辑
- **修复** 登录限流优先使用 X-Forwarded-For 获取真实 IP
- **修复** 机器人工单操作兼容所有未完成状态 + tid 类型转换
- **新增** 临时账号密码支持纯数字选项（带安全提示）

## v1.3.71 (2026-06-27)

- **修复** 登录锁定改为 IP+用户名 维度，不再一人失败锁全员
- **修复** 工单大厅数据不实时显示（移除缓存）
- **修复** 手动接单后工单消失（乐观更新）
- **修复** Webhook 入库同步未自动完成待审批工单
- **新增** 入库同步完成后通知求片者 TG 机器人
- **修复** 注册并发导致有效期变永久、重复用户名
- **修复** 映迹工坊海报下载报错 e.target.closest is not a function
- **优化** 注册提交防重复点击

## v1.3.54 (2026-05-18)

### 🔒 安全加固（重大版本）

本次更新包含全面的安全审计与修复，涵盖严重/高危/中危/低危漏洞共 30+ 项。

#### 鉴权体系统一重构
- **FastAPI Depends() 依赖注入**：42 个路由文件 + 插件文件全部迁移至统一鉴权模式
- **新建 `app/core/deps.py`**：集中管理 `require_admin`、`require_login`、`CurrentUser` 等依赖
- **消除重复代码**：移除各文件中散落的 `check_login()`、`check_admin_login()` 等重复函数
- **Python 3.9 兼容**：修复 `type | None` 语法，使用 `Optional[type]`

#### 严重漏洞修复
- **管理员权限检查缺失**：11 个路由文件（clients、db_tools、plugins、tasks 等）的管理接口补全鉴权
- **SSRF 漏洞**：`/api/ping`、头像 URL 下载、MoviePilot 测试端点添加 `validate_url()` 校验
- **路径穿越**：PWA 图标接口添加 `os.path.realpath` 目录校验
- **环境变量初始化漏洞**：修复通过环境变量注入管理员账号的绕过问题
- **子账号权限提升**：修复子账号可将自己提升为管理员的漏洞

#### 高危漏洞修复
- **Webhook Token 硬编码**：默认值从 `"embypulse"` 改为 `secrets.token_urlsafe(32)`
- **API Key 明文传输**：Emby API Key 从 URL 参数迁移至 Header 传递（`X-Emby-Authorization`）
- **XSS 漏洞**：用户消息内容、机器人消息、前端 JS 添加 HTML 转义过滤
- **Session 固定攻击**：登录时重新生成 Session ID
- **CSRF 防护**：敏感操作添加 CSRF Token 校验

#### 中危漏洞修复
- **敏感数据加密**：AES-CBC 密钥派生从单次 SHA-256 升级为 PBKDF2（100k 迭代），向后兼容旧密钥解密
- **信息泄露**：异常信息不再直接返回客户端（`str(e)` → 通用错误消息）
- **时序攻击**：Bot Webhook Token 比较改用 `hmac.compare_digest`
- **诊断接口**：配置值显示为 `****` 而非前 10 位字符
- **登录锁定 DoS**：移除用户名锁定（仅保留 IP 锁定），防止通过锁定他人账号实施 DoS

#### 低危漏洞修复
- **密码策略统一**：所有注册渠道（社区、邀请链接、机器人）密码最低长度统一为 8 字符
- **头像上传验证**：添加 magic bytes 校验（PNG/JPEG/GIF/WebP），防止伪造文件类型
- **速率限制**：注册接口 `/api/register` 添加 5 次/分钟限制
- **审计日志**：关键操作（登录、用户管理、配置修改）记录审计日志

### 🐛 Bug 修复

- 修复社区门户 `/request` 页面登录后重定向问题（改用模板内嵌登录弹窗）
- 修复 `stats.py`、`dedupe.py`、`gaps.py` 的 Depends 导入缺失
- 修复页面端点返回 401 JSON 而非登录重定向的问题

### 📝 升级说明

- 旧版 AES 加密数据可自动解密（PBKDF2 优先，失败回退 SHA-256）
- Webhook Token 如已自定义则不受影响；未自定义的将自动生成新 Token
- 建议升级后检查 `.env` 或配置文件中的 `webhook_token` 是否需要同步更新

---

## v1.3.53 (2026-05-14)

### 🎯 新功能

#### 用户机器人使用限制
- **关注频道/加入群聊验证**：要求用户关注指定频道或加入指定群聊后才能使用机器人
- **智能缓存策略**：检查结果可配置缓存时间（0-3600秒），平衡响应速度与安全性
- **手动刷新验证**：新增 `/check` 命令，用户可手动刷新验证状态
- **群聊配置优化**：
  - 支持卡片式UI添加群聊
  - 显示群名称和可点击邀请链接
  - 输入框添加清晰标签（群ID、群名称、邀请链接）

#### 缓存配置说明
- **设为 0**：每次都检查（最严格，响应慢 2-3 秒）
- **建议 60-120 秒**：平衡速度与安全性（默认 120 秒）
- **设为 300+ 秒**：响应快，但用户取关后仍可使用一段时间

### 🐛 Bug 修复

#### 用户社区 Session 混乱问题
- **问题**：用户登录后显示其他用户的名字，签到显示未登录
- **原因**：浏览器/CDN缓存 + Session未完全清除
- **修复**：
  1. 登录/注册时清除整个 Session，防止残留其他用户数据
  2. 登录成功后强制刷新（添加时间戳参数）
  3. 添加严格的 CDN/代理缓存控制头
  4. HTML 添加 `no-cache` meta 标签

#### 使用限制缓存问题
- **问题**：缓存后命令响应仍然慢（6秒）
- **原因**：每次"快速检查"都要调用 Telegram API
- **修复**：缓存有效期内完全信任缓存，不做任何 API 调用

#### 工单大厅分页
- **问题**：分页下拉选择器样式不显示
- **原因**：自定义 CSS 与 Alpine.js 冲突
- **修复**：使用 Alpine.js 原生实现分页选择器

### ⚡ 性能优化

- **使用限制检查**：智能缓存策略，避免重复 API 调用
- **缓存时间可配置**：管理员可根据需求调整缓存时间

### 📝 配置项更新

新增配置字段：
- `user_bot_restriction_enabled` - 是否启用使用限制
- `user_bot_required_channels` - 必须关注的频道（换行分隔）
- `user_bot_required_groups` - 必须加入的群聊（JSON 格式）
- `user_bot_restriction_cache_ttl` - 检查结果缓存时间（秒，默认 120）

### 🔧 技术细节

#### HTTP 响应头
用户社区页面现在返回以下缓存控制头：
```
Cache-Control: no-store, no-cache, must-revalidate, max-age=0, private
Pragma: no-cache
Expires: 0
Vary: Cookie, Authorization
```

#### Session 处理
- 登录/注册时使用 `request.session.clear()` 清除整个 Session
- 防止残留其他用户数据导致混乱

---

## v1.3.52 (2026-05-13)

### 🐛 Bug 修复

- 修复配置保存问题 - `server_type` 未定义导致的 UnboundLocalError
- 修复公网 URL 验证逻辑 - 正确处理 JSON 数组格式
- 只在 Emby 配置变化时验证连接，避免其他配置无法保存

---

## 升级建议

### 如果使用了 CDN/反向代理

建议在 Nginx 配置中添加：
```nginx
location /request {
    proxy_cache off;
    add_header Cache-Control "no-store, no-cache, must-revalidate, max-age=0, private";
    add_header Pragma "no-cache";
    add_header Expires "0";
    add_header Vary "Cookie, Authorization";
}
```

### 如果使用了 Cloudflare CDN

建议在 Cloudflare 页面规则中：
1. 创建规则：`*yourdomain.com/request*`
2. 缓存级别：Bypass
3. 浏览器缓存 TTL：Respect Existing Headers