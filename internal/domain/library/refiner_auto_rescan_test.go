package library

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"mediahub-go/internal/domain/notify"
)

type autoRescanStubEmby struct {
	mu           sync.Mutex
	folders      []EmbyLibrary
	items        []EmbyMediaItem
	details      map[string]*EmbyMediaItem
	listCalls    atomic.Int32
	detailCalls  atomic.Int32
	detailGate   chan struct{} // when non-nil, GetItemDetail waits until closed
	detailCalled chan string   // when non-nil, signals itemID entered GetItemDetail
	listGate     chan struct{} // when non-nil, ListItems waits until closed
}

func (e *autoRescanStubEmby) Configured() bool          { return true }
func (e *autoRescanStubEmby) Ping(context.Context) error { return nil }

func (e *autoRescanStubEmby) GetVirtualFolders(context.Context) ([]EmbyLibrary, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]EmbyLibrary(nil), e.folders...), nil
}

func (e *autoRescanStubEmby) ListItems(ctx context.Context, q EmbyItemQuery) ([]EmbyMediaItem, error) {
	if q.StartIndex > 0 {
		return nil, nil
	}
	// Count full-library scans (not single-series fast-path lookups).
	if q.SeriesID == "" {
		e.listCalls.Add(1)
		if e.listGate != nil {
			select {
			case <-e.listGate:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	var out []EmbyMediaItem
	for _, it := range e.items {
		if q.ParentID != "" && it.LibraryID != q.ParentID && it.SeriesID != q.ParentID {
			continue
		}
		if q.SeriesID != "" && it.SeriesID != q.SeriesID {
			continue
		}
		out = append(out, it)
	}
	return out, nil
}

func (e *autoRescanStubEmby) GetItemDetail(ctx context.Context, itemID string) (*EmbyMediaItem, error) {
	e.detailCalls.Add(1)
	if e.detailCalled != nil {
		select {
		case e.detailCalled <- itemID:
		default:
		}
	}
	if e.detailGate != nil {
		select {
		case <-e.detailGate:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.details != nil {
		if it, ok := e.details[itemID]; ok && it != nil {
			cp := *it
			return &cp, nil
		}
	}
	for _, it := range e.items {
		if it.ID == itemID {
			cp := it
			return &cp, nil
		}
	}
	return nil, ErrNotFound
}

func (e *autoRescanStubEmby) RefreshItem(context.Context, string) error { return nil }

func isRefinerScanning(svc *Service) bool {
	svc.refinerScan.mu.Lock()
	defer svc.refinerScan.mu.Unlock()
	return svc.refinerScan.scanning
}

func waitUntil(t *testing.T, timeout time.Duration, cond func() bool, desc string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", desc)
}

func TestRefinerAutoRescanConfigDefaultsAndClamping(t *testing.T) {
	mgr := openTestDB(t)
	ctx := context.Background()
	svc := NewService(WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer))
	if err := svc.EnsureSchema(ctx); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}

	// Simulate legacy persisted config JSON without auto_rescan_* fields.
	_, err := mgr.MediaHub.Writer.ExecContext(ctx,
		`INSERT INTO refiner_config (key, value_json, updated_at) VALUES ('default', ?, ?)`,
		`{"target_quality":"2160p","min_score_threshold":110,"batch_size_115":5}`,
		formatSQLiteTime(time.Now().UTC()),
	)
	if err != nil {
		t.Fatalf("insert legacy refiner_config: %v", err)
	}

	cfg, err := svc.GetRefinerConfig(ctx)
	if err != nil {
		t.Fatalf("GetRefinerConfig: %v", err)
	}
	if !cfg.AutoRescanEnabled() {
		t.Fatalf("expected legacy config to default auto_rescan_on_ingest=true")
	}
	if cfg.AutoRescanDebounceSec != DefaultAutoRescanDebounceSec {
		t.Fatalf("expected debounce=%d, got %d", DefaultAutoRescanDebounceSec, cfg.AutoRescanDebounceSec)
	}
	if cfg.AutoRescanMinIntervalSec != DefaultAutoRescanMinIntervalSec {
		t.Fatalf("expected min_interval=%d, got %d", DefaultAutoRescanMinIntervalSec, cfg.AutoRescanMinIntervalSec)
	}

	// Verify clamping low and high bounds.
	disabled := false
	saved, err := svc.SaveRefinerConfig(ctx, RefinerConfig{
		TargetQuality:            "2160p",
		AutoRescanOnIngest:       &disabled,
		AutoRescanDebounceSec:    5,
		AutoRescanMinIntervalSec: 10,
	})
	if err != nil {
		t.Fatalf("SaveRefinerConfig low bounds: %v", err)
	}
	if saved.AutoRescanEnabled() || saved.AutoRescanDebounceSec != MinAutoRescanDebounceSec || saved.AutoRescanMinIntervalSec != MinAutoRescanMinIntervalSec {
		t.Fatalf("unexpected clamped low config: %+v", saved)
	}

	// Saving unrelated fields without auto_rescan_on_ingest preserves existing false value.
	saved2, err := svc.SaveRefinerConfig(ctx, RefinerConfig{
		TargetQuality:            "1080p",
		AutoRescanDebounceSec:    9999,
		AutoRescanMinIntervalSec: 99999,
	})
	if err != nil {
		t.Fatalf("SaveRefinerConfig high bounds: %v", err)
	}
	if saved2.AutoRescanEnabled() {
		t.Fatalf("expected nil AutoRescanOnIngest on partial save to preserve existing false")
	}
	if saved2.AutoRescanDebounceSec != MaxAutoRescanDebounceSec || saved2.AutoRescanMinIntervalSec != MaxAutoRescanMinIntervalSec {
		t.Fatalf("unexpected clamped high config: %+v", saved2)
	}
}

func TestRefinerAutoRescanBurstCoalescesToSingleScan(t *testing.T) {
	mgr := openTestDB(t)
	ctx := context.Background()
	emby := &autoRescanStubEmby{
		folders: []EmbyLibrary{{ID: "lib-mv", Name: "外语电影"}},
		items: []EmbyMediaItem{
			{
				ID: "m1", Name: "Dune", Type: "Movie", LibraryID: "lib-mv", LibraryName: "外语电影",
				Path: "外语电影/Dune (2021)/Dune.2160p.HEVC.mkv",
				MediaSources: []EmbyMediaSource{{
					Streams: []EmbyMediaStream{{Type: "Video", Codec: "hevc", Width: 3840, Height: 2160}},
				}},
			},
		},
	}
	svc := NewService(WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer), WithEmbyClient(emby))
	svc.StartRefinerAutoRescan(ctx)
	t.Cleanup(svc.StopRefinerAutoRescan)

	svc.autoRescan.debounceOverride = 60 * time.Millisecond
	svc.autoRescan.minIntervalOverride = 120 * time.Millisecond

	// Burst of 10 NotifyMediaIngest calls within the debounce window.
	for i := 0; i < 10; i++ {
		svc.NotifyMediaIngest(ctx, "webhook:library.new")
		time.Sleep(10 * time.Millisecond)
	}

	router := chi.NewRouter()
	svc.MountRoutes(router)

	// Immediately after burst, auto_rescan_pending should be true.
	recPending := doJSONReq(t, router, http.MethodGet, "/api/refiner/scan/status", nil)
	if recPending.Code != http.StatusOK {
		t.Fatalf("scan/status code=%d", recPending.Code)
	}
	var statusResp struct {
		Status string `json:"status"`
		Data   struct {
			AutoRescanOnIngest   bool   `json:"auto_rescan_on_ingest"`
			AutoRescanPending    bool   `json:"auto_rescan_pending"`
			LastAutoRescanReason string `json:"last_auto_rescan_reason"`
			LastAutoRescanAt     string `json:"last_auto_rescan_at"`
		} `json:"data"`
	}
	_ = json.Unmarshal(recPending.Body.Bytes(), &statusResp)
	if !statusResp.Data.AutoRescanOnIngest || !statusResp.Data.AutoRescanPending {
		t.Fatalf("expected auto_rescan_on_ingest=true and auto_rescan_pending=true, got %+v", statusResp.Data)
	}

	// Wait for the coalesced scan to complete and record last_auto_rescan metadata.
	waitUntil(t, 2*time.Second, func() bool {
		snap := svc.AutoRescanStatusSnapshot()
		return emby.listCalls.Load() == 1 && !snap.Pending && snap.LastAt != ""
	}, "coalesced single scan")

	// Wait an extra debounce period to verify no stray duplicate scans fire.
	time.Sleep(120 * time.Millisecond)
	if got := emby.listCalls.Load(); got != 1 {
		t.Fatalf("expected burst of 10 calls to coalesce into exactly 1 scan, got %d", got)
	}

	recDone := doJSONReq(t, router, http.MethodGet, "/api/refiner/scan/status", nil)
	_ = json.Unmarshal(recDone.Body.Bytes(), &statusResp)
	if statusResp.Data.AutoRescanPending {
		t.Fatalf("expected auto_rescan_pending=false after scan, got %+v", statusResp.Data)
	}
	if statusResp.Data.LastAutoRescanReason != "webhook:library.new" || statusResp.Data.LastAutoRescanAt == "" {
		t.Fatalf("expected last_auto_rescan metadata populated, got %+v", statusResp.Data)
	}
}

func TestRefinerAutoRescanMinIntervalPreventsBackToBackScans(t *testing.T) {
	mgr := openTestDB(t)
	ctx := context.Background()
	emby := &autoRescanStubEmby{
		folders: []EmbyLibrary{{ID: "lib-mv", Name: "外语电影"}},
		items: []EmbyMediaItem{
			{ID: "m1", Name: "Inception", Type: "Movie", LibraryID: "lib-mv", LibraryName: "外语电影", Path: "外语电影/Inception.mkv"},
		},
	}
	svc := NewService(WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer), WithEmbyClient(emby))
	svc.StartRefinerAutoRescan(ctx)
	t.Cleanup(svc.StopRefinerAutoRescan)

	svc.autoRescan.debounceOverride = 35 * time.Millisecond
	svc.autoRescan.minIntervalOverride = 280 * time.Millisecond

	// First burst -> triggers scan #1 after ~35ms.
	svc.NotifyMediaIngest(ctx, "webhook:library.new")
	waitUntil(t, 2*time.Second, func() bool {
		return emby.listCalls.Load() == 1 && svc.AutoRescanStatusSnapshot().LastAt != ""
	}, "first auto-rescan")

	// Second burst arrives immediately after scan #1 finishes.
	for i := 0; i < 5; i++ {
		svc.NotifyMediaIngest(ctx, "webhook:library.new")
		time.Sleep(5 * time.Millisecond)
	}

	// Well past debounce (35ms), still inside minInterval (280ms): must NOT have scanned again.
	time.Sleep(110 * time.Millisecond)
	if got := emby.listCalls.Load(); got != 1 {
		t.Fatalf("min_interval failed to block back-to-back scan: expected 1, got %d", got)
	}
	if !svc.AutoRescanStatusSnapshot().Pending {
		t.Fatalf("expected follow-up scan to remain pending during min_interval cooldown")
	}

	// Once min_interval elapses, the coalesced follow-up scan executes once.
	waitUntil(t, 2*time.Second, func() bool {
		return emby.listCalls.Load() == 2 && !svc.AutoRescanStatusSnapshot().Pending && !isRefinerScanning(svc)
	}, "second auto-rescan after cooldown")

	time.Sleep(80 * time.Millisecond)
	if got := emby.listCalls.Load(); got != 2 {
		t.Fatalf("expected exactly 2 scans total, got %d", got)
	}
}

func TestRefinerAutoRescanDisabledTriggersZeroScans(t *testing.T) {
	mgr := openTestDB(t)
	ctx := context.Background()
	emby := &autoRescanStubEmby{
		folders: []EmbyLibrary{{ID: "lib-mv", Name: "外语电影"}},
		items: []EmbyMediaItem{
			{ID: "m1", Name: "Matrix", Type: "Movie", LibraryID: "lib-mv", LibraryName: "外语电影", Path: "外语电影/Matrix.mkv"},
		},
	}
	svc := NewService(WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer), WithEmbyClient(emby))
	svc.StartRefinerAutoRescan(ctx)
	t.Cleanup(svc.StopRefinerAutoRescan)

	svc.autoRescan.debounceOverride = 25 * time.Millisecond
	svc.autoRescan.minIntervalOverride = 50 * time.Millisecond

	disabled := false
	if _, err := svc.SaveRefinerConfig(ctx, RefinerConfig{
		TargetQuality:      "2160p",
		AutoRescanOnIngest: &disabled,
	}); err != nil {
		t.Fatalf("SaveRefinerConfig: %v", err)
	}

	for i := 0; i < 5; i++ {
		svc.NotifyMediaIngest(ctx, "webhook:library.new", "m1")
	}
	time.Sleep(120 * time.Millisecond)

	if got := emby.detailCalls.Load(); got != 0 {
		t.Fatalf("expected 0 fast-path GetItemDetail calls when disabled, got %d", got)
	}
	if got := emby.listCalls.Load(); got != 0 {
		t.Fatalf("expected 0 full scans when disabled, got %d", got)
	}
	if svc.AutoRescanStatusSnapshot().Pending {
		t.Fatalf("expected auto_rescan_pending=false when disabled")
	}
}

