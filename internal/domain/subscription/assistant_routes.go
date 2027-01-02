package subscription

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
)

// MountAssistantRoutes registers all Subscription Assistant Enhanced REST endpoints
// under /api/subscription-center/assistant/*.
// Caller MUST wrap this router group with CSRF + Auth + RequireAdmin middleware.
func (s *Service) MountAssistantRoutes(r chi.Router) {
	r.Route("/api/subscription-center/assistant", func(ar chi.Router) {
		ar.Get("/config", s.handleAssistantGetConfig)
		ar.Put("/config", s.handleAssistantUpdateConfig)
		ar.Get("/summary", s.handleAssistantSummary)
		ar.Post("/run", s.handleAssistantRun)
		ar.Get("/runs", s.handleAssistantListRuns)
		ar.Post("/states/{id}/reset", s.handleAssistantResetState)
		ar.Post("/reset", s.handleAssistantResetScope)
		ar.Get("/policies", s.handleAssistantListPolicies)
		ar.Post("/policies", s.handleAssistantCreatePolicy)
		ar.Put("/policies/{id}", s.handleAssistantUpdatePolicy)
		ar.Delete("/policies/{id}", s.handleAssistantDeletePolicy)
		ar.Post("/policies/preview", s.handleAssistantPreviewPolicies)
		ar.Get("/audits", s.handleAssistantListAudits)
		ar.Get("/fingerprints", s.handleAssistantListFingerprints)
		ar.Delete("/fingerprints/{id}", s.handleAssistantDeleteFingerprint)
		ar.Get("/snapshots", s.handleAssistantListSnapshots)
	})
}

func (s *Service) handleAssistantGetConfig(w http.ResponseWriter, r *http.Request) {
	cfg, err := s.store.GetAssistantConfig(r.Context())
	if err != nil {
		writeSubError(w, err)
		return
	}
	writeSubJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data":   cfg,
	})
}

func (s *Service) handleAssistantUpdateConfig(w http.ResponseWriter, r *http.Request) {
	cfg, err := s.store.GetAssistantConfig(r.Context())
	if err != nil {
		writeSubError(w, err)
		return
	}
	if err := decodeJSONBody(r, &cfg); err != nil {
		writeSubError(w, err)
		return
	}
	updated, err := s.store.UpdateAssistantConfig(r.Context(), cfg)
	if err != nil {
		writeSubError(w, err)
		return
	}
	writeSubJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"data":    updated,
		"message": "订阅助手配置已保存",
	})
}

func (s *Service) handleAssistantSummary(w http.ResponseWriter, r *http.Request) {
	sum, err := s.Assistant().Summary(r.Context())
	if err != nil {
		writeSubError(w, err)
		return
	}
	writeSubJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data":   sum,
	})
}

func (s *Service) handleAssistantRun(w http.ResponseWriter, r *http.Request) {
	var req AssistantRunRequest
	if err := decodeOptionalJSONBody(r, &req); err != nil {
		writeSubError(w, err)
		return
	}
	res, err := s.Assistant().RunOnce(r.Context(), req, "manual")
	if err != nil {
		writeSubError(w, err)
		return
	}
	writeSubJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data":   res,
	})
}

func (s *Service) handleAssistantListRuns(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	page, _ := strconv.Atoi(strings.TrimSpace(q.Get("page")))
	pageSize, _ := strconv.Atoi(strings.TrimSpace(q.Get("page_size")))
	items, total, err := s.store.ListAssistantRuns(r.Context(), q.Get("scope"), page, pageSize)
	if err != nil {
		writeSubError(w, err)
		return
	}
	writeSubJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"items":  items,
		"total":  total,
	})
}

func (s *Service) handleAssistantResetState(w http.ResponseWriter, r *http.Request) {
	id, ok := parseIDParam(w, r, "id")
	if !ok {
		return
	}
	var req AssistantStateResetRequest
	if err := decodeOptionalJSONBody(r, &req); err != nil {
		writeSubError(w, err)
		return
	}
	view, err := s.Assistant().ResetSubscriptionState(r.Context(), id, req)
	if err != nil {
		writeSubError(w, err)
		return
	}
	writeSubJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"data":    view,
		"message": "订阅助手状态已重置",
	})
}

func (s *Service) handleAssistantResetScope(w http.ResponseWriter, r *http.Request) {
	var req AssistantResetRequest
	if err := decodeJSONBody(r, &req); err != nil {
		writeSubError(w, err)
		return
	}
	affected, err := s.Assistant().ResetScope(r.Context(), req.Scope)
	if err != nil {
		writeSubError(w, err)
		return
	}
	writeSubJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"data":    map[string]any{"affected": affected, "scope": req.Scope},
		"message": "重置操作已完成",
	})
}

