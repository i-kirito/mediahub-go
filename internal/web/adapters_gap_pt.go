package web

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"sort"
	"strings"

	"mediahub-go/internal/domain/library"
	"mediahub-go/internal/domain/ptsub"
	"mediahub-go/internal/domain/resources"
	"mediahub-go/internal/domain/subscription"
)

// NewGapPTFallback builds the Tier 2 PT fallback adapter backed by ptsub.Service,
// subscription rule templates, and download_task_links/pt_dispatch_history dedupe.
func NewGapPTFallback(ptSvc *ptsub.Service, subSvc *subscription.Service, dbReader *sql.DB) library.GapPTFallback {
	return library.GapPTFallback{
		EffectiveMaxPush: func(ctx context.Context, cfgMax int) int {
			if cfgMax <= 0 || ptSvc == nil {
				return 0
			}
			ptCfg, err := ptSvc.GetConfigView(ctx)
			if err == nil && ptCfg != nil && ptCfg.MaxPushPerTick > 0 && ptCfg.MaxPushPerTick < cfgMax {
				return ptCfg.MaxPushPerTick
			}
			return cfgMax
		},
		Search: func(ctx context.Context, q resources.Query, existingMarkKeys map[string]bool) ([]library.GapPTCandidate, resources.Code) {
			return searchGapPTCandidates(ctx, ptSvc, subSvc, dbReader, q, existingMarkKeys)
		},
		Push: func(ctx context.Context, q resources.Query, cand library.GapPTCandidate, coverage []int) (bool, bool, error) {
			return pushGapPTCandidate(ctx, ptSvc, dbReader, q, cand, coverage)
		},
	}
}

func loadDefaultPTCompiledRule(ctx context.Context, subSvc *subscription.Service) *subscription.CompiledRule {
	if subSvc == nil {
		return nil
	}
	tpls, err := subSvc.ListRuleTemplates(ctx)
	if err != nil || len(tpls) == 0 {
		return nil
	}
	tplID := tpls[0].ID
	for _, tpl := range tpls {
		if tpl.IsDefault {
			tplID = tpl.ID
			break
		}
	}
	compiled, err := subSvc.CompileRuleRequest(ctx, subscription.RuleCompileRequest{TemplateID: &tplID})
	if err != nil {
		return nil
	}
	return compiled
}

func searchGapPTCandidates(
	ctx context.Context,
	ptSvc *ptsub.Service,
	subSvc *subscription.Service,
	dbReader *sql.DB,
	q resources.Query,
	existingMarkKeys map[string]bool,
) ([]library.GapPTCandidate, resources.Code) {
	if ptSvc == nil {
		return nil, resources.Disabled
	}
	sites, err := ptSvc.ListSiteViews(ctx)
	if err != nil {
		return nil, resources.Reason(err)
	}
	searchable := 0
	for _, site := range sites {
		if site.Enabled && site.SearchEnabled {
			searchable++
		}
	}
	if searchable == 0 {
		return nil, resources.Disabled
	}
	ptCfg, _ := ptSvc.GetConfigView(ctx)
	freeOnly := ptCfg != nil && ptCfg.PreferFreeOnly
	compiledRule := loadDefaultPTCompiledRule(ctx, subSvc)

	runSearch := func(keyword string) ([]ptsub.TorrentCandidate, error) {
		res, sErr := ptSvc.Search(ctx, ptsub.SearchRequest{
			Keyword:   keyword,
			MediaType: "tv",
			FreeOnly:  freeOnly,
		})
		if sErr != nil {
			return nil, sErr
		}
		if res == nil {
			return nil, nil
		}
		return res.Candidates, nil
	}

	raw, searchErr := runSearch(strings.TrimSpace(q.Title))
	if searchErr != nil {
		return nil, resources.Reason(searchErr)
	}
	cands := filterGapPTCandidates(ctx, dbReader, q, raw, compiledRule, existingMarkKeys)
	if len(cands) == 0 {
		if ot := strings.TrimSpace(q.OriginalTitle); ot != "" && !strings.EqualFold(ot, strings.TrimSpace(q.Title)) {
			if altRaw, altErr := runSearch(ot); altErr == nil {
				cands = filterGapPTCandidates(ctx, dbReader, q, altRaw, compiledRule, existingMarkKeys)
			}
		}
	}
	sortGapPTCandidates(cands, q.Episodes)
	return cands, resources.NoMatch
}

