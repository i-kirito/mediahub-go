package library

// emby_paging.go adds explicit Limit/StartIndex paging for the full-library
// Emby scans (dedupe / refiner / gap). Round-2 review item 6 flagged that
// these scans relied on Emby's default single-page behavior; production data
// (round-3 verification) shows the relevant libraries run 11k–69k items each
// (小姐姐 27,899 / 国产剧 69,370) and a whole-library Movie+Episode pull is
// ~209k items / ~150MB of raw JSON — far beyond the 256MB container budget if
// accumulated. The helpers below therefore:
//
//   - page with a bounded page size (500, adaptively halved down to 25 if a
//     single dense page exceeds the 16 MiB body cap — no N+1 small pages),
//   - hand each page to a callback so callers convert raw items (heavy
//     MediaStreams/MediaSources payloads) into compact domain structs and drop
//     the raw page immediately,
//   - iterate per virtual folder when a scan needs the whole library, so
//     excluded libraries are skipped before any network call and no single
//     query can exceed the safety bound,
//   - fail loudly (never return partial inventories) past the safety bound.

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"mediahub-go/internal/gateway/emby"
)

const (
	// embyScanPageSize is the per-request page size for full-library scans.
	// Kept at 500 (down from 1000) so metadata-dense libraries (e.g. multi-sub
	// TV episodes returning ~15–23 KB/item with duplicated MediaSources +
	// MediaStreams) stay comfortably under the 16 MiB Emby client body cap.
	embyScanPageSize = 500

	// minEmbyScanPageSize is the adaptive halving floor if an unusually dense
	// page still exceeds the Emby client's per-response body cap.
	minEmbyScanPageSize = 25

	// maxEmbyScanPages bounds each paging loop at the nominal page size
	// (400 × 500 = 200k items per query). Production's largest single library
	// (国产剧, ~66k–69k) fits with 3× headroom; exceeding it fails loudly
	// instead of silently truncating.
	maxEmbyScanPages = 400

	// maxEmbyScanItems is the hard per-query item ceiling.
	maxEmbyScanItems = maxEmbyScanPages * embyScanPageSize

	// maxEmbyScanRequests is the hard safety bound on total HTTP requests per
	// query (including adaptive page-size retries) to prevent infinite loops on
	// malformed server responses. Sized to cover maxEmbyScanItems even if
	// adaptive halving drops to minEmbyScanPageSize (200k / 25 = 8000 + headroom).
	maxEmbyScanRequests = (maxEmbyScanItems / minEmbyScanPageSize) + 64
)

func isEmbyResponseBodyTooLarge(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, emby.ErrResponseBodyTooLarge) {
		return true
	}
	return strings.Contains(strings.ToLower(err.Error()), "response body too large")
}

// forEachEmbyItemPage pages through every item matching q and hands each page
// to fn immediately. Raw pages are the caller's to transform and discard; this
// keeps peak memory at one page plus whatever compact domain structs the
// caller accumulates. If any page triggers emby.ErrResponseBodyTooLarge, the
// page size is adaptively halved (down to minEmbyScanPageSize) and retried at
// the same StartIndex.
func (s *Service) forEachEmbyItemPage(ctx context.Context, q EmbyItemQuery, fn func(page []EmbyMediaItem) error) error {
	if s.emby == nil || !s.emby.Configured() {
		return ErrDependencyNotConfigured
	}
	pagedClient, hasPaged := s.emby.(EmbyPagedClient)

	startIndex := q.StartIndex
	if startIndex < 0 {
		startIndex = 0
	}
	pageSize := embyScanPageSize
	if q.Limit > 0 && q.Limit < pageSize {
		pageSize = q.Limit
	}
	fetched := 0

	for reqCount := 0; reqCount < maxEmbyScanRequests; reqCount++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		qp := q
		qp.StartIndex = startIndex
		qp.Limit = pageSize

		var (
			items []EmbyMediaItem
			total int
			err   error
		)
		if hasPaged {
			items, total, err = pagedClient.ListItemsPage(ctx, qp)
		} else {
			items, err = s.emby.ListItems(ctx, qp)
		}
		if err != nil {
			if isEmbyResponseBodyTooLarge(err) && pageSize > minEmbyScanPageSize {
				nextSize := pageSize / 2
				if nextSize < minEmbyScanPageSize {
					nextSize = minEmbyScanPageSize
				}
				pageSize = nextSize
				continue
			}
			return err
		}
		if len(items) == 0 {
			return nil
		}
		fetched += len(items)
		if fetched > maxEmbyScanItems {
			return fmt.Errorf("emby 扫描超过上限（%d 页 × %d 条 = %d 条），请缩小媒体库范围后重试",
				maxEmbyScanPages, embyScanPageSize, maxEmbyScanItems)
		}
		if err := fn(items); err != nil {
			return err
		}
		startIndex += len(items)
		if len(items) < pageSize {
			return nil
		}
		if total > 0 && startIndex >= total {
			return nil
		}
	}
	return fmt.Errorf("emby 扫描超过上限（请求 %d 次，上限 %d 条），请缩小媒体库范围后重试",
		maxEmbyScanRequests, maxEmbyScanItems)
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
