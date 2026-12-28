package automation

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/amarnathcjd/gogram/telegram"
	"github.com/go-chi/chi/v5"

	"mediahub-go/internal/platform/db"
	"mediahub-go/migrations"
)

type fakeMTProtoClient struct {
	mu          sync.Mutex
	dialogs     []Dialog
	sent        []sentRecord
	sendErrFn   func(idx int, target Dialog, message string) error
	discoverErr error
	closed      bool
}

type sentRecord struct {
	Target  Dialog
	Message string
}

func (f *fakeMTProtoClient) DiscoverDialogs(ctx context.Context) ([]Dialog, error) {
	if f.discoverErr != nil {
		return nil, f.discoverErr
	}
	return append([]Dialog(nil), f.dialogs...), nil
}

func (f *fakeMTProtoClient) SendMessage(ctx context.Context, target Dialog, message string) error {
	f.mu.Lock()
	idx := len(f.sent)
	var err error
	if f.sendErrFn != nil {
		err = f.sendErrFn(idx, target, message)
	}
	if err == nil {
		f.sent = append(f.sent, sentRecord{Target: target, Message: message})
	}
	f.mu.Unlock()
	return err
}

func (f *fakeMTProtoClient) ListenMessages(ctx context.Context, handler func(IncomingMessage)) error {
	<-ctx.Done()
	return ctx.Err()
}

func (f *fakeMTProtoClient) Close() error {
	f.mu.Lock()
	f.closed = true
	f.mu.Unlock()
	return nil
}

func (f *fakeMTProtoClient) sentCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.sent)
}

func openTestDB(t *testing.T) *db.Manager {
	t.Helper()
	dir := t.TempDir()
	mgr, err := db.Open(context.Background(), db.Options{
		MediaHubDBPath:      filepath.Join(dir, "mediahub.db"),
		TelemetryDBPath:     filepath.Join(dir, "telemetry.db"),
		MediaHubMigrations:  migrations.MediaHubFS(),
		TelemetryMigrations: migrations.TelemetryFS(),
	})
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { _ = mgr.Close() })
	return mgr
}

func seedFakeTGCreds(t *testing.T, svc *Service, tasksEnabled, keywordsEnabled bool) {
	t.Helper()
	_, err := svc.UpdateTelegramConfig(context.Background(), TelegramConfigUpdateRequest{
		TasksEnabled:    &tasksEnabled,
		KeywordsEnabled: &keywordsEnabled,
		APIID:           "123456",
		APIHash:         "abcdef0123456789abcdef0123456789",
		SessionString:   "fake-session-string-for-unit-tests",
	})
	if err != nil {
		t.Fatalf("seedFakeTGCreds: %v", err)
	}
}

// ==================== 1. Atomic Account Lease Tests ====================

func TestAccountLeaseAtomicContentionExpiryRenewRelease(t *testing.T) {
	mgr := openTestDB(t)
	ctx := context.Background()

	var nowMu sync.Mutex
	curNow := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	nowFn := func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return curNow
	}

	lease := NewAccountLeaseStore(mgr.MediaHub.Writer, DefaultLeaseName, nowFn)

	// 1. Concurrent contention: exactly one goroutine wins.
	const workers = 8
	var winners atomic.Int32
	var winnerOwner string
	var ownerMu sync.Mutex
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			owner, ok, err := lease.Acquire(ctx, 15*time.Minute)
			if err != nil {
				t.Errorf("Acquire err: %v", err)
				return
			}
			if ok {
				winners.Add(1)
				ownerMu.Lock()
				winnerOwner = owner
				ownerMu.Unlock()
			}
		}()
	}
	wg.Wait()
	if winners.Load() != 1 || winnerOwner == "" {
		t.Fatalf("expected exactly 1 winner with non-empty owner, got winners=%d owner=%q", winners.Load(), winnerOwner)
	}

	// 2. Wrong owner cannot renew or release.
	if ok, err := lease.Renew(ctx, "wrong-owner", 15*time.Minute); err != nil || ok {
		t.Fatalf("expected wrong owner renew=false, got ok=%v err=%v", ok, err)
	}
	if err := lease.Release(ctx, "wrong-owner"); err != nil {
		t.Fatalf("Release wrong owner err: %v", err)
	}
	if _, ok, err := lease.Acquire(ctx, 15*time.Minute); err != nil || ok {
		t.Fatalf("expected lease still held after wrong-owner release, got ok=%v err=%v", ok, err)
	}

	// 3. Matching owner can renew.
	if ok, err := lease.Renew(ctx, winnerOwner, 10*time.Minute); err != nil || !ok {
		t.Fatalf("expected matching owner renew=true, got ok=%v err=%v", ok, err)
	}

	// 4. Advance clock past expiry -> new caller reclaims expired lease atomically.
	nowMu.Lock()
	curNow = curNow.Add(11 * time.Minute)
	nowMu.Unlock()

	owner2, ok, err := lease.Acquire(ctx, 15*time.Minute)
	if err != nil || !ok || owner2 == "" || owner2 == winnerOwner {
		t.Fatalf("expected expired lease reclaim to succeed with new owner, got owner=%q ok=%v err=%v", owner2, ok, err)
	}

	// 5. Release by matching owner frees lease immediately.
	if err := lease.Release(ctx, owner2); err != nil {
		t.Fatalf("Release owner2: %v", err)
	}
	owner3, ok, err := lease.Acquire(ctx, 15*time.Minute)
	if err != nil || !ok || owner3 == "" {
		t.Fatalf("expected Acquire after Release to succeed, got ok=%v err=%v", ok, err)
	}
}

// ==================== 2. TG Scheduled Tasks Tests ====================

func TestTGScheduledTasksDailyGraceIntervalSafetyAndMaxPerTick(t *testing.T) {
	mgr := openTestDB(t)
	ctx := context.Background()

	// 2026-12-28 08:35:00 Asia/Shanghai
	var nowMu sync.Mutex
	curNow := time.Date(2026, 12, 28, 8, 35, 0, 0, shanghaiZone).UTC()
	nowFn := func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return curNow
	}

	fakeClient := &fakeMTProtoClient{}
	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer, []byte("test-secret-key-0123456789")),
		WithNowFunc(nowFn),
		WithTaskSendGap(0),
		WithMTProtoFactory(func(ctx context.Context, cfg MTProtoConfig) (MTProtoClient, error) {
			return fakeClient, nil
		}),
	)
	seedFakeTGCreds(t, svc, true, false)

	// Validation checks
	if _, err := svc.CreateScheduledTask(ctx, ScheduledTask{
		Name: strings.Repeat("a", 81), TargetPeerID: 1, TargetType: "bot", Message: "/qd", ScheduleType: "daily", DailyTime: "08:30",
	}); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("expected name > 80 runes rejected, got %v", err)
	}
	if _, err := svc.CreateScheduledTask(ctx, ScheduledTask{
		Name: "bad-time", TargetPeerID: 1, TargetType: "bot", Message: "/qd", ScheduleType: "daily", DailyTime: "24:00",
	}); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("expected invalid daily_time rejected, got %v", err)
	}
	if _, err := svc.CreateScheduledTask(ctx, ScheduledTask{
		Name: "bad-int", TargetPeerID: 1, TargetType: "bot", Message: "/qd", ScheduleType: "interval", IntervalValue: 10081, IntervalUnit: "minutes",
	}); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("expected interval_value > 10080 rejected, got %v", err)
	}

	// Interval safety floor >= 20s even when given 0
	nextFloor := ComputeNextIntervalRun(curNow, ScheduledTask{IntervalValue: 0, IntervalUnit: "minutes"})
	if nextFloor.Sub(curNow) < IntervalSafety {
		t.Fatalf("expected >= 20s interval safety floor, got %v", nextFloor.Sub(curNow))
	}

	// Task A: daily 08:30 -> 5m past -> within 10m grace -> MUST fire
	taskA, err := svc.CreateScheduledTask(ctx, ScheduledTask{
		Name: "Daily Fire", TargetPeerID: 101, TargetType: "bot", Message: "/qd", ScheduleType: "daily", DailyTime: "08:30", Enabled: true,
	})
	if err != nil {
		t.Fatalf("CreateScheduledTask A: %v", err)
	}
	// Task B: daily 08:20 -> 15m past -> > 10m grace -> MUST skip & advance date without sending
	taskB, err := svc.CreateScheduledTask(ctx, ScheduledTask{
		Name: "Daily Overdue Skip", TargetPeerID: 102, TargetType: "bot", Message: "/late", ScheduleType: "daily", DailyTime: "08:20", Enabled: true,
	})
	if err != nil {
		t.Fatalf("CreateScheduledTask B: %v", err)
	}

	ran, err := svc.RunScheduledTasksTick(ctx)
	if err != nil {
		t.Fatalf("RunScheduledTasksTick: %v", err)
	}
	if ran != 1 || fakeClient.sentCount() != 1 {
		t.Fatalf("expected 1 task executed (A fired, B skipped), got ran=%d sent=%d", ran, fakeClient.sentCount())
	}
	gotA, _ := svc.store.GetScheduledTask(ctx, taskA.ID)
	gotB, _ := svc.store.GetScheduledTask(ctx, taskB.ID)
	if gotA.LastStatus != "success" || gotA.LastDailyDate != "2026-12-28" {
		t.Fatalf("unexpected task A state: %+v", gotA)
	}
	if gotB.LastStatus != "skipped" || gotB.LastDailyDate != "2026-12-28" {
		t.Fatalf("unexpected task B state: %+v", gotB)
	}

	// Second tick same minute: neither A nor B should run again.
	ran2, err := svc.RunScheduledTasksTick(ctx)
	if err != nil || ran2 != 0 {
		t.Fatalf("expected 0 tasks on immediate re-tick, got ran=%d err=%v", ran2, err)
	}

	// Test MAX_TASKS_PER_TICK = 10 cap with 13 due interval tasks.
	past := curNow.Add(-5 * time.Minute).Format(time.RFC3339Nano)
	for i := 0; i < 13; i++ {
		_, err := svc.CreateScheduledTask(ctx, ScheduledTask{
			Name:          fmt.Sprintf("Interval %d", i),
			TargetPeerID:  Int64String(200 + i),
			TargetType:    "bot",
			Message:       "/ping",
			ScheduleType:  "interval",
			IntervalValue: 1,
			IntervalUnit:  "minutes",
			NextRunAt:     past,
			Enabled:       true,
		})
		if err != nil {
			t.Fatalf("seed interval %d: %v", i, err)
		}
	}
	ranBatch, err := svc.RunScheduledTasksTick(ctx)
	if err != nil {
		t.Fatalf("RunScheduledTasksTick batch: %v", err)
	}
	if ranBatch != MaxTasksPerTick {
		t.Fatalf("expected MAX_TASKS_PER_TICK=%d, got %d", MaxTasksPerTick, ranBatch)
	}
}

