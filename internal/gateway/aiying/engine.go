package aiying

import (
	"context"
	"errors"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"mediahub-go/internal/domain/resources"
	"mediahub-go/internal/platform/logx"
)

type Config struct {
	Enabled                      bool
	AppID                        int32
	AppHash, Session, Proxy, Bot string
	Timeout, MinInterval         time.Duration
	MaxPages                     int
	AllowPack                    bool
	Logger                       *logx.Logger
}

type Conversation interface {
	Send(context.Context, string) (int32, error)
	Next(context.Context, int32, *Message) (Message, error)
	Click(context.Context, Message, Button) error
	Close()
}

type OpenConversation func(context.Context, Config) (Conversation, error)
type FloodWait time.Duration

func (FloodWait) Error() string { return "telegram flood wait" }

type Snapshot struct {
	Day           string         `json:"day"`
	Queries       int            `json:"queries_today"`
	Remaining     *int           `json:"bot_remaining,omitempty"`
	BackoffUntil  *time.Time     `json:"backoff_until,omitempty"`
	BackoffReason resources.Code `json:"backoff_reason,omitempty"`
}

type Engine struct {
	record func(context.Context, Snapshot, time.Time) error
	logger *logx.Logger
	slot   chan struct{}
	open   OpenConversation
	now    func() time.Time
	mu     sync.Mutex
	state  Snapshot
	last   time.Time
	cancel context.CancelFunc
	active bool
	closed bool
}

func NewEngine(open OpenConversation) *Engine {
	return &Engine{slot: make(chan struct{}, 1), open: open, now: time.Now}
}

// SetQuotaRecorder wires durable quota accounting before the engine is published.
func (e *Engine) SetQuotaRecorder(record func(context.Context, Snapshot, time.Time) error) {
	e.record = record
}

// SetLogger wires quota diagnostics before the engine is published.
func (e *Engine) SetLogger(logger *logx.Logger) { e.logger = logger }

func (e *Engine) log(cfg Config) *logx.Logger {
	if cfg.Logger != nil {
		return cfg.Logger
	}
	return e.logger
}

// SetClock wires the service clock so tests and runtime share one time source.
func (e *Engine) SetClock(fn func() time.Time) {
	if e == nil || fn == nil {
		return
	}
	e.mu.Lock()
	e.now = fn
	e.mu.Unlock()
}

func (e *Engine) RestoreQuota(state Snapshot, last time.Time) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if state.BackoffReason == resources.QuotaExhausted && state.BackoffUntil != nil {
		// Legacy quota locks used Shanghai midnight without identifying the quota period.
		until := state.BackoffUntil.In(china)
		midnight := time.Date(until.Year(), until.Month(), until.Day(), 0, 0, 0, 0, china)
		if until.Equal(midnight) {
			state.BackoffUntil, state.BackoffReason = nil, ""
		}
	}
	e.state, e.last = state, last
}

func (e *Engine) persistQuota(ctx context.Context) error {
	if e.record == nil {
		return nil
	}
	e.mu.Lock()
	state, last := e.snapshotLocked(), e.last
	e.mu.Unlock()
	return e.record(ctx, state, last)
}

const quotaProbeInterval = 20 * time.Minute

