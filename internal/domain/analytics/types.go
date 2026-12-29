package analytics

import (
	"context"
	"time"
)

// DomainName identifies the playback reporting & dashboard analytics domain.
const DomainName = "analytics"

// EmbyProvider abstracts Emby media server queries so analytics remains decoupled
// from concrete HTTP gateway implementations.
type EmbyProvider interface {
	GetLibraryCounts(ctx context.Context) (LibraryCounts, error)
	GetUserCount(ctx context.Context) (int, error)
	GetActiveSessions(ctx context.Context) ([]ActiveSession, error)
	GetRecentlyAdded(ctx context.Context, limit int) ([]RecentMediaItem, error)
	Ping(ctx context.Context) error
}

// PlaybackReader abstracts read-only queries against playback-reporting.snapshot.db / playback.db.
type PlaybackReader interface {
	GetPlaybackTotals(ctx context.Context, since time.Time) (PlaybackTotals, error)
	GetPlaybackTrend(ctx context.Context, days int) ([]TrendPoint, error)
	GetTopMovies(ctx context.Context, days int, limit int) ([]TopItemStat, error)
	GetTopUsers(ctx context.Context, days int, limit int) ([]TopUserStat, error)
	GetClientStats(ctx context.Context, days int, limit int) ([]ClientStat, error)
	GetRecentHistory(ctx context.Context, limit int, offset int, userID string, search string) ([]PlaybackHistoryItem, int, error)
}

// LayoutStore persists per-user dashboard card layouts.
type LayoutStore interface {
	GetLayout(ctx context.Context, userID string) (DashboardLayout, bool, error)
	SaveLayout(ctx context.Context, userID string, layout DashboardLayout) error
}

// EmbyUserBrief holds minimal Emby user metadata for dashboard dropdowns & init aggregation.
type EmbyUserBrief struct {
	ID   string `json:"Id"`
	Name string `json:"Name"`
}

// EmbyUsersProvider is an optional interface implemented by EmbyProvider adapters
// that can return the list of Emby users for /api/dashboard/init.
type EmbyUsersProvider interface {
	GetUsers(ctx context.Context) ([]EmbyUserBrief, error)
}

// LibraryListProvider returns ordered library metadata without recursive item counts.
type LibraryListProvider interface {
	GetLibraries(ctx context.Context) ([]LibraryInfo, error)
}

// ItemPosterInfo describes the best poster source and series identity for a recent playback item.
type ItemPosterInfo struct {
	PosterItemID string
	ImageTag     string
	SeriesID     string
	SeriesName   string
	ItemType     string
}

// RecentPosterResolver is an optional EmbyProvider capability that maps recent
// playback item IDs to the poster item and image tag to display in cards.
// Episodes resolve to their series poster so 16:9 stills are not cropped into
// 2:3 portrait cards.
type RecentPosterResolver interface {
	ResolveRecentPosters(ctx context.Context, itemIDs []string) (map[string]ItemPosterInfo, error)
}

// LegacyItemRow is one playback row whose item identifier predates the current
// media server (e.g. old-Emby numeric IDs stored while MediaHub still sourced
// playback from Emby before the FBZ switch).
type LegacyItemRow struct {
	ItemID   string
	ItemName string
	ItemType string
}

// LegacyItemResolution is the resolved current-server identity for one legacy
// playback row. Mapped=false means no current item could be found; callers must
// then degrade safely (no dead jump link, placeholder poster).
type LegacyItemResolution struct {
	LegacyID   string // the legacy identifier that was resolved (map key)
	ItemID     string // current server item ID (series ID for legacy episodes); "" when unmapped
	ItemType   string // current item type (Series for legacy episodes mapped to their series)
	SeriesID   string // series ID when the legacy row was an episode
	SeriesName string // resolved series title (best effort)
	Mapped     bool
}

// LegacyItemResolver is an optional EmbyProvider capability that maps legacy
// playback identifiers to current server items by title search (FBZ items are
// UUID-keyed, so old numeric IDs can never resolve by ID alone).
type LegacyItemResolver interface {
	ResolveLegacyItems(ctx context.Context, rows []LegacyItemRow) (map[string]LegacyItemResolution, error)
}

