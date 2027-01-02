package subscription

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"mediahub-go/internal/domain/resources"
)

const (
	searchCacheMaxEntries = 128
	searchCacheTTL        = 15 * time.Minute
)

type searchCacheEntry struct {
	resp      SearchContentResponse
	storedAt  time.Time
	expiresAt time.Time
}

// ResourceSearchFunc queries available MediaHub search providers (HDHive/Aiying/HHKan/TG).
type ResourceSearchFunc func(ctx context.Context, q resources.Query) resources.Result

// TransferRequest carries a chosen search candidate to existing 115 transfer/offline capabilities.
type TransferRequest struct {
	GapSeriesID     string
	Subscription    ContentSubscription
	Candidate       SearchCandidate
	TargetPath      string
	DryRun          bool
	Automatic       bool
	ProviderConsole bool
}

// CandidateFromResource normalizes rows from the shared resource pipeline.
func CandidateFromResource(row map[string]any) SearchCandidate {
	return normalizeSearchCandidate(row)
}

// ResourceTransferFunc invokes MediaHub's existing 115 transfer/offline pipeline.
type ResourceTransferFunc func(ctx context.Context, req TransferRequest) (*TransferOutcome, error)

type UnifiedResourcePipeline struct {
	Search   ResourceSearchFunc
	Transfer ResourceTransferFunc
}

// AttachUnifiedResourcePipeline is called at startup before serving or scheduling searches.
func (s *Service) AttachUnifiedResourcePipeline(p UnifiedResourcePipeline) {
	s.unifiedPipeline = &p
}

func (s *Service) getCachedSearch(subID int64) (*SearchContentResponse, bool) {
	now := s.nowFn()
	s.searchCacheMu.Lock()
	defer s.searchCacheMu.Unlock()
	if s.searchCache == nil {
		return nil, false
	}
	entry, ok := s.searchCache[subID]
	if !ok {
		return nil, false
	}
	if now.After(entry.expiresAt) {
		delete(s.searchCache, subID)
		return nil, false
	}
	cp := cloneSearchResponse(entry.resp)
	return &cp, true
}

func (s *Service) putCachedSearch(subID int64, resp SearchContentResponse) {
	now := s.nowFn()
	cp := cloneSearchResponse(resp)
	cp.Transfer = nil
	cp.AutoTransfer = false

	s.searchCacheMu.Lock()
	defer s.searchCacheMu.Unlock()
	if s.searchCache == nil {
		s.searchCache = make(map[int64]searchCacheEntry, 16)
	}
	// Evict expired entries first.
	for k, v := range s.searchCache {
		if now.After(v.expiresAt) {
			delete(s.searchCache, k)
		}
	}
	// Enforce bounded capacity (128) by evicting oldest entry if needed.
	if _, exists := s.searchCache[subID]; !exists && len(s.searchCache) >= searchCacheMaxEntries {
		var oldestID int64
		var oldestAt time.Time
		first := true
		for k, v := range s.searchCache {
			if first || v.storedAt.Before(oldestAt) {
				oldestID = k
				oldestAt = v.storedAt
				first = false
			}
		}
		if !first {
			delete(s.searchCache, oldestID)
		}
	}
	s.searchCache[subID] = searchCacheEntry{
		resp:      cp,
		storedAt:  now,
		expiresAt: now.Add(searchCacheTTL),
	}
}

func cloneSearchResponse(in SearchContentResponse) SearchContentResponse {
	out := in
	out.AttemptedProviders = append([]string(nil), in.AttemptedProviders...)
	if in.ProviderReasons != nil {
		out.ProviderReasons = make(map[string]string, len(in.ProviderReasons))
		for k, v := range in.ProviderReasons {
			out.ProviderReasons[k] = v
		}
	}
	if in.Candidates != nil {
		out.Candidates = make([]SearchCandidate, len(in.Candidates))
		for i, c := range in.Candidates {
			c.MatchedTags = append([]string(nil), c.MatchedTags...)
			c.VideoResolution = append([]string(nil), c.VideoResolution...)
			c.Source = append([]string(nil), c.Source...)
			c.VideoCodec = append([]string(nil), c.VideoCodec...)
			c.SubtitleLanguage = append([]string(nil), c.SubtitleLanguage...)
			out.Candidates[i] = c
		}
	}
	return out
}

