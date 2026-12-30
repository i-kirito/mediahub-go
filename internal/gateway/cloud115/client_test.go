package cloud115

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"mediahub-go/internal/platform/throttle"
)

func TestShareSnapshotRiskAndTransferThrottledBeforeRequest(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.URL.Path != "/share/snap" {
			t.Errorf("request should not have been sent: %s", r.URL.Path)
		}
		_, _ = w.Write([]byte(`{"state":false,"errno":"911","error":"操作频繁 receive_code=fixture-secret"}`))
	}))
	defer server.Close()
	client, err := NewClientWithOptions(Options{BaseURL: server.URL, Cookie: "UID=fixture"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.GetShareSnap(context.Background(), ShareSnapRequest{ShareCode: "fixture", ReceiveCode: "fixture-secret"})
	if !errors.Is(err, throttle.ErrRateLimited) || strings.Contains(err.Error(), "fixture-secret") ||
		client.ThrottleStats().State != throttle.StateCircuitOpen {
		t.Fatalf("share snapshot risk state not detected or sanitized: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Millisecond)
	defer cancel()
	_, err = client.TransferShare(ctx, TransferShareRequest{ShareCode: "fixture", TargetCID: "123"})
	if !errors.Is(err, ErrShareReceiveNotStarted) || !errors.Is(err, context.DeadlineExceeded) || requests.Load() != 1 {
		t.Fatalf("throttled receive reported wrong outcome: %v, requests=%d", err, requests.Load())
	}
}

func TestTransferShareNotifiesOnlyConfirmedLiveSuccess(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.FormValue("share_code") {
		case "confirmed":
			_, _ = w.Write([]byte(`{"state":true}`))
		case "unconfirmed":
			_, _ = w.Write([]byte(`{}`))
		default:
			_, _ = w.Write([]byte(`{"state":false}`))
		}
	}))
	defer server.Close()
	var sources []string
	for _, tc := range []struct {
		code          string
		clientDryRun  bool
		requestDryRun bool
		suppress      bool
	}{
		{code: "confirmed"},
		{code: "confirmed", clientDryRun: true},
		{code: "confirmed", requestDryRun: true},
		{code: "confirmed", suppress: true},
		{code: "unconfirmed"},
		{code: "failed"},
	} {
		client, err := NewClientWithOptions(Options{BaseURL: server.URL, Cookie: "fixture", DryRun: tc.clientDryRun})
		if err != nil {
			t.Fatal(err)
		}
		client.SetTransferSuccessObserver(func(source string) { sources = append(sources, source) })
		ctx := WithTransferSource(context.Background(), "fbz_request")
		if tc.suppress {
			ctx = WithoutTransferNotification(ctx)
		}
		_, err = client.TransferShare(ctx, TransferShareRequest{ShareCode: tc.code, TargetCID: "123", DryRun: tc.requestDryRun})
		if (err != nil) != (tc.code == "failed") {
			t.Fatalf("share %s transfer: %v", tc.code, err)
		}
	}
	if len(sources) != 1 || sources[0] != "fbz_request" {
		t.Fatalf("expected one notification for the confirmed live transfer, got %v", sources)
	}
}

