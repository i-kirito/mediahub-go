package analytics

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"net/http"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
)

const (
	defaultCacheTTL    = 30 * time.Second
	defaultRecentLimit = 12
	// recentCacheTTL keeps the recently-added list for a few minutes; it is the most
	// expensive Emby call on the dashboard and rarely changes within a minute.
	recentCacheTTL         = 3 * time.Minute
	defaultRankingLimit    = 10
	defaultHistoryLimit    = 20
	maxRankingLimit        = 100
	maxHistoryLimit        = 200
	maxTrendDays           = 365
	maxLayoutPayloadBytes  = 64 * 1024
	maxDashboardColumns    = 12
	defaultDashboardUserID = "default"
	initSoftTTL            = 60 * time.Second
	initHardTTL            = 300 * time.Second
	initDegradedTTL        = 5 * time.Second
	degradedOverviewTTL    = 5 * time.Second
	librariesCacheTTL      = 10 * time.Minute
	librariesEmptyTTL      = 5 * time.Second
)

// Option configures an analytics Service instance.
type Option func(*Service)

// WithEmbyProvider injects an Emby data provider.
func WithEmbyProvider(p EmbyProvider) Option {
	return func(s *Service) { s.emby = p }
}

// WithPlaybackReader injects a read-only playback history reader.
func WithPlaybackReader(r PlaybackReader) Option {
	return func(s *Service) { s.playback = r }
}

// WithLayoutStore injects a custom dashboard layout persistence store.
func WithLayoutStore(store LayoutStore) Option {
	return func(s *Service) { s.layouts = store }
}

// WithDB wires reader and writer handles for mediahub.db (used for layout persistence, compat tables & DB health).
func WithDB(reader, writer *sql.DB) Option {
	return func(s *Service) {
		if reader == nil && writer != nil {
			reader = writer
		}
		s.dbReader = reader
		s.dbWriter = writer
		if s.layouts == nil {
			s.layouts = NewSQLiteLayoutStore(reader, writer)
		}
	}
}

// WithCacheTTL sets the in-memory aggregation cache TTL.
func WithCacheTTL(ttl time.Duration) Option {
	return func(s *Service) {
		if ttl > 0 {
			s.cacheTTL = ttl
		}
	}
}

// WithClock overrides the clock (useful in deterministic tests).
func WithClock(now func() time.Time) Option {
	return func(s *Service) {
		if now != nil {
			s.now = now
		}
	}
}

// WithVersion sets the application version reported in system health.
func WithVersion(version string) Option {
	return func(s *Service) {
		s.version = strings.TrimSpace(version)
	}
}

// WithUserIDResolver injects a trusted authenticated user ID extractor for layout persistence.
// When set, layout reads/writes bind strictly to the resolved authenticated user instead of
// trusting client-supplied query params, headers, or JSON body fields.
func WithUserIDResolver(fn func(*http.Request) string) Option {
	return func(s *Service) {
		s.userIDResolver = fn
	}
}

// WithPrincipalResolver injects a trusted authenticated (userID, isAdmin) extractor.
// When set:
//   - Non-admin callers on /api/history/recent|list are forced to query only their own userID
//     (ignoring any client-supplied user_id query param).
//   - Dashboard layout reads/writes bind strictly to the caller's authenticated userID.
func WithPrincipalResolver(fn func(*http.Request) (userID string, isAdmin bool)) Option {
	return func(s *Service) {
		s.principalResolver = fn
	}
}

// WithItemLinkBuilder injects the media-server URL builder used to attach
// ready-made jump URLs (ItemUrl) to dashboard cards. Without it, item URLs are
// omitted and the frontend falls back to its own link construction.
func WithItemLinkBuilder(b ItemLinkBuilder) Option {
	return func(s *Service) {
		s.itemLinker = b
	}
}

// WithOnInsightIgnoreChanged registers a callback invoked immediately after
// /api/insight/ignore_batch or /api/insight/unignore_batch mutates insight_ignores,
// allowing the unified /refine cache to invalidate with zero delay.
func WithOnInsightIgnoreChanged(fn func()) Option {
	return func(s *Service) {
		s.onInsightIgnoreChanged = fn
	}
}

// SetOnInsightIgnoreChanged installs or replaces the callback invoked when
// insight_ignores is mutated via /api/insight/* endpoints.
func (s *Service) SetOnInsightIgnoreChanged(fn func()) {
	if s == nil {
		return
	}
	s.ignoreHookMu.Lock()
	s.onInsightIgnoreChanged = fn
	s.ignoreHookMu.Unlock()
}

func (s *Service) notifyInsightIgnoreChanged() {
	if s == nil {
		return
	}
	s.ignoreHookMu.RLock()
	fn := s.onInsightIgnoreChanged
	s.ignoreHookMu.RUnlock()
	if fn != nil {
		fn()
	}
}

// WithAdultItemFilter injects a bulk adult/R18 classifier for content rankings.
// When omitted, Service automatically detects AdultItemFilter on the configured
// EmbyProvider or PlaybackReader, and always falls back to IsAdultTitleOrCode.
func WithAdultItemFilter(f AdultItemFilter) Option {
	return func(s *Service) {
		s.adultFilter = f
	}
}

// Service implements dashboard overview aggregation, playback insights,
// layout persistence, and singleflight-protected TTL caching.
type Service struct {
	emby              EmbyProvider
	playback          PlaybackReader
	layouts           LayoutStore
	dbReader          *sql.DB
	dbWriter          *sql.DB
	compat            *compatStore
	cacheTTL          time.Duration
	cache             *ttlCache
	now               func() time.Time
	startedAt         time.Time
	version           string
	userIDResolver    func(*http.Request) string
	principalResolver func(*http.Request) (string, bool)
	itemLinker        ItemLinkBuilder

	ignoreHookMu           sync.RWMutex
	onInsightIgnoreChanged func()

	adultFilterMu sync.RWMutex
	adultFilter   AdultItemFilter

	initMu          sync.RWMutex
	initPayload     *DashboardInitPayload
	initCachedAt    time.Time
	initExpiresAt   time.Time
	initGood        bool
	initGoodPayload *DashboardInitPayload
	initGoodAt      time.Time

	recentMu        sync.Mutex
	recentItems     []RecentMediaItem
	recentFetchedAt time.Time

	libsMu       sync.RWMutex
	libsCached   []LibraryInfo
	libsCachedAt time.Time
}

// NewService constructs an analytics domain Service.
// Zero-argument invocation remains valid for lightweight/skeleton initialization.
func NewService(opts ...Option) *Service {
	s := &Service{
		cacheTTL: defaultCacheTTL,
		now:      func() time.Time { return time.Now().UTC() },
		version:  "2.1.0",
	}
	for _, opt := range opts {
		if opt != nil {
			opt(s)
		}
	}
	if s.layouts == nil {
		s.layouts = NewSQLiteLayoutStore(nil, nil)
	}
	s.compat = newCompatStore(s.dbReader, s.dbWriter)
	s.startedAt = s.now()
	s.cache = newTTLCache(s.cacheTTL, s.now)
	return s
}

// SetAdultItemFilter attaches or replaces the bulk adult/R18 item filter at runtime.
func (s *Service) SetAdultItemFilter(f AdultItemFilter) {
	if s == nil {
		return
	}
	s.adultFilterMu.Lock()
	s.adultFilter = f
	s.adultFilterMu.Unlock()
}

func (s *Service) resolveAdultItemFilter() AdultItemFilter {
	if s == nil {
		return nil
	}
	s.adultFilterMu.RLock()
	explicit := s.adultFilter
	s.adultFilterMu.RUnlock()
	if explicit != nil {
		return explicit
	}
	if af, ok := s.emby.(AdultItemFilter); ok && af != nil {
		return af
	}
	if af, ok := s.playback.(AdultItemFilter); ok && af != nil {
		return af
	}
	return nil
}

// cachedRecentlyAdded shares one Emby recently-added query across dashboard widgets.
// The home page calls latest, recent_added and dashboard/init at the same time; without
// this cache each request independently re-queries Emby and competes for the same
// upstream bandwidth, especially over the public FRP link.
func (s *Service) cachedRecentlyAdded(ctx context.Context) ([]RecentMediaItem, error) {
	if s.emby == nil {
		return nil, nil
	}
	// 120 is plenty for every "recently added" surface and keeps the FBZ request
	// well under the 10s Emby client timeout (300 used to time out).
	const fetchLimit = 120
	s.recentMu.Lock()
	defer s.recentMu.Unlock()
	now := s.now()
	if !s.recentFetchedAt.IsZero() && now.Sub(s.recentFetchedAt) < recentCacheTTL {
		return s.recentItems, nil
	}
	items, err := s.emby.GetRecentlyAdded(ctx, fetchLimit)
	if err != nil {
		if !s.recentFetchedAt.IsZero() {
			return s.recentItems, nil
		}
		return nil, err
	}
	s.recentItems = items
	s.recentFetchedAt = now
	return items, nil
}

