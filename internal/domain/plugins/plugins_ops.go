package plugins

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/robfig/cron/v3"

	"mediahub-go/internal/domain/resources"
	"mediahub-go/internal/platform/logx"
)

var (
	reTemplateVar    = regexp.MustCompile(`\{\{\s*([a-zA-Z0-9_]+)\s*\}\}|\{([a-zA-Z0-9_]+)\}`)
	allowedBackupExt = map[string]bool{
		".json": true,
		".csv":  true,
		".xlsx": true,
		".zip":  true,
		".bak":  true,
	}
)

// ---------------- hdhive ----------------

// GetHDHiveStatus returns runtime status and strictly redacted account/credential flags for hdhive.
func (s *Service) GetHDHiveStatus(ctx context.Context) (map[string]any, error) {
	def, err := s.GetPlugin(ctx, "hdhive")
	if err != nil {
		return nil, err
	}
	cfgView, err := s.GetPluginConfig(ctx, "hdhive")
	if err != nil {
		return nil, err
	}
	checkins, _ := s.store.listHDHiveCheckins(ctx, 10)
	unlocks, _ := s.store.listHDHiveUnlocks(ctx, 10)
	client := s.activeHDHiveClient(ctx)
	return map[string]any{
		"status":          "success",
		"plugin_id":       def.ID,
		"enabled":         def.Enabled,
		"dry_run":         s.resolveDryRun(nil) || s.configBool(ctx, "hdhive", "dry_run", true),
		"configured":      client != nil && client.Configured(),
		"authorized":      def.Enabled && hdhiveClientAuthorized(ctx, client),
		"account_source":  s.HDHiveSource(ctx),
		"config":          cfgView.Config, // already strictly sanitized (has_* + mask)
		"recent_checkins": checkins,
		"recent_unlocks":  unlocks,
	}, nil
}

// HDHiveAuthorized reports whether HDHive is enabled and has a usable
// credential. When the client is backed by the CMS credential gateway it checks
// the gateway-owned RE0 account snapshot, so CMS authorization is reused rather
// than asking admins to bind a separate local HDHive account.
func (s *Service) HDHiveAuthorized(ctx context.Context) bool {
	if s == nil {
		return false
	}
	def, err := s.GetPlugin(ctx, "hdhive")
	if err != nil || !def.Enabled {
		return false
	}
	return hdhiveClientAuthorized(ctx, s.activeHDHiveClient(ctx))
}

func hdhiveClientAuthorized(ctx context.Context, client HDHiveClient) bool {
	if client == nil || !client.Configured() {
		return false
	}
	if provider, ok := client.(HDHiveAuthorizationProvider); ok {
		return provider.Authorized(ctx)
	}
	if provider, ok := client.(HDHiveAccountProvider); ok {
		info, err := provider.AccountInfo(ctx)
		return err == nil && hdhiveAccountAuthorized(info)
	}
	return true
}

func hdhiveAccountAuthorized(info map[string]any) bool {
	if authorized, ok := info["authorized"].(bool); ok {
		return authorized
	}
	// CMS historically confirms authorization by returning an account snapshot.
	return len(info) > 0
}

// SearchHDHive searches HDHive resources through the decoupled HDHiveClient.
func (s *Service) SearchHDHive(ctx context.Context, req HDHiveSearchRequest) (map[string]any, error) {
	def, err := s.GetPlugin(ctx, "hdhive")
	if err != nil {
		return nil, err
	}
	if !def.Enabled {
		return nil, ErrPluginDisabled
	}
	return searchHDHive(ctx, s.activeHDHiveClient(ctx), req)
}

func searchHDHive(ctx context.Context, client HDHiveClient, req HDHiveSearchRequest) (map[string]any, error) {
	if strings.TrimSpace(req.Query) == "" && strings.TrimSpace(req.TMDBID) == "" {
		return nil, fmt.Errorf("%w: query or tmdb_id is required", ErrInvalidArgument)
	}
	req.Query = strings.TrimSpace(req.Query)
	req.TMDBID = strings.TrimSpace(req.TMDBID)
	if req.Page <= 0 {
		req.Page = 1
	}
	// Keyword queries must first resolve to a TMDB id. The resolver is optional so
	// direct-API clients keep their own behaviour.
	if req.TMDBID == "" {
		if resolver, ok := client.(HDHiveQueryResolver); ok {
			candidates, resolveErr := resolver.ResolveQuery(ctx, req.Query)
			if resolveErr == nil {
				switch len(candidates) {
				case 0:
					return map[string]any{"status": "success", "items": []HDHiveSearchItem{}, "resources": []any{}, "total": 0}, nil
				case 1:
					req.TMDBID = fmt.Sprintf("%d", candidates[0].ID)
					if strings.TrimSpace(req.MediaType) == "" {
						req.MediaType = candidates[0].Type
					}
				default:
					return map[string]any{"status": "multiple_tmdb", "tmdb_list": candidates, "items": []HDHiveSearchItem{}, "total": 0}, nil
				}
			}
		}
	}
	if client == nil || !client.Configured() {
		return map[string]any{
			"status":    "success",
			"items":     []HDHiveSearchItem{},
			"resources": []any{},
			"total":     0,
			"message":   "hdhive client is not configured",
		}, nil
	}
	items, err := client.Search(ctx, req)
	if err != nil {
		return nil, err
	}
	if items == nil {
		items = []HDHiveSearchItem{}
	}
	resources := make([]map[string]any, 0, len(items))
	for _, it := range items {
		if it.Raw != nil {
			resources = append(resources, it.Raw)
		}
	}
	return map[string]any{
		"status":    "success",
		"items":     items,
		"resources": resources,
		"total":     len(items),
	}, nil
}

// CheckinHDHive executes or previews a daily HDHive checkin under DryRun protection.
func (s *Service) CheckinHDHive(ctx context.Context, req HDHiveCheckinRequest) (HDHiveCheckinRecord, error) {
	def, err := s.GetPlugin(ctx, "hdhive")
	if err != nil {
		return HDHiveCheckinRecord{}, err
	}
	if !def.Enabled {
		return HDHiveCheckinRecord{}, ErrPluginDisabled
	}
	accountID := strings.TrimSpace(req.AccountID)
	if accountID == "" {
		accountID = "primary"
	}
	mode := strings.TrimSpace(req.Mode)
	if mode == "" {
		mode = s.configString(ctx, "hdhive", "checkin_mode", "normal")
	}
	dryRun := s.dryRun
	if req.DryRun != nil {
		dryRun = s.dryRun || *req.DryRun
	} else {
		dryRun = s.dryRun || s.configBool(ctx, "hdhive", "dry_run", true)
	}
	if dryRun {
		rec := HDHiveCheckinRecord{
			AccountID:   accountID,
			TriggerType: strings.TrimSpace(req.TriggerType),
			Mode:        mode,
			Status:      "dry_run",
			DryRun:      true,
			Message:     "dry_run active: upstream HDHive checkin skipped",
		}
		saved, sErr := s.store.addHDHiveCheckin(ctx, rec)
		if sErr != nil {
			return HDHiveCheckinRecord{}, sErr
		}
		s.store.appendLog(ctx, "hdhive", "info", "checkin simulated in dry_run mode")
		return saved, nil
	}
	client := s.activeHDHiveClient(ctx)
	if client == nil || !client.Configured() {
		return HDHiveCheckinRecord{}, ErrDependencyNotConfigured
	}
	outcome, err := client.Checkin(ctx, accountID, mode)
	if err != nil {
		rec := HDHiveCheckinRecord{
			AccountID: accountID,
			Mode:      mode,
			Status:    "failed",
			DryRun:    false,
			Message:   logx.RedactInlineSecrets(err.Error()),
		}
		_, _ = s.store.addHDHiveCheckin(ctx, rec)
		return HDHiveCheckinRecord{}, err
	}
	rec := HDHiveCheckinRecord{
		AccountID:    accountID,
		TriggerType:  strings.TrimSpace(req.TriggerType),
		Mode:         mode,
		PointsEarned: outcome.PointsEarned,
		Status:       "success",
		DryRun:       false,
		Message:      logx.RedactInlineSecrets(outcome.Message),
	}
	saved, err := s.store.addHDHiveCheckin(ctx, rec)
	if err != nil {
		return HDHiveCheckinRecord{}, err
	}
	s.clearHDHiveInsufficientPoints()
	s.store.appendLog(ctx, "hdhive", "info", fmt.Sprintf("checkin completed (+%d points)", outcome.PointsEarned))
	return saved, nil
}

