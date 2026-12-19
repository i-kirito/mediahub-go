package auth

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
)

const (
	DefaultSessionCookieName = "session_id"
	DefaultSessionMaxAge     = 7 * 24 * time.Hour
)

var (
	ErrSessionNotFound = errors.New("auth: session not found")
	ErrSessionExpired  = errors.New("auth: session expired")
	ErrSessionInvalid  = errors.New("auth: session signature invalid")
)

// SessionData is serialized into the mediahub.db sessions.data JSON column.
type SessionData struct {
	UserID      string   `json:"user_id"`
	Username    string   `json:"username"`
	Role        string   `json:"role"`
	AuthSource  string   `json:"auth_source"` // "local" or "emby"
	Permissions []string `json:"permissions,omitempty"`
	TOTPPassed  bool     `json:"totp_passed,omitempty"`
}

// Session represents a persisted user session backed by mediahub.db.
type Session struct {
	ID        string      `json:"session_id"`
	UserID    string      `json:"user_id"`
	Data      SessionData `json:"data"`
	CreatedAt time.Time   `json:"created_at"`
	ExpiresAt time.Time   `json:"expires_at"`
}

// CreateSession generates a cryptographically random session_id, signs it with HMAC-SHA256,
// and stores it in the SQLite sessions table.
func (s *Service) CreateSession(ctx context.Context, data SessionData) (*Session, error) {
	if s.writer == nil {
		return nil, errors.New("auth: database writer not configured")
	}
	sid, err := generateSecureRandomID(32)
	if err != nil {
		return nil, fmt.Errorf("auth: generate session id: %w", err)
	}
	now := s.now().UTC()
	maxAge := s.sessionMaxAge()
	expiresAt := now.Add(maxAge)

	rawData, err := json.Marshal(data)
	if err != nil {
		return nil, fmt.Errorf("auth: marshal session data: %w", err)
	}
	createdUnix := float64(now.UnixNano()) / 1e9
	expiresUnix := float64(expiresAt.UnixNano()) / 1e9
	sig := s.signSession(sid, string(rawData), data.UserID)

	_, err = s.writer.ExecContext(
		ctx,
		`INSERT INTO sessions (session_id, data, created_at, expires_at, signature, user_id) VALUES (?, ?, ?, ?, ?, ?)`,
		sid,
		string(rawData),
		createdUnix,
		expiresUnix,
		sig,
		data.UserID,
	)
	if err != nil {
		return nil, fmt.Errorf("auth: insert session: %w", err)
	}

	return &Session{
		ID:        sid,
		UserID:    data.UserID,
		Data:      data,
		CreatedAt: now,
		ExpiresAt: expiresAt,
	}, nil
}

// GetSession loads and validates a persisted session from SQLite.
// Expired sessions are automatically removed and return ErrSessionExpired.
func (s *Service) GetSession(ctx context.Context, sessionID string) (*Session, error) {
	if s.reader == nil {
		return nil, errors.New("auth: database reader not configured")
	}
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return nil, ErrSessionNotFound
	}

	var (
		rawData     string
		createdUnix float64
		expiresUnix float64
		signature   string
		userID      string
	)
	err := s.reader.QueryRowContext(
		ctx,
		`SELECT data, created_at, expires_at, COALESCE(signature, ''), COALESCE(user_id, '') FROM sessions WHERE session_id = ?`,
		sid,
	).Scan(&rawData, &createdUnix, &expiresUnix, &signature, &userID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrSessionNotFound
		}
		return nil, fmt.Errorf("auth: query session: %w", err)
	}

	now := s.now().UTC()
	expiresAt := unixFloatToTime(expiresUnix)
	if !now.Before(expiresAt) {
		_ = s.DeleteSession(ctx, sid)
		return nil, ErrSessionExpired
	}

	// Verify HMAC signature when present (legacy rows without signature may still exist in migrated DBs,
	// while all sessions created by Go always carry a signature).
	if signature != "" {
		expected := s.signSession(sid, rawData, userID)
		if subtle.ConstantTimeCompare([]byte(signature), []byte(expected)) != 1 {
			return nil, ErrSessionInvalid
		}
	}

	var data SessionData
	if err := json.Unmarshal([]byte(rawData), &data); err != nil {
		_ = s.DeleteSession(ctx, sid)
		return nil, fmt.Errorf("auth: decode session data: %w", err)
	}
	if data.UserID == "" {
		data.UserID = userID
	}
	// Reject and purge legacy/incomplete rows (for example Python-era sessions
	// whose payload is `{}` or nests user data under another key). Without a
	// subject or role such a row cannot identify an account and must never be
	// treated as an authenticated principal.
	if strings.TrimSpace(data.UserID) == "" || strings.TrimSpace(data.Role) == "" {
		_ = s.DeleteSession(ctx, sid)
		return nil, ErrSessionInvalid
	}

	return &Session{
		ID:        sid,
		UserID:    data.UserID,
		Data:      data,
		CreatedAt: unixFloatToTime(createdUnix),
		ExpiresAt: expiresAt,
	}, nil
}