// InvalidateCache drops all cached analytics snapshots.
func (s *Service) InvalidateCache() {
	s.cache.InvalidateAll()
	s.initMu.Lock()
	s.initPayload = nil
	s.initCachedAt = time.Time{}
	s.initExpiresAt = time.Time{}
	s.initGood = false
	s.initGoodPayload = nil
	s.initGoodAt = time.Time{}
	s.initMu.Unlock()
	s.libsMu.Lock()
	s.libsCached = nil
	s.libsCachedAt = time.Time{}
	s.libsMu.Unlock()
}

const embyUserDirectoryCacheKey = "emby:user_directory"

// embyUserDirectory returns a cached Emby user ID -> display name map.
//
// PlaybackActivity rows written by Emby's playback reporting plugin often carry
// only the opaque Emby user ID (no UserName column value, or a stale/empty
// UserList table), so every analytics surface that renders a user name must map
// the ID through the Emby user directory before falling back to the raw ID.
// The directory is cached for the shared cache TTL and degrades to an empty map
// when no Emby provider is wired or the upstream call fails, so callers can
// always fall back to a sensible label.
func (s *Service) embyUserDirectory(ctx context.Context) map[string]string {
	out := map[string]string{}
	if s == nil || s.emby == nil {
		return out
	}
	up, ok := s.emby.(EmbyUsersProvider)
	if !ok || up == nil {
		return out
	}
	raw, _, err := s.cache.GetOrLoad(ctx, embyUserDirectoryCacheKey, false, func(loadCtx context.Context) (any, error) {
		users, err := up.GetUsers(loadCtx)
		if err != nil {
			return nil, err
		}
		names := make(map[string]string, len(users))
		for _, u := range users {
			id := strings.TrimSpace(u.ID)
			name := strings.TrimSpace(u.Name)
			if id != "" && name != "" {
				names[id] = name
			}
		}
		return names, nil
	})
	if err != nil {
		return out
	}
	if names, ok := raw.(map[string]string); ok && names != nil {
		return names
	}
	return out
}

// resolveUserDisplayName maps an Emby user ID to its display name using the
// cached Emby user directory. The caller's current label is kept when it is a
// real name; when it is empty or equals the raw user ID (the playback-reporting
// fallback), the directory name is used. When the ID still cannot be resolved,
// the raw ID is NOT shown again: fallback is returned instead (empty fallback
// means the caller should apply its own neutral label).
func (s *Service) resolveUserDisplayName(ctx context.Context, userID, current, fallback string) string {
	return displayUserName(userID, current, s.embyUserDirectory(ctx), fallback)
}

// displayUserName picks the best user label for a playback row.
//
//   - current is kept when it is non-empty and differs from userID (a real name).
//   - otherwise the Emby directory name for userID is used.
//   - if the ID still cannot be resolved, fallback is returned (never the raw ID);
//     when fallback is empty the original label is returned so the caller can
//     apply its own neutral default.
func displayUserName(userID, current string, directory map[string]string, fallback string) string {
	id := strings.TrimSpace(userID)
	label := strings.TrimSpace(current)
	if label != "" && (id == "" || !strings.EqualFold(label, id)) {
		return label
	}
	if id != "" {
		if name := strings.TrimSpace(directory[id]); name != "" {
			return name
		}
		// Directories may key IDs in either case (legacy Emby IDs are lowercase,
		// FBZ UUIDs may arrive mixed-case); fall back to a case-insensitive match.
		if name := strings.TrimSpace(directory[strings.ToLower(id)]); name != "" {
			return name
		}
	}
	if fallback != "" {
		return fallback
	}
	return label
}

// MountRoutes registers Stage 1 analytics and dashboard JSON API endpoints.
func (s *Service) MountRoutes(r chi.Router) {
	r.Get("/api/stats/overview", s.handleOverview)
	r.Get("/api/stats/dashboard", s.handleOverview)
	r.Get("/api/dashboard/summary", s.handleOverview)
	r.Get("/api/dashboard/init", s.handleDashboardInit)
	r.Get("/api/dashboard/preload_status", s.handlePreloadStatus)
	r.Get("/api/dashboard/attention", s.handleDashboardAttention)
	r.Get("/api/stats/libraries", s.handleLibraries)
	r.Get("/api/stats/latest", s.handleLatestMedia)
	r.Get("/api/stats/recent", s.handleRecentActivity)
	r.Get("/api/stats/recent_added", s.handleRecentAdded)
	r.Get("/api/stats/live", s.handleLiveSessions)
	r.Get("/api/live", s.handleLiveSessions)
	r.Get("/api/system/monitor", s.handleSystemMonitor)
	r.Get("/api/stats/trend", s.handleTrend)
	r.Get("/api/stats/top_movies", s.handleTopMovies)
	r.Get("/api/stats/top_users", s.handleTopUsers)
	r.Get("/api/stats/top_users_list", s.handleTopUsers)
	r.Get("/api/stats/clients", s.handleClients)
	r.Get("/api/history/recent", s.handleRecentHistory)
	r.Get("/api/history/list", s.handleRecentHistory)
	r.Get("/api/dashboard/layout", s.handleGetLayout)
	r.Post("/api/dashboard/layout", s.handleSaveLayout)
	s.mountCompatRoutes(r)
}

// GetOverview aggregates library counts, operational playback metrics,
// recently added items, and system health with TTL caching and singleflight protection.
func (s *Service) GetOverview(ctx context.Context, forceRefresh bool) (OverviewResponse, error) {
	raw, hit, err := s.cache.GetOrLoadDynamic(ctx, "overview", forceRefresh, func(v any) time.Duration {
		if resp, ok := v.(OverviewResponse); ok && overviewDegraded(resp) {
			return degradedOverviewTTL
		}
		return 0
	}, func(loadCtx context.Context) (any, error) {
		return s.buildOverview(loadCtx), nil
	})
	if err != nil {
		return OverviewResponse{}, err
	}
	resp := raw.(OverviewResponse)
	resp.Cached = hit
	return resp, nil
}

func cloneLibraries(src []LibraryInfo) []LibraryInfo {
	if len(src) == 0 {
		return []LibraryInfo{}
	}
	cp := make([]LibraryInfo, len(src))
	copy(cp, src)
	return cp
}

// GetLibraries returns ordered library metadata via the lightweight LibraryListProvider
// when implemented by the configured EmbyProvider, decoupling /api/stats/libraries from
// the heavy GetOverview aggregation. Results are cached for 10 minutes with singleflight
// deduplication and stale-cache fallback on transient upstream errors.
func (s *Service) GetLibraries(ctx context.Context, forceRefresh bool) ([]LibraryInfo, error) {
	if s == nil {
		return []LibraryInfo{}, nil
	}
	if lp, ok := s.emby.(LibraryListProvider); ok && lp != nil {
		if !forceRefresh {
			s.libsMu.RLock()
			if len(s.libsCached) > 0 && s.now().UTC().Sub(s.libsCachedAt) < librariesCacheTTL {
				cp := cloneLibraries(s.libsCached)
				s.libsMu.RUnlock()
				return cp, nil
			}
			s.libsMu.RUnlock()
		}

		raw, _, err := s.cache.GetOrLoadDynamic(ctx, "libraries", forceRefresh, func(v any) time.Duration {
			if libs, ok := v.([]LibraryInfo); ok && len(libs) == 0 {
				return librariesEmptyTTL
			}
			return librariesCacheTTL
		}, func(loadCtx context.Context) (any, error) {
			libs, loadErr := lp.GetLibraries(loadCtx)
			if loadErr != nil {
				return nil, loadErr
			}
			cp := cloneLibraries(libs)
			if len(cp) > 0 {
				s.libsMu.Lock()
				s.libsCached = cloneLibraries(cp)
				s.libsCachedAt = s.now().UTC()
				s.libsMu.Unlock()
			}
			return cp, nil
		})
		if err != nil {
			s.libsMu.RLock()
			if len(s.libsCached) > 0 {
				stale := cloneLibraries(s.libsCached)
				s.libsMu.RUnlock()
				slog.Warn("analytics: get libraries failed, serving stale cache", "error", err, "cached_count", len(stale))
				return stale, nil
			}
			s.libsMu.RUnlock()
			return nil, err
		}
		if libs, ok := raw.([]LibraryInfo); ok {
			return cloneLibraries(libs), nil
		}
		return []LibraryInfo{}, nil
	}

	overview, err := s.GetOverview(ctx, forceRefresh)
	if err != nil {
		return nil, err
	}
	return cloneLibraries(overview.Library.Libraries), nil
}

// overviewDegraded reports whether an overview is missing critical source data
// (transient Emby/playback failure) and therefore must not be cached for the full TTL.
func overviewDegraded(resp OverviewResponse) bool {
	if len(resp.System.Warnings) > 0 {
		return true
	}
	d := resp.Data
	return d.TotalPlays == 0 && d.ActiveUsers == 0 && d.TotalDuration == 0 &&
		d.Library.Movie == 0 && d.Library.Series == 0 && d.Library.Episode == 0 &&
		resp.Library.Movies == 0 && resp.Library.Series == 0 && resp.Library.Episodes == 0
}

