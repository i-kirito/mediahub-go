package library

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"mediahub-go/internal/domain/resources"
)

const (
	hhkanGapSubmissionLimit = 3
	hhkanGapSearchTimeout   = 12 * time.Second
)

var errHHKanSubmissionMarked = errors.New("HHKan resource or pack was already reserved")

type hhkanGapRun struct {
	search        resources.HHKanGapSearch
	indexed       bool
	titles        map[string]EmbyMediaItem
	ambiguous     map[string]bool
	seriesID      string
	seriesHeld    bool
	searchBudget  time.Duration
	catalog       resources.HHKanGapCatalog
	catalogSeason int
	catalogErr    error
	probes        int
	probeCapped   bool
	submissions   int
	stopped       bool

	lastSearchedSeries string
	seriesSearched     int
	releasesMatched    int
	cards              resources.HHKanGapCardCounts
	readyCandidates    int
	skippedPack        int
	skippedDetail      int
	skippedLinkName    int
	skippedDedup       int
	skippedProbeCap    int
}

func (s *Service) AttachHHKanGapSource(source func(context.Context) (resources.HHKanGapSearch, error),
	transfer func(context.Context, string) (map[string]any, error), ingest func(string)) {
	s.autoFill.hhkanSource, s.autoFill.transferHHKan, s.autoFill.hhkanIngest = source, transfer, ingest
}

func (s *Service) prepareHHKanGapRun(ctx context.Context, run *gapAutoFillRun, rows []GapRecord) {
	if run.DryRun || s.autoFill.hhkanSource == nil || s.autoFill.transferHHKan == nil {
		return
	}
	search, err := s.autoFill.hhkanSource(ctx)
	if err != nil {
		run.setHHKanIssue(resources.Reason(err))
	}
	if search == nil {
		return
	}
	h := &hhkanGapRun{search: search, titles: map[string]EmbyMediaItem{}, ambiguous: map[string]bool{}}
	ids := map[string]string{}
	for _, row := range rows {
		title := resources.HHKanTitleKey(row.SeriesName)
		if previous, ok := ids[title]; ok && previous != row.SeriesID {
			h.ambiguous[title] = true
		}
		ids[title] = row.SeriesID
	}
	run.hhkan = h
}

func (r *gapAutoFillRun) setHHKanIssue(reason resources.Code) {
	if r.ProviderIssues == nil {
		r.ProviderIssues = map[string]resources.Code{}
	}
	if !r.ProviderIssues[resources.HHKan].IsThrottle() {
		r.ProviderIssues[resources.HHKan] = reason
	}
}

func (h *hhkanGapRun) canSearch() bool {
	return !h.stopped && h.submissions < hhkanGapSubmissionLimit
}

func (h *hhkanGapRun) recordSearch() {
	if !h.catalog.Searched {
		return
	}
	if h.lastSearchedSeries != h.seriesID {
		h.seriesSearched++
		h.lastSearchedSeries = h.seriesID
	}
	h.releasesMatched += len(h.catalog.Releases)
	h.cards.Matched += h.catalog.Cards.Matched
	h.cards.SkippedType += h.catalog.Cards.SkippedType
	h.cards.SkippedTitle += h.catalog.Cards.SkippedTitle
	h.cards.SkippedSeason += h.catalog.Cards.SkippedSeason
	h.cards.SkippedYear += h.catalog.Cards.SkippedYear
}

func (s *Service) logHHKanGapSummary(run *gapAutoFillRun) {
	h := run.hhkan
	if s.logger == nil || h == nil || h.seriesSearched == 0 {
		return
	}
	s.logger.Info("hhkan gap autofill summary",
		"series_searched", h.seriesSearched,
		"cards_matched", h.cards.Matched,
		"releases_matched", h.releasesMatched,
		"submitted", run.HHKan,
		"skipped_type", h.cards.SkippedType,
		"skipped_title", h.cards.SkippedTitle,
		"skipped_season", h.cards.SkippedSeason,
		"skipped_year", h.cards.SkippedYear,
		"ready_candidates", h.readyCandidates,
		"skipped_pack", h.skippedPack,
		"skipped_detail", h.skippedDetail,
		"skipped_link_name", h.skippedLinkName,
		"skipped_dedup", h.skippedDedup,
		"skipped_probe_cap", h.skippedProbeCap)
}

