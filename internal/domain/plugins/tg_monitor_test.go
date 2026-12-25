package plugins

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"mediahub-go/internal/domain/resources"
)

func setTGTestDriveLive(t *testing.T, s *Service) {
	t.Helper()
	if _, err := s.SavePluginConfig(context.Background(), "cloud115", map[string]any{"dry_run": false}, "test"); err != nil {
		t.Fatal(err)
	}
}

type tgFetchFunc func(context.Context, TGChannelConfig, int64, int) ([]TGChannelMessage, error)

func (f tgFetchFunc) Configured() bool { return true }
func (f tgFetchFunc) FetchChannelMessages(ctx context.Context, ch TGChannelConfig, since int64, limit int) ([]TGChannelMessage, error) {
	return f(ctx, ch, since, limit)
}

func saveTGTestConfig(t *testing.T, s *Service, cfg map[string]any) {
	t.Helper()
	if _, err := s.SavePluginConfig(context.Background(), tgMonitorID, cfg, "test"); err != nil {
		t.Fatal(err)
	}
}

func TestTGMonitorBackgroundIntervalsAndCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	started := make(chan time.Time, 16)
	var block atomic.Bool
	exited := make(chan struct{})
	s := NewService(WithTelegramClient(tgFetchFunc(func(ctx context.Context, _ TGChannelConfig, _ int64, _ int) ([]TGChannelMessage, error) {
		started <- time.Now()
		if block.Load() {
			<-ctx.Done()
			close(exited)
		}
		return nil, ctx.Err()
	})))
	defer s.CloseAiying()
	saveTGTestConfig(t, s, map[string]any{"channels": "https://t.me/Fixture", "interval_minutes": 0, "scan_interval_min": 8})
	if _, err := s.DisablePlugin(ctx, tgMonitorID); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		s.runTGMonitor(ctx, 5*time.Millisecond, 20*time.Millisecond)
		close(done)
	}()
	select {
	case <-started:
		t.Fatal("disabled plugin fetched")
	case <-time.After(30 * time.Millisecond):
	}
	if _, err := s.EnablePlugin(ctx, tgMonitorID); err != nil {
		t.Fatal(err)
	}
	next := func() time.Time {
		t.Helper()
		select {
		case at := <-started:
			return at
		case <-time.After(time.Second):
			t.Fatal("scheduled scan did not start")
			return time.Time{}
		}
	}
	first := next()
	second := next()
	if second.Sub(first) < 150*time.Millisecond {
		t.Fatalf("legacy interval ignored: %s", second.Sub(first))
	}
	block.Store(true)
	saveTGTestConfig(t, s, map[string]any{"interval_minutes": 1})
	third := next()
	if third.Sub(second) >= 140*time.Millisecond {
		t.Fatalf("updated interval not applied: %s", third.Sub(second))
	}
	if _, err := s.ScanTGChannels(ctx, TGScanRequest{}); !errors.Is(err, errTGScanBusy) {
		t.Fatalf("manual scan overlapped scheduled scan: %v", err)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("scheduled worker did not stop")
	}
	select {
	case <-exited:
	default:
		t.Fatal("fetch did not observe cancellation")
	}
}

