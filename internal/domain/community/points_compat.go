package community

import (
	"context"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
)

func (s *Service) mountPointsAdminCompatRoutes(r chi.Router) {
	r.Get("/api/points", s.handleAdminPointsOverview)
	r.Get("/api/points/analytics", s.handleAdminPointsAnalytics)
	r.Get("/api/points/config", s.handleAdminPointsConfigGet)
	r.Post("/api/points/config", s.handleAdminPointsConfigSave)
	r.Post("/api/points/config/simulate", s.handleAdminPointsConfigSimulate)
	r.Get("/api/points/logs", s.handleAdminPointsLogs)
	r.Get("/api/points/users", s.handleAdminPointsUsers)
	r.Post("/api/points/batch_update", s.handleAdminPointsBatchUpdate)
	r.Post("/api/points/pk/clear", s.handleAdminPointsPKClear)
}

func (s *Service) loadPointConfigsCompat(ctx context.Context) (map[string]string, error) {
	cfg := defaultPointConfigs()
	if err := s.ensureCompatSchema(ctx); err != nil {
		return nil, err
	}
	if !s.store.hasSQL() {
		cs := s.compatState()
		cs.mu.RLock()
		for k, v := range cs.pointConfigs {
			cfg[k] = v
		}
		cs.mu.RUnlock()
		return cfg, nil
	}
	rows, err := s.store.reader.QueryContext(ctx, `SELECT key, COALESCE(value,'') FROM point_config`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err == nil && strings.TrimSpace(k) != "" {
			cfg[k] = v
		}
	}
	return cfg, rows.Err()
}

