package plugins

import (
	"context"
	"time"
)

const (
	tgMonitorInitialDelay = 20 * time.Second
	tgMonitorMinInterval  = 5 * time.Minute
	tgMonitorMaxInterval  = 120 * time.Minute
)

// StartTGChannelMonitor launches the background polling loop for tg_channel_monitor.
// It runs an initial scan shortly after startup and then repeats every configured
// interval_minutes (default 10m, clamped to 5..120m) while the plugin is enabled.
func (s *Service) StartTGChannelMonitor(ctx context.Context) {
	if s == nil {
		return
	}
	s.tgMonitorMu.Lock()
	if s.tgMonitorCancel != nil {
		s.tgMonitorMu.Unlock()
		return
	}
	runCtx, cancel := context.WithCancel(ctx)
	s.tgMonitorCancel = cancel
	s.tgMonitorWG.Add(1)
	s.tgMonitorMu.Unlock()

	go func() {
		defer s.tgMonitorWG.Done()
		initTimer := time.NewTimer(tgMonitorInitialDelay)
		select {
		case <-runCtx.Done():
			initTimer.Stop()
			return
		case <-initTimer.C:
		}
		s.runTGMonitorScheduledTick(runCtx)

		for runCtx.Err() == nil {
			interval := s.tgMonitorInterval(runCtx)
			timer := time.NewTimer(interval)
			select {
			case <-runCtx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
			s.runTGMonitorScheduledTick(runCtx)
		}
	}()
	if s.logger != nil {
		s.logger.Info("TG 频道监控补缺后台轮询已启动")
	}
}

// StopTGChannelMonitor gracefully stops the background channel polling loop.
func (s *Service) StopTGChannelMonitor() {
	if s == nil {
		return
	}
	s.tgMonitorMu.Lock()
	cancel := s.tgMonitorCancel
	s.tgMonitorCancel = nil
	s.tgMonitorMu.Unlock()
	if cancel != nil {
		cancel()
		s.tgMonitorWG.Wait()
	}
}

func (s *Service) tgMonitorWorkerAlive() bool {
	if s == nil {
		return false
	}
	s.tgMonitorMu.Lock()
	alive := s.tgMonitorCancel != nil
	s.tgMonitorMu.Unlock()
	return alive
}

func (s *Service) tgMonitorInterval(ctx context.Context) time.Duration {
	mins := s.configInt(ctx, "tg_channel_monitor", "interval_minutes", 10)
	d := time.Duration(mins) * time.Minute
	if d < tgMonitorMinInterval {
		return tgMonitorMinInterval
	}
	if d > tgMonitorMaxInterval {
		return tgMonitorMaxInterval
	}
	return d
}

func (s *Service) runTGMonitorScheduledTick(ctx context.Context) {
	if s == nil || ctx.Err() != nil {
		return
	}
	def, err := s.GetPlugin(ctx, "tg_channel_monitor")
	if err != nil || !def.Enabled {
		return
	}
	limit := s.configInt(ctx, "tg_channel_monitor", "initial_limit", 20)
	if limit <= 0 || limit > 50 {
		limit = 20
	}
	scanCtx, cancel := context.WithTimeout(ctx, 8*time.Minute)
	defer cancel()
	res, err := s.ScanTGChannels(scanCtx, TGScanRequest{Limit: limit})
	if err != nil {
		if s.logger != nil {
			s.logger.WarnRateLimited(ctx, "tg_channel_monitor:scheduled_scan", "TG 频道定时巡检失败", "error", err.Error())
		}
		return
	}
	if s.logger != nil && (res.ScannedMsgs > 0 || res.Transferred > 0) {
		s.logger.Info("TG 频道定时巡检完成",
			"dry_run", res.DryRun,
			"scanned", res.ScannedMsgs,
			"matched", res.MatchedCount,
			"transferred", res.Transferred,
		)
	}
}
