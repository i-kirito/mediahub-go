package subscription

import (
	"context"
	"fmt"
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
	Subscription ContentSubscription
	Candidate    SearchCandidate
	TargetPath   string
	DryRun       bool
}

// ResourceTransferFunc invokes MediaHub's existing 115 transfer/offline pipeline.
type ResourceTransferFunc func(ctx context.Context, req TransferRequest) (*TransferOutcome, error)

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
// (TTL 15m, max 128 subscriptions) to avoid redundant 4-source re-searches and match_count inflation.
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
	if req.AutoTransfer && wantSlug != "" {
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

		if s.resourceSearcher == nil {
			_ = s.store.RecordSearchOutcome(ctx, sub.ID, 0, "未配置可用搜索源")
			resp.ProviderReasons["router"] = "no_searcher_configured"
			return resp, nil
		}

		q := resources.Query{
			AllowPack: true,
			Providers: req.Providers,
			Title:     sub.Title,
			MediaType: sub.MediaType,
			TMDBID:    int(sub.TMDBID),
			Season:    sub.Season,
			Limit:     limit,
		}
		searchRes := s.resourceSearcher(ctx, q)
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
			if cand.Matched {
				matchedCount++
			}
			candidates = append(candidates, cand)
		}

		sort.SliceStable(candidates, func(i, j int) bool {
			if candidates[i].Matched != candidates[j].Matched {
				return candidates[i].Matched
			}
			if candidates[i].Score != candidates[j].Score {
				return candidates[i].Score > candidates[j].Score
			}
			return candidates[i].Title < candidates[j].Title
		})

		resp.TotalCandidates = len(candidates)
		resp.MatchedCount = matchedCount
		resp.Candidates = candidates

		_ = s.store.RecordSearchOutcome(ctx, sub.ID, matchedCount, "")
		s.putCachedSearch(sub.ID, *resp)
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

	if s.resourceTransferer == nil {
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

	outcome, tErr := s.resourceTransferer(ctx, TransferRequest{
		Subscription: *sub,
		Candidate:    *chosen,
		TargetPath:   saveDir,
		DryRun:       req.DryRun,
	})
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
		ShareSize:        shareSize,
		SizeGB:           sizeGB,
		IsUnlocked:       boolVal("is_unlocked"),
		UnlockPoints:     intVal("unlock_points"),
		MatchedTags:      []string{},
	}
}
