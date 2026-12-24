package community

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"math/big"
	"strings"
	"time"

	"mediahub-go/internal/gateway/emby"
	"mediahub-go/internal/gateway/telegram"
)

func botRandomPassword(n int) string {
	const alphabet = "abcdefghijkmnpqrstuvwxyzABCDEFGHJKLMNPQRSTUVWXYZ23456789"
	if n <= 0 {
		n = 10
	}
	out := make([]byte, n)
	for i := range out {
		v, err := rand.Int(rand.Reader, big.NewInt(int64(len(alphabet))))
		if err != nil {
			out[i] = alphabet[0]
			continue
		}
		out[i] = alphabet[v.Int64()]
	}
	return string(out)
}

func validBotUsername(name string) (string, string) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", "用户名不能为空"
	}
	if len([]rune(name)) < 2 {
		return "", "用户名至少需要 2 个字符"
	}
	if len([]rune(name)) > 16 {
		return "", fmt.Sprintf("用户名最多 16 个字符，当前 %d 个字符", len([]rune(name)))
	}
	var bad []string
	for _, r := range name {
		ok := (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') ||
			(r >= 0x4e00 && r <= 0x9fa5) || r == '_' || r == '-' || r == '.' || r == '@'
		if !ok {
			bad = append(bad, string(r))
		}
	}
	if len(bad) > 0 {
		return "", "用户名包含不支持的字符：" + strings.Join(bad, ", ") + "\n\n只允许字母、数字、中文、下划线(_)、连字符(-)、@ 和 ."
	}
	return name, ""
}

func (s *Service) botUsernameTaken(ctx context.Context, name string) bool {
	if s.botEmby != nil && s.botEmby.Configured() {
		if users, err := s.botUsers(ctx); err == nil {
			for _, u := range users {
				if strings.EqualFold(strings.TrimSpace(u.Name), name) {
					return true
				}
			}
		}
	}
	// Also avoid colliding with an existing legacy points account name.
	if s.store.hasSQL() {
		var count int
		_ = s.store.reader.QueryRowContext(ctx, `SELECT COUNT(*) FROM users_meta WHERE lower(COALESCE(remark,'')) = lower(?)`, name).Scan(&count)
		if count > 0 {
			return true
		}
	}
	return false
}

func (s *Service) botOpenRegAllowed(ctx context.Context, cfg map[string]any) (bool, string) {
	if !anyToBool(cfg["user_bot_open_reg"], false) {
		return false, "❌ 开放注册未开启，请联系管理员获取注册码后使用 <code>/code 注册码</code>。"
	}
	mode := strings.ToLower(strings.TrimSpace(anyToString(cfg["user_bot_reg_quota_mode"])))
	if mode == "" {
		mode = "total"
	}
	quota := anyToInt(cfg["user_bot_reg_quota"], 0)
	if quota <= 0 {
		quota = anyToInt(cfg["user_bot_reg_daily_limit"], 0)
	}
	if quota <= 0 {
		quota = anyToInt(cfg["user_bot_reg_total_limit"], 0)
	}
	maxReg := anyToInt(cfg["user_bot_max_reg"], 0)
	if mode == "batch" && quota > 0 {
		used := anyToInt(cfg["user_bot_reg_batch_used"], 0)
		if used >= quota {
			return false, "❌ 本次开放注册名额已用完，请联系管理员。"
		}
	}
	if maxReg > 0 {
		totalUsers := 0
		if s.botEmby != nil && s.botEmby.Configured() {
			if users, err := s.botUsers(ctx); err == nil {
				totalUsers = len(users)
			}
		}
		if totalUsers == 0 {
			if all, err := s.botAllBindings(ctx); err == nil {
				totalUsers = len(all)
			}
		}
		if totalUsers >= maxReg {
			return false, "❌ 用户数量已达上限，开放注册已自动关闭。"
		}
	}
	if mode != "batch" && quota > 0 {
		totalUsers := 0
		if s.botEmby != nil && s.botEmby.Configured() {
			if users, err := s.botUsers(ctx); err == nil {
				totalUsers = len(users)
			}
		}
		if totalUsers == 0 {
			if all, err := s.botAllBindings(ctx); err == nil {
				totalUsers = len(all)
			}
		}
		if totalUsers >= quota {
			return false, "❌ 注册名额已满，请联系管理员。"
		}
	}
	return true, ""
}