func (s *Service) buildOverview(ctx context.Context) OverviewResponse {
	now := s.now().UTC()
	var warnings []string

	lib := LibraryCounts{
		Libraries: []LibraryInfo{},
	}
	ops := OperationalMetrics{
		ActiveSessions: []ActiveSession{},
	}
	recent := []RecentMediaItem{}

	embyHealthy := false
	if s.emby != nil {
		if err := s.emby.Ping(ctx); err != nil {
			warnings = append(warnings, "emby_ping: "+err.Error())
		} else {
			embyHealthy = true
		}

		// These four upstream calls are independent; run them concurrently so the
		// overview is bounded by the slowest one instead of their sum.
		var (
			counts       LibraryCounts
			countsErr    error
			userCount    int
			userCountErr error
			sessions     []ActiveSession
			sessionsErr  error
			recentItems  []RecentMediaItem
			recentErr    error
		)
		var wg sync.WaitGroup
		wg.Add(4)
		go func() { defer wg.Done(); counts, countsErr = s.emby.GetLibraryCounts(ctx) }()
		go func() { defer wg.Done(); sessions, sessionsErr = s.emby.GetActiveSessions(ctx) }()
		go func() { defer wg.Done(); userCount, userCountErr = s.emby.GetUserCount(ctx) }()
		go func() { defer wg.Done(); recentItems, recentErr = s.cachedRecentlyAdded(ctx) }()
		wg.Wait()

		if countsErr != nil {
			warnings = append(warnings, "library_counts: "+countsErr.Error())
		} else {
			if counts.Libraries == nil {
				counts.Libraries = []LibraryInfo{}
			}
			if counts.TotalItems == 0 {
				counts.TotalItems = counts.Movies + counts.Series + counts.Episodes
			}
			lib = counts
		}
		if userCountErr != nil {
			warnings = append(warnings, "user_count: "+userCountErr.Error())
		} else {
			ops.TotalUsers = userCount
		}
		if sessionsErr != nil {
			warnings = append(warnings, "active_sessions: "+sessionsErr.Error())
		} else if sessions != nil {
			ops.ActiveSessions = sessions
			ops.ActiveSessionCount = len(sessions)
		}
		if recentErr != nil {
			warnings = append(warnings, "recent_added: "+recentErr.Error())
		} else if recentItems != nil {
			if len(recentItems) > defaultRecentLimit {
				recentItems = recentItems[:defaultRecentLimit]
			}
			recent = recentItems
		}
	}

	if s.playback != nil {
		todayStart := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
		if t, err := s.playback.GetPlaybackTotals(ctx, todayStart); err != nil {
			warnings = append(warnings, "playback_today: "+err.Error())
		} else {
			ops.Today = normalizePlaybackTotals(t)
		}
		if t, err := s.playback.GetPlaybackTotals(ctx, now.AddDate(0, 0, -7)); err != nil {
			warnings = append(warnings, "playback_7d: "+err.Error())
		} else {
			ops.Last7Days = normalizePlaybackTotals(t)
		}
		if t, err := s.playback.GetPlaybackTotals(ctx, now.AddDate(0, 0, -30)); err != nil {
			warnings = append(warnings, "playback_30d: "+err.Error())
		} else {
			ops.Last30Days = normalizePlaybackTotals(t)
		}
	}

	dbHealthy := true
	if s.dbReader != nil {
		if err := s.dbReader.PingContext(ctx); err != nil {
			dbHealthy = false
			warnings = append(warnings, "db_ping: "+err.Error())
		}
	}

	healthStatus := "ok"
	if !dbHealthy || (s.emby != nil && !embyHealthy) || len(warnings) > 0 {
		healthStatus = "degraded"
	}

	var mem runtime.MemStats
	runtime.ReadMemStats(&mem)

	uptime := int64(now.Sub(s.startedAt).Seconds())
	if uptime < 0 {
		uptime = 0
	}

	libState := "ready"
	if s.emby != nil && !embyHealthy && lib.Movies == 0 && lib.Series == 0 && lib.Episodes == 0 {
		libState = "unavailable"
	}

	return OverviewResponse{
		Status: "success",
		Data: LegacyDashboardData{
			TotalPlays:    ops.Last30Days.PlayCount,
			ActiveUsers:   ops.Last30Days.UniqueUsers,
			TotalDuration: ops.Last30Days.DurationSeconds,
			Library: LegacyLibraryCounts{
				Movie:   lib.Movies,
				Series:  lib.Series,
				Episode: lib.Episodes,
			},
			LibraryStatus: LegacyLibraryStatus{
				State: libState,
			},
		},
		Library:     lib,
		Operations:  ops,
		RecentAdded: recent,
		System: SystemHealth{
			Status:        healthStatus,
			EmbyHealthy:   embyHealthy,
			DBHealthy:     dbHealthy,
			Version:       s.version,
			GoVersion:     runtime.Version(),
			UptimeSeconds: uptime,
			Memory: MemoryStats{
				AllocBytes:     mem.Alloc,
				AllocMiB:       round2(float64(mem.Alloc) / (1024 * 1024)),
				HeapInuseBytes: mem.HeapInuse,
				SysBytes:       mem.Sys,
				NumGoroutine:   runtime.NumGoroutine(),
			},
			Warnings: warnings,
		},
		GeneratedAt: now.Format(time.RFC3339),
	}
}

// GetTrend returns a contiguous daily playback trend series for the requested number of days.
func (s *Service) GetTrend(ctx context.Context, days int, forceRefresh bool) (TrendResponse, error) {
	days = clampInt(days, 7, 1, maxTrendDays)
	key := fmt.Sprintf("trend:%d", days)
	raw, hit, err := s.cache.GetOrLoad(ctx, key, forceRefresh, func(loadCtx context.Context) (any, error) {
		now := s.now().UTC()
		var rawPts []TrendPoint
		if s.playback != nil {
			pts, err := s.playback.GetPlaybackTrend(loadCtx, days)
			if err != nil {
				return nil, err
			}
			rawPts = pts
		}
		filled := fillMissingTrendDays(now, days, rawPts)
		legacyMap := make(map[string]int64, len(filled))
		for _, pt := range filled {
			legacyMap[pt.Date] = pt.DurationSeconds
		}
		return TrendResponse{
			Status:      "success",
			Data:        legacyMap,
			Days:        days,
			Points:      filled,
			GeneratedAt: now.Format(time.RFC3339),
		}, nil
	})
	if err != nil {
		return TrendResponse{}, err
	}
	resp := raw.(TrendResponse)
	resp.Cached = hit
	return resp, nil
}

// GetTopMovies returns ranked most-played media items.
func (s *Service) GetTopMovies(ctx context.Context, days int, limit int, forceRefresh bool) (TopMoviesResponse, error) {
	days = clampInt(days, 30, 1, maxTrendDays)
	limit = clampInt(limit, defaultRankingLimit, 1, maxRankingLimit)
	key := fmt.Sprintf("top_movies:%d:%d", days, limit)
	raw, hit, err := s.cache.GetOrLoad(ctx, key, forceRefresh, func(loadCtx context.Context) (any, error) {
		items := []TopItemStat{}
		if s.playback != nil {
			res, err := s.playback.GetTopMovies(loadCtx, days, limit)
			if err != nil {
				return nil, err
			}
			if res != nil {
				for i := range res {
					if res[i].DurationHours == 0 && res[i].DurationSeconds > 0 {
						res[i].DurationHours = round2(float64(res[i].DurationSeconds) / 3600.0)
					}
				}
				items = res
			}
		}
		return TopMoviesResponse{
			Status:      "success",
			Data:        legacyTopMovieItems(items),
			Days:        days,
			Items:       items,
			GeneratedAt: s.now().UTC().Format(time.RFC3339),
		}, nil
	})
	if err != nil {
		return TopMoviesResponse{}, err
	}
	resp := raw.(TopMoviesResponse)
	resp.Cached = hit
	return resp, nil
}

// legacyTopMovieItems maps the snake_case top-item stats onto the PascalCase
// rows the content-ranking frontend reads from the top-level "data" array.
func legacyTopMovieItems(items []TopItemStat) []LegacyTopMovieItem {
	out := make([]LegacyTopMovieItem, 0, len(items))
	for _, it := range items {
		out = append(out, LegacyTopMovieItem{
			ItemID:         it.ItemID,
			ItemName:       it.ItemName,
			ItemType:       it.ItemType,
			PlayCount:      it.PlayCount,
			TotalTime:      it.DurationSeconds,
			TotalTimeHours: it.DurationHours,
			UniqueUsers:    it.UniqueUsers,
		})
	}
	return out
}

// contentRankingLimit is the row count the content page renders ("当前 Top 50").
const contentRankingLimit = 50

