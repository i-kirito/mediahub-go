package subscription

import (
	"encoding/json"
	"net/http"
	"testing"
)

func TestCreateUnreleasedMovieAndTVSubscriptions(t *testing.T) {
	_, r, _ := newTestService(t)

	// 1. Unreleased movie with future year (integer).
	recMovieFuture := doSubReq(t, r, http.MethodPost, "/api/subscription-center/contents", map[string]any{
		"title":          "阿凡达4",
		"original_title": "Avatar 4",
		"media_type":     "movie",
		"tmdb_id":        216527,
		"year":           2029,
		"poster_path":    "/avatar4.jpg",
		"overview":       "未上映未来年份电影",
		"source_tag":     "manual",
		"status":         "active",
		"enabled":        true,
	})
	if recMovieFuture.Code != http.StatusCreated {
		t.Fatalf("unreleased future movie create = %d: %s", recMovieFuture.Code, recMovieFuture.Body.String())
	}
	var futureMovieResp struct {
		Status string              `json:"status"`
		Data   ContentSubscription `json:"data"`
	}
	if err := json.Unmarshal(recMovieFuture.Body.Bytes(), &futureMovieResp); err != nil {
		t.Fatalf("decode future movie resp: %v", err)
	}
	if futureMovieResp.Data.Year != 2029 || futureMovieResp.Data.Season != 0 || futureMovieResp.Data.Status != StatusActive || !futureMovieResp.Data.Enabled {
		t.Fatalf("unexpected future movie subscription: %+v", futureMovieResp.Data)
	}

	// 2. Unreleased movie with future release date string (YYYY-MM-DD).
	recMovieDate := doSubReq(t, r, http.MethodPost, "/api/subscription-center/contents", map[string]any{
		"title":      "沙丘：救世主",
		"media_type": "movie",
		"tmdb_id":    987654,
		"year":       "2027-12-18",
		"source_tag": "manual",
	})
	if recMovieDate.Code != http.StatusCreated {
		t.Fatalf("unreleased future-date movie create = %d: %s", recMovieDate.Code, recMovieDate.Body.String())
	}
	var futureDateResp struct {
		Data ContentSubscription `json:"data"`
	}
	_ = json.Unmarshal(recMovieDate.Body.Bytes(), &futureDateResp)
	if futureDateResp.Data.Year != 2027 {
		t.Fatalf("expected parsed year 2027 from date string, got %d", futureDateResp.Data.Year)
	}

	// 3. Unreleased movie with empty release date / empty year.
	recMovieEmptyYear := doSubReq(t, r, http.MethodPost, "/api/subscription-center/contents", map[string]any{
		"title":      "未定档科幻电影",
		"media_type": "movie",
		"tmdb_id":    987655,
		"year":       "",
		"source_tag": "manual",
	})
	if recMovieEmptyYear.Code != http.StatusCreated {
		t.Fatalf("unreleased empty-year movie create = %d: %s", recMovieEmptyYear.Code, recMovieEmptyYear.Body.String())
	}
	var emptyYearMovieResp struct {
		Data ContentSubscription `json:"data"`
	}
	_ = json.Unmarshal(recMovieEmptyYear.Body.Bytes(), &emptyYearMovieResp)
	if emptyYearMovieResp.Data.Year != 0 || emptyYearMovieResp.Data.Status != StatusActive || !emptyYearMovieResp.Data.Enabled {
		t.Fatalf("unexpected empty-year movie subscription: %+v", emptyYearMovieResp.Data)
	}

	// 4. Unreleased TV series with empty year and omitted season (defaults to season 1).
	recTVDefault := doSubReq(t, r, http.MethodPost, "/api/subscription-center/contents", map[string]any{
		"title":      "三体：黑暗森林",
		"media_type": "tv",
		"tmdb_id":    777101,
		"year":       0,
		"source_tag": "manual",
	})
	if recTVDefault.Code != http.StatusCreated {
		t.Fatalf("unreleased TV default season create = %d: %s", recTVDefault.Code, recTVDefault.Body.String())
	}
	var tvDefaultResp struct {
		Data ContentSubscription `json:"data"`
	}
	_ = json.Unmarshal(recTVDefault.Body.Bytes(), &tvDefaultResp)
	if tvDefaultResp.Data.Season != 1 || tvDefaultResp.Data.Year != 0 || tvDefaultResp.Data.Status != StatusActive || !tvDefaultResp.Data.Enabled {
		t.Fatalf("unexpected unreleased TV subscription: %+v", tvDefaultResp.Data)
	}

	// 5. Same unreleased TV series with explicit Season 2 succeeds; duplicate Season 1 returns 409 Conflict.
	recTVS2 := doSubReq(t, r, http.MethodPost, "/api/subscription-center/contents", map[string]any{
		"title":      "三体：黑暗森林",
		"media_type": "tv",
		"tmdb_id":    777101,
		"year":       2028,
		"season":     2,
		"source_tag": "manual",
	})
	if recTVS2.Code != http.StatusCreated {
		t.Fatalf("unreleased TV season 2 create = %d: %s", recTVS2.Code, recTVS2.Body.String())
	}
	recTVDup := doSubReq(t, r, http.MethodPost, "/api/subscription-center/contents", map[string]any{
		"title":      "三体：黑暗森林",
		"media_type": "tv",
		"tmdb_id":    777101,
		"season":     1,
	})
	if recTVDup.Code != http.StatusConflict {
		t.Fatalf("duplicate unreleased TV season 1 = %d, want 409 Conflict", recTVDup.Code)
	}

	// 6. GET /api/subscription-center/contents returns all 5 unreleased subscriptions.
	listRec := doSubReq(t, r, http.MethodGet, "/api/subscription-center/contents?page=1&page_size=50", nil)
	if listRec.Code != http.StatusOK {
		t.Fatalf("GET /api/subscription-center/contents = %d: %s", listRec.Code, listRec.Body.String())
	}
	var listResp struct {
		Total int                   `json:"total"`
		Items []ContentSubscription `json:"items"`
	}
	if err := json.Unmarshal(listRec.Body.Bytes(), &listResp); err != nil {
		t.Fatalf("decode list resp: %v", err)
	}
	if listResp.Total != 5 || len(listResp.Items) != 5 {
		t.Fatalf("expected 5 unreleased subscriptions, got total=%d len=%d", listResp.Total, len(listResp.Items))
	}
}
