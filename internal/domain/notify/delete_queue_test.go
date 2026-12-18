package notify

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"mediahub-go/internal/gateway/telegram"
	"mediahub-go/internal/platform/db"
)

type deleteTestTelegram struct {
	mu         sync.Mutex
	configured bool
	errs       []error
	calls      []int64
	deleteCh   chan int64
}

func newDeleteTestTelegram(errs ...error) *deleteTestTelegram {
	return &deleteTestTelegram{
		configured: true,
		errs:       errs,
		deleteCh:   make(chan int64, 16),
	}
}

func (f *deleteTestTelegram) Configured() bool      { return f.configured }
func (f *deleteTestTelegram) DefaultChatID() string { return "-100delete" }

func (f *deleteTestTelegram) SendMessage(context.Context, telegram.SendMessageRequest) (*telegram.MessageResult, error) {
	return &telegram.MessageResult{MessageID: 1, ChatID: "-100delete"}, nil
}

func (f *deleteTestTelegram) SendPhoto(context.Context, telegram.SendPhotoRequest) (*telegram.MessageResult, error) {
	return &telegram.MessageResult{MessageID: 1, ChatID: "-100delete"}, nil
}

func (f *deleteTestTelegram) DeleteMessage(_ context.Context, _ string, messageID int64) error {
	f.mu.Lock()
	f.calls = append(f.calls, messageID)
	var err error
	if len(f.errs) > 0 {
		err = f.errs[0]
		f.errs = f.errs[1:]
	}
	f.mu.Unlock()
	if err == nil {
		f.deleteCh <- messageID
	}
	return err
}

func (f *deleteTestTelegram) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

