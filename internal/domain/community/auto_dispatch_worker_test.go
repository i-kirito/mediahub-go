package community

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/go-chi/chi/v5"
	_ "modernc.org/sqlite"

	"mediahub-go/internal/domain/auth"
	"mediahub-go/internal/domain/resources"
)

func setupAutoDispatchRouter(t *testing.T, svc *Service) http.Handler {
	t.Helper()
	r := chi.NewRouter()
	svc.MountAdminRoutes(r)
	return r
}

func adminPrincipal() *auth.Principal {
	return &auth.Principal{UserID: "admin-1", Username: "ikirito", Role: "admin", Permissions: []string{"all"}}
}

func doAdminJSON(t *testing.T, h http.Handler, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatalf("encode json: %v", err)
		}
	}
	req := httptest.NewRequest(method, path, &buf)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestAutoDispatchPriority_CloudFirstThenMoviePilot(t *testing.T) {
	ctx := context.Background()

	// Case 1: HDHive hits -> status=7, HHKan/TG/MP never invoked.
	t.Run("hdhive_hit", func(t *testing.T) {
		svc := NewService(WithPrincipalResolver(func(*http.Request) (*auth.Principal, bool) { return adminPrincipal(), true }))
		req, _, err := svc.SubmitRequest(ctx, SubmitRequestInput{TMDBID: 1001, MediaType: "movie", Title: "心诉", Year: "2026"}, "u1", "alice")
		if err != nil {
			t.Fatalf("SubmitRequest: %v", err)
		}
		hhkanCalled, tgCalled, mpCalled, noticeCalled := false, false, false, false
		svc.AttachResourceRouter(&resources.MultiSourceRouter{
			HDHive: func(context.Context, resources.Query) ([]map[string]any, error) {
				return []map[string]any{{
					"slug":            "hd-slug-1",
					"title":           "心诉 (2026) 4K WEB-DL",
					"provider":        resources.HDHive,
					"validate_status": "valid",
					"is_unlocked":     true,
					"pan_type":        "115",
				}}, nil
			},
		}, nil)
		svc.AttachAutoDispatcher(AutoDispatchDeps{
			TransferHDHive: func(_ context.Context, row map[string]any, mediaType string, dryRun bool) (map[string]any, error) {
				if row["slug"] != "hd-slug-1" || mediaType != "movie" {
					t.Fatalf("unexpected TransferHDHive args slug=%v mediaType=%s", row["slug"], mediaType)
				}
				return map[string]any{"transferred": true, "target_cid": "cid-movie", "category": "电影", "message": "已转存至电影目录"}, nil
			},
			SearchAndOfflineHHKan: func(context.Context, string, string, string, int, []string, bool) (*AutoDispatchCloudHit, error) {
				hhkanCalled = true
				return nil, nil
			},
			SearchAndTransferTG: func(context.Context, int64, string, string, string, int, bool) (*AutoDispatchCloudHit, error) {
				tgCalled = true
				return nil, nil
			},
			PushMoviePilot: func(context.Context, string, int64, string, string, int) (string, error) {
				mpCalled = true
				return "", nil
			},
			SendTransferNotice: func(context.Context, string, string, string, int, bool, string) {
				noticeCalled = true
			},
		})
		if _, created, err := svc.enqueueAutoDispatchRequest(ctx, *req, "batch_auto_dispatch", autoDispatchModeCloudFirst, true); err != nil || !created {
			t.Fatalf("enqueue failed: created=%v err=%v", created, err)
		}
		if !svc.RunAutoDispatcherOnce(ctx) {
			t.Fatal("expected dispatcher to process 1 job")
		}
		if hhkanCalled || tgCalled || mpCalled {
			t.Fatalf("expected fallback providers untouched, got hhkan=%v tg=%v mp=%v", hhkanCalled, tgCalled, mpCalled)
		}
		if !noticeCalled {
			t.Fatal("expected transfer notice sent")
		}
		updated, found := svc.findRequestByTMDBSeason(ctx, 1001, 0)
		if !found || updated.Status != 7 {
			t.Fatalf("expected request status=7 (waiting library), got found=%v status=%d", found, updated.Status)
		}
		job, found := svc.findLatestAutoJob(ctx, 1001, 0)
		if !found || job.Status != "waiting_library" || job.Provider != "hdhive" {
			t.Fatalf("unexpected auto job state: %+v", job)
		}
	})

	// Case 2: HDHive candidate #1 fails or below minScore -> candidate #2 succeeds; size cap enforced.
	t.Run("hdhive_min_score_size_and_fallback_candidate", func(t *testing.T) {
		svc := NewService()
		_, _ = svc.saveAutoSettingsCompat(ctx, map[string]any{
			"enabled":           true,
			"minimum_score":     80,
			"max_movie_size_gb": 50,
		})
		req, _, _ := svc.SubmitRequest(ctx, SubmitRequestInput{TMDBID: 1011, MediaType: "movie", Title: "沙丘", Year: "2021"}, "u1", "alice")
		var tried []string
		svc.AttachResourceRouter(&resources.MultiSourceRouter{
			HDHive: func(context.Context, resources.Query) ([]map[string]any, error) {
				return []map[string]any{
					{"slug": "too-big", "title": "沙丘 4K Remux", "share_size": "85.0 GB", "is_unlocked": true, "validate_status": "valid", "pan_type": "115"},
					{"slug": "low-score", "title": "沙丘 720p", "share_size": "5 GB", "unlock_points": 50, "validate_status": "valid", "pan_type": "115"},
					{"slug": "broken-1", "title": "沙丘 1080p 中字", "share_size": "12 GB", "is_unlocked": true, "is_official": true, "validate_status": "valid", "pan_type": "115"},
					{"slug": "good-2", "title": "沙丘 1080p", "share_size": "10 GB", "is_unlocked": true, "validate_status": "valid", "pan_type": "115"},
				}, nil
			},
		}, nil)
		svc.AttachAutoDispatcher(AutoDispatchDeps{
			TransferHDHive: func(_ context.Context, row map[string]any, mediaType string, dryRun bool) (map[string]any, error) {
				slug := anyToString(row["slug"])
				tried = append(tried, slug)
				if slug == "broken-1" {
					return nil, errors.New("分享已失效")
				}
				return map[string]any{"transferred": true, "target_cid": "cid-m", "category": "电影"}, nil
			},
		})
		_, _, _ = svc.enqueueAutoDispatchRequest(ctx, *req, "batch_auto_dispatch", "", true)
		svc.RunAutoDispatcherOnce(ctx)
		if len(tried) != 2 || tried[0] != "broken-1" || tried[1] != "good-2" {
			t.Fatalf("expected [broken-1 good-2] after filtering too-big & low-score, got %+v", tried)
		}
		updated, _ := svc.findRequestByTMDBSeason(ctx, 1011, 0)
		if updated.Status != 7 {
			t.Fatalf("expected status=7, got %d", updated.Status)
		}
	})

	// Case 3: HDHive empty -> HHKan hits -> status=7, TG & MP untouched.
	t.Run("hhkan_hit", func(t *testing.T) {
		svc := NewService()
		req, _, _ := svc.SubmitRequest(ctx, SubmitRequestInput{TMDBID: 1002, Season: 1, MediaType: "tv", Title: "大明风华", Year: "2019"}, "u1", "alice")
		tgCalled, mpCalled := false, false
		svc.AttachResourceRouter(&resources.MultiSourceRouter{
			HDHive: func(context.Context, resources.Query) ([]map[string]any, error) { return nil, resources.NoMatch },
		}, nil)
		svc.AttachAutoDispatcher(AutoDispatchDeps{
			SearchAndOfflineHHKan: func(_ context.Context, mediaType, title, year string, season int, blocked []string, dryRun bool) (*AutoDispatchCloudHit, error) {
				if mediaType != "tv" || title != "大明风华" || season != 1 {
					t.Fatalf("unexpected hhkan args: %s %s %d", mediaType, title, season)
				}
				return &AutoDispatchCloudHit{Provider: "hhkan", Slug: "hhkan:0:0", Title: "大明风华 S01 4K", TargetCID: "cid-tv", Category: "剧集", Score: 80}, nil
			},
			SearchAndTransferTG: func(context.Context, int64, string, string, string, int, bool) (*AutoDispatchCloudHit, error) {
				tgCalled = true
				return nil, nil
			},
			PushMoviePilot: func(context.Context, string, int64, string, string, int) (string, error) {
				mpCalled = true
				return "", nil
			},
		})
		_, _, _ = svc.enqueueAutoDispatchRequest(ctx, *req, "batch_auto_dispatch", autoDispatchModeCloudFirst, true)
		svc.RunAutoDispatcherOnce(ctx)
		if tgCalled || mpCalled {
			t.Fatalf("expected TG and MP untouched when HHKan hits, got tg=%v mp=%v", tgCalled, mpCalled)
		}
		updated, _ := svc.findRequestByTMDBSeason(ctx, 1002, 1)
		if updated.Status != 7 {
			t.Fatalf("expected status=7, got %d", updated.Status)
		}
	})

	// Case 4: HDHive & HHKan empty -> TG hits -> status=7, MP untouched.
	t.Run("tg_hit", func(t *testing.T) {
		svc := NewService()
		req, _, _ := svc.SubmitRequest(ctx, SubmitRequestInput{TMDBID: 1003, MediaType: "movie", Title: "侵略机器", Year: "2026"}, "u1", "alice")
		mpCalled := false
		svc.AttachResourceRouter(&resources.MultiSourceRouter{
			HDHive: func(context.Context, resources.Query) ([]map[string]any, error) { return nil, resources.NoMatch },
		}, nil)
		svc.AttachAutoDispatcher(AutoDispatchDeps{
			SearchAndOfflineHHKan: func(context.Context, string, string, string, int, []string, bool) (*AutoDispatchCloudHit, error) { return nil, nil },
			SearchAndTransferTG: func(_ context.Context, tmdbID int64, mediaType, title, year string, season int, dryRun bool) (*AutoDispatchCloudHit, error) {
				if tmdbID != 1003 {
					t.Fatalf("expected tmdbID=1003, got %d", tmdbID)
				}
				return &AutoDispatchCloudHit{Provider: "tg_monitor", Slug: "tg:k1", Title: "侵略机器 4K", TargetCID: "cid-movie", Category: "电影", Score: 85}, nil
			},
			PushMoviePilot: func(context.Context, string, int64, string, string, int) (string, error) {
				mpCalled = true
				return "", nil
			},
		})
		_, _, _ = svc.enqueueAutoDispatchRequest(ctx, *req, "batch_auto_dispatch", autoDispatchModeCloudFirst, true)
		svc.RunAutoDispatcherOnce(ctx)
		if mpCalled {
			t.Fatal("expected MP untouched when TG hits")
		}
		updated, _ := svc.findRequestByTMDBSeason(ctx, 1003, 0)
		if updated.Status != 7 {
			t.Fatalf("expected status=7, got %d", updated.Status)
		}
	})

	// Case 5: All cloud providers miss -> fallback to MoviePilot -> status=1; dryRun must not call MP.
	t.Run("mp_fallback_and_dryrun", func(t *testing.T) {
		svc := NewService()
		req, _, _ := svc.SubmitRequest(ctx, SubmitRequestInput{TMDBID: 1004, MediaType: "movie", Title: "辛德勒的名单", Year: "1993"}, "u1", "alice")
		mpCalled := false
		svc.AttachResourceRouter(&resources.MultiSourceRouter{
			HDHive: func(context.Context, resources.Query) ([]map[string]any, error) { return nil, resources.NoMatch },
		}, nil)
		svc.AttachAutoDispatcher(AutoDispatchDeps{
			SearchAndOfflineHHKan: func(context.Context, string, string, string, int, []string, bool) (*AutoDispatchCloudHit, error) { return nil, nil },
			SearchAndTransferTG:   func(context.Context, int64, string, string, string, int, bool) (*AutoDispatchCloudHit, error) { return nil, nil },
			PushMoviePilot: func(_ context.Context, mediaType string, tmdbID int64, title, year string, season int) (string, error) {
				mpCalled = true
				return "已推送 MP 订阅", nil
			},
		})
		// Dry-run job must NOT invoke MP or mutate ticket status.
		dryJob, _, _ := svc.enqueueAutoDispatchRequest(ctx, *req, "batch_auto_dispatch", autoDispatchModeMPOnly, true)
		dryJob.Details["dry_run"] = true
		svc.updateAutoJobFull(ctx, dryJob)
		svc.RunAutoDispatcherOnce(ctx)
		if mpCalled {
			t.Fatal("dry_run job must not invoke real MoviePilot")
		}
		stillPending, _ := svc.findRequestByTMDBSeason(ctx, 1004, 0)
		if stillPending.Status != RequestStatusPending {
			t.Fatalf("dry_run must keep ticket pending, got %d", stillPending.Status)
		}

		// Live run invokes MP and advances to status=1.
		_, _, _ = svc.enqueueAutoDispatchRequest(ctx, *req, "batch_auto_dispatch", autoDispatchModeCloudFirst, true)
		svc.RunAutoDispatcherOnce(ctx)
		if !mpCalled {
			t.Fatal("expected MoviePilot fallback to be invoked")
		}
		updated, _ := svc.findRequestByTMDBSeason(ctx, 1004, 0)
		if updated.Status != RequestStatusApproved {
			t.Fatalf("expected status=1 (auto downloading), got %d", updated.Status)
		}
	})

	// Case 6: All cloud & MP providers fail -> manual_required MUST send failure transfer notice.
	t.Run("all_fail_sends_failure_notice", func(t *testing.T) {
		svc := NewService()
		req, _, _ := svc.SubmitRequest(ctx, SubmitRequestInput{TMDBID: 1005, MediaType: "movie", Title: "这个杀手不太冷", Year: "1994"}, "u1", "alice")
		var gotOK bool
		var gotDetail string
		noticeCalled := false
		svc.AttachResourceRouter(&resources.MultiSourceRouter{
			HDHive: func(context.Context, resources.Query) ([]map[string]any, error) {
				return []map[string]any{{
					"slug":            "hd-fail-1",
					"title":           "这个杀手不太冷 (1994) 4K",
					"provider":        resources.HDHive,
					"validate_status": "valid",
					"is_unlocked":     true,
					"pan_type":        "115",
				}}, nil
			},
		}, nil)
		svc.AttachAutoDispatcher(AutoDispatchDeps{
			TransferHDHive: func(context.Context, map[string]any, string, bool) (map[string]any, error) {
				return nil, errors.New("115 分享链接已失效")
			},
			SearchAndOfflineHHKan: func(context.Context, string, string, string, int, []string, bool) (*AutoDispatchCloudHit, error) {
				return nil, nil
			},
			SearchAndTransferTG: func(context.Context, int64, string, string, string, int, bool) (*AutoDispatchCloudHit, error) {
				return nil, nil
			},
			PushMoviePilot: func(context.Context, string, int64, string, string, int) (string, error) {
				return "", errors.New("MoviePilot 未配置")
			},
			SendTransferNotice: func(_ context.Context, providerLabel, displayTitle, searchTitle string, season int, ok bool, detail string) {
				noticeCalled = true
				gotOK = ok
				gotDetail = detail
			},
		})
		_, _, _ = svc.enqueueAutoDispatchRequest(ctx, *req, "batch_auto_dispatch", autoDispatchModeCloudFirst, true)
		svc.RunAutoDispatcherOnce(ctx)
		if !noticeCalled || gotOK || gotDetail == "" {
			t.Fatalf("expected failure notice on manual_required, called=%v ok=%v detail=%q", noticeCalled, gotOK, gotDetail)
		}
	})
}