func TestCloud115ListFoldersCheckQuotaAndMutateThrottle(t *testing.T) {
	const cookie = "UID=123456_A1_1700000000; CID=cidsecret987654; SEID=seidsecretabcdef; KID=kidsecret112233"

	var sleepCalls atomic.Int32
	var clockMu sync.Mutex
	now := time.Date(2026, 12, 15, 4, 0, 0, 0, time.UTC)
	nowFn := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		clockMu.Lock()
		now = now.Add(d)
		clockMu.Unlock()
	}

	bt := throttle.NewBatchThrottle(throttle.Config{
		BatchSize:            2,
		BatchCooldown:        30 * time.Second,
		CircuitBreakDuration: 5 * time.Minute,
		NowFunc:              nowFn,
		SleepFunc: func(ctx context.Context, d time.Duration) error {
			sleepCalls.Add(1)
			advance(d)
			return nil
		},
	})

	var moveCalls, deleteCalls, shareCalls atomic.Int32
	mux := http.NewServeMux()
	checkCookie := func(w http.ResponseWriter, r *http.Request) bool {
		if r.Header.Get("Cookie") != cookie {
			http.Error(w, "invalid cookie: "+cookie, http.StatusUnauthorized)
			return false
		}
		return true
	}

	mux.HandleFunc("/files", func(w http.ResponseWriter, r *http.Request) {
		if !checkCookie(w, r) {
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"state": true,
			"data": []map[string]any{
				{"cid": "1001", "pid": "0", "n": "影视", "c": 12},
				{"cid": "1002", "pid": "0", "n": "动漫", "c": 5},
				{"fid": "9001", "cid": "0", "n": "readme.txt"}, // file, not folder
			},
		})
	})

	mux.HandleFunc("/files/index_info", func(w http.ResponseWriter, r *http.Request) {
		if !checkCookie(w, r) {
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"state": true,
			"data": map[string]any{
				"space_info": map[string]any{
					"all_total":  map[string]any{"size": int64(1000000)},
					"all_use":    map[string]any{"size": int64(250000)},
					"all_remain": map[string]any{"size": int64(750000)},
				},
			},
		})
	})

	mux.HandleFunc("/files/move", func(w http.ResponseWriter, r *http.Request) {
		if !checkCookie(w, r) {
			return
		}
		moveCalls.Add(1)
		_ = r.ParseForm()
		if r.FormValue("pid") != "2002" || r.FormValue("fid[0]") != "f1" {
			http.Error(w, "unexpected move params", http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "message": "moved"})
	})

	mux.HandleFunc("/rb/delete", func(w http.ResponseWriter, r *http.Request) {
		if !checkCookie(w, r) {
			return
		}
		deleteCalls.Add(1)
		_ = r.ParseForm()
		if r.FormValue("fid[0]") != "f2" {
			http.Error(w, "unexpected delete params", http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "message": "deleted"})
	})

	mux.HandleFunc("/share/receive", func(w http.ResponseWriter, r *http.Request) {
		if !checkCookie(w, r) {
			return
		}
		shareCalls.Add(1)
		_ = r.ParseForm()
		if r.FormValue("share_code") != "sw3abc" || r.FormValue("receive_code") != "8899" || r.FormValue("cid") != "3003" {
			http.Error(w, "unexpected share params", http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "message": "received"})
	})

	srv := httptest.NewServer(mux)
	defer srv.Close()

	// Verify Stage 0 signature works.
	stage0Client := NewClient(cookie, bt)
	if !stage0Client.Configured() {
		t.Fatal("expected Stage 0 NewClient to be configured")
	}

	client, err := NewClientWithOptions(Options{
		Cookie:     cookie,
		Throttle:   bt,
		BaseURL:    srv.URL,
		HTTPClient: srv.Client(),
	})
	if err != nil {
		t.Fatalf("NewClientWithOptions: %v", err)
	}

	ctx := context.Background()

	folders, err := client.ListFolders(ctx, "0")
	if err != nil {
		t.Fatalf("ListFolders: %v", err)
	}
	if len(folders) != 2 || folders[0].CID != "1001" || folders[0].Name != "影视" {
		t.Fatalf("unexpected folders: %+v", folders)
	}

	quota, err := client.CheckQuota(ctx)
	if err != nil {
		t.Fatalf("CheckQuota: %v", err)
	}
	if quota.TotalBytes != 1000000 || quota.UsedBytes != 250000 || quota.RemainBytes != 750000 {
		t.Fatalf("unexpected quota: %+v", quota)
	}

	// 1st mutating call -> SafeMove
	moveRes, err := client.SafeMove(ctx, MoveRequest{FileIDs: []string{"f1"}, TargetCID: "2002"})
	if err != nil || !moveRes.OK || moveRes.DryRun || moveRes.MovedCount != 1 {
		t.Fatalf("SafeMove failed: %+v, err=%v", moveRes, err)
	}

	// 2nd mutating call -> SafeDelete (hits BatchSize=2, sets BatchCooldown=30s)
	delRes, err := client.SafeDelete(ctx, DeleteRequest{FileIDs: []string{"f2"}, ParentCID: "1001"})
	if err != nil || !delRes.OK || delRes.DryRun || delRes.DeletedCount != 1 {
		t.Fatalf("SafeDelete failed: %+v, err=%v", delRes, err)
	}

	// 3rd mutating call -> TransferShare (must sleep for batch cooldown before executing)
	trRes, err := client.TransferShare(ctx, TransferShareRequest{
		ShareURL:  "https://115.com/s/sw3abc?password=8899",
		TargetCID: "3003",
	})
	if err != nil || !trRes.OK || trRes.DryRun || trRes.ShareCode != "sw3abc" {
		t.Fatalf("TransferShare failed: %+v, err=%v", trRes, err)
	}

	if sleepCalls.Load() < 1 {
		t.Fatal("expected BatchThrottle cooldown sleep before 3rd mutating call")
	}
	stats := client.ThrottleStats()
	if stats.TotalAcquired != 3 || stats.BatchesCompleted != 1 {
		t.Fatalf("unexpected throttle stats: %+v", stats)
	}
	if moveCalls.Load() != 1 || deleteCalls.Load() != 1 || shareCalls.Load() != 1 {
		t.Fatalf("unexpected call counts: move=%d del=%d share=%d", moveCalls.Load(), deleteCalls.Load(), shareCalls.Load())
	}
}

func TestCloud115DryRunZeroOutboundRequests(t *testing.T) {
	const cookie = "UID=dryrun_uid_123456; CID=dryrun_cid_123456; SEID=dryrun_seid_123456"

	var httpHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		httpHits.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	bt := throttle.NewBatchThrottle(throttle.Config{BatchSize: 1, BatchCooldown: time.Hour})

	// Client-wide DryRun = true.
	dryClient, err := NewClientWithOptions(Options{
		Cookie:     cookie,
		Throttle:   bt,
		BaseURL:    srv.URL,
		HTTPClient: srv.Client(),
		DryRun:     true,
	})
	if err != nil {
		t.Fatalf("NewClientWithOptions: %v", err)
	}

	ctx := context.Background()
	mRes, err := dryClient.SafeMove(ctx, MoveRequest{FileIDs: []string{"1", "2"}, TargetCID: "99"})
	if err != nil || !mRes.DryRun || mRes.MovedCount != 2 {
		t.Fatalf("DryRun SafeMove: %+v, err=%v", mRes, err)
	}
	dRes, err := dryClient.SafeDelete(ctx, DeleteRequest{FileIDs: []string{"3"}})
	if err != nil || !dRes.DryRun || dRes.DeletedCount != 1 {
		t.Fatalf("DryRun SafeDelete: %+v, err=%v", dRes, err)
	}
	tRes, err := dryClient.TransferShare(ctx, TransferShareRequest{ShareCode: "sw999", TargetCID: "88"})
	if err != nil || !tRes.DryRun || tRes.ShareCode != "sw999" {
		t.Fatalf("DryRun TransferShare: %+v, err=%v", tRes, err)
	}

	// Per-request DryRun = true on a non-DryRun client.
	liveClient, err := NewClientWithOptions(Options{
		Cookie:     cookie,
		Throttle:   bt,
		BaseURL:    srv.URL,
		HTTPClient: srv.Client(),
		DryRun:     false,
	})
	if err != nil {
		t.Fatalf("NewClientWithOptions live: %v", err)
	}
	if res, err := liveClient.SafeMove(ctx, MoveRequest{FileIDs: []string{"1"}, TargetCID: "9", DryRun: true}); err != nil || !res.DryRun {
		t.Fatalf("per-req DryRun SafeMove failed: %+v, err=%v", res, err)
	}

	if httpHits.Load() != 0 {
		t.Fatalf("expected ZERO outbound HTTP calls in DryRun mode, got %d", httpHits.Load())
	}
}

