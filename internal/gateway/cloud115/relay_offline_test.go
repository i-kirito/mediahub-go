package cloud115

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

	"mediahub-go/internal/platform/throttle"
)

func fastTestThrottle() *throttle.BatchThrottle {
	return throttle.NewBatchThrottle(throttle.Config{
		BatchSize:     100,
		ItemDelay:     0,
		BatchCooldown: time.Millisecond,
	})
}

func TestExtractInfoHashHexAndBase32(t *testing.T) {
	hexHash := "0123456789abcdef0123456789abcdef01234567"
	if got := ExtractInfoHash("magnet:?xt=urn:btih:" + strings.ToUpper(hexHash) + "&dn=Test"); got != hexHash {
		t.Fatalf("hex ExtractInfoHash = %q, want %q", got, hexHash)
	}
	if got := ExtractInfoHash(hexHash); got != hexHash {
		t.Fatalf("raw hex ExtractInfoHash = %q, want %q", got, hexHash)
	}
	// Base32 for 20 zero bytes is 32 'A's -> 40 '0's in hex.
	b32Zero := strings.Repeat("A", 32)
	wantZero := strings.Repeat("0", 40)
	if got := ExtractInfoHash("magnet:?xt=urn:btih:" + b32Zero); got != wantZero {
		t.Fatalf("base32 ExtractInfoHash = %q, want %q", got, wantZero)
	}
}

func TestRelayProtocolHTTPMethods(t *testing.T) {
	const testCookie = "UID=987654_A1_1735000000; CID=secretcid99; SEID=secretseid99"
	const hash = "abcdef0123456789abcdef0123456789abcdef01"
	var mu sync.Mutex
	var pollCount int
	var gotShareSendForm map[string]string
	var gotCancelForm map[string]string
	var gotDeleteForm map[string]string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Cookie") != testCookie {
			t.Errorf("missing cookie on %s %s", r.Method, r.URL.RequestURI())
		}
		_ = r.ParseForm()
		switch {
		case r.URL.Path == "/web/lixian/" && r.URL.Query().Get("ac") == "task_lists":
			mu.Lock()
			pollCount++
			n := pollCount
			mu.Unlock()
			status := 1
			pct := 45.5
			if n >= 2 {
				status = 2
				pct = 100
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": true,
				"tasks": []map[string]any{
					{
						"info_hash":   hash,
						"name":        "Relay.Movie.2024.2160p",
						"url":         "magnet:?xt=urn:btih:" + hash,
						"status":      status,
						"percentDone": pct,
						"wp_path_id":  "2002",
					},
				},
			})
		case r.URL.Path == "/share/send":
			mu.Lock()
			gotShareSendForm = map[string]string{
				"uid":            r.Form.Get("uid"),
				"user_id":        r.Form.Get("user_id"),
				"file_ids":       r.Form.Get("file_ids"),
				"ignore_warn":    r.Form.Get("ignore_warn"),
				"is_asc":         r.Form.Get("is_asc"),
				"share_duration": r.Form.Get("share_duration"),
			}
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": true,
				"data": map[string]any{
					"share_code":   "sw3relaycode",
					"receive_code": "ab12",
				},
			})
		case r.URL.Path == "/share/updateshare":
			mu.Lock()
			gotCancelForm = map[string]string{
				"share_code":  r.Form.Get("share_code"),
				"action":      r.Form.Get("action"),
				"share_state": r.Form.Get("share_state"),
			}
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"state": true})
		case r.URL.Path == "/rb/delete":
			mu.Lock()
			gotDeleteForm = map[string]string{
				"pid":         r.Form.Get("pid"),
				"fid[0]":      r.Form.Get("fid[0]"),
				"ignore_warn": r.Form.Get("ignore_warn"),
			}
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"state": true})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	client, err := NewClientWithOptions(Options{
		Cookie:         testCookie,
		BaseURL:        srv.URL,
		OfflineBaseURL: srv.URL,
		Throttle:       fastTestThrottle(),
	})
	if err != nil {
		t.Fatalf("NewClientWithOptions: %v", err)
	}

	task, done, err := client.waitOfflineTaskWithInterval(context.Background(), "magnet:?xt=urn:btih:"+hash, 2*time.Second, 5*time.Millisecond)
	if err != nil || !done || task == nil || task.Status != 2 {
		t.Fatalf("WaitOfflineTask = (%+v, %v, %v), want completed task", task, done, err)
	}

	share, err := client.CreateShareLink(context.Background(), []string{"file111", "file222"}, 1)
	if err != nil {
		t.Fatalf("CreateShareLink: %v", err)
	}
	if share.ShareCode != "sw3relaycode" || share.ReceiveCode != "ab12" || share.ShareURL != "https://115cdn.com/s/sw3relaycode?password=ab12" {
		t.Fatalf("unexpected ShareLinkResult: %+v", share)
	}
	if gotShareSendForm["uid"] != "987654" || gotShareSendForm["user_id"] != "987654" || gotShareSendForm["file_ids"] != "file111,file222" || gotShareSendForm["ignore_warn"] != "1" || gotShareSendForm["share_duration"] != "1" {
		t.Fatalf("unexpected /share/send form: %+v", gotShareSendForm)
	}

	if err := client.CancelShareLink(context.Background(), "sw3relaycode"); err != nil {
		t.Fatalf("CancelShareLink: %v", err)
	}
	if gotCancelForm["share_code"] != "sw3relaycode" || gotCancelForm["share_state"] != "0" {
		t.Fatalf("unexpected /share/updateshare form: %+v", gotCancelForm)
	}

	// Guardrail: refuse deleting root cid "0".
	if err := client.DeleteFiles(context.Background(), "1001", []string{"0"}); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("expected ErrInvalidArgument when deleting root cid 0, got %v", err)
	}
	if err := client.DeleteFiles(context.Background(), "1001", []string{"2002"}); err != nil {
		t.Fatalf("DeleteFiles: %v", err)
	}
	if gotDeleteForm["pid"] != "1001" || gotDeleteForm["fid[0]"] != "2002" || gotDeleteForm["ignore_warn"] != "1" {
		t.Fatalf("unexpected /rb/delete form: %+v", gotDeleteForm)
	}
}

