package resources

import (
	"net/url"
	"slices"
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
		card, _ := q.MatchCard(HHKanCardMetadata{Title: "剧名", Type: "剧集", Year: "2020"})
		if release, ok := card.ParseRelease(name); ok {
			t.Errorf("unsafe episode match for %q: %+v", name, release)
		}
	}
	for _, title := range []string{"Examples", "Moviegoer", "Specialist", "Completeness"} {
		q := HHKanGapQuery{Title: title, Year: 2020, Season: 1}
		card, match := q.MatchCard(HHKanCardMetadata{Title: title, Type: "剧集", Year: "2020"})
		if match != HHKanCardMatched {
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
			card, match := q.MatchCard(HHKanCardMetadata{Title: tc.card, Type: "剧集", Year: tc.cardYear})
			if match != HHKanCardMatched {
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
		if card, match := mayans.MatchCard(HHKanCardMetadata{Title: title, Type: "剧集", Year: "2023"}); match != HHKanCardMatched || card.Season != 5 {
			t.Errorf("target season rejected: %q %+v", title, card)
		}
	}
	if card, match := (HHKanGapQuery{Title: "剧名", Year: 2018, Season: 20}).MatchCard(HHKanCardMetadata{Title: "剧名第二十季", Type: "剧集", Year: "2023"}); match != HHKanCardMatched || card.Season != 20 {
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
		if card, match := tc.q.MatchCard(HHKanCardMetadata{Title: tc.name, Type: "剧集", Year: tc.year}); match == HHKanCardMatched {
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
		card, match := tc.q.MatchCard(HHKanCardMetadata{Title: tc.card, Type: "剧集", Year: tc.year})
		if match != HHKanCardMatched {
			t.Fatalf("test VOD rejected unexpectedly: %+v", tc)
		}
		if release, ok := card.ParseRelease(tc.name); ok {
			t.Errorf("unsafe release accepted: %q %+v", tc.name, release)
		}
	}

	q := HHKanGapQuery{Title: "牧神记", Season: 1, Year: 2024}
	card, _ := q.MatchCard(HHKanCardMetadata{Title: "牧神记", Type: "剧集", Year: "2024"})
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
				if _, match := q.MatchCard(HHKanCardMetadata{Title: vod, Type: "剧集", Year: "2023"}); match == HHKanCardMatched {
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
	card, match := q.MatchCard(HHKanCardMetadata{Title: "玛雅帮　第五季（2023）", Type: "剧集", Year: "2023"})
	if match != HHKanCardMatched || card.Season != 5 {
		t.Fatalf("matching full-width season rejected: %+v", card)
	}
	if _, ok := card.ParseRelease("玛雅帮.S05E02.2023"); !ok {
		t.Fatal("matching full-width query rejected the correct release")
	}
}

func TestHHKanCardsWithoutTypeUseProductionEvidence(t *testing.T) {
	for _, tc := range []struct {
		query HHKanGapQuery
		meta  HHKanCardMetadata
		want  HHKanCardMatch
	}{
		{
			HHKanGapQuery{Title: "玛雅帮", OriginalTitle: "Mayans M C", Year: 2018, Season: 5},
			HHKanCardMetadata{Title: "玛雅帮第五季", Type: "", Year: "2023", Episodes: "第1集",
				Texts: []string{"剧情", "惊悚", "犯罪", "玛雅帮第五季", "2023", "美国", "第1集"}},
			HHKanCardMatched,
		},
		{
			HHKanGapQuery{Title: "牧神记", Year: 2024, Season: 1},
			HHKanCardMetadata{Title: "牧神记", Type: "", Year: "2024", Episodes: "更新至114集",
				Texts: []string{"动画", "奇幻", "冒险", "牧神记", "2024", "中国大陆", "更新至114集"}},
			HHKanCardMatched,
		},
		{
			HHKanGapQuery{Title: "罚罪2", Year: 2025, Season: 1},
			HHKanCardMetadata{Title: "罚罪2", Type: "", Year: "2025", Episodes: "更新至第40集完结",
				Texts: []string{"国产剧", "罚罪2", "2025", "中国大陆", "更新至第40集完结"}},
			HHKanCardMatched,
		},
		{
			HHKanGapQuery{Title: "战犬帮", Year: 2025, Season: 1},
			HHKanCardMetadata{Title: "战犬帮", Type: "", Year: "2025",
				Texts: []string{"动作", "动作片", "战犬帮", "2025", "美国", "正片"}},
			HHKanCardSkippedType,
		},
		{
			HHKanGapQuery{Title: "挽救计划", Year: 2026, Season: 1},
			HHKanCardMetadata{Title: "挽救计划", Type: "", Year: "2026",
				Texts: []string{"剧情", "惊悚", "科幻", "挽救计划", "2026", "美国", "正片"}},
			HHKanCardSkippedType,
		},
		{
			HHKanGapQuery{Title: "挽救计划", Year: 2026, Season: 1},
			HHKanCardMetadata{Title: "挽救计划", Type: "", Year: "2026", Episodes: "更新至高清",
				Texts: []string{"剧情", "惊悚", "科幻", "挽救计划", "2026", "美国"}},
			HHKanCardSkippedType,
		},
		{
			HHKanGapQuery{Title: "挽救计划", Year: 2026, Season: 1},
			HHKanCardMetadata{Title: "挽救计划", Type: "", Year: "2026", Episodes: "正片"},
			HHKanCardSkippedType,
		},
		{
			HHKanGapQuery{Title: "罚罪2", Year: 2025, Season: 1},
			HHKanCardMetadata{Title: "罚罪2", Type: "", Year: "2025", Episodes: "正片", Texts: []string{"国产剧"}},
			HHKanCardMatched,
		},
		{
			HHKanGapQuery{Title: "罚罪2", Year: 2025, Season: 1},
			HHKanCardMetadata{Title: "罚罪2", Type: "", Year: "2025"},
			HHKanCardMatched,
		},
	} {
		if _, got := tc.query.MatchCard(tc.meta); got != tc.want {
			t.Errorf("card %+v: match=%v, want %v", tc.meta, got, tc.want)
		}
	}
}

func TestHHKanExplicitNonSeriesTypesOverrideEpisodeEvidence(t *testing.T) {
	q := HHKanGapQuery{Title: "剧名", Year: 2025, Season: 1}
	for _, mediaType := range []string{
		"电影", "movie", "film", "动作片", "剧情片", "喜剧片", "科幻片", "恐怖片", "爱情片", "战争片",
		"动画片", "纪录片", "微电影", "短片", "福利", "伦理",
	} {
		meta := HHKanCardMetadata{Title: "剧名", Year: "2025", Type: mediaType, Episodes: "第1集"}
		if _, got := q.MatchCard(meta); got != HHKanCardSkippedType {
			t.Errorf("allowed explicit non-series type %q", mediaType)
		}
	}
}

func TestHHKanGenreDoesNotOverrideFilmStatus(t *testing.T) {
	q := HHKanGapQuery{Title: "同名作品", Year: 2025, Season: 1}
	for _, genre := range []string{"动画", "动漫", "综艺"} {
		for _, tc := range []struct {
			meta HHKanCardMetadata
			want HHKanCardMatch
		}{
			{HHKanCardMetadata{Texts: []string{genre, "奇幻", "正片"}}, HHKanCardSkippedType},
			{HHKanCardMetadata{Type: genre, Texts: []string{genre, "正片"}}, HHKanCardSkippedType},
			{HHKanCardMetadata{Episodes: "更新至高清", Texts: []string{genre}}, HHKanCardSkippedType},
			{HHKanCardMetadata{Type: genre, SourceType: genre, Episodes: "更新至高清"}, HHKanCardSkippedType},
			{HHKanCardMetadata{Type: genre, SourceType: genre}, HHKanCardMatched},
			{HHKanCardMetadata{Type: genre, SourceType: "电视剧", Texts: []string{"正片"}}, HHKanCardMatched},
			{HHKanCardMetadata{Texts: []string{genre, "正片", "更新至11集"}}, HHKanCardMatched},
			{HHKanCardMetadata{Texts: []string{genre, "正片", "已完结"}}, HHKanCardMatched},
		} {
			tc.meta.Title, tc.meta.Year = q.Title, "2025"
			if _, got := q.MatchCard(tc.meta); got != tc.want {
				t.Errorf("metadata %+v: got %v, want %v", tc.meta, got, tc.want)
			}
		}
	}
}

func TestHHKanSeriesAndFilmSubcategories(t *testing.T) {
	q := HHKanGapQuery{Title: "同名作品", Year: 2025, Season: 1}
	for _, category := range []string{"欧美剧", "港剧", "台剧", "泰剧", "海外剧"} {
		for _, meta := range []HHKanCardMetadata{
			{Type: category, SourceType: category},
			{Texts: []string{category, "正片"}},
		} {
			meta.Title, meta.Year = q.Title, "2025"
			if _, got := q.MatchCard(meta); got != HHKanCardMatched {
				t.Errorf("rejected episodic metadata %+v: %v", meta, got)
			}
		}
	}
	for _, category := range []string{"悬疑片", "惊悚片", "犯罪片", "奇幻片", "冒险片"} {
		for _, meta := range []HHKanCardMetadata{
			{Type: category},
			{Type: "剧集", SourceType: category},
			{Texts: []string{category}},
		} {
			meta.Title, meta.Year, meta.Episodes = q.Title, "2025", "第1集"
			if _, got := q.MatchCard(meta); got != HHKanCardSkippedType {
				t.Errorf("accepted film metadata %+v: %v", meta, got)
			}
		}
	}
}

func TestHHKanSourceTypeRequiresKnownEpisodicCategory(t *testing.T) {
	q := HHKanGapQuery{Title: "同名作品", Year: 2025, Season: 1}
	for _, sourceType := range []string{"电影", "短片", "舞台剧", "未知分类", "第1集"} {
		meta := HHKanCardMetadata{Title: q.Title, Year: "2025", Type: "剧集", SourceType: sourceType, Episodes: "第1集"}
		if _, got := q.MatchCard(meta); got != HHKanCardSkippedType {
			t.Errorf("accepted non-series source type %q: %v", sourceType, got)
		}
	}
}

func TestHHKanPublisherPrefixInLinkNames(t *testing.T) {
	const publisher = "【高清剧集网发布 www.BPHDTV.com】"
	const body = "牧神记.年番1[第76集][国语配音+中文字幕].Tales.of.Herding.Gods.S01.2024.1080p.WEB-DL.H264.AAC-BlackTV"
	const dn = publisher + body
	q := HHKanGapQuery{Title: "牧神记", Year: 2024, Season: 1}
	card, match := q.MatchCard(HHKanCardMetadata{Title: "牧神记", Type: "动漫", Year: "2024"})
	if match != HHKanCardMatched {
		t.Fatalf("valid card rejected: %v", match)
	}
	release, ok := card.ParseRelease(dn)
	if !ok || release.Season != 1 || !slices.Equal(release.Episodes, []int{76}) {
		t.Fatalf("valid publisher prefix prevented episode match: %+v", release)
	}

	magnet := "magnet:?xt=urn:btih:" + strings.Repeat("f", 40) + "&dn="
	for _, name := range []string{dn, "[www.example.com]" + body, "[高清影视之家发布 www.example.com]" + body,
		"【高清影视之家发布】" + body, "【字幕库字幕组】" + body} {
		if !release.MatchesLinkName(q, magnet+url.QueryEscape(name)) {
			t.Errorf("valid publisher link name rejected: %q", name)
		}
		ed2k := "ed2k://|file|" + url.PathEscape(name) + "|512|" + strings.Repeat("a", 32) + "|/"
		if !release.MatchesLinkName(q, ed2k) {
			t.Errorf("valid publisher ED2K name rejected: %q", name)
		}
	}

	for _, name := range []string{
		strings.Replace(dn, "牧神记", "另一剧", 1),
		strings.Replace(dn, ".S01.", ".S02.", 1),
		dn + ".sample",
		dn + ".样片",
		dn + ".全10集",
		strings.Replace(dn, "第76集", "第77集", 1),
		publisher + "[全集] · " + body,
		publisher + "[第75集] · " + body,
		publisher + "S01E76.mkv",
		"【第76集发布 www.BPHDTV.com】" + body,
		"【全10集发布 www.BPHDTV.com】" + body,
		"【样片发布 www.BPHDTV.com】" + body,
		"【S02E76发布 www.BPHDTV.com】" + body,
		"【某影视站】" + body,
		"[【www.BPHDTV.com]" + body,
		"另一剧" + dn,
	} {
		if release.MatchesLinkName(q, magnet+url.QueryEscape(name)) {
			t.Errorf("unsafe publisher link name accepted: %q", name)
		}
	}
}
