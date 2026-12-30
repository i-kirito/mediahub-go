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
	configured         bool
	dryRun             bool
	waitCompleted      bool
	waitTask           *OfflineTask
	waitErr            error
	createErr          error
	listOfflineTasksFn func(ctx context.Context, page int) ([]OfflineTask, error)
	foldersFn          func(cid string) ([]Folder, error)
	filesFn            func(cid string, limit int) ([]FileEntry, error)
	sharedFileIDs      []string
	deletedIDs         []string
	deleted            bool
	shareCreated       bool
	shareCanceled      bool
	waitCalls          int
	calls              int
}

func (f *fakeRelayWorker) Configured() bool { return f.configured }
func (f *fakeRelayWorker) DryRun() bool     { return f.dryRun }
func (f *fakeRelayWorker) ListFolders(_ context.Context, cid string) ([]Folder, error) {
	f.calls++
	if f.foldersFn != nil {
		return f.foldersFn(cid)
	}
	return []Folder{{CID: "9001", ParentCID: "0", Name: "临时离线中转"}}, nil
}
func (f *fakeRelayWorker) ListFiles(_ context.Context, cid string, limit int) ([]FileEntry, error) {
	f.calls++
	if f.filesFn != nil {
		return f.filesFn(cid, limit)
	}
	return []FileEntry{{FileID: "f1", Name: "movie.mkv"}}, nil
}
func (f *fakeRelayWorker) CreateFolder(_ context.Context, _, _ string) (string, error) {
	f.calls++
	return "9002", nil
}
func (f *fakeRelayWorker) CreateOfflineTask(_ context.Context, req OfflineTaskRequest) (*OfflineTaskResult, error) {
	f.calls++
	if f.createErr != nil {
		return nil, f.createErr
	}
	return &OfflineTaskResult{OK: true, URL: req.URL, TargetCID: req.TargetCID}, nil
}
func (f *fakeRelayWorker) ListOfflineTasks(ctx context.Context, page int) ([]OfflineTask, error) {
	f.calls++
	if f.listOfflineTasksFn != nil {
		return f.listOfflineTasksFn(ctx, page)
	}
	if page == 1 && f.waitTask != nil {
		return []OfflineTask{*f.waitTask}, nil
	}
	return nil, nil
}
func (f *fakeRelayWorker) WaitOfflineTask(_ context.Context, _ string, _ time.Duration) (*OfflineTask, bool, error) {
	f.calls++
	f.waitCalls++
	if f.waitTask != nil {
		return f.waitTask, f.waitCompleted, f.waitErr
	}
	return &OfflineTask{Status: 1, PercentDone: 42}, f.waitCompleted, f.waitErr
}
func (f *fakeRelayWorker) CreateShareLink(_ context.Context, fileIDs []string, _ int) (*ShareLinkResult, error) {
	f.calls++
	f.shareCreated = true
	f.sharedFileIDs = append([]string(nil), fileIDs...)
	return &ShareLinkResult{ShareCode: "sw3x", ReceiveCode: "0000", ShareURL: "https://115cdn.com/s/sw3x?password=0000"}, nil
}
func (f *fakeRelayWorker) CancelShareLink(_ context.Context, _ string) error {
	f.calls++
	f.shareCanceled = true
	return nil
}
func (f *fakeRelayWorker) DeleteFiles(_ context.Context, _ string, fileIDs []string) error {
	f.calls++
	f.deleted = true
	f.deletedIDs = append(f.deletedIDs, fileIDs...)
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

func TestRelayOfflineToPrimary_ReusesExistingCompletedTaskInRelayTempSubfolder(t *testing.T) {
	var received atomic.Bool
	relay := &fakeRelayWorker{
		configured:    true,
		createErr:     ErrOfflineTaskAlreadyExists,
		waitCompleted: true,
		waitTask: &OfflineTask{
			InfoHash:    "bb001122334455667788aabbccddeeff00112233",
			Status:      2,
			PercentDone: 100,
			Name:        "Episode.155.mkv",
			TargetCID:   "9055",
		},
		foldersFn: func(cid string) ([]Folder, error) {
			switch cid {
			case "0":
				return []Folder{{CID: "9001", ParentCID: "0", Name: "临时离线中转"}}, nil
			case "9001":
				return []Folder{{CID: "9055", ParentCID: "9001", Name: "orphan_task_155"}}, nil
			default:
				return nil, nil
			}
		},
		filesFn: func(cid string, _ int) ([]FileEntry, error) {
			if cid == "9055" {
				return []FileEntry{{FileID: "fid-ep155", Name: "Episode.155.mkv"}}, nil
			}
			return nil, nil
		},
	}
	primary := &fakeRelayPrimary{
		configured: true,
		listFn: func(_ context.Context, cid string, _ int) ([]FileEntry, error) {
			if !received.Load() {
				return nil, nil
			}
			return []FileEntry{{FileID: "prim-155", CID: cid, Name: "Episode.155.mkv"}}, nil
		},
	}
	wrappedPrimary := &relayVerifyTrackingPrimary{
		fakeRelayPrimary: primary,
		onTransfer:       func() { received.Store(true) },
	}

	res, err := RelayOfflineToPrimary(context.Background(), RelayOfflineRequest{
		PrimaryClient:         wrappedPrimary,
		RelayClient:           relay,
		MagnetURL:             "magnet:?xt=urn:btih:bb001122334455667788aabbccddeeff00112233",
		PrimaryTargetCID:      "9910",
		PollTimeout:           2 * time.Second,
		SettleDelay:           -1,
		ShareSettleDelay:      -1,
		ReceiveVerifyInterval: time.Millisecond,
		ReceiveVerifyTimeout:  200 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("expected existing task in relay temp subfolder to be reused cleanly, got %v", err)
	}
	if !res.OK || !res.Relayed || res.Pending {
		t.Fatalf("unexpected result: %+v", res)
	}
	if len(relay.sharedFileIDs) != 1 || relay.sharedFileIDs[0] != "fid-ep155" {
		t.Fatalf("sharedFileIDs = %v, want [fid-ep155]", relay.sharedFileIDs)
	}
	if !relay.shareCanceled {
		t.Fatalf("expected temporary share to be revoked")
	}
	if len(relay.deletedIDs) != 2 || relay.deletedIDs[0] != "9002" || relay.deletedIDs[1] != "9055" {
		t.Fatalf("deletedIDs = %v, want [9002 9055] (new empty temp folder then orphaned temp subfolder)", relay.deletedIDs)
	}
}

func TestRelayOfflineToPrimary_ReusesExistingTaskOutsideTempRootNeverDeletesFolder(t *testing.T) {
	var received atomic.Bool
	relay := &fakeRelayWorker{
		configured:    true,
		createErr:     ErrOfflineTaskAlreadyExists,
		waitCompleted: true,
		waitTask: &OfflineTask{
			InfoHash:    "cc001122334455667788aabbccddeeff00112233",
			Status:      2,
			PercentDone: 100,
			Name:        "Episode.155.mkv",
			TargetCID:   "7777",
		},
		foldersFn: func(cid string) ([]Folder, error) {
			switch cid {
			case "0":
				return []Folder{{CID: "9001", ParentCID: "0", Name: "临时离线中转"}}, nil
			case "9001":
				return []Folder{{CID: "9099", ParentCID: "9001", Name: "other_temp"}}, nil
			default:
				return nil, nil
			}
		},
		filesFn: func(cid string, _ int) ([]FileEntry, error) {
			if cid == "7777" {
				return []FileEntry{
					{FileID: "sibling-1", Name: "KeepMe.mkv"},
					{FileID: "target-155", Name: "episode.155.mkv"},
				}, nil
			}
			return nil, nil
		},
	}
	primary := &fakeRelayPrimary{
		configured: true,
		listFn: func(_ context.Context, cid string, _ int) ([]FileEntry, error) {
			if !received.Load() {
				return nil, nil
			}
			return []FileEntry{{FileID: "prim-target-155", CID: cid, Name: "episode.155.mkv"}}, nil
		},
	}
	wrappedPrimary := &relayVerifyTrackingPrimary{
		fakeRelayPrimary: primary,
		onTransfer:       func() { received.Store(true) },
	}

	res, err := RelayOfflineToPrimary(context.Background(), RelayOfflineRequest{
		PrimaryClient:         wrappedPrimary,
		RelayClient:           relay,
		MagnetURL:             "magnet:?xt=urn:btih:cc001122334455667788aabbccddeeff00112233",
		PrimaryTargetCID:      "9911",
		PollTimeout:           2 * time.Second,
		SettleDelay:           -1,
		ShareSettleDelay:      -1,
		ReceiveVerifyInterval: time.Millisecond,
		ReceiveVerifyTimeout:  200 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("expected existing task outside temp root to succeed without deleting folder, got %v", err)
	}
	if !res.OK || !res.Relayed || res.Pending {
		t.Fatalf("unexpected result: %+v", res)
	}
	if len(relay.sharedFileIDs) != 1 || relay.sharedFileIDs[0] != "target-155" {
		t.Fatalf("expected only matched file to be shared, got %v", relay.sharedFileIDs)
	}
	if len(relay.deletedIDs) != 1 || relay.deletedIDs[0] != "9002" {
		t.Fatalf("MUST only delete newly created empty temp folder 9002, never 7777 or siblings; got %v", relay.deletedIDs)
	}
}

func TestRelayOfflineToPrimary_ReusesExistingPendingTaskReturnsPending(t *testing.T) {
	primary := &fakeRelayPrimary{configured: true}
	relay := &fakeRelayWorker{
		configured:    true,
		createErr:     ErrOfflineTaskAlreadyExists,
		waitCompleted: false,
		waitTask: &OfflineTask{
			InfoHash:    "dd001122334455667788aabbccddeeff00112233",
			Status:      1,
			PercentDone: 60,
			TargetCID:   "9056",
			Name:        "Episode.155.mkv",
		},
	}

	res, err := RelayOfflineToPrimary(context.Background(), RelayOfflineRequest{
		PrimaryClient:    primary,
		RelayClient:      relay,
		MagnetURL:        "magnet:?xt=urn:btih:dd001122334455667788aabbccddeeff00112233",
		PrimaryTargetCID: "9912",
		PollTimeout:      50 * time.Millisecond,
		SettleDelay:      -1,
	})
	if err != nil {
		t.Fatalf("expected nil error for pending reused task, got %v", err)
	}
	if !res.OK || !res.Relayed || !res.Pending {
		t.Fatalf("expected pending result, got %+v", res)
	}
	if relay.waitCalls != 1 {
		t.Fatalf("expected WaitOfflineTask called once for in-progress task, got %d", relay.waitCalls)
	}
	if relay.shareCreated || primary.calls > 0 {
		t.Fatalf("must not share or call primary when reused task is still pending")
	}
	if len(relay.deletedIDs) != 1 || relay.deletedIDs[0] != "9002" {
		t.Fatalf("expected only newly created empty folder 9002 deleted, got %v", relay.deletedIDs)
	}
}

func TestRelayOfflineToPrimary_ReusesExistingFailedTaskReturnsError(t *testing.T) {
	primary := &fakeRelayPrimary{configured: true}
	relay := &fakeRelayWorker{
		configured:    true,
		createErr:     ErrOfflineTaskAlreadyExists,
		waitCompleted: false,
		waitTask: &OfflineTask{
			InfoHash:  "ee001122334455667788aabbccddeeff00112233",
			Status:    -1,
			Name:      "Episode.155.mkv",
			TargetCID: "9057",
		},
		waitErr: errors.New("cloud115: relay offline task failed (status=-1, name=Episode.155.mkv)"),
	}

	_, err := RelayOfflineToPrimary(context.Background(), RelayOfflineRequest{
		PrimaryClient:    primary,
		RelayClient:      relay,
		MagnetURL:        "magnet:?xt=urn:btih:ee001122334455667788aabbccddeeff00112233",
		PrimaryTargetCID: "9913",
		PollTimeout:      50 * time.Millisecond,
		SettleDelay:      -1,
	})
	if err == nil || !strings.Contains(err.Error(), "status=-1") {
		t.Fatalf("expected clear failed existing task error with status=-1, got %v", err)
	}
	if len(relay.deletedIDs) != 1 || relay.deletedIDs[0] != "9002" {
		t.Fatalf("must not delete pre-existing folder 9057 on failure; got deletedIDs=%v", relay.deletedIDs)
	}
}

func TestRelayOfflineToPrimary_ReusesExistingTaskMissingFilesReturnsError(t *testing.T) {
	primary := &fakeRelayPrimary{configured: true}
	relay := &fakeRelayWorker{
		configured:    true,
		createErr:     ErrOfflineTaskAlreadyExists,
		waitCompleted: true,
		waitTask: &OfflineTask{
			InfoHash:    "ff001122334455667788aabbccddeeff00112233",
			Status:      2,
			PercentDone: 100,
			Name:        "Deleted.Episode.155.mkv",
			TargetCID:   "7778",
			FileID:      "",
		},
		foldersFn: func(cid string) ([]Folder, error) {
			if cid == "0" {
				return []Folder{{CID: "9001", ParentCID: "0", Name: "临时离线中转"}}, nil
			}
			return nil, nil
		},
		filesFn: func(_ string, _ int) ([]FileEntry, error) {
			return []FileEntry{{FileID: "other-1", Name: "Unrelated.mkv"}}, nil
		},
	}

	_, err := RelayOfflineToPrimary(context.Background(), RelayOfflineRequest{
		PrimaryClient:    primary,
		RelayClient:      relay,
		MagnetURL:        "magnet:?xt=urn:btih:ff001122334455667788aabbccddeeff00112233",
		PrimaryTargetCID: "9914",
		PollTimeout:      50 * time.Millisecond,
		SettleDelay:      -1,
	})
	if err == nil || !strings.Contains(err.Error(), "files not found") {
		t.Fatalf("expected files not found error, got %v", err)
	}
	if relay.shareCreated || primary.calls > 0 {
		t.Fatalf("must not share unrelated files or call primary when target files are missing")
	}
	if len(relay.deletedIDs) != 1 || relay.deletedIDs[0] != "9002" {
		t.Fatalf("must only delete newly created folder 9002, got %v", relay.deletedIDs)
	}
}

func TestWaitOfflineTask_FindsTaskOnPage2(t *testing.T) {
	const testCookie = "UID=987654_A1_1735000000; CID=secretcid99; SEID=secretseid99"
	const targetHash = "1234567890abcdef1234567890abcdef12345678"
	const otherHash = "fedcba0987654321fedcba0987654321fedcba09"

	var pagesHit []string
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		p := r.Form.Get("page")
		mu.Lock()
		pagesHit = append(pagesHit, p)
		mu.Unlock()
		switch p {
		case "1":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": true,
				"tasks": []map[string]any{
					{"info_hash": otherHash, "name": "Other.mkv", "status": 2, "percentDone": 100, "wp_path_id": "1001"},
				},
			})
		case "2":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": true,
				"tasks": []map[string]any{
					{"info_hash": targetHash, "name": "Episode.155.mkv", "status": 2, "percentDone": 100, "wp_path_id": "9055", "file_id": "fid-155"},
				},
			})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "tasks": []any{}})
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
	task, done, err := client.waitOfflineTaskWithInterval(context.Background(), "magnet:?xt=urn:btih:"+targetHash, 2*time.Second, 5*time.Millisecond)
	if err != nil || !done || task == nil || task.TargetCID != "9055" || task.FileID != "fid-155" {
		t.Fatalf("waitOfflineTaskWithInterval = (%+v, %v, %v), want page-2 completed task", task, done, err)
	}
	if len(pagesHit) != 2 || pagesHit[0] != "1" || pagesHit[1] != "2" {
		t.Fatalf("pagesHit = %v, want [1 2]", pagesHit)
	}

	// Server that ignores page param must stop after page 2 in every round (never requesting page 3).
	var repeatPages []string
	var repeatMu sync.Mutex
	repeatSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		repeatMu.Lock()
		repeatPages = append(repeatPages, r.Form.Get("page"))
		repeatMu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{
			"state": true,
			"tasks": []map[string]any{
				{"info_hash": otherHash, "name": "Other.mkv", "status": 2, "percentDone": 100, "wp_path_id": "1001"},
			},
		})
	}))
	defer repeatSrv.Close()
	repeatClient, err := NewClientWithOptions(Options{
		Cookie:         testCookie,
		BaseURL:        repeatSrv.URL,
		OfflineBaseURL: repeatSrv.URL,
		Throttle:       fastTestThrottle(),
	})
	if err != nil {
		t.Fatalf("NewClientWithOptions(repeat): %v", err)
	}
	_, done, err = repeatClient.waitOfflineTaskWithInterval(context.Background(), "magnet:?xt=urn:btih:"+targetHash, 10*time.Millisecond, 50*time.Millisecond)
	if err != nil || done {
		t.Fatalf("expected timeout without error for missing task, got (%v, %v)", done, err)
	}
	repeatMu.Lock()
	gotPages := append([]string(nil), repeatPages...)
	repeatMu.Unlock()
	if len(gotPages) < 2 || len(gotPages)%2 != 0 {
		t.Fatalf("expected repeat-page server to issue pairs of (page 1, page 2) per round, got %v", gotPages)
	}
	for i, pg := range gotPages {
		want := "1"
		if i%2 == 1 {
			want = "2"
		}
		if pg != want {
			t.Fatalf("repeatPages[%d] = %q, want %q (all=%v)", i, pg, want, gotPages)
		}
	}
}

