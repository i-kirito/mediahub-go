package subscription

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"

	"mediahub-go/internal/domain/resources"
)

func TestCompletedToWashPendingMigrationIdempotentAndPreservesFKLinks(t *testing.T) {
	ctx := context.Background()
	svc, _, mgr := newTestService(t)
	writer := mgr.MediaHub.Writer

	// Reconstruct pre-upgrade schema (CHECK(status IN ('active', 'paused', 'completed')) without migration record)
	// while keeping a live subscription_request_links row under PRAGMA foreign_keys = ON.
	var currentDDL string
	if err := writer.QueryRowContext(ctx, "SELECT sql FROM sqlite_schema WHERE name = 'content_subscriptions'").Scan(&currentDDL); err != nil {
		t.Fatal(err)
	}
	legacyDDL := strings.Replace(
		currentDDL,
		"status IN ('active', 'paused', 'wash_pending', 'completed')",
		"status IN ('active', 'paused', 'completed')",
		1,
	)
	for _, stmt := range []string{
		"DROP TABLE IF EXISTS subscription_migrations",
		"DROP TABLE IF EXISTS subscription_request_links",
		"DROP TABLE content_subscriptions",
		legacyDDL,
		`CREATE TABLE subscription_request_links (
			external_ref TEXT NOT NULL,
			subscription_id INTEGER NOT NULL REFERENCES content_subscriptions(id) ON DELETE CASCADE,
			episodes_json TEXT NOT NULL DEFAULT '[]',
			ready INTEGER NOT NULL DEFAULT 0,
			fulfilled INTEGER NOT NULL DEFAULT 0,
			PRIMARY KEY (external_ref, subscription_id)
		)`,
		`INSERT INTO content_subscriptions (id, title, media_type, tmdb_id, season, source_tag, enabled, status, next_check_at)
			VALUES (10, 'Legacy Completed Movie', 'movie', 91001, 0, 'manual', 0, 'completed', '2026-01-01T00:00:00Z')`,
		`INSERT INTO content_subscriptions (id, title, media_type, tmdb_id, season, source_tag, enabled, status)
			VALUES (11, 'Legacy Completed TV', 'tv', 91002, 1, 'request', 1, 'completed')`,
		`INSERT INTO content_subscriptions (id, title, media_type, tmdb_id, season, source_tag, enabled, status)
			VALUES (12, 'Legacy Active Movie', 'movie', 91003, 0, 'manual', 1, 'active')`,
		`INSERT INTO content_subscriptions (id, title, media_type, tmdb_id, season, source_tag, enabled, status)
			VALUES (13, 'Legacy Paused TV', 'tv', 91004, 1, 'popular', 0, 'paused')`,
		`INSERT INTO subscription_request_links (external_ref, subscription_id, episodes_json, ready, fulfilled)
			VALUES ('portal:99', 11, '[1,2]', 1, 1)`,
	} {
		if _, err := writer.ExecContext(ctx, stmt); err != nil {
			t.Fatalf("setup legacy stmt %q: %v", stmt, err)
		}
	}

	// First upgrade run: schema constraint upgraded + legacy completed rows migrated to wash_pending.
	if err := svc.EnsureSchema(ctx); err != nil {
		t.Fatalf("first EnsureSchema upgrade: %v", err)
	}

	// Verify PRAGMA foreign_keys remained ON and referencing request link was NOT cascade-deleted.
	var fkOn int
	if err := writer.QueryRowContext(ctx, "PRAGMA foreign_keys").Scan(&fkOn); err != nil || fkOn != 1 {
		t.Fatalf("expected PRAGMA foreign_keys=1 after rebuild, got %d (err=%v)", fkOn, err)
	}
	var linkCount int
	if err := mgr.MediaHub.Reader.QueryRowContext(ctx, "SELECT COUNT(*) FROM subscription_request_links WHERE external_ref = 'portal:99' AND subscription_id = 11").Scan(&linkCount); err != nil || linkCount != 1 {
		t.Fatalf("expected subscription_request_links preserved across table rebuild, got count=%d err=%v", linkCount, err)
	}

	got10, err := svc.GetContent(ctx, 10)
	if err != nil || got10.Status != StatusWashPending || got10.Enabled || got10.NextCheckAt != "" {
		t.Fatalf("legacy completed #10 should migrate to wash_pending disabled: %+v err=%v", got10, err)
	}
	got11, err := svc.GetContent(ctx, 11)
	if err != nil || got11.Status != StatusWashPending || got11.Enabled {
		t.Fatalf("legacy completed #11 should migrate to wash_pending disabled: %+v err=%v", got11, err)
	}
	got12, err := svc.GetContent(ctx, 12)
	if err != nil || got12.Status != StatusActive || !got12.Enabled {
		t.Fatalf("legacy active #12 should remain active: %+v err=%v", got12, err)
	}
	got13, err := svc.GetContent(ctx, 13)
	if err != nil || got13.Status != StatusPaused || got13.Enabled {
		t.Fatalf("legacy paused #13 should remain paused: %+v err=%v", got13, err)
	}

	// User manually switches #10 back to 'completed' after upgrade.
	updated10, err := svc.UpdateContent(ctx, 10, ContentUpsertRequest{
		Title:     got10.Title,
		MediaType: got10.MediaType,
		TMDBID:    FlexInt(got10.TMDBID),
		Status:    StatusCompleted,
	})
	if err != nil || updated10.Status != StatusCompleted || updated10.Enabled {
		t.Fatalf("manual switch back to completed failed: %+v err=%v", updated10, err)
	}

	// Subsequent restarts (EnsureSchema repeated) MUST NOT overwrite manually restored 'completed' back to wash_pending.
	for range 2 {
		if err := svc.EnsureSchema(ctx); err != nil {
			t.Fatalf("restart EnsureSchema: %v", err)
		}
	}
	afterRestart, err := svc.GetContent(ctx, 10)
	if err != nil || afterRestart.Status != StatusCompleted {
		t.Fatalf("idempotency violation: manual completed row overwritten on restart: %+v err=%v", afterRestart, err)
	}
}

