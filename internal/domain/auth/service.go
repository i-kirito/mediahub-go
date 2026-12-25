package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"golang.org/x/crypto/argon2"
	"golang.org/x/crypto/bcrypt"

	"mediahub-go/internal/gateway/emby"
	"mediahub-go/internal/platform/db"
	"mediahub-go/internal/platform/logx"
)

// DomainName identifies this domain module in the Strangler Fig registry.
const DomainName = "auth"

const (
	totpPendingRole     = "totp_pending"
	totpPendingTTL      = 5 * time.Minute
	authSettingsKVKey   = "auth_settings"
	authJWTSecretKVKey  = "auth_jwt_secret"
	localAdminUserID    = "local-admin"
	argon2DefaultMemory = 64 * 1024 // 64 MiB
	argon2DefaultTime   = 1
	argon2DefaultThread = 4
	argon2DefaultKeyLen = 32
	argon2SaltLen       = 16
)

var (
	ErrUnauthorized       = errors.New("auth: unauthorized")
	ErrAdminRequired      = errors.New("auth: administrator privileges required")
	ErrInvalidCredentials = errors.New("auth: invalid username or password")
	ErrLocalAuthDisabled  = errors.New("auth: local authentication is disabled")
	ErrEmbyAuthDisabled   = errors.New("auth: emby authentication is disabled")
	ErrUserDisabled       = errors.New("auth: user account is disabled")
	ErrTOTPRequired       = errors.New("auth: totp verification required")
	ErrInvalidTOTP        = errors.New("auth: invalid totp code")
	ErrTOTPNotConfigured  = errors.New("auth: totp not configured")
	ErrEmbyUnavailable    = errors.New("auth: emby authenticator not configured")
	ErrEmbyClientBlocked  = errors.New("auth: media server blocked this client")
)

// Claims represents standard MediaHub-Go JWT session claims.
type Claims struct {
	Username   string `json:"username"`
	Role       string `json:"role"`
	AuthSource string `json:"auth_source,omitempty"`
	RealRole   string `json:"real_role,omitempty"`
	jwt.RegisteredClaims
}

// TokenManager signs and validates HS256 JWT tokens.
type TokenManager struct {
	secret []byte
	issuer string
	nowFn  func() time.Time
}

// NewTokenManager constructs a TokenManager.
func NewTokenManager(secret, issuer string) (*TokenManager, error) {
	if len(secret) < 16 {
		return nil, errors.New("auth: jwt secret must be at least 16 bytes")
	}
	if issuer == "" {
		issuer = "mediahub-go"
	}
	return &TokenManager{
		secret: []byte(secret),
		issuer: issuer,
		nowFn:  time.Now,
	}, nil
}

// Issue creates a signed JWT string valid for ttl.
func (m *TokenManager) Issue(subject, username, role string, ttl time.Duration) (string, error) {
	return m.issueWithMeta(subject, username, role, "", "", ttl)
}

func (m *TokenManager) issueWithMeta(subject, username, role, authSource, realRole string, ttl time.Duration) (string, error) {
	if ttl <= 0 {
		ttl = 24 * time.Hour
	}
	now := time.Now().UTC()
	if m.nowFn != nil {
		now = m.nowFn().UTC()
	}
	claims := Claims{
		Username:   username,
		Role:       role,
		AuthSource: authSource,
		RealRole:   realRole,
		RegisteredClaims: jwt.RegisteredClaims{
			Issuer:    m.issuer,
			Subject:   subject,
			IssuedAt:  jwt.NewNumericDate(now),
			ExpiresAt: jwt.NewNumericDate(now.Add(ttl)),
		},
	}
	tok := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	return tok.SignedString(m.secret)
}

// Parse verifies a signed JWT string and returns its Claims.
func (m *TokenManager) Parse(tokenString string) (*Claims, error) {
	opts := []jwt.ParserOption{}
	if m.nowFn != nil {
		opts = append(opts, jwt.WithTimeFunc(m.nowFn))
	}
	tok, err := jwt.ParseWithClaims(tokenString, &Claims{}, func(token *jwt.Token) (any, error) {
		if _, ok := token.Method.(*jwt.SigningMethodHMAC); !ok {
			return nil, fmt.Errorf("auth: unexpected signing method %v", token.Header["alg"])
		}
		return m.secret, nil
	}, opts...)
	if err != nil {
		return nil, err
	}
	claims, ok := tok.Claims.(*Claims)
	if !ok || !tok.Valid {
		return nil, errors.New("auth: invalid token claims")
	}
	return claims, nil
}

// HashPassword hashes a plaintext password using bcrypt.
func HashPassword(plain string) (string, error) {
	if plain == "" {
		return "", errors.New("auth: empty password")
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(plain), bcrypt.DefaultCost)
	if err != nil {
		return "", err
	}
	return string(hash), nil
}

// HashPasswordArgon2id hashes a plaintext password using Argon2id in standard PHC string format.
func HashPasswordArgon2id(plain string) (string, error) {
	if plain == "" {
		return "", errors.New("auth: empty password")
	}
	salt := make([]byte, argon2SaltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", fmt.Errorf("auth: generate argon2id salt: %w", err)
	}
	key := argon2.IDKey([]byte(plain), salt, argon2DefaultTime, argon2DefaultMemory, argon2DefaultThread, argon2DefaultKeyLen)
	b64Salt := base64.RawStdEncoding.EncodeToString(salt)
	b64Key := base64.RawStdEncoding.EncodeToString(key)
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s",
		argon2.Version, argon2DefaultMemory, argon2DefaultTime, argon2DefaultThread, b64Salt, b64Key), nil
}

