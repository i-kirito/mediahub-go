package emby

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"mediahub-go/internal/platform/logx"
)

const fbzOrganizerMappingsPath = "/api/admin/organizer/mappings"

var fbzOrganizerMappingID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

func ValidFBZOrganizerMappingID(id string) bool {
	return fbzOrganizerMappingID.MatchString(id)
}

type FBZOrganizerMapping struct {
	ID                  FBZID  `json:"id"`
	Name                string `json:"name"`
	SourceMode          string `json:"sourceMode"`
	SourcePath          string `json:"sourcePath"`
	TargetPath          string `json:"targetPath"`
	Enabled             bool   `json:"enabled"`
	DedupeIdenticalSha1 bool   `json:"dedupeIdenticalSha1"`
}

type FBZOrganizerScanResult struct {
	JobID  FBZID
	Status string
}

func (c *HTTPClient) fbzOrganizerCall(ctx context.Context, method, path string, body any) ([]byte, error) {
	if !c.Configured() {
		return nil, ErrNotConfigured
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	client := c.fbzNoRedirect(strings.TrimSuffix(c.baseURL, "/emby"))
	raw, err := client.doRawLimited(ctx, method, path, nil, body, true, 4<<20)
	if err == nil {
		return raw, nil
	}
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		return nil, fmt.Errorf("FBZ 整理器请求失败（HTTP %d）", apiErr.StatusCode)
	}
	if ctx.Err() != nil {
		return nil, fmt.Errorf("FBZ 整理器请求中断：%w", ctx.Err())
	}
	return nil, errors.New("FBZ 整理器请求失败或响应超限")
}

func (c *HTTPClient) redactOrganizerText(value string) string {
	return logx.RedactInlineSecrets(strings.ReplaceAll(value, c.apiKey, "[REDACTED]"))
}

func (c *HTTPClient) ListFBZOrganizerMappings(ctx context.Context) ([]FBZOrganizerMapping, error) {
	raw, err := c.fbzOrganizerCall(ctx, http.MethodGet, fbzOrganizerMappingsPath, nil)
	if err != nil {
		return nil, err
	}
	var result struct {
		Items []FBZOrganizerMapping `json:"items"`
	}
	if json.Unmarshal(raw, &result) != nil || result.Items == nil {
		return nil, errors.New("FBZ 整理映射列表格式无效")
	}
	seen := make(map[FBZID]bool, len(result.Items))
	for i := range result.Items {
		mapping := &result.Items[i]
		if !ValidFBZOrganizerMappingID(string(mapping.ID)) || seen[mapping.ID] || c.redactOrganizerText(string(mapping.ID)) != string(mapping.ID) {
			return nil, errors.New("FBZ 整理映射 ID 无效或重复")
		}
		seen[mapping.ID] = true
		mapping.Name = c.redactOrganizerText(mapping.Name)
		mapping.SourceMode = c.redactOrganizerText(mapping.SourceMode)
		mapping.SourcePath = c.redactOrganizerText(mapping.SourcePath)
		mapping.TargetPath = c.redactOrganizerText(mapping.TargetPath)
	}
	return result.Items, nil
}

func (c *HTTPClient) TriggerFBZOrganizerScan(ctx context.Context, mappingID string) (FBZOrganizerScanResult, error) {
	if !ValidFBZOrganizerMappingID(mappingID) {
		return FBZOrganizerScanResult{}, errors.New("FBZ 整理映射 ID 格式无效")
	}
	raw, err := c.fbzOrganizerCall(ctx, http.MethodPost, fbzOrganizerMappingsPath+"/"+url.PathEscape(mappingID)+"/scan", struct{}{})
	if err != nil {
		return FBZOrganizerScanResult{}, err
	}
	var result struct {
		Job struct {
			ID     FBZID  `json:"id"`
			Status string `json:"status"`
		} `json:"job"`
	}
	if json.Unmarshal(raw, &result) != nil || strings.TrimSpace(string(result.Job.ID)) == "" ||
		strings.TrimSpace(result.Job.Status) == "" || c.redactOrganizerText(string(result.Job.ID)) != string(result.Job.ID) {
		return FBZOrganizerScanResult{}, errors.New("FBZ 整理扫描缺少有效任务回执")
	}
	return FBZOrganizerScanResult{JobID: result.Job.ID, Status: c.redactOrganizerText(result.Job.Status)}, nil
}
