package emby

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"mediahub-go/internal/platform/logx"
)

const (
	// DefaultFBZHDHivePluginID is the default FBZ native HDHive resource source plugin ID.
	DefaultFBZHDHivePluginID = "community.source.hdhive"

	fbzResourceSourceBasePath          = "/api/resource-sources"
	fbzResourceSourceDefaultTimeout    = 20 * time.Second
	fbzResourceSourcePreviewTimeout    = 35 * time.Second
	fbzResourceSourceCheckinAllTimeout = 60 * time.Second
	fbzResourceSourceFulfillTimeout    = 185 * time.Second
	fbzResourceSourceMaxBodyBytes      = 4 << 20
)

var (
	// ErrFBZInsufficientPoints indicates the FBZ resource source rejected a request
	// due to insufficient HDHive points (HTTP 402 or insufficient_points payload).
	ErrFBZInsufficientPoints = errors.New("FBZ 影巢资源源积分不足")

	fbzResourceSourcePluginIDRe = regexp.MustCompile(`^[a-zA-Z0-9._-]{1,64}$`)
	fbzResourceSlotIDRe         = regexp.MustCompile(`^[a-zA-Z0-9._:-]{1,128}$`)
	fbzResourceSubIDRe          = regexp.MustCompile(`^[a-zA-Z0-9._:-]{1,128}$`)
	fbzResourceRefKindRe        = regexp.MustCompile(`^[a-zA-Z0-9._-]{1,64}$`)
	fbzTargetEpisodeCodeRe      = regexp.MustCompile(`(?i)^s(\d+)e(\d+)$`)
	fbzHTTP402Re                = regexp.MustCompile(`(?i)\b(?:http|status)\s*402\b`)
)

// ValidFBZResourceSourcePluginID validates an FBZ resource source plugin ID.
func ValidFBZResourceSourcePluginID(pluginID string) bool {
	return fbzResourceSourcePluginIDRe.MatchString(pluginID)
}

// ValidFBZResourceSlotID validates an FBZ HDHive multi-account slot ID.
func ValidFBZResourceSlotID(slotID string) bool {
	s := strings.TrimSpace(slotID)
	return s != "" && s != "." && s != ".." && !strings.Contains(s, "..") && fbzResourceSlotIDRe.MatchString(s)
}

// ValidFBZResourceSubscriptionID validates an FBZ resource-source subscription ID.
func ValidFBZResourceSubscriptionID(id string) bool {
	return id != "" && id != "." && id != ".." && !strings.Contains(id, "..") && fbzResourceSubIDRe.MatchString(id)
}

// IsFBZResourceSourceNotFound reports whether err represents an HTTP 404/405/501
// from an older FBZ server that does not expose a v0.2.70 resource-source endpoint.
func IsFBZResourceSourceNotFound(err error) bool {
	if err == nil {
		return false
	}
	var rsErr *FBZResourceSourceError
	if errors.As(err, &rsErr) {
		return rsErr.StatusCode == http.StatusNotFound ||
			rsErr.StatusCode == http.StatusMethodNotAllowed ||
			rsErr.StatusCode == http.StatusNotImplemented
	}
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		return apiErr.StatusCode == http.StatusNotFound ||
			apiErr.StatusCode == http.StatusMethodNotAllowed ||
			apiErr.StatusCode == http.StatusNotImplemented
	}
	return false
}

func resolveFBZResourceSourcePluginID(pluginID string) (string, error) {
	trimmed := strings.TrimSpace(pluginID)
	if trimmed == "" {
		return DefaultFBZHDHivePluginID, nil
	}
	if !ValidFBZResourceSourcePluginID(trimmed) {
		return "", fmt.Errorf("%w: FBZ 资源源插件 ID 格式无效", ErrInvalidArgument)
	}
	return trimmed, nil
}

// FBZResourceSourceError preserves status and insufficient-points classification
// while keeping all messages redacted of secrets.
type FBZResourceSourceError struct {
	StatusCode         int
	Message            string
	InsufficientPoints bool
}

func (e *FBZResourceSourceError) Error() string {
	if e == nil {
		return ""
	}
	if e.Message != "" {
		return e.Message
	}
	if e.StatusCode > 0 {
		return fmt.Sprintf("FBZ 资源源请求失败（HTTP %d）", e.StatusCode)
	}
	return "FBZ 资源源请求失败"
}

func (e *FBZResourceSourceError) Unwrap() error {
	if e != nil && e.InsufficientPoints {
		return ErrFBZInsufficientPoints
	}
	return nil
}

// IsFBZInsufficientPointsError reports whether err represents an FBZ resource
// source insufficient-points failure.
func IsFBZInsufficientPointsError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, ErrFBZInsufficientPoints) {
		return true
	}
	var rsErr *FBZResourceSourceError
	if errors.As(err, &rsErr) && rsErr.InsufficientPoints {
		return true
	}
	return false
}

// IsFBZPreSubmitValidationError reports whether err represents a deterministic
// FBZ pre-submit validation or rejection error (insufficient points or HTTP
// 400/404/405/422/501) where no submission was accepted.
// Transient or ambiguous statuses (408/409/429/500/502/503/504) return false.
func IsFBZPreSubmitValidationError(err error) bool {
	if err == nil {
		return false
	}
	if IsFBZInsufficientPointsError(err) {
		return true
	}
	var rsErr *FBZResourceSourceError
	if errors.As(err, &rsErr) {
		switch rsErr.StatusCode {
		case http.StatusBadRequest,
			http.StatusNotFound,
			http.StatusMethodNotAllowed,
			http.StatusUnprocessableEntity,
			http.StatusNotImplemented:
			return true
		}
	}
	return false
}

// FBZResourceSourceProvider mirrors an item from GET /api/resource-sources/providers.
type FBZResourceSourceProvider struct {
	PluginID    string `json:"pluginId"`
	Name        string `json:"name"`
	Version     string `json:"version"`
	Description string `json:"description"`
	Handler     string `json:"handler"`
}

// FBZResourceSourceAccount mirrors an item from GET /api/resource-sources/accounts.
type FBZResourceSourceAccount struct {
	RefKind                string `json:"refKind"`
	ID                     FBZID  `json:"id"`
	PanType                string `json:"panType"`
	Provider               string `json:"provider"`
	Name                   string `json:"name"`
	Status                 string `json:"status"`
	Ownership              string `json:"ownership"`
	SupportsTransfer       bool   `json:"supportsTransfer"`
	SupportsUnpackTransfer bool   `json:"supportsUnpackTransfer"`
	SupportsDirectShare    bool   `json:"supportsDirectShare"`
	SupportsEd2kOffline    bool   `json:"supportsEd2kOffline"`
}

// FBZResourceSourceLibrary mirrors an item from GET /api/resource-sources/libraries.
type FBZResourceSourceLibrary struct {
	ID          string `json:"id"`
	InternalID  FBZID  `json:"internalId"`
	LibraryType string `json:"libraryType"`
	Name        string `json:"name"`
	IsAdult     bool   `json:"isAdult"`
}

// FBZResourceSourceAuthStatus mirrors POST /api/resource-sources/{pluginID}/auth/status.
type FBZResourceSourceAuthStatus struct {
	Bound            bool           `json:"bound"`
	Connected        bool           `json:"connected"`
	BridgeReady      bool           `json:"bridgeReady"`
	Status           string         `json:"status"`
	HDHiveUserID     FBZID          `json:"hdhiveUserId"`
	HDHiveUsername   string         `json:"hdhiveUsername"`
	HDHiveNickname   string         `json:"hdhiveNickname"`
	TodayPointsSpent int            `json:"todayPointsSpent"`
	Profile          map[string]any `json:"profile"`
	Binding          map[string]any `json:"binding"`
}

// FBZResourceSourceAccountMe mirrors POST /api/resource-sources/{pluginID}/account/me.
type FBZResourceSourceAccountMe struct {
	ID                       FBZID          `json:"id"`
	Username                 string         `json:"username"`
	Nickname                 string         `json:"nickname"`
	AvatarURL                string         `json:"avatar_url"`
	Points                   *int           `json:"points"`
	SigninDaysTotal          *int           `json:"signin_days_total"`
	ShareNum                 *int           `json:"share_num"`
	Level                    any            `json:"level"`
	IsForeverVIP             *bool          `json:"is_forever_vip"`
	IsVIP                    *bool          `json:"is_vip"`
	IsBlocked                *bool          `json:"is_blocked"`
	CheckedInToday           *bool          `json:"checked_in_today"`
	WeeklyFreeQuota          *int           `json:"weekly_free_quota"`
	WeeklyFreeQuotaRemaining *int           `json:"weekly_free_quota_remaining"`
	WeeklyFreeQuotaUnlimited *bool          `json:"weekly_free_quota_unlimited"`
	BonusQuota               *int           `json:"bonus_quota"`
	VIPExpirationDate        string         `json:"vip_expiration_date,omitempty"`
	Raw                      map[string]any `json:"-"`
}

// FBZResourceSourceCheckinResult mirrors POST /api/resource-sources/{pluginID}/account/checkin.
type FBZResourceSourceCheckinResult struct {
	OK               bool           `json:"ok"`
	PointsEarned     int            `json:"points_earned"`
	AlreadyCheckedIn bool           `json:"already_checked_in"`
	Message          string         `json:"message"`
	Data             map[string]any `json:"data,omitempty"`
}

// FBZResourceSourceSearchResult mirrors POST /api/resource-sources/{pluginID}/search.
type FBZResourceSourceSearchResult struct {
	MediaType string           `json:"mediaType"`
	TMDBID    int64            `json:"tmdbId"`
	Total     int              `json:"total"`
	PanCounts map[string]int   `json:"panCounts,omitempty"`
	Items     []map[string]any `json:"items"`
}

