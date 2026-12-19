package community

import (
	"context"
	"strings"
	"time"
)

// watchSampleInterval is how often active sessions are sampled. Each sample
// credits one interval of watch time to the user's current day bucket.
const watchSampleInterval = time.Minute

// StartWatchSampler periodically polls the media server for active sessions and
// accumulates per-user watch time.
//
// FBZ does not expose playback durations (no playback-reporting API), so the
// only way to keep "观看时长" working is to observe sessions while they run.
// Historical time before the sampler starts cannot be recovered.
func (s *Service) StartWatchSampler(ctx context.Context) {
	if s == nil || s.botEmby == nil || !s.botEmby.Configured() {
		return
	}
	s.botMu.Lock()
	if s.watchCancel != nil {
		s.botMu.Unlock()
		return
	}
	runCtx, cancel := context.WithCancel(ctx)
	s.watchCancel = cancel
	s.botMu.Unlock()

	s.botWG.Add(1)
	go func() {
		defer s.botWG.Done()
		ticker := time.NewTicker(watchSampleInterval)
		defer ticker.Stop()
		for {
			select {
			case <-runCtx.Done():
				return
			case <-ticker.C:
				s.sampleActiveSessions(runCtx)
			}
		}
	}()
}

// StopWatchSampler stops the sampler started by StartWatchSampler.
func (s *Service) StopWatchSampler() {
	if s == nil {
		return
	}
	s.botMu.Lock()
	if s.watchCancel != nil {
		s.watchCancel()
		s.watchCancel = nil
	}
	s.botMu.Unlock()
}

func (s *Service) sampleActiveSessions(ctx context.Context) {
	if s == nil || s.botEmby == nil || !s.store.hasSQL() {
		return
	}
	sessions, err := s.botEmby.GetActiveSessions(ctx)
	if err != nil || len(sessions) == 0 {
		return
	}
	seconds := int(watchSampleInterval / time.Second)
	day := s.nowFn().In(time.Local).Format(time.DateOnly)
	for _, sess := range sessions {
		if sess.NowPlayingItem == nil {
			continue
		}
		if sess.PlayState != nil && sess.PlayState.IsPaused {
			continue
		}
		userID := strings.TrimSpace(sess.UserID)
		if userID == "" {
			continue
		}
		s.addWatchSample(ctx, userID, strings.TrimSpace(sess.UserName), day, seconds)
	}
}

func (s *Service) addWatchSample(ctx context.Context, userID, username, day string, seconds int) {
	if seconds <= 0 || strings.TrimSpace(userID) == "" {
		return
	}
	s.store.writeMu.Lock()
	defer s.store.writeMu.Unlock()
	_, _ = s.store.writer.ExecContext(ctx, `
		INSERT INTO watch_samples (user_id, username, day, seconds, updated_at)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(user_id, day) DO UPDATE SET
			seconds = seconds + excluded.seconds,
			username = excluded.username,
			updated_at = excluded.updated_at`,
		userID, username, day, seconds, formatSQLiteClock(s.nowFn()))
}

// botWatchSecondsSince returns sampled watch time for a user from the given
// local day onward (inclusive).
func (s *Service) botWatchSecondsSince(ctx context.Context, userID string, since time.Time) int64 {
	if s == nil || !s.store.hasSQL() || strings.TrimSpace(userID) == "" {
		return 0
	}
	day := since.In(time.Local).Format(time.DateOnly)
	var total int64
	_ = s.store.reader.QueryRowContext(ctx,
		`SELECT COALESCE(SUM(seconds),0) FROM watch_samples WHERE user_id = ? AND day >= ?`,
		strings.TrimSpace(userID), day).Scan(&total)
	return total
}

// botWatchSeconds returns the total sampled watch time for a user.
func (s *Service) botWatchSeconds(ctx context.Context, userID string) int64 {
	if s == nil || !s.store.hasSQL() || strings.TrimSpace(userID) == "" {
		return 0
	}
	var total int64
	_ = s.store.reader.QueryRowContext(ctx,
		`SELECT COALESCE(SUM(seconds),0) FROM watch_samples WHERE user_id = ?`, strings.TrimSpace(userID)).Scan(&total)
	return total
}
