package plugins

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"mediahub-go/internal/domain/resources"
)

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
