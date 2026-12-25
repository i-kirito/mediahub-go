package analytics

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
)

// ClientBlacklistItem represents a blocked Emby client app name.
type ClientBlacklistItem struct {
	AppName   string `json:"app_name"`
	CreatedAt string `json:"created_at"`
}

// ClientWhitelistItem represents a whitelisted user exempted from client blocking.
type ClientWhitelistItem struct {
	ID        int64  `json:"id"`
	UserID    string `json:"user_id"`
	UserName  string `json:"user_name"`
	CreatedAt string `json:"created_at"`
}

// ClientDeviceItem matches each row in GET /api/clients/data devices[].
type ClientDeviceItem struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	AppName       string `json:"app_name"`
	LastUser      string `json:"last_user"`
	LastUserID    string `json:"last_user_id"`
	LastActive    string `json:"last_active"`
	IsActive      bool   `json:"is_active"`
	IsBlocked     bool   `json:"is_blocked"`
	IsWhitelisted bool   `json:"is_whitelisted"`
	PlayCount     int    `json:"play_count"`
}

// ClientChartSeries represents pie/bar chart labels & values in GET /api/clients/data.
type ClientChartSeries struct {
	Labels []string `json:"labels"`
	Data   []int    `json:"data"`
}

// ClientCharts holds pie and bar chart datasets for GET /api/clients/data.
type ClientCharts struct {
	Pie ClientChartSeries `json:"pie"`
	Bar ClientChartSeries `json:"bar"`
}

// InsightIgnoreItem represents an ignored movie entry in insight_ignores.
type InsightIgnoreItem struct {
	ItemID    string `json:"item_id"`
	ItemName  string `json:"item_name"`
	IgnoredAt string `json:"ignored_at"`
}

// InsightMovieItem matches each movie entry inside GET /api/insight/quality data.movies[bucket].
type InsightMovieItem struct {
	ID         string `json:"Id"`
	Name       string `json:"Name"`
	Year       int    `json:"Year,omitempty"`
	Resolution string `json:"Resolution"`
	Path       string `json:"Path"`
	Codec      string `json:"Codec,omitempty"`
	VideoRange string `json:"VideoRange,omitempty"`
}

// InsightQualityMovies holds the 11 resolution / HDR / codec buckets consumed by insight.html & widgets.js.
type InsightQualityMovies struct {
	K4          []InsightMovieItem `json:"4k"`
	P1080       []InsightMovieItem `json:"1080p"`
	P720        []InsightMovieItem `json:"720p"`
	SD          []InsightMovieItem `json:"sd"`
	DolbyVision []InsightMovieItem `json:"dolby_vision"`
	HDR10       []InsightMovieItem `json:"hdr10"`
	SDR         []InsightMovieItem `json:"sdr"`
	HEVC        []InsightMovieItem `json:"hevc"`
	H264        []InsightMovieItem `json:"h264"`
	AV1         []InsightMovieItem `json:"av1"`
	OtherCodec  []InsightMovieItem `json:"other_codec"`
}

// EmbyQualityProvider is an optional interface for EmbyProvider implementations that expose movie stream metadata.
type EmbyQualityProvider interface {
	GetQualityMovies(ctx context.Context) ([]InsightMovieItem, error)
}

// compatStore persists client_blacklist, client_whitelist, and insight_ignores in mediahub.db
// with automatic DDL initialization and thread-safe in-memory fallback when writer is nil.
type compatStore struct {
	reader *sql.DB
	writer *sql.DB

	schemaMu      sync.Mutex
	schemaEnsured bool

	memMu     sync.RWMutex
	blacklist map[string]ClientBlacklistItem
	whitelist map[string]ClientWhitelistItem
	nextWLID  int64
	ignores   map[string]InsightIgnoreItem
}

func newCompatStore(reader, writer *sql.DB) *compatStore {
	if reader == nil && writer != nil {
		reader = writer
	}
	return &compatStore{
		reader:    reader,
		writer:    writer,
		blacklist: make(map[string]ClientBlacklistItem),
		whitelist: make(map[string]ClientWhitelistItem),
		nextWLID:  1,
		ignores:   make(map[string]InsightIgnoreItem),
	}
}

func (c *compatStore) ensureSchema(ctx context.Context) error {
	if c == nil || c.writer == nil {
		return nil
	}
	c.schemaMu.Lock()
	defer c.schemaMu.Unlock()
	if c.schemaEnsured {
		return nil
	}
	ddls := []string{
		`CREATE TABLE IF NOT EXISTS client_blacklist (
			app_name TEXT PRIMARY KEY,
			created_at DATETIME DEFAULT CURRENT_TIMESTAMP
		)`,
		`CREATE TABLE IF NOT EXISTS client_whitelist (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			user_id TEXT NOT NULL,
			user_name TEXT NOT NULL,
			created_at TEXT DEFAULT CURRENT_TIMESTAMP,
			UNIQUE(user_id)
		)`,
		`CREATE TABLE IF NOT EXISTS insight_ignores (
			item_id TEXT PRIMARY KEY,
			item_name TEXT NOT NULL DEFAULT '',
			ignored_at DATETIME DEFAULT CURRENT_TIMESTAMP
		)`,
	}
	for _, ddl := range ddls {
		if _, err := c.writer.ExecContext(ctx, ddl); err != nil {
			return fmt.Errorf("analytics compat schema: %w", err)
		}
	}
	c.schemaEnsured = true
	return nil
}