// UnmarshalJSON decodes FBZ search results tolerating string or numeric tmdbId/total,
// nullable panCounts, and nullable entries inside items (community.source.hdhive v1.0.2
// emits tmdbId as a JSON string via String(body.tmdbId ?? '')).
func (r *FBZResourceSourceSearchResult) UnmarshalJSON(data []byte) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	if raw == nil {
		return errors.New("invalid FBZ search result object")
	}
	out := FBZResourceSourceSearchResult{
		Items: []map[string]any{},
	}
	if v, ok := raw["mediaType"]; ok {
		out.MediaType = decodeFBZFlexString(v)
	} else if v, ok := raw["media_type"]; ok {
		out.MediaType = decodeFBZFlexString(v)
	}
	if v, ok := raw["tmdbId"]; ok {
		id, err := decodeFBZFlexInt64(v)
		if err != nil {
			return err
		}
		out.TMDBID = id
	} else if v, ok := raw["tmdb_id"]; ok {
		id, err := decodeFBZFlexInt64(v)
		if err != nil {
			return err
		}
		out.TMDBID = id
	}
	hasTotal := false
	if v, ok := raw["total"]; ok {
		trimmed := strings.TrimSpace(string(v))
		if trimmed != "" && trimmed != "null" {
			n, err := decodeFBZFlexInt(v)
			if err != nil {
				return err
			}
			out.Total = n
			hasTotal = true
		}
	}
	if v, ok := raw["panCounts"]; ok {
		counts, err := decodeFBZPanCounts(v)
		if err != nil {
			return err
		}
		out.PanCounts = counts
	} else if v, ok := raw["pan_counts"]; ok {
		counts, err := decodeFBZPanCounts(v)
		if err != nil {
			return err
		}
		out.PanCounts = counts
	}
	if v, ok := raw["items"]; ok {
		trimmed := strings.TrimSpace(string(v))
		if trimmed != "" && trimmed != "null" {
			var list []map[string]any
			if err := json.Unmarshal(v, &list); err != nil {
				return err
			}
			filtered := make([]map[string]any, 0, len(list))
			for _, it := range list {
				if it != nil {
					filtered = append(filtered, it)
				}
			}
			out.Items = filtered
		}
	}
	if !hasTotal && len(out.Items) > 0 {
		out.Total = len(out.Items)
	}
	*r = out
	return nil
}

// FBZResourceSourceUnlockResult mirrors POST /api/resource-sources/{pluginID}/unlock.
type FBZResourceSourceUnlockResult struct {
	URL          string   `json:"url"`
	URLs         []string `json:"urls,omitempty"`
	AccessCode   string   `json:"accessCode,omitempty"`
	FullURL      string   `json:"fullUrl,omitempty"`
	AlreadyOwned bool     `json:"alreadyOwned,omitempty"`
	PointsCost   int      `json:"pointsCost,omitempty"`
	Message      string   `json:"message,omitempty"`
}

// FBZResourceSourceSlot mirrors one multi-account slot item in FBZ v0.2.70+.
type FBZResourceSourceSlot struct {
	ID                 FBZID  `json:"id"`
	PluginID           string `json:"pluginId"`
	SlotKey            string `json:"slotKey"`
	Label              string `json:"label"`
	IsPrimary          bool   `json:"isPrimary"`
	Priority           int    `json:"priority"`
	AutoCheckinMode    string `json:"autoCheckinMode"`
	CheckinHour        int    `json:"checkinHour"`
	CheckinMinute      int    `json:"checkinMinute"`
	NotifyCheckin      bool   `json:"notifyCheckin"`
	Bound              bool   `json:"bound"`
	LastNickname       string `json:"lastNickname"`
	LastUsername       string `json:"lastUsername"`
	LastPoints         *int   `json:"lastPoints"`
	IsVIP              bool   `json:"isVip"`
	CheckedInToday     bool   `json:"checkedInToday"`
	LastCheckinDate    string `json:"lastCheckinDate"`
	LastCheckinSummary string `json:"lastCheckinSummary"`
	LastCheckinAt      string `json:"lastCheckinAt"`
}

// FBZResourceSourceCreateSlotRequest is the request body for POST /api/resource-sources/{pluginID}/slots.
type FBZResourceSourceCreateSlotRequest struct {
	Label           string `json:"label"`
	AutoCheckinMode string `json:"autoCheckinMode,omitempty"`
	NotifyCheckin   *bool  `json:"notifyCheckin,omitempty"`
}

// FBZResourceSourceUpdateSlotRequest is the partial patch body for PATCH /api/resource-sources/{pluginID}/slots/{slotID}.
type FBZResourceSourceUpdateSlotRequest struct {
	Label           *string `json:"label,omitempty"`
	IsPrimary       *bool   `json:"isPrimary,omitempty"`
	Priority        *int    `json:"priority,omitempty"`
	AutoCheckinMode *string `json:"autoCheckinMode,omitempty"`
	CheckinHour     *int    `json:"checkinHour,omitempty"`
	CheckinMinute   *int    `json:"checkinMinute,omitempty"`
	NotifyCheckin   *bool   `json:"notifyCheckin,omitempty"`
}

// FBZResourceSourceSlotCreateResult mirrors POST /api/resource-sources/{pluginID}/slots.
type FBZResourceSourceSlotCreateResult struct {
	Item  *FBZResourceSourceSlot  `json:"item,omitempty"`
	Items []FBZResourceSourceSlot `json:"items"`
}

// FBZResourceSourceCheckinAllResult mirrors POST /api/resource-sources/{pluginID}/slots/checkin-all.
type FBZResourceSourceCheckinAllResult struct {
	CheckedCount int                     `json:"checkedCount"`
	Summary      string                  `json:"summary"`
	Items        []FBZResourceSourceSlot `json:"items"`
}

// FBZResourceSourceAuthStartResult mirrors POST /api/resource-sources/{pluginID}/auth/start.
type FBZResourceSourceAuthStartResult struct {
	SessionID    string         `json:"sessionId"`
	AuthorizeURL string         `json:"authorizeUrl"`
	ExpiresAt    string         `json:"expiresAt,omitempty"`
	Status       string         `json:"status,omitempty"`
	Data         map[string]any `json:"data,omitempty"`
}

// FBZResourceSourceAuthPollResult mirrors POST /api/resource-sources/{pluginID}/auth/poll.
type FBZResourceSourceAuthPollResult struct {
	Status    string         `json:"status"`
	Completed bool           `json:"completed"`
	Bound     bool           `json:"bound"`
	Connected bool           `json:"connected"`
	Message   string         `json:"message,omitempty"`
	Data      map[string]any `json:"data,omitempty"`
}

// FBZStorageRoutingChannel describes one channel entry inside FBZ storage-routing config.
type FBZStorageRoutingChannel struct {
	AccountRefKind  string `json:"accountRefKind,omitempty"`
	AccountID       FBZID  `json:"accountId,omitempty"`
	AccountProvider string `json:"accountProvider,omitempty"`
	AccountName     string `json:"accountName,omitempty"`
	MovieDirID      string `json:"movieDirId,omitempty"`
	MovieDirName    string `json:"movieDirName,omitempty"`
	TVDirID         string `json:"tvDirId,omitempty"`
	TVDirName       string `json:"tvDirName,omitempty"`
	CreateSubfolder bool   `json:"createSubfolder"`
}

// FBZStorageRoutingConfig mirrors config inside GET/PUT /api/resource-sources/storage-routing.
type FBZStorageRoutingConfig struct {
	DefaultDeliveryAction     string                              `json:"defaultDeliveryAction"`
	DefaultMovieLibraryID     string                              `json:"defaultMovieLibraryId,omitempty"`
	DefaultTVLibraryID        string                              `json:"defaultTvLibraryId,omitempty"`
	AutoWakeOrganizer         bool                                `json:"autoWakeOrganizer"`
	PreferSeriesDirForMissing bool                                `json:"preferSeriesDirForMissing"`
	Channels                  map[string]FBZStorageRoutingChannel `json:"channels,omitempty"`
}

// FBZStorageRoutingResponse mirrors GET/PUT /api/resource-sources/storage-routing.
type FBZStorageRoutingResponse struct {
	Config       FBZStorageRoutingConfig `json:"config"`
	MonitorHints []any                   `json:"monitorHints"`
}

// FBZCloudDirEntry mirrors an item from GET /api/resource-sources/accounts/{refKind}/{accountId}/dirs.
type FBZCloudDirEntry struct {
	ID       FBZID  `json:"id"`
	Name     string `json:"name"`
	Path     string `json:"path,omitempty"`
	ParentID FBZID  `json:"parentId,omitempty"`
	IsDir    *bool  `json:"isDir,omitempty"`
}

// FBZDefaultTargetDirQuery specifies query params for GET /api/resource-sources/default-target-dir.
type FBZDefaultTargetDirQuery struct {
	AccountRefKind string
	AccountID      string
	LibraryID      string
	SeriesID       string
	Season         string
	SubfolderName  string
}

// FBZResourceSourcePreviewFile mirrors one file inside POST /api/resource-sources/{pluginID}/preview-files.
type FBZResourceSourcePreviewFile struct {
	FileID         FBZID    `json:"fileId"`
	Name           string   `json:"name"`
	Path           string   `json:"path,omitempty"`
	Size           int64    `json:"size"`
	SizeText       string   `json:"sizeText,omitempty"`
	SHA1           string   `json:"sha1,omitempty"`
	Episodes       []string `json:"episodes,omitempty"`
	IsVideo        *bool    `json:"isVideo,omitempty"`
	MatchesMissing *bool    `json:"matchesMissing,omitempty"`
}

// UnmarshalJSON tolerates string or numeric file size, string/numeric episode entries,
// and camelCase or snake_case isVideo/matchesMissing flags.
func (f *FBZResourceSourcePreviewFile) UnmarshalJSON(data []byte) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	var out FBZResourceSourcePreviewFile
	if v, ok := raw["fileId"]; ok {
		_ = json.Unmarshal(v, &out.FileID)
	} else if v, ok := raw["file_id"]; ok {
		_ = json.Unmarshal(v, &out.FileID)
	}
	out.Name = decodeFBZFlexString(raw["name"])
	if out.Name == "" {
		out.Name = decodeFBZFlexString(raw["fileName"])
	}
	out.Path = decodeFBZFlexString(raw["path"])
	if v, ok := raw["size"]; ok {
		if n, err := decodeFBZFlexInt64(v); err == nil {
			out.Size = n
		}
	}
	out.SizeText = decodeFBZFlexString(raw["sizeText"])
	if out.SizeText == "" {
		out.SizeText = decodeFBZFlexString(raw["size_text"])
	}
	out.SHA1 = decodeFBZFlexString(raw["sha1"])
	if v, ok := raw["episodes"]; ok {
		trimmed := strings.TrimSpace(string(v))
		if trimmed != "" && trimmed != "null" {
			var list []json.RawMessage
			if json.Unmarshal(v, &list) == nil {
				eps := make([]string, 0, len(list))
				for _, item := range list {
					if s := decodeFBZFlexString(item); s != "" {
						eps = append(eps, s)
					} else if n, err := decodeFBZFlexInt64(item); err == nil && n > 0 {
						eps = append(eps, fmt.Sprintf("%d", n))
					}
				}
				out.Episodes = eps
			}
		}
	}
	out.IsVideo = decodeFBZFlexBoolPtr(raw["isVideo"])
	if out.IsVideo == nil {
		out.IsVideo = decodeFBZFlexBoolPtr(raw["is_video"])
	}
	out.MatchesMissing = decodeFBZFlexBoolPtr(raw["matchesMissing"])
	if out.MatchesMissing == nil {
		out.MatchesMissing = decodeFBZFlexBoolPtr(raw["matches_missing"])
	}
	*f = out
	return nil
}

