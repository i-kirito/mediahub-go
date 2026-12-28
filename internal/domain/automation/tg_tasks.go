package automation

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

var (
	reDailyTime  = regexp.MustCompile(`^(?:[01]\d|2[0-3]):[0-5]\d$`)
	shanghaiZone = loadShanghaiLocation()
)

func loadShanghaiLocation() *time.Location {
	loc, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		return time.FixedZone("Asia/Shanghai", 8*3600)
	}
	return loc
}

// ValidateScheduledTask validates fields against SubX Phase 2 constraints.
func ValidateScheduledTask(task *ScheduledTask) error {
	if task == nil {
		return fmt.Errorf("%w: 任务不能为空", ErrInvalidArgument)
	}
	task.Name = strings.TrimSpace(task.Name)
	if task.Name == "" || utf8.RuneCountInString(task.Name) > MaxTaskNameRunes {
		return fmt.Errorf("%w: 任务名称不能为空且不能超过 %d 字符", ErrInvalidArgument, MaxTaskNameRunes)
	}
	if task.TargetPeerID == 0 && strings.TrimSpace(task.TargetUsername) == "" {
		return fmt.Errorf("%w: 目标 peer_id 或 username 不能为空", ErrInvalidArgument)
	}
	task.TargetType = strings.ToLower(strings.TrimSpace(task.TargetType))
	switch task.TargetType {
	case "bot", "group", "channel":
	default:
		return fmt.Errorf("%w: target_type 仅支持 bot / group / channel", ErrInvalidArgument)
	}
	task.Message = strings.TrimSpace(task.Message)
	if task.Message == "" || utf8.RuneCountInString(task.Message) > MaxMessageRunes {
		return fmt.Errorf("%w: 发送消息不能为空且不能超过 %d 字符", ErrInvalidArgument, MaxMessageRunes)
	}
	task.ScheduleType = strings.ToLower(strings.TrimSpace(task.ScheduleType))
	switch task.ScheduleType {
	case "daily":
		task.DailyTime = strings.TrimSpace(task.DailyTime)
		if !reDailyTime.MatchString(task.DailyTime) {
			return fmt.Errorf("%w: 每日时间格式须为 HH:MM (00:00–23:59)", ErrInvalidArgument)
		}
		if task.IntervalUnit == "" {
			task.IntervalUnit = "minutes"
		}
		if task.IntervalValue <= 0 {
			task.IntervalValue = 60
		}
	case "interval":
		task.IntervalUnit = strings.ToLower(strings.TrimSpace(task.IntervalUnit))
		switch task.IntervalUnit {
		case "minutes":
			if task.IntervalValue < 1 || task.IntervalValue > 10080 {
				return fmt.Errorf("%w: 分钟间隔须在 1..10080 之间", ErrInvalidArgument)
			}
		case "hours":
			if task.IntervalValue < 1 || task.IntervalValue > 8760 {
				return fmt.Errorf("%w: 小时间隔须在 1..8760 之间", ErrInvalidArgument)
			}
		default:
			return fmt.Errorf("%w: interval_unit 仅支持 minutes / hours", ErrInvalidArgument)
		}
	default:
		return fmt.Errorf("%w: schedule_type 仅支持 daily / interval", ErrInvalidArgument)
	}
	return nil
}

func taskIntervalDuration(task ScheduledTask) time.Duration {
	var d time.Duration
	switch strings.ToLower(strings.TrimSpace(task.IntervalUnit)) {
	case "hours":
		d = time.Duration(task.IntervalValue) * time.Hour
	default:
		d = time.Duration(task.IntervalValue) * time.Minute
	}
	if d < IntervalSafety {
		d = IntervalSafety
	}
	return d
}

// ComputeNextIntervalRun enforces the 20s safety floor.
func ComputeNextIntervalRun(now time.Time, task ScheduledTask) time.Time {
	return now.UTC().Add(taskIntervalDuration(task))
}

// ScheduledDailyAt returns today's scheduled timestamp in Asia/Shanghai.
func ScheduledDailyAt(now time.Time, dailyTime string) (time.Time, string, error) {
	if !reDailyTime.MatchString(dailyTime) {
		return time.Time{}, "", fmt.Errorf("%w: invalid daily_time %q", ErrInvalidArgument, dailyTime)
	}
	localNow := now.In(shanghaiZone)
	var hh, mm int
	_, _ = fmt.Sscanf(dailyTime, "%d:%d", &hh, &mm)
	scheduled := time.Date(localNow.Year(), localNow.Month(), localNow.Day(), hh, mm, 0, 0, shanghaiZone)
	return scheduled, localNow.Format("2006-01-02"), nil
}

