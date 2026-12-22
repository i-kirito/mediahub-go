package resources

import (
	"net/url"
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
		q := HHKanGapQuery{Title: "剧名", Year: 2020, Season: 1}
		card, _ := q.MatchCard("剧名", "剧集", "2020")
		if release, ok := card.ParseRelease(name); ok {
			t.Errorf("unsafe episode match for %q: %+v", name, release)
		}
	}
	for _, title := range []string{"Examples", "Moviegoer", "Specialist", "Completeness"} {
		q := HHKanGapQuery{Title: title, Year: 2020, Season: 1}
		card, ok := q.MatchCard(title, "剧集", "2020")
		if !ok {
			t.Errorf("rejected title %q", title)
		}
		release, ok := card.ParseRelease(title + "_S01E02_1080p.mkv")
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

func TestHHKanProductionReleaseNames(t *testing.T) {
	for _, tc := range []struct {
		name, title, original, card, cardYear string
		year, season, first, last             int
	}{
		{"[连载分集] · 牧神记.年番1[第76集][国语配音/中文字幕].Tales.of.Herding.Gods.S01.2024.1080p.WEB-DL.H264.AAC-BlackTV",
			"牧神记", "", "牧神记", "2024", 2024, 1, 76, 76},
		{"[连载分集] · 牧神记.年番1[第77集][无字片源].Tales.of.Herding.Gods.S01.2024.2160p.WEB-DL.H265.10bit.HDR.AAC-ColorWEB",
			"牧神记", "", "牧神记", "2024", 2024, 1, 77, 77},
		{"[连载分集] · 牧神记[第19集][国语配音/中文字幕].Tales.of.Herding.Gods.S01.2024.1080p.WEB-DL.H264.AAC-ZerTV",
			"牧神记", "", "牧神记", "2024", 2024, 1, 19, 19},
		{"[连载分集] · 大主宰[第08集][国语配音/中文字幕].The.Great.Ruler.2023.S01.1080p.WEB-DL.H264.AAC-Huawei",
			"大主宰", "", "大主宰", "2023", 2023, 1, 8, 8},
		{"[连载分集] · 斗罗大陆2：绝世唐门[第01-02集][国语配音/中文字幕].Dou.Luo.Da.Lu.II.Jue.Shi.Tang.Men.2023.S02.1080p.WEB-DL.H264.AAC-Huawei",
			"斗罗大陆2：绝世唐门", "", "斗罗大陆2：绝世唐门", "2023", 2023, 2, 1, 2},
		{"[第05集] · Mayans.M.C.S05E05.1080p.WEB.h264-ETHEL",
			"玛雅帮", "Mayans M.C.", "玛雅帮第五季", "2023", 2018, 5, 5, 5},
		{"[第05集] · Mayans.M.C.S05E05.I.Want.Nothing.but.Death.1080p.AMZN.WEB-DL.DDP5.1.H.264-NTb",
			"玛雅帮", "Mayans M.C.", "玛雅帮第五季", "2023", 2018, 5, 5, 5},
		{"[连载分集] · 牧神记[60帧率版本]第15-16集.S01.2024",
			"牧神记", "", "牧神记", "2024", 2024, 1, 15, 16},
		{"玛雅帮第5集.2023", "玛雅帮", "", "玛雅帮第五季", "2023", 2018, 5, 5, 5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q := HHKanGapQuery{Title: tc.title, OriginalTitle: tc.original, Year: tc.year, Season: tc.season}
			card, ok := q.MatchCard(tc.card, "剧集", tc.cardYear)
			if !ok {
				t.Fatalf("valid VOD rejected: %s", tc.card)
			}
			release, ok := card.ParseRelease(tc.name)
			if !ok || release.Season != tc.season || len(release.Episodes) != tc.last-tc.first+1 ||
				release.Episodes[0] != tc.first || release.Episodes[len(release.Episodes)-1] != tc.last {
				t.Fatalf("unexpected release: %+v", release)
			}
			magnet := "magnet:?xt=urn:btih:" + strings.Repeat("f", 40) + "&dn=" + url.QueryEscape(tc.name)
			if !release.MatchesDetail(q, tc.name) || !release.MatchesLinkName(q, magnet) {
				t.Fatal("valid magnet/detail name rejected")
			}
			if tc.first == tc.last && !strings.Contains(tc.name, "|") {
				ed2k := "ed2k://|file|" + url.PathEscape(tc.name) + "|512|" + strings.Repeat("a", 32) + "|/"
				if !release.MatchesLinkName(q, ed2k) {
					t.Fatal("valid ED2K filename rejected")
				}
			}
		})
	}
}