// UnlockHDHive unlocks an HDHive resource under DryRun protection and persists the record.
func (s *Service) UnlockHDHive(ctx context.Context, req HDHiveUnlockRequest) (HDHiveUnlockRecord, error) {
	rec, _, err := s.unlockHDHive(ctx, req)
	return rec, err
}

// unlockHDHive exposes the unredacted link only to the immediate server-side transfer.
func (s *Service) unlockHDHive(ctx context.Context, req HDHiveUnlockRequest) (HDHiveUnlockRecord, string, error) {
	def, err := s.GetPlugin(ctx, "hdhive")
	if err != nil {
		return HDHiveUnlockRecord{}, "", err
	}
	if !def.Enabled {
		return HDHiveUnlockRecord{}, "", ErrPluginDisabled
	}
	req.Slug = strings.TrimSpace(req.Slug)
	if req.Slug == "" {
		return HDHiveUnlockRecord{}, "", fmt.Errorf("%w: slug is required", ErrInvalidArgument)
	}
	dryRun := s.dryRun
	if req.DryRun != nil {
		dryRun = s.dryRun || *req.DryRun
	} else {
		dryRun = s.dryRun || s.configBool(ctx, "hdhive", "dry_run", true)
	}
	if dryRun {
		rec := HDHiveUnlockRecord{
			Slug:       req.Slug,
			Title:      strings.TrimSpace(req.Title),
			ResourceID: strings.TrimSpace(req.ResourceID),
			Status:     "dry_run_preview",
			DryRun:     true,
			Detail:     map[string]any{"message": "dry_run active: points not spent"},
		}
		saved, err := s.store.addHDHiveUnlock(ctx, rec)
		return saved, "", err
	}
	client := s.activeHDHiveClient(ctx)
	if client == nil || !client.Configured() {
		return HDHiveUnlockRecord{}, "", ErrDependencyNotConfigured
	}
	out, err := client.Unlock(ctx, req)
	if err != nil {
		if resources.IsInsufficientPointsError(err) && !errors.Is(err, resources.ErrHDHiveInsufficientPoints) {
			return HDHiveUnlockRecord{}, "", fmt.Errorf("%w: %s", resources.ErrHDHiveInsufficientPoints, err.Error())
		}
		return HDHiveUnlockRecord{}, "", err
	}
	if out == nil || !out.Success {
		return HDHiveUnlockRecord{}, "", errors.New("upstream HDHive did not confirm unlock")
	}
	rec := HDHiveUnlockRecord{
		Slug:       req.Slug,
		Title:      strings.TrimSpace(req.Title),
		ResourceID: strings.TrimSpace(req.ResourceID),
		ShareURL:   logx.RedactInlineSecrets(out.ShareURL),
		PointsCost: out.PointsCost,
		Status:     "unlocked",
		DryRun:     false,
		Detail:     map[string]any{"message": logx.RedactInlineSecrets(out.Message)},
	}
	saved, err := s.store.addHDHiveUnlock(ctx, rec)
	return saved, out.ShareURL, err
}

// ListHDHiveUnlockHistory returns persisted HDHive unlock records with inline secrets scrubbed.
func (s *Service) ListHDHiveUnlockHistory(ctx context.Context, limit int) ([]HDHiveUnlockRecord, error) {
	items, err := s.store.listHDHiveUnlocks(ctx, limit)
	if err != nil {
		return nil, err
	}
	for i := range items {
		items[i].ShareURL = logx.RedactInlineSecrets(items[i].ShareURL)
		if items[i].Origin == "" {
			items[i].Origin = "panel"
		}
		if items[i].ResultData == nil && items[i].Detail != nil {
			items[i].ResultData = items[i].Detail
		}
	}
	return items, nil
}

// ListHDHiveCheckinHistory prefers the active provider's history when available.
func (s *Service) ListHDHiveCheckinHistory(ctx context.Context, limit int) ([]HDHiveCheckinRecord, error) {
	if provider, ok := s.activeHDHiveClient(ctx).(HDHiveCheckinHistoryProvider); ok {
		if items, err := provider.CheckinHistory(ctx); err == nil && items != nil {
			if limit <= 0 || limit > 200 {
				limit = 50
			}
			return items[:min(len(items), limit)], nil
		}
	}
	return s.listLocalHDHiveCheckinHistory(ctx, limit)
}

func (s *Service) listLocalHDHiveCheckinHistory(ctx context.Context, limit int) ([]HDHiveCheckinRecord, error) {
	items, err := s.store.listHDHiveCheckins(ctx, limit)
	if err != nil {
		return nil, err
	}
	for i := range items {
		items[i].PointsDelta = items[i].PointsEarned
		if items[i].CheckinDate == "" && len(items[i].CreatedAt) >= 10 {
			items[i].CheckinDate = items[i].CreatedAt[:10]
		}
		if items[i].TriggerType == "" {
			items[i].TriggerType = "manual"
		}
	}
	return items, nil
}

// ---------------- emby_restart ----------------

// GetEmbyRestartStatus returns runtime status and last restart record for emby_restart.
func (s *Service) GetEmbyRestartStatus(ctx context.Context) (map[string]any, error) {
	def, err := s.GetPlugin(ctx, "emby_restart")
	if err != nil {
		return nil, err
	}
	history, _ := s.ListEmbyRestartHistory(ctx, 10)
	var serverStatus map[string]any
	if s.embyRestarter != nil && s.embyRestarter.Configured() {
		serverStatus, _ = s.embyRestarter.GetServerStatus(ctx, s.configString(ctx, "emby_restart", "server_id", "default"))
	}
	lastRestart := ""
	if len(history) > 0 {
		lastRestart = firstNonEmpty(history[0].Time, history[0].CreatedAt)
	}
	dryRun := s.resolveDryRun(nil) || s.configBool(ctx, "emby_restart", "dry_run", true)
	cronExpr := s.configString(ctx, "emby_restart", "cron", "0 4 * * *")
	serverType := s.mediaServerType(ctx)
	serverSupported := serverType != "fbz"
	return map[string]any{
		"status":           "success",
		"success":          true,
		"plugin_id":        def.ID,
		"enabled":          def.Enabled,
		"dry_run":          dryRun,
		"cron":             cronExpr,
		"auto_cron":        s.configBool(ctx, "emby_restart", "auto_cron", false),
		"emby_configured":  s.embyRestarter != nil && s.embyRestarter.Configured(),
		"server_type":      serverType,
		"server_supported": serverSupported,
		"server_status":    serverStatus,
		"recent_history":   history,
		"data": map[string]any{
			"last_restart":     lastRestart,
			"enabled":          def.Enabled,
			"dry_run":          dryRun,
			"cron":             cronExpr,
			"emby_configured":  s.embyRestarter != nil && s.embyRestarter.Configured(),
			"server_type":      serverType,
			"server_supported": serverSupported,
		},
	}, nil
}

