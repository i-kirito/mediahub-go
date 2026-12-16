package telegram

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestTelegramSendMessagePhotoAndDelete(t *testing.T) {
	const token = "123456789:AAH_super_secret_bot_token_XYZ"

	var lastMethod string
	var lastContentType string
	var lastJSON map[string]any
	var lastMultipartFile []byte

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		expectedPrefix := "/bot" + token + "/"
		if !strings.HasPrefix(r.URL.Path, expectedPrefix) {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		lastMethod = strings.TrimPrefix(r.URL.Path, expectedPrefix)
		lastContentType = r.Header.Get("Content-Type")

		if strings.HasPrefix(lastContentType, "multipart/form-data") {
			if err := r.ParseMultipartForm(1 << 20); err != nil {
				t.Errorf("ParseMultipartForm: %v", err)
			}
			f, _, err := r.FormFile("photo")
			if err == nil {
				lastMultipartFile, _ = io.ReadAll(f)
				_ = f.Close()
			}
			lastJSON = map[string]any{
				"chat_id": r.FormValue("chat_id"),
				"caption": r.FormValue("caption"),
			}
		} else {
			lastJSON = make(map[string]any)
			_ = json.NewDecoder(r.Body).Decode(&lastJSON)
		}

		w.Header().Set("Content-Type", "application/json")
		switch lastMethod {
		case "sendMessage":
			_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":101}}`))
		case "sendPhoto":
			_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":202}}`))
		case "deleteMessage":
			_, _ = w.Write([]byte(`{"ok":true,"result":true}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	client, err := NewClientWithConfig(Config{
		BotToken:   token,
		ChatID:     "-1001234567890",
		BaseURL:    srv.URL,
		HTTPClient: srv.Client(),
	})
	if err != nil {
		t.Fatalf("NewClientWithConfig: %v", err)
	}
	if !client.Configured() {
		t.Fatalf("expected Configured()=true")
	}

	// 1. SendMessage
	res, err := client.SendMessage(context.Background(), SendMessageRequest{
		Text:      "<b>New Movie</b>",
		ParseMode: "HTML",
	})
	if err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	if res.MessageID != 101 || lastMethod != "sendMessage" || lastJSON["chat_id"] != "-1001234567890" {
		t.Fatalf("unexpected sendMessage result=%+v method=%q body=%v", res, lastMethod, lastJSON)
	}

	// 2. SendPhoto by URL
	res, err = client.SendPhoto(context.Background(), SendPhotoRequest{
		Photo:   "https://image.tmdb.org/poster.jpg",
		Caption: "Poster Caption",
	})
	if err != nil {
		t.Fatalf("SendPhoto URL: %v", err)
	}
	if res.MessageID != 202 || lastMethod != "sendPhoto" || lastJSON["photo"] != "https://image.tmdb.org/poster.jpg" {
		t.Fatalf("unexpected sendPhoto URL result=%+v body=%v", res, lastJSON)
	}

	// 3. SendPhoto by bytes (multipart)
	res, err = client.SendPhoto(context.Background(), SendPhotoRequest{
		PhotoBytes: []byte("fake-jpeg-bytes"),
		Filename:   "cover.jpg",
		Caption:    "Binary Upload",
	})
	if err != nil {
		t.Fatalf("SendPhoto multipart: %v", err)
	}
	if res.MessageID != 202 || string(lastMultipartFile) != "fake-jpeg-bytes" || lastJSON["caption"] != "Binary Upload" {
		t.Fatalf("unexpected sendPhoto multipart result=%+v file=%q", res, string(lastMultipartFile))
	}

	// 4. DeleteMessage
	if err := client.DeleteMessage(context.Background(), "", 101); err != nil {
		t.Fatalf("DeleteMessage: %v", err)
	}
	if lastMethod != "deleteMessage" || lastJSON["message_id"] != float64(101) {
		t.Fatalf("unexpected deleteMessage method=%q body=%v", lastMethod, lastJSON)
	}
}

func TestTelegramErrorRedactsBotTokenCompletely(t *testing.T) {
	const token = "987654321:ZZZ_NEVER_LEAK_THIS_TOKEN_12345"

	// 1. Network error (Go net/http includes full request URL with /bot<token>/ in error string!)
	closedSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	closedURL := closedSrv.URL
	closedSrv.Close()

	client, err := NewClientWithConfig(Config{
		BotToken: token,
		ChatID:   "42",
		BaseURL:  closedURL,
		Timeout:  2 * time.Second,
	})
	if err != nil {
		t.Fatalf("NewClientWithConfig: %v", err)
	}

	_, err = client.SendMessage(context.Background(), SendMessageRequest{Text: "hello"})
	if err == nil {
		t.Fatalf("expected network error against closed server")
	}
	if strings.Contains(err.Error(), token) || strings.Contains(err.Error(), "bot987654321") {
		t.Fatalf("network error MUST NOT leak bot token: %s", err.Error())
	}

	// 2. API error response echoing token
	errSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"ok":false,"error_code":401,"description":"Unauthorized for bot` + token + `"}`))
	}))
	defer errSrv.Close()

	client2, err := NewClientWithConfig(Config{
		BotToken:   token,
		ChatID:     "42",
		BaseURL:    errSrv.URL,
		HTTPClient: errSrv.Client(),
	})
	if err != nil {
		t.Fatalf("NewClientWithConfig: %v", err)
	}
	_, err = client2.SendMessage(context.Background(), SendMessageRequest{Text: "hello"})
	if err == nil {
		t.Fatalf("expected 401 API error")
	}
	if strings.Contains(err.Error(), token) || strings.Contains(err.Error(), "bot987654321") {
		t.Fatalf("API error MUST NOT leak bot token: %s", err.Error())
	}
}

func TestTelegramProxyValidationAndHTTPProxyRouting(t *testing.T) {
	// Invalid proxy scheme rejected.
	if _, err := NewClientWithConfig(Config{
		BotToken: "11111:ABCDEF12345678",
		ProxyURL: "ftp://127.0.0.1:21",
	}); err == nil {
		t.Fatalf("expected unsupported proxy scheme to fail")
	}

	// SOCKS5 proxy configuration accepted without error.
	if _, err := NewClientWithConfig(Config{
		BotToken: "11111:ABCDEF12345678",
		ProxyURL: "socks5://user:pass@127.0.0.1:1080",
	}); err != nil {
		t.Fatalf("expected socks5 proxy config to succeed, got: %v", err)
	}

	// HTTP proxy actually receives the forwarded Telegram request.
	proxyHit := false
	proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxyHit = true
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":77}}`))
	}))
	defer proxySrv.Close()

	client, err := NewClientWithConfig(Config{
		BotToken: "11111:ABCDEF12345678",
		ChatID:   "999",
		BaseURL:  "http://telegram.invalid",
		ProxyURL: proxySrv.URL,
		Timeout:  3 * time.Second,
	})
	if err != nil {
		t.Fatalf("NewClientWithConfig with HTTP proxy: %v", err)
	}
	res, err := client.SendMessage(context.Background(), SendMessageRequest{Text: "via proxy"})
	if err != nil {
		t.Fatalf("SendMessage via HTTP proxy: %v", err)
	}
	if !proxyHit || res.MessageID != 77 {
		t.Fatalf("expected request routed through proxy, hit=%v res=%+v", proxyHit, res)
	}
}
