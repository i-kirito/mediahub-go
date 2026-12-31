package hhkan

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func encryptAES256CBCForTest(t *testing.T, key, iv, plaintext []byte) []byte {
	t.Helper()
	block, err := aes.NewCipher(key)
	if err != nil {
		t.Fatalf("NewCipher: %v", err)
	}
	pad := aes.BlockSize - (len(plaintext) % aes.BlockSize)
	padded := append(append([]byte(nil), plaintext...), bytes.Repeat([]byte{byte(pad)}, pad)...)
	ct := make([]byte, len(padded))
	cipher.NewCBCEncrypter(block, iv).CryptBlocks(ct, padded)
	return append(append([]byte(nil), iv...), ct...)
}

func TestDecryptAES256CBCAndLeadingJSON(t *testing.T) {
	iv := []byte("0123456789abcdef")
	plain := []byte(`{"items":[{"id":123,"title":"<em>三傻</em>大闹宝莱坞"}]}trailing`)
	enc := encryptAES256CBCForTest(t, []byte(nativeAESKey), iv, plain)

	got, err := decryptAES256CBC([]byte(nativeAESKey), enc)
	if err != nil {
		t.Fatalf("decryptAES256CBC: %v", err)
	}
	if !bytes.Equal(got, plain) {
		t.Fatalf("decrypted mismatch: got=%q want=%q", got, plain)
	}
	obj, err := parseLeadingJSONObject(got)
	if err != nil {
		t.Fatalf("parseLeadingJSONObject: %v", err)
	}
	items, ok := obj["items"].([]any)
	if !ok || len(items) != 1 {
		t.Fatalf("unexpected items: %#v", obj)
	}
}

func TestSignNativeRequestAndQuoteAll(t *testing.T) {
	if got := quoteAll("三傻 2009/a-b_c.d~"); got != "%E4%B8%89%E5%82%BB%202009%2Fa-b_c.d~" {
		t.Fatalf("quoteAll mismatch: %q", got)
	}
	sig := signNativeRequest("/vod/search/query", []queryPair{
		{k: "k", v: "三傻"},
		{k: "appId", v: "hkan"},
	}, "1700000000000")
	if len(sig) != 40 {
		t.Fatalf("expected 40-char sha1 hex, got %q", sig)
	}
}

func TestNativeClientEndToEndFlow(t *testing.T) {
	iv := []byte("fedcba9876543210")
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("sign") == "" || r.Header.Get("x-token") == "" {
			http.Error(w, "missing signature headers", http.StatusBadRequest)
			return
		}
		var payload map[string]any
		switch r.URL.Path {
		case "/vod/search/query":
			payload = map[string]any{
				"items": []any{
					map[string]any{"id": 0, "title": "广告位"},
					map[string]any{
						"id":          "98765",
						"title":       "<font>三傻大闹宝莱坞</font>",
						"channelName": "电影",
						"year":        map[string]any{"name": "2009"},
						"area":        []any{map[string]any{"name": "印度"}},
						"labels":      []any{map[string]any{"name": "喜剧"}},
						"bottomLabel": "9.2分",
					},
				},
			}
		case "/v2/vod/detail.capi":
			payload = map[string]any{
				"id":        "98765",
				"title":     "三傻大闹宝莱坞",
				"magnetUrl": "vod/magnets?id=mkey-42",
				"summary":   "经典印度电影",
			}
		case "/vod/magnets.capi":
			payload = map[string]any{
				"magnets": []any{
					map[string]any{
						"items": []any{
							map[string]any{"id": "mid-1", "fileName": "3.Idiots.2009.1080p.BluRay", "fileSize": "12.5GB"},
						},
					},
				},
				"netdisk": []any{map[string]any{"title": "115网盘"}},
			}
		case "/vod/magnet/detail":
			payload = map[string]any{
				"fileName": "3.Idiots.2009.1080p.BluRay",
				"magnet":   "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567",
				"fileSize": "12.5GB",
			}
		default:
			http.NotFound(w, r)
			return
		}
		raw, _ := json.Marshal(payload)
		enc := encryptAES256CBCForTest(t, []byte(nativeAESKey), iv, raw)
		w.Header().Set("encrypted", "1")
		_, _ = w.Write(enc)
	}))
	defer srv.Close()

	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatalf("parse url: %v", err)
	}
	host, portStr, err := net.SplitHostPort(u.Host)
	if err != nil {
		t.Fatalf("split host port: %v", err)
	}
	port, _ := strconv.Atoi(portStr)

	nc := NewNative(5 * time.Second)
	nc.hosts = []string{host}
	nc.port = port

	client := NewWithNative("http://127.0.0.1:8899", "", 5*time.Second, nc)
	if client.Mode() != "builtin" || !client.Configured() {
		t.Fatalf("expected builtin configured client, got mode=%q configured=%v", client.Mode(), client.Configured())
	}

	ctx := context.Background()
	items, _, err := client.Search(ctx, "三傻", 10)
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(items) != 1 || items[0].VodID != "98765" || items[0].Title != "三傻大闹宝莱坞" || items[0].Year != "2009" || items[0].Type != "电影" || items[0].Rating != "9.2" {
		t.Fatalf("unexpected search items: %+v", items)
	}

	bt, err := client.BTByVod(ctx, "98765")
	if err != nil {
		t.Fatalf("BTByVod: %v", err)
	}
	if !bt.HasBT || bt.Count != 1 || bt.Items[0].MagnetID != "mid-1" {
		t.Fatalf("unexpected BT result: %+v", bt)
	}

	mag, err := client.MagnetByID(ctx, "mid-1")
	if err != nil {
		t.Fatalf("MagnetByID: %v", err)
	}
	if mag.Magnet != "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567" || len(mag.PanList) != 1 {
		t.Fatalf("unexpected magnet result: %+v", mag)
	}

	// Stateful index fallback should also work via shared NativeClient.
	magIdx, err := client.Magnet(ctx, 0)
	if err != nil || magIdx.Magnet != mag.Magnet {
		t.Fatalf("stateful Magnet(0) failed: %+v err=%v", magIdx, err)
	}
}

