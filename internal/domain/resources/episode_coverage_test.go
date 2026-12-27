package resources

import (
	"slices"
	"strings"
	"testing"
)

func TestParseEpisodeCoveragePatterns(t *testing.T) {
	tests := []struct {
		name           string
		text           string
		season         int
		wantEpisodes   []int
		wantFullSeason bool
		wantPartial    bool
		wantOtherOnly  bool
	}{
		{
			name:         "incident_exact_title_zh_range_with_partial_prefix",
			text:         "[连载分集] · 心诉[第 01-04 集][国语配音/中文字幕].Sentencing.S01.2026.1080p.iQIYI.WEB-DL.H264.AAC-DeePTV",
			season:       1,
			wantEpisodes: []int{1, 2, 3, 4},
			wantPartial:  true,
		},
		{
			name:         "bare_cn_range",
			text:         "心诉 01-04集 1080p",
			season:       1,
			wantEpisodes: []int{1, 2, 3, 4},
		},
		{
			name:         "cn_range_tilde_and_second_di",
			text:         "心诉 第01~第04集 4K",
			season:       1,
			wantEpisodes: []int{1, 2, 3, 4},
		},
		{
			name:           "full_count_prefix",
			text:           "心诉 全24集 2160p",
			season:         1,
			wantEpisodes:   seqInts(1, 24),
			wantFullSeason: true,
		},
		{
			name:           "full_count_suffix",
			text:           "心诉 24集全 4K",
			season:         1,
			wantEpisodes:   seqInts(1, 24),
			wantFullSeason: true,
		},
		{
			name:         "updated_to_cn_with_di",
			text:         "心诉 更至第24集 2160p",
			season:       1,
			wantEpisodes: seqInts(1, 24),
		},
		{
			name:         "updated_to_cn_plain",
			text:         "心诉 更新至24集 1080p",
			season:       1,
			wantEpisodes: seqInts(1, 24),
		},
		{
			name:         "updated_to_en",
			text:         "心诉 更新至EP24 2160p",
			season:       1,
			wantEpisodes: seqInts(1, 24),
		},
		{
			name:         "single_cn_episode",
			text:         "心诉 第23集 2160p",
			season:       1,
			wantEpisodes: []int{23},
		},
		{
			name:         "discrete_cn_list",
			text:         "心诉 第23、24集 4K",
			season:       1,
			wantEpisodes: []int{23, 24},
		},
		{
			name:         "discrete_cn_comma_space",
			text:         "心诉 第 23, 24 集 2160p",
			season:       1,
			wantEpisodes: []int{23, 24},
		},
		{
			name:         "en_ep_range",
			text:         "Sentencing.S01.EP01-04.1080p.WEB-DL",
			season:       1,
			wantEpisodes: []int{1, 2, 3, 4},
		},
		{
			name:         "en_s01e23_single",
			text:         "Sentencing.S01E23.2026.2160p.WEB-DL.H265",
			season:       1,
			wantEpisodes: []int{23},
		},
		{
			name:         "en_s01e23_e24_range",
			text:         "Sentencing.S01E23-E24.2026.2160p.WEB-DL",
			season:       1,
			wantEpisodes: []int{23, 24},
		},
		{
			name:         "en_s01e23e24_chained",
			text:         "Sentencing.S01E23E24.2026.2160p.WEB-DL",
			season:       1,
			wantEpisodes: []int{23, 24},
		},
		{
			name:         "en_e23_e24_range",
			text:         "心诉 E23-E24 2160p",
			season:       1,
			wantEpisodes: []int{23, 24},
		},
		{
			name:         "en_e01_e04_range",
			text:         "心诉 [E01-E04] 1080p",
			season:       1,
			wantEpisodes: []int{1, 2, 3, 4},
		},
		{
			name:         "en_discrete_space_separated",
			text:         "心诉 E23 E24 2160p",
			season:       1,
			wantEpisodes: []int{23, 24},
		},
		{
			name:         "en_discrete_comma",
			text:         "心诉 E23,E24 2160p",
			season:       1,
			wantEpisodes: []int{23, 24},
		},
		{
			name:          "wrong_season_isolated",
			text:          "Sentencing.S02E23-E24.2026.2160p",
			season:        1,
			wantEpisodes:  nil,
			wantOtherOnly: true,
		},
		{
			name:        "ambiguous_partial_pack_no_numbers",
			text:        "[连载分集] · 心诉.Sentencing.S01.2026.1080p.WEB-DL",
			season:      1,
			wantPartial: true,
		},
		{
			name:           "generic_full_season_zh",
			text:           "心诉 S01 全集 4K",
			season:         1,
			wantFullSeason: true,
		},
		{
			name:           "generic_full_season_en",
			text:           "Sentencing.S01.Complete.2026.2160p.WEB-DL",
			season:         1,
			wantFullSeason: true,
		},
		{
			name:   "unmarked_season_pack",
			text:   "心诉.Sentencing.S01.2026.1080p.WEB-DL.H264.AAC",
			season: 1,
		},
		// P1-1: Chinese range with 至 / optional start unit must NOT be expanded to 1..N.
		{
			name:         "cn_range_zhi_no_start_unit",
			text:         "心诉 第05至10集 1080p",
			season:       1,
			wantEpisodes: []int{5, 6, 7, 8, 9, 10},
		},
		{
			name:         "cn_range_zhi_spaced",
			text:         "心诉 第 05至10 集 1080p",
			season:       1,
			wantEpisodes: []int{5, 6, 7, 8, 9, 10},
		},
		{
			name:         "cn_range_zhi_23_24_no_downgrade_false_expand",
			text:         "心诉 第23至24集 1080p",
			season:       1,
			wantEpisodes: []int{23, 24},
		},
		{
			name:         "cn_range_start_unit_zhi_second_di",
			text:         "心诉 第23集至第24集 1080p",
			season:       1,
			wantEpisodes: []int{23, 24},
		},
		{
			name:         "cn_range_start_unit_hyphen_second_di",
			text:         "心诉 第23集-第24集 2160p",
			season:       1,
			wantEpisodes: []int{23, 24},
		},
		{
			name:         "bare_cn_range_zhi",
			text:         "心诉 05至10集 1080p",
			season:       1,
			wantEpisodes: []int{5, 6, 7, 8, 9, 10},
		},
		{
			name:         "bare_cn_range_start_unit_hyphen",
			text:         "心诉 23集-24集 1080p",
			season:       1,
			wantEpisodes: []int{23, 24},
		},
		{
			name:         "bare_zhi_after_space",
			text:         "心诉 至第24集 2160p",
			season:       1,
			wantEpisodes: seqInts(1, 24),
		},
		{
			name:         "bare_zhi_after_bracket",
			text:         "心诉[至24集] 2160p",
			season:       1,
			wantEpisodes: seqInts(1, 24),
		},
		{
			name:         "bare_zhi_at_start",
			text:         "至24集 2160p",
			season:       1,
			wantEpisodes: seqInts(1, 24),
		},
		{
			name:         "bare_zhi_blocked_after_digit_invalid_range",
			text:         "心诉 25至10集 1080p",
			season:       1,
			wantEpisodes: nil,
		},
		// P1-1: Cadence / incremental update notes must NOT parse as 1..N.
		{
			name:   "cadence_daily_short",
			text:   "心诉 日更2集 4K",
			season: 1,
		},
		{
			name:   "cadence_weekly_short",
			text:   "心诉 周更2集 4K",
			season: 1,
		},
		{
			name:   "cadence_everyday_short",
			text:   "心诉 每日更2集 4K",
			season: 1,
		},
		{
			name:   "cadence_everynight_short",
			text:   "心诉 每晚更2集 4K",
			season: 1,
		},
		{
			name:   "cadence_consecutive_short",
			text:   "心诉 连更4集 4K",
			season: 1,
		},
		{
			name:   "cadence_extra_short",
			text:   "心诉 加更2集 4K",
			season: 1,
		},
		{
			name:   "cadence_premiere_short",
			text:   "心诉 首更4集 4K",
			season: 1,
		},
		{
			name:   "cadence_single_double_short",
			text:   "心诉 单更1集 双更2集 4K",
			season: 1,
		},
		{
			name:   "cadence_today_update_no_to",
			text:   "心诉 今日更新2集 4K",
			season: 1,
		},
		{
			name:   "cadence_weekly_update_no_to",
			text:   "心诉 每周更新2集 4K",
			season: 1,
		},
		{
			name:   "cadence_eachtime_update_no_to",
			text:   "心诉 每次更新2集 4K",
			season: 1,
		},
		{
			name:   "cadence_daily_update_no_to",
			text:   "心诉 每天更新2集 4K",
			season: 1,
		},
		{
			name:         "standalone_update_without_to_still_parses",
			text:         "心诉 更新24集 4K",
			season:       1,
			wantEpisodes: seqInts(1, 24),
		},
		{
			name:         "standalone_short_geng_still_parses",
			text:         "心诉 更24集 4K",
			season:       1,
			wantEpisodes: seqInts(1, 24),
		},
		{
			name:         "cadence_plus_explicit_updated_to",
			text:         "心诉 每日更2集 更新至24集 4K",
			season:       1,
			wantEpisodes: seqInts(1, 24),
		},
		// P1-2: Cross-season isolation for standalone season markers.
		{
			name:          "cross_season_s02_separated_ep_range",
			text:          "Sentencing.S02.2026.EP23-24.2160p",
			season:        1,
			wantOtherOnly: true,
		},
		{
			name:          "cross_season_s02_cn_range",
			text:          "心诉 S02 第23-24集 2160p",
			season:        1,
			wantOtherOnly: true,
		},
		{
			name:          "cross_season_cn_digit_updated_to",
			text:          "心诉 第2季 更新至24集",
			season:        1,
			wantOtherOnly: true,
		},
		{
			name:          "cross_season_cn_word_full_count",
			text:          "心诉 第二季 全24集",
			season:        1,
			wantOtherOnly: true,
		},
		{
			name:          "cross_season_s02_complete",
			text:          "Sentencing.S02.Complete.2026.2160p",
			season:        1,
			wantOtherOnly: true,
		},
		{
			name:          "cross_season_word_season_2",
			text:          "Sentencing Season 2 EP23-24 2160p",
			season:        1,
			wantOtherOnly: true,
		},
		{
			name:           "multi_season_range_includes_target",
			text:           "Sentencing.S01-S02.Complete.2026.2160p",
			season:         1,
			wantFullSeason: true,
		},
		{
			name:          "multi_season_range_excludes_target",
			text:          "Sentencing.S02-S03.Complete.2026.2160p",
			season:        1,
			wantOtherOnly: true,
		},
		{
			name:         "audio_and_fps_tokens_do_not_trigger_other_season",
			text:         "心诉 第23-24集 2160p DTS5.1 Atmos7.1 DDPlus5.1 FPS60",
			season:       1,
			wantEpisodes: []int{23, 24},
		},
		{
			name:         "cn_word_target_season_matches",
			text:         "心诉 第一季 第23-24集 2160p",
			season:       1,
			wantEpisodes: []int{23, 24},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := ParseEpisodeCoverage(tc.text, tc.season)
			if !slices.Equal(got.Episodes, tc.wantEpisodes) {
				t.Fatalf("Episodes = %v, want %v (cov=%+v)", got.Episodes, tc.wantEpisodes, got)
			}
			if got.IsFullSeason != tc.wantFullSeason {
				t.Fatalf("IsFullSeason = %v, want %v", got.IsFullSeason, tc.wantFullSeason)
			}
			if got.IsPartialIndicator != tc.wantPartial {
				t.Fatalf("IsPartialIndicator = %v, want %v", got.IsPartialIndicator, tc.wantPartial)
			}
			if got.HasOtherSeasonOnly != tc.wantOtherOnly {
				t.Fatalf("HasOtherSeasonOnly = %v, want %v", got.HasOtherSeasonOnly, tc.wantOtherOnly)
			}
		})
	}
}

