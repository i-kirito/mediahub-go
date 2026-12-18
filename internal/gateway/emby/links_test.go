package emby

import "testing"

func TestBuildItemURLEmbyStyle(t *testing.T) {
	got := BuildItemURL(EmbyLinkStyleEmby, "https://emby.ikirito.de", "abc-123", "Movie")
	want := "https://emby.ikirito.de/web/index.html#!/item?id=abc-123"
	if got != want {
		t.Fatalf("emby item url = %q, want %q", got, want)
	}
	// Trailing slash on base must not produce a double slash.
	got = BuildItemURL(EmbyLinkStyleEmby, "https://emby.ikirito.de/", "abc-123", "Series")
	if got != want {
		t.Fatalf("emby item url (trailing slash) = %q, want %q", got, want)
	}
	// Empty inputs yield no link.
	if BuildItemURL(EmbyLinkStyleEmby, "", "x", "Movie") != "" {
		t.Fatal("empty base must yield empty url")
	}
	if BuildItemURL(EmbyLinkStyleEmby, "https://x", "", "Movie") != "" {
		t.Fatal("empty id must yield empty url")
	}
}

func TestBuildItemURLFBZStyle(t *testing.T) {
	uuid := "febb0119-d6b1-491e-b490-3c3a2cc6333a"
	cases := []struct {
		name     string
		itemType string
		id       string
		want     string
	}{
		{"movie", "Movie", uuid, "https://fbz.xazz.top/movie/" + uuid},
		{"empty type defaults to movie", "", uuid, "https://fbz.xazz.top/movie/" + uuid},
		{"series", "Series", uuid, "https://fbz.xazz.top/tv/" + uuid},
		{"episode maps to tv route", "Episode", uuid, "https://fbz.xazz.top/tv/" + uuid},
		{"season maps to tv route", "Season", uuid, "https://fbz.xazz.top/tv/" + uuid},
		{"music album", "MusicAlbum", "abc", "https://fbz.xazz.top/album/abc"},
		{"audio", "Audio", "abc", "https://fbz.xazz.top/album/abc"},
		{"music video stays movie", "MusicVideo", "abc", "https://fbz.xazz.top/movie/abc"},
		{"book", "Book", "abc", "https://fbz.xazz.top/book/abc"},
		{"audiobook", "AudioBook", "abc", "https://fbz.xazz.top/book/abc"},
		{"unknown type falls back to movie", "Trailer", "abc", "https://fbz.xazz.top/movie/abc"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := BuildItemURL(EmbyLinkStyleFBZ, "https://fbz.xazz.top", tc.id, tc.itemType)
			if got != tc.want {
				t.Fatalf("BuildItemURL(fbz, %q, %q) = %q, want %q", tc.itemType, tc.id, got, tc.want)
			}
		})
	}
	if got := BuildItemURL(EmbyLinkStyleFBZ, "https://fbz.xazz.top/", "abc", "Movie"); got != "https://fbz.xazz.top/movie/abc" {
		t.Fatalf("trailing slash base = %q", got)
	}
	if BuildItemURL(EmbyLinkStyleFBZ, "", "abc", "Movie") != "" {
		t.Fatal("empty base must yield empty url")
	}
}

func TestBuildLibraryURL(t *testing.T) {
	if got := BuildLibraryURL(EmbyLinkStyleEmby, "https://emby.ikirito.de", "lib-1"); got != "https://emby.ikirito.de/web/index.html#!/videos?parentId=lib-1" {
		t.Fatalf("emby library = %q", got)
	}
	if got := BuildLibraryURL(EmbyLinkStyleFBZ, "https://fbz.xazz.top", "c7098343-995c-488e-992f-de1131ef1e74"); got != "https://fbz.xazz.top/library/c7098343-995c-488e-992f-de1131ef1e74" {
		t.Fatalf("fbz library = %q", got)
	}
	if BuildLibraryURL(EmbyLinkStyleFBZ, "", "x") != "" {
		t.Fatal("empty base must yield empty url")
	}
}

func TestResolveEmbyLinkStyle(t *testing.T) {
	cases := []struct {
		configured, serverName, productName string
		want                                EmbyLinkStyle
	}{
		{"", "FBZ", "Emby Server", EmbyLinkStyleFBZ},
		{"", "Emby", "Emby Server", EmbyLinkStyleEmby},
		{"", "", "", EmbyLinkStyleEmby},
		{"fbz", "Emby", "Emby Server", EmbyLinkStyleFBZ},
		{"emby", "FBZ", "Emby Server", EmbyLinkStyleEmby},
		{"auto", "fbz-api", "Emby Server", EmbyLinkStyleFBZ},
		{"FBZ", "whatever", "", EmbyLinkStyleFBZ},
		{"garbage", "FBZ", "", EmbyLinkStyleFBZ},
	}
	for _, tc := range cases {
		if got := ResolveEmbyLinkStyle(tc.configured, tc.serverName, tc.productName); got != tc.want {
			t.Fatalf("ResolveEmbyLinkStyle(%q,%q,%q) = %q, want %q", tc.configured, tc.serverName, tc.productName, got, tc.want)
		}
	}
}

func TestNormalizeEmbyLinkStyle(t *testing.T) {
	if NormalizeEmbyLinkStyle(" FBZ ") != EmbyLinkStyleFBZ {
		t.Fatal("FBZ with spaces must normalize to fbz")
	}
	if NormalizeEmbyLinkStyle("") != EmbyLinkStyleAuto {
		t.Fatal("empty must normalize to auto")
	}
	if NormalizeEmbyLinkStyle("weird") != EmbyLinkStyleAuto {
		t.Fatal("unknown must normalize to auto")
	}
}