func TestCloud115RiskControlTripsCircuitBreakerAndRedactsCookie(t *testing.T) {
	const cookie = "UID=998877_A1_170000; CID=cidsecret998877; SEID=seidsecret998877"

	var mode atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if mode.Load() == 0 {
			w.Header().Set("Retry-After", "120")
			http.Error(w, "too many requests for cookie="+cookie, http.StatusTooManyRequests)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"state":   false,
			"errNo":   91002,
			"message": "触发风控验证码 SEID=seidsecret998877",
		})
	}))
	defer srv.Close()

	now := time.Date(2026, 12, 15, 4, 0, 0, 0, time.UTC)
	bt := throttle.NewBatchThrottle(throttle.Config{
		BatchSize:               5,
		BatchCooldown:           time.Second,
		CircuitBreakDuration:    2 * time.Minute,
		MaxCircuitBreakDuration: 10 * time.Minute,
		NowFunc:                 func() time.Time { return now },
		SleepFunc:               func(ctx context.Context, d time.Duration) error { return ctx.Err() },
	})

	client, err := NewClientWithOptions(Options{
		Cookie:     cookie,
		Throttle:   bt,
		BaseURL:    srv.URL,
		HTTPClient: srv.Client(),
	})
	if err != nil {
		t.Fatalf("NewClientWithOptions: %v", err)
	}

	// 1. HTTP 429 triggers RecordRateLimit and returns redacted error wrapping ErrRateLimited & ErrRiskControl.
	_, err = client.SafeMove(context.Background(), MoveRequest{FileIDs: []string{"10"}, TargetCID: "20"})
	if !errors.Is(err, throttle.ErrRateLimited) || !errors.Is(err, ErrRiskControl) {
		t.Fatalf("expected ErrRateLimited and ErrRiskControl, got %v", err)
	}
	assertNoCookieLeak(t, err.Error(), cookie)

	stats := client.ThrottleStats()
	if stats.State != throttle.StateCircuitOpen || stats.TotalTrips != 1 || stats.ConsecutiveRateLimits != 1 {
		t.Fatalf("expected circuit_open after 429, got %+v", stats)
	}
	assertNoCookieLeak(t, stats.LastTripReason, cookie)

	// 2. While circuit is open, another call blocks and respects ctx cancellation.
	cancelCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := client.SafeDelete(cancelCtx, DeleteRequest{FileIDs: []string{"10"}}); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled while circuit open, got %v", err)
	}

	// 3. Advance clock past circuit break and trigger 115 JSON errno 91002 risk control.
	now = now.Add(15 * time.Minute)
	mode.Store(1)
	_, err = client.TransferShare(context.Background(), TransferShareRequest{ShareCode: "sw111", TargetCID: "222"})
	if !errors.Is(err, ErrRiskControl) || !errors.Is(err, throttle.ErrRateLimited) {
		t.Fatalf("expected ErrRiskControl on errno 91002, got %v", err)
	}
	assertNoCookieLeak(t, err.Error(), cookie)

	// 4. Invalid proxy must fail cleanly without leaking cookie.
	if _, err := NewClientWithOptions(Options{
		Cookie:   cookie,
		ProxyURL: "://bad-proxy",
	}); !errors.Is(err, ErrInvalidProxyURL) {
		t.Fatalf("expected ErrInvalidProxyURL, got %v", err)
	}
}

func TestCloud115ConcurrentRaceSafety(t *testing.T) {
	const cookie = "UID=race_uid_123456; CID=race_cid_123456; SEID=race_seid_123456"

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "message": "ok"})
	}))
	defer srv.Close()

	bt := throttle.NewBatchThrottle(throttle.Config{
		BatchSize:     3,
		BatchCooldown: time.Millisecond,
	})
	client, err := NewClientWithOptions(Options{
		Cookie:     cookie,
		Throttle:   bt,
		BaseURL:    srv.URL,
		HTTPClient: srv.Client(),
	})
	if err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := client.SafeMove(context.Background(), MoveRequest{FileIDs: []string{"1"}, TargetCID: "2"}); err != nil {
				t.Errorf("concurrent SafeMove: %v", err)
			}
			_ = client.ThrottleStats()
		}()
	}
	wg.Wait()
}

