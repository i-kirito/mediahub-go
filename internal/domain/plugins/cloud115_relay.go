package plugins

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"mediahub-go/internal/gateway/cloud115"
	"mediahub-go/internal/platform/legacycrypto"
	"mediahub-go/internal/platform/logx"
	"mediahub-go/internal/platform/throttle"
)

const (
	defaultCloud115RelayTempDir          = "/临时离线中转"
	defaultCloud115RelayPollTimeoutSec   = 90
	minCloud115RelayPollTimeoutSec       = 15
	maxCloud115RelayPollTimeoutSec       = 300
	defaultCloud115RelayBgVerifyInterval = 30 * time.Second
	defaultCloud115RelayBgVerifyTimeout  = 45 * time.Minute
	maxCloud115RelayBgVerifiers          = 16
)

// Cloud115RelayConfig holds runtime settings for the backup 115 VIP relay-offline fallback.
type Cloud115RelayConfig struct {
	Enabled        bool
	Cookie         string // decrypted in memory only; never logged or returned in API payloads
	TempDir        string
	PollTimeoutSec int
	PollTimeout    time.Duration
}

// WithCloud115RelayClientFactory injects a custom factory for constructing the backup 115 relay
// worker client (primarily for deterministic unit testing).
func WithCloud115RelayClientFactory(fn func(cookie string) cloud115.RelayWorkerClient) Option {
	return func(s *Service) {
		s.cloud115RelayFactory = fn
	}
}

func clampCloud115RelayPollTimeoutSec(raw any) int {
	sec := defaultCloud115RelayPollTimeoutSec
	switch v := raw.(type) {
	case int:
		sec = v
	case int64:
		sec = int(v)
	case float64:
		sec = int(v)
	case json.Number:
		if n, err := v.Int64(); err == nil {
			sec = int(n)
		}
	case string:
		if parsed, err := strconv.Atoi(strings.TrimSpace(v)); err == nil {
			sec = parsed
		}
	}
	if sec < minCloud115RelayPollTimeoutSec {
		return minCloud115RelayPollTimeoutSec
	}
	if sec > maxCloud115RelayPollTimeoutSec {
		return maxCloud115RelayPollTimeoutSec
	}
	return sec
}

// Cloud115RelaySettings reads and decrypts the latest backup relay-offline configuration from store
// on every call so admin UI changes take effect immediately without restarting the service.
func (s *Service) Cloud115RelaySettings(ctx context.Context) Cloud115RelayConfig {
	cfg := Cloud115RelayConfig{
		Enabled:        true,
		TempDir:        defaultCloud115RelayTempDir,
		PollTimeoutSec: defaultCloud115RelayPollTimeoutSec,
		PollTimeout:    time.Duration(defaultCloud115RelayPollTimeoutSec) * time.Second,
	}
	if s == nil || s.store == nil {
		return cfg
	}
	row, err := s.store.getRawConfig(ctx, "cloud115")
	if err != nil || row.Config == nil {
		return cfg
	}
	if v, ok := row.Config["relay_offline_enabled"].(bool); ok {
		cfg.Enabled = v
	}
	if v, ok := row.Config["relay_offline_temp_dir"].(string); ok && strings.TrimSpace(v) != "" {
		cfg.TempDir = strings.TrimSpace(v)
	}
	if rawTimeout, exists := row.Config["relay_offline_poll_timeout_sec"]; exists && rawTimeout != nil {
		cfg.PollTimeoutSec = clampCloud115RelayPollTimeoutSec(rawTimeout)
		cfg.PollTimeout = time.Duration(cfg.PollTimeoutSec) * time.Second
	}
	if stored, ok := row.Config["relay_offline_cookie"].(string); ok && strings.TrimSpace(stored) != "" {
		cfg.Cookie = s.decryptCloud115Secret(stored)
	}
	return cfg
}