func TestTGMonitorReplaysHistoricalDryRunAndDropsSecretErrors(t *testing.T) {
	ctx := context.Background()
	mgr := openTestDB(t)
	var currentSince int64
	s := NewService(WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer), WithDryRun(false),
		WithTelegramClient(tgFetchFunc(func(_ context.Context, ch TGChannelConfig, since int64, limit int) ([]TGChannelMessage, error) {
			currentSince = since
			if ch.Proxy != "http://proxy:fixture-secret@proxy.test:7890" || limit != 20 {
				t.Fatalf("unexpected fetch configuration or limit")
			}
			return nil, errors.New("http://proxy:fixture-secret@proxy.test/t?password=secret-pass&token=secret-token")
		})))
	defer s.CloseAiying()
	saveTGTestConfig(t, s, map[string]any{"channels": "https://t.me/Fixture", "proxy": "http://proxy:fixture-secret@proxy.test:7890"})
	if _, err := s.SavePluginConfig(ctx, "cloud115", map[string]any{"dry_run": false}, "test"); err != nil {
		t.Fatal(err)
	}
	ch := TGChannelState{Name: "Fixture", URL: "https://t.me/Fixture", Enabled: true, LastMessageID: 99}
	if err := s.store.upsertTGChannel(ctx, ch); err != nil {
		t.Fatal(err)
	}
	if err := s.store.saveTGMatch(ctx, TGMatchRecord{DedupeKey: "Fixture:12", Channel: ch.Name, MessageID: 12,
		Status: "dry_run_matched", DryRun: true, ShareURL: "https://115.com/s/fixture?password=secret-pass",
		Detail: map[string]any{"raw_excerpt": "剧名 S02E03 4K"}}); err != nil {
		t.Fatal(err)
	}
	var transfers int
	s.SetTGGapProcessor(func(_ context.Context, release resources.TGRelease, dry bool) (resources.TGGapStatus, error) {
		if dry || !release.Matches("剧名", 2, 3) {
			t.Fatalf("wrong historical release: %+v", release)
		}
		transfers++
		return resources.TGGapTransferred, nil
	})
	for i := range 2 {
		result, err := s.ScanTGChannels(ctx, TGScanRequest{})
		if err != nil || result.Transferred != 1-i || currentSince != 99 {
			t.Fatalf("scan %d: %+v err=%v since=%d", i, result, err, currentSince)
		}
	}
	rec, _, err := s.store.getTGMatch(ctx, "Fixture:12")
	if err != nil || rec.Status != "transferred" || rec.DryRun || rec.Season != 2 || rec.Episode != 3 || transfers != 1 {
		t.Fatalf("bad durable replay: %+v err=%v transfers=%d", rec, err, transfers)
	}
	chs, err := s.ListTGChannels(ctx)
	if err != nil || len(chs) != 1 || chs[0].LastError == "" || strings.Contains(chs[0].LastError, "secret") {
		t.Fatalf("bad channel diagnostics: %+v err=%v", chs, err)
	}
	logs, err := s.ListPluginLogs(ctx, tgMonitorID, "", 20)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range logs {
		if strings.Contains(item.Message, "secret") {
			t.Fatalf("credentials leaked in plugin logs: %+v", item)
		}
	}
}

func TestTGMonitorBackgroundUsesEffectiveLiveMode(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	s := NewService(WithDryRun(false), WithTelegramClient(tgFetchFunc(func(_ context.Context, _ TGChannelConfig, since int64, _ int) ([]TGChannelMessage, error) {
		if since > 0 {
			return nil, nil
		}
		return []TGChannelMessage{{MessageID: 1, Text: "剧名 S01E01", ShareURLs: []string{"https://115.com/s/test"}}}, nil
	})))
	defer s.CloseAiying()
	saveTGTestConfig(t, s, map[string]any{"channels": "https://t.me/Fixture", "auto_ingest": true, "dry_run": false,
		"auto_transfer": false, "auto_new_enabled": false})
	setTGTestDriveLive(t, s)
	dryRuns := make(chan bool, 1)
	s.SetTGGapProcessor(func(_ context.Context, _ resources.TGRelease, dry bool) (resources.TGGapStatus, error) {
		dryRuns <- dry
		return resources.TGGapTransferred, nil
	})
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.runTGMonitor(ctx, time.Millisecond, time.Minute)
	}()
	defer func() { cancel(); <-done }()
	select {
	case dry := <-dryRuns:
		if dry {
			t.Fatal("background disabled live transfer")
		}
	case <-time.After(time.Second):
		t.Fatal("background did not process the post")
	}
}