// ListScheduledTasks returns all configured Telegram scheduled tasks.
func (s *Service) ListScheduledTasks(ctx context.Context) ([]ScheduledTask, error) {
	return s.store.ListScheduledTasks(ctx)
}

// CreateScheduledTask validates and creates a Telegram scheduled task.
func (s *Service) CreateScheduledTask(ctx context.Context, task ScheduledTask) (*ScheduledTask, error) {
	if err := ValidateScheduledTask(&task); err != nil {
		return nil, err
	}
	if task.ScheduleType == "interval" && strings.TrimSpace(task.NextRunAt) == "" {
		task.NextRunAt = ComputeNextIntervalRun(s.nowFn(), task).Format(time.RFC3339Nano)
	}
	return s.store.CreateScheduledTask(ctx, task)
}

// UpdateScheduledTask validates and updates an existing Telegram scheduled task.
func (s *Service) UpdateScheduledTask(ctx context.Context, id int64, task ScheduledTask) (*ScheduledTask, error) {
	existing, err := s.store.GetScheduledTask(ctx, id)
	if err != nil {
		return nil, err
	}
	if err := ValidateScheduledTask(&task); err != nil {
		return nil, err
	}
	if task.NextRunAt == "" {
		if task.ScheduleType == "interval" {
			if existing.ScheduleType == "interval" && existing.IntervalValue == task.IntervalValue && existing.IntervalUnit == task.IntervalUnit && existing.NextRunAt != "" {
				task.NextRunAt = existing.NextRunAt
			} else {
				task.NextRunAt = ComputeNextIntervalRun(s.nowFn(), task).Format(time.RFC3339Nano)
			}
		}
	}
	if task.LastDailyDate == "" && existing.ScheduleType == "daily" && task.ScheduleType == "daily" && existing.DailyTime == task.DailyTime {
		task.LastDailyDate = existing.LastDailyDate
	}
	return s.store.UpdateScheduledTask(ctx, id, task)
}

// DeleteScheduledTask deletes a Telegram scheduled task.
func (s *Service) DeleteScheduledTask(ctx context.Context, id int64) error {
	return s.store.DeleteScheduledTask(ctx, id)
}

// ListScheduledTaskHistory returns execution logs for scheduled tasks.
func (s *Service) ListScheduledTaskHistory(ctx context.Context, taskID int64, limit int) ([]ScheduledTaskHistory, error) {
	return s.store.ListScheduledTaskHistory(ctx, taskID, limit)
}

// RunScheduledTaskManual executes one scheduled task immediately regardless of schedule time.
func (s *Service) RunScheduledTaskManual(ctx context.Context, id int64) (*ScheduledTaskHistory, error) {
	task, err := s.store.GetScheduledTask(ctx, id)
	if err != nil {
		return nil, err
	}
	results, execErr := s.executeScheduledTasks(ctx, []ScheduledTask{*task}, "manual")
	if len(results) > 0 {
		return &results[0], execErr
	}
	return nil, execErr
}

// RunScheduledTasksTick collects due tasks (enforcing Asia/Shanghai 10m daily grace & max 10 per tick)
// and executes them under the unified single-session MTProto coordinator & DB account lease.
func (s *Service) RunScheduledTasksTick(ctx context.Context) (int, error) {
	cfg, err := s.store.GetTelegramConfig(ctx)
	if err != nil {
		return 0, err
	}
	if !cfg.TasksEnabled || strings.TrimSpace(cfg.TasksStopState) != "" {
		return 0, nil
	}
	tasks, err := s.store.ListScheduledTasks(ctx)
	if err != nil {
		return 0, err
	}

	now := s.nowFn().UTC()
	nowStr := now.Format(time.RFC3339Nano)
	due := make([]ScheduledTask, 0, MaxTasksPerTick)

	for _, task := range tasks {
		if !task.Enabled {
			continue
		}
		if len(due) >= MaxTasksPerTick {
			break
		}
		switch task.ScheduleType {
		case "daily":
			scheduledAt, todayStr, err := ScheduledDailyAt(now, task.DailyTime)
			if err != nil {
				continue
			}
			if task.LastDailyDate == todayStr {
				continue
			}
			if now.Before(scheduledAt) {
				continue
			}
			if now.Sub(scheduledAt) > DailyGrace {
				msg := fmt.Sprintf("超过每日计划时间 (%s) 宽限期 10 分钟，已跳过当日执行", task.DailyTime)
				_ = s.store.UpdateScheduledTaskRunState(ctx, task.ID, "skipped", msg, nowStr, task.NextRunAt, todayStr)
				_ = s.store.InsertScheduledTaskHistory(ctx, ScheduledTaskHistory{
					TaskID:         task.ID,
					TaskName:       task.Name,
					TargetName:     task.TargetName,
					TargetUsername: task.TargetUsername,
					TriggerMode:    "cron",
					Status:         "skipped",
					Message:        msg,
					CreatedAt:      nowStr,
				})
				continue
			}
			due = append(due, task)
		case "interval":
			if strings.TrimSpace(task.NextRunAt) == "" {
				due = append(due, task)
				continue
			}
			nextAt, err := time.Parse(time.RFC3339Nano, task.NextRunAt)
			if err != nil {
				nextAt, err = time.Parse(time.RFC3339, task.NextRunAt)
			}
			if err != nil || !now.Before(nextAt) {
				due = append(due, task)
			}
		}
	}

	if len(due) == 0 {
		return 0, nil
	}
	res, execErr := s.executeScheduledTasks(ctx, due, "cron")
	return len(res), execErr
}

