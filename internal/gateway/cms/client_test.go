package cms

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestCMSClientHealthTriggerSyncAndQueryStatus(t *testing.T) {
	const token = "cms-super-secret-token-12345"

	var lastSyncPath string
	mux := http.NewServeMux()
	checkAuth := func(w http.ResponseWriter, r *http.Request) bool {
		if r.Header.Get("Authorization") != "Bearer "+token || r.Header.Get("X-API-Key") != token {
			http.Error(w, "unauthorized token="+token, http.StatusUnauthorized)
			return false
		}
		return true
	}

	mux.HandleFunc("/api/account_115/list", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code":         200,
			"ok":           true,
			"status":       "healthy",
			"version":      "1.9.2",
			"running":      true,
			"state":        "syncing",
			"queue_size":   3,
			"synced_count": 120,
			"last_sync_at": "2026-12-15T04:00:00Z",
		})
	})

	mux.HandleFunc("/api/sync/lift", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		if r.Method != http.MethodGet {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		lastSyncPath = r.URL.Query().Get("path")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code":    200,
			"ok":      true,
			"task_id": "sync-task-42",
			"status":  "queued",
			"message": "sync started",
		})
	})

	srv := httptest.NewServer(mux)
	defer srv.Close()

	client := NewClient(srv.URL+"/", token)
	if client.BaseURL() != srv.URL || !client.Configured() {
		t.Fatalf("unexpected client state: base=%q configured=%v", client.BaseURL(), client.Configured())
	}

	ctx := context.Background()
	h, err := client.Health(ctx)
	if err != nil {
		t.Fatalf("Health failed: %v", err)
	}
	if !h.OK || h.StatusCode != http.StatusOK || h.Version != "1.9.2" {
		t.Fatalf("unexpected health result: %+v", h)
	}

	syncRes, err := client.TriggerSync(ctx, "/media/115/Movies")
	if err != nil {
		t.Fatalf("TriggerSync failed: %v", err)
	}
	if !syncRes.OK || syncRes.TaskID != "sync-task-42" || lastSyncPath != "/media/115/Movies" {
		t.Fatalf("unexpected TriggerSync result=%+v lastSyncPath=%q", syncRes, lastSyncPath)
	}

	st, err := client.QueryStatus(ctx)
	if err != nil {
		t.Fatalf("QueryStatus failed: %v", err)
	}
	if !st.OK || !st.Running || st.State != "syncing" || st.QueueSize != 3 || st.SyncedCount != 120 {
		t.Fatalf("unexpected QueryStatus result: %+v", st)
	}
}