func (s *Service) cmdBotRegister(ctx context.Context, api BotTelegramAPI, cfg map[string]any, msg *telegram.IncomingMessage, c botCommandContext) {
	if c.IsGroup {
		s.botReply(ctx, api, msg, "请私聊机器人使用 /register 注册。", nil)
		return
	}
	if existing, _ := s.botBinding(ctx, c.TGUserID); existing != nil && strings.TrimSpace(existing.EmbyUserID) != "" {
		s.botReply(ctx, api, msg, fmt.Sprintf("❌ 你已经绑定了账号 <b>%s</b>，无需重复注册。", html.EscapeString(existing.EmbyUsername)), nil)
		return
	}
	ok, deny := s.botOpenRegAllowed(ctx, cfg)
	if !ok {
		s.botReply(ctx, api, msg, deny, nil)
		return
	}
	s.setBotState(c.TGUserID, "register_name", nil)
	markup := botInlineKeyboard([]map[string]any{botButton("❌ 取消", "ub_cancel_state")})
	s.botReply(ctx, api, msg, "🆕 <b>注册新账号</b>\n\n请输入你想要的用户名（支持字母、数字、中文、下划线(_)、连字符(-)、@、.）：", markup)
}

func (s *Service) cmdBotCode(ctx context.Context, api BotTelegramAPI, cfg map[string]any, msg *telegram.IncomingMessage, c botCommandContext) {
	if c.IsGroup {
		s.botReply(ctx, api, msg, "请私聊机器人使用 /code 注册码。", nil)
		return
	}
	if existing, _ := s.botBinding(ctx, c.TGUserID); existing != nil && strings.TrimSpace(existing.EmbyUserID) != "" {
		s.botReply(ctx, api, msg, "❌ 你已经绑定了账号，如需续期请使用 /renew 续期码。", nil)
		return
	}
	code := strings.TrimSpace(c.Args)
	if code == "" {
		s.setBotState(c.TGUserID, "code_input", nil)
		s.botReply(ctx, api, msg, "🎟️ <b>注册码</b>\n\n请直接发送注册码：", botCancelKeyboard())
		return
	}
	if !s.store.hasSQL() {
		s.botReply(ctx, api, msg, "❌ 注册码校验失败，请稍后重试。", nil)
		return
	}
	var days, used, maxUses int
	err := s.store.reader.QueryRowContext(ctx, `
		SELECT COALESCE(days,30), COALESCE(used_count,0), COALESCE(max_uses,1)
		FROM invitations WHERE code = ? AND status = 0 AND (type = 'register' OR type IS NULL)`, code).Scan(&days, &used, &maxUses)
	if errors.Is(err, sql.ErrNoRows) {
		s.botReply(ctx, api, msg, "❌ 注册码无效、已被使用或不是注册码。", nil)
		return
	}
	if err != nil {
		s.botReply(ctx, api, msg, "❌ 注册码验证失败，请稍后重试。", nil)
		return
	}
	if used >= maxUses {
		s.botReply(ctx, api, msg, "❌ 该注册码已达使用上限。", nil)
		return
	}
	s.setBotState(c.TGUserID, "code_input_name", map[string]any{"code": code})
	markup := botInlineKeyboard([]map[string]any{botButton("❌ 取消", "ub_cancel_state")})
	s.botReply(ctx, api, msg, "🎟️ <b>注册码验证成功！</b>\n\n请输入你想要的用户名（支持字母、数字、中文、下划线(_)、连字符(-)、@、.）：", markup)
}

type botInviteInfo struct {
	Days           int
	TemplateUserID string
	Routes         string
	RouteMode      string
}

func (s *Service) botLoadInvite(ctx context.Context, code string) (*botInviteInfo, error) {
	if !s.store.hasSQL() {
		return nil, ErrServiceUnavailable
	}
	var info botInviteInfo
	err := s.store.reader.QueryRowContext(ctx, `
		SELECT COALESCE(days,30), COALESCE(template_user_id,''), COALESCE(routes,''), COALESCE(route_mode,'block')
		FROM invitations WHERE code = ? AND status = 0 AND (type = 'register' OR type IS NULL)`, code).
		Scan(&info.Days, &info.TemplateUserID, &info.Routes, &info.RouteMode)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrInvalidArgument
	}
	if err != nil {
		return nil, err
	}
	if info.Days <= 0 {
		info.Days = 30
	}
	return &info, nil
}

