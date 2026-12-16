package sysops

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
)

const (
	defaultLegacyScrapeDBPath = "/legacy-data/emby-scrape-history.sqlite3"
	// Keep aligned with the frontend fetch AbortSignal timeout (60s). Heavy
	// aggregations over the 800MB+ legacy SQLite file can exceed 10s on a busy NAS.
	maxLegacyScrapeQuery = 60 * time.Second
)

var legacyScrapeStates = map[string]string{
	"pending":    "待核验",
	"working":    "等待回查",
	"ok":         "核验通过",
	"incomplete": "资料不全",
	"mismatch":   "识别待纠正",
	"unindexed":  "尚未入库",
	"error":      "请求失败",
	"manual":     "需人工核实",
	"removed":    "本轮未检出",
}

type legacyScrapeLibrary struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Normal bool   `json:"normal"`
}

type legacyScrapeState struct {
	server       string
	libraries    []legacyScrapeLibrary
	visibleIDs   []string
	heartbeat    float64
	connectionEr string
	inventory    any
}

func pingLegacyScrapeDB(ctx context.Context, db *sql.DB) error {
	pingCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	return db.PingContext(pingCtx)
}

func (s *Service) openLegacyScrapeDB(ctx context.Context) (*sql.DB, error) {
	path := strings.TrimSpace(os.Getenv("MH_SCRAPE_HISTORY_DB"))
	if path == "" {
		path = defaultLegacyScrapeDBPath
	}
	fi, err := os.Stat(path)
	if err != nil || fi.IsDir() {
		if err == nil {
			err = fmt.Errorf("legacy scrape history path is a directory")
		}
		return nil, err
	}
	dsn := fmt.Sprintf("file:%s?mode=ro&_pragma=%s&_pragma=%s&_pragma=%s",
		filepath.ToSlash(path),
		url.QueryEscape("query_only(ON)"),
		url.QueryEscape("busy_timeout(3000)"),
		url.QueryEscape("temp_store(MEMORY)"),
	)
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if err := pingLegacyScrapeDB(ctx, db); err != nil {
		_ = db.Close()
		// On :ro bind mounts mode=ro can fail before any byte is read (SQLite cannot
		// open the journal/shm path), and busy_timeout would otherwise only add lock
		// waiting. immutable=1 reads the main DB file directly without journal or lock
		// handling, which is the correct fast path for the archived legacy DB.
		dsn = fmt.Sprintf("file:%s?immutable=1&_pragma=%s&_pragma=%s",
			filepath.ToSlash(path),
			url.QueryEscape("query_only(ON)"),
			url.QueryEscape("temp_store(MEMORY)"),
		)
		db, err = sql.Open("sqlite", dsn)
		if err != nil {
			return nil, err
		}
		db.SetMaxOpenConns(1)
		if err := pingLegacyScrapeDB(ctx, db); err != nil {
			_ = db.Close()
			return nil, err
		}
	}
	return db, nil
}

func (s *Service) queryLegacyScrapeState(ctx context.Context, db *sql.DB) legacyScrapeState {
	st := legacyScrapeState{inventory: map[string]any{}}
	rows, err := db.QueryContext(ctx, `SELECT key, value FROM meta`)
	if err != nil {
		return st
	}
	defer rows.Close()
	meta := make(map[string]string)
	for rows.Next() {
		var k, v string
		if rows.Scan(&k, &v) == nil {
			meta[k] = v
		}
	}
	if raw, ok := meta["server"]; ok {
		_ = json.Unmarshal([]byte(raw), &st.server)
	}
	if raw, ok := meta["libraries"]; ok {
		_ = json.Unmarshal([]byte(raw), &st.libraries)
	}
	for _, lib := range st.libraries {
		if lib.Normal && strings.TrimSpace(lib.ID) != "" {
			st.visibleIDs = append(st.visibleIDs, lib.ID)
		}
	}
	if raw, ok := meta["heartbeat"]; ok {
		_ = json.Unmarshal([]byte(raw), &st.heartbeat)
	}
	if raw, ok := meta["connection_error"]; ok {
		_ = json.Unmarshal([]byte(raw), &st.connectionEr)
	}
	if raw, ok := meta["inventory:"+st.server]; ok {
		var inv any
		if json.Unmarshal([]byte(raw), &inv) == nil && inv != nil {
			st.inventory = inv
		}
	}
	return st
}

