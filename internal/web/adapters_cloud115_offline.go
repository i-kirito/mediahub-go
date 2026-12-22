package web

import (
	"context"
	"time"

	"mediahub-go/internal/domain/plugins"
	"mediahub-go/internal/gateway/cloud115"
)

var _ plugins.Cloud115OfflineTaskCreator = (*Cloud115PluginAdapter)(nil)

// CreateOfflineTask implements plugins.Cloud115OfflineTaskCreator on Cloud115PluginAdapter,
// exposing the 115 Web offline-download capability (magnet / ed2k → 115 离线下载) to the plugins domain.
// Dry-run zero-outbound is enforced by the gateway client itself (c.dryRun || req.DryRun);
// the adapter-level dryRun flag is forwarded so a dry-run adapter can never trigger outbound calls.
func (a *Cloud115PluginAdapter) CreateOfflineTask(ctx context.Context, offlineURL, targetCID string) (map[string]any, error) {
	return a.CreateThrottledOfflineTask(ctx, offlineURL, targetCID, 0)
}

// CreateThrottledOfflineTask delegates slot and risk accounting to the gateway.
func (a *Cloud115PluginAdapter) CreateThrottledOfflineTask(ctx context.Context, offlineURL, targetCID string, httpTimeout time.Duration) (map[string]any, error) {
	if !a.Configured() {
		return nil, cloud115.ErrNotConfigured
	}
	res, err := a.client.CreateOfflineTask(ctx, cloud115.OfflineTaskRequest{
		URL:         offlineURL,
		TargetCID:   targetCID,
		DryRun:      a.dryRun,
		HTTPTimeout: httpTimeout,
	})
	if err != nil {
		return nil, err
	}
	out := map[string]any{
		"ok":         res.OK,
		"dry_run":    res.DryRun,
		"url":        res.URL,
		"target_cid": res.TargetCID,
	}
	if res.Message != "" {
		out["message"] = res.Message
	}
	if len(res.Raw) > 0 {
		out["raw"] = res.Raw
	}
	return out, nil
}
