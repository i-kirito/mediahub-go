package subscription

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"

	"mediahub-go/internal/domain/resources"
)

var (
	washExplicitRemuxDiscRe = regexp.MustCompile(`(?i)(\bremux\b|\bbdremux\b|原盘|\.iso(\s|$|[\])】）]))`)
	washRemuxDiscRe         = regexp.MustCompile(`(?i)(\bremux\b|\bbdremux\b|\buhd[\s._-]*blu-?ray\b|原盘|\.iso(\s|$|[\])】）]))`)
	washEncodeExcludeRe     = regexp.MustCompile(`(?i)((?:\b|_)x26[45](?:\b|_)|(?:\b|_)h\.?26[45](?:\b|_)|(?:\b|_)web-?dl(?:\b|_)|(?:\b|_)webrip(?:\b|_)|(?:\b|_)bdrip(?:\b|_)|(?:\b|_)dvdrip(?:\b|_)|(?:\b|_)encode(?:\b|_))`)
)

// IsValidWashSource reports whether raw is a supported wash source strategy.
func IsValidWashSource(raw string) bool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case WashSourceCloud, WashSourcePT, WashSourceCloudFirst, WashSourcePTFirst:
		return true
	default:
		return false
	}
}

// IsValidWashTargetQuality reports whether raw is a supported wash target quality.
func IsValidWashTargetQuality(raw string) bool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case WashQuality4K, WashQuality4KRemux, WashQuality1080pRemux, WashQualityAnyHigher:
		return true
	default:
		return false
	}
}

// DefaultWashConfig returns the safe default wash policy (disabled by default).
func DefaultWashConfig() WashConfig {
	return WashConfig{
		Enabled:         false,
		Source:          WashSourceCloudFirst,
		TargetQuality:   WashQuality4K,
		IntervalMinutes: 180,
		MaxPerRun:       10,
	}
}

// ValidateWashConfig normalizes and strictly validates WashConfig fields.
func ValidateWashConfig(cfg WashConfig) (WashConfig, error) {
	cfg.Source = strings.ToLower(strings.TrimSpace(cfg.Source))
	if !IsValidWashSource(cfg.Source) {
		return cfg, fmt.Errorf("%w: source 仅支持 cloud / pt / cloud_first / pt_first", ErrInvalidArgument)
	}
	cfg.TargetQuality = strings.ToLower(strings.TrimSpace(cfg.TargetQuality))
	if !IsValidWashTargetQuality(cfg.TargetQuality) {
		return cfg, fmt.Errorf("%w: target_quality 仅支持 4k / 4k_remux / 1080p_remux / any_higher", ErrInvalidArgument)
	}
	if cfg.IntervalMinutes < 15 || cfg.IntervalMinutes > 10080 {
		return cfg, fmt.Errorf("%w: 洗版巡检间隔必须在 15..10080 分钟范围内", ErrInvalidArgument)
	}
	if cfg.MaxPerRun < 1 || cfg.MaxPerRun > 100 {
		return cfg, fmt.Errorf("%w: 单轮洗版上限必须在 1..100 范围内", ErrInvalidArgument)
	}
	return cfg, nil
}

// GetWashConfig returns the singleton wash configuration.
func (s *Service) GetWashConfig(ctx context.Context) (WashConfig, error) {
	var cfg WashConfig
	var enabledInt int
	err := s.store.reader.QueryRowContext(ctx, `
		SELECT enabled, source, target_quality, interval_minutes, max_per_run, updated_at
		FROM subscription_wash_config
		WHERE id = 1
	`).Scan(&enabledInt, &cfg.Source, &cfg.TargetQuality, &cfg.IntervalMinutes, &cfg.MaxPerRun, &cfg.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		def := DefaultWashConfig()
		if _, insErr := s.store.writer.ExecContext(ctx, `INSERT OR IGNORE INTO subscription_wash_config (id) VALUES (1)`); insErr != nil {
			return def, insErr
		}
		return def, nil
	}
	if err != nil {
		return cfg, err
	}
	cfg.Enabled = enabledInt != 0
	return cfg, nil
}

