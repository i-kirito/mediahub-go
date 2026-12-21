package moviepilot

import (
	"fmt"
	"net/url"
	"strings"

	"mediahub-go/internal/platform/logx"
)

// APIError represents a non-2xx or rejected response returned by MoviePilot.
// Tokens are always redacted in Error().
type APIError struct {
	StatusCode int
	Method     string
	Path       string
	Message    string
	token      string
}

func (e *APIError) Error() string {
	msg := strings.TrimSpace(e.Message)
	if e.token != "" {
		msg = strings.ReplaceAll(msg, e.token, logx.RedactedValue)
		msg = strings.ReplaceAll(msg, url.QueryEscape(e.token), logx.RedactedValue)
	}
	msg = logx.RedactInlineSecrets(msg)
	if len(msg) > 256 {
		msg = msg[:256] + "..."
	}
	if msg == "" {
		return fmt.Sprintf("moviepilot %s %s: status %d", e.Method, e.Path, e.StatusCode)
	}
	return fmt.Sprintf("moviepilot %s %s: status %d: %s", e.Method, e.Path, e.StatusCode, msg)
}

// HealthResult represents MoviePilot system health status.
type HealthResult struct {
	OK         bool   `json:"ok"`
	StatusCode int    `json:"status_code"`
	Status     string `json:"status,omitempty"`
	Version    string `json:"version,omitempty"`
	Message    string `json:"message,omitempty"`
	LatencyMS  int64  `json:"latency_ms"`
}

// DownloadTask represents an active or queued download item returned by MoviePilot /api/v1/download/.
type DownloadTask struct {
	Hash          string  `json:"hash"`
	Title         string  `json:"title"`
	Name          string  `json:"name"`
	State         string  `json:"state"`
	Progress      float64 `json:"progress"`
	Size          int64   `json:"size"`
	Downloaded    int64   `json:"downloaded"`
	DownloadSpeed int64   `json:"download_speed,omitempty"`
	UploadSpeed   int64   `json:"upload_speed,omitempty"`
	LeftTime      string  `json:"left_time,omitempty"`
	Client        string  `json:"downloader,omitempty"`
	SavePath      string  `json:"save_path,omitempty"`
	TMDBID        int     `json:"tmdbid,omitempty"`
}

// SubscribeItem represents a MoviePilot subscription item returned by /api/v1/subscribe/.
type SubscribeItem struct {
	ID           int    `json:"id"`
	Name         string `json:"name"`
	Year         string `json:"year"`
	Type         string `json:"type"`
	TMDBID       int    `json:"tmdbid"`
	IMDBID       string `json:"imdbid,omitempty"`
	Season       int    `json:"season"`
	TotalEpisode int    `json:"total_episode"`
	LackEpisode  int    `json:"lack_episode"`
	State        string `json:"state"`
	BestVersion  int    `json:"best_version"`
	Filter       string `json:"filter,omitempty"`
	Include      string `json:"include,omitempty"`
	Exclude      string `json:"exclude,omitempty"`
	SavePath     string `json:"save_path,omitempty"`
	Downloader   string `json:"downloader,omitempty"`
	LastUpdate   string `json:"last_update,omitempty"`
}

// AddSubscribeRequest defines parameters for creating a MoviePilot subscription via POST /api/v1/subscribe/.
type AddSubscribeRequest struct {
	Name         string `json:"name,omitempty"`
	Type         string `json:"type,omitempty"` // e.g. "电视剧" or "电影" or "tv"/"movie"
	Year         string `json:"year,omitempty"`
	TMDBID       int    `json:"tmdbid,omitempty"`
	Season       int    `json:"season,omitempty"`
	TotalEpisode int    `json:"total_episode,omitempty"`
	StartEpisode int    `json:"start_episode,omitempty"`
	BestVersion  int    `json:"best_version,omitempty"`
	SavePath     string `json:"save_path,omitempty"`
	Downloader   string `json:"downloader,omitempty"`
	Filter       string `json:"filter,omitempty"`
	Include      string `json:"include,omitempty"`
	Exclude      string `json:"exclude,omitempty"`
}

// SubscribeResult represents the outcome of AddSubscribe.
type SubscribeResult struct {
	OK      bool   `json:"ok"`
	ID      int    `json:"id,omitempty"`
	Message string `json:"message,omitempty"`
}

// TransferHistoryItem represents a transfer history record returned by MoviePilot
// GET /api/v1/history/transfer.
type TransferHistoryItem struct {
	ID          int    `json:"id"`
	Src         string `json:"src"`
	SrcStorage  string `json:"src_storage,omitempty"`
	Dest        string `json:"dest"`
	DestStorage string `json:"dest_storage,omitempty"`
	Title       string `json:"title"`
	Year        string `json:"year"`
	Type        string `json:"type"`
	TMDBID      int    `json:"tmdbid"`
	Seasons     string `json:"seasons,omitempty"`
	Episodes    string `json:"episodes,omitempty"`
	Status      bool   `json:"status"`
	ErrMsg      string `json:"errmsg,omitempty"`
	Date        string `json:"date"`
}