func TestRefinerAutoRescanFastPathUpgradesAndSkipsAdultLibraries(t *testing.T) {
	mgr := openTestDB(t)
	ctx := context.Background()

	upgradedMovie := &EmbyMediaItem{
		ID:          "mv-upgrade-1",
		Name:        "Interstellar",
		Type:        "Movie",
		LibraryID:   "lib-mv",
		LibraryName: "外语电影",
		Path:        "外语电影/Interstellar (2014) {tmdbid=157336}/Interstellar.2014.2160p.HEVC.DV.mkv",
		ProviderIDs: map[string]string{"Tmdb": "157336"},
		MediaSources: []EmbyMediaSource{{
			Size:            30_000_000_000,
			Bitrate:         35_000_000,
			StorageProvider: "cloud115",
			Streams: []EmbyMediaStream{
				{Type: "Video", Codec: "hevc", Width: 3840, Height: 2160, VideoRange: "DolbyVision"},
				{Type: "Audio", Codec: "truehd"},
			},
		}},
	}
	adultMovie := &EmbyMediaItem{
		ID:          "adult-1",
		Name:        "Adult Clip",
		Type:        "Movie",
		LibraryID:   "lib-adult",
		LibraryName: "小姐姐",
		Path:        "小姐姐/ABC-001/ABC-001.2160p.mkv",
		MediaSources: []EmbyMediaSource{{
			Streams: []EmbyMediaStream{{Type: "Video", Codec: "hevc", Width: 3840, Height: 2160}},
		}},
	}
	upgradedEp := &EmbyMediaItem{
		ID:                "ep-1",
		Name:              "S01E01",
		Type:              "Episode",
		LibraryID:         "lib-tv",
		LibraryName:       "欧美剧",
		SeriesID:          "series-1",
		SeriesName:        "Andor",
		ParentIndexNumber: 1,
		IndexNumber:       1,
		Path:              "欧美剧/Andor (2022) {tmdbid=83867}/Season 1/Andor.S01E01.2160p.HEVC.HDR.mkv",
		MediaSources: []EmbyMediaSource{{
			Size:    8_000_000_000,
			Bitrate: 18_000_000,
			Streams: []EmbyMediaStream{
				{Type: "Video", Codec: "hevc", Width: 3840, Height: 2160, VideoRange: "HDR10"},
				{Type: "Audio", Codec: "eac3"},
			},
		}},
	}

	emby := &autoRescanStubEmby{
		folders: []EmbyLibrary{
			{ID: "lib-mv", Name: "外语电影", IsCloudLibrary: true},
			{ID: "lib-tv", Name: "欧美剧", IsCloudLibrary: true},
			{ID: "lib-adult", Name: "小姐姐", IsAdult: true},
		},
		details: map[string]*EmbyMediaItem{
			"mv-upgrade-1": upgradedMovie,
			"adult-1":      adultMovie,
			"ep-1":         upgradedEp,
		},
		items: []EmbyMediaItem{*upgradedMovie, *upgradedEp},
	}

	svc := NewService(WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer), WithEmbyClient(emby))
	svc.StartRefinerAutoRescan(ctx)
	t.Cleanup(svc.StopRefinerAutoRescan)

	// Keep debounce long so we explicitly prove the FAST PATH updates immediately before any full scan.
	svc.autoRescan.debounceOverride = 5 * time.Second
	svc.autoRescan.minIntervalOverride = 10 * time.Second

	if _, err := svc.SaveRefinerConfig(ctx, RefinerConfig{
		TargetQuality:     "2160p",
		MinScoreThreshold: 110,
		ExcludedLibraries: []string{"小姐姐"},
	}); err != nil {
		t.Fatalf("SaveRefinerConfig: %v", err)
	}

	// Seed refiner_items with low-res 720p movie and 720p season.
	if err := svc.store.UpsertRefinerItems(ctx, []RefinerItem{
		{
			ItemID:           "mv-upgrade-1",
			Title:            "Interstellar",
			MediaType:        "Movie",
			LibraryID:        "lib-mv",
			LibraryName:      "外语电影",
			FilePath:         "外语电影/Interstellar (2014)/Interstellar.720p.mkv",
			Resolution:       "720p",
			CurrentQuality:   "720p",
			TargetQuality:    "2160p",
			Score:            40,
			UpgradeCandidate: true,
		},
		{
			ItemID:           "series-1_s1",
			Title:            "Andor · S01",
			MediaType:        "Season",
			LibraryID:        "lib-tv",
			LibraryName:      "欧美剧",
			SeriesID:         "series-1",
			SeasonNumber:     1,
			Resolution:       "720p",
			CurrentQuality:   "720p",
			TargetQuality:    "2160p",
			Score:            40,
			UpgradeCandidate: true,
		},
	}); err != nil {
		t.Fatalf("seed refiner_items: %v", err)
	}

	// 1. Excluded adult library item must be skipped (not inserted and no full scan scheduled).
	svc.NotifyMediaIngest(ctx, "webhook:library.new", "adult-1")
	if _, err := svc.store.GetRefinerItem(ctx, "adult-1"); err == nil {
		t.Fatalf("expected excluded adult item NOT to be upserted into refiner_items")
	}
	if svc.AutoRescanStatusSnapshot().Pending {
		t.Fatalf("expected adult-only ingest NOT to schedule full rescan")
	}

	// 2. Upgraded Movie updates immediately from 720p -> 2160p before any full scan runs.
	svc.NotifyMediaIngest(ctx, "webhook:library.new", "mv-upgrade-1")
	if emby.listCalls.Load() != 0 {
		t.Fatalf("expected 0 full scans yet (fast path only), got %d", emby.listCalls.Load())
	}
	gotMovie, err := svc.store.GetRefinerItem(ctx, "mv-upgrade-1")
	if err != nil {
		t.Fatalf("GetRefinerItem mv-upgrade-1: %v", err)
	}
	if gotMovie.Resolution != "2160p" || gotMovie.CurrentQuality != "2160p" || gotMovie.UpgradeCandidate {
		t.Fatalf("expected immediate fast-path upgrade 720p -> 2160p (upgrade_candidate=false), got %+v", gotMovie)
	}

	// 3. Upgraded Episode updates parent Season immediately.
	svc.NotifyMediaIngest(ctx, "webhook:library.new", "ep-1")
	gotSeason, err := svc.store.GetRefinerItem(ctx, "series-1_s1")
	if err != nil {
		t.Fatalf("GetRefinerItem series-1_s1: %v", err)
	}
	if gotSeason.Resolution != "2160p" || gotSeason.MediaType != "Season" || gotSeason.UpgradeCandidate {
		t.Fatalf("expected episode fast path to refresh parent season to 2160p, got %+v", gotSeason)
	}
}

