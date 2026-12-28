package analytics

import (
	"context"
	"testing"
	"time"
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

func TestGetTopUsersFBZCanonicalMergesLegacyAndExcludesOrphans(t *testing.T) {
	const (
		mambaFBZUUID  = "be17bcf8-a524-43ae-8cbf-f1747a4603d0"
		mambaLegacyID = "1a2b3c4d5e6f7a8b9c0d1e2f3a4b5c6d"
		aliceFBZUUID  = "11111111-2222-4333-8444-555555555555"
		bobFBZUUID    = "22222222-3333-4444-8555-666666666666"
		orphanLegacy  = "ffffffffffffffffffffffffffffffff"
		deletedLegacy = "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"
	)
	fixedNow := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)

	svc := NewService(
		WithClock(func() time.Time { return fixedNow }),
		WithEmbyProvider(&fakeEmbyProvider{
			users: []EmbyUserBrief{
				// Current FBZ users (36-char UUIDs)
				{ID: mambaFBZUUID, Name: "MaMba"},
				{ID: aliceFBZUUID, Name: "alice"},
				{ID: bobFBZUUID, Name: "bob"},
				// Bridged legacy 32-hex Emby IDs from users.db / mediahub.db
				{ID: mambaLegacyID, Name: "MaMba"},
				{ID: deletedLegacy, Name: "deleted-old-user"},
			},
		}),
		WithPlaybackReader(&fakePlaybackReader{
			users: []TopUserStat{
				// Unmapped orphan legacy account (would have become 「未知用户」)
				{UserID: orphanLegacy, UserName: orphanLegacy, PlayCount: 99, DurationSeconds: 99999, LastPlayedAt: "2026-12-20 10:00:00"},
				// Deleted legacy user whose name is not in current FBZ
				{UserID: deletedLegacy, UserName: "", PlayCount: 50, DurationSeconds: 50000, LastPlayedAt: "2026-12-19 10:00:00"},
				// alice only on FBZ (3000s) — initially ahead of each individual MaMba row
				{UserID: aliceFBZUUID, UserName: "alice", PlayCount: 4, DurationSeconds: 3000, LastPlayedAt: "2026-12-27 10:00:00"},
				// MaMba legacy Emby history (2500s)
				{UserID: mambaLegacyID, UserName: mambaLegacyID, PlayCount: 5, DurationSeconds: 2500, LastPlayedAt: "2026-12-10 08:00:00"},
				// MaMba live FBZ plays (1100s) -> combined with legacy becomes 3600s (#1!)
				{UserID: mambaFBZUUID, UserName: "MaMba", PlayCount: 2, DurationSeconds: 1100, LastPlayedAt: "2026-12-28 09:00:00"},
				// bob (500s) -> should be cut off when limit=2
				{UserID: bobFBZUUID, UserName: "bob", PlayCount: 1, DurationSeconds: 500, LastPlayedAt: "2026-12-26 10:00:00"},
			},
		}),
	)

	resp, err := svc.GetTopUsers(context.Background(), 365, 2, true)
	if err != nil {
		t.Fatalf("GetTopUsers: %v", err)
	}
	if len(resp.Users) != 2 || len(resp.Data) != 2 {
		t.Fatalf("expected 2 canonical FBZ users respecting limit=2, got users=%+v data=%+v", resp.Users, resp.Data)
	}

	// #1 must be combined MaMba under FBZ UUID with merged plays (5+2=7) & duration (2500+1100=3600s = 1.0h).
	if resp.Users[0].UserID != mambaFBZUUID || resp.Users[0].UserName != "MaMba" ||
		resp.Users[0].PlayCount != 7 || resp.Users[0].DurationSeconds != 3600 ||
		resp.Users[0].DurationHours != 1.0 || resp.Users[0].LastPlayedAt != "2026-12-28 09:00:00" {
		t.Fatalf("unexpected rank #1 user: %+v", resp.Users[0])
	}
	if resp.Data[0].UserID != mambaFBZUUID || resp.Data[0].UserName != "MaMba" ||
		resp.Data[0].Plays != 7 || resp.Data[0].TotalTime != 3600 {
		t.Fatalf("unexpected rank #1 legacy data: %+v", resp.Data[0])
	}

	// #2 must be alice (bob truncated by limit=2; orphan & deleted legacy accounts excluded).
	if resp.Users[1].UserID != aliceFBZUUID || resp.Users[1].UserName != "alice" || resp.Users[1].DurationSeconds != 3000 {
		t.Fatalf("unexpected rank #2 user: %+v", resp.Users[1])
	}
	for _, u := range resp.Data {
		if u.UserName == "未知用户" || u.UserID == orphanLegacy || u.UserID == deletedLegacy {
			t.Fatalf("orphan/unknown user must not appear in FBZ canonical leaderboard: %+v", resp.Data)
		}
	}
}

func TestGetTopUsersLegacyNonUUIDModePreserved(t *testing.T) {
	fixedNow := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	svc := NewService(
		WithClock(func() time.Time { return fixedNow }),
		WithEmbyProvider(&fakeEmbyProvider{
			users: []EmbyUserBrief{
				{ID: "legacy-u1", Name: "ikirito"},
			},
		}),
		WithPlaybackReader(&fakePlaybackReader{
			users: []TopUserStat{
				{UserID: "legacy-u1", UserName: "legacy-u1", PlayCount: 5, DurationSeconds: 3600},
				{UserID: "legacy-unknown", UserName: "legacy-unknown", PlayCount: 3, DurationSeconds: 1800},
				{UserID: "legacy-third", UserName: "charlie", PlayCount: 1, DurationSeconds: 600},
			},
		}),
	)

	resp, err := svc.GetTopUsers(context.Background(), 30, 2, true)
	if err != nil {
		t.Fatalf("GetTopUsers: %v", err)
	}
	if len(resp.Users) != 2 || len(resp.Data) != 2 {
		t.Fatalf("expected limit=2 in non-FBZ mode, got users=%+v data=%+v", resp.Users, resp.Data)
	}
	if resp.Data[0].UserName != "ikirito" || resp.Data[1].UserName != "未知用户" {
		t.Fatalf("expected legacy non-FBZ behavior preserved, got %+v", resp.Data)
	}
}