func TestHHKanProductionCardSeasonAndYear(t *testing.T) {
	mayans := HHKanGapQuery{Title: "玛雅帮", OriginalTitle: "Mayans M.C.", Year: 2018, Season: 5}
	for _, title := range []string{"玛雅帮第五季", "玛雅帮 第5季", "玛雅帮Season 5", "玛雅帮 S05"} {
		if card, ok := mayans.MatchCard(title, "剧集", "2023"); !ok || card.Season != 5 {
			t.Errorf("target season rejected: %q %+v", title, card)
		}
	}
	if card, ok := (HHKanGapQuery{Title: "剧名", Year: 2018, Season: 20}).MatchCard("剧名第二十季", "剧集", "2023"); !ok || card.Season != 20 {
		t.Errorf("Chinese season 20 rejected: %+v", card)
	}
	herding := HHKanGapQuery{Title: "牧神记", Year: 2024, Season: 1}
	for _, tc := range []struct {
		q          HHKanGapQuery
		name, year string
	}{
		{herding, "牧神记", "2003"},
		{herding, "牧神记之延康变法", "2025"},
		{herding, "牧神记年番合集篇", "2024"},
		{mayans, "玛雅帮第四季", "2022"},
		{mayans, "玛雅帮第三季[全10集]", "2021"},
		{mayans, "玛雅帮第五季", "2017"},
		{mayans, "玛雅帮第五季 (2021)", "2023"},
		{mayans, "玛雅帮", "2023"},
	} {
		if card, ok := tc.q.MatchCard(tc.name, "剧集", tc.year); ok {
			t.Errorf("unsafe VOD accepted: %q (%s) %+v", tc.name, tc.year, card)
		}
	}
}

