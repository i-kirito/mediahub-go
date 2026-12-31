package plugins

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/go-chi/chi/v5"
	"mediahub-go/internal/domain/resources"
	"mediahub-go/internal/gateway/aiying"
)

const (
	aiyingID         = "aiying"
	aiyingTTL        = 15 * time.Minute
	aiyingCacheLimit = 1024
)

type aiyingRuntime struct {
	lifetime           context.Context
	stop               context.CancelFunc
	quotaMu            sync.Mutex
	quotaLoaded        bool
	mu                 sync.RWMutex
	proxy              string
	importRoot         string
	connections        aiying.GogramConnections
	engine             *aiying.Engine
	knownAuthorization atomic.Int32
	pending            *aiyingLogin
	cacheMu            sync.Mutex
	cache              map[string]aiyingCacheEntry
}

type aiyingLogin struct {
	phone     string
	challenge aiying.LoginChallenge
	expires   time.Time
}

type aiyingCacheEntry struct {
	hit     resources.TransferCandidate
	expires time.Time
}

func WithAiyingProxy(proxy string) Option {
	return func(s *Service) { s.aiying.proxy = strings.TrimSpace(proxy) }
}

func WithAiyingDataDir(dataDir string) Option {
	return func(s *Service) {
		if strings.TrimSpace(dataDir) != "" {
			if absolute, err := filepath.Abs(dataDir); err == nil {
				s.aiying.importRoot = filepath.Join(absolute, "plugin-data", "aiying", "imports")
			}
		}
	}
}

func WithAiyingConversation(open aiying.OpenConversation) Option {
	return func(s *Service) { s.aiying.engine = aiying.NewEngine(open) }
}

var aiyingDefaults = map[string]any{
	"api_id": 0, "api_hash": "", "session_string": "", "bot_username": "ayclub_bot", "proxy_url": "",
	"timeout_seconds": 45, "max_pages": 3, "min_interval_seconds": 5, "daily_quota_limit": 0,
	"allow_whole_season_for_partial": true,
}

func (s *Service) aiyingConfig(ctx context.Context) (aiying.Config, error) {
	def, err := s.GetPlugin(ctx, aiyingID)
	if err != nil {
		return aiying.Config{}, err
	}
	row, err := s.store.getRawConfig(ctx, aiyingID)
	if err != nil {
		return aiying.Config{}, err
	}
	stringValue := func(key string) string {
		value, _ := row.Config[key].(string)
		if isSensitiveField(key) || key == "proxy_url" {
			value, _ = s.cipher.decrypt(value)
		}
		return strings.TrimSpace(value)
	}
	intValue := func(key string) int {
		if n, ok := aiyingInt(row.Config[key]); ok {
			return n
		}
		return aiyingDefaults[key].(int)
	}
	bot := stringValue("bot_username")
	if bot == "" {
		bot = aiyingDefaults["bot_username"].(string)
	}
	proxy := stringValue("proxy_url")
	if proxy == "" {
		proxy = s.aiying.proxy
	}
	allow, ok := row.Config["allow_whole_season_for_partial"].(bool)
	if !ok {
		allow = true
	}
	return aiying.Config{
		Enabled: def.Enabled, AppID: int32(intValue("api_id")), AppHash: stringValue("api_hash"),
		Session: stringValue("session_string"), Bot: bot, Proxy: proxy, AllowPack: allow,
		Timeout:     time.Duration(intValue("timeout_seconds")) * time.Second,
		MinInterval: time.Duration(intValue("min_interval_seconds")) * time.Second,
		MaxPages:    intValue("max_pages"),
		Logger:      s.logger,
	}, nil
}

func aiyingInt(value any) (int, bool) {
	switch n := value.(type) {
	case int:
		return n, true
	case float64:
		if n >= 0 && n <= math.MaxInt32 && math.Trunc(n) == n {
			return int(n), true
		}
	}
	return 0, false
}