func TestTGScheduledTasksCircuitBreakersAndTransientNoRetry(t *testing.T) {
	mgr := openTestDB(t)
	ctx := context.Background()

	var alerts []string
	var mode string
	fakeClient := &fakeMTProtoClient{
		sendErrFn: func(idx int, target Dialog, message string) error {
			switch mode {
			case "flood":
				return &FloodWaitError{Wait: 120 * time.Second}
			case "session":
				return ErrSessionInvalid
			case "transient":
				return errors.New("temporary dial timeout")
			default:
				return nil
			}
		},
	}

	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer, []byte("test-secret-key-0123456789")),
		WithTaskSendGap(0),
		WithAlertFunc(func(ctx context.Context, eventType, message string) error {
			alerts = append(alerts, eventType+":"+message)
			return nil
		}),
		WithMTProtoFactory(func(ctx context.Context, cfg MTProtoConfig) (MTProtoClient, error) {
			return fakeClient, nil
		}),
	)
	seedFakeTGCreds(t, svc, true, false)

	past := time.Now().UTC().Add(-2 * time.Minute).Format(time.RFC3339Nano)
	t1, _ := svc.CreateScheduledTask(ctx, ScheduledTask{
		Name: "T1", TargetPeerID: 10, TargetType: "bot", Message: "/a", ScheduleType: "interval", IntervalValue: 5, IntervalUnit: "minutes", NextRunAt: past, Enabled: true,
	})
	_, _ = svc.CreateScheduledTask(ctx, ScheduledTask{
		Name: "T2", TargetPeerID: 11, TargetType: "bot", Message: "/b", ScheduleType: "interval", IntervalValue: 5, IntervalUnit: "minutes", NextRunAt: past, Enabled: true,
	})

	// 1. Transient error -> failed, schedule advanced (no auto-retry on next tick), tasks still enabled.
	mode = "transient"
	_, _ = svc.RunScheduledTasksTick(ctx)
	cfg, _ := svc.GetTelegramConfig(ctx)
	if !cfg.TasksEnabled || cfg.TasksStopState != "" {
		t.Fatalf("transient error must NOT safety-stop tasks: %+v", cfg)
	}
	gotT1, _ := svc.store.GetScheduledTask(ctx, t1.ID)
	if gotT1.LastStatus != "failed" || gotT1.NextRunAt == past {
		t.Fatalf("transient error must record failed and advance next_run_at to prevent auto-retry: %+v", gotT1)
	}

	// 2. FloodWait -> immediate disable + stop_state=flood_wait + alert callback.
	mode = "flood"
	_, err := svc.RunScheduledTaskManual(ctx, t1.ID)
	if !errors.Is(err, ErrFloodWait) {
		t.Fatalf("expected ErrFloodWait, got %v", err)
	}
	cfg, _ = svc.GetTelegramConfig(ctx)
	if cfg.TasksEnabled || cfg.TasksStopState != "flood_wait" {
		t.Fatalf("expected tasks disabled with stop_state=flood_wait, got %+v", cfg)
	}
	if len(alerts) != 1 || !strings.Contains(alerts[0], "telegram_task_safety_stop") {
		t.Fatalf("expected flood_wait alert callback, got %v", alerts)
	}

	// 3. Re-enable & test SessionInvalid -> immediate disable + stop_state=session_invalid + alert.
	en := true
	_, _ = svc.UpdateTelegramConfig(ctx, TelegramConfigUpdateRequest{TasksEnabled: &en, ClearTasksStop: true})
	mode = "session"
	_, err = svc.RunScheduledTaskManual(ctx, t1.ID)
	if !errors.Is(err, ErrSessionInvalid) {
		t.Fatalf("expected ErrSessionInvalid, got %v", err)
	}
	cfg, _ = svc.GetTelegramConfig(ctx)
	if cfg.TasksEnabled || cfg.TasksStopState != "session_invalid" {
		t.Fatalf("expected tasks disabled with stop_state=session_invalid, got %+v", cfg)
	}
	if len(alerts) != 2 {
		t.Fatalf("expected 2 alerts total, got %d", len(alerts))
	}
}

// ==================== 3. TG Keyword / Threshold Triggers Tests ====================

