package plugins

import (
	"context"
	"testing"

	"mediahub-go/internal/domain/resources"
)

type stubPanHDHive struct {
	items []HDHiveSearchItem
}

func (s *stubPanHDHive) Configured() bool { return true }
func (s *stubPanHDHive) Search(_ context.Context, _ HDHiveSearchRequest) ([]HDHiveSearchItem, error) {
	return s.items, nil
}
func (s *stubPanHDHive) Checkin(_ context.Context, _, _ string) (*HDHiveCheckinOutcome, error) {
	return &HDHiveCheckinOutcome{Success: true}, nil
}
func (s *stubPanHDHive) Unlock(_ context.Context, _ HDHiveUnlockRequest) (*HDHiveUnlockOutcome, error) {
	return &HDHiveUnlockOutcome{Success: true}, nil
}

func TestIsHDHive115ResourceAndSearchFilter(t *testing.T) {
	cases := []struct {
		name string
		raw  map[string]any
		want bool
	}{
		{"website_115", map[string]any{"website": "115"}, true},
		{"website_115_int", map[string]any{"website": 115}, true},
		{"website_115_cn", map[string]any{"website": "115网盘"}, true},
		{"website_nested_115", map[string]any{"website": map[string]any{"name": "115"}}, true},
		{"website_quark", map[string]any{"website": "quark"}, false},
		{"website_nested_quark", map[string]any{"website": map[string]any{"slug": "quark"}}, false},
		{"pan_type_baidu", map[string]any{"pan_type": "baidu"}, false},
		{"drive_type_aliyun", map[string]any{"drive_type": "aliyun"}, false},
		{"cloud_type_pikpak", map[string]any{"cloud_type": "pikpak"}, false},
		{"url_quark", map[string]any{"url": "https://pan.quark.cn/s/6130624d1c2d"}, false},
		{"url_115cdn", map[string]any{"url": "https://115cdn.com/s/swlb8mw36cn"}, true},
		{"url_anxia", map[string]any{"full_url": "https://anxia.com/s/abc123"}, true},
		{"empty_stub", map[string]any{"slug": "abc"}, true},
	}
	for _, tc := range cases {
		if got := IsHDHive115Resource(tc.raw); got != tc.want {
			t.Fatalf("%s: got %v want %v", tc.name, got, tc.want)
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
	rows, err := svc.SearchHDHiveResources(ctx, resources.Query{
		TMDBID:    1022789,
		MediaType: "movie",
		Title:     "头脑特工队2",
	})
	if err != nil {
		t.Fatalf("SearchHDHiveResources: %v", err)
	}
	if len(rows) != 1 || rows[0]["slug"] != "115-slug" {
		t.Fatalf("expected only 115-slug after filtering quark, got %+v", rows)
	}
}
