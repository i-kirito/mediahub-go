package ptsub

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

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

// ---------------- 6. P1-2 Security: Pending Encryption Fail-Closed, Key Change Clear & MP Extra Sanitization ----------------

func TestCustomRSSPendingEncryptionFailClosedAndDecryptFailureClear(t *testing.T) {
	ctx := context.Background()
	mgr, _ := openTestDB(t)

	// 1) Without encryption key, saving pending pool with Enclosure/Link must fail closed with ErrEncryptionKeyRequired.
	noKeyStore := NewStore(mgr.MediaHub.Reader, mgr.MediaHub.Writer, nil, nil)
	if err := noKeyStore.EnsureCustomRSSSchema(ctx); err != nil {
		t.Fatalf("EnsureCustomRSSSchema: %v", err)
	}
	err := noKeyStore.UpsertCustomRSSRecord(ctx, CustomRSSRecord{
		TaskID:   1,
		MediaKey: "movie:tmdb:100:4k",
		Title:    "NoKey Test",
		Pending: &PendingPool{
			SchemaVersion: PendingSchemaVersion,
			MediaKey:      "movie:tmdb:100:4k",
			State:         "waiting",
			Candidates: []PendingCandidateSnapshot{
				{
					TorrentTitle: "NoKey.2024.2160p.WEB-DL",
					Enclosure:    "https://pt.example.com/dl?passkey=NEVER_PLAINTEXT",
				},
			},
		},
	})
	if !errors.Is(err, ErrEncryptionKeyRequired) {
		t.Fatalf("expected ErrEncryptionKeyRequired without key, got %v", err)
	}

	// 2) Encrypt with key A, then decrypt with key B -> Enclosure & Link must be cleared to "" (never return enc:v1:...).
	storeA := NewStore(mgr.MediaHub.Reader, mgr.MediaHub.Writer, []byte("key-A-secret-material-32bytes!!!"), nil)
	rotTask, err := storeA.CreateCustomRSSTask(ctx, CustomRSSTask{
		Name:     "KeyRotate Task",
		Mode:     CustomRSSModeQualityWash,
		Action:   CustomRSSActionDownload,
		CronExpr: DefaultCustomRSSCron,
	})
	if err != nil {
		t.Fatalf("CreateCustomRSSTask for key rotation: %v", err)
	}
	err = storeA.UpsertCustomRSSRecord(ctx, CustomRSSRecord{
		TaskID:   rotTask.ID,
		MediaKey: "movie:tmdb:200:4k",
		Title:    "KeyRotate Test",
		Pending: &PendingPool{
			SchemaVersion: PendingSchemaVersion,
			MediaKey:      "movie:tmdb:200:4k",
			State:         "waiting",
			Candidates: []PendingCandidateSnapshot{
				{
					TorrentTitle: "Rotate.2024.2160p.WEB-DL",
					Enclosure:    "https://pt.example.com/dl?passkey=KEY_A_SECRET",
					Link:         "https://pt.example.com/details?id=1&token=LINK_SECRET",
				},
			},
		},
	})
	if err != nil {
		t.Fatalf("UpsertCustomRSSRecord with key A: %v", err)
	}

	storeB := NewStore(mgr.MediaHub.Reader, mgr.MediaHub.Writer, []byte("key-B-different-material-32bytes"), nil)
	recs, err := storeB.LoadAllCustomRSSRecordsMap(ctx, rotTask.ID)
	if err != nil {
		t.Fatalf("LoadAllCustomRSSRecordsMap with key B: %v", err)
	}
	rec, ok := recs["movie:tmdb:200:4k"]
	if !ok || rec.Pending == nil || len(rec.Pending.Candidates) != 1 {
		t.Fatalf("expected pending record loaded, got %+v", rec)
	}
	if rec.Pending.Candidates[0].Enclosure != "" || rec.Pending.Candidates[0].Link != "" {
		t.Fatalf("expected failed decryption to clear Enclosure and Link, got enc=%q link=%q",
			rec.Pending.Candidates[0].Enclosure, rec.Pending.Candidates[0].Link)
	}
}

func TestCustomRSSMPImportSanitizesExtraInDBAndAPI(t *testing.T) {
	ctx := context.Background()
	mgr, subSvc := openTestDB(t)
	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer, []byte("test-secret-key-32-bytes-long!!!")),
		WithSubscriptionService(subSvc),
	)
	_ = svc.EnsureSchema(ctx)

	r := chi.NewRouter()
	svc.MountRoutes(r)

	task, err := svc.CreateCustomRSSTask(ctx, CustomRSSTaskUpsertRequest{
		Name: "Sanitize Import Test",
		Mode: CustomRSSModeQualityWash,
	})
	if err != nil {
		t.Fatalf("CreateCustomRSSTask: %v", err)
	}

	mpPayload := `{
		"records": {
			"电影:555:4k": {
				"media_key": "电影:555:4k",
				"title": "密文脱敏测试",
				"type": "电影",
				"tmdbid": 555,
				"last_action": "first_download",
				"enclosure": "https://pt.example.com/dl?passkey=LEAK_ENCLOSURE_KEY",
				"best_link": "https://pt.example.com/details?rsskey=LEAK_BEST_LINK_KEY",
				"download_url": "https://pt.example.com/get?token=LEAK_DL_URL_TOK",
				"auth_cookie": "uid=1; pass=LEAK_COOKIE_VAL",
				"nested_meta": {
					"raw_url": "https://pt.example.com/rss?passkey=LEAK_NESTED_KEY"
				}
			}
		}
	}`
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/subscription-center/pt/rss-tasks/%d/import-mp-state", task.ID), strings.NewReader(mpPayload)))
	if rec.Code != http.StatusOK {
		t.Fatalf("import-mp-state expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	// Verify DB record_json contains zero plaintext secrets
	var rawRecordJSON string
	if err := mgr.MediaHub.Reader.QueryRowContext(ctx, `SELECT record_json FROM pt_custom_rss_records WHERE task_id = ? AND media_key = ?`, task.ID, "movie:tmdb:555:4k").Scan(&rawRecordJSON); err != nil {
		t.Fatalf("query record_json: %v", err)
	}
	for _, secret := range []string{"LEAK_ENCLOSURE_KEY", "LEAK_BEST_LINK_KEY", "LEAK_DL_URL_TOK", "LEAK_COOKIE_VAL", "LEAK_NESTED_KEY"} {
		if strings.Contains(rawRecordJSON, secret) {
			t.Fatalf("plaintext secret %q persisted in DB record_json: %s", secret, rawRecordJSON)
		}
	}

	// Verify GET /records response also contains zero plaintext secrets
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/subscription-center/pt/rss-tasks/%d/records", task.ID), nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /records expected 200, got %d", rec.Code)
	}
	apiBody := rec.Body.String()
	for _, secret := range []string{"LEAK_ENCLOSURE_KEY", "LEAK_BEST_LINK_KEY", "LEAK_DL_URL_TOK", "LEAK_COOKIE_VAL", "LEAK_NESTED_KEY"} {
		if strings.Contains(apiBody, secret) {
			t.Fatalf("plaintext secret %q leaked in GET /records response: %s", secret, apiBody)
		}
	}
}

// ---------------- 7. P1-3 Scheduler Async Dispatch & Graceful Stop ----------------

func TestCustomRSSSchedulerAsyncDispatchAndGracefulStop(t *testing.T) {
	ctx := context.Background()
	mgr, subSvc := openTestDB(t)

	var inFlight atomic.Int32
	var maxInFlight atomic.Int32
	startedCh := make(chan struct{}, 2)
	releaseCh := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseCh) }) }
	t.Cleanup(release)

	rssSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cur := inFlight.Add(1)
		for {
			prev := maxInFlight.Load()
			if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
				break
			}
		}
		defer inFlight.Add(-1)
		startedCh <- struct{}{}
		select {
		case <-releaseCh:
		case <-r.Context().Done():
		}
		_, _ = w.Write([]byte(buildRSSXML()))
	}))
	t.Cleanup(rssSrv.Close)

	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer, []byte("test-secret-key-32-bytes-long!!!")),
		WithSubscriptionService(subSvc),
	)
	_ = svc.EnsureSchema(ctx)

	enabled := true
	cronExpr := "5 9,19 * * *"
	u1 := rssSrv.URL + "/feed1"
	u2 := rssSrv.URL + "/feed2"
	if _, err := svc.CreateCustomRSSTask(ctx, CustomRSSTaskUpsertRequest{Name: "Task-1", Mode: CustomRSSModeQualityWash, Enabled: &enabled, CronExpr: &cronExpr, RSSURLs: &u1}); err != nil {
		t.Fatalf("create task 1: %v", err)
	}
	if _, err := svc.CreateCustomRSSTask(ctx, CustomRSSTaskUpsertRequest{Name: "Task-2", Mode: CustomRSSModeQualityWash, Enabled: &enabled, CronExpr: &cronExpr, RSSURLs: &u2}); err != nil {
		t.Fatalf("create task 2: %v", err)
	}

	svc.StartScheduler(ctx)
	var lastRunAt time.Time
	matchTime := time.Date(2026, 12, 29, 9, 5, 10, 0, ShanghaiLocation)

	// tickRSSScheduler must return immediately while both tasks run concurrently in background goroutines.
	tickDone := make(chan struct{})
	go func() {
		svc.tickRSSScheduler(ctx, matchTime, &lastRunAt)
		close(tickDone)
	}()

	select {
	case <-tickDone:
	case <-time.After(2 * time.Second):
		t.Fatalf("tickRSSScheduler blocked on slow custom RSS tasks")
	}

	// Wait for both tasks to enter the mock RSS server concurrently.
	for i := 0; i < 2; i++ {
		select {
		case <-startedCh:
		case <-time.After(2 * time.Second):
			t.Fatalf("expected 2 concurrent tasks to reach RSS server, only got %d", i)
		}
	}
	if maxInFlight.Load() < 2 {
		t.Fatalf("expected maxInFlight >= 2 for concurrent dispatch, got %d", maxInFlight.Load())
	}

	// StopScheduler must wait for schedWG before returning.
	stopDone := make(chan struct{})
	go func() {
		svc.StopScheduler()
		close(stopDone)
	}()

	select {
	case <-stopDone:
		t.Fatalf("StopScheduler returned before in-flight custom RSS goroutines completed")
	case <-time.After(80 * time.Millisecond):
	}

	release()
	select {
	case <-stopDone:
	case <-time.After(3 * time.Second):
		t.Fatalf("StopScheduler did not exit after releasing in-flight tasks")
	}
}

