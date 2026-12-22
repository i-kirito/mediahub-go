# MediaHub-Go 重构审查报告 · 第二轮（2026-12-17）

> 审查范围：第一轮 3 个 P1 修复复核 + 权限/可见性 + 分页/排序/筛选参数契约 + 错误路径/空数据 + 前端↔Go 路由全量匹配 + 第一轮遗留 5 个工单路由。
> 基线：`go build` / `go vet` / `go test` 全绿（27 个测试包全部通过，含本轮新增 13 个测试文件）。
> 线上部署未改动；本报告仅修改 Go 仓库代码/测试，部署由 coordinator 执行。
> 方法说明：前端契约以**线上生产环境实际加载的 static/js 文件**（只读抓取 mh.example.com，56 个 JS）+ `docs/contract/frontend-assets-manifest.json` 清单 + 本地 merged 模板交叉验证；Go 路由表由新增的 `TestDumpRouteInventory` 直接遍历 chi 注册表生成（973 条，含 portal）。

## 一、第一轮修复复核结果

| 第一轮修复 | 复核结论 |
|---|---|
| P1-1 工单逾期时间基准 | **发现残留 bug，已修**（见 P1-A）。时钟注入与三处判定统一的思路正确，但 SQL 绑定参数格式与 `datetime()` 输出不一致，产生新的同日误判。 |
| P1-2 媒体库分布恒 0 | **正确**。`GetLibraryFolderTotal`（`/Items?ParentId&Recursive&Limit=1` 读 `TotalRecordCount`）与 Emby 4.10 契约一致；`VirtualFolder.ItemId` JSON 标签与 Emby `/Library/VirtualFolders` 一致；失败降级为 0 不影响其余字段；overview 5 分钟缓存未破坏。 |
| P1-3 自动接单状态契约 | **发现残留 bug，已修**（见 P1-B）。legacy 形状/去重/校验/降级主体正确，但适配器解包类型错误使影巢状态永远为空。 |

### P1-A（已修复）工单逾期 SQL 字符串比较格式错位 —— 第一轮 P1-1 的残留
- **页面**：工单大厅。
- **现象**：`counts.overdue`、`status_filter=overdue` 与单行 `overdue` 标记在「SLA 截止时间落在参考时间同一天但更晚」时互相矛盾：计数/筛选把未逾期工单判为逾期，单行标记（Go 解析）判为未逾期——正是 P1-1 要消除的三类不一致。
- **根因**：绑定参考时间用 ISO 布局 `2006-01-02T15:04:05.000000000Z`，而 `datetime(created_at, '+24 hours')` 输出 `2006-01-02 15:04:05`。SQLite 按字节比较 TEXT：同日期前缀下空格（0x20）< `T`（0x54），于是**任何同一天的截止时间都恒小于参考时间**。已用 modernc/sqlite 实测证实。第一轮新增的固定时钟测试只覆盖了跨日边界，未暴露该问题。
- **修复**：`internal/domain/community/types.go` 新增 `formatSQLiteClock`（`YYYY-MM-DD HH:MM:SS` UTC，与 `datetime()` 输出同布局）；`store.go` 与 `requests_compat.go` 的逾期子句改为两侧都经 `datetime()` 归一化：`datetime(CASE WHEN COALESCE(sla_due_at,'') <> '' THEN sla_due_at ELSE datetime(created_at, ?) END) < ?`，参考时间以 `formatSQLiteClock(nowRef)` 绑定。`sla_due_at` 无论存的是 ISO 还是空格布局均被正确解析（`datetime()` 兼容两种布局，实测确认）。
- **测试**：`requests_overdue_clock_test.go` 新增 `TestManageRequestsOverdueSameDayBoundaries`（同日 23:00 截止=未逾期、同日 06:00=逾期、ISO 布局截止、无 sla_due_at 回退 created+24h 四例；旧代码下 counts=3≠2 必失败）。

