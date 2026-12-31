package plugins

import (
	"context"
	"net/http"
	"time"

	"mediahub-go/internal/gateway/cloud115"
)

// EmbyRestarter decouples emby_restart from the Emby gateway implementation.
type EmbyRestarter interface {
	Configured() bool
	RestartServer(ctx context.Context, serverID string) error
	GetServerStatus(ctx context.Context, serverID string) (map[string]any, error)
}

// Cloud115Folder describes a 115 Cloud Drive directory.
type Cloud115Folder struct {
	CID       string `json:"cid"`
	ParentCID string `json:"parent_cid,omitempty"`
	Name      string `json:"name"`
	Path      string `json:"path,omitempty"`
}

// Cloud115TransferResult describes the result of saving a 115 or Quark transfer to 115 Cloud Drive.
type Cloud115TransferResult struct {
	Success  bool   `json:"success"`
	FileID   string `json:"file_id,omitempty"`
	PickCode string `json:"pick_code,omitempty"`
	SavePath string `json:"save_path,omitempty"`
	Message  string `json:"message,omitempty"`
}

// Cloud115Client decouples cloud115, quark115, and tg_channel_monitor from 115 gateway calls.
type Cloud115Client interface {
	Configured() bool
	ListFolders(ctx context.Context, parentCID string) ([]Cloud115Folder, error)
	TransferShare(ctx context.Context, shareURL, passcode, targetCID string) (*Cloud115TransferResult, error)
	UploadFile(ctx context.Context, targetCID, fileName string, size int64) (*Cloud115TransferResult, error)
}

// Cloud115ShareSelector is an optional extension implemented by 115 clients
// that support reading share directory snapshots (/share/snap) and saving
// specific file_ids (/share/receive with file_id=...) for per-episode gap autofill.
type Cloud115ShareSelector interface {
	GetShareSnap(ctx context.Context, req cloud115.ShareSnapRequest) (*cloud115.ShareSnapResult, error)
	TransferShareFiles(ctx context.Context, shareURL, passcode, targetCID string, fileIDs []string) (*Cloud115TransferResult, error)
}

// QuarkShareInfo represents parsed files inside a Quark share link.
type QuarkShareInfo struct {
	ShareCode string         `json:"share_code"`
	Title     string         `json:"title,omitempty"`
	Items     []QuarkJobItem `json:"items"`
}

// QuarkClient decouples quark115 from Quark Pan API calls.
type QuarkClient interface {
	Configured() bool
	ParseShare(ctx context.Context, shareURL, passcode string) (*QuarkShareInfo, error)
	TransferItem(ctx context.Context, shareCode string, item QuarkJobItem, targetCID string) (*Cloud115TransferResult, error)
}

// STRMRebuildRequest triggers Cloud Media Sync (CMS) to rebuild .strm files.
type STRMRebuildRequest struct {
	TargetPath string `json:"target_path,omitempty"`
	CID        string `json:"cid,omitempty"`
	Reason     string `json:"reason,omitempty"`
}

// STRMRebuildResult reports the result of a CMS .strm rebuild callback.
type STRMRebuildResult struct {
	Success bool   `json:"success"`
	TaskID  string `json:"task_id,omitempty"`
	Rebuilt int    `json:"rebuilt,omitempty"`
	Message string `json:"message,omitempty"`
}

// CMSClient decouples plugins from Cloud Media Sync (CMS) .strm rebuild callbacks.
type CMSClient interface {
	Configured() bool
	RebuildSTRM(ctx context.Context, req STRMRebuildRequest) (*STRMRebuildResult, error)
}

// TGChannelMessage represents one message fetched from a monitored Telegram public channel.
type TGChannelMessage struct {
	Channel   string   `json:"channel"`
	MessageID int64    `json:"message_id"`
	Text      string   `json:"text"`
	ShareURLs []string `json:"share_urls,omitempty"`
	Passcode  string   `json:"passcode,omitempty"`
	TMDBID    string   `json:"tmdb_id,omitempty"`
	Title     string   `json:"title,omitempty"`
	Year      string   `json:"year,omitempty"`
	MediaType string   `json:"media_type,omitempty"`
	Season    int      `json:"season,omitempty"`
	Episode   int      `json:"episode,omitempty"`
	PostedAt  string   `json:"posted_at,omitempty"`
}

// TelegramClient decouples tg_channel_monitor from Telegram channel fetching.
type TelegramClient interface {
	Configured() bool
	FetchChannelMessages(ctx context.Context, channel TGChannelConfig, sinceMessageID int64, limit int) ([]TGChannelMessage, error)
}

// TGTransferTarget resolves the destination after a 115 share passes preflight.
type TGTransferTarget func(context.Context) string

// GapMatchTarget represents a missing gap, pending user request, or new-ingest decision.
type GapMatchTarget struct {
	MatchKind  string `json:"match_kind"` // gap, request, new, or skip
	Title      string `json:"title"`
	Year       string `json:"year,omitempty"`
	MediaType  string `json:"media_type,omitempty"` // movie or tv
	TMDBID     string `json:"tmdb_id"`
	Season     int    `json:"season"`
	Episode    int    `json:"episode"`
	Skip       bool   `json:"skip,omitempty"`
	ReasonCode string `json:"reason_code,omitempty"`
	Reason     string `json:"reason,omitempty"`
}