func TestRelayOfflineToPrimary_FullSuccessFlow(t *testing.T) {
	const primaryCookie = "UID=111111_A1_1; CID=primcid; SEID=primseid"
	const relayCookie = "UID=222222_A1_1; CID=relcid; SEID=relseid"
	const hash = "11223344556677889900aabbccddeeff00112233"
	magnet := "magnet:?xt=urn:btih:" + hash

	var primaryReceiveCalled atomic.Bool
	var primaryReceiveCID string
	var primaryReceiveShareCode string
	var primaryReceiveCode string
	var primaryDeleteCalled atomic.Bool

	primarySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		switch r.URL.Path {
		case "/files":
			if !primaryReceiveCalled.Load() {
				_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "data": []any{}})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": true,
				"data": []map[string]any{
					{"fid": "888001", "cid": primaryReceiveCID, "pid": primaryReceiveCID, "n": "Movie.2024.2160p.mkv", "s": 10737418240},
				},
			})
		case "/share/receive":
			primaryReceiveCalled.Store(true)
			primaryReceiveCID = r.Form.Get("cid")
			primaryReceiveShareCode = r.Form.Get("share_code")
			primaryReceiveCode = r.Form.Get("receive_code")
			_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "message": "received"})
		case "/rb/delete":
			primaryDeleteCalled.Store(true)
			t.Errorf("FORBIDDEN: /rb/delete called on primary account!")
			_ = json.NewEncoder(w).Encode(map[string]any{"state": true})
		default:
			http.NotFound(w, r)
		}
	}))
	defer primarySrv.Close()

	var relayCreatedFolders []string
	var relayShareCanceled atomic.Bool
	var relayDeletedPID string
	var relayDeletedFID string
	var relayOfflineTargetCID string

	relaySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		switch {
		case r.URL.Path == "/files" && r.Method == http.MethodGet:
			cid := r.URL.Query().Get("cid")
			switch cid {
			case "0":
				_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "data": []any{}})
			case "9002":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"state": true,
					"data": []map[string]any{
						{"fid": "777001", "cid": "9002", "pid": "9002", "n": "Movie.2024.2160p.mkv", "s": 10737418240},
					},
				})
			default:
				_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "data": []any{}})
			}
		case r.URL.Path == "/files/add" && r.Method == http.MethodPost:
			cname := r.Form.Get("cname")
			pid := r.Form.Get("pid")
			relayCreatedFolders = append(relayCreatedFolders, pid+":"+cname)
			if pid == "0" {
				_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "cid": "9001"})
			} else {
				_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "cid": "9002"})
			}
		case r.URL.Path == "/" && r.URL.Query().Get("ac") == "space":
			_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "sign": "sig1", "time": "1735000000", "data": 222222})
		case r.URL.Path == "/web/lixian/" && r.URL.Query().Get("ac") == "add_task_url":
			relayOfflineTargetCID = r.Form.Get("wp_path_id")
			_ = json.NewEncoder(w).Encode(map[string]any{"state": true})
		case r.URL.Path == "/web/lixian/" && r.URL.Query().Get("ac") == "task_lists":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": true,
				"tasks": []map[string]any{
					{"info_hash": hash, "name": "Movie.2024.2160p", "url": magnet, "status": 2, "percentDone": 100},
				},
			})
		case r.URL.Path == "/share/send":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": true,
				"data":  map[string]any{"share_code": "sw3tmp99", "receive_code": "xy99"},
			})
		case r.URL.Path == "/share/updateshare":
			relayShareCanceled.Store(true)
			_ = json.NewEncoder(w).Encode(map[string]any{"state": true})
		case r.URL.Path == "/rb/delete":
			relayDeletedPID = r.Form.Get("pid")
			relayDeletedFID = r.Form.Get("fid[0]")
			_ = json.NewEncoder(w).Encode(map[string]any{"state": true})
		default:
			http.NotFound(w, r)
		}
	}))
	defer relaySrv.Close()

	primaryClient, _ := NewClientWithOptions(Options{
		Cookie: primaryCookie, BaseURL: primarySrv.URL, OfflineBaseURL: primarySrv.URL, Throttle: fastTestThrottle(),
	})
	relayClient, _ := NewClientWithOptions(Options{
		Cookie: relayCookie, BaseURL: relaySrv.URL, OfflineBaseURL: relaySrv.URL, Throttle: fastTestThrottle(),
	})

	res, err := RelayOfflineToPrimary(context.Background(), RelayOfflineRequest{
		PrimaryClient:         primaryClient,
		RelayClient:           relayClient,
		MagnetURL:             magnet,
		PrimaryTargetCID:      "3048255074643880964",
		TaskLabel:             "Interstellar 2014",
		TempDirName:           "/临时离线中转",
		PollTimeout:           5 * time.Second,
		SettleDelay:           -1,
		ShareSettleDelay:      -1,
		ReceiveVerifyInterval: time.Millisecond,
		ReceiveVerifyTimeout:  500 * time.Millisecond,
		NowFunc:               func() time.Time { return time.Unix(1735000123, 0) },
	})
	if err != nil {
		t.Fatalf("RelayOfflineToPrimary failed: %v", err)
	}
	if !res.OK || !res.Relayed || res.Pending || res.DryRun {
		t.Fatalf("unexpected RelayOfflineToPrimary result: %+v", res)
	}
	if res.TargetCID != "3048255074643880964" {
		t.Fatalf("target_cid = %q, want 3048255074643880964", res.TargetCID)
	}
	if !primaryReceiveCalled.Load() || primaryReceiveCID != "3048255074643880964" || primaryReceiveShareCode != "sw3tmp99" || primaryReceiveCode != "xy99" {
		t.Fatalf("primary ReceiveShare mismatch: called=%v cid=%q share=%q pwd=%q", primaryReceiveCalled.Load(), primaryReceiveCID, primaryReceiveShareCode, primaryReceiveCode)
	}
	if primaryDeleteCalled.Load() {
		t.Fatalf("primary DeleteFiles MUST NEVER be called")
	}
	if !relayShareCanceled.Load() {
		t.Fatalf("expected relay temporary share to be revoked")
	}
	if relayOfflineTargetCID != "9002" {
		t.Fatalf("relay offline target cid = %q, want 9002", relayOfflineTargetCID)
	}
	if relayDeletedPID != "9001" || relayDeletedFID != "9002" {
		t.Fatalf("expected relay temp folder 9002 under 9001 deleted, got pid=%q fid=%q", relayDeletedPID, relayDeletedFID)
	}
	if strings.Contains(res.Message, "xy99") || strings.Contains(res.Message, relayCookie) || strings.Contains(res.Message, primaryCookie) {
		t.Fatalf("result message leaked secret: %q", res.Message)
	}
	if len(relayCreatedFolders) != 2 || relayCreatedFolders[0] != "0:临时离线中转" || relayCreatedFolders[1] != "9001:Interstellar_2014_1735000123" {
		t.Fatalf("unexpected relay created folders: %+v", relayCreatedFolders)
	}
}

