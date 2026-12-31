package resourcehub

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

	"mediahub-go/internal/gateway/hhkan"
)

// MountRoutes registers all Phase 1B Resource Providers admin endpoints under /api/subscription-center/providers.
// Caller MUST wrap this router group with CSRF + Auth + RequireAdmin middleware.
func (s *Service) MountRoutes(r chi.Router) {
	r.Get("/api/subscription-center/sources", s.handleSources)
	r.Put("/api/subscription-center/sources", s.handleSources)
	r.Get("/api/subscription-center/providers", s.handleListProviders)
	r.Route("/api/subscription-center/providers", func(p chi.Router) {
		p.Get("/", s.handleListProviders)
		p.Post("/search", s.handleSearch)
		p.Post("/check-115", s.handleCheck115)
		p.Post("/transfer", s.handleTransfer)
		p.Get("/snapshots", s.handleListSnapshots)
		p.Get("/snapshots/{id}", s.handleGetSnapshot)

		p.Put("/{key}", s.handleUpdateProvider)
		p.Post("/{key}/ping", s.handlePingProvider)
		p.Post("/{key}/checkin", s.handleCheckinProvider)
		p.Post("/{key}/unlock", s.handleUnlockProvider)
	})
}

func (s *Service) handleListProviders(w http.ResponseWriter, r *http.Request) {
	items, err := s.ListProviders(r.Context())
	if err != nil {
		writeRHError(w, err)
		return
	}
	writeRHJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data":   items,
		"items":  items,
	})
}

func (s *Service) handleUpdateProvider(w http.ResponseWriter, r *http.Request) {
	key := strings.TrimSpace(chi.URLParam(r, "key"))
	if r.Body == nil {
		writeRHError(w, ErrInvalidArgument)
		return
	}
	defer r.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(r.Body, 2<<20))
	if err != nil {
		writeRHError(w, errors.Join(ErrInvalidArgument, err))
		return
	}
	var req ProviderConfigUpdateRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		writeRHError(w, errors.Join(ErrInvalidArgument, err))
		return
	}
	// Detect explicit presence of mirror_urls in JSON payload so [] can clear mirrors.
	var rawMap map[string]json.RawMessage
	if json.Unmarshal(raw, &rawMap) == nil {
		if _, ok := rawMap["mirror_urls"]; ok {
			req.HasMirrorURLs = true
		}
	}

	view, err := s.UpdateProvider(r.Context(), key, req)
	if err != nil {
		writeRHError(w, err)
		return
	}
	writeRHJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"data":    view,
		"message": "资源站配置已保存",
	})
}

func (s *Service) handlePingProvider(w http.ResponseWriter, r *http.Request) {
	key := strings.TrimSpace(chi.URLParam(r, "key"))
	res, err := s.PingProvider(r.Context(), key)
	if err != nil {
		writeRHError(w, err)
		return
	}
	writeRHJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"data":    res,
		"message": res.Message,
	})
}

func (s *Service) handleCheckinProvider(w http.ResponseWriter, r *http.Request) {
	key := strings.TrimSpace(chi.URLParam(r, "key"))
	res, err := s.CheckinProvider(r.Context(), key)
	if err != nil {
		writeRHError(w, err)
		return
	}
	writeRHJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"data":    res,
		"message": res.Message,
	})
}

func (s *Service) handleUnlockProvider(w http.ResponseWriter, r *http.Request) {
	key := strings.TrimSpace(chi.URLParam(r, "key"))
	var req UnlockRequest
	if err := decodeRHJSON(r, &req); err != nil {
		writeRHError(w, err)
		return
	}
	res, err := s.UnlockCandidate(r.Context(), key, req)
	if err != nil {
		code := statusCodeForErr(err)
		writeRHJSON(w, code, map[string]any{
			"status":  "error",
			"error":   errKeyForErr(err),
			"message": err.Error(),
			"data":    res,
		})
		return
	}
	writeRHJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"data":    res,
		"message": res.Message,
	})
}

func (s *Service) handleSearch(w http.ResponseWriter, r *http.Request) {
	var req SearchQuery
	if err := decodeRHJSON(r, &req); err != nil {
		writeRHError(w, err)
		return
	}
	res, err := s.Search(r.Context(), req)
	if err != nil {
		writeRHError(w, err)
		return
	}
	writeRHJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data":   res,
	})
}

