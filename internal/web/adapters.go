package web

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"mediahub-go/internal/domain/analytics"
	"mediahub-go/internal/domain/community"
	"mediahub-go/internal/domain/ingestion"
	"mediahub-go/internal/domain/library"
	"mediahub-go/internal/domain/notify"
	"mediahub-go/internal/domain/ops"
	"mediahub-go/internal/domain/plugins"
	"mediahub-go/internal/domain/ptsub"
	"mediahub-go/internal/domain/sysops"
	"mediahub-go/internal/gateway/cloud115"
	"mediahub-go/internal/gateway/cms"
	"mediahub-go/internal/gateway/emby"
	"mediahub-go/internal/gateway/moviepilot"
	"mediahub-go/internal/gateway/quark"
	"mediahub-go/internal/gateway/tmdb"
	"mediahub-go/internal/platform/db"
	"mediahub-go/internal/platform/logx"
	"mediahub-go/internal/platform/playback"
	"mediahub-go/internal/platform/throttle"
)

// EmbyAnalyticsAdapter adapts an emby.Client (*emby.HTTPClient) to analytics.EmbyProvider
// without introducing a direct dependency from analytics onto gateway/emby.
type EmbyAnalyticsAdapter struct {
	client emby.Client

	// linkStyle/linkBase drive FBZ-aware jump URLs (ItemUrl) on dashboard cards.
	linkStyle EmbyLinkStyle
	linkBase  string

	// legacyUsers resolves pre-FBZ Emby user IDs (32-hex) to display names by
	// reading the local Emby users.db; nil or empty-path disables the bridge.
	legacyUsers *LegacyEmbyUserDirectory

	// legacy item resolution cache (old Emby numeric ID → current FBZ item).
	legacyMu       sync.Mutex
	legacyItems    map[string]legacyItemCacheEntry
	legacyTitleHit map[string]legacyTitleCacheEntry

	// short-lived user directory cache so paginated playback queries don't
	// hammer /Users on every page.
	usersCacheMu sync.Mutex
	usersCache   []analytics.EmbyUserBrief
	usersCacheAt time.Time

	// short-lived R18 library metadata snapshot cache (IDs + directory roots)
	// used by FilterAdultItems.
	adultLibMu       sync.Mutex
	adultLibCached   *adultLibrarySnapshot
	adultLibCachedAt time.Time
	adultNowFn       func() time.Time
}

const embyUsersCacheTTL = 60 * time.Second

type legacyItemCacheEntry struct {
	res       analytics.LegacyItemResolution
	expiresAt time.Time
}

type legacyTitleCacheEntry struct {
	hit       *emby.MediaItem
	expiresAt time.Time
}

const (
	legacyItemCacheTTL  = 30 * time.Minute
	legacyMissCacheTTL  = 10 * time.Minute
	legacyTitleCacheTTL = 30 * time.Minute
)

var (
	_ analytics.EmbyProvider        = (*EmbyAnalyticsAdapter)(nil)
	_ analytics.LibraryListProvider = (*EmbyAnalyticsAdapter)(nil)
)

// NewEmbyAnalyticsAdapter constructs an EmbyAnalyticsAdapter.
func NewEmbyAnalyticsAdapter(client emby.Client) *EmbyAnalyticsAdapter {
	return &EmbyAnalyticsAdapter{client: client}
}

// ConfigureLinkStyle sets the media-server link style/base used for dashboard
// ItemUrl fields. Safe to call before serving; zero values keep Emby-style URLs.
func (a *EmbyAnalyticsAdapter) ConfigureLinkStyle(style EmbyLinkStyle, base string) {
	if a == nil {
		return
	}
	a.linkStyle = style
	a.linkBase = strings.TrimRight(strings.TrimSpace(base), "/")
}

// SetLegacyUserDirectory attaches the legacy Emby users.db bridge used to
// resolve pre-FBZ playback user IDs to display names.
func (a *EmbyAnalyticsAdapter) SetLegacyUserDirectory(d *LegacyEmbyUserDirectory) {
	if a == nil {
		return
	}
	a.legacyUsers = d
}

// MultiEmbyAnalyticsAdapter merges live playback sessions from a primary Emby
// server with one or more Emby-compatible servers (for example FBZ), while
// delegating catalog metrics to the primary server.
type MultiEmbyAnalyticsAdapter struct {
	primary analytics.EmbyProvider
	extra   []analytics.EmbyProvider
}

var (
	_ analytics.EmbyProvider        = (*MultiEmbyAnalyticsAdapter)(nil)
	_ analytics.LibraryListProvider = (*MultiEmbyAnalyticsAdapter)(nil)
)

// NewMultiEmbyAnalyticsAdapter builds an adapter that reads library/user/recent
// metrics from primary and merges active sessions from primary + extra.
func NewMultiEmbyAnalyticsAdapter(primary analytics.EmbyProvider, extra ...analytics.EmbyProvider) *MultiEmbyAnalyticsAdapter {
	return &MultiEmbyAnalyticsAdapter{primary: primary, extra: extra}
}

func (a *MultiEmbyAnalyticsAdapter) GetLibraryCounts(ctx context.Context) (analytics.LibraryCounts, error) {
	if a == nil || a.primary == nil {
		return analytics.LibraryCounts{Libraries: []analytics.LibraryInfo{}}, nil
	}
	return a.primary.GetLibraryCounts(ctx)
}

func (a *MultiEmbyAnalyticsAdapter) GetLibraries(ctx context.Context) ([]analytics.LibraryInfo, error) {
	if a == nil || a.primary == nil {
		return []analytics.LibraryInfo{}, nil
	}
	if lp, ok := a.primary.(analytics.LibraryListProvider); ok && lp != nil {
		return lp.GetLibraries(ctx)
	}
	counts, err := a.primary.GetLibraryCounts(ctx)
	if err != nil {
		return nil, err
	}
	if counts.Libraries == nil {
		return []analytics.LibraryInfo{}, nil
	}
	return counts.Libraries, nil
}

func (a *MultiEmbyAnalyticsAdapter) GetUserCount(ctx context.Context) (int, error) {
	if a == nil || a.primary == nil {
		return 0, nil
	}
	return a.primary.GetUserCount(ctx)
}

// GetUsers implements analytics.EmbyUsersProvider by merging the primary Emby
// user directory with any extra provider that can expose users.
func (a *MultiEmbyAnalyticsAdapter) GetUsers(ctx context.Context) ([]analytics.EmbyUserBrief, error) {
	if a == nil {
		return []analytics.EmbyUserBrief{}, nil
	}
	out := make([]analytics.EmbyUserBrief, 0)
	seen := make(map[string]struct{})
	add := func(users []analytics.EmbyUserBrief) {
		for _, u := range users {
			id := strings.TrimSpace(u.ID)
			if id == "" {
				continue
			}
			if _, dup := seen[id]; dup {
				continue
			}
			seen[id] = struct{}{}
			out = append(out, u)
		}
	}
	var primaryErr error
	if up, ok := a.primary.(analytics.EmbyUsersProvider); ok && up != nil {
		users, err := up.GetUsers(ctx)
		if err != nil {
			primaryErr = err
		} else {
			add(users)
		}
	}
	for _, extra := range a.extra {
		up, ok := extra.(analytics.EmbyUsersProvider)
		if !ok || up == nil {
			continue
		}
		if users, err := up.GetUsers(ctx); err == nil {
			add(users)
		}
	}
	if len(out) == 0 && primaryErr != nil {
		return nil, primaryErr
	}
	return out, nil
}

func (a *MultiEmbyAnalyticsAdapter) GetRecentlyAdded(ctx context.Context, limit int) ([]analytics.RecentMediaItem, error) {
	if a == nil || a.primary == nil {
		return []analytics.RecentMediaItem{}, nil
	}
	return a.primary.GetRecentlyAdded(ctx, limit)
}

// ResolveRecentPosters delegates poster resolution to the primary Emby adapter.
func (a *MultiEmbyAnalyticsAdapter) ResolveRecentPosters(ctx context.Context, itemIDs []string) (map[string]analytics.ItemPosterInfo, error) {
	if a == nil || a.primary == nil {
		return map[string]analytics.ItemPosterInfo{}, nil
	}
	if resolver, ok := a.primary.(analytics.RecentPosterResolver); ok {
		return resolver.ResolveRecentPosters(ctx, itemIDs)
	}
	return map[string]analytics.ItemPosterInfo{}, nil
}

// ResolveLegacyItems delegates legacy-ID resolution to the primary adapter
// (only the primary server can search its own catalog).
func (a *MultiEmbyAnalyticsAdapter) ResolveLegacyItems(ctx context.Context, rows []analytics.LegacyItemRow) (map[string]analytics.LegacyItemResolution, error) {
	if a == nil || a.primary == nil {
		return map[string]analytics.LegacyItemResolution{}, nil
	}
	if resolver, ok := a.primary.(analytics.LegacyItemResolver); ok {
		return resolver.ResolveLegacyItems(ctx, rows)
	}
	return map[string]analytics.LegacyItemResolution{}, nil
}

func (a *MultiEmbyAnalyticsAdapter) Ping(ctx context.Context) error {
	if a == nil || a.primary == nil {
		return nil
	}
	return a.primary.Ping(ctx)
}

func (a *MultiEmbyAnalyticsAdapter) GetActiveSessions(ctx context.Context) ([]analytics.ActiveSession, error) {
	if a == nil {
		return []analytics.ActiveSession{}, nil
	}
	providers := make([]analytics.EmbyProvider, 0, len(a.extra)+1)
	if a.primary != nil {
		providers = append(providers, a.primary)
	}
	providers = append(providers, a.extra...)
	out := make([]analytics.ActiveSession, 0)
	seen := make(map[string]bool)
	var firstErr error
	for i, p := range providers {
		if p == nil {
			continue
		}
		sessions, err := p.GetActiveSessions(ctx)
		if err != nil {
			if i == 0 && firstErr == nil {
				firstErr = err
			}
			continue
		}
		for _, sess := range sessions {
			if sess.SessionID != "" {
				if seen[sess.SessionID] {
					continue
				}
				seen[sess.SessionID] = true
			}
			out = append(out, sess)
		}
	}
	if len(out) == 0 && firstErr != nil {
		return nil, firstErr
	}
	return out, nil
}

// FBZLiveAdapter reads FBZ's admin live-activity endpoint and adapts it to
// analytics.EmbyProvider so FBZ playback can appear in MediaHub's "now playing".
type FBZLiveAdapter struct {
	baseURL string
	token   string
	client  *http.Client
}

var (
	_ analytics.EmbyProvider        = (*FBZLiveAdapter)(nil)
	_ analytics.LibraryListProvider = (*FBZLiveAdapter)(nil)
)

// NewFBZLiveAdapter constructs a live-sessions provider for an FBZ instance.
func NewFBZLiveAdapter(baseURL, token string) *FBZLiveAdapter {
	return &FBZLiveAdapter{
		baseURL: strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		token:   strings.TrimSpace(token),
		client:  &http.Client{Timeout: 8 * time.Second},
	}
}

type fbzNowPlaying struct {
	PlaybackSessionID string  `json:"playbackSessionId"`
	SessionID         string  `json:"sessionId"`
	UserID            string  `json:"userId"`
	Username          string  `json:"username"`
	DisplayName       *string `json:"displayName"`
	ClientName        *string `json:"clientName"`
	DeviceName        *string `json:"deviceName"`
	RemoteAddr        string  `json:"remoteAddr"`
	ItemID            string  `json:"itemId"`
	ItemType          string  `json:"itemType"`
	Title             string  `json:"title"`
	SeriesID          *string `json:"seriesId"`
	SeriesTitle       *string `json:"seriesTitle"`
	PosterItemID      *string `json:"posterItemId"`
	PlayMethod        string  `json:"playMethod"`
	IsPaused          bool    `json:"isPaused"`
	PositionTicks     int64   `json:"positionTicks"`
	RuntimeTicks      int64   `json:"runtimeTicks"`
}

type fbzLiveResponse struct {
	NowPlaying []fbzNowPlaying `json:"nowPlaying"`
}

func (a *FBZLiveAdapter) fetch(ctx context.Context) ([]fbzNowPlaying, error) {
	if a == nil || a.baseURL == "" || a.token == "" {
		return nil, emby.ErrNotConfigured
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.baseURL+"/api/admin/activity/live", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", mediaHubUserAgent)
	req.Header.Set("X-Emby-Token", a.token)
	resp, err := a.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("fbz live: status %d", resp.StatusCode)
	}
	var out fbzLiveResponse
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, fmt.Errorf("fbz live: decode: %w", err)
	}
	return out.NowPlaying, nil
}

func fbzFirstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func fbzDeref(v *string) string {
	if v == nil {
		return ""
	}
	return *v
}

func fbzTitleCaseItemType(v string) string {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "movie":
		return "Movie"
	case "episode":
		return "Episode"
	case "series":
		return "Series"
	case "season":
		return "Season"
	case "boxset":
		return "BoxSet"
	default:
		return v
	}
}

func (a *FBZLiveAdapter) GetActiveSessions(ctx context.Context) ([]analytics.ActiveSession, error) {
	items, err := a.fetch(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]analytics.ActiveSession, 0, len(items))
	for _, it := range items {
		sid := fbzFirstNonEmpty(it.PlaybackSessionID, it.SessionID)
		user := fbzFirstNonEmpty(fbzDeref(it.DisplayName), it.Username)
		client := fbzFirstNonEmpty(fbzDeref(it.ClientName), "FBZ")
		imgID := fbzFirstNonEmpty(fbzDeref(it.PosterItemID), it.ItemID)
		out = append(out, analytics.ActiveSession{
			SessionID:          sid,
			UserID:             it.UserID,
			UserName:           user,
			Client:             client,
			DeviceName:         fbzDeref(it.DeviceName),
			ItemID:             it.ItemID,
			ItemName:           it.Title,
			ItemType:           fbzTitleCaseItemType(it.ItemType),
			SeriesName:         fbzDeref(it.SeriesTitle),
			SeriesID:           fbzDeref(it.SeriesID),
			PrimaryImageItemID: imgID,
			RunTimeTicks:       it.RuntimeTicks,
			PositionTicks:      it.PositionTicks,
			PlaybackMethod:     it.PlayMethod,
			IsPaused:           it.IsPaused,
			RemoteAddress:      it.RemoteAddr,
		})
	}
	return out, nil
}

func (a *FBZLiveAdapter) GetLibraryCounts(ctx context.Context) (analytics.LibraryCounts, error) {
	return analytics.LibraryCounts{Libraries: []analytics.LibraryInfo{}}, nil
}

func (a *FBZLiveAdapter) GetLibraries(ctx context.Context) ([]analytics.LibraryInfo, error) {
	return []analytics.LibraryInfo{}, nil
}

func (a *FBZLiveAdapter) GetUserCount(ctx context.Context) (int, error) { return 0, nil }

func (a *FBZLiveAdapter) GetRecentlyAdded(ctx context.Context, limit int) ([]analytics.RecentMediaItem, error) {
	return []analytics.RecentMediaItem{}, nil
}

func (a *FBZLiveAdapter) Ping(ctx context.Context) error {
	_, err := a.fetch(ctx)
	return err
}

func (a *EmbyAnalyticsAdapter) Ping(ctx context.Context) error {
	if a == nil || a.client == nil || !a.client.Configured() {
		return emby.ErrNotConfigured
	}
	return a.client.Ping(ctx)
}

func (a *EmbyAnalyticsAdapter) GetLibraryCounts(ctx context.Context) (analytics.LibraryCounts, error) {
	if a == nil || a.client == nil || !a.client.Configured() {
		return analytics.LibraryCounts{Libraries: []analytics.LibraryInfo{}}, emby.ErrNotConfigured
	}
	counts, err := a.client.GetItemCounts(ctx)
	if err != nil {
		return analytics.LibraryCounts{Libraries: []analytics.LibraryInfo{}}, err
	}

	out := analytics.LibraryCounts{
		Movies:     counts.MovieCount,
		Series:     counts.SeriesCount,
		Episodes:   counts.EpisodeCount,
		TotalItems: counts.ItemCount,
		Libraries:  []analytics.LibraryInfo{},
	}
	if out.TotalItems == 0 {
		out.TotalItems = out.Movies + out.Series + out.Episodes
	}

	if folders, vfErr := a.orderedVirtualFolders(ctx); vfErr == nil {
		libs := make([]analytics.LibraryInfo, 0, len(folders))
		// Emby's /Items/Counts only returns server-wide totals; per-library counts
		// must come from each folder's recursive item count. FBZ answers each of
		// those in ~0.5-1s, so the 17 folders are queried concurrently (bounded) —
		// serialising them used to add 10s+ to every dashboard build.
		counts := make([]int, len(folders))
		sem := make(chan struct{}, 6)
		var wg sync.WaitGroup
		folderCounter, hasCounter := a.client.(interface {
			GetLibraryFolderTotal(ctx context.Context, folderID string) (int, error)
		})
		if hasCounter {
			for i, vf := range folders {
				wg.Add(1)
				go func(i int, folderID string) {
					defer wg.Done()
					select {
					case sem <- struct{}{}:
						defer func() { <-sem }()
					case <-ctx.Done():
						return
					}
					if cnt, err := folderCounter.GetLibraryFolderTotal(ctx, folderID); err == nil {
						counts[i] = cnt
					}
				}(i, vf.ItemID)
			}
			wg.Wait()
		}
		for i, vf := range folders {
			libs = append(libs, analytics.LibraryInfo{
				ID:        vf.ItemID,
				Name:      vf.Name,
				Type:      vf.CollectionType,
				ItemCount: counts[i],
			})
		}
		out.Libraries = libs
	}

	return out, nil
}

// GetLibraries returns ordered library metadata from /Library/VirtualFolders
// without calling /Items/Counts or per-folder recursive item count endpoints.
func (a *EmbyAnalyticsAdapter) GetLibraries(ctx context.Context) ([]analytics.LibraryInfo, error) {
	if a == nil || a.client == nil || !a.client.Configured() {
		return []analytics.LibraryInfo{}, emby.ErrNotConfigured
	}
	folders, err := a.orderedVirtualFolders(ctx)
	if err != nil {
		return []analytics.LibraryInfo{}, err
	}
	libs := make([]analytics.LibraryInfo, 0, len(folders))
	for _, vf := range folders {
		libs = append(libs, analytics.LibraryInfo{
			ID:   vf.ItemID,
			Name: vf.Name,
			Type: vf.CollectionType,
		})
	}
	return libs, nil
}

func (a *EmbyAnalyticsAdapter) GetUserCount(ctx context.Context) (int, error) {
	if a == nil || a.client == nil || !a.client.Configured() {
		return 0, emby.ErrNotConfigured
	}
	users, err := a.client.GetUsers(ctx)
	if err != nil {
		return 0, err
	}
	return len(users), nil
}

// orderedVirtualFolders returns the server's libraries in the owner's configured
// home order (FBZ/Emby Configuration.OrderedViews), falling back to the server
// default order when the client does not support ordered folders.
func (a *EmbyAnalyticsAdapter) orderedVirtualFolders(ctx context.Context) ([]emby.VirtualFolder, error) {
	if ordered, ok := a.client.(interface {
		GetOrderedVirtualFolders(ctx context.Context) ([]emby.VirtualFolder, error)
	}); ok {
		return ordered.GetOrderedVirtualFolders(ctx)
	}
	return a.client.GetVirtualFolders(ctx)
}

// GetUsers implements analytics.EmbyUsersProvider for /api/dashboard/init.
//
// The directory merges the current server's users (FBZ UUIDs) with the legacy
// Emby users.db map (32-hex IDs) so playback rows written during the Emby era
// still resolve to real display names instead of 「未知用户」.
func (a *EmbyAnalyticsAdapter) GetUsers(ctx context.Context) ([]analytics.EmbyUserBrief, error) {
	if a == nil || a.client == nil || !a.client.Configured() {
		return []analytics.EmbyUserBrief{}, emby.ErrNotConfigured
	}
	a.usersCacheMu.Lock()
	if a.usersCache != nil && time.Since(a.usersCacheAt) < embyUsersCacheTTL {
		cp := make([]analytics.EmbyUserBrief, len(a.usersCache))
		copy(cp, a.usersCache)
		a.usersCacheMu.Unlock()
		return cp, nil
	}
	a.usersCacheMu.Unlock()

	users, err := a.client.GetUsers(ctx)
	if err != nil {
		a.usersCacheMu.Lock()
		if len(a.usersCache) > 0 {
			cp := make([]analytics.EmbyUserBrief, len(a.usersCache))
			copy(cp, a.usersCache)
			a.usersCacheMu.Unlock()
			return cp, nil
		}
		a.usersCacheMu.Unlock()
		return nil, err
	}
	out := make([]analytics.EmbyUserBrief, 0, len(users))
	seen := make(map[string]struct{}, len(users))
	for _, u := range users {
		id := strings.TrimSpace(u.ID)
		if id == "" {
			continue
		}
		seen[strings.ToLower(id)] = struct{}{}
		out = append(out, analytics.EmbyUserBrief{
			ID:   u.ID,
			Name: u.Name,
		})
	}
	if a.legacyUsers != nil {
		for id, name := range a.legacyUsers.Directory(ctx) {
			id = strings.TrimSpace(id)
			name = strings.TrimSpace(name)
			if id == "" || name == "" {
				continue
			}
			if _, dup := seen[strings.ToLower(id)]; dup {
				continue
			}
			seen[strings.ToLower(id)] = struct{}{}
			out = append(out, analytics.EmbyUserBrief{ID: id, Name: name})
		}
	}
	a.usersCacheMu.Lock()
	a.usersCache = make([]analytics.EmbyUserBrief, len(out))
	copy(a.usersCache, out)
	a.usersCacheAt = time.Now()
	a.usersCacheMu.Unlock()
	return out, nil
}

func (a *EmbyAnalyticsAdapter) GetActiveSessions(ctx context.Context) ([]analytics.ActiveSession, error) {
	if a == nil || a.client == nil || !a.client.Configured() {
		return []analytics.ActiveSession{}, emby.ErrNotConfigured
	}
	sessions, err := a.client.GetActiveSessions(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]analytics.ActiveSession, 0, len(sessions))
	for _, s := range sessions {
		if s.NowPlayingItem == nil {
			continue
		}
		as := analytics.ActiveSession{
			SessionID:          s.ID,
			UserID:             s.UserID,
			UserName:           s.UserName,
			Client:             s.Client,
			DeviceName:         s.DeviceName,
			ItemID:             s.NowPlayingItem.ID,
			ItemName:           s.NowPlayingItem.Name,
			ItemType:           s.NowPlayingItem.Type,
			SeriesName:         s.NowPlayingItem.SeriesName,
			SeriesID:           s.NowPlayingItem.SeriesID,
			ParentID:           s.NowPlayingItem.ParentID,
			PrimaryImageItemID: s.NowPlayingItem.PrimaryImageItemID,
			RunTimeTicks:       s.NowPlayingItem.RunTimeTicks,
			RemoteAddress:      s.RemoteEndPoint,
		}
		if s.PlayState != nil {
			as.PlaybackMethod = s.PlayState.PlayMethod
			as.IsPaused = s.PlayState.IsPaused
			as.PositionTicks = s.PlayState.PositionTicks
		}
		out = append(out, as)
	}
	return out, nil
}