func TestRelayOfflineToPrimary_PrimaryReceiveFails_RevokesSharePreservesTempFolder(t *testing.T) {
	const hash = "22334455667788990011aabbccddeeff00112233"
	magnet := "magnet:?xt=urn:btih:" + hash

	primarySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/files":
			_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "data": []any{}})
			return
		case "/share/receive":
			_ = json.NewEncoder(w).Encode(map[string]any{"state": false, "errno": 4100020, "error": "primary receive error"})
			return
		}
		http.NotFound(w, r)
	}))
	defer primarySrv.Close()

	var shareRevoked atomic.Bool
	var tempDeleted atomic.Bool

	relaySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		switch {
		case r.URL.Path == "/files" && r.Method == http.MethodGet:
			if r.URL.Query().Get("cid") == "0" {
				_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "data": []map[string]any{{"cid": "9001", "pid": "0", "n": "临时离线中转"}}})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "data": []map[string]any{{"fid": "777002", "cid": "9002", "pid": "9002", "n": "Video.mkv"}}})
		case r.URL.Path == "/files/add":
			_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "cid": "9002"})
		case r.URL.Path == "/" && r.URL.Query().Get("ac") == "space":
			_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "sign": "s", "time": "1"})
		case r.URL.Path == "/web/lixian/" && r.URL.Query().Get("ac") == "add_task_url":
			_ = json.NewEncoder(w).Encode(map[string]any{"state": true})
		case r.URL.Path == "/web/lixian/" && r.URL.Query().Get("ac") == "task_lists":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": true,
				"tasks": []map[string]any{{"info_hash": hash, "url": magnet, "status": 2, "percentDone": 100}},
			})
		case r.URL.Path == "/share/send":
			_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "data": map[string]any{"share_code": "sw3fail", "receive_code": "1234"}})
		case r.URL.Path == "/share/updateshare":
			shareRevoked.Store(true)
			_ = json.NewEncoder(w).Encode(map[string]any{"state": true})
		case r.URL.Path == "/rb/delete":
			tempDeleted.Store(true)
			_ = json.NewEncoder(w).Encode(map[string]any{"state": true})
		default:
			http.NotFound(w, r)
		}
	}))
	defer relaySrv.Close()

	primaryClient, _ := NewClientWithOptions(Options{Cookie: "UID=1_A_1", BaseURL: primarySrv.URL, OfflineBaseURL: primarySrv.URL, Throttle: fastTestThrottle()})
	relayClient, _ := NewClientWithOptions(Options{Cookie: "UID=2_A_1", BaseURL: relaySrv.URL, OfflineBaseURL: relaySrv.URL, Throttle: fastTestThrottle()})

	_, err := RelayOfflineToPrimary(context.Background(), RelayOfflineRequest{
		PrimaryClient:    primaryClient,
		RelayClient:      relayClient,
		MagnetURL:        magnet,
		PrimaryTargetCID: "3001",
		PollTimeout:      2 * time.Second,
		SettleDelay:      -1,
		ShareSettleDelay: -1,
	})
	if err == nil {
		t.Fatalf("expected error when primary ReceiveShare fails")
	}
	if !shareRevoked.Load() {
		t.Fatalf("expected temporary share to be revoked even when primary ReceiveShare fails")
	}
	if tempDeleted.Load() {
		t.Fatalf("relay temp folder MUST NOT be deleted when primary ReceiveShare fails")
	}
}