// GetTopMoviesFiltered serves the content-ranking page contract
// (GET /api/stats/top_movies?user_id=&category=&period=&sort_by=&exclude_types=).
// When the injected playback reader supports filtered queries the period window,
// user, category and exclusions are applied in SQL; otherwise the call degrades
// to the rolling-window path (category/user/exclusions ignored, period mapped to
// an approximate day count) instead of failing.
func (s *Service) GetTopMoviesFiltered(ctx context.Context, f TopItemsFilter, forceRefresh bool) (TopMoviesResponse, error) {
	f.Limit = clampInt(f.Limit, contentRankingLimit, 1, maxRankingLimit)
	sortBy := "count"
	if f.SortByTime {
		sortBy = "time"
	}
	excludeR18Flag := "0"
	if f.ExcludeR18 {
		excludeR18Flag = "1"
	}
	excludeCSV := strings.Join(f.ExcludeTypes, ",")
	key := fmt.Sprintf("top_movies_filtered:%s:%s:%s:%s:%s:%s:%d:%s:r18=%s",
		f.UserID, strings.Join(f.ItemTypes, ","), excludeCSV, sortBy,
		f.Start.UTC().Format(time.RFC3339), f.End.UTC().Format(time.RFC3339), f.Limit, strconv.Itoa(f.Days), excludeR18Flag)
	raw, hit, err := s.cache.GetOrLoadDynamic(ctx, key, forceRefresh, func(v any) time.Duration {
		if r, ok := v.(TopMoviesResponse); ok && r.skipCache {
			return -1
		}
		return 0
	}, func(loadCtx context.Context) (any, error) {
		items := []TopItemStat{}
		fetchLimit := f.Limit
		if f.ExcludeR18 {
			fetchLimit = max(f.Limit, clampInt(f.Limit*4, 200, 100, 500))
		}
		if provider, ok := s.playback.(FilteredTopItemsProvider); ok && provider != nil {
			providerFilter := f
			providerFilter.Limit = fetchLimit
			res, err := provider.GetTopItemsFiltered(loadCtx, providerFilter)
			if err != nil {
				return nil, err
			}
			if res != nil {
				items = res
			}
		} else if s.playback != nil {
			// Degraded path: rolling window only.
			days := f.Days
			if days <= 0 {
				days = 30
			}
			days = clampInt(days, 30, 1, maxTrendDays)
			degradedFetch := max(f.Limit*4, fetchLimit)
			res, err := s.playback.GetTopMovies(loadCtx, days, degradedFetch)
			if err != nil {
				return nil, err
			}
			items = filterTopItemsDegraded(res, f)
			if f.SortByTime {
				sort.SliceStable(items, func(i, j int) bool {
					if items[i].DurationSeconds != items[j].DurationSeconds {
						return items[i].DurationSeconds > items[j].DurationSeconds
					}
					return items[i].PlayCount > items[j].PlayCount
				})
			}
		}
		degraded := false
		if f.ExcludeR18 {
			items, degraded = s.excludeAdultTopItems(loadCtx, items)
		}
		if items == nil {
			items = []TopItemStat{}
		} else if len(items) > f.Limit {
			items = items[:f.Limit]
		}
		for i := range items {
			if items[i].DurationHours == 0 && items[i].DurationSeconds > 0 {
				items[i].DurationHours = round2(float64(items[i].DurationSeconds) / 3600.0)
			}
		}
		return TopMoviesResponse{
			Status:      "success",
			Data:        legacyTopMovieItems(items),
			Days:        f.Days,
			Items:       items,
			GeneratedAt: s.now().UTC().Format(time.RFC3339),
			skipCache:   degraded,
		}, nil
	})
	if err != nil {
		return TopMoviesResponse{}, err
	}
	resp := raw.(TopMoviesResponse)
	resp.Cached = hit
	return resp, nil
}

func (s *Service) excludeAdultTopItems(ctx context.Context, items []TopItemStat) ([]TopItemStat, bool) {
	if len(items) == 0 {
		return []TopItemStat{}, false
	}
	var blocked map[string]bool
	degraded := false
	if af := s.resolveAdultItemFilter(); af != nil {
		res, err := af.FilterAdultItems(ctx, items)
		if len(res) > 0 {
			blocked = res
		}
		if err != nil {
			degraded = true
		}
	}
	out := make([]TopItemStat, 0, len(items))
	for _, it := range items {
		id := strings.TrimSpace(it.ItemID)
		if id != "" && (blocked[id] || blocked[it.ItemID]) {
			continue
		}
		if IsAdultTitleOrCode(it.ItemName) {
			continue
		}
		out = append(out, it)
	}
	return out, degraded
}

// filterTopItemsDegraded applies the category/exclusion filters in Go for
// readers without SQL filter support.
func filterTopItemsDegraded(items []TopItemStat, f TopItemsFilter) []TopItemStat {
	allow := make(map[string]struct{}, len(f.ItemTypes))
	for _, t := range f.ItemTypes {
		allow[strings.ToLower(strings.TrimSpace(t))] = struct{}{}
	}
	deny := make(map[string]struct{}, len(f.ExcludeTypes))
	for _, t := range f.ExcludeTypes {
		deny[strings.ToLower(strings.TrimSpace(t))] = struct{}{}
	}
	out := make([]TopItemStat, 0, len(items))
	for _, it := range items {
		lt := strings.ToLower(strings.TrimSpace(it.ItemType))
		if len(allow) > 0 {
			if _, ok := allow[lt]; !ok {
				continue
			}
		}
		if len(deny) > 0 {
			if _, ok := deny[lt]; ok {
				continue
			}
		}
		out = append(out, it)
	}
	return out
}

// resolveRankingPeriod maps the content-page period parameter onto a half-open
// [Start, End) window computed in the clock's own location (converted to UTC
// for the reader) plus a rolling-days approximation for degraded readers. The
// "previous_<period>" variants requested by the page for trend comparison
// resolve to the window immediately before the current one. ok=false means the
// parameter is absent or "all" (no window).
func resolveRankingPeriod(period string, now time.Time) (start, end time.Time, days int, ok bool) {
	p := strings.ToLower(strings.TrimSpace(period))
	if p == "" || p == "all" {
		return time.Time{}, time.Time{}, 0, false
	}
	previous := false
	if strings.HasPrefix(p, "previous_") {
		previous = true
		p = strings.TrimPrefix(p, "previous_")
	}
	// Calendar boundaries use the clock's own location: in production the
	// service clock is time.Now() (server-local, e.g. Asia/Shanghai on the
	// NAS), while tests can pin a UTC clock for determinism.
	loc := now.Location()
	var winStart, winEnd time.Time
	switch p {
	case "today":
		winStart = time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, loc)
		winEnd = winStart.AddDate(0, 0, 1)
		days = 1
	case "week":
		weekday := (int(now.Weekday()) + 6) % 7 // Monday=0
		winStart = time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, loc).AddDate(0, 0, -weekday)
		winEnd = winStart.AddDate(0, 0, 7)
		days = 7
	case "month":
		winStart = time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, loc)
		winEnd = winStart.AddDate(0, 1, 0)
		days = 30
	case "quarter":
		qm := (int(now.Month())-1)/3*3 + 1
		winStart = time.Date(now.Year(), time.Month(qm), 1, 0, 0, 0, 0, loc)
		winEnd = winStart.AddDate(0, 3, 0)
		days = 90
	case "year":
		winStart = time.Date(now.Year(), 1, 1, 0, 0, 0, 0, loc)
		winEnd = winStart.AddDate(1, 0, 0)
		days = 365
	default:
		return time.Time{}, time.Time{}, 0, false
	}
	if previous {
		// Shift by calendar units so "上月/上季/上年" align with real
		// month/quarter/year boundaries (months differ in length).
		switch p {
		case "today":
			winStart = winStart.AddDate(0, 0, -1)
			winEnd = winStart.AddDate(0, 0, 1)
		case "week":
			winStart = winStart.AddDate(0, 0, -7)
			winEnd = winStart.AddDate(0, 0, 7)
		case "month":
			winStart = winStart.AddDate(0, -1, 0)
			winEnd = winStart.AddDate(0, 1, 0)
		case "quarter":
			winStart = winStart.AddDate(0, -3, 0)
			winEnd = winStart.AddDate(0, 3, 0)
		case "year":
			winStart = winStart.AddDate(-1, 0, 0)
			winEnd = winStart.AddDate(1, 0, 0)
		}
	}
	return winStart.UTC(), winEnd.UTC(), days, true
}