func (a *EmbyAnalyticsAdapter) GetRecentlyAdded(ctx context.Context, limit int) ([]analytics.RecentMediaItem, error) {
	if a == nil || a.client == nil || !a.client.Configured() {
		return []analytics.RecentMediaItem{}, emby.ErrNotConfigured
	}
	items, err := a.client.GetLatestItems(ctx, "", "", limit)
	if err != nil {
		return nil, err
	}
	out := make([]analytics.RecentMediaItem, 0, len(items))
	for _, it := range items {
		imgTag := ""
		if it.ImageTags != nil {
			imgTag = strings.TrimSpace(it.ImageTags["Primary"])
		}
		tmdbID := ""
		if it.ProviderIDs != nil {
			tmdbID = strings.TrimSpace(it.ProviderIDs["Tmdb"])
			if tmdbID == "" {
				tmdbID = strings.TrimSpace(it.ProviderIDs["tmdb"])
			}
		}
		out = append(out, analytics.RecentMediaItem{
			ID:                    it.ID,
			Name:                  it.Name,
			Type:                  it.Type,
			SeriesID:              it.SeriesID,
			SeriesName:            it.SeriesName,
			SeasonIndex:           it.ParentIndexNumber,
			EpisodeIndex:          it.IndexNumber,
			Year:                  it.ProductionYear,
			DateAdded:             it.DateCreated,
			ImageTag:              imgTag,
			SeriesPrimaryImageTag: strings.TrimSpace(it.SeriesPrimaryImageTag),
			Overview:              it.Overview,
			TmdbID:                tmdbID,
			IsAdult:               it.IsAdult,
			OfficialRating:        strings.TrimSpace(it.OfficialRating),
			Path:                  strings.TrimSpace(it.Path),
			LibraryID:             strings.TrimSpace(it.ParentID),
			Genres:                append([]string(nil), it.Genres...),
		})
	}
	return out, nil
}

type embyBatchItemGetter interface {
	GetItemsByIDs(ctx context.Context, ids []string) ([]emby.MediaItem, error)
}

// ResolveRecentPosters maps recent playback items to the poster item and image
// tag that should be shown in dashboard cards. Episodes use their series poster
// instead of the 16:9 episode still so portrait cards are not cropped to a face.
func (a *EmbyAnalyticsAdapter) ResolveRecentPosters(ctx context.Context, itemIDs []string) (map[string]analytics.ItemPosterInfo, error) {
	out := make(map[string]analytics.ItemPosterInfo, len(itemIDs))
	if a == nil || a.client == nil || !a.client.Configured() || len(itemIDs) == 0 {
		return out, nil
	}
	ids := make([]string, 0, len(itemIDs))
	seen := make(map[string]struct{}, len(itemIDs))
	for _, id := range itemIDs {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		return out, nil
	}
	const (
		batchPosterTimeout    = 4 * time.Second
		fallbackPosterMaxIDs  = 8
		fallbackPosterTimeout = 2500 * time.Millisecond
	)
	var items []emby.MediaItem
	needFallback := true
	if batch, ok := a.client.(embyBatchItemGetter); ok {
		batchCtx, cancel := context.WithTimeout(ctx, batchPosterTimeout)
		batchItems, err := batch.GetItemsByIDs(batchCtx, ids)
		cancel()
		if err == nil {
			items = batchItems
			needFallback = false
		}
	}
	if needFallback {
		fallbackIDs := ids
		if len(fallbackIDs) > fallbackPosterMaxIDs {
			fallbackIDs = fallbackIDs[:fallbackPosterMaxIDs]
		}
		fallbackCtx, cancel := context.WithTimeout(ctx, fallbackPosterTimeout)
		defer cancel()
		items = make([]emby.MediaItem, 0, len(fallbackIDs))
		for _, id := range fallbackIDs {
			if fallbackCtx.Err() != nil {
				break
			}
			if item, err := a.client.GetItemDetail(fallbackCtx, id); err == nil && item != nil {
				items = append(items, *item)
			}
		}
	}
	for _, item := range items {
		seriesID := strings.TrimSpace(item.SeriesID)
		seriesName := strings.TrimSpace(item.SeriesName)
		info := analytics.ItemPosterInfo{
			SeriesID:   seriesID,
			SeriesName: seriesName,
			ItemType:   strings.TrimSpace(item.Type),
		}
		primaryTag := ""
		if item.ImageTags != nil {
			primaryTag = strings.TrimSpace(item.ImageTags["Primary"])
		}
		seriesTag := strings.TrimSpace(item.SeriesPrimaryImageTag)
		if strings.EqualFold(item.Type, "Episode") && seriesID != "" && seriesTag != "" {
			info.PosterItemID = seriesID
			info.ImageTag = seriesTag
		} else if strings.EqualFold(item.Type, "Episode") && seriesID != "" && primaryTag == "" {
			info.PosterItemID = seriesID
		} else if primaryTag != "" {
			info.PosterItemID = item.ID
			info.ImageTag = primaryTag
		}
		out[item.ID] = info
	}
	return out, nil
}

// ResolveLegacyItems implements analytics.LegacyItemResolver: it maps legacy
// (pre-FBZ Emby) playback item identifiers to current FBZ items by title search.
//
// FBZ items are UUID-keyed, so old Emby numeric IDs can never resolve by ID
// alone. The legacy ItemName written by the old webhook contains the series or
// movie title (often with a " - sXXeXX - …" episode suffix), which is extracted
// and searched against FBZ; exact title matches win, otherwise the first result
// is used. Episode rows resolve to their series (the FBZ jump target and poster
// for an episode are the series page/poster). Results are cached per legacy ID
// (30 min) and per searched title (30 min hits / 10 min misses) so repeated
// dashboard refreshes do not hammer FBZ. Unmappable rows return Mapped=false so
// the caller can degrade safely instead of emitting dead links.
func (a *EmbyAnalyticsAdapter) ResolveLegacyItems(ctx context.Context, rows []analytics.LegacyItemRow) (map[string]analytics.LegacyItemResolution, error) {
	out, _, err := a.resolveLegacyItems(ctx, rows)
	return out, err
}

func (a *EmbyAnalyticsAdapter) resolveLegacyItems(ctx context.Context, rows []analytics.LegacyItemRow) (map[string]analytics.LegacyItemResolution, bool, error) {
	out := make(map[string]analytics.LegacyItemResolution, len(rows))
	if a == nil || a.client == nil || !a.client.Configured() || len(rows) == 0 {
		return out, false, nil
	}
	now := time.Now()
	pending := make([]analytics.LegacyItemRow, 0, len(rows))
	a.legacyMu.Lock()
	if a.legacyItems == nil {
		a.legacyItems = make(map[string]legacyItemCacheEntry)
	}
	if a.legacyTitleHit == nil {
		a.legacyTitleHit = make(map[string]legacyTitleCacheEntry)
	}
	for _, row := range rows {
		id := strings.TrimSpace(row.ItemID)
		if id == "" {
			continue
		}
		if ent, ok := a.legacyItems[id]; ok && now.Before(ent.expiresAt) {
			out[id] = ent.res
			continue
		}
		pending = append(pending, row)
	}
	a.legacyMu.Unlock()

	anyErr := false
	for _, row := range pending {
		if err := ctx.Err(); err != nil {
			return out, true, err
		}
		id := strings.TrimSpace(row.ItemID)
		res, hadErr := a.resolveOneLegacyItem(ctx, row, now)
		if hadErr {
			anyErr = true
		}
		// Never write a 10-minute negative cache entry when resolution missed
		// due to a transient upstream error or context cancellation.
		if res.Mapped || !hadErr {
			ttl := legacyMissCacheTTL
			if res.Mapped {
				ttl = legacyItemCacheTTL
			}
			a.legacyMu.Lock()
			a.legacyItems[id] = legacyItemCacheEntry{res: res, expiresAt: now.Add(ttl)}
			a.legacyMu.Unlock()
		}
		out[id] = res
	}
	if anyErr {
		if err := ctx.Err(); err != nil {
			return out, true, err
		}
	}
	return out, anyErr, nil
}

func (a *EmbyAnalyticsAdapter) resolveOneLegacyItem(ctx context.Context, row analytics.LegacyItemRow, now time.Time) (analytics.LegacyItemResolution, bool) {
	legacyID := strings.TrimSpace(row.ItemID)
	res := analytics.LegacyItemResolution{LegacyID: legacyID}
	title := legacyTitleFromItemName(row.ItemName)
	if title == "" {
		title = strings.TrimSpace(row.ItemName)
	}
	if title == "" {
		return res, false
	}
	includeTypes := []string{"Movie", "Series"}
	rowType := strings.TrimSpace(row.ItemType)
	if strings.EqualFold(rowType, "Episode") {
		includeTypes = []string{"Series"}
	} else if strings.EqualFold(rowType, "Movie") {
		includeTypes = []string{"Movie"}
	}

	if ctx.Err() != nil {
		return res, true
	}
	hit, hadErr := a.searchLegacyTitle(ctx, title, includeTypes, now)
	if hit == nil {
		// Fallback ladder for noisy legacy titles (e.g. "Jinricp 2024-02-19
		// 01_第一季剪辑1080P60帧"): retry with progressively shorter prefixes.
		for _, alt := range legacyTitleAlternatives(title) {
			if ctx.Err() != nil {
				hadErr = true
				break
			}
			altHit, altErr := a.searchLegacyTitle(ctx, alt, includeTypes, now)
			if altErr {
				hadErr = true
			}
			if altHit != nil {
				hit = altHit
				break
			}
		}
	}
	if hit == nil {
		if ctx.Err() != nil {
			hadErr = true
		}
		return res, hadErr
	}
	res.Mapped = true
	res.ItemID = strings.TrimSpace(hit.ID)
	res.ItemType = strings.TrimSpace(hit.Type)
	if strings.EqualFold(rowType, "Episode") && strings.EqualFold(res.ItemType, "Series") {
		res.SeriesID = res.ItemID
		res.SeriesName = strings.TrimSpace(hit.Name)
	}
	return res, false
}

func (a *EmbyAnalyticsAdapter) searchLegacyTitle(ctx context.Context, title string, includeTypes []string, now time.Time) (*emby.MediaItem, bool) {
	title = strings.TrimSpace(title)
	if title == "" {
		return nil, false
	}
	key := strings.ToLower(title) + "|" + strings.Join(includeTypes, ",")
	a.legacyMu.Lock()
	if ent, ok := a.legacyTitleHit[key]; ok && now.Before(ent.expiresAt) {
		hit := ent.hit
		a.legacyMu.Unlock()
		return hit, false
	}
	a.legacyMu.Unlock()

	if ctx.Err() != nil {
		return nil, true
	}
	queryCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	items, err := a.client.QueryItems(queryCtx, emby.ItemQueryOptions{
		SearchTerm:   title,
		IncludeTypes: includeTypes,
		Recursive:    true,
		Limit:        8,
		Fields:       "ProviderIds,Path,ProductionYear,DateCreated",
	})
	if err != nil {
		// Transport/context errors are not cached: a transient FBZ outage must not
		// poison the miss cache for its full TTL.
		return nil, true
	}
	hit := pickBestLegacyMatch(items, title)
	ttl := legacyMissCacheTTL
	if hit != nil {
		ttl = legacyTitleCacheTTL
	}
	a.legacyMu.Lock()
	a.legacyTitleHit[key] = legacyTitleCacheEntry{hit: hit, expiresAt: now.Add(ttl)}
	a.legacyMu.Unlock()
	return hit, false
}

// legacyTitleCutRe matches the episode markers embedded in legacy ItemName
// values ("… - s01e07 - …", "… - S5, Ep6 - …", "… - S01E07 - …"). The title is
// everything before the first marker.
var legacyTitleCutRe = regexp.MustCompile(`(?i)\s*[-–—]\s*(?:s\d{1,4}\s*e\d{1,4}|S\d{1,4}\s*,\s*Ep?\.?\s*\d{1,4}|S\d{1,4}E\d{1,4})\b`)

// legacyTitleFromItemName extracts the series/movie title from a legacy
// ItemName, stripping the episode marker suffix when present.
func legacyTitleFromItemName(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if loc := legacyTitleCutRe.FindStringIndex(s); loc != nil {
		return strings.TrimSpace(s[:loc[0]])
	}
	return s
}

// legacyTitleAlternatives returns progressively shorter prefixes of a title for
// fuzzy-search fallbacks (before "_", before " - ", first three tokens, first
// token). The similarity guard in pickBestLegacyMatch keeps generic short
// prefixes from matching unrelated items.
func legacyTitleAlternatives(title string) []string {
	var out []string
	seen := map[string]bool{}
	add := func(v string) {
		v = strings.TrimSpace(v)
		if v == "" || v == title || seen[v] {
			return
		}
		seen[v] = true
		out = append(out, v)
	}
	if idx := strings.Index(title, "_"); idx > 0 {
		add(title[:idx])
	}
	if idx := strings.Index(title, " - "); idx > 0 {
		add(title[:idx])
	}
	tokens := strings.Fields(title)
	if len(tokens) >= 3 {
		add(strings.Join(tokens[:3], " "))
	}
	if len(tokens) >= 1 {
		add(tokens[0])
	}
	return out
}

// pickBestLegacyMatch prefers an exact (case/whitespace/separator-insensitive)
// title match; otherwise it accepts the closest containment match. FBZ's search
// is fuzzy and can return unrelated items for garbage queries, so a bare
// "first result" fallback is NOT safe — every candidate must share a meaningful
// substring with the legacy title (either direction) or the row stays unmapped.
func pickBestLegacyMatch(items []emby.MediaItem, title string) *emby.MediaItem {
	if len(items) == 0 {
		return nil
	}
	want := normalizeLegacyTitle(title)
	if want == "" {
		return nil
	}
	// 1) Exact match wins.
	for i := range items {
		if normalizeLegacyTitle(items[i].Name) == want {
			return &items[i]
		}
	}
	// 2) Containment match: prefer the candidate whose normalized length is
	// closest to the query's (the most specific related item).
	var best *emby.MediaItem
	bestDiff := -1
	for i := range items {
		got := normalizeLegacyTitle(items[i].Name)
		if !legacyTitlesRelated(want, got) {
			continue
		}
		diff := absInt(len([]rune(got)) - len([]rune(want)))
		if best == nil || diff < bestDiff {
			best = &items[i]
			bestDiff = diff
		}
	}
	return best
}

// legacyTitlesRelated reports whether two normalized titles share a meaningful
// substring in either direction (minimum 2 runes on the contained side).
func legacyTitlesRelated(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	if a == b {
		return true
	}
	ra, rb := []rune(a), []rune(b)
	if len(ra) >= 2 && containsRunes(ra, rb) {
		return true
	}
	if len(rb) >= 2 && containsRunes(rb, ra) {
		return true
	}
	return false
}

func containsRunes(haystack, needle []rune) bool {
	if len(needle) == 0 || len(needle) > len(haystack) {
		return false
	}
	for i := 0; i+len(needle) <= len(haystack); i++ {
		match := true
		for j := range needle {
			if haystack[i+j] != needle[j] {
				match = false
				break
			}
		}
		if match {
			return true
		}
	}
	return false
}