type fakeRelayWorker struct {
	configured    bool
	dryRun        bool
	waitCompleted bool
	waitErr       error
	deleted       bool
	shareCreated  bool
	shareCanceled bool
	calls         int
}

func (f *fakeRelayWorker) Configured() bool { return f.configured }
func (f *fakeRelayWorker) DryRun() bool     { return f.dryRun }
func (f *fakeRelayWorker) ListFolders(_ context.Context, _ string) ([]Folder, error) {
	f.calls++
	return []Folder{{CID: "9001", ParentCID: "0", Name: "临时离线中转"}}, nil
}
func (f *fakeRelayWorker) ListFiles(_ context.Context, _ string, _ int) ([]FileEntry, error) {
	f.calls++
	return []FileEntry{{FileID: "f1", Name: "movie.mkv"}}, nil
}
func (f *fakeRelayWorker) CreateFolder(_ context.Context, _, _ string) (string, error) {
	f.calls++
	return "9002", nil
}
func (f *fakeRelayWorker) CreateOfflineTask(_ context.Context, req OfflineTaskRequest) (*OfflineTaskResult, error) {
	f.calls++
	return &OfflineTaskResult{OK: true, URL: req.URL, TargetCID: req.TargetCID}, nil
}
func (f *fakeRelayWorker) WaitOfflineTask(_ context.Context, _ string, _ time.Duration) (*OfflineTask, bool, error) {
	f.calls++
	return &OfflineTask{Status: 1, PercentDone: 42}, f.waitCompleted, f.waitErr
}
func (f *fakeRelayWorker) CreateShareLink(_ context.Context, _ []string, _ int) (*ShareLinkResult, error) {
	f.calls++
	f.shareCreated = true
	return &ShareLinkResult{ShareCode: "sw3x", ReceiveCode: "0000", ShareURL: "https://115cdn.com/s/sw3x?password=0000"}, nil
}
func (f *fakeRelayWorker) CancelShareLink(_ context.Context, _ string) error {
	f.calls++
	f.shareCanceled = true
	return nil
}
func (f *fakeRelayWorker) DeleteFiles(_ context.Context, _ string, _ []string) error {
	f.calls++
	f.deleted = true
	return nil
}

type fakeRelayPrimary struct {
	configured bool
	dryRun     bool
	calls      int
	listFn     func(ctx context.Context, cid string, limit int) ([]FileEntry, error)
}

func (f *fakeRelayPrimary) Configured() bool { return f.configured }
func (f *fakeRelayPrimary) DryRun() bool     { return f.dryRun }
func (f *fakeRelayPrimary) ListFiles(ctx context.Context, cid string, limit int) ([]FileEntry, error) {
	f.calls++
	if f.listFn != nil {
		return f.listFn(ctx, cid, limit)
	}
	return nil, nil
}
func (f *fakeRelayPrimary) TransferShare(_ context.Context, req TransferShareRequest) (*TransferShareResult, error) {
	f.calls++
	return &TransferShareResult{OK: true, Confirmed: true, ShareCode: req.ShareCode, TargetCID: req.TargetCID}, nil
}

func TestRelayOfflineToPrimary_TimeoutReturnsPendingWithoutDeletingTempFolder(t *testing.T) {
	primary := &fakeRelayPrimary{configured: true}
	relay := &fakeRelayWorker{configured: true, waitCompleted: false}

	res, err := RelayOfflineToPrimary(context.Background(), RelayOfflineRequest{
		PrimaryClient:    primary,
		RelayClient:      relay,
		MagnetURL:        "magnet:?xt=urn:btih:33445566778899001122aabbccddeeff00112233",
		PrimaryTargetCID: "5001",
		PollTimeout:      50 * time.Millisecond,
		SettleDelay:      -1,
	})
	if err != nil {
		t.Fatalf("expected nil error on pending timeout, got %v", err)
	}
	if !res.OK || !res.Relayed || !res.Pending {
		t.Fatalf("expected OK=true Relayed=true Pending=true, got %+v", res)
	}
	if res.Message != relayPendingMessage {
		t.Fatalf("unexpected pending message: %q", res.Message)
	}
	if relay.deleted {
		t.Fatalf("temp folder MUST NOT be deleted when task is still downloading")
	}
	if relay.shareCreated || primary.calls > 0 {
		t.Fatalf("must not create share or call primary ReceiveShare when task is still downloading")
	}
}

