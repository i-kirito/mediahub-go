# MediaHub-Go 重构审查报告 · 第四轮（2026-12-17）

> 范围：mediahub-go 从 Emby 切换到 FBZ（EMBY_HOST=:18780、EP_EMBY_LINK_BASE=https://fbz.example.net、FBZ API Key）后首页/媒体库不兼容问题（item 113）：①「全站最近播放」点击跳转不到条目 + 占位海报 + 「未知用户」；②「我的媒体库」顺序为 FBZ 默认拼音序而非主人配置序；③相关条目详情跳转 URL 在 FBZ 下失效。
> 基线：`go build` / `go vet` / `go test` 全绿（27 个测试包全部通过）。前三轮未提交改动全部保留。
> 线上部署未改动；NAS 仅做只读核对（未改任何 NAS 文件/容器），部署由 coordinator 执行。
> 方法说明：FBZ 行为以**线上只读实测**为准（FBZ 0.2.25，自报 Emby Server 4.8.10.0 兼容 API；API key 取自 mediahub-go 容器 env，未外泄/未落盘/未打印）；前端契约以 NAS 生产前端（`/volume2/docker/mediahub-go/frontend`）实际加载的 JS 为准；播放数据以旧 Emby `playback_reporting.db` 与 mediahub-go 快照库实测为准。

## 〇、结论速览

| 问题 | 根因（实测） | 修复 |
|---|---|---|
| 最近播放卡片点击「跳转不到条目」 | 前端 `EmbyLinks` 拼 `{base}/web/index.html#!/item?id=`（Emby 4.x hash 路由）；FBZ 是 history 模式 SPA（`/movie/:id`、`/tv/:id`、`/library/:id`…），`/web/index.html` 命中 SPA catch-all「未找到页面」 | Go 侧新增 FBZ 感知链接构造器（社区/通知/仪表盘 ItemUrl）；前端 `emby-links.js` 需配套补丁（见 §四，前端不在本仓库） |
| 海报占位图 | 播放行 ItemId 是**旧 Emby 数字 ID**（如 2188663），FBZ 全是 UUID → `/Items?Ids=` 查不到 | 旧 ID → FBZ 条目按标题搜索映射（剧集→系列），top60 实测命中率 58/60 条目、97.2% 播放量；未映射安全降级（不出死链） |
| 「未知用户」 | 播放行 UserId 是**旧 Emby 32 位 hex**，与 FBZ UUID 用户目录对不上（UserName 列全 NULL、UserList 表空） | FBZ `/Users` 目录 + 旧 Emby `users.db`（IdString→Name）桥接；实测 29/30 播放用户可解析 |
| 媒体库顺序不对 | `/Library/VirtualFolders` 返回 FBZ 默认拼音序；正确顺序在 `Configuration.OrderedViews`（35/35 用户一致）/`/Users/{id}/Views` | 新增 `GetOrderedVirtualFolders`：按 OrderedViews 重排，无配置回退（音乐最后）；仪表盘/库选择器/机器人库选择器全部接入 |

**附带重要发现（需主人决策）**：切换到 FBZ 后**新播放不再写入 mediahub 读取的播放库**——旧 Emby `playback_reporting.db` 最后一条记录是 2026-12-17 10:23（早于 FBZ 切换 ~17:54），且 FBZ 无任何播放历史 API（实测 `/api/admin/*` 无 playback/history 端点，`/api/admin/playback` 返回 `[]`）。「最近播放/内容排行/观看历史」的数据会停留在切换前并逐渐过期，需要后续立项接入 FBZ 播放数据源（见 §六.1）。

## 一、【A】条目跳转与海报

### 1.1 根因（线上实测证据）

