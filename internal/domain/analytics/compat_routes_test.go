package analytics

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	_ "modernc.org/sqlite"
)

func setupCompatPlaybackDB(t *testing.T, now time.Time) *sql.DB {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "playback.db")
	pdb, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open playback db: %v", err)
	}
	t.Cleanup(func() { _ = pdb.Close() })

	_, err = pdb.Exec(`
		CREATE TABLE PlaybackActivity (
			DateCreated TEXT NOT NULL,
			UserId TEXT,
			UserName TEXT,
			ItemId TEXT,
			ItemName TEXT,
			ItemType TEXT,
			Client TEXT,
			DeviceName TEXT,
			PlayDuration INTEGER,
			RemoteEndPoint TEXT,
			Width INTEGER,
			Height INTEGER,
			VideoCodec TEXT,
			VideoRange TEXT
		)
	`)
	if err != nil {
		t.Fatalf("create PlaybackActivity: %v", err)
	}

	today := now.UTC().Format("2006-01-02")
	yesterday := now.UTC().AddDate(0, 0, -1).Format("2006-01-02")
	twoDaysAgo := now.UTC().AddDate(0, 0, -2).Format("2006-01-02")
	prevMonth := now.UTC().AddDate(0, -1, 0).Format("2006-01-02")

	rows := []struct {
		dt, uid, uname, iid, iname, itype, cli, dev string
		dur                                         int64
		w, h                                        int
		codec, vrange                               string
	}{
		// Today plays (2 users, 3 plays) + late night + loyal item (3x)
		{today + " 02:30:00", "u1", "Alice", "m1", "Dune: Part Two", "Movie", "Infuse", "Apple TV", 5400, 3840, 2160, "hevc", "Dolby Vision"},
		{today + " 03:10:00", "u1", "Alice", "m1", "Dune: Part Two", "Movie", "Emby Web", "Chrome", 1800, 3840, 2160, "hevc", "Dolby Vision"},
		{today + " 14:00:00", "u2", "Bob", "m2", "Old Classic", "Movie", "BadApp", "Android TV", 3600, 720, 480, "h264", "SDR"},
		// Yesterday + 2 days ago for 3-day streak + night badge (5 night plays for u1)
		{yesterday + " 02:45:00", "u1", "Alice", "m1", "Dune: Part Two", "Movie", "Emby iOS", "iPhone", 3600, 3840, 2160, "hevc", "Dolby Vision"},
		{yesterday + " 03:15:00", "u1", "Alice", "ep1", "Severance - S01E01", "Episode", "Infuse", "Apple TV", 2700, 1920, 1080, "h264", "SDR"},
		{twoDaysAgo + " 04:00:00", "u1", "Alice", "ep2", "Severance - S01E02", "Episode", "Infuse", "Apple TV", 2700, 1920, 1080, "h264", "SDR"},
		// Previous month for monthly_stats
		{prevMonth + " 20:00:00", "u1", "Alice", "m3", "Interstellar", "Movie", "Infuse", "Apple TV", 7200, 1920, 1080, "av1", "HDR10"},
	}

	for _, r := range rows {
		if _, err := pdb.Exec(`
			INSERT INTO PlaybackActivity (DateCreated, UserId, UserName, ItemId, ItemName, ItemType, Client, DeviceName, PlayDuration, RemoteEndPoint, Width, Height, VideoCodec, VideoRange)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, '', ?, ?, ?, ?)`,
			r.dt, r.uid, r.uname, r.iid, r.iname, r.itype, r.cli, r.dev, r.dur, r.w, r.h, r.codec, r.vrange,
		); err != nil {
			t.Fatalf("insert PlaybackActivity: %v", err)
		}
	}
	return pdb
}

func setupCompatMediaHubDB(t *testing.T) *sql.DB {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "mediahub.db")
	mdb, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open mediahub db: %v", err)
	}
	t.Cleanup(func() { _ = mdb.Close() })
	return mdb
}

