package web

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	_ "modernc.org/sqlite"

	"mediahub-go/internal/domain/analytics"
	"mediahub-go/internal/gateway/emby"
	"mediahub-go/internal/platform/playback"
)

// TestRecentActivityProductionChainResolvesUsername exercises the exact
// production data path for the 「全站最近播放」 widget:
//
//	Emby playback snapshot (UserName blank, no UserList)
//	  -> playback.PlaybackReader (SQL falls back to raw UserId)
//	  -> PlaybackAnalyticsAdapter
//	  -> analytics.Service.GetRecentHistory (resolves via Emby /Users)
//	  -> GET /api/stats/recent
//
// Before the fix the widget rendered the raw 32-hex user ID under each poster.
func TestRecentActivityProductionChainResolvesUsername(t *testing.T) {
	dir := t.TempDir()
	snapPath := filepath.Join(dir, "playback-reporting.snapshot.db")
	conn, err := sql.Open("sqlite", snapPath)
	if err != nil {
		t.Fatalf("open snapshot db: %v", err)
	}
	if _, err := conn.Exec(`
		CREATE TABLE PlaybackActivity (
			DateCreated TEXT, UserId TEXT, UserName TEXT, ItemId TEXT, ItemType TEXT,
			ItemName TEXT, PlaybackMethod TEXT, ClientName TEXT, DeviceName TEXT,
			PlayDuration INTEGER, RemoteAddress TEXT
		);
		INSERT INTO PlaybackActivity (DateCreated, UserId, UserName, ItemId, ItemType, ItemName, PlaybackMethod, ClientName, DeviceName, PlayDuration, RemoteAddress)
		VALUES ('2026-12-17 09:00:00', 'd7cd3674abea439aaf2e5f9870e47dbd', '', 'm1', 'Movie', 'Dune', 'DirectPlay', 'Infuse', 'Apple TV', 3600, '10.0.0.1');
	`); err != nil {
		_ = conn.Close()
		t.Fatalf("seed snapshot: %v", err)
	}
	_ = conn.Close()

	embySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/Users":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"Id": "d7cd3674abea439aaf2e5f9870e47dbd", "Name": "ikirito"},
			})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{})
		}
	}))
	defer embySrv.Close()
	embyClient, err := emby.NewClientWithOptions(emby.Options{
		BaseURL:    embySrv.URL,
		APIKey:     "test-key",
		HTTPClient: embySrv.Client(),
	})
	if err != nil {
		t.Fatalf("emby client: %v", err)
	}

	reader := playback.NewPlaybackReader(playback.ReaderConfig{SnapshotPath: snapPath})
	defer reader.Close()

	svc := analytics.NewService(
		analytics.WithEmbyProvider(NewEmbyAnalyticsAdapter(embyClient)),
		analytics.WithPlaybackReader(NewPlaybackAnalyticsAdapter(reader)),
		analytics.WithClock(func() time.Time { return time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC) }),
	)
	r := chi.NewRouter()
	svc.MountRoutes(r)

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/stats/recent?user_id=all", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var payload struct {
		Status string `json:"status"`
		Data   []struct {
			UserID   string `json:"UserId"`
			User     string `json:"User"`
			UserName string `json:"UserName"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if payload.Status != "success" || len(payload.Data) != 1 {
		t.Fatalf("unexpected payload: %s", rec.Body.String())
	}
	row := payload.Data[0]
	if row.UserName != "ikirito" || row.User != "ikirito" {
		t.Fatalf("expected resolved username, got %+v", row)
	}
	if row.UserID != "d7cd3674abea439aaf2e5f9870e47dbd" {
		t.Fatalf("UserId should stay the raw ID, got %q", row.UserID)
	}
}