func decodeFBZFlexBoolPtr(raw json.RawMessage) *bool {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return nil
	}
	var b bool
	if json.Unmarshal(raw, &b) == nil {
		return &b
	}
	return nil
}

// FBZResourceSourcePreviewFilesResult mirrors POST /api/resource-sources/{pluginID}/preview-files.
type FBZResourceSourcePreviewFilesResult struct {
	Files               []FBZResourceSourcePreviewFile `json:"files"`
	MatchedMissingCount int                            `json:"matchedMissingCount"`
	TotalFiles          int                            `json:"totalFiles,omitempty"`
	PanType             string                         `json:"panType,omitempty"`
	Message             string                         `json:"message,omitempty"`
	Data                map[string]any                 `json:"data,omitempty"`
}

func decodeFBZFlexString(raw json.RawMessage) string {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return strings.TrimSpace(s)
	}
	return ""
}

func decodeFBZFlexInt64(raw json.RawMessage) (int64, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return 0, nil
	}
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return 0, err
		}
		s = strings.TrimSpace(s)
		if s == "" {
			return 0, nil
		}
		var n int64
		if _, err := fmt.Sscanf(s, "%d", &n); err == nil {
			if fmt.Sprintf("%d", n) == s {
				return n, nil
			}
		}
		return 0, fmt.Errorf("invalid integer string %q", s)
	}
	var n int64
	if err := json.Unmarshal(raw, &n); err == nil {
		return n, nil
	}
	var f float64
	if err := json.Unmarshal(raw, &f); err == nil && f == float64(int64(f)) {
		return int64(f), nil
	}
	return 0, fmt.Errorf("invalid integer value %s", trimmed)
}

func decodeFBZFlexInt(raw json.RawMessage) (int, error) {
	n, err := decodeFBZFlexInt64(raw)
	return int(n), err
}

func decodeFBZPanCounts(raw json.RawMessage) (map[string]int, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return nil, nil
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil, err
	}
	if len(obj) == 0 {
		return map[string]int{}, nil
	}
	out := make(map[string]int, len(obj))
	for k, v := range obj {
		n, err := decodeFBZFlexInt(v)
		if err != nil {
			continue
		}
		out[k] = n
	}
	return out, nil
}

// FBZResourceSourceSelectedFile mirrors one SelectedFileSpec entry sent to
// POST /api/resource-sources/{pluginID}/fulfill for transfer_missing/share_missing.
type FBZResourceSourceSelectedFile struct {
	FileID   string   `json:"fileId,omitempty"`
	Name     string   `json:"name"`
	Path     string   `json:"path"`
	Size     int64    `json:"size"`
	SHA1     string   `json:"sha1,omitempty"`
	Episodes []string `json:"episodes"`
}

// FBZResourceSourceFulfillRequest is the JSON body for POST /api/resource-sources/{pluginID}/fulfill.
type FBZResourceSourceFulfillRequest struct {
	MediaType        string                          `json:"mediaType"`
	TMDBID           int64                           `json:"tmdbId"`
	Title            string                          `json:"title"`
	Slug             string                          `json:"slug"`
	ResourceTitle    string                          `json:"resourceTitle,omitempty"`
	PanType          string                          `json:"panType"`
	ExpectedPoints   *int                            `json:"expectedPoints,omitempty"`
	DeliveryMode     string                          `json:"deliveryMode"`
	LandingMode      string                          `json:"landingMode,omitempty"`
	AccountRefKind   string                          `json:"accountRefKind"`
	AccountID        string                          `json:"accountId"`
	AccountProvider  string                          `json:"accountProvider"`
	TargetLibraryID  string                          `json:"targetLibraryId,omitempty"`
	TargetDirID      string                          `json:"targetDirId,omitempty"`
	SubfolderName    string                          `json:"subfolderName,omitempty"`
	SelectedEpisodes []string                        `json:"selectedEpisodes,omitempty"`
	SelectedFiles    []FBZResourceSourceSelectedFile `json:"selectedFiles,omitempty"`
}

// FBZResourceSourceFulfillResult mirrors POST /api/resource-sources/{pluginID}/fulfill.
type FBZResourceSourceFulfillResult struct {
	OK           bool           `json:"ok"`
	Success      bool           `json:"success"`
	Summary      string         `json:"summary,omitempty"`
	Message      string         `json:"message,omitempty"`
	JobID        FBZID          `json:"jobId,omitempty"`
	DeliveryMode string         `json:"deliveryMode,omitempty"`
	PointsCost   int            `json:"pointsCost,omitempty"`
	AlreadyOwned bool           `json:"alreadyOwned,omitempty"`
	Data         map[string]any `json:"data,omitempty"`
}

func (c *HTTPClient) redactFBZResourceSourceText(value string) string {
	s := value
	if c != nil && c.apiKey != "" {
		s = strings.ReplaceAll(s, c.apiKey, "[REDACTED]")
	}
	return logx.RedactInlineSecrets(s)
}

func (c *HTTPClient) fbzResourceSourceCall(ctx context.Context, method, path string, body any, maxTimeout time.Duration) ([]byte, error) {
	return c.fbzResourceSourceCallQuery(ctx, method, path, nil, body, maxTimeout)
}

func (c *HTTPClient) fbzResourceSourceCallQuery(ctx context.Context, method, path string, query url.Values, body any, maxTimeout time.Duration) ([]byte, error) {
	if !c.Configured() {
		return nil, ErrNotConfigured
	}
	if maxTimeout <= 0 {
		maxTimeout = fbzResourceSourceDefaultTimeout
	}
	var cancel context.CancelFunc
	if deadline, hasDeadline := ctx.Deadline(); !hasDeadline || time.Until(deadline) > maxTimeout {
		ctx, cancel = context.WithTimeout(ctx, maxTimeout)
		defer cancel()
	}

	root := c.fbzNoRedirect(strings.TrimSuffix(c.baseURL, "/emby"))
	// Let the bounded context deadline govern request duration (essential for 185s fulfill).
	root.httpClient.Timeout = 0

	raw, err := root.doRawLimited(ctx, method, path, query, body, true, fbzResourceSourceMaxBodyBytes)
	if err == nil {
		return raw, nil
	}

	var apiErr *APIError
	if errors.As(err, &apiErr) {
		msg := c.extractFBZErrorMessage([]byte(apiErr.Message))
		insufficient := fbzBodyHasInsufficientPoints(apiErr.StatusCode, []byte(apiErr.Message))
		if msg == "" {
			if insufficient {
				msg = ErrFBZInsufficientPoints.Error()
			} else {
				msg = fmt.Sprintf("FBZ 资源源请求失败（HTTP %d）", apiErr.StatusCode)
			}
		} else {
			msg = fmt.Sprintf("FBZ 资源源请求失败（HTTP %d）：%s", apiErr.StatusCode, msg)
		}
		return nil, &FBZResourceSourceError{
			StatusCode:         apiErr.StatusCode,
			Message:            c.redactFBZResourceSourceText(msg),
			InsufficientPoints: insufficient,
		}
	}
	if ctx.Err() != nil {
		return nil, fmt.Errorf("FBZ 资源源请求中断：%w", ctx.Err())
	}
	if errors.Is(err, ErrResponseBodyTooLarge) {
		return nil, errors.New("FBZ 资源源响应体超过大小限制")
	}
	return nil, errors.New(c.redactFBZResourceSourceText("FBZ 资源源请求失败：" + err.Error()))
}

func (c *HTTPClient) extractFBZErrorMessage(raw []byte) string {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return ""
	}
	if trimmed[0] == '{' {
		var obj map[string]any
		if json.Unmarshal(raw, &obj) == nil {
			if msg := firstFBZMessage(obj); msg != "" {
				return c.redactFBZResourceSourceText(msg)
			}
		}
		return ""
	}
	if len(trimmed) > 200 {
		trimmed = trimmed[:200]
	}
	return c.redactFBZResourceSourceText(trimmed)
}

func firstFBZMessage(m map[string]any) string {
	if m == nil {
		return ""
	}
	for _, key := range []string{"message", "msg", "detail", "error", "summary", "reason"} {
		if s, ok := m[key].(string); ok && strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s)
		}
		if nested, ok := m[key].(map[string]any); ok {
			if s := firstFBZMessage(nested); s != "" {
				return s
			}
		}
	}
	if data, ok := m["data"].(map[string]any); ok {
		if s := firstFBZMessage(data); s != "" {
			return s
		}
	}
	return ""
}

func fbzTextHasInsufficientPoints(text string) bool {
	lower := strings.ToLower(strings.TrimSpace(text))
	if lower == "" {
		return false
	}
	return strings.Contains(lower, "insufficient_points") ||
		strings.Contains(lower, "insufficient points") ||
		strings.Contains(lower, "积分不足") ||
		strings.Contains(lower, "余额不足") ||
		fbzHTTP402Re.MatchString(lower)
}

func fbzBodyHasInsufficientPoints(statusCode int, raw []byte) bool {
	if statusCode == http.StatusPaymentRequired {
		return true
	}
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return false
	}
	if trimmed[0] == '{' || trimmed[0] == '[' {
		var parsed any
		if json.Unmarshal(raw, &parsed) != nil {
			return false
		}
		return fbzJSONHasInsufficientPoints(parsed, 0, false)
	}
	return fbzTextHasInsufficientPoints(trimmed)
}

func fbzJSONHasInsufficientPoints(val any, depth int, inErrField bool) bool {
	if val == nil || depth > 8 {
		return false
	}
	switch v := val.(type) {
	case string:
		return inErrField && fbzTextHasInsufficientPoints(v)
	case map[string]any:
		for key, child := range v {
			lk := strings.ToLower(strings.TrimSpace(key))
			switch lk {
			case "code", "error_code", "err_code", "status", "status_code", "http_status", "http_code":
				if fbzIs402(child) {
					return true
				}
				if s, ok := child.(string); ok && fbzTextHasInsufficientPoints(s) {
					return true
				}
			case "error", "err", "message", "msg", "detail", "details", "summary", "reason", "error_message", "err_msg":
				if s, ok := child.(string); ok && fbzTextHasInsufficientPoints(s) {
					return true
				}
				if fbzJSONHasInsufficientPoints(child, depth+1, true) {
					return true
				}
			case "data", "result", "results", "errors":
				if fbzJSONHasInsufficientPoints(child, depth+1, inErrField) {
					return true
				}
			}
		}
	case []any:
		for _, child := range v {
			if fbzJSONHasInsufficientPoints(child, depth+1, inErrField) {
				return true
			}
		}
	}
	return false
}