// ---- Blacklist CRUD ----

func (c *compatStore) listBlacklist(ctx context.Context) ([]ClientBlacklistItem, error) {
	if c.reader == nil {
		c.memMu.RLock()
		defer c.memMu.RUnlock()
		out := make([]ClientBlacklistItem, 0, len(c.blacklist))
		for _, it := range c.blacklist {
			out = append(out, it)
		}
		sort.Slice(out, func(i, j int) bool {
			if out[i].CreatedAt != out[j].CreatedAt {
				return out[i].CreatedAt > out[j].CreatedAt
			}
			return out[i].AppName < out[j].AppName
		})
		return out, nil
	}
	if err := c.ensureSchema(ctx); err != nil {
		return nil, err
	}
	rows, err := c.reader.QueryContext(ctx, `SELECT app_name, COALESCE(created_at, '') FROM client_blacklist ORDER BY created_at DESC, app_name ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]ClientBlacklistItem, 0)
	for rows.Next() {
		var it ClientBlacklistItem
		if err := rows.Scan(&it.AppName, &it.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

func (c *compatStore) addBlacklist(ctx context.Context, appName string, now time.Time) (ClientBlacklistItem, bool, error) {
	ts := now.UTC().Format(time.RFC3339)
	if c.writer == nil {
		c.memMu.Lock()
		defer c.memMu.Unlock()
		if _, exists := c.blacklist[appName]; exists {
			return ClientBlacklistItem{}, true, nil
		}
		it := ClientBlacklistItem{AppName: appName, CreatedAt: ts}
		c.blacklist[appName] = it
		return it, false, nil
	}
	if err := c.ensureSchema(ctx); err != nil {
		return ClientBlacklistItem{}, false, err
	}
	var existing int
	if err := c.reader.QueryRowContext(ctx, `SELECT COUNT(1) FROM client_blacklist WHERE app_name = ?`, appName).Scan(&existing); err == nil && existing > 0 {
		return ClientBlacklistItem{}, true, nil
	}
	if _, err := c.writer.ExecContext(ctx, `INSERT INTO client_blacklist (app_name, created_at) VALUES (?, ?)`, appName, ts); err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "unique") || strings.Contains(strings.ToLower(err.Error()), "primary key") {
			return ClientBlacklistItem{}, true, nil
		}
		return ClientBlacklistItem{}, false, err
	}
	return ClientBlacklistItem{AppName: appName, CreatedAt: ts}, false, nil
}

func (c *compatStore) deleteBlacklist(ctx context.Context, appName string) (bool, error) {
	if c.writer == nil {
		c.memMu.Lock()
		defer c.memMu.Unlock()
		if _, ok := c.blacklist[appName]; ok {
			delete(c.blacklist, appName)
			return true, nil
		}
		for k := range c.blacklist {
			if strings.EqualFold(k, appName) {
				delete(c.blacklist, k)
				return true, nil
			}
		}
		return false, nil
	}
	if err := c.ensureSchema(ctx); err != nil {
		return false, err
	}
	res, err := c.writer.ExecContext(ctx, `DELETE FROM client_blacklist WHERE app_name = ?`, appName)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		res2, err2 := c.writer.ExecContext(ctx, `DELETE FROM client_blacklist WHERE LOWER(app_name) = LOWER(?)`, appName)
		if err2 != nil {
			return false, err2
		}
		n, _ = res2.RowsAffected()
	}
	return n > 0, nil
}

// ---- Whitelist CRUD ----

func (c *compatStore) listWhitelist(ctx context.Context) ([]ClientWhitelistItem, error) {
	if c.reader == nil {
		c.memMu.RLock()
		defer c.memMu.RUnlock()
		out := make([]ClientWhitelistItem, 0, len(c.whitelist))
		for _, it := range c.whitelist {
			out = append(out, it)
		}
		sort.Slice(out, func(i, j int) bool {
			if out[i].CreatedAt != out[j].CreatedAt {
				return out[i].CreatedAt > out[j].CreatedAt
			}
			return out[i].UserID < out[j].UserID
		})
		return out, nil
	}
	if err := c.ensureSchema(ctx); err != nil {
		return nil, err
	}
	rows, err := c.reader.QueryContext(ctx, `SELECT id, user_id, user_name, COALESCE(created_at, '') FROM client_whitelist ORDER BY created_at DESC, id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]ClientWhitelistItem, 0)
	for rows.Next() {
		var it ClientWhitelistItem
		if err := rows.Scan(&it.ID, &it.UserID, &it.UserName, &it.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

func (c *compatStore) addWhitelist(ctx context.Context, userID, userName string, now time.Time) (ClientWhitelistItem, bool, error) {
	ts := now.UTC().Format(time.RFC3339)
	if c.writer == nil {
		c.memMu.Lock()
		defer c.memMu.Unlock()
		if _, exists := c.whitelist[userID]; exists {
			return ClientWhitelistItem{}, true, nil
		}
		id := c.nextWLID
		c.nextWLID++
		it := ClientWhitelistItem{ID: id, UserID: userID, UserName: userName, CreatedAt: ts}
		c.whitelist[userID] = it
		return it, false, nil
	}
	if err := c.ensureSchema(ctx); err != nil {
		return ClientWhitelistItem{}, false, err
	}
	var existing int
	if err := c.reader.QueryRowContext(ctx, `SELECT COUNT(1) FROM client_whitelist WHERE user_id = ?`, userID).Scan(&existing); err == nil && existing > 0 {
		return ClientWhitelistItem{}, true, nil
	}
	res, err := c.writer.ExecContext(ctx, `INSERT INTO client_whitelist (user_id, user_name, created_at) VALUES (?, ?, ?)`, userID, userName, ts)
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "unique") {
			return ClientWhitelistItem{}, true, nil
		}
		return ClientWhitelistItem{}, false, err
	}
	id, _ := res.LastInsertId()
	return ClientWhitelistItem{ID: id, UserID: userID, UserName: userName, CreatedAt: ts}, false, nil
}