func (s *Service) decryptCloud115Secret(stored string) string {
	trimmed := strings.TrimSpace(stored)
	if trimmed == "" {
		return ""
	}
	if legacycrypto.IsEncrypted(trimmed) {
		if sk := resolveLegacySecretKeyForPlugins(); sk != "" {
			if pt, err := legacycrypto.Decrypt(trimmed, sk); err == nil {
				return strings.TrimSpace(pt)
			}
		}
		return ""
	}
	plain, ok := s.cipher.decrypt(trimmed)
	if !ok {
		return ""
	}
	return strings.TrimSpace(plain)
}

func resolveLegacySecretKeyForPlugins() string {
	if sk := strings.TrimSpace(os.Getenv("MH_LEGACY_SECRET_KEY")); sk != "" {
		return sk
	}
	if f := strings.TrimSpace(os.Getenv("MH_LEGACY_SECRET_KEY_FILE")); f != "" {
		if b, err := os.ReadFile(f); err == nil {
			return strings.TrimSpace(string(b))
		}
	}
	if dir := strings.TrimSpace(os.Getenv("MH_LEGACY_CONFIG_DIR")); dir != "" {
		if b, err := os.ReadFile(filepath.Join(dir, ".secret_key")); err == nil {
			return strings.TrimSpace(string(b))
		}
	}
	return ""
}

// GetCloud115Status returns non-secret runtime status for the cloud115 plugin,
// including relay_offline_configured and relay_offline_enabled.
func (s *Service) GetCloud115Status(ctx context.Context) (map[string]any, error) {
	def, err := s.GetPlugin(ctx, "cloud115")
	if err != nil {
		return nil, err
	}
	primaryConfigured := s.cloud115 != nil && s.cloud115.Configured()
	dryRun := s.IsCloud115DryRun(ctx)
	targetCID := ""
	if resolved, _, tErr := s.cloud115Target(ctx, false); tErr == nil && strings.TrimSpace(resolved) != "" {
		targetCID = strings.TrimSpace(resolved)
	} else {
		targetCID = s.configString(ctx, "cloud115", "target_cid", "0")
	}
	relayCfg := s.Cloud115RelaySettings(ctx)
	relayConfigured := relayCfg.Cookie != ""
	hasPrimaryCookie := false
	if row, rErr := s.store.getRawConfig(ctx, "cloud115"); rErr == nil && row.Config != nil {
		if rawC, _ := row.Config["cookie"].(string); strings.TrimSpace(rawC) != "" {
			hasPrimaryCookie = s.decryptCloud115Secret(rawC) != ""
		}
	}
	return map[string]any{
		"status":                         "success",
		"success":                        true,
		"ok":                             def.Enabled && primaryConfigured,
		"plugin_id":                      "cloud115",
		"enabled":                        def.Enabled,
		"configured":                     primaryConfigured,
		"has_cookie":                     hasPrimaryCookie,
		"dry_run":                        dryRun,
		"target_cid":                     targetCID,
		"relay_offline_configured":       relayConfigured,
		"relay_offline_enabled":          relayCfg.Enabled,
		"relay_offline_active":           relayCfg.Enabled && relayConfigured,
		"relay_offline_temp_dir":         relayCfg.TempDir,
		"relay_offline_poll_timeout_sec": relayCfg.PollTimeoutSec,
	}, nil
}

// Cloud115ConnectivityRequest tests primary 115 and/or backup relay 115 connectivity without persisting secrets.
type Cloud115ConnectivityRequest struct {
	Target             string `json:"target,omitempty"` // "all" (default), "primary", or "relay"
	Cookie             string `json:"cookie,omitempty"`
	RelayOfflineCookie string `json:"relay_offline_cookie,omitempty"`
}

func parseCloud115NamedFolders(raw string) ([]map[string]string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return []map[string]string{}, nil
	}
	out := make([]map[string]string, 0)
	for _, entry := range strings.Split(trimmed, ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		name, cid, ok := strings.Cut(entry, ":")
		name = strings.TrimSpace(name)
		cid = strings.TrimSpace(cid)
		if !ok || name == "" || cid == "" {
			return out, fmt.Errorf("目录项 %q 格式应为 名称:文件夹ID", entry)
		}
		out = append(out, map[string]string{"name": name, "cid": cid})
	}
	return out, nil
}

