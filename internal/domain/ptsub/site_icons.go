package ptsub

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	MaxSiteIconBytes        = 256 << 10 // 256 KiB hard cap on decoded icon payload
	SiteIconCacheTTL        = 7 * 24 * time.Hour
	SiteIconSyncConcurrency = 6
	SiteIconRequestTimeout  = 5 * time.Second
)

var allowedSiteIconMIMEs = map[string]struct{}{
	"image/png":                {},
	"image/jpeg":               {},
	"image/webp":               {},
	"image/gif":                {},
	"image/x-icon":             {},
	"image/vnd.microsoft.icon": {},
}

func isAllowedSiteIconMIME(mime string) bool {
	_, ok := allowedSiteIconMIMEs[strings.ToLower(strings.TrimSpace(mime))]
	return ok
}

// detectSafeRasterIconMIME sniffs decoded bytes directly and allows ONLY raster image magic bytes.
// SVG, HTML, XML, JavaScript, and text payloads are strictly rejected regardless of any declared MIME.
func detectSafeRasterIconMIME(data []byte) (string, bool) {
	if len(data) == 0 || len(data) > MaxSiteIconBytes {
		return "", false
	}
	// Explicit ICO header check: 0x00 0x00 0x01 0x00 (ICONDIR reserved=0, type=1)
	if len(data) >= 6 && data[0] == 0x00 && data[1] == 0x00 && data[2] == 0x01 && data[3] == 0x00 {
		// Ensure image count (uint16 little-endian) is non-zero
		if data[4] != 0 || data[5] != 0 {
			return "image/x-icon", true
		}
		return "", false
	}
	sniffed := strings.ToLower(strings.TrimSpace(http.DetectContentType(data)))
	if semi := strings.IndexByte(sniffed, ';'); semi >= 0 {
		sniffed = strings.TrimSpace(sniffed[:semi])
	}
	if !isAllowedSiteIconMIME(sniffed) {
		return "", false
	}
	return sniffed, true
}

// parseAndValidateSiteIconPayload decodes a MoviePilot icon string (data URI or raw base64),
// enforces the 256 KiB limit, sniffs raster magic bytes, and returns raw bytes + MIME + sha256.
func parseAndValidateSiteIconPayload(rawIcon string) ([]byte, string, string, error) {
	trimmed := strings.TrimSpace(rawIcon)
	if trimmed == "" {
		return nil, "", "", fmt.Errorf("%w: 图标数据为空", ErrInvalidArgument)
	}

	b64Part := trimmed
	if strings.HasPrefix(strings.ToLower(trimmed), "data:") {
		commaIdx := strings.IndexByte(trimmed, ',')
		if commaIdx < 0 {
			return nil, "", "", fmt.Errorf("%w: 图标 data URI 格式无效", ErrInvalidArgument)
		}
		header := strings.ToLower(strings.TrimSpace(trimmed[:commaIdx]))
		if !strings.Contains(header, ";base64") {
			return nil, "", "", fmt.Errorf("%w: 仅支持 base64 编码的图标数据", ErrInvalidArgument)
		}
		// Never trust the declared MIME in the data URI header; strip it and sniff decoded bytes.
		b64Part = trimmed[commaIdx+1:]
	}

	cleaned := strings.Map(func(r rune) rune {
		switch r {
		case ' ', '\t', '\r', '\n':
			return -1
		default:
			return r
		}
	}, b64Part)
	if cleaned == "" {
		return nil, "", "", fmt.Errorf("%w: 图标 base64 内容为空", ErrInvalidArgument)
	}
	// Quick upper-bound check before allocating decode buffer.
	maxEncodedLen := base64.StdEncoding.EncodedLen(MaxSiteIconBytes) + 16
	if len(cleaned) > maxEncodedLen {
		return nil, "", "", fmt.Errorf("%w: 图标超过 256 KiB 大小上限", ErrInvalidArgument)
	}

	decoded, err := decodeFlexibleBase64(cleaned)
	if err != nil {
		return nil, "", "", fmt.Errorf("%w: 图标 base64 解码失败", ErrInvalidArgument)
	}
	if len(decoded) == 0 {
		return nil, "", "", fmt.Errorf("%w: 图标解码结果为空", ErrInvalidArgument)
	}
	if len(decoded) > MaxSiteIconBytes {
		return nil, "", "", fmt.Errorf("%w: 图标超过 256 KiB 大小上限", ErrInvalidArgument)
	}

	mime, ok := detectSafeRasterIconMIME(decoded)
	if !ok {
		return nil, "", "", fmt.Errorf("%w: 不允许的非光栅图标类型（已拦截 SVG/HTML/XML/文本载荷）", ErrInvalidArgument)
	}

	sum := sha256.Sum256(decoded)
	return decoded, mime, hex.EncodeToString(sum[:]), nil
}

