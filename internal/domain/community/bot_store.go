package community

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

// ---------------- Bindings & Bot Users ----------------

type botVirtualBindingKey struct{}

func withBotVirtualBinding(ctx context.Context, b *TGBinding) context.Context {
	if b == nil {
		return ctx
	}
	return context.WithValue(ctx, botVirtualBindingKey{}, b)
}

func botVirtualBindingFromContext(ctx context.Context) *TGBinding {
	if ctx == nil {
		return nil
	}
	b, _ := ctx.Value(botVirtualBindingKey{}).(*TGBinding)
	return b
}

func (s *Service) botBinding(ctx context.Context, tgUserID string) (*TGBinding, error) {
	if err := s.ensureCompatSchema(ctx); err != nil {
		return nil, err
	}
	tgUserID = strings.TrimSpace(tgUserID)
	if tgUserID == "" {
		return nil, nil
	}
	virtualFallback := func() (*TGBinding, error) {
		if vb := botVirtualBindingFromContext(ctx); vb != nil && strings.TrimSpace(vb.TGUserID) == tgUserID {
			cp := *vb
			return &cp, nil
		}
		return nil, nil
	}
	if !s.store.hasSQL() {
		cs := s.compatState()
		cs.mu.RLock()
		b, ok := cs.tgBindings[tgUserID]
		cs.mu.RUnlock()
		if !ok || b == nil {
			return virtualFallback()
		}
		cp := *b
		return &cp, nil
	}
	var b TGBinding
	var notify int
	err := s.store.reader.QueryRowContext(ctx, `
		SELECT tg_user_id, COALESCE(emby_user_id,''), COALESCE(emby_username,''), COALESCE(tg_username,''),
		       COALESCE(tg_display_name,''), COALESCE(notify_enabled,0), COALESCE(bound_at,'')
		FROM tg_user_bindings WHERE tg_user_id = ?`, tgUserID).
		Scan(&b.TGUserID, &b.EmbyUserID, &b.EmbyUsername, &b.TGUsername, &b.TGDisplayName, &notify, &b.BoundAt)
	if errors.Is(err, sql.ErrNoRows) {
		return virtualFallback()
	}
	if err != nil {
		return nil, err
	}
	b.NotifyEnabled = notify != 0
	return &b, nil
}

func (s *Service) botUpsertBinding(ctx context.Context, b TGBinding) error {
	if err := s.ensureCompatSchema(ctx); err != nil {
		return err
	}
	b.TGUserID = strings.TrimSpace(b.TGUserID)
	if b.TGUserID == "" {
		return ErrInvalidArgument
	}
	if strings.TrimSpace(b.BoundAt) == "" {
		b.BoundAt = formatSQLiteClock(s.nowFn())
	}
	if !s.store.hasSQL() {
		cs := s.compatState()
		cs.mu.Lock()
		if cs.tgBindings == nil {
			cs.tgBindings = make(map[string]*TGBinding)
		}
		cp := b
		cs.tgBindings[b.TGUserID] = &cp
		cs.mu.Unlock()
		return nil
	}
	notify := 0
	if b.NotifyEnabled {
		notify = 1
	}
	s.store.writeMu.Lock()
	defer s.store.writeMu.Unlock()
	_, err := s.store.writer.ExecContext(ctx, `
		INSERT INTO tg_user_bindings (tg_user_id, emby_user_id, emby_username, tg_username, tg_display_name, bound_at, notify_enabled)
		VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(tg_user_id) DO UPDATE SET
			emby_user_id = excluded.emby_user_id,
			emby_username = excluded.emby_username,
			tg_username = excluded.tg_username,
			tg_display_name = excluded.tg_display_name,
			notify_enabled = excluded.notify_enabled`,
		b.TGUserID, b.EmbyUserID, b.EmbyUsername, b.TGUsername, b.TGDisplayName, b.BoundAt, notify)
	return err
}

