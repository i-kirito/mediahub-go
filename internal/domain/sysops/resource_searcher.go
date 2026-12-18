package sysops

import "context"

// ResourceSearcher is an optional external resource search provider (e.g. the hhkan plugin)
// that the global admin search fans out to. Kept as a small interface so sysops does not
// depend on the plugins package.
type ResourceSearcher interface {
	// Name is the provider label shown in the UI ("hhkan").
	Name() string
	// Search returns normalized items; an error just yields an empty group.
	Search(ctx context.Context, query string, limit int) ([]ResourceSearchItem, error)
}

// ResourceSearchItem is a normalized external resource result.
type ResourceSearchItem struct {
	Source   string `json:"source"`
	Idx      int    `json:"idx"`
	Title    string `json:"title"`
	Year     string `json:"year,omitempty"`
	Type     string `json:"type,omitempty"`
	Rating   string `json:"rating,omitempty"`
	Episodes string `json:"episodes,omitempty"`
	Cast     string `json:"cast,omitempty"`
	Regions  string `json:"regions,omitempty"`
	Summary  string `json:"summary,omitempty"`
	HasBT    *bool  `json:"has_bt,omitempty"`
	BTCount  int    `json:"bt_count,omitempty"`
}