func (s *Service) buildTransientCloud115Client(cookie string) (cloud115.RelayWorkerClient, error) {
	cookie = strings.TrimSpace(cookie)
	if cookie == "" {
		return nil, cloud115.ErrNotConfigured
	}
	if s.cloud115RelayFactory != nil {
		client := s.cloud115RelayFactory(cookie)
		if client == nil {
			return nil, cloud115.ErrNotConfigured
		}
		return client, nil
	}
	probeThrottle := throttle.NewBatchThrottle(throttle.Config{
		BatchSize:     5,
		ItemDelay:     200 * time.Millisecond,
		BatchCooldown: 10 * time.Second,
		NowFunc:       s.nowFn,
	})
	return cloud115.NewClientWithOptions(cloud115.Options{
		Cookie:   cookie,
		Throttle: probeThrottle,
		DryRun:   s.dryRun,
		Logger:   s.logger,
	})
}

// TestCloud115Connectivity probes primary 115 folder listing and/or backup VIP relay worker connectivity.
// Secrets are never logged, persisted, or echoed in responses.
func (s *Service) TestCloud115Connectivity(ctx context.Context, req Cloud115ConnectivityRequest) (map[string]any, error) {
	target := strings.ToLower(strings.TrimSpace(req.Target))
	if target == "" {
		target = "all"
	}
	if target != "all" && target != "primary" && target != "relay" {
		return nil, fmt.Errorf("%w: target must be all, primary, or relay", ErrInvalidArgument)
	}

	probeCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()

	row, _ := s.store.getRawConfig(ctx, "cloud115")
	rawFolders, _ := row.Config["folders"].(string)
	rawOfflineFolders, _ := row.Config["offline_folders"].(string)
	parsedFolders, foldersErr := parseCloud115NamedFolders(rawFolders)
	parsedOfflineFolders, offlineFoldersErr := parseCloud115NamedFolders(rawOfflineFolders)

	out := map[string]any{
		"status":  "success",
		"success": true,
		"target":  target,
	}

	if target == "all" || target == "primary" {
		var storedPrimaryPlain string
		if rawC, _ := row.Config["cookie"].(string); strings.TrimSpace(rawC) != "" {
			storedPrimaryPlain = s.decryptCloud115Secret(rawC)
		}
		incomingPrimary := strings.TrimSpace(req.Cookie)
		useTransientPrimary := incomingPrimary != "" && !isPlaceholderValue(incomingPrimary, storedPrimaryPlain)

		primaryRes := map[string]any{
			"configured":             (s.cloud115 != nil && s.cloud115.Configured()) || storedPrimaryPlain != "" || useTransientPrimary,
			"parsed_folders":         parsedFolders,
			"parsed_offline_folders": parsedOfflineFolders,
		}
		if foldersErr != nil {
			primaryRes["folders_warning"] = foldersErr.Error()
		}
		if offlineFoldersErr != nil {
			primaryRes["offline_folders_warning"] = offlineFoldersErr.Error()
		}

		var rootFolders []map[string]string
		var probeErr error
		if useTransientPrimary {
			transient, cErr := s.buildTransientCloud115Client(incomingPrimary)
			if cErr != nil {
				probeErr = cErr
			} else {
				list, lErr := transient.ListFolders(probeCtx, "0")
				probeErr = lErr
				for i := 0; i < len(list) && i < 20; i++ {
					rootFolders = append(rootFolders, map[string]string{"cid": list[i].CID, "name": list[i].Name})
				}
			}
		} else if s.cloud115 != nil && s.cloud115.Configured() {
			list, lErr := s.cloud115.ListFolders(probeCtx, "0")
			probeErr = lErr
			for i := 0; i < len(list) && i < 20; i++ {
				rootFolders = append(rootFolders, map[string]string{"cid": list[i].CID, "name": list[i].Name})
			}
		} else if storedPrimaryPlain != "" {
			transient, cErr := s.buildTransientCloud115Client(storedPrimaryPlain)
			if cErr != nil {
				probeErr = cErr
			} else {
				list, lErr := transient.ListFolders(probeCtx, "0")
				probeErr = lErr
				for i := 0; i < len(list) && i < 20; i++ {
					rootFolders = append(rootFolders, map[string]string{"cid": list[i].CID, "name": list[i].Name})
				}
			}
		} else {
			probeErr = cloud115.ErrNotConfigured
		}

		if rootFolders == nil {
			rootFolders = []map[string]string{}
		}
		primaryRes["root_folders"] = rootFolders
		primaryRes["folder_count"] = len(rootFolders)
		if probeErr != nil {
			primaryRes["ok"] = false
			if errors.Is(probeErr, cloud115.ErrNotConfigured) {
				primaryRes["message"] = "主账号 115 Cookie 尚未配置"
			} else {
				primaryRes["message"] = "主账号连通校验失败：" + logx.RedactInlineSecrets(probeErr.Error())
			}
		} else {
			primaryRes["ok"] = true
			primaryRes["message"] = fmt.Sprintf("主账号 115 连通正常（根目录读取到 %d 个文件夹）", len(rootFolders))
		}
		out["primary"] = primaryRes
	}

	if target == "all" || target == "relay" {
		relayCfg := s.Cloud115RelaySettings(ctx)
		incomingRelay := strings.TrimSpace(req.RelayOfflineCookie)
		useTransientRelay := incomingRelay != "" && !isPlaceholderValue(incomingRelay, relayCfg.Cookie)
		effectiveCookie := relayCfg.Cookie
		if useTransientRelay {
			effectiveCookie = incomingRelay
		}

		relayRes := map[string]any{
			"enabled":          relayCfg.Enabled,
			"configured":       effectiveCookie != "",
			"active":           relayCfg.Enabled && effectiveCookie != "",
			"temp_dir":         relayCfg.TempDir,
			"poll_timeout_sec": relayCfg.PollTimeoutSec,
		}
		if effectiveCookie == "" {
			relayRes["ok"] = false
			relayRes["message"] = "尚未配置备用离线中转小号 Cookie"
		} else {
			var worker cloud115.RelayWorkerClient
			var initErr error
			if useTransientRelay {
				worker, initErr = s.buildTransientCloud115Client(effectiveCookie)
			} else {
				worker, initErr = s.getOrBuildCloud115RelayClient(effectiveCookie)
			}
			if initErr != nil {
				relayRes["ok"] = false
				relayRes["message"] = "备用小号客户端初始化失败：" + logx.RedactInlineSecrets(initErr.Error())
			} else {
				folders, lErr := worker.ListFolders(probeCtx, "0")
				if lErr != nil {
					relayRes["ok"] = false
					relayRes["message"] = "备用小号连通校验失败：" + logx.RedactInlineSecrets(lErr.Error())
				} else {
					cleanTemp := strings.Trim(strings.TrimSpace(relayCfg.TempDir), "/")
					tempExists := false
					for _, f := range folders {
						if cleanTemp != "" && strings.EqualFold(strings.TrimSpace(f.Name), cleanTemp) {
							tempExists = true
							break
						}
					}
					relayRes["ok"] = true
					relayRes["dry_run"] = worker.DryRun()
					relayRes["folder_count"] = len(folders)
					relayRes["temp_dir_exists"] = tempExists
					if tempExists {
						relayRes["message"] = fmt.Sprintf("备用 115 VIP 小号连通正常（根目录 %d 个文件夹，临时目录 %s 已就绪）", len(folders), relayCfg.TempDir)
					} else {
						relayRes["message"] = fmt.Sprintf("备用 115 VIP 小号连通正常（根目录 %d 个文件夹，临时目录 %s 将在触发兜底时自动创建）", len(folders), relayCfg.TempDir)
					}
				}
			}
		}
		out["relay"] = relayRes
	}

	return out, nil
}

