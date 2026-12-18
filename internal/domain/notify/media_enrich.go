package notify

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"mediahub-go/internal/gateway/emby"
	"mediahub-go/internal/gateway/tmdb"
)

// ChannelTarget represents one configured Telegram/broadcast channel (e.g. from config.json notify_channels).
type ChannelTarget struct {
	ChatID      string   `json:"chat_id"`
	Name        string   `json:"name,omitempty"`
	Platform    string   `json:"platform,omitempty"`
	Enabled     bool     `json:"enabled"`
	NotifyTypes []string `json:"notify_types,omitempty"`
}

// AllowsMediaType reports whether this channel accepts the given normalized media type ("movie", "series", "episode").
func (c ChannelTarget) AllowsMediaType(mediaType string) bool {
	if !c.Enabled || strings.TrimSpace(c.ChatID) == "" {
		return false
	}
	mt := strings.ToLower(strings.TrimSpace(mediaType))
	if mt == "" || len(c.NotifyTypes) == 0 {
		return true
	}
	for _, allowed := range c.NotifyTypes {
		a := strings.ToLower(strings.TrimSpace(allowed))
		if a == mt || a == "all" || a == "*" {
			return true
		}
		// Treat season as series for channel routing compatibility.
		if mt == "season" && a == "series" {
			return true
		}
	}
	return false
}

// EnrichedMediaInfo holds metadata and poster bytes fetched from Emby/TMDB for rich notifications.
type EnrichedMediaInfo struct {
	LibraryID           string
	LibraryName         string
	SeriesID            string
	SeriesName          string
	Title               string
	Overview            string
	Year                int
	CommunityRating     float64
	Genres              []string
	ProductionLocations []string
	Quality             string
	VideoCodec          string
	ReleaseGroup        string
	FileSizeBytes       int64
	FilePath            string
	PosterBytes         []byte
	PosterFilename      string
}

// MediaLookup resolves Emby virtual libraries and enriches library.new notifications with metadata & posters.
type MediaLookup interface {
	ResolveLibrary(ctx context.Context, itemID, seriesID, itemPath string) (libraryID, libraryName string)
	EnrichLibraryEvent(ctx context.Context, itemID, seriesID, itemType, itemPath string) (*EnrichedMediaInfo, error)
}

// EmbyMediaLookup implements MediaLookup against a live Emby HTTPClient (with optional TMDB poster fallback).
type EmbyMediaLookup struct {
	emby       *emby.HTTPClient
	tmdb       tmdb.Client
	httpClient *http.Client

	mu        sync.RWMutex
	folders   []emby.VirtualFolder
	fetchedAt time.Time
}

// NewEmbyMediaLookup constructs a MediaLookup backed by Emby and optional TMDB clients.
func NewEmbyMediaLookup(embyClient *emby.HTTPClient, tmdbClient tmdb.Client, proxyURL string) *EmbyMediaLookup {
	httpCli := &http.Client{Timeout: 10 * time.Second}
	if p := strings.TrimSpace(proxyURL); p != "" {
		if parsed, err := url.Parse(p); err == nil {
			httpCli.Transport = &http.Transport{Proxy: http.ProxyURL(parsed)}
		}
	}
	return &EmbyMediaLookup{
		emby:       embyClient,
		tmdb:       tmdbClient,
		httpClient: httpCli,
	}
}

func (m *EmbyMediaLookup) getFolders(ctx context.Context) []emby.VirtualFolder {
	if m == nil || m.emby == nil || !m.emby.Configured() {
		return nil
	}
	m.mu.RLock()
	if len(m.folders) > 0 && time.Since(m.fetchedAt) < 5*time.Minute {
		cached := m.folders
		m.mu.RUnlock()
		return cached
	}
	m.mu.RUnlock()

	qCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	folders, err := m.emby.GetVirtualFolders(qCtx)
	if err != nil || len(folders) == 0 {
		m.mu.RLock()
		cached := m.folders
		m.mu.RUnlock()
		return cached
	}
	m.mu.Lock()
	m.folders = folders
	m.fetchedAt = time.Now()
	m.mu.Unlock()
	return folders
}

func normalizeMediaPath(p string) string {
	s := strings.ReplaceAll(strings.TrimSpace(p), "\\", "/")
	s = strings.TrimRight(s, "/")
	return strings.ToLower(s)
}

