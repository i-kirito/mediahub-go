package plugins

import (
	"context"
	"strings"
	"time"
)

type pluginCenterMeta struct {
	icon        string
	iconColor   string
	author      string
	permissions []string
	panel       bool
	panelButton string
	hideConfig  bool
}

// pluginPanelStyles lists plugins that ship a CSS asset under
// /static/css/plugin-panels/ in addition to their HTML template and JS.
var pluginPanelStyles = map[string]bool{
	"hdhive": true,
	"aiying": true,
}

// pluginCenterCatalog carries display metadata aligned with the legacy Python
// plugin classes. Plugins without a bundled panel template/script keep Panel nil.
// Plugins whose config lives inside their dedicated management panel set hideConfig: true.
var pluginCenterCatalog = map[string]pluginCenterMeta{
	aiyingID:             {icon: "fa-magnifying-glass", iconColor: "from-cyan-500 to-indigo-500", author: "MediaHub", permissions: []string{"后台接口", "管理面板"}, panel: true, hideConfig: true},
	"cloud115":           {icon: "fa-cloud-arrow-down", iconColor: "from-blue-500 to-cyan-500", author: "EmbyPulse", permissions: []string{"后台接口", "115 转存"}},
	"emby_restart":       {icon: "fa-rotate", iconColor: "from-orange-500 to-red-500", author: "EmbyPulse", permissions: []string{"后台接口", "管理面板"}, panel: true, panelButton: "重启面板", hideConfig: true},
	"hdhive":             {icon: "fa-clapperboard", iconColor: "from-emerald-500 to-teal-500", author: "EmbyPulse", permissions: []string{"后台接口", "管理面板"}, panel: true, panelButton: "面板", hideConfig: true},
	"hhkan":              {icon: "fa-magnet", iconColor: "from-amber-500 to-orange-500", author: "MediaHub", permissions: []string{"后台接口", "磁力搜索"}},
	"notify_template":    {icon: "fa-palette", iconColor: "from-rose-500 to-orange-500", author: "EmbyPulse", permissions: []string{"后台接口"}},
	"quark115":           {icon: "fa-right-left", iconColor: "from-blue-500 to-cyan-500", author: "MediaHub", permissions: []string{"后台接口", "管理面板"}, panel: true, panelButton: "面板"},
	"smart_collections":  {icon: "fa-layer-group", iconColor: "from-purple-500 to-pink-500", author: "EmbyPulse", permissions: []string{"后台接口", "管理面板"}, panel: true, panelButton: "智能合集"},
	"tg_channel_monitor": {icon: "fa-tower-broadcast", iconColor: "from-teal-500 to-blue-600", author: "MediaHub", permissions: []string{"后台接口", "管理面板"}, panel: true, panelButton: "面板"},
	"user_backup":        {icon: "fa-database", iconColor: "from-blue-500 to-cyan-500", author: "EmbyPulse", permissions: []string{"后台接口", "管理面板"}, panel: true, panelButton: "用户备份", hideConfig: true},
	"view_report":        {icon: "fa-chart-line", iconColor: "from-blue-500 to-purple-500", author: "EmbyPulse", permissions: []string{"后台接口", "管理面板"}, panel: true, panelButton: "观影报告"},
	"re0_to_fcloudpan":   {icon: "fa-ban", iconColor: "from-slate-400 to-slate-600", author: "EmbyPulse", permissions: []string{"已下线"}},
}