// RefreshSession extends a valid session's expiration time by the configured SessionMaxAge.
func (s *Service) RefreshSession(ctx context.Context, sessionID string) (*Session, error) {
	sess, err := s.GetSession(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	now := s.now().UTC()
	newExpires := now.Add(s.sessionMaxAge())
	expiresUnix := float64(newExpires.UnixNano()) / 1e9

	res, err := s.writer.ExecContext(
		ctx,
		`UPDATE sessions SET expires_at = ? WHERE session_id = ?`,
		expiresUnix,
		sess.ID,
	)
	if err != nil {
		return nil, fmt.Errorf("auth: refresh session: %w", err)
	}
	if affected, _ := res.RowsAffected(); affected == 0 {
		return nil, ErrSessionNotFound
	}
	sess.ExpiresAt = newExpires
	return sess, nil
}

// DeleteSession revokes a single session by ID.
func (s *Service) DeleteSession(ctx context.Context, sessionID string) error {
	if s.writer == nil {
		return nil
	}
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return nil
	}
	_, err := s.writer.ExecContext(ctx, `DELETE FROM sessions WHERE session_id = ?`, sid)
	if err != nil {
		return fmt.Errorf("auth: delete session: %w", err)
	}
	return nil
}

// CleanupExpiredSessions deletes all sessions whose expires_at <= now and returns the number removed.
func (s *Service) CleanupExpiredSessions(ctx context.Context) (int64, error) {
	if s.writer == nil {
		return 0, errors.New("auth: database writer not configured")
	}
	nowUnix := float64(s.now().UTC().UnixNano()) / 1e9
	res, err := s.writer.ExecContext(ctx, `DELETE FROM sessions WHERE expires_at <= ?`, nowUnix)
	if err != nil {
		return 0, fmt.Errorf("auth: cleanup expired sessions: %w", err)
	}
	n, _ := res.RowsAffected()
	return n, nil
}

// CleanupStaleSessions deletes expired sessions plus legacy rows that cannot be
// interpreted as a Go SessionData payload (blank user_id, `{}` data, or the old
// Python session shape without user_id/auth_source/role keys). It is safe to
// call on every startup: valid Go sessions always carry those keys.
func (s *Service) CleanupStaleSessions(ctx context.Context) (int64, error) {
	if s.writer == nil {
		return 0, errors.New("auth: database writer not configured")
	}
	nowUnix := float64(s.now().UTC().UnixNano()) / 1e9
	res, err := s.writer.ExecContext(ctx, `
		DELETE FROM sessions
		WHERE expires_at <= ?
		   OR COALESCE(user_id, '') = ''
		   OR data IS NULL
		   OR TRIM(data) = ''
		   OR TRIM(data) = '{}'
		   OR data NOT LIKE '%"user_id"%'
		   OR data NOT LIKE '%"auth_source"%'
		   OR data NOT LIKE '%"role"%'`, nowUnix)
	if err != nil {
		return 0, fmt.Errorf("auth: cleanup stale sessions: %w", err)
	}
	n, _ := res.RowsAffected()
	return n, nil
}

// SetSessionCookie writes the session_id cookie with HttpOnly and SameSite=Lax flags.
func (s *Service) SetSessionCookie(w http.ResponseWriter, r *http.Request, sess *Session) {
	if sess == nil {
		return
	}
	maxAgeSec := int(s.sessionMaxAge().Seconds())
	if maxAgeSec <= 0 {
		maxAgeSec = int(DefaultSessionMaxAge.Seconds())
	}
	http.SetCookie(w, &http.Cookie{
		Name:     s.sessionCookieName(),
		Value:    sess.ID,
		Path:     "/",
		MaxAge:   maxAgeSec,
		Expires:  sess.ExpiresAt.UTC(),
		HttpOnly: true,
		Secure:   s.shouldUseSecureCookie(r),
		SameSite: http.SameSiteLaxMode,
	})
}

// ClearSessionCookie expires the session_id cookie on the client.
func (s *Service) ClearSessionCookie(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name:     s.sessionCookieName(),
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		Expires:  time.Unix(0, 0).UTC(),
		HttpOnly: true,
		Secure:   s.shouldUseSecureCookie(r),
		SameSite: http.SameSiteLaxMode,
	})
}

func (s *Service) sessionCookieName() string {
	if strings.TrimSpace(s.cfg.SessionCookieName) != "" {
		return strings.TrimSpace(s.cfg.SessionCookieName)
	}
	return DefaultSessionCookieName
}

func (s *Service) sessionMaxAge() time.Duration {
	s.settingsMu.RLock()
	d := s.settings.SessionMaxAge
	s.settingsMu.RUnlock()
	if d > 0 {
		return d
	}
	if s.cfg.SessionMaxAge > 0 {
		return s.cfg.SessionMaxAge
	}
	return DefaultSessionMaxAge
}

func (s *Service) shouldUseSecureCookie(r *http.Request) bool {
	if s.cfg.CookieSecure {
		return true
	}
	if r == nil {
		return false
	}
	if r.TLS != nil {
		return true
	}
	return strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")), "https")
}

func (s *Service) signSession(sessionID, rawData, userID string) string {
	mac := hmac.New(sha256.New, s.sessionSecret)
	_, _ = mac.Write([]byte(sessionID))
	_, _ = mac.Write([]byte{0})
	_, _ = mac.Write([]byte(userID))
	_, _ = mac.Write([]byte{0})
	_, _ = mac.Write([]byte(rawData))
	return hex.EncodeToString(mac.Sum(nil))
}

func generateSecureRandomID(numBytes int) (string, error) {
	buf := make([]byte, numBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

func unixFloatToTime(ts float64) time.Time {
	sec := int64(ts)
	nsec := int64((ts - float64(sec)) * 1e9)
	return time.Unix(sec, nsec).UTC()
}
