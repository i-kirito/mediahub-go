package automation

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Int64String marshals 64-bit signed integers as JSON strings so JavaScript Number
// (IEEE-754 53-bit precision) never corrupts Telegram peer IDs or access hashes,
// while accepting both JSON strings and JSON integer numbers on unmarshal.
type Int64String int64

func (v Int64String) MarshalJSON() ([]byte, error) {
	return []byte(strconv.Quote(strconv.FormatInt(int64(v), 10))), nil
}

func (v *Int64String) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		*v = 0
		return nil
	}
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return fmt.Errorf("%w: invalid int64 string", ErrInvalidArgument)
		}
		s = strings.TrimSpace(s)
		if s == "" {
			*v = 0
			return nil
		}
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			return fmt.Errorf("%w: invalid int64 string %q", ErrInvalidArgument, s)
		}
		*v = Int64String(n)
		return nil
	}
	n, err := strconv.ParseInt(string(trimmed), 10, 64)
	if err != nil {
		return fmt.Errorf("%w: invalid int64 number", ErrInvalidArgument)
	}
	*v = Int64String(n)
	return nil
}

const (
	DomainName = "automation"

	DefaultLeaseName = "telegram_account_operation"
	DefaultLeaseTTL  = 15 * time.Minute

	DailyGrace        = 10 * time.Minute
	MaxTasksPerTick   = 10
	TaskSendGap       = 2 * time.Second
	IntervalSafety    = 20 * time.Second
	MaxTaskNameRunes  = 80
	MaxMessageRunes   = 4096
	MaxKeywordRunes   = 200
	KeywordQueueLimit = 100
	KeywordLeaseWait  = 2 * time.Second
	KeywordLeasePoll  = 50 * time.Millisecond
	KeywordRegexLimit = 50 * time.Millisecond

	DefaultWeComCron = "*/10 * * * *"
	DefaultWeComMode = "rotate"

	IPSourceTimeout    = 6 * time.Second
	IPTotalTimeout     = 18 * time.Second
	IPMaxBodyBytes     = 4 << 10 // 4 KiB
	CookieCloudTimeout = 10 * time.Second
	CookieCloudMaxBody = 8 << 20 // 8 MiB
	WebhookTimeout     = 10 * time.Second
)

var (
	ErrInvalidArgument       = errors.New("automation: invalid argument")
	ErrNotFound              = errors.New("automation: not found")
	ErrSSRFBlocked           = errors.New("automation: ssrf blocked")
	ErrEncryptionKeyRequired = errors.New("automation: encryption key required")
	ErrLeaseBusy             = errors.New("automation: telegram account lease is busy")
	ErrNotConfigured         = errors.New("automation: telegram mtproto client is not configured")
	ErrFloodWait             = errors.New("automation: telegram flood wait")
	ErrSessionInvalid        = errors.New("automation: telegram session invalid")
	ErrPermissionDenied      = errors.New("automation: telegram chat write permission denied")
	ErrConsensusFailed       = errors.New("automation: public ipv4 consensus failed")
	ErrCookieCloudDecrypt    = errors.New("automation: cookiecloud decrypt failed")
)

// FloodWaitError wraps ErrFloodWait with the server-requested wait duration.
type FloodWaitError struct {
	Wait time.Duration
	Msg  string
}

func (e *FloodWaitError) Error() string {
	if e == nil {
		return ErrFloodWait.Error()
	}
	if e.Wait > 0 {
		return fmt.Sprintf("%s (%ds)", ErrFloodWait.Error(), int(e.Wait.Seconds()))
	}
	if e.Msg != "" {
		return fmt.Sprintf("%s: %s", ErrFloodWait.Error(), e.Msg)
	}
	return ErrFloodWait.Error()
}

func (e *FloodWaitError) Unwrap() error {
	return ErrFloodWait
}

