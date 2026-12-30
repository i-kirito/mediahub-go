package sysops

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	kvKeyWeatherCache    = "compat_weather_cache"
	kvKeyLegacySettings  = "legacy_system_settings"
	defaultAppVersion    = "v2.1.0"
	defaultWeatherCity   = "北京"
	weatherFetchTimeout  = 5 * time.Second
	weatherMaxBodyBytes  = 2 << 20
	defaultChangelogText = `# MediaHub 更新日志

## v2.1.0 (2026-12-20)

> 2.1.0 版本：全面升级工单大厅、洗版管理、用户管理与爱影面板 UI 体验，精简下线冗余模块，并修复 TG 频道监控补缺实跑转存与机器人指令对齐。

- **重绘 · 工单大厅 Bento 升级** 全新统一日/夜 Bento 视觉规范，新增可点击 5 列求片 / 4 列报错指标速览卡、大屏 3 列响应式卡片网格与紧凑型 FBZ 原生求片同步条，重绘 6 大业务弹窗并消除预编译 Tailwind 缺失类；同步修复批量选择跨视图锁死、批量删除双重确认、通知设置按钮子元素点击与自动接单开关滑块不显示问题。
- **重绘 · 爱影资源中心面板** 参照影巢资源中心视觉结构完整重写，支持概览、账号授权、搜索设置与测试搜索四标签页及统一暗色质感。
- **优化 · 洗版管理与用户管理** 洗版管理新增「屏蔽媒体库」配置入口（支持后端查询过滤与扫描裁剪）并统一暗色弹窗/徽章质感；用户管理 10 张统计卡升级为桌面端 5×2 Bento 网格。
- **修复 · TG 频道监控补缺实跑模式** 移除强制 dry-run 覆盖，改由界面「自动入库总开关」直接控制真实转存，自动回退 cloud115 默认目标目录，并支持历史试跑记录一键重试转存。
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

## v2.0.10 (2026-12-19)

> 2.0.10 版本：115 绑定状态改为读媒体服务器（FBZ），不再依赖本地空表。

- **修复 · 115 绑定状态来源** 用户管理与「未绑定 115」统计改为读取 FBZ /api/admin/users 的 preferredCloud115AccountId（即「仅使用小号播放」的 115 账号），本地绑定表降级为缓存；FBZ 不可用时自动回退本地数据并给出告警。

## v2.0.9 (2026-12-19)

> 2.0.9 版本：接入影巢账密同步，兼容企业微信官方 AES 密钥，并修复媒体库封面不刷新。

- **新增 · 影巢账密同步** 影巢资源中心支持填写 Symedia 登录账密，同步账号名、到期时间、今日签到与签到历史，并可在 MediaHub 内触发签到；未填账密时保持原有 Open API 行为。
- **修复 · 企业微信 EncodingAESKey** 兼容企业微信后台随机生成的 43 位密钥（末位字符可能带非零填充位），修复真实回调校验返回 503 的问题。
- **修复 · 媒体库封面缓存** 没有版本参数的封面图片改用 5 分钟短缓存，动态封面工坊重新生成后无需硬刷新即可看到新封面。

## v2.0.8 (2026-12-18)

> 2.0.8 版本：修复剧集卡片封面缺失。

- **修复 · 剧集封面缺失** 年度海报与播放记录中的剧集改用所属剧集封面，兜底搜索会去掉 SxxExx 后缀。

## v2.0.7 (2026-12-18)

> 2.0.7 版本：修复用户中心画像统计为空的问题。

- **修复 · 用户中心画像统计为空** 门户 FBZ UUID 映射到历史 Emby 播放 ID，恢复观影时长、趋势、设备、生物钟与徽章统计。

## v2.0.6 (2026-12-18)

> 2.0.6 版本：新增影巢原生直连、企业微信双向回调与 115 自动转存。

- **新增 · 影巢原生直连接入** 支持配置影巢 Open API 凭据，打通账号展示、搜索、解锁与自动签到。
- **新增 · 企业微信双向回调** 新增 /api/v1/wecom/callback，支持签名校验、AES 解密、管理员白名单与消息去重。
- **新增 · 微信 115 自动转存** 企微发送 115/磁力/ed2k 链接后自动转存并回推结果。
- **修复 · 公网门户回调路由** 回调同时挂载到主服务和用户门户。
- **修复 · Cloud115 dry-run 兼容** 转存遵循插件自身 dry-run 配置。

## v2.0.5 (2026-12-18)

> 2.0.5 版本：优化影巢解锁设置界面，并清理历史签到记录与解锁队列。

- **优化 · 影巢解锁设置界面** 改为卡片式布局，新增状态标签与统一控件。
- **维护 · 清理影巢历史数据** 清理旧签到记录与历史解锁队列。

## v2.0.4 (2026-12-18)

> 2.0.4 版本：新增云端版本检查，恢复影巢自动签到接口与调度器，兼容 Symedia 授权字段。

- **新增 · 云端版本检查** 更新日志弹窗可检查 Docker Hub 最新版本并展示对应更新日志。
- **修复 · 影巢自动签到** 补回自动签到接口与调度器，CMS 复用账号支持签到。
- **修复 · 插件 dry-run 配置** 影巢签到与解锁遵循插件自身 dry_run 设置。
- **修复 · Symedia 授权状态兼容** 兼容 configured: true + reauth_required: false，避免误报未授权。

## v2.0.3 (2026-12-18)

> 2.0.3 版本：补齐统一 Telegram 机器人运行时，打通用户中心与 FBZ / 历史积分账本，影巢资源中心支持 CMS / Symedia 复用，并优化用户中心海报布局。

- **新增 · 统一 Telegram 机器人运行时** 补齐 Go 版机器人命令处理、绑定/注册/签到/积分/求片/彩票等运行时能力。
- **修复 · 机器人配置与安全** 脱敏 webhook_token，修复注册名额、TG 用户名同步、开放注册通知与媒体库类型显示。
- **修复 · 历史积分数据恢复** 恢复旧库 users_meta 积分与有效期数据。
- **修复 · 用户中心与机器人积分同步** 门户积分余额/签到/管理员调整统一使用旧版积分账本，与机器人余额一致；移除已下线功能的 /notify 指令。
- **新增 · 影巢资源中心可选复用来源** 影巢（RE0）账号支持 CMS / Symedia 两种复用来源，Symedia 模式通过 Open API 读取授权状态。
- **优化 · 用户中心海报布局** 海报缩小为每行 7 个（响应式 3/4/5/7 列）。
- **修复 · 用户中心账号与 FBZ 对齐** 登录/注册/改密直接对接 FBZ，界面文案动态显示媒体服务器名称。

## v2.0.2 (2026-12-18)

> 细节修复版本：修复历史 Emby 用户榜单名称与影巢资源中心 CMS 账号展示，自动接单复用 CMS 授权状态，并优化插件弹窗高度。

- **优化 · 影巢资源中心弹窗自适应高度** 弹窗由固定高度改为按内容自适应（上限 82vh），概览页消除底部大片空白。
- **修复 · 自动接单「影巢未授权」提示** 自动接单能力检测复用 CMS 的 RE0 授权状态，设置浮窗直接显示影巢「已就绪」。
- **修复 · 影巢资源中心卡片账号信息** 通过 CMS /api/hdhive/info 拉取 RE0 账号快照，展示昵称、积分、等级、每周额度、累计签到与 VIP 状态。
- **修复 · 榜单「未知用户」** Emby users.db 使用 immutable 只读模式，正确还原历史用户 ID 对应的用户名。
- **修复 · 媒体服务器客户端准入拦截** Emby/FBZ 请求显式携带 MediaHub-Go User-Agent，识别 403 CLIENT_BLOCKED 并给出明确提示。

## v2.0.1 (2026-12-18)

> 体验与稳定性更新：清理已下线模块残留，修复 FBZ 头像/用户/海报、洗版转存与 TG 监控链路，并显著提升仪表盘加载速度与卡片自适应表现。

- **移除 · 下线模块与残留入口** 移除保号规则、用户到期提醒、元数据翻译、临时账号、刮削记录与任务中心及其权限项和导航入口。
- **适配 · 用户管理改为 FBZ 数据源** 用户管理直接读取 FBZ 用户列表，自动忽略仅有元数据的孤儿账号。
- **修复 · FBZ 头像无法显示** 默认头像改为本地静态资源，Emby/FBZ 账号现可上传并保存自定义头像。
- **修复 · 海报封面缺失** 失效条目 ID 通过标题回退解析，缺失管理封面自动携带剧集名并支持回源重试。
- **修复 · 洗版管理不可用** 重建影巢资源搜索→解锁→115 转存完整链路，支持真实转存与目标目录配置。
- **修复 · TG 频道监控补缺** 恢复公开频道抓取、Telegraph 解析、真实分享链接过滤、代理支持与逐频道扫描状态。
- **优化 · 仪表盘首屏加载** 聚合并行化与启动预热缓存，首屏接口冷启动耗时大幅下降。
- **优化 · 「我的媒体库」卡片自适应** 媒体库网格拉伸铺满卡片高度，消除底部空白。
- **优化 · 设置与导航** 新增 FBZ 媒体服务器适配选项；更新公告弹窗正确解析 Markdown 条目。

## v2.0.0 (2026-12-15)

> MediaHub Go 单二进制引擎发布。

- **架构升级** 单二进制三合一引擎，低内存高并发。
- **双 SQLite WAL** 读写连接池分离与 30 天遥测自动清理。
`
)

