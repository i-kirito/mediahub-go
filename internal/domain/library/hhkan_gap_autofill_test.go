package library

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"mediahub-go/internal/domain/auth"
	"mediahub-go/internal/domain/community"
	"mediahub-go/internal/domain/plugins"
	"mediahub-go/internal/domain/resources"
	"mediahub-go/internal/gateway/cloud115"
	"mediahub-go/internal/platform/logx"
)

type hhkanGapDrive struct {
	plugins.Cloud115Client
	links, targets, folderQueries []string
	err                           error
	unconfirmed                   bool
}

func (*hhkanGapDrive) Configured() bool { return true }
func (d *hhkanGapDrive) ListFolders(_ context.Context, cid string) ([]plugins.Cloud115Folder, error) {
	d.folderQueries = append(d.folderQueries, cid)
	return []plugins.Cloud115Folder{{CID: "654", Name: "剧集"}}, nil
}
func (d *hhkanGapDrive) CreateOfflineTask(_ context.Context, link, cid string) (map[string]any, error) {
	d.links, d.targets = append(d.links, link), append(d.targets, cid)
	return map[string]any{"ok": !d.unconfirmed}, d.err
}

type hhkanGapTestEntry struct {
	id, name, link, detailName string
}

func hhkanMagnet(n int) string {
	return fmt.Sprintf("magnet:?xt=urn:btih:%040x", n)
}

func setupHHKanGap(t *testing.T, s *Service, emby *fakeEmby, rows []GapRecord,
	cards map[string][]plugins.HHKanSearchItem, releases map[string][]hhkanGapTestEntry, drive *hhkanGapDrive,
	config map[string]any, ingest func(string)) (*plugins.Service, *atomic.Int32) {
	t.Helper()
	ctx := context.Background()
	for _, row := range rows {
		if !slices.ContainsFunc(emby.items, func(it EmbyMediaItem) bool { return it.ID == row.SeriesID }) {
			emby.items = append(emby.items, EmbyMediaItem{ID: row.SeriesID, Name: row.SeriesName, Type: "Series", ProductionYear: 2020})
		}
	}
	hits := &atomic.Int32{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/search":
			title := r.URL.Query().Get("q")
			items, ok := cards[title]
			if !ok {
				items = []plugins.HHKanSearchItem{{VodID: title, Title: title, Type: "剧集", Year: "2020"}}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"items": items})
		case "/bt":
			entries := releases[r.URL.Query().Get("vodId")]
			items := make([]plugins.HHKanBTItem, 0, len(entries))
			for _, entry := range entries {
				items = append(items, plugins.HHKanBTItem{MagnetID: entry.id, Name: entry.name})
			}
			_ = json.NewEncoder(w).Encode(plugins.HHKanBTResult{HasBT: len(items) > 0, Count: len(items), Items: items})
		case "/magnet":
			hits.Add(1)
			for _, entries := range releases {
				for _, entry := range entries {
					if entry.id == r.URL.Query().Get("magnetId") {
						_ = json.NewEncoder(w).Encode(plugins.HHKanMagnetResult{Name: entry.detailName, Magnet: entry.link})
						return
					}
				}
			}
			http.NotFound(w, r)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	p := plugins.NewService(plugins.WithDryRun(false), plugins.WithDB(s.dbReader, s.dbWriter), plugins.WithCloud115Client(drive))
	t.Cleanup(p.CloseAiying)
	if _, err := p.EnablePlugin(ctx, "cloud115"); err != nil {
		t.Fatal(err)
	}
	if _, err := p.SavePluginConfig(ctx, "cloud115", map[string]any{
		"target_cid": "123", "offline_folders": "其他离线:456", "dry_run": false,
	}, "test"); err != nil {
		t.Fatal(err)
	}
	rc := hhkanGapRuntimeConfig(srv.URL, config)
	p.SetHHKanConfigProvider(func(context.Context) (plugins.HHKanRuntimeConfig, error) {
		return rc, nil
	})
	s.AttachHHKanGapSource(p.HHKanGapSource, p.TransferHHKanGap, ingest)
	return p, hits
}

func hhkanGapRuntimeConfig(baseURL string, config map[string]any) plugins.HHKanRuntimeConfig {
	rc := plugins.HHKanRuntimeConfig{
		Enabled:        true,
		BaseURL:        baseURL,
		DefaultLimit:   20,
		ProbeMax:       5,
		TimeoutSeconds: 30,
	}
	if config == nil {
		return rc
	}
	parseInt := func(v any) (int, bool) {
		switch x := v.(type) {
		case int:
			return x, true
		case int64:
			return int(x), true
		case float64:
			return int(x), true
		case string:
			n, err := strconv.Atoi(strings.TrimSpace(x))
			return n, err == nil
		}
		return 0, false
	}
	if v, ok := config["offline_target_cid"].(string); ok {
		rc.OfflineTargetCID = strings.TrimSpace(v)
	}
	if v, ok := config["offline_dry_run"].(bool); ok {
		rc.OfflineDryRun = v
	}
	if v, ok := config["allow_whole_season"].(bool); ok {
		rc.AllowWholeSeason = v
	}
	if n, ok := parseInt(config["probe_max"]); ok {
		rc.ProbeMax = n
	}
	if n, ok := parseInt(config["default_limit"]); ok {
		rc.DefaultLimit = n
	}
	if n, ok := parseInt(config["timeout_seconds"]); ok {
		rc.TimeoutSeconds = n
	}
	return rc
}