// GapMatcher resolves whether a Telegram channel message matches a missing episode or pending request.
type GapMatcher interface {
	FindMatchingTarget(ctx context.Context, msg TGChannelMessage) (*GapMatchTarget, error)
}

// HDHiveSearchItem describes one search hit from HDHive.
type HDHiveSearchItem struct {
	Slug        string `json:"slug"`
	ResourceID  string `json:"resource_id,omitempty"`
	Title       string `json:"title"`
	MediaType   string `json:"media_type,omitempty"`
	TMDBID      string `json:"tmdb_id,omitempty"`
	Quality     string `json:"quality,omitempty"`
	Size        string `json:"size,omitempty"`
	PointsCost  int    `json:"points_cost"`
	Unlocked    bool   `json:"unlocked"`
	SourceGroup string `json:"source_group,omitempty"`
	// Raw keeps the upstream resource object so the UI can render the fields it
	// knows (share_size / unlock_points / video_resolution / remark / user...).
	Raw map[string]any `json:"raw,omitempty"`
}

// HDHiveSearchCandidate is one TMDB candidate returned when a keyword query is
// ambiguous; the UI lets the operator pick one before querying HDHive.
type HDHiveSearchCandidate struct {
	ID           int    `json:"id"`
	Type         string `json:"type"`
	Title        string `json:"title"`
	Year         string `json:"year"`
	Overview     string `json:"overview"`
	PosterPath   string `json:"poster_path,omitempty"`
	BackdropPath string `json:"backdrop_path,omitempty"`
}

// HDHiveQueryResolver is an optional extension implemented by HDHive clients
// that can resolve a free-text query into TMDB candidates. Clients that only
// accept a tmdb_id (e.g. the CMS gateway) implement this to keep keyword search.
type HDHiveQueryResolver interface {
	ResolveQuery(ctx context.Context, query string) ([]HDHiveSearchCandidate, error)
}

// HDHiveCheckinOutcome reports a live HDHive daily checkin response.
type HDHiveCheckinOutcome struct {
	Success      bool   `json:"success"`
	PointsEarned int    `json:"points_earned"`
	Message      string `json:"message"`
}

// HDHiveUnlockOutcome reports a live HDHive resource unlock response.
type HDHiveUnlockOutcome struct {
	Success      bool   `json:"success"`
	ShareURL     string `json:"share_url,omitempty"`
	AccessCode   string `json:"access_code,omitempty"`
	AlreadyOwned bool   `json:"already_owned,omitempty"`
	PointsCost   int    `json:"points_cost"`
	Message      string `json:"message"`
}

// HDHiveClient decouples hdhive plugin from upstream HDHive API calls.
type HDHiveClient interface {
	Configured() bool
	Search(ctx context.Context, req HDHiveSearchRequest) ([]HDHiveSearchItem, error)
	Checkin(ctx context.Context, accountID, mode string) (*HDHiveCheckinOutcome, error)
	Unlock(ctx context.Context, req HDHiveUnlockRequest) (*HDHiveUnlockOutcome, error)
}

// HDHive115Ingester transfers an HDHive resource through the provider and returns
// nil only after the provider confirms the transfer.
type HDHive115Ingester interface {
	IngestHDHive115(ctx context.Context, resourceURL string) error
}

// HDHiveFBZFulfillRequest carries parameters for FBZ native atomic unlock + transfer + ingest.
type HDHiveFBZFulfillRequest struct {
	Slug             string
	Title            string
	ResourceTitle    string
	MediaType        string
	TMDBID           int64
	PanType          string
	ExpectedPoints   *int
	TargetCID        string
	SubfolderName    string
	TargetSeason     int
	TargetEpisodes   []int
	SelectedEpisodes []string
}

// HDHiveFBZFulfillOutcome reports the result of an FBZ native fulfill execution.
type HDHiveFBZFulfillOutcome struct {
	Success      bool   `json:"success"`
	Summary      string `json:"summary,omitempty"`
	JobID        string `json:"job_id,omitempty"`
	DeliveryMode string `json:"delivery_mode,omitempty"`
	AccountID    string `json:"account_id,omitempty"`
	AccountName  string `json:"account_name,omitempty"`
	LibraryID    string `json:"library_id,omitempty"`
	LibraryName  string `json:"library_name,omitempty"`
	PointsCost   int    `json:"points_cost"`
	AlreadyOwned bool   `json:"already_owned,omitempty"`
}

// HDHiveFBZFulfiller is implemented by FBZ-backed HDHive clients that perform
// atomic unlock, transfer, and media-library ingestion via FBZ resource-source APIs.
type HDHiveFBZFulfiller interface {
	FulfillHDHive(ctx context.Context, req HDHiveFBZFulfillRequest) (*HDHiveFBZFulfillOutcome, error)
}

