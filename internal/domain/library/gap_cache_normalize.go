package library

import (
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"
)

// The legacy gap scanner persists raw per-episode "season_missing" markers (one
// per episode of a fully missing season) and leaves dedupe / positive-coverage
// reconciliation to the read path. The Go service reads the same
// gap_scan_cache snapshot, so it must apply the same normalisation or the UI
// renders dozens of duplicate "整季缺失" chips and inflated gap counts.

func gapCacheInt(value any) int {
	switch typed := value.(type) {
	case float64:
		return int(typed)
	case float32:
		return int(typed)
	case int:
		return typed
	case int64:
		return int(typed)
	case string:
		text := strings.TrimSpace(typed)
		if text == "" {
			return 0
		}
		if parsed, err := strconv.Atoi(text); err == nil {
			return parsed
		}
		if parsed, err := strconv.ParseFloat(text, 64); err == nil {
			return int(parsed)
		}
	}
	return 0
}

func gapCacheString(value any) string {
	if value == nil {
		return ""
	}
	switch typed := value.(type) {
	case string:
		return strings.TrimSpace(typed)
	case float64:
		if typed == float64(int64(typed)) {
			return strconv.FormatInt(int64(typed), 10)
		}
		return strconv.FormatFloat(typed, 'f', -1, 64)
	default:
		return strings.TrimSpace(fmt.Sprint(typed))
	}
}

func gapCacheCloneMap(source map[string]any) map[string]any {
	if source == nil {
		return map[string]any{}
	}
	cloned := make(map[string]any, len(source))
	for key, value := range source {
		cloned[key] = value
	}
	return cloned
}

func gapCacheGapList(value any) []map[string]any {
	raw, ok := value.([]any)
	if !ok {
		if typed, ok := value.([]map[string]any); ok {
			return typed
		}
		return nil
	}
	out := make([]map[string]any, 0, len(raw))
	for _, entry := range raw {
		if gap, ok := entry.(map[string]any); ok {
			out = append(out, gap)
		}
	}
	return out
}

func gapCacheAnyList(gaps []map[string]any) []any {
	out := make([]any, 0, len(gaps))
	for _, gap := range gaps {
		out = append(out, gap)
	}
	return out
}

func gapCacheIntList(value any) []int {
	raw, ok := value.([]any)
	if !ok {
		return nil
	}
	out := make([]int, 0, len(raw))
	for _, entry := range raw {
		out = append(out, gapCacheInt(entry))
	}
	return out
}

func gapCacheStringList(value any) []string {
	raw, ok := value.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(raw))
	for _, entry := range raw {
		if text := gapCacheString(entry); text != "" {
			out = append(out, text)
		}
	}
	return out
}

func gapIsSeasonMissing(gap map[string]any) bool {
	if missing, ok := gap["season_missing"].(bool); ok && missing {
		return true
	}
	return gapCacheInt(gap["episode"]) <= 0
}

// gapIsNonTMDBSeasonAnomaly mirrors the legacy filter for middle seasons
// inferred from a local high season number that TMDB does not have.
func gapIsNonTMDBSeasonAnomaly(gap map[string]any) bool {
	if gapCacheString(gap["anomaly_type"]) != "season_number_mismatch" {
		return false
	}
	if gapCacheString(gap["source"]) != "season_inferred" {
		return false
	}
	season := gapCacheInt(gap["season"])
	if season <= 0 {
		return false
	}
	seasons := gapCacheIntList(gap["tmdb_seasons"])
	if len(seasons) == 0 {
		return false
	}
	for _, value := range seasons {
		if value == season {
			return false
		}
	}
	return true
}

func gapRetargetID(seriesID string, gap map[string]any) map[string]any {
	out := gapCacheCloneMap(gap)
	if strings.ToLower(gapCacheString(out["missing_kind"])) == "movie" {
		return out
	}
	season := gapCacheInt(out["season"])
	episode := gapCacheInt(out["episode"])
	if gapIsSeasonMissing(out) {
		out["id"] = fmt.Sprintf("%s:S%02d:season", seriesID, season)
	} else {
		out["id"] = fmt.Sprintf("%s:S%02dE%02d", seriesID, season, episode)
	}
	return out
}