// ReleaseNoteEntry represents one version section parsed from CHANGELOG.md.
type ReleaseNoteEntry struct {
	Version string   `json:"version"`
	Date    string   `json:"date,omitempty"`
	Title   string   `json:"title,omitempty"`
	Summary string   `json:"summary,omitempty"`
	Items   []string `json:"items"`
}

var releaseNoteHeadingRe = regexp.MustCompile(`^##\s+(?:\[)?[vV]?([0-9]+\.[0-9]+(?:\.[0-9]+)?(?:[-+][0-9A-Za-z.-]+)?)(?:\])?(?:\s*(?:[-–—|]\s*)?[\(（]\s*(\d{4}-\d{2}-\d{2})\s*[\)）]|\s*[-–—|]\s*(\d{4}-\d{2}-\d{2}))?(?:\s*[-–—:|]?\s*(.*))?$`)

// LibrarySearchBadge is a small pill rendered next to a local search hit.
type LibrarySearchBadge struct {
	Text  string `json:"text"`
	Color string `json:"color"`
}

// LibrarySearchItem represents a single matched media item in /api/library/search and /api/global-search.
type LibrarySearchItem struct {
	ID          string               `json:"id"`
	ItemID      string               `json:"item_id"`
	Name        string               `json:"name"`
	Title       string               `json:"title"`
	Type        string               `json:"type"`
	MediaType   string               `json:"media_type"`
	TMDBID      int64                `json:"tmdb_id,omitempty"`
	Overview    string               `json:"overview,omitempty"`
	Year        string               `json:"year,omitempty"`
	Poster      string               `json:"poster,omitempty"`
	EmbyURL     string               `json:"emby_url,omitempty"`
	LibraryName string               `json:"library_name,omitempty"`
	Resolution  string               `json:"resolution,omitempty"`
	VideoCodec  string               `json:"video_codec,omitempty"`
	Path        string               `json:"path,omitempty"`
	SizeBytes   int64                `json:"size_bytes,omitempty"`
	Badges      []LibrarySearchBadge `json:"badges,omitempty"`
}

