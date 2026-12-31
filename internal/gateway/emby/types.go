package emby

import (
	"fmt"
	"strings"

	"mediahub-go/internal/platform/logx"
)

// APIError represents a non-2xx HTTP response returned by Emby.
// Sensitive secrets are always redacted from its string representation.
type APIError struct {
	StatusCode int
	Method     string
	Path       string
	Message    string
}

func (e *APIError) Error() string {
	msg := logx.RedactInlineSecrets(strings.TrimSpace(e.Message))
	if len(msg) > 256 {
		msg = msg[:256] + "..."
	}
	if msg == "" {
		return fmt.Sprintf("emby %s %s: status %d", e.Method, e.Path, e.StatusCode)
	}
	return fmt.Sprintf("emby %s %s: status %d: %s", e.Method, e.Path, e.StatusCode, msg)
}

// SystemInfo mirrors key fields returned by GET /System/Info.
type SystemInfo struct {
	ID                         string `json:"Id"`
	ServerName                 string `json:"ServerName"`
	ProductName                string `json:"ProductName"`
	Version                    string `json:"Version"`
	OperatingSystem            string `json:"OperatingSystem"`
	OperatingSystemDisplayName string `json:"OperatingSystemDisplayName"`
	LocalAddress               string `json:"LocalAddress"`
	WanAddress                 string `json:"WanAddress"`
	HasPendingRestart          bool   `json:"HasPendingRestart"`
	IsShuttingDown             bool   `json:"IsShuttingDown"`
	WebSocketPortNumber        int    `json:"WebSocketPortNumber"`
}

// ItemCounts mirrors GET /Items/Counts.
type ItemCounts struct {
	MovieCount      int `json:"MovieCount"`
	SeriesCount     int `json:"SeriesCount"`
	EpisodeCount    int `json:"EpisodeCount"`
	GameCount       int `json:"GameCount"`
	ArtistCount     int `json:"ArtistCount"`
	ProgramCount    int `json:"ProgramCount"`
	GameSystemCount int `json:"GameSystemCount"`
	TrailerCount    int `json:"TrailerCount"`
	SongCount       int `json:"SongCount"`
	AlbumCount      int `json:"AlbumCount"`
	MusicVideoCount int `json:"MusicVideoCount"`
	BoxSetCount     int `json:"BoxSetCount"`
	BookCount       int `json:"BookCount"`
	ItemCount       int `json:"ItemCount"`
}

// VirtualFolder mirrors an entry in GET /Library/VirtualFolders.
type VirtualFolder struct {
	ID             string   `json:"Id,omitempty"`
	Name           string   `json:"Name"`
	ItemID         string   `json:"ItemId"`
	GUID           string   `json:"Guid,omitempty"`
	CollectionType string   `json:"CollectionType"`
	Locations      []string `json:"Locations"`
	RefreshStatus  string   `json:"RefreshStatus"`
	IsAdult        bool     `json:"IsAdult,omitempty"`
}

// UserPolicy holds key Emby user policy flags.
type UserPolicy struct {
	IsAdministrator          bool     `json:"IsAdministrator"`
	IsHidden                 bool     `json:"IsHidden"`
	IsDisabled               bool     `json:"IsDisabled"`
	EnableAllFolders         bool     `json:"EnableAllFolders"`
	EnabledFolders           []string `json:"EnabledFolders"`
	EnableContentDownloading bool     `json:"EnableContentDownloading"`
	SimultaneousStreamLimit  int      `json:"SimultaneousStreamLimit"`
}

// UserConfiguration mirrors the per-user Configuration object returned by
// /Users and /Users/Query. FBZ (and Emby 4.8+) persist the user's home library
// order in Configuration.OrderedViews (a list of virtual-folder item IDs);
// MediaHub uses it to render "我的媒体库" in the owner's chosen order instead of
// the server-default alphabetical order.
type UserConfiguration struct {
	OrderedViews []string `json:"OrderedViews,omitempty"`
}

// User mirrors an Emby user returned by /Users or /Users/{id}.
type User struct {
	ID                    string             `json:"Id"`
	Name                  string             `json:"Name"`
	ServerID              string             `json:"ServerId"`
	HasPassword           bool               `json:"HasPassword"`
	HasConfiguredPassword bool               `json:"HasConfiguredPassword"`
	PrimaryImageTag       string             `json:"PrimaryImageTag"`
	LastLoginDate         string             `json:"LastLoginDate"`
	LastActivityDate      string             `json:"LastActivityDate"`
	Policy                UserPolicy         `json:"Policy"`
	Configuration         *UserConfiguration `json:"Configuration,omitempty"`
}

// PlayedItem is one row of a user's played-items query (newest first).
// FBZ does not expose LastPlayedDate, so Date may be empty.
type PlayedItem struct {
	ID                string `json:"Id"`
	Name              string `json:"Name"`
	Type              string `json:"Type"`
	SeriesID          string `json:"SeriesId"`
	SeriesName        string `json:"SeriesName"`
	ParentIndexNumber int    `json:"ParentIndexNumber"`
	IndexNumber       int    `json:"IndexNumber"`
	ProductionYear    int    `json:"ProductionYear"`
	UserData          struct {
		PlayCount      int    `json:"PlayCount"`
		LastPlayedDate string `json:"LastPlayedDate"`
		Played         bool   `json:"Played"`
	} `json:"UserData"`
}

