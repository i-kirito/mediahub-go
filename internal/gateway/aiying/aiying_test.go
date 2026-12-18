package aiying

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"errors"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"mediahub-go/internal/domain/resources"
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
	fromDB, err := ImportSQLite(context.Background(), path, 123)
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
	for _, bad := range []string{"fake.session", dir + "/../" + filepath.Base(dir) + "/fake.session", alias, oversized, dir} {
		result, err := ImportSQLite(context.Background(), bad, 123)
		if err == nil || result != "" || strings.Contains(err.Error(), bad) {
			t.Fatal("invalid path was accepted or echoed")
		}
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
	return nil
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
	if err != nil || len(out) != 2 || !reflect.DeepEqual(conn.clicks, []string{next}) || conn.query != "Severance S02" {
		t.Fatalf("search=%v err=%v clicks=%v query=%q", out, err, conn.clicks, conn.query)
	}
}

func TestSearchBotNoticesAndBackoff(t *testing.T) {
	for _, test := range []struct {
		text    string
		want    resources.Code
		blocked bool
	}{
		{"❌ 本月搜索次数已用尽，请下月再试", resources.QuotaExhausted, true},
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

func TestSearchSerialCancellationQuotaAndNoSend(t *testing.T) {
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
	cfg.DailyLimit = 1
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
	if _, err := e.Search(context.Background(), cfg, q); !errors.Is(err, resources.QuotaExhausted) {
		t.Fatalf("quota error %v", err)
	}
	cfg.DailyLimit = 0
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
