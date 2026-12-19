package web

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"mediahub-go/internal/domain/community"
	"mediahub-go/internal/domain/plugins"
	"mediahub-go/internal/gateway/wecom"
	"mediahub-go/internal/platform/config"
)

func TestExtractWeCom115Links(t *testing.T) {
	text := "https://115.com/s/movie?password=xy12 https://115cdn.com/s/series#rT42，" +
		"https://anxia.com/s/third （提取码：qp34）\n" +
		"https://115.com/s/movie#xy12 https://115.com/s/fourth https://115.com/s/fifth 访问码：az47 " +
		"https://115.com.evil.example/s/nope https://user@115.com/s/nope " +
		"magnet:?xt=urn:btih:HASH&dn=sample magnet:?dn=variant&xt=urn:btih:hash " +
		"ed2k://|file|movie.mkv|100|0123456789abcdef0123456789abcdef|/"
	want := []wecom115Link{
		{url: "https://115.com/s/movie", key: "share:movie", passcode: "xy12"},
		{url: "https://115.com/s/series", key: "share:series", passcode: "rT42"},
		{url: "https://115.com/s/third", key: "share:third", passcode: "qp34"},
		{url: "https://115.com/s/fourth", key: "share:fourth"},
		{url: "https://115.com/s/fifth", key: "share:fifth", passcode: "az47"},
		{url: "magnet:?xt=urn:btih:HASH&dn=sample", key: "magnet:urn:btih:hash", offline: true},
		{url: "ed2k://|file|movie.mkv|100|0123456789abcdef0123456789abcdef|/", key: "ed2k:0123456789abcdef0123456789abcdef", offline: true},
	}
	if got := extractWeCom115Links(text); !reflect.DeepEqual(got, want) {
		t.Fatalf("extracted links:\n%+v\nwant:\n%+v", got, want)
	}
	got := extractWeCom115Links("https://115.com/s/example https://anxia.com/s/example密码：abc4")
	if len(got) != 1 || got[0].passcode != "abc4" {
		t.Fatalf("dedupe did not keep the available passcode: %+v", got)
	}
}

func TestWeComReplayClaim(t *testing.T) {
	h := newWeComCallback(Dependencies{})
	now := time.Now()
	var wg sync.WaitGroup
	claims := make(chan bool, 12)
	for i := 0; i < cap(claims); i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			claimed, busy := h.claim("corp/msg-id", now, true)
			if busy {
				t.Error("duplicate must not consume worker slots")
			}
			claims <- claimed
		}()
	}
	wg.Wait()
	close(claims)
	count := 0
	for claimed := range claims {
		if claimed {
			count++
		}
	}
	if count != 1 || len(h.slots) != 1 {
		t.Fatalf("claimed %d times, used %d slots", count, len(h.slots))
	}
	if claimed, _ := h.claim("corp/msg-id", now.Add(wecomReplayTTL), false); !claimed {
		t.Fatal("replay entry did not expire")
	}
}

func TestWeComLinkReplayExpiresAfterSuccess(t *testing.T) {
	h := newWeComCallback(Dependencies{})
	now := time.Now()
	const key = "share:example"
	if claimed, busy := h.claim(key, now, false); !claimed || busy {
		t.Fatal("initial link claim failed")
	}
	if claimed, busy := h.claim(key, now.Add(wecomReplayTTL), false); claimed || busy {
		t.Fatal("in-flight link was reclaimed")
	}
	completedAt := now.Add(wecomReplayTTL + time.Minute)
	h.finishLink(key, completedAt, true)
	if claimed, busy := h.claim(key, completedAt.Add(wecomReplayTTL-time.Millisecond), false); claimed || busy {
		t.Fatal("completed link was reclaimed within the full replay window")
	}
	if claimed, busy := h.claim(key, completedAt.Add(wecomReplayTTL), false); !claimed || busy {
		t.Fatal("completed link did not expire")
	}
}

type wecomRetryDrive struct {
	wecomTestDrive
	share   func(plugins.Cloud115TransferRequest) (map[string]any, error)
	offline func() (map[string]any, error)
}

func (d *wecomRetryDrive) TransferCloud115Link(_ context.Context, req plugins.Cloud115TransferRequest) (map[string]any, error) {
	return d.share(req)
}

func (d *wecomRetryDrive) TransferCloud115Offline(context.Context, plugins.Cloud115OfflineRequest) (map[string]any, error) {
	return d.offline()
}