func absInt(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

// normalizeLegacyTitle lowercases, trims, and strips whitespace and common
// title separators so "Jinricp 2024-02-19 01" and "Jinricp20240219 01" compare
// equal, and CJK punctuation does not break matching.
func normalizeLegacyTitle(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	var b strings.Builder
	for _, r := range s {
		if isLegacyTitleSeparator(r) {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// isLegacyTitleSeparator reports whether r is whitespace or a punctuation
// character that carries no meaning for title comparison.
func isLegacyTitleSeparator(r rune) bool {
	switch r {
	case ' ', '\t', '\n', '\r', '-', '_', '—', '–', '·',
		':', '：', ',', '，', '.', '。', '!', '！', '?', '？',
		'(', ')', '（', '）', '[', ']', '【', '』', '『',
		'\'', '\u201c', '\u201d', '\u2018', '\u2019', '~', '～':
		return true
	}
	return false
}

// PlaybackAnalyticsAdapter adapts *playback.PlaybackReader to analytics.PlaybackReader,
// optionally merging live FBZ playback activity logs when an FBZ source is wired.
type PlaybackAnalyticsAdapter struct {
	reader         *playback.PlaybackReader
	fbz            *FBZPlaybackSource
	userNameLookup func(context.Context, string) string
	nowFn          func() time.Time
}

var _ analytics.PlaybackReader = (*PlaybackAnalyticsAdapter)(nil)

// NewPlaybackAnalyticsAdapter constructs a PlaybackAnalyticsAdapter.
func NewPlaybackAnalyticsAdapter(reader *playback.PlaybackReader) *PlaybackAnalyticsAdapter {
	return &PlaybackAnalyticsAdapter{
		reader: reader,
		nowFn:  func() time.Time { return time.Now().UTC() },
	}
}

// playbackUnavailable reports whether err is the infrastructure-level
// "playback snapshot not created yet" condition (missing source DB, syncer
// never ran). Analytics treats it as "no data yet" — empty payloads — rather
// than a server error, so dashboard/history pages render empty states instead
// of 500s on fresh or playback-less installs.
func playbackUnavailable(err error) bool {
	return err != nil && errors.Is(err, playback.ErrSnapshotUnavailable)
}

func (a *PlaybackAnalyticsAdapter) GetPlaybackTotals(ctx context.Context, since time.Time) (analytics.PlaybackTotals, error) {
	if a == nil || (a.reader == nil && a.fbz == nil) {
		return analytics.PlaybackTotals{}, nil
	}
	var out analytics.PlaybackTotals
	userSet := make(map[string]struct{})
	if a.reader != nil {
		hours := a.nowFn().UTC().Sub(since.UTC()).Hours()
		days := int(math.Ceil(hours / 24.0))
		if days < 1 {
			days = 1
		}
		sum, err := a.reader.GetSummary(ctx, days)
		if err != nil && !playbackUnavailable(err) {
			return analytics.PlaybackTotals{}, err
		}
		if sum != nil {
			out.PlayCount = int(sum.TotalPlays)
			out.DurationSeconds = sum.TotalDurationSeconds
			out.UniqueUsers = int(sum.UniqueUsers)
		}
	}
	if fbzRows := a.fbzRecords(ctx); len(fbzRows) > 0 {
		loc := a.nowFn().Location()
		sinceLocal := since.In(loc)
		fbzUsers := 0
		for _, row := range fbzRows {
			ts, ok := parseHistoryTimestamp(row.DateCreated, loc)
			if !ok || ts.Before(sinceLocal) {
				continue
			}
			out.PlayCount++
			out.DurationSeconds += row.PlayDuration
			key := strings.ToLower(strings.TrimSpace(row.UserName))
			if key == "" {
				key = strings.ToLower(strings.TrimSpace(row.UserID))
			}
			if key != "" {
				if _, seen := userSet[key]; !seen {
					userSet[key] = struct{}{}
					fbzUsers++
				}
			}
		}
		if fbzUsers > out.UniqueUsers {
			out.UniqueUsers = fbzUsers
		}
	}
	out.DurationHours = roundHours2(out.DurationSeconds)
	return out, nil
}

func (a *PlaybackAnalyticsAdapter) GetPlaybackTrend(ctx context.Context, days int) ([]analytics.TrendPoint, error) {
	if a == nil || (a.reader == nil && a.fbz == nil) {
		return []analytics.TrendPoint{}, nil
	}
	byDay := make(map[string]*analytics.TrendPoint)
	if a.reader != nil {
		pts, err := a.reader.GetDailyTrend(ctx, days)
		if err != nil && !playbackUnavailable(err) {
			return nil, err
		}
		for _, pt := range pts {
			cp := analytics.TrendPoint{
				Date:            pt.Date,
				PlayCount:       int(pt.PlayCount),
				DurationSeconds: pt.TotalDurationSeconds,
				UniqueUsers:     int(pt.UniqueUsers),
			}
			byDay[pt.Date] = &cp
		}
	}
	if fbzRows := a.fbzRecords(ctx); len(fbzRows) > 0 {
		loc := a.nowFn().Location()
		cutoff := time.Time{}
		if days > 0 {
			cutoff = a.nowFn().In(loc).AddDate(0, 0, -days)
		}
		dayUsers := make(map[string]map[string]struct{})
		for _, row := range fbzRows {
			ts, ok := parseHistoryTimestamp(row.DateCreated, loc)
			if !ok || (!cutoff.IsZero() && ts.Before(cutoff)) {
				continue
			}
			day := ts.Format("2006-01-02")
			pt, exists := byDay[day]
			if !exists {
				pt = &analytics.TrendPoint{Date: day}
				byDay[day] = pt
			}
			pt.PlayCount++
			pt.DurationSeconds += row.PlayDuration
			if dayUsers[day] == nil {
				dayUsers[day] = make(map[string]struct{})
			}
			uk := strings.ToLower(strings.TrimSpace(row.UserName))
			if uk == "" {
				uk = strings.ToLower(strings.TrimSpace(row.UserID))
			}
			if uk != "" {
				dayUsers[day][uk] = struct{}{}
			}
		}
		for day, uset := range dayUsers {
			if len(uset) > byDay[day].UniqueUsers {
				byDay[day].UniqueUsers = len(uset)
			}
		}
	}
	out := make([]analytics.TrendPoint, 0, len(byDay))
	for _, pt := range byDay {
		pt.DurationHours = roundHours2(pt.DurationSeconds)
		out = append(out, *pt)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Date < out[j].Date })
	return out, nil
}

func (a *PlaybackAnalyticsAdapter) GetTopMovies(ctx context.Context, days int, limit int) ([]analytics.TopItemStat, error) {
	if a == nil || a.reader == nil {
		return []analytics.TopItemStat{}, nil
	}
	items, err := a.reader.GetTopItems(ctx, days, limit)
	if err != nil {
		if playbackUnavailable(err) {
			return []analytics.TopItemStat{}, nil
		}
		return nil, err
	}
	out := make([]analytics.TopItemStat, 0, len(items))
	for _, it := range items {
		out = append(out, analytics.TopItemStat{
			ItemID:          it.ItemID,
			ItemName:        it.ItemName,
			ItemType:        it.ItemType,
			PlayCount:       int(it.PlayCount),
			DurationSeconds: it.TotalDurationSeconds,
			DurationHours:   roundHours2(it.TotalDurationSeconds),
			UniqueUsers:     int(it.UniqueUsers),
		})
	}
	return out, nil
}

// GetTopItemsFiltered implements analytics.FilteredTopItemsProvider for the
// content-ranking page (period window / user / category / exclude filters).
func (a *PlaybackAnalyticsAdapter) GetTopItemsFiltered(ctx context.Context, f analytics.TopItemsFilter) ([]analytics.TopItemStat, error) {
	if a == nil || a.reader == nil {
		return []analytics.TopItemStat{}, nil
	}
	items, err := a.reader.GetTopItemsFiltered(ctx, playback.TopItemsQuery{
		Start:        f.Start,
		End:          f.End,
		UserID:       f.UserID,
		ItemTypes:    f.ItemTypes,
		ExcludeTypes: f.ExcludeTypes,
		SortByTime:   f.SortByTime,
		Limit:        f.Limit,
	})
	if err != nil {
		if playbackUnavailable(err) {
			return []analytics.TopItemStat{}, nil
		}
		return nil, err
	}
	out := make([]analytics.TopItemStat, 0, len(items))
	for _, it := range items {
		out = append(out, analytics.TopItemStat{
			ItemID:          it.ItemID,
			ItemName:        it.ItemName,
			ItemType:        it.ItemType,
			PlayCount:       int(it.PlayCount),
			DurationSeconds: it.TotalDurationSeconds,
			DurationHours:   roundHours2(it.TotalDurationSeconds),
			UniqueUsers:     int(it.UniqueUsers),
		})
	}
	return out, nil
}

func (a *PlaybackAnalyticsAdapter) GetTopUsers(ctx context.Context, days int, limit int) ([]analytics.TopUserStat, error) {
	if a == nil || (a.reader == nil && a.fbz == nil) {
		return []analytics.TopUserStat{}, nil
	}
	fetchLimit := limit * 4
	if fetchLimit < 100 {
		fetchLimit = 100
	}
	if fetchLimit > 2000 {
		fetchLimit = 2000
	}

	var snapshotUsers []playback.TopUserStat
	if a.reader != nil {
		users, err := a.reader.GetTopUsers(ctx, days, fetchLimit)
		if err != nil && !playbackUnavailable(err) {
			return nil, err
		}
		snapshotUsers = users
	}

	var fbzRows []analytics.PlaybackHistoryItem
	if a.fbz != nil {
		fbzRows = a.fbzRecords(ctx)
	}
	return a.mergeTopUsers(snapshotUsers, fbzRows, days), nil
}

func (a *PlaybackAnalyticsAdapter) GetClientStats(ctx context.Context, days int, limit int) ([]analytics.ClientStat, error) {
	if a == nil || a.reader == nil {
		return []analytics.ClientStat{}, nil
	}
	clients, err := a.reader.GetClientDistribution(ctx, days, limit)
	if err != nil {
		if playbackUnavailable(err) {
			return []analytics.ClientStat{}, nil
		}
		return nil, err
	}
	out := make([]analytics.ClientStat, 0, len(clients))
	for _, c := range clients {
		out = append(out, analytics.ClientStat{
			Client:          c.ClientName,
			PlayCount:       int(c.PlayCount),
			DurationSeconds: c.TotalDurationSeconds,
		})
	}
	return out, nil
}

func (a *PlaybackAnalyticsAdapter) GetRecentHistory(ctx context.Context, limit int, offset int, userID string, search string) ([]analytics.PlaybackHistoryItem, int, error) {
	if a == nil || (a.reader == nil && a.fbz == nil) {
		return []analytics.PlaybackHistoryItem{}, 0, nil
	}
	if merged, total, usedFBZ, err := a.mergedRecentHistory(ctx, limit, offset, userID, search); usedFBZ {
		return merged, total, err
	}
	if a.reader == nil {
		return []analytics.PlaybackHistoryItem{}, 0, nil
	}

	q := strings.ToLower(strings.TrimSpace(search))
	if q == "" {
		rows, err := a.reader.GetRecentActivity(ctx, limit, offset, userID)
		if err != nil {
			if playbackUnavailable(err) {
				return []analytics.PlaybackHistoryItem{}, 0, nil
			}
			return nil, 0, err
		}
		items := convertActivityRecords(rows, offset)
		total := offset + len(items)
		if strings.TrimSpace(userID) == "" {
			if sum, sErr := a.reader.GetSummary(ctx, 0); sErr == nil && int(sum.TotalPlays) > total {
				total = int(sum.TotalPlays)
			}
		}
		return items, total, nil
	}

	// Filtered search over recent window (up to 500 entries).
	rows, err := a.reader.GetRecentActivity(ctx, 500, 0, userID)
	if err != nil {
		if playbackUnavailable(err) {
			return []analytics.PlaybackHistoryItem{}, 0, nil
		}
		return nil, 0, err
	}
	filtered := make([]playback.ActivityRecord, 0, len(rows))
	for _, row := range rows {
		if strings.Contains(strings.ToLower(row.ItemName), q) ||
			strings.Contains(strings.ToLower(row.UserName), q) ||
			strings.Contains(strings.ToLower(row.ClientName), q) ||
			strings.Contains(strings.ToLower(row.DeviceName), q) {
			filtered = append(filtered, row)
		}
	}
	total := len(filtered)
	if offset >= total {
		return []analytics.PlaybackHistoryItem{}, total, nil
	}
	end := offset + limit
	if end > total {
		end = total
	}
	return convertActivityRecords(filtered[offset:end], offset), total, nil
}

func convertActivityRecords(rows []playback.ActivityRecord, baseOffset int) []analytics.PlaybackHistoryItem {
	out := make([]analytics.PlaybackHistoryItem, 0, len(rows))
	for i, row := range rows {
		out = append(out, analytics.PlaybackHistoryItem{
			ID:             int64(baseOffset + i + 1),
			DateCreated:    row.DateCreated,
			UserID:         row.UserID,
			UserName:       row.UserName,
			ItemID:         row.ItemID,
			ItemName:       row.ItemName,
			ItemType:       row.ItemType,
			Client:         row.ClientName,
			DeviceName:     row.DeviceName,
			PlaybackMethod: row.PlaybackMethod,
			PlayDuration:   row.PlayDuration,
			RemoteEndPoint: row.RemoteAddress,
		})
	}
	return out
}

func roundHours2(secs int64) float64 {
	return math.Round((float64(secs)/3600.0)*100) / 100
}

// ---------------- Stage 2: Library Adapters ----------------

// EmbyLibraryAdapter adapts emby.Client to library.EmbyClient.
type EmbyLibraryAdapter struct {
	client emby.Client
}

var _ library.EmbyClient = (*EmbyLibraryAdapter)(nil)

// NewEmbyLibraryAdapter constructs an EmbyLibraryAdapter.
func NewEmbyLibraryAdapter(client emby.Client) *EmbyLibraryAdapter {
	return &EmbyLibraryAdapter{client: client}
}

func (a *EmbyLibraryAdapter) Configured() bool {
	return a != nil && a.client != nil && a.client.Configured()
}

func (a *EmbyLibraryAdapter) Ping(ctx context.Context) error {
	if !a.Configured() {
		return emby.ErrNotConfigured
	}
	return a.client.Ping(ctx)
}

func (a *EmbyLibraryAdapter) GetVirtualFolders(ctx context.Context) ([]library.EmbyLibrary, error) {
	if !a.Configured() {
		return nil, emby.ErrNotConfigured
	}
	// Library selectors (gaps/dedupe/refiner/bot) must show libraries in the
	// owner's configured home order, same as the dashboard "我的媒体库" card.
	var folders []emby.VirtualFolder
	if ordered, ok := a.client.(interface {
		GetOrderedVirtualFolders(ctx context.Context) ([]emby.VirtualFolder, error)
	}); ok {
		folders, _ = ordered.GetOrderedVirtualFolders(ctx)
	}
	if folders == nil {
		var err error
		folders, err = a.client.GetVirtualFolders(ctx)
		if err != nil {
			return nil, err
		}
	}
	// Overlay authoritative FBZ /api/admin/libraries flags (isAdult, isCloudLibrary,
	// cloudImportPolicy) while preserving the owner's configured folder order.
	adminByID := make(map[string]emby.AdminLibrary)
	adminByName := make(map[string]emby.AdminLibrary)
	if adminClient, ok := a.client.(interface {
		GetAdminLibraries(ctx context.Context) ([]emby.AdminLibrary, error)
	}); ok {
		if libs, err := adminClient.GetAdminLibraries(ctx); err == nil {
			for _, l := range libs {
				if id := strings.ToLower(strings.TrimSpace(l.ID)); id != "" {
					adminByID[id] = l
				}
				if name := strings.ToLower(strings.TrimSpace(l.Name)); name != "" {
					adminByName[name] = l
				}
			}
		}
	}
	out := make([]library.EmbyLibrary, 0, len(folders))
	for _, vf := range folders {
		lib := library.EmbyLibrary{
			ID:             vf.ItemID,
			Name:           vf.Name,
			CollectionType: vf.CollectionType,
			Locations:      vf.Locations,
			IsAdult:        vf.IsAdult,
		}
		if al, ok := adminByID[strings.ToLower(strings.TrimSpace(vf.ItemID))]; ok {
			lib.IsAdult = al.IsAdult
			lib.IsCloudLibrary = al.IsCloudLibrary || al.HasCloudMounts
			lib.CloudImportPolicy = strings.TrimSpace(al.CloudImportPolicy)
			if al.ItemCount > 0 {
				lib.ItemCount = al.ItemCount
			}
		} else if al, ok := adminByName[strings.ToLower(strings.TrimSpace(vf.Name))]; ok {
			if strings.TrimSpace(lib.ID) == "" && strings.TrimSpace(al.ID) != "" {
				lib.ID = strings.TrimSpace(al.ID)
			}
			lib.IsAdult = al.IsAdult
			lib.IsCloudLibrary = al.IsCloudLibrary || al.HasCloudMounts
			lib.CloudImportPolicy = strings.TrimSpace(al.CloudImportPolicy)
			if al.ItemCount > 0 {
				lib.ItemCount = al.ItemCount
			}
		}
		out = append(out, lib)
	}
	return out, nil
}

func (a *EmbyLibraryAdapter) ListItems(ctx context.Context, query library.EmbyItemQuery) ([]library.EmbyMediaItem, error) {
	items, _, err := a.ListItemsPage(ctx, query)
	return items, err
}

func (a *EmbyLibraryAdapter) ListItemsPage(ctx context.Context, query library.EmbyItemQuery) ([]library.EmbyMediaItem, int, error) {
	if !a.Configured() {
		return nil, 0, emby.ErrNotConfigured
	}
	opts := emby.ItemQueryOptions{
		ParentID:               query.ParentID,
		SeriesID:               query.SeriesID,
		IncludeTypes:           query.IncludeTypes,
		Fields:                 query.Fields,
		Recursive:              query.Recursive,
		StartIndex:             query.StartIndex,
		Limit:                  query.Limit,
		EnableTotalRecordCount: true,
	}
	type itemPageQuerier interface {
		QueryItemsPage(ctx context.Context, opts emby.ItemQueryOptions) (*emby.ItemQueryPage, error)
	}
	var (
		items []emby.MediaItem
		total int
		err   error
	)
	if pq, ok := a.client.(itemPageQuerier); ok {
		var page *emby.ItemQueryPage
		page, err = pq.QueryItemsPage(ctx, opts)
		if err != nil {
			return nil, 0, err
		}
		if page != nil {
			items = page.Items
			total = page.TotalRecordCount
		}
	} else {
		items, err = a.client.QueryItems(ctx, opts)
		if err != nil {
			return nil, 0, err
		}
	}
	out := make([]library.EmbyMediaItem, 0, len(items))
	for _, it := range items {
		out = append(out, mapEmbyMediaItem(it))
	}
	return out, total, nil
}

func (a *EmbyLibraryAdapter) GetItemDetail(ctx context.Context, itemID string) (*library.EmbyMediaItem, error) {
	if !a.Configured() {
		return nil, emby.ErrNotConfigured
	}
	it, err := a.client.GetItemDetail(ctx, itemID)
	if err != nil {
		return nil, err
	}
	if it == nil {
		return nil, nil
	}
	mapped := mapEmbyMediaItem(*it)
	return &mapped, nil
}

func (a *EmbyLibraryAdapter) RefreshItem(ctx context.Context, itemID string) error {
	if !a.Configured() {
		return emby.ErrNotConfigured
	}
	return a.client.RefreshItem(ctx, itemID)
}

func mapEmbyMediaItem(it emby.MediaItem) library.EmbyMediaItem {
	sources := make([]library.EmbyMediaSource, 0, len(it.MediaSources))
	for _, ms := range it.MediaSources {
		streams := make([]library.EmbyMediaStream, 0, len(ms.MediaStreams))
		for _, st := range ms.MediaStreams {
			streams = append(streams, library.EmbyMediaStream{
				Type:         st.Type,
				Codec:        st.Codec,
				Language:     st.Language,
				DisplayTitle: st.DisplayTitle,
				Width:        st.Width,
				Height:       st.Height,
				BitRate:      st.BitRate,
				VideoRange:   st.VideoRange,
			})
		}
		sources = append(sources, library.EmbyMediaSource{
			ID:              ms.ID,
			Name:            ms.Name,
			Path:            ms.Path,
			Container:       ms.Container,
			Size:            ms.Size,
			Bitrate:         ms.Bitrate,
			IsRemote:        ms.IsRemote,
			StorageProvider: strings.TrimSpace(ms.StorageProvider),
			ProbeStatus:     strings.TrimSpace(ms.ProbeStatus),
			Streams:         streams,
		})
	}
	return library.EmbyMediaItem{
		LocationType: it.LocationType, ID: it.ID,
		Name:              it.Name,
		OriginalTitle:     it.OriginalTitle,
		Type:              it.Type,
		LibraryID:         it.ParentID,
		SeriesID:          it.SeriesID,
		SeriesName:        it.SeriesName,
		ParentIndexNumber: it.ParentIndexNumber,
		IndexNumber:       it.IndexNumber,
		ProductionYear:    it.ProductionYear,
		Path:              it.Path,
		Container:         it.Container,
		ProviderIDs:       it.ProviderIDs,
		MediaSources:      sources,
	}
}

// TMDBLibraryAdapter adapts tmdb.Client to library.TMDBClient.
type TMDBLibraryAdapter struct {
	client tmdb.Client
}

var _ library.TMDBClient = (*TMDBLibraryAdapter)(nil)

// NewTMDBLibraryAdapter constructs a TMDBLibraryAdapter.
func NewTMDBLibraryAdapter(client tmdb.Client) *TMDBLibraryAdapter {
	return &TMDBLibraryAdapter{client: client}
}

func (a *TMDBLibraryAdapter) Configured() bool {
	return a != nil && a.client != nil && a.client.Configured()
}

func (a *TMDBLibraryAdapter) GetSeriesDetail(ctx context.Context, tmdbID int) (*library.TMDBSeries, error) {
	if !a.Configured() {
		return nil, tmdb.ErrNotConfigured
	}
	tv, err := a.client.GetTV(ctx, tmdbID)
	if err != nil {
		return nil, err
	}
	if tv == nil {
		return nil, nil
	}
	seasons := make([]library.TMDBSeasonSummary, 0, len(tv.Seasons))
	for _, s := range tv.Seasons {
		seasons = append(seasons, library.TMDBSeasonSummary{
			SeasonNumber: s.SeasonNumber,
			Name:         s.Name,
			EpisodeCount: s.EpisodeCount,
			AirDate:      s.AirDate,
		})
	}
	return &library.TMDBSeries{
		ID:      tv.ID,
		Name:    tv.Name,
		Status:  tv.Status,
		Seasons: seasons,
	}, nil
}

func (a *TMDBLibraryAdapter) GetSeasonEpisodes(ctx context.Context, tmdbID int, season int) ([]library.TMDBEpisode, error) {
	if !a.Configured() {
		return nil, tmdb.ErrNotConfigured
	}
	detail, err := a.client.GetTVSeason(ctx, tmdbID, season)
	if err != nil {
		return nil, err
	}
	if detail == nil {
		return []library.TMDBEpisode{}, nil
	}
	eps := make([]library.TMDBEpisode, 0, len(detail.Episodes))
	for _, ep := range detail.Episodes {
		eps = append(eps, library.TMDBEpisode{
			ID:            ep.ID,
			SeasonNumber:  ep.SeasonNumber,
			EpisodeNumber: ep.EpisodeNumber,
			Name:          ep.Name,
			AirDate:       ep.AirDate,
		})
	}
	return eps, nil
}

// CMSLibraryAdapter adapts cms.Client to library.CMSClient with DryRun protection.
type CMSLibraryAdapter struct {
	client cms.Client
	dryRun bool
}

var _ library.CMSClient = (*CMSLibraryAdapter)(nil)

// NewCMSLibraryAdapter constructs a CMSLibraryAdapter.
func NewCMSLibraryAdapter(client cms.Client, dryRun bool) *CMSLibraryAdapter {
	return &CMSLibraryAdapter{client: client, dryRun: dryRun}
}

func (a *CMSLibraryAdapter) Configured() bool {
	return a != nil && a.client != nil && a.client.Configured()
}

func (a *CMSLibraryAdapter) RebuildSTRM(ctx context.Context, req library.STRMRebuildRequest) (*library.STRMRebuildResult, error) {
	if !a.Configured() {
		return nil, cms.ErrNotConfigured
	}
	if a.dryRun {
		return &library.STRMRebuildResult{
			Success: true,
			Message: "dry-run: cms rebuild strm skipped",
		}, nil
	}
	syncPath := strings.TrimSpace(req.TargetPath)
	if syncPath == "" && len(req.Paths) > 0 {
		syncPath = strings.TrimSpace(req.Paths[0])
	}
	res, err := a.client.TriggerSync(ctx, syncPath)
	if err != nil {
		return nil, err
	}
	if res == nil {
		return &library.STRMRebuildResult{Success: true}, nil
	}
	return &library.STRMRebuildResult{
		Success: res.OK,
		TaskID:  res.TaskID,
		Message: res.Message,
	}, nil
}

// Cloud115LibraryAdapter adapts cloud115.Client to library.Cloud115Client with DryRun protection.
type Cloud115LibraryAdapter struct {
	client cloud115.Client
	dryRun bool
}

var (
	_ library.Cloud115Client         = (*Cloud115LibraryAdapter)(nil)
	_ library.Cloud115VideoProber    = (*Cloud115LibraryAdapter)(nil)
	_ library.Cloud115FileInfoGetter = (*Cloud115LibraryAdapter)(nil)
	_ library.Cloud115RangeProber    = (*Cloud115LibraryAdapter)(nil)
	_ library.Cloud115FolderCreator  = (*Cloud115LibraryAdapter)(nil)
)

// NewCloud115LibraryAdapter constructs a Cloud115LibraryAdapter.
func NewCloud115LibraryAdapter(client cloud115.Client, dryRun bool) *Cloud115LibraryAdapter {
	return &Cloud115LibraryAdapter{client: client, dryRun: dryRun}
}

func (a *Cloud115LibraryAdapter) Configured() bool {
	return a != nil && a.client != nil && a.client.Configured()
}

func (a *Cloud115LibraryAdapter) AcquireBatchSlot(ctx context.Context) error {
	if !a.Configured() {
		return cloud115.ErrNotConfigured
	}
	return a.client.AcquireBatchSlot(ctx)
}

func (a *Cloud115LibraryAdapter) ListFolders(ctx context.Context, parentCID string) ([]library.Cloud115Folder, error) {
	if !a.Configured() {
		return nil, cloud115.ErrNotConfigured
	}
	folders, err := a.client.ListFolders(ctx, parentCID)
	if err != nil {
		return nil, err
	}
	out := make([]library.Cloud115Folder, 0, len(folders))
	for _, f := range folders {
		out = append(out, library.Cloud115Folder{
			CID:       f.CID,
			ParentCID: f.ParentCID,
			Name:      f.Name,
		})
	}
	return out, nil
}

func (a *Cloud115LibraryAdapter) MoveFile(ctx context.Context, fileID, targetCID string) error {
	if !a.Configured() {
		return cloud115.ErrNotConfigured
	}
	_, err := a.client.SafeMove(ctx, cloud115.MoveRequest{
		FileIDs:   []string{fileID},
		TargetCID: targetCID,
		DryRun:    a.dryRun || a.client.DryRun(),
	})
	return err
}

func (a *Cloud115LibraryAdapter) DeleteFile(ctx context.Context, fileID string) error {
	if !a.Configured() {
		return cloud115.ErrNotConfigured
	}
	_, err := a.client.SafeDelete(ctx, cloud115.DeleteRequest{
		FileIDs: []string{fileID},
		DryRun:  a.dryRun || a.client.DryRun(),
	})
	return err
}

// CreateFolder implements library.Cloud115FolderCreator with DryRun protection.
func (a *Cloud115LibraryAdapter) CreateFolder(ctx context.Context, name, parentCID string) (string, error) {
	if !a.Configured() {
		return "", cloud115.ErrNotConfigured
	}
	if a.dryRun || a.client.DryRun() {
		return "dry-run-folder-" + strings.TrimSpace(name), nil
	}
	return a.client.CreateFolder(ctx, name, parentCID)
}

func (a *Cloud115LibraryAdapter) SupportsUpload() bool {
	return false
}

func (a *Cloud115LibraryAdapter) UploadFile(_ context.Context, req library.Cloud115UploadRequest) (*library.Cloud115UploadResult, error) {
	if !a.Configured() {
		return nil, cloud115.ErrNotConfigured
	}
	if a.dryRun || a.client.DryRun() {
		return &library.Cloud115UploadResult{
			TargetCID: req.TargetCID,
			FileName:  req.FileName,
			Message:   "dry-run: upload skipped",
		}, nil
	}
	return nil, library.ErrLocalUploadNotSupported
}

func (a *Cloud115LibraryAdapter) SearchFiles(ctx context.Context, query string, cid string) ([]library.Cloud115File, error) {
	if !a.Configured() {
		return nil, cloud115.ErrNotConfigured
	}
	q := strings.TrimSpace(query)
	targetCID := strings.TrimSpace(cid)
	var (
		entries []cloud115.FileEntry
		err     error
	)
	if q != "" {
		entries, err = a.client.SearchFiles(ctx, q, targetCID)
	} else if targetCID != "" {
		entries, err = a.client.ListFiles(ctx, targetCID, 200)
	} else {
		return []library.Cloud115File{}, nil
	}
	if err != nil {
		return nil, err
	}
	out := make([]library.Cloud115File, 0, len(entries))
	for _, e := range entries {
		out = append(out, library.Cloud115File{
			FileID:          e.FileID,
			CID:             e.CID,
			ParentCID:       e.ParentCID,
			Name:            e.Name,
			SizeBytes:       e.Size,
			PickCode:        e.PickCode,
			Sha1:            e.Sha1,
			IsDir:           e.IsDir,
			VideoDefinition: e.VideoDefinition,
			PlayLong:        e.PlayLong,
		})
	}
	return out, nil
}

// GetVideoPlayInfo implements library.Cloud115VideoProber via native 115 /files/video.
func (a *Cloud115LibraryAdapter) GetVideoPlayInfo(ctx context.Context, pickCode string) (*library.Cloud115VideoInfo, error) {
	if !a.Configured() {
		return nil, cloud115.ErrNotConfigured
	}
	info, err := a.client.GetVideoPlayInfo(ctx, pickCode)
	if err != nil || info == nil {
		return nil, err
	}
	return &library.Cloud115VideoInfo{
		PickCode:        info.PickCode,
		FileName:        info.FileName,
		FileSize:        info.FileSize,
		Width:           info.Width,
		Height:          info.Height,
		PlayLong:        info.PlayLong,
		VideoDefinition: info.VideoDefinition,
		VideoCodec:      info.VideoCodec,
		HasHDR:          info.HasHDR,
		HasDoVi:         info.HasDoVi,
	}, nil
}

// GetFileInfo implements library.Cloud115FileInfoGetter when the underlying 115
// client supports direct file metadata lookup by file_id.
func (a *Cloud115LibraryAdapter) GetFileInfo(ctx context.Context, fileID string) (*library.Cloud115File, error) {
	if !a.Configured() {
		return nil, cloud115.ErrNotConfigured
	}
	getter, ok := a.client.(cloud115.FileInfoGetter)
	if !ok {
		return nil, nil
	}
	e, err := getter.GetFileInfo(ctx, fileID)
	if err != nil || e == nil {
		return nil, err
	}
	return &library.Cloud115File{
		FileID:          e.FileID,
		CID:             e.CID,
		ParentCID:       e.ParentCID,
		Name:            e.Name,
		SizeBytes:       e.Size,
		PickCode:        e.PickCode,
		Sha1:            e.Sha1,
		IsDir:           e.IsDir,
		VideoDefinition: e.VideoDefinition,
		PlayLong:        e.PlayLong,
	}, nil
}

// OpenRangeSession implements library.Cloud115RangeProber when the underlying 115
// client supports direct download ticket resolution and bounded HTTP Range reads.
func (a *Cloud115LibraryAdapter) OpenRangeSession(ctx context.Context, pickCode string) (library.Cloud115RangeSession, error) {
	if !a.Configured() {
		return nil, cloud115.ErrNotConfigured
	}
	opener, ok := a.client.(cloud115.RangeSessionOpener)
	if !ok {
		return nil, cloud115.ErrDownloadURLUnavailable
	}
	sess, err := opener.OpenRangeSession(ctx, pickCode)
	if err != nil || sess == nil {
		return nil, err
	}
	return sess, nil
}

// SafeLocalFileOps wraps local filesystem operations with a mandatory DryRun guard
// and an allowed-roots containment policy.
type SafeLocalFileOps struct {
	dryRun       bool
	allowedRoots []string
}

var _ library.LocalFileOps = (*SafeLocalFileOps)(nil)

var defaultAllowedLocalRoots = []string{"/media", "/volume1/media"}

// NewSafeLocalFileOps constructs a SafeLocalFileOps instance restricted to default media roots.
func NewSafeLocalFileOps(dryRun bool) *SafeLocalFileOps {
	return NewSafeLocalFileOpsWithRoots(dryRun, defaultAllowedLocalRoots...)
}

// NewSafeLocalFileOpsWithRoots constructs a SafeLocalFileOps instance restricted to custom allowed roots.
func NewSafeLocalFileOpsWithRoots(dryRun bool, roots ...string) *SafeLocalFileOps {
	cleaned := make([]string, 0, len(roots))
	for _, r := range roots {
		trimmed := strings.TrimSpace(r)
		if trimmed == "" || !filepath.IsAbs(trimmed) {
			continue
		}
		cleaned = append(cleaned, filepath.Clean(trimmed))
	}
	if len(cleaned) == 0 {
		cleaned = append([]string(nil), defaultAllowedLocalRoots...)
	}
	return &SafeLocalFileOps{
		dryRun:       dryRun,
		allowedRoots: cleaned,
	}
}

func (s *SafeLocalFileOps) FileExists(_ context.Context, path string) (bool, error) {
	info, err := os.Stat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	return !info.IsDir(), nil
}

func (s *SafeLocalFileOps) RemoveFile(_ context.Context, path string) error {
	if s != nil && s.dryRun {
		return errors.New("library: local file removal blocked in dry-run mode")
	}
	trimmed := strings.TrimSpace(path)
	if trimmed == "" || strings.Contains(trimmed, "\x00") || !filepath.IsAbs(trimmed) {
		return errors.New("library: invalid non-absolute local file path")
	}
	for _, seg := range strings.Split(strings.ReplaceAll(trimmed, "\\", "/"), "/") {
		if seg == ".." {
			return errors.New("library: path traversal forbidden in local file removal")
		}
	}
	cleaned := filepath.Clean(trimmed)
	if strings.HasSuffix(strings.ToLower(cleaned), ".strm") {
		return library.ErrSTRMDirectDeleteForbidden
	}
	roots := defaultAllowedLocalRoots
	if s != nil && len(s.allowedRoots) > 0 {
		roots = s.allowedRoots
	}
	if !isWithinAllowedRoots(cleaned, roots) {
		return fmt.Errorf("library: path %q is outside allowed media roots", cleaned)
	}
	return os.Remove(cleaned)
}

func isWithinAllowedRoots(target string, roots []string) bool {
	resolvedTarget := target
	if rt, err := filepath.EvalSymlinks(target); err == nil {
		resolvedTarget = rt
	} else if parentRT, err := filepath.EvalSymlinks(filepath.Dir(target)); err == nil {
		resolvedTarget = filepath.Join(parentRT, filepath.Base(target))
	}
	for _, root := range roots {
		cleanRoot := filepath.Clean(root)
		if isStrictSubpath(cleanRoot, target) {
			resolvedRoot := cleanRoot
			if rr, err := filepath.EvalSymlinks(cleanRoot); err == nil {
				resolvedRoot = rr
			}
			if isStrictSubpath(resolvedRoot, resolvedTarget) {
				return true
			}
		}
	}
	return false
}

func isStrictSubpath(root, target string) bool {
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return false
	}
	if rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	return true
}

// ---------------- Stage 2: Ingestion Adapters ----------------

// DownloaderAdapter implements ingestion.DownloaderClient for qBittorrent & Transmission
// with strict DryRun delete protection and secret-free error sanitization.
type DownloaderAdapter struct {
	dryRun  bool
	timeout time.Duration
}

var _ ingestion.DownloaderClient = (*DownloaderAdapter)(nil)

// NewDownloaderAdapter constructs a DownloaderAdapter.
func NewDownloaderAdapter(dryRun bool) *DownloaderAdapter {
	return &DownloaderAdapter{
		dryRun:  dryRun,
		timeout: 8 * time.Second,
	}
}

func (a *DownloaderAdapter) httpClientFor(cfg ingestion.DownloadClientConfig) *http.Client {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	if !cfg.VerifyTLS {
		tr.TLSClientConfig = &tls.Config{InsecureSkipVerify: true}
	}
	jar, _ := cookiejar.New(nil)
	timeout := a.timeout
	if timeout <= 0 {
		timeout = 8 * time.Second
	}
	return &http.Client{
		Timeout:   timeout,
		Transport: tr,
		Jar:       jar,
	}
}

func (a *DownloaderAdapter) Ping(ctx context.Context, client ingestion.DownloadClientConfig) error {
	baseURL := strings.TrimRight(strings.TrimSpace(client.BaseURL), "/")
	if baseURL == "" {
		return errors.New("downloader base_url is required")
	}
	switch strings.ToLower(strings.TrimSpace(client.ClientType)) {
	case "qbittorrent", "qb":
		hc := a.httpClientFor(client)
		if err := a.qbLogin(ctx, hc, baseURL, client.Username, client.Password); err != nil {
			return err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/api/v2/app/version", nil)
		if err != nil {
			return err
		}
		resp, err := hc.Do(req)
		if err != nil {
			return redactAdapterError(err, client.Password)
		}
		defer resp.Body.Close()
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1024))
		if resp.StatusCode >= 400 {
			return fmt.Errorf("qbittorrent ping status %d", resp.StatusCode)
		}
		return nil
	case "transmission":
		hc := a.httpClientFor(client)
		_, err := a.trRPC(ctx, hc, baseURL, client.Username, client.Password, "session-get", nil)
		return err
	default:
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL, nil)
		if err != nil {
			return err
		}
		resp, err := a.httpClientFor(client).Do(req)
		if err != nil {
			return redactAdapterError(err, client.Password)
		}
		defer resp.Body.Close()
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1024))
		if resp.StatusCode >= 500 {
			return fmt.Errorf("downloader ping status %d", resp.StatusCode)
		}
		return nil
	}
}