func (s *Service) botConsumeInvite(ctx context.Context, code string) (bool, error) {
	if !s.store.hasSQL() {
		return false, ErrServiceUnavailable
	}
	s.store.writeMu.Lock()
	defer s.store.writeMu.Unlock()
	res, err := s.store.writer.ExecContext(ctx, `
		UPDATE invitations
		SET used_count = used_count + 1, used_at = datetime('now','localtime')
		WHERE code = ? AND status = 0 AND used_count < max_uses AND (type = 'register' OR type IS NULL)`, code)
	if err != nil {
		return false, err
	}
	aff, _ := res.RowsAffected()
	if aff == 0 {
		return false, nil
	}
	_, _ = s.store.writer.ExecContext(ctx, `UPDATE invitations SET status = 1 WHERE code = ? AND used_count >= max_uses`, code)
	return true, nil
}

func (s *Service) botRollbackInvite(ctx context.Context, code string) {
	if !s.store.hasSQL() || strings.TrimSpace(code) == "" {
		return
	}
	s.store.writeMu.Lock()
	defer s.store.writeMu.Unlock()
	_, _ = s.store.writer.ExecContext(ctx, `
		UPDATE invitations SET used_count = CASE WHEN used_count > 0 THEN used_count - 1 ELSE 0 END, status = 0
		WHERE code = ? AND status = 1`, code)
}