func TestRelayOfflineToPrimary_ReusesExistingTaskInTempSubfolderWithSiblingsNeverDeletes(t *testing.T) {
	var received atomic.Bool
	const hash = "1111222233334444555566667777888899990001"
	relay := &fakeRelayWorker{
		configured:    true,
		createErr:     ErrOfflineTaskAlreadyExists,
		waitCompleted: true,
		waitTask: &OfflineTask{
			InfoHash:    strings.ToUpper(hash),
			Status:      2,
			PercentDone: 100,
			Name:        "Synthetic.Show.S01E01.mkv",
			TargetCID:   "9055",
			FileID:      "fid-target-01",
		},
		foldersFn: func(cid string) ([]Folder, error) {
			switch cid {
			case "0":
				return []Folder{{CID: "9001", ParentCID: "0", Name: "临时离线中转"}}, nil
			case "9001":
				return []Folder{{CID: "9055", ParentCID: "9001", Name: "shared_temp_bucket"}}, nil
			default:
				return nil, nil
			}
		},
		filesFn: func(cid string, _ int) ([]FileEntry, error) {
			if cid == "9055" {
				return []FileEntry{
					{FileID: "fid-sibling-file", CID: "9055", Name: "Keep.Sibling.mkv"},
					{CID: "cid-sibling-dir", ParentCID: "9055", Name: "KeepSiblingDir", IsDir: true},
					{FileID: "fid-target-01", CID: "9055", Name: "Synthetic.Show.S01E01.mkv"},
				}, nil
			}
			return nil, nil
		},
	}
	primary := &fakeRelayPrimary{
		configured: true,
		listFn: func(_ context.Context, cid string, _ int) ([]FileEntry, error) {
			if !received.Load() {
				return nil, nil
			}
			return []FileEntry{{FileID: "prim-01", CID: cid, Name: "Synthetic.Show.S01E01.mkv"}}, nil
		},
	}
	wrappedPrimary := &relayVerifyTrackingPrimary{
		fakeRelayPrimary: primary,
		onTransfer:       func() { received.Store(true) },
	}

	res, err := RelayOfflineToPrimary(context.Background(), RelayOfflineRequest{
		PrimaryClient:         wrappedPrimary,
		RelayClient:           relay,
		MagnetURL:             "magnet:?xt=urn:btih:" + hash,
		PrimaryTargetCID:      "9920",
		PollTimeout:           2 * time.Second,
		SettleDelay:           -1,
		ShareSettleDelay:      -1,
		ReceiveVerifyInterval: time.Millisecond,
		ReceiveVerifyTimeout:  200 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("expected transfer to succeed without deleting mixed temp subfolder, got %v", err)
	}
	if !res.OK || !res.Relayed || res.Pending {
		t.Fatalf("unexpected result: %+v", res)
	}
	if len(relay.sharedFileIDs) != 1 || relay.sharedFileIDs[0] != "fid-target-01" {
		t.Fatalf("MUST only share matched entry fid-target-01, never siblings; got %v", relay.sharedFileIDs)
	}
	if len(relay.deletedIDs) != 1 || relay.deletedIDs[0] != "9002" {
		t.Fatalf("MUST only delete newly created empty folder 9002, never mixed subfolder 9055 or siblings; got %v", relay.deletedIDs)
	}
}

func TestRelayOfflineToPrimary_ReusesExistingTaskInTempSubfolderMissingTargetNeverDeletesSiblings(t *testing.T) {
	const hash = "1111222233334444555566667777888899990002"
	primary := &fakeRelayPrimary{configured: true}
	relay := &fakeRelayWorker{
		configured: true,
		createErr:  ErrOfflineTaskAlreadyExists,
		waitTask: &OfflineTask{
			InfoHash:    hash,
			Status:      2,
			PercentDone: 100,
			Name:        "Missing.Show.S01E02.mkv",
			TargetCID:   "9055",
			FileID:      "fid-deleted-02",
		},
		foldersFn: func(cid string) ([]Folder, error) {
			switch cid {
			case "0":
				return []Folder{{CID: "9001", ParentCID: "0", Name: "临时离线中转"}}, nil
			case "9001":
				return []Folder{{CID: "9055", ParentCID: "9001", Name: "shared_temp_bucket"}}, nil
			default:
				return nil, nil
			}
		},
		filesFn: func(cid string, _ int) ([]FileEntry, error) {
			if cid == "9055" {
				return []FileEntry{
					{FileID: "fid-unrelated", CID: "9055", Name: "Unrelated.KeepMe.mkv"},
				}, nil
			}
			return nil, nil
		},
	}

	_, err := RelayOfflineToPrimary(context.Background(), RelayOfflineRequest{
		PrimaryClient:    primary,
		RelayClient:      relay,
		MagnetURL:        "magnet:?xt=urn:btih:" + hash,
		PrimaryTargetCID: "9921",
		PollTimeout:      50 * time.Millisecond,
		SettleDelay:      -1,
	})
	if err == nil || !strings.Contains(err.Error(), "files not found") {
		t.Fatalf("expected files not found error, got %v", err)
	}
	if relay.shareCreated || primary.calls > 0 {
		t.Fatalf("must not share unrelated sibling or call primary when target file is missing")
	}
	if len(relay.deletedIDs) != 1 || relay.deletedIDs[0] != "9002" {
		t.Fatalf("MUST only delete newly created folder 9002, never 9055 or siblings; got %v", relay.deletedIDs)
	}
}

func TestRelayOfflineToPrimary_ReusesExistingTaskTargetCIDBoundarySafety(t *testing.T) {
	cases := []struct {
		name           string
		targetCID      string
		fileID         string
		taskName       string
		entries        []FileEntry
		wantSharedID   string
		wantDeletedIDs []string
	}{
		{
			name:         "target_cid_equals_temp_root_never_deletes_temp_root",
			targetCID:    "9001",
			fileID:       "",
			taskName:     "Synthetic.Boundary.01.mkv",
			entries:      []FileEntry{{FileID: "fid-b1", CID: "9001", Name: "Synthetic.Boundary.01.mkv"}, {FileID: "fid-other", CID: "9001", Name: "Other.mkv"}},
			wantSharedID: "fid-b1",
		},
		{
			name:         "target_cid_empty_uses_file_id_directly",
			targetCID:    "",
			fileID:       "fid-b2",
			taskName:     "Synthetic.Boundary.02.mkv",
			wantSharedID: "fid-b2",
		},
		{
			name:         "target_cid_root_zero_uses_file_id_directly",
			targetCID:    "0",
			fileID:       "fid-b3",
			taskName:     "Synthetic.Boundary.03.mkv",
			wantSharedID: "fid-b3",
		},
		{
			name:      "file_id_prioritized_over_same_name_entry",
			targetCID: "7777",
			fileID:    "fid-exact",
			taskName:  "Synthetic.Boundary.04.mkv",
			entries: []FileEntry{
				{FileID: "fid-wrong", CID: "7777", Name: "Synthetic.Boundary.04.mkv"},
				{FileID: "fid-exact", CID: "7777", Name: "Synthetic.Boundary.04.Renamed.mkv"},
			},
			wantSharedID: "fid-exact",
		},
	}

	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var received atomic.Bool
			hash := fmt.Sprintf("222233334444555566667777888899990000000%d", i)
			relay := &fakeRelayWorker{
				configured: true,
				createErr:  ErrOfflineTaskAlreadyExists,
				waitTask: &OfflineTask{
					InfoHash:    hash,
					Status:      2,
					PercentDone: 100,
					Name:        tc.taskName,
					TargetCID:   tc.targetCID,
					FileID:      tc.fileID,
				},
				foldersFn: func(cid string) ([]Folder, error) {
					if cid == "0" {
						return []Folder{{CID: "9001", ParentCID: "0", Name: "临时离线中转"}}, nil
					}
					return nil, nil
				},
				filesFn: func(cid string, _ int) ([]FileEntry, error) {
					if cid == tc.targetCID {
						return tc.entries, nil
					}
					return nil, nil
				},
			}
			primary := &fakeRelayPrimary{
				configured: true,
				listFn: func(_ context.Context, cid string, _ int) ([]FileEntry, error) {
					if !received.Load() {
						return nil, nil
					}
					return []FileEntry{{FileID: "prim-b", CID: cid, Name: tc.taskName}}, nil
				},
			}
			wrappedPrimary := &relayVerifyTrackingPrimary{
				fakeRelayPrimary: primary,
				onTransfer:       func() { received.Store(true) },
			}

			res, err := RelayOfflineToPrimary(context.Background(), RelayOfflineRequest{
				PrimaryClient:         wrappedPrimary,
				RelayClient:           relay,
				MagnetURL:             "magnet:?xt=urn:btih:" + hash,
				PrimaryTargetCID:      "9930",
				PollTimeout:           2 * time.Second,
				SettleDelay:           -1,
				ShareSettleDelay:      -1,
				ReceiveVerifyInterval: time.Millisecond,
				ReceiveVerifyTimeout:  200 * time.Millisecond,
			})
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !res.OK || !res.Relayed || res.Pending {
				t.Fatalf("unexpected result: %+v", res)
			}
			if len(relay.sharedFileIDs) != 1 || relay.sharedFileIDs[0] != tc.wantSharedID {
				t.Fatalf("sharedFileIDs = %v, want [%s]", relay.sharedFileIDs, tc.wantSharedID)
			}
			if len(relay.deletedIDs) != 1 || relay.deletedIDs[0] != "9002" {
				t.Fatalf("MUST only delete newly created folder 9002, never %q or tempRoot; got %v", tc.targetCID, relay.deletedIDs)
			}
		})
	}
}

