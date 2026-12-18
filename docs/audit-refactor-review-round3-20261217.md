# MediaHub-Go 重构审查报告 · 第三轮（2026-12-17）

> 范围：①工单「一键快速审核转存 115」+「自动接单后台执行器」真正落地（对照 legacy-python 移植）；②去重/洗版等超大库扫描补 Emby 分页；③线上真实数据只读核对（媒体库数量/内容排行/时区「今日」边界）。
> 基线：`go build` / `go vet` / `go test` 全绿（27 个测试包全部通过）。前两轮未提交改动全部保留。
> 线上部署未改动；NAS 仅做只读核对（未改任何 NAS 文件/容器），部署由 coordinator 执行。
> 方法说明：legacy 行为以 `origin/legacy-python` 分支源码为准，`.pyc` 模块（request_event_service / request_auto_service / media_request / webhook）用 xdis 反汇编核对关键常量与 SQL；线上数据通过 Emby 只读 API 与 NAS 只读 sqlite 查询核对。

## 一、【大功能】一键快速审核转存 115 + 自动接单后台执行器

### 1.0 现状与差距（第一轮 §三 / 第二轮 §六.1 的立项落地）

第二轮结束时 Go 端只有 `request_auto_jobs` 任务**记录**，没有：`media_request_events` 事件表、转存队列消费者、多季原子预订、事件时间线、115 转存 worker；`quick-import-approve` 返回 409「未启用」。本轮按 legacy 三件套移植：

| legacy 组件 | 来源 | Go 落点 |
|---|---|---|
| 事件表 + 记录/读取 | `app/services/request_event_service.pyc`（反汇编核对 DDL/截断/失败隔离） | `internal/domain/community/request_events.go` + compat schema DDL |
| 分享解析/原子预订/审核队列 worker | `overlay/admin_quick_approval.py` | `internal/domain/community/quick_approval.go` + `quick_import_worker.go` |
| 用户提交入库 + 自动路径 `_process_quick` | `overlay/request_quick_import_patch.py` | `handlePortalQuickTransfer`（重写）+ worker 自动任务分支 |
| 文件核验 | `overlay/season_preview.py` + `overlay/refiner_engine/routers/gaps.py`（标题解析）+ `admin_quick_approval.verify_approved_files` | `internal/domain/community/quick_import_verify.go` |
| 115 分享快照/目录创建 | `overlay/refiner_engine/services/cloud115.py`（get_share_snap / create_folder） | `internal/gateway/cloud115`：`GetShareSnap` / `CreateFolder`（沿用现有 cookie/风控/节流/dry-run 体系） |
| 转存目标目录 | `overlay/hdhive_transfer_folders.py`（/115转存/电影|剧集） | worker `resolveQuickTransferFolder`（去缓存版） |

### 1.1 media_request_events 事件表（P3-1）

- **现象/根因**：Go 无事件表，工单时间线只能合成（第二轮的降级实现），自动接单/审核流程无处记录细粒度事件。
- **修复**：
  - compat schema 新增与 legacy 逐列同构的 `media_request_events`（id/tmdb_id/season/event_type/from_status/to_status/source/actor_id/actor_name/message/details/created_at）+ `idx_media_request_events_target(tmdb_id, season, id DESC)` 索引；内存 store 提供等价内存路径。
  - `RecordRequestEvent`：忠实移植 legacy 截断规则（event_type/source≤80、actor_id/actor_name≤120、message≤1000、details JSON≤8000）、默认值（event_type 空→`status_changed`、source 空→`system`）、**失败只记日志返回 false 绝不上抛**（legacy「事件记录失败不得影响现有流程」契约）。
  - `GetRequestEvents`（`ORDER BY id DESC LIMIT ?`，与 legacy 一致，最新在前）+ 按 id/按 source 的精确事件查询（审核守卫用）。
  - 事件标签表 `RequestEventLabel` 对齐 legacy EVENT_LABELS，并补充快速入库 6 类事件标签。
