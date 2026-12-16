package playback

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"mediahub-go/internal/platform/logx"
)

func openSourcePlaybackDB(t *testing.T, path string) *sql.DB {
	t.Helper()
	conn, err := sql.Open("sqlite", "file:"+filepath.ToSlash(path)+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatalf("open source db: %v", err)
	}
	conn.SetMaxOpenConns(1)
	if _, err := conn.Exec(`
		PRAGMA journal_mode = WAL;
		PRAGMA wal_autocheckpoint = 0;
		CREATE TABLE IF NOT EXISTS PlaybackActivity (
			DateCreated DATETIME NOT NULL,
			UserId TEXT,
			ItemId TEXT,
			ItemType TEXT,
			ItemName TEXT,
			PlaybackMethod TEXT,
			ClientName TEXT,
			DeviceName TEXT,
			PlayDuration INT,
			PauseDuration INT,
			RemoteAddress TEXT,
			TranscodeReasons TEXT,
			UserName TEXT,
			Client TEXT,
			Location TEXT,
			ISP TEXT,
			RemoteEndPoint TEXT,
			PlayPositionTicks INTEGER,
			AudioCodec TEXT,
			VideoCodec TEXT,
			SubtitleCodec TEXT,
			AudioChannels INTEGER,
			Height INTEGER,
			Width INTEGER,
			VideoRange TEXT,
			Season TEXT,
			Episode TEXT,
			RunTimeTicks INTEGER,
			IsActive INTEGER,
			PlaySessionId TEXT
		);
		CREATE TABLE IF NOT EXISTS UserList (
			UserId TEXT,
			UserName TEXT
		);
	`); err != nil {
		_ = conn.Close()
		t.Fatalf("create PlaybackActivity schema: %v", err)
	}
	return conn
}

func TestSnapshotSyncerMissingSourceGracefulDegradation(t *testing.T) {
	dir := t.TempDir()
	var logBuf bytes.Buffer
	logger := logx.New(logx.Options{Writer: &logBuf, Format: "json", Level: "warn"})

	syncer := NewSnapshotSyncer(SyncerConfig{
		SourcePath:   filepath.Join(dir, "nonexistent_playback_reporting.db"),
		SnapshotPath: filepath.Join(dir, "playback-reporting.snapshot.db"),
		Interval:     30 * time.Second,
		Logger:       logger,
	})

	res, err := syncer.SyncOnce(context.Background())
	if err != nil {
		t.Fatalf("expected graceful degradation without error, got %v", err)
	}
	if !res.Skipped || res.Reason != "source_missing" {
		t.Fatalf("expected Skipped=true Reason=source_missing, got %+v", res)
	}

	reader := NewPlaybackReader(ReaderConfig{SnapshotPath: syncer.SnapshotPath()})
	defer reader.Close()
	if _, err := reader.GetSummary(context.Background(), 7); !errors.Is(err, ErrSnapshotUnavailable) {
		t.Fatalf("expected ErrSnapshotUnavailable when snapshot missing, got %v", err)
	}
}

