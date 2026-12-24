package cloud115

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"mediahub-go/internal/platform/logx"
)

// APIError represents an HTTP or 115 JSON business/risk error with cookie redaction.
type APIError struct {
	StatusCode  int
	ErrNo       int
	Method      string
	Path        string
	Message     string
	RiskControl bool
	cookie      string
	proxyURL    string
}

func (e *APIError) Error() string {
	msg := redactCookieSecrets(strings.TrimSpace(e.Message), e.cookie, e.proxyURL)
	if len(msg) > 256 {
		msg = msg[:256] + "..."
	}
	if e.ErrNo != 0 {
		if msg == "" {
			return fmt.Sprintf("cloud115 %s %s: status=%d errno=%d", e.Method, e.Path, e.StatusCode, e.ErrNo)
		}
		return fmt.Sprintf("cloud115 %s %s: status=%d errno=%d: %s", e.Method, e.Path, e.StatusCode, e.ErrNo, msg)
	}
	if msg == "" {
		return fmt.Sprintf("cloud115 %s %s: status=%d", e.Method, e.Path, e.StatusCode)
	}
	return fmt.Sprintf("cloud115 %s %s: status=%d: %s", e.Method, e.Path, e.StatusCode, msg)
}

// Folder represents a directory entry returned by 115 ListFolders.
type Folder struct {
	CID       string `json:"cid"`
	ParentCID string `json:"pid"`
	Name      string `json:"name"`
	Count     int    `json:"count,omitempty"`
	UpdatedAt string `json:"updated_at,omitempty"`
}

// FileEntry represents a file or directory entry returned by 115 ListFiles or SearchFiles.
type FileEntry struct {
	FileID          string  `json:"file_id,omitempty"`
	CID             string  `json:"cid,omitempty"`
	ParentCID       string  `json:"pid,omitempty"`
	Name            string  `json:"name"`
	PickCode        string  `json:"pick_code,omitempty"`
	Size            int64   `json:"size,omitempty"`
	Sha1            string  `json:"sha1,omitempty"`
	IsDir           bool    `json:"is_dir"`
	VideoDefinition int     `json:"vdi,omitempty"`
	PlayLong        float64 `json:"play_long,omitempty"`
	UpdatedAt       string  `json:"updated_at,omitempty"`
}

// VideoPlayInfo holds native 115 video metadata returned by /files/video.
type VideoPlayInfo struct {
	PickCode        string  `json:"pick_code,omitempty"`
	FileName        string  `json:"file_name,omitempty"`
	FileSize        int64   `json:"file_size,omitempty"`
	Width           int     `json:"width,omitempty"`
	Height          int     `json:"height,omitempty"`
	PlayLong        float64 `json:"play_long,omitempty"`
	VideoDefinition int     `json:"vdi,omitempty"`
	VideoCodec      string  `json:"video_codec,omitempty"`
	HasHDR          bool    `json:"has_hdr,omitempty"`
	HasDoVi         bool    `json:"has_dovi,omitempty"`
}

// QuotaInfo represents 115 account storage quota metrics.
type QuotaInfo struct {
	TotalBytes  int64   `json:"total_bytes"`
	UsedBytes   int64   `json:"used_bytes"`
	RemainBytes int64   `json:"remain_bytes"`
	UsedPercent float64 `json:"used_percent"`
}

// MoveRequest configures a SafeMove call.
type MoveRequest struct {
	FileIDs   []string `json:"file_ids"`
	TargetCID string   `json:"target_cid"`
	DryRun    bool     `json:"dry_run,omitempty"`
}

// MoveResult summarizes the outcome of SafeMove.
type MoveResult struct {
	OK         bool     `json:"ok"`
	DryRun     bool     `json:"dry_run"`
	TargetCID  string   `json:"target_cid"`
	FileIDs    []string `json:"file_ids"`
	MovedCount int      `json:"moved_count"`
	Message    string   `json:"message,omitempty"`
}

// DeleteRequest configures a SafeDelete call (moves items to recycle bin).
type DeleteRequest struct {
	FileIDs   []string `json:"file_ids"`
	ParentCID string   `json:"parent_cid,omitempty"`
	DryRun    bool     `json:"dry_run,omitempty"`
}

