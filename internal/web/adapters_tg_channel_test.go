package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"mediahub-go/internal/domain/auth"
	"mediahub-go/internal/domain/community"
	"mediahub-go/internal/domain/plugins"
	"mediahub-go/internal/domain/resources"
	"mediahub-go/internal/gateway/cloud115"
	"mediahub-go/internal/platform/throttle"
)

func TestTGChannelAdapterUsesConfiguredProxyWithoutSession(t *testing.T) {
	var calls atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != http.MethodConnect || r.Host != "t.me:443" || r.Header.Get("Proxy-Authorization") == "" {
			t.Error("public channel request did not use configured proxy credentials")
		}
		http.Error(w, "fixture proxy rejected request", http.StatusBadGateway)
	}))
	defer proxy.Close()
	adapter := NewTGChannelAdapter("://invalid-global")
	_, err := adapter.FetchChannelMessages(context.Background(), plugins.TGChannelConfig{
		Name: "Fixture", URL: "https://t.me/Fixture", Proxy: strings.Replace(proxy.URL, "://", "://proxy-user:fixture-secret@", 1),
	}, 0, 20)
	if err == nil || calls.Load() != 1 || strings.Contains(err.Error(), "secret") || strings.Contains(err.Error(), "proxy-user") {
		t.Fatalf("unexpected proxy result calls=%d err=%v", calls.Load(), err)
	}
}

func TestVerifiedTGTransferSelectsOneEpisodeAndQueuesFBZDebounce(t *testing.T) {
	var posts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/share/snap":
			if r.Method != http.MethodGet || r.URL.Query().Get("receive_code") != "fixture-secret" {
				t.Error("missing share snapshot credentials")
			}
			if r.URL.Query().Get("cid") == "0" {
				switch r.URL.Query().Get("share_code") {
				case "invalid":
					fmt.Fprint(w, `{"state":false,"error":"分享已取消"}`)
					return
				case "transient":
					w.WriteHeader(http.StatusBadGateway)
					return
				case "tied":
					fmt.Fprint(w, `{"state":true,"data":{"count":2,"list":[
{"n":"剧名.S02E02.1080p.mkv","fid":"41","fc":"1","s":1000},{"n":"剧名.S02E02.2160p.mkv","fid":"44","fc":"1","s":1000}]}}`)
					return
				}
				fmt.Fprint(w, `{"state":true,"data":{"count":1,"list":[{"n":"TV","cid":"555","fc":"0"}]}}`)
				return
			}
			fmt.Fprint(w, `{"state":true,"data":{"count":10,"list":[
{"n":"剧名.S01E02.mkv","fid":"11","fc":"1"},{"n":"其他剧.S02E02.mkv","fid":"22","fc":"1"},
{"n":"剧名.S02E01.mkv","fid":"33","fc":"1"},{"n":"剧名.S02E02.1080p.mkv","fid":"34","fc":"1","s":300},
{"n":"剧名.S02E02.Sample.mkv","fid":"35","fc":"1","s":10000},{"n":"剧名.S02E02.Trailer2.mkv","fid":"36","fc":"1","s":10000},
{"n":"剧名.S02E02.预告.mkv","fid":"37","fc":"1","s":10000},{"n":"剧名.S02E02.PV1.mkv","fid":"38","fc":"1","s":10000},
{"n":"剧名.S02E02.花絮.mkv","fid":"39","fc":"1","s":10000},{"n":"剧名.S02E02.2160p.mkv","fid":"44","fc":"1","s":1000}]}}`)
		case "/share/receive":
			posts.Add(1)
			if err := r.ParseForm(); err != nil || r.Method != http.MethodPost || r.Form.Get("file_id") != "44" ||
				r.Form.Get("receive_code") != "fixture-secret" || r.Form.Get("cid") != "777" {
				t.Error("transfer did not select exactly the verified 115 episode")
			}
			if r.Form.Get("share_code") == "unconfirmed" {
				fmt.Fprint(w, `{}`)
			} else {
				fmt.Fprint(w, `{"state":true}`)
			}
		default:
			t.Errorf("unexpected path %q", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	client, err := cloud115.NewClientWithOptions(cloud115.Options{BaseURL: server.URL, Cookie: "UID=fixture-test"})
	if err != nil {
		t.Fatal(err)
	}
	organizer := community.NewService(community.WithPrincipalResolver(func(*http.Request) (*auth.Principal, bool) {
		return &auth.Principal{UserID: "admin", Role: "admin"}, true
	}))
	ctx := context.Background()
	organizer.StartFBZOrganizer(ctx, nil, nil)
	defer organizer.StopFBZOrganizer()
	router := chi.NewRouter()
	organizer.MountAdminRoutes(router)
	const route = "/api/manage/requests/fbz-organizer/config"
	request := func(method, payload string) *httptest.ResponseRecorder {
		t.Helper()
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(method, route, strings.NewReader(payload)))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s organizer config: %d %s", method, rec.Code, rec.Body.String())
		}
		return rec
	}
	request(http.MethodPost, `{"enabled":true,"debounce_seconds":30,"min_interval_seconds":60}`)
	client.SetTransferSuccessObserver(organizer.NotifyCloud115TransferSuccess)
	adapter := NewCloud115PluginAdapter(client, false)
	release := resources.TGRelease{Title: "剧名", Season: 2, Episode: 2, ShareURL: "https://115.com/s/fixture?password=fixture-secret"}
	target := func(context.Context) string { return "777" }
	for _, source := range []string{"tg_channel_monitor", "gap_autofill"} {
		if _, err := adapter.TransferVerifiedTGShare(cloud115.WithTransferSource(ctx, source), release, target); err != nil {
			t.Fatal(err)
		}
	}
	mismatch := release
	mismatch.Episode = 3
	if _, err := adapter.TransferVerifiedTGShare(ctx, mismatch, target); !errors.Is(err, resources.ErrTransferNotStarted) || posts.Load() != 2 {
		t.Fatalf("wrong episode reached 115 receive: %v", err)
	}
	for code, want := range map[string]resources.Code{"invalid": resources.TGShareInvalid, "transient": resources.Failed, "tied": resources.NoMatch} {
		other := release
		other.ShareURL = "https://115.com/s/" + code + "?receive_code=fixture-secret"
		_, err := adapter.TransferVerifiedTGShare(ctx, other, target)
		if !errors.Is(err, resources.ErrTransferNotStarted) || resources.Reason(err) != want || posts.Load() != 2 {
			t.Fatalf("%s share sent a receive or returned wrong result: %v", code, err)
		}
	}
	release.ShareURL = "https://115.com/s/unconfirmed?password=fixture-secret"
	if _, err := adapter.TransferVerifiedTGShare(ctx, release, target); err == nil || errors.Is(err, resources.ErrTransferNotStarted) {
		t.Fatalf("ambiguous receipt was treated as confirmed or safe to retry: %v", err)
	}
	var state struct {
		Pending int    `json:"pending_events"`
		Next    string `json:"next_trigger_at"`
	}
	rec := request(http.MethodGet, "")
	if err := json.Unmarshal(rec.Body.Bytes(), &state); err != nil || state.Pending != 2 || state.Next == "" {
		t.Fatalf("wrong organizer debounce state: %s", rec.Body.String())
	}
}

