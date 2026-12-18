package community

import (
	"context"
	"net/http"
	"strings"

	"mediahub-go/internal/domain/resources"
)

func (s *Service) AttachResourceRouter(router *resources.MultiSourceRouter, transfer func(context.Context, string) (map[string]any, error)) {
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
		if q.Limit <= 0 {
			q.Limit = 20
		}
		q.Limit = min(50, q.Limit)
		out = s.resourceRouter.Search(r.Context(), q)
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "success", "data": out.Items, "results": out.Items,
		"hdhive": out.HDHiveRows, "matched_provider": out.MatchedProvider, "fallback_used": out.FallbackUsed,
		"fallback_reason": out.FallbackReason, "attempted_providers": out.AttemptedProviders, "provider_reasons": out.Reasons,
	})
}

func (s *Service) sendAiyingRequestResource(w http.ResponseWriter, r *http.Request, slug string, dryRun bool) {
	if s.transferAiying == nil || !strings.HasPrefix(slug, "aiying:") {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "爱影资源不可用")
		return
	}
	if dryRun || s.dryRun {
		writeJSON(w, http.StatusOK, map[string]any{"status": "success", "dry_run": true, "message": "模拟执行，未提交 115"})
		return
	}
	out, err := s.transferAiying(r.Context(), slug)
	if err != nil {
		writeErrorJSON(w, http.StatusConflict, "aiying_transfer", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, out)
}
