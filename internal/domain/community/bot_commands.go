package community

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"math/big"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"mediahub-go/internal/gateway/emby"
	"mediahub-go/internal/gateway/telegram"
)

func botRandInt(min, max int) int {
	if max <= min {
		return min
	}
	n, err := rand.Int(rand.Reader, big.NewInt(int64(max-min+1)))
	if err != nil {
		return min
	}
	return min + int(n.Int64())
}

func formatBotDuration(seconds int64) string {
	if seconds <= 0 {
		return "0 分钟"
	}
	minutes := seconds / 60
	if minutes < 1 {
		return fmt.Sprintf("%d 秒", seconds)
	}
	h := minutes / 60
	m := minutes % 60
	if h > 0 {
		return fmt.Sprintf("%d 小时 %d 分钟", h, m)
	}
	return fmt.Sprintf("%d 分钟", m)
}

func botInlineKeyboard(rows ...[]map[string]any) map[string]any {
	return map[string]any{"inline_keyboard": rows}
}

func botButton(text, data string) map[string]any {
	return map[string]any{"text": text, "callback_data": data}
}

func botCancelKeyboard() map[string]any {
	return botInlineKeyboard([]map[string]any{botButton("❌ 取消", "ub_cancel_state")})
}

func (s *Service) botHelpText(cfg map[string]any, tgUserID string, from *telegram.IncomingUser) string {
	var b strings.Builder
	name := ""
	if from != nil {
		name = from.DisplayName()
	}
	b.WriteString("🤖 <b>MediaHub 机器人</b>\n")
	if name != "" {
		b.WriteString("👋 " + html.EscapeString(name) + "，你想做什么？\n")
	}
	b.WriteString("━━━━━━━━━━━━\n")

	b.WriteString("👤 <b>账号</b>\n")
	b.WriteString("/bind <i>用户名 密码</i> · 绑定媒体账号\n")
	b.WriteString("/unbind · 解除绑定\n")
	b.WriteString("/profile · 个人中心\n")
	b.WriteString("/password · 修改密码\n")
	b.WriteString("/register · 注册新账号　/code · 注册码　/renew · 续期码\n\n")

	b.WriteString("🎬 <b>观看</b>\n")
	b.WriteString("/history · 最近观看　/stats · 观看统计\n")
	b.WriteString("/server · 服务器状态　/library · 媒体库统计\n")
	b.WriteString("/bind115 · 115 绑定状态\n\n")

	b.WriteString("🎟 <b>求片</b>\n")
	b.WriteString("/request <i>剧名</i> · 提交求片　/myrequests · 我的求片\n")

	if s.botIsAdmin(tgUserID, cfg) {
		b.WriteString("\n🛠 <b>管理员</b>\n")
		b.WriteString("/check · 连通性检查　/search <i>关键词</i> · 搜索\n")
		b.WriteString("/now · 正在播放　/latest · 最近入库　/recent · 最近播放\n")
		b.WriteString("/calendar · 今日更新　/weekly /monthly /yearly · 统计\n")
		b.WriteString("/whois <i>用户</i> · 用户信息　/emby_restart · 重启媒体服务器\n")
	}
	return b.String()
}

// botHelpCategory renders one help section, used by the menu buttons.
func (s *Service) botHelpCategory(cfg map[string]any, tgUserID, category string) string {
	switch category {
	case "account":
		return "👤 <b>账号</b>\n━━━━━━━━━━━━\n" +
			"/bind <i>用户名 密码</i>\n　绑定你的媒体账号，绑定后才能使用观看/求片功能\n\n" +
			"/unbind\n　解除当前绑定\n\n" +
			"/profile\n　查看账号状态、有效期与最近观看\n\n" +
			"/password\n　修改媒体账号密码（新密码至少 8 位）\n\n" +
			"/register · /code · /renew\n　自助注册账号 / 使用注册码 / 续期码"
	case "watch":
		return "🎬 <b>观看</b>\n━━━━━━━━━━━━\n" +
			"/history [页码]\n　最近观看，按最近播放排序\n\n" +
			"/stats\n　本月与总计观看统计\n\n" +
			"/server\n　媒体服务器线路与响应速度\n\n" +
			"/library\n　媒体库电影/剧集/集数统计\n\n" +
			"/bind115\n　查看 115 网盘绑定状态"
	case "request":
		return "🎟 <b>求片</b>\n━━━━━━━━━━━━\n" +
			"/request <i>剧名</i>\n　提交求片，支持一次提交多个（用空格分隔）\n\n" +
			"/myrequests\n　查看我提交的求片进度"
	case "admin":
		if !s.botIsAdmin(tgUserID, cfg) {
			return "🔒 该分类仅管理员可用。"
		}
		return "🛠 <b>管理员</b>\n━━━━━━━━━━━━\n" +
			"/check · 服务器/数据库/机器人连通性\n" +
			"/search <i>关键词</i> · 搜索影视\n" +
			"/now · 正在播放的会话\n" +
			"/latest · 最近入库　/recent · 最近播放\n" +
			"/calendar · 今日更新\n" +
			"/weekly · /monthly · /yearly · 周期统计\n" +
			"/whois <i>用户</i> · 用户信息\n" +
			"/emby_restart · 重启媒体服务器"
	}
	return s.botHelpText(cfg, tgUserID, nil)
}

// botMainKeyboard is the home menu shown under /start, /help and every
// category card. Buttons navigate between levels; leaf actions either run a
// command or explain its usage.
func (s *Service) botMainKeyboard(cfg map[string]any, tgUserID string) map[string]any {
	rows := [][]map[string]any{
		{botButton("👤 账号", "menu:acct"), botButton("🎬 观看", "menu:watch")},
		{botButton("🎟 求片", "menu:req"), botButton("📋 全部命令", "help:all")},
	}
	if s.botIsAdmin(tgUserID, cfg) {
		rows[1] = append(rows[1], botButton("🛠 管理", "menu:admin"))
	}
	if portal := s.botPortalURL(cfg); portal != "" {
		rows = append(rows, []map[string]any{{"text": "🌐 用户中心", "url": portal}})
	}
	return botInlineKeyboard(rows...)
}

// botMenuKeyboard returns the buttons for one category card.
func (s *Service) botMenuKeyboard(cfg map[string]any, tgUserID, category string) map[string]any {
	back := botButton("🔙 返回", "menu:main")
	switch category {
	case "acct":
		return botInlineKeyboard(
			[]map[string]any{botButton("👤 个人中心", "run:profile"), botButton("🔑 修改密码", "run:password")},
			[]map[string]any{botButton("🔗 绑定账号", "run:bind"), botButton("⛔ 解除绑定", "run:unbind")},
			[]map[string]any{botButton("🆕 注册", "run:register"), botButton("🎟 注册码", "run:code"), botButton("📅 续期码", "run:renew")},
			[]map[string]any{back},
		)
	case "watch":
		return botInlineKeyboard(
			[]map[string]any{botButton("🕘 最近观看", "run:history"), botButton("📊 观看统计", "run:stats")},
			[]map[string]any{botButton("📚 媒体库", "run:library"), botButton("☁️ 115 绑定", "run:bind115")},
			[]map[string]any{botButton("📡 服务器", "run:server")},
			[]map[string]any{back},
		)
	case "req":
		return botInlineKeyboard(
			[]map[string]any{botButton("🎟 求片", "run:request"), botButton("📋 我的求片", "run:myrequests")},
			[]map[string]any{back},
		)
	case "admin":
		if !s.botIsAdmin(tgUserID, cfg) {
			return botInlineKeyboard([]map[string]any{back})
		}
		return botInlineKeyboard(
			[]map[string]any{botButton("🩺 连通性", "run:check"), botButton("▶️ 正在播放", "run:now")},
			[]map[string]any{botButton("🆕 最近入库", "run:latest"), botButton("🕘 最近播放", "run:recent")},
			[]map[string]any{botButton("📅 今日更新", "run:calendar"), botButton("🔍 搜索", "run:search")},
			[]map[string]any{botButton("📈 本周", "run:weekly"), botButton("📈 本月", "run:monthly"), botButton("📈 年度", "run:yearly")},
			[]map[string]any{botButton("👤 用户信息", "run:whois"), botButton("♻️ 重启媒体服务器", "run:emby_restart")},
			[]map[string]any{back},
		)
	}
	return s.botMainKeyboard(cfg, tgUserID)
}

// botAllCommandsKeyboard exposes every bot command as a button, grouped by
// section. It is used by /help so no command needs to be typed manually.
func (s *Service) botAllCommandsKeyboard(cfg map[string]any, tgUserID string) map[string]any {
	rows := [][]map[string]any{
		{botButton("👤 个人中心", "run:profile"), botButton("🔗 绑定账号", "run:bind"), botButton("⛔ 解除绑定", "run:unbind")},
		{botButton("🔑 修改密码", "run:password"), botButton("🆕 注册", "run:register"), botButton("🎟 注册码", "run:code"), botButton("📅 续期码", "run:renew")},
		{botButton("🕘 最近观看", "run:history"), botButton("📊 观看统计", "run:stats"), botButton("📚 媒体库", "run:library")},
		{botButton("📡 服务器", "run:server"), botButton("☁️ 115 绑定", "run:bind115"), botButton("🎟 求片", "run:request"), botButton("📋 我的求片", "run:myrequests")},
	}
	if s.botIsAdmin(tgUserID, cfg) {
		rows = append(rows,
			[]map[string]any{botButton("🩺 连通性", "run:check"), botButton("🔍 搜索", "run:search"), botButton("▶️ 正在播放", "run:now")},
			[]map[string]any{botButton("🆕 最近入库", "run:latest"), botButton("🕘 最近播放", "run:recent"), botButton("📅 今日更新", "run:calendar")},
			[]map[string]any{botButton("📈 本周", "run:weekly"), botButton("📈 本月", "run:monthly"), botButton("📈 年度", "run:yearly")},
			[]map[string]any{botButton("👤 用户信息", "run:whois"), botButton("♻️ 重启媒体服务器", "run:emby_restart")},
		)
	}
	last := []map[string]any{botButton("🏠 主菜单", "menu:main"), botButton("❓ 帮助", "help:all")}
	if portal := s.botPortalURL(cfg); portal != "" {
		last = append(last, map[string]any{"text": "🌐 用户中心", "url": portal})
	}
	rows = append(rows, last)
	return botInlineKeyboard(rows...)
}

// botCommandHint explains how to use a command that needs arguments.
func botCommandHint(cmd string) string {
	switch cmd {
	case "bind":
		return "🔗 <b>绑定账号</b>\n\n发送：<code>/bind 用户名 密码</code>\n\n绑定后才能使用观看、求片等功能。"
	case "code":
		return "🎟 <b>注册码</b>\n\n发送：<code>/code 你的注册码</code>\n\n注册码由管理员发放，用完即失效。"
	case "renew":
		return "📅 <b>续期码</b>\n\n发送：<code>/renew 你的续期码</code>\n\n续期码会给账号延长有效期。"
	case "request":
		return "🎟 <b>求片</b>\n\n发送：<code>/request 剧名</code>\n\n可以一次提交多个，用空格分开。"
	case "search":
		return "🔍 <b>搜索</b>\n\n发送：<code>/search 关键词</code>"
	case "whois":
		return "👤 <b>用户信息</b>\n\n发送：<code>/whois 用户名</code>"
	}
	return "发送 <code>/" + cmd + "</code> 使用该功能。"
}

// cmdBotStart renders the home card. It intentionally shows a compact summary
// plus category buttons instead of the full command list (that is /help).
func (s *Service) cmdBotStart(ctx context.Context, api BotTelegramAPI, cfg map[string]any, msg *telegram.IncomingMessage, c botCommandContext) {
	const sep = "━━━━━━━━━━━━━━━━"
	var sb strings.Builder
	sb.WriteString("🤖 <b>MediaHub</b>\n")

	b, _ := s.botBinding(ctx, c.TGUserID)
	if b == nil || strings.TrimSpace(b.EmbyUserID) == "" {
		name := ""
		if msg.From != nil {
			name = msg.From.DisplayName()
		}
		if name != "" {
			sb.WriteString("👋 " + html.EscapeString(name) + "\n")
		}
		sb.WriteString(sep + "\n")
		sb.WriteString("还没有绑定账号。\n")
		sb.WriteString("发送 <code>/bind 用户名 密码</code> 绑定，或 <code>/register</code> 注册。")
		s.botReply(ctx, api, msg, sb.String(), s.botMainKeyboard(cfg, c.TGUserID))
		return
	}

	expiry := s.botUserExpiry(ctx, b.EmbyUserID)
	if mediaExpiry, ok := s.botMediaServerExpiry(ctx, b.EmbyUsername); ok {
		expiry = mediaExpiry
	}
	expiryText := firstNonEmptyStr(expiry, "未设置")
	status := "✅ 正常"
	if expiry != "" {
		if exp := parseBotDate(expiry); !exp.IsZero() && exp.Before(s.nowFn().In(time.Local)) {
			status = "❌ 已过期 (" + expiry + ")"
		} else if !exp.IsZero() {
			days := int(exp.Sub(s.nowFn().In(time.Local)).Hours() / 24)
			if days >= 0 {
				status += fmt.Sprintf("（剩余 %d 天）", days)
			}
		}
	}
	sb.WriteString(sep + "\n")
	sb.WriteString("📛 用户名：<b>" + html.EscapeString(b.EmbyUsername) + "</b>\n")
	sb.WriteString("🆔 用户 ID：<code>" + html.EscapeString(strings.TrimSpace(b.EmbyUserID)) + "</code>\n")
	sb.WriteString("📅 服务器绑定时间：" + html.EscapeString(firstNonEmptyStr(b.BoundAt, "未知")) + "\n")
	sb.WriteString("🔰 账号状态：" + status + "\n")
	sb.WriteString("⏳ 有效期至：" + html.EscapeString(expiryText) + "\n")

	body := make([]string, 0, 6)
	if movies, episodes, ok := s.botWatchedCounts(ctx, b.EmbyUsername); ok && (movies > 0 || episodes > 0) {
		body = append(body, fmt.Sprintf("🎞 电影 <b>%d</b> 部 · 📺 剧集 <b>%d</b> 集", movies, episodes))
	}
	if now := s.botUserNowPlaying(ctx, b.EmbyUsername); now != "" {
		body = append(body, "▶️ 正在播放："+html.EscapeString(now))
	}
	if s.botAnalytics != nil {
		if items, total, err := s.botAnalytics.BotHistory(ctx, b.EmbyUserID, b.EmbyUsername, 1, 0); err == nil {
			if len(items) > 0 {
				body = append(body, "📺 最后播放："+html.EscapeString(items[0].ItemName))
			}
			if total > 0 && len(items) > 0 && items[0].Source != "fbz" {
				body = append(body, fmt.Sprintf("🎬 播放记录 <b>%d</b> 条", total))
			}
		}
	}
	if mediaUserID := s.botMediaServerUserID(ctx, b.EmbyUsername); mediaUserID != "" {
		if watched := s.botWatchSeconds(ctx, mediaUserID); watched > 0 {
			body = append(body, "⏱ 观看时长："+formatBotDuration(watched))
		}
	}
	if len(body) > 0 {
		sb.WriteString(sep + "\n")
		sb.WriteString(strings.Join(body, "\n") + "\n")
		sb.WriteString(sep)
	}
	s.botReply(ctx, api, msg, sb.String(), s.botMainKeyboard(cfg, c.TGUserID))
}

// botUserNowPlaying returns a short "正在播放" summary for one media-server
// user, or "" when nothing is playing.
func (s *Service) botUserNowPlaying(ctx context.Context, username string) string {
	if s == nil || s.botEmby == nil || !s.botEmby.Configured() {
		return ""
	}
	name := strings.TrimSpace(username)
	if name == "" {
		return ""
	}
	sessions, err := s.botEmby.GetActiveSessions(ctx)
	if err != nil {
		return ""
	}
	parts := make([]string, 0, 2)
	for _, it := range sessions {
		if it.NowPlayingItem == nil {
			continue
		}
		if !strings.EqualFold(strings.TrimSpace(it.UserName), name) {
			continue
		}
		item := strings.TrimSpace(it.NowPlayingItem.Name)
		if sn := strings.TrimSpace(it.NowPlayingItem.SeriesName); sn != "" {
			item = sn + " - " + item
		}
		if item == "" {
			continue
		}
		prefix := ""
		if it.PlayState != nil {
			if it.PlayState.IsPaused {
				prefix = "⏸ "
			}
			if it.NowPlayingItem.RunTimeTicks > 0 {
				pct := int(it.PlayState.PositionTicks * 100 / it.NowPlayingItem.RunTimeTicks)
				if pct < 0 {
					pct = 0
				}
				if pct > 100 {
					pct = 100
				}
				item = fmt.Sprintf("%s (%d%%)", item, pct)
			}
		}
		parts = append(parts, prefix+item)
	}
	if len(parts) == 0 {
		return ""
	}
	return strings.Join(parts, "、")
}

// cmdBotHelp sends the complete command reference.
func (s *Service) cmdBotHelp(ctx context.Context, api BotTelegramAPI, cfg map[string]any, msg *telegram.IncomingMessage, c botCommandContext) {
	text := s.botHelpText(cfg, c.TGUserID, msg.From)
	if b, _ := s.botBinding(ctx, c.TGUserID); b != nil {
		text = fmt.Sprintf("✅ 已绑定账号：<b>%s</b>\n\n", html.EscapeString(b.EmbyUsername)) + text
	}
	s.botReply(ctx, api, msg, text, s.botAllCommandsKeyboard(cfg, c.TGUserID))
}

