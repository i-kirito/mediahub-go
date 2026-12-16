package web

import (
	"net/http/httptest"
	"testing"
)

func TestParseImageRenderParams(t *testing.T) {
	tests := []struct {
		name      string
		target    string
		wantQuery string
		wantCache string
	}{
		{name: "default", target: "/api/proxy/image/a/primary", wantQuery: "?maxWidth=600&quality=85"},
		{name: "thumbnail", target: "/api/proxy/image/a/primary?w=300&q=75", wantQuery: "?maxWidth=300&quality=75&format=Webp", wantCache: ":w300q75"},
		{name: "width only", target: "/api/proxy/image/a/primary?w=320", wantQuery: "?maxWidth=320&quality=85&format=Webp", wantCache: ":w320q85"},
		{name: "quality only", target: "/api/proxy/image/a/primary?q=70", wantQuery: "?maxWidth=600&quality=70&format=Webp", wantCache: ":w600q70"},
		{name: "clamp bounds", target: "/api/proxy/image/a/primary?w=8&q=99", wantQuery: "?maxWidth=600&quality=85"},
		{name: "invalid", target: "/api/proxy/image/a/primary?w=abc&q=xyz", wantQuery: "?maxWidth=600&quality=85"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := parseImageRenderParams(httptest.NewRequest("GET", tt.target, nil))
			if got.query != tt.wantQuery || got.cache != tt.wantCache {
				t.Fatalf("parseImageRenderParams(%q) = query %q cache %q, want query %q cache %q",
					tt.target, got.query, got.cache, tt.wantQuery, tt.wantCache)
			}
		})
	}
}