func (s *Service) completeBotRegister(ctx context.Context, api BotTelegramAPI, cfg map[string]any, msg *telegram.IncomingMessage, tgID, tgDisplay, rawName, code, regType string) {
	s.clearBotState(tgID)
	if c, _ := s.botBinding(ctx, tgID); c != nil && strings.TrimSpace(c.EmbyUserID) != "" {
		s.botReply(ctx, api, msg, "❌ 你已经绑定了账号，无需重复注册。", nil)
		return
	}
	if s.botEmby == nil || !s.botEmby.Configured() {
		s.botReply(ctx, api, msg, "❌ 媒体服务器尚未配置，暂时无法注册。", nil)
		return
	}
	username, errMsg := validBotUsername(rawName)
	if errMsg != "" {
		s.botReply(ctx, api, msg, "❌ "+html.EscapeString(errMsg), nil)
		return
	}
	if s.botUsernameTaken(ctx, username) {
		s.botReply(ctx, api, msg, fmt.Sprintf("❌ 用户名 <b>%s</b> 已被占用，请换一个。", html.EscapeString(username)), nil)
		return
	}

	days := 30
	templateUser := strings.TrimSpace(anyToString(cfg["user_bot_template_user"]))
	routeMode := strings.TrimSpace(anyToString(cfg["user_bot_route_mode"]))
	routes := ""
	if routeMode == "allow" {
		routes = strings.TrimSpace(anyToString(cfg["user_bot_allow_routes"]))
	} else {
		routeMode = "block"
		routes = strings.TrimSpace(anyToString(cfg["user_bot_block_routes"]))
	}

	if regType == "code" {
		info, err := s.botLoadInvite(ctx, code)
		if err != nil {
			s.botReply(ctx, api, msg, "❌ 注册码无效、已被使用或不是注册码。", nil)
			return
		}
		days = info.Days
		if strings.TrimSpace(info.TemplateUserID) != "" {
			templateUser = info.TemplateUserID
		}
		if strings.TrimSpace(info.Routes) != "" {
			routes = info.Routes
		}
		if strings.TrimSpace(info.RouteMode) != "" {
			routeMode = info.RouteMode
		}
		consumed, err := s.botConsumeInvite(ctx, code)
		if err != nil || !consumed {
			s.botReply(ctx, api, msg, "❌ 注册码无效、已达到使用上限或已被使用。", nil)
			return
		}
	} else {
		ok, deny := s.botOpenRegAllowed(ctx, cfg)
		if !ok {
			s.botReply(ctx, api, msg, deny, nil)
			return
		}
		days = anyToInt(cfg["user_bot_reg_days"], 30)
		if days <= 0 {
			days = 30
		}
	}

	password := botRandomPassword(10)
	created, err := s.botEmby.CreateUserWithPassword(ctx, username, password)
	if err != nil || created == nil || strings.TrimSpace(created.ID) == "" {
		if regType == "code" {
			s.botRollbackInvite(ctx, code)
		}
		s.botReply(ctx, api, msg, "❌ 创建账号失败，请稍后重试。", nil)
		return
	}
	rollback := func() {
		if created.ID != "" {
			_ = s.botEmby.DeleteUser(ctx, created.ID)
		}
		if regType == "code" {
			s.botRollbackInvite(ctx, code)
		}
	}
	// Copy template policy when configured, otherwise grant full library access.
	policy := emby.UserPolicy{
		IsAdministrator:          false,
		IsDisabled:               false,
		IsHidden:                 false,
		EnableAllFolders:         true,
		EnableContentDownloading: true,
	}
	if strings.TrimSpace(templateUser) != "" {
		if tpl, err := s.botEmby.GetUserByID(ctx, templateUser); err == nil && tpl != nil {
			policy = tpl.Policy
			policy.IsAdministrator = false
			policy.IsDisabled = false
			policy.IsHidden = false
		}
	}
	_ = s.botEmby.UpdateUserPolicy(ctx, created.ID, policy)

	canonicalID := s.botCanonicalUserID(ctx, username, created.ID)
	if canonicalID == "" {
		canonicalID = created.ID
	}
	now := s.nowFn().In(time.Local)
	expireDate := now.AddDate(0, 0, days).Format("2006-01-02")
	if err := s.botSaveRegisteredMeta(ctx, canonicalID, expireDate, routeMode, routes); err != nil {
		rollback()
		s.botReply(ctx, api, msg, "❌ 注册失败，请稍后重试。", nil)
		return
	}
	if !strings.HasPrefix(strings.TrimSpace(tgID), "-") {
		if err := s.botUpsertBinding(ctx, TGBinding{
			TGUserID:      tgID,
			EmbyUserID:    canonicalID,
			EmbyUsername:  username,
			TGDisplayName: tgDisplay,
			NotifyEnabled: true,
			BoundAt:       formatSQLiteClock(s.nowFn()),
		}); err != nil {
			s.botReply(ctx, api, msg, "❌ 账号已创建，但绑定 Telegram 失败，请联系管理员。", nil)
			return
		}
	}
	s.botRegisterLog(ctx, tgID, username, canonicalID, regType)
	if regType == "open" {
		used := anyToInt(cfg["user_bot_reg_batch_used"], 0)
		_ = s.updateBotSettingKV(ctx, "user_bot_reg_batch_used", used+1)
	}
	// Notify administrators about the new registration.
	if anyToBool(cfg["user_bot_open_reg_notify_user"], false) {
		notify := fmt.Sprintf("🎟️ <b>新用户注册</b>\n\n👤 %s\n📅 有效期：%s\n📱 渠道：TG 机器人", html.EscapeString(username), expireDate)
		for _, adminID := range splitCSVTrimmed(anyToString(cfg["tg_chat_id"])) {
			_, _ = s.botSend(ctx, api, adminID, notify, nil)
		}
	}
	s.botReply(ctx, api, msg, fmt.Sprintf("🎉 <b>注册成功！</b>\n\n👤 用户名：<code>%s</code>\n🔑 密码：<code>%s</code>\n📅 有效期至：%s\n\n💡 请妥善保管密码，可发送 /password 修改密码。", html.EscapeString(username), html.EscapeString(password), expireDate), nil)
}