func (s *Service) botDeleteBinding(ctx context.Context, tgUserID string) error {
	if err := s.ensureCompatSchema(ctx); err != nil {
		return err
	}
	tgUserID = strings.TrimSpace(tgUserID)
	if !s.store.hasSQL() {
		cs := s.compatState()
		cs.mu.Lock()
		delete(cs.tgBindings, tgUserID)
		cs.mu.Unlock()
		return nil
	}
	s.store.writeMu.Lock()
	defer s.store.writeMu.Unlock()
	_, err := s.store.writer.ExecContext(ctx, `DELETE FROM tg_user_bindings WHERE tg_user_id = ?`, tgUserID)
	return err
}

func (s *Service) botSetNotify(ctx context.Context, tgUserID string, enabled bool) error {
	if err := s.ensureCompatSchema(ctx); err != nil {
		return err
	}
	if !s.store.hasSQL() {
		cs := s.compatState()
		cs.mu.Lock()
		if b, ok := cs.tgBindings[tgUserID]; ok {
			b.NotifyEnabled = enabled
		}
		cs.mu.Unlock()
		return nil
	}
	val := 0
	if enabled {
		val = 1
	}
	s.store.writeMu.Lock()
	defer s.store.writeMu.Unlock()
	_, err := s.store.writer.ExecContext(ctx, `UPDATE tg_user_bindings SET notify_enabled = ? WHERE tg_user_id = ?`, val, tgUserID)
	return err
}

func (s *Service) botAllBindings(ctx context.Context) ([]TGBinding, error) {
	if err := s.ensureCompatSchema(ctx); err != nil {
		return nil, err
	}
	if !s.store.hasSQL() {
		cs := s.compatState()
		cs.mu.RLock()
		out := make([]TGBinding, 0, len(cs.tgBindings))
		for _, b := range cs.tgBindings {
			if b != nil {
				out = append(out, *b)
			}
		}
		cs.mu.RUnlock()
		return out, nil
	}
	rows, err := s.store.reader.QueryContext(ctx, `
		SELECT tg_user_id, COALESCE(emby_user_id,''), COALESCE(emby_username,''), COALESCE(tg_username,''),
		       COALESCE(tg_display_name,''), COALESCE(notify_enabled,0), COALESCE(bound_at,'')
		FROM tg_user_bindings`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]TGBinding, 0)
	for rows.Next() {
		var b TGBinding
		var notify int
		if err := rows.Scan(&b.TGUserID, &b.EmbyUserID, &b.EmbyUsername, &b.TGUsername, &b.TGDisplayName, &notify, &b.BoundAt); err != nil {
			return nil, err
		}
		b.NotifyEnabled = notify != 0
		out = append(out, b)
	}
	return out, rows.Err()
}

func (s *Service) botFindBindingByUsername(ctx context.Context, raw string) (*TGBinding, error) {
	username := strings.TrimSpace(raw)
	username = strings.TrimPrefix(username, "@")
	if username == "" {
		return nil, nil
	}
	all, err := s.botAllBindings(ctx)
	if err != nil {
		return nil, err
	}
	for i := range all {
		b := all[i]
		if strings.EqualFold(b.TGUsername, username) || strings.EqualFold(b.EmbyUsername, username) {
			return &b, nil
		}
	}
	return nil, nil
}

func (s *Service) botFindBindingByEmbyUserID(ctx context.Context, embyUserID string) (*TGBinding, error) {
	embyUserID = strings.TrimSpace(embyUserID)
	if embyUserID == "" {
		return nil, nil
	}
	all, err := s.botAllBindings(ctx)
	if err != nil {
		return nil, err
	}
	for i := range all {
		if strings.EqualFold(all[i].EmbyUserID, embyUserID) {
			return &all[i], nil
		}
	}
	return nil, nil
}