// ResolveLibrary maps an Emby item (via path prefix match against VirtualFolders, then /Items/{id}/Ancestors)
// to its top-level virtual library ID and Name.
func (m *EmbyMediaLookup) ResolveLibrary(ctx context.Context, itemID, seriesID, itemPath string) (string, string) {
	if m == nil || m.emby == nil || !m.emby.Configured() {
		return "", ""
	}
	folders := m.getFolders(ctx)
	folderByID := make(map[string]emby.VirtualFolder, len(folders))
	for _, f := range folders {
		if id := strings.TrimSpace(f.ItemID); id != "" {
			folderByID[strings.ToLower(id)] = f
		}
	}

	// 1. Fast path: longest path prefix match against VirtualFolders.Locations.
	if normPath := normalizeMediaPath(itemPath); normPath != "" && len(folders) > 0 {
		bestLen := 0
		var best emby.VirtualFolder
		for _, f := range folders {
			for _, loc := range f.Locations {
				normLoc := normalizeMediaPath(loc)
				if normLoc == "" {
					continue
				}
				if normPath == normLoc || strings.HasPrefix(normPath, normLoc+"/") {
					if len(normLoc) > bestLen {
						bestLen = len(normLoc)
						best = f
					}
				}
			}
		}
		if bestLen > 0 {
			return strings.TrimSpace(best.ItemID), strings.TrimSpace(best.Name)
		}
	}

	// 2. Fallback: query Emby /Items/{id}/Ancestors for exact virtual library attribution.
	for _, candidateID := range []string{strings.TrimSpace(itemID), strings.TrimSpace(seriesID)} {
		if candidateID == "" {
			continue
		}
		qCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		ancestors, err := m.emby.GetItemAncestors(qCtx, candidateID)
		cancel()
		if err != nil || len(ancestors) == 0 {
			continue
		}
		for _, anc := range ancestors {
			ancID := strings.TrimSpace(anc.ID)
			if ancID == "" {
				continue
			}
			if f, ok := folderByID[strings.ToLower(ancID)]; ok {
				return strings.TrimSpace(f.ItemID), strings.TrimSpace(f.Name)
			}
			if strings.EqualFold(strings.TrimSpace(anc.Type), "CollectionFolder") {
				return ancID, strings.TrimSpace(anc.Name)
			}
		}
	}

	return "", ""
}

// EnrichLibraryEvent fetches Series/Movie metadata and 2:3 vertical poster bytes from Emby (with TMDB fallback).
func (m *EmbyMediaLookup) EnrichLibraryEvent(ctx context.Context, itemID, seriesID, itemType, itemPath string) (*EnrichedMediaInfo, error) {
	if m == nil || m.emby == nil || !m.emby.Configured() {
		return nil, nil
	}

	info := &EnrichedMediaInfo{
		SeriesID: strings.TrimSpace(seriesID),
	}
	info.LibraryID, info.LibraryName = m.ResolveLibrary(ctx, itemID, seriesID, itemPath)

	targetID := strings.TrimSpace(itemID)
	isEpOrSeries := strings.EqualFold(strings.TrimSpace(itemType), "Episode") || strings.EqualFold(strings.TrimSpace(itemType), "Series")
	if isEpOrSeries && info.SeriesID != "" {
		targetID = info.SeriesID
	}

	var detail *emby.MediaItem
	if targetID != "" {
		qCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		d, err := m.emby.GetItemDetail(qCtx, targetID)
		cancel()
		if err == nil && d != nil {
			detail = d
		}
	}
	// If Episode webhook didn't carry SeriesId, look up the Episode itself to find its SeriesId.
	if isEpOrSeries && info.SeriesID == "" && detail != nil && strings.TrimSpace(detail.SeriesID) != "" {
		info.SeriesID = strings.TrimSpace(detail.SeriesID)
		targetID = info.SeriesID
		qCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		if sd, err := m.emby.GetItemDetail(qCtx, info.SeriesID); err == nil && sd != nil {
			detail = sd
		}
		cancel()
	}

	if detail != nil {
		info.Title = strings.TrimSpace(detail.Name)
		if isEpOrSeries {
			info.SeriesName = fallbackStr(detail.SeriesName, detail.Name)
		}
		info.Year = detail.ProductionYear
		info.Overview = strings.TrimSpace(detail.Overview)
		info.CommunityRating = detail.CommunityRating
		if len(detail.Genres) > 0 {
			info.Genres = append([]string(nil), detail.Genres...)
		}
		if len(detail.ProductionLocations) > 0 {
			info.ProductionLocations = append([]string(nil), detail.ProductionLocations...)
		}
		extractTechMetadata(info, detail)
		if info.LibraryID == "" && detail.Path != "" {
			info.LibraryID, info.LibraryName = m.ResolveLibrary(ctx, detail.ID, info.SeriesID, detail.Path)
		}
	}
	// For Episodes, if detail was the parent Series, also probe the Episode itself for video resolution/codec/size/group.
	if isEpOrSeries && strings.TrimSpace(itemID) != "" && strings.TrimSpace(itemID) != targetID && info.Quality == "" {
		qCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
		epDetail, err := m.emby.GetItemDetail(qCtx, strings.TrimSpace(itemID))
		cancel()
		if err == nil && epDetail != nil {
			extractTechMetadata(info, epDetail)
		}
	}

	// Fetch poster image bytes: prefer Series Primary poster for TV/Episodes, Movie Primary poster for Movies.
	imgCandidates := make([]string, 0, 2)
	if targetID != "" {
		imgCandidates = append(imgCandidates, targetID)
	}
	if rawID := strings.TrimSpace(itemID); rawID != "" && rawID != targetID {
		imgCandidates = append(imgCandidates, rawID)
	}
	for _, cid := range imgCandidates {
		imgCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
		raw, fname, err := m.emby.FetchItemImage(imgCtx, cid, "Primary", 600)
		cancel()
		if err == nil && len(raw) > 0 {
			info.PosterBytes = raw
			info.PosterFilename = fname
			break
		}
	}

	// Optional TMDB poster fallback if Emby has no poster yet.
	if len(info.PosterBytes) == 0 && m.tmdb != nil && m.tmdb.Configured() && detail != nil && detail.ProviderIDs != nil {
		tmdbID := strings.TrimSpace(detail.ProviderIDs["Tmdb"])
		if tmdbID == "" {
			tmdbID = strings.TrimSpace(detail.ProviderIDs["tmdb"])
		}
		if tmdbNum, err := strconv.Atoi(tmdbID); err == nil && tmdbNum > 0 {
			tCtx, cancel := context.WithTimeout(ctx, 6*time.Second)
			var posterPath string
			if isEpOrSeries {
				if tv, err := m.tmdb.GetTV(tCtx, tmdbNum); err == nil && tv != nil {
					posterPath = tv.PosterPath
				}
			} else {
				if mv, err := m.tmdb.GetMovie(tCtx, tmdbNum); err == nil && mv != nil {
					posterPath = mv.PosterPath
				}
			}
			cancel()
			if posterPath != "" {
				posterURL := m.tmdb.PosterURL(posterPath, "w500")
				if raw, fname := m.downloadRemoteImage(ctx, posterURL); len(raw) > 0 {
					info.PosterBytes = raw
					info.PosterFilename = fname
				}
			}
		}
	}

	// Compose a compact landscape card (blurred background + smaller centered poster)
	// so Telegram renders the poster noticeably smaller under the caption.
	if len(info.PosterBytes) > 0 {
		if card := buildPosterCard(info.PosterBytes); len(card) > 0 {
			info.PosterBytes = card
			info.PosterFilename = "poster-card.jpg"
		}
	}

	return info, nil
}

