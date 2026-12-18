package library

// emby_paging_test.go verifies the full-library Emby scans page through
// Limit/StartIndex instead of relying on the server's default single-page cap
// (round-2 review item 6: libraries >10k items were silently truncated).

import (
	"context"
	"sync"
	"testing"
)

// pagingEmby is a ListItems fake that honours StartIndex/Limit like the real
// Emby /Items endpoint, and records the page requests it received.
type pagingEmby struct {
	mu       sync.Mutex
	items    []EmbyMediaItem
	requests []EmbyItemQuery
}

func (f *pagingEmby) Configured() bool             { return true }
func (f *pagingEmby) Ping(_ context.Context) error { return nil }
func (f *pagingEmby) GetVirtualFolders(_ context.Context) ([]EmbyLibrary, error) {
	return nil, nil
}
func (f *pagingEmby) ListItems(_ context.Context, q EmbyItemQuery) ([]EmbyMediaItem, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = append(f.requests, q)
	start := q.StartIndex
	if start < 0 {
		start = 0
	}
	limit := q.Limit
	if limit <= 0 {
		limit = len(f.items)
	}
	if start >= len(f.items) {
		return []EmbyMediaItem{}, nil
	}
	end := start + limit
	if end > len(f.items) {
		end = len(f.items)
	}
	out := make([]EmbyMediaItem, end-start)
	copy(out, f.items[start:end])
	return out, nil
}
func (f *pagingEmby) GetItemDetail(_ context.Context, id string) (*EmbyMediaItem, error) {
	return nil, ErrNotFound
}
func (f *pagingEmby) RefreshItem(_ context.Context, _ string) error { return nil }

func (f *pagingEmby) pageCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.requests)
}

func (f *pagingEmby) allRequestsUsePaging() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, q := range f.requests {
		if q.Limit != embyScanPageSize {
			return false
		}
	}
	return true
}

func makeItems(n int, prefix string) []EmbyMediaItem {
	out := make([]EmbyMediaItem, 0, n)
	for i := 0; i < n; i++ {
		out = append(out, EmbyMediaItem{
			ID:          prefix + "-" + itoaLocal(i),
			Name:        prefix + " " + itoaLocal(i),
			Type:        "Movie",
			LibraryID:   "lib-1",
			LibraryName: "Movies",
		})
	}
	return out
}

func itoaLocal(v int) string {
	if v == 0 {
		return "0"
	}
	digits := ""
	for v > 0 {
		digits = string(rune('0'+v%10)) + digits
		v /= 10
	}
	return digits
}

func TestListAllEmbyItemsPagesThroughLargeLibrary(t *testing.T) {
	emby := &pagingEmby{items: makeItems(2500, "m")}
	svc := NewService(WithEmbyClient(emby))
	items, err := svc.listAllEmbyItems(context.Background(), EmbyItemQuery{
		IncludeTypes: []string{"Movie"},
		Recursive:    true,
	})
	if err != nil {
		t.Fatalf("listAllEmbyItems: %v", err)
	}
	if len(items) != 2500 {
		t.Fatalf("expected all 2500 items, got %d", len(items))
	}
	// 2500 items => pages of 1000/1000/500 => 3 requests, last one short.
	if got := emby.pageCount(); got != 3 {
		t.Fatalf("expected 3 page requests, got %d", got)
	}
	if !emby.allRequestsUsePaging() {
		t.Fatalf("expected every request to carry Limit=%d (no small pages)", embyScanPageSize)
	}
	// StartIndex must advance by full pages.
	emby.mu.Lock()
	defer emby.mu.Unlock()
	if emby.requests[0].StartIndex != 0 || emby.requests[1].StartIndex != 1000 || emby.requests[2].StartIndex != 2000 {
		t.Fatalf("unexpected StartIndex sequence: %d/%d/%d",
			emby.requests[0].StartIndex, emby.requests[1].StartIndex, emby.requests[2].StartIndex)
	}
}