var china = time.FixedZone("Asia/Shanghai", 8*3600)
var (
	remainingNotice     = regexp.MustCompile(`(?:本月|今日|今天|当日)剩余(?:搜索)?(?:次数|额度|配额)\s*[：:]\s*([0-9]+)`)
	monthlyQuotaPeriod  = regexp.MustCompile(`本月|当月|每月|每个月|月度|自然月|月限|月额度|月次数|月配额|下月|次月`)
	shortQuotaPeriod    = regexp.MustCompile(`(?i)今日|今天|每日|每天|当日|当天|明日|明天|次日|日限额|日上限|24\s*(?:小?时|h\b)|小时|分钟|秒|稍后再试|请稍后|稍候|片刻|一会儿|频繁|临时|flood\s*_?\s*wait`)
	impliedMonthlyQuota = regexp.MustCompile(`(?:请求|查询)次数已?(?:用尽|用完|耗尽)`)
	quotaExhaustion     = regexp.MustCompile(`(?:额度|限额|配额|次数|上限|月限|限制)[^\r\n，。；,;!?！？]{0,12}(?:用尽|用完|耗尽|不足|已满|受限|已达|达到|超过|超出)|(?:已达|达到|超过|超出|触及|已满|用尽|用完|耗尽)[^\r\n，。；,;!?！？]{0,12}(?:额度|限额|配额|次数|上限|月限|限制)`)
	quotaNotExhausted   = regexp.MustCompile(`未(?:达到?|用尽|用完|耗尽|超过|超出)|没有(?:达到?|用尽|用完|耗尽|超过|超出)|尚未(?:受限|耗尽)`)
	rateNotice          = regexp.MustCompile(`(?:操作|请求|搜索|查询)?(?:太频繁|过于频繁|频率过高|限流|请勿频繁|请稍后再试|冷却中)`)
	rateSeconds         = regexp.MustCompile(`([0-9]+)\s*秒`)
	noResults           = regexp.MustCompile(`没有找到(?:相关)?(?:资源|结果|内容|影片|剧集|匹配)|未找到(?:相关)?(?:资源|结果|内容|影片|剧集|匹配)|暂无(?:相关)?(?:资源|结果|内容|数据)|没有搜索到|未搜索到|未查询到|暂未收录|搜索结果为空|无相关资源|未匹配到`)
	pageNumber          = regexp.MustCompile(`第\s*([0-9]+)\s*页`)
	pageData            = regexp.MustCompile(`^page:([0-9a-fA-F]{16}):([0-9]+)$`)
)

func isRateNotice(text string) bool {
	if shareLink.MatchString(text) || ed2kLink.MatchString(text) {
		return false
	}
	return rateNotice.MatchString(text)
}

func quotaNoticeReason(text string) resources.Code {
	if shareLink.MatchString(text) || ed2kLink.MatchString(text) {
		return ""
	}
	for _, clause := range strings.FieldsFunc(text, func(r rune) bool { return strings.ContainsRune("\r\n，。；,;!?！？", r) }) {
		if !quotaExhaustion.MatchString(clause) || quotaNotExhausted.MatchString(clause) {
			continue
		}
		if shortQuotaPeriod.MatchString(clause) {
			return resources.QuotaExhausted
		}
		if monthlyQuotaPeriod.MatchString(clause) || (monthlyQuotaPeriod.MatchString(text) && !shortQuotaPeriod.MatchString(text)) {
			return resources.MonthlyQuotaExhausted
		}
		if impliedMonthlyQuota.MatchString(clause) && !shortQuotaPeriod.MatchString(text) {
			return resources.MonthlyQuotaExhausted
		}
		return resources.QuotaExhausted
	}
	return ""
}

func (e *Engine) snapshotLocked() Snapshot {
	now := e.now().In(china)
	if day := now.Format("2006-01-02"); e.state.Day != day {
		e.state.Day, e.state.Queries, e.state.Remaining = day, 0, nil
	}
	if e.state.BackoffUntil != nil && !now.Before(*e.state.BackoffUntil) {
		e.state.BackoffUntil, e.state.BackoffReason = nil, ""
	}
	return e.state
}

func (e *Engine) Status() (Snapshot, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.snapshotLocked(), e.active
}

func (e *Engine) Close() {
	e.mu.Lock()
	e.closed = true
	if e.cancel != nil {
		e.cancel()
	}
	e.mu.Unlock()
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	select {
	case e.slot <- struct{}{}:
		<-e.slot
	case <-timer.C:
	}
}

func (e *Engine) Cancel() {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.cancel != nil {
		e.cancel()
	}
}

func (e *Engine) block(until time.Time, reason resources.Code) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.state.BackoffUntil == nil || until.After(*e.state.BackoffUntil) {
		e.state.BackoffUntil, e.state.BackoffReason = &until, reason
	}
}

