package library

import "testing"

func TestNormaliseGapCacheCollapsesRepeatedSeasonMissingRows(t *testing.T) {
	raw := []map[string]any{{
		"series_id":    "2175869",
		"series_name":  "海绵宝宝",
		"library_name": "动漫",
		"tmdb_id":      "1999",
		"media_kind":   "tv",
		"gaps": []any{
			map[string]any{"id": "2175869:S01:season", "season": float64(1), "episode": float64(1), "season_missing": true, "source": "tmdb"},
			map[string]any{"id": "2175869:S01:season", "season": float64(1), "episode": float64(2), "season_missing": true, "source": "tmdb"},
			map[string]any{"id": "2175869:S01:season", "season": float64(1), "episode": float64(3), "season_missing": true, "source": "tmdb"},
		},
	}}

	out := normaliseGapCacheResults(raw)
	if len(out) != 1 {
		t.Fatalf("series = %d, want 1", len(out))
	}
	gaps := gapCacheGapList(out[0]["gaps"])
	if len(gaps) != 1 {
		t.Fatalf("gaps = %d, want 1 (collapsed)", len(gaps))
	}
	if gapCacheInt(out[0]["gap_count"]) != 1 {
		t.Fatalf("gap_count = %v, want 1", out[0]["gap_count"])
	}
	if !gapIsSeasonMissing(gaps[0]) {
		t.Fatalf("collapsed gap should remain a season marker: %+v", gaps[0])
	}
}

func TestNormaliseGapCacheDropsObservedEpisodesAndExpandsExpected(t *testing.T) {
	raw := []map[string]any{
		{
			"series_id":         "1767285",
			"series_name":       "海绵宝宝",
			"library_name":      "少儿",
			"tmdb_id":           "1999",
			"media_kind":        "tv",
			"inventory_present": map[string]any{"1": []any{float64(1), float64(2)}},
			"gaps": []any{
				map[string]any{"id": "1767285:S01E01", "season": float64(1), "episode": float64(1), "source": "tmdb"},
				map[string]any{"id": "1767285:S01E02", "season": float64(1), "episode": float64(2), "source": "tmdb"},
				map[string]any{"id": "1767285:S01E03", "season": float64(1), "episode": float64(3), "source": "tmdb"},
			},
		},
		{
			"series_id":         "1767290",
			"series_name":       "其他剧",
			"library_name":      "少儿",
			"tmdb_id":           "7777",
			"media_kind":        "tv",
			"inventory_present": map[string]any{"2": []any{float64(2)}},
			"gaps": []any{
				map[string]any{
					"id": "1767290:S02:season", "season": float64(2), "episode": float64(1),
					"season_missing": true, "expected_episodes": []any{float64(1), float64(2), float64(3)},
					"source": "tmdb",
				},
			},
		},
	}

	out := normaliseGapCacheResults(raw)
	if len(out) != 2 {
		t.Fatalf("series = %d, want 2", len(out))
	}
	first := gapCacheGapList(out[0]["gaps"])
	if len(first) != 1 || gapCacheInt(first[0]["episode"]) != 3 {
		t.Fatalf("observed episodes should be dropped: %+v", first)
	}
	second := gapCacheGapList(out[1]["gaps"])
	if len(second) != 2 {
		t.Fatalf("expected 2 expanded gaps, got %+v", second)
	}
	if gapIsSeasonMissing(second[0]) || gapCacheInt(second[0]["episode"]) != 1 {
		t.Fatalf("unexpected first expanded gap: %+v", second[0])
	}
	if gapCacheInt(second[1]["episode"]) != 3 {
		t.Fatalf("unexpected second expanded gap: %+v", second[1])
	}
	if gapCacheString(second[0]["id"]) != "1767290:S02E01" {
		t.Fatalf("expanded id = %v", second[0]["id"])
	}
}

func TestNormaliseGapCacheFiltersSeasonNumberAnomaly(t *testing.T) {
	raw := []map[string]any{{
		"series_id":    "1",
		"series_name":  "测试",
		"library_name": "动漫",
		"media_kind":   "tv",
		"gaps": []any{
			map[string]any{"season": float64(5), "episode": float64(1), "anomaly_type": "season_number_mismatch", "source": "season_inferred", "tmdb_seasons": []any{float64(1), float64(2)}},
			map[string]any{"season": float64(2), "episode": float64(1), "source": "tmdb"},
		},
	}}
	out := normaliseGapCacheResults(raw)
	gaps := gapCacheGapList(out[0]["gaps"])
	if len(gaps) != 1 || gapCacheInt(gaps[0]["season"]) != 2 {
		t.Fatalf("anomaly gap not filtered: %+v", gaps)
	}
}
