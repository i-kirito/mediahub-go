package ptsub

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
)

// ---------------- Test Doubles ----------------

type fakeRecognizer struct {
	byQuery map[string]*RecognizedMedia
}

func (f *fakeRecognizer) RecognizeMedia(_ context.Context, title, mediaType string, _ int) (*RecognizedMedia, error) {
	key := strings.ToLower(strings.TrimSpace(title))
	if r, ok := f.byQuery[key]; ok {
		return r, nil
	}
	for k, r := range f.byQuery {
		if strings.Contains(key, k) {
			return r, nil
		}
	}
	return nil, nil
}

type fakeLibraryInspector struct {
	inv map[string]*LibraryInventory // "movie:123" or "tv:456"
}

func (f *fakeLibraryInspector) InspectLibraryMedia(_ context.Context, mediaType string, tmdbID int64) (*LibraryInventory, error) {
	key := fmt.Sprintf("%s:%d", strings.ToLower(mediaType), tmdbID)
	if v, ok := f.inv[key]; ok {
		return v, nil
	}
	return &LibraryInventory{Exists: false, SeasonEpisodes: map[int][]int{}}, nil
}

type fakeCustomNotifier struct {
	messages []string
}

func (f *fakeCustomNotifier) SendCustomRSSNotice(_ context.Context, title, body string, _ bool) error {
	f.messages = append(f.messages, title+"\n"+body)
	return nil
}

func newMockQBServer(t *testing.T, failAdd *atomic.Bool, addedCount *atomic.Int32) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/auth/login":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("Ok."))
		case "/api/v2/torrents/add":
			if failAdd != nil && failAdd.Load() {
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte("boom"))
				return
			}
			if addedCount != nil {
				addedCount.Add(1)
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("Ok."))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func buildRSSXML(items ...string) string {
	return `<?xml version="1.0" encoding="UTF-8"?><rss version="2.0"><channel><title>Test Feed</title>` +
		strings.Join(items, "") +
		`</channel></rss>`
}

func rssItemXML(title, desc, dlURL string, sizeBytes int64, guid string) string {
	return fmt.Sprintf(
		`<item><title>%s</title><description>%s</description><guid>%s</guid><enclosure url="%s" length="%d" type="application/x-bittorrent"/></item>`,
		title, desc, guid, dlURL, sizeBytes,
	)
}

// ---------------- 1. 5-Field Asia/Shanghai Cron Tests ----------------

func TestCustomRSSCronMatcherProductionExpressions(t *testing.T) {
	sh := ShanghaiLocation
	cases := []struct {
		expr    string
		match   []time.Time
		noMatch []time.Time
	}{
		{
			expr: "*/30 * * * *",
			match: []time.Time{
				time.Date(2026, 12, 29, 0, 0, 0, 0, sh),
				time.Date(2026, 12, 29, 13, 30, 0, 0, sh),
			},
			noMatch: []time.Time{
				time.Date(2026, 12, 29, 13, 15, 0, 0, sh),
				time.Date(2026, 12, 29, 13, 45, 0, 0, sh),
			},
		},
		{
			expr: "*/20 0-1,22-23 * * *",
			match: []time.Time{
				time.Date(2026, 12, 29, 0, 0, 0, 0, sh),
				time.Date(2026, 12, 29, 1, 40, 0, 0, sh),
				time.Date(2026, 12, 29, 22, 20, 0, 0, sh),
				time.Date(2026, 12, 29, 23, 40, 0, 0, sh),
				// 14:20 UTC == 22:20 Asia/Shanghai
				time.Date(2026, 12, 29, 14, 20, 0, 0, time.UTC),
			},
			noMatch: []time.Time{
				time.Date(2026, 12, 29, 2, 0, 0, 0, sh),
				time.Date(2026, 12, 29, 21, 40, 0, 0, sh),
				time.Date(2026, 12, 29, 22, 10, 0, 0, sh),
			},
		},
		{
			expr: "*/20 13-14,20-21 * * *",
			match: []time.Time{
				time.Date(2026, 12, 29, 13, 0, 0, 0, sh),
				time.Date(2026, 12, 29, 14, 40, 0, 0, sh),
				time.Date(2026, 12, 29, 20, 20, 0, 0, sh),
				time.Date(2026, 12, 29, 21, 0, 0, 0, sh),
			},
			noMatch: []time.Time{
				time.Date(2026, 12, 29, 15, 0, 0, 0, sh),
				time.Date(2026, 12, 29, 19, 40, 0, 0, sh),
			},
		},
		{
			expr: "5 9,19 * * *",
			match: []time.Time{
				time.Date(2026, 12, 29, 9, 5, 0, 0, sh),
				time.Date(2026, 12, 29, 19, 5, 0, 0, sh),
				// 01:05 UTC == 09:05 Asia/Shanghai
				time.Date(2026, 12, 29, 1, 5, 0, 0, time.UTC),
			},
			noMatch: []time.Time{
				time.Date(2026, 12, 29, 9, 0, 0, 0, sh),
				time.Date(2026, 12, 29, 10, 5, 0, 0, sh),
			},
		},
		{
			expr: "0 8 * * 7", // Sunday via 7
			match: []time.Time{
				time.Date(2026, 12, 27, 8, 0, 0, 0, sh), // Sunday
			},
			noMatch: []time.Time{
				time.Date(2026, 12, 28, 8, 0, 0, 0, sh), // Monday
			},
		},
		{
			expr: "0 8 * * 0", // Sunday via 0
			match: []time.Time{
				time.Date(2026, 12, 27, 8, 0, 0, 0, sh), // Sunday
			},
		},
	}

	for _, tc := range cases {
		sched, err := ParseCronExpr(tc.expr)
		if err != nil {
			t.Fatalf("ParseCronExpr(%q) unexpected error: %v", tc.expr, err)
		}
		for _, tm := range tc.match {
			if !sched.Matches(tm) {
				t.Errorf("cron %q expected match for %v", tc.expr, tm.In(sh))
			}
		}
		for _, tm := range tc.noMatch {
			if sched.Matches(tm) {
				t.Errorf("cron %q expected NO match for %v", tc.expr, tm.In(sh))
			}
		}
	}

	for _, bad := range []string{"", "* * *", "60 * * * *", "*/0 * * * *", "0 25 * * *", "0 0 * * 8"} {
		if _, err := ParseCronExpr(bad); err == nil {
			t.Errorf("ParseCronExpr(%q) expected error, got nil", bad)
		}
	}
}

