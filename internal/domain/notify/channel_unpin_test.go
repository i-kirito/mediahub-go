package notify

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"mediahub-go/internal/gateway/telegram"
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

	unpins   []linkedGroupUnpinCall
	unpinCh  chan linkedGroupUnpinCall
	unpinErr error

	activeGetCalls atomic.Int32
}

func newFakeLinkedGroupTelegram(script ...fakeUpdateResponse) *fakeLinkedGroupTelegram {
	return &fakeLinkedGroupTelegram{
		updateScript: script,
		getCallsCh:   make(chan linkedGroupGetCall, 64),
		unpinCh:      make(chan linkedGroupUnpinCall, 64),
	}
}

func (f *fakeLinkedGroupTelegram) Configured() bool      { return true }
func (f *fakeLinkedGroupTelegram) DefaultChatID() string { return "-1002083717355" }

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
	unpinner.retryDelay = 15 * time.Millisecond
	unpinner.errorBackoff = 15 * time.Millisecond
	unpinner.conflictBackoff = 15 * time.Millisecond
	unpinner.Track("-1002083717355", 1001)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	unpinner.Start(ctx)

	waitForUnpinCall(t, fake, "-1002719071228", 5501)
	waitForUnpinCall(t, fake, "-1002719071228", 5501)

	closeCtx, closeCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer closeCancel()
	if err := unpinner.Close(closeCtx); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if got := fake.unpinCount(); got != 2 {
		t.Fatalf("expected 2 unpin calls (initial + delayed retry), got %d", got)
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
			unpinner.retryDelay = 15 * time.Millisecond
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
	unpinner.retryDelay = 15 * time.Millisecond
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
	svc.unpinner.retryDelay = 15 * time.Millisecond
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
	waitForUnpinCall(t, fake, "-1002719071228", 5501)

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
