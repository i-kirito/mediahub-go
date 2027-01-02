package library

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
)

func (s *Service) mountGapAutoFillRoutes(r interface {
	Get(string, http.HandlerFunc)
	Post(string, http.HandlerFunc)
	Put(string, http.HandlerFunc)
}) {
	r.Get("/api/gaps/auto-fill/config", s.handleGapAutoFillConfig)
	r.Post("/api/gaps/auto-fill/config", s.handleGapAutoFillConfig)
	r.Put("/api/gaps/auto-fill/config", s.handleGapAutoFillConfig)
	r.Get("/api/gaps/auto-fill/status", s.handleGapAutoFillStatus)
	r.Post("/api/gaps/auto-fill/run", s.handleGapAutoFillRun)
}

func writeGapAutoFillError(w http.ResponseWriter, code int, message string) {
	writeJSON(w, code, map[string]any{"status": "error", "message": message})
}

func (s *Service) handleGapAutoFillConfig(w http.ResponseWriter, r *http.Request) {
	cfg, err := s.loadGapAutoFillConfig(r.Context())
	if r.Method == http.MethodPost || r.Method == http.MethodPut {
		if err != nil {
			writeGapAutoFillError(w, http.StatusServiceUnavailable, "巡检配置读取失败")
			return
		}
		raw, readErr := io.ReadAll(http.MaxBytesReader(w, r.Body, 16<<10))
		if readErr != nil {
			writeGapAutoFillError(w, http.StatusBadRequest, "巡检配置格式错误")
			return
		}
		if cfg, err = applyGapAutoFillConfigJSON(cfg, raw); err != nil {
			writeGapAutoFillError(w, http.StatusBadRequest, "巡检配置格式错误")
			return
		}
		if err = cfg.validate(); err != nil {
			writeGapAutoFillError(w, http.StatusBadRequest, err.Error())
			return
		}
		if s.dbWriter == nil || s.writeKVMap(r.Context(), gapAutoFillConfigKey, cfg) != nil {
			writeGapAutoFillError(w, http.StatusServiceUnavailable, "巡检配置保存失败")
			return
		}
		worker := &s.autoFill
		worker.mu.Lock()
		select {
		case worker.wake <- struct{}{}:
		default:
		}
		worker.mu.Unlock()
	}
	if err != nil {
		writeGapAutoFillError(w, http.StatusServiceUnavailable, "巡检配置读取失败")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "success", "data": cfg})
}

func (s *Service) handleGapAutoFillStatus(w http.ResponseWriter, r *http.Request) {
	cfg, err := s.loadGapAutoFillConfig(r.Context())
	if err != nil {
		writeGapAutoFillError(w, http.StatusServiceUnavailable, "巡检配置读取失败")
		return
	}
	history, err := s.gapAutoFillHistory(r.Context())
	if err != nil {
		writeGapAutoFillError(w, http.StatusServiceUnavailable, "巡检历史读取失败")
		return
	}
	worker := &s.autoFill
	worker.mu.Lock()
	running, next := worker.runDone != nil, worker.next
	worker.mu.Unlock()
	var last, nextAt any
	if len(history) != 0 {
		last = history[0]
	}
	if cfg.Enabled && !next.IsZero() {
		nextAt = next.UTC()
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "success", "data": map[string]any{
		"config": cfg, "running": running, "last_run": last, "next_run_at": nextAt, "history": history,
	}})
}

