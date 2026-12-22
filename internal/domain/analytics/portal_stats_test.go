package analytics

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
)

func newPortalStatsTestRouter(t *testing.T) (chi.Router, time.Time) {
	t.Helper()
	fixedNow := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	pdb := setupCompatPlaybackDB(t, fixedNow)
	pr := NewSQLitePlaybackReader(pdb)
	pr.now = func() time.Time { return fixedNow }

	svc := NewService(
		WithClock(func() time.Time { return fixedNow }),
		WithPlaybackReader(pr),
		WithPrincipalResolver(func(r *http.Request) (string, bool) {
			return r.Header.Get("X-Test-User"), r.Header.Get("X-Test-Admin") == "true"
		}),
	)
	r := chi.NewRouter()
	svc.MountPortalUserStatsRoutes(r)
	return r, fixedNow
}

func TestPortalUserStatsRoutesScopeToCurrentUser(t *testing.T) {
	r, _ := newPortalStatsTestRouter(t)

	req := httptest.NewRequest(http.MethodGet, "/api/stats/user_details?user_id=u1", nil)
	req.Header.Set("X-Test-User", "u2")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("user_details status=%d body=%s", rec.Code, rec.Body.String())
	}
	var details struct {
		Status string          `json:"status"`
		Data   UserDetailsData `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &details); err != nil {
		t.Fatalf("decode user_details: %v", err)
	}
	if details.Status != "success" || details.Data.Overview.TotalPlays != 1 {
		t.Fatalf("expected non-admin scoped to u2, got %+v", details)
	}

	adminReq := httptest.NewRequest(http.MethodGet, "/api/stats/user_details?user_id=u1", nil)
	adminReq.Header.Set("X-Test-User", "admin-1")
	adminReq.Header.Set("X-Test-Admin", "true")
	adminRec := httptest.NewRecorder()
	r.ServeHTTP(adminRec, adminReq)
	if adminRec.Code != http.StatusOK {
		t.Fatalf("admin user_details status=%d body=%s", adminRec.Code, adminRec.Body.String())
	}
	if err := json.Unmarshal(adminRec.Body.Bytes(), &details); err != nil {
		t.Fatalf("decode admin user_details: %v", err)
	}
	if details.Data.Overview.TotalPlays != 6 {
		t.Fatalf("expected admin to read u1 (6 plays), got %d", details.Data.Overview.TotalPlays)
	}

	unauthReq := httptest.NewRequest(http.MethodGet, "/api/stats/user_details?user_id=u1", nil)
	unauthRec := httptest.NewRecorder()
	r.ServeHTTP(unauthRec, unauthReq)
	if unauthRec.Code != http.StatusForbidden {
		t.Fatalf("expected empty principal to be forbidden, got %d", unauthRec.Code)
	}
}

func TestPortalUserStatsRoutesTrendUsesRequestedDimension(t *testing.T) {
	r, fixedNow := newPortalStatsTestRouter(t)
	today := fixedNow.Format("2006-01-02")
	yesterday := fixedNow.AddDate(0, 0, -1).Format("2006-01-02")

	req := httptest.NewRequest(http.MethodGet, "/api/stats/trend?dimension=day&user_id=u2", nil)
	req.Header.Set("X-Test-User", "u1")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("day trend status=%d body=%s", rec.Code, rec.Body.String())
	}
	var dayResp struct {
		Status string           `json:"status"`
		Data   map[string]int64 `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &dayResp); err != nil {
		t.Fatalf("decode day trend: %v", err)
	}
	if dayResp.Status != "success" || dayResp.Data[today] != 7200 || dayResp.Data[yesterday] != 6300 {
		t.Fatalf("unexpected day trend: %+v", dayResp)
	}
	if dayResp.Data[today] == 3600 {
		t.Fatal("trend leaked another user's play duration")
	}

	weekReq := httptest.NewRequest(http.MethodGet, "/api/stats/trend?dimension=week&user_id=u1", nil)
	weekReq.Header.Set("X-Test-User", "u1")
	weekRec := httptest.NewRecorder()
	r.ServeHTTP(weekRec, weekReq)
	if weekRec.Code != http.StatusOK {
		t.Fatalf("week trend status=%d body=%s", weekRec.Code, weekRec.Body.String())
	}
	var weekResp struct {
		Status string           `json:"status"`
		Data   map[string]int64 `json:"data"`
	}
	if err := json.Unmarshal(weekRec.Body.Bytes(), &weekResp); err != nil {
		t.Fatalf("decode week trend: %v", err)
	}
	weekKey := "2026-50"
	if weekResp.Status != "success" || weekResp.Data[weekKey] != 13500 || weekResp.Data["2026-49"] != 2700 {
		t.Fatalf("unexpected week trend: %+v", weekResp)
	}

	monthReq := httptest.NewRequest(http.MethodGet, "/api/stats/trend?dimension=month&user_id=u1", nil)
	monthReq.Header.Set("X-Test-User", "u1")
	monthRec := httptest.NewRecorder()
	r.ServeHTTP(monthRec, monthReq)
	if monthRec.Code != http.StatusOK {
		t.Fatalf("month trend status=%d body=%s", monthRec.Code, monthRec.Body.String())
	}
	var monthResp struct {
		Status string           `json:"status"`
		Data   map[string]int64 `json:"data"`
	}
	if err := json.Unmarshal(monthRec.Body.Bytes(), &monthResp); err != nil {
		t.Fatalf("decode month trend: %v", err)
	}
	if monthResp.Status != "success" || monthResp.Data["2026-12"] != 16200 || monthResp.Data["2026-11"] != 7200 {
		t.Fatalf("unexpected month trend: %+v", monthResp)
	}
}