func TestBatchAutoDispatchAtomicEnqueueAndSQLiteRecovery(t *testing.T) {
	ctx := context.Background()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)

	svc := NewService(
		WithDB(db, db),
		WithPrincipalResolver(func(*http.Request) (*auth.Principal, bool) { return adminPrincipal(), true }),
	)
	if err := svc.EnsureSchema(ctx); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}
	router := setupAutoDispatchRouter(t, svc)

	req1, _, _ := svc.SubmitRequest(ctx, SubmitRequestInput{TMDBID: 2001, MediaType: "movie", Title: "低俗小说", Year: "1994"}, "u1", "alice")
	_, _, _ = svc.SubmitRequest(ctx, SubmitRequestInput{TMDBID: 2002, MediaType: "movie", Title: "钢琴家", Year: "2002"}, "u1", "alice")

	// Concurrent enqueue for the same request must create exactly 1 job.
	var wg sync.WaitGroup
	createdCount := 0
	var countMu sync.Mutex
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, created, err := svc.enqueueAutoDispatchRequest(ctx, *req1, "batch_auto_dispatch", "", true); err == nil && created {
				countMu.Lock()
				createdCount++
				countMu.Unlock()
			}
		}()
	}
	wg.Wait()
	if createdCount != 1 {
		t.Fatalf("expected atomic enqueue to create exactly 1 job, got %d", createdCount)
	}

	// Simulate crash-orphaned processing job -> auto-retry must return 409; startup recovery must reset to queued.
	job1, _ := svc.findLatestAutoJob(ctx, 2001, 0)
	_ = svc.setAutoJobStatusCompat(ctx, job1.ID, "processing", "")
	rec409 := doAdminJSON(t, router, http.MethodPost, "/api/manage/requests/2001/0/auto-retry", nil)
	if rec409.Code != http.StatusConflict {
		t.Fatalf("expected 409 Conflict when retrying processing job, got %d body=%s", rec409.Code, rec409.Body.String())
	}
	svc.recoverStaleGeneralAutoJobs(ctx)
	recovered, _ := svc.findLatestAutoJob(ctx, 2001, 0)
	if recovered.Status != "queued" {
		t.Fatalf("expected orphaned processing job recovered to queued, got %s", recovered.Status)
	}

	// Head-of-line isolation: insert 60 non-general downloader jobs before a general job; nextGeneralAutoJob must still find 2001!
	for i := 0; i < 60; i++ {
		_, _ = svc.createAutoJobCompat(ctx, AutoRequestJob{
			DedupeKey: "dl:" + string(rune('a'+i%26)), TMDBID: int64(9000 + i), Season: 1,
			MediaType: "tv", Title: "Ep", RequestType: "episode_download", Provider: "downloader", Status: "queued",
		})
	}
	next, err := svc.nextGeneralAutoJob(ctx)
	if err != nil || next == nil || next.TMDBID != 2001 {
		t.Fatalf("expected SQL-filtered nextGeneralAutoJob to find 2001 despite 60 downloader jobs, got next=%+v err=%v", next, err)
	}

	// Enabling auto_approve via settings sweeps remaining pending request (2002) and auto-enqueues new requests (2003).
	rec2 := doAdminJSON(t, router, http.MethodPost, "/api/manage/requests/auto/settings", map[string]any{
		"auto_approve": true,
	})
	if rec2.Code != http.StatusOK {
		t.Fatalf("save auto settings status=%d body=%s", rec2.Code, rec2.Body.String())
	}
	if job2, ok := svc.findLatestAutoJob(ctx, 2002, 0); !ok || job2.Status != "queued" {
		t.Fatalf("expected 2002 queued by auto_approve sweep, got ok=%v job=%+v", ok, job2)
	}
	if _, _, err := svc.SubmitRequest(ctx, SubmitRequestInput{TMDBID: 2003, MediaType: "movie", Title: "绿里奇迹", Year: "1999"}, "u2", "bob"); err != nil {
		t.Fatalf("SubmitRequest 2003: %v", err)
	}
	if job3, ok := svc.findLatestAutoJob(ctx, 2003, 0); !ok || job3.Status != "queued" {
		t.Fatalf("expected newly submitted 2003 auto-enqueued, got ok=%v job=%+v", ok, job3)
	}
}