func TestTG115SharePreflightDefersTMDBFolderCreation(t *testing.T) {
	const (
		share     = "https://115.com/s/fixture?password=fixture-secret"
		anchor    = "心诉 (2026) {tmdbid=279405}"
		matched   = `{"state":true,"data":{"count":1,"list":[{"n":"心诉.S01E16.第16集.2160p.WEB-DL.H265.DDP 5.1.mkv","fid":"44","fc":"1"}]}}`
		wrongEp   = `{"state":true,"data":{"count":1,"list":[{"n":"心诉.S01E17.第17集.mkv","fid":"45","fc":"1"}]}}`
		badCode   = `{"state":false,"error":"提取码错误"}`
		expired   = `{"state":false,"error":"分享已失效"}`
		failed    = `{"state":false,"error":"读取失败"}`
		empty     = `{"state":true,"data":{"count":0,"list":[]}}`
		seasonDir = `{"state":true,"data":{"count":1,"list":[{"n":"Season 1","cid":"555","fc":"0"}]}}`
	)
	for _, tc := range []struct {
		name, snapshot, url string
		whole, dryRun       bool
		want                resources.Code
	}{
		{name: "matched_episode", snapshot: matched},
		{name: "wrong_episode", snapshot: wrongEp, want: resources.NoMatch},
		{name: "expired_episode", snapshot: expired, want: resources.TGShareInvalid},
		{name: "snapshot_failure", snapshot: failed, want: resources.Failed},
		{name: "whole_season", whole: true, snapshot: seasonDir},
		{name: "empty_whole_share", whole: true, snapshot: empty, want: resources.NoMatch},
		{name: "wrong_whole_share_passcode", whole: true, snapshot: badCode, want: resources.TGShareInvalid},
		{name: "malformed_passcode", whole: true, url: "https://115.com/s/fixture?pwd=bad%40x", want: resources.TGShareInvalid},
		{name: "malformed_url", whole: true, url: "https://example.com/s/fixture", want: resources.TGShareInvalid},
		{name: "dry_run", whole: true, dryRun: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var snaps, creates, receives atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/share/snap":
					snaps.Add(1)
					q := r.URL.Query()
					if q.Get("share_code") != "fixture" || q.Get("receive_code") != "fixture-secret" || q.Get("cid") != "0" ||
						(tc.whole && q.Get("limit") != "1") {
						t.Errorf("unexpected share snapshot request: %v", q)
					}
					fmt.Fprint(w, tc.snapshot)
				case "/files", "/files/search":
					fmt.Fprint(w, `{"state":true,"data":[]}`)
				case "/files/add":
					creates.Add(1)
					if err := r.ParseForm(); err != nil || snaps.Load() != 1 || r.Form.Get("pid") != "801" || r.Form.Get("cname") != anchor {
						t.Errorf("folder created before snapshot or at wrong path: %v", r.Form)
					}
					fmt.Fprint(w, `{"state":true,"cid":"802"}`)
				case "/share/receive":
					receives.Add(1)
					wantFile := "44"
					if tc.whole {
						wantFile = ""
					}
					if err := r.ParseForm(); err != nil || creates.Load() != 1 || r.Form.Get("cid") != "802" || r.Form.Get("file_id") != wantFile {
						t.Errorf("share received before creating the anchor or with wrong file/destination: %v", r.Form)
					}
					fmt.Fprint(w, `{"state":true}`)
				default:
					t.Errorf("unexpected path %q", r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer server.Close()
			client, err := cloud115.NewClientWithOptions(cloud115.Options{BaseURL: server.URL, Cookie: "UID=fixture-test"})
			if err != nil {
				t.Fatal(err)
			}
			adapter := NewCloud115PluginAdapter(client, tc.dryRun)
			svc := plugins.NewService(plugins.WithCloud115Client(adapter))
			defer svc.CloseAiying()
			resolves := 0
			target := func(ctx context.Context) string {
				resolves++
				cid, _ := svc.ResolveCloud115TMDBFolderCID(ctx, "801", "心诉", "2026", 279405)
				return cid
			}
			url := share
			if tc.url != "" {
				url = tc.url
			}
			var cid string
			if tc.whole {
				cid, err = adapter.TransferTGWholeShare(context.Background(), url, target)
			} else {
				release := resources.TGRelease{Title: "心诉", Season: 1, Episode: 16, ShareURL: url}
				cid, err = adapter.TransferVerifiedTGShare(context.Background(), release, target)
			}
			if tc.want == "" && !tc.dryRun {
				if err != nil || cid != "802" || resolves != 1 || creates.Load() != 1 || receives.Load() != 1 {
					t.Fatalf("cid = %q, err = %v, resolves = %d, creates = %d, receives = %d", cid, err, resolves, creates.Load(), receives.Load())
				}
			} else {
				if !errors.Is(err, resources.ErrTransferNotStarted) || (tc.want != "" && resources.Reason(err) != tc.want) || cid != "" {
					t.Fatalf("cid = %q, err = %v, want preflight failure %q", cid, err, tc.want)
				}
				if resolves != 0 || creates.Load() != 0 || receives.Load() != 0 {
					t.Fatalf("failed preflight resolved %d, created %d, received %d", resolves, creates.Load(), receives.Load())
				}
			}
			var wantSnaps int32
			if tc.snapshot != "" {
				wantSnaps = 1
			}
			if got := snaps.Load(); got != wantSnaps {
				t.Fatalf("got %d snapshots, want %d", got, wantSnaps)
			}
		})
	}
}

