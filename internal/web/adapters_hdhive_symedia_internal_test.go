package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"mediahub-go/internal/domain/plugins"
)

const symediaTestPassword = "fixture-p+ass&word="
const symediaTestToken = "fixture-login-jwt"

func TestSymediaInternalTokenCacheAndRefresh(t *testing.T) {
	ctx := context.Background()
	var logins, historyCalls, rejectedThrough atomic.Int32
	var rejectAll atomic.Bool
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case symediaLoginPath:
			number := logins.Add(1)
			if err := r.ParseForm(); err != nil || r.Method != http.MethodPost ||
				r.Header.Get("Content-Type") != "application/x-www-form-urlencoded" ||
				r.Header.Get("Accept") != "application/json" || r.Header.Get("X-API-Key") != "" ||
				!strings.HasPrefix(r.PostForm.Get("username"), "fixture-user") ||
				!strings.HasPrefix(r.PostForm.Get("password"), symediaTestPassword) {
				t.Error("invalid login form or headers")
			}
			fmt.Fprintf(w, `{"access_token":"jwt-%d","username":"fixture-user"}`, number)
		case symediaHistoryPath:
			historyCalls.Add(1)
			want := fmt.Sprintf("Bearer jwt-%d", logins.Load())
			if r.Header.Get("Authorization") != want || r.Header.Get("X-API-Key") != "" {
				t.Error("incorrect internal authorization headers")
			}
			if rejectAll.Load() || logins.Load() <= rejectedThrough.Load() {
				http.Error(w, "expired", http.StatusUnauthorized)
				return
			}
			fmt.Fprint(w, `[]`)
		default:
			t.Error("unexpected upstream request")
			w.WriteHeader(http.StatusNotFound)
		}
	})
	server := httptest.NewServer(handler)
	defer server.Close()
	cfg := SymediaHDHiveConfig{BaseURL: server.URL, Username: "fixture-user+@example.com", Password: symediaTestPassword}
	adapter := NewSymediaHDHiveAdapter(func(context.Context) SymediaHDHiveConfig { return cfg })
	read := func() {
		items, err := adapter.CheckinHistory(ctx)
		if err != nil || items == nil || len(items) != 0 {
			t.Errorf("expected a successful empty history, got %v, %v", items, err)
		}
	}
	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			read()
		}()
	}
	wg.Wait()
	if logins.Load() != 1 || historyCalls.Load() != 10 {
		t.Fatalf("concurrent reads: logins=%d history=%d", logins.Load(), historyCalls.Load())
	}

	rejectedThrough.Store(logins.Load())
	read()
	read()
	if logins.Load() != 2 || historyCalls.Load() != 13 {
		t.Fatalf("refresh and reuse: logins=%d history=%d", logins.Load(), historyCalls.Load())
	}

	rejectAll.Store(true)
	if _, err := adapter.CheckinHistory(ctx); !errors.Is(err, errSymediaLogin) {
		t.Fatalf("persistent 401: %v", err)
	}
	if logins.Load() != 3 || historyCalls.Load() != 15 {
		t.Fatalf("persistent 401: logins=%d history=%d", logins.Load(), historyCalls.Load())
	}
	rejectAll.Store(false)
	read() // The last 401 must have evicted the refreshed token too.
	second := httptest.NewServer(handler)
	defer second.Close()
	for _, update := range []func(){
		func() { cfg.Password += "rotated" },
		func() { cfg.Username += "-rotated" },
		func() { cfg.BaseURL = second.URL },
		func() { adapter.InvalidateSymediaLogin() },
	} {
		before := logins.Load()
		update()
		read()
		if logins.Load() != before+1 {
			t.Fatalf("credential change failed to invalidate the JWT: logins=%d, was %d", logins.Load(), before)
		}
	}

	password := cfg.Password
	cfg.Password = ""
	if items, err := adapter.CheckinHistory(ctx); items != nil || err != nil {
		t.Fatalf("partial credentials should leave local history active: %v, %v", items, err)
	}
	cfg.Password = password
	read()
	if logins.Load() != 9 {
		t.Fatalf("restoring credentials reused an invalidated JWT: %d logins", logins.Load())
	}
}

