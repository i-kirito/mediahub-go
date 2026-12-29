package web

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mediahub-go/internal/domain/ptsub"
	"mediahub-go/internal/gateway/emby"
	"mediahub-go/internal/gateway/tmdb"
)

type stubBaselineEmbyClient struct {
	emby.Client
	configured bool
	queryFn    func(ctx context.Context, opts emby.ItemQueryOptions) ([]emby.MediaItem, error)
}

func (s *stubBaselineEmbyClient) Configured() bool {
	return s.configured
}

func (s *stubBaselineEmbyClient) QueryItems(ctx context.Context, opts emby.ItemQueryOptions) ([]emby.MediaItem, error) {
	if s.queryFn != nil {
		return s.queryFn(ctx, opts)
	}
	return nil, nil
}

func TestPTLibraryBaselineAdapterMultiVersionMovieAndBoundedSTRM(t *testing.T) {
	tmpDir := t.TempDir()
	strmPath := filepath.Join(tmpDir, "Dune.Part.Two.2024.strm")
	strmContent := "https://cdn.example.com/play?file=/movies/Dune.Part.Two.2024.2160p.UHD.BluRay.REMUX.DoVi.mkv\n" + strings.Repeat("x", 16384)
	if err := os.WriteFile(strmPath, []byte(strmContent), 0o600); err != nil {
		t.Fatalf("write strm: %v", err)
	}

	client := &stubBaselineEmbyClient{
		configured: true,
		queryFn: func(_ context.Context, opts emby.ItemQueryOptions) ([]emby.MediaItem, error) {
			return []emby.MediaItem{
				{
					ID:          "mv-1",
					Name:        "沙丘2",
					Type:        "Movie",
					Path:        "/movies/Dune.Part.Two.2024.1080p.WEB-DL.mkv",
					ProviderIDs: map[string]string{"Tmdb": "693134"},
					// Item-level streams should NOT bleed into multi-source entries.
					MediaStreams: []emby.MediaStream{{Type: "Video", Width: 1920, Height: 1080, VideoRange: "SDR"}},
					MediaSources: []emby.MediaSource{
						{
							ID:   "src-1080",
							Name: "1080p",
							Path: "/movies/Dune.Part.Two.2024.1080p.WEB-DL.mkv",
							Size: 12 << 30,
							MediaStreams: []emby.MediaStream{
								{Type: "Video", Width: 1920, Height: 1080, VideoRange: "SDR"},
							},
						},
						{
							ID:   "src-4k-remux",
							Name: "2160p REMUX",
							Path: strmPath,
							Size: 64 << 30,
							MediaStreams: []emby.MediaStream{
								{Type: "Video", Width: 3840, Height: 2160, VideoRange: "DOVI", DisplayTitle: "4K DoVi"},
							},
						},
					},
				},
			}, nil
		},
	}

	adapter := NewPTLibraryBaselineAdapter(client)
	inv, err := adapter.InspectLibraryMedia(context.Background(), "movie", 693134)
	if err != nil {
		t.Fatalf("InspectLibraryMedia: %v", err)
	}
	if !inv.Exists {
		t.Fatalf("expected inv.Exists=true")
	}
	if len(inv.Files) != 2 {
		t.Fatalf("expected 2 LibraryMediaFile entries for dual-source movie, got %d: %+v", len(inv.Files), inv.Files)
	}
	if inv.Files[0].SizeBytes != 12<<30 || !strings.Contains(inv.Files[0].Label, "1080p") {
		t.Errorf("unexpected first source file: %+v", inv.Files[0])
	}
	if !inv.Files[1].IsSTRM || inv.Files[1].SizeBytes != 64<<30 || !strings.Contains(inv.Files[1].Label, "REMUX") || !strings.Contains(inv.Files[1].Label, "2160p") {
		t.Errorf("unexpected second source file (expected STRM REMUX 2160p): %+v", inv.Files[1])
	}
}