func TestListAllEmbyItemsStopsOnShortPage(t *testing.T) {
	// Exactly one full page => the loop must issue a second (empty) request
	// and stop, not keep paging forever.
	emby := &pagingEmby{items: makeItems(embyScanPageSize, "m")}
	svc := NewService(WithEmbyClient(emby))
	items, err := svc.listAllEmbyItems(context.Background(), EmbyItemQuery{IncludeTypes: []string{"Movie"}})
	if err != nil {
		t.Fatalf("listAllEmbyItems: %v", err)
	}
	if len(items) != embyScanPageSize {
		t.Fatalf("expected %d items, got %d", embyScanPageSize, len(items))
	}
	if got := emby.pageCount(); got != 2 {
		t.Fatalf("expected 2 page requests (full page + empty), got %d", got)
	}
}

func TestListAllEmbyItemsFailsLoudlyBeyondCap(t *testing.T) {
	// More than maxEmbyScanPages full pages => explicit error, never partial.
	emby := &pagingEmby{items: makeItems((maxEmbyScanPages+1)*embyScanPageSize, "m")}
	svc := NewService(WithEmbyClient(emby))
	if _, err := svc.listAllEmbyItems(context.Background(), EmbyItemQuery{IncludeTypes: []string{"Movie"}}); err == nil {
		t.Fatalf("expected exceeding the page cap to fail loudly")
	}
}

func TestDedupeScanSeesItemsBeyondDefaultCap(t *testing.T) {
	// 1500 items: prove the dedupe scan consumes every page instead of
	// stopping at Emby's default single-page cap.
	mgr := openTestDB(t)
	emby := &pagingEmby{items: makeItems(1500, "m")}
	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		WithEmbyClient(emby),
	)
	if err := svc.EnsureSchema(context.Background()); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}
	res, err := svc.ScanDedupe(context.Background(), DedupeScanRequest{})
	if err != nil {
		t.Fatalf("ScanDedupe: %v", err)
	}
	if res.TotalItemsScanned != 1500 {
		t.Fatalf("expected dedupe scan to see all 1500 items, got %d (pages=%d)", res.TotalItemsScanned, emby.pageCount())
	}
	if got := emby.pageCount(); got != 2 {
		t.Fatalf("expected 2 page requests for 1500 items, got %d", got)
	}
}

func TestRefinerSyncSeesItemsBeyondDefaultCap(t *testing.T) {
	mgr := openTestDB(t)
	emby := &pagingEmby{items: makeItems(1200, "m")}
	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		WithEmbyClient(emby),
	)
	if err := svc.EnsureSchema(context.Background()); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}
	if err := svc.syncRefinerItemsFromEmby(context.Background()); err != nil {
		t.Fatalf("syncRefinerItemsFromEmby: %v", err)
	}
	stored, err := mgr.MediaHub.Reader.QueryContext(context.Background(), `SELECT COUNT(*) FROM refiner_items`)
	if err != nil {
		t.Fatalf("count: %v", err)
	}
	defer stored.Close()
	var n int
	if stored.Next() {
		_ = stored.Scan(&n)
	}
	if n != 1200 {
		t.Fatalf("expected refiner sync to store all 1200 items, got %d", n)
	}
}

// libPagingEmby honours ParentId scoping like the real Emby /Items endpoint
// and reports virtual folders, exercising the per-library scan path.
type libPagingEmby struct {
	mu        sync.Mutex
	libraries []EmbyLibrary
	byLib     map[string][]EmbyMediaItem // library id -> items
	requests  []EmbyItemQuery
}

func (f *libPagingEmby) Configured() bool             { return true }
func (f *libPagingEmby) Ping(_ context.Context) error { return nil }
func (f *libPagingEmby) GetVirtualFolders(_ context.Context) ([]EmbyLibrary, error) {
	return f.libraries, nil
}
func (f *libPagingEmby) ListItems(_ context.Context, q EmbyItemQuery) ([]EmbyMediaItem, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = append(f.requests, q)
	var pool []EmbyMediaItem
	if q.ParentID != "" {
		pool = f.byLib[q.ParentID]
	} else {
		for _, items := range f.byLib {
			pool = append(pool, items...)
		}
	}
	typeSet := make(map[string]bool, len(q.IncludeTypes))
	for _, t := range q.IncludeTypes {
		typeSet[t] = true
	}
	var filtered []EmbyMediaItem
	for _, it := range pool {
		if len(typeSet) > 0 && !typeSet[it.Type] {
			continue
		}
		filtered = append(filtered, it)
	}
	start := q.StartIndex
	limit := q.Limit
	if limit <= 0 {
		limit = len(filtered)
	}
	if start >= len(filtered) {
		return []EmbyMediaItem{}, nil
	}
	end := start + limit
	if end > len(filtered) {
		end = len(filtered)
	}
	out := make([]EmbyMediaItem, end-start)
	copy(out, filtered[start:end])
	if q.ParentID != "" {
		// Mirror the adapter mapping (LibraryID = item ParentID): items under
		// a scoped query belong to the queried folder.
		for i := range out {
			out[i].LibraryID = q.ParentID
		}
	}
	return out, nil
}
func (f *libPagingEmby) GetItemDetail(_ context.Context, _ string) (*EmbyMediaItem, error) {
	return nil, ErrNotFound
}
func (f *libPagingEmby) RefreshItem(_ context.Context, _ string) error { return nil }

