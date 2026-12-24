package library

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
)

func TestClassifyMovieResolutionSlot(t *testing.T) {
	cases := []struct {
		name      string
		w, h      int
		res       string
		filePath  string
		fileName  string
		sizeBytes int64
		want      string
	}{
		{"probed 4K 16:9", 3840, 2160, "", "Movies/A/A.mkv", "A.mkv", 20 << 30, MovieSlot4K},
		{"probed 4K cinemascope", 3840, 1608, "", "Movies/A/A.mp4", "A.mp4", 21 << 30, MovieSlot4K},
		{"probed 4K height>=1600", 2880, 1620, "", "Movies/A/A.mkv", "A.mkv", 18 << 30, MovieSlot4K},
		{"probed 1080p 16:9", 1920, 1080, "", "Movies/A/A.mkv", "A.mkv", 8 << 30, MovieSlot1080p},
		{"probed 1080p cinemascope", 1920, 804, "", "Movies/A/A.mkv", "A.mkv", 8 << 30, MovieSlot1080p},
		{"probed 1080p height 960", 1440, 960, "", "Movies/A/A.mkv", "A.mkv", 6 << 30, MovieSlot1080p},
		{"probed 720p", 1280, 720, "", "Movies/A/A.mkv", "A.mkv", 2 << 30, MovieSlotSub1080p},
		{"unprobed 4K tag", 0, 0, "", "Movies/A/A.2160p.WEB-DL.strm", "A.2160p.WEB-DL.strm", 0, MovieSlot4K},
		{"unprobed 1080p tag", 0, 0, "", "Movies/A/A.1080p.BluRay.strm", "A.1080p.BluRay.strm", 0, MovieSlot1080p},
		{"unprobed BD-50 ISO 40GB", 0, 0, "", "外语电影/杀人者的记忆法 (2017)/杀人者的记忆法 (2017) HDSky.iso", "杀人者的记忆法 (2017) HDSky.iso", 40 * (1 << 30), MovieSlot1080p},
		{"unprobed UHD ISO 65GB", 0, 0, "", "外语电影/Dune (2021)/Dune (2021).iso", "Dune (2021).iso", 65 * (1 << 30), MovieSlot4K},
		{"unprobed 720p tag", 0, 0, "720p", "Movies/A/A.720p.mp4", "A.720p.mp4", 1 << 30, MovieSlotSub1080p},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ClassifyMovieResolutionSlot(tc.w, tc.h, tc.res, tc.filePath, tc.fileName, tc.sizeBytes)
			if got != tc.want {
				t.Fatalf("ClassifyMovieResolutionSlot(%dx%d, %q, %q) = %q, want %q", tc.w, tc.h, tc.res, tc.fileName, got, tc.want)
			}
		})
	}
}

