package community

import (
	"errors"
	"strings"
	"time"
)

// DomainName identifies the requests, user portal, announcements, messaging, and points domain.
const DomainName = "community"

// SQLiteTimeLayout is the fixed-width UTC ISO-8601 timestamp format used across MediaHub-Go SQLite stores.
const SQLiteTimeLayout = "2006-01-02T15:04:05.000000000Z"

// Request status constants matching legacy media_requests integer statuses.
const (
	RequestStatusPending   = 0
	RequestStatusApproved  = 1
	RequestStatusCompleted = 2
	RequestStatusRejected  = 3
	RequestStatusFollowing = 8
)

const (
	defaultMomoUnlockCost = 10
	defaultCheckinReward  = 10
	defaultPageLimit      = 20
	maxPageLimit          = 200
	maxBodyBytes          = 1 << 20 // 1 MiB
)

var (
	ErrUnauthorized        = errors.New("community: unauthorized")
	ErrForbidden           = errors.New("community: forbidden")
	ErrNotFound            = errors.New("community: not found")
	ErrInvalidArgument     = errors.New("community: invalid argument")
	ErrAlreadyVoted        = errors.New("community: already voted")
	ErrAlreadyCheckedIn    = errors.New("community: already checked in today")
	ErrInsufficientPoints  = errors.New("community: insufficient points")
	ErrCodeNotUnlocked     = errors.New("community: code not unlocked")
	ErrPrivateModeDisabled = errors.New("community: disabled in private mode")
	ErrServiceUnavailable  = errors.New("community: upstream service unavailable")
)

func formatSQLiteTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(SQLiteTimeLayout)
}

// formatSQLiteClock renders t in the canonical SQLite datetime() output format
// ("2006-01-02 15:04:05", UTC). Use this whenever a bound parameter is compared
// against datetime(...) output or a "YYYY-MM-DD HH:MM:SS" column value: SQLite
// compares TEXT bytewise, and the ISO "T"/"Z" layout sorts after the space
// separator, which would make same-day time comparisons wrong.
func formatSQLiteClock(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format("2006-01-02 15:04:05")
}

func RequestStatusLabel(status int) string {
	switch status {
	case RequestStatusPending:
		return "pending"
	case RequestStatusApproved:
		return "approved"
	case RequestStatusCompleted:
		return "completed"
	case RequestStatusRejected:
		return "rejected"
	case 4:
		return "manual"
	case 7:
		return "waiting_library"
	case RequestStatusFollowing:
		return "following"
	default:
		return "unknown"
	}
}

func parseRequestStatus(raw any) (int, bool) {
	switch v := raw.(type) {
	case int:
		if v >= 0 && v <= RequestStatusFollowing {
			return v, true
		}
	case float64:
		iv := int(v)
		if float64(iv) == v && iv >= 0 && iv <= RequestStatusFollowing {
			return iv, true
		}
	case string:
		switch strings.ToLower(strings.TrimSpace(v)) {
		case "0", "pending":
			return RequestStatusPending, true
		case "1", "approved", "downloading":
			return RequestStatusApproved, true
		case "2", "completed", "done", "in_library", "fulfilled":
			return RequestStatusCompleted, true
		case "3", "rejected", "declined":
			return RequestStatusRejected, true
		case "4", "manual":
			return 4, true
		case "7", "waiting_library", "waiting", "hdhive_done":
			return 7, true
		case "8", "following", "airing", "ongoing":
			return RequestStatusFollowing, true
		}
	}
	return 0, false
}

// ---------------- TMDB & Library ----------------

type TMDBSearchItem struct {
	TMDBID             int64   `json:"tmdb_id"`
	MediaType          string  `json:"media_type"`
	Title              string  `json:"title"`
	OriginalTitle      string  `json:"original_title,omitempty"`
	Year               string  `json:"year,omitempty"`
	ReleaseDate        string  `json:"release_date,omitempty"`
	PosterPath         string  `json:"poster_path,omitempty"`
	BackdropPath       string  `json:"backdrop_path,omitempty"`
	Overview           string  `json:"overview,omitempty"`
	VoteAverage        float64 `json:"vote_average,omitempty"`
	InLibrary          bool    `json:"in_library"`
	LocalStatus        int     `json:"local_status,omitempty"`
	IsUnreleased       bool    `json:"is_unreleased"`
	AvailabilityStatus string  `json:"availability_status,omitempty"`
	Requested          bool    `json:"requested"`
	RequestStatus      *int    `json:"request_status,omitempty"`
}

