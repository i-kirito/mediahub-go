package subscription

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// RunDownloadMonitor inspects active torrent dispatches in qBittorrent/Transmission
// for stalled progress, fatal tracker errors, and manual deletions while strictly
// protecting excluded tags (H&R, etc.) and active upload115_jobs.
// 115 cloud transfers (no torrent hash) are never sent to torrent deletion.
func (a *AssistantService) RunDownloadMonitor(ctx context.Context, cfg AssistantConfig, dryRun bool, filterSubID int64) (cleaned int, notes []string, err error) {
	if a == nil || a.sub == nil || a.sub.store == nil {
		return 0, nil, nil
	}
	now := a.now().UTC()
	effectiveDryRun := dryRun || cfg.DownloadMonitorDryRun
	if !effectiveDryRun {
		_, _ = a.sub.store.PurgeExpiredFingerprints(ctx, now)
	}
	if a.deps.PTBridge == nil || a.deps.Downloader == nil {
		return 0, nil, nil
	}
	dispatches, err := a.deps.PTBridge.ListActivePushedDispatches(ctx)
	if err != nil || len(dispatches) == 0 {
		return 0, nil, err
	}
	tasks, reachable, err := a.deps.Downloader.ListAllTasks(ctx)
	if err != nil {
		return 0, nil, err
	}
	taskByKey := make(map[string]AssistantDownloadTask, len(tasks))
	for _, t := range tasks {
		h := strings.ToLower(strings.TrimSpace(t.Hash))
		if h == "" {
			continue
		}
		taskByKey[fmt.Sprintf("%d:%s", t.ClientID, h)] = t
		if _, exists := taskByKey[h]; !exists {
			taskByKey[h] = t
		}
	}

	fatalRes := compileFatalTrackerRegexes(cfg.FatalTrackerPatterns)
	policies, _ := a.sub.store.ListManagementPolicies(ctx, true)
	subCache := make(map[int64]*ContentSubscription)
	getSub := func(id int64) *ContentSubscription {
		if s, ok := subCache[id]; ok {
			return s
		}
		s, gErr := a.sub.store.GetContent(ctx, id)
		if gErr != nil {
			subCache[id] = nil
			return nil
		}
		subCache[id] = s
		return s
	}

	retentionDur := time.Duration(max(1, cfg.FingerprintRetentionHours)) * time.Hour

	for _, d := range dispatches {
		if ctx.Err() != nil {
			break
		}
		if filterSubID > 0 && d.SubscriptionID != filterSubID {
			continue
		}
		ih := strings.ToLower(strings.TrimSpace(d.InfoHash))
		if ih == "" {
			continue
		}
		sub := getSub(d.SubscriptionID)
		if sub == nil {
			continue
		}
		if IsDomainExcluded(*sub, DomainDownloadMonitor, policies) {
			continue
		}
		if d.ClientID > 0 && !reachable[d.ClientID] {
			continue
		}

		task, found := taskByKey[fmt.Sprintf("%d:%s", d.ClientID, ih)]
		if !found {
			task, found = taskByKey[ih]
		}

		// Case 1: Manual torrent deletion detection.
		if !found {
			if !cfg.DetectManualDelete || sub.Status != StatusActive {
				continue
			}
			recentRetries, _ := a.sub.store.CountRecentRetriesForSubscription(ctx, sub.ID, now)
			reason := "检测到下载器中种子已被外部/人工删除"
			cleaned++
			if effectiveDryRun {
				notes = append(notes, fmt.Sprintf("订阅 #%d %s (%s) [Dry-Run]", sub.ID, reason, d.TorrentTitle))
				continue
			}
			_ = a.sub.store.RecordDeletedFingerprint(ctx, DeletedFingerprint{
				SubscriptionID:   sub.ID,
				InfoHash:         ih,
				TorrentGUID:      d.TorrentGUID,
				TitleFingerprint: d.TorrentTitle,
				Provider:         d.SiteName,
				Reason:           reason,
				RetryCount:       recentRetries + 1,
				CreatedAt:        now.Format(time.RFC3339Nano),
				ExpiresAt:        now.Add(retentionDur).Format(time.RFC3339Nano),
			})
			_ = a.deps.PTBridge.MarkDispatchReplaced(ctx, sub.ID, ih, reason)
			_ = a.setPendingSource(ctx, sub.ID, PendingSourceDownload, false, "", "", reason)
			if recentRetries < cfg.StalledRetryLimit {
				a.sub.WakeAutoContentCheck()
			}
			a.notify(ctx, fmt.Sprintf("dm_manual_del:%d:%s", sub.ID, ih),
				fmt.Sprintf("[订阅助手] %s: %s (%s)", sub.Title, reason, d.TorrentTitle))
			continue
		}

		// Completed or seeding tasks are healthy.
		if task.Progress >= 100 || strings.EqualFold(task.State, "seeding") || strings.EqualFold(task.State, "completed") {
			continue
		}

		// Protection 1: excluded tags (H&R, 保种, keep, etc.).
		if protectedTag, isProtected := hasExcludedTag(task.Tags, cfg.ExcludedTags); isProtected {
			notes = append(notes, fmt.Sprintf("订阅 #%d 种子受标签保护 (%s)，跳过清理: %s", sub.ID, protectedTag, task.Name))
			continue
		}

		// Protection 2: active upload115 job (queued/hashing/uploading).
		if a.deps.Upload115Checker != nil {
			if uploading, uErr := a.deps.Upload115Checker.IsInfoHashUploading(ctx, ih); uErr == nil && uploading {
				notes = append(notes, fmt.Sprintf("订阅 #%d 种子正在上传 115，跳过清理: %s", sub.ID, task.Name))
				continue
			}
		}

		// Evaluate fatal tracker errors lazily (only for problematic states or zero seeds).
		cleanupReason := ""
		trackerMsg := strings.TrimSpace(task.TrackerMessage)
		if trackerMsg == "" && shouldInspectTrackerLazy(task) {
			if fetched, fErr := a.deps.Downloader.FetchTrackerError(ctx, task.ClientID, task.Hash); fErr == nil {
				trackerMsg = strings.TrimSpace(fetched)
			}
		}
		if trackerMsg != "" {
			for _, re := range fatalRes {
				if re.MatchString(trackerMsg) {
					cleanupReason = fmt.Sprintf("Tracker 致命错误: %s", trackerMsg)
					break
				}
			}
		}

		// Evaluate stalled download progress window (with queue grace multiplier).
		if cleanupReason == "" && task.Progress < cfg.StalledProgressThreshold {
			anchor := task.AddedAt
			if anchor.IsZero() {
				anchor = d.CreatedAt
			}
			if !anchor.IsZero() {
				windowMin := float64(max(1, cfg.StalledWindowMinutes))
				if task.IsQueued || strings.EqualFold(task.State, "queuedDL") || strings.EqualFold(task.State, "queued") {
					windowMin *= maxFloat(1, cfg.QueueGraceMultiplier)
				}
				if now.Sub(anchor) >= time.Duration(windowMin*float64(time.Minute)) {
					cleanupReason = fmt.Sprintf("下载停滞 %.1f%% 超过 %.0f 分钟", task.Progress, windowMin)
				}
			}
		}

		if cleanupReason == "" {
			continue
		}

		recentRetries, _ := a.sub.store.CountRecentRetriesForSubscription(ctx, sub.ID, now)
		if recentRetries >= cfg.StalledRetryLimit {
			notes = append(notes, fmt.Sprintf("订阅 #%d 已达清理重试上限 (%d)，仅告警: %s (%s)", sub.ID, cfg.StalledRetryLimit, cleanupReason, task.Name))
			continue
		}

		cleaned++
		if effectiveDryRun {
			notes = append(notes, fmt.Sprintf("订阅 #%d 拟清理异常种子 [Dry-Run]: %s (%s)", sub.ID, cleanupReason, task.Name))
			continue
		}

		if delErr := a.deps.Downloader.DeleteTask(ctx, task.ClientID, task.Hash, cfg.DeleteFilesOnCleanup); delErr != nil {
			notes = append(notes, fmt.Sprintf("订阅 #%d 删除异常种子失败: %v", sub.ID, delErr))
			continue
		}

		_ = a.sub.store.RecordDeletedFingerprint(ctx, DeletedFingerprint{
			SubscriptionID:   sub.ID,
			InfoHash:         ih,
			TorrentGUID:      d.TorrentGUID,
			TitleFingerprint: firstNonEmpty(task.Name, d.TorrentTitle),
			Provider:         d.SiteName,
			Reason:           cleanupReason,
			RetryCount:       recentRetries + 1,
			CreatedAt:        now.Format(time.RFC3339Nano),
			ExpiresAt:        now.Add(retentionDur).Format(time.RFC3339Nano),
		})
		_ = a.deps.PTBridge.MarkDispatchReplaced(ctx, sub.ID, ih, cleanupReason)
		_ = a.setPendingSource(ctx, sub.ID, PendingSourceDownload, false, "", "", cleanupReason)
		a.sub.WakeAutoContentCheck()
		a.notify(ctx, fmt.Sprintf("dm_cleaned:%d:%s", sub.ID, ih),
			fmt.Sprintf("[订阅助手] 已清理异常种子并触发重搜: %s / %s (%s)", sub.Title, cleanupReason, task.Name))
	}

	return cleaned, notes, nil
}

func compileFatalTrackerRegexes(patterns []string) []*regexp.Regexp {
	out := make([]*regexp.Regexp, 0, len(patterns))
	for _, pat := range patterns {
		if re, err := regexp.Compile(pat); err == nil {
			out = append(out, re)
		}
	}
	return out
}

func hasExcludedTag(tags, excluded []string) (string, bool) {
	if len(tags) == 0 || len(excluded) == 0 {
		return "", false
	}
	for _, tag := range tags {
		lt := strings.ToLower(strings.TrimSpace(tag))
		if lt == "" {
			continue
		}
		for _, ex := range excluded {
			le := strings.ToLower(strings.TrimSpace(ex))
			if le != "" && lt == le {
				return tag, true
			}
		}
	}
	return "", false
}

func shouldInspectTrackerLazy(task AssistantDownloadTask) bool {
	if task.Seeds <= 0 {
		return true
	}
	switch strings.ToLower(strings.TrimSpace(task.State)) {
	case "stalleddl", "error", "missingfiles", "metadl", "checkingdl", "stalled", "unknown":
		return true
	default:
		return false
	}
}

func maxFloat(a, b float64) float64 {
	if a > b {
		return a
	}
	return b
}
