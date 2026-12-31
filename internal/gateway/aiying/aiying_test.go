package aiying

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	gogram "github.com/amarnathcjd/gogram"
	tg "github.com/amarnathcjd/gogram/telegram"
	"mediahub-go/internal/domain/resources"
	"mediahub-go/internal/platform/logx"
)

func TestTelethonSessionImport(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "fake.session")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	key := bytes.Repeat([]byte{0xAB}, 256)
	if _, err = db.Exec("CREATE TABLE sessions (dc_id,server_address,port,auth_key)"); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec("INSERT INTO sessions VALUES(2,'192.0.2.1',443,?)", key); err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	fromDB, err := ImportSQLite(context.Background(), dir, path, 123)
	if err != nil {
		t.Fatal(err)
	}
	raw := append([]byte{2}, net.ParseIP("192.0.2.1").To4()...)
	raw = append(raw, 1, 187)
	raw = append(raw, key...)
	stringSession := "1" + base64.URLEncoding.EncodeToString(raw)
	fromString, err := ImportString(stringSession, 123)
	if err != nil || fromDB != fromString {
		t.Fatal("Telethon formats produced different Gogram sessions")
	}
	if roundtrip, err := ImportString(fromDB, 123); err != nil || roundtrip != fromDB {
		t.Fatal("Gogram round trip failed")
	}
	alias := filepath.Join(dir, "alias.session")
	if err = os.Symlink(path, alias); err != nil {
		t.Fatal(err)
	}
	oversized := filepath.Join(dir, "oversized.session")
	f, err := os.Create(oversized)
	if err != nil {
		t.Fatal(err)
	}
	if err = f.Truncate(maxSessionFile + 1); err != nil {
		t.Fatal(err)
	}
	if err = f.Close(); err != nil {
		t.Fatal(err)
	}
	outsideDir := t.TempDir()
	outsideFile := filepath.Join(outsideDir, "outside.session")
	if data, err := os.ReadFile(path); err != nil || os.WriteFile(outsideFile, data, 0600) != nil {
		t.Fatal("could not prepare outside session")
	}
	escapeLink := filepath.Join(dir, "escape.session")
	if err = os.Symlink(outsideFile, escapeLink); err != nil {
		t.Fatal(err)
	}
	badMagic := filepath.Join(dir, "badmagic.session")
	if err = os.WriteFile(badMagic, []byte("not-a-sqlite-database-header"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"fake.session", dir + "/../" + filepath.Base(dir) + "/fake.session", alias, escapeLink, outsideFile, badMagic, oversized, dir} {
		result, err := ImportSQLite(context.Background(), dir, bad, 123)
		if err == nil || result != "" || strings.Contains(err.Error(), bad) {
			t.Fatalf("invalid path %q was accepted or echoed: %v", bad, err)
		}
	}
	if result, err := ImportSQLite(context.Background(), "", path, 123); err == nil || result != "" {
		t.Fatal("empty allowedRoot was accepted")
	}
	for _, bad := range []string{"1BvX", "1AA", "invalid-secret"} {
		if out, err := ImportString(bad, 123); out != "" || !errors.Is(err, ErrSession) || strings.Contains(err.Error(), bad) {
			t.Fatal("invalid session was accepted or echoed")
		}
	}
}

func TestParseTelegramResources(t *testing.T) {
	const ed2k = "ed2k://|file|Severance.S02E03.1080p.mkv|12582912|0123456789abcdef0123456789abcdef|/"
	message := Message{
		Text: "Severance S02E03 2160p 1.2 GB https://115cdn.com/s/example?password=1234\n" +
			"Severance S02E03 https://anxia.com/s/example2\n提取码：AB12\n" + ed2k + "\n" +
			"Severance S01E03 https://115.com/s/wrong-season\n" +
			"Severance S02E03-E05 https://115.com/s/extra-episodes\n" +
			"Other Show S02E03 https://115.com/s/wrong-title\n" +
			"Severance S02E03 https://fake115.com/s/wrong-domain\n",
		Entities: []Entity{
			{Label: "Severance S02E03 TMDB:42", URL: "https://115.com/s/entity?password=qwer"},
			{Label: "Severance S02E03 TMDB:43", URL: "https://115.com/s/foreign"},
			{Label: "Severance S02 全集", URL: "https://115.com/s/pack"},
		},
	}
	q := resources.Query{Title: "Severance", TMDBID: 42, Season: 2, MediaType: "tv", Episodes: []int{3}}
	rows := Parse(message, q, false)
	if len(rows) != 4 {
		t.Fatalf("got %d resources: %+v", len(rows), rows)
	}
	if rows[0].Password != "qwer" || rows[1].Password != "1234" || rows[1].Quality != "2160p" || rows[1].Size != "1.2 GB" ||
		rows[2].Password != "AB12" || rows[3].Kind != "ed2k" || !reflect.DeepEqual(rows[3].Episodes, []int{3}) {
		t.Fatalf("unexpected metadata: %+v", rows)
	}
	if n := len(Parse(message, q, true)); n != 5 {
		t.Fatalf("whole season setting returned %d resources", n)
	}
}

type fakeConversation struct {
	messages []Message
	next     int
	clicks   []string
	onSend   func(context.Context) error
	clickErr error
	closed   func()
	query    string
}

func (f *fakeConversation) Send(ctx context.Context, query string) (int32, error) {
	f.query = query
	if f.onSend != nil {
		return 10, f.onSend(ctx)
	}
	return 10, nil
}
func (f *fakeConversation) Next(ctx context.Context, _ int32, previous *Message) (Message, error) {
	if f.next > 0 && previous == nil {
		return Message{}, errors.New("previous page missing")
	}
	if f.next >= len(f.messages) {
		<-ctx.Done()
		return Message{}, ctx.Err()
	}
	m := f.messages[f.next]
	f.next++
	return m, nil
}
func (f *fakeConversation) Click(_ context.Context, _ Message, b Button) error {
	f.clicks = append(f.clicks, b.Data)
	return f.clickErr
}
func (f *fakeConversation) Close() {
	if f.closed != nil {
		f.closed()
	}
}

func testConfig() Config {
	return Config{Enabled: true, Session: "fake", AppID: 123, AppHash: "fake", MinInterval: time.Nanosecond, Timeout: time.Second}
}

func TestSearchPaginatesEditedReplyAndDeduplicates(t *testing.T) {
	const resource = "Severance S02E03 https://115.com/s/first"
	const next = "page:0123456789abcdef:2"
	conn := &fakeConversation{messages: []Message{
		{ID: 11, Text: "第 1 页\n" + resource, Buttons: []Button{{Text: "➡️ 下一页", Data: next}}},
		{ID: 11, Text: "第 2 页\n" + resource + "\nSeverance S02E03 https://115.com/s/second",
			Buttons: []Button{{Text: "下一页", Data: "page:ffffffffffffffff:3"}}},
	}}
	e := NewEngine(func(context.Context, Config) (Conversation, error) { return conn, nil })
	out, err := e.Search(context.Background(), testConfig(), resources.Query{Title: "Severance", Season: 2, MediaType: "tv", Episodes: []int{3}})
	if err != nil || len(out) != 2 || !reflect.DeepEqual(conn.clicks, []string{next}) || conn.query != "Severance" {
		t.Fatalf("search=%v err=%v clicks=%v query=%q", out, err, conn.clicks, conn.query)
	}
}