// UpdateWashConfig validates and persists the singleton wash configuration.
func (s *Service) UpdateWashConfig(ctx context.Context, cfg WashConfig) (WashConfig, error) {
	clean, err := ValidateWashConfig(cfg)
	if err != nil {
		return cfg, err
	}
	now := s.store.nowText()
	_, err = s.store.writer.ExecContext(ctx, `
		INSERT INTO subscription_wash_config (id, enabled, source, target_quality, interval_minutes, max_per_run, updated_at)
		VALUES (1, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			enabled = excluded.enabled,
			source = excluded.source,
			target_quality = excluded.target_quality,
			interval_minutes = excluded.interval_minutes,
			max_per_run = excluded.max_per_run,
			updated_at = excluded.updated_at
	`, boolToInt(clean.Enabled), clean.Source, clean.TargetQuality, clean.IntervalMinutes, clean.MaxPerRun, now)
	if err != nil {
		return clean, err
	}
	clean.UpdatedAt = now
	return clean, nil
}

// WashCandidateQualifies checks whether a candidate title/metadata string strictly
// upgrades the current library quality without downgrading and satisfies targetQuality.
func WashCandidateQualifies(text string, currentHeight int, targetQuality string) bool {
	return WashCandidateQualifiesWithMax(text, currentHeight, currentHeight, targetQuality)
}

// WashCandidateQualifiesWithMax checks whether a candidate title/metadata string
// strictly upgrades the current library quality without downgrading maxPresentHeight
// and satisfies targetQuality. Unknown currentHeight (<= 0) fails closed.
func WashCandidateQualifiesWithMax(text string, currentHeight, maxPresentHeight int, targetQuality string) bool {
	if currentHeight <= 0 {
		return false
	}
	candHeight := resources.ParseResolutionHeight(text)
	if candHeight <= 0 {
		return false
	}
	if maxPresentHeight > 0 && candHeight < maxPresentHeight {
		return false
	}
	remuxOrDisc := isWashRemuxCandidate(text)

	switch strings.ToLower(strings.TrimSpace(targetQuality)) {
	case WashQuality4K:
		return candHeight >= 2160 && candHeight > currentHeight
	case WashQuality4KRemux:
		return candHeight >= 2160 && remuxOrDisc && candHeight >= currentHeight
	case WashQuality1080pRemux:
		if candHeight < 1080 || candHeight < currentHeight {
			return false
		}
		if candHeight >= 2160 && candHeight > currentHeight {
			return true
		}
		return remuxOrDisc
	case WashQualityAnyHigher:
		return candHeight > currentHeight
	default:
		return candHeight >= 2160 && candHeight > currentHeight
	}
}

func isWashRemuxCandidate(text string) bool {
	if washExplicitRemuxDiscRe.MatchString(text) || isSingleISOFile(text, "") {
		return true
	}
	if !washRemuxDiscRe.MatchString(text) {
		return false
	}
	return !washEncodeExcludeRe.MatchString(text)
}

func isLibraryQualitySatisfied(targetQuality string, knownHeight int, qualityKnown bool) bool {
	if !qualityKnown || knownHeight <= 0 {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(targetQuality)) {
	case WashQuality4K:
		return knownHeight >= 2160
	case WashQuality4KRemux, WashQuality1080pRemux, WashQualityAnyHigher:
		// Never auto-complete REMUX or any_higher targets purely from video height.
		return false
	default:
		return false
	}
}

func washChannelOrder(source string) []string {
	switch strings.ToLower(strings.TrimSpace(source)) {
	case WashSourceCloud:
		return []string{WashSourceCloud}
	case WashSourcePT:
		return []string{WashSourcePT}
	case WashSourcePTFirst:
		return []string{WashSourcePT, WashSourceCloud}
	default:
		return []string{WashSourceCloud, WashSourcePT}
	}
}