// ---------------- 2. Unified Quality Scorer v2 & RE2 Boundary Tests ----------------

func TestQualityScorerV2ParityAndRE2Boundaries(t *testing.T) {
	// Full-featured 4K REMUX DoVi+HDR HEVC 10bit TrueHD Atmos 7.1 DualAudio SpecSub Mandarin+Cantonese Repack IMAX Tier-S
	// Expected: 1000(4K) + 320(REMUX) + 180(DoVi+HDR) + 80(HEVC) + 15(10bit) + 100(TrueHD Atmos) + 20(7.1) + 15(DualAudio) + 120(SpecSub) + 50(国配) + 50(粤配) + 25(REPACK) + 30(IMAX) + 150(FraMeSToR) = 2155
	topTitle := "Dune.Part.Two.2024.IMAX.REPACK.2160p.UHD.BluRay.REMUX.DoVi.HDR10.HEVC.10bit.TrueHD.7.1.Atmos.DualAudio.SpecSub.国粤-FraMeSToR"
	top := AnalyzeQuality(topTitle, 64<<30)
	if top.Score != 2155 {
		t.Fatalf("expected top score 2155, got %d (profile=%+v)", top.Score, top)
	}
	if top.ResolutionSlot != "4k" || top.SourceTier != "remux" || !top.IsRemuxOrDisc || top.IsRawDisc || top.HDRTier != 5 || !top.IsTierS {
		t.Fatalf("unexpected top profile: %+v", top)
	}

	// Short Tier-S group (-DON / @NTb) vs substring false positive ("London", "Advance")
	pDon := AnalyzeQuality("Movie.2024.1080p.BluRay.x264-DON", 10<<30)
	if !pDon.IsTierS {
		t.Errorf("expected -DON to match Tier-S")
	}
	pSubstr := AnalyzeQuality("London.Advance.HDRX.2024.1080p.WEB-DL.H264-RandomGrp", 4<<30)
	if pSubstr.IsTierS {
		t.Errorf("expected London/Advance NOT to match Tier-S")
	}
	if pSubstr.HDRTier != 0 {
		t.Errorf("expected Advance/HDRX NOT to match DV/HDR, got hdr_tier=%d (%s)", pSubstr.HDRTier, pSubstr.HDRLabel)
	}

	// Premium WEB bonus including "MAX.WEB"
	pMaxWeb := AnalyzeQuality("Show.S01E01.2160p.MAX.WEB-DL.DDP5.1.Atmos.H.265-NTb", 5<<30)
	// 1000(4K) + 200(WEBDL) + 25(MAX WEB) + 80(H265) + 65(DDP Atmos) + 10(5.1) + 150(-NTb) = 1530
	if pMaxWeb.Score != 1530 {
		t.Errorf("expected MAX.WEB-DL score 1530, got %d (%+v)", pMaxWeb.Score, pMaxWeb)
	}

	// HardGateCheck RE2 boundary equivalence
	pol := DefaultQualityWashPolicy()
	if r := HardGateCheck(pol, "Movie.2024.1080p.澳门新葡京.mkv", ""); !strings.Contains(r, "赌博广告") {
		t.Errorf("expected gambling block, got %q", r)
	}
	if r := HardGateCheck(pol, "Movie.2024.1080p.HDCAM.mp4", ""); !strings.Contains(r, "枪版") {
		t.Errorf("expected HDCAM block, got %q", r)
	}
	// Bare CAM blocked without retail source, but "Camera" must NOT be blocked
	if r := HardGateCheck(pol, "Movie.2024.1080p.CAM.mp4", ""); !strings.Contains(r, "CAM") {
		t.Errorf("expected bare CAM block, got %q", r)
	}
	if r := HardGateCheck(pol, "Camera.Man.2024.1080p.x265.mkv", ""); r != "" {
		t.Errorf("expected Camera NOT to be blocked, got %q", r)
	}
	// Trailing .ts extension must NOT be false-blocked as TS cam, whereas bare TS token IS blocked
	if r := HardGateCheck(pol, "Live.Concert.2024.1080p.x265.ts", ""); r != "" {
		t.Errorf("expected trailing .ts extension NOT to be blocked, got %q", r)
	}
	if r := HardGateCheck(pol, "Movie.2024.1080p.TS.x265.mkv", ""); !strings.Contains(r, "TS") {
		t.Errorf("expected bare TS block, got %q", r)
	}
	// TC allowed in Chinese subtitle context, blocked as bare TC telecine
	if r := HardGateCheck(pol, "Movie.2024.1080p.TC.x265.mkv", ""); !strings.Contains(r, "TC") {
		t.Errorf("expected bare TC block, got %q", r)
	}
	if r := HardGateCheck(pol, "Movie.2024.1080p.CHS.TC.x265.mkv", ""); r != "" {
		t.Errorf("expected CHS.TC subtitle context allowed, got %q", r)
	}
	// 3D vs 3days
	if r := HardGateCheck(pol, "Avatar.2022.1080p.3D.HSBS.BluRay.mkv", ""); !strings.Contains(r, "3D") {
		t.Errorf("expected 3D block, got %q", r)
	}
	if r := HardGateCheck(pol, "3Days.To.Kill.2014.1080p.BluRay.mkv", ""); r != "" {
		t.Errorf("expected 3Days NOT to be blocked as 3D, got %q", r)
	}
	// Raw disc !BLU: default blocks .iso for 1:1 MP parity; AllowSingleISO allows single .iso but still blocks BDMV
	if r := HardGateCheck(pol, "Movie.2024.2160p.UHD.iso", ""); !strings.Contains(r, "!BLU") {
		t.Errorf("expected default policy to block .iso as !BLU, got %q", r)
	}
	polISO := pol
	polISO.AllowSingleISO = true
	if r := HardGateCheck(polISO, "Movie.2024.2160p.UHD.iso", ""); r != "" {
		t.Errorf("expected AllowSingleISO to allow plain .iso, got %q", r)
	}
	if r := HardGateCheck(polISO, "Movie.2024.2160p.BDMV.iso", ""); !strings.Contains(r, "!BLU") {
		t.Errorf("expected BDMV.iso still blocked even with AllowSingleISO, got %q", r)
	}
	// Sub-1080p blocked
	if r := HardGateCheck(pol, "Movie.2024.720p.WEB-DL.mkv", ""); !strings.Contains(r, "低于1080p") {
		t.Errorf("expected 720p block, got %q", r)
	}
}