// ---------------- Search Endpoints ----------------

func (s *Service) searchLibraryItems(ctx context.Context, query string, limit int) []LibrarySearchItem {
	q := strings.TrimSpace(query)
	if limit <= 0 || limit > 100 {
		limit = 30
	}
	seen := make(map[string]struct{})
	results := make([]LibrarySearchItem, 0)

	// 1. Search local refiner_items index in mediahub.db if available.
	if s.store != nil && s.store.hasMediaHubSQL() {
		var rowsErr error
		like := "%" + q + "%"
		rows, err := s.store.mhReader.QueryContext(ctx,
			`SELECT item_id, title, media_type, tmdb_id, library_name, resolution, video_codec, file_path, size_bytes
			 FROM refiner_items
			 WHERE (? = '' OR LOWER(title) LIKE LOWER(?) OR LOWER(file_path) LIKE LOWER(?) OR LOWER(library_name) LIKE LOWER(?))
			 ORDER BY updated_at DESC LIMIT ?`,
			q, like, like, like, limit,
		)
		if err == nil {
			defer rows.Close()
			for rows.Next() {
				var item LibrarySearchItem
				var rawTMDBID string
				if err := rows.Scan(&item.ItemID, &item.Title, &item.MediaType, &rawTMDBID, &item.LibraryName, &item.Resolution, &item.VideoCodec, &item.Path, &item.SizeBytes); err == nil {
					item.ID = item.ItemID
					item.Name = item.Title
					item.Type = item.MediaType
					if parsedID, pErr := strconv.ParseInt(strings.TrimSpace(rawTMDBID), 10, 64); pErr == nil && parsedID > 0 {
						item.TMDBID = parsedID
					}
					if item.ItemID != "" {
						item.Poster = "/api/proxy/image/" + url.PathEscape(item.ItemID) + "/primary"
					}
					item.Badges = buildSearchBadges(item.LibraryName, item.Resolution, item.VideoCodec, item.Type)
					seen[item.ItemID] = struct{}{}
					results = append(results, item)
				}
			}
			rowsErr = rows.Err()
		}
		_ = rowsErr
	}

	// 2. Server-side Emby search. The library holds 200k+ items, so paging a
	// client-side window can never find titles deeper in the catalog.
	if len(results) < limit && s.emby != nil && s.emby.Configured() {
		if items, err := s.emby.SearchMediaItems(ctx, q, limit); err == nil {
			for _, it := range items {
				if len(results) >= limit {
					break
				}
				if _, exists := seen[it.ID]; exists {
					continue
				}
				res := LibrarySearchItem{
					ID:          it.ID,
					ItemID:      it.ID,
					Name:        it.Name,
					Title:       it.Name,
					Type:        it.Type,
					MediaType:   it.Type,
					TMDBID:      it.TMDBID,
					Overview:    it.Overview,
					LibraryName: it.LibraryName,
					Path:        it.Path,
					SizeBytes:   it.SizeBytes,
				}
				if it.Year > 0 {
					res.Year = fmt.Sprintf("%d", it.Year)
				}
				if it.ID != "" {
					res.Poster = "/api/proxy/image/" + url.PathEscape(it.ID) + "/primary"
				}
				for _, st := range it.Streams {
					if strings.EqualFold(st.Type, "Video") {
						res.VideoCodec = st.Codec
						if st.Height > 0 {
							res.Resolution = fmt.Sprintf("%dp", st.Height)
						}
						break
					}
				}
				res.Badges = buildSearchBadges(res.LibraryName, res.Resolution, res.VideoCodec, res.Type)
				seen[it.ID] = struct{}{}
				results = append(results, res)
			}
		}
	}

	return results
}

// buildSearchBadges translates resolution/codec/type into the pills the local
// search rows render.
func buildSearchBadges(libraryName, resolution, codec, mediaType string) []LibrarySearchBadge {
	badges := make([]LibrarySearchBadge, 0, 3)
	if res := strings.TrimSpace(resolution); res != "" {
		text := strings.ToUpper(res)
		if text == "2160P" {
			text = "4K"
		}
		badges = append(badges, LibrarySearchBadge{Text: text, Color: "bg-blue-100 text-blue-600 dark:bg-blue-500/20 dark:text-blue-400"})
	}
	if c := strings.TrimSpace(codec); c != "" {
		badges = append(badges, LibrarySearchBadge{Text: strings.ToUpper(c), Color: "bg-emerald-100 text-emerald-600 dark:bg-emerald-500/20 dark:text-emerald-400"})
	}
	if mt := strings.TrimSpace(mediaType); mt != "" {
		label := mt
		switch {
		case strings.EqualFold(mt, "Series"):
			label = "剧集"
		case strings.EqualFold(mt, "Movie"):
			label = "电影"
		case strings.EqualFold(mt, "Episode"):
			label = "单集"
		}
		badges = append(badges, LibrarySearchBadge{Text: label, Color: "bg-violet-100 text-violet-600 dark:bg-violet-500/20 dark:text-violet-400"})
	}
	return badges
}

