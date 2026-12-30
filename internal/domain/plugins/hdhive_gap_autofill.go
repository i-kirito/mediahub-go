package plugins

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"

	"mediahub-go/internal/domain/resources"
	"mediahub-go/internal/platform/logx"
)

const (
	gapUnlockAttempt                 = "autofill_unlock_attempt"
	hdhiveInsufficientPointsCooldown = 4 * time.Hour
)

func (s *Service) markHDHiveInsufficientPoints(ctx context.Context) {
	if s == nil {
		return
	}
	until := s.nowFn().Add(hdhiveInsufficientPointsCooldown)
	s.hdhivePointsMu.Lock()
	if until.After(s.hdhivePaidBlockedUntil) {
		s.hdhivePaidBlockedUntil = until
	}
	s.hdhivePointsMu.Unlock()
	if s.logger != nil {
		s.logger.WarnContext(ctx, "HDHive insufficient points: pausing paid unlocks, free resources still allowed",
			"cooldown_until", until.UTC().Format(time.RFC3339))
	}
}

func (s *Service) clearHDHiveInsufficientPoints() {
	if s == nil {
		return
	}
	s.hdhivePointsMu.Lock()
	s.hdhivePaidBlockedUntil = time.Time{}
	s.hdhivePointsMu.Unlock()
}

func (s *Service) hdhivePaidUnlockBlocked() bool {
	if s == nil {
		return false
	}
	s.hdhivePointsMu.Lock()
	until := s.hdhivePaidBlockedUntil
	s.hdhivePointsMu.Unlock()
	return !until.IsZero() && s.nowFn().Before(until)
}

// HDHiveInsufficientPointsCooldownUntil reports when paid HDHive unlock retries
// resume after an insufficient-points response, or zero if not cooling down.
func (s *Service) HDHiveInsufficientPointsCooldownUntil() time.Time {
	if s == nil {
		return time.Time{}
	}
	s.hdhivePointsMu.Lock()
	until := s.hdhivePaidBlockedUntil
	s.hdhivePointsMu.Unlock()
	if !until.IsZero() && s.nowFn().Before(until) {
		return until
	}
	return time.Time{}
}

var gapSharePath = regexp.MustCompile(`^/s/[a-zA-Z0-9_-]+/?$`)