func attachHHKanPrimaryLimits(s *Service, notice *string) {
	s.AttachResourceRouter(&resources.MultiSourceRouter{
		Order: func(context.Context) string { return "aiying_then_hdhive" },
		Aiying: func(context.Context, resources.Query) ([]map[string]any, error) {
			return nil, resources.MonthlyQuotaExhausted
		},
		HDHive: func(context.Context, resources.Query) ([]map[string]any, error) {
			return nil, resources.InsufficientPoints
		},
	}, nil)
	s.AttachGapAutoFill(func(context.Context, map[string]any) (map[string]any, error) { return nil, nil },
		func(resources.Query, map[string]any) ([]int, bool) { return nil, false }, nil, nil,
		func(_ context.Context, msg string) error { *notice = msg; return nil })
	s.AttachTGGapSource(func(context.Context) (resources.Searcher, error) {
		return func(context.Context, resources.Query) ([]map[string]any, error) { return nil, resources.NoMatch }, nil
	}, func(context.Context, resources.TGRelease) (map[string]any, error) { panic("unexpected TG submission") })
}

func hhkanGapOrganizer(t *testing.T) (*community.Service, func() int) {
	t.Helper()
	service := community.NewService(community.WithPrincipalResolver(func(*http.Request) (*auth.Principal, bool) {
		return &auth.Principal{UserID: "fixture", Role: "admin"}, true
	}))
	service.StartFBZOrganizer(context.Background(), nil, nil)
	t.Cleanup(service.StopFBZOrganizer)
	router := chi.NewRouter()
	service.MountAdminRoutes(router)
	path := "/api/manage/requests/fbz-organizer/config"
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"enabled":true,"debounce_seconds":300}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("organizer config: %d %s", rec.Code, rec.Body)
	}
	return service, func() int {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		var status struct {
			Pending int    `json:"pending_events"`
			Due     string `json:"next_trigger_at"`
		}
		if err := json.NewDecoder(rec.Body).Decode(&status); err != nil || rec.Code != http.StatusOK ||
			(status.Pending > 0 && status.Due == "") {
			t.Fatalf("invalid debounce state: %+v status=%d err=%v", status, rec.Code, err)
		}
		return status.Pending
	}
}

func TestHHKanGapFallbackAndPrimaryLimit(t *testing.T) {
	ctx := context.Background()
	for _, found := range []bool{true, false} {
		t.Run(fmt.Sprint(found), func(t *testing.T) {
			row := gapFixtureRecord("series", 2, "")
			s, emby, _ := gapWorkerFixture(t, row)
			releases := map[string][]hhkanGapTestEntry{}
			if found {
				releases[row.SeriesName] = []hhkanGapTestEntry{{"correct", "剧名 (2020) S01E02.mkv", hhkanMagnet(1), "剧名.S01E02.mkv"}}
			}
			drive := &hhkanGapDrive{}
			var notice string
			var ingests []string
			organizer, pending := hhkanGapOrganizer(t)
			attachHHKanPrimaryLimits(s, &notice)
			setupHHKanGap(t, s, emby, []GapRecord{row}, nil, releases, drive, map[string]any{"offline_target_cid": "987"},
				func(source string) {
					ingests = append(ingests, source)
					organizer.NotifyCloud115TransferSuccess(source)
					requireGapState(t, s, row, gapWaiting)
				})
			run := s.executeGapAutoFill(ctx, defaultGapAutoFillConfig(), false)
			if run.Limit != "aiying:monthly_quota_exhausted" || run.ProviderIssues[resources.HDHive] != resources.InsufficientPoints ||
				run.NoResource != 0 || !strings.Contains(notice, "配额") || run.Error != "" {
				t.Fatalf("primary limits or notice lost: %+v %q", run, notice)
			}
			if !found {
				if run.HHKan != 0 || len(drive.links) != 0 || len(ingests) != 0 || pending() != 0 || run.ProviderIssues[resources.HHKan] != "" {
					t.Fatalf("no match changed fallback state: %+v", run)
				}
				requireGapState(t, s, row, "")
				return
			}
			if run.HHKan != 1 || run.Waiting != 1 || run.Manual != 0 || pending() != 1 || !slices.Equal(ingests, []string{"gap_autofill"}) ||
				!slices.Equal(drive.targets, []string{"987"}) || len(drive.folderQueries) != 0 || !strings.Contains(notice, "好好看离线 1 次") {
				t.Fatalf("unexpected receipt: %+v drive=%+v notice=%q", run, drive, notice)
			}
			if requireGapState(t, s, row, gapWaiting).provider != resources.HHKan {
				t.Fatal("wrong waiting provider")
			}
			marks, err := s.ListTransferMarks(ctx)
			if err != nil || len(marks) != 1 || marks[0].ResourceKey != resources.HHKanOfflineKey(hhkanMagnet(1)) ||
				marks[0].Status != "autofill_transferred" || !slices.Equal(marks[0].EpisodeNumbers, []int{2}) {
				t.Fatalf("marks=%+v err=%v", marks, err)
			}
		})
	}
}

