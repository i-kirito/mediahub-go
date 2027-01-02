package plugins

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"mediahub-go/internal/domain/resources"
	"mediahub-go/internal/domain/subscription"
	"mediahub-go/internal/gateway/cloud115"
)

const (
	hhkanGapProbeLimit  = 8
	hhkanGapHTTPTimeout = 25 * time.Second
)

// HHKanGapSource uses only stable vod and magnet IDs, since the interactive plugin
// shares its index-based result cache with other callers.
func (s *Service) HHKanGapSource(ctx context.Context) (resources.HHKanGapSearch, error) {
	cfg := s.hhkanConfig(ctx)
	if hhkanOfflineDryRun(cfg) || s.IsCloud115DryRun(ctx) {
		return nil, nil
	}
	enabled, err := s.HHKanEnabled(ctx)
	if errors.Is(err, ErrPluginDisabled) {
		return nil, nil
	}
	if err != nil || !enabled {
		return nil, err
	}
	if cid, _ := s.hhkanGapTarget(ctx, cfg); cid == "" {
		return nil, nil
	}
	return s.searchHHKanGap, nil
}

func (s *Service) searchHHKanGap(ctx context.Context, q resources.HHKanGapQuery) (resources.HHKanGapCatalog, error) {
	cfg := s.hhkanConfig(ctx)
	if hhkanOfflineDryRun(cfg) {
		return resources.HHKanGapCatalog{}, nil
	}
	probeMax := max(1, min(hhkanGapProbeLimit, hhkanConfigInt(cfg, "probe_max", 5)))
	catalog := resources.HHKanGapCatalog{ProbeMax: probeMax, AllowPack: hhkanConfigBool(cfg["allow_whole_season"], false), Searched: true}
	res, err := s.HHKanSearch(ctx, q.Title, hhkanSearchLimit(cfg))
	if err != nil {
		return catalog, err
	}
	items, _ := res["items"].([]HHKanSearchItem)
	type candidate struct {
		item HHKanSearchItem
		card resources.HHKanGapCard
	}
	candidates := make([]candidate, 0, len(items))
	matchTarget := resources.HHKanMatchTarget{
		Title:         q.Title,
		OriginalTitle: q.OriginalTitle,
		MediaType:     "tv",
		Year:          q.Year,
		TMDBID:        int64(q.TMDBID),
		Season:        q.Season,
	}
	for _, item := range items {
		if item.VodID == "" {
			continue
		}
		card, match := q.MatchCard(resources.HHKanCardMetadata{
			Title: item.Title, Type: item.Type, SourceType: item.sourceType, Year: item.Year, Episodes: item.Episodes, Texts: item.Texts,
		})
		switch match {
		case resources.HHKanCardMatched:
			ok, titleMatched, reason := resources.ValidateHHKanCard(matchTarget, resources.HHKanMatchCandidate{
				CardTitle:      item.Title,
				CardType:       item.Type,
				CardSourceType: item.sourceType,
				CardYear:       item.Year,
				CardEpisodes:   item.Episodes,
				CardTexts:      item.Texts,
			})
			if !ok {
				switch {
				case !titleMatched:
					catalog.Cards.SkippedTitle++
				case strings.Contains(reason, "季"):
					catalog.Cards.SkippedSeason++
				case strings.Contains(reason, "年"):
					catalog.Cards.SkippedYear++
				case strings.Contains(reason, "类型") || strings.Contains(reason, "短剧") || strings.Contains(reason, "电影"):
					catalog.Cards.SkippedType++
				default:
					catalog.Cards.SkippedTitle++
				}
				continue
			}
			candidates = append(candidates, candidate{item, card})
			catalog.Cards.Matched++
		case resources.HHKanCardSkippedType:
			catalog.Cards.SkippedType++
		case resources.HHKanCardSkippedTitle:
			catalog.Cards.SkippedTitle++
		case resources.HHKanCardSkippedSeason:
			catalog.Cards.SkippedSeason++
		case resources.HHKanCardSkippedYear:
			catalog.Cards.SkippedYear++
		}
	}
	slices.SortStableFunc(candidates, func(a, b candidate) int { return b.card.Season - a.card.Season })
	seenVod := map[string]bool{}
	var probeErr error
	for _, candidate := range candidates {
		item := candidate.item
		if seenVod[item.VodID] {
			continue
		}
		if len(seenVod) >= probeMax {
			break
		}
		seenVod[item.VodID] = true
		if err := ctx.Err(); err != nil {
			return catalog, err
		}
		bt, err := s.HHKanBTByVod(ctx, item.VodID)
		if err != nil {
			probeErr = err
			continue
		}
		if !bt.HasBT {
			continue
		}
		for _, entry := range bt.Items {
			if entry.MagnetID == "" {
				continue
			}
			release, ok := candidate.card.ParseRelease(entry.Name)
			if !ok {
				continue
			}
			if !subscription.IsGapQualityAllowed(entry.Name, entry.Name, nil) {
				continue
			}
			candRes := resources.ValidateHHKanCandidate(matchTarget, resources.HHKanMatchCandidate{
				Title:          entry.Name,
				Filename:       entry.Name,
				CardTitle:      item.Title,
				CardType:       item.Type,
				CardSourceType: item.sourceType,
				CardYear:       item.Year,
				CardEpisodes:   item.Episodes,
				CardTexts:      item.Texts,
			})
			if !candRes.Matched {
				continue
			}
			release.MagnetID = entry.MagnetID
			release.Name = entry.Name
			release.Resolve = func(ctx context.Context) (string, string, error) {
				detail, err := s.HHKanMagnetByID(ctx, entry.MagnetID)
				name, _ := detail["name"].(string)
				link, _ := detail["magnet"].(string)
				return name, link, err
			}
			catalog.Releases = append(catalog.Releases, release)
		}
	}
	return catalog, probeErr
}