// isFBZCanonicalUserID reports whether id is a canonical 36-char dashed UUID
// used by FBZ user accounts (8-4-4-4-12 ASCII hex).
func isFBZCanonicalUserID(id string) bool {
	if len(id) != 36 {
		return false
	}
	if id[8] != '-' || id[13] != '-' || id[18] != '-' || id[23] != '-' {
		return false
	}
	for i := 0; i < 36; i++ {
		if i == 8 || i == 13 || i == 18 || i == 23 {
			continue
		}
		c := id[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}

func newerLastPlayedAt(a, b string) string {
	sa := strings.TrimSpace(a)
	sb := strings.TrimSpace(b)
	if sa == "" {
		return sb
	}
	if sb == "" {
		return sa
	}
	parse := func(raw string) (time.Time, bool) {
		for _, layout := range []string{
			time.RFC3339Nano,
			time.RFC3339,
			"2006-01-02 15:04:05.999999",
			"2006-01-02 15:04:05",
			"2006-01-02T15:04:05",
		} {
			if ts, err := time.Parse(layout, raw); err == nil {
				return ts.UTC(), true
			}
		}
		return time.Time{}, false
	}
	if ta, okA := parse(sa); okA {
		if tb, okB := parse(sb); okB {
			if tb.After(ta) {
				return sb
			}
			return sa
		}
	}
	if sb > sa {
		return sb
	}
	return sa
}

// GetTopUsers returns ranked most-active Emby/FBZ users.
func (s *Service) GetTopUsers(ctx context.Context, days int, limit int, forceRefresh bool) (TopUsersResponse, error) {
	days = clampInt(days, 30, 1, maxTrendDays)
	limit = clampInt(limit, defaultRankingLimit, 1, maxRankingLimit)
	key := fmt.Sprintf("top_users:%d:%d", days, limit)
	raw, hit, err := s.cache.GetOrLoad(ctx, key, forceRefresh, func(loadCtx context.Context) (any, error) {
		fetchLimit := limit * 4
		if fetchLimit < 100 {
			fetchLimit = 100
		}
		rawUsers := []TopUserStat{}
		if s.playback != nil {
			res, err := s.playback.GetTopUsers(loadCtx, days, fetchLimit)
			if err != nil {
				return nil, err
			}
			if res != nil {
				rawUsers = make([]TopUserStat, len(res))
				copy(rawUsers, res)
			}
		}

		// PlaybackActivity often stores only the Emby user ID (legacy 32-hex
		// Emby IDs or FBZ UUIDs). Resolve the display name from the cached user
		// directory (current server + legacy Emby users.db / mediahub.db bridge).
		directory := s.embyUserDirectory(loadCtx)

		// Identify current FBZ users (36-char dashed UUIDs) in deterministic order.
		fbzIDs := make([]string, 0)
		for id, name := range directory {
			if isFBZCanonicalUserID(id) && strings.TrimSpace(name) != "" {
				fbzIDs = append(fbzIDs, id)
			}
		}
		sort.Strings(fbzIDs)
		fbzByID := make(map[string]EmbyUserBrief, len(fbzIDs))
		fbzByName := make(map[string]EmbyUserBrief, len(fbzIDs))
		for _, id := range fbzIDs {
			name := strings.TrimSpace(directory[id])
			brief := EmbyUserBrief{ID: id, Name: name}
			fbzByID[strings.ToLower(id)] = brief
			nameKey := strings.ToLower(name)
			if _, exists := fbzByName[nameKey]; !exists {
				fbzByName[nameKey] = brief
			}
		}

		// FBZ canonical mode: merge legacy Emby rows + live FBZ rows under one
		// canonical FBZ UUID and exclude orphan/deleted legacy accounts.
		if len(fbzByID) > 0 {
			merged := make(map[string]*TopUserStat, len(rawUsers))
			for _, row := range rawUsers {
				canon, ok := fbzByID[strings.ToLower(strings.TrimSpace(row.UserID))]
				if !ok {
					name := displayUserName(row.UserID, row.UserName, directory, "")
					canon, ok = fbzByName[strings.ToLower(strings.TrimSpace(name))]
					if !ok {
						if dirName := displayUserName(row.UserID, "", directory, ""); dirName != "" {
							canon, ok = fbzByName[strings.ToLower(strings.TrimSpace(dirName))]
						}
					}
				}
				if !ok {
					continue
				}
				canonKey := strings.ToLower(canon.ID)
				cur, exists := merged[canonKey]
				if !exists {
					merged[canonKey] = &TopUserStat{
						UserID:          canon.ID,
						UserName:        canon.Name,
						PlayCount:       row.PlayCount,
						DurationSeconds: row.DurationSeconds,
						LastPlayedAt:    strings.TrimSpace(row.LastPlayedAt),
					}
					continue
				}
				cur.PlayCount += row.PlayCount
				cur.DurationSeconds += row.DurationSeconds
				cur.LastPlayedAt = newerLastPlayedAt(cur.LastPlayedAt, row.LastPlayedAt)
			}

			users := make([]TopUserStat, 0, len(merged))
			for _, u := range merged {
				u.DurationHours = round2(float64(u.DurationSeconds) / 3600.0)
				users = append(users, *u)
			}
			sort.Slice(users, func(i, j int) bool {
				if users[i].DurationSeconds != users[j].DurationSeconds {
					return users[i].DurationSeconds > users[j].DurationSeconds
				}
				if users[i].PlayCount != users[j].PlayCount {
					return users[i].PlayCount > users[j].PlayCount
				}
				if users[i].UserName != users[j].UserName {
					return users[i].UserName < users[j].UserName
				}
				return users[i].UserID < users[j].UserID
			})
			if len(users) > limit {
				users = users[:limit]
			}
			legacyUsers := make([]LegacyTopUser, 0, len(users))
			for _, u := range users {
				legacyUsers = append(legacyUsers, LegacyTopUser{
					UserID:    u.UserID,
					UserName:  u.UserName,
					Plays:     u.PlayCount,
					TotalTime: u.DurationSeconds,
				})
			}
			return TopUsersResponse{
				Status:      "success",
				Data:        legacyUsers,
				Days:        days,
				Users:       users,
				GeneratedAt: s.now().UTC().Format(time.RFC3339),
			}, nil
		}

		// Non-FBZ / legacy Emby mode: preserve existing behavior and cap to limit.
		users := rawUsers
		if len(users) > limit {
			users = users[:limit]
		}
		legacyUsers := make([]LegacyTopUser, 0, len(users))
		for i := range users {
			if users[i].DurationHours == 0 && users[i].DurationSeconds > 0 {
				users[i].DurationHours = round2(float64(users[i].DurationSeconds) / 3600.0)
			}
			users[i].UserName = displayUserName(users[i].UserID, users[i].UserName, directory, "")
			name := strings.TrimSpace(users[i].UserName)
			if name == "" || strings.EqualFold(name, strings.TrimSpace(users[i].UserID)) {
				name = "未知用户"
			}
			legacyUsers = append(legacyUsers, LegacyTopUser{
				UserID:    users[i].UserID,
				UserName:  name,
				Plays:     users[i].PlayCount,
				TotalTime: users[i].DurationSeconds,
			})
		}
		return TopUsersResponse{
			Status:      "success",
			Data:        legacyUsers,
			Days:        days,
			Users:       users,
			GeneratedAt: s.now().UTC().Format(time.RFC3339),
		}, nil
	})
	if err != nil {
		return TopUsersResponse{}, err
	}
	resp := raw.(TopUsersResponse)
	resp.Cached = hit
	return resp, nil
}

// GetClients returns playback distribution grouped by client application with share percentages.
func (s *Service) GetClients(ctx context.Context, days int, limit int, forceRefresh bool) (ClientsResponse, error) {
	days = clampInt(days, 30, 1, maxTrendDays)
	limit = clampInt(limit, defaultRankingLimit, 1, maxRankingLimit)
	key := fmt.Sprintf("clients:%d:%d", days, limit)
	raw, hit, err := s.cache.GetOrLoad(ctx, key, forceRefresh, func(loadCtx context.Context) (any, error) {
		clients := []ClientStat{}
		if s.playback != nil {
			res, err := s.playback.GetClientStats(loadCtx, days, limit)
			if err != nil {
				return nil, err
			}
			if res != nil {
				totalPlays := 0
				for _, c := range res {
					totalPlays += c.PlayCount
				}
				for i := range res {
					if totalPlays > 0 {
						res[i].SharePercent = round2(float64(res[i].PlayCount) * 100.0 / float64(totalPlays))
					}
				}
				clients = res
			}
		}
		return ClientsResponse{
			Status:      "success",
			Days:        days,
			Clients:     clients,
			GeneratedAt: s.now().UTC().Format(time.RFC3339),
		}, nil
	})
	if err != nil {
		return ClientsResponse{}, err
	}
	resp := raw.(ClientsResponse)
	resp.Cached = hit
	return resp, nil
}

// GetRecentHistory returns paginated recent playback activity.
func (s *Service) GetRecentHistory(ctx context.Context, limit int, offset int, userID string, search string) (HistoryResponse, error) {
	limit = clampInt(limit, defaultHistoryLimit, 1, maxHistoryLimit)
	if offset < 0 {
		offset = 0
	}
	items := []PlaybackHistoryItem{}
	total := 0
	if s.playback != nil {
		histCtx := WithOriginalPlaybackUserID(ctx, userID)
		mappedUID := s.playbackUserID(ctx, userID)
		res, count, err := s.playback.GetRecentHistory(histCtx, limit, offset, mappedUID, search)
		if err != nil {
			return HistoryResponse{}, err
		}
		if res != nil {
			items = res
		}
		total = count
	}
	// PlaybackActivity rows frequently carry only the Emby user ID; map them to
	// display names from the Emby user directory so history/recent widgets never
	// render a raw 32-hex ID as the user label. When the ID truly cannot be
	// resolved, fall back to a neutral label instead of echoing the ID.
	directory := s.embyUserDirectory(ctx)
	for i := range items {
		items[i].UserName = displayUserName(items[i].UserID, items[i].UserName, directory, "未知用户")
	}
	return HistoryResponse{
		Status:      "success",
		Items:       items,
		Total:       total,
		Limit:       limit,
		Offset:      offset,
		GeneratedAt: s.now().UTC().Format(time.RFC3339),
	}, nil
}

// GetDashboardLayout loads a user's layout or returns the default 4-column zero-gap 2x2 layout.
func (s *Service) GetDashboardLayout(ctx context.Context, userID string) (DashboardLayout, error) {
	uid := normalizeUserID(userID)
	layout, found, err := s.layouts.GetLayout(ctx, uid)
	if err != nil {
		return DashboardLayout{}, err
	}
	if !found || len(layout.Cards) == 0 {
		return DefaultDashboardLayout(uid), nil
	}
	if layout.Columns <= 0 {
		layout.Columns = 4
	}
	return layout, nil
}

// SaveDashboardLayout validates and persists a user's dashboard layout.
func (s *Service) SaveDashboardLayout(ctx context.Context, userID string, layout DashboardLayout) (DashboardLayout, error) {
	uid := normalizeUserID(userID)
	if layout.Columns == 0 {
		layout.Columns = 4
	}
	if layout.Columns < 1 || layout.Columns > maxDashboardColumns {
		return DashboardLayout{}, fmt.Errorf("columns must be between 1 and %d", maxDashboardColumns)
	}
	if len(layout.Cards) == 0 {
		return DashboardLayout{}, errors.New("cards cannot be empty")
	}

	seen := make(map[string]struct{}, len(layout.Cards))
	for i := range layout.Cards {
		card := &layout.Cards[i]
		card.ID = strings.TrimSpace(card.ID)
		if card.ID == "" {
			return DashboardLayout{}, fmt.Errorf("cards[%d].id is required", i)
		}
		if _, dup := seen[card.ID]; dup {
			return DashboardLayout{}, fmt.Errorf("duplicate card id %q", card.ID)
		}
		seen[card.ID] = struct{}{}
		if card.X < 0 || card.Y < 0 {
			return DashboardLayout{}, fmt.Errorf("card %q coordinates must be non-negative", card.ID)
		}
		if card.W <= 0 {
			card.W = 2
		}
		if card.H <= 0 {
			card.H = 2
		}
		if card.W > layout.Columns {
			return DashboardLayout{}, fmt.Errorf("card %q width %d exceeds columns %d", card.ID, card.W, layout.Columns)
		}
	}

	layout.UserID = uid
	layout.UpdatedAt = s.now().UTC().Format(time.RFC3339)
	if err := s.layouts.SaveLayout(ctx, uid, layout); err != nil {
		return DashboardLayout{}, err
	}
	return layout, nil
}

// HTTP handlers

func (s *Service) handleOverview(w http.ResponseWriter, r *http.Request) {
	resp, err := s.GetOverview(r.Context(), parseRefreshParam(r))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"status": "error", "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Service) handleDashboardInit(w http.ResponseWriter, r *http.Request) {
	force := parseRefreshParam(r)
	now := s.now().UTC()

	if !force {
		s.initMu.RLock()
		cached := s.initPayload
		cachedAt := s.initCachedAt
		cachedGood := s.initGood
		expiresAt := s.initExpiresAt
		s.initMu.RUnlock()
		if cached != nil {
			age := now.Sub(cachedAt)
			if age < 0 {
				age = 0
			}
			// A previous good snapshot stays valid for initHardTTL; a degraded snapshot
			// only lives for initDegradedTTL so transient failures are retried quickly.
			if now.Before(expiresAt) {
				writeJSON(w, http.StatusOK, map[string]any{
					"status":    "success",
					"data":      cached,
					"cached":    true,
					"cache_age": round2(age.Seconds()),
					"stale":     age >= initSoftTTL || !cachedGood,
				})
				return
			}
		}
	}

	payload, quality := s.buildDashboardInit(r.Context(), force)

	s.initMu.Lock()
	if !quality.good {
		// Never replace a previously good snapshot with an all-zero/degraded payload.
		if s.initGoodPayload != nil {
			good := s.initGoodPayload
			goodAt := s.initGoodAt
			age := now.Sub(goodAt)
			if age < 0 {
				age = 0
			}
			// Back off briefly so outage bursts return the preserved snapshot.
			s.initExpiresAt = now.Add(initDegradedTTL)
			s.initMu.Unlock()
			writeJSON(w, http.StatusOK, map[string]any{
				"status":    "success",
				"data":      good,
				"cached":    true,
				"cache_age": round2(age.Seconds()),
				"stale":     true,
			})
			return
		}
		s.initPayload = &payload
		s.initCachedAt = now
		s.initExpiresAt = now.Add(initDegradedTTL)
		s.initGood = false
		s.initMu.Unlock()
		writeJSON(w, http.StatusOK, map[string]any{
			"status":    "success",
			"data":      payload,
			"cached":    false,
			"cache_age": 0,
			"stale":     false,
		})
		return
	}

	s.initPayload = &payload
	s.initCachedAt = now
	s.initExpiresAt = now.Add(initHardTTL)
	s.initGood = true
	s.initGoodPayload = &payload
	s.initGoodAt = now
	s.initMu.Unlock()

	writeJSON(w, http.StatusOK, map[string]any{
		"status":    "success",
		"data":      payload,
		"cached":    false,
		"cache_age": 0,
		"stale":     false,
	})
}

type initBuildQuality struct {
	good     bool
	errors   []string
	warnings []string
}

func (s *Service) buildDashboardInit(ctx context.Context, force bool) (DashboardInitPayload, initBuildQuality) {
	payload, quality := s.buildDashboardInitOnce(ctx, force)
	if quality.good || !payloadIsAllZero(payload) {
		// A partially degraded payload is still useful; an immediate retry would
		// double the first-screen latency (FBZ round-trips are slow).
		return payload, quality
	}
	// Only an all-zero payload is worth one immediate retry.
	retryPayload, retryQuality := s.buildDashboardInitOnce(ctx, true)
	if retryQuality.good || !payloadIsAllZero(retryPayload) {
		return retryPayload, retryQuality
	}
	return payload, quality
}

func (s *Service) buildDashboardInitOnce(ctx context.Context, force bool) (DashboardInitPayload, initBuildQuality) {
	quality := initBuildQuality{}

	// The four aggregations each hit the media server; run them concurrently so the
	// first-screen payload is bounded by the slowest call instead of their sum
	// (FBZ round-trips pushed this endpoint past 45s when serialised).
	var (
		overview    OverviewResponse
		overviewErr error
		topUsers    TopUsersResponse
		topErr      error
		trend       TrendResponse
		trendErr    error
		users       []EmbyUserBrief
		userErr     error
	)
	var wg sync.WaitGroup
	wg.Add(4)
	go func() { defer wg.Done(); overview, overviewErr = s.GetOverview(ctx, force) }()
	go func() { defer wg.Done(); topUsers, topErr = s.GetTopUsers(ctx, 365, defaultRankingLimit, force) }()
	go func() { defer wg.Done(); trend, trendErr = s.GetTrend(ctx, 30, force) }()
	go func() {
		defer wg.Done()
		if up, ok := s.emby.(EmbyUsersProvider); ok && up != nil {
			users, userErr = up.GetUsers(ctx)
		}
	}()
	wg.Wait()

	if overviewErr != nil {
		quality.errors = append(quality.errors, "overview: "+overviewErr.Error())
	}
	quality.warnings = append(quality.warnings, overview.System.Warnings...)
	if topErr != nil {
		quality.errors = append(quality.errors, "top_users: "+topErr.Error())
	}
	if trendErr != nil {
		quality.errors = append(quality.errors, "trend: "+trendErr.Error())
	}
	if userErr != nil {
		quality.errors = append(quality.errors, "emby_users: "+userErr.Error())
	}

	libs := make([]LegacyLibraryBrief, 0, len(overview.Library.Libraries))
	for _, lib := range overview.Library.Libraries {
		colType := lib.Type
		if colType == "" {
			colType = "unknown"
		}
		libs = append(libs, LegacyLibraryBrief{
			ID:             lib.ID,
			Name:           lib.Name,
			CollectionType: colType,
			ImageTag:       "",
		})
	}

	if users == nil {
		users = []EmbyUserBrief{}
	}

	topList := topUsers.Data
	if topList == nil {
		topList = []LegacyTopUser{}
	}
	trendMap := trend.Data
	if trendMap == nil {
		trendMap = map[string]int64{}
	}

	payload := DashboardInitPayload{
		Dashboard: overview.Data,
		Users:     users,
		Libraries: libs,
		TopUsers:  topList,
		Trend:     trendMap,
	}
	quality.good = len(quality.errors) == 0 && len(quality.warnings) == 0 && !payloadIsAllZero(payload)
	return payload, quality
}

func payloadIsAllZero(p DashboardInitPayload) bool {
	return p.Dashboard.TotalPlays == 0 && p.Dashboard.ActiveUsers == 0 && p.Dashboard.TotalDuration == 0 &&
		p.Dashboard.Library.Movie == 0 && p.Dashboard.Library.Series == 0 && p.Dashboard.Library.Episode == 0 &&
		len(p.Users) == 0 && len(p.Libraries) == 0
}

// WarmDashboard builds and caches the first-screen payload in the background so
// the first dashboard visit after a restart does not wait for every upstream call.
func (s *Service) WarmDashboard(ctx context.Context) {
	if s == nil {
		return
	}
	payload, quality := s.buildDashboardInit(ctx, true)
	if payloadIsAllZero(payload) {
		return
	}
	s.initMu.Lock()
	s.initPayload = &payload
	s.initCachedAt = s.now().UTC()
	if quality.good {
		s.initExpiresAt = s.now().UTC().Add(initHardTTL)
		s.initGood = true
		s.initGoodPayload = &payload
		s.initGoodAt = s.now().UTC()
	} else {
		s.initExpiresAt = s.now().UTC().Add(initSoftTTL)
		s.initGood = false
	}
	s.initMu.Unlock()
}

func (s *Service) handlePreloadStatus(w http.ResponseWriter, r *http.Request) {
	s.initMu.RLock()
	cached := s.initPayload
	cachedAt := s.initCachedAt
	cachedGood := s.initGood
	s.initMu.RUnlock()

	isCached := cached != nil
	age := 0.0
	libCount := 0
	userCount := 0
	if isCached {
		age = round2(s.now().UTC().Sub(cachedAt).Seconds())
		if age < 0 {
			age = 0
		}
		libCount = len(cached.Libraries)
		userCount = len(cached.Users)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data": map[string]any{
			"cached":          isCached,
			"cache_age":       age,
			"cache_ttl":       int(initHardTTL.Seconds()),
			"soft_ttl":        int(initSoftTTL.Seconds()),
			"libraries_count": libCount,
			"users_count":     userCount,
			"healthy":         cachedGood,
		},
	})
}