func TestMovieDualWash_HardGatesAndAntiDowngradeGuard(t *testing.T) {
	cfg := DefaultMovieWashConfig()

	// .ts container extension must NOT trigger TS cam hard-gate rejection.
	cleanTS := MovieWashCandidate{
		ItemID:   "clean-ts",
		FileName: "Movie (2024) - 2160p.WEB-DL.HEVC.ts",
		FilePath: "华语电影/Movie (2024)/Movie (2024) - 2160p.WEB-DL.HEVC.ts",
	}
	ScoreMovieWashCandidate(&cleanTS, nil)
	if cleanTS.HardGateRejected {
		t.Fatalf(".ts container falsely rejected: %s", cleanTS.HardGateReason)
	}

	// CAM / gambling ad keywords must be rejected.
	cam := MovieWashCandidate{
		ItemID:   "cam-1",
		FileName: "Movie (2024) - 1080p.HDCAM.mp4",
		FilePath: "华语电影/Movie (2024)/Movie (2024) - 1080p.HDCAM.mp4",
	}
	ScoreMovieWashCandidate(&cam, nil)
	if !cam.HardGateRejected {
		t.Fatalf("expected HDCAM to be hard-gate rejected")
	}

	ad := MovieWashCandidate{
		ItemID:   "ad-1",
		FileName: "Movie (2024) - 2160p.WEB-DL.澳门新葡京.mp4",
		FilePath: "华语电影/Movie (2024)/Movie (2024) - 2160p.WEB-DL.澳门新葡京.mp4",
	}
	ScoreMovieWashCandidate(&ad, nil)
	if !ad.HardGateRejected {
		t.Fatalf("expected gambling-ad keyword to be hard-gate rejected")
	}

	// REMUX protection: non-REMUX cannot wash REMUX even with higher additive tags.
	remux := MovieWashCandidate{
		ItemID:    "4k-remux",
		FileName:  "Movie (2024) - 2160p.UHD.BluRay.REMUX.HEVC.mkv",
		FilePath:  "外语电影/Movie (2024)/Movie (2024) - 2160p.UHD.BluRay.REMUX.HEVC.mkv",
		SizeBytes: 50 << 30,
	}
	ScoreMovieWashCandidate(&remux, nil)
	fancyWebDL := MovieWashCandidate{
		ItemID:    "4k-webdl",
		FileName:  "Movie (2024) - 2160p.WEB-DL.DoVi.HDR10+.HEVC.10bit.TrueHD.Atmos.7.1.SPECSUB.中字.国语.FraMeSToR.mkv",
		FilePath:  "外语电影/Movie (2024)/Movie (2024) - 2160p.WEB-DL.DoVi.HDR10+.HEVC.10bit.TrueHD.Atmos.7.1.SPECSUB.中字.国语.FraMeSToR.mkv",
		SizeBytes: 70 << 30,
	}
	ScoreMovieWashCandidate(&fancyWebDL, nil)

	if ok, _ := CanChallengerWashInSlot(remux, fancyWebDL, cfg); ok {
		t.Fatalf("REMUX protection violated: non-REMUX must NEVER wash REMUX")
	}

	// Anti-downgrade & MinUpgradeDelta guard.
	webA := MovieWashCandidate{
		ItemID:   "1080-a",
		FileName: "Movie (2024) - 1080p.WEB-DL.HEVC.DDP.5.1.mkv",
		FilePath: "外语电影/Movie (2024)/Movie (2024) - 1080p.WEB-DL.HEVC.DDP.5.1.mkv",
	}
	ScoreMovieWashCandidate(&webA, nil)
	webEqual := MovieWashCandidate{
		ItemID:   "1080-eq",
		FileName: "Movie (2024) - 1080p.WEB-DL.HEVC.DDP.5.1.mp4",
		FilePath: "外语电影/Movie (2024)/Movie (2024) - 1080p.WEB-DL.HEVC.DDP.5.1.mp4",
	}
	ScoreMovieWashCandidate(&webEqual, nil)
	if ok, _ := CanChallengerWashInSlot(webA, webEqual, cfg); ok {
		t.Fatalf("equal score must not trigger wash")
	}

	// Only +10 delta (7.1 vs 5.1) < MinUpgradeDelta(20) must not trigger wash.
	webSmallDelta := MovieWashCandidate{
		ItemID:   "1080-small",
		FileName: "Movie (2024) - 1080p.WEB-DL.HEVC.DDP.7.1.mkv",
		FilePath: "外语电影/Movie (2024)/Movie (2024) - 1080p.WEB-DL.HEVC.DDP.7.1.mkv",
	}
	ScoreMovieWashCandidate(&webSmallDelta, nil)
	if ok, _ := CanChallengerWashInSlot(webA, webSmallDelta, cfg); ok {
		t.Fatalf("delta %d < %d must not trigger wash", webSmallDelta.Score-webA.Score, cfg.MinUpgradeDelta)
	}

	// Cross-slot (1080p vs 4K) must not trigger wash.
	if ok, _ := CanChallengerWashInSlot(webA, cleanTS, cfg); ok {
		t.Fatalf("cross-slot wash between 1080p and 4K must be blocked")
	}
}