func TestSearchBotNoticesAndBackoff(t *testing.T) {
	for _, test := range []struct {
		text    string
		want    resources.Code
		blocked bool
	}{
		{"❌ 本月搜索次数已用尽，请下月再试", resources.MonthlyQuotaExhausted, true},
		{"当月的查询配额已用完", resources.MonthlyQuotaExhausted, true},
		{"月额度已耗尽", resources.MonthlyQuotaExhausted, true},
		{"每月搜索次数用尽", resources.MonthlyQuotaExhausted, true},
		{"本自然月请求已达到配额上限", resources.MonthlyQuotaExhausted, true},
		{"月限已满，请稍候", resources.MonthlyQuotaExhausted, true},
		{"本月限额已用完", resources.MonthlyQuotaExhausted, true},
		{"本月限额已用完，今日无法继续查询", resources.MonthlyQuotaExhausted, true},
		{"月次数受限", resources.MonthlyQuotaExhausted, true},
		{"搜索配额不足，请下月再试", resources.MonthlyQuotaExhausted, true},
		{"额度已达上限，请等待次月恢复", resources.MonthlyQuotaExhausted, true},
		{"请求次数已用尽，等待刷新！", resources.MonthlyQuotaExhausted, true},
		{"❌ 请求次数已用尽，等待刷新！", resources.MonthlyQuotaExhausted, true},
		{"请求次数已用尽", resources.MonthlyQuotaExhausted, true},
		{"查询次数已用尽", resources.MonthlyQuotaExhausted, true},
		{"今日搜索次数已用尽，请下月再试", resources.QuotaExhausted, true},
		{"今日请求次数已用尽，等待刷新！", resources.QuotaExhausted, true},
		{"查询次数已用尽，次日刷新！", resources.QuotaExhausted, true},
		{"请求次数已用尽，1 小时后刷新", resources.QuotaExhausted, true},
		{"请求次数已用尽，30 分钟后重试", resources.QuotaExhausted, true},
		{"请求次数已用尽，60 秒后重试", resources.QuotaExhausted, true},
		{"请求次数已用尽，请稍后再试", resources.QuotaExhausted, true},
		{"请求次数已用尽，请稍候", resources.QuotaExhausted, true},
		{"查询次数已用尽，片刻后重试", resources.QuotaExhausted, true},
		{"请求次数已用尽，请一会儿再试", resources.QuotaExhausted, true},
		{"请求次数已用尽，操作频繁", resources.QuotaExhausted, true},
		{"请求次数已用尽，临时受限", resources.QuotaExhausted, true},
		{"今天的搜索额度已满", resources.QuotaExhausted, true},
		{"每日查询次数达到上限", resources.QuotaExhausted, true},
		{"搜索配额用完，明日重置，下月活动照常", resources.QuotaExhausted, true},
		{"搜索配额用完，明天重置，下月活动照常", resources.QuotaExhausted, true},
		{"搜索配额用完，次日重置，下月活动照常", resources.QuotaExhausted, true},
		{"搜索配额用完，请在 24 小时后搜索，下月活动照常", resources.QuotaExhausted, true},
		{"FloodWait：请求次数受限，下月活动照常", resources.QuotaExhausted, true},
		{"⚠️ 搜索太频繁，请 12 秒后再试", resources.RateLimited, true},
		{"未找到相关资源", resources.NoMatch, false},
	} {
		t.Run(test.text, func(t *testing.T) {
			var opens int
			e := NewEngine(func(context.Context, Config) (Conversation, error) {
				opens++
				return &fakeConversation{messages: []Message{{ID: 11, Text: test.text}}}, nil
			})
			q := resources.Query{Title: "Severance"}
			if _, err := e.Search(context.Background(), testConfig(), q); !errors.Is(err, test.want) {
				t.Fatalf("got %v", err)
			}
			if _, err := e.Search(context.Background(), testConfig(), q); !errors.Is(err, test.want) {
				t.Fatalf("retry got %v", err)
			}
			if (opens == 1) != test.blocked {
				t.Fatalf("opens=%d", opens)
			}
		})
	}
}

func TestQuotaNoticeDoesNotMatchRemainingAllowanceOrFloodWait(t *testing.T) {
	for _, notice := range []string{"本月剩余次数：4", "本月额度未用完", "FLOOD_WAIT_60", "本月额度已用尽 https://115.com/s/fixture"} {
		if reason := quotaNoticeReason(notice); reason != "" {
			t.Fatalf("notice %q classified as %s", notice, reason)
		}
	}
}

func TestQuotaBackoffLogsRedactedBotNotice(t *testing.T) {
	for _, tc := range []struct {
		notice string
		reason resources.Code
	}{
		{"当月配额不足", resources.MonthlyQuotaExhausted},
		{"今天次数达到上限", resources.QuotaExhausted},
	} {
		t.Run(string(tc.reason), func(t *testing.T) {
			var logs bytes.Buffer
			text := tc.notice + "，账号 123456789；https://example.test/private?token=secret-url\n" +
				"token=secret-token\nCookie: fixture=a; other=secret-cookie\n" + strings.Repeat("核", 110)
			engine := NewEngine(func(context.Context, Config) (Conversation, error) {
				return &fakeConversation{messages: []Message{{ID: 11, Text: text}}}, nil
			})
			engine.SetLogger(logx.New(logx.Options{Writer: &logs}))
			q := resources.Query{Title: "Fixture"}
			for i := 0; i < 2; i++ {
				if _, err := engine.Search(context.Background(), testConfig(), q); !errors.Is(err, tc.reason) {
					t.Fatal(err)
				}
			}
			var entry struct {
				Level, Notice string
				Reason        resources.Code `json:"backoff_reason"`
				Until         time.Time      `json:"backoff_until"`
			}
			state, _ := engine.Status()
			if err := json.Unmarshal(logs.Bytes(), &entry); err != nil || entry.Level != "INFO" || entry.Reason != tc.reason ||
				state.BackoffUntil == nil || !entry.Until.Equal(*state.BackoffUntil) || !strings.HasPrefix(entry.Notice, tc.notice) || len([]rune(entry.Notice)) != 100 {
				t.Fatalf("unexpected quota diagnostic %s, err=%v", logs.String(), err)
			}
			for _, secret := range []string{"123456789", "example.test", "secret-url", "secret-token", "secret-cookie"} {
				if strings.Contains(entry.Notice, secret) {
					t.Fatalf("quota diagnostic leaked %q: %s", secret, entry.Notice)
				}
			}
		})
	}
}