1. **播放数据源仍是旧 Emby 的库**。mediahub-go 容器 `EP_PLAYBACK_DB_SOURCE=/emby-data/playback_reporting.db`（挂载 `/volume2/docker/emby/data:ro`，即旧 Emby 数据目录）。实测该库 `PlaybackActivity` 10,044 行（2026-05-10 → 2026-12-17 10:23）：
   - `ItemId` 全部为旧 Emby **数字 ID**（抽样最近 300 行：300/300 数字，0 个 UUID）；
   - `UserId` 全部为旧 Emby **32 位 hex**（30 个 distinct，0 个 UUID 形态；与 FBZ 35 个 UUID 用户去横线后比对：0 匹配——FBZ 用户是重新生成的 UUID，不是旧 ID 重排版）；
   - `UserName` 全 NULL、`UserList` 表 0 行 → 读取器回退到原始 ID。
2. **FBZ 全 UUID**：`/Users/Query` 35 用户（Id 为 `d0b7859e-f964-4022-8a35-04934a98c91c` 形态 UUID）；条目 Id 同为 UUID；`/Items?Ids=2188663` 在 FBZ 查不到 → 海报解析为空 → 占位图；跳转用旧数字 ID → FBZ 404/未找到。
3. **跳转 URL 格式错误**：FBZ Web 是 history 模式 SPA（实测其路由表：`movie/:id`、`tv/:id`、`tv/:id/season/:seasonId`、`library/:id`、`library`、`album/:id`、`book/:id`、`gallery`、`person/:id`、`collection/:id`、`playlists/:id`、`music/:id`、`/user/login`…，catch-all `/:pathMatch(.*)*` → 「未找到页面」）。前端 `static/js/emby-links.js` 的 `build()` 固定拼 `base + '/web/index.html#!/' + route + '?' + params`，FBZ 对任意路径都返回同一 index.html（SPA fallback），pathname `/web/index.html` 不匹配任何路由 → 落在「未找到页面」。这就是「跳转不到条目」。
   - 实测 FBZ 详情页**类型自适应**：movie-detail 加载非 movie 条目时会 `replace(pe(itemType, id, parentId))` 跳到对应路由；FBZ 自家列表对 Episode 也是链 `/movie/{episodeId}` 靠重定向兜底。因此 FBZ 下「统一 `/movie/{id}`」对所有类型可用（多一次重定向），而 `/tv/{id}`、`/library/{id}` 为精确路由。
4. **Go 侧自建链接同样是 Emby 格式**：`EmbyCommunityAdapter`（社区/求片库链接）与 `notify.buildEmbyItemLink`（TG/企微「跳转详情」按钮）都硬编码 `/web/index.html#!/item?id=`。

### 1.2 修复

**（a）FBZ 感知链接构造器**（新增 `internal/gateway/emby/links.go`）
- `EmbyLinkStyle`（`emby`/`fbz`/`auto`）+ `NormalizeEmbyLinkStyle` + `ResolveEmbyLinkStyle(configured, serverName, productName)`：显式配置优先；否则按 `/System/Info` 的 ServerName/ProductName 含 "fbz" 判定（FBZ 实测 `ServerName:"FBZ"`、`ProductName:"Emby Server"`）。
- `BuildItemURL(style, base, itemID, itemType)`：
  - emby：`{base}/web/index.html#!/item?id={id}`（保持旧行为）；
  - fbz：Series/Season/Episode → `{base}/tv/{id}`；MusicAlbum/Audio → `{base}/album/{id}`；Book/AudioBook → `{base}/book/{id}`；其余（含 Movie/Video/Trailer/MusicVideo/未知）→ `{base}/movie/{id}`。
- `BuildLibraryURL`：emby `{base}/web/index.html#!/videos?parentId={id}`；fbz `{base}/library/{id}`。
- 接入点：
  - `EmbyCommunityAdapter` 两处 `EmbyURL` 改用 `BuildItemURL`（带条目类型），并新增 `SetLinkStyle`；main.go 同时把社区适配器的链接基址从恒空的 `cfg.EmbyPublicURL` 改为解析后的 `mediaLinkBase`（**附带修复**：生产环境 `emby_public_url` 未配置，社区库链接此前一直是空串）。
  - `notify`：`Config.EmbyLinkStyle` + `buildEmbyItemLink` 改为风格感知（`internal/domain/notify/media_enrich.go`、`service.go`），剧集批次/新片通知的「跳转详情」按钮在 FBZ 下生成 `/tv/{seriesId}` 或 `/movie/{id}`。
  - analytics：新增可选接口 `ItemLinkBuilder`（`WithItemLinkBuilder` 注入 `web.ItemURLBuilder`），`/api/stats/recent` 每行新增 **`ItemUrl`**（已构造好的 FBZ/Emby 绝对 URL；未映射行为空串），`/api/stats/live` 会话新增 **`ItemUrl`**。前端可直接使用（见 §四）。
  - 模板全局新增 **`emby_link_style`**（`internal/web/templates.go`），`/api/system/status` 增加 `emby_link_style` 字段（`internal/web/router.go`）。