func TestRelayOfflineToPrimary_ReusesExistingTaskStaleFileIDNotMatchedByParentCID(t *testing.T) {
	const hash = "3333444455556666777788889999000011112222"
	primary := &fakeRelayPrimary{configured: true}
	relay := &fakeRelayWorker{
		configured: true,
		createErr:  ErrOfflineTaskAlreadyExists,
		waitTask: &OfflineTask{
			InfoHash:    hash,
			Status:      2,
			PercentDone: 100,
			Name:        "Deleted.Item.mkv",
			TargetCID:   "7779",
			// FileID equals parent TargetCID (or stale deleted ID); must NOT match unrelated file via entry.CID!
			FileID: "7779",
		},
		foldersFn: func(cid string) ([]Folder, error) {
			if cid == "0" {
				return []Folder{{CID: "9001", ParentCID: "0", Name: "临时离线中转"}}, nil
			}
			return nil, nil
		},
		filesFn: func(cid string, _ int) ([]FileEntry, error) {
			if cid == "7779" {
				return []FileEntry{
					{FileID: "fid-unrelated", CID: "7779", Name: "Unrelated.File.mkv"},
				}, nil
			}
			return nil, nil
		},
	}

	_, err := RelayOfflineToPrimary(context.Background(), RelayOfflineRequest{
		PrimaryClient:    primary,
		RelayClient:      relay,
		MagnetURL:        "magnet:?xt=urn:btih:" + hash,
		PrimaryTargetCID: "9931",
		PollTimeout:      50 * time.Millisecond,
		SettleDelay:      -1,
	})
	if err == nil || !strings.Contains(err.Error(), "files not found") {
		t.Fatalf("expected files not found error for stale FileID, got %v", err)
	}
	if relay.shareCreated || primary.calls > 0 {
		t.Fatalf("must not share unrelated file or stale FileID")
	}
	if len(relay.deletedIDs) != 1 || relay.deletedIDs[0] != "9002" {
		t.Fatalf("must only delete newly created folder 9002, got %v", relay.deletedIDs)
	}
}