func (s *Service) botRequireBinding(ctx context.Context, api BotTelegramAPI, msg *telegram.IncomingMessage, c botCommandContext) (*TGBinding, bool) {
	b, err := s.botBinding(ctx, c.TGUserID)
	if err != nil {
		s.botReply(ctx, api, msg, "❌ 读取绑定信息失败，请稍后重试。", nil)
		return nil, false
	}
	if b == nil || strings.TrimSpace(b.EmbyUserID) == "" {
		if c.IsGroup {
			s.botReply(ctx, api, msg, "❌ 请先私聊机器人发送 /bind 用户名 密码 绑定账号后再使用。", nil)
		} else {
			s.botReply(ctx, api, msg, "❌ 你还没有绑定账号。\n\n发送 <code>/bind 用户名 密码</code> 绑定媒体账号。", nil)
		}
		return nil, false
	}
	return b, true
}

func (s *Service) botVerifyBindingAlive(ctx context.Context, api BotTelegramAPI, msg *telegram.IncomingMessage, b *TGBinding) bool {
	if s.botMediaUserExists(ctx, b) {
		return true
	}
	_ = s.botDeleteBinding(ctx, b.TGUserID)
	s.botReply(ctx, api, msg, "⚠️ 你的媒体账号已被管理员删除，绑定已自动解除。请联系管理员。", nil)
	return false
}

// ---------------- Account Binding ----------------

func (s *Service) cmdBotBind(ctx context.Context, api BotTelegramAPI, cfg map[string]any, msg *telegram.IncomingMessage, c botCommandContext) {
	if c.IsGroup {
		s.botReply(ctx, api, msg, "请私聊机器人使用 /bind 绑定账号。", nil)
		return
	}
	if existing, _ := s.botBinding(ctx, c.TGUserID); existing != nil && strings.TrimSpace(existing.EmbyUserID) != "" {
		s.botReply(ctx, api, msg, fmt.Sprintf("✅ 你已经绑定了账号 <b>%s</b>。\n\n如需更换账号，请先发送 /unbind 解除绑定。", html.EscapeString(existing.EmbyUsername)), nil)
		return
	}
	args := strings.TrimSpace(c.Args)
	if args == "" {
		s.setBotState(c.TGUserID, "bind_input", nil)
		s.botReply(ctx, api, msg, "📝 <b>绑定账号</b>\n\n请直接发送 <code>用户名 密码</code>（用空格隔开），例如：<code>zhangsan mypassword</code>", botCancelKeyboard())
		return
	}
	idx := strings.IndexAny(args, " \t")
	if idx <= 0 || strings.TrimSpace(args[idx+1:]) == "" {
		s.botReply(ctx, api, msg, "❌ 请同时输入密码：<code>/bind 用户名 密码</code>", nil)
		return
	}
	username := strings.TrimSpace(args[:idx])
	password := strings.TrimSpace(args[idx+1:])
	if s.botEmby == nil || !s.botEmby.Configured() {
		s.botReply(ctx, api, msg, "❌ 媒体服务器尚未配置，暂时无法绑定。", nil)
		return
	}
	auth, err := s.botEmby.AuthenticateByName(ctx, username, password)
	if err != nil || auth == nil || strings.TrimSpace(auth.User.ID) == "" {
		s.botReply(ctx, api, msg, "❌ 用户名或密码错误，请检查后重试。", nil)
		return
	}
	displayName := strings.TrimSpace(auth.User.Name)
	if displayName == "" {
		displayName = username
	}
	canonicalID := s.botCanonicalUserID(ctx, displayName, auth.User.ID)
	binding := TGBinding{
		TGUserID:      c.TGUserID,
		EmbyUserID:    canonicalID,
		EmbyUsername:  displayName,
		TGUsername:    c.TGUsername,
		TGDisplayName: c.TGDisplay,
		NotifyEnabled: true,
		BoundAt:       formatSQLiteClock(s.nowFn()),
	}
	if err := s.botUpsertBinding(ctx, binding); err != nil {
		s.botReply(ctx, api, msg, "❌ 绑定失败，请稍后重试。", nil)
		return
	}
	// 与媒体服务器共用同一份 TG 绑定：FBZ 侧也记录该用户的 Telegram ID。
	s.syncBotBindingToMediaServer(ctx, canonicalID, c.TGUserID)
	s.botReply(ctx, api, msg, fmt.Sprintf("✅ <b>绑定成功！</b>\n\n👤 媒体账号：<b>%s</b>\n\n发送 /profile 查看个人中心。", html.EscapeString(displayName)), nil)
}

func (s *Service) botCanonicalUserID(ctx context.Context, username, fallbackID string) string {
	username = strings.TrimSpace(username)
	if s.store.hasSQL() && username != "" {
		var uid string
		if err := s.store.reader.QueryRowContext(ctx, `
			SELECT user_id FROM point_logs WHERE lower(username) = lower(?) AND COALESCE(username,'') <> ''
			ORDER BY id DESC LIMIT 1`, username).Scan(&uid); err == nil && strings.TrimSpace(uid) != "" {
			return strings.TrimSpace(uid)
		}
	}
	if existing, _ := s.botFindBindingByUsername(ctx, username); existing != nil && strings.TrimSpace(existing.EmbyUserID) != "" {
		return existing.EmbyUserID
	}
	return strings.TrimSpace(fallbackID)
}

// syncBotBindingToMediaServer mirrors a Telegram binding into the media server
// (FBZ stores it as the user's telegramUserId) so both sides share one record.
// Failures are logged, never surfaced to the user.
func (s *Service) syncBotBindingToMediaServer(ctx context.Context, userID, tgUserID string) {
	if s == nil || s.botEmby == nil || !s.botEmby.Configured() {
		return
	}
	updater, ok := s.botEmby.(interface {
		UpdateHostingTelegramUserID(ctx context.Context, userID, tgUserID string) error
	})
	if !ok {
		return
	}
	if strings.TrimSpace(userID) == "" {
		return
	}
	if err := updater.UpdateHostingTelegramUserID(ctx, userID, tgUserID); err != nil && s.logger != nil {
		s.logger.WarnRateLimited(ctx, "bot:tg-binding:mirror", "同步 Telegram 绑定到媒体服务器失败", "user_id", userID, "error", err.Error())
	}
}

func (s *Service) cmdBotUnbind(ctx context.Context, api BotTelegramAPI, cfg map[string]any, msg *telegram.IncomingMessage, c botCommandContext) {
	if c.IsGroup {
		s.botReply(ctx, api, msg, "请私聊机器人解除绑定。", nil)
		return
	}
	b, _ := s.botBinding(ctx, c.TGUserID)
	if b == nil {
		s.botReply(ctx, api, msg, "ℹ️ 你当前没有绑定账号。", nil)
		return
	}
	if err := s.botDeleteBinding(ctx, c.TGUserID); err != nil {
		s.botReply(ctx, api, msg, "❌ 解绑失败，请稍后重试。", nil)
		return
	}
	// 同步清除媒体服务器上的 Telegram 绑定，保持两边一致。
	s.syncBotBindingToMediaServer(ctx, b.EmbyUserID, "")
	s.botReply(ctx, api, msg, fmt.Sprintf("✅ 已解除与 <b>%s</b> 的绑定。", html.EscapeString(b.EmbyUsername)), nil)
}

// botWatchedCounts returns how many movies and episodes the user has watched,
// read live from the media server. ok=false when the server cannot answer.
func (s *Service) botWatchedCounts(ctx context.Context, username string) (int, int, bool) {
	if s == nil || s.botEmby == nil || !s.botEmby.Configured() {
		return 0, 0, false
	}
	counter, ok := s.botEmby.(interface {
		CountPlayedItems(ctx context.Context, userID, itemTypes string) (int, error)
	})
	if !ok {
		return 0, 0, false
	}
	userID := s.botMediaServerUserID(ctx, username)
	if userID == "" {
		return 0, 0, false
	}
	var movies, episodes int
	var mErr, eErr error
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		movies, mErr = counter.CountPlayedItems(ctx, userID, "Movie")
	}()
	go func() {
		defer wg.Done()
		episodes, eErr = counter.CountPlayedItems(ctx, userID, "Episode")
	}()
	wg.Wait()
	if mErr != nil && eErr != nil {
		return 0, 0, false
	}
	return movies, episodes, true
}

// botMediaServerUserID resolves the media server's user id for a username.
func (s *Service) botMediaServerUserID(ctx context.Context, username string) string {
	if s == nil || s.botEmby == nil || !s.botEmby.Configured() {
		return ""
	}
	name := strings.TrimSpace(username)
	if name == "" {
		return ""
	}
	users, err := s.botUsers(ctx)
	if err != nil {
		return ""
	}
	for _, u := range users {
		if strings.EqualFold(strings.TrimSpace(u.Name), name) {
			return u.ID
		}
	}
	return ""
}

// botMediaServerExpiry reads the account expiry from the media server. The
// boolean is false when the server is unavailable, so callers fall back to the
// local record. A nil expiresAt means a permanent account.
func (s *Service) botMediaServerExpiry(ctx context.Context, username string) (string, bool) {
	if s == nil || s.botEmby == nil || !s.botEmby.Configured() {
		return "", false
	}
	name := strings.TrimSpace(username)
	if name == "" {
		return "", false
	}
	reader, ok := s.botEmby.(interface {
		GetHostingProfile(ctx context.Context, userID string) (*emby.HostingProfile, error)
	})
	if !ok {
		return "", false
	}
	users, err := s.botUsers(ctx)
	if err != nil {
		return "", false
	}
	userID := ""
	for _, u := range users {
		if strings.EqualFold(strings.TrimSpace(u.Name), name) {
			userID = u.ID
			break
		}
	}
	if userID == "" {
		return "", false
	}
	profile, pErr := reader.GetHostingProfile(ctx, userID)
	if pErr != nil || profile == nil {
		return "", false
	}
	if profile.ExpiresAt == nil || strings.TrimSpace(*profile.ExpiresAt) == "" {
		return "永久", true
	}
	value := strings.TrimSpace(*profile.ExpiresAt)
	if t, parseErr := time.Parse(time.RFC3339, value); parseErr == nil {
		return t.In(time.Local).Format("2006-01-02"), true
	}
	return value, true
}

func (s *Service) cmdBotProfile(ctx context.Context, api BotTelegramAPI, cfg map[string]any, msg *telegram.IncomingMessage, c botCommandContext) {
	b, ok := s.botRequireBinding(ctx, api, msg, c)
	if !ok {
		return
	}
	if !s.botVerifyBindingAlive(ctx, api, msg, b) {
		return
	}
	expiry := s.botUserExpiry(ctx, b.EmbyUserID)
	if mediaExpiry, ok := s.botMediaServerExpiry(ctx, b.EmbyUsername); ok {
		expiry = mediaExpiry
	}
	var plays int
	var duration int64
	var lastItem, lastDate string
	fromMediaServer := false
	if s.botAnalytics != nil {
		if items, total, err := s.botAnalytics.BotHistory(ctx, b.EmbyUserID, b.EmbyUsername, 500, 0); err == nil {
			plays = total
			if len(items) > 0 {
				lastItem = items[0].ItemName
				lastDate = items[0].Date
				fromMediaServer = items[0].Source == "fbz"
			}
			for _, it := range items {
				duration += it.Duration
			}
		}
	}
	status := "✅ 正常"
	if expiry != "" {
		if exp := parseBotDate(expiry); !exp.IsZero() && exp.Before(s.nowFn().In(time.Local)) {
			status = "❌ 已过期 (" + expiry + ")"
		} else if !exp.IsZero() {
			days := int(exp.Sub(s.nowFn().In(time.Local)).Hours() / 24)
			if days >= 0 {
				status += fmt.Sprintf("（剩余 %d 天）", days)
			}
		}
	}
	var sb strings.Builder
	sb.WriteString("👤 <b>个人中心</b>\n━━━━━━━━━━━━━━━━\n")
	sb.WriteString("📛 <b>用户名：</b><code>" + html.EscapeString(b.EmbyUsername) + "</code>\n")
	sb.WriteString("🆔 <b>用户 ID：</b><code>" + html.EscapeString(shortBotID(b.EmbyUserID)) + "</code>\n")
	sb.WriteString("📅 <b>绑定时间：</b>" + html.EscapeString(firstNonEmptyStr(b.BoundAt, "未知")) + "\n")
	sb.WriteString("🔰 <b>账号状态：</b>" + status + "\n")
	sb.WriteString("━━━━━━━━━━━━━━━━\n")
	sb.WriteString("⏳ <b>有效期至：</b>" + html.EscapeString(firstNonEmptyStr(expiry, "未设置")) + "\n")
	sb.WriteString("━━━━━━━━━━━━━━━━\n")
	if fromMediaServer {
		if movies, episodes, ok := s.botWatchedCounts(ctx, b.EmbyUsername); ok {
			sb.WriteString(fmt.Sprintf("🎞 <b>已看电影：</b>%d 部\n", movies))
			sb.WriteString(fmt.Sprintf("📺 <b>已看剧集：</b>%d 集\n", episodes))
		}
		if mediaUserID := s.botMediaServerUserID(ctx, b.EmbyUsername); mediaUserID != "" {
			if watched := s.botWatchSeconds(ctx, mediaUserID); watched > 0 {
				duration = watched
			}
		}
		sb.WriteString(fmt.Sprintf("🎬 <b>已看条目：</b>%d 部/集\n", plays))
		if duration > 0 {
			sb.WriteString(fmt.Sprintf("⏱ <b>观看时长：</b>%s\n", formatBotDuration(duration)))
		}
	} else {
		sb.WriteString(fmt.Sprintf("🎬 <b>播放次数：</b>%d 次\n", plays))
		if duration > 0 {
			sb.WriteString(fmt.Sprintf("⏱ <b>观看时长：</b>%s\n", formatBotDuration(duration)))
		}
	}
	if lastItem != "" {
		if lastDate != "" {
			sb.WriteString(fmt.Sprintf("📺 <b>最后播放：</b>%s (%s)\n", html.EscapeString(lastItem), html.EscapeString(lastDate)))
		} else {
			sb.WriteString(fmt.Sprintf("📺 <b>最后播放：</b>%s\n", html.EscapeString(lastItem)))
		}
	}
	sb.WriteString("━━━━━━━━━━━━━━━━")
	markup := botInlineKeyboard([]map[string]any{
		botButton("🔙 主菜单", "ub_menu"),
	})
	s.botReply(ctx, api, msg, sb.String(), markup)
}

func shortBotID(id string) string {
	id = strings.TrimSpace(id)
	if len(id) > 12 {
		return id[:8] + "..."
	}
	return id
}

// ---------------- Points & Checkin ----------------

func (s *Service) cmdBotCheckin(ctx context.Context, api BotTelegramAPI, cfg map[string]any, msg *telegram.IncomingMessage, c botCommandContext) {
	b, ok := s.botRequireBinding(ctx, api, msg, c)
	if !ok {
		return
	}
	if !s.botVerifyBindingAlive(ctx, api, msg, b) {
		return
	}
	pcfg := s.botPointConfigs(ctx)
	if !cfgEnabled(pcfg, "enable_points", true) || !cfgEnabled(pcfg, "enable_bot_checkin", true) {
		s.botReply(ctx, api, msg, "❌ 签到功能未开启。", nil)
		return
	}
	res, bonus, err := s.legacyCheckinPerform(ctx, b.EmbyUserID, b.EmbyUsername, pcfg)
	if errors.Is(err, ErrAlreadyCheckedIn) && res != nil {
		s.botReply(ctx, api, msg, fmt.Sprintf("😊 今天已经签到过了，明天再来吧！\n\n🔥 连续签到：<b>%d</b> 天\n💰 当前余额：<b>%d</b> 积分", res.StreakCount, res.Balance), nil)
		return
	}
	if err != nil || res == nil {
		s.botReply(ctx, api, msg, "❌ 签到失败，请稍后重试。", nil)
		return
	}
	text := fmt.Sprintf("🎉 <b>签到成功！</b>\n\n🎲 获得 <b>%d</b> 积分", res.Reward-bonus)
	if bonus > 0 {
		text += fmt.Sprintf("\n🔥 连续签到 <b>%d</b> 天，额外奖励 <b>%d</b> 积分", res.StreakCount, bonus)
	}
	text += fmt.Sprintf("\n🔥 连续签到：<b>%d</b> 天\n💰 当前余额：<b>%d</b> 积分", res.StreakCount, res.Balance)
	if c.IsGroup {
		text = fmt.Sprintf("🎉 <b>%s</b> 签到成功！\n\n", html.EscapeString(b.EmbyUsername)) + text
	}
	s.botReply(ctx, api, msg, text, botInlineKeyboard([]map[string]any{
		botButton("🏪 去商城逛逛", "ub_menu"),
	}))
}
func (s *Service) cmdBotPoints(ctx context.Context, api BotTelegramAPI, cfg map[string]any, msg *telegram.IncomingMessage, c botCommandContext) {
	b, ok := s.botRequireBinding(ctx, api, msg, c)
	if !ok {
		return
	}
	if !s.botVerifyBindingAlive(ctx, api, msg, b) {
		return
	}
	balance := s.botUserPoints(ctx, b.EmbyUserID)
	if c.IsGroup {
		s.botReply(ctx, api, msg, fmt.Sprintf("💰 <b>%s</b> 的积分余额：<b>%d</b>", html.EscapeString(b.EmbyUsername), balance), nil)
		return
	}
	markup := botInlineKeyboard([]map[string]any{
		botButton("✅ 签到", "ub_checkin"),
		botButton("🔙 主菜单", "ub_menu"),
	})
	s.botReply(ctx, api, msg, fmt.Sprintf("💰 <b>%s</b> 的积分余额：<b>%d</b>", html.EscapeString(b.EmbyUsername), balance), markup)
}

