package logx

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"
)

func TestRedactProxyAndReceiveCode(t *testing.T) {
	in := `socks5h://proxy:secret-proxy@127.0.0.1:1080 socks5://proxy:second-secret@host receive_code=secret-one&receive-code=secret-two {"receive_code":"secret-three"}`
	got := RedactInlineSecrets(in)
	if strings.Contains(got, "secret") || !strings.Contains(got, "socks5h://proxy:"+RedactedValue+"@127.0.0.1:1080") ||
		strings.Count(got, RedactedValue) != 5 {
		t.Fatalf("proxy or passcode was not redacted: %q", got)
	}
	for _, key := range []string{"receive_code", "receive-code", "ReceiveCode"} {
		if !IsSensitiveKey(key) {
			t.Fatalf("structured field not considered sensitive: %q", key)
		}
	}
}

func TestUpstreamExcerptRedactsLowercaseAccountLabels(t *testing.T) {
	got := UpstreamExcerpt("今日额度不足，id=1234 telegram id:5678", 100)
	want := "今日额度不足，" + RedactedValue + " " + RedactedValue
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestLoggerRedactsSensitiveAttributes(t *testing.T) {
	var buf bytes.Buffer
	logger := New(Options{
		Level:  "debug",
		Format: "json",
		Writer: &buf,
	})

	logger.Info("config loaded",
		"emby_host", "http://192.168.31.213:8096",
		"emby_api_key", "super-secret-api-key",
		"tg_bot_token", "12345:secret-token",
		"local_admin_password", "my-password",
		"cloud115_cookie", "UID=123;CID=secret",
		slog.Group("nested",
			slog.String("wecom_secret", "wecom-hidden"),
			slog.String("safe_field", "visible"),
		),
	)

	out := buf.String()
	for _, leaked := range []string{"super-secret-api-key", "12345:secret-token", "my-password", "UID=123;CID=secret", "wecom-hidden"} {
		if strings.Contains(out, leaked) {
			t.Fatalf("expected secret %q to be redacted, got log: %s", leaked, out)
		}
	}
	if !strings.Contains(out, "http://192.168.31.213:8096") {
		t.Fatalf("expected non-secret host to remain visible, got: %s", out)
	}
	if !strings.Contains(out, `"safe_field":"visible"`) {
		t.Fatalf("expected nested safe field to remain visible, got: %s", out)
	}
	if !strings.Contains(out, RedactedValue) {
		t.Fatalf("expected %s marker in log output: %s", RedactedValue, out)
	}
}

func TestErrorRateLimiterSuppressesFloodAndReportsCount(t *testing.T) {
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	var buf bytes.Buffer
	logger := New(Options{
		Level:            "info",
		Format:           "json",
		Writer:           &buf,
		RateLimitBurst:   2,
		RateLimitWindow:  30 * time.Second,
		RateLimitMaxKeys: 8,
		NowFunc:          func() time.Time { return now },
	})

	ctx := context.Background()
	emitted := 0
	for i := 0; i < 6; i++ {
		if logger.ErrorRateLimited(ctx, "emby:playbackinfo:500", "emby playbackinfo failed", "status", 500) {
			emitted++
		}
	}
	if emitted != 2 {
		t.Fatalf("expected burst of 2 emitted logs, got %d", emitted)
	}

	// Independent key should still emit immediately.
	if !logger.ErrorRateLimited(ctx, "cms:sync:timeout", "cms timeout") {
		t.Fatal("expected distinct error key to be allowed")
	}

	// Advance past window; next emission should include suppressed_count=4.
	now = now.Add(31 * time.Second)
	if !logger.ErrorRateLimited(ctx, "emby:playbackinfo:500", "emby playbackinfo failed", "status", 500) {
		t.Fatal("expected emission after window reset")
	}

	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) != 4 {
		t.Fatalf("expected 4 log lines total, got %d: %s", len(lines), buf.String())
	}

	var last map[string]any
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &last); err != nil {
		t.Fatalf("unmarshal last log line: %v", err)
	}
	if got, ok := last["suppressed_count"].(float64); !ok || int64(got) != 4 {
		t.Fatalf("expected suppressed_count=4, got %#v", last["suppressed_count"])
	}
}

func TestErrorRateLimiterBoundedKeys(t *testing.T) {
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	lim := NewErrorRateLimiter(1, time.Minute, 3, func() time.Time {
		now = now.Add(time.Second)
		return now
	})

	for i := 0; i < 10; i++ {
		lim.Allow(fmt.Sprintf("key-%d", i))
	}
	if lim.KeyCount() != 3 {
		t.Fatalf("expected bounded key count 3, got %d", lim.KeyCount())
	}
}

