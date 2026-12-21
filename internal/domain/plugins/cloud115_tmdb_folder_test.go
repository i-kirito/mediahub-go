package plugins

import (
	"context"
	"testing"
)

func TestFormatCloud115TMDBFolderName(t *testing.T) {
	cases := []struct {
		title  string
		year   string
		tmdbID int64
		want   string
	}{
		{"三傻大闹宝莱坞", "2009", 20453, "三傻大闹宝莱坞 (2009) {tmdbid=20453}"},
		{"Foo: Bar/Baz?", "2024-05-01", 12345, "Foo Bar Baz (2024) {tmdbid=12345}"},
		{"NoYear", "", 99, "NoYear {tmdbid=99}"},
		{"", "2025", 0, ""},
	}
	for _, tc := range cases {
		if got := FormatCloud115TMDBFolderName(tc.title, tc.year, tc.tmdbID); got != tc.want {
			t.Fatalf("FormatCloud115TMDBFolderName(%q, %q, %d) = %q, want %q", tc.title, tc.year, tc.tmdbID, got, tc.want)
		}
	}
}

func TestResolveCloud115TMDBFolderCID(t *testing.T) {
	stub := &stubCategoryCloud115{
		folders: map[string][]Cloud115Folder{
			"movies-cid": {},
		},
	}
	svc := NewService(nil, nil, WithCloud115Client(stub))

	cid, name := svc.ResolveCloud115TMDBFolderCID(context.Background(), "movies-cid", "三傻大闹宝莱坞", "2009", 20453)
	wantName := "三傻大闹宝莱坞 (2009) {tmdbid=20453}"
	if name != wantName {
		t.Fatalf("got folder name %q, want %q", name, wantName)
	}
	if cid == "" || cid == "movies-cid" {
		t.Fatalf("expected created child cid, got %q", cid)
	}
	if stub.createCalls.Load() != 1 {
		t.Fatalf("expected 1 CreateFolder call, got %d", stub.createCalls.Load())
	}

	// Zero TMDB ID must safely return parentCID without creating anything.
	sameCID, emptyName := svc.ResolveCloud115TMDBFolderCID(context.Background(), "movies-cid", "三傻大闹宝莱坞", "2009", 0)
	if sameCID != "movies-cid" || emptyName != "" {
		t.Fatalf("expected fallback to parentCID, got cid=%q name=%q", sameCID, emptyName)
	}
}