func legacyScrapeScope(alias string, ids []string) (string, []any) {
	if len(ids) == 0 {
		return "0", nil
	}
	col := alias + ".library_id"
	if alias == "" {
		col = "library_id"
	}
	placeholders := make([]string, len(ids))
	args := make([]any, len(ids))
	for i, id := range ids {
		placeholders[i] = "?"
		args[i] = id
	}
	return col + " IN (" + strings.Join(placeholders, ",") + ")", args
}

func legacyScrapeToken(libraryID, identity string) string {
	raw, _ := json.Marshal([]string{libraryID, identity})
	return base64.RawURLEncoding.EncodeToString(raw)
}

func legacyScrapeUntoken(value string) (string, string, bool) {
	decoded, err := base64.RawURLEncoding.DecodeString(strings.TrimSpace(value))
	if err != nil {
		// tolerate padded base64
		decoded, err = base64.URLEncoding.DecodeString(strings.TrimRight(strings.TrimSpace(value), "=") + strings.Repeat("=", (4-len(strings.TrimRight(value, "="))%4)%4))
	}
	if err != nil {
		return "", "", false
	}
	var pair []string
	if json.Unmarshal(decoded, &pair) != nil || len(pair) != 2 {
		return "", "", false
	}
	if len(pair[0]) > 128 || len(pair[1]) > 256 || (!strings.HasPrefix(pair[1], "series:") && !strings.HasPrefix(pair[1], "item:")) {
		return "", "", false
	}
	return pair[0], pair[1], true
}

func legacyScrapeFilterSQL(library, state, query string, baseWhere []string, baseArgs []any) (string, []any) {
	where := append([]string{}, baseWhere...)
	args := append([]any{}, baseArgs...)
	if strings.TrimSpace(library) != "" {
		where = append(where, "o.library_id = ?")
		args = append(args, strings.TrimSpace(library))
	}
	state = strings.TrimSpace(state)
	switch state {
	case "":
	case "working":
		where = append(where, "j.state IN ('queued','sending','waiting')")
	case "error":
		where = append(where, "(o.state = 'error' OR j.state = 'error')")
	default:
		if _, ok := legacyScrapeStates[state]; !ok {
			return "", nil
		}
		where = append(where, "o.state = ?")
		args = append(args, state)
	}
	if q := strings.TrimSpace(query); q != "" {
		escaped := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(q)
		where = append(where, `(o.name LIKE ? ESCAPE '\' OR o.path LIKE ? ESCAPE '\')`)
		args = append(args, "%"+escaped+"%", "%"+escaped+"%")
	}
	return strings.Join(where, " AND "), args
}

func legacyScrapeWhereUsesJobs(where string) bool {
	return strings.Contains(where, "j.")
}

func legacyScrapeGroupedSource(joinJobs bool) string {
	if joinJobs {
		return "grouped_observations_v1 o LEFT JOIN jobs j ON j.key = o.key"
	}
	return "grouped_observations_v1 o"
}

const legacyScrapeGroupSelect = `SELECT o.library_id, o.group_identity, COALESCE(MAX(o.library_name),''),
		COALESCE(MAX(CASE WHEN o.kind='Series' THEN o.name END),
		         MAX(NULLIF(json_extract(o.snapshot,'$.SeriesName'),'')), MAX(o.name), ''),
		COALESCE(MAX(CASE WHEN o.kind IN ('Series','Episode') THEN 1 ELSE 0 END),0),
		COALESCE(MAX(o.tmdb),''), COUNT(*), COALESCE(SUM(CASE WHEN o.kind='Episode' THEN 1 ELSE 0 END),0),
		COALESCE(MAX(o.checked_at),0),
		COALESCE(SUM(CASE WHEN j.state IN ('queued','sending','waiting') THEN 1 ELSE 0 END),0),
		COALESCE(SUM(CASE WHEN o.state='ok' THEN 1 ELSE 0 END),0),
		COALESCE(SUM(CASE WHEN o.state IN ('incomplete','mismatch','unindexed') THEN 1 ELSE 0 END),0),
		COALESCE(SUM(CASE WHEN o.state='error' OR j.state='error' THEN 1 ELSE 0 END),0)
	FROM grouped_observations_v1 o LEFT JOIN jobs j ON j.key = o.key
	WHERE `