func TestTGKeywordsMatchingHysteresisCooldownDedupeAndPermissionStop(t *testing.T) {
	mgr := openTestDB(t)
	ctx := context.Background()

	var nowMu sync.Mutex
	curNow := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	nowFn := func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return curNow
	}

	var alerts []string
	var sendErr error
	fakeClient := &fakeMTProtoClient{
		sendErrFn: func(idx int, target Dialog, message string) error {
			return sendErr
		},
	}

	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer, []byte("test-secret-key-0123456789")),
		WithNowFunc(nowFn),
		WithAlertFunc(func(ctx context.Context, eventType, message string) error {
			alerts = append(alerts, eventType+":"+message)
			return nil
		}),
		WithMTProtoFactory(func(ctx context.Context, cfg MTProtoConfig) (MTProtoClient, error) {
			return fakeClient, nil
		}),
	)
	seedFakeTGCreds(t, svc, false, true)

	// Reject channel targets
	if _, err := svc.CreateKeywordRule(ctx, KeywordRule{
		Name: "NoChannel", TargetPeerID: 999, TargetType: "channel", Keyword: "hi", MatchType: "contains", ResponseText: "ok", Enabled: true,
	}); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("expected channel target rejected, got %v", err)
	}

	// Unit test ExtractLastNumericValue edge cases: last match, commas, reject trailing dot/comma
	if v, _, ok := ExtractLastNumericValue("积分：500  积分: 1,250.5 积分：2,400 元", "积分"); !ok || v != 2400 {
		t.Fatalf("expected last valid numeric=2400, got v=%d ok=%v", v, ok)
	}
	if _, _, ok := ExtractLastNumericValue("积分: 1200.5", "积分"); ok {
		t.Fatalf("expected decimal 1200.5 rejected by trailing boundary check")
	}
	if _, _, ok := ExtractLastNumericValue("积分: 1200,", "积分"); ok {
		t.Fatalf("expected trailing comma 1200, rejected by boundary check")
	}

	// Create rules on peer 5001 (priority ASC, first match wins):
	// Rule 1 (prio 10): exact "签到开始" (tests fullwidth normalization & exact)
	_, err := svc.CreateKeywordRule(ctx, KeywordRule{
		Name: "Exact", TargetPeerID: 5001, TargetType: "group", Keyword: "HELLO!", MatchType: "exact", ResponseText: "/exact", CooldownSeconds: 30, Priority: 10, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Rule 2 (prio 20): numeric_gte non-repeating (hysteresis)
	numRule, err := svc.CreateKeywordRule(ctx, KeywordRule{
		Name: "ScoreOnce", TargetPeerID: 5001, TargetType: "group", Keyword: "当前积分", MatchType: "numeric_gte",
		ResponseText: "/redeem", CooldownSeconds: 0, NumericThreshold: 1000, NumericRepeat: false, Priority: 20, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Rule 3 (prio 30): regex
	_, err = svc.CreateKeywordRule(ctx, KeywordRule{
		Name: "Regex", TargetPeerID: 5001, TargetType: "group", Keyword: `(?i)code-[0-9]{4}`, MatchType: "regex",
		ResponseText: "/claim", CooldownSeconds: 0, Priority: 30, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Ignore outgoing & service messages
	if matched, _ := svc.ProcessIncomingMessageSync(ctx, IncomingMessage{PeerID: 5001, MessageID: 1, Text: "hello!", Out: true}); matched {
		t.Fatal("outgoing message must be ignored")
	}
	if matched, _ := svc.ProcessIncomingMessageSync(ctx, IncomingMessage{PeerID: 5001, MessageID: 2, Text: "hello!", IsService: true}); matched {
		t.Fatal("service message must be ignored")
	}

	// Fullwidth exact match + cooldown + dedupe
	if matched, err := svc.ProcessIncomingMessageSync(ctx, IncomingMessage{PeerID: 5001, MessageID: 10, Text: "　ＨＥＬＬＯ！ "}); err != nil || !matched {
		t.Fatalf("expected fullwidth exact match, got matched=%v err=%v", matched, err)
	}
	if fakeClient.sentCount() != 1 {
		t.Fatalf("expected 1 sent reply, got %d", fakeClient.sentCount())
	}
	// Same (peer_id, message_id=10) duplicate -> deduped (must NOT send or insert another history row)
	if matched, err := svc.ProcessIncomingMessageSync(ctx, IncomingMessage{PeerID: 5001, MessageID: 10, Text: "hello!"}); err != nil || matched {
		t.Fatalf("expected duplicate msg_id=10 ignored, got matched=%v err=%v", matched, err)
	}
	// New message within 30s cooldown -> skipped history, NOT sent
	if matched, err := svc.ProcessIncomingMessageSync(ctx, IncomingMessage{PeerID: 5001, MessageID: 11, Text: "hello!"}); err != nil || !matched {
		t.Fatalf("expected cooldown match handled, got matched=%v err=%v", matched, err)
	}
	if fakeClient.sentCount() != 1 {
		t.Fatalf("cooldown skip must NOT send message, got sent=%d", fakeClient.sentCount())
	}
	skippedHist, _ := svc.ListKeywordHistory(ctx, 0, 5001, "skipped", 10)
	if len(skippedHist) != 1 {
		t.Fatalf("expected 1 skipped history row during cooldown, got %d", len(skippedHist))
	}

	// numeric_gte hysteresis (numeric_repeat=false):
	// 1) 1200 >= 1000 while armed -> fires & disarms
	if matched, err := svc.ProcessIncomingMessageSync(ctx, IncomingMessage{PeerID: 5001, MessageID: 20, Text: "当前积分：500\n当前积分：1,200"}); err != nil || !matched {
		t.Fatalf("expected numeric_gte initial trigger, got matched=%v err=%v", matched, err)
	}
	if fakeClient.sentCount() != 2 {
		t.Fatalf("expected 2 sent replies, got %d", fakeClient.sentCount())
	}
	rState, _ := svc.store.GetKeywordRule(ctx, numRule.ID)
	if rState.ThresholdArmed || rState.LastObservedValue == nil || *rState.LastObservedValue != 1200 {
		t.Fatalf("expected disarmed with last_observed=1200, got %+v", rState)
	}

	// 2) 1500 >= 1000 while disarmed -> must NOT fire
	if matched, err := svc.ProcessIncomingMessageSync(ctx, IncomingMessage{PeerID: 5001, MessageID: 21, Text: "当前积分: 1500"}); err != nil || matched {
		t.Fatalf("expected disarmed rule NOT to fire at 1500, got matched=%v err=%v", matched, err)
	}

	// 3) 800 < 1000 -> re-arms without firing
	if matched, err := svc.ProcessIncomingMessageSync(ctx, IncomingMessage{PeerID: 5001, MessageID: 22, Text: "当前积分: 800"}); err != nil || matched {
		t.Fatalf("expected drop below threshold to re-arm without firing, got matched=%v err=%v", matched, err)
	}
	rState, _ = svc.store.GetKeywordRule(ctx, numRule.ID)
	if !rState.ThresholdArmed {
		t.Fatal("expected rule to be re-armed after dropping below threshold")
	}

	// 4) 1100 >= 1000 after re-arm -> fires again & disarms
	if matched, err := svc.ProcessIncomingMessageSync(ctx, IncomingMessage{PeerID: 5001, MessageID: 23, Text: "当前积分: 1100"}); err != nil || !matched {
		t.Fatalf("expected fire after re-arm, got matched=%v err=%v", matched, err)
	}
	if fakeClient.sentCount() != 3 {
		t.Fatalf("expected 3 sent replies, got %d", fakeClient.sentCount())
	}

	// 5) Manual rearm -> arms disarmed rule immediately
	rearmed, err := svc.RearmKeywordRule(ctx, numRule.ID)
	if err != nil || !rearmed.ThresholdArmed {
		t.Fatalf("expected manual rearm to succeed, got %+v err=%v", rearmed, err)
	}

	// 6) numeric_repeat=true on another peer fires every time
	_, err = svc.CreateKeywordRule(ctx, KeywordRule{
		Name: "ScoreRepeat", TargetPeerID: 5002, TargetType: "bot", Keyword: "点数", MatchType: "numeric_gte",
		ResponseText: "/go", CooldownSeconds: 0, NumericThreshold: 50, NumericRepeat: true, Priority: 10, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = svc.ProcessIncomingMessageSync(ctx, IncomingMessage{PeerID: 5002, MessageID: 1, Text: "点数: 60"})
	_, _ = svc.ProcessIncomingMessageSync(ctx, IncomingMessage{PeerID: 5002, MessageID: 2, Text: "点数: 70"})
	if fakeClient.sentCount() != 5 {
		t.Fatalf("expected numeric_repeat=true to fire twice (total 5), got %d", fakeClient.sentCount())
	}

	// 7) Regex match + ChatWriteForbidden (ErrPermissionDenied) -> auto-disables keywords_enabled=0 & stop_state=permission_denied
	sendErr = ErrPermissionDenied
	_, err = svc.ProcessIncomingMessageSync(ctx, IncomingMessage{PeerID: 5001, MessageID: 30, Text: "gift CODE-9876 now"})
	if !errors.Is(err, ErrPermissionDenied) {
		t.Fatalf("expected ErrPermissionDenied, got %v", err)
	}
	cfg, _ := svc.GetTelegramConfig(ctx)
	if cfg.KeywordsEnabled || cfg.KeywordsStopState != "permission_denied" {
		t.Fatalf("expected keywords disabled with stop_state=permission_denied, got %+v", cfg)
	}
	if len(alerts) == 0 || !strings.Contains(alerts[0], "telegram_keyword_safety_stop") {
		t.Fatalf("expected permission_denied safety stop alert, got %v", alerts)
	}
}

// ==================== 4. WeCom Dynamic IP & CookieCloud Tests ====================

func TestWeComIPConsensusPlanIPsAndWebhookGuard(t *testing.T) {
	mgr := openTestDB(t)
	ctx := context.Background()

	// PlanIPs unit checks (rotate / append / overwrite + delimiter split)
	gotRotate := PlanIPs([]string{"198.51.100.1；203.0.113.5, 198.51.100.1"}, "203.0.113.5", "203.0.113.9", "rotate")
	if strings.Join(gotRotate, ";") != "198.51.100.1;203.0.113.9" {
		t.Fatalf("unexpected rotate result: %v", gotRotate)
	}
	gotAppend := PlanIPs([]string{"198.51.100.1 203.0.113.5"}, "203.0.113.5", "203.0.113.9", "append")
	if strings.Join(gotAppend, ";") != "198.51.100.1;203.0.113.5;203.0.113.9" {
		t.Fatalf("unexpected append result: %v", gotAppend)
	}
	gotOverwrite := PlanIPs([]string{"198.51.100.1", "203.0.113.5"}, "203.0.113.5", "203.0.113.9", "overwrite")
	if strings.Join(gotOverwrite, ";") != "203.0.113.9" {
		t.Fatalf("unexpected overwrite result: %v", gotOverwrite)
	}

	// Private / loopback / CGNAT / multi-IP rejection
	for _, bad := range []string{"127.0.0.1", "10.0.0.5", "172.16.0.10", "100.64.0.1", "203.0.113.1 and 198.51.100.2"} {
		if ip, err := ExtractSinglePublicIPv4(bad); err == nil {
			t.Fatalf("expected %q rejected, got %q", bad, ip)
		}
	}

	// Setup 4 mock IP sources
	var responses [4]string
	var respMu sync.RWMutex
	setResponses := func(a, b, c, d string) {
		respMu.Lock()
		responses = [4]string{a, b, c, d}
		respMu.Unlock()
	}

	var servers [4]*httptest.Server
	var urls []string
	for i := 0; i < 4; i++ {
		idx := i
		servers[i] = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			respMu.RLock()
			body := responses[idx]
			respMu.RUnlock()
			_, _ = w.Write([]byte(body))
		}))
		t.Cleanup(servers[i].Close)
		urls = append(urls, servers[i].URL)
	}

	var webhookPayload map[string]any
	var webhookHits atomic.Int32
	webhookSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		webhookHits.Add(1)
		_ = json.NewDecoder(r.Body).Decode(&webhookPayload)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(webhookSrv.Close)

	redirectWebhookSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, webhookSrv.URL, http.StatusFound)
	}))
	t.Cleanup(redirectWebhookSrv.Close)

	var alerts []string
	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer, []byte("test-secret-key-0123456789")),
		WithAllowPrivateNetworkForTest(true),
		WithIPSourcesForTest(urls),
		WithAlertFunc(func(ctx context.Context, eventType, message string) error {
			alerts = append(alerts, eventType+":"+message)
			return nil
		}),
	)

	// Mode "overwrite" MUST require confirm_overwrite=true
	overwriteMode := "overwrite"
	if _, err := svc.UpdateWeComIPConfig(ctx, WeComIPConfigUpdateRequest{Mode: &overwriteMode}); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("expected overwrite without confirm_overwrite rejected, got %v", err)
	}
	if _, err := svc.UpdateWeComIPConfig(ctx, WeComIPConfigUpdateRequest{Mode: &overwriteMode, ConfirmOverwrite: true}); err != nil {
		t.Fatalf("expected overwrite with confirm_overwrite accepted, got %v", err)
	}
	rotateMode := "rotate"
	if _, err := svc.UpdateWeComIPConfig(ctx, WeComIPConfigUpdateRequest{
		Mode:       &rotateMode,
		WebhookURL: webhookSrv.URL + "?token=super-secret-token",
	}); err != nil {
		t.Fatalf("UpdateWeComIPConfig rotate: %v", err)
	}

	// 1. 3-of-4 consensus succeeds & triggers alert + webhook
	setResponses("203.0.113.10", "当前 IP：203.0.113.10 来自测试", "203.0.113.10", "10.0.0.1")
	res1, err := svc.RunWeComIPCheck(ctx, "manual")
	if err != nil || res1.ConsensusIP != "203.0.113.10" || !res1.Changed || !res1.AlertSent || !res1.WebhookSent {
		t.Fatalf("unexpected 3-of-4 result: res=%+v err=%v", res1, err)
	}
	if webhookHits.Load() != 1 || webhookPayload["detected_ip"] != "203.0.113.10" {
		t.Fatalf("unexpected webhook payload: %+v", webhookPayload)
	}

	// 2. 2-2 tie MUST fail closed and MUST NOT overwrite last_detected_ip!
	setResponses("203.0.113.20", "203.0.113.20", "198.51.100.30", "198.51.100.30")
	if _, err := svc.RunWeComIPCheck(ctx, "manual"); !errors.Is(err, ErrConsensusFailed) {
		t.Fatalf("expected 2-2 tie ErrConsensusFailed, got %v", err)
	}
	cfgAfterTie, _ := svc.GetWeComIPConfig(ctx)
	if cfgAfterTie.LastDetectedIP != "203.0.113.10" {
		t.Fatalf("fail-closed violation: last_detected_ip overwritten to %q", cfgAfterTie.LastDetectedIP)
	}

	// 3. No-redirect webhook guard blocks 302
	if err := svc.postWeComWebhook(ctx, redirectWebhookSrv.URL, map[string]any{"x": 1}); !errors.Is(err, ErrSSRFBlocked) {
		t.Fatalf("expected webhook redirect blocked with ErrSSRFBlocked, got %v", err)
	}

	// 4. SSRF guard (with allowPrivate=false) blocks loopback/private URLs
	if _, err := ValidateExternalURL("http://127.0.0.1:8080/hook", false); !errors.Is(err, ErrSSRFBlocked) {
		t.Fatalf("expected loopback blocked, got %v", err)
	}
	if _, err := ValidateExternalURL("http://10.0.0.1/hook", false); !errors.Is(err, ErrSSRFBlocked) {
		t.Fatalf("expected private IP blocked, got %v", err)
	}

	// 5. Verify Cache-Control: private, no-store on GET and PUT /wecom-ip/config
	r := chi.NewRouter()
	svc.MountRoutes(r)
	getRec := httptest.NewRecorder()
	r.ServeHTTP(getRec, httptest.NewRequest(http.MethodGet, "/api/subscription-center/automation/wecom-ip/config", nil))
	if cc := getRec.Header().Get("Cache-Control"); cc != "private, no-store" {
		t.Fatalf("GET /wecom-ip/config Cache-Control=%q want private, no-store", cc)
	}
	putRec := httptest.NewRecorder()
	r.ServeHTTP(putRec, httptest.NewRequest(http.MethodPut, "/api/subscription-center/automation/wecom-ip/config", bytes.NewBufferString(`{"mode":"rotate"}`)))
	if cc := putRec.Header().Get("Cache-Control"); cc != "private, no-store" {
		t.Fatalf("PUT /wecom-ip/config Cache-Control=%q want private, no-store", cc)
	}
}

