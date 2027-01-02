package web

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"mediahub-go/internal/domain/auth"
	"mediahub-go/internal/domain/community"
	"mediahub-go/internal/domain/plugins"
	"mediahub-go/internal/domain/resources"
	"mediahub-go/internal/gateway/cloud115"
	"mediahub-go/internal/gateway/tmdb"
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

func TestSelectHHKanFollowCandidatesRegressionAndDowngradeGuard(t *testing.T) {
	present22 := make([]int, 22)
	heights22 := make(map[int]int, 22)
	for i := range present22 {
		present22[i] = i + 1
		heights22[i+1] = 2160
	}

	probed := []map[string]any{
		{
			"i":        0,
			"vodId":    "vod-279405",
			"title":    "心诉",
			"year":     "2026",
			"type":     "国产剧",
			"episodes": "更新至24集",
			"has_bt":   true,
			"bt_items": []plugins.HHKanBTItem{
				// Exact incident item: covers E01-E04 only, MUST be rejected despite card saying 更新至24集!
				{J: 0, MagnetID: "m-old-01-04", Name: "[连载分集] · 心诉[第 01-04 集][国语配音/中文字幕].Sentencing.S01.2026.1080p.iQIYI.WEB-DL.H264.AAC-DeePTV"},
				// Ambiguous partial pack with no episode numbers: MUST be rejected!
				{J: 1, MagnetID: "m-ambig", Name: "[连载分集] · 心诉.Sentencing.S01.2026.2160p.WEB-DL"},
				// 1080p full 1..24 pack overlapping 22 existing 4K episodes: MUST be rejected by resolution downgrade guard!
				{J: 2, MagnetID: "m-downgrade", Name: "心诉[全24集].Sentencing.S01.2026.1080p.WEB-DL"},
				// Valid targeted E23-E24 in 1080p (0 overlap with E01-E22 -> no downgrade!).
				{J: 3, MagnetID: "m-23-24-1080", Name: "心诉[第 23-24 集].Sentencing.S01.2026.1080p.WEB-DL"},
				// Valid targeted E23-E24 in 2160p -> should rank FIRST!
				{J: 4, MagnetID: "m-23-24-4k", Name: "心诉[第 23-24 集].Sentencing.S01.2026.2160p.WEB-DL"},
				// Valid single E23 in 2160p -> covers fewer episodes (1 vs 2), ranks after E23-E24.
				{J: 5, MagnetID: "m-23-only", Name: "心诉[第 23 集].Sentencing.S01.2026.2160p.WEB-DL"},
			},
		},
	}

	opts := community.FollowDispatchOptions{
		TargetEpisodes:        []int{23, 24},
		PresentEpisodes:       present22,
		PresentEpisodeHeights: heights22,
		SeriesEnded:           false,
		SkipSlugs:             map[string]struct{}{},
	}

	cands := selectHHKanFollowCandidates(probed, normalizeBaseTitleKey("心诉"), "2026", 1, nil, opts)
	if len(cands) != 3 {
		t.Fatalf("expected 3 valid candidates (rejecting E01-E04, ambiguous partial, and 1080p downgrade pack), got %d: %+v", len(cands), cands)
	}
	if cands[0].bt.MagnetID != "m-23-24-4k" || !slices.Equal(cands[0].matched, []int{23, 24}) {
		t.Fatalf("expected 2160p E23-E24 ranked first, got %+v", cands[0])
	}
	if cands[1].bt.MagnetID != "m-23-24-1080" || cands[2].bt.MagnetID != "m-23-only" {
		t.Fatalf("unexpected candidate order: %+v, %+v", cands[1], cands[2])
	}

	// Verify SkipSlugs blocks already-dispatched MagnetID.
	opts.SkipSlugs["hhkan:mid:m-23-24-4k"] = struct{}{}
	cands2 := selectHHKanFollowCandidates(probed, normalizeBaseTitleKey("心诉"), "2026", 1, nil, opts)
	if len(cands2) != 2 || cands2[0].bt.MagnetID != "m-23-24-1080" {
		t.Fatalf("expected skipped magnet_id excluded, got %+v", cands2)
	}

	// Verify when ONLY the incident [第 01-04 集] torrent exists, ZERO candidates are returned.
	onlyIncident := []map[string]any{
		{
			"i":        0,
			"vodId":    "vod-279405",
			"title":    "心诉",
			"year":     "2026",
			"type":     "国产剧",
			"episodes": "更新至24集",
			"has_bt":   true,
			"bt_items": []plugins.HHKanBTItem{
				{J: 0, MagnetID: "", Name: "[连载分集] · 心诉[第 01-04 集][国语配音/中文字幕].Sentencing.S01.2026.1080p.iQIYI.WEB-DL.H264.AAC-DeePTV"},
			},
		},
	}
	if none := selectHHKanFollowCandidates(onlyIncident, normalizeBaseTitleKey("心诉"), "2026", 1, nil, opts); len(none) != 0 {
		t.Fatalf("incident E01-E04 torrent must produce 0 follow candidates, got %+v", none)
	}
}