func TestRefinerAutoRescanReschedulesWhenManualScanRunningAndStopsCleanly(t *testing.T) {
	mgr := openTestDB(t)
	ctx := context.Background()

	listGate := make(chan struct{})
	emby := &autoRescanStubEmby{
		folders:  []EmbyLibrary{{ID: "lib-mv", Name: "外语电影"}},
		items:    []EmbyMediaItem{{ID: "m1", Name: "Arrival", Type: "Movie", LibraryID: "lib-mv", LibraryName: "外语电影", Path: "外语电影/Arrival.mkv"}},
		listGate: listGate,
	}
	svc := NewService(WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer), WithEmbyClient(emby))
	svc.StartRefinerAutoRescan(ctx)

	svc.autoRescan.debounceOverride = 35 * time.Millisecond
	svc.autoRescan.minIntervalOverride = 40 * time.Millisecond

	// Start manual scan that blocks on listGate.
	if err := svc.StartRefinerScan(nil); err != nil {
		t.Fatalf("StartRefinerScan: %v", err)
	}
	waitUntil(t, time.Second, func() bool {
		return emby.listCalls.Load() == 1
	}, "manual scan entered ListItems")

	// Trigger auto-rescan while manual scan is running -> timer fires, sees scanning==true, reschedules.
	svc.NotifyMediaIngest(ctx, "webhook:library.new")
	time.Sleep(80 * time.Millisecond)
	if !svc.AutoRescanStatusSnapshot().Pending {
		t.Fatalf("expected auto-rescan to reschedule cleanly while manual scan is running")
	}

	// Release manual scan; rescheduled auto-rescan should then execute as scan #2.
	close(listGate)
	waitUntil(t, 2*time.Second, func() bool {
		snap := svc.AutoRescanStatusSnapshot()
		return emby.listCalls.Load() == 2 && !snap.Pending && snap.LastAt != ""
	}, "rescheduled auto-rescan after manual scan")

	// Schedule another scan, then stop before debounce fires -> 0 extra scans.
	svc.autoRescan.debounceOverride = 120 * time.Millisecond
	svc.NotifyMediaIngest(ctx, "webhook:library.new")
	svc.StopRefinerAutoRescan()
	time.Sleep(180 * time.Millisecond)
	if got := emby.listCalls.Load(); got != 2 {
		t.Fatalf("expected StopRefinerAutoRescan to cancel pending timer, got scans=%d", got)
	}
}

