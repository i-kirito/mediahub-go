package notify

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"sync"
	"time"

	"mediahub-go/internal/gateway/telegram"
	"mediahub-go/internal/platform/logx"
)

const (
	channelUnpinTrackedTTL        = 10 * time.Minute
	channelUnpinMaxTrackedEntries = 1024
	channelUnpinPollTimeoutSec    = 25
	channelUnpinRetryDelay        = 1200 * time.Millisecond
	channelUnpinConflictBackoff   = 60 * time.Second
	channelUnpinErrorBackoff      = 3 * time.Second
	channelUnpinCallTimeout       = 10 * time.Second
)

type channelForwardKey struct {
	chatID string
	msgID  int64
}

type channelForwardUnpinner struct {
	client telegram.LinkedGroupUnpinClient
	logger *logx.Logger
	nowFn  func() time.Time

	trackedTTL        time.Duration
	maxTrackedEntries int
	pollTimeoutSec    int
	retryDelay        time.Duration
	conflictBackoff   time.Duration
	errorBackoff      time.Duration

	mu      sync.Mutex
	tracked map[channelForwardKey]time.Time
	started bool
	closed  bool
	cancel  context.CancelFunc
	wg      sync.WaitGroup
}

func newChannelForwardUnpinner(client telegram.LinkedGroupUnpinClient, logger *logx.Logger, nowFn func() time.Time) *channelForwardUnpinner {
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	return &channelForwardUnpinner{
		client:            client,
		logger:            logger,
		nowFn:             nowFn,
		trackedTTL:        channelUnpinTrackedTTL,
		maxTrackedEntries: channelUnpinMaxTrackedEntries,
		pollTimeoutSec:    channelUnpinPollTimeoutSec,
		retryDelay:        channelUnpinRetryDelay,
		conflictBackoff:   channelUnpinConflictBackoff,
		errorBackoff:      channelUnpinErrorBackoff,
		tracked:           make(map[channelForwardKey]time.Time),
	}
}

// Track records a channel message sent by MediaHub-Go so its automatic forward
// into a linked discussion group can be unpinned.
func (u *channelForwardUnpinner) Track(channelChatID string, channelMessageID int64) {
	if u == nil {
		return
	}
	chatID := strings.TrimSpace(channelChatID)
	if chatID == "" || channelMessageID <= 0 {
		return
	}
	key := channelForwardKey{chatID: chatID, msgID: channelMessageID}

	u.mu.Lock()
	defer u.mu.Unlock()
	if u.tracked == nil {
		u.tracked = make(map[channelForwardKey]time.Time)
	}
	now := u.nowFn()
	u.pruneLocked(now)
	if _, exists := u.tracked[key]; !exists && u.maxTrackedEntries > 0 {
		for len(u.tracked) >= u.maxTrackedEntries {
			u.evictOldestLocked()
		}
	}
	u.tracked[key] = now.Add(u.trackedTTL)
}

// Start launches the background getUpdates poller once.
func (u *channelForwardUnpinner) Start(parentCtx context.Context) {
	if u == nil || u.client == nil {
		return
	}
	if parentCtx == nil {
		parentCtx = context.Background()
	}

	u.mu.Lock()
	if u.started || u.closed {
		u.mu.Unlock()
		return
	}
	u.started = true
	ctx, cancel := context.WithCancel(parentCtx)
	u.cancel = cancel
	u.wg.Add(1)
	u.mu.Unlock()

	go u.pollLoop(ctx)
}

// Close stops the background poller and waits for in-flight work to finish.
func (u *channelForwardUnpinner) Close(ctx context.Context) error {
	if u == nil {
		return nil
	}

	u.mu.Lock()
	u.closed = true
	cancel := u.cancel
	u.mu.Unlock()
	if cancel != nil {
		cancel()
	}

	done := make(chan struct{})
	go func() {
		u.wg.Wait()
		close(done)
	}()

	if ctx == nil {
		<-done
		return nil
	}
	select {
	case <-done:
		return nil
	default:
	}
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (u *channelForwardUnpinner) pollLoop(ctx context.Context) {
	defer u.wg.Done()

	offset, ok := u.bootstrap(ctx)
	if !ok {
		return
	}

	conflictLogged := false
	for ctx.Err() == nil {
		updates, err := u.client.GetUpdates(ctx, offset, u.pollTimeoutSec, []string{"message"})
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			if errors.Is(err, telegram.ErrUpdateConflict) {
				if !conflictLogged {
					u.warn("linked-group unpinner poll conflict", "error", safeTelegramError(err))
					conflictLogged = true
				}
				if !u.wait(ctx, u.conflictBackoff) {
					return
				}
				continue
			}
			conflictLogged = false
			u.warn("linked-group unpinner poll failed", "error", safeTelegramError(err))
			if !u.wait(ctx, u.errorBackoff) {
				return
			}
			continue
		}

		conflictLogged = false
		for _, upd := range updates {
			if upd.UpdateID >= offset {
				offset = upd.UpdateID + 1
			}
			u.handleUpdate(ctx, upd)
		}
	}
}