func fbzIs402(v any) bool {
	switch val := v.(type) {
	case string:
		return strings.TrimSpace(val) == "402"
	case float64:
		return val == 402
	case int:
		return val == 402
	case int64:
		return val == 402
	case json.Number:
		return strings.TrimSpace(val.String()) == "402"
	default:
		return false
	}
}

func (c *HTTPClient) checkFBZEnvelopeOK(raw []byte) error {
	var env map[string]any
	if json.Unmarshal(raw, &env) != nil {
		return nil
	}
	failed := false
	if okVal, exists := env["ok"].(bool); exists && !okVal {
		failed = true
	}
	if okVal, exists := env["success"].(bool); exists && !okVal {
		failed = true
	}
	if data, ok := env["data"].(map[string]any); ok {
		if okVal, exists := data["ok"].(bool); exists && !okVal {
			failed = true
		}
		if okVal, exists := data["success"].(bool); exists && !okVal {
			failed = true
		}
		switch errVal := data["error"].(type) {
		case string:
			if strings.TrimSpace(errVal) != "" {
				failed = true
			}
		case map[string]any:
			if len(errVal) > 0 {
				failed = true
			}
		}
	}
	if !failed {
		return nil
	}
	insufficient := fbzJSONHasInsufficientPoints(env, 0, false)
	msg := firstFBZMessage(env)
	if msg == "" {
		if insufficient {
			msg = ErrFBZInsufficientPoints.Error()
		} else {
			msg = "FBZ 资源源未确认操作成功"
		}
	}
	return &FBZResourceSourceError{
		StatusCode:         http.StatusOK,
		Message:            c.redactFBZResourceSourceText(msg),
		InsufficientPoints: insufficient,
	}
}

// FBZResourceSourceProviders lists registered FBZ resource source plugins.
func (c *HTTPClient) FBZResourceSourceProviders(ctx context.Context) ([]FBZResourceSourceProvider, error) {
	raw, err := c.fbzResourceSourceCall(ctx, http.MethodGet, fbzResourceSourceBasePath+"/providers", nil, fbzResourceSourceDefaultTimeout)
	if err != nil {
		return nil, err
	}
	var env struct {
		Items []FBZResourceSourceProvider `json:"items"`
	}
	if json.Unmarshal(raw, &env) != nil || env.Items == nil {
		return nil, errors.New("FBZ 资源源插件列表格式无效")
	}
	return env.Items, nil
}

// FBZResourceSourceAccounts lists storage accounts available for FBZ resource fulfillment.
func (c *HTTPClient) FBZResourceSourceAccounts(ctx context.Context) ([]FBZResourceSourceAccount, error) {
	raw, err := c.fbzResourceSourceCall(ctx, http.MethodGet, fbzResourceSourceBasePath+"/accounts", nil, fbzResourceSourceDefaultTimeout)
	if err != nil {
		return nil, err
	}
	var env struct {
		Items []FBZResourceSourceAccount `json:"items"`
	}
	if json.Unmarshal(raw, &env) != nil || env.Items == nil {
		return nil, errors.New("FBZ 资源源存储账号列表格式无效")
	}
	return env.Items, nil
}

// FBZResourceSourceLibraries lists target media libraries available for FBZ resource fulfillment.
func (c *HTTPClient) FBZResourceSourceLibraries(ctx context.Context) ([]FBZResourceSourceLibrary, error) {
	raw, err := c.fbzResourceSourceCall(ctx, http.MethodGet, fbzResourceSourceBasePath+"/libraries", nil, fbzResourceSourceDefaultTimeout)
	if err != nil {
		return nil, err
	}
	var env struct {
		Items []FBZResourceSourceLibrary `json:"items"`
	}
	if json.Unmarshal(raw, &env) != nil || env.Items == nil {
		return nil, errors.New("FBZ 资源源媒体库列表格式无效")
	}
	return env.Items, nil
}

// FBZResourceSourceAuthStatus queries the OAuth/binding status of an FBZ resource source plugin.
func (c *HTTPClient) FBZResourceSourceAuthStatus(ctx context.Context, pluginID string) (*FBZResourceSourceAuthStatus, error) {
	return c.FBZResourceSourceAuthStatusForSlot(ctx, pluginID, "")
}

// FBZResourceSourceAuthStatusForSlot queries the OAuth/binding status for an optional slotId.
func (c *HTTPClient) FBZResourceSourceAuthStatusForSlot(ctx context.Context, pluginID, slotID string) (*FBZResourceSourceAuthStatus, error) {
	pid, err := resolveFBZResourceSourcePluginID(pluginID)
	if err != nil {
		return nil, err
	}
	slotID = strings.TrimSpace(slotID)
	if slotID != "" && !ValidFBZResourceSlotID(slotID) {
		return nil, fmt.Errorf("%w: FBZ 资源源槽位 ID 格式无效", ErrInvalidArgument)
	}
	path := fbzResourceSourceBasePath + "/" + url.PathEscape(pid) + "/auth/status"
	reqBody := struct {
		SlotID string `json:"slotId,omitempty"`
	}{SlotID: slotID}
	raw, err := c.fbzResourceSourceCall(ctx, http.MethodPost, path, reqBody, fbzResourceSourceDefaultTimeout)
	if err != nil {
		return nil, err
	}
	if err := c.checkFBZEnvelopeOK(raw); err != nil {
		return nil, err
	}
	var env struct {
		Data             *FBZResourceSourceAuthStatus `json:"data"`
		TodayPointsSpent int                          `json:"todayPointsSpent"`
	}
	if json.Unmarshal(raw, &env) != nil || env.Data == nil {
		return nil, errors.New("FBZ 资源源授权状态响应格式无效")
	}
	if env.Data.TodayPointsSpent == 0 && env.TodayPointsSpent > 0 {
		env.Data.TodayPointsSpent = env.TodayPointsSpent
	}
	return env.Data, nil
}

// FBZResourceSourceAccountMe retrieves the bound HDHive account profile from FBZ.
func (c *HTTPClient) FBZResourceSourceAccountMe(ctx context.Context, pluginID string) (*FBZResourceSourceAccountMe, error) {
	return c.FBZResourceSourceAccountMeForSlot(ctx, pluginID, "")
}

// FBZResourceSourceAccountMeForSlot retrieves the bound HDHive account profile for an optional slotId.
func (c *HTTPClient) FBZResourceSourceAccountMeForSlot(ctx context.Context, pluginID, slotID string) (*FBZResourceSourceAccountMe, error) {
	pid, err := resolveFBZResourceSourcePluginID(pluginID)
	if err != nil {
		return nil, err
	}
	slotID = strings.TrimSpace(slotID)
	if slotID != "" && !ValidFBZResourceSlotID(slotID) {
		return nil, fmt.Errorf("%w: FBZ 资源源槽位 ID 格式无效", ErrInvalidArgument)
	}
	path := fbzResourceSourceBasePath + "/" + url.PathEscape(pid) + "/account/me"
	reqBody := struct {
		SlotID string `json:"slotId,omitempty"`
	}{SlotID: slotID}
	raw, err := c.fbzResourceSourceCall(ctx, http.MethodPost, path, reqBody, fbzResourceSourceDefaultTimeout)
	if err != nil {
		return nil, err
	}
	if err := c.checkFBZEnvelopeOK(raw); err != nil {
		return nil, err
	}
	var env struct {
		OK   bool            `json:"ok"`
		Data json.RawMessage `json:"data"`
	}
	if json.Unmarshal(raw, &env) != nil || len(env.Data) == 0 || string(env.Data) == "null" {
		return nil, errors.New("FBZ 资源源账号信息响应格式无效")
	}
	var me FBZResourceSourceAccountMe
	if json.Unmarshal(env.Data, &me) != nil {
		return nil, errors.New("FBZ 资源源账号信息解码失败")
	}
	var rawMap map[string]any
	if json.Unmarshal(env.Data, &rawMap) == nil {
		me.Raw = rawMap
	}
	return &me, nil
}

// FBZResourceSourceCheckin executes daily check-in through the FBZ resource source plugin.
func (c *HTTPClient) FBZResourceSourceCheckin(ctx context.Context, pluginID string, isGambler bool) (*FBZResourceSourceCheckinResult, error) {
	return c.FBZResourceSourceCheckinForSlot(ctx, pluginID, isGambler, "")
}

// FBZResourceSourceCheckinForSlot executes daily check-in for an optional slotId.
func (c *HTTPClient) FBZResourceSourceCheckinForSlot(ctx context.Context, pluginID string, isGambler bool, slotID string) (*FBZResourceSourceCheckinResult, error) {
	pid, err := resolveFBZResourceSourcePluginID(pluginID)
	if err != nil {
		return nil, err
	}
	slotID = strings.TrimSpace(slotID)
	if slotID != "" && !ValidFBZResourceSlotID(slotID) {
		return nil, fmt.Errorf("%w: FBZ 资源源槽位 ID 格式无效", ErrInvalidArgument)
	}
	path := fbzResourceSourceBasePath + "/" + url.PathEscape(pid) + "/account/checkin"
	reqBody := struct {
		IsGambler bool   `json:"isGambler"`
		SlotID    string `json:"slotId,omitempty"`
	}{IsGambler: isGambler, SlotID: slotID}
	raw, err := c.fbzResourceSourceCall(ctx, http.MethodPost, path, reqBody, fbzResourceSourceDefaultTimeout)
	if err != nil {
		return nil, err
	}
	if err := c.checkFBZEnvelopeOK(raw); err != nil {
		return nil, err
	}
	var env map[string]any
	if json.Unmarshal(raw, &env) != nil {
		return nil, errors.New("FBZ 资源源签到响应格式无效")
	}
	res := &FBZResourceSourceCheckinResult{
		OK:      true,
		Message: c.redactFBZResourceSourceText(firstFBZMessage(env)),
	}
	if data, ok := env["data"].(map[string]any); ok {
		res.Data = data
		res.PointsEarned = fbzFirstInt(data, "points_earned", "pointsEarned", "points", "point", "integral", "earned")
		if v, ok := data["already_checked_in"].(bool); ok && v {
			res.AlreadyCheckedIn = true
		} else if v, ok := data["alreadyCheckedIn"].(bool); ok && v {
			res.AlreadyCheckedIn = true
		}
		if res.Message == "" {
			res.Message = c.redactFBZResourceSourceText(firstFBZMessage(data))
		}
	}
	return res, nil
}