func TestEvaluateFollowCoverageHardGate(t *testing.T) {
	missing := []int{23, 24}

	// Exact incident title: covers [1..4] -> MUST reject for missing [23, 24].
	incident := ParseEpisodeCoverage("[连载分集] · 心诉[第 01-04 集][国语配音/中文字幕].Sentencing.S01.2026.1080p.iQIYI.WEB-DL.H264.AAC-DeePTV", 1)
	if matched, ok := incident.EvaluateFollowCoverage(missing, 22, false); ok || len(matched) != 0 {
		t.Fatalf("incident partial pack must be rejected, got ok=%v matched=%v", ok, matched)
	}

	// Ambiguous [连载分集] with no episode numbers -> MUST reject even when presentCount=0 or 22.
	ambig := ParseEpisodeCoverage("[连载分集] · 心诉.Sentencing.S01.2026.1080p", 1)
	if _, ok := ambig.EvaluateFollowCoverage(missing, 22, false); ok {
		t.Fatal("ambiguous partial pack must be rejected when presentCount=22")
	}
	if _, ok := ambig.EvaluateFollowCoverage(missing, 0, false); ok {
		t.Fatal("ambiguous partial pack must be rejected when presentCount=0")
	}

	// Unmarked pack with presentCount=22 -> MUST reject.
	unmarked := ParseEpisodeCoverage("心诉.Sentencing.S01.2026.1080p", 1)
	if _, ok := unmarked.EvaluateFollowCoverage(missing, 22, false); ok {
		t.Fatal("unmarked pack without episode proof must be rejected")
	}

	// Generic 全集 without explicit count: rejected while ongoing with presentCount=22, allowed when seriesEnded=true.
	genericFull := ParseEpisodeCoverage("心诉 S01 全集 4K", 1)
	if _, ok := genericFull.EvaluateFollowCoverage(missing, 22, false); ok {
		t.Fatal("generic full-season pack without explicit count must be rejected while series is ongoing and presentCount>0")
	}
	if matched, ok := genericFull.EvaluateFollowCoverage(missing, 22, true); !ok || !slices.Equal(matched, missing) {
		t.Fatalf("generic full-season pack should be accepted when seriesEnded=true, got ok=%v matched=%v", ok, matched)
	}

	// Single episode 第23集 -> accepted with matched=[23] ONLY (not [23, 24]).
	single := ParseEpisodeCoverage("心诉 第23集 2160p", 1)
	if matched, ok := single.EvaluateFollowCoverage(missing, 22, false); !ok || !slices.Equal(matched, []int{23}) {
		t.Fatalf("single E23 should match [23] only, got ok=%v matched=%v", ok, matched)
	}

	// Updated to 24 -> accepted with matched=[23, 24].
	upTo24 := ParseEpisodeCoverage("心诉 更至第24集 2160p", 1)
	if matched, ok := upTo24.EvaluateFollowCoverage(missing, 22, false); !ok || !slices.Equal(matched, []int{23, 24}) {
		t.Fatalf("updated-to-24 should match [23 24], got ok=%v matched=%v", ok, matched)
	}

	// Full 22 episodes -> rejected for missing [23, 24].
	full22 := ParseEpisodeCoverage("心诉 全22集 2160p", 1)
	if _, ok := full22.EvaluateFollowCoverage(missing, 22, false); ok {
		t.Fatal("全22集 must be rejected when missing [23, 24]")
	}
}