type tgReceiveSpy struct {
	cloud115.Client
	transfers int
}

func (s *tgReceiveSpy) TransferShare(context.Context, cloud115.TransferShareRequest) (*cloud115.TransferShareResult, error) {
	s.transfers++
	return &cloud115.TransferShareResult{OK: true, Confirmed: true}, nil
}

func TestTG115ReceiveRevalidatesResolvedDestination(t *testing.T) {
	for _, tc := range []struct {
		name, targetCID string
		tripCircuit     bool
	}{
		{name: "circuit_opens_during_resolution", targetCID: "802", tripCircuit: true},
		{name: "root_cid", targetCID: "0"},
		{name: "root_cid_with_whitespace", targetCID: " 0 "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client, err := cloud115.NewClientWithOptions(cloud115.Options{Cookie: "UID=fixture-test"})
			if err != nil {
				t.Fatal(err)
			}
			spy := &tgReceiveSpy{Client: client}
			adapter := NewCloud115PluginAdapter(spy, false)
			resolves := 0
			target := func(context.Context) string {
				resolves++
				if tc.tripCircuit {
					client.RecordRiskError(0, "fixture folder lookup rate limit")
					if state := client.ThrottleStats().State; state != throttle.StateCircuitOpen {
						t.Fatalf("expected the target resolver to trip the circuit, got %s", state)
					}
				}
				return tc.targetCID
			}
			cid, err := adapter.receiveTGShare(context.Background(), cloud115.TransferShareRequest{ShareCode: "fixture"}, target)
			if cid != "" || !errors.Is(err, resources.ErrTransferNotStarted) ||
				errors.Is(err, resources.RateLimited) != tc.tripCircuit || resolves != 1 || spy.transfers != 0 {
				t.Fatalf("cid = %q, err = %v, resolves = %d, transfers = %d", cid, err, resolves, spy.transfers)
			}
		})
	}
}