func (s *Service) HDHiveGapDryRun(ctx context.Context) bool {
	if _, isFBZ := s.activeHDHiveClient(ctx).(HDHiveFBZFulfiller); isFBZ {
		return s.dryRun || s.configBool(ctx, "hdhive", "dry_run", true)
	}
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

func (s *Service) reserveGapUnlockSlot(ctx context.Context, slug, title string, checkPaidBlock, enforceRate bool) (func(), error) {
	key := strings.TrimSpace(slug)
	s.gapUnlockMu.Lock()
	defer s.gapUnlockMu.Unlock()
	if key != "" {
		if s.gapUnlockInFlight == nil {
			s.gapUnlockInFlight = make(map[string]struct{})
		}
		if _, busy := s.gapUnlockInFlight[key]; busy {
			return nil, resources.ErrTransferNotStarted
		}
	}
	if checkPaidBlock && s.hdhivePaidUnlockBlocked() {
		return nil, resources.ErrHDHiveInsufficientPoints
	}
	if enforceRate {
		if err := s.checkGapUnlockRate(ctx); err != nil {
			return nil, err
		}
		if _, err := s.store.addHDHiveUnlock(ctx, HDHiveUnlockRecord{Slug: slug, Title: title, Status: gapUnlockAttempt}); err != nil {
			return nil, resources.ErrTransferNotStarted
		}
	}
	if key != "" {
		s.gapUnlockInFlight[key] = struct{}{}
	}
	return func() {
		if key == "" {
			return
		}
		s.gapUnlockMu.Lock()
		delete(s.gapUnlockInFlight, key)
		s.gapUnlockMu.Unlock()
	}, nil
}

// TransferHDHiveGap transfers only a worker-vetted candidate and requires an explicit 115 receipt.
func (s *Service) TransferHDHiveGap(ctx context.Context, row map[string]any) (map[string]any, error) {
	return s.transferHDHiveGap(ctx, row, "", nil, true, nil)
}

func (s *Service) TransferHDHiveSubscription(ctx context.Context, row map[string]any, targetCID string, maxCredit int, automatic bool) (map[string]any, error) {
	return s.transferHDHiveGap(ctx, row, targetCID, &maxCredit, automatic, nil)
}

func (s *Service) TransferHDHiveSubscriptionTo(ctx context.Context, row map[string]any, maxCredit int, resolveTarget func(context.Context) (string, error)) (map[string]any, error) {
	return s.transferHDHiveGap(ctx, row, "", &maxCredit, true, resolveTarget)
}

func (s *Service) transferHDHiveGap(ctx context.Context, row map[string]any, targetCID string, maxCredit *int, automatic bool, resolveTarget func(context.Context) (string, error)) (map[string]any, error) {
	if s.HDHiveGapDryRun(ctx) {
		return map[string]any{"dry_run": true}, nil
	}
	slug, _ := row["slug"].(string)
	title, _ := row["title"].(string)
	if ctx.Err() != nil || strings.TrimSpace(slug) == "" {
		return nil, resources.ErrTransferNotStarted
	}
	source := s.HDHiveSource(ctx)
	if searchedSource, _ := row["hdhive_account_source"].(string); searchedSource != "" && searchedSource != source {
		return nil, resources.ErrTransferNotStarted
	}
	client := s.hdhiveClientForSource(source)
	fulfiller, isFBZFulfiller := client.(HDHiveFBZFulfiller)
	useFBZ := source != "symedia" && isFBZFulfiller
	cid := strings.TrimSpace(targetCID)
	var err error
	if !useFBZ {
		if cid == "" && resolveTarget == nil {
			cid, _, err = s.cloud115Target(ctx, false)
		}
		if err != nil || resolveTarget == nil && (cid == "" || cid == "0") {
			return nil, resources.ErrTransferNotStarted
		}
	}
	mediaType, _ := row["media_type"].(string)
	if strings.TrimSpace(mediaType) == "" {
		mediaType = "tv"
	}
	def, err := s.GetPlugin(ctx, "hdhive")
	if err != nil || !def.Enabled {
		return nil, resources.ErrTransferNotStarted
	}
	targetSeason, targetEpisodes := parseGapTargetEpisodes(row)
	if targetSeason > 0 && len(targetEpisodes) > 0 && !strings.EqualFold(mediaType, "movie") {
		remaining, lErr := s.store.filterUntransferredHDHiveGapEpisodes(ctx, slug, targetSeason, targetEpisodes)
		if resolveTarget != nil && (lErr != nil || len(remaining) != len(targetEpisodes)) {
			return nil, resources.ErrTransferNotStarted
		}
		if lErr == nil {
			if len(remaining) == 0 {
				return nil, resources.ErrTransferNotStarted
			}
			targetEpisodes = remaining
		}
	}
	share := symediaHDHive115Share(row)
	alreadyUnlocked := !automatic && row["is_unlocked"] == true
	if share == nil && maxCredit != nil && !alreadyUnlocked {
		points, known := symediaHDHiveUnlockCost(row)
		if *maxCredit < 0 || !known || points < 0 || points > *maxCredit {
			return nil, resources.PointsExceeded
		}
	}
	var passcode string
	if share != nil && strings.TrimSpace(share.Query().Get("password")) == "" {
		code, _ := row["access_code"].(string)
		passcode = strings.TrimSpace(code)
	}
	var needPaidBlockCheck bool
	if source == "symedia" {
		if s.hdhiveSymedia == nil || !s.hdhiveSymedia.Configured() {
			return nil, resources.ErrTransferNotStarted
		}
		if share == nil {
			if resolveTarget != nil {
				return nil, fmt.Errorf("%w: Symedia 未提供可按集筛选的 115 分享", resources.ErrTransferNotStarted)
			}
			res, ingErr := s.ingestSymediaGap(ctx, row, slug, title, cid)
			if ingErr == nil && res["transferred"] == true && targetSeason > 0 && len(targetEpisodes) > 0 && !strings.EqualFold(mediaType, "movie") {
				writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
				_ = s.store.recordHDHiveGapEpisodes(writeCtx, slug, targetSeason, targetEpisodes)
				cancel()
			}
			return res, ingErr
		}
	} else if useFBZ {
		if share == nil && !alreadyUnlocked {
			points, known := symediaHDHiveUnlockCost(row)
			if maxCredit == nil && !s.gapUnlockPointsAllowed(ctx, known, points) {
				return nil, resources.PointsExceeded
			}
			needPaidBlockCheck = !(known && points == 0)
			if needPaidBlockCheck && s.hdhivePaidUnlockBlocked() {
				return nil, resources.ErrHDHiveInsufficientPoints
			}
		}
		if client == nil || !client.Configured() {
			return nil, resources.ErrTransferNotStarted
		}
		releaseSlot, slotErr := s.reserveGapUnlockSlot(ctx, slug, title, needPaidBlockCheck, true)
		if slotErr != nil {
			return nil, slotErr
		}
		defer releaseSlot()

		tmdbNum, _ := hdhiveNumber(row["tmdb_id"])
		mediaTitle, _ := row["media_title"].(string)
		reqTitle := firstNonEmpty(mediaTitle, title)
		panType := NormalizeHDHivePanType(row)
		if panType == "" {
			panType = "115"
		}
		if panType == "115" && cid == "" {
			if resolveTarget != nil {
				if resolved, rErr := resolveTarget(ctx); rErr == nil {
					cid = strings.TrimSpace(resolved)
				}
			} else if s.cloud115 != nil && s.cloud115.Configured() {
				if resolved, _, cErr := s.cloud115Target(ctx, false); cErr == nil {
					cid = strings.TrimSpace(resolved)
				}
			}
		}
		var expectedPts *int
		if pts, known := symediaHDHiveUnlockCost(row); known {
			p := pts
			expectedPts = &p
		}
		targetDir := cid
		if targetDir == "0" {
			targetDir = ""
		}
		outcome, fErr := fulfiller.FulfillHDHive(ctx, HDHiveFBZFulfillRequest{
			Slug:           slug,
			Title:          reqTitle,
			ResourceTitle:  title,
			MediaType:      mediaType,
			TMDBID:         int64(tmdbNum),
			PanType:        panType,
			ExpectedPoints: expectedPts,
			TargetCID:      targetDir,
			TargetSeason:   targetSeason,
			TargetEpisodes: targetEpisodes,
		})
		if fErr != nil {
			if errors.Is(fErr, resources.ErrHDHiveInsufficientPoints) || errors.Is(fErr, resources.InsufficientPoints) || resources.IsInsufficientPointsError(fErr) {
				s.markHDHiveInsufficientPoints(ctx)
				return nil, resources.ErrHDHiveInsufficientPoints
			}
			return nil, fErr
		}
		summary := ""
		pointsCost := 0
		jobID := ""
		deliveryMode := ""
		libraryID := ""
		libraryName := ""
		if outcome != nil {
			summary = logx.RedactInlineSecrets(strings.TrimSpace(outcome.Summary))
			pointsCost = outcome.PointsCost
			jobID = outcome.JobID
			deliveryMode = outcome.DeliveryMode
			libraryID = outcome.LibraryID
			libraryName = outcome.LibraryName
		}
		if summary == "" {
			summary = "影巢资源已通过 FBZ 插件解锁并提交入库"
		}
		writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		_, _ = s.store.addHDHiveUnlock(writeCtx, HDHiveUnlockRecord{
			Slug:       slug,
			Title:      strings.TrimSpace(title),
			PointsCost: pointsCost,
			Status:     "unlocked",
			DryRun:     false,
			Detail: map[string]any{
				"message":       summary,
				"backend":       "fbz",
				"job_id":        jobID,
				"delivery_mode": deliveryMode,
				"library_id":    libraryID,
				"library_name":  libraryName,
			},
		})
		if targetSeason > 0 && len(targetEpisodes) > 0 && !strings.EqualFold(mediaType, "movie") {
			_ = s.store.recordHDHiveGapEpisodes(writeCtx, slug, targetSeason, targetEpisodes)
		}
		cancel()
		if s.onHDHiveIngestSuccess != nil {
			s.onHDHiveIngestSuccess("fbz_hdhive")
		}
		return map[string]any{
			"transferred":   true,
			"provider":      "fbz_hdhive",
			"slug":          slug,
			"target_cid":    cid,
			"job_id":        jobID,
			"delivery_mode": deliveryMode,
			"library_id":    libraryID,
			"library_name":  libraryName,
			"message":       summary,
		}, nil
	} else if share == nil {
		if !alreadyUnlocked {
			points, known := symediaHDHiveUnlockCost(row)
			if maxCredit == nil && !s.gapUnlockPointsAllowed(ctx, known, points) {
				return nil, resources.PointsExceeded
			}
			needPaidBlockCheck = !(known && points == 0)
			if needPaidBlockCheck && s.hdhivePaidUnlockBlocked() {
				return nil, resources.ErrHDHiveInsufficientPoints
			}
		}
	}
	if s.cloud115 == nil || !s.cloud115.Configured() {
		return nil, resources.ErrTransferNotStarted
	}
	categoryLeaf := ""
	if targetCID == "" && resolveTarget == nil {
		cid, categoryLeaf = s.ResolveCloud115CategoryCID(ctx, cid, mediaType)
	}
	unlockedHere := source != "symedia" && share == nil
	if unlockedHere {
		releaseSlot, slotErr := s.reserveGapUnlockSlot(ctx, slug, title, needPaidBlockCheck, true)
		if slotErr != nil {
			return nil, slotErr
		}
		defer releaseSlot()
		unlock, unlockedShare, err := s.unlockHDHive(ctx, HDHiveUnlockRequest{Slug: slug, Title: title})
		if err != nil {
			if errors.Is(err, resources.ErrHDHiveInsufficientPoints) || errors.Is(err, resources.InsufficientPoints) {
				s.markHDHiveInsufficientPoints(ctx)
				return nil, resources.ErrHDHiveInsufficientPoints
			}
			return nil, err
		}
		if unlock.DryRun {
			return map[string]any{"dry_run": true}, nil
		}
		share = hdhive115ShareURL(unlockedShare)
	}
	if share == nil {
		return nil, resources.Failed
	}
	if tmdbID, _ := hdhiveNumber(row["tmdb_id"]); tmdbID > 0 && targetCID == "" && resolveTarget == nil {
		anchorTitle, _ := row["media_title"].(string)
		if strings.TrimSpace(anchorTitle) == "" {
			anchorTitle = title
		}
		anchorYear, _ := row["year"].(string)
		cid, _ = s.ResolveCloud115TMDBFolderCID(ctx, cid, anchorTitle, anchorYear, int64(tmdbID))
	}
	res, err := s.TransferCloud115Link(ctx, Cloud115TransferRequest{
		ShareURL:       share.String(),
		Passcode:       passcode,
		TargetCID:      cid,
		MediaType:      mediaType,
		TargetSeason:   targetSeason,
		TargetEpisodes: targetEpisodes,
		ResolveTarget: resolveTarget, RequireTargetEpisodes: resolveTarget != nil,
	})
	if err != nil {
		if unlockedHere && resolveTarget != nil {
			return nil, errors.New("影巢已解锁，115 分享或目标集未确认")
		}
		return nil, err
	}
	if res != nil && res["transferred"] == true && res["dry_run"] != true && targetSeason > 0 && len(targetEpisodes) > 0 && !strings.EqualFold(mediaType, "movie") {
		recorded := targetEpisodes
		if matched, ok := res["matched_episodes"].([]int); ok && len(matched) > 0 {
			recorded = matched
		}
		writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		_ = s.store.recordHDHiveGapEpisodes(writeCtx, slug, targetSeason, recorded)
		cancel()
	}
	if res != nil && categoryLeaf != "" {
		res["category"] = categoryLeaf
		res["message"] = "影巢资源已解锁并转存至 115（" + categoryLeaf + "），等待媒体入库"
	}
	return res, nil
}

func parseGapTargetEpisodes(row map[string]any) (int, []int) {
	if len(row) == 0 {
		return 0, nil
	}
	seasonNum, _ := hdhiveNumber(row["target_season"])
	season := int(seasonNum)
	if season <= 0 {
		return 0, nil
	}
	var eps []int
	switch raw := row["target_episodes"].(type) {
	case []int:
		for _, ep := range raw {
			if ep > 0 {
				eps = append(eps, ep)
			}
		}
	case []any:
		for _, item := range raw {
			if n, ok := hdhiveNumber(item); ok && int(n) > 0 {
				eps = append(eps, int(n))
			}
		}
	}
	return season, compactSortedInts(eps)
}

// ingestSymediaGap reserves an unlock quota slot under a short lock before
// performing the Symedia network ingest outside gapUnlockMu.
func (s *Service) ingestSymediaGap(ctx context.Context, row map[string]any, slug, title, cid string) (map[string]any, error) {
	ingester, ok := s.hdhiveSymedia.(HDHive115Ingester)
	resourceURL, _ := resources.HDHive115Resource(row, slug)
	if !ok || resourceURL == "" {
		return nil, resources.ErrTransferNotStarted
	}
	points, known := symediaHDHiveUnlockCost(row)
	if !s.symediaGapUnlockPointsAllowed(ctx, points, known) {
		return nil, resources.PointsExceeded
	}
	needPaidBlockCheck := !(known && points == 0)
	releaseSlot, err := s.reserveGapUnlockSlot(ctx, slug, title, needPaidBlockCheck, true)
	if err != nil {
		return nil, err
	}
	defer releaseSlot()
	// Ingest uses Symedia's configured 115 intake. It must match MediaHub's target.
	if err := ingester.IngestHDHive115(ctx, resourceURL); err != nil {
		if errors.Is(err, resources.ErrHDHiveInsufficientPoints) || errors.Is(err, resources.InsufficientPoints) {
			s.markHDHiveInsufficientPoints(ctx)
			return nil, resources.ErrHDHiveInsufficientPoints
		}
		return nil, err
	}
	if s.onHDHiveIngestSuccess != nil {
		s.onHDHiveIngestSuccess("symedia_hdhive")
	}
	return map[string]any{"transferred": true, "target_cid": cid, "message": "影巢资源已通过 Symedia 转存至 115，等待入库"}, nil
}

func symediaHDHiveUnlockCost(row map[string]any) (int, bool) {
	points, known, present := hdhiveRawPointsCost(row)
	if !present {
		return 0, false
	}
	return points, known
}

func (s *Service) symediaGapUnlockPointsAllowed(ctx context.Context, points int, known bool) bool {
	limit := s.HDHiveGapPointsLimit(ctx)
	if limit == nil {
		return true
	}
	if !known {
		return s.configBool(ctx, "hdhive", "allow_unknown_points", false)
	}
	return points <= *limit
}

func symediaHDHive115Share(row map[string]any) *url.URL {
	for _, key := range []string{"share_url", "full_url", "url"} {
		raw, _ := row[key].(string)
		if share := hdhive115ShareURL(raw); share != nil {
			return share
		}
	}
	return nil
}

func hdhive115ShareURL(raw string) *url.URL {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.User != nil || u.Port() != "" || (u.Scheme != "https" && u.Scheme != "http") || !gapSharePath.MatchString(u.Path) {
		return nil
	}
	switch strings.TrimPrefix(strings.ToLower(u.Hostname()), "www.") {
	case "115.com", "115cdn.com", "anxia.com":
		return u
	default:
		return nil
	}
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

func (s *Service) gapUnlockPointsAllowed(ctx context.Context, known bool, points int) bool {
	limit := s.HDHiveGapPointsLimit(ctx)
	if !known {
		return limit == nil && s.configBool(ctx, "hdhive", "allow_unknown_points", false)
	}
	return points >= 0 && (limit == nil || points <= *limit)
}

// HDHiveManualTransferOptions carries all parameters for an admin-initiated
// manual HDHive unlock & transfer from /requests_admin, /gaps, or /refine.
type HDHiveManualTransferOptions struct {
	Slug        string
	Title       string
	Year        string
	TargetCID   string
	MediaType   string
	PanType     string
	TMDBID      int64
	RebuildSTRM bool
	DryRun      bool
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
	return s.TransferHDHiveManualAnchored(ctx, slug, title, "", targetCID, mediaType, 0, true, dryRun)
}

// TransferHDHiveManualAnchored unlocks an HDHive resource and transfers it to
// 115 (or Quark / 115 offline) with automatic category ("电影"/"剧集") and optional TMDB
// anchor folder ("{Title} ({Year}) {tmdbid=X}") creation.
// rebuildSTRM controls whether CMS .strm rebuild is triggered after 115 transfer
// (false only when FBZ native cloud115 takeover is active on a non-STRM target).
func (s *Service) TransferHDHiveManualAnchored(ctx context.Context, slug, title, year, targetCID, mediaType string, tmdbID int64, rebuildSTRM, dryRun bool) (map[string]any, error) {
	return s.TransferHDHiveManualWithOptions(ctx, HDHiveManualTransferOptions{
		Slug:        slug,
		Title:       title,
		Year:        year,
		TargetCID:   targetCID,
		MediaType:   mediaType,
		TMDBID:      tmdbID,
		RebuildSTRM: rebuildSTRM,
		DryRun:      dryRun,
	})
}

func (s *Service) hasLocalHDHiveTransferBackend(ctx context.Context) (cloud115Ready, quarkReady bool) {
	cloud115Def, cloud115Err := s.GetPlugin(ctx, "cloud115")
	cloud115Ready = (cloud115Err != nil || cloud115Def.Enabled) && s.cloud115 != nil && s.cloud115.Configured()
	quarkDef, quarkErr := s.GetPlugin(ctx, "quark115")
	quarkReady = quarkErr == nil && quarkDef.Enabled && s.quark != nil && s.quark.Configured()
	return cloud115Ready, quarkReady
}

func validateLocalHDHivePanSupport(hintPanType string, cloud115Ready, quarkReady bool) error {
	pan := strings.ToLower(strings.TrimSpace(hintPanType))
	switch pan {
	case "":
		if !cloud115Ready && !quarkReady {
			return fmt.Errorf("%w: 115 网盘与夸克转存插件均未配置，无法执行转存", ErrDependencyNotConfigured)
		}
		return nil
	case "115", "cloud115", "115pan", "115网盘":
		if !cloud115Ready {
			return fmt.Errorf("%w: 115 网盘未配置或未启用，无法执行转存", ErrDependencyNotConfigured)
		}
		return nil
	case "magnet", "ed2k", "磁力", "磁力链接", "电驴":
		if !cloud115Ready {
			return fmt.Errorf("%w: 115 网盘未配置或未启用，无法提交磁力/ED2K 离线下载", ErrDependencyNotConfigured)
		}
		return nil
	case "quark", "夸克", "夸克网盘", "quarkpan":
		if !quarkReady {
			return fmt.Errorf("%w: 夸克转存插件未启用或未配置夸克 Cookie，无法执行转存", ErrDependencyNotConfigured)
		}
		return nil
	default:
		return fmt.Errorf("%w: 该影巢资源暂不支持自动转存（目前支持 115 网盘、夸克网盘及 magnet/ed2k 离线）", ErrInvalidArgument)
	}
}

func shouldFallbackFBZFulfillToUnlock(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	if errors.Is(err, ErrPluginDisabled) || errors.Is(err, ErrDependencyNotConfigured) {
		return false
	}
	if errors.Is(err, resources.ErrHDHiveInsufficientPoints) || errors.Is(err, resources.InsufficientPoints) || resources.IsInsufficientPointsError(err) {
		return false
	}
	return true
}

// TransferHDHiveManualWithOptions executes an admin-initiated HDHive unlock + transfer.
// When backed by FBZ, it attempts atomic FulfillHDHive first (preserving zero-local-115
// workflows) and falls back to FBZ /unlock + local 115/Quark/offline transfer whenever
// FBZ fulfill cannot run (e.g. missing storage account/library or unsupported panType)
// and a local transfer backend is configured.
func (s *Service) TransferHDHiveManualWithOptions(ctx context.Context, opts HDHiveManualTransferOptions) (map[string]any, error) {
	slug := strings.TrimSpace(opts.Slug)
	title := strings.TrimSpace(opts.Title)
	year := strings.TrimSpace(opts.Year)
	targetCID := strings.TrimSpace(opts.TargetCID)
	mediaType := strings.TrimSpace(opts.MediaType)
	hintPanType := strings.ToLower(strings.TrimSpace(opts.PanType))
	tmdbID := opts.TMDBID
	dryRun := opts.DryRun

	if slug == "" {
		return nil, errors.New("缺少影巢资源标识")
	}
	client := s.activeHDHiveClient(ctx)
	fulfiller, isFBZ := client.(HDHiveFBZFulfiller)
	var effectiveDryRun bool
	if isFBZ {
		effectiveDryRun = dryRun || s.dryRun || s.configBool(ctx, "hdhive", "dry_run", true)
		if effectiveDryRun {
			return map[string]any{
				"status":  "success",
				"dry_run": true,
				"slug":    slug,
				"message": "模拟执行，未提交 FBZ 影巢入库",
			}, nil
		}
	} else {
		effectiveDryRun = dryRun || s.dryRun || s.IsCloud115DryRun(ctx)
		if effectiveDryRun {
			return map[string]any{
				"status":  "success",
				"dry_run": true,
				"slug":    slug,
				"message": "模拟执行，未提交 115",
			}, nil
		}
	}
	releaseSlot, slotErr := s.reserveGapUnlockSlot(ctx, slug, title, false, false)
	if slotErr != nil {
		return nil, errors.New("该影巢资源正在转存中，请稍后重试")
	}
	defer releaseSlot()

	cloud115Ready, quarkReady := s.hasLocalHDHiveTransferBackend(ctx)
	if isFBZ {
		def, err := s.GetPlugin(ctx, "hdhive")
		if err != nil {
			return nil, err
		}
		if !def.Enabled {
			return nil, ErrPluginDisabled
		}
		if !client.Configured() {
			return nil, ErrDependencyNotConfigured
		}
		cid := targetCID
		categoryLeaf := Cloud115CategoryLeaf(mediaType)
		if cid == "" && s.cloud115 != nil && s.cloud115.Configured() {
			if resolved, _, cErr := s.cloud115Target(ctx, false); cErr == nil && resolved != "" && resolved != "0" {
				cid = resolved
			}
			if mediaType != "" && cid != "" && cid != "0" {
				cid, categoryLeaf = s.ResolveCloud115CategoryCID(ctx, cid, mediaType)
			}
		}
		tmdbFolder := FormatCloud115TMDBFolderName(title, year, tmdbID)
		targetDir := cid
		if targetDir == "0" {
			targetDir = ""
		}
		outcome, fErr := fulfiller.FulfillHDHive(ctx, HDHiveFBZFulfillRequest{
			Slug:          slug,
			Title:         title,
			ResourceTitle: title,
			MediaType:     mediaType,
			TMDBID:        tmdbID,
			PanType:       hintPanType,
			TargetCID:     targetDir,
			SubfolderName: tmdbFolder,
		})
		if fErr == nil {
			summary := ""
			pointsCost := 0
			jobID := ""
			deliveryMode := ""
			libraryID := ""
			libraryName := ""
			if outcome != nil {
				summary = logx.RedactInlineSecrets(strings.TrimSpace(outcome.Summary))
				pointsCost = outcome.PointsCost
				jobID = outcome.JobID
				deliveryMode = outcome.DeliveryMode
				libraryID = outcome.LibraryID
				libraryName = outcome.LibraryName
			}
			if summary == "" {
				summary = "影巢资源已通过 FBZ 插件解锁并提交入库"
			}
			writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			_, _ = s.store.addHDHiveUnlock(writeCtx, HDHiveUnlockRecord{
				Slug:       slug,
				Title:      title,
				PointsCost: pointsCost,
				Status:     "unlocked",
				DryRun:     false,
				Detail: map[string]any{
					"message":       summary,
					"backend":       "fbz",
					"job_id":        jobID,
					"delivery_mode": deliveryMode,
					"library_id":    libraryID,
					"library_name":  libraryName,
				},
			})
			cancel()
			if s.onHDHiveIngestSuccess != nil {
				s.onHDHiveIngestSuccess("fbz_hdhive")
			}
			panOut := hintPanType
			if panOut == "" {
				panOut = "115"
			}
			return map[string]any{
				"status":       "success",
				"provider":     "hdhive",
				"pan_type":     panOut,
				"slug":         slug,
				"transferred":  true,
				"target_cid":   cid,
				"category":     categoryLeaf,
				"tmdb_folder":  tmdbFolder,
				"strm_rebuilt": false,
				"data": map[string]any{
					"status":        "transferred",
					"target_cid":    cid,
					"category":      categoryLeaf,
					"tmdb_folder":   tmdbFolder,
					"job_id":        jobID,
					"delivery_mode": deliveryMode,
					"library_id":    libraryID,
					"library_name":  libraryName,
				},
				"message": summary,
			}, nil
		}
		if errors.Is(fErr, resources.ErrHDHiveInsufficientPoints) || errors.Is(fErr, resources.InsufficientPoints) || resources.IsInsufficientPointsError(fErr) {
			s.markHDHiveInsufficientPoints(ctx)
			return nil, fErr
		}
		if !shouldFallbackFBZFulfillToUnlock(fErr) {
			return nil, fErr
		}
		if panErr := validateLocalHDHivePanSupport(hintPanType, cloud115Ready, quarkReady); panErr != nil {
			if errors.Is(panErr, ErrInvalidArgument) {
				return nil, panErr
			}
			return nil, fErr
		}
		// Fall through to FBZ /unlock + local 115 / Quark / offline dispatch.
	}

	if panErr := validateLocalHDHivePanSupport(hintPanType, cloud115Ready, quarkReady); panErr != nil {
		return nil, panErr
	}
	unlockRec, unlockOut, err := s.unlockHDHiveDetail(ctx, HDHiveUnlockRequest{
		Slug:   slug,
		Title:  title,
		DryRun: &effectiveDryRun,
	})
	if err != nil {
		if errors.Is(err, resources.ErrHDHiveInsufficientPoints) || errors.Is(err, resources.InsufficientPoints) || resources.IsInsufficientPointsError(err) {
			s.markHDHiveInsufficientPoints(ctx)
		}
		return nil, err
	}
	if unlockRec.DryRun {
		return map[string]any{
			"status":  "success",
			"dry_run": true,
			"slug":    slug,
			"message": "影巢处于模拟模式，未提交转存",
		}, nil
	}
	shareURL := ""
	accessCode := ""
	if unlockOut != nil {
		shareURL = strings.TrimSpace(unlockOut.ShareURL)
		accessCode = strings.TrimSpace(unlockOut.AccessCode)
	}
	return s.dispatchUnlockedHDHiveLink(ctx, opts, shareURL, accessCode, cloud115Ready, effectiveDryRun)
}

func (s *Service) dispatchUnlockedHDHiveLink(
	ctx context.Context,
	opts HDHiveManualTransferOptions,
	shareURL, accessCode string,
	cloud115Ready, effectiveDryRun bool,
) (map[string]any, error) {
	slug := strings.TrimSpace(opts.Slug)
	title := strings.TrimSpace(opts.Title)
	year := strings.TrimSpace(opts.Year)
	targetCID := strings.TrimSpace(opts.TargetCID)
	mediaType := strings.TrimSpace(opts.MediaType)
	hintPanType := strings.ToLower(strings.TrimSpace(opts.PanType))
	tmdbID := opts.TMDBID
	rebuildSTRM := opts.RebuildSTRM

	shareURL = strings.TrimSpace(shareURL)
	accessCode = strings.TrimSpace(accessCode)
	if shareURL == "" {
		return nil, errors.New("影巢解锁成功但未返回有效的 115 分享链接或磁力/ED2K 离线链接")
	}

	lowerURL := strings.ToLower(shareURL)
	if strings.HasPrefix(lowerURL, "magnet:") || strings.HasPrefix(lowerURL, "ed2k:") {
		if !cloud115Ready {
			return nil, errors.New("115 网盘未配置，无法提交磁力/ED2K 离线下载")
		}
		offlinePan := "ed2k"
		if strings.HasPrefix(lowerURL, "magnet:") {
			offlinePan = "magnet"
		}
		offRes, offErr := s.TransferCloud115Offline(ctx, Cloud115OfflineRequest{
			URL:       shareURL,
			TargetCID: targetCID,
			MediaType: mediaType,
			TMDBID:    tmdbID,
			Title:     title,
			Year:      year,
			DryRun:    &effectiveDryRun,
		})
		if offErr != nil {
			return nil, offErr
		}
		offCID, _ := offRes["target_cid"].(string)
		offDry, _ := offRes["dry_run"].(bool)
		msg := "影巢离线资源已解锁并提交 115 离线下载，等待媒体入库"
		if offDry {
			msg = "模拟执行，未提交 115 离线下载"
		}
		return map[string]any{
			"status":      "success",
			"provider":    "hdhive",
			"pan_type":    offlinePan,
			"slug":        slug,
			"transferred": !offDry,
			"submitted":   !offDry,
			"dry_run":     offDry,
			"target_cid":  offCID,
			"data": map[string]any{
				"status":     "transferred",
				"target_cid": offCID,
				"offline":    offRes,
			},
			"message": msg,
		}, nil
	}

	u, err := url.Parse(shareURL)
	if err != nil || u.User != nil || u.Port() != "" || (u.Scheme != "https" && u.Scheme != "http") {
		if hintPanType == "magnet" || hintPanType == "ed2k" {
			return nil, errors.New("影巢解锁未返回有效的 115 分享链接或磁力/ED2K 离线链接")
		}
		return nil, errors.New("影巢返回的分享链接格式无效，仅支持 115 / 夸克分享或磁力/ED2K 离线")
	}
	host := strings.TrimPrefix(strings.ToLower(u.Hostname()), "www.")
	switch host {
	case "115.com", "115cdn.com", "anxia.com":
		if !gapSharePath.MatchString(u.Path) {
			return nil, errors.New("影巢返回的 115 分享链接路径无效")
		}
		if !cloud115Ready {
			return nil, errors.New("115 网盘未配置，无法执行转存")
		}
		passcode := accessCode
		if passcode == "" {
			passcode = strings.TrimSpace(u.Query().Get("password"))
		}
		if passcode == "" {
			passcode = strings.TrimSpace(u.Query().Get("pwd"))
		}
		cid := targetCID
		categoryLeaf := ""
		tmdbFolder := ""
		if cid == "" || cid == "0" {
			resolved, _, err := s.cloud115Target(ctx, false)
			if err != nil || resolved == "" || resolved == "0" {
				return nil, errors.New("未配置 115 默认转存目录（target_cid）")
			}
			cid = resolved
		}
		if mediaType != "" && cid != "" && cid != "0" {
			cid, categoryLeaf = s.ResolveCloud115CategoryCID(ctx, cid, mediaType)
		}
		if tmdbID > 0 && title != "" && cid != "" && cid != "0" {
			cid, tmdbFolder = s.ResolveCloud115TMDBFolderCID(ctx, cid, title, year, tmdbID)
		}
		tr, err := s.TransferCloud115Link(ctx, Cloud115TransferRequest{
			ShareURL:    u.String(),
			Passcode:    passcode,
			TargetCID:   cid,
			RebuildSTRM: &rebuildSTRM,
			DryRun:      &effectiveDryRun,
		})
		if err != nil {
			return nil, err
		}
		pathDesc := categoryLeaf
		if tmdbFolder != "" {
			if pathDesc != "" {
				pathDesc += " / " + tmdbFolder
			} else {
				pathDesc = tmdbFolder
			}
		}
		strmRebuilt, _ := tr["strm_rebuilt"].(bool)
		var msg string
		if !rebuildSTRM {
			msg = "影巢资源已解锁并直转 115，等待 FBZ 媒体库整理入库"
			if pathDesc != "" {
				msg = "影巢资源已解锁并直转 115（" + pathDesc + "），等待 FBZ 媒体库整理入库"
			}
		} else {
			msg = "影巢资源已解锁并转存至 115，等待 STRM 兜底重建入库"
			if pathDesc != "" {
				msg = "影巢资源已解锁并转存至 115（" + pathDesc + "），等待 STRM 兜底重建入库"
			}
		}
		return map[string]any{
			"status":       "success",
			"provider":     "hdhive",
			"pan_type":     "115",
			"slug":         slug,
			"transferred":  true,
			"target_cid":   cid,
			"category":     categoryLeaf,
			"tmdb_folder":  tmdbFolder,
			"share_url":    u.String(),
			"strm_rebuilt": strmRebuilt,
			"data": map[string]any{
				"status":       "transferred",
				"target_cid":   cid,
				"category":     categoryLeaf,
				"tmdb_folder":  tmdbFolder,
				"strm_rebuilt": strmRebuilt,
				"transfer":     tr,
			},
			"message": msg,
		}, nil
	case "pan.quark.cn", "quark.cn":
		if !gapSharePath.MatchString(u.Path) {
			return nil, errors.New("影巢返回的夸克分享链接路径无效")
		}
		passcode := accessCode
		if passcode == "" {
			passcode = strings.TrimSpace(u.Query().Get("password"))
		}
		if passcode == "" {
			passcode = strings.TrimSpace(u.Query().Get("pwd"))
		}
		categoryLeaf := Cloud115CategoryLeaf(mediaType)
		basePath := strings.TrimRight(strings.TrimSpace(s.configString(ctx, "quark115", "target_path", "/115转存")), "/")
		if basePath == "" {
			basePath = "/115转存"
		}
		targetPath := basePath
		if categoryLeaf != "" {
			targetPath = basePath + "/" + categoryLeaf
		}
		qTargetCID := targetCID
		if qTargetCID == "" && categoryLeaf != "" {
			qTargetCID, _ = s.ResolveCloud115CategoryCID(ctx, "", mediaType)
		}
		job, qErr := s.SubmitQuark115Job(ctx, QuarkSubmitRequest{
			ShareURL:   u.String(),
			Passcode:   passcode,
			TargetCID:  qTargetCID,
			TargetPath: targetPath,
			SeriesName: title,
			DryRun:     &effectiveDryRun,
		})
		if qErr != nil {
			if errors.Is(qErr, ErrPluginDisabled) {
				return nil, errors.New("夸克转存插件（quark115）未启用，请先在插件中心开启")
			}
			return nil, fmt.Errorf("夸克转存失败：%w", qErr)
		}
		if job.Status == "failed" {
			errMsg := strings.TrimSpace(job.LastError)
			if errMsg == "" {
				errMsg = "夸克转存任务执行失败"
			}
			return nil, errors.New(errMsg)
		}
		if !job.DryRun && (job.TotalItems == 0 || job.ProcessedItems == 0) {
			return nil, errors.New("夸克分享未成功转存任何文件，请检查夸克 Cookie 与链接有效性")
		}
		msg := "影巢夸克资源已解锁并提交夸克转存插件处理，等待媒体入库"
		if job.DryRun {
			msg = "模拟执行，未提交夸克转存"
		} else if categoryLeaf != "" {
			msg = "影巢夸克资源已解锁并通过夸克转存插件提交（" + categoryLeaf + "），等待媒体入库"
		}
		return map[string]any{
			"status":      "success",
			"provider":    "quark115",
			"pan_type":    "quark",
			"slug":        slug,
			"transferred": !job.DryRun,
			"dry_run":     job.DryRun,
			"target_cid":  job.TargetCID,
			"category":    categoryLeaf,
			"job":         job,
			"data": map[string]any{
				"status":     "transferred",
				"target_cid": job.TargetCID,
				"category":   categoryLeaf,
				"job":        job,
			},
			"message": msg,
		}, nil
	default:
		if hintPanType == "magnet" || hintPanType == "ed2k" {
			return nil, errors.New("影巢解锁结果既非 115 分享链接也非磁力/ED2K 离线链接，无法执行离线下载")
		}
		return nil, errors.New("该影巢资源暂不支持自动转存（目前支持 115 网盘、夸克网盘及 magnet/ed2k 离线）")
	}
}