func TestRelayOfflineToPrimary_ReusesExistingTaskNotFoundInFirst3PagesReturnsErrorAndCleansEmptyFolder(t *testing.T) {
	const hash = "4444555566667777888899990000111122223333"
	var pagesQueried []int
	primary := &fakeRelayPrimary{configured: true}
	relay := &fakeRelayWorker{
		configured: true,
		createErr:  ErrOfflineTaskAlreadyExists,
		listOfflineTasksFn: func(_ context.Context, page int) ([]OfflineTask, error) {
			pagesQueried = append(pagesQueried, page)
			return []OfflineTask{
				{InfoHash: fmt.Sprintf("aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa000%d", page), Name: fmt.Sprintf("Other_%d.mkv", page), Status: 2},
			}, nil
		},
	}

	start := time.Now()
	res, err := RelayOfflineToPrimary(context.Background(), RelayOfflineRequest{
		PrimaryClient:    primary,
		RelayClient:      relay,
		MagnetURL:        "magnet:?xt=urn:btih:" + hash,
		PrimaryTargetCID: "9932",
		PollTimeout:      5 * time.Second,
		SettleDelay:      -1,
	})
	if err == nil || !strings.Contains(err.Error(), "not found in first 3 pages") {
		t.Fatalf("expected clear not-found error, got res=%+v err=%v", res, err)
	}
	if time.Since(start) > time.Second {
		t.Fatalf("lookup should fail fast after 3 pages without waiting full PollTimeout")
	}
	if len(pagesQueried) != 3 || pagesQueried[0] != 1 || pagesQueried[1] != 2 || pagesQueried[2] != 3 {
		t.Fatalf("pagesQueried = %v, want [1 2 3]", pagesQueried)
	}
	if relay.waitCalls != 0 {
		t.Fatalf("WaitOfflineTask should not be called when existing task is missing from first 3 pages")
	}
	if len(relay.deletedIDs) != 1 || relay.deletedIDs[0] != "9002" {
		t.Fatalf("expected newly created empty folder 9002 to be cleaned up, got %v", relay.deletedIDs)
	}
}

func TestRelayOfflineToPrimary_ReusesExistingTaskListAPIErrorCleansEmptyFolderNoSecretLeak(t *testing.T) {
	const relayCookie = "UID=555555_A1_1; CID=relaysecretcid; SEID=relaysecretseid"
	const hash = "5555666677778888999900001111222233334444"
	magnet := "magnet:?xt=urn:btih:" + hash

	var deleteMu sync.Mutex
	var deletedPID, deletedFID string
	relaySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		switch {
		case r.URL.Path == "/files" && r.Method == http.MethodGet:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": true,
				"data":  []map[string]any{{"cid": "9001", "pid": "0", "n": "临时离线中转"}},
			})
		case r.URL.Path == "/files/add":
			_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "cid": "9002"})
		case r.URL.Path == "/" && r.URL.Query().Get("ac") == "space":
			_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "sign": "s", "time": "1"})
		case r.URL.Path == "/web/lixian/" && r.URL.Query().Get("ac") == "add_task_url":
			_ = json.NewEncoder(w).Encode(map[string]any{"state": false, "errcode": 10008, "error_msg": "任务已存在"})
		case r.URL.Path == "/web/lixian/" && r.URL.Query().Get("ac") == "task_lists":
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte("upstream error cookie=" + relayCookie))
		case r.URL.Path == "/rb/delete":
			deleteMu.Lock()
			deletedPID = r.Form.Get("pid")
			deletedFID = r.Form.Get("fid[0]")
			deleteMu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"state": true})
		default:
			http.NotFound(w, r)
		}
	}))
	defer relaySrv.Close()

	relayClient, err := NewClientWithOptions(Options{
		Cookie:         relayCookie,
		BaseURL:        relaySrv.URL,
		OfflineBaseURL: relaySrv.URL,
		Throttle:       fastTestThrottle(),
	})
	if err != nil {
		t.Fatalf("NewClientWithOptions: %v", err)
	}
	primary := &fakeRelayPrimary{configured: true}

	_, err = RelayOfflineToPrimary(context.Background(), RelayOfflineRequest{
		PrimaryClient:    primary,
		RelayClient:      relayClient,
		MagnetURL:        magnet,
		PrimaryTargetCID: "9933",
		PollTimeout:      5 * time.Second,
		SettleDelay:      -1,
	})
	if err == nil || !strings.Contains(err.Error(), "list existing offline tasks") {
		t.Fatalf("expected list existing offline tasks error, got %v", err)
	}
	deleteMu.Lock()
	gotDeletedPID, gotDeletedFID := deletedPID, deletedFID
	deleteMu.Unlock()
	if gotDeletedPID != "9001" || gotDeletedFID != "9002" {
		t.Fatalf("expected newly created empty folder 9002 under 9001 cleaned up, got pid=%q fid=%q", gotDeletedPID, gotDeletedFID)
	}
	for _, secret := range []string{relayCookie, "relaysecretcid", "relaysecretseid"} {
		if strings.Contains(err.Error(), secret) {
			t.Fatalf("error leaked relay cookie secret %q: %v", secret, err)
		}
	}
}