func (s *Service) botSaveRegisteredMeta(ctx context.Context, userID, expireDate, routeMode, routes string) error {
	if !s.store.hasSQL() {
		return nil
	}
	nowStr := formatSQLiteTime(s.nowFn())
	allowRoutes, blockRoutes := "", ""
	if routeMode == "allow" {
		allowRoutes = routes
	} else {
		blockRoutes = routes
	}
	s.store.writeMu.Lock()
	defer s.store.writeMu.Unlock()
	_, err := s.store.writer.ExecContext(ctx, `
		INSERT INTO users_meta (user_id, expire_date, allow_routes, block_routes, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT(user_id) DO UPDATE SET
			expire_date = excluded.expire_date,
			allow_routes = CASE WHEN excluded.allow_routes <> '' THEN excluded.allow_routes ELSE users_meta.allow_routes END,
			block_routes = CASE WHEN excluded.block_routes <> '' THEN excluded.block_routes ELSE users_meta.block_routes END,
			updated_at = excluded.updated_at`,
		userID, expireDate, allowRoutes, blockRoutes, formatSQLiteClock(s.nowFn()), nowStr)
	return err
}

func (s *Service) updateBotSettingKV(ctx context.Context, key string, val any) error {
	if s == nil || s.store == nil {
		return nil
	}
	s.botSettingsMu.Lock()
	defer s.botSettingsMu.Unlock()
	existing := map[string]any{}
	if ok, err := s.getKVJSON(ctx, "bot_settings", &existing); err != nil {
		return err
	} else if !ok || existing == nil {
		existing = map[string]any{}
	}
	existing[key] = val
	return s.setKVJSON(ctx, "bot_settings", existing)
}

// ---------------- Renew & Password ----------------

func (s *Service) cmdBotRenew(ctx context.Context, api BotTelegramAPI, cfg map[string]any, msg *telegram.IncomingMessage, c botCommandContext) {
	if c.IsGroup {
		s.botReply(ctx, api, msg, "请私聊机器人使用 /renew 续期码。", nil)
		return
	}
	b, ok := s.botRequireBinding(ctx, api, msg, c)
	if !ok {
		return
	}
	code := strings.TrimSpace(c.Args)
	if code == "" {
		s.setBotState(c.TGUserID, "renew_input", nil)
		s.botReply(ctx, api, msg, "📅 <b>续期码</b>\n\n请直接发送续期码：", botCancelKeyboard())
		return
	}
	days, expireDate, err := s.redeemCodeAtomicCompat(ctx, code, b.EmbyUserID, b.EmbyUsername)
	if err != nil {
		s.botReply(ctx, api, msg, "❌ 续期失败："+html.EscapeString(strings.TrimPrefix(err.Error(), ErrInvalidArgument.Error()+": ")), nil)
		return
	}
	if exp, err := s.botUpdateUserExpiry(ctx, b.EmbyUserID, days); err == nil && exp != "" {
		expireDate = exp
	}
	s.botReply(ctx, api, msg, fmt.Sprintf("✅ <b>续期成功！</b>\n\n📅 延长 <b>%d</b> 天\n⏳ 有效期至：<b>%s</b>", days, html.EscapeString(expireDate)), nil)
}

func (s *Service) cmdBotPassword(ctx context.Context, api BotTelegramAPI, cfg map[string]any, msg *telegram.IncomingMessage, c botCommandContext) {
	if c.IsGroup {
		s.botReply(ctx, api, msg, "请私聊机器人使用 /password 修改密码。", nil)
		return
	}
	b, ok := s.botRequireBinding(ctx, api, msg, c)
	if !ok {
		return
	}
	if !s.botVerifyBindingAlive(ctx, api, msg, b) {
		return
	}
	args := strings.TrimSpace(c.Args)
	fields := strings.Fields(args)
	if len(fields) >= 2 {
		s.completeBotPasswordChange(ctx, api, cfg, msg, c.TGUserID, fields[0], fields[1])
		return
	}
	s.setBotState(c.TGUserID, "change_pwd_current", nil)
	markup := botInlineKeyboard([]map[string]any{botButton("❌ 取消", "ub_cancel_state")})
	s.botReply(ctx, api, msg, "🔐 <b>修改密码</b>\n\n请发送当前密码（或直接发送 <code>/password 当前密码 新密码</code>）：\n\n⚠️ 新密码至少 8 位", markup)
}

