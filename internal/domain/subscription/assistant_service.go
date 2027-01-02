package subscription

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// AssistantService orchestrates all 7 backend domains of Subscription Assistant Enhanced.
type AssistantService struct {
	sub  *Service
	deps AssistantDeps

	running atomic.Bool

	schedMu          sync.Mutex
	lastLifecycleRun time.Time
	lastDownloadRun  time.Time
	lastPostcheckRun time.Time

	notifyMu          sync.Mutex
	notifyCooldowns   map[string]time.Time
	recogDigestCount  int
	recogDigestLast   string
	recogDigestSentAt time.Time
}

func newAssistantService(sub *Service) *AssistantService {
	return &AssistantService{
		sub:             sub,
		notifyCooldowns: make(map[string]time.Time),
	}
}

func (a *AssistantService) now() time.Time {
	if a != nil && a.sub != nil && a.sub.nowFn != nil {
		return a.sub.nowFn()
	}
	return time.Now().UTC()
}

// AttachDeps wires optional runtime gateways into the assistant.
func (a *AssistantService) AttachDeps(deps AssistantDeps) {
	if a == nil {
		return
	}
	a.deps = deps
}

// Tick is invoked every minute by Service.StartContentAutoScheduler.
// Lightweight lifecycle/download/postcheck runs execute outside WithRunSlot;
// PausedProbe acquires WithRunSlot solely around actual search/transfer calls.
func (a *AssistantService) Tick(ctx context.Context) {
	if a == nil || a.sub == nil || a.sub.store == nil {
		return
	}
	cfg, err := a.sub.store.GetAssistantConfig(ctx)
	if err != nil || !cfg.Enabled {
		return
	}
	now := a.now().UTC()

	a.schedMu.Lock()
	runLifecycle := a.lastLifecycleRun.IsZero() || now.Sub(a.lastLifecycleRun) >= time.Duration(max(5, cfg.IntervalMinutes))*time.Minute
	runDownload := a.lastDownloadRun.IsZero() || now.Sub(a.lastDownloadRun) >= time.Duration(max(5, cfg.DownloadCheckIntervalMinutes))*time.Minute
	runPostcheck := a.lastPostcheckRun.IsZero() || now.Sub(a.lastPostcheckRun) >= time.Duration(max(1, cfg.PostcheckIntervalHours))*time.Hour
	if runLifecycle {
		a.lastLifecycleRun = now
	}
	if runDownload {
		a.lastDownloadRun = now
	}
	if runPostcheck {
		a.lastPostcheckRun = now
	}
	a.schedMu.Unlock()

	if runLifecycle {
		_, _ = a.RunOnce(ctx, AssistantRunRequest{Scope: AssistantScopeLifecycle}, "scheduled")
		_, _ = a.RunOnce(ctx, AssistantRunRequest{Scope: AssistantScopePausedProbe}, "scheduled")
	}
	if runDownload {
		_, _ = a.RunOnce(ctx, AssistantRunRequest{Scope: AssistantScopeDownloadMonitor}, "scheduled")
	}
	if runPostcheck {
		_, _ = a.RunOnce(ctx, AssistantRunRequest{Scope: AssistantScopePostcheck}, "scheduled")
	}
}