func TestAutoDispatchUnifiedSiteFallback(t *testing.T) {
	ctx := context.Background()
	svc := NewService(WithPrincipalResolver(func(*http.Request) (*auth.Principal, bool) { return adminPrincipal(), true }))
	req, _, err := svc.SubmitRequest(ctx, SubmitRequestInput{TMDBID: 77701, MediaType: "movie", Title: "站点兜底测试", Year: "2026"}, "u1", "alice")
	if err != nil {
		t.Fatalf("SubmitRequest: %v", err)
	}
	unifiedCalled := false
	mpCalled := false
	svc.AttachResourceRouter(&resources.MultiSourceRouter{}, nil)
	svc.AttachAutoDispatcher(AutoDispatchDeps{
		SearchAndTransferUnified: func(_ context.Context, tmdbID int64, mediaType, title, year string, season int, blocked []string, dryRun bool) (*AutoDispatchCloudHit, error) {
			unifiedCalled = true
			return &AutoDispatchCloudHit{
				Provider:  "sidhub",
				Slug:      "sidhub:fallback-1",
				Title:     title + " 4K",
				TargetCID: "10001",
				Category:  "电影",
				Score:     80,
				Detail:    "SidHub 资源已提交 115",
			}, nil
		},
		PushMoviePilot: func(context.Context, string, int64, string, string, int) (string, error) {
			mpCalled = true
			return "", nil
		},
	})
	if _, created, err := svc.enqueueAutoDispatchRequest(ctx, *req, "batch_auto_dispatch", autoDispatchModeCloudFirst, true); err != nil || !created {
		t.Fatalf("enqueue failed: created=%v err=%v", created, err)
	}
	if !svc.RunAutoDispatcherOnce(ctx) {
		t.Fatal("expected dispatcher to process 1 job")
	}
	if !unifiedCalled {
		t.Fatal("expected SearchAndTransferUnified fallback to be called")
	}
	if mpCalled {
		t.Fatal("MoviePilot should not be called after unified site source hit")
	}
	updated, found := svc.findRequestByTMDBSeason(ctx, 77701, 0)
	if !found || updated.Status != 7 {
		t.Fatalf("expected status=7 waiting_library, got found=%v status=%d", found, updated.Status)
	}
}
