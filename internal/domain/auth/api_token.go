package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
)

const apiTokenPrefix = "mh_"

var (
	ErrAPITokenInvalid = errors.New("auth: invalid api token")
	ErrAPITokenExpired = errors.New("auth: api token expired")
)

// APIToken represents metadata for a persisted API token (plaintext is never stored).
type APIToken struct {
	ID         int64      `json:"id"`
	UserID     string     `json:"user_id"`
	Name       string     `json:"name"`
	ExpiresAt  *time.Time `json:"expires_at,omitempty"`
	CreatedAt  time.Time  `json:"created_at"`
	LastUsedAt *time.Time `json:"last_used_at,omitempty"`
}

// CreatedAPIToken is returned once at token creation time and includes the plaintext token.
type CreatedAPIToken struct {
	APIToken
	Token string `json:"token"`
}

// HashAPIToken returns the lowercase hex SHA-256 digest of a plaintext API token.
func HashAPIToken(plain string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(plain)))
	return hex.EncodeToString(sum[:])
}

// ExtractBearerOrAPIKey extracts an API credential from Authorization: Bearer <token> or X-API-Key.
func ExtractBearerOrAPIKey(r *http.Request) (token string, source string) {
	if r == nil {
		return "", ""
	}
	if authz := strings.TrimSpace(r.Header.Get("Authorization")); authz != "" {
		if len(authz) > 7 && strings.EqualFold(authz[:7], "Bearer ") {
			if tok := strings.TrimSpace(authz[7:]); tok != "" {
				return tok, "bearer"
			}
		}
	}
	if key := strings.TrimSpace(r.Header.Get("X-API-Key")); key != "" {
		return key, "api_key"
	}
	return "", ""
}

// CreateAPIToken generates a new random API token, stores only its SHA-256 hash in api_tokens,
// and returns the plaintext token once.
func (s *Service) CreateAPIToken(ctx context.Context, userID, name string, expiresAt *time.Time) (*CreatedAPIToken, error) {
	if s.writer == nil {
		return nil, errors.New("auth: database writer not configured")
	}
	uid := strings.TrimSpace(userID)
	if uid == "" {
		return nil, errors.New("auth: user_id is required")
	}
	name = strings.TrimSpace(name)
	if name == "" {
		name = "API Token"
	}

	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return nil, fmt.Errorf("auth: generate api token: %w", err)
	}
	plain := apiTokenPrefix + hex.EncodeToString(raw)
	digest := HashAPIToken(plain)
	// Never persist plaintext in the legacy `token` column; store a unique sha256 sentinel instead.
	tokenSentinel := "sha256:" + digest

	now := s.now().UTC()
	nowStr := now.Format(time.RFC3339)

	var expArg any
	var expCopy *time.Time
	if expiresAt != nil && !expiresAt.IsZero() {
		utc := expiresAt.UTC()
		expCopy = &utc
		expArg = utc.Format(time.RFC3339)
	}

	res, err := s.writer.ExecContext(
		ctx,
		`INSERT INTO api_tokens (user_id, token, name, expires_at, created_at, token_hash) VALUES (?, ?, ?, ?, ?, ?)`,
		uid,
		tokenSentinel,
		name,
		expArg,
		nowStr,
		digest,
	)
	if err != nil {
		return nil, fmt.Errorf("auth: insert api token: %w", err)
	}
	id, _ := res.LastInsertId()

	return &CreatedAPIToken{
		APIToken: APIToken{
			ID:        id,
			UserID:    uid,
			Name:      name,
			ExpiresAt: expCopy,
			CreatedAt: now,
		},
		Token: plain,
	}, nil
}