func (s *Service) aiyingConfigView(stored map[string]any, enabled bool) map[string]any {
	cfg := cloneMap(aiyingDefaults)
	for key, value := range sanitizeConfigMap(stored, s.cipher) {
		cfg[key] = value
	}
	for _, key := range []string{"api_hash", "session_string"} {
		present, _ := cfg["has_"+key].(bool)
		if present {
			cfg[key] = "****"
		} else {
			cfg[key] = ""
		}
	}
	cfg["has_session"], _ = cfg["has_session_string"].(bool)
	cfg["enabled"] = enabled
	cfg["daily_quota_limit"] = 0
	// A proxy URL can carry proxy credentials.
	rawProxy, _ := stored["proxy_url"].(string)
	proxy, ok := s.cipher.decrypt(rawProxy)
	if !ok || strings.Contains(proxy, "@") {
		proxy = "****"
	}
	cfg["proxy_url"] = proxy
	return cfg
}

func (s *Service) saveAiyingConfigLocked(ctx context.Context, incoming map[string]any, actor string) (PluginConfigView, error) {
	if incoming == nil {
		return PluginConfigView{}, ErrInvalidArgument
	}
	cfg, err := s.aiyingConfig(ctx)
	if err != nil {
		return PluginConfigView{}, err
	}
	values := cloneMap(incoming)
	var enabled *bool
	for key, value := range values {
		switch key {
		case "enabled":
			v, ok := value.(bool)
			if !ok {
				return PluginConfigView{}, ErrInvalidArgument
			}
			enabled = &v
			delete(values, key)
		case "daily_quota_limit":
			// Older clients may still send this field. Searches only use the remote backoff.
			values[key] = 0
		case "api_id", "timeout_seconds", "max_pages", "min_interval_seconds":
			n, ok := aiyingInt(value)
			lo, hi := 0, math.MaxInt32
			switch key {
			case "timeout_seconds":
				lo, hi = 1, 180
			case "max_pages":
				lo, hi = 1, 20
			case "min_interval_seconds":
				lo, hi = 1, 300
			case "api_id":
				cfg.AppID = int32(n)
			}
			if !ok || n < lo || n > hi {
				return PluginConfigView{}, fmt.Errorf("%w: %s 超出范围", ErrInvalidArgument, key)
			}
		case "allow_whole_season_for_partial", "clear_session_string", "clear_api_hash", "clear_secrets":
			if _, ok := value.(bool); !ok {
				return PluginConfigView{}, ErrInvalidArgument
			}
		case "api_hash", "session_string", "bot_username", "proxy_url":
			v, ok := value.(string)
			if !ok || len(v) > 2048 {
				return PluginConfigView{}, ErrInvalidArgument
			}
			v = strings.TrimSpace(v)
			if key == "bot_username" && v != "" && !aiying.ValidateBot(v) {
				return PluginConfigView{}, ErrInvalidArgument
			}
			if key == "proxy_url" && v == "****" {
				delete(values, key)
				continue
			}
			if key == "proxy_url" && !aiying.ValidateProxy(v) {
				return PluginConfigView{}, ErrInvalidArgument
			}
			values[key] = v
		default:
			delete(values, key)
		}
	}
	if raw, _ := values["session_string"].(string); !isPlaceholderValue(raw, cfg.Session) {
		v, err := aiying.ImportString(raw, cfg.AppID)
		if err != nil {
			return PluginConfigView{}, fmt.Errorf("%w: %s", ErrInvalidArgument, err)
		}
		values["session_string"] = v
	}
	proxy, replaceProxy := values["proxy_url"].(string)
	delete(values, "proxy_url")
	clearSecrets, _ := values["clear_secrets"].(bool)
	if clearSecrets {
		values["clear_api_hash"] = true
		values["clear_session_string"] = true
		proxy, replaceProxy = "", true
	}
	existing, err := s.store.getRawConfig(ctx, aiyingID)
	if err != nil {
		return PluginConfigView{}, err
	}
	merged, err := mergeAndEncryptConfigMap(existing.Config, values, s.cipher)
	if err != nil {
		return PluginConfigView{}, err
	}
	// Migrate an existing plaintext proxy on the next settings write.
	if raw, _ := existing.Config["proxy_url"].(string); !replaceProxy && raw != "" && !strings.HasPrefix(raw, encPrefix) {
		proxy, replaceProxy = raw, true
	}
	if replaceProxy {
		sealed, err := s.cipher.encrypt(proxy)
		if err != nil {
			return PluginConfigView{}, err
		}
		merged["proxy_url"] = sealed
	}
	saved, err := s.store.saveRawConfigWithState(ctx, aiyingID, merged, strings.TrimSpace(actor), enabled)
	if err != nil {
		return PluginConfigView{}, err
	}
	s.aiying.pending = nil
	s.aiying.connections.Reset()
	s.aiying.knownAuthorization.Store(0)
	s.clearAiyingCache()
	if enabled != nil {
		cfg.Enabled = *enabled
	}
	s.store.appendLog(ctx, aiyingID, "info", "configuration updated")
	return PluginConfigView{PluginID: aiyingID, Enabled: cfg.Enabled, Config: s.aiyingConfigView(saved.Config, cfg.Enabled),
		UpdatedAt: saved.UpdatedAt, UpdatedBy: saved.UpdatedBy}, nil
}