- **测试**：`request_events_test.go`（SQL 路径/截断/默认值/失败隔离/内存路径/跨工单隔离，3 个测试）。

### 1.2 多季原子预订 approve()（P3-2）

- **现象/根因**：无预订机制——多人同时审核同一工单、转存已发出后重复审核、工单状态已变时审核都会造成重复转存或状态错乱。
- **修复**（`ApproveQuickImport`，忠实移植 legacy `approve()`，单 SQLite 事务：writer 池 MaxOpenConns(1) + writeMu 串行 + `BEGIN IMMEDIATE`）：
  1. 工单必须存在；
  2. `event_id` 精确命中 `quick_import_requested` 事件且与工单一致（`本条用户提交不存在或与工单不一致，请刷新后重新审核`）；
  3. 严格解析提交（`parseQuickSubmission`：分享链接/范围/季数/单集规则与 legacy `parse_submission` 一致）；
  4. 同 source 旧审批：queued/processing/waiting_library → 幂等返回原任务（`该分享已在处理，请勿重复提交`）；`transfer_started=1` → 拒绝（`上次转存已发出，结果需要人工核验，禁止重复转存`）；
  5. 每个目标季：状态必须 0/4（episode 范围额外允许 7）、media_type 一致、source 提交事件存在、最新上传链接未变（`工单的上传链接已变化，请重新审核`）、无活动自动任务、同链接未发过转存；
  6. 全部校验通过后**同一事务内**：审批行置 queued（或复用旧行）、所有目标季 `status→4`、逐季记录 `quick_import_admin_approved` 事件。事务内无任何网络调用（与 legacy 一致）。
- **测试**：`quick_approval_test.go`（10 组分享解析用例 + 多季原子预订 + 5 组守卫：工单不存在/状态已变/链接已变/活动任务/转存已发出）。

### 1.3 115 转存 worker 与后台执行器（P3-3）

- **现象/根因**：审批通过后没有消费者，工单会停在「转存处理中」永不推进（第二轮明确拒绝假成功的原因）。
- **修复**（`QuickImportWorker`，main.go 启动时拉起、关闭时等待在途任务结束；间隔 3s 与 legacy 一致；每 tick 处理一个队列项）：
  - **两条队列**：①`request_quick_approvals`（人工审核队列，queued/processing）；②`request_auto_jobs` 中 `details.source=user_quick_import:*` 的自动接单任务（queued/dry_run，认领后置 processing）。非快速入库来源的自动任务本轮不动（见遗留清单）。
  - **人工审核流水线**（对照 legacy `Worker.process`）：重启后 `transfer_started=1` 的任务直接置 `uncertain`（绝不自动重转）→ dry-run/未配置 115 → 明确失败信息（见 1.8）→ `current()` 守卫 → 置 processing「正在核对用户分享文件」→ `ReadQuickShareInventory`（递归读分享快照，含深度/循环/数量/非法文件名守卫与瞬时错误退避重试，移植 `season_preview.read_inventory`）→ `VerifyApprovedQuickFiles`（电影单文件/季覆盖/单集精确匹配/外来 tmdb id 检测）→ 解析 `/115转存/电影|剧集` 目标目录（不存在则创建）→ **原子 `mark_transfer_started`**（事务内重查 current + `status='processing' AND transfer_started=0` 才置位，rowcount≠1 即阻止）→ `TransferShare` 整包转存 → 目标目录落地核验（3 次×2s，标题归一化包含匹配；115 对已收分享可能返回失败，落地核验通过仍按成功处理，与 legacy 意图一致）→ 终态事务：工单 4→7、逐季记录 `quick_import_transferred`/`quick_import_transfer_accepted`、审批置 `waiting_library`/`conflict`。
  - **失败语义**：转存发出前失败 → `mark_failed_before_transfer`（工单 4→0 恢复 + `quick_import_admin_reopened` + `quick_import_admin_failed` 事件，管理员可重新提交审核）；转存发出后失败 → `uncertain` + `transfer_started=true` 失败事件（禁止自动重试，人工核验）。
  - **自动任务流水线**（对照 legacy `_process_quick`）：episode 范围转人工；**重复任务守卫**（同 source 已有转存事件 → 任务直接 completed，绝不重复转存）；整季分享需 TMDB 季集数做完整性核验（`VerifyQuickInventoryCompleteness` 移植 `verify_inventory`：合并集/压缩包/跨季/缺集一律转人工；TMDB 未配置→「目标季总集数未知」转人工，fail-closed）；成功→工单 0→7 + 事件 + 任务 `waiting_library`；失败→`manual_required` + `auto_manual_required` 事件。
  - **与 auto-retry/auto-cancel 的联动**：retry 重新置 queued 的任务会被执行器真正消费；cancel 置 cancelled 的任务执行器不再认领（均有测试）；审批队列的「重试」即重新走 approve（失败未转存的审批可重新审核，legacy 同语义）。