func (s *Service) savePointConfigsCompat(ctx context.Context, updates map[string]string) (map[string]string, error) {
	if err := s.ensureCompatSchema(ctx); err != nil {
		return nil, err
	}
	nowStr := formatSQLiteTime(s.nowFn())
	if !s.store.hasSQL() {
		cs := s.compatState()
		cs.mu.Lock()
		for k, v := range updates {
			cs.pointConfigs[k] = v
		}
		cs.mu.Unlock()
		return s.loadPointConfigsCompat(ctx)
	}
	s.store.writeMu.Lock()
	defer s.store.writeMu.Unlock()
	tx, err := s.store.writer.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	for k, v := range updates {
		k = strings.TrimSpace(k)
		if k == "" {
			continue
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO point_config (key, value, updated_at)
			VALUES (?, ?, ?)
			ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
			k, v, nowStr); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return s.loadPointConfigsCompat(ctx)
}

func (s *Service) listAllPointUsersCompat(ctx context.Context) ([]PointsBalance, error) {
	if err := s.store.ensureSchemaIfNeeded(ctx); err != nil {
		return nil, err
	}
	today := s.nowFn().UTC().Format("2006-01-02")
	if !s.store.hasSQL() {
		s.store.memMu.RLock()
		defer s.store.memMu.RUnlock()
		out := make([]PointsBalance, 0, len(s.store.memPoints))
		for _, pb := range s.store.memPoints {
			cp := *pb
			cp.CheckedInToday = cp.LastCheckinDate == today
			out = append(out, cp)
		}
		sort.Slice(out, func(i, j int) bool {
			if out[i].Balance != out[j].Balance {
				return out[i].Balance > out[j].Balance
			}
			return out[i].UserID < out[j].UserID
		})
		return out, nil
	}
	rows, err := s.store.reader.QueryContext(ctx, `
		SELECT user_id, COALESCE(username,''), balance, total_earned, total_spent, streak_count, COALESCE(last_checkin_date,''), COALESCE(updated_at,'')
		FROM user_points ORDER BY balance DESC, user_id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]PointsBalance, 0)
	for rows.Next() {
		var pb PointsBalance
		if err := rows.Scan(&pb.UserID, &pb.Username, &pb.Balance, &pb.TotalEarned, &pb.TotalSpent, &pb.StreakCount, &pb.LastCheckinDate, &pb.UpdatedAt); err != nil {
			return nil, err
		}
		pb.CheckedInToday = pb.LastCheckinDate == today
		out = append(out, pb)
	}
	return out, rows.Err()
}

func (s *Service) listPointLogsCompat(ctx context.Context, userID, actionType string, limit, offset int) ([]PointTransaction, int, error) {
	if err := s.store.ensureSchemaIfNeeded(ctx); err != nil {
		return nil, 0, err
	}
	if !s.store.hasSQL() {
		s.store.memMu.RLock()
		defer s.store.memMu.RUnlock()
		filtered := make([]PointTransaction, 0, len(s.store.memPointTx))
		for i := len(s.store.memPointTx) - 1; i >= 0; i-- {
			tx := s.store.memPointTx[i]
			if userID != "" && tx.UserID != userID {
				continue
			}
			if actionType != "" && actionType != "all" && !strings.EqualFold(tx.Action, actionType) {
				continue
			}
			filtered = append(filtered, tx)
		}
		total := len(filtered)
		if offset >= total {
			return []PointTransaction{}, total, nil
		}
		end := offset + limit
		if end > total {
			end = total
		}
		return filtered[offset:end], total, nil
	}

	var conds []string
	var args []any
	if userID != "" {
		conds = append(conds, "user_id = ?")
		args = append(args, userID)
	}
	if actionType != "" && actionType != "all" {
		conds = append(conds, "action = ?")
		args = append(args, actionType)
	}
	where := ""
	if len(conds) > 0 {
		where = " WHERE " + strings.Join(conds, " AND ")
	}
	var total int
	if err := s.store.reader.QueryRowContext(ctx, `SELECT COUNT(*) FROM point_transactions`+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	qArgs := append(append([]any(nil), args...), limit, offset)
	rows, err := s.store.reader.QueryContext(ctx, `
		SELECT id, user_id, COALESCE(username,''), action, amount, balance_after, COALESCE(ref_type,''), COALESCE(ref_id,''), COALESCE(note,''), COALESCE(created_at,'')
		FROM point_transactions`+where+` ORDER BY id DESC LIMIT ? OFFSET ?`, qArgs...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := make([]PointTransaction, 0)
	for rows.Next() {
		var tx PointTransaction
		if err := rows.Scan(&tx.ID, &tx.UserID, &tx.Username, &tx.Action, &tx.Amount, &tx.BalanceAfter, &tx.RefType, &tx.RefID, &tx.Note, &tx.CreatedAt); err != nil {
			return nil, 0, err
		}
		out = append(out, tx)
	}
	return out, total, rows.Err()
}

// ---------------- Legacy Points Table Helpers ----------------

// legacyPointsMode reports whether the production legacy points tables
// (point_logs + users_meta.points) exist and contain data. When true, the
// admin points page reads real legacy data instead of empty Go-only tables.
func (s *Service) legacyPointsMode(ctx context.Context) bool {
	if s == nil || s.store == nil || !s.store.hasSQL() {
		return false
	}
	var tableCount int
	if err := s.store.reader.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='point_logs'`).Scan(&tableCount); err != nil || tableCount == 0 {
		return false
	}
	var logCount int
	if err := s.store.reader.QueryRowContext(ctx, `SELECT COUNT(*) FROM point_logs`).Scan(&logCount); err == nil && logCount > 0 {
		return true
	}
	var pointsCount int
	if err := s.store.reader.QueryRowContext(ctx, `SELECT COUNT(*) FROM users_meta WHERE COALESCE(points,0) <> 0`).Scan(&pointsCount); err == nil && pointsCount > 0 {
		return true
	}
	return false
}

type legacyPointUser struct {
	ID              string `json:"id"`
	Name            string `json:"name"`
	Points          int    `json:"points"`
	LastActive      string `json:"last_active"`
	UserID          string `json:"user_id"`
	Username        string `json:"username"`
	Balance         int    `json:"balance"`
	TotalEarned     int    `json:"total_earned"`
	TotalSpent      int    `json:"total_spent"`
	StreakCount     int    `json:"streak_count"`
	LastCheckinDate string `json:"last_checkin_date"`
	CheckedInToday  bool   `json:"checked_in_today"`
}

func formatLegacyLastActive(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "从未活跃"
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02T15:04:05.0000000Z", "2006-01-02T15:04:05Z", "2006-01-02T15:04:05.000Z"} {
		if ts, err := time.Parse(layout, raw); err == nil {
			return ts.In(time.Local).Format("2006-01-02T15:04:05")
		}
	}
	return raw
}

