package sysops

import (
	"context"
	"database/sql"
)

// EmbyUserPolicy mirrors Emby user policy flags relevant to sysops governance.
type EmbyUserPolicy struct {
	IsAdministrator          bool     `json:"IsAdministrator"`
	IsHidden                 bool     `json:"IsHidden"`
	IsDisabled               bool     `json:"IsDisabled"`
	EnableAllFolders         bool     `json:"EnableAllFolders"`
	EnabledFolders           []string `json:"EnabledFolders"`
	EnableContentDownloading bool     `json:"EnableContentDownloading"`
	SimultaneousStreamLimit  int      `json:"SimultaneousStreamLimit"`
}

// EmbyUser describes an Emby user returned by an Emby gateway adapter.
type EmbyUser struct {
	ID               string         `json:"id"`
	Name             string         `json:"name"`
	LastLoginDate    string         `json:"last_login_date,omitempty"`
	LastActivityDate string         `json:"last_activity_date,omitempty"`
	Policy           EmbyUserPolicy `json:"policy"`
}

// EmbySession describes an active Emby session returned by an Emby gateway adapter.
type EmbySession struct {
	SessionID      string `json:"session_id"`
	UserID         string `json:"user_id"`
	UserName       string `json:"user_name"`
	Client         string `json:"client"`
	DeviceID       string `json:"device_id"`
	DeviceName     string `json:"device_name"`
	RemoteEndPoint string `json:"remote_end_point"`
	IsPlaying      bool   `json:"is_playing"`
	ItemID         string `json:"item_id,omitempty"`
	ItemName       string `json:"item_name,omitempty"`
	IsPaused       bool   `json:"is_paused,omitempty"`
}

// EmbyMediaStream describes a media stream returned by an Emby media adapter.
type EmbyMediaStream struct {
	Type         string `json:"type"`
	Codec        string `json:"codec"`
	Language     string `json:"language,omitempty"`
	DisplayTitle string `json:"display_title,omitempty"`
	Width        int    `json:"width,omitempty"`
	Height       int    `json:"height,omitempty"`
	BitRate      int64  `json:"bitrate,omitempty"`
	VideoRange   string `json:"video_range,omitempty"`
}

// EmbyMediaItem describes an Emby library item for quality insight fallback aggregation.
type EmbyMediaItem struct {
	ID          string            `json:"id"`
	Name        string            `json:"name"`
	Type        string            `json:"type"`
	TMDBID      int64             `json:"tmdb_id,omitempty"`
	LibraryName string            `json:"library_name,omitempty"`
	Path        string            `json:"path,omitempty"`
	SizeBytes   int64             `json:"size_bytes,omitempty"`
	Bitrate     int64             `json:"bitrate,omitempty"`
	Overview    string            `json:"overview,omitempty"`
	Year        int               `json:"year,omitempty"`
	SeriesID    string            `json:"series_id,omitempty"`
	ImageTag    string            `json:"image_tag,omitempty"`
	Streams     []EmbyMediaStream `json:"streams,omitempty"`
}

// EmbyProvider decouples sysops from concrete Emby HTTP gateway implementations.
type EmbyProvider interface {
	Configured() bool
	GetActiveSessions(ctx context.Context) ([]EmbySession, error)
	ListUsers(ctx context.Context) ([]EmbyUser, error)
	GetUserByID(ctx context.Context, userID string) (*EmbyUser, error)
	SetUserDisabled(ctx context.Context, userID string, disabled bool) error
	UpdateUserPolicy(ctx context.Context, userID string, policy EmbyUserPolicy) error
	ListMediaItems(ctx context.Context, limit int) ([]EmbyMediaItem, error)
	SearchMediaItems(ctx context.Context, query string, limit int) ([]EmbyMediaItem, error)
}

// EmbyLibraryInfo describes one configured library on the media server.
type EmbyLibraryInfo struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	CollectionType string `json:"collection_type,omitempty"`
	IsAdult        bool   `json:"is_adult"`
}

// EmbyLibraryCatalogProvider is an optional capability on EmbyProvider for
// returning authoritative media libraries (including FBZ isAdult flags).
type EmbyLibraryCatalogProvider interface {
	ListLibraries(ctx context.Context) ([]EmbyLibraryInfo, error)
}

// PlaybackSummary represents minimal playback context sysops may inspect without coupling to platform/playback.
type PlaybackSummary struct {
	TotalPlays           int64 `json:"total_plays"`
	TotalDurationSeconds int64 `json:"total_duration_seconds"`
	UniqueUsers          int64 `json:"unique_users"`
}

// PlaybackProvider abstracts read-only playback summary lookups.
type PlaybackProvider interface {
	Summary(ctx context.Context, days int) (PlaybackSummary, error)
}

// DBHandle wraps a single SQLite database's reader, writer, and filesystem path.
type DBHandle struct {
	Name   string
	Path   string
	Reader *sql.DB
	Writer *sql.DB
}

// DBManagerProvider decouples sysops DB tools from concrete platform/db.Manager.
type DBManagerProvider interface {
	MediaHubDB() DBHandle
	TelemetryDB() DBHandle
}

// DBRestoreHook allows a caller (such as a live db.Manager owner) to execute an
// atomic close-replace-reopen restore after sysops has validated the backup file,
// confirmation flag, and DryRun guard.
type DBRestoreHook func(ctx context.Context, dbName, validatedBackupPath, targetPath string) error