func (s *Service) recordBotUser(ctx context.Context, tgUserID, name string) {
	if strings.HasPrefix(strings.TrimSpace(tgUserID), "-") {
		return
	}
	if err := s.ensureCompatSchema(ctx); err != nil {
		return
	}
	tgUserID = strings.TrimSpace(tgUserID)
	if tgUserID == "" {
		return
	}
	nowStr := formatSQLiteClock(s.nowFn())
	if !s.store.hasSQL() {
		return
	}
	s.store.writeMu.Lock()
	defer s.store.writeMu.Unlock()
	_, _ = s.store.writer.ExecContext(ctx, `
		INSERT INTO tg_bot_users (tg_user_id, tg_name, first_seen, last_seen)
		VALUES (?, ?, ?, ?)
		ON CONFLICT(tg_user_id) DO UPDATE SET tg_name = excluded.tg_name, last_seen = excluded.last_seen`,
		tgUserID, strings.TrimSpace(name), nowStr, nowStr)
}

func (s *Service) botIsBlacklisted(ctx context.Context, tgUserID string) bool {
	if err := s.ensureCompatSchema(ctx); err != nil {
		return false
	}
	if !s.store.hasSQL() {
		cs := s.compatState()
		cs.mu.RLock()
		_, ok := cs.tgBlacklist[tgUserID]
		cs.mu.RUnlock()
		return ok
	}
	var count int
	_ = s.store.reader.QueryRowContext(ctx, `SELECT COUNT(*) FROM tg_user_blacklist WHERE tg_user_id = ?`, tgUserID).Scan(&count)
	return count > 0
}

func (s *Service) botChannelBinding(ctx context.Context, channelID string) (*TGBinding, error) {
	if err := s.ensureCompatSchema(ctx); err != nil {
		return nil, err
	}
	if !s.store.hasSQL() {
		return nil, nil
	}
	var tgUserID string
	err := s.store.reader.QueryRowContext(ctx, `SELECT COALESCE(tg_user_id,'') FROM tg_channel_bindings WHERE channel_id = ?`, channelID).Scan(&tgUserID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &TGBinding{TGUserID: tgUserID}, nil
}

// ---------------- Legacy Points Backend ----------------

func (s *Service) botPointConfigs(ctx context.Context) map[string]string {
	cfg, err := s.loadPointConfigsCompat(ctx)
	if err != nil || cfg == nil {
		return defaultPointConfigs()
	}
	return cfg
}

func cfgEnabled(cfg map[string]string, key string, def bool) bool {
	v, ok := cfg[key]
	if !ok || strings.TrimSpace(v) == "" {
		return def
	}
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes", "on":
		return true
	case "0", "false", "no", "off":
		return false
	}
	return def
}

func cfgInt(cfg map[string]string, key string, def int) int {
	v, ok := cfg[key]
	if !ok {
		return def
	}
	n := 0
	if _, err := fmt.Sscanf(strings.TrimSpace(v), "%d", &n); err != nil {
		return def
	}
	return n
}

func (s *Service) botUserPoints(ctx context.Context, userID string) int {
	if !s.store.hasSQL() || strings.TrimSpace(userID) == "" {
		return 0
	}
	var points int
	err := s.store.reader.QueryRowContext(ctx, `SELECT COALESCE(points,0) FROM users_meta WHERE user_id = ?`, userID).Scan(&points)
	if err == nil {
		return points
	}
	// Fallback to the most recent point_logs balance for databases where
	// users_meta was not backfilled yet.
	var balance int
	if err := s.store.reader.QueryRowContext(ctx, `SELECT COALESCE(balance,0) FROM point_logs WHERE user_id = ? ORDER BY id DESC LIMIT 1`, userID).Scan(&balance); err == nil {
		return balance
	}
	return 0
}

func (s *Service) botUserExpiry(ctx context.Context, userID string) string {
	if !s.store.hasSQL() || strings.TrimSpace(userID) == "" {
		return ""
	}
	var exp string
	_ = s.store.reader.QueryRowContext(ctx, `SELECT COALESCE(expire_date,'') FROM users_meta WHERE user_id = ?`, userID).Scan(&exp)
	return strings.TrimSpace(exp)
}

