package web

import (
	"strings"

	"mediahub-go/internal/domain/analytics"
	"mediahub-go/internal/gateway/emby"
)

var adultRatings = map[string]struct{}{
	"18+":          {},
	"r18":          {},
	"r18+":         {},
	"r-18":         {},
	"nc-17":        {},
	"nc-18":        {},
	"x":            {},
	"xxx":          {},
	"adult":        {},
	"iii":          {},
	"iii (香港)":     {},
	"category 3":   {},
	"category iii": {},
	"rx":           {},
}

var adultPathMarkers = []string{
	"/media/里番",
	"/media/links/小姐姐",
	"/media/115/合集/麻豆",
	"/media/115/合集/cospuri",
	"/media/115/合集/脱衣舞女团",
}

var adultGenres = map[string]struct{}{
	"情色":     {},
	"成人":     {},
	"三级":     {},
	"里番":     {},
	"hentai": {},
	"erotic": {},
	"adult":  {},
	"porn":   {},
	"jav":    {},
	"18+":    {},
	"r18":    {},
}

var adultLibraryNames = map[string]struct{}{
	"麻豆":      {},
	"合集":      {},
	"里番":      {},
	"小姐姐":     {},
	"cospuri": {},
}

var knownAdultLibraryIDs = []string{
	"62eb7afe-a04a-400a-b8dd-5a574139ee31", // 麻豆
	"eb14ed91-9e92-4aea-93e9-f4fe149d7348", // 合集
	"b5d0f910-6f53-4328-a2b5-b7298aaf5326", // 里番
	"5d4d3bbb-c001-43df-ae40-a778a58f51ce", // 小姐姐
	"f737f3a2-fd94-451f-b037-d871a51a83a1", // Cospuri
	"f737f3a2-fd94-451f-b037-d871a58f51ce", // Cospuri alt UUID
}

func defaultAdultParentIDs() map[string]struct{} {
	out := make(map[string]struct{}, len(knownAdultLibraryIDs))
	for _, id := range knownAdultLibraryIDs {
		out[strings.ToLower(strings.TrimSpace(id))] = struct{}{}
	}
	return out
}

func isAdultTitleOrCode(title string) bool {
	return analytics.IsAdultTitleOrCode(title)
}

func isAdultRating(rating string) bool {
	norm := strings.ToLower(strings.TrimSpace(rating))
	if norm == "" {
		return false
	}
	_, ok := adultRatings[norm]
	return ok
}

func isAdultPath(path string) bool {
	norm := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(path), "\\", "/"))
	if norm == "" {
		return false
	}
	for _, marker := range adultPathMarkers {
		if strings.Contains(norm, marker) {
			return true
		}
	}
	return false
}

func isAdultGenre(genre string) bool {
	norm := strings.ToLower(strings.TrimSpace(genre))
	if norm == "" {
		return false
	}
	_, ok := adultGenres[norm]
	return ok
}

func normalizeAdultDirPath(p string) string {
	s := strings.TrimSpace(p)
	if s == "" {
		return ""
	}
	s = strings.ReplaceAll(s, "\\", "/")
	for strings.Contains(s, "//") {
		s = strings.ReplaceAll(s, "//", "/")
	}
	s = strings.TrimRight(s, "/")
	s = strings.ToLower(s)
	if s == "" || s == "/" {
		return ""
	}
	// Guard against bare Windows drive roots such as "c:".
	if len(s) == 2 && s[1] == ':' && s[0] >= 'a' && s[0] <= 'z' {
		return ""
	}
	return s
}

func hasAdultDirPrefix(itemPath string, adultDirs []string) bool {
	if len(adultDirs) == 0 {
		return false
	}
	norm := normalizeAdultDirPath(itemPath)
	if norm == "" {
		return false
	}
	for _, dir := range adultDirs {
		if dir == "" {
			continue
		}
		if norm == dir || strings.HasPrefix(norm, dir+"/") {
			return true
		}
	}
	return false
}

func isAdultVirtualFolder(vf emby.VirtualFolder) bool {
	if vf.IsAdult {
		return true
	}
	name := strings.ToLower(strings.TrimSpace(vf.Name))
	if _, ok := adultLibraryNames[name]; ok {
		return true
	}
	if isAdultGenre(name) || isAdultRating(name) {
		return true
	}
	if isAdultTitleOrCode(vf.Name) {
		return true
	}
	for _, loc := range vf.Locations {
		if isAdultPath(loc) {
			return true
		}
	}
	return false
}

func isAdultEmbyItem(it emby.MediaItem, adultParentIDs map[string]struct{}) bool {
	if it.IsAdult {
		return true
	}
	if isAdultRating(it.OfficialRating) {
		return true
	}
	if isAdultPath(it.Path) {
		return true
	}
	for _, ms := range it.MediaSources {
		if isAdultPath(ms.Path) {
			return true
		}
	}
	if len(adultParentIDs) > 0 {
		for _, candidate := range []string{it.ParentID, it.LibraryID, it.SeriesID, it.SeasonID} {
			if pid := strings.ToLower(strings.TrimSpace(candidate)); pid != "" {
				if _, ok := adultParentIDs[pid]; ok {
					return true
				}
			}
		}
	}
	for _, g := range it.Genres {
		if isAdultGenre(g) || isAdultRating(g) {
			return true
		}
	}
	for _, tag := range it.Tags {
		if isAdultGenre(tag) || isAdultRating(tag) {
			return true
		}
	}
	if isAdultTitleOrCode(it.Name) || isAdultTitleOrCode(it.SeriesName) || isAdultTitleOrCode(it.OriginalTitle) {
		return true
	}
	return false
}

func isAdultEmbyItemWithLocations(it emby.MediaItem, adultParentIDs map[string]struct{}, adultLocations []string) bool {
	if isAdultEmbyItem(it, adultParentIDs) {
		return true
	}
	if hasAdultDirPrefix(it.Path, adultLocations) {
		return true
	}
	for _, ms := range it.MediaSources {
		if hasAdultDirPrefix(ms.Path, adultLocations) {
			return true
		}
	}
	return false
}

func isAdultLatestItem(it analytics.LegacyLatestMediaItem, adultParentIDs map[string]struct{}) bool {
	return isAdultEmbyItem(emby.MediaItem{
		ID:             it.ID,
		Name:           it.Name,
		SeriesName:     it.SeriesName,
		ParentID:       it.LibraryID,
		Path:           it.Path,
		OfficialRating: it.OfficialRating,
		IsAdult:        it.IsAdult,
		Genres:         it.Genres,
	}, adultParentIDs)
}

var portalTitleNormalizer = strings.NewReplacer(
	"：", "",
	"　", "",
	"·", "",
	" ", "",
	"\t", "",
	":", "",
	"-", "",
	"_", "",
)

func normalizePortalTitle(s string) string {
	return portalTitleNormalizer.Replace(strings.ToLower(strings.TrimSpace(s)))
}

func matchesPortalTitle(searchTitle string, item emby.MediaItem) bool {
	want := normalizePortalTitle(searchTitle)
	if want == "" {
		return false
	}
	for _, cand := range []string{item.Name, item.SeriesName, item.OriginalTitle} {
		if got := normalizePortalTitle(cand); got != "" && got == want {
			return true
		}
	}
	return false
}