func (e *Engine) Search(ctx context.Context, cfg Config, q resources.Query) ([]Candidate, error) {
	if !cfg.Enabled {
		return nil, resources.Disabled
	}
	if cfg.Session == "" || cfg.AppID <= 0 || cfg.AppHash == "" {
		return nil, resources.Unauthorized
	}
	title := strings.TrimSpace(q.Title)
	if q.TMDBID > 0 {
		title = strconv.Itoa(q.TMDBID)
	}
	if title == "" || len([]rune(title)) > 150 || strings.ContainsAny(title, "\r\n\x00") || unsafeSearch.MatchString(title) {
		return nil, resources.NoMatch
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = 45 * time.Second
	}
	if cfg.MinInterval <= 0 {
		cfg.MinInterval = 5 * time.Second
	}
	if cfg.MaxPages <= 0 {
		cfg.MaxPages = 3
	}
	ctx, cancel := context.WithTimeout(ctx, cfg.Timeout)
	defer cancel()
	select {
	case e.slot <- struct{}{}:
		defer func() { <-e.slot }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		return nil, resources.Disabled
	}
	state := e.snapshotLocked()
	if state.BackoffUntil != nil {
		e.mu.Unlock()
		return nil, state.BackoffReason
	}
	wait := e.last.Add(cfg.MinInterval).Sub(e.now())
	e.cancel = cancel
	e.mu.Unlock()
	defer func() {
		e.mu.Lock()
		e.active, e.cancel = false, nil
		e.mu.Unlock()
	}()
	if wait > 0 {
		timer := time.NewTimer(wait)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-timer.C:
		}
	}
	rows, err := e.exchange(ctx, cfg, q, title)
	var flood FloodWait
	if errors.As(err, &flood) {
		waitDur := time.Duration(flood)
		until := e.now().Add(waitDur)
		e.block(until, resources.RateLimited)
		if logger := e.log(cfg); logger != nil {
			logger.InfoContext(ctx, "Aiying flood wait backoff started",
				"backoff_reason", resources.RateLimited,
				"backoff_until", until,
				"wait_seconds", int(waitDur/time.Second),
			)
		}
		err = resources.RateLimited
	}
	accountingCtx, done := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer done()
	if saveErr := e.persistQuota(accountingCtx); saveErr != nil && err == nil && len(rows) == 0 {
		err = resources.Failed
	}
	if len(rows) > 0 && err != nil {
		switch resources.Reason(err) {
		case resources.Timeout, resources.NoMatch, resources.Failed:
			err = nil
		}
	}
	return rows, err
}

func (e *Engine) exchange(ctx context.Context, cfg Config, q resources.Query, title string) ([]Candidate, error) {
	usedTMDBID := q.TMDBID > 0
	queryLen := len([]rune(title))
	logStageErr := func(stage string, err error) {
		if logger := e.log(cfg); logger != nil {
			logger.WarnContext(ctx, "Aiying exchange stage failed",
				"stage", stage,
				"reason", resources.Reason(err),
				"used_tmdb_id", usedTMDBID,
				"query_len", queryLen,
			)
		}
	}
	conv, err := e.open(ctx, cfg)
	if err != nil {
		logStageErr("open", err)
		return nil, err
	}
	defer conv.Close()
	e.mu.Lock()
	e.active = true
	e.snapshotLocked()
	e.state.Queries++
	e.last = e.now()
	e.mu.Unlock()
	// Persist quota before the external send, including calls with ambiguous outcomes.
	if err := e.persistQuota(ctx); err != nil {
		return nil, resources.Failed
	}

	sent, err := conv.Send(ctx, title)
	if err != nil {
		logStageErr("send", err)
		return nil, err
	}
	if sent <= 0 {
		return nil, resources.Failed
	}
	out := []Candidate{}
	seen := map[string]bool{}
	var previous *Message
	var paginationKey string
	limit := q.Limit
	if limit <= 0 {
		limit = 20
	}
	for page := 1; page <= min(cfg.MaxPages, 20); page++ {
		m, err := conv.Next(ctx, sent, previous)
		if err != nil {
			logStageErr("next", err)
			return out, err
		}
		if m.ID <= sent {
			return out, resources.Failed
		}
		if err := e.observe(ctx, cfg, m); err != nil {
			if err == resources.NoMatch && len(out) > 0 {
				return out, nil
			}
			return out, err
		}
		if previous != nil && pageNumber.ReplaceAllString(m.Text, "") == pageNumber.ReplaceAllString(previous.Text, "") &&
			slices.Equal(m.Entities, previous.Entities) {
			break
		}
		if declared := firstMatch(pageNumber, m.Text); declared != "" || previous != nil {
			n, _ := strconv.Atoi(declared)
			if n != page {
				return out, resources.Failed
			}
		}

		parsed := Parse(m, q, cfg.AllowPack)
		for _, c := range parsed {
			key := c.URL
			if c.Kind == "ed2k" {
				key = strings.ToLower(strings.Split(c.URL, "|")[4])
			}
			if !seen[key] {
				out = append(out, c)
				seen[key] = true
			}
			if len(out) >= limit {
				return out, nil
			}
		}
		button, key, ok := nextButton(m, page)
		if page == 1 && len(parsed) == 0 && !ok {
			if logger := e.log(cfg); logger != nil {
				logger.WarnContext(ctx, "Aiying page 1 reply yielded no candidates",
					"msg_id", m.ID,
					"sent_id", sent,
					"query_len", queryLen,
					"used_tmdb_id", usedTMDBID,
					"entities_count", len(m.Entities),
					"buttons_count", len(m.Buttons),
					"excerpt", logx.UpstreamExcerpt(m.Text, 160, cfg.AppHash, cfg.Session, cfg.Proxy),
				)
			}
		}
		if !ok || (paginationKey != "" && key != paginationKey) || page >= min(cfg.MaxPages, 20) {
			break
		}
		if err := conv.Click(ctx, m, button); err != nil {
			logStageErr("click", err)
			return out, err
		}
		paginationKey = key
		previous = &m
	}
	return out, nil
}

