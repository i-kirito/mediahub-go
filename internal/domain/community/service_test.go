package community_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	_ "modernc.org/sqlite"

	"mediahub-go/internal/domain/auth"
	"mediahub-go/internal/domain/community"
	"mediahub-go/internal/platform/db"
)

// ---------------- Test Mocks ----------------

type mockTMDB struct {
	items []community.TMDBSearchItem
}

func (m *mockTMDB) SearchMulti(_ context.Context, query string, _ int) ([]community.TMDBSearchItem, int, error) {
	var out []community.TMDBSearchItem
	q := strings.ToLower(strings.TrimSpace(query))
	for _, it := range m.items {
		if q == "" || strings.Contains(strings.ToLower(it.Title), q) || strings.Contains(strings.ToLower(it.OriginalTitle), q) {
			out = append(out, it)
		}
	}
	return out, len(out), nil
}

func (m *mockTMDB) GetDetail(_ context.Context, mediaType string, tmdbID int64) (*community.TMDBSearchItem, error) {
	for _, it := range m.items {
		if it.TMDBID == tmdbID && (mediaType == "" || strings.EqualFold(it.MediaType, mediaType)) {
			cp := it
			return &cp, nil
		}
	}
	return nil, community.ErrNotFound
}

type mockEmby struct {
	links map[int64]community.LibraryLink
}

func (m *mockEmby) LookupByTMDB(_ context.Context, _ string, tmdbID int64, _ int) (*community.LibraryLink, error) {
	if l, ok := m.links[tmdbID]; ok {
		cp := l
		return &cp, nil
	}
	return &community.LibraryLink{TMDBID: tmdbID, Exists: false}, nil
}

func (m *mockEmby) ListLibraryLinks(_ context.Context, tmdbIDs []int64) ([]community.LibraryLink, error) {
	out := make([]community.LibraryLink, 0, len(tmdbIDs))
	for _, id := range tmdbIDs {
		if l, ok := m.links[id]; ok {
			out = append(out, l)
		}
	}
	return out, nil
}

type mockMomo struct {
	results map[string]*community.MomoCodeResult
}

func (m *mockMomo) SearchCode(_ context.Context, code string) (*community.MomoCodeResult, error) {
	if res, ok := m.results[strings.ToUpper(strings.TrimSpace(code))]; ok {
		return res, nil
	}
	return nil, community.ErrNotFound
}

type mockCD2 struct {
	calls atomic.Int32
	last  community.CD2PushRequest
	mu    sync.Mutex
}

func (m *mockCD2) PushMagnet(_ context.Context, req community.CD2PushRequest) (*community.CD2PushResult, error) {
	m.calls.Add(1)
	m.mu.Lock()
	m.last = req
	m.mu.Unlock()
	return &community.CD2PushResult{
		OK:      true,
		TaskID:  "cd2-task-001",
		Message: "pushed to cd2",
	}, nil
}

// ---------------- Helpers ----------------

func openTestDB(t *testing.T) *db.Manager {
	t.Helper()
	dir := t.TempDir()
	mgr, err := db.Open(context.Background(), db.Options{
		MediaHubDBPath:     filepath.Join(dir, "mediahub.db"),
		TelemetryDBPath:    filepath.Join(dir, "telemetry.db"),
		MediaHubMigrations: os.DirFS(filepath.Join("..", "..", "..", "migrations", "mediahub")),
	})
	if err != nil {
		t.Fatalf("db.Open failed: %v", err)
	}
	t.Cleanup(func() { _ = mgr.Close() })
	return mgr
}

func withPrincipal(r *http.Request, p *auth.Principal) *http.Request {
	if p == nil {
		return r
	}
	return r.WithContext(auth.WithPrincipal(r.Context(), p))
}

func doJSONReq(t *testing.T, h http.Handler, method, path string, body any, p *auth.Principal) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatalf("encode body: %v", err)
		}
	}
	req := httptest.NewRequest(method, path, &buf)
	req.Header.Set("Content-Type", "application/json")
	req = withPrincipal(req, p)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// ---------------- Tests ----------------