// RunOnce executes one bounded assistant run for the requested scope.
func (a *AssistantService) RunOnce(ctx context.Context, req AssistantRunRequest, triggerMode string) (*AssistantRunResult, error) {
	if a == nil || a.sub == nil || a.sub.store == nil {
		return nil, ErrInvalidArgument
	}
	scope := strings.ToLower(strings.TrimSpace(req.Scope))
	if scope == "" {
		scope = AssistantScopeAll
	}
	switch scope {
	case AssistantScopeAll, AssistantScopeLifecycle, AssistantScopePostcheck, AssistantScopeDownloadMonitor, AssistantScopePausedProbe:
	default:
		return nil, fmt.Errorf("%w: scope 仅支持 all / lifecycle / postcheck / download_monitor / paused_probe", ErrInvalidArgument)
	}
	if !a.running.CompareAndSwap(false, true) {
		return nil, ErrAutoRunInProgress
	}
	defer a.running.Store(false)

	cfg, err := a.sub.store.GetAssistantConfig(ctx)
	if err != nil {
		return nil, err
	}
	dryRun := cfg.DryRun
	if req.DryRun != nil {
		dryRun = *req.DryRun
	}
	if strings.TrimSpace(triggerMode) == "" {
		triggerMode = "manual"
	}

	now := a.now().UTC()
	run := AssistantRun{
		TriggerMode: triggerMode,
		DomainScope: scope,
		DryRun:      dryRun,
		Status:      "running",
		StartedAt:   now.Format(time.RFC3339Nano),
		Summary:     map[string]any{},
	}
	if id, cErr := a.sub.store.CreateAssistantRun(ctx, run); cErr == nil {
		run.ID = id
	}

	var notes []string
	var runErr error

	if scope == AssistantScopeAll || scope == AssistantScopeLifecycle {
		sc, pend, paused, resumed, vetoed, washExp, lNotes, lErr := a.runLifecyclePass(ctx, cfg, dryRun, req.SubscriptionID)
		run.ScannedCount += sc
		run.PendingCount += pend
		run.PausedCount += paused
		run.ResumedCount += resumed
		run.GuardVetoedCount += vetoed
		run.WashExpiredCount += washExp
		notes = append(notes, lNotes...)
		if lErr != nil {
			runErr = lErr
		}
		if !dryRun {
			_, _ = a.sub.store.PurgeExpiredRecognitionAudits(ctx, cfg.RecognitionAuditRetentionDays, now)
		}
	}

	if (scope == AssistantScopeAll || scope == AssistantScopePostcheck) && runErr == nil {
		_, reopened, pNotes, pErr := a.RunPostcheck(ctx, cfg, dryRun, req.SubscriptionID)
		run.ReopenedCount += reopened
		notes = append(notes, pNotes...)
		if pErr != nil {
			runErr = pErr
		}
	}

	if (scope == AssistantScopeAll || scope == AssistantScopePausedProbe) && runErr == nil {
		probed, resumed, prNotes, prErr := a.RunPausedProbe(ctx, cfg, dryRun, req.SubscriptionID)
		run.Summary["probed_count"] = probed
		run.ResumedCount += resumed
		notes = append(notes, prNotes...)
		if prErr != nil {
			runErr = prErr
		}
	}

	if (scope == AssistantScopeAll || scope == AssistantScopeDownloadMonitor) && runErr == nil {
		cleaned, dNotes, dErr := a.RunDownloadMonitor(ctx, cfg, dryRun, req.SubscriptionID)
		run.TorrentsCleanedCount += cleaned
		notes = append(notes, dNotes...)
		if dErr != nil {
			runErr = dErr
		}
	}

	run.FinishedAt = a.now().UTC().Format(time.RFC3339Nano)
	if runErr != nil {
		run.Status = "error"
		run.ErrorMessage = runErr.Error()
	} else {
		run.Status = "ok"
	}
	if len(notes) > 0 {
		run.Summary["notes_count"] = len(notes)
	}
	if run.ID > 0 {
		_ = a.sub.store.UpdateAssistantRun(ctx, run)
	}
	return &AssistantRunResult{Run: run, Notes: notes}, runErr
}