func TestFindTGFollowCandidateEpisodeGateAndDedupe(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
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
			updated_at TEXT NOT NULL DEFAULT ''
		);
		CREATE TABLE studio_tg_items (
			id TEXT PRIMARY KEY,
			channel TEXT NOT NULL,
			share_key TEXT,
			payload TEXT NOT NULL,
			created_at TEXT NOT NULL DEFAULT '',
			updated_at TEXT NOT NULL DEFAULT ''
		);
		INSERT INTO tg_channel_monitor_state (dedupe_key, channel, title, tmdb_id, season, episode, share_url, match_kind, updated_at) VALUES
		('old-01-04', 'ch', '[连载分集] 心诉 第01-04集 1080p', '279405', 1, 0, 'https://115.com/s/old0104', 'request', '2026-12-28 01:00:00'),
		('ep23-only', 'ch', '心诉 S01E23 2160p', '279405', 1, 23, 'https://115.com/s/ep23only', 'gap', '2026-12-28 20:10:00');
	`)
	if err != nil {
		t.Fatal(err)
	}

	opts := community.FollowDispatchOptions{
		TargetEpisodes:  []int{23, 24},
		PresentEpisodes: []int{1, 2, 3, 4},
		SkipSlugs:       map[string]struct{}{},
	}
	cand := findTGFollowCandidate(context.Background(), db, 279405, "心诉", "2026", 1, opts)
	if cand == nil || cand.key != "ep23-only" || !slices.Equal(cand.matchedEpisodes, []int{23}) {
		t.Fatalf("expected ep23-only candidate matching [23], got %+v", cand)
	}

	// Skip already-dispatched slug -> returns nil instead of falling back to old [第01-04集].
	opts.SkipSlugs["tg:ep23-only"] = struct{}{}
	if dup := findTGFollowCandidate(context.Background(), db, 279405, "心诉", "2026", 1, opts); dup != nil {
		t.Fatalf("expected nil after skipping ep23-only (must not pick old-01-04), got %+v", dup)
	}
}

type stubTMDBProgressClient struct {
	tv     *tmdb.TVDetail
	season *tmdb.TVSeasonDetail
}

func (s *stubTMDBProgressClient) Configured() bool { return true }
func (s *stubTMDBProgressClient) SearchMulti(context.Context, string, int, ...tmdb.SearchOption) (*tmdb.SearchResponse, error) {
	return nil, nil
}
func (s *stubTMDBProgressClient) SearchMovie(context.Context, string, int, ...tmdb.SearchOption) (*tmdb.SearchResponse, error) {
	return nil, nil
}
func (s *stubTMDBProgressClient) SearchTV(context.Context, string, int, ...tmdb.SearchOption) (*tmdb.SearchResponse, error) {
	return nil, nil
}
func (s *stubTMDBProgressClient) GetMovie(context.Context, int, ...tmdb.DetailOption) (*tmdb.MovieDetail, error) {
	return nil, nil
}
func (s *stubTMDBProgressClient) GetTV(context.Context, int, ...tmdb.DetailOption) (*tmdb.TVDetail, error) {
	return s.tv, nil
}
func (s *stubTMDBProgressClient) GetTVSeason(context.Context, int, int, ...tmdb.DetailOption) (*tmdb.TVSeasonDetail, error) {
	return s.season, nil
}
func (s *stubTMDBProgressClient) PosterURL(string, string) string { return "" }

func TestTMDBSeasonCounterAdapterSameDayAirDateGraceWindow(t *testing.T) {
	cst := time.FixedZone("Asia/Shanghai", 8*3600)
	eps := make([]tmdb.Episode, 0, 25)
	for i := 1; i <= 22; i++ {
		eps = append(eps, tmdb.Episode{EpisodeNumber: i, AirDate: "2026-12-27"})
	}
	eps = append(eps,
		tmdb.Episode{EpisodeNumber: 23, AirDate: "2026-12-28"},
		tmdb.Episode{EpisodeNumber: 24, AirDate: "2026-12-28"},
		tmdb.Episode{EpisodeNumber: 25, AirDate: "2026-12-29"},
	)

	stub := &stubTMDBProgressClient{
		tv: &tmdb.TVDetail{
			ID:     279405,
			Name:   "心诉",
			Status: "Returning Series",
			Seasons: []tmdb.SeasonSummary{
				{SeasonNumber: 1, EpisodeCount: 30},
			},
		},
		season: &tmdb.TVSeasonDetail{
			SeasonNumber: 1,
			Episodes:     eps,
		},
	}

	var clock time.Time
	adapter := NewTMDBSeasonCounterAdapter(stub)
	adapter.nowFn = func() time.Time { return clock }
	adapter.loc = cst

	// 1. 2026-12-28 00:59 CST: E23,E24 MUST NOT be treated as aired yet!
	clock = time.Date(2026, 12, 28, 0, 59, 0, 0, cst)
	p1, err := adapter.TVSeasonProgress(context.Background(), 279405, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(p1.AiredEpisodes) != 22 || !p1.HasFutureEpisodes {
		t.Fatalf("at 00:59 CST expected 22 aired + HasFutureEpisodes=true, got aired=%d future=%v", len(p1.AiredEpisodes), p1.HasFutureEpisodes)
	}

	// 2. 2026-12-28 20:05 CST: E23,E24 ARE now chase-eligible; E25 still future.
	clock = time.Date(2026, 12, 28, 20, 5, 0, 0, cst)
	p2, err := adapter.TVSeasonProgress(context.Background(), 279405, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(p2.AiredEpisodes) != 24 || p2.AiredEpisodes[22] != 23 || p2.AiredEpisodes[23] != 24 || !p2.HasFutureEpisodes {
		t.Fatalf("at 20:05 CST expected 24 aired (incl 23,24) + future=true, got %+v", p2)
	}

	// 3. 2026-12-29 01:00 CST: E23,E24 still eligible, E25 NOT eligible yet (before 20:00 on Dec 29).
	clock = time.Date(2026, 12, 29, 1, 0, 0, 0, cst)
	p3, err := adapter.TVSeasonProgress(context.Background(), 279405, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(p3.AiredEpisodes) != 24 || !p3.HasFutureEpisodes {
		t.Fatalf("at 2026-12-29 01:00 CST expected 24 aired + future=true, got aired=%d future=%v", len(p3.AiredEpisodes), p3.HasFutureEpisodes)
	}

	// Verify real HHKan slug never degenerates to hhkan:0:0 even when idx=0, j=0, magnetID="".
	slug := resources.HHKanStableSlug("", "", "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567", "心诉", "心诉[第 23-24 集]")
	if slug == "hhkan:0:0" || slug == "" {
		t.Fatalf("unexpected degenerate slug: %q", slug)
	}
}

type fakeHHKan115Client struct {
	offlineURLs []string
}

func (f *fakeHHKan115Client) Configured() bool { return true }
func (f *fakeHHKan115Client) ListFolders(context.Context, string) ([]plugins.Cloud115Folder, error) {
	return nil, nil
}
func (f *fakeHHKan115Client) TransferShare(context.Context, string, string, string) (*plugins.Cloud115TransferResult, error) {
	return &plugins.Cloud115TransferResult{Success: true}, nil
}
func (f *fakeHHKan115Client) UploadFile(context.Context, string, string, int64) (*plugins.Cloud115TransferResult, error) {
	return &plugins.Cloud115TransferResult{Success: true}, nil
}
func (f *fakeHHKan115Client) CreateOfflineTask(_ context.Context, offlineURL, targetCID string) (map[string]any, error) {
	f.offlineURLs = append(f.offlineURLs, offlineURL)
	return map[string]any{"ok": true, "target_cid": targetCID}, nil
}

func TestSearchAndOfflineHHKanFollowEndToEnd(t *testing.T) {
	ctx := context.Background()
	magOld := "magnet:?xt=urn:btih:1111111111111111111111111111111111111111"
	magNew := "magnet:?xt=urn:btih:2222222222222222222222222222222222222222"

	mode := "old_only"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/search":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"items": []map[string]any{
					{
						"i":        0,
						"vodId":    "vod-279405",
						"title":    "心诉",
						"year":     "2026",
						"type":     "国产剧",
						"episodes": "更新至24集",
					},
				},
			})
		case "/bt":
			items := []map[string]any{
				{
					"j":        0,
					"magnetId": "m-old",
					"name":     "[连载分集] · 心诉[第 01-04 集][国语配音/中文字幕].Sentencing.S01.2026.1080p.iQIYI.WEB-DL.H264.AAC-DeePTV",
					"size":     "4.2GB",
				},
			}
			if mode == "with_new" {
				items = append(items, map[string]any{
					"j":        1,
					"magnetId": "m-new",
					"name":     "心诉[第 23-24 集].Sentencing.S01.2026.2160p.WEB-DL",
					"size":     "5.8GB",
				})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"title":    "心诉",
				"has_bt":   true,
				"count":    len(items),
				"bt_items": items,
			})
		case "/magnet":
			mid := r.URL.Query().Get("magnetId")
			if mid == "m-new" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"name":   "心诉[第 23-24 集].Sentencing.S01.2026.2160p.WEB-DL",
					"magnet": magNew,
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"name":   "[连载分集] · 心诉[第 01-04 集].Sentencing.S01.2026.1080p",
				"magnet": magOld,
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	fake115 := &fakeHHKan115Client{}
	pluginsSvc := plugins.NewService(plugins.WithCloud115Client(fake115))
	if err := pluginsSvc.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := pluginsSvc.SavePluginConfig(ctx, "cloud115", map[string]any{
		"dry_run":    false,
		"target_cid": "cid-root",
	}, "test"); err != nil {
		t.Fatal(err)
	}
	pluginsSvc.SetHHKanConfigProvider(func(context.Context) (plugins.HHKanRuntimeConfig, error) {
		return plugins.HHKanRuntimeConfig{
			Enabled:          true,
			BaseURL:          srv.URL,
			DefaultLimit:     20,
			ProbeMax:         5,
			TimeoutSeconds:   30,
			OfflineTargetCID: "cid-hhkan",
			OfflineDryRun:    false,
		}, nil
	})

	present22 := make([]int, 22)
	heights22 := make(map[int]int, 22)
	for i := range present22 {
		present22[i] = i + 1
		heights22[i+1] = 2160
	}
	opts := community.FollowDispatchOptions{
		TargetEpisodes:        []int{23, 24},
		PresentEpisodes:       present22,
		PresentEpisodeHeights: heights22,
		SkipSlugs:             map[string]struct{}{},
	}

	// 1. Only old [第 01-04 集] exists -> strictly rejected, ZERO 115 offline calls!
	hit, err := searchAndOfflineHHKan(ctx, pluginsSvc, "tv", "心诉", "2026", 1, nil, &opts, false)
	if err != nil || hit != nil {
		t.Fatalf("expected nil hit for old E01-E04 pack, got hit=%+v err=%v", hit, err)
	}
	if len(fake115.offlineURLs) != 0 {
		t.Fatalf("expected 0 offline submissions, got %v", fake115.offlineURLs)
	}

	// 2. New [第 23-24 集] appears -> accepted with canonical BTIH slug (never hhkan:0:0!) and accurate MatchedEpisodes.
	mode = "with_new"
	hit, err = searchAndOfflineHHKan(ctx, pluginsSvc, "tv", "心诉", "2026", 1, nil, &opts, false)
	if err != nil || hit == nil {
		t.Fatalf("expected valid E23-E24 hit, got hit=%+v err=%v", hit, err)
	}
	wantSlug := "hhkan:2222222222222222222222222222222222222222"
	if hit.Slug != wantSlug || hit.Slug == "hhkan:0:0" {
		t.Fatalf("hit.Slug = %q, want %q", hit.Slug, wantSlug)
	}
	if hit.AltSlug != "hhkan:mid:m-new" {
		t.Fatalf("hit.AltSlug = %q, want hhkan:mid:m-new", hit.AltSlug)
	}
	if !slices.Equal(hit.MatchedEpisodes, []int{23, 24}) {
		t.Fatalf("hit.MatchedEpisodes = %v, want [23 24]", hit.MatchedEpisodes)
	}
	if len(fake115.offlineURLs) != 1 || fake115.offlineURLs[0] != magNew {
		t.Fatalf("offlineURLs = %v, want [%s]", fake115.offlineURLs, magNew)
	}

	// 3. Repeat with real slug in SkipSlugs -> deduped, ZERO additional offline submissions!
	opts.SkipSlugs[wantSlug] = struct{}{}
	hit2, err := searchAndOfflineHHKan(ctx, pluginsSvc, "tv", "心诉", "2026", 1, nil, &opts, false)
	if err != nil || hit2 != nil {
		t.Fatalf("expected nil hit on duplicate slug, got hit=%+v err=%v", hit2, err)
	}
	if len(fake115.offlineURLs) != 1 {
		t.Fatalf("duplicate slug must not submit second offline task, got %v", fake115.offlineURLs)
	}
}

func TestExtractSeasonFromTextBoundaryAndFormats(t *testing.T) {
	tests := []struct {
		text   string
		wantS  int
		wantOK bool
	}{
		{"心诉.2026.1080p.DTS5.1.Atmos7.1.DDPlus5.1.FPS60", 0, false},
		{"心诉 DTS7.1 Atmos5.1 第23-24集 2160p", 0, false},
		{"Sentencing.S01E23.2026.2160p.DTS5.1", 1, true},
		{"Sentencing.S02e01.2026.1080p", 2, true},
		{"Sentencing.S02.2026.EP23-24.2160p", 2, true},
		{"Sentencing Season 2 EP23-24 2160p", 2, true},
		{"Sentencing.Season.03.Complete.2160p", 3, true},
		{"心诉 第2季 更新至24集", 2, true},
		{"心诉 第二季 全24集", 2, true},
		{"心诉 第十二季 第01集", 12, true},
	}
	for _, tc := range tests {
		gotS, gotOK := extractSeasonFromText(tc.text)
		if gotS != tc.wantS || gotOK != tc.wantOK {
			t.Errorf("extractSeasonFromText(%q) = (%d, %v), want (%d, %v)", tc.text, gotS, gotOK, tc.wantS, tc.wantOK)
		}
	}
}

func TestSelectHHKanFollowCandidatesCardSeasonIsolation(t *testing.T) {
	probed := []map[string]any{
		{
			"i":        0,
			"vodId":    "vod-s2",
			"title":    "心诉 第2季",
			"year":     "2026",
			"type":     "国产剧",
			"episodes": "更新至24集",
			"has_bt":   true,
			"bt_items": []plugins.HHKanBTItem{
				// Unmarked torrent under S02 card must NOT leak into S01, and SHOULD inherit S02 for season=2.
				{J: 0, MagnetID: "m-s2-unmarked", Name: "心诉[第 23-24 集] 2160p DTS5.1 Atmos7.1 FPS60"},
			},
		},
		{
			"i":        1,
			"vodId":    "vod-s1",
			"title":    "心诉",
			"year":     "2026",
			"type":     "国产剧",
			"episodes": "更新至24集",
			"has_bt":   true,
			"bt_items": []plugins.HHKanBTItem{
				// Audio/FPS tokens must not cause S01 torrent to be misclassified as S05/S07/S60.
				{J: 0, MagnetID: "m-s1-audio", Name: "心诉[第 23-24 集] 2160p DTS5.1 Atmos7.1 DDPlus5.1 FPS60"},
			},
		},
	}
	opts := community.FollowDispatchOptions{
		TargetEpisodes:  []int{23, 24},
		PresentEpisodes: []int{1, 2, 3, 4},
	}

	s1Cands := selectHHKanFollowCandidates(probed, normalizeBaseTitleKey("心诉"), "2026", 1, nil, opts)
	if len(s1Cands) != 1 || s1Cands[0].bt.MagnetID != "m-s1-audio" {
		t.Fatalf("season=1 candidates = %+v, want only m-s1-audio (must exclude S02 card)", s1Cands)
	}

	s2Cands := selectHHKanFollowCandidates(probed, normalizeBaseTitleKey("心诉"), "2026", 2, nil, opts)
	if len(s2Cands) != 1 || s2Cands[0].bt.MagnetID != "m-s2-unmarked" {
		t.Fatalf("season=2 candidates = %+v, want m-s2-unmarked inheriting S02 card season", s2Cands)
	}
}

func TestSearchAndOfflineHHKanMagnetDetailRecheck(t *testing.T) {
	ctx := context.Background()
	magGood := "magnet:?xt=urn:btih:5555555555555555555555555555555555555555"

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/search":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"items": []map[string]any{
					{"i": 0, "vodId": "vod-1", "title": "心诉", "year": "2026", "type": "国产剧", "episodes": ""},
				},
			})
		case "/bt":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"title":  "心诉",
				"has_bt": true,
				"count":  5,
				"bt_items": []map[string]any{
					// All 5 pass initial list selection; first 4 MUST be rejected by /magnet detail recheck!
					{"j": 0, "magnetId": "m-blocked", "name": "心诉[第 23-24 集] 2160p"},
					{"j": 1, "magnetId": "m-other-season", "name": "心诉[第 23-24 集] 2160p"},
					{"j": 2, "magnetId": "m-partial", "name": "心诉 S01 全集 2160p"},
					{"j": 3, "magnetId": "m-downgrade-no-res", "name": "心诉[第 23-24 集] 1080p"},
					{"j": 4, "magnetId": "m-good", "name": "心诉[第 23-24 集] 1080p"},
				},
			})
		case "/magnet":
			switch r.URL.Query().Get("magnetId") {
			case "m-blocked":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"name":   "心诉[第 23-24 集] 2160p BDMV",
					"magnet": "magnet:?xt=urn:btih:1111111111111111111111111111111111111111",
				})
			case "m-other-season":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"name":   "心诉 S02 第23-24集 2160p",
					"magnet": "magnet:?xt=urn:btih:2222222222222222222222222222222222222222",
				})
			case "m-partial":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"name":   "[连载分集] 心诉 S01 2160p",
					"magnet": "magnet:?xt=urn:btih:3333333333333333333333333333333333333333",
				})
			case "m-downgrade-no-res":
				// Expanded coverage [1..24] with NO resolution in magName -> must fall back to candHeight=1080 and block downgrade!
				_ = json.NewEncoder(w).Encode(map[string]any{
					"name":   "心诉[全24集].Sentencing.S01",
					"magnet": "magnet:?xt=urn:btih:4444444444444444444444444444444444444444",
				})
			case "m-good":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"name":   "心诉[第 23-24 集].Sentencing.S01",
					"magnet": magGood,
				})
			default:
				http.NotFound(w, r)
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	fake115 := &fakeHHKan115Client{}
	pluginsSvc := plugins.NewService(plugins.WithCloud115Client(fake115))
	if err := pluginsSvc.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := pluginsSvc.SavePluginConfig(ctx, "cloud115", map[string]any{"dry_run": false, "target_cid": "cid-root"}, "test"); err != nil {
		t.Fatal(err)
	}
	pluginsSvc.SetHHKanConfigProvider(func(context.Context) (plugins.HHKanRuntimeConfig, error) {
		return plugins.HHKanRuntimeConfig{
			Enabled:          true,
			BaseURL:          srv.URL,
			DefaultLimit:     20,
			ProbeMax:         5,
			TimeoutSeconds:   30,
			OfflineTargetCID: "cid-hhkan",
			OfflineDryRun:    false,
		}, nil
	})

	present22 := make([]int, 22)
	heights22 := make(map[int]int, 22)
	for i := range present22 {
		present22[i] = i + 1
		heights22[i+1] = 2160
	}
	opts := community.FollowDispatchOptions{
		TargetEpisodes:        []int{23, 24},
		PresentEpisodes:       present22,
		PresentEpisodeHeights: heights22,
		SeriesEnded:           true,
	}

	hit, err := searchAndOfflineHHKan(ctx, pluginsSvc, "tv", "心诉", "2026", 1, []string{"bdmv"}, &opts, false)
	if err != nil || hit == nil {
		t.Fatalf("expected fallback to m-good after rejecting 4 invalid magnet details, got hit=%+v err=%v", hit, err)
	}
	if hit.Slug != "hhkan:5555555555555555555555555555555555555555" {
		t.Fatalf("unexpected hit slug: %q", hit.Slug)
	}
	if len(fake115.offlineURLs) != 1 || fake115.offlineURLs[0] != magGood {
		t.Fatalf("offlineURLs = %v, want [%s]", fake115.offlineURLs, magGood)
	}
}

type fakeTG115SelectorClient struct {
	snaps          map[string]*cloud115.ShareSnapResult
	snapErrs       map[string]error
	transferErrs   map[string]error
	transferred    []string
	transferredIDs [][]string
}

func (f *fakeTG115SelectorClient) Configured() bool { return true }
func (f *fakeTG115SelectorClient) ListFolders(context.Context, string) ([]plugins.Cloud115Folder, error) {
	return nil, nil
}
func (f *fakeTG115SelectorClient) TransferShare(_ context.Context, shareURL, _, _ string) (*plugins.Cloud115TransferResult, error) {
	for code, err := range f.transferErrs {
		if strings.Contains(shareURL, code) {
			return nil, err
		}
	}
	f.transferred = append(f.transferred, shareURL)
	return &plugins.Cloud115TransferResult{Success: true}, nil
}
func (f *fakeTG115SelectorClient) UploadFile(context.Context, string, string, int64) (*plugins.Cloud115TransferResult, error) {
	return &plugins.Cloud115TransferResult{Success: true}, nil
}
func (f *fakeTG115SelectorClient) CreateOfflineTask(context.Context, string, string) (map[string]any, error) {
	return map[string]any{"ok": true}, nil
}
func (f *fakeTG115SelectorClient) GetShareSnap(_ context.Context, req cloud115.ShareSnapRequest) (*cloud115.ShareSnapResult, error) {
	if err := f.snapErrs[req.ShareCode]; err != nil {
		return nil, err
	}
	if snap, ok := f.snaps[req.ShareCode]; ok {
		return snap, nil
	}
	return &cloud115.ShareSnapResult{}, nil
}
func (f *fakeTG115SelectorClient) TransferShareFiles(_ context.Context, shareURL, _, _ string, fileIDs []string) (*plugins.Cloud115TransferResult, error) {
	for code, err := range f.transferErrs {
		if strings.Contains(shareURL, code) {
			return nil, err
		}
	}
	f.transferred = append(f.transferred, shareURL)
	f.transferredIDs = append(f.transferredIDs, slices.Clone(fileIDs))
	return &plugins.Cloud115TransferResult{Success: true}, nil
}

func TestSelectTGFollowCandidatesOrderingDedupeAndSkipEpisodes(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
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
			updated_at TEXT NOT NULL DEFAULT ''
		);
		CREATE TABLE studio_tg_items (
			id TEXT PRIMARY KEY,
			channel TEXT NOT NULL,
			share_key TEXT,
			payload TEXT NOT NULL,
			created_at TEXT NOT NULL DEFAULT '',
			updated_at TEXT NOT NULL DEFAULT ''
		);
		INSERT INTO tg_channel_monitor_state (dedupe_key, channel, title, tmdb_id, season, episode, share_url, match_kind, updated_at) VALUES
		('k-dup-low', 'ch1', '心诉 第23集 1080p', '', 1, 0, 'https://115.com/s/sharedA', 'request', '2026-12-28 20:00:00'),
		('k-skip-all', 'ch1', '心诉 第23集 2160p', '279405', 1, 23, 'https://115.com/s/skip23', 'gap', '2026-12-28 20:01:00'),
		('k-partial-skip', 'ch1', '心诉 更新至24集 2160p', '279405', 1, 0, 'https://115.com/s/live24', 'request', '2026-12-28 20:02:00');
		INSERT INTO studio_tg_items (id, channel, share_key, payload, created_at, updated_at) VALUES
		('st-1', 'ch2', 'sk-sharedA', '{"title":"心诉 第23-24集 2160p","share_url":"https://115cdn.com/s/sharedA?password=abcd","access_code":"abcd","media":{"media_type":"tv","tmdb_id":279405,"title":"心诉","year":"2026"}}', '2026-12-28 20:05:00', '2026-12-28 20:05:00');
	`)
	if err != nil {
		t.Fatal(err)
	}

	opts := community.FollowDispatchOptions{
		TargetEpisodes:  []int{23, 24},
		PresentEpisodes: []int{1, 2, 3, 4},
		SkipSlugEpisodes: map[string]map[int]struct{}{
			"tg:k-skip-all":     {23: {}},
			"tg:k-partial-skip": {23: {}},
		},
	}

	cands := selectTGFollowCandidates(context.Background(), db, 279405, "心诉", "2026", 1, opts)
	if len(cands) != 2 {
		t.Fatalf("expected 2 deduped candidates (sk-sharedA + k-partial-skip), got %d: %+v", len(cands), cands)
	}
	// First: exactTMDB sk-sharedA matching [23, 24] (deduped over k-dup-low).
	if cands[0].key != "sk-sharedA" || !slices.Equal(cands[0].matchedEpisodes, []int{23, 24}) {
		t.Fatalf("cands[0] = %+v, want sk-sharedA [23 24]", cands[0])
	}
	// Second: k-partial-skip with E23 subtracted -> only [24] remains.
	if cands[1].key != "k-partial-skip" || !slices.Equal(cands[1].matchedEpisodes, []int{24}) {
		t.Fatalf("cands[1] = %+v, want k-partial-skip [24]", cands[1])
	}
}

