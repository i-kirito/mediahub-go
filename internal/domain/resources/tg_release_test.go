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

func TestTGReleaseNormalizesVisibleShareAndPrefersCleanHref(t *testing.T) {
	href := "https://115.com/s/fixture?password=right"
	r, ok := ParseTGRelease("剧名 S01E01", []string{href,
		"https://115.com/s/fixture?password=wrong逗号，附说明",
		"https://115.com/s/fixture?password=right%EF%BC%8C",
	})
	if !ok || r.ShareURL != href {
		t.Fatalf("dirty visible link replaced href: %+v", r)
	}
	for raw, want := range map[string]string{
		"https://115.com/s/fixture，复制链接":                    "https://115.com/s/fixture",
		"https://115.com/s/fixture?pwd=valid-12）说明":         "https://115.com/s/fixture?password=valid-12",
		"https://115.com/s/fixture?receive_code=valid_12说明": "https://115.com/s/fixture?password=valid_12",
	} {
		r, ok := ParseTGRelease("剧名 S01E01", []string{raw})
		if !ok || r.ShareURL != want {
			t.Fatalf("did not clean pasted URL %q: %+v", raw, r)
		}
	}
	for _, raw := range []string{
		"https://115.com/s/fixture?password=bad%40x",
		"https://115.com/s/fixture?receive_code=bad%20x",
		"https://115.com/s/fixture?pwd=",
		"https://115.com/s/fixture?pwd=abc&password=xyz",
		"https://115.com/s/fixture?pwd=abcdefghijklmnopqrstuvwxyz1234567",
	} {
		if _, ok := ParseTGRelease("剧名 S01E01", []string{raw}); ok {
			t.Fatalf("accepted invalid passcode: %q", raw)
		}
	}
}
