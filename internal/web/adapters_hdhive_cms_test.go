package web

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"mediahub-go/internal/domain/plugins"
	"mediahub-go/internal/domain/resources"
	"mediahub-go/internal/gateway/cms"
)

type stubCMSUnlockClient struct {
	cms.Client
	err error
}

func (s stubCMSUnlockClient) Configured() bool { return true }
func (s stubCMSUnlockClient) HDHiveProxy(context.Context, string, map[string]any) (map[string]any, error) {
	return nil, s.err
}

func TestCMSHDHiveAdapterUnlockDetectsInsufficientPoints(t *testing.T) {
	padding := strings.Repeat("p", 320)
	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{"http 200 msg", http.StatusOK, `{"success":false,"msg":"积分不足"}`},
		{"http 200 error", http.StatusOK, `{"success":false,"error":"INSUFFICIENT_POINTS"}`},
		{"http 200 detail", http.StatusOK, `{"success":false,"detail":"余额不足"}`},
		{"http 200 nested data", http.StatusOK, `{"success":false,"data":{"code":"INSUFFICIENT_POINTS"}}`},
		{"http 200 numeric code 402", http.StatusOK, `{"success":false,"code":402,"msg":"payment required"}`},
		{"http 402 status", http.StatusPaymentRequired, `{}`},
		{"http 502 long body >256 bytes", http.StatusBadGateway, `{"trace":"` + padding + `","message":"INSUFFICIENT_POINTS: 积分不足"}`},
		{"http 502 long body numeric 402 >256 bytes", http.StatusBadGateway, `{"trace":"` + padding + `","data":{"code":402}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()

			adapter := NewCMSHDHiveAdapter(cms.NewClient(srv.URL, "cms-test-token"), nil)
			_, err := adapter.Unlock(context.Background(), plugins.HDHiveUnlockRequest{Slug: "paid-slug"})
			if !errors.Is(err, resources.ErrHDHiveInsufficientPoints) || resources.Reason(err) != resources.InsufficientPoints {
				t.Fatalf("got err=%v (reason=%s) want ErrHDHiveInsufficientPoints", err, resources.Reason(err))
			}
		})
	}

	// Also verify raw *cms.APIError whose Error() is truncated at 256 bytes is still inspected via Message.
	t.Run("raw truncated APIError message", func(t *testing.T) {
		rawErr := &cms.APIError{
			StatusCode: http.StatusBadGateway,
			Method:     http.MethodPost,
			Path:       "/api/hdhive/proxy",
			Message:    padding + ` {"code":"INSUFFICIENT_POINTS","msg":"积分不足"}`,
		}
		if strings.Contains(rawErr.Error(), "INSUFFICIENT_POINTS") {
			t.Fatalf("fixture sanity check failed: expected Error() to truncate keyword: %q", rawErr.Error())
		}
		adapter := NewCMSHDHiveAdapter(stubCMSUnlockClient{err: rawErr}, nil)
		_, err := adapter.Unlock(context.Background(), plugins.HDHiveUnlockRequest{Slug: "paid-slug"})
		if !errors.Is(err, resources.ErrHDHiveInsufficientPoints) || resources.Reason(err) != resources.InsufficientPoints {
			t.Fatalf("got err=%v want ErrHDHiveInsufficientPoints", err)
		}
	})
}