// PortalLatestMediaItem matches the card shape consumed by the portal explore tab.
type PortalLatestMediaItem struct {
	ID           string  `json:"Id"`
	Name         string  `json:"Name"`
	SeriesName   string  `json:"SeriesName,omitempty"`
	Year         int     `json:"Year,omitempty"`
	Type         string  `json:"Type"`
	Poster       string  `json:"Poster"`
	Overview     string  `json:"Overview,omitempty"`
	TmdbID       string  `json:"TmdbId,omitempty"`
	ImageTag     string  `json:"ImageTag,omitempty"`
	SeasonIndex  *int    `json:"SeasonIndex,omitempty"`
	EpisodeCount int     `json:"EpisodeCount,omitempty"`
	EpisodeMin   *int    `json:"EpisodeMin,omitempty"`
	EpisodeMax   *int    `json:"EpisodeMax,omitempty"`
	Rating       float64 `json:"Rating,omitempty"`
}

// PortalRatedItem is one entry in the portal "镇站之宝" (top rated) shelf.
type PortalRatedItem struct {
	ID              string  `json:"Id"`
	Name            string  `json:"Name"`
	Type            string  `json:"Type"`
	CommunityRating float64 `json:"CommunityRating"`
}

// PortalGenreStat is one genre slice in the portal library genre breakdown.
type PortalGenreStat struct {
	Name  string  `json:"name"`
	Count int     `json:"count"`
	Pct   float64 `json:"pct"`
}

// PortalPlayedItem is one entry in the portal movie/series top-played ranking.
type PortalPlayedItem struct {
	ItemID      string `json:"ItemId"`
	ItemName    string `json:"ItemName"`
	ItemType    string `json:"ItemType,omitempty"`
	PosterID    string `json:"PosterId,omitempty"`
	SmartPoster string `json:"smart_poster,omitempty"`
	PlayCount   int    `json:"PlayCount"`
}

type LibraryLink struct {
	TMDBID      int64  `json:"tmdb_id"`
	Season      int    `json:"season"`
	MediaType   string `json:"media_type,omitempty"`
	ItemID      string `json:"item_id,omitempty"`
	Title       string `json:"title,omitempty"`
	LibraryName string `json:"library_name,omitempty"`
	EmbyURL     string `json:"emby_url,omitempty"`
	Exists      bool   `json:"exists"`
}

// ---------------- Media Requests & Votes ----------------

type FBZRequestBadge struct {
	ID           string `json:"id"`
	Status       string `json:"status"`
	LocalStatus  string `json:"local_status"`
	Seasons      []int  `json:"seasons"`
	AdminIntent  string `json:"admin_intent,omitempty"`
	RejectReason string `json:"reject_reason,omitempty"`
}

type RequestFollowInfo struct {
	PresentCount    int    `json:"present_count"`
	TotalEpisodes   int    `json:"total_episodes"`
	AiredCount      int    `json:"aired_count"`
	MissingAired    []int  `json:"missing_aired,omitempty"`
	SeriesStatus    string `json:"series_status,omitempty"`
	LastCheckedAt   string `json:"last_checked_at,omitempty"`
	LastDispatched  string `json:"last_dispatched_at,omitempty"`
	LastProvider    string `json:"last_provider,omitempty"`
	LastMessage     string `json:"last_message,omitempty"`
}

