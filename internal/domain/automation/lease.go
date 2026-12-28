package automation

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"fmt"
	"strings"
	"time"
)

// AccountLeaseStore implements atomic SQLite mutual exclusion for a shared Telegram MTProto account.
type AccountLeaseStore struct {
	writer *sql.DB
	name   string
	nowFn  func() time.Time
}

// NewAccountLeaseStore creates a lease coordinator bound to the given writer DB and lease name.
func NewAccountLeaseStore(writer *sql.DB, name string, nowFn func() time.Time) *AccountLeaseStore {
	if strings.TrimSpace(name) == "" {
		name = DefaultLeaseName
	}
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	return &AccountLeaseStore{
		writer: writer,
		name:   strings.TrimSpace(name),
		nowFn:  nowFn,
	}
}

func newLeaseOwner() (string, error) {
	var buf [16]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf[:]), nil
}

func isUniqueConstraintErr(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "unique constraint") || strings.Contains(msg, "primary key") || strings.Contains(msg, "constraint failed")
}

// leaseTimeLayout uses fixed-width 9-digit fractional UTC timestamps so SQLite
// lexicographical comparisons (expires_at <= ?) are exact to the nanosecond.
const leaseTimeLayout = "2006-01-02T15:04:05.000000000Z"

// Acquire deletes expired leases for the lease name, then atomically inserts a new lease row.
// Returns (owner, true, nil) when acquired, ("", false, nil) when held by another active owner.
func (l *AccountLeaseStore) Acquire(ctx context.Context, ttl time.Duration) (string, bool, error) {
	if l == nil || l.writer == nil {
		return "", false, fmt.Errorf("%w: lease store not initialized", ErrInvalidArgument)
	}
	if ttl <= 0 {
		ttl = DefaultLeaseTTL
	}
	owner, err := newLeaseOwner()
	if err != nil {
		return "", false, err
	}
	now := l.nowFn().UTC()
	nowStr := now.Format(leaseTimeLayout)
	expStr := now.Add(ttl).Format(leaseTimeLayout)

	tx, err := l.writer.BeginTx(ctx, nil)
	if err != nil {
		return "", false, err
	}
	defer tx.Rollback()

	// Delete expired lease atomically inside the same write transaction.
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM telegram_account_leases WHERE name = ? AND expires_at <= ?`,
		l.name, nowStr,
	); err != nil {
		return "", false, err
	}

	_, err = tx.ExecContext(ctx,
		`INSERT INTO telegram_account_leases (name, owner, expires_at, updated_at) VALUES (?, ?, ?, ?)`,
		l.name, owner, expStr, nowStr,
	)
	if err != nil {
		if isUniqueConstraintErr(err) {
			return "", false, nil
		}
		return "", false, err
	}
	if err := tx.Commit(); err != nil {
		return "", false, err
	}
	return owner, true, nil
}

// Renew extends expires_at only if the lease is currently owned by owner.
func (l *AccountLeaseStore) Renew(ctx context.Context, owner string, ttl time.Duration) (bool, error) {
	if l == nil || l.writer == nil || strings.TrimSpace(owner) == "" {
		return false, nil
	}
	if ttl <= 0 {
		ttl = DefaultLeaseTTL
	}
	now := l.nowFn().UTC()
	res, err := l.writer.ExecContext(ctx,
		`UPDATE telegram_account_leases SET expires_at = ?, updated_at = ? WHERE name = ? AND owner = ?`,
		now.Add(ttl).Format(leaseTimeLayout),
		now.Format(leaseTimeLayout),
		l.name,
		owner,
	)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// Release removes the lease row only if currently owned by owner.
func (l *AccountLeaseStore) Release(ctx context.Context, owner string) error {
	if l == nil || l.writer == nil || strings.TrimSpace(owner) == "" {
		return nil
	}
	_, err := l.writer.ExecContext(ctx,
		`DELETE FROM telegram_account_leases WHERE name = ? AND owner = ?`,
		l.name,
		owner,
	)
	return err
}
