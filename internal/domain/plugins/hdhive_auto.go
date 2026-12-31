package plugins

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	hdhiveAutoCheckinWindowMinutes = 30
	hdhiveAutoCheckinTicker        = time.Minute
	hdhiveFBZSyncInterval          = 15 * time.Minute
)

// hdhiveAutoState guards the daily auto-checkin run and its background loop.
type hdhiveAutoState struct {
	mu      sync.Mutex
	cancel  context.CancelFunc
	wg      sync.WaitGroup
	lastDay string
	running bool
}

// StartHDHiveAutoCheckin launches the background loop that performs the daily
// HDHive check-in during the 00:00–00:30 local time window.
func (s *Service) StartHDHiveAutoCheckin(ctx context.Context) {
	if s == nil {
		return
	}
	s.hdhiveAutoMu.Lock()
	if s.hdhiveAutoCancel != nil {
		s.hdhiveAutoMu.Unlock()
		return
	}
	runCtx, cancel := context.WithCancel(ctx)
	s.hdhiveAutoCancel = cancel
	s.hdhiveAutoWG.Add(1)
	s.hdhiveAutoMu.Unlock()

	go func() {
		defer s.hdhiveAutoWG.Done()
		ticker := time.NewTicker(hdhiveAutoCheckinTicker)
		defer ticker.Stop()
		syncTicker := time.NewTicker(hdhiveFBZSyncInterval)
		defer syncTicker.Stop()
		for {
			select {
			case <-runCtx.Done():
				return
			case <-ticker.C:
				s.maybeRunHDHiveAutoCheckin(runCtx)
			case <-syncTicker.C:
				s.syncFBZCheckinState(runCtx)
			}
		}
	}()
	if s.logger != nil {
		s.logger.Info("HDHive 自动签到调度器已启动")
	}
}

// StopHDHiveAutoCheckin stops the background auto-checkin loop.
func (s *Service) StopHDHiveAutoCheckin() {
	if s == nil {
		return
	}
	s.hdhiveAutoMu.Lock()
	cancel := s.hdhiveAutoCancel
	s.hdhiveAutoCancel = nil
	s.hdhiveAutoMu.Unlock()
	if cancel != nil {
		cancel()
		s.hdhiveAutoWG.Wait()
	}
}

func (s *Service) syncFBZCheckinState(ctx context.Context) {
	if s == nil || s.store == nil {
		return
	}
	def, err := s.GetPlugin(ctx, "hdhive")
	if err != nil || !def.Enabled {
		return
	}
	if s.HDHiveSource(ctx) != "fbz" {
		return
	}
	client := s.activeHDHiveClient(ctx)
	slotMgr, ok := client.(HDHiveFBZSlotManager)
	if !ok || client == nil || !client.Configured() {
		return
	}
	slots, supported, err := slotMgr.ListFBZSlots(ctx)
	if err != nil {
		if s.logger != nil {
			s.logger.WarnRateLimited(ctx, "hdhive:fbz_checkin_sync", "定期同步 FBZ 影巢签到状态失败", "error", err.Error())
		}
		return
	}
	if !supported || len(slots) == 0 {
		return
	}
	s.syncFBZSlotsCheckinHistory(ctx, slots)
	s.syncPrimaryFBZSlotConfigToLocal(ctx, slots)
}

func (s *Service) maybeRunHDHiveAutoCheckin(ctx context.Context) {
	if s == nil {
		return
	}
	if !s.configBool(ctx, "hdhive", "auto_checkin", false) {
		return
	}
	now := s.nowFn().In(time.Local)
	if now.Hour() != 0 || now.Minute() > hdhiveAutoCheckinWindowMinutes {
		return
	}
	today := now.Format("2006-01-02")
	s.hdhiveAutoMu.Lock()
	if s.hdhiveAutoLastDay == today || s.hdhiveAutoRunning {
		s.hdhiveAutoMu.Unlock()
		return
	}
	s.hdhiveAutoLastDay = today
	s.hdhiveAutoRunning = true
	s.hdhiveAutoMu.Unlock()

	defer func() {
		s.hdhiveAutoMu.Lock()
		s.hdhiveAutoRunning = false
		s.hdhiveAutoMu.Unlock()
	}()
	results, err := s.AutoCheckinHDHive(ctx)
	if err != nil {
		if s.logger != nil {
			s.logger.WarnRateLimited(ctx, "hdhive:auto_checkin", "HDHive 自动签到失败", "error", err.Error())
		}
		return
	}
	if s.logger != nil {
		s.logger.Info("HDHive 自动签到完成", "results", len(results))
	}
}

