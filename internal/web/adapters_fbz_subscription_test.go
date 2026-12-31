package web

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"mediahub-go/internal/domain/subscription"
	"mediahub-go/internal/gateway/emby"
)

func TestSubscriptionFBZSubscriptionsAdapter(t *testing.T) {
	ctx := context.Background()

	// Unconfigured / nil client returns ErrFBZNotConfigured
	nilAdapter := NewSubscriptionFBZSubscriptionsAdapter(nil)
	if nilAdapter.Configured() {
		t.Fatal("expected nil adapter unconfigured")
	}
	if _, err := nilAdapter.ListSubscriptions(ctx); !errors.Is(err, subscription.ErrFBZNotConfigured) {
		t.Fatalf("expected ErrFBZNotConfigured, got %v", err)
	}
	if _, err := nilAdapter.PatchSubscription(ctx, "sub-1", subscription.FBZSubscriptionPatch{}); !errors.Is(err, subscription.ErrFBZNotConfigured) {
		t.Fatalf("expected ErrFBZNotConfigured on patch, got %v", err)
	}
	if err := nilAdapter.DeleteSubscription(ctx, "sub-1"); !errors.Is(err, subscription.ErrFBZNotConfigured) {
		t.Fatalf("expected ErrFBZNotConfigured on delete, got %v", err)
	}

	// 404 endpoint mapping: List -> ErrFBZSubscriptionsUnsupported, Patch/Delete -> ErrFBZSubscriptionNotFound
	srv404 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	defer srv404.Close()

	adapter404 := NewSubscriptionFBZSubscriptionsAdapter(emby.NewClient(srv404.URL, "tok", 0))
	if !adapter404.Configured() {
		t.Fatal("expected adapter configured")
	}
	if _, err := adapter404.ListSubscriptions(ctx); !errors.Is(err, subscription.ErrFBZSubscriptionsUnsupported) {
		t.Fatalf("expected ErrFBZSubscriptionsUnsupported, got %v", err)
	}
	f := false
	if _, err := adapter404.PatchSubscription(ctx, "sub-404", subscription.FBZSubscriptionPatch{Enabled: &f}); !errors.Is(err, subscription.ErrFBZSubscriptionNotFound) {
		t.Fatalf("expected ErrFBZSubscriptionNotFound on patch, got %v", err)
	}
	if err := adapter404.DeleteSubscription(ctx, "sub-404"); !errors.Is(err, subscription.ErrFBZSubscriptionNotFound) {
		t.Fatalf("expected ErrFBZSubscriptionNotFound on delete, got %v", err)
	}

	// Happy path field pass-through
	srvOK := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/resource-sources/subscriptions":
			_, _ = io.WriteString(w, `{"items":[{"id":"sub-9","pluginId":"community.source.hdhive","mediaType":"tv","tmdbId":"95396","seriesId":12,"title":"Severance","enabled":true,"autoUnlock":true,"targetSeasons":[1,2],"targetEpisodes":["S02E03"]}]}`)
		case r.Method == http.MethodPatch && r.URL.Path == "/api/resource-sources/subscriptions/sub-9":
			_, _ = io.WriteString(w, `{"item":{"id":"sub-9","mediaType":"tv","tmdbId":95396,"title":"Severance","enabled":false}}`)
		case r.Method == http.MethodDelete && r.URL.Path == "/api/resource-sources/subscriptions/sub-9":
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srvOK.Close()

	adapterOK := NewSubscriptionFBZSubscriptionsAdapter(emby.NewClient(srvOK.URL, "tok", 0))
	items, err := adapterOK.ListSubscriptions(ctx)
	if err != nil || len(items) != 1 || items[0].ID != "sub-9" || items[0].TMDBID != 95396 || items[0].SeriesID != "12" || len(items[0].TargetEpisodes) != 1 || items[0].TargetEpisodes[0].Season != 2 || items[0].TargetEpisodes[0].Episode != 3 {
		t.Fatalf("unexpected list items: %+v err=%v", items, err)
	}
	patched, err := adapterOK.PatchSubscription(ctx, "sub-9", subscription.FBZSubscriptionPatch{Enabled: &f})
	if err != nil || patched == nil || patched.Enabled != false {
		t.Fatalf("unexpected patch result: %+v err=%v", patched, err)
	}
	if err := adapterOK.DeleteSubscription(ctx, "sub-9"); err != nil {
		t.Fatalf("unexpected delete err: %v", err)
	}
}
