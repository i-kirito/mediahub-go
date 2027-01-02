package resources

import (
	"testing"
	"time"
)

func TestValidateHHKanCandidate_NegativeProductionMismatches(t *testing.T) {
	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)

	cases := []struct {
		name   string
		target HHKanMatchTarget
		cand   HHKanMatchCandidate
	}{
		{
			name:   "hot_wheels_vs_little_foxes_1941",
			target: HHKanMatchTarget{Title: "HOT WHEELS 竞速赛！霸王龙来袭", MediaType: "movie", TMDBID: 1001, Year: 2026, Now: now},
			cand:   HHKanMatchCandidate{Title: "小狐狸 The.Little.Foxes.1941", Filename: "小狐狸 The.Little.Foxes.1941", CardYear: "1941"},
		},
		{
			name:   "recep_ivedik_8_vs_pope_francis_2018",
			target: HHKanMatchTarget{Title: "Recep İvedik 8 - Bölüm 1: Veresiye", MediaType: "movie", TMDBID: 1002, Year: 2026, Now: now},
			cand:   HHKanMatchCandidate{Title: "教皇方济各言出必行的人 2018", Filename: "教皇方济各言出必行的人 2018", CardYear: "2018"},
		},
		{
			name:   "jin_zhe_movie_vs_tv_s02",
			target: HHKanMatchTarget{Title: "金哲", MediaType: "movie", TMDBID: 1003, Year: 2026, Now: now},
			cand:   HHKanMatchCandidate{Title: "[连载分集] 大王别慌张2 S02", Filename: "[连载分集] 大王别慌张2 S02", CardType: "剧集"},
		},
		{
			name:   "langya_xingdong_movie_vs_nirvana_in_fire_pack",
			target: HHKanMatchTarget{Title: "狼牙行动", MediaType: "movie", TMDBID: 1004, Year: 2026, Now: now},
			cand:   HHKanMatchCandidate{Title: "[全集打包] 琅琊榜 S01 [全54集]", Filename: "[全集打包] 琅琊榜 S01 [全54集]", CardType: "剧集"},
		},
		{
			name:   "yeye_nainai_movie_vs_old_couple_tv",
			target: HHKanMatchTarget{Title: "爷爷奶奶那些事", MediaType: "movie", TMDBID: 1005, Year: 2026, Now: now},
			cand:   HHKanMatchCandidate{Title: "[全集] 老夫老妻重返青春 S01 [全11集]", Filename: "[全集] 老夫老妻重返青春 S01 [全11集]", CardType: "剧集"},
		},
		{
			name:   "hui_erduo_movie_vs_kaguya_s01",
			target: HHKanMatchTarget{Title: "灰耳朵也是勇士", MediaType: "movie", TMDBID: 1006, Year: 2026, Now: now},
			cand:   HHKanMatchCandidate{Title: "辉夜大小姐想让我告白 第一季 S01 [全12集]", Filename: "辉夜大小姐想让我告白 第一季 S01 [全12集]", CardType: "动漫"},
		},
		{
			name:   "wode_shenhou_movie_vs_terrius_tv",
			target: HHKanMatchTarget{Title: "我的身后是祖国", MediaType: "movie", TMDBID: 1007, Year: 2026, Now: now},
			cand:   HHKanMatchCandidate{Title: "[全集] 我背后的陶斯 S01 [全32集]", Filename: "[全集] 我背后的陶斯 S01 [全32集]", CardType: "剧集"},
		},
		{
			name:   "sanxingdui_movie_vs_village_tv",
			target: HHKanMatchTarget{Title: "三星堆：未来往事", MediaType: "movie", TMDBID: 1008, Year: 2026, Now: now},
			cand:   HHKanMatchCandidate{Title: "[全集打包] 三星堆里有个村 S01 [全8集]", Filename: "[全集打包] 三星堆里有个村 S01 [全8集]", CardType: "剧集"},
		},
		{
			name:   "beekeeper_2_2027_vs_2024_unreleased_and_sequel",
			target: HHKanMatchTarget{Title: "养蜂人2", MediaType: "movie", TMDBID: 1009, Year: 2027, Now: now},
			cand:   HHKanMatchCandidate{Title: "养蜂人 2024", Filename: "养蜂人 2024", CardYear: "2024", CardType: "电影"},
		},
		{
			name:   "beekeeper_2_same_year_vs_beekeeper_1",
			target: HHKanMatchTarget{Title: "养蜂人2", MediaType: "movie", TMDBID: 1009, Year: 2026, Now: now},
			cand:   HHKanMatchCandidate{Title: "养蜂人 2026", Filename: "养蜂人 2026", CardYear: "2026", CardType: "电影"},
		},
		{
			name:   "ice_age_6_2027_vs_2002",
			target: HHKanMatchTarget{Title: "冰川时代6：熔岩危机", MediaType: "movie", TMDBID: 1010, Year: 2027, Now: now},
			cand:   HHKanMatchCandidate{Title: "冰川时代 2002", Filename: "冰川时代 2002", CardYear: "2002", CardType: "电影"},
		},
		{
			name:   "jumanji_3_vs_jumanji_2_2019",
			target: HHKanMatchTarget{Title: "勇敢者游戏3：失控世界", MediaType: "movie", TMDBID: 1011, Year: 2026, Now: now},
			cand:   HHKanMatchCandidate{Title: "勇敢者游戏2再战巅峰 2019", Filename: "勇敢者游戏2再战巅峰 2019", CardYear: "2019", CardType: "电影"},
		},
		{
			name:   "haunted_uni_4_vs_original_2009",
			target: HHKanMatchTarget{Title: "猛鬼大学4", MediaType: "movie", TMDBID: 1012, Year: 2026, Now: now},
			cand:   HHKanMatchCandidate{Title: "猛鬼大学 2009", Filename: "猛鬼大学 2009", CardYear: "2009", CardType: "电影"},
		},
		{
			name:   "ai_2026_vs_ai_2001",
			target: HHKanMatchTarget{Title: "人工智能", MediaType: "movie", TMDBID: 1013, Year: 2026, Now: now},
			cand:   HHKanMatchCandidate{Title: "人工智能 2001", Filename: "人工智能 2001", CardYear: "2001", CardType: "电影"},
		},
		{
			name:   "opening_night_2026_vs_1977",
			target: HHKanMatchTarget{Title: "首演", MediaType: "movie", TMDBID: 1014, Year: 2026, Now: now},
			cand:   HHKanMatchCandidate{Title: "首演之夜 1977", Filename: "首演之夜 1977", CardYear: "1977", CardType: "电影"},
		},
		{
			name:   "werewolf_curse_2026_vs_wolf_man_1941",
			target: HHKanMatchTarget{Title: "狼人魔咒", MediaType: "movie", TMDBID: 1015, Year: 2026, Now: now},
			cand:   HHKanMatchCandidate{Title: "狼人 1941", Filename: "狼人 1941", CardYear: "1941", CardType: "电影"},
		},
		{
			name:   "mayday_5525_vs_life_2019",
			target: HHKanMatchTarget{Title: "五月天5525大电影：昨日重现", MediaType: "movie", TMDBID: 1016, Year: 2026, Now: now},
			cand:   HHKanMatchCandidate{Title: "五月天人生无限公司 2019", Filename: "五月天人生无限公司 2019", CardYear: "2019", CardType: "电影"},
		},
		{
			name:   "acid_2020_vs_wings_2017",
			target: HHKanMatchTarget{Title: "Acid", MediaType: "movie", TMDBID: 1017, Year: 2020, Now: now},
			cand:   HHKanMatchCandidate{Title: "疯癫之翼 2017", Filename: "疯癫之翼 2017", CardYear: "2017", CardType: "电影"},
		},
		{
			name:   "you_me_us_2018_vs_2026",
			target: HHKanMatchTarget{Title: "You. Me. Us?", MediaType: "movie", TMDBID: 1018, Year: 2018, Now: now},
			cand:   HHKanMatchCandidate{Title: "你我对抗全世界 2026", Filename: "你我对抗全世界 2026", CardYear: "2026", CardType: "电影"},
		},
		{
			name:   "dont_trust_upstairs_vs_too_beautiful_to_lie",
			target: HHKanMatchTarget{Title: "别相信楼上的夫妻", MediaType: "movie", TMDBID: 1019, Year: 2026, Now: now},
			cand:   HHKanMatchCandidate{Title: "请别相信她 2004", Filename: "请别相信她 2004", CardYear: "2004", CardType: "电影"},
		},
		{
			name:   "naiyi_diary_vs_exchange_diary",
			target: HHKanMatchTarget{Title: "奈义日记", MediaType: "movie", TMDBID: 1020, Year: 2026, Now: now},
			cand:   HHKanMatchCandidate{Title: "我们的交换日记 2013", Filename: "我们的交换日记 2013", CardYear: "2013", CardType: "电影"},
		},
		{
			name:   "mustang_nine_vs_mustang_2015",
			target: HHKanMatchTarget{Title: "野马九号", MediaType: "movie", TMDBID: 1021, Year: 2026, Now: now},
			cand:   HHKanMatchCandidate{Title: "野马 2015", Filename: "野马 2015", CardYear: "2015", CardType: "电影"},
		},
		{
			name:   "girls_und_panzer_act1_vs_das_finale_4",
			target: HHKanMatchTarget{Title: "少女与战车 lovelove大作战！ 第1幕", MediaType: "movie", TMDBID: 1022, Year: 2025, Now: now},
			cand:   HHKanMatchCandidate{Title: "少女与战车最终章第4话 2023", Filename: "少女与战车最终章第4话 2023", CardYear: "2023", CardType: "电影"},
		},
		{
			name:   "catch_teenieping_movie_vs_series",
			target: HHKanMatchTarget{Title: "奇妙萌可之鲸鱼宝石传说", MediaType: "movie", TMDBID: 1023, Year: 2026, Now: now},
			cand:   HHKanMatchCandidate{Title: "[连载分集] 奇妙萌可之奇迹公主 [第01-26集]", Filename: "[连载分集] 奇妙萌可之奇迹公主 [第01-26集]", CardType: "动漫"},
		},
		{
			name:   "brave_gus_s3_vs_after_braveheart_2015",
			target: HHKanMatchTarget{Title: "勇敢的格斯", MediaType: "tv", TMDBID: 1024, Year: 2021, Season: 3, Now: now},
			cand:   HHKanMatchCandidate{Title: "勇敢的心后传 · [第01集] · After.Braveheart.2015", Filename: "勇敢的心后传 · [第01集] · After.Braveheart.2015", CardType: "剧集", CardYear: "2015"},
		},
		{
			name:   "esref_teke_s1_vs_half_man",
			target: HHKanMatchTarget{Title: "埃什夫·泰克", MediaType: "tv", TMDBID: 1025, Year: 2026, Season: 1, Now: now},
			cand:   HHKanMatchCandidate{Title: "[连载分集] 半个男人 [第02/03集]", Filename: "[连载分集] 半个男人 [第02/03集]", CardType: "剧集"},
		},
		{
			name:   "sin_tetas_s4_vs_kotatsu_no_nai_ie",
			target: HHKanMatchTarget{Title: "没有胸就没有天堂", MediaType: "tv", TMDBID: 1026, Year: 2016, Season: 4, Now: now},
			cand:   HHKanMatchCandidate{Title: "没有被炉的家 · [第01集]", Filename: "没有被炉的家 · [第01集]", CardType: "剧集"},
		},
		{
			name:   "canglan_legacy_s1_vs_canglanjue_2",
			target: HHKanMatchTarget{Title: "苍蓝传承 威尔什&榭达", MediaType: "tv", TMDBID: 1027, Year: 2026, Season: 1, Now: now},
			cand:   HHKanMatchCandidate{Title: "苍兰诀2影三界篇 [第01-03集]", Filename: "苍兰诀2影三界篇 [第01-03集]", CardType: "动漫"},
		},
		{
			name:   "little_shark_s2_vs_short_drama_want_to_go_2026",
			target: HHKanMatchTarget{Title: "小鲨鱼去郊游 第二季", MediaType: "tv", TMDBID: 1028, Year: 2026, Season: 1, Now: now},
			cand:   HHKanMatchCandidate{Title: "[全集打包] 想去你的2026[短剧][全21集]", Filename: "[全集打包] 想去你的2026[短剧][全21集]", CardType: "短剧"},
		},
		{
			name:   "dao_ji_shi_quoted_vs_countdown",
			target: HHKanMatchTarget{Title: "倒“忌”时", MediaType: "movie", TMDBID: 1029, Year: 2026, Now: now},
			cand:   HHKanMatchCandidate{Title: "倒计时 2026", Filename: "倒计时 2026", CardYear: "2026", CardType: "电影"},
		},
		{
			name:   "unreleased_premiere_date_in_future",
			target: HHKanMatchTarget{Title: "猛鬼乐园", MediaType: "movie", TMDBID: 1030, Year: 2026, PremiereDate: "2026-09-01", Now: now},
			cand:   HHKanMatchCandidate{Title: "猛鬼乐园.2026.1080p.WEB-DL", Filename: "猛鬼乐园.2026.1080p.WEB-DL", CardYear: "2026", CardType: "电影"},
		},
		{
			name:   "tv_rejects_pure_movie_without_episode_signals",
			target: HHKanMatchTarget{Title: "听银", MediaType: "tv", TMDBID: 1031, Year: 2026, Season: 1, Now: now},
			cand:   HHKanMatchCandidate{Title: "听银 2026 1080p BluRay", Filename: "听银.2026.1080p.BluRay.mkv", CardYear: "2026", CardType: "电影"},
		},
		{
			name:   "short_drama_without_tmdb_rejected",
			target: HHKanMatchTarget{Title: "不羡鸳鸯只羡仙", MediaType: "tv", TMDBID: 0, Year: 2026, Season: 1, Now: now},
			cand:   HHKanMatchCandidate{Title: "[连载分集] · 不羡鸳鸯只羡仙[短剧][第06-08集][国语音轨/简繁英字幕].2026.2160p.WEB-DL.DDP5.1.H265.HDR-MiniTV", Filename: "[连载分集] · 不羡鸳鸯只羡仙[短剧][第06-08集][国语音轨/简繁英字幕].2026.2160p.WEB-DL.DDP5.1.H265.HDR-MiniTV", CardType: "短剧", CardYear: "2026"},
		},
		{
			name:   "micro_short_drama_without_tmdb_rejected",
			target: HHKanMatchTarget{Title: "示例微短剧", MediaType: "tv", TMDBID: 0, Year: 2026, Season: 1, Now: now},
			cand:   HHKanMatchCandidate{Title: "示例微短剧[微短剧][全10集].2026.1080p", Filename: "示例微短剧[微短剧][全10集].2026.1080p"},
		},
		{
			name:   "ai_manju_without_tmdb_rejected",
			target: HHKanMatchTarget{Title: "示例漫剧", MediaType: "tv", TMDBID: 0, Year: 2026, Season: 1, Now: now},
			cand:   HHKanMatchCandidate{Title: "示例漫剧[AI漫剧][全12集].2026.1080p", Filename: "示例漫剧[AI漫剧][全12集].2026.1080p"},
		},
		{
			name:   "movie_rejects_short_drama_even_with_tmdb",
			target: HHKanMatchTarget{Title: "不羡鸳鸯只羡仙", MediaType: "movie", TMDBID: 347120, Year: 2026, Now: now},
			cand:   HHKanMatchCandidate{Title: "[连载分集] · 不羡鸳鸯只羡仙[短剧][第06-08集].2026.2160p", Filename: "[连载分集] · 不羡鸳鸯只羡仙[短剧][第06-08集].2026.2160p", CardType: "短剧", CardYear: "2026"},
		},
		{
			name:   "card_matches_but_filename_is_conflicting_same_script",
			target: HHKanMatchTarget{Title: "听银", MediaType: "tv", TMDBID: 1032, Year: 2026, Season: 1, Now: now},
			cand:   HHKanMatchCandidate{CardTitle: "听银", CardType: "剧集", CardYear: "2026", Title: "听银 · 琅琊榜[全54集].2026.1080p", Filename: "琅琊榜[全54集].2026.1080p"},
		},
		{
			name:   "same_year_movie_sequel_mismatch_roman_numeral",
			target: HHKanMatchTarget{Title: "沙丘 II", MediaType: "movie", TMDBID: 1033, Year: 2026, Now: now},
			cand:   HHKanMatchCandidate{Title: "沙丘 2026 1080p", Filename: "沙丘.2026.1080p.mkv", CardYear: "2026", CardType: "电影"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := ValidateHHKanCandidate(tc.target, tc.cand)
			if res.Matched {
				t.Fatalf("expected mismatch to be rejected, but passed: target=%+v cand=%+v", tc.target, tc.cand)
			}
			if res.Reason == "" {
				t.Fatalf("expected non-empty reject reason")
			}
		})
	}
}