func TestTGMonitorRestartCadenceAndPanicRecovery(t *testing.T) {
	ctx := context.Background()
	mgr := openTestDB(t)
	now := time.Date(2026, 12, 21, 8, 0, 0, 0, time.UTC)
	calls := 0
	s := NewService(WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer), WithClock(func() time.Time { return now }),
		WithTelegramClient(tgFetchFunc(func(context.Context, TGChannelConfig, int64, int) ([]TGChannelMessage, error) {
			calls++
			if calls == 1 {
				panic("secret in adapter panic")
			}
			now = now.Add(5 * time.Second)
			return nil, nil
		})))
	defer s.CloseAiying()
	saveTGTestConfig(t, s, map[string]any{"channels": "https://t.me/Fixture", "interval_minutes": 15})
	for _, persisted := range []time.Time{now.Add(-time.Minute), now.Add(time.Hour)} {
		if err := s.store.upsertTGChannel(ctx, TGChannelState{Name: "Fixture", URL: "https://t.me/Fixture", Enabled: true,
			LastScanAt: formatSQLiteTime(persisted)}); err != nil {
			t.Fatal(err)
		}
		last := s.lastTGScan(ctx)
		if last.After(now) || last.IsZero() || !s.tgMonitorTick(ctx, last, time.Minute).Equal(last) || calls != 0 {
			t.Fatalf("recent persisted scan triggered on restart: last=%s calls=%d", last, calls)
		}
	}
	last := s.lastTGScan(ctx)
	now = now.Add(15 * time.Minute)
	last = s.tgMonitorTick(ctx, last, time.Minute)
	if calls != 1 || !last.Equal(now) {
		t.Fatalf("panic did not settle tick: calls=%d last=%s", calls, last)
	}
	now = now.Add(15 * time.Minute)
	last = s.tgMonitorTick(ctx, last, time.Minute)
	if calls != 2 || !last.Equal(now) || !s.lastTGScan(ctx).Equal(now) {
		t.Fatalf("next tick did not continue or use completion time: calls=%d last=%s now=%s", calls, last, now)
	}
}