func TestHHKanGapUnionUsesOnlyRemainingEpisodes(t *testing.T) {
	ctx := context.Background()
	rows := make([]GapRecord, 4)
	for i := range rows {
		rows[i] = gapFixtureRecord("series", i+1, "")
	}
	s, emby, _ := gapWorkerFixture(t, rows...)
	aiying := &gapWorkerAiying{candidate: resources.TransferCandidate{Season: 1, Kind: "115", Episodes: []int{1}, URL: "https://115.com/s/fixture"}}
	s.AttachResourceRouter(&resources.MultiSourceRouter{
		Order: func(context.Context) string { return "aiying_then_hdhive" },
		Aiying: func(context.Context, resources.Query) ([]map[string]any, error) {
			return []map[string]any{{"slug": "aiying:fixture"}}, nil
		},
		HDHive: func(context.Context, resources.Query) ([]map[string]any, error) {
			return []map[string]any{{"slug": "free"}}, nil
		},
	}, aiying)
	s.AttachGapAutoFill(func(context.Context, map[string]any) (map[string]any, error) {
		return map[string]any{"transferred": true}, nil
	},
		func(resources.Query, map[string]any) ([]int, bool) { return []int{2}, true }, nil, nil, nil)
	setupGapTG(t, s, &gapTGFeed{posts: []plugins.TGChannelMessage{tgGapPost(1, "剧名 S01E03", "https://115.com/s/third")}}, &gapTGDrive{})
	drive := &hhkanGapDrive{}
	setupHHKanGap(t, s, emby, rows, nil, map[string][]hhkanGapTestEntry{"剧名": {
		{"1", "剧名.S01E01.mkv", hhkanMagnet(1), ""},
		{"2", "剧名.S01E02.mkv", hhkanMagnet(2), ""},
		{"3", "剧名.S01E03.mkv", hhkanMagnet(3), ""},
		{"pack", "剧名.S01E03-E04", hhkanMagnet(34), ""},
		{"4", "剧名.S01E04.mkv", hhkanMagnet(4), ""},
	}}, drive, map[string]any{"allow_whole_season": true}, nil)
	run := s.executeGapAutoFill(ctx, defaultGapAutoFillConfig(), false)
	if run.Aiying != 1 || run.HDHive != 1 || run.TG != 1 || run.HHKan != 1 || run.Waiting != 4 ||
		!slices.Equal(drive.links, []string{hhkanMagnet(4)}) || !slices.Equal(drive.targets, []string{"654"}) ||
		!slices.Equal(drive.folderQueries, []string{"123"}) {
		t.Fatalf("unexpected union: %+v drive=%+v", run, drive)
	}
	for i, provider := range []string{resources.Aiying, resources.HDHive, resources.TG, resources.HHKan} {
		if requireGapState(t, s, rows[i], gapWaiting).provider != provider {
			t.Fatalf("episode %d was not assigned to %s", i+1, provider)
		}
	}
}

func TestHHKanGapSubmitLimitsAndReceiptProtection(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name                 string
		err                  error
		unconfirmed          bool
		sameHash             bool
		wantCalls, wantHHKan int
		wantIssue            resources.Code
	}{
		{name: "cap", wantCalls: 3, wantHHKan: 3},
		{name: "dedup", sameHash: true, wantCalls: 1, wantHHKan: 1},
		{name: "quota", err: fmt.Errorf("%w: %w", cloud115.ErrOfflineNotSubmitted, cloud115.ErrOfflineQuotaExhausted), wantCalls: 1, wantIssue: resources.QuotaExhausted},
		{name: "rate limited", err: fmt.Errorf("%w: %w", cloud115.ErrOfflineNotSubmitted, cloud115.ErrRiskControl), wantCalls: 1, wantIssue: resources.RateLimited},
		{name: "no receipt", sameHash: true, unconfirmed: true, wantCalls: 1, wantIssue: resources.HHKanSubmissionPending},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var rows []GapRecord
			releases := map[string][]hhkanGapTestEntry{}
			for i := 1; i <= 5; i++ {
				row := gapFixtureRecord(fmt.Sprintf("series%d", i), 1, "")
				row.SeriesName = fmt.Sprintf("节目%d", i)
				rows = append(rows, row)
				hash := i
				if tc.sameHash {
					hash = 1
				}
				releases[row.SeriesName] = []hhkanGapTestEntry{{row.SeriesID, row.SeriesName + " S01E01", hhkanMagnet(hash), ""}}
			}
			s, emby, now := gapWorkerFixture(t, rows...)
			var notice string
			attachHHKanPrimaryLimits(s, &notice)
			drive := &hhkanGapDrive{err: tc.err, unconfirmed: tc.unconfirmed}
			setupHHKanGap(t, s, emby, rows, nil, releases, drive, nil, nil)
			run := s.executeGapAutoFill(ctx, defaultGapAutoFillConfig(), false)
			if len(drive.links) != tc.wantCalls || run.HHKan != tc.wantHHKan || run.Manual != 0 ||
				run.ProviderIssues[resources.HHKan] != tc.wantIssue || run.Error != "" {
				t.Fatalf("unexpected result: %+v drive=%+v", run, drive)
			}
			marks, err := s.ListTransferMarks(ctx)
			if err != nil || len(marks) != tc.wantHHKan {
				t.Fatalf("marks=%+v err=%v", marks, err)
			}
			switch {
			case tc.err != nil:
				requireGapState(t, s, rows[0], "")
				var journal int
				if err := s.dbReader.QueryRowContext(ctx, "SELECT COUNT(*) FROM gap_hhkan_submissions").Scan(&journal); err != nil || journal != 0 {
					t.Fatalf("rejected request left %d reservations: %v", journal, err)
				}
			case tc.unconfirmed:
				requireGapState(t, s, rows[0], gapHHKanPending)
				if err := s.GapEpisodeAdded(ctx, rows[0].SeriesID, 1, 1); err != nil {
					t.Fatal(err)
				}
			}
			if tc.sameHash {
				*now = now.Add(7 * time.Hour)
				s.executeGapAutoFill(ctx, defaultGapAutoFillConfig(), false)
				if len(drive.links) != 1 {
					t.Fatalf("duplicate across inspections: %v", drive.links)
				}
			}
		})
	}
}

