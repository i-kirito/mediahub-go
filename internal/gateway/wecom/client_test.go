package wecom

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestWeComAccessTokenCacheRefreshAndAppMessage(t *testing.T) {
	var tokenCalls atomic.Int32
	var sendCalls atomic.Int32
	var lastMsg map[string]any
	var mu sync.Mutex

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/cgi-bin/gettoken":
			n := tokenCalls.Add(1)
			_, _ = fmt.Fprintf(w, `{"errcode":0,"errmsg":"ok","access_token":"tok-%d","expires_in":600}`, n)
		case "/cgi-bin/message/send":
			n := sendCalls.Add(1)
			tok := r.URL.Query().Get("access_token")
			// Simulate token invalidation on call #2 to verify auto-refresh & retry.
			if n == 2 && tok == "tok-1" {
				_, _ = w.Write([]byte(`{"errcode":42001,"errmsg":"access_token expired"}`))
				return
			}
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			lastMsg = body
			mu.Unlock()
			_, _ = w.Write([]byte(`{"errcode":0,"errmsg":"ok"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	var nowMu sync.Mutex
	curTime := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	nowFn := func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return curTime
	}

	client, err := NewClientWithConfig(Config{
		CorpID:     "ww_corp_123",
		Secret:     "super_secret_corp_key",
		AgentID:    "1000002",
		BaseURL:    srv.URL,
		HTTPClient: srv.Client(),
		NowFunc:    nowFn,
	})
	if err != nil {
		t.Fatalf("NewClientWithConfig: %v", err)
	}

	// Concurrent token fetches should hit gettoken only once under mutex.
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			tok, err := client.GetAccessToken(context.Background())
			if err != nil || tok != "tok-1" {
				t.Errorf("expected tok-1, got tok=%q err=%v", tok, err)
			}
		}()
	}
	wg.Wait()
	if tokenCalls.Load() != 1 {
		t.Fatalf("expected exactly 1 gettoken call with cache, got %d", tokenCalls.Load())
	}

	// 1st SendAppMessage succeeds using cached tok-1.
	if err := client.SendAppMessage(context.Background(), AppMessageRequest{
		MsgType: "text",
		Content: "Hello WeCom",
	}); err != nil {
		t.Fatalf("SendAppMessage 1: %v", err)
	}
	if tokenCalls.Load() != 1 {
		t.Fatalf("expected cached token reused, got %d gettoken calls", tokenCalls.Load())
	}

	// 2nd SendAppMessage hits 42001 -> invalidates cache -> fetches tok-2 -> retries and succeeds!
	if err := client.SendAppMessage(context.Background(), AppMessageRequest{
		MsgType: "news",
		Articles: []NewsArticle{
			{Title: "Dune Part Two", Description: "Added to Movies", PicURL: "https://img/dune.jpg"},
		},
	}); err != nil {
		t.Fatalf("SendAppMessage 2 (retry on 42001): %v", err)
	}
	if tokenCalls.Load() != 2 {
		t.Fatalf("expected token refresh on 42001, got %d gettoken calls", tokenCalls.Load())
	}

	// Advance clock past early-refresh window (600s - 120s margin = 480s) -> triggers proactive refresh.
	nowMu.Lock()
	curTime = curTime.Add(500 * time.Second)
	nowMu.Unlock()

	tok3, err := client.GetAccessToken(context.Background())
	if err != nil || tok3 != "tok-3" {
		t.Fatalf("expected proactive refresh to tok-3, got tok=%q err=%v", tok3, err)
	}

	mu.Lock()
	gotType := lastMsg["msgtype"]
	mu.Unlock()
	if gotType != "news" {
		t.Fatalf("expected last msgtype=news, got %v", gotType)
	}
}

func TestWeComWebhookAndProxyAndErrorRedaction(t *testing.T) {
	const webhookKey = "secret-webhook-key-99999"
	const corpSecret = "secret-corp-pass-88888"

	var gotWebhookBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&gotWebhookBody)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"errcode":0,"errmsg":"ok"}`))
	}))
	defer srv.Close()

	client, err := NewClientWithConfig(Config{
		WebhookURL: srv.URL + "/cgi-bin/webhook/send?key=" + webhookKey,
		HTTPClient: srv.Client(),
	})
	if err != nil {
		t.Fatalf("NewClientWithConfig: %v", err)
	}
	if err := client.SendWebhook(context.Background(), WebhookMessageRequest{
		MsgType: "markdown",
		Content: "**MediaHub** test",
	}); err != nil {
		t.Fatalf("SendWebhook: %v", err)
	}
	if gotWebhookBody["msgtype"] != "markdown" {
		t.Fatalf("expected markdown payload, got %v", gotWebhookBody)
	}

	// Error redaction check against closed server (URLs include corpsecret and webhook key).
	closed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	closedURL := closed.URL
	closed.Close()

	redactedClient, err := NewClientWithConfig(Config{
		CorpID:     "ww_corp",
		Secret:     corpSecret,
		AgentID:    "100001",
		WebhookURL: closedURL + "/cgi-bin/webhook/send?key=" + webhookKey,
		BaseURL:    closedURL,
		Timeout:    2 * time.Second,
	})
	if err != nil {
		t.Fatalf("NewClientWithConfig: %v", err)
	}

	if _, err := redactedClient.GetAccessToken(context.Background()); err == nil {
		t.Fatalf("expected error on closed gettoken server")
	} else if strings.Contains(err.Error(), corpSecret) {
		t.Fatalf("gettoken error MUST NOT leak corpsecret: %s", err.Error())
	}

	if err := redactedClient.SendWebhook(context.Background(), WebhookMessageRequest{Content: "hi"}); err == nil {
		t.Fatalf("expected error on closed webhook server")
	} else if strings.Contains(err.Error(), webhookKey) {
		t.Fatalf("webhook error MUST NOT leak webhook key: %s", err.Error())
	}

	// Proxy routing test (wecom_proxy_url).
	proxyHit := false
	proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxyHit = true
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"errcode":0,"errmsg":"ok"}`))
	}))
	defer proxySrv.Close()

	proxiedClient, err := NewClientWithConfig(Config{
		WebhookURL: "http://qyapi.invalid/cgi-bin/webhook/send?key=" + webhookKey,
		ProxyURL:   proxySrv.URL,
		Timeout:    3 * time.Second,
	})
	if err != nil {
		t.Fatalf("NewClientWithConfig with proxy: %v", err)
	}
	if err := proxiedClient.SendText(context.Background(), "hello via proxy"); err != nil {
		t.Fatalf("SendText via proxy: %v", err)
	}
	if !proxyHit {
		t.Fatalf("expected WeCom request to route through wecom_proxy_url")
	}
}