func TestTGDeferredReplayBudgetAndManualRetry(t *testing.T) {
	ctx := context.Background()
	mgr := openTestDB(t)
	s := NewService(WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer), WithDryRun(false),
		WithTelegramClient(tgFetchFunc(func(_ context.Context, _ TGChannelConfig, since int64, _ int) ([]TGChannelMessage, error) {
			if since >= 2 {
				return nil, nil
			}
			return []TGChannelMessage{
				{MessageID: 1, Text: "剧名 S01E01", ShareURLs: []string{"https://115.com/s/deferred"}},
				{MessageID: 2, Text: "剧名 S01E02", ShareURLs: []string{"https://115.com/s/invalid"}},
			}, nil
		})))
	defer s.CloseAiying()
	saveTGTestConfig(t, s, map[string]any{"channels": "https://t.me/Fixture"})
	setTGTestDriveLive(t, s)
	calls := [3]int{}
	ready := false
	s.SetTGGapProcessor(func(_ context.Context, release resources.TGRelease, _ bool) (resources.TGGapStatus, error) {
		calls[release.Episode]++
		if ready {
			return resources.TGGapTransferred, nil
		}
		if release.Episode == 2 {
			return resources.TGGapFailed, nil
		}
		return resources.TGGapDeferred, nil
	})
	for i := range tgDeferredReplayLimit + 2 {
		result, err := s.ScanTGChannels(ctx, TGScanRequest{})
		if err != nil || (i > 0 && (result.ScannedMsgs != 0 || result.MatchedCount != 0)) {
			t.Fatalf("round %d: %+v err=%v", i, result, err)
		}
	}
	rec, _, err := s.store.getTGMatch(ctx, "Fixture:1")
	channels, chanErr := s.ListTGChannels(ctx)
	if err != nil || chanErr != nil || rec.Status != string(resources.TGGapFailed) || rec.Detail["defer_attempts"] != float64(tgDeferredReplayLimit) ||
		calls[1] != 1+tgDeferredReplayLimit || calls[2] != 1 ||
		len(channels) != 1 || channels[0].ScannedTotal != 2 || channels[0].MatchedTotal != 2 || channels[0].LastMessageID != 2 {
		t.Fatalf("replay did not converge: rec=%+v calls=%v channels=%+v", rec, calls, channels)
	}
	router := s.Routes()
	response := doJSONReq(t, router, http.MethodPost, "/api/plugins/tg_channel_monitor/records/Fixture%3A1/retry", map[string]any{})
	if response.Code != http.StatusConflict {
		t.Fatalf("manual temporary retry: %d %s", response.Code, response.Body.String())
	}
	ready = true
	response = doJSONReq(t, router, http.MethodPost, "/api/plugins/tg_channel_monitor/records/Fixture%3A1/retry", map[string]any{})
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"transferred"`) {
		t.Fatalf("manual retry after budget: %d %s", response.Code, response.Body.String())
	}
}

func TestTGGapSourceDedupesShareAcrossLiveAndStoredPosts(t *testing.T) {
	ctx := context.Background()
	s := NewService(WithTelegramClient(tgFetchFunc(func(context.Context, TGChannelConfig, int64, int) ([]TGChannelMessage, error) {
		return []TGChannelMessage{
			{Text: "剧名 S01E01", ShareURLs: []string{"https://115.com/s/one"}},
			{Text: "剧名 S01E01", ShareURLs: []string{"https://115cdn.com/s/one?pwd=abc"}},
			{Text: "剧名 S01E02", ShareURLs: []string{"https://115.com/s/one"}},
			{Text: "剧名 S01E03", ShareURLs: []string{"https://115.com/s/invalid"}},
		}, nil
	})))
	defer s.CloseAiying()
	saveTGTestConfig(t, s, map[string]any{"channels": "https://t.me/Fixture"})
	if err := s.store.saveTGMatch(ctx, TGMatchRecord{DedupeKey: "Fixture:1", Channel: "Fixture", MessageID: 1,
		Title: "剧名", Season: 1, Episode: 1, ShareURL: "https://anxia.com/s/one"}); err != nil {
		t.Fatal(err)
	}
	if err := s.store.saveTGMatch(ctx, TGMatchRecord{DedupeKey: "Fixture:2", Channel: "Fixture", MessageID: 2,
		Title: "剧名", Season: 1, Episode: 3, ShareURL: "https://anxia.com/s/invalid", Status: "transfer_failed"}); err != nil {
		t.Fatal(err)
	}
	source, err := s.TGGapSource(ctx)
	if err != nil || source == nil {
		t.Fatalf("failed to initialize source: %v", err)
	}
	items, err := source(ctx, resources.Query{Title: "剧名", Season: 1, Episodes: []int{1, 2, 3}})
	if err != nil || len(items) != 2 {
		t.Fatalf("failed to dedupe share and episode: %+v err=%v", items, err)
	}
}

type tgCategoryDrive struct{ *stubCategoryCloud115 }

func (s tgCategoryDrive) TransferVerifiedTGShare(ctx context.Context, _ resources.TGRelease, target TGTransferTarget) (string, error) {
	s.lastTransfer = target(ctx)
	return s.lastTransfer, nil
}

func TestTGTransferUsesConfiguredFolderAndTVDefault(t *testing.T) {
	ctx := context.Background()
	drive := tgCategoryDrive{&stubCategoryCloud115{folders: map[string][]Cloud115Folder{
		"700": {{CID: "701", Name: "剧集", ParentCID: "700"}},
	}}}
	s := NewService(WithCloud115Client(drive), WithDryRun(false))
	defer s.CloseAiying()
	if _, err := s.SavePluginConfig(ctx, "cloud115", map[string]any{"dry_run": false, "folders": "转存:700", "target_cid": "0"}, "test"); err != nil {
		t.Fatal(err)
	}
	for target, want := range map[string]string{"": "701", "0": "701", "800": "800"} {
		saveTGTestConfig(t, s, map[string]any{"target_cid": target})
		_, err := s.TransferTGGap(ctx, resources.TGRelease{ShareURL: "https://115.com/s/one"})
		if err != nil || drive.lastTransfer != want {
			t.Fatalf("target %q saved to %q, err=%v", target, drive.lastTransfer, err)
		}
	}
}

func TestTGProxyConfigMasksAndPreservesPassword(t *testing.T) {
	ctx := context.Background()
	s := NewService()
	defer s.CloseAiying()
	const original = "socks5h://proxy:fixture-secret@127.0.0.1:1080"
	saveTGTestConfig(t, s, map[string]any{"proxy": original})
	view, err := s.GetPluginConfig(ctx, tgMonitorID)
	if err != nil {
		t.Fatal(err)
	}
	masked, _ := view.Config["proxy"].(string)
	if masked == "" || strings.Contains(masked, "fixture-secret") {
		t.Fatalf("unsafe config view: %q", masked)
	}
	saveTGTestConfig(t, s, map[string]any{"proxy": masked, "interval_minutes": 15})
	if saved := s.configString(ctx, tgMonitorID, "proxy", ""); saved != original {
		t.Fatalf("saving masked config replaced the original proxy")
	}
	changed := strings.Replace(masked, "127.0.0.1", "proxy.example", 1)
	if _, err := s.SavePluginConfig(ctx, tgMonitorID, map[string]any{"proxy": changed}, "test"); !errors.Is(err, ErrInvalidArgument) {
		t.Fatal("a different proxy endpoint accepted a masked password")
	}
}
