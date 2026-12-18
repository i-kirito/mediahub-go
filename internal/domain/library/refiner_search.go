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

// RefinerTransferResult summarises an executed upgrade transfer.
type RefinerTransferResult struct {
	ShareURL    string   `json:"share_url,omitempty"`
	TargetCID   string   `json:"target_cid,omitempty"`
	FileIDs     []string `json:"file_ids,omitempty"`
	StrmRebuilt bool     `json:"strm_rebuilt,omitempty"`
	Message     string   `json:"message,omitempty"`
}

// RefinerTransferer unlocks a resource and transfers it into the 115 library.
type RefinerTransferer interface {
	TransferRefinerResource(ctx context.Context, resourceID, planID string) (RefinerTransferResult, error)
}