func TestWashPolicyRemuxAndNoDowngradeProtection(t *testing.T) {
	pol := DefaultQualityWashPolicy()

	// 1) Non-REMUX cannot wash REMUX
	remuxBase := AnalyzeQuality("Dune.2024.2160p.UHD.BluRay.REMUX.HDR10.HEVC-FraMeSToR", 60<<30)
	webDLCand := AnalyzeQuality("Dune.2024.2160p.ATVP.WEB-DL.DoVi.HDR10.HEVC.TrueHD.Atmos.SpecSub.国粤-ADWeb", 25<<30)
	if r := WashPolicyBlockReason(pol, webDLCand, webDLCand.Score, &remuxBase, true, remuxBase.Score); !strings.Contains(r, "非REMUX不可反洗REMUX") {
		t.Errorf("expected REMUX protection block, got %q", r)
	}

	// 2) Resolution downgrade blocked (1080p vs 2160p)
	base4K := AnalyzeQuality("Show.S01E01.2160p.WEB-DL.HEVC", 4<<30)
	cand1080 := AnalyzeQuality("Show.S01E01.1080p.BluRay.REMUX.DoVi.TrueHD.Atmos.SpecSub.国粤-FraMeSToR", 12<<30)
	if r := WashPolicyBlockReason(pol, cand1080, cand1080.Score, &base4K, false, base4K.Score); !strings.Contains(r, "分辨率低于") {
		t.Errorf("expected resolution downgrade block, got %q", r)
	}

	// 3) Same-resolution DoVi cannot be washed by non-DoVi non-REMUX
	baseDoVi := AnalyzeQuality("Show.S01E01.2160p.WEB-DL.DoVi.HEVC", 4<<30)
	candHDR10 := AnalyzeQuality("Show.S01E01.2160p.BluRay.HDR10.HEVC.SpecSub.国粤-FraMeSToR", 10<<30)
	if r := WashPolicyBlockReason(pol, candHDR10, candHDR10.Score, &baseDoVi, false, baseDoVi.Score); !strings.Contains(r, "DoVi") {
		t.Errorf("expected DoVi downgrade block, got %q", r)
	}
	// But REMUX CAN wash non-REMUX DoVi if score is higher
	candRemuxHDR10 := AnalyzeQuality("Show.S01E01.2160p.UHD.BluRay.REMUX.HDR10.HEVC.TrueHD.Atmos.SpecSub-FraMeSToR", 20<<30)
	if r := WashPolicyBlockReason(pol, candRemuxHDR10, candRemuxHDR10.Score, &baseDoVi, false, baseDoVi.Score); r != "" {
		t.Errorf("expected REMUX to be allowed over non-REMUX DoVi, got %q", r)
	}

	// 4) Year-season normalization (S2025 -> S01)
	meta := ParseReleaseMeta("Variety.Show.S2025E03.1080p.WEB-DL.H265", "")
	rec := &RecognizedMedia{
		TMDBID:          999,
		MediaType:       "tv",
		Title:           "Variety Show",
		Year:            2025,
		NumberOfSeasons: 1,
		Seasons:         []RecognizedSeason{{SeasonNumber: 1, Name: "Season 1", AirDate: "2025-03-01"}},
	}
	NormalizeYearSeason("Variety.Show.S2025E03.1080p.WEB-DL.H265", &meta, rec)
	if meta.BeginSeason != 1 {
		t.Errorf("expected S2025 normalized to season 1, got %d", meta.BeginSeason)
	}
}