func (a *DownloaderAdapter) ListTasks(ctx context.Context, client ingestion.DownloadClientConfig) ([]ingestion.DownloadTask, error) {
	baseURL := strings.TrimRight(strings.TrimSpace(client.BaseURL), "/")
	if baseURL == "" {
		return nil, errors.New("downloader base_url is required")
	}
	switch strings.ToLower(strings.TrimSpace(client.ClientType)) {
	case "qbittorrent", "qb":
		hc := a.httpClientFor(client)
		if err := a.qbLogin(ctx, hc, baseURL, client.Username, client.Password); err != nil {
			return nil, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/api/v2/torrents/info", nil)
		if err != nil {
			return nil, err
		}
		resp, err := hc.Do(req)
		if err != nil {
			return nil, redactAdapterError(err, client.Password)
		}
		defer resp.Body.Close()
		if resp.StatusCode >= 400 {
			return nil, fmt.Errorf("qbittorrent list tasks status %d", resp.StatusCode)
		}
		data, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
		if err != nil {
			return nil, err
		}
		var raw []struct {
			Hash         string  `json:"hash"`
			Name         string  `json:"name"`
			State        string  `json:"state"`
			Progress     float64 `json:"progress"`
			Size         int64   `json:"size"`
			Downloaded   int64   `json:"downloaded"`
			Uploaded     int64   `json:"uploaded"`
			DlSpeed      int64   `json:"dlspeed"`
			UpSpeed      int64   `json:"upspeed"`
			ETA          int64   `json:"eta"`
			Ratio        float64 `json:"ratio"`
			NumSeeds     int     `json:"num_seeds"`
			NumLeechs    int     `json:"num_leechs"`
			Category     string  `json:"category"`
			Tags         string  `json:"tags"`
			Priority     int     `json:"priority"`
			SavePath     string  `json:"save_path"`
			Tracker      string  `json:"tracker"`
			AddedOn      int64   `json:"added_on"`
			CompletionOn int64   `json:"completion_on"`
		}
		if err := json.Unmarshal(data, &raw); err != nil {
			return nil, fmt.Errorf("qbittorrent decode tasks: %w", err)
		}
		out := make([]ingestion.DownloadTask, 0, len(raw))
		for _, t := range raw {
			var addedAt, completedAt string
			if t.AddedOn > 0 {
				addedAt = time.Unix(t.AddedOn, 0).UTC().Format(ingestion.SQLiteTimeLayout)
			}
			if t.CompletionOn > 0 {
				completedAt = time.Unix(t.CompletionOn, 0).UTC().Format(ingestion.SQLiteTimeLayout)
			}
			var tags []string
			if strings.TrimSpace(t.Tags) != "" {
				for _, part := range strings.Split(t.Tags, ",") {
					if trimmed := strings.TrimSpace(part); trimmed != "" {
						tags = append(tags, trimmed)
					}
				}
			}
			isQueued := strings.EqualFold(strings.TrimSpace(t.State), "queuedDL") || strings.EqualFold(strings.TrimSpace(t.State), "queuedUP")
			out = append(out, ingestion.DownloadTask{
				ID:              t.Hash,
				Hash:            t.Hash,
				Name:            t.Name,
				State:           t.State,
				Progress:        math.Round(t.Progress*10000) / 100,
				SizeBytes:       t.Size,
				DownloadedBytes: t.Downloaded,
				UploadedBytes:   t.Uploaded,
				DownloadSpeed:   t.DlSpeed,
				UploadSpeed:     t.UpSpeed,
				ETA:             t.ETA,
				Ratio:           t.Ratio,
				Seeds:           t.NumSeeds,
				Peers:           t.NumLeechs,
				Category:        t.Category,
				Tags:            tags,
				QueuePosition:   t.Priority,
				IsQueued:        isQueued,
				SavePath:        t.SavePath,
				Tracker:         t.Tracker,
				AddedAt:         addedAt,
				CompletedAt:     completedAt,
			})
		}
		return out, nil
	case "transmission":
		hc := a.httpClientFor(client)
		res, err := a.trRPC(ctx, hc, baseURL, client.Username, client.Password, "torrent-get", map[string]any{
			"fields": []string{
				"id", "hashString", "name", "status", "percentDone", "totalSize",
				"downloadedEver", "uploadedEver", "rateDownload", "rateUpload",
				"eta", "uploadRatio", "downloadDir", "addedDate", "doneDate",
				"labels", "errorString", "queuePosition", "trackerStats",
			},
		})
		if err != nil {
			return nil, err
		}
		var args struct {
			Torrents []struct {
				HashString     string   `json:"hashString"`
				Name           string   `json:"name"`
				Status         int      `json:"status"`
				PercentDone    float64  `json:"percentDone"`
				TotalSize      int64    `json:"totalSize"`
				DownloadedEver int64    `json:"downloadedEver"`
				UploadedEver   int64    `json:"uploadedEver"`
				RateDownload   int64    `json:"rateDownload"`
				RateUpload     int64    `json:"rateUpload"`
				ETA            int64    `json:"eta"`
				UploadRatio    float64  `json:"uploadRatio"`
				DownloadDir    string   `json:"downloadDir"`
				AddedDate      int64    `json:"addedDate"`
				DoneDate       int64    `json:"doneDate"`
				Labels         []string `json:"labels"`
				ErrorString    string   `json:"errorString"`
				QueuePosition  int      `json:"queuePosition"`
				TrackerStats   []struct {
					LastAnnounceResult string `json:"lastAnnounceResult"`
				} `json:"trackerStats"`
			} `json:"torrents"`
		}
		if err := json.Unmarshal(res, &args); err != nil {
			return nil, fmt.Errorf("transmission decode tasks: %w", err)
		}
		out := make([]ingestion.DownloadTask, 0, len(args.Torrents))
		for _, t := range args.Torrents {
			state := "paused"
			isQueued := false
			switch t.Status {
			case 3, 4:
				state = "downloading"
				if t.Status == 3 {
					isQueued = true
				}
			case 5, 6:
				state = "seeding"
				if t.Status == 5 {
					isQueued = true
				}
			case 1, 2:
				state = "queued"
				isQueued = true
			}
			trackerMsg := strings.TrimSpace(t.ErrorString)
			if trackerMsg == "" {
				for _, ts := range t.TrackerStats {
					if m := strings.TrimSpace(ts.LastAnnounceResult); m != "" && !strings.EqualFold(m, "Success") {
						trackerMsg = m
						break
					}
				}
			}
			var addedAt, completedAt string
			if t.AddedDate > 0 {
				addedAt = time.Unix(t.AddedDate, 0).UTC().Format(ingestion.SQLiteTimeLayout)
			}
			if t.DoneDate > 0 {
				completedAt = time.Unix(t.DoneDate, 0).UTC().Format(ingestion.SQLiteTimeLayout)
			}
			out = append(out, ingestion.DownloadTask{
				ID:              t.HashString,
				Hash:            t.HashString,
				Name:            t.Name,
				State:           state,
				Progress:        math.Round(t.PercentDone*10000) / 100,
				SizeBytes:       t.TotalSize,
				DownloadedBytes: t.DownloadedEver,
				UploadedBytes:   t.UploadedEver,
				DownloadSpeed:   t.RateDownload,
				UploadSpeed:     t.RateUpload,
				ETA:             t.ETA,
				Ratio:           t.UploadRatio,
				Tags:            t.Labels,
				TrackerMessage:  trackerMsg,
				QueuePosition:   t.QueuePosition,
				IsQueued:        isQueued,
				SavePath:        t.DownloadDir,
				AddedAt:         addedAt,
				CompletedAt:     completedAt,
			})
		}
		return out, nil
	default:
		return []ingestion.DownloadTask{}, nil
	}
}

func (a *DownloaderAdapter) DeleteTasks(ctx context.Context, client ingestion.DownloadClientConfig, hashes []string, deleteFiles bool) error {
	if a != nil && a.dryRun {
		return nil
	}
	if len(hashes) == 0 {
		return nil
	}
	baseURL := strings.TrimRight(strings.TrimSpace(client.BaseURL), "/")
	switch strings.ToLower(strings.TrimSpace(client.ClientType)) {
	case "qbittorrent", "qb":
		hc := a.httpClientFor(client)
		if err := a.qbLogin(ctx, hc, baseURL, client.Username, client.Password); err != nil {
			return err
		}
		form := url.Values{}
		form.Set("hashes", strings.Join(hashes, "|"))
		form.Set("deleteFiles", strconv.FormatBool(deleteFiles))
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+"/api/v2/torrents/delete", strings.NewReader(form.Encode()))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Referer", baseURL)
		resp, err := hc.Do(req)
		if err != nil {
			return redactAdapterError(err, client.Password)
		}
		defer resp.Body.Close()
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1024))
		if resp.StatusCode >= 400 {
			return fmt.Errorf("qbittorrent delete status %d", resp.StatusCode)
		}
		return nil
	case "transmission":
		hc := a.httpClientFor(client)
		_, err := a.trRPC(ctx, hc, baseURL, client.Username, client.Password, "torrent-remove", map[string]any{
			"ids":               hashes,
			"delete-local-data": deleteFiles,
		})
		return err
	default:
		return fmt.Errorf("unsupported downloader client_type %q", client.ClientType)
	}
}

