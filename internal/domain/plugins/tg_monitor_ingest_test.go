package plugins

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"mediahub-go/internal/domain/resources"
	"mediahub-go/internal/platform/throttle"
)

type tgMatchFunc func(context.Context, TGChannelMessage) (*GapMatchTarget, error)

func (f tgMatchFunc) FindMatchingTarget(ctx context.Context, msg TGChannelMessage) (*GapMatchTarget, error) {
	return f(ctx, msg)
}

type tgIngestDrive struct {
	*stubCategoryCloud115
	wholeURL, wholeCID string
	wholeErr           error
	verifiedErr        error
	verifiedRelease    resources.TGRelease
	verifiedFile       string
}

func (d *tgIngestDrive) TransferTGWholeShare(ctx context.Context, shareURL string, target TGTransferTarget) (string, error) {
	d.wholeURL = shareURL
	if d.wholeErr != nil {
		return "", d.wholeErr
	}
	d.wholeCID = target(ctx)
	return d.wholeCID, nil
}

func (d *tgIngestDrive) TransferVerifiedTGShare(ctx context.Context, release resources.TGRelease, target TGTransferTarget) (string, error) {
	d.verifiedRelease = release
	if d.verifiedErr != nil {
		return "", d.verifiedErr
	}
	if d.verifiedFile != "" && !release.MatchesVideo(d.verifiedFile) {
		return "", errors.Join(resources.ErrTransferNotStarted, resources.NoMatch)
	}
	cid := target(ctx)
	_, err := d.TransferShare(ctx, release.ShareURL, "", cid)
	return cid, err
}

func TestRetryTGMatchUsesVerifiedTitleWithProductionExcerpt(t *testing.T) {
	const (
		excerpt = "📺    心诉 (2026) S01E16   ✨  4K WEB-DL DDP 5 1 \n\n  🌟    评分：  9.5\n  📽    类型：  剧情, 悬疑"
		file    = "心诉.S01E16.第16集.2160p.WEB-DL.H265.DDP 5.1.mkv"
		wrong   = "广州风云.S01E16.第16集.2160p.mkv"
		anchor  = "心诉 (2026) {tmdbid=279405}"
	)
	for _, tc := range []struct {
		name, excerpt, filename, wantStatus string
	}{
		{"production", excerpt, file, "transferred"},
		{"channel_tags", "【新剧更新】 #国剧 " + excerpt, file, "transferred"},
		{"other_series_in_share", excerpt, wrong, "transfer_failed"},
		{"other_series_in_caption_and_share", strings.Replace(excerpt, "心诉", "广州风云", 1), wrong, "skip"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			drive := &tgIngestDrive{verifiedFile: tc.filename, stubCategoryCloud115: &stubCategoryCloud115{
				folders: map[string][]Cloud115Folder{"800": {{CID: "801", Name: "剧集"}}},
			}}
			var matchedTitle string
			s := NewService(WithDryRun(false), WithCloud115Client(drive), WithGapMatcher(tgMatchFunc(
				func(_ context.Context, msg TGChannelMessage) (*GapMatchTarget, error) {
					matchedTitle = msg.Title
					return &GapMatchTarget{MatchKind: "new", MediaType: "tv", Title: "心诉", Year: "2026", TMDBID: "279405", Season: 1, Episode: 16}, nil
				})))
			defer s.CloseAiying()
			setTGTestDriveLive(t, s)
			saveTGTestConfig(t, s, map[string]any{"target_cid": "800"})
			prior := TGMatchRecord{DedupeKey: "QukanMovie:13388", Channel: "QukanMovie", MessageID: 13388,
				Title: "心诉", TMDBID: "279405", Season: 1, Episode: 16, ShareURL: "https://115.com/s/fixture",
				Status: "transfer_failed", MatchKind: "new",
				Detail: map[string]any{"raw_excerpt": tc.excerpt, "year": "2026", "media_type": "tv"}}
			if err := s.store.saveTGMatch(ctx, prior); err != nil {
				t.Fatal(err)
			}
			retried, err := s.RetryTGMatch(ctx, prior.DedupeKey, nil)
			if err != nil || retried.Status != tc.wantStatus {
				t.Fatalf("retry = %+v, err = %v, verified release = %+v", retried, err, drive.verifiedRelease)
			}
			saved, ok, err := s.store.getTGMatch(ctx, prior.DedupeKey)
			if err != nil || !ok || saved.Status != tc.wantStatus {
				t.Fatalf("persisted retry = %+v, found = %t, err = %v", saved, ok, err)
			}
			if tc.wantStatus == "transferred" {
				wantCID := "created-" + anchor
				if matchedTitle != "心诉" || !drive.verifiedRelease.Matches("心诉", 1, 16) ||
					len(drive.created) != 1 || drive.created[0] != "801/"+anchor ||
					drive.lastTransfer != wantCID || saved.Detail["target_cid"] != wantCID {
					t.Fatalf("matcher title = %q, release = %+v, created = %v, received to = %q, detail = %v",
						matchedTitle, drive.verifiedRelease, drive.created, drive.lastTransfer, saved.Detail)
				}
			} else if drive.createCalls.Load() != 0 || drive.lastTransfer != "" {
				t.Fatalf("wrong series created %v and transferred to %q", drive.created, drive.lastTransfer)
			}
		})
	}
}