func TestRelayOfflineToPrimary_DryRunZeroOutboundCalls(t *testing.T) {
	primary := &fakeRelayPrimary{configured: true}
	relay := &fakeRelayWorker{configured: true}

	res, err := RelayOfflineToPrimary(context.Background(), RelayOfflineRequest{
		PrimaryClient:    primary,
		RelayClient:      relay,
		MagnetURL:        "magnet:?xt=urn:btih:44556677889900112233aabbccddeeff00112233",
		PrimaryTargetCID: "5001",
		DryRun:           true,
	})
	if err != nil {
		t.Fatalf("dry-run RelayOfflineToPrimary failed: %v", err)
	}
	if !res.OK || !res.DryRun || !res.Relayed {
		t.Fatalf("unexpected dry-run result: %+v", res)
	}
	if primary.calls != 0 || relay.calls != 0 {
		t.Fatalf("expected zero outbound calls in dry-run, got primary=%d relay=%d", primary.calls, relay.calls)
	}
}

func TestRelayOfflineToPrimary_Snapshot4100021RetriesThenSucceeds_NoRiskTrip(t *testing.T) {
	const hash = "55667788990011223344aabbccddeeff00112233"
	magnet := "magnet:?xt=urn:btih:" + hash

	var receiveAttempts atomic.Int32
	primarySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/files":
			if receiveAttempts.Load() < 3 {
				_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "data": []any{}})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": true,
				"data":  []map[string]any{{"fid": "888010", "cid": "3001", "pid": "3001", "n": "SeoulStation.mkv"}},
			})
			return
		case "/share/receive":
			n := receiveAttempts.Add(1)
			if n <= 2 {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"state": false,
					"errno": 4100021,
					"error": "正在生成文件快照",
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "message": "received"})
			return
		}
		http.NotFound(w, r)
	}))
	defer primarySrv.Close()

	var shareRevoked atomic.Bool
	var relayDeletedPID, relayDeletedFID string
	relaySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		switch {
		case r.URL.Path == "/files" && r.Method == http.MethodGet:
			if r.URL.Query().Get("cid") == "0" {
				_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "data": []map[string]any{{"cid": "9001", "pid": "0", "n": "临时离线中转"}}})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "data": []map[string]any{{"fid": "777010", "cid": "9002", "pid": "9002", "n": "SeoulStation.mkv"}}})
		case r.URL.Path == "/files/add":
			_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "cid": "9002"})
		case r.URL.Path == "/" && r.URL.Query().Get("ac") == "space":
			_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "sign": "s", "time": "1"})
		case r.URL.Path == "/web/lixian/" && r.URL.Query().Get("ac") == "add_task_url":
			_ = json.NewEncoder(w).Encode(map[string]any{"state": true})
		case r.URL.Path == "/web/lixian/" && r.URL.Query().Get("ac") == "task_lists":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": true,
				"tasks": []map[string]any{{"info_hash": hash, "url": magnet, "status": 2, "percentDone": 100}},
			})
		case r.URL.Path == "/share/send":
			_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "data": map[string]any{"share_code": "sw3snap", "receive_code": "ab12"}})
		case r.URL.Path == "/share/updateshare":
			shareRevoked.Store(true)
			_ = json.NewEncoder(w).Encode(map[string]any{"state": true})
		case r.URL.Path == "/rb/delete":
			relayDeletedPID = r.Form.Get("pid")
			relayDeletedFID = r.Form.Get("fid[0]")
			_ = json.NewEncoder(w).Encode(map[string]any{"state": true})
		default:
			http.NotFound(w, r)
		}
	}))
	defer relaySrv.Close()

	primaryThrottle := fastTestThrottle()
	primaryClient, _ := NewClientWithOptions(Options{Cookie: "UID=1_A_1", BaseURL: primarySrv.URL, OfflineBaseURL: primarySrv.URL, Throttle: primaryThrottle})
	relayClient, _ := NewClientWithOptions(Options{Cookie: "UID=2_A_1", BaseURL: relaySrv.URL, OfflineBaseURL: relaySrv.URL, Throttle: fastTestThrottle()})

	res, err := RelayOfflineToPrimary(context.Background(), RelayOfflineRequest{
		PrimaryClient:              primaryClient,
		RelayClient:                relayClient,
		MagnetURL:                  magnet,
		PrimaryTargetCID:           "3001",
		PollTimeout:                2 * time.Second,
		SettleDelay:                -1,
		ShareSettleDelay:           time.Millisecond,
		ReceiveSnapshotRetryDelays: []time.Duration{time.Millisecond, time.Millisecond, time.Millisecond},
		ReceiveVerifyInterval:      time.Millisecond,
		ReceiveVerifyTimeout:       500 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("expected relay to succeed on 3rd ReceiveShare attempt, got %v", err)
	}
	if !res.OK || !res.Relayed || res.Pending {
		t.Fatalf("unexpected relay result: %+v", res)
	}
	if receiveAttempts.Load() != 3 {
		t.Fatalf("ReceiveShare attempts = %d, want 3", receiveAttempts.Load())
	}
	if !shareRevoked.Load() {
		t.Fatalf("expected temporary share to be revoked after success")
	}
	if relayDeletedPID != "9001" || relayDeletedFID != "9002" {
		t.Fatalf("expected relay temp folder 9002 under 9001 deleted, got pid=%q fid=%q", relayDeletedPID, relayDeletedFID)
	}
	stats := primaryThrottle.Snapshot()
	if stats.State == throttle.StateCircuitOpen || stats.TotalTrips != 0 || stats.ConsecutiveRateLimits != 0 {
		t.Fatalf("errno=4100021 MUST NOT trip risk circuit breaker: stats=%+v", stats)
	}
}