// FetchTorrentTrackerMessage lazily queries tracker error details for a single torrent
// (avoiding N+1 calls on healthy downloading/seeding torrents).
func (a *DownloaderAdapter) FetchTorrentTrackerMessage(ctx context.Context, client ingestion.DownloadClientConfig, hash string) (string, error) {
	hash = strings.TrimSpace(hash)
	baseURL := strings.TrimRight(strings.TrimSpace(client.BaseURL), "/")
	if baseURL == "" || hash == "" {
		return "", nil
	}
	switch strings.ToLower(strings.TrimSpace(client.ClientType)) {
	case "qbittorrent", "qb":
		hc := a.httpClientFor(client)
		if err := a.qbLogin(ctx, hc, baseURL, client.Username, client.Password); err != nil {
			return "", err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/api/v2/torrents/trackers?hash="+url.QueryEscape(hash), nil)
		if err != nil {
			return "", err
		}
		resp, err := hc.Do(req)
		if err != nil {
			return "", redactAdapterError(err, client.Password)
		}
		defer resp.Body.Close()
		if resp.StatusCode >= 400 {
			return "", fmt.Errorf("qbittorrent trackers status %d", resp.StatusCode)
		}
		data, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
		if err != nil {
			return "", err
		}
		var trackers []struct {
			URL    string `json:"url"`
			Status int    `json:"status"`
			Msg    string `json:"msg"`
		}
		if err := json.Unmarshal(data, &trackers); err != nil {
			return "", fmt.Errorf("qbittorrent decode trackers: %w", err)
		}
		for _, tr := range trackers {
			// Skip internal DHT/PeX/LSD pseudo-trackers.
			if strings.HasPrefix(tr.URL, "**") {
				continue
			}
			msg := strings.TrimSpace(tr.Msg)
			if msg != "" && tr.Status != 2 {
				return msg, nil
			}
		}
		return "", nil
	case "transmission":
		hc := a.httpClientFor(client)
		res, err := a.trRPC(ctx, hc, baseURL, client.Username, client.Password, "torrent-get", map[string]any{
			"ids":    []string{hash},
			"fields": []string{"errorString", "trackerStats"},
		})
		if err != nil {
			return "", err
		}
		var args struct {
			Torrents []struct {
				ErrorString  string `json:"errorString"`
				TrackerStats []struct {
					LastAnnounceResult string `json:"lastAnnounceResult"`
				} `json:"trackerStats"`
			} `json:"torrents"`
		}
		if err := json.Unmarshal(res, &args); err != nil {
			return "", fmt.Errorf("transmission decode tracker error: %w", err)
		}
		for _, t := range args.Torrents {
			if m := strings.TrimSpace(t.ErrorString); m != "" {
				return m, nil
			}
			for _, ts := range t.TrackerStats {
				if m := strings.TrimSpace(ts.LastAnnounceResult); m != "" && !strings.EqualFold(m, "Success") {
					return m, nil
				}
			}
		}
		return "", nil
	default:
		return "", nil
	}
}

func (a *DownloaderAdapter) qbLogin(ctx context.Context, hc *http.Client, baseURL, username, password string) error {
	if strings.TrimSpace(username) == "" && password == "" {
		return nil
	}
	if trimmed := strings.TrimSpace(password); strings.HasPrefix(trimmed, "ENC2:") || strings.HasPrefix(trimmed, "enc:v1:") {
		return errors.New("qbittorrent password decryption failed")
	}
	form := url.Values{}
	form.Set("username", username)
	form.Set("password", password)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+"/api/v2/auth/login", strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Referer", baseURL)
	resp, err := hc.Do(req)
	if err != nil {
		return redactAdapterError(err, password)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
	if resp.StatusCode == http.StatusForbidden {
		return fmt.Errorf("qbittorrent authentication forbidden or IP banned (status=%d)", resp.StatusCode)
	}
	if resp.StatusCode >= 400 || strings.EqualFold(strings.TrimSpace(string(body)), "Fails.") {
		return fmt.Errorf("qbittorrent authentication failed (status=%d)", resp.StatusCode)
	}
	return nil
}

func (a *DownloaderAdapter) trRPC(ctx context.Context, hc *http.Client, baseURL, username, password, method string, arguments map[string]any) (json.RawMessage, error) {
	rpcURL := baseURL + "/transmission/rpc"
	payload, _ := json.Marshal(map[string]any{
		"method":    method,
		"arguments": arguments,
	})
	var sessionID string
	for attempt := 0; attempt < 2; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, rpcURL, bytes.NewReader(payload))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/json")
		if username != "" || password != "" {
			req.SetBasicAuth(username, password)
		}
		if sessionID != "" {
			req.Header.Set("X-Transmission-Session-Id", sessionID)
		}
		resp, err := hc.Do(req)
		if err != nil {
			return nil, redactAdapterError(err, password)
		}
		data, readErr := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
		_ = resp.Body.Close()
		if resp.StatusCode == http.StatusConflict && attempt == 0 {
			sessionID = resp.Header.Get("X-Transmission-Session-Id")
			if sessionID != "" {
				continue
			}
		}
		if resp.StatusCode >= 400 {
			return nil, fmt.Errorf("transmission rpc status %d", resp.StatusCode)
		}
		if readErr != nil {
			return nil, readErr
		}
		var out struct {
			Result    string          `json:"result"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(data, &out); err != nil {
			return nil, fmt.Errorf("transmission decode rpc: %w", err)
		}
		if out.Result != "" && out.Result != "success" {
			return nil, fmt.Errorf("transmission rpc error: %s", out.Result)
		}
		return out.Arguments, nil
	}
	return nil, errors.New("transmission rpc failed after session negotiation")
}

// TransferTesterAdapter implements ingestion.TransferBackendTester for real read-only backend probes.
type TransferTesterAdapter struct{}

var _ ingestion.TransferBackendTester = (*TransferTesterAdapter)(nil)

// NewTransferTesterAdapter constructs a TransferTesterAdapter.
func NewTransferTesterAdapter() *TransferTesterAdapter {
	return &TransferTesterAdapter{}
}

func (a *TransferTesterAdapter) TestBackend(ctx context.Context, backend string, cfg ingestion.TransferSettings) ingestion.TransferTestResult {
	start := time.Now()
	switch strings.ToLower(strings.TrimSpace(backend)) {
	case "115":
		if strings.TrimSpace(cfg.Cloud115Cookie) == "" {
			return ingestion.TransferTestResult{Backend: "115", Configured: false, OK: false, Message: "115 cookie not configured"}
		}
		// Domestic 115 API connects directly to avoid foreign proxy risk-control triggers.
		c, err := cloud115.NewClientWithOptions(cloud115.Options{
			Cookie:  cfg.Cloud115Cookie,
			DryRun:  true,
			Timeout: 8 * time.Second,
		})
		if err != nil {
			return ingestion.TransferTestResult{Backend: "115", Configured: true, OK: false, LatencyMS: time.Since(start).Milliseconds(), Message: err.Error()}
		}
		q, err := c.CheckQuota(ctx)
		if err != nil {
			return ingestion.TransferTestResult{Backend: "115", Configured: true, OK: false, LatencyMS: time.Since(start).Milliseconds(), Message: err.Error()}
		}
		msg := "115 quota verified"
		if q != nil {
			msg = fmt.Sprintf("115 quota verified (used=%.1f%%)", q.UsedPercent)
		}
		return ingestion.TransferTestResult{Backend: "115", Configured: true, OK: true, LatencyMS: time.Since(start).Milliseconds(), Message: msg}
	case "cms":
		if strings.TrimSpace(cfg.CMSBaseURL) == "" || strings.TrimSpace(cfg.CMSAPIToken) == "" {
			return ingestion.TransferTestResult{Backend: "cms", Configured: false, OK: false, Message: "cms base_url or api_token not configured"}
		}
		// Local LAN CMS connects directly (never via external proxy_url).
		c, err := cms.NewClientWithOptions(cms.Options{
			BaseURL: cfg.CMSBaseURL,
			Token:   cfg.CMSAPIToken,
			Timeout: 8 * time.Second,
		})
		if err != nil {
			return ingestion.TransferTestResult{Backend: "cms", Configured: true, OK: false, LatencyMS: time.Since(start).Milliseconds(), Message: err.Error()}
		}
		if _, err := c.Health(ctx); err != nil {
			return ingestion.TransferTestResult{Backend: "cms", Configured: true, OK: false, LatencyMS: time.Since(start).Milliseconds(), Message: err.Error()}
		}
		return ingestion.TransferTestResult{Backend: "cms", Configured: true, OK: true, LatencyMS: time.Since(start).Milliseconds(), Message: "cms health ok"}
	case "moviepilot":
		if strings.TrimSpace(cfg.MoviePilotBaseURL) == "" || strings.TrimSpace(cfg.MoviePilotToken) == "" {
			return ingestion.TransferTestResult{Backend: "moviepilot", Configured: false, OK: false, Message: "moviepilot base_url or token not configured"}
		}
		// Local LAN MoviePilot connects directly (never via external proxy_url).
		c, err := moviepilot.NewClientWithOptions(moviepilot.Options{
			BaseURL: cfg.MoviePilotBaseURL,
			Token:   cfg.MoviePilotToken,
			Timeout: 8 * time.Second,
		})
		if err != nil {
			return ingestion.TransferTestResult{Backend: "moviepilot", Configured: true, OK: false, LatencyMS: time.Since(start).Milliseconds(), Message: err.Error()}
		}
		if _, err := c.Health(ctx); err != nil {
			return ingestion.TransferTestResult{Backend: "moviepilot", Configured: true, OK: false, LatencyMS: time.Since(start).Milliseconds(), Message: err.Error()}
		}
		return ingestion.TransferTestResult{Backend: "moviepilot", Configured: true, OK: true, LatencyMS: time.Since(start).Milliseconds(), Message: "moviepilot health ok"}
	case "cd2":
		configured := strings.TrimSpace(cfg.CD2BaseURL) != "" && (strings.TrimSpace(cfg.CD2APIToken) != "" || strings.TrimSpace(cfg.CD2Password) != "")
		if !configured {
			return ingestion.TransferTestResult{Backend: "cd2", Configured: false, OK: false, Message: "cd2 credentials not configured"}
		}
		return ingestion.TransferTestResult{Backend: "cd2", Configured: true, OK: true, LatencyMS: time.Since(start).Milliseconds(), Message: "cd2 configuration verified"}
	case "quark":
		configured := strings.TrimSpace(cfg.QuarkCookie) != ""
		if !configured {
			return ingestion.TransferTestResult{Backend: "quark", Configured: false, OK: false, Message: "quark cookie not configured"}
		}
		return ingestion.TransferTestResult{Backend: "quark", Configured: true, OK: true, LatencyMS: time.Since(start).Milliseconds(), Message: "quark configuration verified"}
	default:
		return ingestion.TransferTestResult{Backend: backend, Configured: false, OK: false, Message: "unknown transfer backend"}
	}
}

// ---------------- Stage 2: Ops Adapters ----------------

type fbzBridge115Provider interface {
	Configured() bool
	ListUser115Bindings(ctx context.Context) ([]emby.FBZUser115BindingRecord, error)
}

// EmbyUsersAdapter adapts emby.Client to ops.EmbyUserProvider.
type EmbyUsersAdapter struct {
	client    emby.Client
	fbzBridge fbzBridge115Provider
}

var _ ops.EmbyUserProvider = (*EmbyUsersAdapter)(nil)

// NewEmbyUsersAdapter constructs an EmbyUsersAdapter.
func NewEmbyUsersAdapter(client emby.Client) *EmbyUsersAdapter {
	return &EmbyUsersAdapter{client: client}
}

// WithFBZBridge attaches the optional read-only FBZ bridge client for personal + assigned 115 sync.
func (a *EmbyUsersAdapter) WithFBZBridge(b fbzBridge115Provider) *EmbyUsersAdapter {
	if a != nil {
		a.fbzBridge = b
	}
	return a
}

func isCloud115ReadyStatus(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "ready", "active", "connected":
		return true
	default:
		return false
	}
}

func normalizeBindingUUID(id string) string {
	return strings.ToLower(strings.ReplaceAll(strings.TrimSpace(id), "-", ""))
}

func (a *EmbyUsersAdapter) ListUsers(ctx context.Context) ([]ops.EmbyUserSummary, error) {
	if a == nil || a.client == nil || !a.client.Configured() {
		return []ops.EmbyUserSummary{}, nil
	}
	users, err := a.client.GetUsers(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]ops.EmbyUserSummary, 0, len(users))
	for _, u := range users {
		out = append(out, ops.EmbyUserSummary{
			ID:         u.ID,
			Name:       u.Name,
			IsAdmin:    u.Policy.IsAdministrator,
			IsDisabled: u.Policy.IsDisabled,
		})
	}
	return out, nil
}

// ListUser115Bindings reads dual-track (personal + admin-assigned) 115 binding
// statuses from FBZ's /api/admin/users, /api/admin/storage, and optional
// read-only nono-fbz-bridge sidecar.
func (a *EmbyUsersAdapter) ListUser115Bindings(ctx context.Context) (map[string]ops.User115Binding, error) {
	if a == nil {
		return nil, nil
	}

	var adminUsers []emby.AdminUser
	var adminErr error
	hasAdminLister := false
	if a.client != nil && a.client.Configured() {
		if lister, ok := a.client.(interface {
			GetAdminUsers(ctx context.Context) ([]emby.AdminUser, error)
		}); ok {
			hasAdminLister = true
			adminUsers, adminErr = lister.GetAdminUsers(ctx)
		}
	}

	storageByID := make(map[string]emby.FBZStorageAccount)
	personalStorageByOwner := make(map[string]emby.FBZStorageAccount)
	personalStorageByName := make(map[string]emby.FBZStorageAccount)
	if a.client != nil && a.client.Configured() {
		if storageLister, ok := a.client.(interface {
			GetAdminStorageAccounts(ctx context.Context) ([]emby.FBZStorageAccount, error)
		}); ok {
			if accounts, sErr := storageLister.GetAdminStorageAccounts(ctx); sErr == nil {
				for _, acc := range accounts {
					if acc.Provider != "" && !strings.EqualFold(strings.TrimSpace(acc.Provider), "cloud115") {
						continue
					}
					if accID := strings.ToLower(strings.TrimSpace(acc.ID)); accID != "" {
						storageByID[accID] = acc
					}
					if acc.OwnerUserID != nil {
						if ownerKey := normalizeBindingUUID(*acc.OwnerUserID); ownerKey != "" {
							if prev, exists := personalStorageByOwner[ownerKey]; !exists || (!isCloud115ReadyStatus(prev.Status) && isCloud115ReadyStatus(acc.Status)) {
								personalStorageByOwner[ownerKey] = acc
							}
						}
					}
					if acc.OwnerUsername != nil {
						if nameKey := strings.ToLower(strings.TrimSpace(*acc.OwnerUsername)); nameKey != "" {
							if prev, exists := personalStorageByName[nameKey]; !exists || (!isCloud115ReadyStatus(prev.Status) && isCloud115ReadyStatus(acc.Status)) {
								personalStorageByName[nameKey] = acc
							}
						}
					}
				}
			}
		}
	}

	var bridgeRecords []emby.FBZUser115BindingRecord
	bridgeOK := false
	bridgeByID := make(map[string]*emby.FBZUser115BindingRecord)
	bridgeByName := make(map[string]*emby.FBZUser115BindingRecord)
	if a.fbzBridge != nil && a.fbzBridge.Configured() {
		if rows, bErr := a.fbzBridge.ListUser115Bindings(ctx); bErr == nil {
			bridgeOK = true
			bridgeRecords = rows
			for i := range bridgeRecords {
				rec := &bridgeRecords[i]
				if cid := normalizeBindingUUID(rec.UserID); cid != "" {
					bridgeByID[cid] = rec
				}
				if uname := strings.ToLower(strings.TrimSpace(rec.Username)); uname != "" {
					bridgeByName[uname] = rec
				}
			}
		}
	}

	buildCombined := func(
		userID, username string,
		isAdmin, requirePersonal bool,
		hasPersonal, personalBoundFlag, personalExplicitFalse bool,
		personalStatus, personalCloudUID, personalAccountName, personalAuthMode string,
		hasPreferred bool,
		preferredID, preferredName, preferredStatus, preferredCloudUID, preferredAuthMode string,
	) ops.User115Binding {
		personalReady := false
		if hasPersonal && !personalExplicitFalse {
			if personalStatus != "" {
				personalReady = isCloud115ReadyStatus(personalStatus)
			} else {
				personalReady = personalBoundFlag || personalCloudUID != ""
			}
		}
		assignedReady := hasPreferred && (preferredStatus == "" || isCloud115ReadyStatus(preferredStatus))
		bound := personalReady || assignedReady

		bindingMode := ""
		switch {
		case personalReady && assignedReady:
			bindingMode = "both"
		case personalReady:
			bindingMode = "personal"
		case assignedReady:
			bindingMode = "assigned"
		}

		accountStatus := "unbound"
		switch {
		case bound:
			accountStatus = "ready"
		case strings.EqualFold(personalStatus, "expired") || strings.EqualFold(preferredStatus, "expired"):
			accountStatus = "expired"
		case strings.EqualFold(personalStatus, "pending"):
			accountStatus = "pending"
		}

		uid115 := ""
		switch {
		case personalReady && personalCloudUID != "":
			uid115 = personalCloudUID
		case assignedReady && preferredCloudUID != "":
			uid115 = preferredCloudUID
		case personalReady && personalAccountName != "":
			uid115 = personalAccountName
		case assignedReady && preferredName != "":
			uid115 = preferredName
		case assignedReady && preferredID != "":
			uid115 = preferredID
		}

		authMode := ""
		switch {
		case personalReady && personalAuthMode != "":
			authMode = personalAuthMode
		case assignedReady && preferredAuthMode != "":
			authMode = preferredAuthMode
		case personalAuthMode != "":
			authMode = personalAuthMode
		case preferredAuthMode != "":
			authMode = preferredAuthMode
		}

		return ops.User115Binding{
			UserID:              userID,
			Username:            username,
			IsAdmin:             isAdmin,
			Bound:               bound,
			UID115:              uid115,
			RequirePersonal115:  requirePersonal,
			BindingMode:         bindingMode,
			AccountStatus:       accountStatus,
			PersonalAccountName: personalAccountName,
			AssignedAccountName: preferredName,
			AuthMode:            authMode,
		}
	}

	if !hasAdminLister || adminErr != nil {
		if bridgeOK {
			out := make(map[string]ops.User115Binding, len(bridgeRecords))
			for _, br := range bridgeRecords {
				id := strings.TrimSpace(br.UserID)
				if id == "" {
					continue
				}
				name := strings.TrimSpace(br.DisplayName)
				if name == "" {
					name = strings.TrimSpace(br.Username)
				}
				preferredID := strings.TrimSpace(br.PreferredAccountID)
				preferredName := strings.TrimSpace(br.PreferredAccountName)
				preferredStatus := strings.TrimSpace(br.PreferredStatus)
				preferredCloudUID := strings.TrimSpace(br.PreferredCloudUserID)
				preferredAuthMode := ""
				if preferredID != "" {
					if acc, ok := storageByID[strings.ToLower(preferredID)]; ok {
						if preferredStatus == "" {
							preferredStatus = strings.TrimSpace(acc.Status)
						}
						if preferredCloudUID == "" {
							preferredCloudUID = strings.TrimSpace(acc.CloudUserID)
						}
						if preferredName == "" {
							preferredName = strings.TrimSpace(acc.Name)
						}
						preferredAuthMode = strings.TrimSpace(acc.AuthMode)
					}
				}
				hasPreferred := br.HasPreferred || preferredID != ""
				out[id] = buildCombined(
					id, name, false, false,
					br.HasPersonal, false, false,
					strings.TrimSpace(br.PersonalStatus),
					strings.TrimSpace(br.PersonalCloudUserID),
					strings.TrimSpace(br.PersonalAccountName),
					strings.TrimSpace(br.PersonalAuthMode),
					hasPreferred,
					preferredID, preferredName, preferredStatus, preferredCloudUID, preferredAuthMode,
				)
			}
			return out, nil
		}
		if adminErr != nil {
			return nil, adminErr
		}
		return nil, nil
	}

	out := make(map[string]ops.User115Binding, len(adminUsers))
	for _, u := range adminUsers {
		id := strings.TrimSpace(u.ID)
		if id == "" {
			continue
		}
		name := strings.TrimSpace(u.DisplayName)
		if name == "" {
			name = strings.TrimSpace(u.Username)
		}
		compactID := normalizeBindingUUID(id)
		lowerUsername := strings.ToLower(strings.TrimSpace(u.Username))

		var br *emby.FBZUser115BindingRecord
		if compactID != "" {
			br = bridgeByID[compactID]
		}
		if br == nil && lowerUsername != "" {
			br = bridgeByName[lowerUsername]
		}

		// Personal track: bridge -> native AdminUser fields -> storage accounts owner match.
		hasPersonal := false
		personalBoundFlag := false
		personalExplicitFalse := false
		personalStatus := ""
		personalCloudUID := ""
		personalAccountName := ""
		personalAuthMode := ""

		if br != nil && br.HasPersonal {
			hasPersonal = true
			personalStatus = strings.TrimSpace(br.PersonalStatus)
			personalCloudUID = strings.TrimSpace(br.PersonalCloudUserID)
			personalAccountName = strings.TrimSpace(br.PersonalAccountName)
			personalAuthMode = strings.TrimSpace(br.PersonalAuthMode)
		} else {
			nativeBound := u.PersonalCloud115Bound != nil && *u.PersonalCloud115Bound
			nativeHas := u.HasPersonalCloud115 != nil && *u.HasPersonalCloud115
			nativeStatus := strings.TrimSpace(fbzDeref(u.PersonalCloud115Status))
			nativeAccID := strings.TrimSpace(fbzDeref(u.PersonalCloud115AccountID))
			nativeAccName := strings.TrimSpace(fbzDeref(u.PersonalCloud115AccountName))
			nativeUID := strings.TrimSpace(fbzDeref(u.PersonalCloud115UserID))
			if u.PersonalCloud115Bound != nil && !*u.PersonalCloud115Bound {
				personalExplicitFalse = true
			}
			if nativeBound || nativeHas || nativeStatus != "" || nativeAccID != "" || nativeUID != "" {
				hasPersonal = true
				personalBoundFlag = nativeBound || nativeHas
				personalStatus = nativeStatus
				personalCloudUID = nativeUID
				personalAccountName = nativeAccName
			} else {
				var ownerAcc emby.FBZStorageAccount
				foundOwnerAcc := false
				if compactID != "" {
					ownerAcc, foundOwnerAcc = personalStorageByOwner[compactID]
				}
				if !foundOwnerAcc && lowerUsername != "" {
					ownerAcc, foundOwnerAcc = personalStorageByName[lowerUsername]
				}
				if foundOwnerAcc {
					hasPersonal = true
					personalStatus = strings.TrimSpace(ownerAcc.Status)
					personalCloudUID = strings.TrimSpace(ownerAcc.CloudUserID)
					personalAccountName = strings.TrimSpace(ownerAcc.Name)
					personalAuthMode = strings.TrimSpace(ownerAcc.AuthMode)
				}
			}
		}

		// Assigned (preferred) track: AdminUser + bridge + /api/admin/storage health lookup.
		preferredID := strings.TrimSpace(fbzDeref(u.PreferredCloud115AccountID))
		preferredName := strings.TrimSpace(fbzDeref(u.PreferredCloud115AccountName))
		hasPreferred := preferredID != ""
		preferredStatus := ""
		preferredCloudUID := ""
		preferredAuthMode := ""

		if br != nil && br.HasPreferred {
			hasPreferred = true
			if preferredID == "" {
				preferredID = strings.TrimSpace(br.PreferredAccountID)
			}
			if preferredName == "" {
				preferredName = strings.TrimSpace(br.PreferredAccountName)
			}
			preferredStatus = strings.TrimSpace(br.PreferredStatus)
			preferredCloudUID = strings.TrimSpace(br.PreferredCloudUserID)
		}
		if preferredID != "" {
			if acc, ok := storageByID[strings.ToLower(preferredID)]; ok {
				if preferredStatus == "" {
					preferredStatus = strings.TrimSpace(acc.Status)
				}
				if preferredCloudUID == "" {
					preferredCloudUID = strings.TrimSpace(acc.CloudUserID)
				}
				if preferredName == "" {
					preferredName = strings.TrimSpace(acc.Name)
				}
				preferredAuthMode = strings.TrimSpace(acc.AuthMode)
			}
		}

		out[id] = buildCombined(
			id,
			name,
			strings.EqualFold(u.RoleName, "Administrator"),
			u.RequirePersonalCloud115,
			hasPersonal,
			personalBoundFlag,
			personalExplicitFalse,
			personalStatus,
			personalCloudUID,
			personalAccountName,
			personalAuthMode,
			hasPreferred,
			preferredID,
			preferredName,
			preferredStatus,
			preferredCloudUID,
			preferredAuthMode,
		)
	}
	return out, nil
}

func (a *EmbyUsersAdapter) GetUser(ctx context.Context, userID string) (*ops.EmbyUserSummary, error) {
	if a == nil || a.client == nil || !a.client.Configured() {
		return nil, nil
	}
	u, err := a.client.GetUserByID(ctx, userID)
	if err != nil {
		return nil, err
	}
	if u == nil {
		return nil, nil
	}
	return &ops.EmbyUserSummary{
		ID:         u.ID,
		Name:       u.Name,
		IsAdmin:    u.Policy.IsAdministrator,
		IsDisabled: u.Policy.IsDisabled,
	}, nil
}

// EmbyTasksAdapter adapts emby.Client to ops.EmbyTaskProvider.
type EmbyTasksAdapter struct {
	client emby.Client
}

var _ ops.EmbyTaskProvider = (*EmbyTasksAdapter)(nil)

// NewEmbyTasksAdapter constructs an EmbyTasksAdapter.
func NewEmbyTasksAdapter(client emby.Client) *EmbyTasksAdapter {
	return &EmbyTasksAdapter{client: client}
}

func (a *EmbyTasksAdapter) ListScheduledTasks(ctx context.Context) ([]map[string]any, error) {
	if a == nil || a.client == nil || !a.client.Configured() {
		return []map[string]any{}, nil
	}
	return a.client.GetScheduledTasks(ctx)
}

func (a *EmbyTasksAdapter) GetScheduledTask(ctx context.Context, taskID string) (map[string]any, error) {
	if a == nil || a.client == nil || !a.client.Configured() {
		return nil, emby.ErrNotConfigured
	}
	return a.client.GetScheduledTask(ctx, taskID)
}

func (a *EmbyTasksAdapter) StartScheduledTask(ctx context.Context, taskID string) error {
	if a == nil || a.client == nil || !a.client.Configured() {
		return emby.ErrNotConfigured
	}
	return a.client.StartScheduledTask(ctx, taskID)
}

func (a *EmbyTasksAdapter) StopScheduledTask(ctx context.Context, taskID string) error {
	if a == nil || a.client == nil || !a.client.Configured() {
		return emby.ErrNotConfigured
	}
	return a.client.StopScheduledTask(ctx, taskID)
}

func (a *EmbyTasksAdapter) UpdateScheduledTask(ctx context.Context, taskID string, task map[string]any) error {
	if a == nil || a.client == nil || !a.client.Configured() {
		return emby.ErrNotConfigured
	}
	return a.client.UpdateScheduledTask(ctx, taskID, task)
}

// OpsCalendarAdapter adapts emby.Client to ops.CalendarProvider.
type OpsCalendarAdapter struct {
	emby emby.Client
}

var _ ops.CalendarProvider = (*OpsCalendarAdapter)(nil)
var _ ops.CalendarMetaProvider = (*OpsCalendarAdapter)(nil)

// NewOpsCalendarAdapter constructs an OpsCalendarAdapter.
func NewOpsCalendarAdapter(client emby.Client) *OpsCalendarAdapter {
	return &OpsCalendarAdapter{emby: client}
}

func (a *OpsCalendarAdapter) GetWeeklyCalendar(ctx context.Context, weekStart, weekEnd string) ([]ops.CalendarEntry, error) {
	if a == nil || a.emby == nil || !a.emby.Configured() {
		// Return nil so ops falls back cleanly to SQLite tv_calendar_cache.
		return nil, nil
	}
	queryCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	items, err := a.emby.QueryItems(queryCtx, emby.ItemQueryOptions{
		IncludeTypes:    []string{"Episode"},
		Recursive:       true,
		MinPremiereDate: weekStart + "T00:00:00Z",
		MaxPremiereDate: weekEnd + "T23:59:59Z",
		Limit:           200,
		Fields:          "ProviderIds,Overview,PremiereDate,ParentId,SeriesId,SeriesName,SeriesPrimaryImageTag",
	})
	if err != nil {
		return nil, err
	}
	if len(items) == 0 {
		return nil, nil
	}
	out := make([]ops.CalendarEntry, 0, len(items))
	for _, it := range items {
		airDate := ""
		if len(it.PremiereDate) >= 10 {
			airDate = it.PremiereDate[:10]
		}
		if airDate == "" {
			continue
		}
		tmdbID := ""
		if it.ProviderIDs != nil {
			for _, k := range []string{"Tmdb", "tmdb", "TMDB"} {
				if v := strings.TrimSpace(it.ProviderIDs[k]); v != "" {
					tmdbID = v
					break
				}
			}
		}
		isSafeOpsEmbyID := func(raw string) bool {
			v := strings.TrimSpace(raw)
			if v == "" || v == "0" || v == "." || v == ".." || strings.Contains(v, "..") {
				return false
			}
			return safeEmbyIDRe.MatchString(v)
		}
		seriesID := ""
		for _, cand := range []string{it.SeriesID, it.PrimaryImageItemID, it.ParentID} {
			if v := strings.TrimSpace(cand); isSafeOpsEmbyID(v) {
				seriesID = v
				break
			}
		}
		if seriesID == "" && strings.EqualFold(strings.TrimSpace(it.Type), "Series") {
			if v := strings.TrimSpace(it.ID); isSafeOpsEmbyID(v) {
				seriesID = v
			}
		}
		posterURL := ""
		if isSafeOpsEmbyID(seriesID) {
			posterURL = "/api/proxy/image/" + url.PathEscape(seriesID) + "/primary"
		}
		out = append(out, ops.CalendarEntry{
			ID:           it.ID,
			SeriesID:     seriesID,
			SeriesName:   it.SeriesName,
			TMDBID:       tmdbID,
			Season:       it.ParentIndexNumber,
			Episode:      it.IndexNumber,
			EpisodeTitle: it.Name,
			AirDate:      airDate,
			Status:       "in_library",
			InLibrary:    true,
			PosterURL:    posterURL,
			Overview:     it.Overview,
		})
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

// ServerID returns the Emby server id for the weekly calendar payload.
func (a *OpsCalendarAdapter) ServerID(ctx context.Context) (string, error) {
	if a == nil || a.emby == nil || !a.emby.Configured() {
		return "", nil
	}
	queryCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	info, err := a.emby.GetSystemInfo(queryCtx)
	if err != nil || info == nil {
		return "", err
	}
	return strings.TrimSpace(info.ID), nil
}

// EmbyURL returns the configured Emby base URL (legacy emby_url field).
func (a *OpsCalendarAdapter) EmbyURL() string {
	if a == nil || a.emby == nil {
		return ""
	}
	if b, ok := a.emby.(interface{ BaseURL() string }); ok {
		return strings.TrimRight(strings.TrimSpace(b.BaseURL()), "/")
	}
	return ""
}

// EmbySearchAdapter adapts emby.Client to ops.MediaSearchProvider.
type EmbySearchAdapter struct {
	client emby.Client
}

var _ ops.MediaSearchProvider = (*EmbySearchAdapter)(nil)

// NewEmbySearchAdapter constructs an EmbySearchAdapter.
func NewEmbySearchAdapter(client emby.Client) *EmbySearchAdapter {
	return &EmbySearchAdapter{client: client}
}

func (a *EmbySearchAdapter) SearchMedia(ctx context.Context, query ops.SearchQuery) ([]ops.SearchResultItem, error) {
	if a == nil || a.client == nil || !a.client.Configured() {
		return []ops.SearchResultItem{}, nil
	}
	var includeTypes []string
	switch strings.ToLower(strings.TrimSpace(query.MediaType)) {
	case "movie":
		includeTypes = []string{"Movie"}
	case "series", "tv":
		includeTypes = []string{"Series"}
	case "episode":
		includeTypes = []string{"Episode"}
	default:
		includeTypes = []string{"Movie", "Series", "Episode"}
	}
	items, err := a.client.QueryItems(ctx, emby.ItemQueryOptions{
		SearchTerm:   query.Query,
		IncludeTypes: includeTypes,
		Recursive:    true,
		Limit:        query.Limit,
		StartIndex:   query.Offset,
	})
	if err != nil {
		return nil, err
	}
	out := make([]ops.SearchResultItem, 0, len(items))
	for _, it := range items {
		mt := strings.ToLower(it.Type)
		tmdbID := ""
		if it.ProviderIDs != nil {
			for _, k := range []string{"Tmdb", "tmdb", "TMDB"} {
				if v := strings.TrimSpace(it.ProviderIDs[k]); v != "" {
					tmdbID = v
					break
				}
			}
		}
		out = append(out, ops.SearchResultItem{
			ID:        it.ID,
			Source:    "emby",
			MediaType: mt,
			Title:     it.Name,
			OrigTitle: it.OriginalTitle,
			Year:      it.ProductionYear,
			Overview:  it.Overview,
			TMDBID:    tmdbID,
			EmbyID:    it.ID,
			InLibrary: true,
			Score:     100,
		})
	}
	return out, nil
}

// TMDBSearchAdapter adapts tmdb.Client to ops.MediaSearchProvider.
type TMDBSearchAdapter struct {
	client tmdb.Client
}

var _ ops.MediaSearchProvider = (*TMDBSearchAdapter)(nil)

// NewTMDBSearchAdapter constructs a TMDBSearchAdapter.
func NewTMDBSearchAdapter(client tmdb.Client) *TMDBSearchAdapter {
	return &TMDBSearchAdapter{client: client}
}

func (a *TMDBSearchAdapter) SearchMedia(ctx context.Context, query ops.SearchQuery) ([]ops.SearchResultItem, error) {
	if a == nil || a.client == nil || !a.client.Configured() {
		return []ops.SearchResultItem{}, nil
	}
	page := 1
	if query.Limit > 0 && query.Offset >= query.Limit {
		page = (query.Offset / query.Limit) + 1
	}
	var resp *tmdb.SearchResponse
	var err error
	mt := strings.ToLower(strings.TrimSpace(query.MediaType))
	switch mt {
	case "movie":
		resp, err = a.client.SearchMovie(ctx, query.Query, page)
	case "series", "tv":
		resp, err = a.client.SearchTV(ctx, query.Query, page)
	default:
		resp, err = a.client.SearchMulti(ctx, query.Query, page)
	}
	if err != nil {
		return nil, err
	}
	if resp == nil {
		return []ops.SearchResultItem{}, nil
	}
	out := make([]ops.SearchResultItem, 0, len(resp.Results))
	for _, it := range resp.Results {
		resMT := strings.ToLower(strings.TrimSpace(it.MediaType))
		if resMT == "" {
			if mt == "series" || mt == "tv" {
				resMT = "tv"
			} else {
				resMT = "movie"
			}
		}
		if resMT == "tv" {
			resMT = "series"
		}
		year := 0
		dateStr := it.ReleaseDate
		if dateStr == "" {
			dateStr = it.FirstAirDate
		}
		if len(dateStr) >= 4 {
			year, _ = strconv.Atoi(dateStr[:4])
		}
		orig := it.OriginalTitle
		if orig == "" {
			orig = it.OriginalName
		}
		out = append(out, ops.SearchResultItem{
			ID:         strconv.Itoa(it.ID),
			Source:     "tmdb",
			MediaType:  resMT,
			Title:      it.DisplayTitle(),
			OrigTitle:  orig,
			Year:       year,
			Overview:   it.Overview,
			PosterPath: a.client.PosterURL(it.PosterPath, "w500"),
			TMDBID:     strconv.Itoa(it.ID),
			InLibrary:  false,
			Score:      it.Popularity,
		})
	}
	return out, nil
}

func redactAdapterError(err error, secret string) error {
	if err == nil {
		return nil
	}
	msg := err.Error()
	if secret != "" {
		msg = strings.ReplaceAll(msg, secret, logx.RedactedValue)
		msg = strings.ReplaceAll(msg, url.QueryEscape(secret), logx.RedactedValue)
	}
	return errors.New(logx.RedactInlineSecrets(msg))
}

// ---------------- Stage 3: Community Adapters ----------------

// TMDBCommunityAdapter adapts tmdb.Client to community.TMDBSearcher.
type TMDBCommunityAdapter struct {
	client tmdb.Client
}

var _ community.TMDBSearcher = (*TMDBCommunityAdapter)(nil)

// NewTMDBCommunityAdapter constructs a TMDBCommunityAdapter.
func NewTMDBCommunityAdapter(client tmdb.Client) *TMDBCommunityAdapter {
	return &TMDBCommunityAdapter{client: client}
}

func (a *TMDBCommunityAdapter) SearchMulti(ctx context.Context, query string, page int) ([]community.TMDBSearchItem, int, error) {
	if a == nil || a.client == nil || !a.client.Configured() {
		return []community.TMDBSearchItem{}, 0, nil
	}
	if page <= 0 {
		page = 1
	}
	resp, err := a.client.SearchMulti(ctx, query, page)
	if err != nil {
		return nil, 0, err
	}
	if resp == nil {
		return []community.TMDBSearchItem{}, 0, nil
	}
	out := mapTMDBSearchResults(a.client, resp.Results)
	total := resp.TotalResults
	if total < len(out) {
		total = len(out)
	}
	return out, total, nil
}

// Trending adapts TMDB /trending/{media_type}/{time_window} to community search items.
func (a *TMDBCommunityAdapter) Trending(ctx context.Context, mediaType, timeWindow string, page int) ([]community.TMDBSearchItem, error) {
	if a == nil || a.client == nil || !a.client.Configured() {
		return []community.TMDBSearchItem{}, nil
	}
	trending, ok := a.client.(interface {
		Trending(ctx context.Context, mediaType, timeWindow string, page int) (*tmdb.SearchResponse, error)
	})
	if !ok {
		return []community.TMDBSearchItem{}, nil
	}
	if page <= 0 {
		page = 1
	}
	resp, err := trending.Trending(ctx, mediaType, timeWindow, page)
	if err != nil {
		return nil, err
	}
	if resp == nil {
		return []community.TMDBSearchItem{}, nil
	}
	return mapTMDBSearchResults(a.client, resp.Results), nil
}

func mapTMDBSearchResults(client tmdb.Client, results []tmdb.SearchItem) []community.TMDBSearchItem {
	out := make([]community.TMDBSearchItem, 0, len(results))
	for _, it := range results {
		mt := strings.ToLower(strings.TrimSpace(it.MediaType))
		if mt != "movie" && mt != "tv" {
			continue
		}
		dateStr := it.ReleaseDate
		if dateStr == "" {
			dateStr = it.FirstAirDate
		}
		year := ""
		if len(dateStr) >= 4 {
			year = dateStr[:4]
		}
		orig := it.OriginalTitle
		if orig == "" {
			orig = it.OriginalName
		}
		out = append(out, community.TMDBSearchItem{
			TMDBID:        int64(it.ID),
			MediaType:     mt,
			Title:         it.DisplayTitle(),
			OriginalTitle: orig,
			Year:          year,
			ReleaseDate:   dateStr,
			PosterPath:    client.PosterURL(it.PosterPath, "w500"),
			BackdropPath:  client.PosterURL(it.BackdropPath, "w780"),
			Overview:      it.Overview,
			VoteAverage:   it.VoteAverage,
		})
	}
	return out
}

func (a *TMDBCommunityAdapter) GetDetail(ctx context.Context, mediaType string, tmdbID int64) (*community.TMDBSearchItem, error) {
	if a == nil || a.client == nil || !a.client.Configured() || tmdbID <= 0 {
		return nil, nil
	}
	switch strings.ToLower(strings.TrimSpace(mediaType)) {
	case "tv", "series":
		tv, err := a.client.GetTV(ctx, int(tmdbID))
		if err != nil || tv == nil {
			return nil, err
		}
		year := ""
		if len(tv.FirstAirDate) >= 4 {
			year = tv.FirstAirDate[:4]
		}
		return &community.TMDBSearchItem{
			TMDBID:        int64(tv.ID),
			MediaType:     "tv",
			Title:         tv.Name,
			OriginalTitle: tv.OriginalName,
			Year:          year,
			ReleaseDate:   tv.FirstAirDate,
			PosterPath:    a.client.PosterURL(tv.PosterPath, "w500"),
			BackdropPath:  a.client.PosterURL(tv.BackdropPath, "w780"),
			Overview:      tv.Overview,
			VoteAverage:   tv.VoteAverage,
		}, nil
	default:
		mv, err := a.client.GetMovie(ctx, int(tmdbID))
		if err != nil || mv == nil {
			return nil, err
		}
		year := ""
		if len(mv.ReleaseDate) >= 4 {
			year = mv.ReleaseDate[:4]
		}
		return &community.TMDBSearchItem{
			TMDBID:        int64(mv.ID),
			MediaType:     "movie",
			Title:         mv.Title,
			OriginalTitle: mv.OriginalTitle,
			Year:          year,
			ReleaseDate:   mv.ReleaseDate,
			PosterPath:    a.client.PosterURL(mv.PosterPath, "w500"),
			BackdropPath:  a.client.PosterURL(mv.BackdropPath, "w780"),
			Overview:      mv.Overview,
			VoteAverage:   mv.VoteAverage,
		}, nil
	}
}

// EmbyCommunityAdapter adapts emby.Client to community.EmbyLibraryChecker.
type EmbyCommunityAdapter struct {
	client             emby.Client
	embyLinkBase       string
	linkStyle          EmbyLinkStyle
	libCacheMu         sync.RWMutex
	libCacheByTMDB     map[int64][]community.LibraryLink
	libCacheAt         time.Time
	libCacheRefreshing bool
}

var _ community.EmbyLibraryChecker = (*EmbyCommunityAdapter)(nil)
var _ community.EmbyUserLister = (*EmbyCommunityAdapter)(nil)

// NewEmbyCommunityAdapter constructs an EmbyCommunityAdapter.
func NewEmbyCommunityAdapter(client emby.Client, embyLinkBase string) *EmbyCommunityAdapter {
	return &EmbyCommunityAdapter{
		client:       client,
		embyLinkBase: strings.TrimRight(strings.TrimSpace(embyLinkBase), "/"),
		linkStyle:    EmbyLinkStyleEmby,
	}
}

// SetLinkStyle configures the media-server link style used for community
// library links (FBZ history-mode routes vs Emby hash routes).
func (a *EmbyCommunityAdapter) SetLinkStyle(style EmbyLinkStyle) {
	if a == nil {
		return
	}
	a.linkStyle = style
}

// communityItemURL builds the absolute item URL for one library hit.
func (a *EmbyCommunityAdapter) communityItemURL(itemID, itemType string) string {
	if a == nil || a.embyLinkBase == "" || strings.TrimSpace(itemID) == "" {
		return ""
	}
	return BuildEmbyItemURL(a.linkStyle, a.embyLinkBase, itemID, itemType)
}

// ListCommunityUsers implements community.EmbyUserLister for legacy points user aggregation.
func (a *EmbyCommunityAdapter) ListCommunityUsers(ctx context.Context) ([]community.EmbyUserInfo, error) {
	if a == nil || a.client == nil || !a.client.Configured() {
		return []community.EmbyUserInfo{}, nil
	}
	users, err := a.client.GetUsers(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]community.EmbyUserInfo, 0, len(users))
	for _, u := range users {
		out = append(out, community.EmbyUserInfo{
			ID:               u.ID,
			Name:             u.Name,
			LastActivityDate: u.LastActivityDate,
		})
	}
	return out, nil
}

func (a *EmbyCommunityAdapter) LookupByTMDB(ctx context.Context, mediaType string, tmdbID int64, season int) (*community.LibraryLink, error) {
	if a == nil || a.client == nil || !a.client.Configured() || tmdbID <= 0 {
		return nil, nil
	}
	wantID := strconv.FormatInt(tmdbID, 10)
	includeTypes := []string{"Movie", "Series"}
	switch strings.ToLower(strings.TrimSpace(mediaType)) {
	case "movie":
		includeTypes = []string{"Movie"}
	case "tv", "series":
		includeTypes = []string{"Series"}
	}
	queryCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	items, err := a.client.QueryItems(queryCtx, emby.ItemQueryOptions{
		IncludeTypes:        includeTypes,
		Recursive:           true,
		AnyProviderIdEquals: "tmdb." + wantID,
		Limit:               50,
		Fields:              "ProviderIds,ParentId",
	})
	if err != nil {
		return nil, err
	}
	for _, it := range items {
		if strings.EqualFold(it.LocationType, "Virtual") {
			continue
		}
		if extractEmbyTMDBID(it.ProviderIDs) != wantID {
			continue
		}
		if strings.EqualFold(it.Type, "Series") && season > 0 && it.ID != "" {
			seasons, sErr := a.client.QueryItems(queryCtx, emby.ItemQueryOptions{
				ParentID:     it.ID,
				IncludeTypes: []string{"Season"},
				Limit:        100,
				Fields:       "ProviderIds",
			})
			if sErr == nil && len(seasons) > 0 {
				matchedSeason := false
				for _, s := range seasons {
					if !strings.EqualFold(s.LocationType, "Virtual") && s.IndexNumber == season {
						matchedSeason = true
						break
					}
				}
				if !matchedSeason {
					continue
				}
			}
		}
		link := &community.LibraryLink{
			TMDBID:    tmdbID,
			Season:    season,
			MediaType: strings.ToLower(it.Type),
			ItemID:    it.ID,
			Title:     it.Name,
			Exists:    true,
		}
		if a.embyLinkBase != "" && it.ID != "" {
			link.EmbyURL = a.communityItemURL(it.ID, it.Type)
		}
		a.libCacheMu.Lock()
		if a.libCacheByTMDB != nil {
			existing := a.libCacheByTMDB[tmdbID]
			updated := make([]community.LibraryLink, 0, len(existing)+1)
			replaced := false
			for _, entry := range existing {
				if strings.EqualFold(entry.MediaType, link.MediaType) {
					updated = append(updated, *link)
					replaced = true
				} else {
					updated = append(updated, entry)
				}
			}
			if !replaced {
				updated = append(updated, *link)
			}
			a.libCacheByTMDB[tmdbID] = updated
		}
		a.libCacheMu.Unlock()
		return link, nil
	}
	return &community.LibraryLink{TMDBID: tmdbID, Season: season, Exists: false}, nil
}

const embyLibraryLinksCacheTTL = 5 * time.Minute

func (a *EmbyCommunityAdapter) fetchLibraryLinksSnapshot(ctx context.Context) (map[int64][]community.LibraryLink, error) {
	queryCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	const pageSize = 1000
	const maxItems = 25000
	byTMDB := make(map[int64][]community.LibraryLink, 2048)
	seenKey := make(map[string]struct{}, 2048)
	for start := 0; start < maxItems; start += pageSize {
		items, err := a.client.QueryItems(queryCtx, emby.ItemQueryOptions{
			IncludeTypes: []string{"Movie", "Series"},
			Recursive:    true,
			StartIndex:   start,
			Limit:        pageSize,
			Fields:       "ProviderIds,ParentId",
		})
		if err != nil {
			if start == 0 {
				return nil, err
			}
			break
		}
		for _, it := range items {
			if strings.EqualFold(it.LocationType, "Virtual") {
				continue
			}
			tidStr := extractEmbyTMDBID(it.ProviderIDs)
			if tidStr == "" {
				continue
			}
			tid, parseErr := strconv.ParseInt(tidStr, 10, 64)
			if parseErr != nil || tid <= 0 {
				continue
			}
			mt := strings.ToLower(strings.TrimSpace(it.Type))
			dedupKey := mt + ":" + tidStr
			if _, exists := seenKey[dedupKey]; exists {
				continue
			}
			seenKey[dedupKey] = struct{}{}
			link := community.LibraryLink{
				TMDBID:    tid,
				MediaType: mt,
				ItemID:    it.ID,
				Title:     it.Name,
				Exists:    true,
			}
			if a.embyLinkBase != "" && it.ID != "" {
				link.EmbyURL = a.communityItemURL(it.ID, it.Type)
			}
			byTMDB[tid] = append(byTMDB[tid], link)
		}
		if len(items) < pageSize {
			break
		}
	}
	a.libCacheMu.Lock()
	a.libCacheByTMDB = byTMDB
	a.libCacheAt = time.Now()
	a.libCacheMu.Unlock()
	return byTMDB, nil
}

func (a *EmbyCommunityAdapter) triggerLibraryLinksRefresh() {
	a.libCacheMu.Lock()
	if a.libCacheRefreshing {
		a.libCacheMu.Unlock()
		return
	}
	a.libCacheRefreshing = true
	a.libCacheMu.Unlock()
	go func() {
		defer func() {
			a.libCacheMu.Lock()
			a.libCacheRefreshing = false
			a.libCacheMu.Unlock()
		}()
		_, _ = a.fetchLibraryLinksSnapshot(context.Background())
	}()
}

func (a *EmbyCommunityAdapter) ListLibraryLinks(ctx context.Context, tmdbIDs []int64) ([]community.LibraryLink, error) {
	if a == nil || a.client == nil || !a.client.Configured() || len(tmdbIDs) == 0 {
		return []community.LibraryLink{}, nil
	}
	out := make([]community.LibraryLink, 0, len(tmdbIDs))
	seen := make(map[int64]bool, len(tmdbIDs))

	a.libCacheMu.RLock()
	cached := a.libCacheByTMDB
	cachedAt := a.libCacheAt
	needRefresh := cached == nil || time.Since(cachedAt) >= embyLibraryLinksCacheTTL
	if cached != nil {
		for _, tid := range tmdbIDs {
			if tid <= 0 || seen[tid] {
				continue
			}
			seen[tid] = true
			if links, ok := cached[tid]; ok && len(links) > 0 {
				out = append(out, links...)
			}
		}
	}
	a.libCacheMu.RUnlock()

	if needRefresh {
		// Never block admin request list / library-links on a cold FBZ recursive scan;
		// warm asynchronously with a generous timeout and return immediately.
		a.triggerLibraryLinksRefresh()
	}
	return out, nil
}

func extractEmbyTMDBID(providerIDs map[string]string) string {
	for _, k := range []string{"Tmdb", "tmdb", "TMDB"} {
		if v := strings.TrimSpace(providerIDs[k]); v != "" {
			return v
		}
	}
	return ""
}

// ---------------- Stage 3: Plugin Adapters ----------------

// EmbyRestarterAdapter adapts emby.Client to plugins.EmbyRestarter with mandatory DryRun protection.
type EmbyRestarterAdapter struct {
	client emby.Client
	dryRun bool
}

var _ plugins.EmbyRestarter = (*EmbyRestarterAdapter)(nil)

// NewEmbyRestarterAdapter constructs an EmbyRestarterAdapter.
func NewEmbyRestarterAdapter(client emby.Client, dryRun bool) *EmbyRestarterAdapter {
	return &EmbyRestarterAdapter{client: client, dryRun: dryRun}
}

func (a *EmbyRestarterAdapter) Configured() bool {
	return a != nil && a.client != nil && a.client.Configured()
}

func (a *EmbyRestarterAdapter) RestartServer(ctx context.Context, _ string) error {
	if !a.Configured() {
		return emby.ErrNotConfigured
	}
	if a.dryRun {
		return errors.New("plugins: emby server restart blocked in dry-run mode")
	}
	return a.client.RestartServer(ctx)
}

func (a *EmbyRestarterAdapter) GetServerStatus(ctx context.Context, serverID string) (map[string]any, error) {
	if !a.Configured() {
		return map[string]any{"configured": false, "server_id": serverID}, emby.ErrNotConfigured
	}
	info, err := a.client.GetSystemInfo(ctx)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"configured":          true,
		"server_id":           info.ID,
		"server_name":         info.ServerName,
		"version":             info.Version,
		"has_pending_restart": info.HasPendingRestart,
		"is_shutting_down":    info.IsShuttingDown,
	}, nil
}

// QuarkPluginAdapter adapts direct quark.Client to plugins.QuarkClient with DryRun protection.
type QuarkPluginAdapter struct {
	client quark.Client
	dryRun bool
}

var _ plugins.QuarkClient = (*QuarkPluginAdapter)(nil)

// NewQuarkPluginAdapter constructs a QuarkPluginAdapter.
func NewQuarkPluginAdapter(client quark.Client, dryRun bool) *QuarkPluginAdapter {
	return &QuarkPluginAdapter{client: client, dryRun: dryRun}
}

func (a *QuarkPluginAdapter) Configured() bool {
	return a != nil && a.client != nil && a.client.Configured()
}

func (a *QuarkPluginAdapter) ParseShare(ctx context.Context, shareURL, passcode string) (*plugins.QuarkShareInfo, error) {
	if a == nil || a.client == nil {
		return nil, quark.ErrNotConfigured
	}
	pwdID, parsedCode, err := a.client.ParseShareURL(shareURL)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(passcode) == "" {
		passcode = parsedCode
	}
	if !a.client.Configured() {
		return &plugins.QuarkShareInfo{
			ShareCode: pwdID,
			Title:     "quark-" + pwdID,
			Items:     []plugins.QuarkJobItem{},
		}, nil
	}
	res, err := a.client.GetShareFiles(ctx, pwdID, passcode)
	if err != nil {
		return nil, err
	}
	items := make([]plugins.QuarkJobItem, 0, len(res.Files))
	for i, f := range res.Files {
		items = append(items, plugins.QuarkJobItem{
			Index:    i,
			FileID:   f.FID,
			FileName: f.FileName,
			Size:     f.Size,
		})
	}
	return &plugins.QuarkShareInfo{
		ShareCode: pwdID,
		Title:     res.Title,
		Items:     items,
	}, nil
}

func (a *QuarkPluginAdapter) TransferItem(ctx context.Context, shareCode string, item plugins.QuarkJobItem, targetCID string) (*plugins.Cloud115TransferResult, error) {
	if !a.Configured() {
		return nil, quark.ErrNotConfigured
	}
	dryRun := a.dryRun || a.client.DryRun()
	res, err := a.client.SaveShare(ctx, quark.SaveShareRequest{
		PwdID:       shareCode,
		FileIDs:     []string{item.FileID},
		TargetDirID: targetCID,
		DryRun:      &dryRun,
	})
	if err != nil {
		return nil, err
	}
	return &plugins.Cloud115TransferResult{
		Success: true,
		FileID:  res.TaskID,
		Message: res.Message,
	}, nil
}

// Cloud115PluginAdapter adapts cloud115.Client to plugins.Cloud115Client with DryRun protection.
// Note: plugins.Service acquires BatchThrottle single-point before invoking TransferShare/UploadFile,
// so this adapter does not re-acquire BatchThrottle.
type Cloud115PluginAdapter struct {
	client             cloud115.Client
	dryRun             bool
	tgSnapshotThrottle *throttle.BatchThrottle
}

var _ plugins.Cloud115Client = (*Cloud115PluginAdapter)(nil)

// NewCloud115PluginAdapter constructs a Cloud115PluginAdapter.
func NewCloud115PluginAdapter(client cloud115.Client, dryRun bool) *Cloud115PluginAdapter {
	return &Cloud115PluginAdapter{client: client, dryRun: dryRun, tgSnapshotThrottle: throttle.NewBatchThrottle(throttle.Config{
		BatchSize: 8, ItemDelay: 250 * time.Millisecond, BatchCooldown: time.Second,
	})}
}

func (a *Cloud115PluginAdapter) Configured() bool {
	return a != nil && a.client != nil && a.client.Configured()
}

func (a *Cloud115PluginAdapter) CircuitOpen() bool {
	return a != nil && a.client != nil && a.client.ThrottleStats().State == throttle.StateCircuitOpen
}

func (a *Cloud115PluginAdapter) ListFolders(ctx context.Context, parentCID string) ([]plugins.Cloud115Folder, error) {
	if !a.Configured() {
		return nil, cloud115.ErrNotConfigured
	}
	folders, err := a.client.ListFolders(ctx, parentCID)
	if err != nil {
		return nil, err
	}
	out := make([]plugins.Cloud115Folder, 0, len(folders))
	for _, f := range folders {
		out = append(out, plugins.Cloud115Folder{
			CID:       f.CID,
			ParentCID: f.ParentCID,
			Name:      f.Name,
		})
	}
	return out, nil
}

func (a *Cloud115PluginAdapter) ListFiles(ctx context.Context, cid string, limit int) ([]cloud115.FileEntry, error) {
	if !a.Configured() {
		return nil, cloud115.ErrNotConfigured
	}
	return a.client.ListFiles(ctx, cid, limit)
}

func (a *Cloud115PluginAdapter) IsDirStrictlyEmpty(ctx context.Context, cid string) (bool, error) {
	if !a.Configured() {
		return false, cloud115.ErrNotConfigured
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	checker, ok := a.client.(interface {
		IsDirStrictlyEmpty(ctx context.Context, cid string) (bool, error)
	})
	if !ok {
		return false, cloud115.ErrNotConfigured
	}
	return checker.IsDirStrictlyEmpty(ctx, cid)
}

func (a *Cloud115PluginAdapter) CreateFolder(ctx context.Context, name, parentCID string) (string, error) {
	if !a.Configured() {
		return "", cloud115.ErrNotConfigured
	}
	if a.dryRun || a.client.DryRun() {
		return "", cloud115.ErrDryRun
	}
	return a.client.CreateFolder(ctx, name, parentCID)
}

func (a *Cloud115PluginAdapter) DeleteFiles(ctx context.Context, parentCID string, fileIDs []string) error {
	if !a.Configured() {
		return cloud115.ErrNotConfigured
	}
	if a.dryRun || a.client.DryRun() {
		return cloud115.ErrDryRun
	}
	if deleter, ok := a.client.(interface {
		DeleteFiles(ctx context.Context, parentCID string, fileIDs []string) error
	}); ok {
		return deleter.DeleteFiles(ctx, parentCID, fileIDs)
	}
	_, err := a.client.SafeDelete(ctx, cloud115.DeleteRequest{
		FileIDs:   fileIDs,
		ParentCID: parentCID,
	})
	return err
}

func (a *Cloud115PluginAdapter) SearchFolder(ctx context.Context, name, parentCID string) (string, error) {
	if !a.Configured() {
		return "", cloud115.ErrNotConfigured
	}
	entries, err := a.client.SearchFiles(ctx, name, parentCID)
	if err != nil {
		return "", err
	}
	for _, e := range entries {
		if !e.IsDir {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(e.Name), strings.TrimSpace(name)) &&
			(parentCID == "" || strings.TrimSpace(e.ParentCID) == "" || strings.TrimSpace(e.ParentCID) == strings.TrimSpace(parentCID)) &&
			strings.TrimSpace(e.FileID) != "" {
			return strings.TrimSpace(e.FileID), nil
		}
	}
	return "", nil
}

func (a *Cloud115PluginAdapter) TransferShare(ctx context.Context, shareURL, passcode, targetCID string) (*plugins.Cloud115TransferResult, error) {
	return a.TransferShareFiles(ctx, shareURL, passcode, targetCID, nil)
}

func (a *Cloud115PluginAdapter) GetShareSnap(ctx context.Context, req cloud115.ShareSnapRequest) (*cloud115.ShareSnapResult, error) {
	if !a.Configured() {
		return nil, cloud115.ErrNotConfigured
	}
	if a.dryRun || a.client.DryRun() {
		return nil, cloud115.ErrDryRun
	}
	return a.client.GetShareSnap(ctx, req)
}

func (a *Cloud115PluginAdapter) TransferShareFiles(ctx context.Context, shareURL, passcode, targetCID string, fileIDs []string) (*plugins.Cloud115TransferResult, error) {
	if !a.Configured() {
		return nil, cloud115.ErrNotConfigured
	}
	if a.dryRun || a.client.DryRun() {
		return &plugins.Cloud115TransferResult{
			Success:  true,
			SavePath: targetCID,
			Message:  "dry-run: 115 share transfer skipped (" + logx.RedactInlineSecrets(shareURL) + ")",
		}, nil
	}
	// Live transfer: POST /share/receive through the cloud115 gateway (share code +
	// receive code parsed from the share URL, saved into targetCID, optionally filtered to fileIDs).
	received, err := a.client.TransferShare(ctx, cloud115.TransferShareRequest{
		ShareURL:    shareURL,
		ReceiveCode: passcode,
		TargetCID:   targetCID,
		FileIDs:     fileIDs,
	})
	if err != nil {
		return nil, err
	}
	if received == nil {
		return nil, errors.New("cloud115: empty transfer response")
	}
	return &plugins.Cloud115TransferResult{
		Success:  received.OK,
		SavePath: received.TargetCID,
		Message:  received.Message,
	}, nil
}

func (a *Cloud115PluginAdapter) UploadFile(_ context.Context, targetCID, fileName string, _ int64) (*plugins.Cloud115TransferResult, error) {
	if !a.Configured() {
		return nil, cloud115.ErrNotConfigured
	}
	if a.dryRun || a.client.DryRun() {
		return &plugins.Cloud115TransferResult{
			Success:  true,
			SavePath: targetCID,
			Message:  "dry-run: 115 upload skipped for " + fileName,
		}, nil
	}
	return nil, library.ErrLocalUploadNotSupported
}

// CMSPluginAdapter adapts cms.Client to plugins.CMSClient with DryRun protection.
type CMSPluginAdapter struct {
	client cms.Client
	dryRun bool
}

var _ plugins.CMSClient = (*CMSPluginAdapter)(nil)

// NewCMSPluginAdapter constructs a CMSPluginAdapter.
func NewCMSPluginAdapter(client cms.Client, dryRun bool) *CMSPluginAdapter {
	return &CMSPluginAdapter{client: client, dryRun: dryRun}
}

func (a *CMSPluginAdapter) Configured() bool {
	return a != nil && a.client != nil && a.client.Configured()
}

func (a *CMSPluginAdapter) RebuildSTRM(ctx context.Context, req plugins.STRMRebuildRequest) (*plugins.STRMRebuildResult, error) {
	if !a.Configured() {
		return nil, cms.ErrNotConfigured
	}
	if a.dryRun {
		return &plugins.STRMRebuildResult{
			Success: true,
			Message: "dry-run: cms rebuild strm skipped",
		}, nil
	}
	res, err := a.client.TriggerSync(ctx, strings.TrimSpace(req.TargetPath))
	if err != nil {
		return nil, err
	}
	if res == nil {
		return &plugins.STRMRebuildResult{Success: true}, nil
	}
	return &plugins.STRMRebuildResult{
		Success: res.OK,
		TaskID:  res.TaskID,
		Message: res.Message,
	}, nil
}

// EmbyUserDirAdapter adapts emby.Client to plugins.UserDirectory with DryRun protection on writes.
type EmbyUserDirAdapter struct {
	client emby.Client
	dryRun bool
}

var _ plugins.UserDirectory = (*EmbyUserDirAdapter)(nil)

// NewEmbyUserDirAdapter constructs an EmbyUserDirAdapter.
func NewEmbyUserDirAdapter(client emby.Client, dryRun bool) *EmbyUserDirAdapter {
	return &EmbyUserDirAdapter{client: client, dryRun: dryRun}
}

func (a *EmbyUserDirAdapter) ListUsers(ctx context.Context) ([]plugins.ManagedUser, error) {
	if a == nil || a.client == nil || !a.client.Configured() {
		return []plugins.ManagedUser{}, nil
	}
	users, err := a.client.GetUsers(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]plugins.ManagedUser, 0, len(users))
	for _, u := range users {
		out = append(out, plugins.ManagedUser{
			UserID:   u.ID,
			Username: u.Name,
			Enabled:  !u.Policy.IsDisabled,
			IsAdmin:  u.Policy.IsAdministrator,
			MaxConns: u.Policy.SimultaneousStreamLimit,
			Policy: map[string]any{
				"IsAdministrator":          u.Policy.IsAdministrator,
				"IsDisabled":               u.Policy.IsDisabled,
				"IsHidden":                 u.Policy.IsHidden,
				"EnableAllFolders":         u.Policy.EnableAllFolders,
				"EnabledFolders":           u.Policy.EnabledFolders,
				"EnableContentDownloading": u.Policy.EnableContentDownloading,
				"SimultaneousStreamLimit":  u.Policy.SimultaneousStreamLimit,
			},
		})
	}
	return out, nil
}

func (a *EmbyUserDirAdapter) RestoreUsers(_ context.Context, _ []plugins.ManagedUser, _ string) (int, error) {
	if a == nil || a.dryRun {
		return 0, errors.New("plugins: user directory restore blocked in dry-run mode")
	}
	return 0, errors.New("plugins: live Emby user restore is not enabled in shadow mode")
}

// PlaybackReportAdapter adapts *playback.PlaybackReader to plugins.ReportProvider.
type PlaybackReportAdapter struct {
	reader *playback.PlaybackReader
}

var _ plugins.ReportProvider = (*PlaybackReportAdapter)(nil)

// NewPlaybackReportAdapter constructs a PlaybackReportAdapter.
func NewPlaybackReportAdapter(reader *playback.PlaybackReader) *PlaybackReportAdapter {
	return &PlaybackReportAdapter{reader: reader}
}

func (a *PlaybackReportAdapter) BuildReport(ctx context.Context, reportType string, now time.Time) (*plugins.ViewReportPayload, error) {
	rt := strings.ToLower(strings.TrimSpace(reportType))
	days := 7
	periodLabel := "近 7 天观影周报"
	switch rt {
	case "daily":
		days = 1
		periodLabel = "近 24 小时观影日报"
	case "monthly":
		days = 30
		periodLabel = "近 30 天观影月报"
	case "yearly":
		days = 365
		periodLabel = "近 365 天观影年报"
	default:
		rt = "weekly"
	}
	payload := &plugins.ViewReportPayload{
		ReportType:  rt,
		PeriodLabel: periodLabel,
		TopItems:    []map[string]any{},
		GeneratedAt: now.UTC().Format(plugins.SQLiteTimeLayout),
	}
	if a == nil || a.reader == nil {
		payload.SummaryText = fmt.Sprintf("%s：播放 0 次，活跃用户 0 人", periodLabel)
		return payload, nil
	}
	sum, err := a.reader.GetSummary(ctx, days)
	if err == nil {
		payload.TotalPlays = int(sum.TotalPlays)
		payload.TotalMinutes = int(sum.TotalDurationSeconds / 60)
		payload.ActiveUsers = int(sum.UniqueUsers)
	}
	if top, err := a.reader.GetTopItems(ctx, days, 5); err == nil {
		for _, it := range top {
			payload.TopItems = append(payload.TopItems, map[string]any{
				"item_id":          it.ItemID,
				"item_name":        it.ItemName,
				"item_type":        it.ItemType,
				"play_count":       it.PlayCount,
				"duration_minutes": it.TotalDurationSeconds / 60,
			})
		}
	}
	payload.SummaryText = fmt.Sprintf("%s：累计播放 %d 次，总时长 %d 分钟，活跃用户 %d 人",
		periodLabel, payload.TotalPlays, payload.TotalMinutes, payload.ActiveUsers)
	return payload, nil
}

// ---------------- Stage 3: SysOps Adapters ----------------

// EmbySysOpsAdapter adapts emby.Client to sysops.EmbyProvider with DryRun enforcement on mutations.
type EmbySysOpsAdapter struct {
	client emby.Client
	dryRun bool
}

var _ sysops.EmbyProvider = (*EmbySysOpsAdapter)(nil)
var _ sysops.EmbyLibraryCatalogProvider = (*EmbySysOpsAdapter)(nil)

var adultJAVTokenRe = regexp.MustCompile(`(?i)(?:^|[^a-z])jav(?:$|[^a-z])`)

func isAdultLibraryNameHeuristic(name string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	if lower == "" {
		return false
	}
	for _, kw := range []string{"adult", "nsfw", "18+", "r18", "hentai", "porn", "里番", "成人", "涩", "麻豆", "小姐姐", "cospuri"} {
		if strings.Contains(lower, kw) {
			return true
		}
	}
	return adultJAVTokenRe.MatchString(lower)
}

// ListLibraries returns configured media libraries with adult classification,
// preferring FBZ's /api/admin/libraries (authoritative isAdult) and falling
// back to standard Emby /Library/VirtualFolders.
func (a *EmbySysOpsAdapter) ListLibraries(ctx context.Context) ([]sysops.EmbyLibraryInfo, error) {
	if !a.Configured() {
		return nil, nil
	}
	if adminClient, ok := a.client.(interface {
		GetAdminLibraries(ctx context.Context) ([]emby.AdminLibrary, error)
	}); ok {
		if libs, err := adminClient.GetAdminLibraries(ctx); err == nil && len(libs) > 0 {
			out := make([]sysops.EmbyLibraryInfo, 0, len(libs))
			for _, l := range libs {
				id := strings.TrimSpace(l.ID)
				name := strings.TrimSpace(l.Name)
				if id == "" && name == "" {
					continue
				}
				if id == "" {
					id = name
				}
				if name == "" {
					name = id
				}
				out = append(out, sysops.EmbyLibraryInfo{
					ID:             id,
					Name:           name,
					CollectionType: strings.ToLower(strings.TrimSpace(l.CollectionType)),
					IsAdult:        l.IsAdult,
				})
			}
			return out, nil
		}
	}
	folders, err := a.client.GetVirtualFolders(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]sysops.EmbyLibraryInfo, 0, len(folders))
	for _, f := range folders {
		id := strings.TrimSpace(f.ItemID)
		name := strings.TrimSpace(f.Name)
		if id == "" && name == "" {
			continue
		}
		if id == "" {
			id = name
		}
		if name == "" {
			name = id
		}
		out = append(out, sysops.EmbyLibraryInfo{
			ID:             id,
			Name:           name,
			CollectionType: strings.ToLower(strings.TrimSpace(f.CollectionType)),
			IsAdult:        f.IsAdult || isAdultLibraryNameHeuristic(name),
		})
	}
	return out, nil
}

// NewEmbySysOpsAdapter constructs an EmbySysOpsAdapter.
func NewEmbySysOpsAdapter(client emby.Client, dryRun bool) *EmbySysOpsAdapter {
	return &EmbySysOpsAdapter{client: client, dryRun: dryRun}
}

func (a *EmbySysOpsAdapter) Configured() bool {
	return a != nil && a.client != nil && a.client.Configured()
}

func (a *EmbySysOpsAdapter) GetActiveSessions(ctx context.Context) ([]sysops.EmbySession, error) {
	if !a.Configured() {
		return []sysops.EmbySession{}, nil
	}
	sessions, err := a.client.GetActiveSessions(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]sysops.EmbySession, 0, len(sessions))
	for _, s := range sessions {
		es := sysops.EmbySession{
			SessionID:      s.ID,
			UserID:         s.UserID,
			UserName:       s.UserName,
			Client:         s.Client,
			DeviceID:       s.DeviceID,
			DeviceName:     s.DeviceName,
			RemoteEndPoint: s.RemoteEndPoint,
		}
		if s.NowPlayingItem != nil {
			es.IsPlaying = true
			es.ItemID = s.NowPlayingItem.ID
			es.ItemName = s.NowPlayingItem.Name
		}
		if s.PlayState != nil {
			es.IsPaused = s.PlayState.IsPaused
		}
		out = append(out, es)
	}
	return out, nil
}

func (a *EmbySysOpsAdapter) ListUsers(ctx context.Context) ([]sysops.EmbyUser, error) {
	if !a.Configured() {
		return []sysops.EmbyUser{}, nil
	}
	users, err := a.client.GetUsers(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]sysops.EmbyUser, 0, len(users))
	for _, u := range users {
		out = append(out, mapEmbyUserToSysOps(u))
	}
	return out, nil
}

func (a *EmbySysOpsAdapter) GetUserByID(ctx context.Context, userID string) (*sysops.EmbyUser, error) {
	if !a.Configured() {
		return nil, nil
	}
	u, err := a.client.GetUserByID(ctx, userID)
	if err != nil || u == nil {
		return nil, err
	}
	mapped := mapEmbyUserToSysOps(*u)
	return &mapped, nil
}

func (a *EmbySysOpsAdapter) SetUserDisabled(ctx context.Context, userID string, disabled bool) error {
	if !a.Configured() {
		return emby.ErrNotConfigured
	}
	if a.dryRun {
		return errors.New("sysops: emby user disable blocked in dry-run mode")
	}
	u, err := a.client.GetUserByID(ctx, userID)
	if err != nil {
		return err
	}
	pol := u.Policy
	pol.IsDisabled = disabled
	return a.client.UpdateUserPolicy(ctx, userID, pol)
}

func (a *EmbySysOpsAdapter) UpdateUserPolicy(ctx context.Context, userID string, policy sysops.EmbyUserPolicy) error {
	if !a.Configured() {
		return emby.ErrNotConfigured
	}
	if a.dryRun {
		return errors.New("sysops: emby user policy update blocked in dry-run mode")
	}
	return a.client.UpdateUserPolicy(ctx, userID, emby.UserPolicy{
		IsAdministrator:          policy.IsAdministrator,
		IsHidden:                 policy.IsHidden,
		IsDisabled:               policy.IsDisabled,
		EnableAllFolders:         policy.EnableAllFolders,
		EnabledFolders:           policy.EnabledFolders,
		EnableContentDownloading: policy.EnableContentDownloading,
		SimultaneousStreamLimit:  policy.SimultaneousStreamLimit,
	})
}

func (a *EmbySysOpsAdapter) toSysOpsMediaItems(items []emby.MediaItem) []sysops.EmbyMediaItem {
	out := make([]sysops.EmbyMediaItem, 0, len(items))
	for _, it := range items {
		mi := sysops.EmbyMediaItem{
			ID:       it.ID,
			Name:     it.Name,
			Type:     it.Type,
			Path:     it.Path,
			Overview: it.Overview,
			Year:     it.ProductionYear,
			SeriesID: it.SeriesID,
		}
		if !strings.EqualFold(it.Type, "Episode") {
			if tidStr := extractEmbyTMDBID(it.ProviderIDs); tidStr != "" {
				if tid, err := strconv.ParseInt(tidStr, 10, 64); err == nil && tid > 0 {
					mi.TMDBID = tid
				}
			}
		}
		if tag, ok := it.ImageTags["Primary"]; ok {
			mi.ImageTag = tag
		}
		if len(it.MediaSources) > 0 {
			ms := it.MediaSources[0]
			mi.SizeBytes = ms.Size
			mi.Bitrate = ms.Bitrate
			for _, st := range ms.MediaStreams {
				mi.Streams = append(mi.Streams, sysops.EmbyMediaStream{
					Type:         st.Type,
					Codec:        st.Codec,
					Language:     st.Language,
					DisplayTitle: st.DisplayTitle,
					Width:        st.Width,
					Height:       st.Height,
					BitRate:      st.BitRate,
					VideoRange:   st.VideoRange,
				})
			}
		}
		out = append(out, mi)
	}
	return out
}

func (a *EmbySysOpsAdapter) ListMediaItems(ctx context.Context, limit int) ([]sysops.EmbyMediaItem, error) {
	if !a.Configured() {
		return []sysops.EmbyMediaItem{}, nil
	}
	if limit <= 0 || limit > 500 {
		limit = 200
	}
	items, err := a.client.QueryItems(ctx, emby.ItemQueryOptions{
		IncludeTypes: []string{"Movie", "Episode"},
		Recursive:    true,
		Limit:        limit,
		Fields:       "Path,MediaSources,MediaStreams,Overview,ProductionYear,ImageTags,SeriesId",
	})
	if err != nil {
		return nil, err
	}
	return a.toSysOpsMediaItems(items), nil
}

// SearchMediaItems runs a server-side Emby search (SearchTerm) across series,
// movies and episodes. The local library search must not page through the whole
// library client-side; 200-item windows never match titles deep in the catalog.
func (a *EmbySysOpsAdapter) SearchMediaItems(ctx context.Context, query string, limit int) ([]sysops.EmbyMediaItem, error) {
	if !a.Configured() {
		return []sysops.EmbyMediaItem{}, nil
	}
	q := strings.TrimSpace(query)
	if q == "" {
		return a.ListMediaItems(ctx, limit)
	}
	if limit <= 0 || limit > 500 {
		limit = 200
	}
	fields := "Path,MediaSources,MediaStreams,Overview,ProductionYear,ImageTags,SeriesId,ProviderIds"
	// Parents (series/movies) are queried first: FBZ/Emby pour episode matches
	// into the same window and drown out the show itself.
	parents, err := a.client.QueryItems(ctx, emby.ItemQueryOptions{
		SearchTerm:   q,
		IncludeTypes: []string{"Series", "Movie"},
		Recursive:    true,
		Limit:        limit,
		Fields:       fields,
	})
	if err != nil {
		return nil, err
	}
	out := a.toSysOpsMediaItems(parents)
	if len(out) < limit {
		if eps, epsErr := a.client.QueryItems(ctx, emby.ItemQueryOptions{
			SearchTerm:   q,
			IncludeTypes: []string{"Episode"},
			Recursive:    true,
			Limit:        limit,
			Fields:       fields,
		}); epsErr == nil {
			out = append(out, a.toSysOpsMediaItems(eps)...)
		}
	}
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func mapEmbyUserToSysOps(u emby.User) sysops.EmbyUser {
	return sysops.EmbyUser{
		ID:               u.ID,
		Name:             u.Name,
		LastLoginDate:    u.LastLoginDate,
		LastActivityDate: u.LastActivityDate,
		Policy: sysops.EmbyUserPolicy{
			IsAdministrator:          u.Policy.IsAdministrator,
			IsHidden:                 u.Policy.IsHidden,
			IsDisabled:               u.Policy.IsDisabled,
			EnableAllFolders:         u.Policy.EnableAllFolders,
			EnabledFolders:           u.Policy.EnabledFolders,
			EnableContentDownloading: u.Policy.EnableContentDownloading,
			SimultaneousStreamLimit:  u.Policy.SimultaneousStreamLimit,
		},
	}
}

// PlaybackSysOpsAdapter adapts *playback.PlaybackReader to sysops.PlaybackProvider.
type PlaybackSysOpsAdapter struct {
	reader *playback.PlaybackReader
}

var _ sysops.PlaybackProvider = (*PlaybackSysOpsAdapter)(nil)

// NewPlaybackSysOpsAdapter constructs a PlaybackSysOpsAdapter.
func NewPlaybackSysOpsAdapter(reader *playback.PlaybackReader) *PlaybackSysOpsAdapter {
	return &PlaybackSysOpsAdapter{reader: reader}
}

func (a *PlaybackSysOpsAdapter) Summary(ctx context.Context, days int) (sysops.PlaybackSummary, error) {
	if a == nil || a.reader == nil {
		return sysops.PlaybackSummary{}, nil
	}
	sum, err := a.reader.GetSummary(ctx, days)
	if err != nil {
		return sysops.PlaybackSummary{}, err
	}
	return sysops.PlaybackSummary{
		TotalPlays:           sum.TotalPlays,
		TotalDurationSeconds: sum.TotalDurationSeconds,
		UniqueUsers:          sum.UniqueUsers,
	}, nil
}

// DBManagerSysOpsAdapter adapts *db.Manager to sysops.DBManagerProvider.
type DBManagerSysOpsAdapter struct {
	mgr *db.Manager
}

var _ sysops.DBManagerProvider = (*DBManagerSysOpsAdapter)(nil)

// NewDBManagerSysOpsAdapter constructs a DBManagerSysOpsAdapter.
func NewDBManagerSysOpsAdapter(mgr *db.Manager) *DBManagerSysOpsAdapter {
	return &DBManagerSysOpsAdapter{mgr: mgr}
}

func (a *DBManagerSysOpsAdapter) MediaHubDB() sysops.DBHandle {
	if a == nil || a.mgr == nil || a.mgr.MediaHub == nil {
		return sysops.DBHandle{Name: "mediahub"}
	}
	return sysops.DBHandle{
		Name:   a.mgr.MediaHub.Name,
		Path:   a.mgr.MediaHub.Path,
		Reader: a.mgr.MediaHub.Reader,
		Writer: a.mgr.MediaHub.Writer,
	}
}

func (a *DBManagerSysOpsAdapter) TelemetryDB() sysops.DBHandle {
	if a == nil || a.mgr == nil || a.mgr.Telemetry == nil {
		return sysops.DBHandle{Name: "telemetry"}
	}
	return sysops.DBHandle{
		Name:   a.mgr.Telemetry.Name,
		Path:   a.mgr.Telemetry.Path,
		Reader: a.mgr.Telemetry.Reader,
		Writer: a.mgr.Telemetry.Writer,
	}
}

// ---------------- PT Custom RSS & Quality Wash Adapters ----------------

// PTMediaRecognizerAdapter bridges tmdb.Client to ptsub.MediaRecognizer,
// enriching TV matches with season metadata for year-season normalization (S2025 -> S01).
type PTMediaRecognizerAdapter struct {
	client tmdb.Client
}

var _ ptsub.MediaRecognizer = (*PTMediaRecognizerAdapter)(nil)
var _ ptsub.MediaIDRecognizer = (*PTMediaRecognizerAdapter)(nil)

// NewPTMediaRecognizerAdapter constructs a TMDB recognition adapter for ptsub custom RSS tasks.
func NewPTMediaRecognizerAdapter(client tmdb.Client) *PTMediaRecognizerAdapter {
	return &PTMediaRecognizerAdapter{client: client}
}

func (a *PTMediaRecognizerAdapter) RecognizeMediaByID(ctx context.Context, mediaType string, tmdbID int64) (*ptsub.RecognizedMedia, error) {
	if a == nil || a.client == nil || !a.client.Configured() || tmdbID <= 0 {
		return nil, nil
	}
	mt := strings.ToLower(strings.TrimSpace(mediaType))
	detailCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	switch mt {
	case "tv", "series":
		tvDetail, err := a.client.GetTV(detailCtx, int(tmdbID))
		if err != nil || tvDetail == nil {
			return nil, err
		}
		y := 0
		if d := strings.TrimSpace(tvDetail.FirstAirDate); len(d) >= 4 {
			y, _ = strconv.Atoi(d[:4])
		}
		rec := &ptsub.RecognizedMedia{
			TMDBID:          tmdbID,
			MediaType:       "tv",
			Title:           strings.TrimSpace(tvDetail.Name),
			OriginalTitle:   strings.TrimSpace(tvDetail.OriginalName),
			Year:            y,
			PosterPath:      strings.TrimSpace(tvDetail.PosterPath),
			Overview:        strings.TrimSpace(tvDetail.Overview),
			NumberOfSeasons: tvDetail.NumberOfSeasons,
		}
		if rec.Title == "" {
			rec.Title = rec.OriginalTitle
		}
		for _, sn := range tvDetail.Seasons {
			rec.Seasons = append(rec.Seasons, ptsub.RecognizedSeason{
				SeasonNumber: sn.SeasonNumber,
				Name:         sn.Name,
				AirDate:      sn.AirDate,
				EpisodeCount: sn.EpisodeCount,
			})
		}
		return rec, nil
	case "movie":
		mvDetail, err := a.client.GetMovie(detailCtx, int(tmdbID))
		if err != nil || mvDetail == nil {
			return nil, err
		}
		y := 0
		if d := strings.TrimSpace(mvDetail.ReleaseDate); len(d) >= 4 {
			y, _ = strconv.Atoi(d[:4])
		}
		title := strings.TrimSpace(mvDetail.Title)
		if title == "" {
			title = strings.TrimSpace(mvDetail.OriginalTitle)
		}
		return &ptsub.RecognizedMedia{
			TMDBID:        tmdbID,
			MediaType:     "movie",
			Title:         title,
			OriginalTitle: strings.TrimSpace(mvDetail.OriginalTitle),
			Year:          y,
			PosterPath:    strings.TrimSpace(mvDetail.PosterPath),
			Overview:      strings.TrimSpace(mvDetail.Overview),
		}, nil
	default:
		return nil, nil
	}
}

func (a *PTMediaRecognizerAdapter) RecognizeMedia(ctx context.Context, title, mediaType string, year int) (*ptsub.RecognizedMedia, error) {
	if a == nil || a.client == nil || !a.client.Configured() {
		return nil, nil
	}
	q := strings.TrimSpace(title)
	if q == "" {
		return nil, nil
	}
	mt := strings.ToLower(strings.TrimSpace(mediaType))
	searchOnce := func(useYear bool) (*tmdb.SearchResponse, error) {
		var opts []tmdb.SearchOption
		if useYear && year > 0 {
			opts = append(opts, tmdb.WithYear(year))
		}
		switch mt {
		case "movie":
			return a.client.SearchMovie(ctx, q, 1, opts...)
		case "tv":
			return a.client.SearchTV(ctx, q, 1, opts...)
		default:
			return a.client.SearchMulti(ctx, q, 1, opts...)
		}
	}
	res, err := searchOnce(true)
	if (err != nil || res == nil || len(res.Results) == 0) && year > 0 {
		res, err = searchOnce(false)
	}
	if err != nil || res == nil || len(res.Results) == 0 {
		return nil, err
	}
	for _, item := range res.Results {
		if item.ID <= 0 {
			continue
		}
		itemMT := strings.ToLower(strings.TrimSpace(item.MediaType))
		if itemMT == "person" {
			continue
		}
		if itemMT == "" {
			if mt == "tv" {
				itemMT = "tv"
			} else {
				itemMT = "movie"
			}
		}
		y := 0
		dateStr := strings.TrimSpace(item.ReleaseDate)
		if dateStr == "" {
			dateStr = strings.TrimSpace(item.FirstAirDate)
		}
		if len(dateStr) >= 4 {
			y, _ = strconv.Atoi(dateStr[:4])
		}
		orig := strings.TrimSpace(item.OriginalTitle)
		if orig == "" {
			orig = strings.TrimSpace(item.OriginalName)
		}
		rec := &ptsub.RecognizedMedia{
			TMDBID:        int64(item.ID),
			MediaType:     itemMT,
			Title:         item.DisplayTitle(),
			OriginalTitle: orig,
			Year:          y,
			PosterPath:    strings.TrimSpace(item.PosterPath),
			Overview:      strings.TrimSpace(item.Overview),
		}
		if itemMT == "tv" {
			detailCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			tvDetail, dErr := a.client.GetTV(detailCtx, item.ID)
			cancel()
			if dErr == nil && tvDetail != nil {
				rec.NumberOfSeasons = tvDetail.NumberOfSeasons
				for _, sn := range tvDetail.Seasons {
					rec.Seasons = append(rec.Seasons, ptsub.RecognizedSeason{
						SeasonNumber: sn.SeasonNumber,
						Name:         sn.Name,
						AirDate:      sn.AirDate,
						EpisodeCount: sn.EpisodeCount,
					})
				}
			}
		}
		return rec, nil
	}
	return nil, nil
}

// PTLibraryBaselineAdapter bridges emby.Client (FBZ/Emby) to ptsub.LibraryBaselineInspector,
// returning media file paths/quality labels and TV season/episode coverage.
type PTLibraryBaselineAdapter struct {
	client emby.Client
}

var _ ptsub.LibraryBaselineInspector = (*PTLibraryBaselineAdapter)(nil)

// NewPTLibraryBaselineAdapter constructs an FBZ/Emby baseline & season-episode inspector for ptsub.
func NewPTLibraryBaselineAdapter(client emby.Client) *PTLibraryBaselineAdapter {
	return &PTLibraryBaselineAdapter{client: client}
}

func (a *PTLibraryBaselineAdapter) InspectLibraryMedia(ctx context.Context, mediaType string, tmdbID int64) (*ptsub.LibraryInventory, error) {
	if a == nil || a.client == nil || !a.client.Configured() || tmdbID <= 0 {
		return nil, nil
	}
	wantID := strconv.FormatInt(tmdbID, 10)
	mt := strings.ToLower(strings.TrimSpace(mediaType))
	queryCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	inv := &ptsub.LibraryInventory{
		SeasonEpisodes: make(map[int][]int),
	}

	if mt == "tv" || mt == "series" {
		seriesItems, err := a.client.QueryItems(queryCtx, emby.ItemQueryOptions{
			IncludeTypes:        []string{"Series"},
			Recursive:           true,
			AnyProviderIdEquals: "tmdb." + wantID,
			Limit:               20,
			Fields:              "ProviderIds,ParentId",
		})
		if err != nil {
			return nil, err
		}
		seasonSet := make(map[int]map[int]struct{})
		const (
			episodePageSize = 500
			maxEpisodePages = 10
		)
		for _, ser := range seriesItems {
			if strings.EqualFold(ser.LocationType, "Virtual") || extractEmbyTMDBID(ser.ProviderIDs) != wantID {
				continue
			}
			inv.Exists = true
			if inv.Title == "" {
				inv.Title = ser.Name
			}
			for page := 0; page < maxEpisodePages; page++ {
				eps, epErr := a.client.QueryItems(queryCtx, emby.ItemQueryOptions{
					ParentID:     ser.ID,
					IncludeTypes: []string{"Episode"},
					Recursive:    true,
					StartIndex:   page * episodePageSize,
					Limit:        episodePageSize,
					Fields:       "Path,MediaSources,MediaStreams",
				})
				if epErr != nil {
					break
				}
				for _, ep := range eps {
					if strings.EqualFold(ep.LocationType, "Virtual") {
						continue
					}
					sn := ep.ParentIndexNumber
					en := ep.IndexNumber
					if sn > 0 && en > 0 {
						if seasonSet[sn] == nil {
							seasonSet[sn] = make(map[int]struct{})
						}
						seasonSet[sn][en] = struct{}{}
					}
					inv.Files = append(inv.Files, embyItemToBaselineFiles(ep, sn, en)...)
				}
				if len(eps) < episodePageSize {
					break
				}
			}
		}
		for sn, epMap := range seasonSet {
			list := make([]int, 0, len(epMap))
			for en := range epMap {
				list = append(list, en)
			}
			sort.Ints(list)
			inv.SeasonEpisodes[sn] = list
		}
		return inv, nil
	}

	movieItems, err := a.client.QueryItems(queryCtx, emby.ItemQueryOptions{
		IncludeTypes:        []string{"Movie"},
		Recursive:           true,
		AnyProviderIdEquals: "tmdb." + wantID,
		Limit:               20,
		Fields:              "ProviderIds,Path,MediaSources,MediaStreams",
	})
	if err != nil {
		return nil, err
	}
	for _, mv := range movieItems {
		if strings.EqualFold(mv.LocationType, "Virtual") || extractEmbyTMDBID(mv.ProviderIDs) != wantID {
			continue
		}
		inv.Exists = true
		if inv.Title == "" {
			inv.Title = mv.Name
		}
		inv.Files = append(inv.Files, embyItemToBaselineFiles(mv, 0, 0)...)
	}
	return inv, nil
}

func embyItemToBaselineFiles(item emby.MediaItem, season, episode int) []ptsub.LibraryMediaFile {
	if len(item.MediaSources) > 0 {
		files := make([]ptsub.LibraryMediaFile, 0, len(item.MediaSources))
		for _, src := range item.MediaSources {
			rawPath := strings.TrimSpace(src.Path)
			if rawPath == "" && len(item.MediaSources) == 1 {
				rawPath = strings.TrimSpace(item.Path)
			}
			fallbackName := strings.TrimSpace(src.Name)
			if fallbackName == "" {
				fallbackName = strings.TrimSpace(item.Name)
			}
			streams := src.MediaStreams
			if len(streams) == 0 && len(item.MediaSources) == 1 {
				streams = item.MediaStreams
			}
			files = append(files, buildBaselineFile(rawPath, fallbackName, src.Size, streams, season, episode))
		}
		return files
	}
	return []ptsub.LibraryMediaFile{
		buildBaselineFile(strings.TrimSpace(item.Path), strings.TrimSpace(item.Name), 0, item.MediaStreams, season, episode),
	}
}

func buildBaselineFile(rawPath, fallbackName string, sizeBytes int64, streams []emby.MediaStream, season, episode int) ptsub.LibraryMediaFile {
	rawPath = strings.TrimSpace(rawPath)
	baseName := strings.TrimSpace(filepath.Base(rawPath))
	if rawPath == "" || baseName == "" || baseName == "." || baseName == "/" {
		baseName = strings.TrimSpace(fallbackName)
	}
	isSTRM := strings.HasSuffix(strings.ToLower(rawPath), ".strm") || strings.HasSuffix(strings.ToLower(baseName), ".strm")

	parts := []string{}
	if baseName != "" {
		parts = append(parts, baseName)
	}
	if isSTRM && rawPath != "" {
		if firstLine := readFirstLineBounded(rawPath, 8192); firstLine != "" {
			if extracted := extractSTRMTargetFileName(firstLine); extracted != "" {
				parts = append(parts, extracted)
			}
		}
	}
	// Supplement stream metadata when filename/STRM label lacks resolution, HDR/DoVi, or codec hints.
	baseLabel := strings.Join(parts, " ")
	baseProf := ptsub.AnalyzeQuality(baseLabel, 0)
	baseLower := strings.ToLower(baseLabel)
	hasCodecInBase := strings.Contains(baseLower, "hevc") || strings.Contains(baseLower, "h265") ||
		strings.Contains(baseLower, "h.265") || strings.Contains(baseLower, "x265") ||
		strings.Contains(baseLower, "h264") || strings.Contains(baseLower, "h.264") ||
		strings.Contains(baseLower, "x264") || strings.Contains(baseLower, "avc") ||
		strings.Contains(baseLower, "av1")

	seenExtra := make(map[string]struct{})
	addTag := func(tag string) {
		tag = strings.TrimSpace(tag)
		if tag == "" {
			return
		}
		key := strings.ToLower(tag)
		if _, dup := seenExtra[key]; dup {
			return
		}
		seenExtra[key] = struct{}{}
		parts = append(parts, tag)
	}

	addedRes := baseProf.ResolutionTier > 0
	addedHDR := baseProf.HDRTier > 0
	addedCodec := hasCodecInBase

	for _, st := range streams {
		if !strings.EqualFold(st.Type, "Video") {
			continue
		}
		if !addedRes {
			switch {
			case st.Width >= 3800 || st.Height >= 2100:
				addTag("2160p")
				addedRes = true
			case st.Width >= 1900 || st.Height >= 1000:
				addTag("1080p")
				addedRes = true
			case st.Width >= 1200 || st.Height >= 700:
				addTag("720p")
				addedRes = true
			case st.Height > 0 && st.Height < 700:
				addTag("480p")
				addedRes = true
			}
		}
		if !addedHDR {
			vr := strings.ToLower(strings.TrimSpace(st.VideoRange))
			dtLower := strings.ToLower(strings.TrimSpace(st.DisplayTitle))
			combinedHDR := vr + " " + dtLower
			hasDV := strings.Contains(combinedHDR, "dovi") || strings.Contains(combinedHDR, "dolby vision") || strings.Contains(combinedHDR, "dolbyvision")
			hasHDR10Plus := strings.Contains(combinedHDR, "hdr10+") || strings.Contains(combinedHDR, "hdr10plus")
			hasHLG := strings.Contains(combinedHDR, "hlg")
			hasHDR := strings.Contains(combinedHDR, "hdr") ||
				strings.Contains(combinedHDR, "pq10") ||
				strings.Contains(combinedHDR, "vivid") ||
				strings.Contains(combinedHDR, "smpte2084") ||
				strings.Contains(combinedHDR, "bt2020") ||
				vr == "pq"
			if hasDV {
				addTag("DV")
				if hasHDR10Plus {
					addTag("HDR10+")
				} else if hasHDR {
					addTag("HDR10")
				}
				addedHDR = true
			} else if hasHDR10Plus {
				addTag("HDR10+")
				addedHDR = true
			} else if hasHLG {
				addTag("HLG")
				addedHDR = true
			} else if hasHDR {
				addTag("HDR10")
				addedHDR = true
			}
		}
		if !addedCodec {
			switch strings.ToLower(strings.TrimSpace(st.Codec)) {
			case "hevc", "h265", "h.265", "x265":
				addTag("HEVC")
				addedCodec = true
			case "h264", "avc", "h.264", "x264":
				addTag("H264")
				addedCodec = true
			case "av1":
				addTag("AV1")
				addedCodec = true
			}
		}
		if dt := strings.TrimSpace(st.DisplayTitle); dt != "" && !strings.Contains(baseLower, strings.ToLower(dt)) {
			addTag(dt)
		}
	}

	return ptsub.LibraryMediaFile{
		Path:      rawPath,
		Name:      baseName,
		Label:     strings.Join(parts, " "),
		SizeBytes: sizeBytes,
		IsSTRM:    isSTRM,
		Season:    season,
		Episode:   episode,
	}
}

func readFirstLineBounded(rawPath string, limit int64) string {
	f, err := os.Open(rawPath)
	if err != nil {
		return ""
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return ""
	}
	data, err := io.ReadAll(io.LimitReader(f, limit))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(strings.SplitN(string(data), "\n", 2)[0])
}

func extractSTRMTargetFileName(target string) string {
	u, err := url.Parse(strings.TrimSpace(target))
	if err != nil {
		return ""
	}
	if rawQ, qErr := url.QueryUnescape(strings.TrimSpace(u.RawQuery)); qErr == nil && rawQ != "" {
		if !strings.Contains(rawQ, "=") {
			name := filepath.Base(strings.TrimLeft(rawQ, "/"))
			if isVideoExt(name) {
				return name
			}
		}
		for _, vals := range u.Query() {
			for _, v := range vals {
				name := filepath.Base(strings.TrimLeft(strings.TrimSpace(v), "/"))
				if isVideoExt(name) {
					return name
				}
			}
		}
	}
	if p, pErr := url.PathUnescape(u.Path); pErr == nil && p != "" {
		name := filepath.Base(p)
		if isVideoExt(name) {
			return name
		}
	}
	return ""
}

func isVideoExt(name string) bool {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".mkv", ".mp4", ".m4v", ".avi", ".ts", ".m2ts", ".mov", ".wmv", ".webm", ".flv":
		return true
	default:
		return false
	}
}

// PTCustomRSSNotifierAdapter bridges notify.Service to ptsub.CustomRSSNotifier.
type PTCustomRSSNotifierAdapter struct {
	notifySvc *notify.Service
}

var _ ptsub.CustomRSSNotifier = (*PTCustomRSSNotifierAdapter)(nil)

// NewPTCustomRSSNotifierAdapter constructs a notification adapter for ptsub custom RSS tasks.
func NewPTCustomRSSNotifierAdapter(notifySvc *notify.Service) *PTCustomRSSNotifierAdapter {
	return &PTCustomRSSNotifierAdapter{notifySvc: notifySvc}
}

func (a *PTCustomRSSNotifierAdapter) SendCustomRSSNotice(ctx context.Context, title, body string, _ bool) error {
	if a == nil || a.notifySvc == nil || !a.notifySvc.HasActiveChannel() {
		return nil
	}
	text := strings.TrimSpace(body)
	if t := strings.TrimSpace(title); t != "" {
		if text != "" {
			text = t + "\n" + text
		} else {
			text = t
		}
	}
	if text == "" {
		return nil
	}
	return a.notifySvc.SendTransferNotice(ctx, text)
}
