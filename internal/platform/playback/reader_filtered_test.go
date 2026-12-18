package playback

import (
	"context"
	"testing"
	"time"
)

// TestPlaybackReaderGetTopItemsFiltered covers the content-ranking SQL filters:
// half-open time window, user filter, type allow/deny lists and duration sort.
func TestPlaybackReaderGetTopItemsFiltered(t *testing.T) {
	dir := t.TempDir()
	srcPath := dir + "/playback_reporting.db"
	snapPath := dir + "/playback-reporting.snapshot.db"

	srcDB := openSourcePlaybackDB(t, srcPath)
	defer srcDB.Close()

	if _, err := srcDB.Exec(`
		INSERT INTO PlaybackActivity (DateCreated, UserId, UserName, ItemId, ItemType, ItemName, PlaybackMethod, ClientName, DeviceName, PlayDuration, RemoteAddress) VALUES
			('2026-12-14 20:10:00', 'u-alice', '', 'mv-dune', 'Movie', 'Dune', 'DirectPlay', 'Infuse', 'Apple TV', 3600, '10.0.0.1'),
			('2026-12-15 08:30:00', 'u-bob', 'Bob', 'ep-1', 'Episode', 'Silo S01E01', 'Transcode', 'Emby Web', 'Chrome', 2400, '10.0.0.3'),
			('2026-12-15 20:45:00', 'u-bob', '', 'mv-dune', 'Movie', 'Dune', 'DirectPlay', 'Infuse', 'iPhone', 1800, '10.0.0.4'),
			('2026-12-15 21:00:00', 'u-alice', '', 'tr-1', 'Trailer', 'Dune Trailer', 'DirectPlay', 'Infuse', 'iPhone', 120, '10.0.0.5'),
			('2026-11-20 10:00:00', 'u-old', 'OldUser', 'mv-old', 'Movie', 'Matrix', 'DirectPlay', 'Kodi', 'Shield', 5000, '10.0.0.9');
	`); err != nil {
		t.Fatalf("seed: %v", err)
	}

	syncer := NewSnapshotSyncer(SyncerConfig{SourcePath: srcPath, SnapshotPath: snapPath})
	if _, err := syncer.SyncOnce(context.Background()); err != nil {
		t.Fatalf("SyncOnce: %v", err)
	}
	reader := NewPlaybackReader(ReaderConfig{SnapshotPath: snapPath})
	defer reader.Close()
	ctx := context.Background()

	// Window covering 2026-12-14..2026-12-15 (Matrix excluded), movie types only.
	items, err := reader.GetTopItemsFiltered(ctx, TopItemsQuery{
		Start:     time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC),
		End:       time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC),
		ItemTypes: []string{"movie"},
		Limit:     10,
	})
	if err != nil {
		t.Fatalf("GetTopItemsFiltered: %v", err)
	}
	if len(items) != 1 || items[0].ItemID != "mv-dune" || items[0].PlayCount != 2 || items[0].TotalDurationSeconds != 5400 {
		t.Fatalf("unexpected window+type result: %+v", items)
	}

	// User filter: only u-alice rows inside the window (Dune x1 + Trailer).
	items, err = reader.GetTopItemsFiltered(ctx, TopItemsQuery{
		Start:  time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC),
		End:    time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC),
		UserID: "u-alice",
		Limit:  10,
	})
	if err != nil {
		t.Fatalf("user filter: %v", err)
	}
	if len(items) != 2 {
		t.Fatalf("unexpected user-filter result: %+v", items)
	}

	// Exclude types: window minus trailers.
	items, err = reader.GetTopItemsFiltered(ctx, TopItemsQuery{
		Start:        time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC),
		End:          time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC),
		ExcludeTypes: []string{"Trailer"},
		Limit:        10,
	})
	if err != nil {
		t.Fatalf("exclude filter: %v", err)
	}
	for _, it := range items {
		if it.ItemType == "Trailer" {
			t.Fatalf("trailer leaked through exclusion: %+v", items)
		}
	}
	if len(items) != 2 { // mv-dune + ep-1 groups (tr-1 excluded)
		t.Fatalf("unexpected exclude result: %+v", items)
	}

	// Sort by time: Silo (2400s) must lead over Dune aggregates only when
	// grouped per item; Dune window total is 5400s so Dune leads. Verify order
	// and that Limit applies.
	items, err = reader.GetTopItemsFiltered(ctx, TopItemsQuery{
		Start:      time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC),
		End:        time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC),
		SortByTime: true,
		Limit:      1,
	})
	if err != nil {
		t.Fatalf("sort by time: %v", err)
	}
	if len(items) != 1 || items[0].ItemID != "mv-dune" || items[0].TotalDurationSeconds != 5400 {
		t.Fatalf("unexpected time-sort result: %+v", items)
	}

	// No window at all: everything including Matrix.
	items, err = reader.GetTopItemsFiltered(ctx, TopItemsQuery{Limit: 50})
	if err != nil {
		t.Fatalf("unbounded: %v", err)
	}
	if len(items) != 4 {
		t.Fatalf("unbounded expected 4 grouped items, got %+v", items)
	}
}

