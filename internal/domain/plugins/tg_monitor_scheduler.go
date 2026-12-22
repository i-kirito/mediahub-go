package plugins

import (
	"context"
	"errors"
	"time"
)

const tgMonitorInitialDelay = 20 * time.Second

// StartTGChannelMonitor launches the single background worker for channel scans.
func (s *Service) StartTGChannelMonitor(ctx context.Context) {
	if s == nil {
		return
	}
	s.tgWorkerMu.Lock()
	defer s.tgWorkerMu.Unlock()
	if s.tgMonitorRunningLocked() {
		return
	}
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	s.tgWorkerDone = done
	s.tgWorkerStop = func() {
		cancel()
		<-done
	}
	go func() {
		defer close(done)
		timer := time.NewTimer(tgMonitorInitialDelay)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		s.runTGMonitor(ctx, 5*time.Second, time.Minute)
	}()
	if s.logger != nil {
		s.logger.Info("TG 频道监控补缺后台轮询已启动")
	}
}

func (s *Service) StopTGChannelMonitor() {
	if s == nil {
		return
	}
	s.tgWorkerMu.Lock()
	stop := s.tgWorkerStop
	s.tgWorkerMu.Unlock()
	if stop != nil {
		stop()
	}
}

func (s *Service) tgMonitorRunning() bool {
	s.tgWorkerMu.Lock()
	defer s.tgWorkerMu.Unlock()
	return s.tgMonitorRunningLocked()
}

func (s *Service) tgMonitorRunningLocked() bool {
	if s.tgWorkerDone == nil {
		return false
	}
	select {
	case <-s.tgWorkerDone:
		return false
	default:
		return true
	}
}

func (s *Service) runTGMonitor(ctx context.Context, poll, intervalUnit time.Duration) {
	ticker := time.NewTicker(poll)
	defer ticker.Stop()
	last := s.tgMonitorTick(ctx, s.lastTGScan(ctx), intervalUnit)
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			last = s.tgMonitorTick(ctx, last, intervalUnit)
		}
	}
}

func (s *Service) lastTGScan(ctx context.Context) time.Time {
	channels, _, _ := s.activeTGChannels(ctx)
	var last time.Time
	for _, ch := range channels {
		if at, err := time.Parse(time.RFC3339, ch.LastScanAt); err == nil && at.After(last) {
			last = at
		}
	}
	if now := s.nowFn(); last.After(now) {
		return now
	}
	return last
}

func (s *Service) tgMonitorTick(ctx context.Context, last time.Time, intervalUnit time.Duration) (next time.Time) {
	if ctx.Err() != nil {
		return last
	}
	defer func() {
		if recover() != nil {
			next = s.nowFn()
			if s.logger != nil {
				s.logger.Error("TG scheduled scan panicked")
			}
		}
	}()
	def, err := s.GetPlugin(ctx, tgMonitorID)
	if err != nil {
		return last
	}
	if !def.Enabled {
		return time.Time{}
	}
	if now := s.nowFn(); !last.IsZero() && now.Sub(last) < time.Duration(s.tgIntervalMinutes(ctx))*intervalUnit {
		return last
	}
	limit := s.configInt(ctx, tgMonitorID, "initial_limit", 20)
	if limit < 1 || limit > 50 {
		limit = 20
	}
	scanCtx, cancel := context.WithTimeout(ctx, 8*time.Minute)
	defer cancel()
	_, err = s.ScanTGChannels(scanCtx, TGScanRequest{Limit: limit, scheduled: true})
	if errors.Is(err, errTGScanBusy) {
		return last
	}
	if err != nil && ctx.Err() == nil && !errors.Is(err, ErrPluginDisabled) && s.logger != nil {
		s.logger.WarnRateLimited(ctx, tgMonitorID+":scheduled_scan", "TG scheduled scan did not complete")
	}
	return s.nowFn()
}

func (s *Service) tgIntervalMinutes(ctx context.Context) int {
	minutes := s.configInt(ctx, tgMonitorID, "interval_minutes", 0)
	if minutes <= 0 {
		minutes = s.configInt(ctx, tgMonitorID, "scan_interval_min", 30)
	}
	return min(max(minutes, 5), 120)
}
