package quark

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
)

func TestQuarkNewClientAndConfigured(t *testing.T) {
	cEmpty := NewClient("   ")
	if cEmpty.Configured() {
		t.Fatalf("expected empty cookie client Configured()=false")
	}
	if !cEmpty.DryRun() {
		t.Fatalf("expected NewClient to default DryRun()=true")
	}

	c := NewClient("__pus=abc123; __puus=xyz789")
	if !c.Configured() {
		t.Fatalf("expected non-empty cookie client Configured()=true")
	}
	if !c.DryRun() {
		t.Fatalf("expected NewClient to default DryRun()=true")
	}
}

func TestQuarkParseShareURL(t *testing.T) {
	cases := []struct {
		name     string
		raw      string
		wantPwd  string
		wantPass string
		wantErr  bool
	}{
		{
			name:     "standard share url",
			raw:      "https://pan.quark.cn/s/a1b2c3d4e5f6",
			wantPwd:  "a1b2c3d4e5f6",
			wantPass: "",
		},
		{
			name:     "share url with fragment and pwd query",
			raw:      "https://pan.quark.cn/s/zz998877?pwd=4321#/list/share",
			wantPwd:  "zz998877",
			wantPass: "4321",
		},
		{
			name:     "share text with chinese passcode",
			raw:      "链接：https://pan.quark.cn/s/film2026 提取码：ab9z",
			wantPwd:  "film2026",
			wantPass: "ab9z",
		},
		{
			name:     "bare host without scheme",
			raw:      "pan.quark.cn/s/noScheme01?passcode=9988",
			wantPwd:  "noScheme01",
			wantPass: "9988",
		},
		{
			name:    "non quark host rejected",
			raw:     "https://115.com/s/sw3abc",
			wantErr: true,
		},
		{
			name:    "empty rejected",
			raw:     "   ",
			wantErr: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pwd, pass, err := ParseShareURL(tc.raw)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error for %q, got pwd=%q pass=%q", tc.raw, pwd, pass)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if pwd != tc.wantPwd || pass != tc.wantPass {
				t.Fatalf("ParseShareURL(%q) = (%q, %q), want (%q, %q)", tc.raw, pwd, pass, tc.wantPwd, tc.wantPass)
			}
		})
	}
}