func (s *Service) handleCheck115(w http.ResponseWriter, r *http.Request) {
	var req Check115Request
	if err := decodeRHJSON(r, &req); err != nil {
		writeRHError(w, err)
		return
	}
	results := s.Check115Links(r.Context(), req.URLs)
	writeRHJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data": map[string]any{
			"results": results,
			"total":   len(results),
		},
		"results": results,
	})
}

func (s *Service) handleTransfer(w http.ResponseWriter, r *http.Request) {
	var req ProviderTransferRequest
	if err := decodeRHJSON(r, &req); err != nil {
		writeRHError(w, err)
		return
	}
	res, err := s.TransferCandidate(r.Context(), req)
	if err != nil {
		writeRHJSON(w, statusCodeForErr(err), map[string]any{
			"status":  "error",
			"error":   errKeyForErr(err),
			"message": err.Error(),
			"data":    res,
		})
		return
	}
	writeRHJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"data":    res,
		"message": res.Message,
	})
}

func (s *Service) handleListSnapshots(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	subID, _ := strconv.ParseInt(strings.TrimSpace(q.Get("subscription_id")), 10, 64)
	limit, _ := strconv.Atoi(strings.TrimSpace(q.Get("limit")))
	items, err := s.ListSnapshots(r.Context(), subID, limit)
	if err != nil {
		writeRHError(w, err)
		return
	}
	writeRHJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data":   items,
		"items":  items,
	})
}

func (s *Service) handleGetSnapshot(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(strings.TrimSpace(chi.URLParam(r, "id")), 10, 64)
	if err != nil || id <= 0 {
		writeRHError(w, ErrInvalidArgument)
		return
	}
	snap, err := s.GetSnapshot(r.Context(), id)
	if err != nil {
		writeRHError(w, err)
		return
	}
	writeRHJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data":   snap,
	})
}

func decodeRHJSON(r *http.Request, dst any) error {
	if r.Body == nil {
		return ErrInvalidArgument
	}
	defer r.Body.Close()
	if err := json.NewDecoder(io.LimitReader(r.Body, 4<<20)).Decode(dst); err != nil {
		return errors.Join(ErrInvalidArgument, err)
	}
	return nil
}

func statusCodeForErr(err error) int {
	switch {
	case errors.Is(err, ErrInvalidArgument), errors.Is(err, ErrSSRFBlocked), errors.Is(err, ErrUnsupportedProvider), errors.Is(err, ErrCreditLimitExceeded):
		return http.StatusBadRequest
	case errors.Is(err, ErrNotFound):
		return http.StatusNotFound
	case errors.Is(err, ErrEncryptionKeyRequired):
		return http.StatusPreconditionFailed
	case errors.Is(err, hhkan.ErrDailyQuotaExceeded):
		return http.StatusTooManyRequests
	case errors.Is(err, ErrBlocked), errors.Is(err, ErrAuthRequired), errors.Is(err, ErrRegionBlocked), errors.Is(err, ErrOutcomeUncertain):
		return http.StatusBadGateway
	default:
		return http.StatusInternalServerError
	}
}

func errKeyForErr(err error) string {
	switch {
	case errors.Is(err, ErrInvalidArgument):
		return "invalid_argument"
	case errors.Is(err, ErrSSRFBlocked):
		return "ssrf_blocked"
	case errors.Is(err, ErrUnsupportedProvider):
		return "unsupported_provider"
	case errors.Is(err, ErrNotFound):
		return "not_found"
	case errors.Is(err, hhkan.ErrDailyQuotaExceeded):
		return "quota_exhausted"
	case errors.Is(err, ErrBlocked):
		return "blocked"
	case errors.Is(err, ErrAuthRequired):
		return "auth_required"
	case errors.Is(err, ErrRegionBlocked):
		return "region_blocked"
	case errors.Is(err, ErrCreditLimitExceeded):
		return "credit_exceeded"
	case errors.Is(err, ErrOutcomeUncertain):
		return "outcome_unknown"
	case errors.Is(err, ErrEncryptionKeyRequired):
		return "encryption_key_required"
	default:
		return "internal_error"
	}
}

func writeRHError(w http.ResponseWriter, err error) {
	writeRHJSON(w, statusCodeForErr(err), map[string]any{
		"status":  "error",
		"error":   errKeyForErr(err),
		"message": err.Error(),
	})
}

func writeRHJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
