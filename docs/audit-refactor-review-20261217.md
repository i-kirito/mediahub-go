# MediaHub-Go 重构后全功能审查报告

> 审查时间：2026-12-17 | 审查范围：侧边栏菜单 21 个页面 + 契约资料对照 | 基线：`go build/vet/test` 全绿（修复后）
> 线上部署 https://mh.example.com 未改动；本报告仅修改 Go 仓库代码/测试，部署由 coordinator 执行。

## 一、基线检查（修复前）

- `go build ./...`：通过
- `go vet ./...`：通过
- `go test ./...`：**1 个既有失败** —— `internal/domain/community.TestManageRequestsCountsFiltersAndLegacyEnrichment`（`counts[overdue]=6, want 2`）。该失败为**时区/时钟语义 bug**，见 P1-1。

## 二、按页面/严重级别的问题清单

### P1-1（已修复）工单大厅 · 逾期统计/筛选与单行标记使用不同"当前时间"
- **现象**：`GET /api/manage/requests` 的 `counts.overdue`、`status_filter=overdue` 列表、以及单行 `overdue` 标记三者判定基准不一致。SQL 用 `datetime('now')`（SQLite 墙钟），单行标记用服务注入时钟 `nowFn`。当服务时钟被固定（测试）或 SQLite 与 Go 时钟不一致时，三者互相矛盾，导致既有测试失败、逾期徽章/筛选数字错误。
- **涉及**：`internal/domain/community/store.go`（ListRequests overdue 子句）、`requests_compat.go`（requestStatusCounts / handleAdminRequestsCompatList / enrichRequestsCompat）、`types.go`（RequestFilter）。
- **根因**：SQL 侧 `datetime('now')` 与服务侧 `s.nowFn()` 双时钟。
- **修复**：`RequestFilter` 新增 `Now time.Time`；`handleAdminRequestsCompatList` 传入 `s.nowFn().UTC()`；`store.go` 与 `requestStatusCounts` 的 overdue 比较改为绑定参数 `formatSQLiteTime(nowRef)`，零值时回退 `time.Now().UTC()`。另支持可选 `sla_limit` 查询参数。
- **测试**：新增 `requests_overdue_clock_test.go`（固定 2030 时钟，验证 counts/filter/单行三者一致）；原 `requests_counts_test.go` 现通过。

### P1-2（已修复）仪表盘/数据洞察 · 媒体库分布每库数量恒为 0
- **现象**：`GET /api/stats/library_details` 对全部 16 个库返回 `count/item_count/ItemCount = 0`；前端 `details.js` 媒体库分布卡片显示"0 项"。
- **涉及**：`internal/web/adapters.go`（EmbyAnalyticsAdapter.GetLibraryCounts）、`internal/gateway/emby/client.go`。
- **根因**：Emby `/Items/Counts` 只返回全站总数；每库数量需逐库 `GET /Items?ParentId={folder}&Recursive=true&Limit=1` 读 `TotalRecordCount`，Go 适配器从未获取，`LibraryInfo.ItemCount` 恒为 0。
- **修复**：`emby.HTTPClient` 新增 `GetLibraryFolderTotal(ctx, folderID)`；适配器在构造 `LibraryInfo` 时逐库解析数量（失败降级为 0，不影响其余字段）。
- **测试**：新增 `internal/web/adapters_library_counts_test.go` + `internal/gateway/emby/client_test.go` 扩展。
- **备注**：overview 有 5 分钟缓存，每库数量随 overview 一起刷新，不增加每请求开销。

### P1-3（已修复）工单大厅 · 「自动接单状态」卡片返回结构与前端契约不符
- **现象**：前端 `requests-admin.js` POST `/api/manage/requests/auto-status` 携带 `{items:[...]}`，期望 `data` 为 `{"media_type:tmdb_id:season": {mp, hdhive, checked_at}}` 映射；Go 处理器忽略 `items`，返回聚合任务计数 `{enabled,queued,running,...}`，导致自动接单状态卡片永不渲染。
- **涉及**：`internal/domain/community/requests_compat.go`（handleAdminAutoStatus）、新增 `auto_status.go`、`interfaces`/`service.go`（AutoStatusProvider + 选项）、`internal/web/auto_status_adapter.go`、`cmd/mediahub/main.go`（接线）。
- **根因**：Go 端把该端点实现成了"自动任务聚合统计"，与 legacy `overlay/request_admin_auto_status_patch.py` 的逐条 MP/影巢可用性契约不符。
- **修复**：按 legacy 契约重写——`normalizeAutoStatusItems`（去重/限 12 条/校验）、`moviePilotStatus`、`hdhiveStatus`（含季/集覆盖正则，RE2 兼容改写）、`AutoStatusProvider` 接口；`AutoStatusAdapter` 桥接 MoviePilot `ListSubscribes` 与 plugins `SearchHDHive`；main.go 通过 `communitySvc.SetAutoStatusProvider` 接线（community 先于 plugins 构造，故用 setter）。
- **测试**：新增 `auto_status_test.go`（验证 legacy 形状、去重、无效项丢弃、空 items 返回空映射）。

