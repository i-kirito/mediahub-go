package notify

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"mediahub-go/internal/gateway/telegram"
	"mediahub-go/internal/platform/db"
)

type fakeUpdateResponse struct {
	updates []telegram.Update
	err     error
}

type linkedGroupGetCall struct {
	offset         int64
	timeoutSec     int
	allowedUpdates []string
}

type linkedGroupUnpinCall struct {
	chatID    string
	messageID int64
}

type fakeLinkedGroupTelegram struct {
	mu sync.Mutex

	nextMsgID    int64
	sentMessages []telegram.SendMessageRequest
	sentPhotos   []telegram.SendPhotoRequest

	updateScript []fakeUpdateResponse
	getCalls     []linkedGroupGetCall
	getCallsCh   chan linkedGroupGetCall

	unpins    []linkedGroupUnpinCall
	unpinCh   chan linkedGroupUnpinCall
	unpinErr  error
	unpinErrs []error

	defaultChatID string

	activeGetCalls atomic.Int32
}

func newFakeLinkedGroupTelegram(script ...fakeUpdateResponse) *fakeLinkedGroupTelegram {
	return &fakeLinkedGroupTelegram{
		updateScript: script,
		getCallsCh:   make(chan linkedGroupGetCall, 64),
		unpinCh:      make(chan linkedGroupUnpinCall, 64),
	}
}

func (f *fakeLinkedGroupTelegram) Configured() bool { return true }
func (f *fakeLinkedGroupTelegram) DefaultChatID() string {
	if f.defaultChatID != "" {
		return f.defaultChatID
	}
	return "-1002083717355"
}

func (f *fakeLinkedGroupTelegram) SendMessage(_ context.Context, req telegram.SendMessageRequest) (*telegram.MessageResult, error) {
	f.mu.Lock()
	f.nextMsgID++
	id := f.nextMsgID
	f.sentMessages = append(f.sentMessages, req)
	f.mu.Unlock()
	chatID := req.ChatID
	if chatID == "" {
		chatID = f.DefaultChatID()
	}
	return &telegram.MessageResult{MessageID: id, ChatID: chatID}, nil
}

func (f *fakeLinkedGroupTelegram) SendPhoto(_ context.Context, req telegram.SendPhotoRequest) (*telegram.MessageResult, error) {
	f.mu.Lock()
	f.nextMsgID++
	id := f.nextMsgID
	f.sentPhotos = append(f.sentPhotos, req)
	f.mu.Unlock()
	chatID := req.ChatID
	if chatID == "" {
		chatID = f.DefaultChatID()
	}
	return &telegram.MessageResult{MessageID: id, ChatID: chatID}, nil
}

func (f *fakeLinkedGroupTelegram) DeleteMessage(context.Context, string, int64) error {
	return nil
}

func (f *fakeLinkedGroupTelegram) GetUpdates(ctx context.Context, offset int64, timeoutSec int, allowedUpdates []string) ([]telegram.Update, error) {
	f.activeGetCalls.Add(1)
	defer f.activeGetCalls.Add(-1)

	call := linkedGroupGetCall{
		offset:         offset,
		timeoutSec:     timeoutSec,
		allowedUpdates: append([]string(nil), allowedUpdates...),
	}
	f.mu.Lock()
	f.getCalls = append(f.getCalls, call)
	var (
		resp    fakeUpdateResponse
		hasResp bool
	)
	if len(f.updateScript) > 0 {
		resp = f.updateScript[0]
		f.updateScript = f.updateScript[1:]
		hasResp = true
	}
	f.mu.Unlock()

	select {
	case f.getCallsCh <- call:
	default:
	}

	if hasResp {
		return resp.updates, resp.err
	}
	<-ctx.Done()
	return nil, ctx.Err()
}

func (f *fakeLinkedGroupTelegram) UnpinChatMessage(_ context.Context, chatID string, messageID int64) error {
	call := linkedGroupUnpinCall{chatID: chatID, messageID: messageID}
	f.mu.Lock()
	f.unpins = append(f.unpins, call)
	err := f.unpinErr
	if len(f.unpinErrs) > 0 {
		err = f.unpinErrs[0]
		f.unpinErrs = f.unpinErrs[1:]
	}
	f.mu.Unlock()
	select {
	case f.unpinCh <- call:
	default:
	}
	return err
}

