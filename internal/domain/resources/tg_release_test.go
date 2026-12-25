package resources

import (
	"strings"
	"testing"
)

func TestParseTGReleaseCleansProductionCaptionTitles(t *testing.T) {
	const share = "https://115.com/s/fixture"
	for _, tc := range []struct {
		title, caption string
		episode        int
	}{
		{"心诉", "📺    心诉 (2026) S01E16   ✨  4K WEB-DL DDP 5 1 \n\n  🌟    评分：  9.5\n  📽    类型：  剧情, 悬疑", 16},
		{"广州风云", "📺    广州风云 (2026) S01E20   ✨  4K WEB-DL DDP 5 1 \n...", 20},
		{"1923", "1923.S01E01.1080p.mkv", 1},
		{"1923", "1923 (2022) S01E01.mkv", 1},
		{"2012", "🎬 名称：2012 S01E01", 1},
		{"1899", "🎞️ 剧名：1899.S01E01.mkv", 1},
		{"心诉", "🎬 片名：心诉（2026） S01E16", 16},
		{"心诉", "🎥 心诉 [2026] S01E16", 16},
		{"心诉", "🔥 心诉【2026】 S01E16", 16},
		{"心诉", "✨ 心诉 2026 S01E16", 16},
		{"心诉", "心诉 .2026.S01E16.mkv", 16},
		{"心诉", "【新剧更新】 #国剧 📺 心诉 (2026) S01E16", 16},
		{"心诉", "【新剧更新】\n#国剧\n📺 心诉 (2026) S01E16", 16},
		{"心诉 (特别篇)", "🎬 【心诉 (特别篇)】 (2026) S01E16", 16},
		{"心诉 (2026]", "心诉 (2026] S01E16", 16},
		{"心诉 ( 2026", "心诉 ( 2026 S01E16", 16},
	} {
		t.Run(tc.caption, func(t *testing.T) {
			want := TGRelease{Title: tc.title, Season: 1, Episode: tc.episode, ShareURL: share}
			if got, ok := ParseTGRelease(tc.caption, []string{share}); !ok || got != want {
				t.Fatalf("ParseTGRelease = %+v, %t, want %+v", got, ok, want)
			}
		})
	}
	release, ok := ParseTGRelease("📺    心诉 (2026) S01E16", []string{share})
	if !ok || !release.MatchesVideo("心诉.S01E16.第16集.2160p.WEB-DL.H265.DDP 5.1.mkv") ||
		release.MatchesVideo("广州风云.S01E16.第16集.2160p.mkv") {
		t.Fatalf("unexpected video match for %+v", release)
	}
}

func TestTGReleaseAcceptsMatchingChineseEpisodeLabels(t *testing.T) {
	const share = "https://115.com/s/fixture"
	for _, tc := range []struct {
		title   string
		episode int
		file    string
	}{
		{"心诉", 16, "心诉.S01E16.第16集.2160p.WEB-DL.H265.DDP 5.1.mkv"},
		{"广州风云", 20, "广州风云.S01E20.第20集.2160p.WEB-DL.H265.DDP 5.1.mkv"},
		{"新聊斋", 24, "新聊斋.S01E24.第24集.2160p.WEB-DL.H265.DDP 5.1.mkv"},
		{"隐瞒之事", 13, "隐瞒之事.S01E13.第13集.2160p.WEB-DL.H265.AAC 2.0.mkv"},
		{"心诉", 6, "心诉.S01E06.第06集.mkv"},
		{"心诉", 6, "心诉.S01E06.第6集.mkv"},
		{"心诉", 16, "心诉.S01E16[第16集].mkv"},
		{"心诉", 16, "心诉.S01E16 第16集 2160p.mkv"},
		{"心诉", 16, "心诉.S01E16_第016集.[第16话]（第16期）.mkv"},
	} {
		t.Run(tc.file, func(t *testing.T) {
			want := TGRelease{Title: tc.title, Season: 1, Episode: tc.episode, ShareURL: share}
			if got, ok := ParseTGRelease(strings.TrimSuffix(tc.file, ".mkv"), []string{share}); !ok || got != want {
				t.Fatalf("ParseTGRelease = %+v, %t, want %+v", got, ok, want)
			}
			if !want.MatchesVideo(tc.file) {
				t.Fatal("verified video did not match")
			}
		})
	}
}