func TestCMSProbeSTRMBracketsEncodingRedirect302AndCDN206(t *testing.T) {
	const token = "cms-secret-probe-token"

	var cdnSawAuth bool
	var cdnRangeHeader string
	cdnSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" || r.Header.Get("X-API-Key") != "" {
			cdnSawAuth = true
		}
		cdnRangeHeader = r.Header.Get("Range")
		if cdnRangeHeader != "bytes=0-1023" {
			w.WriteHeader(http.StatusOK)
			return
		}
		w.Header().Set("Content-Range", "bytes 0-1023/1048576")
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(make([]byte, 1024))
	}))
	defer cdnSrv.Close()

	var receivedRequestURI string
	cmsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		receivedRequestURI = r.RequestURI
		switch {
		case strings.HasPrefix(r.URL.Path, "/d/"):
			w.Header().Set("Location", cdnSrv.URL+"/115cdn/video.mkv")
			w.WriteHeader(http.StatusFound)
		case r.URL.Path == "/not-redirect":
			w.WriteHeader(http.StatusOK)
		case r.URL.Path == "/missing-location":
			w.WriteHeader(http.StatusFound)
		case r.URL.Path == "/bad-cdn":
			w.Header().Set("Location", cdnSrv.URL+"/bad")
			w.WriteHeader(http.StatusFound)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer cmsSrv.Close()

	client, err := NewClientWithOptions(Options{
		BaseURL:    cmsSrv.URL,
		Token:      token,
		HTTPClient: cmsSrv.Client(),
	})
	if err != nil {
		t.Fatalf("NewClientWithOptions: %v", err)
	}

	ctx := context.Background()

	// 1. Raw brackets '[' and ']' in path must be percent-encoded as %5B and %5D; 302 only.
	rawURL := cmsSrv.URL + "/d/影视/[BD-1080P]/Movie [2024].mkv"
	res, err := client.ProbeSTRM(ctx, rawURL)
	if err != nil {
		t.Fatalf("ProbeSTRM failed: %v", err)
	}
	if res.StatusCode != http.StatusFound || res.CDNChecked {
		t.Fatalf("unexpected probe result: %+v", res)
	}
	if !strings.Contains(receivedRequestURI, "%5BBD-1080P%5D") || !strings.Contains(receivedRequestURI, "Movie%20%5B2024%5D.mkv") {
		t.Fatalf("expected encoded brackets in RequestURI, got %q", receivedRequestURI)
	}

	// 2. Already encoded brackets must not be double-encoded.
	encodedInput := cmsSrv.URL + "/d/Movie%20%5B2024%5D.mkv"
	if _, err := client.ProbeSTRM(ctx, encodedInput); err != nil {
		t.Fatalf("ProbeSTRM already-encoded failed: %v", err)
	}
	if strings.Contains(receivedRequestURI, "%255B") || !strings.Contains(receivedRequestURI, "%5B2024%5D") {
		t.Fatalf("unexpected double encoding in RequestURI: %q", receivedRequestURI)
	}

	// 3. Optional 115 CDN Range: bytes=0-1023 -> 206 verification.
	cdnRes, err := client.ProbeSTRM(ctx, rawURL, WithCheckCDN(true))
	if err != nil {
		t.Fatalf("ProbeSTRM WithCheckCDN failed: %v", err)
	}
	if !cdnRes.CDNChecked || !cdnRes.CDNRangeOK || cdnRes.CDNStatusCode != http.StatusPartialContent || cdnRes.BytesRead != 1024 {
		t.Fatalf("unexpected CDN probe result: %+v", cdnRes)
	}
	if cdnSawAuth {
		t.Fatal("CMS token leaked to external 115 CDN request")
	}
	if cdnRangeHeader != "bytes=0-1023" {
		t.Fatalf("expected Range bytes=0-1023, got %q", cdnRangeHeader)
	}

	// 4. Non-302 status must fail with ErrUnexpectedRedirect.
	if _, err := client.ProbeSTRM(ctx, "/not-redirect"); !errors.Is(err, ErrUnexpectedRedirect) {
		t.Fatalf("expected ErrUnexpectedRedirect for 200 response, got %v", err)
	}

	// 5. 302 missing Location header must fail with ErrUnexpectedRedirect.
	if _, err := client.ProbeSTRM(ctx, "/missing-location"); !errors.Is(err, ErrUnexpectedRedirect) {
		t.Fatalf("expected ErrUnexpectedRedirect for missing Location, got %v", err)
	}

	// 6. CDN returning non-206 (e.g. 200 without Range) must fail with ErrCDNProbeFailed.
	if _, err := client.ProbeSTRM(ctx, "/bad-cdn", WithCheckCDN(true), WithCDNRange("bytes=0-511")); !errors.Is(err, ErrCDNProbeFailed) {
		t.Fatalf("expected ErrCDNProbeFailed, got %v", err)
	}
}

func TestCMSErrorRedactsTokenAndHandlesInvalidProxy(t *testing.T) {
	const token = "cms-leak-check-token-987654"

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "bad token="+token+" Authorization: Bearer "+token, http.StatusForbidden)
	}))
	defer srv.Close()

	client := NewClient(srv.URL, token)
	_, err := client.QueryStatus(context.Background())
	if err == nil {
		t.Fatal("expected error for 403 response")
	}
	if strings.Contains(err.Error(), token) {
		t.Fatalf("error leaked CMS token: %q", err.Error())
	}

	if _, err := NewClientWithOptions(Options{
		BaseURL:  srv.URL,
		Token:    token,
		ProxyURL: "://bad-proxy",
	}); !errors.Is(err, ErrInvalidProxyURL) {
		t.Fatalf("expected ErrInvalidProxyURL, got %v", err)
	}

	// Verify encodeSTRMURL preserves IPv6 host brackets while encoding path brackets.
	got, err := encodeSTRMURL("", "http://[::1]:9527/d/[Group]/Film [4K].mkv")
	if err != nil {
		t.Fatalf("encodeSTRMURL ipv6: %v", err)
	}
	if got != "http://[::1]:9527/d/%5BGroup%5D/Film%20%5B4K%5D.mkv" {
		t.Fatalf("unexpected encoded IPv6 URL: %q", got)
	}
}