func TestTGIngestResolvesTMDBFolderOnlyAfterSharePreflight(t *testing.T) {
	const anchor = "心诉 (2026) {tmdbid=279405}"
	for _, tc := range []struct {
		name, wantStatus string
		reason           resources.Code
		dryRun           bool
	}{
		{name: "matched", wantStatus: "transferred"},
		{name: "wrong_episode", wantStatus: "transfer_failed", reason: resources.NoMatch},
		{name: "expired_share", wantStatus: "transfer_failed", reason: resources.TGShareInvalid},
		{name: "dry_run", wantStatus: "dry_run_matched", dryRun: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			drive := &tgIngestDrive{stubCategoryCloud115: &stubCategoryCloud115{folders: map[string][]Cloud115Folder{
				"800": {{CID: "801", Name: "剧集"}},
			}}}
			if tc.reason != "" {
				drive.verifiedErr = errors.Join(resources.ErrTransferNotStarted, tc.reason)
			}
			s := NewService(WithDryRun(false), WithCloud115Client(drive), WithGapMatcher(tgMatchFunc(
				func(context.Context, TGChannelMessage) (*GapMatchTarget, error) {
					return &GapMatchTarget{MatchKind: "new", MediaType: "tv", Title: "心诉", Year: "2026", TMDBID: "279405", Season: 1, Episode: 16}, nil
				})))
			defer s.CloseAiying()
			setTGTestDriveLive(t, s)
			saveTGTestConfig(t, s, map[string]any{"target_cid": "800"})
			rec, err := s.processTGScanPost(ctx, "QukanMovie", TGChannelMessage{
				MessageID: 1, Text: "心诉.S01E16.第16集", ShareURLs: []string{"https://115.com/s/fixture"},
			}, TGMatchRecord{}, tc.dryRun, false)
			if err != nil || rec.Status != tc.wantStatus {
				t.Fatalf("status = %q, err = %v, want %q", rec.Status, err, tc.wantStatus)
			}
			var wantEpisode int
			if !tc.dryRun {
				wantEpisode = 16
			}
			if drive.verifiedRelease.Episode != wantEpisode || drive.wholeURL != "" {
				t.Fatalf("unexpected transfer path: %+v, whole share %q", drive.verifiedRelease, drive.wholeURL)
			}
			if tc.wantStatus == "transferred" {
				wantCID := "created-" + anchor
				if drive.createCalls.Load() != 1 || len(drive.created) != 1 || drive.created[0] != "801/"+anchor ||
					drive.lastTransfer != wantCID || rec.Detail["target_cid"] != wantCID {
					t.Fatalf("created %v, received to %q, detail %v", drive.created, drive.lastTransfer, rec.Detail)
				}
			} else if drive.listCalls.Load() != 0 || drive.createCalls.Load() != 0 || drive.lastTransfer != "" {
				t.Fatalf("resolved destination before preflight passed: listed %d, created %v, received to %q",
					drive.listCalls.Load(), drive.created, drive.lastTransfer)
			}
		})
	}
}