// HostingProfile is the per-user profile returned by FBZ's admin hosting API.
// telegramUserId is the Telegram chat the user's bot notifications go to.
type HostingProfile struct {
	UserID         string  `json:"userId"`
	Username       string  `json:"username"`
	TelegramUserID *string `json:"telegramUserId"`
	MaxDevices     int     `json:"maxDevices"`
	// ExpiresAt empty/nil means the account never expires (permanent).
	ExpiresAt     *string `json:"expiresAt"`
	RemainingDays *int    `json:"remainingDays"`
}

// AdminUser is one row of FBZ's GET /api/admin/users response. It carries the
// per-user 115 playback account ("仅使用小号播放") that the Emby-compatible
// /Users endpoint does not expose.
type AdminUser struct {
	ID          string `json:"id"`
	Username    string `json:"username"`
	DisplayName string `json:"displayName"`
	RoleName    string `json:"roleName"`
	IsDisabled  bool   `json:"isDisabled"`
	// RequirePersonalCloud115 means the user must bind their own 115 account.
	RequirePersonalCloud115 bool `json:"requirePersonalCloud115"`
	// PreferredCloud115Account* describe the shared playback account chosen for
	// the user; non-nil means the user plays through that 115 account.
	PreferredCloud115AccountID   *string `json:"preferredCloud115AccountId"`
	PreferredCloud115AccountName *string `json:"preferredCloud115AccountName"`
	// Forward-compatible personal 115 fields for future FBZ admin API versions.
	PersonalCloud115Bound       *bool   `json:"personalCloud115Bound,omitempty"`
	HasPersonalCloud115         *bool   `json:"hasPersonalCloud115,omitempty"`
	PersonalCloud115Status      *string `json:"personalCloud115Status,omitempty"`
	PersonalCloud115AccountID   *string `json:"personalCloud115AccountId,omitempty"`
	PersonalCloud115AccountName *string `json:"personalCloud115AccountName,omitempty"`
	PersonalCloud115UserID      *string `json:"personalCloud115UserId,omitempty"`
	PreferredGuangyaAccountID   *string `json:"preferredGuangyaAccountId"`
	PreferredGuangyaAccountName *string `json:"preferredGuangyaAccountName"`
	MaxDevices                   int     `json:"maxDevices"`
	MaxConcurrentStreams         int     `json:"maxConcurrentStreams"`
}

// AdminLibrary is one row of FBZ's GET /api/admin/libraries response, carrying
// the authoritative library name, adult classification, and cloud115 mount info.
type AdminLibrary struct {
	ID                string `json:"id"`
	Name              string `json:"name"`
	LibraryType       string `json:"libraryType,omitempty"`
	CollectionType    string `json:"collectionType,omitempty"`
	IsAdult           bool   `json:"isAdult"`
	IsCloudLibrary    bool   `json:"isCloudLibrary"`
	HasCloudMounts    bool   `json:"hasCloudMounts"`
	CloudImportPolicy string `json:"cloudImportPolicy,omitempty"`
	ItemCount         int    `json:"itemCount,omitempty"`
}

// AuthResult mirrors POST /Users/AuthenticateByName.
// AccessToken must never be logged.
type AuthResult struct {
	User        User         `json:"User"`
	AccessToken string       `json:"AccessToken"`
	ServerID    string       `json:"ServerId"`
	SessionInfo *SessionInfo `json:"SessionInfo,omitempty"`
}

// PlayState holds playback position & state inside an active SessionInfo.
type PlayState struct {
	PositionTicks       int64  `json:"PositionTicks"`
	CanSeek             bool   `json:"CanSeek"`
	IsPaused            bool   `json:"IsPaused"`
	IsMuted             bool   `json:"IsMuted"`
	PlayMethod          string `json:"PlayMethod"`
	MediaSourceID       string `json:"MediaSourceId"`
	AudioStreamIndex    int    `json:"AudioStreamIndex"`
	SubtitleStreamIndex int    `json:"SubtitleStreamIndex"`
}

// TranscodingInfo describes active transcode metadata on a session.
type TranscodingInfo struct {
	AudioCodec           string   `json:"AudioCodec"`
	VideoCodec           string   `json:"VideoCodec"`
	Container            string   `json:"Container"`
	IsVideoDirect        bool     `json:"IsVideoDirect"`
	IsAudioDirect        bool     `json:"IsAudioDirect"`
	Bitrate              int64    `json:"Bitrate"`
	Width                int      `json:"Width"`
	Height               int      `json:"Height"`
	CompletionPercentage float64  `json:"CompletionPercentage"`
	TranscodeReasons     []string `json:"TranscodeReasons"`
}