func TestHHKanProductionNamesRejectConflictingEvidence(t *testing.T) {
	for _, tc := range []struct {
		q                HHKanGapQuery
		card, year, name string
	}{
		{HHKanGapQuery{Title: "罚罪2", Season: 1, Year: 2025}, "罚罪2", "2025", "[连载分集] · 罚罪2[第05集].S02.2025"},
		{HHKanGapQuery{Title: "玛雅帮", Season: 5, Year: 2018}, "玛雅帮第五季", "2023", "[第05集] · Unrelated.Show.S05E05.1080p"},
		{HHKanGapQuery{Title: "玛雅帮", Season: 5, Year: 2018}, "玛雅帮第五季", "2023", "[第05集] · Mayans.M.C.S05E05.1080p.WEB.h264-ETHEL"},
		{HHKanGapQuery{Title: "玛雅帮", OriginalTitle: "Mayans M.C.", Season: 5, Year: 2018}, "玛雅帮第五季", "2023", "[第04集] · Mayans.M.C.S05E05.1080p"},
		{HHKanGapQuery{Title: "玛雅帮", OriginalTitle: "Mayans M.C.", Season: 5, Year: 2018}, "玛雅帮第五季", "2023", "Mayans.M.C.S05E05.2022.1080p"},
		{HHKanGapQuery{Title: "牧神记", Season: 1, Year: 2024}, "牧神记", "2024", "牧神记[第76集].2023.S01.2024"},
		{HHKanGapQuery{Title: "牧神记", Season: 1, Year: 2024}, "牧神记", "2024", "牧神记[第76集].S01.S02.2024"},
		{HHKanGapQuery{Title: "牧神记", Season: 1, Year: 2024}, "牧神记", "2024", "牧神记[第76集].2024"},
		{HHKanGapQuery{Title: "牧神记", Season: 1, Year: 2024}, "牧神记", "2024", "牧神记[第76-00集].S01.2024"},
		{HHKanGapQuery{Title: "牧神记", Season: 1, Year: 2024}, "牧神记", "2024", "牧神记.S01E76-E00.2024"},
		{HHKanGapQuery{Title: "牧神记", Season: 1, Year: 2024}, "牧神记", "2024", "牧神记之延康变法[第76集].S01.2024"},
		{HHKanGapQuery{Title: "牧神记", Season: 1, Year: 2024}, "牧神记", "2024", "[全集] · 牧神记[第76集].S01.2024"},
		{HHKanGapQuery{Title: "牧神记", Season: 1, Year: 2024}, "牧神记", "2024", "牧神记[第76集]_sample.S01.2024"},
		{HHKanGapQuery{Title: "牧神记", Season: 1, Year: 2024}, "牧神记", "2024", "牧神记[第76集].S01.2024.[全10集]"},
		{HHKanGapQuery{Title: "牧神记", Season: 1, Year: 2024}, "牧神记", "2024", "牧神记[第76集].S01.2024_Complete"},
		{HHKanGapQuery{Title: "牧神记", Season: 1, Year: 2024}, "牧神记", "2024", "牧神记番外[第76集].S01.2024"},
	} {
		card, ok := tc.q.MatchCard(tc.card, "剧集", tc.year)
		if !ok {
			t.Fatalf("test VOD rejected unexpectedly: %+v", tc)
		}
		if release, ok := card.ParseRelease(tc.name); ok {
			t.Errorf("unsafe release accepted: %q %+v", tc.name, release)
		}
	}

	q := HHKanGapQuery{Title: "牧神记", Season: 1, Year: 2024}
	card, _ := q.MatchCard("牧神记", "剧集", "2024")
	release, ok := card.ParseRelease("牧神记[第76集].S01.2024")
	if !ok {
		t.Fatal("valid release rejected")
	}
	magnet := "magnet:?xt=urn:btih:" + strings.Repeat("f", 40)
	for _, link := range []string{
		magnet + "&dn=" + url.QueryEscape("牧神记[第76集].S02.2024"),
		magnet + "&dn=" + url.QueryEscape("牧神记[第77集].S01.2024"),
		magnet + "&dn=" + url.QueryEscape("牧神记[第76集].S01.2024_sample"),
		magnet + "&dn=" + strings.Repeat("a", 4096),
	} {
		if release.MatchesLinkName(q, link) {
			t.Error("conflicting or oversized magnet passed link verification")
		}
	}
}

func TestHHKanQueryTitleSeasonMustMatch(t *testing.T) {
	for _, title := range []string{"玛雅帮 第五季", "玛雅帮　第五季", "玛雅帮 S00"} {
		t.Run(title, func(t *testing.T) {
			q := HHKanGapQuery{Title: title, OriginalTitle: "Mayans M.C.", Year: 2023, Season: 1}
			for _, vod := range []string{"玛雅帮第一季", "玛雅帮"} {
				if _, ok := q.MatchCard(vod, "剧集", "2023"); ok {
					t.Errorf("conflicting query season accepted VOD %q", vod)
				}
			}
			release := HHKanGapRelease{Season: 1, Episodes: []int{2}, Year: 2023}
			for _, name := range []string{"玛雅帮.S01E02.2023", "Mayans.M.C.S01E02.2023"} {
				if release.MatchesDetail(q, name) {
					t.Errorf("conflicting query season accepted release %q", name)
				}
			}
		})
	}
	q := HHKanGapQuery{Title: "玛雅帮　第五季（2023）", Year: 2023, Season: 5}
	card, ok := q.MatchCard("玛雅帮　第五季（2023）", "剧集", "2023")
	if !ok || card.Season != 5 {
		t.Fatalf("matching full-width season rejected: %+v", card)
	}
	if _, ok := card.ParseRelease("玛雅帮.S05E02.2023"); !ok {
		t.Fatal("matching full-width query rejected the correct release")
	}
}