func TestMonthlyQuotaPausesUntilShanghaiNewYearAfterRestart(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 21, 10, 8, 35, 0, china)
	opens := 0
	open := func(context.Context, Config) (Conversation, error) {
		opens++
		text := "本月额度已耗尽"
		if opens > 1 {
			text = "Fixture https://115.com/s/fixture"
		}
		return &fakeConversation{messages: []Message{{ID: 11, Text: text}}}, nil
	}
	var saved Snapshot
	var last time.Time
	e := NewEngine(open)
	e.now = func() time.Time { return now }
	e.SetQuotaRecorder(func(_ context.Context, state Snapshot, stamp time.Time) error {
		saved, last = state, stamp
		return nil
	})
	q := resources.Query{Title: "Fixture", MediaType: "movie"}
	if _, err := e.Search(ctx, testConfig(), q); !errors.Is(err, resources.MonthlyQuotaExhausted) {
		t.Fatal(err)
	}
	deadline := time.Date(2027, 1, 1, 0, 5, 0, 0, china)
	if saved.BackoffReason != resources.MonthlyQuotaExhausted || saved.BackoffUntil == nil || !saved.BackoffUntil.Equal(deadline) || saved.Queries != 1 {
		t.Fatalf("incorrect persisted monthly quota: %+v", saved)
	}
	reopened := NewEngine(open)
	reopened.now = e.now
	reopened.RestoreQuota(saved, last)
	for _, stamp := range []time.Time{now, now.AddDate(0, 0, 1), deadline.Add(-time.Second)} {
		now = stamp
		if _, err := reopened.Search(ctx, testConfig(), q); !errors.Is(err, resources.MonthlyQuotaExhausted) || opens != 1 {
			t.Fatalf("monthly lock lifted at %s: err=%v opens=%d", now, err, opens)
		}
	}
	now = deadline
	if rows, err := reopened.Search(ctx, testConfig(), q); err != nil || len(rows) != 1 || opens != 2 {
		t.Fatalf("search did not resume at %s: rows=%v err=%v opens=%d", now, rows, err, opens)
	}
	if state, _ := reopened.Status(); state.BackoffUntil != nil || state.Queries != 1 {
		t.Fatalf("wrong quota after resumption: %+v", state)
	}
}

func TestObservedRefreshNoticeLocksUntilNextMonthAndCrossesYear(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name         string
		now          time.Time
		reply        string
		wantReason   resources.Code
		wantDeadline time.Time
	}{
		{
			name:         "production refresh notice in December crosses year",
			now:          time.Date(2026, 12, 21, 13, 11, 0, 0, china),
			reply:        "请求次数已用尽，等待刷新！",
			wantReason:   resources.MonthlyQuotaExhausted,
			wantDeadline: time.Date(2027, 1, 1, 0, 5, 0, 0, china),
		},
		{
			name:         "production refresh notice mid-year locks until next month",
			now:          time.Date(2026, 6, 15, 10, 0, 0, 0, china),
			reply:        "请求次数已用尽，等待刷新！",
			wantReason:   resources.MonthlyQuotaExhausted,
			wantDeadline: time.Date(2026, 7, 1, 0, 5, 0, 0, china),
		},
		{
			name:         "explicit today notice stays short 20m backoff",
			now:          time.Date(2026, 12, 21, 13, 11, 0, 0, china),
			reply:        "今日请求次数已用尽，等待刷新！",
			wantReason:   resources.QuotaExhausted,
			wantDeadline: time.Date(2026, 12, 21, 13, 31, 0, 0, china),
		},
		{
			name:         "explicit next-day notice stays short 20m backoff",
			now:          time.Date(2026, 12, 21, 13, 11, 0, 0, china),
			reply:        "查询次数已用尽，次日刷新！",
			wantReason:   resources.QuotaExhausted,
			wantDeadline: time.Date(2026, 12, 21, 13, 31, 0, 0, china),
		},
		{
			name:         "temporary retry hint stays short 20m backoff",
			now:          time.Date(2026, 12, 21, 13, 11, 0, 0, china),
			reply:        "请求次数已用尽，请稍后再试",
			wantReason:   resources.QuotaExhausted,
			wantDeadline: time.Date(2026, 12, 21, 13, 31, 0, 0, china),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := tc.now
			opens := 0
			open := func(context.Context, Config) (Conversation, error) {
				opens++
				text := tc.reply
				if opens > 1 {
					text = "Fixture https://115.com/s/fixture"
				}
				return &fakeConversation{messages: []Message{{ID: 11, Text: text}}}, nil
			}
			var saved Snapshot
			var last time.Time
			e := NewEngine(open)
			e.now = func() time.Time { return now }
			e.SetQuotaRecorder(func(_ context.Context, state Snapshot, stamp time.Time) error {
				saved, last = state, stamp
				return nil
			})
			q := resources.Query{Title: "Fixture", MediaType: "movie"}
			if _, err := e.Search(ctx, testConfig(), q); !errors.Is(err, tc.wantReason) {
				t.Fatalf("got err=%v want %s", err, tc.wantReason)
			}
			if saved.BackoffReason != tc.wantReason || saved.BackoffUntil == nil || !saved.BackoffUntil.Equal(tc.wantDeadline) {
				t.Fatalf("saved=%+v want reason=%s until=%s", saved, tc.wantReason, tc.wantDeadline)
			}
			reopened := NewEngine(open)
			reopened.now = func() time.Time { return now }
			reopened.RestoreQuota(saved, last)
			now = tc.wantDeadline.Add(-time.Second)
			if _, err := reopened.Search(ctx, testConfig(), q); !errors.Is(err, tc.wantReason) || opens != 1 {
				t.Fatalf("lock lifted early: err=%v opens=%d", err, opens)
			}
			now = tc.wantDeadline
			if rows, err := reopened.Search(ctx, testConfig(), q); err != nil || len(rows) != 1 || opens != 2 {
				t.Fatalf("did not resume at deadline: rows=%v err=%v opens=%d", rows, err, opens)
			}
		})
	}
}

