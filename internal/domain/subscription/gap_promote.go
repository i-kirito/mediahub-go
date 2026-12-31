package subscription

import (
	"context"
	"fmt"
	"strings"
)

// GapPromoteRequest carries validated metadata to promote a gap TV series into
// an active ContentSubscription managed by the Subscription Center.
type GapPromoteRequest struct {
	SeriesID      string `json:"series_id"`
	Title         string `json:"title"`
	OriginalTitle string `json:"original_title"`
	TMDBID        int64  `json:"tmdb_id"`
	Year          int    `json:"year"`
	Season        int    `json:"season"`
	PosterPath    string `json:"poster_path"`
	Overview      string `json:"overview"`
	TotalEpisodes int    `json:"total_episodes"`
}

// PromoteGapSubscription idempotently upserts a TV series from library gap tracking
// into content_subscriptions (source_tag='gap_autofill', default TV rule template,
// enabled=1, status='active'). Returns (subscription, created, error).
func (s *Service) PromoteGapSubscription(ctx context.Context, req GapPromoteRequest) (*ContentSubscription, bool, error) {
	if s == nil || s.store == nil {
		return nil, false, fmt.Errorf("%w: 订阅服务未初始化", ErrInvalidArgument)
	}
	seriesID := strings.TrimSpace(req.SeriesID)
	title := strings.TrimSpace(req.Title)
	originalTitle := strings.TrimSpace(req.OriginalTitle)
	posterPath := strings.TrimSpace(req.PosterPath)
	overview := strings.TrimSpace(req.Overview)
	tmdbID := req.TMDBID
	year := req.Year
	season := req.Season
	totalEpisodes := req.TotalEpisodes

	if tmdbID < 0 {
		return nil, false, fmt.Errorf("%w: tmdb_id 不能为负数", ErrInvalidArgument)
	}
	if season <= 0 || season > 999 {
		return nil, false, fmt.Errorf("%w: 季号必须为 1-999 的正季（不支持 S00 特别篇）", ErrInvalidArgument)
	}
	if year < 0 || year > 2100 {
		return nil, false, fmt.Errorf("%w: 年份格式无效", ErrInvalidArgument)
	}
	if totalEpisodes < 0 || totalEpisodes > 10000 {
		return nil, false, fmt.Errorf("%w: 总集数超出合理范围", ErrInvalidArgument)
	}

	// Best-effort TMDB enrichment when poster/overview/year/tmdb_id is missing.
	if title != "" && s.tmdbResolver != nil && (tmdbID == 0 || posterPath == "" || overview == "" || year == 0) {
		if detail, err := s.tmdbResolver.ResolveByTitle(ctx, title, "tv", year); err == nil && detail != nil {
			if tmdbID == 0 && detail.TMDBID > 0 {
				tmdbID = detail.TMDBID
			}
			if originalTitle == "" {
				originalTitle = strings.TrimSpace(detail.OriginalTitle)
			}
			if posterPath == "" {
				posterPath = strings.TrimSpace(detail.PosterPath)
			}
			if overview == "" {
				overview = strings.TrimSpace(detail.Overview)
			}
			if year == 0 && detail.Year > 0 {
				year = detail.Year
			}
		}
	}
	if title == "" {
		if tmdbID > 0 {
			title = fmt.Sprintf("TMDB-%d", tmdbID)
		} else {
			return nil, false, fmt.Errorf("%w: 剧集标题不能为空", ErrInvalidArgument)
		}
	}

	var defaultTplID *int64
	if tpl, err := s.store.GetDefaultRuleTemplate(ctx, "tv"); err == nil && tpl != nil && tpl.ID > 0 {
		id := tpl.ID
		defaultTplID = &id
	}
	externalRef := ""
	if seriesID != "" {
		externalRef = "gap:" + seriesID
	}

	existing, err := s.store.FindExistingForGapPromote(ctx, tmdbID, title, year, season, externalRef)
	if err != nil {
		return nil, false, err
	}
	if existing != nil {
		updated := *existing
		updated.Enabled = true
		updated.Status = "active"
		if updated.RuleTemplateID == nil && defaultTplID != nil {
			updated.RuleTemplateID = defaultTplID
		}
		if updated.TMDBID == 0 && tmdbID > 0 {
			updated.TMDBID = tmdbID
		}
		if updated.Year == 0 && year > 0 {
			updated.Year = year
		}
		if updated.OriginalTitle == "" && originalTitle != "" {
			updated.OriginalTitle = originalTitle
		}
		if updated.PosterPath == "" && posterPath != "" {
			updated.PosterPath = posterPath
		}
		if updated.Overview == "" && overview != "" {
			updated.Overview = overview
		}
		if updated.TotalEpisodes == 0 && totalEpisodes > 0 {
			updated.TotalEpisodes = totalEpisodes
		}
		if updated.SourceTag == "" {
			updated.SourceTag = "gap_autofill"
		}
		if updated.ExternalRef == "" && externalRef != "" {
			updated.ExternalRef = externalRef
		}
		res, err := s.store.UpdateContent(ctx, existing.ID, updated)
		if err != nil {
			return nil, false, err
		}
		return res, false, nil
	}

	sub := ContentSubscription{
		Title:              title,
		OriginalTitle:      originalTitle,
		MediaType:          "tv",
		TMDBID:             tmdbID,
		Year:               year,
		PosterPath:         posterPath,
		Overview:           overview,
		Season:             season,
		TotalEpisodes:      totalEpisodes,
		DownloadedEpisodes: []int{},
		RuleTemplateID:     defaultTplID,
		RuleConfig:         RuleConfig{},
		SourceTag:          "gap_autofill",
		ExternalRef:        externalRef,
		Enabled:            true,
		Status:             "active",
	}
	created, err := s.store.CreateContent(ctx, sub)
	if err != nil {
		// Handle concurrent promote race cleanly via idempotent re-read.
		if err == ErrDuplicate {
			if dup, fErr := s.store.FindExistingForGapPromote(ctx, tmdbID, title, year, season, externalRef); fErr == nil && dup != nil {
				return dup, false, nil
			}
		}
		return nil, false, err
	}
	return created, true, nil
}