func countPendingDeleteRows(t *testing.T, mh *db.SQLiteDB) int {
	t.Helper()
	var n int
	if err := mh.Writer.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM tg_pending_deletes`).Scan(&n); err != nil {
		t.Fatalf("count tg_pending_deletes: %v", err)
	}
	return n
}

func waitPendingDeleteRows(t *testing.T, mh *db.SQLiteDB, want int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if countPendingDeleteRows(t, mh) == want {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %d pending delete rows, got %d", want, countPendingDeleteRows(t, mh))
}

func waitDeleteCall(t *testing.T, tg *deleteTestTelegram, wantID int64) {
	t.Helper()
	select {
	case id := <-tg.deleteCh:
		if id != wantID {
			t.Fatalf("expected deleted message_id=%d, got %d", wantID, id)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for DeleteMessage(%d)", wantID)
	}
}

func ensurePendingDeleteTable(t *testing.T, mh *db.SQLiteDB) {
	t.Helper()
	svc := &Service{mediahub: mh}
	ctx, cancel := context.WithTimeout(context.Background(), deleteQueueTimeout)
	defer cancel()
	if err := svc.ensurePendingDeletesTable(ctx); err != nil {
		t.Fatalf("ensure tg_pending_deletes table: %v", err)
	}
}

func TestPendingDeleteRestoredAfterCloseBeforeDeadline(t *testing.T) {
	mh := openTestMediaHubDB(t)
	cfg := Config{
		EpisodeDebounceWindow:    -1,
		LibraryNotifyDeleteAfter: 500 * time.Millisecond,
	}

	tg1 := newDeleteTestTelegram()
	svc1 := NewEngine(cfg, Dependencies{Telegram: tg1, MediaHub: mh})
	svc1.scheduleTelegramDelete("-100delete", 101)
	if n := countPendingDeleteRows(t, mh); n != 1 {
		t.Fatalf("expected 1 persisted row after schedule, got %d", n)
	}
	if err := svc1.Close(context.Background()); err != nil {
		t.Fatalf("close first service: %v", err)
	}
	// Close must keep the row for the next process instance.
	if n := countPendingDeleteRows(t, mh); n != 1 {
		t.Fatalf("Close must not delete pending row, got %d rows", n)
	}

	tg2 := newDeleteTestTelegram()
	svc2 := NewEngine(cfg, Dependencies{Telegram: tg2, MediaHub: mh})
	defer svc2.Close(context.Background())

	waitDeleteCall(t, tg2, 101)
	waitPendingDeleteRows(t, mh, 0)
	if svc2.Stats().Deleted != 1 {
		t.Fatalf("expected Deleted=1, got %+v", svc2.Stats())
	}
}

func TestPendingDeleteOverdueRowFiresOnStartup(t *testing.T) {
	mh := openTestMediaHubDB(t)
	ensurePendingDeleteTable(t, mh)
	now := time.Now().UTC()
	_, err := mh.Writer.ExecContext(context.Background(), `
		INSERT INTO tg_pending_deletes (chat_id, message_id, delete_at, attempts, created_at)
		VALUES (?, ?, ?, 0, ?)
	`, "-100delete", int64(202), now.Add(-time.Minute).UnixMilli(), now.UnixMilli())
	if err != nil {
		t.Fatalf("seed overdue row: %v", err)
	}

	tg := newDeleteTestTelegram()
	svc := NewEngine(Config{
		EpisodeDebounceWindow:    -1,
		LibraryNotifyDeleteAfter: time.Hour,
	}, Dependencies{Telegram: tg, MediaHub: mh})
	defer svc.Close(context.Background())

	waitDeleteCall(t, tg, 202)
	waitPendingDeleteRows(t, mh, 0)
}

func TestPendingDeletePermanentErrorCleansRow(t *testing.T) {
	mh := openTestMediaHubDB(t)
	ensurePendingDeleteTable(t, mh)
	now := time.Now().UTC()
	_, err := mh.Writer.ExecContext(context.Background(), `
		INSERT INTO tg_pending_deletes (chat_id, message_id, delete_at, attempts, created_at)
		VALUES (?, ?, ?, 0, ?)
	`, "-100delete", int64(303), now.Add(-time.Minute).UnixMilli(), now.UnixMilli())
	if err != nil {
		t.Fatalf("seed row: %v", err)
	}

	tg := newDeleteTestTelegram(errors.New("Bad Request: message to delete not found"))
	svc := NewEngine(Config{
		EpisodeDebounceWindow:    -1,
		LibraryNotifyDeleteAfter: time.Hour,
	}, Dependencies{Telegram: tg, MediaHub: mh})
	defer svc.Close(context.Background())

	waitPendingDeleteRows(t, mh, 0)
	time.Sleep(100 * time.Millisecond)
	if got := tg.callCount(); got != 1 {
		t.Fatalf("expected exactly 1 delete attempt for permanent error, got %d", got)
	}
}

func TestPendingDeleteTransientErrorRetriesThenSucceeds(t *testing.T) {
	mh := openTestMediaHubDB(t)
	tg := newDeleteTestTelegram(errors.New("connection reset by peer"))
	svc := NewEngine(Config{
		EpisodeDebounceWindow:    -1,
		LibraryNotifyDeleteAfter: -1,
	}, Dependencies{Telegram: tg, MediaHub: mh})
	defer svc.Close(context.Background())
	svc.deleteRetryDelay = 10 * time.Millisecond

	svc.scheduleTelegramDelete("-100delete", 404)

	waitDeleteCall(t, tg, 404)
	waitPendingDeleteRows(t, mh, 0)
	if got := tg.callCount(); got != 2 {
		t.Fatalf("expected 2 delete attempts (fail then succeed), got %d", got)
	}
	if svc.Stats().Deleted != 1 {
		t.Fatalf("expected Deleted=1, got %+v", svc.Stats())
	}
}

func TestPendingDeleteDuplicateScheduleIsIdempotent(t *testing.T) {
	mh := openTestMediaHubDB(t)
	tg := newDeleteTestTelegram()
	svc := NewEngine(Config{
		EpisodeDebounceWindow:    -1,
		LibraryNotifyDeleteAfter: time.Hour,
	}, Dependencies{Telegram: tg, MediaHub: mh})
	defer svc.Close(context.Background())

	svc.scheduleTelegramDelete("-100delete", 505)
	svc.scheduleTelegramDelete("-100delete", 505)

	if n := countPendingDeleteRows(t, mh); n != 1 {
		t.Fatalf("expected 1 row for duplicate chat/message, got %d", n)
	}
}

var _ telegram.Client = (*deleteTestTelegram)(nil)
