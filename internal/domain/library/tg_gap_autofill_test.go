package library

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"mediahub-go/internal/domain/plugins"
	"mediahub-go/internal/domain/resources"
)

type gapTGFeed struct {
	calls int
	posts []plugins.TGChannelMessage
}

func (f *gapTGFeed) Configured() bool { return true }
func (f *gapTGFeed) FetchChannelMessages(_ context.Context, _ plugins.TGChannelConfig, since int64, _ int) ([]plugins.TGChannelMessage, error) {
	f.calls++
	return slices.DeleteFunc(slices.Clone(f.posts), func(post plugins.TGChannelMessage) bool { return post.MessageID <= since }), nil
}

type gapTGDrive struct {
	plugins.Cloud115Client
	episodes []int
	err      error
}

func (d *gapTGDrive) Configured() bool { return true }
func (d *gapTGDrive) TransferVerifiedTGShare(_ context.Context, release resources.TGRelease, cid string) error {
	if cid != "654" {
		return errors.New("unexpected target")
	}
	d.episodes = append(d.episodes, release.Episode)
	return d.err
}

func setupGapTG(t *testing.T, s *Service, feed *gapTGFeed, drive *gapTGDrive) *plugins.Service {
	t.Helper()
	p := plugins.NewService(plugins.WithDryRun(false), plugins.WithDB(s.dbReader, s.dbWriter),
		plugins.WithTelegramClient(feed), plugins.WithCloud115Client(drive))
	t.Cleanup(p.CloseAiying)
	ctx := context.Background()
	if _, err := p.SavePluginConfig(ctx, "cloud115", map[string]any{"dry_run": false}, "test"); err != nil {
		t.Fatal(err)
	}
	if _, err := p.SavePluginConfig(ctx, "tg_channel_monitor", map[string]any{
		"channels": "https://t.me/Fixture", "target_cid": "654", "api_hash": "", "bot_token": "", "session_string": "",
	}, "test"); err != nil {
		t.Fatal(err)
	}
	s.AttachTGGapSource(p.TGGapSource, p.TransferTGGap)
	p.SetTGGapProcessor(s.ProcessTGMonitorGap)
	return p
}

func tgGapPost(id int64, title, share string) plugins.TGChannelMessage {
	return plugins.TGChannelMessage{Channel: "Fixture", MessageID: id, Text: title, ShareURLs: []string{share}}
}

func TestTGGapFallbackAfterQuotaPointsAndAcrossSeries(t *testing.T) {
	ctx := context.Background()
	first, second := gapFixtureRecord("series_a", 1, ""), gapFixtureRecord("series_b", 2, "")
	second.SeriesName = "其他剧"
	s, _, _ := gapWorkerFixture(t, first, second)
	feed := &gapTGFeed{posts: []plugins.TGChannelMessage{
		tgGapPost(1, "剧名 S01E01", "https://115.com/s/first"), tgGapPost(2, "其他剧 S01E02", "https://115.com/s/second"),
		tgGapPost(3, "剧名 S02E01", "https://115.com/s/wrongseason"), tgGapPost(4, "剧名 S01E03", "https://115.com/s/wrongep"),
		tgGapPost(5, "假剧名 S01E01", "https://115.com/s/wrongtitle"), tgGapPost(6, "剧名 S01E01", "https://pan.quark.cn/s/quark"),
	}}
	drive := &gapTGDrive{}
	setupGapTG(t, s, feed, drive)
	var hdhiveTries int
	var notice string
	s.AttachResourceRouter(&resources.MultiSourceRouter{
		Order: func(context.Context) string { return "aiying_then_hdhive" },
		Aiying: func(context.Context, resources.Query) ([]map[string]any, error) {
			return nil, resources.MonthlyQuotaExhausted
		},
		HDHive: func(_ context.Context, q resources.Query) ([]map[string]any, error) {
			return []map[string]any{{"slug": q.SeriesID, "unlock_points": 4, "unlock_points_known": true, "eps": q.Episodes}}, nil
		},
	}, nil)
	s.AttachGapAutoFill(func(context.Context, map[string]any) (map[string]any, error) {
		hdhiveTries++
		return nil, resources.ErrHDHiveInsufficientPoints
	}, func(_ resources.Query, item map[string]any) ([]int, bool) { return item["eps"].([]int), true },
		nil, nil, func(_ context.Context, msg string) error { notice = msg; return nil })
	run := s.executeGapAutoFill(ctx, defaultGapAutoFillConfig(), false)
	if run.TG != 2 || run.Waiting != 2 || hdhiveTries != 1 || feed.calls != 1 || !slices.Equal(drive.episodes, []int{1, 2}) ||
		run.ProviderIssues[resources.Aiying] != resources.MonthlyQuotaExhausted || run.ProviderIssues[resources.HDHive] != resources.InsufficientPoints ||
		!strings.Contains(notice, "TG 转存 2 次") {
		t.Fatalf("three-source fallback: run=%+v drive=%v fetches=%d notice=%q", run, drive.episodes, feed.calls, notice)
	}
	for _, row := range []GapRecord{first, second} {
		if state := requireGapState(t, s, row, gapWaiting); state.provider != resources.TG {
			t.Fatalf("wrong provider: %+v", state)
		}
	}
	marks, err := s.ListTransferMarks(ctx)
	if err != nil || len(marks) != 2 || marks[0].Status != "autofill_transferred" || marks[1].Status != "autofill_transferred" {
		t.Fatalf("wrong TG transfer marks: %+v err=%v", marks, err)
	}
}