### P1-B（已修复）自动接单状态适配器影巢结果永远为空 —— 第一轮 P1-3 的残留
- **页面**：工单大厅「自动接单状态」卡片。
- **现象**：即使影巢有可用资源，卡片也显示「影巢暂无资源」。
- **根因**：`plugins.SearchHDHive` 返回的 `items` 是**类型化** `[]plugins.HDHiveSearchItem`；`auto_status_adapter.go` 用 `resp["items"].([]any)` 断言——Go 中 `[]HDHiveSearchItem` 断言为 `[]any` 必然失败，`rawItems` 恒为 nil。另外 `subscriptionToMap` 硬编码 `completed_episode: 0`，MP 进度显示「0/N」误导（MoviePilot 订阅列表只有 total/lack，无 completed 字段）。
- **修复**：`HDHiveResults` 同时支持 `[]HDHiveSearchItem` 与 `[]any` 两种形状；`completed_episode` 改为 `max(total-lack, 0)` 派生。
- **测试**：新增 `internal/web/auto_status_adapter_test.go`（键格式 movie→season 0、completed 派生、类型化解包回归、nil 上游降级）。

## 二、第二轮新发现问题（按页面/严重级别）

### P1-C（已修复）缺集快速转存 · TMDB 季列表 404
- **页面**：缺集管理 → 快速转存弹窗。
- **现象**：弹窗读取季列表必失败（「服务器未返回有效数据」/「未取得当前剧集的 TMDB 季列表」），无法提交快速转存。
- **根因**：前端（gaps-quick-import.js:59）调用 `GET /api/gaps/quick-import/tmdb/{id}/seasons`（legacy `overlay.gaps_extensions` "Get Tmdb Seasons"，routes-inventory 可查），Go 只注册了 `/tmdb/{tmdb_id}`（无 `/seasons` 后缀）；且前端要求 `data.tmdb_id` 与非空 `data.seasons[]`（行内 `season_number` 必须为 1–99 唯一整数，否则整表拒绝），Go 旧路径返回 `data.id` 且 TMDB 特辑（season 0）未过滤。
- **修复**：`gaps_compat.go` 新增 `GET /api/gaps/quick-import/tmdb/{tmdb_id}/seasons`：过滤 season<1/>99 与重复项，输出 `tmdb_id/name/seasons[{season_number,name,episode_count,air_date,selectable}]`；TMDB 未配置或上游错误时降级为空列表（200，前端显示友好重试提示）；保留旧路由兼容。
- **测试**：`gaps_quick_import_seasons_test.go`（形状/过滤/降级/400）。

### P1-D（已修复）内容排行 · top_movies 返回结构与参数全面失配
- **页面**：内容库（内容排行，/content）。
- **现象**：页面恒显示「该维度下暂无播放记录」；时间范围/用户/分类/排序/排除类型全部无效；「环比上一周期」对比失效。
- **根因**：前端（content.html:766）调用 `GET /api/stats/top_movies?user_id=&category=&period=&sort_by=&exclude_types=`（另发 `period=previous_*` 做环比），读取**顶层 `data` 数组**、行内 PascalCase 字段（`ItemName/PlayCount/TotalTime/ItemId/PosterId`）；Go 返回 `{items:[snake_case]}` 且只解析 `days/limit`，其余参数全部忽略。gap-matrix 当时只核对了 `status:success` 信封，未核对载荷。
- **修复**：
  - `playback/reader.go` 新增 `TopItemsQuery` + `GetTopItemsFiltered`（半开时间窗 [Start,End)、用户、类型允许/排除、按时长排序、LIMIT，全部参数化 SQL）。
  - `analytics` 新增 `TopItemsFilter`/`FilteredTopItemsProvider` 可选接口、`GetTopMoviesFiltered`（含全参数缓存键）、`resolveRankingPeriod`（today/week(周一起)/month/quarter/year 日历窗口 + `previous_*` 按日历单位回移；窗口按服务时钟自身时区计算，生产即 NAS 本地时区）、`legacyTopMovieItems`（PascalCase 映射）。
  - `handleTopMovies` 重写：带 `period` 参数走兼容路径（默认 Top 50，`limit` 可覆盖；`user_id=all` 视为无过滤；`sort_by=time` 按时长；`exclude_types` CSV 排除 Audio/Book/Trailer 等），无 `period` 保持原 `days/limit` 行为。响应同时含 `data`（legacy）与 `items`（原形状），旧调用方不受影响。
  - 无过滤能力 reader 的降级路径：滚动窗口近似 + Go 内过滤/排序（当前接线的 adapter 已实现过滤接口，降级仅理论存在）。
  - `web/adapters.go` 新增 `GetTopItemsFiltered` 桥接。
