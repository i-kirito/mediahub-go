package plugins

import (
	"context"
	"testing"

	"mediahub-go/internal/domain/resources"
)

type stubPanHDHive struct {
	items      []HDHiveSearchItem
	unlockURL  string
}

func (s *stubPanHDHive) Configured() bool { return true }
func (s *stubPanHDHive) Search(_ context.Context, _ HDHiveSearchRequest) ([]HDHiveSearchItem, error) {
	return s.items, nil
}
func (s *stubPanHDHive) Checkin(_ context.Context, _, _ string) (*HDHiveCheckinOutcome, error) {
	return &HDHiveCheckinOutcome{Success: true}, nil
}
func (s *stubPanHDHive) Unlock(_ context.Context, _ HDHiveUnlockRequest) (*HDHiveUnlockOutcome, error) {
	return &HDHiveUnlockOutcome{Success: true, ShareURL: s.unlockURL}, nil
}

func TestHDHivePanNormalizationAndSearchFilter(t *testing.T) {
	cases := []struct {
		name          string
		raw           map[string]any
		wantPan       string
		want115       bool
		wantSupported bool
	}{
		{"website_115", map[string]any{"website": "115"}, "115", true, true},
		{"website_115_int", map[string]any{"website": 115}, "115", true, true},
		{"website_115_cn", map[string]any{"website": "115网盘"}, "115", true, true},
		{"website_nested_115", map[string]any{"website": map[string]any{"name": "115"}}, "115", true, true},
		{"website_quark", map[string]any{"website": "quark"}, "quark", false, true},
		{"website_nested_quark", map[string]any{"website": map[string]any{"slug": "quark"}}, "quark", false, true},
		{"website_quark_cn", map[string]any{"website": "夸克网盘"}, "quark", false, true},
		{"pan_type_baidu", map[string]any{"pan_type": "baidu"}, "baidu", false, false},
		{"drive_type_aliyun", map[string]any{"drive_type": "aliyun"}, "aliyun", false, false},
		{"cloud_type_pikpak", map[string]any{"cloud_type": "pikpak"}, "pikpak", false, false},
		{"url_quark", map[string]any{"url": "https://pan.quark.cn/s/6130624d1c2d"}, "quark", false, true},
		{"url_115cdn", map[string]any{"url": "https://115cdn.com/s/swlb8mw36cn"}, "115", true, true},
		{"url_anxia", map[string]any{"full_url": "https://anxia.com/s/abc123"}, "115", true, true},
		{"empty_stub", map[string]any{"slug": "abc"}, "", true, true},
	}
	for _, tc := range cases {
		if got := NormalizeHDHivePanType(tc.raw); got != tc.wantPan {
			t.Fatalf("%s pan: got %q want %q", tc.name, got, tc.wantPan)
		}
		if got := IsHDHive115Resource(tc.raw); got != tc.want115 {
			t.Fatalf("%s is115: got %v want %v", tc.name, got, tc.want115)
		}
		if got := IsHDHiveSupportedPanResource(tc.raw); got != tc.wantSupported {
			t.Fatalf("%s supported: got %v want %v", tc.name, got, tc.wantSupported)
		}
	}

	stub := &stubPanHDHive{
		items: []HDHiveSearchItem{
			{
				Slug:      "quark-slug",
				Title:     "头脑特工队2 (2024)",
				MediaType: "movie",
				TMDBID:    "1022789",
				Raw: map[string]any{
					"slug":            "quark-slug",
					"title":           "头脑特工队2 (2024)",
					"website":         "quark",
					"validate_status": "valid",
				},
			},
			{
				Slug:      "baidu-slug",
				Title:     "头脑特工队2 (2024)",
				MediaType: "movie",
				TMDBID:    "1022789",
				Raw: map[string]any{
					"slug":            "baidu-slug",
					"title":           "头脑特工队2 (2024)",
					"website":         "baidu",
					"validate_status": "valid",
				},
			},
			{
				Slug:      "115-slug",
				Title:     "头脑特工队2 (2024)",
				MediaType: "movie",
				TMDBID:    "1022789",
				Raw: map[string]any{
					"slug":            "115-slug",
					"title":           "头脑特工队2 (2024)",
					"website":         "115",
					"validate_status": "valid",
				},
			},
		},
	}
	svc := NewService(WithHDHiveClient(stub))
	ctx := context.Background()
	if _, err := svc.EnablePlugin(ctx, "hdhive"); err != nil {
		t.Fatalf("EnablePlugin: %v", err)
	}

	// Manual search keeps both 115 and Quark (with normalized pan_type) and drops Baidu.
	rows, err := svc.SearchHDHiveResources(ctx, resources.Query{
		TMDBID:    1022789,
		MediaType: "movie",
		Title:     "头脑特工队2",
	})
	if err != nil {
		t.Fatalf("SearchHDHiveResources manual: %v", err)
	}
	if len(rows) != 2 || rows[0]["slug"] != "quark-slug" || rows[0]["pan_type"] != "quark" ||
		rows[1]["slug"] != "115-slug" || rows[1]["pan_type"] != "115" {
		t.Fatalf("expected quark + 115 in manual search, got %+v", rows)
	}
}

func TestTransferHDHiveManualRoutesQuarkToQuark115Plugin(t *testing.T) {
	ctx := context.Background()
	hd := &stubPanHDHive{unlockURL: "https://pan.quark.cn/s/6130624d1c2d"}
	qk := &fakeQuark{}
	c115 := &fakeCloud115{}
	svc := NewService(
		WithHDHiveClient(hd),
		WithQuarkClient(qk),
		WithCloud115Client(c115),
		WithDryRun(false),
	)
	if _, err := svc.EnablePlugin(ctx, "hdhive"); err != nil {
		t.Fatalf("enable hdhive: %v", err)
	}
	if _, err := svc.SavePluginConfig(ctx, "hdhive", map[string]any{"dry_run": false}, "admin"); err != nil {
		t.Fatalf("config hdhive: %v", err)
	}
	if _, err := svc.SavePluginConfig(ctx, "cloud115", map[string]any{"dry_run": false, "target_cid": "cid-root"}, "admin"); err != nil {
		t.Fatalf("config cloud115: %v", err)
	}
	if _, err := svc.EnablePlugin(ctx, "quark115"); err != nil {
		t.Fatalf("enable quark115: %v", err)
	}

	res, err := svc.TransferHDHiveManualWithMediaType(ctx, "eab5644e6f5d11ef90680242ac120005", "头脑特工队2 (2024)", "", "movie", false)
	if err != nil {
		t.Fatalf("TransferHDHiveManualWithMediaType quark failed: %v", err)
	}
	if res["provider"] != "quark115" || res["pan_type"] != "quark" || res["transferred"] != true {
		t.Fatalf("unexpected quark transfer result: %+v", res)
	}
	if qk.transferCalls.Load() == 0 {
		t.Fatal("expected quark115 TransferItem to be called")
	}
}