func (s *Service) cmdBotRank(ctx context.Context, api BotTelegramAPI, cfg map[string]any, msg *telegram.IncomingMessage, c botCommandContext) {
	pcfg := s.botPointConfigs(ctx)
	if !cfgEnabled(pcfg, "enable_bot_rank", true) {
		s.botReply(ctx, api, msg, "❌ 排行榜功能未开启。", nil)
		return
	}
	list, err := s.botPointRank(ctx, 10)
	if err != nil || len(list) == 0 {
		s.botReply(ctx, api, msg, "📭 暂无积分数据。", nil)
		return
	}
	allBindings, _ := s.botAllBindings(ctx)
	var sb strings.Builder
	sb.WriteString("🏆 <b>积分排行榜 Top 10</b>\n\n")
	for i, row := range list {
		name := anyToString(row["username"])
		if name == "" {
			name = "用户" + shortBotID(anyToString(row["user_id"]))
		}
		handle := ""
		for _, b := range allBindings {
			if strings.EqualFold(b.EmbyUserID, anyToString(row["user_id"])) && b.TGUsername != "" {
				handle = " @" + b.TGUsername
				break
			}
		}
		sb.WriteString(fmt.Sprintf("%d. <b>%s</b>%s - %d 积分\n", i+1, html.EscapeString(name), html.EscapeString(handle), anyToInt(row["points"], 0)))
	}
	s.botReply(ctx, api, msg, sb.String(), nil)
}

func (s *Service) cmdBotShop(ctx context.Context, api BotTelegramAPI, cfg map[string]any, msg *telegram.IncomingMessage, c botCommandContext) {
	b, ok := s.botRequireBinding(ctx, api, msg, c)
	if !ok {
		return
	}
	pcfg := s.botPointConfigs(ctx)
	if !cfgEnabled(pcfg, "enable_store", true) {
		s.botReply(ctx, api, msg, "❌ 积分商城未开启。", nil)
		return
	}
	var items []map[string]any
	if raw := strings.TrimSpace(pcfg["store_items"]); raw != "" {
		_ = jsonUnmarshalString(raw, &items)
	}
	if len(items) == 0 {
		s.botReply(ctx, api, msg, "🏪 积分商城暂无商品。", nil)
		return
	}
	balance := s.botUserPoints(ctx, b.EmbyUserID)
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("🏪 <b>积分商城</b>\n💰 你的余额：<b>%d</b> 积分\n\n", balance))
	var buttons []map[string]any
	for _, item := range items {
		id := anyToString(item["id"])
		name := firstNonEmptyStr(anyToString(item["name"]), id)
		cost := anyToInt(item["cost"], 0)
		desc := anyToString(item["desc"])
		sb.WriteString(fmt.Sprintf("• <b>%s</b> — %d 积分\n", html.EscapeString(name), cost))
		if desc != "" {
			sb.WriteString("  " + html.EscapeString(desc) + "\n")
		}
		if id != "" {
			buttons = append(buttons, botButton(fmt.Sprintf("🛒 %s (%d)", name, cost), "redeem:"+id))
		}
	}
	var markup any
	if len(buttons) > 0 {
		markup = botInlineKeyboard(buttons)
	}
	s.botReply(ctx, api, msg, sb.String(), markup)
}

func jsonUnmarshalString(raw string, dst any) error {
	return json.Unmarshal([]byte(raw), dst)
}

// ---------------- Transfer / Gift / Rob / PK ----------------

func (s *Service) parseBotTargetAndAmount(ctx context.Context, msg *telegram.IncomingMessage, args string) (target *TGBinding, displayName string, amount int, rest string, errMsg string) {
	// Reply target first.
	if msg.ReplyToMessage != nil && msg.ReplyToMessage.From != nil && !msg.ReplyToMessage.From.IsBot {
		tgID := strconv.FormatInt(msg.ReplyToMessage.From.ID, 10)
		if b, _ := s.botBinding(ctx, tgID); b != nil && strings.TrimSpace(b.EmbyUserID) != "" {
			target = b
			displayName = firstNonEmptyStr(b.EmbyUsername, b.TGDisplayName)
		}
		if amount, errMsg = parseBotAmount(args); errMsg == "" {
			return target, displayName, amount, "", ""
		}
		return nil, "", 0, "", errMsg
	}
	// Text mention entity.
	for _, ent := range msg.Entities {
		if ent.Type == "text_mention" && ent.User != nil {
			tgID := strconv.FormatInt(ent.User.ID, 10)
			if b, _ := s.botBinding(ctx, tgID); b != nil {
				rest := strings.TrimSpace(args)
				parts := strings.Fields(rest)
				amtStr := ""
				if len(parts) >= 2 {
					amtStr = parts[1]
				} else if len(parts) == 1 {
					amtStr = parts[0]
				}
				amount, errMsg = parseBotAmount(amtStr)
				if errMsg != "" {
					return nil, "", 0, "", errMsg
				}
				return b, firstNonEmptyStr(b.EmbyUsername, b.TGDisplayName), amount, "", ""
			}
		}
	}
	fields := strings.Fields(args)
	if len(fields) == 0 {
		return nil, "", 0, "", "请指定目标用户和积分数量"
	}
	targetToken := fields[0]
	amtStr := ""
	if len(fields) >= 2 {
		amtStr = fields[1]
	}
	amount, errMsg = parseBotAmount(amtStr)
	if errMsg != "" {
		return nil, "", 0, "", errMsg
	}
	uname := strings.TrimPrefix(strings.TrimSpace(targetToken), "@")
	if b, _ := s.botFindBindingByUsername(ctx, uname); b != nil && strings.TrimSpace(b.EmbyUserID) != "" {
		return b, firstNonEmptyStr(b.EmbyUsername, b.TGDisplayName, uname), amount, "", ""
	}
	if uid, name := s.botFindMediaUserByName(ctx, uname); uid != "" {
		return &TGBinding{EmbyUserID: uid, EmbyUsername: firstNonEmptyStr(name, uname)}, firstNonEmptyStr(name, uname), amount, "", ""
	}
	return nil, "", 0, "", fmt.Sprintf("未找到用户：%s\n\n💡 请确认对方已绑定机器人，或直接使用媒体账号用户名。", uname)
}

func parseBotAmount(raw string) (int, string) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, "❌ 积分必须是数字"
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n <= 0 {
		return 0, "❌ 积分必须是大于 0 的数字"
	}
	return n, ""
}

func (s *Service) cmdBotTransfer(ctx context.Context, api BotTelegramAPI, cfg map[string]any, msg *telegram.IncomingMessage, c botCommandContext) {
	s.cmdBotGivePoints(ctx, api, cfg, msg, c, true)
}

func (s *Service) cmdBotGift(ctx context.Context, api BotTelegramAPI, cfg map[string]any, msg *telegram.IncomingMessage, c botCommandContext) {
	s.cmdBotGivePoints(ctx, api, cfg, msg, c, false)
}

func (s *Service) cmdBotGivePoints(ctx context.Context, api BotTelegramAPI, cfg map[string]any, msg *telegram.IncomingMessage, c botCommandContext, isTransfer bool) {
	label := "赠送"
	cmdName := "/gift"
	enableKey := "enable_gift"
	if isTransfer {
		label = "转赠"
		cmdName = "/transfer"
		enableKey = "enable_transfer"
	}
	b, ok := s.botRequireBinding(ctx, api, msg, c)
	if !ok {
		return
	}
	if !s.botVerifyBindingAlive(ctx, api, msg, b) {
		return
	}
	pcfg := s.botPointConfigs(ctx)
	if !cfgEnabled(pcfg, "enable_points", true) || !cfgEnabled(pcfg, enableKey, true) {
		s.botReply(ctx, api, msg, fmt.Sprintf("❌ 积分%s功能未开启。", label), nil)
		return
	}
	if strings.TrimSpace(c.Args) == "" {
		s.botReply(ctx, api, msg, fmt.Sprintf("💡 使用方法：<code>%s @用户 积分</code>\n示例：<code>%s @张三 100</code>\n\n💡 也可以直接使用媒体账号用户名", cmdName, cmdName), nil)
		return
	}
	target, targetName, amount, _, errMsg := s.parseBotTargetAndAmount(ctx, msg, c.Args)
	if errMsg != "" || target == nil {
		s.botReply(ctx, api, msg, errMsg, nil)
		return
	}
	if strings.EqualFold(target.EmbyUserID, b.EmbyUserID) {
		s.botReply(ctx, api, msg, fmt.Sprintf("❌ 不能%s给自己。", label), nil)
		return
	}
	minV := cfgInt(pcfg, "transfer_min", 10)
	maxV := cfgInt(pcfg, "transfer_max", 1000)
	if !isTransfer {
		minV = cfgInt(pcfg, "gift_min", 1)
		maxV = cfgInt(pcfg, "gift_max", 100000)
	}
	if amount < minV || amount > maxV {
		s.botReply(ctx, api, msg, fmt.Sprintf("❌ %s金额需在 %d - %d 之间。", label, minV, maxV), nil)
		return
	}
	fee := 0
	if isTransfer {
		feeRate := cfgInt(pcfg, "transfer_fee_rate", 0)
		if feeRate > 0 {
			fee = amount * feeRate / 100
		}
	}
	balance := s.botUserPoints(ctx, b.EmbyUserID)
	if balance < amount+fee {
		s.botReply(ctx, api, msg, fmt.Sprintf("❌ 积分不足！当前积分：%d，需要：%d", balance, amount+fee), nil)
		return
	}
	if isTransfer {
		if _, err := s.botAddPoints(ctx, b.EmbyUserID, b.EmbyUsername, -(amount + fee), fmt.Sprintf("转赠给 %s (手续费 %d)", targetName, fee)); err != nil {
			s.botReply(ctx, api, msg, "❌ 转赠失败，请稍后重试。", nil)
			return
		}
		if _, err := s.botAddPoints(ctx, target.EmbyUserID, targetName, amount, fmt.Sprintf("收到 %s 转赠", b.EmbyUsername)); err != nil {
			_, _ = s.botAddPoints(ctx, b.EmbyUserID, b.EmbyUsername, amount+fee, fmt.Sprintf("%s失败退回", label))
			s.botReply(ctx, api, msg, "❌ 转赠失败，请稍后重试。", nil)
			return
		}
	} else {
		if err := s.botTransferPoints(ctx, b.EmbyUserID, b.EmbyUsername, target.EmbyUserID, targetName, amount, fmt.Sprintf("赠送积分给 %s", targetName), fmt.Sprintf("收到 %s 赠送", b.EmbyUsername)); err != nil {
			s.botReply(ctx, api, msg, "❌ 赠送失败，请稍后重试。", nil)
			return
		}
	}
	newBalance := s.botUserPoints(ctx, b.EmbyUserID)
	text := fmt.Sprintf("✅ <b>%s成功！</b>\n\n💰 已%s <b>%d</b> 积分给 <b>%s</b>", label, label, amount, html.EscapeString(targetName))
	if fee > 0 {
		text += fmt.Sprintf("\n💸 手续费：%d 积分", fee)
	}
	text += fmt.Sprintf("\n📊 余额：%d 积分", newBalance)
	s.botReply(ctx, api, msg, text, nil)
}

func (s *Service) cmdBotRob(ctx context.Context, api BotTelegramAPI, cfg map[string]any, msg *telegram.IncomingMessage, c botCommandContext) {
	b, ok := s.botRequireBinding(ctx, api, msg, c)
	if !ok {
		return
	}
	if !s.botVerifyBindingAlive(ctx, api, msg, b) {
		return
	}
	pcfg := s.botPointConfigs(ctx)
	if !cfgEnabled(pcfg, "enable_rob", false) {
		s.botReply(ctx, api, msg, "❌ 打劫功能未开启。", nil)
		return
	}
	if strings.TrimSpace(c.Args) == "" {
		s.botReply(ctx, api, msg, "💡 使用方法：<code>/rob @用户</code>\n示例：<code>/rob @张三</code>", nil)
		return
	}
	var target *TGBinding
	var targetName string
	if msg.ReplyToMessage != nil && msg.ReplyToMessage.From != nil && !msg.ReplyToMessage.From.IsBot {
		rtg := strconv.FormatInt(msg.ReplyToMessage.From.ID, 10)
		if rb, _ := s.botBinding(ctx, rtg); rb != nil && strings.TrimSpace(rb.EmbyUserID) != "" {
			target = rb
			targetName = firstNonEmptyStr(rb.EmbyUsername, rb.TGDisplayName)
		}
	}
	if target == nil {
		var parsedTarget *TGBinding
		var parsedName, errMsg string
		parsedTarget, parsedName, _, _, errMsg = s.parseBotTargetAndAmount(ctx, msg, c.Args)
		if parsedTarget != nil {
			target = parsedTarget
			targetName = parsedName
		}
		if errMsg != "" || target == nil {
			// /rob has no amount argument, parse target manually.
			fields := strings.Fields(c.Args)
			if len(fields) == 0 {
				s.botReply(ctx, api, msg, "❌ 请指定要打劫的用户。", nil)
				return
			}
			uname := strings.TrimPrefix(fields[0], "@")
			if tb, _ := s.botFindBindingByUsername(ctx, uname); tb != nil && strings.TrimSpace(tb.EmbyUserID) != "" {
				target = tb
				targetName = firstNonEmptyStr(tb.EmbyUsername, tb.TGDisplayName, uname)
			} else if uid, name := s.botFindMediaUserByName(ctx, uname); uid != "" {
				target = &TGBinding{EmbyUserID: uid, EmbyUsername: name}
				targetName = firstNonEmptyStr(name, uname)
			} else {
				s.botReply(ctx, api, msg, fmt.Sprintf("❌ 未找到用户：%s", html.EscapeString(uname)), nil)
				return
			}
		}
	}
	if strings.EqualFold(target.EmbyUserID, b.EmbyUserID) {
		s.botReply(ctx, api, msg, "❌ 不能打劫自己。", nil)
		return
	}
	attackerBalance := s.botUserPoints(ctx, b.EmbyUserID)
	victimBalance := s.botUserPoints(ctx, target.EmbyUserID)
	protect := cfgInt(pcfg, "rob_protect_threshold", 50)
	if attackerBalance < protect {
		s.botReply(ctx, api, msg, fmt.Sprintf("🛡️ 你的积分低于 %d，无法打劫他人。", protect), nil)
		return
	}
	if victimBalance < protect {
		s.botReply(ctx, api, msg, fmt.Sprintf("🛡️ 对方积分低于 %d，处于保护状态。", protect), nil)
		return
	}
	if s.store.hasSQL() {
		today := s.nowFn().In(time.Local).Format("2006-01-02")
		var myCount, victimCount int
		_ = s.store.reader.QueryRowContext(ctx, `SELECT COUNT(*) FROM point_rob_logs WHERE from_user_id = ? AND date(created_at,'localtime') = ?`, b.EmbyUserID, today).Scan(&myCount)
		_ = s.store.reader.QueryRowContext(ctx, `SELECT COUNT(*) FROM point_rob_logs WHERE to_user_id = ? AND date(created_at,'localtime') = ?`, target.EmbyUserID, today).Scan(&victimCount)
		if maxPerDay := cfgInt(pcfg, "rob_max_per_day", 5); maxPerDay > 0 && myCount >= maxPerDay {
			s.botReply(ctx, api, msg, fmt.Sprintf("❌ 今日打劫次数已达上限（%d 次）。", maxPerDay), nil)
			return
		}
		if maxRobbed := cfgInt(pcfg, "rob_max_be_robbed", 3); maxRobbed > 0 && victimCount >= maxRobbed {
			s.botReply(ctx, api, msg, fmt.Sprintf("❌ 对方今日已被打劫 %d 次，休息一下吧。", maxRobbed), nil)
			return
		}
		cooldownH := cfgInt(pcfg, "rob_cooldown_hours", 0)
		if cooldownH > 0 {
			var last string
			_ = s.store.reader.QueryRowContext(ctx, `SELECT COALESCE(created_at,'') FROM point_rob_logs WHERE from_user_id = ? AND to_user_id = ? ORDER BY id DESC LIMIT 1`, b.EmbyUserID, target.EmbyUserID).Scan(&last)
			if last != "" {
				if t, err := time.ParseInLocation("2006-01-02 15:04:05", last, time.Local); err == nil {
					wait := time.Duration(cooldownH)*time.Hour - time.Since(t)
					if wait > 0 {
						s.botReply(ctx, api, msg, fmt.Sprintf("❌ 冷却中，还需等待 %d 分钟。", int(wait.Minutes())+1), nil)
						return
					}
				}
			}
		}
	}
	successRate := cfgInt(pcfg, "rob_success_rate", 50)
	success := botRandInt(1, 100) <= successRate
	nowStr := formatSQLiteClock(s.nowFn())
	if success {
		minAmt := cfgInt(pcfg, "rob_min", 1)
		maxAmt := cfgInt(pcfg, "rob_max", 10)
		amount := botRandInt(minAmt, maxAmt)
		if amount > victimBalance {
			amount = victimBalance
		}
		if amount < 1 {
			amount = 1
		}
		if err := s.botTransferPoints(ctx, target.EmbyUserID, target.EmbyUsername, b.EmbyUserID, b.EmbyUsername, amount, fmt.Sprintf("被 %s 打劫", b.EmbyUsername), fmt.Sprintf("打劫 %s", target.EmbyUsername)); err != nil {
			s.botReply(ctx, api, msg, "❌ 打劫失败，请稍后重试。", nil)
			return
		}
		s.botInsertRobLog(ctx, b.EmbyUserID, b.EmbyUsername, target.EmbyUserID, target.EmbyUsername, amount, 1, 0, nowStr)
		newBalance := s.botUserPoints(ctx, b.EmbyUserID)
		s.botReply(ctx, api, msg, fmt.Sprintf("🎉 <b>打劫成功！</b>\n\n👤 从 <b>%s</b> 身上抢到 <b>%d</b> 积分\n💰 当前余额：<b>%d</b> 积分", html.EscapeString(targetName), amount, newBalance), nil)
		return
	}
	// Failed robbery: victim counterattacks.
	counterMin := cfgInt(pcfg, "rob_counter_min", 1)
	counterMax := cfgInt(pcfg, "rob_counter_max", 5)
	counter := botRandInt(counterMin, counterMax)
	if counter > attackerBalance {
		counter = attackerBalance
	}
	if counter < 0 {
		counter = 0
	}
	if counter > 0 {
		if err := s.botTransferPoints(ctx, b.EmbyUserID, b.EmbyUsername, target.EmbyUserID, target.EmbyUsername, counter, fmt.Sprintf("打劫 %s 失败被反杀", target.EmbyUsername), fmt.Sprintf("反杀 %s", b.EmbyUsername)); err != nil {
			counter = 0
		}
	}
	s.botInsertRobLog(ctx, b.EmbyUserID, b.EmbyUsername, target.EmbyUserID, target.EmbyUsername, 0, 0, counter, nowStr)
	text := fmt.Sprintf("😢 <b>打劫失败！</b>\n\n💥 被 <b>%s</b> 反杀，损失 <b>%d</b> 积分", html.EscapeString(targetName), counter)
	if counter == 0 {
		text = "😢 <b>打劫失败！</b>\n\n对方防守成功，你没有损失积分。"
	}
	s.botReply(ctx, api, msg, text, nil)
}