func (s *Service) executeScheduledTasks(ctx context.Context, tasks []ScheduledTask, triggerMode string) ([]ScheduledTaskHistory, error) {
	if len(tasks) == 0 {
		return nil, nil
	}

	results := make([]ScheduledTaskHistory, 0, len(tasks))
	err := s.withMTProtoClient(ctx, "tasks", 0, func(client MTProtoClient, cfg *TelegramAutomationConfig) error {
		for i, task := range tasks {
			if i > 0 && s.taskSendGap > 0 {
				timer := time.NewTimer(s.taskSendGap)
				select {
				case <-ctx.Done():
					timer.Stop()
					return ctx.Err()
				case <-timer.C:
				}
			}

			now := s.nowFn().UTC()
			nowStr := now.Format(time.RFC3339Nano)
			nextRunAt := task.NextRunAt
			lastDailyDate := task.LastDailyDate
			if task.ScheduleType == "daily" {
				if _, todayStr, dErr := ScheduledDailyAt(now, task.DailyTime); dErr == nil && triggerMode == "cron" {
					lastDailyDate = todayStr
				}
			} else if task.ScheduleType == "interval" {
				nextRunAt = ComputeNextIntervalRun(now, task).Format(time.RFC3339Nano)
			}

			sendErr := client.SendMessage(ctx, Dialog{
				PeerID:     task.TargetPeerID,
				AccessHash: task.TargetAccessHash,
				Username:   task.TargetUsername,
				Name:       task.TargetName,
				Type:       task.TargetType,
			}, task.Message)

			if sendErr == nil {
				h := ScheduledTaskHistory{
					TaskID:         task.ID,
					TaskName:       task.Name,
					TargetName:     task.TargetName,
					TargetUsername: task.TargetUsername,
					TriggerMode:    triggerMode,
					Status:         "success",
					Message:        "发送成功",
					CreatedAt:      nowStr,
				}
				_ = s.store.UpdateScheduledTaskRunState(ctx, task.ID, "success", h.Message, nowStr, nextRunAt, lastDailyDate)
				_ = s.store.InsertScheduledTaskHistory(ctx, h)
				results = append(results, h)
				continue
			}

			cleanErr := s.redactTGError(sendErr, cfg)
			errText := truncateRunes(cleanErr.Error(), 240)
			h := ScheduledTaskHistory{
				TaskID:         task.ID,
				TaskName:       task.Name,
				TargetName:     task.TargetName,
				TargetUsername: task.TargetUsername,
				TriggerMode:    triggerMode,
				Status:         "failed",
				Message:        errText,
				CreatedAt:      nowStr,
			}
			_ = s.store.UpdateScheduledTaskRunState(ctx, task.ID, "failed", errText, nowStr, nextRunAt, lastDailyDate)
			_ = s.store.InsertScheduledTaskHistory(ctx, h)
			results = append(results, h)

			if s.handleTasksSafetyStop(ctx, cleanErr, cfg) {
				return cleanErr
			}
			if errors.Is(cleanErr, context.Canceled) || errors.Is(cleanErr, context.DeadlineExceeded) {
				return cleanErr
			}
			// Transient network error: marked failed with NO auto-retry (schedule already advanced).
			if triggerMode == "manual" {
				return cleanErr
			}
		}
		return nil
	})
	return results, err
}