func TestHHKanStableSlugAndDowngradeGuard(t *testing.T) {
	hexMag := "magnet:?xt=urn:btih:0123456789ABCDEF0123456789ABCDEF01234567&dn=test"
	s1 := HHKanStableSlug("vod1", "mid1", hexMag, "心诉", "心诉 第23集")
	if s1 != "hhkan:0123456789abcdef0123456789abcdef01234567" {
		t.Fatalf("expected canonical btih slug, got %q", s1)
	}
	if IsInvalidHHKanSlug(s1) {
		t.Fatalf("valid slug flagged invalid: %q", s1)
	}

	s2 := HHKanStableSlug("vod1", "mag-99", "", "心诉", "心诉 第23集")
	if s2 != "hhkan:mid:mag-99" {
		t.Fatalf("expected magnet_id slug, got %q", s2)
	}

	s3 := HHKanStableSlug("vod-77", "0", "", "心诉", "心诉 第01-04集")
	s4 := HHKanStableSlug("vod-77", "0", "", "心诉", "心诉 第23-24集")
	if !strings.HasPrefix(s3, "hhkan:vod:vod-77:") || s3 == s4 || IsInvalidHHKanSlug(s3) {
		t.Fatalf("expected distinct vod-hashed slugs, got %q vs %q", s3, s4)
	}

	s5 := HHKanStableSlug("0", "0", "", "心诉", "心诉 第01-04集")
	s6 := HHKanStableSlug("", "", "", "心诉", "心诉 第23-24集")
	if !strings.HasPrefix(s5, "hhkan:hash:") || s5 == s6 || s5 == "hhkan:0:0" || IsInvalidHHKanSlug(s5) {
		t.Fatalf("expected distinct non-zero hashed slugs, got %q vs %q", s5, s6)
	}
	if !IsInvalidHHKanSlug("hhkan:0:0") || !IsInvalidHHKanSlug("") {
		t.Fatal("hhkan:0:0 and empty string must be classified as invalid")
	}

	// Resolution downgrade guard
	present := seqInts(1, 22)
	heights := make(map[int]int, 22)
	for _, ep := range present {
		heights[ep] = 2160
	}
	fullPack1080 := ParseEpisodeCoverage("心诉 全24集 1080p", 1)
	if !WouldDowngradePresentEpisodes(fullPack1080, ParseResolutionHeight("心诉 全24集 1080p"), present, heights) {
		t.Fatal("1080p E01-E24 pack overlapping 4K E01-E22 must be flagged as downgrade")
	}
	fullPack4K := ParseEpisodeCoverage("心诉 全24集 2160p", 1)
	if WouldDowngradePresentEpisodes(fullPack4K, ParseResolutionHeight("心诉 全24集 2160p"), present, heights) {
		t.Fatal("2160p E01-E24 pack should NOT be flagged as downgrade")
	}
	targeted1080 := ParseEpisodeCoverage("心诉 第23-24集 1080p", 1)
	if WouldDowngradePresentEpisodes(targeted1080, ParseResolutionHeight("心诉 第23-24集 1080p"), present, heights) {
		t.Fatal("1080p targeted E23-E24 with zero overlap with E01-E22 should NOT be flagged as downgrade")
	}
}

func seqInts(start, end int) []int {
	out := make([]int, 0, end-start+1)
	for i := start; i <= end; i++ {
		out = append(out, i)
	}
	return out
}