func TestNativeClientMagnetCacheAndPersistentReload(t *testing.T) {
	iv := []byte("0123456789abcdef")
	var detailCalls atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/vod/magnet/detail" {
			http.NotFound(w, r)
			return
		}
		detailCalls.Add(1)
		payload := map[string]any{
			"fileName": "Taxidermia.2006.1080p.BluRay.REMUX.mkv",
			"magnet":   "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567",
			"fileSize": "22.4GB",
		}
		raw, _ := json.Marshal(payload)
		enc := encryptAES256CBCForTest(t, []byte(nativeAESKey), iv, raw)
		w.Header().Set("encrypted", "1")
		_, _ = w.Write(enc)
	}))
	defer srv.Close()

	u, _ := url.Parse(srv.URL)
	host, portStr, _ := net.SplitHostPort(u.Host)
	port, _ := strconv.Atoi(portStr)

	var dbMu sync.Mutex
	persisted := make(map[string]MagnetResult)
	loadFn := func(_ context.Context, magnetID string) (MagnetResult, bool) {
		dbMu.Lock()
		defer dbMu.Unlock()
		res, ok := persisted[magnetID]
		return res, ok
	}
	saveFn := func(_ context.Context, magnetID string, res MagnetResult) {
		dbMu.Lock()
		defer dbMu.Unlock()
		persisted[magnetID] = res
	}

	ctx := context.Background()
	nc1 := NewNative(5 * time.Second)
	nc1.SetUpstreamForTest([]string{host}, port)
	nc1.SetMagnetCache(loadFn, saveFn)

	res1, err := nc1.MagnetByID(ctx, "4jo8pylg76", 5*time.Second)
	if err != nil {
		t.Fatalf("first MagnetByID: %v", err)
	}
	if res1.Magnet != "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567" || detailCalls.Load() != 1 {
		t.Fatalf("unexpected first result=%+v calls=%d", res1, detailCalls.Load())
	}

	// Second call hits in-memory cache with 0 upstream calls.
	res2, err := nc1.MagnetByID(ctx, "4jo8pylg76", 5*time.Second)
	if err != nil || res2.Magnet != res1.Magnet || detailCalls.Load() != 1 {
		t.Fatalf("second call should hit RAM cache: res=%+v err=%v calls=%d", res2, err, detailCalls.Load())
	}

	// Brand-new NativeClient simulating process restart hits persistent cache with 0 upstream calls.
	nc2 := NewNative(5 * time.Second)
	nc2.SetUpstreamForTest([]string{host}, port)
	nc2.SetMagnetCache(loadFn, saveFn)
	res3, err := nc2.MagnetByID(ctx, "4jo8pylg76", 5*time.Second)
	if err != nil || res3.Magnet != res1.Magnet || detailCalls.Load() != 1 {
		t.Fatalf("restarted client should hit persistent cache: res=%+v err=%v calls=%d", res3, err, detailCalls.Load())
	}
}