func TestSearchAndTransferTGFollowFallbackAndSeasonNormalization(t *testing.T) {
	ctx := context.Background()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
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
			updated_at TEXT NOT NULL DEFAULT ''
		);
		CREATE TABLE studio_tg_items (
			id TEXT PRIMARY KEY,
			channel TEXT NOT NULL,
			share_key TEXT,
			payload TEXT NOT NULL,
			created_at TEXT NOT NULL DEFAULT '',
			updated_at TEXT NOT NULL DEFAULT ''
		);
		INSERT INTO tg_channel_monitor_state (dedupe_key, channel, title, tmdb_id, season, episode, share_url, match_kind, updated_at) VALUES
		('cand-stale', 'ch1', '心诉 更新至24集 2160p', '279405', 1, 0, 'https://115.com/s/swstale24', 'request', '2026-12-28 20:03:00'),
		('cand-dead', 'ch1', '心诉 第23-24集 2160p', '279405', 1, 0, 'https://115.com/s/swdeadlink', 'request', '2026-12-28 20:02:00'),
		('cand-good', 'ch2', '心诉 第23-24集 1080p', '279405', 1, 0, 'https://115.com/s/swgood2324', 'request', '2026-12-28 20:01:00');
	`)
	if err != nil {
		t.Fatal(err)
	}

	fake115 := &fakeTG115SelectorClient{
		snaps: map[string]*cloud115.ShareSnapResult{
			// Stale share claims 24 in title, but only contains S01E01..E02 -> triggers ErrShareMissingTargetEpisodes!
			"swstale24": {
				Count: 2,
				Items: []cloud115.ShareSnapItem{
					{Name: "心诉.S01E01.2160p.mkv", FileID: "f1"},
					{Name: "心诉.S01E02.2160p.mkv", FileID: "f2"},
				},
			},
			// Good share contains S01E23 and S01E24!
			"swgood2324": {
				Count: 2,
				Items: []cloud115.ShareSnapItem{
					{Name: "心诉.S01E23.1080p.mkv", FileID: "f23"},
					{Name: "心诉.S01E24.1080p.mkv", FileID: "f24"},
				},
			},
		},
		snapErrs: map[string]error{
			"swdeadlink": errors.New("share link expired"),
		},
		transferErrs: map[string]error{
			"swdeadlink": errors.New("share link expired"),
		},
	}
	pluginsSvc := plugins.NewService(plugins.WithCloud115Client(fake115))
	if err := pluginsSvc.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := pluginsSvc.SavePluginConfig(ctx, "cloud115", map[string]any{
		"dry_run":    false,
		"target_cid": "cid-root",
	}, "test"); err != nil {
		t.Fatal(err)
	}

	opts := community.FollowDispatchOptions{
		TargetEpisodes:  []int{23, 24},
		PresentEpisodes: []int{1, 2},
	}
	// Pass season=0 to verify normalization to season=1 enables SelectShareEpisodeFileIDs!
	hit, err := searchAndTransferTG(ctx, db, pluginsSvc, 279405, "tv", "心诉", "2026", 0, &opts, false)
	if err != nil || hit == nil {
		t.Fatalf("expected fallback to cand-good, got hit=%+v err=%v", hit, err)
	}
	if hit.Slug != "tg:cand-good" || !slices.Equal(hit.MatchedEpisodes, []int{23, 24}) {
		t.Fatalf("unexpected hit: %+v", hit)
	}
	if len(fake115.transferred) != 1 || fake115.transferred[0] != "https://115.com/s/swgood2324" {
		t.Fatalf("expected only swgood2324 transferred, got %v", fake115.transferred)
	}
	if len(fake115.transferredIDs) != 1 || !slices.Equal(fake115.transferredIDs[0], []string{"f23", "f24"}) {
		t.Fatalf("expected selective transfer of f23,f24 (requires season normalized to 1), got %v", fake115.transferredIDs)
	}
}

func TestTMDBSeasonCounterAdapterUndatedEpisodesEndedVsOngoing(t *testing.T) {
	cst := time.FixedZone("Asia/Shanghai", 8*3600)
	now := time.Date(2026, 12, 28, 21, 0, 0, 0, cst)
	eps := []tmdb.Episode{
		{EpisodeNumber: 1, AirDate: "2025-01-01"},
		{EpisodeNumber: 2, AirDate: "2025-01-02"},
		{EpisodeNumber: 3, AirDate: "2025-01-03"},
		{EpisodeNumber: 4, AirDate: ""},
	}

	// 1. Ended series: undated episode 4 stays in AiredEpisodes and HasFutureEpisodes=false.
	endedStub := &stubTMDBProgressClient{
		tv: &tmdb.TVDetail{
			ID:      500001,
			Name:    "完结剧",
			Status:  "Ended",
			Seasons: []tmdb.SeasonSummary{{SeasonNumber: 1, EpisodeCount: 4}},
		},
		season: &tmdb.TVSeasonDetail{SeasonNumber: 1, Episodes: eps},
	}
	endedAdapter := NewTMDBSeasonCounterAdapter(endedStub)
	endedAdapter.nowFn = func() time.Time { return now }
	endedAdapter.loc = cst

	pEnded, err := endedAdapter.TVSeasonProgress(context.Background(), 500001, 1)
	if err != nil {
		t.Fatal(err)
	}
	if !pEnded.IsEnded || pEnded.HasFutureEpisodes || !slices.Equal(pEnded.AiredEpisodes, []int{1, 2, 3, 4}) {
		t.Fatalf("ended series undated episode mismatch: %+v", pEnded)
	}

	// 2. Ongoing series: undated episode 4 still sets HasFutureEpisodes=true and is excluded from AiredEpisodes.
	ongoingStub := &stubTMDBProgressClient{
		tv: &tmdb.TVDetail{
			ID:      500002,
			Name:    "连载剧",
			Status:  "Returning Series",
			Seasons: []tmdb.SeasonSummary{{SeasonNumber: 1, EpisodeCount: 4}},
		},
		season: &tmdb.TVSeasonDetail{SeasonNumber: 1, Episodes: eps},
	}
	ongoingAdapter := NewTMDBSeasonCounterAdapter(ongoingStub)
	ongoingAdapter.nowFn = func() time.Time { return now }
	ongoingAdapter.loc = cst

	pOngoing, err := ongoingAdapter.TVSeasonProgress(context.Background(), 500002, 1)
	if err != nil {
		t.Fatal(err)
	}
	if pOngoing.IsEnded || !pOngoing.HasFutureEpisodes || !slices.Equal(pOngoing.AiredEpisodes, []int{1, 2, 3}) {
		t.Fatalf("ongoing series undated episode mismatch: %+v", pOngoing)
	}
}

func TestSelectHHKanFollowCandidatesNoCardEpisodesFallback(t *testing.T) {
	probed := []map[string]any{
		{
			"i":        0,
			"vodId":    "vod-279405",
			"title":    "心诉",
			"year":     "2026",
			"type":     "国产剧",
			"episodes": "更新至24集",
			"has_bt":   true,
			"bt_items": []plugins.HHKanBTItem{
				{J: 0, MagnetID: "m-generic-full", Name: "[全集] · 心诉.Sentencing.S01.2026.2160p"},
			},
		},
	}
	present22 := make([]int, 22)
	for i := range present22 {
		present22[i] = i + 1
	}

	// 1. Ongoing (SeriesEnded=false) with present episodes -> MUST reject generic [全集] despite card saying 更新至24集!
	candsOngoing := selectHHKanFollowCandidates(probed, normalizeBaseTitleKey("心诉"), "2026", 1, nil, community.FollowDispatchOptions{
		TargetEpisodes:  []int{23, 24},
		PresentEpisodes: present22,
		SeriesEnded:     false,
	})
	if len(candsOngoing) != 0 {
		t.Fatalf("generic [全集] torrent must NOT inherit card 更新至24集 when ongoing with present episodes, got %+v", candsOngoing)
	}

	// 2. SeriesEnded=true -> allowed.
	candsEnded := selectHHKanFollowCandidates(probed, normalizeBaseTitleKey("心诉"), "2026", 1, nil, community.FollowDispatchOptions{
		TargetEpisodes:  []int{23, 24},
		PresentEpisodes: present22,
		SeriesEnded:     true,
	})
	if len(candsEnded) != 1 || candsEnded[0].bt.MagnetID != "m-generic-full" {
		t.Fatalf("generic [全集] torrent should be accepted when SeriesEnded=true, got %+v", candsEnded)
	}

	// 3. PresentEpisodes empty -> allowed.
	candsEmpty := selectHHKanFollowCandidates(probed, normalizeBaseTitleKey("心诉"), "2026", 1, nil, community.FollowDispatchOptions{
		TargetEpisodes:  []int{23, 24},
		PresentEpisodes: nil,
		SeriesEnded:     false,
	})
	if len(candsEmpty) != 1 || candsEmpty[0].bt.MagnetID != "m-generic-full" {
		t.Fatalf("generic [全集] torrent should be accepted when PresentEpisodes is empty, got %+v", candsEmpty)
	}
}

func TestSearchAndTransferTGCrossTableAltSlugDedupe(t *testing.T) {
	ctx := context.Background()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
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
			updated_at TEXT NOT NULL DEFAULT ''
		);
		CREATE TABLE studio_tg_items (
			id TEXT PRIMARY KEY,
			channel TEXT NOT NULL,
			share_key TEXT,
			payload TEXT NOT NULL,
			created_at TEXT NOT NULL DEFAULT '',
			updated_at TEXT NOT NULL DEFAULT ''
		);
		INSERT INTO tg_channel_monitor_state (dedupe_key, channel, title, tmdb_id, season, episode, share_url, match_kind, updated_at) VALUES
		('mon-key-1', 'ch1', '心诉 更新至23集 2160p', '279405', 1, 0, 'https://115.com/s/swsame99?password=aaaa', 'request', '2026-12-28 20:05:00');
		INSERT INTO studio_tg_items (id, channel, share_key, payload, created_at, updated_at) VALUES
		('st-same', 'ch2', 'studio-key-2', '{"title":"心诉 更新至23集 2160p","share_url":"https://115cdn.com/s/swsame99?password=aaaa","access_code":"aaaa","media":{"media_type":"tv","tmdb_id":279405,"title":"心诉","year":"2026"}}', '2026-12-28 20:06:00', '2026-12-28 20:06:00');
	`)
	if err != nil {
		t.Fatal(err)
	}

	fake115 := &fakeTG115SelectorClient{
		snaps: map[string]*cloud115.ShareSnapResult{
			"swsame99": {
				Count: 2,
				Items: []cloud115.ShareSnapItem{
					{Name: "心诉.S01E23.2160p.mkv", FileID: "f23"},
					{Name: "心诉.S01E24.2160p.mkv", FileID: "f24"},
				},
			},
		},
	}
	pluginsSvc := plugins.NewService(plugins.WithCloud115Client(fake115))
	if err := pluginsSvc.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := pluginsSvc.SavePluginConfig(ctx, "cloud115", map[string]any{"dry_run": false, "target_cid": "cid-root"}, "test"); err != nil {
		t.Fatal(err)
	}

	// 1. First transfer populates AltSlug = "tg:115:/s/swsame99".
	opts := community.FollowDispatchOptions{
		TargetEpisodes:  []int{23, 24},
		PresentEpisodes: []int{1, 2},
	}
	hit, err := searchAndTransferTG(ctx, db, pluginsSvc, 279405, "tv", "心诉", "2026", 1, &opts, false)
	if err != nil || hit == nil {
		t.Fatalf("expected first TG hit, got hit=%+v err=%v", hit, err)
	}
	if hit.AltSlug != "tg:115:/s/swsame99" {
		t.Fatalf("hit.AltSlug = %q, want tg:115:/s/swsame99 (slug=%q)", hit.AltSlug, hit.Slug)
	}

	// 2. Feeding AltSlug into SkipSlugEpisodes suppresses BOTH tg_channel_monitor_state (115.com) and studio_tg_items (115cdn.com)!
	opts.SkipSlugEpisodes = map[string]map[int]struct{}{
		hit.AltSlug: {23: {}},
	}
	if cands := selectTGFollowCandidates(ctx, db, 279405, "心诉", "2026", 1, opts); len(cands) != 0 {
		t.Fatalf("expected 0 candidates across both TG tables after E23 dispatched via AltSlug, got %+v", cands)
	}

	// 3. When studio_tg_items share updates to 更新至24集, E24 becomes eligible without re-dispatching E23!
	_, err = db.Exec(`UPDATE studio_tg_items SET payload = '{"title":"心诉 更新至24集 2160p","share_url":"https://115cdn.com/s/swsame99?password=aaaa","access_code":"aaaa","media":{"media_type":"tv","tmdb_id":279405,"title":"心诉","year":"2026"}}' WHERE id = 'st-same'`)
	if err != nil {
		t.Fatal(err)
	}
	cands2 := selectTGFollowCandidates(ctx, db, 279405, "心诉", "2026", 1, opts)
	if len(cands2) != 1 || !slices.Equal(cands2[0].matchedEpisodes, []int{24}) {
		t.Fatalf("expected updated live share to dispatch only [24], got %+v", cands2)
	}
}