func computeTVWashLibraryQuality(sub ContentSubscription, inv SeasonInventory) (minHeight, maxHeight int, allEpisodesKnown bool) {
	for _, h := range inv.Heights {
		if h > maxHeight {
			maxHeight = h
		}
	}
	start := max(1, sub.StartEpisode)
	seasonTotal := inv.Total
	if seasonTotal <= 0 {
		seasonTotal = sub.TotalEpisodes
	}
	if seasonTotal > 0 && seasonTotal >= start {
		allKnown := true
		for ep := start; ep <= seasonTotal; ep++ {
			h := inv.Heights[ep]
			if h <= 0 {
				allKnown = false
				continue
			}
			if minHeight == 0 || h < minHeight {
				minHeight = h
			}
		}
		return minHeight, maxHeight, allKnown && minHeight > 0
	}
	for _, h := range inv.Heights {
		if h > 0 && (minHeight == 0 || h < minHeight) {
			minHeight = h
		}
	}
	return minHeight, maxHeight, false
}

// RunWash evaluates wash_pending subscriptions against library quality and dispatches
// strictly higher-quality upgrades via the configured wash source strategy.
func (s *Service) RunWash(ctx context.Context, req WashRunRequest) (*WashRunResult, error) {
	if req.SubscriptionID < 0 {
		return nil, fmt.Errorf("%w: 无效的 subscription_id", ErrInvalidArgument)
	}
	cfg, err := s.GetWashConfig(ctx)
	if err != nil {
		return nil, err
	}
	effectiveSource := cfg.Source
	if rawOverride := strings.TrimSpace(req.SourceOverride); rawOverride != "" {
		norm := strings.ToLower(rawOverride)
		if !IsValidWashSource(norm) {
			return nil, fmt.Errorf("%w: source_override 仅支持 cloud / pt / cloud_first / pt_first", ErrInvalidArgument)
		}
		effectiveSource = norm
	}

	if !s.washRunning.CompareAndSwap(false, true) {
		return nil, ErrWashRunInProgress
	}
	defer s.washRunning.Store(false)

	var targets []ContentSubscription
	if req.SubscriptionID > 0 {
		sub, gErr := s.store.GetContent(ctx, req.SubscriptionID)
		if gErr != nil {
			return nil, gErr
		}
		if sub.Status != StatusWashPending {
			return nil, fmt.Errorf("%w: 订阅「%s」当前状态为 %s，仅待洗版 (wash_pending) 订阅可执行洗版", ErrInvalidArgument, sub.Title, sub.Status)
		}
		targets = []ContentSubscription{*sub}
	} else {
		ids, qErr := s.washPendingIDs(ctx, cfg.MaxPerRun)
		if qErr != nil {
			return nil, qErr
		}
		targets = make([]ContentSubscription, 0, len(ids))
		for _, id := range ids {
			sub, gErr := s.store.GetContent(ctx, id)
			if gErr != nil {
				if errors.Is(gErr, ErrNotFound) {
					continue
				}
				return nil, gErr
			}
			if sub.Status == StatusWashPending {
				targets = append(targets, *sub)
			}
		}
	}

	result := &WashRunResult{
		DryRun:        req.DryRun,
		Source:        effectiveSource,
		TargetQuality: cfg.TargetQuality,
		Items:         make([]WashItemResult, 0, len(targets)),
	}

	for _, sub := range targets {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		item := s.washSingleSubscription(ctx, sub, effectiveSource, cfg.TargetQuality, req.DryRun, req.automatic)
		result.Processed++
		switch item.Action {
		case WashActionAlreadySatisfied:
			result.SatisfiedCount++
		case WashActionWouldWash:
			result.WouldWashCount++
		case WashActionWashed:
			result.WashedCount++
		case WashActionSkipped:
			result.SkippedCount++
		case WashActionNoMatch:
			result.NoMatchCount++
		case WashActionError:
			result.ErrorCount++
		}
		result.Items = append(result.Items, item)
	}
	return result, nil
}

