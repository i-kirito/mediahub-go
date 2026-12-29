package plugins

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"

	"mediahub-go/internal/domain/resources"
	"mediahub-go/internal/gateway/cloud115"
)

type fakeSelectiveCloud115 struct {
	fakeCloud115
	snaps           map[string][]cloud115.ShareSnapItem // key: shareCode + ":" + cid
	snapErr         error
	snapCalls       atomic.Int32
	wholeCalls      atomic.Int32
	selectiveCalls  atomic.Int32
	lastShareURL    string
	lastPasscode    string
	lastTargetCID   string
	lastFileIDs     []string
	foldersByParent map[string][]Cloud115Folder
	filesByParent   map[string][]cloud115.FileEntry
	createdFolders  []string
	deletedFolders  []string
	transferErr     error
}

func (f *fakeSelectiveCloud115) ListFiles(_ context.Context, cid string, limit int) ([]cloud115.FileEntry, error) {
	entries := slices.Clone(f.filesByParent[cid])
	for _, sub := range f.foldersByParent[cid] {
		entries = append(entries, cloud115.FileEntry{FileID: sub.CID, ParentCID: cid, Name: sub.Name, IsDir: true})
	}
	if limit > 0 && len(entries) > limit {
		entries = entries[:limit]
	}
	return entries, nil
}

func (f *fakeSelectiveCloud115) IsDirStrictlyEmpty(ctx context.Context, cid string) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	return len(f.filesByParent[cid]) == 0 && len(f.foldersByParent[cid]) == 0, nil
}

func (f *fakeSelectiveCloud115) DeleteFiles(_ context.Context, _ string, fileIDs []string) error {
	f.deletedFolders = append(f.deletedFolders, fileIDs...)
	return nil
}

func (f *fakeSelectiveCloud115) ListFolders(_ context.Context, parentCID string) ([]Cloud115Folder, error) {
	if f.foldersByParent == nil {
		return nil, nil
	}
	return f.foldersByParent[parentCID], nil
}

func (f *fakeSelectiveCloud115) CreateFolder(_ context.Context, name, parentCID string) (string, error) {
	cid := fmt.Sprintf("%s/%s", parentCID, name)
	f.createdFolders = append(f.createdFolders, cid)
	if f.foldersByParent == nil {
		f.foldersByParent = make(map[string][]Cloud115Folder)
	}
	f.foldersByParent[parentCID] = append(f.foldersByParent[parentCID], Cloud115Folder{
		CID: cid, ParentCID: parentCID, Name: name,
	})
	return cid, nil
}

func (f *fakeSelectiveCloud115) GetShareSnap(_ context.Context, req cloud115.ShareSnapRequest) (*cloud115.ShareSnapResult, error) {
	f.snapCalls.Add(1)
	if f.snapErr != nil {
		return nil, f.snapErr
	}
	cid := req.CID
	if cid == "" {
		cid = "0"
	}
	items := f.snaps[req.ShareCode+":"+cid]
	start := min(req.Offset, len(items))
	limit := req.Limit
	if limit <= 0 {
		limit = 100
	}
	end := min(start+limit, len(items))
	return &cloud115.ShareSnapResult{
		Items:  slices.Clone(items[start:end]),
		Count:  len(items),
		Offset: start,
	}, nil
}

func (f *fakeSelectiveCloud115) TransferShare(_ context.Context, shareURL, passcode, targetCID string) (*Cloud115TransferResult, error) {
	f.wholeCalls.Add(1)
	f.lastShareURL = shareURL
	f.lastPasscode = passcode
	f.lastTargetCID = targetCID
	f.lastFileIDs = nil
	return &Cloud115TransferResult{Success: true, SavePath: targetCID}, nil
}

func (f *fakeSelectiveCloud115) TransferShareFiles(_ context.Context, shareURL, passcode, targetCID string, fileIDs []string) (*Cloud115TransferResult, error) {
	f.selectiveCalls.Add(1)
	f.lastShareURL = shareURL
	f.lastPasscode = passcode
	f.lastTargetCID = targetCID
	f.lastFileIDs = slices.Clone(fileIDs)
	if f.transferErr != nil {
		return nil, f.transferErr
	}
	return &Cloud115TransferResult{Success: true, SavePath: targetCID}, nil
}