func TestCloud115ListFilesAndSearchFilesWithCookieRedaction(t *testing.T) {
	const cookie = "UID=778899_A1_1700000000; CID=cidlistsecret999; SEID=seidlistsecret999"

	var failSearch atomic.Bool
	mux := http.NewServeMux()
	mux.HandleFunc("/files", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Cookie") != cookie {
			http.Error(w, "unauthorized cookie="+cookie, http.StatusUnauthorized)
			return
		}
		if r.URL.Query().Get("cid") != "1001" || r.URL.Query().Get("limit") != "200" {
			http.Error(w, "unexpected /files params", http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"state": true,
			"data": []map[string]any{
				{"cid": "2001", "pid": "1001", "n": "Season 1"},
				{"fid": "8001", "cid": "1001", "pid": "0", "n": "Show.S01E01.2160p.mkv", "pc": "pc8001", "s": 4294967296, "sha": "abc1"},
				{"fid": 8002, "cid": 1001, "pid": 0, "n": "Show.S01E02.1080p.mkv", "pc": "pc8002", "s": "2147483648"},
			},
		})
	})

	mux.HandleFunc("/files/search", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Cookie") != cookie {
			http.Error(w, "unauthorized cookie="+cookie, http.StatusUnauthorized)
			return
		}
		if failSearch.Load() {
			http.Error(w, "search failed cookie="+cookie, http.StatusBadRequest)
			return
		}
		if r.URL.Query().Get("search_value") != "Inception" || r.URL.Query().Get("cid") != "0" {
			http.Error(w, "unexpected /files/search params", http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"state": true,
			"data": []map[string]any{
				{"cid": "3001", "pid": "0", "n": "Inception (2010)"},
				{"fid": "9101", "cid": "3001", "pid": "0", "n": "Inception.2160p.HEVC.mkv", "pc": "pc9101", "s": 12000000000},
				{"fid": "9102", "cid": "3001", "pid": "0", "n": "Inception.1080p.H264.mkv", "pc": "pc9102", "s": 5000000000},
			},
		})
	})

	srv := httptest.NewServer(mux)
	defer srv.Close()

	client, err := NewClientWithOptions(Options{
		Cookie:     cookie,
		BaseURL:    srv.URL,
		HTTPClient: srv.Client(),
	})
	if err != nil {
		t.Fatalf("NewClientWithOptions: %v", err)
	}

	ctx := context.Background()
	listed, err := client.ListFiles(ctx, "1001", 200)
	if err != nil {
		t.Fatalf("ListFiles: %v", err)
	}
	if len(listed) != 3 {
		t.Fatalf("expected 3 entries from ListFiles, got %d (%+v)", len(listed), listed)
	}
	if !listed[0].IsDir || listed[0].CID != "2001" || listed[0].ParentCID != "1001" {
		t.Fatalf("expected first entry to be dir, got %+v", listed[0])
	}
	if listed[1].IsDir || listed[1].FileID != "8001" || listed[1].CID != "1001" || listed[1].PickCode != "pc8001" || listed[1].Size != 4294967296 {
		t.Fatalf("unexpected second file entry: %+v", listed[1])
	}
	if listed[2].IsDir || listed[2].FileID != "8002" || listed[2].Size != 2147483648 {
		t.Fatalf("unexpected numeric fid/string size entry: %+v", listed[2])
	}

	searched, err := client.SearchFiles(ctx, "Inception", "")
	if err != nil {
		t.Fatalf("SearchFiles: %v", err)
	}
	if len(searched) != 3 || !searched[0].IsDir || searched[1].IsDir || searched[1].FileID != "9101" || searched[2].FileID != "9102" {
		t.Fatalf("unexpected SearchFiles results: %+v", searched)
	}

	// Error responses containing Cookie must be strictly redacted.
	failSearch.Store(true)
	_, err = client.SearchFiles(ctx, "Inception", "")
	if err == nil {
		t.Fatal("expected error when search fails")
	}
	for _, secret := range []string{cookie, "778899_A1_1700000000", "cidlistsecret999", "seidlistsecret999"} {
		if strings.Contains(err.Error(), secret) {
			t.Fatalf("SearchFiles error leaked cookie secret %q: %v", secret, err)
		}
	}
}

func assertNoCookieLeak(t *testing.T, s, cookie string) {
	t.Helper()
	for _, secret := range []string{cookie, "123456_A1_1700000000", "cidsecret", "seidsecret", "998877_A1_170000"} {
		if strings.Contains(s, secret) {
			t.Fatalf("cookie secret %q leaked in %q", secret, s)
		}
	}
}

func TestCloud115CreateOfflineTaskSignFlow(t *testing.T) {
	var spaceHits, addHits int
	var gotReferer, gotXRequestedWith, gotURL, gotCID, gotSign, gotTime string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/" && r.URL.Query().Get("ct") == "offline" && r.URL.Query().Get("ac") == "space":
			spaceHits++
			gotReferer = r.Header.Get("Referer")
			gotXRequestedWith = r.Header.Get("X-Requested-With")
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"state":true,"sign":"TESTSIGN","time":1890000000}`))
		case r.URL.Path == "/web/lixian/":
			addHits++
			_ = r.ParseForm()
			gotURL = r.PostFormValue("url")
			gotCID = r.PostFormValue("wp_path_id")
			gotSign = r.PostFormValue("sign")
			gotTime = r.PostFormValue("time")
			_, _ = w.Write([]byte(`{"state":true}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	client, err := NewClientWithOptions(Options{Cookie: "UID=offlinetest; CID=offcid", OfflineBaseURL: srv.URL})
	if err != nil {
		t.Fatalf("NewClientWithOptions: %v", err)
	}
	raw := "ed2k://|file|Big.Buck.2010.1080p.x264.mkv|1234567890|0123456789ABCDEF0123456789ABCDEF|/"
	var notified string
	client.SetTransferSuccessObserver(func(source string) { notified = source })
	res, err := client.CreateOfflineTask(WithTransferSource(context.Background(), "subscription_request"), OfflineTaskRequest{URL: raw, TargetCID: "42"})
	if err != nil {
		t.Fatalf("CreateOfflineTask: %v", err)
	}
	if spaceHits != 1 || addHits != 1 {
		t.Fatalf("expected space=1 add=1 calls, got space=%d add=%d", spaceHits, addHits)
	}
	if !res.OK || res.DryRun {
		t.Fatalf("expected live success result, got %+v", res)
	}
	if notified != "subscription_request" {
		t.Fatalf("offline receipt did not notify the organizer: %q", notified)
	}
	if res.URL != raw {
		t.Fatalf("normalized url = %q, want %q", res.URL, raw)
	}
	if gotURL != raw || gotCID != "42" || gotSign != "TESTSIGN" || gotTime != "1890000000" {
		t.Fatalf("add_task form mismatch: url=%q cid=%q sign=%q time=%q", gotURL, gotCID, gotSign, gotTime)
	}
	if gotXRequestedWith != "XMLHttpRequest" {
		t.Fatalf("X-Requested-With = %q, want XMLHttpRequest", gotXRequestedWith)
	}
	if !strings.HasPrefix(gotReferer, srv.URL) || !strings.Contains(gotReferer, "ct=offline") {
		t.Fatalf("Referer = %q, want offline space url", gotReferer)
	}
}