func (s *Service) botAddPoints(ctx context.Context, userID, username string, delta int, action string) (int, error) {
	if delta == 0 {
		return s.botUserPoints(ctx, userID), nil
	}
	if !s.store.hasSQL() {
		return 0, ErrServiceUnavailable
	}
	if strings.TrimSpace(userID) == "" {
		return 0, ErrInvalidArgument
	}
	nowStr := formatSQLiteClock(s.nowFn())
	s.store.writeMu.Lock()
	defer s.store.writeMu.Unlock()
	tx, err := s.store.writer.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx, `
		INSERT OR IGNORE INTO users_meta (user_id, points, created_at, updated_at) VALUES (?, 0, ?, ?)`,
		userID, nowStr, formatSQLiteTime(s.nowFn())); err != nil {
		return 0, err
	}
	var balance int
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(points,0) FROM users_meta WHERE user_id = ?`, userID).Scan(&balance); err != nil {
		return 0, err
	}
	if balance+delta < 0 {
		return 0, ErrInsufficientPoints
	}
	newBalance := balance + delta
	if _, err := tx.ExecContext(ctx, `UPDATE users_meta SET points = ?, updated_at = ? WHERE user_id = ?`,
		newBalance, formatSQLiteTime(s.nowFn()), userID); err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO point_logs (user_id, username, action, amount, balance, created_at)
		VALUES (?, ?, ?, ?, ?, ?)`, userID, username, action, delta, newBalance, nowStr); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return newBalance, nil
}

// botTransferPoints moves points atomically between two legacy point accounts.
func (s *Service) botTransferPoints(ctx context.Context, fromID, fromName, toID, toName string, amount int, fromAction, toAction string) error {
	if amount <= 0 {
		return ErrInvalidArgument
	}
	if fromID == toID {
		return ErrInvalidArgument
	}
	if !s.store.hasSQL() {
		return ErrServiceUnavailable
	}
	nowStr := formatSQLiteClock(s.nowFn())
	updated := formatSQLiteTime(s.nowFn())
	s.store.writeMu.Lock()
	defer s.store.writeMu.Unlock()
	tx, err := s.store.writer.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	for _, uid := range []string{fromID, toID} {
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO users_meta (user_id, points, created_at, updated_at) VALUES (?, 0, ?, ?)`, uid, nowStr, updated); err != nil {
			return err
		}
	}
	var fromBalance int
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(points,0) FROM users_meta WHERE user_id = ?`, fromID).Scan(&fromBalance); err != nil {
		return err
	}
	if fromBalance < amount {
		return ErrInsufficientPoints
	}
	var toBalance int
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(points,0) FROM users_meta WHERE user_id = ?`, toID).Scan(&toBalance); err != nil {
		return err
	}
	newFrom := fromBalance - amount
	newTo := toBalance + amount
	if _, err := tx.ExecContext(ctx, `UPDATE users_meta SET points = ?, updated_at = ? WHERE user_id = ?`, newFrom, updated, fromID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE users_meta SET points = ?, updated_at = ? WHERE user_id = ?`, newTo, updated, toID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO point_logs (user_id, username, action, amount, balance, created_at) VALUES (?, ?, ?, ?, ?, ?)`,
		fromID, fromName, fromAction, -amount, newFrom, nowStr); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO point_logs (user_id, username, action, amount, balance, created_at) VALUES (?, ?, ?, ?, ?, ?)`,
		toID, toName, toAction, amount, newTo, nowStr); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Service) botCheckinStreak(ctx context.Context, userID string) (int, string) {
	if !s.store.hasSQL() || strings.TrimSpace(userID) == "" {
		return 0, ""
	}
	var count int
	var last string
	err := s.store.reader.QueryRowContext(ctx, `SELECT COALESCE(streak_count,0), COALESCE(last_checkin,'') FROM point_checkin_streak WHERE user_id = ?`, userID).Scan(&count, &last)
	if err != nil {
		return 0, ""
	}
	return count, strings.TrimSpace(last)
}