func TestStage3MigrationCompatibilityWithLegacyDB(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "legacy_mediahub.db")

	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open legacy sqlite: %v", err)
	}
	// Seed exact legacy DDL for media_requests, announcements, and plugin_state from docs/contract/db-schemas.sql.
	legacyDDL := `
		CREATE TABLE media_requests (
			tmdb_id INTEGER, media_type TEXT, title TEXT, year TEXT, poster_path TEXT,
			status INTEGER DEFAULT 0, season INTEGER DEFAULT 0, episodes TEXT DEFAULT '',
			request_type TEXT DEFAULT 'new', series_id TEXT DEFAULT '', reject_reason TEXT,
			created_at DATETIME DEFAULT CURRENT_TIMESTAMP, updated_at DATETIME DEFAULT CURRENT_TIMESTAMP,
			assignee_id TEXT DEFAULT '', assignee_name TEXT DEFAULT '', accepted_at DATETIME,
			sla_due_at DATETIME, sla_reminded_at DATETIME,
			PRIMARY KEY (tmdb_id, season)
		);
		INSERT INTO media_requests (tmdb_id, media_type, title, year, status, season)
		VALUES (550, 'movie', 'Fight Club', '1999', 1, 0);

		CREATE TABLE announcements (
			id INTEGER PRIMARY KEY AUTOINCREMENT, title TEXT NOT NULL, content TEXT NOT NULL,
			is_active INTEGER DEFAULT 1, priority INTEGER DEFAULT 0, view_count INTEGER DEFAULT 0,
			created_by TEXT, created_by_name TEXT, created_at TEXT DEFAULT CURRENT_TIMESTAMP, updated_at TEXT DEFAULT CURRENT_TIMESTAMP
		);
		INSERT INTO announcements (title, content, is_active) VALUES ('Legacy Notice', 'Hello', 1);

		CREATE TABLE plugin_state (plugin_id TEXT PRIMARY KEY, enabled INTEGER DEFAULT 0, config TEXT DEFAULT '{}');
		INSERT INTO plugin_state (plugin_id, enabled, config) VALUES ('hdhive', 1, '{}');
	`
	if _, err := rawDB.Exec(legacyDDL); err != nil {
		t.Fatalf("seed legacy schema: %v", err)
	}
	_ = rawDB.Close()

	mgr, err := db.Open(context.Background(), db.Options{
		MediaHubDBPath:     dbPath,
		TelemetryDBPath:    filepath.Join(dir, "telemetry.db"),
		MediaHubMigrations: os.DirFS(filepath.Join("..", "..", "..", "migrations", "mediahub")),
	})
	if err != nil {
		t.Fatalf("db.Open against legacy DB failed: %v", err)
	}
	defer mgr.Close()

	svc := community.NewService(community.WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer))
	if err := svc.EnsureSchema(context.Background()); err != nil {
		t.Fatalf("EnsureSchema against legacy DB failed: %v", err)
	}

	requiredTables := []string{
		"media_requests", "media_request_votes", "announcements", "user_messages",
		"user_feedback", "user_points", "point_transactions", "momo_code_unlocks",
		"plugin_state", "plugin_configs", "risk_rules", "risk_events", "invite_codes", "user_expiries",
	}
	for _, tbl := range requiredTables {
		var name string
		if err := mgr.MediaHub.Reader.QueryRow(`SELECT name FROM sqlite_master WHERE type='table' AND name=?`, tbl).Scan(&name); err != nil {
			t.Fatalf("missing expected table %q: %v", tbl, err)
		}
	}

	// Verify legacy row is readable via ListRequests.
	reqs, total, err := svc.ListRequests(context.Background(), community.RequestFilter{Limit: 10})
	if err != nil || total != 1 || len(reqs) != 1 || reqs[0].TMDBID != 550 || reqs[0].Title != "Fight Club" {
		t.Fatalf("unexpected legacy requests: items=%+v total=%d err=%v", reqs, total, err)
	}
}

