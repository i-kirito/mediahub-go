package analytics

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
)

func TestHistoryListReturnsLegacyDataPaginationShape(t *testing.T) {
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	pb := &fakePlaybackReader{
		history: []PlaybackHistoryItem{
			{ID: 1, DateCreated: "2026-12-15 11:00:00", UserID: "u1", UserName: "Alice", ItemID: "m1", ItemName: "Dune", ItemType: "Movie", Client: "Infuse", DeviceName: "Apple TV", PlayDuration: 120, RemoteEndPoint: "192.168.1.20:5555"},
			{ID: 2, DateCreated: "2026-12-15T10:30:00Z", UserID: "u2", UserName: "Bob", ItemID: "e1", ItemName: "Pilot", ItemType: "Episode", Client: "Emby Web", DeviceName: "Chrome", PlayDuration: 4000, RemoteEndPoint: "[2001:db8::1]:443"},
		},
	}
	svc := NewService(WithPlaybackReader(pb), WithClock(func() time.Time { return now }))
	r := chi.NewRouter()
	svc.MountRoutes(r)

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/history/list?page=1&limit=20&user_id=all&keyword=", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("history/list = %d: %s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Status     string           `json:"status"`
		Data       []map[string]any `json:"data"`
		Pagination struct {
			Page       int `json:"page"`
			Limit      int `json:"limit"`
			Total      int `json:"total"`
			TotalPages int `json:"total_pages"`
		} `json:"pagination"`
		Items []map[string]any `json:"items"`
		Total int              `json:"total"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode history/list: %v", err)
	}
	if resp.Status != "success" || len(resp.Data) != 2 || len(resp.Items) != 2 || resp.Total != 2 {
		t.Fatalf("unexpected history/list response: %s", rec.Body.String())
	}
	if resp.Pagination.Page != 1 || resp.Pagination.Limit != 20 || resp.Pagination.Total != 2 || resp.Pagination.TotalPages != 1 {
		t.Fatalf("unexpected pagination: %+v", resp.Pagination)
	}
	first := resp.Data[0]
	if first["UserId"] != "u1" || first["UserName"] != "Alice" || first["ItemId"] != "m1" || first["ItemName"] != "Dune" || first["IP"] != "192.168.1.20" || first["ClientName"] != "Infuse" || first["DateStr"] != "2026-12-15 11:00" || first["LocationStr"] != "-" {
		t.Fatalf("unexpected legacy history row: %v", first)
	}
	if first["DurationStr"] != "2分钟" {
		t.Fatalf("unexpected DurationStr: %v", first["DurationStr"])
	}
	if second := resp.Data[1]; second["DurationStr"] != "1.1小时" || second["IP"] != "2001:db8::1" {
		t.Fatalf("unexpected second legacy row: %v", second)
	}
}
