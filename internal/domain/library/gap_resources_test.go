package library

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"mediahub-go/internal/domain/plugins"
	"mediahub-go/internal/domain/resources"
	"mediahub-go/internal/gateway/aiying"
)

type testAiyingConversation struct{}

func (testAiyingConversation) Send(context.Context, string) (int32, error) { return 100, nil }
func (testAiyingConversation) Next(context.Context, int32, *aiying.Message) (aiying.Message, error) {
	return aiying.Message{ID: 101, Text: "Severance S02E03 https://115.com/s/testCode?password=abc1\n" +
		"ed2k://|file|Severance.S02E03.mkv|12345|0123456789abcdef0123456789abcdef|/"}, nil
}
func (testAiyingConversation) Click(context.Context, aiying.Message, aiying.Button) error { return nil }
func (testAiyingConversation) Close()                                                     {}

type testAiyingDrive struct {
	shares, offline int
}

func (*testAiyingDrive) Configured() bool { return true }
func (*testAiyingDrive) ListFolders(context.Context, string) ([]plugins.Cloud115Folder, error) {
	return nil, nil
}
func (*testAiyingDrive) UploadFile(context.Context, string, string, int64) (*plugins.Cloud115TransferResult, error) {
	return nil, nil
}
func (d *testAiyingDrive) TransferShare(_ context.Context, url, password, cid string) (*plugins.Cloud115TransferResult, error) {
	if url != "https://115.com/s/testCode" || password != "abc1" || cid != "987" {
		return &plugins.Cloud115TransferResult{}, nil
	}
	d.shares++
	return &plugins.Cloud115TransferResult{Success: true}, nil
}
func (d *testAiyingDrive) CreateOfflineTask(_ context.Context, url, cid string) (map[string]any, error) {
	if !strings.HasPrefix(url, "ed2k://|file|") || cid != "987" {
		return map[string]any{"ok": false}, nil
	}
	d.offline++
	return map[string]any{"ok": true}, nil
}