func TestRelayOfflineToPrimary_ReusesExistingInProgressTaskOnPage2WaitsAndTransfers(t *testing.T) {
	const hash = "6666777788889999000011112222333344445555"
	var received atomic.Bool
	var pagesQueried []int
	relay := &fakeRelayWorker{
		configured:    true,
		createErr:     ErrOfflineTaskAlreadyExists,
		waitCompleted: true,
		waitTask: &OfflineTask{
			InfoHash:    hash,
			Status:      2,
			PercentDone: 100,
			Name:        "Synthetic.InProgress.mkv",
			TargetCID:   "9058",
			FileID:      "fid-ip-58",
		},
		listOfflineTasksFn: func(_ context.Context, page int) ([]OfflineTask, error) {
			pagesQueried = append(pagesQueried, page)
			if page == 1 {
				return []OfflineTask{{InfoHash: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", Name: "Other.mkv", Status: 2}}, nil
			}
			if page == 2 {
				return []OfflineTask{{InfoHash: strings.ToUpper(hash), Name: "Synthetic.InProgress.mkv", Status: 1, PercentDone: 55, TargetCID: "9058"}}, nil
			}
			return nil, nil
		},
		foldersFn: func(cid string) ([]Folder, error) {
			switch cid {
			case "0":
				return []Folder{{CID: "9001", ParentCID: "0", Name: "临时离线中转"}}, nil
			case "9001":
				return []Folder{{CID: "9058", ParentCID: "9001", Name: "orphan_ip_58"}}, nil
			default:
				return nil, nil
			}
		},
		filesFn: func(cid string, _ int) ([]FileEntry, error) {
			if cid == "9058" {
				return []FileEntry{{FileID: "fid-ip-58", CID: "9058", Name: "Synthetic.InProgress.mkv"}}, nil
			}
			return nil, nil
		},
	}
	primary := &fakeRelayPrimary{
		configured: true,
		listFn: func(_ context.Context, cid string, _ int) ([]FileEntry, error) {
			if !received.Load() {
				return nil, nil
			}
			return []FileEntry{{FileID: "prim-ip-58", CID: cid, Name: "Synthetic.InProgress.mkv"}}, nil
		},
	}
	wrappedPrimary := &relayVerifyTrackingPrimary{
		fakeRelayPrimary: primary,
		onTransfer:       func() { received.Store(true) },
	}

	res, err := RelayOfflineToPrimary(context.Background(), RelayOfflineRequest{
		PrimaryClient:         wrappedPrimary,
		RelayClient:           relay,
		MagnetURL:             "magnet:?xt=urn:btih:" + hash,
		PrimaryTargetCID:      "9934",
		PollTimeout:           2 * time.Second,
		SettleDelay:           -1,
		ShareSettleDelay:      -1,
		ReceiveVerifyInterval: time.Millisecond,
		ReceiveVerifyTimeout:  200 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("expected page-2 in-progress task to wait and transfer, got %v", err)
	}
	if !res.OK || !res.Relayed || res.Pending {
		t.Fatalf("unexpected result: %+v", res)
	}
	if len(pagesQueried) != 2 || pagesQueried[0] != 1 || pagesQueried[1] != 2 {
		t.Fatalf("pagesQueried = %v, want [1 2]", pagesQueried)
	}
	if relay.waitCalls != 1 {
		t.Fatalf("expected WaitOfflineTask called once after finding in-progress task, got %d", relay.waitCalls)
	}
	if len(relay.sharedFileIDs) != 1 || relay.sharedFileIDs[0] != "fid-ip-58" {
		t.Fatalf("sharedFileIDs = %v, want [fid-ip-58]", relay.sharedFileIDs)
	}
	if len(relay.deletedIDs) != 2 || relay.deletedIDs[0] != "9002" || relay.deletedIDs[1] != "9058" {
		t.Fatalf("expected [9002 9058] deleted (new empty folder then exclusive temp subfolder), got %v", relay.deletedIDs)
	}
}

func TestRelayOfflineToPrimary_ReusesExistingTaskFallbackBlocksParentAndTempRootCID(t *testing.T) {
	makeTruncatedEntries := func(parentCID string) []FileEntry {
		entries := make([]FileEntry, 0, relayExistingListLimit)
		for i := 0; i < relayExistingListLimit; i++ {
			entries = append(entries, FileEntry{
				FileID: fmt.Sprintf("fid-other-%03d", i),
				CID:    parentCID,
				Name:   fmt.Sprintf("Unrelated.%03d.mkv", i),
			})
		}
		return entries
	}

	cases := []struct {
		name      string
		targetCID string
		fileID    string
		filesFn   func(cid string, limit int) ([]FileEntry, error)
	}{
		{
			name:      "file_id_equals_parent_target_cid_on_list_error",
			targetCID: "7779",
			fileID:    "7779",
			filesFn: func(cid string, _ int) ([]FileEntry, error) {
				if cid == "7779" {
					return nil, errors.New("upstream list error")
				}
				return nil, nil
			},
		},
		{
			name:      "file_id_equals_parent_target_cid_on_truncated_list",
			targetCID: "7779",
			fileID:    "7779",
			filesFn: func(cid string, _ int) ([]FileEntry, error) {
				if cid == "7779" {
					return makeTruncatedEntries("7779"), nil
				}
				return nil, nil
			},
		},
		{
			name:      "empty_target_cid_file_id_equals_temp_root_cid",
			targetCID: "",
			fileID:    "9001",
			filesFn:   func(string, int) ([]FileEntry, error) { return nil, nil },
		},
	}

	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			hash := fmt.Sprintf("777788889999000011112222333344445555000%d", i)
			primary := &fakeRelayPrimary{configured: true}
			relay := &fakeRelayWorker{
				configured: true,
				createErr:  ErrOfflineTaskAlreadyExists,
				waitTask: &OfflineTask{
					InfoHash:    hash,
					Status:      2,
					PercentDone: 100,
					Name:        "Missing.Target.mkv",
					TargetCID:   tc.targetCID,
					FileID:      tc.fileID,
				},
				foldersFn: func(cid string) ([]Folder, error) {
					if cid == "0" {
						return []Folder{{CID: "9001", ParentCID: "0", Name: "临时离线中转"}}, nil
					}
					return nil, nil
				},
				filesFn: tc.filesFn,
			}

			_, err := RelayOfflineToPrimary(context.Background(), RelayOfflineRequest{
				PrimaryClient:    primary,
				RelayClient:      relay,
				MagnetURL:        "magnet:?xt=urn:btih:" + hash,
				PrimaryTargetCID: "9940",
				PollTimeout:      50 * time.Millisecond,
				SettleDelay:      -1,
			})
			if err == nil || !strings.Contains(err.Error(), "files not found") {
				t.Fatalf("expected files not found error, got %v", err)
			}
			if relay.shareCreated || primary.calls > 0 {
				t.Fatalf("must never create share or transfer parent/tempRoot CID; shareCreated=%v primaryCalls=%d sharedIDs=%v",
					relay.shareCreated, primary.calls, relay.sharedFileIDs)
			}
			if len(relay.deletedIDs) != 1 || relay.deletedIDs[0] != "9002" {
				t.Fatalf("must only delete newly created empty folder 9002, got %v", relay.deletedIDs)
			}
		})
	}
}