- **测试**：`content_ranking_test.go`（12 组 period 窗口解析、处理器契约：参数转发/排除生效/data 信封/previous_* 位移/sort_by/user_id=all、降级路径、legacy days 路径回归）+ `reader_filtered_test.go`（真实 SQLite 快照：窗口/用户/排除/时长排序/无界）。
- **备注**：`ProductionYear/Genres/CommunityRating` 未提供——前端三处均有 `item.X ?` 守卫，显示为空但不破坏；`PosterId` 前端回退 `ItemId`。legacy 可能经 Emby/TMDB 联查补充，列为待确认。

### P1-E（已修复）工单大厅 · 排序参数被忽略
- **页面**：工单大厅。
- **现象**：排序下拉（最新优先/最早优先/未处理优先/热度最高，默认「未处理优先」）切换无效，列表恒为最新优先。
- **根因**：前端每次列表请求携带 `sort=`（requests-admin.js:1051，模板有真实 `<select>` 绑定），Go `handleAdminRequestsCompatList` 未解析 `sort`，SQL 固定 `ORDER BY created_at DESC`；前端无客户端二次排序，服务端顺序即最终顺序。
- **修复**：`RequestFilter.Sort` + `requestsOrderBy`/`lessRequestsBySort`（SQL 与内存路径同语义）：`time_asc`（升序）、`status_asc`（待处理→处理中(1/4/7)→已完成/已拒绝，组内最新优先）、`hot_desc`（vote_count 降序）；未知值回退最新优先。参数名兼容 `sort`/`order_by`/`sort_by`。
- **测试**：`requests_sort_test.go`（五种排序 + 未知值回退，SQL 路径实测）。

### P1-F（已修复）去重治理 · 结果页完全不渲染
- **页面**：去重治理（/dedupe）。
- **现象**：扫描完成后结果区空白（除非命中旧版 localStorage 缓存）。
- **根因**：前端（dedupe.html:693-705）要求响应 `{success:true, data:{groupKey:[items...]}, pagination:{page,total_pages,total}, emby_url, server_id}`，且以 `page`/`page_size=40` **按组**分页、按 `data.success` 真假决定是否渲染；Go 返回 `{status:"success", groups:[...], items:[...], total, limit, offset}`——无 `success` 布尔、无 `data` 映射、无 `pagination`，且只认 `limit/offset`。`data.success` 为 undefined → 渲染分支整体跳过。行内 `has_dovi === 1` 等数值比较与 Go 的 JSON 布尔（true/false）也不匹配，`resolution` 期望 `4K/1080P` 徽标而 Go 存 `2160p/1080p`。
- **修复**：`handleDedupeResults` 重写为双契约响应：保留原 `groups/items/total/limit/offset/status`（既有测试与潜在调用方不变），新增 `success:true`、`data`（groupKey→items 映射，标志位 0/1 整数、分辨率映射 2160p→4K/1080p→1080P/720p→720P/480p→480P）、`pagination`（page/page_size/total/total_pages）、`emby_url`/`server_id`（空串——前端回退 layout.html 全局 `EmbyLinks.configure(ep_emby_link_base, server_id)`，无需每请求调用 Emby /System/Info）；分页同时支持 `page/page_size` 与 `limit/offset`。
- **测试**：`dedupe_results_compat_test.go`（信封/组分页/数值标志/分辨率映射/page2 正确组/无参默认页回归）。