func TestRemoteQuotaUsesShortProbeAndRestoresFloodWait(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 21, 0, 0, 15, 0, china)
	opens := 0
	open := func(context.Context, Config) (Conversation, error) {
		opens++
		if opens == 2 {
			return nil, FloodWait(93 * time.Second)
		}
		return &fakeConversation{messages: []Message{{ID: 11, Text: "今日搜索次数已用尽，请明日再试"}}}, nil
	}
	e := NewEngine(open)
	e.now = func() time.Time { return now }
	q := resources.Query{Title: "Fixture"}
	if _, err := e.Search(ctx, testConfig(), q); !errors.Is(err, resources.QuotaExhausted) {
		t.Fatal(err)
	}
	state, _ := e.Status()
	if state.Queries != 1 || state.BackoffUntil == nil || !state.BackoffUntil.Equal(now.Add(20*time.Minute)) {
		t.Fatalf("expected a 20-minute probe window: %+v", state)
	}
	reopened := NewEngine(open)
	reopened.now = e.now
	reopened.RestoreQuota(state, now)
	if _, err := reopened.Search(ctx, testConfig(), q); !errors.Is(err, resources.QuotaExhausted) || opens != 1 {
		t.Fatalf("restart lost short backoff: err=%v opens=%d", err, opens)
	}
	now = *state.BackoffUntil
	if _, err := reopened.Search(ctx, testConfig(), q); !errors.Is(err, resources.RateLimited) || opens != 2 {
		t.Fatalf("did not probe on time: err=%v opens=%d", err, opens)
	}
	state, _ = reopened.Status()
	if state.BackoffUntil == nil || !state.BackoffUntil.Equal(now.Add(93*time.Second)) {
		t.Fatalf("unexpected FloodWait duration: %+v", state)
	}
	e.RestoreQuota(state, now)
	if _, err := e.Search(ctx, testConfig(), q); !errors.Is(err, resources.RateLimited) || opens != 2 {
		t.Fatalf("restart ignored FloodWait: err=%v opens=%d", err, opens)
	}
}

func TestSearchSerialCancellationAndNoSend(t *testing.T) {
	var opens, live atomic.Int32
	started := make(chan struct{})
	wait := make(chan struct{})
	e := NewEngine(func(context.Context, Config) (Conversation, error) {
		if live.Add(1) != 1 {
			t.Error("overlapping conversations")
		}
		opens.Add(1)
		return &fakeConversation{
			onSend: func(ctx context.Context) error {
				close(started)
				select {
				case <-wait:
					return nil
				case <-ctx.Done():
					return ctx.Err()
				}
			},
			closed:   func() { live.Add(-1) },
			messages: []Message{{ID: 11, Text: "今日剩余次数: 4\nSeverance https://115.com/s/first"}},
		}, nil
	})
	cfg := testConfig()
	q := resources.Query{Title: "Severance", MediaType: "movie"}
	done := make(chan error, 1)
	go func() { _, err := e.Search(context.Background(), cfg, q); done <- err }()
	<-started
	short, cancel := context.WithTimeout(context.Background(), 15*time.Millisecond)
	defer cancel()
	if _, err := e.Search(short, cfg, q); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("waiting query got %v", err)
	}
	close(wait)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	state, connected := e.Status()
	if connected || state.Queries != 1 || state.Remaining == nil || *state.Remaining != 4 {
		t.Fatalf("unexpected quota: %+v", state)
	}
	for _, title := range []string{"https://115.com/s/x", "115.com/s/x", "/start", "hello\n/start"} {
		if _, err := e.Search(context.Background(), cfg, resources.Query{Title: title}); !errors.Is(err, resources.NoMatch) {
			t.Fatalf("unsafe search accepted: %q", title)
		}
	}
	cfg.Enabled = false
	if _, err := e.Search(context.Background(), cfg, q); !errors.Is(err, resources.Disabled) {
		t.Fatalf("disabled got %v", err)
	}
	cfg.Enabled, cfg.Session = true, ""
	if _, err := e.Search(context.Background(), cfg, q); !errors.Is(err, resources.Unauthorized) {
		t.Fatalf("logged out got %v", err)
	}
	if opens.Load() != 1 {
		t.Fatalf("opened %d conversations", opens.Load())
	}
}

func TestSearchTimeoutClosesConversation(t *testing.T) {
	closed := false
	conn := &fakeConversation{closed: func() { closed = true }}
	e := NewEngine(func(context.Context, Config) (Conversation, error) { return conn, nil })
	cfg := testConfig()
	cfg.Timeout = 10 * time.Millisecond
	if _, err := e.Search(context.Background(), cfg, resources.Query{Title: "Severance"}); !errors.Is(err, context.DeadlineExceeded) || !closed {
		t.Fatalf("timeout=%v closed=%v", err, closed)
	}
}

func TestFindReplyAscendingAndIgnoresURLButtons(t *testing.T) {
	const botID int64 = 999
	mkMsg := func(id int32, text string, markup tg.ReplyMarkup) *tg.MessageObj {
		return &tg.MessageObj{
			ID:          id,
			Message:     text,
			PeerID:      &tg.PeerUser{UserID: botID},
			FromID:      &tg.PeerUser{UserID: botID},
			ReplyMarkup: markup,
		}
	}
	urlOnlyMarkup := &tg.ReplyInlineMarkup{
		Rows: []*tg.KeyboardButtonRow{{Buttons: []tg.KeyboardButton{&tg.KeyboardButtonURL{Text: "加入频道", URL: "https://t.me/example"}}}},
	}
	pageMarkup := &tg.ReplyInlineMarkup{
		Rows: []*tg.KeyboardButtonRow{{Buttons: []tg.KeyboardButton{&tg.KeyboardButtonCallback{Text: "下一页", Data: []byte("page:0123456789abcdef:2")}}}},
	}

	// 1. Placeholder with URL button only must NOT be treated as terminal.
	if _, ok := findReply([]tg.Message{mkMsg(101, "正在搜索，请稍候...", urlOnlyMarkup)}, botID, 100, nil); ok {
		t.Fatal("placeholder with URL button prematurely matched")
	}

	// 2. Descending history from Telegram: ascending scan must pick msg 101 before msg 102.
	rows := []tg.Message{
		mkMsg(102, "推广 Severance https://115.com/s/promo", urlOnlyMarkup),
		mkMsg(101, "第 1 页\nSeverance https://115.com/s/real", pageMarkup),
	}
	got, ok := findReply(rows, botID, 100, nil)
	if !ok || got.ID != 101 || !strings.Contains(got.Text, "real") {
		t.Fatalf("expected msg 101, got %+v ok=%v", got, ok)
	}

	// 3. Pagination: edited in-place msg 101 must match ahead of newer msg 102.
	prev := &Message{ID: 101, Text: "第 1 页\nSeverance https://115.com/s/real"}
	editedRows := []tg.Message{
		mkMsg(102, "广告 Severance https://115.com/s/ad", urlOnlyMarkup),
		mkMsg(101, "第 2 页\nSeverance https://115.com/s/page2", pageMarkup),
	}
	got2, ok := findReply(editedRows, botID, 100, prev)
	if !ok || got2.ID != 101 || !strings.Contains(got2.Text, "page2") {
		t.Fatalf("expected in-place edited msg 101, got %+v ok=%v", got2, ok)
	}

	// 4. Message with only pagination callback button matching pageData is terminal.
	got3, ok := findReply([]tg.Message{mkMsg(101, "结果如下", pageMarkup)}, botID, 100, nil)
	if !ok || got3.ID != 101 {
		t.Fatalf("pagination callback button did not match: %+v ok=%v", got3, ok)
	}
}