func TestTGMonitorMergesUpstreamIntakeAndVerifiedGapPath(t *testing.T) {
	ctx := context.Background()
	const anchor = "电影标题 (2026) {tmdbid=11}"
	drive := &tgIngestDrive{stubCategoryCloud115: &stubCategoryCloud115{folders: map[string][]Cloud115Folder{
		"800": {{CID: "801", Name: "电影"}},
		"801": {{CID: "802", Name: anchor}},
	}}}
	quark := &fakeQuark{}
	s := NewService(WithDryRun(false), WithCloud115Client(drive), WithQuarkClient(quark),
		WithGapMatcher(tgMatchFunc(func(_ context.Context, msg TGChannelMessage) (*GapMatchTarget, error) {
			switch msg.MessageID {
			case 1:
				return &GapMatchTarget{MatchKind: "request", MediaType: "movie", Title: "电影标题", Year: "2026", TMDBID: "11"}, nil
			case 2:
				return &GapMatchTarget{MatchKind: "new", MediaType: "tv", Title: "新剧", Season: 1}, nil
			case 3:
				return &GapMatchTarget{MatchKind: "gap", MediaType: "tv", Title: "剧名", Season: 2, Episode: 3}, nil
			case 4:
				t.Fatal("verified episode was passed to the broader matcher")
			}
			return &GapMatchTarget{Skip: true, MatchKind: "skip", ReasonCode: "missing_s01"}, nil
		})),
		WithTelegramClient(tgFetchFunc(func(_ context.Context, _ TGChannelConfig, since int64, _ int) ([]TGChannelMessage, error) {
			if since != 0 {
				return nil, nil
			}
			return []TGChannelMessage{
				{MessageID: 1, Text: "电影标题\n提取码：code-1", ShareURLs: []string{"https://115.com/s/movie"}},
				{MessageID: 2, Text: "新剧 全1季", ShareURLs: []string{"https://115.com/s/series", "https://pan.quark.cn/s/series"}},
				{MessageID: 3, Text: "剧名 S02 全集", ShareURLs: []string{"https://115.com/s/unverified"}},
				{MessageID: 4, Text: "剧名 S02E04", ShareURLs: []string{"https://115.com/s/episode"}},
				{MessageID: 5, Text: "另一部剧 S02 全集", ShareURLs: []string{"https://115.com/s/missing"}},
			}, nil
		})))
	defer s.CloseAiying()
	saveTGTestConfig(t, s, map[string]any{"channels": "https://t.me/Fixture", "target_cid": "800", "prefer_115": false})
	setTGTestDriveLive(t, s)
	gaps := 0
	s.SetTGGapProcessor(func(_ context.Context, release resources.TGRelease, dry bool) (resources.TGGapStatus, error) {
		if !release.Matches("剧名", 2, 4) {
			t.Fatalf("non-episode reached gap processor: %+v", release)
		}
		if dry {
			return resources.TGGapMatched, nil
		}
		gaps++
		return resources.TGGapTransferred, nil
	})
	dry := true
	preview, err := s.ScanTGChannels(ctx, TGScanRequest{DryRun: &dry})
	if err != nil || preview.Transferred != 0 || len(preview.Matches) != 5 || quark.transferCalls.Load() != 0 || drive.wholeURL != "" {
		t.Fatalf("preview wrote transfers or missed decisions: %+v %v", preview, err)
	}
	result, err := s.ScanTGChannels(ctx, TGScanRequest{})
	if err != nil || result.Transferred != 3 || result.ScannedMsgs != 0 || gaps != 1 || quark.transferCalls.Load() == 0 {
		t.Fatalf("unexpected merged scan: %+v %v", result, err)
	}
	matches := map[int64]TGMatchRecord{}
	for _, match := range result.Matches {
		matches[match.MessageID] = match
	}
	if drive.wholeCID != "802" || drive.wholeURL != "https://115.com/s/movie?password=code-1" ||
		strings.Contains(matches[1].Detail["raw_excerpt"].(string), "code-1") {
		t.Fatalf("movie routing or passcode handling failed: cid=%q match=%+v", drive.wholeCID, matches[1].Status)
	}
	if matches[2].Detail["quark_job_id"] == nil || matches[3].Status != "skip" || matches[4].MatchKind != "gap" ||
		matches[5].Detail["reason_code"] != "missing_s01" {
		t.Fatalf("upstream matcher decisions or gap guard were lost: %+v", matches)
	}
}

func TestTGIngestManualPreflightPreservesReplayState(t *testing.T) {
	ctx := context.Background()
	drive := &tgIngestDrive{stubCategoryCloud115: &stubCategoryCloud115{folders: map[string][]Cloud115Folder{}},
		wholeErr: resources.ErrTransferNotStarted}
	s := NewService(WithDryRun(false), WithCloud115Client(drive), WithGapMatcher(tgMatchFunc(
		func(context.Context, TGChannelMessage) (*GapMatchTarget, error) {
			return &GapMatchTarget{MatchKind: "request", MediaType: "movie", Title: "电影标题"}, nil
		})))
	defer s.CloseAiying()
	setTGTestDriveLive(t, s)
	saveTGTestConfig(t, s, map[string]any{"target_cid": "800"})
	prior := TGMatchRecord{DedupeKey: "Fixture:1", Channel: "Fixture", MessageID: 1, Status: "transfer_deferred",
		ShareURL: "https://115.com/s/movie", Detail: map[string]any{"defer_attempts": 2}}
	if err := s.store.saveTGMatch(ctx, prior); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RetryTGMatch(ctx, prior.DedupeKey, nil); !errors.Is(err, errTGTransferDeferred) {
		t.Fatalf("retry returned %v", err)
	}
	saved, _, err := s.store.getTGMatch(ctx, prior.DedupeKey)
	if err != nil || saved.Status != prior.Status || saved.Detail["defer_attempts"] != 2 {
		t.Fatalf("retry corrupted the replay state: %+v %v", saved, err)
	}
	if drive.listCalls.Load() != 0 || drive.createCalls.Load() != 0 {
		t.Fatalf("failed whole-share preflight resolved a directory: %v", drive.created)
	}
}