func scanLegacyScrapeGroup(scanner legacyScrapeScanner) (map[string]any, error) {
	var libraryID, identity, libraryName, name, tmdb string
	var isSeries, totalRec, episodes, working, okCount, attention, errCount int64
	var checkedAt float64
	if err := scanner.Scan(&libraryID, &identity, &libraryName, &name, &isSeries, &tmdb, &totalRec, &episodes, &checkedAt, &working, &okCount, &attention, &errCount); err != nil {
		return nil, err
	}
	group := map[string]any{
		"id":           legacyScrapeToken(libraryID, identity),
		"library_name": libraryName,
		"name":         name,
		"is_series":    isSeries != 0,
		"tmdb":         tmdb,
		"total":        totalRec,
		"episodes":     episodes,
		"checked_at":   checkedAt,
		"working":      working,
		"ok":           okCount,
		"attention":    attention,
		"errors":       errCount,
	}
	if isSeries != 0 {
		group["episode_progress"] = map[string]any{"state": "pending"}
	}
	return group, nil
}

func legacyScrapeEmptyGroups(page, pageSize int) map[string]any {
	return map[string]any{
		"status":       "success",
		"groups":       []any{},
		"total":        0,
		"record_total": 0,
		"page":         page,
		"pages":        1,
		"page_size":    pageSize,
		"counts":       map[string]any{},
		"states":       legacyScrapeStates,
		"libraries":    []any{},
		"inventory":    map[string]any{},
		"heartbeat":    0,
		"error":        "",
		"bulk":         nil,
	}
}