func TestGapsRouteAiyingTransfersAndDeduplication(t *testing.T) {
	ctx := context.Background()
	mgr := openTestDB(t)
	svc := NewService(WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer))
	if err := svc.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	drive := &testAiyingDrive{}
	p := plugins.NewService(plugins.WithSecretKey([]byte("fixture-only")), plugins.WithCloud115Client(drive),
		plugins.WithAiyingConversation(func(context.Context, aiying.Config) (aiying.Conversation, error) {
			return testAiyingConversation{}, nil
		}))
	if _, err := p.SavePluginConfig(ctx, "cloud115", map[string]any{"dry_run": false, "target_cid": "987"}, "test"); err != nil {
		t.Fatal(err)
	}
	raw := append([]byte{2}, net.ParseIP("192.0.2.1").To4()...)
	raw = append(raw, 1, 187)
	raw = append(raw, []byte(strings.Repeat("k", 256))...)
	if _, err := p.SavePluginConfig(ctx, "aiying", map[string]any{
		"enabled": true, "api_id": 123, "api_hash": "fixture-hash", "session_string": "1" + base64.RawURLEncoding.EncodeToString(raw),
	}, "test"); err != nil {
		t.Fatal(err)
	}

	router := &resources.MultiSourceRouter{Aiying: p.SearchAiying, HDHive: func(context.Context, resources.Query) ([]map[string]any, error) {
		return nil, resources.PointsExceeded
	}}
	svc.AttachResourceRouter(router, p)
	httpRouter := svc.Routes()
	rec := httptest.NewRecorder()
	httpRouter.ServeHTTP(rec, httptest.NewRequest("POST", "/api/gaps/search_hdhive", strings.NewReader(
		`{"source":"hdhive","series_id":"s1","tmdb_id":"42","title":"Severance","type":"tv","season":2,"episodes":[3]}`)))
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"matched_provider":"aiying"`) ||
		!strings.Contains(rec.Body.String(), `"fallback_reason":"points_exceeded"`) ||
		strings.Contains(rec.Body.String(), "password") || strings.Contains(rec.Body.String(), "testCode") {
		t.Fatal(rec.Body.String())
	}
	var out struct{ Data []struct{ Slug string } }
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || len(out.Data) != 2 {
		t.Fatal(rec.Body.String())
	}

	dry := NewService(WithDryRun(true))
	dry.AttachResourceRouter(router, p)
	share, offline := out.Data[0].Slug, out.Data[1].Slug
	if result, err := dry.TransferAiyingResource(ctx, share, false); err != nil || result["dry_run"] != true {
		t.Fatalf("dry run: %#v %v", result, err)
	}
	if marks, _ := dry.ListTransferMarks(ctx); len(marks) != 0 || drive.shares != 0 {
		t.Fatal("dry run caused writes")
	}

	// P1-6: request-level dry_run=true on POST /api/gaps/download_hdhive must perform zero DB writes.
	var markMu sync.Mutex
	var markedTMDB int64
	var markedSeason int
	svc.AttachRequestPendingMarker(func(_ context.Context, tmdbID int64, season int) error {
		markMu.Lock()
		markedTMDB, markedSeason = tmdbID, season
		markMu.Unlock()
		return nil
	})
	dryReqRec := httptest.NewRecorder()
	httpRouter.ServeHTTP(dryReqRec, httptest.NewRequest("POST", "/api/gaps/download_hdhive", strings.NewReader(
		`{"slug":"`+share+`","dry_run":true,"tmdb_id":42,"season":2,"mark_request_pending":true}`)))
	if dryReqRec.Code != 200 || !strings.Contains(dryReqRec.Body.String(), `"dry_run":true`) {
		t.Fatalf("request dry_run failed: %d %s", dryReqRec.Code, dryReqRec.Body.String())
	}
	if marks, _ := svc.ListTransferMarks(ctx); len(marks) != 0 || drive.shares != 0 || markedTMDB != 0 {
		t.Fatalf("request dry_run caused writes: marks=%d shares=%d markedTMDB=%d", len(marks), drive.shares, markedTMDB)
	}

	// P1-6: plugin-level cloud115 dry_run=true must short-circuit BEFORE any gap_transfer_marks write.
	if _, err := p.SavePluginConfig(ctx, "cloud115", map[string]any{"dry_run": true, "target_cid": "987"}, "test"); err != nil {
		t.Fatal(err)
	}
	pluginDryRec := httptest.NewRecorder()
	httpRouter.ServeHTTP(pluginDryRec, httptest.NewRequest("POST", "/api/gaps/download_hdhive", strings.NewReader(
		`{"slug":"`+share+`","tmdb_id":42,"season":2,"mark_request_pending":true}`)))
	if pluginDryRec.Code != 200 || !strings.Contains(pluginDryRec.Body.String(), `"dry_run":true`) {
		t.Fatalf("plugin dry_run failed: %d %s", pluginDryRec.Code, pluginDryRec.Body.String())
	}
	if marks, _ := svc.ListTransferMarks(ctx); len(marks) != 0 || drive.shares != 0 || markedTMDB != 0 {
		t.Fatalf("plugin dry_run caused writes: marks=%d shares=%d markedTMDB=%d", len(marks), drive.shares, markedTMDB)
	}
	// Restore cloud115 dry_run=false for live transfer & deduplication verification.
	if _, err := p.SavePluginConfig(ctx, "cloud115", map[string]any{"dry_run": false, "target_cid": "987"}, "test"); err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r := httptest.NewRecorder()
			httpRouter.ServeHTTP(r, httptest.NewRequest("POST", "/api/gaps/download_hdhive", strings.NewReader(`{"slug":"`+share+`","tmdb_id":42,"season":2,"mark_request_pending":true}`)))
			if r.Code != 200 {
				t.Error(r.Body.String())
			}
		}()
	}
	wg.Wait()
	if markedTMDB != 42 || markedSeason != 2 {
		t.Fatalf("mark_request_pending hook not called on live success: tmdb=%d season=%d", markedTMDB, markedSeason)
	}
	r := httptest.NewRecorder()
	httpRouter.ServeHTTP(r, httptest.NewRequest("POST", "/api/gaps/download_hdhive", strings.NewReader(`{"source":"aiying","slug":"`+offline+`"}`)))
	if r.Code != 200 || drive.shares != 1 || drive.offline != 1 {
		t.Fatalf("share=%d offline=%d response=%s", drive.shares, drive.offline, r.Body.String())
	}
	marks, err := svc.ListTransferMarks(ctx)
	if err != nil || len(marks) != 2 {
		t.Fatalf("marks: %+v %v", marks, err)
	}
	for _, mark := range marks {
		if mark.SeriesID != "s1" || mark.SeasonNumber != 2 || len(mark.EpisodeNumbers) != 1 || mark.EpisodeNumbers[0] != 3 ||
			(mark.Status != "transferred" && mark.Status != "submitted") {
			t.Fatalf("bad mark %+v", mark)
		}
	}
}

func TestManualHDHiveTransferMarksPendingAndNotifies(t *testing.T) {
	ctx := context.Background()
	mgr := openTestDB(t)
	svc := NewService(WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer))
	if err := svc.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	var markedTMDB int64
	var markedSeason int
	svc.AttachRequestPendingMarker(func(_ context.Context, tmdb int64, season int) error {
		markedTMDB, markedSeason = tmdb, season
		return nil
	})
	svc.AttachManualHDHiveTransfer(func(_ context.Context, slug, title, targetCID, mediaType string, dryRun bool) (map[string]any, error) {
		return map[string]any{
			"status":      "success",
			"provider":    "hdhive",
			"slug":        slug,
			"transferred": true,
			"target_cid":  "3512091384368596447",
			"data":        map[string]any{"status": "transferred"},
			"message":     "影巢资源已解锁并转存至 115，等待媒体入库",
		}, nil
	})
	type sentNotice struct {
		msg     string
		buttons []map[string]string
	}
	notified := make(chan sentNotice, 1)
	svc.AttachTransferButtonNotifier("https://mh.ikirito.de", func(_ context.Context, msg string, buttons []map[string]string) error {
		notified <- sentNotice{msg: msg, buttons: buttons}
		return nil
	})

	httpRouter := chi.NewRouter()
	svc.MountRoutes(httpRouter)

	rec := httptest.NewRecorder()
	httpRouter.ServeHTTP(rec, httptest.NewRequest("POST", "/api/gaps/download_hdhive", strings.NewReader(
		`{"slug":"hd-slug-1","series_name":"大明风华","title":"大明风华 (2019)","tmdb_id":96738,"season":0,"mark_request_pending":true}`)))
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"transferred":true`) {
		t.Fatalf("unexpected response: code=%d body=%s", rec.Code, rec.Body.String())
	}
	if markedTMDB != 96738 || markedSeason != 0 {
		t.Fatalf("expected mark_request_pending(96738,0), got (%d,%d)", markedTMDB, markedSeason)
	}
	select {
	case n := <-notified:
		if !strings.Contains(n.msg, "大明风华 (2019)") || !strings.Contains(n.msg, "115 转存完成") {
			t.Fatalf("unexpected notice: %q", n.msg)
		}
		if len(n.buttons) != 2 || !strings.Contains(n.buttons[0]["url"], "https://mh.ikirito.de/requests_admin?filter=7&search=") || n.buttons[1]["url"] != "https://mh.ikirito.de/requests_admin?filter=7" {
			t.Fatalf("unexpected buttons: %+v", n.buttons)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("expected transfer notification to fire")
	}
}