func TestRelayOfflineToPrimary_ReusesExistingTaskTempRootChildTruncatedFallsBackToValidFileIDWithoutDeletingFolder(t *testing.T) {
	const hash = "8888999900001111222233334444555566660001"
	var received atomic.Bool
	entries := make([]FileEntry, 0, relayExistingListLimit)
	for i := 0; i < relayExistingListLimit; i++ {
		entries = append(entries, FileEntry{
			FileID: fmt.Sprintf("fid-sibling-%03d", i),
			CID:    "9055",
			Name:   fmt.Sprintf("Sibling.%03d.mkv", i),
		})
	}
	relay := &fakeRelayWorker{
		configured: true,
		createErr:  ErrOfflineTaskAlreadyExists,
		waitTask: &OfflineTask{
			InfoHash:    hash,
			Status:      2,
			PercentDone: 100,
			Name:        "Synthetic.Truncated.Target.mkv",
			TargetCID:   "9055",
			FileID:      "fid-valid-beyond-200",
		},
		foldersFn: func(cid string) ([]Folder, error) {
			switch cid {
			case "0":
				return []Folder{{CID: "9001", ParentCID: "0", Name: "临时离线中转"}}, nil
			case "9001":
				return []Folder{{CID: "9055", ParentCID: "9001", Name: "large_temp_child"}}, nil
			default:
				return nil, nil
			}
		},
		filesFn: func(cid string, _ int) ([]FileEntry, error) {
			if cid == "9055" {
				return entries, nil
			}
			return nil, nil
		},
	}
	primary := &fakeRelayPrimary{
		configured: true,
		listFn: func(_ context.Context, cid string, _ int) ([]FileEntry, error) {
			if !received.Load() {
				return nil, nil
			}
			return []FileEntry{{FileID: "prim-trunc-1", CID: cid, Name: "Synthetic.Truncated.Target.mkv"}}, nil
		},
	}
	wrappedPrimary := &relayVerifyTrackingPrimary{
		fakeRelayPrimary: primary,
		onTransfer:       func() { received.Store(true) },
	}

	res, err := RelayOfflineToPrimary(context.Background(), RelayOfflineRequest{
		PrimaryClient:         wrappedPrimary,
		RelayClient:           relay,
		MagnetURL:             "magnet:?xt=urn:btih:" + hash,
		PrimaryTargetCID:      "9941",
		PollTimeout:           2 * time.Second,
		SettleDelay:           -1,
		ShareSettleDelay:      -1,
		ReceiveVerifyInterval: time.Millisecond,
		ReceiveVerifyTimeout:  200 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("expected truncated temp-root child with valid FileID to succeed, got %v", err)
	}
	if !res.OK || !res.Relayed || res.Pending {
		t.Fatalf("unexpected result: %+v", res)
	}
	if len(relay.sharedFileIDs) != 1 || relay.sharedFileIDs[0] != "fid-valid-beyond-200" {
		t.Fatalf("sharedFileIDs = %v, want [fid-valid-beyond-200]", relay.sharedFileIDs)
	}
	if len(relay.deletedIDs) != 1 || relay.deletedIDs[0] != "9002" {
		t.Fatalf("MUST NOT delete truncated existingTargetCID 9055; deletedIDs = %v, want [9002]", relay.deletedIDs)
	}
}

func TestRelayOfflineToPrimary_ReusesExistingTaskZeroFileIDNeverFallsBackToParentCIDAndMatchesChildDir(t *testing.T) {
	t.Run("zero_file_id_with_parent_cid_returns_files_not_found", func(t *testing.T) {
		const hash = "9999000011112222333344445555666677770001"
		primary := &fakeRelayPrimary{configured: true}
		relay := &fakeRelayWorker{
			configured: true,
			createErr:  ErrOfflineTaskAlreadyExists,
			waitTask: &OfflineTask{
				InfoHash:    hash,
				Status:      2,
				PercentDone: 100,
				Name:        "Target.mkv",
				TargetCID:   "7779",
				FileID:      "",
			},
			foldersFn: func(cid string) ([]Folder, error) {
				if cid == "0" {
					return []Folder{{CID: "9001", ParentCID: "0", Name: "临时离线中转"}}, nil
				}
				return nil, nil
			},
			filesFn: func(cid string, _ int) ([]FileEntry, error) {
				if cid == "7779" {
					return []FileEntry{
						{FileID: "0", CID: "7779", Name: "Target.mkv", IsDir: false},
						{FileID: "fid-sibling", CID: "7779", Name: "Sibling.mkv"},
					}, nil
				}
				return nil, nil
			},
		}

		_, err := RelayOfflineToPrimary(context.Background(), RelayOfflineRequest{
			PrimaryClient:    primary,
			RelayClient:      relay,
			MagnetURL:        "magnet:?xt=urn:btih:" + hash,
			PrimaryTargetCID: "9942",
			PollTimeout:      50 * time.Millisecond,
			SettleDelay:      -1,
		})
		if err == nil || !strings.Contains(err.Error(), "files not found") {
			t.Fatalf("expected files not found error when matched file has FileID=0 and CID=parentCID, got %v", err)
		}
		if relay.shareCreated || primary.calls > 0 {
			t.Fatalf("must never share parent CID 7779 or call primary; shareCreated=%v sharedIDs=%v primaryCalls=%d",
				relay.shareCreated, relay.sharedFileIDs, primary.calls)
		}
		if len(relay.deletedIDs) != 1 || relay.deletedIDs[0] != "9002" {
			t.Fatalf("must only delete newly created folder 9002, got %v", relay.deletedIDs)
		}
	})

	for _, tc := range []struct {
		name   string
		fileID string
		taskNm string
	}{
		{name: "child_dir_matched_by_file_id", fileID: "cid-child-dir", taskNm: "OtherName"},
		{name: "child_dir_matched_by_name", fileID: "", taskNm: "MovieDir"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const hash = "9999000011112222333344445555666677770002"
			var received atomic.Bool
			relay := &fakeRelayWorker{
				configured: true,
				createErr:  ErrOfflineTaskAlreadyExists,
				waitTask: &OfflineTask{
					InfoHash:    hash,
					Status:      2,
					PercentDone: 100,
					Name:        tc.taskNm,
					TargetCID:   "7779",
					FileID:      tc.fileID,
				},
				foldersFn: func(cid string) ([]Folder, error) {
					if cid == "0" {
						return []Folder{{CID: "9001", ParentCID: "0", Name: "临时离线中转"}}, nil
					}
					return nil, nil
				},
				filesFn: func(cid string, _ int) ([]FileEntry, error) {
					if cid == "7779" {
						return []FileEntry{
							{FileID: "fid-sibling", CID: "7779", Name: "Sibling.mkv"},
							{FileID: "", CID: "cid-child-dir", ParentCID: "7779", Name: "MovieDir", IsDir: true},
						}, nil
					}
					return nil, nil
				},
			}
			primary := &fakeRelayPrimary{
				configured: true,
				listFn: func(_ context.Context, cid string, _ int) ([]FileEntry, error) {
					if !received.Load() {
						return nil, nil
					}
					return []FileEntry{{CID: "prim-child-dir", ParentCID: cid, Name: "MovieDir", IsDir: true}}, nil
				},
			}
			wrappedPrimary := &relayVerifyTrackingPrimary{
				fakeRelayPrimary: primary,
				onTransfer:       func() { received.Store(true) },
			}

			res, err := RelayOfflineToPrimary(context.Background(), RelayOfflineRequest{
				PrimaryClient:         wrappedPrimary,
				RelayClient:           relay,
				MagnetURL:             "magnet:?xt=urn:btih:" + hash,
				PrimaryTargetCID:      "9943",
				PollTimeout:           2 * time.Second,
				SettleDelay:           -1,
				ShareSettleDelay:      -1,
				ReceiveVerifyInterval: time.Millisecond,
				ReceiveVerifyTimeout:  200 * time.Millisecond,
			})
			if err != nil {
				t.Fatalf("expected valid child dir to transfer cleanly, got %v", err)
			}
			if !res.OK || !res.Relayed || res.Pending {
				t.Fatalf("unexpected result: %+v", res)
			}
			if len(relay.sharedFileIDs) != 1 || relay.sharedFileIDs[0] != "cid-child-dir" {
				t.Fatalf("sharedFileIDs = %v, want [cid-child-dir]", relay.sharedFileIDs)
			}
			if len(relay.deletedIDs) != 1 || relay.deletedIDs[0] != "9002" {
				t.Fatalf("must only delete newly created folder 9002, got %v", relay.deletedIDs)
			}
		})
	}
}