// ---------------- 3. Quality Wash Engine E2E (Pending Pool, 3rd Round, Dual Slot, Prior Season Gate, Failure Retry) ----------------

func TestQualityWashEnginePendingPoolFallbackDualSlotAndGates(t *testing.T) {
	ctx := context.Background()
	mgr, subSvc := openTestDB(t)

	var qbFail atomic.Bool
	var qbAdded atomic.Int32
	qbSrv := newMockQBServer(t, &qbFail, &qbAdded)

	var currentXML atomic.Value
	rssSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/feed"):
			w.Header().Set("Content-Type", "application/rss+xml")
			_, _ = w.Write([]byte(currentXML.Load().(string)))
		case strings.HasPrefix(r.URL.Path, "/dl/"):
			w.Header().Set("Content-Type", "application/x-bittorrent")
			_, _ = w.Write(sampleBencodeTorrent(r.URL.Path))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(rssSrv.Close)

	recog := &fakeRecognizer{
		byQuery: map[string]*RecognizedMedia{
			"dune part two": {TMDBID: 693134, MediaType: "movie", Title: "沙丘2", Year: 2024},
			"severance":     {TMDBID: 95396, MediaType: "tv", Title: "人生切割术", Year: 2022},
		},
	}
	libInsp := &fakeLibraryInspector{
		inv: map[string]*LibraryInventory{
			// TV Severance has NO season 1 yet!
			"tv:95396": {Exists: false, SeasonEpisodes: map[int][]int{}},
		},
	}
	notifier := &fakeCustomNotifier{}

	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer, []byte("test-secret-key-32-bytes-long!!!")),
		WithSubscriptionService(subSvc),
		WithMediaRecognizer(recog),
		WithLibraryBaselineInspector(libInsp),
		WithCustomRSSNotifier(notifier),
		WithDownloadClientProvider(&staticClientsProvider{
			clients: []DownloadClientInfo{{
				ID: 1, Name: "test-qb", ClientType: "qbittorrent", BaseURL: qbSrv.URL, Enabled: true, IsDefault: true,
			}},
		}),
	)
	if err := svc.EnsureSchema(ctx); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}

	rssURL := rssSrv.URL + "/feed?passkey=SUPER_SECRET_PASSKEY_12345"
	useFilter := false
	enabled := true
	pol := DefaultQualityWashPolicy()
	task, err := svc.CreateCustomRSSTask(ctx, CustomRSSTaskUpsertRequest{
		Name:      "RSS择优洗版（观众）",
		Mode:      CustomRSSModeQualityWash,
		Enabled:   &enabled,
		RSSURLs:   &rssURL,
		UseFilter: &useFilter,
		Policy:    &pol,
	})
	if err != nil {
		t.Fatalf("CreateCustomRSSTask: %v", err)
	}
	if strings.Contains(task.RSSURLsMasked, "SUPER_SECRET_PASSKEY_12345") {
		t.Fatalf("passkey leaked in RSSURLsMasked: %s", task.RSSURLsMasked)
	}

	// Round 1: Single 4K WEB-DL hit for Dune Part Two + Severance S02E01 (missing S01 -> skip_prior_season)
	currentXML.Store(buildRSSXML(
		rssItemXML("Dune.Part.Two.2024.2160p.WEB-DL.HEVC-GrpA", "", rssSrv.URL+"/dl/dune4k-a?passkey=SECRET1", 15<<30, "guid-dune-4k-a"),
		rssItemXML("Severance.S02E01.2160p.ATVP.WEB-DL.HEVC-NTb", "", rssSrv.URL+"/dl/sev-s2e1?passkey=SECRET1", 4<<30, "guid-sev-s2e1"),
	))
	dryFalse := false
	r1, err := svc.RunCustomRSSTask(ctx, task.ID, CustomRSSRunRequest{DryRun: &dryFalse})
	if err != nil {
		t.Fatalf("Round 1 failed: %v", err)
	}
	if r1.DeferredCount != 1 || r1.DownloadedCount != 0 || qbAdded.Load() != 0 {
		t.Fatalf("Round 1 expected 1 deferred and 0 downloaded, got %+v (qb=%d)", r1, qbAdded.Load())
	}
	foundPriorSkip := false
	for _, d := range r1.Decisions {
		if d.Action == CustomActionSkipPriorSeason && strings.Contains(d.Message, "缺少第 1 季") {
			foundPriorSkip = true
		}
	}
	if !foundPriorSkip {
		t.Fatalf("Round 1 expected skip_prior_season decision for Severance S02E01, got %+v", r1.Decisions)
	}

	// Round 2: Higher quality 4K REMUX arrives for Dune (2nd distinct release -> immediate best pick!)
	// AND a 1080p BluRay arrives for Dune -> separate :1080p slot (deferred independently!)
	// First simulate qB failure to verify failure does NOT pollute history or baseline and preserves pending pool!
	qbFail.Store(true)
	currentXML.Store(buildRSSXML(
		rssItemXML("Dune.Part.Two.2024.2160p.UHD.BluRay.REMUX.DoVi.HEVC-FraMeSToR", "", rssSrv.URL+"/dl/dune4k-remux?passkey=SECRET2", 60<<30, "guid-dune-4k-remux"),
		rssItemXML("Dune.Part.Two.2024.1080p.BluRay.x264-CHD", "", rssSrv.URL+"/dl/dune1080-a?passkey=SECRET2", 14<<30, "guid-dune-1080-a"),
	))
	r2Fail, err := svc.RunCustomRSSTask(ctx, task.ID, CustomRSSRunRequest{DryRun: &dryFalse})
	if err != nil {
		t.Fatalf("Round 2 fail run error: %v", err)
	}
	if r2Fail.FailedCount != 1 || r2Fail.DownloadedCount != 0 || r2Fail.DeferredCount != 1 {
		t.Fatalf("Round 2 fail expected 1 failed (4k) + 1 deferred (1080p), got %+v", r2Fail)
	}

	// Round 3: Recover qB; even with empty RSS feed for 4k, the ready pending pool rebuilds REMUX and downloads it!
	// Meanwhile the 1080p release repeats (round 2 of same release -> missed=1, still waiting for 3rd round!)
	qbFail.Store(false)
	currentXML.Store(buildRSSXML(
		rssItemXML("Dune.Part.Two.2024.1080p.BluRay.x264-CHD", "", rssSrv.URL+"/dl/dune1080-a?passkey=ROTATED_TOKEN", 14<<30, "guid-dune-1080-a-rot2"),
	))
	r3, err := svc.RunCustomRSSTask(ctx, task.ID, CustomRSSRunRequest{DryRun: &dryFalse})
	if err != nil {
		t.Fatalf("Round 3 failed: %v", err)
	}
	if r3.DownloadedCount != 1 || qbAdded.Load() != 1 {
		t.Fatalf("Round 3 expected rebuilt 4K REMUX download (1), got %+v (qb=%d)", r3, qbAdded.Load())
	}
	if r3.DeferredCount != 1 {
		t.Fatalf("Round 3 expected 1080p slot still deferred on 2nd hit, got %+v", r3)
	}

	// Round 4: 1080p release hits a 3rd time (with rotated token) -> 3rd-round same-release fallback downloads!
	// AND add Severance S01 to library -> Severance S02E01 now passes prior_season_gate!
	libInsp.inv["tv:95396"] = &LibraryInventory{
		Exists:         true,
		Title:          "人生切割术",
		SeasonEpisodes: map[int][]int{1: {1, 2, 3}},
	}
	currentXML.Store(buildRSSXML(
		rssItemXML("Dune.Part.Two.2024.1080p.BluRay.x264-CHD", "", rssSrv.URL+"/dl/dune1080-a?passkey=ROTATED_TOKEN_3", 14<<30, "guid-dune-1080-a-rot3"),
		rssItemXML("Severance.S02E01.2160p.ATVP.WEB-DL.HEVC-NTb", "", rssSrv.URL+"/dl/sev-s2e1-v1", 4<<30, "guid-sev-s2e1-1"),
		rssItemXML("Severance.S02E01.2160p.ATVP.WEB-DL.DoVi.HEVC-FLUX", "", rssSrv.URL+"/dl/sev-s2e1-v2", 5<<30, "guid-sev-s2e1-2"),
	))
	r4, err := svc.RunCustomRSSTask(ctx, task.ID, CustomRSSRunRequest{DryRun: &dryFalse})
	if err != nil {
		t.Fatalf("Round 4 failed: %v", err)
	}
	// Expect BOTH: 1080p fallback download AND Severance S02E01 immediate best-pick (2 distinct releases in same round)!
	if r4.DownloadedCount != 2 || qbAdded.Load() != 3 {
		t.Fatalf("Round 4 expected 2 downloads (1080p 3rd-round fallback + Severance S02E01 best pick), got %+v (qb=%d)", r4, qbAdded.Load())
	}

	// Verify both movie dual slots persisted independently
	recs, err := svc.store.LoadAllCustomRSSRecordsMap(ctx, task.ID)
	if err != nil {
		t.Fatalf("LoadAllCustomRSSRecordsMap: %v", err)
	}
	if _, ok := recs["movie:tmdb:693134:4k"]; !ok {
		t.Errorf("missing movie:tmdb:693134:4k record")
	}
	if _, ok := recs["movie:tmdb:693134:1080p"]; !ok {
		t.Errorf("missing movie:tmdb:693134:1080p record")
	}
	if recs["movie:tmdb:693134:4k"].Pending != nil || recs["movie:tmdb:693134:1080p"].Pending != nil {
		t.Errorf("expected pending pools cleared after successful downloads")
	}
	if len(notifier.messages) == 0 {
		t.Errorf("expected custom RSS notifications to be emitted")
	}
}