func TestDedupeAndDualWash_SevenCoreScenarios(t *testing.T) {
	mgr := openTestDB(t)
	emby := &fakeEmby{
		configured: true,
		items: []EmbyMediaItem{
			// 1. 1x 4K + 1x 1080p -> both KEEP, 0 recommended delete
			{
				ID: "s1-4k", Name: "LegalDual", Type: "Movie", LibraryName: "外语电影",
				Path:        "外语电影/LegalDual (2024) {tmdbid=1001}/LegalDual (2024) - 2160p.WEB-DL.HDR.HEVC.mkv",
				ProviderIDs: map[string]string{"Tmdb": "1001"},
				MediaSources: []EmbyMediaSource{{
					Path:    "外语电影/LegalDual (2024) {tmdbid=1001}/LegalDual (2024) - 2160p.WEB-DL.HDR.HEVC.mkv",
					Size:    15 << 30,
					Streams: []EmbyMediaStream{{Type: "Video", Codec: "hevc", Width: 3840, Height: 2160, VideoRange: "HDR10"}},
				}},
			},
			{
				ID: "s1-1080", Name: "LegalDual", Type: "Movie", LibraryName: "外语电影",
				Path:        "外语电影/LegalDual (2024) {tmdbid=1001}/LegalDual (2024) - 1080p.WEB-DL.H264.DDP 5.1.mkv",
				ProviderIDs: map[string]string{"Tmdb": "1001"},
				MediaSources: []EmbyMediaSource{{
					Path:    "外语电影/LegalDual (2024) {tmdbid=1001}/LegalDual (2024) - 1080p.WEB-DL.H264.DDP 5.1.mkv",
					Size:    4 << 30,
					Streams: []EmbyMediaStream{{Type: "Video", Codec: "h264", Width: 1920, Height: 1080}},
				}},
			},

			// 2. 2x 4K (REMUX vs WEB-DL) + 1x 1080p -> keep 4K REMUX + 1080p, evict 4K WEB-DL
			{
				ID: "s2-4k-remux", Name: "Two4KOne1080", Type: "Movie", LibraryName: "外语电影",
				Path:        "外语电影/Two4KOne1080 (2023) {tmdbid=1002}/Two4KOne1080 (2023) - 2160p.UHD.BluRay.REMUX.DV.HEVC.TrueHD.Atmos.mkv",
				ProviderIDs: map[string]string{"Tmdb": "1002"},
				MediaSources: []EmbyMediaSource{{
					Path:    "外语电影/Two4KOne1080 (2023) {tmdbid=1002}/Two4KOne1080 (2023) - 2160p.UHD.BluRay.REMUX.DV.HEVC.TrueHD.Atmos.mkv",
					Size:    60 << 30,
					Streams: []EmbyMediaStream{{Type: "Video", Codec: "hevc", Width: 3840, Height: 2160, VideoRange: "DolbyVision"}},
				}},
			},
			{
				ID: "s2-4k-webdl", Name: "Two4KOne1080", Type: "Movie", LibraryName: "外语电影",
				Path:        "外语电影/Two4KOne1080 (2023) {tmdbid=1002}/Two4KOne1080 (2023) - 2160p.WEB-DL.HDR.HEVC.mkv",
				ProviderIDs: map[string]string{"Tmdb": "1002"},
				MediaSources: []EmbyMediaSource{{
					Path:    "外语电影/Two4KOne1080 (2023) {tmdbid=1002}/Two4KOne1080 (2023) - 2160p.WEB-DL.HDR.HEVC.mkv",
					Size:    18 << 30,
					Streams: []EmbyMediaStream{{Type: "Video", Codec: "hevc", Width: 3840, Height: 2160, VideoRange: "HDR10"}},
				}},
			},
			{
				ID: "s2-1080", Name: "Two4KOne1080", Type: "Movie", LibraryName: "外语电影",
				Path:        "外语电影/Two4KOne1080 (2023) {tmdbid=1002}/Two4KOne1080 (2023) - 1080p.WEB-DL.H264.mkv",
				ProviderIDs: map[string]string{"Tmdb": "1002"},
				MediaSources: []EmbyMediaSource{{
					Path:    "外语电影/Two4KOne1080 (2023) {tmdbid=1002}/Two4KOne1080 (2023) - 1080p.WEB-DL.H264.mkv",
					Size:    5 << 30,
					Streams: []EmbyMediaStream{{Type: "Video", Codec: "h264", Width: 1920, Height: 1080}},
				}},
			},

			// 3. 1x 4K + 2x 1080p (BluRay DoVi vs WEBRip) -> keep 4K + 1080p BluRay DoVi, evict 1080p WEBRip
			{
				ID: "s3-4k", Name: "One4KTwo1080", Type: "Movie", LibraryName: "华语电影",
				Path:        "华语电影/One4KTwo1080 (2022) {tmdbid=1003}/One4KTwo1080 (2022) - 2160p.WEB-DL.HEVC.mkv",
				ProviderIDs: map[string]string{"Tmdb": "1003"},
				MediaSources: []EmbyMediaSource{{
					Path:    "华语电影/One4KTwo1080 (2022) {tmdbid=1003}/One4KTwo1080 (2022) - 2160p.WEB-DL.HEVC.mkv",
					Size:    16 << 30,
					Streams: []EmbyMediaStream{{Type: "Video", Codec: "hevc", Width: 3840, Height: 2160}},
				}},
			},
			{
				ID: "s3-1080-bd", Name: "One4KTwo1080", Type: "Movie", LibraryName: "华语电影",
				Path:        "华语电影/One4KTwo1080 (2022) {tmdbid=1003}/One4KTwo1080 (2022) - 1080p.BluRay.DoVi.HEVC.mkv",
				ProviderIDs: map[string]string{"Tmdb": "1003"},
				MediaSources: []EmbyMediaSource{{
					Path:    "华语电影/One4KTwo1080 (2022) {tmdbid=1003}/One4KTwo1080 (2022) - 1080p.BluRay.DoVi.HEVC.mkv",
					Size:    12 << 30,
					Streams: []EmbyMediaStream{{Type: "Video", Codec: "hevc", Width: 1920, Height: 1080, VideoRange: "DolbyVision"}},
				}},
			},
			{
				ID: "s3-1080-wr", Name: "One4KTwo1080", Type: "Movie", LibraryName: "华语电影",
				Path:        "华语电影/One4KTwo1080 (2022) {tmdbid=1003}/One4KTwo1080 (2022) - 1080p.WEBRip.H264.mp4",
				ProviderIDs: map[string]string{"Tmdb": "1003"},
				MediaSources: []EmbyMediaSource{{
					Path:    "华语电影/One4KTwo1080 (2022) {tmdbid=1003}/One4KTwo1080 (2022) - 1080p.WEBRip.H264.mp4",
					Size:    3 << 30,
					Streams: []EmbyMediaStream{{Type: "Video", Codec: "h264", Width: 1920, Height: 1080}},
				}},
			},

			// 4. 1x 4K + 1x 720p -> keep 4K, evict 720p
			{
				ID: "s4-4k", Name: "FourKAnd720p", Type: "Movie", LibraryName: "外语电影",
				Path:        "外语电影/FourKAnd720p (2020) {tmdbid=1004}/FourKAnd720p (2020) - 2160p.WEB-DL.HEVC.mkv",
				ProviderIDs: map[string]string{"Tmdb": "1004"},
				MediaSources: []EmbyMediaSource{{
					Path:    "外语电影/FourKAnd720p (2020) {tmdbid=1004}/FourKAnd720p (2020) - 2160p.WEB-DL.HEVC.mkv",
					Size:    14 << 30,
					Streams: []EmbyMediaStream{{Type: "Video", Codec: "hevc", Width: 3840, Height: 2160}},
				}},
			},
			{
				ID: "s4-720", Name: "FourKAnd720p", Type: "Movie", LibraryName: "外语电影",
				Path:        "外语电影/FourKAnd720p (2020) {tmdbid=1004}/FourKAnd720p (2020) - 720p.BluRay.H264.mkv",
				ProviderIDs: map[string]string{"Tmdb": "1004"},
				MediaSources: []EmbyMediaSource{{
					Path:    "外语电影/FourKAnd720p (2020) {tmdbid=1004}/FourKAnd720p (2020) - 720p.BluRay.H264.mkv",
					Size:    3 << 30,
					Streams: []EmbyMediaStream{{Type: "Video", Codec: "h264", Width: 1280, Height: 720}},
				}},
			},

			// 5. Non-REMUX larger file vs REMUX in same slot -> REMUX protected, non-REMUX evicted
			{
				ID: "s5-remux", Name: "RemuxProtected", Type: "Movie", LibraryName: "动画电影",
				Path:        "动画电影/RemuxProtected (2019) {tmdbid=1005}/RemuxProtected (2019) - 2160p.UHD.BluRay.REMUX.DV.HEVC.TrueHD Atmos 7.1.mkv",
				ProviderIDs: map[string]string{"Tmdb": "1005"},
				MediaSources: []EmbyMediaSource{{
					Path:    "动画电影/RemuxProtected (2019) {tmdbid=1005}/RemuxProtected (2019) - 2160p.UHD.BluRay.REMUX.DV.HEVC.TrueHD Atmos 7.1.mkv",
					Size:    41 << 30,
					Streams: []EmbyMediaStream{{Type: "Video", Codec: "hevc", Width: 3840, Height: 2160}},
				}},
			},
			{
				ID: "s5-bigger-nonremux", Name: "RemuxProtected", Type: "Movie", LibraryName: "动画电影",
				Path:        "动画电影/RemuxProtected (2019) {tmdbid=1005}/RemuxProtected (2019) - 2160p.BluRay.DoVi.HDR10+.HEVC.SPECSUB.中字.FraMeSToR.mkv",
				ProviderIDs: map[string]string{"Tmdb": "1005"},
				MediaSources: []EmbyMediaSource{{
					Path:    "动画电影/RemuxProtected (2019) {tmdbid=1005}/RemuxProtected (2019) - 2160p.BluRay.DoVi.HDR10+.HEVC.SPECSUB.中字.FraMeSToR.mkv",
					Size:    55 << 30,
					Bitrate: 75000000,
					Streams: []EmbyMediaStream{{Type: "Video", Codec: "hevc", Width: 3840, Height: 2160, VideoRange: "DolbyVision"}},
				}},
			},

			// 6. Only 720p files -> keep best 720p, evict worse 720p
			{
				ID: "s6-720-good", Name: "Only720p", Type: "Movie", LibraryName: "外语电影",
				Path:        "外语电影/Only720p (1995) {tmdbid=1006}/Only720p (1995) - 720p.BluRay.HEVC.DTS.中字.mkv",
				ProviderIDs: map[string]string{"Tmdb": "1006"},
				MediaSources: []EmbyMediaSource{{
					Path:    "外语电影/Only720p (1995) {tmdbid=1006}/Only720p (1995) - 720p.BluRay.HEVC.DTS.中字.mkv",
					Size:    4 << 30,
					Streams: []EmbyMediaStream{{Type: "Video", Codec: "hevc", Width: 1280, Height: 720}},
				}},
			},
			{
				ID: "s6-720-bad", Name: "Only720p", Type: "Movie", LibraryName: "外语电影",
				Path:        "外语电影/Only720p (1995) {tmdbid=1006}/Only720p (1995) - 720p.WEBRip.H264.AAC.mp4",
				ProviderIDs: map[string]string{"Tmdb": "1006"},
				MediaSources: []EmbyMediaSource{{
					Path:    "外语电影/Only720p (1995) {tmdbid=1006}/Only720p (1995) - 720p.WEBRip.H264.AAC.mp4",
					Size:    1 << 30,
					Streams: []EmbyMediaStream{{Type: "Video", Codec: "h264", Width: 1280, Height: 720}},
				}},
			},

			// 7. TV episodes -> unaffected (still single-best per episode)
			{
				ID: "s7-ep-4k", Name: "Show S01E01 4K", SeriesName: "TestSeries", Type: "Episode",
				ParentIndexNumber: 1, IndexNumber: 1, LibraryName: "欧美剧",
				Path:        "/strm/TV/TestSeries/Season 1/Show.S01E01.2160p.strm",
				ProviderIDs: map[string]string{"Tmdb": "2001"},
			},
			{
				ID: "s7-ep-1080", Name: "Show S01E01 1080p", SeriesName: "TestSeries", Type: "Episode",
				ParentIndexNumber: 1, IndexNumber: 1, LibraryName: "欧美剧",
				Path:        "/strm/TV/TestSeries/Season 1/Show.S01E01.1080p.strm",
				ProviderIDs: map[string]string{"Tmdb": "2001"},
			},
		},
	}

	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		WithEmbyClient(emby),
	)
	if err := svc.EnsureSchema(context.Background()); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}

	// Verify dedupe.go classifications
	scanRes, err := svc.ScanDedupe(context.Background(), DedupeScanRequest{})
	if err != nil {
		t.Fatalf("ScanDedupe: %v", err)
	}
	byGroup := make(map[string]DedupeGroup, len(scanRes.Groups))
	for _, g := range scanRes.Groups {
		byGroup[g.GroupKey] = g
	}

	checkGroup := func(gk string, wantKeep, wantDel map[string]bool) {
		t.Helper()
		g, ok := byGroup[gk]
		if !ok {
			t.Fatalf("missing group %s", gk)
		}
		for _, it := range g.Items {
			if wantKeep[it.ItemID] {
				if it.ActionHint != DedupeHintKeep || it.IsRecommendedDel {
					t.Errorf("group %s item %s: expected KEEP (recDel=false), got hint=%q recDel=%v", gk, it.ItemID, it.ActionHint, it.IsRecommendedDel)
				}
			} else if wantDel[it.ItemID] {
				if it.ActionHint == DedupeHintKeep || !it.IsRecommendedDel {
					t.Errorf("group %s item %s: expected EVICT (recDel=true), got hint=%q recDel=%v", gk, it.ItemID, it.ActionHint, it.IsRecommendedDel)
				}
			} else {
				t.Errorf("group %s unexpected item %s", gk, it.ItemID)
			}
		}
	}

	// Scenario 1: 1x 4K + 1x 1080p -> both KEEP, 0 recommended delete
	checkGroup("movie:tmdb:1001", map[string]bool{"s1-4k": true, "s1-1080": true}, nil)
	if byGroup["movie:tmdb:1001"].Classification != DedupeClassSameDirDualVersion {
		t.Fatalf("scenario 1 classification = %q, want %q", byGroup["movie:tmdb:1001"].Classification, DedupeClassSameDirDualVersion)
	}

	// Scenario 2: 2x 4K (REMUX vs WEB-DL) + 1x 1080p -> keep 4K REMUX + 1080p, evict 4K WEB-DL
	checkGroup("movie:tmdb:1002", map[string]bool{"s2-4k-remux": true, "s2-1080": true}, map[string]bool{"s2-4k-webdl": true})

	// Scenario 3: 1x 4K + 2x 1080p (BluRay DoVi vs WEBRip) -> keep 4K + 1080p BluRay DoVi, evict 1080p WEBRip
	checkGroup("movie:tmdb:1003", map[string]bool{"s3-4k": true, "s3-1080-bd": true}, map[string]bool{"s3-1080-wr": true})

	// Scenario 4: 1x 4K + 1x 720p -> keep 4K, evict 720p
	checkGroup("movie:tmdb:1004", map[string]bool{"s4-4k": true}, map[string]bool{"s4-720": true})

	// Scenario 5: Non-REMUX larger file vs REMUX -> REMUX protected, non-REMUX evicted
	checkGroup("movie:tmdb:1005", map[string]bool{"s5-remux": true}, map[string]bool{"s5-bigger-nonremux": true})

	// Scenario 6: Only 720p files -> keep best 720p, evict worse 720p
	checkGroup("movie:tmdb:1006", map[string]bool{"s6-720-good": true}, map[string]bool{"s6-720-bad": true})

	// Scenario 7: TV episodes -> single-best per episode (4K kept, 1080p deleted)
	checkGroup("episode:tmdb:2001:S01E01", map[string]bool{"s7-ep-4k": true}, map[string]bool{"s7-ep-1080": true})

	// Verify Dual-Slot Evaluator API summary directly (only Movies counted; Episode ignored)
	preview := EvaluateMovieItemsDualSlotWash(emby.items, DefaultMovieWashConfig(), false)
	if preview.TotalMovies != 6 || preview.MultiVersionMovies != 6 {
		t.Fatalf("expected 6 movies, got total=%d multi=%d", preview.TotalMovies, preview.MultiVersionMovies)
	}
	if preview.LegalDualVersionCount != 1 {
		t.Fatalf("expected 1 legal dual version (scenario 1), got %d", preview.LegalDualVersionCount)
	}
	if preview.EvictionMovieCount != 5 || preview.EvictionFileCount != 5 {
		t.Fatalf("expected 5 eviction movies / 5 eviction files, got movies=%d files=%d", preview.EvictionMovieCount, preview.EvictionFileCount)
	}
	for _, m := range preview.Movies {
		for _, ev := range m.Evictions {
			if !strings.HasPrefix(ev.RecyclePath, "/冗余数据/wash_backup/") {
				t.Errorf("unexpected recycle path %q", ev.RecyclePath)
			}
			if ev.Reason == "" {
				t.Errorf("empty eviction reason for %s", ev.Candidate.ItemID)
			}
		}
	}
}