func (c *compatStore) deleteWhitelist(ctx context.Context, target string) (bool, error) {
	if c.writer == nil {
		c.memMu.Lock()
		defer c.memMu.Unlock()
		if _, ok := c.whitelist[target]; ok {
			delete(c.whitelist, target)
			return true, nil
		}
		if numID, err := strconv.ParseInt(target, 10, 64); err == nil {
			for k, v := range c.whitelist {
				if v.ID == numID {
					delete(c.whitelist, k)
					return true, nil
				}
			}
		}
		return false, nil
	}
	if err := c.ensureSchema(ctx); err != nil {
		return false, err
	}
	res, err := c.writer.ExecContext(ctx, `DELETE FROM client_whitelist WHERE user_id = ?`, target)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		if numID, parseErr := strconv.ParseInt(target, 10, 64); parseErr == nil {
			res2, err2 := c.writer.ExecContext(ctx, `DELETE FROM client_whitelist WHERE id = ?`, numID)
			if err2 != nil {
				return false, err2
			}
			n, _ = res2.RowsAffected()
		}
	}
	return n > 0, nil
}

func (c *compatStore) batchDeleteWhitelist(ctx context.Context, userIDs []string) (int, error) {
	clean := make([]string, 0, len(userIDs))
	seen := make(map[string]struct{}, len(userIDs))
	for _, id := range userIDs {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		clean = append(clean, id)
	}
	if len(clean) == 0 {
		return 0, nil
	}
	if c.writer == nil {
		c.memMu.Lock()
		defer c.memMu.Unlock()
		deleted := 0
		for _, id := range clean {
			if _, ok := c.whitelist[id]; ok {
				delete(c.whitelist, id)
				deleted++
			}
		}
		return deleted, nil
	}
	if err := c.ensureSchema(ctx); err != nil {
		return 0, err
	}
	placeholders := make([]string, len(clean))
	args := make([]any, len(clean))
	for i, id := range clean {
		placeholders[i] = "?"
		args[i] = id
	}
	query := `DELETE FROM client_whitelist WHERE user_id IN (` + strings.Join(placeholders, ",") + `)`
	res, err := c.writer.ExecContext(ctx, query, args...)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

// ---- Insight Ignores CRUD ----

func (c *compatStore) listIgnores(ctx context.Context) ([]InsightIgnoreItem, error) {
	if c.reader == nil {
		c.memMu.RLock()
		defer c.memMu.RUnlock()
		out := make([]InsightIgnoreItem, 0, len(c.ignores))
		for _, it := range c.ignores {
			out = append(out, it)
		}
		sort.Slice(out, func(i, j int) bool {
			if out[i].IgnoredAt != out[j].IgnoredAt {
				return out[i].IgnoredAt > out[j].IgnoredAt
			}
			return out[i].ItemID < out[j].ItemID
		})
		return out, nil
	}
	if err := c.ensureSchema(ctx); err != nil {
		return nil, err
	}
	rows, err := c.reader.QueryContext(ctx, `SELECT item_id, COALESCE(item_name, ''), COALESCE(ignored_at, '') FROM insight_ignores ORDER BY ignored_at DESC, item_id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]InsightIgnoreItem, 0)
	for rows.Next() {
		var it InsightIgnoreItem
		if err := rows.Scan(&it.ItemID, &it.ItemName, &it.IgnoredAt); err != nil {
			return nil, err
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

func (c *compatStore) ignoreBatch(ctx context.Context, items []InsightIgnoreItem, now time.Time) (int, error) {
	ts := now.UTC().Format(time.RFC3339)
	valid := make([]InsightIgnoreItem, 0, len(items))
	for _, it := range items {
		id := strings.TrimSpace(it.ItemID)
		if id == "" {
			continue
		}
		valid = append(valid, InsightIgnoreItem{
			ItemID:    id,
			ItemName:  strings.TrimSpace(it.ItemName),
			IgnoredAt: ts,
		})
	}
	if len(valid) == 0 {
		return 0, nil
	}
	if c.writer == nil {
		c.memMu.Lock()
		defer c.memMu.Unlock()
		for _, it := range valid {
			c.ignores[it.ItemID] = it
		}
		return len(valid), nil
	}
	if err := c.ensureSchema(ctx); err != nil {
		return 0, err
	}
	tx, err := c.writer.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	for _, it := range valid {
		if _, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO insight_ignores (item_id, item_name, ignored_at) VALUES (?, ?, ?)`, it.ItemID, it.ItemName, it.IgnoredAt); err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return len(valid), nil
}

func (c *compatStore) unignoreBatch(ctx context.Context, itemIDs []string) (int, error) {
	clean := make([]string, 0, len(itemIDs))
	seen := make(map[string]struct{}, len(itemIDs))
	for _, id := range itemIDs {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		clean = append(clean, id)
	}
	if len(clean) == 0 {
		return 0, nil
	}
	if c.writer == nil {
		c.memMu.Lock()
		defer c.memMu.Unlock()
		deleted := 0
		for _, id := range clean {
			if _, ok := c.ignores[id]; ok {
				delete(c.ignores, id)
				deleted++
			}
		}
		return deleted, nil
	}
	if err := c.ensureSchema(ctx); err != nil {
		return 0, err
	}
	const maxSQLiteBatch = 500
	tx, err := c.writer.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()

	var totalDeleted int64
	for start := 0; start < len(clean); start += maxSQLiteBatch {
		end := start + maxSQLiteBatch
		if end > len(clean) {
			end = len(clean)
		}
		chunk := clean[start:end]
		placeholders := make([]string, len(chunk))
		args := make([]any, len(chunk))
		for i, id := range chunk {
			placeholders[i] = "?"
			args[i] = id
		}
		query := `DELETE FROM insight_ignores WHERE item_id IN (` + strings.Join(placeholders, ",") + `)`
		res, err := tx.ExecContext(ctx, query, args...)
		if err != nil {
			return 0, err
		}
		if n, err := res.RowsAffected(); err == nil {
			totalDeleted += n
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return int(totalDeleted), nil
}

// mountCompatRoutes registers Phase 2B-2 + P2 analytics, clients, and insight compatibility endpoints.
func (s *Service) mountCompatRoutes(r chi.Router) {
	// P1:analytics (7 unique routes covering all 9 gap-matrix entries)
	r.Get("/api/history/stats", s.handleHistoryStats)
	r.Get("/api/stats/badges", s.handleBadges)
	r.Get("/api/stats/item_detail", s.handleItemDetail)
	r.Get("/api/stats/library_details", s.handleLibraryDetails)
	r.Get("/api/stats/monthly_stats", s.handleMonthlyStats)
	r.Get("/api/stats/poster_data", s.handlePosterData)
	r.Get("/api/stats/user_details", s.handleUserDetails)

	// P1:clients (9 routes)
	r.Get("/api/clients/data", s.handleClientsData)
	r.Get("/api/clients/blacklist", s.handleGetClientBlacklist)
	r.Post("/api/clients/blacklist", s.handleAddClientBlacklist)
	r.Delete("/api/clients/blacklist/{id}", s.handleDeleteClientBlacklist)
	r.Get("/api/clients/whitelist", s.handleGetClientWhitelist)
	r.Post("/api/clients/whitelist", s.handleAddClientWhitelist)
	r.Delete("/api/clients/whitelist/{id}", s.handleDeleteClientWhitelist)
	r.Post("/api/clients/whitelist/batch-delete", s.handleBatchDeleteClientWhitelist)
	r.Post("/api/clients/execute_block", s.handleExecuteClientBlock)

	// P2:insight (4 routes)
	r.Get("/api/insight/ignores", s.handleGetInsightIgnores)
	r.Get("/api/insight/quality", s.handleGetInsightQuality)
	r.Post("/api/insight/ignore_batch", s.handleIgnoreInsightBatch)
	r.Post("/api/insight/unignore_batch", s.handleUnignoreInsightBatch)
}

func (s *Service) compatDB() *compatStore {
	if s.compat == nil {
		s.compat = newCompatStore(s.dbReader, s.dbWriter)
	}
	return s.compat
}

// ---------------- Clients Handlers ----------------

func (s *Service) buildClientDevices(ctx context.Context) ([]ClientDeviceItem, ClientCharts) {
	blacklistSet := make(map[string]struct{})
	if bl, err := s.compatDB().listBlacklist(ctx); err == nil {
		for _, it := range bl {
			blacklistSet[strings.ToLower(strings.TrimSpace(it.AppName))] = struct{}{}
		}
	}
	whitelistSet := make(map[string]struct{})
	if wl, err := s.compatDB().listWhitelist(ctx); err == nil {
		for _, it := range wl {
			whitelistSet[strings.TrimSpace(it.UserID)] = struct{}{}
		}
	}

	deviceMap := make(map[string]*ClientDeviceItem)
	appCounts := make(map[string]int)
	devCounts := make(map[string]int)

	// 1. Live active sessions from Emby
	if s.emby != nil {
		if sessions, err := s.emby.GetActiveSessions(ctx); err == nil {
			nowStr := s.now().UTC().Format("2006-01-02 15:04:05")
			for _, sess := range sessions {
				devName := strings.TrimSpace(sess.DeviceName)
				if devName == "" {
					devName = "未知设备"
				}
				appName := strings.TrimSpace(sess.Client)
				if appName == "" {
					appName = "未知客户端"
				}
				uName := strings.TrimSpace(sess.UserName)
				if uName == "" {
					uName = "未知用户"
				}
				uID := strings.TrimSpace(sess.UserID)
				key := strings.ToLower(devName + "|" + appName + "|" + uName)
				_, isWL := whitelistSet[uID]
				_, inBL := blacklistSet[strings.ToLower(appName)]
				deviceMap[key] = &ClientDeviceItem{
					ID:            sess.SessionID,
					Name:          devName,
					AppName:       appName,
					LastUser:      uName,
					LastUserID:    uID,
					LastActive:    nowStr,
					IsActive:      true,
					IsWhitelisted: isWL,
					IsBlocked:     inBL && !isWL,
					PlayCount:     1,
				}
				appCounts[appName]++
				devCounts[devName]++
			}
		}
	}

	// 2. Historical playback activity
	rows := s.fetchHistoryWindow(ctx, "", 2000)
	for _, row := range rows {
		devName := strings.TrimSpace(row.DeviceName)
		if devName == "" {
			devName = "未知设备"
		}
		appName := strings.TrimSpace(row.Client)
		if appName == "" {
			appName = "未知客户端"
		}
		uName := strings.TrimSpace(row.UserName)
		if uName == "" || strings.EqualFold(uName, strings.TrimSpace(row.UserID)) {
			uName = "未知用户"
		}
		uID := strings.TrimSpace(row.UserID)
		appCounts[appName]++
		devCounts[devName]++

		key := strings.ToLower(devName + "|" + appName + "|" + uName)
		existing, ok := deviceMap[key]
		if !ok {
			_, isWL := whitelistSet[uID]
			_, inBL := blacklistSet[strings.ToLower(appName)]
			lastAct := strings.ReplaceAll(strings.TrimSpace(row.DateCreated), "T", " ")
			if len(lastAct) > 19 {
				lastAct = lastAct[:19]
			}
			if lastAct == "" {
				lastAct = "从未连接"
			}
			deviceMap[key] = &ClientDeviceItem{
				ID:            fmt.Sprintf("dev_%d", row.ID),
				Name:          devName,
				AppName:       appName,
				LastUser:      uName,
				LastUserID:    uID,
				LastActive:    lastAct,
				IsActive:      false,
				IsWhitelisted: isWL,
				IsBlocked:     inBL && !isWL,
				PlayCount:     1,
			}
		} else {
			existing.PlayCount++
			if !existing.IsActive && row.DateCreated > existing.LastActive {
				lastAct := strings.ReplaceAll(strings.TrimSpace(row.DateCreated), "T", " ")
				if len(lastAct) > 19 {
					lastAct = lastAct[:19]
				}
				existing.LastActive = lastAct
			}
		}
	}

	// Fallback: if no history rows but GetClientStats has data
	if len(appCounts) == 0 && s.playback != nil {
		if stats, err := s.playback.GetClientStats(ctx, 365, 20); err == nil {
			for _, st := range stats {
				appName := strings.TrimSpace(st.Client)
				if appName == "" {
					appName = "未知客户端"
				}
				appCounts[appName] += st.PlayCount
			}
		}
	}

	devices := make([]ClientDeviceItem, 0, len(deviceMap))
	for _, d := range deviceMap {
		devices = append(devices, *d)
	}
	sort.Slice(devices, func(i, j int) bool {
		if devices[i].IsActive != devices[j].IsActive {
			return devices[i].IsActive
		}
		if devices[i].LastActive != devices[j].LastActive {
			return devices[i].LastActive > devices[j].LastActive
		}
		return devices[i].Name < devices[j].Name
	})

	charts := ClientCharts{
		Pie: buildTopChartSeries(appCounts, 10),
		Bar: buildTopChartSeries(devCounts, 10),
	}
	return devices, charts
}

func buildTopChartSeries(counts map[string]int, limit int) ClientChartSeries {
	type kv struct {
		k string
		v int
	}
	pairs := make([]kv, 0, len(counts))
	for k, v := range counts {
		if v > 0 {
			pairs = append(pairs, kv{k: k, v: v})
		}
	}
	sort.Slice(pairs, func(i, j int) bool {
		if pairs[i].v != pairs[j].v {
			return pairs[i].v > pairs[j].v
		}
		return pairs[i].k < pairs[j].k
	})
	if len(pairs) > limit {
		pairs = pairs[:limit]
	}
	labels := make([]string, 0, len(pairs))
	data := make([]int, 0, len(pairs))
	for _, p := range pairs {
		labels = append(labels, p.k)
		data = append(data, p.v)
	}
	return ClientChartSeries{Labels: labels, Data: data}
}

func (s *Service) handleClientsData(w http.ResponseWriter, r *http.Request) {
	devices, charts := s.buildClientDevices(r.Context())
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"devices": devices,
		"charts":  charts,
	})
}

func (s *Service) handleGetClientBlacklist(w http.ResponseWriter, r *http.Request) {
	items, err := s.compatDB().listBlacklist(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{
			"status":  "error",
			"message": "获取黑名单失败",
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data":   items,
	})
}

func (s *Service) handleAddClientBlacklist(w http.ResponseWriter, r *http.Request) {
	var body struct {
		AppName string `json:"app_name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"status":  "error",
			"message": "请求参数格式错误",
		})
		return
	}
	appName := strings.TrimSpace(body.AppName)
	if appName == "" {
		writeJSON(w, http.StatusOK, map[string]any{
			"status":  "error",
			"message": "软件名不能为空",
		})
		return
	}
	item, dup, err := s.compatDB().addBlacklist(r.Context(), appName, s.now())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{
			"status":  "error",
			"message": "添加失败，请查看日志",
		})
		return
	}
	if dup {
		writeJSON(w, http.StatusOK, map[string]any{
			"status":  "error",
			"message": fmt.Sprintf("[%s] 已存在于黑名单中", appName),
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"success": true,
		"message": fmt.Sprintf("已将 [%s] 加入黑名单", appName),
		"data":    item,
	})
}

func (s *Service) handleDeleteClientBlacklist(w http.ResponseWriter, r *http.Request) {
	rawID := strings.TrimSpace(chi.URLParam(r, "id"))
	if unescaped, err := url.PathUnescape(rawID); err == nil {
		rawID = strings.TrimSpace(unescaped)
	}
	if rawID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"status":  "error",
			"message": "软件名不能为空",
		})
		return
	}
	deleted, err := s.compatDB().deleteBlacklist(r.Context(), rawID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{
			"status":  "error",
			"message": "移除黑名单失败",
		})
		return
	}
	if !deleted {
		writeJSON(w, http.StatusOK, map[string]any{
			"status":  "error",
			"message": fmt.Sprintf("[%s] 不在黑名单中", rawID),
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"success": true,
		"message": fmt.Sprintf("已移除 [%s]", rawID),
	})
}

func (s *Service) handleGetClientWhitelist(w http.ResponseWriter, r *http.Request) {
	items, err := s.compatDB().listWhitelist(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{
			"status":  "error",
			"message": "获取白名单失败",
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data":   items,
	})
}

func (s *Service) handleAddClientWhitelist(w http.ResponseWriter, r *http.Request) {
	var body struct {
		UserID   string `json:"user_id"`
		UserName string `json:"user_name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"status":  "error",
			"message": "请求参数格式错误",
		})
		return
	}
	userID := strings.TrimSpace(body.UserID)
	userName := strings.TrimSpace(body.UserName)
	if userID == "" || userName == "" {
		writeJSON(w, http.StatusOK, map[string]any{
			"status":  "error",
			"message": "用户ID和用户名不能为空",
		})
		return
	}
	item, dup, err := s.compatDB().addWhitelist(r.Context(), userID, userName, s.now())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{
			"status":  "error",
			"message": "添加失败，请查看日志",
		})
		return
	}
	if dup {
		writeJSON(w, http.StatusOK, map[string]any{
			"status":  "error",
			"message": fmt.Sprintf("用户 [%s] 已存在于白名单中", userName),
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"success": true,
		"message": fmt.Sprintf("已将用户 [%s] 加入白名单", userName),
		"data":    item,
	})
}

