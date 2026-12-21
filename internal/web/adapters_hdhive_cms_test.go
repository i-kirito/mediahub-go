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
	resp map[string]any
	err  error
}

func (s stubCMSUnlockClient) Configured() bool { return true }
func (s stubCMSUnlockClient) HDHiveProxy(context.Context, string, map[string]any) (map[string]any, error) {
	return s.resp, s.err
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
		{"outer success true with nested data.success false", http.StatusOK, `{"success":true,"data":{"success":false,"code":"INSUFFICIENT_POINTS","message":"积分不足"}}`},
		{"outer success true with nested data.code 402", http.StatusOK, `{"success":true,"data":{"code":402,"msg":"余额不足"}}`},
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

	// Defensive check when a CMS client returns outer success=true with nested data failure.
	t.Run("defensive nested data failure on outer success true", func(t *testing.T) {
		adapter402 := NewCMSHDHiveAdapter(stubCMSUnlockClient{
			resp: map[string]any{"success": true, "data": map[string]any{"code": 402, "msg": "积分不足"}},
		}, nil)
		if _, err := adapter402.Unlock(context.Background(), plugins.HDHiveUnlockRequest{Slug: "paid-slug"}); !errors.Is(err, resources.ErrHDHiveInsufficientPoints) {
			t.Fatalf("nested data.code=402 got err=%v", err)
		}
		adapterFail := NewCMSHDHiveAdapter(stubCMSUnlockClient{
			resp: map[string]any{"success": true, "data": map[string]any{"success": false, "message": "failed"}},
		}, nil)
		if _, err := adapterFail.Unlock(context.Background(), plugins.HDHiveUnlockRequest{Slug: "paid-slug"}); err == nil || errors.Is(err, resources.ErrHDHiveInsufficientPoints) {
			t.Fatalf("nested data.success=false got err=%v", err)
		}
	})

	// P1-D: HTTP 502 JSON containing "title":"积分不足" (or truncated JSON) must NOT be classified as insufficient points.
	for _, tc := range []struct {
		name string
		body string
	}{
		{"http 502 json title insufficient points", `{"title":"积分不足","error":"bad gateway"}`},
		{"http 502 truncated json title insufficient points", `{"title":"积分不足","note":"truncated`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusBadGateway)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()

			adapter := NewCMSHDHiveAdapter(cms.NewClient(srv.URL, "cms-test-token"), nil)
			_, err := adapter.Unlock(context.Background(), plugins.HDHiveUnlockRequest{Slug: "paid-slug"})
			if err == nil || errors.Is(err, resources.ErrHDHiveInsufficientPoints) || resources.IsInsufficientPointsError(err) {
				t.Fatalf("HTTP 502 with title field misclassified as insufficient points: %v", err)
			}

			// Also verify raw *cms.APIError directly against adapter and resources.IsInsufficientPointsError.
			rawErr := &cms.APIError{
				StatusCode: http.StatusBadGateway,
				Method:     http.MethodPost,
				Path:       "/api/hdhive/proxy",
				Message:    tc.body,
			}
			if resources.IsInsufficientPointsError(rawErr) {
				t.Fatalf("resources.IsInsufficientPointsError misclassified raw 502 JSON: %v", rawErr)
			}
			rawAdapter := NewCMSHDHiveAdapter(stubCMSUnlockClient{err: rawErr}, nil)
			if _, err := rawAdapter.Unlock(context.Background(), plugins.HDHiveUnlockRequest{Slug: "paid-slug"}); err == nil || errors.Is(err, resources.ErrHDHiveInsufficientPoints) {
				t.Fatalf("raw 502 APIError with title field misclassified: %v", err)
			}
		})
	}
}
