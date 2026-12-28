package subscription

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"mediahub-go/internal/domain/resources"
)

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

// SearchContent executes a multi-source search for subscription id, evaluates & scores
// every candidate with the compiled rule, and ONLY triggers 115 transfer when auto_transfer is explicitly true.
func (s *Service) SearchContent(ctx context.Context, id int64, req SearchContentRequest) (*SearchContentResponse, error) {
	sub, err := s.store.GetContent(ctx, id)
	if err != nil {
		return nil, err
	}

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

	saveDir := EffectiveSaveDirForMediaType(sub.MediaType, sub.SaveDirOverride)
	resp := &SearchContentResponse{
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
		evalTitle := cand.Title
		if cand.Remark != "" && !strings.Contains(strings.ToLower(evalTitle), strings.ToLower(cand.Remark)) {
			evalTitle = evalTitle + " " + cand.Remark
		}
		eval := compiled.Evaluate(RuleTestSample{
			Title:  evalTitle,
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

	// Safety guard: only trigger 115 transfer when caller explicitly passes auto_transfer: true.
	if !req.AutoTransfer {
		return resp, nil
	}

	var chosen *SearchCandidate
	wantSlug := strings.TrimSpace(req.CandidateSlug)
	if wantSlug != "" {
		for i := range candidates {
			if strings.EqualFold(strings.TrimSpace(candidates[i].Slug), wantSlug) {
				chosen = &candidates[i]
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
		for i := range candidates {
			if candidates[i].Matched {
				chosen = &candidates[i]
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

	return SearchCandidate{
		Provider:     str("provider", "matched_provider"),
		Slug:         str("slug", "id", "resource_id"),
		Title:        str("title", "name"),
		Remark:       str("remark", "description"),
		PanType:      str("pan_type", "resource_kind", "website"),
		ShareURL:     str("share_url", "url"),
		Passcode:     str("passcode", "access_code"),
		Magnet:       str("magnet"),
		MagnetID:     str("magnet_id"),
		ShareSize:    shareSize,
		SizeGB:       sizeGB,
		IsUnlocked:   boolVal("is_unlocked"),
		UnlockPoints: intVal("unlock_points"),
		MatchedTags:  []string{},
	}
}