func (s *Service) botSaveCheckinStreak(ctx context.Context, userID string, count int, last string) {
	if !s.store.hasSQL() {
		return
	}
	s.store.writeMu.Lock()
	defer s.store.writeMu.Unlock()
	_, _ = s.store.writer.ExecContext(ctx, `
		INSERT INTO point_checkin_streak (user_id, streak_count, last_checkin) VALUES (?, ?, ?)
		ON CONFLICT(user_id) DO UPDATE SET streak_count = excluded.streak_count, last_checkin = excluded.last_checkin`,
		userID, count, last)
}

func (s *Service) botHasCheckedInToday(ctx context.Context, userID string) bool {
	if !s.store.hasSQL() {
		return false
	}
	today := s.nowFn().In(time.Local).Format("2006-01-02")
	var count int
	_ = s.store.reader.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM point_logs
		WHERE user_id = ? AND action LIKE '每日签到%' AND date(created_at, 'localtime') = ?`, userID, today).Scan(&count)
	return count > 0
}

func (s *Service) botPointRank(ctx context.Context, limit int) ([]map[string]any, error) {
	if limit <= 0 {
		limit = 10
	}
	if !s.store.hasSQL() {
		return nil, nil
	}
	rows, err := s.store.reader.QueryContext(ctx, `
		SELECT m.user_id, COALESCE(m.points,0),
		       COALESCE((SELECT l.username FROM point_logs l WHERE l.user_id = m.user_id AND COALESCE(l.username,'') <> '' ORDER BY l.id DESC LIMIT 1), '')
		FROM users_meta m WHERE COALESCE(m.points,0) > 0 ORDER BY m.points DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]map[string]any, 0, limit)
	for rows.Next() {
		var uid, name string
		var points int
		if err := rows.Scan(&uid, &points, &name); err != nil {
			return nil, err
		}
		out = append(out, map[string]any{"user_id": uid, "username": name, "points": points})
	}
	// Fill missing names from bindings.
	allBindings, _ := s.botAllBindings(ctx)
	for i := range out {
		if strings.TrimSpace(anyToString(out[i]["username"])) != "" {
			continue
		}
		uid := anyToString(out[i]["user_id"])
		for _, b := range allBindings {
			if strings.EqualFold(b.EmbyUserID, uid) {
				out[i]["username"] = firstNonEmptyStr(b.EmbyUsername, b.TGDisplayName, b.TGUsername, uid)
				break
			}
		}
	}
	return out, rows.Err()
}

// botResolveBindingUserID returns the bound media account for a Telegram user.
func (s *Service) botResolveBindingUserID(ctx context.Context, tgUserID string) (*TGBinding, string) {
	b, err := s.botBinding(ctx, tgUserID)
	if err != nil || b == nil || strings.TrimSpace(b.EmbyUserID) == "" {
		return nil, ""
	}
	return b, strings.TrimSpace(b.EmbyUserID)
}

// botFindMediaUserByName resolves an Emby/FBZ user by name, with a fallback to
// legacy point-log usernames so old bindings keep working after the FBZ switch.
func (s *Service) botFindMediaUserByName(ctx context.Context, name string) (id, resolvedName string) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", ""
	}
	if s.botEmby != nil && s.botEmby.Configured() {
		users, err := s.botUsers(ctx)
		if err == nil {
			for _, u := range users {
				if strings.EqualFold(strings.TrimSpace(u.Name), name) {
					return strings.TrimSpace(u.ID), strings.TrimSpace(u.Name)
				}
			}
		}
	}
	if s.store.hasSQL() {
		var uid, uname string
		err := s.store.reader.QueryRowContext(ctx, `
			SELECT user_id, COALESCE(username,'') FROM point_logs
			WHERE lower(username) = lower(?) AND COALESCE(username,'') <> ''
			ORDER BY id DESC LIMIT 1`, name).Scan(&uid, &uname)
		if err == nil && strings.TrimSpace(uid) != "" {
			return strings.TrimSpace(uid), firstNonEmptyStr(uname, name)
		}
	}
	return "", ""
}

