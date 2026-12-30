package library

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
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
			"target_cid":  "1000000000000000001",
			"data":        map[string]any{"status": "transferred"},
			"message":     "影巢资源已解锁并转存至 115，等待媒体入库",
		}, nil
	})
	type sentNotice struct {
		msg     string
		buttons []map[string]string
	}
	notified := make(chan sentNotice, 1)
	svc.AttachTransferButtonNotifier("https://mh.example.com", func(_ context.Context, msg string, buttons []map[string]string) error {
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
		if len(n.buttons) != 2 || !strings.Contains(n.buttons[0]["url"], "https://mh.example.com/requests_admin?filter=7&search=") || n.buttons[1]["url"] != "https://mh.example.com/requests_admin?filter=7" {
			t.Fatalf("unexpected buttons: %+v", n.buttons)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("expected transfer notification to fire")
	}
}

func TestManualMultiSourceTransferNotifications_SuccessFailurePanAndDomainAdapt(t *testing.T) {
	ctx := context.Background()
	mgr := openTestDB(t)
	svc := NewService(WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer))
	if err := svc.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}

	type sentNotice struct {
		msg     string
		buttons []map[string]string
	}
	notified := make(chan sentNotice, 16)
	svc.AttachTransferButtonNotifier("https://mh.example.com", func(_ context.Context, msg string, buttons []map[string]string) error {
		notified <- sentNotice{msg: msg, buttons: buttons}
		return nil
	})
	expectNotice := func(t *testing.T) sentNotice {
		t.Helper()
		select {
		case n := <-notified:
			return n
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for transfer notification")
			return sentNotice{}
		}
	}
	expectNoNotice := func(t *testing.T) {
		t.Helper()
		select {
		case n := <-notified:
			t.Fatalf("expected no duplicate notice, got %+v", n)
		case <-time.After(150 * time.Millisecond):
		}
	}

	httpRouter := chi.NewRouter()
	svc.MountRoutes(httpRouter)

	// 1. HDHive Quark success + external entry domain adaptation (admin.example.net) + idempotent re-click no duplicate notice.
	svc.AttachManualHDHiveTransfer(func(_ context.Context, slug, title, targetCID, mediaType string, dryRun bool) (map[string]any, error) {
		switch slug {
		case "hd-quark-ok":
			return map[string]any{
				"status":      "success",
				"provider":    "quark115",
				"pan_type":    "quark",
				"slug":        slug,
				"transferred": true,
				"message":     "影巢夸克资源已解锁并提交夸克转存插件处理（电影），等待媒体入库",
			}, nil
		case "hd-quark-fail":
			return nil, errors.New("积分不足，无法解锁")
		case "hd-soft-error":
			return map[string]any{
				"status":   "error",
				"pan_type": "115",
				"message":  "115 分享链接已失效",
			}, nil
		default:
			return nil, errors.New("未知测试 slug")
		}
	})

	req1 := httptest.NewRequest("POST", "/api/gaps/download_hdhive", strings.NewReader(
		`{"slug":"hd-quark-ok","pan_type":"quark","series_name":"这个杀手不太冷","title":"这个杀手不太冷 (1994)","tmdb_id":101,"season":0,"mark_request_pending":true}`))
	req1.Header.Set("X-Forwarded-Host", "admin.example.net")
	req1.Header.Set("X-Forwarded-Proto", "https")
	rec1 := httptest.NewRecorder()
	httpRouter.ServeHTTP(rec1, req1)
	if rec1.Code != 200 {
		t.Fatalf("hd-quark-ok status=%d body=%s", rec1.Code, rec1.Body.String())
	}
	n1 := expectNotice(t)
	if !strings.Contains(n1.msg, "夸克转存完成") || !strings.Contains(n1.msg, "来源：影巢") || !strings.Contains(n1.msg, "网盘：夸克网盘") || !strings.Contains(n1.msg, "这个杀手不太冷 (1994)") {
		t.Fatalf("unexpected quark success notice: %q", n1.msg)
	}
	if len(n1.buttons) != 2 || !strings.HasPrefix(n1.buttons[0]["url"], "https://admin.example.net/requests_admin?filter=7&search=") || n1.buttons[1]["url"] != "https://admin.example.net/requests_admin?filter=7" {
		t.Fatalf("expected admin.example.net adaptive buttons, got %+v", n1.buttons)
	}

	// Idempotent re-click on hd-quark-ok must NOT send a second duplicate success notice.
	rec1Dup := httptest.NewRecorder()
	httpRouter.ServeHTTP(rec1Dup, httptest.NewRequest("POST", "/api/gaps/download_hdhive", strings.NewReader(
		`{"slug":"hd-quark-ok","pan_type":"quark","series_name":"这个杀手不太冷","title":"这个杀手不太冷 (1994)"}`)))
	if rec1Dup.Code != 200 || !strings.Contains(rec1Dup.Body.String(), `"already_transferred":true`) {
		t.Fatalf("expected already_transferred=true, got %d %s", rec1Dup.Code, rec1Dup.Body.String())
	}
	expectNoNotice(t)

	// 2. HDHive Quark failure -> notifies failure with pan_type hint and mh.example.com fallback on LAN host.
	req2 := httptest.NewRequest("POST", "/api/gaps/download_hdhive", strings.NewReader(
		`{"slug":"hd-quark-fail","pan_type":"quark","series_name":"星际穿越","title":"星际穿越 (2014)"}`))
	req2.Host = "192.168.1.100:10307"
	rec2 := httptest.NewRecorder()
	httpRouter.ServeHTTP(rec2, req2)
	n2 := expectNotice(t)
	if !strings.Contains(n2.msg, "夸克转存失败") || !strings.Contains(n2.msg, "网盘：夸克网盘") || !strings.Contains(n2.msg, "积分不足，无法解锁") {
		t.Fatalf("unexpected quark failure notice: %q", n2.msg)
	}
	if len(n2.buttons) != 2 || !strings.HasPrefix(n2.buttons[0]["url"], "https://mh.example.com/requests_admin?search=") || n2.buttons[1]["url"] != "https://mh.example.com/requests_admin" {
		t.Fatalf("expected mh.example.com fallback failure buttons, got %+v", n2.buttons)
	}

	// 3. HDHive soft error response (err == nil, status == "error") -> notifies failure, no transfer mark saved.
	rec3 := httptest.NewRecorder()
	httpRouter.ServeHTTP(rec3, httptest.NewRequest("POST", "/api/gaps/download_hdhive", strings.NewReader(
		`{"slug":"hd-soft-error","series_name":"盗梦空间","title":"盗梦空间 (2010)"}`)))
	n3 := expectNotice(t)
	if !strings.Contains(n3.msg, "115 转存失败") || !strings.Contains(n3.msg, "115 分享链接已失效") {
		t.Fatalf("unexpected soft-error failure notice: %q", n3.msg)
	}
	if svc.hasTransferMarkKey(ctx, "hdhive:hd-soft-error") {
		t.Fatal("soft error must not persist transfer mark")
	}

	// 4. TG unconfigured failure -> notifies failure!
	rec4 := httptest.NewRecorder()
	httpRouter.ServeHTTP(rec4, httptest.NewRequest("POST", "/api/gaps/download_hdhive", strings.NewReader(
		`{"source":"tg_monitor","slug":"tg:unconf","share_url":"https://pan.quark.cn/s/abc123","series_name":"沙丘","title":"沙丘 4K"}`)))
	n4 := expectNotice(t)
	if !strings.Contains(n4.msg, "夸克转存失败") || !strings.Contains(n4.msg, "来源：TG 频道") || !strings.Contains(n4.msg, "TG 网盘转存未配置") {
		t.Fatalf("unexpected TG unconfigured notice: %q", n4.msg)
	}

	// 5. TG Quark success + failure when configured.
	svc.AttachManualShareTransfer(func(_ context.Context, shareURL, passcode, targetCID, mediaType, title string, dryRun bool) (map[string]any, error) {
		if strings.Contains(shareURL, "bad") {
			return nil, errors.New("TG 夸克分享未成功转存任何文件")
		}
		return map[string]any{
			"status":      "success",
			"provider":    "tg_monitor",
			"pan_type":    "quark",
			"transferred": true,
			"message":     "TG 频道夸克分享已提交转存 115（电影），等待媒体入库",
		}, nil
	})
	rec5 := httptest.NewRecorder()
	httpRouter.ServeHTTP(rec5, httptest.NewRequest("POST", "/api/gaps/download_hdhive", strings.NewReader(
		`{"source":"tg_monitor","slug":"tg:ok1","share_url":"https://pan.quark.cn/s/ok1","series_name":"沙丘","title":"沙丘 4K"}`)))
	n5 := expectNotice(t)
	if !strings.Contains(n5.msg, "夸克转存完成") || !strings.Contains(n5.msg, "来源：TG 频道") || !strings.Contains(n5.msg, "网盘：夸克网盘") {
		t.Fatalf("unexpected TG success notice: %q", n5.msg)
	}
	rec6 := httptest.NewRecorder()
	httpRouter.ServeHTTP(rec6, httptest.NewRequest("POST", "/api/gaps/download_hdhive", strings.NewReader(
		`{"source":"tg_monitor","slug":"tg:bad1","share_url":"https://pan.quark.cn/s/bad1","series_name":"沙丘","title":"沙丘 4K"}`)))
	n6 := expectNotice(t)
	if !strings.Contains(n6.msg, "夸克转存失败") || !strings.Contains(n6.msg, "TG 夸克分享未成功转存任何文件") {
		t.Fatalf("unexpected TG failure notice: %q", n6.msg)
	}

	// 6. HHKan invalid magnet + offline success/failure.
	rec7 := httptest.NewRecorder()
	httpRouter.ServeHTTP(rec7, httptest.NewRequest("POST", "/api/gaps/download_hdhive", strings.NewReader(
		`{"source":"hhkan","slug":"hhkan:1:0","magnet":"not-a-magnet","series_name":"黑客帝国","title":"黑客帝国"}`)))
	n7 := expectNotice(t)
	if !strings.Contains(n7.msg, "115 离线转存失败") || !strings.Contains(n7.msg, "来源：好好看") || !strings.Contains(n7.msg, "无效的磁力链接格式") {
		t.Fatalf("unexpected HHKan invalid magnet notice: %q", n7.msg)
	}
	svc.AttachGapOfflineSubmitter(func(_ context.Context, magnet, targetCID, mediaType string) (map[string]any, error) {
		return map[string]any{"submitted": true, "message": "好好看磁力已提交 115 离线下载，等待媒体入库"}, nil
	})
	rec8 := httptest.NewRecorder()
	httpRouter.ServeHTTP(rec8, httptest.NewRequest("POST", "/api/gaps/download_hdhive", strings.NewReader(
		`{"source":"hhkan","slug":"hhkan:1:2","magnet":"magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567","series_name":"黑客帝国","title":"黑客帝国 4K"}`)))
	n8 := expectNotice(t)
	if !strings.Contains(n8.msg, "115 离线转存完成") || !strings.Contains(n8.msg, "来源：好好看") || !strings.Contains(n8.msg, "网盘：115离线") {
		t.Fatalf("unexpected HHKan success notice: %q", n8.msg)
	}
}