func TestValidateHHKanCandidate_PositiveProductionRegressions(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

	cases := []struct {
		name   string
		target HHKanMatchTarget
		cand   HHKanMatchCandidate
	}{
		{
			name:   "daxia_shoumu_ren",
			target: HHKanMatchTarget{Title: "大夏守墓人", MediaType: "tv", TMDBID: 2001, Year: 2026, Season: 1, Now: now},
			cand:   HHKanMatchCandidate{CardTitle: "大夏守墓人", CardType: "剧集", CardYear: "2026", Title: "[连载分集] · 大夏守墓人[第16-26集][国语音轨/简繁英字幕].The.Guardian.of.Daxia.S01.2026.1080p.WEB-DL.AAC.H264-MiniTV", Filename: "[连载分集] · 大夏守墓人[第16-26集][国语音轨/简繁英字幕].The.Guardian.of.Daxia.S01.2026.1080p.WEB-DL.AAC.H264-MiniTV"},
		},
		{
			name:   "menggui_leyuan_movie",
			target: HHKanMatchTarget{Title: "猛鬼乐园", MediaType: "movie", TMDBID: 2002, Year: 2026, Now: now},
			cand:   HHKanMatchCandidate{CardTitle: "猛鬼乐园", CardType: "电影", CardYear: "2026", Title: "猛鬼乐园[简繁英字幕].Kijsada.Paradise.2026.1080p.NF.WEB-DL.DDP.5.1.H.264-DreamHD", Filename: "猛鬼乐园[简繁英字幕].Kijsada.Paradise.2026.1080p.NF.WEB-DL.DDP.5.1.H.264-DreamHD"},
		},
		{
			name:   "nocturne_bilingual_card_and_filename",
			target: HHKanMatchTarget{Title: "夜行杀机", OriginalTitle: "Nocturne", MediaType: "tv", TMDBID: 2003, Year: 2026, Season: 1, Now: now},
			cand:   HHKanMatchCandidate{CardTitle: "夜曲", CardType: "剧集", CardYear: "2026", Title: "夜曲 · [连载分集] · 夜曲[杜比视界版本][第08集][简繁英字幕].Nocturne.S01.2160p.Apple.TV/.WEB-DL.DDP.5.1.Atmos.DV.H.265-BlackTV", Filename: "[连载分集] · 夜曲[杜比视界版本][第08集][简繁英字幕].Nocturne.S01.2160p.Apple.TV/.WEB-DL.DDP.5.1.Atmos.DV.H.265-BlackTV"},
		},
		{
			name:   "lego_ninjago_dragons_rising_s4_omits_season_in_bt",
			target: HHKanMatchTarget{Title: "乐高幻影忍者：神龙崛起", MediaType: "tv", TMDBID: 2004, Year: 2023, Season: 4, Now: now},
			cand:   HHKanMatchCandidate{CardTitle: "乐高幻影忍者神龙崛起", CardType: "动漫", CardEpisodes: "全10集", CardYear: "2026", Title: "乐高幻影忍者神龙崛起 · [全集] · 乐高幻影忍者：神龙崛起[全10集][国英多音轨+简繁英字幕].1080p.NF.WEB-DL.DDP5.1.H264-LelveTV", Filename: "乐高幻影忍者神龙崛起 · [全集] · 乐高幻影忍者：神龙崛起[全10集][国英多音轨+简繁英字幕].1080p.NF.WEB-DL.DDP5.1.H264-LelveTV"},
		},
		{
			name:   "buxian_yuanyang_short_drama_with_tmdb_allowed",
			target: HHKanMatchTarget{Title: "不羡鸳鸯只羡仙", MediaType: "tv", TMDBID: 347120, Year: 2026, Season: 1, Now: now},
			cand:   HHKanMatchCandidate{CardTitle: "不羡鸳鸯只羡仙", CardType: "短剧", CardYear: "2026", Title: "[连载分集] · 不羡鸳鸯只羡仙[短剧][第06-08集][国语音轨/简繁英字幕].2026.2160p.WEB-DL.DDP5.1.H265.HDR-MiniTV", Filename: "[连载分集] · 不羡鸳鸯只羡仙[短剧][第06-08集][国语音轨/简繁英字幕].2026.2160p.WEB-DL.DDP5.1.H265.HDR-MiniTV"},
		},
		{
			name:   "campus_drivers",
			target: HHKanMatchTarget{Title: "校园接送恋曲", OriginalTitle: "Campus Drivers", MediaType: "tv", TMDBID: 2005, Year: 2026, Season: 1, Now: now},
			cand:   HHKanMatchCandidate{CardTitle: "校园接送恋曲", CardType: "剧集", CardYear: "2026", Title: "[全集打包] · 校园接送恋曲[杜比视界版本][全6集][简繁英字幕].Campus.Drivers.S01.2160p.AMZN.WEB-DL.DDP.5.1.DV.H.265-BlackTV", Filename: "[全集打包] · 校园接送恋曲[杜比视界版本][全6集][简繁英字幕].Campus.Drivers.S01.2160p.AMZN.WEB-DL.DDP.5.1.DV.H.265-BlackTV"},
		},
		{
			name:   "honey",
			target: HHKanMatchTarget{Title: "蜜谍", OriginalTitle: "Honey", MediaType: "tv", TMDBID: 2006, Year: 2026, Season: 1, Now: now},
			cand:   HHKanMatchCandidate{CardTitle: "蜜谍", CardType: "剧集", CardYear: "2026", Title: "[连载分集] · 蜜谍[第01-03集].Honey.S01.2160p.iP.WEB-DL.AAC2.0.HLG.H.265-BlackTV", Filename: "[连载分集] · 蜜谍[第01-03集].Honey.S01.2160p.iP.WEB-DL.AAC2.0.HLG.H.265-BlackTV"},
		},
		{
			name:   "nine_to_six_korean_original",
			target: HHKanMatchTarget{Title: "朝九晚六", OriginalTitle: "나인 투 식스", MediaType: "tv", TMDBID: 2007, Year: 2026, Season: 1, Now: now},
			cand:   HHKanMatchCandidate{CardTitle: "朝九晚六", CardType: "剧集", CardYear: "2026", Title: "[连载分集] · 朝九晚六[第09集][简繁英字幕].Nine.to.Six.S01.1080p.AMZN.WEB-DL.DDP.2.0.H.264-BlackTV", Filename: "[连载分集] · 朝九晚六[第09集][简繁英字幕].Nine.to.Six.S01.1080p.AMZN.WEB-DL.DDP.2.0.H.264-BlackTV"},
		},
		{
			name:   "ting_yin",
			target: HHKanMatchTarget{Title: "听银", MediaType: "tv", TMDBID: 2008, Year: 2026, Season: 1, Now: now},
			cand:   HHKanMatchCandidate{CardTitle: "听银", CardType: "剧集", CardYear: "2026", Title: "[连载分集] · 听银[第07集][国语配音/中文字幕].Ting.Yin.S01.2026.2160p.iQIYI.WEB-DL.H265.DDP5.1-DeePTV", Filename: "[连载分集] · 听银[第07集][国语配音/中文字幕].Ting.Yin.S01.2026.2160p.iQIYI.WEB-DL.H265.DDP5.1-DeePTV"},
		},
		{
			name:   "young_justice_s04e04",
			target: HHKanMatchTarget{Title: "少年正义联盟", OriginalTitle: "Young Justice", MediaType: "tv", TMDBID: 2009, Year: 2010, Season: 4, Now: now},
			cand:   HHKanMatchCandidate{CardTitle: "少年正义联盟第四季", CardType: "动漫", CardYear: "2021", Title: "少年正义联盟第四季 · [第04集] · Young.Justice.S04E04.Involuntary.1080p.HMAX.WEBRip.DD5.1.x264-NTb", Filename: "少年正义联盟第四季 · [第04集] · Young.Justice.S04E04.Involuntary.1080p.HMAX.WEBRip.DD5.1.x264-NTb"},
		},
		{
			name:   "young_justice_s04e05",
			target: HHKanMatchTarget{Title: "少年正义联盟", OriginalTitle: "Young Justice", MediaType: "tv", TMDBID: 2009, Year: 2010, Season: 4, Now: now},
			cand:   HHKanMatchCandidate{CardTitle: "少年正义联盟第四季", CardType: "动漫", CardYear: "2021", Title: "少年正义联盟第四季 · [第05集] · Young.Justice.S04E05.Tale.of.Two.Sisters.1080p.HMAX.WEBRip.DD5.1.x264-NTb", Filename: "少年正义联盟第四季 · [第05集] · Young.Justice.S04E05.Tale.of.Two.Sisters.1080p.HMAX.WEBRip.DD5.1.x264-NTb"},
		},
		{
			name:   "site_banner_and_corner_brackets_cleaned",
			target: HHKanMatchTarget{Title: "大夏守墓人", MediaType: "tv", TMDBID: 2001, Year: 2026, Season: 1, Now: now},
			cand:   HHKanMatchCandidate{CardTitle: "大夏守墓人", CardType: "剧集", CardYear: "2026", Title: "【高清剧集网发布 www.hdjujw.com】『大夏守墓人』[第16-26集].2026.1080p.WEB-DL", Filename: "【高清剧集网发布 www.hdjujw.com】『大夏守墓人』[第16-26集].2026.1080p.WEB-DL"},
		},
		{
			name:   "site_banner_stripped_corner_brackets",
			target: HHKanMatchTarget{Title: "猛鬼乐园", MediaType: "movie", TMDBID: 2002, Year: 2026, Now: now},
			cand:   HHKanMatchCandidate{CardTitle: "猛鬼乐园", CardType: "电影", CardYear: "2026", Title: "『高清电影发布 www.example.com』猛鬼乐园.2026.1080p.WEB-DL", Filename: "『高清电影发布 www.example.com』猛鬼乐园.2026.1080p.WEB-DL"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := ValidateHHKanCandidate(tc.target, tc.cand)
			if !res.Matched {
				t.Fatalf("expected valid production regression case to pass, rejected with %q (target=%+v cand=%+v)", res.Reason, tc.target, tc.cand)
			}
		})
	}
}