func decodeFlexibleBase64(s string) ([]byte, error) {
	if b, err := base64.StdEncoding.DecodeString(s); err == nil {
		return b, nil
	}
	if b, err := base64.RawStdEncoding.DecodeString(strings.TrimRight(s, "=")); err == nil {
		return b, nil
	}
	if b, err := base64.URLEncoding.DecodeString(s); err == nil {
		return b, nil
	}
	return base64.RawURLEncoding.DecodeString(strings.TrimRight(s, "="))
}

func decodeMPIconResponse(body []byte) (string, error) {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		return "", errors.New("empty icon response")
	}
	var env struct {
		Success *bool           `json:"success"`
		Message string          `json:"message"`
		Icon    string          `json:"icon"`
		Data    json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(trimmed, &env); err != nil {
		return "", err
	}
	if env.Success != nil && !*env.Success {
		if strings.TrimSpace(env.Message) != "" {
			return "", errors.New(strings.TrimSpace(env.Message))
		}
		return "", errors.New("moviepilot icon response success=false")
	}
	if s := strings.TrimSpace(env.Icon); s != "" {
		return s, nil
	}
	rawData := bytes.TrimSpace(env.Data)
	if len(rawData) == 0 || bytes.Equal(rawData, []byte("null")) {
		return "", errors.New("empty icon data")
	}
	if rawData[0] == '"' {
		var iconStr string
		if err := json.Unmarshal(rawData, &iconStr); err != nil {
			return "", err
		}
		return strings.TrimSpace(iconStr), nil
	}
	var dataObj struct {
		Icon string `json:"icon"`
	}
	if err := json.Unmarshal(rawData, &dataObj); err != nil {
		return "", err
	}
	if strings.TrimSpace(dataObj.Icon) == "" {
		return "", errors.New("missing data.icon field")
	}
	return strings.TrimSpace(dataObj.Icon), nil
}

type iconSyncTarget struct {
	Domain   string
	MPSiteID int64
}

type iconSyncStats struct {
	Synced  int
	Skipped int
	Failed  int
}