// botMediaUserExists reports whether the bound media account still exists.
// Legacy bindings hold old Emby IDs while FBZ uses UUIDs, so match by ID first
// and then by username.
func (s *Service) botMediaUserExists(ctx context.Context, binding *TGBinding) bool {
	if binding == nil {
		return false
	}
	if s.botEmby == nil || !s.botEmby.Configured() {
		return true
	}
	// Positive hits come from the short-lived cache; anything not found is
	// re-checked live so a freshly created account is never unbound.
	if users, err := s.botUsers(ctx); err == nil {
		bindingID := strings.TrimSpace(binding.EmbyUserID)
		for _, u := range users {
			if bindingID != "" && strings.EqualFold(strings.TrimSpace(u.ID), bindingID) {
				return true
			}
			if strings.EqualFold(strings.TrimSpace(u.Name), strings.TrimSpace(binding.EmbyUsername)) {
				return true
			}
		}
	}
	if strings.TrimSpace(binding.EmbyUserID) != "" {
		if u, err := s.botEmby.GetUserByID(ctx, binding.EmbyUserID); err == nil && u != nil && strings.TrimSpace(u.ID) != "" {
			return true
		}
	}
	users, err := s.botEmby.GetUsers(ctx)
	if err != nil {
		// Upstream unavailable: do not unbind a valid account because of a
		// transient media-server error.
		return true
	}
	for _, u := range users {
		if strings.EqualFold(strings.TrimSpace(u.Name), strings.TrimSpace(binding.EmbyUsername)) {
			return true
		}
	}
	return false
}

// botUpdateUserExpiry extends (or sets) the legacy users_meta expiry date.
func (s *Service) botUpdateUserExpiry(ctx context.Context, userID string, days int) (string, error) {
	if !s.store.hasSQL() || strings.TrimSpace(userID) == "" {
		return "", ErrServiceUnavailable
	}
	now := s.nowFn().In(time.Local)
	base := now
	var prev string
	_ = s.store.reader.QueryRowContext(ctx, `SELECT COALESCE(expire_date,'') FROM users_meta WHERE user_id = ?`, userID).Scan(&prev)
	if prev != "" {
		if parsed := parseBotDate(prev); !parsed.IsZero() && parsed.After(base) {
			base = parsed
		}
	}
	exp := base.AddDate(0, 0, days).Format("2006-01-02")
	nowStr := formatSQLiteTime(s.nowFn())
	s.store.writeMu.Lock()
	defer s.store.writeMu.Unlock()
	_, err := s.store.writer.ExecContext(ctx, `
		INSERT INTO users_meta (user_id, expire_date, points, created_at, updated_at) VALUES (?, ?, 0, ?, ?)
		ON CONFLICT(user_id) DO UPDATE SET expire_date = excluded.expire_date, updated_at = excluded.updated_at`,
		userID, exp, formatSQLiteClock(now), nowStr)
	if err != nil {
		return "", err
	}
	return exp, nil
}

func parseBotDate(raw string) time.Time {
	raw = strings.TrimSpace(raw)
	for _, layout := range []string{"2006-01-02", "2006-01-02 15:04:05", time.RFC3339, "2006-01-02T15:04:05.000Z"} {
		if t, err := time.ParseInLocation(layout, raw, time.Local); err == nil {
			return t
		}
	}
	return time.Time{}
}