// TelegramAutomationConfig is the persisted singleton configuration for TG tasks & keywords.
type TelegramAutomationConfig struct {
	TasksEnabled        bool
	TasksStopState      string
	TasksStopMessage    string
	KeywordsEnabled     bool
	KeywordsStopState   string
	KeywordsStopMessage string
	APIID               string
	APIHash             string
	SessionString       string
	ProxyURL            string
	UpdatedAt           string

	rawAPIIDEnc         string
	rawAPIHashEnc       string
	rawSessionStringEnc string
	rawProxyURLEnc      string
	apiIDDecErr         bool
	apiHashDecErr       bool
	sessionDecErr       bool
	proxyURLDecErr      bool
}

// TelegramConfigView is the redacted API representation of TelegramAutomationConfig.
type TelegramConfigView struct {
	TasksEnabled        bool   `json:"tasks_enabled"`
	TasksStopState      string `json:"tasks_stop_state"`
	TasksStopMessage    string `json:"tasks_stop_message"`
	KeywordsEnabled     bool   `json:"keywords_enabled"`
	KeywordsStopState   string `json:"keywords_stop_state"`
	KeywordsStopMessage string `json:"keywords_stop_message"`
	HasAPIID            bool   `json:"has_api_id"`
	APIIDMasked         string `json:"api_id_masked"`
	HasAPIHash          bool   `json:"has_api_hash"`
	APIHashMasked       string `json:"api_hash_masked"`
	HasSessionString    bool   `json:"has_session_string"`
	SessionStringMasked string `json:"session_string_masked"`
	HasProxyURL         bool   `json:"has_proxy_url"`
	ProxyURLMasked      string `json:"proxy_url_masked"`
	UpdatedAt           string `json:"updated_at"`
}

// TelegramConfigUpdateRequest updates TG automation toggles, stop state reset, and encrypted credentials.
type TelegramConfigUpdateRequest struct {
	TasksEnabled       *bool  `json:"tasks_enabled,omitempty"`
	KeywordsEnabled    *bool  `json:"keywords_enabled,omitempty"`
	ClearTasksStop     bool   `json:"clear_tasks_stop,omitempty"`
	ClearKeywordsStop  bool   `json:"clear_keywords_stop,omitempty"`
	APIID              string `json:"api_id,omitempty"`
	ClearAPIID         bool   `json:"clear_api_id,omitempty"`
	APIHash            string `json:"api_hash,omitempty"`
	ClearAPIHash       bool   `json:"clear_api_hash,omitempty"`
	SessionString      string `json:"session_string,omitempty"`
	ClearSessionString bool   `json:"clear_session_string,omitempty"`
	ProxyURL           string `json:"proxy_url,omitempty"`
	ClearProxyURL      bool   `json:"clear_proxy_url,omitempty"`
}

// ScheduledTask represents one Telegram scheduled bot/group/channel message task.
type ScheduledTask struct {
	ID               int64       `json:"id"`
	Name             string      `json:"name"`
	TargetPeerID     Int64String `json:"target_peer_id"`
	TargetAccessHash Int64String `json:"target_access_hash"`
	TargetUsername   string      `json:"target_username"`
	TargetName       string      `json:"target_name"`
	TargetType       string      `json:"target_type"`
	Message          string      `json:"message"`
	ScheduleType     string      `json:"schedule_type"`
	DailyTime        string      `json:"daily_time"`
	IntervalValue    int         `json:"interval_value"`
	IntervalUnit     string      `json:"interval_unit"`
	NextRunAt        string      `json:"next_run_at"`
	LastDailyDate    string      `json:"last_daily_date"`
	Enabled          bool        `json:"enabled"`
	LastStatus       string      `json:"last_status"`
	LastMessage      string      `json:"last_message"`
	LastRunAt        string      `json:"last_run_at"`
	CreatedAt        string      `json:"created_at"`
	UpdatedAt        string      `json:"updated_at"`
}