func (s *Service) handleLiveSessions(w http.ResponseWriter, r *http.Request) {
	out := []LegacyLiveSession{}
	if s.emby != nil {
		sessions, err := s.emby.GetActiveSessions(r.Context())
		if err == nil {
			var userDir map[string]string
			for _, sess := range sessions {
				imgID := sess.PrimaryImageItemID
				if imgID == "" {
					imgID = sess.SeriesID
				}
				if imgID == "" {
					imgID = sess.ParentID
				}
				if imgID == "" {
					imgID = sess.ItemID
				}
				userName := strings.TrimSpace(sess.UserName)
				if userName == "" || strings.EqualFold(userName, strings.TrimSpace(sess.UserID)) {
					if userDir == nil {
						userDir = s.embyUserDirectory(r.Context())
					}
					userName = displayUserName(sess.UserID, sess.UserName, userDir, "未知用户")
				}
				itemURL := ""
				if s.itemLinker != nil && isCurrentServerItemID(imgID) {
					itemURL = s.itemLinker.BuildItemURL(imgID, sess.ItemType)
				}
				out = append(out, LegacyLiveSession{
					ID:         sess.SessionID,
					UserID:     sess.UserID,
					UserName:   userName,
					Client:     sess.Client,
					DeviceName: sess.DeviceName,
					ItemID:     sess.ItemID,
					NowPlayingItem: LegacyNowPlayingItem{
						ID:                 sess.ItemID,
						Name:               sess.ItemName,
						SeriesName:         sess.SeriesName,
						Type:               sess.ItemType,
						PrimaryImageItemID: imgID,
						SeriesID:           sess.SeriesID,
						ParentID:           sess.ParentID,
						RunTimeTicks:       sess.RunTimeTicks,
					},
					PlayState: LegacyPlayState{
						PositionTicks: sess.PositionTicks,
						IsPaused:      sess.IsPaused,
						PlayMethod:    sess.PlaybackMethod,
					},
					ItemUrl: itemURL,
				})
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data":   out,
	})
}

func (s *Service) handleSystemMonitor(w http.ResponseWriter, r *http.Request) {
	metrics := ReadSystemMonitor()
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data":   metrics,
	})
}