// AutoCheckinHDHive runs the daily check-in for all enabled accounts. When the
// plugin reuses an FBZ-owned account and has no local account rows, it checks
// in the primary/reused account.
func (s *Service) AutoCheckinHDHive(ctx context.Context) ([]HDHiveCheckinRecord, error) {
	def, err := s.GetPlugin(ctx, "hdhive")
	if err != nil {
		return nil, err
	}
	if !def.Enabled {
		return nil, ErrPluginDisabled
	}
	mode := strings.TrimSpace(s.configString(ctx, "hdhive", "checkin_mode", "normal"))
	if mode == "" {
		mode = "normal"
	}
	var accounts []compatHDHiveAccount
	source := s.HDHiveSource(ctx)
	if source == "fbz" {
		if slotMgr, ok := s.activeHDHiveClient(ctx).(HDHiveFBZSlotManager); ok {
			if slots, supported, sErr := slotMgr.ListFBZSlots(ctx); sErr == nil && supported {
				managedCount := 0
				for _, slot := range slots {
					modeVal := strings.ToLower(strings.TrimSpace(slot.AutoCheckinMode))
					if slot.Bound && modeVal != "" && modeVal != "off" {
						managedCount++
					}
				}
				if managedCount > 0 {
					msg := fmt.Sprintf("FBZ 侧已启用 %d 个绑定槽位的错峰自动签到，已跳过 MediaHub 本地重复签到", managedCount)
					if s.logger != nil {
						s.logger.Info(msg, "fbz_auto_checkin_slots", managedCount)
					}
					s.store.appendLog(ctx, "hdhive", "info", msg)
					return []HDHiveCheckinRecord{}, nil
				}
			}
		}
	}
	if source != "direct" && source != "fbz" {
		accounts, _ = s.listHDHiveAccounts(ctx)
	}
	type target struct {
		accountID string
		mode      string
	}
	targets := make([]target, 0, len(accounts))
	for _, acc := range accounts {
		if !acc.Authorized || !acc.CheckinEnabled {
			continue
		}
		accMode := strings.TrimSpace(acc.CheckinMode)
		if accMode == "" {
			accMode = mode
		}
		targets = append(targets, target{accountID: fmt.Sprintf("%d", acc.ID), mode: accMode})
	}
	if len(targets) == 0 {
		targets = append(targets, target{accountID: "primary", mode: mode})
	}
	results := make([]HDHiveCheckinRecord, 0, len(targets))
	for _, t := range targets {
		rec, err := s.CheckinHDHive(ctx, HDHiveCheckinRequest{
			AccountID:   t.accountID,
			Mode:        t.mode,
			TriggerType: "auto",
		})
		if err != nil {
			if s.logger != nil {
				s.logger.WarnRateLimited(ctx, "hdhive:auto_checkin:account", "HDHive 自动签到账号失败", "account_id", t.accountID, "error", err.Error())
			}
			continue
		}
		rec.TriggerType = "auto"
		results = append(results, rec)
	}
	return results, nil
}

func (s *Service) handleHDHiveAutoCheckin(w http.ResponseWriter, r *http.Request) {
	results, err := s.AutoCheckinHDHive(r.Context())
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":   "success",
		"success":  true,
		"results":  results,
		"checkins": results,
		"total":    len(results),
		"message":  fmt.Sprintf("自动签到完成，共处理 %d 个账号", len(results)),
	})
}
