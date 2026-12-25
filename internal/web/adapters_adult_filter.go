package web

import (
	"context"
	"errors"
	"strings"
	"time"

	"mediahub-go/internal/domain/analytics"
	"mediahub-go/internal/gateway/emby"
)

const (
	adultLibraryCacheTTL = 5 * time.Minute
	adultItemsBatchSize  = 50
	adultItemFields      = "ProviderIds,Path,ParentId,OriginalTitle,SeriesId,SeriesName,SeasonId,OfficialRating,Genres,Tags,IsAdult"
)

var (
	errAdultFilterDegraded = errors.New("adult item filter degraded due to upstream error")

	_ analytics.AdultItemFilter = (*EmbyAnalyticsAdapter)(nil)
	_ analytics.AdultItemFilter = (*MultiEmbyAnalyticsAdapter)(nil)
)

type adultLibrarySnapshot struct {
	allIDs         map[string]struct{}
	adultIDs       map[string]struct{}
	adultLocations []string
}

func (a *EmbyAnalyticsAdapter) adultNow() time.Time {
	if a != nil && a.adultNowFn != nil {
		return a.adultNowFn()
	}
	return time.Now()
}

func virtualFolderIDs(vf emby.VirtualFolder) []string {
	var out []string
	for _, raw := range []string{vf.ItemID, vf.ID, vf.GUID} {
		v := strings.ToLower(strings.TrimSpace(raw))
		if v == "" {
			continue
		}
		dup := false
		for _, existing := range out {
			if existing == v {
				dup = true
				break
			}
		}
		if !dup {
			out = append(out, v)
		}
	}
	return out
}

// loadAdultLibrarySnapshot returns a cached snapshot of top-level library IDs,
// R18 library IDs, and normalized R18 library directory roots, plus whether the
// lookup degraded (GetVirtualFolders failed with no cached fallback snapshot).
// Transient upstream GetVirtualFolders failures are never cached for the
// 5-minute TTL so temporary outages degrade gracefully without poisoning future
// requests.
func (a *EmbyAnalyticsAdapter) loadAdultLibrarySnapshot(ctx context.Context) (adultLibrarySnapshot, bool) {
	if a == nil || a.client == nil || !a.client.Configured() {
		return adultLibrarySnapshot{adultIDs: defaultAdultParentIDs()}, false
	}
	now := a.adultNow()
	a.adultLibMu.Lock()
	if a.adultLibCached != nil && now.Sub(a.adultLibCachedAt) < adultLibraryCacheTTL {
		snap := *a.adultLibCached
		a.adultLibMu.Unlock()
		return snap, false
	}
	a.adultLibMu.Unlock()

	folders, err := a.client.GetVirtualFolders(ctx)
	if err != nil {
		a.adultLibMu.Lock()
		if a.adultLibCached != nil {
			snap := *a.adultLibCached
			a.adultLibMu.Unlock()
			return snap, false
		}
		a.adultLibMu.Unlock()
		return adultLibrarySnapshot{adultIDs: defaultAdultParentIDs()}, true
	}

	allIDs := make(map[string]struct{}, len(folders)*2)
	adultIDs := defaultAdultParentIDs()
	seenLoc := make(map[string]struct{})
	var adultLocations []string

	for _, vf := range folders {
		ids := virtualFolderIDs(vf)
		for _, id := range ids {
			allIDs[id] = struct{}{}
		}
		if !isAdultVirtualFolder(vf) {
			continue
		}
		for _, id := range ids {
			adultIDs[id] = struct{}{}
		}
		for _, loc := range vf.Locations {
			norm := normalizeAdultDirPath(loc)
			if norm == "" {
				continue
			}
			if _, dup := seenLoc[norm]; !dup {
				seenLoc[norm] = struct{}{}
				adultLocations = append(adultLocations, norm)
			}
		}
	}

	snap := adultLibrarySnapshot{
		allIDs:         allIDs,
		adultIDs:       adultIDs,
		adultLocations: adultLocations,
	}
	a.adultLibMu.Lock()
	a.adultLibCached = &snap
	a.adultLibCachedAt = now
	a.adultLibMu.Unlock()
	return snap, false
}

func (a *EmbyAnalyticsAdapter) batchGetItemsByIDs(ctx context.Context, ids []string) ([]emby.MediaItem, bool) {
	if a == nil || a.client == nil || !a.client.Configured() || len(ids) == 0 {
		return nil, false
	}
	deduped := make([]string, 0, len(ids))
	seen := make(map[string]struct{}, len(ids))
	for _, raw := range ids {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		key := strings.ToLower(trimmed)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		deduped = append(deduped, trimmed)
	}
	if len(deduped) == 0 {
		return nil, false
	}

	batchGetter, hasBatchGetter := a.client.(embyBatchItemGetter)
	out := make([]emby.MediaItem, 0, len(deduped))
	degraded := false
	for start := 0; start < len(deduped); start += adultItemsBatchSize {
		end := start + adultItemsBatchSize
		if end > len(deduped) {
			end = len(deduped)
		}
		chunk := deduped[start:end]
		if hasBatchGetter {
			items, err := batchGetter.GetItemsByIDs(ctx, chunk)
			if err != nil {
				degraded = true
				continue
			}
			out = append(out, items...)
			continue
		}
		items, err := a.client.QueryItems(ctx, emby.ItemQueryOptions{
			IDs:    chunk,
			Fields: adultItemFields,
		})
		if err != nil {
			degraded = true
			continue
		}
		out = append(out, items...)
	}
	return out, degraded
}