func newTestCompatRouter(t *testing.T, withDB bool, principalFn func(*http.Request) (string, bool)) (*Service, chi.Router, time.Time) {
	t.Helper()
	fixedNow := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)

	emby := &fakeEmbyProvider{
		counts: LibraryCounts{
			Movies:     120,
			Series:     35,
			Episodes:   800,
			TotalItems: 955,
			Libraries: []LibraryInfo{
				{ID: "lib-mov", Name: "Movies", Type: "movies", ItemCount: 120},
				{ID: "lib-tv", Name: "TV Shows", Type: "tvshows", ItemCount: 35},
			},
		},
		sessions: []ActiveSession{
			{
				SessionID:  "s1",
				UserID:     "u2",
				UserName:   "Bob",
				Client:     "BadApp",
				DeviceName: "Android TV",
				ItemID:     "m2",
				ItemName:   "Old Classic",
				ItemType:   "Movie",
			},
		},
		recent: []RecentMediaItem{
			{ID: "m1", Name: "Dune: Part Two", Type: "Movie", Year: 2024, DateAdded: fixedNow.Format(time.RFC3339)},
		},
	}

	opts := []Option{
		WithClock(func() time.Time { return fixedNow }),
		WithEmbyProvider(emby),
	}
	if withDB {
		pdb := setupCompatPlaybackDB(t, fixedNow)
		pr := NewSQLitePlaybackReader(pdb)
		pr.now = func() time.Time { return fixedNow }
		mdb := setupCompatMediaHubDB(t)
		opts = append(opts, WithPlaybackReader(pr), WithDB(mdb, mdb))
	}
	if principalFn != nil {
		opts = append(opts, WithPrincipalResolver(principalFn))
	}

	svc := NewService(opts...)
	r := chi.NewRouter()
	svc.MountRoutes(r)
	return svc, r, fixedNow
}