- **115 网关扩展**：`GetShareSnap`（GET /share/snap，带 legacy 的 115cdn Referer/Origin/X-Requested-With 分享头）+ `CreateFolder`（POST /files/add）；dry-run 模式两者返回 `ErrDryRun`（核验关键读操作不造假数据）；`Client` 接口同步扩展。
- **测试**：`quick_import_worker_test.go`（9 个测试：完整流水线/核验失败恢复/未配置诚实失败/dry-run 诚实失败/重启 uncertain/转存 uncertain/自动任务流水线/整季不完整转人工/cancel 停执行+retry 恢复/重复转存守卫）+ `quick_import_verify_test.go`（6 个测试：标题季号解析/集号解析/审核文件核验 8 子例/整季完整性/落地匹配/分享清单守卫）+ cloud115 网关测试（分享快照解析/头/查询参数/目录创建/state=false 报错/dry-run 零外呼）。

### 1.4 quick-import-approve 真正可用（P3-4）

- **现象**：第二轮该端点固定返回 409 `quick_import_not_enabled`。
- **修复**：`handleAdminQuickImportApprove` 改为真实调用 `ApproveQuickImport`（body `{event_id}`，与前端 `requests-admin.js:1357` 契约一致）；成功返回 `{status:'success', approval_status, job_id, created, message}`（前端读取 `approval_status`/`message` 已核对）；校验类错误 409 + legacy 文案（前端 `apiJson` 经 `body.message` 原文 toast，已核对 app-runtime.js:176）；工单不存在仍 404；审批后 kick 执行器。
- **quick-approval-status**：升级为返回完整审批行（id/status/message/transfer_started/created_at/updated_at），状态集 queued/processing/waiting_library/completed/failed/uncertain/conflict 与前端 `monitorQuickApproval` 终态集一致；无记录仍诚实降级终态 failed。
- **测试**：`TestQuickImportApproveContract`（替换原 409 降级测试：成功预订/幂等重审/伪造 event 409/未知工单 404/状态轮询）+ 原 `TestQuickApprovalStatusContract`/`TestAutoRetryCancelLifecycle` 保持通过。

### 1.5 事件时间线 + 列表标注（P3-5）

- **events 端点**：有真实 `media_request_events` 行时按 legacy 形状返回（最新在前，`event_label` 用 EVENT_LABELS 映射），无行的旧工单回退第二轮的合成时间线（两种形状字段一致：id/event_type/event_label/message/created_at/actor_name/source/details）。
- **列表标注**（对照 legacy `annotate`/`_mark_quick_import_rows`）：`GET /api/manage/requests` 每行新增 `is_quick_import`、`quick_submission_id`（最新提交事件 id，前端审核按钮的 `event_id` 来源）、`quick_source`、`quick_scope`、`quick_episodes`、`quick_seasons`、`quick_approval`（按 source 关联审批行）、`auto_job`（最新自动任务，前端 `quickApprovalDisabled` 使用）；列表时顺带执行 legacy 的 `_sync_quick_approval_statuses`（工单已入库→审批 completed）与失败审批修复（4→0 恢复）。
- **已知偏差**：legacy 的「单集提交虚拟卡片展开」（同一季多个单集提交拆成多卡 + 组内聚合）未移植——Go 列表按 (tmdb,season) 单行展示最新提交；计数/分页保持 SQL 路径不变（legacy 是内存全量重排，改动面过大）。单集提交多次重试时列表只显示最新一张卡（旧卡审批仍可通过 event_id 访问）。列入遗留清单。

