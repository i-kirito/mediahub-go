package web

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"

	"mediahub-go/internal/domain/ingestion"
	"mediahub-go/internal/platform/logx"
)

const (
	dashboardDownloadsCacheTTL      = 5 * time.Second
	dashboardDownloaderQueryTimeout = 3 * time.Second
	dashboardAuthBackoff            = 90 * time.Second
	dashboardMaxDownloadTasks       = 12
	dashboardMaxActiveSubs          = 6
	dashboardMaxSubPTPushes         = 5
	dashboardMaxDownloadPTPushes    = 8
	dashboardMax115Transfers        = 5
)

var (
	credentialURLPattern   = regexp.MustCompile(`(?i)\b(https?://)([^/\s@]+)@`)
	safeTMDBPosterPathRe   = regexp.MustCompile(`(?i)^/[A-Za-z0-9_-]{4,80}\.(jpg|jpeg|png|webp)$`)
	safeTMDBPosterSizeRe   = regexp.MustCompile(`^[A-Za-z0-9_]{1,24}$`)
)

func normalizeDashboardTMDBPosterPath(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	normalizeExt := func(p string) string {
		dot := strings.LastIndexByte(p, '.')
		if dot < 0 {
			return p
		}
		return p[:dot] + strings.ToLower(p[dot:])
	}
	if strings.HasPrefix(s, "/") {
		if safeTMDBPosterPathRe.MatchString(s) {
			return normalizeExt(s)
		}
		return ""
	}
	u, err := url.Parse(s)
	if err != nil || u.Scheme != "https" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return ""
	}
	if u.Host != "image.tmdb.org" && u.Host != "image.tmdb.org:443" {
		return ""
	}
	if !strings.HasPrefix(u.Path, "/t/p/") {
		return ""
	}
	rest := strings.TrimPrefix(u.Path, "/t/p/")
	slash := strings.IndexByte(rest, '/')
	if slash <= 0 {
		return ""
	}
	if !safeTMDBPosterSizeRe.MatchString(rest[:slash]) {
		return ""
	}
	filePath := rest[slash:]
	if !safeTMDBPosterPathRe.MatchString(filePath) {
		return ""
	}
	return normalizeExt(filePath)
}