// ItemLinkBuilder is an optional capability (injected via WithItemLinkBuilder)
// that turns a current-server item ID into the absolute web URL the dashboard
// cards should open. Implemented by web.ItemURLBuilder.
type ItemLinkBuilder interface {
	BuildItemURL(itemID, itemType string) string
}

// RawLayoutStore is an optional interface implemented by LayoutStore adapters
// to persist free-form legacy frontend layout JSON (per user+device).
type RawLayoutStore interface {
	GetRawLayout(ctx context.Context, key string) (map[string]any, bool, error)
	SaveRawLayout(ctx context.Context, key string, data map[string]any) error
}

// LibraryCounts summarizes Emby media library inventory.
type LibraryCounts struct {
	Movies     int           `json:"movies"`
	Series     int           `json:"series"`
	Episodes   int           `json:"episodes"`
	TotalItems int           `json:"total_items"`
	Libraries  []LibraryInfo `json:"libraries"`
}

// LibraryInfo describes a single Emby library collection.
type LibraryInfo struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Type      string `json:"type"`
	ItemCount int    `json:"item_count"`
}

// ActiveSession represents a live Emby playback session.
type ActiveSession struct {
	SessionID          string `json:"session_id"`
	UserID             string `json:"user_id"`
	UserName           string `json:"user_name"`
	Client             string `json:"client"`
	DeviceName         string `json:"device_name"`
	ItemID             string `json:"item_id,omitempty"`
	ItemName           string `json:"item_name,omitempty"`
	ItemType           string `json:"item_type,omitempty"`
	SeriesName         string `json:"series_name,omitempty"`
	SeriesID           string `json:"series_id,omitempty"`
	ParentID           string `json:"parent_id,omitempty"`
	PrimaryImageItemID string `json:"primary_image_item_id,omitempty"`
	RunTimeTicks       int64  `json:"run_time_ticks,omitempty"`
	PositionTicks      int64  `json:"position_ticks,omitempty"`
	PlaybackMethod     string `json:"playback_method,omitempty"`
	IsPaused           bool   `json:"is_paused"`
	RemoteAddress      string `json:"remote_address,omitempty"`
}

// LegacyNowPlayingItem matches the Emby /Sessions NowPlayingItem shape expected by layout.html & widgets.js.
type LegacyNowPlayingItem struct {
	ID                 string `json:"Id"`
	Name               string `json:"Name"`
	SeriesName         string `json:"SeriesName,omitempty"`
	Type               string `json:"Type"`
	PrimaryImageItemID string `json:"PrimaryImageItemId,omitempty"`
	SeriesID           string `json:"SeriesId,omitempty"`
	ParentID           string `json:"ParentId,omitempty"`
	RunTimeTicks       int64  `json:"RunTimeTicks"`
}

// LegacyPlayState matches the Emby /Sessions PlayState shape expected by layout.html & widgets.js.
type LegacyPlayState struct {
	PositionTicks int64  `json:"PositionTicks"`
	IsPaused      bool   `json:"IsPaused"`
	PlayMethod    string `json:"PlayMethod,omitempty"`
}

// LegacyLiveSession matches the Emby /Sessions entry expected by /api/stats/live consumers.
type LegacyLiveSession struct {
	ID             string               `json:"Id"`
	UserID         string               `json:"UserId"`
	UserName       string               `json:"UserName"`
	Client         string               `json:"Client"`
	DeviceName     string               `json:"DeviceName"`
	ItemID         string               `json:"ItemId"`
	NowPlayingItem LegacyNowPlayingItem `json:"NowPlayingItem"`
	PlayState      LegacyPlayState      `json:"PlayState"`
	// ItemUrl is the ready-made jump URL for the current media server (FBZ
	// history-mode route or Emby hash route); empty when no link builder is
	// wired or the item ID is not a current-server ID.
	ItemUrl string `json:"ItemUrl,omitempty"`
}

// LegacyLibraryCounts matches the nested dashboard.library object expected by dashboard/init.js & widgets.js.
type LegacyLibraryCounts struct {
	Movie   int `json:"movie"`
	Series  int `json:"series"`
	Episode int `json:"episode"`
}

// LegacyLibraryStatus reports whether library stats are ready or unavailable.
type LegacyLibraryStatus struct {
	State   string `json:"state"`
	Message string `json:"message,omitempty"`
}

