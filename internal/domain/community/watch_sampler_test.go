package community

import (
	"context"
	"testing"

	"mediahub-go/internal/gateway/emby"
)

type fakeSessionsEmby struct {
	*fakeBotEmby
	sessions []emby.SessionInfo
}

func (f *fakeSessionsEmby) GetActiveSessions(context.Context) ([]emby.SessionInfo, error) {
	return f.sessions, nil
}

func TestWatchSamplerAccumulatesPlayingSessions(t *testing.T) {
	svc, _, embySrv, _, _ := newBotTestEnv(t, nil)
	ctx := context.Background()
	svc.botEmby = &fakeSessionsEmby{fakeBotEmby: embySrv, sessions: []emby.SessionInfo{
		{UserID: "u-1", UserName: "ikirito", NowPlayingItem: &emby.MediaItem{Name: "x"}, PlayState: &emby.PlayState{}},
		{UserID: "u-2", UserName: "bob", NowPlayingItem: &emby.MediaItem{Name: "y"}, PlayState: &emby.PlayState{IsPaused: true}},
		{UserID: "u-3", UserName: "idle"},
	}}

	svc.sampleActiveSessions(ctx)
	svc.sampleActiveSessions(ctx)

	if got := svc.botWatchSeconds(ctx, "u-1"); got != 120 {
		t.Fatalf("playing session should accumulate 120s, got %d", got)
	}
	if got := svc.botWatchSeconds(ctx, "u-2"); got != 0 {
		t.Fatalf("paused session must not accumulate, got %d", got)
	}
	if got := svc.botWatchSeconds(ctx, "u-3"); got != 0 {
		t.Fatalf("session without playback must not accumulate, got %d", got)
	}
}