- 风格解析在 main.go 启动时完成一次（`/System/Info`，5s 超时）；**检测失败时的兜底**：`EP_EMBY_LINK_BASE` 主机名含 "fbz" 即判 FBZ（避免容器启动顺序导致 FBZ 未就绪时误判为 Emby）。可用 `EP_EMBY_LINK_STYLE=fbz|emby` 显式固定（新增配置项，见 §五）。

**（b）旧 ID → FBZ 条目映射（名称搜索）+ 安全降级**
- 新增可选接口 `analytics.LegacyItemResolver`（`internal/domain/analytics/types.go`）；`EmbyAnalyticsAdapter` 实现（`internal/web/adapters.go`）：
  - 标题提取：旧 ItemName 形如 `黑袍纠察队 - s05e07 - 第 7 集`、`黑袍纠察队 - S5, Ep6 - 第 6 集`、`大主宰 - s01e36 - 山巅之战`（旧 webhook 写入的显示名），正则切出 S/E 标记前的主标题；无标记则用全名。
  - 搜索：FBZ `/Items?SearchTerm={title}&IncludeItemTypes=…&Limit=8`（Episode→Series、Movie→Movie、其他→Movie+Series）；**精确匹配优先**（大小写/空白/分隔符归一后相等），其次**包含匹配**（双向、被包含方≥2 字符、取长度最接近者）。
  - **防误配**：FBZ 搜索是模糊的，实测垃圾标题「绝不存在的条目xyz」也能返回无关条目——因此**拒绝「取第一个结果」的兜底**，所有候选必须与标题有实质子串关系，否则判未映射（实测修复前会把垃圾标题配到随机影片）。
  - 回退梯度：全名 → `_` 前缀 → ` - ` 前缀 → 前 3 个词 → 首词（覆盖 `MDC-0067-001 就想做你的情人…` 这类 FBZ 只存编号的条目；相似度守卫防误配）。
  - 剧集映射到**系列**（FBZ 剧集的跳转目标与海报都是系列页/系列海报），并回填 `SeriesId/SeriesName`。
  - 缓存：旧 ID → 解析结果 30 分钟、标题 → 命中 30 分钟/未命中 10 分钟；**传输错误不缓存**（FBZ 瞬时故障不毒化缓存）。
- `handleRecentActivity` 重写（`internal/domain/analytics/dashboard_extra.go`）：非 UUID 行送解析器；映射成功 → `ItemId/PosterItemID/SeriesId/ItemUrl` 全部用解析出的 FBZ UUID（海报仍走既有 `ResolveRecentPosters` 批量接口，键一致）；**未映射 → 保留原 ID 但 `ItemUrl` 为空**（前端不渲染死链，卡片仍显示名称/用户/占位图）。`ItemType` 保留行原始类型，`ItemUrl` 用解析后的类型构造。
- 新增 `isCurrentServerItemID`（dashed UUID 判定）：UUID 行直通解析器之外，避免无谓搜索。
- **实测命中率**（线上 FBZ，top60 播放量条目）：**58/60 条目、973/1001 播放（97.2%）**；未中的 2 条（「乘风破浪的姐姐」「最后的吸血鬼」）经搜索确认 FBZ 中确实不存在。早期 top40 抽样 38/40。