func filterGapPTCandidates(
	ctx context.Context,
	dbReader *sql.DB,
	q resources.Query,
	raw []ptsub.TorrentCandidate,
	compiledRule *subscription.CompiledRule,
	existingMarkKeys map[string]bool,
) []library.GapPTCandidate {
	if q.Season <= 0 || len(q.Episodes) == 0 {
		return nil
	}
	out := make([]library.GapPTCandidate, 0)
	for _, cand := range raw {
		if !cand.RuleMatched {
			continue
		}
		combined := strings.TrimSpace(cand.Title + " " + cand.Subtitle)
		if !subscription.IsGapQualityAllowed(combined, cand.Title, compiledRule) {
			continue
		}
		if !gapCandidateMatchesTarget(q, nil, cand.Title, cand.Subtitle) {
			continue
		}
		if q.Year > 0 {
			candYears := resources.ExtractCandidateYears(combined, nil)
			if len(candYears) > 0 {
				yearOK := false
				for _, y := range candYears {
					if q.Season > 1 {
						if y >= q.Year-1 {
							yearOK = true
							break
						}
					} else {
						diff := y - q.Year
						if diff < 0 {
							diff = -diff
						}
						if diff <= 1 {
							yearOK = true
							break
						}
					}
				}
				if !yearOK {
					continue
				}
			}
		}
		if cand.Season > 0 && cand.Season != q.Season {
			continue
		}
		cov := resources.ParseEpisodeCoverage(combined, q.Season)
		if cov.HasOtherSeasonOnly {
			continue
		}
		episodes := slices.Clone(cov.Episodes)
		if len(episodes) == 0 && (cand.Season == 0 || cand.Season == q.Season) && cand.Episode > 0 {
			end := cand.EpisodeEnd
			if end < cand.Episode {
				end = cand.Episode
			}
			for ep := cand.Episode; ep <= end && len(episodes) < 200; ep++ {
				episodes = append(episodes, ep)
			}
		}
		fullSeason := len(episodes) == 0 && (cov.IsFullSeason || (cand.Season == q.Season && cand.Episode == 0))
		if len(episodes) == 0 && !fullSeason {
			continue
		}
		if len(episodes) > 0 && !hasEpisodeOverlap(episodes, q.Episodes) {
			continue
		}
		if isPTCandidateDuplicate(ctx, dbReader, q, cand.InfoHash, cand.GUID, cand.Title, episodes, fullSeason, existingMarkKeys) {
			continue
		}
		out = append(out, library.GapPTCandidate{
			SiteID:         cand.SiteID,
			SiteName:       cand.SiteName,
			TorrentID:      cand.TorrentID,
			Title:          cand.Title,
			Subtitle:       cand.Subtitle,
			DownloadURL:    cand.DownloadURL,
			DownloadMethod: cand.DownloadMethod,
			MagnetURL:      cand.MagnetURL,
			GUID:           cand.GUID,
			InfoHash:       ptsub.CanonicalizeInfoHash(cand.InfoHash),
			SizeBytes:      cand.SizeBytes,
			Season:         q.Season,
			Episodes:       episodes,
			FullSeason:     fullSeason,
			RuleScore:      float64(cand.RuleScore),
			IsFree:         cand.IsFree || cand.Is2xFree,
			Seeders:        cand.Seeders,
		})
	}
	return out
}

