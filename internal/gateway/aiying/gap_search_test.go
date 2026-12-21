package aiying

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"mediahub-go/internal/domain/resources"
)

func TestGapSearchTermAndPartialPagination(t *testing.T) {
	first := Message{ID: 11, Text: "第 1 页\n遮天 (2023) 更至194集 1.07G https://115.com/s/first",
		Buttons: []Button{{Text: "下一页", Data: "page:0123456789abcdef:2"}}}
	for _, test := range []struct {
		name  string
		tmdb  int
		query string
		next  []Message
		click error
	}{
		{name: "点击失败", tmdb: 207347, query: "207347", click: errors.New("click failed")},
		{name: "无页码", query: "遮天", next: []Message{{ID: 12, Text: "遮天 全集 https://115.com/s/unknown"}}},
		{name: "超时", query: "遮天"},
		{name: "内容不变", query: "遮天", next: []Message{{ID: 11, Text: first.Text, Buttons: first.Buttons}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			conn := &fakeConversation{messages: append([]Message{first}, test.next...), clickErr: test.click}
			engine := NewEngine(func(context.Context, Config) (Conversation, error) { return conn, nil })
			cfg := testConfig()
			cfg.Timeout, cfg.AllowPack = 40*time.Millisecond, true
			results, err := engine.Search(context.Background(), cfg, resources.Query{Title: " 遮天 ", TMDBID: test.tmdb, Season: 1, Episodes: []int{194}, MediaType: "tv"})
			if err != nil || conn.query != test.query || len(results) != 1 || results[0].Size != "1.07G" {
				t.Fatalf("term=%q results=%+v err=%v", conn.query, results, err)
			}
		})
	}
}

func TestParseSeasonOnePackAndSingleLetterSizes(t *testing.T) {
	for _, item := range []struct {
		label, size string
		want        bool
	}{
		{"遮天 热更 520M", "520M", true},
		{"遮天 完结 2.4T", "2.4T", true},
		{"遮天 全集 2.4GiB", "2.4GiB", true},
		{"遮天 第二季 全集 2G", "", false},
		{"遮天 S02 全集 2G", "", false},
		{"[电影] 遮天 全集 2G", "", false},
	} {
		message := Message{Text: item.label + " https://115.com/s/fixture"}
		rows := Parse(message, resources.Query{Title: "遮天", MediaType: "tv", Season: 1, Episodes: []int{1}}, true)
		if (len(rows) == 1) != item.want || (item.want && rows[0].Size != item.size) {
			t.Fatalf("%s: %+v", item.label, rows)
		}
	}
	if rows := Parse(Message{Text: "遮天 1.07G https://115.com/s/fixture"}, resources.Query{Title: "遮天"}, false); len(rows) != 1 {
		t.Fatal(rows)
	}
}

func TestSearchKeepsPaginationBlockingErrorsWithFirstPage(t *testing.T) {
	first := Message{ID: 11, Text: "第 1 页\nFixture https://115.com/s/first",
		Buttons: []Button{{Text: "下一页", Data: "page:0123456789abcdef:2"}}}
	for _, tt := range []struct {
		name  string
		click error
		reply string
		want  resources.Code
	}{
		{name: "rejected session", click: fmt.Errorf("click: %w", resources.Unauthorized), want: resources.Unauthorized},
		{name: "monthly quota notice", reply: "本月搜索次数已用尽，请下月再试", want: resources.MonthlyQuotaExhausted},
		{name: "rate notice", reply: "搜索太频繁，请 12 秒后再试", want: resources.RateLimited},
		{name: "telegram flood wait", click: FloodWait(time.Minute), want: resources.RateLimited},
	} {
		t.Run(tt.name, func(t *testing.T) {
			conn := &fakeConversation{messages: []Message{first, {ID: 12, Text: tt.reply}}, clickErr: tt.click}
			engine := NewEngine(func(context.Context, Config) (Conversation, error) { return conn, nil })
			rows, err := engine.Search(context.Background(), testConfig(), resources.Query{Title: "Fixture"})
			if !errors.Is(err, tt.want) || len(rows) != 1 || rows[0].URL != "https://115.com/s/first" {
				t.Fatalf("rows=%+v, err=%v, want %s with first page", rows, err, tt.want)
			}
		})
	}
}