func TestPTLibraryBaselineAdapterMergesSeriesAcrossLibraries(t *testing.T) {
	client := &stubBaselineEmbyClient{
		configured: true,
		queryFn: func(_ context.Context, opts emby.ItemQueryOptions) ([]emby.MediaItem, error) {
			if len(opts.IncludeTypes) == 1 && opts.IncludeTypes[0] == "Series" {
				return []emby.MediaItem{
					{ID: "ser-lib-a", Name: "人生切割术", ProviderIDs: map[string]string{"Tmdb": "95396"}},
					{ID: "ser-lib-b", Name: "人生切割术 (4K)", ProviderIDs: map[string]string{"Tmdb": "95396"}},
				}, nil
			}
			switch opts.ParentID {
			case "ser-lib-a":
				return []emby.MediaItem{
					{ID: "ep-1", ParentIndexNumber: 1, IndexNumber: 1, Path: "/tv/S01E01.1080p.mkv"},
					{ID: "ep-2", ParentIndexNumber: 1, IndexNumber: 2, Path: "/tv/S01E02.1080p.mkv"},
				}, nil
			case "ser-lib-b":
				return []emby.MediaItem{
					{ID: "ep-2b", ParentIndexNumber: 1, IndexNumber: 2, Path: "/tv4k/S01E02.2160p.mkv"},
					{ID: "ep-3", ParentIndexNumber: 1, IndexNumber: 3, Path: "/tv4k/S01E03.2160p.mkv"},
				}, nil
			default:
				return nil, nil
			}
		},
	}

	adapter := NewPTLibraryBaselineAdapter(client)
	inv, err := adapter.InspectLibraryMedia(context.Background(), "tv", 95396)
	if err != nil {
		t.Fatalf("InspectLibraryMedia: %v", err)
	}
	eps := inv.SeasonEpisodes[1]
	want := []int{1, 2, 3}
	if len(eps) != len(want) || eps[0] != 1 || eps[1] != 2 || eps[2] != 3 {
		t.Fatalf("expected merged SeasonEpisodes[1]=%v across libraries, got %v", want, eps)
	}
	if len(inv.Files) != 4 {
		t.Fatalf("expected 4 files across both libraries, got %d", len(inv.Files))
	}
}

func TestPTLibraryBaselineAdapterPaginatesOver500Episodes(t *testing.T) {
	const totalEpisodes = 520
	var requestedStarts []int
	client := &stubBaselineEmbyClient{
		configured: true,
		queryFn: func(_ context.Context, opts emby.ItemQueryOptions) ([]emby.MediaItem, error) {
			if len(opts.IncludeTypes) == 1 && opts.IncludeTypes[0] == "Series" {
				return []emby.MediaItem{
					{ID: "long-series", Name: "Long Running Show", ProviderIDs: map[string]string{"Tmdb": "77777"}},
				}, nil
			}
			requestedStarts = append(requestedStarts, opts.StartIndex)
			if opts.StartIndex >= totalEpisodes {
				return nil, nil
			}
			end := opts.StartIndex + opts.Limit
			if end > totalEpisodes {
				end = totalEpisodes
			}
			items := make([]emby.MediaItem, 0, end-opts.StartIndex)
			for i := opts.StartIndex; i < end; i++ {
				epNum := i + 1
				items = append(items, emby.MediaItem{
					ID:                fmt.Sprintf("ep-%d", epNum),
					ParentIndexNumber: 1,
					IndexNumber:       epNum,
					Path:              fmt.Sprintf("/tv/Show.S01E%03d.1080p.mkv", epNum),
				})
			}
			return items, nil
		},
	}

	adapter := NewPTLibraryBaselineAdapter(client)
	inv, err := adapter.InspectLibraryMedia(context.Background(), "tv", 77777)
	if err != nil {
		t.Fatalf("InspectLibraryMedia: %v", err)
	}
	if len(requestedStarts) != 2 || requestedStarts[0] != 0 || requestedStarts[1] != 500 {
		t.Fatalf("expected pagination StartIndex [0, 500], got %v", requestedStarts)
	}
	if len(inv.SeasonEpisodes[1]) != totalEpisodes {
		t.Fatalf("expected %d episodes in SeasonEpisodes[1], got %d", totalEpisodes, len(inv.SeasonEpisodes[1]))
	}
	if len(inv.Files) != totalEpisodes {
		t.Fatalf("expected %d files, got %d", totalEpisodes, len(inv.Files))
	}
}