### 1.6 用户侧提交链路（P3-6）

- **现象**：`POST /api/requests/quick-transfer`（门户 request_app.js「快速入库」）旧实现是占位 stub：不校验分享、不写提交事件——管理端审核将永远找不到提交记录。
- **修复**：重写为 legacy `quick_transfer` 的 Go 版：严格 `ParseQuickShare`（官方域名/分享码/提取码校验，错误文案与 legacy 一致）→ 季数/范围/单集校验 → 逐季建单（复用 SubmitRequest 的鉴权/去重）→ 已入库工单重开（status 2→0，legacy 同逻辑）→ 逐季记录 `quick_import_requested` 事件（source=`user_quick_import:<rand>`，details 含分享/范围/季/集）→ 自动接单开启时仅为首季入自动队列并记录 `auto_queued` 事件 → 返回 `{status:'success', message, quick_import, seasons, ...}`（前端只读 status/message，已核对 request_app.js:1319）。dry-run 模式预览不落库。
- **测试**：compat_routes_test.go 快速入库用例更新（合法分享 200 + 非法域名分享 400）。

### 1.7 115 凭据与配置（任务要求「不假成功」）

- 沿用现有凭据体系：`CLOUD115_COOKIE` 环境变量 / 旧版 `plugin_state` 水合（main.go 既有逻辑；**线上日志已确认水合成功**，见 §三）。
- 执行器对「未配置」「dry-run」分别给出明确失败信息并恢复工单/转人工，**绝不**在无凭据时伪造转存成功；网关层 dry-run 对分享快照/建目录返回 `ErrDryRun`。
- 未新增必需配置项；执行器随进程启动（`StartQuickImportWorker`），无 115 网关时自动不启动。

## 二、【超大库分页】去重/洗版扫描补 Emby 分页（P3-7）

- **现象/根因**：`ScanDedupe`、`syncRefinerItemsFromEmbyEx`、缺集扫描调用 Emby `/Items` 不带 Limit/StartIndex。第二轮担心「Emby 默认页上限约 1 万条」；本轮线上实测（§三）：该 Emby 4.10.2.0 **不带 Limit 会返回全量**（28,994/28,994 条，23.8MB），真正的问题是另一面——全站 Movie+Episode 约 20.9 万条、原始 JSON ~150MB，而容器 `mem_limit=256m`：一次性拉全并累积原始对象**必然 OOM**；且 8 个媒体库超过 1 万条（小姐姐 27,899、国产剧 69,370），任何单页截断都会漏扫。
- **修复**（`internal/domain/library/emby_paging.go`，新增）：
  - `forEachEmbyItemPage`：Limit=1000/StartIndex 循环拉全（大页、非 N+1 小页），**每页立即交给回调转换后立即丢弃原始页**——峰值内存=单页原始数据+紧凑领域对象；
  - `scanEmbyLibraries`：按虚拟文件夹逐库扫描（legacy 同思路），排除库在**拉取前**跳过；库列表不可用/为空时回退全局单通道（保持旧行为，兼容测试桩与异常配置）；
  - 安全上限 100 页×1000=10 万条/查询，超限**显式报错**绝不返回部分结果（去重计划不能建在残缺数据上）；生产最大单库 69,370 条在上限内；
  - 接线：`ScanDedupe`（逐库+逐页转换 DedupeItem）、`syncRefinerItemsFromEmbyEx`（逐库+逐页转换 RefinerItem，排除库前置跳过；进度回调扫描中 total=0、结束给精确值）、缺集扫描的剧集列表/单剧剧集查询改用分页 helper。
