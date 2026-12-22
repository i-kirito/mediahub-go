package resources

import (
	"strings"
	"testing"
)

func TestHHKanOfflineKey(t *testing.T) {
	hex := "magnet:?xt=urn:btih:" + strings.Repeat("F", 40)
	base32 := "magnet:?xt=urn:btih:" + strings.Repeat("7", 32)
	want := "hhkan:" + strings.Repeat("f", 40)
	for _, link := range []string{hex, base32 + "&tr=https%3A%2F%2Fexample.test"} {
		if got := HHKanOfflineKey(link); got != want {
			t.Errorf("%s => %s, want %s", link, got, want)
		}
	}
	ed2k := "ed2k://|file|示例.S01E02.mkv|500|" + strings.Repeat("F", 32) + "|/"
	if got := HHKanOfflineKey(ed2k); got != "hhkan:ed2k:"+strings.Repeat("f", 32) {
		t.Fatal(got)
	}
	for _, bad := range []string{"https://example.test", "fake " + hex, hex + "z", hex + "&tr=%XX", hex + " #x",
		hex + "&xt=urn:btih:" + strings.Repeat("a", 40), hex + "&dn=a;b", ed2k + "extra",
		strings.Replace(ed2k, "|500|", "|0|", 1), "magnet:?xt=urn:btih:" + strings.Repeat("0", 32)} {
		if got := HHKanOfflineKey(bad); got != "" {
			t.Errorf("accepted %q => %s", bad, got)
		}
	}
}

func TestHHKanEpisodeTokenBoundaries(t *testing.T) {
	for _, name := range []string{
		"剧名_S01E02_sample.mkv", "剧名.S01E02_trailer_1080p.mkv", "剧名_S01E02_special.mkv",
		"剧名.S01E01_E02.mkv", "剧名_S01E01_complete.mkv", "剧名.S01E02.sample.mkv", "剧名-S01E02-trailer.mkv",
	} {
		if release, ok := ParseHHKanGapRelease("剧名", "剧名", "2020", name, 2020); ok {
			t.Errorf("unsafe episode match for %q: %+v", name, release)
		}
	}
	for _, title := range []string{"Examples", "Moviegoer", "Specialist", "Completeness"} {
		if !HHKanCardMatches(title, title, "剧集", "2020", 2020) {
			t.Errorf("rejected title %q", title)
		}
		release, ok := ParseHHKanGapRelease(title, title, "2020", title+"_S01E02_1080p.mkv", 2020)
		if !ok || release.Season != 1 || len(release.Episodes) != 1 || release.Episodes[0] != 2 {
			t.Errorf("rejected valid episode for %q: %+v", title, release)
		}
	}
}

func TestHHKanOfflineKeyLengthLimits(t *testing.T) {
	magnet := "magnet:?xt=urn:btih:" + strings.Repeat("a", 40)
	trackers := strings.Repeat("&tr=https%3A%2F%2Fexample.test%2Ftracker", 150)
	ed2k := func(n int) string {
		return "ed2k://|file|" + strings.Repeat("a", n) + "|10|" + strings.Repeat("b", 32) + "|/"
	}
	if HHKanOfflineKey(magnet+trackers) != "" || HHKanOfflineKey(ed2k(513)) != "" || HHKanOfflineKey(ed2k(4500)) != "" {
		t.Fatal("overlong URI or ed2k filename accepted")
	}
	if HHKanOfflineKey(ed2k(512)) == "" || HHKanOfflineKey(magnet+"&dn="+strings.Repeat("a", 4096-len(magnet)-4)) == "" {
		t.Fatal("URI at the size limit rejected")
	}
}
