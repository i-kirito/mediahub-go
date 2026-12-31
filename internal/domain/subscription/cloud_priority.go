package subscription

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"
)

const (
	ptCloudMissCacheTTL         = 30 * time.Minute
	ptCloudMissCacheMaxEntries  = 512
	ptCloudPriorityTimeout      = 45 * time.Second
	cloudTransferReservationTTL = 24 * time.Hour
)

// HasCloudTransferPipeline reports whether a 115 cloud search + transfer pipeline is wired.
func (s *Service) HasCloudTransferPipeline() bool {
	if s == nil {
		return false
	}
	if s.unifiedPipeline != nil && s.unifiedPipeline.Search != nil && s.unifiedPipeline.Transfer != nil {
		return true
	}
	return s.resourceSearcher != nil && s.resourceTransferer != nil
}

// CheckCloudFulfilledOrInFlight checks whether the subscription target already has an active
// 115 transfer reservation or an FBZ fulfilled/in-flight link within TTL.
func (s *Service) CheckCloudFulfilledOrInFlight(ctx context.Context, sub ContentSubscription, season, ep, epEnd int) (bool, string) {
	if s == nil || s.store == nil {
		return false, ""
	}
	now := s.nowFn().UTC()
	if blocked, _, reason, err := s.store.CheckCloudTransferReservation(ctx, sub, season, ep, epEnd, now); err == nil && blocked {
		return true, reason
	}
	if blocked, reason, err := s.store.CheckFBZFulfilledInFlight(ctx, sub, now); err == nil && blocked {
		return true, reason
	}
	return false, ""
}

func formatPTCloudMissKey(subID int64, effSeason, ep, epEnd int) string {
	return fmt.Sprintf("%d:%d:%d-%d", subID, effSeason, ep, epEnd)
}

func (s *Service) isPTCloudMissCached(key string, now time.Time) bool {
	s.ptCloudMissMu.Lock()
	defer s.ptCloudMissMu.Unlock()
	if len(s.ptCloudMissCache) == 0 {
		return false
	}
	exp, ok := s.ptCloudMissCache[key]
	if !ok {
		return false
	}
	if !exp.After(now) {
		delete(s.ptCloudMissCache, key)
		return false
	}
	return true
}

func (s *Service) putPTCloudMiss(key string, now time.Time) {
	s.ptCloudMissMu.Lock()
	defer s.ptCloudMissMu.Unlock()
	if s.ptCloudMissCache == nil {
		s.ptCloudMissCache = make(map[string]time.Time, 32)
	}
	for k, exp := range s.ptCloudMissCache {
		if !exp.After(now) {
			delete(s.ptCloudMissCache, k)
		}
	}
	if _, exists := s.ptCloudMissCache[key]; !exists && len(s.ptCloudMissCache) >= ptCloudMissCacheMaxEntries {
		var oldestKey string
		var oldestExp time.Time
		first := true
		for k, exp := range s.ptCloudMissCache {
			if first || exp.Before(oldestExp) {
				oldestKey = k
				oldestExp = exp
				first = false
			}
		}
		if !first {
			delete(s.ptCloudMissCache, oldestKey)
		}
	}
	s.ptCloudMissCache[key] = now.Add(ptCloudMissCacheTTL)
}

func (s *Service) clearPTCloudMiss(key string) {
	s.ptCloudMissMu.Lock()
	defer s.ptCloudMissMu.Unlock()
	if len(s.ptCloudMissCache) == 0 {
		return
	}
	delete(s.ptCloudMissCache, key)
}