func (s *Service) completeBotPasswordChange(ctx context.Context, api BotTelegramAPI, cfg map[string]any, msg *telegram.IncomingMessage, tgID, currentPwd, newPwd string) {
	b, err := s.botBinding(ctx, tgID)
	if err != nil || b == nil || strings.TrimSpace(b.EmbyUserID) == "" {
		s.botReply(ctx, api, msg, "❌ 请先绑定账号。", nil)
		return
	}
	if len(strings.TrimSpace(newPwd)) < 8 {
		s.botReply(ctx, api, msg, "❌ 新密码至少 8 位，请检查后重试。", nil)
		return
	}
	if s.botEmby == nil || !s.botEmby.Configured() {
		s.botReply(ctx, api, msg, "❌ 媒体服务器尚未配置。", nil)
		return
	}
	auth, cleanupSession, err := authenticateForTokenUse(ctx, s.botEmby, s.botEmby.AuthenticateByName, b.EmbyUsername, currentPwd)
	defer cleanupSession()
	if err != nil || auth == nil || strings.TrimSpace(auth.User.ID) == "" {
		s.botReply(ctx, api, msg, "❌ 当前密码错误，请检查后重试。", nil)
		return
	}
	targetID := strings.TrimSpace(auth.User.ID)
	if err := s.botEmby.SetUserPasswordWithToken(ctx, targetID, currentPwd, newPwd, auth.AccessToken); err != nil {
		s.botReply(ctx, api, msg, "❌ 修改密码失败，请稍后重试。", nil)
		return
	}
	s.botReply(ctx, api, msg, "✅ <b>密码修改成功！</b>\n\n新密码：<code>"+html.EscapeString(newPwd)+"</code>\n\n请妥善保管你的密码。", nil)
}

// ---------------- Redemption callback ----------------

func (s *Service) callbackBotRedeem(ctx context.Context, api BotTelegramAPI, cfg map[string]any, cq *telegram.CallbackQuery, chatID, tgID, itemID string) {
	b, _ := s.botBinding(ctx, tgID)
	if b == nil || strings.TrimSpace(b.EmbyUserID) == "" {
		_, _ = s.botSend(ctx, api, chatID, "❌ 请先私聊机器人绑定账号。", nil)
		return
	}
	pcfg := s.botPointConfigs(ctx)
	var items []map[string]any
	if raw := strings.TrimSpace(pcfg["store_items"]); raw != "" {
		_ = json.Unmarshal([]byte(raw), &items)
	}
	var item map[string]any
	for _, it := range items {
		if anyToString(it["id"]) == itemID {
			item = it
			break
		}
	}
	if item == nil {
		_, _ = s.botSend(ctx, api, chatID, "❌ 商品不存在。", nil)
		return
	}
	cost := anyToInt(item["cost"], 0)
	name := firstNonEmptyStr(anyToString(item["name"]), itemID)
	if cost <= 0 {
		_, _ = s.botSend(ctx, api, chatID, "❌ 商品价格无效。", nil)
		return
	}
	if s.botUserPoints(ctx, b.EmbyUserID) < cost {
		_, _ = s.botSend(ctx, api, chatID, fmt.Sprintf("❌ 积分不足！需要 %d 积分。", cost), nil)
		return
	}
	typ := strings.ToLower(strings.TrimSpace(anyToString(item["type"])))
	switch typ {
	case "renew":
		days := anyToInt(item["val"], 0)
		if days <= 0 {
			days = 30
		}
		if _, err := s.botAddPoints(ctx, b.EmbyUserID, b.EmbyUsername, -cost, "商城兑换: "+name); err != nil {
			_, _ = s.botSend(ctx, api, chatID, "❌ 兑换失败，请稍后重试。", nil)
			return
		}
		exp, err := s.botUpdateUserExpiry(ctx, b.EmbyUserID, days)
		if err != nil {
			_, _ = s.botAddPoints(ctx, b.EmbyUserID, b.EmbyUsername, cost, "兑换失败退回")
			_, _ = s.botSend(ctx, api, chatID, "❌ 兑换失败，请稍后重试。", nil)
			return
		}
		_, _ = s.botSend(ctx, api, chatID, fmt.Sprintf("✅ <b>兑换成功！</b>\n\n🎁 %s\n📅 有效期至：%s\n📊 当前余额：%d 积分", html.EscapeString(name), html.EscapeString(exp), s.botUserPoints(ctx, b.EmbyUserID)), nil)
	default:
		_, _ = s.botSend(ctx, api, chatID, "❌ 该商品暂不支持在机器人内兑换，请前往用户中心。", nil)
	}
}