func TestTGReleaseRejectsConflictingEpisodeLabelsAndExtras(t *testing.T) {
	release := TGRelease{Title: "心诉", Season: 1, Episode: 16, ShareURL: "https://115.com/s/fixture"}
	for _, suffix := range []string{
		".第17集", ".第15集", ".第17话", ".第17期", ".E17", ".S01E17",
		".第16-17集", ".[第15-16集]", " 第16~18集", ".16-17集", ".E16-E17", ".第16集-17集",
		".全16集", ".全集", ".合集", ".Complete", ".EP01-16",
		".第16集.sample", ".Trailer2", ".special", ".SP01", ".OVA", ".番外", ".特典", ".预告",
		".第16集.E17", ".第16集.第17集", "[第17集][第16集]", ".第16集.[第16-17集]", ".第16集.合集",
		"第16集", ".x第16集", ".第16集x", ".第16集预览", ".第16集第16集",
	} {
		t.Run(suffix, func(t *testing.T) {
			title := "心诉.S01E16" + suffix
			if _, ok := ParseTGRelease(title, []string{release.ShareURL}); ok {
				t.Fatal("accepted ambiguous post")
			}
			if release.MatchesVideo(title + ".mkv") {
				t.Fatal("accepted ambiguous video")
			}
		})
	}
}

func TestTGReleaseRejectsEpisodeRangesPacksAndBareLabels(t *testing.T) {
	for _, tc := range []struct {
		episode int
		labels  []string
	}{
		{16, []string{
			"S01E16.第16和17集", "S01E16.16和17集", "S01E16.第16与17集", "S01E16.16及17集",
			"S01E16.16与第16集", "S01E16.第16集及第16集",
			"S01E16至17集", "S01E16到17集", "S01E16和17", "S01E16与17", "S01E16及17",
			"S01E16－17", "S01E16〜17", "S01E16～17", "S01E16.16－17集", "S01E16.第16〜17集", "第1季第16集至17集",
			"S01E16.共16集", "S01E16.17集", "S01E16.16话", "S01E16.第16集.[16期]",
			"S01E16.16集.[第16集]",
		}},
		{1, []string{
			"S01E01.共16集", "S01E01.16集全", "S01E01.更新至16集", "S01E01.更新至第01集",
			"S01E01.第01集全", "S01E01.共 01 期",
		}},
	} {
		release := TGRelease{Title: "心诉", Season: 1, Episode: tc.episode, ShareURL: "https://115.com/s/fixture"}
		for _, label := range tc.labels {
			t.Run(label, func(t *testing.T) {
				title := "心诉." + label
				if _, ok := ParseTGRelease(title, []string{release.ShareURL}); ok {
					t.Error("accepted ambiguous post")
				}
				if release.MatchesVideo(title + ".mkv") {
					t.Error("accepted ambiguous video")
				}
			})
		}
	}
}

