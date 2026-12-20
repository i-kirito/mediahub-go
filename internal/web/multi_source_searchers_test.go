package web

import (
	"context"
	"database/sql"
	"testing"

	_ "modernc.org/sqlite"

	"mediahub-go/internal/domain/resources"
)

func TestNewTGMultiSearcherFinds115AndQuarkShares(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer db.Close()

	_, err = db.Exec(`
		CREATE TABLE tg_channel_monitor_state (
			dedupe_key TEXT PRIMARY KEY,
			channel TEXT,
			title TEXT,
			tmdb_id TEXT,
			season INTEGER,
			episode INTEGER,
			match_kind TEXT,
			share_url TEXT,
			updated_at TEXT
		);
		CREATE TABLE studio_tg_items (
			id TEXT PRIMARY KEY,
			channel TEXT,
			share_key TEXT,
			payload TEXT,
			created_at TEXT,
			updated_at TEXT
		);
		INSERT INTO tg_channel_monitor_state(dedupe_key, channel, title, tmdb_id, season, episode, match_kind, share_url, updated_at)
		VALUES
			('k1', 'movie_115_chan', '沙丘2 2160p', '693134', 0, 0, 'request', 'https://115cdn.com/s/sw3abc123', '2026-12-20 10:00:00'),
			('k2', 'wrong_chan', '沙丘2 冲突TMDB', '999999', 0, 0, 'request', 'https://115cdn.com/s/sw3wrong', '2026-12-20 10:01:00'),
			('k3', 'dune1_chan', '沙丘', '', 0, 0, 'request', 'https://115cdn.com/s/sw3dune1', '2026-12-20 10:01:30'),
			('k4', 'tv_s1', '测试剧集 S01', '77777', 1, 0, 'request', 'https://115cdn.com/s/sw3tvs1', '2026-12-20 10:01:40'),
			('k5', 'tv_s2', '测试剧集 S02', '77777', 2, 0, 'request', 'https://115cdn.com/s/sw3tvs2', '2026-12-20 10:01:50');
		INSERT INTO studio_tg_items(id, channel, share_key, payload, created_at, updated_at)
		VALUES
			('s0', 'movie_115_chan', 'k1_dup', '{"resource_name":"沙丘2 2160p","share_url":"https://115.com/s/sw3abc123","access_code":"xyzw","size":"32.1GB","media":{"title":"沙丘2","tmdb_id":693134,"media_type":"movie"}}', '2026-12-20 10:01:55', '2026-12-20 10:01:55'),
			('s1', 'quark_share_chan', 'qk1', '{"resource_name":"沙丘2 4K REMUX","share_url":"https://pan.quark.cn/s/ab12cd34ef56","access_code":"8888","size":"45.2GB","media":{"title":"沙丘2","tmdb_id":693134,"media_type":"movie"}}', '2026-12-20 10:02:00', '2026-12-20 10:02:00');
	`)
	if err != nil {
		t.Fatalf("seed sqlite: %v", err)
	}

	searcher := NewTGMultiSearcher(db, nil)
	rows, err := searcher(context.Background(), resources.Query{
		Title:     "沙丘2",
		TMDBID:    693134,
		MediaType: "movie",
		Limit:     10,
	})
	if err != nil {
		t.Fatalf("search failed: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("expected 2 matches (115 merged + quark, excluding 沙丘 and wrong TMDB), got %d: %#v", len(rows), rows)
	}
	if rows[0]["pan_type"] != "115" || rows[0]["passcode"] != "xyzw" || rows[0]["share_size"] != "32.1GB" {
		t.Fatalf("expected passcode & size merged from studio_tg_items onto 115 row: %#v", rows[0])
	}
	if rows[1]["pan_type"] != "quark" || rows[1]["passcode"] != "8888" {
		t.Fatalf("unexpected quark row: %#v", rows[1])
	}

	// Verify TV season filtering rejects S01 when searching S02
	tvRows, err := searcher(context.Background(), resources.Query{
		Title:     "测试剧集",
		TMDBID:    77777,
		MediaType: "tv",
		Season:    2,
		Limit:     10,
	})
	if err != nil {
		t.Fatalf("tv search failed: %v", err)
	}
	if len(tvRows) != 1 || tvRows[0]["share_url"] != "https://115cdn.com/s/sw3tvs2" {
		t.Fatalf("expected only S02 match, got %#v", tvRows)
	}
}

func TestTitlesMatchManualPreventsFalsePositives(t *testing.T) {
	if titlesMatchManual(normalizeBaseTitleKey("沙丘2"), normalizeBaseTitleKey("沙丘")) {
		t.Fatal("沙丘2 must not match 沙丘")
	}
	if titlesMatchManual(normalizeBaseTitleKey("英雄"), normalizeBaseTitleKey("射雕英雄传")) {
		t.Fatal("英雄 must not match 射雕英雄传")
	}
	if !titlesMatchManual(normalizeBaseTitleKey("沙丘2"), normalizeBaseTitleKey("沙丘2 2160p")) {
		t.Fatal("沙丘2 should match 沙丘2 2160p")
	}
}