// ---------------- 8. P1-4 HitCount No Premature Fallback & Pure Magnet Pending Rebuild ----------------

func TestCustomRSSPendingHitCountNoPrematureFallbackAndPureMagnetRebuild(t *testing.T) {
	ctx := context.Background()
	mgr, subSvc := openTestDB(t)

	var qbFail atomic.Bool
	var qbAdded atomic.Int32
	var mu sync.Mutex
	var addedMagnetBodies []string
	qbSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/auth/login":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("Ok."))
		case "/api/v2/torrents/add":
			if qbFail.Load() {
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte("boom"))
				return
			}
			body, _ := io.ReadAll(r.Body)
			mu.Lock()
			addedMagnetBodies = append(addedMagnetBodies, string(body))
			mu.Unlock()
			qbAdded.Add(1)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("Ok."))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(qbSrv.Close)

	var currentXML atomic.Value
	rssSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/dl/") {
			_, _ = w.Write(sampleBencodeTorrent(r.URL.Path))
			return
		}
		_, _ = w.Write([]byte(currentXML.Load().(string)))
	}))
	t.Cleanup(rssSrv.Close)

	recog := &fakeRecognizer{
		byQuery: map[string]*RecognizedMedia{
			"severance":    {TMDBID: 95396, MediaType: "tv", Title: "人生切割术", Year: 2022},
			"magnet movie": {TMDBID: 44444, MediaType: "movie", Title: "磁力电影", Year: 2024},
		},
	}
	libInsp := &fakeLibraryInspector{
		inv: map[string]*LibraryInventory{
			"tv:95396": {Exists: false, SeasonEpisodes: map[int][]int{}},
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

	feedURL := rssSrv.URL + "/feed"
	useFilter := false
	pol := DefaultQualityWashPolicy()
	task, err := svc.CreateCustomRSSTask(ctx, CustomRSSTaskUpsertRequest{
		Name:      "P1-4 Test",
		Mode:      CustomRSSModeQualityWash,
		RSSURLs:   &feedURL,
		UseFilter: &useFilter,
		Policy:    &pol,
	})
	if err != nil {
		t.Fatalf("CreateCustomRSSTask: %v", err)
	}
	dryFalse := false

	// (a) 2 rounds of skip_prior_season -> HitCount becomes 2
	sevItem := rssItemXML("Severance.S02E01.2160p.ATVP.WEB-DL.HEVC-NTb", "", rssSrv.URL+"/dl/sev1", 4<<30, "guid-sev-1")
	currentXML.Store(buildRSSXML(sevItem))
	if _, err := svc.RunCustomRSSTask(ctx, task.ID, CustomRSSRunRequest{DryRun: &dryFalse}); err != nil {
		t.Fatalf("prior skip round 1: %v", err)
	}
	if _, err := svc.RunCustomRSSTask(ctx, task.ID, CustomRSSRunRequest{DryRun: &dryFalse}); err != nil {
		t.Fatalf("prior skip round 2: %v", err)
	}

	// Now S01 exists in library -> enters native v2 pending pool (1st pending round)
	libInsp.inv["tv:95396"] = &LibraryInventory{Exists: true, SeasonEpisodes: map[int][]int{1: {1, 2}}}
	rPend1, err := svc.RunCustomRSSTask(ctx, task.ID, CustomRSSRunRequest{DryRun: &dryFalse})
	if err != nil {
		t.Fatalf("pending round 1: %v", err)
	}
	if rPend1.DeferredCount != 1 || rPend1.DownloadedCount != 0 || qbAdded.Load() != 0 {
		t.Fatalf("expected 1 deferred and 0 downloaded on first pending hit, got %+v", rPend1)
	}

	// Next poll has empty RSS -> MUST NOT prematurely trigger fallback!
	currentXML.Store(buildRSSXML())
	rEmpty, err := svc.RunCustomRSSTask(ctx, task.ID, CustomRSSRunRequest{DryRun: &dryFalse})
	if err != nil {
		t.Fatalf("empty round: %v", err)
	}
	if rEmpty.DownloadedCount != 0 || qbAdded.Load() != 0 {
		t.Fatalf("empty round must NOT prematurely download after prior skip_prior_season hits, got %+v", rEmpty)
	}

	// 2nd hit of same release in pending -> still deferred (missed=1 < 2)
	currentXML.Store(buildRSSXML(sevItem))
	rPend2, err := svc.RunCustomRSSTask(ctx, task.ID, CustomRSSRunRequest{DryRun: &dryFalse})
	if err != nil {
		t.Fatalf("pending round 2: %v", err)
	}
	if rPend2.DeferredCount != 1 || rPend2.DownloadedCount != 0 || qbAdded.Load() != 0 {
		t.Fatalf("expected 2nd hit in pending still deferred, got %+v", rPend2)
	}

	// 3rd hit of same release in pending -> now triggers 3rd-round fallback download!
	rPend3, err := svc.RunCustomRSSTask(ctx, task.ID, CustomRSSRunRequest{DryRun: &dryFalse})
	if err != nil {
		t.Fatalf("pending round 3: %v", err)
	}
	if rPend3.DownloadedCount != 1 || qbAdded.Load() != 1 {
		t.Fatalf("expected 3rd hit in pending to download via fallback, got %+v (qb=%d)", rPend3, qbAdded.Load())
	}

	// (b) Pure magnet RSS source enters pending pool, fails once on qB, then rebuilds and pushes magnet on empty RSS retry!
	magnet1 := "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567&dn=Magnet.Movie.2024.2160p.WEB-DL-GrpA&tr=https://tr.example/announce?passkey=MAG_SECRET_1"
	magnet2 := "magnet:?xt=urn:btih:fedcba9876543210fedcba9876543210fedcba98&dn=Magnet.Movie.2024.2160p.UHD.BluRay.REMUX-FraMeSToR&tr=https://tr.example/announce?passkey=MAG_SECRET_2"
	magItem1 := fmt.Sprintf(`<item><title>Magnet.Movie.2024.2160p.WEB-DL-GrpA</title><link>%s</link><guid>mag-g1</guid></item>`, strings.ReplaceAll(magnet1, "&", "&amp;"))
	magItem2 := fmt.Sprintf(`<item><title>Magnet.Movie.2024.2160p.UHD.BluRay.REMUX-FraMeSToR</title><link>%s</link><guid>mag-g2</guid></item>`, strings.ReplaceAll(magnet2, "&", "&amp;"))

	currentXML.Store(buildRSSXML(magItem1))
	rm1, err := svc.RunCustomRSSTask(ctx, task.ID, CustomRSSRunRequest{DryRun: &dryFalse})
	if err != nil || rm1.DeferredCount != 1 {
		t.Fatalf("magnet round 1 expected 1 deferred, got %+v (err=%v)", rm1, err)
	}

	// Round 2: 2nd magnet arrives while qB fails -> stays ready in pending pool
	qbFail.Store(true)
	currentXML.Store(buildRSSXML(magItem2))
	rm2, err := svc.RunCustomRSSTask(ctx, task.ID, CustomRSSRunRequest{DryRun: &dryFalse})
	if err != nil || rm2.FailedCount != 1 {
		t.Fatalf("magnet round 2 expected 1 failed push, got %+v (err=%v)", rm2, err)
	}

	// Round 3: qB recovers, RSS is empty -> rebuildFromPending reconstructs MagnetURL and pushes to qB!
	qbFail.Store(false)
	currentXML.Store(buildRSSXML())
	rm3, err := svc.RunCustomRSSTask(ctx, task.ID, CustomRSSRunRequest{DryRun: &dryFalse})
	if err != nil || rm3.DownloadedCount != 1 || qbAdded.Load() != 2 {
		t.Fatalf("magnet round 3 expected rebuilt magnet push (downloaded=1, qb=2), got %+v (err=%v, qb=%d)", rm3, err, qbAdded.Load())
	}
	mu.Lock()
	lastBody := addedMagnetBodies[len(addedMagnetBodies)-1]
	mu.Unlock()
	vals, parseErr := url.ParseQuery(lastBody)
	if parseErr != nil || !strings.Contains(vals.Get("urls"), "magnet:?xt=urn:btih:fedcba9876543210fedcba9876543210fedcba98") {
		t.Fatalf("expected rebuilt magnet URI pushed to qB, got body: %s (err=%v)", lastBody, parseErr)
	}
}

// ---------------- 9. P1-5 ReleaseMeta Parsing & inspectLibraryState Fixes ----------------

func TestParseReleaseMetaYearSeasonEpisodesBoundariesAndMultiYear(t *testing.T) {
	// 1) S2025E03 & S2025E04 parse distinct Episodes and produce distinct media keys after NormalizeYearSeason
	m3 := ParseReleaseMeta("Variety.Show.S2025E03.1080p.WEB-DL.H265", "")
	m4 := ParseReleaseMeta("Variety.Show.S2025E04.1080p.WEB-DL.H265", "")
	if m3.RawYearSeason != 2025 || len(m3.Episodes) != 1 || m3.Episodes[0] != 3 {
		t.Fatalf("expected S2025E03 -> RawYearSeason=2025 Episodes=[3], got %+v", m3)
	}
	if m4.RawYearSeason != 2025 || len(m4.Episodes) != 1 || m4.Episodes[0] != 4 {
		t.Fatalf("expected S2025E04 -> RawYearSeason=2025 Episodes=[4], got %+v", m4)
	}
	rec := &RecognizedMedia{
		TMDBID:          999,
		MediaType:       "tv",
		Title:           "Variety Show",
		Year:            2025,
		NumberOfSeasons: 1,
		Seasons:         []RecognizedSeason{{SeasonNumber: 1, Name: "Season 1", AirDate: "2025-03-01"}},
	}
	NormalizeYearSeason(m3.RawTitle, &m3, rec)
	NormalizeYearSeason(m4.RawTitle, &m4, rec)
	mk3 := buildCustomMediaKey("tv", 999, rec.Title, m3.BeginSeason, m3.Episodes, true, "")
	mk4 := buildCustomMediaKey("tv", 999, rec.Title, m4.BeginSeason, m4.Episodes, true, "")
	if mk3 != "tv:tmdb:999:S01:E03" || mk4 != "tv:tmdb:999:S01:E04" {
		t.Fatalf("expected independent media keys S01:E03 and S01:E04, got %q and %q", mk3, mk4)
	}

	// Range S2025E03-E05
	mRange := ParseReleaseMeta("Variety.Show.S2025E03-E05.1080p.WEB-DL", "")
	if len(mRange.Episodes) != 3 || mRange.Episodes[0] != 3 || mRange.Episodes[2] != 5 {
		t.Fatalf("expected S2025E03-E05 -> Episodes=[3,4,5], got %+v", mRange.Episodes)
	}

	// 2) PS5.Doc.S01.1080p.WEB-DL must extract season 1 (not S5!)
	mPS5 := ParseReleaseMeta("PS5.Doc.S01.1080p.WEB-DL", "")
	if mPS5.MediaType != "tv" || mPS5.BeginSeason != 1 {
		t.Fatalf("expected PS5.Doc.S01 -> tv season 1, got type=%q season=%d", mPS5.MediaType, mPS5.BeginSeason)
	}

	// 3) Multi-year titles pick the last non-year-season candidate and cut QueryTitle at LastIndex
	m2001 := ParseReleaseMeta("2001.A.Space.Odyssey.1968.2160p.UHD.BluRay", "")
	if m2001.Year != 1968 || m2001.QueryTitle != "2001 A Space Odyssey" {
		t.Fatalf("expected 2001 A Space Odyssey (1968), got year=%d query=%q", m2001.Year, m2001.QueryTitle)
	}
	m2012 := ParseReleaseMeta("2012.2009.2160p.BluRay", "")
	if m2012.Year != 2009 || m2012.QueryTitle != "2012" {
		t.Fatalf("expected 2012 (2009), got year=%d query=%q", m2012.Year, m2012.QueryTitle)
	}
}

func TestInspectLibraryStateZeroRuleBaselineAndSeasonEpisodesFallback(t *testing.T) {
	ctx := context.Background()
	libInsp := &fakeLibraryInspector{
		inv: map[string]*LibraryInventory{
			// TV 101: Ep1 has unreadable plain filename (score 0), Ep2 has 2160p WEB-DL ->
			// allReadable is false so Exists=true while Priority/UpgradePriority/BestProfile must stay nil!
			"tv:101": {
				Exists: true,
				Files: []LibraryMediaFile{
					{Name: "Show.S01E01.mkv", Label: "Show.S01E01.mkv", Season: 1, Episode: 1},
					{Name: "Show.S01E02.2160p.WEB-DL.mkv", Label: "Show.S01E02.2160p.WEB-DL.mkv", Season: 1, Episode: 2},
				},
			},
			// TV 103: Both Ep1 (720p, score 200) and Ep2 (2160p WEB-DL, score 1200) are readable -> min baseline must stay 200!
			"tv:103": {
				Exists: true,
				Files: []LibraryMediaFile{
					{Name: "Show.S01E01.720p.mkv", Label: "Show.S01E01.720p.mkv", Season: 1, Episode: 1},
					{Name: "Show.S01E02.2160p.WEB-DL.mkv", Label: "Show.S01E02.2160p.WEB-DL.mkv", Season: 1, Episode: 2},
				},
			},
			// TV 102: No files in inv.Files, only SeasonEpisodes map populated
			"tv:102": {
				Exists:         true,
				SeasonEpisodes: map[int][]int{1: {1, 2, 3}},
			},
		},
	}
	svc := NewService(WithLibraryBaselineInspector(libInsp))
	pol := DefaultQualityWashPolicy()

	// Run multiple iterations to eliminate Go map iteration order luck
	for i := 0; i < 20; i++ {
		st := svc.inspectLibraryState(ctx, "tv", 101, 1, []int{1, 2}, "", pol, nil, false, map[string]*LibraryInventory{}, map[string]*libraryState{}, "tv:tmdb:101:S01:E01-E02")
		if !st.Exists || st.Priority != nil || st.UpgradePriority != nil || st.BestProfile != nil {
			t.Fatalf("iter %d: expected unreadable episode to keep Exists=true and nil baseline, got exists=%v pri=%v up=%v prof=%v", i, st.Exists, st.Priority, st.UpgradePriority, st.BestProfile)
		}
		stMin := svc.inspectLibraryState(ctx, "tv", 103, 1, []int{1, 2}, "", pol, nil, false, map[string]*LibraryInventory{}, map[string]*libraryState{}, "tv:tmdb:103:S01:E01-E02")
		if !stMin.Exists || stMin.Priority == nil || *stMin.Priority != 200 || stMin.UpgradePriority == nil || *stMin.UpgradePriority != 200 {
			t.Fatalf("iter %d: expected readable min baseline 200 preserved, got exists=%v pri=%v up=%v", i, stMin.Exists, stMin.Priority, stMin.UpgradePriority)
		}
	}

	// Only SeasonEpisodes contains target episodes [1, 2] -> Exists=true
	stExist := svc.inspectLibraryState(ctx, "tv", 102, 1, []int{1, 2}, "", pol, nil, false, map[string]*LibraryInventory{}, map[string]*libraryState{}, "tv:tmdb:102:S01:E01-E02")
	if !stExist.Exists {
		t.Fatalf("expected Exists=true when SeasonEpisodes covers all target episodes [1,2]")
	}
	// Target episodes [1, 4] not all in SeasonEpisodes -> Exists=false
	stMissing := svc.inspectLibraryState(ctx, "tv", 102, 1, []int{1, 4}, "", pol, nil, false, map[string]*LibraryInventory{}, map[string]*libraryState{}, "tv:tmdb:102:S01:E01-E04")
	if stMissing.Exists {
		t.Fatalf("expected Exists=false when SeasonEpisodes misses episode 4")
	}
}

// ---------------- 10. P2-3 Dry-Run & Custom Subscribe History Pruning ----------------

func TestCustomRSSHistoryDryRunPruning(t *testing.T) {
	ctx := context.Background()
	mgr, _ := openTestDB(t)
	st := NewStore(mgr.MediaHub.Reader, mgr.MediaHub.Writer, []byte("test-secret-key-32-bytes-long!!!"), nil)
	if err := st.EnsureCustomRSSSchema(ctx); err != nil {
		t.Fatalf("EnsureCustomRSSSchema: %v", err)
	}

	task, err := st.CreateCustomRSSTask(ctx, CustomRSSTask{Name: "Prune Test", Mode: CustomRSSModeQualityWash, Action: CustomRSSActionDownload, CronExpr: DefaultCustomRSSCron})
	if err != nil {
		t.Fatalf("CreateCustomRSSTask: %v", err)
	}

	for i := 0; i < 125; i++ {
		_, err := st.InsertCustomRSSHistory(ctx, CustomRSSHistoryItem{
			TaskID:       task.ID,
			ItemKey:      fmt.Sprintf("dry-%d", i),
			Title:        "Dry Item",
			TorrentTitle: fmt.Sprintf("Dry.%d", i),
			Action:       CustomActionFirstDownload,
			DryRun:       true,
		})
		if err != nil {
			t.Fatalf("insert dry history %d: %v", i, err)
		}
	}
	for i := 0; i < 45; i++ {
		_, err := st.InsertCustomRSSHistory(ctx, CustomRSSHistoryItem{
			TaskID:       task.ID,
			ItemKey:      fmt.Sprintf("real-%d", i),
			Title:        "Real Item",
			TorrentTitle: fmt.Sprintf("Real.%d", i),
			Action:       CustomActionFirstDownload,
			DryRun:       false,
		})
		if err != nil {
			t.Fatalf("insert real history %d: %v", i, err)
		}
	}

	if err := st.PruneCustomRSSDryRunHistory(ctx, task.ID, 100); err != nil {
		t.Fatalf("PruneCustomRSSDryRunHistory: %v", err)
	}
	dryTrue := true
	dryFalse := false
	dryRes, _ := st.ListCustomRSSHistory(ctx, task.ID, CustomRSSHistoryFilter{DryRun: &dryTrue, PageSize: 200})
	realRes, _ := st.ListCustomRSSHistory(ctx, task.ID, CustomRSSHistoryFilter{DryRun: &dryFalse, PageSize: 200})
	if dryRes.Total != 100 || realRes.Total != 45 {
		t.Fatalf("expected 100 dry and 45 real after PruneCustomRSSDryRunHistory, got dry=%d real=%d", dryRes.Total, realRes.Total)
	}

	if err := st.PruneCustomRSSHistory(ctx, task.ID, 30); err != nil {
		t.Fatalf("PruneCustomRSSHistory: %v", err)
	}
	dryRes, _ = st.ListCustomRSSHistory(ctx, task.ID, CustomRSSHistoryFilter{DryRun: &dryTrue, PageSize: 200})
	realRes, _ = st.ListCustomRSSHistory(ctx, task.ID, CustomRSSHistoryFilter{DryRun: &dryFalse, PageSize: 200})
	if dryRes.Total != 30 || realRes.Total != 30 {
		t.Fatalf("expected 30 dry and 30 real after PruneCustomRSSHistory(30), got dry=%d real=%d", dryRes.Total, realRes.Total)
	}
}


// ---------------- 6. Oracle v2.1.27 Parity Regression Tests ----------------

type fakeIDRecognizer struct {
	fuzzyCalls int
	idCalls    int
	byQuery    map[string]*RecognizedMedia
	byID       map[string]*RecognizedMedia
}

func (f *fakeIDRecognizer) RecognizeMedia(_ context.Context, title, _ string, _ int) (*RecognizedMedia, error) {
	f.fuzzyCalls++
	if r, ok := f.byQuery[strings.ToLower(strings.TrimSpace(title))]; ok {
		return r, nil
	}
	return nil, nil
}

func (f *fakeIDRecognizer) RecognizeMediaByID(_ context.Context, mediaType string, tmdbID int64) (*RecognizedMedia, error) {
	f.idCalls++
	key := fmt.Sprintf("%s:%d", strings.ToLower(mediaType), tmdbID)
	if r, ok := f.byID[key]; ok {
		return r, nil
	}
	return nil, nil
}

func TestQualityWashUnreadableSTRMSkipExistsAndClearsStalePending(t *testing.T) {
	ctx := context.Background()
	mgr, subSvc := openTestDB(t)

	var qbAdded atomic.Int32
	qbSrv := newMockQBServer(t, nil, &qbAdded)

	var currentXML atomic.Value
	rssSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/dl/") {
			_, _ = w.Write(sampleBencodeTorrent(r.URL.Path))
			return
		}
		_, _ = w.Write([]byte(currentXML.Load().(string)))
	}))
	t.Cleanup(rssSrv.Close)

	recog := &fakeRecognizer{
		byQuery: map[string]*RecognizedMedia{
			"unprobed show":  {TMDBID: 50001, MediaType: "tv", Title: "未探针剧集", Year: 2025},
			"unprobed movie": {TMDBID: 50002, MediaType: "movie", Title: "未探针电影", Year: 2025},
			"probed show":    {TMDBID: 50003, MediaType: "tv", Title: "已探针剧集", Year: 2025},
		},
	}
	libInsp := &fakeLibraryInspector{
		inv: map[string]*LibraryInventory{
			"tv:50001": {
				Exists:         true,
				Title:          "未探针剧集",
				SeasonEpisodes: map[int][]int{1: {1, 2}},
				Files: []LibraryMediaFile{
					{Path: "/nas/tv/S01E01.strm", Name: "S01E01.strm", Label: "S01E01.strm", IsSTRM: true, Season: 1, Episode: 1},
					{Path: "/nas/tv/S01E02.strm", Name: "S01E02.strm", Label: "S01E02.strm", IsSTRM: true, Season: 1, Episode: 2},
				},
			},
			"movie:50002": {
				Exists: true,
				Title:  "未探针电影",
				Files: []LibraryMediaFile{
					{Path: "/nas/movies/Unprobed.Movie.2025.strm", Name: "Unprobed.Movie.2025.strm", Label: "Unprobed.Movie.2025.strm", IsSTRM: true},
				},
			},
			"tv:50003": {
				Exists:         true,
				Title:          "已探针剧集",
				SeasonEpisodes: map[int][]int{1: {1}},
				Files: []LibraryMediaFile{
					// Probed via MediaStreams -> readable 1080p H264 baseline
					{Path: "/nas/tv/Probed.S01E01.strm", Name: "Probed.S01E01.strm", Label: "Probed.S01E01.strm 1080p H264", IsSTRM: true, Season: 1, Episode: 1},
				},
			},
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

	urlStr := rssSrv.URL + "/feed"
	useFilter := false
	pol := DefaultQualityWashPolicy()
	task, err := svc.CreateCustomRSSTask(ctx, CustomRSSTaskUpsertRequest{
		Name:      "Unreadable Baseline Parity Test",
		Mode:      CustomRSSModeQualityWash,
		RSSURLs:   &urlStr,
		UseFilter: &useFilter,
		Policy:    &pol,
	})
	if err != nil {
		t.Fatalf("CreateCustomRSSTask: %v", err)
	}

	// Seed a stale pending pool for tv:tmdb:50001:S01:E01 to verify skip_exists clears it instead of re-deferring!
	if err := svc.store.UpsertCustomRSSRecord(ctx, CustomRSSRecord{
		TaskID:              task.ID,
		MediaKey:            "tv:tmdb:50001:S01:E01",
		Title:               "未探针剧集 S01E01",
		TMDBID:              50001,
		MediaType:           "tv",
		Season:              1,
		BestPriority:        -1,
		BestUpgradePriority: -1,
		LastAction:          CustomActionDeferred,
		Pending: &PendingPool{
			SchemaVersion: PendingSchemaVersion,
			MediaKey:      "tv:tmdb:50001:S01:E01",
			State:         "waiting",
			Missed:        1,
			Candidates: []PendingCandidateSnapshot{{
				ItemKey:         "stale-ik",
				ReleaseKey:      "stale-rk",
				TorrentTitle:    "Unprobed.Show.S01E01.2160p.WEB-DL.HEVC-GrpA",
				Enclosure:       rssSrv.URL + "/dl/stale",
				UpgradePriority: 1280,
			}},
		},
	}); err != nil {
		t.Fatalf("seed stale pending: %v", err)
	}

	currentXML.Store(buildRSSXML(
		rssItemXML("Unprobed.Show.S01E01.2160p.WEB-DL.HEVC-GrpA", "", rssSrv.URL+"/dl/u-s1e1", 4<<30, "g-u1"),
		rssItemXML("Unprobed.Show.S01.2160p.WEB-DL.HEVC-GrpA", "", rssSrv.URL+"/dl/u-s1all", 20<<30, "g-u-all"),
		rssItemXML("Unprobed.Movie.2025.2160p.WEB-DL.HEVC-GrpA", "", rssSrv.URL+"/dl/u-mv", 15<<30, "g-u-mv"),
		rssItemXML("Probed.Show.S01E01.2160p.NF.WEB-DL.DoVi.HEVC-GrpA", "", rssSrv.URL+"/dl/p-s1e1-1", 5<<30, "g-p1"),
		rssItemXML("Probed.Show.S01E01.2160p.NF.WEB-DL.DoVi.HDR10.HEVC-NTb", "", rssSrv.URL+"/dl/p-s1e1-2", 6<<30, "g-p2"),
	))

	dryFalse := false
	res, err := svc.RunCustomRSSTask(ctx, task.ID, CustomRSSRunRequest{DryRun: &dryFalse})
	if err != nil {
		t.Fatalf("RunCustomRSSTask: %v", err)
	}

	byKey := make(map[string]CustomRSSDecision)
	for _, d := range res.Decisions {
		byKey[d.MediaKey] = d
	}

	for _, key := range []string{"tv:tmdb:50001:S01:E01", "tv:tmdb:50001:S01:ALL", "movie:tmdb:50002:4k"} {
		d, ok := byKey[key]
		if !ok {
			t.Fatalf("expected decision for %s, got decisions=%+v", key, res.Decisions)
		}
		if d.Action != CustomActionSkipExists {
			t.Errorf("expected %s to hit skip_exists (not deferred/download), got action=%q msg=%q", key, d.Action, d.Message)
		}
	}

	// Probed TV .strm (1080p H264) MUST still be upgraded to 2160p DoVi!
	if d, ok := byKey["tv:tmdb:50003:S01:E01"]; !ok || d.Action != CustomActionUpgrade || !d.Downloaded {
		t.Errorf("expected probed TV .strm to upgrade and download, got %+v", d)
	}
	if qbAdded.Load() != 1 {
		t.Errorf("expected exactly 1 download (probed show upgrade only), got %d", qbAdded.Load())
	}

	// Verify stale pending pool was cleared on tv:tmdb:50001:S01:E01
	recs, err := svc.store.LoadAllCustomRSSRecordsMap(ctx, task.ID)
	if err != nil {
		t.Fatalf("LoadAllCustomRSSRecordsMap: %v", err)
	}
	if rec := recs["tv:tmdb:50001:S01:E01"]; rec.Pending != nil {
		t.Errorf("expected stale pending pool to be cleared on skip_exists, got %+v", rec.Pending)
	}
}

func TestQualityWashExplicitTMDBIDFromDescription(t *testing.T) {
	// 1) Unit check ParseReleaseMeta extracts both tv and movie explicit TMDB URLs
	mTV := ParseReleaseMeta("The.Leopard.2025.S01E01.2160p.NF.WEB-DL.HEVC-GrpA", "豹 https://www.themoviedb.org/tv/255661")
	if mTV.ExplicitTMDBID != 255661 || mTV.ExplicitMediaType != "tv" || mTV.MediaType != "tv" {
		t.Fatalf("expected explicit tv/255661, got %+v", mTV)
	}
	mMV := ParseReleaseMeta("Some.Title.2025.2160p.WEB-DL.HEVC", "详情：https://themoviedb.org/movie/987654?language=zh-CN")
	if mMV.ExplicitTMDBID != 987654 || mMV.ExplicitMediaType != "movie" || mMV.MediaType != "movie" {
		t.Fatalf("expected explicit movie/987654, got %+v", mMV)
	}

	ctx := context.Background()
	mgr, subSvc := openTestDB(t)

	rssSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(buildRSSXML(
			rssItemXML(
				"The.Leopard.2025.S01E01.2160p.NF.WEB-DL.HEVC-GrpA",
				"豹 2025 https://www.themoviedb.org/tv/255661",
				"http://"+r.Host+"/dl/leopard-s1e1",
				5<<30,
				"guid-leopard-1",
			),
			rssItemXML(
				"Signal.2026.S02E01.2160p.WEB-DL.HEVC-GrpB",
				"信号 第二季 https://www.themoviedb.org/tv/65733",
				"http://"+r.Host+"/dl/signal-s2e1",
				4<<30,
				"guid-signal-1",
			),
		)))
	}))
	t.Cleanup(rssSrv.Close)

	// Case A: fuzzy-only recognizer that would return WRONG IDs (30014 / 321931) if ever called!
	fuzzyWrong := &fakeRecognizer{
		byQuery: map[string]*RecognizedMedia{
			"the leopard": {TMDBID: 30014, MediaType: "movie", Title: "旧版豹", Year: 1980},
			"signal":      {TMDBID: 321931, MediaType: "tv", Title: "同名错剧", Year: 2026},
		},
	}
	svcA := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer, []byte("test-secret-key-32-bytes-long!!!")),
		WithSubscriptionService(subSvc),
		WithMediaRecognizer(fuzzyWrong),
	)
	_ = svcA.EnsureSchema(ctx)
	urlStr := rssSrv.URL + "/feed"
	useFilter := false
	pol := DefaultQualityWashPolicy()
	pol.PriorSeasonGate = false
	taskA, err := svcA.CreateCustomRSSTask(ctx, CustomRSSTaskUpsertRequest{
		Name: "Explicit TMDB Lock A", Mode: CustomRSSModeQualityWash, RSSURLs: &urlStr, UseFilter: &useFilter, Policy: &pol,
	})
	if err != nil {
		t.Fatalf("CreateCustomRSSTask A: %v", err)
	}
	dryTrue := true
	resA, err := svcA.RunCustomRSSTask(ctx, taskA.ID, CustomRSSRunRequest{DryRun: &dryTrue})
	if err != nil {
		t.Fatalf("RunCustomRSSTask A: %v", err)
	}
	keysA := map[string]bool{}
	for _, d := range resA.Decisions {
		keysA[d.MediaKey] = true
	}
	if !keysA["tv:tmdb:255661:S01:E01"] || !keysA["tv:tmdb:65733:S02:E01"] {
		t.Fatalf("expected locked explicit TMDB keys without fuzzy overwrite, got %+v", resA.Decisions)
	}

	// Case B: MediaIDRecognizer resolves localized title/year via RecognizeMediaByID without fuzzy call
	idRec := &fakeIDRecognizer{
		byQuery: map[string]*RecognizedMedia{
			"the leopard": {TMDBID: 30014, MediaType: "movie", Title: "错片", Year: 1980},
		},
		byID: map[string]*RecognizedMedia{
			"tv:255661": {TMDBID: 255661, MediaType: "tv", Title: "豹", Year: 2025},
			"tv:65733":  {TMDBID: 65733, MediaType: "tv", Title: "信号", Year: 2016},
		},
	}
	svcB := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer, []byte("test-secret-key-32-bytes-long!!!")),
		WithSubscriptionService(subSvc),
		WithMediaRecognizer(idRec),
	)
	resB, err := svcB.RunCustomRSSTask(ctx, taskA.ID, CustomRSSRunRequest{DryRun: &dryTrue})
	if err != nil {
		t.Fatalf("RunCustomRSSTask B: %v", err)
	}
	if idRec.fuzzyCalls != 0 {
		t.Errorf("expected 0 fuzzy RecognizeMedia calls when explicit TMDB URL present, got %d", idRec.fuzzyCalls)
	}
	if idRec.idCalls != 2 {
		t.Errorf("expected 2 RecognizeMediaByID calls, got %d", idRec.idCalls)
	}
	foundLeopard := false
	for _, d := range resB.Decisions {
		if d.MediaKey == "tv:tmdb:255661:S01:E01" && strings.Contains(d.Title, "豹 (2025)") {
			foundLeopard = true
		}
	}
	if !foundLeopard {
		t.Errorf("expected localized title '豹 (2025)' for tv:tmdb:255661:S01:E01, got %+v", resB.Decisions)
	}
}