type fake115WithFolders struct {
	fake115
	folders       map[string][]Cloud115Folder // parentCID -> children
	created       []string
	nextFolderSeq int
}

func (f *fake115WithFolders) ListFolders(_ context.Context, parentCID string) ([]Cloud115Folder, error) {
	return f.folders[parentCID], nil
}

func (f *fake115WithFolders) CreateFolder(_ context.Context, name, parentCID string) (string, error) {
	f.nextFolderSeq++
	cid := "cid-created-" + name
	f.folders[parentCID] = append(f.folders[parentCID], Cloud115Folder{
		CID:       cid,
		ParentCID: parentCID,
		Name:      name,
	})
	f.created = append(f.created, parentCID+"/"+name)
	if f.events != nil {
		*f.events = append(*f.events, "cloud115.CreateFolder:"+parentCID+"/"+name)
	}
	return cid, nil
}

func TestMovieDualWash_HTTPPreviewAndSafeRecycleExecute(t *testing.T) {
	mgr := openTestDB(t)
	var events []string

	c115 := &fake115WithFolders{
		fake115: fake115{
			configured: true,
			events:     &events,
			files: []Cloud115File{
				{
					FileID:    "fid-pet-unlabeled",
					CID:       "cid-pet",
					Name:      "爱宠大机密2 (2019).mkv",
					SizeBytes: 45 << 30,
				},
				{
					FileID:    "fid-tie-cantonese",
					CID:       "cid-zombie",
					Name:      "僵尸大时代 (2003) - 1080p.H264.粤语.mp4",
					SizeBytes: 2 << 30,
				},
			},
		},
		folders: map[string][]Cloud115Folder{
			"0": {{CID: "cid-redundant", ParentCID: "0", Name: "冗余数据"}},
		},
	}

	emby := &fakeEmby{
		configured: true,
		libraries: []EmbyLibrary{
			{ID: "lib-anim", Name: "动画电影", CollectionType: "movies"},
			{ID: "lib-cn", Name: "华语电影", CollectionType: "movies"},
			{ID: "lib-adult", Name: "小姐姐", CollectionType: "movies", IsAdult: true},
		},
		items: []EmbyMediaItem{
			// 2x 4K (REMUX vs unlabeled larger 4K) -> evicts unlabeled 4K
			{
				ID: "item-pet", Name: "爱宠大机密2", Type: "Movie", ProductionYear: 2019,
				LibraryID: "lib-anim", LibraryName: "动画电影",
				ProviderIDs: map[string]string{"Tmdb": "412117"},
				MediaSources: []EmbyMediaSource{
					{
						ID:   "src-remux",
						Path: "动画电影/爱宠大机密2 (2019) {tmdbid=412117}/爱宠大机密2 (2019) - 2160p.UHD.BluRay.REMUX.DV.HEVC.TrueHD Atmos 7.1.mkv",
						Size: 41 << 30, IsRemote: true,
						Streams: []EmbyMediaStream{{Type: "Video", Codec: "hevc", Width: 3840, Height: 2160}},
					},
					{
						ID:   "src-dup",
						Path: "动画电影/爱宠大机密2 (2019) {tmdbid=412117}/爱宠大机密2 (2019).mkv",
						Size: 45 << 30, Bitrate: 71000000, IsRemote: true,
						Streams: []EmbyMediaStream{{Type: "Video", Codec: "hevc", Width: 3840, Height: 2160, VideoRange: "DolbyVision"}},
					},
				},
			},
			// Equal-score tie in 1080p slot (国语 vs 粤语) -> BelowMinUpgradeDelta=true
			{
				ID: "item-zombie", Name: "僵尸大时代", Type: "Movie", ProductionYear: 2003,
				LibraryID: "lib-cn", LibraryName: "华语电影",
				ProviderIDs: map[string]string{"Tmdb": "40226"},
				MediaSources: []EmbyMediaSource{
					{
						ID:   "src-cn",
						Path: "华语电影/僵尸大时代 (2003) {tmdbid=40226}/僵尸大时代 (2003) - 1080p.H264.国语.mp4",
						Size: 2 << 30, IsRemote: true,
						Streams: []EmbyMediaStream{{Type: "Video", Codec: "h264", Width: 1920, Height: 1080}},
					},
					{
						ID:   "src-hk",
						Path: "华语电影/僵尸大时代 (2003) {tmdbid=40226}/僵尸大时代 (2003) - 1080p.H264.粤语.mp4",
						Size: 2 << 30, IsRemote: true,
						Streams: []EmbyMediaStream{{Type: "Video", Codec: "h264", Width: 1920, Height: 1080}},
					},
				},
			},
			// Legal 1080p + 4K dual version
			{
				ID: "item-prince", Name: "埃及王子", Type: "Movie", ProductionYear: 1998,
				LibraryID: "lib-anim", LibraryName: "动画电影",
				ProviderIDs: map[string]string{"Tmdb": "9837"},
				MediaSources: []EmbyMediaSource{
					{
						ID:   "src-4k",
						Path: "动画电影/埃及王子 (1998) {tmdbid=9837}/埃及王子 (1998) - 2160p.UHD.BluRay.REMUX.HDR.HEVC.DTS.mkv",
						Size: 47 << 30, IsRemote: true,
						Streams: []EmbyMediaStream{{Type: "Video", Codec: "hevc", Width: 3840, Height: 2160, VideoRange: "HDR10"}},
					},
					{
						ID:   "src-1080",
						Path: "动画电影/埃及王子 (1998) {tmdbid=9837}/埃及王子 (1998) - 1080p.WEB-DL.H264.DDP 5.1.Amazon.mkv",
						Size: 4 << 30, IsRemote: true,
						Streams: []EmbyMediaStream{{Type: "Video", Codec: "h264", Width: 1920, Height: 1040}},
					},
				},
			},
		},
	}

	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		WithEmbyClient(emby),
		WithCloud115Client(c115),
	)
	router := chi.NewRouter()
	svc.MountRoutes(router)

	// 1. GET preview (strictly read-only, excludes adult library by default)
	prevRR := doJSONReq(t, router, http.MethodGet, "/api/library/movie-dual-wash/preview", nil)
	if prevRR.Code != http.StatusOK {
		t.Fatalf("preview status=%d body=%s", prevRR.Code, prevRR.Body.String())
	}
	var prev MovieDualWashPreviewResponse
	if err := json.Unmarshal(prevRR.Body.Bytes(), &prev); err != nil {
		t.Fatalf("decode preview: %v", err)
	}
	if prev.Status != "success" || prev.TotalMovies != 3 || prev.LegalDualVersionCount != 1 || prev.EvictionFileCount != 2 {
		t.Fatalf("unexpected preview summary: %+v", prev)
	}
	if len(events) != 0 {
		t.Fatalf("preview must not mutate 115, got events=%v", events)
	}

	// 2. POST execute with default dry_run (omitted -> true, allow_tie_break -> false) -> 0 mutations, 1 previewed + 1 tie skipped
	dryRR := doJSONReq(t, router, http.MethodPost, "/api/library/movie-dual-wash/execute", nil)
	if dryRR.Code != http.StatusOK {
		t.Fatalf("dry execute status=%d body=%s", dryRR.Code, dryRR.Body.String())
	}
	var dryRes MovieDualWashExecuteResponse
	_ = json.Unmarshal(dryRR.Body.Bytes(), &dryRes)
	if !dryRes.DryRun || dryRes.Previewed != 1 || dryRes.Skipped != 1 || dryRes.Moved != 0 || len(events) != 0 {
		t.Fatalf("unexpected dry-run execute: %+v events=%v", dryRes, events)
	}

	// 3. POST execute with dry_run=false and confirm=false -> 400
	noConfRR := doJSONReq(t, router, http.MethodPost, "/api/library/movie-dual-wash/execute", MovieDualWashExecuteRequest{
		DryRun:  boolPtr(false),
		Confirm: false,
	})
	if noConfRR.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 without confirm=true, got %d", noConfRR.Code)
	}

	// 4. POST execute with invalid recycle_root outside /冗余数据/ -> 400
	badRootRR := doJSONReq(t, router, http.MethodPost, "/api/library/movie-dual-wash/execute", MovieDualWashExecuteRequest{
		DryRun:      boolPtr(false),
		Confirm:     true,
		RecycleRoot: "/Movies/unsafe",
	})
	if badRootRR.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for recycle_root outside /冗余数据/, got %d", badRootRR.Code)
	}

	// 5. POST execute with dry_run=false, confirm=true, allow_tie_break=false:
	//    - moves 爱宠大机密2 duplicate to /冗余数据/wash_backup/爱宠大机密2 (2019) {tmdbid=412117}/
	//    - skips equal-score 僵尸大时代 tie unless allow_tie_break=true
	//    - NEVER calls DeleteFile!
	execRR := doJSONReq(t, router, http.MethodPost, "/api/library/movie-dual-wash/execute", MovieDualWashExecuteRequest{
		DryRun:         boolPtr(false),
		Confirm:        true,
		RefreshLibrary: true,
	})
	if execRR.Code != http.StatusOK {
		t.Fatalf("live execute status=%d body=%s", execRR.Code, execRR.Body.String())
	}
	var execRes MovieDualWashExecuteResponse
	_ = json.Unmarshal(execRR.Body.Bytes(), &execRes)
	if execRes.DryRun || execRes.Moved != 1 || execRes.Skipped != 1 || execRes.Failed != 0 || execRes.RefreshedItems != 1 {
		t.Fatalf("unexpected live execute response: %+v", execRes)
	}
	for _, ev := range events {
		if strings.Contains(ev, "DeleteFile") {
			t.Fatalf("safe recycle MUST NEVER call DeleteFile, got events=%v", events)
		}
	}
	wantMove := "cloud115.MoveFile:fid-pet-unlabeled->cid-created-爱宠大机密2 (2019) {tmdbid=412117}"
	foundMove := false
	for _, ev := range events {
		if ev == wantMove {
			foundMove = true
		}
	}
	if !foundMove {
		t.Fatalf("expected move event %q in %v", wantMove, events)
	}
}