func TestSnapshotSyncerWALAtomicCopyAndSkip(t *testing.T) {
	dir := t.TempDir()
	srcPath := filepath.Join(dir, "playback_reporting.db")
	snapPath := filepath.Join(dir, "data", "playback-reporting.snapshot.db")

	srcDB := openSourcePlaybackDB(t, srcPath)
	defer srcDB.Close()

	// Insert rows while wal_autocheckpoint=0 so data lives in the -wal file!
	_, err := srcDB.Exec(`
		INSERT INTO UserList (UserId, UserName) VALUES ('u-1', 'Alice'), ('u-1', 'Alice');
		INSERT INTO PlaybackActivity (DateCreated, UserId, ItemId, ItemType, ItemName, PlaybackMethod, ClientName, DeviceName, PlayDuration, RemoteAddress)
		VALUES ('2026-12-14 20:15:00', 'u-1', 'mv-1', 'Movie', 'Dune', 'DirectPlay', 'Infuse', 'Apple TV', 3600, '192.168.1.10');
	`)
	if err != nil {
		t.Fatalf("insert initial row: %v", err)
	}

	syncer := NewSnapshotSyncer(SyncerConfig{
		SourcePath:   srcPath,
		SnapshotPath: snapPath,
		Interval:     30 * time.Second,
	})

	ctx := context.Background()
	res1, err := syncer.SyncOnce(ctx)
	if err != nil {
		t.Fatalf("first SyncOnce: %v", err)
	}
	if !res1.Synced || res1.SnapshotBytes <= 0 {
		t.Fatalf("expected synced snapshot, got %+v", res1)
	}

	// Ensure no stray -wal remains next to the target snapshot.
	if _, err := os.Stat(snapPath + "-wal"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected no target -wal file after DELETE checkpoint, err=%v", err)
	}

	// Second SyncOnce with unchanged source must skip.
	res2, err := syncer.SyncOnce(ctx)
	if err != nil || !res2.Skipped || res2.Reason != "unchanged" {
		t.Fatalf("expected unchanged skip, got res=%+v err=%v", res2, err)
	}

	fixedNow := time.Date(2026, 12, 15, 3, 0, 0, 0, time.UTC)
	reader := NewPlaybackReader(ReaderConfig{
		SnapshotPath: snapPath,
		NowFunc:      func() time.Time { return fixedNow },
	})
	defer reader.Close()

	sum1, err := reader.GetSummary(ctx, 7)
	if err != nil {
		t.Fatalf("GetSummary 1: %v", err)
	}
	if sum1.TotalPlays != 1 || sum1.TotalDurationSeconds != 3600 {
		t.Fatalf("expected 1 play / 3600s from WAL data, got %+v", sum1)
	}

	// Append a second row to source DB (in WAL) and re-sync; reader must hot-swap to new inode.
	_, err = srcDB.Exec(`
		INSERT INTO PlaybackActivity (DateCreated, UserId, ItemId, ItemType, ItemName, PlaybackMethod, ClientName, DeviceName, PlayDuration, RemoteAddress)
		VALUES ('2026-12-15 01:30:00', 'u-2', 'mv-2', 'Movie', 'Interstellar', 'Transcode', 'Emby Web', 'Chrome', 1800, '192.168.1.20');
	`)
	if err != nil {
		t.Fatalf("insert second row: %v", err)
	}

	res3, err := syncer.SyncOnce(ctx)
	if err != nil || !res3.Synced {
		t.Fatalf("expected re-sync after source update, got res=%+v err=%v", res3, err)
	}

	sum2, err := reader.GetSummary(ctx, 7)
	if err != nil {
		t.Fatalf("GetSummary 2: %v", err)
	}
	if sum2.TotalPlays != 2 || sum2.TotalDurationSeconds != 5400 {
		t.Fatalf("expected 2 plays / 5400s after atomic swap, got %+v", sum2)
	}
}

