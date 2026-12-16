package analytics

import "testing"

func TestAggregateLatestMediaItemsMergesSeriesAndEpisodes(t *testing.T) {
	items := []RecentMediaItem{
		{
			ID:       "2189627",
			Name:     "蛇女传说",
			Type:     "Series",
			Year:     2026,
			ImageTag: "series-poster-tag-1",
		},
		{
			ID:                    "2189665",
			Name:                  "第 9 集",
			Type:                  "Episode",
			SeriesID:              "2189600",
			SeriesName:            "独一无二的浪漫",
			SeasonIndex:           1,
			EpisodeIndex:          9,
			ImageTag:              "ep-thumb-9",
			SeriesPrimaryImageTag: "series-poster-tag-2",
		},
		{
			ID:                    "2189666",
			Name:                  "第 8 集",
			Type:                  "Episode",
			SeriesID:              "2189600",
			SeriesName:            "独一无二的浪漫",
			SeasonIndex:           1,
			EpisodeIndex:          8,
			ImageTag:              "ep-thumb-8",
			SeriesPrimaryImageTag: "series-poster-tag-2",
		},
		{
			ID:                    "2189667",
			Name:                  "第 1 集",
			Type:                  "Episode",
			SeriesID:              "2189600",
			SeriesName:            "独一无二的浪漫",
			SeasonIndex:           1,
			EpisodeIndex:          1,
			ImageTag:              "ep-thumb-1",
			SeriesPrimaryImageTag: "series-poster-tag-2",
		},
		{
			ID:                    "2189628",
			Name:                  "第 2 集",
			Type:                  "Episode",
			SeriesID:              "2189627",
			SeriesName:            "蛇女传说",
			SeasonIndex:           1,
			EpisodeIndex:          2,
			ImageTag:              "ep-thumb-snake-2",
			SeriesPrimaryImageTag: "series-poster-tag-1",
		},
		{
			ID:       "m-999",
			Name:     "沙丘",
			Type:     "Movie",
			Year:     2021,
			ImageTag: "movie-poster-tag",
			TmdbID:   "438631",
		},
	}

	got := aggregateLatestMediaItems(items, 10)
	if len(got) != 3 {
		t.Fatalf("expected 3 deduplicated items, got %d: %+v", len(got), got)
	}

	// 1. 蛇女传说: Series + Episode merged into single Series card with poster tag
	if got[0].ID != "2189627" || got[0].Type != "Series" || got[0].Name != "蛇女传说" || got[0].ImageTag != "series-poster-tag-1" {
		t.Errorf("unexpected item[0]: %+v", got[0])
	}
	if got[0].SeasonIndex == nil || *got[0].SeasonIndex != 1 || got[0].EpisodeCount != 1 || got[0].EpisodeMin == nil || *got[0].EpisodeMin != 2 {
		t.Errorf("expected S01E02 aggregated onto item[0], got %+v", got[0])
	}

	// 2. 独一无二的浪漫: 3 episodes merged into 1 Series card using SeriesID & SeriesPrimaryImageTag (NOT ep-thumb-*)
	if got[1].ID != "2189600" || got[1].Type != "Series" || got[1].Name != "独一无二的浪漫" || got[1].ImageTag != "series-poster-tag-2" {
		t.Errorf("unexpected item[1]: %+v", got[1])
	}
	if got[1].SeasonIndex == nil || *got[1].SeasonIndex != 1 || got[1].EpisodeCount != 3 ||
		got[1].EpisodeMin == nil || *got[1].EpisodeMin != 1 || got[1].EpisodeMax == nil || *got[1].EpisodeMax != 9 {
		t.Errorf("expected S01E01-E09 (+3) on item[1], got %+v", got[1])
	}

	// 3. Movie preserved as Movie
	if got[2].ID != "m-999" || got[2].Type != "Movie" || got[2].Name != "沙丘" || got[2].ImageTag != "movie-poster-tag" {
		t.Errorf("unexpected item[2]: %+v", got[2])
	}
}