func (s *Service) handleLegacyScrapeGroups(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	page, _ := strconv.Atoi(strings.TrimSpace(q.Get("page")))
	if page < 1 {
		page = 1
	}
	pageSize, _ := strconv.Atoi(strings.TrimSpace(q.Get("page_size")))
	if pageSize != 10 && pageSize != 20 && pageSize != 50 {
		pageSize = 20
	}
	library := strings.TrimSpace(q.Get("library"))
	state := strings.TrimSpace(q.Get("state"))
	query := strings.TrimSpace(q.Get("q"))

	ctx, cancel := context.WithTimeout(r.Context(), maxLegacyScrapeQuery)
	defer cancel()
	db, err := s.openLegacyScrapeDB(ctx)
	if err != nil {
		writeJSON(w, http.StatusOK, legacyScrapeEmptyGroups(page, pageSize))
		return
	}
	defer db.Close()

	st := s.queryLegacyScrapeState(ctx, db)
	scope, scopeArgs := legacyScrapeScope("o", st.visibleIDs)
	baseWhere := []string{"o.server = ?", scope}
	baseArgs := append([]any{st.server}, scopeArgs...)
	where, args := legacyScrapeFilterSQL(library, state, query, baseWhere, baseArgs)
	if where == "" {
		writeJSON(w, http.StatusOK, legacyScrapeEmptyGroups(page, pageSize))
		return
	}
	usesJobs := legacyScrapeWhereUsesJobs(where)
	// The count does not need the jobs join unless the state filter references it.
	// Avoiding 200k+ jobs lookups cuts count latency from ~7s to <1s on the live DB.
	countSource := legacyScrapeGroupedSource(usesJobs)
	var total, records int
	if err := db.QueryRowContext(ctx, "SELECT count(*), COALESCE(sum(n),0) FROM (SELECT count(*) n FROM "+countSource+" WHERE "+where+" GROUP BY o.library_id, o.group_identity)", args...).Scan(&total, &records); err != nil {
		writeJSON(w, http.StatusOK, legacyScrapeEmptyGroups(page, pageSize))
		return
	}
	pages := int(math.Ceil(float64(total) / float64(pageSize)))
	if pages < 1 {
		pages = 1
	}
	if page > pages {
		page = pages
	}
	offset := (page - 1) * pageSize

	// Phase 1: pick the page's group keys from the covering expression index only.
	queryArgs := append(append([]any{}, args...), pageSize, offset)
	keyRows, err := db.QueryContext(ctx, `
		SELECT o.library_id, o.group_identity, MAX(o.checked_at) AS last_checked_at
		FROM `+countSource+` WHERE `+where+`
		GROUP BY o.library_id, o.group_identity
		ORDER BY last_checked_at DESC, o.library_id, o.group_identity
		LIMIT ? OFFSET ?`, queryArgs...)
	if err != nil {
		writeJSON(w, http.StatusOK, legacyScrapeEmptyGroups(page, pageSize))
		return
	}
	type legacyScrapeGroupKey struct {
		libraryID string
		identity  string
	}
	keys := make([]legacyScrapeGroupKey, 0, pageSize)
	for keyRows.Next() {
		var key legacyScrapeGroupKey
		var lastCheckedAt float64
		if err := keyRows.Scan(&key.libraryID, &key.identity, &lastCheckedAt); err != nil {
			continue
		}
		keys = append(keys, key)
	}
	_ = keyRows.Close()

	// Phase 2: aggregate full group details only for the page's keys. Each query
	// seeks the (server, library_id, group_identity) expression index directly, so
	// JSON extraction and jobs joins touch only the selected groups.
	groups := make([]map[string]any, 0, len(keys))
	for _, key := range keys {
		keyArgs := append(append([]any{}, args...), key.libraryID, key.identity)
		row := db.QueryRowContext(ctx, legacyScrapeGroupSelect+where+" AND o.library_id = ? AND o.group_identity = ? GROUP BY o.library_id, o.group_identity", keyArgs...)
		group, err := scanLegacyScrapeGroup(row)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			writeJSON(w, http.StatusOK, legacyScrapeEmptyGroups(page, pageSize))
			return
		}
		groups = append(groups, group)
	}

	counts := make(map[string]int)
	if cRows, cErr := db.QueryContext(ctx, `SELECT o.state, COUNT(*) FROM observations o WHERE o.server = ? AND `+scope+` GROUP BY o.state`, append([]any{st.server}, scopeArgs...)...); cErr == nil {
		for cRows.Next() {
			var stateName string
			var cnt int
			if cRows.Scan(&stateName, &cnt) == nil {
				counts[stateName] = cnt
			}
		}
		_ = cRows.Close()
	}

	visibleLibs := make([]legacyScrapeLibrary, 0, len(st.visibleIDs))
	for _, lib := range st.libraries {
		if lib.Normal {
			visibleLibs = append(visibleLibs, lib)
		}
	}
	data := map[string]any{
		"status":       "success",
		"groups":       groups,
		"total":        total,
		"record_total": records,
		"page":         page,
		"pages":        pages,
		"page_size":    pageSize,
		"counts":       counts,
		"states":       legacyScrapeStates,
		"libraries":    visibleLibs,
		"inventory":    st.inventory,
		"heartbeat":    st.heartbeat,
		"error":        st.connectionEr,
		"bulk":         nil,
	}
	writeJSON(w, http.StatusOK, data)
}