func TestMPImportedPendingReleaseKeyNormalizationAndRuntimeFallback(t *testing.T) {
	ctx := context.Background()
	mgr, subSvc := openTestDB(t)

	var qbAdded atomic.Int32
	qbSrv := newMockQBServer(t, nil, &qbAdded)

	const torrentTitle = "Legacy.MP.Show.2025.S01E01.2160p.WEB-DL.HEVC-GrpX"
	const sizeBytes int64 = 5 << 30
	rssSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/dl/") {
			_, _ = w.Write(sampleBencodeTorrent(r.URL.Path))
			return
		}
		_, _ = w.Write([]byte(buildRSSXML(
			rssItemXML(torrentTitle, "https://www.themoviedb.org/tv/346235", "http://"+r.Host+"/dl/mp346235?passkey=ROTATED", sizeBytes, "guid-346235-rot"),
		)))
	}))
	t.Cleanup(rssSrv.Close)

	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer, []byte("test-secret-key-32-bytes-long!!!")),
		WithSubscriptionService(subSvc),
		WithDownloadClientProvider(&staticClientsProvider{
			clients: []DownloadClientInfo{{ID: 1, Name: "qb", ClientType: "qbittorrent", BaseURL: qbSrv.URL, Enabled: true, IsDefault: true}},
		}),
	)
	_ = svc.EnsureSchema(ctx)

	urlStr := rssSrv.URL + "/feed"
	useFilter := false
	pol := DefaultQualityWashPolicy()
	task, err := svc.CreateCustomRSSTask(ctx, CustomRSSTaskUpsertRequest{
		Name: "MP Pending ReleaseKey Parity", Mode: CustomRSSModeQualityWash, RSSURLs: &urlStr, UseFilter: &useFilter, Policy: &pol,
	})
	if err != nil {
		t.Fatalf("CreateCustomRSSTask: %v", err)
	}

	// Part A: ImportCustomRSSMPState normalizes ReleaseKey, ItemKey, InitialReleaseKey, and merges SeenItemKeys
	impPayload := CustomRSSImportMPStateRequest{
		Records: map[string]json.RawMessage{
			"电视剧:346235:S01:E01": json.RawMessage(fmt.Sprintf(`{
				"media_key": "电视剧:346235:S01:E01",
				"title": "Legacy MP Show S01E01",
				"type": "电视剧",
				"tmdbid": 346235,
				"last_action": "deferred",
				"pending": {
					"schema_version": 2,
					"state": "waiting",
					"missed": 0,
					"initial_release_key": "old-mp-legacy-rk-hash",
					"seen_item_keys": ["old-seen-key"],
					"candidates": [{
						"item_key": "old-mp-legacy-ik-hash",
						"release_key": "old-mp-legacy-rk-hash",
						"torrent_title": %q,
						"enclosure": "https://pt.example.com/dl/346235?passkey=OLD",
						"link": "https://pt.example.com/details?id=346235",
						"size": %d,
						"upgrade_priority": 1280
					}]
				}
			}`, torrentTitle, sizeBytes)),
		},
	}
	impRes, err := svc.ImportCustomRSSMPState(ctx, task.ID, impPayload)
	if err != nil {
		t.Fatalf("ImportCustomRSSMPState: %v", err)
	}
	if impRes.RecordsImported != 1 {
		t.Fatalf("expected 1 imported record, got %+v", impRes)
	}

	expectedRK := ComputeReleaseKey(torrentTitle, sizeBytes, "https://pt.example.com/dl/346235?passkey=OLD", "https://pt.example.com/details?id=346235")
	expectedIK := computeItemKey(torrentTitle, "https://pt.example.com/dl/346235?passkey=OLD", "https://pt.example.com/details?id=346235")

	recs, err := svc.store.LoadAllCustomRSSRecordsMap(ctx, task.ID)
	if err != nil {
		t.Fatalf("LoadAllCustomRSSRecordsMap: %v", err)
	}
	impRec := recs["tv:tmdb:346235:S01:E01"]
	if impRec.Pending == nil || len(impRec.Pending.Candidates) != 1 {
		t.Fatalf("expected normalized pending pool, got %+v", impRec.Pending)
	}
	if impRec.Pending.Candidates[0].ReleaseKey != expectedRK {
		t.Errorf("expected normalized ReleaseKey %q, got %q", expectedRK, impRec.Pending.Candidates[0].ReleaseKey)
	}
	if impRec.Pending.Candidates[0].ItemKey != expectedIK {
		t.Errorf("expected normalized ItemKey %q, got %q", expectedIK, impRec.Pending.Candidates[0].ItemKey)
	}
	if impRec.Pending.InitialReleaseKey != expectedRK {
		t.Errorf("expected InitialReleaseKey %q, got %q", expectedRK, impRec.Pending.InitialReleaseKey)
	}
	hasOldIK, hasNewIK := false, false
	for _, k := range impRec.Pending.SeenItemKeys {
		if k == "old-mp-legacy-ik-hash" {
			hasOldIK = true
		}
		if k == expectedIK {
			hasNewIK = true
		}
	}
	if !hasOldIK || !hasNewIK {
		t.Errorf("expected SeenItemKeys to preserve old and new item_key, got %v", impRec.Pending.SeenItemKeys)
	}

	// Re-import must remain idempotent
	impRes2, err := svc.ImportCustomRSSMPState(ctx, task.ID, impPayload)
	if err != nil || impRes2.RecordsImported != 0 || impRes2.RecordsSkipped != 1 {
		t.Fatalf("expected idempotent re-import (0 imported, 1 skipped), got %+v err=%v", impRes2, err)
	}

	// Part B: Runtime fallback on already-persisted legacy DB row (un-normalized MP hash in Oracle DB!)
	if err := svc.store.UpsertCustomRSSRecord(ctx, CustomRSSRecord{
		TaskID:              task.ID,
		MediaKey:            "tv:tmdb:346235:S01:E01",
		Title:               "Legacy MP Show S01E01",
		TMDBID:              346235,
		MediaType:           "tv",
		Season:              1,
		BestPriority:        -1,
		BestUpgradePriority: -1,
		LastAction:          CustomActionDeferred,
		Pending: &PendingPool{
			SchemaVersion:     PendingSchemaVersion,
			MediaKey:          "tv:tmdb:346235:S01:E01",
			State:             "waiting",
			Missed:            0,
			InitialReleaseKey: "oracle-unnormalized-mp-hash",
			Candidates: []PendingCandidateSnapshot{{
				ItemKey:         "oracle-ik",
				ReleaseKey:      "oracle-unnormalized-mp-hash",
				TorrentTitle:    torrentTitle,
				Enclosure:       rssSrv.URL + "/dl/mp346235?passkey=OLD",
				SizeBytes:       sizeBytes,
				UpgradePriority: 1280,
			}},
		},
	}); err != nil {
		t.Fatalf("seed legacy oracle pending record: %v", err)
	}

	// Round 2: Same release hits again -> MUST be treated as repeatsPendingRel (missed=1, still waiting, 0 downloads!)
	dryFalse := false
	r2, err := svc.RunCustomRSSTask(ctx, task.ID, CustomRSSRunRequest{DryRun: &dryFalse})
	if err != nil {
		t.Fatalf("Round 2 failed: %v", err)
	}
	if r2.DownloadedCount != 0 || r2.DeferredCount != 1 || qbAdded.Load() != 0 {
		t.Fatalf("Round 2 expected 1 deferred and 0 downloaded (NOT premature 2-release trigger), got %+v (qb=%d)", r2, qbAdded.Load())
	}
	recsAfterR2, _ := svc.store.LoadAllCustomRSSRecordsMap(ctx, task.ID)
	p2 := recsAfterR2["tv:tmdb:346235:S01:E01"].Pending
	if p2 == nil || len(p2.Candidates) != 1 || p2.State != "waiting" || p2.Missed != 1 {
		t.Fatalf("Round 2 expected single merged candidate in waiting state with missed=1, got %+v", p2)
	}

	// Round 3: Same release hits a 3rd time -> triggers 3rd-round fallback download!
	r3, err := svc.RunCustomRSSTask(ctx, task.ID, CustomRSSRunRequest{DryRun: &dryFalse})
	if err != nil {
		t.Fatalf("Round 3 failed: %v", err)
	}
	if r3.DownloadedCount != 1 || qbAdded.Load() != 1 {
		t.Fatalf("Round 3 expected 3rd-round fallback download (1), got %+v (qb=%d)", r3, qbAdded.Load())
	}
}