func (s *Service) clearAiyingCache() {
	s.aiying.cacheMu.Lock()
	defer s.aiying.cacheMu.Unlock()
	s.aiying.cache = nil
}

func (s *Service) CloseAiying() {
	s.aiying.stop()
	s.aiying.engine.Close()
	s.aiying.connections.Reset()
}

func (s *Service) AiyingReady(ctx context.Context) bool {
	cfg, err := s.aiyingConfig(ctx)
	return err == nil && cfg.Enabled && cfg.AppID > 0 && cfg.AppHash != "" && cfg.Session != "" && s.aiying.knownAuthorization.Load() >= 0
}

// PingAiying performs a zero-cost, side-effect-free readiness check for Aiying without
// issuing any external Telegram network requests.
func (s *Service) PingAiying(ctx context.Context) (status string, msg string, ok bool) {
	if s == nil {
		return "error", "爱影服务未初始化", false
	}
	def, err := s.GetPlugin(ctx, aiyingID)
	if err != nil {
		return "error", "读取爱影状态失败: " + err.Error(), false
	}
	if !def.Enabled {
		return "disabled", "爱影资源源未启用", false
	}
	cfg, err := s.aiyingConfig(ctx)
	if err != nil {
		return "error", "读取爱影配置失败: " + err.Error(), false
	}
	if cfg.AppID <= 0 || cfg.AppHash == "" || cfg.Session == "" {
		return "auth_required", "请先在配置面板填写 Telegram API 凭据并完成登录授权", false
	}
	if s.aiying.knownAuthorization.Load() < 0 {
		return "auth_required", "Telegram 会话已失效，请重新登录授权", false
	}
	_ = s.loadAiyingQuota(ctx)
	if _, until := s.AiyingBackoff(); !until.IsZero() && until.After(s.nowFn()) {
		return "rate_limited", "触发限流/配额退避，暂缓检索", false
	}
	return "ok", "已配置 Telegram 会话，可参与聚合检索", true
}

// AiyingBackoff returns the active search backoff for patrol notifications.
func (s *Service) AiyingBackoff() (resources.Code, time.Time) {
	if s == nil || s.aiying.engine == nil {
		return "", time.Time{}
	}
	quota, _ := s.aiying.engine.Status()
	if quota.BackoffUntil == nil {
		return "", time.Time{}
	}
	return quota.BackoffReason, *quota.BackoffUntil
}