type embyCustomServer struct {
	Name   string
	Host   string
	APIKey string
}

func (s *Service) embyRestartCustomServers(ctx context.Context) []embyCustomServer {
	row, err := s.store.getRawConfig(ctx, "emby_restart")
	if err != nil {
		return nil
	}
	rawList, ok := row.Config["servers"].([]any)
	if !ok || len(rawList) == 0 {
		return nil
	}
	out := make([]embyCustomServer, 0, len(rawList))
	for _, elem := range rawList {
		m, ok := elem.(map[string]any)
		if !ok {
			continue
		}
		name, _ := m["name"].(string)
		host, _ := m["host"].(string)
		apiKey, _ := m["api_key"].(string)
		out = append(out, embyCustomServer{
			Name:   strings.TrimSpace(name),
			Host:   strings.TrimSpace(host),
			APIKey: strings.TrimSpace(apiKey),
		})
	}
	return out
}

func redactEmbyRestartError(msg, apiKey string) string {
	out := strings.TrimSpace(msg)
	if apiKey != "" {
		out = strings.ReplaceAll(out, apiKey, logx.RedactedValue)
		out = strings.ReplaceAll(out, url.QueryEscape(apiKey), logx.RedactedValue)
	}
	return logx.RedactInlineSecrets(out)
}

func (s *Service) restartCustomEmbyServer(ctx context.Context, srv embyCustomServer, serverID, mode string) (EmbyRestartRecord, error) {
	host := strings.TrimRight(strings.TrimSpace(srv.Host), "/")
	parsed, err := url.Parse(host)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || strings.TrimSpace(parsed.Host) == "" {
		return EmbyRestartRecord{}, fmt.Errorf("%w: 服务器 [%s] 地址无效，请填写 http:// 或 https:// 地址", ErrInvalidArgument, serverID)
	}
	apiKey := s.decryptCloud115Secret(srv.APIKey)
	if apiKey == "" {
		return EmbyRestartRecord{}, fmt.Errorf("%w: 服务器 [%s] 未配置有效的 API Key", ErrInvalidArgument, serverID)
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, host+"/System/Restart", nil)
	if err != nil {
		return EmbyRestartRecord{}, fmt.Errorf("%w: 构造重启请求失败: %s", ErrInvalidArgument, redactEmbyRestartError(err.Error(), apiKey))
	}
	httpReq.Header.Set("X-Emby-Token", apiKey)

	httpClient := s.embyRestartHTTPClient
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 10 * time.Second}
	}
	resp, err := httpClient.Do(httpReq)
	if err != nil {
		safeErr := redactEmbyRestartError(err.Error(), apiKey)
		_, _ = s.store.addEmbyRestart(ctx, EmbyRestartRecord{
			ServerID: serverID,
			Mode:     mode,
			Success:  false,
			DryRun:   false,
			Detail:   safeErr,
		})
		return EmbyRestartRecord{}, fmt.Errorf("重启服务器 [%s] 失败: %s", serverID, safeErr)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		rawBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		detail := fmt.Sprintf("HTTP %d", resp.StatusCode)
		if snippet := redactEmbyRestartError(string(rawBody), apiKey); snippet != "" {
			detail += ": " + snippet
		}
		_, _ = s.store.addEmbyRestart(ctx, EmbyRestartRecord{
			ServerID: serverID,
			Mode:     mode,
			Success:  false,
			DryRun:   false,
			Detail:   detail,
		})
		return EmbyRestartRecord{}, fmt.Errorf("重启服务器 [%s] 失败 (%s)", serverID, detail)
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))

	rec, err := s.store.addEmbyRestart(ctx, EmbyRestartRecord{
		ServerID: serverID,
		Mode:     mode,
		Success:  true,
		DryRun:   false,
		Detail:   "restarted successfully",
	})
	if err != nil {
		return EmbyRestartRecord{}, err
	}
	s.store.appendLog(ctx, "emby_restart", "info", fmt.Sprintf("restarted custom emby server %s (mode=%s)", serverID, mode))
	return rec, nil
}