func TestPortalAuthGuardAndCrossUserIsolation(t *testing.T) {
	mgr := openTestDB(t)
	momo := &mockMomo{
		results: map[string]*community.MomoCodeResult{
			"ABP-123": {
				Code:        "ABP-123",
				MovieID:     "mv-123",
				Title:       "Masked Title 123",
				MagnetCount: 2,
				UnlockCost:  10,
				Magnets: []community.MomoMagnet{
					{Hash: "deadbeef11112222333344445555666677778888", Magnet: "magnet:?xt=urn:btih:deadbeef11112222333344445555666677778888", Name: "ABP-123-4K.mp4", Size: "4.2GB", HD: true},
				},
			},
		},
	}
	cd2 := &mockCD2{}
	svc := community.NewService(
		community.WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		community.WithMomoSearcher(momo),
		community.WithCD2Pusher(cd2),
		community.WithTMDBSearcher(&mockTMDB{
			items: []community.TMDBSearchItem{{TMDBID: 1001, MediaType: "movie", Title: "Dune Part Two", Year: "2024"}},
		}),
	)

	portal := chi.NewRouter()
	svc.MountPortalRoutes(portal)

	// 1. Public read-only endpoints succeed without login.
	for _, path := range []string{"/api/announcements", "/api/requests/list", "/api/requests/search?q=Dune", "/api/requests/code-search?code=ABP-123"} {
		rec := doJSONReq(t, portal, http.MethodGet, path, nil, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("public GET %s returned %d: %s", path, rec.Code, rec.Body.String())
		}
		if strings.Contains(path, "code-search") {
			body := rec.Body.String()
			if strings.Contains(body, "magnet:?") || strings.Contains(body, "deadbeef11112222") {
				t.Fatalf("SECURITY VIOLATION: unauthenticated code-search leaked real magnet/hash: %s", body)
			}
			if !strings.Contains(body, `"magnet_count":2`) {
				t.Fatalf("expected magnet_count in masked code-search: %s", body)
			}
		}
	}

	// 2. All login-required portal routes MUST return 401 when unauthenticated.
	authRequired := []struct {
		method string
		path   string
		body   any
	}{
		{http.MethodPost, "/api/requests/submit", map[string]any{"tmdb_id": 1001, "media_type": "movie", "title": "Dune"}},
		{http.MethodPost, "/api/requests/1/vote", nil},
		{http.MethodPost, "/api/requests/ai-assist", map[string]any{"query": "Dune"}},
		{http.MethodGet, "/api/messages/inbox", nil},
		{http.MethodPost, "/api/messages/1/read", nil},
		{http.MethodPost, "/api/feedback/submit", map[string]any{"item_name": "Dune", "description": "no sub"}},
		{http.MethodGet, "/api/requests/code-search/unlock-state?code=ABP-123", nil},
		{http.MethodPost, "/api/requests/code-search/unlock", map[string]any{"code": "ABP-123"}},
		{http.MethodPost, "/api/requests/code-search/push", map[string]any{"code": "ABP-123"}},
		{http.MethodGet, "/api/points/balance", nil},
		{http.MethodPost, "/api/points/checkin", nil},
	}
	for _, tc := range authRequired {
		rec := doJSONReq(t, portal, tc.method, tc.path, tc.body, nil)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("unauthenticated %s %s returned %d, want 401: %s", tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}

	// 3. Anti-spoofing & cross-user isolation.
	victim := &auth.Principal{UserID: "user-victim", Username: "victim", Role: "user"}
	attacker := &auth.Principal{UserID: "user-attacker", Username: "attacker", Role: "user"}

	// Create a message for victim.
	msg, err := svc.SendUserMessage(context.Background(), community.UserMessage{
		UserID:  victim.UserID,
		Title:   "Private Notice",
		Content: "Secret for victim",
	})
	if err != nil {
		t.Fatalf("SendUserMessage: %v", err)
	}

	// Attacker tries ?user_id=user-victim on inbox -> only sees attacker's empty inbox.
	inboxRec := doJSONReq(t, portal, http.MethodGet, "/api/messages/inbox?user_id=user-victim", nil, attacker)
	if inboxRec.Code != http.StatusOK || strings.Contains(inboxRec.Body.String(), "Secret for victim") {
		t.Fatalf("cross-user inbox leak: code=%d body=%s", inboxRec.Code, inboxRec.Body.String())
	}

	// Attacker tries to mark victim's message read -> 403 Forbidden.
	readRec := doJSONReq(t, portal, http.MethodPost, fmt.Sprintf("/api/messages/%d/read", msg.ID), nil, attacker)
	if readRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on cross-user message read, got %d: %s", readRec.Code, readRec.Body.String())
	}

	// Victim submits request while payload tries to spoof user_id=attacker -> bound strictly to victim.
	subRec := doJSONReq(t, portal, http.MethodPost, "/api/requests/submit", map[string]any{
		"tmdb_id":    1001,
		"media_type": "movie",
		"title":      "Dune Part Two",
		"user_id":    "user-attacker",
	}, victim)
	if subRec.Code != http.StatusOK {
		t.Fatalf("submit failed: %d %s", subRec.Code, subRec.Body.String())
	}
	if !strings.Contains(subRec.Body.String(), `"requested_by":"user-victim"`) {
		t.Fatalf("expected requested_by=user-victim (ignoring spoofed user_id), got: %s", subRec.Body.String())
	}

	// Victim unlocks ABP-123; attacker tries to push ABP-123 -> 403 code_not_unlocked & 0 CD2 calls.
	if _, err := svc.GrantPoints(context.Background(), victim.UserID, victim.Username, 20, "seed", "test"); err != nil {
		t.Fatalf("GrantPoints: %v", err)
	}
	unlockRec := doJSONReq(t, portal, http.MethodPost, "/api/requests/code-search/unlock", map[string]any{"code": "ABP-123"}, victim)
	if unlockRec.Code != http.StatusOK {
		t.Fatalf("victim unlock failed: %d %s", unlockRec.Code, unlockRec.Body.String())
	}
	pushAttacker := doJSONReq(t, portal, http.MethodPost, "/api/requests/code-search/push", map[string]any{"code": "ABP-123", "user_id": victim.UserID}, attacker)
	if pushAttacker.Code != http.StatusForbidden || cd2.calls.Load() != 0 {
		t.Fatalf("expected 403 and 0 CD2 calls when attacker pushes victim-unlocked code, got %d calls=%d body=%s", pushAttacker.Code, cd2.calls.Load(), pushAttacker.Body.String())
	}

	// Non-admin user calling MountAdminRoutes -> 403 Forbidden.
	adminRouter := chi.NewRouter()
	svc.MountAdminRoutes(adminRouter)
	admRec := doJSONReq(t, adminRouter, http.MethodGet, "/api/manage/requests/list", nil, attacker)
	if admRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-admin on admin route, got %d", admRec.Code)
	}
}