func TestPlaybackReaderAllAnalyticsQueries(t *testing.T) {
	dir := t.TempDir()
	srcPath := filepath.Join(dir, "playback_reporting.db")
	snapPath := filepath.Join(dir, "playback-reporting.snapshot.db")

	srcDB := openSourcePlaybackDB(t, srcPath)
	defer srcDB.Close()

	// Seed rich data:
	// Fixed "now" = 2026-12-15 12:00:00 UTC.
	// 7-day cutoff = 2026-12-08 12:00:00 UTC.
	// Note duplicate rows in UserList to assert JOIN does not inflate aggregates!
	_, err := srcDB.Exec(`
		INSERT INTO UserList (UserId, UserName) VALUES
			('u-alice', 'Alice'),
			('u-alice', 'Alice'),
			('u-bob', 'Bob');
		INSERT INTO PlaybackActivity (DateCreated, UserId, UserName, ItemId, ItemType, ItemName, PlaybackMethod, ClientName, DeviceName, PlayDuration, RemoteAddress) VALUES
			-- Within 7 days:
			('2026-12-14 20:10:00', 'u-alice', '', 'mv-dune', 'Movie', 'Dune', 'DirectPlay', 'Infuse', 'Apple TV', 3600, '10.0.0.1'),
			('2026-12-14 21:05:00', 'u-alice', '', 'mv-dune', 'Movie', 'Dune', 'DirectPlay', 'Infuse', 'iPad', 1200, '10.0.0.2'),
			('2026-12-15 08:30:00', 'u-bob', 'Bob', 'ep-1', 'Episode', 'Silo S01E01', 'Transcode', 'Emby Web', 'Chrome', 2400, '10.0.0.3'),
			('2026-12-15 20:45:00', 'u-bob', '', 'mv-dune', 'Movie', 'Dune', 'DirectPlay', 'Infuse', 'iPhone', 1800, '10.0.0.4'),
			-- Outside 7 days (20 days old):
			('2026-11-20 10:00:00', 'u-old', 'OldUser', 'mv-old', 'Movie', 'Matrix', 'DirectPlay', 'Kodi', 'Shield', 5000, '10.0.0.9');
	`)
	if err != nil {
		t.Fatalf("seed PlaybackActivity: %v", err)
	}

	syncer := NewSnapshotSyncer(SyncerConfig{SourcePath: srcPath, SnapshotPath: snapPath})
	if _, err := syncer.SyncOnce(context.Background()); err != nil {
		t.Fatalf("SyncOnce: %v", err)
	}

	fixedNow := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	reader := NewPlaybackReader(ReaderConfig{
		SnapshotPath: snapPath,
		NowFunc:      func() time.Time { return fixedNow },
	})
	defer reader.Close()
	ctx := context.Background()

	// 1. Summary (7d vs all-time)
	sum7, err := reader.GetSummary(ctx, 7)
	if err != nil {
		t.Fatalf("GetSummary(7): %v", err)
	}
	if sum7.TotalPlays != 4 || sum7.TotalDurationSeconds != 9000 || sum7.UniqueUsers != 2 || sum7.UniqueItems != 2 {
		t.Fatalf("unexpected 7d summary: %+v", sum7)
	}

	sumAll, err := reader.GetSummary(ctx, 0)
	if err != nil {
		t.Fatalf("GetSummary(0): %v", err)
	}
	if sumAll.TotalPlays != 5 || sumAll.TotalDurationSeconds != 14000 || sumAll.UniqueUsers != 3 {
		t.Fatalf("unexpected all-time summary: %+v", sumAll)
	}

	// 2. Top Users (Alice: 4800s / 2 plays, Bob: 4200s / 2 plays)
	topUsers, err := reader.GetTopUsers(ctx, 7, 10)
	if err != nil {
		t.Fatalf("GetTopUsers: %v", err)
	}
	if len(topUsers) != 2 || topUsers[0].UserName != "Alice" || topUsers[0].TotalDurationSeconds != 4800 || topUsers[0].PlayCount != 2 {
		t.Fatalf("unexpected top users: %+v", topUsers)
	}
	if topUsers[1].UserName != "Bob" || topUsers[1].TotalDurationSeconds != 4200 {
		t.Fatalf("unexpected second top user: %+v", topUsers[1])
	}

	// 3. Top Items (Dune: 3 plays / 6600s / 2 users, Silo: 1 play / 2400s)
	topItems, err := reader.GetTopItems(ctx, 7, 10)
	if err != nil {
		t.Fatalf("GetTopItems: %v", err)
	}
	if len(topItems) != 2 || topItems[0].ItemID != "mv-dune" || topItems[0].PlayCount != 3 || topItems[0].TotalDurationSeconds != 6600 || topItems[0].UniqueUsers != 2 {
		t.Fatalf("unexpected top items: %+v", topItems)
	}

	// 4. Daily Trend (2026-12-14: 2 plays/4800s, 2026-12-15: 2 plays/4200s)
	daily, err := reader.GetDailyTrend(ctx, 7)
	if err != nil {
		t.Fatalf("GetDailyTrend: %v", err)
	}
	if len(daily) != 2 || daily[0].Date != "2026-12-14" || daily[0].PlayCount != 2 || daily[1].Date != "2026-12-15" || daily[1].TotalDurationSeconds != 4200 {
		t.Fatalf("unexpected daily trend: %+v", daily)
	}

	// 5. Hourly Trend (24 buckets: hour 20 -> 2 plays/5400s, hour 21 -> 1/1200s, hour 8 -> 1/2400s)
	hourly, err := reader.GetHourlyTrend(ctx, 7)
	if err != nil {
		t.Fatalf("GetHourlyTrend: %v", err)
	}
	if len(hourly) != 24 {
		t.Fatalf("expected 24 hourly buckets, got %d", len(hourly))
	}
	if hourly[20].PlayCount != 2 || hourly[20].TotalDurationSeconds != 5400 || hourly[8].PlayCount != 1 || hourly[21].PlayCount != 1 {
		t.Fatalf("unexpected hourly buckets: h8=%+v h20=%+v h21=%+v", hourly[8], hourly[20], hourly[21])
	}

	// 6. Client Distribution (Infuse: 3 plays / 6600s, Emby Web: 1 play / 2400s)
	clients, err := reader.GetClientDistribution(ctx, 7, 10)
	if err != nil {
		t.Fatalf("GetClientDistribution: %v", err)
	}
	if len(clients) != 2 || clients[0].ClientName != "Infuse" || clients[0].PlayCount != 3 || clients[1].ClientName != "Emby Web" {
		t.Fatalf("unexpected client distribution: %+v", clients)
	}

	// 7. Recent Activity pagination and user filter
	recent, err := reader.GetRecentActivity(ctx, 2, 0, "")
	if err != nil {
		t.Fatalf("GetRecentActivity: %v", err)
	}
	if len(recent) != 2 || recent[0].DateCreated != "2026-12-15 20:45:00" || recent[0].UserName != "Bob" {
		t.Fatalf("unexpected recent activity: %+v", recent)
	}

	aliceRecent, err := reader.GetRecentActivity(ctx, 10, 0, "u-alice")
	if err != nil {
		t.Fatalf("GetRecentActivity(u-alice): %v", err)
	}
	if len(aliceRecent) != 2 || aliceRecent[0].UserName != "Alice" {
		t.Fatalf("unexpected alice recent activity: %+v", aliceRecent)
	}
}

