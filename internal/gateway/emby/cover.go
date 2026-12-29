package emby

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	// MaxLibraryCoverBytes is the hard size ceiling enforced for FBZ/Emby library cover uploads (8 MiB).
	MaxLibraryCoverBytes = 8 << 20
)

var (
	// ErrCoverTooLarge indicates a cover image exceeds the 8 MiB upload limit.
	ErrCoverTooLarge = errors.New("emby: library cover exceeds 8 MiB limit")
	// ErrUnsupportedCoverMIME indicates a cover upload MIME type is not gif/jpeg/png.
	ErrUnsupportedCoverMIME = errors.New("emby: unsupported cover mime type")
)

// NormalizeCoverMIME normalizes and validates cover upload MIME types.
func NormalizeCoverMIME(mimeType string) (string, error) {
	mt := strings.ToLower(strings.TrimSpace(mimeType))
	if idx := strings.Index(mt, ";"); idx >= 0 {
		mt = strings.TrimSpace(mt[:idx])
	}
	switch mt {
	case "image/png":
		return "image/png", nil
	case "image/jpeg", "image/jpg":
		return "image/jpeg", nil
	case "image/gif":
		return "image/gif", nil
	default:
		return "", fmt.Errorf("%w: %q", ErrUnsupportedCoverMIME, mimeType)
	}
}

// DetectImageMIME sniffs PNG, JPEG, GIF, or WebP magic headers from raw bytes.
func DetectImageMIME(data []byte) string {
	if len(data) >= 8 &&
		data[0] == 0x89 && data[1] == 0x50 && data[2] == 0x4E && data[3] == 0x47 &&
		data[4] == 0x0D && data[5] == 0x0A && data[6] == 0x1A && data[7] == 0x0A {
		return "image/png"
	}
	if len(data) >= 3 && data[0] == 0xFF && data[1] == 0xD8 && data[2] == 0xFF {
		return "image/jpeg"
	}
	if len(data) >= 6 && (string(data[:6]) == "GIF87a" || string(data[:6]) == "GIF89a") {
		return "image/gif"
	}
	if len(data) >= 12 && string(data[:4]) == "RIFF" && string(data[8:12]) == "WEBP" {
		return "image/webp"
	}
	return ""
}

// QueryVirtualFoldersCompat queries media libraries via GET /Library/VirtualFolders
// and falls back to GET /Library/VirtualFolders/Query when the server returns an
// envelope or lacks the legacy route.
func (c *HTTPClient) QueryVirtualFoldersCompat(ctx context.Context) ([]VirtualFolder, error) {
	if !c.Configured() {
		return nil, ErrNotConfigured
	}
	folders, err := c.GetOrderedVirtualFolders(ctx)
	if err == nil && len(folders) > 0 {
		return folders, nil
	}
	// Fallback to /Library/VirtualFolders/Query (Emby 4.8+ / FBZ compat envelope).
	raw, qErr := c.doRaw(ctx, http.MethodGet, "/Library/VirtualFolders/Query", nil, nil, true)
	if qErr != nil {
		if err != nil {
			return nil, err
		}
		return nil, qErr
	}
	var direct []VirtualFolder
	if uErr := json.Unmarshal(raw, &direct); uErr == nil {
		return OrderVirtualFolders(direct, c.cachedUserViewOrder(ctx)), nil
	}
	var env struct {
		Items []VirtualFolder `json:"Items"`
	}
	if uErr := json.Unmarshal(raw, &env); uErr != nil {
		return nil, fmt.Errorf("emby: decode VirtualFolders/Query: %w", uErr)
	}
	return OrderVirtualFolders(env.Items, c.cachedUserViewOrder(ctx)), nil
}

// FetchItemImageByPath downloads an item's image via GET /Items/{itemID}/Images/{imagePath}.
// imagePath may be "Primary", "Backdrop", "Backdrop/0", "Thumb", etc.
func (c *HTTPClient) FetchItemImageByPath(ctx context.Context, itemID, imagePath string, maxWidth int) ([]byte, string, error) {
	if !c.Configured() {
		return nil, "", ErrNotConfigured
	}
	id := strings.TrimSpace(itemID)
	if id == "" {
		return nil, "", fmt.Errorf("%w: itemID is required", ErrInvalidArgument)
	}
	rawPath := strings.Trim(strings.TrimSpace(imagePath), "/")
	if rawPath == "" {
		rawPath = "Primary"
	}
	segs := strings.Split(rawPath, "/")
	escapedSegs := make([]string, 0, len(segs))
	for _, seg := range segs {
		seg = strings.TrimSpace(seg)
		if seg == "" || seg == "." || seg == ".." {
			return nil, "", fmt.Errorf("%w: invalid imagePath", ErrInvalidArgument)
		}
		escapedSegs = append(escapedSegs, url.PathEscape(seg))
	}

	q := url.Values{}
	if maxWidth > 0 {
		q.Set("maxWidth", strconv.Itoa(maxWidth))
		q.Set("quality", "90")
	}
	reqPath := "/Items/" + url.PathEscape(id) + "/Images/" + strings.Join(escapedSegs, "/")
	req, err := c.newRequest(ctx, http.MethodGet, reqPath, q, nil, true)
	if err != nil {
		return nil, "", err
	}
	// Request image media types explicitly rather than application/json so FBZ/Emby
	// and upstream CDNs negotiate raster formats cleanly.
	req.Header.Set("Accept", "image/webp,image/png,image/jpeg,image/gif,image/*;q=0.8,*/*;q=0.5")
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, defaultMaxErrorBodyBytes))
		return nil, "", &APIError{
			StatusCode: resp.StatusCode,
			Method:     http.MethodGet,
			Path:       reqPath,
			Message:    string(errBody),
		}
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, int64(MaxLibraryCoverBytes)+1))
	if err != nil {
		return nil, "", fmt.Errorf("emby: read image body: %w", err)
	}
	if len(raw) > MaxLibraryCoverBytes {
		return nil, "", ErrResponseBodyTooLarge
	}
	if len(raw) == 0 {
		return nil, "", fmt.Errorf("emby: empty image body for item %s", id)
	}
	mimeType := DetectImageMIME(raw)
	if mimeType == "" {
		mimeType = "image/jpeg"
	}
	return raw, mimeType, nil
}