func gapDedupeKey(gap map[string]any) string {
	kind := strings.ToLower(gapCacheString(gap["missing_kind"]))
	if kind == "" {
		kind = "episode"
	}
	if kind == "movie" {
		tmdb := gapCacheInt(gap["movie_tmdb_id"])
		if tmdb == 0 {
			tmdb = gapCacheInt(gap["tmdb_id"])
		}
		return fmt.Sprintf("movie|%d", tmdb)
	}
	season := gapCacheInt(gap["season"])
	if gapIsSeasonMissing(gap) {
		return fmt.Sprintf("%s|%d|season", kind, season)
	}
	return fmt.Sprintf("%s|%d|%d", kind, season, gapCacheInt(gap["episode"]))
}

func gapMergeLists(keeper, duplicate map[string]any, field string, seriesID string) []map[string]any {
	merged := make(map[string]map[string]any)
	order := make([]string, 0)
	for _, source := range []map[string]any{keeper, duplicate} {
		for _, gap := range gapCacheGapList(source[field]) {
			key := gapDedupeKey(gap)
			candidate := gapRetargetID(seriesID, gap)
			current, exists := merged[key]
			if !exists {
				merged[key] = candidate
				order = append(order, key)
				continue
			}
			if gapCacheString(candidate["source"]) == "tmdb" && gapCacheString(current["source"]) != "tmdb" {
				merged[key] = candidate
			}
		}
	}
	out := make([]map[string]any, 0, len(order))
	for _, key := range order {
		out = append(out, merged[key])
	}
	sort.SliceStable(out, func(i, j int) bool {
		seasonI, seasonJ := gapCacheInt(out[i]["season"]), gapCacheInt(out[j]["season"])
		if seasonI != seasonJ {
			return seasonI < seasonJ
		}
		return gapCacheInt(out[i]["episode"]) < gapCacheInt(out[j]["episode"])
	})
	return out
}

func gapReconcilePositiveCoverage(card map[string]any) map[string]any {
	out := gapCacheCloneMap(card)
	seriesID := gapCacheString(out["series_id"])
	evidence := make(map[string]map[int]struct{})
	if inventory, ok := out["inventory_present"].(map[string]any); ok {
		for season, values := range inventory {
			set := make(map[int]struct{})
			for _, value := range gapCacheIntList(values) {
				if value > 0 {
					set[value] = struct{}{}
				}
			}
			evidence[season] = set
		}
	}
	kept := make([]map[string]any, 0)
	for _, gap := range gapCacheGapList(out["gaps"]) {
		season := gapCacheInt(gap["season"])
		available := evidence[strconv.Itoa(season)]
		episode := gapCacheInt(gap["episode"])
		if episode > 0 {
			if _, present := available[episode]; present {
				continue
			}
		}
		if gapIsSeasonMissing(gap) && len(available) > 0 {
			expected := gapCacheIntList(gap["expected_episodes"])
			sort.Ints(expected)
			for _, value := range expected {
				if value <= 0 {
					continue
				}
				if _, present := available[value]; present {
					continue
				}
				expanded := gapCacheCloneMap(gap)
				expanded["episode"] = value
				expanded["season_missing"] = false
				expanded["id"] = fmt.Sprintf("%s:S%02dE%02d", seriesID, season, value)
				expanded["title"] = fmt.Sprintf("S%02dE%02d", season, value)
				kept = append(kept, expanded)
			}
			continue
		}
		kept = append(kept, gap)
	}
	out["gaps"] = gapCacheAnyList(kept)
	out["gap_count"] = len(kept)
	if gapCacheString(out["media_kind"]) == "movie" {
		movies := make([]any, 0, len(kept))
		for _, gap := range kept {
			movies = append(movies, gapCacheCloneMap(gap))
		}
		out["missing_movies"] = movies
	}
	return out
}

