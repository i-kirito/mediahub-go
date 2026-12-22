package notify

import (
	"context"
	"testing"

	"mediahub-go/internal/gateway/emby"
)

func TestBuildEmbyInlineButtonMarkupStyle(t *testing.T) {
	cases := []struct {
		name     string
		style    emby.EmbyLinkStyle
		itemID   string
		itemType string
		wantURL  string
	}{
		{
			name:     "emby hash router keeps legacy format",
			style:    emby.EmbyLinkStyleEmby,
			itemID:   "m-101",
			itemType: "Movie",
			wantURL:  "https://emby.example.com/web/index.html#!/item?id=m-101",
		},
		{
			name:     "fbz series links to tv route",
			style:    emby.EmbyLinkStyleFBZ,
			itemID:   "03b9d094-07f6-4545-b680-8d217bff2e08",
			itemType: "Series",
			wantURL:  "https://fbz.example.net/tv/03b9d094-07f6-4545-b680-8d217bff2e08",
		},
		{
			name:     "fbz movie links to movie route",
			style:    emby.EmbyLinkStyleFBZ,
			itemID:   "febb0119-d6b1-491e-b490-3c3a2cc6333a",
			itemType: "Movie",
			wantURL:  "https://fbz.example.net/movie/febb0119-d6b1-491e-b490-3c3a2cc6333a",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc := &Service{
				cfg:           Config{EmbyLinkBase: "https://fbz.example.net"},
				embyLinkStyle: tc.style,
			}
			if tc.style == emby.EmbyLinkStyleEmby {
				svc.cfg.EmbyLinkBase = "https://emby.example.com"
			}
			markup := svc.buildEmbyInlineButtonMarkup(tc.itemID, tc.itemType)
			if markup == nil {
				t.Fatal("markup must not be nil")
			}
			keyboard, ok := markup["inline_keyboard"].([][]map[string]any)
			if !ok || len(keyboard) != 1 || len(keyboard[0]) != 1 {
				t.Fatalf("unexpected markup: %+v", markup)
			}
			if got := keyboard[0][0]["url"]; got != tc.wantURL {
				t.Fatalf("url = %v, want %s", got, tc.wantURL)
			}
		})
	}
}

func TestNewEngineResolvesLinkStyle(t *testing.T) {
	svc := NewEngine(Config{EmbyLinkStyle: "fbz"}, Dependencies{})
	defer svc.Close(context.Background())
	if svc.embyLinkStyle != emby.EmbyLinkStyleFBZ {
		t.Fatalf("style = %q, want fbz", svc.embyLinkStyle)
	}
	// "auto" cannot be detected inside notify (no server client) and degrades
	// to the Emby hash-router style; main.go passes the resolved concrete value.
	svc2 := NewEngine(Config{}, Dependencies{})
	defer svc2.Close(context.Background())
	if svc2.embyLinkStyle != emby.EmbyLinkStyleEmby {
		t.Fatalf("auto style = %q, want emby", svc2.embyLinkStyle)
	}
}
