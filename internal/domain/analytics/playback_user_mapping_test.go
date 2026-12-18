package analytics

import (
	"context"
	"testing"
)

func TestPlaybackUserIDPrefersLegacyEmbyID(t *testing.T) {
	const (
		fbzID    = "d0b7859e-f964-4022-8a35-04934a98c91c"
		legacyID = "656bcca39f79467488494b23f5d4347a"
	)
	svc := NewService(WithEmbyProvider(&fakeEmbyProvider{users: []EmbyUserBrief{
		{ID: fbzID, Name: "ikirito"},
		{ID: legacyID, Name: "ikirito"},
		{ID: "other-id", Name: "someone"},
	}}))
	if got := svc.playbackUserID(context.Background(), fbzID); got != legacyID {
		t.Fatalf("playbackUserID = %q, want %q", got, legacyID)
	}
	if got := svc.playbackUserID(context.Background(), legacyID); got != legacyID {
		t.Fatalf("legacy ID should pass through, got %q", got)
	}
	if got := svc.playbackUserID(context.Background(), "missing"); got != "missing" {
		t.Fatalf("unknown ID should pass through, got %q", got)
	}
}