func gapMergePositiveCoverage(keeper, duplicate map[string]any) map[string]any {
	kind := gapCacheString(keeper["media_kind"])
	if kind == "" {
		kind = "tv"
	}
	if kind != "tv" ||
		gapCacheString(keeper["tmdb_id"]) == "" ||
		gapCacheString(keeper["tmdb_id"]) != gapCacheString(duplicate["tmdb_id"]) {
		return keeper
	}
	numbering := gapCacheString(keeper["inventory_numbering"])
	if numbering == "" {
		numbering = "aired"
	}
	duplicateNumbering := gapCacheString(duplicate["inventory_numbering"])
	if duplicateNumbering == "" {
		duplicateNumbering = "aired"
	}
	if numbering != duplicateNumbering {
		return keeper
	}
	if keeperImdb, duplicateImdb := gapCacheString(keeper["imdb_id"]), gapCacheString(duplicate["imdb_id"]); keeperImdb != "" && duplicateImdb != "" && keeperImdb != duplicateImdb {
		return keeper
	}
	evidence := make(map[string]map[int]struct{})
	for _, card := range []map[string]any{keeper, duplicate} {
		inventory, ok := card["inventory_present"].(map[string]any)
		if !ok {
			continue
		}
		for season, values := range inventory {
			set := evidence[season]
			if set == nil {
				set = make(map[int]struct{})
				evidence[season] = set
			}
			for _, value := range gapCacheIntList(values) {
				if value > 0 {
					set[value] = struct{}{}
				}
			}
		}
	}
	if len(evidence) == 0 {
		return keeper
	}
	mergedInventory := make(map[string]any, len(evidence))
	for season, set := range evidence {
		values := make([]int, 0, len(set))
		for value := range set {
			values = append(values, value)
		}
		sort.Ints(values)
		raw := make([]any, 0, len(values))
		for _, value := range values {
			raw = append(raw, value)
		}
		mergedInventory[season] = raw
	}
	out := gapCacheCloneMap(keeper)
	out["inventory_present"] = mergedInventory
	return out
}

func gapMergeSeriesItem(keeper, duplicate map[string]any) map[string]any {
	out := gapCacheCloneMap(keeper)
	seriesID := gapCacheString(out["series_id"])

	mergedIDs := make([]string, 0)
	seen := make(map[string]struct{})
	for _, source := range []map[string]any{out, duplicate} {
		for _, id := range gapCacheStringList(source["merged_series_ids"]) {
			if _, exists := seen[id]; exists {
				continue
			}
			seen[id] = struct{}{}
			mergedIDs = append(mergedIDs, id)
		}
		if id := gapCacheString(source["series_id"]); id != "" {
			if _, exists := seen[id]; !exists {
				seen[id] = struct{}{}
				mergedIDs = append(mergedIDs, id)
			}
		}
	}
	if len(mergedIDs) > 0 {
		raw := make([]any, 0, len(mergedIDs))
		for _, id := range mergedIDs {
			raw = append(raw, id)
		}
		out["merged_series_ids"] = raw
	}

	gaps := gapMergeLists(out, duplicate, "gaps", seriesID)
	out["gaps"] = gapCacheAnyList(gaps)
	out["gap_count"] = len(gaps)

	pending := gapMergeLists(out, duplicate, "pipeline_pending", seriesID)
	if len(pending) > 0 {
		out["pipeline_pending"] = gapCacheAnyList(pending)
	}
	out["pipeline_pending_count"] = len(pending)

	pipelineSummary := make(map[string]any)
	for _, gap := range append(append([]map[string]any{}, gaps...), pending...) {
		state := gapCacheString(gap["pipeline_state"])
		if state == "" {
			continue
		}
		pipelineSummary[state] = gapCacheInt(pipelineSummary[state]) + 1
	}
	if len(pipelineSummary) > 0 {
		out["pipeline_summary"] = pipelineSummary
	}

	if out["inventory_uncertain"] == true || duplicate["inventory_uncertain"] == true {
		out["inventory_uncertain"] = true
	}
	if gapCacheString(out["series_status"]) == "" {
		if status := firstNonEmptyString(gapCacheString(duplicate["series_status"]), gapCacheString(duplicate["seriesStatus"])); status != "" {
			out["series_status"] = status
		}
	}
	if gapCacheString(out["series_state"]) == "" {
		if state := gapCacheSeriesState(duplicate); state != "" {
			out["series_state"] = state
		}
	}

	out = gapMergePositiveCoverage(out, duplicate)
	return gapReconcilePositiveCoverage(out)
}

func gapCacheSeriesState(item map[string]any) string {
	if item == nil {
		return ""
	}
	return effectiveGapSeriesState(
		gapCacheString(item["series_state"]),
		firstNonEmptyString(gapCacheString(item["series_status"]), gapCacheString(item["seriesStatus"])),
	)
}

func gapIsMovieFranchiseItem(item map[string]any) bool {
	if kind := strings.ToLower(gapCacheString(item["media_kind"])); kind == "movie" {
		return true
	}
	if _, ok := item["missing_movies"]; ok {
		return true
	}
	return false
}