func TestCMSClientLoginBearerCacheAnd401Relogin(t *testing.T) {
	const (
		user     = "cms-admin"
		pass     = "super-secret-cms-password-999"
		firstTok = "jwt-token-first-111"
		freshTok = "jwt-token-fresh-222"
	)

	var loginCalls int
	var liftMethod string
	var liftPath string
	var sawBasicAuth bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.Header.Get("Authorization"), "Basic ") {
			sawBasicAuth = true
			http.Error(w, "basic auth not accepted", http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/api/auth/login":
			if r.Method != http.MethodPost {
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			var body struct {
				Username string `json:"username"`
				Password string `json:"password"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body.Username != user || body.Password != pass {
				http.Error(w, "bad credentials "+pass, http.StatusUnauthorized)
				return
			}
			loginCalls++
			tok := firstTok
			if loginCalls > 1 {
				tok = freshTok
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 200,
				"data": map[string]any{"token": tok},
			})
		case "/api/account_115/list":
			if r.Header.Get("Authorization") != "Bearer "+firstTok && r.Header.Get("Authorization") != "Bearer "+freshTok {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 200, "data": map[string]any{"items": []any{}}})
		case "/api/sync/lift":
			// Simulate token expiry on firstTok -> force 401 single re-login to freshTok.
			if r.Header.Get("Authorization") != "Bearer "+freshTok {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			liftMethod = r.Method
			liftPath = r.URL.Query().Get("path")
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 200, "msg": "ok"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	client, err := NewClientWithOptions(Options{
		BaseURL:  srv.URL,
		Username: user,
		Password: pass,
	})
	if err != nil {
		t.Fatalf("NewClientWithOptions: %v", err)
	}
	if !client.Configured() {
		t.Fatal("expected Configured()=true with username+password")
	}

	ctx := context.Background()
	h, err := client.Health(ctx)
	if err != nil || !h.OK || h.StatusCode != http.StatusOK {
		t.Fatalf("Health via login+Bearer failed: res=%+v err=%v", h, err)
	}
	if loginCalls != 1 {
		t.Fatalf("expected 1 login call, got %d", loginCalls)
	}

	// Second Health reuses cached Bearer token without re-logging in.
	if _, err := client.Health(ctx); err != nil {
		t.Fatalf("second Health failed: %v", err)
	}
	if loginCalls != 1 {
		t.Fatalf("expected cached token reuse (1 login call), got %d", loginCalls)
	}

	// TriggerSync hits 401 with expired firstTok -> automatically re-logins once and succeeds with GET /api/sync/lift.
	res, err := client.TriggerSync(ctx, "/media/115/Movies")
	if err != nil || !res.OK {
		t.Fatalf("TriggerSync after 401 re-login failed: res=%+v err=%v", res, err)
	}
	if loginCalls != 2 || liftMethod != http.MethodGet || liftPath != "/media/115/Movies" {
		t.Fatalf("unexpected sync state: logins=%d method=%q path=%q", loginCalls, liftMethod, liftPath)
	}
	if sawBasicAuth {
		t.Fatal("CMS client must use POST /api/auth/login -> Bearer, never BasicAuth")
	}
}

func TestCMSHDHiveInfoReturnsAccountData(t *testing.T) {
	const token = "cms-secret-token"
	mux := http.NewServeMux()
	mux.HandleFunc("/api/hdhive/info", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("method = %s, want GET", r.Method)
		}
		if r.Header.Get("Authorization") != "Bearer "+token {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code":    200,
			"message": "success",
			"data": map[string]any{
				"nickname":                    "ikirito",
				"username":                    "user@example.com",
				"points":                      9050,
				"level":                       "forever_vip",
				"weekly_free_quota":           400,
				"weekly_free_quota_remaining": 1393,
				"signin_days_total":           204,
				"checked_in_today":            false,
				"is_forever_vip":              true,
			},
		})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	c, err := NewClientWithOptions(Options{BaseURL: srv.URL, Token: token})
	if err != nil {
		t.Fatalf("client: %v", err)
	}
	info, err := c.HDHiveInfo(context.Background())
	if err != nil {
		t.Fatalf("HDHiveInfo: %v", err)
	}
	if info["nickname"] != "ikirito" || info["points"].(float64) != 9050 || info["is_forever_vip"] != true {
		t.Fatalf("unexpected hdhive info: %#v", info)
	}
}

func TestCMSHDHiveProxyDetectsInsufficientPointsEnvelopesAndLong502Body(t *testing.T) {
	padding := strings.Repeat("x", 320)
	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{"http 200 msg", http.StatusOK, `{"success":false,"msg":"积分不足，请先签到"}`},
		{"http 200 error string", http.StatusOK, `{"success":false,"error":"INSUFFICIENT_POINTS"}`},
		{"http 200 error object", http.StatusOK, `{"success":false,"error":{"code":"INSUFFICIENT_POINTS","message":"余额不足"}}`},
		{"http 200 detail", http.StatusOK, `{"success":false,"detail":"影巢积分不足"}`},
		{"http 200 nested data", http.StatusOK, `{"success":false,"data":{"code":"INSUFFICIENT_POINTS","msg":"no points"}}`},
		{"http 200 numeric code 402", http.StatusOK, `{"success":false,"code":402,"msg":"payment required"}`},
		{"http 200 nested numeric code 402", http.StatusOK, `{"success":false,"data":{"status_code":402}}`},
		{"http 402 empty body", http.StatusPaymentRequired, ``},
		{"http 502 long body keyword after 256 bytes", http.StatusBadGateway, `{"error":"` + padding + `","detail":"upstream INSUFFICIENT_POINTS"}`},
		{"http 502 long body zh after 256 bytes", http.StatusBadGateway, padding + " 影巢积分不足，无法解锁"},
		{"http 502 long json numeric code 402", http.StatusBadGateway, `{"padding":"` + padding + `","code":402}`},
		{"outer success true with nested data.success false and insufficient points", http.StatusOK, `{"success":true,"data":{"success":false,"code":"INSUFFICIENT_POINTS","message":"积分不足"}}`},
		{"outer success true with nested data.code 402", http.StatusOK, `{"success":true,"data":{"code":402,"msg":"payment required"}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/api/hdhive/proxy" {
					http.NotFound(w, r)
					return
				}
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()

			c := NewClient(srv.URL, "cms-test-token")
			_, err := c.HDHiveProxy(context.Background(), "unlock", map[string]any{"slug": "paid-slug"})
			if !errors.Is(err, ErrInsufficientPoints) {
				t.Fatalf("got err=%v want ErrInsufficientPoints", err)
			}
		})
	}

	t.Run("outer success true with nested data.success false fails cleanly", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"success":true,"data":{"success":false,"message":"upstream rejected"}}`))
		}))
		defer srv.Close()
		c := NewClient(srv.URL, "cms-test-token")
		if _, err := c.HDHiveProxy(context.Background(), "unlock", map[string]any{"slug": "x"}); err == nil || errors.Is(err, ErrInsufficientPoints) {
			t.Fatalf("expected non-points failure for nested data.success=false, got err=%v", err)
		}
	})

	t.Run("nested code and msg are redacted and length-bounded", func(t *testing.T) {
		const secretTok = "cms-super-secret-bearer-token-xyz"
		longCode := "CODE_" + secretTok + "_" + strings.Repeat("Z", 180)
		longMsg := "MSG_" + secretTok + "_" + strings.Repeat("M", 400)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"success": false,
				"data": map[string]any{
					"code":    longCode,
					"message": longMsg,
				},
			})
		}))
		defer srv.Close()
		c := NewClient(srv.URL, secretTok)
		_, err := c.HDHiveProxy(context.Background(), "unlock", map[string]any{"slug": "x"})
		if err == nil {
			t.Fatal("expected error")
		}
		if strings.Contains(err.Error(), secretTok) {
			t.Fatalf("error leaked secret token in code/msg: %q", err.Error())
		}
		if len([]rune(err.Error())) > 340 {
			t.Fatalf("error was not length-bounded (%d runes): %q", len([]rune(err.Error())), err.Error())
		}
	})

	t.Run("nested code and msg redact multi-segment cookies and json-quoted credentials", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"success": false,
				"data": map[string]any{
					"code":    `Cookie: a=111; b=222; c=333`,
					"message": `upstream {"token":"tok-json-secret","cookie":"x=444; y=555","api_key":"key-666","password":"pw-777"}`,
				},
			})
		}))
		defer srv.Close()
		c := NewClient(srv.URL, "cms-test-token")
		_, err := c.HDHiveProxy(context.Background(), "unlock", map[string]any{"slug": "x"})
		if err == nil {
			t.Fatal("expected error")
		}
		for _, secret := range []string{"a=111", "b=222", "c=333", "tok-json-secret", "x=444", "y=555", "key-666", "pw-777"} {
			if strings.Contains(err.Error(), secret) {
				t.Fatalf("error leaked secret %q: %q", secret, err.Error())
			}
		}
	})

	t.Run("unrelated title field with insufficient points text does not misclassify", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"success":false,"title":"积分不足","message":"generic upstream error"}`))
		}))
		defer srv.Close()
		c := NewClient(srv.URL, "cms-test-token")
		if _, err := c.HDHiveProxy(context.Background(), "unlock", map[string]any{"slug": "x"}); err == nil || errors.Is(err, ErrInsufficientPoints) {
			t.Fatalf("unrelated title field should not trigger ErrInsufficientPoints: %v", err)
		}
	})
}

