package web

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strings"

	"github.com/go-chi/chi/v5"

	"mediahub-go/internal/domain/library"
	"mediahub-go/internal/domain/subscription"
)

var safePromoteSeriesIDRe = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,128}$`)

type gapPromoteHTTPRequest struct {
	Season int `json:"season"`
}

func newGapPromoteHandler(deps Dependencies) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if deps.Subscription == nil || deps.Library == nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{
				"status":  "error",
				"code":    "subscription_unavailable",
				"message": "订阅中心或媒体库服务未启用",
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
			r.Body = http.MaxBytesReader(w, r.Body, 32<<10)
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil && !errors.Is(err, io.EOF) {
				code := http.StatusBadRequest
				var maxErr *http.MaxBytesError
				if errors.As(err, &maxErr) {
					code = http.StatusRequestEntityTooLarge
				}
				writeJSON(w, code, map[string]any{
					"status":  "error",
					"code":    "invalid_json",
					"message": "请求参数格式错误",
				})
				return
			}
		}
		if body.Season < 0 || body.Season > 999 {
			writeJSON(w, http.StatusBadRequest, map[string]any{
				"status":  "error",
				"code":    "invalid_argument",
				"message": "季号参数无效",
			})
			return
		}

		// Strictly resolve authoritative server-side metadata; never accept client-spoofed
		// title, tmdb_id, year, poster_path, or overview.
		meta, err := deps.Library.ResolveGapSeriesMetadata(r.Context(), seriesID, body.Season)
		if err != nil {
			switch {
			case errors.Is(err, library.ErrNotFound):
				writeJSON(w, http.StatusNotFound, map[string]any{
					"status":  "error",
					"code":    "series_not_found",
					"message": "未找到对应的库内缺集剧集记录",
				})
			case errors.Is(err, library.ErrInvalidArgument):
				writeJSON(w, http.StatusBadRequest, map[string]any{
					"status":  "error",
					"code":    "invalid_series_id",
					"message": "无效的剧集标识",
				})
			default:
				writeJSON(w, http.StatusInternalServerError, map[string]any{
					"status":  "error",
					"code":    "metadata_lookup_failed",
					"message": "读取剧集元数据失败",
				})
			}
			return
		}

		season := meta.Season
		if body.Season > 0 {
			season = body.Season
		}
		promoteReq := subscription.GapPromoteRequest{
			SeriesID:      seriesID,
			Title:         meta.Title,
			OriginalTitle: meta.OriginalTitle,
			TMDBID:        meta.TMDBID,
			Year:          meta.Year,
			Season:        season,
			TotalEpisodes: meta.TotalEpisodes,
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