func (s *Service) SearchAiying(ctx context.Context, q resources.Query) ([]map[string]any, error) {
	s.aiying.mu.RLock()
	defer s.aiying.mu.RUnlock()
	cfg, err := s.aiyingConfig(ctx)
	if err != nil {
		return nil, resources.Failed
	}
	if cfg.Enabled && s.aiying.knownAuthorization.Load() < 0 {
		return nil, resources.Unauthorized
	}
	if cfg.Enabled && cfg.Session != "" && cfg.AppID > 0 && cfg.AppHash != "" {
		if err = s.loadAiyingQuota(ctx); err != nil {
			return nil, resources.Failed
		}
	}
	cfg.AllowPack = cfg.AllowPack || q.AllowPack
	rows, err := s.aiying.engine.Search(ctx, cfg, q)
	if errors.Is(err, resources.Unauthorized) {
		s.aiying.knownAuthorization.Store(-1)
		return nil, err
	}
	if err != nil && len(rows) == 0 {
		return nil, err
	}
	var backoff resources.Code
	if reason := resources.Reason(err); reason.IsThrottle() {
		backoff = reason
	}
	// A concurrent result from an earlier search cannot clear a known rejection.
	s.aiying.knownAuthorization.CompareAndSwap(0, 1)
	out := make([]map[string]any, 0, len(rows))
	offlineDry := q.Automatic && s.configBool(ctx, "cloud115", "offline_dry_run", true)
	for _, c := range rows {
		if offlineDry && c.Kind == "ed2k" {
			continue
		}
		slug, err := s.cacheAiying(q, c)
		if err != nil {
			return nil, resources.Failed
		}
		out = append(out, map[string]any{
			"title": c.Title, "name": c.Title, "slug": slug, "provider": aiyingID, "resource_kind": c.Kind,
			"source": []string{"115"}, "video_resolution": []string{c.Quality}, "share_size": c.Size, "remark": c.Scope,
			"season": c.Season, "episode_numbers": c.Episodes, "type": "115", "pan_type": "115",
			"unlock_points": 0, "is_unlocked": true, "validate_status": "valid",
			"provider_backoff": backoff,
		})
	}
	if len(out) == 0 && backoff != "" {
		return nil, backoff
	}
	return out, nil
}

func (s *Service) cacheAiying(q resources.Query, c aiying.Candidate) (string, error) {
	var random [16]byte
	if _, err := rand.Read(random[:]); err != nil {
		return "", err
	}
	slug := "aiying:" + hex.EncodeToString(random[:])
	now := s.nowFn()
	s.aiying.cacheMu.Lock()
	defer s.aiying.cacheMu.Unlock()
	if s.aiying.cache == nil {
		s.aiying.cache = make(map[string]aiyingCacheEntry)
	}
	var oldestKey string
	var oldest time.Time
	for key, entry := range s.aiying.cache {
		if !entry.expires.After(now) {
			delete(s.aiying.cache, key)
		} else if oldestKey == "" || entry.expires.Before(oldest) {
			oldestKey, oldest = key, entry.expires
		}
	}
	if len(s.aiying.cache) >= aiyingCacheLimit {
		delete(s.aiying.cache, oldestKey)
	}
	s.aiying.cache[slug] = aiyingCacheEntry{hit: resources.TransferCandidate{
		Title: c.Title, URL: c.URL, Password: c.Password, Kind: c.Kind, Query: q, Season: c.Season, Episodes: c.Episodes, Through: c.Through,
	}, expires: now.Add(aiyingTTL)}
	return slug, nil
}

func (s *Service) AiyingCandidate(slug string) (resources.TransferCandidate, bool) {
	s.aiying.cacheMu.Lock()
	defer s.aiying.cacheMu.Unlock()
	entry, ok := s.aiying.cache[slug]
	if !ok || !entry.expires.After(s.nowFn()) {
		delete(s.aiying.cache, slug)
		return resources.TransferCandidate{}, false
	}
	return entry.hit, true
}

func (s *Service) IsCloud115DryRun(ctx context.Context) bool {
	return s.dryRun || s.configBool(ctx, "cloud115", "dry_run", true)
}

func (s *Service) IsAutomaticSourceOfflineDryRun(ctx context.Context, provider string) bool {
	switch provider {
	case resources.HHKan:
		return hhkanOfflineDryRun(s.hhkanConfig(ctx))
	case resources.Aiying:
		return s.configBool(ctx, "cloud115", "offline_dry_run", true)
	default:
		return false
	}
}