func TestConcurrentSyncAndReadRace(t *testing.T) {
	dir := t.TempDir()
	srcPath := filepath.Join(dir, "playback_reporting.db")
	snapPath := filepath.Join(dir, "playback-reporting.snapshot.db")

	srcDB := openSourcePlaybackDB(t, srcPath)
	defer srcDB.Close()

	_, err := srcDB.Exec(`
		INSERT INTO PlaybackActivity (DateCreated, UserId, UserName, ItemId, ItemType, ItemName, ClientName, PlayDuration)
		VALUES ('2026-12-15 02:00:00', 'u-1', 'Alice', 'mv-1', 'Movie', 'SeedMovie', 'Infuse', 600);
	`)
	if err != nil {
		t.Fatalf("seed row: %v", err)
	}

	syncer := NewSnapshotSyncer(SyncerConfig{
		SourcePath:   srcPath,
		SnapshotPath: snapPath,
		Interval:     25 * time.Millisecond,
	})
	if _, err := syncer.SyncOnce(context.Background()); err != nil {
		t.Fatalf("initial SyncOnce: %v", err)
	}

	reader := NewPlaybackReader(ReaderConfig{
		SnapshotPath: snapPath,
		NowFunc:      func() time.Time { return time.Date(2026, 12, 15, 3, 0, 0, 0, time.UTC) },
	})
	defer reader.Close()

	ctx, cancel := context.WithCancel(context.Background())
	syncer.Start(ctx)

	var wg sync.WaitGroup
	errCh := make(chan error, 64)

	// Writer continuously mutating source DB while snapshots run.
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 8; i++ {
			_, wErr := srcDB.Exec(
				`INSERT INTO PlaybackActivity (DateCreated, UserId, UserName, ItemId, ItemType, ItemName, ClientName, PlayDuration)
				 VALUES (?, 'u-1', 'Alice', ?, 'Movie', ?, 'Infuse', 300)`,
				fmt.Sprintf("2026-12-15 02:%02d:00", i+1),
				fmt.Sprintf("mv-%d", i+2),
				fmt.Sprintf("Movie-%d", i+2),
			)
			if wErr != nil {
				errCh <- wErr
				return
			}
			time.Sleep(15 * time.Millisecond)
		}
	}()

	// 8 concurrent readers querying during live atomic snapshot swaps.
	for rIdx := 0; rIdx < 8; rIdx++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				if _, qErr := reader.GetSummary(ctx, 7); qErr != nil && !errors.Is(qErr, context.Canceled) {
					errCh <- fmt.Errorf("reader %d GetSummary: %w", id, qErr)
					return
				}
				if _, qErr := reader.GetTopItems(ctx, 7, 5); qErr != nil && !errors.Is(qErr, context.Canceled) {
					errCh <- fmt.Errorf("reader %d GetTopItems: %w", id, qErr)
					return
				}
				if _, qErr := reader.GetRecentActivity(ctx, 5, 0, ""); qErr != nil && !errors.Is(qErr, context.Canceled) {
					errCh <- fmt.Errorf("reader %d GetRecentActivity: %w", id, qErr)
					return
				}
				time.Sleep(5 * time.Millisecond)
			}
		}(rIdx)
	}

	wg.Wait()
	cancel()
	syncer.Wait()
	close(errCh)

	for qErr := range errCh {
		t.Fatalf("concurrent sync/read error: %v", qErr)
	}

	// Final sync & verify all 9 rows are visible.
	if _, err := syncer.SyncOnce(context.Background()); err != nil {
		t.Fatalf("final SyncOnce: %v", err)
	}
	finalSum, err := reader.GetSummary(context.Background(), 7)
	if err != nil {
		t.Fatalf("final GetSummary: %v", err)
	}
	if finalSum.TotalPlays != 9 {
		t.Fatalf("expected 9 total plays after concurrent writes, got %+v", finalSum)
	}
	if st := syncer.Status(); st.SyncCount < 2 {
		t.Fatalf("expected at least 2 completed syncs, got %+v", st)
	}
}
