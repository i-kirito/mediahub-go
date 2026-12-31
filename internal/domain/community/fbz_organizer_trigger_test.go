package community

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"mediahub-go/internal/gateway/emby"
)

type organizerFixture struct {
	mappings []emby.FBZOrganizerMapping
	scan     func(context.Context, string) (emby.FBZOrganizerScanResult, error)
}

func (f organizerFixture) ListFBZOrganizerMappings(context.Context) ([]emby.FBZOrganizerMapping, error) {
	return f.mappings, nil
}

func (f organizerFixture) TriggerFBZOrganizerScan(ctx context.Context, id string) (emby.FBZOrganizerScanResult, error) {
	return f.scan(ctx, id)
}

func TestFBZOrganizerDebounceAndCooldownTail(t *testing.T) {
	calls := make(chan string, 3)
	release := make(chan struct{})
	f := organizerFixture{scan: func(ctx context.Context, id string) (emby.FBZOrganizerScanResult, error) {
		calls <- id
		select {
		case <-release:
			return emby.FBZOrganizerScanResult{JobID: "queued", Status: "queued"}, nil
		case <-ctx.Done():
			return emby.FBZOrganizerScanResult{}, ctx.Err()
		}
	}}
	s := NewService()
	s.StartFBZOrganizer(context.Background(), f, nil)
	defer s.StopFBZOrganizer()
	worker := s.fbzOrganizer
	cfg, _ := worker.snapshot()
	if cfg.Enabled || cfg.DebounceSeconds != 30 || cfg.MinIntervalSeconds != 60 {
		t.Fatalf("unexpected defaults: %+v", cfg)
	}
	s.NotifyCloud115TransferSuccess("disabled")
	if _, status := worker.snapshot(); status.PendingEvents != 0 || status.NextTriggerAt != "" {
		t.Fatalf("disabled organizer queued a transfer: %+v", status)
	}
	cfg.Enabled, cfg.MappingID = true, "intake"
	cfg.DebounceSeconds, cfg.MinIntervalSeconds = 5, 30
	worker.setConfig(cfg)
	for range 4 {
		s.NotifyCloud115TransferSuccess("gap_autofill")
	}
	s.NotifyCloud115TransferSuccess("wecom")
	worker.mu.Lock()
	want := formatSQLiteTime(worker.lastIn.Add(5 * time.Second))
	worker.mu.Unlock()
	if _, status := worker.snapshot(); status.PendingEvents != 5 || status.NextTriggerAt != want {
		t.Fatalf("burst was not debounced from the last transfer: %+v", status)
	}
	// Advance the pending deadline without sleeping through production intervals.
	worker.mu.Lock()
	worker.lastIn = worker.lastIn.Add(-6 * time.Second)
	worker.mu.Unlock()
	worker.signal()
	expectOrganizerScan(t, calls)

	// Notify must complete even while the first HTTP call is blocked.
	notified := make(chan struct{})
	go func() {
		s.NotifyCloud115TransferSuccess("fbz_request")
		close(notified)
	}()
	select {
	case <-notified:
	case <-time.After(time.Second):
		t.Fatal("transfer notification blocked on FBZ scan")
	}
	close(release)
	deadline := time.Now().Add(time.Second)
	for {
		_, status := worker.snapshot()
		if status.LastJobID == "queued" && status.NextTriggerAt != "" {
			if status.PendingEvents != 1 || status.LastSource != "wecom" {
				t.Fatalf("unexpected first batch or lost tail: %+v", status)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("first scan did not finish: %+v", status)
		}
		time.Sleep(time.Millisecond)
	}
	worker.mu.Lock()
	worker.lastIn = worker.lastIn.Add(-6 * time.Second)
	if next := worker.nextLocked(); !next.Equal(worker.lastOK.Add(30 * time.Second)) {
		worker.mu.Unlock()
		t.Fatalf("tail deadline %v did not respect cooldown", next)
	}
	worker.lastOK = worker.lastOK.Add(-31 * time.Second)
	worker.mu.Unlock()
	worker.signal()
	expectOrganizerScan(t, calls)
	s.StopFBZOrganizer()
	s.NotifyCloud115TransferSuccess("after_stop")
	if _, status := worker.snapshot(); status.PendingEvents != 0 || status.NextTriggerAt != "" {
		t.Fatalf("organizer scheduled work after stop: %+v", status)
	}
	select {
	case id := <-calls:
		t.Fatalf("unexpected extra scan for %s", id)
	default:
	}
}

func expectOrganizerScan(t *testing.T, calls <-chan string) {
	t.Helper()
	select {
	case id := <-calls:
		if id != "intake" {
			t.Fatalf("scanned wrong mapping %s", id)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("expected scan was not submitted")
	}
}

func TestFBZOrganizerMappingSelectionAndDryRun(t *testing.T) {
	eligible := emby.FBZOrganizerMapping{ID: "intake", SourceMode: "cloud115", Enabled: true}
	other := emby.FBZOrganizerMapping{ID: "unused", SourceMode: "cloud115"}
	local := emby.FBZOrganizerMapping{ID: "local", SourceMode: "local", Enabled: true}
	for _, tc := range []struct {
		name    string
		items   []emby.FBZOrganizerMapping
		dryRun  bool
		wantErr string
	}{
		{name: "unique", items: []emby.FBZOrganizerMapping{other, local, eligible}},
		{name: "zero", items: []emby.FBZOrganizerMapping{other, local}, wantErr: "0 个"},
		{name: "multiple", items: []emby.FBZOrganizerMapping{eligible, {ID: "another", SourceMode: "cloud115", Enabled: true}}, wantErr: "2 个"},
		{name: "dry-run", items: []emby.FBZOrganizerMapping{eligible}, dryRun: true, wantErr: "预演"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := organizerFixture{mappings: tc.items, scan: func(_ context.Context, id string) (emby.FBZOrganizerScanResult, error) {
				if tc.wantErr != "" || id != "intake" {
					t.Fatalf("unexpected scan %q", id)
				}
				return emby.FBZOrganizerScanResult{JobID: "queued", Status: "queued"}, nil
			}}
			s := NewService()
			s.StartFBZOrganizer(context.Background(), f, func(context.Context) bool { return tc.dryRun })
			defer s.StopFBZOrganizer()
			result, err := s.fbzOrganizer.scanNow(context.Background())
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("expected %q, got %v", tc.wantErr, err)
				}
			} else if err != nil || result.JobID != "queued" {
				t.Fatalf("unexpected result: %+v, %v", result, err)
			}
		})
	}
}

