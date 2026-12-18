package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestUnpinChatMessagePayloadValidationAndRedaction(t *testing.T) {
	const token = "123456789:AAH_unpin_secret_token_XYZ"

	var mu sync.Mutex
	var methods []string
	var bodies []string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		methods = append(methods, strings.TrimPrefix(r.URL.Path, "/bot"+token+"/"))
		bodies = append(bodies, string(raw))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"result":true}`))
	}))
	defer srv.Close()

	client, err := NewClientWithConfig(Config{
		BotToken:   token,
		ChatID:     "-1009999999999",
		BaseURL:    srv.URL,
		HTTPClient: srv.Client(),
	})
	if err != nil {
		t.Fatalf("NewClientWithConfig: %v", err)
	}

	if err := client.UnpinChatMessage(context.Background(), "-1002719071228", 456); err != nil {
		t.Fatalf("UnpinChatMessage: %v", err)
	}

	mu.Lock()
	if len(methods) != 1 || methods[0] != "unpinChatMessage" {
		mu.Unlock()
		t.Fatalf("expected unpinChatMessage method, got %v", methods)
	}
	if bodies[0] != `{"chat_id":"-1002719071228","message_id":456}` {
		mu.Unlock()
		t.Fatalf("unexpected unpinChatMessage body: %s", bodies[0])
	}
	mu.Unlock()

	if err := client.UnpinChatMessage(context.Background(), "   ", 456); !errors.Is(err, ErrChatIDRequired) {
		t.Fatalf("expected ErrChatIDRequired for empty chat_id, got %v", err)
	}
	if err := client.UnpinChatMessage(context.Background(), "-1002719071228", 0); err == nil || err.Error() != "telegram: positive message_id is required" {
		t.Fatalf("expected positive message_id error, got %v", err)
	}
	if err := client.UnpinChatMessage(context.Background(), "-1002719071228", -1); err == nil || err.Error() != "telegram: positive message_id is required" {
		t.Fatalf("expected positive message_id error for negative id, got %v", err)
	}

	mu.Lock()
	callCount := len(methods)
	mu.Unlock()
	if callCount != 1 {
		t.Fatalf("validation failures must not issue HTTP requests, got %d calls", callCount)
	}

	unconfigured, err := NewClientWithConfig(Config{BaseURL: srv.URL, HTTPClient: srv.Client()})
	if err != nil {
		t.Fatalf("NewClientWithConfig unconfigured: %v", err)
	}
	if err := unconfigured.UnpinChatMessage(context.Background(), "-1002719071228", 456); !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("expected ErrNotConfigured, got %v", err)
	}

	errSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"ok":false,"error_code":500,"description":"failed for bot` + token + `"}`))
	}))
	defer errSrv.Close()

	errClient, err := NewClientWithConfig(Config{
		BotToken:   token,
		ChatID:     "-1009999999999",
		BaseURL:    errSrv.URL,
		HTTPClient: errSrv.Client(),
	})
	if err != nil {
		t.Fatalf("NewClientWithConfig errClient: %v", err)
	}
	err = errClient.UnpinChatMessage(context.Background(), "-1002719071228", 456)
	if err == nil {
		t.Fatalf("expected unpinChatMessage API error")
	}
	if strings.Contains(err.Error(), token) || strings.Contains(err.Error(), "bot123456789") {
		t.Fatalf("unpinChatMessage error leaked bot token: %s", err.Error())
	}
}

