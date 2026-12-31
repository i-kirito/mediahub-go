package community

import (
	"context"
	"net/http"
	"strings"

	"mediahub-go/internal/domain/resources"
)

func (s *Service) AttachResourceRouter(router *resources.MultiSourceRouter, transfer func(context.Context, string, bool) (map[string]any, error)) {
	s.resourceRouter, s.transferAiying = router, transfer
}

func (s *Service) handleAdminResourceSearch(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminIfPresent(w, r) {
		return
	}
	var q resources.Query
	r.Body = http.MaxBytesReader(w, r.Body, 32<<10)
	if err := decodeRequiredJSON(r, &q); err != nil || (q.TMDBID <= 0 && strings.TrimSpace(q.Title) == "") {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "请提供片名或 TMDB ID")
		return
	}
	out := resources.Result{Items: []map[string]any{}}
	if s.resourceRouter != nil {
		q.MediaType = strings.ToLower(strings.TrimSpace(q.MediaType))
		if len(q.Episodes) == 0 {
			q.AllowPack = true
		}
		if q.Limit <= 0 {
			q.Limit = 20
		}
		q.Limit = min(50, q.Limit)
		if strings.EqualFold(strings.TrimSpace(q.Mode), "all") || len(q.Providers) > 0 {
			out = s.resourceRouter.SearchAll(r.Context(), q)
		} else {
			out = s.resourceRouter.Search(r.Context(), q)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "success", "data": out.Items, "results": out.Items,
		"hdhive": out.HDHiveRows, "matched_provider": out.MatchedProvider, "fallback_used": out.FallbackUsed,
		"fallback_reason": out.FallbackReason, "attempted_providers": out.AttemptedProviders,
		"provider_labels": out.ProviderLabels, "provider_reasons": out.Reasons, "provider_counts": out.ProviderCounts,
	})
}

func (s *Service) MarkRequestWaitingLibrary(ctx context.Context, tmdbID int64, season int) error {
	return s.markRequestWaitingLibrary(ctx, tmdbID, season, true)
}

func (s *Service) markRequestWaitingLibrary(ctx context.Context, tmdbID int64, season int, includeUnapproved bool) error {
	if s == nil || s.store == nil || tmdbID <= 0 {
		return nil
	}
	if err := s.store.ensureSchemaIfNeeded(ctx); err != nil {
		return err
	}
	nowStr := formatSQLiteTime(s.nowFn())
	if !s.store.hasSQL() {
		s.store.memMu.Lock()
		defer s.store.memMu.Unlock()
		for _, rec := range s.store.memRequests {
			if rec.TMDBID == tmdbID && rec.Season == season && (rec.Status == RequestStatusApproved || includeUnapproved && (rec.Status == RequestStatusPending || rec.Status == 4)) {
				rec.Status = 7
				rec.StatusLabel = RequestStatusLabel(7)
				rec.UpdatedAt = nowStr
			}
		}
		return nil
	}
	s.store.writeMu.Lock()
	res, err := s.store.writer.ExecContext(ctx,
		`UPDATE media_requests SET status = 7, updated_at = ? WHERE tmdb_id = ? AND season = ? AND (status = 1 OR (? AND status IN (0, 4)))`,
		nowStr, tmdbID, season, includeUnapproved,
	)
	s.store.writeMu.Unlock()
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n > 0 {
		toStatus := 7
		s.RecordRequestEvent(ctx, RequestEvent{
			TMDBID:    tmdbID,
			Season:    season,
			EventType: "hdhive_done",
			ToStatus:  &toStatus,
			Source:    "web_admin",
			Message:   "管理员多源选源转存已提交，等待媒体入库",
		})
	}
	return nil
}

func (s *Service) sendAiyingRequestResource(w http.ResponseWriter, r *http.Request, slug string, dryRun bool, tmdbID int64, season int, markRequestPending bool) {
	if s.transferAiying == nil || !strings.HasPrefix(slug, "aiying:") {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "爱影资源不可用")
		return
	}
	if dryRun || s.dryRun {
		writeJSON(w, http.StatusOK, map[string]any{"status": "success", "dry_run": true, "message": "模拟执行，未提交 115"})
		return
	}
	out, err := s.transferAiying(r.Context(), slug, false)
	if err != nil {
		writeErrorJSON(w, http.StatusConflict, "aiying_transfer", err.Error())
		return
	}
	if markRequestPending && tmdbID > 0 && out["dry_run"] != true {
		if mErr := s.MarkRequestWaitingLibrary(r.Context(), tmdbID, season); mErr == nil {
			out["request_marked_waiting"] = true
		}
	}
	writeJSON(w, http.StatusOK, out)
}