func TestRelayOfflineToPrimary_Snapshot4100021Exhausted_RevokesSharePreservesTempDir(t *testing.T) {
	const hash = "66778899001122334455aabbccddeeff00112233"
	magnet := "magnet:?xt=urn:btih:" + hash

	var receiveAttempts atomic.Int32
	primarySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/files":
			_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "data": []any{}})
			return
		case "/share/receive":
			receiveAttempts.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": false,
				"errno": 4100021,
				"error": "正在生成文件快照",
			})
			return
		}
		http.NotFound(w, r)
	}))
	defer primarySrv.Close()

	var shareRevoked atomic.Bool
	var tempDeleted atomic.Bool
	relaySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		switch {
		case r.URL.Path == "/files" && r.Method == http.MethodGet:
			if r.URL.Query().Get("cid") == "0" {
				_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "data": []map[string]any{{"cid": "9001", "pid": "0", "n": "临时离线中转"}}})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "data": []map[string]any{{"fid": "777011", "cid": "9002", "pid": "9002", "n": "SeoulStation.mkv"}}})
		case r.URL.Path == "/files/add":
			_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "cid": "9002"})
		case r.URL.Path == "/" && r.URL.Query().Get("ac") == "space":
			_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "sign": "s", "time": "1"})
		case r.URL.Path == "/web/lixian/" && r.URL.Query().Get("ac") == "add_task_url":
			_ = json.NewEncoder(w).Encode(map[string]any{"state": true})
		case r.URL.Path == "/web/lixian/" && r.URL.Query().Get("ac") == "task_lists":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": true,
				"tasks": []map[string]any{{"info_hash": hash, "url": magnet, "status": 2, "percentDone": 100}},
			})
		case r.URL.Path == "/share/send":
			_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "data": map[string]any{"share_code": "sw3snapfail", "receive_code": "cd34"}})
		case r.URL.Path == "/share/updateshare":
			shareRevoked.Store(true)
			_ = json.NewEncoder(w).Encode(map[string]any{"state": true})
		case r.URL.Path == "/rb/delete":
			tempDeleted.Store(true)
			_ = json.NewEncoder(w).Encode(map[string]any{"state": true})
		default:
			http.NotFound(w, r)
		}
	}))
	defer relaySrv.Close()

	primaryThrottle := fastTestThrottle()
	primaryClient, _ := NewClientWithOptions(Options{Cookie: "UID=1_A_1", BaseURL: primarySrv.URL, OfflineBaseURL: primarySrv.URL, Throttle: primaryThrottle})
	relayClient, _ := NewClientWithOptions(Options{Cookie: "UID=2_A_1", BaseURL: relaySrv.URL, OfflineBaseURL: relaySrv.URL, Throttle: fastTestThrottle()})

	retryDelays := []time.Duration{time.Millisecond, time.Millisecond, time.Millisecond, time.Millisecond, time.Millisecond, time.Millisecond}
	_, err := RelayOfflineToPrimary(context.Background(), RelayOfflineRequest{
		PrimaryClient:              primaryClient,
		RelayClient:                relayClient,
		MagnetURL:                  magnet,
		PrimaryTargetCID:           "3001",
		PollTimeout:                2 * time.Second,
		SettleDelay:                -1,
		ShareSettleDelay:           time.Millisecond,
		ReceiveSnapshotRetryDelays: retryDelays,
	})
	if err == nil {
		t.Fatalf("expected error when all ReceiveShare retries return 4100021")
	}
	if !strings.Contains(err.Error(), "4100021") {
		t.Fatalf("expected error to mention 4100021, got %v", err)
	}
	if want := int32(len(retryDelays) + 1); receiveAttempts.Load() != want {
		t.Fatalf("ReceiveShare attempts = %d, want %d (initial + %d retries)", receiveAttempts.Load(), want, len(retryDelays))
	}
	if !shareRevoked.Load() {
		t.Fatalf("expected temporary share to be revoked after retries exhausted")
	}
	if tempDeleted.Load() {
		t.Fatalf("relay temp folder MUST NOT be deleted when ReceiveShare fails after retries")
	}
	stats := primaryThrottle.Snapshot()
	if stats.State == throttle.StateCircuitOpen || stats.TotalTrips != 0 || stats.ConsecutiveRateLimits != 0 {
		t.Fatalf("errno=4100021 MUST NOT trip risk circuit breaker: stats=%+v", stats)
	}
}