func TestUniqueVoteAndAIAssistReadOnlySnapshot(t *testing.T) {
	mgr := openTestDB(t)
	cd2 := &mockCD2{}
	tmdb := &mockTMDB{
		items: []community.TMDBSearchItem{
			{TMDBID: 2002, MediaType: "tv", Title: "Severance", Year: "2022", VoteAverage: 8.7},
			{TMDBID: 2003, MediaType: "movie", Title: "Severance Movie", Year: "2006", VoteAverage: 6.5},
		},
	}
	emby := &mockEmby{
		links: map[int64]community.LibraryLink{
			2003: {TMDBID: 2003, Exists: true, ItemID: "emby-2003", LibraryName: "Movies"},
		},
	}

	svc := community.NewService(
		community.WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		community.WithTMDBSearcher(tmdb),
		community.WithEmbyChecker(emby),
		community.WithCD2Pusher(cd2),
	)

	portal := chi.NewRouter()
	svc.MountPortalRoutes(portal)

	u1 := &auth.Principal{UserID: "u1", Username: "alice", Role: "user"}
	u2 := &auth.Principal{UserID: "u2", Username: "bob", Role: "user"}

	subRec := doJSONReq(t, portal, http.MethodPost, "/api/requests/submit", map[string]any{
		"tmdb_id": 2002, "media_type": "tv", "title": "Severance", "season": 2,
	}, u1)
	if subRec.Code != http.StatusOK {
		t.Fatalf("submit failed: %d %s", subRec.Code, subRec.Body.String())
	}
	var subResp struct {
		Item community.MediaRequest `json:"item"`
	}
	_ = json.Unmarshal(subRec.Body.Bytes(), &subResp)
	reqID := subResp.Item.ID
	if reqID <= 0 || subResp.Item.VoteCount != 1 {
		t.Fatalf("unexpected initial submit item: %+v", subResp.Item)
	}

	// Concurrent duplicate vote attempts by u1 -> all rejected, vote_count remains 1.
	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rec := doJSONReq(t, portal, http.MethodPost, fmt.Sprintf("/api/requests/%d/vote", reqID), nil, u1)
			if rec.Code != http.StatusConflict {
				t.Errorf("expected 409 for duplicate vote, got %d: %s", rec.Code, rec.Body.String())
			}
		}()
	}
	wg.Wait()

	// u2 votes -> succeeds, vote_count becomes 2.
	v2Rec := doJSONReq(t, portal, http.MethodPost, fmt.Sprintf("/api/requests/%d/vote", reqID), nil, u2)
	if v2Rec.Code != http.StatusOK || !strings.Contains(v2Rec.Body.String(), `"vote_count":2`) {
		t.Fatalf("u2 vote failed: %d %s", v2Rec.Code, v2Rec.Body.String())
	}

	// AI Assist must be strictly read-only: zero DB mutations, zero CD2 pushes.
	aiRec := doJSONReq(t, portal, http.MethodPost, "/api/requests/ai-assist", map[string]any{"query": "Severance"}, u1)
	if aiRec.Code != http.StatusOK {
		t.Fatalf("ai-assist failed: %d %s", aiRec.Code, aiRec.Body.String())
	}
	var aiResp community.AIAssistResponse
	if err := json.Unmarshal(aiRec.Body.Bytes(), &aiResp); err != nil {
		t.Fatalf("decode ai-assist: %v", err)
	}
	if !aiResp.ReadOnly || aiResp.AutoSubmitted || aiResp.AutoDownloaded || len(aiResp.Recommendations) != 2 {
		t.Fatalf("unexpected ai-assist response: %+v", aiResp)
	}
	var reqCount int
	_ = mgr.MediaHub.Reader.QueryRow(`SELECT COUNT(*) FROM media_requests`).Scan(&reqCount)
	if reqCount != 1 || cd2.calls.Load() != 0 {
		t.Fatalf("ai-assist mutated DB or triggered download: reqCount=%d cd2Calls=%d", reqCount, cd2.calls.Load())
	}
}