// SearchContent executes a multi-source search for subscription id, evaluates & scores
// every candidate with the compiled rule, and ONLY triggers 115 transfer when auto_transfer is explicitly true.
// When auto_transfer=true with a non-empty candidate_slug, it reuses the recent search cache
// (TTL 15m, max 128 subscriptions) to avoid redundant searches and match_count inflation.
func (s *Service) SearchContent(ctx context.Context, id int64, req SearchContentRequest) (*SearchContentResponse, error) {
	sub, err := s.store.GetContent(ctx, id)
	if err != nil {
		return nil, err
	}

	saveDir := EffectiveSaveDirForMediaType(sub.MediaType, sub.SaveDirOverride)
	wantSlug := strings.TrimSpace(req.CandidateSlug)

	var resp *SearchContentResponse
	var chosen *SearchCandidate

	// Fast path: manual transfer of a previously searched candidate hits in-memory cache
	// without re-querying providers or double-counting RecordSearchOutcome.
	if req.inspection == nil && req.AutoTransfer && wantSlug != "" {
		if cached, ok := s.getCachedSearch(sub.ID); ok {
			for i := range cached.Candidates {
				if strings.EqualFold(strings.TrimSpace(cached.Candidates[i].Slug), wantSlug) {
					cached.SaveDir = saveDir
					cached.AutoTransfer = true
					resp = cached
					chosen = &cached.Candidates[i]
					break
				}
			}
		}
	}

	if resp == nil {
		compiled, err := s.CompileEffectiveRuleForSubscription(ctx, *sub)
		if err != nil {
			return nil, err
		}

		limit := req.Limit
		if limit <= 0 {
			limit = 30
		}
		if limit > 100 {
			limit = 100
		}

		resp = &SearchContentResponse{
			SubscriptionID:     sub.ID,
			Title:              sub.Title,
			MediaType:          sub.MediaType,
			SaveDir:            saveDir,
			AutoTransfer:       req.AutoTransfer,
			AttemptedProviders: []string{},
			ProviderReasons:    map[string]string{},
			Candidates:         []SearchCandidate{},
		}

		searcher := s.resourceSearcher
		if s.unifiedPipeline != nil {
			searcher = s.unifiedPipeline.Search
		}
		if searcher == nil {
			if !req.skipRecordOutcome {
				_ = s.store.RecordSearchOutcome(ctx, sub.ID, 0, "未配置可用搜索源")
			}
			resp.ProviderReasons["router"] = "no_searcher_configured"
			return resp, nil
		}

		q := resources.Query{
			AllowPack:     true,
			Automatic:     req.inspection != nil,
			Providers:     req.Providers,
			Title:         sub.Title,
			OriginalTitle: sub.OriginalTitle,
			MediaType:     sub.MediaType,
			TMDBID:        int(sub.TMDBID),
			Year:          sub.Year,
			Season:        sub.Season,
			Limit:         limit,
		}
		if req.inspection != nil {
			q.Episodes = req.inspection.missing
			q.AllowPack = req.inspection.ended
		}
		searchRes := searcher(ctx, q)
		resp.AttemptedProviders = append([]string(nil), searchRes.AttemptedProviders...)
		for k, v := range searchRes.Reasons {
			resp.ProviderReasons[k] = string(v)
		}

		candidates := make([]SearchCandidate, 0, len(searchRes.Items))
		matchedCount := 0
		for _, raw := range searchRes.Items {
			cand := normalizeSearchCandidate(raw)
			eval := compiled.Evaluate(RuleTestSample{
				Title:  buildCandidateEvalText(cand),
				SizeGB: cand.SizeGB,
			})
			cand.Matched = eval.Matched
			cand.MatchedTags = eval.MatchedTags
			cand.RejectReason = eval.RejectReason
			cand.Score = eval.Score
			if s.unifiedPipeline != nil {
				evaluateUnifiedCandidate(*sub, req, &cand, s.nowFn())
			}
			if cand.Matched {
				strFrom := func(m map[string]any, key string) string {
					if m == nil {
						return ""
					}
					if v, ok := m[key].(string); ok {
						return strings.TrimSpace(v)
					}
					return ""
				}
				recDec := s.Assistant().ReviewCandidate(ctx, *sub, RecognitionCandidate{
					Channel:      "cloud",
					Provider:     cand.Provider,
					Title:        cand.Title,
					Subtitle:     cand.Remark,
					Filename:     strFrom(cand.ProviderData, "filename"),
					Remark:       cand.Remark,
					CardTitle:    firstNonEmpty(strFrom(cand.ProviderData, "card_title"), strFrom(cand.UnlockMeta, "card_title")),
					CardType:     firstNonEmpty(strFrom(cand.ProviderData, "card_type"), strFrom(cand.UnlockMeta, "card_type")),
					CardYear:     firstNonEmpty(strFrom(cand.ProviderData, "card_year"), strFrom(cand.UnlockMeta, "card_year")),
					CardEpisodes: firstNonEmpty(strFrom(cand.ProviderData, "card_episodes"), strFrom(cand.UnlockMeta, "card_episodes")),
					Year:         strFrom(cand.ProviderData, "year"),
					InfoHash:     strFrom(cand.ProviderData, "info_hash"),
					GUID:         cand.Slug,
				})
				if !recDec.Allowed {
					cand.Matched = false
					cand.RejectReason = recDec.ReasonDetail
				}
			}
			if cand.Matched {
				matchedCount++
			}
			candidates = append(candidates, cand)
		}

		sort.SliceStable(candidates, func(i, j int) bool {
			if candidates[i].Matched != candidates[j].Matched {
				return candidates[i].Matched
			}
			if req.inspection != nil && candidates[i].Provider != candidates[j].Provider {
				return slices.Index(resp.AttemptedProviders, candidates[i].Provider) < slices.Index(resp.AttemptedProviders, candidates[j].Provider)
			}
			if candidates[i].Score != candidates[j].Score {
				return candidates[i].Score > candidates[j].Score
			}
			return candidates[i].Title < candidates[j].Title
		})

		resp.TotalCandidates = len(candidates)
		resp.MatchedCount = matchedCount
		resp.Candidates = candidates

		if req.inspection == nil && !req.skipRecordOutcome {
			lastErr := ""
			if matchedCount == 0 && s.unifiedPipeline != nil {
				lastErr = searchAttemptSummary(resp)
			}
			_ = s.store.RecordSearchOutcome(ctx, sub.ID, matchedCount, lastErr)
			s.putCachedSearch(sub.ID, *resp)
		}
	}

	// Safety guard: only trigger 115 transfer when caller explicitly passes auto_transfer: true.
	if !req.AutoTransfer {
		return resp, nil
	}

	if chosen == nil {
		if wantSlug != "" {
			for i := range resp.Candidates {
				if strings.EqualFold(strings.TrimSpace(resp.Candidates[i].Slug), wantSlug) {
					chosen = &resp.Candidates[i]
					break
				}
			}
			if chosen == nil {
				resp.Transfer = &TransferOutcome{
					Triggered:  false,
					Success:    false,
					TargetPath: saveDir,
					Error:      fmt.Sprintf("未找到指定候选资源 (%s)", wantSlug),
				}
				return resp, nil
			}
		} else {
			for i := range resp.Candidates {
				if resp.Candidates[i].Matched {
					chosen = &resp.Candidates[i]
					break
				}
			}
			if chosen == nil {
				resp.Transfer = &TransferOutcome{
					Triggered:  false,
					Success:    false,
					TargetPath: saveDir,
					Message:    "没有命中规则的候选资源，未触发 115 转存",
				}
				return resp, nil
			}
		}
	}

	transferer := s.resourceTransferer
	if s.unifiedPipeline != nil {
		transferer = s.unifiedPipeline.Transfer
		if !chosen.Matched {
			resp.Transfer = &TransferOutcome{Provider: chosen.Provider, Candidate: chosen.Title, Error: chosen.RejectReason}
			return resp, nil
		}
	}
	if transferer == nil {
		resp.Transfer = &TransferOutcome{
			Triggered:  true,
			Success:    false,
			Provider:   chosen.Provider,
			Candidate:  chosen.Title,
			TargetPath: saveDir,
			Error:      "115 转存能力未配置",
		}
		return resp, nil
	}

	transferReq := TransferRequest{
		Subscription: *sub,
		Candidate:    *chosen,
		TargetPath:   saveDir,
		DryRun:       req.DryRun,
		Automatic:    req.inspection != nil,
	}
	if req.inspection != nil {
		live, err := s.store.GetContent(ctx, id)
		if err != nil {
			return nil, err
		}
		if !live.Enabled || live.Status != StatusActive || live.TMDBID != sub.TMDBID ||
			live.Season != sub.Season || live.MediaType != sub.MediaType || live.UpdatedAt != sub.UpdatedAt {
			return resp, nil
		}
	}
	outcome, tErr := transferer(ctx, transferReq)
	// Only a definite pre-submission failure allows fallback. An unknown
	// receipt or an existing reservation may already be waiting for the library.
	if req.inspection != nil {
		for i := 1; i < len(resp.Candidates) && errors.Is(tErr, resources.ErrTransferNotStarted); i++ {
			resp.ProviderReasons[chosen.Provider] = "无法提交 115"
			if !resp.Candidates[i].Matched || ctx.Err() != nil {
				break
			}
			chosen = &resp.Candidates[i]
			transferReq.Candidate = *chosen
			outcome, tErr = transferer(ctx, transferReq)
		}
	}
	if tErr != nil {
		resp.Transfer = &TransferOutcome{
			Triggered:  true,
			Success:    false,
			DryRun:     req.DryRun,
			Provider:   chosen.Provider,
			Candidate:  chosen.Title,
			TargetPath: saveDir,
			Error:      tErr.Error(),
		}
		return resp, nil
	}
	if outcome == nil {
		outcome = &TransferOutcome{
			Triggered:  true,
			Success:    true,
			DryRun:     req.DryRun,
			Provider:   chosen.Provider,
			Candidate:  chosen.Title,
			TargetPath: saveDir,
		}
	}
	if outcome.TargetPath == "" {
		outcome.TargetPath = saveDir
	}
	if outcome.Provider == "" {
		outcome.Provider = chosen.Provider
	}
	if outcome.Candidate == "" {
		outcome.Candidate = chosen.Title
	}
	resp.Transfer = outcome
	if outcome.Success && !outcome.DryRun && s.store != nil {
		resSeason := 0
		var resEpisodes []int
		fullSeason := true
		if sub.MediaType == "tv" {
			resSeason = sub.Season
			if len(chosen.Episodes) > 0 {
				resEpisodes = append([]int(nil), chosen.Episodes...)
				fullSeason = false
			}
		}
		recCtx, recCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		recErr := s.store.RecordCloudTransfer(recCtx, *sub, resSeason, resEpisodes, fullSeason, outcome.Provider, outcome.Candidate, cloudTransferReservationTTL)
		recCancel()
		if recErr != nil && s.logger != nil {
			s.logger.Warn("记录 115 在途转存预留失败", "subscription_id", sub.ID, "provider", outcome.Provider, "error", recErr)
		}
	}
	return resp, nil
}

