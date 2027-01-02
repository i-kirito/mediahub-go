package subscription

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
)

func newAssistantRouterForTest(t *testing.T, svc *Service) http.Handler {
	t.Helper()
	r := chi.NewRouter()
	svc.MountAssistantRoutes(r)
	return r
}

func TestAssistantRoutesCRUDAndPreview(t *testing.T) {
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	svc, _, _ := newAssistantTestEnv(t, now)
	h := newAssistantRouterForTest(t, svc)

	// GET /config returns safe defaults.
	req := httptest.NewRequest(http.MethodGet, "/api/subscription-center/assistant/config", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /config status=%d body=%s", rec.Code, rec.Body.String())
	}

	// PUT /config rejects invalid regex.
	badCfg := DefaultAssistantConfig()
	badCfg.FatalTrackerPatterns = []string{"[unclosed"}
	body, _ := json.Marshal(badCfg)
	req = httptest.NewRequest(http.MethodPut, "/api/subscription-center/assistant/config", bytes.NewReader(body))
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid tracker regex, got %d body=%s", rec.Code, rec.Body.String())
	}

	// PUT /config rejects external in paused_probe_reasons.
	badCfg = DefaultAssistantConfig()
	badCfg.PausedProbeReasons = []string{PauseReasonExternal}
	body, _ = json.Marshal(badCfg)
	req = httptest.NewRequest(http.MethodPut, "/api/subscription-center/assistant/config", bytes.NewReader(body))
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for external in paused_probe_reasons, got %d", rec.Code)
	}

	// GET /summary returns 200.
	req = httptest.NewRequest(http.MethodGet, "/api/subscription-center/assistant/summary", nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /summary status=%d", rec.Code)
	}

	// POST /policies rejects bare DB subscription_id.
	barePolicy := `{"name":"bad","subscription_id":123,"exclude_all":true}`
	req = httptest.NewRequest(http.MethodPost, "/api/subscription-center/assistant/policies", bytes.NewBufferString(barePolicy))
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for bare subscription_id policy, got %d body=%s", rec.Code, rec.Body.String())
	}

	// Create valid policy, preview, list, update, delete.
	goodPolicy := `{"name":"skip_fbz","match_source_tag":"fbz_subscription","exclude_all":true}`
	req = httptest.NewRequest(http.MethodPost, "/api/subscription-center/assistant/policies", bytes.NewBufferString(goodPolicy))
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST /policies status=%d body=%s", rec.Code, rec.Body.String())
	}
	req = httptest.NewRequest(http.MethodPost, "/api/subscription-center/assistant/policies/preview", bytes.NewBufferString(`{"policy":`+goodPolicy+`}`))
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /policies/preview status=%d body=%s", rec.Code, rec.Body.String())
	}

	// POST /run dry-run + GET /runs + GET /audits + GET /fingerprints + GET /snapshots.
	for _, ep := range []struct{ method, path, payload string }{
		{http.MethodPost, "/api/subscription-center/assistant/run", `{"scope":"lifecycle","dry_run":true}`},
		{http.MethodGet, "/api/subscription-center/assistant/runs", ""},
		{http.MethodGet, "/api/subscription-center/assistant/audits", ""},
		{http.MethodGet, "/api/subscription-center/assistant/fingerprints", ""},
		{http.MethodGet, "/api/subscription-center/assistant/snapshots", ""},
		{http.MethodPost, "/api/subscription-center/assistant/reset", `{"scope":"audits"}`},
	} {
		var rdr *bytes.Buffer
		if ep.payload != "" {
			rdr = bytes.NewBufferString(ep.payload)
		} else {
			rdr = &bytes.Buffer{}
		}
		rq := httptest.NewRequest(ep.method, ep.path, rdr)
		rc := httptest.NewRecorder()
		h.ServeHTTP(rc, rq)
		if rc.Code != http.StatusOK {
			t.Fatalf("%s %s status=%d body=%s", ep.method, ep.path, rc.Code, rc.Body.String())
		}
	}
}