### P1-G（已修复）洗版升级 · 「开始扫描」404
- **页面**：洗版升级（/refine、/refiner）。
- **现象**：「开始扫描」按钮点击后网络错误/无响应，扫描进度卡片永不出现。
- **根因**：生产 `refiner-static/dashboard.js` 活跃调用 `POST /api/refiner/scan/start`（body `{excluded_libraries}`），随后每 1.5s 轮询 `GET /api/refiner/scan/status` 读取 `is_scanning/progress/scanned_count/total_count/elapsed_seconds`；legacy 存在该路由（inventory "Start Scan"），Go 未注册（全量接管下 404），且 Go 的 scan/status 是静态值（`is_scanning` 恒 false）。
- **修复**：
  - 新增 `POST /api/refiner/scan/start`：Emby 未配置→400 明确错误；已有扫描在跑→400 且消息含「进行中」（前端对该字符串特判为 warning toast）；否则启动后台单飞扫描（10 分钟超时上下文，`syncRefinerItemsFromEmbyEx` 支持按请求覆盖排除库 + 进度回调）。
  - `scan/status` 升级为动态：真实 `is_scanning/progress/scanned_count/total_count/elapsed_seconds`，保留原 `total/upgradable/dry_run` 字段，失败附 `last_error`。
  - 错误信封同时携带 `error`/`message`（前端读 `json.detail || json.message`）。
- **测试**：`refiner_scan_start_test.go`（单飞：启动→运行中→二次启动 400 含「进行中」→释放后完成且计数正确→可重启；Emby 未配置 400）。

### P2-A（已修复）用户管理 · 超过 200 用户静默截断
- **页面**：用户管理（/users、/users_manage）。
- **现象**：用户数 >200 时列表/统计缺失后续用户（当前私有库未必触发，属"超大库"隐患）。
- **根因**：前端（users.js）无 `server_managed:true` 时走**客户端分页/过滤/排序**模式，要求服务端返回完整名单；Go `handleManageUsersList`/`handleCompatUsersList` 以 `Limit: maxPageLimit(200)` 调用 `ListUsers`，`normalizeLimitOffset` 将任何 >200 的 limit 截回 200——超出部分静默丢失。
- **修复**：`UserListFilter.All` 字段；`ListUsers` 在 All 时跳过分页返回全量；两个兼容处理器置 `All: true`。其他调用方分页行为不变。
- **测试**：`manage_users_limit_test.go`（250 用户两个端点均全量返回）。

### P2-B（已修复）错误路径 · 播放快照缺失 → 500（4 个接口）
- **页面**：仪表盘、观看历史、内容排行、数据洞察相关组件。
- **现象**：播放快照库不存在（新装、未配置 playback-reporting.db、同步器未跑）时，`/api/stats/top_movies`、`/api/stats/top_users`、`/api/stats/trend`、`/api/history/list` 返回 500 `playback: snapshot database unavailable`——页面报错/白屏而非空状态。
- **根因**：`PlaybackReader.acquire` 对缺失快照返回 `ErrSnapshotUnavailable`，`PlaybackAnalyticsAdapter` 原样上抛，analytics 处理器转 500。
- **修复**：适配器新增 `playbackUnavailable` 判定，所有读取方法（totals/trend/topMovies/topItemsFiltered/topUsers/clientStats/recentHistory）将「快照尚未生成」视为**无数据**（空载荷 + 200），其余错误仍上抛。
- **测试**：`error_paths_smoke_test.go`（见 P2-C）。

### P2-C（已修复）错误路径 · Emby 不可用 → 洞察接口 500
- **页面**：质量洞察（/insight）。
- **现象**：refiner_items 表为空且 Emby 回退查询失败时，`/api/insight/summary|codecs|resolutions|low-quality` 等返回 500（`fetch emby media items: ...`）。
- **根因**：`buildInsightSnapshot` 对 Emby 回退失败直接返回错误。
- **修复**：Emby 失败时降级为（可能为空的）refiner_items 快照，`source` 保持 `refiner_items`；前端渲染零值/空状态，强制刷新（force）在恢复后重建。
- **测试**：新增 `error_paths_smoke_test.go` 端到端冒烟：空库 + 全部上游不可达（Emby/TMDB/CMS/115/Quark/MP 指向拒连端口）下遍历 29 个管理端 GET 接口，断言无 5xx 且 2xx 均为合法 JSON。该测试同时守护本轮新增的 top_movies period 路径。