func (s *Service) invalidateCloud115RelayClient() {
	s.cloud115RelayMu.Lock()
	s.cloud115RelayDigest = ""
	s.cloud115RelayClient = nil
	s.cloud115RelayMu.Unlock()
}

func (s *Service) getOrBuildCloud115RelayClient(cookie string) (cloud115.RelayWorkerClient, error) {
	cookie = strings.TrimSpace(cookie)
	if cookie == "" {
		return nil, cloud115.ErrNotConfigured
	}
	sum := sha256.Sum256([]byte(cookie))
	digest := hex.EncodeToString(sum[:])

	s.cloud115RelayMu.Lock()
	defer s.cloud115RelayMu.Unlock()
	if s.cloud115RelayClient != nil && s.cloud115RelayDigest == digest {
		return s.cloud115RelayClient, nil
	}
	if s.cloud115RelayFactory != nil {
		client := s.cloud115RelayFactory(cookie)
		if client == nil {
			return nil, cloud115.ErrNotConfigured
		}
		s.cloud115RelayClient = client
		s.cloud115RelayDigest = digest
		return client, nil
	}
	relayThrottle := throttle.NewBatchThrottle(throttle.Config{
		BatchSize:     5,
		ItemDelay:     500 * time.Millisecond,
		BatchCooldown: 60 * time.Second,
		NowFunc:       s.nowFn,
	})
	client, err := cloud115.NewClientWithOptions(cloud115.Options{
		Cookie:   cookie,
		Throttle: relayThrottle,
		DryRun:   s.dryRun,
		Logger:   s.logger,
	})
	if err != nil {
		return nil, err
	}
	s.cloud115RelayClient = client
	s.cloud115RelayDigest = digest
	return client, nil
}