func parseEmbyPublicLines(configFile map[string]any) []map[string]string {
	raw := strings.TrimSpace(anyToString(configFile["emby_public_url"]))
	if raw == "" {
		return nil
	}
	var arr []map[string]any
	if err := json.Unmarshal([]byte(raw), &arr); err != nil {
		// Also tolerate an already-decoded slice from config.
		if slice, ok := configFile["emby_public_url"].([]any); ok {
			for _, item := range slice {
				if m, ok := item.(map[string]any); ok {
					arr = append(arr, m)
				}
			}
		}
	}
	out := make([]map[string]string, 0, len(arr))
	for _, item := range arr {
		name := strings.TrimSpace(anyToString(item["name"]))
		url := strings.TrimSpace(anyToString(item["url"]))
		if url == "" {
			continue
		}
		out = append(out, map[string]string{"name": name, "url": url})
	}
	return out
}

// parseEmbyPublicMainURL extracts the primary public URL from emby_public_url
// (JSON line array, decoded slice, or plain URL string).
func parseEmbyPublicMainURL(configFile map[string]any) string {
	rawVal := configFile["emby_public_url"]
	if rawVal == nil {
		return ""
	}
	raw := strings.TrimSpace(anyToString(rawVal))
	if strings.HasPrefix(raw, "http://") || strings.HasPrefix(raw, "https://") {
		return strings.TrimRight(raw, "/")
	}
	var arr []map[string]any
	if err := json.Unmarshal([]byte(raw), &arr); err != nil {
		if slice, ok := rawVal.([]any); ok {
			for _, item := range slice {
				if m, ok := item.(map[string]any); ok {
					arr = append(arr, m)
				}
			}
		}
	}
	firstURL := ""
	for _, item := range arr {
		url := strings.TrimRight(strings.TrimSpace(anyToString(item["url"])), "/")
		if url == "" {
			continue
		}
		if anyToBool(item["is_main"], false) {
			return url
		}
		if firstURL == "" {
			firstURL = url
		}
	}
	return firstURL
}

func (s *Service) botRegisterLog(ctx context.Context, tgUserID, username, userID, regType string) {
	if err := s.ensureCompatSchema(ctx); err != nil {
		return
	}
	nowStr := formatSQLiteClock(s.nowFn())
	if !s.store.hasSQL() {
		cs := s.compatState()
		cs.mu.Lock()
		cs.regLogNextID++
		cs.regLogs = append(cs.regLogs, RegLogEntry{
			ID:           cs.regLogNextID,
			TGUserID:     tgUserID,
			EmbyUsername: username,
			EmbyUserID:   userID,
			RegType:      regType,
			CreatedAt:    nowStr,
		})
		cs.mu.Unlock()
		return
	}
	s.store.writeMu.Lock()
	defer s.store.writeMu.Unlock()
	_, _ = s.store.writer.ExecContext(ctx, `
		INSERT INTO tg_reg_logs (tg_user_id, emby_username, emby_user_id, reg_type, created_at)
		VALUES (?, ?, ?, ?, ?)`, tgUserID, username, userID, regType, nowStr)
}

func (s *Service) botRegCounts(ctx context.Context) (total, today int) {
	if err := s.ensureCompatSchema(ctx); err != nil {
		return 0, 0
	}
	todayStr := s.nowFn().In(time.Local).Format("2006-01-02")
	if !s.store.hasSQL() {
		cs := s.compatState()
		cs.mu.RLock()
		for _, l := range cs.regLogs {
			total++
			if strings.HasPrefix(l.CreatedAt, todayStr) {
				today++
			}
		}
		cs.mu.RUnlock()
		return total, today
	}
	_ = s.store.reader.QueryRowContext(ctx, `SELECT COUNT(*) FROM tg_reg_logs`).Scan(&total)
	_ = s.store.reader.QueryRowContext(ctx, `SELECT COUNT(*) FROM tg_reg_logs WHERE date(created_at, 'localtime') = ?`, todayStr).Scan(&today)
	return total, today
}

// botSortedUserIDs is a small helper for deterministic output in tests.
func botSortedUserIDs(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