func TestConcurrentMomoUnlockAntiDoubleSpendAndDryRunPush(t *testing.T) {
	mgr := openTestDB(t)
	momo := &mockMomo{
		results: map[string]*community.MomoCodeResult{
			"SSIS-001": {
				Code:        "SSIS-001",
				Title:       "SSIS 001",
				MagnetCount: 1,
				UnlockCost:  10,
				Magnets: []community.MomoMagnet{
					{Hash: "aaa111", Magnet: "magnet:?xt=urn:btih:aaa111", Name: "SSIS-001.mp4"},
				},
			},
		},
	}
	cd2 := &mockCD2{}

	// 1. DryRun=true blocks CD2 outbound even after unlock.
	svcDry := community.NewService(
		community.WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		community.WithMomoSearcher(momo),
		community.WithCD2Pusher(cd2),
		community.WithDryRun(true),
		community.WithMomoUnlockCost(10),
	)
	portalDry := chi.NewRouter()
	svcDry.MountPortalRoutes(portalDry)

	userSame := &auth.Principal{UserID: "u-concurrent-same", Username: "same", Role: "user"}
	if _, err := svcDry.GrantPoints(context.Background(), userSame.UserID, userSame.Username, 20, "seed", "init"); err != nil {
		t.Fatalf("GrantPoints: %v", err)
	}

	// 20 concurrent unlocks on the SAME code -> only 1 debit of 10 -> final balance = 10.
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rec := doJSONReq(t, portalDry, http.MethodPost, "/api/requests/code-search/unlock", map[string]any{"code": "SSIS-001"}, userSame)
			if rec.Code != http.StatusOK {
				t.Errorf("concurrent same-code unlock status=%d body=%s", rec.Code, rec.Body.String())
			}
		}()
	}
	wg.Wait()

	bal, err := svcDry.GetPointsBalance(context.Background(), userSame.UserID, userSame.Username)
	if err != nil || bal.Balance != 10 || bal.TotalSpent != 10 {
		t.Fatalf("double-spend detected! balance=%+v err=%v", bal, err)
	}

	// Verify DryRun push returns dry_run=true and makes 0 CD2 calls.
	dryPushRec := doJSONReq(t, portalDry, http.MethodPost, "/api/requests/code-search/push", map[string]any{
		"code":      "SSIS-001",
		"save_path": "/115/momo",
		"dry_run":   false, // service-wide DryRun=true overrides
	}, userSame)
	if dryPushRec.Code != http.StatusOK || !strings.Contains(dryPushRec.Body.String(), `"dry_run":true`) || cd2.calls.Load() != 0 {
		t.Fatalf("DryRun push violated zero-outbound rule: code=%d calls=%d body=%s", dryPushRec.Code, cd2.calls.Load(), dryPushRec.Body.String())
	}

	// 2. 20 concurrent unlocks on DIFFERENT codes with balance=15 (cost=10) -> only 1 succeeds, balance=5.
	userDiff := &auth.Principal{UserID: "u-concurrent-diff", Username: "diff", Role: "user"}
	if _, err := svcDry.GrantPoints(context.Background(), userDiff.UserID, userDiff.Username, 15, "seed", "init"); err != nil {
		t.Fatalf("GrantPoints diff: %v", err)
	}
	var okCount atomic.Int32
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			code := fmt.Sprintf("RACE-%03d", idx)
			rec := doJSONReq(t, portalDry, http.MethodPost, "/api/requests/code-search/unlock", map[string]any{"code": code}, userDiff)
			if rec.Code == http.StatusOK {
				okCount.Add(1)
			}
		}(i)
	}
	wg.Wait()

	balDiff, err := svcDry.GetPointsBalance(context.Background(), userDiff.UserID, userDiff.Username)
	if err != nil || okCount.Load() != 1 || balDiff.Balance != 5 || balDiff.TotalSpent != 10 {
		t.Fatalf("concurrent different-code double-spend detected: okCount=%d bal=%+v err=%v", okCount.Load(), balDiff, err)
	}

	// 3. Live push succeeds after unlock when DryRun=false.
	svcLive := community.NewService(
		community.WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		community.WithMomoSearcher(momo),
		community.WithCD2Pusher(cd2),
		community.WithDryRun(false),
	)
	portalLive := chi.NewRouter()
	svcLive.MountPortalRoutes(portalLive)

	livePush := doJSONReq(t, portalLive, http.MethodPost, "/api/requests/code-search/push", map[string]any{
		"code":      "SSIS-001",
		"save_path": "/115/momo",
	}, userSame)
	if livePush.Code != http.StatusOK || !strings.Contains(livePush.Body.String(), `"pushed":true`) || cd2.calls.Load() != 1 {
		t.Fatalf("live push failed: code=%d calls=%d body=%s", livePush.Code, cd2.calls.Load(), livePush.Body.String())
	}
}