func doJSONReq(t *testing.T, h http.Handler, method, target string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatalf("encode body: %v", err)
		}
	}
	req := httptest.NewRequest(method, target, &buf)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestAnalyticsCompatEndpointsSQLite(t *testing.T) {
	_, r, _ := newTestCompatRouter(t, true, nil)

	// 1. GET /api/history/stats
	rec := doJSONReq(t, r, http.MethodGet, "/api/history/stats", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("history/stats status=%d body=%s", rec.Code, rec.Body.String())
	}
	var histStats struct {
		Status string           `json:"status"`
		Data   HistoryStatsData `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &histStats); err != nil {
		t.Fatalf("decode history/stats: %v", err)
	}
	if histStats.Status != "success" || histStats.Data.TodayCount != 3 || histStats.Data.ActiveUsers != 2 || histStats.Data.TotalCount != 7 {
		t.Fatalf("unexpected history/stats: %+v", histStats)
	}
	if histStats.Data.TodayDuration != "3.0小时" {
		t.Fatalf("expected today_duration 3.0小时, got %q", histStats.Data.TodayDuration)
	}

	// 2. GET /api/stats/monthly_stats
	rec = doJSONReq(t, r, http.MethodGet, "/api/stats/monthly_stats?user_id=u1", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("monthly_stats status=%d", rec.Code)
	}
	var monthly struct {
		Status string           `json:"status"`
		Data   map[string]int64 `json:"data"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &monthly)
	if monthly.Status != "success" || monthly.Data["2026-12"] != 16200 || monthly.Data["2026-11"] != 7200 {
		t.Fatalf("unexpected monthly_stats: %+v", monthly)
	}

	// 3. GET /api/stats/user_details
	rec = doJSONReq(t, r, http.MethodGet, "/api/stats/user_details?user_id=u1", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("user_details status=%d", rec.Code)
	}
	var userDet struct {
		Status string          `json:"status"`
		Data   UserDetailsData `json:"data"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &userDet)
	if userDet.Status != "success" || userDet.Data.Overview.TotalPlays != 6 || userDet.Data.Preference.MoviePlays != 4 || userDet.Data.Preference.EpisodePlays != 2 {
		t.Fatalf("unexpected user_details: %+v", userDet.Data)
	}
	if userDet.Data.TopFav == nil || userDet.Data.TopFav.ItemName != "Dune: Part Two" || userDet.Data.TopFav.Count != 3 {
		t.Fatalf("unexpected top_fav: %+v", userDet.Data.TopFav)
	}
	if len(userDet.Data.Hourly) != 24 || len(userDet.Data.Devices) == 0 || len(userDet.Data.Clients) == 0 || len(userDet.Data.Logs) != 6 {
		t.Fatalf("unexpected user_details breakdown: hourly=%d dev=%d cli=%d logs=%d", len(userDet.Data.Hourly), len(userDet.Data.Devices), len(userDet.Data.Clients), len(userDet.Data.Logs))
	}

	// 4. GET /api/stats/badges
	rec = doJSONReq(t, r, http.MethodGet, "/api/stats/badges?user_id=u1", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("badges status=%d", rec.Code)
	}
	var badgesResp struct {
		Status string          `json:"status"`
		Data   []UserBadgeItem `json:"data"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &badgesResp)
	if badgesResp.Status != "success" {
		t.Fatalf("badges failed: %s", rec.Body.String())
	}
	badgeIDs := map[string]bool{}
	for _, b := range badgesResp.Data {
		badgeIDs[b.ID] = true
	}
	// u1 has 5 night plays (02..04), 3 distinct clients, and 3 plays of Dune: Part Two
	for _, want := range []string{"night", "device", "loyal"} {
		if !badgeIDs[want] {
			t.Fatalf("expected badge %q in %+v", want, badgesResp.Data)
		}
	}

	// 5. GET /api/stats/item_detail
	rec = doJSONReq(t, r, http.MethodGet, "/api/stats/item_detail?item_id=m1&item_name=Dune%3A%20Part%20Two", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("item_detail status=%d body=%s", rec.Code, rec.Body.String())
	}
	var itemDet struct {
		Status string         `json:"status"`
		Data   ItemDetailData `json:"data"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &itemDet)
	if itemDet.Status != "success" || itemDet.Data.Stats.TotalPlays != 3 || itemDet.Data.ItemInfo.ProductionYear != 2024 || len(itemDet.Data.TopUsers) != 1 {
		t.Fatalf("unexpected item_detail: %+v", itemDet.Data)
	}
	// Invalid item_id returns 400
	recBad := doJSONReq(t, r, http.MethodGet, "/api/stats/item_detail", nil)
	if recBad.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for empty item_detail, got %d", recBad.Code)
	}

	// 6. GET /api/stats/library_details
	rec = doJSONReq(t, r, http.MethodGet, "/api/stats/library_details", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("library_details status=%d", rec.Code)
	}
	var libDet struct {
		Status string              `json:"status"`
		Data   []LibraryDetailItem `json:"data"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &libDet)
	if libDet.Status != "success" || len(libDet.Data) != 2 || libDet.Data[0].LegacyID != "lib-mov" || libDet.Data[0].LegacyCount != 120 {
		t.Fatalf("unexpected library_details: %+v", libDet)
	}

	// 7. GET /api/stats/poster_data
	rec = doJSONReq(t, r, http.MethodGet, "/api/stats/poster_data?user_id=u1&period=week", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("poster_data status=%d body=%s", rec.Code, rec.Body.String())
	}
	var poster struct {
		Status string            `json:"status"`
		Data   PosterDataPayload `json:"data"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &poster)
	if poster.Status != "success" || poster.Data.Plays != 5 || poster.Data.StreakDays != 3 || len(poster.Data.TopList) == 0 {
		t.Fatalf("unexpected poster_data: %+v", poster.Data)
	}
	if poster.Data.MoodData.BingeDay == nil || poster.Data.MoodData.LateNight == nil {
		t.Fatalf("expected binge_day and late_night in poster_data mood_data: %+v", poster.Data.MoodData)
	}
}

func TestAnalyticsCompatNonAdminScoping(t *testing.T) {
	_, r, _ := newTestCompatRouter(t, true, func(_ *http.Request) (string, bool) {
		return "u2", false
	})

	// Non-admin requesting ?user_id=u1 must strictly receive only u2's data (1 play)
	rec := doJSONReq(t, r, http.MethodGet, "/api/stats/user_details?user_id=u1", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("user_details status=%d", rec.Code)
	}
	var userDet struct {
		Status string          `json:"status"`
		Data   UserDetailsData `json:"data"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &userDet)
	if userDet.Data.Overview.TotalPlays != 1 {
		t.Fatalf("expected non-admin scoped to u2 (1 play), got %d", userDet.Data.Overview.TotalPlays)
	}
}