func (c *HTTPClient) redactFBZSlot(slot *FBZResourceSourceSlot) {
	if slot == nil {
		return
	}
	slot.Label = c.redactFBZResourceSourceText(slot.Label)
	slot.LastNickname = c.redactFBZResourceSourceText(slot.LastNickname)
	slot.LastUsername = c.redactFBZResourceSourceText(slot.LastUsername)
	slot.LastCheckinSummary = c.redactFBZResourceSourceText(slot.LastCheckinSummary)
}

func (c *HTTPClient) redactFBZSlots(items []FBZResourceSourceSlot) []FBZResourceSourceSlot {
	if items == nil {
		return []FBZResourceSourceSlot{}
	}
	for i := range items {
		c.redactFBZSlot(&items[i])
	}
	return items
}

// FBZResourceSourceListSlots lists multi-account slots for an FBZ resource source plugin.
func (c *HTTPClient) FBZResourceSourceListSlots(ctx context.Context, pluginID string) ([]FBZResourceSourceSlot, error) {
	pid, err := resolveFBZResourceSourcePluginID(pluginID)
	if err != nil {
		return nil, err
	}
	path := fbzResourceSourceBasePath + "/" + url.PathEscape(pid) + "/slots"
	raw, err := c.fbzResourceSourceCall(ctx, http.MethodGet, path, nil, fbzResourceSourceDefaultTimeout)
	if err != nil {
		return nil, err
	}
	var env struct {
		Items []FBZResourceSourceSlot `json:"items"`
	}
	if json.Unmarshal(raw, &env) != nil || env.Items == nil {
		return nil, errors.New("FBZ 资源源账号槽位列表格式无效")
	}
	return c.redactFBZSlots(env.Items), nil
}

// FBZResourceSourceCreateSlot creates a new multi-account slot in FBZ.
func (c *HTTPClient) FBZResourceSourceCreateSlot(ctx context.Context, pluginID string, req FBZResourceSourceCreateSlotRequest) (*FBZResourceSourceSlotCreateResult, error) {
	pid, err := resolveFBZResourceSourcePluginID(pluginID)
	if err != nil {
		return nil, err
	}
	req.Label = strings.TrimSpace(req.Label)
	if req.Label == "" {
		return nil, fmt.Errorf("%w: 槽位名称不能为空", ErrInvalidArgument)
	}
	path := fbzResourceSourceBasePath + "/" + url.PathEscape(pid) + "/slots"
	raw, err := c.fbzResourceSourceCall(ctx, http.MethodPost, path, req, fbzResourceSourceDefaultTimeout)
	if err != nil {
		return nil, err
	}
	if err := c.checkFBZEnvelopeOK(raw); err != nil {
		return nil, err
	}
	var env FBZResourceSourceSlotCreateResult
	if json.Unmarshal(raw, &env) != nil || (env.Item == nil && env.Items == nil) {
		return nil, errors.New("FBZ 资源源创建槽位响应格式无效")
	}
	c.redactFBZSlot(env.Item)
	env.Items = c.redactFBZSlots(env.Items)
	return &env, nil
}

// FBZResourceSourceUpdateSlot patches settings of an existing FBZ multi-account slot.
func (c *HTTPClient) FBZResourceSourceUpdateSlot(ctx context.Context, pluginID, slotID string, req FBZResourceSourceUpdateSlotRequest) ([]FBZResourceSourceSlot, error) {
	pid, err := resolveFBZResourceSourcePluginID(pluginID)
	if err != nil {
		return nil, err
	}
	slotID = strings.TrimSpace(slotID)
	if !ValidFBZResourceSlotID(slotID) {
		return nil, fmt.Errorf("%w: FBZ 资源源槽位 ID 格式无效", ErrInvalidArgument)
	}
	path := fbzResourceSourceBasePath + "/" + url.PathEscape(pid) + "/slots/" + url.PathEscape(slotID)
	raw, err := c.fbzResourceSourceCall(ctx, http.MethodPatch, path, req, fbzResourceSourceDefaultTimeout)
	if err != nil {
		return nil, err
	}
	if err := c.checkFBZEnvelopeOK(raw); err != nil {
		return nil, err
	}
	var env struct {
		Items []FBZResourceSourceSlot `json:"items"`
	}
	if json.Unmarshal(raw, &env) != nil || env.Items == nil {
		return nil, errors.New("FBZ 资源源更新槽位响应格式无效")
	}
	return c.redactFBZSlots(env.Items), nil
}

// FBZResourceSourceDeleteSlot deletes an existing FBZ multi-account slot.
func (c *HTTPClient) FBZResourceSourceDeleteSlot(ctx context.Context, pluginID, slotID string) ([]FBZResourceSourceSlot, error) {
	pid, err := resolveFBZResourceSourcePluginID(pluginID)
	if err != nil {
		return nil, err
	}
	slotID = strings.TrimSpace(slotID)
	if !ValidFBZResourceSlotID(slotID) {
		return nil, fmt.Errorf("%w: FBZ 资源源槽位 ID 格式无效", ErrInvalidArgument)
	}
	path := fbzResourceSourceBasePath + "/" + url.PathEscape(pid) + "/slots/" + url.PathEscape(slotID)
	raw, err := c.fbzResourceSourceCall(ctx, http.MethodDelete, path, nil, fbzResourceSourceDefaultTimeout)
	if err != nil {
		return nil, err
	}
	if err := c.checkFBZEnvelopeOK(raw); err != nil {
		return nil, err
	}
	var env struct {
		Items []FBZResourceSourceSlot `json:"items"`
	}
	if json.Unmarshal(raw, &env) != nil || env.Items == nil {
		return nil, errors.New("FBZ 资源源删除槽位响应格式无效")
	}
	return c.redactFBZSlots(env.Items), nil
}

// FBZResourceSourceCheckinAllSlots triggers check-in across all bound FBZ slots (60s timeout).
func (c *HTTPClient) FBZResourceSourceCheckinAllSlots(ctx context.Context, pluginID string) (*FBZResourceSourceCheckinAllResult, error) {
	pid, err := resolveFBZResourceSourcePluginID(pluginID)
	if err != nil {
		return nil, err
	}
	path := fbzResourceSourceBasePath + "/" + url.PathEscape(pid) + "/slots/checkin-all"
	raw, err := c.fbzResourceSourceCall(ctx, http.MethodPost, path, struct{}{}, fbzResourceSourceCheckinAllTimeout)
	if err != nil {
		return nil, err
	}
	if err := c.checkFBZEnvelopeOK(raw); err != nil {
		return nil, err
	}
	var env FBZResourceSourceCheckinAllResult
	if json.Unmarshal(raw, &env) != nil {
		return nil, errors.New("FBZ 资源源全槽位签到响应格式无效")
	}
	env.Summary = c.redactFBZResourceSourceText(env.Summary)
	env.Items = c.redactFBZSlots(env.Items)
	return &env, nil
}

// FBZResourceSourceAuthStart initiates OAuth authorization for an optional slotId.
func (c *HTTPClient) FBZResourceSourceAuthStart(ctx context.Context, pluginID, slotID string) (*FBZResourceSourceAuthStartResult, error) {
	pid, err := resolveFBZResourceSourcePluginID(pluginID)
	if err != nil {
		return nil, err
	}
	slotID = strings.TrimSpace(slotID)
	if slotID != "" && !ValidFBZResourceSlotID(slotID) {
		return nil, fmt.Errorf("%w: FBZ 资源源槽位 ID 格式无效", ErrInvalidArgument)
	}
	path := fbzResourceSourceBasePath + "/" + url.PathEscape(pid) + "/auth/start"
	reqBody := struct {
		SlotID string `json:"slotId,omitempty"`
	}{SlotID: slotID}
	raw, err := c.fbzResourceSourceCall(ctx, http.MethodPost, path, reqBody, fbzResourceSourceDefaultTimeout)
	if err != nil {
		return nil, err
	}
	if err := c.checkFBZEnvelopeOK(raw); err != nil {
		return nil, err
	}
	var env map[string]any
	if json.Unmarshal(raw, &env) != nil || env == nil {
		return nil, errors.New("FBZ 资源源授权初始化响应格式无效")
	}
	src := env
	if d, ok := env["data"].(map[string]any); ok && d != nil {
		src = d
	}
	out := &FBZResourceSourceAuthStartResult{
		SessionID:    fbzFirstString(src, "sessionId", "session_id"),
		AuthorizeURL: fbzFirstString(src, "authorizeUrl", "authorize_url", "authUrl", "url"),
		ExpiresAt:    fbzFirstString(src, "expiresAt", "expires_at"),
		Status:       fbzFirstString(src, "status"),
		Data:         nil,
	}
	if out.AuthorizeURL == "" {
		return nil, errors.New("FBZ 资源源未返回有效授权地址")
	}
	parsed, pErr := url.Parse(out.AuthorizeURL)
	if pErr != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return nil, errors.New("FBZ 资源源返回了非法授权地址协议")
	}
	return out, nil
}

// FBZResourceSourceAuthPoll polls OAuth completion for a sessionId and optional slotId.
func (c *HTTPClient) FBZResourceSourceAuthPoll(ctx context.Context, pluginID, sessionID, slotID string) (*FBZResourceSourceAuthPollResult, error) {
	pid, err := resolveFBZResourceSourcePluginID(pluginID)
	if err != nil {
		return nil, err
	}
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return nil, fmt.Errorf("%w: sessionId 不能为空", ErrInvalidArgument)
	}
	slotID = strings.TrimSpace(slotID)
	if slotID != "" && !ValidFBZResourceSlotID(slotID) {
		return nil, fmt.Errorf("%w: FBZ 资源源槽位 ID 格式无效", ErrInvalidArgument)
	}
	path := fbzResourceSourceBasePath + "/" + url.PathEscape(pid) + "/auth/poll"
	reqBody := struct {
		SessionID string `json:"sessionId"`
		SlotID    string `json:"slotId,omitempty"`
	}{SessionID: sessionID, SlotID: slotID}
	raw, err := c.fbzResourceSourceCall(ctx, http.MethodPost, path, reqBody, fbzResourceSourceDefaultTimeout)
	if err != nil {
		return nil, err
	}
	if err := c.checkFBZEnvelopeOK(raw); err != nil {
		return nil, err
	}
	var env map[string]any
	if json.Unmarshal(raw, &env) != nil || env == nil {
		return nil, errors.New("FBZ 资源源授权轮询响应格式无效")
	}
	src := env
	if d, ok := env["data"].(map[string]any); ok && d != nil {
		src = d
	}
	out := &FBZResourceSourceAuthPollResult{
		Status:  fbzFirstString(src, "status", "state"),
		Message: c.redactFBZResourceSourceText(fbzFirstString(src, "message", "msg", "summary")),
		Data:    nil,
	}
	if v, ok := src["completed"].(bool); ok {
		out.Completed = v
	}
	if v, ok := src["bound"].(bool); ok {
		out.Bound = v
	}
	if v, ok := src["connected"].(bool); ok {
		out.Connected = v
	}
	if !out.Completed && (out.Bound || out.Connected || strings.EqualFold(out.Status, "authorized") || strings.EqualFold(out.Status, "bound") || strings.EqualFold(out.Status, "completed") || strings.EqualFold(out.Status, "success")) {
		out.Completed = true
	}
	return out, nil
}