func TestNativeClientMagnetToastQuotaCircuitBreakerNoSecondHostRetry(t *testing.T) {
	iv := []byte("abcdef0123456789")
	var host1Calls atomic.Int32
	var host2Calls atomic.Int32
	var returnMagnet atomic.Bool

	srv1 := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host1Calls.Add(1)
		var payload map[string]any
		if returnMagnet.Load() {
			payload = map[string]any{
				"fileName": "NextDay.mkv",
				"magnet":   "magnet:?xt=urn:btih:fedcba9876543210fedcba9876543210fedcba98",
				"fileSize": "5GB",
			}
		} else {
			payload = map[string]any{
				"type":    "toast",
				"message": "今天查阅已超上限，请明天再访问。",
			}
		}
		raw, _ := json.Marshal(payload)
		enc := encryptAES256CBCForTest(t, []byte(nativeAESKey), iv, raw)
		w.Header().Set("encrypted", "1")
		_, _ = w.Write(enc)
	}))
	defer srv1.Close()

	// Note: callHost shares one port across hosts, so we verify no second host retry by passing two hosts
	// where host #2 points to a distinct loopback IP or same host twice (2nd request would bump host1Calls to 2).
	u1, _ := url.Parse(srv1.URL)
	host1, portStr1, _ := net.SplitHostPort(u1.Host)
	port1, _ := strconv.Atoi(portStr1)

	shanghai := time.FixedZone("CST", 8*3600)
	curNow := time.Date(2026, 12, 31, 14, 30, 0, 0, shanghai)
	var clockMu sync.Mutex

	nc := NewNative(5 * time.Second)
	nc.SetUpstreamForTest([]string{host1, "127.0.0.2"}, port1)
	nc.SetClockForTest(func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return curNow
	})
	// Pre-seed one cached magnet to verify cached lookups still succeed while circuit breaker is active.
	nc.CacheMagnet(context.Background(), "cached-id", MagnetResult{
		MagnetID: "cached-id",
		Name:     "Cached.mkv",
		Magnet:   "magnet:?xt=urn:btih:1111111111111111111111111111111111111111",
	})
	// Also test passing same host twice to verify callAnyHost stops after 1st host on toast.
	nc.SetUpstreamForTest([]string{host1, host1}, port1)

	ctx := context.Background()
	_, err := nc.MagnetByID(ctx, "4jo8pylg76", 5*time.Second)
	if err == nil {
		t.Fatal("expected quota toast error, got nil")
	}
	if !errors.Is(err, ErrDailyQuotaExceeded) {
		t.Fatalf("expected ErrDailyQuotaExceeded, got %v", err)
	}
	var toastErr *UpstreamToastError
	if !errors.As(err, &toastErr) || !toastErr.QuotaExceeded {
		t.Fatalf("expected UpstreamToastError(QuotaExceeded=true), got %T %v", err, err)
	}
	if !strings.Contains(err.Error(), "好好看：今天查阅已超上限，请明天再访问。") {
		t.Fatalf("unexpected error message: %q", err.Error())
	}
	if host1Calls.Load() != 1 || host2Calls.Load() != 0 {
		t.Fatalf("toast must NOT retry second host: host1Calls=%d host2Calls=%d", host1Calls.Load(), host2Calls.Load())
	}

	// Subsequent uncached request before next Shanghai midnight must short-circuit with 0 upstream calls.
	_, err2 := nc.MagnetByID(ctx, "another-id", 5*time.Second)
	if !errors.Is(err2, ErrDailyQuotaExceeded) || !strings.Contains(err2.Error(), "今天查阅已超上限") {
		t.Fatalf("expected circuit-broken quota error, got %v", err2)
	}
	if host1Calls.Load() != 1 {
		t.Fatalf("circuit breaker must make 0 upstream calls, got total=%d", host1Calls.Load())
	}

	// Cached lookup still works even during quota block (0 upstream calls).
	cached, err := nc.MagnetByID(ctx, "cached-id", 5*time.Second)
	if err != nil || cached.Magnet == "" || host1Calls.Load() != 1 {
		t.Fatalf("cached magnet should succeed during quota block: res=%+v err=%v calls=%d", cached, err, host1Calls.Load())
	}

	// Advance clock past Asia/Shanghai midnight -> circuit breaker lifts.
	clockMu.Lock()
	curNow = time.Date(2027, 1, 1, 0, 0, 1, 0, shanghai)
	clockMu.Unlock()
	returnMagnet.Store(true)

	nextDay, err := nc.MagnetByID(ctx, "another-id", 5*time.Second)
	if err != nil || nextDay.Magnet == "" || host1Calls.Load() != 2 {
		t.Fatalf("expected next-day request to succeed after midnight: res=%+v err=%v calls=%d", nextDay, err, host1Calls.Load())
	}
}