func (s *Service) TransferAiying(ctx context.Context, c resources.TransferCandidate) (map[string]any, error) {
	if c.Kind != "ed2k" && c.Kind != "115" {
		return nil, resources.ErrTransferNotStarted
	}
	// Automatic share and offline transfers use the same configured library intake directory.
	cid, _, err := s.cloud115Target(ctx, c.Kind == "ed2k" && !c.Query.Automatic)
	if err != nil || (cid == "0" && !s.dryRun && !s.configBool(ctx, "cloud115", "dry_run", true)) {
		return nil, resources.ErrTransferNotStarted
	}
	if c.Query.MediaType != "" && !s.IsCloud115DryRun(ctx) {
		cid, _ = s.ResolveCloud115CategoryCID(ctx, cid, c.Query.MediaType)
	}
	var result map[string]any
	if c.Kind == "ed2k" {
		if c.Query.Automatic && s.configBool(ctx, "cloud115", "offline_dry_run", true) {
			return map[string]any{"dry_run": true}, nil
		}
		result, err = s.TransferCloud115Offline(ctx, Cloud115OfflineRequest{URL: c.URL, TargetCID: cid})
	} else {
		trReq := Cloud115TransferRequest{
			ShareURL:  c.URL,
			Passcode:  c.Password,
			TargetCID: cid,
			MediaType: c.Query.MediaType,
		}
		if c.Query.Automatic && strings.EqualFold(strings.TrimSpace(c.Query.MediaType), "tv") && c.Season > 0 && len(c.Query.Episodes) > 0 {
			trReq.TargetSeason = c.Season
			trReq.TargetEpisodes = c.Query.Episodes
		}
		result, err = s.TransferCloud115Link(ctx, trReq)
	}
	if errors.Is(err, ErrPluginDisabled) || errors.Is(err, ErrDependencyNotConfigured) || errors.Is(err, ErrInvalidArgument) {
		return nil, resources.ErrTransferNotStarted
	}
	return result, err
}

func (s *Service) mountAiyingRoutes(r chi.Router) {
	r.Get("/api/plugins/aiying/status", s.handleAiyingStatus)
	r.Post("/api/plugins/aiying/send_code", s.handleAiyingLogin("send_code"))
	r.Post("/api/plugins/aiying/verify_code", s.handleAiyingLogin("verify_code"))
	r.Post("/api/plugins/aiying/import_telethon", s.handleAiyingLogin("import_telethon"))
	r.Post("/api/plugins/aiying/logout", s.handleAiyingLogin("logout"))
	r.Post("/api/plugins/aiying/search", s.handleAiyingSearch)
	r.Post("/api/plugins/aiying/transfer", s.handleAiyingTransfer)
}

func (s *Service) handleAiyingStatus(w http.ResponseWriter, r *http.Request) {
	cfg, err := s.aiyingConfig(r.Context())
	if err != nil {
		writeDomainError(w, err)
		return
	}
	if err = s.loadAiyingQuota(r.Context()); err != nil {
		writeErrorJSON(w, http.StatusServiceUnavailable, "aiying_quota", "无法读取爱影配额")
		return
	}
	quota, active := s.aiying.engine.Status()
	authorization := "signed_out"
	if cfg.Session != "" {
		switch s.aiying.knownAuthorization.Load() {
		case 1:
			authorization = "authorized"
		case -1:
			authorization = "unauthorized"
		default:
			authorization = "session_saved"
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "success", "data": map[string]any{
		"enabled": cfg.Enabled, "has_session": cfg.Session != "", "authorization": authorization,
		"connected": active, "quota": quota, "daily_quota_limit": 0,
	}})
}

var aiyingPhone = regexp.MustCompile(`^\+[1-9][0-9]{6,14}$`)
var aiyingCode = regexp.MustCompile(`^[0-9]{4,8}$`)