func TestClientsAndInsightCompatLifecycleSQLite(t *testing.T) {
	_, r, _ := newTestCompatRouter(t, true, nil)

	// --- P1:clients ---
	// 1. Add blacklist
	rec := doJSONReq(t, r, http.MethodPost, "/api/clients/blacklist", map[string]string{"app_name": "BadApp"})
	if rec.Code != http.StatusOK {
		t.Fatalf("add blacklist status=%d", rec.Code)
	}
	var resp map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &resp)
	if resp["status"] != "success" {
		t.Fatalf("add blacklist failed: %v", resp)
	}

	// Duplicate returns status=error cleanly
	recDup := doJSONReq(t, r, http.MethodPost, "/api/clients/blacklist", map[string]string{"app_name": "BadApp"})
	var dupResp map[string]any
	_ = json.Unmarshal(recDup.Body.Bytes(), &dupResp)
	if dupResp["status"] != "error" {
		t.Fatalf("expected duplicate error, got %v", dupResp)
	}

	// 2. GET /api/clients/blacklist
	rec = doJSONReq(t, r, http.MethodGet, "/api/clients/blacklist", nil)
	var blResp struct {
		Status string                `json:"status"`
		Data   []ClientBlacklistItem `json:"data"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &blResp)
	if blResp.Status != "success" || len(blResp.Data) != 1 || blResp.Data[0].AppName != "BadApp" {
		t.Fatalf("unexpected blacklist: %+v", blResp)
	}

	// 3. GET /api/clients/data (BadApp must be marked is_blocked=true)
	rec = doJSONReq(t, r, http.MethodGet, "/api/clients/data", nil)
	var cliData struct {
		Status  string             `json:"status"`
		Devices []ClientDeviceItem `json:"devices"`
		Charts  ClientCharts       `json:"charts"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &cliData)
	if cliData.Status != "success" || len(cliData.Devices) == 0 || len(cliData.Charts.Pie.Labels) == 0 || len(cliData.Charts.Bar.Labels) == 0 {
		t.Fatalf("unexpected clients/data: %+v", cliData)
	}
	foundBlocked := false
	for _, d := range cliData.Devices {
		if d.AppName == "BadApp" && d.IsBlocked && d.IsActive {
			foundBlocked = true
		}
	}
	if !foundBlocked {
		t.Fatalf("expected active BadApp device to be marked is_blocked=true: %+v", cliData.Devices)
	}

	// 4. POST /api/clients/execute_block (should block BadApp)
	rec = doJSONReq(t, r, http.MethodPost, "/api/clients/execute_block", nil)
	var blockResp struct {
		Status           string `json:"status"`
		BlockedCount     int    `json:"blocked_count"`
		WhitelistSkipped int    `json:"whitelist_skipped"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &blockResp)
	if blockResp.Status != "success" || blockResp.BlockedCount != 1 || blockResp.WhitelistSkipped != 0 {
		t.Fatalf("unexpected execute_block: %+v", blockResp)
	}

	// 5. POST /api/clients/whitelist (whitelist Bob u2)
	rec = doJSONReq(t, r, http.MethodPost, "/api/clients/whitelist", map[string]string{"user_id": "u2", "user_name": "Bob"})
	var wlAdd map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &wlAdd)
	if wlAdd["status"] != "success" {
		t.Fatalf("add whitelist failed: %v", wlAdd)
	}
	_ = doJSONReq(t, r, http.MethodPost, "/api/clients/whitelist", map[string]string{"user_id": "u3", "user_name": "Carol"})

	// 6. GET /api/clients/whitelist
	rec = doJSONReq(t, r, http.MethodGet, "/api/clients/whitelist", nil)
	var wlResp struct {
		Status string                `json:"status"`
		Data   []ClientWhitelistItem `json:"data"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &wlResp)
	if wlResp.Status != "success" || len(wlResp.Data) != 2 {
		t.Fatalf("unexpected whitelist: %+v", wlResp)
	}

	// Now execute_block should skip Bob via whitelist
	rec = doJSONReq(t, r, http.MethodPost, "/api/clients/execute_block", nil)
	_ = json.Unmarshal(rec.Body.Bytes(), &blockResp)
	if blockResp.BlockedCount != 0 || blockResp.WhitelistSkipped != 1 {
		t.Fatalf("expected whitelisted skip, got %+v", blockResp)
	}

	// 7. DELETE /api/clients/whitelist/{id}
	rec = doJSONReq(t, r, http.MethodDelete, "/api/clients/whitelist/u3", nil)
	_ = json.Unmarshal(rec.Body.Bytes(), &resp)
	if resp["status"] != "success" {
		t.Fatalf("delete whitelist failed: %v", resp)
	}

	// 8. POST /api/clients/whitelist/batch-delete
	rec = doJSONReq(t, r, http.MethodPost, "/api/clients/whitelist/batch-delete", map[string]any{"user_ids": []string{"u2"}})
	_ = json.Unmarshal(rec.Body.Bytes(), &resp)
	if resp["status"] != "success" || resp["deleted_count"].(float64) != 1 {
		t.Fatalf("batch-delete whitelist failed: %v", resp)
	}

	// 9. DELETE /api/clients/blacklist/{id}
	rec = doJSONReq(t, r, http.MethodDelete, "/api/clients/blacklist/BadApp", nil)
	_ = json.Unmarshal(rec.Body.Bytes(), &resp)
	if resp["status"] != "success" {
		t.Fatalf("delete blacklist failed: %v", resp)
	}

	// --- P2:insight ---
	// 1. GET /api/insight/quality (3 movies: m1 4K/DV/HEVC, m2 SD/SDR/H264, m3 1080p/HDR10/AV1)
	rec = doJSONReq(t, r, http.MethodGet, "/api/insight/quality", nil)
	var qualResp struct {
		Status string `json:"status"`
		Data   struct {
			TotalCount  int                  `json:"total_count"`
			ScanTimeStr string               `json:"scan_time_str"`
			Movies      InsightQualityMovies `json:"movies"`
		} `json:"data"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &qualResp)
	if qualResp.Status != "success" || qualResp.Data.TotalCount != 3 ||
		len(qualResp.Data.Movies.K4) != 1 || len(qualResp.Data.Movies.P1080) != 1 || len(qualResp.Data.Movies.SD) != 1 ||
		len(qualResp.Data.Movies.DolbyVision) != 1 || len(qualResp.Data.Movies.HDR10) != 1 || len(qualResp.Data.Movies.AV1) != 1 {
		t.Fatalf("unexpected insight/quality: %+v", qualResp.Data)
	}

	// 2. POST /api/insight/ignore_batch (ignore SD movie m2)
	rec = doJSONReq(t, r, http.MethodPost, "/api/insight/ignore_batch", map[string]any{
		"items": []map[string]string{{"item_id": "m2", "item_name": "Old Classic"}},
	})
	_ = json.Unmarshal(rec.Body.Bytes(), &resp)
	if resp["status"] != "success" || resp["count"].(float64) != 1 {
		t.Fatalf("ignore_batch failed: %v", resp)
	}

	// 3. GET /api/insight/ignores
	rec = doJSONReq(t, r, http.MethodGet, "/api/insight/ignores", nil)
	var ignResp struct {
		Status string              `json:"status"`
		Data   []InsightIgnoreItem `json:"data"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &ignResp)
	if ignResp.Status != "success" || len(ignResp.Data) != 1 || ignResp.Data[0].ItemID != "m2" {
		t.Fatalf("unexpected insight/ignores: %+v", ignResp)
	}

	// Quality scan now excludes m2
	rec = doJSONReq(t, r, http.MethodGet, "/api/insight/quality", nil)
	_ = json.Unmarshal(rec.Body.Bytes(), &qualResp)
	if qualResp.Data.TotalCount != 2 || len(qualResp.Data.Movies.SD) != 0 {
		t.Fatalf("expected m2 excluded after ignore, got %+v", qualResp.Data)
	}

	// 4. POST /api/insight/unignore_batch
	rec = doJSONReq(t, r, http.MethodPost, "/api/insight/unignore_batch", map[string]any{
		"item_ids": []string{"m2"},
	})
	_ = json.Unmarshal(rec.Body.Bytes(), &resp)
	if resp["status"] != "success" || resp["count"].(float64) != 1 {
		t.Fatalf("unignore_batch failed: %v", resp)
	}

	// Quality scan restores m2
	rec = doJSONReq(t, r, http.MethodGet, "/api/insight/quality", nil)
	_ = json.Unmarshal(rec.Body.Bytes(), &qualResp)
	if qualResp.Data.TotalCount != 3 || len(qualResp.Data.Movies.SD) != 1 {
		t.Fatalf("expected m2 restored after unignore, got %+v", qualResp.Data)
	}
}

