package notify

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"mediahub-go/internal/gateway/telegram"
)

type scriptedTelegram struct {
	mu      sync.Mutex
	handler func(ctx context.Context, req telegram.SendMessageRequest, attempt int) (*telegram.MessageResult, error)
	calls   map[string]int
	reqs    []telegram.SendMessageRequest
}

func (f *scriptedTelegram) Configured() bool      { return true }
func (f *scriptedTelegram) DefaultChatID() string { return "1001" }
func (f *scriptedTelegram) SendMessage(ctx context.Context, req telegram.SendMessageRequest) (*telegram.MessageResult, error) {
	f.mu.Lock()
	if f.calls == nil {
		f.calls = make(map[string]int)
	}
	f.calls[req.ChatID]++
	attempt := f.calls[req.ChatID]
	f.reqs = append(f.reqs, req)
	h := f.handler
	f.mu.Unlock()
	return h(ctx, req, attempt)
}
func (f *scriptedTelegram) SendPhoto(context.Context, telegram.SendPhotoRequest) (*telegram.MessageResult, error) {
	return &telegram.MessageResult{MessageID: 1}, nil
}
func (f *scriptedTelegram) DeleteMessage(context.Context, string, int64) error { return nil }

func TestSendTransferNoticeWithButtons_RetriesTransientTimeoutPreservingHTML(t *testing.T) {
	tg := &scriptedTelegram{
		handler: func(_ context.Context, req telegram.SendMessageRequest, attempt int) (*telegram.MessageResult, error) {
			switch attempt {
			case 1:
				return nil, errors.New(`telegram sendMessage http error: Post "https://api.telegram.org/bot[REDACTED]/sendMessage": context deadline exceeded`)
			case 2:
				return nil, errors.New(`telegram sendMessage http error: net/http: TLS handshake timeout`)
			default:
				return &telegram.MessageResult{MessageID: 42, ChatID: req.ChatID}, nil
			}
		},
	}
	svc := NewEngine(Config{TGChatID: "5509078392"}, Dependencies{Telegram: tg})
	svc.systemNoticeRetryDelays = []time.Duration{time.Millisecond, time.Millisecond}
	svc.systemNoticeAttemptTimeout = time.Second

	err := svc.SendTransferNoticeWithButtons(
		context.Background(),
		"<b>115 转存完成</b>\n来源：影巢\n标题：<code>这个杀手不太冷 (1994)</code>",
		[]map[string]string{{"text": "查看该待入库工单", "url": "https://mh.example.com/requests_admin?filter=7"}},
	)
	if err != nil {
		t.Fatalf("expected retry to succeed, got err=%v", err)
	}
	tg.mu.Lock()
	defer tg.mu.Unlock()
	if len(tg.reqs) != 3 {
		t.Fatalf("expected 3 attempts, got %d", len(tg.reqs))
	}
	last := tg.reqs[2]
	if last.ParseMode != "HTML" || !strings.Contains(last.Text, "<b>115 转存完成</b>") || last.ReplyMarkup == nil {
		t.Fatalf("expected retry to preserve HTML & inline keyboard buttons, got %+v", last)
	}
}

func TestSendTransferNoticeWithButtons_MultiRecipientIsolation(t *testing.T) {
	tg := &scriptedTelegram{
		handler: func(_ context.Context, req telegram.SendMessageRequest, _ int) (*telegram.MessageResult, error) {
			if req.ChatID == "111" {
				return nil, errors.New("telegram sendMessage http error: context deadline exceeded")
			}
			return &telegram.MessageResult{MessageID: 77, ChatID: req.ChatID}, nil
		},
	}
	svc := NewEngine(Config{TGChatID: "111,222"}, Dependencies{Telegram: tg})
	svc.systemNoticeRetryDelays = []time.Duration{time.Millisecond}
	svc.systemNoticeAttemptTimeout = 50 * time.Millisecond

	err := svc.SendTransferNoticeWithButtons(
		context.Background(),
		"<b>115 转存失败</b>\n详情：链接失效",
		[]map[string]string{{"text": "前往工单大厅排查", "url": "https://admin.example.net/requests_admin"}},
	)
	if err != nil {
		t.Fatalf("expected partial delivery to chat 222 to succeed, got %v", err)
	}
	tg.mu.Lock()
	defer tg.mu.Unlock()
	if tg.calls["111"] != 2 {
		t.Fatalf("expected chat 111 to attempt 2 times, got %d", tg.calls["111"])
	}
	if tg.calls["222"] != 1 {
		t.Fatalf("expected chat 222 to succeed on 1st attempt, got %d", tg.calls["222"])
	}
}

func TestSendTransferNoticeWithButtons_HTMLParseAndMarkupFallbacks(t *testing.T) {
	t.Run("html_parse_400_falls_back_to_plain_text", func(t *testing.T) {
		tg := &scriptedTelegram{
			handler: func(_ context.Context, req telegram.SendMessageRequest, attempt int) (*telegram.MessageResult, error) {
				if attempt == 1 {
					return nil, errors.New("telegram sendMessage failed: http=400 error_code=400 description=Bad Request: can't parse entities")
				}
				return &telegram.MessageResult{MessageID: 88, ChatID: req.ChatID}, nil
			},
		}
		svc := NewEngine(Config{TGChatID: "111"}, Dependencies{Telegram: tg})
		svc.systemNoticeRetryDelays = []time.Duration{time.Millisecond}
		if err := svc.SendTransferNotice(context.Background(), "<b>115 转存失败</b>"); err != nil {
			t.Fatalf("expected plain text fallback to succeed, got %v", err)
		}
		tg.mu.Lock()
		defer tg.mu.Unlock()
		if len(tg.reqs) != 2 || tg.reqs[1].ParseMode != "" || strings.Contains(tg.reqs[1].Text, "<b>") {
			t.Fatalf("unexpected fallback reqs: %+v", tg.reqs)
		}
	})

	t.Run("invalid_markup_400_falls_back_without_buttons", func(t *testing.T) {
		tg := &scriptedTelegram{
			handler: func(_ context.Context, req telegram.SendMessageRequest, attempt int) (*telegram.MessageResult, error) {
				if attempt == 1 {
					return nil, errors.New("telegram sendMessage failed: http=400 error_code=400 description=Bad Request: BUTTON_URL_INVALID")
				}
				return &telegram.MessageResult{MessageID: 89, ChatID: req.ChatID}, nil
			},
		}
		svc := NewEngine(Config{TGChatID: "111"}, Dependencies{Telegram: tg})
		svc.systemNoticeRetryDelays = []time.Duration{time.Millisecond}
		err := svc.SendTransferNoticeWithButtons(
			context.Background(),
			"<b>115 转存完成</b>",
			[]map[string]string{{"text": "bad", "url": "http://localhost/requests_admin"}},
		)
		if err != nil {
			t.Fatalf("expected markup fallback to succeed, got %v", err)
		}
		tg.mu.Lock()
		defer tg.mu.Unlock()
		if len(tg.reqs) != 2 || tg.reqs[1].ReplyMarkup != nil || tg.reqs[1].ParseMode != "HTML" {
			t.Fatalf("expected HTML preserved without buttons, got %+v", tg.reqs)
		}
	})
}
