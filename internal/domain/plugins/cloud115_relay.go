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
	"mediahub-go/internal/platform/throttle"
)

const (
	defaultCloud115RelayTempDir        = "/临时离线中转"
	defaultCloud115RelayPollTimeoutSec = 90
	minCloud115RelayPollTimeoutSec     = 15
	maxCloud115RelayPollTimeoutSec     = 300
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
	return map[string]any{
		"status":                         "success",
		"ok":                             def.Enabled && primaryConfigured,
		"plugin_id":                      "cloud115",
		"enabled":                        def.Enabled,
		"configured":                     primaryConfigured,
		"dry_run":                        dryRun,
		"target_cid":                     targetCID,
		"relay_offline_configured":       relayConfigured,
		"relay_offline_enabled":          relayCfg.Enabled,
		"relay_offline_active":           relayCfg.Enabled && relayConfigured,
		"relay_offline_temp_dir":         relayCfg.TempDir,
		"relay_offline_poll_timeout_sec": relayCfg.PollTimeoutSec,
	}, nil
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
	res, err := cloud115.RelayOfflineToPrimary(ctx, cloud115.RelayOfflineRequest{
		PrimaryClient:    primaryAdapter,
		RelayClient:      relayClient,
		MagnetURL:        offlineURL,
		PrimaryTargetCID: targetCID,
		TaskLabel:        label,
		TempDirName:      relayCfg.TempDir,
		PollTimeout:      relayCfg.PollTimeout,
		DryRun:           dryRun,
		NowFunc:          s.nowFn,
		Logger:           s.logger,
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
