package web

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"testing"

	_ "modernc.org/sqlite"

	"mediahub-go/internal/domain/auth"
	"mediahub-go/internal/domain/plugins"
)

func TestFindTGCloudCandidate_RealSchemaAndStrictMatching(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer db.Close()

	// Exact production DDL: tg_channel_monitor_state has NO id column (PK is dedupe_key);
	// studio_tg_items has TEXT PRIMARY KEY and nullable share_key.
	_, err = db.Exec(`
		CREATE TABLE tg_channel_monitor_state (
			dedupe_key TEXT PRIMARY KEY,
			channel TEXT NOT NULL,
			message_id INTEGER NOT NULL DEFAULT 0,
			title TEXT NOT NULL DEFAULT '',
			tmdb_id TEXT NOT NULL DEFAULT '',
			season INTEGER NOT NULL DEFAULT 0,
			episode INTEGER NOT NULL DEFAULT 0,
			share_url TEXT NOT NULL DEFAULT '',
			match_kind TEXT NOT NULL DEFAULT '',
			status TEXT NOT NULL DEFAULT 'matched',
			dry_run INTEGER NOT NULL DEFAULT 1,
			detail_json TEXT NOT NULL DEFAULT '{}',
			created_at TEXT NOT NULL DEFAULT '',
			updated_at TEXT NOT NULL DEFAULT ''
		);
		CREATE TABLE studio_tg_items (
			id TEXT PRIMARY KEY,
			channel TEXT NOT NULL,
			message_id INTEGER NOT NULL,
			share_key TEXT,
			status TEXT NOT NULL DEFAULT 'pending',
			payload TEXT NOT NULL,
			created_at TEXT NOT NULL DEFAULT '',
			updated_at TEXT NOT NULL DEFAULT ''
		);
	`)
	if err != nil {
		t.Fatalf("create production DDL tables: %v", err)
	}

	// Row 1: studio_tg_items with NULL share_key and trailing Chinese punctuation in share_url.
	_, err = db.Exec(`
		INSERT INTO studio_tg_items (id, channel, message_id, share_key, payload, created_at, updated_at) VALUES (
			'item-1265609', 'qukanmovie', 11132, NULL,
			'{"title":"侵略机器 (2026) 4K","share_url":"https://115cdn.com/s/swsecnf3zrk?password=t58d（提取码）","access_code":"t58d","media":{"media_type":"movie","tmdb_id":1265609,"title":"侵略机器","year":"2026"}}',
			'2026-12-20 01:00:00', '2026-12-20 01:00:00'
		)
	`)
	if err != nil {
		t.Fatalf("insert studio_tg_items: %v", err)
	}

	// Row 2: tg_channel_monitor_state with different TMDB ID & substring title ("射雕英雄传").
	_, err = db.Exec(`
		INSERT INTO tg_channel_monitor_state (dedupe_key, channel, message_id, title, tmdb_id, season, episode, share_url, match_kind, created_at, updated_at) VALUES
		('ch:1', 'ch', 1, '射雕英雄传 (2025)', '999999', 0, 0, 'https://115.com/s/wrong1?password=aaaa', 'request', '2026-12-20 01:00:00', '2026-12-20 01:00:00'),
		('ch:2', 'ch', 2, '某剧 S01E01', '7777', 1, 1, 'https://115.com/s/ep1?password=bbbb', 'gap', '2026-12-20 01:00:00', '2026-12-20 01:00:00'),
		('ch:3', 'ch', 3, '正确电影 (2024)', '8888', 0, 0, 'https://115.com/s/right8888?password=cccc', 'request', '2026-12-20 02:00:00', '2026-12-20 02:00:00')
	`)
	if err != nil {
		t.Fatalf("insert tg_channel_monitor_state: %v", err)
	}

	// 1. studio_tg_items NULL share_key & Chinese punctuation trimmed cleanly.
	cand := findTGCloudCandidate(context.Background(), db, 1265609, "movie", "侵略机器", "2026", 0)
	if cand == nil {
		t.Fatal("expected studio_tg_items candidate by tmdb_id even when share_key is NULL")
	}
	if cand.shareURL != "https://115cdn.com/s/swsecnf3zrk?password=t58d" {
		t.Fatalf("expected clean 115 URL without Chinese punctuation, got %q", cand.shareURL)
	}

	// 2. tg_channel_monitor_state real schema works (no ORDER BY id error).
	cand2 := findTGCloudCandidate(context.Background(), db, 8888, "movie", "正确电影", "2024", 0)
	if cand2 == nil || cand2.shareURL != "https://115.com/s/right8888?password=cccc" {
		t.Fatalf("expected tg_channel_monitor_state hit for tmdb 8888, got %+v", cand2)
	}

	// 3. Short title "英雄" must NOT match "射雕英雄传" (no substring false positives).
	if wrong := findTGCloudCandidate(context.Background(), db, 111111, "movie", "英雄", "", 0); wrong != nil {
		t.Fatalf("short title '英雄' must not false-match '射雕英雄传', got %+v", wrong)
	}

	// 4. Single-episode gap record (tmdb 7777, episode=1) must NOT match movie OR full-season request.
	if wrongEp := findTGCloudCandidate(context.Background(), db, 7777, "movie", "某剧", "", 0); wrongEp != nil {
		t.Fatalf("movie must not collide with TV single-episode gap record, got %+v", wrongEp)
	}
	if wrongTV := findTGCloudCandidate(context.Background(), db, 7777, "tv", "某剧", "", 1); wrongTV != nil {
		t.Fatalf("full-season TV must not match single-episode record, got %+v", wrongTV)
	}

	// 5. HHKan BT selection excludes single episodes, blocked keywords, and season mismatch.
	picked, ok := pickHHKanBTItem([]plugins.HHKanBTItem{
		{J: 0, Name: "某剧 S02E01 1080p"},
		{J: 1, Name: "某剧 S02 全集 BDMV"},
		{J: 2, Name: "某剧 S02 全16集 4K"},
	}, "tv", 2, []string{"bdmv"})
	if !ok || picked.J != 2 {
		t.Fatalf("expected full-season non-blocked S02 item j=2, got ok=%v item=%+v", ok, picked)
	}
	if _, ok := pickHHKanBTItem([]plugins.HHKanBTItem{{J: 0, Name: "某剧 4K 全集"}}, "tv", 3, nil); ok {
		t.Fatal("season=3 must not match unmarked season torrent")
	}

	// 6. RBAC regression: sub_admin with requests_admin/requests_approve can GET auto/settings but CANNOT POST.
	sub := &auth.Principal{UserID: "sub-1", Username: "mediahub", Role: "sub_admin", AuthSource: "local", Permissions: []string{"requests_admin", "requests_approve"}}
	if !auth.SubAdminCanAccessRequest(httptest.NewRequest(http.MethodGet, "/api/manage/requests/auto/settings", nil), sub) {
		t.Fatal("expected sub_admin with requests_approve allowed to GET /api/manage/requests/auto/settings")
	}
	if auth.SubAdminCanAccessRequest(httptest.NewRequest(http.MethodPost, "/api/manage/requests/auto/settings", nil), sub) {
		t.Fatal("expected sub_admin FORBIDDEN from POST /api/manage/requests/auto/settings")
	}
}