func TestConnectTimeoutBounds(t *testing.T) {
	shortCtx, cancelShort := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancelShort()
	if _, err := connectTimeout(shortCtx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("sub-200ms remaining got err=%v", err)
	}
	longCtx, cancelLong := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancelLong()
	if d, err := connectTimeout(longCtx); err != nil || d != 15*time.Second {
		t.Fatalf("30s deadline got d=%v err=%v", d, err)
	}
	midCtx, cancelMid := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelMid()
	if d, err := connectTimeout(midCtx); err != nil || d <= 4*time.Second || d > 5*time.Second {
		t.Fatalf("5s deadline got d=%v err=%v", d, err)
	}
}

func TestGogramConnectionsReuseResetAndUnauthorized(t *testing.T) {
	var connects atomic.Int32
	var pools GogramConnections
	pools.connect = func(ctx context.Context, cfg Config) (*gogramConversation, error) {
		connects.Add(1)
		if cfg.Session == "bad" {
			return nil, resources.Unauthorized
		}
		raw, err := tg.NewClient(tg.ClientConfig{AppID: cfg.AppID, AppHash: cfg.AppHash, MemorySession: true, NoPreconnect: true, DisableCache: true, NoUpdates: true, LogLevel: tg.LogDisable})
		if err != nil {
			return nil, err
		}
		tctx, tcancel := context.WithCancel(context.Background())
		fctx, ffail := context.WithCancelCause(tctx)
		done := make(chan struct{})
		close(done)
		return &gogramConversation{
			client: &telegramClient{
				Client:      raw,
				tunnel:      &tunnelState{stop: tcancel, failure: fctx, fail: ffail},
				connectDone: done,
			},
		}, nil
	}
	cfg := Config{AppID: 123, AppHash: "h", Session: "good", Bot: "ayclub_bot"}
	c1, err := pools.Open(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	// Closing an inactive/non-TCP fake client triggers release & disconnect cleanly without panic.
	c1.Close()
	c1.Close()

	// Unauthorized error is cached per config until Reset or config change.
	badCfg := cfg
	badCfg.Session = "bad"
	if _, err := pools.Open(context.Background(), badCfg); !errors.Is(err, resources.Unauthorized) {
		t.Fatalf("want Unauthorized, got %v", err)
	}
	before := connects.Load()
	if _, err := pools.Open(context.Background(), badCfg); !errors.Is(err, resources.Unauthorized) || connects.Load() != before {
		t.Fatalf("rejected session reconnected: connects=%d before=%d err=%v", connects.Load(), before, err)
	}
	pools.Reset()
	if _, err := pools.Open(context.Background(), badCfg); !errors.Is(err, resources.Unauthorized) || connects.Load() != before+1 {
		t.Fatalf("Reset did not clear rejected state: connects=%d before=%d err=%v", connects.Load(), before, err)
	}
	pools.Reset()
}

func expandedGogramRPCError(t *testing.T, code int64, rawMessage, descFormat string) *gogram.ErrResponseCode {
	t.Helper()
	name, info := gogram.TryExpandError(rawMessage)
	desc := descFormat
	if info != nil {
		desc = fmt.Sprintf(descFormat, info)
	}
	return &gogram.ErrResponseCode{
		Code:           code,
		Message:        name,
		Description:    desc,
		AdditionalInfo: info,
	}
}

func TestMigrationDCParsing(t *testing.T) {
	phoneMigrate5 := expandedGogramRPCError(t, 303, "PHONE_MIGRATE_5", "The phone number a user is trying to use for authorization is associated with DC %v")
	networkMigrate5 := expandedGogramRPCError(t, 303, "NETWORK_MIGRATE_5", "The source IP address is associated with DC %v")
	userMigrate2 := expandedGogramRPCError(t, 303, "USER_MIGRATE_2", "The user whose identity is being used to execute queries is associated with DC %v")

	cases := []struct {
		name string
		err  error
		want int
	}{
		{name: "gogram PHONE_MIGRATE_5", err: phoneMigrate5, want: 5},
		{name: "gogram NETWORK_MIGRATE_5", err: networkMigrate5, want: 5},
		{name: "gogram USER_MIGRATE_2", err: userMigrate2, want: 2},
		{name: "wrapped gogram PHONE_MIGRATE_5", err: fmt.Errorf("send code: %w", phoneMigrate5), want: 5},
		{
			name: "gogram int32 additional info",
			err:  &gogram.ErrResponseCode{Code: 303, Message: "PHONE_MIGRATE_X", Description: "associated with DC 3", AdditionalInfo: int32(3)},
			want: 3,
		},
		{
			name: "gogram nil additional info falls back to description",
			err:  &gogram.ErrResponseCode{Code: 303, Message: "PHONE_MIGRATE_X", Description: "The phone number a user is trying to use for authorization is associated with DC 5"},
			want: 5,
		},
		{
			name: "plain formatted PHONE_MIGRATE_X string",
			err:  errors.New("[PHONE_MIGRATE_X] The phone number a user is trying to use for authorization is associated with DC 5 (code 303)"),
			want: 5,
		},
		{
			name: "plain formatted NETWORK_MIGRATE_X string",
			err:  errors.New("[NETWORK_MIGRATE_X] The source IP address is associated with DC 3 (code 303)"),
			want: 3,
		},
		{
			name: "plain formatted USER_MIGRATE_X string",
			err:  errors.New("[USER_MIGRATE_X] The user whose identity is being used to execute queries is associated with DC 2 (code 303)"),
			want: 2,
		},
		{name: "legacy PHONE_MIGRATE_5", err: errors.New("PHONE_MIGRATE_5"), want: 5},
		{name: "legacy NETWORK_MIGRATE_3", err: errors.New("rpc error code 303: NETWORK_MIGRATE_3"), want: 3},
		{name: "legacy USER_MIGRATE_1", err: errors.New("USER_MIGRATE_1"), want: 1},
		{name: "nil error", err: nil, want: 0},
		{name: "out of range DC 0 struct", err: &gogram.ErrResponseCode{Code: 303, Message: "PHONE_MIGRATE_X", Description: "DC 0", AdditionalInfo: 0}, want: 0},
		{name: "out of range DC 6 struct", err: &gogram.ErrResponseCode{Code: 303, Message: "PHONE_MIGRATE_X", Description: "DC 6", AdditionalInfo: 6}, want: 0},
		{name: "out of range DC 0 legacy", err: errors.New("PHONE_MIGRATE_0"), want: 0},
		{name: "out of range DC 6 legacy", err: errors.New("PHONE_MIGRATE_6"), want: 0},
		{name: "out of range DC 15 legacy", err: errors.New("PHONE_MIGRATE_15"), want: 0},
		{name: "out of range DC 0 formatted", err: errors.New("[PHONE_MIGRATE_X] associated with DC 0 (code 303)"), want: 0},
		{name: "out of range DC 6 formatted", err: errors.New("[PHONE_MIGRATE_X] associated with DC 6 (code 303)"), want: 0},
		{name: "non-auth FILE_MIGRATE_X ignored", err: expandedGogramRPCError(t, 303, "FILE_MIGRATE_5", "The file to be accessed is currently stored in DC %v"), want: 0},
		{name: "non-migration error", err: errors.New("PHONE_NUMBER_INVALID"), want: 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := migrationDC(tc.err); got != tc.want {
				t.Fatalf("migrationDC(%v) = %d, want %d", tc.err, got, tc.want)
			}
		})
	}
}