// TestPlaybackReaderTimezoneFrameBoundary is the round-3 regression for the
// production timezone check: PlaybackActivity.DateCreated stores naive
// server-local (+8) wall-clock strings (the legacy Emby webhook writes its own
// local "Date" field), so period windows and rolling cutoffs must render in
// the same frame. With a +8 clock pinned at 02:00 local (18:00 UTC the
// previous day), "today" must cover the local calendar day — not the UTC one.
func TestPlaybackReaderTimezoneFrameBoundary(t *testing.T) {
	dir := t.TempDir()
	srcPath := dir + "/playback_reporting.db"
	snapPath := dir + "/playback-reporting.snapshot.db"

	srcDB := openSourcePlaybackDB(t, srcPath)
	defer srcDB.Close()
	if _, err := srcDB.Exec(`
		INSERT INTO PlaybackActivity (DateCreated, UserId, UserName, ItemId, ItemType, ItemName, PlaybackMethod, ClientName, DeviceName, PlayDuration, RemoteAddress) VALUES
			('2030-06-15 01:30:00', 'u1', '', 'mv-early', 'Movie', 'Early', 'DirectPlay', 'Infuse', 'TV', 600, '10.0.0.1'),
			('2030-06-14 23:30:00', 'u1', '', 'mv-prevnight', 'Movie', 'PrevNight', 'DirectPlay', 'Infuse', 'TV', 600, '10.0.0.2'),
			('2030-06-15 12:00:00', 'u1', '', 'mv-noon', 'Movie', 'Noon', 'DirectPlay', 'Infuse', 'TV', 600, '10.0.0.3');
	`); err != nil {
		t.Fatalf("seed: %v", err)
	}

	syncer := NewSnapshotSyncer(SyncerConfig{SourcePath: srcPath, SnapshotPath: snapPath})
	if _, err := syncer.SyncOnce(context.Background()); err != nil {
		t.Fatalf("SyncOnce: %v", err)
	}
	loc := time.FixedZone("CST", 8*3600)
	reader := NewPlaybackReader(ReaderConfig{
		SnapshotPath: snapPath,
		NowFunc:      func() time.Time { return time.Date(2030, 6, 15, 2, 0, 0, 0, loc) },
	})
	defer reader.Close()
	ctx := context.Background()

	// "Today" in +8 = [2030-06-15 00:00, 2030-06-16 00:00) local wall clock.
	items, err := reader.GetTopItemsFiltered(ctx, TopItemsQuery{
		Start: time.Date(2030, 6, 15, 0, 0, 0, 0, loc),
		End:   time.Date(2030, 6, 16, 0, 0, 0, 0, loc),
		Limit: 10,
	})
	if err != nil {
		t.Fatalf("GetTopItemsFiltered: %v", err)
	}
	got := map[string]bool{}
	for _, it := range items {
		got[it.ItemID] = true
	}
	if !got["mv-early"] || !got["mv-noon"] {
		t.Fatalf("today (+8) must include early-morning and midday rows: %+v", items)
	}
	if got["mv-prevnight"] {
		t.Fatalf("previous local day row must not leak into today (+8): %+v", items)
	}

	// Rolling 1-day cutoff from local 02:00 => local 2030-06-14 02:00 and
	// later; the previous-evening row (23:30) is inside, a row from 01:00
	// local on 06-14 would be outside.
	summary, err := reader.GetSummary(ctx, 1)
	if err != nil {
		t.Fatalf("GetSummary: %v", err)
	}
	// mv-early (06-15 01:30) + mv-prevnight (06-14 23:30) + mv-noon (06-15 12:00)
	// are all within the rolling day; total plays = 3.
	if summary.TotalPlays != 3 {
		t.Fatalf("rolling 1-day summary expected 3 plays, got %+v", summary)
	}
}
