package notify

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"mediahub-go/internal/gateway/telegram"
	"mediahub-go/internal/platform/db"
	"mediahub-go/internal/platform/logx"
)

const (
	channelUnpinTrackedTTL         = 10 * time.Minute
	channelUnpinMaxTrackedEntries  = 1024
	channelUnpinPendingForwardTTL  = 2 * time.Minute
	channelUnpinMaxPendingForwards = 512
	channelUnpinPollTimeoutSec     = 25
	channelUnpinRetryDelay         = 1200 * time.Millisecond
	channelUnpinConflictBackoff    = 60 * time.Second
	channelUnpinErrorBackoff       = 3 * time.Second
	channelUnpinCallTimeout        = 10 * time.Second
	channelUnpinDBTimeout          = 3 * time.Second
)

var defaultChannelUnpinRetryDelays = []time.Duration{1500 * time.Millisecond, 3000 * time.Millisecond}

const (
	createUnpinTrackedTable = `
		CREATE TABLE IF NOT EXISTS tg_unpin_tracked (
			channel_chat_id TEXT NOT NULL,
			channel_message_id INTEGER NOT NULL,
			expires_at INTEGER NOT NULL,
			PRIMARY KEY (channel_chat_id, channel_message_id)
		)`
	createUnpinTrackedIndex = `
		CREATE INDEX IF NOT EXISTS idx_tg_unpin_tracked_expires_at
		ON tg_unpin_tracked(expires_at)`
)

type channelForwardKey struct {
	chatID string
	msgID  int64
}

type pendingGroupForward struct {
	groupChatID string
	groupMsgID  int64
	expiresAt   time.Time
}

type channelForwardUnpinner struct {
	client telegram.LinkedGroupUnpinClient
	db     *db.SQLiteDB
	logger *logx.Logger
	nowFn  func() time.Time

	trackedTTL         time.Duration
	maxTrackedEntries  int
	pendingForwardTTL  time.Duration
	maxPendingForwards int
	pollTimeoutSec     int
	retryDelay         time.Duration
	retryDelays        []time.Duration
	conflictBackoff    time.Duration
	errorBackoff       time.Duration

	fallbackMatcher func(originChatID string, msg *telegram.IncomingMessage) bool

	mu              sync.Mutex
	tracked         map[channelForwardKey]time.Time
	pendingForwards map[channelForwardKey]pendingGroupForward
	started         bool
	closed          bool
	cancel          context.CancelFunc
	bgCtx           context.Context
	bgCancel        context.CancelFunc
	wg              sync.WaitGroup
}