### 权限与可见性审查结论（未改动）
- 管理面：Stage 1/2/3 所有管理路由组均挂 `CSRFMiddleware + AuthMiddleware + RequireAdmin`（router.go 逐组核对）；`requireAdminIfPresent` 为处理器级纵深防御。
- 用户门户（10308）：`PortalAllowlistMiddleware` 白名单（23 前缀 + library/image 正则 + sw.js，与 edge-and-bridge-spec 4.1 一致）+ 路径穿越拒绝；管理/健康/诊断路径严格 404。
- 用户级隔离：门户用户端点一律 `requirePrincipal` 并绑定 `p.UserID`（收件箱/已读/反馈/积分/签到/投票）；`resolveScopedUserID` 强制非管理员只能读自己的统计（badges/user_details/trend/poster_data/history），`user_id=all` 仅管理员有效。
- 本轮新增的 5 个工单路由挂载于 `MountAdminRoutes`（管理组内），受同样的中间件保护。
- 结论：未发现越权/泄露问题，无需改动。

### 分页/排序/筛选/搜索契约核对结论
| 页面 | 结论 |
|---|---|
| 内容排行 | **失配 → 已修**（P1-D） |
| 数据洞察 | `insight/quality` 仅 `force_refresh`，一致（第一轮 P2-1 已知项维持） |
| 缺失 | `/api/gaps/list` series_id/library_id/library_name/q/search/season/status/limit/offset，与前端一致 |
| 洗版 | 端点全匹配；**scan/start 缺失 → 已修**（P1-G）；scan/items 参数 anomaly/resolution/search/video_codec/video_range 与 Go 一致 |
| 去重 | **失配 → 已修**（P1-F） |
| 播放历史 | `/api/history/list` page/limit/user_id/keyword 一致；非管理员 user_id 强制本人 |
| 刮削记录 | groups 参数 library/state/q/page/page_size 完全一致；page_size 允许集 {10,20,50} 与前端选项一致；legacy 库不可达时降级空结构（200） |
| 用户管理 | 客户端分页/过滤/排序模式（无 server_managed）与 Go 全量返回一致；**200 截断 → 已修**（P2-A）；sort/tags/filter/search 由前端客户端处理，Go 无需实现 |
| 消息中心 | 管理端 `/api/messages/*` 路由齐全；用户端收件箱走门户 principal 绑定 |
| 工单大厅 | **sort 忽略 → 已修**（P1-E）；逾期时钟第一轮已修、本轮再修残留（P1-A）；page/page_size/status_filter/search/media_type/user_id/sla_limit/badge 一致 |

### 前端↔Go 路由全量匹配（补全第一轮）
- 方法一：`docs/contract/frontend-api-gap-matrix.json` 500 个端点 → 段感知匹配后仅 3 个"疑似缺失"，全部核实为模板字面量解析伪影（`authorize${suffix}`、`badges${query}`、`user_details${query}` 均为查询串拼接，Go 均有对应路由且支持相应参数）。
- 方法二：线上生产环境实际 JS（56 个文件，只读抓取）提取 318 个唯一 API 路径 + 271 个带方法 fetch 调用 → 与 Go 973 条注册路由（含 portal）段感知匹配，**除上述伪影外零缺失**。
- 真实缺口 1 个：`/api/gaps/quick-import/tmdb/{id}/seasons`（P1-C，已修）。第一轮矩阵漏检原因：矩阵只核对路由路径与 `status` 信封，未核对载荷形状与动态拼接路径；本轮 P1-D/F/G 均为信封/载荷级失配而矩阵标记 aligned。建议后续将矩阵升级为载荷级核对。
- 第一轮遗留 5 路由中 4 个已按兼容方式补上（见下节），第 5 个（quick-import-approve）为诚实降级。

## 三、第一轮遗留 5 个工单路由的处理

