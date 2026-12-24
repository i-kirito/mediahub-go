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

func TestHistoryListSupportsArbitraryAdaptiveLimitAndPageSize(t *testing.T) {
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	const totalRecords = 35
	records := make([]PlaybackHistoryItem, 0, totalRecords)
	for i := 0; i < totalRecords; i++ {
		records = append(records, PlaybackHistoryItem{
			ID:             int64(i + 1),
			DateCreated:    now.Add(-time.Duration(i) * time.Minute).Format("2006-01-02 15:04:05"),
			UserID:         "u-synth-1",
			UserName:       "SynthViewer",
			ItemID:         "item-synth",
			ItemName:       "Synthetic Feature Film",
			ItemType:       "Movie",
			Client:         "SynthPlayer",
			DeviceName:     "SynthTV",
			PlayDuration:   1800,
			RemoteEndPoint: "192.0.2.10:8096",
		})
	}

	pb := &fakePlaybackReader{history: records}
	svc := NewService(WithPlaybackReader(pb), WithClock(func() time.Time { return now }))
	r := chi.NewRouter()
	svc.MountRoutes(r)

	cases := []struct {
		name           string
		query          string
		wantPage       int
		wantLimit      int
		wantTotalPages int
		wantCount      int
	}{
		{
			name:           "adaptive_min_8_page1",
			query:          "/api/history/list?page=1&limit=8&user_id=all",
			wantPage:       1,
			wantLimit:      8,
			wantTotalPages: 5,
			wantCount:      8,
		},
		{
			name:           "adaptive_13_page2",
			query:          "/api/history/list?page=2&limit=13&user_id=all",
			wantPage:       2,
			wantLimit:      13,
			wantTotalPages: 3,
			wantCount:      13,
		},
		{
			name:           "adaptive_13_last_partial_page3",
			query:          "/api/history/list?page=3&limit=13&user_id=all",
			wantPage:       3,
			wantLimit:      13,
			wantTotalPages: 3,
			wantCount:      9,
		},
		{
			name:           "page_size_alias_17_page3",
			query:          "/api/history/list?page=3&page_size=17&user_id=all",
			wantPage:       3,
			wantLimit:      17,
			wantTotalPages: 3,
			wantCount:      1,
		},
		{
			name:           "fixed_100_single_page",
			query:          "/api/history/list?page=1&limit=100&user_id=all",
			wantPage:       1,
			wantLimit:      100,
			wantTotalPages: 1,
			wantCount:      35,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, tc.query, nil))
			if rec.Code != http.StatusOK {
				t.Fatalf("GET %s = %d: %s", tc.query, rec.Code, rec.Body.String())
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
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
				t.Fatalf("decode %s: %v", tc.query, err)
			}
			if resp.Status != "success" {
				t.Fatalf("unexpected status %q", resp.Status)
			}
			if len(resp.Data) != tc.wantCount {
				t.Fatalf("len(data) = %d, want %d", len(resp.Data), tc.wantCount)
			}
			if resp.Pagination.Page != tc.wantPage ||
				resp.Pagination.Limit != tc.wantLimit ||
				resp.Pagination.Total != totalRecords ||
				resp.Pagination.TotalPages != tc.wantTotalPages {
				t.Fatalf("pagination = %+v, want page=%d limit=%d total=%d total_pages=%d",
					resp.Pagination, tc.wantPage, tc.wantLimit, totalRecords, tc.wantTotalPages)
			}
		})
	}
}