func TestGetUpdatesPayloadParsingAndTimeoutExtension(t *testing.T) {
	const token = "123456789:AAH_updates_secret_token_XYZ"

	var mu sync.Mutex
	var payloads []map[string]any

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/bot"+token+"/getUpdates" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode getUpdates body: %v", err)
		}
		mu.Lock()
		payloads = append(payloads, body)
		mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"ok": true,
			"result": [
				{
					"update_id": 10,
					"message": {
						"message_id": 5501,
						"chat": {"id": -1002719071228, "type": "supergroup"},
						"is_automatic_forward": true,
						"forward_origin": {
							"type": "channel",
							"chat": {"id": -1002083717355, "type": "channel"},
							"message_id": 1001
						}
					}
				},
				{
					"update_id": 11,
					"message": {
						"message_id": 5502,
						"chat": {"id": -1002719071228, "type": "supergroup"},
						"is_automatic_forward": true,
						"forward_from_chat": {"id": -1002083717355, "type": "channel"},
						"forward_from_message_id": 1002
					}
				}
			]
		}`))
	}))
	defer srv.Close()

	client, err := NewClientWithConfig(Config{
		BotToken:   token,
		BaseURL:    srv.URL,
		HTTPClient: srv.Client(),
	})
	if err != nil {
		t.Fatalf("NewClientWithConfig: %v", err)
	}

	updates, err := client.GetUpdates(context.Background(), 5, 25, []string{"message"})
	if err != nil {
		t.Fatalf("GetUpdates: %v", err)
	}
	if len(updates) != 2 {
		t.Fatalf("expected 2 updates, got %d", len(updates))
	}
	if updates[0].UpdateID != 10 || updates[0].Message == nil || !updates[0].Message.IsAutomaticForward {
		t.Fatalf("unexpected first update: %+v", updates[0])
	}
	chatID, msgID, ok := updates[0].Message.OriginChannelMessage()
	if !ok || chatID != "-1002083717355" || msgID != 1001 {
		t.Fatalf("unexpected forward_origin: chat=%q msg=%d ok=%v", chatID, msgID, ok)
	}
	if updates[1].Message == nil || updates[1].Message.ForwardFromChat == nil ||
		updates[1].Message.ForwardFromChat.ID != -1002083717355 ||
		updates[1].Message.ForwardFromMessageID != 1002 {
		t.Fatalf("unexpected legacy forward fields: %+v", updates[1].Message)
	}
	chatID, msgID, ok = updates[1].Message.OriginChannelMessage()
	if !ok || chatID != "-1002083717355" || msgID != 1002 {
		t.Fatalf("unexpected legacy origin: chat=%q msg=%d ok=%v", chatID, msgID, ok)
	}

	mu.Lock()
	if len(payloads) != 1 {
		mu.Unlock()
		t.Fatalf("expected 1 payload, got %d", len(payloads))
	}
	first := payloads[0]
	mu.Unlock()
	if first["offset"] != float64(5) || first["timeout"] != float64(25) {
		t.Fatalf("unexpected getUpdates payload: %v", first)
	}
	allowed, ok := first["allowed_updates"].([]any)
	if !ok || len(allowed) != 1 || allowed[0] != "message" {
		t.Fatalf("unexpected allowed_updates: %v", first["allowed_updates"])
	}

	if _, err := client.GetUpdates(context.Background(), 0, 0, nil); err != nil {
		t.Fatalf("GetUpdates minimal payload: %v", err)
	}
	mu.Lock()
	second := payloads[1]
	mu.Unlock()
	if _, exists := second["offset"]; exists {
		t.Fatalf("offset must be omitted when <= 0: %v", second)
	}
	if second["timeout"] != float64(0) {
		t.Fatalf("timeout=0 must be included: %v", second)
	}
	if _, exists := second["allowed_updates"]; exists {
		t.Fatalf("allowed_updates must be omitted when empty: %v", second)
	}

	slowSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(80 * time.Millisecond)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"result":[]}`))
	}))
	defer slowSrv.Close()

	baseClient := slowSrv.Client()
	shortTimeoutClient := &http.Client{
		Transport: baseClient.Transport,
		Timeout:   30 * time.Millisecond,
	}
	longPollClient, err := NewClientWithConfig(Config{
		BotToken:   token,
		BaseURL:    slowSrv.URL,
		HTTPClient: shortTimeoutClient,
	})
	if err != nil {
		t.Fatalf("NewClientWithConfig longPollClient: %v", err)
	}
	if _, err := longPollClient.GetUpdates(context.Background(), 0, 1, []string{"message"}); err != nil {
		t.Fatalf("GetUpdates long poll should extend HTTP timeout, got %v", err)
	}
}