func TestMovieDualVersionNoResolutionWithQualityTagMarksExists(t *testing.T) {
	ctx := context.Background()
	pol := DefaultQualityWashPolicy()
	pol.MovieDualVersion = true

	libInsp := &fakeLibraryInspector{
		inv: map[string]*LibraryInventory{
			"movie:71001": {
				Exists: true,
				Title:  "Movie 2025",
				Files: []LibraryMediaFile{
					{Path: "/nas/movies/Movie.2025.REMUX.strm", Name: "Movie.2025.REMUX.strm", Label: "Movie.2025.REMUX.strm", IsSTRM: true},
				},
			},
			"movie:71002": {
				Exists: true,
				Title:  "Movie 1080p",
				Files: []LibraryMediaFile{
					{Path: "/nas/movies/Movie.2025.1080p.WEB-DL.mkv", Name: "Movie.2025.1080p.WEB-DL.mkv", Label: "Movie.2025.1080p.WEB-DL.mkv", SizeBytes: 10 << 30},
				},
			},
			"movie:71003": {
				Exists: true,
				Title:  "Movie 720p",
				Files: []LibraryMediaFile{
					{Path: "/nas/movies/Movie.2025.720p.WEB-DL.mkv", Name: "Movie.2025.720p.WEB-DL.mkv", Label: "Movie.2025.720p.WEB-DL.mkv", SizeBytes: 4 << 30},
				},
			},
		},
	}

	svc := NewService(WithLibraryBaselineInspector(libInsp))

	// No resolution but REMUX present -> must mark Exists=true with nil quality baseline (skip_exists)
	stRemux := svc.inspectLibraryState(ctx, "movie", 71001, 0, nil, "4k", pol, nil, false, map[string]*LibraryInventory{}, map[string]*libraryState{}, "movie:tmdb:71001:4k")
	if !stRemux.Exists {
		t.Fatalf("expected st.Exists=true for Movie.2025.REMUX.strm in 4k slot, got %+v", stRemux)
	}
	if stRemux.BestProfile != nil || stRemux.UpgradePriority != nil || stRemux.Priority != nil {
		t.Fatalf("expected nil quality baseline for resolution-less REMUX movie, got %+v", stRemux)
	}

	// Known 1080p in library -> dual-slot 4k must stay Exists=false so independent 4K download is allowed
	st1080 := svc.inspectLibraryState(ctx, "movie", 71002, 0, nil, "4k", pol, nil, false, map[string]*LibraryInventory{}, map[string]*libraryState{}, "movie:tmdb:71002:4k")
	if st1080.Exists {
		t.Fatalf("expected st.Exists=false for 4k slot when only 1080p exists in dual-version mode, got %+v", st1080)
	}

	// Known 720p in library -> 1080p slot must stay Exists=false so normal upgrade is allowed
	st720 := svc.inspectLibraryState(ctx, "movie", 71003, 0, nil, "1080p", pol, nil, false, map[string]*LibraryInventory{}, map[string]*libraryState{}, "movie:tmdb:71003:1080p")
	if st720.Exists {
		t.Fatalf("expected st.Exists=false for 1080p slot when only 720p exists, got %+v", st720)
	}
}