func TestPTLibraryBaselineAdapterRemoteSTRMStreamEnrichment(t *testing.T) {
	client := &stubBaselineEmbyClient{
		configured: true,
		queryFn: func(_ context.Context, opts emby.ItemQueryOptions) ([]emby.MediaItem, error) {
			if len(opts.IncludeTypes) == 1 && opts.IncludeTypes[0] == "Series" {
				return []emby.MediaItem{
					{ID: "ser-nas", Name: "Remote NAS Show", ProviderIDs: map[string]string{"Tmdb": "88888"}},
				}, nil
			}
			return []emby.MediaItem{
				{
					ID:                "ep-probed",
					ParentIndexNumber: 1,
					IndexNumber:       1,
					Path:              "/nonexistent-nas/Show/S01E01.strm",
					MediaSources: []emby.MediaSource{{
						ID:   "ms-1",
						Path: "/nonexistent-nas/Show/S01E01.strm",
						MediaStreams: []emby.MediaStream{{
							Type:       "Video",
							Width:      3840,
							Height:     2160,
							Codec:      "hevc",
							VideoRange: "DOVI",
						}},
					}},
				},
				{
					ID:                "ep-unprobed",
					ParentIndexNumber: 1,
					IndexNumber:       2,
					Path:              "/nonexistent-nas/Show/S01E02.strm",
					MediaSources: []emby.MediaSource{{
						ID:   "ms-2",
						Path: "/nonexistent-nas/Show/S01E02.strm",
					}},
				},
			}, nil
		},
	}

	adapter := NewPTLibraryBaselineAdapter(client)
	inv, err := adapter.InspectLibraryMedia(context.Background(), "tv", 88888)
	if err != nil {
		t.Fatalf("InspectLibraryMedia: %v", err)
	}
	if len(inv.Files) != 2 {
		t.Fatalf("expected 2 files, got %d", len(inv.Files))
	}

	probed := inv.Files[0]
	for _, want := range []string{"2160p", "DV", "HEVC"} {
		if !strings.Contains(probed.Label, want) {
			t.Errorf("expected probed remote .strm Label to contain %q, got %q", want, probed.Label)
		}
	}
	profProbed := ptsub.AnalyzeQuality(probed.Label, 0)
	if profProbed.ResolutionTier != 4 || profProbed.HDRTier != 4 || profProbed.Score <= 0 {
		t.Errorf("expected readable 4K DoVi profile for probed .strm, got %+v", profProbed)
	}

	unprobed := inv.Files[1]
	profUnprobed := ptsub.AnalyzeQuality(unprobed.Label, 0)
	if profUnprobed.Score != 0 {
		t.Errorf("expected unreadable Score=0 for unprobed .strm %q, got %+v", unprobed.Label, profUnprobed)
	}
}

type stubIDTMDBClient struct {
	tmdb.Client
	tvDetail    *tmdb.TVDetail
	movieDetail *tmdb.MovieDetail
}

func (s *stubIDTMDBClient) Configured() bool { return true }
func (s *stubIDTMDBClient) GetTV(_ context.Context, _ int, _ ...tmdb.DetailOption) (*tmdb.TVDetail, error) {
	return s.tvDetail, nil
}
func (s *stubIDTMDBClient) GetMovie(_ context.Context, _ int, _ ...tmdb.DetailOption) (*tmdb.MovieDetail, error) {
	return s.movieDetail, nil
}