func TestWeComLinkCanRetryAfterFailure(t *testing.T) {
	for _, tc := range []struct {
		name        string
		first       string
		retry       string
		firstResult string
		retryResult string
	}{
		{"same link after transfer error", "https://115.com/s/example#Ab12", "https://115.com/s/example#Ab12", "115 请求未获确认", "转存成功"},
		{"missing passcode corrected", "https://115.com/s/example", "https://115cdn.com/s/example 提取码：Ab12", "115 请求未获确认", "转存成功"},
		{"same link after offline rejection", "magnet:?xt=urn:btih:hash", "magnet:?xt=urn:btih:hash", "115 未确认结果", "已提交离线下载"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newWeComCallback(Dependencies{})
			calls := 0
			h.drive = &wecomRetryDrive{
				share: func(req plugins.Cloud115TransferRequest) (map[string]any, error) {
					calls++
					if calls == 1 {
						return nil, errors.New("simulated transfer error")
					}
					if req.Passcode != "Ab12" {
						t.Fatalf("retry did not forward the corrected code: %q", req.Passcode)
					}
					return map[string]any{"transferred": true, "result": &plugins.Cloud115TransferResult{Success: true}}, nil
				},
				offline: func() (map[string]any, error) {
					calls++
					return map[string]any{"submitted": true, "result": map[string]any{"ok": calls == 2}}, nil
				},
			}
			transfer := func(content string) string {
				t.Helper()
				links := extractWeCom115Links(content)
				if len(links) != 1 {
					t.Fatalf("expected one parsed link, got %d", len(links))
				}
				return h.transfer(context.Background(), "fixture-corp", links[0])
			}
			if got := transfer(tc.first); !strings.HasPrefix(got, tc.firstResult) {
				t.Fatalf("first result = %q", got)
			}
			if got := transfer(tc.retry); !strings.HasPrefix(got, tc.retryResult) {
				t.Fatalf("retry result = %q", got)
			}
			if got := transfer(tc.retry); !strings.HasPrefix(got, "跳过重复链接") || calls != 2 {
				t.Fatalf("duplicate result = %q, provider calls = %d", got, calls)
			}
		})
	}
}

type wecomTestDrive struct {
	entered chan plugins.Cloud115TransferRequest
	release chan struct{}
}

func (d *wecomTestDrive) Cloud115CallbackTarget(context.Context, bool) (string, string, error) {
	return "123", "测试目录", nil
}

func (d *wecomTestDrive) TransferCloud115Link(ctx context.Context, req plugins.Cloud115TransferRequest) (map[string]any, error) {
	d.entered <- req
	select {
	case <-d.release:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return map[string]any{"transferred": true, "result": &plugins.Cloud115TransferResult{Success: true}}, nil
}

func (d *wecomTestDrive) TransferCloud115Offline(context.Context, plugins.Cloud115OfflineRequest) (map[string]any, error) {
	return map[string]any{"submitted": true, "result": map[string]any{"ok": true}}, nil
}

func TestWeComCallbackURLVerificationEncodingAESKey(t *testing.T) {
	key := bytes.Repeat([]byte{0x14}, 32)
	encodedKey := base64.RawStdEncoding.EncodeToString(key)[:42] + "R"
	const token, corp, echo = "fixture-token", "fixture-receiver", "url-challenge"
	for _, tc := range []struct {
		name, aesKey string
		status       int
	}{
		{"WeCom generated key", encodedKey, http.StatusOK},
		{"invalid length", encodedKey[:42], http.StatusServiceUnavailable},
		{"invalid character", encodedKey[:42] + "-", http.StatusServiceUnavailable},
		{"newline", encodedKey[:21] + "\n" + encodedKey[22:], http.StatusServiceUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			defaults := &config.Config{
				WeComCallbackEnabled: true, WeComCallbackToken: token, WeComCallbackAESKey: tc.aesKey,
				WeComCorpID: corp, WeComSecret: "test-app-secret", WeComAgentID: "1",
			}
			communitySvc := community.NewService(community.WithWeComDefaults(defaults))
			rr := httptest.NewRecorder()
			NewMainHandler(Dependencies{Config: defaults, Community: communitySvc}).ServeHTTP(rr,
				signedWeComRequest(t, http.MethodGet, key, token, corp, echo))
			if rr.Code != tc.status || (tc.status == http.StatusOK && rr.Body.String() != echo) {
				t.Fatalf("challenge returned %d %q, want status %d", rr.Code, rr.Body.String(), tc.status)
			}
		})
	}
}