func TestPendingPoolDedupStateFirstSeenAndInitialReleaseKey(t *testing.T) {
	const dupTitle = "Dedup.Show.2025.S01E01.2160p.WEB-DL.HEVC-GrpA"
	const otherTitle = "Dedup.Show.2025.S01E01.2160p.WEB-DL.HEVC-GrpB"
	const sizeA int64 = 5 << 30
	const sizeB int64 = 6 << 30
	const tEarly = "2026-01-01T00:00:00Z"
	const tLate = "2026-01-02T00:00:00Z"

	t.Run("normalizeImportedPendingPool resets ready on dedup collapse and keeps earliest FirstSeen", func(t *testing.T) {
		pool := &PendingPool{
			SchemaVersion:     PendingSchemaVersion,
			MediaKey:          "tv:tmdb:81001:S01:E01",
			State:             "ready",
			InitialReleaseKey: "legacy-rk-2",
			Candidates: []PendingCandidateSnapshot{
				{
					ItemKey:         "ik-1",
					ReleaseKey:      "legacy-rk-1",
					TorrentTitle:    dupTitle,
					Enclosure:       "https://pt.example.com/dl/1?passkey=A",
					SizeBytes:       sizeA,
					UpgradePriority: 2000,
					FirstSeen:       tLate,
				},
				{
					ItemKey:         "ik-2",
					ReleaseKey:      "legacy-rk-2",
					TorrentTitle:    dupTitle,
					Enclosure:       "https://pt.example.com/dl/1?passkey=B",
					SizeBytes:       sizeA,
					UpgradePriority: 1000,
					FirstSeen:       tEarly,
				},
			},
		}

		got := normalizeImportedPendingPool(pool, pool.MediaKey, DefaultPendingMaxItemKeys)
		if got == nil || len(got.Candidates) != 1 {
			t.Fatalf("expected 1 deduplicated candidate, got %+v", got)
		}
		if got.State != "waiting" {
			t.Errorf("expected State reset to waiting after collapsing >=2 candidates to 1, got %q", got.State)
		}
		if got.Candidates[0].UpgradePriority != 2000 {
			t.Errorf("expected higher-ranked candidate (UpgradePriority=2000) to win, got %+v", got.Candidates[0])
		}
		if got.Candidates[0].FirstSeen != tEarly {
			t.Errorf("expected earliest FirstSeen=%q preserved when higher-ranked prev had later FirstSeen, got %q", tEarly, got.Candidates[0].FirstSeen)
		}
	})

	t.Run("normalizeImportedPendingPool maps InitialReleaseKey to matching non-first candidate and falls back when unmapped", func(t *testing.T) {
		pool := &PendingPool{
			SchemaVersion:     PendingSchemaVersion,
			MediaKey:          "tv:tmdb:81002:S01:E01",
			State:             "ready",
			InitialReleaseKey: "legacy-rk-second",
			Candidates: []PendingCandidateSnapshot{
				{
					ItemKey:      "ik-first",
					ReleaseKey:   "legacy-rk-first",
					TorrentTitle: dupTitle,
					Enclosure:    "https://pt.example.com/dl/first",
					SizeBytes:    sizeA,
				},
				{
					ItemKey:      "ik-second",
					ReleaseKey:   "legacy-rk-second",
					TorrentTitle: otherTitle,
					Enclosure:    "https://pt.example.com/dl/second",
					SizeBytes:    sizeB,
				},
			},
		}

		got := normalizeImportedPendingPool(pool, pool.MediaKey, DefaultPendingMaxItemKeys)
		wantSecondRK := ComputeReleaseKey(otherTitle, sizeB, "https://pt.example.com/dl/second", "")
		if got == nil || len(got.Candidates) != 2 {
			t.Fatalf("expected 2 distinct candidates, got %+v", got)
		}
		if got.InitialReleaseKey != wantSecondRK {
			t.Errorf("expected InitialReleaseKey mapped to second candidate %q, got %q", wantSecondRK, got.InitialReleaseKey)
		}

		// Unmapped InitialReleaseKey falls back to Candidates[0].ReleaseKey
		poolUnmapped := *pool
		poolUnmapped.InitialReleaseKey = "legacy-rk-missing"
		gotFallback := normalizeImportedPendingPool(&poolUnmapped, pool.MediaKey, DefaultPendingMaxItemKeys)
		wantFirstRK := ComputeReleaseKey(dupTitle, sizeA, "https://pt.example.com/dl/first", "")
		if gotFallback.InitialReleaseKey != wantFirstRK {
			t.Errorf("expected unmapped InitialReleaseKey fallback to first candidate %q, got %q", wantFirstRK, gotFallback.InitialReleaseKey)
		}
	})

	t.Run("mergePendingPool resets ready on dedup collapse, preserves earliest FirstSeen, and keeps single-candidate ready retry", func(t *testing.T) {
		svc := NewService()
		pol := DefaultQualityWashPolicy()

		// (a) + (b): existing has State=ready with 2 duplicate candidates (higher rank has later FirstSeen) -> collapses to 1, resets to waiting, keeps earlier FirstSeen
		existingDup := &PendingPool{
			SchemaVersion: PendingSchemaVersion,
			MediaKey:      "tv:tmdb:81003:S01:E01",
			State:         "ready",
			Candidates: []PendingCandidateSnapshot{
				{
					ItemKey:         "ik-a",
					ReleaseKey:      "old-rk-a",
					TorrentTitle:    dupTitle,
					Enclosure:       "https://pt.example.com/dl/a",
					SizeBytes:       sizeA,
					UpgradePriority: 2000,
					FirstSeen:       tLate,
				},
				{
					ItemKey:         "ik-b",
					ReleaseKey:      "old-rk-b",
					TorrentTitle:    dupTitle,
					Enclosure:       "https://pt.example.com/dl/b",
					SizeBytes:       sizeA,
					UpgradePriority: 1000,
					FirstSeen:       tEarly,
				},
			},
		}
		mergedDup := svc.mergePendingPool(existingDup, nil, existingDup.MediaKey, pol)
		if len(mergedDup.Candidates) != 1 {
			t.Fatalf("expected 1 merged candidate, got %+v", mergedDup.Candidates)
		}
		if mergedDup.State != "waiting" {
			t.Errorf("expected mergePendingPool to reset State to waiting after >=2 collapsed to 1, got %q", mergedDup.State)
		}
		if mergedDup.Candidates[0].UpgradePriority != 2000 {
			t.Errorf("expected higher-ranked candidate (UpgradePriority=2000) to win, got %+v", mergedDup.Candidates[0])
		}
		if mergedDup.Candidates[0].FirstSeen != tEarly {
			t.Errorf("expected earliest FirstSeen=%q preserved in mergePendingPool, got %q", tEarly, mergedDup.Candidates[0].FirstSeen)
		}

		// Download failure retry preservation: len(existing.Candidates)==1 && existing.State=="ready" MUST stay "ready"
		existingRetry := &PendingPool{
			SchemaVersion: PendingSchemaVersion,
			MediaKey:      "tv:tmdb:81004:S01:E01",
			State:         "ready",
			Candidates: []PendingCandidateSnapshot{
				{
					ItemKey:         "ik-retry",
					ReleaseKey:      ComputeReleaseKey(dupTitle, sizeA, "https://pt.example.com/dl/retry", ""),
					TorrentTitle:    dupTitle,
					Enclosure:       "https://pt.example.com/dl/retry",
					SizeBytes:       sizeA,
					UpgradePriority: 1500,
					FirstSeen:       tEarly,
				},
			},
		}
		mergedRetry := svc.mergePendingPool(existingRetry, nil, existingRetry.MediaKey, pol)
		if len(mergedRetry.Candidates) != 1 || mergedRetry.State != "ready" {
			t.Errorf("expected single-candidate ready pool (download retry) to preserve State=ready, got len=%d state=%q", len(mergedRetry.Candidates), mergedRetry.State)
		}
	})
}