func TestQuarkGetShareFilesCheckQuotaAndSaveShare(t *testing.T) {
	const secretCookie = "__pus=quark_secret_pus_9988; __puus=quark_secret_puus_7766"
	var saveCalls atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Cookie"); got != secretCookie {
			t.Errorf("unexpected Cookie header: %q", got)
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/1/clouddrive/share/sharepage/token":
			var reqBody map[string]any
			_ = json.NewDecoder(r.Body).Decode(&reqBody)
			if reqBody["pwd_id"] != "share123" {
				t.Errorf("unexpected pwd_id: %v", reqBody["pwd_id"])
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status": 200,
				"code":   0,
				"data": map[string]any{
					"stoken": "stoken_xyz",
					"title":  "Test Share Pack",
				},
			})
		case "/1/clouddrive/share/sharepage/detail":
			if r.URL.Query().Get("stoken") != "stoken_xyz" {
				t.Errorf("missing stoken query param")
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status": 200,
				"code":   0,
				"data": map[string]any{
					"share": map[string]any{"title": "Movie 4K"},
					"list": []map[string]any{
						{
							"fid":             "fid-001",
							"file_name":       "Movie.2026.2160p.mkv",
							"pdir_fid":        "0",
							"size":            4294967296,
							"dir":             false,
							"file_type":       1,
							"share_fid_token": "tok-001",
							"format_type":     "video/x-matroska",
							"updated_at":      1760000000,
						},
					},
				},
			})
		case "/1/clouddrive/member":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status": 200,
				"code":   0,
				"data": map[string]any{
					"total_capacity": 6597069766656,
					"use_capacity":   1099511627776,
					"member_type":    "VIP",
				},
			})
		case "/1/clouddrive/share/sharepage/save":
			saveCalls.Add(1)
			var reqBody map[string]any
			_ = json.NewDecoder(r.Body).Decode(&reqBody)
			if reqBody["to_pdir_fid"] != "dir-target" || reqBody["stoken"] != "stoken_xyz" {
				t.Errorf("unexpected save payload: %+v", reqBody)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status":  200,
				"code":    0,
				"message": "ok",
				"data": map[string]any{
					"task_id": "task-999",
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	// 1. Default NewClientWithOptions without DryRun set -> DryRun=true (zero outbound for SaveShare).
	dryClient, err := NewClientWithOptions(Options{
		Cookie:  secretCookie,
		BaseURL: srv.URL,
	})
	if err != nil {
		t.Fatalf("NewClientWithOptions: %v", err)
	}
	if !dryClient.DryRun() {
		t.Fatalf("expected DryRun=true by default")
	}

	ctx := context.Background()
	shareRes, err := dryClient.GetShareFiles(ctx, "share123", "1234")
	if err != nil {
		t.Fatalf("GetShareFiles: %v", err)
	}
	if shareRes.Stoken != "stoken_xyz" || shareRes.Title != "Movie 4K" || len(shareRes.Files) != 1 || shareRes.Files[0].ShareFIDToken != "tok-001" {
		t.Fatalf("unexpected GetShareFiles result: %+v", shareRes)
	}

	quota, err := dryClient.CheckQuota(ctx)
	if err != nil {
		t.Fatalf("CheckQuota: %v", err)
	}
	if quota.TotalBytes != 6597069766656 || quota.UsedBytes != 1099511627776 || quota.RemainBytes != 5497558138880 || quota.MemberType != "VIP" {
		t.Fatalf("unexpected CheckQuota: %+v", quota)
	}

	// Dry client blocks live SaveShare even if req.DryRun=false.
	drySave, err := dryClient.SaveShare(ctx, SaveShareRequest{
		ShareURL:    "https://pan.quark.cn/s/share123?pwd=1234",
		TargetDirID: "dir-target",
		DryRun:      BoolPtr(false),
	})
	if err != nil || !drySave.OK || !drySave.DryRun || saveCalls.Load() != 0 {
		t.Fatalf("expected DryRun SaveShare with 0 save calls, got res=%+v err=%v calls=%d", drySave, err, saveCalls.Load())
	}

	// 2. Live client: omitting req.DryRun STILL defaults to zero outbound!
	liveClient, err := NewClientWithOptions(Options{
		Cookie:  secretCookie,
		BaseURL: srv.URL,
		DryRun:  BoolPtr(false),
	})
	if err != nil {
		t.Fatalf("live NewClientWithOptions: %v", err)
	}
	defaultDrySave, err := liveClient.SaveShare(ctx, SaveShareRequest{
		ShareURL:    "https://pan.quark.cn/s/share123?pwd=1234",
		TargetDirID: "dir-target",
	})
	if err != nil || !defaultDrySave.DryRun || saveCalls.Load() != 0 {
		t.Fatalf("expected omitted req.DryRun to default to DryRun=true, got %+v calls=%d", defaultDrySave, saveCalls.Load())
	}

	// 3. Explicit DryRun=false executes live SaveShare.
	liveSave, err := liveClient.SaveShare(ctx, SaveShareRequest{
		ShareURL:    "https://pan.quark.cn/s/share123?pwd=1234",
		TargetDirID: "dir-target",
		DryRun:      BoolPtr(false),
	})
	if err != nil || !liveSave.OK || liveSave.DryRun || liveSave.TaskID != "task-999" || liveSave.SavedCount != 1 || saveCalls.Load() != 1 {
		t.Fatalf("expected live SaveShare success, got %+v err=%v calls=%d", liveSave, err, saveCalls.Load())
	}
}

func TestQuarkCookieRedactionInErrors(t *testing.T) {
	const rawCookie = "__pus=super_secret_pus_123456; __puus=super_secret_puus_654321; b-user-id=secret_uid_999"

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":"forbidden","echo_cookie":"` + rawCookie + `","__pus":"super_secret_pus_123456"}`))
	}))
	defer srv.Close()

	c, err := NewClientWithOptions(Options{
		Cookie:  rawCookie,
		BaseURL: srv.URL,
		DryRun:  BoolPtr(false),
	})
	if err != nil {
		t.Fatalf("NewClientWithOptions: %v", err)
	}

	_, err = c.CheckQuota(context.Background())
	if err == nil {
		t.Fatalf("expected error on 403 response")
	}
	msg := err.Error()
	for _, secret := range []string{"super_secret_pus_123456", "super_secret_puus_654321", "secret_uid_999", rawCookie} {
		if strings.Contains(msg, secret) {
			t.Fatalf("cookie secret %q leaked in error: %s", secret, msg)
		}
	}

	// Proxy URL password redaction check.
	_, proxyErr := NewClientWithOptions(Options{
		Cookie:   rawCookie,
		ProxyURL: "://bad-proxy-with-super_secret_pus_123456",
	})
	if proxyErr == nil || !errors.Is(proxyErr, ErrInvalidProxyURL) {
		t.Fatalf("expected ErrInvalidProxyURL, got %v", proxyErr)
	}
	if strings.Contains(proxyErr.Error(), "super_secret_pus_123456") {
		t.Fatalf("cookie secret leaked in proxy error: %s", proxyErr.Error())
	}
}

func TestQuarkConcurrentRaceSafety(t *testing.T) {
	const secretCookie = "__pus=race_secret_pus; __puus=race_secret_puus"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/1/clouddrive/member":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status": 200, "code": 0,
				"data": map[string]any{"total_capacity": 1000, "use_capacity": 100},
			})
		case "/1/clouddrive/share/sharepage/token":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status": 200, "code": 0,
				"data": map[string]any{"stoken": "st-race"},
			})
		case "/1/clouddrive/share/sharepage/detail":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status": 200, "code": 0,
				"data": map[string]any{"list": []map[string]any{{"fid": "f1", "file_name": "a.mkv", "share_fid_token": "t1"}}},
			})
		}
	}))
	defer srv.Close()

	c, err := NewClientWithOptions(Options{Cookie: secretCookie, BaseURL: srv.URL})
	if err != nil {
		t.Fatalf("NewClientWithOptions: %v", err)
	}

	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx := context.Background()
			if _, err := c.CheckQuota(ctx); err != nil {
				t.Errorf("CheckQuota err: %v", err)
			}
			if _, err := c.GetShareFiles(ctx, "race1", ""); err != nil {
				t.Errorf("GetShareFiles err: %v", err)
			}
			if res, err := c.SaveShare(ctx, SaveShareRequest{PwdID: "race1", TargetDirID: "0"}); err != nil || !res.DryRun {
				t.Errorf("SaveShare dry err: %v res=%+v", err, res)
			}
		}()
	}
	wg.Wait()
}