func TestGetUpdatesConflictError(t *testing.T) {
	const token = "123456789:AAH_conflict_secret_token_XYZ"

	tests := []struct {
		name       string
		statusCode int
		body       string
	}{
		{
			name:       "http 409",
			statusCode: http.StatusConflict,
			body:       `{"ok":false,"error_code":409,"description":"Conflict: terminated by other getUpdates request; token bot` + token + `"}`,
		},
		{
			name:       "api envelope 409",
			statusCode: http.StatusOK,
			body:       `{"ok":false,"error_code":409,"description":"Conflict: terminated by other getUpdates request"}`,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.statusCode)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()

			client, err := NewClientWithConfig(Config{
				BotToken:   token,
				BaseURL:    srv.URL,
				HTTPClient: srv.Client(),
			})
			if err != nil {
				t.Fatalf("NewClientWithConfig: %v", err)
			}
			_, err = client.GetUpdates(context.Background(), 0, 0, []string{"message"})
			if !errors.Is(err, ErrUpdateConflict) {
				t.Fatalf("expected ErrUpdateConflict, got %v", err)
			}
			if strings.Contains(err.Error(), token) || strings.Contains(err.Error(), "bot123456789") {
				t.Fatalf("conflict error leaked bot token: %s", err.Error())
			}
		})
	}
}

func TestIncomingMessageOriginChannelMessage(t *testing.T) {
	tests := []struct {
		name      string
		message   *IncomingMessage
		wantChat  string
		wantMsgID int64
		wantOK    bool
	}{
		{
			name:    "nil message",
			message: nil,
		},
		{
			name: "bot api 7 forward_origin",
			message: &IncomingMessage{
				IsAutomaticForward: true,
				ForwardOrigin: &ForwardOrigin{
					Type:      "channel",
					Chat:      &IncomingChat{ID: -1002083717355, Type: "channel"},
					MessageID: 1001,
				},
			},
			wantChat:  "-1002083717355",
			wantMsgID: 1001,
			wantOK:    true,
		},
		{
			name: "legacy forward_from_chat",
			message: &IncomingMessage{
				IsAutomaticForward:   true,
				ForwardFromChat:      &IncomingChat{ID: -1002083717355, Type: "channel"},
				ForwardFromMessageID: 1002,
			},
			wantChat:  "-1002083717355",
			wantMsgID: 1002,
			wantOK:    true,
		},
		{
			name: "sender_chat fallback",
			message: &IncomingMessage{
				IsAutomaticForward:   true,
				SenderChat:           &IncomingChat{ID: -1002083717355, Type: "channel"},
				ForwardFromMessageID: 1003,
			},
			wantChat:  "-1002083717355",
			wantMsgID: 1003,
			wantOK:    true,
		},
		{
			name: "not automatic forward",
			message: &IncomingMessage{
				IsAutomaticForward: false,
				ForwardOrigin: &ForwardOrigin{
					Type:      "channel",
					Chat:      &IncomingChat{ID: -1002083717355, Type: "channel"},
					MessageID: 1001,
				},
			},
		},
		{
			name: "forward_origin non-channel without legacy",
			message: &IncomingMessage{
				IsAutomaticForward: true,
				ForwardOrigin: &ForwardOrigin{
					Type:      "user",
					Chat:      &IncomingChat{ID: 42, Type: "private"},
					MessageID: 1001,
				},
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			chatID, msgID, ok := tc.message.OriginChannelMessage()
			if ok != tc.wantOK || chatID != tc.wantChat || msgID != tc.wantMsgID {
				t.Fatalf("OriginChannelMessage() = (%q, %d, %v), want (%q, %d, %v)",
					chatID, msgID, ok, tc.wantChat, tc.wantMsgID, tc.wantOK)
			}
		})
	}
}