// DeleteResult summarizes the outcome of SafeDelete.
type DeleteResult struct {
	OK           bool     `json:"ok"`
	DryRun       bool     `json:"dry_run"`
	ParentCID    string   `json:"parent_cid,omitempty"`
	FileIDs      []string `json:"file_ids"`
	DeletedCount int      `json:"deleted_count"`
	Message      string   `json:"message,omitempty"`
}

// TransferShareRequest configures a TransferShare call.
type TransferShareRequest struct {
	ShareCode   string   `json:"share_code"`
	ShareURL    string   `json:"share_url,omitempty"`
	ReceiveCode string   `json:"receive_code,omitempty"`
	TargetCID   string   `json:"target_cid"`
	FileIDs     []string `json:"file_ids,omitempty"`
	DryRun      bool     `json:"dry_run,omitempty"`
}

// TransferShareResult summarizes the outcome of TransferShare.
type TransferShareResult struct {
	OK        bool   `json:"ok"`
	Confirmed bool   `json:"-"`
	DryRun    bool   `json:"dry_run"`
	ShareCode string `json:"share_code"`
	TargetCID string `json:"target_cid"`
	Message   string `json:"message,omitempty"`
}

// OfflineTaskRequest configures a CreateOfflineTask call (115 Web offline download: magnet / ed2k / direct link).
type OfflineTaskRequest struct {
	HTTPTimeout time.Duration `json:"-"`                    // Budget for the offline HTTP exchange, after acquiring a batch slot.
	URL         string        `json:"url"`                  // 离线链接（magnet / ed2k / http 直链）
	TargetCID   string        `json:"target_cid,omitempty"` // 115 目标目录 cid，缺省 "0"（根目录）
	DryRun      bool          `json:"dry_run,omitempty"`
}

// OfflineTaskResult summarizes the outcome of CreateOfflineTask or RelayOfflineToPrimary.
type OfflineTaskResult struct {
	OK        bool            `json:"ok"`
	DryRun    bool            `json:"dry_run"`
	Relayed   bool            `json:"relayed,omitempty"`
	Pending   bool            `json:"pending,omitempty"`
	URL       string          `json:"url"` // 归一化后的提交链接（ed2k 为标准化形式）
	TargetCID string          `json:"target_cid"`
	Message   string          `json:"message,omitempty"`
	Raw       json.RawMessage `json:"raw,omitempty"` // 115 原始响应
}

// OfflineTask represents one entry from 115 /web/lixian/?ct=lixian&ac=task_lists.
type OfflineTask struct {
	InfoHash    string  `json:"info_hash"`
	Name        string  `json:"name"`
	URL         string  `json:"url"`
	Status      int     `json:"status"`       // 2=done, 1=downloading, 0=waiting, -1=failed
	PercentDone float64 `json:"percent_done"` // 0..100
	FileID      string  `json:"file_id,omitempty"`
	TargetCID   string  `json:"wp_path_id,omitempty"`
	Size        int64   `json:"size,omitempty"`
}

// ShareLinkResult represents a temporary encrypted 115 share created by /share/send.
type ShareLinkResult struct {
	ShareCode   string `json:"share_code"`
	ReceiveCode string `json:"receive_code"`
	ShareURL    string `json:"share_url"`
}

var _ = logx.RedactedValue

// ShareSnapRequest configures a GetShareSnap call (one page of a 115 share
// file listing, legacy Cloud115Client.get_share_snap).
type ShareSnapRequest struct {
	ShareCode   string `json:"share_code"`
	ReceiveCode string `json:"receive_code,omitempty"`
	CID         string `json:"cid,omitempty"`
	Offset      int    `json:"offset"`
	Limit       int    `json:"limit"`
}

// ShareSnapItem is one file or folder entry inside a 115 share snapshot page.
// Field names follow the raw 115 /share/snap keys (n/fc/cid/fid/s).
type ShareSnapItem struct {
	Name   string `json:"name"`
	FileID string `json:"file_id,omitempty"`
	CID    string `json:"cid,omitempty"`
	IsDir  bool   `json:"is_dir"`
	Size   int64  `json:"size,omitempty"`
}

// ShareSnapResult is one decoded page of a 115 share snapshot.
type ShareSnapResult struct {
	Items  []ShareSnapItem `json:"items"`
	Count  int             `json:"count"`
	Offset int             `json:"offset"`
}