func TestFloodWaitParsingAndTelegramError(t *testing.T) {
	flood42 := expandedGogramRPCError(t, 420, "FLOOD_WAIT_42", "A wait of %v seconds is required before calling the method")
	premium18 := expandedGogramRPCError(t, 420, "FLOOD_PREMIUM_WAIT_18", "A wait of %v seconds is required before calling the method")

	cases := []struct {
		name        string
		err         error
		wantSeconds int
	}{
		{name: "gogram FLOOD_WAIT_42", err: flood42, wantSeconds: 42},
		{name: "gogram FLOOD_PREMIUM_WAIT_18", err: premium18, wantSeconds: 18},
		{name: "wrapped gogram FLOOD_WAIT_42", err: fmt.Errorf("request failed: %w", flood42), wantSeconds: 42},
		{
			name:        "plain formatted FLOOD_WAIT_X string",
			err:         errors.New("[FLOOD_WAIT_X] A wait of 37 seconds is required before calling the method (code 420)"),
			wantSeconds: 37,
		},
		{
			name:        "plain formatted FLOOD_PREMIUM_WAIT_X string",
			err:         errors.New("[FLOOD_PREMIUM_WAIT_X] A wait of 19 seconds is required before calling the method (code 420)"),
			wantSeconds: 19,
		},
		{name: "legacy FLOOD_WAIT_12", err: errors.New("FLOOD_WAIT_12"), wantSeconds: 12},
		{name: "legacy FLOOD_PREMIUM_WAIT_25", err: errors.New("FLOOD_PREMIUM_WAIT_25"), wantSeconds: 25},
		{name: "nil error", err: nil, wantSeconds: 0},
		{
			name:        "zero flood wait struct",
			err:         &gogram.ErrResponseCode{Code: 420, Message: "FLOOD_WAIT_X", Description: "A wait of 0 seconds is required", AdditionalInfo: 0},
			wantSeconds: 0,
		},
		{
			name:        "negative flood wait struct",
			err:         &gogram.ErrResponseCode{Code: 420, Message: "FLOOD_WAIT_X", Description: "A wait of -5 seconds is required", AdditionalInfo: -5},
			wantSeconds: 0,
		},
		{name: "zero legacy flood wait", err: errors.New("FLOOD_WAIT_0"), wantSeconds: 0},
		{name: "negative legacy flood wait", err: errors.New("FLOOD_WAIT_-5"), wantSeconds: 0},
		{
			name:        "zero formatted flood wait",
			err:         errors.New("[FLOOD_WAIT_X] A wait of 0 seconds is required before calling the method (code 420)"),
			wantSeconds: 0,
		},
		{
			name:        "negative formatted flood wait",
			err:         errors.New("[FLOOD_WAIT_X] A wait of -5 seconds is required before calling the method (code 420)"),
			wantSeconds: 0,
		},
		{name: "non-flood error", err: errors.New("PHONE_NUMBER_INVALID"), wantSeconds: 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := floodWaitSeconds(tc.err); got != tc.wantSeconds {
				t.Fatalf("floodWaitSeconds(%v) = %d, want %d", tc.err, got, tc.wantSeconds)
			}
			mapped := telegramError(tc.err)
			if tc.err == nil {
				if mapped != nil {
					t.Fatalf("telegramError(nil) = %v, want nil", mapped)
				}
				return
			}
			if tc.wantSeconds > 0 {
				var fw FloodWait
				if !errors.As(mapped, &fw) || time.Duration(fw) != time.Duration(tc.wantSeconds)*time.Second {
					t.Fatalf("telegramError(%v) = %T(%v), want FloodWait(%ds)", tc.err, mapped, mapped, tc.wantSeconds)
				}
				return
			}
			if !errors.Is(mapped, resources.Failed) {
				t.Fatalf("telegramError(%v) = %v, want resources.Failed", tc.err, mapped)
			}
		})
	}
}

func TestStringSessionPreservesDC5WithZeroDataCenter(t *testing.T) {
	key := bytes.Repeat([]byte{0xCD}, 256)
	raw := append([]byte{5}, net.ParseIP("91.108.56.151").To4()...)
	raw = append(raw, 1, 187) // port 443
	raw = append(raw, key...)
	telethon := "1" + base64.URLEncoding.EncodeToString(raw)
	sess, err := ImportString(telethon, 12345)
	if err != nil {
		t.Fatalf("ImportString failed: %v", err)
	}
	client, err := tg.NewClient(tg.ClientConfig{
		AppID: 12345, AppHash: "hash", StringSession: sess, DataCenter: 0,
		MemorySession: true, NoPreconnect: true, DisableCache: true, NoUpdates: true,
		LogLevel: tg.LogDisable,
	})
	if err != nil {
		t.Fatalf("tg.NewClient failed: %v", err)
	}
	if client.MTProto.Addr != "91.108.56.151:443" || client.GetDC() != 5 {
		t.Fatalf("DataCenter: 0 overrode DC5 session: addr=%q dc=%d", client.MTProto.Addr, client.GetDC())
	}
}

