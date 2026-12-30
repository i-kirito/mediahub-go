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

	fbzResourceSourceBasePath       = "/api/resource-sources"
	fbzResourceSourceDefaultTimeout = 20 * time.Second
	fbzResourceSourceFulfillTimeout = 185 * time.Second
	fbzResourceSourceMaxBodyBytes   = 4 << 20
)

var (
	// ErrFBZInsufficientPoints indicates the FBZ resource source rejected a request
	// due to insufficient HDHive points (HTTP 402 or insufficient_points payload).
	ErrFBZInsufficientPoints = errors.New("FBZ 影巢资源源积分不足")

	fbzResourceSourcePluginIDRe = regexp.MustCompile(`^[a-zA-Z0-9._-]{1,64}$`)
	fbzHTTP402Re                = regexp.MustCompile(`(?i)\b(?:http|status)\s*402\b`)
)

// ValidFBZResourceSourcePluginID validates an FBZ resource source plugin ID.
func ValidFBZResourceSourcePluginID(pluginID string) bool {
	return fbzResourceSourcePluginIDRe.MatchString(pluginID)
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
	URL          string `json:"url"`
	AccessCode   string `json:"accessCode,omitempty"`
	FullURL      string `json:"fullUrl,omitempty"`
	AlreadyOwned bool   `json:"alreadyOwned,omitempty"`
	PointsCost   int    `json:"pointsCost,omitempty"`
	Message      string `json:"message,omitempty"`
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

// FBZResourceSourceFulfillRequest is the JSON body for POST /api/resource-sources/{pluginID}/fulfill.
type FBZResourceSourceFulfillRequest struct {
	MediaType        string   `json:"mediaType"`
	TMDBID           int64    `json:"tmdbId"`
	Title            string   `json:"title"`
	Slug             string   `json:"slug"`
	ResourceTitle    string   `json:"resourceTitle,omitempty"`
	PanType          string   `json:"panType"`
	ExpectedPoints   *int     `json:"expectedPoints,omitempty"`
	DeliveryMode     string   `json:"deliveryMode"`
	AccountRefKind   string   `json:"accountRefKind"`
	AccountID        string   `json:"accountId"`
	AccountProvider  string   `json:"accountProvider"`
	TargetLibraryID  string   `json:"targetLibraryId"`
	TargetDirID      string   `json:"targetDirId,omitempty"`
	SubfolderName    string   `json:"subfolderName,omitempty"`
	SelectedEpisodes []string `json:"selectedEpisodes,omitempty"`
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

	raw, err := root.doRawLimited(ctx, method, path, nil, body, true, fbzResourceSourceMaxBodyBytes)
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
	pid, err := resolveFBZResourceSourcePluginID(pluginID)
	if err != nil {
		return nil, err
	}
	path := fbzResourceSourceBasePath + "/" + url.PathEscape(pid) + "/auth/status"
	raw, err := c.fbzResourceSourceCall(ctx, http.MethodPost, path, struct{}{}, fbzResourceSourceDefaultTimeout)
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
	pid, err := resolveFBZResourceSourcePluginID(pluginID)
	if err != nil {
		return nil, err
	}
	path := fbzResourceSourceBasePath + "/" + url.PathEscape(pid) + "/account/me"
	raw, err := c.fbzResourceSourceCall(ctx, http.MethodPost, path, struct{}{}, fbzResourceSourceDefaultTimeout)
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
	pid, err := resolveFBZResourceSourcePluginID(pluginID)
	if err != nil {
		return nil, err
	}
	path := fbzResourceSourceBasePath + "/" + url.PathEscape(pid) + "/account/checkin"
	reqBody := struct {
		IsGambler bool `json:"isGambler"`
	}{IsGambler: isGambler}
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
	if strings.TrimSpace(req.TargetLibraryID) == "" {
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
