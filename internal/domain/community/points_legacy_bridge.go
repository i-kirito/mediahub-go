package community

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

// resolveLegacyPointsUserID maps a portal/media-server user ID to the ID used
// by the legacy points tables (users_meta + point_logs). The bot runtime and
// the legacy points admin page use these tables, so the user center must use
// the same account key or balances diverge after the Emby -> FBZ switch.
func (s *Service) resolveLegacyPointsUserID(ctx context.Context, userID, username string) string {
	userID = strings.TrimSpace(userID)
	username = strings.TrimSpace(username)
	if s == nil || s.store == nil || !s.store.hasSQL() {
		return userID
	}
	if userID != "" {
		var count int
		if err := s.store.reader.QueryRowContext(ctx, `SELECT COUNT(*) FROM users_meta WHERE user_id = ?`, userID).Scan(&count); err == nil && count > 0 {
			return userID
		}
		if err := s.store.reader.QueryRowContext(ctx, `SELECT COUNT(*) FROM point_logs WHERE user_id = ?`, userID).Scan(&count); err == nil && count > 0 {
			return userID
		}
	}
	if username != "" {
		var uid string
		if err := s.store.reader.QueryRowContext(ctx, `
			SELECT user_id FROM point_logs
			WHERE lower(username) = lower(?) AND COALESCE(username,'') <> ''
			ORDER BY id DESC LIMIT 1`, username).Scan(&uid); err == nil && strings.TrimSpace(uid) != "" {
			return strings.TrimSpace(uid)
		}
		if err := s.store.reader.QueryRowContext(ctx, `
			SELECT emby_user_id FROM tg_user_bindings
			WHERE lower(emby_username) = lower(?) AND COALESCE(emby_user_id,'') <> ''
			LIMIT 1`, username).Scan(&uid); err == nil && strings.TrimSpace(uid) != "" {
			return strings.TrimSpace(uid)
		}
	}
	return userID
}

func (s *Service) legacyGetPointsBalance(ctx context.Context, userID, username string) (*PointsBalance, error) {
	uid := s.resolveLegacyPointsUserID(ctx, userID, username)
	pb := &PointsBalance{UserID: userID, Username: username}
	if uid == "" || !s.store.hasSQL() {
		return pb, nil
	}
	err := s.store.reader.QueryRowContext(ctx, `SELECT COALESCE(points,0), COALESCE(updated_at,'') FROM users_meta WHERE user_id = ?`, uid).Scan(&pb.Balance, &pb.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		// Fallback to the last point_logs balance.
		var bal int
		if lErr := s.store.reader.QueryRowContext(ctx, `SELECT COALESCE(balance,0) FROM point_logs WHERE user_id = ? ORDER BY id DESC LIMIT 1`, uid).Scan(&bal); lErr == nil {
			pb.Balance = bal
		}
	} else if err != nil {
		return nil, err
	}
	_ = s.store.reader.QueryRowContext(ctx, `
		SELECT COALESCE(SUM(CASE WHEN amount > 0 THEN amount ELSE 0 END),0),
		       COALESCE(SUM(CASE WHEN amount < 0 THEN -amount ELSE 0 END),0)
		FROM point_logs WHERE user_id = ?`, uid).Scan(&pb.TotalEarned, &pb.TotalSpent)
	pb.StreakCount, pb.LastCheckinDate = s.botCheckinStreak(ctx, uid)
	if pb.LastCheckinDate == "" {
		var last string
		_ = s.store.reader.QueryRowContext(ctx, `
			SELECT COALESCE(MAX(date(created_at,'localtime')),'') FROM point_logs
			WHERE user_id = ? AND action LIKE '每日签到%'`, uid).Scan(&last)
		pb.LastCheckinDate = strings.TrimSpace(last)
	}
	today := s.nowFn().In(time.Local).Format("2006-01-02")
	pb.CheckedInToday = pb.LastCheckinDate == today
	if !pb.CheckedInToday && s.botHasCheckedInToday(ctx, uid) {
		pb.CheckedInToday = true
		pb.LastCheckinDate = today
	}
	return pb, nil
}

// legacyCheckinPerform runs the shared legacy daily check-in transaction and
// returns the result plus any streak bonus separately for rich bot replies.
func (s *Service) legacyCheckinPerform(ctx context.Context, uid, username string, pcfg map[string]string) (*CheckinResult, int, error) {
	if s.botHasCheckedInToday(ctx, uid) {
		streak, _ := s.botCheckinStreak(ctx, uid)
		balance := s.botUserPoints(ctx, uid)
		today := s.nowFn().In(time.Local).Format("2006-01-02")
		return &CheckinResult{
			Status:          "error",
			Date:            today,
			StreakCount:     streak,
			Balance:         balance,
			LastCheckinDate: today,
		}, 0, ErrAlreadyCheckedIn
	}
	minR := cfgInt(pcfg, "checkin_min", 20)
	maxR := cfgInt(pcfg, "checkin_max", 30)
	if minR < 0 {
		minR = 0
	}
	if maxR < minR {
		maxR = minR
	}
	reward := botRandInt(minR, maxR)
	nowLocal := s.nowFn().In(time.Local)
	today := nowLocal.Format("2006-01-02")
	yesterday := nowLocal.AddDate(0, 0, -1).Format("2006-01-02")
	prevStreak, lastDate := s.botCheckinStreak(ctx, uid)
	newStreak := 1
	if lastDate == yesterday {
		newStreak = prevStreak + 1
	}
	bonus := 0
	if cfgEnabled(pcfg, "enable_streak_bonus", false) {
		if newStreak > 0 && newStreak%30 == 0 {
			bonus = cfgInt(pcfg, "streak_30_days", 0)
		} else if newStreak > 0 && newStreak%7 == 0 {
			bonus = cfgInt(pcfg, "streak_7_days", 0)
		}
	}
	action := "每日签到"
	if bonus > 0 {
		action = "每日签到 (连续" + itoaBot(newStreak) + "天奖励+" + itoaBot(bonus) + ")"
	}
	balance, err := s.botAddPoints(ctx, uid, username, reward+bonus, action)
	if err != nil {
		return nil, 0, err
	}
	s.botSaveCheckinStreak(ctx, uid, newStreak, today)
	return &CheckinResult{
		Status:          "success",
		Date:            today,
		Reward:          reward + bonus,
		StreakCount:     newStreak,
		Balance:         balance,
		LastCheckinDate: today,
	}, bonus, nil
}

func itoaBot(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}

func (s *Service) legacyCheckinPoints(ctx context.Context, userID, username string) (*CheckinResult, error) {
	pcfg := s.botPointConfigs(ctx)
	if !cfgEnabled(pcfg, "enable_points", true) || !cfgEnabled(pcfg, "enable_checkin", true) {
		return nil, ErrServiceUnavailable
	}
	uid := s.resolveLegacyPointsUserID(ctx, userID, username)
	res, _, err := s.legacyCheckinPerform(ctx, uid, username, pcfg)
	return res, err
}