// FetchLibraryCover retrieves the existing Primary cover image for a library so it
// can be backed up before overwriting. Returns (nil, "", nil) if the library currently
// has no cover (HTTP 404).
func (c *HTTPClient) FetchLibraryCover(ctx context.Context, libraryID string) ([]byte, string, error) {
	if !c.Configured() {
		return nil, "", ErrNotConfigured
	}
	id := strings.TrimSpace(libraryID)
	if id == "" {
		return nil, "", fmt.Errorf("%w: libraryID is required", ErrInvalidArgument)
	}
	raw, mimeType, err := c.FetchItemImageByPath(ctx, id, "Primary", 0)
	if err != nil {
		var apiErr *APIError
		if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusNotFound {
			return nil, "", nil
		}
		return nil, "", err
	}
	return raw, mimeType, nil
}

// UploadLibraryCover uploads a cover image (PNG/JPEG/GIF, <= 8 MiB) to a media library.
// When isFBZ is true, it first targets FBZ's admin API:
//
//	POST /api/admin/libraries/{library_id}/cover
//	{"imageDataUrl": "data:<mime>;base64,<b64>"}
//
// On standard Emby/Jellyfin (or if FBZ's admin route returns 404/405), it falls back to:
//
//	POST /Items/{library_id}/Images/Primary (base64 body + Content-Type: <mime>)
func (c *HTTPClient) UploadLibraryCover(ctx context.Context, libraryID string, data []byte, mimeType string, isFBZ bool) (string, error) {
	if !c.Configured() {
		return "", ErrNotConfigured
	}
	id := strings.TrimSpace(libraryID)
	if id == "" {
		return "", fmt.Errorf("%w: libraryID is required", ErrInvalidArgument)
	}
	if len(data) == 0 {
		return "", fmt.Errorf("%w: empty cover image", ErrInvalidArgument)
	}
	if len(data) > MaxLibraryCoverBytes {
		return "", ErrCoverTooLarge
	}
	mt, err := NormalizeCoverMIME(mimeType)
	if err != nil {
		return "", err
	}
	b64 := base64.StdEncoding.EncodeToString(data)

	uploadTimeout := c.httpClient.Timeout
	if uploadTimeout < 30*time.Second {
		uploadTimeout = 30 * time.Second
	}

	if isFBZ {
		root := c.fbzNoRedirect(strings.TrimSuffix(c.baseURL, "/emby"))
		if root.httpClient.Timeout < uploadTimeout {
			hc := *root.httpClient
			hc.Timeout = uploadTimeout
			root.httpClient = &hc
		}
		payload := map[string]string{
			"imageDataUrl": "data:" + mt + ";base64," + b64,
		}
		fbzPath := "/api/admin/libraries/" + url.PathEscape(normalizeFBZUUID(id)) + "/cover"
		if _, err := root.doRaw(ctx, http.MethodPost, fbzPath, nil, payload, true); err == nil {
			return "fbz", nil
		} else {
			var apiErr *APIError
			if !errors.As(err, &apiErr) || (apiErr.StatusCode != http.StatusNotFound && apiErr.StatusCode != http.StatusMethodNotAllowed) {
				return "", err
			}
		}
	}

	// Standard Emby / Jellyfin fallback: POST /Items/{library_id}/Images/Primary
	// with base64-encoded image bytes and Content-Type: <mime>.
	reqPath := "/Items/" + url.PathEscape(id) + "/Images/Primary"
	fullURL := c.baseURL + reqPath
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, fullURL, bytes.NewBufferString(b64))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", mt)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", c.userAgentValue())
	req.Header.Set("X-Emby-Authorization", c.authHeaderValue())
	if c.apiKey != "" {
		req.Header.Set("X-Emby-Token", c.apiKey)
	}
	uploadClient := *c.httpClient
	uploadClient.Timeout = uploadTimeout
	resp, err := uploadClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, defaultMaxErrorBodyBytes))
		return "", &APIError{
			StatusCode: resp.StatusCode,
			Method:     http.MethodPost,
			Path:       reqPath,
			Message:    string(errBody),
		}
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, defaultMaxErrorBodyBytes))
	return "emby", nil
}