func pkcs7PadForTest(data []byte, blockSize int) []byte {
	pad := blockSize - (len(data) % blockSize)
	out := make([]byte, len(data)+pad)
	copy(out, data)
	for i := len(data); i < len(out); i++ {
		out[i] = byte(pad)
	}
	return out
}

func encryptCookieCloudSaltedForTest(plain []byte, uuidStr, password string, salt []byte) string {
	passphrase := cookieCloudPassphrase(uuidStr, password)
	key, iv := evpBytesToKeyMD5(passphrase, salt)
	block, _ := aes.NewCipher(key)
	padded := pkcs7PadForTest(plain, aes.BlockSize)
	ct := make([]byte, len(padded))
	cipher.NewCBCEncrypter(block, iv).CryptBlocks(ct, padded)
	full := append([]byte("Salted__"), salt...)
	full = append(full, ct...)
	return base64.StdEncoding.EncodeToString(full)
}

func encryptCookieCloudUnsaltedForTest(plain []byte, uuidStr, password string) string {
	passphrase := cookieCloudPassphrase(uuidStr, password)
	iv := make([]byte, aes.BlockSize)
	block, _ := aes.NewCipher(passphrase)
	padded := pkcs7PadForTest(plain, aes.BlockSize)
	ct := make([]byte, len(padded))
	cipher.NewCBCEncrypter(block, iv).CryptBlocks(ct, padded)
	return base64.StdEncoding.EncodeToString(ct)
}

func TestCookieCloudSaltedUnsaltedPKCS7FilterAndRedaction(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	futureExp := float64(now.Add(24 * time.Hour).Unix())
	pastExp := float64(now.Add(-2 * time.Hour).Unix())

	secretCookieValue := "VERY_SENSITIVE_WECOM_COOKIE_VALUE_999"
	payloadBytes, _ := json.Marshal(map[string]any{
		"cookie_data": map[string]any{
			"work.weixin.qq.com": []map[string]any{
				{"name": "wwrtx.sid", "value": secretCookieValue, "domain": ".work.weixin.qq.com", "expirationDate": futureExp},
				{"name": "expired_tok", "value": "old", "domain": "work.weixin.qq.com", "expirationDate": pastExp},
				{"name": "session_only", "value": "sess", "domain": "work.weixin.qq.com", "expirationDate": 0},
			},
			"other.example.com": []map[string]any{
				{"name": "other", "value": "nope", "domain": "other.example.com", "expirationDate": futureExp},
			},
		},
	})

	uuidStr := "my-cc-uuid"
	pass := "my-cc-password"

	// 1. OpenSSL Salted__ EVP_BytesToKey AES-256-CBC
	saltedEnc := encryptCookieCloudSaltedForTest(payloadBytes, uuidStr, pass, []byte("12345678"))
	plain1, err := DecryptCookieCloudPayload(saltedEnc, uuidStr, pass)
	if err != nil {
		t.Fatalf("Salted__ decrypt failed: %v", err)
	}
	sum1, err := summarizeWeComCookies(plain1, now)
	if err != nil || !sum1.OK || sum1.CookieCount != 2 {
		t.Fatalf("unexpected Salted__ summary: %+v err=%v", sum1, err)
	}
	rawJSON, _ := json.Marshal(sum1)
	if strings.Contains(string(rawJSON), secretCookieValue) || strings.Contains(string(rawJSON), "wwrtx.sid") {
		t.Fatalf("CookieCloudSummary leaked plaintext cookie: %s", string(rawJSON))
	}

	// 2. Non-salted fallback AES-128-CBC zero IV
	unsaltedEnc := encryptCookieCloudUnsaltedForTest(payloadBytes, uuidStr, pass)
	plain2, err := DecryptCookieCloudPayload(unsaltedEnc, uuidStr, pass)
	if err != nil {
		t.Fatalf("Non-salted decrypt failed: %v", err)
	}
	sum2, err := summarizeWeComCookies(plain2, now)
	if err != nil || !sum2.OK || sum2.CookieCount != 2 {
		t.Fatalf("unexpected non-salted summary: %+v err=%v", sum2, err)
	}

	// 3. Invalid PKCS7 padding / wrong password must fail with ErrCookieCloudDecrypt
	if _, err := DecryptCookieCloudPayload(saltedEnc, uuidStr, "wrong-password"); !errors.Is(err, ErrCookieCloudDecrypt) {
		t.Fatalf("expected ErrCookieCloudDecrypt on wrong password, got %v", err)
	}

	// 4. URL validation rejects userinfo, query, fragment, and private hosts
	for _, badURL := range []string{
		"https://user:pass@cc.example.com",
		"https://cc.example.com?foo=bar",
		"https://cc.example.com#frag",
		"http://127.0.0.1:8088",
		"ftp://cc.example.com",
	} {
		if _, err := ValidateCookieCloudURL(badURL, false); err == nil {
			t.Fatalf("expected CookieCloud URL %q rejected", badURL)
		}
	}

	// 5. End-to-end HTTP fetch via httptest.Server (with allowPrivate seam)
	ccSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/get/"+uuidStr {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"encrypted": saltedEnc})
	}))
	defer ccSrv.Close()

	sumHTTP, err := FetchCookieCloudSummary(context.Background(), ccSrv.URL, uuidStr, pass, true, nil, now)
	if err != nil || !sumHTTP.OK || sumHTTP.CookieCount != 2 {
		t.Fatalf("FetchCookieCloudSummary failed: %+v err=%v", sumHTTP, err)
	}
}

// ==================== 5. Encryption & Decrypt-Failure Preservation Tests ====================

