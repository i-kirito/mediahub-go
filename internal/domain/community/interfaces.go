package community

import "context"

// TMDBSearcher decouples community search and AI snapshot recommendations from the TMDB gateway.
type TMDBSearcher interface {
	SearchMulti(ctx context.Context, query string, page int) ([]TMDBSearchItem, int, error)
	GetDetail(ctx context.Context, mediaType string, tmdbID int64) (*TMDBSearchItem, error)
}

// EmbyLibraryChecker decouples community in-library detection and admin library-link lookups from Emby.
type EmbyLibraryChecker interface {
	LookupByTMDB(ctx context.Context, mediaType string, tmdbID int64, season int) (*LibraryLink, error)
	ListLibraryLinks(ctx context.Context, tmdbIDs []int64) ([]LibraryLink, error)
}

// EmbyUserInfo holds the legacy user fields needed by the admin points page
// (id, display name, and last activity timestamp).
type EmbyUserInfo struct {
	ID               string
	Name             string
	LastActivityDate string
}

// EmbyUserLister optionally lists Emby users for legacy points user aggregation.
type EmbyUserLister interface {
	ListCommunityUsers(ctx context.Context) ([]EmbyUserInfo, error)
}

// MomoCodeSearcher decouples MOMO code metadata and magnet lookup from external scrapers/bridges.
type MomoCodeSearcher interface {
	SearchCode(ctx context.Context, code string) (*MomoCodeResult, error)
}

// CD2Pusher decouples unlocked magnet pushes to CloudDrive2/115 from the ingestion/CD2 gateway.
type CD2Pusher interface {
	PushMagnet(ctx context.Context, req CD2PushRequest) (*CD2PushResult, error)
}