func sortGapPTCandidates(cands []library.GapPTCandidate, missing []int) {
	overlap := func(c library.GapPTCandidate) int {
		if c.FullSeason && len(c.Episodes) == 0 {
			return len(missing)
		}
		n := 0
		for _, ep := range c.Episodes {
			if slices.Contains(missing, ep) {
				n++
			}
		}
		return n
	}
	sort.SliceStable(cands, func(i, j int) bool {
		a, b := cands[i], cands[j]
		if a.RuleScore != b.RuleScore {
			return a.RuleScore > b.RuleScore
		}
		if oa, ob := overlap(a), overlap(b); oa != ob {
			return oa > ob
		}
		if a.IsFree != b.IsFree {
			return a.IsFree
		}
		return a.Seeders > b.Seeders
	})
}

func hasEpisodeOverlap(candEps, missingEps []int) bool {
	for _, ep := range candEps {
		if slices.Contains(missingEps, ep) {
			return true
		}
	}
	return false
}

func pushGapPTCandidate(
	ctx context.Context,
	ptSvc *ptsub.Service,
	dbReader *sql.DB,
	q resources.Query,
	cand library.GapPTCandidate,
	coverage []int,
) (bool, bool, error) {
	if ptSvc == nil {
		return false, false, errors.New("PT 订阅服务未配置")
	}
	if isPTCandidateDuplicate(ctx, dbReader, q, cand.InfoHash, cand.GUID, cand.Title, coverage, cand.FullSeason, nil) {
		return false, true, nil
	}
	ep := 0
	if len(coverage) == 1 {
		ep = coverage[0]
	}
	dry := false
	res, err := ptSvc.PushCandidate(ctx, ptsub.PushRequest{
		SiteID:         cand.SiteID,
		TorrentID:      cand.TorrentID,
		Title:          cand.Title,
		DownloadURL:    cand.DownloadURL,
		DownloadMethod: cand.DownloadMethod,
		MagnetURL:      cand.MagnetURL,
		GUID:           cand.GUID,
		InfoHash:       cand.InfoHash,
		SizeBytes:      cand.SizeBytes,
		Season:         q.Season,
		Episode:        ep,
		RuleScore:      int(cand.RuleScore),
		DryRun:         &dry,
	})
	if err != nil {
		return false, false, err
	}
	switch res.Status {
	case ptsub.StatusPushed:
		return true, false, nil
	case ptsub.StatusSkippedDuplicate:
		return false, true, nil
	default:
		return false, false, errors.New(firstNonEmptyStr(res.Message, "PT 推送失败"))
	}
}

func isPTMissingTableErr(err error) bool {
	if err == nil {
		return false
	}
	return strings.Contains(strings.ToLower(err.Error()), "no such table")
}

func isPTCandidateDuplicate(
	ctx context.Context,
	dbReader *sql.DB,
	q resources.Query,
	infoHash, guid, title string,
	episodes []int,
	fullSeason bool,
	existingMarkKeys map[string]bool,
) bool {
	ih := ptsub.CanonicalizeInfoHash(infoHash)
	g := strings.TrimSpace(guid)
	if len(existingMarkKeys) > 0 {
		if ih != "" && existingMarkKeys["pt:hash:"+strings.ToLower(ih)] {
			return true
		}
		if g != "" && existingMarkKeys["pt:guid:"+g] {
			return true
		}
	}
	if dbReader == nil {
		return false
	}
	normTitle := normalizeGapExactKey(title)
	if isDuplicateInPTDispatchHistory(ctx, dbReader, q, ih, g, normTitle, episodes, fullSeason) {
		return true
	}
	if isDuplicateInDownloadTaskLinks(ctx, dbReader, q, ih, normTitle, episodes, fullSeason) {
		return true
	}
	return false
}