func TestSymediaInternalHistoryShanghaiStats(t *testing.T) {
	now := time.Date(2026, 12, 17, 16, 15, 0, 0, time.UTC) // 00:15 on Dec 18 in Shanghai.
	const records = `[
		{"id":1,"time":"2026-12-17T15:59:59Z","success":true,"account_id":"30313"},
		{"id":"2","time":"2026-12-17T16:00:00Z","success":true,"account_id":"30313","account_name":"Main","source":"auto","status":"success","message":"签到成功，获得 8 积分","is_gambler":true},
		{"id":3,"time":"2026-12-18T00:14:09+08:00","success":true,"account_id":"30313"},
		{"id":4,"time":"2026-12-18T00:14:10+08:00","success":false,"account_id":"30313"},
		{"id":5,"time":"2026-12-16T20:00:00+08:00","success":true,"account_id":"other"},
		{"id":6,"time":"2026-12-17T00:00:00+08:00","status":"success","success":false,"account_id":"failed"}
	]`
	for _, body := range []string{records, `{"data":` + records + `}`, `{"history":` + records + `}`, `{"data":{"history":` + records + `}}`} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == symediaLoginPath {
				fmt.Fprintf(w, `{"access_token":%q}`, symediaTestToken)
				return
			}
			fmt.Fprint(w, body)
		}))
		t.Cleanup(server.Close)
		adapter := NewSymediaHDHiveAdapter(func(context.Context) SymediaHDHiveConfig {
			return SymediaHDHiveConfig{BaseURL: server.URL, Username: "fixture", Password: symediaTestPassword}
		})
		ctx := context.Background()
		history, err := adapter.readCheckinHistory(ctx, adapter.load(ctx))
		if err != nil || len(history) != 6 || history[0].record.ID != 4 {
			t.Fatalf("expected six Symedia entries, latest first: %v, %v", history, err)
		}
		conflict := history[4]
		if conflict.record.ID != 6 || conflict.record.Status != "success" || !conflict.success {
			t.Fatalf("status/success conflict was not normalized: %+v", conflict)
		}
		record := history[2].record
		if record.ID != 2 || record.CheckinDate != "2026-12-18" || record.AccountName != "Main" ||
			record.PointsEarned != 8 || record.PointsDelta != 8 || record.Mode != "gambler" || record.TriggerType != "auto" || record.Source != "auto" {
			t.Fatalf("incorrect Symedia record: %+v", record)
		}
		for _, tc := range []struct {
			id    string
			today bool
			days  int
		}{
			{"30313", true, 2},
			{"other", false, 1},
			{"failed", false, 1},
			{"", true, 3},
		} {
			info := map[string]any{"id": tc.id}
			symediaApplyCheckinStats(info, history, now)
			if info["checked_in_today"] != tc.today || info["signin_days_total"] != tc.days {
				t.Fatalf("Shanghai history for account %q: %+v", tc.id, info)
			}
		}
		info := map[string]any{"id": "30313", "signin_days_total": 0}
		symediaApplyCheckinStats(info, history, now)
		if info["signin_days_total"] != 0 {
			t.Fatalf("explicit signin_days_total overwritten: %+v", info)
		}
		info = map[string]any{"id": "main"}
		history[2].record.AccountID = ""
		symediaApplyCheckinStats(info, history, now)
		if info["checked_in_today"] != true || info["signin_days_total"] != 1 {
			t.Fatalf("aggregate history did not count for main account: %+v", info)
		}
	}
}

func TestSymediaCheckinStatusNormalization(t *testing.T) {
	for _, tc := range []struct {
		name    string
		row     map[string]any
		status  string
		success bool
	}{
		{"success status wins over false flag", map[string]any{"status": "success", "success": false}, "success", true},
		{"failed status wins over true flag", map[string]any{"status": "failed", "success": true}, "failed", false},
		{"already counts as success", map[string]any{"status": "already", "success": false}, "already", true},
		{"status casing is normalized", map[string]any{"status": "SUCCESS"}, "success", true},
		{"missing status uses flag", map[string]any{"success": true}, "success", true},
		{"missing fields default to failed", map[string]any{}, "failed", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status, success := symediaCheckinStatus(tc.row)
			if status != tc.status || success != tc.success {
				t.Fatalf("got status=%q success=%v, want status=%q success=%v", status, success, tc.status, tc.success)
			}
		})
	}
}

func TestSymediaInternalRedirectsDoNotForwardCredentials(t *testing.T) {
	var received atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		received.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer target.Close()
	redirectURL := strings.Replace(target.URL, "127.0.0.1", "localhost", 1)
	for _, path := range []string{symediaLoginPath, symediaCheckinPath} {
		t.Run(path, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == path {
					http.Redirect(w, r, redirectURL, http.StatusTemporaryRedirect)
					return
				}
				fmt.Fprintf(w, `{"access_token":%q}`, symediaTestToken)
			}))
			defer server.Close()
			adapter := NewSymediaHDHiveAdapter(func(context.Context) SymediaHDHiveConfig {
				return SymediaHDHiveConfig{BaseURL: server.URL, Username: "fixture", Password: symediaTestPassword}
			})
			if _, err := adapter.Checkin(context.Background(), "", "normal"); err == nil {
				t.Fatal("expected redirected request to fail")
			} else if strings.Contains(err.Error(), symediaTestToken) || strings.Contains(err.Error(), symediaTestPassword) {
				t.Fatal("redirect error leaked credentials")
			}
			if received.Load() != 0 {
				t.Fatal("redirect destination received a credential-bearing request")
			}
		})
	}
}