type MediaRequest struct {
	FBZRequests     []FBZRequestBadge   `json:"fbz_requests,omitempty"`
	FollowInfo      *RequestFollowInfo  `json:"follow_info,omitempty"`
	ID              int64               `json:"id"`
	TMDBID          int64               `json:"tmdb_id"`
	MediaType       string              `json:"media_type"`
	Title           string              `json:"title"`
	Year            string              `json:"year,omitempty"`
	PosterPath      string              `json:"poster_path,omitempty"`
	Overview        string              `json:"overview,omitempty"`
	Status          int                 `json:"status"`
	StatusLabel     string              `json:"status_label"`
	Season          int                 `json:"season"`
	Episodes        string              `json:"episodes"`
	RequestType     string              `json:"request_type"`
	SeriesID        string              `json:"series_id,omitempty"`
	RejectReason    string              `json:"reject_reason,omitempty"`
	VoteCount       int                 `json:"vote_count"`
	UserVoted       bool                `json:"user_voted,omitempty"`
	RequestedBy     string              `json:"requested_by,omitempty"`
	RequestedByName string              `json:"requested_by_name,omitempty"`
	AssigneeID      string              `json:"assignee_id,omitempty"`
	AssigneeName    string              `json:"assignee_name,omitempty"`
	HDHiveLinks     []HDHiveRequestLink `json:"hdhive_links,omitempty"`
	LibraryLink     *LibraryLink        `json:"library_link,omitempty"`
	CreatedAt       string              `json:"created_at"`
	UpdatedAt       string              `json:"updated_at"`
	AcceptedAt      string              `json:"accepted_at,omitempty"`
	SLADueAt        string              `json:"sla_due_at,omitempty"`
	SLARemindedAt   string              `json:"sla_reminded_at,omitempty"`
	RequestCount    int                 `json:"request_count"`
	IsUpdate        bool                `json:"is_update"`
	Overdue         bool                `json:"overdue"`
	WaitSeconds     int64               `json:"wait_seconds"`
	SLAHours        int                 `json:"sla_hours"`

	// Quick-import annotations (legacy _expand_quick_import_rows / annotate):
	// is_quick_import marks tickets carrying a durable user 115 share
	// submission; quick_submission_id feeds the approve button; quick_approval
	// drives the button/pill states; auto_job is the latest auto-dispatch job.
	IsQuickImport     bool               `json:"is_quick_import"`
	QuickSubmissionID int64              `json:"quick_submission_id,omitempty"`
	QuickSource       string             `json:"quick_source,omitempty"`
	QuickScope        string             `json:"quick_scope,omitempty"`
	QuickEpisodes     []int              `json:"quick_episodes,omitempty"`
	QuickSeasons      []int              `json:"quick_seasons,omitempty"`
	QuickApproval     *QuickApprovalView `json:"quick_approval,omitempty"`
	AutoJob           *AutoRequestJob    `json:"auto_job,omitempty"`
}

type SubmitRequestInput struct {
	TMDBID      int64  `json:"tmdb_id"`
	MediaType   string `json:"media_type"`
	Title       string `json:"title"`
	Year        string `json:"year,omitempty"`
	PosterPath  string `json:"poster_path,omitempty"`
	Overview    string `json:"overview,omitempty"`
	Season      int    `json:"season,omitempty"`
	Episodes    string `json:"episodes,omitempty"`
	RequestType string `json:"request_type,omitempty"`
	SeriesID    string `json:"series_id,omitempty"`
}

type RequestFilter struct {
	Status      *int
	MediaType   string
	Query       string
	RequestedBy string
	RequestType string // "new" (non-update) | "update" | ""
	Overdue     bool
	SLAHours    int
	// Sort selects the list ordering, matching the requests_admin.html sort
	// dropdown: "time_desc" (default, newest first), "time_asc", "status_asc"
	// (unprocessed first) or "hot_desc" (most voted first). Empty = time_desc.
	Sort string
	// Now pins the reference instant used for SLA overdue comparisons in SQL.
	// A zero value falls back to time.Now().UTC() at query time.
	Now      time.Time
	ViewerID string
	Limit    int
	Offset   int
}

type VoteResult struct {
	RequestID  int64 `json:"request_id"`
	TMDBID     int64 `json:"tmdb_id"`
	Season     int   `json:"season"`
	VoteCount  int   `json:"vote_count"`
	Voted      bool  `json:"voted"`
	AlreadyHit bool  `json:"already_voted,omitempty"`
}

type UpdateRequestStatusInput struct {
	Status       any    `json:"status"`
	RejectReason string `json:"reject_reason,omitempty"`
	AssigneeID   string `json:"assignee_id,omitempty"`
	AssigneeName string `json:"assignee_name,omitempty"`
}

type HDHiveRequestLink struct {
	TMDBID    int64  `json:"tmdb_id"`
	Season    int    `json:"season"`
	MediaType string `json:"media_type"`
	MediaURL  string `json:"media_url"`
	MediaSlug string `json:"media_slug,omitempty"`
	UpdatedAt string `json:"updated_at,omitempty"`
}

// ---------------- AI Assist (Read-Only Snapshot) ----------------

type AIAssistRequest struct {
	Query     string `json:"query"`
	Prompt    string `json:"prompt,omitempty"`
	MediaType string `json:"media_type,omitempty"`
	Limit     int    `json:"limit,omitempty"`
}

type AIAssistRecommendation struct {
	TMDBID       int64   `json:"tmdb_id"`
	MediaType    string  `json:"media_type"`
	Title        string  `json:"title"`
	Year         string  `json:"year,omitempty"`
	PosterPath   string  `json:"poster_path,omitempty"`
	VoteAverage  float64 `json:"vote_average,omitempty"`
	InLibrary    bool    `json:"in_library"`
	AlreadyReq   bool    `json:"already_requested"`
	RequestVotes int     `json:"request_votes,omitempty"`
	Reason       string  `json:"reason"`
	SnapshotOnly bool    `json:"snapshot_only"`
}

