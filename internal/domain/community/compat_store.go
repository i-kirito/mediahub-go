package community

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// compatState holds thread-safe in-memory fallbacks and schema state for Phase 2C compatibility APIs
// when SQLite is not attached (e.g., lightweight unit tests).
type compatState struct {
	schemaMu    sync.Mutex
	schemaReady bool

	mu                 sync.RWMutex
	kv                 map[string]string
	approvals          map[int64]*AIApproval
	approvalNextID     int64
	autoJobs           map[int64]*AutoRequestJob
	autoJobNextID      int64
	events             []RequestEvent // in-memory media_request_events (SQL builds its own table)
	eventNextID        int64
	conversations      map[string]*MessageConversation
	convNextID         int64
	convMessages       map[string][]ConversationMessage
	convMsgNextID      int64
	mutes              map[string]*UserMute
	notifyBlocks       map[string]string // user_id -> created_at
	announcementReads  map[string]string // annID|userID -> read_at
	lotteryTickets     []LotteryTicket
	lotteryTicketNext  int64
	lotteryResults     map[string]*LotteryDrawResult // draw_date -> result
	scratchCards       []int64
	pkInvitations      []int64
	tgBindings         map[string]*TGBinding
	tgBlacklist        map[string]*TGBlacklistEntry
	regLogs            []RegLogEntry
	regLogNextID       int64
	pointConfigs       map[string]string
	invitations        map[string]*InviteRecord
	userAvatars        map[string]userAvatarBlob
	userPasswordHashes map[string]string
	userExpiries       map[string]string
	userSeries         map[string][]UserSeriesItem
}

type userAvatarBlob struct {
	ContentType string
	Data        []byte
	UpdatedAt   string
}

type AIApproval struct {
	ID              int64          `json:"id"`
	Source          string         `json:"source"`
	EventID         int64          `json:"event_id"`
	TMDBID          int64          `json:"tmdb_id"`
	Season          int            `json:"season"`
	MediaType       string         `json:"media_type"`
	Title           string         `json:"title"`
	Status          string         `json:"status"`
	Submission      map[string]any `json:"submission"`
	ActorID         string         `json:"actor_id,omitempty"`
	ActorName       string         `json:"actor_name,omitempty"`
	Message         string         `json:"message,omitempty"`
	TransferStarted bool           `json:"transfer_started"`
	CreatedAt       string         `json:"created_at"`
	UpdatedAt       string         `json:"updated_at"`
}

type AutoRequestJob struct {
	ID            int64          `json:"id"`
	DedupeKey     string         `json:"dedupe_key"`
	TMDBID        int64          `json:"tmdb_id"`
	Season        int            `json:"season"`
	MediaType     string         `json:"media_type"`
	Title         string         `json:"title"`
	Year          string         `json:"year,omitempty"`
	RequestType   string         `json:"request_type"`
	Episodes      string         `json:"episodes,omitempty"`
	Provider      string         `json:"provider,omitempty"`
	Status        string         `json:"status"`
	SelectedSlug  string         `json:"selected_slug,omitempty"`
	SelectedTitle string         `json:"selected_title,omitempty"`
	SelectedScore int            `json:"selected_score,omitempty"`
	Attempts      int            `json:"attempts"`
	Details       map[string]any `json:"details,omitempty"`
	ErrorMessage  string         `json:"error_message,omitempty"`
	CreatedAt     string         `json:"created_at"`
	UpdatedAt     string         `json:"updated_at"`
}

type MessageConversation struct {
	ID          int64  `json:"id"`
	UserID      string `json:"user_id"`
	Username    string `json:"username"`
	UserRemark  string `json:"user_remark,omitempty"`
	UserAvatar  string `json:"user_avatar,omitempty"`
	LastMessage string `json:"last_message"`
	LastTime    string `json:"last_time"`
	UnreadAdmin int    `json:"unread_admin"`
	UnreadUser  int    `json:"unread_user"`
	CreatedAt   string `json:"created_at"`
}

type ConversationMessage struct {
	ID             int64  `json:"id"`
	ConversationID int64  `json:"conversation_id"`
	UserID         string `json:"user_id,omitempty"`
	SenderType     string `json:"sender_type"` // "admin" | "user" | "system"
	SenderID       string `json:"sender_id,omitempty"`
	SenderName     string `json:"sender_name,omitempty"`
	Content        string `json:"content"`
	CreatedAt      string `json:"created_at"`
}