func (u *channelForwardUnpinner) bootstrap(ctx context.Context) (int64, bool) {
	conflictLogged := false
	for ctx.Err() == nil {
		updates, err := u.client.GetUpdates(ctx, 0, 0, []string{"message"})
		if err == nil {
			var maxUpdateID int64
			for _, upd := range updates {
				if upd.UpdateID > maxUpdateID {
					maxUpdateID = upd.UpdateID
				}
			}
			if maxUpdateID > 0 {
				return maxUpdateID + 1, true
			}
			return 0, true
		}
		if ctx.Err() != nil {
			return 0, false
		}
		if errors.Is(err, telegram.ErrUpdateConflict) {
			if !conflictLogged {
				u.warn("linked-group unpinner bootstrap conflict", "error", safeTelegramError(err))
				conflictLogged = true
			}
			if !u.wait(ctx, u.conflictBackoff) {
				return 0, false
			}
			continue
		}
		conflictLogged = false
		u.warn("linked-group unpinner bootstrap failed", "error", safeTelegramError(err))
		if !u.wait(ctx, u.errorBackoff) {
			return 0, false
		}
	}
	return 0, false
}

func (u *channelForwardUnpinner) handleUpdate(ctx context.Context, upd telegram.Update) {
	u.HandleUpdate(ctx, upd)
}

// HandleUpdate processes a single Telegram update. It is used both by the
// internal poller and by external update consumers (the unified bot runtime),
// so only one getUpdates poller ever runs for the bot token.
func (u *channelForwardUnpinner) HandleUpdate(ctx context.Context, upd telegram.Update) {
	if u == nil || u.client == nil || upd.Message == nil {
		return
	}
	msg := upd.Message
	if !msg.IsAutomaticForward || msg.Chat.ID == 0 || msg.MessageID <= 0 {
		return
	}
	originChatID, originMsgID, ok := msg.OriginChannelMessage()
	if !ok {
		return
	}
	if !u.matchAndConsume(originChatID, originMsgID) {
		return
	}
	groupChatID := strconv.FormatInt(msg.Chat.ID, 10)
	groupMsgID := msg.MessageID
	u.mu.Lock()
	if u.closed {
		u.mu.Unlock()
		return
	}
	u.wg.Add(1)
	u.mu.Unlock()
	go func() {
		defer u.wg.Done()
		u.unpinLinkedGroupMessage(ctx, groupChatID, groupMsgID)
	}()
}

func (u *channelForwardUnpinner) unpinLinkedGroupMessage(ctx context.Context, groupChatID string, groupMsgID int64) {
	attempt := func(phase string) {
		if ctx.Err() != nil {
			return
		}
		unpinCtx, cancel := context.WithTimeout(ctx, channelUnpinCallTimeout)
		err := u.client.UnpinChatMessage(unpinCtx, groupChatID, groupMsgID)
		cancel()
		if err != nil {
			u.debug("linked-group auto-forward unpin failed",
				"phase", phase,
				"chat_id", groupChatID,
				"message_id", groupMsgID,
				"error", safeTelegramError(err),
			)
			return
		}
		u.info("linked-group auto-forward unpinned",
			"phase", phase,
			"chat_id", groupChatID,
			"message_id", groupMsgID,
		)
	}

	attempt("initial")
	if !u.wait(ctx, u.retryDelay) {
		return
	}
	attempt("retry")
}

func (u *channelForwardUnpinner) matchAndConsume(channelChatID string, channelMsgID int64) bool {
	if u == nil {
		return false
	}
	chatID := strings.TrimSpace(channelChatID)
	if chatID == "" || channelMsgID <= 0 {
		return false
	}
	key := channelForwardKey{chatID: chatID, msgID: channelMsgID}

	u.mu.Lock()
	defer u.mu.Unlock()
	if u.tracked == nil {
		return false
	}
	u.pruneLocked(u.nowFn())
	if _, ok := u.tracked[key]; !ok {
		return false
	}
	delete(u.tracked, key)
	return true
}

func (u *channelForwardUnpinner) pruneLocked(now time.Time) {
	for key, exp := range u.tracked {
		if now.After(exp) {
			delete(u.tracked, key)
		}
	}
}

func (u *channelForwardUnpinner) evictOldestLocked() {
	var oldestKey channelForwardKey
	var oldestExp time.Time
	found := false
	for key, exp := range u.tracked {
		if !found || exp.Before(oldestExp) {
			oldestKey = key
			oldestExp = exp
			found = true
		}
	}
	if found {
		delete(u.tracked, oldestKey)
	}
}

func (u *channelForwardUnpinner) wait(ctx context.Context, delay time.Duration) bool {
	if delay <= 0 {
		return ctx.Err() == nil
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func (u *channelForwardUnpinner) debug(msg string, args ...any) {
	if u == nil || u.logger == nil {
		return
	}
	u.logger.Debug(msg, args...)
}

func (u *channelForwardUnpinner) info(msg string, args ...any) {
	if u == nil || u.logger == nil {
		return
	}
	u.logger.Info(msg, args...)
}

func (u *channelForwardUnpinner) warn(msg string, args ...any) {
	if u == nil || u.logger == nil {
		return
	}
	u.logger.Warn(msg, args...)
}

func safeTelegramError(err error) string {
	if err == nil {
		return ""
	}
	return logx.RedactInlineSecrets(err.Error())
}