func (m *EmbyMediaLookup) downloadRemoteImage(ctx context.Context, imgURL string) ([]byte, string) {
	if !strings.HasPrefix(imgURL, "https://image.tmdb.org/") {
		return nil, ""
	}
	reqCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, imgURL, nil)
	if err != nil {
		return nil, ""
	}
	resp, err := m.httpClient.Do(req)
	if err != nil {
		return nil, ""
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, ""
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 5<<20))
	if err != nil || len(raw) == 0 {
		return nil, ""
	}
	return raw, "poster.jpg"
}

// formatEpisodeRanges compacts sorted episodes into readable labels such as "S01E01-E09" or "S01E01, S01E03".
func formatEpisodeRanges(eps []*Event) string {
	if len(eps) == 0 {
		return ""
	}
	sorted := make([]*Event, len(eps))
	copy(sorted, eps)
	sort.Slice(sorted, func(i, j int) bool {
		if sorted[i].SeasonNumber != sorted[j].SeasonNumber {
			return sorted[i].SeasonNumber < sorted[j].SeasonNumber
		}
		return sorted[i].EpisodeNumber < sorted[j].EpisodeNumber
	})

	// If all episodes have valid positive season & episode numbers, compact contiguous runs.
	allNumeric := true
	for _, ep := range sorted {
		if ep.SeasonNumber <= 0 || ep.EpisodeNumber <= 0 {
			allNumeric = false
			break
		}
	}
	if !allNumeric {
		codes := make([]string, 0, len(sorted))
		for _, ep := range sorted {
			codes = append(codes, ep.EpisodeCode())
		}
		if len(codes) > 8 {
			return strings.Join(codes[:8], ", ") + fmt.Sprintf(" 等 %d 集", len(codes))
		}
		return strings.Join(codes, ", ")
	}

	type seg struct {
		season int
		start  int
		end    int
	}
	segs := make([]seg, 0, len(sorted))
	for _, ep := range sorted {
		if len(segs) == 0 {
			segs = append(segs, seg{season: ep.SeasonNumber, start: ep.EpisodeNumber, end: ep.EpisodeNumber})
			continue
		}
		last := &segs[len(segs)-1]
		if ep.SeasonNumber == last.season && ep.EpisodeNumber <= last.end+1 {
			if ep.EpisodeNumber > last.end {
				last.end = ep.EpisodeNumber
			}
		} else {
			segs = append(segs, seg{season: ep.SeasonNumber, start: ep.EpisodeNumber, end: ep.EpisodeNumber})
		}
	}

	parts := make([]string, 0, len(segs))
	for _, s := range segs {
		if s.start == s.end {
			parts = append(parts, fmt.Sprintf("S%02dE%02d", s.season, s.start))
		} else {
			parts = append(parts, fmt.Sprintf("S%02dE%02d-S%02dE%02d", s.season, s.start, s.season, s.end))
		}
	}
	return strings.Join(parts, ", ")
}

// buildEmbyItemLink builds the absolute item URL for notification buttons.
// The style selects between the Emby 4.x hash router and FBZ's history-mode
// SPA routes (see gateway/emby.BuildItemURL).
func buildEmbyItemLink(base, itemID, itemType string, style emby.EmbyLinkStyle) string {
	return emby.BuildItemURL(style, base, itemID, itemType)
}
