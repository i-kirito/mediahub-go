package community

import (
	"context"
	"database/sql"
	"testing"

	_ "modernc.org/sqlite"
)

type stubLibraryEmby struct {
	found map[int64]LibraryLink
}

func (s *stubLibraryEmby) LookupByTMDB(_ context.Context, _ string, tmdbID int64, season int) (*LibraryLink, error) {
	if l, ok := s.found[tmdbID]; ok {
		cp := l
		cp.Season = season
		return &cp, nil
	}
	return &LibraryLink{TMDBID: tmdbID, Season: season, Exists: false}, nil
}

func (s *stubLibraryEmby) ListLibraryLinks(_ context.Context, tmdbIDs []int64) ([]LibraryLink, error) {
	out := make([]LibraryLink, 0, len(tmdbIDs))
	for _, id := range tmdbIDs {
		if l, ok := s.found[id]; ok {
			out = append(out, l)
		}
	}
	return out, nil
}

func TestReconcileActiveAndWebhookRequestsMarkCompleted(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	defer db.Close()

	embyStub := &stubLibraryEmby{
		found: map[int64]LibraryLink{
			96738:  {TMDBID: 96738, MediaType: "series", ItemID: "item-96738", Title: "大明风华", Exists: true},
			279405: {TMDBID: 279405, MediaType: "series", ItemID: "item-279405", Title: "心诉", Exists: true},
		},
	}
	svc := NewService(WithDB(db, db), WithEmbyChecker(embyStub))
	ctx := context.Background()
	if err := svc.EnsureSchema(ctx); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}
	if err := svc.ensureCompatSchema(ctx); err != nil {
		t.Fatalf("ensureCompatSchema: %v", err)
	}

	// Seed 大明风华 (status=7 待入库) and 心诉 (status=7 待入库) and an unrelated missing item (status=7).
	if _, _, err := svc.SubmitRequest(ctx, SubmitRequestInput{TMDBID: 96738, MediaType: "tv", Title: "大明风华", Season: 0}, "u1", "MaMba"); err != nil {
		t.Fatalf("submit 96738: %v", err)
	}
	if _, _, err := svc.SubmitRequest(ctx, SubmitRequestInput{TMDBID: 279405, MediaType: "tv", Title: "心诉", Season: 0}, "u1", "MaMba"); err != nil {
		t.Fatalf("submit 279405: %v", err)
	}
	if _, _, err := svc.SubmitRequest(ctx, SubmitRequestInput{TMDBID: 999999, MediaType: "movie", Title: "未入库影片", Season: 0}, "u1", "MaMba"); err != nil {
		t.Fatalf("submit 999999: %v", err)
	}
	for _, id := range []int64{96738, 279405, 999999} {
		if err := svc.MarkRequestWaitingLibrary(ctx, id, 0); err != nil {
			t.Fatalf("mark waiting %d: %v", id, err)
		}
	}

	// 1. Webhook arrival reconciles 大明风华 immediately.
	if n := svc.reconcileLibraryArrivalRequests(ctx, "tv", 96738, "大明风华"); n != 1 {
		t.Fatalf("expected webhook reconcile 1, got %d", n)
	}
	req1, ok := svc.findRequestByTMDBSeason(ctx, 96738, 0)
	if !ok || req1.Status != RequestStatusCompleted {
		t.Fatalf("expected 大明风华 status=2, got ok=%v req=%+v", ok, req1)
	}

	// 2. Periodic sweep reconciles 心诉 while leaving 未入库影片 at status=7.
	if n := svc.reconcileActiveRequestsWithLibrary(ctx); n != 1 {
		t.Fatalf("expected sweep reconcile 1, got %d", n)
	}
	req2, ok := svc.findRequestByTMDBSeason(ctx, 279405, 0)
	if !ok || req2.Status != RequestStatusCompleted {
		t.Fatalf("expected 心诉 status=2, got ok=%v req=%+v", ok, req2)
	}
	req3, ok := svc.findRequestByTMDBSeason(ctx, 999999, 0)
	if !ok || req3.Status != 7 {
		t.Fatalf("expected 未入库影片 still status=7, got ok=%v req=%+v", ok, req3)
	}

	// 3. Re-running sweep is strictly idempotent (0 newly completed).
	if n := svc.reconcileActiveRequestsWithLibrary(ctx); n != 0 {
		t.Fatalf("expected idempotent sweep 0, got %d", n)
	}
}