func TestCloud115CreateOfflineTaskNestedSignAndMagnetPassthrough(t *testing.T) {
	var gotURL, gotCID, gotSign, gotTime string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" && r.URL.Query().Get("ac") == "space" {
			_, _ = w.Write([]byte(`{"state":true,"data":{"sign":"NESTEDSIGN","time":"1700000000"}}`))
			return
		}
		_ = r.ParseForm()
		gotURL = r.PostFormValue("url")
		gotCID = r.PostFormValue("wp_path_id")
		gotSign = r.PostFormValue("sign")
		gotTime = r.PostFormValue("time")
		_, _ = w.Write([]byte(`{"state":true,"error":""}`))
	}))
	defer srv.Close()

	client, err := NewClientWithOptions(Options{Cookie: "UID=t; CID=c", OfflineBaseURL: srv.URL})
	if err != nil {
		t.Fatalf("NewClientWithOptions: %v", err)
	}
	magnet := "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567&dn=movie"
	res, err := client.CreateOfflineTask(context.Background(), OfflineTaskRequest{URL: magnet})
	if err != nil {
		t.Fatalf("CreateOfflineTask: %v", err)
	}
	if !res.OK {
		t.Fatalf("expected ok result, got %+v", res)
	}
	if gotURL != magnet {
		t.Fatalf("magnet should pass through unchanged, got %q", gotURL)
	}
	if gotCID != "0" {
		t.Fatalf("default target cid = %q, want 0", gotCID)
	}
	if gotSign != "NESTEDSIGN" || gotTime != "1700000000" {
		t.Fatalf("nested sign/time not picked up: sign=%q time=%q", gotSign, gotTime)
	}
}

func TestCloud115CreateOfflineTaskDryRunAndValidation(t *testing.T) {
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		_, _ = w.Write([]byte(`{"state":true}`))
	}))
	defer srv.Close()

	dryClient, err := NewClientWithOptions(Options{Cookie: "UID=t; CID=c", OfflineBaseURL: srv.URL, DryRun: true})
	if err != nil {
		t.Fatalf("NewClientWithOptions dry: %v", err)
	}
	res, err := dryClient.CreateOfflineTask(context.Background(), OfflineTaskRequest{URL: "magnet:?xt=urn:btih:x"})
	if err != nil {
		t.Fatalf("dry-run CreateOfflineTask: %v", err)
	}
	if !res.DryRun || !res.OK {
		t.Fatalf("expected dry-run ok result, got %+v", res)
	}
	if atomic.LoadInt32(&hits) != 0 {
		t.Fatalf("dry-run sent %d outbound requests", hits)
	}

	liveClient, err := NewClientWithOptions(Options{Cookie: "UID=t; CID=c", OfflineBaseURL: srv.URL})
	if err != nil {
		t.Fatalf("NewClientWithOptions live: %v", err)
	}
	if _, err := liveClient.CreateOfflineTask(context.Background(), OfflineTaskRequest{URL: "   "}); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("empty url: want ErrInvalidArgument, got %v", err)
	}
	if _, err := liveClient.CreateOfflineTask(context.Background(), OfflineTaskRequest{URL: "ed2k://|file|x|1|tooshort|/"}); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("invalid ed2k: want ErrInvalidArgument, got %v", err)
	}

	unconfigured, err := NewClientWithOptions(Options{Cookie: "", OfflineBaseURL: srv.URL})
	if err != nil {
		t.Fatalf("NewClientWithOptions unconfigured: %v", err)
	}
	if _, err := unconfigured.CreateOfflineTask(context.Background(), OfflineTaskRequest{URL: "magnet:?xt=urn:btih:x"}); !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("missing cookie: want ErrNotConfigured, got %v", err)
	}
}

func TestCloud115CreateOfflineTaskMissingSign(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" && r.URL.Query().Get("ac") == "space" {
			_, _ = w.Write([]byte(`{"state":true}`))
			return
		}
		t.Errorf("add_task_url should not be called when sign/time missing")
		_, _ = w.Write([]byte(`{"state":true}`))
	}))
	defer srv.Close()

	client, err := NewClientWithOptions(Options{Cookie: "UID=t; CID=c", OfflineBaseURL: srv.URL})
	if err != nil {
		t.Fatalf("NewClientWithOptions: %v", err)
	}
	_, err = client.CreateOfflineTask(context.Background(), OfflineTaskRequest{URL: "magnet:?xt=urn:btih:x"})
	if err == nil || !strings.Contains(err.Error(), "missing sign/time") {
		t.Fatalf("want missing sign/time error, got %v", err)
	}
}

func TestNormalizeED2KURL(t *testing.T) {
	link := "ed2k://|file|movie.mkv|999|abcdefabcdefabcdefabcdefabcdefab|/"
	if got := NormalizeED2KURL("  " + link + "  "); got != link {
		t.Fatalf("trimmed link = %q, want %q", got, link)
	}
	if got := NormalizeED2KURL("text before " + link + " text after"); got != link {
		t.Fatalf("embedded link = %q, want %q", got, link)
	}
	if got := NormalizeED2KURL("ed2k://|file|x|1|nothexhexnothexhexnothexno|/"); got != "" {
		t.Fatalf("invalid ed2k should not match, got %q", got)
	}
	if got := NormalizeED2KURL("magnet:?xt=urn:btih:x"); got != "" {
		t.Fatalf("magnet should not match ed2k regex, got %q", got)
	}
}