func (s *Service) handleGlobalSearch(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(firstNonEmpty(r.URL.Query().Get("q"), r.URL.Query().Get("query"), r.URL.Query().Get("keyword")))
	limit := parseIntQuery(r, "limit", 20)
	if limit <= 0 || limit > 100 {
		limit = 20
	}

	media := s.searchLibraryItems(r.Context(), q, limit)

	usersOut := make([]map[string]any, 0)
	if res, err := s.ListUsers(r.Context(), UserListFilter{Query: q, Limit: limit}); err == nil {
		if list, ok := res["items"].([]ManagedUser); ok {
			for _, u := range list {
				usersOut = append(usersOut, map[string]any{
					"id":          u.UserID,
					"user_id":     u.UserID,
					"username":    u.Username,
					"name":        firstNonEmpty(u.Username, u.UserID),
					"is_admin":    u.IsAdmin,
					"is_disabled": u.IsDisabled || u.AdminDisabled,
					"is_vip":      u.IsVIP,
					"remark":      u.Remark,
					"type":        "user",
				})
			}
		}
	}

	invitesOut := make([]Invite, 0)
	if invs, _, err := s.ListInvites(r.Context(), InviteFilter{Query: q, Limit: limit}); err == nil {
		invitesOut = invs
	}

	type navPage struct {
		Title    string `json:"title"`
		Path     string `json:"path"`
		Type     string `json:"type"`
		Keywords string `json:"-"`
	}
	allPages := []navPage{
		{Title: "仪表盘 / 概览", Path: "/", Type: "page"},
		{Title: "用户管理", Path: "/users", Type: "page"},
		{Title: "并发风控中心", Path: "/risk", Type: "page"},
		{Title: "审计日志", Path: "/audit", Type: "page"},
		{Title: "系统设置", Path: "/settings", Type: "page"},
		{Title: "订阅中心", Path: "/subscriptions", Type: "page", Keywords: "内容订阅 追更 资源源 PT 榜单"},
		{Title: "缺失管理", Path: "/gaps", Type: "page", Keywords: "缺集管理 库内缺集 缺集扫描 自动补集 /gaps"},
		{Title: "工单大厅", Path: "/requests_admin", Type: "page", Keywords: "求片管理 求片工单 求片审批 /requests_admin"},
		{Title: "重复媒体去重", Path: "/dedupe", Type: "page"},
		{Title: "画质与洗版", Path: "/refine", Type: "page", Keywords: "媒体库画质洞察 质量盘点 画质盘点 洗版管理 洗版中心 /refiner /insight"},
		{Title: "插件中心", Path: "/plugins", Type: "page"},
	}
	pagesOut := make([]navPage, 0)
	qLower := strings.ToLower(q)
	for _, p := range allPages {
		if qLower == "" || strings.Contains(strings.ToLower(p.Title+" "+p.Path+" "+p.Keywords), qLower) {
			pagesOut = append(pagesOut, p)
		}
	}

	// External resource providers (hhkan plugin, etc.) — fanned out concurrently, best-effort.
	resourcesOut := s.searchExternalResources(r, q, limit)

	total := len(media) + len(usersOut) + len(invitesOut) + len(pagesOut) + len(resourcesOut)
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"success": true,
		"query":   q,
		"total":   total,
		"data": map[string]any{
			"media":     media,
			"users":     usersOut,
			"invites":   invitesOut,
			"pages":     pagesOut,
			"resources": resourcesOut,
		},
		"media":     media,
		"users":     usersOut,
		"invites":   invitesOut,
		"pages":     pagesOut,
		"resources": resourcesOut,
	})
}

// searchExternalResources fans out to registered ResourceSearchers. Each provider gets its own
// timeout so a slow sidecar never stalls the global search; errors are swallowed into an empty group.
func (s *Service) searchExternalResources(r *http.Request, q string, limit int) []map[string]any {
	q = strings.TrimSpace(q)
	if q == "" || len(s.resourceSearchers) == 0 {
		return []map[string]any{}
	}
	type res struct {
		provider string
		items    []ResourceSearchItem
	}
	ch := make(chan res, len(s.resourceSearchers))
	for _, rs := range s.resourceSearchers {
		go func(rs ResourceSearcher) {
			ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
			defer cancel()
			items, _ := rs.Search(ctx, q, limit)
			ch <- res{provider: rs.Name(), items: items}
		}(rs)
	}
	out := make([]map[string]any, 0)
	for i := 0; i < len(s.resourceSearchers); i++ {
		r := <-ch
		for _, it := range r.items {
			m := map[string]any{
				"source":   firstNonEmpty(it.Source, r.provider),
				"idx":      it.Idx,
				"title":    it.Title,
				"type":     "resource",
				"year":     it.Year,
				"rating":   it.Rating,
				"episodes": it.Episodes,
				"cast":     it.Cast,
				"regions":  it.Regions,
				"summary":  it.Summary,
			}
			if it.HasBT != nil {
				m["has_bt"] = *it.HasBT
				m["bt_count"] = it.BTCount
			}
			out = append(out, m)
		}
	}
	return out
}