| 路由 | 处理 | 说明 |
|---|---|---|
| `GET .../{tmdb_id}/{season}/events` | **已实现** | 无 `media_request_events` 表，改为从工单记录合成时间线（submitted/update_submitted、approve/finish/reject/manual/download_started、sla_overdue），最新在前，字段含 `id/event_type/event_label/message/created_at/actor_name/source/details`，类型名对齐前端图标映射；工单不存在 404。测试 `TestRequestEventsTimelineContract`。 |
| `GET .../quick-approval-status` | **已实现** | 读取 `request_quick_approvals`（AI 审批流已在写入该表）：`event_id` 优先、tmdb+season 兜底；状态映射 pending→queued、approved→processing、rejected→failed，已知状态透传；无记录时返回终态 `failed`+诚实消息（前端停止轮询并提示，而非误报"后台处理中"）。测试 `TestQuickApprovalStatusContract`。 |
| `POST .../quick-import-approve` | **兼容降级（409 未启用）** | 忠实实现需要完整 115 转存 worker（分享核对→转存→Emby 入库→事件记录→多季原子预订），Go community 域无此 worker，属第一轮判定的"较大改动"。返回 `409 {status:error, code:quick_import_not_enabled, message:"快速审核转存 worker 尚未在 Go 端启用…"}`——前端 `apiJson` 会把它作为 toast 原文展示，管理员得到准确原因而非 404/假成功。**不返回假 success**：否则工单会停留在永不推进的"转存处理中"。测试 `TestQuickImportApproveDegradesHonestly`。 |
| `POST .../auto-retry` | **已实现** | 操作 `request_auto_jobs` 记录：已有任务→重置为 queued（dry-run 模式为 dry_run）并清空错误；无任务但工单存在→按工单记录新建（对齐 legacy"重新加入自动接单队列"）；工单不存在→404。测试 `TestAutoRetryCancelLifecycle`。 |
| `POST .../auto-cancel` | **已实现** | 幂等：将 queued/running/dry_run 任务置为 cancelled（前端任务列表已识别该状态，显示"管理员已接管"）；无活动任务也返回 success（cancelled=0）。前端本就不读响应（fire-and-forget）。同上测试。 |

> 注意：Go community 域的自动接单目前只有**任务记录**，没有消费队列的 worker（legacy 有）。retry/cancel 的状态语义与任务列表 UI 完全兼容，但"排队后实际发生什么"取决于后续是否移植 worker——这与 quick-import-approve 同属一个待立项范围。

## 四、已修复文件清单（本轮）

| 文件 | 变更 |
|---|---|
| `internal/domain/community/types.go` | 新增 `formatSQLiteClock`；`RequestFilter.Sort`；注释修正 |
| `internal/domain/community/store.go` | 逾期 SQL 归一化；`requestsOrderBy`/`lessRequestsBySort`；列表排序接线 |
| `internal/domain/community/requests_compat.go` | 逾期 counts SQL 归一化；`sort` 参数解析；挂载 quick 路由组 |
| `internal/domain/community/requests_quick_compat.go` | **新增**：events/quick-approval-status/quick-import-approve/auto-retry/auto-cancel 五路由 |
| `internal/domain/community/auto_status.go` | 接口注释修正 |
| `internal/web/auto_status_adapter.go` | 类型化 items 解包修复；completed_episode 派生 |
| `internal/domain/library/gaps_compat.go` | 新增 `/quick-import/tmdb/{id}/seasons` 路由与处理器 |
| `internal/domain/library/routes.go` | dedupe results 双契约响应 + `dedupeCompatItem`/`dedupeCompatResolution` |
| `internal/domain/library/refiner.go` | `syncRefinerItemsFromEmbyEx`（排除覆盖 + 进度回调） |
| `internal/domain/library/refiner_compat.go` | `scan/start` 路由与单飞扫描；scan/status 动态化 |
| `internal/domain/library/service.go` | `refinerScanState` 字段 |
| `internal/domain/analytics/types.go` | `TopMoviesResponse.Data`、`LegacyTopMovieItem`、`TopItemsFilter`、`FilteredTopItemsProvider` |
| `internal/domain/analytics/service.go` | `GetTopMoviesFiltered`、`resolveRankingPeriod`、`legacyTopMovieItems`、`handleTopMovies` 重写 |
| `internal/platform/playback/reader.go` | `TopItemsQuery` + `GetTopItemsFiltered` |
| `internal/web/adapters.go` | `GetTopItemsFiltered` 桥接；`playbackUnavailable` 空数据降级（7 个方法） |
| `internal/domain/sysops/types.go` | `UserListFilter.All` |
| `internal/domain/sysops/users_invites.go` | All 跳过分页 |
| `internal/domain/sysops/manage_users_compat.go` | 两个用户列表处理器 `All: true` |
| `internal/domain/sysops/insight.go` | Emby 不可用时洞察快照降级 |