func (s *Service) handleGapAutoFillRun(w http.ResponseWriter, r *http.Request) {
	var input struct {
		DryRun   bool   `json:"dry_run"`
		SeriesID string `json:"series_id"`
		Season   *int   `json:"season"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&input); err != nil && !errors.Is(err, io.EOF) {
		writeGapAutoFillError(w, http.StatusBadRequest, "巡检请求格式错误")
		return
	}
	input.SeriesID = strings.TrimSpace(input.SeriesID)
	if input.SeriesID != "" && !safeGapIDRe.MatchString(input.SeriesID) {
		writeGapAutoFillError(w, http.StatusBadRequest, "无效的剧集标识")
		return
	}
	if input.Season != nil && *input.Season < 0 {
		writeGapAutoFillError(w, http.StatusBadRequest, "无效的季号")
		return
	}
	cfg, err := s.loadGapAutoFillConfig(r.Context())
	if err != nil {
		writeGapAutoFillError(w, http.StatusServiceUnavailable, "巡检配置读取失败")
		return
	}
	ctx, finish, err := s.beginGapAutoFillRun()
	if errors.Is(err, errGapAutoFillBusy) {
		writeGapAutoFillError(w, http.StatusConflict, err.Error())
		return
	}
	if err != nil {
		writeGapAutoFillError(w, http.StatusServiceUnavailable, "巡检服务尚未就绪")
		return
	}
	if s.gapAutoFillDryRun(ctx, input.DryRun) {
		defer finish()
		run := s.executeGapAutoFillSelection(ctx, cfg, true, input.SeriesID, input.Season)
		writeJSON(w, http.StatusOK, map[string]any{"status": "success", "data": run})
		return
	}
	go func() {
		defer finish()
		s.executeGapAutoFillSelection(ctx, cfg, false, input.SeriesID, input.Season)
	}()
	writeJSON(w, http.StatusAccepted, map[string]any{"status": "success", "data": map[string]bool{"running": true}})
}

var errGapCacheEmpty = errors.New("尚无 FBZ 缺集缓存，请先刷新缺集列表")

func (s *Service) gapAutoFillRows(ctx context.Context, native, dry bool) ([]GapRecord, error) {
	if s.dbReader == nil {
		return nil, ErrDependencyNotConfigured
	}
	var rows []GapRecord
	if native {
		if dry {
			s.fbzCache.mu.Lock()
			rows = slices.Clone(s.fbzCache.rows)
			s.fbzCache.mu.Unlock()
			if rows == nil {
				return nil, errGapCacheEmpty
			}
		} else {
			var err error
			rows, _, _, err = s.rawFBZGaps(ctx, false)
			if err != nil {
				return nil, err
			}
		}
	} else {
		for offset := 0; ; {
			page, total, err := s.store.ListGapRecords(ctx, GapListFilter{Limit: maxPageLimit, Offset: offset})
			if err != nil {
				return nil, err
			}
			rows = append(rows, page...)
			offset += len(page)
			if offset >= total || len(page) == 0 {
				break
			}
		}
	}

	// Read local ignore decisions with error propagation before an unattended transfer.
	ignored, err := s.dbReader.QueryContext(ctx, "SELECT series_id, season_number, episode_number, status FROM gap_records WHERE status IN (1,2)")
	if err != nil {
		return nil, err
	}
	blockedSeries := map[string]bool{}
	blocked := map[gapEpisodeKey]int{}
	for ignored.Next() {
		var k gapEpisodeKey
		var status int
		if err = ignored.Scan(&k.series, &k.season, &k.episode, &status); err != nil {
			ignored.Close()
			return nil, err
		}
		if k.season < 0 || k.episode < 0 {
			blockedSeries[k.series] = true
		} else {
			blocked[k] = status
		}
	}
	err = ignored.Err()
	ignored.Close()
	if err != nil {
		return nil, err
	}
	perfect, err := s.dbReader.QueryContext(ctx, "SELECT series_id FROM gap_perfect_series WHERE series_id IS NOT NULL")
	if err != nil {
		return nil, err
	}
	defer perfect.Close()
	for perfect.Next() {
		var id string
		if err = perfect.Scan(&id); err != nil {
			return nil, err
		}
		blockedSeries[id] = true
	}
	if err = perfect.Err(); err != nil {
		return nil, err
	}
	rows = slices.DeleteFunc(rows, func(row GapRecord) bool { return blockedSeries[row.SeriesID] })
	for i, row := range rows {
		if status := blocked[episodeKey(row)]; status != 0 {
			rows[i].Status = status
		}
	}
	return rows, nil
}