func TestUpgradeSchemaIgnoresUnrelatedOrphanedForeignKeys(t *testing.T) {
	ctx := context.Background()
	svc, _, mgr := newTestService(t)
	writer := mgr.MediaHub.Writer

	var currentDDL string
	if err := writer.QueryRowContext(ctx, "SELECT sql FROM sqlite_schema WHERE name = 'content_subscriptions'").Scan(&currentDDL); err != nil {
		t.Fatal(err)
	}
	legacyDDL := strings.Replace(
		currentDDL,
		"status IN ('active', 'paused', 'wash_pending', 'completed')",
		"status IN ('active', 'paused', 'completed')",
		1,
	)

	conn, err := writer.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	for _, stmt := range []string{
		"PRAGMA foreign_keys = OFF",
		"DROP TABLE IF EXISTS subscription_migrations",
		"DROP TABLE IF EXISTS subscription_request_links",
		"DROP TABLE content_subscriptions",
		legacyDDL,
		`CREATE TABLE subscription_request_links (
			external_ref TEXT NOT NULL,
			subscription_id INTEGER NOT NULL REFERENCES content_subscriptions(id) ON DELETE CASCADE,
			episodes_json TEXT NOT NULL DEFAULT '[]',
			ready INTEGER NOT NULL DEFAULT 0,
			fulfilled INTEGER NOT NULL DEFAULT 0,
			PRIMARY KEY (external_ref, subscription_id)
		)`,
		`INSERT INTO content_subscriptions (id, title, media_type, tmdb_id, season, source_tag, enabled, status)
			VALUES (21, 'Legacy Active With Unrelated Orphan', 'tv', 91201, 1, 'request', 1, 'active')`,
		`INSERT INTO subscription_request_links (external_ref, subscription_id, episodes_json, ready, fulfilled)
			VALUES ('portal:201', 21, '[1]', 0, 0)`,
		`INSERT INTO popular_subscription_items (run_id, source, media_type, tmdb_id, title)
			VALUES (999999, 'tmdb_trending_movie', 'movie', 999999, 'Orphaned Popular Item')`,
		"PRAGMA foreign_keys = ON",
	} {
		if _, err := conn.ExecContext(ctx, stmt); err != nil {
			t.Fatalf("setup stmt %q: %v", stmt, err)
		}
	}
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}

	if err := svc.EnsureSchema(ctx); err != nil {
		t.Fatalf("EnsureSchema should succeed despite unrelated table FK orphan: %v", err)
	}

	var linkCount int
	if err := mgr.MediaHub.Reader.QueryRowContext(
		ctx,
		"SELECT COUNT(*) FROM subscription_request_links WHERE external_ref = 'portal:201' AND subscription_id = 21",
	).Scan(&linkCount); err != nil || linkCount != 1 {
		t.Fatalf("expected subscription_request_links preserved across upgrade, got count=%d err=%v", linkCount, err)
	}
}