// ---------------- 4. Custom Subscribe (RssSubscribe v2.1) Mode Tests ----------------

func TestCustomSubscribeModeDownloadAndSubscribe(t *testing.T) {
	ctx := context.Background()
	mgr, subSvc := openTestDB(t)

	var qbAdded atomic.Int32
	qbSrv := newMockQBServer(t, nil, &qbAdded)

	rssSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/dl/") {
			_, _ = w.Write(sampleBencodeTorrent(r.URL.Path))
			return
		}
		_, _ = w.Write([]byte(buildRSSXML(
			rssItemXML("Oppenheimer.2023.2160p.BluRay.REMUX-FraMeSToR", "奥本海默", "http://"+r.Host+"/dl/opp", 60<<30, "g1"),
			rssItemXML("Too.Small.2023.1080p.WEB-DL", "", "http://"+r.Host+"/dl/small", 1<<30, "g2"),
			rssItemXML("InLib.Movie.2023.2160p.WEB-DL", "", "http://"+r.Host+"/dl/inlib", 15<<30, "g3"),
		)))
	}))
	t.Cleanup(rssSrv.Close)

	recog := &fakeRecognizer{
		byQuery: map[string]*RecognizedMedia{
			"oppenheimer": {TMDBID: 872585, MediaType: "movie", Title: "奥本海默", Year: 2023},
			"inlib movie": {TMDBID: 11111, MediaType: "movie", Title: "库内已有电影", Year: 2023},
		},
	}
	libInsp := &fakeLibraryInspector{
		inv: map[string]*LibraryInventory{
			"movie:11111": {Exists: true, Title: "库内已有电影"},
		},
	}

	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer, []byte("test-secret-key-32-bytes-long!!!")),
		WithSubscriptionService(subSvc),
		WithMediaRecognizer(recog),
		WithLibraryBaselineInspector(libInsp),
		WithDownloadClientProvider(&staticClientsProvider{
			clients: []DownloadClientInfo{{ID: 1, Name: "qb", ClientType: "qbittorrent", BaseURL: qbSrv.URL, Enabled: true, IsDefault: true}},
		}),
	)
	_ = svc.EnsureSchema(ctx)

	urlStr := rssSrv.URL + "/feed?rsskey=TOP_SECRET_RSSKEY"
	sizeRange := "5-80"
	actionSub := CustomRSSActionSubscribe
	useFilter := false
	task, err := svc.CreateCustomRSSTask(ctx, CustomRSSTaskUpsertRequest{
		Name:      "自定义订阅（青蛙）",
		Mode:      CustomRSSModeCustomSubscribe,
		RSSURLs:   &urlStr,
		SizeRange: &sizeRange,
		Action:    &actionSub,
		UseFilter: &useFilter,
	})
	if err != nil {
		t.Fatalf("CreateCustomRSSTask: %v", err)
	}

	// Dry run first -> must NOT create content subscription or mark history non-dry-run
	dryTrue := true
	dryRes, err := svc.RunCustomRSSTask(ctx, task.ID, CustomRSSRunRequest{DryRun: &dryTrue})
	if err != nil {
		t.Fatalf("dry run: %v", err)
	}
	if dryRes.SubscribedCount != 1 {
		t.Fatalf("dry run expected SubscribedCount=1 (Oppenheimer), got %+v", dryRes)
	}
	subsBefore, _ := subSvc.ListActiveContents(ctx)
	if len(subsBefore) != 0 {
		t.Fatalf("dry run must not create real subscriptions, got %d", len(subsBefore))
	}

	// Real run -> creates 1 content_subscription, skips Too.Small (size) and InLib.Movie (exists)
	dryFalse := false
	realRes, err := svc.RunCustomRSSTask(ctx, task.ID, CustomRSSRunRequest{DryRun: &dryFalse})
	if err != nil {
		t.Fatalf("real run: %v", err)
	}
	if realRes.SubscribedCount != 1 {
		t.Fatalf("real run expected SubscribedCount=1, got %+v", realRes)
	}
	subsAfter, _ := subSvc.ListActiveContents(ctx)
	if len(subsAfter) != 1 || subsAfter[0].TMDBID != 872585 {
		t.Fatalf("expected Oppenheimer subscription created, got %+v", subsAfter)
	}

	// Second real run -> deduplicated via history item_key, 0 newly subscribed
	realRes2, err := svc.RunCustomRSSTask(ctx, task.ID, CustomRSSRunRequest{DryRun: &dryFalse})
	if err != nil {
		t.Fatalf("second real run: %v", err)
	}
	if realRes2.SubscribedCount != 0 {
		t.Fatalf("second run expected SubscribedCount=0 (deduped), got %+v", realRes2)
	}
}

