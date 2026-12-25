package library

import "context"

// EmbyLibrary describes an Emby/FBZ virtual folder / media library.
type EmbyLibrary struct {
	ID                string   `json:"id"`
	Name              string   `json:"name"`
	CollectionType    string   `json:"collection_type"`
	Locations         []string `json:"locations,omitempty"`
	IsAdult           bool     `json:"is_adult,omitempty"`
	IsCloudLibrary    bool     `json:"is_cloud_library,omitempty"`
	CloudImportPolicy string   `json:"cloud_import_policy,omitempty"`
	ItemCount         int      `json:"item_count,omitempty"`
}

// EmbyItemQuery filters items queried from Emby.
type EmbyItemQuery struct {
	ParentID     string
	SeriesID     string
	IncludeTypes []string // e.g. "Movie", "Series", "Episode"
	Fields       string
	Recursive    bool
	StartIndex   int
	Limit        int
}

// EmbyMediaStream describes a video, audio, or subtitle stream in an Emby item.
type EmbyMediaStream struct {
	Type         string `json:"type"`
	Codec        string `json:"codec"`
	Language     string `json:"language,omitempty"`
	DisplayTitle string `json:"display_title,omitempty"`
	Title        string `json:"title,omitempty"`
	Width        int    `json:"width,omitempty"`
	Height       int    `json:"height,omitempty"`
	BitRate      int64  `json:"bitrate,omitempty"`
	VideoRange   string `json:"video_range,omitempty"`
}

// EmbyMediaSource describes a media source attached to an Emby/FBZ item.
type EmbyMediaSource struct {
	ID              string            `json:"id"`
	Name            string            `json:"name,omitempty"`
	Path            string            `json:"path"`
	Container       string            `json:"container,omitempty"`
	Size            int64             `json:"size,omitempty"`
	Bitrate         int64             `json:"bitrate,omitempty"`
	IsRemote        bool              `json:"is_remote,omitempty"`
	StorageProvider string            `json:"storage_provider,omitempty"`
	ProbeStatus     string            `json:"probe_status,omitempty"`
	Streams         []EmbyMediaStream `json:"streams,omitempty"`
}

// EmbyMediaItem represents a Movie, Series, or Episode fetched from Emby.
type EmbyMediaItem struct {
	LocationType      string            `json:"location_type,omitempty"`
	ID                string            `json:"id"`
	Name              string            `json:"name"`
	OriginalTitle     string            `json:"original_title,omitempty"`
	Type              string            `json:"type"` // Movie, Series, Episode
	LibraryID         string            `json:"library_id,omitempty"`
	LibraryName       string            `json:"library_name,omitempty"`
	SeriesID          string            `json:"series_id,omitempty"`
	SeriesName        string            `json:"series_name,omitempty"`
	ParentIndexNumber int               `json:"parent_index_number,omitempty"` // Season number
	IndexNumber       int               `json:"index_number,omitempty"`        // Episode number
	ProductionYear    int               `json:"production_year,omitempty"`
	Path              string            `json:"path,omitempty"`
	Container         string            `json:"container,omitempty"`
	ProviderIDs       map[string]string `json:"provider_ids,omitempty"`
	MediaSources      []EmbyMediaSource `json:"media_sources,omitempty"`
}

// EmbyClient decouples the library domain from the Emby gateway implementation.
type EmbyClient interface {
	Configured() bool
	Ping(ctx context.Context) error
	GetVirtualFolders(ctx context.Context) ([]EmbyLibrary, error)
	ListItems(ctx context.Context, query EmbyItemQuery) ([]EmbyMediaItem, error)
	GetItemDetail(ctx context.Context, itemID string) (*EmbyMediaItem, error)
	RefreshItem(ctx context.Context, itemID string) error
}

// EmbyPagedClient is an optional capability implemented by Emby clients that
// return TotalRecordCount alongside each page of items.
type EmbyPagedClient interface {
	ListItemsPage(ctx context.Context, query EmbyItemQuery) (items []EmbyMediaItem, totalRecordCount int, err error)
}

// TMDBSeasonSummary summarizes a season in TMDB series metadata.
type TMDBSeasonSummary struct {
	SeasonNumber int    `json:"season_number"`
	Name         string `json:"name,omitempty"`
	EpisodeCount int    `json:"episode_count"`
	AirDate      string `json:"air_date,omitempty"`
}

// TMDBSeries describes TV series metadata from TMDB.
type TMDBSeries struct {
	ID      int                 `json:"id"`
	Name    string              `json:"name"`
	Status  string              `json:"status,omitempty"`
	Seasons []TMDBSeasonSummary `json:"seasons,omitempty"`
}

// TMDBEpisode describes a single episode in a TMDB season.
type TMDBEpisode struct {
	ID            int    `json:"id"`
	SeasonNumber  int    `json:"season_number"`
	EpisodeNumber int    `json:"episode_number"`
	Name          string `json:"name"`
	AirDate       string `json:"air_date,omitempty"` // YYYY-MM-DD
}

// TMDBClient decouples gap scanning and quick-import preview from the TMDB gateway.
type TMDBClient interface {
	Configured() bool
	GetSeriesDetail(ctx context.Context, tmdbID int) (*TMDBSeries, error)
	GetSeasonEpisodes(ctx context.Context, tmdbID int, season int) ([]TMDBEpisode, error)
}

