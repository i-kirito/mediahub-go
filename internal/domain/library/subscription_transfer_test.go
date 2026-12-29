package library

import (
	"context"
	"errors"
	"testing"

	"mediahub-go/internal/domain/resources"
)

func TestSubscriptionTransferJournalsBeforeSendAndSharesGapReservation(t *testing.T) {
	ctx := context.Background()
	gap := gapFixtureRecord("synthetic-series", 2, "")
	svc, _, _ := gapWorkerFixture(t, gap)
	svc.StartGapAutoFillWorker(ctx)
	defer svc.StopGapAutoFillWorker()
	mark := GapTransferMark{ResourceKey: "unlock:example:fixture", SeasonNumber: 1, EpisodeNumbers: []int{2}}
	resolved := "aiying:synthetic-share"
	err := svc.WithSubscriptionTransfer(ctx, mark, 207347, nil, func(ctx context.Context, reserve func(string, []string) error) (bool, bool, error) {
		if _, _, err := svc.beginGapAutoFillRun(); !errors.Is(err, errGapAutoFillBusy) {
			t.Fatalf("gap worker should be locked while submission is open: %v", err)
		}
		marks, err := svc.ListTransferMarks(ctx)
		if err != nil || len(marks) != 1 || marks[0].Status != "subscription_pending" || marks[0].ResourceKey != mark.ResourceKey {
			t.Fatalf("missing pre-transfer reservation: %+v, %v", marks, err)
		}
		if err := reserve(resolved, nil); err != nil {
			t.Fatal(err)
		}
		return true, false, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	marks, err := svc.ListTransferMarks(ctx)
	if err != nil || len(marks) != 2 || !gapManualMark(marks, gap) {
		t.Fatalf("gap worker cannot see the two persisted reservations: %+v, %v", marks, err)
	}
	mark.ResourceKey = resolved
	err = svc.WithSubscriptionTransfer(ctx, mark, 207347, nil, func(context.Context, func(string, []string) error) (bool, bool, error) {
		t.Fatal("the direct share retried an already-submitted resource")
		return false, true, nil
	})
	if !errors.Is(err, ErrSubscriptionTransferReserved) {
		t.Fatalf("duplicate transfer result: %v", err)
	}
	mark.ResourceKey = "aiying:absent-fixture"
	err = svc.WithSubscriptionTransfer(ctx, mark, 0, nil, func(context.Context, func(string, []string) error) (bool, bool, error) {
		return false, true, resources.ErrTransferNotStarted
	})
	if !errors.Is(err, resources.ErrTransferNotStarted) {
		t.Fatal(err)
	}
	marks, err = svc.ListTransferMarks(ctx)
	if err != nil || len(marks) != 2 {
		t.Fatalf("definite pre-submit failure left a reservation: %+v, %v", marks, err)
	}
}
