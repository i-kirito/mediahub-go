package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"mediahub-go/internal/domain/plugins"
	"mediahub-go/internal/domain/resources"
	"mediahub-go/internal/platform/logx"
)

const symediaIngestPath = "/api/v1/open/ingest"

// SymediaHDHiveConfig describes one Symedia connection and optional internal login.
type SymediaHDHiveConfig struct {
	BaseURL  string
	APIKey   string
	Username string
	Password string
	Timeout  time.Duration

	loginGeneration uint64
}

// SymediaHDHiveAdapter reuses the HDHive (RE0) account owned by Symedia.
// Search and authorization use the Open API, and an optional internal login
// enables account details and checkins.
type SymediaHDHiveAdapter struct {
	configFn        func(ctx context.Context) SymediaHDHiveConfig
	logger          *logx.Logger
	loginMu         sync.Mutex // Serialize login exchanges without blocking config changes.
	authMu          sync.Mutex
	loginKey        symediaLoginKey
	loginGeneration uint64
	jwt             *symediaJWT
}

// NewSymediaHDHiveAdapter wires a config resolver. The resolver is called on
// every request so plugin settings changes take effect without a restart.
func NewSymediaHDHiveAdapter(configFn func(ctx context.Context) SymediaHDHiveConfig) *SymediaHDHiveAdapter {
	return &SymediaHDHiveAdapter{configFn: configFn}
}

// SetLogger wires diagnostics before the adapter is published to callers.
func (a *SymediaHDHiveAdapter) SetLogger(logger *logx.Logger) { a.logger = logger }

var (
	_ plugins.HDHiveClient                 = (*SymediaHDHiveAdapter)(nil)
	_ plugins.HDHive115Ingester            = (*SymediaHDHiveAdapter)(nil)
	_ plugins.HDHiveAccountProvider        = (*SymediaHDHiveAdapter)(nil)
	_ plugins.HDHiveAuthorizationProvider  = (*SymediaHDHiveAdapter)(nil)
	_ plugins.HDHiveCheckinHistoryProvider = (*SymediaHDHiveAdapter)(nil)
)

func (a *SymediaHDHiveAdapter) load(ctx context.Context) SymediaHDHiveConfig {
	if a == nil || a.configFn == nil {
		return SymediaHDHiveConfig{}
	}
	a.authMu.Lock()
	defer a.authMu.Unlock()
	cfg := a.configFn(ctx)
	cfg.BaseURL = strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	cfg.APIKey = strings.TrimSpace(cfg.APIKey)
	cfg.Username = strings.TrimSpace(cfg.Username)
	if cfg.Timeout <= 0 {
		cfg.Timeout = 10 * time.Second
	}
	if key := cfg.loginKey(); key != a.loginKey {
		a.loginKey, a.jwt = key, nil
		a.loginGeneration++
	}
	cfg.loginGeneration = a.loginGeneration
	return cfg
}

// InvalidateSymediaLogin drops the old JWT after the stored login settings change.
func (a *SymediaHDHiveAdapter) InvalidateSymediaLogin() {
	a.authMu.Lock()
	defer a.authMu.Unlock()
	a.loginKey, a.jwt = symediaLoginKey{}, nil
	a.loginGeneration++
}

func (a *SymediaHDHiveAdapter) Configured() bool {
	cfg := a.load(context.Background())
	return cfg.BaseURL != "" && cfg.APIKey != ""
}

func (a *SymediaHDHiveAdapter) Authorized(ctx context.Context) bool {
	info, err := a.openAccountInfo(ctx, a.load(ctx))
	return err == nil && info["authorized"] == true
}