// TriggerEmbyRestart triggers or dry-run intercepts an Emby server restart.
// When DryRun is active (default or forced via WithDryRun(true)), it NEVER invokes EmbyRestarter.RestartServer
// or any external /System/Restart HTTP endpoint.
func (s *Service) TriggerEmbyRestart(ctx context.Context, req EmbyRestartTriggerRequest) (map[string]any, error) {
	def, err := s.GetPlugin(ctx, "emby_restart")
	if err != nil {
		return nil, err
	}
	if !def.Enabled {
		return nil, ErrPluginDisabled
	}
	mode := strings.TrimSpace(req.Mode)
	if mode == "" {
		mode = "manual"
	}
	dryRun := s.resolveDryRun(req.DryRun)
	servers := s.embyRestartCustomServers(ctx)

	// 1. Targeted single custom server restart via index (/restart_single).
	if req.Index != nil {
		idx := *req.Index
		if idx < 0 {
			return nil, fmt.Errorf("%w: 服务器索引 %d 无效", ErrInvalidArgument, idx)
		}
		if idx >= len(servers) {
			if !dryRun || len(servers) > 0 {
				return nil, fmt.Errorf("%w: 服务器索引 %d 超出范围", ErrInvalidArgument, idx)
			}
			// Preserve legacy dry-run compat when no custom servers are configured yet.
			serverID := "server-" + strconv.Itoa(idx)
			rec, err := s.store.addEmbyRestart(ctx, EmbyRestartRecord{
				ServerID: serverID,
				Mode:     mode,
				Success:  true,
				DryRun:   true,
				Detail:   "dry_run intercepted: production Emby restart blocked",
			})
			if err != nil {
				return nil, err
			}
			s.store.appendLog(ctx, "emby_restart", "info", fmt.Sprintf("dry_run intercepted restart for server %s", serverID))
			return map[string]any{
				"status":             "success",
				"success":            true,
				"dry_run":            true,
				"restarted":          false,
				"blocked_by_dry_run": true,
				"server_id":          serverID,
				"record":             rec,
				"message":            "dry_run 模式：已拦截生产 Emby 重启",
			}, nil
		}
		srv := servers[idx]
		serverID := srv.Name
		if serverID == "" {
			serverID = "server-" + strconv.Itoa(idx)
		}
		if dryRun {
			rec, err := s.store.addEmbyRestart(ctx, EmbyRestartRecord{
				ServerID: serverID,
				Mode:     mode,
				Success:  true,
				DryRun:   true,
				Detail:   "dry_run intercepted: production Emby restart blocked",
			})
			if err != nil {
				return nil, err
			}
			s.store.appendLog(ctx, "emby_restart", "info", fmt.Sprintf("dry_run intercepted restart for server %s", serverID))
			return map[string]any{
				"status":             "success",
				"success":            true,
				"dry_run":            true,
				"restarted":          false,
				"blocked_by_dry_run": true,
				"server_id":          serverID,
				"record":             rec,
				"message":            "dry_run 模式：已拦截生产 Emby 重启",
			}, nil
		}
		rec, err := s.restartCustomEmbyServer(ctx, srv, serverID, mode)
		if err != nil {
			return nil, err
		}
		return map[string]any{
			"status":             "success",
			"success":            true,
			"dry_run":            false,
			"restarted":          true,
			"blocked_by_dry_run": false,
			"server_id":          serverID,
			"record":             rec,
			"message":            fmt.Sprintf("服务器 [%s] 重启命令已发送", serverID),
		}, nil
	}

	// 2. Batch restart all configured custom servers when no explicit server_id was requested.
	if strings.TrimSpace(req.ServerID) == "" && len(servers) > 0 {
		if dryRun {
			records := make([]EmbyRestartRecord, 0, len(servers))
			for idx, srv := range servers {
				serverID := srv.Name
				if serverID == "" {
					serverID = "server-" + strconv.Itoa(idx)
				}
				rec, err := s.store.addEmbyRestart(ctx, EmbyRestartRecord{
					ServerID: serverID,
					Mode:     mode,
					Success:  true,
					DryRun:   true,
					Detail:   "dry_run intercepted: production Emby restart blocked",
				})
				if err != nil {
					return nil, err
				}
				records = append(records, rec)
			}
			s.store.appendLog(ctx, "emby_restart", "info", fmt.Sprintf("dry_run intercepted batch restart for %d servers", len(servers)))
			lastRec := records[len(records)-1]
			return map[string]any{
				"status":             "success",
				"success":            true,
				"dry_run":            true,
				"restarted":          false,
				"blocked_by_dry_run": true,
				"server_id":          lastRec.ServerID,
				"record":             lastRec,
				"records":            records,
				"message":            fmt.Sprintf("dry_run 模式：已拦截 %d 台生产 Emby 重启", len(servers)),
			}, nil
		}

		records := make([]EmbyRestartRecord, 0, len(servers))
		var failMsgs []string
		allInvalidArg := true
		for idx, srv := range servers {
			serverID := srv.Name
			if serverID == "" {
				serverID = "server-" + strconv.Itoa(idx)
			}
			rec, err := s.restartCustomEmbyServer(ctx, srv, serverID, mode)
			if err != nil {
				if !errors.Is(err, ErrInvalidArgument) {
					allInvalidArg = false
				}
				failMsgs = append(failMsgs, err.Error())
				continue
			}
			records = append(records, rec)
		}
		if len(failMsgs) > 0 {
			joined := strings.Join(failMsgs, "; ")
			if allInvalidArg {
				return nil, fmt.Errorf("%w: %s", ErrInvalidArgument, joined)
			}
			return nil, errors.New(joined)
		}
		lastRec := records[len(records)-1]
		return map[string]any{
			"status":             "success",
			"success":            true,
			"dry_run":            false,
			"restarted":          true,
			"blocked_by_dry_run": false,
			"restarted_count":    len(records),
			"server_id":          lastRec.ServerID,
			"record":             lastRec,
			"records":            records,
			"message":            fmt.Sprintf("已向 %d 台服务器发送重启命令", len(records)),
		}, nil
	}

	// 3. Default / explicit server_id restart via wired EmbyRestarter.
	serverID := strings.TrimSpace(req.ServerID)
	if serverID == "" {
		serverID = s.configString(ctx, "emby_restart", "server_id", "default")
	}
	if dryRun {
		rec, err := s.store.addEmbyRestart(ctx, EmbyRestartRecord{
			ServerID: serverID,
			Mode:     mode,
			Success:  true,
			DryRun:   true,
			Detail:   "dry_run intercepted: production Emby restart blocked",
		})
		if err != nil {
			return nil, err
		}
		s.store.appendLog(ctx, "emby_restart", "info", fmt.Sprintf("dry_run intercepted restart for server %s", serverID))
		return map[string]any{
			"status":             "success",
			"success":            true,
			"dry_run":            true,
			"restarted":          false,
			"blocked_by_dry_run": true,
			"server_id":          serverID,
			"record":             rec,
			"message":            "dry_run 模式：已拦截生产 Emby 重启",
		}, nil
	}

	if !dryRun && s.mediaServerType(ctx) == "fbz" && strings.EqualFold(serverID, "default") {
		return nil, fmt.Errorf("%w: 当前媒体服务器为飞牛影视 (FBZ)，不支持 Emby /System/Restart 远程重启接口", ErrInvalidArgument)
	}
	if s.embyRestarter == nil || !s.embyRestarter.Configured() {
		return nil, ErrDependencyNotConfigured
	}
	if err := s.embyRestarter.RestartServer(ctx, serverID); err != nil {
		_, _ = s.store.addEmbyRestart(ctx, EmbyRestartRecord{
			ServerID: serverID,
			Mode:     mode,
			Success:  false,
			DryRun:   false,
			Detail:   logx.RedactInlineSecrets(err.Error()),
		})
		return nil, err
	}
	rec, err := s.store.addEmbyRestart(ctx, EmbyRestartRecord{
		ServerID: serverID,
		Mode:     mode,
		Success:  true,
		DryRun:   false,
		Detail:   "restarted successfully",
	})
	if err != nil {
		return nil, err
	}
	s.store.appendLog(ctx, "emby_restart", "info", fmt.Sprintf("restarted emby server %s (mode=%s)", serverID, mode))
	return map[string]any{
		"status":             "success",
		"success":            true,
		"dry_run":            false,
		"restarted":          true,
		"blocked_by_dry_run": false,
		"server_id":          serverID,
		"record":             rec,
		"message":            "重启命令已发送",
	}, nil
}

// ListEmbyRestartHistory returns persisted Emby restart logs.
func (s *Service) ListEmbyRestartHistory(ctx context.Context, limit int) ([]EmbyRestartRecord, error) {
	items, err := s.store.listEmbyRestarts(ctx, limit)
	if err != nil {
		return nil, err
	}
	for i := range items {
		if items[i].Time == "" {
			items[i].Time = items[i].CreatedAt
		}
	}
	return items, nil
}

// ExplainCron validates a 5-field cron expression and returns its next 3 execution timestamps.
func (s *Service) ExplainCron(expr string) (map[string]any, error) {
	trimmed := strings.TrimSpace(expr)
	if trimmed == "" {
		return nil, fmt.Errorf("%w: cron expression is required", ErrInvalidArgument)
	}
	parser := cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow)
	sched, err := parser.Parse(trimmed)
	if err != nil {
		return nil, fmt.Errorf("%w: invalid cron expression: %v", ErrInvalidArgument, err)
	}
	cur := s.nowFn().UTC()
	nextRuns := make([]string, 0, 3)
	for i := 0; i < 3; i++ {
		cur = sched.Next(cur)
		nextRuns = append(nextRuns, formatSQLiteTime(cur))
	}
	return map[string]any{
		"status":      "success",
		"success":     true,
		"valid":       true,
		"cron":        trimmed,
		"description": "Cron 计划: " + trimmed,
		"next_runs":   nextRuns,
	}, nil
}