func (s *Service) handleAiyingLogin(action string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Phone    string `json:"phone"`
			Code     string `json:"code"`
			Password string `json:"password"`
			Path     string `json:"path"`
			Session  string `json:"session_string"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 8192)
		if action != "logout" && decodeRequiredJSON(r, &body) != nil {
			writeErrorJSON(w, http.StatusBadRequest, "invalid_json", "请求参数格式错误")
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
		defer cancel()
		stop := context.AfterFunc(s.aiying.lifetime, cancel)
		defer stop()
		if action == "logout" {
			s.aiying.engine.Cancel()
		}
		s.aiying.mu.Lock()
		defer s.aiying.mu.Unlock()
		cfg, err := s.aiyingConfig(ctx)
		if err != nil {
			writeDomainError(w, err)
			return
		}
		var session string
		switch action {
		case "logout":
			s.aiying.pending = nil
			_, err = s.saveAiyingConfigLocked(ctx, map[string]any{"clear_session_string": true}, "admin")
		case "import_telethon":
			if (body.Path == "") == (body.Session == "") {
				err = aiying.ErrSession
			} else if body.Path != "" {
				session, err = aiying.ImportSQLite(ctx, s.aiying.importRoot, body.Path, cfg.AppID)
			} else {
				session, err = aiying.ImportString(body.Session, cfg.AppID)
			}
		case "send_code":
			if !cfg.Enabled || !s.cipher.hasKey || !aiyingPhone.MatchString(body.Phone) {
				err = ErrInvalidArgument
				break
			}
			s.aiying.pending = nil
			var pending aiying.LoginChallenge
			pending, err = aiying.SendCode(ctx, cfg, body.Phone)
			if err == nil {
				s.aiying.pending = &aiyingLogin{phone: body.Phone, challenge: pending, expires: s.nowFn().Add(5 * time.Minute)}
			}
		case "verify_code":
			pending := s.aiying.pending
			if !cfg.Enabled || pending == nil || s.nowFn().After(pending.expires) || pending.phone != body.Phone ||
				!aiyingCode.MatchString(body.Code) || len(body.Password) > 512 {
				err = ErrInvalidArgument
				break
			}
			session, err = aiying.VerifyCode(ctx, cfg, body.Phone, body.Code, body.Password, &pending.challenge)
		}
		if err == nil && session != "" {
			_, err = s.saveAiyingConfigLocked(ctx, map[string]any{"session_string": session}, "admin")
			if err == nil && action == "verify_code" {
				s.aiying.knownAuthorization.Store(1)
			}
		}
		if err != nil {
			errKind := "login_failed"
			message := "爱影会话操作失败，请检查插件配置与登录信息"
			switch {
			case errors.Is(err, aiying.ErrPasswordRequired):
				errKind = "password_required"
				message = err.Error()
			case errors.Is(err, aiying.ErrSession):
				errKind = "invalid_session"
				message = err.Error()
			case errors.Is(err, ErrInvalidArgument):
				errKind = "invalid_argument"
			}
			if s.logger != nil {
				s.logger.WarnContext(r.Context(), "Aiying login action failed",
					"action", action,
					"err_kind", errKind,
				)
			}
			writeErrorJSON(w, http.StatusBadRequest, "aiying_session", message)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"status": "success"})
	}
}

func aiyingSearchErrorMessage(code resources.Code) string {
	switch code {
	case resources.Disabled:
		return "爱影插件未启用"
	case resources.Unauthorized:
		return "爱影 Telegram 会话未授权或已失效，请重新登录"
	case resources.RateLimited:
		return "爱影搜索触发限流退避，请稍后重试"
	case resources.QuotaExhausted:
		return "爱影今日搜索额度已耗尽，暂缓检索"
	case resources.MonthlyQuotaExhausted:
		return "爱影本月搜索额度已耗尽，下月恢复"
	case resources.Timeout:
		return "爱影机器人回复超时，请稍后重试"
	default:
		return "爱影搜索失败，请检查代理连通性与机器人回复"
	}
}

func (s *Service) handleAiyingSearch(w http.ResponseWriter, r *http.Request) {
	var query resources.Query
	r.Body = http.MaxBytesReader(w, r.Body, 8192)
	if err := decodeRequiredJSON(r, &query); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", "请求参数格式错误")
		return
	}
	query.Limit = min(50, max(0, query.Limit))
	started := s.nowFn()
	items, err := s.SearchAiying(r.Context(), query)
	if err != nil && !errors.Is(err, resources.NoMatch) {
		code := resources.Reason(err)
		if s.logger != nil {
			elapsedMs := s.nowFn().Sub(started).Milliseconds()
			if elapsedMs < 0 {
				elapsedMs = 0
			}
			s.logger.WarnContext(r.Context(), "Aiying search failed",
				"code", code,
				"elapsed_ms", elapsedMs,
				"media_type", strings.TrimSpace(query.MediaType),
				"has_tmdb_id", query.TMDBID > 0,
			)
		}
		writeErrorJSON(w, http.StatusBadRequest, string(code), aiyingSearchErrorMessage(code))
		return
	}
	if items == nil {
		items = []map[string]any{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "success", "success": true, "data": items, "matched_provider": aiyingID, "total": len(items)})
}

func (s *Service) handleAiyingTransfer(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Slug      string `json:"slug"`
		TargetCID string `json:"target_cid,omitempty"`
		MediaType string `json:"media_type,omitempty"`
		DryRun    *bool  `json:"dry_run,omitempty"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 8192)
	if err := decodeRequiredJSON(r, &req); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", "请求参数格式错误")
		return
	}
	slug := strings.TrimSpace(req.Slug)
	if !strings.HasPrefix(slug, "aiying:") {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "无效的爱影资源标识")
		return
	}
	candidate, ok := s.AiyingCandidate(slug)
	if !ok {
		writeErrorJSON(w, http.StatusNotFound, "candidate_expired", "搜索结果已过期，请重新搜索后再转存")
		return
	}
	if strings.TrimSpace(req.MediaType) != "" && strings.TrimSpace(candidate.Query.MediaType) == "" {
		candidate.Query.MediaType = strings.TrimSpace(req.MediaType)
	}
	targetCID := strings.TrimSpace(req.TargetCID)
	var result map[string]any
	var err error
	if targetCID != "" || req.DryRun != nil {
		if candidate.Kind == "ed2k" {
			result, err = s.TransferCloud115Offline(r.Context(), Cloud115OfflineRequest{
				URL:       candidate.URL,
				TargetCID: targetCID,
				MediaType: candidate.Query.MediaType,
				DryRun:    req.DryRun,
			})
		} else {
			result, err = s.TransferCloud115Link(r.Context(), Cloud115TransferRequest{
				ShareURL:  candidate.URL,
				Passcode:  candidate.Password,
				TargetCID: targetCID,
				MediaType: candidate.Query.MediaType,
				DryRun:    req.DryRun,
			})
		}
	} else {
		result, err = s.TransferAiying(r.Context(), candidate)
	}
	if err != nil {
		if errors.Is(err, resources.ErrTransferNotStarted) || errors.Is(err, ErrDependencyNotConfigured) {
			writeErrorJSON(w, http.StatusServiceUnavailable, "transfer_unavailable", "115 网盘未启用或未配置默认转存目录，请先在「115 网盘转存」插件中完成配置")
			return
		}
		writeDomainError(w, err)
		return
	}
	isDry, _ := result["dry_run"].(bool)
	msg := "已提交 115 转存任务"
	if candidate.Kind == "ed2k" {
		msg = "已提交 115 离线下载任务"
	}
	if isDry {
		msg += "（Dry-Run 演练预览，未实际写入）"
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"success": true,
		"kind":    candidate.Kind,
		"dry_run": isDry,
		"data":    result,
		"message": msg,
	})
}