func TestWeComCallbackRouteAndAsyncTransfer(t *testing.T) {
	key := bytes.Repeat([]byte{0x13}, 32)
	encodedKey := base64.RawStdEncoding.EncodeToString(key)
	const token, corp, user = "callback-unit-test-token", "callback-unit-test-receiver", "test-user"
	replies := make(chan map[string]any, 8)
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/cgi-bin/gettoken":
			_, _ = fmt.Fprint(w, `{"errcode":0,"access_token":"synthetic-access-token"}`)
		case "/cgi-bin/message/send":
			var reply map[string]any
			if err := json.NewDecoder(r.Body).Decode(&reply); err != nil {
				t.Error(err)
			}
			replies <- reply
			_, _ = fmt.Fprint(w, `{"errcode":0}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer app.Close()
	defaults := &config.Config{
		WeComCallbackEnabled: true, WeComCallbackToken: token, WeComCallbackAESKey: encodedKey,
		WeComCorpID: corp, WeComSecret: "test-app-secret", WeComAgentID: "1", WeComProxyURL: app.URL,
		WeComAdminUsers: user,
	}
	communitySvc := community.NewService(community.WithWeComDefaults(defaults))
	policy := NewTakeoverPolicy(nil)
	if !policy.ShouldHandleInGo(wecom.CallbackPath) {
		t.Fatal("strangler fallback would swallow the public callback")
	}
	deps := Dependencies{Config: defaults, Community: communitySvc}
	plain := "url-challenge"
	echo := signedWeComRequest(t, http.MethodGet, key, token, corp, plain)
	rec := httptest.NewRecorder()
	NewMainHandler(deps).ServeHTTP(rec, echo)
	if rec.Code != http.StatusOK || rec.Body.String() != plain {
		t.Fatalf("challenge without session/CSRF: %d %q", rec.Code, rec.Body.String())
	}
	if !IsPortalAllowed(http.MethodGet, wecom.CallbackPath) || !IsPortalAllowed(http.MethodPost, wecom.CallbackPath) {
		t.Fatal("portal allowlist must permit the public WeCom callback")
	}
	portalRec := httptest.NewRecorder()
	NewPortalHandler(deps).ServeHTTP(portalRec, echo)
	if portalRec.Code != http.StatusOK || portalRec.Body.String() != plain {
		t.Fatalf("portal callback challenge: %d %q", portalRec.Code, portalRec.Body.String())
	}

	handler := newWeComCallback(deps)
	drive := &wecomTestDrive{entered: make(chan plugins.Cloud115TransferRequest, 8), release: make(chan struct{})}
	handler.drive = drive
	release := sync.OnceFunc(func() { close(drive.release) })
	defer release()
	deliver := func(id, sender string) {
		t.Helper()
		message := fmt.Sprintf(`<xml><MsgType>text</MsgType><FromUserName>%s</FromUserName><AgentID>1</AgentID><MsgId>%s</MsgId><Content>https://115.com/s/example 密码: ab12</Content></xml>`, sender, id)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, signedWeComRequest(t, http.MethodPost, key, token, corp, message))
		if rec.Code != http.StatusOK || rec.Body.Len() != 0 {
			t.Fatalf("ack: %d %q", rec.Code, rec.Body.String())
		}
	}
	deliver("101", user)
	select {
	case transfer := <-drive.entered:
		if transfer.TargetCID != "123" || transfer.Passcode != "ab12" || transfer.ShareURL != "https://115.com/s/example" {
			t.Fatalf("transfer request: %+v", transfer)
		}
	case <-time.After(time.Second):
		t.Fatal("background transfer did not start")
	}
	deliver("101", user) // Same MsgId while the first transfer is still in flight.
	release()
	expectReply := func(user, want string) {
		t.Helper()
		select {
		case got := <-replies:
			if got["touser"] != user || !strings.Contains(fmt.Sprint(got["text"]), want) {
				t.Fatalf("reply: %+v, want %q to %q", got, want, user)
			}
		case <-time.After(time.Second):
			t.Fatal("no app reply")
		}
	}
	expectReply(user, "转存成功 · 测试目录")
	deliver("102", user)
	expectReply(user, "跳过重复链接")
	deliver("103", "non-admin")
	expectReply("non-admin", "未获授权")
	select {
	case extra := <-drive.entered:
		t.Fatalf("unexpected duplicate or unauthorized transfer: %+v", extra)
	default:
	}
}

func signedWeComRequest(t *testing.T, method string, key []byte, token, corp, message string) *http.Request {
	t.Helper()
	block, err := aes.NewCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	payload := append(make([]byte, 16), binary.BigEndian.AppendUint32(nil, uint32(len(message)))...)
	payload = append(payload, (message + corp)...)
	pad := 32 - len(payload)%32
	payload = append(payload, bytes.Repeat([]byte{byte(pad)}, pad)...)
	cipher.NewCBCEncrypter(block, key[:aes.BlockSize]).CryptBlocks(payload, payload)
	encrypted := base64.StdEncoding.EncodeToString(payload)
	timestamp := strconv.FormatInt(time.Now().Unix(), 10)
	const nonce = "test-nonce"
	parts := []string{token, timestamp, nonce, encrypted}
	sort.Strings(parts)
	signature := sha1.Sum([]byte(strings.Join(parts, "")))
	query := url.Values{"msg_signature": {hex.EncodeToString(signature[:])}, "timestamp": {timestamp}, "nonce": {nonce}}
	var body string
	if method == http.MethodGet {
		query.Set("echostr", encrypted)
	} else {
		body = "<xml><Encrypt>" + encrypted + "</Encrypt></xml>"
	}
	return httptest.NewRequest(method, wecom.CallbackPath+"?"+query.Encode(), strings.NewReader(body))
}