type cloud115FileLister interface {
	ListFiles(ctx context.Context, cid string, limit int) ([]cloud115.FileEntry, error)
}

type primaryPluginRelayAdapter struct {
	client Cloud115Client
	dryRun bool
}

func (a *primaryPluginRelayAdapter) Configured() bool {
	return a != nil && a.client != nil && a.client.Configured()
}

func (a *primaryPluginRelayAdapter) DryRun() bool {
	return a != nil && a.dryRun
}

func (a *primaryPluginRelayAdapter) ListFiles(ctx context.Context, cid string, limit int) ([]cloud115.FileEntry, error) {
	if !a.Configured() {
		return nil, cloud115.ErrNotConfigured
	}
	if lister, ok := a.client.(cloud115FileLister); ok {
		return lister.ListFiles(ctx, cid, limit)
	}
	folders, err := a.client.ListFolders(ctx, cid)
	if err != nil {
		return nil, err
	}
	out := make([]cloud115.FileEntry, 0, len(folders))
	for _, f := range folders {
		out = append(out, cloud115.FileEntry{
			CID:       f.CID,
			ParentCID: f.ParentCID,
			Name:      f.Name,
			IsDir:     true,
		})
	}
	return out, nil
}

func (a *primaryPluginRelayAdapter) TransferShare(ctx context.Context, req cloud115.TransferShareRequest) (*cloud115.TransferShareResult, error) {
	if !a.Configured() {
		return nil, cloud115.ErrNotConfigured
	}
	if a.dryRun || req.DryRun {
		return &cloud115.TransferShareResult{
			OK:        true,
			DryRun:    true,
			ShareCode: req.ShareCode,
			TargetCID: req.TargetCID,
			Message:   "dry-run: primary receive share skipped",
		}, nil
	}
	shareURL := strings.TrimSpace(req.ShareURL)
	if shareURL == "" && strings.TrimSpace(req.ShareCode) != "" {
		shareURL = "https://115cdn.com/s/" + strings.TrimSpace(req.ShareCode)
		if strings.TrimSpace(req.ReceiveCode) != "" {
			shareURL += "?password=" + strings.TrimSpace(req.ReceiveCode)
		}
	}
	res, err := a.client.TransferShare(ctx, shareURL, strings.TrimSpace(req.ReceiveCode), strings.TrimSpace(req.TargetCID))
	if err != nil {
		return nil, err
	}
	if res == nil || !res.Success {
		return nil, errors.New("cloud115 relay: primary TransferShare did not succeed")
	}
	return &cloud115.TransferShareResult{
		OK:        res.Success,
		Confirmed: res.Success,
		DryRun:    false,
		ShareCode: req.ShareCode,
		TargetCID: req.TargetCID,
		Message:   res.Message,
	}, nil
}

