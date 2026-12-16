package analytics

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
)

const (
	defaultCacheTTL        = 30 * time.Second
	defaultRecentLimit     = 12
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
}

// NewService constructs an analytics domain Service.
// Zero-argument invocation remains valid for lightweight/skeleton initialization.
func NewService(opts ...Option) *Service {
	s := &Service{
		cacheTTL: defaultCacheTTL,
		now:      func() time.Time { return time.Now().UTC() },
		version:  "2.0.0",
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

// cachedRecentlyAdded shares one Emby recently-added query across dashboard widgets.
// The home page calls latest, recent_added and dashboard/init at the same time; without
// this cache each request independently re-queries Emby and competes for the same
// upstream bandwidth, especially over the public FRP link.
func (s *Service) cachedRecentlyAdded(ctx context.Context) ([]RecentMediaItem, error) {
	if s.emby == nil {
		return nil, nil
	}
	const fetchLimit = 300
	s.recentMu.Lock()
	defer s.recentMu.Unlock()
	now := s.now()
	if !s.recentFetchedAt.IsZero() && now.Sub(s.recentFetchedAt) < defaultCacheTTL {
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

		if counts, err := s.emby.GetLibraryCounts(ctx); err != nil {
			warnings = append(warnings, "library_counts: "+err.Error())
		} else {
			if counts.Libraries == nil {
				counts.Libraries = []LibraryInfo{}
			}
			if counts.TotalItems == 0 {
				counts.TotalItems = counts.Movies + counts.Series + counts.Episodes
			}
			lib = counts
		}

		if userCount, err := s.emby.GetUserCount(ctx); err != nil {
			warnings = append(warnings, "user_count: "+err.Error())
		} else {
			ops.TotalUsers = userCount
		}

		if sessions, err := s.emby.GetActiveSessions(ctx); err != nil {
			warnings = append(warnings, "active_sessions: "+err.Error())
		} else if sessions != nil {
			ops.ActiveSessions = sessions
			ops.ActiveSessionCount = len(sessions)
		}

		if items, err := s.cachedRecentlyAdded(ctx); err != nil {
			warnings = append(warnings, "recent_added: "+err.Error())
		} else if items != nil {
			if len(items) > defaultRecentLimit {
				items = items[:defaultRecentLimit]
			}
			recent = items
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

// GetTopUsers returns ranked most-active Emby users.
func (s *Service) GetTopUsers(ctx context.Context, days int, limit int, forceRefresh bool) (TopUsersResponse, error) {
	days = clampInt(days, 30, 1, maxTrendDays)
	limit = clampInt(limit, defaultRankingLimit, 1, maxRankingLimit)
	key := fmt.Sprintf("top_users:%d:%d", days, limit)
	raw, hit, err := s.cache.GetOrLoad(ctx, key, forceRefresh, func(loadCtx context.Context) (any, error) {
		users := []TopUserStat{}
		if s.playback != nil {
			res, err := s.playback.GetTopUsers(loadCtx, days, limit)
			if err != nil {
				return nil, err
			}
			if res != nil {
				for i := range res {
					if res[i].DurationHours == 0 && res[i].DurationSeconds > 0 {
						res[i].DurationHours = round2(float64(res[i].DurationSeconds) / 3600.0)
					}
				}
				users = res
			}
		}
		legacyUsers := make([]LegacyTopUser, 0, len(users))
		for _, u := range users {
			name := strings.TrimSpace(u.UserName)
			if name == "" {
				name = "User " + u.UserID
			}
			legacyUsers = append(legacyUsers, LegacyTopUser{
				UserID:    u.UserID,
				UserName:  name,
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
		res, count, err := s.playback.GetRecentHistory(ctx, limit, offset, userID, search)
		if err != nil {
			return HistoryResponse{}, err
		}
		if res != nil {
			items = res
		}
		total = count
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
	if quality.good {
		return payload, quality
	}
	// One immediate retry bypasses caches for transient Emby/playback failures.
	retryPayload, retryQuality := s.buildDashboardInitOnce(ctx, true)
	if retryQuality.good || payloadIsAllZero(payload) && !payloadIsAllZero(retryPayload) {
		return retryPayload, retryQuality
	}
	return payload, quality
}

func (s *Service) buildDashboardInitOnce(ctx context.Context, force bool) (DashboardInitPayload, initBuildQuality) {
	quality := initBuildQuality{}
	overview, overviewErr := s.GetOverview(ctx, force)
	if overviewErr != nil {
		quality.errors = append(quality.errors, "overview: "+overviewErr.Error())
	}
	quality.warnings = append(quality.warnings, overview.System.Warnings...)

	topUsers, topErr := s.GetTopUsers(ctx, 365, defaultRankingLimit, force)
	if topErr != nil {
		quality.errors = append(quality.errors, "top_users: "+topErr.Error())
	}
	trend, trendErr := s.GetTrend(ctx, 30, force)
	if trendErr != nil {
		quality.errors = append(quality.errors, "trend: "+trendErr.Error())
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

	users := []EmbyUserBrief{}
	if up, ok := s.emby.(EmbyUsersProvider); ok && up != nil {
		fetched, err := up.GetUsers(ctx)
		if err != nil {
			quality.errors = append(quality.errors, "emby_users: "+err.Error())
		} else if fetched != nil {
			users = fetched
		}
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
				out = append(out, LegacyLiveSession{
					ID:         sess.SessionID,
					UserID:     sess.UserID,
					UserName:   sess.UserName,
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
	days := parseIntParam(r, "days", 30)
	limit := parseIntParam(r, "limit", defaultRankingLimit)
	resp, err := s.GetTopMovies(r.Context(), days, limit, parseRefreshParam(r))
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
	limit := parseIntParam(r, "limit", defaultHistoryLimit)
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
	v := strings.TrimSpace(strings.ToLower(r.URL.Query().Get("refresh")))
	return v == "1" || v == "true" || v == "yes"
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