// SessionInfo mirrors an active session entry returned by GET /Sessions.
type SessionInfo struct {
	ID                    string           `json:"Id"`
	UserID                string           `json:"UserId"`
	UserName              string           `json:"UserName"`
	Client                string           `json:"Client"`
	DeviceID              string           `json:"DeviceId"`
	DeviceName            string           `json:"DeviceName"`
	ApplicationVersion    string           `json:"ApplicationVersion"`
	RemoteEndPoint        string           `json:"RemoteEndPoint"`
	LastActivityDate      string           `json:"LastActivityDate"`
	SupportsRemoteControl bool             `json:"SupportsRemoteControl"`
	PlayState             *PlayState       `json:"PlayState,omitempty"`
	NowPlayingItem        *MediaItem       `json:"NowPlayingItem,omitempty"`
	TranscodingInfo       *TranscodingInfo `json:"TranscodingInfo,omitempty"`
}

// MediaItem mirrors an Emby library item returned by /Items or /Users/{id}/Items/Latest.
type MediaItem struct {
	LocationType          string            `json:"LocationType,omitempty"`
	ID                    string            `json:"Id"`
	Name                  string            `json:"Name"`
	OriginalTitle         string            `json:"OriginalTitle,omitempty"`
	Type                  string            `json:"Type"`
	MediaType             string            `json:"MediaType,omitempty"`
	ParentID              string            `json:"ParentId,omitempty"`
	LibraryID             string            `json:"LibraryId,omitempty"`
	PrimaryImageItemID    string            `json:"PrimaryImageItemId,omitempty"`
	SeriesID              string            `json:"SeriesId,omitempty"`
	SeriesName            string            `json:"SeriesName,omitempty"`
	SeasonID              string            `json:"SeasonId,omitempty"`
	SeasonName            string            `json:"SeasonName,omitempty"`
	ParentIndexNumber     int               `json:"ParentIndexNumber,omitempty"`
	IndexNumber           int               `json:"IndexNumber,omitempty"`
	ProductionYear        int               `json:"ProductionYear,omitempty"`
	PremiereDate          string            `json:"PremiereDate,omitempty"`
	DateCreated           string            `json:"DateCreated,omitempty"`
	RunTimeTicks          int64             `json:"RunTimeTicks,omitempty"`
	CommunityRating       float64           `json:"CommunityRating,omitempty"`
	OfficialRating        string            `json:"OfficialRating,omitempty"`
	IsAdult               bool              `json:"IsAdult,omitempty"`
	Genres                []string          `json:"Genres,omitempty"`
	Tags                  []string          `json:"Tags,omitempty"`
	ProductionLocations   []string          `json:"ProductionLocations,omitempty"`
	Overview              string            `json:"Overview,omitempty"`
	Path                  string            `json:"Path,omitempty"`
	Container             string            `json:"Container,omitempty"`
	ProviderIDs           map[string]string `json:"ProviderIds,omitempty"`
	ImageTags             map[string]string `json:"ImageTags,omitempty"`
	BackdropImageTags     []string          `json:"BackdropImageTags,omitempty"`
	SeriesPrimaryImageTag string            `json:"SeriesPrimaryImageTag,omitempty"`
	MediaStreams          []MediaStream     `json:"MediaStreams,omitempty"`
	MediaSources          []MediaSource     `json:"MediaSources,omitempty"`
}

// MediaStream mirrors a single video/audio/subtitle stream in PlaybackInfo.
type MediaStream struct {
	Codec        string `json:"Codec"`
	Type         string `json:"Type"`
	Language     string `json:"Language,omitempty"`
	DisplayTitle string `json:"DisplayTitle,omitempty"`
	Width        int    `json:"Width,omitempty"`
	Height       int    `json:"Height,omitempty"`
	BitRate      int64  `json:"BitRate,omitempty"`
	Channels     int    `json:"Channels,omitempty"`
	VideoRange   string `json:"VideoRange,omitempty"`
}

// MediaSource mirrors a playable media source returned by PlaybackInfo.
type MediaSource struct {
	ID                  string        `json:"Id"`
	Name                string        `json:"Name"`
	Path                string        `json:"Path"`
	Container           string        `json:"Container"`
	Size                int64         `json:"Size"`
	Bitrate             int64         `json:"Bitrate"`
	RunTimeTicks        int64         `json:"RunTimeTicks"`
	Protocol            string        `json:"Protocol"`
	IsRemote            bool          `json:"IsRemote,omitempty"`
	StorageProvider     string        `json:"StorageProvider,omitempty"`
	ProbeStatus         string        `json:"ProbeStatus,omitempty"`
	SupportsDirectPlay  bool          `json:"SupportsDirectPlay"`
	SupportsTranscoding bool          `json:"SupportsTranscoding"`
	MediaStreams        []MediaStream `json:"MediaStreams,omitempty"`
}

// PlaybackInfoResponse mirrors /Items/{id}/PlaybackInfo with container-skip metadata.
type PlaybackInfoResponse struct {
	MediaSources  []MediaSource `json:"MediaSources"`
	PlaySessionID string        `json:"PlaySessionId,omitempty"`
	ErrorCode     string        `json:"ErrorCode,omitempty"`
	Skipped       bool          `json:"skipped,omitempty"`
	SkipReason    string        `json:"skip_reason,omitempty"`
}
