package community

import (
	"context"
	"strings"
	"testing"
	"time"

	"mediahub-go/internal/gateway/moviepilot"
)

type fakeTransferHistoryClient struct {
	configured bool
	items      []moviepilot.TransferHistoryItem
	calls      int
}

func (f *fakeTransferHistoryClient) Configured() bool { return f.configured }
func (f *fakeTransferHistoryClient) ListTransferHistory(_ context.Context, _, _ int) ([]moviepilot.TransferHistoryItem, error) {
	f.calls++
	return f.items, nil
}

func TestTransferMismatchPatrol_AlertsAndDeduplicates(t *testing.T) {
	svc, _, nowPtr := newFBZSyncFixture(t)
	now := time.Date(2026, 12, 21, 5, 30, 0, 0, time.UTC)
	*nowPtr = now

	// Seed a waiting_library request updated 30 minutes ago (older than 15m threshold).
	reqUpdated := now.Add(-30 * time.Minute).Format(time.RFC3339)
	_, err := svc.dbWriter.Exec(`
		INSERT INTO media_requests (tmdb_id, media_type, title, year, status, season, created_at, updated_at)
		VALUES (20453, 'movie', '三傻大闹宝莱坞', '2009', 7, 0, ?, ?)`, reqUpdated, reqUpdated)
	if err != nil {
		t.Fatalf("insert waiting request: %v", err)
	}

	// Also seed a second request that failed during transfer.
	_, err = svc.dbWriter.Exec(`
		INSERT INTO media_requests (tmdb_id, media_type, title, year, status, season, created_at, updated_at)
		VALUES (96738, 'tv', '大明风华', '2019', 7, 1, ?, ?)`, reqUpdated, reqUpdated)
	if err != nil {
		t.Fatalf("insert failed-transfer request: %v", err)
	}

	// Also seed a fresh request updated 5 minutes ago (must NOT trigger yet).
	freshUpdated := now.Add(-5 * time.Minute).Format(time.RFC3339)
	_, err = svc.dbWriter.Exec(`
		INSERT INTO media_requests (tmdb_id, media_type, title, year, status, season, created_at, updated_at)
		VALUES (55555, 'movie', '新鲜电影', '2025', 7, 0, ?, ?)`, freshUpdated, freshUpdated)
	if err != nil {
		t.Fatalf("insert fresh request: %v", err)
	}

	recDate := now.Add(-20 * time.Minute).In(time.Local).Format("2006-01-02 15:04:05")
	mp := &fakeTransferHistoryClient{
		configured: true,
		items: []moviepilot.TransferHistoryItem{
			{
				ID:     702580,
				Src:    "/115open/115转存/电影/三傻大闹宝莱坞.3 Idiots.2009.Remux.mkv",
				Dest:   "/115open/115/115影视/电影/外语电影/白痴们 (2026) {tmdbid=445466}/白痴们.mkv",
				Title:  "白痴们",
				Year:   "2026",
				TMDBID: 445466,
				Status: true,
				Date:   recDate,
			},
			{
				ID:     702531,
				Src:    "/115open/115转存/剧集/大明风华 (2019) {tmdbid=96738}/S01E13.mp4",
				Title:  "大明风华",
				Year:   "2019",
				TMDBID: 96738,
				Status: false,
				ErrMsg: "移动文件失败",
				Date:   recDate,
			},
			{
				ID:     702599,
				Src:    "/115open/115转存/电影/新鲜电影 (2025) {tmdbid=55555}/movie.mkv",
				Dest:   "/115open/115/115影视/电影/错误片 (2020) {tmdbid=99999}/movie.mkv",
				Title:  "错误片",
				Year:   "2020",
				TMDBID: 99999,
				Status: true,
				Date:   recDate,
			},
		},
	}

	var notices []string
	svc.AttachTransferMismatchPatrol(mp, func(_ context.Context, msg string) error {
		notices = append(notices, msg)
		return nil
	})

	// First patrol run: should fire 2 alerts (1 mismatch + 1 transfer failure), skip fresh request.
	svc.patrolWaitingLibraryTransfers(context.Background())
	if len(notices) != 2 {
		t.Fatalf("expected 2 alerts on first run, got %d: %#v", len(notices), notices)
	}
	joined := strings.Join(notices, "\n---\n")
	if !strings.Contains(joined, "疑似 TMDB 误识别入库") || !strings.Contains(joined, "445466") || !strings.Contains(joined, "20453") {
		t.Fatalf("missing mismatch alert details: %s", joined)
	}
	if !strings.Contains(joined, "整理入库失败") || !strings.Contains(joined, "移动文件失败") {
		t.Fatalf("missing failure alert details: %s", joined)
	}

	// Second patrol run: must deduplicate and emit 0 new alerts.
	svc.patrolWaitingLibraryTransfers(context.Background())
	if len(notices) != 2 {
		t.Fatalf("expected deduplicated 2 total alerts on second run, got %d", len(notices))
	}
}