// ScheduledTaskHistory records a scheduled or manual task execution.
type ScheduledTaskHistory struct {
	ID             int64  `json:"id"`
	TaskID         int64  `json:"task_id"`
	TaskName       string `json:"task_name"`
	TargetName     string `json:"target_name"`
	TargetUsername string `json:"target_username"`
	TriggerMode    string `json:"trigger_mode"`
	Status         string `json:"status"`
	Message        string `json:"message"`
	CreatedAt      string `json:"created_at"`
}

// KeywordRule represents a Telegram keyword or numeric threshold auto-reply rule.
type KeywordRule struct {
	ID                int64       `json:"id"`
	Name              string      `json:"name"`
	TargetPeerID      Int64String `json:"target_peer_id"`
	TargetAccessHash  Int64String `json:"target_access_hash"`
	TargetUsername    string      `json:"target_username"`
	TargetName        string      `json:"target_name"`
	TargetType        string      `json:"target_type"`
	Keyword           string      `json:"keyword"`
	MatchType         string      `json:"match_type"`
	ResponseText      string      `json:"response_text"`
	CooldownSeconds   int         `json:"cooldown_seconds"`
	NumericThreshold  int64       `json:"numeric_threshold"`
	NumericRepeat     bool        `json:"numeric_repeat"`
	ThresholdArmed    bool        `json:"threshold_armed"`
	LastObservedValue *int64      `json:"last_observed_value"`
	Priority          int         `json:"priority"`
	Enabled           bool        `json:"enabled"`
	LastStatus        string      `json:"last_status"`
	LastMessage       string      `json:"last_message"`
	LastTriggeredAt   string      `json:"last_triggered_at"`
	LastRunAt         string      `json:"last_run_at"`
	CreatedAt         string      `json:"created_at"`
	UpdatedAt         string      `json:"updated_at"`
}

// KeywordHistory records a matched/skipped/sent keyword trigger event.
type KeywordHistory struct {
	ID              int64       `json:"id"`
	RuleID          int64       `json:"rule_id"`
	RuleName        string      `json:"rule_name"`
	TargetPeerID    Int64String `json:"target_peer_id"`
	TargetName      string      `json:"target_name"`
	TargetUsername  string      `json:"target_username"`
	SourceMessageID int64       `json:"source_message_id"`
	MatchType       string      `json:"match_type"`
	Keyword         string      `json:"keyword"`
	MatchedValue    string      `json:"matched_value"`
	Status          string      `json:"status"`
	Message         string      `json:"message"`
	ReceivedAt      string      `json:"received_at"`
	StartedAt       string      `json:"started_at"`
	CompletedAt     string      `json:"completed_at"`
}

// WeComIPConfig is the persisted singleton configuration for pure-Go WeCom IP detection.
type WeComIPConfig struct {
	Enabled             bool
	CronExpr            string
	Mode                string
	LastDetectedIP      string
	PreviousIP          string
	PlannedIPs          []string
	CookieCloudURL      string
	CookieCloudUUID     string
	CookieCloudPassword string
	WebhookURL          string
	AlertOnChange       bool
	LastCheckedAt       string
	LastStatus          string
	LastError           string
	UpdatedAt           string

	rawCookieCloudUUIDEnc     string
	rawCookieCloudPasswordEnc string
	rawWebhookURLEnc          string
	cookieCloudUUIDDecErr     bool
	cookieCloudPasswordDecErr bool
	webhookURLDecErr          bool
}