func TestPortalDashboardAndExploreSources(t *testing.T) {
	fixedNow := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	pdb := setupCompatPlaybackDB(t, fixedNow)
	pr := NewSQLitePlaybackReader(pdb)
	pr.now = func() time.Time { return fixedNow }
	emby := &fakeEmbyProvider{
		counts: LibraryCounts{Movies: 120, Series: 45, Episodes: 6789},
		recent: []RecentMediaItem{
			{ID: "ep-1", Name: "第 1 集", Type: "Episode", SeriesID: "series-1", SeriesName: "测试剧集", SeasonIndex: 1, EpisodeIndex: 1, SeriesPrimaryImageTag: "tag-series"},
			{ID: "movie-1", Name: "测试电影", Type: "Movie", Year: 2025, ImageTag: "tag-movie"},
		},
	}
	svc := NewService(
		WithClock(func() time.Time { return fixedNow }),
		WithEmbyProvider(emby),
		WithPlaybackReader(pr),
		WithPrincipalResolver(func(r *http.Request) (string, bool) {
			return r.Header.Get("X-Test-User"), false
		}),
	)
	r := chi.NewRouter()
	svc.MountPortalUserStatsRoutes(r)

	req := httptest.NewRequest(http.MethodGet, "/api/stats/dashboard?user_id=all", nil)
	req.Header.Set("X-Test-User", "u1")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("dashboard status=%d body=%s", rec.Code, rec.Body.String())
	}
	var dash struct {
		Status string              `json:"status"`
		Data   LegacyDashboardData `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &dash); err != nil {
		t.Fatalf("decode dashboard: %v", err)
	}
	if dash.Status != "success" || dash.Data.Library.Movie != 120 || dash.Data.Library.Series != 45 || dash.Data.Library.Episode != 6789 {
		t.Fatalf("unexpected dashboard payload: %+v", dash)
	}
	if dash.Data.TotalPlays <= 0 {
		t.Fatalf("expected 30-day play totals, got %+v", dash.Data)
	}

	latest, err := svc.LatestMedia(httptest.NewRequest(http.MethodGet, "/", nil).Context(), 10)
	if err != nil {
		t.Fatalf("LatestMedia: %v", err)
	}
	if len(latest) != 2 {
		t.Fatalf("expected 2 latest cards, got %+v", latest)
	}
	if latest[0].ID != "series-1" || latest[0].EpisodeCount != 1 || latest[0].EpisodeMin == nil || *latest[0].EpisodeMin != 1 {
		t.Fatalf("episode should aggregate onto series card: %+v", latest[0])
	}
	if latest[1].ID != "movie-1" || latest[1].Type != "Movie" {
		t.Fatalf("unexpected movie latest card: %+v", latest[1])
	}

	movieTop, err := svc.TopPlayed(httptest.NewRequest(http.MethodGet, "/", nil).Context(), "movie", 10)
	if err != nil {
		t.Fatalf("TopPlayed movie: %v", err)
	}
	if len(movieTop) == 0 {
		t.Fatal("expected movie top played items")
	}
	for _, it := range movieTop {
		if it.ItemType != "Movie" {
			t.Fatalf("movie filter leaked %+v", it)
		}
	}
	episodeTop, err := svc.TopPlayed(httptest.NewRequest(http.MethodGet, "/", nil).Context(), "episode", 10)
	if err != nil {
		t.Fatalf("TopPlayed episode: %v", err)
	}
	if len(episodeTop) == 0 {
		t.Fatal("expected episode top played items")
	}
	for _, it := range episodeTop {
		if it.ItemType != "Episode" {
			t.Fatalf("episode filter leaked %+v", it)
		}
	}
}

type adultTopPlaybackStub struct {
	items []TopItemStat
}

func (s adultTopPlaybackStub) GetPlaybackTotals(context.Context, time.Time) (PlaybackTotals, error) {
	return PlaybackTotals{}, nil
}
func (s adultTopPlaybackStub) GetPlaybackTrend(context.Context, int) ([]TrendPoint, error) {
	return nil, nil
}
func (s adultTopPlaybackStub) GetTopMovies(_ context.Context, _ int, limit int) ([]TopItemStat, error) {
	if limit > 0 && len(s.items) > limit {
		return s.items[:limit], nil
	}
	return s.items, nil
}
func (s adultTopPlaybackStub) GetTopUsers(context.Context, int, int) ([]TopUserStat, error) {
	return nil, nil
}
func (s adultTopPlaybackStub) GetClientStats(context.Context, int, int) ([]ClientStat, error) {
	return nil, nil
}
func (s adultTopPlaybackStub) GetRecentHistory(context.Context, int, int, string, string) ([]PlaybackHistoryItem, int, error) {
	return nil, 0, nil
}

func TestIsAdultTitleOrCode(t *testing.T) {
	blocked := []string{
		"Jinricp 2024-02-19 01_第一季剪辑1080P60帧",
		"SOE-988 秘密捜査官の女 巨乳スパイを呑み込む淫虐の罠",
		"SONE-308 タイトル",
		"MIAB-043",
		"SSIS-001",
		"FC2-PPV-1234567",
		"fc2 ppv 98765",
		"Cospuri Special",
		"玉蒲团之偷情宝鉴",
		"蜜桃成熟时",
		"满清十大酷刑",
	}
	for _, title := range blocked {
		if !IsAdultTitleOrCode(title) {
			t.Errorf("expected IsAdultTitleOrCode(%q) == true", title)
		}
	}

	allowed := []string{
		"老江湖",
		"F1：狂飙飞车",
		"仙逆剧场版：弑仙之战",
		"X2",
		"AK-47",
		"黑袍纠察队 - s05e07 - 第 7 集",
		"有兽焉 - s01e35 - 第 35 集",
		"Spider-Man",
		"EVA-01",
	}
	for _, title := range allowed {
		if IsAdultTitleOrCode(title) {
			t.Errorf("expected IsAdultTitleOrCode(%q) == false", title)
		}
	}
}

func TestTopPlayedFiltersAdultTitlesAndAllowsLimit100(t *testing.T) {
	stub := adultTopPlaybackStub{
		items: []TopItemStat{
			{ItemID: "2181468", ItemName: "Jinricp 2024-02-19 01_第一季剪辑1080P60帧", ItemType: "Movie", PlayCount: 40},
			{ItemID: "1748496", ItemName: "老江湖", ItemType: "Movie", PlayCount: 24},
			{ItemID: "547259", ItemName: "F1：狂飙飞车", ItemType: "Movie", PlayCount: 17},
			{ItemID: "1118168", ItemName: "SOE-988 秘密捜査官の女 巨乳スパイを呑み込む淫虐の罠", ItemType: "Movie", PlayCount: 17},
		},
	}
	svc := NewService(WithPlaybackReader(stub))
	got, err := svc.TopPlayed(httptest.NewRequest(http.MethodGet, "/", nil).Context(), "movie", 100)
	if err != nil {
		t.Fatalf("TopPlayed: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("expected 2 clean movies, got %+v", got)
	}
	if got[0].ItemName != "老江湖" || got[1].ItemName != "F1：狂飙飞车" {
		t.Fatalf("unexpected clean movie order: %+v", got)
	}
}