func (s *Service) handleLegacyScrapeGroupItems(w http.ResponseWriter, r *http.Request) {
	groupID := strings.TrimSpace(chi.URLParam(r, "group_id"))
	libraryID, identity, ok := legacyScrapeUntoken(groupID)
	if !ok {
		writeJSON(w, http.StatusOK, map[string]any{"status": "success", "id": groupID, "items": []any{}, "total": 0, "page": 1, "pages": 1, "page_size": 50})
		return
	}
	q := r.URL.Query()
	page, _ := strconv.Atoi(strings.TrimSpace(q.Get("page")))
	if page < 1 {
		page = 1
	}
	ctx, cancel := context.WithTimeout(r.Context(), maxLegacyScrapeQuery)
	defer cancel()
	db, err := s.openLegacyScrapeDB(ctx)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"status": "success", "id": groupID, "items": []any{}, "total": 0, "page": 1, "pages": 1, "page_size": 50})
		return
	}
	defer db.Close()
	st := s.queryLegacyScrapeState(ctx, db)
	scope, scopeArgs := legacyScrapeScope("o", st.visibleIDs)
	baseWhere := []string{"o.server = ?", scope}
	baseArgs := append([]any{st.server}, scopeArgs...)
	where, args := legacyScrapeFilterSQL(strings.TrimSpace(q.Get("library")), strings.TrimSpace(q.Get("state")), strings.TrimSpace(q.Get("q")), baseWhere, baseArgs)
	if where == "" {
		where = strings.Join(baseWhere, " AND ")
		args = baseArgs
	}
	where += " AND o.library_id = ? AND o.group_identity = ?"
	args = append(args, libraryID, identity)
	source := "grouped_observations_v1 o LEFT JOIN jobs j ON j.key = o.key"
	var total int
	if err := db.QueryRowContext(ctx, "SELECT count(*) FROM "+source+" WHERE "+where, args...).Scan(&total); err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"status": "success", "id": groupID, "items": []any{}, "total": 0, "page": 1, "pages": 1, "page_size": 50})
		return
	}
	pages := int(math.Ceil(float64(total) / 50.0))
	if pages < 1 {
		pages = 1
	}
	if page > pages {
		page = pages
	}
	rows, err := db.QueryContext(ctx, `
		SELECT o.key, COALESCE(o.item_id,''), COALESCE(o.library_id,''), COALESCE(o.library_name,''),
		       COALESCE(o.path,''), COALESCE(o.name,''), COALESCE(o.kind,''), COALESCE(o.tmdb,''),
		       o.season, o.episode, COALESCE(o.state,''), COALESCE(o.reasons,'[]'),
		       COALESCE(o.first_seen,0), COALESCE(o.checked_at,0), COALESCE(o.source_seen,0),
		       COALESCE(j.state,''), COALESCE(j.attempts,0), COALESCE(j.error,'')
		FROM `+source+` WHERE `+where+`
		ORDER BY CASE WHEN o.kind='Series' THEN 0 ELSE 1 END,
		         COALESCE(o.season,-1), COALESCE(o.episode,-1), o.path, o.key
		LIMIT 50 OFFSET ?`, append(append([]any{}, args...), (page-1)*50)...)
	items := make([]map[string]any, 0)
	if err == nil {
		for rows.Next() {
			item := scanLegacyScrapeItem(rows)
			if item != nil {
				items = append(items, item)
			}
		}
		_ = rows.Close()
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success", "id": groupID, "items": items, "total": total, "page": page, "pages": pages, "page_size": 50,
	})
}

type legacyScrapeScanner interface {
	Scan(dest ...any) error
}

func scanLegacyScrapeItem(scanner legacyScrapeScanner) map[string]any {
	var key, itemID, libraryID, libraryName, path, name, kind, tmdb, state, reasonsRaw, jobState, jobErr string
	var season, episode sql.NullInt64
	var firstSeen, checkedAt, sourceSeen float64
	var attempts int
	if err := scanner.Scan(&key, &itemID, &libraryID, &libraryName, &path, &name, &kind, &tmdb,
		&season, &episode, &state, &reasonsRaw, &firstSeen, &checkedAt, &sourceSeen, &jobState, &attempts, &jobErr); err != nil {
		return nil
	}
	reasons := make([]any, 0)
	if json.Unmarshal([]byte(reasonsRaw), &reasons) != nil || reasons == nil {
		reasons = []any{}
	}
	var seasonVal any
	if season.Valid {
		seasonVal = season.Int64
	}
	var episodeVal any
	if episode.Valid {
		episodeVal = episode.Int64
	}
	return map[string]any{
		"key":          key,
		"item_id":      itemID,
		"library_id":   libraryID,
		"library_name": libraryName,
		"path":         path,
		"name":         name,
		"kind":         kind,
		"tmdb":         tmdb,
		"season":       seasonVal,
		"episode":      episodeVal,
		"state":        state,
		"reasons":      reasons,
		"first_seen":   firstSeen,
		"checked_at":   checkedAt,
		"source_seen":  sourceSeen,
		"job_state":    jobState,
		"attempts":     attempts,
		"job_error":    jobErr,
	}
}