**（c）海报代理在 FBZ 下取图**
- `/api/proxy/image/{id}/primary` 走 `EMBY_HOST`（现指向 FBZ:18780）+ `X-Emby-Token`；实测 `HEAD /Items/{uuid}/Images/Primary?maxWidth=600&quality=85` → **200 image/jpeg**（FBZ 图片接口可用）；`safeEmbyIDRe` 本就允许 UUID。`ResolveRecentPosters` 对 FBZ UUID 正常返回 `{PosterItemID, ImageTag}`（实测 `524915.u1.04a91fe17cd6948d`）。
- 最近播放卡片的海报 ID 与跳转 ID 现在同源（都来自解析/现有解析链），不再出现「海报查不到但链接有 ID」的错位。

## 二、【B】用户名解析

### 2.1 根因
`resolveUserDisplayName` 依赖 `embyUserDirectory`（FBZ `/Users` → UUID→Name）。旧播放行的 32-hex UserId 不在其中 → 回退「未知用户」。截图中的「未知用户」即此因（并非 FBZ 目录本身失效——FBZ `/Users` 35 用户实测可解析）。

### 2.2 修复
- 新增 `LegacyEmbyUserDirectory`（`internal/web/legacy_user_directory.go`）：只读解析旧 Emby `users.db` 的 `LocalUsersv2.data`（JSON：`IdString`→32 位 hex、`Name`），10 分钟缓存，任何异常（文件缺失/不可读/损坏）一律降级为空 map，绝不阻塞。
- 路径解析 `ResolveLegacyEmbyUsersDBPath(explicit, playbackSource)`：显式 `EP_LEGACY_EMBY_USERS_DB` 优先；否则自动取 `EP_PLAYBACK_DB_SOURCE` 同目录下的 `users.db`（生产即 `/emby-data/users.db`，容器已只读挂载，无需新增挂载/凭据）；都无则禁用。
- `EmbyAnalyticsAdapter.GetUsers` 合并两个来源（FBZ UUID 用户 + 旧 users.db 用户，按 ID 去重）→ `embyUserDirectory`、`GetTopUsers`、`GetRecentHistory`、用户详情等**所有**用户名解析面同时受益。
- 实测（线上真实数据）：30 个播放 UserId 中 **29 个可解析**（唯一未解析的 `04cf84e2…` 为已删除的旧用户，属预期）；35 个旧用户名与 FBZ 35 用户全部同名（FBZ 由旧 Emby 导入）。
- 只读 WAL 验证：模拟「Emby 持写连接 + mediahub 只读打开」场景，modernc sqlite `mode=ro` 读取 WAL 库成功（生产 users.db 带 -wal/-shm，行为一致）。
- **不打印任何凭据**：users.db 只取 IdString/Name 两个字段；验证过程中从未导出 Password 字段。

## 三、【C】媒体库顺序

### 3.1 根因
`EmbyAnalyticsAdapter.GetLibraryCounts` 直接用 `/Library/VirtualFolders` 的返回顺序。实测该接口返回 FBZ 默认拼音序：`Cospuri、动漫、动画电影、华语电影、合集、国产剧、国漫、外语电影、小姐姐、少儿、日韩剧、欧美剧、综艺节目、里番、音乐、麻豆` —— 与主人反馈的「现在按 FBZ 默认顺序显示」完全一致。正确顺序存于用户配置：`/Users/Query` 每个用户的 `Configuration.OrderedViews`（35/35 用户一致，16 个库 ID），`/Users/{id}/Views` 亦按此序返回（另含一个合成 boxsets 视图，未采用）。

### 3.2 修复
- `emby.User` 新增 `Configuration.OrderedViews`（`internal/gateway/emby/types.go`；`SystemInfo` 补 `ProductName` 供风格检测）。
- `emby.HTTPClient.GetOrderedVirtualFolders`（`internal/gateway/emby/client.go`）：`/Library/VirtualFolders` + 首个非空 `OrderedViews`（`/Users`，10 分钟缓存，空结果也缓存避免重复拉 /Users，错误不缓存重试）→ `OrderVirtualFolders` 纯函数重排：
  - 在 OrderedViews 中的库按配置序在前；不在其中的库按服务器序补后；
  - **音乐库（CollectionType=music）始终排最后**（配置序中未含音乐时兜底；主人真实配置中音乐本就最后，两者不冲突）；
  - 无 OrderedViews 配置时回退服务器序 + 音乐最后（兼容回退）。