type AIAssistResponse struct {
	Status          string                   `json:"status"`
	ReadOnly        bool                     `json:"read_only"`
	AutoSubmitted   bool                     `json:"auto_submitted"`
	AutoDownloaded  bool                     `json:"auto_downloaded"`
	SnapshotAt      string                   `json:"snapshot_at"`
	Query           string                   `json:"query"`
	Summary         string                   `json:"summary"`
	Recommendations []AIAssistRecommendation `json:"recommendations"`
}

// ---------------- Announcements, Messages & Feedback ----------------

type Announcement struct {
	ID            int64  `json:"id"`
	Title         string `json:"title"`
	Content       string `json:"content"`
	IsActive      bool   `json:"is_active"`
	Priority      int    `json:"priority"`
	ViewCount     int    `json:"view_count"`
	CreatedBy     string `json:"created_by,omitempty"`
	CreatedByName string `json:"created_by_name,omitempty"`
	CreatedAt     string `json:"created_at"`
	UpdatedAt     string `json:"updated_at"`
}

type SaveAnnouncementInput struct {
	ID       int64  `json:"id,omitempty"`
	Title    string `json:"title"`
	Content  string `json:"content"`
	IsActive *bool  `json:"is_active,omitempty"`
	Priority int    `json:"priority,omitempty"`
}

type UserMessage struct {
	ID         int64  `json:"id"`
	UserID     string `json:"user_id"`
	Username   string `json:"username,omitempty"`
	SenderID   string `json:"sender_id"`
	SenderName string `json:"sender_name"`
	Category   string `json:"category"`
	Title      string `json:"title"`
	Content    string `json:"content"`
	IsRead     bool   `json:"is_read"`
	ReadAt     string `json:"read_at,omitempty"`
	RefType    string `json:"ref_type,omitempty"`
	RefID      string `json:"ref_id,omitempty"`
	CreatedAt  string `json:"created_at"`
}

type UserFeedback struct {
	ID            int64  `json:"id"`
	UserID        string `json:"user_id"`
	Username      string `json:"username,omitempty"`
	ItemName      string `json:"item_name"`
	IssueType     string `json:"issue_type"`
	Description   string `json:"description"`
	TMDBID        int64  `json:"tmdb_id,omitempty"`
	Season        int    `json:"season,omitempty"`
	PosterPath    string `json:"poster_path,omitempty"`
	Status        string `json:"status"`
	AdminReply    string `json:"admin_reply,omitempty"`
	RepliedBy     string `json:"replied_by,omitempty"`
	RepliedByName string `json:"replied_by_name,omitempty"`
	RepliedAt     string `json:"replied_at,omitempty"`
	CreatedAt     string `json:"created_at"`
	UpdatedAt     string `json:"updated_at"`
}

type SubmitFeedbackInput struct {
	ItemName    string `json:"item_name"`
	IssueType   string `json:"issue_type"`
	Description string `json:"description"`
	TMDBID      int64  `json:"tmdb_id,omitempty"`
	Season      int    `json:"season,omitempty"`
	PosterPath  string `json:"poster_path,omitempty"`
}

type ReplyFeedbackInput struct {
	Reply      string `json:"reply"`
	AdminReply string `json:"admin_reply,omitempty"`
	Status     string `json:"status,omitempty"`
}

// ---------------- Points & Check-in ----------------

type PointsBalance struct {
	UserID          string `json:"user_id"`
	Username        string `json:"username,omitempty"`
	Balance         int    `json:"balance"`
	TotalEarned     int    `json:"total_earned"`
	TotalSpent      int    `json:"total_spent"`
	StreakCount     int    `json:"streak_count"`
	LastCheckinDate string `json:"last_checkin_date,omitempty"`
	CheckedInToday  bool   `json:"checked_in_today"`
	UpdatedAt       string `json:"updated_at,omitempty"`
}

type CheckinResult struct {
	Status          string `json:"status"`
	Date            string `json:"date"`
	Reward          int    `json:"reward"`
	StreakCount     int    `json:"streak_count"`
	Balance         int    `json:"balance"`
	LastCheckinDate string `json:"last_checkin_date"`
}

type PointTransaction struct {
	ID           int64  `json:"id"`
	UserID       string `json:"user_id"`
	Username     string `json:"username,omitempty"`
	Action       string `json:"action"`
	Amount       int    `json:"amount"`
	BalanceAfter int    `json:"balance_after"`
	RefType      string `json:"ref_type,omitempty"`
	RefID        string `json:"ref_id,omitempty"`
	Note         string `json:"note,omitempty"`
	CreatedAt    string `json:"created_at"`
}