type UserMute struct {
	ID          int64  `json:"id"`
	UserID      string `json:"user_id"`
	Username    string `json:"username"`
	IsMuted     bool   `json:"is_muted"`
	MutedUntil  string `json:"muted_until,omitempty"`
	MutedReason string `json:"muted_reason,omitempty"`
	MutedBy     string `json:"muted_by,omitempty"`
	MutedByName string `json:"muted_by_name,omitempty"`
	MutedAt     string `json:"muted_at"`
	CreatedAt   string `json:"created_at"`
}

type LotteryTicket struct {
	ID        int64  `json:"id"`
	UserID    string `json:"user_id"`
	Username  string `json:"username"`
	Numbers   string `json:"numbers"`
	Cost      int    `json:"cost"`
	DrawDate  string `json:"draw_date"`
	CreatedAt string `json:"created_at"`
}

type LotteryDrawResult struct {
	ID             int64  `json:"id"`
	DrawDate       string `json:"draw_date"`
	WinningNumbers string `json:"winning_numbers"`
	TotalPool      int    `json:"total_pool"`
	WinnerCount    int    `json:"winner_count"`
	CreatedAt      string `json:"created_at"`
}

type TGBinding struct {
	TGUserID      string `json:"tg_user_id"`
	EmbyUserID    string `json:"emby_user_id"`
	EmbyUsername  string `json:"emby_username"`
	TGUsername    string `json:"tg_username"`
	TGDisplayName string `json:"tg_display_name"`
	NotifyEnabled bool   `json:"notify_enabled"`
	BoundAt       string `json:"bound_at"`
}

type TGBlacklistEntry struct {
	TGUserID  string `json:"tg_user_id"`
	Reason    string `json:"reason"`
	CreatedAt string `json:"created_at"`
}

type RegLogEntry struct {
	ID           int64  `json:"id"`
	TGUserID     string `json:"tg_user_id"`
	EmbyUsername string `json:"emby_username"`
	EmbyUserID   string `json:"emby_user_id"`
	RegType      string `json:"reg_type"`
	CreatedAt    string `json:"created_at"`
}

type InviteRecord struct {
	Code      string `json:"code"`
	Days      int    `json:"days"`
	UsedCount int    `json:"used_count"`
	MaxUses   int    `json:"max_uses"`
	Status    int    `json:"status"`
	Type      string `json:"type"`
	UsedBy    string `json:"used_by,omitempty"`
	UsedAt    string `json:"used_at,omitempty"`
	CreatedAt string `json:"created_at"`
}

type UserSeriesItem struct {
	SeriesID      string `json:"series_id"`
	TMDBID        int64  `json:"tmdb_id"`
	SeriesName    string `json:"series_name"`
	Title         string `json:"title"`
	PosterPath    string `json:"poster_path,omitempty"`
	Season        int    `json:"season"`
	Episodes      string `json:"episodes,omitempty"`
	Status        int    `json:"status"`
	StatusLabel   string `json:"status_label"`
	HasUpdate     bool   `json:"has_update"`
	LatestEpisode string `json:"latest_episode,omitempty"`
	UpdatedAt     string `json:"updated_at"`
}

func newCompatState() *compatState {
	return &compatState{
		kv:                 make(map[string]string),
		approvals:          make(map[int64]*AIApproval),
		autoJobs:           make(map[int64]*AutoRequestJob),
		conversations:      make(map[string]*MessageConversation),
		convMessages:       make(map[string][]ConversationMessage),
		mutes:              make(map[string]*UserMute),
		notifyBlocks:       make(map[string]string),
		announcementReads:  make(map[string]string),
		lotteryResults:     make(map[string]*LotteryDrawResult),
		tgBindings:         make(map[string]*TGBinding),
		tgBlacklist:        make(map[string]*TGBlacklistEntry),
		pointConfigs:       defaultPointConfigs(),
		invitations:        make(map[string]*InviteRecord),
		userAvatars:        make(map[string]userAvatarBlob),
		userPasswordHashes: make(map[string]string),
		userExpiries:       make(map[string]string),
		userSeries:         make(map[string][]UserSeriesItem),
	}
}