func (f *fakeLinkedGroupTelegram) getCallCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.getCalls)
}

func (f *fakeLinkedGroupTelegram) unpinCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.unpins)
}

func forwardedGroupUpdate(updateID, groupMsgID, channelMsgID int64) telegram.Update {
	return telegram.Update{
		UpdateID: updateID,
		Message: &telegram.IncomingMessage{
			MessageID:          groupMsgID,
			Chat:               telegram.IncomingChat{ID: -1002719071228, Type: "supergroup"},
			IsAutomaticForward: true,
			ForwardOrigin: &telegram.ForwardOrigin{
				Type:      "channel",
				Chat:      &telegram.IncomingChat{ID: -1002083717355, Type: "channel"},
				MessageID: channelMsgID,
			},
		},
	}
}

func waitForUnpinCall(t *testing.T, fake *fakeLinkedGroupTelegram, wantChat string, wantMsgID int64) {
	t.Helper()
	select {
	case call := <-fake.unpinCh:
		if call.chatID != wantChat || call.messageID != wantMsgID {
			t.Fatalf("unexpected unpin call: %+v", call)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for unpin call (%s, %d)", wantChat, wantMsgID)
	}
}

func waitForGetCall(t *testing.T, fake *fakeLinkedGroupTelegram) linkedGroupGetCall {
	t.Helper()
	select {
	case call := <-fake.getCallsCh:
		return call
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for getUpdates call")
		return linkedGroupGetCall{}
	}
}

func TestChannelForwardUnpinnerUnpinsTrackedAutoForward(t *testing.T) {
	fake := newFakeLinkedGroupTelegram(
		fakeUpdateResponse{},
		fakeUpdateResponse{updates: []telegram.Update{forwardedGroupUpdate(100, 5501, 1001)}},
	)
	unpinner := newChannelForwardUnpinner(fake, nil, nil)
	unpinner.pollTimeoutSec = 0
	unpinner.retryDelays = []time.Duration{15 * time.Millisecond, 15 * time.Millisecond}
	unpinner.errorBackoff = 15 * time.Millisecond
	unpinner.conflictBackoff = 15 * time.Millisecond
	unpinner.Track("-1002083717355", 1001)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	unpinner.Start(ctx)

	for i := 0; i < 3; i++ {
		waitForUnpinCall(t, fake, "-1002719071228", 5501)
	}

	closeCtx, closeCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer closeCancel()
	if err := unpinner.Close(closeCtx); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if got := fake.unpinCount(); got != 3 {
		t.Fatalf("expected 3 unpin passes (initial + retry_1 + retry_2), got %d", got)
	}
	if got := fake.activeGetCalls.Load(); got != 0 {
		t.Fatalf("expected 0 active getUpdates calls after Close, got %d", got)
	}
}

func TestChannelForwardUnpinnerIgnoresUntrackedAndNonForwardMessages(t *testing.T) {
	tests := []struct {
		name   string
		track  bool
		update telegram.Update
	}{
		{
			name:   "untracked manual channel post",
			track:  false,
			update: forwardedGroupUpdate(101, 5502, 9999),
		},
		{
			name:  "normal group message",
			track: true,
			update: telegram.Update{
				UpdateID: 102,
				Message: &telegram.IncomingMessage{
					MessageID:          5503,
					Chat:               telegram.IncomingChat{ID: -1002719071228, Type: "supergroup"},
					IsAutomaticForward: false,
					ForwardOrigin: &telegram.ForwardOrigin{
						Type:      "channel",
						Chat:      &telegram.IncomingChat{ID: -1002083717355, Type: "channel"},
						MessageID: 1001,
					},
				},
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			fake := newFakeLinkedGroupTelegram(
				fakeUpdateResponse{},
				fakeUpdateResponse{updates: []telegram.Update{tc.update}},
			)
			unpinner := newChannelForwardUnpinner(fake, nil, nil)
			unpinner.pollTimeoutSec = 0
			unpinner.retryDelays = []time.Duration{15 * time.Millisecond, 15 * time.Millisecond}
			unpinner.errorBackoff = 15 * time.Millisecond
			unpinner.conflictBackoff = 15 * time.Millisecond
			if tc.track {
				unpinner.Track("-1002083717355", 1001)
			}

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			unpinner.Start(ctx)

			waitForGetCall(t, fake)
			waitForGetCall(t, fake)
			waitForGetCall(t, fake)

			select {
			case call := <-fake.unpinCh:
				t.Fatalf("unexpected unpin call: %+v", call)
			case <-time.After(100 * time.Millisecond):
			}
			if got := fake.unpinCount(); got != 0 {
				t.Fatalf("expected 0 unpin calls, got %d", got)
			}

			closeCtx, closeCancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer closeCancel()
			if err := unpinner.Close(closeCtx); err != nil {
				t.Fatalf("Close: %v", err)
			}
		})
	}
}

func TestChannelForwardUnpinnerBootstrapSkipsBacklog(t *testing.T) {
	fake := newFakeLinkedGroupTelegram(
		fakeUpdateResponse{updates: []telegram.Update{forwardedGroupUpdate(42, 5501, 1001)}},
	)
	unpinner := newChannelForwardUnpinner(fake, nil, nil)
	unpinner.pollTimeoutSec = 0
	unpinner.retryDelays = []time.Duration{15 * time.Millisecond, 15 * time.Millisecond}
	unpinner.errorBackoff = 15 * time.Millisecond
	unpinner.conflictBackoff = 15 * time.Millisecond
	unpinner.Track("-1002083717355", 1001)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	unpinner.Start(ctx)

	bootstrapCall := waitForGetCall(t, fake)
	if bootstrapCall.offset != 0 || bootstrapCall.timeoutSec != 0 {
		t.Fatalf("unexpected bootstrap call: %+v", bootstrapCall)
	}
	pollCall := waitForGetCall(t, fake)
	if pollCall.offset != 43 {
		t.Fatalf("expected poll offset 43 after bootstrap max update 42, got %d", pollCall.offset)
	}

	select {
	case call := <-fake.unpinCh:
		t.Fatalf("bootstrap backlog update must not unpin: %+v", call)
	case <-time.After(100 * time.Millisecond):
	}
	if got := fake.unpinCount(); got != 0 {
		t.Fatalf("expected 0 unpin calls, got %d", got)
	}

	closeCtx, closeCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer closeCancel()
	if err := unpinner.Close(closeCtx); err != nil {
		t.Fatalf("Close: %v", err)
	}
}

func TestServiceLinkedGroupUnpinnerEngineIntegration(t *testing.T) {
	fake := newFakeLinkedGroupTelegram(
		fakeUpdateResponse{},
		fakeUpdateResponse{updates: []telegram.Update{forwardedGroupUpdate(500, 5501, 1001)}},
	)
	fake.mu.Lock()
	fake.nextMsgID = 1000
	fake.mu.Unlock()

	svc := NewEngine(Config{
		TGChatID:                 "-1002083717355",
		EpisodeDebounceWindow:    -1,
		LibraryNotifyDeleteAfter: -1,
	}, Dependencies{Telegram: fake})
	if svc.unpinner == nil {
		t.Fatalf("expected channel forward unpinner to be initialized")
	}
	svc.unpinner.pollTimeoutSec = 0
	svc.unpinner.retryDelays = []time.Duration{15 * time.Millisecond, 15 * time.Millisecond}
	svc.unpinner.errorBackoff = 15 * time.Millisecond
	svc.unpinner.conflictBackoff = 15 * time.Millisecond

	if got := fake.getCallCount(); got != 0 {
		t.Fatalf("NewEngine must not auto-start polling, got %d getUpdates calls", got)
	}

	res := svc.HandleEvent(context.Background(), &Event{
		Source:      SourceEmby,
		EventType:   EventLibraryNew,
		ItemID:      "movie-1",
		ItemName:    "Linked Group Test Movie",
		ItemType:    "Movie",
		LibraryName: "Movies",
	})
	if res.Outcome != OutcomeSent {
		t.Fatalf("expected library.new sent, got %+v", res)
	}
	if got := fake.getCallCount(); got != 0 {
		t.Fatalf("HandleEvent must not start polling, got %d getUpdates calls", got)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	svc.StartLinkedGroupUnpinner(ctx)
	svc.StartLinkedGroupUnpinner(ctx)

	waitForUnpinCall(t, fake, "-1002719071228", 5501)
	time.Sleep(50 * time.Millisecond)

	closeCtx, closeCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer closeCancel()
	if err := svc.Close(closeCtx); err != nil {
		t.Fatalf("Service.Close: %v", err)
	}
	if got := fake.activeGetCalls.Load(); got != 0 {
		t.Fatalf("expected 0 active getUpdates calls after Close, got %d", got)
	}
	if got := fake.getCallCount(); got != 3 {
		t.Fatalf("expected 3 getUpdates calls (idempotent Start), got %d", got)
	}
}

func TestChannelForwardUnpinnerBuffersOutOfOrderUpdateUntilTrack(t *testing.T) {
	fake := newFakeLinkedGroupTelegram()
	unpinner := newChannelForwardUnpinner(fake, nil, nil)
	defer unpinner.Close(context.Background())

	unpinner.HandleUpdate(context.Background(), forwardedGroupUpdate(1, 5501, 1001))
	select {
	case call := <-fake.unpinCh:
		t.Fatalf("unpin must wait for Track, got %+v", call)
	case <-time.After(100 * time.Millisecond):
	}

	unpinner.Track("-1002083717355", 1001)
	waitForUnpinCall(t, fake, "-1002719071228", 5501)
}

func TestChannelForwardUnpinnerBufferRechecksTrackedAfterFallbackGap(t *testing.T) {
	fake := newFakeLinkedGroupTelegram()
	unpinner := newChannelForwardUnpinner(fake, nil, nil)
	defer unpinner.Close(context.Background())

	unpinner.fallbackMatcher = func(originChatID string, _ *telegram.IncomingMessage) bool {
		unpinner.Track(originChatID, 1001)
		return false
	}
	unpinner.HandleUpdate(context.Background(), forwardedGroupUpdate(1, 5501, 1001))
	waitForUnpinCall(t, fake, "-1002719071228", 5501)

	unpinner.mu.Lock()
	pending := len(unpinner.pendingForwards)
	tracked := len(unpinner.tracked)
	unpinner.mu.Unlock()
	if pending != 0 || tracked != 0 {
		t.Fatalf("expected no stale pending/tracked entries, pending=%d tracked=%d", pending, tracked)
	}
}

func TestChannelForwardUnpinnerRestoresTrackedFromSQLiteAfterRestart(t *testing.T) {
	mh := openTestMediaHubDB(t)
	fake1 := newFakeLinkedGroupTelegram()
	u1 := newChannelForwardUnpinner(fake1, nil, nil, mh)
	u1.initPersistence()
	u1.Track("-1002083717355", 1001)
	if got := countUnpinTrackedRows(t, mh); got != 1 {
		t.Fatalf("expected 1 persisted tracked row, got %d", got)
	}
	if err := u1.Close(context.Background()); err != nil {
		t.Fatalf("close first unpinner: %v", err)
	}

	fake2 := newFakeLinkedGroupTelegram()
	u2 := newChannelForwardUnpinner(fake2, nil, nil, mh)
	u2.initPersistence()
	defer u2.Close(context.Background())

	u2.mu.Lock()
	tracked := len(u2.tracked)
	u2.mu.Unlock()
	if tracked != 1 {
		t.Fatalf("expected 1 restored tracked entry, got %d", tracked)
	}

	u2.HandleUpdate(context.Background(), forwardedGroupUpdate(2, 5501, 1001))
	waitForUnpinCall(t, fake2, "-1002719071228", 5501)
	if got := countUnpinTrackedRows(t, mh); got != 0 {
		t.Fatalf("expected persisted row removed after match, got %d", got)
	}
}

func TestChannelForwardUnpinnerFallbackMatcherOnlyAcceptsMediaHubCards(t *testing.T) {
	tests := []struct {
		name          string
		configChatID  string
		defaultChatID string
		text          string
		wantUnpin     bool
	}{
		{
			name:         "configured channel library card",
			configChatID: "-1002083717355",
			text:         "✅ 入库完成 · 超巡！超条前辈 (2026)",
			wantUnpin:    true,
		},
		{
			name:         "configured channel manual announcement",
			configChatID: "-1002083717355",
			text:         "📔更新12月18日最新...",
			wantUnpin:    false,
		},
		{
			name:          "unconfigured channel library card",
			defaultChatID: "-1009999999999",
			text:          "✅ 入库完成 · 超巡！超条前辈 (2026)",
			wantUnpin:     false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			fake := newFakeLinkedGroupTelegram()
			fake.defaultChatID = tc.defaultChatID
			svc := NewEngine(Config{
				TGChatID:                 tc.configChatID,
				EpisodeDebounceWindow:    -1,
				LibraryNotifyDeleteAfter: -1,
			}, Dependencies{Telegram: fake})
			if svc.unpinner == nil {
				t.Fatalf("expected unpinner")
			}
			svc.unpinner.retryDelays = []time.Duration{15 * time.Millisecond, 15 * time.Millisecond}

			upd := forwardedGroupUpdate(3, 5501, 1001)
			upd.Message.Caption = tc.text
			svc.HandleTelegramUpdate(context.Background(), upd)

			if tc.wantUnpin {
				waitForUnpinCall(t, fake, "-1002719071228", 5501)
			} else {
				select {
				case call := <-fake.unpinCh:
					t.Fatalf("unexpected unpin call: %+v", call)
				case <-time.After(100 * time.Millisecond):
				}
				if got := fake.unpinCount(); got != 0 {
					t.Fatalf("expected no unpin calls, got %d", got)
				}
			}
			if err := svc.Close(context.Background()); err != nil {
				t.Fatalf("close service: %v", err)
			}
		})
	}
}

func TestChannelForwardUnpinnerRetriesTransientUnpinFailures(t *testing.T) {
	tests := []struct {
		name      string
		errs      []error
		wantCalls int
	}{
		{
			name:      "initial success still runs retry passes",
			errs:      nil,
			wantCalls: 3,
		},
		{
			name:      "transient initial failure recovers on retry_1 and still runs retry_2",
			errs:      []error{errors.New("Bad Gateway"), nil, nil},
			wantCalls: 3,
		},
		{
			name:      "succeeds on retry_2",
			errs:      []error{errors.New("Bad Gateway"), errors.New("Bad Gateway"), nil},
			wantCalls: 3,
		},
		{
			name:      "permanent not enough rights stops after initial",
			errs:      []error{errors.New("Bad Request: not enough rights to manage chat")},
			wantCalls: 1,
		},
		{
			name:      "permanent chat not found stops after retry_1",
			errs:      []error{errors.New("Bad Gateway"), errors.New("Bad Request: chat not found")},
			wantCalls: 2,
		},
		{
			name:      "permanent message_id_invalid stops after initial",
			errs:      []error{errors.New("Bad Request: MESSAGE_ID_INVALID")},
			wantCalls: 1,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			fake := newFakeLinkedGroupTelegram()
			fake.unpinErrs = append([]error(nil), tc.errs...)
			unpinner := newChannelForwardUnpinner(fake, nil, nil)
			unpinner.retryDelays = []time.Duration{15 * time.Millisecond, 15 * time.Millisecond}
			unpinner.Track("-1002083717355", 1001)
			unpinner.HandleUpdate(context.Background(), forwardedGroupUpdate(4, 5501, 1001))

			for i := 0; i < tc.wantCalls; i++ {
				waitForUnpinCall(t, fake, "-1002719071228", 5501)
			}
			time.Sleep(50 * time.Millisecond)
			if got := fake.unpinCount(); got != tc.wantCalls {
				t.Fatalf("expected %d unpin calls, got %d", tc.wantCalls, got)
			}
			if err := unpinner.Close(context.Background()); err != nil {
				t.Fatalf("close unpinner: %v", err)
			}
		})
	}
}

func countUnpinTrackedRows(t *testing.T, mh *db.SQLiteDB) int {
	t.Helper()
	var n int
	if err := mh.Writer.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM tg_unpin_tracked`).Scan(&n); err != nil {
		t.Fatalf("count tg_unpin_tracked: %v", err)
	}
	return n
}