// FindExistingForGapPromote looks up an existing TV subscription matching (tmdb_id, season),
// external_ref='gap:<series_id>', or normalized (title, year, season).
func (st *Store) FindExistingForGapPromote(ctx context.Context, tmdbID int64, title string, year, season int, externalRef string) (*ContentSubscription, error) {
	if existing, err := st.FindDuplicateContent(ctx, "tv", tmdbID, season, title, year, 0); err != nil {
		return nil, err
	} else if existing != nil {
		return existing, nil
	}
	if externalRef != "" {
		row := st.reader.QueryRowContext(ctx, `
			SELECT c.id, c.title, c.original_title, c.media_type, c.tmdb_id, c.imdb_id, c.year,
				c.poster_path, c.overview, c.season, c.start_episode, c.total_episodes, c.downloaded_episodes_json,
				c.rule_template_id, COALESCE(t.name, ''), c.include_regex, c.exclude_regex, c.rule_config_json,
				c.save_dir_override, c.source_tag, c.enabled, c.status, c.external_ref, c.next_check_at, c.last_provider, c.requester_name,
				EXISTS (SELECT 1 FROM subscription_fbz_links WHERE subscription_id = c.id),
				c.last_checked_at, c.last_matched_at, c.last_error, c.match_count, c.fail_count, c.created_at, c.updated_at
			FROM content_subscriptions c
			LEFT JOIN subscription_rule_templates t ON t.id = c.rule_template_id
			WHERE c.media_type = 'tv' AND c.external_ref = ? AND c.season = ?
			LIMIT 1
		`, externalRef, season)
		item, err := scanContentSubscription(row)
		if err == nil {
			return &item, nil
		}
	}
	return nil, nil
}
