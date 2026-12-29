package plugins

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
)

func (s *Service) hhkanRuntimeConfig(ctx context.Context) (HHKanRuntimeConfig, bool, error) {
	fn := s.getHHKanConfigProvider()
	if fn == nil {
		return HHKanRuntimeConfig{}, false, nil
	}
	rc, err := fn(ctx)
	return rc, true, err
}

func (s *Service) hhkanConfig(ctx context.Context) map[string]any {
	if rc, injected, err := s.hhkanRuntimeConfig(ctx); injected {
		if err != nil {
			return nil
		}
		limit := rc.DefaultLimit
		if limit <= 0 {
			limit = 20
		}
		probeMax := rc.ProbeMax
		if probeMax <= 0 {
			probeMax = 5
		}
		timeoutSec := rc.TimeoutSeconds
		if timeoutSec <= 0 {
			timeoutSec = 30
		}
		return map[string]any{
			"base_url":           strings.TrimSpace(rc.BaseURL),
			"token":              rc.Token,
			"default_limit":      limit,
			"probe_max":          probeMax,
			"timeout_seconds":    timeoutSec,
			"offline_target_cid": strings.TrimSpace(rc.OfflineTargetCID),
			"offline_dry_run":    rc.OfflineDryRun,
			"allow_whole_season": rc.AllowWholeSeason,
		}
	}
	row, err := s.store.getRawConfig(ctx, "hhkan")
	if err != nil || row.incomplete {
		return nil
	}
	return row.Config
}

func hhkanConfigInteger(value any) (int, bool) {
	switch v := value.(type) {
	case int:
		return v, true
	case int64:
		n := int(v)
		return n, int64(n) == v
	case float64:
		n := int(v)
		return n, float64(n) == v
	case json.Number:
		if n, err := v.Int64(); err == nil {
			return hhkanConfigInteger(n)
		}
		n, err := v.Float64()
		if err == nil {
			return hhkanConfigInteger(n)
		}
	case string:
		n, err := strconv.Atoi(strings.TrimSpace(v))
		return n, err == nil
	}
	return 0, false
}

func hhkanConfigInt(cfg map[string]any, key string, fallback int) int {
	if n, ok := hhkanConfigInteger(cfg[key]); ok {
		return n
	}
	return fallback
}

func hhkanConfigBool(value any, fallback bool) bool {
	switch v := value.(type) {
	case nil:
		return fallback
	case bool:
		return v
	case string:
		switch strings.ToLower(strings.TrimSpace(v)) {
		case "true", "1":
			return true
		case "false", "0", "":
			return false
		}
	default:
		if n, ok := hhkanConfigInteger(v); ok && (n == 0 || n == 1) {
			return n == 1
		}
	}
	return fallback
}

func hhkanOfflineDryRun(cfg map[string]any) bool {
	if cfg == nil {
		return true
	}
	val, exists := cfg["offline_dry_run"]
	if !exists {
		return false
	}
	return hhkanConfigBool(val, true)
}

func (s *Service) hhkanDefaultLimit(ctx context.Context) int {
	return hhkanSearchLimit(s.hhkanConfig(ctx))
}

func hhkanSearchLimit(cfg map[string]any) int {
	return max(1, min(50, hhkanConfigInt(cfg, "default_limit", 20)))
}

func (s *Service) hhkanProbeMax(ctx context.Context) int {
	return max(1, min(50, hhkanConfigInt(s.hhkanConfig(ctx), "probe_max", 5)))
}
