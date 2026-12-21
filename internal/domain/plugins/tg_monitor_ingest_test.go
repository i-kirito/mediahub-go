package plugins

import (
	"context"
	"errors"
	"strings"
	"testing"

	"mediahub-go/internal/domain/resources"
)

type tgMatchFunc func(context.Context, TGChannelMessage) (*GapMatchTarget, error)

func (f tgMatchFunc) FindMatchingTarget(ctx context.Context, msg TGChannelMessage) (*GapMatchTarget, error) {
	return f(ctx, msg)
}

type tgIngestDrive struct {
	*stubCategoryCloud115
	wholeURL, wholeCID string
	wholeErr           error
}

func (d *tgIngestDrive) TransferTGWholeShare(_ context.Context, shareURL, cid string) error {
	d.wholeURL, d.wholeCID = shareURL, cid
	return d.wholeErr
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
}