func TestNativeClientNonQuotaToastDoesNotTriggerCircuitBreaker(t *testing.T) {
	iv := []byte("1234567890abcdef")
	var calls atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		payload := map[string]any{
			"type":    "toast",
			"message": "该资源暂不可查阅",
		}
		raw, _ := json.Marshal(payload)
		enc := encryptAES256CBCForTest(t, []byte(nativeAESKey), iv, raw)
		w.Header().Set("encrypted", "1")
		_, _ = w.Write(enc)
	}))
	defer srv.Close()

	u, _ := url.Parse(srv.URL)
	host, portStr, _ := net.SplitHostPort(u.Host)
	port, _ := strconv.Atoi(portStr)

	nc := NewNative(5 * time.Second)
	nc.SetUpstreamForTest([]string{host, host}, port)

	_, err := nc.MagnetByID(context.Background(), "m-nonquota", 5*time.Second)
	if err == nil {
		t.Fatal("expected non-quota toast error")
	}
	if errors.Is(err, ErrDailyQuotaExceeded) {
		t.Fatalf("non-quota toast must not match ErrDailyQuotaExceeded: %v", err)
	}
	var toastErr *UpstreamToastError
	if !errors.As(err, &toastErr) || toastErr.QuotaExceeded || toastErr.Message != "好好看：该资源暂不可查阅" {
		t.Fatalf("unexpected toast error: %+v", toastErr)
	}
	if calls.Load() != 1 {
		t.Fatalf("non-quota toast must not retry second host, calls=%d", calls.Load())
	}

	// Next request should still reach upstream (no circuit breaker).
	_, _ = nc.MagnetByID(context.Background(), "m-nonquota-2", 5*time.Second)
	if calls.Load() != 2 {
		t.Fatalf("non-quota toast must not trigger circuit breaker, calls=%d", calls.Load())
	}
}