var (
	safeDashboardImageIDRe    = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,128}$`)
	safeDashboardProxyImageRe = regexp.MustCompile(`(?i)^/api/proxy/image/([A-Za-z0-9_.-]{1,128})/primary$`)
	safeDashboardFBZPrimaryRe = regexp.MustCompile(`(?i)^/Items/([A-Za-z0-9_.-]{1,128})/Images/Primary(?:[/?].*)?$`)
)

func isSafeDashboardImageID(id string) bool {
	if id == "" || id == "0" || id == "." || id == ".." || strings.Contains(id, "..") {
		return false
	}
	return safeDashboardImageIDRe.MatchString(id)
}

func normalizeDashboardPosterPath(raw string) string {
	s := strings.TrimSpace(raw)
	if m := safeDashboardProxyImageRe.FindStringSubmatch(s); len(m) == 2 {
		if !isSafeDashboardImageID(m[1]) {
			return ""
		}
		return "/api/proxy/image/" + url.PathEscape(m[1]) + "/primary"
	}
	if m := safeDashboardFBZPrimaryRe.FindStringSubmatch(s); len(m) == 2 {
		if !isSafeDashboardImageID(m[1]) {
			return ""
		}
		return "/api/proxy/image/" + url.PathEscape(m[1]) + "/primary"
	}
	if tmdbPath := normalizeDashboardTMDBPosterPath(s); tmdbPath != "" {
		return tmdbPath
	}
	if extURL, _, _, ok := normalizeExternalPosterURL(s); ok {
		return extURL
	}
	return ""
}

type dashboardSubItem struct {
	ID                 int64  `json:"id"`
	Title              string `json:"title"`
	MediaType          string `json:"media_type"`
	Season             int    `json:"season"`
	Year               int    `json:"year"`
	Status             string `json:"status"`
	Source             string `json:"source"`
	TMDBID             int64  `json:"tmdb_id,omitempty"`
	PosterPath         string `json:"poster_path,omitempty"`
	TotalEpisodes      int    `json:"total_episodes,omitempty"`
	DownloadedEpisodes int    `json:"downloaded_episodes,omitempty"`
}

type dashboardPTPush struct {
	ID        int64  `json:"id"`
	Title     string `json:"title"`
	SiteName  string `json:"site_name"`
	Status    string `json:"status"`
	DryRun    bool   `json:"dry_run"`
	SizeBytes int64  `json:"size_bytes,omitempty"`
	CreatedAt string `json:"created_at"`
}

type dashboardSubscriptionsData struct {
	Total              int                `json:"total"`
	Active             int                `json:"active"`
	Paused             int                `json:"paused"`
	WashPending        int                `json:"wash_pending"`
	Completed          int                `json:"completed"`
	Movies             int                `json:"movies"`
	TV                 int                `json:"tv"`
	PTSitesTotal       int                `json:"pt_sites_total"`
	PTSitesEnabled     int                `json:"pt_sites_enabled"`
	PTRSSEnabled       bool               `json:"pt_rss_enabled"`
	PTDryRun           bool               `json:"pt_dry_run"`
	GapSeriesCount     int                `json:"gap_series_count"`
	GapMissingEpisodes int                `json:"gap_missing_episodes"`
	GapAutoFillEnabled bool               `json:"gap_autofill_enabled"`
	Subscriptions      []dashboardSubItem `json:"subscriptions"`
	PTPushes           []dashboardPTPush  `json:"pt_pushes"`
	UpdatedAt          string             `json:"updated_at"`
}

type dashboardDownloadClient struct {
	ID        int64  `json:"id"`
	Name      string `json:"name"`
	Type      string `json:"type"`
	Enabled   bool   `json:"enabled"`
	Online    bool   `json:"online"`
	DlSpeed   int64  `json:"dl_speed"`
	UpSpeed   int64  `json:"up_speed"`
	TaskCount int    `json:"task_count"`
	Error     string `json:"error,omitempty"`
}

type dashboardDownloadTask struct {
	ID         string  `json:"id,omitempty"`
	Hash       string  `json:"hash,omitempty"`
	ClientID   int64   `json:"client_id,omitempty"`
	Name       string  `json:"name"`
	Progress   float64 `json:"progress"`
	Size       int64   `json:"size"`
	DlSpeed    int64   `json:"dl_speed"`
	UpSpeed    int64   `json:"up_speed"`
	State      string  `json:"state"`
	ClientName string  `json:"client_name"`
	Category   string  `json:"category,omitempty"`

	addedAt string
	rank    int
}

type dashboardTransfer115Item struct {
	ID             string `json:"id"`
	Title          string `json:"title"`
	Status         string `json:"status"`
	DryRun         bool   `json:"dry_run"`
	ProcessedItems int    `json:"processed_items"`
	TotalItems     int    `json:"total_items"`
	CreatedAt      string `json:"created_at"`
}

type dashboardTransfer115Summary struct {
	Total     int                        `json:"total"`
	Recent24h int                        `json:"recent_24h"`
	Items     []dashboardTransfer115Item `json:"items"`
}

type dashboardUpload115Item struct {
	ID              int64   `json:"id"`
	Title           string  `json:"title"`
	MediaType       string  `json:"media_type"`
	Status          string  `json:"status"`
	UploadMode      string  `json:"upload_mode"`
	ProgressPercent float64 `json:"progress_percent"`
	UploadedBytes   int64   `json:"uploaded_bytes"`
	TotalBytes      int64   `json:"total_bytes"`
	SpeedBPS        int64   `json:"speed_bps"`
	ETASeconds      int64   `json:"eta_seconds"`
	FileCount       int     `json:"file_count"`
	CompletedFiles  int     `json:"completed_files"`
	CurrentFile     string  `json:"current_file,omitempty"`
	TargetPath      string  `json:"target_path"`
	ErrorMessage    string  `json:"error_message,omitempty"`
	DurationMS      int64   `json:"duration_ms"`
	CreatedAt       string  `json:"created_at,omitempty"`
	FinishedAt      string  `json:"finished_at,omitempty"`
}

type dashboardUpload115Summary struct {
	Enabled     bool                     `json:"enabled"`
	ActiveCount int                      `json:"active_count"`
	QueuedCount int                      `json:"queued_count"`
	SpeedBPS    int64                    `json:"speed_bps"`
	Total       int                      `json:"total"`
	Recent24h   int                      `json:"recent_24h"`
	ActiveJobs  []dashboardUpload115Item `json:"active_jobs"`
	RecentJobs  []dashboardUpload115Item `json:"recent_jobs"`
}

type dashboardDownloadsData struct {
	DlSpeed           int64                       `json:"dl_speed"`
	UpSpeed           int64                       `json:"up_speed"`
	Downloading       int                         `json:"downloading"`
	Seeding           int                         `json:"seeding"`
	Paused            int                         `json:"paused"`
	Completed         int                         `json:"completed"`
	Total             int                         `json:"total"`
	ConfiguredClients int                         `json:"configured_clients"`
	OnlineClients     int                         `json:"online_clients"`
	Clients           []dashboardDownloadClient   `json:"clients"`
	Tasks             []dashboardDownloadTask     `json:"tasks"`
	PTPushes          []dashboardPTPush           `json:"pt_pushes"`
	Transfers115      dashboardTransfer115Summary `json:"transfers_115"`
	Upload115         *dashboardUpload115Summary  `json:"upload_115,omitempty"`
	UpdatedAt         string                      `json:"updated_at"`
}

type dashboardAuthBackoffEntry struct {
	fingerprint string
	until       time.Time
	errMsg      string
}

type dashboardOverviewHandler struct {
	deps          Dependencies
	downloader    ingestion.DownloaderClient
	nowFn         func() time.Time
	clientTimeout time.Duration
	cacheTTL      time.Duration

	dlCacheMu   sync.Mutex
	dlCacheAt   time.Time
	dlCacheData *dashboardDownloadsData

	authBackoffMu sync.Mutex
	authBackoff   map[int64]dashboardAuthBackoffEntry
}

func newDashboardOverviewHandler(deps Dependencies) *dashboardOverviewHandler {
	return &dashboardOverviewHandler{
		deps:          deps,
		downloader:    &DownloaderAdapter{dryRun: true, timeout: dashboardDownloaderQueryTimeout},
		nowFn:         func() time.Time { return time.Now().UTC() },
		clientTimeout: dashboardDownloaderQueryTimeout,
		cacheTTL:      dashboardDownloadsCacheTTL,
		authBackoff:   make(map[int64]dashboardAuthBackoffEntry),
	}
}

func (h *dashboardOverviewHandler) mountRoutes(r chi.Router) {
	r.Get("/api/dashboard/subscriptions", h.handleSubscriptions)
	r.Get("/api/dashboard/downloads", h.handleDownloads)
}

func (h *dashboardOverviewHandler) mediaHubReader() *sql.DB {
	if h == nil || h.deps.DB == nil || h.deps.DB.MediaHub == nil {
		return nil
	}
	if h.deps.DB.MediaHub.Reader != nil {
		return h.deps.DB.MediaHub.Reader
	}
	return h.deps.DB.MediaHub.Writer
}

func (h *dashboardOverviewHandler) handleSubscriptions(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	ctx := r.Context()

	data := dashboardSubscriptionsData{
		PTDryRun:      false,
		Subscriptions: make([]dashboardSubItem, 0),
		PTPushes:      make([]dashboardPTPush, 0),
		UpdatedAt:     h.nowFn().UTC().Format(time.RFC3339),
	}

	reader := h.mediaHubReader()
	if reader != nil {
		// 1. Aggregate content_subscriptions counts.
		var total, active, paused, washPending, completed, movies, tv int
		err := reader.QueryRowContext(ctx, `
			SELECT
				COUNT(*),
				COALESCE(SUM(CASE WHEN status = 'active' AND enabled = 1 THEN 1 ELSE 0 END), 0),
				COALESCE(SUM(CASE WHEN status = 'paused' OR (status = 'active' AND enabled = 0) THEN 1 ELSE 0 END), 0),
				COALESCE(SUM(CASE WHEN status = 'wash_pending' THEN 1 ELSE 0 END), 0),
				COALESCE(SUM(CASE WHEN status = 'completed' THEN 1 ELSE 0 END), 0),
				COALESCE(SUM(CASE WHEN media_type = 'movie' THEN 1 ELSE 0 END), 0),
				COALESCE(SUM(CASE WHEN media_type = 'tv' THEN 1 ELSE 0 END), 0)
			FROM content_subscriptions
		`).Scan(&total, &active, &paused, &washPending, &completed, &movies, &tv)
		if err == nil {
			data.Total = total
			data.Active = active
			data.Paused = paused
			data.WashPending = washPending
			data.Completed = completed
			data.Movies = movies
			data.TV = tv
		}

		// 2. Latest 6 active subscriptions.
		rows, err := reader.QueryContext(ctx, `
			SELECT
				id,
				COALESCE(title, ''),
				COALESCE(media_type, 'movie'),
				COALESCE(season, 0),
				COALESCE(year, 0),
				COALESCE(status, 'active'),
				COALESCE(source_tag, 'manual'),
				COALESCE(tmdb_id, 0),
				COALESCE(poster_path, ''),
				COALESCE(total_episodes, 0),
				COALESCE(downloaded_episodes_json, '[]')
			FROM content_subscriptions
			WHERE status = 'active' AND enabled = 1
			ORDER BY updated_at DESC, id DESC
			LIMIT ?
		`, dashboardMaxActiveSubs)
		if err == nil {
			defer rows.Close()
			for rows.Next() {
				var item dashboardSubItem
				var rawPoster string
				var downloadedJSON string
				if scanErr := rows.Scan(
					&item.ID,
					&item.Title,
					&item.MediaType,
					&item.Season,
					&item.Year,
					&item.Status,
					&item.Source,
					&item.TMDBID,
					&rawPoster,
					&item.TotalEpisodes,
					&downloadedJSON,
				); scanErr == nil {
					item.PosterPath = normalizeDashboardPosterPath(rawPoster)
					if trimmed := strings.TrimSpace(downloadedJSON); trimmed != "" {
						var eps []any
						if json.Unmarshal([]byte(trimmed), &eps) == nil {
							item.DownloadedEpisodes = len(eps)
						}
					}
					data.Subscriptions = append(data.Subscriptions, item)
				}
			}
		}

		// 3. PT sites counts (never reads cookie_enc / rss_url_enc / api_key_enc).
		var sitesTotal, sitesEnabled int
		if err := reader.QueryRowContext(ctx, `
			SELECT
				COUNT(*),
				COALESCE(SUM(CASE WHEN enabled = 1 THEN 1 ELSE 0 END), 0)
			FROM pt_sites
		`).Scan(&sitesTotal, &sitesEnabled); err == nil {
			data.PTSitesTotal = sitesTotal
			data.PTSitesEnabled = sitesEnabled
		}

		// 4. PT engine config status.
		var rssEnabled, dryRunDefault int
		if err := reader.QueryRowContext(ctx, `
			SELECT COALESCE(rss_enabled, 0), COALESCE(dry_run_default, 0)
			FROM pt_engine_config
			WHERE id = 1
		`).Scan(&rssEnabled, &dryRunDefault); err == nil {
			data.PTRSSEnabled = rssEnabled != 0
			data.PTDryRun = dryRunDefault != 0
		}

		// 5. Latest 5 PT push hits.
		data.PTPushes = queryRecentPTPushes(ctx, reader, dashboardMaxSubPTPushes)

		// 6. Lightweight library gap summary (pure SQLite / memory, zero remote network I/O).
		if h.deps.Library != nil {
			if summary, err := h.deps.Library.CachedGapSummary(ctx); err == nil {
				data.GapSeriesCount = summary.SeriesCount
				data.GapMissingEpisodes = summary.MissingEpisodes
			}
		} else {
			var gapSeries, gapEpisodes int
			err := reader.QueryRowContext(ctx, `
				SELECT COUNT(DISTINCT g.series_id), COUNT(*)
				FROM gap_records g
				WHERE g.status = 0 AND g.season_number >= 0 AND g.episode_number > 0
				  AND NOT EXISTS (
					SELECT 1 FROM gap_records b
					WHERE b.series_id = g.series_id AND b.status IN (1, 2)
					  AND (b.season_number < 0 OR b.episode_number < 0)
				  )
				  AND NOT EXISTS (
					SELECT 1 FROM gap_perfect_series p
					WHERE p.series_id = g.series_id
				  )
				  AND NOT EXISTS (
					SELECT 1 FROM gap_autofill_state s
					WHERE s.series_id = g.series_id AND s.season_number = g.season_number
					  AND s.episode_number = g.episode_number AND s.status = 'completed'
				  )
			`).Scan(&gapSeries, &gapEpisodes)
			if err != nil {
				err = reader.QueryRowContext(ctx, `
					SELECT COUNT(DISTINCT g.series_id), COUNT(*)
					FROM gap_records g
					WHERE g.status = 0 AND g.season_number >= 0 AND g.episode_number > 0
					  AND NOT EXISTS (
						SELECT 1 FROM gap_records b
						WHERE b.series_id = g.series_id AND b.status IN (1, 2)
						  AND (b.season_number < 0 OR b.episode_number < 0)
					  )
					  AND NOT EXISTS (
						SELECT 1 FROM gap_perfect_series p
						WHERE p.series_id = g.series_id
					  )
				`).Scan(&gapSeries, &gapEpisodes)
			}
			if err == nil {
				data.GapSeriesCount = gapSeries
				data.GapMissingEpisodes = gapEpisodes
			}
		}
		var autofillCfgRaw string
		if err := reader.QueryRowContext(ctx, `SELECT value_json FROM kv_state WHERE key = 'gaps_auto_fill_worker_config'`).Scan(&autofillCfgRaw); err == nil && strings.TrimSpace(autofillCfgRaw) != "" {
			var afCfg struct {
				Enabled bool `json:"enabled"`
			}
			if json.Unmarshal([]byte(autofillCfgRaw), &afCfg) == nil && afCfg.Enabled {
				var toggleRaw string
				if err := reader.QueryRowContext(ctx, `SELECT value_json FROM kv_state WHERE key = 'gaps_auto_fill'`).Scan(&toggleRaw); err == nil && strings.TrimSpace(toggleRaw) != "" {
					var toggles map[string]any
					if json.Unmarshal([]byte(toggleRaw), &toggles) == nil {
						for _, v := range toggles {
							if on, ok := v.(bool); ok && on {
								data.GapAutoFillEnabled = true
								break
							}
						}
					}
				}
			}
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data":   data,
	})
}

func (h *dashboardOverviewHandler) handleDownloads(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	ctx := r.Context()

	forceRefresh := r.URL.Query().Get("refresh") == "1" || strings.EqualFold(r.URL.Query().Get("refresh"), "true")
	now := h.nowFn().UTC()

	if !forceRefresh && h.cacheTTL > 0 {
		h.dlCacheMu.Lock()
		if h.dlCacheData != nil && now.Sub(h.dlCacheAt) < h.cacheTTL {
			cached := cloneDashboardDownloadsData(h.dlCacheData)
			h.dlCacheMu.Unlock()
			writeJSON(w, http.StatusOK, map[string]any{
				"status": "success",
				"data":   cached,
			})
			return
		}
		h.dlCacheMu.Unlock()
	}

	data := h.buildDownloadsData(ctx, now)

	if h.cacheTTL > 0 {
		h.dlCacheMu.Lock()
		h.dlCacheAt = now
		h.dlCacheData = cloneDashboardDownloadsData(&data)
		h.dlCacheMu.Unlock()
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data":   data,
	})
}

func (h *dashboardOverviewHandler) buildDownloadsData(ctx context.Context, now time.Time) dashboardDownloadsData {
	data := dashboardDownloadsData{
		Clients:  make([]dashboardDownloadClient, 0),
		Tasks:    make([]dashboardDownloadTask, 0),
		PTPushes: make([]dashboardPTPush, 0),
		Transfers115: dashboardTransfer115Summary{
			Items: make([]dashboardTransfer115Item, 0),
		},
		UpdatedAt: now.Format(time.RFC3339),
	}

	reader := h.mediaHubReader()
	clients := h.loadDownloadClients(ctx, reader)
	data.ConfiguredClients = len(clients)

	type clientProbeResult struct {
		idx         int
		client      dashboardDownloadClient
		tasks       []dashboardDownloadTask
		downloading int
		seeding     int
		paused      int
		completed   int
		total       int
	}

	results := make([]clientProbeResult, len(clients))
	var wg sync.WaitGroup
	for i, cfg := range clients {
		results[i] = clientProbeResult{
			idx: i,
			client: dashboardDownloadClient{
				ID:      cfg.ID,
				Name:    strings.TrimSpace(cfg.Name),
				Type:    strings.ToLower(strings.TrimSpace(cfg.ClientType)),
				Enabled: cfg.Enabled,
			},
		}
		if results[i].client.Name == "" {
			results[i].client.Name = results[i].client.Type
		}
		if !cfg.Enabled || h.downloader == nil {
			continue
		}

		wg.Add(1)
		go func(index int, clientCfg ingestion.DownloadClientConfig) {
			defer wg.Done()
			fp := dashboardClientCredFingerprint(clientCfg)
			if errMsg, active := h.checkAuthBackoff(clientCfg.ID, fp, now); active {
				results[index].client.Online = false
				results[index].client.Error = errMsg
				return
			}

			timeout := h.clientTimeout
			if timeout <= 0 {
				timeout = dashboardDownloaderQueryTimeout
			}
			probeCtx, cancel := context.WithTimeout(ctx, timeout)
			defer cancel()

			rawTasks, err := h.downloader.ListTasks(probeCtx, clientCfg)
			if err != nil {
				sanitized := sanitizeDashboardClientError(err, clientCfg)
				if isDashboardAuthFailureError(err) {
					h.recordAuthBackoff(clientCfg.ID, fp, now.Add(dashboardAuthBackoff), sanitized)
				}
				results[index].client.Online = false
				results[index].client.Error = sanitized
				return
			}
			h.clearAuthBackoff(clientCfg.ID)

			res := &results[index]
			res.client.Online = true
			res.client.TaskCount = len(rawTasks)
			res.total = len(rawTasks)
			res.tasks = make([]dashboardDownloadTask, 0, len(rawTasks))

			for _, t := range rawTasks {
				res.client.DlSpeed += maxInt64(0, t.DownloadSpeed)
				res.client.UpSpeed += maxInt64(0, t.UploadSpeed)

				normState, bucket, rank := classifyDownloadTaskState(t.State, t.Progress, t.DownloadSpeed, t.UploadSpeed)
				switch bucket {
				case "downloading":
					res.downloading++
				case "seeding":
					res.seeding++
				case "paused":
					res.paused++
				case "completed":
					res.completed++
				}

				progress := t.Progress
				if progress < 0 {
					progress = 0
				}
				if progress > 100 {
					progress = 100
				}

				res.tasks = append(res.tasks, dashboardDownloadTask{
					ID:         strings.TrimSpace(t.ID),
					Hash:       strings.TrimSpace(t.Hash),
					ClientID:   res.client.ID,
					Name:       t.Name,
					Progress:   progress,
					Size:       maxInt64(0, t.SizeBytes),
					DlSpeed:    maxInt64(0, t.DownloadSpeed),
					UpSpeed:    maxInt64(0, t.UploadSpeed),
					State:      normState,
					ClientName: res.client.Name,
					Category:   t.Category,
					addedAt:    t.AddedAt,
					rank:       rank,
				})
			}
		}(i, cfg)
	}
	wg.Wait()

	allTasks := make([]dashboardDownloadTask, 0)
	for _, res := range results {
		data.Clients = append(data.Clients, res.client)
		if res.client.Online {
			data.OnlineClients++
		}
		data.DlSpeed += res.client.DlSpeed
		data.UpSpeed += res.client.UpSpeed
		data.Downloading += res.downloading
		data.Seeding += res.seeding
		data.Paused += res.paused
		data.Completed += res.completed
		data.Total += res.total
		allTasks = append(allTasks, res.tasks...)
	}

	sort.SliceStable(allTasks, func(i, j int) bool {
		if allTasks[i].rank != allTasks[j].rank {
			return allTasks[i].rank < allTasks[j].rank
		}
		if allTasks[i].DlSpeed != allTasks[j].DlSpeed {
			return allTasks[i].DlSpeed > allTasks[j].DlSpeed
		}
		if allTasks[i].UpSpeed != allTasks[j].UpSpeed {
			return allTasks[i].UpSpeed > allTasks[j].UpSpeed
		}
		if allTasks[i].addedAt != allTasks[j].addedAt {
			return allTasks[i].addedAt > allTasks[j].addedAt
		}
		if allTasks[i].Progress != allTasks[j].Progress {
			return allTasks[i].Progress > allTasks[j].Progress
		}
		if allTasks[i].Name != allTasks[j].Name {
			return allTasks[i].Name < allTasks[j].Name
		}
		if allTasks[i].Hash != allTasks[j].Hash {
			return allTasks[i].Hash < allTasks[j].Hash
		}
		return allTasks[i].ID < allTasks[j].ID
	})
	if len(allTasks) > dashboardMaxDownloadTasks {
		allTasks = allTasks[:dashboardMaxDownloadTasks]
	}
	data.Tasks = allTasks

	if reader != nil {
		data.PTPushes = queryRecentPTPushes(ctx, reader, dashboardMaxDownloadPTPushes)
		data.Transfers115 = queryRecent115Transfers(ctx, reader, now, dashboardMax115Transfers)
	}
	data.Upload115 = h.queryDashboardUpload115(ctx, reader, now, dashboardMax115Transfers)

	return data
}

func (h *dashboardOverviewHandler) checkAuthBackoff(clientID int64, fp string, now time.Time) (string, bool) {
	h.authBackoffMu.Lock()
	defer h.authBackoffMu.Unlock()
	if h.authBackoff == nil {
		return "", false
	}
	entry, ok := h.authBackoff[clientID]
	if !ok {
		return "", false
	}
	if entry.fingerprint != fp || !now.Before(entry.until) {
		delete(h.authBackoff, clientID)
		return "", false
	}
	return entry.errMsg, true
}

func (h *dashboardOverviewHandler) recordAuthBackoff(clientID int64, fp string, until time.Time, errMsg string) {
	h.authBackoffMu.Lock()
	defer h.authBackoffMu.Unlock()
	if h.authBackoff == nil {
		h.authBackoff = make(map[int64]dashboardAuthBackoffEntry)
	}
	h.authBackoff[clientID] = dashboardAuthBackoffEntry{
		fingerprint: fp,
		until:       until,
		errMsg:      errMsg,
	}
}

func (h *dashboardOverviewHandler) clearAuthBackoff(clientID int64) {
	h.authBackoffMu.Lock()
	defer h.authBackoffMu.Unlock()
	if h.authBackoff == nil {
		return
	}
	delete(h.authBackoff, clientID)
}

func dashboardClientCredFingerprint(cfg ingestion.DownloadClientConfig) string {
	baseURL := strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	username := strings.TrimSpace(cfg.Username)
	sum := sha256.Sum256([]byte(baseURL + "\x00" + username + "\x00" + cfg.Password))
	return hex.EncodeToString(sum[:])
}

func isDashboardAuthFailureError(err error) bool {
	if err == nil {
		return false
	}
	lower := strings.ToLower(err.Error())
	for _, marker := range []string{
		"authentication",
		"forbidden",
		"ip banned",
		"status=403",
		"status 403",
		"status=401",
		"status 401",
		"decryption failed",
		"fails.",
	} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

func (h *dashboardOverviewHandler) loadDownloadClients(ctx context.Context, reader *sql.DB) []ingestion.DownloadClientConfig {
	if h.deps.Ingestion != nil {
		list, err := h.deps.Ingestion.ListClientsForDispatch(ctx, false)
		if err != nil {
			if h.deps.Logger != nil {
				h.deps.Logger.Warn("dashboard failed to load download clients", "error", logx.RedactInlineSecrets(err.Error()))
			}
			return nil
		}
		return list
	}
	if reader == nil {
		return nil
	}
	rows, err := reader.QueryContext(ctx, `
		SELECT id, COALESCE(name, ''), COALESCE(client_type, 'qbittorrent'),
		       COALESCE(base_url, ''), COALESCE(username, ''),
		       COALESCE(enabled, 1), COALESCE(is_default, 0),
		       COALESCE(verify_tls, 1), COALESCE(default_category, '')
		FROM download_clients
		ORDER BY is_default DESC, id ASC
	`)
	if err != nil {
		return nil
	}
	defer rows.Close()
	out := make([]ingestion.DownloadClientConfig, 0)
	for rows.Next() {
		var cfg ingestion.DownloadClientConfig
		var enabled, isDef, verifyTLS int
		if scanErr := rows.Scan(
			&cfg.ID, &cfg.Name, &cfg.ClientType, &cfg.BaseURL, &cfg.Username,
			&enabled, &isDef, &verifyTLS, &cfg.DefaultCategory,
		); scanErr == nil {
			cfg.Enabled = enabled != 0
			cfg.IsDefault = isDef != 0
			cfg.VerifyTLS = verifyTLS != 0
			out = append(out, cfg)
		}
	}
	return out
}

func queryRecentPTPushes(ctx context.Context, reader *sql.DB, limit int) []dashboardPTPush {
	out := make([]dashboardPTPush, 0)
	if reader == nil || limit <= 0 {
		return out
	}
	rows, err := reader.QueryContext(ctx, `
		SELECT
			id,
			COALESCE(torrent_title, ''),
			COALESCE(site_name, ''),
			COALESCE(status, ''),
			COALESCE(dry_run, 1),
			COALESCE(size_bytes, 0),
			COALESCE(created_at, '')
		FROM pt_dispatch_history
		ORDER BY created_at DESC, id DESC
		LIMIT ?
	`, limit)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var item dashboardPTPush
		var dryRun int
		if scanErr := rows.Scan(
			&item.ID,
			&item.Title,
			&item.SiteName,
			&item.Status,
			&dryRun,
			&item.SizeBytes,
			&item.CreatedAt,
		); scanErr == nil {
			item.DryRun = dryRun != 0
			out = append(out, item)
		}
	}
	return out
}

func queryRecent115Transfers(ctx context.Context, reader *sql.DB, now time.Time, limit int) dashboardTransfer115Summary {
	summary := dashboardTransfer115Summary{
		Items: make([]dashboardTransfer115Item, 0),
	}
	if reader == nil || limit <= 0 {
		return summary
	}
	cutoff := now.Add(-24 * time.Hour).UTC().Format(time.RFC3339)

	var total, recent24h int
	if err := reader.QueryRowContext(ctx, `
		SELECT
			COUNT(*),
			COALESCE(SUM(CASE WHEN created_at >= ? THEN 1 ELSE 0 END), 0)
		FROM quark115_jobs
	`, cutoff).Scan(&total, &recent24h); err == nil {
		summary.Total = total
		summary.Recent24h = recent24h
	}

	rows, err := reader.QueryContext(ctx, `
		SELECT
			id,
			COALESCE(NULLIF(series_name, ''), NULLIF(target_path, ''), '115 转存任务'),
			COALESCE(status, 'pending'),
			COALESCE(dry_run, 1),
			COALESCE(processed_items, 0),
			COALESCE(total_items, 0),
			COALESCE(created_at, '')
		FROM quark115_jobs
		ORDER BY created_at DESC, rowid DESC
		LIMIT ?
	`, limit)
	if err != nil {
		return summary
	}
	defer rows.Close()
	for rows.Next() {
		var item dashboardTransfer115Item
		var dryRun int
		if scanErr := rows.Scan(
			&item.ID,
			&item.Title,
			&item.Status,
			&dryRun,
			&item.ProcessedItems,
			&item.TotalItems,
			&item.CreatedAt,
		); scanErr == nil {
			item.DryRun = dryRun != 0
			summary.Items = append(summary.Items, item)
		}
	}
	return summary
}

func classifyDownloadTaskState(rawState string, progress float64, dlSpeed, upSpeed int64) (normState, bucket string, rank int) {
	s := strings.ToLower(strings.TrimSpace(rawState))
	switch s {
	case "downloading", "forceddl", "metadl", "allocating", "checkingdl", "queueddl":
		if dlSpeed > 0 {
			return "downloading", "downloading", 0
		}
		return "downloading", "downloading", 1
	case "stalleddl", "stalled":
		return "stalled", "downloading", 1
	case "seeding", "uploading", "forcedup", "stalledup", "queuedup", "checkingup":
		if upSpeed > 0 {
			return "seeding", "seeding", 2
		}
		return "seeding", "seeding", 3
	case "paused", "pauseddl", "stopped", "stoppeddl":
		if progress >= 100 {
			return "completed", "completed", 5
		}
		return "paused", "paused", 4
	case "pausedup", "stoppedup", "completed":
		return "completed", "completed", 5
	case "error", "missingfiles":
		return "error", "other", 6
	case "queued":
		return "queued", "downloading", 1
	default:
		if dlSpeed > 0 {
			return "downloading", "downloading", 0
		}
		if progress >= 100 {
			return "completed", "completed", 5
		}
		return "paused", "paused", 4
	}
}

func sanitizeDashboardClientError(err error, cfg ingestion.DownloadClientConfig) string {
	if err == nil {
		return ""
	}
	msg := err.Error()
	// Strip any embedded user:pass@ credentials from URLs in transport errors.
	msg = credentialURLPattern.ReplaceAllString(msg, "${1}[REDACTED]@")
	if raw := strings.TrimSpace(cfg.BaseURL); raw != "" {
		if u, parseErr := url.Parse(raw); parseErr == nil {
			if u.User != nil {
				if p, ok := u.User.Password(); ok && p != "" {
					msg = strings.ReplaceAll(msg, p, logx.RedactedValue)
					msg = strings.ReplaceAll(msg, url.QueryEscape(p), logx.RedactedValue)
				}
				if un := u.User.Username(); len(un) >= 3 {
					msg = strings.ReplaceAll(msg, un, logx.RedactedValue)
				}
			}
			if u.RawQuery != "" {
				msg = strings.ReplaceAll(msg, u.RawQuery, logx.RedactedValue)
			}
		}
	}
	for _, secret := range []string{cfg.Password, url.QueryEscape(cfg.Password)} {
		if secret != "" {
			msg = strings.ReplaceAll(msg, secret, logx.RedactedValue)
		}
	}
	if len(cfg.Username) >= 4 {
		msg = strings.ReplaceAll(msg, cfg.Username, logx.RedactedValue)
	}
	msg = logx.RedactInlineSecrets(msg)
	msg = strings.TrimSpace(msg)
	runes := []rune(msg)
	if len(runes) > 160 {
		msg = string(runes[:160]) + "..."
	}
	return msg
}

func (h *dashboardOverviewHandler) queryDashboardUpload115(ctx context.Context, reader *sql.DB, now time.Time, limit int) *dashboardUpload115Summary {
	if limit <= 0 {
		limit = dashboardMax115Transfers
	}
	if h.deps.Upload115 != nil {
		sum, err := h.deps.Upload115.GetDashboardSummary(ctx, limit)
		if err == nil && sum != nil {
			out := &dashboardUpload115Summary{
				Enabled:     sum.Enabled,
				ActiveCount: sum.ActiveCount,
				QueuedCount: sum.QueuedCount,
				SpeedBPS:    sum.SpeedBPS,
				Total:       sum.Total,
				Recent24h:   sum.Recent24h,
				ActiveJobs:  make([]dashboardUpload115Item, 0, len(sum.ActiveJobs)),
				RecentJobs:  make([]dashboardUpload115Item, 0, len(sum.RecentJobs)),
			}
			for _, aj := range sum.ActiveJobs {
				out.ActiveJobs = append(out.ActiveJobs, dashboardUpload115Item{
					ID:              aj.ID,
					Title:           aj.Title,
					MediaType:       aj.MediaType,
					Status:          aj.Status,
					UploadMode:      aj.UploadMode,
					ProgressPercent: aj.ProgressPercent,
					UploadedBytes:   aj.UploadedBytes,
					TotalBytes:      aj.TotalBytes,
					SpeedBPS:        aj.SpeedBPS,
					ETASeconds:      aj.ETASeconds,
					FileCount:       aj.FileCount,
					CompletedFiles:  aj.CompletedFiles,
					CurrentFile:     aj.CurrentFile,
					TargetPath:      aj.TargetPath,
					ErrorMessage:    aj.ErrorMessage,
					DurationMS:      aj.DurationMS,
					FinishedAt:      aj.FinishedAt,
				})
			}
			for _, rj := range sum.RecentJobs {
				out.RecentJobs = append(out.RecentJobs, dashboardUpload115Item{
					ID:              rj.ID,
					Title:           rj.Title,
					MediaType:       rj.MediaType,
					Status:          rj.Status,
					UploadMode:      rj.UploadMode,
					ProgressPercent: rj.ProgressPercent,
					UploadedBytes:   rj.UploadedBytes,
					TotalBytes:      rj.TotalBytes,
					SpeedBPS:        rj.SpeedBPS,
					ETASeconds:      rj.ETASeconds,
					FileCount:       rj.FileCount,
					CompletedFiles:  rj.CompletedFiles,
					CurrentFile:     rj.CurrentFile,
					TargetPath:      rj.TargetPath,
					ErrorMessage:    rj.ErrorMessage,
					DurationMS:      rj.DurationMS,
					CreatedAt:       rj.CreatedAt,
					FinishedAt:      rj.FinishedAt,
				})
			}
			return out
		}
	}
	if reader == nil {
		return nil
	}
	var enabledInt int
	if err := reader.QueryRowContext(ctx, `SELECT COALESCE(enabled, 0) FROM upload115_config WHERE id = 1`).Scan(&enabledInt); err != nil {
		return nil
	}
	out := &dashboardUpload115Summary{
		Enabled:    enabledInt != 0,
		ActiveJobs: make([]dashboardUpload115Item, 0),
		RecentJobs: make([]dashboardUpload115Item, 0),
	}
	cutoff := now.Add(-24 * time.Hour).UTC().Format(time.RFC3339)
	_ = reader.QueryRowContext(ctx, `
		SELECT
			COUNT(*),
			COALESCE(SUM(CASE WHEN created_at >= ? THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN status = 'queued' THEN 1 ELSE 0 END), 0)
		FROM upload115_jobs
	`, cutoff).Scan(&out.Total, &out.Recent24h, &out.QueuedCount)

	scanRows := func(rows *sql.Rows) []dashboardUpload115Item {
		defer rows.Close()
		list := make([]dashboardUpload115Item, 0)
		for rows.Next() {
			var it dashboardUpload115Item
			if sErr := rows.Scan(
				&it.ID, &it.Title, &it.MediaType, &it.Status, &it.UploadMode,
				&it.UploadedBytes, &it.TotalBytes, &it.SpeedBPS,
				&it.FileCount, &it.CompletedFiles, &it.CurrentFile,
				&it.TargetPath, &it.ErrorMessage, &it.DurationMS,
				&it.CreatedAt, &it.FinishedAt,
			); sErr == nil {
				if it.Status == "completed" {
					it.ProgressPercent = 100
				} else if it.TotalBytes > 0 {
					pct := float64(it.UploadedBytes) / float64(it.TotalBytes) * 100
					if pct > 100 {
						pct = 100
					}
					it.ProgressPercent = float64(int64(pct*100+0.5)) / 100
				}
				if it.Status == "uploading" && it.SpeedBPS > 0 && it.TotalBytes > it.UploadedBytes {
					it.ETASeconds = (it.TotalBytes - it.UploadedBytes) / it.SpeedBPS
					if it.ETASeconds == 0 {
						it.ETASeconds = 1
					}
				}
				list = append(list, it)
			}
		}
		return list
	}

	if activeRows, err := reader.QueryContext(ctx, `
		SELECT id, COALESCE(title, ''), COALESCE(media_type, 'movie'), COALESCE(status, ''), COALESCE(upload_mode, ''),
		       COALESCE(uploaded_bytes, 0), COALESCE(total_bytes, 0), COALESCE(speed_bps, 0),
		       COALESCE(file_count, 0), COALESCE(completed_files, 0), COALESCE(current_file, ''),
		       COALESCE(target_path, ''), COALESCE(error_message, ''), COALESCE(duration_ms, 0),
		       COALESCE(created_at, ''), COALESCE(finished_at, '')
		FROM upload115_jobs
		WHERE status IN ('hashing', 'uploading')
		ORDER BY id ASC
	`); err == nil {
		out.ActiveJobs = scanRows(activeRows)
		out.ActiveCount = len(out.ActiveJobs)
		for _, aj := range out.ActiveJobs {
			out.SpeedBPS += aj.SpeedBPS
		}
	}
	if recentRows, err := reader.QueryContext(ctx, `
		SELECT id, COALESCE(title, ''), COALESCE(media_type, 'movie'), COALESCE(status, ''), COALESCE(upload_mode, ''),
		       COALESCE(uploaded_bytes, 0), COALESCE(total_bytes, 0), COALESCE(speed_bps, 0),
		       COALESCE(file_count, 0), COALESCE(completed_files, 0), COALESCE(current_file, ''),
		       COALESCE(target_path, ''), COALESCE(error_message, ''), COALESCE(duration_ms, 0),
		       COALESCE(created_at, ''), COALESCE(finished_at, '')
		FROM upload115_jobs
		ORDER BY id DESC
		LIMIT ?
	`, limit); err == nil {
		out.RecentJobs = scanRows(recentRows)
	}
	return out
}

func cloneDashboardDownloadsData(src *dashboardDownloadsData) *dashboardDownloadsData {
	if src == nil {
		return nil
	}
	cp := *src
	cp.Clients = append([]dashboardDownloadClient(nil), src.Clients...)
	cp.Tasks = append([]dashboardDownloadTask(nil), src.Tasks...)
	cp.PTPushes = append([]dashboardPTPush(nil), src.PTPushes...)
	cp.Transfers115 = dashboardTransfer115Summary{
		Total:     src.Transfers115.Total,
		Recent24h: src.Transfers115.Recent24h,
		Items:     append([]dashboardTransfer115Item(nil), src.Transfers115.Items...),
	}
	if src.Upload115 != nil {
		uCopy := *src.Upload115
		uCopy.ActiveJobs = append([]dashboardUpload115Item(nil), src.Upload115.ActiveJobs...)
		uCopy.RecentJobs = append([]dashboardUpload115Item(nil), src.Upload115.RecentJobs...)
		cp.Upload115 = &uCopy
	}
	return &cp
}