func TestHHKanMultiSearcherAndAutoDispatchStrictGuards(t *testing.T) {
	ctx := context.Background()
	curYear := time.Now().Year()
	curYearStr := strconv.Itoa(curYear)
	nextYear := curYear + 1
	nextYearStr := strconv.Itoa(nextYear)
	var mode string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/search":
			switch mode {
			case "movie_bad_mix":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"items": []map[string]any{
						{"i": 0, "vodId": "tv-leak", "title": "狼牙行动", "year": curYearStr, "type": "剧集", "texts": []string{"剧集", "更新至54集"}},
						{"i": 1, "vodId": "old-year", "title": "人工智能", "year": "2001", "type": "电影"},
						{"i": 2, "vodId": "wrong-seq", "title": "养蜂人", "year": curYearStr, "type": "电影"},
						{"i": 3, "vodId": "good-mov", "title": "猛鬼乐园", "year": curYearStr, "type": "电影"},
					},
				})
			case "short_drama":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"items": []map[string]any{
						{"i": 0, "vodId": "sd-1", "title": "不羡鸳鸯只羡仙", "year": curYearStr, "type": "短剧", "texts": []string{"短剧", "更新至8集"}},
					},
				})
			}
		case "/bt":
			switch r.URL.Query().Get("vodId") {
			case "tv-leak":
				_ = json.NewEncoder(w).Encode(map[string]any{"title": "狼牙行动", "has_bt": true, "count": 1, "bt_items": []map[string]any{{"j": 0, "magnetId": "m-tv", "name": "[全集打包] 狼牙行动 S01 [全54集]"}}})
			case "old-year":
				_ = json.NewEncoder(w).Encode(map[string]any{"title": "人工智能", "has_bt": true, "count": 1, "bt_items": []map[string]any{{"j": 0, "magnetId": "m-old", "name": "人工智能 2001 1080p"}}})
			case "wrong-seq":
				_ = json.NewEncoder(w).Encode(map[string]any{"title": "养蜂人", "has_bt": true, "count": 1, "bt_items": []map[string]any{{"j": 0, "magnetId": "m-seq", "name": "养蜂人 " + curYearStr + " 1080p"}}})
			case "good-mov":
				_ = json.NewEncoder(w).Encode(map[string]any{"title": "猛鬼乐园", "has_bt": true, "count": 2, "bt_items": []map[string]any{
					{"j": 0, "magnetId": "m-mov-tv", "name": "[连载分集] 猛鬼乐园 [第01集]"},
					{"j": 1, "magnetId": "m-mov-ok", "name": "猛鬼乐园[简繁英字幕].Kijsada.Paradise." + curYearStr + ".1080p.NF.WEB-DL.DDP.5.1.H.264-DreamHD"},
				}})
			case "sd-1":
				_ = json.NewEncoder(w).Encode(map[string]any{"title": "不羡鸳鸯只羡仙", "has_bt": true, "count": 1, "bt_items": []map[string]any{
					{"j": 0, "magnetId": "m-sd", "name": "[连载分集] · 不羡鸳鸯只羡仙[短剧][第06-08集][国语音轨/简繁英字幕]." + curYearStr + ".2160p.WEB-DL.DDP5.1.H265.HDR-MiniTV"},
				}})
			}
		case "/magnet":
			switch r.URL.Query().Get("magnetId") {
			case "m-mov-ok":
				_ = json.NewEncoder(w).Encode(map[string]any{"name": "猛鬼乐园[简繁英字幕].Kijsada.Paradise." + curYearStr + ".1080p.NF.WEB-DL.DDP.5.1.H.264-DreamHD", "magnet": "magnet:?xt=urn:btih:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"})
			case "m-sd":
				_ = json.NewEncoder(w).Encode(map[string]any{"name": "[连载分集] · 不羡鸳鸯只羡仙[短剧][第06-08集]." + curYearStr + ".2160p.WEB-DL", "magnet": "magnet:?xt=urn:btih:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"})
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	fake115 := &fakeHHKan115Client{}
	pluginsSvc := plugins.NewService(plugins.WithCloud115Client(fake115))
	if err := pluginsSvc.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := pluginsSvc.SavePluginConfig(ctx, "cloud115", map[string]any{"dry_run": false, "target_cid": "cid-root"}, "test"); err != nil {
		t.Fatal(err)
	}
	pluginsSvc.SetHHKanConfigProvider(func(context.Context) (plugins.HHKanRuntimeConfig, error) {
		return plugins.HHKanRuntimeConfig{
			Enabled:          true,
			BaseURL:          srv.URL,
			DefaultLimit:     20,
			ProbeMax:         5,
			TimeoutSeconds:   30,
			OfflineTargetCID: "cid-hhkan",
			OfflineDryRun:    false,
		}, nil
	})

	searcher := NewHHKanMultiSearcher(pluginsSvc)

	// 1. MultiSearcher: movie rejects TV, wrong year, wrong sequel, TV-tagged BT; accepts valid movie.
	mode = "movie_bad_mix"
	rows, err := searcher(ctx, resources.Query{Title: "猛鬼乐园", MediaType: "movie", TMDBID: 2002, Year: curYear})
	if err != nil || len(rows) != 1 || rows[0]["magnet_id"] != "m-mov-ok" {
		t.Fatalf("expected only m-mov-ok, got err=%v rows=%+v", err, rows)
	}
	if _, err := searcher(ctx, resources.Query{Title: "养蜂人2", MediaType: "movie", TMDBID: 1009, Year: nextYear}); !errors.Is(err, resources.NoMatch) {
		t.Fatalf("expected NoMatch for unreleased future movie, got %v", err)
	}

	// 2. Short drama policy in MultiSearcher: reject without TMDB, allow with TMDB.
	mode = "short_drama"
	if _, err := searcher(ctx, resources.Query{Title: "不羡鸳鸯只羡仙", MediaType: "tv", TMDBID: 0, Year: curYear, Season: 1}); !errors.Is(err, resources.NoMatch) {
		t.Fatalf("expected NoMatch for short drama without TMDB, got %v", err)
	}
	sdRows, err := searcher(ctx, resources.Query{Title: "不羡鸳鸯只羡仙", MediaType: "tv", TMDBID: 347120, Year: curYear, Season: 1})
	if err != nil || len(sdRows) != 1 || sdRows[0]["magnet_id"] != "m-sd" {
		t.Fatalf("expected TMDB short drama hit, got err=%v rows=%+v", err, sdRows)
	}

	// 3. Auto-dispatch non-follow: movie accepts valid BT and rejects TV/future movie.
	mode = "movie_bad_mix"
	hit, err := searchAndOfflineHHKan(ctx, pluginsSvc, "movie", "猛鬼乐园", curYearStr, 0, nil, nil, false)
	if err != nil || hit == nil || hit.Provider != "hhkan" {
		t.Fatalf("expected valid movie auto-dispatch hit, got hit=%+v err=%v", hit, err)
	}
	hitFuture, err := searchAndOfflineHHKan(ctx, pluginsSvc, "movie", "养蜂人2", nextYearStr, 0, nil, nil, false)
	if err != nil || hitFuture != nil {
		t.Fatalf("expected nil for future movie auto-dispatch, got hit=%+v err=%v", hitFuture, err)
	}
	// Verify pickHHKanBTItem rejects TV markers and short drama for movie.
	if _, ok := pickHHKanBTItem([]plugins.HHKanBTItem{
		{J: 0, Name: "[全集打包] 某片 S01 [全12集]"},
		{J: 1, Name: "某片[短剧][全20集]"},
	}, "movie", 0, nil); ok {
		t.Fatal("pickHHKanBTItem must reject TV/short-drama items for movie")
	}
}