func defaultPointConfigs() map[string]string {
	return map[string]string{
		"enable_points":        "1",
		"enable_checkin":       "1",
		"checkin_min":          "10",
		"checkin_max":          "30",
		"checkin_reward":       "10",
		"checkin_streak_bonus": "5",
		"enable_req_cost":      "0",
		"req_cost":             "50",
		"req_cost_mode":        "per_request",
		"enable_lottery":       "1",
		"lottery_ticket_cost":  "10",
		"lottery_draw_time":    "20:00",
		"enable_pk":            "1",
		"enable_scratch":       "1",
		"enable_store":         "1",
	}
}

func (s *Service) compatState() *compatState {
	if s.compat == nil {
		s.compat = newCompatState()
	}
	return s.compat
}

func (s *Service) ensureCompatSchema(ctx context.Context) error {
	if s == nil || s.store == nil || !s.store.hasSQL() {
		return nil
	}
	if err := s.store.ensureSchemaIfNeeded(ctx); err != nil {
		return err
	}
	cs := s.compatState()
	cs.schemaMu.Lock()
	defer cs.schemaMu.Unlock()
	if cs.schemaReady {
		return nil
	}

	ddls := []string{
		`CREATE TABLE IF NOT EXISTS watch_samples (
			user_id TEXT NOT NULL,
			username TEXT NOT NULL DEFAULT '',
			day TEXT NOT NULL,
			seconds INTEGER NOT NULL DEFAULT 0,
			updated_at TEXT NOT NULL DEFAULT '',
			PRIMARY KEY (user_id, day)
		)`,
		`CREATE TABLE IF NOT EXISTS community_kv_config (
			key TEXT PRIMARY KEY,
			value TEXT NOT NULL DEFAULT '{}',
			updated_at TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE TABLE IF NOT EXISTS request_quick_approvals (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			source TEXT UNIQUE NOT NULL,
			event_id INTEGER NOT NULL DEFAULT 0,
			tmdb_id INTEGER NOT NULL DEFAULT 0,
			season INTEGER NOT NULL DEFAULT 0,
			status TEXT NOT NULL DEFAULT 'queued',
			submission TEXT NOT NULL DEFAULT '{}',
			actor_id TEXT NOT NULL DEFAULT '',
			actor_name TEXT NOT NULL DEFAULT '',
			message TEXT NOT NULL DEFAULT '',
			transfer_started INTEGER NOT NULL DEFAULT 0,
			created_at TEXT NOT NULL DEFAULT '',
			updated_at TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE TABLE IF NOT EXISTS request_auto_settings (
			id INTEGER PRIMARY KEY CHECK(id = 1),
			enabled INTEGER NOT NULL DEFAULT 0,
			config TEXT NOT NULL DEFAULT '{}',
			updated_at TEXT NOT NULL DEFAULT ''
		)`,
		// media_request_events 工单生命周期事件表（legacy request_event_service 同构）。
		`CREATE TABLE IF NOT EXISTS media_request_events (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			tmdb_id INTEGER NOT NULL,
			season INTEGER DEFAULT 0,
			event_type TEXT NOT NULL,
			from_status INTEGER,
			to_status INTEGER,
			source TEXT DEFAULT 'system',
			actor_id TEXT DEFAULT '',
			actor_name TEXT DEFAULT '',
			message TEXT DEFAULT '',
			details TEXT DEFAULT '{}',
			created_at DATETIME DEFAULT CURRENT_TIMESTAMP
		)`,
		`CREATE INDEX IF NOT EXISTS idx_media_request_events_target ON media_request_events(tmdb_id, season, id DESC)`,
		`CREATE TABLE IF NOT EXISTS request_auto_jobs (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			dedupe_key TEXT NOT NULL DEFAULT '',
			tmdb_id INTEGER NOT NULL DEFAULT 0,
			season INTEGER NOT NULL DEFAULT 0,
			media_type TEXT NOT NULL DEFAULT 'movie',
			title TEXT NOT NULL DEFAULT '',
			year TEXT NOT NULL DEFAULT '',
			request_type TEXT NOT NULL DEFAULT 'new',
			episodes TEXT NOT NULL DEFAULT '',
			provider TEXT NOT NULL DEFAULT '',
			status TEXT NOT NULL DEFAULT 'queued',
			selected_slug TEXT NOT NULL DEFAULT '',
			selected_title TEXT NOT NULL DEFAULT '',
			selected_score INTEGER NOT NULL DEFAULT 0,
			attempts INTEGER NOT NULL DEFAULT 0,
			available_at REAL NOT NULL DEFAULT 0,
			started_at REAL NOT NULL DEFAULT 0,
			finished_at REAL NOT NULL DEFAULT 0,
			lease_until REAL NOT NULL DEFAULT 0,
			details TEXT NOT NULL DEFAULT '{}',
			error_message TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL DEFAULT '',
			updated_at TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE TABLE IF NOT EXISTS announcement_reads (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			announcement_id INTEGER NOT NULL,
			user_id TEXT NOT NULL,
			read_at TEXT NOT NULL DEFAULT '',
			UNIQUE(announcement_id, user_id)
		)`,
		`CREATE TABLE IF NOT EXISTS msg_conversations (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			user_id TEXT NOT NULL UNIQUE,
			username TEXT NOT NULL DEFAULT '',
			user_avatar TEXT NOT NULL DEFAULT '',
			last_message TEXT NOT NULL DEFAULT '',
			last_time TEXT NOT NULL DEFAULT '',
			unread_admin INTEGER NOT NULL DEFAULT 0,
			unread_user INTEGER NOT NULL DEFAULT 0,
			created_at TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE TABLE IF NOT EXISTS msg_items (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			conversation_id INTEGER NOT NULL,
			sender_type TEXT NOT NULL DEFAULT 'admin',
			sender_id TEXT NOT NULL DEFAULT '',
			sender_name TEXT NOT NULL DEFAULT '',
			content TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE TABLE IF NOT EXISTS user_mutes (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			user_id TEXT NOT NULL UNIQUE,
			username TEXT NOT NULL DEFAULT '',
			is_muted INTEGER NOT NULL DEFAULT 1,
			muted_until TEXT NOT NULL DEFAULT '',
			muted_reason TEXT NOT NULL DEFAULT '',
			muted_by TEXT NOT NULL DEFAULT '',
			muted_by_name TEXT NOT NULL DEFAULT '',
			muted_at TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE TABLE IF NOT EXISTS msg_notify_block (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			user_id TEXT NOT NULL UNIQUE,
			created_at TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE TABLE IF NOT EXISTS point_config (
			key TEXT PRIMARY KEY,
			value TEXT NOT NULL DEFAULT '',
			updated_at TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE TABLE IF NOT EXISTS lottery_tickets (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			user_id TEXT NOT NULL,
			username TEXT NOT NULL DEFAULT '',
			numbers TEXT NOT NULL DEFAULT '',
			cost INTEGER NOT NULL DEFAULT 0,
			draw_date TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE TABLE IF NOT EXISTS lottery_results (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			draw_date TEXT NOT NULL UNIQUE,
			winning_numbers TEXT NOT NULL DEFAULT '',
			total_pool INTEGER NOT NULL DEFAULT 0,
			created_at TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE TABLE IF NOT EXISTS lottery_winners (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			user_id TEXT NOT NULL,
			username TEXT NOT NULL DEFAULT '',
			ticket_id INTEGER NOT NULL DEFAULT 0,
			prize_level INTEGER NOT NULL DEFAULT 0,
			prize_amount INTEGER NOT NULL DEFAULT 0,
			draw_date TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE TABLE IF NOT EXISTS scratch_cards (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			total_slots INTEGER NOT NULL DEFAULT 9,
			filled_slots INTEGER NOT NULL DEFAULT 0,
			price INTEGER NOT NULL DEFAULT 100,
			status TEXT NOT NULL DEFAULT 'active',
			created_by TEXT NOT NULL DEFAULT '',
			chat_id TEXT NOT NULL DEFAULT '',
			message_id INTEGER NOT NULL DEFAULT 0,
			created_at TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE TABLE IF NOT EXISTS scratch_card_slots (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			card_id INTEGER NOT NULL,
			slot_number INTEGER NOT NULL,
			prize_amount INTEGER NOT NULL DEFAULT 0,
			is_scratched INTEGER NOT NULL DEFAULT 0,
			user_id TEXT NOT NULL DEFAULT '',
			username TEXT NOT NULL DEFAULT '',
			scratched_at TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE TABLE IF NOT EXISTS pk_invitations (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			challenger_id TEXT NOT NULL DEFAULT '',
			challenger_name TEXT NOT NULL DEFAULT '',
			target_id TEXT NOT NULL DEFAULT '',
			target_name TEXT NOT NULL DEFAULT '',
			points INTEGER NOT NULL DEFAULT 0,
			status TEXT NOT NULL DEFAULT 'pending',
			created_at TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE TABLE IF NOT EXISTS tg_user_bindings (
			tg_user_id TEXT PRIMARY KEY,
			emby_user_id TEXT NOT NULL DEFAULT '',
			emby_username TEXT NOT NULL DEFAULT '',
			tg_username TEXT NOT NULL DEFAULT '',
			tg_display_name TEXT NOT NULL DEFAULT '',
			init_password TEXT NOT NULL DEFAULT '',
			bound_at TEXT NOT NULL DEFAULT '',
			notify_enabled INTEGER NOT NULL DEFAULT 0
		)`,
		`CREATE TABLE IF NOT EXISTS tg_user_blacklist (
			tg_user_id TEXT PRIMARY KEY,
			reason TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE TABLE IF NOT EXISTS tg_reg_logs (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			tg_user_id TEXT NOT NULL DEFAULT '',
			emby_username TEXT NOT NULL DEFAULT '',
			emby_user_id TEXT NOT NULL DEFAULT '',
			reg_type TEXT NOT NULL DEFAULT 'open',
			created_at TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE TABLE IF NOT EXISTS invitations (
			code TEXT PRIMARY KEY,
			days INTEGER NOT NULL DEFAULT 30,
			used_count INTEGER NOT NULL DEFAULT 0,
			max_uses INTEGER NOT NULL DEFAULT 1,
			created_at TEXT NOT NULL DEFAULT '',
			used_at TEXT NOT NULL DEFAULT '',
			used_by TEXT NOT NULL DEFAULT '',
			status INTEGER NOT NULL DEFAULT 0,
			template_user_id TEXT NOT NULL DEFAULT '',
			type TEXT NOT NULL DEFAULT 'register',
			routes TEXT NOT NULL DEFAULT '',
			route_mode TEXT NOT NULL DEFAULT 'block',
			req_free INTEGER NOT NULL DEFAULT 0,
			req_free_count INTEGER NOT NULL DEFAULT -1
		)`,
		`CREATE TABLE IF NOT EXISTS community_user_avatars (
			user_id TEXT PRIMARY KEY,
			content_type TEXT NOT NULL DEFAULT 'image/png',
			data BLOB NOT NULL,
			updated_at TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE TABLE IF NOT EXISTS tg_bot_users (
			tg_user_id TEXT PRIMARY KEY,
			tg_name TEXT NOT NULL DEFAULT '',
			first_seen TEXT NOT NULL DEFAULT '',
			last_seen TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE TABLE IF NOT EXISTS tg_channel_bindings (
			channel_id TEXT PRIMARY KEY,
			tg_user_id TEXT NOT NULL DEFAULT '',
			channel_title TEXT NOT NULL DEFAULT '',
			bound_at TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE TABLE IF NOT EXISTS tg_rebind_requests (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			tg_user_id TEXT NOT NULL DEFAULT '',
			tg_username TEXT NOT NULL DEFAULT '',
			tg_display_name TEXT NOT NULL DEFAULT '',
			old_emby_user_id TEXT NOT NULL DEFAULT '',
			old_emby_username TEXT NOT NULL DEFAULT '',
			new_emby_user_id TEXT NOT NULL DEFAULT '',
			new_emby_username TEXT NOT NULL DEFAULT '',
			status TEXT NOT NULL DEFAULT 'pending',
			reject_reason TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL DEFAULT '',
			updated_at TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE TABLE IF NOT EXISTS point_logs (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			user_id TEXT NOT NULL DEFAULT '',
			username TEXT NOT NULL DEFAULT '',
			action TEXT NOT NULL DEFAULT '',
			amount INTEGER NOT NULL DEFAULT 0,
			balance INTEGER NOT NULL DEFAULT 0,
			created_at DATETIME DEFAULT CURRENT_TIMESTAMP
		)`,
		`CREATE TABLE IF NOT EXISTS point_checkin_streak (
			user_id TEXT PRIMARY KEY,
			streak_count INTEGER NOT NULL DEFAULT 0,
			last_checkin TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE TABLE IF NOT EXISTS point_rob_logs (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			from_user_id TEXT NOT NULL DEFAULT '',
			from_user_name TEXT NOT NULL DEFAULT '',
			to_user_id TEXT NOT NULL DEFAULT '',
			to_user_name TEXT NOT NULL DEFAULT '',
			amount INTEGER NOT NULL DEFAULT 0,
			success INTEGER NOT NULL DEFAULT 0,
			counter_amount INTEGER NOT NULL DEFAULT 0,
			created_at DATETIME DEFAULT CURRENT_TIMESTAMP
		)`,
		`CREATE TABLE IF NOT EXISTS point_red_packets (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			total_amount INTEGER NOT NULL DEFAULT 0,
			remain_amount INTEGER NOT NULL DEFAULT 0,
			total_count INTEGER NOT NULL DEFAULT 0,
			remain_count INTEGER NOT NULL DEFAULT 0,
			creator_id TEXT NOT NULL DEFAULT '',
			creator_name TEXT NOT NULL DEFAULT '',
			chat_id TEXT NOT NULL DEFAULT '',
			expires_at TEXT NOT NULL DEFAULT '',
			created_at DATETIME DEFAULT CURRENT_TIMESTAMP
		)`,
		`CREATE TABLE IF NOT EXISTS point_red_packet_logs (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			packet_id INTEGER NOT NULL DEFAULT 0,
			user_id TEXT NOT NULL DEFAULT '',
			user_name TEXT NOT NULL DEFAULT '',
			amount INTEGER NOT NULL DEFAULT 0,
			created_at DATETIME DEFAULT CURRENT_TIMESTAMP
		)`,
		`CREATE TABLE IF NOT EXISTS community_user_credentials (
			user_id TEXT PRIMARY KEY,
			username TEXT NOT NULL DEFAULT '',
			password_hash TEXT NOT NULL DEFAULT '',
			expire_date TEXT NOT NULL DEFAULT '',
			updated_at TEXT NOT NULL DEFAULT ''
		)`,
	}

	for _, ddl := range ddls {
		if _, err := s.store.writer.ExecContext(ctx, ddl); err != nil {
			return fmt.Errorf("community ensure compat schema: %w", err)
		}
	}

	cs.schemaReady = true
	return nil
}