func TestPointsCheckinPrivateModeAndTimestampFormat(t *testing.T) {
	mgr := openTestDB(t)
	now := time.Date(2026, 12, 15, 8, 30, 0, 123456789, time.UTC)
	svc := community.NewService(
		community.WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		community.WithClock(func() time.Time { return now }),
		community.WithCheckinReward(15),
	)
	portal := chi.NewRouter()
	svc.MountPortalRoutes(portal)

	user := &auth.Principal{UserID: "u-pts", Username: "ptsuser", Role: "user"}

	// First checkin succeeds.
	r1 := doJSONReq(t, portal, http.MethodPost, "/api/points/checkin", nil, user)
	if r1.Code != http.StatusOK || !strings.Contains(r1.Body.String(), `"reward":15`) || !strings.Contains(r1.Body.String(), `"streak_count":1`) {
		t.Fatalf("first checkin failed: %d %s", r1.Code, r1.Body.String())
	}

	// Duplicate checkin on same UTC day returns 409 and balance remains 15.
	r2 := doJSONReq(t, portal, http.MethodPost, "/api/points/checkin", nil, user)
	if r2.Code != http.StatusConflict {
		t.Fatalf("expected 409 on duplicate checkin, got %d %s", r2.Code, r2.Body.String())
	}

	// Advance clock by 1 day -> streak increments to 2.
	now = now.Add(24 * time.Hour)
	r3 := doJSONReq(t, portal, http.MethodPost, "/api/points/checkin", nil, user)
	if r3.Code != http.StatusOK || !strings.Contains(r3.Body.String(), `"streak_count":2`) || !strings.Contains(r3.Body.String(), `"balance":30`) {
		t.Fatalf("day-2 checkin failed: %d %s", r3.Code, r3.Body.String())
	}

	// Verify fixed-length UTC ISO timestamp in SQLite.
	var ts string
	if err := mgr.MediaHub.Reader.QueryRow(`SELECT created_at FROM user_points WHERE user_id = ?`, user.UserID).Scan(&ts); err != nil {
		t.Fatalf("scan user_points.created_at: %v", err)
	}
	if len(ts) != len(community.SQLiteTimeLayout) || !strings.HasSuffix(ts, "Z") {
		t.Fatalf("expected fixed-width UTC ISO timestamp, got %q", ts)
	}

	// PrivateMode=true strictly returns 404 on points and lottery routes.
	svcPriv := community.NewService(
		community.WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		community.WithPrivateMode(true),
	)
	portalPriv := chi.NewRouter()
	svcPriv.MountPortalRoutes(portalPriv)

	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/api/points/balance"},
		{http.MethodPost, "/api/points/checkin"},
		{http.MethodPost, "/api/lottery/draw"},
		{http.MethodPost, "/api/wheel/spin"},
		{http.MethodGet, "/api/scratch/cards"},
	} {
		rec := doJSONReq(t, portalPriv, tc.method, tc.path, nil, user)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("PrivateMode=true %s %s returned %d, want 404", tc.method, tc.path, rec.Code)
		}
	}
}