// ListAPITokens returns token metadata (never plaintext) for userID (or all if userID == "").
func (s *Service) ListAPITokens(ctx context.Context, userID string) ([]APIToken, error) {
	if s.reader == nil {
		return nil, errors.New("auth: database reader not configured")
	}
	var (
		rows *sql.Rows
		err  error
	)
	if strings.TrimSpace(userID) != "" {
		rows, err = s.reader.QueryContext(
			ctx,
			`SELECT id, user_id, name, expires_at, created_at, last_used_at FROM api_tokens WHERE user_id = ? ORDER BY id DESC`,
			strings.TrimSpace(userID),
		)
	} else {
		rows, err = s.reader.QueryContext(
			ctx,
			`SELECT id, user_id, name, expires_at, created_at, last_used_at FROM api_tokens ORDER BY id DESC`,
		)
	}
	if err != nil {
		return nil, fmt.Errorf("auth: list api tokens: %w", err)
	}
	defer rows.Close()

	out := make([]APIToken, 0)
	for rows.Next() {
		var (
			tok        APIToken
			expiresRaw sql.NullString
			createdRaw sql.NullString
			usedRaw    sql.NullString
		)
		if err := rows.Scan(&tok.ID, &tok.UserID, &tok.Name, &expiresRaw, &createdRaw, &usedRaw); err != nil {
			return nil, fmt.Errorf("auth: scan api token: %w", err)
		}
		if createdRaw.Valid {
			if parsed, ok := parseFlexibleTime(createdRaw.String); ok {
				tok.CreatedAt = parsed
			}
		}
		if expiresRaw.Valid && strings.TrimSpace(expiresRaw.String) != "" {
			if parsed, ok := parseFlexibleTime(expiresRaw.String); ok {
				tok.ExpiresAt = &parsed
			}
		}
		if usedRaw.Valid && strings.TrimSpace(usedRaw.String) != "" {
			if parsed, ok := parseFlexibleTime(usedRaw.String); ok {
				tok.LastUsedAt = &parsed
			}
		}
		out = append(out, tok)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// RevokeAPIToken deletes an API token by ID. If userID is non-empty, only deletes if owned by userID.
func (s *Service) RevokeAPIToken(ctx context.Context, tokenID int64, userID string) (bool, error) {
	if s.writer == nil {
		return false, errors.New("auth: database writer not configured")
	}
	var (
		res sql.Result
		err error
	)
	if strings.TrimSpace(userID) != "" {
		res, err = s.writer.ExecContext(ctx, `DELETE FROM api_tokens WHERE id = ? AND user_id = ?`, tokenID, strings.TrimSpace(userID))
	} else {
		res, err = s.writer.ExecContext(ctx, `DELETE FROM api_tokens WHERE id = ?`, tokenID)
	}
	if err != nil {
		return false, fmt.Errorf("auth: delete api token: %w", err)
	}
	affected, _ := res.RowsAffected()
	return affected > 0, nil
}

// VerifyAPIToken hashes the provided plaintext token with SHA-256, looks it up in api_tokens,
// verifies constant-time equality and expiration, and updates last_used_at.
func (s *Service) VerifyAPIToken(ctx context.Context, plainToken string) (*APIToken, error) {
	if s.reader == nil {
		return nil, errors.New("auth: database reader not configured")
	}
	trimmed := strings.TrimSpace(plainToken)
	if trimmed == "" {
		return nil, ErrAPITokenInvalid
	}
	digest := HashAPIToken(trimmed)

	var (
		tok        APIToken
		storedHash string
		expiresRaw sql.NullString
		createdRaw sql.NullString
	)
	err := s.reader.QueryRowContext(
		ctx,
		`SELECT id, user_id, name, COALESCE(token_hash, ''), expires_at, created_at
		 FROM api_tokens
		 WHERE token_hash = ? OR token = ?
		 LIMIT 1`,
		digest,
		"sha256:"+digest,
	).Scan(&tok.ID, &tok.UserID, &tok.Name, &storedHash, &expiresRaw, &createdRaw)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrAPITokenInvalid
		}
		return nil, fmt.Errorf("auth: verify api token: %w", err)
	}

	if storedHash != "" && subtle.ConstantTimeCompare([]byte(digest), []byte(storedHash)) != 1 {
		return nil, ErrAPITokenInvalid
	}

	now := s.now().UTC()
	if expiresRaw.Valid && strings.TrimSpace(expiresRaw.String) != "" {
		if exp, ok := parseFlexibleTime(expiresRaw.String); ok {
			tok.ExpiresAt = &exp
			if !now.Before(exp) {
				return nil, ErrAPITokenExpired
			}
		}
	}
	if createdRaw.Valid {
		if created, ok := parseFlexibleTime(createdRaw.String); ok {
			tok.CreatedAt = created
		}
	}

	if s.writer != nil {
		nowCopy := now
		tok.LastUsedAt = &nowCopy
		_, _ = s.writer.ExecContext(ctx, `UPDATE api_tokens SET last_used_at = ? WHERE id = ?`, now.Format(time.RFC3339), tok.ID)
	}

	return &tok, nil
}

func parseFlexibleTime(raw string) (time.Time, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}, false
	}
	layouts := []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02 15:04:05.999999999",
		"2006-01-02 15:04:05",
		"2006-01-02T15:04:05",
		"2006-01-02",
	}
	for _, layout := range layouts {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC(), true
		}
	}
	return time.Time{}, false
}
