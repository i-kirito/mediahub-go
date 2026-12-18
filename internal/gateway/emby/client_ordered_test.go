package emby

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestOrderVirtualFolders covers the pure reordering helper: configured
// OrderedViews first, remaining libraries in server order, music always last.
func TestOrderVirtualFolders(t *testing.T) {
	folders := []VirtualFolder{
		{Name: "Cospuri", ItemID: "f737f3a2", CollectionType: "movies"},
		{Name: "动漫", ItemID: "b19040da", CollectionType: "tvshows"},
		{Name: "音乐", ItemID: "010aabe6", CollectionType: "music"},
		{Name: "国产剧", ItemID: "c7098343", CollectionType: "tvshows"},
		{Name: "麻豆", ItemID: "62eb7afe", CollectionType: "movies"},
	}
	order := []string{"c7098343", "b19040da", "010aabe6"}

	got := OrderVirtualFolders(folders, order)
	// OrderedViews positions are respected as-is (the owner's config already
	// ends with 音乐); libraries missing from the order follow in server order.
	wantNames := []string{"国产剧", "动漫", "音乐", "Cospuri", "麻豆"}
	if len(got) != len(wantNames) {
		t.Fatalf("len = %d, want %d", len(got), len(wantNames))
	}
	for i, want := range wantNames {
		if got[i].Name != want {
			t.Fatalf("position %d = %q, want %q (full: %+v)", i, got[i].Name, want, got)
		}
	}

	// Fallback group: a music library missing from the order is moved to the end.
	folders2 := []VirtualFolder{
		{Name: "A", ItemID: "a"},
		{Name: "音乐", ItemID: "m", CollectionType: "music"},
		{Name: "B", ItemID: "b"},
	}
	got = OrderVirtualFolders(folders2, []string{"b"})
	if len(got) != 3 || got[0].Name != "B" || got[1].Name != "A" || got[2].Name != "音乐" {
		t.Fatalf("music-last fallback = %+v", got)
	}

	// Empty order: server order preserved but music moved to the end.
	got = OrderVirtualFolders(folders, nil)
	wantNames = []string{"Cospuri", "动漫", "国产剧", "麻豆", "音乐"}
	for i, want := range wantNames {
		if got[i].Name != want {
			t.Fatalf("fallback position %d = %q, want %q", i, got[i].Name, want)
		}
	}

	// Unknown IDs in the order list are ignored; missing libraries keep server order.
	got = OrderVirtualFolders(folders, []string{"nonexistent", "62eb7afe"})
	if len(got) != len(folders) {
		t.Fatalf("len = %d, want %d", len(got), len(folders))
	}
	if got[0].Name != "麻豆" {
		t.Fatalf("first = %q, want 麻豆", got[0].Name)
	}
	if got[len(got)-1].Name != "音乐" {
		t.Fatalf("last = %q, want 音乐", got[len(got)-1].Name)
	}

	// Empty input passes through.
	if out := OrderVirtualFolders(nil, order); len(out) != 0 {
		t.Fatalf("empty input = %+v", out)
	}
}

// TestGetOrderedVirtualFoldersFromUsers exercises the full client path:
// /Library/VirtualFolders (server order) reordered by the first user's
// Configuration.OrderedViews fetched from /Users.
func TestGetOrderedVirtualFoldersFromUsers(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/Library/VirtualFolders", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode([]VirtualFolder{
			{Name: "Cospuri", ItemID: "f737f3a2", CollectionType: "movies"},
			{Name: "国产剧", ItemID: "c7098343", CollectionType: "tvshows"},
			{Name: "欧美剧", ItemID: "5bf70d4a", CollectionType: "tvshows"},
			{Name: "音乐", ItemID: "010aabe6", CollectionType: "music"},
		})
	})
	usersCalls := 0
	mux.HandleFunc("/Users", func(w http.ResponseWriter, r *http.Request) {
		usersCalls++
		_ = json.NewEncoder(w).Encode([]User{
			{ID: "u-1", Name: "alice"}, // no Configuration
			{ID: "u-2", Name: "bob", Configuration: &UserConfiguration{
				OrderedViews: []string{"5bf70d4a", "c7098343", "010aabe6"},
			}},
		})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	client, err := NewClientWithOptions(Options{BaseURL: srv.URL, APIKey: "k"})
	if err != nil {
		t.Fatalf("client: %v", err)
	}
	got, err := client.GetOrderedVirtualFolders(context.Background())
	if err != nil {
		t.Fatalf("GetOrderedVirtualFolders: %v", err)
	}
	// OrderedViews wins; Cospuri (not in the order) follows in server order,
	// and the music library — although present in the order — keeps its
	// configured position (the owner's real config ends with 音乐 anyway).
	wantNames := []string{"欧美剧", "国产剧", "音乐", "Cospuri"}
	if len(got) != len(wantNames) {
		t.Fatalf("len = %d, want %d (%+v)", len(got), len(wantNames), got)
	}
	for i, want := range wantNames {
		if got[i].Name != want {
			t.Fatalf("position %d = %q, want %q", i, got[i].Name, want)
		}
	}
	if usersCalls == 0 {
		t.Fatal("expected /Users to be fetched for the view order")
	}

	// Second call must hit the cache (no additional /Users request).
	before := usersCalls
	if _, err := client.GetOrderedVirtualFolders(context.Background()); err != nil {
		t.Fatalf("second call: %v", err)
	}
	if usersCalls != before {
		t.Fatalf("view order should be cached, /Users calls went %d -> %d", before, usersCalls)
	}
}

// TestGetOrderedVirtualFoldersFallbackNoOrder verifies the documented fallback:
// when no user has a configured order, the server order is kept (music last).
func TestGetOrderedVirtualFoldersFallbackNoOrder(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/Library/VirtualFolders", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode([]VirtualFolder{
			{Name: "B", ItemID: "b"},
			{Name: "Music", ItemID: "m", CollectionType: "music"},
			{Name: "A", ItemID: "a"},
		})
	})
	mux.HandleFunc("/Users", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode([]User{{ID: "u-1", Name: "alice"}})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	client, err := NewClientWithOptions(Options{BaseURL: srv.URL, APIKey: "k"})
	if err != nil {
		t.Fatalf("client: %v", err)
	}
	got, err := client.GetOrderedVirtualFolders(context.Background())
	if err != nil {
		t.Fatalf("GetOrderedVirtualFolders: %v", err)
	}
	wantNames := []string{"B", "A", "Music"}
	for i, want := range wantNames {
		if got[i].Name != want {
			t.Fatalf("position %d = %q, want %q", i, got[i].Name, want)
		}
	}
}
