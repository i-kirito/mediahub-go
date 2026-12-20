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
			('k1', 'movie_115_chan', '沙丘2 2160p', '693134', 0, 0, 'request', 'https://115cdn.com/s/sw3abc123?password=xyzw', '2026-12-20 10:00:00'),
			('k2', 'wrong_chan', '沙丘2 冲突TMDB', '999999', 0, 0, 'request', 'https://115cdn.com/s/sw3wrong', '2026-12-20 10:01:00');
		INSERT INTO studio_tg_items(id, channel, share_key, payload, created_at, updated_at)
		VALUES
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
		t.Fatalf("expected 2 matches (115 + quark), got %d: %#v", len(rows), rows)
	}
	if rows[0]["pan_type"] != "115" || rows[1]["pan_type"] != "quark" {
		t.Fatalf("unexpected pan types: %#v", rows)
	}
	if rows[1]["passcode"] != "8888" {
		t.Fatalf("expected quark passcode 8888, got %#v", rows[1]["passcode"])
	}
}