// FBZResourceSourceAuthRevoke revokes OAuth binding for an optional slotId.
func (c *HTTPClient) FBZResourceSourceAuthRevoke(ctx context.Context, pluginID, slotID string) error {
	pid, err := resolveFBZResourceSourcePluginID(pluginID)
	if err != nil {
		return err
	}
	slotID = strings.TrimSpace(slotID)
	if slotID != "" && !ValidFBZResourceSlotID(slotID) {
		return fmt.Errorf("%w: FBZ 资源源槽位 ID 格式无效", ErrInvalidArgument)
	}
	path := fbzResourceSourceBasePath + "/" + url.PathEscape(pid) + "/auth/revoke"
	reqBody := struct {
		SlotID string `json:"slotId,omitempty"`
	}{SlotID: slotID}
	raw, err := c.fbzResourceSourceCall(ctx, http.MethodPost, path, reqBody, fbzResourceSourceDefaultTimeout)
	if err != nil {
		return err
	}
	return c.checkFBZEnvelopeOK(raw)
}

func (c *HTTPClient) redactFBZAny(v any) any {
	switch val := v.(type) {
	case string:
		return c.redactFBZResourceSourceText(val)
	case []any:
		for i := range val {
			val[i] = c.redactFBZAny(val[i])
		}
		return val
	case map[string]any:
		for k, item := range val {
			val[k] = c.redactFBZAny(item)
		}
		return val
	default:
		return v
	}
}

func (c *HTTPClient) redactFBZStorageRoutingResponse(res *FBZStorageRoutingResponse) {
	if res == nil {
		return
	}
	for k, ch := range res.Config.Channels {
		ch.AccountName = c.redactFBZResourceSourceText(ch.AccountName)
		ch.MovieDirName = c.redactFBZResourceSourceText(ch.MovieDirName)
		ch.TVDirName = c.redactFBZResourceSourceText(ch.TVDirName)
		res.Config.Channels[k] = ch
	}
	for i := range res.MonitorHints {
		res.MonitorHints[i] = c.redactFBZAny(res.MonitorHints[i])
	}
}

// FBZResourceSourceGetStorageRouting retrieves FBZ v0.2.70+ default storage routing (inbox mode) config.
func (c *HTTPClient) FBZResourceSourceGetStorageRouting(ctx context.Context) (*FBZStorageRoutingResponse, error) {
	raw, err := c.fbzResourceSourceCall(ctx, http.MethodGet, fbzResourceSourceBasePath+"/storage-routing", nil, fbzResourceSourceDefaultTimeout)
	if err != nil {
		return nil, err
	}
	var res FBZStorageRoutingResponse
	if json.Unmarshal(raw, &res) != nil {
		return nil, errors.New("FBZ 存储路由配置格式无效")
	}
	if res.Config.Channels == nil {
		res.Config.Channels = map[string]FBZStorageRoutingChannel{}
	}
	if res.MonitorHints == nil {
		res.MonitorHints = []any{}
	}
	c.redactFBZStorageRoutingResponse(&res)
	return &res, nil
}

// FBZResourceSourceUpdateStorageRouting updates FBZ v0.2.70+ default storage routing config.
func (c *HTTPClient) FBZResourceSourceUpdateStorageRouting(ctx context.Context, cfg FBZStorageRoutingConfig) (*FBZStorageRoutingResponse, error) {
	raw, err := c.fbzResourceSourceCall(ctx, http.MethodPut, fbzResourceSourceBasePath+"/storage-routing", cfg, fbzResourceSourceDefaultTimeout)
	if err != nil {
		return nil, err
	}
	if err := c.checkFBZEnvelopeOK(raw); err != nil {
		return nil, err
	}
	var res FBZStorageRoutingResponse
	if json.Unmarshal(raw, &res) != nil {
		return nil, errors.New("FBZ 存储路由更新响应格式无效")
	}
	if res.Config.Channels == nil {
		res.Config.Channels = map[string]FBZStorageRoutingChannel{}
	}
	if res.MonitorHints == nil {
		res.MonitorHints = []any{}
	}
	c.redactFBZStorageRoutingResponse(&res)
	return &res, nil
}

// FBZResourceSourceListAccountDirs browses cloud directories for a given FBZ storage account.
func (c *HTTPClient) FBZResourceSourceListAccountDirs(ctx context.Context, refKind, accountID, parentID string) ([]FBZCloudDirEntry, error) {
	refKind = strings.TrimSpace(refKind)
	accountID = strings.TrimSpace(accountID)
	if refKind == "." || refKind == ".." || strings.Contains(refKind, "..") || !fbzResourceRefKindRe.MatchString(refKind) {
		return nil, fmt.Errorf("%w: 存储账号类型（refKind）格式无效", ErrInvalidArgument)
	}
	if !ValidFBZResourceSlotID(accountID) {
		return nil, fmt.Errorf("%w: 存储账号 ID 格式无效", ErrInvalidArgument)
	}
	path := fbzResourceSourceBasePath + "/accounts/" + url.PathEscape(refKind) + "/" + url.PathEscape(accountID) + "/dirs"
	var query url.Values
	if p := strings.TrimSpace(parentID); p != "" {
		query = url.Values{"parentId": {p}}
	}
	raw, err := c.fbzResourceSourceCallQuery(ctx, http.MethodGet, path, query, nil, fbzResourceSourceDefaultTimeout)
	if err != nil {
		return nil, err
	}
	var env struct {
		Items []FBZCloudDirEntry `json:"items"`
	}
	if json.Unmarshal(raw, &env) != nil || env.Items == nil {
		return nil, errors.New("FBZ 云盘目录列表格式无效")
	}
	for i := range env.Items {
		env.Items[i].Name = c.redactFBZResourceSourceText(env.Items[i].Name)
		env.Items[i].Path = c.redactFBZResourceSourceText(env.Items[i].Path)
	}
	return env.Items, nil
}

// FBZResourceSourceDefaultTargetDir resolves FBZ's recommended default target directory.
func (c *HTTPClient) FBZResourceSourceDefaultTargetDir(ctx context.Context, q FBZDefaultTargetDirQuery) (map[string]any, error) {
	query := url.Values{}
	if v := strings.TrimSpace(q.AccountRefKind); v != "" {
		query.Set("accountRefKind", v)
	}
	if v := strings.TrimSpace(q.AccountID); v != "" {
		query.Set("accountId", v)
	}
	if v := strings.TrimSpace(q.LibraryID); v != "" {
		query.Set("libraryId", v)
	}
	if v := strings.TrimSpace(q.SeriesID); v != "" {
		query.Set("seriesId", v)
	}
	if v := strings.TrimSpace(q.Season); v != "" {
		query.Set("season", v)
	}
	if v := strings.TrimSpace(q.SubfolderName); v != "" {
		query.Set("subfolderName", v)
	}
	raw, err := c.fbzResourceSourceCallQuery(ctx, http.MethodGet, fbzResourceSourceBasePath+"/default-target-dir", query, nil, fbzResourceSourceDefaultTimeout)
	if err != nil {
		return nil, err
	}
	var env struct {
		Data map[string]any `json:"data"`
	}
	if json.Unmarshal(raw, &env) != nil || env.Data == nil {
		return nil, errors.New("FBZ 默认目标目录响应格式无效")
	}
	return env.Data, nil
}

// FBZResourceSourcePreviewFiles previews files in an HDHive resource at 0 points cost (timeout 35s).
func (c *HTTPClient) FBZResourceSourcePreviewFiles(ctx context.Context, pluginID, slug string, refresh bool, missingEpisodes []string) (*FBZResourceSourcePreviewFilesResult, error) {
	pid, err := resolveFBZResourceSourcePluginID(pluginID)
	if err != nil {
		return nil, err
	}
	slug = strings.TrimSpace(slug)
	if slug == "" {
		return nil, fmt.Errorf("%w: slug is required", ErrInvalidArgument)
	}
	path := fbzResourceSourceBasePath + "/" + url.PathEscape(pid) + "/preview-files"
	reqBody := struct {
		Slug            string   `json:"slug"`
		Refresh         bool     `json:"refresh,omitempty"`
		MissingEpisodes []string `json:"missingEpisodes,omitempty"`
	}{
		Slug:            slug,
		Refresh:         refresh,
		MissingEpisodes: missingEpisodes,
	}
	raw, err := c.fbzResourceSourceCall(ctx, http.MethodPost, path, reqBody, fbzResourceSourcePreviewTimeout)
	if err != nil {
		return nil, err
	}
	if err := c.checkFBZEnvelopeOK(raw); err != nil {
		return nil, err
	}
	var env struct {
		Data json.RawMessage `json:"data"`
	}
	if json.Unmarshal(raw, &env) != nil {
		return nil, errors.New("FBZ 资源源预览文件响应格式无效")
	}
	payload := raw
	if trimmed := strings.TrimSpace(string(env.Data)); trimmed != "" && trimmed != "null" && trimmed[0] == '{' {
		payload = env.Data
	}
	var out FBZResourceSourcePreviewFilesResult
	if err := json.Unmarshal(payload, &out); err != nil {
		return nil, errors.New("FBZ 资源源预览文件解码失败")
	}
	if out.Files == nil {
		out.Files = []FBZResourceSourcePreviewFile{}
	}
	for i := range out.Files {
		out.Files[i].Name = c.redactFBZResourceSourceText(out.Files[i].Name)
		out.Files[i].Path = c.redactFBZResourceSourceText(out.Files[i].Path)
	}
	out.Message = c.redactFBZResourceSourceText(out.Message)
	var dataMap map[string]any
	if json.Unmarshal(payload, &dataMap) == nil {
		out.Data = dataMap
	}
	if out.TotalFiles == 0 {
		out.TotalFiles = len(out.Files)
	}
	return &out, nil
}