// ---------------- notify_template ----------------

func buildNotifyTemplatePreviewVars(templateKey, nowText string) map[string]string {
	isEpisode := strings.Contains(strings.ToLower(templateKey), "episode")
	title := "沙丘 2 (Dune: Part Two)"
	cardTitle := "沙丘 2 (Dune: Part Two) (2024)"
	typeCN, typeIcon, metaLine, tagsLine := "电影", "🎬", "📚 媒体库：4K 电影库", "#沙丘_2 #科幻 #冒险"
	genres, region := "科幻 / 冒险", "美国"
	episodeLine, fileLine, seriesName := "", "📦 文件：1 个", "人生切割术 (Severance)"
	if isEpisode {
		title = seriesName
		cardTitle = "人生切割术 (Severance) (2022)"
		typeCN, typeIcon = "剧集", "📺"
		metaLine = "📚 媒体库：欧美剧"
		tagsLine = "#人生切割术 #剧情 #科幻"
		genres, region = "剧情 / 科幻", "美国"
		episodeLine = "📺 S02E01-S02E03 · 本次入库 3 集"
		fileLine = "📦 文件：3 个"
	}
	return map[string]string{
		"title":             title,
		"card_title":        cardTitle,
		"series_name":       seriesName,
		"episode_info":      "S02E01 · Hello, Ms. Cobel",
		"ep_info":           "S02E01",
		"type_cn":           typeCN,
		"type_icon":         typeIcon,
		"year":              "2024",
		"rating":            "8.6",
		"library":           "4K 电影库",
		"user":              "demo_user",
		"username":          "demo_user",
		"progress":          "42%",
		"ip":                "203.0.113.10",
		"location":          "上海",
		"client":            "Infuse",
		"device":            "Apple TV",
		"time":              nowText,
		"overview":          "保罗·厄崔迪与弗雷曼人联手，在厄拉科斯展开命运之战。",
		"overview_block":    "<b>📖 简介</b>\n<blockquote expandable>保罗·厄崔迪与弗雷曼人联手，在厄拉科斯展开命运之战。</blockquote>",
		"divider_line":      "━━━━━━━━━━━━━━",
		"episode_line":      episodeLine,
		"rating_line":       "⭐ 评分：8.6 / 10",
		"genre_line":        "🎭 类型：" + genres,
		"region_line":       "🌏 地区：" + region,
		"meta_line":         metaLine,
		"quality_line":      "💿 画质：2160p H265 · CHD · 18.6 G",
		"file_line":         fileLine,
		"tags_line":         tagsLine,
		"quality":           "4K HDR10",
		"quality_icon":      "🎞️",
		"video_codec":       "HEVC",
		"audio_codec":       "Atmos",
		"resolution":        "2160p",
		"hdr":               "HDR10",
		"media_icon":        "🎬",
		"media_label":       "电影",
		"subject_with_year": "沙丘 2 (Dune: Part Two) (2024)",
		"tags":              "科幻 冒险",
		"source":            "115 网盘",
		"source_info":       "115 网盘 · 18.6 GB",
		"subtitle_info":     "内嵌中字",
		"uploader":          "demo_user",
		"remark":            "演示数据",
		"folder":            "/电影/4K",
		"count":             "1",
		"size":              "18.6 GB",
		"tmdb_id":           "693134",
		"days_left":         "3",
		"expires_at":        "2026-12-18",
	}
}

// PreviewNotifyTemplate renders a notification template safely (HTML-escaping substituted variables).
func (s *Service) PreviewNotifyTemplate(ctx context.Context, req NotifyTemplatePreviewRequest) (NotifyTemplatePreviewResult, error) {
	key := strings.TrimSpace(req.TemplateKey)
	if key == "" {
		key = "library_new"
	}
	tpl := firstNonEmpty(req.Template, req.TemplateText)
	if tpl == "" {
		tpl = s.configString(ctx, "notify_template", key, "")
		if tpl == "" {
			defaults := defaultPluginConfig("notify_template")
			if defStr, ok := defaults[key].(string); ok && strings.TrimSpace(defStr) != "" {
				tpl = defStr
			} else {
				return NotifyTemplatePreviewResult{}, fmt.Errorf("%w: template %q not found", ErrNotFound, key)
			}
		}
	}

	vars := buildNotifyTemplatePreviewVars(key, s.nowFn().UTC().Format("2006-01-02 15:04"))
	for k, v := range req.Variables {
		vars[strings.TrimSpace(k)] = v
	}
	// Values that intentionally carry HTML markup (rendered blocks) must stay raw so the
	// preview renders the expandable synopsis instead of showing escaped tags.
	rawVars := map[string]bool{
		"overview_block": true,
	}

	used := make([]string, 0)
	seen := make(map[string]bool)
	rendered := reTemplateVar.ReplaceAllStringFunc(tpl, func(m string) string {
		sub := reTemplateVar.FindStringSubmatch(m)
		if len(sub) < 3 {
			return ""
		}
		name := sub[1]
		if name == "" {
			name = sub[2]
		}
		if !seen[name] {
			seen[name] = true
			used = append(used, name)
		}
		val, ok := vars[name]
		if !ok {
			return ""
		}
		if rawVars[name] {
			return val
		}
		return html.EscapeString(val)
	})

	return NotifyTemplatePreviewResult{
		Status:      "success",
		Success:     true,
		TemplateKey: key,
		Rendered:    rendered,
		Preview:     rendered,
		Variables:   used,
	}, nil
}

func (s *Service) notifierDryRun() bool {
	if s == nil || s.notifier == nil {
		return false
	}
	if dr, ok := s.notifier.(interface{ DryRun() bool }); ok {
		return dr.DryRun()
	}
	return false
}

// SendTestNotifyTemplate renders a notification template and optionally delivers a test message
// via the configured Notifier while respecting DryRun protection.
func (s *Service) SendTestNotifyTemplate(ctx context.Context, req NotifyTemplatePreviewRequest, target string, reqDryRun *bool) (map[string]any, error) {
	def, err := s.GetPlugin(ctx, "notify_template")
	if err != nil {
		return nil, err
	}
	if !def.Enabled {
		return nil, ErrPluginDisabled
	}
	preview, err := s.PreviewNotifyTemplate(ctx, req)
	if err != nil {
		return nil, err
	}
	dryRun := s.resolveDryRun(reqDryRun) || s.notifierDryRun()
	dest := strings.TrimSpace(target)
	if dest == "" {
		dest = "admin"
	}
	sent := false
	msg := "已完成通知模板测试预览（Dry-Run 模式，未实际发送）"
	if !dryRun {
		if s.notifier != nil && s.notifier.Configured() {
			if nErr := s.notifier.Send(ctx, NotifyMessage{
				PluginID: "notify_template",
				Target:   dest,
				Title:    fmt.Sprintf("模板测试 (%s)", preview.TemplateKey),
				Body:     preview.Rendered,
				Metadata: map[string]any{"template_key": preview.TemplateKey, "test": true},
			}); nErr != nil {
				return nil, nErr
			}
			sent = true
			msg = "测试通知已发送"
		} else {
			msg = "模板渲染成功，但当前未配置全局通知渠道，未实际发送"
		}
	}
	s.store.appendLog(ctx, "notify_template", "info",
		fmt.Sprintf("template test %s (dry_run=%v sent=%v)", preview.TemplateKey, dryRun, sent))
	return map[string]any{
		"status":       "success",
		"success":      true,
		"template_key": preview.TemplateKey,
		"preview":      preview.Rendered,
		"rendered":     preview.Rendered,
		"dry_run":      dryRun,
		"sent":         sent,
		"target":       dest,
		"message":      msg,
	}, nil
}