func TestFindReplyAcceptsAlternateDMPeerAndRejectsForeignOrForwarded(t *testing.T) {
	const (
		botID   int64 = 999
		selfID  int64 = 12345
		otherID int64 = 777
	)
	const shareText = "Severance https://115.com/s/valid123"

	// Case B: PeerID == selfID, FromID == botID -> accepted.
	altDM := &tg.MessageObj{
		ID:      101,
		Message: shareText,
		PeerID:  &tg.PeerUser{UserID: selfID},
		FromID:  &tg.PeerUser{UserID: botID},
	}
	got, ok := findReply([]tg.Message{altDM}, botID, 100, nil)
	if !ok || got.ID != 101 {
		t.Fatalf("expected alternate DM form to match, got %+v ok=%v", got, ok)
	}

	// Case A: PeerID == botID, FromID == nil -> accepted.
	nilFromDM := &tg.MessageObj{
		ID:      102,
		Message: shareText,
		PeerID:  &tg.PeerUser{UserID: botID},
	}
	got, ok = findReply([]tg.Message{nilFromDM}, botID, 100, nil)
	if !ok || got.ID != 102 {
		t.Fatalf("expected DM with nil FromID to match, got %+v ok=%v", got, ok)
	}

	// Rejected cases: wrong FromID, outgoing, forwarded, non-PeerUser chat/channel.
	rejected := []struct {
		name string
		msg  *tg.MessageObj
	}{
		{
			name: "other user with self PeerID",
			msg: &tg.MessageObj{
				ID:      103,
				Message: shareText,
				PeerID:  &tg.PeerUser{UserID: selfID},
				FromID:  &tg.PeerUser{UserID: otherID},
			},
		},
		{
			name: "other user with bot PeerID",
			msg: &tg.MessageObj{
				ID:      104,
				Message: shareText,
				PeerID:  &tg.PeerUser{UserID: botID},
				FromID:  &tg.PeerUser{UserID: otherID},
			},
		},
		{
			name: "outgoing message",
			msg: &tg.MessageObj{
				ID:      105,
				Out:     true,
				Message: shareText,
				PeerID:  &tg.PeerUser{UserID: botID},
				FromID:  &tg.PeerUser{UserID: botID},
			},
		},
		{
			name: "forwarded message",
			msg: &tg.MessageObj{
				ID:      106,
				Message: shareText,
				PeerID:  &tg.PeerUser{UserID: selfID},
				FromID:  &tg.PeerUser{UserID: botID},
				FwdFrom: &tg.MessageFwdHeader{},
			},
		},
		{
			name: "channel peer rejected",
			msg: &tg.MessageObj{
				ID:      107,
				Message: shareText,
				PeerID:  &tg.PeerChannel{ChannelID: botID},
				FromID:  &tg.PeerUser{UserID: botID},
			},
		},
	}
	for _, tc := range rejected {
		t.Run(tc.name, func(t *testing.T) {
			if msg, ok := findReply([]tg.Message{tc.msg}, botID, 100, nil); ok {
				t.Fatalf("expected %s to be rejected, got %+v", tc.name, msg)
			}
		})
	}
}

func TestSnapshotMessageExtractsShareLinksFromURLButtons(t *testing.T) {
	msg := &tg.MessageObj{
		ID:      201,
		Message: "找到以下资源：",
		PeerID:  &tg.PeerUser{UserID: 999},
		FromID:  &tg.PeerUser{UserID: 999},
		ReplyMarkup: &tg.ReplyInlineMarkup{
			Rows: []*tg.KeyboardButtonRow{
				{Buttons: []tg.KeyboardButton{
					&tg.KeyboardButtonURL{Text: "  Severance S02E03 2160p  ", URL: "https://115.com/s/btn1?password=abcd"},
					&tg.KeyboardButtonURL{Text: "Severance S02E03 1080p", URL: "https://115cdn.com/s/btn2?pwd=efgh"},
				}},
				{Buttons: []tg.KeyboardButton{
					&tg.KeyboardButtonURL{Text: "Severance S02E03 720p", URL: "https://anxia.com/s/btn3"},
					&tg.KeyboardButtonURL{Text: "加入频道", URL: "https://t.me/example"},
				}},
			},
		},
	}
	snap := snapshotMessage(msg)
	if len(snap.Buttons) != 4 {
		t.Fatalf("expected 4 buttons, got %+v", snap.Buttons)
	}
	for i, b := range snap.Buttons {
		if b.Data != "" {
			t.Fatalf("URL button %d unexpectedly set Data=%q", i, b.Data)
		}
	}
	if len(snap.Entities) != 3 {
		t.Fatalf("expected 3 share entities (ignoring t.me), got %+v", snap.Entities)
	}
	if snap.Entities[0].Label != "Severance S02E03 2160p" || snap.Entities[0].URL != "https://115.com/s/btn1?password=abcd" {
		t.Fatalf("unexpected entity[0]: %+v", snap.Entities[0])
	}
	if snap.Entities[1].URL != "https://115cdn.com/s/btn2?pwd=efgh" || snap.Entities[2].URL != "https://anxia.com/s/btn3" {
		t.Fatalf("unexpected entities: %+v", snap.Entities)
	}

	// findReply recognizes URL-button share links and Parse extracts candidates.
	got, ok := findReply([]tg.Message{msg}, 999, 200, nil)
	if !ok || got.ID != 201 {
		t.Fatalf("findReply did not match URL-button share links: %+v ok=%v", got, ok)
	}
	rows := Parse(got, resources.Query{Title: "Severance", Season: 2, MediaType: "tv", Episodes: []int{3}}, false)
	if len(rows) != 3 || rows[0].Password != "abcd" || rows[1].Password != "efgh" {
		t.Fatalf("Parse extracted unexpected candidates: %+v", rows)
	}
}

func TestBroadenedNoResultsAndRateNotice(t *testing.T) {
	for _, phrase := range []string{
		"未找到相关内容",
		"没有搜索到",
		"暂未收录",
		"搜索结果为空",
		"未查询到该影片",
		"暂无相关数据",
		"无相关资源",
		"未匹配到结果",
	} {
		t.Run("no_results/"+phrase, func(t *testing.T) {
			e := NewEngine(func(context.Context, Config) (Conversation, error) {
				return &fakeConversation{messages: []Message{{ID: 11, Text: phrase}}}, nil
			})
			if _, err := e.Search(context.Background(), testConfig(), resources.Query{Title: "Severance"}); !errors.Is(err, resources.NoMatch) {
				t.Fatalf("phrase %q got err=%v, want NoMatch", phrase, err)
			}
		})
	}

	for _, notice := range []string{
		"⏳ 提示：\n查询过于频繁，请 15 秒后再试",
		"🔥 系统提示\n您的请求正在冷却中，请稍候",
		"🚫 触发限流保护\n请勿频繁提交搜索请求",
	} {
		t.Run("rate_notice/"+notice, func(t *testing.T) {
			var logs bytes.Buffer
			cfg := testConfig()
			cfg.AppHash = "super-secret-hash-123"
			cfg.Session = "super-secret-session-456"
			cfg.Proxy = "socks5://proxyuser:proxypass@127.0.0.1:7890"
			cfg.Logger = logx.New(logx.Options{Writer: &logs})
			e := NewEngine(func(context.Context, Config) (Conversation, error) {
				return &fakeConversation{messages: []Message{{ID: 11, Text: notice + " " + cfg.AppHash}}}, nil
			})
			if _, err := e.Search(context.Background(), cfg, resources.Query{Title: "Severance"}); !errors.Is(err, resources.RateLimited) {
				t.Fatalf("notice %q got err=%v, want RateLimited", notice, err)
			}
			for _, secret := range []string{cfg.AppHash, cfg.Session, cfg.Proxy, "proxypass"} {
				if strings.Contains(logs.String(), secret) {
					t.Fatalf("rate limit log leaked %q: %s", secret, logs.String())
				}
			}
		})
	}

	// Share-link messages containing rate/noResults words must NOT trigger rateNotice or noResults.
	withShare := "冷却中 Severance https://115.com/s/validshare 暂未收录"
	if isRateNotice(withShare) {
		t.Fatal("isRateNotice matched message containing shareLink")
	}
	e := NewEngine(func(context.Context, Config) (Conversation, error) {
		return &fakeConversation{messages: []Message{{ID: 11, Text: withShare}}}, nil
	})
	rows, err := e.Search(context.Background(), testConfig(), resources.Query{Title: "Severance", MediaType: "movie"})
	if err != nil || len(rows) != 1 {
		t.Fatalf("share-link message misclassified: rows=%+v err=%v", rows, err)
	}
}

