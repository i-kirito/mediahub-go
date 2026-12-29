package coverstudio

import (
	"context"
	"strings"

	"mediahub-go/internal/gateway/emby"
)

// EmbyMediaGateway adapts MediaHub's existing emby.HTTPClient (reusing its
// encrypted credentials and server-type detection) to coverstudio.MediaGateway.
type EmbyMediaGateway struct {
	client             *emby.HTTPClient
	serverTypeProvider func(ctx context.Context) string
}

// NewEmbyMediaGateway wraps an existing *emby.HTTPClient without duplicating credentials.
func NewEmbyMediaGateway(client *emby.HTTPClient, serverTypeProvider func(ctx context.Context) string) *EmbyMediaGateway {
	return &EmbyMediaGateway{
		client:             client,
		serverTypeProvider: serverTypeProvider,
	}
}

func (g *EmbyMediaGateway) Configured() bool {
	return g != nil && g.client != nil && g.client.Configured()
}

func (g *EmbyMediaGateway) IsFBZ(ctx context.Context) bool {
	if g != nil && g.serverTypeProvider != nil {
		if strings.EqualFold(strings.TrimSpace(g.serverTypeProvider(ctx)), "fbz") {
			return true
		}
	}
	return false
}

func normalizeLibraryIDKey(id string) string {
	return strings.ReplaceAll(strings.ToLower(strings.TrimSpace(id)), "-", "")
}

func (g *EmbyMediaGateway) ListLibraries(ctx context.Context) ([]MediaLibrary, error) {
	if !g.Configured() {
		return nil, ErrGatewayNotReady
	}
	folders, err := g.client.QueryVirtualFoldersCompat(ctx)
	if err != nil {
		return nil, err
	}
	// Enrich item counts from FBZ admin libraries when available.
	adminCounts := make(map[string]int)
	if g.IsFBZ(ctx) {
		if adminLibs, aErr := g.client.GetAdminLibraries(ctx); aErr == nil {
			for _, al := range adminLibs {
				if key := normalizeLibraryIDKey(al.ID); key != "" {
					adminCounts[key] = al.ItemCount
				}
			}
		}
	}

	out := make([]MediaLibrary, 0, len(folders))
	for _, f := range folders {
		id := strings.TrimSpace(f.ItemID)
		if id == "" {
			id = strings.TrimSpace(f.ID)
		}
		if id == "" {
			continue
		}
		cnt := adminCounts[normalizeLibraryIDKey(id)]
		if cnt == 0 {
			if c, cErr := g.client.GetLibraryFolderTotal(ctx, id); cErr == nil {
				cnt = c
			}
		}
		out = append(out, MediaLibrary{
			ID:             id,
			Name:           strings.TrimSpace(f.Name),
			CollectionType: strings.TrimSpace(f.CollectionType),
			ItemCount:      cnt,
		})
	}
	return out, nil
}

func (g *EmbyMediaGateway) GetLibraryItemCount(ctx context.Context, libraryID string) (int, error) {
	if !g.Configured() {
		return 0, ErrGatewayNotReady
	}
	return g.client.GetLibraryFolderTotal(ctx, libraryID)
}

func (g *EmbyMediaGateway) ListLibraryPosterRefs(ctx context.Context, libraryID string, limit int) ([]MediaPosterRef, error) {
	if !g.Configured() {
		return nil, ErrGatewayNotReady
	}
	if limit <= 0 || limit > 24 {
		limit = 8
	}
	items, err := g.client.QueryItems(ctx, emby.ItemQueryOptions{
		ParentID:     libraryID,
		IncludeTypes: []string{"Movie", "Series"},
		Recursive:    true,
		Limit:        limit * 2,
		SortBy:       "DateCreated",
		SortOrder:    "Descending",
		Fields:       "PrimaryImageAspectRatio,DateCreated",
	})
	if err != nil {
		return nil, err
	}
	out := make([]MediaPosterRef, 0, limit)
	for _, it := range items {
		id := strings.TrimSpace(it.ID)
		if id == "" {
			continue
		}
		out = append(out, MediaPosterRef{
			ItemID:    id,
			Name:      strings.TrimSpace(it.Name),
			ImagePath: "Primary",
		})
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}

func (g *EmbyMediaGateway) FetchItemImage(ctx context.Context, itemID, imagePath string, maxWidth int) ([]byte, string, error) {
	if !g.Configured() {
		return nil, "", ErrGatewayNotReady
	}
	return g.client.FetchItemImageByPath(ctx, itemID, imagePath, maxWidth)
}

func (g *EmbyMediaGateway) FetchLibraryCover(ctx context.Context, libraryID string) ([]byte, string, error) {
	if !g.Configured() {
		return nil, "", ErrGatewayNotReady
	}
	return g.client.FetchLibraryCover(ctx, libraryID)
}

func (g *EmbyMediaGateway) UploadLibraryCover(ctx context.Context, libraryID string, data []byte, mimeType string) (string, error) {
	if !g.Configured() {
		return "", ErrGatewayNotReady
	}
	return g.client.UploadLibraryCover(ctx, libraryID, data, mimeType, g.IsFBZ(ctx))
}