func isDuplicateInPTDispatchHistory(
	ctx context.Context,
	dbReader *sql.DB,
	q resources.Query,
	ih, guid, normTitle string,
	episodes []int,
	fullSeason bool,
) bool {
	var clauses []string
	var args []any
	if ih != "" {
		clauses = append(clauses, "LOWER(COALESCE(info_hash, '')) = LOWER(?)")
		args = append(args, ih)
	}
	if guid != "" {
		clauses = append(clauses, "COALESCE(torrent_guid, '') = ?")
		args = append(args, guid)
	}
	if normTitle != "" {
		clauses = append(clauses, "LOWER(TRIM(COALESCE(torrent_title, ''))) = LOWER(TRIM(?))")
		args = append(args, normTitle)
	}
	if q.Season > 0 {
		clauses = append(clauses, "COALESCE(season, 0) = ?")
		args = append(args, q.Season)
	}
	if len(clauses) == 0 {
		return false
	}
	query := `SELECT COALESCE(info_hash, ''), COALESCE(torrent_guid, ''), COALESCE(torrent_title, ''),
		       COALESCE(season, 0), COALESCE(episode, 0)
		FROM pt_dispatch_history
		WHERE dry_run = 0 AND status = 'pushed' AND (` + strings.Join(clauses, " OR ") + `)`
	rows, err := dbReader.QueryContext(ctx, query, args...)
	if err != nil {
		if isPTMissingTableErr(err) {
			return false
		}
		return false
	}
	defer rows.Close()
	for rows.Next() {
		var rowHash, rowGUID, rowTitle string
		var rowSeason, rowEpisode int
		if err := rows.Scan(&rowHash, &rowGUID, &rowTitle, &rowSeason, &rowEpisode); err != nil {
			continue
		}
		if ih != "" && strings.EqualFold(ptsub.CanonicalizeInfoHash(rowHash), ih) {
			return true
		}
		if guid != "" && strings.TrimSpace(rowGUID) == guid {
			return true
		}
		if normTitle != "" && normalizeGapExactKey(rowTitle) == normTitle {
			return true
		}
		if q.Season > 0 && rowSeason == q.Season && gapCandidateMatchesTarget(q, nil, rowTitle, "") {
			if rowEpisode == 0 || fullSeason {
				return true
			}
			if slices.Contains(episodes, rowEpisode) {
				return true
			}
		}
	}
	return false
}

func isDuplicateInDownloadTaskLinks(
	ctx context.Context,
	dbReader *sql.DB,
	q resources.Query,
	ih, normTitle string,
	episodes []int,
	fullSeason bool,
) bool {
	var clauses []string
	var args []any
	if ih != "" {
		clauses = append(clauses, "LOWER(COALESCE(task_id, '')) = LOWER(?)")
		args = append(args, ih)
	}
	if normTitle != "" {
		clauses = append(clauses, "LOWER(TRIM(COALESCE(title, ''))) = LOWER(TRIM(?))")
		args = append(args, normTitle)
	}
	if q.TMDBID > 0 && q.Season > 0 {
		clauses = append(clauses, "(COALESCE(tmdb_id, 0) = ? AND COALESCE(season, 0) = ?)")
		args = append(args, q.TMDBID, q.Season)
	}
	if len(clauses) == 0 {
		return false
	}
	query := `SELECT COALESCE(task_id, ''), COALESCE(tmdb_id, 0), COALESCE(season, 0), COALESCE(title, '')
		FROM download_task_links
		WHERE LOWER(COALESCE(status, '')) NOT IN ('failed', 'error', 'deleted', 'removed', 'cancelled', 'canceled')
		  AND (` + strings.Join(clauses, " OR ") + `)`
	rows, err := dbReader.QueryContext(ctx, query, args...)
	if err != nil {
		if isPTMissingTableErr(err) {
			return false
		}
		return false
	}
	defer rows.Close()
	for rows.Next() {
		var taskID, taskTitle string
		var tmdbID, season int
		if err := rows.Scan(&taskID, &tmdbID, &season, &taskTitle); err != nil {
			continue
		}
		if ih != "" && strings.EqualFold(strings.TrimSpace(taskID), ih) {
			return true
		}
		if normTitle != "" && normalizeGapExactKey(taskTitle) == normTitle {
			return true
		}
		if q.TMDBID > 0 && tmdbID == q.TMDBID && q.Season > 0 && season == q.Season {
			cov := resources.ParseEpisodeCoverage(taskTitle, q.Season)
			if len(cov.Episodes) == 0 && (cov.IsFullSeason || fullSeason) {
				return true
			}
			if hasEpisodeOverlap(cov.Episodes, episodes) {
				return true
			}
		}
	}
	return false
}
