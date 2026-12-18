package library

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/go-chi/chi/v5"
)

// TestDedupeResultsLegacyEnvelope guards the dedupe page contract
// (templates/dedupe.html): the endpoint must answer {success:true,
// data:{groupKey:[items]}, pagination:{page,page_size,total,total_pages}}
// with 0/1 numeric flags and 4K/1080P resolution labels, and must honour the
// page/page_size group pagination the page sends.
func TestDedupeResultsLegacyEnvelope(t *testing.T) {
	mgr := openTestDB(t)
	svc := NewService(WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer))
	if err := svc.EnsureSchema(context.Background()); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}
	ctx := context.Background()
	seed := func(groupKey, itemID, title, resolution string, doVi, recDel int) {
		if _, err := mgr.MediaHub.Writer.ExecContext(ctx, `
			INSERT INTO dedupe_results (group_key, tmdb_id, media_type, title, season_num, episode_num, item_id, file_name, file_path, resolution, bitrate, size_bytes, video_codec, audio_codec, has_hdr, has_dovi, has_chi_sub, has_ass_sub, score, is_recommended_del, is_exempt, classification, library_name, created_at)
			VALUES (?, '111', 'Movie', ?, 0, 0, ?, ?, ?, ?, 20000000, 8589934592, 'hevc', 'truehd', 0, ?, 0, 1, 80, ?, 0, 'same_dir_duplicate', 'Movies', '2026-12-01 10:00:00')`,
			groupKey, title, itemID, title+".mkv", "/movies/"+title+"/"+title+".mkv", resolution, doVi, recDel); err != nil {
			t.Fatalf("seed %s: %v", itemID, err)
		}
	}
	seed("movie:tmdb:111", "m-4k", "Interstellar 4K", "2160p", 1, 0)
	seed("movie:tmdb:111", "m-1080", "Interstellar 1080p", "1080p", 0, 1)
	seed("movie:tmdb:222", "m-other", "Inception", "720p", 0, 0)

	router := chi.NewRouter()
	svc.MountRoutes(router)

	// Page 1 of 2 (page_size=1 groups per page).
	rec := doJSONReq(t, router, http.MethodGet, "/api/dedupe/results?page=1&page_size=1", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var body struct {
		Status     string                      `json:"status"`
		Success    *bool                       `json:"success"`
		Data       map[string][]map[string]any `json:"data"`
		Pagination struct {
			Page       int `json:"page"`
			PageSize   int `json:"page_size"`
			Total      int `json:"total"`
			TotalPages int `json:"total_pages"`
		} `json:"pagination"`
		EmbyURL  *string `json:"emby_url"`
		ServerID *string `json:"server_id"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v (%s)", err, rec.Body.String())
	}
	if body.Status != "success" || body.Success == nil || !*body.Success {
		t.Fatalf("missing success envelope: %s", rec.Body.String())
	}
	if len(body.Data) != 1 {
		t.Fatalf("page 1 should carry 1 group, got %d: %v", len(body.Data), body.Data)
	}
	if body.Pagination.Page != 1 || body.Pagination.PageSize != 1 || body.Pagination.Total != 2 || body.Pagination.TotalPages != 2 {
		t.Fatalf("unexpected pagination: %+v", body.Pagination)
	}
	if body.EmbyURL == nil || body.ServerID == nil {
		t.Fatalf("emby_url/server_id must be present (empty strings ok): %s", rec.Body.String())
	}

	// The single group on page 1 must be the first-seeded one (group order is
	// deterministic by group_key in the store query) with legacy item shapes.
	var groupItems []map[string]any
	for _, items := range body.Data {
		groupItems = items
	}
	if len(groupItems) != 2 {
		t.Fatalf("expected 2 items in group, got %d", len(groupItems))
	}
	byResolution := map[string]map[string]any{}
	for _, it := range groupItems {
		res, _ := it["resolution"].(string)
		byResolution[res] = it
	}
	fourK, ok := byResolution["4K"]
	if !ok {
		t.Fatalf("2160p must map to 4K badge label: %v", byResolution)
	}
	if v, _ := fourK["has_dovi"].(float64); v != 1 {
		t.Fatalf("has_dovi must be numeric 1: %v", fourK["has_dovi"])
	}
	if _, ok := byResolution["1080P"]; !ok {
		t.Fatalf("1080p must map to 1080P badge label: %v", byResolution)
	}
	for _, it := range groupItems {
		for _, key := range []string{"is_exempt", "is_recommended_del", "has_ass_sub", "has_hdr", "has_chi_sub", "is_strm"} {
			if _, isNum := it[key].(float64); !isNum {
				t.Fatalf("flag %s must be numeric 0/1: %v", key, it[key])
			}
		}
		if it["item_id"] == nil || it["file_name"] == nil || it["size_bytes"] == nil {
			t.Fatalf("legacy item fields missing: %v", it)
		}
	}

	// Page 2 returns the other group.
	rec = doJSONReq(t, router, http.MethodGet, "/api/dedupe/results?page=2&page_size=1", nil)
	var page2 struct {
		Data       map[string][]map[string]any `json:"data"`
		Pagination struct {
			Page int `json:"page"`
		} `json:"pagination"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &page2); err != nil {
		t.Fatal(err)
	}
	if page2.Pagination.Page != 2 || len(page2.Data) != 1 {
		t.Fatalf("page 2 wrong: %+v data=%v", page2.Pagination, page2.Data)
	}
	if _, ok := page2.Data["movie:tmdb:222"]; !ok {
		t.Fatalf("page 2 should carry the second group: %v", page2.Data)
	}

	// Legacy limit/offset callers keep working (no page params).
	rec = doJSONReq(t, router, http.MethodGet, "/api/dedupe/results", nil)
	var legacy struct {
		Success *bool                       `json:"success"`
		Data    map[string][]map[string]any `json:"data"`
		Total   int                         `json:"total"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &legacy); err != nil {
		t.Fatal(err)
	}
	if legacy.Success == nil || !*legacy.Success || len(legacy.Data) != 2 || legacy.Total != 2 {
		t.Fatalf("default page wrong: %+v", legacy)
	}
}