func TestTGReleaseExactEpisodeAndSafeShare(t *testing.T) {
	valid := "https://115.com/s/sw123?password=fixture"
	for _, title := range []string{"名称：剧名 S02E03 4K", "#剧名\nS02E03", "剧名 第2季第3集", "剧名 S02E03\n和朋友一起看"} {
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

func TestParseTGReleaseIsolatesMultilineSynopsisAndNaturalChineseWords(t *testing.T) {
	const (
		share     = "https://115.com/s/sw9a8b7s1e2?password=s123"
		shareSP   = "https://115.com/s/sw9a8b7s1e2?password=sp01"
		sharePass = "https://115.com/s/fixture"
	)

	multilineCases := []struct {
		name  string
		text  string
		links []string
		want  TGRelease
	}{
		{
			name: "synopsis_with_pack_extra_and_short_code",
			text: "📺 心诉 (2026) S01E16 ✨ 4K WEB-DL\n" +
				"- 简介：共24集，承接第1季与第15集剧情，主角度过安全期，下集预告高能，含花絮讨论\n" +
				"和 3 位好友一起看\n" +
				"提取码：e456\n" +
				"链接：https://115.com/s/sw9a8b7s1e2?password=s123",
			links: []string{share},
			want:  TGRelease{Title: "心诉", Season: 1, Episode: 16, ShareURL: share},
		},
		{
			name: "crlf_synopsis_with_password_sp_and_quark_shortcode",
			text: "心诉 S01E16 2160p\r\n" +
				"~ 分隔线\r\n" +
				"，说明：第1季热播，含special与sample讨论\r\n" +
				"夸克：https://pan.quark.cn/s/8f0c9cs01e2\r\n" +
				"115：https://115.com/s/sw9a8b7s1e2?password=sp01",
			links: []string{shareSP, "https://pan.quark.cn/s/8f0c9cs01e2"},
			want:  TGRelease{Title: "心诉", Season: 1, Episode: 16, ShareURL: shareSP},
		},
	}
	for _, tc := range multilineCases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := ParseTGRelease(tc.text, tc.links)
			if !ok || got != tc.want {
				t.Fatalf("ParseTGRelease = %+v, %t, want %+v", got, ok, tc.want)
			}
		})
	}

	naturalTitleCases := []string{
		"心诉.S01E16.第16集.安全期.2160p.WEB-DL.mkv",
		"心诉.S01E16.第16集.完全话语.2160p.WEB-DL.mkv",
	}
	wantSingle := TGRelease{Title: "心诉", Season: 1, Episode: 16, ShareURL: sharePass}
	for _, file := range naturalTitleCases {
		t.Run(file, func(t *testing.T) {
			if got, ok := ParseTGRelease(strings.TrimSuffix(file, ".mkv"), []string{sharePass}); !ok || got != wantSingle {
				t.Fatalf("ParseTGRelease = %+v, %t, want %+v", got, ok, wantSingle)
			}
			if !wantSingle.MatchesVideo(file) {
				t.Fatalf("MatchesVideo(%q) = false, want true", file)
			}
		})
	}
	if got, ok := ParseTGRelease("心诉S01E16", []string{sharePass}); !ok || got != wantSingle {
		t.Fatalf("ParseTGRelease(attached CJK title) = %+v, %t, want %+v", got, ok, wantSingle)
	}

	rejectCases := []struct {
		text       string
		checkVideo bool
	}{
		{text: "心诉 S01E01\nS01E02"},
		{text: "心诉 S01E01\n第1季第2集"},
		{text: "心诉.S01E01.全12期", checkVideo: true},
		{text: "心诉.S01E01.全16话", checkVideo: true},
		{text: "心诉.S01E01.全季", checkVideo: true},
		{text: "心诉.S01E01.全集", checkVideo: true},
	}
	wantEp1 := TGRelease{Title: "心诉", Season: 1, Episode: 1, ShareURL: sharePass}
	for _, tc := range rejectCases {
		t.Run("reject_"+tc.text, func(t *testing.T) {
			if got, ok := ParseTGRelease(tc.text, []string{sharePass}); ok {
				t.Fatalf("ParseTGRelease(%q) accepted %+v, want false", tc.text, got)
			}
			if tc.checkVideo && wantEp1.MatchesVideo(tc.text+".mkv") {
				t.Fatalf("MatchesVideo(%q) = true, want false", tc.text+".mkv")
			}
		})
	}
}
