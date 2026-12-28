package web

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"mediahub-go/internal/gateway/emby"
)

type stubPosterClientNoBatch struct {
	emby.Client
	detailCalls atomic.Int32
	onDetail    func(ctx context.Context, id string) (*emby.MediaItem, error)
}

func (c *stubPosterClientNoBatch) Configured() bool { return true }

func (c *stubPosterClientNoBatch) GetItemDetail(ctx context.Context, itemID string) (*emby.MediaItem, error) {
	c.detailCalls.Add(1)
	if c.onDetail != nil {
		return c.onDetail(ctx, itemID)
	}
	return nil, nil
}

type stubPosterClientWithBatch struct {
	stubPosterClientNoBatch
	batchCalls atomic.Int32
	onBatch    func(ctx context.Context, ids []string) ([]emby.MediaItem, error)
}

func (c *stubPosterClientWithBatch) GetItemsByIDs(ctx context.Context, ids []string) ([]emby.MediaItem, error) {
	c.batchCalls.Add(1)
	if c.onBatch != nil {
		return c.onBatch(ctx, ids)
	}
	return nil, nil
}

func TestResolveRecentPosters_BatchEmptyDoesNotFallbackToPerItem(t *testing.T) {
	var batchHasDeadline bool
	client := &stubPosterClientWithBatch{
		onBatch: func(ctx context.Context, ids []string) ([]emby.MediaItem, error) {
			deadline, ok := ctx.Deadline()
			batchHasDeadline = ok && time.Until(deadline) <= 5*time.Second
			if len(ids) != 100 {
				t.Errorf("batch got %d ids, want 100", len(ids))
			}
			// Simulates FBZ returning 0 matches for 100 legacy numeric Emby IDs.
			return nil, nil
		},
		stubPosterClientNoBatch: stubPosterClientNoBatch{
			onDetail: func(_ context.Context, id string) (*emby.MediaItem, error) {
				t.Errorf("unexpected GetItemDetail(%q) fallback after successful empty batch", id)
				return nil, nil
			},
		},
	}

	ids := make([]string, 100)
	for i := range ids {
		ids[i] = fmt.Sprintf("%d", 100000+i)
	}

	adapter := NewEmbyAnalyticsAdapter(client)
	got, err := adapter.ResolveRecentPosters(context.Background(), ids)
	if err != nil {
		t.Fatalf("ResolveRecentPosters: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("got %d posters, want 0", len(got))
	}
	if client.batchCalls.Load() != 1 {
		t.Fatalf("batchCalls = %d, want 1", client.batchCalls.Load())
	}
	if !batchHasDeadline {
		t.Fatalf("expected GetItemsByIDs to receive a bounded timeout context")
	}
	if client.detailCalls.Load() != 0 {
		t.Fatalf("detailCalls = %d, want 0 (no serial N+1 fallback)", client.detailCalls.Load())
	}
}

func TestResolveRecentPosters_BatchErrorCapsFallbackAtEight(t *testing.T) {
	var fallbackHasDeadline bool
	client := &stubPosterClientWithBatch{
		onBatch: func(_ context.Context, _ []string) ([]emby.MediaItem, error) {
			return nil, errors.New("upstream batch unavailable")
		},
		stubPosterClientNoBatch: stubPosterClientNoBatch{
			onDetail: func(ctx context.Context, id string) (*emby.MediaItem, error) {
				if dl, ok := ctx.Deadline(); ok && time.Until(dl) <= 3*time.Second {
					fallbackHasDeadline = true
				}
				return &emby.MediaItem{
					ID:        id,
					Type:      "Movie",
					ImageTags: map[string]string{"Primary": "tag-" + id},
				}, nil
			},
		},
	}

	ids := make([]string, 25)
	for i := range ids {
		ids[i] = fmt.Sprintf("item-%02d", i)
	}

	adapter := NewEmbyAnalyticsAdapter(client)
	got, err := adapter.ResolveRecentPosters(context.Background(), ids)
	if err != nil {
		t.Fatalf("ResolveRecentPosters: %v", err)
	}
	if client.batchCalls.Load() != 1 {
		t.Fatalf("batchCalls = %d, want 1", client.batchCalls.Load())
	}
	if calls := client.detailCalls.Load(); calls > 8 || calls != 8 {
		t.Fatalf("detailCalls = %d, want exactly 8 (capped <= 8)", calls)
	}
	if !fallbackHasDeadline {
		t.Fatalf("expected fallback GetItemDetail calls to share a bounded timeout context")
	}
	if len(got) != 8 {
		t.Fatalf("len(got) = %d, want 8", len(got))
	}
}

func TestResolveRecentPosters_NonBatchClientCapsFallbackAtEight(t *testing.T) {
	client := &stubPosterClientNoBatch{
		onDetail: func(_ context.Context, id string) (*emby.MediaItem, error) {
			return &emby.MediaItem{
				ID:        id,
				Type:      "Movie",
				ImageTags: map[string]string{"Primary": "tag-" + id},
			}, nil
		},
	}

	ids := make([]string, 20)
	for i := range ids {
		ids[i] = fmt.Sprintf("nb-%02d", i)
	}

	adapter := NewEmbyAnalyticsAdapter(client)
	got, err := adapter.ResolveRecentPosters(context.Background(), ids)
	if err != nil {
		t.Fatalf("ResolveRecentPosters: %v", err)
	}
	if calls := client.detailCalls.Load(); calls != 8 {
		t.Fatalf("detailCalls = %d, want 8", calls)
	}
	if len(got) != 8 {
		t.Fatalf("len(got) = %d, want 8", len(got))
	}
}

func TestResolveRecentPosters_BatchHitPopulatesPosterAndImageTag(t *testing.T) {
	client := &stubPosterClientWithBatch{
		onBatch: func(_ context.Context, _ []string) ([]emby.MediaItem, error) {
			return []emby.MediaItem{
				{
					ID:                    "ep-1",
					Type:                  "Episode",
					SeriesID:              "series-1",
					SeriesName:            "Show A",
					SeriesPrimaryImageTag: "series-tag-1",
					ImageTags:             map[string]string{"Primary": "ep-still-1"},
				},
				{
					ID:       "ep-2",
					Type:     "Episode",
					SeriesID: "series-2",
				},
				{
					ID:        "movie-1",
					Type:      "Movie",
					ImageTags: map[string]string{"Primary": "movie-tag-1"},
				},
			}, nil
		},
	}

	adapter := NewEmbyAnalyticsAdapter(client)
	got, err := adapter.ResolveRecentPosters(context.Background(), []string{"ep-1", "ep-2", "movie-1"})
	if err != nil {
		t.Fatalf("ResolveRecentPosters: %v", err)
	}
	if client.detailCalls.Load() != 0 {
		t.Fatalf("detailCalls = %d, want 0", client.detailCalls.Load())
	}
	if p := got["ep-1"]; p.PosterItemID != "series-1" || p.ImageTag != "series-tag-1" || p.SeriesName != "Show A" {
		t.Fatalf("ep-1 = %+v", p)
	}
	if p := got["ep-2"]; p.PosterItemID != "series-2" || p.ImageTag != "" {
		t.Fatalf("ep-2 = %+v", p)
	}
	if p := got["movie-1"]; p.PosterItemID != "movie-1" || p.ImageTag != "movie-tag-1" {
		t.Fatalf("movie-1 = %+v", p)
	}
}