func TestRefinerAutoRescanWebhookNonBlockingTrigger(t *testing.T) {
	mgr := openTestDB(t)
	ctx := context.Background()

	detailGate := make(chan struct{})
	detailCalled := make(chan string, 4)
	emby := &autoRescanStubEmby{
		folders: []EmbyLibrary{
			{ID: "lib-mv", Name: "外语电影"},
			{ID: "lib-adult", Name: "小姐姐", IsAdult: true},
		},
		details: map[string]*EmbyMediaItem{
			"fbz-mv-1": {
				ID:          "fbz-mv-1",
				Name:        "Oppenheimer",
				Type:        "Movie",
				LibraryID:   "lib-mv",
				LibraryName: "外语电影",
				Path:        "外语电影/Oppenheimer (2023)/Oppenheimer.2160p.HEVC.mkv",
				MediaSources: []EmbyMediaSource{{
					Streams: []EmbyMediaStream{{Type: "Video", Codec: "hevc", Width: 3840, Height: 2160}},
				}},
			},
		},
		items: []EmbyMediaItem{
			{
				ID:          "fbz-mv-1",
				Name:        "Oppenheimer",
				Type:        "Movie",
				LibraryID:   "lib-mv",
				LibraryName: "外语电影",
				Path:        "外语电影/Oppenheimer (2023)/Oppenheimer.2160p.HEVC.mkv",
				MediaSources: []EmbyMediaSource{{
					Streams: []EmbyMediaStream{{Type: "Video", Codec: "hevc", Width: 3840, Height: 2160}},
				}},
			},
		},
		detailGate:   detailGate,
		detailCalled: detailCalled,
	}

	libSvc := NewService(WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer), WithEmbyClient(emby))
	libSvc.StartRefinerAutoRescan(ctx)
	t.Cleanup(libSvc.StopRefinerAutoRescan)
	libSvc.autoRescan.debounceOverride = 40 * time.Millisecond
	libSvc.autoRescan.minIntervalOverride = 80 * time.Millisecond
	if _, err := libSvc.SaveRefinerConfig(ctx, RefinerConfig{
		TargetQuality:     "2160p",
		ExcludedLibraries: []string{"小姐姐"},
	}); err != nil {
		t.Fatalf("SaveRefinerConfig: %v", err)
	}

	notifySvc := notify.NewEngine(notify.Config{
		DryRun:             true,
		WebhookAuthEnabled: false,
	}, notify.Dependencies{})
	t.Cleanup(func() {
		_ = notifySvc.Close(context.Background())
	})
	notifySvc.AttachRefinerWebhookSignalHook(func(hCtx context.Context, sig notify.RefinerWebhookSignal) {
		libSvc.HandleRefinerWebhookEvent(hCtx, RefinerWebhookEvent{
			EventType:   sig.EventType,
			ItemID:      sig.ItemID,
			ItemType:    sig.ItemType,
			LibraryID:   sig.LibraryID,
			LibraryName: sig.LibraryName,
			Path:        sig.Path,
			OldFiles:    sig.OldFiles,
			IsWash:      sig.IsWash,
		})
	})

	router := chi.NewRouter()
	notifySvc.MountWebhookRoute(router)

	// 1. Adult library webhook must be ignored without invoking Emby or scheduling rescan.
	adultPayload := `{"Event":"library.new","Item":{"Id":"adult-99","Type":"Movie","Name":"Adult","LibraryName":"小姐姐","Path":"/media/小姐姐/test.mkv"}}`
	adultRec := httptest.NewRecorder()
	router.ServeHTTP(adultRec, httptest.NewRequest(http.MethodPost, "/api/v1/webhook", bytes.NewBufferString(adultPayload)))
	if adultRec.Code != http.StatusOK {
		t.Fatalf("adult webhook status=%d body=%s", adultRec.Code, adultRec.Body.String())
	}
	time.Sleep(30 * time.Millisecond)
	if emby.detailCalls.Load() != 0 {
		t.Fatalf("expected adult webhook not to trigger fast path, got detailCalls=%d", emby.detailCalls.Load())
	}

	// 2. Non-adult Movie library.new webhook must return immediately (non-blocking) even while GetItemDetail is gated.
	payload := `{"Event":"library.new","Item":{"Id":"fbz-mv-1","Type":"Movie","Name":"Oppenheimer","LibraryId":"lib-mv","LibraryName":"外语电影","Path":"外语电影/Oppenheimer (2023)/Oppenheimer.2160p.HEVC.mkv"}}`
	start := time.Now()
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/webhook", bytes.NewBufferString(payload)))
	elapsed := time.Since(start)
	if rec.Code != http.StatusOK {
		t.Fatalf("webhook status=%d body=%s", rec.Code, rec.Body.String())
	}
	if elapsed > 200*time.Millisecond {
		t.Fatalf("expected non-blocking webhook response, took %v", elapsed)
	}

	// Confirm the background hook entered GetItemDetail, then release gate.
	select {
	case gotID := <-detailCalled:
		if gotID != "fbz-mv-1" {
			t.Fatalf("unexpected itemID in webhook fast path: %q", gotID)
		}
	case <-time.After(time.Second):
		t.Fatalf("timed out waiting for webhook to invoke NotifyMediaIngest")
	}
	close(detailGate)

	// Fast path upserts item and debounced full scan runs to completion.
	waitUntil(t, 2*time.Second, func() bool {
		it, err := libSvc.store.GetRefinerItem(ctx, "fbz-mv-1")
		snap := libSvc.AutoRescanStatusSnapshot()
		return err == nil && it.Resolution == "2160p" && emby.listCalls.Load() == 1 && !snap.Pending && snap.LastReason == "webhook:library.new"
	}, "webhook fast-path upsert and debounced rescan")

	snap := libSvc.AutoRescanStatusSnapshot()
	if snap.LastReason != "webhook:library.new" || snap.LastAt == "" {
		t.Fatalf("expected last_auto_rescan_reason=webhook:library.new with non-empty LastAt, got %+v", snap)
	}
}

