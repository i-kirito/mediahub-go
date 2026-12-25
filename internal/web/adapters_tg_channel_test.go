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

	"github.com/go-chi/chi/v5"

	"mediahub-go/internal/domain/auth"
	"mediahub-go/internal/domain/community"
	"mediahub-go/internal/domain/plugins"
	"mediahub-go/internal/domain/resources"
	"mediahub-go/internal/gateway/cloud115"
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
	for _, source := range []string{"tg_channel_monitor", "gap_autofill"} {
		if err := adapter.TransferVerifiedTGShare(cloud115.WithTransferSource(ctx, source), release, "777"); err != nil {
			t.Fatal(err)
		}
	}
	mismatch := release
	mismatch.Episode = 3
	if err := adapter.TransferVerifiedTGShare(ctx, mismatch, "777"); !errors.Is(err, resources.ErrTransferNotStarted) || posts.Load() != 2 {
		t.Fatalf("wrong episode reached 115 receive: %v", err)
	}
	for code, want := range map[string]resources.Code{"invalid": resources.TGShareInvalid, "transient": resources.Failed, "tied": resources.NoMatch} {
		other := release
		other.ShareURL = "https://115.com/s/" + code + "?receive_code=fixture-secret"
		err := adapter.TransferVerifiedTGShare(ctx, other, "777")
		if !errors.Is(err, resources.ErrTransferNotStarted) || resources.Reason(err) != want || posts.Load() != 2 {
			t.Fatalf("%s share sent a receive or returned wrong result: %v", code, err)
		}
	}
	release.ShareURL = "https://115.com/s/unconfirmed?password=fixture-secret"
	if err := adapter.TransferVerifiedTGShare(ctx, release, "777"); err == nil || errors.Is(err, resources.ErrTransferNotStarted) {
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

func TestVerifiedTGTransferDuplicateEpisodeLabelVerification(t *testing.T) {
	var receivedFileIDs []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/share/snap":
			switch r.URL.Query().Get("share_code") {
			case "swdemo001":
				fmt.Fprint(w, `{"state":true,"data":{"count":3,"list":[
{"n":"测试剧集.S01E04.第04集.2160p.mkv","fid":"504","fc":"1","s":2000},
{"n":"测试剧集.S01E05.第05集.2160p.mkv","fid":"505","fc":"1","s":3000},
{"n":"测试剧集.S01E05.第05集.1080p.mkv","fid":"502","fc":"1","s":1000}]}}`)
			case "swconflict":
				fmt.Fprint(w, `{"state":true,"data":{"count":3,"list":[
{"n":"测试剧集.S01E05.第06集.2160p.mkv","fid":"601","fc":"1","s":3000},
{"n":"测试剧集.S01E05.第05-06集.2160p.mkv","fid":"602","fc":"1","s":4000},
{"n":"测试剧集.S01E05-E06.2160p.mkv","fid":"603","fc":"1","s":5000}]}}`)
			default:
				fmt.Fprint(w, `{"state":true,"data":{"count":0,"list":[]}}`)
			}
		case "/share/receive":
			if err := r.ParseForm(); err != nil {
				t.Fatalf("parse receive form: %v", err)
			}
			receivedFileIDs = append(receivedFileIDs, r.Form.Get("file_id"))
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
	adapter := NewCloud115PluginAdapter(client, false)
	ctx := context.Background()

	// Positive: same-episode duplicate label in post & 115 snapshot selects highest-size matching FileID.
	release, ok := resources.ParseTGRelease("测试剧集 S01E05 第5集 4K", []string{"https://115cdn.com/s/swdemo001?password=abcd"})
	if !ok {
		t.Fatal("ParseTGRelease rejected valid duplicate-label post")
	}
	if err := adapter.TransferVerifiedTGShare(ctx, release, "777"); err != nil {
		t.Fatalf("TransferVerifiedTGShare failed for duplicate-label file: %v", err)
	}
	if len(receivedFileIDs) != 1 || receivedFileIDs[0] != "505" {
		t.Fatalf("expected file_id 505, got %v", receivedFileIDs)
	}

	// Negative: snapshot containing conflicting duplicate label or multi-episode pack must be rejected with NoMatch.
	conflictRelease := resources.TGRelease{
		Title:    "测试剧集",
		Season:   1,
		Episode:  5,
		ShareURL: "https://115cdn.com/s/swconflict?password=abcd",
	}
	err = adapter.TransferVerifiedTGShare(ctx, conflictRelease, "777")
	if !errors.Is(err, resources.ErrTransferNotStarted) || resources.Reason(err) != resources.NoMatch {
		t.Fatalf("expected ErrTransferNotStarted+NoMatch for conflicting snapshot, got %v", err)
	}
	if len(receivedFileIDs) != 1 {
		t.Fatalf("conflicting snapshot unexpectedly called /share/receive: %v", receivedFileIDs)
	}
}
