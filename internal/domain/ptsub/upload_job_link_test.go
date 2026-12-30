package ptsub

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/go-chi/chi/v5"

	"mediahub-go/internal/platform/db"
	"mediahub-go/migrations"
)

type countingUploadLookup struct {
	calls atomic.Int32
	data  map[string]UploadJobSummary
}

func (c *countingUploadLookup) BatchLatestUploadJobs(_ context.Context, infoHashes []string) (map[string]UploadJobSummary, error) {
	c.calls.Add(1)
	out := make(map[string]UploadJobSummary)
	for _, h := range infoHashes {
		if sum, ok := c.data[h]; ok {
			out[h] = sum
		}
	}
	return out, nil
}

func TestDispatchHistoryUploadJobBatchJoinAndBackwardCompat(t *testing.T) {
	ctx := context.Background()
	mgr, err := db.Open(ctx, db.Options{
		DataDir:             t.TempDir(),
		MediaHubMigrations:  migrations.MediaHubFS(),
		TelemetryMigrations: migrations.TelemetryFS(),
	})
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer mgr.Close()

	// Seed 3 pt_dispatch_history rows:
	// - Row 1: UPPERCASE hash matching multiple upload115_jobs (should match LATEST job)
	// - Row 2: lowercase hash with NO matching upload115_job (upload_job must be omitted/null)
	// - Row 3: empty hash (upload_job must be omitted/null)
	seedHistory := []struct {
		title string
		hash  string
	}{
		{"Dune.Part.Two.2024.2160p", "AA11BB22CC33DD44EE55FF6677889900AABBCCDD"},
		{"Unmatched.Movie.2025.1080p", "1111111111111111111111111111111111111111"},
		{"NoHash.DryRun.Item", ""},
	}
	for _, s := range seedHistory {
		if _, err := mgr.MediaHub.Writer.ExecContext(ctx, `
			INSERT INTO pt_dispatch_history (
				site_name, torrent_title, info_hash, size_bytes, dry_run, status, message, created_at
			) VALUES ('TestSite', ?, ?, 1048576, 0, 'pushed', 'ok', '2026-12-30T10:00:00Z')
		`, s.title, s.hash); err != nil {
			t.Fatalf("insert pt_dispatch_history: %v", err)
		}
	}

	// Seed TWO upload115_jobs for the same hash (lowercase) so we verify the LATEST job wins.
	if _, err := mgr.MediaHub.Writer.ExecContext(ctx, `
		INSERT INTO upload115_jobs (
			source_type, info_hash, title, media_type, target_path,
			file_count, completed_files, total_bytes, uploaded_bytes,
			speed_bps, current_file, upload_mode, status, error_message, duration_ms, created_at, finished_at
		) VALUES
		('qb', 'aa11bb22cc33dd44ee55ff6677889900aabbccdd', 'Dune.Part.Two.2024.2160p', 'movie', '/115转存/电影/Dune',
		 2, 1, 10000, 5000, 0, 'ep1.mkv', 'multipart', 'failed', 'old failure', 1200, '2026-12-30T10:05:00Z', '2026-12-30T10:06:00Z'),
		('qb', 'aa11bb22cc33dd44ee55ff6677889900aabbccdd', 'Dune.Part.Two.2024.2160p', 'movie', '/115转存/电影/Dune',
		 2, 1, 10000, 7500, 1250, 'Dune.2024.mkv', 'multipart', 'uploading', '', 3400, '2026-12-30T10:10:00Z', '')
	`); err != nil {
		t.Fatalf("insert upload115_jobs: %v", err)
	}

	// A. Verify direct SQLite single-batch fallback (no custom lookup injected).
	svcDB := NewService(WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer, []byte("test-secret-key")))
	rDB := chi.NewRouter()
	svcDB.MountRoutes(rDB)

	rec := httptest.NewRecorder()
	rDB.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/subscription-center/pt/history?page=1&page_size=20", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /pt/history HTTP %d: %s", rec.Code, rec.Body.String())
	}

	var rawResp struct {
		Status string           `json:"status"`
		Items  []map[string]any `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &rawResp); err != nil {
		t.Fatalf("decode raw response: %v", err)
	}
	if len(rawResp.Items) != 3 {
		t.Fatalf("expected 3 items, got %d", len(rawResp.Items))
	}

	var matchedRaw map[string]any
	for _, it := range rawResp.Items {
		switch it["torrent_title"] {
		case "Dune.Part.Two.2024.2160p":
			matchedRaw, _ = it["upload_job"].(map[string]any)
		default:
			if _, exists := it["upload_job"]; exists && it["upload_job"] != nil {
				t.Fatalf("expected unmatched row %q to omit upload_job, got %v", it["torrent_title"], it["upload_job"])
			}
		}
	}
	if matchedRaw == nil {
		t.Fatalf("expected Dune row to have upload_job attached, body=%s", rec.Body.String())
	}
	// Verify every required field on upload_job and that the LATEST job (id=2, uploading, 75%) won!
	if matchedRaw["status"] != "uploading" || matchedRaw["upload_mode"] != "multipart" ||
		matchedRaw["progress_percent"].(float64) != 75 ||
		int64(matchedRaw["uploaded_bytes"].(float64)) != 7500 ||
		int64(matchedRaw["total_bytes"].(float64)) != 10000 ||
		int64(matchedRaw["speed_bps"].(float64)) != 1250 ||
		int64(matchedRaw["eta_seconds"].(float64)) != 2 ||
		int(matchedRaw["file_count"].(float64)) != 2 ||
		int(matchedRaw["completed_files"].(float64)) != 1 ||
		matchedRaw["current_file"] != "Dune.2024.mkv" ||
		matchedRaw["target_path"] != "/115转存/电影/Dune" ||
		int64(matchedRaw["duration_ms"].(float64)) != 3400 {
		t.Fatalf("unexpected upload_job fields: %+v", matchedRaw)
	}
	for _, requiredKey := range []string{"id", "status", "upload_mode", "progress_percent", "uploaded_bytes", "total_bytes", "speed_bps", "eta_seconds", "file_count", "completed_files", "current_file", "target_path", "error_message", "duration_ms", "finished_at"} {
		if _, ok := matchedRaw[requiredKey]; !ok {
			t.Errorf("missing required upload_job key %q in %+v", requiredKey, matchedRaw)
		}
	}

	// B. Verify injected UploadJobLookup executes strictly ONCE per page (zero N+1).
	lookup := &countingUploadLookup{
		data: map[string]UploadJobSummary{
			"aa11bb22cc33dd44ee55ff6677889900aabbccdd": {
				ID:              99,
				Status:          "completed",
				UploadMode:      "rapid",
				ProgressPercent: 100,
				UploadedBytes:   10000,
				TotalBytes:      10000,
				FileCount:       2,
				CompletedFiles:  2,
				TargetPath:      "/115转存/电影/Dune",
				DurationMS:      150,
				FinishedAt:      "2026-12-30T10:12:00Z",
			},
		},
	}
	svcInjected := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer, []byte("test-secret-key")),
		WithUploadJobLookup(lookup),
	)
	listRes, err := svcInjected.ListHistory(ctx, HistoryFilter{Page: 1, PageSize: 20})
	if err != nil {
		t.Fatalf("ListHistory: %v", err)
	}
	if lookup.calls.Load() != 1 {
		t.Fatalf("expected exactly 1 batch lookup call (no N+1), got %d", lookup.calls.Load())
	}
	foundInjected := false
	for _, it := range listRes.Items {
		if it.TorrentTitle == "Dune.Part.Two.2024.2160p" && it.UploadJob != nil && it.UploadJob.ID == 99 && it.UploadJob.UploadMode == "rapid" {
			foundInjected = true
		}
	}
	if !foundInjected {
		t.Fatalf("expected injected UploadJobLookup result on matched item, got %+v", listRes.Items)
	}
}