// LegacyDashboardData matches the payload returned in /api/stats/dashboard and /api/dashboard/init.
type LegacyDashboardData struct {
	TotalPlays    int                 `json:"total_plays"`
	ActiveUsers   int                 `json:"active_users"`
	TotalDuration int64               `json:"total_duration"`
	Library       LegacyLibraryCounts `json:"library"`
	LibraryStatus LegacyLibraryStatus `json:"library_status"`
}

// LegacyLibraryBrief matches each item in /api/dashboard/init data.libraries.
type LegacyLibraryBrief struct {
	ID             string `json:"Id"`
	Name           string `json:"Name"`
	CollectionType string `json:"CollectionType"`
	ImageTag       string `json:"ImageTag"`
}

// LegacyTopUser matches each item in /api/stats/top_users_list & /api/dashboard/init data.top_users.
type LegacyTopUser struct {
	UserID    string `json:"UserId"`
	UserName  string `json:"UserName"`
	Plays     int    `json:"Plays"`
	TotalTime int64  `json:"TotalTime"`
}

// DashboardInitPayload is the aggregated first-screen payload for /api/dashboard/init.
type DashboardInitPayload struct {
	Dashboard LegacyDashboardData  `json:"dashboard"`
	Users     []EmbyUserBrief      `json:"users"`
	Libraries []LegacyLibraryBrief `json:"libraries"`
	TopUsers  []LegacyTopUser      `json:"top_users"`
	Trend     map[string]int64     `json:"trend"`
}

// RecentMediaItem represents a recently added media entry.
type RecentMediaItem struct {
	ID                    string `json:"id"`
	Name                  string `json:"name"`
	Type                  string `json:"type"`
	SeriesID              string `json:"series_id,omitempty"`
	SeriesName            string `json:"series_name,omitempty"`
	SeasonIndex           int    `json:"season_index,omitempty"`
	EpisodeIndex          int    `json:"episode_index,omitempty"`
	Year                  int    `json:"year,omitempty"`
	DateAdded             string `json:"date_added"`
	Library               string `json:"library,omitempty"`
	ImageTag              string `json:"image_tag,omitempty"`
	SeriesPrimaryImageTag string `json:"series_primary_image_tag,omitempty"`
	Overview              string   `json:"overview,omitempty"`
	TmdbID                string   `json:"tmdb_id,omitempty"`
	IsAdult               bool     `json:"is_adult,omitempty"`
	OfficialRating        string   `json:"official_rating,omitempty"`
	Path                  string   `json:"path,omitempty"`
	LibraryID             string   `json:"library_id,omitempty"`
	Genres                []string `json:"genres,omitempty"`
}

// PlaybackTotals holds aggregated playback metrics over a time window.
type PlaybackTotals struct {
	PlayCount       int     `json:"play_count"`
	DurationSeconds int64   `json:"duration_seconds"`
	DurationHours   float64 `json:"duration_hours"`
	UniqueUsers     int     `json:"unique_users"`
}

// OperationalMetrics summarizes users, live sessions, and multi-window playback stats.
type OperationalMetrics struct {
	TotalUsers         int             `json:"total_users"`
	ActiveSessionCount int             `json:"active_session_count"`
	ActiveSessions     []ActiveSession `json:"active_sessions"`
	Today              PlaybackTotals  `json:"today"`
	Last7Days          PlaybackTotals  `json:"last_7d"`
	Last30Days         PlaybackTotals  `json:"last_30d"`
}

// MemoryStats exposes lightweight Go runtime memory telemetry for the dashboard.
type MemoryStats struct {
	AllocBytes     uint64  `json:"alloc_bytes"`
	AllocMiB       float64 `json:"alloc_mib"`
	HeapInuseBytes uint64  `json:"heap_inuse_bytes"`
	SysBytes       uint64  `json:"sys_bytes"`
	NumGoroutine   int     `json:"num_goroutine"`
}

// SystemHealth reports runtime health and resource status.
type SystemHealth struct {
	Status        string      `json:"status"`
	EmbyHealthy   bool        `json:"emby_healthy"`
	DBHealthy     bool        `json:"db_healthy"`
	Version       string      `json:"version"`
	GoVersion     string      `json:"go_version"`
	UptimeSeconds int64       `json:"uptime_seconds"`
	Memory        MemoryStats `json:"memory"`
	Warnings      []string    `json:"warnings,omitempty"`
}

