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

func TestTGReleaseAllowsSameEpisodeDuplicateLabels(t *testing.T) {
	share := "https://115cdn.com/s/swdemo001?password=abcd"
	base := TGRelease{Title: "剧名", Season: 1, Episode: 5, ShareURL: share}

	positivePosts := []string{
		"剧名.S01E05.第05集.2160p",
		"剧名.S01E05.第05集.2160p.mkv",
		"剧名.S01E05.第5集.mkv",
		"剧名 S01E05 第5集 4K",
		"剧名 S01E05 (第05集) 2160p.mkv",
		"剧名.S01E05.(第05集).mkv",
		"剧名.S01E05.（第05集）.mkv",
		"剧名.S01E05.[第05集].mkv",
		"剧名.S01E05.【第05集】.mkv",
		"剧名.S01E05.第05话.mkv",
		"剧名.S01E05.E05.mkv",
		"剧名.S01E05.EP05.mkv",
		"剧名.S01E05.第01季.第05集.mkv",
		"剧名.S01E05.第01季第05集.mkv",
		"剧名.S01E05.第1季第5集.mkv",
		"剧名.第01季第05集.S01E05.mkv",
		"剧名.第01季.第05集.S01E05.mkv",
		"剧名.第05集.S01E05.mkv",
		"剧名.(第05集).S01E05.2160p.mkv",
		"名称：剧名 S01E05 第05集 4K HDR10 DTS5.1",
		"剧名_S01E05_第05集_2160p.mkv",
		"剧名_S01E05_E05.mkv",
	}
	for _, text := range positivePosts {
		got, ok := ParseTGRelease(text, []string{share})
		if !ok || !got.Matches("剧名", 1, 5) || got.Title != "剧名" {
			t.Fatalf("expected ParseTGRelease(%q) to match (剧名, S01E05), got ok=%v release=%+v", text, ok, got)
		}
	}

	positiveVideos := []string{
		"剧名.S01E05.第05集.2160p.mkv",
		"剧名.S01E05.第5集.mkv",
		"剧名 S01E05 (第05集) 2160p.mkv",
		"剧名.S01E05.(第05集).mkv",
		"剧名.S01E05.（第05集）.mkv",
		"剧名.S01E05.第05话.mkv",
		"剧名.S01E05.E05.mkv",
		"剧名.S01E05.第01季.第05集.mkv",
		"剧名.S01E05.第01季第05集.mkv",
		"剧名.S01E05.第1季第5集.mkv",
		"剧名.第01季第05集.S01E05.mkv",
		"剧名.第01季.第05集.S01E05.mkv",
		"剧名.第05集.S01E05.mkv",
		"剧名.S01E05.第05集.2160p.WEB-DL.H265.DTS5.1-GROUP.mp4",
	}
	for _, name := range positiveVideos {
		if !base.MatchesVideo(name) {
			t.Fatalf("expected MatchesVideo(%q) to return true for %+v", name, base)
		}
	}

	demoBase := TGRelease{Title: "Demo Show", Season: 1, Episode: 5, ShareURL: share}
	if !demoBase.MatchesVideo("Demo.Show.S01E05.第05集.2160p.mkv") {
		t.Fatalf("expected MatchesVideo for Demo Show duplicate label to succeed")
	}
}

func TestTGReleaseRejectsPacksRangesAndConflictingLabels(t *testing.T) {
	share := "https://115cdn.com/s/swdemo001?password=abcd"
	baseS2E3 := TGRelease{Title: "剧名", Season: 2, Episode: 3, ShareURL: share}
	baseS1E5 := TGRelease{Title: "剧名", Season: 1, Episode: 5, ShareURL: share}

	rejected := []string{
		// Range / multi-episode delimiters and glued forms
		"剧名 S02E03-E05",
		"剧名 S02E03~E05",
		"剧名 S02E03-05",
		"剧名 S02E03~05",
		"剧名 S02E03+E04",
		"剧名 S02E03&E04",
		"剧名 S02E03,E04",
		"剧名 S02E03/E04",
		"剧名 S02E03E05",
		"剧名 S02E03E03",
		"剧名.S02E03.E03E03.mkv",
		"剧名 S02E03 第3-4集",
		"剧名 S02E03 第3~4集",
		"剧名 S02E03 第3、4集",
		"剧名 S02E03 第3,4集",
		"剧名 S02E03 第3+4集",
		"剧名 S02E03 第3&4集",
		"剧名 S02E03 第03-05话",
		"剧名 S02E03 03-04集",
		"剧名 S02E03 第3集-第4集",
		"剧名 S02E03 第3-3集",
		// Pack / total / ongoing markers
		"剧名 全集",
		"剧名 合集",
		"剧名 S02E03 全集",
		"剧名 S02E03 合集",
		"剧名 S02E03 4K 全集",
		"剧名 S02E03 全16集",
		"剧名 S02E03 共16集",
		"剧名 S02E03 更新至16集",
		"剧名 S02E03 更至16集",
		"剧名 S02E03 更新到16集",
		"剧名 S02E03 EP01-16",
		"剧名 S02E03 E01-E16",
		// Conflicting episode numbers
		"剧名 S02E03 第4集",
		"剧名 S02E03 第04话",
		"剧名 S02E03 E04",
		"剧名 S02E03 EP04",
		"剧名 S02E03 S02E04",
		"剧名.S01E05.第06集.mkv",
		"剧名.S01E05.第01季第06集.mkv",
		"剧名.S01E05.E05.E06.mkv",
		"剧名_S01E05_E06.mkv",
		// Conflicting season numbers
		"剧名 S02E03 S03E01",
		"剧名 S02E03 S03E03",
		"剧名 S02E03 第3季",
		"剧名 S02E03 第03季第03集",
		"剧名 S02E03 S03",
		"剧名 S02E03 Season 3",
		// Preserve existing hyphen-after-tag rejection & missing title rejection
		"剧名 S01E05-2160p",
		"剧名 S01E05 - 标题",
		"第05集.S01E05.mkv",
		"S01E05.第05集.mkv",
	}
	for _, text := range rejected {
		if got, ok := ParseTGRelease(text, []string{share}); ok {
			t.Fatalf("expected ParseTGRelease(%q) to reject, but got %+v", text, got)
		}
	}

	rejectedVideosS2E3 := []string{
		"剧名.S02E03-E05.2160p.mkv",
		"剧名.S02E03E03.mkv",
		"剧名.S02E03.第4集.mkv",
		"剧名.S02E03.第3-4集.mkv",
		"剧名.S02E03.S03E03.mkv",
		"剧名.S02E03.全16集.mkv",
	}
	for _, name := range rejectedVideosS2E3 {
		if baseS2E3.MatchesVideo(name) {
			t.Fatalf("expected MatchesVideo(%q) to reject for S02E03", name)
		}
	}

	rejectedVideosS1E5 := []string{
		"剧名.S01E05.第06集.2160p.mkv",
		"剧名.S01E05.第01季第06集.mkv",
		"剧名.S01E05.第02季第05集.mkv",
		"其他剧.S01E05.第05集.2160p.mkv",
	}
	for _, name := range rejectedVideosS1E5 {
		if baseS1E5.MatchesVideo(name) {
			t.Fatalf("expected MatchesVideo(%q) to reject for S01E05", name)
		}
	}
}