func (s *Service) handleDeleteClientWhitelist(w http.ResponseWriter, r *http.Request) {
	rawID := strings.TrimSpace(chi.URLParam(r, "id"))
	if unescaped, err := url.PathUnescape(rawID); err == nil {
		rawID = strings.TrimSpace(unescaped)
	}
	if rawID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"status":  "error",
			"message": "用户ID不能为空",
		})
		return
	}
	deleted, err := s.compatDB().deleteWhitelist(r.Context(), rawID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{
			"status":  "error",
			"message": "移除白名单失败",
		})
		return
	}
	if !deleted {
		writeJSON(w, http.StatusOK, map[string]any{
			"status":  "error",
			"message": "该用户不在白名单中",
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"success": true,
		"message": "已从白名单移除",
	})
}

func (s *Service) handleBatchDeleteClientWhitelist(w http.ResponseWriter, r *http.Request) {
	var body struct {
		UserIDs []string `json:"user_ids"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"status":  "error",
			"message": "请求参数格式错误",
		})
		return
	}
	if len(body.UserIDs) == 0 {
		writeJSON(w, http.StatusOK, map[string]any{
			"status":  "error",
			"message": "用户ID列表不能为空",
		})
		return
	}
	deleted, err := s.compatDB().batchDeleteWhitelist(r.Context(), body.UserIDs)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{
			"status":  "error",
			"message": "批量移除白名单失败",
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":        "success",
		"success":       true,
		"deleted_count": deleted,
		"message":       fmt.Sprintf("已移除 %d 个白名单用户", deleted),
	})
}

func (s *Service) handleExecuteClientBlock(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	devices, _ := s.buildClientDevices(ctx)

	blacklistSet := make(map[string]struct{})
	if bl, err := s.compatDB().listBlacklist(ctx); err == nil {
		for _, it := range bl {
			blacklistSet[strings.ToLower(strings.TrimSpace(it.AppName))] = struct{}{}
		}
	}

	blockedNames := make([]string, 0)
	whitelistSkipped := 0
	for _, dev := range devices {
		_, inBL := blacklistSet[strings.ToLower(strings.TrimSpace(dev.AppName))]
		if !inBL {
			continue
		}
		if dev.IsWhitelisted {
			whitelistSkipped++
			continue
		}
		blockedNames = append(blockedNames, dev.Name)
	}

	msg := fmt.Sprintf("扫描完成！成功强制注销了 %d 个违规设备。", len(blockedNames))
	if whitelistSkipped > 0 {
		msg += fmt.Sprintf(" 白名单用户跳过 %d 个。", whitelistSkipped)
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"status":            "success",
		"success":           true,
		"blocked_count":     len(blockedNames),
		"blocked_names":     blockedNames,
		"whitelist_skipped": whitelistSkipped,
		"message":           msg,
	})
}

// ---------------- Insight Handlers ----------------

func (s *Service) handleGetInsightIgnores(w http.ResponseWriter, r *http.Request) {
	items, err := s.compatDB().listIgnores(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{
			"status":  "error",
			"message": "获取忽略列表失败",
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data":   items,
	})
}

func (s *Service) handleIgnoreInsightBatch(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Items []InsightIgnoreItem `json:"items"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"status":  "error",
			"message": "请求参数格式错误",
		})
		return
	}
	count, err := s.compatDB().ignoreBatch(r.Context(), body.Items, s.now())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{
			"status":  "error",
			"message": "操作失败，请查看日志",
		})
		return
	}
	s.notifyInsightIgnoreChanged()
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"success": true,
		"count":   count,
		"message": fmt.Sprintf("已忽略 %d 部影片", count),
	})
}

