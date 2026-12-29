package library

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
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
func (d *gapTGDrive) TransferVerifiedTGShare(ctx context.Context, release resources.TGRelease, target plugins.TGTransferTarget) (string, error) {
	d.episodes = append(d.episodes, release.Episode)
	if d.err != nil {
		return "", d.err
	}
	cid := target(ctx)
	if cid != "654" {
		return "", errors.New("unexpected target")
	}
	return cid, nil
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
		tgGapPost(1, "剧名 S01E01[第01集]", "https://115.com/s/first"), tgGapPost(2, "其他剧 S01E02", "https://115.com/s/second"),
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

func TestTGGapNoMatchPreservesPrimaryLimitAndNotice(t *testing.T) {
	ctx := context.Background()
	row := gapFixtureRecord("series", 1, "2020-01-01")
	s, _, _ := gapWorkerFixture(t, row)
	feed := &gapTGFeed{}
	setupGapTG(t, s, feed, &gapTGDrive{})
	s.AttachResourceRouter(&resources.MultiSourceRouter{
		Order: func(context.Context) string { return "aiying_then_hdhive" },
		Aiying: func(context.Context, resources.Query) ([]map[string]any, error) {
			return nil, resources.MonthlyQuotaExhausted
		},
		HDHive: func(context.Context, resources.Query) ([]map[string]any, error) {
			return nil, resources.InsufficientPoints
		},
	}, nil)
	var notice string
	s.AttachGapAutoFill(func(context.Context, map[string]any) (map[string]any, error) {
		t.Fatal("there were no candidates to transfer")
		return nil, nil
	}, func(resources.Query, map[string]any) ([]int, bool) { return nil, false }, nil, nil,
		func(_ context.Context, msg string) error { notice = msg; return nil })
	run := s.executeGapAutoFill(ctx, defaultGapAutoFillConfig(), false)
	if run.Limit != "aiying:monthly_quota_exhausted" || run.ProviderIssues[resources.HDHive] != resources.InsufficientPoints ||
		!strings.Contains(notice, "配额") || run.NoResource != 0 || feed.calls != 1 || run.halt {
		t.Fatalf("limited primary sources were concealed: run=%+v notice=%q", run, notice)
	}
	requireGapState(t, s, row, "")
}

func TestTGMonitorCoexistsWithActiveGapAutofill(t *testing.T) {
	ctx := context.Background()
	first, second := gapFixtureRecord("series", 1, ""), gapFixtureRecord("series", 2, "")
	s, _, _ := gapWorkerFixture(t, first, second)
	drive := &gapTGDrive{}
	feed := &gapTGFeed{posts: []plugins.TGChannelMessage{tgGapPost(1, "剧名 S01E01", "https://115.com/s/one")}}
	p := setupGapTG(t, s, feed, drive)
	s.StartGapAutoFillWorker(ctx)
	defer s.StopGapAutoFillWorker()
	_, finish, err := s.beginGapAutoFillRun()
	if err != nil {
		t.Fatal(err)
	}
	t.Run("while_worker_owns_slot", func(t *testing.T) {
		defer finish()
		dry := true
		result, err := p.ScanTGChannels(ctx, plugins.TGScanRequest{DryRun: &dry})
		if err != nil || len(result.Matches) != 1 || result.Matches[0].MatchKind != "gap" {
			t.Fatalf("read-only scan could not match: %+v %v", result, err)
		}
		feed.posts = append(feed.posts, tgGapPost(2, "剧名 S01E02", "https://115.com/s/two"))
		result, err = p.ScanTGChannels(ctx, plugins.TGScanRequest{})
		if err != nil || len(result.Matches) != 2 || result.Matches[1].Status != "transfer_deferred" || len(drive.episodes) != 0 {
			t.Fatalf("live scan did not defer and continue: %+v %v", result, err)
		}
		channels, err := p.ListTGChannels(ctx)
		if err != nil || len(channels) != 1 || channels[0].LastMessageID != 2 {
			t.Fatalf("cursor not saved: %+v %v", channels, err)
		}
		w := httptest.NewRecorder()
		p.Routes().ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/plugins/tg_channel_monitor/records/Fixture%3A1/retry", nil))
		if w.Code != http.StatusConflict {
			t.Fatalf("busy retry: %d %s", w.Code, w.Body.String())
		}
	})
	result, err := p.ScanTGChannels(ctx, plugins.TGScanRequest{})
	slices.Sort(drive.episodes)
	if err != nil || result.Transferred != 2 || result.ScannedMsgs != 0 || !slices.Equal(drive.episodes, []int{1, 2}) {
		t.Fatalf("queued posts did not recover: %+v err=%v transferred=%v", result, err, drive.episodes)
	}
}

func TestTGMonitorMarksInvalidShareAsFailed(t *testing.T) {
	ctx := context.Background()
	row := gapFixtureRecord("series", 1, "")
	s, _, _ := gapWorkerFixture(t, row)
	drive := &gapTGDrive{err: errors.Join(resources.ErrTransferNotStarted, resources.TGShareInvalid)}
	p := setupGapTG(t, s, &gapTGFeed{posts: []plugins.TGChannelMessage{
		tgGapPost(1, "剧名 S01E01", "https://115.com/s/invalid"),
	}}, drive)
	s.StartGapAutoFillWorker(ctx)
	defer s.StopGapAutoFillWorker()
	result, err := p.ScanTGChannels(ctx, plugins.TGScanRequest{})
	if err != nil || len(result.Matches) != 1 || result.Matches[0].Status != "transfer_failed" {
		t.Fatalf("share failure was not terminal: %+v %v", result, err)
	}
	result, err = p.ScanTGChannels(ctx, plugins.TGScanRequest{})
	if err != nil || len(result.Matches) != 0 || len(drive.episodes) != 1 {
		t.Fatalf("invalid share was replayed: %+v %v", result, err)
	}
	requireGapState(t, s, row, "")
	marks, err := s.ListTransferMarks(ctx)
	if err != nil || len(marks) != 0 {
		t.Fatalf("definitive preflight left a write reservation: %+v %v", marks, err)
	}
}

func TestTGGapResolvesMissingTMDBIDBeforeCheckingActiveSubscriptions(t *testing.T) {
	ctx := context.Background()
	row := gapFixtureRecord("series-no-tmdb", 1, "")
	row.TMDBID = ""
	s, emby, _ := gapWorkerFixture(t, row)
	emby.items = append(emby.items, EmbyMediaItem{
		ID:             "series-no-tmdb",
		Name:           row.SeriesName,
		Type:           "Series",
		ProductionYear: 2025,
		ProviderIDs:    map[string]string{"Tmdb": "88888"},
	})
	if _, err := s.dbWriter.ExecContext(ctx, `
		CREATE TABLE IF NOT EXISTS content_subscriptions (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			title TEXT NOT NULL,
			media_type TEXT NOT NULL,
			tmdb_id INTEGER NOT NULL DEFAULT 0,
			season INTEGER NOT NULL DEFAULT 0,
			source_tag TEXT NOT NULL DEFAULT 'manual',
			enabled INTEGER NOT NULL DEFAULT 1,
			status TEXT NOT NULL DEFAULT 'active',
			created_at TEXT NOT NULL DEFAULT '',
			updated_at TEXT NOT NULL DEFAULT ''
		);
		INSERT INTO content_subscriptions (title, media_type, tmdb_id, season, source_tag, enabled, status, created_at, updated_at)
		VALUES ('剧名', 'tv', 88888, 1, 'manual', 1, 'active', '2026-12-29T00:00:00Z', '2026-12-29T00:00:00Z');
	`); err != nil {
		t.Fatalf("seed content_subscriptions: %v", err)
	}

	var pipelineTransfers int
	s.AttachGapResourcePipeline(GapResourcePipeline{
		Sources: func(context.Context) ([]string, error) { return []string{resources.TGMonitor}, nil },
		Transfer: func(context.Context, resources.Query, string, map[string]any, []int) (map[string]any, error) {
			pipelineTransfers++
			return map[string]any{"transferred": true}, nil
		},
	})

	drive := &gapTGDrive{}
	p := setupGapTG(t, s, &gapTGFeed{posts: []plugins.TGChannelMessage{
		tgGapPost(1, "剧名 S01E01", "https://115.com/s/subowned1"),
	}}, drive)
	s.StartGapAutoFillWorker(ctx)
	defer s.StopGapAutoFillWorker()

	result, err := p.ScanTGChannels(ctx, plugins.TGScanRequest{})
	if err != nil {
		t.Fatalf("ScanTGChannels: %v", err)
	}
	if result.Transferred != 0 || len(drive.episodes) != 0 || pipelineTransfers != 0 {
		t.Fatalf("TG gap autofill must resolve missing TMDB ID from Emby and skip active subscription season, got transferred=%d episodes=%v pipelineTransfers=%d",
			result.Transferred, drive.episodes, pipelineTransfers)
	}
}