新增测试文件（13 个）：`requests_sort_test.go`、`requests_quick_compat_test.go`、`auto_status_adapter_test.go`、`gaps_quick_import_seasons_test.go`、`dedupe_results_compat_test.go`、`refiner_scan_start_test.go`、`content_ranking_test.go`、`reader_filtered_test.go`、`manage_users_limit_test.go`、`error_paths_smoke_test.go`、`route_inventory_dump_test.go`（路由清单导出工具），以及 `requests_overdue_clock_test.go` 追加用例。

## 五、测试结果（本轮，全部修复后）

- `go build ./...`：通过
- `go vet ./...`：通过
- `go test ./...`：**27 个测试包全部通过**，无失败用例。新增测试函数 20 个（含 1 个路由清单导出工具测试），覆盖本轮全部修复点与 29 端点错误路径冒烟。

## 六、遗留/待确认清单

1. **quick-import-approve 与自动接单 worker**：需移植 115 转存 worker + `media_request_events` 表 + 多季原子预订，建议单独立项（第一轮已述，本轮维持结论并给出兼容降级）。
2. **events 时间线粒度**：当前为合成时间线，legacy 的细粒度事件（auto_queued/auto_mp_subscribed/hdhive_done/download_started 真实记录、SLA 提醒历史）需事件表移植后才有；合成版已覆盖前端图标类型的主要子集。
3. **Emby 数据正确性抽查受限**：本机无 Emby API key（脚本均从 `EMBY_API_KEY` 环境变量读取，未落盘），无法做带鉴权的线上数据比对。已完成：Emby 4.10.2.0 可达性确认（`/System/Info/Public`）、Go 客户端关键契约静态核对（`VirtualFolder.ItemId`、`TotalRecordCount` 信封、`/Items/Counts` 字段 + TotalItems 回退计算）。**建议部署后**用 Emby 后台对照：媒体库分布各库数量、内容排行数字、仪表盘总数。
4. **内容排行的元数据富化**：`ProductionYear/Genres/CommunityRating` 未提供（前端有守卫，显示为空）；如需与 legacy 一致需 Emby/TMDB 联查，待确认 legacy 实际行为后再定。
5. **period 窗口时区假设**：窗口按服务时钟自身时区取日历边界（生产=NAS 本地时区），播放记录 `DateCreated` 按 UTC 处理（沿用 reader 既有假设）。若 Emby 实际以本地时间写入 DateCreated，"今日"边界会偏移——部署后抽查确认。
6. **超大库扫描上限**：dedupe/refiner 扫描调用 Emby `/Items` 未显式传 Limit，依赖 Emby 默认页上限（约 1 万条）；超过该规模的库扫描会不完整。属既有行为，建议后续为扫描加显式分页。
7. **gap-matrix 工具改进**：矩阵的 aligned 判定只核信封，本轮 6 个载荷级失配（P1-C/D/E/F/G + 用户截断）均被标记 aligned。建议升级矩阵核对前端实际读取的字段（frontend_refs 已含行号，可自动提取）。
8. **top_movies 降级路径**（无过滤能力 reader）：`previous_*` 环比无法位移窗口（会拿到同一窗口，环比恒 0%）。当前接线的 adapter 已实现过滤接口，该路径仅为理论兜底。
9. **`/api/plugins/tg_channel_monitor` 裸路径**：前端面板 JS 以该路径为 base 拼接子路径，Go 子路由齐全；裸 base 本身无调用，无需实现（核实记录）。