func TestRefiner_DualVersionMoviePicksBestSource(t *testing.T) {
	mgr := openTestDB(t)
	emby := &fakeEmby{
		configured: true,
		items: []EmbyMediaItem{
			{
				ID: "dual-movie-1", Name: "Prince of Egypt", Type: "Movie", LibraryName: "动画电影",
				ProviderIDs: map[string]string{"Tmdb": "9837"},
				MediaSources: []EmbyMediaSource{
					{
						// 1080p listed FIRST in MediaSources
						ID:   "src-1080",
						Path: "动画电影/埃及王子 (1998)/埃及王子 (1998) - 1080p.WEB-DL.H264.mkv",
						Streams: []EmbyMediaStream{
							{Type: "Video", Codec: "h264", Width: 1920, Height: 1040},
						},
					},
					{
						// 4K REMUX listed SECOND in MediaSources
						ID:   "src-4k",
						Path: "动画电影/埃及王子 (1998)/埃及王子 (1998) - 2160p.UHD.BluRay.REMUX.HDR.HEVC.TrueHD.mkv",
						Bitrate: 60000000,
						Streams: []EmbyMediaStream{
							{Type: "Video", Codec: "hevc", Width: 3840, Height: 2160, VideoRange: "HDR10"},
							{Type: "Audio", Codec: "truehd"},
						},
					},
				},
			},
		},
	}

	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		WithEmbyClient(emby),
	)
	if err := svc.EnsureSchema(context.Background()); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}
	res, err := svc.ListRefinerItems(context.Background(), RefinerItemFilter{Refresh: true})
	if err != nil {
		t.Fatalf("ListRefinerItems: %v", err)
	}
	if len(res.Items) != 1 {
		t.Fatalf("expected 1 refiner item, got %d", len(res.Items))
	}
	if res.Items[0].Resolution != "2160p" || res.Items[0].UpgradeCandidate {
		t.Fatalf("dual-version movie with 4K source should be indexed as 2160p non-upgrade-candidate, got %+v", res.Items[0])
	}
}