func formatRelayVerifyDuration(d time.Duration) string {
	if d >= time.Minute && d%time.Minute == 0 {
		return fmt.Sprintf("%dm", int(d/time.Minute))
	}
	return d.String()
}

// StopCloud115RelayVerifiers cancels any active deferred relay verification
// goroutines and waits for them to exit cleanly without deleting unverified shares.
func (s *Service) StopCloud115RelayVerifiers() {
	if s == nil {
		return
	}
	s.relayBgMu.Lock()
	s.relayBgStopped = true
	if s.relayBgCancel != nil {
		s.relayBgCancel()
	}
	s.relayBgMu.Unlock()
	s.relayBgWG.Wait()
}

func (s *Service) scheduleCloud115DeferredCleanup(task *cloud115.RelayDeferredCleanup) {
	if s == nil || task == nil {
		return
	}
	shareCode := strings.TrimSpace(task.ShareCode)
	if shareCode == "" {
		return
	}

	s.relayBgMu.Lock()
	baseCtx := s.relayBgCtx
	if baseCtx == nil {
		baseCtx = context.Background()
	}
	if s.relayBgStopped || baseCtx.Err() != nil {
		s.relayBgMu.Unlock()
		return
	}
	if s.relayBgActive == nil {
		s.relayBgActive = make(map[string]struct{})
	}
	if _, exists := s.relayBgActive[shareCode]; exists {
		s.relayBgMu.Unlock()
		return
	}
	if len(s.relayBgActive) >= maxCloud115RelayBgVerifiers {
		s.relayBgMu.Unlock()
		if s.store != nil {
			logCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			s.store.appendLog(logCtx, "cloud115", "warn", fmt.Sprintf("relay async receive verifier limit reached (%d); share and relay temp folder preserved cid=%s", maxCloud115RelayBgVerifiers, task.TargetCID))
			cancel()
		}
		if s.logger != nil {
			s.logger.Warn("cloud115 relay: deferred verifier concurrency limit reached; preserving share and relay temp folder",
				"limit", maxCloud115RelayBgVerifiers,
				"target_cid", task.TargetCID,
			)
		}
		return
	}
	s.relayBgActive[shareCode] = struct{}{}
	interval := s.relayBgVerifyInterval
	if interval <= 0 {
		interval = defaultCloud115RelayBgVerifyInterval
	}
	timeout := s.relayBgVerifyTimeout
	if timeout <= 0 {
		timeout = defaultCloud115RelayBgVerifyTimeout
	}
	s.relayBgWG.Add(1)
	s.relayBgMu.Unlock()

	go func() {
		defer s.relayBgWG.Done()
		defer func() {
			s.relayBgMu.Lock()
			delete(s.relayBgActive, shareCode)
			s.relayBgMu.Unlock()
		}()

		verifyCtx, cancel := context.WithTimeout(baseCtx, timeout)
		defer cancel()

		verified, err := task.Run(verifyCtx, interval, timeout, s.logger)

		logCtx, logCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer logCancel()

		if verified {
			if s.store != nil {
				s.store.appendLog(logCtx, "cloud115", "info", fmt.Sprintf("relay async receive verified; share revoked and relay temp folder cleaned cid=%s", task.TargetCID))
			}
			if s.logger != nil {
				s.logger.Info("cloud115 relay: deferred async receive verified; share revoked and relay temp folder cleaned",
					"target_cid", task.TargetCID,
				)
			}
			return
		}

		if baseCtx.Err() != nil {
			if s.store != nil {
				s.store.appendLog(logCtx, "cloud115", "warn", fmt.Sprintf("relay async receive verifier stopped before completion; share and relay temp folder preserved cid=%s", task.TargetCID))
			}
			if s.logger != nil {
				s.logger.Warn("cloud115 relay: deferred async receive verifier stopped before completion; share and relay temp folder preserved",
					"target_cid", task.TargetCID,
					"reason", "stopped",
					"error", err,
				)
			}
			return
		}

		durLabel := formatRelayVerifyDuration(timeout)
		if s.store != nil {
			if err != nil && !errors.Is(err, context.DeadlineExceeded) {
				s.store.appendLog(logCtx, "cloud115", "warn", fmt.Sprintf("relay async receive unverified after %s (%v); share and relay temp folder preserved cid=%s", durLabel, err, task.TargetCID))
			} else {
				s.store.appendLog(logCtx, "cloud115", "warn", fmt.Sprintf("relay async receive unverified after %s; share and relay temp folder preserved cid=%s", durLabel, task.TargetCID))
			}
		}
		if s.logger != nil {
			s.logger.Warn("cloud115 relay: deferred async receive unverified; share and relay temp folder preserved",
				"target_cid", task.TargetCID,
				"timeout", durLabel,
				"error", err,
			)
		}
	}()
}