// OverviewResponse is returned by /api/stats/overview, /api/stats/dashboard, and /api/dashboard/summary.
type OverviewResponse struct {
	Status      string              `json:"status"`
	Data        LegacyDashboardData `json:"data"`
	Library     LibraryCounts       `json:"library"`
	Operations  OperationalMetrics  `json:"operations"`
	RecentAdded []RecentMediaItem   `json:"recent_added"`
	System      SystemHealth        `json:"system"`
	Cached      bool                `json:"cached"`
	GeneratedAt string              `json:"generated_at"`
}

// TrendPoint represents one daily point in playback trend charts.
type TrendPoint struct {
	Date            string  `json:"date"`
	PlayCount       int     `json:"play_count"`
	DurationSeconds int64   `json:"duration_seconds"`
	DurationHours   float64 `json:"duration_hours"`
	UniqueUsers     int     `json:"unique_users"`
}

// TrendResponse is returned by /api/stats/trend.
type TrendResponse struct {
	Status      string           `json:"status"`
	Data        map[string]int64 `json:"data"`
	Days        int              `json:"days"`
	Points      []TrendPoint     `json:"points"`
	Cached      bool             `json:"cached"`
	GeneratedAt string           `json:"generated_at"`
}

// TopItemStat represents a ranked movie/series entry.
type TopItemStat struct {
	ItemID          string  `json:"item_id"`
	ItemName        string  `json:"item_name"`
	ItemType        string  `json:"item_type"`
	PlayCount       int     `json:"play_count"`
	DurationSeconds int64   `json:"duration_seconds"`
	DurationHours   float64 `json:"duration_hours"`
	UniqueUsers     int     `json:"unique_users"`
}

// TopMoviesResponse is returned by /api/stats/top_movies.
//
// Data carries the legacy content-ranking (templates/content.html) contract: a
// top-level "data" array whose items use PascalCase Emby-style field names
// (ItemId/ItemName/PlayCount/TotalTime). Items keeps the original snake_case
// shape for older callers.
type TopMoviesResponse struct {
	Status      string               `json:"status"`
	Data        []LegacyTopMovieItem `json:"data"`
	Days        int                  `json:"days"`
	Period      string               `json:"period,omitempty"`
	Items       []TopItemStat        `json:"items"`
	Cached      bool                 `json:"cached"`
	GeneratedAt string               `json:"generated_at"`
	skipCache   bool
}

// LegacyTopMovieItem matches one row of the legacy content-ranking payload.
type LegacyTopMovieItem struct {
	ItemID         string  `json:"ItemId"`
	PosterID       string  `json:"PosterId,omitempty"`
	ItemName       string  `json:"ItemName"`
	ItemType       string  `json:"ItemType"`
	PlayCount      int     `json:"PlayCount"`
	TotalTime      int64   `json:"TotalTime"`
	TotalTimeHours float64 `json:"TotalTimeHours,omitempty"`
	UniqueUsers    int     `json:"UniqueUsers"`
	LastPlayedAt   string  `json:"LastPlayedAt,omitempty"`
}

// TopItemsFilter describes the filtered ranking query behind
// GET /api/stats/top_movies (content ranking page). Zero Start/End mean
// unbounded; the window is half-open [Start, End).
type TopItemsFilter struct {
	Start        time.Time
	End          time.Time
	UserID       string
	ItemTypes    []string
	ExcludeTypes []string
	SortByTime   bool
	ExcludeR18   bool
	Limit        int
	Days         int // legacy rolling-window fallback when no provider supports filters
}

// FilteredTopItemsProvider is the optional playback capability required by the
// content-ranking filters. Services without it degrade to the days-based path.
type FilteredTopItemsProvider interface {
	GetTopItemsFiltered(ctx context.Context, f TopItemsFilter) ([]TopItemStat, error)
}

// AdultItemFilter classifies candidate ranking items as adult/R18 content in bulk.
// Returned map keys are candidate ItemIDs mapped to true when an item belongs to
// an R18 media library or matches adult metadata rules.
type AdultItemFilter interface {
	FilterAdultItems(ctx context.Context, items []TopItemStat) (map[string]bool, error)
}