func (s *Service) fillHHKanGap(ctx context.Context, cfg gapAutoFillConfig, run *gapAutoFillRun, q resources.Query,
	ready map[int]GapRecord, states map[gapEpisodeKey]gapAutoFillState, markKeys map[string]bool) (resources.Code, error) {
	h := run.hhkan
	h.probeCapped = false
	title := resources.HHKanTitleKey(q.Title)
	if title == "" || q.Season < 1 || h.ambiguous[title] {
		return resources.NoMatch, nil
	}
	if !h.indexed {
		h.indexed = true
		checkCtx, cancel := context.WithTimeout(ctx, hhkanGapSearchTimeout)
		err := s.forEachEmbyItemPage(checkCtx, EmbyItemQuery{IncludeTypes: []string{"Series"}, Fields: "OriginalTitle,ProductionYear", Recursive: true},
			func(page []EmbyMediaItem) error {
				for _, item := range page {
					if !strings.EqualFold(item.Type, "Series") || item.ID == "" {
						continue
					}
					for _, key := range []string{resources.HHKanTitleKey(item.Name), resources.TGTitleKey(item.OriginalTitle)} {
						if key == "" {
							continue
						}
						if other, ok := h.titles[key]; ok && other.ID != item.ID {
							h.ambiguous[key] = true
						}
						h.titles[key] = item
					}
				}
				return nil
			})
		cancel()
		if err != nil {
			h.stopped = true
			return resources.Reason(err), ctx.Err()
		}
	}
	item := h.titles[title]
	if item.ID != q.SeriesID || h.ambiguous[title] {
		return resources.NoMatch, nil
	}

	originalTitle := item.OriginalTitle
	if h.ambiguous[resources.TGTitleKey(originalTitle)] {
		originalTitle = ""
	}
	query := resources.HHKanGapQuery{Title: q.Title, OriginalTitle: originalTitle, Year: item.ProductionYear, Season: q.Season}
	if h.seriesID != q.SeriesID {
		h.seriesID, h.catalogSeason, h.probes, h.searchBudget = q.SeriesID, 0, 0, hhkanGapSearchTimeout
		h.seriesHeld = false
	}
	if h.catalogSeason != q.Season {
		if h.catalog.ProbeMax > 0 && h.probes >= h.catalog.ProbeMax && h.catalogSeason != 0 {
			h.probeCapped = true
			// Count the skipped season search once because its candidate count is unknown.
			h.skippedProbeCap++
			return resources.NoMatch, nil
		}
		searchCtx, cancel := context.WithTimeout(ctx, h.searchBudget)
		if err := searchCtx.Err(); err != nil {
			cancel()
			return resources.Reason(err), ctx.Err()
		}
		h.catalogSeason = q.Season
		start := time.Now()
		h.catalog, h.catalogErr = h.search(searchCtx, query)
		h.searchBudget -= time.Since(start)
		cancel()
		h.recordSearch()
		// Keep the source order for equally precise releases, but always try singles first.
		slices.SortStableFunc(h.catalog.Releases, func(a, b resources.HHKanGapRelease) int {
			return len(a.Episodes) - len(b.Episodes)
		})
	}

	probeErr := h.catalogErr
	for _, release := range h.catalog.Releases {
		if !h.canSearch() || len(ready) == 0 {
			break
		}
		if release.Season != q.Season || len(release.Episodes) == 0 || release.Resolve == nil ||
			slices.ContainsFunc(release.Episodes, func(ep int) bool { return ready[ep].SeriesID == "" }) {
			continue
		}
		h.readyCandidates++
		pack := len(release.Episodes) > 1
		if pack && !h.catalog.AllowPack {
			h.skippedPack++
			continue
		}
		if (release.MagnetID != "" && markKeys["hhkan:mid:"+release.MagnetID]) || (pack && markKeys[hhkanPackKey(q)]) {
			h.skippedDedup++
			continue
		}
		if h.probes >= h.catalog.ProbeMax {
			h.probeCapped = true
			h.skippedProbeCap++
			continue
		}
		probeCtx, cancel := context.WithTimeout(ctx, h.searchBudget)
		if err := probeCtx.Err(); err != nil {
			cancel()
			probeErr = err
			break
		}
		h.probes++
		start := time.Now()
		name, link, err := release.Resolve(probeCtx)
		h.searchBudget -= time.Since(start)
		cancel()
		if err != nil {
			probeErr = err
			continue
		}
		link = strings.TrimSpace(link)
		key := resources.HHKanOfflineKey(link)
		if key == "" {
			continue
		}
		if markKeys[key] {
			h.skippedDedup++
			continue
		}
		if name != "" && !release.MatchesDetail(query, name) {
			h.skippedDetail++
			continue
		}
		if !release.MatchesLinkName(query, link) {
			h.skippedLinkName++
			continue
		}
		held, reason, err := s.submitHHKanGap(ctx, cfg, run, q, key, link, release.Episodes, states)
		if err != nil {
			return reason, err
		}
		if held {
			markKeys[key] = true
			if len(release.Episodes) > 1 {
				markKeys[hhkanPackKey(q)] = true
			}
			for _, episode := range release.Episodes {
				delete(ready, episode)
			}
		}
		if reason != "" {
			return reason, ctx.Err()
		}
	}
	if probeErr != nil && len(ready) > 0 {
		return resources.Reason(probeErr), ctx.Err()
	}
	return resources.NoMatch, ctx.Err()
}