func (s *Service) legacyPointsUsers(ctx context.Context) ([]legacyPointUser, error) {
	pointsMap := make(map[string]int)
	rows, err := s.store.reader.QueryContext(ctx, `SELECT user_id, COALESCE(points,0) FROM users_meta`)
	if err == nil {
		for rows.Next() {
			var uid string
			var pts int
			if rows.Scan(&uid, &pts) == nil && strings.TrimSpace(uid) != "" {
				pointsMap[uid] = pts
			}
		}
		_ = rows.Close()
	}

	namesFromLogs := make(map[string]string)
	if logRows, lErr := s.store.reader.QueryContext(ctx, `SELECT user_id, username FROM point_logs WHERE COALESCE(username,'') <> '' ORDER BY id DESC LIMIT 2000`); lErr == nil {
		for logRows.Next() {
			var uid, uname string
			if logRows.Scan(&uid, &uname) == nil {
				if _, exists := namesFromLogs[uid]; !exists && strings.TrimSpace(uname) != "" {
					namesFromLogs[uid] = uname
				}
			}
		}
		_ = logRows.Close()
	}

	type legacyPointAgg struct {
		earned          int
		spent           int
		streak          int
		lastCheckinDate string
	}
	aggMap := make(map[string]legacyPointAgg)
	if aggRows, aErr := s.store.reader.QueryContext(ctx, `
		SELECT user_id,
		       COALESCE(SUM(CASE WHEN amount > 0 THEN amount ELSE 0 END), 0),
		       COALESCE(SUM(CASE WHEN amount < 0 THEN -amount ELSE 0 END), 0),
		       COALESCE(MAX(CASE WHEN action LIKE '每日签到%' THEN date(created_at, 'localtime') END), '')
		FROM point_logs GROUP BY user_id`); aErr == nil {
		for aggRows.Next() {
			var uid string
			var earned, spent int
			var lastCheckin string
			if aggRows.Scan(&uid, &earned, &spent, &lastCheckin) == nil {
				aggMap[uid] = legacyPointAgg{earned: earned, spent: spent, lastCheckinDate: lastCheckin}
			}
		}
		_ = aggRows.Close()
	}
	todayLocal := s.nowFn().In(time.Local).Format("2006-01-02")

	embyUsers := make(map[string]EmbyUserInfo)
	embyOrder := make([]string, 0)
	if s.embyUsers != nil {
		if list, eErr := s.embyUsers.ListCommunityUsers(ctx); eErr == nil {
			for _, u := range list {
				uid := strings.TrimSpace(u.ID)
				if uid == "" {
					continue
				}
				if _, exists := embyUsers[uid]; !exists {
					embyOrder = append(embyOrder, uid)
				}
				embyUsers[uid] = u
			}
		}
	}

	out := make([]legacyPointUser, 0, len(embyOrder)+len(pointsMap))
	seen := make(map[string]struct{}, len(embyOrder)+len(pointsMap))
	for _, uid := range embyOrder {
		u := embyUsers[uid]
		name := firstNonEmptyStr(u.Name, namesFromLogs[uid], uid)
		lastActive := formatLegacyLastActive(u.LastActivityDate)
		pts := pointsMap[uid]
		seen[uid] = struct{}{}
		agg := aggMap[uid]
		out = append(out, legacyPointUser{
			ID:              uid,
			Name:            name,
			Points:          pts,
			LastActive:      lastActive,
			UserID:          uid,
			Username:        name,
			Balance:         pts,
			TotalEarned:     agg.earned,
			TotalSpent:      agg.spent,
			StreakCount:     agg.streak,
			LastCheckinDate: agg.lastCheckinDate,
			CheckedInToday:  agg.lastCheckinDate == todayLocal,
		})
	}
	for uid, pts := range pointsMap {
		if _, ok := seen[uid]; ok {
			continue
		}
		name := firstNonEmptyStr(namesFromLogs[uid], uid)
		agg := aggMap[uid]
		out = append(out, legacyPointUser{
			ID:              uid,
			Name:            name,
			Points:          pts,
			LastActive:      "从未活跃",
			UserID:          uid,
			Username:        name,
			Balance:         pts,
			TotalEarned:     agg.earned,
			TotalSpent:      agg.spent,
			StreakCount:     agg.streak,
			LastCheckinDate: agg.lastCheckinDate,
			CheckedInToday:  agg.lastCheckinDate == todayLocal,
		})
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Points != out[j].Points {
			return out[i].Points > out[j].Points
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

func (s *Service) legacyPointLogs(ctx context.Context, userID, actionType string, page, pageSize int) ([]map[string]any, int, error) {
	if page < 1 {
		page = 1
	}
	if pageSize < 1 {
		pageSize = 50
	}
	if pageSize > 200 {
		pageSize = 200
	}
	conds := make([]string, 0, 2)
	args := make([]any, 0, 4)
	if strings.TrimSpace(userID) != "" {
		conds = append(conds, "user_id = ?")
		args = append(args, strings.TrimSpace(userID))
	}
	if strings.TrimSpace(actionType) != "" && !strings.EqualFold(strings.TrimSpace(actionType), "all") {
		conds = append(conds, "action LIKE ?")
		args = append(args, "%"+strings.TrimSpace(actionType)+"%")
	}
	where := ""
	if len(conds) > 0 {
		where = " WHERE " + strings.Join(conds, " AND ")
	}
	var total int
	if err := s.store.reader.QueryRowContext(ctx, `SELECT COUNT(*) FROM point_logs`+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	offset := (page - 1) * pageSize
	qArgs := append(append([]any{}, args...), pageSize, offset)
	rows, err := s.store.reader.QueryContext(ctx, `
		SELECT id, COALESCE(user_id,''), COALESCE(username,''), COALESCE(action,''),
		       COALESCE(amount,0), COALESCE(balance,0), COALESCE(datetime(created_at,'localtime'),'')
		FROM point_logs`+where+` ORDER BY created_at DESC, id DESC LIMIT ? OFFSET ?`, qArgs...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := make([]map[string]any, 0)
	for rows.Next() {
		var id int64
		var uid, username, action, createdAt string
		var amount, balance int
		if err := rows.Scan(&id, &uid, &username, &action, &amount, &balance, &createdAt); err != nil {
			return nil, 0, err
		}
		username = firstNonEmptyStr(username, "未知用户")
		out = append(out, map[string]any{
			"id":            id,
			"user_id":       uid,
			"username":      username,
			"action":        action,
			"amount":        amount,
			"balance":       balance,
			"balance_after": balance,
			"created_at":    createdAt,
		})
	}
	return out, total, rows.Err()
}

func (s *Service) legacyPointsAnalytics(ctx context.Context, days int) (map[string]any, error) {
	if days <= 0 {
		days = 7
	}
	if days < 7 {
		days = 7
	}
	if days > 180 {
		days = 180
	}
	modifier := fmt.Sprintf("-%d days", days-1)
	rows, err := s.store.reader.QueryContext(ctx, `
		SELECT date(created_at, 'localtime') AS day,
		       SUM(CASE WHEN amount > 0 THEN amount ELSE 0 END) AS issued,
		       SUM(CASE WHEN amount < 0 THEN -amount ELSE 0 END) AS consumed,
		       COUNT(*) AS operations
		FROM point_logs
		WHERE datetime(created_at, 'localtime') >= datetime('now', 'localtime', ?)
		GROUP BY day ORDER BY day`, modifier)
	if err != nil {
		return nil, err
	}
	type trendAgg struct {
		issued     int64
		consumed   int64
		operations int64
	}
	rowMap := make(map[string]trendAgg)
	for rows.Next() {
		var day string
		var issued, consumed, operations int64
		if err := rows.Scan(&day, &issued, &consumed, &operations); err != nil {
			_ = rows.Close()
			return nil, err
		}
		rowMap[day] = trendAgg{issued: issued, consumed: consumed, operations: operations}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, err
	}
	_ = rows.Close()

	today := s.nowFn().In(time.Local)
	today = time.Date(today.Year(), today.Month(), today.Day(), 0, 0, 0, 0, time.Local)
	start := today.AddDate(0, 0, -(days - 1))
	trend := make([]map[string]any, 0, days)
	legacyDailyTrend := make([]map[string]any, 0, days)
	var totalIssued, totalConsumed int64
	for i := 0; i < days; i++ {
		day := start.AddDate(0, 0, i).Format("2006-01-02")
		agg := rowMap[day]
		trend = append(trend, map[string]any{
			"day":        day,
			"issued":     agg.issued,
			"consumed":   agg.consumed,
			"operations": agg.operations,
		})
		legacyDailyTrend = append(legacyDailyTrend, map[string]any{
			"date":     day,
			"earned":   agg.issued,
			"spent":    agg.consumed,
			"tx_count": agg.operations,
		})
		totalIssued += agg.issued
		totalConsumed += agg.consumed
	}

	anomalies := make([]map[string]any, 0)
	aRows, aErr := s.store.reader.QueryContext(ctx, `
		SELECT user_id,
		       COALESCE(NULLIF(username, ''), '未知用户') AS username,
		       COUNT(*) AS operations,
		       SUM(ABS(amount)) AS volume,
		       SUM(CASE WHEN amount > 0 THEN amount ELSE 0 END) AS issued
		FROM point_logs
		WHERE datetime(created_at, 'localtime') >= datetime('now', 'localtime', '-7 days')
		GROUP BY user_id
		HAVING COUNT(*) >= 20 OR SUM(ABS(amount)) >= 1000
		ORDER BY volume DESC LIMIT 10`)
	if aErr == nil {
		for aRows.Next() {
			var uid, username string
			var operations, volume, issued int64
			if aRows.Scan(&uid, &username, &operations, &volume, &issued) == nil {
				anomalies = append(anomalies, map[string]any{
					"user_id":    uid,
					"username":   username,
					"operations": operations,
					"volume":     volume,
					"issued":     issued,
				})
			}
		}
		_ = aRows.Close()
	}

	actionBreakdown := make(map[string]map[string]int)
	if bRows, bErr := s.store.reader.QueryContext(ctx, `
		SELECT COALESCE(NULLIF(action,''),'other'),
		       COUNT(*),
		       CAST(SUM(CASE WHEN amount > 0 THEN amount ELSE 0 END) AS INTEGER),
		       CAST(SUM(CASE WHEN amount < 0 THEN -amount ELSE 0 END) AS INTEGER)
		FROM point_logs GROUP BY action`); bErr == nil {
		for bRows.Next() {
			var act string
			var cnt, earned, spent int
			if bRows.Scan(&act, &cnt, &earned, &spent) == nil {
				actionBreakdown[act] = map[string]int{"count": cnt, "earned": earned, "spent": spent}
			}
		}
		_ = bRows.Close()
	}

	var totalTx int
	_ = s.store.reader.QueryRowContext(ctx, `SELECT COUNT(*) FROM point_logs`).Scan(&totalTx)
	users, _ := s.legacyPointsUsers(ctx)
	if users == nil {
		users = []legacyPointUser{}
	}
	topUsers := users
	if len(topUsers) > 10 {
		topUsers = topUsers[:10]
	}

	return map[string]any{
		"summary": map[string]any{
			"issued":   totalIssued,
			"consumed": totalConsumed,
			"net":      totalIssued - totalConsumed,
		},
		"trend":            trend,
		"anomalies":        anomalies,
		"total_users":      len(users),
		"total_tx":         totalTx,
		"action_breakdown": actionBreakdown,
		"daily_trend":      legacyDailyTrend,
		"top_users":        topUsers,
	}, nil
}

func (s *Service) legacyBatchUpdatePoints(ctx context.Context, uid string, amount int, reason string) (int, error) {
	username := ""
	_ = s.store.reader.QueryRowContext(ctx, `SELECT COALESCE(username,'') FROM point_logs WHERE user_id = ? AND COALESCE(username,'') <> '' ORDER BY id DESC LIMIT 1`, uid).Scan(&username)
	if s.embyUsers != nil {
		if list, err := s.embyUsers.ListCommunityUsers(ctx); err == nil {
			for _, u := range list {
				if u.ID == uid && strings.TrimSpace(u.Name) != "" {
					username = u.Name
					break
				}
			}
		}
	}
	if strings.TrimSpace(username) == "" {
		username = uid
	}

	s.store.writeMu.Lock()
	defer s.store.writeMu.Unlock()
	tx, err := s.store.writer.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()

	var balance int
	err = tx.QueryRowContext(ctx, `SELECT COALESCE(points,0) FROM users_meta WHERE user_id = ?`, uid).Scan(&balance)
	if err != nil {
		balance = 0
	}
	newBalance := balance + amount
	if newBalance < 0 {
		return 0, ErrInsufficientPoints
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO users_meta (user_id, points) VALUES (?, ?)
		ON CONFLICT(user_id) DO UPDATE SET points = excluded.points`, uid, newBalance); err != nil {
		return 0, err
	}
	action := "管理员操作: " + reason
	if strings.TrimSpace(reason) == "" {
		action = "管理员批量调整"
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO point_logs (user_id, username, action, amount, balance) VALUES (?, ?, ?, ?, ?)`,
		uid, username, action, amount, newBalance); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return newBalance, nil
}

// ---------------- Admin Points Handlers ----------------

func (s *Service) handleAdminPointsOverview(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminIfPresent(w, r) {
		return
	}
	if s.legacyPointsMode(r.Context()) {
		users, err := s.legacyPointsUsers(r.Context())
		if err != nil {
			writeDomainError(w, err)
			return
		}
		cfg, _ := s.loadPointConfigsCompat(r.Context())
		totalPoints, totalEarned, totalSpent, todayCheckins := 0, 0, 0, 0
		for _, u := range users {
			totalPoints += u.Points
		}
		_ = s.store.reader.QueryRowContext(r.Context(), `SELECT
			COALESCE(CAST(SUM(CASE WHEN amount > 0 THEN amount ELSE 0 END) AS INTEGER),0),
			COALESCE(CAST(SUM(CASE WHEN amount < 0 THEN -amount ELSE 0 END) AS INTEGER),0)
			FROM point_logs`).Scan(&totalEarned, &totalSpent)
		_ = s.store.reader.QueryRowContext(r.Context(), `SELECT COUNT(DISTINCT user_id) FROM point_logs WHERE action LIKE '每日签到%' AND date(created_at, 'localtime') = date('now', 'localtime')`).Scan(&todayCheckins)
		writeJSON(w, http.StatusOK, map[string]any{
			"status": "success",
			"data": map[string]any{
				"total_users":    len(users),
				"total_points":   totalPoints,
				"total_earned":   totalEarned,
				"total_spent":    totalSpent,
				"today_checkins": todayCheckins,
				"config":         cfg,
			},
		})
		return
	}
	users, err := s.listAllPointUsersCompat(r.Context())
	if err != nil {
		writeDomainError(w, err)
		return
	}
	cfg, _ := s.loadPointConfigsCompat(r.Context())
	totalPoints, totalEarned, totalSpent, todayCheckins := 0, 0, 0, 0
	for _, u := range users {
		totalPoints += u.Balance
		totalEarned += u.TotalEarned
		totalSpent += u.TotalSpent
		if u.CheckedInToday {
			todayCheckins++
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data": map[string]any{
			"total_users":    len(users),
			"total_points":   totalPoints,
			"total_earned":   totalEarned,
			"total_spent":    totalSpent,
			"today_checkins": todayCheckins,
			"config":         cfg,
		},
	})
}

func (s *Service) handleAdminPointsAnalytics(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminIfPresent(w, r) {
		return
	}
	days := parseIntQuery(r, "days", 7)
	if s.legacyPointsMode(r.Context()) {
		data, err := s.legacyPointsAnalytics(r.Context(), days)
		if err != nil {
			writeDomainError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"status": "success",
			"data":   data,
		})
		return
	}
	users, err := s.listAllPointUsersCompat(r.Context())
	if err != nil {
		writeDomainError(w, err)
		return
	}
	logs, totalLogs, err := s.listPointLogsCompat(r.Context(), "", "", 500, 0)
	if err != nil {
		writeDomainError(w, err)
		return
	}

	actionBreakdown := make(map[string]map[string]int)
	dailyMap := make(map[string]map[string]int)
	for _, tx := range logs {
		act := firstNonEmptyStr(tx.Action, "other")
		if _, ok := actionBreakdown[act]; !ok {
			actionBreakdown[act] = map[string]int{"count": 0, "earned": 0, "spent": 0}
		}
		actionBreakdown[act]["count"]++
		if tx.Amount >= 0 {
			actionBreakdown[act]["earned"] += tx.Amount
		} else {
			actionBreakdown[act]["spent"] += -tx.Amount
		}
		day := tx.CreatedAt
		if len(day) >= 10 {
			day = day[:10]
		}
		if day != "" {
			if _, ok := dailyMap[day]; !ok {
				dailyMap[day] = map[string]int{"earned": 0, "spent": 0, "tx_count": 0}
			}
			dailyMap[day]["tx_count"]++
			if tx.Amount >= 0 {
				dailyMap[day]["earned"] += tx.Amount
			} else {
				dailyMap[day]["spent"] += -tx.Amount
			}
		}
	}

	daysList := make([]string, 0, len(dailyMap))
	for d := range dailyMap {
		daysList = append(daysList, d)
	}
	sort.Strings(daysList)
	dailyTrend := make([]map[string]any, 0, len(daysList))
	for _, d := range daysList {
		dailyTrend = append(dailyTrend, map[string]any{
			"date":     d,
			"earned":   dailyMap[d]["earned"],
			"spent":    dailyMap[d]["spent"],
			"tx_count": dailyMap[d]["tx_count"],
		})
	}

	topUsers := users
	if len(topUsers) > 10 {
		topUsers = topUsers[:10]
	}
	// Legacy shape required by points.html (summary/trend/anomalies).
	legacyTrend := make([]map[string]any, 0, len(dailyTrend))
	var totalIssued, totalConsumed int64
	for _, item := range dailyTrend {
		earned, _ := item["earned"].(int)
		spent, _ := item["spent"].(int)
		txCount, _ := item["tx_count"].(int)
		day, _ := item["date"].(string)
		legacyTrend = append(legacyTrend, map[string]any{
			"day":        day,
			"issued":     earned,
			"consumed":   spent,
			"operations": txCount,
		})
		totalIssued += int64(earned)
		totalConsumed += int64(spent)
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data": map[string]any{
			"summary": map[string]any{
				"issued":   totalIssued,
				"consumed": totalConsumed,
				"net":      totalIssued - totalConsumed,
			},
			"trend":            legacyTrend,
			"anomalies":        []map[string]any{},
			"total_users":      len(users),
			"total_tx":         totalLogs,
			"action_breakdown": actionBreakdown,
			"daily_trend":      dailyTrend,
			"top_users":        topUsers,
		},
	})
}

func (s *Service) handleAdminPointsConfigGet(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminIfPresent(w, r) {
		return
	}
	cfg, err := s.loadPointConfigsCompat(r.Context())
	if err != nil {
		writeDomainError(w, err)
		return
	}
	data := make(map[string]any, len(cfg)+2)
	for k, v := range cfg {
		data[k] = v
	}
	data["configs"] = cfg
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data":   data,
	})
}