func (f *libPagingEmby) requestCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.requests)
}

func TestRefinerSyncPerLibraryPagingAndExclusion(t *testing.T) {
	mgr := openTestDB(t)
	// Two libraries: 2500 items each. One excluded by name => only the other
	// is fetched, in 3 pages of 1000/1000/500.
	emby := &libPagingEmby{
		libraries: []EmbyLibrary{
			{ID: "lib-keep", Name: "Movies", CollectionType: "movies"},
			{ID: "lib-skip", Name: "Excluded", CollectionType: "movies"},
		},
		byLib: map[string][]EmbyMediaItem{
			"lib-keep": makeItems(2500, "k"),
			"lib-skip": makeItems(2500, "s"),
		},
	}
	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		WithEmbyClient(emby),
	)
	if err := svc.EnsureSchema(context.Background()); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}
	ctx := context.Background()
	if _, err := svc.SaveRefinerConfig(ctx, RefinerConfig{ExcludedLibraries: []string{"excluded"}}); err != nil {
		t.Fatalf("SaveRefinerConfig: %v", err)
	}
	if err := svc.syncRefinerItemsFromEmby(ctx); err != nil {
		t.Fatalf("sync: %v", err)
	}
	if got := emby.requestCount(); got != 3 {
		t.Fatalf("expected 3 paged requests for the included library, got %d", got)
	}
	emby.mu.Lock()
	for _, q := range emby.requests {
		if q.ParentID != "lib-keep" {
			t.Fatalf("excluded library was queried: %+v", q)
		}
	}
	emby.mu.Unlock()

	rows, err := mgr.MediaHub.Reader.QueryContext(context.Background(), `SELECT COUNT(*) FROM refiner_items`)
	if err != nil {
		t.Fatalf("count: %v", err)
	}
	defer rows.Close()
	var n int
	if rows.Next() {
		_ = rows.Scan(&n)
	}
	if n != 2500 {
		t.Fatalf("expected 2500 stored refiner items, got %d", n)
	}
}

func TestDedupeScanPerLibraryFilterAndPaging(t *testing.T) {
	mgr := openTestDB(t)
	emby := &libPagingEmby{
		libraries: []EmbyLibrary{
			{ID: "lib-a", Name: "A", CollectionType: "movies"},
			{ID: "lib-b", Name: "B", CollectionType: "movies"},
		},
		byLib: map[string][]EmbyMediaItem{
			"lib-a": makeItems(1500, "a"),
			"lib-b": makeItems(800, "b"),
		},
	}
	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		WithEmbyClient(emby),
	)
	if err := svc.EnsureSchema(context.Background()); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}
	// Library filter limits the scan to lib-a (2 pages: 1000 + 500).
	res, err := svc.ScanDedupe(context.Background(), DedupeScanRequest{LibraryIDs: []string{"lib-a"}})
	if err != nil {
		t.Fatalf("ScanDedupe: %v", err)
	}
	if res.TotalItemsScanned != 1500 {
		t.Fatalf("expected 1500 scanned items from lib-a, got %d", res.TotalItemsScanned)
	}
	if got := emby.requestCount(); got != 2 {
		t.Fatalf("expected 2 paged requests for lib-a, got %d", got)
	}
	emby.mu.Lock()
	defer emby.mu.Unlock()
	for _, q := range emby.requests {
		if q.ParentID != "lib-a" {
			t.Fatalf("non-selected library queried: %+v", q)
		}
	}
}