func TestAdminRoutesWorkflow(t *testing.T) {
	mgr := openTestDB(t)
	emby := &mockEmby{
		links: map[int64]community.LibraryLink{
			3003: {TMDBID: 3003, Exists: true, ItemID: "emby-3003", Title: "Inception", LibraryName: "Movies"},
		},
	}
	svc := community.NewService(
		community.WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		community.WithEmbyChecker(emby),
	)
	portal := chi.NewRouter()
	svc.MountPortalRoutes(portal)
	admin := chi.NewRouter()
	svc.MountAdminRoutes(admin)

	user := &auth.Principal{UserID: "u-req", Username: "requester", Role: "user"}
	adm := &auth.Principal{UserID: "admin-1", Username: "root", Role: "admin"}

	// Admin creates announcement -> visible on portal -> admin deletes it.
	annSave := doJSONReq(t, admin, http.MethodPost, "/api/manage/announcements", map[string]any{
		"title": "System Upgrade", "content": "Maintenance tonight", "priority": 10,
	}, adm)
	if annSave.Code != http.StatusOK {
		t.Fatalf("save announcement: %d %s", annSave.Code, annSave.Body.String())
	}
	var annResp struct {
		Item community.Announcement `json:"item"`
	}
	_ = json.Unmarshal(annSave.Body.Bytes(), &annResp)

	annList := doJSONReq(t, portal, http.MethodGet, "/api/announcements", nil, nil)
	if annList.Code != http.StatusOK || !strings.Contains(annList.Body.String(), "System Upgrade") {
		t.Fatalf("portal announcements missing created item: %d %s", annList.Code, annList.Body.String())
	}

	annDel := doJSONReq(t, admin, http.MethodDelete, fmt.Sprintf("/api/manage/announcements/%d", annResp.Item.ID), nil, adm)
	if annDel.Code != http.StatusOK {
		t.Fatalf("delete announcement: %d %s", annDel.Code, annDel.Body.String())
	}

	// User submits request & feedback -> Admin updates status & replies -> User sees inbox notifications.
	reqSub := doJSONReq(t, portal, http.MethodPost, "/api/requests/submit", map[string]any{
		"tmdb_id": 3003, "media_type": "movie", "title": "Inception", "year": "2010",
	}, user)
	var reqResp struct {
		Item community.MediaRequest `json:"item"`
	}
	_ = json.Unmarshal(reqSub.Body.Bytes(), &reqResp)

	hdSave := doJSONReq(t, admin, http.MethodPost, "/api/manage/requests/hdhive-links", map[string]any{
		"tmdb_id": 3003, "season": 0, "media_type": "movie", "media_url": "https://hdhive.example/movie/inception", "media_slug": "inception",
	}, adm)
	if hdSave.Code != http.StatusOK {
		t.Fatalf("save hdhive link: %d %s", hdSave.Code, hdSave.Body.String())
	}

	hdGet := doJSONReq(t, admin, http.MethodGet, "/api/manage/requests/hdhive-links?tmdb_id=3003", nil, adm)
	if hdGet.Code != http.StatusOK || !strings.Contains(hdGet.Body.String(), "hdhive.example") {
		t.Fatalf("get hdhive link: %d %s", hdGet.Code, hdGet.Body.String())
	}

	libGet := doJSONReq(t, admin, http.MethodGet, "/api/manage/requests/library-links?tmdb_id=3003", nil, adm)
	if libGet.Code != http.StatusOK || !strings.Contains(libGet.Body.String(), "emby-3003") {
		t.Fatalf("get library links: %d %s", libGet.Code, libGet.Body.String())
	}
	libItemsGet := doJSONReq(t, admin, http.MethodGet, `/api/manage/requests/library-links?items=%5B%7B%22tmdb_id%22%3A3003%2C%22media_type%22%3A%22movie%22%2C%22title%22%3A%22Demo%22%7D%5D`, nil, adm)
	if libItemsGet.Code != http.StatusOK || !strings.Contains(libItemsGet.Body.String(), `"movie:3003":"emby-3003"`) {
		t.Fatalf("get library links via items query: %d %s", libItemsGet.Code, libItemsGet.Body.String())
	}

	stUpd := doJSONReq(t, admin, http.MethodPost, fmt.Sprintf("/api/manage/requests/%d/status", reqResp.Item.ID), map[string]any{
		"status": community.RequestStatusCompleted,
	}, adm)
	if stUpd.Code != http.StatusOK || !strings.Contains(stUpd.Body.String(), `"status_label":"completed"`) {
		t.Fatalf("update request status: %d %s", stUpd.Code, stUpd.Body.String())
	}

	fbSub := doJSONReq(t, portal, http.MethodPost, "/api/feedback/submit", map[string]any{
		"item_name": "Inception", "issue_type": "subtitle", "description": "need Chinese sub",
	}, user)
	var fbResp struct {
		Item community.UserFeedback `json:"item"`
	}
	_ = json.Unmarshal(fbSub.Body.Bytes(), &fbResp)

	fbList := doJSONReq(t, admin, http.MethodGet, "/api/manage/feedback", nil, adm)
	if fbList.Code != http.StatusOK || !strings.Contains(fbList.Body.String(), "need Chinese sub") {
		t.Fatalf("admin list feedback: %d %s", fbList.Code, fbList.Body.String())
	}

	fbReply := doJSONReq(t, admin, http.MethodPost, fmt.Sprintf("/api/manage/feedback/%d/reply", fbResp.Item.ID), map[string]any{
		"reply": "Subtitles added!", "status": "resolved",
	}, adm)
	if fbReply.Code != http.StatusOK || !strings.Contains(fbReply.Body.String(), "Subtitles added!") {
		t.Fatalf("admin reply feedback: %d %s", fbReply.Code, fbReply.Body.String())
	}

	inbox := doJSONReq(t, portal, http.MethodGet, "/api/messages/inbox", nil, user)
	if inbox.Code != http.StatusOK || !strings.Contains(inbox.Body.String(), `"unread_count":2`) {
		t.Fatalf("expected 2 unread notifications in user inbox, got %d %s", inbox.Code, inbox.Body.String())
	}
}