func buildCandidateEvalText(c SearchCandidate) string {
	parts := make([]string, 0, 8)
	appendPart := func(text string) {
		text = strings.TrimSpace(text)
		if text == "" {
			return
		}
		lowerCur := strings.ToLower(strings.Join(parts, " "))
		if strings.Contains(lowerCur, strings.ToLower(text)) {
			return
		}
		parts = append(parts, text)
	}
	appendPart(c.Title)
	appendPart(c.Remark)
	appendPart(c.Description)
	for _, list := range [][]string{c.VideoResolution, c.Source, c.VideoCodec, c.SubtitleLanguage} {
		for _, tok := range list {
			appendPart(tok)
		}
	}
	return strings.Join(parts, " ")
}

func mapVal(value any) map[string]any {
	result, _ := value.(map[string]any)
	return result
}

func evaluateUnifiedCandidate(sub ContentSubscription, req SearchContentRequest, cand *SearchCandidate, now time.Time) {
	if !cand.Matched {
		return
	}
	reject := func(reason string) {
		cand.Matched = false
		cand.RejectReason = reason
	}
	if cand.Check115Status == "invalid" {
		reject("115 分享已失效")
		return
	}
	if cand.Slug == "" {
		reject("候选缺少资源标识")
		return
	}
	if req.inspection != nil && cand.Check115Status != "" && cand.Check115Status != "valid" {
		reject("115 分享暂未确认有效")
		return
	}

	strFrom := func(m map[string]any, key string) string {
		if m == nil {
			return ""
		}
		if s, ok := m[key].(string); ok {
			return strings.TrimSpace(s)
		}
		return ""
	}
	isMovie := strings.EqualFold(strings.TrimSpace(sub.MediaType), "movie")
	isHHKan := strings.EqualFold(strings.TrimSpace(cand.Provider), resources.HHKan)
	filename := strFrom(cand.ProviderData, "filename")
	cardTitle := strFrom(cand.ProviderData, "card_title")
	if cardTitle == "" {
		cardTitle = strFrom(cand.UnlockMeta, "card_title")
	}
	cardType := strFrom(cand.ProviderData, "card_type")
	if cardType == "" {
		cardType = strFrom(cand.UnlockMeta, "card_type")
	}
	cardYear := strFrom(cand.ProviderData, "card_year")
	if cardYear == "" {
		cardYear = strFrom(cand.UnlockMeta, "card_year")
	}
	cardEpisodes := strFrom(cand.ProviderData, "card_episodes")
	if cardEpisodes == "" {
		cardEpisodes = strFrom(cand.UnlockMeta, "card_episodes")
	}
	candYear := strFrom(cand.ProviderData, "year")

	if now.IsZero() {
		now = time.Now()
	}
	if isMovie && sub.Year > now.Year() && (req.inspection != nil || isHHKan) {
		reject(fmt.Sprintf("未上映未来年份电影 (%d)，禁止自动匹配", sub.Year))
		return
	}

	// Short-drama policy across all providers: block ONLY short dramas without TMDB (and all short dramas for movies).
	if resources.HasShortDramaSignal(cand.Title, filename, cand.Remark, cand.Description, cardTitle, cardType) {
		if isMovie {
			reject("电影订阅禁止匹配短剧资源")
			return
		}
		if sub.TMDBID <= 0 {
			reject("无 TMDB 条目禁止匹配短剧")
			return
		}
	}

	// Strict movie-vs-TV guard across all providers.
	if isMovie && (resources.HasTVEpisodicSignal(cand.Title) || resources.HasTVEpisodicSignal(filename)) {
		reject("电影订阅禁止匹配剧集/分集/全集资源")
		return
	}

	// Defense-in-depth strict identity/year/sequel/type validation for hhkan.
	if isHHKan {
		res := resources.ValidateHHKanCandidate(
			resources.HHKanMatchTarget{
				Title:         sub.Title,
				OriginalTitle: sub.OriginalTitle,
				MediaType:     sub.MediaType,
				TMDBID:        sub.TMDBID,
				Year:          sub.Year,
				Season:        sub.Season,
				Now:           now,
			},
			resources.HHKanMatchCandidate{
				CardTitle:    cardTitle,
				CardType:     cardType,
				CardYear:     cardYear,
				CardEpisodes: cardEpisodes,
				Title:        cand.Title,
				Filename:     filename,
				Remark:       cand.Remark,
				Year:         candYear,
			},
		)
		if !res.Matched {
			reject(res.Reason)
			return
		}
	}

	if sub.MediaType != "tv" || sub.Season <= 0 {
		return
	}
	text := buildCandidateEvalText(*cand)
	coverage := resources.ParseEpisodeCoverage(text, sub.Season)
	if season, ok := cand.ProviderData["season"].(int); ok && season > 0 && season != sub.Season {
		reject("候选季号与订阅不符")
		return
	}
	if len(coverage.Episodes) == 0 {
		coverage.Episodes, _ = cand.ProviderData["episode_numbers"].([]int)
	}
	if coverage.HasOtherSeasonOnly {
		reject("候选季号与订阅不符")
		return
	}
	if req.inspection == nil {
		cand.Episodes = coverage.Episodes
		return
	}
	inv := req.inspection
	episodes, ok := coverage.EvaluateFollowCoverage(inv.missing, len(inv.episodes), inv.ended)
	if !ok {
		reject("候选未明确覆盖已播缺集")
		return
	}
	if resources.WouldDowngradePresentEpisodes(coverage, resources.ParseResolutionHeight(text), inv.episodes, inv.heights) {
		reject("候选会降低已入库集数画质")
		return
	}
	if (cand.Magnet != "" || cand.MagnetID != "" || cand.PanType == "ed2k" || cand.ProviderData["resource_kind"] == "ed2k") &&
		(len(coverage.Episodes) > len(episodes) || len(coverage.Episodes) == 0 && len(inv.episodes) > 0) {
		reject("离线资源包含无需补齐的集数")
		return
	}
	cand.Episodes = episodes
}