func (s *Service) washPendingIDs(ctx context.Context, limit int) ([]int64, error) {
	query := `SELECT id FROM content_subscriptions WHERE status = ? ORDER BY last_checked_at ASC, updated_at DESC, id ASC`
	var args []any
	args = append(args, StatusWashPending)
	if limit > 0 {
		query += ` LIMIT ?`
		args = append(args, limit)
	}
	rows, err := s.store.reader.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func (s *Service) washSingleSubscription(
	ctx context.Context,
	sub ContentSubscription,
	effectiveSource string,
	targetQuality string,
	dryRun bool,
	automatic bool,
) WashItemResult {
	item := WashItemResult{
		SubscriptionID: sub.ID,
		Title:          sub.Title,
	}

	currentHeight := 0
	maxPresentHeight := 0
	qualityKnown := false
	var tvInv *SeasonInventory

	if sub.MediaType == "tv" {
		if s.autoHandlers.SeasonInventory != nil && sub.TMDBID > 0 && sub.Season > 0 {
			inv, err := s.autoHandlers.SeasonInventory(ctx, sub.TMDBID, sub.Season)
			if err != nil {
				item.Action = WashActionError
				item.Message = "读取媒体库当前画质失败: " + err.Error()
				if !dryRun {
					s.recordWashOutcome(ctx, sub.ID, false, "", item.Message)
				}
				return item
			}
			tvInv = &inv
			currentHeight, maxPresentHeight, qualityKnown = computeTVWashLibraryQuality(sub, inv)
		}
	} else {
		if s.autoHandlers.MovieQuality != nil && sub.TMDBID > 0 {
			mq, err := s.autoHandlers.MovieQuality(ctx, sub.TMDBID)
			if err != nil {
				item.Action = WashActionError
				item.Message = "读取媒体库当前画质失败: " + err.Error()
				if !dryRun {
					s.recordWashOutcome(ctx, sub.ID, false, "", item.Message)
				}
				return item
			}
			if mq.Exists {
				h := mq.MaxHeight
				if h <= 0 {
					h = mq.MinHeight
				}
				if h > 0 {
					currentHeight = h
					maxPresentHeight = h
					qualityKnown = true
				}
			}
		}
	}

	if currentHeight <= 0 {
		item.Action = WashActionSkipped
		item.Message = "无法确认媒体库当前画质，为防降级已跳过洗版"
		if !dryRun {
			s.recordWashOutcome(ctx, sub.ID, false, "", "")
		}
		return item
	}

	if isLibraryQualitySatisfied(targetQuality, currentHeight, qualityKnown) {
		item.Action = WashActionAlreadySatisfied
		if dryRun {
			item.Message = fmt.Sprintf("媒体库当前画质 (%dp) 已满足目标 %s（预演未修改状态）", currentHeight, targetQuality)
			return item
		}
		now := s.store.nowText()
		if _, err := s.store.writer.ExecContext(ctx, `
			UPDATE content_subscriptions
			SET status = ?, enabled = 0, next_check_at = '', last_checked_at = ?, last_error = '', updated_at = ?
			WHERE id = ? AND status = ?
		`, StatusCompleted, now, now, sub.ID, StatusWashPending); err != nil {
			item.Action = WashActionError
			item.Message = "标记已完成失败: " + err.Error()
			return item
		}
		item.Message = fmt.Sprintf("媒体库当前画质 (%dp) 已满足目标 %s，已自动标记为已完成", currentHeight, targetQuality)
		return item
	}

	channels := washChannelOrder(effectiveSource)
	var notes []string
	allSkipped := true
	var firstErr error

	for _, ch := range channels {
		var outcome WashChannelOutcome
		var chErr error
		switch ch {
		case WashSourceCloud:
			outcome, chErr = s.tryWashCloud(ctx, sub, currentHeight, maxPresentHeight, tvInv, targetQuality, dryRun, automatic)
		case WashSourcePT:
			outcome, chErr = s.tryWashPT(ctx, sub, currentHeight, maxPresentHeight, tvInv, targetQuality, dryRun)
		}
		if chErr != nil {
			allSkipped = false
			if firstErr == nil {
				firstErr = chErr
			}
			notes = append(notes, ch+": "+chErr.Error())
			continue
		}
		if outcome.Washed {
			item.Action = WashActionWashed
			item.Source = ch
			item.Provider = outcome.Provider
			item.CandidateTitle = outcome.CandidateTitle
			item.Message = firstNonEmpty(outcome.Message, "已提交洗版升级")
			if !dryRun {
				s.recordWashOutcome(ctx, sub.ID, true, outcome.Provider, "")
			}
			return item
		}
		if outcome.WouldWash {
			item.Action = WashActionWouldWash
			item.Source = ch
			item.Provider = outcome.Provider
			item.CandidateTitle = outcome.CandidateTitle
			item.Message = firstNonEmpty(outcome.Message, "预演命中洗版候选")
			return item
		}
		if !outcome.Skipped {
			allSkipped = false
		}
		if msg := strings.TrimSpace(outcome.Message); msg != "" {
			notes = append(notes, msg)
		}
	}

	if firstErr != nil {
		item.Action = WashActionError
		item.Message = strings.Join(notes, "；")
		if !dryRun {
			s.recordWashOutcome(ctx, sub.ID, false, "", item.Message)
		}
		return item
	}
	if allSkipped {
		item.Action = WashActionSkipped
		item.Message = firstNonEmpty(strings.Join(notes, "；"), "未配置可用洗版来源")
		if !dryRun {
			s.recordWashOutcome(ctx, sub.ID, false, "", "")
		}
		return item
	}
	item.Action = WashActionNoMatch
	item.Message = firstNonEmpty(strings.Join(notes, "；"), "未找到高于当前画质的洗版候选")
	if !dryRun {
		s.recordWashOutcome(ctx, sub.ID, false, "", "")
	}
	return item
}

func (s *Service) recordWashOutcome(ctx context.Context, id int64, washed bool, provider, lastErr string) {
	now := s.store.nowText()
	if washed {
		_, _ = s.store.writer.ExecContext(ctx, `
			UPDATE content_subscriptions
			SET last_checked_at = ?, last_matched_at = ?, last_provider = ?, last_error = '',
				match_count = match_count + 1, updated_at = ?
			WHERE id = ?
		`, now, now, strings.TrimSpace(provider), now, id)
		return
	}
	_, _ = s.store.writer.ExecContext(ctx, `
		UPDATE content_subscriptions
		SET last_checked_at = ?, last_error = ?
		WHERE id = ?
	`, now, strings.TrimSpace(lastErr), id)
}

func (s *Service) tryWashCloud(
	ctx context.Context,
	sub ContentSubscription,
	currentHeight int,
	maxPresentHeight int,
	tvInv *SeasonInventory,
	targetQuality string,
	dryRun bool,
	automatic bool,
) (WashChannelOutcome, error) {
	searcher := s.resourceSearcher
	if s.unifiedPipeline != nil {
		searcher = s.unifiedPipeline.Search
	}
	if searcher == nil {
		return WashChannelOutcome{
			Skipped: true,
			Message: "未配置可用网盘搜索源",
		}, nil
	}

	res, err := s.SearchContent(ctx, sub.ID, SearchContentRequest{
		AutoTransfer:      false,
		skipRecordOutcome: true,
	})
	if err != nil {
		return WashChannelOutcome{}, err
	}

	var qualified []*SearchCandidate
	for i := range res.Candidates {
		cand := &res.Candidates[i]
		if !cand.Matched {
			continue
		}
		if cand.Check115Status == "invalid" {
			continue
		}
		evalText := buildCandidateEvalText(*cand)
		if !WashCandidateQualifiesWithMax(evalText, currentHeight, maxPresentHeight, targetQuality) {
			continue
		}
		if sub.MediaType == "tv" && sub.Season > 0 {
			if season, ok := cand.ProviderData["season"].(int); ok && season > 0 && season != sub.Season {
				continue
			}
			cov := resources.ParseEpisodeCoverage(evalText, sub.Season)
			if cov.HasOtherSeasonOnly {
				continue
			}
			if tvInv != nil && resources.WouldDowngradePresentEpisodes(cov, resources.ParseResolutionHeight(evalText), tvInv.Present, tvInv.Heights) {
				continue
			}
		}
		qualified = append(qualified, cand)
	}

	if len(qualified) == 0 {
		return WashChannelOutcome{
			Matched: false,
			Message: "网盘未找到高于当前画质的洗版候选",
		}, nil
	}

	if dryRun {
		chosen := qualified[0]
		return WashChannelOutcome{
			Matched:        true,
			WouldWash:      true,
			Provider:       chosen.Provider,
			CandidateTitle: chosen.Title,
			Message:        fmt.Sprintf("预演命中网盘候选 (%s)", firstNonEmpty(chosen.Provider, "115")),
		}, nil
	}

	transferer := s.resourceTransferer
	if s.unifiedPipeline != nil {
		transferer = s.unifiedPipeline.Transfer
	}
	if transferer == nil {
		return WashChannelOutcome{
			Skipped: true,
			Message: "115 转存能力未配置",
		}, nil
	}

	saveDir := EffectiveSaveDirForMediaType(sub.MediaType, sub.SaveDirOverride)
	sawReserved := false
	var lastNotStartedErr error
	for _, cand := range qualified {
		outcome, tErr := transferer(ctx, TransferRequest{
			Subscription: sub,
			Candidate:    *cand,
			TargetPath:   saveDir,
			DryRun:       false,
			Automatic:    automatic,
		})
		if tErr != nil {
			if strings.Contains(tErr.Error(), "已提交 115") {
				sawReserved = true
				continue
			}
			if errors.Is(tErr, resources.ErrTransferNotStarted) {
				lastNotStartedErr = tErr
				continue
			}
			return WashChannelOutcome{}, tErr
		}
		if outcome != nil && !outcome.Success {
			errMsg := firstNonEmpty(outcome.Error, outcome.Message, "115 洗版转存失败")
			if strings.Contains(errMsg, "已提交 115") {
				sawReserved = true
				continue
			}
			return WashChannelOutcome{}, errors.New(errMsg)
		}
		provider := cand.Provider
		candTitle := cand.Title
		msg := "已提交 115 洗版转存"
		if outcome != nil {
			if outcome.Provider != "" {
				provider = outcome.Provider
			}
			if outcome.Candidate != "" {
				candTitle = outcome.Candidate
			}
			if outcome.Message != "" {
				msg = outcome.Message
			}
		}
		return WashChannelOutcome{
			Matched:        true,
			Washed:         true,
			Provider:       provider,
			CandidateTitle: candTitle,
			Message:        msg,
		}, nil
	}

	if sawReserved {
		return WashChannelOutcome{
			Skipped: true,
			Message: "合格 115 洗版候选已提交，等待媒体库入库核对",
		}, nil
	}
	if lastNotStartedErr != nil {
		return WashChannelOutcome{}, lastNotStartedErr
	}
	return WashChannelOutcome{
		Matched: false,
		Message: "网盘未找到高于当前画质的洗版候选",
	}, nil
}

func (s *Service) tryWashPT(
	ctx context.Context,
	sub ContentSubscription,
	currentHeight int,
	maxPresentHeight int,
	tvInv *SeasonInventory,
	targetQuality string,
	dryRun bool,
) (WashChannelOutcome, error) {
	if s.autoHandlers.WashPTSearch == nil {
		return WashChannelOutcome{
			Skipped: true,
			Message: "未配置可用 PT 站点或下载器",
		}, nil
	}
	return s.autoHandlers.WashPTSearch(ctx, sub, currentHeight, maxPresentHeight, tvInv, targetQuality, dryRun)
}

// ---------------- HTTP Handlers ----------------

func (s *Service) handleGetWashConfig(w http.ResponseWriter, r *http.Request) {
	cfg, err := s.GetWashConfig(r.Context())
	if err != nil {
		writeSubError(w, err)
		return
	}
	writeSubJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data":   cfg,
	})
}

func (s *Service) handleUpdateWashConfig(w http.ResponseWriter, r *http.Request) {
	cfg, err := s.GetWashConfig(r.Context())
	if err != nil {
		writeSubError(w, err)
		return
	}
	if err := decodeJSONBody(r, &cfg); err != nil {
		writeSubError(w, err)
		return
	}
	updated, err := s.UpdateWashConfig(r.Context(), cfg)
	if err != nil {
		writeSubError(w, err)
		return
	}
	writeSubJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"data":    updated,
		"message": "洗版策略设置已保存",
	})
}

func (s *Service) handleRunWash(w http.ResponseWriter, r *http.Request) {
	var req WashRunRequest
	if err := decodeOptionalJSONBody(r, &req); err != nil {
		writeSubError(w, err)
		return
	}
	res, err := s.RunWash(r.Context(), req)
	if err != nil {
		writeSubError(w, err)
		return
	}
	writeSubJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data":   res,
	})
}