func hhkanPackKey(q resources.Query) string {
	return q.SeriesID + ":" + strconv.Itoa(q.Season)
}

// The journal protects the resource across episodes and runs before making a
// non-idempotent request. Only confirmed receipts create transfer marks.
func (s *Service) submitHHKanGap(ctx context.Context, cfg gapAutoFillConfig, run *gapAutoFillRun, q resources.Query,
	key, link string, episodes []int, states map[gapEpisodeKey]gapAutoFillState) (bool, resources.Code, error) {
	updates := map[gapEpisodeKey]gapAutoFillState{}
	previous := map[gapEpisodeKey]gapAutoFillState{}
	for _, episode := range episodes {
		k := gapEpisodeKey{q.SeriesID, q.Season, episode}
		state := states[k]
		updates[k] = gapAutoFillState{status: gapHHKanPending, provider: resources.HHKan, attempts: state.attempts, detail: gapSubmitting}
		if state.status == gapWaiting || (state.status == gapNoResource && state.provider != "") {
			state.attempts--
		}
		previous[k] = state
	}
	reserved, err := s.reserveHHKanGap(ctx, q, key, len(episodes) > 1, updates)
	if errors.Is(err, errHHKanSubmissionMarked) {
		run.hhkan.skippedDedup++
		return false, "", nil
	}
	if err != nil || !reserved {
		return false, "", err
	}

	h := run.hhkan
	receipt, submitErr := s.autoFill.transferHHKan(ctx, link)
	notStarted := errors.Is(submitErr, resources.ErrTransferNotStarted)
	dry := receipt["dry_run"] == true
	if !notStarted && !dry {
		h.submissions++
	}
	writeCtx, cancelWrite := gapDBContext(ctx)
	defer cancelWrite()
	reason := resources.NoMatch
	if submitErr != nil {
		reason = resources.Reason(submitErr)
		if reason.IsThrottle() {
			h.stopped = true
		}
	}
	if notStarted || dry || errors.Is(submitErr, resources.ErrTransferRejected) {
		if dry {
			h.stopped = true
		}
		_, err := s.finishHHKanGap(writeCtx, key, previous, nil)
		return false, reason, err
	}
	if submitErr != nil || receipt["submitted"] != true {
		if !reason.IsThrottle() {
			reason = resources.HHKanSubmissionPending
		}
		return true, reason, nil
	}

	now := s.nowFn()
	until := now.Add(time.Duration(cfg.WaitingCooldownHours) * time.Hour).Unix()
	for k, state := range updates {
		state.status, state.detail, state.until = gapWaiting, "", until
		updates[k] = state
	}
	mark := GapTransferMark{ResourceKey: key, ResourceTitle: "好好看自动补集",
		SeriesID: q.SeriesID, SeriesName: q.Title, SeasonNumber: q.Season, EpisodeNumbers: episodes,
		Status: "autofill_transferred", ResponseJSON: "{}", CreatedAt: formatSQLiteTime(now), UpdatedAt: formatSQLiteTime(now)}
	affected, err := s.finishHHKanGap(writeCtx, key, updates, &mark)
	if err != nil {
		return true, "", err
	}
	run.HHKan++
	h.seriesHeld = true
	run.Waiting += affected
	run.Completed += len(updates) - affected
	if s.autoFill.hhkanIngest != nil {
		s.autoFill.hhkanIngest("gap_autofill")
	}
	return true, "", nil
}

func (s *Service) reserveHHKanGap(ctx context.Context, q resources.Query, key string, pack bool, updates map[gapEpisodeKey]gapAutoFillState) (bool, error) {
	tx, err := s.dbWriter.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, `INSERT INTO gap_hhkan_submissions (resource_key, series_id, season_number, is_pack)
		SELECT ?, ?, ?, ? WHERE NOT EXISTS (SELECT 1 FROM gap_transfer_marks WHERE resource_key = ?)
		ON CONFLICT DO NOTHING`, key, q.SeriesID, q.Season, pack, key)
	if err != nil {
		return false, err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	if count == 0 {
		return false, errHHKanSubmissionMarked
	}
	if _, err = s.writeGapAutoFillStates(ctx, tx, updates, true); err != nil {
		if errors.Is(err, errGapReservationBlocked) {
			return false, nil
		}
		return false, err
	}
	return true, tx.Commit()
}

func (s *Service) finishHHKanGap(ctx context.Context, key string, updates map[gapEpisodeKey]gapAutoFillState, mark *GapTransferMark) (int, error) {
	tx, err := s.dbWriter.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	if mark == nil {
		if _, err := tx.ExecContext(ctx, "DELETE FROM gap_hhkan_submissions WHERE resource_key = ?", key); err != nil {
			return 0, err
		}
	} else if err := writeGapTransferMark(ctx, tx, *mark); err != nil {
		return 0, err
	}
	count, err := s.writeGapAutoFillStates(ctx, tx, updates, false)
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return count, nil
}