func (s *Service) handleTrend(w http.ResponseWriter, r *http.Request) {
	days := parseIntParam(r, "days", 0)
	if days <= 0 {
		switch strings.ToLower(strings.TrimSpace(r.URL.Query().Get("dimension"))) {
		case "week":
			days = 84
		case "month":
			days = 365
		case "day":
			days = 30
		default:
			days = 7
		}
	}
	resp, err := s.GetTrend(r.Context(), days, parseRefreshParam(r))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"status": "error", "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Service) handleTopMovies(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	period := strings.TrimSpace(q.Get("period"))
	force := parseRefreshParam(r)
	excludeR18 := parseBoolQueryParam(q.Get("exclude_r18"))

	// Content-ranking contract (templates/content.html): user_id, category,
	// period (today/week/month/quarter/year[/all] and previous_* variants),
	// sort_by (count|time), exclude_types (CSV of Emby item types), and exclude_r18.
	if period != "" || excludeR18 {
		defaultLim := contentRankingLimit
		if period == "" {
			defaultLim = defaultRankingLimit
		}
		f := TopItemsFilter{
			Limit:      defaultLim,
			ExcludeR18: excludeR18,
		}
		if period != "" {
			if start, end, days, ok := resolveRankingPeriod(period, s.now()); ok {
				f.Start, f.End, f.Days = start, end, days
			} else {
				f.Days = parseIntParam(r, "days", 30)
			}
		} else if strings.TrimSpace(q.Get("days")) != "" {
			d := clampInt(parseIntParam(r, "days", 30), 30, 1, maxTrendDays)
			f.Days = d
			f.Start = s.now().UTC().AddDate(0, 0, -d)
		} else {
			f.Days = 30
		}
		if uid := strings.TrimSpace(q.Get("user_id")); uid != "" && !strings.EqualFold(uid, "all") {
			f.UserID = uid
		}
		if cat := strings.TrimSpace(q.Get("category")); cat != "" && !strings.EqualFold(cat, "all") {
			f.ItemTypes = []string{cat}
		}
		f.SortByTime = strings.EqualFold(strings.TrimSpace(q.Get("sort_by")), "time")
		if ex := strings.TrimSpace(q.Get("exclude_types")); ex != "" {
			for _, part := range strings.Split(ex, ",") {
				if part = strings.TrimSpace(part); part != "" {
					f.ExcludeTypes = append(f.ExcludeTypes, part)
				}
			}
		}
		if explicit := parseIntParam(r, "limit", 0); explicit > 0 {
			f.Limit = explicit
		}
		resp, err := s.GetTopMoviesFiltered(r.Context(), f, force)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"status": "error", "error": err.Error()})
			return
		}
		if period != "" {
			resp.Period = period
		}
		writeJSON(w, http.StatusOK, resp)
		return
	}

	days := parseIntParam(r, "days", 30)
	limit := parseIntParam(r, "limit", defaultRankingLimit)
	resp, err := s.GetTopMovies(r.Context(), days, limit, force)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"status": "error", "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Service) handleTopUsers(w http.ResponseWriter, r *http.Request) {
	days := parseIntParam(r, "days", 0)
	if days <= 0 {
		switch strings.ToLower(strings.TrimSpace(r.URL.Query().Get("period"))) {
		case "day":
			days = 1
		case "week":
			days = 7
		case "month":
			days = 30
		case "year", "all":
			days = 365
		default:
			days = 30
		}
	}
	limit := parseIntParam(r, "limit", defaultRankingLimit)
	resp, err := s.GetTopUsers(r.Context(), days, limit, parseRefreshParam(r))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"status": "error", "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Service) handleClients(w http.ResponseWriter, r *http.Request) {
	days := parseIntParam(r, "days", 30)
	limit := parseIntParam(r, "limit", defaultRankingLimit)
	resp, err := s.GetClients(r.Context(), days, limit, parseRefreshParam(r))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"status": "error", "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Service) handleRecentHistory(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit := parseIntParam(r, "limit", 0)
	if strings.TrimSpace(q.Get("limit")) == "" {
		limit = parseIntParam(r, "page_size", defaultHistoryLimit)
	}
	if limit < 1 {
		limit = defaultHistoryLimit
	}
	if limit > maxHistoryLimit {
		limit = maxHistoryLimit
	}
	page := parseIntParam(r, "page", 0)
	offset := parseIntParam(r, "offset", 0)
	if page < 1 {
		if offset > 0 && limit > 0 {
			page = offset/limit + 1
		} else {
			page = 1
		}
	} else {
		offset = (page - 1) * limit
	}
	userID := strings.TrimSpace(q.Get("user_id"))
	if strings.EqualFold(userID, "all") {
		userID = ""
	}
	if s.principalResolver != nil {
		callerID, isAdmin := s.principalResolver(r)
		if !isAdmin {
			// Defense in depth: non-admin callers may never read another user's history.
			userID = strings.TrimSpace(callerID)
			if userID == "" {
				writeJSON(w, http.StatusForbidden, map[string]any{
					"status": "error",
					"error":  "forbidden",
				})
				return
			}
		}
	}
	search := strings.TrimSpace(q.Get("keyword"))
	if search == "" {
		search = strings.TrimSpace(q.Get("search"))
	}
	if search == "" {
		search = strings.TrimSpace(q.Get("q"))
	}
	resp, err := s.GetRecentHistory(r.Context(), limit, offset, userID, search)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"status": "error", "error": err.Error()})
		return
	}
	totalPages := 1
	if resp.Total > 0 && limit > 0 {
		totalPages = (resp.Total + limit - 1) / limit
	}
	legacyRows := make([]map[string]any, 0, len(resp.Items))
	for _, item := range resp.Items {
		legacyRows = append(legacyRows, legacyHistoryRow(item))
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data":   legacyRows,
		"pagination": map[string]any{
			"page":        page,
			"limit":       limit,
			"total":       resp.Total,
			"total_pages": totalPages,
		},
		// Keep Go-native fields for existing callers and contract tests.
		"items":        resp.Items,
		"total":        resp.Total,
		"limit":        limit,
		"offset":       offset,
		"generated_at": resp.GeneratedAt,
	})
}