func TestWashPendingCRUDFilterStatsAndBatchOperations(t *testing.T) {
	ctx := context.Background()
	svc, r, mgr := newTestService(t)

	// 1. Create items across all 4 statuses via HTTP API.
	create := func(payload map[string]any) ContentSubscription {
		t.Helper()
		rec := doSubReq(t, r, http.MethodPost, "/api/subscription-center/contents", payload)
		if rec.Code != http.StatusCreated {
			t.Fatalf("create %v = %d: %s", payload["title"], rec.Code, rec.Body.String())
		}
		var env struct {
			Data ContentSubscription `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
			t.Fatalf("unmarshal create: %v", err)
		}
		return env.Data
	}

	activeSub := create(map[string]any{"title": "Synthetic Active Movie", "media_type": "movie", "tmdb_id": 92001, "year": 2025, "status": StatusActive})
	pausedSub := create(map[string]any{"title": "Synthetic Paused TV", "media_type": "tv", "tmdb_id": 92002, "season": 1, "year": 2025, "status": StatusPaused})
	washSub := create(map[string]any{"title": "Synthetic Wash Movie", "media_type": "movie", "tmdb_id": 92003, "year": 2024, "status": StatusWashPending, "enabled": true})
	doneSub := create(map[string]any{"title": "Synthetic Done TV", "media_type": "tv", "tmdb_id": 92004, "season": 1, "year": 2024, "status": StatusCompleted})

	if washSub.Status != StatusWashPending || washSub.Enabled {
		t.Fatalf("wash_pending item must persist status=wash_pending and enabled=false, got %+v", washSub)
	}
	if doneSub.Status != StatusCompleted || doneSub.Enabled {
		t.Fatalf("completed item must persist status=completed and enabled=false, got %+v", doneSub)
	}

	// Reject unknown status with 400.
	badRec := doSubReq(t, r, http.MethodPost, "/api/subscription-center/contents", map[string]any{
		"title": "Synthetic Bad Status", "media_type": "movie", "tmdb_id": 92099, "status": "bogus_state",
	})
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid status, got %d: %s", badRec.Code, badRec.Body.String())
	}

	// 2. Filter ?status=wash_pending and verify ContentStats counts (no double counting).
	filterRec := doSubReq(t, r, http.MethodGet, "/api/subscription-center/contents?status=wash_pending", nil)
	if filterRec.Code != http.StatusOK {
		t.Fatalf("list wash_pending = %d: %s", filterRec.Code, filterRec.Body.String())
	}
	var listEnv struct {
		Data ContentListResult `json:"data"`
	}
	if err := json.Unmarshal(filterRec.Body.Bytes(), &listEnv); err != nil {
		t.Fatalf("unmarshal list: %v", err)
	}
	if listEnv.Data.Total != 1 || len(listEnv.Data.Items) != 1 || listEnv.Data.Items[0].ID != washSub.ID {
		t.Fatalf("expected exactly 1 wash_pending item, got %+v", listEnv.Data)
	}
	st := listEnv.Data.Stats
	if st.Total != 4 || st.Active != 1 || st.Paused != 1 || st.WashPending != 1 || st.Completed != 1 || st.Movies != 2 || st.TVShows != 2 {
		t.Fatalf("unexpected ContentStats: %+v", st)
	}

	// 3. Edit update: switch active (with pending next_check_at) -> wash_pending clears next_check_at.
	if _, err := mgr.MediaHub.Writer.ExecContext(ctx, `UPDATE content_subscriptions SET next_check_at = '2026-12-30T12:00:00Z' WHERE id = ?`, activeSub.ID); err != nil {
		t.Fatalf("seed next_check_at: %v", err)
	}
	putWash := doSubReq(t, r, http.MethodPut, "/api/subscription-center/contents/"+strconv.FormatInt(activeSub.ID, 10), map[string]any{
		"title":      activeSub.Title,
		"media_type": activeSub.MediaType,
		"tmdb_id":    activeSub.TMDBID,
		"year":       activeSub.Year,
		"status":     StatusWashPending,
		"enabled":    true,
	})
	if putWash.Code != http.StatusOK {
		t.Fatalf("PUT wash_pending = %d: %s", putWash.Code, putWash.Body.String())
	}
	reloaded, err := svc.GetContent(ctx, activeSub.ID)
	if err != nil || reloaded.Status != StatusWashPending || reloaded.Enabled || reloaded.NextCheckAt != "" {
		t.Fatalf("PUT to wash_pending did not clear enabled/next_check_at cleanly: %+v err=%v", reloaded, err)
	}

	// 4. Batch action: move pausedSub & doneSub to wash_pending, then re-enable washSub via batch enable.
	batchWash := doSubReq(t, r, http.MethodPost, "/api/subscription-center/contents/batch", map[string]any{
		"action": StatusWashPending,
		"ids":    []int64{pausedSub.ID, doneSub.ID},
	})
	if batchWash.Code != http.StatusOK {
		t.Fatalf("batch wash_pending = %d: %s", batchWash.Code, batchWash.Body.String())
	}
	allAfterBatch, err := svc.ListContents(ctx, ContentFilter{PageSize: 20})
	if err != nil || allAfterBatch.Stats.WashPending != 4 || allAfterBatch.Stats.Active != 0 || allAfterBatch.Stats.Paused != 0 || allAfterBatch.Stats.Completed != 0 {
		t.Fatalf("expected all 4 items in wash_pending after batch, got %+v err=%v", allAfterBatch.Stats, err)
	}

	batchEnable := doSubReq(t, r, http.MethodPost, "/api/subscription-center/contents/batch", map[string]any{
		"action": "enable",
		"ids":    []int64{washSub.ID},
	})
	if batchEnable.Code != http.StatusOK {
		t.Fatalf("batch enable = %d: %s", batchEnable.Code, batchEnable.Body.String())
	}
	reEnabled, err := svc.GetContent(ctx, washSub.ID)
	if err != nil || reEnabled.Status != StatusActive || !reEnabled.Enabled {
		t.Fatalf("batch enable on wash_pending should reactivate item, got %+v err=%v", reEnabled, err)
	}

	// Generic set_status batch action.
	batchSet := doSubReq(t, r, http.MethodPost, "/api/subscription-center/contents/batch", map[string]any{
		"action": "set_status",
		"status": StatusCompleted,
		"ids":    []int64{doneSub.ID},
	})
	if batchSet.Code != http.StatusOK {
		t.Fatalf("batch set_status = %d: %s", batchSet.Code, batchSet.Body.String())
	}
	if row, err := svc.GetContent(ctx, doneSub.ID); err != nil || row.Status != StatusCompleted || row.Enabled {
		t.Fatalf("batch set_status completed failed: %+v err=%v", row, err)
	}
}

func TestMPImportCompletedRoutesToWashPending(t *testing.T) {
	ctx := context.Background()
	mpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode([]map[string]any{
			{"id": 1, "name": "Synthetic MP Done", "year": "2024", "type": "电影", "tmdbid": 93001, "state": "C"},
			{"id": 2, "name": "Synthetic MP Running", "year": "2025", "type": "电视剧", "tmdbid": 93002, "season": 1, "state": "R"},
			{"id": 3, "name": "Synthetic MP Paused", "year": "2025", "type": "电影", "tmdbid": 93003, "state": "S"},
		})
	}))
	defer mpSrv.Close()

	svc, r, _ := newTestService(t, WithMoviePilotHTTPClient(mpSrv.Client()))

	// 1. Live API preview + execute.
	apiPrev := doSubReq(t, r, http.MethodPost, "/api/subscription-center/mp-import/preview", map[string]any{
		"mode":     "api",
		"base_url": mpSrv.URL,
		"token":    "synthetic-test-token",
	})
	if apiPrev.Code != http.StatusOK {
		t.Fatalf("mp api preview = %d: %s", apiPrev.Code, apiPrev.Body.String())
	}
	var prevEnv struct {
		Data MPImportPreviewResponse `json:"data"`
	}
	_ = json.Unmarshal(apiPrev.Body.Bytes(), &prevEnv)

	execAPI := doSubReq(t, r, http.MethodPost, "/api/subscription-center/mp-import/execute", map[string]any{
		"items": prevEnv.Data.Items,
	})
	if execAPI.Code != http.StatusOK {
		t.Fatalf("mp api execute = %d: %s", execAPI.Code, execAPI.Body.String())
	}

	// 2. Offline JSON preview + execute with status:"completed" and state:"已完成".
	rawJSON := `[
		{"name":"Synthetic JSON Completed","year":"2024","type":"电影","tmdbid":93004,"status":"completed"},
		{"name":"Synthetic JSON Finished CN","year":"2024","type":"电视剧","tmdbid":93005,"season":1,"state":"已完成"}
	]`
	jsonPrev := doSubReq(t, r, http.MethodPost, "/api/subscription-center/mp-import/preview", map[string]any{
		"mode":     "json",
		"raw_json": rawJSON,
	})
	if jsonPrev.Code != http.StatusOK {
		t.Fatalf("mp json preview = %d: %s", jsonPrev.Code, jsonPrev.Body.String())
	}
	var jEnv struct {
		Data MPImportPreviewResponse `json:"data"`
	}
	_ = json.Unmarshal(jsonPrev.Body.Bytes(), &jEnv)

	execJSON := doSubReq(t, r, http.MethodPost, "/api/subscription-center/mp-import/execute", map[string]any{
		"items": jEnv.Data.Items,
	})
	if execJSON.Code != http.StatusOK {
		t.Fatalf("mp json execute = %d: %s", execJSON.Code, execJSON.Body.String())
	}

	all, err := svc.ListContents(ctx, ContentFilter{PageSize: 20})
	if err != nil {
		t.Fatalf("ListContents: %v", err)
	}
	byTMDB := map[int64]ContentSubscription{}
	for _, it := range all.Items {
		byTMDB[it.TMDBID] = it
	}
	for _, id := range []int64{93001, 93004, 93005} {
		if sub := byTMDB[id]; sub.Status != StatusWashPending || sub.Enabled {
			t.Fatalf("MP completed item %d should import into wash_pending disabled, got %+v", id, sub)
		}
	}
	if sub := byTMDB[93002]; sub.Status != StatusActive || !sub.Enabled {
		t.Fatalf("MP running item 93002 should remain active enabled, got %+v", sub)
	}
	if sub := byTMDB[93003]; sub.Status != StatusPaused || sub.Enabled {
		t.Fatalf("MP paused item 93003 should remain paused disabled, got %+v", sub)
	}
}

func TestWashPendingIsolatedFromAutoRunnerAndPTActiveList(t *testing.T) {
	ctx := context.Background()
	svc, _, mgr := newTestService(t)

	activeSub, err := svc.CreateContent(ctx, ContentUpsertRequest{
		Title: "Synthetic Active Guard", MediaType: "movie", TMDBID: 94001, Year: 2025, Status: StatusActive,
	})
	if err != nil {
		t.Fatal(err)
	}
	washSub, err := svc.CreateContent(ctx, ContentUpsertRequest{
		Title: "Synthetic Wash Guard", MediaType: "movie", TMDBID: 94002, Year: 2025, Status: StatusWashPending,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Defense-in-depth: even if a wash_pending row somehow has enabled=1 in SQLite,
	// neither ListActiveContents (PTSub) nor auto_runner may ever pick it up.
	if _, err := mgr.MediaHub.Writer.ExecContext(ctx, `UPDATE content_subscriptions SET enabled = 1 WHERE id = ?`, washSub.ID); err != nil {
		t.Fatal(err)
	}

	activeForPT, err := svc.ListActiveContents(ctx)
	if err != nil {
		t.Fatalf("ListActiveContents: %v", err)
	}
	if len(activeForPT) != 1 || activeForPT[0].ID != activeSub.ID {
		t.Fatalf("ListActiveContents leaked wash_pending subscription: %+v", activeForPT)
	}

	dueIDs, err := svc.activeContentIDs(ctx, true, false, 10)
	if err != nil || !slices.Equal(dueIDs, []int64{activeSub.ID}) {
		t.Fatalf("activeContentIDs leaked wash_pending subscription: ids=%v err=%v", dueIDs, err)
	}

	var searchedTMDBs []int
	svc.autoHandlers.MovieInLibrary = func(_ context.Context, tmdbID int64) (bool, error) {
		if tmdbID == washSub.TMDBID {
			t.Fatalf("auto_runner inspected wash_pending subscription %d", tmdbID)
		}
		return false, nil
	}
	svc.AttachUnifiedResourcePipeline(UnifiedResourcePipeline{
		Search: func(_ context.Context, q resources.Query) resources.Result {
			searchedTMDBs = append(searchedTMDBs, q.TMDBID)
			return resources.Result{}
		},
	})
	count, err := svc.runContentAuto(ctx, false)
	if err != nil {
		t.Fatalf("runContentAuto: %v", err)
	}
	if count != 1 || !slices.Equal(searchedTMDBs, []int{int(activeSub.TMDBID)}) {
		t.Fatalf("auto_runner should only process active subscriptions, count=%d searched=%v", count, searchedTMDBs)
	}
}
