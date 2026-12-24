package library

// emby_paging_test.go verifies the full-library Emby scans page through
// Limit/StartIndex instead of relying on the server's default single-page cap
// (round-2 review item 6: libraries >10k items were silently truncated).

import (
	"context"
	"errors"
	"sync"
	"testing"

	"mediahub-go/internal/gateway/emby"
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
	total := embyScanPageSize*2 + embyScanPageSize/2
	emby := &pagingEmby{items: makeItems(total, "m")}
	svc := NewService(WithEmbyClient(emby))
	items, err := svc.listAllEmbyItems(context.Background(), EmbyItemQuery{
		IncludeTypes: []string{"Movie"},
		Recursive:    true,
	})
	if err != nil {
		t.Fatalf("listAllEmbyItems: %v", err)
	}
	if len(items) != total {
		t.Fatalf("expected all %d items, got %d", total, len(items))
	}
	// 2.5 pages => 3 requests, last one short.
	if got := emby.pageCount(); got != 3 {
		t.Fatalf("expected 3 page requests, got %d", got)
	}
	if !emby.allRequestsUsePaging() {
		t.Fatalf("expected every request to carry Limit=%d (no small pages)", embyScanPageSize)
	}
	// StartIndex must advance by full pages.
	emby.mu.Lock()
	defer emby.mu.Unlock()
	if emby.requests[0].StartIndex != 0 || emby.requests[1].StartIndex != embyScanPageSize || emby.requests[2].StartIndex != embyScanPageSize*2 {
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
	// 1.5 pages: prove the dedupe scan consumes every page instead of
	// stopping at Emby's default single-page cap.
	total := embyScanPageSize + embyScanPageSize/2
	mgr := openTestDB(t)
	emby := &pagingEmby{items: makeItems(total, "m")}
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
	if res.TotalItemsScanned != total {
		t.Fatalf("expected dedupe scan to see all %d items, got %d (pages=%d)", total, res.TotalItemsScanned, emby.pageCount())
	}
	if got := emby.pageCount(); got != 2 {
		t.Fatalf("expected 2 page requests for %d items, got %d", total, got)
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
	// Two libraries: 2.5 pages each. One excluded by name => only the other
	// is fetched, in 3 pages.
	total := embyScanPageSize*2 + embyScanPageSize/2
	emby := &libPagingEmby{
		libraries: []EmbyLibrary{
			{ID: "lib-keep", Name: "Movies", CollectionType: "movies"},
			{ID: "lib-skip", Name: "Excluded", CollectionType: "movies"},
		},
		byLib: map[string][]EmbyMediaItem{
			"lib-keep": makeItems(total, "k"),
			"lib-skip": makeItems(total, "s"),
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
	if n != total {
		t.Fatalf("expected %d stored refiner items, got %d", total, n)
	}
}

func TestDedupeScanPerLibraryFilterAndPaging(t *testing.T) {
	mgr := openTestDB(t)
	totalA := embyScanPageSize + embyScanPageSize/2
	emby := &libPagingEmby{
		libraries: []EmbyLibrary{
			{ID: "lib-a", Name: "A", CollectionType: "movies"},
			{ID: "lib-b", Name: "B", CollectionType: "movies"},
		},
		byLib: map[string][]EmbyMediaItem{
			"lib-a": makeItems(totalA, "a"),
			"lib-b": makeItems(embyScanPageSize, "b"),
		},
	}
	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		WithEmbyClient(emby),
	)
	if err := svc.EnsureSchema(context.Background()); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}
	// Library filter limits the scan to lib-a (2 pages).
	res, err := svc.ScanDedupe(context.Background(), DedupeScanRequest{LibraryIDs: []string{"lib-a"}})
	if err != nil {
		t.Fatalf("ScanDedupe: %v", err)
	}
	if res.TotalItemsScanned != totalA {
		t.Fatalf("expected %d scanned items from lib-a, got %d", totalA, res.TotalItemsScanned)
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

// adaptivePagedEmby implements EmbyPagedClient and simulates dense pages whose
// JSON payload exceeds the HTTP body cap when Limit > maxSafeLimit.
type adaptivePagedEmby struct {
	mu           sync.Mutex
	items        []EmbyMediaItem
	maxSafeLimit int
	denseStart   int
	requests     []EmbyItemQuery
}

func (f *adaptivePagedEmby) Configured() bool          { return true }
func (f *adaptivePagedEmby) Ping(context.Context) error { return nil }
func (f *adaptivePagedEmby) GetVirtualFolders(context.Context) ([]EmbyLibrary, error) {
	return nil, nil
}
func (f *adaptivePagedEmby) ListItems(ctx context.Context, q EmbyItemQuery) ([]EmbyMediaItem, error) {
	items, _, err := f.ListItemsPage(ctx, q)
	return items, err
}
func (f *adaptivePagedEmby) ListItemsPage(_ context.Context, q EmbyItemQuery) ([]EmbyMediaItem, int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = append(f.requests, q)
	if f.maxSafeLimit > 0 && q.StartIndex >= f.denseStart && q.Limit > f.maxSafeLimit {
		return nil, 0, emby.ErrResponseBodyTooLarge
	}
	start := q.StartIndex
	if start < 0 {
		start = 0
	}
	limit := q.Limit
	if limit <= 0 {
		limit = len(f.items)
	}
	if start >= len(f.items) {
		return []EmbyMediaItem{}, len(f.items), nil
	}
	end := start + limit
	if end > len(f.items) {
		end = len(f.items)
	}
	out := make([]EmbyMediaItem, end-start)
	copy(out, f.items[start:end])
	return out, len(f.items), nil
}
func (f *adaptivePagedEmby) GetItemDetail(context.Context, string) (*EmbyMediaItem, error) {
	return nil, ErrNotFound
}
func (f *adaptivePagedEmby) RefreshItem(context.Context, string) error { return nil }

func TestForEachEmbyItemPageStopsOnTotalRecordCount(t *testing.T) {
	// Exact multiple of embyScanPageSize with EmbyPagedClient: stops on
	// TotalRecordCount without issuing a wasted trailing empty request.
	total := embyScanPageSize * 2
	client := &adaptivePagedEmby{items: makeItems(total, "t")}
	svc := NewService(WithEmbyClient(client))
	items, err := svc.listAllEmbyItems(context.Background(), EmbyItemQuery{IncludeTypes: []string{"Movie"}, Recursive: true})
	if err != nil {
		t.Fatalf("listAllEmbyItems: %v", err)
	}
	if len(items) != total {
		t.Fatalf("got %d items, want %d", len(items), total)
	}
	if len(client.requests) != 2 {
		t.Fatalf("expected 2 requests (stopped via TotalRecordCount), got %d", len(client.requests))
	}
}

func TestRefinerSyncAdaptivePageHalvingOnBodyTooLarge(t *testing.T) {
	mgr := openTestDB(t)
	total := embyScanPageSize*2 + 120
	client := &adaptivePagedEmby{
		items:        makeItems(total, "eu"),
		denseStart:   embyScanPageSize,
		maxSafeLimit: 250,
	}
	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		WithEmbyClient(client),
	)
	if err := svc.EnsureSchema(context.Background()); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}
	if err := svc.syncRefinerItemsFromEmby(context.Background()); err != nil {
		t.Fatalf("syncRefinerItemsFromEmby should recover via adaptive halving: %v", err)
	}
	var stored int
	if err := mgr.MediaHub.Reader.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM refiner_items`).Scan(&stored); err != nil {
		t.Fatalf("count: %v", err)
	}
	if stored != total {
		t.Fatalf("expected all %d items stored after adaptive halving, got %d", total, stored)
	}
	// Verify StartIndex=embyScanPageSize failed at 500 and retried at 250.
	sawRetry := false
	for i := 1; i < len(client.requests); i++ {
		prev, cur := client.requests[i-1], client.requests[i]
		if prev.StartIndex == embyScanPageSize && cur.StartIndex == embyScanPageSize && cur.Limit < prev.Limit {
			sawRetry = true
			break
		}
	}
	if !sawRetry {
		t.Fatalf("expected adaptive retry with smaller Limit at StartIndex=%d; requests=%+v", embyScanPageSize, client.requests)
	}
}

func TestForEachEmbyItemPagePropagatesBodyTooLargeAtFloor(t *testing.T) {
	client := &adaptivePagedEmby{
		items:        makeItems(100, "huge"),
		denseStart:   0,
		maxSafeLimit: 1, // even minEmbyScanPageSize exceeds cap
	}
	svc := NewService(WithEmbyClient(client))
	_, err := svc.listAllEmbyItems(context.Background(), EmbyItemQuery{IncludeTypes: []string{"Movie"}})
	if !errors.Is(err, emby.ErrResponseBodyTooLarge) {
		t.Fatalf("expected ErrResponseBodyTooLarge at page-size floor, got %v", err)
	}
}

func TestForEachEmbyItemPageContextCanceledAndFloorCapacity(t *testing.T) {
	if maxEmbyScanRequests < maxEmbyScanItems/minEmbyScanPageSize {
		t.Fatalf("maxEmbyScanRequests (%d) must cover maxEmbyScanItems/minEmbyScanPageSize (%d)",
			maxEmbyScanRequests, maxEmbyScanItems/minEmbyScanPageSize)
	}
	client := &adaptivePagedEmby{items: makeItems(100, "c")}
	svc := NewService(WithEmbyClient(client))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := svc.listAllEmbyItems(ctx, EmbyItemQuery{IncludeTypes: []string{"Movie"}})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	if len(client.requests) != 0 {
		t.Fatalf("expected 0 requests when context is already canceled, got %d", len(client.requests))
	}
}