// ---------------- 11. v2.1.29 Regression Tests: HTML TMDB Link & Unknown-Source Lateral Wash ----------------

func TestParseFeedXMLPreservesHTMLTMDBLinkAndStripsQuery(t *testing.T) {
	t.Run("short HTML description with query params and extra path", func(t *testing.T) {
		desc := `<p><a href="https://www.themoviedb.org/tv/225399/season/1?language=zh-CN&amp;api_key=secret">TMDB</a> · 豹 The Leopard (2025)</p>`
		xmlPayload := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?><rss version="2.0"><channel><item><title>The.Leopard.2025.S01E01.2160p.NF.WEB-DL.H265-ADWeb</title><description><![CDATA[%s]]></description><enclosure url="https://pt.example.com/dl/1" length="4294967296" type="application/x-bittorrent"/><guid>g-leopard-short</guid></item></channel></rss>`, desc)

		items, err := ParseFeedXML([]byte(xmlPayload), PTSite{Name: "test-site"})
		if err != nil {
			t.Fatalf("ParseFeedXML failed: %v", err)
		}
		if len(items) != 1 {
			t.Fatalf("expected 1 item, got %d", len(items))
		}
		sub := items[0].Subtitle
		wantURL := "https://www.themoviedb.org/tv/225399"
		if !strings.Contains(sub, wantURL) {
			t.Fatalf("expected Subtitle to contain canonical TMDB URL %q, got %q", wantURL, sub)
		}
		for _, forbidden := range []string{"language=zh-CN", "api_key=secret", "/season/1"} {
			if strings.Contains(sub, forbidden) {
				t.Errorf("expected Subtitle not to leak %q, got %q", forbidden, sub)
			}
		}
		if rc := utf8.RuneCountInString(sub); rc > 400 {
			t.Errorf("expected Subtitle <= 400 runes, got %d", rc)
		}

		meta := ParseReleaseMeta(items[0].Title, sub)
		if meta.ExplicitTMDBID != 225399 || meta.ExplicitMediaType != "tv" {
			t.Fatalf("expected ParseReleaseMeta to lock tv/225399, got id=%d type=%q", meta.ExplicitTMDBID, meta.ExplicitMediaType)
		}
	})

	t.Run("long HTML description exceeding 400 runes preserves intact canonical TMDB URL", func(t *testing.T) {
		longIntro := strings.Repeat("这是一段很长的剧集简介正文内容，用于验证超过四百字符时不会把显式链接截断。", 15)
		desc := fmt.Sprintf(`<p><a href="https://www.themoviedb.org/TV/225399?utm_source=pt">TMDB</a> · %s</p>`, longIntro)
		xmlPayload := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?><rss version="2.0"><channel><item><title>The.Leopard.2025.S01E02.2160p.NF.WEB-DL.H265-ADWeb</title><description><![CDATA[%s]]></description><enclosure url="https://pt.example.com/dl/2" length="4294967296" type="application/x-bittorrent"/><guid>g-leopard-long</guid></item></channel></rss>`, desc)

		items, err := ParseFeedXML([]byte(xmlPayload), PTSite{Name: "test-site"})
		if err != nil {
			t.Fatalf("ParseFeedXML failed: %v", err)
		}
		if len(items) != 1 {
			t.Fatalf("expected 1 item, got %d", len(items))
		}
		sub := items[0].Subtitle
		wantURL := "https://www.themoviedb.org/tv/225399"
		if !strings.HasSuffix(sub, wantURL) {
			t.Fatalf("expected long Subtitle to end with canonical TMDB URL %q, got %q", wantURL, sub)
		}
		if strings.Contains(sub, "utm_source") {
			t.Errorf("expected no query leak in long Subtitle, got %q", sub)
		}
		if rc := utf8.RuneCountInString(sub); rc > 400 {
			t.Errorf("expected long Subtitle <= 400 runes, got %d", rc)
		}

		meta := ParseReleaseMeta(items[0].Title, sub)
		if meta.ExplicitTMDBID != 225399 || meta.ExplicitMediaType != "tv" {
			t.Fatalf("expected ParseReleaseMeta to lock tv/225399 on long description, got id=%d type=%q", meta.ExplicitTMDBID, meta.ExplicitMediaType)
		}
	})
}

