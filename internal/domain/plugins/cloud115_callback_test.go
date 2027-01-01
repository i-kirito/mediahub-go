package plugins

import (
	"context"
	"errors"
	"testing"

	"mediahub-go/internal/domain/resources"
	"mediahub-go/internal/gateway/emby"
)

func TestCloud115CallbackTarget(t *testing.T) {
	ctx := context.Background()
	svc := NewService()
	save := func(values map[string]any) {
		t.Helper()
		if _, err := svc.SavePluginConfig(ctx, "cloud115", values, "test"); err != nil {
			t.Fatal(err)
		}
	}
	save(map[string]any{"folders": "电影:123", "offline_folders": "下载:456"})
	if cid, name, err := svc.Cloud115CallbackTarget(ctx, false); cid != "123" || name != "电影" || err != nil {
		t.Fatalf("single share folder = %q, %q, %v", cid, name, err)
	}
	if _, _, err := svc.Cloud115CallbackTarget(ctx, true); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("auto_offline off = %v", err)
	}
	save(map[string]any{"auto_offline": true, "folders": "电影:123,剧集:234"})
	if cid, name, err := svc.Cloud115CallbackTarget(ctx, true); cid != "456" || name != "下载" || err != nil {
		t.Fatalf("single offline folder = %q, %q, %v", cid, name, err)
	}
	if _, _, err := svc.Cloud115CallbackTarget(ctx, false); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("ambiguous default = %v", err)
	}
	save(map[string]any{"target_cid": "234"})
	if cid, name, err := svc.Cloud115CallbackTarget(ctx, false); cid != "234" || name != "剧集" || err != nil {
		t.Fatalf("explicit default = %q, %q, %v", cid, name, err)
	}
}

func TestIsDefinitePreSubmitTransferErrorFBZ(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{"fbz 422", &emby.FBZResourceSourceError{StatusCode: 422, Message: "请先选择命中缺集的文件"}, true},
		{"fbz 400", &emby.FBZResourceSourceError{StatusCode: 400, Message: "bad request"}, true},
		{"fbz 404", &emby.FBZResourceSourceError{StatusCode: 404, Message: "not found"}, true},
		{"fbz 405", &emby.FBZResourceSourceError{StatusCode: 405, Message: "method not allowed"}, true},
		{"fbz 501", &emby.FBZResourceSourceError{StatusCode: 501, Message: "not implemented"}, true},
		{"wrapped fbz 422", errors.Join(errors.New("wrap"), &emby.FBZResourceSourceError{StatusCode: 422, Message: "bad"}), true},
		{"fbz insufficient points", &emby.FBZResourceSourceError{StatusCode: 402, InsufficientPoints: true, Message: "积分不足"}, true},
		{"resources insufficient points", resources.ErrHDHiveInsufficientPoints, true},
		{"transfer not started", resources.ErrTransferNotStarted, true},
		{"points exceeded", resources.PointsExceeded, true},
		{"invalid argument", ErrInvalidArgument, true},
		{"dependency not configured", ErrDependencyNotConfigured, true},
		{"plugin disabled", ErrPluginDisabled, true},
		{"share missing target episodes", ErrShareMissingTargetEpisodes, true},
		{"fbz 408", &emby.FBZResourceSourceError{StatusCode: 408, Message: "timeout"}, false},
		{"fbz 409", &emby.FBZResourceSourceError{StatusCode: 409, Message: "conflict"}, false},
		{"fbz 429", &emby.FBZResourceSourceError{StatusCode: 429, Message: "rate limit"}, false},
		{"fbz 500", &emby.FBZResourceSourceError{StatusCode: 500, Message: "internal"}, false},
		{"fbz 502", &emby.FBZResourceSourceError{StatusCode: 502, Message: "bad gateway"}, false},
		{"fbz 503", &emby.FBZResourceSourceError{StatusCode: 503, Message: "unavailable"}, false},
		{"fbz 504", &emby.FBZResourceSourceError{StatusCode: 504, Message: "gateway timeout"}, false},
		{"deadline exceeded", context.DeadlineExceeded, false},
		{"canceled", context.Canceled, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := IsDefinitePreSubmitTransferError(tc.err); got != tc.want {
				t.Fatalf("IsDefinitePreSubmitTransferError(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}