// TryCloudPriorityForPT attempts to fulfill a PT-matched subscription via the cloud (HDHive/115)
// pipeline first, falling back to PT only when cloud transfer has no match or fails pre-submission.
func (s *Service) TryCloudPriorityForPT(
	ctx context.Context,
	sub ContentSubscription,
	season, ep, epEnd int,
) (handled bool, provider string, reason string) {
	if !s.HasCloudTransferPipeline() || s.store == nil {
		return false, "", ""
	}

	effSeason := 0
	normEp := 0
	normEpEnd := 0
	if normalizeMediaType(sub.MediaType) == "tv" {
		effSeason = season
		if effSeason <= 0 {
			effSeason = sub.Season
		}
		if effSeason <= 0 {
			effSeason = 1
		}
		if ep > 0 {
			normEp = ep
			if epEnd > ep {
				normEpEnd = epEnd
			}
		}
	}

	// 1. Re-verify in-flight cloud reservation / FBZ fulfilled guard.
	if blocked, r := s.CheckCloudFulfilledOrInFlight(ctx, sub, effSeason, normEp, normEpEnd); blocked {
		return true, "", r
	}

	now := s.nowFn().UTC()
	missKey := formatPTCloudMissKey(sub.ID, effSeason, normEp, normEpEnd)

	// 2. Bounded in-memory negative cache (30m TTL) avoids hammering cloud sources across PT sites.
	if s.isPTCloudMissCached(missKey, now) {
		return false, "", ""
	}

	// 3. Respect recent unsuccessful check for movies and full-season TV checks;
	// for specific TV episodes (normEp > 0), rely on per-episode missKey so E01 miss never skips E02.
	if normalizeMediaType(sub.MediaType) != "tv" || normEp == 0 {
		if checkedAt, ok := parseTimestampUTC(sub.LastCheckedAt); ok && now.Sub(checkedAt) < ptCloudMissCacheTTL {
			matchedAt, hasMatched := parseTimestampUTC(sub.LastMatchedAt)
			if !hasMatched || matchedAt.Before(checkedAt) {
				return false, "", ""
			}
		}
	}

	cloudCtx, cancel := context.WithTimeout(ctx, ptCloudPriorityTimeout)
	defer cancel()

	// 4. Optional library inspection to avoid redundant transfer and include newly released TV episodes.
	var invPtr *libraryInspection
	canInspect := (normalizeMediaType(sub.MediaType) == "movie" && s.autoHandlers.MovieInLibrary != nil) ||
		(normalizeMediaType(sub.MediaType) == "tv" && s.autoHandlers.SeasonInventory != nil)
	if canInspect {
		inv, invErr := s.inspectSubscription(cloudCtx, sub)
		if invErr == nil {
			if inv.complete {
				_ = s.completeSubscription(cloudCtx, sub.ID)
				return true, "", "媒体库已收录，跳过 PT"
			}
			if normalizeMediaType(sub.MediaType) == "tv" && normEp > 0 {
				endEp := normEp
				if normEpEnd > normEp {
					endEp = normEpEnd
				}
				allPresent := true
				for e := normEp; e <= endEp; e++ {
					if !slices.Contains(inv.episodes, e) {
						allPresent = false
						if !slices.Contains(inv.missing, e) {
							inv.missing = append(inv.missing, e)
						}
					}
				}
				if allPresent {
					return true, "", "媒体库已存在对应集数，跳过 PT"
				}
				slices.Sort(inv.missing)
				inv.missing = slices.Compact(inv.missing)
			}
			invPtr = &inv
		} else if s.logger != nil {
			s.logger.Warn("PT 网盘优先模式入库核对失败，将继续尝试网盘检索", "subscription_id", sub.ID, "error", invErr)
		}
	}

	// 5. Execute cloud search + 115 auto transfer.
	res, searchErr := s.SearchContent(cloudCtx, sub.ID, SearchContentRequest{
		AutoTransfer:      true,
		inspection:        invPtr,
		skipRecordOutcome: true,
	})
	if searchErr == nil && res != nil && res.Transfer != nil {
		if res.Transfer.Success && !res.Transfer.DryRun {
			s.clearPTCloudMiss(missKey)
			writeCtx, wCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			nowText := s.nowFn().UTC().Format(time.RFC3339Nano)
			_, _ = s.store.writer.ExecContext(writeCtx, `
				UPDATE content_subscriptions
				SET last_checked_at = ?, last_matched_at = ?, last_provider = ?,
				    match_count = match_count + 1, last_error = '', updated_at = ?
				WHERE id = ?
			`, nowText, nowText, strings.TrimSpace(res.Transfer.Provider), nowText, sub.ID)
			wCancel()
			prov := strings.TrimSpace(res.Transfer.Provider)
			if prov == "" {
				return true, "", "网盘优先已转存，跳过 PT 重复下载"
			}
			return true, prov, fmt.Sprintf("网盘优先已转存 (%s)，跳过 PT 重复下载", prov)
		}
		if strings.Contains(res.Transfer.Error, "已提交 115") || strings.Contains(res.Transfer.Error, "等待入库") {
			return true, strings.TrimSpace(res.Transfer.Provider), "网盘已提交 115 等待入库，跳过 PT 重复下载"
		}
	}

	// 6. Miss or pre-submission error: populate 30m negative cache and allow PT fallback.
	s.putPTCloudMiss(missKey, s.nowFn().UTC())
	writeCtx, wCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	_, _ = s.store.writer.ExecContext(writeCtx, `
		UPDATE content_subscriptions
		SET last_checked_at = ?
		WHERE id = ?
	`, s.nowFn().UTC().Format(time.RFC3339Nano), sub.ID)
	wCancel()
	return false, "", ""
}