// ---------------- smart_collections ----------------

// ListSmartCollections returns all configured smart collection rules.
func (s *Service) ListSmartCollections(ctx context.Context) ([]SmartCollectionRule, error) {
	return s.store.listSmartRules(ctx)
}

// UpsertSmartCollectionRule creates or updates a rule in smart_collection_rules.
func (s *Service) UpsertSmartCollectionRule(ctx context.Context, rule SmartCollectionRule) (SmartCollectionRule, error) {
	rule.Name = strings.TrimSpace(rule.Name)
	if rule.Name == "" {
		return SmartCollectionRule{}, fmt.Errorf("%w: rule name is required", ErrInvalidArgument)
	}
	if rule.MinRating < 0 || rule.MinRating > 10 {
		return SmartCollectionRule{}, fmt.Errorf("%w: min_rating must be between 0 and 10", ErrInvalidArgument)
	}
	saved, err := s.store.upsertSmartRule(ctx, rule)
	if err != nil {
		return SmartCollectionRule{}, err
	}
	s.store.appendLog(ctx, "smart_collections", "info", fmt.Sprintf("saved rule %q (id=%d)", saved.Name, saved.ID))
	return saved, nil
}

// DeleteSmartCollectionRule removes a smart collection rule by ID.
func (s *Service) DeleteSmartCollectionRule(ctx context.Context, id int64) error {
	if id <= 0 {
		return fmt.Errorf("%w: invalid rule id", ErrInvalidArgument)
	}
	return s.store.deleteSmartRule(ctx, id)
}

// SyncSmartCollections synchronizes enabled smart collection rules with DryRun protection.
func (s *Service) SyncSmartCollections(ctx context.Context, req SmartCollectionSyncRequest) (SmartCollectionSyncResult, error) {
	def, err := s.GetPlugin(ctx, "smart_collections")
	if err != nil {
		return SmartCollectionSyncResult{}, err
	}
	if !def.Enabled {
		return SmartCollectionSyncResult{}, ErrPluginDisabled
	}
	dryRun := s.resolveDryRun(req.DryRun)
	rules, err := s.store.listSmartRules(ctx)
	if err != nil {
		return SmartCollectionSyncResult{}, err
	}
	nowStr := formatSQLiteTime(s.nowFn())
	res := SmartCollectionSyncResult{
		Status:     "success",
		DryRun:     dryRun,
		Details:    make([]map[string]any, 0),
		ExecutedAt: nowStr,
	}
	for _, r := range rules {
		if !r.Enabled {
			continue
		}
		if req.RuleID > 0 && r.ID != req.RuleID {
			continue
		}
		count := 0
		var items []map[string]any
		if s.collections != nil && s.collections.Configured() {
			cnt, matched, sErr := s.collections.SyncRule(ctx, r, dryRun)
			if sErr != nil {
				res.Details = append(res.Details, map[string]any{
					"rule_id": r.ID,
					"name":    r.Name,
					"error":   logx.RedactInlineSecrets(sErr.Error()),
				})
				continue
			}
			count = cnt
			items = matched
		}
		res.Synced++
		res.TotalItems += count
		if !dryRun {
			r.LastSyncAt = nowStr
			r.LastCount = count
			_, _ = s.store.upsertSmartRule(ctx, r)
		}
		res.Details = append(res.Details, map[string]any{
			"rule_id": r.ID,
			"name":    r.Name,
			"dry_run": dryRun,
			"count":   count,
			"items":   items,
		})
	}
	s.store.appendLog(ctx, "smart_collections", "info",
		fmt.Sprintf("sync completed: dry_run=%v synced=%d items=%d", dryRun, res.Synced, res.TotalItems))
	return res, nil
}

// ---------------- user_backup (strict path traversal + confirm + DryRun gates) ----------------

func (s *Service) ensureBackupDir() (string, error) {
	dir := strings.TrimSpace(s.backupDir)
	if dir == "" {
		return "", fmt.Errorf("%w: backup directory is not configured", ErrDependencyNotConfigured)
	}
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return "", fmt.Errorf("create backup dir: %w", err)
	}
	realDir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", fmt.Errorf("resolve backup dir: %w", err)
	}
	return realDir, nil
}

// resolveSafeBackupPath strictly rejects "..", path separators, null bytes, hidden files,
// disallowed extensions, and any symlink pointing inside or outside backupDir.
func (s *Service) resolveSafeBackupPath(rawName string, mustExist bool) (string, string, error) {
	realDir, err := s.ensureBackupDir()
	if err != nil {
		return "", "", err
	}
	name := strings.TrimSpace(rawName)
	if unesc, uErr := url.PathUnescape(name); uErr == nil {
		name = strings.TrimSpace(unesc)
	}
	lowerRaw := strings.ToLower(rawName)
	if name == "" ||
		strings.ContainsRune(rawName, 0) ||
		strings.ContainsRune(name, 0) ||
		strings.Contains(rawName, "..") ||
		strings.Contains(name, "..") ||
		strings.ContainsAny(rawName, "/\\") ||
		strings.ContainsAny(name, "/\\") ||
		strings.Contains(lowerRaw, "%2e") ||
		strings.Contains(lowerRaw, "%2f") ||
		strings.Contains(lowerRaw, "%5c") ||
		strings.HasPrefix(name, ".") {
		return "", "", fmt.Errorf("%w: invalid backup filename %q", ErrPathTraversal, rawName)
	}
	if filepath.Base(name) != name || filepath.Clean(name) != name {
		return "", "", fmt.Errorf("%w: filename must be a single clean basename", ErrPathTraversal)
	}
	ext := strings.ToLower(filepath.Ext(name))
	if !allowedBackupExt[ext] {
		return "", "", fmt.Errorf("%w: unsupported backup extension %q", ErrInvalidArgument, ext)
	}

	target := filepath.Join(realDir, name)
	rel, err := filepath.Rel(realDir, target)
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") || filepath.IsAbs(rel) {
		return "", "", fmt.Errorf("%w: escaped backup directory", ErrPathTraversal)
	}

	// Check Lstat on target to forbid symlinks outright.
	if info, lErr := os.Lstat(target); lErr == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return "", "", fmt.Errorf("%w: symlink backup files are forbidden", ErrPathTraversal)
		}
		if info.IsDir() {
			return "", "", fmt.Errorf("%w: target is a directory", ErrPathTraversal)
		}
		realTarget, rErr := filepath.EvalSymlinks(target)
		if rErr != nil {
			return "", "", fmt.Errorf("%w: cannot resolve target", ErrPathTraversal)
		}
		relReal, relErr := filepath.Rel(realDir, realTarget)
		if relErr != nil || strings.HasPrefix(relReal, "..") || filepath.IsAbs(relReal) {
			return "", "", fmt.Errorf("%w: symlink escape detected", ErrPathTraversal)
		}
	} else if mustExist {
		if errors.Is(lErr, os.ErrNotExist) {
			return "", "", fmt.Errorf("%w: backup %q not found", ErrNotFound, name)
		}
		return "", "", lErr
	}

	return target, name, nil
}