func TestPollConversationReplyWaitsLoadingAndReturnsStableUnmatched(t *testing.T) {
	const botID int64 = 999
	const sentID int32 = 100
	var polls int
	loadingMsg := &tg.MessageObj{
		ID:      101,
		Message: "正在搜索，请稍候...",
		PeerID:  &tg.PeerUser{UserID: botID},
		FromID:  &tg.PeerUser{UserID: botID},
	}
	unmatchedMsg := &tg.MessageObj{
		ID:      101,
		Message: "请先绑定账号后再使用机器人",
		PeerID:  &tg.PeerUser{UserID: botID},
		FromID:  &tg.PeerUser{UserID: botID},
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	got, err := pollConversationReply(
		ctx,
		2*time.Millisecond,
		botID,
		sentID,
		nil,
		func(context.Context) ([]tg.Message, error) {
			polls++
			if polls <= 2 {
				return []tg.Message{loadingMsg}, nil
			}
			return []tg.Message{unmatchedMsg}, nil
		},
		nil,
		nil,
	)
	if err != nil {
		t.Fatalf("pollConversationReply returned error: %v", err)
	}
	if got.ID != 101 || got.Text != unmatchedMsg.Message {
		t.Fatalf("unexpected reply: %+v", got)
	}
	// 2 loading polls + 5 consecutive stable unmatched polls = 7 polls total.
	if polls != 2+stableUnmatchedPolls {
		t.Fatalf("polls=%d, want %d", polls, 2+stableUnmatchedPolls)
	}
}

func TestPollConversationReplyTimeoutLogsRedactedSummary(t *testing.T) {
	const botID int64 = 999
	const (
		secretHash    = "secret-app-hash-xyz"
		secretSession = "secret-session-xyz"
		secretProxy   = "http://user:topsecret@127.0.0.1:7890"
	)
	var logs bytes.Buffer
	conv := &gogramConversation{
		logger:  logx.New(logx.Options{Writer: &logs}),
		secrets: []string{secretHash, secretSession, secretProxy},
	}
	rows := []tg.Message{
		&tg.MessageObj{ID: 100, Out: true, Message: "query", PeerID: &tg.PeerUser{UserID: botID}},
		&tg.MessageObj{ID: 99, Message: "old", PeerID: &tg.PeerUser{UserID: botID}},
		&tg.MessageObj{ID: 101, Message: "fwd", PeerID: &tg.PeerUser{UserID: botID}, FwdFrom: &tg.MessageFwdHeader{}},
		&tg.MessageObj{ID: 102, Message: "other", PeerID: &tg.PeerUser{UserID: 555}, FromID: &tg.PeerUser{UserID: 555}},
		&tg.MessageObj{ID: 103, Message: "wrong reply", PeerID: &tg.PeerUser{UserID: botID}, ReplyTo: &tg.MessageReplyHeaderObj{ReplyToMsgID: 50}},
		&tg.MessageObj{
			ID:      104,
			Message: "正在搜索 " + secretHash + " https://private.example/leak?token=abc",
			PeerID:  &tg.PeerUser{UserID: botID},
			FromID:  &tg.PeerUser{UserID: botID},
			ReplyMarkup: &tg.ReplyInlineMarkup{
				Rows: []*tg.KeyboardButtonRow{{Buttons: []tg.KeyboardButton{
					&tg.KeyboardButtonURL{Text: "按钮 " + secretProxy, URL: "https://t.me/example"},
				}}},
			},
		},
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	_, err := pollConversationReply(
		ctx,
		5*time.Millisecond,
		botID,
		100,
		nil,
		func(context.Context) ([]tg.Message, error) { return rows, nil },
		nil,
		conv.logTimeout,
		conv.secrets...,
	)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected DeadlineExceeded, got %v", err)
	}
	out := logs.String()
	for _, want := range []string{`"rows_total":6`, `"skipped_out":1`, `"skipped_id":1`, `"skipped_fwd":1`, `"skipped_peer":1`, `"skipped_reply":1`, `"unmatched_count":1`, `"newest_buttons":1`} {
		if !strings.Contains(out, want) {
			t.Fatalf("timeout summary missing %s: %s", want, out)
		}
	}
	for _, secret := range []string{secretHash, secretSession, secretProxy, "topsecret", "private.example"} {
		if strings.Contains(out, secret) {
			t.Fatalf("timeout summary leaked %q: %s", secret, out)
		}
	}
}

func TestEngineLogsRedactedZeroCandidatesAndFloodWait(t *testing.T) {
	const (
		secretHash    = "secret-app-hash-999"
		secretSession = "secret-session-999"
		secretProxy   = "socks5://alice:bobsecret@127.0.0.1:7890"
	)
	var logs bytes.Buffer
	cfg := testConfig()
	cfg.AppHash = secretHash
	cfg.Session = secretSession
	cfg.Proxy = secretProxy
	cfg.Logger = logx.New(logx.Options{Writer: &logs})

	e := NewEngine(func(context.Context, Config) (Conversation, error) {
		return &fakeConversation{messages: []Message{{
			ID:      11,
			Text:    "未能识别格式 " + secretHash + " " + secretSession + " https://secret.test/x",
			Buttons: []Button{{Text: "帮助"}},
		}}}, nil
	})
	rows, err := e.Search(context.Background(), cfg, resources.Query{Title: "Severance", TMDBID: 95396, MediaType: "tv"})
	if err != nil || len(rows) != 0 {
		t.Fatalf("expected empty non-error result, got rows=%+v err=%v", rows, err)
	}
	out := logs.String()
	for _, want := range []string{`"msg_id":11`, `"sent_id":10`, `"used_tmdb_id":true`, `"buttons_count":1`, `"excerpt"`} {
		if !strings.Contains(out, want) {
			t.Fatalf("page 1 zero-candidate log missing %s: %s", want, out)
		}
	}
	for _, secret := range []string{secretHash, secretSession, secretProxy, "bobsecret", "secret.test"} {
		if strings.Contains(out, secret) {
			t.Fatalf("zero-candidate log leaked %q: %s", secret, out)
		}
	}
}
