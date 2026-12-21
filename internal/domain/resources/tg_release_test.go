package resources

import "testing"

func TestTGReleaseExactEpisodeAndSafeShare(t *testing.T) {
	valid := "https://115.com/s/sw123?password=fixture"
	for _, title := range []string{"名称：剧名 S02E03 4K", "#剧名\nS02E03", "剧名 第2季第3集"} {
		release, ok := ParseTGRelease(title, []string{valid, "https://pan.quark.cn/s/q"})
		if !ok || !release.Matches("剧名", 2, 3) || release.Matches("另一部剧名", 2, 3) ||
			release.Matches("剧名", 1, 3) || release.Matches("剧名", 2, 4) {
			t.Fatalf("unexpected match for %q: %+v", title, release)
		}
		if !release.MatchesVideo("剧名.S02E03.2160p.mkv") || release.MatchesVideo("剧名.S02E04.mkv") ||
			release.MatchesVideo("另一部剧名.S02E03.mkv") || release.MatchesVideo("剧名.S02E03.srt") {
			t.Fatal("wrong video match")
		}
	}
	for _, title := range []string{"剧名 全集", "剧名 S02E03-E05", "剧名 S02E03 S03E01", "剧名 S02E03 第4集", "剧名 S02E03 全集", "剧名 S02E03E05"} {
		if _, ok := ParseTGRelease(title, []string{valid}); ok {
			t.Fatalf("accepted ambiguous post %q", title)
		}
	}
	for _, link := range []string{
		"https://pan.quark.cn/s/x", "https://115.com.evil.test/s/x", "https://115.com@localhost/s/x",
		"https://user@115.com/s/x", "https://115.com:1234/s/x", "https://115.com/s/x/extra",
		"https://115.com/s/%2F", "https://115.com/s/", "ed2k://fixture", "file:///s/x",
	} {
		if _, ok := ParseTGRelease("剧名 S02E03", []string{link}); ok {
			t.Fatalf("accepted invalid 115 link %s", link)
		}
	}
	if _, ok := ParseTGRelease("剧名 S02E03", []string{valid, "https://115cdn.com/s/ambiguous"}); ok {
		t.Fatal("accepted an ambiguous pair of shares")
	}
}
