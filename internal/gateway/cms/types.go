package cms

import (
	"fmt"
	"strings"

	"mediahub-go/internal/platform/logx"
)

// APIError represents a non-2xx HTTP response returned by CMS.
// Secrets are always redacted in Error().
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
	}
	msg = logx.RedactInlineSecrets(msg)
	if len(msg) > 256 {
		msg = msg[:256] + "..."
	}
	if msg == "" {
		return fmt.Sprintf("cms %s %s: status %d", e.Method, e.Path, e.StatusCode)
	}
	return fmt.Sprintf("cms %s %s: status %d: %s", e.Method, e.Path, e.StatusCode, msg)
}

// HealthResult describes the CMS /health endpoint response.
type HealthResult struct {
	OK         bool   `json:"ok"`
	StatusCode int    `json:"status_code"`
	Status     string `json:"status,omitempty"`
	Version    string `json:"version,omitempty"`
	Message    string `json:"message,omitempty"`
	LatencyMS  int64  `json:"latency_ms"`
}

// STRMProbeResult describes the outcome of probing a CMS .strm redirect URL
// (e.g. :9527 -> 302) and optionally validating the 115 CDN byte-range response (206).
type STRMProbeResult struct {
	URL           string `json:"url"`
	EncodedURL    string `json:"encoded_url"`
	StatusCode    int    `json:"status_code"`
	Location      string `json:"location,omitempty"`
	LatencyMS     int64  `json:"latency_ms"`
	CDNChecked    bool   `json:"cdn_checked"`
	CDNStatusCode int    `json:"cdn_status_code,omitempty"`
	CDNRangeOK    bool   `json:"cdn_range_ok,omitempty"`
	ContentRange  string `json:"content_range,omitempty"`
	BytesRead     int    `json:"bytes_read,omitempty"`
	CDNLatencyMS  int64  `json:"cdn_latency_ms,omitempty"`
}

// SyncResult describes the response of TriggerSync.
type SyncResult struct {
	OK      bool   `json:"ok"`
	TaskID  string `json:"task_id,omitempty"`
	Status  string `json:"status,omitempty"`
	Message string `json:"message,omitempty"`
	Path    string `json:"path,omitempty"`
}

// SyncStatus describes the response of QueryStatus.
type SyncStatus struct {
	OK          bool   `json:"ok"`
	Running     bool   `json:"running"`
	State       string `json:"state,omitempty"`
	QueueSize   int    `json:"queue_size"`
	SyncedCount int64  `json:"synced_count,omitempty"`
	LastSyncAt  string `json:"last_sync_at,omitempty"`
	Version     string `json:"version,omitempty"`
	Message     string `json:"message,omitempty"`
}