// STRMRebuildRequest triggers Cloud Media Sync (CMS) to rebuild .strm files after 115 changes.
type STRMRebuildRequest struct {
	TargetPath string   `json:"target_path,omitempty"`
	CID        string   `json:"cid,omitempty"`
	Reason     string   `json:"reason,omitempty"`
	Paths      []string `json:"paths,omitempty"`
}

// STRMRebuildResult reports the outcome of a CMS STRM rebuild invocation.
type STRMRebuildResult struct {
	Success bool   `json:"success"`
	TaskID  string `json:"task_id,omitempty"`
	Rebuilt int    `json:"rebuilt,omitempty"`
	Message string `json:"message,omitempty"`
}

// CMSClient decouples 115 .strm rebuilding from the CMS HTTP gateway.
type CMSClient interface {
	Configured() bool
	RebuildSTRM(ctx context.Context, req STRMRebuildRequest) (*STRMRebuildResult, error)
}

// Cloud115Folder describes a directory in 115 Cloud Drive.
type Cloud115Folder struct {
	CID       string `json:"cid"`
	ParentCID string `json:"parent_cid,omitempty"`
	Name      string `json:"name"`
	Path      string `json:"path,omitempty"`
}

// Cloud115File describes a file entry in 115 Cloud Drive.
type Cloud115File struct {
	FileID          string  `json:"file_id"`
	CID             string  `json:"cid"`
	ParentCID       string  `json:"parent_cid,omitempty"`
	Name            string  `json:"name"`
	Path            string  `json:"path,omitempty"`
	SizeBytes       int64   `json:"size_bytes,omitempty"`
	PickCode        string  `json:"pick_code,omitempty"`
	Sha1            string  `json:"sha1,omitempty"`
	IsDir           bool    `json:"is_dir,omitempty"`
	Resolution      string  `json:"resolution,omitempty"`
	VideoDefinition int     `json:"vdi,omitempty"`
	PlayLong        float64 `json:"play_long,omitempty"`
}

// Cloud115VideoInfo holds native 115 video stream metadata from /files/video.
type Cloud115VideoInfo struct {
	PickCode        string
	FileName        string
	FileSize        int64
	Width           int
	Height          int
	PlayLong        float64
	VideoDefinition int
	VideoCodec      string
	HasHDR          bool
	HasDoVi         bool
}

// Cloud115VideoProber is an optional capability on Cloud115Client for querying
// native 115 video metadata by pick_code.
type Cloud115VideoProber interface {
	GetVideoPlayInfo(ctx context.Context, pickCode string) (*Cloud115VideoInfo, error)
}

// Cloud115FileInfoGetter is an optional capability on Cloud115Client for looking
// up file metadata (including pick_code) directly by 115 file_id.
type Cloud115FileInfoGetter interface {
	GetFileInfo(ctx context.Context, fileID string) (*Cloud115File, error)
}

// Cloud115RangeSession performs bounded byte-range reads against a resolved 115
// direct download URL without streaming the full media file.
type Cloud115RangeSession interface {
	FileName() string
	FileSize() int64
	ReadRange(ctx context.Context, offset int64, length int) ([]byte, error)
}

// Cloud115RangeProber is an optional capability on Cloud115Client for resolving
// a file's direct download ticket and performing bounded HTTP Range header probes.
type Cloud115RangeProber interface {
	OpenRangeSession(ctx context.Context, pickCode string) (Cloud115RangeSession, error)
}

// Cloud115FolderCreator is an optional capability on Cloud115Client for creating
// target recycle/archive directories on 115 Cloud Drive.
type Cloud115FolderCreator interface {
	CreateFolder(ctx context.Context, name, parentCID string) (string, error)
}

// Cloud115UploadRequest describes a throttled upload of a local media file to 115 Cloud Drive.
type Cloud115UploadRequest struct {
	LocalPath string `json:"local_path"`
	TargetCID string `json:"target_cid"`
	FileName  string `json:"file_name,omitempty"`
}

// Cloud115UploadResult reports the uploaded 115 file metadata.
type Cloud115UploadResult struct {
	FileID    string `json:"file_id"`
	TargetCID string `json:"target_cid"`
	FileName  string `json:"file_name"`
	Message   string `json:"message,omitempty"`
}

// Cloud115Client decouples 115 drive operations from the Cloud115 gateway.
// Every mutating / upload call MUST be preceded by AcquireBatchSlot for anti-risk throttling.
type Cloud115Client interface {
	Configured() bool
	AcquireBatchSlot(ctx context.Context) error
	ListFolders(ctx context.Context, parentCID string) ([]Cloud115Folder, error)
	MoveFile(ctx context.Context, fileID, targetCID string) error
	DeleteFile(ctx context.Context, fileID string) error
	UploadFile(ctx context.Context, req Cloud115UploadRequest) (*Cloud115UploadResult, error)
	SearchFiles(ctx context.Context, query string, cid string) ([]Cloud115File, error)
}

// LocalFileOps abstracts local filesystem removal/existence checks for clean local dedupe/refiner actions.
type LocalFileOps interface {
	FileExists(ctx context.Context, path string) (bool, error)
	RemoveFile(ctx context.Context, path string) error
}