// ---------------- Generic KV Persistence ----------------

func (s *Service) getKVJSON(ctx context.Context, key string, dst any) (bool, error) {
	if err := s.ensureCompatSchema(ctx); err != nil {
		return false, err
	}
	if !s.store.hasSQL() {
		cs := s.compatState()
		cs.mu.RLock()
		raw, ok := cs.kv[key]
		cs.mu.RUnlock()
		if !ok || strings.TrimSpace(raw) == "" {
			return false, nil
		}
		if err := json.Unmarshal([]byte(raw), dst); err != nil {
			return false, err
		}
		return true, nil
	}

	var raw string
	err := s.store.reader.QueryRowContext(ctx, `SELECT value FROM community_kv_config WHERE key = ?`, key).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if strings.TrimSpace(raw) == "" {
		return false, nil
	}
	if err := json.Unmarshal([]byte(raw), dst); err != nil {
		return false, err
	}
	return true, nil
}

func (s *Service) setKVJSON(ctx context.Context, key string, val any) error {
	if err := s.ensureCompatSchema(ctx); err != nil {
		return err
	}
	raw, err := json.Marshal(val)
	if err != nil {
		return err
	}
	nowStr := formatSQLiteTime(s.nowFn())
	if !s.store.hasSQL() {
		cs := s.compatState()
		cs.mu.Lock()
		cs.kv[key] = string(raw)
		cs.mu.Unlock()
		return nil
	}
	s.store.writeMu.Lock()
	defer s.store.writeMu.Unlock()
	_, err = s.store.writer.ExecContext(ctx, `
		INSERT INTO community_kv_config (key, value, updated_at)
		VALUES (?, ?, ?)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
		key, string(raw), nowStr)
	return err
}

// ---------------- Shared Compat HTTP & Security Helpers ----------------

func decodeOptionalJSON(r *http.Request, dst any) error {
	if r.Body == nil {
		return nil
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxBodyBytes+1))
	if err != nil {
		return errors.New("failed to read request body")
	}
	if len(raw) > maxBodyBytes {
		return errors.New("request body too large")
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return nil
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		return errors.New("invalid json payload")
	}
	return nil
}

func isMaskedSecretPlaceholder(v string) bool {
	t := strings.TrimSpace(v)
	if t == "" {
		return true
	}
	return strings.Contains(t, "****") || strings.Contains(t, "***") || strings.Contains(t, "••••")
}

func maskSecretValue(v string) string {
	if strings.TrimSpace(v) == "" {
		return ""
	}
	return "****"
}

func hashPasswordSalted(password string) string {
	saltBytes := make([]byte, 16)
	_, _ = rand.Read(saltBytes)
	salt := hex.EncodeToString(saltBytes)
	sum := sha256.Sum256([]byte(salt + ":" + password))
	return "sha256$" + salt + "$" + hex.EncodeToString(sum[:])
}

func verifyPasswordSalted(password, stored string) bool {
	parts := strings.Split(stored, "$")
	if len(parts) != 3 || parts[0] != "sha256" {
		return false
	}
	sum := sha256.Sum256([]byte(parts[1] + ":" + password))
	return hex.EncodeToString(sum[:]) == parts[2]
}

func anyToString(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case bool:
		if x {
			return "1"
		}
		return "0"
	case float64:
		if x == float64(int64(x)) {
			return strconv.FormatInt(int64(x), 10)
		}
		return strconv.FormatFloat(x, 'f', -1, 64)
	case int:
		return strconv.Itoa(x)
	case int64:
		return strconv.FormatInt(x, 10)
	default:
		b, _ := json.Marshal(x)
		return string(b)
	}
}

func anyToInt(v any, fallback int) int {
	switch x := v.(type) {
	case int:
		return x
	case int64:
		return int(x)
	case float64:
		return int(x)
	case string:
		if n, err := strconv.Atoi(strings.TrimSpace(x)); err == nil {
			return n
		}
	}
	return fallback
}

func anyToBool(v any, fallback bool) bool {
	switch x := v.(type) {
	case bool:
		return x
	case float64:
		return x != 0
	case int:
		return x != 0
	case string:
		switch strings.ToLower(strings.TrimSpace(x)) {
		case "1", "true", "yes", "on":
			return true
		case "0", "false", "no", "off":
			return false
		}
	}
	return fallback
}

func normalizeStringSlice(in []string) []string {
	seen := make(map[string]struct{}, len(in))
	out := make([]string, 0, len(in))
	for _, raw := range in {
		v := strings.TrimSpace(raw)
		if v == "" {
			continue
		}
		if _, dup := seen[v]; dup {
			continue
		}
		seen[v] = struct{}{}
		out = append(out, v)
	}
	sort.Strings(out)
	return out
}

func parsePageParams(r *http.Request, defaultSize int) (page, pageSize, offset int) {
	page = parseIntQuery(r, "page", 1)
	if page < 1 {
		page = 1
	}
	pageSize = parseIntQuery(r, "page_size", parseIntQuery(r, "limit", defaultSize))
	if pageSize <= 0 {
		pageSize = defaultSize
	}
	if pageSize > 500 {
		pageSize = 500
	}
	offset = (page - 1) * pageSize
	return page, pageSize, offset
}

func calcTotalPages(total, pageSize int) int {
	if pageSize <= 0 {
		return 1
	}
	p := (total + pageSize - 1) / pageSize
	if p < 1 {
		return 1
	}
	return p
}

func (s *Service) parseSQLiteTimeOrZero(raw string) time.Time {
	t := strings.TrimSpace(raw)
	if t == "" {
		return time.Time{}
	}
	for _, layout := range []string{
		SQLiteTimeLayout,
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02 15:04:05",
		"2006-01-02",
	} {
		if parsed, err := time.Parse(layout, t); err == nil {
			return parsed.UTC()
		}
	}
	return time.Time{}
}

// randomHexToken returns n random bytes hex-encoded (crypto/rand), used for
// durable submission source ids (legacy uuid4().hex).
func randomHexToken(n int) string {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		// crypto/rand never fails on supported platforms; fall back to a
		// timestamp-derived token so callers still get a unique-ish id.
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(buf)
}
