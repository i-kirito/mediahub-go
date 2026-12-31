package community

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"mediahub-go/internal/gateway/emby"
)

type miniAppCloud115Gateway interface {
	GetAdminUsers(ctx context.Context) ([]emby.AdminUser, error)
	GetAdminStorageAccounts(ctx context.Context) ([]emby.FBZStorageAccount, error)
	FBZUserCloud115Call(ctx context.Context, username, password, method, subPath string, payload any) (int, []byte, error)
}

// FBZBridge115Provider exposes read-only FBZ user 115 binding statuses from nono-fbz-bridge.
type FBZBridge115Provider interface {
	Configured() bool
	ListUser115Bindings(ctx context.Context) ([]emby.FBZUser115BindingRecord, error)
}

func isMiniAppCloud115ReadyStatus(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "ready", "active", "connected":
		return true
	default:
		return false
	}
}

func formatMiniAppCloud115AuthLabel(authMode string) string {
	mode := strings.TrimSpace(authMode)
	switch strings.ToLower(mode) {
	case "cookie":
		return "Cookie"
	case "openapi":
		return "OpenAPI"
	default:
		return mode
	}
}

const miniAppCloud115SummaryKeyPrefix = "miniapp_cloud115_summary:"

// miniAppCloud115Summary persists ONLY non-sensitive personal 115 status
// metadata in kv_state (NEVER cookies, passwords, or tokens).
type miniAppCloud115Summary struct {
	Bound            bool   `json:"bound"`
	Connected        bool   `json:"connected"`
	CloudUserID      string `json:"cloudUserId"`
	AuthLabel        string `json:"authLabel"`
	CookieApp        string `json:"cookieApp"`
	CachedFilesCount int    `json:"cachedFilesCount"`
	CachedTotalBytes int64  `json:"cachedTotalBytes"`
	UpdatedAt        string `json:"updatedAt"`
}

var (
	memCloud115SummaryMu sync.RWMutex
	memCloud115Summaries = map[string]miniAppCloud115Summary{}
)

var defaultMiniAppCookieApps = []map[string]string{
	{"value": "alipaymini", "label": "支付宝小程序（推荐）"},
	{"value": "wechatmini", "label": "微信小程序"},
	{"value": "tv", "label": "115 TV 端"},
	{"value": "qandroid", "label": "安卓管理端"},
	{"value": "web", "label": "网页端"},
}

func (s *Service) resolveMiniAppCloud115Gateway() miniAppCloud115Gateway {
	if s == nil {
		return nil
	}
	if gw, ok := s.botEmby.(miniAppCloud115Gateway); ok && s.botEmby.Configured() {
		return gw
	}
	if gw, ok := s.embyAdmin.(miniAppCloud115Gateway); ok && s.embyAdmin.Configured() {
		return gw
	}
	return nil
}

func normalizeCompactUUID(id string) string {
	return strings.ToLower(strings.ReplaceAll(strings.TrimSpace(id), "-", ""))
}

func miniAppCloud115SummaryKey(ident miniAppBindingInfo) string {
	if uid := normalizeCompactUUID(ident.EmbyUserID); uid != "" {
		return miniAppCloud115SummaryKeyPrefix + uid
	}
	if uname := strings.ToLower(strings.TrimSpace(ident.EmbyUsername)); uname != "" {
		return miniAppCloud115SummaryKeyPrefix + "u:" + uname
	}
	return ""
}

func (s *Service) loadMiniAppCloud115Summary(ctx context.Context, ident miniAppBindingInfo) (miniAppCloud115Summary, bool) {
	key := miniAppCloud115SummaryKey(ident)
	if key == "" {
		return miniAppCloud115Summary{}, false
	}
	if s.store.hasSQL() {
		var raw string
		err := s.store.reader.QueryRowContext(ctx, `SELECT value_json FROM kv_state WHERE key = ? LIMIT 1`, key).Scan(&raw)
		if err == nil && strings.TrimSpace(raw) != "" {
			var out miniAppCloud115Summary
			if json.Unmarshal([]byte(raw), &out) == nil {
				return out, true
			}
		}
		return miniAppCloud115Summary{}, false
	}
	memCloud115SummaryMu.RLock()
	out, ok := memCloud115Summaries[key]
	memCloud115SummaryMu.RUnlock()
	return out, ok
}