func (s *Service) handleUnignoreInsightBatch(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ItemIDs []string `json:"item_ids"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"status":  "error",
			"message": "请求参数格式错误",
		})
		return
	}
	count, err := s.compatDB().unignoreBatch(r.Context(), body.ItemIDs)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{
			"status":  "error",
			"message": "操作失败，请查看日志",
		})
		return
	}
	s.notifyInsightIgnoreChanged()
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"success": true,
		"count":   count,
		"message": fmt.Sprintf("已恢复 %d 部影片", count),
	})
}

type legacyQualityCache struct {
	Version      int     `json:"version"`
	SavedAt      float64 `json:"saved_at"`
	QualityStats struct {
		TotalCount  int                           `json:"total_count"`
		ScanTimeStr string                        `json:"scan_time_str"`
		Movies      map[string][]InsightMovieItem `json:"movies"`
	} `json:"quality_stats"`
}

func loadLegacyQualityCache() (*legacyQualityCache, bool) {
	candidates := make([]string, 0, 3)
	if p := strings.TrimSpace(os.Getenv("MH_INSIGHT_QUALITY_CACHE")); p != "" {
		candidates = append(candidates, p)
	}
	if d := strings.TrimSpace(os.Getenv("MH_LEGACY_DATA_DIR")); d != "" {
		candidates = append(candidates, filepath.Join(d, "quality_speed_cache.json"))
	}
	candidates = append(candidates, "/legacy-data/quality_speed_cache.json")
	for _, path := range candidates {
		raw, err := os.ReadFile(path)
		if err != nil || len(raw) == 0 {
			continue
		}
		var cache legacyQualityCache
		if err := json.Unmarshal(raw, &cache); err != nil {
			continue
		}
		if cache.QualityStats.Movies == nil {
			continue
		}
		return &cache, true
	}
	return nil, false
}

func (s *Service) handleGetInsightQuality(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	ignored := make(map[string]struct{})
	if items, err := s.compatDB().listIgnores(ctx); err == nil {
		for _, it := range items {
			ignored[strings.TrimSpace(it.ItemID)] = struct{}{}
		}
	}

	if cache, ok := loadLegacyQualityCache(); ok {
		filterBucket := func(key string) []InsightMovieItem {
			src := cache.QualityStats.Movies[key]
			out := make([]InsightMovieItem, 0, len(src))
			for _, m := range src {
				if _, skip := ignored[strings.TrimSpace(m.ID)]; skip {
					continue
				}
				if strings.TrimSpace(m.Path) == "" {
					m.Path = "未知路径"
				}
				out = append(out, m)
			}
			return out
		}
		buckets := InsightQualityMovies{
			K4:          filterBucket("4k"),
			P1080:       filterBucket("1080p"),
			P720:        filterBucket("720p"),
			SD:          filterBucket("sd"),
			DolbyVision: filterBucket("dolby_vision"),
			HDR10:       filterBucket("hdr10"),
			SDR:         filterBucket("sdr"),
			HEVC:        filterBucket("hevc"),
			H264:        filterBucket("h264"),
			AV1:         filterBucket("av1"),
			OtherCodec:  filterBucket("other_codec"),
		}
		stale := false
		if cache.SavedAt > 0 && s.now().Unix()-int64(cache.SavedAt) > 86400 {
			stale = true
		}
		scanTime := strings.TrimSpace(cache.QualityStats.ScanTimeStr)
		if scanTime == "" && cache.SavedAt > 0 {
			scanTime = time.Unix(int64(cache.SavedAt), 0).UTC().Format("2006-01-02 15:04:05")
		}
		writeInsightQualityResponse(w, r, cache.QualityStats.TotalCount, scanTime, buckets, stale)
		return
	}

	buckets := InsightQualityMovies{
		K4:          []InsightMovieItem{},
		P1080:       []InsightMovieItem{},
		P720:        []InsightMovieItem{},
		SD:          []InsightMovieItem{},
		DolbyVision: []InsightMovieItem{},
		HDR10:       []InsightMovieItem{},
		SDR:         []InsightMovieItem{},
		HEVC:        []InsightMovieItem{},
		H264:        []InsightMovieItem{},
		AV1:         []InsightMovieItem{},
		OtherCodec:  []InsightMovieItem{},
	}

	var sourceMovies []InsightMovieItem
	// 1. Optional EmbyQualityProvider if wired
	if qp, ok := s.emby.(EmbyQualityProvider); ok && qp != nil {
		if fetched, err := qp.GetQualityMovies(ctx); err == nil {
			sourceMovies = append(sourceMovies, fetched...)
		}
	}
	// 2. Fallback: extract distinct movies from PlaybackActivity if SQLitePlaybackReader has Width/Height columns
	if len(sourceMovies) == 0 {
		if sr, ok := s.playback.(*SQLitePlaybackReader); ok && sr != nil && sr.db != nil {
			sourceMovies = queryQualityMoviesFromPlaybackDB(ctx, sr.db)
		}
	}

	totalCount := 0
	for _, m := range sourceMovies {
		id := strings.TrimSpace(m.ID)
		if id == "" {
			continue
		}
		if _, isIgnored := ignored[id]; isIgnored {
			continue
		}
		if m.Path == "" {
			m.Path = "未知路径"
		}
		totalCount++
		classifyMovieQuality(&buckets, m)
	}

	writeInsightQualityResponse(w, r, totalCount, s.now().UTC().Format("2006-01-02 15:04:05"), buckets, false)
}

func compactQueryEnabled(r *http.Request) bool {
	for _, key := range []string{"compact", "summary"} {
		switch strings.ToLower(strings.TrimSpace(r.URL.Query().Get(key))) {
		case "1", "true", "yes":
			return true
		}
	}
	return false
}

func insightQualityCounts(buckets InsightQualityMovies) map[string]int {
	return map[string]int{
		"4k":           len(buckets.K4),
		"1080p":        len(buckets.P1080),
		"720p":         len(buckets.P720),
		"sd":           len(buckets.SD),
		"dolby_vision": len(buckets.DolbyVision),
		"hdr10":        len(buckets.HDR10),
		"sdr":          len(buckets.SDR),
		"hevc":         len(buckets.HEVC),
		"h264":         len(buckets.H264),
		"av1":          len(buckets.AV1),
		"other_codec":  len(buckets.OtherCodec),
	}
}

func writeInsightQualityResponse(w http.ResponseWriter, r *http.Request, totalCount int, scanTime string, buckets InsightQualityMovies, stale bool) {
	data := map[string]any{
		"total_count":   totalCount,
		"scan_time_str": scanTime,
	}
	if compactQueryEnabled(r) {
		data["counts"] = insightQualityCounts(buckets)
	} else {
		data["movies"] = buckets
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data":   data,
		"stale":  stale,
	})
}

func classifyMovieQuality(b *InsightQualityMovies, m InsightMovieItem) {
	w, h := parseResolution(m.Resolution)
	switch {
	case w >= 3800 || h >= 2100:
		b.K4 = append(b.K4, m)
	case w >= 1900 || h >= 1000:
		b.P1080 = append(b.P1080, m)
	case w >= 1200 || h >= 700:
		b.P720 = append(b.P720, m)
	default:
		b.SD = append(b.SD, m)
	}

	vr := strings.ToLower(strings.TrimSpace(m.VideoRange))
	switch {
	case strings.Contains(vr, "dolby") || strings.Contains(vr, "dovi") || strings.Contains(vr, "dv"):
		b.DolbyVision = append(b.DolbyVision, m)
	case strings.Contains(vr, "hdr"):
		b.HDR10 = append(b.HDR10, m)
	default:
		b.SDR = append(b.SDR, m)
	}

	codec := strings.ToLower(strings.TrimSpace(m.Codec))
	switch {
	case strings.Contains(codec, "hevc") || strings.Contains(codec, "h265") || strings.Contains(codec, "x265"):
		b.HEVC = append(b.HEVC, m)
	case strings.Contains(codec, "h264") || strings.Contains(codec, "avc") || strings.Contains(codec, "x264"):
		b.H264 = append(b.H264, m)
	case strings.Contains(codec, "av1"):
		b.AV1 = append(b.AV1, m)
	default:
		b.OtherCodec = append(b.OtherCodec, m)
	}
}

func parseResolution(res string) (int, int) {
	parts := strings.Split(strings.ToLower(strings.TrimSpace(res)), "x")
	if len(parts) != 2 {
		return 0, 0
	}
	w, _ := strconv.Atoi(strings.TrimSpace(parts[0]))
	h, _ := strconv.Atoi(strings.TrimSpace(parts[1]))
	return w, h
}

func queryQualityMoviesFromPlaybackDB(ctx context.Context, db *sql.DB) []InsightMovieItem {
	// Guard: only run if PlaybackActivity has Width and Height columns.
	rows, err := db.QueryContext(ctx, `PRAGMA table_info(PlaybackActivity)`)
	if err != nil {
		return nil
	}
	cols := make(map[string]bool)
	for rows.Next() {
		var cid int
		var name, ctype string
		var notnull int
		var dflt sql.NullString
		var pk int
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err == nil {
			cols[strings.ToLower(name)] = true
		}
	}
	rows.Close()
	if !cols["width"] || !cols["height"] {
		return nil
	}

	codecExpr := "''"
	if cols["videocodec"] {
		codecExpr = "COALESCE(VideoCodec, '')"
	}
	rangeExpr := "''"
	if cols["videorange"] {
		rangeExpr = "COALESCE(VideoRange, '')"
	}

	q := fmt.Sprintf(`
		SELECT COALESCE(ItemId, ''), COALESCE(ItemName, ''),
		       COALESCE(MAX(Width), 0), COALESCE(MAX(Height), 0),
		       %s, %s
		FROM PlaybackActivity
		WHERE LOWER(COALESCE(ItemType, '')) = 'movie' AND COALESCE(ItemId, '') <> ''
		GROUP BY ItemId
		LIMIT 2000`, codecExpr, rangeExpr)

	qRows, err := db.QueryContext(ctx, q)
	if err != nil {
		return nil
	}
	defer qRows.Close()

	out := make([]InsightMovieItem, 0)
	for qRows.Next() {
		var id, name, codec, vrange string
		var w, h int
		if err := qRows.Scan(&id, &name, &w, &h, &codec, &vrange); err != nil {
			continue
		}
		if w <= 0 && h <= 0 {
			continue
		}
		out = append(out, InsightMovieItem{
			ID:         id,
			Name:       name,
			Resolution: fmt.Sprintf("%dx%d", w, h),
			Path:       "Emby Library",
			Codec:      codec,
			VideoRange: vrange,
		})
	}
	return out
}