func TestFBZOrganizerStopCancelsActiveScan(t *testing.T) {
	calls := make(chan string, 1)
	f := organizerFixture{scan: func(ctx context.Context, id string) (emby.FBZOrganizerScanResult, error) {
		calls <- id
		<-ctx.Done()
		return emby.FBZOrganizerScanResult{}, ctx.Err()
	}}
	s := NewService()
	s.StartFBZOrganizer(context.Background(), f, nil)
	defer s.StopFBZOrganizer()
	worker := s.fbzOrganizer
	cfg := defaultFBZOrganizerConfig()
	cfg.MappingID = "intake"
	worker.setConfig(cfg)
	done := make(chan error, 1)
	go func() {
		_, err := worker.scanNow(context.Background())
		done <- err
	}()
	expectOrganizerScan(t, calls)
	if _, err := worker.scanNow(context.Background()); err != errOrganizerBusy {
		t.Fatalf("concurrent scan: got %v", err)
	}
	s.StopFBZOrganizer()
	if err := <-done; err != context.Canceled {
		t.Fatalf("stopped scan: got %v", err)
	}
}

func TestFBZOrganizerMappingsRouteExposesDedupeIdenticalSha1(t *testing.T) {
	f := organizerFixture{
		mappings: []emby.FBZOrganizerMapping{
			{ID: "intake-sha1", Name: "收件箱整理", SourceMode: "cloud115", Enabled: true, DedupeIdenticalSha1: true},
			{ID: "intake-plain", Name: "普通整理", SourceMode: "local", Enabled: false, DedupeIdenticalSha1: false},
		},
	}
	s := NewService()
	s.StartFBZOrganizer(context.Background(), f, nil)
	defer s.StopFBZOrganizer()

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/manage/requests/fbz-organizer/mappings", nil)
	s.handleFBZOrganizerMappings(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var payload struct {
		Items []struct {
			ID                  string `json:"id"`
			Name                string `json:"name"`
			SourceMode          string `json:"sourceMode"`
			Enabled             bool   `json:"enabled"`
			DedupeIdenticalSha1 bool   `json:"dedupeIdenticalSha1"`
		} `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode mappings: %v", err)
	}
	if len(payload.Items) != 2 || !payload.Items[0].DedupeIdenticalSha1 || payload.Items[1].DedupeIdenticalSha1 {
		t.Fatalf("unexpected dedupeIdenticalSha1 passthrough: %+v", payload.Items)
	}
}
