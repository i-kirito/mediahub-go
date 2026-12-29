package ptsub

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// ShanghaiLocation is the Asia/Shanghai timezone used for 5-field custom RSS cron schedules.
var ShanghaiLocation = loadShanghaiLocation()

func loadShanghaiLocation() *time.Location {
	loc, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		return time.FixedZone("CST", 8*3600)
	}
	return loc
}

// CronSchedule represents a parsed 5-field crontab expression (min hour dom month dow)
// evaluated in Asia/Shanghai.
type CronSchedule struct {
	Raw     string
	minutes [60]bool
	hours   [24]bool
	doms    [32]bool // 1..31
	months  [13]bool // 1..12
	dows    [7]bool  // 0=Sun .. 6=Sat (input 7 normalized to 0)
	domStar bool
	dowStar bool
}

// ParseCronExpr parses a standard 5-field crontab expression:
//
//	minute (0-59) hour (0-23) day-of-month (1-31) month (1-12) day-of-week (0-7, 0 & 7 = Sunday)
//
// Supports *, */n, a-b, a-b/n, and comma-separated lists.
func ParseCronExpr(expr string) (*CronSchedule, error) {
	trimmed := strings.TrimSpace(expr)
	if trimmed == "" {
		return nil, fmt.Errorf("%w: Cron 表达式不能为空", ErrInvalidArgument)
	}
	fields := strings.Fields(trimmed)
	if len(fields) != 5 {
		return nil, fmt.Errorf("%w: Cron 表达式必须为 5 段（分 时 日 月 周），当前为 %d 段", ErrInvalidArgument, len(fields))
	}
	sched := &CronSchedule{
		Raw:     trimmed,
		domStar: fields[2] == "*",
		dowStar: fields[4] == "*",
	}
	if err := parseCronField(fields[0], 0, 59, false, sched.minutes[:]); err != nil {
		return nil, fmt.Errorf("%w: 分钟段 %q 无效: %v", ErrInvalidArgument, fields[0], err)
	}
	if err := parseCronField(fields[1], 0, 23, false, sched.hours[:]); err != nil {
		return nil, fmt.Errorf("%w: 小时段 %q 无效: %v", ErrInvalidArgument, fields[1], err)
	}
	if err := parseCronField(fields[2], 1, 31, false, sched.doms[:]); err != nil {
		return nil, fmt.Errorf("%w: 日期段 %q 无效: %v", ErrInvalidArgument, fields[2], err)
	}
	if err := parseCronField(fields[3], 1, 12, false, sched.months[:]); err != nil {
		return nil, fmt.Errorf("%w: 月份段 %q 无效: %v", ErrInvalidArgument, fields[3], err)
	}
	if err := parseCronField(fields[4], 0, 7, true, sched.dows[:]); err != nil {
		return nil, fmt.Errorf("%w: 星期段 %q 无效: %v", ErrInvalidArgument, fields[4], err)
	}
	return sched, nil
}

func parseCronField(field string, minVal, maxVal int, isDOW bool, dst []bool) error {
	parts := strings.Split(field, ",")
	if len(parts) == 0 {
		return fmt.Errorf("空字段")
	}
	for _, rawPart := range parts {
		part := strings.TrimSpace(rawPart)
		if part == "" {
			return fmt.Errorf("包含空项")
		}
		step := 1
		rangePart := part
		if strings.Contains(part, "/") {
			halves := strings.Split(part, "/")
			if len(halves) != 2 || halves[0] == "" || halves[1] == "" {
				return fmt.Errorf("步长语法错误: %s", part)
			}
			s, err := strconv.Atoi(halves[1])
			if err != nil || s <= 0 {
				return fmt.Errorf("步长必须为正整数: %s", halves[1])
			}
			step = s
			rangePart = halves[0]
		}

		var start, end int
		switch {
		case rangePart == "*":
			start = minVal
			end = maxVal
			if isDOW {
				// Avoid writing 0 twice when stepping; 0..6 covers all 7 days of week.
				end = 6
			}
		case strings.Contains(rangePart, "-"):
			bounds := strings.Split(rangePart, "-")
			if len(bounds) != 2 || bounds[0] == "" || bounds[1] == "" {
				return fmt.Errorf("范围语法错误: %s", rangePart)
			}
			a, err := strconv.Atoi(bounds[0])
			if err != nil {
				return fmt.Errorf("范围起点非法: %s", bounds[0])
			}
			b, err := strconv.Atoi(bounds[1])
			if err != nil {
				return fmt.Errorf("范围终点非法: %s", bounds[1])
			}
			if a < minVal || a > maxVal || b < minVal || b > maxVal || a > b {
				return fmt.Errorf("范围 %d-%d 超出允许区间 [%d,%d]", a, b, minVal, maxVal)
			}
			start, end = a, b
		default:
			v, err := strconv.Atoi(rangePart)
			if err != nil {
				return fmt.Errorf("数值非法: %s", rangePart)
			}
			if v < minVal || v > maxVal {
				return fmt.Errorf("数值 %d 超出允许区间 [%d,%d]", v, minVal, maxVal)
			}
			start = v
			if strings.Contains(part, "/") {
				end = maxVal
				if isDOW {
					end = 6
				}
			} else {
				end = v
			}
		}

		for v := start; v <= end; v += step {
			idx := v
			if isDOW && idx == 7 {
				idx = 0
			}
			if idx >= 0 && idx < len(dst) {
				dst[idx] = true
			}
		}
	}
	return nil
}

// Matches reports whether t (converted to Asia/Shanghai) matches this 5-field cron schedule.
func (c *CronSchedule) Matches(t time.Time) bool {
	if c == nil {
		return false
	}
	local := t.In(ShanghaiLocation)
	if !c.minutes[local.Minute()] || !c.hours[local.Hour()] || !c.months[int(local.Month())] {
		return false
	}
	domMatch := c.doms[local.Day()]
	dowMatch := c.dows[int(local.Weekday())]
	// Standard Vixie cron semantics: when both DOM and DOW are restricted (non-*),
	// match if EITHER DOM or DOW matches; otherwise match both.
	if !c.domStar && !c.dowStar {
		return domMatch || dowMatch
	}
	return domMatch && dowMatch
}

// CronMinuteKey returns the Asia/Shanghai minute deduplication key "YYYY-MM-DD HH:MM".
func CronMinuteKey(t time.Time) string {
	return t.In(ShanghaiLocation).Format("2006-01-02 15:04")
}
