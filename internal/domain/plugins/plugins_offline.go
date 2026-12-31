package plugins

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"mediahub-go/internal/domain/resources"
	"mediahub-go/internal/gateway/cloud115"
)

// Cloud115OfflineTaskCreator is an optional capability interface: when the injected Cloud115Client
// implements it, the 115 Web offline-download route (POST /api/plugins/cloud115/offline) works;
// otherwise the route reports ErrDependencyNotConfigured instead of failing at compile time.
type Cloud115OfflineTaskCreator interface {
	CreateOfflineTask(ctx context.Context, offlineURL, targetCID string) (map[string]any, error)
}

// A gateway adapter owns its offline slot, risk accounting, and post-acquisition timeout.
type throttledOfflineTaskCreator interface {
	CreateThrottledOfflineTask(ctx context.Context, offlineURL, targetCID string, httpTimeout time.Duration) (map[string]any, error)
}

// Cloud115OfflineRequest configures a 115 offline-download submission (magnet / ed2k / direct link → 115 离线下载).
type Cloud115OfflineRequest struct {
	httpTimeout time.Duration
	URL         string `json:"url"`                  // 离线链接（magnet / ed2k / http 直链）
	TargetCID   string `json:"target_cid,omitempty"` // 115 目标目录 cid，缺省用 cloud115.target_cid 配置或 "0"
	MediaType   string `json:"media_type,omitempty"` // 可选 movie/tv，缺省目录时自动归入 电影/剧集 子目录
	TMDBID      int64  `json:"tmdb_id,omitempty"`    // 可选 TMDB ID，缺省目录时自动创建 {Title} ({Year}) {tmdbid=X} 子目录
	Title       string `json:"title,omitempty"`      // 可选作品标题，与 TMDBID 配合创建锚点子目录
	Year        string `json:"year,omitempty"`       // 可选年份
	DryRun      *bool  `json:"dry_run,omitempty"`
}

