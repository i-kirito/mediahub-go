package library

// emby_paging.go adds explicit Limit/StartIndex paging for the full-library
// Emby scans (dedupe / refiner / gap). Round-2 review item 6 flagged that
// these scans relied on Emby's default single-page behavior; production data
// (round-3 verification) shows the relevant libraries run 11k–69k items each
// (小姐姐 27,899 / 国产剧 69,370) and a whole-library Movie+Episode pull is
// ~209k items / ~150MB of raw JSON — far beyond the 256MB container budget if
// accumulated. The helpers below therefore:
//
//   - page with a large page size (1000 — no N+1 small pages),
//   - hand each page to a callback so callers convert raw items (heavy
//     MediaStreams/MediaSources payloads) into compact domain structs and drop
//     the raw page immediately,
//   - iterate per virtual folder when a scan needs the whole library, so
//     excluded libraries are skipped before any network call and no single
//     query can exceed the safety bound,
//   - fail loudly (never return partial inventories) past the safety bound.

import (
	"context"
	"fmt"
	"strings"
)

const (
	// embyScanPageSize is the per-request page size for full-library scans.
	embyScanPageSize = 1000

	// maxEmbyScanPages bounds each paging loop (100 × 1000 = 100k items per
	// query). Production's largest single library (国产剧, 69,370) fits with
	// headroom; exceeding it fails the scan instead of truncating silently.
	maxEmbyScanPages = 100
)

// forEachEmbyItemPage pages through every item matching q and hands each page
// to fn immediately. Raw pages are the caller's to transform and discard; this
// keeps peak memory at one page plus whatever compact domain structs the
// caller accumulates.
func (s *Service) forEachEmbyItemPage(ctx context.Context, q EmbyItemQuery, fn func(page []EmbyMediaItem) error) error {
	if s.emby == nil || !s.emby.Configured() {
		return ErrDependencyNotConfigured
	}
	for page := 0; page < maxEmbyScanPages; page++ {
		qp := q
		qp.StartIndex = page * embyScanPageSize
		qp.Limit = embyScanPageSize
		items, err := s.emby.ListItems(ctx, qp)
		if err != nil {
			return err
		}
		if len(items) > 0 {
			if err := fn(items); err != nil {
				return err
			}
		}
		if len(items) < embyScanPageSize {
			return nil
		}
	}
	return fmt.Errorf("emby 扫描超过上限（%d 页 × %d 条 = %d 条），请缩小媒体库范围后重试",
		maxEmbyScanPages, embyScanPageSize, maxEmbyScanPages*embyScanPageSize)
}

// listAllEmbyItems pages through every item matching q and accumulates the
// raw results. Only use this for queries known to stay small (series lists,
// per-series episodes); full-library scans must use forEachEmbyItemPage or
// scanEmbyLibraries so raw pages are dropped as they are consumed.
func (s *Service) listAllEmbyItems(ctx context.Context, q EmbyItemQuery) ([]EmbyMediaItem, error) {
	var out []EmbyMediaItem
	err := s.forEachEmbyItemPage(ctx, q, func(page []EmbyMediaItem) error {
		out = append(out, page...)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// scanEmbyLibraries iterates the virtual folders and invokes fn(lib, q) for
// each included library; fn runs its own paged query via
// forEachEmbyItemPage(ctx, q, transform). excluded (lowercased names and ids)
// and includeIDs (when non-empty, an allowlist of folder ids) filter
// libraries before any item fetch. When the folder listing is unavailable or
// empty (odd configs, test fakes), fn receives one synthetic empty library
// plus a ParentId-less query so the old global-query behavior is preserved.
func (s *Service) scanEmbyLibraries(ctx context.Context, excluded map[string]struct{}, includeIDs []string, includeTypes []string, fn func(lib EmbyLibrary, q EmbyItemQuery) error) error {
	if s.emby == nil || !s.emby.Configured() {
		return ErrDependencyNotConfigured
	}
	allow := make(map[string]struct{}, len(includeIDs))
	for _, id := range includeIDs {
		if trimmed := strings.TrimSpace(id); trimmed != "" {
			allow[trimmed] = struct{}{}
		}
	}
	folders, err := s.emby.GetVirtualFolders(ctx)
	if err != nil || len(folders) == 0 {
		// Folder listing unavailable/empty: fall back to a single global
		// (ParentId-less) pass, preserving the pre-paging scan behavior.
		return fn(EmbyLibrary{}, EmbyItemQuery{IncludeTypes: includeTypes, Recursive: true})
	}
	for _, lib := range folders {
		if len(allow) > 0 {
			if _, ok := allow[lib.ID]; !ok {
				continue
			}
		}
		if _, skip := excluded[strings.ToLower(strings.TrimSpace(lib.Name))]; skip {
			continue
		}
		if _, skip := excluded[strings.ToLower(strings.TrimSpace(lib.ID))]; skip {
			continue
		}
		q := EmbyItemQuery{
			ParentID:     lib.ID,
			IncludeTypes: includeTypes,
			Recursive:    true,
		}
		if err := fn(lib, q); err != nil {
			return err
		}
	}
	return nil
}