func TestCloud115GetShareSnapAndCreateFolder(t *testing.T) {
	const cookie = "UID=snap_uid_123456; CID=snap_cid_123456; SEID=snap_seid_123456"

	var snapHits, folderHits atomic.Int32
	var lastShareCode, lastReceiveCode, lastOffset, lastLimit string
	var lastReferer, lastOrigin string
	mux := http.NewServeMux()
	mux.HandleFunc("/share/snap", func(w http.ResponseWriter, r *http.Request) {
		snapHits.Add(1)
		if r.Header.Get("Cookie") != cookie {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		q := r.URL.Query()
		lastShareCode = q.Get("share_code")
		lastReceiveCode = q.Get("receive_code")
		lastOffset = q.Get("offset")
		lastLimit = q.Get("limit")
		lastReferer = r.Header.Get("Referer")
		lastOrigin = r.Header.Get("Origin")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"state":true,"data":{"count":2,"list":[
			{"n":"Show.S01E01.mkv","fid":"111","s":1024,"fc":"1"},
			{"n":"Sub","cid":"222","fc":"0"}
		]}}`))
	})
	mux.HandleFunc("/files/add", func(w http.ResponseWriter, r *http.Request) {
		folderHits.Add(1)
		if r.Header.Get("Cookie") != cookie {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if err := r.ParseForm(); err != nil {
			http.Error(w, "bad form", http.StatusBadRequest)
			return
		}
		if r.Form.Get("cname") != "Season 1" || r.Form.Get("pid") != "100" {
			http.Error(w, "unexpected form", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"state":true,"data":{"cid":"333"}}`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	client, err := NewClientWithOptions(Options{
		Cookie:     cookie,
		Throttle:   throttle.NewBatchThrottle(throttle.Config{BatchSize: 5, BatchCooldown: time.Minute}),
		BaseURL:    srv.URL,
		HTTPClient: srv.Client(),
	})
	if err != nil {
		t.Fatalf("NewClientWithOptions: %v", err)
	}
	ctx := context.Background()

	snap, err := client.GetShareSnap(ctx, ShareSnapRequest{ShareCode: "sw999", ReceiveCode: "pwd1", CID: "0", Offset: 0, Limit: 100})
	if err != nil {
		t.Fatalf("GetShareSnap: %v", err)
	}
	if snap.Count != 2 || len(snap.Items) != 2 {
		t.Fatalf("unexpected snap: %+v", snap)
	}
	if snap.Items[0].Name != "Show.S01E01.mkv" || snap.Items[0].FileID != "111" || snap.Items[0].IsDir || snap.Items[0].Size != 1024 {
		t.Fatalf("unexpected file item: %+v", snap.Items[0])
	}
	if !snap.Items[1].IsDir || snap.Items[1].CID != "222" {
		t.Fatalf("unexpected folder item: %+v", snap.Items[1])
	}
	if lastShareCode != "sw999" || lastReceiveCode != "pwd1" || lastOffset != "0" || lastLimit != "100" {
		t.Fatalf("unexpected query params: %+v", lastShareCode)
	}
	if lastReferer != "https://115cdn.com/s/sw999?password=pwd1" || lastOrigin != "https://115cdn.com" {
		t.Fatalf("unexpected share headers: referer=%q origin=%q", lastReferer, lastOrigin)
	}

	folderID, err := client.CreateFolder(ctx, "Season 1", "100")
	if err != nil {
		t.Fatalf("CreateFolder: %v", err)
	}
	if folderID != "333" || folderHits.Load() != 1 {
		t.Fatalf("unexpected folder result: id=%q hits=%d", folderID, folderHits.Load())
	}

	// state=false surfaces the API error message.
	mux.HandleFunc("/share/snap2", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"state":false,"error":"密码错误"}`))
	})
	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"state":false,"error":"密码错误"}`))
	}))
	defer srv2.Close()
	client2, _ := NewClientWithOptions(Options{Cookie: cookie, BaseURL: srv2.URL, HTTPClient: srv2.Client()})
	if _, err := client2.GetShareSnap(ctx, ShareSnapRequest{ShareCode: "sw000"}); err == nil ||
		!strings.Contains(err.Error(), "密码错误") {
		t.Fatalf("expected share error message, got %v", err)
	}

	// Dry-run refuses both verification-critical reads (no fake success).
	dryClient, err := NewClientWithOptions(Options{Cookie: cookie, BaseURL: srv.URL, HTTPClient: srv.Client(), DryRun: true})
	if err != nil {
		t.Fatalf("dry client: %v", err)
	}
	if _, err := dryClient.GetShareSnap(ctx, ShareSnapRequest{ShareCode: "sw999"}); !errors.Is(err, ErrDryRun) {
		t.Fatalf("expected ErrDryRun for GetShareSnap, got %v", err)
	}
	if _, err := dryClient.CreateFolder(ctx, "X", "0"); !errors.Is(err, ErrDryRun) {
		t.Fatalf("expected ErrDryRun for CreateFolder, got %v", err)
	}
	if snapHits.Load() != 1 {
		t.Fatalf("dry-run must not hit the network, snap hits=%d", snapHits.Load())
	}
}