func TestWaitOfflineTask_FailedStatusTakesPrecedenceOverPercentDone100(t *testing.T) {
	const testCookie = "UID=987654_A1_1735000000; CID=secretcid99; SEID=secretseid99"
	const targetHash = "abcdef1234567890abcdef1234567890abcdef12"

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"state": true,
			"tasks": []map[string]any{
				{
					"info_hash":   targetHash,
					"name":        "Failed.At.100.mkv",
					"status":      -1,
					"percentDone": 100,
					"wp_path_id":  "9059",
				},
			},
		})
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

	task, done, err := client.waitOfflineTaskWithInterval(context.Background(), "magnet:?xt=urn:btih:"+targetHash, 2*time.Second, 5*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "status=-1") {
		t.Fatalf("expected status=-1 failure error, got task=%+v done=%v err=%v", task, done, err)
	}
	if done {
		t.Fatalf("expected done=false when status=-1 even if percentDone=100, got done=true")
	}
	if task == nil || task.Status != -1 {
		t.Fatalf("expected failed task snapshot returned, got %+v", task)
	}
}

func TestRelayOfflineToPrimary_DeferredCleanupMaterializesThenCleansUp(t *testing.T) {
	var received atomic.Bool
	var allowMaterialize atomic.Bool
	relay := &fakeRelayWorker{
		configured:    true,
		waitCompleted: true,
		filesFn: func(cid string, _ int) ([]FileEntry, error) {
			return []FileEntry{{FileID: "f-async-1", Name: "Slow.Async.Movie.2160p.mkv"}}, nil
		},
	}

	preExisting := []FileEntry{{FileID: "pre-existing-1", CID: "9950", Name: "Old.mkv"}}
	primary := &fakeRelayPrimary{
		configured: true,
		listFn: func(_ context.Context, cid string, _ int) ([]FileEntry, error) {
			if !received.Load() || !allowMaterialize.Load() {
				return append([]FileEntry(nil), preExisting...), nil
			}
			out := append([]FileEntry(nil), preExisting...)
			out = append(out, FileEntry{FileID: "prim-async-1", CID: cid, Name: "Slow.Async.Movie.2160p.mkv"})
			return out, nil
		},
	}
	wrappedPrimary := &relayVerifyTrackingPrimary{
		fakeRelayPrimary: primary,
		onTransfer:       func() { received.Store(true) },
	}

	// 1. Without OnDeferredCleanup: preserves existing ErrRelayReceiveUnverified behavior.
	_, err := RelayOfflineToPrimary(context.Background(), RelayOfflineRequest{
		PrimaryClient:         wrappedPrimary,
		RelayClient:           relay,
		MagnetURL:             "magnet:?xt=urn:btih:aa11223344556677889900aabbccddeeff001122",
		PrimaryTargetCID:      "9950",
		PollTimeout:           2 * time.Second,
		SettleDelay:           -1,
		ShareSettleDelay:      -1,
		ReceiveVerifyInterval: time.Millisecond,
		ReceiveVerifyTimeout:  15 * time.Millisecond,
	})
	if !errors.Is(err, ErrRelayReceiveUnverified) {
		t.Fatalf("OnDeferredCleanup==nil must preserve ErrRelayReceiveUnverified, got %v", err)
	}
	if relay.shareCanceled || relay.deleted {
		t.Fatalf("OnDeferredCleanup==nil timeout must preserve share and temp folder")
	}

	// 2. With OnDeferredCleanup: returns Pending=true OK=true Relayed=true, preserves share & folder on exit,
	// clones PreKeys/ExpectedNames, and cleans up ONLY after file appears in deferred.Run.
	received.Store(false)
	relay = &fakeRelayWorker{
		configured:    true,
		waitCompleted: true,
		filesFn: func(cid string, _ int) ([]FileEntry, error) {
			return []FileEntry{{FileID: "f-async-2", Name: "Slow.Async.Movie.2160p.mkv"}}, nil
		},
	}

	var deferred *RelayDeferredCleanup
	res, err := RelayOfflineToPrimary(context.Background(), RelayOfflineRequest{
		PrimaryClient:         wrappedPrimary,
		RelayClient:           relay,
		MagnetURL:             "magnet:?xt=urn:btih:bb11223344556677889900aabbccddeeff001122",
		PrimaryTargetCID:      "9950",
		PollTimeout:           2 * time.Second,
		SettleDelay:           -1,
		ShareSettleDelay:      -1,
		ReceiveVerifyInterval: time.Millisecond,
		ReceiveVerifyTimeout:  15 * time.Millisecond,
		OnDeferredCleanup: func(d *RelayDeferredCleanup) {
			deferred = d
		},
	})
	if err != nil {
		t.Fatalf("OnDeferredCleanup!=nil returned unexpected error: %v", err)
	}
	if res == nil || !res.OK || !res.Relayed || !res.Pending || res.DryRun {
		t.Fatalf("expected OK=true Relayed=true Pending=true DryRun=false, got %+v", res)
	}
	if res.Message != relayDeferredReceiveMessage {
		t.Fatalf("unexpected deferred message: %q", res.Message)
	}
	if relay.shareCanceled || relay.deleted {
		t.Fatalf("share and temp folder MUST stay intact when handing off to deferred cleanup")
	}
	if deferred == nil {
		t.Fatalf("expected OnDeferredCleanup callback to receive task")
	}
	if deferred.TargetCID != "9950" || deferred.ShareCode != "sw3x" || !deferred.OwnsTaskFolder || deferred.TaskFolderCID != "9002" || deferred.TempRootCID != "9001" {
		t.Fatalf("unexpected RelayDeferredCleanup fields: %+v", deferred)
	}
	if deferred.PreCount != 1 {
		t.Fatalf("PreCount = %d, want 1", deferred.PreCount)
	}
	if _, ok := deferred.PreKeys["fid:pre-existing-1"]; !ok {
		t.Fatalf("PreKeys missing pre-existing entry: %+v", deferred.PreKeys)
	}
	if len(deferred.ExpectedNames) != 1 || deferred.ExpectedNames[0] != "Slow.Async.Movie.2160p.mkv" {
		t.Fatalf("ExpectedNames = %v, want [Slow.Async.Movie.2160p.mkv]", deferred.ExpectedNames)
	}

	// Simulate file materializing in background during deferred.Run.
	go func() {
		time.Sleep(10 * time.Millisecond)
		allowMaterialize.Store(true)
	}()

	verified, runErr := deferred.Run(context.Background(), 2*time.Millisecond, 500*time.Millisecond, nil)
	if runErr != nil || !verified {
		t.Fatalf("deferred.Run = (%v, %v), want (true, nil)", verified, runErr)
	}
	if !relay.shareCanceled {
		t.Fatalf("expected deferred.Run to revoke temporary share once verified")
	}
	if !relay.deleted || len(relay.deletedIDs) != 1 || relay.deletedIDs[0] != "9002" {
		t.Fatalf("expected deferred.Run to delete owned task folder 9002, got deleted=%v ids=%v", relay.deleted, relay.deletedIDs)
	}
}