func (s *Service) saveMiniAppCloud115Summary(ctx context.Context, ident miniAppBindingInfo, sum miniAppCloud115Summary) {
	key := miniAppCloud115SummaryKey(ident)
	if key == "" {
		return
	}
	nowStr := s.nowFn().UTC().Format(time.RFC3339)
	sum.UpdatedAt = nowStr
	if !s.store.hasSQL() {
		memCloud115SummaryMu.Lock()
		memCloud115Summaries[key] = sum
		memCloud115SummaryMu.Unlock()
		return
	}
	raw, err := json.Marshal(sum)
	if err != nil {
		return
	}
	_, _ = s.store.writer.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS kv_state (key TEXT PRIMARY KEY, value_json TEXT, updated_at TEXT)`)
	_, _ = s.store.writer.ExecContext(ctx, `
		INSERT INTO kv_state (key, value_json, updated_at) VALUES (?, ?, ?)
		ON CONFLICT(key) DO UPDATE SET value_json = excluded.value_json, updated_at = excluded.updated_at`,
		key, string(raw), nowStr)
}

func summaryFromFBZRaw(raw []byte, fallbackCookieApp string) (miniAppCloud115Summary, bool) {
	var parsed map[string]any
	if len(raw) == 0 || json.Unmarshal(raw, &parsed) != nil || parsed == nil {
		return miniAppCloud115Summary{}, false
	}
	out := miniAppCloud115Summary{
		Bound:            anyToBool(parsed["bound"], false),
		Connected:        anyToBool(parsed["connected"], false),
		CloudUserID:      strings.TrimSpace(anyToString(parsed["cloudUserId"])),
		AuthLabel:        strings.TrimSpace(anyToString(parsed["authLabel"])),
		CookieApp:        strings.TrimSpace(anyToString(parsed["cookieApp"])),
		CachedFilesCount: int(anyToInt64(parsed["cachedFilesCount"])),
		CachedTotalBytes: anyToInt64(parsed["cachedTotalBytes"]),
	}
	if out.CookieApp == "" {
		out.CookieApp = strings.TrimSpace(fallbackCookieApp)
	}
	return out, true
}

func anyToInt64(v any) int64 {
	switch n := v.(type) {
	case float64:
		return int64(n)
	case int64:
		return n
	case int:
		return int64(n)
	case json.Number:
		if i, err := n.Int64(); err == nil {
			return i
		}
	}
	return 0
}

func (s *Service) buildAdminCloud115Status(ctx context.Context, gw miniAppCloud115Gateway, ident miniAppBindingInfo) map[string]any {
	out := map[string]any{
		"status":                   "success",
		"source":                   "admin_api",
		"zeroFootprint":            true,
		"bound":                    false,
		"connected":                false,
		"cloudUserId":              "",
		"authLabel":                "",
		"cookieApp":                "alipaymini",
		"defaultCookieApp":         "alipaymini",
		"cookieApps":               defaultMiniAppCookieApps,
		"playCacheQuotaGb":         0,
		"playCacheTtlMinutes":      0,
		"cachedFilesCount":         0,
		"cachedTotalBytes":         0,
		"adminAssigned":            false,
		"adminAssignedAccountName": "",
		"requirePersonalCloud115":  false,
		"exempt":                   false,
		"gateState":                "",
	}

	gateBound := false
	// Local MediaHub binding gate metadata (exempt / cached gate state)
	if s.store.hasSQL() {
		var bound, exempt int
		var gate string
		err := s.store.reader.QueryRowContext(ctx, `
			SELECT COALESCE(bound,0), COALESCE(exempt,0), COALESCE(gate_state,'')
			FROM cloud115_user_bindings WHERE user_id = ? OR lower(username) = lower(?) LIMIT 1`,
			ident.EmbyUserID, ident.EmbyUsername).Scan(&bound, &exempt, &gate)
		if err == nil {
			gateBound = bound != 0
			out["exempt"] = exempt != 0
			out["gateState"] = gate
		}
	}

	adminAssigned := false
	assignedConnected := false
	wantID := normalizeCompactUUID(ident.EmbyUserID)
	wantName := strings.ToLower(strings.TrimSpace(ident.EmbyUsername))

	if gw != nil {
		if users, err := gw.GetAdminUsers(ctx); err == nil {
			var matched *emby.AdminUser
			for i := range users {
				u := &users[i]
				if (wantID != "" && normalizeCompactUUID(u.ID) == wantID) ||
					(wantName != "" && strings.ToLower(strings.TrimSpace(u.Username)) == wantName) {
					matched = u
					break
				}
			}
			if matched != nil {
				out["requirePersonalCloud115"] = matched.RequirePersonalCloud115
				if matched.PreferredCloud115AccountID != nil && strings.TrimSpace(*matched.PreferredCloud115AccountID) != "" {
					accID := strings.TrimSpace(*matched.PreferredCloud115AccountID)
					adminAssigned = true
					assignedConnected = true
					out["bound"] = true
					out["connected"] = true
					out["adminAssigned"] = true
					if matched.PreferredCloud115AccountName != nil {
						out["adminAssignedAccountName"] = strings.TrimSpace(*matched.PreferredCloud115AccountName)
					}
					if accs, aErr := gw.GetAdminStorageAccounts(ctx); aErr == nil {
						for _, a := range accs {
							if strings.EqualFold(strings.TrimSpace(a.ID), accID) {
								out["cloudUserId"] = strings.TrimSpace(a.CloudUserID)
								out["authLabel"] = strings.TrimSpace(a.AuthLabel)
								if st := strings.ToLower(strings.TrimSpace(a.Status)); st != "" {
									assignedConnected = isMiniAppCloud115ReadyStatus(st)
									out["connected"] = assignedConnected
								}
								break
							}
						}
					}
				}
			}
		}
	}

	bridgeMatched := false
	if s.fbzBridge != nil && s.fbzBridge.Configured() {
		if rows, bErr := s.fbzBridge.ListUser115Bindings(ctx); bErr == nil {
			var bridgeRec *emby.FBZUser115BindingRecord
			for i := range rows {
				r := &rows[i]
				if (wantID != "" && normalizeCompactUUID(r.UserID) == wantID) ||
					(wantName != "" && strings.ToLower(strings.TrimSpace(r.Username)) == wantName) {
					bridgeRec = r
					break
				}
			}
			if bridgeRec != nil {
				bridgeMatched = true
				if bridgeRec.HasPersonal {
					personalStatus := strings.ToLower(strings.TrimSpace(bridgeRec.PersonalStatus))
					personalReady := isMiniAppCloud115ReadyStatus(personalStatus)
					personalExpired := personalStatus == "expired"
					if !adminAssigned {
						out["source"] = "admin_api_bridge"
						if personalReady {
							out["bound"] = true
							out["connected"] = true
						} else if personalExpired {
							out["bound"] = true
							out["connected"] = false
						} else {
							// pending or unknown non-ready state is not yet bound
							out["bound"] = false
							out["connected"] = false
						}
						if uid := strings.TrimSpace(bridgeRec.PersonalCloudUserID); uid != "" {
							out["cloudUserId"] = uid
						}
						if lbl := formatMiniAppCloud115AuthLabel(bridgeRec.PersonalAuthMode); lbl != "" {
							out["authLabel"] = lbl
						}
						if personalReady {
							if sum, ok := s.loadMiniAppCloud115Summary(ctx, ident); ok {
								if sum.CookieApp != "" {
									out["cookieApp"] = sum.CookieApp
								}
								out["cachedFilesCount"] = sum.CachedFilesCount
								out["cachedTotalBytes"] = sum.CachedTotalBytes
							}
						}
					} else if !assignedConnected && personalReady {
						// Assigned account is unhealthy, but user's personal 115 is ready.
						out["bound"] = true
						out["connected"] = true
						if uid := strings.TrimSpace(bridgeRec.PersonalCloudUserID); uid != "" {
							out["cloudUserId"] = uid
						}
						if lbl := formatMiniAppCloud115AuthLabel(bridgeRec.PersonalAuthMode); lbl != "" {
							out["authLabel"] = lbl
						}
					}
				} else if !adminAssigned {
					// Bridge authoritatively confirms no personal or assigned 115 binding:
					// do not fall back to stale kv_state or local gate cache.
					out["source"] = "admin_api_bridge"
					out["bound"] = false
					out["connected"] = false
					out["cloudUserId"] = ""
					out["authLabel"] = ""
				}
			}
		}
	}

	// If not admin-assigned and bridge did not authoritatively answer, merge
	// non-sensitive personal 115 summary persisted in kv_state so cold-start
	// without password still shows accurate UID/status.
	if !adminAssigned && !bridgeMatched {
		if sum, ok := s.loadMiniAppCloud115Summary(ctx, ident); ok {
			out["bound"] = sum.Bound
			out["connected"] = sum.Connected
			if sum.CloudUserID != "" {
				out["cloudUserId"] = sum.CloudUserID
			}
			if sum.AuthLabel != "" {
				out["authLabel"] = sum.AuthLabel
			}
			if sum.CookieApp != "" {
				out["cookieApp"] = sum.CookieApp
			}
			out["cachedFilesCount"] = sum.CachedFilesCount
			out["cachedTotalBytes"] = sum.CachedTotalBytes
		} else if gateBound {
			// Avoid misreporting bound=true, connected=false ("需重新授权") when
			// only MediaHub's binding gate knows the user is bound and no failure
			// was reported by FBZ.
			out["bound"] = true
			out["connected"] = true
		}
	}

	return out
}

func writeMiniAppCloud115UpstreamError(w http.ResponseWriter, err error) {
	var apiErr *emby.APIError
	switch {
	case errors.Is(err, emby.ErrNotConfigured):
		writeErrorJSON(w, http.StatusServiceUnavailable, "service_unavailable", "媒体服务器尚未配置")
	case errors.Is(err, emby.ErrClientBlocked):
		writeErrorJSON(w, http.StatusForbidden, "client_blocked", "FBZ 拒绝了当前客户端请求，请联系管理员检查客户端策略")
	case errors.As(err, &apiErr):
		switch apiErr.StatusCode {
		case http.StatusUnauthorized:
			// Return 400 invalid_password (matching /api/user/bot/password) so
			// clients do not confuse a wrong FBZ verification password with an
			// expired MediaHub Bearer JWT session.
			writeErrorJSON(w, http.StatusBadRequest, "invalid_password", "FBZ 登录密码不正确，请重新输入")
		case http.StatusForbidden:
			writeErrorJSON(w, http.StatusForbidden, "fbz_forbidden", "FBZ 拒绝验证（可能已达设备上限或账号受限）")
		default:
			writeErrorJSON(w, http.StatusBadGateway, "fbz_auth_failed", "FBZ 身份校验失败，请稍后重试")
		}
	default:
		writeErrorJSON(w, http.StatusBadGateway, "upstream_failed", "连接 FBZ 服务失败，请稍后重试")
	}
}

func writeMiniAppCloud115RawProxy(w http.ResponseWriter, statusCode int, raw []byte, enrich map[string]any) {
	var parsed map[string]any
	if len(raw) > 0 && json.Unmarshal(raw, &parsed) == nil && parsed != nil {
		for k, v := range enrich {
			if _, exists := parsed[k]; !exists || k == "zeroFootprint" || k == "source" {
				parsed[k] = v
			}
		}
		if statusCode >= 400 {
			if _, hasMsg := parsed["message"]; !hasMsg {
				if errStr, ok := parsed["error"].(string); ok && strings.TrimSpace(errStr) != "" {
					parsed["message"] = strings.TrimSpace(errStr)
				}
			}
		}
		writeJSON(w, statusCode, parsed)
		return
	}
	if statusCode >= 400 {
		writeErrorJSON(w, statusCode, "fbz_cloud115_error", "FBZ 115 接口响应异常，请稍后重试")
		return
	}
	out := map[string]any{"status": "success"}
	for k, v := range enrich {
		out[k] = v
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Service) handleMiniAppBotCloud115Status(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requirePrincipal(w, r)
	if !ok {
		return
	}
	gw := s.resolveMiniAppCloud115Gateway()
	if gw == nil {
		writeErrorJSON(w, http.StatusServiceUnavailable, "service_unavailable", "媒体服务器尚未配置")
		return
	}
	ctx := r.Context()
	ident := s.resolveMiniAppBindingInfo(ctx, p)
	adminStatus := s.buildAdminCloud115Status(ctx, gw, ident)

	var password string
	if r.Method == http.MethodPost {
		var body struct {
			Password string `json:"password"`
		}
		_ = decodeOptionalJSON(r, &body)
		password = body.Password
	}

	// Prefer Admin API (zero user login, zero device footprint) unless caller
	// explicitly passed password for live per-user cache/personal-account detail.
	if password == "" {
		writeJSON(w, http.StatusOK, adminStatus)
		return
	}

	statusCode, raw, err := gw.FBZUserCloud115Call(ctx, ident.EmbyUsername, password, http.MethodGet, "", nil)
	if err != nil {
		var apiErr *emby.APIError
		if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusUnauthorized {
			writeMiniAppCloud115UpstreamError(w, err)
			return
		}
		// Fallback to Admin API status (e.g. user already at 3/3 devices)
		adminStatus["fallbackReason"] = "ephemeral_auth_unavailable"
		writeJSON(w, http.StatusOK, adminStatus)
		return
	}

	if statusCode >= 200 && statusCode < 300 {
		if sum, ok := summaryFromFBZRaw(raw, ""); ok {
			s.saveMiniAppCloud115Summary(ctx, ident, sum)
		}
	}

	enrich := map[string]any{
		"source":        "fbz_live",
		"zeroFootprint": true,
		"exempt":        adminStatus["exempt"],
		"gateState":     adminStatus["gateState"],
	}
	writeMiniAppCloud115RawProxy(w, statusCode, raw, enrich)
}

func (s *Service) handleMiniAppBotCloud115Login(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requirePrincipal(w, r)
	if !ok {
		return
	}
	var body struct {
		Password  string `json:"password"`
		CookieApp string `json:"cookieApp"`
	}
	if err := decodeRequiredJSON(r, &body); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", err.Error())
		return
	}
	if body.Password == "" {
		writeErrorJSON(w, http.StatusBadRequest, "password_required", "请输入当前 FBZ 登录密码验证")
		return
	}
	gw := s.resolveMiniAppCloud115Gateway()
	if gw == nil {
		writeErrorJSON(w, http.StatusServiceUnavailable, "service_unavailable", "媒体服务器尚未配置")
		return
	}
	app := strings.TrimSpace(body.CookieApp)
	if app == "" {
		app = "alipaymini"
	}
	ident := s.resolveMiniAppBindingInfo(r.Context(), p)
	statusCode, raw, err := gw.FBZUserCloud115Call(r.Context(), ident.EmbyUsername, body.Password, http.MethodPost, "/login", map[string]string{
		"cookieApp": app,
	})
	if err != nil {
		writeMiniAppCloud115UpstreamError(w, err)
		return
	}
	writeMiniAppCloud115RawProxy(w, statusCode, raw, map[string]any{"zeroFootprint": true})
}

func (s *Service) handleMiniAppBotCloud115Poll(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requirePrincipal(w, r)
	if !ok {
		return
	}
	var body struct {
		Password  string `json:"password"`
		AttemptID string `json:"attemptId"`
	}
	if err := decodeRequiredJSON(r, &body); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", err.Error())
		return
	}
	if body.Password == "" {
		writeErrorJSON(w, http.StatusBadRequest, "password_required", "请输入当前 FBZ 登录密码验证")
		return
	}
	attemptID := strings.TrimSpace(body.AttemptID)
	if attemptID == "" {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "缺少 attemptId 参数")
		return
	}
	gw := s.resolveMiniAppCloud115Gateway()
	if gw == nil {
		writeErrorJSON(w, http.StatusServiceUnavailable, "service_unavailable", "媒体服务器尚未配置")
		return
	}
	ctx := r.Context()
	ident := s.resolveMiniAppBindingInfo(ctx, p)
	statusCode, raw, err := gw.FBZUserCloud115Call(ctx, ident.EmbyUsername, body.Password, http.MethodPost, "/poll", map[string]string{
		"attemptId": attemptID,
	})
	if err != nil {
		writeMiniAppCloud115UpstreamError(w, err)
		return
	}
	if statusCode >= 200 && statusCode < 300 {
		var parsed map[string]any
		if json.Unmarshal(raw, &parsed) == nil && anyToBool(parsed["authenticated"], false) {
			prev, _ := s.loadMiniAppCloud115Summary(ctx, ident)
			sum := miniAppCloud115Summary{
				Bound:            true,
				Connected:        true,
				CloudUserID:      firstNonEmptyStr(strings.TrimSpace(anyToString(parsed["cloudUserId"])), prev.CloudUserID),
				AuthLabel:        firstNonEmptyStr(strings.TrimSpace(anyToString(parsed["authLabel"])), prev.AuthLabel),
				CookieApp:        firstNonEmptyStr(strings.TrimSpace(anyToString(parsed["cookieApp"])), prev.CookieApp),
				CachedFilesCount: prev.CachedFilesCount,
				CachedTotalBytes: prev.CachedTotalBytes,
			}
			s.saveMiniAppCloud115Summary(ctx, ident, sum)
		}
	}
	writeMiniAppCloud115RawProxy(w, statusCode, raw, map[string]any{"zeroFootprint": true})
}

func (s *Service) handleMiniAppBotCloud115ImportCookie(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requirePrincipal(w, r)
	if !ok {
		return
	}
	var body struct {
		Password  string `json:"password"`
		Cookie    string `json:"cookie"`
		CookieApp string `json:"cookieApp"`
	}
	if err := decodeRequiredJSON(r, &body); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", err.Error())
		return
	}
	if body.Password == "" {
		writeErrorJSON(w, http.StatusBadRequest, "password_required", "请输入当前 FBZ 登录密码验证")
		return
	}
	cookie := strings.TrimSpace(body.Cookie)
	if cookie == "" {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "请粘贴有效的 115 Cookie")
		return
	}
	gw := s.resolveMiniAppCloud115Gateway()
	if gw == nil {
		writeErrorJSON(w, http.StatusServiceUnavailable, "service_unavailable", "媒体服务器尚未配置")
		return
	}
	app := strings.TrimSpace(body.CookieApp)
	if app == "" {
		app = "alipaymini"
	}
	ctx := r.Context()
	ident := s.resolveMiniAppBindingInfo(ctx, p)
	statusCode, raw, err := gw.FBZUserCloud115Call(ctx, ident.EmbyUsername, body.Password, http.MethodPost, "/import-cookie", map[string]string{
		"cookie":    cookie,
		"cookieApp": app,
	})
	if err != nil {
		writeMiniAppCloud115UpstreamError(w, err)
		return
	}
	if statusCode >= 200 && statusCode < 300 {
		sum, ok := summaryFromFBZRaw(raw, app)
		if !ok {
			sum = miniAppCloud115Summary{CookieApp: app}
		}
		sum.Bound = true
		sum.Connected = true
		if sum.CookieApp == "" {
			sum.CookieApp = app
		}
		s.saveMiniAppCloud115Summary(ctx, ident, sum)
	}
	writeMiniAppCloud115RawProxy(w, statusCode, raw, map[string]any{"zeroFootprint": true})
}

func (s *Service) handleMiniAppBotCloud115ClearCache(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requirePrincipal(w, r)
	if !ok {
		return
	}
	var body struct {
		Password string `json:"password"`
	}
	if err := decodeRequiredJSON(r, &body); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", err.Error())
		return
	}
	if body.Password == "" {
		writeErrorJSON(w, http.StatusBadRequest, "password_required", "请输入当前 FBZ 登录密码验证")
		return
	}
	gw := s.resolveMiniAppCloud115Gateway()
	if gw == nil {
		writeErrorJSON(w, http.StatusServiceUnavailable, "service_unavailable", "媒体服务器尚未配置")
		return
	}
	ctx := r.Context()
	ident := s.resolveMiniAppBindingInfo(ctx, p)
	statusCode, raw, err := gw.FBZUserCloud115Call(ctx, ident.EmbyUsername, body.Password, http.MethodPost, "/clear-cache", map[string]any{})
	if err != nil {
		writeMiniAppCloud115UpstreamError(w, err)
		return
	}
	if statusCode >= 200 && statusCode < 300 {
		if prev, ok := s.loadMiniAppCloud115Summary(ctx, ident); ok {
			prev.CachedFilesCount = 0
			prev.CachedTotalBytes = 0
			s.saveMiniAppCloud115Summary(ctx, ident, prev)
		}
	}
	writeMiniAppCloud115RawProxy(w, statusCode, raw, map[string]any{"zeroFootprint": true})
}

func (s *Service) handleMiniAppBotCloud115Disconnect(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requirePrincipal(w, r)
	if !ok {
		return
	}
	var body struct {
		Password string `json:"password"`
	}
	if err := decodeRequiredJSON(r, &body); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", err.Error())
		return
	}
	if body.Password == "" {
		writeErrorJSON(w, http.StatusBadRequest, "password_required", "请输入当前 FBZ 登录密码验证")
		return
	}
	gw := s.resolveMiniAppCloud115Gateway()
	if gw == nil {
		writeErrorJSON(w, http.StatusServiceUnavailable, "service_unavailable", "媒体服务器尚未配置")
		return
	}
	ctx := r.Context()
	ident := s.resolveMiniAppBindingInfo(ctx, p)
	statusCode, raw, err := gw.FBZUserCloud115Call(ctx, ident.EmbyUsername, body.Password, http.MethodPost, "/disconnect", map[string]any{})
	if err != nil {
		writeMiniAppCloud115UpstreamError(w, err)
		return
	}
	if statusCode >= 200 && statusCode < 300 {
		s.saveMiniAppCloud115Summary(ctx, ident, miniAppCloud115Summary{
			Bound:     false,
			Connected: false,
		})
	}
	writeMiniAppCloud115RawProxy(w, statusCode, raw, map[string]any{"zeroFootprint": true})
}