// enrichPlugin fills the legacy plugin-center display and runtime fields while
// keeping the original PluginDefinition fields unchanged.
func (s *Service) enrichPlugin(ctx context.Context, def PluginDefinition) PluginDefinition {
	meta, ok := pluginCenterCatalog[def.ID]
	if !ok {
		meta = pluginCenterMeta{icon: "fa-puzzle-piece", iconColor: "from-violet-500 to-purple-600", author: "MediaHub", permissions: []string{"后台接口"}}
	}
	if meta.icon == "" {
		meta.icon = "fa-puzzle-piece"
	}
	if meta.iconColor == "" {
		meta.iconColor = "from-violet-500 to-purple-600"
	}
	if meta.author == "" {
		meta.author = "MediaHub"
	}
	def.Icon = meta.icon
	def.IconColor = meta.iconColor
	def.Author = meta.author
	def.Compatibility = ">= 1.3.0"
	if len(meta.permissions) == 0 {
		def.Permissions = []string{"后台接口"}
	} else {
		def.Permissions = append([]string(nil), meta.permissions...)
	}
	if meta.panel && !def.Retired {
		buttonText := meta.panelButton
		if buttonText == "" {
			buttonText = "面板"
		}
		panel := &PluginPanelMeta{
			ButtonText:  buttonText,
			ButtonIcon:  "fa-window-maximize",
			ButtonColor: "text-brand-500",
			HideConfig:  meta.hideConfig,
			Script:      "/static/js/plugin-panels/" + def.ID + ".js",
		}
		if pluginPanelStyles[def.ID] {
			panel.Style = "/static/css/plugin-panels/" + def.ID + ".css"
		}
		def.Panel = panel
		def.HasPanel = true
	} else {
		def.Panel = nil
		def.HasPanel = false
	}
	def.Runtime = s.pluginRuntime(ctx, def, meta)
	return def
}

func (s *Service) pluginRuntime(ctx context.Context, def PluginDefinition, meta pluginCenterMeta) PluginRuntimeMeta {
	rt := PluginRuntimeMeta{
		LastRun:    "暂无记录",
		NextRun:    "未配置",
		RouteCount: len(def.Routes),
	}
	if s == nil || s.store == nil {
		return rt
	}
	if s.store.reader != nil {
		cutoff := s.nowFn().UTC().Add(-24 * time.Hour).Format(SQLiteTimeLayout)
		var logs24, errs24 int
		var last string
		if err := s.store.reader.QueryRowContext(ctx, `
			SELECT COUNT(*),
			       COALESCE(SUM(CASE WHEN LOWER(level) = 'error' THEN 1 ELSE 0 END), 0),
			       COALESCE(MAX(created_at), '')
			FROM plugin_logs WHERE plugin_id = ? AND created_at >= ?`, def.ID, cutoff).Scan(&logs24, &errs24, &last); err == nil {
			rt.Logs24h = logs24
			rt.Errors24h = errs24
			if strings.TrimSpace(last) != "" {
				rt.LastRun = last
			}
		}
	} else {
		s.store.memMu.RLock()
		for _, entry := range s.store.memLogs {
			if entry.PluginID != def.ID {
				continue
			}
			if entry.CreatedAt > rt.LastRun {
				rt.LastRun = entry.CreatedAt
			}
		}
		s.store.memMu.RUnlock()
	}
	return rt
}

func opt(value, label string) map[string]any {
	return map[string]any{"value": value, "label": label}
}

func notifyPlaybackVariableGroups() []map[string]any {
	return []map[string]any{
		{
			"label":       "播放与用户变量",
			"description": "开始播放 / 停止播放事件常用变量",
			"items": []map[string]any{
				{"key": "username", "label": "用户名"},
				{"key": "title", "label": "标题"},
				{"key": "year", "label": "年份"},
				{"key": "ep_info", "label": "季集简写"},
				{"key": "type_cn", "label": "类型"},
				{"key": "progress", "label": "播放进度"},
				{"key": "rating", "label": "评分"},
			},
		},
		{
			"label":       "终端与环境",
			"description": "客户端、设备、位置与时间",
			"items": []map[string]any{
				{"key": "client", "label": "客户端"},
				{"key": "device", "label": "设备名"},
				{"key": "location", "label": "归属地"},
				{"key": "ip", "label": "IP 地址"},
				{"key": "time", "label": "时间"},
				{"key": "overview", "label": "简介"},
			},
		},
	}
}

