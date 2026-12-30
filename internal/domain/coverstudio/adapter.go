package coverstudio

import (
	"context"
	"strings"
	"sync"
	"time"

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
	missingIdx := make([]int, 0, len(folders))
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
			missingIdx = append(missingIdx, len(out))
		}
		out = append(out, MediaLibrary{
			ID:             id,
			Name:           strings.TrimSpace(f.Name),
			CollectionType: strings.TrimSpace(f.CollectionType),
			ItemCount:      cnt,
		})
	}
	// Enrich any missing item counts concurrently with bounded parallelism & short
	// per-library timeout so opening Cover Studio on 15+ libraries never blocks serially.
	if len(missingIdx) > 0 {
		countCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
		defer cancel()
		sem := make(chan struct{}, 4)
		var wg sync.WaitGroup
		for _, idx := range missingIdx {
			i := idx
			libID := out[i].ID
			wg.Add(1)
			go func() {
				defer wg.Done()
				select {
				case sem <- struct{}{}:
					defer func() { <-sem }()
				case <-countCtx.Done():
					return
				}
				perCtx, perCancel := context.WithTimeout(countCtx, 2500*time.Millisecond)
				defer perCancel()
				if c, cErr := g.client.GetLibraryFolderTotal(perCtx, libID); cErr == nil && c > 0 {
					out[i].ItemCount = c
				}
			}()
		}
		wg.Wait()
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
	return g.ListLibraryPosterRefsSorted(ctx, libraryID, limit, "DateCreated")
}

func (g *EmbyMediaGateway) ListLibraryPosterRefsSorted(ctx context.Context, libraryID string, limit int, sortBy string) ([]MediaPosterRef, error) {
	if !g.Configured() {
		return nil, ErrGatewayNotReady
	}
	if limit <= 0 || limit > 24 {
		limit = 8
	}
	switch sortBy {
	case "Random", "DateCreated", "PremiereDate":
	default:
		sortBy = "DateCreated"
	}
	items, err := g.client.QueryItems(ctx, emby.ItemQueryOptions{
		ParentID:     libraryID,
		IncludeTypes: []string{"Movie", "Series"},
		Recursive:    true,
		Limit:        limit * 3,
		SortBy:       sortBy,
		SortOrder:    "Descending",
		Fields:       "PrimaryImageAspectRatio,DateCreated,BackdropImageTags",
	})
	if err != nil {
		return nil, err
	}
	// Fallback for non-Movie/Series libraries (e.g. Music, BoxSet, MusicVideo, Mixed, Photo).
	if len(items) == 0 {
		fallback, fErr := g.client.QueryItems(ctx, emby.ItemQueryOptions{
			ParentID:  libraryID,
			Recursive: true,
			Limit:     limit * 3,
			SortBy:    sortBy,
			SortOrder: "Descending",
			Fields:    "PrimaryImageAspectRatio,DateCreated,BackdropImageTags",
		})
		if fErr == nil && len(fallback) > 0 {
			items = fallback
		}
	}

	// Prioritize items that report Primary or Backdrop image tags so image fetches succeed on first try.
	withTag := make([]MediaPosterRef, 0, limit)
	withoutTag := make([]MediaPosterRef, 0, limit)
	seen := make(map[string]bool, len(items))
	for _, it := range items {
		id := strings.TrimSpace(it.ID)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		ref := MediaPosterRef{
			ItemID:    id,
			Name:      strings.TrimSpace(it.Name),
			ImagePath: "Primary",
		}
		hasBackdrop := len(it.BackdropImageTags) > 0 && strings.TrimSpace(it.BackdropImageTags[0]) != ""
		if hasBackdrop {
			ref.BackdropImagePath = "Backdrop/0"
		}
		hasPrimary := it.ImageTags != nil && strings.TrimSpace(it.ImageTags["Primary"]) != ""
		if hasPrimary || hasBackdrop {
			withTag = append(withTag, ref)
		} else {
			withoutTag = append(withoutTag, ref)
		}
	}
	out := make([]MediaPosterRef, 0, limit)
	for _, ref := range withTag {
		out = append(out, ref)
		if len(out) >= limit {
			return out, nil
		}
	}
	for _, ref := range withoutTag {
		out = append(out, ref)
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