func TestHHKanGapDryRunAndDisabled(t *testing.T) {
	ctx := context.Background()
	for _, mode := range []string{"request", "115", "hhkan", "disabled"} {
		t.Run(mode, func(t *testing.T) {
			row := gapFixtureRecord("series", 1, "")
			s, emby, _ := gapWorkerFixture(t, row)
			var logs bytes.Buffer
			s.logger = logx.New(logx.Options{Writer: &logs})
			var notice string
			attachHHKanPrimaryLimits(s, &notice)
			drive := &hhkanGapDrive{}
			p, hits := setupHHKanGap(t, s, emby, []GapRecord{row}, nil, map[string][]hhkanGapTestEntry{
				"剧名": {{"1", "剧名.S01E01", hhkanMagnet(1), ""}},
			}, drive, map[string]any{"offline_dry_run": mode == "hhkan"}, nil)
			if mode == "115" {
				if _, err := p.SavePluginConfig(ctx, "cloud115", map[string]any{"dry_run": true}, "test"); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "disabled" {
				p.SetHHKanConfigProvider(func(context.Context) (plugins.HHKanRuntimeConfig, error) {
					return plugins.HHKanRuntimeConfig{Enabled: false}, nil
				})
			}
			run := s.executeGapAutoFill(ctx, defaultGapAutoFillConfig(), mode == "request")
			if hits.Load() != 0 || len(drive.links) != 0 || len(drive.folderQueries) != 0 || run.HHKan != 0 ||
				run.ProviderIssues[resources.HHKan] != "" || run.Error != "" {
				t.Fatalf("unexpected work for %s: %+v drive=%+v", mode, run, drive)
			}
			requireGapState(t, s, row, "")
			if strings.Contains(logs.String(), "hhkan gap autofill summary") {
				t.Fatal("emitted HHKan summary without a search")
			}
		})
	}
}

func TestHHKanGapRejectsAmbiguousAndUntrustedCandidates(t *testing.T) {
	ctx := context.Background()
	for _, duplicate := range []bool{false, true} {
		t.Run(fmt.Sprint(duplicate), func(t *testing.T) {
			row := gapFixtureRecord("series", 2, "")
			s, emby, _ := gapWorkerFixture(t, row)
			var notice string
			attachHHKanPrimaryLimits(s, &notice)
			if duplicate {
				// A second series without missing episodes must still block this fallback.
				emby.items = append(emby.items, EmbyMediaItem{ID: "second", Type: "Series", Name: "剧名 (2021)", ProductionYear: 2021})
			}
			drive := &hhkanGapDrive{}
			_, hits := setupHHKanGap(t, s, emby, []GapRecord{row}, map[string][]plugins.HHKanSearchItem{
				"剧名": {
					{VodID: "movie", Title: "剧名", Type: "电影", Year: "2020"},
					{VodID: "wrong-year", Title: "剧名", Type: "剧集", Year: "2021"},
					{VodID: "wrong-title", Title: "剧名外传", Type: "剧集", Year: "2020"},
					{VodID: "correct", Title: "剧名", Type: "剧集", Year: "2020"},
				},
			}, map[string][]hhkanGapTestEntry{
				"movie":       {{"1", "剧名.S01E02", hhkanMagnet(1), ""}},
				"wrong-year":  {{"2", "剧名.S01E02", hhkanMagnet(2), ""}},
				"wrong-title": {{"3", "剧名.S01E02", hhkanMagnet(3), ""}},
				"correct": {
					{"4", "剧名.S02E02", hhkanMagnet(4), ""},
					{"5", "剧名.S01E03", hhkanMagnet(5), ""},
					{"6", "剧名.S01E02.预告片", hhkanMagnet(6), ""},
					{"7", "剧名.2021.S01E02", hhkanMagnet(7), ""},
					{"8", "外传.S01E02", hhkanMagnet(8), ""},
					{"9", "剧名.S01E02", "https://example.test/item", ""},
					{"10", "剧名.S01E02", hhkanMagnet(10), "剧名.S01E03"},
					{"11", "剧名.S01E02", hhkanMagnet(11), ""},
				},
			}, drive, map[string]any{"probe_max": 2}, nil)
			run := s.executeGapAutoFill(ctx, defaultGapAutoFillConfig(), false)
			wantHits := int32(2)
			if duplicate {
				wantHits = 0
			}
			if hits.Load() != wantHits || len(drive.links) != 0 || run.HHKan != 0 || run.Error != "" || run.NoResource != 0 {
				t.Fatalf("unexpected probes or transfers: %d %+v drive=%+v", hits.Load(), run, drive)
			}
		})
	}
}

func TestHHKanGapOnlyOneExplicitPackAndPrefersSingles(t *testing.T) {
	ctx := context.Background()
	rows := make([]GapRecord, 5)
	for i := range rows {
		rows[i] = gapFixtureRecord("series", i+1, "")
	}
	s, emby, _ := gapWorkerFixture(t, rows...)
	var notice string
	attachHHKanPrimaryLimits(s, &notice)
	drive := &hhkanGapDrive{}
	setupHHKanGap(t, s, emby, rows, nil, map[string][]hhkanGapTestEntry{"剧名": {
		{"whole", "剧名 S01 全集", hhkanMagnet(100), ""},
		{"overlaps", "剧名 S01E01-E02", hhkanMagnet(12), ""},
		{"pack1", "剧名 S01E02-E03", hhkanMagnet(23), ""},
		{"pack2", "剧名 S01E04-E05", hhkanMagnet(45), ""},
		{"single", "剧名 S01E01", hhkanMagnet(1), ""},
	}}, drive, map[string]any{"allow_whole_season": true}, nil)
	run := s.executeGapAutoFill(ctx, defaultGapAutoFillConfig(), false)
	if run.HHKan != 2 || run.Waiting != 3 || !slices.Equal(drive.links, []string{hhkanMagnet(1), hhkanMagnet(23)}) {
		t.Fatalf("unexpected pack selection: %+v drive=%+v", run, drive)
	}
	s.executeGapAutoFill(ctx, defaultGapAutoFillConfig(), false)
	if len(drive.links) != 2 {
		t.Fatalf("second pack submitted on the next inspection: %v", drive.links)
	}
	requireGapState(t, s, rows[3], "")
	requireGapState(t, s, rows[4], "")
}

func TestHHKanSearchBudgetExcludesOfflineSubmission(t *testing.T) {
	first := gapFixtureRecord("series", 1, "")
	second := gapFixtureRecord("series", 2, "")
	nextSeason := first
	nextSeason.SeasonNumber = 2

	s, emby, _ := gapWorkerFixture(t, first, second, nextSeason)
	emby.items = []EmbyMediaItem{{ID: "series", Type: "Series", Name: first.SeriesName}}
	var notice string
	attachHHKanPrimaryLimits(s, &notice)
	var searches, transfers int
	s.AttachHHKanGapSource(func(context.Context) (resources.HHKanGapSearch, error) {
		return func(context.Context, resources.HHKanGapQuery) (resources.HHKanGapCatalog, error) {
			searches++
			var releases []resources.HHKanGapRelease
			for i, row := range []GapRecord{first, second, nextSeason} {
				releases = append(releases, resources.HHKanGapRelease{
					Season: row.SeasonNumber, Episodes: []int{row.EpisodeNumber},
					Resolve: func(ctx context.Context) (string, string, error) { return "", hhkanMagnet(i + 1), ctx.Err() },
				})
			}
			return resources.HHKanGapCatalog{Releases: releases, ProbeMax: 3}, nil
		}, nil
	}, func(ctx context.Context, _ string) (map[string]any, error) {
		transfers++
		if transfers == 1 {
			// One slow 115 submission exceeds the entire per-series HHKan search budget.
			time.Sleep(hhkanGapSearchTimeout + 100*time.Millisecond)
		}
		return map[string]any{"submitted": true}, ctx.Err()
	}, nil)

	run := s.executeGapAutoFill(context.Background(), defaultGapAutoFillConfig(), false)
	if run.HHKan != 3 || run.Waiting != 3 || searches != 2 || transfers != 3 || run.ProviderIssues[resources.HHKan] != "" {
		t.Fatalf("slow 115 submission consumed HHKan search time: run=%+v searches=%d transfers=%d", run, searches, transfers)
	}
}

func TestHHKanNoSendDoesNotConsumeSubmissionCap(t *testing.T) {
	ctx := context.Background()
	rows := make([]GapRecord, 5)
	for i := range rows {
		rows[i] = gapFixtureRecord(fmt.Sprintf("series%d", i+1), 1, "")
		rows[i].SeriesName = fmt.Sprintf("节目%d", i+1)
	}
	s, emby, _ := gapWorkerFixture(t, rows...)
	releases := map[string][]resources.HHKanGapRelease{}
	for i, row := range rows {
		emby.items = append(emby.items, EmbyMediaItem{ID: row.SeriesID, Type: "Series", Name: row.SeriesName})
		releases[row.SeriesName] = []resources.HHKanGapRelease{{
			Season: 1, Episodes: []int{1},
			Resolve: func(context.Context) (string, string, error) { return "", hhkanMagnet(i + 1), nil },
		}}
	}
	releases[rows[0].SeriesName] = append(releases[rows[0].SeriesName], resources.HHKanGapRelease{
		Season: 1, Episodes: []int{1},
		Resolve: func(context.Context) (string, string, error) { return "", hhkanMagnet(6), nil },
	})
	s.AttachResourceRouter(&resources.MultiSourceRouter{
		Order: func(context.Context) string { return "aiying_only" },
		Aiying: func(context.Context, resources.Query) ([]map[string]any, error) {
			return nil, resources.NoMatch
		},
	}, nil)
	var attempts []string
	s.AttachHHKanGapSource(func(context.Context) (resources.HHKanGapSearch, error) {
		return func(_ context.Context, q resources.HHKanGapQuery) (resources.HHKanGapCatalog, error) {
			return resources.HHKanGapCatalog{Releases: releases[q.Title], ProbeMax: 2}, nil
		}, nil
	}, func(_ context.Context, link string) (map[string]any, error) {
		attempts = append(attempts, link)
		if link == hhkanMagnet(1) || link == hhkanMagnet(6) {
			return nil, fmt.Errorf("%w: %w", resources.ErrTransferNotStarted, resources.Timeout)
		}
		return map[string]any{"submitted": true}, nil
	}, nil)
	run := s.executeGapAutoFill(ctx, defaultGapAutoFillConfig(), false)
	if run.HHKan != 3 || run.Waiting != 3 || run.NoResource != 0 || run.ProviderIssues[resources.HHKan] != resources.Timeout ||
		!slices.Equal(attempts, []string{hhkanMagnet(1), hhkanMagnet(2), hhkanMagnet(3), hhkanMagnet(4)}) {
		t.Fatalf("unsent task affected cooldown, retries, or cap: run=%+v calls=%v", run, attempts)
	}
	requireGapState(t, s, rows[0], "")
	for _, row := range rows[1:4] {
		requireGapState(t, s, row, gapWaiting)
	}
	requireGapState(t, s, rows[4], "")
}

func TestHHKanProductionGapNamesReachOfflineSubmission(t *testing.T) {
	const (
		herding   = "[连载分集] · 牧神记.年番1[第76集][国语配音/中文字幕].Tales.of.Herding.Gods.S01.2024.1080p.WEB-DL.H264.AAC-BlackTV"
		herdingDN = "【高清剧集网发布 www.BPHDTV.com】牧神记.年番1[第76集][国语配音+中文字幕].Tales.of.Herding.Gods.S01.2024.1080p.WEB-DL.H264.AAC-BlackTV"
		ruler     = "[连载分集] · 大主宰[第08集][国语配音/中文字幕].The.Great.Ruler.2023.S01.1080p.WEB-DL.H264.AAC-Huawei"
		mayans    = "[第05集] · Mayans.M.C.S05E05.1080p.WEB.h264-ETHEL"
		mayansDN  = "Mayans.M.C.S05E05.1080p.WEB.h264-ETHEL.mkv"
	)
	first, second, third := gapFixtureRecord("series1", 76, ""), gapFixtureRecord("series2", 8, ""), gapFixtureRecord("series3", 5, "")
	first.SeriesName, second.SeriesName, third.SeriesName = "牧神记", "大主宰", "玛雅帮"
	third.SeasonNumber = 5
	s, emby, _ := gapWorkerFixture(t, first, second, third)
	var logs bytes.Buffer
	s.logger = logx.New(logx.Options{Writer: &logs})
	emby.items = []EmbyMediaItem{
		{ID: first.SeriesID, Name: first.SeriesName, Type: "Series", ProductionYear: 2024},
		{ID: second.SeriesID, Name: second.SeriesName, Type: "Series", ProductionYear: 2023},
		{ID: third.SeriesID, Name: third.SeriesName, Type: "Series", ProductionYear: 2018, OriginalTitle: "Mayans M C"},
	}
	var notice string
	attachHHKanPrimaryLimits(s, &notice)
	links := []string{
		hhkanMagnet(1) + "&dn=" + url.QueryEscape(herdingDN),
		hhkanMagnet(2) + "&dn=" + url.QueryEscape(ruler),
		hhkanMagnet(3) + "&dn=" + url.QueryEscape(mayansDN),
	}
	cards := map[string][]plugins.HHKanSearchItem{
		"牧神记": {
			{VodID: "322778", Title: "战犬帮", Type: "", Year: "2025", Texts: []string{"动作", "动作片", "战犬帮", "2025", "美国", "正片"}},
			{VodID: "294735", Title: "挽救计划", Type: "", Year: "2026", Texts: []string{"剧情", "惊悚", "科幻", "挽救计划", "2026", "美国", "正片"}},
			{VodID: "movie", Title: "牧神记", Type: "电影", Year: "2024", Texts: []string{"剧集"}},
			{VodID: "hd", Title: "牧神记", Type: "", Year: "2024", Episodes: "更新至高清"},
			{VodID: "old", Title: "牧神记", Type: "动漫", Year: "2003"},
			{VodID: "spinoff", Title: "牧神记之延康变法", Type: "动漫", Year: "2025"},
			{VodID: "253847", Title: "牧神记", Type: "", Year: "2024", Episodes: "更新至114集",
				Texts: []string{"动画", "奇幻", "冒险", "牧神记", "2024", "中国大陆", "更新至114集"}},
		},
		"大主宰": {{VodID: "ruler", Title: "大主宰", Type: "动漫", Year: "2023"}},
		"玛雅帮": {
			{VodID: "general", Title: "玛雅帮", Type: "剧集", Year: "2018"},
			{VodID: "55631", Title: "玛雅帮第三季", Type: "剧集", Year: "2021"},
			{VodID: "56012", Title: "玛雅帮第一季", Type: "剧集", Year: "2018"},
			{VodID: "56861", Title: "玛雅帮第二季", Type: "剧集", Year: "2019"},
			{VodID: "171422", Title: "玛雅帮第五季", Type: "", Year: "2023", Episodes: "第1集",
				Texts: []string{"剧情", "惊悚", "犯罪", "玛雅帮第五季", "2023", "美国", "第1集"}},
			{VodID: "56360", Title: "玛雅帮第四季", Type: "剧集", Year: "2022"},
		},
	}
	drive := &hhkanGapDrive{}
	_, hits := setupHHKanGap(t, s, emby, []GapRecord{first, second, third}, cards, map[string][]hhkanGapTestEntry{
		"movie":  {{"unsafe-film", herding, hhkanMagnet(10), herding}},
		"hd":     {{"unsafe-hd-film", herding, hhkanMagnet(11), herding}},
		"253847": {{"herding", herding, links[0], herding}},
		"ruler":  {{"ruler", ruler, links[1], ruler}},
		"171422": {{"mayans", mayans, links[2], mayans}},
	}, drive, map[string]any{"probe_max": "1"}, nil)

	run := s.executeGapAutoFill(context.Background(), defaultGapAutoFillConfig(), false)
	if !slices.Equal(drive.links, links) || hits.Load() != 3 || run.HHKan != 3 || run.Waiting != 3 ||
		run.ProviderIssues[resources.HHKan] != "" || run.Error != "" {
		t.Fatalf("production names failed: run=%+v resolved=%d submitted=%d", run, hits.Load(), len(drive.links))
	}
	for _, row := range []GapRecord{first, second, third} {
		if requireGapState(t, s, row, gapWaiting).provider != resources.HHKan {
			t.Fatalf("%s not assigned to HHKan", row.SeriesName)
		}
	}
	requireHHKanSummary(t, &logs, map[string]string{
		"series_searched": "3", "cards_matched": "4", "releases_matched": "3", "submitted": "3",
		"skipped_type": "4", "skipped_title": "1", "skipped_season": "4", "skipped_year": "1",
		"ready_candidates": "3", "skipped_pack": "0", "skipped_detail": "0", "skipped_link_name": "0",
		"skipped_dedup": "0", "skipped_probe_cap": "0",
	})
}

func requireHHKanSummary(t *testing.T, logs *bytes.Buffer, want map[string]string) {
	t.Helper()
	var summary map[string]json.RawMessage
	for _, line := range bytes.Split(bytes.TrimSpace(logs.Bytes()), []byte("\n")) {
		var record map[string]json.RawMessage
		if err := json.Unmarshal(line, &record); err != nil {
			t.Fatal(err)
		}
		if string(record["msg"]) == `"hhkan gap autofill summary"` {
			if summary != nil {
				t.Fatal("emitted more than one HHKan summary")
			}
			summary = record
		}
	}

	if len(summary) != len(want)+3 { // time, level and msg are the standard logger fields.
		t.Fatalf("unexpected HHKan summary fields: %s", logs.String())
	}
	for key, value := range want {
		if string(summary[key]) != value {
			t.Errorf("summary %s=%s, want %s", key, summary[key], value)
		}
	}
}

func TestHHKanProductionRangeRemainsPackGated(t *testing.T) {
	const name = "[连载分集] · 斗罗大陆2：绝世唐门[第01-02集][国语配音/中文字幕].Dou.Luo.Da.Lu.II.Jue.Shi.Tang.Men.2023.S02.1080p.WEB-DL.H264.AAC-Huawei"
	for _, allow := range []bool{false, true} {
		t.Run(fmt.Sprint(allow), func(t *testing.T) {
			first, second := gapFixtureRecord("series", 1, ""), gapFixtureRecord("series", 2, "")
			first.SeriesName, second.SeriesName = "斗罗大陆2：绝世唐门", "斗罗大陆2：绝世唐门"
			first.SeasonNumber, second.SeasonNumber = 2, 2
			s, emby, _ := gapWorkerFixture(t, first, second)
			emby.items = []EmbyMediaItem{{ID: first.SeriesID, Name: first.SeriesName, Type: "Series", ProductionYear: 2023}}
			var notice string
			attachHHKanPrimaryLimits(s, &notice)
			cards := map[string][]plugins.HHKanSearchItem{
				first.SeriesName: {{VodID: "series", Title: first.SeriesName, Type: "动漫", Year: "2023"}},
			}
			drive := &hhkanGapDrive{}
			_, hits := setupHHKanGap(t, s, emby, []GapRecord{first, second}, cards, map[string][]hhkanGapTestEntry{
				"series": {{"pack", name, hhkanMagnet(1) + "&dn=" + url.QueryEscape(name), name}},
			}, drive, map[string]any{"allow_whole_season": allow}, nil)
			run := s.executeGapAutoFill(context.Background(), defaultGapAutoFillConfig(), false)
			if !allow && (hits.Load() != 0 || len(drive.links) != 0 || run.HHKan != 0) {
				t.Fatalf("episode range bypassed pack gate: %+v", run)
			}
			if allow && (hits.Load() != 1 || len(drive.links) != 1 || run.HHKan != 1 || run.Waiting != 2) {
				t.Fatalf("eligible pack did not submit: %+v", run)
			}
		})
	}
}

func TestHHKanProbeCapCooldownAfterPartialSubmission(t *testing.T) {
	for _, tc := range []struct {
		name                                      string
		nextSeason, firstSucceeds, secondEligible bool
		wantCooldown                              bool
	}{
		{name: "unsearched next season", nextSeason: true, firstSucceeds: true, secondEligible: true},
		{name: "unprobed same-season candidate", firstSucceeds: true, secondEligible: true},
		{name: "no successful submission", secondEligible: true, wantCooldown: true},
		{name: "no eligible candidate left", firstSucceeds: true, wantCooldown: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			first, second := gapFixtureRecord("series", 1, ""), gapFixtureRecord("series", 2, "")
			if tc.nextSeason {
				second.SeasonNumber, second.EpisodeNumber = 2, 1
			}
			s, emby, _ := gapWorkerFixture(t, first, second)
			emby.items = []EmbyMediaItem{{ID: first.SeriesID, Type: "Series", Name: first.SeriesName}}
			s.AttachResourceRouter(&resources.MultiSourceRouter{
				Order: func(context.Context) string { return "aiying_only" },
				Aiying: func(context.Context, resources.Query) ([]map[string]any, error) {
					return nil, resources.NoMatch
				},
			}, nil)
			var searchedSeasons []int
			var probes, submits int
			s.AttachHHKanGapSource(func(context.Context) (resources.HHKanGapSearch, error) {
				return func(_ context.Context, q resources.HHKanGapQuery) (resources.HHKanGapCatalog, error) {
					searchedSeasons = append(searchedSeasons, q.Season)
					secondEpisode := second.EpisodeNumber
					if !tc.secondEligible {
						secondEpisode = first.EpisodeNumber
					}
					return resources.HHKanGapCatalog{
						ProbeMax: 1,
						Releases: []resources.HHKanGapRelease{
							{Season: first.SeasonNumber, Episodes: []int{first.EpisodeNumber},
								Resolve: func(context.Context) (string, string, error) {
									probes++
									if !tc.firstSucceeds {
										return "", "https://example.test/unmatched", nil
									}
									return "", hhkanMagnet(1), nil
								}},
							{Season: second.SeasonNumber, Episodes: []int{secondEpisode},
								Resolve: func(context.Context) (string, string, error) {
									probes++
									return "", hhkanMagnet(2), nil
								}},
						},
					}, nil
				}, nil
			}, func(context.Context, string) (map[string]any, error) {
				submits++
				return map[string]any{"submitted": true}, nil
			}, nil)

			run := s.executeGapAutoFill(context.Background(), defaultGapAutoFillConfig(), false)
			wantSubmits, wantNoResource, wantSecondState := 0, 0, ""
			if tc.firstSucceeds {
				wantSubmits = 1
				requireGapState(t, s, first, gapWaiting)
			} else {
				wantNoResource++
				requireGapState(t, s, first, gapNoResource)
			}
			if tc.wantCooldown {
				wantNoResource++
				wantSecondState = gapNoResource
			}
			requireGapState(t, s, second, wantSecondState)
			if !slices.Equal(searchedSeasons, []int{1}) || probes != 1 || submits != wantSubmits ||
				run.HHKan != wantSubmits || run.NoResource != wantNoResource ||
				run.ProviderIssues[resources.HHKan] != "" || run.Error != "" {
				t.Fatalf("unexpected probe cap result: run=%+v seasons=%v probes=%d submits=%d",
					run, searchedSeasons, probes, submits)
			}
		})
	}
}