type dynamicShareHDHive struct {
	fakeHDHive
	shareCode string
}

func (h *dynamicShareHDHive) Unlock(_ context.Context, _ HDHiveUnlockRequest) (*HDHiveUnlockOutcome, error) {
	h.unlockCalls.Add(1)
	code := h.shareCode
	if code == "" {
		code = "swpack14"
	}
	return &HDHiveUnlockOutcome{
		Success:    true,
		ShareURL:   "https://115cdn.com/s/" + code + "?password=abcd",
		PointsCost: 0,
	}, nil
}

func newShareFilterTestService(t *testing.T, hive HDHiveClient, drive Cloud115Client) *Service {
	t.Helper()
	ctx := context.Background()
	mgr := openTestDB(t)
	s := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		WithHDHiveClient(hive),
		WithCloud115Client(drive),
	)
	if err := s.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SavePluginConfig(ctx, "cloud115", map[string]any{"dry_run": false, "target_cid": "100"}, "test"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SavePluginConfig(ctx, "hdhive", map[string]any{"dry_run": false, "unlock_points_limit": 20, "unlock_rate_count": 20}, "test"); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestGapAutofillCumulative14EpisodeShareTransfersOnlyMissingE13E14(t *testing.T) {
	ctx := context.Background()
	snaps := map[string][]cloud115.ShareSnapItem{
		"swloj5z36cn:0": {
			{Name: "心诉 (2026) S01E01-E14 2160p HDR10", CID: "dir_root", IsDir: true},
		},
	}
	var epItems []cloud115.ShareSnapItem
	for ep := 1; ep <= 14; ep++ {
		epItems = append(epItems, cloud115.ShareSnapItem{
			Name:   fmt.Sprintf("心诉.S01E%02d.2026.2160p.WEB-DL.H265.HDR10.AAC-HHWEB.mkv", ep),
			FileID: fmt.Sprintf("fid_ep_%02d", ep),
			Size:   2_500_000_000,
		})
	}
	// Companion subtitles: E01 should be skipped, E13 should be included!
	epItems = append(epItems,
		cloud115.ShareSnapItem{Name: "心诉.S01E01.2026.2160p.WEB-DL.H265.HDR10.AAC-HHWEB.zh-CN.srt", FileID: "fid_sub_01", Size: 42000},
		cloud115.ShareSnapItem{Name: "心诉.S01E13.2026.2160p.WEB-DL.H265.HDR10.AAC-HHWEB.zh-CN.ass", FileID: "fid_sub_13", Size: 58000},
		cloud115.ShareSnapItem{Name: "poster.jpg", FileID: "fid_poster", Size: 120000},
	)
	snaps["swloj5z36cn:dir_root"] = epItems

	hive := &dynamicShareHDHive{shareCode: "swloj5z36cn"}
	drive := &fakeSelectiveCloud115{snaps: snaps}
	s := newShareFilterTestService(t, hive, drive)

	res, err := s.TransferHDHiveGap(ctx, map[string]any{
		"slug":                "ff8490641a0941188e6c866718ef8aab",
		"title":               "心诉 (2026)",
		"media_title":         "心诉",
		"year":                "2026",
		"media_type":          "tv",
		"tmdb_id":             279405,
		"unlock_points":       0,
		"unlock_points_known": true,
		"target_season":       1,
		"target_episodes":     []int{13, 14},
	})
	if err != nil {
		t.Fatalf("TransferHDHiveGap failed: %v", err)
	}
	if res["transferred"] != true || drive.wholeCalls.Load() != 0 || drive.selectiveCalls.Load() != 1 {
		t.Fatalf("expected 1 selective transfer and 0 whole transfers, got res=%v whole=%d selective=%d",
			res, drive.wholeCalls.Load(), drive.selectiveCalls.Load())
	}
	wantIDs := []string{"fid_ep_13", "fid_ep_14", "fid_sub_13"}
	if !slices.Equal(drive.lastFileIDs, wantIDs) {
		t.Fatalf("transferred file_ids = %v, want %v", drive.lastFileIDs, wantIDs)
	}
	if gotEps, _ := res["matched_episodes"].([]int); !slices.Equal(gotEps, []int{13, 14}) {
		t.Fatalf("matched_episodes = %v, want [13 14]", gotEps)
	}
}

func TestGapAutofillNestedMultiSeasonFoldersPruneOtherSeasons(t *testing.T) {
	ctx := context.Background()
	snaps := map[string][]cloud115.ShareSnapItem{
		"swmultiseason:0": {
			{Name: "Show Name (2025)", CID: "dir_show", IsDir: true},
		},
		"swmultiseason:dir_show": {
			{Name: "Specials", CID: "dir_sp", IsDir: true},
			{Name: "Season 01", CID: "dir_s1", IsDir: true},
			{Name: "Season 2", CID: "dir_s2", IsDir: true},
		},
		"swmultiseason:dir_sp": {
			{Name: "E13.mkv", FileID: "fid_sp_13"},
		},
		"swmultiseason:dir_s1": {
			{Name: "Show.S01E12.2160p.mkv", FileID: "fid_s1_12"},
			{Name: "Show.S01E13.2160p.mkv", FileID: "fid_s1_13"},
		},
		"swmultiseason:dir_s2": {
			{Name: "EP12.mkv", FileID: "fid_s2_12"},
			{Name: "EP13.mkv", FileID: "fid_s2_13"},
		},
	}

	t.Run("target Season 1 prunes Season 2 and Specials", func(t *testing.T) {
		drive := &fakeSelectiveCloud115{snaps: snaps}
		s := newShareFilterTestService(t, &dynamicShareHDHive{shareCode: "swmultiseason"}, drive)
		_, err := s.TransferCloud115Link(ctx, Cloud115TransferRequest{
			ShareURL:       "https://115.com/s/swmultiseason?password=abcd",
			TargetCID:      "cid_show",
			MediaType:      "tv",
			TargetSeason:   1,
			TargetEpisodes: []int{13},
		})
		if err != nil {
			t.Fatalf("TransferCloud115Link failed: %v", err)
		}
		if !slices.Equal(drive.lastFileIDs, []string{"fid_s1_13"}) {
			t.Fatalf("got file_ids=%v, want [fid_s1_13]", drive.lastFileIDs)
		}
		// Root + dir_show + dir_s1 = 3 snap requests (dir_sp and dir_s2 pruned without HTTP calls!).
		if drive.snapCalls.Load() != 3 {
			t.Fatalf("expected 3 bounded GetShareSnap calls with pruning, got %d", drive.snapCalls.Load())
		}
	})

	t.Run("target Season 2 with bare EP13 creates Season 2 subfolder under targetCID", func(t *testing.T) {
		drive := &fakeSelectiveCloud115{snaps: snaps}
		s := newShareFilterTestService(t, &dynamicShareHDHive{shareCode: "swmultiseason"}, drive)
		_, err := s.TransferCloud115Link(ctx, Cloud115TransferRequest{
			ShareURL:       "https://115.com/s/swmultiseason?password=abcd",
			TargetCID:      "cid_show",
			MediaType:      "tv",
			TargetSeason:   2,
			TargetEpisodes: []int{13},
		})
		if err != nil {
			t.Fatalf("TransferCloud115Link S2 failed: %v", err)
		}
		if !slices.Equal(drive.lastFileIDs, []string{"fid_s2_13"}) {
			t.Fatalf("got file_ids=%v, want [fid_s2_13]", drive.lastFileIDs)
		}
		if drive.lastTargetCID != "cid_show/Season 2" {
			t.Fatalf("expected Season 2 subfolder targetCID, got %q", drive.lastTargetCID)
		}
	})
}

func TestGapAutofillFlatChineseAndEPNamingAndMultiEpisodeRanges(t *testing.T) {
	ctx := context.Background()
	snaps := map[string][]cloud115.ShareSnapItem{
		"swflatcn:0": {
			{Name: "隐瞒之事 全16集 第01集 4K.2160p.H265.10bit.mkv", FileID: "fid_01"},
			{Name: "隐瞒之事 第十二集 4K.2160p.mkv", FileID: "fid_12"},
			{Name: "隐瞒之事 第13集 {tmdbid=254364} 2160p.HDR10.mkv", FileID: "fid_13"},
			{Name: "隐瞒之事 EP14 2160p.HDR10.mkv", FileID: "fid_14"},
			{Name: "隐瞒之事 S01E15-E16 2160p.mkv", FileID: "fid_15_16"},
			{Name: "隐瞒之事 NCOP.mkv", FileID: "fid_ncop"},
			{Name: "隐瞒之事 预告片.mp4", FileID: "fid_trailer"},
		},
	}
	drive := &fakeSelectiveCloud115{snaps: snaps}
	s := newShareFilterTestService(t, &dynamicShareHDHive{shareCode: "swflatcn"}, drive)

	_, err := s.TransferCloud115Link(ctx, Cloud115TransferRequest{
		ShareURL:       "https://115cdn.com/s/swflatcn",
		Passcode:       "pass",
		TargetCID:      "cid_tv",
		MediaType:      "tv",
		TargetSeason:   1,
		TargetEpisodes: []int{13, 14, 16},
	})
	if err != nil {
		t.Fatalf("TransferCloud115Link failed: %v", err)
	}
	want := []string{"fid_13", "fid_14", "fid_15_16"}
	if !slices.Equal(drive.lastFileIDs, want) {
		t.Fatalf("file_ids = %v, want %v", drive.lastFileIDs, want)
	}
}

func TestGapAutofillFallbacksAndMovieNonGapUnchanged(t *testing.T) {
	ctx := context.Background()

	t.Run("opaque filenames fall back safely to whole-share transfer", func(t *testing.T) {
		snaps := map[string][]cloud115.ShareSnapItem{
			"swopaque:0": {
				{Name: "release_hash_alpha_4k_hevc.mkv", FileID: "fid_a"},
				{Name: "release_hash_beta_4k_hevc.mkv", FileID: "fid_b"},
			},
		}
		drive := &fakeSelectiveCloud115{snaps: snaps}
		s := newShareFilterTestService(t, &dynamicShareHDHive{shareCode: "swopaque"}, drive)
		res, err := s.TransferCloud115Link(ctx, Cloud115TransferRequest{
			ShareURL:       "https://115.com/s/swopaque",
			TargetCID:      "cid_tv",
			MediaType:      "tv",
			TargetSeason:   1,
			TargetEpisodes: []int{13},
		})
		if err != nil || res["transferred"] != true || drive.wholeCalls.Load() != 1 || drive.selectiveCalls.Load() != 0 {
			t.Fatalf("opaque share should fall back to whole transfer: res=%v err=%v whole=%d sel=%d",
				res, err, drive.wholeCalls.Load(), drive.selectiveCalls.Load())
		}
	})

	t.Run("stale parsed pack lacking target episodes skips transfer instead of dumping old episodes", func(t *testing.T) {
		snaps := map[string][]cloud115.ShareSnapItem{
			"swstale12:0": {
				{Name: "Show.S01E01.mkv", FileID: "fid_01"},
				{Name: "Show.S01E12.mkv", FileID: "fid_12"},
			},
		}
		drive := &fakeSelectiveCloud115{snaps: snaps}
		s := newShareFilterTestService(t, &dynamicShareHDHive{shareCode: "swstale12"}, drive)
		_, err := s.TransferCloud115Link(ctx, Cloud115TransferRequest{
			ShareURL:       "https://115.com/s/swstale12",
			TargetCID:      "cid_tv",
			MediaType:      "tv",
			TargetSeason:   1,
			TargetEpisodes: []int{13, 14},
		})
		if !errors.Is(err, resources.ErrTransferNotStarted) || drive.wholeCalls.Load() != 0 || drive.selectiveCalls.Load() != 0 {
			t.Fatalf("stale pack must return ErrTransferNotStarted with 0 transfers: err=%v whole=%d sel=%d",
				err, drive.wholeCalls.Load(), drive.selectiveCalls.Load())
		}
	})

	t.Run("movie and manual non-gap transfers never invoke share snapshot filtering", func(t *testing.T) {
		drive := &fakeSelectiveCloud115{}
		s := newShareFilterTestService(t, &dynamicShareHDHive{shareCode: "swmovie"}, drive)

		// Movie transfer (even if target_episodes were accidentally supplied)
		resMovie, err := s.TransferCloud115Link(ctx, Cloud115TransferRequest{
			ShareURL:       "https://115.com/s/swmovie",
			TargetCID:      "cid_movie",
			MediaType:      "movie",
			TargetSeason:   1,
			TargetEpisodes: []int{1},
		})
		if err != nil || resMovie["transferred"] != true || drive.snapCalls.Load() != 0 || drive.wholeCalls.Load() != 1 {
			t.Fatalf("movie transfer altered: res=%v err=%v snaps=%d whole=%d",
				resMovie, err, drive.snapCalls.Load(), drive.wholeCalls.Load())
		}

		// Manual TV / Refiner wash transfer (no TargetEpisodes)
		resManual, err := s.TransferHDHiveManualWithMediaType(ctx, "manual-wash-slug", "心诉 4K DoVi", "cid_tv", "tv", false)
		if err != nil || resManual["transferred"] != true || drive.snapCalls.Load() != 0 || drive.wholeCalls.Load() != 2 {
			t.Fatalf("manual/wash transfer altered: res=%v err=%v snaps=%d whole=%d",
				resManual, err, drive.snapCalls.Load(), drive.wholeCalls.Load())
		}
	})
}

func TestHDHiveGapRepeatUnlockPreventionAllowsFutureNewlyAiredEpisodes(t *testing.T) {
	ctx := context.Background()
	snaps := map[string][]cloud115.ShareSnapItem{
		"swpack14:0": {
			{Name: "Show.S01E12.mkv", FileID: "fid_12"},
			{Name: "Show.S01E13.mkv", FileID: "fid_13"},
			{Name: "Show.S01E14.mkv", FileID: "fid_14"},
		},
		"swpack16:0": {
			{Name: "Show.S01E12.mkv", FileID: "fid_12"},
			{Name: "Show.S01E13.mkv", FileID: "fid_13"},
			{Name: "Show.S01E14.mkv", FileID: "fid_14"},
			{Name: "Show.S01E15.mkv", FileID: "fid_15"},
			{Name: "Show.S01E16.mkv", FileID: "fid_16"},
		},
	}
	hive := &dynamicShareHDHive{shareCode: "swpack14"}
	drive := &fakeSelectiveCloud115{snaps: snaps}
	s := newShareFilterTestService(t, hive, drive)

	// 1) Initial transfer for newly aired [13, 14] unlocks once and saves only fid_13, fid_14.
	res1, err := s.TransferHDHiveGap(ctx, map[string]any{
		"slug":                "ongoing-slug-1",
		"title":               "Show (2026)",
		"media_type":          "tv",
		"unlock_points":       0,
		"unlock_points_known": true,
		"target_season":       1,
		"target_episodes":     []int{13, 14},
	})
	if err != nil || res1["transferred"] != true || hive.unlockCalls.Load() != 1 || !slices.Equal(drive.lastFileIDs, []string{"fid_13", "fid_14"}) {
		t.Fatalf("step 1 failed: res=%v err=%v unlocks=%d fids=%v", res1, err, hive.unlockCalls.Load(), drive.lastFileIDs)
	}

	// 2) Repeat call for [13, 14] (or subset [14]) on the same slug MUST be blocked before calling Unlock.
	for _, dupEps := range [][]int{{13, 14}, {14}} {
		if _, err := s.TransferHDHiveGap(ctx, map[string]any{
			"slug":                "ongoing-slug-1",
			"title":               "Show (2026)",
			"media_type":          "tv",
			"unlock_points":       0,
			"unlock_points_known": true,
			"target_season":       1,
			"target_episodes":     dupEps,
		}); !errors.Is(err, resources.ErrTransferNotStarted) || hive.unlockCalls.Load() != 1 || drive.selectiveCalls.Load() != 1 {
			t.Fatalf("repeat episodes %v were not blocked: err=%v unlocks=%d transfers=%d",
				dupEps, err, hive.unlockCalls.Load(), drive.selectiveCalls.Load())
		}
	}

	// 3) Tomorrow E15 & E16 air; uploader updates the same slug to swpack16.
	// Passing [14, 15, 16] strips already-transferred 14 and transfers ONLY fid_15, fid_16!
	hive.shareCode = "swpack16"
	res2, err := s.TransferHDHiveGap(ctx, map[string]any{
		"slug":                "ongoing-slug-1",
		"title":               "Show (2026)",
		"media_type":          "tv",
		"unlock_points":       0,
		"unlock_points_known": true,
		"target_season":       1,
		"target_episodes":     []int{14, 15, 16},
	})
	if err != nil || res2["transferred"] != true || hive.unlockCalls.Load() != 2 || drive.selectiveCalls.Load() != 2 {
		t.Fatalf("future episodes [15,16] failed: res=%v err=%v unlocks=%d transfers=%d",
			res2, err, hive.unlockCalls.Load(), drive.selectiveCalls.Load())
	}
	if !slices.Equal(drive.lastFileIDs, []string{"fid_15", "fid_16"}) {
		t.Fatalf("step 3 transferred %v, want [fid_15 fid_16]", drive.lastFileIDs)
	}
}

func TestTransferCloud115LinkPreChecksBeforeAnchorAndCleansUpNewlyCreatedEmptyAnchorOnFailure(t *testing.T) {
	ctx := context.Background()

	// 1. Pre-check failure (RequireTargetEpisodes misses E09) MUST NOT create TMDB anchor folder.
	snaps := map[string][]cloud115.ShareSnapItem{
		"swanchor:0": {
			{Name: "Show.S01E01.mkv", FileID: "fid_01"},
		},
	}
	drive := &fakeSelectiveCloud115{
		snaps: snaps,
		foldersByParent: map[string][]Cloud115Folder{
			"123": {{CID: "123/剧集", ParentCID: "123", Name: "剧集"}},
		},
	}
	s := newShareFilterTestService(t, &fakeHDHive{}, drive)
	rebuild := false
	_, err := s.TransferCloud115Link(ctx, Cloud115TransferRequest{
		ShareURL:              "https://115.com/s/swanchor",
		TargetCID:             "123",
		MediaType:             "tv",
		TMDBID:                55501,
		Title:                 "测试剧",
		Year:                  "2026",
		TargetSeason:          1,
		TargetEpisodes:        []int{9},
		RequireTargetEpisodes: true,
		RebuildSTRM:           &rebuild,
	})
	if !errors.Is(err, ErrShareMissingTargetEpisodes) {
		t.Fatalf("expected ErrShareMissingTargetEpisodes, got %v", err)
	}
	if len(drive.createdFolders) != 0 {
		t.Fatalf("must not create TMDB anchor folder when pre-check fails, created=%v", drive.createdFolders)
	}

	// 2. Timeout or uncertain receipt error MUST NOT delete newly created folder (P1-4).
	for _, uncertainErr := range []error{context.DeadlineExceeded, errors.New("115 share receive uncertain timeout")} {
		uDrive := &fakeSelectiveCloud115{
			snaps: snaps,
			foldersByParent: map[string][]Cloud115Folder{
				"123": {{CID: "123/剧集", ParentCID: "123", Name: "剧集"}},
			},
			transferErr: uncertainErr,
		}
		uSvc := newShareFilterTestService(t, &fakeHDHive{}, uDrive)
		_, err = uSvc.TransferCloud115Link(ctx, Cloud115TransferRequest{
			ShareURL:              "https://115.com/s/swanchor",
			TargetCID:             "123",
			MediaType:             "tv",
			TMDBID:                55501,
			Title:                 "测试剧",
			Year:                  "2026",
			TargetSeason:          1,
			TargetEpisodes:        []int{1},
			RequireTargetEpisodes: true,
			RebuildSTRM:           &rebuild,
		})
		if err == nil {
			t.Fatalf("expected error for %v", uncertainErr)
		}
		if len(uDrive.deletedFolders) != 0 {
			t.Fatalf("timeout/uncertain error %v MUST NOT delete folder, deleted=%v", uncertainErr, uDrive.deletedFolders)
		}
	}

	// 3. Folder containing a file (with zero subdirectories) MUST NEVER be deleted even on definite pre-submit error.
	wantAnchor := "123/测试剧 (2026) {tmdbid=55501}"
	fileDrive := &fakeSelectiveCloud115{
		snaps: snaps,
		foldersByParent: map[string][]Cloud115Folder{
			"123": {{CID: "123/剧集", ParentCID: "123", Name: "剧集"}},
		},
		filesByParent: map[string][]cloud115.FileEntry{
			wantAnchor: {{FileID: "existing-file-1", ParentCID: wantAnchor, Name: "Show.S01E01.mkv", IsDir: false}},
		},
		transferErr: resources.ErrTransferRejected,
	}
	fileSvc := newShareFilterTestService(t, &fakeHDHive{}, fileDrive)
	_, err = fileSvc.TransferCloud115Link(ctx, Cloud115TransferRequest{
		ShareURL:              "https://115.com/s/swanchor",
		TargetCID:             "123",
		MediaType:             "tv",
		TMDBID:                55501,
		Title:                 "测试剧",
		Year:                  "2026",
		TargetSeason:          1,
		TargetEpisodes:        []int{1},
		RequireTargetEpisodes: true,
		RebuildSTRM:           &rebuild,
	})
	if err == nil {
		t.Fatalf("expected definite rejection error")
	}
	if len(fileDrive.deletedFolders) != 0 {
		t.Fatalf("folder with files (even 0 subdirs) MUST NEVER be deleted, deleted=%v", fileDrive.deletedFolders)
	}

	// 4. Definite pre-submit error (ErrTransferRejected) on newly created & verified-empty (0 files, 0 subdirs) folder safely cleans it up.
	drive.transferErr = resources.ErrTransferRejected
	_, err = s.TransferCloud115Link(ctx, Cloud115TransferRequest{
		ShareURL:              "https://115.com/s/swanchor",
		TargetCID:             "123",
		MediaType:             "tv",
		TMDBID:                55501,
		Title:                 "测试剧",
		Year:                  "2026",
		TargetSeason:          1,
		TargetEpisodes:        []int{1},
		RequireTargetEpisodes: true,
		RebuildSTRM:           &rebuild,
	})
	if err == nil {
		t.Fatalf("expected transfer failure")
	}
	if !slices.Contains(drive.createdFolders, wantAnchor) {
		t.Fatalf("expected anchor %q created, got %v", wantAnchor, drive.createdFolders)
	}
	if !slices.Contains(drive.deletedFolders, wantAnchor) {
		t.Fatalf("expected newly created empty anchor %q deleted on definite pre-submit failure, deleted=%v", wantAnchor, drive.deletedFolders)
	}

	// 5. Pre-existing TMDB anchor folder MUST NEVER be deleted even on definite pre-submit failure.
	existingDrive := &fakeSelectiveCloud115{
		snaps: snaps,
		foldersByParent: map[string][]Cloud115Folder{
			"123": {{CID: "pre-existing-anchor", ParentCID: "123", Name: "测试剧 (2026) {tmdbid=55501}"}},
		},
		transferErr: resources.ErrTransferRejected,
	}
	s2 := newShareFilterTestService(t, &fakeHDHive{}, existingDrive)
	_, err = s2.TransferCloud115Link(ctx, Cloud115TransferRequest{
		ShareURL:              "https://115.com/s/swanchor",
		TargetCID:             "123",
		MediaType:             "tv",
		TMDBID:                55501,
		Title:                 "测试剧",
		Year:                  "2026",
		TargetSeason:          1,
		TargetEpisodes:        []int{1},
		RequireTargetEpisodes: true,
		RebuildSTRM:           &rebuild,
	})
	if err == nil {
		t.Fatalf("expected transfer failure on pre-existing anchor")
	}
	if len(existingDrive.deletedFolders) != 0 {
		t.Fatalf("pre-existing anchor folder must NEVER be deleted on failure, deleted=%v", existingDrive.deletedFolders)
	}

	// 6. P1-4: Canceled parent context MUST NEVER call DeleteFiles (does not detach ctx).
	cancelDrive := &fakeSelectiveCloud115{}
	cancelSvc := newShareFilterTestService(t, &fakeHDHive{}, cancelDrive)
	canceledCtx, cancel := context.WithCancel(ctx)
	cancel()
	cancelSvc.CleanupEmptyCloud115Folder(canceledCtx, "123", "123/new-empty-anchor")
	if len(cancelDrive.deletedFolders) != 0 {
		t.Fatalf("canceled ctx MUST NEVER delete folder, deleted=%v", cancelDrive.deletedFolders)
	}
}