// ---------------- 5. HTTP Routes, Redaction, MP State Import & Scheduler Minute Dedupe ----------------

func TestCustomRSSRoutesRedactionImportMPStateAndScheduler(t *testing.T) {
	ctx := context.Background()
	mgr, subSvc := openTestDB(t)

	var feedHits atomic.Int32
	rssSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		feedHits.Add(1)
		_, _ = w.Write([]byte(buildRSSXML()))
	}))
	t.Cleanup(rssSrv.Close)

	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer, []byte("test-secret-key-32-bytes-long!!!")),
		WithSubscriptionService(subSvc),
	)
	_ = svc.EnsureSchema(ctx)

	r := chi.NewRouter()
	svc.MountRoutes(r)

	// 1) POST /rss-tasks
	secretURL := rssSrv.URL + "/rss.php?passkey=MY_SECRET_PASSKEY_999&rsskey=MY_RSSKEY_888"
	createBody, _ := json.Marshal(map[string]any{
		"name":      "观众择优洗版",
		"mode":      "quality_wash",
		"enabled":   true,
		"cron_expr": "*/30 * * * *",
		"rss_urls":  secretURL,
	})
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/subscription-center/pt/rss-tasks", bytes.NewReader(createBody)))
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST /rss-tasks expected 201, got %d: %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "MY_SECRET_PASSKEY_999") || strings.Contains(rec.Body.String(), "MY_RSSKEY_888") {
		t.Fatalf("secret leaked in POST /rss-tasks response: %s", rec.Body.String())
	}
	var createResp struct {
		Data CustomRSSTaskView `json:"data"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &createResp)
	taskID := createResp.Data.ID

	// 2) PUT /rss-tasks/{id} with empty rss_urls preserves encrypted URLs
	updBody, _ := json.Marshal(map[string]any{
		"name":     "观众择优洗版-更新",
		"rss_urls": "",
	})
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, fmt.Sprintf("/api/subscription-center/pt/rss-tasks/%d", taskID), bytes.NewReader(updBody)))
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT /rss-tasks expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	stored, err := svc.store.GetCustomRSSTask(ctx, taskID)
	if err != nil || len(stored.RSSURLs) != 1 || stored.RSSURLs[0] != secretURL {
		t.Fatalf("expected empty rss_urls on PUT to preserve encrypted secret URL, got %+v (err=%v)", stored, err)
	}

	// 3) POST /rss-tasks/{id}/import-mp-state
	mpPayload := `{
		"records": {
			"电影:693134:4k": {
				"media_key": "电影:693134:4k",
				"title": "沙丘2 (2024) [4K]",
				"type": "电影",
				"tmdbid": 693134,
				"quality_score_version": 2,
				"best_priority": 90,
				"best_upgrade_priority": 1800,
				"best_torrent_title": "Dune.Part.Two.2024.2160p.UHD.BluRay.REMUX.DoVi-FraMeSToR",
				"best_size": 68719476736,
				"last_action": "first_download",
				"hit_count": 2,
				"download_count": 1
			},
			"电影:12345:1080p": {
				"media_key": "电影:12345:1080p",
				"title": "等待中电影 [1080p]",
				"type": "电影",
				"tmdbid": 12345,
				"last_action": "deferred",
				"pending": {
					"schema_version": 2,
					"state": "waiting",
					"missed": 1,
					"candidates": [{
						"item_key": "ik1",
						"release_key": "rk1",
						"torrent_title": "Pending.Movie.2024.1080p.WEB-DL",
						"enclosure": "https://pt.example.com/dl?passkey=SHOULD_BE_MASKED_IN_API",
						"upgrade_priority": 800
					}]
				}
			}
		},
		"history": [
			{"item_key": "hist-1", "media_key": "电影:693134:4k", "title": "沙丘2", "torrent_title": "Dune.Part.Two.2024.2160p.UHD.BluRay.REMUX.DoVi-FraMeSToR", "action": "first_download", "priority": 90, "message": "首次命中", "time": "2026-12-28 10:00:00"},
			{"item_key": "hist-fail", "action": "download_failed", "torrent_title": "bad"}
		]
	}`
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/subscription-center/pt/rss-tasks/%d/import-mp-state", taskID), strings.NewReader(mpPayload)))
	if rec.Code != http.StatusOK {
		t.Fatalf("import-mp-state expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var impResp struct {
		Data CustomRSSImportMPStateResult `json:"data"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &impResp)
	if impResp.Data.RecordsImported != 2 || impResp.Data.HistoryImported != 1 || impResp.Data.HistorySkipped != 1 {
		t.Fatalf("unexpected import result: %+v", impResp.Data)
	}
	// Re-importing same payload must be idempotent (0 newly imported)
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/subscription-center/pt/rss-tasks/%d/import-mp-state", taskID), strings.NewReader(mpPayload)))
	_ = json.Unmarshal(rec.Body.Bytes(), &impResp)
	if impResp.Data.RecordsImported != 0 || impResp.Data.HistoryImported != 0 {
		t.Fatalf("expected idempotent re-import (0 imported), got %+v", impResp.Data)
	}

	// 4) GET /records must redact passkeys inside pending snapshots
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/subscription-center/pt/rss-tasks/%d/records", taskID), nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /records expected 200, got %d", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "SHOULD_BE_MASKED_IN_API") {
		t.Fatalf("pending enclosure passkey leaked in GET /records: %s", rec.Body.String())
	}

	// 5) DELETE /records?key=... works cleanly with colon-containing media keys
	delURL := fmt.Sprintf("/api/subscription-center/pt/rss-tasks/%d/records?key=%s", taskID, url.QueryEscape("movie:tmdb:693134:4k"))
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, delURL, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("DELETE /records?key= expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	// 6) Scheduler minute-level dedupe
	t0 := time.Date(2026, 12, 29, 10, 30, 5, 0, ShanghaiLocation)
	t1 := time.Date(2026, 12, 29, 10, 30, 45, 0, ShanghaiLocation) // same minute!
	t2 := time.Date(2026, 12, 29, 10, 31, 0, 0, ShanghaiLocation)  // non-matching minute!
	svc.TickCustomRSSScheduler(ctx, t0)
	svc.TickCustomRSSScheduler(ctx, t1)
	svc.TickCustomRSSScheduler(ctx, t2)
	if feedHits.Load() != 1 {
		t.Fatalf("expected scheduler to run exactly once for minute 10:30, got %d hits", feedHits.Load())
	}
}