func TestHHKanSummaryCountsPostParseFilters(t *testing.T) {
	ctx := context.Background()
	first, second := gapFixtureRecord("series", 1, ""), gapFixtureRecord("series", 2, "")
	s, emby, _ := gapWorkerFixture(t, first, second)
	var logs bytes.Buffer
	s.logger = logx.New(logx.Options{Writer: &logs})
	var notice string
	attachHHKanPrimaryLimits(s, &notice)

	midKey := "hhkan:mid:legacy-mark"
	hashKey := resources.HHKanOfflineKey(hhkanMagnet(2))
	for _, key := range []string{midKey, hashKey} {
		if _, err := s.CreateTransferMark(ctx, CreateTransferMarkRequest{ResourceKey: key, Status: "autofill_transferred"}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.dbWriter.ExecContext(ctx, `INSERT INTO gap_hhkan_submissions (resource_key, series_id, season_number, is_pack)
		VALUES (?, ?, 1, 0)`, resources.HHKanOfflineKey(hhkanMagnet(3)), first.SeriesID); err != nil {
		t.Fatal(err)
	}

	drive := &hhkanGapDrive{}
	_, hits := setupHHKanGap(t, s, emby, []GapRecord{first, second}, nil, map[string][]hhkanGapTestEntry{
		"剧名": {
			{"legacy-mark", "剧名.S01E01", hhkanMagnet(1), ""},
			{"hash-mark", "剧名.S01E01", hhkanMagnet(2), ""},
			{"journal-mark", "剧名.S01E01", hhkanMagnet(3), ""},
			{"bad-detail", "剧名.S01E01", hhkanMagnet(4), "另一剧.S01E01"},
			{"bad-dn", "剧名.S01E01", hhkanMagnet(5) + "&dn=" + url.QueryEscape("剧名.S01E02"), "剧名.S01E01"},
			{"capped", "剧名.S01E01", hhkanMagnet(6), ""},
			{"pack", "剧名.S01E01-E02", hhkanMagnet(7), ""},
			{"not-missing", "剧名.S01E03", hhkanMagnet(8), ""},
		},
	}, drive, map[string]any{"probe_max": "4"}, nil)

	run := s.executeGapAutoFill(ctx, defaultGapAutoFillConfig(), false)
	if hits.Load() != 4 || len(drive.links) != 0 || run.HHKan != 0 || run.Error != "" {
		t.Fatalf("unexpected probe count or submission: probes=%d run=%+v", hits.Load(), run)
	}
	requireHHKanSummary(t, &logs, map[string]string{
		"series_searched": "1", "cards_matched": "1", "releases_matched": "8", "submitted": "0",
		"skipped_type": "0", "skipped_title": "0", "skipped_season": "0", "skipped_year": "0",
		"ready_candidates": "7", "skipped_pack": "1", "skipped_detail": "1", "skipped_link_name": "1",
		"skipped_dedup": "3", "skipped_probe_cap": "1",
	})
}