func TestCMSLoginFailureDoesNotDeadlockAndRedactsPassword(t *testing.T) {
	const secretPass = "super-secret-cms-password-123"

	t.Run("connection refused returns promptly without authMu deadlock", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
		closedURL := srv.URL
		srv.Close()

		c, err := NewClientWithOptions(Options{
			BaseURL:  closedURL,
			Username: "ikirito",
			Password: secretPass,
			Timeout:  2 * time.Second,
		})
		if err != nil {
			t.Fatalf("NewClientWithOptions: %v", err)
		}

		done := make(chan error, 1)
		go func() {
			_, callErr := c.HDHiveInfo(context.Background())
			done <- callErr
		}()

		select {
		case callErr := <-done:
			if callErr == nil {
				t.Fatal("expected connection error when CMS server is closed")
			}
			if strings.Contains(callErr.Error(), secretPass) {
				t.Fatalf("error leaked CMS password: %q", callErr.Error())
			}
		case <-time.After(3 * time.Second):
			t.Fatal("HDHiveInfo deadlocked on CMS login failure (re-entrant authMu lock)")
		}
	})

	t.Run("HTTP 500 login error returns promptly and redacts password", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte("login failed for password=" + secretPass))
		}))
		defer srv.Close()

		c, err := NewClientWithOptions(Options{
			BaseURL:  srv.URL,
			Username: "ikirito",
			Password: secretPass,
			Timeout:  2 * time.Second,
		})
		if err != nil {
			t.Fatalf("NewClientWithOptions: %v", err)
		}

		done := make(chan error, 1)
		go func() {
			_, callErr := c.HDHiveInfo(context.Background())
			done <- callErr
		}()

		select {
		case callErr := <-done:
			if callErr == nil {
				t.Fatal("expected HTTP 500 login error")
			}
			if strings.Contains(callErr.Error(), secretPass) {
				t.Fatalf("error leaked CMS password: %q", callErr.Error())
			}
		case <-time.After(3 * time.Second):
			t.Fatal("HDHiveInfo deadlocked on CMS HTTP 500 login error")
		}
	})
}