// FBZResourceSourceSearch queries HDHive resources for a TMDB ID via FBZ.
// tmdbID is always serialized as a JSON integer (FBZ rejects strings with HTTP 422).
func (c *HTTPClient) FBZResourceSourceSearch(ctx context.Context, pluginID, mediaType string, tmdbID int64) (*FBZResourceSourceSearchResult, error) {
	pid, err := resolveFBZResourceSourcePluginID(pluginID)
	if err != nil {
		return nil, err
	}
	if tmdbID <= 0 {
		return nil, fmt.Errorf("%w: tmdbId must be a positive integer", ErrInvalidArgument)
	}
	mt := strings.ToLower(strings.TrimSpace(mediaType))
	if mt != "tv" {
		mt = "movie"
	}
	path := fbzResourceSourceBasePath + "/" + url.PathEscape(pid) + "/search"
	reqBody := struct {
		MediaType string `json:"mediaType"`
		TMDBID    int64  `json:"tmdbId"`
	}{
		MediaType: mt,
		TMDBID:    tmdbID,
	}
	raw, err := c.fbzResourceSourceCall(ctx, http.MethodPost, path, reqBody, fbzResourceSourceDefaultTimeout)
	if err != nil {
		return nil, err
	}
	if err := c.checkFBZEnvelopeOK(raw); err != nil {
		return nil, err
	}
	var env map[string]json.RawMessage
	if err := json.Unmarshal(raw, &env); err != nil || env == nil {
		return nil, errors.New("FBZ 资源源搜索响应格式无效")
	}

	var payload json.RawMessage
	if dataRaw, hasData := env["data"]; hasData {
		trimmed := strings.TrimSpace(string(dataRaw))
		if trimmed == "" || trimmed == "null" || trimmed[0] != '{' {
			return nil, errors.New("FBZ 资源源搜索响应格式无效")
		}
		payload = dataRaw
	} else {
		_, hasItems := env["items"]
		_, hasMediaType := env["mediaType"]
		_, hasMediaTypeSnake := env["media_type"]
		_, hasTMDBID := env["tmdbId"]
		_, hasTMDBIDSnake := env["tmdb_id"]
		_, hasTotal := env["total"]
		_, hasPanCounts := env["panCounts"]
		if !hasItems && !hasMediaType && !hasMediaTypeSnake && !hasTMDBID && !hasTMDBIDSnake && !hasTotal && !hasPanCounts {
			return nil, errors.New("FBZ 资源源搜索响应格式无效")
		}
		payload = raw
	}

	var result FBZResourceSourceSearchResult
	if err := json.Unmarshal(payload, &result); err != nil {
		return nil, errors.New("FBZ 资源源搜索响应格式无效")
	}
	if result.Items == nil {
		result.Items = []map[string]any{}
	}
	return &result, nil
}

// FBZResourceSourceUnlock unlocks a single HDHive resource through FBZ's native
// POST /api/resource-sources/{pluginID}/unlock endpoint and returns the resolved
// share or offline link along with any accessCode.
func (c *HTTPClient) FBZResourceSourceUnlock(ctx context.Context, pluginID, slug string) (*FBZResourceSourceUnlockResult, error) {
	pid, err := resolveFBZResourceSourcePluginID(pluginID)
	if err != nil {
		return nil, err
	}
	slug = strings.TrimSpace(slug)
	if slug == "" {
		return nil, fmt.Errorf("%w: slug is required", ErrInvalidArgument)
	}
	path := fbzResourceSourceBasePath + "/" + url.PathEscape(pid) + "/unlock"
	reqBody := struct {
		Slug string `json:"slug"`
	}{
		Slug: slug,
	}
	raw, err := c.fbzResourceSourceCall(ctx, http.MethodPost, path, reqBody, fbzResourceSourceDefaultTimeout)
	if err != nil {
		return nil, err
	}
	if err := c.checkFBZEnvelopeOK(raw); err != nil {
		return nil, err
	}
	var env map[string]any
	if err := json.Unmarshal(raw, &env); err != nil || env == nil {
		return nil, errors.New("FBZ 资源源解锁响应格式无效")
	}
	src := env
	if rawData, hasData := env["data"]; hasData {
		dataMap, ok := rawData.(map[string]any)
		if !ok || dataMap == nil {
			return nil, errors.New("FBZ 资源源解锁响应格式无效")
		}
		src = dataMap
	}
	out := &FBZResourceSourceUnlockResult{
		URL:        fbzFirstString(src, "url", "shareUrl", "share_url"),
		AccessCode: fbzFirstString(src, "accessCode", "access_code", "passcode", "password", "pwd"),
		FullURL:    fbzFirstString(src, "fullUrl", "full_url"),
		PointsCost: fbzFirstInt(src, "pointsCost", "points_cost", "pointsSpent", "points_spent", "actualUnlockPoints", "actual_unlock_points"),
		Message:    c.redactFBZResourceSourceText(fbzFirstString(src, "message", "msg", "summary")),
	}
	for _, key := range []string{"urls", "links", "ed2kLinks", "ed2k_links"} {
		if rawList, ok := src[key].([]any); ok && len(rawList) > 0 {
			links := make([]string, 0, len(rawList))
			for _, entry := range rawList {
				if s, ok := entry.(string); ok && strings.TrimSpace(s) != "" {
					links = append(links, strings.TrimSpace(s))
				}
			}
			if len(links) > 0 {
				out.URLs = links
				break
			}
		}
	}
	if out.URL == "" && out.FullURL == "" && len(out.URLs) > 0 {
		out.URL = out.URLs[0]
		out.FullURL = out.URLs[0]
	}
	if out.Message == "" {
		out.Message = c.redactFBZResourceSourceText(fbzFirstString(env, "message", "msg", "summary"))
	}
	if v, ok := src["alreadyOwned"].(bool); ok {
		out.AlreadyOwned = v
	} else if v, ok := src["already_owned"].(bool); ok {
		out.AlreadyOwned = v
	}
	if out.URL == "" && out.FullURL == "" {
		return nil, errors.New("FBZ 资源源解锁响应格式无效")
	}
	if out.URL == "" {
		out.URL = out.FullURL
	}
	if out.FullURL == "" {
		out.FullURL = out.URL
	}
	return out, nil
}

// FBZResourceSourceFulfill executes atomic unlock + transfer + FBZ scan/ingest.
func (c *HTTPClient) FBZResourceSourceFulfill(ctx context.Context, pluginID string, req FBZResourceSourceFulfillRequest) (*FBZResourceSourceFulfillResult, error) {
	pid, err := resolveFBZResourceSourcePluginID(pluginID)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(req.Slug) == "" {
		return nil, fmt.Errorf("%w: slug is required", ErrInvalidArgument)
	}
	if req.TMDBID <= 0 {
		return nil, fmt.Errorf("%w: tmdbId must be a positive integer", ErrInvalidArgument)
	}
	isInbox := strings.EqualFold(strings.TrimSpace(req.LandingMode), "inbox")
	if isInbox {
		if strings.TrimSpace(req.TargetDirID) == "" {
			return nil, fmt.Errorf("%w: targetDirId is required in inbox mode", ErrInvalidArgument)
		}
		req.TargetLibraryID = ""
	} else if strings.TrimSpace(req.TargetLibraryID) == "" {
		return nil, fmt.Errorf("%w: targetLibraryId is required", ErrInvalidArgument)
	}
	path := fbzResourceSourceBasePath + "/" + url.PathEscape(pid) + "/fulfill"
	raw, err := c.fbzResourceSourceCall(ctx, http.MethodPost, path, req, fbzResourceSourceFulfillTimeout)
	if err != nil {
		return nil, err
	}
	if err := c.checkFBZEnvelopeOK(raw); err != nil {
		return nil, err
	}
	var env map[string]any
	if json.Unmarshal(raw, &env) != nil {
		return nil, errors.New("FBZ 资源源入库响应格式无效")
	}
	out := &FBZResourceSourceFulfillResult{
		OK:      true,
		Success: true,
	}
	data, _ := env["data"].(map[string]any)
	if data != nil {
		out.Data = data
	}
	src := data
	if src == nil {
		src = env
	}
	out.Summary = c.redactFBZResourceSourceText(fbzFirstString(src, "summary", "message", "msg"))
	if out.Summary == "" {
		out.Summary = c.redactFBZResourceSourceText(fbzFirstString(env, "summary", "message", "msg"))
	}
	out.Message = out.Summary
	out.JobID = FBZID(fbzFirstID(src, "jobId", "job_id", "taskId", "task_id"))
	if out.JobID == "" {
		out.JobID = FBZID(fbzFirstID(env, "jobId", "job_id", "taskId", "task_id"))
	}
	out.DeliveryMode = fbzFirstString(src, "deliveryMode", "delivery_mode")
	if out.DeliveryMode == "" {
		out.DeliveryMode = req.DeliveryMode
	}
	out.PointsCost = fbzFirstInt(src, "pointsCost", "points_cost", "pointsSpent", "points_spent", "actualPoints", "actual_points")
	if v, ok := src["alreadyOwned"].(bool); ok {
		out.AlreadyOwned = v
	} else if v, ok := src["already_owned"].(bool); ok {
		out.AlreadyOwned = v
	}
	return out, nil
}

func fbzFirstString(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if s, ok := m[k].(string); ok && strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s)
		}
	}
	return ""
}

func fbzFirstID(m map[string]any, keys ...string) string {
	for _, k := range keys {
		switch v := m[k].(type) {
		case string:
			if strings.TrimSpace(v) != "" {
				return strings.TrimSpace(v)
			}
		case float64:
			if v > 0 {
				return fmt.Sprintf("%.0f", v)
			}
		case int:
			if v > 0 {
				return fmt.Sprintf("%d", v)
			}
		case int64:
			if v > 0 {
				return fmt.Sprintf("%d", v)
			}
		}
	}
	return ""
}

func fbzFirstInt(m map[string]any, keys ...string) int {
	for _, k := range keys {
		switch v := m[k].(type) {
		case int:
			return v
		case int64:
			return int(v)
		case float64:
			return int(v)
		}
	}
	return 0
}

// FBZInt64 decodes either a JSON integer or a numeric string into int64.
type FBZInt64 int64

func (n *FBZInt64) UnmarshalJSON(data []byte) error {
	val, err := decodeFBZFlexInt64(data)
	if err != nil {
		return err
	}
	*n = FBZInt64(val)
	return nil
}

// FBZTargetEpisode decodes FBZ targetEpisodes entries across object, string ("S01E05"), and integer forms.
type FBZTargetEpisode struct {
	Season  int `json:"seasonNumber,omitempty"`
	Episode int `json:"episodeNumber,omitempty"`
}