// WeComIPConfigView is the redacted API representation of WeComIPConfig.
type WeComIPConfigView struct {
	Enabled                   bool     `json:"enabled"`
	CronExpr                  string   `json:"cron_expr"`
	Mode                      string   `json:"mode"`
	LastDetectedIP            string   `json:"last_detected_ip"`
	PreviousIP                string   `json:"previous_ip"`
	PlannedIPs                []string `json:"planned_ips"`
	CookieCloudURL            string   `json:"cookiecloud_url"`
	HasCookieCloudUUID        bool     `json:"has_cookiecloud_uuid"`
	CookieCloudUUIDMasked     string   `json:"cookiecloud_uuid_masked"`
	HasCookieCloudPassword    bool     `json:"has_cookiecloud_password"`
	CookieCloudPasswordMasked string   `json:"cookiecloud_password_masked"`
	HasWebhookURL             bool     `json:"has_webhook_url"`
	WebhookURLMasked          string   `json:"webhook_url_masked"`
	AlertOnChange             bool     `json:"alert_on_change"`
	LastCheckedAt             string   `json:"last_checked_at"`
	LastStatus                string   `json:"last_status"`
	LastError                 string   `json:"last_error"`
	UpdatedAt                 string   `json:"updated_at"`
}

// WeComIPConfigUpdateRequest updates WeCom IP detector settings.
type WeComIPConfigUpdateRequest struct {
	Enabled                  *bool    `json:"enabled,omitempty"`
	CronExpr                 *string  `json:"cron_expr,omitempty"`
	Mode                     *string  `json:"mode,omitempty"`
	ConfirmOverwrite         bool     `json:"confirm_overwrite,omitempty"`
	PlannedIPs               []string `json:"planned_ips,omitempty"`
	HasPlannedIPs            bool     `json:"-"`
	CookieCloudURL           *string  `json:"cookiecloud_url,omitempty"`
	CookieCloudUUID          string   `json:"cookiecloud_uuid,omitempty"`
	ClearCookieCloudUUID     bool     `json:"clear_cookiecloud_uuid,omitempty"`
	CookieCloudPassword      string   `json:"cookiecloud_password,omitempty"`
	ClearCookieCloudPassword bool     `json:"clear_cookiecloud_password,omitempty"`
	WebhookURL               string   `json:"webhook_url,omitempty"`
	ClearWebhookURL          bool     `json:"clear_webhook_url,omitempty"`
	AlertOnChange            *bool    `json:"alert_on_change,omitempty"`
}

// IPVoteSource captures one public IPv4 source result.
type IPVoteSource struct {
	Source string `json:"source"`
	IP     string `json:"ip,omitempty"`
	Error  string `json:"error,omitempty"`
}

// IPDetectionResult summarizes a 4-source majority consensus detection run.
type IPDetectionResult struct {
	ConsensusIP string         `json:"consensus_ip"`
	Votes       map[string]int `json:"votes"`
	Sources     []IPVoteSource `json:"sources"`
	Changed     bool           `json:"changed"`
	PreviousIP  string         `json:"previous_ip,omitempty"`
	Mode        string         `json:"mode,omitempty"`
	PlannedIPs  []string       `json:"planned_ips,omitempty"`
	AlertSent   bool           `json:"alert_sent,omitempty"`
	WebhookSent bool           `json:"webhook_sent,omitempty"`
	Message     string         `json:"message"`
}

// WeComIPHistory records one WeCom IP check/detection run.
type WeComIPHistory struct {
	ID         int64          `json:"id"`
	DetectedIP string         `json:"detected_ip"`
	PreviousIP string         `json:"previous_ip"`
	Mode       string         `json:"mode"`
	PlannedIPs []string       `json:"planned_ips"`
	Status     string         `json:"status"`
	Votes      map[string]int `json:"votes"`
	Message    string         `json:"message"`
	CreatedAt  string         `json:"created_at"`
}

// CookieCloudSummary returns ONLY redacted metadata (never plaintext cookies).
type CookieCloudSummary struct {
	OK             bool   `json:"ok"`
	Domain         string `json:"domain"`
	CookieCount    int    `json:"cookie_count"`
	EarliestExpiry string `json:"earliest_expiry,omitempty"`
	LatestExpiry   string `json:"latest_expiry,omitempty"`
	Message        string `json:"message"`
}