func gapSeriesDedupeKey(item map[string]any) string {
	library := strings.ToLower(gapCacheString(item["library_id"]))
	if library == "" {
		library = strings.ToLower(gapCacheString(item["library_name"]))
	}
	if gapIsMovieFranchiseItem(item) {
		identity := gapCacheString(item["collection_id"])
		if identity == "" {
			identity = gapCacheString(item["collection_tmdb_id"])
		}
		if identity == "" {
			identity = gapCacheString(item["series_id"])
		}
		return "movie:collection:" + identity
	}
	numbering := gapCacheString(item["inventory_numbering"])
	if numbering == "" {
		numbering = gapCacheString(item["episode_group_id"])
	}
	if numbering == "" {
		numbering = "aired"
	}
	if tmdb := gapCacheString(item["tmdb_id"]); tmdb != "" && tmdb != "0" {
		return fmt.Sprintf("tv|lib:%s|numbering:%s|tmdb:%s", library, numbering, tmdb)
	}
	if imdb := gapCacheString(item["imdb_id"]); imdb != "" {
		return fmt.Sprintf("tv|lib:%s|numbering:%s|imdb:%s", library, numbering, imdb)
	}
	return fmt.Sprintf("tv|lib:%s|series:%s", library, gapCacheString(item["series_id"]))
}

func gapHasVisibleCard(item map[string]any) bool {
	return len(gapCacheGapList(item["gaps"])) > 0 || len(gapCacheGapList(item["pipeline_pending"])) > 0
}

// normaliseGapCacheResults applies the legacy read-path pipeline: drop anomaly
// gaps, merge duplicate cards, collapse repeated season_missing rows, subtract
// observed inventory, and recompute gap_count.
func normaliseGapCacheResults(items []map[string]any) []map[string]any {
	if len(items) == 0 {
		return items
	}
	order := make([]string, 0, len(items))
	grouped := make(map[string]map[string]any, len(items))
	for _, raw := range items {
		item := gapCacheCloneMap(raw)
		if gapCacheString(item["media_kind"]) == "" {
			item["media_kind"] = "tv"
		}
		kept := make([]map[string]any, 0)
		for _, gap := range gapCacheGapList(item["gaps"]) {
			if gapIsNonTMDBSeasonAnomaly(gap) {
				continue
			}
			kept = append(kept, gap)
		}
		item["gaps"] = gapCacheAnyList(kept)
		item["gap_count"] = len(kept)
		if !gapHasVisibleCard(item) {
			continue
		}
		key := gapSeriesDedupeKey(item)
		existing, exists := grouped[key]
		if !exists {
			grouped[key] = gapMergeSeriesItem(item, item)
			order = append(order, key)
			continue
		}
		grouped[key] = gapMergeSeriesItem(existing, item)
	}
	out := make([]map[string]any, 0, len(order))
	for _, key := range order {
		item := gapReconcilePositiveCoverage(grouped[key])
		if status := firstNonEmptyString(gapCacheString(item["series_status"]), gapCacheString(item["seriesStatus"])); status != "" {
			item["series_status"] = status
		}
		if state := gapCacheSeriesState(item); state != "" {
			item["series_state"] = state
		}
		item["poster"] = gapPosterWithHints(gapCacheString(item["poster"]), gapCacheString(item["series_name"]), gapCacheString(item["tmdb_id"]))
		if gapHasVisibleCard(item) {
			out = append(out, item)
		}
	}
	return out
}

// gapPosterWithSeriesName appends the series title to cached gap poster URLs so
// /api/gaps/poster can fall back to a title lookup when FBZ no longer knows the
// cached series id. Older cache snapshots only stored the bare id.
func gapPosterWithSeriesName(poster, seriesName string) string {
	return gapPosterWithHints(poster, seriesName, "")
}

func gapPosterWithHints(poster, seriesName, tmdbID string) string {
	poster = strings.TrimSpace(poster)
	seriesName = strings.TrimSpace(seriesName)
	tmdbID = strings.TrimSpace(tmdbID)
	if poster == "" || !strings.HasPrefix(poster, "/api/gaps/poster/") {
		return poster
	}
	u, err := url.Parse(poster)
	if err != nil {
		return poster
	}
	q := u.Query()
	changed := false
	if seriesName != "" && q.Get("name") == "" {
		q.Set("name", seriesName)
		changed = true
	}
	if tmdbID != "" && q.Get("tmdb_id") == "" {
		q.Set("tmdb_id", tmdbID)
		changed = true
	}
	if !changed {
		return poster
	}
	u.RawQuery = q.Encode()
	return u.String()
}
