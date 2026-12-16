package analytics

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"
)

func TestInsightQualityReadsLegacyCacheAndAppliesIgnores(t *testing.T) {
	cachePath := filepath.Join(t.TempDir(), "quality_speed_cache.json")
	cache := `{
		"version": 1,
		"saved_at": 1797317671,
		"quality_stats": {
			"total_count": 3,
			"scan_time_str": "2026-12-15 14:43:48",
			"movies": {
				"4k": [{"Id":"m1","Name":"Dune","Year":null,"Resolution":"3840x2160","Path":"/media/m1.strm"}],
				"1080p": [],
				"720p": [],
				"sd": [{"Id":"m2","Name":"Old","Year":2020,"Resolution":"640x360","Path":"/media/m2.strm"}],
				"dolby_vision": [{"Id":"m1","Name":"Dune","Year":null,"Resolution":"3840x2160","Path":"/media/m1.strm"}],
				"hdr10": [],
				"sdr": [{"Id":"m2","Name":"Old","Year":2020,"Resolution":"640x360","Path":"/media/m2.strm"}],
				"hevc": [{"Id":"m1","Name":"Dune","Year":null,"Resolution":"3840x2160","Path":"/media/m1.strm"}],
				"h264": [],
				"av1": [],
				"other_codec": []
			}
		}
	}`
	if err := os.WriteFile(cachePath, []byte(cache), 0o644); err != nil {
		t.Fatalf("write cache: %v", err)
	}
	t.Setenv("MH_INSIGHT_QUALITY_CACHE", cachePath)
	_, r, _ := newTestCompatRouter(t, true, nil)

	rec := doJSONReq(t, r, http.MethodGet, "/api/insight/quality", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("insight/quality status=%d body=%s", rec.Code, rec.Body.String())
	}
	var qual struct {
		Status string `json:"status"`
		Data   struct {
			TotalCount  int                  `json:"total_count"`
			ScanTimeStr string               `json:"scan_time_str"`
			Movies      InsightQualityMovies `json:"movies"`
		} `json:"data"`
		Stale bool `json:"stale"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &qual); err != nil {
		t.Fatalf("decode quality: %v", err)
	}
	if qual.Status != "success" || qual.Data.TotalCount != 3 || qual.Data.ScanTimeStr != "2026-12-15 14:43:48" ||
		len(qual.Data.Movies.K4) != 1 || len(qual.Data.Movies.SD) != 1 || len(qual.Data.Movies.DolbyVision) != 1 {
		t.Fatalf("unexpected quality cache response: %s", rec.Body.String())
	}

	compactRec := doJSONReq(t, r, http.MethodGet, "/api/insight/quality?compact=1", nil)
	if compactRec.Code != http.StatusOK {
		t.Fatalf("compact insight/quality status=%d body=%s", compactRec.Code, compactRec.Body.String())
	}
	var compact struct {
		Status string `json:"status"`
		Data   struct {
			TotalCount int            `json:"total_count"`
			Counts     map[string]int `json:"counts"`
			Movies     any            `json:"movies"`
		} `json:"data"`
	}
	if err := json.Unmarshal(compactRec.Body.Bytes(), &compact); err != nil {
		t.Fatalf("decode compact quality: %v", err)
	}
	if compact.Status != "success" || compact.Data.TotalCount != 3 || compact.Data.Counts["4k"] != 1 ||
		compact.Data.Counts["sd"] != 1 || compact.Data.Counts["dolby_vision"] != 1 || compact.Data.Counts["hevc"] != 1 ||
		compact.Data.Movies != nil || compactRec.Body.Len() >= rec.Body.Len() {
		t.Fatalf("unexpected compact quality response: %s", compactRec.Body.String())
	}

	// Ignore m2 -> removed from buckets while total_count stays the legacy cache total.
	rec = doJSONReq(t, r, http.MethodPost, "/api/insight/ignore_batch", map[string]any{
		"items": []map[string]string{{"item_id": "m2", "item_name": "Old"}},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("ignore_batch status=%d body=%s", rec.Code, rec.Body.String())
	}
	rec = doJSONReq(t, r, http.MethodGet, "/api/insight/quality", nil)
	if err := json.Unmarshal(rec.Body.Bytes(), &qual); err != nil {
		t.Fatalf("decode quality after ignore: %v", err)
	}
	if qual.Data.TotalCount != 3 || len(qual.Data.Movies.SD) != 0 || len(qual.Data.Movies.SDR) != 0 || len(qual.Data.Movies.K4) != 1 {
		t.Fatalf("ignore not applied to legacy cache buckets: %s", rec.Body.String())
	}
}