func TestTransientRateLimitAndSidecarTransportErrorsDoNotTriggerDailyQuota(t *testing.T) {
	iv := []byte("1234567890abcdef")
	var calls atomic.Int32
	var curMsg atomic.Value
	curMsg.Store("操作次数过多，请稍后再试")

	nativeSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		payload := map[string]any{
			"type":    "toast",
			"message": curMsg.Load().(string),
		}
		raw, _ := json.Marshal(payload)
		enc := encryptAES256CBCForTest(t, []byte(nativeAESKey), iv, raw)
		w.Header().Set("encrypted", "1")
		_, _ = w.Write(enc)
	}))
	defer nativeSrv.Close()

	u, _ := url.Parse(nativeSrv.URL)
	host, portStr, _ := net.SplitHostPort(u.Host)
	port, _ := strconv.Atoi(portStr)

	nc := NewNative(5 * time.Second)
	nc.SetUpstreamForTest([]string{host}, port)

	ctx := context.Background()
	for i, transientMsg := range []string{"操作次数过多，请稍后再试", "rate limit exceeded"} {
		curMsg.Store(transientMsg)
		_, err := nc.MagnetByID(ctx, "transient-"+strconv.Itoa(i), 5*time.Second)
		if err == nil {
			t.Fatalf("msg %q: expected error", transientMsg)
		}
		if errors.Is(err, ErrDailyQuotaExceeded) {
			t.Fatalf("transient message %q must NOT match ErrDailyQuotaExceeded: %v", transientMsg, err)
		}
		var toastErr *UpstreamToastError
		if !errors.As(err, &toastErr) || toastErr.QuotaExceeded {
			t.Fatalf("transient message %q must have QuotaExceeded=false: %+v", transientMsg, toastErr)
		}
		if nc.CheckQuotaBlocked() != nil {
			t.Fatalf("transient message %q must NOT activate midnight circuit breaker", transientMsg)
		}
	}
	if calls.Load() != 2 {
		t.Fatalf("expected both transient requests to reach upstream (no circuit break), calls=%d", calls.Load())
	}

	// Sidecar HTTP 429, connection errors, and transient JSON error must NOT upgrade to ErrDailyQuotaExceeded.
	var sidecarMode atomic.Int32 // 0=429, 1=200 transient error, 2=200 daily quota toast
	sidecarSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch sidecarMode.Load() {
		case 0:
			http.Error(w, "rate limit / daily limit temporary 429", http.StatusTooManyRequests)
		case 1:
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"error":"操作次数过多，请稍后再试"}`))
		case 2:
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"type":"toast","message":"今天查阅已超上限，请明天再访问。"}`))
		}
	}))
	defer sidecarSrv.Close()

	sidecarClient := NewWithHTTPClient(sidecarSrv.URL, "", 5*time.Second, sidecarSrv.Client())
	sidecarMode.Store(0)
	if _, err := sidecarClient.MagnetByID(ctx, "m1"); err == nil || errors.Is(err, ErrDailyQuotaExceeded) {
		t.Fatalf("HTTP 429 must not upgrade to ErrDailyQuotaExceeded, got %v", err)
	}
	sidecarMode.Store(1)
	if _, err := sidecarClient.MagnetByID(ctx, "m2"); err == nil || errors.Is(err, ErrDailyQuotaExceeded) {
		t.Fatalf("transient sidecar JSON error must not upgrade to ErrDailyQuotaExceeded, got %v", err)
	}
	sidecarMode.Store(2)
	if _, err := sidecarClient.MagnetByID(ctx, "m3"); !errors.Is(err, ErrDailyQuotaExceeded) {
		t.Fatalf("explicit daily quota toast must return ErrDailyQuotaExceeded, got %v", err)
	}

	// Connection/transport failure whose error string contains "limit" must NOT upgrade to ErrDailyQuotaExceeded.
	unreachableClient := NewWithHTTPClient("http://127.0.0.1:1", "", time.Second, &http.Client{
		Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return nil, errors.New("dial tcp: connection daily limit / context deadline exceeded")
		}),
	})
	if _, err := unreachableClient.MagnetByID(ctx, "m4"); err == nil || errors.Is(err, ErrDailyQuotaExceeded) || !strings.Contains(err.Error(), "hhkan sidecar unreachable:") {
		t.Fatalf("transport error must stay transport error without ErrDailyQuotaExceeded, got %v", err)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestNativeClientConcurrentClockAndUpstreamAccess(t *testing.T) {
	iv := []byte("0123456789abcdef")
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		payload := map[string]any{
			"fileName": "Race.mkv",
			"magnet":   "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567",
			"fileSize": "1 GB",
		}
		raw, _ := json.Marshal(payload)
		enc := encryptAES256CBCForTest(t, []byte(nativeAESKey), iv, raw)
		w.Header().Set("encrypted", "1")
		_, _ = w.Write(enc)
	}))
	defer srv.Close()

	u, _ := url.Parse(srv.URL)
	host, portStr, _ := net.SplitHostPort(u.Host)
	port, _ := strconv.Atoi(portStr)

	nc := NewNative(2 * time.Second)
	nc.SetUpstreamForTest([]string{host}, port)

	ctx := context.Background()
	var wg sync.WaitGroup
	for g := 0; g < 6; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 15; i++ {
				switch id % 3 {
				case 0:
					nc.SetClockForTest(func() time.Time { return time.Now() })
					nc.SetUpstreamForTest([]string{host}, port)
				case 1:
					_ = nc.CheckQuotaBlocked()
					_, _ = nc.Health(ctx)
				case 2:
					_, _ = nc.MagnetByID(ctx, "race-mid", 2*time.Second)
				}
			}
		}(g)
	}
	wg.Wait()
}