// VerifyArgon2id compares an Argon2id PHC hash string against a plaintext candidate in constant time.
func VerifyArgon2id(encodedHash, plain string) bool {
	if !strings.HasPrefix(encodedHash, "$argon2id$") || plain == "" {
		return false
	}
	parts := strings.Split(encodedHash, "$")
	if len(parts) != 6 {
		return false
	}
	var version int
	if _, err := fmt.Sscanf(parts[2], "v=%d", &version); err != nil || version != argon2.Version {
		return false
	}
	var memory uint32
	var iterations uint32
	var parallelism uint8
	if _, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &memory, &iterations, &parallelism); err != nil {
		return false
	}
	if memory == 0 || iterations == 0 || parallelism == 0 {
		return false
	}
	salt, err := base64.RawStdEncoding.DecodeString(parts[4])
	if err != nil || len(salt) == 0 {
		return false
	}
	expected, err := base64.RawStdEncoding.DecodeString(parts[5])
	if err != nil || len(expected) == 0 {
		return false
	}
	derived := argon2.IDKey([]byte(plain), salt, iterations, memory, parallelism, uint32(len(expected)))
	return subtle.ConstantTimeCompare(derived, expected) == 1
}

// VerifyPassword compares a bcrypt or argon2id password hash with a plaintext candidate.
func VerifyPassword(hash, plain string) bool {
	if hash == "" || plain == "" {
		return false
	}
	if strings.HasPrefix(hash, "$argon2id$") {
		return VerifyArgon2id(hash, plain)
	}
	if strings.HasPrefix(hash, "$2a$") || strings.HasPrefix(hash, "$2b$") || strings.HasPrefix(hash, "$2y$") {
		return bcrypt.CompareHashAndPassword([]byte(hash), []byte(plain)) == nil
	}
	return false
}

// EmbyAuthenticator abstracts Emby's AuthenticateByName call (satisfied by *emby.HTTPClient).
type EmbyAuthenticator interface {
	AuthenticateByName(ctx context.Context, username, password string) (*emby.AuthResult, error)
}

// AuthSettings represents runtime authentication settings exposed by /api/auth/settings.
type AuthSettings struct {
	LocalAuthEnabled     bool          `json:"local_auth_enabled"`
	DisableEmbyAuth      bool          `json:"disable_emby_auth"`
	SessionMaxAge        time.Duration `json:"-"`
	SessionMaxAgeSeconds int           `json:"session_max_age_seconds"`
	TOTPIssuer           string        `json:"totp_issuer"`
	EmbyConfigured       bool          `json:"emby_configured"`
}

// AuthSettingsUpdate allows administrators to update authentication settings.
type AuthSettingsUpdate struct {
	LocalAuthEnabled     *bool   `json:"local_auth_enabled,omitempty"`
	EnableLocalAuth      *bool   `json:"enable_local_auth,omitempty"`
	DisableEmbyAuth      *bool   `json:"disable_emby_auth,omitempty"`
	SessionMaxAgeSeconds *int    `json:"session_max_age_seconds,omitempty"`
	TOTPIssuer           *string `json:"totp_issuer,omitempty"`
}

// ServiceConfig configures the Stage 1 authentication domain Service.
type ServiceConfig struct {
	DB                   *db.SQLiteDB
	Reader               *sql.DB
	Writer               *sql.DB
	Emby                 EmbyAuthenticator
	JWTSecret            string
	SessionCookieName    string
	SessionMaxAge        time.Duration
	CookieSecure         bool
	LocalAuthEnabled     *bool
	LocalAdminUsername   string
	LocalAdminPassword   string
	TOTPIssuer           string
	LoginRateLimitMax    int
	LoginRateLimitWindow time.Duration
	CSRFExemptPaths      []string
	ServerTypeProvider   func() string
	Logger               *logx.Logger
	NowFunc              func() time.Time
	EnvLookup            func(string) (string, bool)
}

// LoginRequest carries credentials for dual local/Emby login.
type LoginRequest struct {
	Username string `json:"username"`
	Password string `json:"password"`
	TOTPCode string `json:"totp_code,omitempty"`
	AuthType string `json:"auth_type,omitempty"` // "", "local", "emby", "fbz", "jellyfin", "media_server"
}

// LoginResult is returned by Service.Login.
type LoginResult struct {
	Session        *Session   `json:"-"`
	Principal      *Principal `json:"user,omitempty"`
	TOTPRequired   bool       `json:"totp_required,omitempty"`
	PendingToken   string     `json:"pending_token,omitempty"`
	FBZAccessToken string     `json:"-"`
}

// Service owns Stage 1 authentication, persistent sessions, TOTP 2FA, API tokens, CSRF, and login throttling.
type Service struct {
	cfg           ServiceConfig
	reader        *sql.DB
	writer        *sql.DB
	emby          EmbyAuthenticator
	tokens        *TokenManager
	sessionSecret []byte
	rateLimiter   *LoginRateLimiter
	logger        *logx.Logger
	nowFn         func() time.Time

	localAdminUser string
	localAdminPass string

	settingsMu sync.RWMutex
	settings   AuthSettings
}