func nextButton(m Message, page int) (Button, string, bool) {
	var found Button
	var key string
	pages := pageNumber.FindAllStringSubmatch(m.Text, -1)
	if len(pages) == 0 {
		return found, "", false
	}
	for _, match := range pages {
		number, _ := strconv.Atoi(match[1])
		if number != page {
			return found, "", false
		}
	}
	for _, b := range m.Buttons {
		label := strings.Join(strings.Fields(strings.ReplaceAll(b.Text, "\uFE0F", "")), "")
		if label != "下一页" && label != "➡下一页" {
			continue
		}
		data := pageData.FindStringSubmatch(b.Data)
		if key != "" || data == nil {
			return Button{}, "", false
		}
		n, _ := strconv.Atoi(data[2])
		if n != page+1 {
			return Button{}, "", false
		}
		found, key = b, data[1]
	}
	return found, key, key != ""
}

func (e *Engine) observe(ctx context.Context, cfg Config, m Message) error {
	text := strings.TrimSpace(m.Text)
	now := e.now().In(china)
	if match := remainingNotice.FindStringSubmatch(text); match != nil {
		left, _ := strconv.Atoi(match[1])
		e.mu.Lock()
		e.state.Remaining = &left
		e.mu.Unlock()
	}
	hasLinks := len(m.Entities) > 0 || shareLink.MatchString(text) || ed2kLink.MatchString(text)
	if !hasLinks {
		if reason := quotaNoticeReason(text); reason != "" {
			until := now.Add(quotaProbeInterval)
			if reason == resources.MonthlyQuotaExhausted {
				until = time.Date(now.Year(), now.Month()+1, 1, 0, 5, 0, 0, china)
			}
			e.block(until, reason)
			if logger := e.log(cfg); logger != nil {
				logger.InfoContext(ctx, "Aiying quota backoff started", "backoff_reason", reason, "backoff_until", until,
					"notice", logx.UpstreamExcerpt(text, 100, cfg.AppHash, cfg.Session, cfg.Proxy))
			}
			return reason
		}
		if rateNotice.MatchString(text) {
			seconds, _ := strconv.Atoi(firstMatch(rateSeconds, text))
			if seconds <= 0 {
				seconds = int(quotaProbeInterval / time.Second)
			}
			until := now.Add(time.Duration(min(seconds, int(quotaProbeInterval/time.Second))) * time.Second)
			e.block(until, resources.RateLimited)
			if logger := e.log(cfg); logger != nil {
				logger.InfoContext(ctx, "Aiying rate limit backoff started",
					"backoff_reason", resources.RateLimited,
					"backoff_until", until,
					"notice", logx.UpstreamExcerpt(text, 160, cfg.AppHash, cfg.Session, cfg.Proxy),
				)
			}
			return resources.RateLimited
		}
		if noResults.MatchString(text) {
			return resources.NoMatch
		}
	}
	return nil
}