func (s *Service) botInsertRobLog(ctx context.Context, fromID, fromName, toID, toName string, amount int, success int, counter int, nowStr string) {
	if !s.store.hasSQL() {
		return
	}
	s.store.writeMu.Lock()
	defer s.store.writeMu.Unlock()
	_, _ = s.store.writer.ExecContext(ctx, `
		INSERT INTO point_rob_logs (from_user_id, from_user_name, to_user_id, to_user_name, amount, success, counter_amount, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, fromID, fromName, toID, toName, amount, success, counter, nowStr)
}

func (s *Service) cmdBotPK(ctx context.Context, api BotTelegramAPI, cfg map[string]any, msg *telegram.IncomingMessage, c botCommandContext) {
	b, ok := s.botRequireBinding(ctx, api, msg, c)
	if !ok {
		return
	}
	if !s.botVerifyBindingAlive(ctx, api, msg, b) {
		return
	}
	pcfg := s.botPointConfigs(ctx)
	if !cfgEnabled(pcfg, "enable_pk", false) {
		s.botReply(ctx, api, msg, "❌ PK 功能未开启。", nil)
		return
	}
	amount, errMsg := parseBotAmount(strings.TrimSpace(c.Args))
	if errMsg != "" {
		s.botReply(ctx, api, msg, "💡 使用方法：<code>/pk 积分</code>\n示例：<code>/pk 100</code>\n\n🎲 和机器人掷骰子比大小，赢了翻倍，输了扣分", nil)
		return
	}
	minV := cfgInt(pcfg, "pk_min", 10)
	maxV := cfgInt(pcfg, "pk_max", 500)
	if amount < minV || amount > maxV {
		s.botReply(ctx, api, msg, fmt.Sprintf("❌ PK 积分需在 %d - %d 之间。", minV, maxV), nil)
		return
	}
	if maxPerDay := cfgInt(pcfg, "pk_max_per_day", 10); maxPerDay > 0 && s.store.hasSQL() {
		today := s.nowFn().In(time.Local).Format("2006-01-02")
		var cnt int
		_ = s.store.reader.QueryRowContext(ctx, `SELECT COUNT(*) FROM point_logs WHERE user_id = ? AND action LIKE 'PK%' AND date(created_at,'localtime') = ?`, b.EmbyUserID, today).Scan(&cnt)
		if cnt >= maxPerDay {
			s.botReply(ctx, api, msg, fmt.Sprintf("❌ 今天 PK 次数已达上限 (%d 次)\n\n💡 明天再来吧！", maxPerDay), nil)
			return
		}
	}
	balance := s.botUserPoints(ctx, b.EmbyUserID)
	if balance < amount {
		s.botReply(ctx, api, msg, fmt.Sprintf("❌ 积分不足！当前积分：%d", balance), nil)
		return
	}
	player := botRandInt(1, 6)
	bot := botRandInt(1, 6)
	delta := 0
	action := ""
	resultText := ""
	switch {
	case player > bot:
		delta = amount
		action = fmt.Sprintf("PK赢了 (骰子 %d vs %d)", player, bot)
		resultText = fmt.Sprintf("🎉 你赢了！\n\n🎲 你掷出 <b>%d</b> 点，机器人掷出 <b>%d</b> 点\n💰 获得 <b>+%d</b> 积分", player, bot, amount)
	case player < bot:
		delta = -amount
		action = fmt.Sprintf("PK输了 (骰子 %d vs %d)", player, bot)
		resultText = fmt.Sprintf("😢 你输了！\n\n🎲 你掷出 <b>%d</b> 点，机器人掷出 <b>%d</b> 点\n💰 扣除 <b>%d</b> 积分", player, bot, amount)
	default:
		resultText = fmt.Sprintf("🤝 平局！\n\n🎲 双方都掷出 <b>%d</b> 点\n💰 积分不变", player)
	}
	newBalance := balance
	if delta != 0 {
		nb, err := s.botAddPoints(ctx, b.EmbyUserID, b.EmbyUsername, delta, action)
		if err != nil {
			s.botReply(ctx, api, msg, "❌ PK 失败，请稍后重试。", nil)
			return
		}
		newBalance = nb
	}
	s.botReply(ctx, api, msg, fmt.Sprintf("🎲 <b>PK 开始！</b>\n\n👤 %s 发起挑战\n💰 赌注：<b>%d</b> 积分\n\n%s\n📊 余额：<b>%d</b> 积分", html.EscapeString(b.EmbyUsername), amount, resultText, newBalance), nil)
}

func (s *Service) cmdBotUPK(ctx context.Context, api BotTelegramAPI, cfg map[string]any, msg *telegram.IncomingMessage, c botCommandContext) {
	b, ok := s.botRequireBinding(ctx, api, msg, c)
	if !ok {
		return
	}
	if !s.botVerifyBindingAlive(ctx, api, msg, b) {
		return
	}
	pcfg := s.botPointConfigs(ctx)
	if !cfgEnabled(pcfg, "enable_user_pk", true) {
		s.botReply(ctx, api, msg, "❌ 用户 PK 功能未开启。", nil)
		return
	}
	target, targetName, amount, _, errMsg := s.parseBotTargetAndAmount(ctx, msg, c.Args)
	if errMsg != "" || target == nil {
		s.botReply(ctx, api, msg, "💡 使用方法：<code>/upk @用户 积分</code>\n示例：<code>/upk @张三 100</code>", nil)
		return
	}
	if strings.EqualFold(target.EmbyUserID, b.EmbyUserID) {
		s.botReply(ctx, api, msg, "❌ 不能向自己发起 PK。", nil)
		return
	}
	minV := cfgInt(pcfg, "user_pk_min_points", 10)
	maxV := cfgInt(pcfg, "user_pk_max_points", 500)
	if amount < minV || amount > maxV {
		s.botReply(ctx, api, msg, fmt.Sprintf("❌ PK 积分需在 %d - %d 之间。", minV, maxV), nil)
		return
	}
	if s.botUserPoints(ctx, b.EmbyUserID) < amount {
		s.botReply(ctx, api, msg, "❌ 你的积分不足。", nil)
		return
	}
	if !s.store.hasSQL() {
		s.botReply(ctx, api, msg, "❌ 暂时无法创建 PK 邀请。", nil)
		return
	}
	nowStr := formatSQLiteClock(s.nowFn())
	s.store.writeMu.Lock()
	res, err := s.store.writer.ExecContext(ctx, `
		INSERT INTO pk_invitations (challenger_id, challenger_name, target_id, target_name, points, status, created_at)
		VALUES (?, ?, ?, ?, ?, 'pending', ?)`, b.EmbyUserID, b.EmbyUsername, target.EmbyUserID, targetName, amount, nowStr)
	s.store.writeMu.Unlock()
	if err != nil {
		s.botReply(ctx, api, msg, "❌ 创建 PK 邀请失败，请稍后重试。", nil)
		return
	}
	inviteID, _ := res.LastInsertId()
	markup := botInlineKeyboard([]map[string]any{
		botButton("✅ 接受", fmt.Sprintf("pk_accept:%d", inviteID)),
		botButton("❌ 拒绝", fmt.Sprintf("pk_reject:%d", inviteID)),
	})
	s.botReply(ctx, api, msg, fmt.Sprintf("⚔️ <b>用户 PK 邀请</b>\n\n👤 发起人：<b>%s</b>\n🎯 对手：<b>%s</b>\n💰 赌注：<b>%d</b> 积分\n\n对手发送 <code>/accept %d</code> 接受，或 <code>/reject %d</code> 拒绝。", html.EscapeString(b.EmbyUsername), html.EscapeString(targetName), amount, inviteID, inviteID), markup)
}

func (s *Service) cmdBotPkAccept(ctx context.Context, api BotTelegramAPI, cfg map[string]any, msg *telegram.IncomingMessage, c botCommandContext) {
	s.resolveBotPkInvitation(ctx, api, cfg, msg, c, true)
}

func (s *Service) cmdBotPkReject(ctx context.Context, api BotTelegramAPI, cfg map[string]any, msg *telegram.IncomingMessage, c botCommandContext) {
	s.resolveBotPkInvitation(ctx, api, cfg, msg, c, false)
}

func (s *Service) callbackBotPk(ctx context.Context, api BotTelegramAPI, cfg map[string]any, cq *telegram.CallbackQuery, chatID, tgID, data string) {
	accept := strings.HasPrefix(data, "pk_accept:")
	idStr := strings.TrimPrefix(data, "pk_accept:")
	if !accept {
		idStr = strings.TrimPrefix(data, "pk_reject:")
	}
	fakeMsg := &telegram.IncomingMessage{Chat: telegram.IncomingChat{ID: mustParseInt64(chatID), Type: "private"}, From: cq.From}
	cmd := "reject"
	if accept {
		cmd = "accept"
	}
	c := botCommandContext{ChatID: chatID, ChatType: "private", TGUserID: tgID, TGUsername: cq.From.Username, TGDisplay: cq.From.DisplayName(), IsAdmin: s.botIsAdmin(tgID, cfg), Command: cmd, Args: idStr}
	s.resolveBotPkInvitation(ctx, api, cfg, fakeMsg, c, accept)
}

func (s *Service) resolveBotPkInvitation(ctx context.Context, api BotTelegramAPI, cfg map[string]any, msg *telegram.IncomingMessage, c botCommandContext, accept bool) {
	b, ok := s.botRequireBinding(ctx, api, msg, c)
	if !ok {
		return
	}
	if !s.botVerifyBindingAlive(ctx, api, msg, b) {
		return
	}
	id, err := strconv.ParseInt(strings.TrimSpace(c.Args), 10, 64)
	if err != nil || id <= 0 || !s.store.hasSQL() {
		s.botReply(ctx, api, msg, "❌ 请提供有效的 PK 邀请 ID，例如 /accept 1", nil)
		return
	}
	var challengerID, challengerName, targetID, targetName, status string
	var bet int
	err = s.store.reader.QueryRowContext(ctx, `
		SELECT COALESCE(challenger_id,''), COALESCE(challenger_name,''), COALESCE(target_id,''), COALESCE(target_name,''), COALESCE(status,''), COALESCE(points,0)
		FROM pk_invitations WHERE id = ?`, id).Scan(&challengerID, &challengerName, &targetID, &targetName, &status, &bet)
	if err != nil {
		s.botReply(ctx, api, msg, "❌ PK 邀请不存在。", nil)
		return
	}
	if status != "pending" {
		s.botReply(ctx, api, msg, "❌ 该 PK 邀请已处理。", nil)
		return
	}
	if !strings.EqualFold(targetID, b.EmbyUserID) {
		s.botReply(ctx, api, msg, "❌ 只有被邀请的对手才能处理此 PK。", nil)
		return
	}
	if !accept {
		s.store.writeMu.Lock()
		_, _ = s.store.writer.ExecContext(ctx, `UPDATE pk_invitations SET status = 'rejected' WHERE id = ?`, id)
		s.store.writeMu.Unlock()
		s.botReply(ctx, api, msg, "❌ 已拒绝 PK 邀请。", nil)
		return
	}
	if s.botUserPoints(ctx, challengerID) < bet || s.botUserPoints(ctx, targetID) < bet {
		s.store.writeMu.Lock()
		_, _ = s.store.writer.ExecContext(ctx, `UPDATE pk_invitations SET status = 'cancelled' WHERE id = ?`, id)
		s.store.writeMu.Unlock()
		s.botReply(ctx, api, msg, "❌ 有一方积分不足，PK 已取消。", nil)
		return
	}
	pcfg := s.botPointConfigs(ctx)
	taxRate := cfgInt(pcfg, "user_pk_tax", 0)
	d1 := botRandInt(1, 6)
	d2 := botRandInt(1, 6)
	winnerID, winnerName, loserID, loserName := challengerID, challengerName, targetID, targetName
	if d2 > d1 {
		winnerID, winnerName, loserID, loserName = targetID, targetName, challengerID, challengerName
	}
	text := fmt.Sprintf("🎲 <b>PK 结果</b>\n\n%s 掷出 %d 点，%s 掷出 %d 点\n", html.EscapeString(challengerName), d1, html.EscapeString(targetName), d2)
	if d1 == d2 {
		s.store.writeMu.Lock()
		_, _ = s.store.writer.ExecContext(ctx, `UPDATE pk_invitations SET status = 'completed' WHERE id = ?`, id)
		s.store.writeMu.Unlock()
		text += "🤝 平局，双方积分不变。"
		s.botReply(ctx, api, msg, text, nil)
		return
	}
	prize := bet * 2
	tax := prize * taxRate / 100
	if tax < 0 {
		tax = 0
	}
	if _, err := s.botAddPoints(ctx, loserID, loserName, -bet, fmt.Sprintf("用户PK输给 %s", winnerName)); err != nil {
		s.botReply(ctx, api, msg, "❌ PK 结算失败，请稍后重试。", nil)
		return
	}
	if _, err := s.botAddPoints(ctx, winnerID, winnerName, prize-tax, fmt.Sprintf("用户PK赢了 %s", loserName)); err != nil {
		_, _ = s.botAddPoints(ctx, loserID, loserName, bet, "用户PK结算失败退回")
		s.botReply(ctx, api, msg, "❌ PK 结算失败，请稍后重试。", nil)
		return
	}
	s.store.writeMu.Lock()
	_, _ = s.store.writer.ExecContext(ctx, `UPDATE pk_invitations SET status = 'completed' WHERE id = ?`, id)
	s.store.writeMu.Unlock()
	text += fmt.Sprintf("🏆 <b>%s</b> 获胜，赢得 <b>%d</b> 积分", html.EscapeString(winnerName), prize-tax)
	if tax > 0 {
		text += fmt.Sprintf("（税费 %d）", tax)
	}
	text += fmt.Sprintf("\n📊 %s 当前余额：%d 积分", html.EscapeString(winnerName), s.botUserPoints(ctx, winnerID))
	s.botReply(ctx, api, msg, text, nil)
}

// ---------------- Lottery / Scratch / Red Packet ----------------

func (s *Service) botLotteryEnabled(ctx context.Context) bool {
	return cfgEnabled(s.botPointConfigs(ctx), "enable_lottery", false)
}

func (s *Service) botLotteryDrawDate(cfg map[string]string) string {
	now := s.nowFn().In(time.Local)
	drawHour := cfgInt(cfg, "lottery_draw_hour", 20)
	if now.Hour() >= drawHour {
		return now.AddDate(0, 0, 1).Format("2006-01-02")
	}
	return now.Format("2006-01-02")
}

func (s *Service) cmdBotLottery(ctx context.Context, api BotTelegramAPI, cfg map[string]any, msg *telegram.IncomingMessage, c botCommandContext) {
	b, ok := s.botRequireBinding(ctx, api, msg, c)
	if !ok {
		return
	}
	if !s.botVerifyBindingAlive(ctx, api, msg, b) {
		return
	}
	pcfg := s.botPointConfigs(ctx)
	if !cfgEnabled(pcfg, "enable_lottery", false) {
		s.botReply(ctx, api, msg, "❌ 彩票功能未开启。", nil)
		return
	}
	args := strings.TrimSpace(c.Args)
	lower := strings.ToLower(args)
	switch lower {
	case "", "pool", "奖池":
		s.botLotteryPoolReply(ctx, api, msg, pcfg)
		return
	case "my", "我的":
		s.botLotteryMyReply(ctx, api, msg, b, pcfg)
		return
	case "result", "结果", "开奖":
		s.botLotteryResultReply(ctx, api, msg, pcfg)
		return
	}
	fields := strings.Fields(args)
	if len(fields) == 0 {
		s.botReply(ctx, api, msg, "💡 使用方法：\n<code>/lottery 1234</code> - 购买一张彩票\n<code>/lottery 1234 5678</code> - 购买多张\n<code>/lottery my</code> - 查看我的彩票\n<code>/lottery result</code> - 查看开奖结果\n\n🎫 彩票为 4 位数字 (0000-9999)", nil)
		return
	}
	for _, f := range fields {
		if len(f) != 4 {
			s.botReply(ctx, api, msg, "❌ 彩票号码必须是 4 位数字 (0000-9999)。", nil)
			return
		}
		if _, err := strconv.Atoi(f); err != nil {
			s.botReply(ctx, api, msg, "❌ 彩票号码必须是 4 位数字 (0000-9999)。", nil)
			return
		}
	}
	cost := cfgInt(pcfg, "lottery_cost", 100)
	totalCost := cost * len(fields)
	drawDate := s.botLotteryDrawDate(pcfg)
	if s.store.hasSQL() {
		maxPerDay := cfgInt(pcfg, "lottery_max_per_day", 10)
		if maxPerDay > 0 {
			var bought int
			_ = s.store.reader.QueryRowContext(ctx, `SELECT COUNT(*) FROM lottery_tickets WHERE user_id = ? AND draw_date = ?`, b.EmbyUserID, drawDate).Scan(&bought)
			if bought+len(fields) > maxPerDay {
				s.botReply(ctx, api, msg, fmt.Sprintf("❌ 每人每天最多购买 %d 张彩票\n\n今天已购买：%d 张", maxPerDay, bought), nil)
				return
			}
		}
	}
	if s.botUserPoints(ctx, b.EmbyUserID) < totalCost {
		s.botReply(ctx, api, msg, fmt.Sprintf("❌ 积分不足！需要 %d 积分", totalCost), nil)
		return
	}
	balance, err := s.botAddPoints(ctx, b.EmbyUserID, b.EmbyUsername, -totalCost, fmt.Sprintf("购买彩票 %d张", len(fields)))
	if err != nil {
		s.botReply(ctx, api, msg, "❌ 购买失败，请稍后重试。", nil)
		return
	}
	if !s.store.hasSQL() {
		s.botReply(ctx, api, msg, "❌ 购买失败，请稍后重试。", nil)
		return
	}
	nowStr := formatSQLiteClock(s.nowFn())
	s.store.writeMu.Lock()
	for _, f := range fields {
		_, _ = s.store.writer.ExecContext(ctx, `
			INSERT INTO lottery_tickets (user_id, username, numbers, cost, draw_date, created_at)
			VALUES (?, ?, ?, ?, ?, ?)`, b.EmbyUserID, b.EmbyUsername, f, cost, drawDate, nowStr)
	}
	_, _ = s.store.writer.ExecContext(ctx, `
		INSERT INTO lottery_results (draw_date, winning_numbers, total_pool, created_at) VALUES (?, '', 0, ?)
		ON CONFLICT(draw_date) DO NOTHING`, drawDate, nowStr)
	_, _ = s.store.writer.ExecContext(ctx, `UPDATE lottery_results SET total_pool = total_pool + ? WHERE draw_date = ?`, totalCost, drawDate)
	s.store.writeMu.Unlock()
	drawHour := cfgInt(pcfg, "lottery_draw_hour", 20)
	s.botReply(ctx, api, msg, fmt.Sprintf("🎫 <b>购买成功！</b>\n\n号码：<b>%s</b>\n💰 花费：%d 积分\n📊 余额：%d 积分\n\n⏰ 开奖时间：%s %02d:00", html.EscapeString(strings.Join(fields, " / ")), totalCost, balance, drawDate, drawHour), nil)
}

func (s *Service) botLotteryPoolReply(ctx context.Context, api BotTelegramAPI, msg *telegram.IncomingMessage, pcfg map[string]string) {
	drawDate := s.botLotteryDrawDate(pcfg)
	var pool, tickets int
	if s.store.hasSQL() {
		_ = s.store.reader.QueryRowContext(ctx, `SELECT COALESCE(total_pool,0) FROM lottery_results WHERE draw_date = ?`, drawDate).Scan(&pool)
		_ = s.store.reader.QueryRowContext(ctx, `SELECT COUNT(*) FROM lottery_tickets WHERE draw_date = ?`, drawDate).Scan(&tickets)
	}
	drawHour := cfgInt(pcfg, "lottery_draw_hour", 20)
	text := fmt.Sprintf("🎰 <b>当前奖池</b> (%s)\n\n💰 奖池总额：<b>%d</b> 积分\n🎫 本期购票：<b>%d</b> 张\n⏰ 开奖时间：%s %02d:00\n\n📊 奖池分配：\n• 一等奖：%d%%\n• 二等奖：%d%%\n• 三等奖：%d%%\n• 安慰奖：%d%%",
		drawDate, pool, tickets, drawDate, drawHour,
		cfgInt(pcfg, "lottery_pool_ratio_1", 50), cfgInt(pcfg, "lottery_pool_ratio_2", 20),
		cfgInt(pcfg, "lottery_pool_ratio_3", 10), cfgInt(pcfg, "lottery_pool_ratio_4", 5))
	s.botReply(ctx, api, msg, text, nil)
}

func (s *Service) botLotteryMyReply(ctx context.Context, api BotTelegramAPI, msg *telegram.IncomingMessage, b *TGBinding, pcfg map[string]string) {
	if !s.store.hasSQL() {
		s.botReply(ctx, api, msg, "🎫 <b>我的彩票</b>\n\n最近没有购买彩票。", nil)
		return
	}
	rows, err := s.store.reader.QueryContext(ctx, `
		SELECT id, numbers, cost, draw_date, COALESCE(created_at,'') FROM lottery_tickets
		WHERE user_id = ? AND draw_date >= date('now', '-7 days')
		ORDER BY draw_date DESC, id DESC LIMIT 20`, b.EmbyUserID)
	if err != nil {
		s.botReply(ctx, api, msg, "❌ 查询失败，请稍后重试。", nil)
		return
	}
	defer rows.Close()
	var sb strings.Builder
	sb.WriteString("🎫 <b>我的彩票</b>\n\n")
	count := 0
	for rows.Next() {
		var id int64
		var numbers, drawDate, createdAt string
		var cost int
		if err := rows.Scan(&id, &numbers, &cost, &drawDate, &createdAt); err != nil {
			continue
		}
		count++
		var winning string
		_ = s.store.reader.QueryRowContext(ctx, `SELECT COALESCE(winning_numbers,'') FROM lottery_results WHERE draw_date = ?`, drawDate).Scan(&winning)
		status := "⏳ 未开奖"
		if strings.TrimSpace(winning) != "" {
			status = "❌ 未中奖"
			level := botLotteryMatch(numbers, winning)
			switch level {
			case 1:
				status = "🏆 一等奖"
			case 2:
				status = "🥈 二等奖"
			case 3:
				status = "🥉 三等奖"
			case 4:
				status = "🎁 安慰奖"
			}
			var lucky int
			_ = s.store.reader.QueryRowContext(ctx, `SELECT COUNT(*) FROM lottery_winners WHERE user_id = ? AND draw_date = ? AND prize_level = 5`, b.EmbyUserID, drawDate).Scan(&lucky)
			if lucky > 0 && level == 0 {
				status = "🍀 幸运奖"
			}
		}
		sb.WriteString(fmt.Sprintf("📅 %s | 号码 <b>%s</b> | %s\n", drawDate, html.EscapeString(numbers), status))
	}
	if count == 0 {
		s.botReply(ctx, api, msg, "🎫 <b>我的彩票</b>\n\n最近没有购买彩票\n\n💡 发送 <code>/lottery 1234</code> 购买", nil)
		return
	}
	s.botReply(ctx, api, msg, sb.String(), nil)
}

func botLotteryMatch(ticket, winning string) int {
	ticket = strings.TrimSpace(ticket)
	winning = strings.TrimSpace(winning)
	if ticket == "" || winning == "" {
		return 0
	}
	if ticket == winning {
		return 1
	}
	if len(ticket) >= 3 && len(winning) >= 3 && ticket[len(ticket)-3:] == winning[len(winning)-3:] {
		return 2
	}
	if len(ticket) >= 2 && len(winning) >= 2 && ticket[len(ticket)-2:] == winning[len(winning)-2:] {
		return 3
	}
	if ticket[len(ticket)-1:] == winning[len(winning)-1:] {
		return 4
	}
	return 0
}

func (s *Service) botLotteryResultReply(ctx context.Context, api BotTelegramAPI, msg *telegram.IncomingMessage, pcfg map[string]string) {
	if !s.store.hasSQL() {
		s.botReply(ctx, api, msg, "🎫 <b>开奖结果</b>\n\n暂无开奖记录", nil)
		return
	}
	var drawDate, winning string
	var pool int
	err := s.store.reader.QueryRowContext(ctx, `SELECT draw_date, winning_numbers, COALESCE(total_pool,0) FROM lottery_results WHERE COALESCE(winning_numbers,'') <> '' ORDER BY draw_date DESC LIMIT 1`).Scan(&drawDate, &winning, &pool)
	if err != nil {
		s.botReply(ctx, api, msg, "🎫 <b>开奖结果</b>\n\n暂无开奖记录", nil)
		return
	}
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("🎫 <b>开奖结果</b> (%s)\n\n🎲 中奖号码：<b>%s</b>\n💰 奖池：%d 积分\n\n🏆 中奖名单：\n", drawDate, html.EscapeString(winning), pool))
	rows, err := s.store.reader.QueryContext(ctx, `SELECT username, prize_level, prize_amount FROM lottery_winners WHERE draw_date = ? ORDER BY prize_level`, drawDate)
	if err == nil {
		defer rows.Close()
		any := false
		for rows.Next() {
			var username string
			var level, amount int
			if rows.Scan(&username, &level, &amount) == nil {
				any = true
				sb.WriteString(fmt.Sprintf("• %s - %s %d 积分\n", html.EscapeString(firstNonEmptyStr(username, "未知")), botLotteryPrizeLabel(level), amount))
			}
		}
		if !any {
			sb.WriteString("😢 本期无人中奖，奖池累积到下期\n")
		}
	}
	s.botReply(ctx, api, msg, sb.String(), nil)
}

func botLotteryPrizeLabel(level int) string {
	switch level {
	case 1:
		return "一等奖"
	case 2:
		return "二等奖"
	case 3:
		return "三等奖"
	case 4:
		return "安慰奖"
	case 5:
		return "幸运奖"
	default:
		return "未中奖"
	}
}

// botDrawLottery performs the daily draw for targetDate and returns a summary.
func (s *Service) botDrawLottery(ctx context.Context, pcfg map[string]string, targetDate string) (string, int, int, error) {
	if !s.store.hasSQL() {
		return "", 0, 0, ErrServiceUnavailable
	}
	var existing string
	_ = s.store.reader.QueryRowContext(ctx, `SELECT COALESCE(winning_numbers,'') FROM lottery_results WHERE draw_date = ?`, targetDate).Scan(&existing)
	if strings.TrimSpace(existing) != "" {
		return existing, 0, 0, nil
	}
	type ticketRow struct {
		ID       int64
		UserID   string
		Username string
		Numbers  string
	}
	rows, err := s.store.reader.QueryContext(ctx, `SELECT id, user_id, COALESCE(username,''), numbers FROM lottery_tickets WHERE draw_date = ?`, targetDate)
	if err != nil {
		return "", 0, 0, err
	}
	var tickets []ticketRow
	for rows.Next() {
		var t ticketRow
		if err := rows.Scan(&t.ID, &t.UserID, &t.Username, &t.Numbers); err == nil {
			tickets = append(tickets, t)
		}
	}
	_ = rows.Close()
	if len(tickets) == 0 {
		return "", 0, 0, nil
	}
	winning := fmt.Sprintf("%04d", botRandInt(0, 9999))
	var pool int
	_ = s.store.reader.QueryRowContext(ctx, `SELECT COALESCE(total_pool,0) FROM lottery_results WHERE draw_date = ?`, targetDate).Scan(&pool)
	// Include any configured initial pool.
	var st lotteryPoolState
	_, _ = s.getKVJSON(ctx, "bot_lottery_pool_state", &st)
	pool += st.InitPool
	if pool <= 0 {
		for range tickets {
			pool += 0
		}
	}
	// Group winners by prize level.
	winnersByLevel := map[int][]ticketRow{}
	for _, t := range tickets {
		if lvl := botLotteryMatch(t.Numbers, winning); lvl > 0 {
			winnersByLevel[lvl] = append(winnersByLevel[lvl], t)
		}
	}
	ratios := map[int]int{
		1: cfgInt(pcfg, "lottery_pool_ratio_1", 50),
		2: cfgInt(pcfg, "lottery_pool_ratio_2", 20),
		3: cfgInt(pcfg, "lottery_pool_ratio_3", 10),
		4: cfgInt(pcfg, "lottery_pool_ratio_4", 5),
	}
	nowStr := formatSQLiteClock(s.nowFn())
	totalPaid := 0
	winnerCount := 0
	for lvl := 1; lvl <= 4; lvl++ {
		group := winnersByLevel[lvl]
		if len(group) == 0 {
			continue
		}
		prizePool := pool * ratios[lvl] / 100
		per := prizePool / len(group)
		if per <= 0 {
			per = 1
		}
		for _, t := range group {
			paid := per
			if totalPaid+paid > pool {
				paid = pool - totalPaid
			}
			if paid <= 0 {
				break
			}
			if _, err := s.botAddPoints(ctx, t.UserID, t.Username, paid, fmt.Sprintf("彩票%s", botLotteryPrizeLabel(lvl))); err != nil {
				continue
			}
			totalPaid += paid
			winnerCount++
			s.store.writeMu.Lock()
			_, _ = s.store.writer.ExecContext(ctx, `
				INSERT INTO lottery_winners (user_id, username, ticket_id, prize_level, prize_amount, draw_date, created_at)
				VALUES (?, ?, ?, ?, ?, ?, ?)`, t.UserID, t.Username, t.ID, lvl, paid, targetDate, nowStr)
			s.store.writeMu.Unlock()
		}
	}
	// Lucky winners (level 5) from remaining participants.
	luckyCount := cfgInt(pcfg, "lottery_lucky_count", 0)
	if luckyCount > 0 {
		luckyRatio := cfgInt(pcfg, "lottery_lucky_ratio", 5)
		luckyPool := pool * luckyRatio / 100
		if luckyPool > 0 {
			per := luckyPool / luckyCount
			eligible := make([]ticketRow, 0)
			for _, t := range tickets {
				if botLotteryMatch(t.Numbers, winning) == 0 {
					eligible = append(eligible, t)
				}
			}
			for i := 0; i < luckyCount && len(eligible) > 0 && totalPaid+per <= pool; i++ {
				idx := botRandInt(0, len(eligible)-1)
				t := eligible[idx]
				eligible = append(eligible[:idx], eligible[idx+1:]...)
				if per <= 0 {
					break
				}
				if _, err := s.botAddPoints(ctx, t.UserID, t.Username, per, "彩票幸运奖"); err != nil {
					continue
				}
				totalPaid += per
				winnerCount++
				s.store.writeMu.Lock()
				_, _ = s.store.writer.ExecContext(ctx, `
					INSERT INTO lottery_winners (user_id, username, ticket_id, prize_level, prize_amount, draw_date, created_at)
					VALUES (?, ?, ?, 5, ?, ?, ?)`, t.UserID, t.Username, t.ID, per, targetDate, nowStr)
				s.store.writeMu.Unlock()
			}
		}
	}
	remaining := pool - totalPaid
	if remaining < 0 {
		remaining = 0
	}
	s.store.writeMu.Lock()
	_, _ = s.store.writer.ExecContext(ctx, `UPDATE lottery_results SET winning_numbers = ?, total_pool = ? WHERE draw_date = ?`, winning, remaining, targetDate)
	// Roll the remaining pool into tomorrow's draw.
	if nextDate, err := time.ParseInLocation("2006-01-02", targetDate, time.Local); err == nil {
		next := nextDate.AddDate(0, 0, 1).Format("2006-01-02")
		_, _ = s.store.writer.ExecContext(ctx, `
			INSERT INTO lottery_results (draw_date, winning_numbers, total_pool, created_at) VALUES (?, '', ?, ?)
			ON CONFLICT(draw_date) DO UPDATE SET total_pool = total_pool + excluded.total_pool`,
			next, remaining, nowStr)
	}
	s.store.writeMu.Unlock()
	return winning, winnerCount, remaining, nil
}

func (s *Service) maybeDrawLottery(ctx context.Context, cfg map[string]any) (string, error) {
	pcfg := s.botPointConfigs(ctx)
	if !cfgEnabled(pcfg, "enable_lottery", false) {
		return "", nil
	}
	drawHour := cfgInt(pcfg, "lottery_draw_hour", 20)
	now := s.nowFn().In(time.Local)
	if now.Hour() < drawHour {
		return "", nil
	}
	targetDate := now.Format("2006-01-02")
	winning, winners, remaining, err := s.botDrawLottery(ctx, pcfg, targetDate)
	if err != nil {
		return "", err
	}
	if winning == "" {
		return "", nil
	}
	// Notify configured groups when a draw happened.
	if s.botIsGroupConfigured(cfg) {
		if api, err := s.newBotTelegramAPI(strings.TrimSpace(anyToString(cfg["tg_bot_token"]))); err == nil {
			text := fmt.Sprintf("🎰 <b>彩票开奖结果</b> (%s)\n\n🎲 中奖号码：<b>%s</b>\n🏆 中奖人数：%d\n📊 剩余奖池：%d 积分", targetDate, winning, winners, remaining)
			for _, groupID := range splitBotList(anyToString(cfg["user_bot_allowed_groups"])) {
				_, _ = s.botSend(ctx, api, groupID, text, nil)
			}
		}
	}
	return winning, nil
}

func (s *Service) botIsGroupConfigured(cfg map[string]any) bool {
	return anyToBool(cfg["user_bot_group_enabled"], false) && len(splitBotList(anyToString(cfg["user_bot_allowed_groups"]))) > 0
}

func (s *Service) cmdBotScratch(ctx context.Context, api BotTelegramAPI, cfg map[string]any, msg *telegram.IncomingMessage, c botCommandContext) {
	b, ok := s.botRequireBinding(ctx, api, msg, c)
	if !ok {
		return
	}
	if !s.botVerifyBindingAlive(ctx, api, msg, b) {
		return
	}
	pcfg := s.botPointConfigs(ctx)
	if !cfgEnabled(pcfg, "enable_scratch", false) {
		s.botReply(ctx, api, msg, "❌ 刮刮乐功能未开启。", nil)
		return
	}
	args := strings.TrimSpace(c.Args)
	if args == "开始" || strings.EqualFold(args, "start") {
		if cfgEnabled(pcfg, "scratch_admin_only", true) && !c.IsAdmin {
			s.botReply(ctx, api, msg, "❌ 仅管理员可发起刮刮乐。", nil)
			return
		}
		if !s.store.hasSQL() {
			s.botReply(ctx, api, msg, "❌ 暂时无法创建刮刮乐。", nil)
			return
		}
		var active int
		_ = s.store.reader.QueryRowContext(ctx, `SELECT COUNT(*) FROM scratch_cards WHERE status = 'active'`).Scan(&active)
		if active > 0 {
			s.botReply(ctx, api, msg, "❌ 已有进行中的刮刮乐，请先刮完再创建新的。", nil)
			return
		}
		slots := cfgInt(pcfg, "scratch_slots", 9)
		if slots < 1 {
			slots = 9
		}
		price := cfgInt(pcfg, "scratch_cost", 100)
		nowStr := formatSQLiteClock(s.nowFn())
		s.store.writeMu.Lock()
		res, err := s.store.writer.ExecContext(ctx, `
			INSERT INTO scratch_cards (total_slots, filled_slots, price, status, created_by, chat_id, created_at)
			VALUES (?, 0, ?, 'active', ?, ?, ?)`, slots, price, b.EmbyUserID, c.ChatID, nowStr)
		var cardID int64
		if err == nil {
			cardID, _ = res.LastInsertId()
		}
		if err == nil {
			for i := 1; i <= slots; i++ {
				prize := botScratchPrize(pcfg)
				_, _ = s.store.writer.ExecContext(ctx, `
					INSERT INTO scratch_card_slots (card_id, slot_number, prize_amount, created_at) VALUES (?, ?, ?, ?)`, cardID, i, prize, nowStr)
			}
		}
		s.store.writeMu.Unlock()
		if err != nil {
			s.botReply(ctx, api, msg, "❌ 创建刮刮乐失败，请稍后重试。", nil)
			return
		}
		s.botReply(ctx, api, msg, fmt.Sprintf("🎰 <b>刮刮乐开始！</b>\n\n👤 发起人：%s\n🎯 共 %d 个格子\n💰 售价：%d 积分/次\n\n⚠️ 每人只能刮一次！", html.EscapeString(b.EmbyUsername), slots, price), nil)
		return
	}
	// Show active card with slot buttons.
	if !s.store.hasSQL() {
		s.botReply(ctx, api, msg, "🎰 <b>刮刮乐</b>\n\n当前没有进行中的刮刮乐。", nil)
		return
	}
	var cardID int64
	var totalSlots, filledSlots, price int
	err := s.store.reader.QueryRowContext(ctx, `SELECT id, total_slots, filled_slots, price FROM scratch_cards WHERE status = 'active' ORDER BY id DESC LIMIT 1`).Scan(&cardID, &totalSlots, &filledSlots, &price)
	if err != nil {
		s.botReply(ctx, api, msg, "🎰 <b>刮刮乐</b>\n\n当前没有进行中的刮刮乐\n\n💡 发送 <code>/scratch 开始</code> 创建新刮刮乐", nil)
		return
	}
	rows, err := s.store.reader.QueryContext(ctx, `SELECT slot_number, is_scratched, COALESCE(username,'') FROM scratch_card_slots WHERE card_id = ? ORDER BY slot_number`, cardID)
	if err != nil {
		s.botReply(ctx, api, msg, "❌ 查询失败，请稍后重试。", nil)
		return
	}
	defer rows.Close()
	var buttons []map[string]any
	for rows.Next() {
		var slot, scratched int
		var uname string
		if err := rows.Scan(&slot, &scratched, &uname); err != nil {
			continue
		}
		label := fmt.Sprintf("🎁 %d", slot)
		if scratched != 0 {
			label = fmt.Sprintf("✅ %d %s", slot, uname)
		}
		buttons = append(buttons, botButton(label, fmt.Sprintf("scratch:%d:%d", cardID, slot)))
	}
	markup := botInlineKeyboard(buttons)
	s.botReply(ctx, api, msg, fmt.Sprintf("🎰 <b>刮刮乐 #%d</b>\n\n💰 售价：%d 积分/次\n📊 进度：%d/%d 已刮\n\n⚠️ 点击下方按钮刮奖，每人只能刮一次！", cardID, price, filledSlots, totalSlots), markup)
}

func botScratchPrize(pcfg map[string]string) int {
	bigRate := cfgInt(pcfg, "scratch_big_prize_rate", 1)
	medRate := cfgInt(pcfg, "scratch_medium_prize_rate", 10)
	roll := botRandInt(1, 100)
	switch {
	case roll <= bigRate:
		return []int{666, 888, 999}[botRandInt(0, 2)]
	case roll <= bigRate+medRate:
		return botRandInt(50, 200)
	default:
		return botRandInt(10, 50)
	}
}

func (s *Service) callbackBotScratch(ctx context.Context, api BotTelegramAPI, cfg map[string]any, cq *telegram.CallbackQuery, chatID, tgID, data string) {
	parts := strings.Split(data, ":")
	if len(parts) != 2 {
		return
	}
	cardID, _ := strconv.ParseInt(parts[0], 10, 64)
	slot, _ := strconv.Atoi(parts[1])
	b, bindErr := s.botBinding(ctx, tgID)
	if bindErr != nil || b == nil || strings.TrimSpace(b.EmbyUserID) == "" {
		_, _ = s.botSend(ctx, api, chatID, "❌ 请先私聊机器人绑定账号。", nil)
		return
	}
	if !s.store.hasSQL() {
		return
	}
	var price, isScratched int
	var status string
	var totalSlots, filled int
	err := s.store.reader.QueryRowContext(ctx, `SELECT price, status, total_slots, filled_slots FROM scratch_cards WHERE id = ?`, cardID).Scan(&price, &status, &totalSlots, &filled)
	if err != nil || status != "active" {
		_, _ = s.botSend(ctx, api, chatID, "❌ 该刮刮乐已结束或不存在。", nil)
		return
	}
	_ = s.store.reader.QueryRowContext(ctx, `SELECT is_scratched FROM scratch_card_slots WHERE card_id = ? AND slot_number = ?`, cardID, slot).Scan(&isScratched)
	if isScratched != 0 {
		_, _ = s.botSend(ctx, api, chatID, "❌ 该格子已经被刮开了。", nil)
		return
	}
	if s.botUserPoints(ctx, b.EmbyUserID) < price {
		_, _ = s.botSend(ctx, api, chatID, fmt.Sprintf("❌ 积分不足！需要 %d 积分。", price), nil)
		return
	}
	if _, err := s.botAddPoints(ctx, b.EmbyUserID, b.EmbyUsername, -price, fmt.Sprintf("刮刮乐 #%d", cardID)); err != nil {
		_, _ = s.botSend(ctx, api, chatID, "❌ 刮奖失败，请稍后重试。", nil)
		return
	}
	var prize int
	_ = s.store.reader.QueryRowContext(ctx, `SELECT prize_amount FROM scratch_card_slots WHERE card_id = ? AND slot_number = ?`, cardID, slot).Scan(&prize)
	nowStr := formatSQLiteClock(s.nowFn())
	s.store.writeMu.Lock()
	_, _ = s.store.writer.ExecContext(ctx, `
		UPDATE scratch_card_slots SET is_scratched = 1, user_id = ?, username = ?, scratched_at = ? WHERE card_id = ? AND slot_number = ? AND is_scratched = 0`,
		b.EmbyUserID, b.EmbyUsername, nowStr, cardID, slot)
	_, _ = s.store.writer.ExecContext(ctx, `UPDATE scratch_cards SET filled_slots = filled_slots + 1 WHERE id = ?`, cardID)
	if filled+1 >= totalSlots {
		_, _ = s.store.writer.ExecContext(ctx, `UPDATE scratch_cards SET status = 'completed' WHERE id = ?`, cardID)
	}
	s.store.writeMu.Unlock()
	if prize > 0 {
		_, _ = s.botAddPoints(ctx, b.EmbyUserID, b.EmbyUsername, prize, fmt.Sprintf("刮刮乐 #%d 中奖", cardID))
	}
	_, _ = s.botSend(ctx, api, chatID, fmt.Sprintf("🎉 <b>刮刮乐 #%d</b>\n\n👤 %s 刮开第 %d 格\n🎁 获得 <b>%d</b> 积分", cardID, html.EscapeString(b.EmbyUsername), slot, prize), nil)
}

func (s *Service) cmdBotRedPacket(ctx context.Context, api BotTelegramAPI, cfg map[string]any, msg *telegram.IncomingMessage, c botCommandContext) {
	b, ok := s.botRequireBinding(ctx, api, msg, c)
	if !ok {
		return
	}
	if !s.botVerifyBindingAlive(ctx, api, msg, b) {
		return
	}
	pcfg := s.botPointConfigs(ctx)
	if !cfgEnabled(pcfg, "enable_red_packet", false) {
		s.botReply(ctx, api, msg, "❌ 积分红包功能未开启。", nil)
		return
	}
	if cfgEnabled(pcfg, "red_packet_admin_only", false) && !c.IsAdmin {
		s.botReply(ctx, api, msg, "❌ 仅管理员可发红包。", nil)
		return
	}
	fields := strings.Fields(c.Args)
	if len(fields) != 2 {
		s.botReply(ctx, api, msg, "💡 使用方法：<code>/hb 总积分 数量</code>\n示例：<code>/hb 1000 10</code>", nil)
		return
	}
	total, err1 := strconv.Atoi(fields[0])
	count, err2 := strconv.Atoi(fields[1])
	if err1 != nil || err2 != nil || total <= 0 || count < 1 || count > 100 {
		s.botReply(ctx, api, msg, "❌ 红包数量需在 1-100 之间，总积分必须大于 0。", nil)
		return
	}
	if total < count {
		s.botReply(ctx, api, msg, "❌ 红包总积分不能小于红包数量。", nil)
		return
	}
	if s.botUserPoints(ctx, b.EmbyUserID) < total {
		s.botReply(ctx, api, msg, fmt.Sprintf("❌ 积分不足！当前积分：%d", s.botUserPoints(ctx, b.EmbyUserID)), nil)
		return
	}
	if !s.store.hasSQL() {
		s.botReply(ctx, api, msg, "❌ 暂时无法发放红包。", nil)
		return
	}
	expireH := cfgInt(pcfg, "red_packet_expire_hours", 24)
	if expireH <= 0 {
		expireH = 24
	}
	expires := formatSQLiteClock(s.nowFn().Add(time.Duration(expireH) * time.Hour))
	if _, err := s.botAddPoints(ctx, b.EmbyUserID, b.EmbyUsername, -total, "发放红包"); err != nil {
		s.botReply(ctx, api, msg, "❌ 发放红包失败，请稍后重试。", nil)
		return
	}
	nowStr := formatSQLiteClock(s.nowFn())
	s.store.writeMu.Lock()
	res, err := s.store.writer.ExecContext(ctx, `
		INSERT INTO point_red_packets (total_amount, remain_amount, total_count, remain_count, creator_id, creator_name, chat_id, expires_at, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`, total, total, count, count, b.EmbyUserID, b.EmbyUsername, c.ChatID, expires, nowStr)
	var id int64
	if err == nil {
		id, _ = res.LastInsertId()
	}
	s.store.writeMu.Unlock()
	if err != nil {
		_, _ = s.botAddPoints(ctx, b.EmbyUserID, b.EmbyUsername, total, "红包创建失败退回")
		s.botReply(ctx, api, msg, "❌ 发放红包失败，请稍后重试。", nil)
		return
	}
	s.botReply(ctx, api, msg, fmt.Sprintf("🧧 <b>积分红包</b>\n\n🆔 红包 ID：<b>#%d</b>\n💰 总金额：<b>%d</b> 积分\n📦 共 <b>%d</b> 个\n⏰ %d 小时后过期\n\n💡 发送 <code>/grab %d</code> 抢红包", id, total, count, expireH, id), nil)
}

func (s *Service) cmdBotGrabRedPacket(ctx context.Context, api BotTelegramAPI, cfg map[string]any, msg *telegram.IncomingMessage, c botCommandContext) {
	b, ok := s.botRequireBinding(ctx, api, msg, c)
	if !ok {
		return
	}
	if !s.botVerifyBindingAlive(ctx, api, msg, b) {
		return
	}
	pcfg := s.botPointConfigs(ctx)
	if !cfgEnabled(pcfg, "enable_red_packet", false) {
		s.botReply(ctx, api, msg, "❌ 积分红包功能未开启。", nil)
		return
	}
	id, err := strconv.ParseInt(strings.TrimSpace(c.Args), 10, 64)
	if err != nil || id <= 0 {
		s.botReply(ctx, api, msg, "💡 使用方法：<code>/grab 红包ID</code>", nil)
		return
	}
	if !s.store.hasSQL() {
		s.botReply(ctx, api, msg, "❌ 暂时无法抢红包。", nil)
		return
	}
	var remainAmount, remainCount int
	var expiresAt string
	err = s.store.reader.QueryRowContext(ctx, `SELECT remain_amount, remain_count, COALESCE(expires_at,'') FROM point_red_packets WHERE id = ?`, id).Scan(&remainAmount, &remainCount, &expiresAt)
	if err != nil || remainCount <= 0 {
		s.botReply(ctx, api, msg, "❌ 红包不存在或已被抢完。", nil)
		return
	}
	if exp := parseBotDate(expiresAt); !exp.IsZero() && exp.Before(s.nowFn().In(time.Local)) {
		s.botReply(ctx, api, msg, "❌ 红包已过期。", nil)
		return
	}
	var grabbed int
	_ = s.store.reader.QueryRowContext(ctx, `SELECT COUNT(*) FROM point_red_packet_logs WHERE packet_id = ? AND user_id = ?`, id, b.EmbyUserID).Scan(&grabbed)
	if grabbed > 0 {
		s.botReply(ctx, api, msg, "❌ 你已经抢过这个红包了。", nil)
		return
	}
	amount := 0
	if remainCount == 1 {
		amount = remainAmount
	} else {
		max := remainAmount - (remainCount - 1)
		if max < 1 {
			max = 1
		}
		amount = botRandInt(1, max)
		if amount > remainAmount {
			amount = remainAmount
		}
	}
	if amount <= 0 {
		s.botReply(ctx, api, msg, "❌ 红包已抢完。", nil)
		return
	}
	nowStr := formatSQLiteClock(s.nowFn())
	s.store.writeMu.Lock()
	res, err := s.store.writer.ExecContext(ctx, `UPDATE point_red_packets SET remain_amount = remain_amount - ?, remain_count = remain_count - 1 WHERE id = ? AND remain_count > 0 AND remain_amount >= ?`, amount, id, amount)
	if err == nil {
		if aff, _ := res.RowsAffected(); aff == 0 {
			err = ErrNotFound
		}
	}
	if err == nil {
		_, _ = s.store.writer.ExecContext(ctx, `INSERT INTO point_red_packet_logs (packet_id, user_id, user_name, amount, created_at) VALUES (?, ?, ?, ?, ?)`, id, b.EmbyUserID, b.EmbyUsername, amount, nowStr)
	}
	s.store.writeMu.Unlock()
	if err != nil {
		s.botReply(ctx, api, msg, "❌ 红包已抢完。", nil)
		return
	}
	_, _ = s.botAddPoints(ctx, b.EmbyUserID, b.EmbyUsername, amount, fmt.Sprintf("抢红包 #%d", id))
	s.botReply(ctx, api, msg, fmt.Sprintf("🧧 <b>抢红包成功！</b>\n\n💰 抢到 <b>%d</b> 积分", amount), nil)
}

// ---------------- Media / Account Info ----------------

func (s *Service) cmdBotHistory(ctx context.Context, api BotTelegramAPI, cfg map[string]any, msg *telegram.IncomingMessage, c botCommandContext) {
	b, ok := s.botRequireBinding(ctx, api, msg, c)
	if !ok {
		return
	}
	if !s.botVerifyBindingAlive(ctx, api, msg, b) {
		return
	}
	if s.botAnalytics == nil {
		s.botReply(ctx, api, msg, "❌ 播放记录服务暂不可用。", nil)
		return
	}
	page := 1
	if n, err := strconv.Atoi(strings.TrimSpace(c.Args)); err == nil && n > 0 {
		page = n
	}
	// Media-server history is a per-item state list, not an event log; cap the
	// page window so /history cannot page through tens of thousands of rows.
	const maxHistoryPage = 5
	if page > maxHistoryPage {
		page = maxHistoryPage
	}
	limit := 10
	offset := (page - 1) * limit
	items, total, err := s.botAnalytics.BotHistory(ctx, b.EmbyUserID, b.EmbyUsername, limit, offset)
	if err != nil {
		s.botReply(ctx, api, msg, "❌ 查询失败，请稍后重试。", nil)
		return
	}
	if len(items) == 0 && page == 1 {
		s.botReply(ctx, api, msg, "📜 <b>播放记录</b>\n\n暂无播放记录。", nil)
		return
	}
	mediaServerSource := len(items) > 0 && items[0].Source == "fbz"
	var sb strings.Builder
	if mediaServerSource {
		// FBZ only exposes per-item play state (no history rows, duration or
		// timestamps), so list the most recently played items instead of paging
		// through tens of thousands of rows.
		header := fmt.Sprintf("📜 <b>最近观看</b>（已看 %d 部/集）", total)
		if page > 1 {
			header = fmt.Sprintf("📜 <b>最近观看</b>（第 %d 页 · 已看 %d 部/集）", page, total)
		}
		sb.WriteString(header + "\n\n")
		for _, it := range items {
			if it.Plays > 0 {
				sb.WriteString(fmt.Sprintf("🎬 <b>%s</b>\n   ▶ 播放 %d 次\n", html.EscapeString(firstNonEmptyStr(it.ItemName, "未知")), it.Plays))
			} else {
				sb.WriteString(fmt.Sprintf("🎬 <b>%s</b>\n", html.EscapeString(firstNonEmptyStr(it.ItemName, "未知"))))
			}
		}
	} else {
		pages := (total + limit - 1) / limit
		if pages < 1 {
			pages = 1
		}
		sb.WriteString(fmt.Sprintf("📜 <b>播放记录</b> (第 %d/%d 页，共 %d 条)\n\n", page, pages, total))
		for _, it := range items {
			sb.WriteString(fmt.Sprintf("🎬 <b>%s</b>\n   ⏱ %s • 📅 %s\n", html.EscapeString(firstNonEmptyStr(it.ItemName, "未知")), formatBotDuration(it.Duration), html.EscapeString(firstNonEmptyStr(it.Date, "未知"))))
		}
	}
	s.botReply(ctx, api, msg, sb.String(), nil)
}

func (s *Service) cmdBotStats(ctx context.Context, api BotTelegramAPI, cfg map[string]any, msg *telegram.IncomingMessage, c botCommandContext) {
	if b, _ := s.botBinding(ctx, c.TGUserID); b != nil && strings.TrimSpace(b.EmbyUserID) != "" {
		if !s.botVerifyBindingAlive(ctx, api, msg, b) {
			return
		}
		s.botPersonalStatsReply(ctx, api, msg, b, 30)
		return
	}
	if !c.IsAdmin {
		s.botReply(ctx, api, msg, "❌ 请先绑定账号，或联系管理员使用全局统计。", nil)
		return
	}
	s.botAdminStatsReply(ctx, api, msg, 1)
}

func (s *Service) cmdBotPeriodStats(ctx context.Context, api BotTelegramAPI, cfg map[string]any, msg *telegram.IncomingMessage, c botCommandContext, days int, label string) {
	if b, _ := s.botBinding(ctx, c.TGUserID); b != nil && strings.TrimSpace(b.EmbyUserID) != "" {
		if !s.botVerifyBindingAlive(ctx, api, msg, b) {
			return
		}
		s.botPersonalStatsReply(ctx, api, msg, b, days)
		return
	}
	if !c.IsAdmin {
		s.botReply(ctx, api, msg, "❌ 该指令仅管理员可用。", nil)
		return
	}
	s.botAdminStatsReply(ctx, api, msg, days)
}

func (s *Service) botPersonalStatsReply(ctx context.Context, api BotTelegramAPI, msg *telegram.IncomingMessage, b *TGBinding, days int) {
	if s.botAnalytics == nil {
		s.botReply(ctx, api, msg, "❌ 统计服务暂不可用。", nil)
		return
	}
	items, total, err := s.botAnalytics.BotHistory(ctx, b.EmbyUserID, b.EmbyUsername, 1000, 0)
	if err != nil {
		s.botReply(ctx, api, msg, "❌ 查询失败，请稍后重试。", nil)
		return
	}
	cutoff := s.nowFn().AddDate(0, 0, -days)
	periodCount := 0
	var periodDur, totalDur int64
	for _, it := range items {
		totalDur += it.Duration
		if t := parseBotDateTime(it.Date); t.IsZero() || !t.Before(cutoff) {
			periodCount++
			periodDur += it.Duration
		}
	}
	label := "本周"
	if days == 30 {
		label = "本月"
	} else if days >= 365 {
		label = "年度"
	} else if days == 1 {
		label = "最近"
	}
	text := fmt.Sprintf("📊 <b>观看统计</b>\n\n👤 %s\n📅 <b>%s</b>：%d 次播放，%s\n📅 <b>总计</b>：%d 次播放，%s",
		html.EscapeString(b.EmbyUsername), label, periodCount, formatBotDuration(periodDur), total, formatBotDuration(totalDur))
	s.botReply(ctx, api, msg, text, nil)
}

func (s *Service) botAdminStatsReply(ctx context.Context, api BotTelegramAPI, msg *telegram.IncomingMessage, days int) {
	if s.botAnalytics == nil {
		s.botReply(ctx, api, msg, "❌ 统计服务暂不可用。", nil)
		return
	}
	ov, err := s.botAnalytics.BotOverview(ctx)
	if err != nil {
		s.botReply(ctx, api, msg, "❌ 获取统计失败，请稍后重试。", nil)
		return
	}
	text := fmt.Sprintf("📊 <b>服务器播放统计</b>\n\n🎬 近30天播放：<b>%d</b> 次\n👥 活跃用户：<b>%d</b>\n⏱ 观看时长：<b>%s</b>\n📚 媒体库：电影 %d / 剧集 %d / 集数 %d\n📡 正在播放：<b>%d</b> 个会话",
		ov.TotalPlays, ov.ActiveUsers, formatBotDuration(ov.TotalDuration), ov.LibraryMovies, ov.LibrarySeries, ov.LibraryEps, len(ov.Sessions))
	if days > 1 {
		if tops, err := s.botAnalytics.BotTopItems(ctx, days, 5); err == nil && len(tops) > 0 {
			text += fmt.Sprintf("\n\n🏆 <b>近 %d 天热门内容</b>\n", days)
			for i, t := range tops {
				text += fmt.Sprintf("%d. %s - %d 次 / %s\n", i+1, html.EscapeString(firstNonEmptyStr(t.Name, "未知")), t.Plays, formatBotDuration(t.Duration))
			}
		}
		if users, err := s.botAnalytics.BotTopUsers(ctx, days, 5); err == nil && len(users) > 0 {
			text += fmt.Sprintf("\n👥 <b>近 %d 天活跃用户</b>\n", days)
			for i, u := range users {
				text += fmt.Sprintf("%d. %s - %d 次 / %s\n", i+1, html.EscapeString(firstNonEmptyStr(u.Name, "未知")), u.Plays, formatBotDuration(u.Duration))
			}
		}
	}
	s.botReply(ctx, api, msg, text, nil)
}

func parseBotDateTime(raw string) time.Time {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}
	}
	// Playback history stores either RFC3339 or SQLite datetime strings.
	if len(raw) >= 19 {
		raw = raw[:19]
	}
	for _, layout := range []string{"2006-01-02 15:04:05", "2006-01-02T15:04:05", "2006-01-02"} {
		if t, err := time.ParseInLocation(layout, raw, time.Local); err == nil {
			return t
		}
	}
	return time.Time{}
}

func (s *Service) cmdBotRequest(ctx context.Context, api BotTelegramAPI, cfg map[string]any, msg *telegram.IncomingMessage, c botCommandContext) {
	b, ok := s.botRequireBinding(ctx, api, msg, c)
	if !ok {
		return
	}
	if !s.botVerifyBindingAlive(ctx, api, msg, b) {
		return
	}
	args := strings.TrimSpace(c.Args)
	if args == "" {
		s.setBotState(c.TGUserID, "request_input", nil)
		s.botReply(ctx, api, msg, "🎟 <b>求片</b>\n\n请直接发送影视名称（可一次多个，用空格分隔）：", botCancelKeyboard())
		return
	}
	// Direct submission: /request <tmdb_id> <movie|tv> [season]
	fields := strings.Fields(args)
	if len(fields) >= 2 {
		if id, err := strconv.ParseInt(fields[0], 10, 64); err == nil && id > 0 {
			mt := strings.ToLower(fields[1])
			if mt == "movie" || mt == "tv" {
				season := 0
				if mt == "tv" {
					season = 1
					if len(fields) >= 3 {
						if n, err := strconv.Atoi(fields[2]); err == nil && n > 0 {
							season = n
						}
					}
				}
				s.submitBotRequest(ctx, api, msg, b, mt, id, season)
				return
			}
		}
	}
	items, _, err := s.SearchMedia(ctx, args, "all", 1)
	if err != nil {
		s.botReply(ctx, api, msg, "❌ 搜索失败，请稍后重试。", nil)
		return
	}
	if len(items) == 0 {
		s.botReply(ctx, api, msg, fmt.Sprintf("📭 未找到与 <b>%s</b> 相关的影视。", html.EscapeString(args)), nil)
		return
	}
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("🔍 <b>搜索结果：%s</b>\n\n", html.EscapeString(args)))
	var buttons []map[string]any
	for i, it := range items {
		if i >= 5 {
			break
		}
		label := "🎬"
		season := 0
		if it.MediaType == "tv" {
			label = "📺"
			season = 1
		}
		exists := ""
		if it.InLibrary {
			exists = " ✅已存在"
		}
		year := it.Year
		if year != "" {
			year = " (" + year + ")"
		}
		sb.WriteString(fmt.Sprintf("%d. %s <b>%s</b>%s%s\n", i+1, label, html.EscapeString(it.Title), html.EscapeString(year), exists))
		buttons = append(buttons, botButton(fmt.Sprintf("%d. %s", i+1, it.Title), fmt.Sprintf("req:%s:%d:%d", it.MediaType, it.TMDBID, season)))
	}
	sb.WriteString("\n点击下方按钮提交求片：")
	s.botReply(ctx, api, msg, sb.String(), botInlineKeyboard(buttons))
}

func (s *Service) callbackBotRequest(ctx context.Context, api BotTelegramAPI, cfg map[string]any, cq *telegram.CallbackQuery, chatID, tgID, data string) {
	parts := strings.Split(data, ":")
	if len(parts) != 3 {
		return
	}
	mediaType := strings.ToLower(parts[0])
	id, err := strconv.ParseInt(parts[1], 10, 64)
	season, _ := strconv.Atoi(parts[2])
	if err != nil || id <= 0 {
		return
	}
	b, _ := s.botBinding(ctx, tgID)
	if b == nil || strings.TrimSpace(b.EmbyUserID) == "" {
		_, _ = s.botSend(ctx, api, chatID, "❌ 请先私聊机器人绑定账号。", nil)
		return
	}
	fakeMsg := &telegram.IncomingMessage{Chat: telegram.IncomingChat{ID: mustParseInt64(chatID), Type: "private"}, From: cq.From}
	s.submitBotRequest(ctx, api, fakeMsg, b, mediaType, id, season)
}

func (s *Service) submitBotRequest(ctx context.Context, api BotTelegramAPI, msg *telegram.IncomingMessage, b *TGBinding, mediaType string, tmdbID int64, season int) {
	item, existing, err := s.SubmitRequest(ctx, SubmitRequestInput{
		TMDBID:    tmdbID,
		MediaType: mediaType,
		Season:    season,
	}, b.EmbyUserID, b.EmbyUsername)
	if err != nil {
		s.botReply(ctx, api, msg, "❌ 提交求片失败："+html.EscapeString(err.Error()), nil)
		return
	}
	if existing {
		s.botReply(ctx, api, msg, fmt.Sprintf("ℹ️ 该求片已存在（状态：%s），无需重复提交。", botRequestStatusLabel(item.Status)), nil)
		return
	}
	title := ""
	if item != nil {
		title = item.Title
	}
	s.botReply(ctx, api, msg, fmt.Sprintf("✅ <b>求片已提交</b>\n\n🎬 %s\n📌 当前状态：%s\n\n发送 /myrequests 查看我的求片。", html.EscapeString(title), botRequestStatusLabel(item.Status)), nil)
}

func botRequestStatusLabel(status int) string {
	switch status {
	case RequestStatusPending:
		return "待处理"
	case RequestStatusApproved:
		return "已受理"
	case RequestStatusCompleted:
		return "已完成"
	case RequestStatusRejected:
		return "已拒绝"
	case 4:
		return "待人工处理"
	case 7:
		return "等待入库"
	default:
		return "未知"
	}
}

func (s *Service) cmdBotMyRequests(ctx context.Context, api BotTelegramAPI, cfg map[string]any, msg *telegram.IncomingMessage, c botCommandContext) {
	b, ok := s.botRequireBinding(ctx, api, msg, c)
	if !ok {
		return
	}
	items, total, err := s.ListRequests(ctx, RequestFilter{RequestedBy: b.EmbyUserID, Limit: 10})
	if err != nil {
		s.botReply(ctx, api, msg, "❌ 查询失败，请稍后重试。", nil)
		return
	}
	if len(items) == 0 {
		s.botReply(ctx, api, msg, "📭 你还没有提交过求片。\n\n发送 <code>/request 剧名</code> 求片。", nil)
		return
	}
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("📋 <b>我的求片</b> (共 %d 条)\n\n", total))
	for _, it := range items {
		label := "🎬"
		if it.MediaType == "tv" {
			label = "📺"
		}
		sb.WriteString(fmt.Sprintf("%s <b>%s</b> - %s\n", label, html.EscapeString(it.Title), botRequestStatusLabel(it.Status)))
	}
	s.botReply(ctx, api, msg, sb.String(), nil)
}

func (s *Service) cmdBotServer(ctx context.Context, api BotTelegramAPI, cfg map[string]any, msg *telegram.IncomingMessage, c botCommandContext) {
	var sb strings.Builder
	sb.WriteString("📡 <b>服务器线路状态</b>\n\n")
	lines := parseEmbyPublicLines(s.loadConfigFileMap())
	if len(lines) == 0 {
		if s.botEmby != nil && s.botEmby.Configured() {
			start := time.Now()
			if err := s.botEmby.Ping(ctx); err == nil {
				sb.WriteString(fmt.Sprintf("🟢 <b>媒体服务器</b>：%d ms\n", time.Since(start).Milliseconds()))
			} else {
				sb.WriteString("🔴 <b>媒体服务器</b>：连接失败\n")
			}
		} else {
			sb.WriteString("📡 管理员未配置公网地址\n")
		}
		s.botReply(ctx, api, msg, sb.String(), nil)
		return
	}
	client := &http.Client{Timeout: 4 * time.Second}
	for _, line := range lines {
		url := strings.TrimRight(line["url"], "/")
		name := firstNonEmptyStr(line["name"], url)
		start := time.Now()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url+"/System/Info/Public", nil)
		icon := "🔴"
		detail := "超时/离线"
		if err == nil {
			resp, err2 := client.Do(req)
			if err2 == nil {
				_ = resp.Body.Close()
				ms := time.Since(start).Milliseconds()
				if resp.StatusCode >= 200 && resp.StatusCode < 400 {
					if ms < 800 {
						icon = "🟢"
					} else {
						icon = "🟡"
					}
					detail = fmt.Sprintf("%d ms", ms)
				} else {
					detail = fmt.Sprintf("HTTP %d", resp.StatusCode)
				}
			}
		}
		sb.WriteString(fmt.Sprintf("%s <b>%s</b>：%s\n🔗 %s\n", icon, html.EscapeString(name), detail, html.EscapeString(url)))
	}
	s.botReply(ctx, api, msg, sb.String(), nil)
}

func (s *Service) cmdBotLibrary(ctx context.Context, api BotTelegramAPI, cfg map[string]any, msg *telegram.IncomingMessage, c botCommandContext) {
	if s.botEmby == nil || !s.botEmby.Configured() {
		s.botReply(ctx, api, msg, "❌ 媒体服务器尚未配置。", nil)
		return
	}
	counts, err := s.botEmby.GetItemCounts(ctx)
	if err != nil || counts == nil {
		s.botReply(ctx, api, msg, "❌ 无法获取媒体库信息。", nil)
		return
	}
	s.botReply(ctx, api, msg, fmt.Sprintf("📊 <b>媒体库统计</b>\n\n🎬 电影：<b>%d</b> 部\n📺 剧集：<b>%d</b> 部\n🎞️ 总集数：<b>%d</b> 集", counts.MovieCount, counts.SeriesCount, counts.EpisodeCount), nil)
}

func (s *Service) cmdBotBind115(ctx context.Context, api BotTelegramAPI, cfg map[string]any, msg *telegram.IncomingMessage, c botCommandContext) {
	b, ok := s.botRequireBinding(ctx, api, msg, c)
	if !ok {
		return
	}
	if !s.botVerifyBindingAlive(ctx, api, msg, b) {
		return
	}
	status := "unbound"
	exempt := false
	gate := ""
	if s.store.hasSQL() {
		var bound, ex int
		err := s.store.reader.QueryRowContext(ctx, `
			SELECT COALESCE(bound,0), COALESCE(exempt,0), COALESCE(gate_state,'')
			FROM cloud115_user_bindings WHERE user_id = ? OR lower(username) = lower(?) LIMIT 1`, b.EmbyUserID, b.EmbyUsername).Scan(&bound, &ex, &gate)
		if err == nil {
			if bound != 0 {
				status = "bound"
			}
			exempt = ex != 0
		}
	}
	var sb strings.Builder
	sb.WriteString("☁️ <b>115 网盘绑定状态</b>\n\n")
	switch status {
	case "bound":
		sb.WriteString("✅ 当前已绑定 115 网盘账号。\n")
	case "unbound":
		sb.WriteString("❌ 当前尚未绑定 115 网盘账号。\n")
	}
	if exempt {
		sb.WriteString("🛡️ 你已获得 115 绑定豁免。\n")
	}
	if gate != "" {
		sb.WriteString("📌 状态：" + html.EscapeString(gate) + "\n")
	}
	sb.WriteString("\n💡 请在用户中心完成 115 绑定。")
	s.botReply(ctx, api, msg, sb.String(), nil)
}

func (s *Service) cmdBotSearch(ctx context.Context, api BotTelegramAPI, cfg map[string]any, msg *telegram.IncomingMessage, c botCommandContext) {
	if !c.IsAdmin {
		s.botReply(ctx, api, msg, "❌ 该指令仅管理员可用。", nil)
		return
	}
	query := strings.TrimSpace(c.Args)
	if query == "" {
		s.setBotState(c.TGUserID, "search_input", nil)
		s.botReply(ctx, api, msg, "🔍 <b>搜索</b>\n\n请直接发送搜索关键词：", botCancelKeyboard())
		return
	}
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("🔍 <b>搜索：%s</b>\n\n", html.EscapeString(query)))
	found := false
	if s.botEmby != nil && s.botEmby.Configured() {
		items, err := s.botEmby.QueryItems(ctx, emby.ItemQueryOptions{
			IncludeTypes: []string{"Movie", "Series"},
			Recursive:    true,
			Limit:        5,
			SearchTerm:   query,
			Fields:       "ProductionYear,ProviderIds,Overview",
		})
		if err == nil {
			for i, it := range items {
				label := "🎬"
				if strings.EqualFold(it.Type, "Series") {
					label = "📺"
				}
				year := ""
				if it.ProductionYear > 0 {
					year = fmt.Sprintf(" (%d)", it.ProductionYear)
				}
				sb.WriteString(fmt.Sprintf("%d. %s <b>%s</b>%s\n", i+1, label, html.EscapeString(it.Name), year))
				found = true
			}
		}
	}
	if s.tmdb != nil {
		items, _, err := s.SearchMedia(ctx, query, "all", 1)
		if err == nil && len(items) > 0 {
			if found {
				sb.WriteString("\n<b>TMDB 结果</b>\n")
			}
			for i, it := range items {
				if i >= 5 {
					break
				}
				label := "🎬"
				if it.MediaType == "tv" {
					label = "📺"
				}
				year := ""
				if it.Year != "" {
					year = " (" + it.Year + ")"
				}
				sb.WriteString(fmt.Sprintf("%d. %s <b>%s</b>%s\n", i+1, label, html.EscapeString(it.Title), html.EscapeString(year)))
				found = true
			}
		}
	}
	if !found {
		sb.WriteString("📭 未找到相关影视。")
	}
	s.botReply(ctx, api, msg, sb.String(), nil)
}

func (s *Service) cmdBotNow(ctx context.Context, api BotTelegramAPI, cfg map[string]any, msg *telegram.IncomingMessage, c botCommandContext) {
	if !c.IsAdmin {
		s.botReply(ctx, api, msg, "❌ 该指令仅管理员可用。", nil)
		return
	}
	var sessions []BotSession
	if s.botAnalytics != nil {
		if ov, err := s.botAnalytics.BotOverview(ctx); err == nil {
			sessions = ov.Sessions
		}
	}
	if len(sessions) == 0 && s.botEmby != nil && s.botEmby.Configured() {
		if raw, err := s.botEmby.GetActiveSessions(ctx); err == nil {
			for _, it := range raw {
				if it.NowPlayingItem == nil {
					continue
				}
				itemName := it.NowPlayingItem.Name
				if it.NowPlayingItem.SeriesName != "" {
					itemName = it.NowPlayingItem.SeriesName + " - " + itemName
				}
				paused := false
				var pos, total int64
				if it.PlayState != nil {
					paused = it.PlayState.IsPaused
					pos = it.PlayState.PositionTicks
				}
				total = it.NowPlayingItem.RunTimeTicks
				sessions = append(sessions, BotSession{UserName: it.UserName, ItemName: itemName, Client: it.Client, DeviceName: it.DeviceName, Paused: paused, PositionTicks: pos, RunTimeTicks: total})
			}
		}
	}
	if len(sessions) == 0 {
		s.botReply(ctx, api, msg, "📡 当前没有正在播放的会话。", nil)
		return
	}
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("▶️ <b>正在播放</b> (%d)\n\n", len(sessions)))
	for i, se := range sessions {
		status := "▶️"
		if se.Paused {
			status = "⏸"
		}
		progress := ""
		if se.RunTimeTicks > 0 {
			pct := int(se.PositionTicks * 100 / se.RunTimeTicks)
			if pct < 0 {
				pct = 0
			}
			if pct > 100 {
				pct = 100
			}
			progress = fmt.Sprintf(" (%d%%)", pct)
		}
		sb.WriteString(fmt.Sprintf("%d. %s <b>%s</b>%s\n   👤 %s · %s / %s\n", i+1, status, html.EscapeString(firstNonEmptyStr(se.ItemName, "未知")), progress, html.EscapeString(firstNonEmptyStr(se.UserName, "未知")), html.EscapeString(firstNonEmptyStr(se.Client, "-")), html.EscapeString(firstNonEmptyStr(se.DeviceName, "-"))))
	}
	s.botReply(ctx, api, msg, sb.String(), nil)
}

func (s *Service) cmdBotLatest(ctx context.Context, api BotTelegramAPI, cfg map[string]any, msg *telegram.IncomingMessage, c botCommandContext) {
	if !c.IsAdmin {
		s.botReply(ctx, api, msg, "❌ 该指令仅管理员可用。", nil)
		return
	}
	var items []BotMediaSummary
	if s.botAnalytics != nil {
		if ov, err := s.botAnalytics.BotOverview(ctx); err == nil {
			items = ov.RecentAdded
		}
	}
	if len(items) == 0 && s.botEmby != nil && s.botEmby.Configured() {
		if raw, err := s.botEmby.QueryItems(ctx, emby.ItemQueryOptions{
			IncludeTypes: []string{"Movie", "Series"},
			Recursive:    true,
			Limit:        10,
			SortBy:       "DateCreated",
			SortOrder:    "Descending",
			Fields:       "ProductionYear,DateCreated,Overview",
		}); err == nil {
			for _, it := range raw {
				items = append(items, BotMediaSummary{ID: it.ID, Name: it.Name, Type: it.Type, Year: it.ProductionYear, Date: it.DateCreated})
			}
		}
	}
	if len(items) == 0 {
		s.botReply(ctx, api, msg, "📭 暂无最近入库内容。", nil)
		return
	}
	var sb strings.Builder
	sb.WriteString("🆕 <b>最近入库</b>\n\n")
	for i, it := range items {
		if i >= 10 {
			break
		}
		label := "🎬"
		if strings.EqualFold(it.Type, "Series") {
			label = "📺"
		}
		year := ""
		if it.Year > 0 {
			year = fmt.Sprintf(" (%d)", it.Year)
		}
		sb.WriteString(fmt.Sprintf("%d. %s <b>%s</b>%s\n", i+1, label, html.EscapeString(it.Name), year))
	}
	s.botReply(ctx, api, msg, sb.String(), nil)
}

func (s *Service) cmdBotRecent(ctx context.Context, api BotTelegramAPI, cfg map[string]any, msg *telegram.IncomingMessage, c botCommandContext) {
	if !c.IsAdmin {
		s.botReply(ctx, api, msg, "❌ 该指令仅管理员可用。", nil)
		return
	}
	if s.botAnalytics == nil {
		s.botReply(ctx, api, msg, "❌ 播放记录服务暂不可用。", nil)
		return
	}
	items, _, err := s.botAnalytics.BotHistory(ctx, "", "", 10, 0)
	if err != nil || len(items) == 0 {
		s.botReply(ctx, api, msg, "📭 暂无最近播放记录。", nil)
		return
	}
	var sb strings.Builder
	sb.WriteString("📜 <b>最近播放</b>\n\n")
	for i, it := range items {
		sb.WriteString(fmt.Sprintf("%d. <b>%s</b> · %s\n   👤 %s · ⏱ %s · %s\n", i+1, html.EscapeString(firstNonEmptyStr(it.ItemName, "未知")), html.EscapeString(firstNonEmptyStr(it.ItemType, "")), html.EscapeString(firstNonEmptyStr(it.UserName, "未知")), formatBotDuration(it.Duration), html.EscapeString(it.Date)))
	}
	s.botReply(ctx, api, msg, sb.String(), nil)
}

func (s *Service) cmdBotCalendar(ctx context.Context, api BotTelegramAPI, cfg map[string]any, msg *telegram.IncomingMessage, c botCommandContext) {
	if !c.IsAdmin {
		s.botReply(ctx, api, msg, "❌ 该指令仅管理员可用。", nil)
		return
	}
	var entries []BotCalendarEntry
	if s.botCalendar != nil {
		if list, err := s.botCalendar.BotTodayCalendar(ctx); err == nil {
			entries = list
		}
	}
	if len(entries) == 0 && s.botEmby != nil && s.botEmby.Configured() {
		today := s.nowFn().In(time.Local).Format("2006-01-02")
		if raw, err := s.botEmby.QueryItems(ctx, emby.ItemQueryOptions{
			IncludeTypes:    []string{"Episode"},
			Recursive:       true,
			MinPremiereDate: today + "T00:00:00Z",
			MaxPremiereDate: today + "T23:59:59Z",
			Limit:           30,
			Fields:          "Overview,PremiereDate",
		}); err == nil {
			for _, it := range raw {
				entries = append(entries, BotCalendarEntry{SeriesName: firstNonEmptyStr(it.SeriesName, it.Name), EpisodeTitle: it.Name, AirDate: today, Season: it.ParentIndexNumber, Episode: it.IndexNumber})
			}
		}
	}
	if len(entries) == 0 {
		s.botReply(ctx, api, msg, "📅 今日暂无剧集更新。", nil)
		return
	}
	var sb strings.Builder
	sb.WriteString("📅 <b>今日更新</b>\n\n")
	for i, e := range entries {
		if i >= 20 {
			break
		}
		title := firstNonEmptyStr(e.SeriesName, e.EpisodeTitle, "未知")
		sb.WriteString(fmt.Sprintf("• <b>%s</b>", html.EscapeString(title)))
		if e.Season > 0 || e.Episode > 0 {
			sb.WriteString(fmt.Sprintf(" S%02dE%02d", e.Season, e.Episode))
		}
		sb.WriteString("\n")
	}
	s.botReply(ctx, api, msg, sb.String(), nil)
}

func (s *Service) cmdBotWhois(ctx context.Context, api BotTelegramAPI, cfg map[string]any, msg *telegram.IncomingMessage, c botCommandContext) {
	if !c.IsAdmin {
		s.botReply(ctx, api, msg, "❌ 该指令仅管理员可用。", nil)
		return
	}
	name := strings.TrimSpace(c.Args)
	if name == "" {
		s.setBotState(c.TGUserID, "whois_input", nil)
		s.botReply(ctx, api, msg, "👤 <b>用户信息</b>\n\n请直接发送用户名：", botCancelKeyboard())
		return
	}
	var embyUser *emby.User
	if s.botEmby != nil && s.botEmby.Configured() {
		if users, err := s.botUsers(ctx); err == nil {
			for i := range users {
				if strings.EqualFold(strings.TrimSpace(users[i].Name), name) {
					u := users[i]
					embyUser = &u
					break
				}
			}
		}
	}
	uid := ""
	uname := name
	if embyUser != nil {
		uid = embyUser.ID
		uname = embyUser.Name
	}
	if uid == "" {
		if id, resolved := s.botFindMediaUserByName(ctx, name); id != "" {
			uid = id
			uname = firstNonEmptyStr(resolved, name)
		}
	}
	if uid == "" {
		s.botReply(ctx, api, msg, fmt.Sprintf("❌ 未找到用户：%s", html.EscapeString(name)), nil)
		return
	}
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("🔎 <b>用户信息：%s</b>\n\n", html.EscapeString(uname)))
	sb.WriteString("🆔 <b>用户 ID：</b><code>" + html.EscapeString(uid) + "</code>\n")
	if embyUser != nil {
		status := "✅ 正常"
		if embyUser.Policy.IsDisabled {
			status = "⛔ 已禁用"
		}
		sb.WriteString("🔰 <b>状态：</b>" + status + "\n")
		if embyUser.Policy.IsAdministrator {
			sb.WriteString("👑 <b>角色：</b>管理员\n")
		}
		if embyUser.LastLoginDate != "" {
			sb.WriteString("🕐 <b>最后登录：</b>" + html.EscapeString(embyUser.LastLoginDate) + "\n")
		}
		if embyUser.LastActivityDate != "" {
			sb.WriteString("📶 <b>最后活跃：</b>" + html.EscapeString(embyUser.LastActivityDate) + "\n")
		}
	}
	sb.WriteString(fmt.Sprintf("💰 <b>积分：</b>%d\n", s.botUserPoints(ctx, uid)))
	if exp := s.botUserExpiry(ctx, uid); exp != "" {
		sb.WriteString("⏳ <b>有效期至：</b>" + html.EscapeString(exp) + "\n")
	}
	if b, _ := s.botFindBindingByEmbyUserID(ctx, uid); b != nil {
		sb.WriteString(fmt.Sprintf("📱 <b>TG 绑定：</b>%s", html.EscapeString(firstNonEmptyStr(b.TGDisplayName, b.TGUsername, b.TGUserID))))
		if b.TGUsername != "" {
			sb.WriteString(" (@" + html.EscapeString(b.TGUsername) + ")")
		}
		sb.WriteString("\n")
	} else {
		sb.WriteString("📱 <b>TG 绑定：</b>未绑定\n")
	}
	s.botReply(ctx, api, msg, sb.String(), nil)
}

func (s *Service) cmdBotEmbyRestart(ctx context.Context, api BotTelegramAPI, cfg map[string]any, msg *telegram.IncomingMessage, c botCommandContext) {
	if !c.IsAdmin {
		s.botReply(ctx, api, msg, "❌ 该指令仅管理员可用。", nil)
		return
	}
	if s.botEmby == nil || !s.botEmby.Configured() {
		s.botReply(ctx, api, msg, "❌ 媒体服务器尚未配置。", nil)
		return
	}
	if strings.ToLower(strings.TrimSpace(c.Args)) != "confirm" {
		s.botReply(ctx, api, msg, "⚠️ 确认要重启媒体服务器吗？\n\n发送 <code>/emby_restart confirm</code> 确认执行。", nil)
		return
	}
	if err := s.botEmby.RestartServer(ctx); err != nil {
		s.botReply(ctx, api, msg, "❌ 重启失败："+html.EscapeString(err.Error()), nil)
		return
	}
	s.botReply(ctx, api, msg, "✅ 已发送重启指令，媒体服务器将在稍后恢复。", nil)
}

func (s *Service) cmdBotBindChannel(ctx context.Context, api BotTelegramAPI, cfg map[string]any, msg *telegram.IncomingMessage, tgID string, isAdmin bool, args string) {
	channelID := strings.TrimSpace(args)
	if channelID == "" {
		s.botReply(ctx, api, msg, "💡 使用方法：<code>/bind_channel 频道ID</code>", nil)
		return
	}
	if !s.store.hasSQL() {
		s.botReply(ctx, api, msg, "❌ 暂时无法绑定频道。", nil)
		return
	}
	nowStr := formatSQLiteClock(s.nowFn())
	s.store.writeMu.Lock()
	_, err := s.store.writer.ExecContext(ctx, `
		INSERT INTO tg_channel_bindings (channel_id, tg_user_id, channel_title, bound_at) VALUES (?, ?, ?, ?)
		ON CONFLICT(channel_id) DO UPDATE SET tg_user_id = excluded.tg_user_id, bound_at = excluded.bound_at`,
		channelID, tgID, "", nowStr)
	s.store.writeMu.Unlock()
	if err != nil {
		s.botReply(ctx, api, msg, "❌ 绑定频道失败，请稍后重试。", nil)
		return
	}
	s.botReply(ctx, api, msg, fmt.Sprintf("✅ 已绑定频道 <code>%s</code>。", html.EscapeString(channelID)), nil)
}

func (s *Service) cmdBotUnbindChannel(ctx context.Context, api BotTelegramAPI, cfg map[string]any, msg *telegram.IncomingMessage, tgID string, isAdmin bool, args string) {
	channelID := strings.TrimSpace(args)
	if channelID == "" {
		s.botReply(ctx, api, msg, "💡 使用方法：<code>/unbind_channel 频道ID</code>", nil)
		return
	}
	if !s.store.hasSQL() {
		s.botReply(ctx, api, msg, "❌ 暂时无法解绑频道。", nil)
		return
	}
	s.store.writeMu.Lock()
	if isAdmin {
		_, _ = s.store.writer.ExecContext(ctx, `DELETE FROM tg_channel_bindings WHERE channel_id = ?`, channelID)
	} else {
		_, _ = s.store.writer.ExecContext(ctx, `DELETE FROM tg_channel_bindings WHERE channel_id = ? AND tg_user_id = ?`, channelID, tgID)
	}
	s.store.writeMu.Unlock()
	s.botReply(ctx, api, msg, fmt.Sprintf("✅ 已解绑频道 <code>%s</code>。", html.EscapeString(channelID)), nil)
}

func (s *Service) cmdBotCheck(ctx context.Context, api BotTelegramAPI, cfg map[string]any, msg *telegram.IncomingMessage, c botCommandContext) {
	if c.IsAdmin && !c.IsGroup {
		var sb strings.Builder
		sb.WriteString("🔍 <b>服务器连通性检查</b>\n\n")
		if s.botEmby != nil && s.botEmby.Configured() {
			start := time.Now()
			if err := s.botEmby.Ping(ctx); err == nil {
				sb.WriteString(fmt.Sprintf("🟢 媒体服务器：正常 (%d ms)\n", time.Since(start).Milliseconds()))
			} else {
				sb.WriteString("🔴 媒体服务器：" + html.EscapeString(err.Error()) + "\n")
			}
		} else {
			sb.WriteString("⚪ 媒体服务器：未配置\n")
		}
		if s.store.hasSQL() {
			if err := s.store.reader.PingContext(ctx); err == nil {
				sb.WriteString("🟢 数据库：正常\n")
			} else {
				sb.WriteString("🔴 数据库：" + html.EscapeString(err.Error()) + "\n")
			}
		}
		sb.WriteString("🟢 Telegram 机器人：运行中")
		s.botReply(ctx, api, msg, sb.String(), nil)
		return
	}
	b, ok := s.botRequireBinding(ctx, api, msg, c)
	if !ok {
		return
	}
	if !s.botVerifyBindingAlive(ctx, api, msg, b) {
		return
	}
	expiry := s.botUserExpiry(ctx, b.EmbyUserID)
	if mediaExpiry, ok := s.botMediaServerExpiry(ctx, b.EmbyUsername); ok {
		expiry = mediaExpiry
	}
	status := "✅ 账号正常"
	if exp := parseBotDate(expiry); !exp.IsZero() && exp.Before(s.nowFn().In(time.Local)) {
		status = "⚠️ 账号已过期（" + expiry + "）"
	} else if expiry != "" {
		status += "，有效期至 " + expiry
	}
	s.botReply(ctx, api, msg, fmt.Sprintf("✅ 检查完成\n\n👤 %s\n%s", html.EscapeString(b.EmbyUsername), status), nil)
}