func newChannelForwardUnpinner(client telegram.LinkedGroupUnpinClient, logger *logx.Logger, nowFn func() time.Time, databases ...*db.SQLiteDB) *channelForwardUnpinner {
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	var database *db.SQLiteDB
	if len(databases) > 0 {
		database = databases[0]
	}
	bgCtx, bgCancel := context.WithCancel(context.Background())
	retryDelays := append([]time.Duration(nil), defaultChannelUnpinRetryDelays...)
	return &channelForwardUnpinner{
		client:             client,
		db:                 database,
		logger:             logger,
		nowFn:              nowFn,
		trackedTTL:         channelUnpinTrackedTTL,
		maxTrackedEntries:  channelUnpinMaxTrackedEntries,
		pendingForwardTTL:  channelUnpinPendingForwardTTL,
		maxPendingForwards: channelUnpinMaxPendingForwards,
		pollTimeoutSec:     channelUnpinPollTimeoutSec,
		retryDelays:        retryDelays,
		conflictBackoff:    channelUnpinConflictBackoff,
		errorBackoff:       channelUnpinErrorBackoff,
		tracked:            make(map[channelForwardKey]time.Time),
		pendingForwards:    make(map[channelForwardKey]pendingGroupForward),
		bgCtx:              bgCtx,
		bgCancel:           bgCancel,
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
	if u.tracked == nil {
		u.tracked = make(map[channelForwardKey]time.Time)
	}
	if u.pendingForwards == nil {
		u.pendingForwards = make(map[channelForwardKey]pendingGroupForward)
	}
	now := u.nowFn()
	u.pruneLocked(now)
	u.prunePendingLocked(now)
	if pending, ok := u.pendingForwards[key]; ok {
		delete(u.pendingForwards, key)
		spawned := false
		if !u.closed {
			u.wg.Add(1)
			spawned = true
		}
		u.mu.Unlock()
		if spawned {
			go func() {
				defer u.wg.Done()
				u.unpinLinkedGroupMessage(u.runCtx(), pending.groupChatID, pending.groupMsgID)
			}()
		}
		return
	}
	if _, exists := u.tracked[key]; !exists && u.maxTrackedEntries > 0 {
		for len(u.tracked) >= u.maxTrackedEntries {
			u.evictOldestLocked()
		}
	}
	expiresAt := now.Add(u.trackedTTL)
	u.tracked[key] = expiresAt
	u.mu.Unlock()
	u.persistTracked(key, expiresAt)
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
	bgCancel := u.bgCancel
	u.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if bgCancel != nil {
		bgCancel()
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
	groupChatID := strconv.FormatInt(msg.Chat.ID, 10)
	groupMsgID := msg.MessageID
	matched := u.matchAndConsume(originChatID, originMsgID)
	if !matched {
		if u.fallbackMatcher == nil || !u.fallbackMatcher(originChatID, msg) {
			matched = u.storePendingForward(originChatID, originMsgID, groupChatID, groupMsgID)
		} else {
			matched = true
		}
	}
	if matched {
		u.spawnUnpin(groupChatID, groupMsgID)
	}
}

func (u *channelForwardUnpinner) spawnUnpin(groupChatID string, groupMsgID int64) {
	u.mu.Lock()
	if u.closed {
		u.mu.Unlock()
		return
	}
	u.wg.Add(1)
	u.mu.Unlock()
	go func() {
		defer u.wg.Done()
		u.unpinLinkedGroupMessage(u.runCtx(), groupChatID, groupMsgID)
	}()
}

func (u *channelForwardUnpinner) unpinLinkedGroupMessage(ctx context.Context, groupChatID string, groupMsgID int64) {
	if ctx == nil {
		ctx = u.runCtx()
	}
	attempt := func(phase string) bool {
		if ctx.Err() != nil {
			return true
		}
		unpinCtx, cancel := context.WithTimeout(ctx, channelUnpinCallTimeout)
		err := u.client.UnpinChatMessage(unpinCtx, groupChatID, groupMsgID)
		cancel()
		if err != nil {
			u.warn("linked-group auto-forward unpin failed",
				"phase", phase,
				"chat_id", groupChatID,
				"message_id", groupMsgID,
				"error", safeTelegramError(err),
			)
			return isPermanentTelegramUnpinError(err)
		}
		u.info("linked-group auto-forward unpinned",
			"phase", phase,
			"chat_id", groupChatID,
			"message_id", groupMsgID,
		)
		return false
	}

	if attempt("initial") {
		return
	}
	for i, delay := range u.effectiveRetryDelays() {
		if !u.wait(ctx, delay) {
			return
		}
		if attempt(fmt.Sprintf("retry_%d", i+1)) {
			return
		}
	}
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
	if u.tracked == nil {
		u.mu.Unlock()
		return false
	}
	u.pruneLocked(u.nowFn())
	if _, ok := u.tracked[key]; !ok {
		u.mu.Unlock()
		return false
	}
	delete(u.tracked, key)
	u.mu.Unlock()
	u.deletePersistedTracked(key)
	return true
}

func (u *channelForwardUnpinner) storePendingForward(channelChatID string, channelMsgID int64, groupChatID string, groupMsgID int64) bool {
	if u == nil {
		return false
	}
	key := channelForwardKey{chatID: strings.TrimSpace(channelChatID), msgID: channelMsgID}
	if key.chatID == "" || key.msgID <= 0 || groupMsgID <= 0 {
		return false
	}
	u.mu.Lock()
	if u.closed {
		u.mu.Unlock()
		return false
	}
	if u.pendingForwards == nil {
		u.pendingForwards = make(map[channelForwardKey]pendingGroupForward)
	}
	now := u.nowFn()
	u.pruneLocked(now)
	if _, ok := u.tracked[key]; ok {
		delete(u.tracked, key)
		u.mu.Unlock()
		u.deletePersistedTracked(key)
		return true
	}
	u.prunePendingLocked(now)
	if u.maxPendingForwards > 0 {
		if _, exists := u.pendingForwards[key]; !exists {
			for len(u.pendingForwards) >= u.maxPendingForwards {
				u.evictOldestPendingLocked()
			}
		}
	}
	u.pendingForwards[key] = pendingGroupForward{
		groupChatID: groupChatID,
		groupMsgID:  groupMsgID,
		expiresAt:   now.Add(u.pendingForwardTTL),
	}
	u.mu.Unlock()
	return false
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

func (u *channelForwardUnpinner) prunePendingLocked(now time.Time) {
	for key, pending := range u.pendingForwards {
		if !now.Before(pending.expiresAt) {
			delete(u.pendingForwards, key)
		}
	}
}

func (u *channelForwardUnpinner) evictOldestPendingLocked() {
	var oldestKey channelForwardKey
	var oldestExp time.Time
	found := false
	for key, pending := range u.pendingForwards {
		if !found || pending.expiresAt.Before(oldestExp) {
			oldestKey = key
			oldestExp = pending.expiresAt
			found = true
		}
	}
	if found {
		delete(u.pendingForwards, oldestKey)
	}
}

func (u *channelForwardUnpinner) effectiveRetryDelays() []time.Duration {
	if u == nil {
		return nil
	}
	if u.retryDelay > 0 {
		return []time.Duration{u.retryDelay}
	}
	if len(u.retryDelays) > 0 {
		return u.retryDelays
	}
	return defaultChannelUnpinRetryDelays
}

func (u *channelForwardUnpinner) runCtx() context.Context {
	if u == nil || u.bgCtx == nil {
		return context.Background()
	}
	return u.bgCtx
}

func (u *channelForwardUnpinner) persistenceEnabled() bool {
	return u != nil && u.db != nil && u.db.Writer != nil
}

// initPersistence creates the tracked-message table and restores rows written by
// a previous process instance. Failures are non-fatal for notification delivery.
func (u *channelForwardUnpinner) initPersistence() {
	if !u.persistenceEnabled() {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), channelUnpinDBTimeout)
	defer cancel()
	for _, stmt := range []string{createUnpinTrackedTable, createUnpinTrackedIndex} {
		if _, err := u.db.Writer.ExecContext(ctx, stmt); err != nil {
			u.warn("linked-group unpin persistence init failed", "error", safeTelegramError(err))
			return
		}
	}

	now := u.nowFn().UTC()
	nowMillis := now.UnixMilli()
	if _, err := u.db.Writer.ExecContext(ctx,
		`DELETE FROM tg_unpin_tracked WHERE expires_at <= ?`, nowMillis,
	); err != nil {
		u.warn("linked-group unpin persistence expired cleanup failed", "error", safeTelegramError(err))
		return
	}

	rows, err := u.db.Writer.QueryContext(ctx,
		`SELECT channel_chat_id, channel_message_id, expires_at
		 FROM tg_unpin_tracked WHERE expires_at > ?`, nowMillis,
	)
	if err != nil {
		u.warn("linked-group unpin persistence restore query failed", "error", safeTelegramError(err))
		return
	}
	defer rows.Close()

	restored := make(map[channelForwardKey]time.Time)
	for rows.Next() {
		var (
			chatID    string
			messageID int64
			expiresAt int64
		)
		if err := rows.Scan(&chatID, &messageID, &expiresAt); err != nil {
			u.warn("linked-group unpin persistence restore scan failed", "error", safeTelegramError(err))
			continue
		}
		key := channelForwardKey{chatID: strings.TrimSpace(chatID), msgID: messageID}
		if key.chatID == "" || key.msgID <= 0 {
			continue
		}
		exp := time.UnixMilli(expiresAt).UTC()
		if !now.Before(exp) {
			continue
		}
		restored[key] = exp
	}
	if err := rows.Err(); err != nil {
		u.warn("linked-group unpin persistence restore iteration failed", "error", safeTelegramError(err))
	}

	u.mu.Lock()
	defer u.mu.Unlock()
	if u.tracked == nil {
		u.tracked = make(map[channelForwardKey]time.Time)
	}
	for key, exp := range restored {
		if u.maxTrackedEntries > 0 {
			for len(u.tracked) >= u.maxTrackedEntries {
				u.evictOldestLocked()
			}
		}
		u.tracked[key] = exp
	}
}

func (u *channelForwardUnpinner) persistTracked(key channelForwardKey, expiresAt time.Time) {
	if !u.persistenceEnabled() {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), channelUnpinDBTimeout)
	defer cancel()
	if _, err := u.db.Writer.ExecContext(ctx, `
		INSERT OR REPLACE INTO tg_unpin_tracked (channel_chat_id, channel_message_id, expires_at)
		VALUES (?, ?, ?)
	`, key.chatID, key.msgID, expiresAt.UTC().UnixMilli()); err != nil {
		u.warn("linked-group unpin tracked persist failed",
			"chat_id", key.chatID,
			"message_id", key.msgID,
			"error", safeTelegramError(err),
		)
	}
}

func (u *channelForwardUnpinner) deletePersistedTracked(key channelForwardKey) {
	if !u.persistenceEnabled() {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), channelUnpinDBTimeout)
	defer cancel()
	if _, err := u.db.Writer.ExecContext(ctx, `
		DELETE FROM tg_unpin_tracked WHERE channel_chat_id = ? AND channel_message_id = ?
	`, key.chatID, key.msgID); err != nil {
		u.warn("linked-group unpin tracked cleanup failed",
			"chat_id", key.chatID,
			"message_id", key.msgID,
			"error", safeTelegramError(err),
		)
	}
}

func isPermanentTelegramUnpinError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	for _, marker := range []string{
		"chat not found",
		"not enough rights",
		"message_id_invalid",
	} {
		if strings.Contains(msg, marker) {
			return true
		}
	}
	return false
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