func TestRefiner_PreserveDualVersionSkipsOld1080pDelete(t *testing.T) {
	mgr := openTestDB(t)
	var events []string
	c115 := &fake115{configured: true, events: &events}
	cms := &fakeCMS{configured: true, events: &events}
	emby := &fakeEmby{
		configured: true,
		items: []EmbyMediaItem{
			{
				ID:          "item-br",
				Name:        "Blade Runner 2049",
				Type:        "Movie",
				LibraryName: "外语电影",
				Path:        "/strm/Movies/BR2049/BR2049.1080p.strm",
				ProviderIDs: map[string]string{"Tmdb": "335984"},
			},
		},
	}
	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		WithEmbyClient(emby),
		WithCloud115Client(c115),
		WithCMSClient(cms),
	)
	if err := svc.EnsureSchema(context.Background()); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}
	plan, err := svc.CreateRefinerPlan(context.Background(), CreateRefinerPlanRequest{
		ItemID:         "item-br",
		Cloud115FileID: "115-old-1080",
		Cloud115CID:    "cid-br",
		Candidate: &RefinerCandidate{
			Title:          "BR2049 2160p",
			Source:         "cloud115",
			Quality:        "2160p",
			Cloud115FileID: "115-new-2160",
			TargetCID:      "cid-br",
		},
	})
	if err != nil {
		t.Fatalf("CreateRefinerPlan: %v", err)
	}
	res, err := svc.ExecuteRefinerPlan(context.Background(), plan.ID, RefinerExecuteRequest{
		DryRun:              boolPtr(false),
		Confirm:             true,
		PreserveDualVersion: true,
	})
	if err != nil {
		t.Fatalf("ExecuteRefinerPlan: %v", err)
	}
	if res.Plan.Status != PlanStatusCompleted {
		t.Fatalf("expected completed status, got %s", res.Plan.Status)
	}
	for _, ev := range events {
		if strings.Contains(ev, "DeleteFile") {
			t.Fatalf("PreserveDualVersion=true must not delete old 1080p source, got events=%v", events)
		}
	}
}