// syncSiteIconsFromMP fetches and persists site icons from MoviePilot /api/v1/site/icon/{id}
// with bounded concurrency (<=6), 5s per-request timeout, 7-day freshness skip (unless force=true),
// strict raster validation, and non-fatal per-site error handling.
func (s *Service) syncSiteIconsFromMP(ctx context.Context, getter mpReadOnlyGetter, targets []iconSyncTarget, force bool) iconSyncStats {
	var out iconSyncStats
	if getter == nil || s == nil || s.store == nil || len(targets) == 0 {
		return out
	}

	// Deduplicate targets by normalized domain.
	seen := make(map[string]struct{}, len(targets))
	deduped := make([]iconSyncTarget, 0, len(targets))
	for _, t := range targets {
		d := NormalizeDomain(t.Domain)
		if d == "" || t.MPSiteID <= 0 {
			continue
		}
		if _, exists := seen[d]; exists {
			continue
		}
		seen[d] = struct{}{}
		deduped = append(deduped, iconSyncTarget{Domain: d, MPSiteID: t.MPSiteID})
	}
	if len(deduped) == 0 {
		return out
	}

	cachedByDomain := make(map[string]PTSiteIconMeta)
	if !force {
		if metas, err := s.store.ListSiteIconMeta(ctx); err == nil {
			for _, m := range metas {
				if d := NormalizeDomain(m.Domain); d != "" {
					cachedByDomain[d] = m
				}
			}
		}
	}

	now := s.nowFn().UTC()
	toFetch := make([]iconSyncTarget, 0, len(deduped))
	for _, t := range deduped {
		if !force {
			if meta, ok := cachedByDomain[t.Domain]; ok {
				if updatedAt, err := parseTimestamp(meta.UpdatedAt); err == nil {
					if now.Sub(updatedAt) < SiteIconCacheTTL {
						out.Skipped++
						continue
					}
				}
			}
		}
		toFetch = append(toFetch, t)
	}
	if len(toFetch) == 0 {
		return out
	}

	sem := make(chan struct{}, SiteIconSyncConcurrency)
	var wg sync.WaitGroup
	var mu sync.Mutex

	for _, target := range toFetch {
		t := target
		wg.Add(1)
		go func() {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				mu.Lock()
				out.Failed++
				mu.Unlock()
				return
			}

			reqCtx, cancel := context.WithTimeout(ctx, SiteIconRequestTimeout)
			defer cancel()

			body, err := getter.DoReadOnlyGet(reqCtx, fmt.Sprintf("/api/v1/site/icon/%d", t.MPSiteID))
			if err != nil {
				mu.Lock()
				out.Failed++
				mu.Unlock()
				return
			}
			rawIcon, err := decodeMPIconResponse(body)
			if err != nil {
				mu.Lock()
				out.Failed++
				mu.Unlock()
				return
			}
			data, mime, shaHex, err := parseAndValidateSiteIconPayload(rawIcon)
			if err != nil {
				mu.Lock()
				out.Failed++
				mu.Unlock()
				return
			}
			err = s.store.UpsertSiteIcon(ctx, PTSiteIcon{
				Domain:    t.Domain,
				MPSiteID:  t.MPSiteID,
				MIME:      mime,
				Data:      data,
				SHA256:    shaHex,
				UpdatedAt: s.nowFn().UTC().Format(time.RFC3339Nano),
			})
			mu.Lock()
			if err != nil {
				out.Failed++
			} else {
				out.Synced++
			}
			mu.Unlock()
		}()
	}

	wg.Wait()
	return out
}

func parseTimestamp(raw string) (time.Time, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}, errors.New("empty timestamp")
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t, nil
	}
	return time.Parse(time.RFC3339, s)
}

// GetSiteIcon loads the validated cached icon for a local pt_sites row by ID.
func (s *Service) GetSiteIcon(ctx context.Context, siteID int64) (*PTSiteIcon, error) {
	site, err := s.store.GetSite(ctx, siteID)
	if err != nil {
		return nil, err
	}
	if site.Domain != "" {
		icon, err := s.store.GetSiteIconByDomain(ctx, site.Domain)
		if err == nil && icon != nil {
			return icon, nil
		}
		if err != nil && !errors.Is(err, ErrNotFound) {
			return nil, err
		}
	}
	if site.MPSiteID != nil && *site.MPSiteID > 0 {
		icon, err := s.store.GetSiteIconByMPSiteID(ctx, *site.MPSiteID)
		if err == nil && icon != nil {
			return icon, nil
		}
		if err != nil && !errors.Is(err, ErrNotFound) {
			return nil, err
		}
	}
	return nil, ErrNotFound
}

func siteIconVersionSuffix(sha256Hex string) string {
	s := strings.TrimSpace(sha256Hex)
	if len(s) > 12 {
		return s[:12]
	}
	return s
}

func etagMatches(ifNoneMatch, etag string) bool {
	if strings.TrimSpace(ifNoneMatch) == "" || strings.TrimSpace(etag) == "" {
		return false
	}
	target := strings.TrimSpace(etag)
	for _, part := range strings.Split(ifNoneMatch, ",") {
		cand := strings.TrimSpace(part)
		if cand == "*" {
			return true
		}
		if cand == target {
			return true
		}
		if strings.HasPrefix(cand, "W/") && strings.TrimSpace(cand[2:]) == target {
			return true
		}
	}
	return false
}