func (s *Service) handleAdminPointsConfigSave(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminIfPresent(w, r) {
		return
	}
	var raw map[string]any
	if err := decodeRequiredJSON(r, &raw); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	updates := make(map[string]string)
	if nested, ok := raw["configs"].(map[string]any); ok {
		for k, v := range nested {
			updates[k] = anyToString(v)
		}
	} else {
		for k, v := range raw {
			updates[k] = anyToString(v)
		}
	}
	saved, err := s.savePointConfigsCompat(r.Context(), updates)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"message": "积分配置已保存",
		"data":    saved,
	})
}

func (s *Service) handleAdminPointsConfigSimulate(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminIfPresent(w, r) {
		return
	}
	var body struct {
		Users      int            `json:"users"`
		Days       int            `json:"days"`
		Configs    map[string]any `json:"configs"`
		CheckinMin int            `json:"checkin_min"`
		CheckinMax int            `json:"checkin_max"`
		ReqCost    int            `json:"req_cost"`
	}
	_ = decodeOptionalJSON(r, &body)
	cfg, _ := s.loadPointConfigsCompat(r.Context())
	users := body.Users
	if users <= 0 {
		users = 50
	}
	days := body.Days
	if days <= 0 {
		days = 30
	}
	cMin := body.CheckinMin
	if cMin <= 0 {
		cMin, _ = strconv.Atoi(cfg["checkin_min"])
		if cMin <= 0 {
			cMin = 10
		}
	}
	cMax := body.CheckinMax
	if cMax <= 0 {
		cMax, _ = strconv.Atoi(cfg["checkin_max"])
		if cMax < cMin {
			cMax = cMin + 10
		}
	}
	reqCost := body.ReqCost
	if reqCost <= 0 {
		reqCost, _ = strconv.Atoi(cfg["req_cost"])
		if reqCost <= 0 {
			reqCost = 50
		}
	}
	avgCheckin := float64(cMin+cMax) / 2.0
	dailyEmit := int(avgCheckin * float64(users))
	monthlyEmit := dailyEmit * days
	estimatedRequests := 0
	if reqCost > 0 {
		estimatedRequests = monthlyEmit / reqCost
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data": map[string]any{
			"users":                   users,
			"days":                    days,
			"avg_daily_checkin":       avgCheckin,
			"daily_emission":          dailyEmit,
			"period_emission":         monthlyEmit,
			"req_cost":                reqCost,
			"estimated_affordability": estimatedRequests,
		},
	})
}