func TestEncryptionAndDecryptFailurePreservesRawCiphertext(t *testing.T) {
	mgr := openTestDB(t)
	ctx := context.Background()

	keyA := []byte("original-secret-key-A-0123456789")
	keyB := []byte("rotated-wrong-key-B-9876543210")

	svcA := NewService(WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer, keyA))
	_, err := svcA.UpdateTelegramConfig(ctx, TelegramConfigUpdateRequest{
		APIID:         "987654",
		APIHash:       "hash-secret-value",
		SessionString: "session-secret-value",
	})
	if err != nil {
		t.Fatalf("svcA UpdateTelegramConfig: %v", err)
	}
	_, err = svcA.UpdateWeComIPConfig(ctx, WeComIPConfigUpdateRequest{
		CookieCloudUUID:     "uuid-secret",
		CookieCloudPassword: "pass-secret",
		WebhookURL:          "https://hook.example.com/secret-path",
	})
	if err != nil {
		t.Fatalf("svcA UpdateWeComIPConfig: %v", err)
	}

	// Verify DB holds enc:v1: ciphertext and zero plaintext
	var rawAPIHash, rawWebhook string
	if err := mgr.MediaHub.Reader.QueryRowContext(ctx, `SELECT api_hash_enc FROM telegram_automation_config WHERE id = 1`).Scan(&rawAPIHash); err != nil {
		t.Fatal(err)
	}
	if err := mgr.MediaHub.Reader.QueryRowContext(ctx, `SELECT webhook_url_enc FROM wecom_ip_config WHERE id = 1`).Scan(&rawWebhook); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(rawAPIHash, encPrefix) || strings.Contains(rawAPIHash, "hash-secret-value") {
		t.Fatalf("expected encrypted api_hash_enc, got %q", rawAPIHash)
	}
	if !strings.HasPrefix(rawWebhook, encPrefix) || strings.Contains(rawWebhook, "secret-path") {
		t.Fatalf("expected encrypted webhook_url_enc, got %q", rawWebhook)
	}

	// Open service with wrong key (decryption fails) -> view still reports has_* = true with "****"
	svcB := NewService(WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer, keyB))
	tgViewB, err := svcB.GetTelegramConfig(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !tgViewB.HasAPIHash || tgViewB.APIHashMasked != "****" || !tgViewB.HasSessionString {
		t.Fatalf("expected has_*=true & masked placeholder on decrypt failure, got %+v", tgViewB)
	}
	wcViewB, err := svcB.GetWeComIPConfig(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !wcViewB.HasWebhookURL || wcViewB.WebhookURLMasked != "****" || !wcViewB.HasCookieCloudUUID {
		t.Fatalf("expected wecom has_*=true & masked placeholder on decrypt failure, got %+v", wcViewB)
	}

	// Update non-secret field while omitting secret plaintext & without Clear* -> raw ciphertext MUST be preserved verbatim!
	en := true
	if _, err := svcB.UpdateTelegramConfig(ctx, TelegramConfigUpdateRequest{TasksEnabled: &en}); err != nil {
		t.Fatalf("svcB update non-secret: %v", err)
	}
	if _, err := svcB.UpdateWeComIPConfig(ctx, WeComIPConfigUpdateRequest{Enabled: &en}); err != nil {
		t.Fatalf("svcB wecom update non-secret: %v", err)
	}

	var afterAPIHash, afterWebhook string
	_ = mgr.MediaHub.Reader.QueryRowContext(ctx, `SELECT api_hash_enc FROM telegram_automation_config WHERE id = 1`).Scan(&afterAPIHash)
	_ = mgr.MediaHub.Reader.QueryRowContext(ctx, `SELECT webhook_url_enc FROM wecom_ip_config WHERE id = 1`).Scan(&afterWebhook)
	if afterAPIHash != rawAPIHash {
		t.Fatalf("raw api_hash_enc was clobbered on decrypt-failure save!")
	}
	if afterWebhook != rawWebhook {
		t.Fatalf("raw webhook_url_enc was clobbered on decrypt-failure save!")
	}

	// Reopen with original key -> original plaintext still decrypts intact!
	origTG, _ := svcA.store.GetTelegramConfig(ctx)
	if origTG.APIHash != "hash-secret-value" || origTG.SessionString != "session-secret-value" {
		t.Fatalf("original TG secrets not intact after key-mismatch save: %+v", origTG)
	}
	origWC, _ := svcA.store.GetWeComIPConfig(ctx)
	if origWC.WebhookURL != "https://hook.example.com/secret-path" {
		t.Fatalf("original WeCom webhook not intact after key-mismatch save: %+v", origWC)
	}

	// Explicit Clear* clears ciphertext
	if _, err := svcB.UpdateTelegramConfig(ctx, TelegramConfigUpdateRequest{ClearAPIHash: true}); err != nil {
		t.Fatal(err)
	}
	tgAfterClear, _ := svcB.GetTelegramConfig(ctx)
	if tgAfterClear.HasAPIHash {
		t.Fatal("expected ClearAPIHash to clear ciphertext")
	}
}

func TestKeywordQueueBoundReorderDiscoverAndHTTPDefaults(t *testing.T) {
	mgr := openTestDB(t)
	ctx := context.Background()

	fakeClient := &fakeMTProtoClient{
		dialogs: []Dialog{
			{PeerID: 1, Name: "BotA", Type: "bot", CanSend: true},
			{PeerID: 2, Name: "GroupA", Type: "group", CanSend: true},
			{PeerID: 3, Name: "ChanA", Type: "channel", CanSend: true},
		},
	}

	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer, []byte("test-secret-key-0123456789")),
		WithMTProtoFactory(func(ctx context.Context, cfg MTProtoConfig) (MTProtoClient, error) {
			return fakeClient, nil
		}),
	)
	seedFakeTGCreds(t, svc, false, true)

	// 1. DiscoverDialogs: tasks gets all 3; keywordsOnly filters out channel (2 returned)
	allDialogs, err := svc.DiscoverDialogs(ctx, false)
	if err != nil || len(allDialogs) != 3 {
		t.Fatalf("expected 3 dialogs for tasks, got %d err=%v", len(allDialogs), err)
	}
	kwDialogs, err := svc.DiscoverDialogs(ctx, true)
	if err != nil || len(kwDialogs) != 2 {
		t.Fatalf("expected 2 dialogs for keywords (no channel), got %d err=%v", len(kwDialogs), err)
	}

	// 2. HTTP POST /tg-keywords/rules without cooldown_seconds defaults to 30, and rearm rejects non-numeric_gte
	r := chi.NewRouter()
	svc.MountRoutes(r)
	rec := httptest.NewRecorder()
	body := `{"name":"DefaultCD","target_peer_id":7001,"target_type":"group","keyword":"ping","match_type":"contains","response_text":"pong","enabled":true}`
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/subscription-center/automation/tg-keywords/rules", bytes.NewBufferString(body)))
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST /tg-keywords/rules = %d: %s", rec.Code, rec.Body.String())
	}
	var createResp struct {
		Data KeywordRule `json:"data"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &createResp)
	if createResp.Data.CooldownSeconds != 30 {
		t.Fatalf("expected default cooldown_seconds=30, got %d", createResp.Data.CooldownSeconds)
	}

	rearmRec := httptest.NewRecorder()
	r.ServeHTTP(rearmRec, httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/subscription-center/automation/tg-keywords/rules/%d/rearm", createResp.Data.ID), nil))
	if rearmRec.Code != http.StatusBadRequest {
		t.Fatalf("expected non-numeric_gte rearm 400, got %d", rearmRec.Code)
	}

	// 3. ReorderKeywordRules updates priority order
	r2, err := svc.CreateKeywordRule(ctx, KeywordRule{
		Name: "Second", TargetPeerID: 7002, TargetType: "group", Keyword: "hi", MatchType: "contains", ResponseText: "yo", CooldownSeconds: 0, Priority: 50, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.ReorderKeywordRules(ctx, []int64{r2.ID, createResp.Data.ID}); err != nil {
		t.Fatal(err)
	}
	rules, _ := svc.ListKeywordRules(ctx)
	if len(rules) < 2 || rules[0].ID != r2.ID {
		t.Fatalf("expected r2 first after reorder, got %+v", rules)
	}

	// 4. Bounded queue (100) overflow marks 101st message skipped without blocking
	for i := int64(1); i <= KeywordQueueLimit+1; i++ {
		if _, err := svc.HandleIncomingMessage(ctx, IncomingMessage{
			PeerID: 7002, MessageID: i, Text: "hi there",
		}); err != nil {
			t.Fatalf("HandleIncomingMessage #%d err: %v", i, err)
		}
	}
	skipped, _ := svc.ListKeywordHistory(ctx, r2.ID, 7002, "skipped", 10)
	if len(skipped) != 1 {
		t.Fatalf("expected 1 skipped history row on bounded queue overflow, got %d", len(skipped))
	}
}

// ==================== 6. Blind Audit & Codex Regression Tests ====================

func TestP1_1_Int64StringJSONRoundTrip(t *testing.T) {
	const maxPos = int64(9223372036854775807)
	const negHash = int64(-7319283746519283741)

	d := Dialog{
		PeerID:     Int64String(maxPos),
		AccessHash: Int64String(negHash),
		Username:   "big_bot",
		Name:       "BigBot",
		Type:       "bot",
		CanSend:    true,
	}
	raw, err := json.Marshal(d)
	if err != nil {
		t.Fatalf("marshal Dialog: %v", err)
	}
	// MUST marshal as JSON strings, never unquoted numbers!
	if !strings.Contains(string(raw), `"target_peer_id":"9223372036854775807"`) {
		t.Fatalf("expected target_peer_id marshaled as string, got %s", raw)
	}
	if !strings.Contains(string(raw), `"target_access_hash":"-7319283746519283741"`) {
		t.Fatalf("expected target_access_hash marshaled as string, got %s", raw)
	}

	var decodedStr ScheduledTask
	if err := json.Unmarshal([]byte(`{"target_peer_id":"9223372036854775807","target_access_hash":"-7319283746519283741"}`), &decodedStr); err != nil {
		t.Fatalf("unmarshal string: %v", err)
	}
	if int64(decodedStr.TargetPeerID) != maxPos || int64(decodedStr.TargetAccessHash) != negHash {
		t.Fatalf("string round-trip mismatch: peer=%d hash=%d", decodedStr.TargetPeerID, decodedStr.TargetAccessHash)
	}

	var decodedNum KeywordRule
	if err := json.Unmarshal([]byte(`{"target_peer_id":9223372036854775807,"target_access_hash":-7319283746519283741}`), &decodedNum); err != nil {
		t.Fatalf("unmarshal number: %v", err)
	}
	if int64(decodedNum.TargetPeerID) != maxPos || int64(decodedNum.TargetAccessHash) != negHash {
		t.Fatalf("number round-trip mismatch: peer=%d hash=%d", decodedNum.TargetPeerID, decodedNum.TargetAccessHash)
	}
}

func TestP1_2_ListenMessagesSenderZeroAndBroadcastSafety(t *testing.T) {
	mgr := openTestDB(t)
	ctx := context.Background()
	now := time.Now().UTC()

	// 1. Broadcast / PeerChannel with m.Channel == nil AND non-nil &UserObj{ID: 0} MUST NOT produce peerID=0 or bypass channel filter.
	broadcastMsg := &telegram.NewMessage{
		ID:      101,
		Sender:  &telegram.UserObj{ID: 0},
		Channel: nil,
		Message: &telegram.MessageObj{
			ID:      101,
			PeerID:  &telegram.PeerChannel{ChannelID: 888888},
			Message: "trigger keyword",
		},
	}
	inc := extractIncomingMessage(broadcastMsg, now)
	if inc.PeerID != 888888 || inc.PeerType != "channel" {
		t.Fatalf("expected PeerID=888888 PeerType=channel when m.Channel==nil, got %+v", inc)
	}

	// 2. Supergroup with non-nil Sender MUST use Channel.ID, NEVER Sender.ID.
	supergroupMsg := &telegram.NewMessage{
		ID:      102,
		Sender:  &telegram.UserObj{ID: 55555, FirstName: "Alice"},
		Channel: &telegram.Channel{ID: 777777, Title: "MyGroup", Megagroup: true, Broadcast: false},
		Message: &telegram.MessageObj{
			ID:      102,
			PeerID:  &telegram.PeerChannel{ChannelID: 777777},
			Message: "hello group",
		},
	}
	incGroup := extractIncomingMessage(supergroupMsg, now)
	if incGroup.PeerID != 777777 || incGroup.PeerType != "group" {
		t.Fatalf("expected supergroup PeerID=777777 PeerType=group, got %+v", incGroup)
	}

	// 3. Empty message with gogram's default &UserObj{ID: 0} MUST yield PeerID=0 and MUST NOT match rules of other chats!
	zeroMsg := &telegram.NewMessage{
		ID:      103,
		Sender:  &telegram.UserObj{ID: 0},
		Message: &telegram.MessageObj{ID: 103, Message: "trigger keyword"},
	}
	incZero := extractIncomingMessage(zeroMsg, now)
	if incZero.PeerID != 0 {
		t.Fatalf("expected PeerID=0 for unknown peer, got %d", incZero.PeerID)
	}

	fakeClient := &fakeMTProtoClient{}
	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer, []byte("test-secret-key-0123456789")),
		WithMTProtoFactory(func(ctx context.Context, cfg MTProtoConfig) (MTProtoClient, error) {
			return fakeClient, nil
		}),
	)
	seedFakeTGCreds(t, svc, false, true)

	_, err := svc.CreateKeywordRule(ctx, KeywordRule{
		Name: "OtherChatRule", TargetPeerID: 99999, TargetType: "group",
		Keyword: "trigger keyword", MatchType: "contains", ResponseText: "boom", Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	// ListEnabledKeywordRulesByPeer(ctx, 0) MUST return empty even though rule 99999 exists.
	zeroRules, err := svc.store.ListEnabledKeywordRulesByPeer(ctx, 0)
	if err != nil || len(zeroRules) != 0 {
		t.Fatalf("expected ListEnabledKeywordRulesByPeer(0) empty, got %d err=%v", len(zeroRules), err)
	}

	// PeerID=0 and PeerType="channel" MUST NOT trigger OtherChatRule.
	if matched, _ := svc.ProcessIncomingMessageSync(ctx, incZero); matched {
		t.Fatal("PeerID=0 message must NOT trigger cross-chat rules")
	}
	if matched, _ := svc.ProcessIncomingMessageSync(ctx, inc); matched {
		t.Fatal("channel message (m.Channel==nil) must NOT bypass broadcast filter")
	}
	if fakeClient.sentCount() != 0 {
		t.Fatalf("expected 0 messages sent, got %d", fakeClient.sentCount())
	}
}

func TestP1_3_SingleSessionConfigReloadAndConnectSafetyStop(t *testing.T) {
	mgr := openTestDB(t)
	ctx := context.Background()

	var (
		mu             sync.Mutex
		createdClients []*fakeMTProtoClient
		createdCfgs    []MTProtoConfig
		connectErr     error
		alerts         []string
	)

	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer, []byte("test-secret-key-0123456789")),
		WithTaskSendGap(0),
		WithListenerIntervalsForTest(30*time.Millisecond, 50*time.Millisecond),
		WithAlertFunc(func(ctx context.Context, eventType, message string) error {
			mu.Lock()
			alerts = append(alerts, eventType+":"+message)
			mu.Unlock()
			return nil
		}),
		WithMTProtoFactory(func(ctx context.Context, cfg MTProtoConfig) (MTProtoClient, error) {
			mu.Lock()
			defer mu.Unlock()
			if connectErr != nil {
				return nil, connectErr
			}
			c := &fakeMTProtoClient{
				dialogs: []Dialog{{PeerID: 1, Name: "Bot1", Type: "bot", CanSend: true}},
			}
			createdClients = append(createdClients, c)
			createdCfgs = append(createdCfgs, cfg)
			return c, nil
		}),
	)
	seedFakeTGCreds(t, svc, true, true)

	// Start scheduler -> listener connects ONCE and holds the single shared session.
	svc.StartScheduler(ctx)
	waitUntil := func(cond func() bool, msg string) {
		t.Helper()
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			if cond() {
				return
			}
			time.Sleep(15 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for: %s", msg)
	}

	waitUntil(func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(createdClients) == 1
	}, "initial listener connect")

	// DiscoverDialogs & scheduled task reuse the active listener connection (still only 1 factory call!).
	if _, err := svc.DiscoverDialogs(ctx, false); err != nil {
		t.Fatalf("DiscoverDialogs reusing listener: %v", err)
	}
	task, _ := svc.CreateScheduledTask(ctx, ScheduledTask{
		Name: "ReuseTask", TargetPeerID: 1, TargetType: "bot", Message: "/hi", ScheduleType: "daily", DailyTime: "08:00", Enabled: true,
	})
	if _, err := svc.RunScheduledTaskManual(ctx, task.ID); err != nil {
		t.Fatalf("RunScheduledTaskManual reusing listener: %v", err)
	}
	mu.Lock()
	if len(createdClients) != 1 || createdClients[0].sentCount() != 1 {
		mu.Unlock()
		t.Fatalf("expected single shared MTProto connection (1 factory call, 1 sent), got clients=%d", len(createdClients))
	}
	firstClient := createdClients[0]
	mu.Unlock()

	// Codex #5071444182: Updating SessionString closes old listener and opens a new one with new credentials!
	if _, err := svc.UpdateTelegramConfig(ctx, TelegramConfigUpdateRequest{SessionString: "rotated-session-string-2"}); err != nil {
		t.Fatal(err)
	}
	waitUntil(func() bool {
		mu.Lock()
		defer mu.Unlock()
		firstClient.mu.Lock()
		closed := firstClient.closed
		firstClient.mu.Unlock()
		return closed && len(createdClients) == 2 && createdCfgs[1].SessionString == "rotated-session-string-2"
	}, "listener restart on credential change")

	// Codex #5071444182: Clearing credentials closes the active listener without reconnecting!
	mu.Lock()
	secondClient := createdClients[1]
	mu.Unlock()
	if _, err := svc.UpdateTelegramConfig(ctx, TelegramConfigUpdateRequest{ClearSessionString: true}); err != nil {
		t.Fatal(err)
	}
	waitUntil(func() bool {
		secondClient.mu.Lock()
		defer secondClient.mu.Unlock()
		return secondClient.closed
	}, "listener close on credential clear")

	// Codex #5071444199: Connect-time ErrSessionInvalid immediately triggers safety stop & alert!
	mu.Lock()
	connectErr = ErrSessionInvalid
	mu.Unlock()
	if _, err := svc.UpdateTelegramConfig(ctx, TelegramConfigUpdateRequest{SessionString: "revoked-session-string-3"}); err != nil {
		t.Fatal(err)
	}
	waitUntil(func() bool {
		cfg, _ := svc.GetTelegramConfig(ctx)
		return cfg != nil && !cfg.KeywordsEnabled && cfg.KeywordsStopState == "session_invalid"
	}, "connect-time session_invalid safety stop on keyword listener")

	mu.Lock()
	hasAlert := len(alerts) > 0
	mu.Unlock()
	if !hasAlert {
		t.Fatal("expected safety-stop alert on connect-time ErrSessionInvalid")
	}

	// Also verify connect-time ErrFloodWait on RunScheduledTaskManual trips tasks safety stop!
	mu.Lock()
	connectErr = &FloodWaitError{Wait: 60 * time.Second}
	mu.Unlock()
	_, err := svc.RunScheduledTaskManual(ctx, task.ID)
	if !errors.Is(err, ErrFloodWait) {
		t.Fatalf("expected ErrFloodWait on task connect, got %v", err)
	}
	cfgAfterTask, _ := svc.GetTelegramConfig(ctx)
	if cfgAfterTask.TasksEnabled || cfgAfterTask.TasksStopState != "flood_wait" {
		t.Fatalf("expected tasks safety stop on connect-time FloodWait, got %+v", cfgAfterTask)
	}

	svc.StopScheduler()
}

func TestP1_4_BurstCooldownRollbackMultiRuleRearmAndBufferedSafetyAbort(t *testing.T) {
	mgr := openTestDB(t)
	ctx := context.Background()

	var (
		mu      sync.Mutex
		sendErr error
	)
	fakeClient := &fakeMTProtoClient{
		sendErrFn: func(idx int, target Dialog, message string) error {
			mu.Lock()
			defer mu.Unlock()
			return sendErr
		},
	}

	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer, []byte("test-secret-key-0123456789")),
		WithMTProtoFactory(func(ctx context.Context, cfg MTProtoConfig) (MTProtoClient, error) {
			return fakeClient, nil
		}),
	)
	seedFakeTGCreds(t, svc, false, true)

	// 1. Codex #5071444162: Burst messages within cooldown BEFORE worker dispatches -> only 1 queued, rest skipped!
	burstRule, err := svc.CreateKeywordRule(ctx, KeywordRule{
		Name: "BurstCD", TargetPeerID: 6001, TargetType: "group",
		Keyword: "go", MatchType: "contains", ResponseText: "/go",
		CooldownSeconds: 60, Priority: 10, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	for i := int64(1); i <= 4; i++ {
		if _, err := svc.HandleIncomingMessage(ctx, IncomingMessage{PeerID: 6001, MessageID: i, Text: "go now"}); err != nil {
			t.Fatal(err)
		}
	}
	if len(svc.keywordQueue) != 1 {
		t.Fatalf("expected exactly 1 queued job in burst cooldown, got %d", len(svc.keywordQueue))
	}
	skips, _ := svc.ListKeywordHistory(ctx, burstRule.ID, 6001, "skipped", 10)
	if len(skips) != 3 {
		t.Fatalf("expected 3 cooldown-skipped rows during burst, got %d", len(skips))
	}
	// Drain queue cleanly before next test
	svc.drainResidualKeywordQueue("test cleanup")

	// 2. P1-4: Transient send failure MUST NOT permanently disarm numeric_gte!
	numRule, err := svc.CreateKeywordRule(ctx, KeywordRule{
		Name: "NumRollback", TargetPeerID: 6002, TargetType: "group",
		Keyword: "积分", MatchType: "numeric_gte", ResponseText: "/redeem",
		CooldownSeconds: 30, NumericThreshold: 1000, NumericRepeat: false, Priority: 20, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	sendErr = errors.New("temporary network failure")
	mu.Unlock()
	if _, err := svc.ProcessIncomingMessageSync(ctx, IncomingMessage{PeerID: 6002, MessageID: 1, Text: "积分: 1500"}); err == nil {
		t.Fatal("expected transient send error")
	}
	afterFail, _ := svc.store.GetKeywordRule(ctx, numRule.ID)
	if !afterFail.ThresholdArmed || afterFail.LastTriggeredAt != "" {
		t.Fatalf("failed send must restore threshold_armed=true and roll back cooldown, got %+v", afterFail)
	}

	// Next valid message succeeds & disarms cleanly.
	mu.Lock()
	sendErr = nil
	mu.Unlock()
	if matched, err := svc.ProcessIncomingMessageSync(ctx, IncomingMessage{PeerID: 6002, MessageID: 2, Text: "积分: 1500"}); err != nil || !matched {
		t.Fatalf("expected retry after rollback to succeed, matched=%v err=%v", matched, err)
	}
	afterOK, _ := svc.store.GetKeywordRule(ctx, numRule.ID)
	if afterOK.ThresholdArmed {
		t.Fatal("expected rule disarmed after successful send")
	}

	// 3. P1-4: Multi-rule starvation fix — higher-priority rule matching MUST NOT starve lower-priority numeric_gte re-arm!
	_, err = svc.CreateKeywordRule(ctx, KeywordRule{
		Name: "HighPrioContains", TargetPeerID: 6002, TargetType: "group",
		Keyword: "积分", MatchType: "contains", ResponseText: "/ack",
		CooldownSeconds: 0, Priority: 5, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Message has "积分: 500" -> matches HighPrioContains (prio 5) AND MUST still re-arm NumRollback (prio 20)!
	if matched, err := svc.ProcessIncomingMessageSync(ctx, IncomingMessage{PeerID: 6002, MessageID: 3, Text: "积分: 500"}); err != nil || !matched {
		t.Fatalf("expected high-prio match, matched=%v err=%v", matched, err)
	}
	rearmedByObs, _ := svc.store.GetKeywordRule(ctx, numRule.ID)
	if !rearmedByObs.ThresholdArmed {
		t.Fatal("lower-priority numeric_gte rule was starved and failed to re-arm on drop below threshold")
	}

	// 4. Codex #5071444172: Buffered jobs MUST abort after safety stop without sending!
	_, err = svc.CreateKeywordRule(ctx, KeywordRule{
		Name: "AbortRule", TargetPeerID: 6003, TargetType: "group",
		Keyword: "run", MatchType: "contains", ResponseText: "/run",
		CooldownSeconds: 0, Priority: 10, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	sentBefore := fakeClient.sentCount()
	j1, _, _ := svc.ReserveMatchingMessage(ctx, IncomingMessage{PeerID: 6003, MessageID: 1, Text: "run"})
	j2, _, _ := svc.ReserveMatchingMessage(ctx, IncomingMessage{PeerID: 6003, MessageID: 2, Text: "run"})
	j3, _, _ := svc.ReserveMatchingMessage(ctx, IncomingMessage{PeerID: 6003, MessageID: 3, Text: "run"})

	var calls int
	fakeClient.mu.Lock()
	fakeClient.sendErrFn = func(idx int, target Dialog, message string) error {
		calls++
		return &FloodWaitError{Wait: 120 * time.Second}
	}
	fakeClient.mu.Unlock()

	_ = svc.executeKeywordDispatch(ctx, *j1) // Trips flood_wait safety stop!
	_ = svc.executeKeywordDispatch(ctx, *j2) // Must abort without calling SendMessage!
	_ = svc.executeKeywordDispatch(ctx, *j3) // Must abort without calling SendMessage!

	if calls != 1 || fakeClient.sentCount() != sentBefore {
		t.Fatalf("expected buffered jobs aborted after safety stop (1 attempt only), got calls=%d", calls)
	}
	abortedHist, _ := svc.ListKeywordHistory(ctx, 0, 6003, "skipped", 10)
	if len(abortedHist) != 2 {
		t.Fatalf("expected 2 aborted/skipped buffered history rows, got %d", len(abortedHist))
	}
}

func TestP1_5_ProxyEncryptionRedactionAndP2Fixes(t *testing.T) {
	mgr := openTestDB(t)
	ctx := context.Background()

	// Codex #5071444189: HTTPS proxy without port defaults to 443!
	httpsProxy, err := parseGogramProxy("https://proxy.example.com")
	if err != nil || httpsProxy.Host != "proxy.example.com:443" {
		t.Fatalf("expected https proxy default port 443, got %v err=%v", httpsProxy, err)
	}
	httpProxy, err := parseGogramProxy("http://proxy.example.com")
	if err != nil || httpProxy.Host != "proxy.example.com:80" {
		t.Fatalf("expected http proxy default port 80, got %v err=%v", httpProxy, err)
	}

	// P2-5: encodeGogramSession rejects CGNAT and dc=0
	nonZeroKey := bytes.Repeat([]byte{0x42}, 256)
	if _, err := encodeGogramSession(nonZeroKey, 2, "100.64.0.1", 443, 123); err == nil {
		t.Fatal("expected CGNAT address rejected in encodeGogramSession")
	}
	if _, err := encodeGogramSession(nonZeroKey, 0, "149.154.167.50", 443, 123); err == nil {
		t.Fatal("expected dc=0 rejected in encodeGogramSession")
	}

	// P2-3: Fixed-width lease timestamp boundary (.500000000Z vs .000000000Z in same second!)
	var nowMu sync.Mutex
	curNow := time.Date(2026, 12, 28, 10, 0, 0, 500_000_000, time.UTC)
	lease := NewAccountLeaseStore(mgr.MediaHub.Writer, "boundary_lease", func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return curNow
	})
	owner1, ok, err := lease.Acquire(ctx, 10*time.Second) // expires at 10:00:10.500000000Z
	if err != nil || !ok {
		t.Fatalf("Acquire 1: ok=%v err=%v", ok, err)
	}
	// Move to 10:00:10.000000000Z (exact whole second, 500ms BEFORE expiry!)
	nowMu.Lock()
	curNow = time.Date(2026, 12, 28, 10, 0, 10, 0, time.UTC)
	nowMu.Unlock()
	if _, ok2, err := lease.Acquire(ctx, 10*time.Second); err != nil || ok2 {
		t.Fatalf("P2-3 regression: active lease expiring at .5Z was prematurely evicted at whole-second Z! ok=%v err=%v", ok2, err)
	}
	_ = lease.Release(ctx, owner1)

	// P1-5: Encrypt proxy_url_enc, mask userinfo in API, preserve on masked echo, redact in runtime errors
	const proxySecret = "socks5://alice:SuperSecretProxyPwd99@proxy.example.com:1080"
	fakeClient := &fakeMTProtoClient{
		discoverErr: fmt.Errorf("dial tcp via %s failed: auth rejected for %s", proxySecret, "hash-secret-value"),
		sendErrFn: func(idx int, target Dialog, message string) error {
			return fmt.Errorf("proxy %s refused connection", proxySecret)
		},
	}
	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer, []byte("test-secret-key-0123456789")),
		WithMTProtoFactory(func(ctx context.Context, cfg MTProtoConfig) (MTProtoClient, error) {
			return fakeClient, nil
		}),
	)

	view, err := svc.UpdateTelegramConfig(ctx, TelegramConfigUpdateRequest{
		APIID:         "123456",
		APIHash:       "hash-secret-value",
		SessionString: "session-secret-value",
		ProxyURL:      proxySecret,
	})
	if err != nil {
		t.Fatalf("UpdateTelegramConfig with proxy: %v", err)
	}
	if !view.HasProxyURL || view.ProxyURLMasked != "socks5://***@proxy.example.com:1080" {
		t.Fatalf("expected masked proxy URL without password, got %+v", view)
	}
	if strings.Contains(view.ProxyURLMasked, "SuperSecretProxyPwd99") || strings.Contains(view.ProxyURLMasked, "alice") {
		t.Fatalf("proxy userinfo leaked in view: %+v", view)
	}

	var rawProxyEnc string
	if err := mgr.MediaHub.Reader.QueryRowContext(ctx, `SELECT proxy_url_enc FROM telegram_automation_config WHERE id = 1`).Scan(&rawProxyEnc); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(rawProxyEnc, encPrefix) || strings.Contains(rawProxyEnc, "SuperSecretProxyPwd99") {
		t.Fatalf("expected proxy_url_enc encrypted at rest, got %q", rawProxyEnc)
	}

	// P2-5: Echoing masked APIID & ProxyURL succeeds without 400 and preserves ciphertext!
	if _, err := svc.UpdateTelegramConfig(ctx, TelegramConfigUpdateRequest{
		APIID:    view.APIIDMasked,
		ProxyURL: view.ProxyURLMasked,
	}); err != nil {
		t.Fatalf("echoing masked secrets should preserve ciphertext without 400, got %v", err)
	}

	// Runtime errors in DiscoverDialogs & scheduled task MUST scrub proxy password and API hash!
	if _, err := svc.DiscoverDialogs(ctx, false); err == nil || strings.Contains(err.Error(), "SuperSecretProxyPwd99") || strings.Contains(err.Error(), "hash-secret-value") {
		t.Fatalf("DiscoverDialogs leaked secret in error: %v", err)
	}
	task, _ := svc.CreateScheduledTask(ctx, ScheduledTask{
		Name: "RedactTask", TargetPeerID: 1, TargetType: "bot", Message: "/x", ScheduleType: "daily", DailyTime: "08:00", Enabled: true,
	})
	hist, err := svc.RunScheduledTaskManual(ctx, task.ID)
	if err == nil || strings.Contains(err.Error(), "SuperSecretProxyPwd99") {
		t.Fatalf("RunScheduledTaskManual leaked proxy password in error: %v", err)
	}
	if hist != nil && strings.Contains(hist.Message, "SuperSecretProxyPwd99") {
		t.Fatalf("task history leaked proxy password: %s", hist.Message)
	}

	// P2-2: Cache-Control: private, no-store on all automation routes
	r := chi.NewRouter()
	svc.MountRoutes(r)
	for _, path := range []string{
		"/api/subscription-center/automation/tg-tasks/config",
		"/api/subscription-center/automation/tg-keywords/rules",
		"/api/subscription-center/automation/wecom-ip/config",
	} {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if cc := rec.Header().Get("Cache-Control"); cc != "private, no-store" {
			t.Fatalf("GET %s Cache-Control=%q want private, no-store", path, cc)
		}
	}

	// P2-5: Editing numeric_gte rule's threshold resets threshold_armed=true
	nr, _ := svc.CreateKeywordRule(ctx, KeywordRule{
		Name: "EditReset", TargetPeerID: 8001, TargetType: "group", Keyword: "点数", MatchType: "numeric_gte",
		ResponseText: "/ok", NumericThreshold: 100, Enabled: true,
	})
	_ = svc.store.UpdateKeywordRuleThresholdState(ctx, nr.ID, false, nil, "disarmed", "disarmed", time.Now().UTC().Format(time.RFC3339Nano))
	updatedNR, err := svc.UpdateKeywordRule(ctx, nr.ID, KeywordRule{
		Name: "EditReset", TargetPeerID: 8001, TargetType: "group", Keyword: "点数", MatchType: "numeric_gte",
		ResponseText: "/ok", NumericThreshold: 200, Enabled: true,
	})
	if err != nil || !updatedNR.ThresholdArmed {
		t.Fatalf("expected editing numeric_gte threshold to reset threshold_armed=true, got %+v err=%v", updatedNR, err)
	}

	// P2-5: StopScheduler drains residual keywordQueue jobs and marks them skipped (not stuck queued)
	en := true
	_, _ = svc.UpdateTelegramConfig(ctx, TelegramConfigUpdateRequest{KeywordsEnabled: &en, ClearKeywordsStop: true})
	qRule, _ := svc.CreateKeywordRule(ctx, KeywordRule{
		Name: "DrainRule", TargetPeerID: 8002, TargetType: "group", Keyword: "drain", MatchType: "contains", ResponseText: "/d", Enabled: true,
	})
	_, _ = svc.HandleIncomingMessage(ctx, IncomingMessage{PeerID: 8002, MessageID: 77, Text: "drain me"})
	svc.StopScheduler()
	drainedHist, _ := svc.ListKeywordHistory(ctx, qRule.ID, 8002, "skipped", 10)
	if len(drainedHist) != 1 {
		t.Fatalf("expected StopScheduler to mark residual queued job skipped, got %d", len(drainedHist))
	}
}

func TestRound2_NoDeadlockImmediateDiscoverOnRotationAndStaleRollbackGuard(t *testing.T) {
	mgr := openTestDB(t)
	ctx := context.Background()

	// 1. P1-NEW-1 regression: Rotating SessionString while listener is active and calling
	// DiscoverDialogs IMMEDIATELY (without any waitUntil delay) MUST complete in < 1s without
	// AB-BA deadlock or ErrLeaseBusy!
	var (
		mu             sync.Mutex
		connectedCount int
	)
	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer, []byte("test-secret-key-0123456789")),
		WithListenerIntervalsForTest(2*time.Second, 2*time.Second), // long poll interval to ensure immediate staleCancel drives teardown
		WithMTProtoFactory(func(ctx context.Context, cfg MTProtoConfig) (MTProtoClient, error) {
			mu.Lock()
			connectedCount++
			mu.Unlock()
			return &fakeMTProtoClient{
				dialogs: []Dialog{{PeerID: 42, Name: "RotatedBot:" + cfg.SessionString, Type: "bot", CanSend: true}},
			}, nil
		}),
	)
	seedFakeTGCreds(t, svc, false, true)
	svc.StartScheduler(ctx)
	defer svc.StopScheduler()

	// Wait only until the initial listener is actively connected.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		ready := connectedCount >= 1
		mu.Unlock()
		if ready {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	mu.Lock()
	if connectedCount < 1 {
		mu.Unlock()
		t.Fatal("initial listener did not connect")
	}
	mu.Unlock()

	// Rotate session and IMMEDIATELY call DiscoverDialogs without waiting!
	if _, err := svc.UpdateTelegramConfig(ctx, TelegramConfigUpdateRequest{
		SessionString: "rotated-immediate-session",
	}); err != nil {
		t.Fatalf("UpdateTelegramConfig rotate: %v", err)
	}

	start := time.Now()
	dialogs, err := svc.DiscoverDialogs(ctx, false)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("DiscoverDialogs immediately after rotation failed (elapsed=%v): %v", elapsed, err)
	}
	if elapsed >= time.Second {
		t.Fatalf("DiscoverDialogs took %v (>= 1s), indicating AB-BA stall", elapsed)
	}
	if len(dialogs) != 1 || dialogs[0].Name != "RotatedBot:rotated-immediate-session" {
		t.Fatalf("expected rotated session dialog, got %+v", dialogs)
	}

	// 2. P2-NEW-1 regression: Rolling back a stale reservation MUST NOT flip threshold_armed
	// back to true once last_triggered_at has moved forward to a newer reservation!
	rule, err := svc.CreateKeywordRule(ctx, KeywordRule{
		Name: "StaleRollbackGuard", TargetPeerID: 9100, TargetType: "group",
		Keyword: "积分", MatchType: "numeric_gte", ResponseText: "/ok",
		NumericThreshold: 100, NumericRepeat: false, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	t1 := "2026-12-28T10:00:00.000000000Z"
	t2 := "2026-12-28T10:05:00.000000000Z"
	// Job 1 reserves at t1 -> disarms
	if err := svc.store.ReserveKeywordDispatch(ctx, rule.ID, true, t1); err != nil {
		t.Fatal(err)
	}
	// Newer Job 2 re-triggers and reserves at t2 -> disarms with last_triggered_at = t2
	if err := svc.store.ReserveKeywordDispatch(ctx, rule.ID, true, t2); err != nil {
		t.Fatal(err)
	}
	// Stale Job 1 rolls back with reservedTriggeredAt=t1 -> MUST NOT flip threshold_armed back to true!
	if err := svc.store.RollbackKeywordReservation(ctx, rule.ID, true, t1, "", "failed", "stale failure"); err != nil {
		t.Fatal(err)
	}
	afterStale, err := svc.store.GetKeywordRule(ctx, rule.ID)
	if err != nil {
		t.Fatal(err)
	}
	if afterStale.ThresholdArmed {
		t.Fatalf("P2-NEW-1 regression: stale rollback flipped threshold_armed back to true! rule=%+v", afterStale)
	}
	if afterStale.LastTriggeredAt != t2 {
		t.Fatalf("expected last_triggered_at preserved as %q, got %q", t2, afterStale.LastTriggeredAt)
	}
}