func legacyHistoryRow(item PlaybackHistoryItem) map[string]any {
	duration := item.PlayDuration
	var durationStr string
	switch {
	case duration < 60:
		durationStr = fmt.Sprintf("%d秒", duration)
	case duration < 3600:
		durationStr = fmt.Sprintf("%d分钟", int64(math.Round(float64(duration)/60.0)))
	default:
		durationStr = fmt.Sprintf("%.1f小时", math.Round(float64(duration)/360.0)/10.0)
	}
	dateStr := strings.ReplaceAll(strings.TrimSpace(item.DateCreated), "T", " ")
	if len(dateStr) >= 16 {
		dateStr = dateStr[:16]
	}
	return map[string]any{
		"DateCreated":    item.DateCreated,
		"DateStr":        dateStr,
		"UserId":         item.UserID,
		"UserName":       item.UserName,
		"ItemId":         item.ItemID,
		"ItemName":       item.ItemName,
		"ItemType":       item.ItemType,
		"PlayDuration":   item.PlayDuration,
		"DurationStr":    durationStr,
		"ClientName":     item.Client,
		"DeviceName":     item.DeviceName,
		"RemoteEndPoint": item.RemoteEndPoint,
		"IP":             legacyHistoryIP(item.RemoteEndPoint),
		"Location":       "",
		"ISP":            "",
		"LocationStr":    "-",
		"PlaybackMethod": item.PlaybackMethod,
	}
}

func legacyHistoryIP(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if idx := strings.Index(raw, ","); idx >= 0 {
		raw = strings.TrimSpace(raw[:idx])
	}
	if host, _, err := net.SplitHostPort(raw); err == nil {
		return strings.Trim(host, "[]")
	}
	if strings.Count(raw, ":") == 1 {
		parts := strings.SplitN(raw, ":", 2)
		if parts[1] != "" && strings.Trim(parts[1], "0123456789") == "" {
			return parts[0]
		}
	}
	return raw
}

func (s *Service) handleGetLayout(w http.ResponseWriter, r *http.Request) {
	userID := s.resolveLayoutUserID(r)
	device := strings.TrimSpace(r.URL.Query().Get("device"))
	layout, err := s.GetDashboardLayout(r.Context(), userID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"status": "error", "error": err.Error()})
		return
	}
	storageKey := userID
	if device != "" {
		storageKey = userID + "_" + device
	}
	dataObj := map[string]any{}
	if rs, ok := s.layouts.(RawLayoutStore); ok {
		if raw, found, rErr := rs.GetRawLayout(r.Context(), storageKey); rErr == nil && found && raw != nil {
			dataObj = raw
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data":   dataObj,
		"layout": layout,
	})
}

func (s *Service) handleSaveLayout(w http.ResponseWriter, r *http.Request) {
	limited := io.LimitReader(r.Body, maxLayoutPayloadBytes+1)
	raw, err := io.ReadAll(limited)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "error": "failed to read request body"})
		return
	}
	if len(raw) > maxLayoutPayloadBytes {
		writeJSON(w, http.StatusRequestEntityTooLarge, map[string]any{"status": "error", "error": "layout payload too large"})
		return
	}

	var rawMap map[string]any
	if err := json.Unmarshal(raw, &rawMap); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "error": "invalid layout json"})
		return
	}
	if rawMap == nil {
		rawMap = map[string]any{}
	}

	userID := s.resolveLayoutUserID(r)
	device := strings.TrimSpace(r.URL.Query().Get("device"))

	// Detect Go structured DashboardLayout payload (contains "cards" or wrapped "layout.cards").
	_, hasCards := rawMap["cards"]
	_, hasWrappedLayout := rawMap["layout"]
	if hasCards || hasWrappedLayout {
		var layout DashboardLayout
		if err := json.Unmarshal(raw, &layout); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "error": "invalid layout json"})
			return
		}
		if len(layout.Cards) == 0 && hasWrappedLayout {
			var wrapper struct {
				Layout DashboardLayout `json:"layout"`
			}
			if err := json.Unmarshal(raw, &wrapper); err == nil && len(wrapper.Layout.Cards) > 0 {
				layout = wrapper.Layout
			}
		}
		if s.principalResolver == nil && s.userIDResolver == nil && layout.UserID != "" && userID == defaultDashboardUserID {
			userID = layout.UserID
		}
		saved, err := s.SaveDashboardLayout(r.Context(), userID, layout)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"status":  "success",
			"message": "布局已保存",
			"data":    saved,
			"layout":  saved,
		})
		return
	}

	// Legacy frontend layout JSON ({} on reset or {order, sizes, visible, manualHeights}) stored per user+device.
	storageKey := userID
	if device != "" {
		storageKey = userID + "_" + device
	}
	if rs, ok := s.layouts.(RawLayoutStore); ok {
		if err := rs.SaveRawLayout(r.Context(), storageKey, rawMap); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"status": "error", "message": "保存布局失败，请稍后重试"})
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"message": "布局已保存",
		"data":    rawMap,
	})
}

func fillMissingTrendDays(now time.Time, days int, raw []TrendPoint) []TrendPoint {
	byDate := make(map[string]TrendPoint, len(raw))
	for _, pt := range raw {
		if pt.DurationHours == 0 && pt.DurationSeconds > 0 {
			pt.DurationHours = round2(float64(pt.DurationSeconds) / 3600.0)
		}
		byDate[pt.Date] = pt
	}
	start := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC).AddDate(0, 0, -(days - 1))
	out := make([]TrendPoint, 0, days)
	for i := 0; i < days; i++ {
		dayStr := start.AddDate(0, 0, i).Format("2006-01-02")
		if pt, ok := byDate[dayStr]; ok {
			out = append(out, pt)
		} else {
			out = append(out, TrendPoint{Date: dayStr})
		}
	}
	return out
}

func normalizePlaybackTotals(t PlaybackTotals) PlaybackTotals {
	if t.DurationHours == 0 && t.DurationSeconds > 0 {
		t.DurationHours = round2(float64(t.DurationSeconds) / 3600.0)
	}
	return t
}

func parseRefreshParam(r *http.Request) bool {
	return parseBoolQueryParam(r.URL.Query().Get("refresh"))
}

func parseBoolQueryParam(raw string) bool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

func parseIntParam(r *http.Request, name string, fallback int) int {
	raw := strings.TrimSpace(r.URL.Query().Get(name))
	if raw == "" {
		return fallback
	}
	v, err := strconv.Atoi(raw)
	if err != nil {
		return fallback
	}
	return v
}

func clampInt(val, def, minVal, maxVal int) int {
	if val <= 0 {
		val = def
	}
	if val < minVal {
		return minVal
	}
	if val > maxVal {
		return maxVal
	}
	return val
}

func normalizeUserID(userID string) string {
	uid := strings.TrimSpace(userID)
	if uid == "" {
		return defaultDashboardUserID
	}
	return uid
}

func (s *Service) resolveLayoutUserID(r *http.Request) string {
	if s != nil && s.principalResolver != nil {
		if resolved, _ := s.principalResolver(r); strings.TrimSpace(resolved) != "" {
			return strings.TrimSpace(resolved)
		}
		return defaultDashboardUserID
	}
	if s != nil && s.userIDResolver != nil {
		if resolved := strings.TrimSpace(s.userIDResolver(r)); resolved != "" {
			return resolved
		}
		return defaultDashboardUserID
	}
	if q := strings.TrimSpace(r.URL.Query().Get("user_id")); q != "" {
		return q
	}
	if h := strings.TrimSpace(r.Header.Get("X-MediaHub-User-ID")); h != "" {
		return h
	}
	return defaultDashboardUserID
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