func TestCompatRoutesNilDBFallback(t *testing.T) {
	_, r, _ := newTestCompatRouter(t, false, nil)

	// Verify all read endpoints gracefully return 200 status=success with nil DB/playback
	readPaths := []string{
		"/api/history/stats",
		"/api/stats/badges",
		"/api/stats/item_detail?item_id=x1",
		"/api/stats/library_details",
		"/api/stats/monthly_stats",
		"/api/stats/poster_data",
		"/api/stats/user_details",
		"/api/clients/data",
		"/api/clients/blacklist",
		"/api/clients/whitelist",
		"/api/insight/ignores",
		"/api/insight/quality",
	}
	for _, p := range readPaths {
		rec := doJSONReq(t, r, http.MethodGet, p, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s with nil DB returned %d body=%s", p, rec.Code, rec.Body.String())
		}
		var env map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil || env["status"] != "success" {
			t.Fatalf("GET %s expected status=success, got %s", p, rec.Body.String())
		}
	}

	// Verify in-memory write fallback works for blacklist, whitelist, and insight ignores
	if rec := doJSONReq(t, r, http.MethodPost, "/api/clients/blacklist", map[string]string{"app_name": "MemApp"}); rec.Code != http.StatusOK {
		t.Fatalf("in-memory add blacklist failed: %d", rec.Code)
	}
	if rec := doJSONReq(t, r, http.MethodDelete, "/api/clients/blacklist/MemApp", nil); rec.Code != http.StatusOK {
		t.Fatalf("in-memory delete blacklist failed: %d", rec.Code)
	}
	if rec := doJSONReq(t, r, http.MethodPost, "/api/clients/whitelist", map[string]string{"user_id": "mu1", "user_name": "MemUser"}); rec.Code != http.StatusOK {
		t.Fatalf("in-memory add whitelist failed: %d", rec.Code)
	}
	if rec := doJSONReq(t, r, http.MethodPost, "/api/clients/whitelist/batch-delete", map[string]any{"user_ids": []string{"mu1"}}); rec.Code != http.StatusOK {
		t.Fatalf("in-memory batch-delete whitelist failed: %d", rec.Code)
	}
	if rec := doJSONReq(t, r, http.MethodPost, "/api/insight/ignore_batch", map[string]any{"items": []map[string]string{{"item_id": "mi1", "item_name": "MemMovie"}}}); rec.Code != http.StatusOK {
		t.Fatalf("in-memory ignore_batch failed: %d", rec.Code)
	}
	if rec := doJSONReq(t, r, http.MethodPost, "/api/insight/unignore_batch", map[string]any{"item_ids": []string{"mi1"}}); rec.Code != http.StatusOK {
		t.Fatalf("in-memory unignore_batch failed: %d", rec.Code)
	}

	// Suppress unused context import check if needed
	_ = context.Background()
}