func notifyLibraryVariableGroups(isEpisode bool) []map[string]any {
	basic := []map[string]any{
		{"key": "card_title", "label": "卡片标题"},
		{"key": "divider_line", "label": "分隔线"},
	}
	if isEpisode {
		basic = append(basic,
			map[string]any{"key": "series_name", "label": "剧名"},
			map[string]any{"key": "episode_info", "label": "集信息"},
			map[string]any{"key": "episode_line", "label": "剧集汇总行"},
		)
	} else {
		basic = append(basic,
			map[string]any{"key": "title", "label": "片名"},
			map[string]any{"key": "library", "label": "媒体库"},
		)
	}
	basic = append(basic,
		map[string]any{"key": "year", "label": "年份"},
		map[string]any{"key": "rating", "label": "评分"},
		map[string]any{"key": "quality", "label": "画质"},
	)
	return []map[string]any{
		{
			"label":       "常用变量",
			"description": "入库通知核心字段",
			"items":       basic,
		},
		{
			"label":       "结构化卡片行",
			"description": "预设排版行与折叠简介块",
			"items": []map[string]any{
				{"key": "rating_line", "label": "评分行"},
				{"key": "genre_line", "label": "类型行"},
				{"key": "region_line", "label": "地区行"},
				{"key": "meta_line", "label": "媒体库行"},
				{"key": "quality_line", "label": "规格行"},
				{"key": "file_line", "label": "文件数量行"},
				{"key": "tags_line", "label": "标签行"},
				{"key": "overview_block", "label": "折叠简介块"},
				{"key": "overview", "label": "纯文本简介"},
				{"key": "video_codec", "label": "视频编码"},
				{"key": "time", "label": "时间"},
			},
		},
	}
}

func notifyTransferVariableGroups() []map[string]any {
	return []map[string]any{
		{
			"label":       "常用变量",
			"description": "转存入库消息最常用的基础信息",
			"items": []map[string]any{
				{"key": "media_icon", "label": "媒体图标"},
				{"key": "title", "label": "标题"},
				{"key": "year", "label": "年份"},
				{"key": "rating", "label": "评分"},
				{"key": "quality", "label": "画质"},
				{"key": "source", "label": "来源"},
				{"key": "folder", "label": "目标目录"},
			},
		},
		{
			"label":       "画质与规格",
			"description": "可选规格信息，空值时自动隐藏整行",
			"items": []map[string]any{
				{"key": "resolution", "label": "分辨率"},
				{"key": "video_codec", "label": "视频编码"},
				{"key": "audio_codec", "label": "音频编码"},
				{"key": "hdr", "label": "HDR"},
				{"key": "size", "label": "文件大小"},
				{"key": "count", "label": "文件数量"},
			},
		},
		{
			"label":       "剧情与时间",
			"description": "简介与入库时间",
			"items": []map[string]any{
				{"key": "overview", "label": "简介"},
				{"key": "time", "label": "时间"},
				{"key": "tmdb_id", "label": "TMDB ID"},
			},
		},
	}
}