func (s *Service) handleAssistantListPolicies(w http.ResponseWriter, r *http.Request) {
	items, err := s.store.ListManagementPolicies(r.Context(), false)
	if err != nil {
		writeSubError(w, err)
		return
	}
	writeSubJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"items":  items,
	})
}

func (s *Service) handleAssistantCreatePolicy(w http.ResponseWriter, r *http.Request) {
	var req ManagementPolicyRequest
	if err := decodeJSONBody(r, &req); err != nil {
		writeSubError(w, err)
		return
	}
	policy, err := ValidateManagementPolicyRequest(req)
	if err != nil {
		writeSubError(w, err)
		return
	}
	created, err := s.store.CreateManagementPolicy(r.Context(), policy)
	if err != nil {
		writeSubError(w, err)
		return
	}
	writeSubJSON(w, http.StatusCreated, map[string]any{
		"status": "success",
		"data":   created,
	})
}

func (s *Service) handleAssistantUpdatePolicy(w http.ResponseWriter, r *http.Request) {
	id, ok := parseIDParam(w, r, "id")
	if !ok {
		return
	}
	var req ManagementPolicyRequest
	if err := decodeJSONBody(r, &req); err != nil {
		writeSubError(w, err)
		return
	}
	policy, err := ValidateManagementPolicyRequest(req)
	if err != nil {
		writeSubError(w, err)
		return
	}
	updated, err := s.store.UpdateManagementPolicy(r.Context(), id, policy)
	if err != nil {
		writeSubError(w, err)
		return
	}
	writeSubJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data":   updated,
	})
}

func (s *Service) handleAssistantDeletePolicy(w http.ResponseWriter, r *http.Request) {
	id, ok := parseIDParam(w, r, "id")
	if !ok {
		return
	}
	if err := s.store.DeleteManagementPolicy(r.Context(), id); err != nil {
		writeSubError(w, err)
		return
	}
	writeSubJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"message": "例外策略已删除",
	})
}

func (s *Service) handleAssistantPreviewPolicies(w http.ResponseWriter, r *http.Request) {
	var req ManagementPolicyPreviewRequest
	if err := decodeJSONBody(r, &req); err != nil {
		writeSubError(w, err)
		return
	}
	res, err := s.Assistant().PreviewManagementPolicies(r.Context(), req)
	if err != nil {
		writeSubError(w, err)
		return
	}
	writeSubJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data":   res,
	})
}

func (s *Service) handleAssistantListAudits(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	page, _ := strconv.Atoi(strings.TrimSpace(q.Get("page")))
	pageSize, _ := strconv.Atoi(strings.TrimSpace(q.Get("page_size")))
	subID, _ := strconv.ParseInt(strings.TrimSpace(q.Get("subscription_id")), 10, 64)
	items, total, err := s.store.ListRecognitionAudits(r.Context(), RecognitionAuditFilter{
		Page:           page,
		PageSize:       pageSize,
		Decision:       q.Get("decision"),
		Channel:        q.Get("channel"),
		Provider:       q.Get("provider"),
		SubscriptionID: subID,
		Query:          q.Get("q"),
	})
	if err != nil {
		writeSubError(w, err)
		return
	}
	writeSubJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"items":  items,
		"total":  total,
	})
}

func (s *Service) handleAssistantListFingerprints(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	subID, _ := strconv.ParseInt(strings.TrimSpace(q.Get("subscription_id")), 10, 64)
	activeOnly := q.Get("active_only") == "" || q.Get("active_only") == "1" || strings.EqualFold(q.Get("active_only"), "true")
	items, err := s.store.ListDeletedFingerprints(r.Context(), subID, activeOnly)
	if err != nil {
		writeSubError(w, err)
		return
	}
	writeSubJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"items":  items,
		"total":  len(items),
	})
}

func (s *Service) handleAssistantDeleteFingerprint(w http.ResponseWriter, r *http.Request) {
	id, ok := parseIDParam(w, r, "id")
	if !ok {
		return
	}
	if err := s.store.DeleteFingerprintByID(r.Context(), id); err != nil {
		writeSubError(w, err)
		return
	}
	writeSubJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"message": "删种指纹已移除",
	})
}

func (s *Service) handleAssistantListSnapshots(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	subID, _ := strconv.ParseInt(strings.TrimSpace(q.Get("subscription_id")), 10, 64)
	activeOnly := q.Get("active_only") == "" || q.Get("active_only") == "1" || strings.EqualFold(q.Get("active_only"), "true")
	items, err := s.store.ListCompletionSnapshots(r.Context(), subID, activeOnly)
	if err != nil {
		writeSubError(w, err)
		return
	}
	writeSubJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"items":  items,
		"total":  len(items),
	})
}