func (s *Service) loadAiyingQuota(ctx context.Context) error {
	if s.store.reader == nil {
		return nil
	}
	s.aiying.quotaMu.Lock()
	defer s.aiying.quotaMu.Unlock()
	if s.aiying.quotaLoaded {
		return nil
	}
	if err := s.store.ensureReady(ctx); err != nil {
		return err
	}
	var raw string
	var last string
	err := s.store.reader.QueryRowContext(ctx, "SELECT snapshot,last_query_at FROM plugin_aiying_quota WHERE id=1").Scan(&raw, &last)
	if errors.Is(err, sql.ErrNoRows) {
		s.aiying.quotaLoaded = true
		return nil
	}
	if err != nil {
		return err
	}
	var state aiying.Snapshot
	if err = json.Unmarshal([]byte(raw), &state); err != nil {
		return err
	}
	stamp, err := time.Parse(time.RFC3339Nano, last)
	if err != nil {
		return err
	}
	s.aiying.engine.RestoreQuota(state, stamp)
	s.aiying.quotaLoaded = true
	return nil
}

func (s *Service) recordAiyingQuota(ctx context.Context, state aiying.Snapshot, last time.Time) error {
	raw, err := json.Marshal(state)
	if err != nil {
		return err
	}
	_, err = s.store.writer.ExecContext(ctx, `
		INSERT INTO plugin_aiying_quota(id,snapshot,last_query_at) VALUES(1,?,?)
		ON CONFLICT(id) DO UPDATE SET snapshot=excluded.snapshot,last_query_at=excluded.last_query_at`,
		string(raw), last.UTC().Format(time.RFC3339Nano))
	return err
}