func TestRelayDeferredCleanup_TimeoutAndCancelPreserveShareAndFolder(t *testing.T) {
	t.Run("timeout_preserves_share_and_folder", func(t *testing.T) {
		relay := &fakeRelayWorker{configured: true}
		primary := &fakeRelayPrimary{
			configured: true,
			listFn: func(_ context.Context, _ string, _ int) ([]FileEntry, error) {
				return nil, nil
			},
		}
		d := &RelayDeferredCleanup{
			PrimaryClient:  primary,
			RelayClient:    relay,
			TargetCID:      "9951",
			ShareCode:      "sw3timeout",
			OwnsTaskFolder: true,
			TaskFolderCID:  "9002",
			TempRootCID:    "9001",
			PreCount:       0,
			PreKeys:        map[string]struct{}{},
			ExpectedNames:  []string{"NeverAppears.mkv"},
		}

		verified, err := d.Run(context.Background(), 2*time.Millisecond, 15*time.Millisecond, nil)
		if verified || err != nil {
			t.Fatalf("timeout deferred.Run = (%v, %v), want (false, nil)", verified, err)
		}
		if relay.shareCanceled || relay.deleted {
			t.Fatalf("timeout MUST preserve share and relay temp folder (shareCanceled=%v deleted=%v)", relay.shareCanceled, relay.deleted)
		}
	})

	t.Run("non_owned_folder_revokes_share_without_deleting_folder", func(t *testing.T) {
		relay := &fakeRelayWorker{configured: true}
		primary := &fakeRelayPrimary{
			configured: true,
			listFn: func(_ context.Context, cid string, _ int) ([]FileEntry, error) {
				return []FileEntry{{FileID: "prim-new-1", CID: cid, Name: "Appeared.mkv"}}, nil
			},
		}
		d := &RelayDeferredCleanup{
			PrimaryClient:  primary,
			RelayClient:    relay,
			TargetCID:      "9952",
			ShareCode:      "sw3nonowned",
			OwnsTaskFolder: false,
			TaskFolderCID:  "9002",
			TempRootCID:    "9001",
			PreCount:       0,
			PreKeys:        map[string]struct{}{},
			ExpectedNames:  []string{"Appeared.mkv"},
		}

		verified, err := d.Run(context.Background(), 2*time.Millisecond, 100*time.Millisecond, nil)
		if !verified || err != nil {
			t.Fatalf("deferred.Run = (%v, %v), want (true, nil)", verified, err)
		}
		if !relay.shareCanceled {
			t.Fatalf("expected share revoked when verified")
		}
		if relay.deleted {
			t.Fatalf("non-owned folder MUST NOT be deleted")
		}
	})

	t.Run("empty_or_blank_target_cid_returns_invalid_argument", func(t *testing.T) {
		for _, rawCID := range []string{"", "   ", "\t\n "} {
			var listCalls atomic.Int32
			relay := &fakeRelayWorker{configured: true}
			primary := &fakeRelayPrimary{
				configured: true,
				listFn: func(_ context.Context, _ string, _ int) ([]FileEntry, error) {
					listCalls.Add(1)
					return []FileEntry{{FileID: "root-file-1", CID: "0", Name: "RootFile.mkv"}}, nil
				},
			}
			d := &RelayDeferredCleanup{
				PrimaryClient:  primary,
				RelayClient:    relay,
				TargetCID:      rawCID,
				ShareCode:      "sw3emptycid",
				OwnsTaskFolder: true,
				TaskFolderCID:  "9002",
				TempRootCID:    "9001",
				PreCount:       0,
				PreKeys:        map[string]struct{}{},
				ExpectedNames:  []string{"RootFile.mkv"},
			}

			verified, err := d.Run(context.Background(), time.Millisecond, 50*time.Millisecond, nil)
			if verified || !errors.Is(err, ErrInvalidArgument) {
				t.Fatalf("TargetCID=%q: deferred.Run = (%v, %v), want (false, ErrInvalidArgument)", rawCID, verified, err)
			}
			if listCalls.Load() != 0 {
				t.Fatalf("TargetCID=%q: must not call PrimaryClient.ListFiles, got %d calls", rawCID, listCalls.Load())
			}
			if relay.shareCanceled || relay.deleted {
				t.Fatalf("TargetCID=%q: must not revoke share or delete folder", rawCID)
			}
		}
	})
}

func TestRelayOfflineToPrimary_DeferredCleanupOnCallerDeadlineExceeded(t *testing.T) {
	t.Run("caller_deadline_exceeded_hands_off_to_deferred_cleanup", func(t *testing.T) {
		var received atomic.Bool
		var allowMaterialize atomic.Bool
		relay := &fakeRelayWorker{
			configured:    true,
			waitCompleted: true,
			filesFn: func(cid string, _ int) ([]FileEntry, error) {
				return []FileEntry{{FileID: "f-deadline-1", Name: "CallerDeadline.Movie.mkv"}}, nil
			},
		}

		primary := &fakeRelayPrimary{
			configured: true,
			listFn: func(_ context.Context, cid string, _ int) ([]FileEntry, error) {
				if !received.Load() || !allowMaterialize.Load() {
					return nil, nil
				}
				return []FileEntry{{FileID: "prim-deadline-1", CID: cid, Name: "CallerDeadline.Movie.mkv"}}, nil
			},
		}
		wrappedPrimary := &relayVerifyTrackingPrimary{
			fakeRelayPrimary: primary,
			onTransfer:       func() { received.Store(true) },
		}

		callCtx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
		defer cancel()

		var deferred *RelayDeferredCleanup
		res, err := RelayOfflineToPrimary(callCtx, RelayOfflineRequest{
			PrimaryClient:         wrappedPrimary,
			RelayClient:           relay,
			MagnetURL:             "magnet:?xt=urn:btih:cc11223344556677889900aabbccddeeff001122",
			PrimaryTargetCID:      "9960",
			PollTimeout:           2 * time.Second,
			SettleDelay:           -1,
			ShareSettleDelay:      -1,
			ReceiveVerifyInterval: 2 * time.Millisecond,
			ReceiveVerifyTimeout:  2 * time.Second, // Longer than caller ctx deadline
			OnDeferredCleanup: func(d *RelayDeferredCleanup) {
				deferred = d
			},
		})
		if err != nil {
			t.Fatalf("expected nil error on caller DeadlineExceeded handoff, got %v", err)
		}
		if !errors.Is(callCtx.Err(), context.DeadlineExceeded) {
			t.Fatalf("expected caller ctx to have hit DeadlineExceeded during sync verify, got %v", callCtx.Err())
		}
		if res == nil || !res.OK || !res.Relayed || !res.Pending || res.DryRun {
			t.Fatalf("expected OK=true Relayed=true Pending=true DryRun=false, got %+v", res)
		}
		if deferred == nil {
			t.Fatalf("expected OnDeferredCleanup to be invoked on caller DeadlineExceeded")
		}
		if relay.shareCanceled || relay.deleted {
			t.Fatalf("share and temp folder MUST stay preserved at handoff time (shareCanceled=%v deleted=%v)", relay.shareCanceled, relay.deleted)
		}

		// File later materializes; deferred.Run completes revoke & folder cleanup.
		allowMaterialize.Store(true)
		verified, runErr := deferred.Run(context.Background(), 2*time.Millisecond, 500*time.Millisecond, nil)
		if runErr != nil || !verified {
			t.Fatalf("deferred.Run = (%v, %v), want (true, nil)", verified, runErr)
		}
		if !relay.shareCanceled {
			t.Fatalf("expected deferred.Run to revoke temporary share after materialization")
		}
		if !relay.deleted || len(relay.deletedIDs) != 1 || relay.deletedIDs[0] != "9002" {
			t.Fatalf("expected deferred.Run to delete owned task folder 9002, got deleted=%v ids=%v", relay.deleted, relay.deletedIDs)
		}
	})

	t.Run("explicit_caller_cancel_still_returns_unverified", func(t *testing.T) {
		var received atomic.Bool
		callCtx, cancel := context.WithCancel(context.Background())
		defer cancel()

		relay := &fakeRelayWorker{
			configured:    true,
			waitCompleted: true,
			filesFn: func(cid string, _ int) ([]FileEntry, error) {
				return []FileEntry{{FileID: "f-cancel-1", Name: "CallerCancel.Movie.mkv"}}, nil
			},
		}
		primary := &fakeRelayPrimary{
			configured: true,
			listFn: func(_ context.Context, _ string, _ int) ([]FileEntry, error) {
				if received.Load() {
					cancel()
					return nil, context.Canceled
				}
				return nil, nil
			},
		}
		wrappedPrimary := &relayVerifyTrackingPrimary{
			fakeRelayPrimary: primary,
			onTransfer:       func() { received.Store(true) },
		}

		var deferredCalled bool
		_, err := RelayOfflineToPrimary(callCtx, RelayOfflineRequest{
			PrimaryClient:         wrappedPrimary,
			RelayClient:           relay,
			MagnetURL:             "magnet:?xt=urn:btih:dd11223344556677889900aabbccddeeff001122",
			PrimaryTargetCID:      "9961",
			PollTimeout:           2 * time.Second,
			SettleDelay:           -1,
			ShareSettleDelay:      -1,
			ReceiveVerifyInterval: 2 * time.Millisecond,
			ReceiveVerifyTimeout:  2 * time.Second,
			OnDeferredCleanup: func(_ *RelayDeferredCleanup) {
				deferredCalled = true
			},
		})
		if !errors.Is(err, ErrRelayReceiveUnverified) {
			t.Fatalf("explicit context.Canceled must still return ErrRelayReceiveUnverified, got %v", err)
		}
		if deferredCalled {
			t.Fatalf("explicit context.Canceled must NOT hand off to OnDeferredCleanup")
		}
		if relay.shareCanceled || relay.deleted {
			t.Fatalf("explicit cancel must still preserve share and temp folder")
		}
	})
}