// HDHiveFBZSlotManager is an optional extension implemented by FBZ v0.2.70+ HDHive
// adapters that support multi-account slots, OAuth binding per slot, and batch check-in.
type HDHiveFBZSlotManager interface {
	ListFBZSlots(ctx context.Context) ([]HDHiveFBZSlot, bool, error)
	CreateFBZSlot(ctx context.Context, req HDHiveFBZCreateSlotRequest) (*HDHiveFBZSlot, []HDHiveFBZSlot, error)
	UpdateFBZSlot(ctx context.Context, slotID string, req HDHiveFBZUpdateSlotRequest) ([]HDHiveFBZSlot, error)
	DeleteFBZSlot(ctx context.Context, slotID string) ([]HDHiveFBZSlot, error)
	CheckinAllFBZSlots(ctx context.Context) (*HDHiveFBZCheckinAllOutcome, error)
	StartFBZSlotAuth(ctx context.Context, slotID string) (*HDHiveFBZAuthStartOutcome, error)
	PollFBZSlotAuth(ctx context.Context, slotID, sessionID string) (*HDHiveFBZAuthPollOutcome, error)
	RevokeFBZSlotAuth(ctx context.Context, slotID string) error
}

// HDHiveFBZStorageRoutingManager is an optional extension implemented by FBZ v0.2.70+
// adapters for default inbox storage routing, storage account listing, and cloud directory browsing.
type HDHiveFBZStorageRoutingManager interface {
	GetFBZStorageRouting(ctx context.Context) (*HDHiveFBZStorageRouting, error)
	UpdateFBZStorageRouting(ctx context.Context, cfg HDHiveFBZStorageRoutingConfig) (*HDHiveFBZStorageRouting, error)
	ListFBZAccounts(ctx context.Context) ([]HDHiveFBZStorageAccount, error)
	ListFBZAccountDirs(ctx context.Context, refKind, accountID, parentID string) ([]HDHiveFBZCloudDir, error)
}

// HDHiveFBZFilePreviewer is an optional extension implemented by FBZ v0.2.70+ adapters
// for 0-point file list preview before unlocking a resource.
type HDHiveFBZFilePreviewer interface {
	PreviewFiles(ctx context.Context, slug string, refresh bool, missingEpisodes []string) (*HDHivePreviewFilesOutcome, error)
}

// HDHiveAccountProvider returns a display-safe snapshot of the active RE0 account.
type HDHiveAccountProvider interface {
	AccountInfo(ctx context.Context) (map[string]any, error)
}

// HDHiveAuthorizationProvider checks availability without fetching account details.
type HDHiveAuthorizationProvider interface {
	Authorized(ctx context.Context) bool
}

// HDHiveCheckinHistoryProvider supplies history from an account's upstream owner.
// A nil history from AccountInfoWithCheckinHistory leaves the local fallback in use.
type HDHiveCheckinHistoryProvider interface {
	CheckinHistory(ctx context.Context) ([]HDHiveCheckinRecord, error)
	AccountInfoWithCheckinHistory(ctx context.Context) (map[string]any, []HDHiveCheckinRecord, error)
}

// HDHiveAccountRefresher supports a forced refresh of a cached provider snapshot.
type HDHiveAccountRefresher interface {
	RefreshAccountInfo(ctx context.Context) (map[string]any, error)
}

// NotifyMessage describes an outbound notification emitted by view_report.
type NotifyMessage struct {
	PluginID string         `json:"plugin_id"`
	Target   string         `json:"target,omitempty"`
	UserID   string         `json:"user_id,omitempty"`
	Title    string         `json:"title"`
	Body     string         `json:"body"`
	Metadata map[string]any `json:"metadata,omitempty"`
}

// Notifier decouples plugins from Telegram/WebPush/Admin notification delivery.
type Notifier interface {
	Configured() bool
	Send(ctx context.Context, msg NotifyMessage) error
}

// ManagedUser represents an Emby/MediaHub user record used by user_backup.
type ManagedUser struct {
	UserID    string         `json:"user_id"`
	Username  string         `json:"username"`
	Email     string         `json:"email,omitempty"`
	Enabled   bool           `json:"enabled"`
	IsAdmin   bool           `json:"is_admin"`
	ExpiresAt time.Time      `json:"expires_at,omitempty"`
	MaxConns  int            `json:"max_conns,omitempty"`
	Policy    map[string]any `json:"policy,omitempty"`
}

// UserDirectory decouples user_backup from Emby/local user storage.
type UserDirectory interface {
	ListUsers(ctx context.Context) ([]ManagedUser, error)
	RestoreUsers(ctx context.Context, users []ManagedUser, mode string) (int, error)
}

// CollectionSyncer decouples smart_collections from Emby collection creation/syncing.
type CollectionSyncer interface {
	Configured() bool
	SyncRule(ctx context.Context, rule SmartCollectionRule, dryRun bool) (int, []map[string]any, error)
}

// ReportProvider decouples view_report from playback analytics queries.
type ReportProvider interface {
	BuildReport(ctx context.Context, reportType string, now time.Time) (*ViewReportPayload, error)
}

// HTTPDoer decouples outbound HTTP requests for testability.
type HTTPDoer interface {
	Do(req *http.Request) (*http.Response, error)
}