func TestLoggerRecursiveAnyAndInlineSecretRedaction(t *testing.T) {
	var buf bytes.Buffer
	logger := New(Options{
		Level:  "debug",
		Format: "json",
		Writer: &buf,
	})

	nested := map[string]any{
		"safe":             "visible-value",
		"api_key":          "nested-raw-key",
		"weather_amap_key": "amap-secret-key",
		"wecom_aeskey":     "wecom-aes-secret",
		"items": []any{
			map[string]any{
				"token": "item-secret-token",
				"note":  "call failed with Bearer eyJhbGciOiJIUzI1NiJ9.payload.sig and sk-proj1234567890abcdef",
			},
			"url=https://admin:topsecret@emby.local/?api_key=abc999&token=xyz888&password=p@ss123",
		},
	}

	logger.Error("upstream failed with sk-live1234567890xyz",
		"payload", slog.AnyValue(nested),
		"err", errors.New("GET /sync?token=tok-secret-1&api_key=key-secret-2 failed: Authorization: Bearer secret-jwt-token password=hunter2"),
		"detail", "failed auth password=plainpass123 token=tok999",
	)

	out := buf.String()
	leaked := []string{
		"nested-raw-key",
		"amap-secret-key",
		"wecom-aes-secret",
		"item-secret-token",
		"eyJhbGciOiJIUzI1NiJ9.payload.sig",
		"sk-proj1234567890abcdef",
		"sk-live1234567890xyz",
		"topsecret",
		"abc999",
		"xyz888",
		"p@ss123",
		"tok-secret-1",
		"key-secret-2",
		"secret-jwt-token",
		"hunter2",
		"plainpass123",
		"tok999",
	}
	for _, s := range leaked {
		if strings.Contains(out, s) {
			t.Fatalf("expected secret %q to be redacted, got: %s", s, out)
		}
	}
	if !strings.Contains(out, "visible-value") {
		t.Fatalf("expected non-secret nested field to remain visible, got: %s", out)
	}
}

func TestRedactInlineSecretsHandlesMultiSegmentCookiesAndJSONCredentials(t *testing.T) {
	input := strings.Join([]string{
		"Cookie: a=secret1; b=secret2; c=secret3",
		`Cookie: a="one"; b=two`,
		"Set-Cookie: UID=u111; CID=c222; SEID=s333; HttpOnly",
		`{"token":"json-tok-1","cookie":"k1=v1; k2=v2","password":"json-pw-1","secret":"json-sec-1","api_key":"json-key-1","authorization":"Bearer json-jwt-1","session":"json-sess-1","access_code":"json-ac-1","safe":"keep-me"}`,
		`{"wrapped":"{\"token\":\"nested-tok-2\",\"cookie\":\"n1=nv1; n2=nv2\"}"}`,
		`{"token":"secret_truncated`,
		`{"cookie":"trunc1=v1; trunc2=v2`,
	}, "\n")

	got := RedactInlineSecrets(input)
	for _, secret := range []string{
		"a=secret1", "b=secret2", "c=secret3",
		`"one"`, "b=two",
		"UID=u111", "CID=c222", "SEID=s333",
		"json-tok-1", "k1=v1", "k2=v2", "json-pw-1", "json-sec-1", "json-key-1", "json-jwt-1", "json-sess-1", "json-ac-1",
		"nested-tok-2", "n1=nv1", "n2=nv2",
		"secret_truncated", "trunc1=v1", "trunc2=v2",
	} {
		if strings.Contains(got, secret) {
			t.Fatalf("expected secret %q to be redacted, got:\n%s", secret, got)
		}
	}
	if !strings.Contains(got, `"safe":"keep-me"`) {
		t.Fatalf("expected safe field to remain visible, got:\n%s", got)
	}

	// Edge cases: JSON credential truncated at a lone trailing backslash before EOF,
	// and unclosed JSON credential followed by CRLF (\r\n).
	for _, tc := range []struct {
		name   string
		input  string
		secret string
		keep   string
	}{
		{"truncated trailing lone backslash at EOF", `{"token":"abc123\`, "abc123", ""},
		{"truncated escaped json trailing backslash at EOF", `{\"token\":\"esc456\`, "esc456", ""},
		{"unclosed json credential before CRLF", "{\"token\":\"crlf789\r\nsafe-line", "crlf789", "safe-line"},
		{"unclosed json credential with trailing backslash before CRLF", "{\"token\":\"crlfbs999\\\r\nsafe-line2", "crlfbs999", "safe-line2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := RedactInlineSecrets(tc.input)
			if strings.Contains(res, tc.secret) {
				t.Fatalf("expected secret %q to be redacted, got %q", tc.secret, res)
			}
			if tc.keep != "" && !strings.Contains(res, tc.keep) {
				t.Fatalf("expected %q to remain visible, got %q", tc.keep, res)
			}
		})
	}
}