func TestAnalyzeQualityWebGroupRecognitionAndUnknownSourceLateralWash(t *testing.T) {
	// 1) Common WEB groups / streaming platform tags recognized as webdl (SourceRank == 4)
	webCases := []string{
		"Running Man - S01E687 - 1080p.H264.AAC.friDay@UBWEB.mkv",
		"Show.S01E01.1080p.H264.AAC-HHWEB.mkv",
		"Show.S01E01.1080p.H264.AAC-PTerWEB.mkv",
		"Show.S01E01.1080p.H264.AAC-ADWeb.mkv",
		"Show.S01E01.1080p.H264.AAC-HDSWEB.mkv",
		"Show.S01E01.1080p.H264.AAC-HDHWEB.mkv",
		"Show.S01E01.1080p.H264.AAC-FROGWeb.mkv",
		"Show.S01E01.1080p.H264.AAC-MWeb.mkv",
		"Show.S01E01.1080p.Viu.H264.AAC.mkv",
		"Show.S01E01.1080p.KKTV.H264.AAC.mkv",
		"Show.S01E01.1080p.MyVideo.H264.AAC.mkv",
		"Show.S01E01.1080p.LineTV.H264.AAC.mkv",
		"Show.S01E01.1080p.B-Global.H264.AAC.mkv",
	}
	for _, title := range webCases {
		q := AnalyzeQuality(title, 0)
		if q.SourceTier != "webdl" || q.SourceRank != 4 {
			t.Errorf("AnalyzeQuality(%q): expected SourceTier=webdl SourceRank=4, got tier=%q rank=%d", title, q.SourceTier, q.SourceRank)
		}
	}

	// 2) Unknown-source lateral wash block & legitimate upgrade allowlist
	pol := DefaultQualityWashPolicy()
	base1080 := AnalyzeQuality("飞出个未来 - S07E01 - 1080p.H264.DDP 5.1.mkv", 0)
	if base1080.ResolutionTier != 3 || base1080.SourceRank != 0 {
		t.Fatalf("expected 1080p unknown-source baseline, got res=%d src=%d", base1080.ResolutionTier, base1080.SourceRank)
	}

	const wantBlockMsg = "不符合洗版策略：同分辨率库内来源未知，非更高分辨率/HDR或BluRay/REMUX不重复洗版"

	// Blocked: same-resolution 1080p WEB-DL SDR
	candWeb1080 := AnalyzeQuality("Futurama.S07E01.1080p.DSNP.WEB-DL.H264.AAC-ADWeb", 0)
	if reason := WashPolicyBlockReason(pol, candWeb1080, candWeb1080.Score, &base1080, false, base1080.Score); reason != wantBlockMsg {
		t.Errorf("expected lateral 1080p WEB-DL blocked with %q, got %q", wantBlockMsg, reason)
	}

	// Allowed: higher resolution (2160p WEB-DL)
	candWeb2160 := AnalyzeQuality("Futurama.S07E01.2160p.DSNP.WEB-DL.H265.AAC-ADWeb", 0)
	if reason := WashPolicyBlockReason(pol, candWeb2160, candWeb2160.Score, &base1080, false, base1080.Score); reason != "" {
		t.Errorf("expected 1080p(unknown) -> 2160p WEB-DL allowed, got blocked: %q", reason)
	}

	// Allowed: same-resolution BluRay (SourceRank == 5)
	candBluRay1080 := AnalyzeQuality("Futurama.S07E01.1080p.BluRay.x264.DTS-CHD", 0)
	if reason := WashPolicyBlockReason(pol, candBluRay1080, candBluRay1080.Score, &base1080, false, base1080.Score); reason != "" {
		t.Errorf("expected 1080p(unknown) -> 1080p BluRay allowed, got blocked: %q", reason)
	}

	// Allowed: same-resolution REMUX (SourceRank == 6)
	candRemux1080 := AnalyzeQuality("Futurama.S07E01.1080p.BluRay.REMUX.AVC.DTS-HD.MA.5.1-FraMeSToR", 0)
	if reason := WashPolicyBlockReason(pol, candRemux1080, candRemux1080.Score, &base1080, false, base1080.Score); reason != "" {
		t.Errorf("expected 1080p(unknown) -> 1080p REMUX allowed, got blocked: %q", reason)
	}

	// Allowed: same-resolution HDR10 and DoVi upgrades
	candHDR10 := AnalyzeQuality("Futurama.S07E01.1080p.DSNP.WEB-DL.HDR10.H265.DDP5.1-ADWeb", 0)
	if reason := WashPolicyBlockReason(pol, candHDR10, candHDR10.Score, &base1080, false, base1080.Score); reason != "" {
		t.Errorf("expected 1080p(unknown) -> 1080p HDR10 allowed, got blocked: %q", reason)
	}
	candDoVi := AnalyzeQuality("Futurama.S07E01.1080p.DSNP.WEB-DL.DoVi.H265.DDP5.1-ADWeb", 0)
	if reason := WashPolicyBlockReason(pol, candDoVi, candDoVi.Score, &base1080, false, base1080.Score); reason != "" {
		t.Errorf("expected 1080p(unknown) -> 1080p DoVi allowed, got blocked: %q", reason)
	}

	// Allowed: 2160p SDR (unknown) -> 2160p HDR10 / DoVi
	base2160SDR := AnalyzeQuality("Movie.2025.2160p.H265.DDP5.1.mkv", 0)
	if base2160SDR.ResolutionTier != 4 || base2160SDR.SourceRank != 0 || base2160SDR.HDRTier != 0 {
		t.Fatalf("expected 2160p SDR unknown baseline, got %+v", base2160SDR)
	}
	cand2160HDR := AnalyzeQuality("Movie.2025.2160p.NF.WEB-DL.HDR10.H265-ADWeb", 0)
	if reason := WashPolicyBlockReason(pol, cand2160HDR, cand2160HDR.Score, &base2160SDR, false, base2160SDR.Score); reason != "" {
		t.Errorf("expected 2160p SDR(unknown) -> 2160p HDR10 allowed, got blocked: %q", reason)
	}
	cand2160DV := AnalyzeQuality("Movie.2025.2160p.NF.WEB-DL.DoVi.H265-ADWeb", 0)
	if reason := WashPolicyBlockReason(pol, cand2160DV, cand2160DV.Score, &base2160SDR, false, base2160SDR.Score); reason != "" {
		t.Errorf("expected 2160p SDR(unknown) -> 2160p DoVi allowed, got blocked: %q", reason)
	}

	// Allowed: 720p (unknown) -> 1080p WEB-DL
	base720 := AnalyzeQuality("Show - S01E01 - 720p.H264.AAC.mkv", 0)
	if base720.ResolutionTier != 2 || base720.SourceRank != 0 {
		t.Fatalf("expected 720p unknown baseline, got %+v", base720)
	}
	if reason := WashPolicyBlockReason(pol, candWeb1080, candWeb1080.Score, &base720, false, base720.Score); reason != "" {
		t.Errorf("expected 720p(unknown) -> 1080p WEB-DL allowed, got blocked: %q", reason)
	}
}

