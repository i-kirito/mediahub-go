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
	"hdhive":             true,
	"metadata_translate": true,
}

// pluginCenterCatalog carries display metadata aligned with the legacy Python
// plugin classes. Plugins without a bundled panel template/script keep Panel nil.
// Plugins whose config lives inside their dedicated management panel set hideConfig: true.
var pluginCenterCatalog = map[string]pluginCenterMeta{
	"auto_expire":        {icon: "fa-clock", iconColor: "from-amber-500 to-orange-500", author: "EmbyPulse", permissions: []string{"后台接口", "管理面板"}, panel: true, panelButton: "到期管理"},
	"cloud115":           {icon: "fa-cloud-arrow-down", iconColor: "from-blue-500 to-cyan-500", author: "EmbyPulse", permissions: []string{"后台接口", "115 转存"}},
	"emby_restart":       {icon: "fa-rotate", iconColor: "from-orange-500 to-red-500", author: "EmbyPulse", permissions: []string{"后台接口", "管理面板"}, panel: true, panelButton: "重启面板", hideConfig: true},
	"hdhive":             {icon: "fa-clapperboard", iconColor: "from-emerald-500 to-teal-500", author: "EmbyPulse", permissions: []string{"后台接口", "管理面板"}, panel: true, panelButton: "面板", hideConfig: true},
	"keep_alive":         {icon: "fa-heart-pulse", iconColor: "from-rose-500 to-pink-500", author: "EmbyPulse", permissions: []string{"后台接口", "管理面板"}, panel: true, panelButton: "保号面板"},
	"metadata_translate": {icon: "fa-language", iconColor: "from-violet-500 to-purple-600", author: "MediaHub", permissions: []string{"后台接口", "管理面板"}, panel: true, panelButton: "翻译面板"},
	"notify_template":    {icon: "fa-palette", iconColor: "from-rose-500 to-orange-500", author: "EmbyPulse", permissions: []string{"后台接口"}},
	"quark115":           {icon: "fa-right-left", iconColor: "from-blue-500 to-cyan-500", author: "MediaHub", permissions: []string{"后台接口", "管理面板"}, panel: true, panelButton: "面板"},
	"smart_collections":  {icon: "fa-layer-group", iconColor: "from-purple-500 to-pink-500", author: "EmbyPulse", permissions: []string{"后台接口", "管理面板"}, panel: true, panelButton: "智能合集"},
	"temp_account":       {icon: "fa-user-clock", iconColor: "from-violet-500 to-purple-500", author: "EmbyPulse", permissions: []string{"后台接口", "管理面板"}, panel: true, panelButton: "临时账号"},
	"tg_channel_monitor": {icon: "fa-tower-broadcast", iconColor: "from-teal-500 to-sky-600", author: "MediaHub", permissions: []string{"后台接口", "管理面板"}, panel: true, panelButton: "面板"},
	"user_backup":        {icon: "fa-database", iconColor: "from-blue-500 to-cyan-500", author: "EmbyPulse", permissions: []string{"后台接口", "管理面板"}, panel: true, panelButton: "用户备份", hideConfig: true},
	"view_report":        {icon: "fa-chart-line", iconColor: "from-blue-500 to-purple-500", author: "EmbyPulse", permissions: []string{"后台接口", "管理面板"}, panel: true, panelButton: "观影报告"},
	"re0_to_fcloudpan":   {icon: "fa-ban", iconColor: "from-gray-500 to-slate-600", author: "EmbyPulse", permissions: []string{"已下线"}},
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
	if meta.panel {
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
	case "auto_expire":
		raw = []map[string]any{
			{
				"key":         "remind_days",
				"label":       "提前提醒天数",
				"type":        "number",
				"placeholder": "3",
				"hint":        "到期前多少天开始提醒用户，默认3天",
			},
			{
				"key":   "notify_admin",
				"label": "同时通知管理员",
				"type":  "toggle",
				"hint":  "提醒用户的同时向管理员机器人发送汇总",
			},
			{
				"key":         "check_interval",
				"label":       "巡检间隔（小时）",
				"type":        "number",
				"placeholder": "6",
				"hint":        "每隔多少小时检查一次，默认6小时",
			},
			{
				"key":   "auto_clean_deleted",
				"label": "自动清理已删除用户",
				"type":  "toggle",
				"hint":  "巡检时自动清理 Emby 中已删除用户的过期记录",
			},
			{
				"key":   "notify_enabled",
				"label": "启用通知",
				"type":  "toggle",
				"hint":  "开启后，插件运行状态会发送到全局通知",
			},
		}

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
		}

	case "emby_restart", "hdhive", "user_backup":
		return []map[string]any{}

	case "keep_alive":
		raw = []map[string]any{
			{
				"key":   "check_range",
				"label": "检测范围",
				"type":  "select",
				"options": []map[string]any{
					opt("last_month", "📅 上个月（完整周期）"),
					opt("this_month", "📆 本月截至目前"),
				},
				"hint": "选择检测的时间范围：上个月检测完整周期，本月检测截至当前时间",
			},
			{
				"key":         "min_hours",
				"label":       "每月最低播放时长（小时）",
				"type":        "number",
				"placeholder": "2",
				"hint":        "每月至少播放多少小时，默认2小时",
			},
			{
				"key":         "min_days",
				"label":       "每月最低活跃天数",
				"type":        "number",
				"placeholder": "0",
				"hint":        "每月至少有多少天有播放记录，0表示不限制",
			},
			{
				"key":   "action",
				"label": "不达标处理方式",
				"type":  "select",
				"options": []map[string]any{
					opt("warn", "⚠️ 仅通知管理员"),
					opt("notify_user", "📢 通知用户+管理员"),
					opt("disable", "🚫 自动禁用账号"),
				},
			},
			{
				"key":         "whitelist",
				"label":       "免检白名单",
				"type":        "textarea",
				"placeholder": "每行一个用户名，白名单内的用户不受保号规则约束",
				"hint":        "填写 Emby 用户名，每行一个",
			},
			{
				"key":     "auto_whitelist_permanent",
				"label":   "自动白名单永久用户",
				"type":    "toggle",
				"hint":    "开启后，过期时间为2099年、3000年或包含'永久'的用户自动跳过检测",
				"default": "1",
			},
			{
				"key":   "schedule_mode",
				"label": "调度模式",
				"type":  "select",
				"options": []map[string]any{
					opt("monthly", "📅 每月固定日期"),
					opt("cron", "⏰ Cron表达式（高级）"),
				},
				"hint": "选择检查任务的调度方式",
			},
			{
				"key":         "check_day",
				"label":       "每月检查日",
				"type":        "number",
				"placeholder": "1",
				"hint":        "每月几号执行检查（1-31），默认1号。如果该月没有这一天，则取当月最后一天",
			},
			{
				"key":         "check_hour",
				"label":       "检查时间（小时）",
				"type":        "number",
				"placeholder": "9",
				"hint":        "几点执行检查（0-23），默认9点",
			},
			{
				"key":         "cron_expression",
				"label":       "Cron表达式",
				"type":        "text",
				"placeholder": "0 9 1 * *",
				"hint":        "Linux Cron格式：分 时 日 月 周。例如：0 9 1 * * 表示每月1号9点；0 9 * * 1 表示每周一9点",
			},
			{
				"key":   "notify_enabled",
				"label": "启用通知",
				"type":  "toggle",
				"hint":  "开启后，插件运行状态会发送到全局通知",
			},
		}

	case "metadata_translate":
		raw = []map[string]any{
			{
				"key":   "api_key",
				"label": "AxonHub API Key",
				"type":  "password",
			},
		}

	case "notify_template":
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
				"key":         "playback_start",
				"label":       "✏️ 自定义·开始播放",
				"type":        "textarea",
				"placeholder": "选择「自定义」风格后生效。可用变量：{username} {title} {year} {ep_info} {type_cn} {rating} {progress} {ip} {location} {client} {device} {time} {overview}",
			},
			{
				"key":         "playback_stop",
				"label":       "✏️ 自定义·停止播放",
				"type":        "textarea",
				"placeholder": "选择「自定义」风格后生效",
			},
			{
				"key":         "library_new_episode",
				"label":       "✏️ 自定义·剧集入库",
				"type":        "textarea",
				"placeholder": "选择「自定义」风格后生效。可用变量：{card_title} {divider_line} {episode_line} {rating_line} {genre_line} {region_line} {meta_line} {quality_line} {file_line} {tags_line} {overview_block} {overview} {series_name} {episode_info} {year} {rating} {time} {quality} {video_codec}",
			},
			{
				"key":         "library_new_item",
				"label":       "✏️ 自定义·电影入库",
				"type":        "textarea",
				"placeholder": "选择「自定义」风格后生效。可用变量：{card_title} {divider_line} {rating_line} {genre_line} {region_line} {meta_line} {quality_line} {file_line} {tags_line} {overview_block} {overview} {title} {year} {rating} {library}",
			},
			{
				"key":             "transfer_complete",
				"label":           "✏️ 自定义·转存入库",
				"type":            "textarea",
				"placeholder":     "选择「自定义」风格后生效。可用变量：{media_icon} {title} {year} {rating} {quality} {source} {folder} {time} {overview}",
				"variable_groups": notifyTransferVariableGroups(),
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

	case "temp_account":
		raw = []map[string]any{
			{
				"key":         "password_length",
				"label":       "密码长度",
				"type":        "number",
				"placeholder": "12",
				"hint":        "随机密码长度，默认12位",
			},
			{
				"key":   "notify_enabled",
				"label": "启用通知",
				"type":  "toggle",
				"hint":  "开启后，插件运行状态会发送到全局通知",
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