- 接入点（全部用户可见库列表）：
  - 仪表盘「我的媒体库」：`/api/stats/libraries` 与 `/api/dashboard/init` 的 libraries（都流经 `GetLibraryCounts` → 已改用有序接口）；
  - 库选择器：`EmbyLibraryAdapter.GetVirtualFolders`（缺集/去重/洗版等库域选择器）、main.go 机器人库选择器闭包（`/api/bot/*-notify/libraries`）；
  - 内部扫描（去重/洗版/缺集分页）仍用无序接口（顺序无关，避免无谓 /Users 调用）。
- **实测**（线上 FBZ）：`GetOrderedVirtualFolders` 返回 `国产剧 欧美剧 日韩剧 外语电影 华语电影 动画电影 国漫 动漫 少儿 综艺节目 里番 小姐姐 麻豆 Cospuri 合集 音乐` —— 与主人要求的顺序逐字一致；原始接口顺序为拼音序（对照组）。

## 四、前端（NAS）所需配套改动 —— 必须由 coordinator 应用

前端模板/JS 不在本仓库（生产挂载 `/volume2/docker/mediahub-go/frontend`），且本轮按约束未改 NAS 文件。**Go 侧已把能服务端决定的都决定了**（ItemUrl/顺序/用户名/海报/社区与通知链接），但首页卡片的点击跳转由前端 `emby-links.js` 统一构造，需要以下最小补丁（单文件、覆盖全部跳转面：最近播放/最近入库/正在播放/我的媒体库/缺集/求片链接）：

**`static/js/emby-links.js`**（在 `let base = '', serverId = '';` 后加 `let linkStyle = 'emby';`，并改 `configure`/`build`）：

```js
function configure(value, id, style) {
    base = normalizeBase(value);
    serverId = text(id);
    linkStyle = text(style) === 'fbz' ? 'fbz' : 'emby';
}
function build(route, key, id, sid) {
    if (!base || !text(id)) return '#';
    // FBZ 模式：history 路由。库页面在 /library/:id；条目页面类型自适应
    // （/movie/:id 会把 series/episode 重定向到 /tv/:id 等），统一走 /movie/ 即可。
    const isFbz = linkStyle === 'fbz' || /fbz/i.test(base);
    if (isFbz) {
        if (route === 'videos') return base + '/library/' + encodeURIComponent(text(id));
        return base + '/movie/' + encodeURIComponent(text(id));
    }
    const params = new URLSearchParams({[key]: text(id)});
    const resolvedServer = text(sid) || serverId;
    if (resolvedServer) params.set('serverId', resolvedServer);
    return base + '/web/index.html#!/' + route + '?' + params.toString();
}
```

**可选增强（精确链接，非必需）**：`/api/stats/recent` 与 `/api/stats/live` 现在返回 `ItemUrl`（后端已按类型构造 `/tv/`、`/movie/`、`/library/` 精确路由）。`widgets.js` 的 `buildRecentHtml` 可改为 `const jumpUrl = item.ItemUrl || EmbyLinks.item(itemId);` 并用它渲染 onclick，省去 FBZ 详情页的一次类型重定向。

**可选显式化**：`templates/layout.html:136` 的 `EmbyLinks.configure(...)` 追加第三参 `{{ emby_link_style() | tojson }}`（Go 已提供该全局）。不打补丁时 `linkStyle` 缺省为 emby，但上面的主机名启发式（`/fbz/i.test(base)`）在 `EP_EMBY_LINK_BASE=https://fbz.example.net` 下也能正确判定 FBZ——即**只改 emby-links.js 一个文件即可生效**。

## 五、修复文件清单（本轮）