func TestManualHDHiveTransferV2ForwardsTMDBAndPanTypeWithoutHHKanMisroute(t *testing.T) {
	ctx := context.Background()
	mgr := openTestDB(t)
	svc := NewService(WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer))
	if err := svc.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	var gotReqs []ManualHDHiveTransferRequest
	svc.AttachManualHDHiveTransferV2(func(_ context.Context, req ManualHDHiveTransferRequest) (map[string]any, error) {
		gotReqs = append(gotReqs, req)
		return map[string]any{
			"status":      "success",
			"provider":    "hdhive",
			"pan_type":    req.PanType,
			"slug":        req.Slug,
			"transferred": true,
			"data":        map[string]any{"status": "transferred"},
			"message":     "影巢资源已解锁并转存至 115",
		}, nil
	})

	httpRouter := chi.NewRouter()
	svc.MountRoutes(httpRouter)

	// 1. HDHive 115 share link resource forwards tmdb_id + pan_type="115" cleanly.
	rec1 := httptest.NewRecorder()
	httpRouter.ServeHTTP(rec1, httptest.NewRequest("POST", "/api/gaps/download_hdhive", strings.NewReader(
		`{"source":"hdhive","slug":"hd-115-slug","pan_type":"115","media_type":"movie","tmdb_id":550,"title":"Fight Club 4K","series_name":"搏击俱乐部"}`)))
	if rec1.Code != 200 || !strings.Contains(rec1.Body.String(), `"transferred":true`) {
		t.Fatalf("hdhive 115 transfer failed: %d %s", rec1.Code, rec1.Body.String())
	}

	// 2. HDHive magnet resource MUST stay on HDHive handler (never misrouted to hhkan!).
	rec2 := httptest.NewRecorder()
	httpRouter.ServeHTTP(rec2, httptest.NewRequest("POST", "/api/gaps/download_hdhive", strings.NewReader(
		`{"source":"hdhive","slug":"hd-mag-slug","pan_type":"magnet","media_type":"movie","tmdb_id":550,"title":"Fight Club Magnet","series_name":"搏击俱乐部"}`)))
	if rec2.Code != 200 || !strings.Contains(rec2.Body.String(), `"transferred":true`) {
		t.Fatalf("hdhive magnet transfer failed: %d %s", rec2.Code, rec2.Body.String())
	}

	if len(gotReqs) != 2 {
		t.Fatalf("expected 2 HDHive v2 transfer calls, got %d", len(gotReqs))
	}
	if gotReqs[0].TMDBID != 550 || gotReqs[0].PanType != "115" || gotReqs[0].MediaType != "movie" || gotReqs[0].Slug != "hd-115-slug" {
		t.Fatalf("unexpected req 0: %+v", gotReqs[0])
	}
	if gotReqs[1].TMDBID != 550 || gotReqs[1].PanType != "magnet" || gotReqs[1].Slug != "hd-mag-slug" {
		t.Fatalf("unexpected req 1: %+v", gotReqs[1])
	}
}