// pluginConfigSchema returns the authentic legacy Python get_config_schema() definition
// for each of the 13 built-in plugins (preserving key, label, type, group, hint,
// placeholder, default, options, and notify_template variable_groups).
func pluginConfigSchema(def PluginDefinition, values map[string]any) []map[string]any {
	var raw []map[string]any
	switch def.ID {
	case "cloud115":
		raw = []map[string]any{
			{
				"key":         "cookie",
				"label":       "115 Cookie",
				"type":        "password",
				"placeholder": "从浏览器获取 115 的 Cookie",
				"hint":        "登录 115.com 后从浏览器开发者工具复制 Cookie",
			},
			{
				"key":         "folders",
				"label":       "转存目标文件夹",
				"type":        "text",
				"placeholder": "电影:3048255074643880964,剧集:2048255074643880123",
				"hint":        "格式：名称:文件夹ID，多个用英文逗号分隔。单个文件夹直接转存，多个会让你选择",
			},
			{
				"key":         "offline_folders",
				"label":       "离线下载保存文件夹",
				"type":        "text",
				"placeholder": "离线电影:3048255074643880964,离线剧集:2048255074643880123",
				"hint":        "格式：名称:文件夹ID，多个用英文逗号分隔。磁力/ed2k离线下载保存的文件夹，单个直接保存，多个会让你选择",
			},
			{
				"key":   "auto_offline",
				"label": "自动识别离线下载",
				"type":  "toggle",
				"hint":  "自动识别磁力链接和ed2k链接并添加离线下载",
			},
			{
				"key":   "notify_enabled",
				"label": "启用通知",
				"type":  "toggle",
				"hint":  "开启后，插件运行状态会发送到全局通知",
			},
			{
				"key":     "dry_run",
				"label":   "Dry-Run 演练模式",
				"type":    "toggle",
				"default": true,
				"hint":    "关闭后执行真实 115 转存与离线下载；开启时仅演练不写入网盘",
			},
			{
				"key":     "relay_offline_enabled",
				"label":   "启用备用离线中转（主号配额耗尽兜底）",
				"type":    "toggle",
				"default": true,
				"group":   "备用离线中转",
				"hint":    "主账号 115 离线配额用尽时，自动使用下方备用小号离线下载、加密分享给主号接收后清理临时目录",
			},
			{
				"key":         "relay_offline_cookie",
				"label":       "备用离线中转小号 Cookie",
				"type":        "password",
				"group":       "备用离线中转",
				"placeholder": "留空则保留当前已加密保存的值；填入备用 115 VIP 小号 Cookie",
				"hint":        "仅在主号离线额度不足时自动触发；AES-GCM 加密落盘，页面仅显示脱敏掩码",
			},
			{
				"key":         "relay_offline_temp_dir",
				"label":       "中转小号临时目录",
				"type":        "text",
				"default":     "/临时离线中转",
				"group":       "备用离线中转",
				"placeholder": "/临时离线中转",
				"hint":        "中转小号网盘中的临时根目录，仅在主号确认接收分享后清理本次任务子目录",
			},
			{
				"key":         "relay_offline_poll_timeout_sec",
				"label":       "离线完成轮询上限（秒）",
				"type":        "number",
				"default":     "90",
				"group":       "备用离线中转",
				"placeholder": "90",
				"hint":        "等待中转小号离线完成的最长秒数（15–300，默认 90）；超时后安全返回进行中，不删除临时目录",
			},
		}

	case "emby_restart", "hdhive", "user_backup", aiyingID:
		return []map[string]any{}

	case "hhkan":
		raw = []map[string]any{
			{
				"key":         "default_limit",
				"label":       "默认搜索条数",
				"type":        "number",
				"placeholder": "20",
				"default":     "20",
				"hint":        "单次搜索返回的条目上限（1–50）",
			},
			{
				"key":         "probe_max",
				"label":       "默认探测磁力数",
				"type":        "number",
				"placeholder": "5",
				"default":     "5",
				"hint":        "自动补集每部剧最多解析此数量的磁力，最多 8 条",
			},
			{
				"key":         "timeout_seconds",
				"label":       "请求超时（秒）",
				"type":        "number",
				"placeholder": "30",
				"default":     "30",
			},
			{
				"key":         "offline_target_cid",
				"label":       "115 离线目录覆盖（可选）",
				"type":        "text",
				"placeholder": "留空则自动复用 115 网盘插件全局目录",
				"hint":        "建议留空，自动沿用「115 网盘转存」插件配置的全局目录及电影/剧集子目录",
			},
			{
				"key":     "offline_dry_run",
				"label":   "离线仅演练（Dry Run）",
				"type":    "toggle",
				"default": false,
				"hint":    "关闭时跟随全局 115 设置真实提交离线任务；开启时仅预览不实际提交",
			},
			{
				"key":     "allow_whole_season",
				"label":   "自动补集允许多集包",
				"type":    "toggle",
				"default": false,
				"hint":    "优先单集。仅接受季号和集数范围明确、覆盖集全部待补的多集包",
			},
			{
				"key":         "base_url",
				"label":       "外部后端地址（可选）",
				"type":        "text",
				"placeholder": "留空使用内置协议直连（推荐）",
				"hint":        "已内置好好看协议，无需单独部署 sidecar；仅在需要转发到自定义服务时填写",
			},
			{
				"key":         "token",
				"label":       "外部后端访问令牌（可选）",
				"type":        "password",
				"placeholder": "未启用外部后端鉴权可留空",
				"hint":        "仅在配置了自定义外部后端地址且启用了 Bearer 令牌鉴权时填写，AES-GCM 加密存储",
			},
		}

	case "notify_template":
		defaults := defaultPluginConfig("notify_template")
		raw = []map[string]any{
			{
				"key":   "style",
				"label": "通知风格",
				"type":  "select",
				"options": []map[string]any{
					opt("default", "📋 默认 — 标准通知风格"),
					opt("anime", "🌸 二次元 — 可爱活泼，每次随机文案"),
					opt("humor", "😂 幽默 — 搞笑吐槽，每次随机文案"),
					opt("cold", "🧊 高冷 — 极简信息"),
					opt("ancient", "🏯 古风 — 文言古韵，每次随机文案"),
					opt("custom", "✏️ 自定义 — 使用下方自定义模板"),
				},
				"default": "default",
			},
			{
				"key":              "playback_start",
				"label":            "✏️ 自定义·开始播放",
				"type":             "textarea",
				"default_template": defaults["playback_start"],
				"placeholder":      "选择「自定义」风格后生效。可用变量：{username} {title} {year} {ep_info} {type_cn} {rating} {progress} {ip} {location} {client} {device} {time} {overview}",
				"variable_groups":  notifyPlaybackVariableGroups(),
			},
			{
				"key":              "playback_stop",
				"label":            "✏️ 自定义·停止播放",
				"type":             "textarea",
				"default_template": defaults["playback_stop"],
				"placeholder":      "选择「自定义」风格后生效。可用变量：{username} {title} {year} {ep_info} {type_cn} {progress} {client} {device} {time}",
				"variable_groups":  notifyPlaybackVariableGroups(),
			},
			{
				"key":              "library_new_episode",
				"label":            "✏️ 自定义·剧集入库",
				"type":             "textarea",
				"default_template": defaults["library_new_episode"],
				"placeholder":      "选择「自定义」风格后生效。可用变量：{card_title} {divider_line} {episode_line} {rating_line} {genre_line} {region_line} {meta_line} {quality_line} {file_line} {tags_line} {overview_block} {overview} {series_name} {episode_info} {year} {rating} {time} {quality} {video_codec}",
				"variable_groups":  notifyLibraryVariableGroups(true),
			},
			{
				"key":              "library_new_item",
				"label":            "✏️ 自定义·电影入库",
				"type":             "textarea",
				"default_template": defaults["library_new_item"],
				"placeholder":      "选择「自定义」风格后生效。可用变量：{card_title} {divider_line} {rating_line} {genre_line} {region_line} {meta_line} {quality_line} {file_line} {tags_line} {overview_block} {overview} {title} {year} {rating} {library}",
				"variable_groups":  notifyLibraryVariableGroups(false),
			},
			{
				"key":              "transfer_complete",
				"label":            "✏️ 自定义·转存入库",
				"type":             "textarea",
				"default_template": defaults["transfer_complete"],
				"placeholder":      "选择「自定义」风格后生效。可用变量：{media_icon} {title} {year} {rating} {quality} {source} {folder} {time} {overview}",
				"variable_groups":  notifyTransferVariableGroups(),
			},
			{
				"key":   "notify_enabled",
				"label": "启用通知",
				"type":  "toggle",
				"hint":  "开启后，插件运行状态会发送到全局通知",
			},
		}

	case "quark115":
		raw = []map[string]any{
			{
				"key":         "quark_cookie",
				"label":       "夸克 Cookie",
				"type":        "password",
				"placeholder": "__pus=...; __puus=...",
				"hint":        "浏览器登录 pan.quark.cn 后复制完整 Cookie；留空表示保留原值",
			},
			{
				"key":         "cloud_root",
				"label":       "115 挂载根目录",
				"type":        "text",
				"placeholder": "/cloud115",
				"hint":        "容器内 CloudDrive2 115 挂载点，对应 /115open/115",
			},
			{
				"key":         "staging_dir",
				"label":       "本地暂存目录",
				"type":        "text",
				"placeholder": "/workspace/data/plugin-data/quark115/staging",
			},
			{
				"key":         "segment_mb",
				"label":       "分段大小 (MB)",
				"type":        "number",
				"placeholder": "16",
			},
			{
				"key":         "parallel",
				"label":       "分段并发数",
				"type":        "number",
				"placeholder": "3",
			},
			{
				"key":         "upload_timeout_min",
				"label":       "115 上传等待上限 (分钟)",
				"type":        "number",
				"placeholder": "40",
			},
			{
				"key":   "cleanup_quark",
				"label": "成功后清理夸克中转文件",
				"type":  "toggle",
			},
		}

	case "smart_collections":
		raw = []map[string]any{
			{
				"key":         "sync_interval",
				"label":       "同步间隔（小时）",
				"type":        "number",
				"placeholder": "6",
				"hint":        "每隔多少小时自动同步一次，默认6小时",
				"default":     "6",
			},
			{
				"key":     "auto_sync",
				"label":   "启用自动同步",
				"type":    "toggle",
				"hint":    "自动同步已启用的合集",
				"default": true,
			},
		}

	case "tg_channel_monitor":
		raw = []map[string]any{
			{
				"key":     "channels",
				"label":   "公开频道",
				"type":    "textarea",
				"default": "https://t.me/Lsp115\nhttps://t.me/QukanMovie",
				"hint":    "每行一个公开频道，例如 https://t.me/Lsp115 或 @Lsp115；不支持私密频道/邀请链接",
			},
			{
				"key":     "interval_minutes",
				"label":   "轮询间隔（分钟）",
				"type":    "number",
				"default": "10",
				"hint":    "5–120 分钟；失败频道自动退避",
			},
			{
				"key":     "proxy",
				"label":   "抓取代理",
				"type":    "text",
				"default": "http://127.0.0.1:7890",
				"hint":    "访问 t.me / TMDB 使用的 HTTP 代理，留空直连",
			},
			{
				"key":     "enable_115",
				"label":   "启用 115 来源",
				"type":    "toggle",
				"default": true,
			},
			{
				"key":     "enable_quark",
				"label":   "启用夸克来源（quark115 兜底）",
				"type":    "toggle",
				"default": true,
			},
			{
				"key":     "prefer_115",
				"label":   "同资源优先 115 直转",
				"type":    "toggle",
				"default": true,
			},
			{
				"key":     "auto_new_enabled",
				"label":   "库内无资源自动入库（含 S01 防残缺）",
				"type":    "toggle",
				"default": true,
				"hint":    "电影无库直入；剧集仅在分享含 S01 时直入，S02+ 且库内无 S01 一律跳过并记录原因",
			},
			{
				"key":     "enable_wash",
				"label":   "电影双版本/洗版与剧集整季洗版",
				"type":    "toggle",
				"default": true,
				"hint":    "电影同目录最多 1080p + 4K 双版本；REMUX 最高，非 REMUX 不能反洗；剧集仅完整整季且严格更高画质才洗，低画质旧文件移入 115 /冗余数据/tg_wash_backup/",
			},
			{
				"key":     "auto_ingest",
				"label":   "总开关：自动执行转存入库",
				"type":    "toggle",
				"default": false,
				"hint":    "关闭时“立即巡检”只做 dry-run，不产生真实转存；确认后再开启",
			},
			{
				"key":     "initial_limit",
				"label":   "单次读取消息数",
				"type":    "number",
				"default": "20",
				"hint":    "1–50；首次巡检只建立游标，不回灌历史消息",
			},
		}

	case "view_report":
		libOpts := []map[string]any{}
		if values != nil {
			if rawLibs, ok := values["available_libraries"].([]any); ok {
				for _, item := range rawLibs {
					if m, ok := item.(map[string]any); ok {
						val, _ := m["value"].(string)
						if val == "" {
							val, _ = m["id"].(string)
						}
						lbl, _ := m["label"].(string)
						if lbl == "" {
							lbl, _ = m["name"].(string)
						}
						if val != "" {
							if lbl == "" {
								lbl = val
							}
							libOpts = append(libOpts, opt(val, lbl))
						}
					}
				}
			}
		}
		raw = []map[string]any{
			{
				"key":     "top_users_limit",
				"label":   "用户排行数量",
				"type":    "text",
				"default": "10",
				"hint":    "文字报告中显示的用户排行数量",
				"group":   "基础设置",
			},
			{
				"key":     "top_content_limit",
				"label":   "内容排行数量",
				"type":    "text",
				"default": "10",
				"hint":    "文字报告中显示的内容排行数量",
				"group":   "基础设置",
			},
			{
				"key":   "exclude_types",
				"label": "排除媒体类型",
				"type":  "multiselect",
				"options": []map[string]any{
					opt("Audio", "🎵 音乐"),
					opt("MusicVideo", "🎬 MV"),
					opt("Book", "📚 书籍"),
					opt("Photo", "📷 照片"),
					opt("Trailer", "🎞️ 预告片"),
					opt("LiveTvChannel", "📺 直播频道"),
				},
				"default": []string{"Audio", "MusicVideo"},
				"hint":    "排除的音乐和其他媒体类型，不参与统计",
				"group":   "基础设置",
			},
			{
				"key":     "exclude_libraries",
				"label":   "排除媒体库",
				"type":    "multiselect",
				"options": libOpts,
				"default": []string{},
				"hint":    "排除的媒体库，不参与排行统计",
				"group":   "基础设置",
			},
		}

	default:
		return []map[string]any{}
	}

	return raw
}