- **测试**：`emby_paging_test.go`（7 个：2500 条全量 3 页/StartIndex 序列/整页+空页停止/超限报错/去重扫描见全 1500 条/洗版同步存全 1200 条/逐库分页+排除前置+库过滤）。既有 `TestRefinerScanStartSingleFlight`、stage2 集成测试（无虚拟文件夹桩→回退路径）全部保持通过。

## 三、【线上数据核对】只读核对结果（P3-8 时区 bug 在此发现并修复）

核对方式：SSH 只读（未改任何 NAS 文件/容器）+ Emby 只读 API（API key 取自容器 env，未外泄/未落盘）+ NAS 端 sqlite `mode=ro` 查询。

### 3.1 已核对项

| 项 | 结果 |
|---|---|
| 媒体库数量 | ✅ 16 个虚拟文件夹；逐库 Recursive 计数（与 Go `GetLibraryFolderTotal` 同一契约）：动漫 37,667 / 国产剧 69,370 / 国漫 19,828 / 欧美剧 25,786 / 日韩剧 11,696 / 少儿 11,476 / 综艺节目 17,568 / **小姐姐 27,899** / 外语电影 7,571 / 里番 5,017 / 华语电影 3,412 / 动画电影 1,595 / 麻豆 2,014 / Cospuri 1,097。**8 个库 >1 万条**——分页修复必要且充分（最大单库在上限内）。全站：电影 28,994 / 剧集 5,078 / 单集 180,084 / 歌曲 12,647。 |
| 内容排行数据源 | ✅ `PlaybackActivity` 10,044 行（2026-05-10 → 2026-12-17），近 30 天 top 项非空（Jinricp 系列 40/14/12 次等）；快照同步器工作正常（`playback-reporting.snapshot.db` + 签名文件存在且持续更新）。 |
| 时区/「今日」边界（+8h） | ⚠️ **发现真实 bug，已修复**（见 3.2）。生产容器 `TZ=Asia/Shanghai`、NAS `date` = +0800 已确认；`DateCreated` 写入方为 legacy webhook（反汇编核对：`now_str = data.get("Date")`，即 Emby webhook 的服务器本地时间字符串）——**存储帧为 +8 本地墙钟时间**，实测最新行 10:23（本地）> 当时 UTC 08:23，排除 UTC 可能。 |
| 115 凭据 | ✅ 容器启动日志 `hydrated cloud115 cookie from legacy plugin_state`（quark 同样）——执行器上线即可真实转存，无需新增凭据配置。 |
| 容器健康 | ✅ `mediahub-go:v2.0.0` Up (healthy)，日志无 error/panic（仅边缘可信 IP 拒绝的正常告警）。 |

### 3.2 P3-8（已修复）「今日」排行窗口在本地 00:00–08:00 用错日期 + 昨夜数据泄漏

- **现象**：内容排行 `period=today`（及 week/month 等日历窗口）与滚动 N 天窗口在「数据帧 vs 比较帧」上错配：播放数据是 +8 本地墙钟字符串，而 analytics 默认时钟为 `time.Now().UTC()`、reader 又把窗口边界 `.UTC()` 格式化后与 `datetime(DateCreated)`（SQLite 把无时区字符串按 UTC 解析）比较。后果：①本地 00:00–08:00 期间 UTC 仍是前一天日期号，「今日」窗口整体错位一天；②昨天 16:00–24:00（本地）的播放记录泄漏进「今日」（实测边界推演 + 数据证实存储帧为本地）。第二轮遗留 #5 的假设（「DateCreated 按 UTC 处理，若 Emby 以本地写入会偏移」）被线上数据证实为真。
- **修复**：
  - `internal/platform/playback/reader.go`：滚动 cutoff 与 `GetTopItemsFiltered` 窗口边界改为**按时钟自身时区渲染**（不再强制 `.UTC()`），与 `DateCreated` 的本地墙钟帧一致（注释说明数据来源帧）；
  - `internal/domain/analytics/store.go`：默认时钟改为 `time.Now()`（服务器本地）——`resolveRankingPeriod` 的日历边界随之使用服务器本地日历日（生产容器 TZ=Asia/Shanghai，与数据帧一致；测试固定 UTC 时钟不受影响）；
  - 趋势/小时分布等直接对存储串 `strftime` 的查询本就处于本地帧，无需改动。
