package plugins

import (
	"context"
	"errors"
	"testing"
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