// ---------------- MOMO Code Search, Unlock & CD2 Push ----------------

type MomoMagnet struct {
	Hash      string `json:"hash"`
	Magnet    string `json:"magnet"`
	Name      string `json:"name"`
	Size      string `json:"size,omitempty"`
	SizeBytes int64  `json:"size_bytes,omitempty"`
	Date      string `json:"date,omitempty"`
	HasSub    bool   `json:"has_sub,omitempty"`
	HD        bool   `json:"hd,omitempty"`
}

// MomoMaskedMagnet omits raw magnet links and infohashes for locked / anonymous responses.
type MomoMaskedMagnet struct {
	Name      string `json:"name"`
	Size      string `json:"size,omitempty"`
	SizeBytes int64  `json:"size_bytes,omitempty"`
	Date      string `json:"date,omitempty"`
	HasSub    bool   `json:"has_sub,omitempty"`
	HD        bool   `json:"hd,omitempty"`
	Masked    bool   `json:"masked"`
}

type MomoCodeResult struct {
	Code        string       `json:"code"`
	MovieID     string       `json:"movie_id,omitempty"`
	Title       string       `json:"title"`
	Actresses   []string     `json:"actresses,omitempty"`
	ReleaseDate string       `json:"release_date,omitempty"`
	DurationMin int          `json:"duration_min,omitempty"`
	CoverURL    string       `json:"cover_url,omitempty"`
	Studio      string       `json:"studio,omitempty"`
	Tags        []string     `json:"tags,omitempty"`
	Magnets     []MomoMagnet `json:"-"`
	MagnetCount int          `json:"magnet_count"`
	UnlockCost  int          `json:"unlock_cost"`
}

type MomoCodeSearchResponse struct {
	Status        string             `json:"status"`
	Code          string             `json:"code"`
	MovieID       string             `json:"movie_id,omitempty"`
	Title         string             `json:"title"`
	Actresses     []string           `json:"actresses,omitempty"`
	ReleaseDate   string             `json:"release_date,omitempty"`
	DurationMin   int                `json:"duration_min,omitempty"`
	CoverURL      string             `json:"cover_url,omitempty"`
	Studio        string             `json:"studio,omitempty"`
	Tags          []string           `json:"tags,omitempty"`
	MagnetCount   int                `json:"magnet_count"`
	UnlockCost    int                `json:"unlock_cost"`
	Unlocked      bool               `json:"unlocked"`
	MaskedMagnets []MomoMaskedMagnet `json:"magnets_preview,omitempty"`
	Magnets       []MomoMagnet       `json:"magnets,omitempty"`
}

type MomoUnlockState struct {
	Status          string       `json:"status"`
	Code            string       `json:"code"`
	Unlocked        bool         `json:"unlocked"`
	AlreadyUnlocked bool         `json:"already_unlocked,omitempty"`
	PointsCost      int          `json:"points_cost"`
	PointsBalance   int          `json:"points_balance"`
	UnlockedAt      string       `json:"unlocked_at,omitempty"`
	Magnets         []MomoMagnet `json:"magnets,omitempty"`
}

type MomoUnlockRequest struct {
	Code string `json:"code"`
}

type MomoPushInput struct {
	Code       string `json:"code"`
	MagnetHash string `json:"magnet_hash,omitempty"`
	Magnet     string `json:"magnet,omitempty"`
	SavePath   string `json:"save_path,omitempty"`
	DryRun     bool   `json:"dry_run,omitempty"`
}

type CD2PushRequest struct {
	Code       string `json:"code"`
	Title      string `json:"title,omitempty"`
	Magnet     string `json:"magnet"`
	MagnetHash string `json:"magnet_hash,omitempty"`
	SavePath   string `json:"save_path,omitempty"`
	UserID     string `json:"user_id"`
}

type CD2PushResult struct {
	OK      bool   `json:"ok"`
	DryRun  bool   `json:"dry_run"`
	TaskID  string `json:"task_id,omitempty"`
	Message string `json:"message,omitempty"`
}

type MomoPushResponse struct {
	Status   string `json:"status"`
	OK       bool   `json:"ok"`
	DryRun   bool   `json:"dry_run"`
	Pushed   bool   `json:"pushed"`
	Code     string `json:"code"`
	TaskID   string `json:"task_id,omitempty"`
	SavePath string `json:"save_path,omitempty"`
	Message  string `json:"message,omitempty"`
}