// NewService initializes the authentication domain Service and ensures required SQLite tables exist.
func NewService(ctx context.Context, cfg ServiceConfig) (*Service, error) {
	reader := cfg.Reader
	writer := cfg.Writer
	if cfg.DB != nil {
		if reader == nil {
			reader = cfg.DB.Reader
		}
		if writer == nil {
			writer = cfg.DB.Writer
		}
	}
	if reader == nil && writer != nil {
		reader = writer
	}
	if writer == nil && reader != nil {
		writer = reader
	}

	nowFn := cfg.NowFunc
	if nowFn == nil {
		nowFn = time.Now
	}

	envLookup := cfg.EnvLookup
	if envLookup == nil {
		envLookup = os.LookupEnv
	}

	// Ensure auth tables exist before resolving/persisting the fallback JWT secret.
	if writer != nil {
		if err := ensureAuthSchema(ctx, writer); err != nil {
			return nil, err
		}
	}

	secret := strings.TrimSpace(cfg.JWTSecret)
	if len(secret) < 16 {
		if envSecret, ok := envLookup("JWT_SECRET"); ok && len(strings.TrimSpace(envSecret)) >= 16 {
			secret = strings.TrimSpace(envSecret)
		} else if writer != nil && reader != nil {
			persisted, pErr := loadOrPersistJWTSecret(ctx, reader, writer, nowFn)
			if pErr != nil {
				return nil, fmt.Errorf("auth: persist jwt secret: %w", pErr)
			}
			secret = persisted
		} else {
			gen, err := generateSecureRandomID(32)
			if err != nil {
				return nil, fmt.Errorf("auth: generate secret: %w", err)
			}
			secret = gen
		}
	}

	tm, err := NewTokenManager(secret, "mediahub-go")
	if err != nil {
		return nil, err
	}
	tm.nowFn = nowFn

	adminUser := strings.TrimSpace(cfg.LocalAdminUsername)
	if adminUser == "" {
		if v, ok := envLookup("LOCAL_ADMIN_USERNAME"); ok {
			adminUser = strings.TrimSpace(v)
		}
	}
	adminPass := cfg.LocalAdminPassword
	if adminPass == "" {
		if v, ok := envLookup("LOCAL_ADMIN_PASSWORD"); ok {
			adminPass = v
		}
	}

	localAuthEnabled := true
	if cfg.LocalAuthEnabled != nil {
		localAuthEnabled = *cfg.LocalAuthEnabled
	} else if v, ok := envLookup("LOCAL_AUTH_ENABLED"); ok {
		if parsed, pErr := strconv.ParseBool(strings.TrimSpace(v)); pErr == nil {
			localAuthEnabled = parsed
		}
	}

	maxAge := cfg.SessionMaxAge
	if maxAge <= 0 {
		maxAge = DefaultSessionMaxAge
	}
	totpIssuer := strings.TrimSpace(cfg.TOTPIssuer)
	if totpIssuer == "" {
		totpIssuer = defaultTOTPIssuer
	}

	sessionKeySum := sha256.Sum256([]byte("mediahub-session-hmac:" + secret))

	svc := &Service{
		cfg:            cfg,
		reader:         reader,
		writer:         writer,
		emby:           cfg.Emby,
		tokens:         tm,
		sessionSecret:  sessionKeySum[:],
		rateLimiter:    NewLoginRateLimiter(cfg.LoginRateLimitMax, cfg.LoginRateLimitWindow, nowFn),
		logger:         cfg.Logger,
		nowFn:          nowFn,
		localAdminUser: adminUser,
		localAdminPass: adminPass,
		settings: AuthSettings{
			LocalAuthEnabled:     localAuthEnabled,
			SessionMaxAge:        maxAge,
			SessionMaxAgeSeconds: int(maxAge.Seconds()),
			TOTPIssuer:           totpIssuer,
			EmbyConfigured:       cfg.Emby != nil,
		},
	}

	if writer != nil {
		if err := svc.EnsureSchema(ctx); err != nil {
			return nil, err
		}
		svc.loadPersistedSettings(ctx)
	}

	return svc, nil
}

// RateLimiter exposes the login sliding-window limiter for inspection or manual reset.
func (s *Service) RateLimiter() *LoginRateLimiter {
	return s.rateLimiter
}

// TokenManager exposes the underlying JWT TokenManager.
func (s *Service) TokenManager() *TokenManager {
	return s.tokens
}

// DeriveKey derives a deterministic 32-byte purpose-scoped key from the persisted session secret
// without exposing the raw JWT signing secret.
func (s *Service) DeriveKey(purpose string) []byte {
	if s == nil || len(s.sessionSecret) == 0 {
		return nil
	}
	sum := sha256.Sum256([]byte("mediahub-derive:" + purpose + ":" + string(s.sessionSecret)))
	out := make([]byte, len(sum))
	copy(out, sum[:])
	return out
}

// EnsureSchema idempotently ensures Stage 1 auth tables compatible with mediahub.db exist.
func (s *Service) EnsureSchema(ctx context.Context) error {
	return ensureAuthSchema(ctx, s.writer)
}