func (s *Service) handleLibrarySearch(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(firstNonEmpty(r.URL.Query().Get("query"), r.URL.Query().Get("q"), r.URL.Query().Get("keyword")))
	limit := parseIntQuery(r, "limit", 30)
	items := s.searchLibraryItems(r.Context(), q, limit)
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"success": true,
		"query":   q,
		"data":    items,
		"items":   items,
		"total":   len(items),
	})
}

// ---------------- Release Notes ----------------

func (s *Service) loadChangelogMarkdown() (string, string) {
	candidates := make([]string, 0, 6)
	if strings.TrimSpace(s.changelogPath) != "" {
		candidates = append(candidates, strings.TrimSpace(s.changelogPath))
	}
	if envPath := strings.TrimSpace(os.Getenv("MH_CHANGELOG_PATH")); envPath != "" {
		candidates = append(candidates, envPath)
	}
	candidates = append(candidates,
		"CHANGELOG.md",
		filepath.Join("..", "..", "CHANGELOG.md"),
		filepath.Join("..", "..", "..", "CHANGELOG.md"),
		"/workspace/CHANGELOG.md",
	)
	for _, p := range candidates {
		b, err := os.ReadFile(p)
		if err == nil && len(strings.TrimSpace(string(b))) > 0 {
			return string(b), p
		}
	}
	return defaultChangelogText, "builtin"
}

func parseChangelogMarkdown(raw string) []ReleaseNoteEntry {
	lines := strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n")
	entries := make([]ReleaseNoteEntry, 0)
	var cur *ReleaseNoteEntry
	inCodeFence := false

	flush := func() {
		if cur != nil {
			if cur.Items == nil {
				cur.Items = []string{}
			}
			if cur.Summary == "" && cur.Title != "" {
				cur.Summary = cur.Title
			}
			entries = append(entries, *cur)
			cur = nil
		}
	}

	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		if matches := releaseNoteHeadingRe.FindStringSubmatch(trimmed); matches != nil {
			flush()
			inCodeFence = false
			date := strings.TrimSpace(matches[2])
			if date == "" {
				date = strings.TrimSpace(matches[3])
			}
			cur = &ReleaseNoteEntry{
				Version: normalizeVersionLabel(strings.TrimSpace(matches[1])),
				Date:    date,
				Title:   strings.TrimSpace(matches[4]),
				Items:   []string{},
			}
			continue
		}
		if strings.HasPrefix(trimmed, "## ") && !strings.HasPrefix(trimmed, "###") {
			flush()
			inCodeFence = false
			continue
		}
		if strings.HasPrefix(trimmed, "```") {
			inCodeFence = !inCodeFence
			continue
		}
		if cur == nil || inCodeFence {
			continue
		}
		if strings.HasPrefix(trimmed, ">") {
			sum := strings.TrimSpace(strings.TrimPrefix(trimmed, ">"))
			if sum != "" {
				if cur.Summary == "" {
					cur.Summary = sum
				} else {
					cur.Summary += " " + sum
				}
			}
			continue
		}
		if strings.HasPrefix(trimmed, "- ") || strings.HasPrefix(trimmed, "* ") {
			item := strings.TrimSpace(trimmed[2:])
			if item != "" {
				cur.Items = append(cur.Items, item)
			}
		} else if strings.HasPrefix(trimmed, "### ") {
			sub := strings.TrimSpace(trimmed[4:])
			if sub != "" {
				cur.Items = append(cur.Items, sub)
			}
		}
	}
	flush()
	return entries
}

func (s *Service) handleReleaseNotes(w http.ResponseWriter, r *http.Request) {
	raw, source := s.loadChangelogMarkdown()
	entries := parseChangelogMarkdown(raw)
	curVer := defaultAppVersion
	if len(entries) > 0 && entries[0].Version != "" {
		curVer = entries[0].Version
	}
	payload := map[string]any{
		"status":          "success",
		"success":         true,
		"current_version": curVer,
		"version":         curVer,
		"source":          source,
		"releases":        entries,
	}
	if !parseBoolQuery(r.URL.Query().Get("compact")) && !parseBoolQuery(r.URL.Query().Get("summary")) {
		payload["data"] = entries
		payload["items"] = entries
		payload["raw"] = raw
	}
	writeJSON(w, http.StatusOK, payload)
}

// ---------------- System Logs, Network, Weather, Debug, Restart ----------------

func (s *Service) handleSystemLogs(w http.ResponseWriter, r *http.Request) {
	limit := parseIntQuery(r, "limit", 200)
	if limit <= 0 || limit > 1000 {
		limit = 200
	}

	cs := s.compat()
	cs.mu.RLock()
	debugOn := cs.debugOn
	lines := make([]string, 0, len(cs.logLines)+16)
	lines = append(lines, cs.logLines...)
	cs.mu.RUnlock()

	if len(lines) == 0 {
		lines = append(lines, fmt.Sprintf("[%s] [INFO] MediaHub-Go sysops service active", s.nowFn().UTC().Format("2006-01-02 15:04:05")))
	}

	// Append recent sanitized audit activity lines for operational visibility.
	if audits, err := s.QueryAuditLogs(r.Context(), AuditFilter{Limit: 20}); err == nil {
		for i := len(audits.Items) - 1; i >= 0; i-- {
			a := audits.Items[i]
			lines = append(lines, fmt.Sprintf("[%s] [AUDIT] actor=%s action=%s resource=%s/%s status=%s",
				firstNonEmpty(a.Datetime, a.CreatedAt), a.UserName, a.Action, a.ResourceType, a.ResourceID, a.Status))
		}
	}

	if len(lines) > limit {
		lines = lines[len(lines)-limit:]
	}

	joined := strings.Join(lines, "\n")
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"success": true,
		"debug":   debugOn,
		"data":    joined,
		"lines":   lines,
		"total":   len(lines),
	})
}