func TestTG115FolderResolutionShortCircuitsOnRiskControl(t *testing.T) {
	const (
		share    = "https://115.com/s/fixture?password=fixture-secret"
		matched  = `{"state":true,"data":{"count":1,"list":[{"n":"心诉.S01E16.第16集.2160p.WEB-DL.H265.DDP 5.1.mkv","fid":"44","fc":"1"}]}}`
		riskResp = `{"state":false,"errno":990001,"error":"操作频繁"}`
	)

	for _, tc := range []struct {
		name           string
		riskOnList     bool
		wantSearches   int32
		wantCreates    int32
		wantReceives   int32
	}{
		{
			name:         "list_folders_risk_control_skips_search_create_and_receive",
			riskOnList:   true,
			wantSearches: 0,
			wantCreates:  0,
			wantReceives: 0,
		},
		{
			name:         "create_category_folder_risk_control_skips_tmdb_and_receive",
			riskOnList:   false,
			wantSearches: 1,
			wantCreates:  1,
			wantReceives: 0,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var lists, searches, creates, receives atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/share/snap":
					fmt.Fprint(w, matched)
				case "/files":
					lists.Add(1)
					if tc.riskOnList {
						fmt.Fprint(w, riskResp)
						return
					}
					fmt.Fprint(w, `{"state":true,"data":[]}`)
				case "/files/search":
					searches.Add(1)
					fmt.Fprint(w, `{"state":true,"data":[]}`)
				case "/files/add":
					creates.Add(1)
					fmt.Fprint(w, riskResp)
				case "/share/receive":
					receives.Add(1)
					fmt.Fprint(w, `{"state":true}`)
				default:
					t.Errorf("unexpected path %q", r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer server.Close()

			// Default BatchThrottle configuration uses a 10-minute circuit open duration.
			client, err := cloud115.NewClientWithOptions(cloud115.Options{BaseURL: server.URL, Cookie: "UID=fixture-test"})
			if err != nil {
				t.Fatal(err)
			}
			adapter := NewCloud115PluginAdapter(client, false)
			svc := plugins.NewService(plugins.WithCloud115Client(adapter))
			defer svc.CloseAiying()

			release := resources.TGRelease{Title: "心诉", Season: 1, Episode: 16, ShareURL: share}
			target := func(ctx context.Context) string {
				catCID, _ := svc.ResolveCloud115CategoryCID(ctx, "800", "tv")
				tmdbCID, _ := svc.ResolveCloud115TMDBFolderCID(ctx, catCID, "心诉", "2026", 279405)
				return tmdbCID
			}

			start := time.Now()
			cid, err := adapter.TransferVerifiedTGShare(context.Background(), release, target)
			elapsed := time.Since(start)

			if elapsed >= time.Second {
				t.Fatalf("expected fast fail under 1s on circuit open, took %v", elapsed)
			}
			if cid != "" || !errors.Is(err, resources.ErrTransferNotStarted) || !errors.Is(err, resources.RateLimited) {
				t.Fatalf("cid = %q, err = %v, want empty cid + ErrTransferNotStarted + RateLimited", cid, err)
			}
			if got := lists.Load(); got != 1 {
				t.Fatalf("list calls = %d, want 1", got)
			}
			if got := searches.Load(); got != tc.wantSearches {
				t.Fatalf("search calls = %d, want %d", got, tc.wantSearches)
			}
			if got := creates.Load(); got != tc.wantCreates {
				t.Fatalf("create calls = %d, want %d", got, tc.wantCreates)
			}
			if got := receives.Load(); got != tc.wantReceives {
				t.Fatalf("receive calls = %d, want %d", got, tc.wantReceives)
			}
		})
	}
}