func (e *FBZTargetEpisode) UnmarshalJSON(data []byte) error {
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" || trimmed == "null" {
		*e = FBZTargetEpisode{}
		return nil
	}
	if trimmed[0] == '{' {
		var raw map[string]json.RawMessage
		if err := json.Unmarshal(data, &raw); err != nil {
			return err
		}
		var out FBZTargetEpisode
		if v, ok := raw["seasonNumber"]; ok {
			if n, err := decodeFBZFlexInt(v); err == nil {
				out.Season = n
			} else {
				return err
			}
		} else if v, ok := raw["season_number"]; ok {
			if n, err := decodeFBZFlexInt(v); err == nil {
				out.Season = n
			} else {
				return err
			}
		} else if v, ok := raw["season"]; ok {
			if n, err := decodeFBZFlexInt(v); err == nil {
				out.Season = n
			} else {
				return err
			}
		}
		if v, ok := raw["episodeNumber"]; ok {
			if n, err := decodeFBZFlexInt(v); err == nil {
				out.Episode = n
			} else {
				return err
			}
		} else if v, ok := raw["episode_number"]; ok {
			if n, err := decodeFBZFlexInt(v); err == nil {
				out.Episode = n
			} else {
				return err
			}
		} else if v, ok := raw["episode"]; ok {
			if n, err := decodeFBZFlexInt(v); err == nil {
				out.Episode = n
			} else {
				return err
			}
		}
		*e = out
		return nil
	}
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(data, &s); err != nil {
			return err
		}
		s = strings.TrimSpace(s)
		if s == "" {
			*e = FBZTargetEpisode{}
			return nil
		}
		if m := fbzTargetEpisodeCodeRe.FindStringSubmatch(s); len(m) == 3 {
			var seasonNum, epNum int
			_, _ = fmt.Sscanf(m[1], "%d", &seasonNum)
			_, _ = fmt.Sscanf(m[2], "%d", &epNum)
			*e = FBZTargetEpisode{Season: seasonNum, Episode: epNum}
			return nil
		}
		if n, err := decodeFBZFlexInt(data); err == nil {
			*e = FBZTargetEpisode{Episode: n}
			return nil
		}
		return fmt.Errorf("invalid FBZ target episode %q", s)
	}
	n, err := decodeFBZFlexInt(data)
	if err != nil {
		return err
	}
	*e = FBZTargetEpisode{Episode: n}
	return nil
}

// FBZResourceSubscription mirrors an item from /api/resource-sources/subscriptions.
type FBZResourceSubscription struct {
	ID                   FBZID              `json:"id"`
	PluginID             string             `json:"pluginId"`
	MediaType            string             `json:"mediaType"`
	TMDBID               FBZInt64           `json:"tmdbId"`
	SeriesID             FBZID              `json:"seriesId"`
	RequestID            FBZID              `json:"requestId"`
	Title                string             `json:"title"`
	Enabled              bool               `json:"enabled"`
	AutoUnlock           bool               `json:"autoUnlock"`
	DeliveryMode         string             `json:"deliveryMode"`
	LandingMode          string             `json:"landingMode"`
	TargetDirID          string             `json:"targetDirId"`
	TargetDirName        string             `json:"targetDirName"`
	TargetLibraryID      FBZID              `json:"targetLibraryId"`
	TargetSeasons        []int              `json:"targetSeasons"`
	TargetEpisodes       []FBZTargetEpisode `json:"targetEpisodes"`
	PreferredPanTypes    []string           `json:"preferredPanTypes"`
	CheckIntervalMinutes int                `json:"checkIntervalMinutes"`
	LastStatus           string             `json:"lastStatus"`
	LastMessage          string             `json:"lastMessage"`
	LastCheckedAt        string             `json:"lastCheckedAt"`
	NextCheckAt          string             `json:"nextCheckAt"`
	CreatedAt            string             `json:"createdAt"`
}

// FBZResourceSubscriptionPatch is the partial patch body for PATCH /api/resource-sources/subscriptions/{id}.
type FBZResourceSubscriptionPatch struct {
	Enabled    *bool `json:"enabled,omitempty"`
	AutoUnlock *bool `json:"autoUnlock,omitempty"`
}

func (c *HTTPClient) redactFBZResourceSubscription(sub *FBZResourceSubscription) {
	if sub == nil {
		return
	}
	sub.Title = c.redactFBZResourceSourceText(sub.Title)
	sub.TargetDirName = c.redactFBZResourceSourceText(sub.TargetDirName)
	sub.LastStatus = c.redactFBZResourceSourceText(sub.LastStatus)
	sub.LastMessage = c.redactFBZResourceSourceText(sub.LastMessage)
}

func (c *HTTPClient) redactFBZResourceSubscriptions(items []FBZResourceSubscription) []FBZResourceSubscription {
	if items == nil {
		return []FBZResourceSubscription{}
	}
	for i := range items {
		c.redactFBZResourceSubscription(&items[i])
	}
	return items
}

// FBZResourceSourceListSubscriptions lists FBZ native resource-source subscriptions.
func (c *HTTPClient) FBZResourceSourceListSubscriptions(ctx context.Context) ([]FBZResourceSubscription, error) {
	raw, err := c.fbzResourceSourceCall(ctx, http.MethodGet, fbzResourceSourceBasePath+"/subscriptions", nil, fbzResourceSourceDefaultTimeout)
	if err != nil {
		return nil, err
	}
	if err := c.checkFBZEnvelopeOK(raw); err != nil {
		return nil, err
	}
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return []FBZResourceSubscription{}, nil
	}
	if trimmed[0] == '[' {
		var list []FBZResourceSubscription
		if err := json.Unmarshal(raw, &list); err != nil {
			return nil, errors.New("FBZ 资源源订阅列表格式无效")
		}
		return c.redactFBZResourceSubscriptions(list), nil
	}
	var env struct {
		Items json.RawMessage `json:"items"`
		Data  json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, errors.New("FBZ 资源源订阅列表格式无效")
	}
	if len(env.Items) > 0 {
		if strings.TrimSpace(string(env.Items)) == "null" {
			return []FBZResourceSubscription{}, nil
		}
		var list []FBZResourceSubscription
		if err := json.Unmarshal(env.Items, &list); err != nil {
			return nil, errors.New("FBZ 资源源订阅列表格式无效")
		}
		return c.redactFBZResourceSubscriptions(list), nil
	}
	if t := strings.TrimSpace(string(env.Data)); t != "" && t != "null" {
		if t[0] == '[' {
			var list []FBZResourceSubscription
			if err := json.Unmarshal(env.Data, &list); err != nil {
				return nil, errors.New("FBZ 资源源订阅列表格式无效")
			}
			return c.redactFBZResourceSubscriptions(list), nil
		}
		if t[0] == '{' {
			var nested struct {
				Items json.RawMessage `json:"items"`
			}
			if err := json.Unmarshal(env.Data, &nested); err == nil && len(nested.Items) > 0 {
				if strings.TrimSpace(string(nested.Items)) == "null" {
					return []FBZResourceSubscription{}, nil
				}
				var list []FBZResourceSubscription
				if err := json.Unmarshal(nested.Items, &list); err != nil {
					return nil, errors.New("FBZ 资源源订阅列表格式无效")
				}
				return c.redactFBZResourceSubscriptions(list), nil
			}
		}
	}
	return nil, errors.New("FBZ 资源源订阅列表格式无效")
}

// FBZResourceSourcePatchSubscription updates an FBZ native resource-source subscription.
func (c *HTTPClient) FBZResourceSourcePatchSubscription(ctx context.Context, subID string, patch FBZResourceSubscriptionPatch) (*FBZResourceSubscription, error) {
	subID = strings.TrimSpace(subID)
	if !ValidFBZResourceSubscriptionID(subID) {
		return nil, fmt.Errorf("%w: FBZ 资源源订阅 ID 格式无效", ErrInvalidArgument)
	}
	path := fbzResourceSourceBasePath + "/subscriptions/" + url.PathEscape(subID)
	raw, err := c.fbzResourceSourceCall(ctx, http.MethodPatch, path, patch, fbzResourceSourceDefaultTimeout)
	if err != nil {
		return nil, err
	}
	if err := c.checkFBZEnvelopeOK(raw); err != nil {
		return nil, err
	}
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "{}" {
		return &FBZResourceSubscription{ID: FBZID(subID)}, nil
	}
	var env map[string]json.RawMessage
	if err := json.Unmarshal(raw, &env); err != nil || env == nil {
		return nil, errors.New("FBZ 资源源订阅更新响应格式无效")
	}
	payload := raw
	if itemRaw, ok := env["item"]; ok {
		if t := strings.TrimSpace(string(itemRaw)); t != "" && t != "null" && t[0] == '{' {
			payload = itemRaw
		}
	} else if dataRaw, ok := env["data"]; ok {
		if t := strings.TrimSpace(string(dataRaw)); t != "" && t != "null" && t[0] == '{' {
			var nested map[string]json.RawMessage
			if json.Unmarshal(dataRaw, &nested) == nil {
				if nestedItem, hasItem := nested["item"]; hasItem {
					if nt := strings.TrimSpace(string(nestedItem)); nt != "" && nt != "null" && nt[0] == '{' {
						payload = nestedItem
					}
				} else {
					payload = dataRaw
				}
			} else {
				payload = dataRaw
			}
		}
	}
	var out FBZResourceSubscription
	if err := json.Unmarshal(payload, &out); err != nil {
		return nil, errors.New("FBZ 资源源订阅更新响应格式无效")
	}
	if out.ID == "" {
		out.ID = FBZID(subID)
	}
	c.redactFBZResourceSubscription(&out)
	return &out, nil
}

// FBZResourceSourceDeleteSubscription deletes an FBZ native resource-source subscription.
func (c *HTTPClient) FBZResourceSourceDeleteSubscription(ctx context.Context, subID string) error {
	subID = strings.TrimSpace(subID)
	if !ValidFBZResourceSubscriptionID(subID) {
		return fmt.Errorf("%w: FBZ 资源源订阅 ID 格式无效", ErrInvalidArgument)
	}
	path := fbzResourceSourceBasePath + "/subscriptions/" + url.PathEscape(subID)
	raw, err := c.fbzResourceSourceCall(ctx, http.MethodDelete, path, nil, fbzResourceSourceDefaultTimeout)
	if err != nil {
		return err
	}
	if strings.TrimSpace(string(raw)) == "" {
		return nil
	}
	return c.checkFBZEnvelopeOK(raw)
}