func TestCloud115OfflineRequiresExplicitReceipt(t *testing.T) {
	for _, tc := range []struct {
		name, space, body string
		status            int
		rejected          bool
	}{
		{name: "missing state", body: `{"message":"maybe"}`},
		{name: "invalid state", body: `{"state":{"unexpected":true}}`},
		{name: "malformed response", body: `not-json`},
		{name: "duplicate", body: `{"state":false,"error":"任务已存在"}`},
		{name: "server failure", status: http.StatusInternalServerError},
		{name: "preflight failed", space: `{"state":false,"error":"离线额度不足"}`, rejected: true},
		{name: "quota", body: `{"state":false,"error":"离线额度不足"}`, rejected: true},
		{name: "quota without state", body: `{"message":"离线任务次数已用完"}`, rejected: true},
		{name: "rate", status: http.StatusTooManyRequests, rejected: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/" {
					if tc.space != "" {
						_, _ = w.Write([]byte(tc.space))
						return
					}
					_, _ = w.Write([]byte(`{"state":true,"sign":"test","time":123}`))
					return
				}
				if tc.space != "" {
					t.Error("sent offline add after failed preflight")
				}
				if tc.status != 0 {
					w.WriteHeader(tc.status)
				}
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			c, err := NewClientWithOptions(Options{Cookie: "UID=fixture; CID=fixture", OfflineBaseURL: srv.URL})
			if err != nil {
				t.Fatal(err)
			}
			res, err := c.CreateOfflineTask(context.Background(), OfflineTaskRequest{URL: "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567"})
			if res != nil || err == nil || errors.Is(err, ErrOfflineNotSubmitted) != tc.rejected {
				t.Fatalf("result=%+v err=%v, want rejected=%t", res, err, tc.rejected)
			}
		})
	}
}

func TestSafeMove_AcceptsEmptyStringErrno(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/files/move" {
			t.Fatalf("unexpected path %s", r.URL.Path)
		}
		_, _ = w.Write([]byte(`{"state":true,"error":"","errno":""}`))
	}))
	defer srv.Close()

	c, err := NewClientWithOptions(Options{
		Cookie:  "UID=fixture; CID=fixture",
		BaseURL: srv.URL,
	})
	if err != nil {
		t.Fatal(err)
	}
	res, err := c.SafeMove(context.Background(), MoveRequest{
		FileIDs:   []string{"123456"},
		TargetCID: "999999",
	})
	if err != nil {
		t.Fatalf("SafeMove failed on empty-string errno: %v", err)
	}
	if res == nil || !res.OK || res.MovedCount != 1 {
		t.Fatalf("unexpected MoveResult: %+v", res)
	}
}

func TestCreateOfflineTask_ErrOfflineTaskAlreadyExistsSentinelAndErrno10008(t *testing.T) {
	const testCookie = "UID=123456_A1_1700000000; CID=secretcid_ae; SEID=secretseid_ae"

	cases := []struct {
		name       string
		statusCode int
		body       string
	}{
		{
			name: "chinese_message",
			body: `{"state":false,"error":"任务已存在"}`,
		},
		{
			name: "numeric_errcode_10008_without_message",
			body: `{"state":false,"errcode":10008,"error_msg":""}`,
		},
		{
			name: "string_errcode_10008_with_empty_errno",
			body: `{"state":false,"errno":"","errcode":"10008","error":""}`,
		},
		{
			name: "english_already_added",
			body: `{"state":false,"error_msg":"task already added"}`,
		},
		{
			name: "non_zero_errno_with_errcode_10008",
			body: `{"state":false,"errno":1,"errcode":10008,"error_msg":""}`,
		},
		{
			name:       "http_400_already_exists_redacts_cookie",
			statusCode: http.StatusBadRequest,
			body:       `{"state":false,"error":"offline task already exists cookie=` + testCookie + `"}`,
		},
		{
			name:       "http_400_json_errcode_10008_without_message",
			statusCode: http.StatusBadRequest,
			body:       `{"state":false,"errcode":"10008","error_msg":"","debug":"cookie=` + testCookie + `"}`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/" && r.URL.Query().Get("ac") == "space" {
					_, _ = w.Write([]byte(`{"state":true,"errno":"","sign":"sig10008","time":1700000000}`))
					return
				}
				if tc.statusCode != 0 {
					w.WriteHeader(tc.statusCode)
				}
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()

			c, err := NewClientWithOptions(Options{
				Cookie:         testCookie,
				OfflineBaseURL: srv.URL,
				Throttle:       throttle.NewBatchThrottle(throttle.Config{BatchSize: 100, BatchCooldown: time.Millisecond}),
			})
			if err != nil {
				t.Fatalf("NewClientWithOptions: %v", err)
			}

			res, err := c.CreateOfflineTask(context.Background(), OfflineTaskRequest{
				URL:       "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567",
				TargetCID: "42",
			})
			if res != nil {
				t.Fatalf("expected nil result on already-exists, got %+v", res)
			}
			if !errors.Is(err, ErrOfflineTaskAlreadyExists) {
				t.Fatalf("expected errors.Is(err, ErrOfflineTaskAlreadyExists), got %v", err)
			}
			if !strings.Contains(err.Error(), "cloud115: offline task already exists") {
				t.Fatalf("error text %q must preserve legacy compatibility string", err.Error())
			}
			if errors.Is(err, ErrOfflineNotSubmitted) {
				t.Fatalf("already-exists error must not be wrapped as ErrOfflineNotSubmitted: %v", err)
			}
			for _, secret := range []string{testCookie, "secretcid_ae", "secretseid_ae"} {
				if strings.Contains(err.Error(), secret) {
					t.Fatalf("error leaked cookie secret %q: %v", secret, err)
				}
			}
		})
	}
}