func (s *Service) runCloud115RelayOffline(
	ctx context.Context,
	relayCfg Cloud115RelayConfig,
	offlineURL, targetCID string,
	req Cloud115OfflineRequest,
	dryRun bool,
) (map[string]any, error) {
	relayClient, err := s.getOrBuildCloud115RelayClient(relayCfg.Cookie)
	if err != nil {
		return nil, fmt.Errorf("cloud115 relay client init: %w", err)
	}
	label := strings.TrimSpace(req.Title)
	if label == "" && req.TMDBID > 0 {
		label = fmt.Sprintf("tmdb_%d", req.TMDBID)
	}
	primaryAdapter := &primaryPluginRelayAdapter{
		client: s.cloud115,
		dryRun: dryRun,
	}
	s.relayBgMu.Lock()
	shareSettle := s.relayShareSettleDelay
	syncVerifyInterval := s.relaySyncVerifyInterval
	syncVerifyTimeout := s.relaySyncVerifyTimeout
	s.relayBgMu.Unlock()
	res, err := cloud115.RelayOfflineToPrimary(ctx, cloud115.RelayOfflineRequest{
		PrimaryClient:         primaryAdapter,
		RelayClient:           relayClient,
		MagnetURL:             offlineURL,
		PrimaryTargetCID:      targetCID,
		TaskLabel:             label,
		TempDirName:           relayCfg.TempDir,
		PollTimeout:           relayCfg.PollTimeout,
		ShareSettleDelay:      shareSettle,
		ReceiveVerifyInterval: syncVerifyInterval,
		ReceiveVerifyTimeout:  syncVerifyTimeout,
		OnDeferredCleanup:     s.scheduleCloud115DeferredCleanup,
		DryRun:                dryRun,
		NowFunc:               s.nowFn,
		Logger:                s.logger,
	})
	if err != nil {
		return nil, err
	}
	out := map[string]any{
		"ok":         res.OK,
		"dry_run":    res.DryRun,
		"relayed":    res.Relayed,
		"pending":    res.Pending,
		"url":        res.URL,
		"target_cid": res.TargetCID,
	}
	if res.Message != "" {
		out["message"] = res.Message
	}
	return out, nil
}
