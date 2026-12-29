package web

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strings"

	"github.com/go-chi/chi/v5"

	"mediahub-go/internal/domain/subscription"
)

var safePromoteSeriesIDRe = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,128}$`)

type gapPromoteHTTPRequest struct {
	Season        int    `json:"season"`
	TMDBID        int64  `json:"tmdb_id"`
	Title         string `json:"title"`
	OriginalTitle string `json:"original_title"`
	Year          int    `json:"year"`
	PosterPath    string `json:"poster_path"`
	Overview      string `json:"overview"`
	TotalEpisodes int    `json:"total_episodes"`
}

func newGapPromoteHandler(deps Dependencies) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if deps.Subscription == nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{
				"status":  "error",
				"code":    "subscription_unavailable",
				"message": "订阅中心服务未启用",
			})
			return
		}
		seriesID := strings.TrimSpace(chi.URLParam(r, "series_id"))
		if !safePromoteSeriesIDRe.MatchString(seriesID) {
			writeJSON(w, http.StatusBadRequest, map[string]any{
				"status":  "error",
				"code":    "invalid_series_id",
				"message": "无效的剧集标识",
			})
			return
		}

		var body gapPromoteHTTPRequest
		if r.Body != nil {
			dec := json.NewDecoder(io.LimitReader(r.Body, 32<<10))
			if err := dec.Decode(&body); err != nil && !errors.Is(err, io.EOF) {
				writeJSON(w, http.StatusBadRequest, map[string]any{
					"status":  "error",
					"code":    "invalid_json",
					"message": "请求参数格式错误",
				})
				return
			}
		}
		if body.Season < 0 || body.Season > 999 || body.TMDBID < 0 || body.Year < 0 || body.Year > 2100 || body.TotalEpisodes < 0 {
			writeJSON(w, http.StatusBadRequest, map[string]any{
				"status":  "error",
				"code":    "invalid_argument",
				"message": "季号、TMDB ID、年份或集数参数无效",
			})
			return
		}

		promoteReq := subscription.GapPromoteRequest{
			SeriesID:      seriesID,
			Title:         strings.TrimSpace(body.Title),
			OriginalTitle: strings.TrimSpace(body.OriginalTitle),
			TMDBID:        body.TMDBID,
			Year:          body.Year,
			Season:        body.Season,
			PosterPath:    strings.TrimSpace(body.PosterPath),
			Overview:      strings.TrimSpace(body.Overview),
			TotalEpisodes: body.TotalEpisodes,
		}

		// Authoritative server-side library/FBZ metadata takes precedence over caller fields.
		if deps.Library != nil {
			if meta, err := deps.Library.ResolveGapSeriesMetadata(r.Context(), seriesID, body.Season); err == nil && meta != nil {
				if meta.Title != "" {
					promoteReq.Title = meta.Title
				}
				if meta.OriginalTitle != "" {
					promoteReq.OriginalTitle = meta.OriginalTitle
				}
				if meta.TMDBID > 0 {
					promoteReq.TMDBID = meta.TMDBID
				}
				if meta.Year > 0 {
					promoteReq.Year = meta.Year
				}
				if meta.Season > 0 && (body.Season <= 0 || meta.Season == body.Season) {
					promoteReq.Season = meta.Season
				}
				if meta.TotalEpisodes > 0 {
					promoteReq.TotalEpisodes = meta.TotalEpisodes
				}
			}
		}

		sub, created, err := deps.Subscription.PromoteGapSubscription(r.Context(), promoteReq)
		if err != nil {
			code := http.StatusInternalServerError
			if errors.Is(err, subscription.ErrInvalidArgument) {
				code = http.StatusBadRequest
			}
			writeJSON(w, code, map[string]any{
				"status":  "error",
				"code":    "promote_failed",
				"message": err.Error(),
			})
			return
		}

		msg := "已升格为高优订阅并加入主海报墙"
		if !created {
			msg = "该剧集已在订阅中心中，已确保为追更启用状态"
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"status":  "success",
			"created": created,
			"data":    sub,
			"message": msg,
		})
	}
}