func isLegacyNumericItemID(id string) bool {
	s := strings.TrimSpace(id)
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// FilterAdultItems implements analytics.AdultItemFilter with two-tier R18
// classification:
//  1. Cached virtual-folder R18 library IDs + directory-bounded Locations roots.
//  2. Bulk item lookup via GetItemsByIDs (zero N+1) with legacy numeric ID
//     resolution fallback and up to 2 batch upward parent/series hops so
//     episodes whose Path is empty and whose ParentID points to a Season still
//     penetrate up to their Series and top-level LibraryID.
func (a *EmbyAnalyticsAdapter) FilterAdultItems(ctx context.Context, items []analytics.TopItemStat) (map[string]bool, error) {
	blocked := make(map[string]bool, len(items))
	if len(items) == 0 {
		return blocked, nil
	}

	origIDsByLower := make(map[string][]string, len(items))
	addOrig := func(lowerKey, raw string) {
		for _, existing := range origIDsByLower[lowerKey] {
			if existing == raw {
				return
			}
		}
		origIDsByLower[lowerKey] = append(origIDsByLower[lowerKey], raw)
	}
	markBlocked := func(lowerKey string) {
		if lowerKey == "" {
			return
		}
		blocked[lowerKey] = true
		for _, orig := range origIDsByLower[lowerKey] {
			blocked[orig] = true
		}
	}

	candidateIDs := make([]string, 0, len(items))
	candidateStats := make(map[string]analytics.TopItemStat, len(items))
	for _, stat := range items {
		trimmed := strings.TrimSpace(stat.ItemID)
		lowerKey := strings.ToLower(trimmed)
		if trimmed != "" {
			addOrig(lowerKey, trimmed)
			if stat.ItemID != trimmed {
				addOrig(lowerKey, stat.ItemID)
			}
		}
		if analytics.IsAdultTitleOrCode(stat.ItemName) {
			markBlocked(lowerKey)
			continue
		}
		if lowerKey == "" {
			continue
		}
		if _, dup := candidateStats[lowerKey]; !dup {
			candidateStats[lowerKey] = stat
			candidateIDs = append(candidateIDs, trimmed)
		}
	}

	if a == nil || a.client == nil || !a.client.Configured() || len(candidateIDs) == 0 {
		return blocked, nil
	}

	snap, snapDegraded := a.loadAdultLibrarySnapshot(ctx)
	degraded := snapDegraded

	itemsByID := make(map[string]emby.MediaItem, len(candidateIDs)*2)
	queriedIDs := make(map[string]struct{}, len(candidateIDs)*2)
	for _, cid := range candidateIDs {
		queriedIDs[strings.ToLower(cid)] = struct{}{}
	}
	fetchedItems, batchDegraded := a.batchGetItemsByIDs(ctx, candidateIDs)
	if batchDegraded {
		degraded = true
	}
	for _, it := range fetchedItems {
		if k := strings.ToLower(strings.TrimSpace(it.ID)); k != "" {
			itemsByID[k] = it
		}
	}

	// Map each candidate key to its resolved item key in itemsByID. For old-Emby
	// numeric IDs absent from the current server, bridge through ResolveLegacyItems.
	rootItemKey := make(map[string]string, len(candidateIDs))
	var legacyRows []analytics.LegacyItemRow
	for _, cid := range candidateIDs {
		lk := strings.ToLower(cid)
		if _, ok := itemsByID[lk]; ok {
			rootItemKey[lk] = lk
			continue
		}
		if isLegacyNumericItemID(cid) {
			stat := candidateStats[lk]
			legacyRows = append(legacyRows, analytics.LegacyItemRow{
				ItemID:   cid,
				ItemName: stat.ItemName,
				ItemType: stat.ItemType,
			})
		}
	}

	if len(legacyRows) > 0 {
		resolutions, legacyErr, err := a.resolveLegacyItems(ctx, legacyRows)
		if err != nil || legacyErr || ctx.Err() != nil {
			degraded = true
		}
		if len(resolutions) > 0 {
			var newlyResolved []string
			for _, row := range legacyRows {
				lk := strings.ToLower(strings.TrimSpace(row.ItemID))
				res, ok := resolutions[strings.TrimSpace(row.ItemID)]
				if !ok || !res.Mapped {
					continue
				}
				if analytics.IsAdultTitleOrCode(res.SeriesName) {
					markBlocked(lk)
					continue
				}
				target := strings.TrimSpace(res.ItemID)
				if target == "" {
					target = strings.TrimSpace(res.SeriesID)
				}
				if target == "" {
					continue
				}
				tk := strings.ToLower(target)
				rootItemKey[lk] = tk
				if _, seen := queriedIDs[tk]; !seen {
					queriedIDs[tk] = struct{}{}
					newlyResolved = append(newlyResolved, target)
				}
			}
			resolvedItems, resolvedDegraded := a.batchGetItemsByIDs(ctx, newlyResolved)
			if resolvedDegraded {
				degraded = true
			}
			for _, it := range resolvedItems {
				if k := strings.ToLower(strings.TrimSpace(it.ID)); k != "" {
					itemsByID[k] = it
				}
			}
		}
	}

	checkReachable := func(startKey string) (isAdult bool, frontier []string) {
		startItem, ok := itemsByID[startKey]
		if !ok {
			return false, nil
		}
		type nodeDepth struct {
			item  emby.MediaItem
			depth int
		}
		queue := []nodeDepth{{item: startItem, depth: 0}}
		visited := map[string]struct{}{startKey: {}}
		for len(queue) > 0 {
			curr := queue[0]
			queue = queue[1:]
			if isAdultEmbyItemWithLocations(curr.item, snap.adultIDs, snap.adultLocations) {
				return true, nil
			}
			if curr.depth >= 2 {
				continue
			}
			currID := strings.ToLower(strings.TrimSpace(curr.item.ID))
			for _, rawLink := range []string{curr.item.SeriesID, curr.item.SeasonID, curr.item.ParentID, curr.item.LibraryID} {
				trimmedLink := strings.TrimSpace(rawLink)
				if trimmedLink == "" {
					continue
				}
				lk := strings.ToLower(trimmedLink)
				if lk == currID {
					continue
				}
				if _, isAdultLib := snap.adultIDs[lk]; isAdultLib {
					return true, nil
				}
				if _, isKnownTopLib := snap.allIDs[lk]; isKnownTopLib {
					continue
				}
				if nextItem, loaded := itemsByID[lk]; loaded {
					if _, seen := visited[lk]; !seen {
						visited[lk] = struct{}{}
						queue = append(queue, nodeDepth{item: nextItem, depth: curr.depth + 1})
					}
				} else if _, alreadyQueried := queriedIDs[lk]; !alreadyQueried {
					frontier = append(frontier, trimmedLink)
				}
			}
		}
		return false, frontier
	}

	// Perform initial evaluation + up to 2 batch upward ancestor hops
	// (e.g. Episode -> Season/Series -> Series/Library).
	for hop := 0; hop <= 2; hop++ {
		var batchFrontier []string
		frontierSeen := make(map[string]struct{})
		for candKey, startKey := range rootItemKey {
			if blocked[candKey] {
				continue
			}
			adult, front := checkReachable(startKey)
			if adult {
				markBlocked(candKey)
				continue
			}
			if hop < 2 {
				for _, fID := range front {
					fk := strings.ToLower(fID)
					if _, dup := frontierSeen[fk]; !dup {
						frontierSeen[fk] = struct{}{}
						batchFrontier = append(batchFrontier, fID)
					}
				}
			}
		}
		if hop == 2 || len(batchFrontier) == 0 {
			break
		}
		for _, fID := range batchFrontier {
			queriedIDs[strings.ToLower(fID)] = struct{}{}
		}
		hopItems, hopDegraded := a.batchGetItemsByIDs(ctx, batchFrontier)
		if hopDegraded {
			degraded = true
		}
		for _, it := range hopItems {
			if k := strings.ToLower(strings.TrimSpace(it.ID)); k != "" {
				itemsByID[k] = it
			}
		}
	}

	if degraded || ctx.Err() != nil {
		return blocked, errAdultFilterDegraded
	}
	return blocked, nil
}

// FilterAdultItems implements analytics.AdultItemFilter on MultiEmbyAnalyticsAdapter
// by merging adult classifications across primary and extra providers. Partial
// blocked maps are preserved even when a sub-provider returns a degradation error,
// and the error is propagated so callers know not to cache degraded snapshots.
func (a *MultiEmbyAnalyticsAdapter) FilterAdultItems(ctx context.Context, items []analytics.TopItemStat) (map[string]bool, error) {
	out := make(map[string]bool)
	if a == nil || len(items) == 0 {
		return out, nil
	}
	var firstErr error
	apply := func(p analytics.EmbyProvider) {
		af, ok := p.(analytics.AdultItemFilter)
		if !ok || af == nil {
			return
		}
		res, err := af.FilterAdultItems(ctx, items)
		for k, v := range res {
			if v {
				out[k] = true
			}
		}
		if err != nil && firstErr == nil {
			firstErr = err
		}
	}
	apply(a.primary)
	for _, ex := range a.extra {
		apply(ex)
	}
	return out, firstErr
}