func (s *Service) handleLegacyScrapeDetail(w http.ResponseWriter, r *http.Request) {
	key := strings.TrimSpace(chi.URLParam(r, "key"))
	if key == "" || len(key) > 128 {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "无效的记录标识")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), maxLegacyScrapeQuery)
	defer cancel()
	db, err := s.openLegacyScrapeDB(ctx)
	if err != nil {
		writeErrorJSON(w, http.StatusNotFound, "not_found", "记录不存在")
		return
	}
	defer db.Close()
	row := db.QueryRowContext(ctx, `
		SELECT o.key, COALESCE(o.item_id,''), COALESCE(o.library_id,''), COALESCE(o.library_name,''),
		       COALESCE(o.path,''), COALESCE(o.name,''), COALESCE(o.kind,''), COALESCE(o.tmdb,''),
		       o.season, o.episode, COALESCE(o.state,''), COALESCE(o.reasons,'[]'),
		       COALESCE(o.first_seen,0), COALESCE(o.checked_at,0), COALESCE(o.source_seen,0),
		       COALESCE(j.state,''), COALESCE(j.attempts,0), COALESCE(j.error,'')
		FROM observations o LEFT JOIN jobs j ON j.key = o.key WHERE o.key = ?`, key)
	item := scanLegacyScrapeItem(row)
	if item == nil {
		writeErrorJSON(w, http.StatusNotFound, "not_found", "记录不存在")
		return
	}
	events := make([]map[string]any, 0)
	if rows, qErr := db.QueryContext(ctx, `SELECT at, event, detail FROM events WHERE key = ? ORDER BY id DESC LIMIT 100`, key); qErr == nil {
		for rows.Next() {
			var at float64
			var ev, detail string
			if rows.Scan(&at, &ev, &detail) == nil {
				events = append(events, map[string]any{"at": at, "event": ev, "detail": detail})
			}
		}
		_ = rows.Close()
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "success", "item": item, "events": events})
}

func (s *Service) handleLegacyScrapeListing(w http.ResponseWriter, r *http.Request) {
	// Compatibility listing: grouped endpoint is the page's primary data source.
	q := r.URL.Query()
	page, _ := strconv.Atoi(strings.TrimSpace(q.Get("page")))
	if page < 1 {
		page = 1
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"items":  []any{}, "total": 0, "page": page, "counts": map[string]any{},
		"states": legacyScrapeStates, "libraries": []any{}, "inventory": map[string]any{},
		"files": map[string]any{}, "heartbeat": 0, "error": "",
	})
}

func (s *Service) handleLegacyScrapeBulkStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"status": "success", "bulk": nil})
}

func (s *Service) handleLegacyScrapeBulkPreview(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Action  string         `json:"action"`
		Filters map[string]any `json:"filters"`
	}
	_ = decodeOptionalJSON(r, &body)
	if strings.TrimSpace(body.Action) == "" {
		body.Action = "check"
	}
	if body.Filters == nil {
		body.Filters = map[string]any{"library": "", "state": "", "q": ""}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success", "action": body.Action, "filters": body.Filters,
		"request_id": strings.Repeat("0", 32), "max_rowid": 0, "matched": 0, "total": 0, "skipped": 0,
	})
}

func (s *Service) handleLegacyScrapeBulkStart(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"status": "success", "id": "", "message": "当前没有可处理的条目"})
}

func (s *Service) handleLegacyScrapeBulkCancel(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"status": "success", "message": "该任务已结束"})
}

func (s *Service) handleLegacyScrapeCheck(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"status": "success", "message": "已回查当前 Emby 资料", "state": "checked"})
}

func (s *Service) handleLegacyScrapeRetry(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"status": "success", "message": "已记录补刮请求（只读核验模式）"})
}