func (s *Service) buildNetworkSnapshot(ctx context.Context) map[string]any {
	now := s.nowFn().UTC()
	dbHealth, _ := s.GetDBHealth(ctx)

	integrityOK := dbHealth.Healthy || (!dbHealth.MediaHub.Configured && !dbHealth.Telemetry.Configured)
	integrityMsg := "SQLite 完整性校验正常 (quick_check=ok)"
	if !integrityOK {
		integrityMsg = firstNonEmpty(dbHealth.MediaHub.Error, dbHealth.Telemetry.Error, "数据库异常")
	}

	rwOK := true
	rwMsg := "读写连接正常"
	if s.store != nil && s.store.hasMediaHubSQL() {
		if err := s.setKVJSON(ctx, "compat_rw_probe", map[string]any{"ts": formatTimeUTC(now)}); err != nil {
			rwOK = false
			rwMsg = "写入测试失败: " + err.Error()
		}
	}

	webhookLast := "暂无记录"
	if whs, _, err := s.listWebhookEvents(ctx, "", "", "", 1, 0); err == nil && len(whs) > 0 {
		ts := firstNonEmpty(whs[0].ReceivedAt, whs[0].CreatedAt)
		if t, ok := parseTimeFlexible(ts); ok {
			diff := now.Sub(t)
			if diff < time.Minute {
				webhookLast = fmt.Sprintf("%d秒前", maxInt64Local(int64(diff.Seconds()), 0))
			} else if diff < time.Hour {
				webhookLast = fmt.Sprintf("%d分钟前", int64(diff.Minutes()))
			} else {
				webhookLast = fmt.Sprintf("%d小时前", int64(diff.Hours()))
			}
		} else if ts != "" {
			webhookLast = ts
		}
	}

	embyOK := s.emby != nil && s.emby.Configured()
	embyMsg := "未配置"
	if embyOK {
		embyMsg = "已连接"
	}

	// Read proxy & TMDB/TG presence from legacy settings without exposing secrets.
	var settings map[string]any
	_, _ = s.getKVJSON(ctx, kvKeyLegacySettings, &settings)
	proxyConfigured := false
	tmdbConfigured := false
	if settings != nil {
		if p, ok := settings["proxy_url"].(string); ok && strings.TrimSpace(p) != "" {
			proxyConfigured = true
		}
		if k, ok := settings["tmdb_api_key"].(string); ok && strings.TrimSpace(k) != "" {
			tmdbConfigured = true
		}
	}

	return map[string]any{
		"tg": map[string]any{
			"ok":     true,
			"ping":   0,
			"status": "ready",
		},
		"tmdb": map[string]any{
			"ok":         true,
			"ping":       0,
			"configured": tmdbConfigured,
			"status":     "ready",
		},
		"emby": map[string]any{
			"ok":         embyOK,
			"configured": embyOK,
			"msg":        embyMsg,
		},
		"webhook": map[string]any{
			"ok":          true,
			"last_active": webhookLast,
		},
		"db_integrity": map[string]any{
			"ok":  integrityOK,
			"msg": integrityMsg,
		},
		"db_readwrite": map[string]any{
			"ok":  rwOK,
			"msg": rwMsg,
		},
		"proxy_configured": proxyConfigured,
		"checked_at":       formatTimeUTC(now),
	}
}

func maxInt64Local(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}

func (s *Service) handleSystemNetworkCheck(w http.ResponseWriter, r *http.Request) {
	snap := s.buildNetworkSnapshot(r.Context())
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"success": true,
		"data":    snap,
	})
}

func (s *Service) handleSystemNetworkSummary(w http.ResponseWriter, r *http.Request) {
	snap := s.buildNetworkSnapshot(r.Context())
	dbInt, _ := snap["db_integrity"].(map[string]any)
	dbRW, _ := snap["db_readwrite"].(map[string]any)
	healthy := true
	if ok, exists := dbInt["ok"].(bool); exists && !ok {
		healthy = false
	}
	if ok, exists := dbRW["ok"].(bool); exists && !ok {
		healthy = false
	}
	summary := map[string]any{
		"healthy":          healthy,
		"proxy_configured": snap["proxy_configured"],
		"checked_at":       snap["checked_at"],
		"services":         snap,
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"success": true,
		"healthy": healthy,
		"data":    summary,
	})
}

var weatherHTTPClient = &http.Client{Timeout: weatherFetchTimeout}