func (a *SymediaHDHiveAdapter) httpClient(cfg SymediaHDHiveConfig) *http.Client {
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	return &http.Client{
		Timeout: timeout,
		// A 307 or 308 can forward API keys and login forms to another host.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

func (a *SymediaHDHiveAdapter) doJSON(ctx context.Context, cfg SymediaHDHiveConfig, method, path string, body any) (map[string]any, error) {
	out, _, err := a.doJSONResponse(ctx, cfg, method, path, body)
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (a *SymediaHDHiveAdapter) doJSONResponse(ctx context.Context, cfg SymediaHDHiveConfig, method, path string, body any) (map[string]any, int, error) {
	if cfg.BaseURL == "" || cfg.APIKey == "" {
		return nil, 0, errors.New("symedia: base url or api key is not configured")
	}
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, 0, err
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, cfg.BaseURL+path, reader)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("X-API-Key", cfg.APIKey)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := a.httpClient(cfg).Do(req)
	if err != nil {
		return nil, 0, fmt.Errorf("symedia: %s %s: %w", method, path, err)
	}
	defer resp.Body.Close()
	if path == symediaIngestPath && resp.StatusCode == http.StatusAccepted {
		return nil, resp.StatusCode, errors.New("Symedia has accepted the request without confirming the transfer")
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, resp.StatusCode, fmt.Errorf("symedia: read response: %w", err)
	}
	var out map[string]any
	if len(bytes.TrimSpace(data)) > 0 {
		if err := json.Unmarshal(data, &out); err != nil {
			if resp.StatusCode == http.StatusPaymentRequired || resources.IsInsufficientPointsText(string(data)) {
				return nil, resp.StatusCode, fmt.Errorf("symedia: %s %s: status %d: %w", method, path, resp.StatusCode, resources.ErrHDHiveInsufficientPoints)
			}
			return nil, resp.StatusCode, fmt.Errorf("symedia: decode response: %w", err)
		}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := symediaEnvelopeMessage(out)
		if msg == "" {
			msg = strings.TrimSpace(string(data))
		}
		if len(msg) > 240 {
			msg = msg[:240]
		}
		return out, resp.StatusCode, fmt.Errorf("symedia: %s %s: status %d%s", method, path, resp.StatusCode, symediaErrSuffix(msg))
	}
	if ok, present := out["ok"].(bool); present && !ok {
		msg := symediaEnvelopeMessage(out)
		if msg == "" {
			msg = "request failed"
		}
		return out, resp.StatusCode, fmt.Errorf("symedia: %s %s: %s", method, path, msg)
	}
	return out, resp.StatusCode, nil
}

func symediaErrSuffix(msg string) string {
	msg = strings.TrimSpace(msg)
	if msg == "" {
		return ""
	}
	return ": " + msg
}

func symediaEnvelopeMessage(out map[string]any) string {
	if out == nil {
		return ""
	}
	for _, key := range []string{"summary", "message", "detail", "error"} {
		if v, ok := out[key].(string); ok && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	if data, ok := out["data"].(map[string]any); ok {
		return symediaEnvelopeMessage(data)
	}
	return ""
}

func symediaData(out map[string]any) map[string]any {
	if out == nil {
		return nil
	}
	if data, ok := out["data"].(map[string]any); ok {
		return data
	}
	return out
}

func (a *SymediaHDHiveAdapter) Search(ctx context.Context, req plugins.HDHiveSearchRequest) ([]plugins.HDHiveSearchItem, error) {
	cfg := a.load(ctx)
	payload := map[string]any{
		"query":    strings.TrimSpace(req.Query),
		"target":   "hdhive",
		"strategy": "hdhive_first",
		"limit":    20,
	}
	if mediaType := strings.ToLower(strings.TrimSpace(req.MediaType)); mediaType != "" && mediaType != "all" {
		payload["media_type"] = mediaType
	}
	if tmdbID, err := strconv.Atoi(strings.TrimSpace(req.TMDBID)); err == nil && tmdbID > 0 {
		payload["tmdb_id"] = tmdbID
	}
	out, err := a.doJSON(ctx, cfg, http.MethodPost, "/api/v1/open/resources/search", payload)
	if err != nil {
		return nil, err
	}
	data := symediaData(out)
	items := symediaExtractItems(data)
	if req.TMDBID != "" {
		for i := range items {
			if strings.TrimSpace(items[i].TMDBID) == "" {
				items[i].TMDBID = strings.TrimSpace(req.TMDBID)
			}
		}
	}
	return items, nil
}

func symediaExtractItems(data map[string]any) []plugins.HDHiveSearchItem {
	if data == nil {
		return nil
	}
	var raw []any
	for _, key := range []string{"items", "resources", "results", "list", "records"} {
		if list, ok := data[key].([]any); ok {
			raw = list
			break
		}
	}
	if raw == nil {
		if list, ok := data["data"].([]any); ok {
			raw = list
		}
	}
	if raw == nil {
		return nil
	}
	items := make([]plugins.HDHiveSearchItem, 0, len(raw))
	for _, entry := range raw {
		m, ok := entry.(map[string]any)
		if !ok {
			continue
		}
		item := plugins.HDHiveSearchItem{
			Slug:        symediaFirstString(m, "slug", "resource_slug", "hdhive_slug"),
			ResourceID:  symediaFirstString(m, "resource_id", "id", "resourceId"),
			Title:       symediaFirstString(m, "title", "name", "resource_title", "video_name"),
			MediaType:   symediaFirstString(m, "media_type", "type", "mediaType"),
			TMDBID:      symediaFirstString(m, "tmdb_id", "tmdbid", "tmdb"),
			Quality:     symediaFirstString(m, "quality", "video_quality", "resolution"),
			Size:        symediaFirstString(m, "share_size", "size", "file_size", "size_text"),
			PointsCost:  symediaFirstInt(m, "unlock_points", "points_cost", "points", "score", "cost"),
			Unlocked:    symediaFirstBool(m, "is_unlocked", "unlocked", "already_unlocked"),
			SourceGroup: symediaFirstString(m, "source_group", "remark", "group", "source"),
			Raw:         m,
		}
		if item.Slug == "" {
			_, item.Slug = resources.HDHive115Resource(m, "")
		}
		if strings.TrimSpace(item.Title) == "" && strings.TrimSpace(item.Slug) == "" {
			continue
		}
		items = append(items, item)
	}
	return items
}

func symediaFirstString(m map[string]any, keys ...string) string {
	for _, key := range keys {
		switch v := m[key].(type) {
		case string:
			if strings.TrimSpace(v) != "" {
				return strings.TrimSpace(v)
			}
		case float64:
			return strconv.FormatInt(int64(v), 10)
		case int:
			return strconv.Itoa(v)
		case json.Number:
			return v.String()
		}
	}
	return ""
}

func symediaFirstInt(m map[string]any, keys ...string) int {
	for _, key := range keys {
		switch v := m[key].(type) {
		case float64:
			return int(v)
		case int:
			return v
		case json.Number:
			if n, err := v.Int64(); err == nil {
				return int(n)
			}
		case string:
			if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil {
				return n
			}
		}
	}
	return 0
}

func symediaFirstBool(m map[string]any, keys ...string) bool {
	for _, key := range keys {
		switch v := m[key].(type) {
		case bool:
			return v
		case float64:
			return v != 0
		case int:
			return v != 0
		case string:
			switch strings.ToLower(strings.TrimSpace(v)) {
			case "1", "true", "yes", "on":
				return true
			}
		}
	}
	return false
}

// openAccountInfo reads Symedia's system health snapshot and extracts the HDHive
// (RE0) authorization block. Different Symedia builds nest it under different
// keys, so the extractor accepts any hdhive/re0/影巢-related object or fields.
func (a *SymediaHDHiveAdapter) openAccountInfo(ctx context.Context, cfg SymediaHDHiveConfig) (map[string]any, error) {
	out, err := a.doJSON(ctx, cfg, http.MethodGet, "/api/v1/open/system/health", nil)
	if err != nil {
		return nil, err
	}
	data := symediaData(out)
	info := symediaExtractHDHiveInfo(data)
	if len(info) == 0 {
		summary := symediaEnvelopeMessage(out)
		if summary == "" {
			summary = "Symedia 未返回影巢授权信息"
		}
		return nil, errors.New(summary)
	}
	snapshot := map[string]any{
		"source": "symedia", "provider_label": "Symedia", "authorized": symediaInferAuthorized(info, data),
	}
	for _, key := range []string{"id", "userid", "user_id", "username", "nickname", "display_name",
		"points", "signin_days_total", "share_num", "level", "is_vip", "is_forever_vip", "is_blocked",
		"vip_expiration_date", "checked_in_today", "refresh_expires_at", "weekly_free_quota",
		"weekly_free_quota_remaining", "weekly_free_quota_unlimited", "configured", "reauth_required"} {
		copyHDHiveScalar(snapshot, key, info, key)
	}
	return snapshot, nil
}

func symediaExtractHDHiveInfo(data map[string]any) map[string]any {
	if data == nil {
		return nil
	}
	out := make(map[string]any)
	for _, key := range []string{"hdhive", "hdHive", "HDHive", "re0", "RE0", "yingchao", "影巢"} {
		if sub, ok := data[key].(map[string]any); ok {
			for k, v := range sub {
				out[k] = v
			}
		}
	}
	for k, v := range data {
		lk := strings.ToLower(k)
		if !strings.Contains(lk, "hdhive") && !strings.Contains(lk, "re0") && !strings.Contains(k, "影巢") {
			continue
		}
		if sub, ok := v.(map[string]any); ok {
			for sk, sv := range sub {
				out[sk] = sv
			}
			continue
		}
		out[k] = v
	}
	// Normalize common field aliases so the existing panel card can render them.
	normalize := func(target, source string) {
		if _, exists := out[target]; exists {
			return
		}
		if v, ok := out[source]; ok {
			out[target] = v
		}
	}
	normalize("username", "userid")
	normalize("username", "user_id")
	normalize("nickname", "display_name")
	normalize("nickname", "username")
	normalize("refresh_expires_at", "expires_at")
	normalize("points", "points_available")
	normalize("signin_days_total", "checkin_days_total")
	normalize("checked_in_today", "checkin_today")
	normalize("reauth_required", "hdhive_reauth_required")
	if meta, ok := out["user_meta"].(map[string]any); ok {
		for _, key := range []string{"points", "signin_days_total", "share_num", "checked_in_today"} {
			if out[key] == nil {
				copyHDHiveScalar(out, key, meta, key)
			}
		}
	}
	// Some Symedia builds report authorization as configured + reauth_required
	// instead of an explicit `authorized` boolean.
	for _, key := range []string{"configured", "reauth_required", "hdhive_configured"} {
		if _, exists := out[key]; exists {
			continue
		}
		if v, ok := data[key]; ok {
			out[key] = v
		}
	}
	return out
}

func symediaBoolField(m map[string]any, keys ...string) (bool, bool) {
	for _, key := range keys {
		switch v := m[key].(type) {
		case bool:
			return v, true
		case float64:
			return v != 0, true
		case int:
			return v != 0, true
		case string:
			switch strings.ToLower(strings.TrimSpace(v)) {
			case "1", "true", "yes", "on":
				return true, true
			case "0", "false", "no", "off":
				return false, true
			}
		}
	}
	return false, false
}

func symediaInferAuthorized(info, data map[string]any) bool {
	for _, m := range []map[string]any{info, data} {
		if m == nil {
			continue
		}
		reauth, hasReauth := symediaBoolField(m, "reauth_required", "hdhive_reauth_required")
		configured, hasConfigured := symediaBoolField(m, "hdhive_configured", "configured")
		if reauth || (hasConfigured && !configured) {
			return false
		}
		if hasConfigured && hasReauth {
			return configured && !reauth
		}
		if authorized, ok := symediaBoolField(m, "hdhive_authorized", "authorized", "has_hdhive"); ok {
			return authorized
		}
	}
	if len(info) > 0 {
		if id := symediaFirstString(info, "userid", "user_id", "id"); id != "" {
			return true
		}
		if name := symediaFirstString(info, "username", "nickname", "display_name"); name != "" {
			return true
		}
	}
	return false
}

func (a *SymediaHDHiveAdapter) Unlock(ctx context.Context, req plugins.HDHiveUnlockRequest) (*plugins.HDHiveUnlockOutcome, error) {
	return nil, errors.New("Symedia Open API 暂不支持按 slug 解锁，请在影巢资源中心切换回 CMS 或前往 Symedia 转存")
}

func (a *SymediaHDHiveAdapter) IngestHDHive115(ctx context.Context, resourceURL string) error {
	slug := resources.HDHive115Slug(resourceURL)
	cfg := a.load(ctx)
	if slug == "" || cfg.BaseURL == "" || cfg.APIKey == "" || ctx.Err() != nil {
		return resources.ErrTransferNotStarted
	}
	text := "https://re0.me/resource/115/" + slug
	out, status, err := a.doJSONResponse(ctx, cfg, http.MethodPost, symediaIngestPath, map[string]string{"text": text})
	confirmed, receiptFailed := symediaIngestReceipt(out, false)
	insufficientSignal := symediaIsInsufficientPoints(status, out, err)
	hasFailureSignal := err != nil || (out["ok"] != true && out["success"] != true) || receiptFailed || insufficientSignal
	hasSubmissionEvidence := confirmed || symediaIngestHasSubmissionEvidence(out, 0)
	if hasFailureSignal || !confirmed {
		if insufficientSignal && !hasSubmissionEvidence {
			return resources.ErrHDHiveInsufficientPoints
		}
		if status == http.StatusOK && (!confirmed || hasFailureSignal) && a.logger != nil {
			a.logUnconfirmedIngest(ctx, cfg, out)
		}
		// An HTTP error, conflicting receipt, or incomplete receipt may follow an unlock.
		// Preserve the caller's reservation, and keep upstream payloads out of error messages.
		return errors.New("Symedia 未确认 115 转存成功")
	}
	return nil
}

func symediaIsInsufficientPoints(status int, out map[string]any, err error) bool {
	if status == http.StatusPaymentRequired {
		return true
	}
	if out != nil {
		return resources.IsInsufficientPointsValue(symediaSanitizeSubmittedSummary(out))
	}
	return resources.IsInsufficientPointsError(err)
}

// symediaSanitizeSubmittedSummary strips the destination folder name inside a
// strictly matched "已提交 115_share 转存到「...」" receipt template so a folder
// titled e.g. "余额不足" is not mistaken for an insufficient-points error, while
// preserving all error/code/status fields intact.
func symediaSanitizeSubmittedSummary(out map[string]any) map[string]any {
	cleaned := make(map[string]any, len(out))
	for k, v := range out {
		switch val := v.(type) {
		case string:
			if symedia115Submitted.MatchString(strings.TrimSpace(val)) {
				cleaned[k] = "已提交 115_share 转存"
				continue
			}
		case map[string]any:
			if k == "data" {
				cleaned[k] = symediaSanitizeSubmittedSummary(val)
				continue
			}
		}
		cleaned[k] = v
	}
	return cleaned
}

var symediaSubmittedHint = regexp.MustCompile(`已提交[^\r\n]{0,24}(?:转存|保存)`)

// symediaIngestHasSubmissionEvidence reports whether the response carries any
// submission or transfer evidence (such as status=submitted/transferred/processing,
// resolved_type=115_share, positive transfer counts including succeeded>0,
// target_folder, or submitted summary messages). Conflicting receipts with both
// submission evidence and an error/insufficient-points signal must return an
// unconfirmed error (manual_required), never success and never retryable
// insufficient points.
func symediaIngestHasSubmissionEvidence(value any, depth int) bool {
	if value == nil || depth > 8 {
		return false
	}
	switch v := value.(type) {
	case map[string]any:
		if strings.EqualFold(symediaFirstString(v, "resolved_type"), "115_share") {
			return true
		}
		if (depth > 0 && v["success"] == true) || v["transferred"] == true || v["succeeded"] == true || v["submitted"] == true || v["dispatched"] == true || v["accepted"] == true {
			return true
		}
		for _, key := range []string{"success_count", "saved_count", "transferred_count", "succeeded"} {
			if symediaFirstInt(v, key) > 0 {
				return true
			}
		}
		for _, key := range []string{"target_folder", "target_cid", "save_path", "file_id", "pick_code"} {
			if symediaFirstString(v, key) != "" {
				return true
			}
		}
		switch strings.ToLower(symediaFirstString(v, "status")) {
		case "submitted", "accepted", "dispatched", "queued", "processing", "pending",
			"transferred", "succeeded", "success", "已提交", "处理中", "已转存", "转存成功", "成功":
			return true
		}
		for _, key := range []string{"summary", "message", "msg", "detail"} {
			if text, ok := v[key].(string); ok && symediaTransferStageHint(text) {
				return true
			}
		}
		for _, key := range []string{"data", "raw_result", "result", "results", "items"} {
			if symediaIngestHasSubmissionEvidence(v[key], depth+1) {
				return true
			}
		}
	case []any:
		for _, item := range v {
			if symediaIngestHasSubmissionEvidence(item, depth+1) {
				return true
			}
		}
	case string:
		return symediaTransferStageHint(v)
	}
	return false
}

func symediaTransferStageHint(text string) bool {
	if confirmed, _ := symediaIngestMessageReceipt(text); confirmed {
		return true
	}
	return strings.Contains(text, "已提交 115_share") ||
		strings.Contains(text, "115转存任务") ||
		strings.Contains(text, "目标cid=") ||
		symediaSubmittedHint.MatchString(text) ||
		symediaTransferSuccess.MatchString(text)
}

func (a *SymediaHDHiveAdapter) logUnconfirmedIngest(ctx context.Context, cfg SymediaHDHiveConfig, out map[string]any) {
	data, _ := out["data"].(map[string]any)
	safe := func(value string) string {
		return logx.UpstreamExcerpt(value, 160, cfg.APIKey, cfg.Username, cfg.Password)
	}
	keys := func(fields map[string]any) []string {
		names := make([]string, 0, len(fields))
		for key := range fields {
			names = append(names, safe(key))
		}
		slices.Sort(names)
		return names[:min(len(names), 32)]
	}
	status := symediaFirstString(data, "status")
	if status == "" {
		status = symediaFirstString(out, "status")
	}
	message := symediaEnvelopeMessage(out)
	a.logger.WarnContext(ctx, "Symedia ingest returned no confirmed transfer",
		"response_keys", keys(out), "data_keys", keys(data), "status", safe(status), "message", safe(message))
}

var (
	symediaTransferSuccess = regexp.MustCompile(`(?:^|[\s，。；：:])(?:115\s*)?(?:转存|保存)成功(?:$|[\s，。；：:!！,，])`)
	symedia115Submitted    = regexp.MustCompile(`^已提交\s+115_share\s+转存到「[^「」\r\n]+」(?:（消耗\s+[0-9]+\s+积分）)?$`)
	symediaSuccessTally    = regexp.MustCompile(`成功\s*[=:：]\s*([0-9]+)`)
	symediaFailureTally    = regexp.MustCompile(`失败\s*[=:：]\s*([0-9]+)`)
	symediaNoSkips         = regexp.MustCompile(`跳过\s*[=:：]\s*0+\b`)
	symediaTransferFailure = regexp.MustCompile(`转存失败|保存失败|未(?:能|成功)?转存|转存未(?:完成|成功)|未(?:能)?(?:确认|完成).*转存|跳过|部分失败`)
)

// The Open API envelope reports request success. Require a separate transfer
// confirmation and let any explicit failure or empty result list override it.
func symediaIngestReceipt(value any, nested bool) (confirmed, failed bool) {
	switch data := value.(type) {
	case map[string]any:
		if data["ok"] == false || data["success"] == false || data["transferred"] == false || data["succeeded"] == false || data["failed"] == true ||
			data["skipped"] == true || symediaFirstInt(data, "failed_count") > 0 || symediaFirstInt(data, "failed") > 0 ||
			symediaFirstInt(data, "skipped_count") > 0 || symediaFirstString(data, "error") != "" {
			return false, true
		}
		confirmed = (nested && data["success"] == true) || data["transferred"] == true || data["succeeded"] == true
		for _, key := range []string{"success_count", "saved_count", "transferred_count", "succeeded", "count"} {
			var count float64
			switch value := data[key].(type) {
			case float64:
				count = value
			case string:
				n, err := strconv.Atoi(strings.TrimSpace(value))
				if err != nil {
					continue
				}
				count = float64(n)
			default:
				continue
			}
			if count <= 0 {
				return false, true
			}
			confirmed = confirmed || (key != "count" && count == math.Trunc(count))
		}
		switch strings.ToLower(symediaFirstString(data, "status")) {
		case "failed", "failure", "error", "partial_failure", "skipped", "pending", "queued", "processing", "submitted", "accepted", "dispatched", "失败", "跳过", "处理中", "已提交":
			return false, true
		case "success", "succeeded", "transferred", "转存成功", "已转存", "成功":
			confirmed = true
		}
		for _, key := range []string{"message", "summary", "msg", "detail"} {
			message, _ := data[key].(string)
			messageConfirmed, messageFailed := symediaIngestMessageReceipt(message)
			if messageFailed {
				return false, true
			}
			confirmed = confirmed || messageConfirmed
		}
		for _, key := range []string{"data", "raw_result", "result", "results", "items"} {
			childConfirmed, childFailed := symediaIngestReceipt(data[key], true)
			if childFailed {
				return false, true
			}
			confirmed = confirmed || childConfirmed
		}
	case []any:
		if len(data) == 0 {
			return false, true
		}
		for _, row := range data {
			childConfirmed, childFailed := symediaIngestReceipt(row, nested)
			if childFailed {
				return false, true
			}
			confirmed = confirmed || childConfirmed
		}
	case string:
		return symediaIngestMessageReceipt(data)
	}
	return confirmed, false
}

func symediaIngestMessageReceipt(message string) (confirmed, failed bool) {
	message = strings.TrimSpace(message)
	switch strings.ToLower(message) {
	case "failed", "failure", "error", "skipped":
		return false, true
	}
	if symediaTransferFailure.MatchString(symediaNoSkips.ReplaceAllString(message, "")) {
		return false, true
	}
	if match := symediaFailureTally.FindStringSubmatch(message); len(match) > 0 && strings.TrimLeft(match[1], "0") != "" {
		return false, true
	}
	if !strings.Contains(message, "转存") && !strings.Contains(message, "保存") {
		return false, false
	}
	if match := symediaSuccessTally.FindStringSubmatch(message); len(match) > 0 {
		if strings.TrimLeft(match[1], "0") == "" {
			return false, true
		}
		return true, false
	}
	return symediaTransferSuccess.MatchString(message) || symedia115Submitted.MatchString(message), false
}