func (s *Service) handleAdminPointsLogs(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminIfPresent(w, r) {
		return
	}
	q := r.URL.Query()
	page, pageSize, offset := parsePageParams(r, 50)
	userID := strings.TrimSpace(q.Get("user_id"))
	actionType := strings.TrimSpace(firstNonEmptyStr(q.Get("action_type"), q.Get("action")))
	if s.legacyPointsMode(r.Context()) {
		items, total, err := s.legacyPointLogs(r.Context(), userID, actionType, page, pageSize)
		if err != nil {
			writeDomainError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"status":      "success",
			"data":        items,
			"items":       items,
			"total":       total,
			"page":        page,
			"page_size":   pageSize,
			"total_pages": calcTotalPages(total, pageSize),
		})
		return
	}
	items, total, err := s.listPointLogsCompat(r.Context(), userID, actionType, pageSize, offset)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":      "success",
		"data":        items,
		"items":       items,
		"total":       total,
		"page":        page,
		"page_size":   pageSize,
		"total_pages": calcTotalPages(total, pageSize),
	})
}

func (s *Service) handleAdminPointsUsers(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminIfPresent(w, r) {
		return
	}
	q := r.URL.Query()
	page, pageSize, offset := parsePageParams(r, 50)
	search := strings.ToLower(strings.TrimSpace(firstNonEmptyStr(q.Get("search"), q.Get("q"))))

	if s.legacyPointsMode(r.Context()) {
		all, err := s.legacyPointsUsers(r.Context())
		if err != nil {
			writeDomainError(w, err)
			return
		}
		filtered := make([]legacyPointUser, 0, len(all))
		for _, u := range all {
			if search != "" && !strings.Contains(strings.ToLower(u.ID), search) && !strings.Contains(strings.ToLower(u.Name), search) {
				continue
			}
			filtered = append(filtered, u)
		}
		total := len(filtered)
		var slice []legacyPointUser
		if offset < total {
			end := offset + pageSize
			if end > total {
				end = total
			}
			slice = filtered[offset:end]
		} else {
			slice = []legacyPointUser{}
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"status":      "success",
			"data":        slice,
			"items":       slice,
			"total":       total,
			"page":        page,
			"page_size":   pageSize,
			"total_pages": calcTotalPages(total, pageSize),
		})
		return
	}

	all, err := s.listAllPointUsersCompat(r.Context())
	if err != nil {
		writeDomainError(w, err)
		return
	}
	filtered := make([]PointsBalance, 0, len(all))
	for _, u := range all {
		if search != "" && !strings.Contains(strings.ToLower(u.UserID), search) && !strings.Contains(strings.ToLower(u.Username), search) {
			continue
		}
		filtered = append(filtered, u)
	}
	total := len(filtered)
	var slice []PointsBalance
	if offset < total {
		end := offset + pageSize
		if end > total {
			end = total
		}
		slice = filtered[offset:end]
	} else {
		slice = []PointsBalance{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":      "success",
		"data":        slice,
		"items":       slice,
		"total":       total,
		"page":        page,
		"page_size":   pageSize,
		"total_pages": calcTotalPages(total, pageSize),
	})
}

