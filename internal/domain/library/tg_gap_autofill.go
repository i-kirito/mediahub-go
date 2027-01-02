package library

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"mediahub-go/internal/domain/resources"
)

func (s *Service) AttachTGGapSource(source func(context.Context) (resources.Searcher, error),
	transfer func(context.Context, resources.TGRelease) (map[string]any, error)) {
	s.autoFill.tgSource, s.autoFill.transferTG = source, transfer
}

func tgGapKey(release resources.TGRelease) string {
	code := resources.TG115ShareCode(release.ShareURL)
	if code == "" {
		return ""
	}
	identity := fmt.Sprintf("%s:%d:%d", code, release.Season, release.Episode)
	return fmt.Sprintf("autofill:tg:%x", sha256.Sum256([]byte(identity)))
}

// ProcessTGMonitorGap applies the same inventory check and durable episode
// reservation as gap autofill, under the shared run lock.
func (s *Service) ProcessTGMonitorGap(ctx context.Context, release resources.TGRelease, dry bool) (resources.TGGapStatus, error) {
	if (s.autoFill.transferTG == nil && s.gapPipeline() == nil) || tgGapKey(release) == "" {
		return "", nil
	}
	if !dry {
		root, finish, err := s.beginGapAutoFillRun()
		if errors.Is(err, errGapAutoFillBusy) {
			return resources.TGGapDeferred, nil
		}
		if err != nil {
			return "", err
		}
		defer finish()
		runCtx, cancel := context.WithCancel(context.WithValue(ctx, gapRunSlotKey{}, root.Value(gapRunSlotKey{})))
		defer cancel()
		stop := context.AfterFunc(root, cancel)
		defer stop()
		ctx = runCtx
	}
	rows, err := s.gapAutoFillRows(ctx, s.nativeGaps(ctx), dry)
	if err != nil {
		return "", err
	}
	var match GapRecord
	var seriesID string
	title := resources.TGTitleKey(release.Title)
	for _, row := range rows {
		if resources.TGTitleKey(row.SeriesName) != title || !safeGapIDRe.MatchString(row.SeriesID) {
			continue
		}
		if seriesID != "" && seriesID != row.SeriesID {
			return "", nil
		}
		seriesID = row.SeriesID
		if row.SeasonNumber == release.Season && row.EpisodeNumber == release.Episode {
			match = row
		}
	}
	if match.SeriesID == "" || !gapCandidate(match, s.nowFn()) {
		return "", nil
	}
	if dry {
		return resources.TGGapMatched, nil
	}
	tmdbID := gapRowsTMDBID([]GapRecord{match})
	if tmdbID == 0 && s.nativeGaps(ctx) {
		tmdbID = s.fbzSeriesTMDBID(ctx, match.SeriesID)
	}
	var detailItem *EmbyMediaItem
	if tmdbID == 0 && s.emby != nil {
		detailCtx, cancelDetail := context.WithTimeout(ctx, 8*time.Second)
		if item, err := s.emby.GetItemDetail(detailCtx, match.SeriesID); err == nil && item != nil {
			detailItem = item
			tmdbID = extractTMDBID(item.ProviderIDs)
		}
		cancelDetail()
	}
	owned, err := s.activeGapSubscriptions(ctx)
	if err != nil {
		return resources.TGGapDeferred, err
	}
	if isGapSeasonOwned(owned, tmdbID, match.SeasonNumber) {
		return resources.TGGapMatched, nil
	}
	cfg, err := s.loadGapAutoFillConfig(ctx)
	if err != nil {
		return "", err
	}
	if cfg.EndedOnly && effectiveGapSeriesState(match.SeriesState, match.SeriesStatus) != "ended" {
		return "", nil
	}
	states, err := s.gapAutoFillStates(ctx)
	if err != nil {
		return resources.TGGapMatched, err
	}
	key := episodeKey(match)
	state := states[key]
	if state.status == gapCompleted || state.status == gapManual || state.status == gapHHKanPending || state.status == gapWaiting || state.until > s.nowFn().Unix() {
		return resources.TGGapMatched, nil
	}
	marks, err := s.ListTransferMarks(ctx)
	if err != nil || gapManualMark(marks, match) {
		return resources.TGGapMatched, err
	}
	for _, mark := range marks {
		if mark.ResourceKey == tgGapKey(release) {
			return resources.TGGapMatched, nil
		}
	}
	checkCtx, cancelCheck := context.WithTimeout(ctx, 20*time.Second)
	present := false
	err = s.forEachEmbyItemPage(checkCtx, EmbyItemQuery{ParentID: match.SeriesID, SeriesID: match.SeriesID, IncludeTypes: []string{"Episode"}, Recursive: true},
		func(items []EmbyMediaItem) error {
			for _, item := range items {
				if item.SeriesID == match.SeriesID && strings.EqualFold(item.Type, "Episode") && !strings.EqualFold(item.LocationType, "Virtual") &&
					item.ParentIndexNumber == match.SeasonNumber && item.IndexNumber == match.EpisodeNumber {
					present = true
				}
			}
			return nil
		})
	cancelCheck()
	if err != nil || present {
		return resources.TGGapMatched, err
	}
	if state.status == gapNoResource && state.provider != "" {
		state.attempts++
		if state.attempts > cfg.MaxRetries {
			return resources.TGGapMatched, nil
		}
		states[key] = state
	}
	run := gapAutoFillRun{fromTGMonitor: true}
	q := resources.Query{Title: match.SeriesName, SeriesID: match.SeriesID, Season: match.SeasonNumber, TMDBID: tmdbID, MediaType: "tv"}
	if detailItem != nil {
		q.Year = detailItem.ProductionYear
		q.OriginalTitle = strings.TrimSpace(detailItem.OriginalTitle)
	}
	provider, candidate := resources.TG, map[string]any{"tg_release": release}
	if pipeline := s.gapPipeline(); pipeline != nil {
		providers, err := pipeline.Sources(ctx)
		if err != nil {
			return resources.TGGapDeferred, err
		}
		if !slices.Contains(providers, resources.TGMonitor) {
			return resources.TGGapMatched, nil
		}
		if detailItem == nil && s.emby != nil {
			detailCtx, cancelDetail := context.WithTimeout(ctx, 8*time.Second)
			if item, err := s.emby.GetItemDetail(detailCtx, match.SeriesID); err == nil && item != nil {
				detailItem = item
				q.Year = item.ProductionYear
				q.OriginalTitle = strings.TrimSpace(item.OriginalTitle)
				if q.TMDBID == 0 {
					q.TMDBID = extractTMDBID(item.ProviderIDs)
					if isGapSeasonOwned(owned, q.TMDBID, match.SeasonNumber) {
						cancelDetail()
						return resources.TGGapMatched, nil
					}
				}
			}
			cancelDetail()
		}
		provider = resources.TGMonitor
		candidate = map[string]any{"provider": provider, "slug": tgGapKey(release), "title": release.Title,
			"share_url": release.ShareURL}
	}
	_, issue, err := s.submitGapAutoFill(ctx, cfg, &run, q, provider, candidate, []int{match.EpisodeNumber},
		map[int]GapRecord{match.EpisodeNumber: match}, states, map[string]bool{}, nil)
	if err != nil {
		return "", err
	}
	switch {
	case run.TG > 0:
		return resources.TGGapTransferred, nil
	case run.Manual > 0:
		return resources.TGGapPending, nil
	case issue == resources.TGShareInvalid:
		return resources.TGGapFailed, nil
	case issue != "" && issue != resources.NoMatch:
		return resources.TGGapDeferred, nil
	default:
		return resources.TGGapMatched, nil
	}
}
