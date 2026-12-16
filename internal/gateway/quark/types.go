package quark

import (
	"fmt"
	"strings"
)

// APIError represents an HTTP or Quark Drive JSON business error with strict Cookie redaction.
type APIError struct {
	StatusCode int
	Code       int
	Method     string
	Path       string
	Message    string
	cookie     string
	proxyURL   string
}

func (e *APIError) Error() string {
	msg := redactCookieSecrets(strings.TrimSpace(e.Message), e.cookie, e.proxyURL)
	if len(msg) > 256 {
		msg = msg[:256] + "..."
	}
	if e.Code != 0 {
		if msg == "" {
			return fmt.Sprintf("quark %s %s: status=%d code=%d", e.Method, e.Path, e.StatusCode, e.Code)
		}
		return fmt.Sprintf("quark %s %s: status=%d code=%d: %s", e.Method, e.Path, e.StatusCode, e.Code, msg)
	}
	if msg == "" {
		return fmt.Sprintf("quark %s %s: status=%d", e.Method, e.Path, e.StatusCode)
	}
	return fmt.Sprintf("quark %s %s: status=%d: %s", e.Method, e.Path, e.StatusCode, msg)
}

// ShareFile describes a file or directory inside a Quark share link.
type ShareFile struct {
	FID           string `json:"fid"`
	FileName      string `json:"file_name"`
	ParentFID     string `json:"pdir_fid,omitempty"`
	Size          int64  `json:"size"`
	IsDir         bool   `json:"is_dir"`
	ShareFIDToken string `json:"share_fid_token,omitempty"`
	FormatType    string `json:"format_type,omitempty"`
	UpdatedAt     int64  `json:"updated_at,omitempty"`
}

// ShareFilesResult holds the resolved stoken and file list of a Quark share link.
type ShareFilesResult struct {
	PwdID string      `json:"pwd_id"`
	Stoken string     `json:"stoken"`
	Title string      `json:"title,omitempty"`
	Files []ShareFile `json:"files"`
}

// QuotaInfo represents Quark account storage quota metrics.
type QuotaInfo struct {
	TotalBytes  int64   `json:"total_bytes"`
	UsedBytes   int64   `json:"used_bytes"`
	RemainBytes int64   `json:"remain_bytes"`
	UsedPercent float64 `json:"used_percent"`
	MemberType  string  `json:"member_type,omitempty"`
}

// SaveShareRequest configures a SaveShare operation.
// DryRun defaults to true (zero outbound mutations) when omitted (nil) or when client DryRun is enabled.
type SaveShareRequest struct {
	ShareURL    string   `json:"share_url,omitempty"`
	PwdID       string   `json:"pwd_id,omitempty"`
	Passcode    string   `json:"passcode,omitempty"`
	Stoken      string   `json:"stoken,omitempty"`
	FileIDs     []string `json:"file_ids,omitempty"`
	FIDTokens   []string `json:"fid_tokens,omitempty"`
	TargetDirID string   `json:"target_dir_id,omitempty"`
	DryRun      *bool    `json:"dry_run,omitempty"`
}

// SaveShareResult summarizes the outcome of SaveShare.
type SaveShareResult struct {
	OK          bool     `json:"ok"`
	DryRun      bool     `json:"dry_run"`
	PwdID       string   `json:"pwd_id"`
	TaskID      string   `json:"task_id,omitempty"`
	TargetDirID string   `json:"target_dir_id"`
	FileIDs     []string `json:"file_ids,omitempty"`
	SavedCount  int      `json:"saved_count"`
	Message     string   `json:"message,omitempty"`
}

// BoolPtr returns a pointer to v for optional boolean configuration fields.
func BoolPtr(v bool) *bool {
	return &v
}