func TestCloud115IsDirStrictlyEmpty(t *testing.T) {
	const testCookie = "UID=strict_uid; CID=strict_cid; SEID=strict_seid"
	var respBody atomic.Value
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(respBody.Load().(string)))
	}))
	defer srv.Close()

	c, err := NewClientWithOptions(Options{
		Cookie:   testCookie,
		BaseURL:  srv.URL,
		Throttle: throttle.NewBatchThrottle(throttle.Config{BatchSize: 100, BatchCooldown: time.Millisecond}),
	})
	if err != nil {
		t.Fatalf("NewClientWithOptions: %v", err)
	}

	// 1. Canceled ctx MUST abort immediately with zero HTTP calls.
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if empty, err := c.IsDirStrictlyEmpty(canceledCtx, "555"); !errors.Is(err, context.Canceled) || empty {
		t.Fatalf("canceled ctx: empty=%v err=%v want false/context.Canceled", empty, err)
	}
	if hits.Load() != 0 {
		t.Fatalf("canceled ctx must not issue HTTP request, hits=%d", hits.Load())
	}

	// 2. Strictly empty response accepts ONLY the 4 exact whitelisted state tokens: true, 1, "1", "true".
	for _, okBody := range []string{
		`{"state":true,"count":0,"data":[]}`,
		`{"state":1,"count":0,"data":[]}`,
		`{"state":"1","count":0,"data":[]}`,
		`{"state":"true","count":0,"data":[]}`,
	} {
		respBody.Store(okBody)
		if empty, err := c.IsDirStrictlyEmpty(context.Background(), "555"); err != nil || !empty {
			t.Fatalf("expected strictly empty true for %s, got empty=%v err=%v", okBody, empty, err)
		}
	}

	// 3. count > 0 MUST return non-empty even if data is empty.
	respBody.Store(`{"state":true,"count":2,"data":[]}`)
	if empty, err := c.IsDirStrictlyEmpty(context.Background(), "555"); err != nil || empty {
		t.Fatalf("count>0 must return empty=false, got empty=%v err=%v", empty, err)
	}

	// 4. Malformed/bad entries inside data MUST return non-empty (NEVER silently skipped!).
	for _, body := range []string{
		`{"state":true,"count":0,"data":[{"broken":123}]}`,
		`{"state":true,"count":0,"data":[123]}`,
		`{"state":true,"count":0,"data":["bad-entry"]}`,
	} {
		respBody.Store(body)
		if empty, err := c.IsDirStrictlyEmpty(context.Background(), "555"); err != nil || empty {
			t.Fatalf("body %s must NOT report empty=true, got empty=%v err=%v", body, empty, err)
		}
	}

	// 5. Non-scalar/unknown state, missing/null data, missing count, or state=false MUST fail closed (empty=false, err!=nil).
	for _, body := range []string{
		`{"state":{},"count":0,"data":[]}`,
		`{"state":[],"count":0,"data":[]}`,
		`{"state":"unknown","count":0,"data":[]}`,
		`{"state":" TRUE ","count":0,"data":[]}`,
		`{"state":" 1 ","count":0,"data":[]}`,
		`{"state":"TRUE","count":0,"data":[]}`,
		`{"state":1.0000000000000001,"count":0,"data":[]}`,
		`{"state":1.0,"count":0,"data":[]}`,
		`{"state":null,"count":0,"data":[]}`,
		`{"state":0,"count":0,"data":[]}`,
		`{"state":"","count":0,"data":[]}`,
		`{"state":true,"count":0}`,
		`{"state":true,"count":0,"data":null}`,
		`{"state":true,"data":[]}`,
		`{"state":true,"count":0,"data":"not-array"}`,
		`{"state":false,"errno":99,"error":"failed","count":0,"data":[]}`,
		`not-json`,
	} {
		respBody.Store(body)
		if empty, err := c.IsDirStrictlyEmpty(context.Background(), "555"); err == nil || empty {
			t.Fatalf("invalid body %s must fail closed, got empty=%v err=%v", body, empty, err)
		}
	}
}

func TestCloud115ShareReceiveRiskControl4200041(t *testing.T) {
	const cookie = "UID=4200041_A1_170000; CID=cidsecret4200041; SEID=seidsecret4200041"

	cases := []struct {
		name string
		body string
	}{
		{
			name: "errno_4200041_with_msg",
			body: `{"state":false,"errno":4200041,"msg":"你已被限制接收，如有疑问请联系客服"}`,
		},
		{
			name: "risk_message_without_known_errno",
			body: `{"state":false,"errno":1,"msg":"你已被限制接收，如有疑问请联系客服"}`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.URL.Path != "/share/receive" {
					http.NotFound(w, r)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()

			bt := throttle.NewBatchThrottle(throttle.Config{
				BatchSize:            5,
				BatchCooldown:        time.Second,
				CircuitBreakDuration: 2 * time.Minute,
			})
			client, err := NewClientWithOptions(Options{
				Cookie:     cookie,
				Throttle:   bt,
				BaseURL:    srv.URL,
				HTTPClient: srv.Client(),
			})
			if err != nil {
				t.Fatalf("NewClientWithOptions: %v", err)
			}

			_, err = client.TransferShare(context.Background(), TransferShareRequest{
				ShareCode:   "sw3limit",
				ReceiveCode: "1234",
				TargetCID:   "9001",
			})
			if !errors.Is(err, ErrRiskControl) || !errors.Is(err, throttle.ErrRateLimited) {
				t.Fatalf("expected ErrRiskControl and throttle.ErrRateLimited, got %v", err)
			}
			var apiErr *APIError
			if !errors.As(err, &apiErr) || !apiErr.RiskControl || !strings.Contains(apiErr.Message, "你已被限制接收") {
				t.Fatalf("expected RiskControl APIError with message, got %+v", apiErr)
			}
			stats := client.ThrottleStats()
			if stats.State != throttle.StateCircuitOpen || stats.TotalTrips != 1 || stats.ConsecutiveRateLimits != 1 {
				t.Fatalf("expected circuit breaker tripped on 4200041 risk error, got %+v", stats)
			}
		})
	}
}