// GetUserBackupStatus returns backup directory summary and sanitized config.
func (s *Service) GetUserBackupStatus(ctx context.Context) (map[string]any, error) {
	def, err := s.GetPlugin(ctx, "user_backup")
	if err != nil {
		return nil, err
	}
	files, _ := s.ListUserBackups(ctx)
	return map[string]any{
		"status":       "success",
		"plugin_id":    def.ID,
		"enabled":      def.Enabled,
		"dry_run":      s.resolveDryRun(nil),
		"configured":   strings.TrimSpace(s.backupDir) != "",
		"backup_count": len(files),
	}, nil
}

// ListUserBackups lists regular non-symlink backup files strictly inside backupDir.
func (s *Service) ListUserBackups(ctx context.Context) ([]BackupFileInfo, error) {
	if strings.TrimSpace(s.backupDir) == "" {
		return []BackupFileInfo{}, nil
	}
	realDir, err := s.ensureBackupDir()
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(realDir)
	if err != nil {
		return nil, err
	}
	out := make([]BackupFileInfo, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || entry.Type()&os.ModeSymlink != 0 {
			continue
		}
		name := entry.Name()
		if strings.HasPrefix(name, ".") || !allowedBackupExt[strings.ToLower(filepath.Ext(name))] {
			continue
		}
		info, iErr := entry.Info()
		if iErr != nil {
			continue
		}
		out = append(out, BackupFileInfo{
			Filename:  name,
			Size:      info.Size(),
			SizeBytes: info.Size(),
			CreatedAt: formatSQLiteTime(info.ModTime().UTC()),
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt > out[j].CreatedAt })
	return out, nil
}

// ExportUserBackup exports managed users to a safe file strictly inside backupDir.
func (s *Service) ExportUserBackup(ctx context.Context, req BackupExportRequest) (BackupFileInfo, error) {
	def, err := s.GetPlugin(ctx, "user_backup")
	if err != nil {
		return BackupFileInfo{}, err
	}
	if !def.Enabled {
		return BackupFileInfo{}, ErrPluginDisabled
	}
	format := strings.ToLower(strings.TrimSpace(req.Format))
	if format == "" {
		format = "json"
	}
	if format != "json" && format != "csv" {
		return BackupFileInfo{}, fmt.Errorf("%w: format must be json or csv", ErrInvalidArgument)
	}
	filename := strings.TrimSpace(req.Filename)
	if filename == "" {
		filename = fmt.Sprintf("users_backup_%s.%s", s.nowFn().UTC().Format("20060102_150405"), format)
	}
	targetPath, cleanName, err := s.resolveSafeBackupPath(filename, false)
	if err != nil {
		return BackupFileInfo{}, err
	}

	var users []ManagedUser
	if s.users != nil {
		users, err = s.users.ListUsers(ctx)
		if err != nil {
			return BackupFileInfo{}, err
		}
	}
	var payload []byte
	if format == "csv" {
		var buf bytes.Buffer
		w := csv.NewWriter(&buf)
		_ = w.Write([]string{"user_id", "username", "email", "enabled", "is_admin", "expires_at"})
		for _, u := range users {
			_ = w.Write([]string{
				u.UserID, u.Username, u.Email,
				fmt.Sprintf("%v", u.Enabled),
				fmt.Sprintf("%v", u.IsAdmin),
				formatSQLiteTime(u.ExpiresAt),
			})
		}
		w.Flush()
		payload = buf.Bytes()
	} else {
		payload, err = json.MarshalIndent(map[string]any{
			"exported_at": formatSQLiteTime(s.nowFn()),
			"count":       len(users),
			"users":       users,
		}, "", "  ")
		if err != nil {
			return BackupFileInfo{}, err
		}
	}

	if err := os.WriteFile(targetPath, payload, 0o600); err != nil {
		return BackupFileInfo{}, err
	}
	info, err := os.Stat(targetPath)
	if err != nil {
		return BackupFileInfo{}, err
	}
	s.store.appendLog(ctx, "user_backup", "info", fmt.Sprintf("exported %d users to %s", len(users), cleanName))
	return BackupFileInfo{
		Filename:  cleanName,
		Size:      info.Size(),
		SizeBytes: info.Size(),
		CreatedAt: formatSQLiteTime(info.ModTime().UTC()),
	}, nil
}

// UploadUserBackup writes an uploaded backup payload safely inside backupDir after strict filename validation.
func (s *Service) UploadUserBackup(ctx context.Context, rawFilename string, r io.Reader, maxBytes int64) (BackupFileInfo, error) {
	targetPath, cleanName, err := s.resolveSafeBackupPath(rawFilename, false)
	if err != nil {
		return BackupFileInfo{}, err
	}
	if maxBytes <= 0 {
		maxBytes = 10 << 20 // 10 MiB
	}
	data, err := io.ReadAll(io.LimitReader(r, maxBytes+1))
	if err != nil {
		return BackupFileInfo{}, err
	}
	if int64(len(data)) > maxBytes {
		return BackupFileInfo{}, fmt.Errorf("%w: uploaded file exceeds max size", ErrInvalidArgument)
	}
	if err := os.WriteFile(targetPath, data, 0o600); err != nil {
		return BackupFileInfo{}, err
	}
	s.store.appendLog(ctx, "user_backup", "info", fmt.Sprintf("uploaded backup %s (%d bytes)", cleanName, len(data)))
	return BackupFileInfo{
		Filename:  cleanName,
		Size:      int64(len(data)),
		SizeBytes: int64(len(data)),
		CreatedAt: formatSQLiteTime(s.nowFn()),
	}, nil
}

// ReadUserBackupFile validates filename and reads raw bytes safely from backupDir.
func (s *Service) ReadUserBackupFile(ctx context.Context, rawFilename string) (string, []byte, error) {
	targetPath, cleanName, err := s.resolveSafeBackupPath(rawFilename, true)
	if err != nil {
		return "", nil, err
	}
	data, err := os.ReadFile(targetPath)
	if err != nil {
		return "", nil, err
	}
	return cleanName, data, nil
}

// DeleteUserBackup deletes a backup file safely inside backupDir.
func (s *Service) DeleteUserBackup(ctx context.Context, rawFilename string) error {
	targetPath, cleanName, err := s.resolveSafeBackupPath(rawFilename, true)
	if err != nil {
		return err
	}
	if err := os.Remove(targetPath); err != nil {
		return err
	}
	s.store.appendLog(ctx, "user_backup", "info", fmt.Sprintf("deleted backup %s", cleanName))
	return nil
}

// RestoreUserBackup previews or restores users from a backup file inside backupDir.
// Enforces path traversal protection, DryRun gate, and confirm=true requirement for live restores.
func (s *Service) RestoreUserBackup(ctx context.Context, req BackupRestoreRequest) (BackupRestoreResult, error) {
	def, err := s.GetPlugin(ctx, "user_backup")
	if err != nil {
		return BackupRestoreResult{}, err
	}
	if !def.Enabled {
		return BackupRestoreResult{}, ErrPluginDisabled
	}
	targetPath, cleanName, err := s.resolveSafeBackupPath(req.Filename, true)
	if err != nil {
		return BackupRestoreResult{}, err
	}
	mode := strings.ToLower(strings.TrimSpace(req.Mode))
	if mode == "" || mode == "increment" {
		mode = "incremental"
	}
	if mode != "incremental" && mode != "overwrite" {
		return BackupRestoreResult{}, fmt.Errorf("%w: mode must be incremental or overwrite", ErrInvalidArgument)
	}

	dryRun := s.resolveDryRun(req.DryRun)
	if !dryRun && !req.Confirm {
		return BackupRestoreResult{}, ErrConfirmationRequired
	}

	raw, err := os.ReadFile(targetPath)
	if err != nil {
		return BackupRestoreResult{}, err
	}
	users, err := parseBackupUsers(cleanName, raw)
	if err != nil {
		return BackupRestoreResult{}, fmt.Errorf("%w: parse backup: %v", ErrInvalidArgument, err)
	}

	nowStr := formatSQLiteTime(s.nowFn())
	if dryRun {
		s.store.appendLog(ctx, "user_backup", "info", fmt.Sprintf("dry_run restore preview for %s (%d users)", cleanName, len(users)))
		return BackupRestoreResult{
			Status:     "success",
			Filename:   cleanName,
			Mode:       mode,
			DryRun:     true,
			Confirmed:  req.Confirm,
			UserCount:  len(users),
			Restored:   0,
			ExecutedAt: nowStr,
		}, nil
	}

	if s.users == nil {
		return BackupRestoreResult{}, ErrDependencyNotConfigured
	}
	restored, err := s.users.RestoreUsers(ctx, users, mode)
	if err != nil {
		return BackupRestoreResult{}, err
	}
	s.store.appendLog(ctx, "user_backup", "info", fmt.Sprintf("restored %d/%d users from %s (mode=%s)", restored, len(users), cleanName, mode))
	return BackupRestoreResult{
		Status:     "success",
		Filename:   cleanName,
		Mode:       mode,
		DryRun:     false,
		Confirmed:  true,
		UserCount:  len(users),
		Restored:   restored,
		ExecutedAt: nowStr,
	}, nil
}

func parseBackupUsers(filename string, raw []byte) ([]ManagedUser, error) {
	ext := strings.ToLower(filepath.Ext(filename))
	if ext == ".csv" {
		r := csv.NewReader(bytes.NewReader(raw))
		recs, err := r.ReadAll()
		if err != nil {
			return nil, err
		}
		if len(recs) <= 1 {
			return []ManagedUser{}, nil
		}
		out := make([]ManagedUser, 0, len(recs)-1)
		for _, row := range recs[1:] {
			if len(row) < 2 {
				continue
			}
			u := ManagedUser{
				UserID:   strings.TrimSpace(row[0]),
				Username: strings.TrimSpace(row[1]),
				Enabled:  true,
			}
			if len(row) > 2 {
				u.Email = strings.TrimSpace(row[2])
			}
			out = append(out, u)
		}
		return out, nil
	}
	var wrapper struct {
		Users []ManagedUser `json:"users"`
	}
	if err := json.Unmarshal(raw, &wrapper); err == nil && wrapper.Users != nil {
		return wrapper.Users, nil
	}
	var direct []ManagedUser
	if err := json.Unmarshal(raw, &direct); err != nil {
		return nil, err
	}
	return direct, nil
}

// ---------------- view_report ----------------

// GetViewReportStatus returns status for view_report.
func (s *Service) GetViewReportStatus(ctx context.Context) (map[string]any, error) {
	def, err := s.GetPlugin(ctx, "view_report")
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"status":       "success",
		"plugin_id":    def.ID,
		"enabled":      def.Enabled,
		"dry_run":      s.resolveDryRun(nil) || s.configBool(ctx, "view_report", "dry_run", true),
		"report_types": []string{"daily", "weekly", "monthly", "yearly"},
	}, nil
}

