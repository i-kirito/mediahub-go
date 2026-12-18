package library

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
)

// slowEmby blocks ListItems until released, keeping an in-flight refiner scan
// observable for the single-flight tests. A closed release channel unblocks
// subsequent calls immediately, so restarts after completion work too.
type slowEmby struct {
	fakeEmby
	release chan struct{}
	items   []EmbyMediaItem
}

func (e *slowEmby) ListItems(_ context.Context, _ EmbyItemQuery) ([]EmbyMediaItem, error) {
	<-e.release
	return e.items, nil
}

// TestRefinerScanStartSingleFlight covers POST /api/refiner/scan/start
// (legacy refiner_engine "Start Scan"): the frontend starts a scan and polls
// scan/status; a second start while running must 400 with "进行中" in the
// message, and the status payload must carry the progress fields the
// dashboard reads (is_scanning/progress/scanned_count/total_count).
func TestRefinerScanStartSingleFlight(t *testing.T) {
	mgr := openTestDB(t)
	emby := &slowEmby{
		fakeEmby: fakeEmby{configured: true},
		release:  make(chan struct{}),
		items: []EmbyMediaItem{
			{ID: "m1", Name: "Movie One", Type: "Movie", LibraryID: "lib-1", LibraryName: "Movies", ProviderIDs: map[string]string{"Tmdb": "1"}},
			{ID: "m2", Name: "Movie Two", Type: "Movie", LibraryID: "lib-1", LibraryName: "Movies"},
		},
	}
	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		WithEmbyClient(emby),
	)
	router := chi.NewRouter()
	svc.MountRoutes(router)

	type statusData struct {
		IsScanning   bool `json:"is_scanning"`
		ScannedCount int  `json:"scanned_count"`
		TotalCount   int  `json:"total_count"`
		Progress     int  `json:"progress"`
	}
	getStatus := func() statusData {
		t.Helper()
		rec := doJSONReq(t, router, http.MethodGet, "/api/refiner/scan/status", nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("scan/status status=%d body=%s", rec.Code, rec.Body.String())
		}
		var status struct {
			Status string     `json:"status"`
			Data   statusData `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &status); err != nil {
			t.Fatalf("decode status: %v", err)
		}
		if status.Status != "success" {
			t.Fatalf("status envelope: %s", rec.Body.String())
		}
		return status.Data
	}

	// Start scan -> accepted, running.
	rec := doJSONReq(t, router, http.MethodPost, "/api/refiner/scan/start", map[string]any{"excluded_libraries": []string{"Trash"}})
	if rec.Code != http.StatusOK {
		t.Fatalf("scan/start status=%d body=%s", rec.Code, rec.Body.String())
	}
	var start struct {
		Status string `json:"status"`
		Data   struct {
			IsScanning bool `json:"is_scanning"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &start); err != nil {
		t.Fatal(err)
	}
	if start.Status != "success" || !start.Data.IsScanning {
		t.Fatalf("unexpected start response: %s", rec.Body.String())
	}

	// Status while running.
	if d := getStatus(); !d.IsScanning {
		t.Fatalf("expected running status: %+v", d)
	}

	// Second start while running -> 400 with 进行中 (frontend special-case).
	rec = doJSONReq(t, router, http.MethodPost, "/api/refiner/scan/start", map[string]any{})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("double start status=%d want 400 body=%s", rec.Code, rec.Body.String())
	}
	var errBody struct {
		Message string `json:"message"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &errBody); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(errBody.Message, "进行中") {
		t.Fatalf("double-start message must contain 进行中: %q", errBody.Message)
	}

	// Release the scan; status must settle to complete with counts.
	close(emby.release)
	deadline := time.Now().Add(5 * time.Second)
	var done statusData
	for {
		done = getStatus()
		if !done.IsScanning {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("scan never completed: %+v", done)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if done.Progress != 100 || done.ScannedCount != 2 || done.TotalCount != 2 {
		t.Fatalf("completed status wrong: %+v", done)
	}

	// A fresh start after completion is accepted again (channel stays closed).
	rec = doJSONReq(t, router, http.MethodPost, "/api/refiner/scan/start", map[string]any{})
	if rec.Code != http.StatusOK {
		t.Fatalf("restart status=%d body=%s", rec.Code, rec.Body.String())
	}
	for i := 0; i < 100; i++ {
		if d := getStatus(); !d.IsScanning {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// TestRefinerScanStartEmbyUnconfigured verifies a scan cannot start without a
// configured Emby client (explicit error, not a silent success).
func TestRefinerScanStartEmbyUnconfigured(t *testing.T) {
	mgr := openTestDB(t)
	svc := NewService(WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer))
	router := chi.NewRouter()
	svc.MountRoutes(router)

	rec := doJSONReq(t, router, http.MethodPost, "/api/refiner/scan/start", map[string]any{})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("unconfigured status=%d want 400 body=%s", rec.Code, rec.Body.String())
	}
	var body struct {
		Status  string `json:"status"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Status != "error" || !strings.Contains(body.Message, "Emby") {
		t.Fatalf("unexpected error body: %s", rec.Body.String())
	}
}