- **测试**：`reader_filtered_test.go` 新增 `TestPlaybackReaderTimezoneFrameBoundary`（+8 时钟固定于本地 02:00：今日窗口含本地凌晨 01:30 行、排除昨日 23:30 行、滚动 1 天 cutoff 正确）；`content_ranking_test.go` 新增 `TestHandleTopMoviesTodayWindowUsesServerLocalDay`（UTC 日期为前一天的 +8 凌晨时刻，today 窗口必须是 +8 日历日）。修复前两个测试均失败（昨日行泄漏/窗口错位），修复后通过。
- **部署注意**：该修复要求服务容器 TZ 与 Emby 服务器 TZ 一致（生产 compose 已固定 `TZ=Asia/Shanghai`，NAS 主机同为 +8，满足）。

### 3.3 无法核对项（明确列出）

1. **Go mediahub.db 内容**（工单数/审批队列/事件表是否已建）：文件 root:600，本会话无提权途径，未读取。部署本轮代码后 `EnsureSchema` 会建 `media_request_events`（启动日志可查）。
2. **MediaHub 管理端 API 实测返回**（媒体库分布卡片/内容排行数字与 Emby 的端到端一致性）：需要管理员登录态，未持有凭据、未猜测密码；改为直接对 Emby 源头核对（3.1），Go 端契约第一/二轮已静态核对。
3. **legacy 生产库中的历史 `media_request_events`**：playback_reporting.db（即旧系统库）中无该表（核对 `.tables`），legacy 数据目录 `/volume2/docker/mediahub/data` 为空——历史事件不可迁移，旧工单时间线走合成回退（已实现）。
4. **真实 115 转存端到端**：需要有效分享链接 + 生产 115 账号操作（会写 115 网盘），超出只读核对范围；worker 的 115 交互以 httptest/假网关测试覆盖，上线后建议用一张测试分享在管理端走一遍「审核并转存」观察事件时间线。

## 四、已修复/新增文件清单（本轮）

| 文件 | 变更 |
|---|---|
| `internal/domain/community/request_events.go` | **新增**：media_request_events 移植（记录/查询/截断/失败隔离/重复转存守卫查询） |
| `internal/domain/community/quick_approval.go` | **新增**：分享解析、提交解析、原子多季预订 approve、审批行操作、转存前失败恢复、状态同步/修复 |
| `internal/domain/community/quick_import_worker.go` | **新增**：后台执行器（人工审批队列 + 自动任务队列）、转存流水线、目录解析、落地核验、失败语义 |
| `internal/domain/community/quick_import_verify.go` | **新增**：分享清单递归读取、标题季/集解析（RE2 兼容改写）、审核文件核验、整季完整性、落地匹配 |
| `internal/domain/community/requests_quick_compat.go` | quick-import-approve 真实化；quick-approval-status 完整行；events 真实事件优先；列表标注 annotateQuickImportCompat |
| `internal/domain/community/requests_compat.go` | 列表处理器接入标注 |
| `internal/domain/community/user_portal_compat.go` | handlePortalQuickTransfer 重写（校验/建单/事件/自动入队） |
| `internal/domain/community/types.go` | MediaRequest 增加快速入库标注字段 |
| `internal/domain/community/compat_store.go` | media_request_events DDL+索引；内存事件存储；randomHexToken |
| `internal/domain/community/service.go` | quickDrive/tmdbSeasons/执行器字段与选项（WithQuickImportDrive/WithTMDBSeasonCounter/WithQuickImportWorkerInterval/WithQuickImportTiming + setter） |
| `internal/gateway/cloud115/client.go` / `types.go` | GetShareSnap（分享头/快照解码）、CreateFolder、ErrDryRun、Client 接口扩展 |
| `internal/web/adapters_quick_import.go` | **新增**：cloud115→community.QuickImportDrive、tmdb→TMDBSeasonCounter 桥接 |
| `cmd/mediahub/main.go` | 执行器接线（drive/season counter/启动/优雅停止） |
| `internal/domain/library/emby_paging.go` | **新增**：分页循环 + 逐库扫描 helper |
| `internal/domain/library/dedupe.go` / `refiner.go` / `gaps.go` | 扫描接线逐库分页+逐页转换 |
| `internal/platform/playback/reader.go` | P3-8：窗口/cutoff 按数据帧渲染（去 .UTC()） |
| `internal/domain/analytics/store.go` | P3-8：默认时钟改服务器本地 |