// TopUserStat represents a ranked Emby user by playback activity.
type TopUserStat struct {
	UserID          string  `json:"user_id"`
	UserName        string  `json:"user_name"`
	PlayCount       int     `json:"play_count"`
	DurationSeconds int64   `json:"duration_seconds"`
	DurationHours   float64 `json:"duration_hours"`
	LastPlayedAt    string  `json:"last_played_at,omitempty"`
}

// TopUsersResponse is returned by /api/stats/top_users and /api/stats/top_users_list.
type TopUsersResponse struct {
	Status      string          `json:"status"`
	Data        []LegacyTopUser `json:"data"`
	Days        int             `json:"days"`
	Users       []TopUserStat   `json:"users"`
	Cached      bool            `json:"cached"`
	GeneratedAt string          `json:"generated_at"`
}

// ClientStat represents playback distribution by client application.
type ClientStat struct {
	Client          string  `json:"client"`
	PlayCount       int     `json:"play_count"`
	DurationSeconds int64   `json:"duration_seconds"`
	SharePercent    float64 `json:"share_percent"`
}

// ClientsResponse is returned by /api/stats/clients.
type ClientsResponse struct {
	Status      string       `json:"status"`
	Days        int          `json:"days"`
	Clients     []ClientStat `json:"clients"`
	Cached      bool         `json:"cached"`
	GeneratedAt string       `json:"generated_at"`
}

// PlaybackHistoryItem represents one historical playback entry.
type PlaybackHistoryItem struct {
	ID             int64  `json:"id"`
	DateCreated    string `json:"date_created"`
	UserID         string `json:"user_id"`
	UserName       string `json:"user_name"`
	ItemID         string `json:"item_id"`
	ItemName       string `json:"item_name"`
	ItemType       string `json:"item_type"`
	Client         string `json:"client"`
	DeviceName     string `json:"device_name"`
	PlaybackMethod string `json:"playback_method,omitempty"`
	PlayDuration   int64  `json:"play_duration"`
	RemoteEndPoint string `json:"remote_endpoint,omitempty"`
}

// HistoryResponse is returned by /api/history/recent.
type HistoryResponse struct {
	Status      string                `json:"status"`
	Items       []PlaybackHistoryItem `json:"items"`
	Total       int                   `json:"total"`
	Limit       int                   `json:"limit"`
	Offset      int                   `json:"offset"`
	GeneratedAt string                `json:"generated_at"`
}

// LayoutCard defines the grid placement and compact size of a dashboard card.
type LayoutCard struct {
	ID      string `json:"id"`
	Title   string `json:"title,omitempty"`
	X       int    `json:"x"`
	Y       int    `json:"y"`
	W       int    `json:"w"`
	H       int    `json:"h"`
	Visible bool   `json:"visible"`
}

// DashboardLayout represents a user's persisted dashboard grid configuration.
// Default layout uses a 4-column zero-whitespace grid with compact 2x2 cards.
type DashboardLayout struct {
	UserID    string       `json:"user_id,omitempty"`
	Columns   int          `json:"columns"`
	Compact   bool         `json:"compact"`
	ZeroGap   bool         `json:"zero_gap"`
	Cards     []LayoutCard `json:"cards"`
	UpdatedAt string       `json:"updated_at,omitempty"`
}

// DefaultDashboardLayout returns the default 4-column zero-whitespace 2x2 compact card layout.
func DefaultDashboardLayout(userID string) DashboardLayout {
	if userID == "" {
		userID = "default"
	}
	return DashboardLayout{
		UserID:  userID,
		Columns: 4,
		Compact: true,
		ZeroGap: true,
		Cards: []LayoutCard{
			{ID: "library_overview", Title: "媒体库储量", X: 0, Y: 0, W: 2, H: 2, Visible: true},
			{ID: "playback_metrics", Title: "核心运营指标", X: 2, Y: 0, W: 2, H: 2, Visible: true},
			{ID: "playback_trend", Title: "播放趋势", X: 0, Y: 2, W: 2, H: 2, Visible: true},
			{ID: "recent_added", Title: "最近入库", X: 2, Y: 2, W: 2, H: 2, Visible: true},
		},
	}
}