type tgIngestFailingQuark struct {
	fakeQuark
	failFile string
}

func (q *tgIngestFailingQuark) TransferItem(ctx context.Context, code string, item QuarkJobItem, cid string) (*Cloud115TransferResult, error) {
	if item.FileID == q.failFile {
		return nil, errors.New("invalid share")
	}
	return q.fakeQuark.TransferItem(ctx, code, item, cid)
}

func TestTGIngestQuarkFailureStates(t *testing.T) {
	rateLimited := &fakeQuark{}
	rateLimited.rateLimitOnce.Store(true)
	tests := []struct {
		name      string
		quark     QuarkClient
		disabled  bool
		blocked   bool
		processed int
		want      resources.TGGapStatus
	}{
		{name: "missing cookie", want: resources.TGGapDeferred},
		{name: "disabled plugin", quark: &fakeQuark{}, disabled: true, want: resources.TGGapDeferred},
		{name: "throttle deadline before first item", quark: &fakeQuark{}, blocked: true, want: resources.TGGapDeferred},
		{name: "rate limit reported in job", quark: rateLimited, want: resources.TGGapDeferred},
		{name: "terminal failure on first item", quark: &tgIngestFailingQuark{failFile: "qf1"}, want: resources.TGGapFailed},
		{name: "failure after a write", quark: &tgIngestFailingQuark{failFile: "qf2"}, processed: 1, want: resources.TGGapPending},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			bt := throttle.NewBatchThrottle(throttle.Config{SleepFunc: func(context.Context, time.Duration) error {
				return context.DeadlineExceeded
			}})
			if tc.blocked {
				bt.RecordRateLimit(0, "fixture rate limit")
			}
			s := NewService(WithDryRun(false), WithCloud115Client(&fakeCloud115{}), WithQuarkClient(tc.quark), WithThrottle(bt),
				WithGapMatcher(tgMatchFunc(func(context.Context, TGChannelMessage) (*GapMatchTarget, error) {
					return &GapMatchTarget{MatchKind: "request", Title: "剧名"}, nil
				})))
			defer s.CloseAiying()
			saveTGTestConfig(t, s, map[string]any{"target_cid": "800"})
			setTGTestDriveLive(t, s)
			if tc.disabled {
				if _, err := s.DisablePlugin(ctx, "quark115"); err != nil {
					t.Fatal(err)
				}
			}
			post := TGChannelMessage{MessageID: 1, Text: "剧名", ShareURLs: []string{"https://pan.quark.cn/s/fixture"}}
			rec, err := s.processTGScanPost(ctx, "Fixture", post, TGMatchRecord{}, false, false)
			if err != nil || rec.Status != string(tc.want) {
				t.Fatalf("want %s, got %s (%v)", tc.want, rec.Status, err)
			}
			saved, ok, err := s.store.getTGMatch(ctx, rec.DedupeKey)
			if err != nil || !ok || saved.Status != string(tc.want) || tgCanReplay(saved) != (tc.want == resources.TGGapDeferred) {
				t.Fatalf("unexpected persisted replay state: status=%s found=%v err=%v", saved.Status, ok, err)
			}
			if !tc.disabled {
				id, _ := saved.Detail["quark_job_id"].(string)
				job, err := s.GetQuark115Job(ctx, id)
				if err != nil || job.Status != "failed" || job.ProcessedItems != tc.processed {
					t.Fatalf("unexpected quark receipt: status=%s processed=%d err=%v", job.Status, job.ProcessedItems, err)
				}
			}
			if tc.want == resources.TGGapFailed {
				// A terminal zero-item failure may still be retried manually.
				tc.quark.(*tgIngestFailingQuark).failFile = ""
				retried, err := s.RetryTGMatch(ctx, rec.DedupeKey, nil)
				if err != nil || retried.Status != string(resources.TGGapTransferred) {
					t.Fatalf("retry did not transfer: status=%s err=%v", retried.Status, err)
				}
			}
		})
	}
}