func ensureAuthSchema(ctx context.Context, writer *sql.DB) error {
	if writer == nil {
		return nil
	}
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS sessions (
			session_id TEXT PRIMARY KEY,
			data TEXT NOT NULL DEFAULT '{}',
			created_at REAL NOT NULL,
			expires_at REAL NOT NULL,
			signature TEXT NOT NULL DEFAULT '',
			user_id TEXT DEFAULT ''
		)`,
		`CREATE INDEX IF NOT EXISTS idx_sessions_expires_at ON sessions (expires_at)`,
		`CREATE TABLE IF NOT EXISTS api_tokens (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			user_id TEXT NOT NULL,
			token TEXT NOT NULL UNIQUE,
			name TEXT NOT NULL,
			expires_at DATETIME,
			created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
			last_used_at DATETIME,
			token_hash TEXT
		)`,
		`CREATE INDEX IF NOT EXISTS idx_api_tokens_hash ON api_tokens (token_hash)`,
		`CREATE TABLE IF NOT EXISTS local_users (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			username TEXT UNIQUE NOT NULL,
			password_hash TEXT NOT NULL,
			role TEXT DEFAULT 'admin',
			remark TEXT DEFAULT '',
			avatar TEXT DEFAULT '',
			is_enabled INTEGER DEFAULT 1,
			permissions TEXT DEFAULT '[]',
			created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
			updated_at DATETIME DEFAULT CURRENT_TIMESTAMP,
			last_login_at DATETIME,
			last_login_ip TEXT,
			totp_secret TEXT DEFAULT '',
			totp_enabled INTEGER DEFAULT 0
		)`,
		`CREATE TABLE IF NOT EXISTS auth_totp_secrets (
			user_id TEXT PRIMARY KEY,
			username TEXT NOT NULL DEFAULT '',
			secret TEXT NOT NULL DEFAULT '',
			enabled INTEGER NOT NULL DEFAULT 0,
			updated_at TEXT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS kv_state (
			key TEXT PRIMARY KEY,
			value_json TEXT NOT NULL,
			updated_at TEXT NOT NULL
		)`,
	}
	for _, stmt := range stmts {
		if _, err := writer.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("auth: ensure schema: %w", err)
		}
	}
	return nil
}

// loadOrPersistJWTSecret ensures a stable signing secret survives process restarts when
// JWT_SECRET is not explicitly provided via environment or config.json.
func loadOrPersistJWTSecret(ctx context.Context, reader, writer *sql.DB, nowFn func() time.Time) (string, error) {
	var raw string
	err := reader.QueryRowContext(ctx, `SELECT value_json FROM kv_state WHERE key = ?`, authJWTSecretKVKey).Scan(&raw)
	if err == nil {
		var existing string
		if jErr := json.Unmarshal([]byte(raw), &existing); jErr == nil && len(strings.TrimSpace(existing)) >= 16 {
			return strings.TrimSpace(existing), nil
		}
		if len(strings.TrimSpace(raw)) >= 16 {
			return strings.TrimSpace(raw), nil
		}
	}

	gen, err := generateSecureRandomID(32)
	if err != nil {
		return "", err
	}
	encoded, err := json.Marshal(gen)
	if err != nil {
		return "", err
	}
	nowStr := nowFn().UTC().Format("2006-01-02T15:04:05.000000000Z")
	if _, err := writer.ExecContext(ctx,
		`INSERT OR IGNORE INTO kv_state (key, value_json, updated_at) VALUES (?, ?, ?)`,
		authJWTSecretKVKey, string(encoded), nowStr,
	); err != nil {
		return "", err
	}

	if err := reader.QueryRowContext(ctx, `SELECT value_json FROM kv_state WHERE key = ?`, authJWTSecretKVKey).Scan(&raw); err != nil {
		return "", err
	}
	var resolved string
	if jErr := json.Unmarshal([]byte(raw), &resolved); jErr == nil && len(strings.TrimSpace(resolved)) >= 16 {
		return strings.TrimSpace(resolved), nil
	}
	return gen, nil
}

// CreateLocalUser inserts a new user into local_users using Argon2id by default (or an existing hash).
func (s *Service) CreateLocalUser(ctx context.Context, username, password, role string, useArgon2 bool) (int64, error) {
	if s.writer == nil {
		return 0, errors.New("auth: database writer not configured")
	}
	user := strings.TrimSpace(username)
	if user == "" || password == "" {
		return 0, errors.New("auth: username and password are required")
	}
	if strings.TrimSpace(role) == "" {
		role = "admin"
	}

	var hash string
	var err error
	if useArgon2 {
		hash, err = HashPasswordArgon2id(password)
	} else {
		hash, err = HashPassword(password)
	}
	if err != nil {
		return 0, err
	}

	nowStr := s.now().UTC().Format(time.RFC3339)
	res, err := s.writer.ExecContext(
		ctx,
		`INSERT INTO local_users (username, password_hash, role, is_enabled, created_at, updated_at) VALUES (?, ?, ?, 1, ?, ?)`,
		user, hash, role, nowStr, nowStr,
	)
	if err != nil {
		return 0, fmt.Errorf("auth: create local user: %w", err)
	}
	id, _ := res.LastInsertId()
	return id, nil
}

// Login authenticates a user via local admin/local_users or Emby AuthenticateByName,
// enforces TOTP 2FA if enabled, and issues a persisted session upon completion.
func (s *Service) Login(ctx context.Context, req LoginRequest) (*LoginResult, error) {
	username := strings.TrimSpace(req.Username)
	if username == "" || req.Password == "" {
		return nil, ErrInvalidCredentials
	}

	authType := strings.ToLower(strings.TrimSpace(req.AuthType))
	var (
		principal *Principal
		err       error
	)

	switch {
	case authType == "local":
		if !s.GetSettings().LocalAuthEnabled {
			return nil, ErrLocalAuthDisabled
		}
		principal, _, err = s.authenticateLocal(ctx, username, req.Password)
	case isMediaServerAuthType(authType):
		if s.GetSettings().DisableEmbyAuth {
			return nil, ErrEmbyAuthDisabled
		}
		principal, err = s.authenticateEmby(ctx, username, req.Password)
	default:
		st := s.GetSettings()
		if st.LocalAuthEnabled {
			var matchedUser bool
			principal, matchedUser, err = s.authenticateLocal(ctx, username, req.Password)
			if err == nil {
				break
			}
			// If a local user with that username explicitly exists (or is disabled), do not fall back to Emby.
			if matchedUser {
				return nil, err
			}
		}
		if s.emby != nil && !st.DisableEmbyAuth {
			principal, err = s.authenticateEmby(ctx, username, req.Password)
		} else {
			err = ErrInvalidCredentials
		}
	}

	if err != nil || principal == nil {
		if err == nil {
			err = ErrInvalidCredentials
		}
		return nil, err
	}

	// Check TOTP 2FA requirement.
	totpSecret, totpEnabled, err := s.getTOTPRecord(ctx, principal.UserID)
	if err != nil {
		return nil, err
	}
	if totpEnabled && totpSecret != "" {
		if strings.TrimSpace(req.TOTPCode) == "" {
			pending, pErr := s.tokens.issueWithMeta(
				principal.UserID,
				principal.Username,
				totpPendingRole,
				principal.AuthSource,
				principal.Role,
				totpPendingTTL,
			)
			if pErr != nil {
				return nil, fmt.Errorf("auth: issue totp pending token: %w", pErr)
			}
			return &LoginResult{
				TOTPRequired: true,
				PendingToken: pending,
			}, nil
		}
		if !VerifyTOTPCode(totpSecret, req.TOTPCode, s.now()) {
			return nil, ErrInvalidTOTP
		}
	}

	sess, err := s.CreateSession(ctx, SessionData{
		UserID:      principal.UserID,
		Username:    principal.Username,
		Role:        principal.Role,
		AuthSource:  principal.AuthSource,
		Permissions: principal.Permissions,
		TOTPPassed:  totpEnabled,
	})
	if err != nil {
		return nil, err
	}
	principal.SessionID = sess.ID
	return &LoginResult{
		Session:   sess,
		Principal: principal,
	}, nil
}

// CompleteTOTPLogin validates the short-lived pending token and TOTP code to finalize 2FA login.
func (s *Service) CompleteTOTPLogin(ctx context.Context, pendingToken, code string) (*LoginResult, error) {
	claims, err := s.tokens.Parse(strings.TrimSpace(pendingToken))
	if err != nil || claims == nil || claims.Role != totpPendingRole {
		return nil, ErrUnauthorized
	}

	secret, enabled, err := s.getTOTPRecord(ctx, claims.Subject)
	if err != nil {
		return nil, err
	}
	if !enabled || secret == "" {
		return nil, ErrTOTPNotConfigured
	}
	if !VerifyTOTPCode(secret, code, s.now()) {
		return nil, ErrInvalidTOTP
	}

	role := claims.RealRole
	if role == "" {
		role = "user"
	}
	source := claims.AuthSource
	if source == "" {
		source = "local"
	}

	principal := &Principal{
		UserID:     claims.Subject,
		Username:   claims.Username,
		Role:       role,
		AuthSource: source,
	}
	if isMediaServerAuthType(source) && !principal.IsAdmin() {
		return nil, ErrAdminRequired
	}
	// Re-validate local_users status, role, and current permissions before minting
	// a session so a disabled/deleted/demoted account cannot finish a pending 2FA login.
	if err := s.syncLocalPrincipal(ctx, principal); err != nil {
		return nil, err
	}

	sess, err := s.CreateSession(ctx, SessionData{
		UserID:      principal.UserID,
		Username:    principal.Username,
		Role:        principal.Role,
		AuthSource:  principal.AuthSource,
		Permissions: principal.Permissions,
		TOTPPassed:  true,
	})
	if err != nil {
		return nil, err
	}
	principal.SessionID = sess.ID

	return &LoginResult{
		Session:   sess,
		Principal: principal,
	}, nil
}

// SetupTOTP generates and persists an unenabled TOTP secret for userID.
func (s *Service) SetupTOTP(ctx context.Context, userID, username string) (*TOTPSetup, error) {
	if s.writer == nil {
		return nil, errors.New("auth: database writer not configured")
	}
	uid := strings.TrimSpace(userID)
	if uid == "" {
		return nil, errors.New("auth: user_id is required")
	}
	account := strings.TrimSpace(username)
	if account == "" {
		account = uid
	}
	setup, err := GenerateTOTPSecret(s.GetSettings().TOTPIssuer, account)
	if err != nil {
		return nil, err
	}

	nowStr := s.now().UTC().Format(time.RFC3339)
	_, err = s.writer.ExecContext(
		ctx,
		`INSERT INTO auth_totp_secrets (user_id, username, secret, enabled, updated_at)
		 VALUES (?, ?, ?, 0, ?)
		 ON CONFLICT(user_id) DO UPDATE SET username = excluded.username, secret = excluded.secret, enabled = 0, updated_at = excluded.updated_at`,
		uid, account, setup.Secret, nowStr,
	)
	if err != nil {
		return nil, fmt.Errorf("auth: persist totp setup: %w", err)
	}
	// Mirror to local_users if this is a DB local user.
	if localID, ok := parseLocalUserID(uid); ok {
		_, _ = s.writer.ExecContext(ctx, `UPDATE local_users SET totp_secret = ?, totp_enabled = 0, updated_at = ? WHERE id = ?`, setup.Secret, nowStr, localID)
	}

	return setup, nil
}

// VerifyAndEnableTOTP verifies a TOTP code against the pending secret and enables 2FA for userID.
func (s *Service) VerifyAndEnableTOTP(ctx context.Context, userID, code string) error {
	if s.writer == nil {
		return errors.New("auth: database writer not configured")
	}
	uid := strings.TrimSpace(userID)
	secret, _, err := s.getTOTPRecord(ctx, uid)
	if err != nil {
		return err
	}
	if secret == "" {
		return ErrTOTPNotConfigured
	}
	if !VerifyTOTPCode(secret, code, s.now()) {
		return ErrInvalidTOTP
	}

	nowStr := s.now().UTC().Format(time.RFC3339)
	if _, err := s.writer.ExecContext(ctx, `UPDATE auth_totp_secrets SET enabled = 1, updated_at = ? WHERE user_id = ?`, nowStr, uid); err != nil {
		return fmt.Errorf("auth: enable totp: %w", err)
	}
	if localID, ok := parseLocalUserID(uid); ok {
		_, _ = s.writer.ExecContext(ctx, `UPDATE local_users SET totp_enabled = 1, updated_at = ? WHERE id = ?`, nowStr, localID)
	}
	return nil
}

// DisableTOTP verifies the user's current TOTP code and disables 2FA.
func (s *Service) DisableTOTP(ctx context.Context, userID, code string) error {
	if s.writer == nil {
		return errors.New("auth: database writer not configured")
	}
	uid := strings.TrimSpace(userID)
	secret, enabled, err := s.getTOTPRecord(ctx, uid)
	if err != nil {
		return err
	}
	if !enabled || secret == "" {
		return nil
	}
	if !VerifyTOTPCode(secret, code, s.now()) {
		return ErrInvalidTOTP
	}

	nowStr := s.now().UTC().Format(time.RFC3339)
	if _, err := s.writer.ExecContext(ctx, `DELETE FROM auth_totp_secrets WHERE user_id = ?`, uid); err != nil {
		return fmt.Errorf("auth: disable totp: %w", err)
	}
	if localID, ok := parseLocalUserID(uid); ok {
		_, _ = s.writer.ExecContext(ctx, `UPDATE local_users SET totp_secret = '', totp_enabled = 0, updated_at = ? WHERE id = ?`, nowStr, localID)
	}
	return nil
}

// IsTOTPEnabled reports whether TOTP 2FA is active for userID.
func (s *Service) IsTOTPEnabled(ctx context.Context, userID string) (bool, error) {
	_, enabled, err := s.getTOTPRecord(ctx, strings.TrimSpace(userID))
	return enabled, err
}

// GetSettings returns a safe copy of current authentication settings.
func (s *Service) GetSettings() AuthSettings {
	s.settingsMu.RLock()
	st := s.settings
	s.settingsMu.RUnlock()
	st.SessionMaxAgeSeconds = int(st.SessionMaxAge.Seconds())
	st.EmbyConfigured = s.emby != nil
	return st
}

// LocalAuthStats returns the number of enabled local accounts and whether at least one local admin exists.
func (s *Service) LocalAuthStats(ctx context.Context) (localUsersCount int, hasLocalAdmin bool) {
	if s.reader != nil {
		var dbTotal, dbAdmins int
		if err := s.reader.QueryRowContext(ctx, `SELECT COUNT(*) FROM local_users WHERE is_enabled = 1`).Scan(&dbTotal); err == nil {
			localUsersCount = dbTotal
		}
		if err := s.reader.QueryRowContext(ctx, `SELECT COUNT(*) FROM local_users WHERE is_enabled = 1 AND role = 'admin'`).Scan(&dbAdmins); err == nil && dbAdmins > 0 {
			hasLocalAdmin = true
		}
	}
	if s.localAdminUser != "" && s.localAdminPass != "" {
		hasLocalAdmin = true
		if localUsersCount == 0 {
			localUsersCount = 1
		}
	}
	return localUsersCount, hasLocalAdmin
}

// LoginPortal authenticates a user for the community portal (/api/requests/auth),
// preferring Emby credentials and falling back to local accounts when configured.
func (s *Service) LoginPortal(ctx context.Context, username, password string) (*LoginResult, error) {
	return s.LoginPortalWithTOTP(ctx, username, password, "")
}

// LoginPortalWithTOTP authenticates a portal user while enforcing TOTP 2FA if
// enabled on the matched account, preventing 2FA bypass through /api/requests/auth.
func (s *Service) LoginPortalWithTOTP(ctx context.Context, username, password, totpCode string) (*LoginResult, error) {
	u := strings.TrimSpace(username)
	if u == "" {
		return nil, ErrInvalidCredentials
	}
	var (
		principal    *Principal
		fbzToken     string
		err          error
		cleanupToken = true
	)
	defer func() {
		if cleanupToken && fbzToken != "" {
			uid := ""
			if principal != nil {
				uid = principal.UserID
			}
			s.cleanupEmbyEphemeralSession(ctx, uid, fbzToken)
		}
	}()
	if s.emby != nil {
		principal, fbzToken, err = s.authenticateEmbyWithToken(ctx, u, password)
	} else {
		err = ErrEmbyUnavailable
	}
	if err != nil && s.GetSettings().LocalAuthEnabled {
		if lp, matched, lErr := s.authenticateLocal(ctx, u, password); lErr == nil && lp != nil {
			principal = lp
			fbzToken = ""
			err = nil
		} else if matched {
			err = lErr
		}
	}
	if err != nil || principal == nil {
		if err == nil {
			err = ErrInvalidCredentials
		}
		return nil, err
	}

	// Enforce TOTP 2FA if enabled on this account so /api/requests/auth cannot
	// be abused to bypass 2FA and mint a privileged session cookie or JWT.
	totpSecret, totpEnabled, tErr := s.getTOTPRecord(ctx, principal.UserID)
	if tErr != nil {
		return nil, tErr
	}
	if totpEnabled && totpSecret != "" {
		if strings.TrimSpace(totpCode) == "" {
			return nil, ErrTOTPRequired
		}
		if !VerifyTOTPCode(totpSecret, totpCode, s.now()) {
			return nil, ErrInvalidTOTP
		}
	}

	sess, err := s.CreateSession(ctx, SessionData{
		UserID:      principal.UserID,
		Username:    principal.Username,
		Role:        principal.Role,
		AuthSource:  principal.AuthSource,
		Permissions: principal.Permissions,
		TOTPPassed:  totpEnabled,
	})
	if err != nil {
		return nil, err
	}
	principal.SessionID = sess.ID
	cleanupToken = false
	return &LoginResult{
		Session:        sess,
		Principal:      principal,
		FBZAccessToken: fbzToken,
	}, nil
}

// UpdateSettings updates and persists authentication settings in kv_state.
func (s *Service) UpdateSettings(ctx context.Context, upd AuthSettingsUpdate) (AuthSettings, error) {
	s.settingsMu.RLock()
	checkLocalAdmin := s.settings.DisableEmbyAuth || (upd.DisableEmbyAuth != nil && *upd.DisableEmbyAuth)
	s.settingsMu.RUnlock()

	hasLocalAdmin := false
	if checkLocalAdmin {
		_, hasLocalAdmin = s.LocalAuthStats(ctx)
	}

	s.settingsMu.Lock()
	st := s.settings
	if upd.EnableLocalAuth != nil {
		st.LocalAuthEnabled = *upd.EnableLocalAuth
	}
	if upd.LocalAuthEnabled != nil {
		st.LocalAuthEnabled = *upd.LocalAuthEnabled
	}
	if upd.DisableEmbyAuth != nil {
		st.DisableEmbyAuth = *upd.DisableEmbyAuth
	}
	if st.DisableEmbyAuth && !st.LocalAuthEnabled {
		s.settingsMu.Unlock()
		return AuthSettings{}, fmt.Errorf("禁用 %s 认证前必须先开启本地认证", s.serverLabel())
	}
	if st.DisableEmbyAuth {
		if !checkLocalAdmin {
			_, hasLocalAdmin = s.LocalAuthStats(ctx)
		}
		if !hasLocalAdmin {
			s.settingsMu.Unlock()
			return AuthSettings{}, fmt.Errorf("禁用 %s 登录前必须至少保留一个启用的本地管理员账号", s.serverLabel())
		}
	}
	if upd.SessionMaxAgeSeconds != nil {
		secs := *upd.SessionMaxAgeSeconds
		if secs < 300 || secs > 90*24*3600 {
			s.settingsMu.Unlock()
			return AuthSettings{}, errors.New("auth: session_max_age_seconds must be between 300 and 7776000")
		}
		st.SessionMaxAge = time.Duration(secs) * time.Second
		st.SessionMaxAgeSeconds = secs
	}
	if upd.TOTPIssuer != nil && strings.TrimSpace(*upd.TOTPIssuer) != "" {
		st.TOTPIssuer = strings.TrimSpace(*upd.TOTPIssuer)
	}
	s.settings = st
	s.settingsMu.Unlock()

	if s.writer != nil {
		raw, err := json.Marshal(st)
		if err != nil {
			return AuthSettings{}, err
		}
		_, err = s.writer.ExecContext(
			ctx,
			`INSERT INTO kv_state (key, value_json, updated_at) VALUES (?, ?, ?)
			 ON CONFLICT(key) DO UPDATE SET value_json = excluded.value_json, updated_at = excluded.updated_at`,
			authSettingsKVKey, string(raw), s.now().UTC().Format(time.RFC3339),
		)
		if err != nil {
			return AuthSettings{}, fmt.Errorf("auth: save auth settings: %w", err)
		}
	}
	return s.GetSettings(), nil
}

func (s *Service) loadPersistedSettings(ctx context.Context) {
	if s.reader == nil {
		return
	}
	var raw string
	err := s.reader.QueryRowContext(ctx, `SELECT value_json FROM kv_state WHERE key = ?`, authSettingsKVKey).Scan(&raw)
	if err != nil || strings.TrimSpace(raw) == "" {
		return
	}
	var saved AuthSettings
	if err := json.Unmarshal([]byte(raw), &saved); err != nil {
		return
	}
	s.settingsMu.Lock()
	defer s.settingsMu.Unlock()
	s.settings.LocalAuthEnabled = saved.LocalAuthEnabled
	s.settings.DisableEmbyAuth = saved.DisableEmbyAuth
	if saved.SessionMaxAgeSeconds >= 300 {
		s.settings.SessionMaxAge = time.Duration(saved.SessionMaxAgeSeconds) * time.Second
		s.settings.SessionMaxAgeSeconds = saved.SessionMaxAgeSeconds
	}
	if strings.TrimSpace(saved.TOTPIssuer) != "" {
		s.settings.TOTPIssuer = strings.TrimSpace(saved.TOTPIssuer)
	}
}

// syncLocalPrincipal refreshes a local_users-backed principal from the database
// so role changes, permission updates and account disabling take effect on the
// very next request (including sessions created before the change).
func (s *Service) syncLocalPrincipal(ctx context.Context, p *Principal) error {
	if p == nil || s.reader == nil {
		return nil
	}
	id, ok := parseLocalUserID(p.UserID)
	if !ok {
		return nil
	}
	var (
		username string
		role     string
		enabled  int
		permsRaw string
	)
	err := s.reader.QueryRowContext(ctx,
		`SELECT username, COALESCE(role, ''), COALESCE(is_enabled, 1), COALESCE(permissions, '[]')
		 FROM local_users WHERE id = ? LIMIT 1`, id).Scan(&username, &role, &enabled, &permsRaw)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrUnauthorized
		}
		return fmt.Errorf("auth: query local_users: %w", err)
	}
	if enabled == 0 {
		return ErrUnauthorized
	}
	role = strings.TrimSpace(role)
	if role == "" {
		return ErrUnauthorized
	}
	// A role changed in local_users invalidates existing sessions/tokens; the
	// user must sign in again so the new role is picked up cleanly.
	if prev := strings.TrimSpace(p.Role); prev != "" && !strings.EqualFold(prev, role) {
		return ErrUnauthorized
	}
	var perms []string
	if strings.TrimSpace(permsRaw) != "" {
		_ = json.Unmarshal([]byte(permsRaw), &perms)
	}
	p.Username = username
	p.Role = role
	p.Permissions = normalizePermissionList(perms)
	return nil
}

func (s *Service) authenticateLocal(ctx context.Context, username, password string) (*Principal, bool, error) {
	// 1. Check local_users table in mediahub.db first.
	if s.reader != nil {
		var (
			id           int64
			passwordHash string
			role         string
			isEnabled    int
			permsRaw     string
		)
		err := s.reader.QueryRowContext(
			ctx,
			`SELECT id, password_hash, COALESCE(role, 'admin'), COALESCE(is_enabled, 1), COALESCE(permissions, '[]')
			 FROM local_users WHERE username = ? LIMIT 1`,
			username,
		).Scan(&id, &passwordHash, &role, &isEnabled, &permsRaw)
		if err == nil {
			if isEnabled == 0 {
				return nil, true, ErrUserDisabled
			}
			if !VerifyPassword(passwordHash, password) {
				return nil, true, ErrInvalidCredentials
			}
			var perms []string
			_ = json.Unmarshal([]byte(permsRaw), &perms)
			if s.writer != nil {
				_, _ = s.writer.ExecContext(ctx, `UPDATE local_users SET last_login_at = ? WHERE id = ?`, s.now().UTC().Format(time.RFC3339), id)
			}
			return &Principal{
				UserID:      fmt.Sprintf("local:%d", id),
				Username:    username,
				Role:        role,
				AuthSource:  "local",
				Permissions: perms,
			}, true, nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return nil, false, fmt.Errorf("auth: query local_users: %w", err)
		}
	}

	// 2. Check configured / environment LOCAL_ADMIN_USERNAME + LOCAL_ADMIN_PASSWORD.
	if s.localAdminUser != "" && s.localAdminPass != "" && username == s.localAdminUser {
		if !verifyConfiguredPassword(s.localAdminPass, password) {
			return nil, true, ErrInvalidCredentials
		}
		return &Principal{
			UserID:     localAdminUserID,
			Username:   s.localAdminUser,
			Role:       "admin",
			AuthSource: "local",
		}, true, nil
	}

	return nil, false, ErrInvalidCredentials
}

func isMediaServerAuthType(authType string) bool {
	switch strings.ToLower(strings.TrimSpace(authType)) {
	case "emby", "fbz", "jellyfin", "media_server":
		return true
	default:
		return false
	}
}

// serverType returns the closed-whitelist normalized media server type ("fbz", "jellyfin", or "emby").
func (s *Service) serverType() string {
	if s == nil || s.cfg.ServerTypeProvider == nil {
		return "emby"
	}
	switch strings.ToLower(strings.TrimSpace(s.cfg.ServerTypeProvider())) {
	case "fbz", "fzb":
		return "fbz"
	case "jellyfin":
		return "jellyfin"
	default:
		return "emby"
	}
}

// serverLabel returns the closed-whitelist display label ("FBZ", "Jellyfin", or "Emby").
func (s *Service) serverLabel() string {
	switch s.serverType() {
	case "fbz":
		return "FBZ"
	case "jellyfin":
		return "Jellyfin"
	default:
		return "Emby"
	}
}

type embyEphemeralCleaner interface {
	CleanupEphemeralSession(ctx context.Context, userID, accessToken string) error
}

type embySessionLogouter interface {
	LogoutSession(ctx context.Context, accessToken string) error
}

func (s *Service) cleanupEmbyEphemeralSession(ctx context.Context, userID, accessToken string) {
	tok := strings.TrimSpace(accessToken)
	if s == nil || s.emby == nil || tok == "" {
		return
	}
	baseCtx := context.Background()
	if ctx != nil {
		baseCtx = context.WithoutCancel(ctx)
	}
	cleanupCtx, cancel := context.WithTimeout(baseCtx, 3*time.Second)
	defer cancel()

	if cleaner, ok := s.emby.(embyEphemeralCleaner); ok {
		_ = cleaner.CleanupEphemeralSession(cleanupCtx, strings.TrimSpace(userID), tok)
		return
	}
	if logouter, ok := s.emby.(embySessionLogouter); ok {
		_ = logouter.LogoutSession(cleanupCtx, tok)
	}
}

func (s *Service) authenticateEmby(ctx context.Context, username, password string) (*Principal, error) {
	p, tok, err := s.authenticateEmbyWithToken(ctx, username, password)
	if tok != "" {
		uid := ""
		if p != nil {
			uid = p.UserID
		}
		s.cleanupEmbyEphemeralSession(ctx, uid, tok)
	}
	if err != nil {
		return nil, err
	}
	if p == nil || !p.IsAdmin() {
		return nil, ErrAdminRequired
	}
	return p, nil
}

func (s *Service) authenticateEmbyWithToken(ctx context.Context, username, password string) (*Principal, string, error) {
	if s.emby == nil {
		return nil, "", ErrEmbyUnavailable
	}
	res, err := s.emby.AuthenticateByName(ctx, username, password)
	if err != nil {
		if errors.Is(err, emby.ErrClientBlocked) {
			return nil, "", ErrEmbyClientBlocked
		}
		if errors.Is(err, emby.ErrNotConfigured) {
			return nil, "", ErrEmbyUnavailable
		}
		return nil, "", ErrInvalidCredentials
	}
	if res == nil || res.User.ID == "" {
		if res != nil && strings.TrimSpace(res.AccessToken) != "" {
			s.cleanupEmbyEphemeralSession(ctx, res.User.ID, res.AccessToken)
		}
		return nil, "", ErrInvalidCredentials
	}
	if res.User.Policy.IsDisabled {
		s.cleanupEmbyEphemeralSession(ctx, res.User.ID, res.AccessToken)
		return nil, "", ErrUserDisabled
	}
	role := "user"
	if res.User.Policy.IsAdministrator {
		role = "admin"
	}
	name := strings.TrimSpace(res.User.Name)
	if name == "" {
		name = username
	}
	return &Principal{
		UserID:     res.User.ID,
		Username:   name,
		Role:       role,
		AuthSource: "emby",
	}, strings.TrimSpace(res.AccessToken), nil
}

func (s *Service) getTOTPRecord(ctx context.Context, userID string) (secret string, enabled bool, err error) {
	if s.reader == nil || userID == "" {
		return "", false, nil
	}
	var enabledInt int
	err = s.reader.QueryRowContext(
		ctx,
		`SELECT secret, enabled FROM auth_totp_secrets WHERE user_id = ? LIMIT 1`,
		userID,
	).Scan(&secret, &enabledInt)
	if err == nil {
		return secret, enabledInt != 0, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", false, fmt.Errorf("auth: query auth_totp_secrets: %w", err)
	}

	// Fallback to local_users columns for legacy compatibility.
	if localID, ok := parseLocalUserID(userID); ok {
		err = s.reader.QueryRowContext(
			ctx,
			`SELECT COALESCE(totp_secret, ''), COALESCE(totp_enabled, 0) FROM local_users WHERE id = ? LIMIT 1`,
			localID,
		).Scan(&secret, &enabledInt)
		if err == nil {
			return secret, enabledInt != 0, nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return "", false, fmt.Errorf("auth: query local_users totp: %w", err)
		}
	}
	return "", false, nil
}

func (s *Service) principalForUserID(ctx context.Context, userID string) *Principal {
	if userID == localAdminUserID {
		return &Principal{
			UserID:   localAdminUserID,
			Username: s.localAdminUser,
			Role:     "admin",
		}
	}
	if localID, ok := parseLocalUserID(userID); ok && s.reader != nil {
		var username, role string
		if err := s.reader.QueryRowContext(ctx, `SELECT username, COALESCE(role, 'admin') FROM local_users WHERE id = ?`, localID).Scan(&username, &role); err == nil {
			return &Principal{
				UserID:   userID,
				Username: username,
				Role:     role,
			}
		}
	}
	return &Principal{
		UserID:   userID,
		Username: userID,
		Role:     "user",
	}
}

func (s *Service) now() time.Time {
	if s.nowFn != nil {
		return s.nowFn()
	}
	return time.Now()
}

func verifyConfiguredPassword(stored, candidate string) bool {
	if stored == "" || candidate == "" {
		return false
	}
	if strings.HasPrefix(stored, "$2a$") || strings.HasPrefix(stored, "$2b$") || strings.HasPrefix(stored, "$2y$") || strings.HasPrefix(stored, "$argon2id$") {
		return VerifyPassword(stored, candidate)
	}
	// Constant-time SHA-256 comparison for plaintext env passwords to avoid length/timing leaks.
	h1 := sha256.Sum256([]byte(stored))
	h2 := sha256.Sum256([]byte(candidate))
	return subtle.ConstantTimeCompare(h1[:], h2[:]) == 1
}

func parseLocalUserID(uid string) (int64, bool) {
	if !strings.HasPrefix(uid, "local:") {
		return 0, false
	}
	id, err := strconv.ParseInt(strings.TrimPrefix(uid, "local:"), 10, 64)
	if err != nil || id <= 0 {
		return 0, false
	}
	return id, true
}
