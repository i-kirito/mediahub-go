package community

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"mediahub-go/internal/domain/resources"
)

type countingMPAutoStatus struct {
	mpCalls atomic.Int32
}

func (c *countingMPAutoStatus) MoviePilotStatuses(context.Context) (map[string]map[string]any, error) {
	c.mpCalls.Add(1)
	return map[string]map[string]any{
		"movie:1001:0": {"state": "R"},
		"movie:1002:0": {"state": "R"},
		"movie:1003:0": {"state": "R"},
	}, nil
}

func (c *countingMPAutoStatus) HDHiveResults(context.Context, AutoStatusItem) ([]map[string]any, error) {
	return nil, nil
}

func TestAutoStatusHourlyCacheAndStaggeredMultiItemProbe(t *testing.T) {
	nowVal := time.Date(2026, 12, 22, 11, 0, 0, 0, time.UTC)
	var nowMu atomic.Value
	nowMu.Store(nowVal)

	mpProv := &countingMPAutoStatus{}
	var hdCalls atomic.Int32

	svc := NewService(
		WithClock(func() time.Time { return nowMu.Load().(time.Time) }),
		WithAutoStatusProvider(mpProv),
	)
	svc.autoStatusCache.staggerGap = 25 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	svc.setAutoStatusWorkerContext(ctx)

	svc.AttachResourceRouter(&resources.MultiSourceRouter{
		Order: func(context.Context) string { return "hdhive_only" },
		HDHive: func(_ context.Context, q resources.Query) ([]map[string]any, error) {
			hdCalls.Add(1)
			return []map[string]any{
				{"validate_status": "valid", "title": q.Title, "pan_type": "115"},
			}, nil
		},
	}, nil)

	items := normalizeAutoStatusItems([]AutoStatusItem{
		{TMDBID: 1001, MediaType: "movie", Title: "Movie A"},
		{TMDBID: 1002, MediaType: "movie", Title: "Movie B"},
		{TMDBID: 1003, MediaType: "movie", Title: "Movie C"},
	})

	// 1. Multi-item call must only probe 1 item synchronously and queue the other 2 separately.
	res1 := svc.resolveAutoStatusItems(ctx, items)
	if got := hdCalls.Load(); got != 1 {
		t.Fatalf("expected exactly 1 synchronous HDHive probe for 3 items, got %d", got)
	}
	st1 := res1["movie:1001:0"].(AutoStatusState)
	st2 := res1["movie:1002:0"].(AutoStatusState)
	st3 := res1["movie:1003:0"].(AutoStatusState)
	if st1.HDHive["status"] != "available" {
		t.Fatalf("first item should be probed synchronously, got %+v", st1.HDHive)
	}
	if st2.HDHive["status"] != "queued" || st3.HDHive["status"] != "queued" {
		t.Fatalf("remaining items should be staggered/queued, got st2=%+v st3=%+v", st2.HDHive, st3.HDHive)
	}
	if mpProv.mpCalls.Load() != 1 {
		t.Fatalf("expected 1 MP list call, got %d", mpProv.mpCalls.Load())
	}

	// 2. Wait for the serial background worker to finish staggered probes for item #2 and #3.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if hdCalls.Load() >= 3 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if got := hdCalls.Load(); got != 3 {
		t.Fatalf("expected staggered background worker to probe all 3 items, got %d", got)
	}

	// 3. Re-querying within 1 hour (even +50m) must hit HDHive 1-hour cache with ZERO new HDHive calls.
	nowMu.Store(nowVal.Add(50 * time.Minute))
	res2 := svc.resolveAutoStatusItems(ctx, items)
	if got := hdCalls.Load(); got != 3 {
		t.Fatalf("expected 0 extra HDHive calls within 1h TTL, got total %d", got)
	}
	for _, key := range []string{"movie:1001:0", "movie:1002:0", "movie:1003:0"} {
		st := res2[key].(AutoStatusState)
		if st.HDHive["status"] != "available" {
			t.Fatalf("expected cached available for %s, got %+v", key, st.HDHive)
		}
	}

	// 4. After 1 hour (+61m), HDHive cache expires and again probes only 1 synchronously + staggers the rest.
	nowMu.Store(nowVal.Add(61 * time.Minute))
	_ = svc.resolveAutoStatusItems(ctx, items)
	if got := hdCalls.Load(); got != 4 {
		t.Fatalf("expected 1 synchronous probe after 1h expiry (total 4), got %d", got)
	}
}