| 文件 | 变更 |
|---|---|
| `internal/gateway/emby/links.go` | **新增**：EmbyLinkStyle/ResolveEmbyLinkStyle/BuildItemURL/BuildLibraryURL |
| `internal/gateway/emby/types.go` | `User.Configuration.OrderedViews`；`SystemInfo.ProductName` |
| `internal/gateway/emby/client.go` | `GetOrderedVirtualFolders` + `OrderVirtualFolders` + 用户视图序缓存 |
| `internal/web/emby_links.go` | **新增**：风格别名 + `ItemURLBuilder`（注入 analytics） |
| `internal/web/legacy_user_directory.go` | **新增**：旧 Emby users.db 用户名桥接（只读、降级） |
| `internal/web/adapters.go` | 有序库接入（仪表盘/库适配器）；`GetUsers` 合并旧用户目录；`ResolveLegacyItems`（标题提取/搜索/相似度守卫/回退梯度/缓存）；社区适配器风格化链接；Multi 适配器委托 |
| `internal/web/templates.go` | `EmbyLinkStyle` 选项 + `emby_link_style` 全局 + `EmbyLinkStyleValue` |
| `internal/web/router.go` | status 增加 `emby_link_style` |
| `internal/domain/analytics/types.go` | `LegacyItemRow/Resolution/Resolver`、`ItemLinkBuilder`、`LegacyLiveSession.ItemUrl` |
| `internal/domain/analytics/dashboard_extra.go` | `LegacyRecentActivityItem` 增 `SeriesId/SeriesName/ItemUrl`；`handleRecentActivity` 重写（旧 ID 映射+安全降级）；`isCurrentServerItemID` |
| `internal/domain/analytics/service.go` | `WithItemLinkBuilder`；`handleLiveSessions` 附 `ItemUrl` |
| `internal/domain/notify/service.go` / `media_enrich.go` | 通知链接风格化（FBZ `/tv/`、`/movie/`） |
| `internal/platform/config/config.go` | `EP_EMBY_LINK_STYLE`、`EP_LEGACY_EMBY_USERS_DB` |
| `cmd/mediahub/main.go` | 链接风格解析（含主机名兜底）+ 旧用户目录 + analytics 链接器 + 模板风格 + 社区/机器人库有序化 + 通知风格；社区链接基址修复 |

新增测试文件 8 个、测试函数 27 个：`links_test.go`(5)、`client_ordered_test.go`(3)、`legacy_user_directory_test.go`(3)、`legacy_item_resolver_test.go`(7)、`templates_link_style_test.go`(3)、`recent_legacy_items_test.go`(3)、`links_style_test.go`(2)、`fbz_link_test.go`(1)。

## 六、测试结果与线上只读验证

### 6.1 本地测试（全部修复后）
- `go build ./...`：通过
- `go vet ./...`：通过
- `go test ./...`：**27 个测试包全部通过**，无失败用例（前三轮回归全部保持）。
- 新增 27 个测试函数覆盖：URL 构造（双风格×类型矩阵）、OrderedViews 重排/回退/缓存、users.db 解析/降级/路径解析、旧 ID 映射（剧集→系列/电影/未映射/精确匹配优先/回退梯度/缓存/误配拒绝）、recent 端点端到端（映射/降级/ItemUrl/用户名）、live ItemUrl、通知按钮双风格、模板全局、配置项。

### 6.2 线上 FBZ 只读实测（未改 NAS 文件/容器；key 未打印）
| 验证项 | 结果 |
|---|---|
| `/System/Info` | ✅ FBZ 自报 `ServerName:"FBZ"`、`ProductName:"Emby Server"`、4.8.10.0 → 风格检测可判 FBZ |
| `/Users/Query` | ✅ 35 用户全 UUID；`Configuration.OrderedViews` 35/35 一致（16 库） |
| `/Users/{id}/Views` | ✅ 按 OrderedViews 返回（含 1 个合成 boxsets 视图） |
| `/Library/VirtualFolders` | ⚠️ 返回拼音默认序（问题根因），`GetOrderedVirtualFolders` 修复后实测 = 主人要求顺序 |
| 旧播放库 | ⚠️ ItemId 全数字、UserId 全 32-hex、UserName 全 NULL（问题根因）；最后记录 2026-12-17 10:23（早于 FBZ 切换） |
| 旧 ID 映射（top60） | ✅ 58/60 条目、973/1001 播放（97.2%）；未中 2 条 FBZ 确无此条目；垃圾标题正确判未映射 |
| 旧用户名桥接 | ✅ 29/30 播放 UserId 解析（1 个已删除用户） |
| 图片接口 | ✅ `/Items/{uuid}/Images/Primary` → 200 image/jpeg；`ResolveRecentPosters` 返回海报+tag |
| FBZ 播放历史 API | ❌ 不存在（`/api/admin/playback`=`[]`，无 history 端点）→ 见 §六.3 |
| FBZ 路由表 | ✅ 从生产 SPA bundle 实测：`movie/:id`、`tv/:id`、`library/:id` 等 history 路由 + catch-all；详情页类型自适应重定向 |

