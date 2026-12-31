package library

import "context"

// RefinerResource is one upgrade candidate returned by an external resource
// provider (影巢/HDHive today). The field names follow the quality-wash page
// contract so the SPA can render results without extra mapping.
type RefinerResource struct {
	Title           string   `json:"title"`
	Size            string   `json:"share_size,omitempty"`
	SizeBytes       int64    `json:"size,omitempty"`
	Seeders         int      `json:"seeders,omitempty"`
	Resolution      string   `json:"resolution,omitempty"`
	VideoResolution []string `json:"video_resolution,omitempty"`
	Source          []string `json:"source,omitempty"`
	Remark          string   `json:"remark,omitempty"`
	IsUnlocked      bool     `json:"is_unlocked"`
	UnlockPoints    int      `json:"unlock_points"`
	PanType         string   `json:"pan_type,omitempty"`
	Slug            string   `json:"slug,omitempty"`
	ResourceURL     string   `json:"resource_url,omitempty"`
	PageURL         string   `json:"page_url,omitempty"`
	MediaType       string   `json:"media_type,omitempty"`
	TMDBID          string   `json:"tmdb_id,omitempty"`
}

// RefinerSearcher resolves a title into upgrade resources (影巢/HDHive).
type RefinerSearcher interface {
	SearchRefinerResources(ctx context.Context, keyword string) ([]RefinerResource, error)
}

// RefinerNativeTransferRequest carries full context for native 115 categorized
// + TMDB-anchored wash transfers across all enabled providers (legacy + resourcehub sites).
type RefinerNativeTransferRequest struct {
	Provider        string         `json:"provider"`
	ResourceID      string         `json:"resource_id"`
	Slug            string         `json:"slug"`
	Title           string         `json:"title"`
	Year            string         `json:"year"`
	MediaType       string         `json:"media_type"`
	TMDBID          int64          `json:"tmdb_id"`
	ShareURL        string         `json:"share_url"`
	Passcode        string         `json:"passcode"`
	Magnet          string         `json:"magnet"`
	MagnetID        string         `json:"magnet_id"`
	Locked          bool           `json:"locked,omitempty"`
	UnlockPoints    int            `json:"unlock_points,omitempty"`
	UnlockMeta      map[string]any `json:"unlock_meta,omitempty"`
	DetailURL       string         `json:"detail_url,omitempty"`
	TargetCID       string         `json:"target_cid"`
	ExactTargetCID  bool           `json:"exact_target_cid,omitempty"`
	PanType         string         `json:"pan_type"`
	SkipSTRMRebuild bool           `json:"skip_strm_rebuild"`
	DryRun          bool           `json:"dry_run"`
}

// RefinerTransferResult summarises an executed upgrade transfer.
type RefinerTransferResult struct {
	ShareURL      string   `json:"share_url,omitempty"`
	TargetCID     string   `json:"target_cid,omitempty"`
	CategoryLeaf  string   `json:"category_leaf,omitempty"`
	TMDBFolder    string   `json:"tmdb_folder,omitempty"`
	Provider      string   `json:"provider,omitempty"`
	FileIDs       []string `json:"file_ids,omitempty"`
	StrmRebuilt   bool     `json:"strm_rebuilt,omitempty"`
	AlreadyOwned  bool     `json:"already_owned,omitempty"`
	DryRun        bool     `json:"dry_run,omitempty"`
	Message       string   `json:"message,omitempty"`
}

// AttachRefinerTMDBResolver wires keyword -> TMDB resolution for multi-source refiner search.
func (s *Service) AttachRefinerTMDBResolver(fn func(ctx context.Context, keyword string) (tmdbID int, mediaType, title, year string, err error)) {
	s.refinerTMDBResolver = fn
}

// AttachRefinerNativeTransfer wires native 115 categorized + TMDB-anchored transfer across all 4 providers.
func (s *Service) AttachRefinerNativeTransfer(fn func(ctx context.Context, req RefinerNativeTransferRequest) (RefinerTransferResult, error)) {
	s.refinerTransfer115 = fn
}

// RefinerTransferer unlocks a resource and transfers it into the 115 library.
type RefinerTransferer interface {
	TransferRefinerResource(ctx context.Context, resourceID, planID string) (RefinerTransferResult, error)
}