func TestRelayOfflineToPrimary_VerifyMaterializedAfterDelayedPolls(t *testing.T) {
	var postReceivePolls atomic.Int32
	var received atomic.Bool
	relay := &fakeRelayWorker{configured: true, waitCompleted: true}

	primary := &fakeRelayPrimary{
		configured: true,
		listFn: func(_ context.Context, cid string, _ int) ([]FileEntry, error) {
			if !received.Load() {
				// Pre-receive snapshot: target folder is empty.
				return nil, nil
			}
			poll := postReceivePolls.Add(1)
			if relay.shareCanceled || relay.deleted {
				t.Errorf("cleanup ran prematurely on post-receive poll #%d (shareCanceled=%v deleted=%v)", poll, relay.shareCanceled, relay.deleted)
			}
			// Return empty on first 2 post-receive polls, then materialize new file on 3rd poll.
			if poll < 3 {
				return nil, nil
			}
			return []FileEntry{{FileID: "primary-fid-1", CID: cid, Name: "Upgraded.2160p.mkv"}}, nil
		},
	}

	// Wrap primary to flip `received` flag when TransferShare runs.
	wrappedPrimary := &relayVerifyTrackingPrimary{
		fakeRelayPrimary: primary,
		onTransfer:       func() { received.Store(true) },
	}

	res, err := RelayOfflineToPrimary(context.Background(), RelayOfflineRequest{
		PrimaryClient:         wrappedPrimary,
		RelayClient:           relay,
		MagnetURL:             "magnet:?xt=urn:btih:77889900112233445566aabbccddeeff00112233",
		PrimaryTargetCID:      "9901",
		PollTimeout:           2 * time.Second,
		SettleDelay:           -1,
		ShareSettleDelay:      -1,
		ReceiveVerifyInterval: time.Millisecond,
		ReceiveVerifyTimeout:  200 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("expected success after 3rd verification poll, got %v", err)
	}
	if !res.OK || !res.Relayed || res.Pending {
		t.Fatalf("unexpected result: %+v", res)
	}
	if got := postReceivePolls.Load(); got != 3 {
		t.Fatalf("post-receive polls = %d, want 3", got)
	}
	if !relay.shareCanceled || !relay.deleted {
		t.Fatalf("expected share revoked and relay temp folder deleted after materialization, got shareCanceled=%v deleted=%v", relay.shareCanceled, relay.deleted)
	}
}

func TestRelayOfflineToPrimary_VerifyTimeoutPreservesShareAndTempFolder(t *testing.T) {
	var postReceivePolls atomic.Int32
	var received atomic.Bool
	relay := &fakeRelayWorker{configured: true, waitCompleted: true}

	primary := &fakeRelayPrimary{
		configured: true,
		listFn: func(_ context.Context, _ string, _ int) ([]FileEntry, error) {
			if received.Load() {
				postReceivePolls.Add(1)
			}
			// Always empty -> simulates slow/stalled async copy past verification timeout.
			return nil, nil
		},
	}
	wrappedPrimary := &relayVerifyTrackingPrimary{
		fakeRelayPrimary: primary,
		onTransfer:       func() { received.Store(true) },
	}

	_, err := RelayOfflineToPrimary(context.Background(), RelayOfflineRequest{
		PrimaryClient:         wrappedPrimary,
		RelayClient:           relay,
		MagnetURL:             "magnet:?xt=urn:btih:88990011223344556677aabbccddeeff00112233",
		PrimaryTargetCID:      "9902",
		PollTimeout:           2 * time.Second,
		SettleDelay:           -1,
		ShareSettleDelay:      -1,
		ReceiveVerifyInterval: time.Millisecond,
		ReceiveVerifyTimeout:  25 * time.Millisecond,
	})
	if err == nil {
		t.Fatalf("expected relay_receive_unverified error on verification timeout")
	}
	if !errors.Is(err, ErrRelayReceiveUnverified) || !strings.Contains(err.Error(), "relay_receive_unverified") {
		t.Fatalf("expected ErrRelayReceiveUnverified, got %v", err)
	}
	if postReceivePolls.Load() < 2 {
		t.Fatalf("expected multiple verification polls before timeout, got %d", postReceivePolls.Load())
	}
	if relay.deleted {
		t.Fatalf("relay temp folder MUST NOT be deleted when primary target remains empty after timeout")
	}
	if relay.shareCanceled {
		t.Fatalf("relay temporary share MUST NOT be revoked when async copy is still unverified")
	}
}

type relayVerifyTrackingPrimary struct {
	*fakeRelayPrimary
	onTransfer func()
}

func (p *relayVerifyTrackingPrimary) TransferShare(ctx context.Context, req TransferShareRequest) (*TransferShareResult, error) {
	if p.onTransfer != nil {
		p.onTransfer()
	}
	return p.fakeRelayPrimary.TransferShare(ctx, req)
}

func TestRelayOfflineToPrimary_PreSnapshotFailurePreservesShareAndTempFolder(t *testing.T) {
	var listCalls atomic.Int32
	var received atomic.Bool
	relay := &fakeRelayWorker{configured: true, waitCompleted: true}

	primary := &fakeRelayPrimary{
		configured: true,
		listFn: func(_ context.Context, cid string, _ int) ([]FileEntry, error) {
			listCalls.Add(1)
			if !received.Load() {
				// Simulate transient error during pre-receive snapshot (both initial and retry).
				return nil, errors.New("temporary 115 list error")
			}
			// Target folder already has a pre-existing file; must NOT be misclassified as newly received.
			return []FileEntry{{FileID: "existing-fid-1", CID: cid, Name: "PreExisting.mkv"}}, nil
		},
	}
	wrappedPrimary := &relayVerifyTrackingPrimary{
		fakeRelayPrimary: primary,
		onTransfer:       func() { received.Store(true) },
	}

	_, err := RelayOfflineToPrimary(context.Background(), RelayOfflineRequest{
		PrimaryClient:         wrappedPrimary,
		RelayClient:           relay,
		MagnetURL:             "magnet:?xt=urn:btih:99001122334455667788aabbccddeeff00112233",
		PrimaryTargetCID:      "9903",
		PollTimeout:           2 * time.Second,
		SettleDelay:           -1,
		ShareSettleDelay:      -1,
		ReceiveVerifyInterval: time.Millisecond,
		ReceiveVerifyTimeout:  50 * time.Millisecond,
	})
	if !errors.Is(err, ErrRelayReceiveUnverified) {
		t.Fatalf("expected ErrRelayReceiveUnverified when pre-snapshot fails, got %v", err)
	}
	if listCalls.Load() != 2 {
		t.Fatalf("expected 2 pre-snapshot attempts (initial + 1 retry), got %d", listCalls.Load())
	}
	if relay.deleted {
		t.Fatalf("relay temp folder MUST NOT be deleted when pre-snapshot failed")
	}
	if relay.shareCanceled {
		t.Fatalf("relay temporary share MUST NOT be revoked when pre-snapshot failed")
	}
}

func TestRelayOfflineToPrimary_TruncatedPreSnapshotRejectsShiftedOldEntry(t *testing.T) {
	// Populate primaryTargetCID with relayReceiveVerifyListLimit + 1 pre-existing folders
	// so pre-receive snapshot is truncated at relayReceiveVerifyListLimit (1150).
	preExisting := make([]FileEntry, relayReceiveVerifyListLimit+1)
	for i := range preExisting {
		preExisting[i] = FileEntry{
			CID:   fmt.Sprintf("old-dir-%d", i),
			Name:  fmt.Sprintf("Existing_Folder_%04d", i),
			IsDir: true,
		}
	}

	var received atomic.Bool
	var postPolls atomic.Int32
	relay := &fakeRelayWorker{configured: true, waitCompleted: true} // shares "movie.mkv"

	primary := &fakeRelayPrimary{
		configured: true,
		listFn: func(_ context.Context, cid string, limit int) ([]FileEntry, error) {
			if limit < relayReceiveVerifyListLimit {
				t.Errorf("expected verify limit >= %d, got %d", relayReceiveVerifyListLimit, limit)
			}
			if !received.Load() {
				// Pre-snapshot sees first 1150 items [0..1149]; item #1150 is truncated.
				return append([]FileEntry(nil), preExisting[:limit]...), nil
			}
			poll := postPolls.Add(1)
			if relay.shareCanceled || relay.deleted {
				t.Errorf("cleanup ran prematurely on poll #%d", poll)
			}
			if poll <= 2 {
				// Simulate MoviePilot moving item #0 out while async /share/receive is still running:
				// old tail item #1150 shifts into view, MUST NOT be mistaken for newly received file!
				return append([]FileEntry(nil), preExisting[1:limit+1]...), nil
			}
			// On poll #3, actual shared file (with 115 duplicate suffix "movie(1).mkv") materializes.
			out := make([]FileEntry, 0, limit)
			out = append(out, FileEntry{FileID: "new-fid-999", CID: cid, Name: "movie(1).mkv"})
			out = append(out, preExisting[1:limit]...)
			return out, nil
		},
	}
	wrappedPrimary := &relayVerifyTrackingPrimary{
		fakeRelayPrimary: primary,
		onTransfer:       func() { received.Store(true) },
	}

	res, err := RelayOfflineToPrimary(context.Background(), RelayOfflineRequest{
		PrimaryClient:         wrappedPrimary,
		RelayClient:           relay,
		MagnetURL:             "magnet:?xt=urn:btih:aa001122334455667788aabbccddeeff00112233",
		PrimaryTargetCID:      "9904",
		PollTimeout:           2 * time.Second,
		SettleDelay:           -1,
		ShareSettleDelay:      -1,
		ReceiveVerifyInterval: time.Millisecond,
		ReceiveVerifyTimeout:  250 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("expected relay success after poll #3 materialized movie(1).mkv, got %v", err)
	}
	if !res.OK || !res.Relayed {
		t.Fatalf("unexpected result: %+v", res)
	}
	if got := postPolls.Load(); got != 3 {
		t.Fatalf("expected shifted old entries on polls #1-#2 to be ignored until poll #3, got %d polls", got)
	}
	if !relay.shareCanceled || !relay.deleted {
		t.Fatalf("expected cleanup after poll #3 verified movie(1).mkv")
	}
}