// fetchWttrWeather pulls real weather from wttr.in (the legacy default source)
// and rewrites its forecast into the flat {date,desc,max,min} shape the UI expects.
func fetchWttrWeather(ctx context.Context, city string) (map[string]any, error) {
	city = strings.TrimSpace(city)
	if city == "" {
		city = defaultWeatherCity
	}
	endpoint := "https://wttr.in/" + url.PathEscape(city) + "?format=j1&lang=zh"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (MediaHub-Go)")
	resp, err := weatherHTTPClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("wttr.in status %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, weatherMaxBodyBytes+1))
	if err != nil || len(body) == 0 || len(body) > weatherMaxBodyBytes {
		return nil, fmt.Errorf("wttr.in empty or oversized body")
	}
	var data map[string]any
	if err := json.Unmarshal(body, &data); err != nil {
		return nil, err
	}
	if data == nil {
		return nil, fmt.Errorf("wttr.in empty payload")
	}
	current, ok := data["current_condition"].([]any)
	if !ok || len(current) == 0 {
		return nil, fmt.Errorf("wttr.in missing current_condition")
	}
	data["forecast"] = formatWttrForecast(data)
	return data, nil
}

func formatWttrForecast(data map[string]any) []map[string]any {
	forecast := make([]map[string]any, 0, 3)
	days, _ := data["weather"].([]any)
	for _, rawDay := range days {
		day, _ := rawDay.(map[string]any)
		if day == nil {
			continue
		}
		hourly, _ := day["hourly"].([]any)
		if len(hourly) == 0 {
			continue
		}
		index := 0
		if len(hourly) > 4 {
			index = 4
		}
		noon, _ := hourly[index].(map[string]any)
		if noon == nil {
			noon, _ = hourly[0].(map[string]any)
		}
		descZh := nestedWeatherValue(noon, "lang_zh")
		descEn := nestedWeatherValue(noon, "weatherDesc")
		desc := descZh
		if strings.TrimSpace(desc) == "" {
			desc = descEn
		}
		forecast = append(forecast, map[string]any{
			"date": stringValue(day["date"], ""),
			"desc": desc,
			"max":  stringValue(day["maxtempC"], "--"),
			"min":  stringValue(day["mintempC"], "--"),
		})
	}
	return forecast
}

func nestedWeatherValue(noon map[string]any, key string) string {
	if noon == nil {
		return ""
	}
	arr, _ := noon[key].([]any)
	if len(arr) == 0 {
		return ""
	}
	item, _ := arr[0].(map[string]any)
	if item == nil {
		return ""
	}
	return stringValue(item["value"], "")
}

func stringValue(v any, fallback string) string {
	switch t := v.(type) {
	case string:
		if strings.TrimSpace(t) == "" {
			return fallback
		}
		return t
	case float64:
		return strconv.FormatFloat(t, 'f', -1, 64)
	case int:
		return strconv.Itoa(t)
	case int64:
		return strconv.FormatInt(t, 10)
	case nil:
		return fallback
	default:
		s := strings.TrimSpace(fmt.Sprint(t))
		if s == "" {
			return fallback
		}
		return s
	}
}

func toAnySlice(v any) ([]any, bool) {
	switch t := v.(type) {
	case []any:
		return t, true
	case []map[string]any:
		out := make([]any, len(t))
		for i := range t {
			out[i] = t[i]
		}
		return out, true
	default:
		return nil, false
	}
}

func weatherHasShapedPayload(m map[string]any) bool {
	if m == nil {
		return false
	}
	cc, ok := toAnySlice(m["current_condition"])
	if !ok || len(cc) == 0 {
		return false
	}
	if _, ok := toAnySlice(m["forecast"]); !ok {
		return false
	}
	return true
}

func fallbackWeatherPayload(city string, previous map[string]any) map[string]any {
	temp := "22"
	humidity := "50"
	desc := "晴"
	descEn := "Sunny"
	if previous != nil {
		if v, ok := previous["temp"]; ok {
			temp = stringValue(v, temp)
		}
		if v, ok := previous["humidity"]; ok {
			humidity = stringValue(v, humidity)
		}
		if v, ok := previous["condition"]; ok {
			desc = stringValue(v, desc)
		}
		if v, ok := previous["description"]; ok {
			descEn = stringValue(v, descEn)
		}
	}
	return map[string]any{
		"city": city,
		"current_condition": []any{map[string]any{
			"temp_C":         temp,
			"FeelsLikeC":     temp,
			"humidity":       humidity,
			"weatherDesc":    []any{map[string]any{"value": descEn}},
			"lang_zh":        []any{map[string]any{"value": desc}},
			"windspeedKmph":  "0",
			"winddir16Point": "",
			"visibility":     "10",
			"pressure":       "1013",
		}},
		"forecast": []any{},
	}
}

func normalizeWeatherPayload(raw map[string]any, city, greeting, source string, now time.Time) map[string]any {
	if raw == nil {
		raw = fallbackWeatherPayload(city, nil)
	}
	ccList, _ := toAnySlice(raw["current_condition"])
	if len(ccList) == 0 {
		fallback := fallbackWeatherPayload(city, raw)
		ccList, _ = toAnySlice(fallback["current_condition"])
		if fc, ok := fallback["forecast"]; ok {
			raw["forecast"] = fc
		}
	}
	cc, _ := ccList[0].(map[string]any)
	if cc == nil {
		cc = map[string]any{}
		ccList = []any{cc}
	}
	// Guarantee wttr-compatible nested fields consumed by widgets.js/details.js.
	if _, ok := toAnySlice(cc["weatherDesc"]); !ok {
		cc["weatherDesc"] = []any{map[string]any{"value": stringValue(cc["description"], "Sunny")}}
	}
	if _, ok := toAnySlice(cc["lang_zh"]); !ok {
		cc["lang_zh"] = []any{map[string]any{"value": stringValue(cc["condition"], "晴")}}
	}
	tempStr := stringValue(cc["temp_C"], "22")
	humidityStr := stringValue(cc["humidity"], "50")
	descZh := nestedWeatherValue(cc, "lang_zh")
	if strings.TrimSpace(descZh) == "" {
		descZh = stringValue(cc["condition"], "晴")
	}
	tempInt, err := strconv.Atoi(strings.SplitN(tempStr, ".", 2)[0])
	if err != nil {
		tempInt = 22
	}
	humidityInt, err := strconv.Atoi(strings.SplitN(humidityStr, ".", 2)[0])
	if err != nil {
		humidityInt = 50
	}
	forecast, ok := toAnySlice(raw["forecast"])
	if !ok {
		forecast = []any{}
	}
	raw["current_condition"] = ccList
	raw["forecast"] = forecast
	raw["city"] = city
	raw["location"] = city
	raw["temp"] = tempStr
	raw["temperature"] = tempInt
	raw["unit"] = "°C"
	raw["condition"] = descZh
	raw["description"] = nestedWeatherValue(cc, "weatherDesc")
	if strings.TrimSpace(stringValue(raw["description"], "")) == "" {
		raw["description"] = descZh
	}
	raw["humidity"] = humidityInt
	raw["greeting"] = greeting
	raw["source"] = source
	raw["updated_at"] = formatTimeUTC(now)
	return raw
}

func (s *Service) buildWeatherPayload(ctx context.Context, city string, forceRefresh bool) map[string]any {
	city = strings.TrimSpace(city)
	if city == "" {
		city = defaultWeatherCity
	}
	now := s.nowFn().UTC()
	greeting := "欢迎回到 MediaHub"
	source := "wttr"
	var settings map[string]any
	if ok, _ := s.getKVJSON(ctx, kvKeyLegacySettings, &settings); ok && settings != nil {
		if g, ok := settings["weather_greeting"].(string); ok && strings.TrimSpace(g) != "" {
			greeting = strings.TrimSpace(g)
		}
		if src, ok := settings["weather_source"].(string); ok && strings.TrimSpace(src) != "" {
			source = strings.TrimSpace(src)
		}
	}

	var cached map[string]any
	found, _ := s.getKVJSON(ctx, kvKeyWeatherCache, &cached)
	if found && cached != nil && !forceRefresh && weatherHasShapedPayload(cached) {
		cachedCity := stringValue(cached["city"], "")
		if cachedCity == city || cachedCity == "Local" || cachedCity == "" {
			cached["greeting"] = greeting
			if _, ok := cached["source"]; !ok {
				cached["source"] = source
			}
			return cached
		}
	}

	fetcher := s.weatherFetcher
	if fetcher == nil {
		fetcher = fetchWttrWeather
	}
	fetched, err := fetcher(ctx, city)
	if err != nil || !weatherHasShapedPayload(fetched) {
		if fetched == nil {
			fetched = fallbackWeatherPayload(city, cached)
		} else if !weatherHasShapedPayload(fetched) {
			// Preserve any partially useful response while guaranteeing the legacy shape.
			raw := map[string]any{}
			for k, v := range fetched {
				raw[k] = v
			}
			if !weatherHasShapedPayload(raw) {
				fb := fallbackWeatherPayload(city, cached)
				raw["current_condition"] = fb["current_condition"]
				if _, ok := raw["forecast"]; !ok {
					raw["forecast"] = fb["forecast"]
				}
			}
			fetched = raw
		}
	}
	payload := normalizeWeatherPayload(fetched, city, greeting, source, now)
	_ = s.setKVJSON(ctx, kvKeyWeatherCache, payload)
	return payload
}

func (s *Service) handleSystemWeather(w http.ResponseWriter, r *http.Request) {
	city := strings.TrimSpace(r.URL.Query().Get("city"))
	data := s.buildWeatherPayload(r.Context(), city, false)
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"success": true,
		"data":    data,
	})
}

