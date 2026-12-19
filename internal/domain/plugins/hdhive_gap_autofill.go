package plugins

import (
	"context"
	"net/url"
	"regexp"
	"strings"
	"time"

	"mediahub-go/internal/domain/resources"
)

const gapUnlockAttempt = "autofill_unlock_attempt"

var gapSharePath = regexp.MustCompile(`^/s/[a-zA-Z0-9_-]+/?$`)

func (s *Service) HDHiveGapDryRun(ctx context.Context) bool {
	return s.IsCloud115DryRun(ctx) || s.configBool(ctx, "hdhive", "dry_run", true)
}

func (s *Service) HDHiveGapPointsLimit(ctx context.Context) *int {
	if !s.configBool(ctx, "hdhive", "unlock_limit_enabled", true) {
		return nil
	}
	limit := max(0, s.configInt(ctx, "hdhive", "unlock_points_limit", 10))
	return &limit
}

func (s *Service) checkGapUnlockRate(ctx context.Context) error {
	limit := min(100, max(1, s.configInt(ctx, "hdhive", "unlock_rate_count", 3)))
	window := time.Duration(min(86400, max(1, s.configInt(ctx, "hdhive", "unlock_rate_window_seconds", 60)))) * time.Second
	since := formatSQLiteTime(s.nowFn().Add(-window))
	if s.dbReader == nil {
		return resources.Failed
	}
	var count int
	err := s.dbReader.QueryRowContext(ctx, "SELECT COUNT(*) FROM hdhive_unlock_history WHERE status=? AND created_at>=?", gapUnlockAttempt, since).Scan(&count)
	if err != nil {
		return resources.Failed
	}
	if count >= limit {
		return resources.RateLimited
	}
	return nil
}

// TransferHDHiveGap unlocks only a worker-vetted candidate and requires an explicit 115 receipt.
func (s *Service) TransferHDHiveGap(ctx context.Context, row map[string]any) (map[string]any, error) {
	s.gapUnlockMu.Lock()
	defer s.gapUnlockMu.Unlock()
	if s.HDHiveGapDryRun(ctx) {
		return map[string]any{"dry_run": true}, nil
	}
	slug, _ := row["slug"].(string)
	title, _ := row["title"].(string)
	if ctx.Err() != nil || strings.TrimSpace(slug) == "" || s.cloud115 == nil || !s.cloud115.Configured() ||
		s.HDHiveSource(ctx) == "symedia" {
		return nil, resources.ErrTransferNotStarted
	}
	cid, _, err := s.cloud115Target(ctx, false)
	if err != nil || cid == "" || cid == "0" {
		return nil, resources.ErrTransferNotStarted
	}
	points, known := hdhiveNumber(row["unlock_points"])
	if row["unlock_points_known"] == false {
		known = false
	}
	if !s.gapUnlockPointsAllowed(ctx, row["is_unlocked"] == true, known, points) {
		return nil, resources.PointsExceeded
	}
	if err = s.checkGapUnlockRate(ctx); err != nil {
		return nil, err
	}
	if _, err = s.store.addHDHiveUnlock(ctx, HDHiveUnlockRecord{Slug: slug, Title: title, Status: gapUnlockAttempt}); err != nil {
		return nil, resources.ErrTransferNotStarted
	}
	unlock, share, err := s.unlockHDHive(ctx, HDHiveUnlockRequest{Slug: slug, Title: title})
	if err != nil {
		return nil, err
	}
	if unlock.DryRun {
		return map[string]any{"dry_run": true}, nil
	}
	u, err := url.Parse(share)
	if err != nil || u.User != nil || u.Port() != "" || (u.Scheme != "https" && u.Scheme != "http") || !gapSharePath.MatchString(u.Path) {
		return nil, resources.Failed
	}
	switch strings.TrimPrefix(strings.ToLower(u.Hostname()), "www.") {
	case "115.com", "115cdn.com", "anxia.com":
	default:
		return nil, resources.Failed
	}
	return s.TransferCloud115Link(ctx, Cloud115TransferRequest{ShareURL: u.String(), TargetCID: cid})
}

func (s *Service) gapUnlockPointsAllowed(ctx context.Context, unlocked, known bool, points int) bool {
	if unlocked {
		return true
	}
	limit := s.HDHiveGapPointsLimit(ctx)
	if !known {
		return limit == nil && s.configBool(ctx, "hdhive", "allow_unknown_points", false)
	}
	return points >= 0 && (limit == nil || points <= *limit)
}