func (s *Service) handleAdminPointsBatchUpdate(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminIfPresent(w, r) {
		return
	}
	var body struct {
		UserIDs []string `json:"user_ids"`
		Amount  int      `json:"amount"`
		Reason  string   `json:"reason"`
	}
	if err := decodeRequiredJSON(r, &body); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	uids := normalizeStringSlice(body.UserIDs)
	if len(uids) == 0 {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "user_ids is required")
		return
	}
	if body.Amount == 0 {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "amount must be non-zero")
		return
	}
	reason := firstNonEmptyStr(body.Reason, "管理员批量调整")
	action := "admin_grant"
	if body.Amount < 0 {
		action = "admin_deduct"
	}

	updated := 0
	failed := 0
	results := make([]map[string]any, 0, len(uids))
	legacy := s.legacyPointsMode(r.Context())
	for _, uid := range uids {
		if legacy {
			balance, err := s.legacyBatchUpdatePoints(r.Context(), uid, body.Amount, reason)
			if err != nil {
				failed++
				results = append(results, map[string]any{
					"user_id": uid,
					"ok":      false,
					"error":   err.Error(),
				})
				continue
			}
			updated++
			results = append(results, map[string]any{
				"user_id": uid,
				"ok":      true,
				"balance": balance,
			})
			continue
		}
		pb, err := s.GrantPoints(r.Context(), uid, "", body.Amount, action, reason)
		if err != nil {
			failed++
			results = append(results, map[string]any{
				"user_id": uid,
				"ok":      false,
				"error":   err.Error(),
			})
			continue
		}
		updated++
		results = append(results, map[string]any{
			"user_id": uid,
			"ok":      true,
			"balance": pb.Balance,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"updated": updated,
		"failed":  failed,
		"results": results,
		"message": fmt.Sprintf("积分批量调整完成：成功 %d 人，失败 %d 人", updated, failed),
	})
}

func (s *Service) handleAdminPointsPKClear(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminIfPresent(w, r) {
		return
	}
	if err := s.ensureCompatSchema(r.Context()); err != nil {
		writeDomainError(w, err)
		return
	}
	cleared := 0
	if !s.store.hasSQL() {
		cs := s.compatState()
		cs.mu.Lock()
		cleared = len(cs.pkInvitations)
		cs.pkInvitations = nil
		cs.mu.Unlock()
	} else {
		s.store.writeMu.Lock()
		_ = s.store.writer.QueryRowContext(r.Context(), `SELECT COUNT(*) FROM pk_invitations WHERE status = 'pending'`).Scan(&cleared)
		_, _ = s.store.writer.ExecContext(r.Context(), `DELETE FROM pk_invitations WHERE status = 'pending'`)
		s.store.writeMu.Unlock()
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"count":   cleared,
		"message": fmt.Sprintf("已清除 %d 条待处理 PK 邀请", cleared),
	})
}
