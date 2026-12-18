package web

import (
	"context"
	"testing"

	"mediahub-go/internal/domain/community"
	"mediahub-go/internal/domain/plugins"
	"mediahub-go/internal/gateway/moviepilot"
)

type stubMP struct {
	subs []moviepilot.SubscribeItem
	err  error
}

func (s stubMP) ListSubscribes(ctx context.Context) ([]moviepilot.SubscribeItem, error) {
	return s.subs, s.err
}

type stubHDHiveTyped struct {
	items []plugins.HDHiveSearchItem
	err   error
	got   plugins.HDHiveSearchRequest
}

func (s *stubHDHiveTyped) SearchHDHive(ctx context.Context, req plugins.HDHiveSearchRequest) (map[string]any, error) {
	s.got = req
	if s.err != nil {
		return nil, s.err
	}
	return map[string]any{"status": "success", "items": s.items, "total": len(s.items)}, nil
}

type stubHDHiveGeneric struct{}

func (stubHDHiveGeneric) SearchHDHive(ctx context.Context, req plugins.HDHiveSearchRequest) (map[string]any, error) {
	return map[string]any{"items": []any{map[string]any{"validate_status": "valid", "title": "Generic S01E01"}}}, nil
}

// TestAutoStatusAdapterMoviePilotKeying verifies the legacy key layout
// "media_type:tmdb_id:season" (movie => season 0) and the derived
// completed_episode = total - lack used by the admin card progress.
func TestAutoStatusAdapterMoviePilotKeying(t *testing.T) {
	a := NewAutoStatusAdapter(stubMP{subs: []moviepilot.SubscribeItem{
		{TMDBID: 66, Type: "tv", Season: 1, State: "R", TotalEpisode: 10, LackEpisode: 6},
		{TMDBID: 27205, Type: "movie", State: "S", TotalEpisode: 0, LackEpisode: 0},
		{TMDBID: 0, Type: "tv", Season: 1}, // invalid, skipped
	}}, stubHDHiveTyped{})
	got, err := a.MoviePilotStatuses(context.Background())
	if err != nil {
		t.Fatalf("MoviePilotStatuses: %v", err)
	}
	tv, ok := got["tv:66:1"]
	if !ok {
		t.Fatalf("missing key tv:66:1, got %v", keysOf(got))
	}
	if tv["completed_episode"] != 4 || tv["total_episode"] != 10 || tv["lack_episode"] != 6 || tv["state"] != "R" {
		t.Fatalf("tv:66:1 payload wrong: %v", tv)
	}
	if _, ok := got["movie:27205:0"]; !ok {
		t.Fatalf("missing key movie:27205:0, got %v", keysOf(got))
	}
	if len(got) != 2 {
		t.Fatalf("expected 2 keys, got %v", keysOf(got))
	}
}

// TestAutoStatusAdapterHDHiveTypedUnwrap is a regression guard: SearchHDHive
// returns a typed []HDHiveSearchItem, which a []any type assertion silently
// drops — the admin card would then always show "影巢暂无资源".
func TestAutoStatusAdapterHDHiveTypedUnwrap(t *testing.T) {
	hd := &stubHDHiveTyped{items: []plugins.HDHiveSearchItem{
		{Title: "Severance S01E01-E10", Quality: "2160p WEB-DL", SourceGroup: "GroupX"},
	}}
	a := NewAutoStatusAdapter(nil, hd)
	rows, err := a.HDHiveResults(context.Background(), community.AutoStatusItem{TMDBID: 66, Season: 1, MediaType: "tv"})
	if err != nil {
		t.Fatalf("HDHiveResults: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("typed items dropped: got %d rows (regression: []any assertion on []HDHiveSearchItem)", len(rows))
	}
	if rows[0]["validate_status"] != "valid" || rows[0]["title"] != "Severance S01E01-E10" {
		t.Fatalf("unexpected row: %v", rows[0])
	}
	if hd.got.TMDBID != "66" || hd.got.MediaType != "tv" {
		t.Fatalf("search request not forwarded: %+v", hd.got)
	}

	// Generic map shape must keep working.
	a2 := NewAutoStatusAdapter(nil, stubHDHiveGeneric{})
	rows2, err := a2.HDHiveResults(context.Background(), community.AutoStatusItem{TMDBID: 1})
	if err != nil || len(rows2) != 1 {
		t.Fatalf("generic shape broken: rows=%v err=%v", rows2, err)
	}
}

// TestAutoStatusAdapterNilDegrades verifies nil upstreams degrade instead of
// panicking: MP list empty, HDHive results empty (handler maps them to the
// legacy placeholder statuses).
func TestAutoStatusAdapterNilDegrades(t *testing.T) {
	a := NewAutoStatusAdapter(nil, nil)
	mp, err := a.MoviePilotStatuses(context.Background())
	if err != nil || len(mp) != 0 {
		t.Fatalf("nil MP: mp=%v err=%v", mp, err)
	}
	rows, err := a.HDHiveResults(context.Background(), community.AutoStatusItem{TMDBID: 5})
	if err != nil || len(rows) != 0 {
		t.Fatalf("nil HDHive: rows=%v err=%v", rows, err)
	}
}

func keysOf(m map[string]map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}