// handleCloud115Offline serves POST /api/plugins/cloud115/offline.
func (s *Service) handleCloud115Offline(w http.ResponseWriter, r *http.Request) {
	var req Cloud115OfflineRequest
	if err := decodeRequiredJSON(r, &req); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	res, err := s.TransferCloud115Offline(r.Context(), req)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// TransferCloud115Offline submits a 115 Web offline-download task under DryRun and BatchThrottle
// protections, ported from the Python refiner_engine route POST /cloud115-offline
// (cloud115.create_offline_task). Offline tasks run asynchronously on 115 servers,
// so no STRM rebuild is triggered here.
func (s *Service) TransferCloud115Offline(ctx context.Context, req Cloud115OfflineRequest) (map[string]any, error) {
	def, err := s.GetPlugin(ctx, "cloud115")
	if err != nil {
		return nil, fmt.Errorf("%w: %w", resources.ErrTransferNotStarted, err)
	}
	if !def.Enabled {
		return nil, ErrPluginDisabled
	}
	offlineURL := strings.TrimSpace(req.URL)
	if offlineURL == "" {
		return nil, fmt.Errorf("%w: url is required", ErrInvalidArgument)
	}
	targetCID := strings.TrimSpace(req.TargetCID)
	usedDefaultTarget := targetCID == "" || targetCID == "0"
	usedDirectCategoryCID := false
	if usedDefaultTarget {
		if directCID := s.resolveCloud115DirectCategoryCID(ctx, req.MediaType, true); directCID != "" {
			targetCID = directCID
			usedDirectCategoryCID = true
		} else if resolved, _, tErr := s.cloud115Target(ctx, true); tErr == nil && strings.TrimSpace(resolved) != "" {
			targetCID = strings.TrimSpace(resolved)
		} else if targetCID == "" {
			targetCID = s.configString(ctx, "cloud115", "target_cid", "0")
		}
	}
	dryRun := s.dryRun
	if req.DryRun != nil {
		dryRun = s.dryRun || *req.DryRun
	} else {
		dryRun = s.dryRun || s.configBool(ctx, "cloud115", "dry_run", true)
	}
	nowStr := formatSQLiteTime(s.nowFn())
	if dryRun {
		s.store.appendLog(ctx, "cloud115", "info", fmt.Sprintf("dry_run offline preview cid=%s", targetCID))
		return map[string]any{
			"status":      "success",
			"dry_run":     true,
			"submitted":   false,
			"target_cid":  targetCID,
			"executed_at": nowStr,
		}, nil
	}
	if s.cloud115 == nil || !s.cloud115.Configured() {
		return nil, ErrDependencyNotConfigured
	}
	var createdAnchorParent, createdAnchorCID string
	if usedDefaultTarget {
		if req.MediaType != "" {
			if targetCID == "" || targetCID == "0" {
				return nil, fmt.Errorf("%w: 未配置有效的 115 默认转存目录（target_cid）", ErrInvalidArgument)
			}
			if !usedDirectCategoryCID {
				targetCID, _ = s.ResolveCloud115CategoryCID(ctx, targetCID, req.MediaType)
			}
		}
		if req.TMDBID > 0 && strings.TrimSpace(req.Title) != "" && targetCID != "" && targetCID != "0" {
			parentCID := targetCID
			nextCID, folderName, created := s.ResolveCloud115TMDBFolderCIDWithCreated(ctx, parentCID, req.Title, req.Year, req.TMDBID)
			if folderName != "" && nextCID != "" {
				targetCID = nextCID
				if created {
					createdAnchorParent, createdAnchorCID = parentCID, nextCID
				}
			}
		}
	}
	res, err := s.createCloud115OfflineTask(ctx, offlineURL, targetCID, req.httpTimeout)
	if err != nil && errors.Is(err, cloud115.ErrOfflineQuotaExhausted) {
		relayCfg := s.Cloud115RelaySettings(ctx)
		if relayCfg.Enabled && relayCfg.Cookie != "" {
			s.store.appendLog(ctx, "cloud115", "warn", fmt.Sprintf("primary offline quota exhausted; falling back to relay offline cid=%s", targetCID))
			relayRes, relayErr := s.runCloud115RelayOffline(ctx, relayCfg, offlineURL, targetCID, req, dryRun)
			if relayErr != nil {
				s.store.appendLog(ctx, "cloud115", "error", fmt.Sprintf("relay offline fallback failed cid=%s: %v", targetCID, relayErr))
				if createdAnchorCID != "" && IsDefinitePreSubmitTransferError(relayErr) {
					s.CleanupEmptyCloud115Folder(ctx, createdAnchorParent, createdAnchorCID)
				}
				return nil, relayErr
			}
			res = relayRes
			err = nil
		}
	}
	if err != nil {
		if createdAnchorCID != "" && IsDefinitePreSubmitTransferError(err) {
			s.CleanupEmptyCloud115Folder(ctx, createdAnchorParent, createdAnchorCID)
		}
		return nil, err
	}
	if res["dry_run"] == true {
		return map[string]any{"status": "success", "dry_run": true, "submitted": false, "target_cid": targetCID, "executed_at": nowStr}, nil
	}
	if res["ok"] != true {
		return nil, errors.New("115 未确认离线任务")
	}
	relayed, _ := res["relayed"].(bool)
	pending, _ := res["pending"].(bool)
	if relayed {
		if pending {
			if msg, ok := res["message"].(string); ok && strings.TrimSpace(msg) != "" {
				s.store.appendLog(ctx, "cloud115", "info", fmt.Sprintf("relay offline task pending/async receiving cid=%s msg=%s", targetCID, strings.TrimSpace(msg)))
			} else {
				s.store.appendLog(ctx, "cloud115", "info", fmt.Sprintf("relay offline task pending (still downloading) cid=%s", targetCID))
			}
		} else {
			s.store.appendLog(ctx, "cloud115", "info", fmt.Sprintf("relay offline task transferred to primary cid=%s", targetCID))
		}
	} else {
		s.store.appendLog(ctx, "cloud115", "info", fmt.Sprintf("offline task submitted cid=%s", targetCID))
	}
	out := map[string]any{
		"status":      "success",
		"dry_run":     false,
		"submitted":   true,
		"target_cid":  targetCID,
		"result":      res,
		"executed_at": nowStr,
	}
	if relayed {
		out["relayed"] = true
		out["pending"] = pending
		if msg, ok := res["message"].(string); ok && strings.TrimSpace(msg) != "" {
			out["message"] = msg
		}
	}
	return out, nil
}

func (s *Service) createCloud115OfflineTask(ctx context.Context, offlineURL, targetCID string, httpTimeout time.Duration) (map[string]any, error) {
	if creator, ok := s.cloud115.(throttledOfflineTaskCreator); ok {
		return creator.CreateThrottledOfflineTask(ctx, offlineURL, targetCID, httpTimeout)
	}
	creator, ok := s.cloud115.(Cloud115OfflineTaskCreator)
	if !ok {
		return nil, fmt.Errorf("%w: cloud115 offline task is not supported by the injected client", ErrDependencyNotConfigured)
	}
	if err := s.throttle.Acquire(ctx); err != nil {
		return nil, fmt.Errorf("%w: %w", resources.ErrTransferNotStarted, err)
	}
	requestCtx := ctx
	if httpTimeout > 0 {
		var cancel context.CancelFunc
		requestCtx, cancel = context.WithTimeout(ctx, httpTimeout)
		defer cancel()
	}
	res, err := creator.CreateOfflineTask(requestCtx, offlineURL, targetCID)
	if err != nil {
		if errors.Is(err, cloud115.ErrRiskControl) || isRateLimitErr(err) {
			s.throttle.RecordRateLimit(0, "115 offline rate limited")
		}
	} else if res["dry_run"] != true && res["ok"] == true {
		s.throttle.RecordSuccess()
	}
	return res, err
}