### P2（建议/轻微，未改）
- **P2-1** `GET /api/insight/quality` 在 legacy 缓存文件缺失时 `scan_time_str` 为空；前端 `if(d.scan_time_str)` 已容错，非功能 bug。线上实际走 Emby/PlaybackActivity 回退路径且有数据。
- **P2-2** `/api/operations/runtime-capacity` 返回 404：仅存在于 legacy 路由清单，当前前端未调用，无实际影响。
- **P2-3** `/api/stats/item_detail` 无 `item_id` 时返回 400「无效的 item_id」：属参数校验，正常。

## 三、待确认/需线上验证清单（未实现，风险大）

以下 legacy 路由在前端 `requests-admin.js` 中有活跃调用，但 Go 端缺失。它们依赖 `media_request_events` 表与完整的 115 转存 worker（Go community store 目前无此表/worker），**忠实实现属于较大改动，建议单独立项确认**：

1. `GET /api/manage/requests/{tmdb_id}/{season}/quick-approval-status` —— 审核状态轮询（依赖 `request_quick_approvals` 按 source 查询 + `media_request_events` 提交记录）。
2. `POST /api/manage/requests/{tmdb_id}/{season}/quick-import-approve` —— 人工审核通过并加入 115 转存队列（依赖完整转存 worker + 多季原子预订 + 事件记录）。
3. `GET /api/manage/requests/{tmdb_id}/{season}/events` —— 工单时间线（依赖 `media_request_events` 表）。
4. `POST /api/manage/requests/{tmdb_id}/{season}/auto-retry` / `auto-cancel` —— 自动接单重试/取消（legacy 注册在 `.pyc`-only 的 media_request 模块，源码不可见）。

> 说明：这些是「工单大厅」页的高级操作按钮（审核转存/时间线/重试/停止自动接单）。核心工单列表、筛选、计数、批量操作、影巢链接、AI 审批列表、自动任务列表/设置、auto-status（本次已修）均正常。

## 四、已修复文件清单

| 文件 | 变更 |
|---|---|
| `internal/domain/community/store.go` | overdue 子句改用绑定的参考时间 |
| `internal/domain/community/requests_compat.go` | counts/list 传参考时间；重写 auto-status 处理器；新增 parseSLALimit |
| `internal/domain/community/types.go` | RequestFilter 新增 Now 字段 |
| `internal/domain/community/auto_status.go` | 新增：auto-status legacy 契约纯函数 |
| `internal/domain/community/auto_status_test.go` | 新增：auto-status 形状测试 |
| `internal/domain/community/requests_overdue_clock_test.go` | 新增：逾期时钟一致性测试 |
| `internal/domain/community/service.go` | 新增 autoStatus 字段 + WithAutoStatusProvider/SetAutoStatusProvider |
| `internal/web/adapters.go` | GetLibraryCounts 逐库解析数量 |
| `internal/web/auto_status_adapter.go` | 新增：MoviePilot/HDHive → AutoStatusProvider 桥接 |
| `internal/web/adapters_library_counts_test.go` | 新增：每库数量测试 |
| `internal/gateway/emby/client.go` | 新增 GetLibraryFolderTotal |
| `internal/gateway/emby/client_test.go` | 扩展 folder total 测试 |
| `cmd/mediahub/main.go` | 接线 auto-status provider |

## 五、测试结果（修复后）

- `go build ./...`：通过
- `go vet ./...`：通过
- `go test ./...`：**全部通过**（含原失败用例 `TestManageRequestsCountsFiltersAndLegacyEnrichment` 及新增 4 个测试文件）。

## 六、线上验证建议（部署后）

1. 仪表盘/数据洞察 → 媒体库分布卡片应显示各库真实数量（非 0）。
2. 工单大厅 → 「自动接单状态」卡片应显示 MP/影巢逐条状态；逾期徽章与 `status_filter=overdue` 数量一致。
3. 回归：工单列表/筛选/计数、仪表盘 widgets、内容排行、播放历史、缺失/去重/洗版、用户管理、消息中心、风险管控、客户端管控、追剧日历、机器人、任务中心、运行事件、系统设置、关于、插件中心均已在只读模式下核对路由与返回结构正常。