type autoRescanStub115 struct {
	folders       map[string][]Cloud115Folder
	searchResults []Cloud115File
}

func (c *autoRescanStub115) Configured() bool                        { return true }
func (c *autoRescanStub115) AcquireBatchSlot(context.Context) error  { return nil }
func (c *autoRescanStub115) ListFolders(_ context.Context, parentCID string) ([]Cloud115Folder, error) {
	return c.folders[parentCID], nil
}
func (c *autoRescanStub115) MoveFile(context.Context, string, string) error   { return nil }
func (c *autoRescanStub115) DeleteFile(context.Context, string) error         { return nil }
func (c *autoRescanStub115) UploadFile(context.Context, Cloud115UploadRequest) (*Cloud115UploadResult, error) {
	return &Cloud115UploadResult{FileID: "up-1"}, nil
}
func (c *autoRescanStub115) SearchFiles(context.Context, string, string) ([]Cloud115File, error) {
	return c.searchResults, nil
}

func TestRefinerAutoRescanTriggeredByWashExecutions(t *testing.T) {
	mgr := openTestDB(t)
	ctx := context.Background()

	emby := &autoRescanStubEmby{
		folders: []EmbyLibrary{{ID: "lib-mv", Name: "外语电影", CollectionType: "movies", IsCloudLibrary: true}},
		items: []EmbyMediaItem{
			{
				ID: "mv-plan-1", Name: "Blade Runner", Type: "Movie", LibraryID: "lib-mv", LibraryName: "外语电影",
				Path:        "外语电影/Blade Runner (1982) {tmdbid=78}/Blade.Runner.2160p.HEVC.mkv",
				ProviderIDs: map[string]string{"Tmdb": "78"},
				MediaSources: []EmbyMediaSource{{
					ID: "src-1", Path: "外语电影/Blade Runner (1982) {tmdbid=78}/Blade.Runner.2160p.HEVC.mkv",
					Size: 20 << 30, StorageProvider: "cloud115",
					Streams: []EmbyMediaStream{{Type: "Video", Codec: "hevc", Width: 3840, Height: 2160}},
				}},
			},
			{
				ID: "mv-dual-1", Name: "Dual Movie", Type: "Movie", LibraryID: "lib-mv", LibraryName: "外语电影",
				Path:        "外语电影/Dual Movie (2022) {tmdbid=9001}/Dual.Movie.2160p.REMUX.HEVC.mkv",
				ProviderIDs: map[string]string{"Tmdb": "9001"},
				MediaSources: []EmbyMediaSource{
					{
						ID: "src-best", Path: "外语电影/Dual Movie (2022) {tmdbid=9001}/Dual.Movie.2160p.UHD.BluRay.REMUX.DV.HEVC.TrueHD.Atmos.mkv",
						Size: 50 << 30, StorageProvider: "cloud115",
						Streams: []EmbyMediaStream{{Type: "Video", Codec: "hevc", Width: 3840, Height: 2160, VideoRange: "DolbyVision"}},
					},
					{
						ID: "src-worse", Path: "外语电影/Dual Movie (2022) {tmdbid=9001}/Dual.Movie.2160p.WEBRip.H264.mp4",
						Size: 8 << 30, StorageProvider: "cloud115",
						Streams: []EmbyMediaStream{{Type: "Video", Codec: "h264", Width: 3840, Height: 2160}},
					},
				},
			},
		},
	}

	c115 := &autoRescanStub115{
		folders: map[string][]Cloud115Folder{
			"0":       {{CID: "cid-red", Name: "冗余数据"}},
			"cid-red": {{CID: "cid-wb", Name: "wash_backup"}},
			"cid-wb":  {{CID: "cid-dm", Name: "Dual Movie (2022) {tmdbid=9001}"}},
		},
		searchResults: []Cloud115File{
			{FileID: "fid-worse-1", Name: "Dual.Movie.2160p.WEBRip.H264.mp4", SizeBytes: 8 << 30},
		},
	}

	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		WithEmbyClient(emby),
		WithCloud115Client(c115),
		WithMediaServerStyle("fbz"),
	)
	svc.StartRefinerAutoRescan(ctx)
	t.Cleanup(svc.StopRefinerAutoRescan)
	svc.autoRescan.debounceOverride = 40 * time.Millisecond
	svc.autoRescan.minIntervalOverride = 40 * time.Millisecond

	if _, err := svc.SaveRefinerConfig(ctx, RefinerConfig{
		TargetQuality:     "2160p",
		FBZNativeTakeover: true,
	}); err != nil {
		t.Fatalf("SaveRefinerConfig: %v", err)
	}

	// 1. Live ExecuteRefinerPlan completion triggers NotifyMediaIngest("refiner_plan", plan.ItemID).
	plan, err := svc.CreateRefinerPlan(ctx, CreateRefinerPlanRequest{
		ItemID:         "mv-plan-1",
		SourcePath:     "外语电影/Blade Runner (1982) {tmdbid=78}/Blade.Runner.1080p.mkv",
		Cloud115FileID: "fid-old",
		Cloud115CID:    "cid-target",
		Candidate: &RefinerCandidate{
			Title:          "Blade Runner 4K",
			Source:         "cloud115",
			Quality:        "2160p",
			Cloud115FileID: "fid-new",
			TargetCID:      "cid-target",
		},
	})
	if err != nil {
		t.Fatalf("CreateRefinerPlan: %v", err)
	}
	dryFalse := false
	if _, err := svc.ExecuteRefinerPlan(ctx, plan.ID, RefinerExecuteRequest{DryRun: &dryFalse, Confirm: true}); err != nil {
		t.Fatalf("ExecuteRefinerPlan: %v", err)
	}
	waitUntil(t, 2*time.Second, func() bool {
		return svc.AutoRescanStatusSnapshot().LastReason == "refiner_plan"
	}, "refiner_plan auto-rescan completion")

	// 2. Live ExecuteMovieDualWash (moved > 0) triggers NotifyMediaIngest("movie_dual_wash", ...).
	washRes, err := svc.ExecuteMovieDualWash(ctx, MovieDualWashExecuteRequest{
		DryRun:  &dryFalse,
		Confirm: true,
	})
	if err != nil {
		t.Fatalf("ExecuteMovieDualWash: %v", err)
	}
	if washRes.Moved != 1 {
		t.Fatalf("expected moved=1, got %+v", washRes)
	}
	waitUntil(t, 2*time.Second, func() bool {
		return svc.AutoRescanStatusSnapshot().LastReason == "movie_dual_wash"
	}, "movie_dual_wash auto-rescan completion")
}