// PreviewViewReport generates a daily/weekly/monthly/yearly report preview without sending outbound messages.
func (s *Service) PreviewViewReport(ctx context.Context, reportType string) (ViewReportPayload, error) {
	rt := strings.ToLower(strings.TrimSpace(reportType))
	if rt == "" {
		rt = "daily"
	}
	switch rt {
	case "daily", "weekly", "monthly", "yearly":
	default:
		return ViewReportPayload{}, fmt.Errorf("%w: unsupported report_type %q", ErrInvalidArgument, reportType)
	}
	now := s.nowFn().UTC()
	if s.reports != nil {
		p, err := s.reports.BuildReport(ctx, rt, now)
		if err != nil {
			return ViewReportPayload{}, err
		}
		if p != nil {
			if p.GeneratedAt == "" {
				p.GeneratedAt = formatSQLiteTime(now)
			}
			if p.TopItems == nil {
				p.TopItems = []map[string]any{}
			}
			return *p, nil
		}
	}
	return ViewReportPayload{
		ReportType:  rt,
		PeriodLabel: now.Format("2006-01-02"),
		TopItems:    []map[string]any{},
		SummaryText: fmt.Sprintf("[%s] 观影报告: 播放 0 次，活跃用户 0 人", rt),
		GeneratedAt: formatSQLiteTime(now),
	}, nil
}

// SendViewReport generates and optionally delivers a viewing report under strict DryRun protection.
func (s *Service) SendViewReport(ctx context.Context, req ViewReportSendRequest) (map[string]any, error) {
	def, err := s.GetPlugin(ctx, "view_report")
	if err != nil {
		return nil, err
	}
	if !def.Enabled {
		return nil, ErrPluginDisabled
	}
	report, err := s.PreviewViewReport(ctx, req.ReportType)
	if err != nil {
		return nil, err
	}
	dryRun := s.resolveDryRun(req.DryRun) || s.notifierDryRun()
	target := strings.TrimSpace(req.Target)
	if target == "" {
		target = s.configString(ctx, "view_report", "target", "admin")
	}

	sent := false
	msg := "报告已处理"
	if dryRun {
		msg = "Dry-Run 演练模式：已生成观影报告预览，未实际发送"
	} else if s.notifier != nil && s.notifier.Configured() {
		if nErr := s.notifier.Send(ctx, NotifyMessage{
			PluginID: "view_report",
			Target:   target,
			Title:    fmt.Sprintf("观影报告 (%s)", report.ReportType),
			Body:     report.SummaryText,
			Metadata: map[string]any{"report_type": report.ReportType, "total_plays": report.TotalPlays},
		}); nErr != nil {
			return nil, nErr
		}
		sent = true
	}
	s.store.appendLog(ctx, "view_report", "info",
		fmt.Sprintf("report %s processed (dry_run=%v sent=%v)", report.ReportType, dryRun, sent))
	return map[string]any{
		"status":  "success",
		"success": true,
		"dry_run": dryRun,
		"sent":    sent,
		"target":  target,
		"report":  report,
		"message": msg,
	}, nil
}