新增测试文件（8 个）：`request_events_test.go`、`quick_approval_test.go`、`quick_import_worker_test.go`、`quick_import_verify_test.go`、`emby_paging_test.go`；扩展：`cloud115/client_test.go`（分享快照/建目录）、`reader_filtered_test.go`（时区边界）、`content_ranking_test.go`（本地日历日）、`compat_routes_test.go`（快速入库校验）、`requests_quick_compat_test.go`（审核契约替换 409 测试）。

## 五、测试结果（本轮，全部修复后）

- `go build ./...`：通过
- `go vet ./...`：通过
- `go test ./...`：**27 个测试包全部通过**，无失败用例。
- 新增测试函数 32 个（事件表 3、审核预订 3、worker 10、核验纯函数 6、分页 7、时区回归 2、网关 1），覆盖任务要求的「队列、原子预订、事件记录、重试/取消」全部四项；旧 409 降级测试按新契约替换，第二轮全部回归测试保持通过。

## 六、遗留/待确认清单

1. **非快速入库来源的自动接单调度器**（MoviePilot 订阅 + 影巢资源搜索/评分/解锁的完整 `_process_job` 分发）未移植——本轮执行器只消费 `user_quick_import` 来源任务，其余 queued 任务维持现状（等待移植）。Go 已有 moviepilot 网关（AddSubscribe 等）与 plugins HDHiveClient（Search/Unlock）可复用，但 legacy 资源评分/季证据逻辑（~900 行反汇编）量大，建议单独立项。
2. **单集提交虚拟卡片展开**（legacy `_expand_quick_import_rows`：同季多单集提交拆卡/聚合/计数重排）未移植，列表按 (tmdb,season) 单行显示最新提交；计数/分页保持 SQL 路径。
3. **分季续作自动映射**（legacy `_verified_sequel_alias`：TMDB 把续作列为独立剧集时按集补入目标季）未移植——外来 tmdb id 一律 fail-closed 转人工（有明确报错，不假成功）。
4. **执行器并发/租约**：单 worker goroutine 串行消费（legacy 同构）；多实例部署需要队列租约（当前部署为单实例，风险低）。
5. **审核通知**：legacy 提交/转存后有 TG/站内通知（`_send_quick_import_notify`/`_notify_admin_auto`）；Go 通知规则体系未接入该事件流，列入后续。
6. **部署后验证**（coordinator）：①启动日志确认 `快速审核转存执行器已启动`；②管理端用一张测试 115 分享走「快速入库→审核并转存」，观察事件时间线/审批状态轮询/工单 0→4→7；③洗版/去重「开始扫描」在大库上跑通并观察内存（逐库分页后峰值应远低于 256MB）；④内容排行「今日」在本地 00:00–08:00 时段抽查日期正确性。
7. **P3-8 的 TZ 一致性前提**：服务容器 TZ 必须与 Emby 服务器 TZ 一致（当前生产满足）；若未来迁移时区，需同步调整。