func (a *AssistantService) runLifecyclePass(
	ctx context.Context,
	cfg AssistantConfig,
	dryRun bool,
	filterSubID int64,
) (scanned, pending, paused, resumed, vetoed, washExpired int, notes []string, err error) {
	subs, err := a.sub.store.ListAllContents(ctx)
	if err != nil {
		return 0, 0, 0, 0, 0, 0, nil, err
	}
	policies, _ := a.sub.store.ListManagementPolicies(ctx, true)

	for _, sub := range subs {
		if ctx.Err() != nil {
			break
		}
		if filterSubID > 0 && sub.ID != filterSubID {
			continue
		}
		scanned++

		if sub.Status == StatusWashPending {
			exp, msg, wErr := a.CheckAndExpireWash(ctx, sub, dryRun)
			if wErr != nil {
				notes = append(notes, fmt.Sprintf("订阅 #%d 洗版超时检测失败: %v", sub.ID, wErr))
				continue
			}
			if exp {
				washExpired++
				notes = append(notes, fmt.Sprintf("订阅 #%d %s", sub.ID, msg))
			}
			continue
		}
		if sub.Status == StatusCompleted {
			continue
		}

		ls, _ := a.sub.store.GetLifecycleState(ctx, sub.ID)
		if ls == nil {
			ls = &SubscriptionLifecycleState{SubscriptionID: sub.ID}
		}

		// Never override manual/external pauses.
		if sub.Status == StatusPaused && !ls.ManagedPaused {
			continue
		}

		var meta *TMDBMediaMetadata
		if a.deps.TMDB != nil && sub.TMDBID > 0 {
			if m, mErr := a.deps.TMDB.GetMediaMetadata(ctx, sub.MediaType, sub.TMDBID, sub.Season); mErr == nil && m != nil {
				meta = m
				if sub.MediaType == "tv" && !dryRun {
					_ = a.ObserveVolatility(ctx, sub, meta)
				}
			}
		}

		// Pause arbitration (skipped when pause domain is excluded by policy).
		preAirActive := false
		if !IsDomainExcluded(sub, DomainPause, policies) {
			pd := a.EvaluatePauseForSubscription(ctx, sub, ls, cfg, meta)
			if pd.Reason == PauseReasonPreAir {
				preAirActive = true
			}
			if pd.Reason == PauseReasonNoDownload && pd.Action == NoDownloadActionComplete {
				paused++
				notes = append(notes, fmt.Sprintf("订阅 #%d %s", sub.ID, pd.Detail))
				_ = a.completeByNoDownload(ctx, sub, pd.Detail, dryRun)
				continue
			}
			changed, pErr := a.ApplyPauseDecision(ctx, sub, pd.Reason, pd.WakeAt, pd.Detail, pd.Archive, dryRun)
			if pErr != nil {
				notes = append(notes, fmt.Sprintf("订阅 #%d 暂停仲裁失败: %v", sub.ID, pErr))
				continue
			}
			switch changed {
			case "paused", "would_pause":
				paused++
				notes = append(notes, fmt.Sprintf("订阅 #%d %s (%s)", sub.ID, pd.Detail, changed))
				continue
			case "resumed", "would_resume":
				resumed++
				notes = append(notes, fmt.Sprintf("订阅 #%d 自动唤醒 (%s)", sub.ID, changed))
			}
		}

		// Reconcile pending sources for active subscriptions.
		if sub.Status == StatusActive {
			sources, rErr := a.ReconcilePendingSources(ctx, sub, cfg, meta, preAirActive, policies, dryRun)
			if rErr != nil {
				notes = append(notes, fmt.Sprintf("订阅 #%d 待定状态更新失败: %v", sub.ID, rErr))
				continue
			}
			if len(sources) > 0 {
				pending++
			}
			if slices.Contains(sources, PendingSourceGuard) {
				vetoed++
			}
		}
	}
	return scanned, pending, paused, resumed, vetoed, washExpired, notes, nil
}

// Summary returns the compact dashboard summary for /subscriptions and /plugins.
func (a *AssistantService) Summary(ctx context.Context) (*AssistantSummary, error) {
	cfg, err := a.sub.store.GetAssistantConfig(ctx)
	if err != nil {
		return nil, err
	}
	counts, _ := a.sub.store.BuildLifecycleSummary(ctx)
	if counts == nil {
		counts = &LifecycleSummary{}
	}
	now := a.now().UTC()
	recog24h, _ := a.sub.store.CountRecognitionAudits24h(ctx, now)
	fps, _ := a.sub.store.ListDeletedFingerprints(ctx, 0, true)
	snaps, _ := a.sub.store.ListCompletionSnapshots(ctx, 0, true)
	policies, _ := a.sub.store.ListManagementPolicies(ctx, false)
	lastRun, _ := a.sub.store.GetLatestAssistantRun(ctx)

	return &AssistantSummary{
		Enabled:            cfg.Enabled,
		DryRun:             cfg.DryRun,
		Running:            a.running.Load(),
		RecognitionMode:    cfg.RecognitionMode,
		CompletionMode:     cfg.CompletionGuardMode,
		DownloadDryRun:     cfg.DownloadMonitorDryRun,
		LastRun:            lastRun,
		LifecycleCounts:    *counts,
		Recognition24h:     recog24h,
		ActiveFingerprints: len(fps),
		ActiveSnapshots:    len(snaps),
		PoliciesCount:      len(policies),
	}, nil
}