func (s *Service) TransferHHKanGap(ctx context.Context, link string) (map[string]any, error) {
	if resources.HHKanOfflineKey(link) == "" {
		return nil, resources.ErrTransferNotStarted
	}
	cfg := s.hhkanConfig(ctx)
	if hhkanOfflineDryRun(cfg) || s.IsCloud115DryRun(ctx) {
		return map[string]any{"dry_run": true}, nil
	}
	if enabled, err := s.HHKanEnabled(ctx); err != nil || !enabled {
		return nil, resources.ErrTransferNotStarted
	}
	cid, explicit := s.hhkanGapTarget(ctx, cfg)
	if cid == "" {
		return nil, resources.ErrTransferNotStarted
	}
	// An explicit HHKan CID is already the final intake directory, as on the plugin panel.
	if !explicit {
		cid, _ = s.ResolveCloud115CategoryCID(ctx, cid, "tv")
		if cid = strings.TrimSpace(cid); cid == "" || cid == "0" {
			return nil, resources.ErrTransferNotStarted
		}
		if hhkanOfflineDryRun(s.hhkanConfig(ctx)) {
			return map[string]any{"dry_run": true}, nil
		}
	}
	res, err := s.TransferCloud115Offline(ctx, Cloud115OfflineRequest{URL: link, TargetCID: cid, httpTimeout: hhkanGapHTTPTimeout})
	if err == nil {
		return res, nil
	}
	reason := resources.Reason(err)
	if errors.Is(err, cloud115.ErrOfflineQuotaExhausted) {
		reason = resources.QuotaExhausted
	} else if errors.Is(err, cloud115.ErrRiskControl) || isRateLimitErr(err) {
		reason = resources.RateLimited
	}
	if errors.Is(err, resources.ErrTransferNotStarted) || errors.Is(err, cloud115.ErrOfflineRequestNotSent) ||
		errors.Is(err, ErrPluginDisabled) || errors.Is(err, ErrDependencyNotConfigured) ||
		errors.Is(err, ErrInvalidArgument) || errors.Is(err, cloud115.ErrNotConfigured) || errors.Is(err, cloud115.ErrInvalidArgument) {
		return nil, fmt.Errorf("%w: %w", resources.ErrTransferNotStarted, reason)
	}
	if errors.Is(err, cloud115.ErrOfflineNotSubmitted) {
		return nil, fmt.Errorf("%w: %w", resources.ErrTransferRejected, reason)
	}
	return nil, reason
}

func (s *Service) hhkanGapTarget(ctx context.Context, cfg map[string]any) (cid string, explicit bool) {
	if s.cloud115 == nil || !s.cloud115.Configured() {
		return "", false
	}
	cloud, err := s.GetPlugin(ctx, "cloud115")
	if err != nil || !cloud.Enabled {
		return "", false
	}
	if _, throttled := s.cloud115.(throttledOfflineTaskCreator); !throttled {
		if _, legacy := s.cloud115.(Cloud115OfflineTaskCreator); !legacy {
			return "", false
		}
	}
	override, _ := cfg["offline_target_cid"].(string)
	if override = strings.TrimSpace(override); override != "" && override != "0" {
		return override, true
	}
	cid, _, err = s.cloud115Target(ctx, false)
	if err != nil || cid == "0" {
		return "", false
	}
	return cid, false
}