func TestCustomRSS_QB53JSONAnd409DuplicateStopRetryLoop(t *testing.T) {
	ctx := context.Background()
	mgr, subSvc := openTestDB(t)

	bodyTorrent := sampleBencodeTorrent("The.Body.2012")
	bodyHash := ExtractTorrentInfoHash(bodyTorrent)
	stoneTorrent := sampleBencodeTorrent("Dr.STONE.S04E01")
	stoneHash := ExtractTorrentInfoHash(stoneTorrent)

	var qbAddCalls atomic.Int32
	var qbMode atomic.Value
	qbMode.Store("json_ok")

	qbSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/auth/login":
			http.SetCookie(w, &http.Cookie{Name: "QBT_SID", Value: "sid-v53", Path: "/"})
			w.WriteHeader(http.StatusNoContent)
		case "/api/v2/torrents/add":
			qbAddCalls.Add(1)
			switch qbMode.Load().(string) {
			case "json_ok":
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"added_torrent_ids":["` + bodyHash + `"],"failure_count":0,"pending_count":0,"success_count":1}`))
			case "conflict_dup":
				w.WriteHeader(http.StatusConflict)
				_, _ = w.Write([]byte("Conflict"))
			}
		case "/api/v2/torrents/info":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			hashes := r.URL.Query().Get("hashes")
			if hashes == stoneHash {
				_ = json.NewEncoder(w).Encode([]map[string]string{{"hash": stoneHash}})
				return
			}
			_, _ = w.Write([]byte(`[]`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(qbSrv.Close)

	var currentXML atomic.Value
	rssSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/dl/the-body.torrent":
			_, _ = w.Write(bodyTorrent)
		case "/dl/dr-stone.torrent":
			_, _ = w.Write(stoneTorrent)
		default:
			_, _ = w.Write([]byte(currentXML.Load().(string)))
		}
	}))
	t.Cleanup(rssSrv.Close)

	recog := &fakeRecognizer{
		byQuery: map[string]*RecognizedMedia{
			"the body": {TMDBID: 158011, MediaType: "movie", Title: "The Body", Year: 2012},
			"dr.stone": {TMDBID: 86031, MediaType: "tv", Title: "Dr.STONE", Year: 2019},
			"dr stone": {TMDBID: 86031, MediaType: "tv", Title: "Dr.STONE", Year: 2019},
		},
	}

	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer, []byte("test-secret-key-32-bytes-long!!!")),
		WithSubscriptionService(subSvc),
		WithMediaRecognizer(recog),
		WithDownloadClientProvider(&staticClientsProvider{
			clients: []DownloadClientInfo{{
				ID: 1, Name: "qb115-oracle", ClientType: "qbittorrent", BaseURL: qbSrv.URL,
				Username: "admin", Password: "pw", Enabled: true, IsDefault: true,
			}},
		}),
	)
	if err := svc.EnsureSchema(ctx); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}

	feedURL := rssSrv.URL + "/feed"
	useFilter := false
	pol := DefaultQualityWashPolicy()
	pol.WaitNextHit = false
	pol.PriorSeasonGate = false
	task, err := svc.CreateCustomRSSTask(ctx, CustomRSSTaskUpsertRequest{
		Name:      "qB53 Regression Task",
		Mode:      CustomRSSModeQualityWash,
		RSSURLs:   &feedURL,
		UseFilter: &useFilter,
		Policy:    &pol,
	})
	if err != nil {
		t.Fatalf("CreateCustomRSSTask: %v", err)
	}
	dryFalse := false

	// 1) qB v5.3.0 JSON success response marks record downloaded and does not retry on next run.
	itemBody := rssItemXML("The.Body.2012.1080p.BluRay.x264-Grp", "", rssSrv.URL+"/dl/the-body.torrent", 10<<30, "guid-the-body")
	currentXML.Store(buildRSSXML(itemBody))
	qbMode.Store("json_ok")

	r1, err := svc.RunCustomRSSTask(ctx, task.ID, CustomRSSRunRequest{DryRun: &dryFalse})
	if err != nil {
		t.Fatalf("round 1 (v5.3 JSON): %v", err)
	}
	if r1.DownloadedCount != 1 || r1.FailedCount != 0 || qbAddCalls.Load() != 1 {
		t.Fatalf("round 1 unexpected result: %+v (qbAddCalls=%d)", r1, qbAddCalls.Load())
	}

	// Re-run with same RSS item -> already recorded in pt_custom_rss_records, zero new qB calls.
	r2, err := svc.RunCustomRSSTask(ctx, task.ID, CustomRSSRunRequest{DryRun: &dryFalse})
	if err != nil {
		t.Fatalf("round 2 (v5.3 JSON repeat): %v", err)
	}
	if r2.DownloadedCount != 0 || r2.FailedCount != 0 || qbAddCalls.Load() != 1 {
		t.Fatalf("round 2 should skip already-recorded item without calling qB: %+v (qbAddCalls=%d)", r2, qbAddCalls.Load())
	}

	// 2) qB v5.3.0 HTTP 409 Conflict + matching torrents/info records StatusSkippedDuplicate,
	// persists pt_custom_rss_records, and terminates the 30-minute retry loop on subsequent runs.
	itemStone := rssItemXML("Dr.STONE.S04E01.1080p.WEB-DL.H264-Grp", "", rssSrv.URL+"/dl/dr-stone.torrent", 2<<30, "guid-dr-stone")
	currentXML.Store(buildRSSXML(itemBody, itemStone))
	qbMode.Store("conflict_dup")

	r3, err := svc.RunCustomRSSTask(ctx, task.ID, CustomRSSRunRequest{DryRun: &dryFalse})
	if err != nil {
		t.Fatalf("round 3 (409 dup): %v", err)
	}
	if r3.DownloadedCount != 1 || r3.FailedCount != 0 || qbAddCalls.Load() != 2 {
		t.Fatalf("round 3 expected 409 verified duplicate to count as handled (downloaded=1, failed=0, qbAddCalls=2), got %+v (qbAddCalls=%d)", r3, qbAddCalls.Load())
	}

	// Next scheduled run with same RSS item -> MUST NOT retry qB!
	r4, err := svc.RunCustomRSSTask(ctx, task.ID, CustomRSSRunRequest{DryRun: &dryFalse})
	if err != nil {
		t.Fatalf("round 4 (409 dup repeat): %v", err)
	}
	if r4.DownloadedCount != 0 || r4.FailedCount != 0 || qbAddCalls.Load() != 2 {
		t.Fatalf("round 4 should NOT retry after 409 duplicate persisted record: %+v (qbAddCalls=%d)", r4, qbAddCalls.Load())
	}

	// Verify pt_custom_rss_records has both items recorded and pt_dispatch_history has pushed + skipped_duplicate.
	records, err := svc.store.ListCustomRSSRecords(ctx, task.ID, CustomRSSRecordsFilter{Limit: 20})
	if err != nil {
		t.Fatalf("ListCustomRSSRecords: %v", err)
	}
	if len(records) < 2 {
		t.Fatalf("expected at least 2 persisted custom RSS records, got %d", len(records))
	}
	hist, err := svc.ListHistory(ctx, HistoryFilter{Page: 1, PageSize: 20})
	if err != nil {
		t.Fatalf("ListHistory: %v", err)
	}
	var gotPushed, gotDup, gotFailed int
	for _, it := range hist.Items {
		switch it.Status {
		case StatusPushed:
			gotPushed++
		case StatusSkippedDuplicate:
			gotDup++
		case StatusFailed:
			gotFailed++
		}
	}
	if gotPushed != 1 || gotDup != 1 || gotFailed != 0 {
		t.Fatalf("dispatch history = (pushed=%d, skipped_duplicate=%d, failed=%d), want (1, 1, 0)", gotPushed, gotDup, gotFailed)
	}
}