func TestTGGapUnionUsesOnlyRemainingEpisodes(t *testing.T) {
	ctx := context.Background()
	records := []GapRecord{gapFixtureRecord("series", 1, ""), gapFixtureRecord("series", 2, ""), gapFixtureRecord("series", 3, "")}
	s, _, _ := gapWorkerFixture(t, records...)
	feed := &gapTGFeed{posts: []plugins.TGChannelMessage{
		tgGapPost(1, "剧名 S01E01", "https://115.com/s/tgone"),
		tgGapPost(2, "剧名 S01E02", "https://115.com/s/tgtwo"),
		tgGapPost(3, "剧名 S01E03", "https://115.com/s/tgthree"),
		tgGapPost(4, "剧名 S01E03", "https://115.com/s/duplicatethree"),
	}}
	drive := &gapTGDrive{}
	p := setupGapTG(t, s, feed, drive)
	ai := &gapWorkerAiying{candidate: resources.TransferCandidate{
		Title: "剧名", URL: "https://115.com/s/aione", Kind: "115", Season: 1, Episodes: []int{1},
	}}
	s.AttachResourceRouter(&resources.MultiSourceRouter{
		Order: func(context.Context) string { return "aiying_then_hdhive" },
		Aiying: func(_ context.Context, q resources.Query) ([]map[string]any, error) {
			ai.candidate.Query = q
			return []map[string]any{{"slug": "aiying:fixture"}}, nil
		},
		HDHive: func(_ context.Context, q resources.Query) ([]map[string]any, error) {
			if !slices.Equal(q.Episodes, []int{2, 3}) {
				t.Fatalf("HDHive asked for already covered gaps: %v", q.Episodes)
			}
			return []map[string]any{{"slug": "hive-two"}}, nil
		},
	}, ai)
	s.AttachGapAutoFill(func(context.Context, map[string]any) (map[string]any, error) {
		return map[string]any{"transferred": true}, nil
	}, func(resources.Query, map[string]any) ([]int, bool) { return []int{2}, true }, nil, nil, nil)
	run := s.executeGapAutoFill(ctx, defaultGapAutoFillConfig(), false)
	if run.Aiying != 1 || run.HDHive != 1 || run.TG != 1 || run.Waiting != 3 || !slices.Equal(drive.episodes, []int{3}) {
		t.Fatalf("bad union: run=%+v transfers=%v", run, drive.episodes)
	}
	s.StartGapAutoFillWorker(ctx)
	defer s.StopGapAutoFillWorker()
	if result, err := p.ScanTGChannels(ctx, plugins.TGScanRequest{}); err != nil || result.Transferred != 0 || len(drive.episodes) != 1 {
		t.Fatalf("monitor resubmitted episode already covered by autofill: %+v err=%v", result, err)
	}
}

func TestTGGapMonitorDryRunToLiveAndSilentDisabledOrEmpty(t *testing.T) {
	ctx := context.Background()
	row := gapFixtureRecord("series", 1, "")
	s, _, _ := gapWorkerFixture(t, row)
	feed := &gapTGFeed{posts: []plugins.TGChannelMessage{tgGapPost(8, "剧名 S01E01", "https://115.com/s/share")}}
	drive := &gapTGDrive{}
	p := setupGapTG(t, s, feed, drive)
	s.AttachResourceRouter(&resources.MultiSourceRouter{Order: func(context.Context) string { return "aiying_only" },
		Aiying: func(context.Context, resources.Query) ([]map[string]any, error) {
			return nil, resources.MonthlyQuotaExhausted
		},
	}, nil)
	if _, err := p.DisablePlugin(ctx, "tg_channel_monitor"); err != nil {
		t.Fatal(err)
	}
	checkSilent := func() {
		t.Helper()
		run := s.executeGapAutoFill(ctx, defaultGapAutoFillConfig(), false)
		if _, noisy := run.ProviderIssues[resources.TG]; noisy || feed.calls != 0 {
			t.Fatalf("disabled TG was attempted: %+v", run)
		}
	}
	checkSilent()
	if _, err := p.EnablePlugin(ctx, "tg_channel_monitor"); err != nil {
		t.Fatal(err)
	}
	saveChannels := func(channels string) {
		t.Helper()
		if _, err := p.SavePluginConfig(ctx, "tg_channel_monitor", map[string]any{"channels": channels}, "test"); err != nil {
			t.Fatal(err)
		}
	}
	saveChannels("https://invalid.test/Fixture")
	checkSilent()
	saveChannels("https://t.me/Fixture")
	s.StartGapAutoFillWorker(ctx)
	defer s.StopGapAutoFillWorker()
	dry := true
	if res, err := p.ScanTGChannels(ctx, plugins.TGScanRequest{DryRun: &dry}); err != nil || res.MatchedCount != 1 || len(drive.episodes) != 0 {
		t.Fatalf("dry run: %+v %v", res, err)
	}
	if res, err := p.ScanTGChannels(ctx, plugins.TGScanRequest{}); err != nil || res.Transferred != 1 || !slices.Equal(drive.episodes, []int{1}) {
		t.Fatalf("live replay: %+v %v", res, err)
	}
	requireGapState(t, s, row, gapWaiting)
	saveChannels("")
	if source, err := p.TGGapSource(ctx); err != nil || source != nil {
		t.Fatalf("removed channel remained active: %v", err)
	}
}