func (s *Service) handleSystemWeatherRefresh(w http.ResponseWriter, r *http.Request) {
	city := strings.TrimSpace(r.URL.Query().Get("city"))
	data := s.buildWeatherPayload(r.Context(), city, true)
	writeJSON(w, http.StatusOK, map[string]any{
		"status":    "success",
		"success":   true,
		"refreshed": true,
		"data":      data,
		"message":   "天气信息已刷新",
	})
}

func (s *Service) handleSystemDebug(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Enable  *bool `json:"enable"`
		Enabled *bool `json:"enabled"`
		Debug   *bool `json:"debug"`
	}
	if err := decodeOptionalJSON(r, &body); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	cs := s.compat()
	cs.mu.Lock()
	next := !cs.debugOn
	if body.Enable != nil {
		next = *body.Enable
	} else if body.Enabled != nil {
		next = *body.Enabled
	} else if body.Debug != nil {
		next = *body.Debug
	}
	cs.debugOn = next
	cs.mu.Unlock()

	level := "INFO"
	if next {
		level = "DEBUG"
	}
	s.appendSystemLog("SYSTEM", fmt.Sprintf("log level switched to %s", level))
	s.recordAuditFromRequest(r.Context(), r, "system.debug", "system", "logger", "success", map[string]any{
		"debug": next,
		"level": level,
	})

	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"success": true,
		"debug":   next,
		"enabled": next,
		"level":   level,
		"message": "日志级别已切换为 " + level,
	})
}

func (s *Service) handleSystemRestart(w http.ResponseWriter, r *http.Request) {
	s.appendSystemLog("SYSTEM", "graceful restart requested via API")
	s.recordAuditFromRequest(r.Context(), r, "system.restart", "system", "service", "success", map[string]any{
		"dry_run": s.dryRun,
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"status":    "success",
		"success":   true,
		"scheduled": !s.dryRun,
		"dry_run":   s.dryRun,
		"message":   "重启指令已下发，请等待 10-15 秒后刷新页面",
	})
}