### 6.3 重要发现：切换后播放数据断流（需后续立项）
旧 Emby `playback_reporting.db` 自 2026-12-17 10:23 后无新行（FBZ 切换 ~17:54 之后零写入），而 FBZ 不提供播放历史 API。本轮的映射/降级保证了**存量**数据的正确展示，但「最近播放/内容排行/观看历史」将逐渐停留在切换前。建议后续立项：①FBZ 播放数据接入（FBZ 自有 postgres 或 FBZ 兼容 webhook → 新快照源）；②或恢复一条播放上报通道。此项超出本轮「只读验证、不部署」范围，未实施。

## 七、部署后验证项（coordinator）

1. **启动日志**：确认 `media-server link style resolved style=fbz`（若 FBZ 启动晚于 mediahub，主机名兜底也会判 fbz；建议在 compose 显式加 `EP_EMBY_LINK_STYLE=fbz` 消除检测依赖）。
2. **首页「我的媒体库」**：顺序 = 国产剧→欧美剧→日韩剧→外语电影→华语电影→动画电影→国漫→动漫→少儿→综艺节目→里番→小姐姐→麻豆→Cospuri→合集→音乐（音乐最后）。
3. **首页「全站最近播放」**（需先应用 §四 前端补丁）：海报为真实封面（非占位图）、用户名为真实名字（非「未知用户」）、点击卡片落到 FBZ 条目页（系列→`/tv/…`，电影→`/movie/…`）。
4. **最近入库/正在播放**卡片跳转与海报。
5. **通知**：TG/企微「跳转详情」按钮 URL 为 FBZ 路由（`/tv/` 或 `/movie/`）。
6. **社区/求片库链接**（此前生产为空串）：现在应为 FBZ 路由。
7. **库选择器**（缺集/去重/洗版/机器人通知库）顺序与仪表盘一致。
8. **未映射的少数旧条目**：卡片不可点（无死链/404），名称与用户名正常显示。
9. **`/api/system/status`**：`emby_link_style` 字段 = `fbz`。
10. **回归**：内容排行/观看历史/用户管理/工单大厅等前三轮修复面抽查无回归。

## 八、遗留/建议清单

1. **播放数据源断流**（§6.3）：最高优先级后续项——FBZ 播放历史接入，否则最近播放/排行/历史逐渐过期。
2. **观看历史页**（`/api/history/list`）的 ItemId 仍为旧 ID（未做映射；该页跳转/海报同样受影响）。同一 `LegacyItemResolver` 可直接复用，建议下一轮接入。
3. **前端 `emby-links.js` 补丁**（§四）需 coordinator 在 NAS 应用；应用前首页卡片跳转仍指向「未找到页面」（Go 侧已尽力：ItemUrl/顺序/用户名/海报/社区与通知链接均已修复）。
4. **编号+标题类条目**（如 `MDC-0067-001 …`）：FBZ 只存编号时靠「首词回退」匹配；若仍漏配可考虑编号前缀精确匹配。
5. **`fbz_home_layout.physicalLibraryOrder`**：本轮采用 API 可达的等价来源 `Configuration.OrderedViews`（35/35 用户一致、与主人要求顺序逐字一致）；若 FBZ 后续提供独立 home-layout 端点，可平滑替换数据源（`GetOrderedVirtualFolders` 单点切换）。
6. **多实例部署**：解析/视图序缓存为进程内缓存，单实例部署（当前）无一致性问题。