func normalizeSearchCandidate(raw map[string]any) SearchCandidate {
	str := func(keys ...string) string {
		for _, k := range keys {
			if v, ok := raw[k]; ok && v != nil {
				if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
					return strings.TrimSpace(s)
				}
			}
		}
		return ""
	}
	strList := func(keys ...string) []string {
		var out []string
		for _, k := range keys {
			v, ok := raw[k]
			if !ok || v == nil {
				continue
			}
			switch typed := v.(type) {
			case string:
				if s := strings.TrimSpace(typed); s != "" {
					out = append(out, s)
				}
			case []string:
				for _, s := range typed {
					if t := strings.TrimSpace(s); t != "" {
						out = append(out, t)
					}
				}
			case []any:
				for _, entry := range typed {
					if s, ok := entry.(string); ok && strings.TrimSpace(s) != "" {
						out = append(out, strings.TrimSpace(s))
					}
				}
			}
		}
		return cleanTokens(out)
	}
	boolVal := func(key string) bool {
		if v, ok := raw[key].(bool); ok {
			return v
		}
		return false
	}
	intVal := func(key string) int {
		switch v := raw[key].(type) {
		case int:
			return v
		case int64:
			return int(v)
		case float64:
			return int(v)
		default:
			return 0
		}
	}

	shareSize := str("share_size", "size")
	sizeGB := ParseSizeToGB(shareSize)
	if sizeGB <= 0 {
		if f, ok := raw["size_gb"].(float64); ok && f > 0 {
			sizeGB = f
		}
	}

	remark := str("remark")
	description := str("description")
	if remark == "" && description != "" {
		remark = description
		description = ""
	}

	return SearchCandidate{
		Provider:         str("provider", "matched_provider"),
		Slug:             str("slug", "id", "resource_id"),
		Title:            str("title", "name"),
		Remark:           remark,
		Description:      description,
		VideoResolution:  strList("video_resolution"),
		Source:           strList("source"),
		VideoCodec:       strList("video_codec"),
		SubtitleLanguage: strList("subtitle_language"),
		PanType:          str("pan_type", "resource_kind", "website"),
		ShareURL:         str("share_url", "url"),
		Passcode:         str("passcode", "access_code"),
		Magnet:           str("magnet"),
		MagnetID:         str("magnet_id"),
		Check115Status:   str("check_115_status"),
		Check115Message:  str("check_115_message"),
		Locked:           boolVal("locked"),
		UnlockMeta:       mapVal(raw["unlock_meta"]),
		ProviderData:     raw,
		ShareSize:        shareSize,
		SizeGB:           sizeGB,
		IsUnlocked:       boolVal("is_unlocked"),
		UnlockPoints:     intVal("unlock_points"),
		MatchedTags:      []string{},
	}
}