func TestSymediaInternalDashboardAndCheckinRoutes(t *testing.T) {
	var logins, historyCalls, defaultCheckins, explicitCheckins atomic.Int32
	var rejectLogin, rejectHistory, topLevelStatus atomic.Bool
	today := time.Now().In(symediaShanghai).Format(time.RFC3339)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/open/system/health":
			if r.Header.Get("X-API-Key") != "fixture-open-token" || r.Header.Get("Authorization") != "" {
				t.Error("Open API credential mismatch")
			}
			fmt.Fprint(w, `{"data":{"hdhive":{"authorized":true,"userid":"legacy"}}}`)
		case symediaLoginPath:
			logins.Add(1)
			if rejectLogin.Load() {
				http.Error(w, symediaTestPassword+" "+symediaTestToken, http.StatusUnauthorized)
				return
			}
			fmt.Fprintf(w, `{"access_token":%q}`, symediaTestToken)
		default:
			if r.Header.Get("Authorization") != "Bearer "+symediaTestToken {
				t.Error("missing Symedia JWT")
			}
			switch r.URL.Path {
			case symediaStatusPath:
				data := `{"resource_account_id":"30313","local_userid":"ignored","accounts":[{"id":"other","username":"Other"},{"id":"30313","userid":"3388","username":"hive@example.com","display_name":"Main Hive","refresh_expires_at":"2026-12-31T05:52:39Z"}]}`
				if topLevelStatus.Load() {
					fmt.Fprint(w, strings.TrimSuffix(strings.Replace(data, `"resource_account_id":"30313",`, "", 1), "}")+`,"signin_days_total":42}`)
				} else {
					fmt.Fprintf(w, `{"data":%s}`, data)
				}
			case symediaHistoryPath:
				historyCalls.Add(1)
				if rejectHistory.Load() {
					http.Error(w, "history offline", http.StatusServiceUnavailable)
					return
				}
				fmt.Fprintf(w, `{"data":[{"id":21,"account_id":"3388","account_name":"Main Hive","time":%q,"success":true,"message":"签到成功，获得 8 积分","source":"manual"}]}`, today)
			case symediaCheckinPath, symediaCheckinPath + "/30313", symediaCheckinPath + "/denied":
				if r.Method != http.MethodPost || r.URL.RawQuery != "" || r.ContentLength != 0 {
					t.Error("unexpected checkin request")
				}
				switch r.URL.Path {
				case symediaCheckinPath:
					defaultCheckins.Add(1)
				case symediaCheckinPath + "/30313":
					explicitCheckins.Add(1)
				default:
					fmt.Fprintf(w, `{"success":false,"message":"签到失败 %s %s"}`, symediaTestPassword, symediaTestToken)
					return
				}
				fmt.Fprint(w, `{"success":true,"message":"签到成功，获得 8 积分"}`)
			default:
				http.Error(w, "unexpected request", http.StatusNotFound)
			}
		}
	}))
	defer server.Close()

	ctx := context.Background()
	service := plugins.NewService(plugins.WithSecretKey([]byte("fixture-plugin-master-key")), plugins.WithDryRun(false))
	adapter := NewSymediaHDHiveAdapter(func(ctx context.Context) SymediaHDHiveConfig {
		url, key, user, pass, timeout := service.HDHiveSymediaSettings(ctx)
		return SymediaHDHiveConfig{BaseURL: url, APIKey: key, Username: user, Password: pass, Timeout: time.Duration(timeout) * time.Second}
	})
	service.SetHDHiveSymediaClient(adapter)
	save := func(settings map[string]any) {
		t.Helper()
		if _, err := service.SavePluginConfig(ctx, "hdhive", settings, "fixture"); err != nil {
			t.Fatal(err)
		}
	}
	save(map[string]any{"account_source": "symedia", "symedia_base_url": server.URL, "symedia_api_key": "fixture-open-token",
		"symedia_username": "fixture-user", "symedia_password": symediaTestPassword, "dry_run": false})
	if !service.HDHiveAuthorized(ctx) || logins.Load() != 0 {
		t.Fatal("authorization probe did not stay on the Symedia Open API")
	}
	router := service.Routes()
	request := func(method, path, data string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, "/api/plugins/hdhive/"+path, strings.NewReader(data))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if strings.Contains(rec.Body.String(), symediaTestPassword) || strings.Contains(rec.Body.String(), symediaTestToken) {
			t.Fatal("HTTP response exposed a credential")
		}
		return rec
	}
	dashboard := request(http.MethodGet, "dashboard", "")
	var response struct {
		Account  map[string]any                `json:"cms_account"`
		Checkins []plugins.HDHiveCheckinRecord `json:"checkins"`
	}
	if err := json.Unmarshal(dashboard.Body.Bytes(), &response); err != nil || dashboard.Code != http.StatusOK {
		t.Fatalf("dashboard: status=%d decode=%v", dashboard.Code, err)
	}
	account := response.Account
	if account["authorized"] != true || account["id"] != "30313" || account["userid"] != "3388" ||
		account["username"] != "hive@example.com" || account["nickname"] != "Main Hive" || account["display_name"] != "Main Hive" ||
		account["refresh_expires_at"] != "2026-12-31T05:52:39Z" || account["checked_in_today"] != true ||
		account["signin_days_total"] != float64(1) || account["symedia_checkin_available"] != true {
		t.Fatalf("incomplete internal account snapshot: %+v", account)
	}
	for _, field := range []string{"points", "weekly_free_quota", "is_vip"} {
		if _, exists := account[field]; exists {
			t.Fatalf("missing upstream data was invented for %q", field)
		}
	}
	if len(response.Checkins) != 1 || response.Checkins[0].ID != 21 || historyCalls.Load() != 1 || logins.Load() != 1 {
		t.Fatalf("dashboard did not reuse the account history: checkins=%+v requests=%d logins=%d", response.Checkins, historyCalls.Load(), logins.Load())
	}
	topLevelStatus.Store(true)
	if info, err := adapter.AccountInfo(ctx); err != nil || info["id"] != "other" || info["checked_in_today"] != false ||
		symediaFirstInt(info, "signin_days_total") != 42 {
		t.Fatalf("top-level status fallback or explicit day count lost: %+v, %v", info, err)
	}
	topLevelStatus.Store(false)

	list := request(http.MethodGet, "checkins?limit=1", "")
	if list.Code != http.StatusOK || !strings.Contains(list.Body.String(), `"account_name":"Main Hive"`) {
		t.Fatalf("public checkin list route: %d %s", list.Code, list.Body.String())
	}
	manual := request(http.MethodPost, "checkin", `{"account_id":"30313"}`)
	if manual.Code != http.StatusOK || !strings.Contains(manual.Body.String(), `"points_earned":8`) || explicitCheckins.Load() != 1 {
		t.Fatalf("explicit checkin: %d %s", manual.Code, manual.Body.String())
	}
	dryRun := request(http.MethodPost, "checkin", `{"account_id":"30313","dry_run":true}`)
	if dryRun.Code != http.StatusOK || explicitCheckins.Load() != 1 {
		t.Fatal("dry_run allowed an upstream checkin")
	}
	auto := request(http.MethodPost, "auto-checkin", "")
	if auto.Code != http.StatusOK || defaultCheckins.Load() != 1 {
		t.Fatalf("managed automatic checkin: %d %s", auto.Code, auto.Body.String())
	}
	if _, err := adapter.Checkin(ctx, "", ""); err != nil || defaultCheckins.Load() != 2 {
		t.Fatalf("empty account did not use the default endpoint: %v", err)
	}
	if _, err := adapter.Checkin(ctx, "denied", ""); err == nil || !strings.Contains(err.Error(), "签到失败") ||
		strings.Contains(err.Error(), symediaTestPassword) || strings.Contains(err.Error(), symediaTestToken) {
		t.Fatal("explicit failure was accepted or leaked credentials")
	}

	rejectHistory.Store(true)
	for _, path := range []string{"dashboard", "checkins"} {
		rec := request(http.MethodGet, path, "")
		if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), `"account_name":"Main Hive"`) ||
			!strings.Contains(rec.Body.String(), "dry_run active: upstream HDHive checkin skipped") {
			t.Fatalf("%s did not fall back to local history: %d %s", path, rec.Code, rec.Body.String())
		}
	}

	rejectLogin.Store(true)
	save(map[string]any{"symedia_password": "rotated-fixture-password"})
	failed := request(http.MethodGet, "dashboard", "")
	if failed.Code != http.StatusOK || !strings.Contains(failed.Body.String(), `"authorized":true`) ||
		!strings.Contains(failed.Body.String(), "Symedia 内部登录未成功") ||
		!strings.Contains(failed.Body.String(), `"userid":"legacy"`) {
		t.Fatalf("failed internal login broke Open API fallback: %d %s", failed.Code, failed.Body.String())
	}
}