func TestPTMediaRecognizerAdapterRecognizeMediaByID(t *testing.T) {
	adapter := NewPTMediaRecognizerAdapter(&stubIDTMDBClient{
		tvDetail: &tmdb.TVDetail{
			ID:              255661,
			Name:            "豹",
			OriginalName:    "Il Gattopardo",
			FirstAirDate:    "2025-03-05",
			NumberOfSeasons: 1,
			Seasons:         []tmdb.SeasonSummary{{SeasonNumber: 1, Name: "Season 1", AirDate: "2025-03-05", EpisodeCount: 6}},
		},
		movieDetail: &tmdb.MovieDetail{
			ID:            693134,
			Title:         "沙丘2",
			OriginalTitle: "Dune: Part Two",
			ReleaseDate:   "2024-02-27",
		},
	})

	tvRec, err := adapter.RecognizeMediaByID(context.Background(), "tv", 255661)
	if err != nil || tvRec == nil {
		t.Fatalf("RecognizeMediaByID tv failed: rec=%+v err=%v", tvRec, err)
	}
	if tvRec.TMDBID != 255661 || tvRec.MediaType != "tv" || tvRec.Title != "豹" || tvRec.Year != 2025 || len(tvRec.Seasons) != 1 {
		t.Errorf("unexpected tv recognition: %+v", tvRec)
	}

	mvRec, err := adapter.RecognizeMediaByID(context.Background(), "movie", 693134)
	if err != nil || mvRec == nil {
		t.Fatalf("RecognizeMediaByID movie failed: rec=%+v err=%v", mvRec, err)
	}
	if mvRec.TMDBID != 693134 || mvRec.MediaType != "movie" || mvRec.Title != "沙丘2" || mvRec.Year != 2024 {
		t.Errorf("unexpected movie recognition: %+v", mvRec)
	}
}

func TestPTLibraryBaselineAdapterUnknownVideoRangeNotHDR10(t *testing.T) {
	t.Run("unprobed 0x0 with Unknown VideoRange stays unreadable", func(t *testing.T) {
		f := buildBaselineFile(
			"/nonexistent-nas/Show/S01E01.strm",
			"S01E01.strm",
			0,
			[]emby.MediaStream{{Type: "Video", Width: 0, Height: 0, VideoRange: "Unknown"}},
			1,
			1,
		)
		if strings.Contains(f.Label, "HDR10") {
			t.Errorf("expected Label not to contain HDR10 for Unknown VideoRange, got %q", f.Label)
		}
		if prof := ptsub.AnalyzeQuality(f.Label, 0); prof.Score != 0 {
			t.Errorf("expected AnalyzeQuality Score=0 for unprobed 0x0 Unknown VideoRange, got %+v (label=%q)", prof, f.Label)
		}
	})

	t.Run("probed 2160p with Unknown or placeholder VideoRange stays SDR", func(t *testing.T) {
		for _, vr := range []string{"Unknown", "None", "N/A", "-", "SDR"} {
			f := buildBaselineFile(
				"/nonexistent-nas/Movies/Test.Movie.2025.strm",
				"Test.Movie.2025.strm",
				0,
				[]emby.MediaStream{{Type: "Video", Width: 3840, Height: 2160, VideoRange: vr}},
				0,
				0,
			)
			if strings.Contains(f.Label, "HDR10") {
				t.Errorf("VideoRange=%q: expected Label not to contain HDR10, got %q", vr, f.Label)
			}
			prof := ptsub.AnalyzeQuality(f.Label, 0)
			if prof.ResolutionTier != 4 || prof.HDRTier != 0 {
				t.Errorf("VideoRange=%q: expected ResolutionTier=4 HDRTier=0, got %+v (label=%q)", vr, prof, f.Label)
			}
		}
	})

	t.Run("explicit positive HDR tokens map to HDR10", func(t *testing.T) {
		for _, vr := range []string{"HDR", "HDR10", "PQ", "PQ10", "Vivid", "SMPTE2084", "BT2020"} {
			f := buildBaselineFile(
				"/nonexistent-nas/Movies/Test.Movie.2025.strm",
				"Test.Movie.2025.strm",
				0,
				[]emby.MediaStream{{Type: "Video", Width: 3840, Height: 2160, VideoRange: vr}},
				0,
				0,
			)
			if !strings.Contains(f.Label, "HDR10") {
				t.Errorf("VideoRange=%q: expected Label to contain HDR10, got %q", vr, f.Label)
			}
			if prof := ptsub.AnalyzeQuality(f.Label, 0); prof.HDRTier != 2 {
				t.Errorf("VideoRange=%q: expected HDRTier=2, got %+v (label=%q)", vr, prof, f.Label)
			}
		}
	})
}
