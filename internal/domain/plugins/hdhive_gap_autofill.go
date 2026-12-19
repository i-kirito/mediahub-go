package plugins

import (
	"context"
	"errors"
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
	mediaType, _ := row["media_type"].(string)
	if strings.TrimSpace(mediaType) == "" {
		mediaType = "tv"
	}
	cid, categoryLeaf := s.ResolveCloud115CategoryCID(ctx, cid, mediaType)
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
	res, err := s.TransferCloud115Link(ctx, Cloud115TransferRequest{ShareURL: u.String(), TargetCID: cid})
	if err != nil {
		return nil, err
	}
	if res != nil && categoryLeaf != "" {
		res["category"] = categoryLeaf
		res["message"] = "影巢资源已解锁并转存至 115（" + categoryLeaf + "），等待媒体入库"
	}
	return res, nil
}

// TransferHDHiveAuto performs an unattended/batch auto-dispatch HDHive unlock +
// 115 categorized transfer while strictly enforcing configured points limits and
// unlock rate limits (unlike TransferHDHiveManualWithMediaType).
func (s *Service) TransferHDHiveAuto(ctx context.Context, row map[string]any, mediaType string, dryRun bool) (map[string]any, error) {
	if dryRun || s.HDHiveGapDryRun(ctx) {
		return map[string]any{"status": "success", "dry_run": true, "message": "模拟执行，未提交 115"}, nil
	}
	cloned := make(map[string]any, len(row)+1)
	for k, v := range row {
		cloned[k] = v
	}
	if strings.TrimSpace(mediaType) != "" {
		cloned["media_type"] = mediaType
	}
	return s.TransferHDHiveGap(ctx, cloned)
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

// TransferHDHiveManual executes an admin-initiated HDHive unlock + 115 cloud transfer
// from /requests_admin or /gaps without applying background autofill rate/points caps.
// When targetCID is empty/default and mediaType is provided ("movie"/"tv"), files are
// automatically placed into the "电影" or "剧集" subfolder under target_cid so
// MoviePilot / FBZ organizer can process them cleanly.
func (s *Service) TransferHDHiveManual(ctx context.Context, slug, title, targetCID string, dryRun bool) (map[string]any, error) {
	return s.TransferHDHiveManualWithMediaType(ctx, slug, title, targetCID, "", dryRun)
}

func (s *Service) TransferHDHiveManualWithMediaType(ctx context.Context, slug, title, targetCID, mediaType string, dryRun bool) (map[string]any, error) {
	s.gapUnlockMu.Lock()
	defer s.gapUnlockMu.Unlock()

	slug = strings.TrimSpace(slug)
	title = strings.TrimSpace(title)
	if slug == "" {
		return nil, errors.New("缺少影巢资源标识")
	}
	effectiveDryRun := dryRun || s.dryRun || s.IsCloud115DryRun(ctx)
	if effectiveDryRun {
		return map[string]any{
			"status":  "success",
			"dry_run": true,
			"slug":    slug,
			"message": "模拟执行，未提交 115",
		}, nil
	}
	if s.cloud115 == nil || !s.cloud115.Configured() {
		return nil, errors.New("115 网盘未配置，无法执行转存")
	}
	cid := strings.TrimSpace(targetCID)
	categoryLeaf := ""
	if cid == "" || cid == "0" {
		resolved, _, err := s.cloud115Target(ctx, false)
		if err != nil || resolved == "" || resolved == "0" {
			return nil, errors.New("未配置 115 默认转存目录（target_cid）")
		}
		cid = resolved
		if mediaType != "" {
			cid, categoryLeaf = s.ResolveCloud115CategoryCID(ctx, cid, mediaType)
		}
	}
	unlockRec, shareURL, err := s.unlockHDHive(ctx, HDHiveUnlockRequest{
		Slug:   slug,
		Title:  title,
		DryRun: &effectiveDryRun,
	})
	if err != nil {
		return nil, err
	}
	if unlockRec.DryRun {
		return map[string]any{
			"status":  "success",
			"dry_run": true,
			"slug":    slug,
			"message": "影巢处于模拟模式，未提交 115",
		}, nil
	}
	shareURL = strings.TrimSpace(shareURL)
	if shareURL == "" {
		return nil, errors.New("影巢解锁成功但未返回 115 分享链接")
	}
	u, err := url.Parse(shareURL)
	if err != nil || u.User != nil || u.Port() != "" || (u.Scheme != "https" && u.Scheme != "http") || !gapSharePath.MatchString(u.Path) {
		return nil, errors.New("影巢返回的分享链接格式无效，仅支持 115 分享")
	}
	switch strings.TrimPrefix(strings.ToLower(u.Hostname()), "www.") {
	case "115.com", "115cdn.com", "anxia.com":
	default:
		return nil, errors.New("该资源不是 115 网盘分享链接，无法直接转存")
	}
	tr, err := s.TransferCloud115Link(ctx, Cloud115TransferRequest{
		ShareURL:  u.String(),
		TargetCID: cid,
		DryRun:    &effectiveDryRun,
	})
	if err != nil {
		return nil, err
	}
	msg := "影巢资源已解锁并转存至 115，等待媒体入库"
	if categoryLeaf != "" {
		msg = "影巢资源已解锁并转存至 115（" + categoryLeaf + "），等待媒体入库"
	}
	return map[string]any{
		"status":      "success",
		"provider":    "hdhive",
		"slug":        slug,
		"transferred": true,
		"target_cid":  cid,
		"category":    categoryLeaf,
		"data": map[string]any{
			"status":     "transferred",
			"target_cid": cid,
			"category":   categoryLeaf,
			"transfer":   tr,
		},
		"message": msg,
	}, nil
}