func TestInsightQualityCompactAndIgnoreHook(t *testing.T) {
	svc, r, _ := newTestCompatRouter(t, true, nil)
	hookCalls := 0
	svc.SetOnInsightIgnoreChanged(func() { hookCalls++ })

	// Dashboard widget contract: GET /api/insight/quality?compact=1
	rec := doJSONReq(t, r, http.MethodGet, "/api/insight/quality?compact=1", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/insight/quality?compact=1 status=%d body=%s", rec.Code, rec.Body.String())
	}
	var compactResp struct {
		Status string `json:"status"`
		Data   struct {
			TotalCount  int            `json:"total_count"`
			ScanTimeStr string         `json:"scan_time_str"`
			Counts      map[string]int `json:"counts"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &compactResp); err != nil {
		t.Fatalf("decode compact quality response: %v", err)
	}
	if compactResp.Status != "success" || compactResp.Data.TotalCount != 3 || compactResp.Data.ScanTimeStr == "" {
		t.Fatalf("unexpected compact quality envelope: %+v", compactResp)
	}
	if compactResp.Data.Counts["4k"] != 1 || compactResp.Data.Counts["1080p"] != 1 || compactResp.Data.Counts["sd"] != 1 ||
		compactResp.Data.Counts["hevc"] != 1 || compactResp.Data.Counts["h264"] != 1 || compactResp.Data.Counts["av1"] != 1 {
		t.Fatalf("unexpected compact counts: %+v", compactResp.Data.Counts)
	}

	// Mutating ignores via /api/insight/* must trigger the refiner cache invalidation hook.
	if rec := doJSONReq(t, r, http.MethodPost, "/api/insight/ignore_batch", map[string]any{
		"items": []map[string]string{{"item_id": "m2", "item_name": "Old Classic"}},
	}); rec.Code != http.StatusOK {
		t.Fatalf("ignore_batch status=%d", rec.Code)
	}
	if hookCalls != 1 {
		t.Fatalf("expected hook called once on ignore_batch, got %d", hookCalls)
	}
	if rec := doJSONReq(t, r, http.MethodPost, "/api/insight/unignore_batch", map[string]any{
		"item_ids": []string{"m2"},
	}); rec.Code != http.StatusOK {
		t.Fatalf("unignore_batch status=%d", rec.Code)
	}
	if hookCalls != 2 {
		t.Fatalf("expected hook called twice after unignore_batch, got %d", hookCalls)
	}

	// Chunked SQLite batch restore must handle >1100 IDs without hitting SQLite variable limits.
	const bulkCount = 1150
	bulkItems := make([]map[string]string, bulkCount)
	bulkIDs := make([]string, bulkCount)
	for i := 0; i < bulkCount; i++ {
		id := fmt.Sprintf("bulk-ig-%04d", i)
		bulkItems[i] = map[string]string{"item_id": id, "item_name": "Bulk " + id}
		bulkIDs[i] = id
	}
	if rec := doJSONReq(t, r, http.MethodPost, "/api/insight/ignore_batch", map[string]any{"items": bulkItems}); rec.Code != http.StatusOK {
		t.Fatalf("bulk ignore_batch status=%d body=%s", rec.Code, rec.Body.String())
	}
	recBulkUn := doJSONReq(t, r, http.MethodPost, "/api/insight/unignore_batch", map[string]any{"item_ids": bulkIDs})
	if recBulkUn.Code != http.StatusOK {
		t.Fatalf("bulk unignore_batch status=%d body=%s", recBulkUn.Code, recBulkUn.Body.String())
	}
	var bulkResp struct {
		Status string `json:"status"`
		Count  int    `json:"count"`
	}
	if err := json.Unmarshal(recBulkUn.Body.Bytes(), &bulkResp); err != nil {
		t.Fatalf("decode bulk unignore response: %v", err)
	}
	if bulkResp.Status != "success" || bulkResp.Count != bulkCount {
		t.Fatalf("bulk unignore got %+v want count=%d", bulkResp, bulkCount)
	}
}
