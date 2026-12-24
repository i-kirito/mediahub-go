package notify

import (
	"context"
	"strings"
	"time"
)

const (
	pendingDeleteMaxAttempts = 3
	pendingDeleteRetention   = 48 * time.Hour
	deleteQueueTimeout       = 3 * time.Second
	overdueDeleteStagger     = 150 * time.Millisecond
)

const (
	createPendingDeletesTable = `
		CREATE TABLE IF NOT EXISTS tg_pending_deletes (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			chat_id TEXT NOT NULL,
			message_id INTEGER NOT NULL,
			delete_at INTEGER NOT NULL,
			attempts INTEGER NOT NULL DEFAULT 0,
			created_at INTEGER NOT NULL,
			UNIQUE(chat_id, message_id)
		)`
	createPendingDeletesIndex = `
		CREATE INDEX IF NOT EXISTS idx_tg_pending_deletes_delete_at
		ON tg_pending_deletes(delete_at)`
)

// deleteQueueEnabled reports whether pending Telegram deletes can be persisted.
func (s *Service) deleteQueueEnabled() bool {
	return s != nil && !s.cfg.DryRun && s.mediahub != nil && s.mediahub.Writer != nil
}

// ensurePendingDeletesTable creates the persistence table lazily on first use.
func (s *Service) ensurePendingDeletesTable(ctx context.Context) error {
	if !s.deleteQueueEnabled() {
		return nil
	}
	for _, stmt := range []string{createPendingDeletesTable, createPendingDeletesIndex} {
		if _, err := s.mediahub.Writer.ExecContext(ctx, stmt); err != nil {
			return err
		}
	}
	return nil
}

// initDeleteQueue ensures the table exists and restores pending deletes from a previous process.
func (s *Service) initDeleteQueue() {
	if !s.deleteQueueEnabled() {
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), deleteQueueTimeout)
	err := s.ensurePendingDeletesTable(ctx)
	cancel()
	if err != nil {
		if s.logger != nil {
			s.logger.Warn("notify auto-delete queue init failed", "error", err.Error())
		}
		return
	}

	if s.tg == nil || !s.tg.Configured() {
		return
	}
	s.restorePendingDeletes()
}

// restorePendingDeletes reschedules rows persisted by a previous process instance.
// Overdue rows are fired asynchronously with a small stagger to avoid Telegram rate limits.
func (s *Service) restorePendingDeletes() {
	queryDB := s.mediahub.Reader
	if queryDB == nil {
		queryDB = s.mediahub.Writer
	}
	ctx, cancel := context.WithTimeout(context.Background(), deleteQueueTimeout)
	rows, err := queryDB.QueryContext(ctx, `
		SELECT chat_id, message_id, delete_at, attempts, created_at
		FROM tg_pending_deletes
		ORDER BY delete_at ASC
	`)
	if err != nil {
		cancel()
		if s.logger != nil {
			s.logger.Warn("notify auto-delete queue restore query failed", "error", err.Error())
		}
		return
	}

	type restoredDelete struct {
		chatID    string
		messageID int64
		deleteAt  int64
		attempts  int64
		createdAt int64
	}
	var pending []restoredDelete
	for rows.Next() {
		var item restoredDelete
		if err := rows.Scan(&item.chatID, &item.messageID, &item.deleteAt, &item.attempts, &item.createdAt); err != nil {
			if s.logger != nil {
				s.logger.Warn("notify auto-delete queue restore scan failed", "error", err.Error())
			}
			continue
		}
		pending = append(pending, item)
	}
	if err := rows.Err(); err != nil && s.logger != nil {
		s.logger.Warn("notify auto-delete queue restore iteration failed", "error", err.Error())
	}
	_ = rows.Close()
	cancel()

	now := s.nowFn().UTC()
	overdue := 0
	for _, item := range pending {
		delAt := time.UnixMilli(item.deleteAt).UTC()
		delay := delAt.Sub(now)
		if delay < 0 {
			delay = time.Duration(overdue) * overdueDeleteStagger
			overdue++
		}
		s.schedulePendingDelete(item.chatID, item.messageID, delAt, time.UnixMilli(item.createdAt).UTC(), int(item.attempts), delay)
	}
}

// persistPendingDelete upserts a scheduled delete so it survives process restarts.
func (s *Service) persistPendingDelete(chatID string, messageID int64, deleteAt, createdAt time.Time) {
	if !s.deleteQueueEnabled() {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), deleteQueueTimeout)
	defer cancel()
	_, err := s.mediahub.Writer.ExecContext(ctx, `
		INSERT OR REPLACE INTO tg_pending_deletes (chat_id, message_id, delete_at, attempts, created_at)
		VALUES (?, ?, ?, 0, ?)
	`, chatID, messageID, deleteAt.UnixMilli(), createdAt.UnixMilli())
	if err != nil && s.logger != nil {
		s.logger.Warn("notify auto-delete queue persist failed",
			"message_id", messageID,
			"error", err.Error(),
		)
	}
}

func (s *Service) removePendingDeleteRow(chatID string, messageID int64) {
	if !s.deleteQueueEnabled() {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), deleteQueueTimeout)
	defer cancel()
	if _, err := s.mediahub.Writer.ExecContext(ctx, `
		DELETE FROM tg_pending_deletes WHERE chat_id = ? AND message_id = ?
	`, chatID, messageID); err != nil && s.logger != nil {
		s.logger.Warn("notify auto-delete queue row cleanup failed",
			"message_id", messageID,
			"error", err.Error(),
		)
	}
}

func (s *Service) updatePendingDeleteAttempts(chatID string, messageID int64, attempts int) {
	if !s.deleteQueueEnabled() {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), deleteQueueTimeout)
	defer cancel()
	if _, err := s.mediahub.Writer.ExecContext(ctx, `
		UPDATE tg_pending_deletes SET attempts = ? WHERE chat_id = ? AND message_id = ?
	`, attempts, chatID, messageID); err != nil && s.logger != nil {
		s.logger.Warn("notify auto-delete queue attempts update failed",
			"message_id", messageID,
			"error", err.Error(),
		)
	}
}

func isPermanentTelegramDeleteError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	for _, marker := range []string{
		"message to delete not found",
		"message can't be deleted",
		"chat not found",
		"bad request: message_id_invalid",
	} {
		if strings.Contains(msg, marker) {
			return true
		}
	}
	return false
}