// ResetSubscriptionState resets selected assistant state facets for a single subscription.
func (a *AssistantService) ResetSubscriptionState(ctx context.Context, subID int64, req AssistantStateResetRequest) (*SubscriptionLifecycleView, error) {
	sub, err := a.sub.store.GetContent(ctx, subID)
	if err != nil {
		return nil, err
	}
	ls, err := a.sub.store.GetLifecycleState(ctx, subID)
	if err != nil {
		return nil, err
	}
	if ls == nil {
		ls = &SubscriptionLifecycleState{SubscriptionID: subID}
	}
	if req.ClearPauseLock {
		ls.PauseReason = PauseReasonNone
		ls.ManagedPaused = false
		ls.PausedSinceAt = ""
		ls.WakeAt = ""
		ls.NextProbeAt = ""
		ls.Archived = false
	}
	if req.ClearPending {
		ls.PendingSources = []string{}
		ls.GuardStartedAt = ""
		ls.GuardDeadlineAt = ""
	}
	if req.ClearPauseLock || req.ClearPending {
		ls.LastReason = "管理员已重置助手状态"
		if err := a.sub.store.UpsertLifecycleState(ctx, *ls); err != nil {
			return nil, err
		}
	}
	if req.ClearFingerprints {
		if err := a.sub.store.DeleteFingerprintsForSubscription(ctx, subID); err != nil {
			return nil, err
		}
	}
	if req.ClearSnapshot {
		if err := a.sub.store.DeleteCompletionSnapshot(ctx, subID); err != nil {
			return nil, err
		}
	}
	cfg, _ := a.sub.store.GetAssistantConfig(ctx)
	policies, _ := a.sub.store.ListManagementPolicies(ctx, true)
	view := a.sub.store.BuildLifecycleView(*sub, ls, cfg, policies)
	if view == nil {
		view = &SubscriptionLifecycleView{}
	}
	return view, nil
}

// ResetScope clears assistant operational tables by scope.
func (a *AssistantService) ResetScope(ctx context.Context, scope string) (int64, error) {
	switch strings.ToLower(strings.TrimSpace(scope)) {
	case ResetScopeFingerprints:
		res, err := a.sub.store.writer.ExecContext(ctx, `DELETE FROM subscription_deleted_fingerprints`)
		if err != nil {
			return 0, err
		}
		return res.RowsAffected()
	case ResetScopeSnapshots:
		res, err := a.sub.store.writer.ExecContext(ctx, `DELETE FROM subscription_completion_snapshots`)
		if err != nil {
			return 0, err
		}
		return res.RowsAffected()
	case ResetScopeAudits:
		res, err := a.sub.store.writer.ExecContext(ctx, `DELETE FROM subscription_recognition_audits`)
		if err != nil {
			return 0, err
		}
		return res.RowsAffected()
	case ResetScopeAllManagedStates:
		res, err := a.sub.store.writer.ExecContext(ctx, `
			DELETE FROM subscription_lifecycle_states
			WHERE pause_reason != 'external'
		`)
		if err != nil {
			return 0, err
		}
		return res.RowsAffected()
	default:
		return 0, fmt.Errorf("%w: scope 仅支持 fingerprints / snapshots / audits / all_managed_states", ErrInvalidArgument)
	}
}

func (a *AssistantService) notify(ctx context.Context, eventKey, message string) {
	if a == nil || a.deps.Notifier == nil {
		return
	}
	cfg, err := a.sub.store.GetAssistantConfig(ctx)
	if err != nil || !cfg.NotifyEnabled {
		return
	}
	now := a.now().UTC()
	a.notifyMu.Lock()
	if last, ok := a.notifyCooldowns[eventKey]; ok && now.Sub(last) < 15*time.Minute {
		a.notifyMu.Unlock()
		return
	}
	a.notifyCooldowns[eventKey] = now
	if len(a.notifyCooldowns) > 512 {
		for k, ts := range a.notifyCooldowns {
			if now.Sub(ts) > 2*time.Hour {
				delete(a.notifyCooldowns, k)
			}
		}
	}
	a.notifyMu.Unlock()
	_ = a.deps.Notifier(ctx, eventKey, message)
}
