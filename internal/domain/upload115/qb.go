package upload115

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// QBClientConfig holds credentials for a qBittorrent instance loaded from download_clients.
type QBClientConfig struct {
	ID         int64
	Name       string
	ClientType string
	BaseURL    string
	Username   string
	Password   string
	Enabled    bool
	IsDefault  bool
	VerifyTLS  bool
}

// QBTorrent represents a torrent returned by qBittorrent /api/v2/torrents/info.
type QBTorrent struct {
	Hash        string  `json:"hash"`
	Name        string  `json:"name"`
	State       string  `json:"state"`
	Progress    float64 `json:"progress"` // 0.0 to 1.0
	Size        int64   `json:"size"`
	SavePath    string  `json:"save_path"`
	ContentPath string  `json:"content_path"`
	Category    string  `json:"category"`
	ClientID    int64   `json:"-"`
}

// QBClientProvider lists configured download clients (with decrypted passwords).
type QBClientProvider func(ctx context.Context) ([]QBClientConfig, error)

// QBClient abstracts qBittorrent monitoring and torrent deletion.
type QBClient interface {
	ListTorrents(ctx context.Context) ([]QBTorrent, error)
	DeleteTorrent(ctx context.Context, clientID *int64, hash string, deleteFiles bool) error
}

// IsQBTorrentCompleted returns true ONLY when progress >= 1.0 and state is a completed/seeding state.
// Downloading, checkingDL, stalledDL, metaDL, pausedDL, queuedDL, error, etc. always return false.
func IsQBTorrentCompleted(t QBTorrent) bool {
	if t.Progress < 1.0 {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(t.State)) {
	case "uploading", "stalledup", "pausedup", "stoppedup", "queuedup", "forcedup":
		return true
	default:
		return false
	}
}

// ResolveQBTorrentLocalPath determines the actual local path (file or folder) of a qBittorrent task.
func ResolveQBTorrentLocalPath(t QBTorrent) string {
	if cp := strings.TrimSpace(t.ContentPath); cp != "" {
		return filepath.Clean(cp)
	}
	sp := strings.TrimSpace(t.SavePath)
	name := strings.TrimSpace(t.Name)
	if sp == "" {
		return ""
	}
	if name == "" {
		return filepath.Clean(sp)
	}
	// If save_path already ends with torrent name, use save_path; otherwise join save_path + name.
	cleanSP := filepath.Clean(sp)
	if filepath.Base(cleanSP) == name {
		return cleanSP
	}
	return filepath.Join(cleanSP, name)
}

// HTTPQBClient implements QBClient against the default enabled qBittorrent in download_clients.
type HTTPQBClient struct {
	provider   QBClientProvider
	httpClient *http.Client
	timeout    time.Duration
}

var _ QBClient = (*HTTPQBClient)(nil)

func NewHTTPQBClient(provider QBClientProvider, httpClient *http.Client) *HTTPQBClient {
	return &HTTPQBClient{
		provider:   provider,
		httpClient: httpClient,
		timeout:    15 * time.Second,
	}
}

func (c *HTTPQBClient) selectClient(ctx context.Context, clientID *int64) (*QBClientConfig, error) {
	if c == nil || c.provider == nil {
		return nil, nil
	}
	clients, err := c.provider(ctx)
	if err != nil {
		return nil, err
	}
	var qbClients []QBClientConfig
	for _, cl := range clients {
		ct := strings.ToLower(strings.TrimSpace(cl.ClientType))
		if ct == "qbittorrent" || ct == "qb" {
			qbClients = append(qbClients, cl)
		}
	}
	if len(qbClients) == 0 {
		return nil, nil
	}
	if clientID != nil && *clientID > 0 {
		for i := range qbClients {
			if qbClients[i].ID == *clientID && qbClients[i].Enabled {
				return &qbClients[i], nil
			}
		}
	}
	for i := range qbClients {
		if qbClients[i].Enabled && qbClients[i].IsDefault {
			return &qbClients[i], nil
		}
	}
	for i := range qbClients {
		if qbClients[i].Enabled {
			return &qbClients[i], nil
		}
	}
	return nil, nil
}

func (c *HTTPQBClient) httpClientFor(cfg QBClientConfig) *http.Client {
	jar, _ := cookiejar.New(nil)
	if c.httpClient != nil {
		cloned := *c.httpClient
		cloned.Jar = jar
		return &cloned
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	if !cfg.VerifyTLS {
		tr.TLSClientConfig = &tls.Config{InsecureSkipVerify: true}
	}
	timeout := c.timeout
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	return &http.Client{
		Timeout:   timeout,
		Transport: tr,
		Jar:       jar,
	}
}

func (c *HTTPQBClient) login(ctx context.Context, hc *http.Client, cfg QBClientConfig) error {
	if strings.TrimSpace(cfg.Username) == "" && cfg.Password == "" {
		return nil
	}
	trimmed := strings.TrimSpace(cfg.Password)
	if strings.HasPrefix(trimmed, "ENC2:") || strings.HasPrefix(trimmed, "enc:v1:") {
		return errors.New("qbittorrent password decryption failed")
	}
	baseURL := strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	form := url.Values{}
	form.Set("username", cfg.Username)
	form.Set("password", cfg.Password)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+"/api/v2/auth/login", strings.NewReader(form.Encode()))
	if err != nil {
		return redactUploadErr(err, cfg.Password)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Referer", baseURL)

	resp, err := hc.Do(req)
	if err != nil {
		return redactUploadErr(fmt.Errorf("qbittorrent login failed: %w", err), cfg.Password)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
	trimmedBody := strings.TrimSpace(string(body))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return redactUploadErr(fmt.Errorf("qbittorrent login rejected (HTTP %d: %s)", resp.StatusCode, trimmedBody), cfg.Password)
	}
	contentType := strings.ToLower(strings.TrimSpace(resp.Header.Get("Content-Type")))
	lowerBody := strings.ToLower(trimmedBody)
	if strings.Contains(contentType, "text/html") || strings.HasPrefix(lowerBody, "<!doctype") || strings.HasPrefix(lowerBody, "<html") {
		return redactUploadErr(fmt.Errorf("qbittorrent login returned unexpected HTML response (HTTP %d)", resp.StatusCode), cfg.Password)
	}
	if !strings.EqualFold(trimmedBody, "Ok.") && !(resp.StatusCode == http.StatusNoContent && trimmedBody == "") {
		return redactUploadErr(fmt.Errorf("qbittorrent login rejected (HTTP %d: %s)", resp.StatusCode, trimmedBody), cfg.Password)
	}
	return nil
}

// ListTorrents queries /api/v2/torrents/info on the default enabled qBittorrent client.
func (c *HTTPQBClient) ListTorrents(ctx context.Context) ([]QBTorrent, error) {
	cfg, err := c.selectClient(ctx, nil)
	if err != nil || cfg == nil {
		return nil, err
	}
	baseURL := strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	if baseURL == "" {
		return nil, nil
	}
	hc := c.httpClientFor(*cfg)
	if err := c.login(ctx, hc, *cfg); err != nil {
		return nil, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/api/v2/torrents/info", nil)
	if err != nil {
		return nil, redactUploadErr(err, cfg.Password)
	}
	req.Header.Set("Referer", baseURL)
	resp, err := hc.Do(req)
	if err != nil {
		return nil, redactUploadErr(fmt.Errorf("qbittorrent list torrents failed: %w", err), cfg.Password)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, redactUploadErr(err, cfg.Password)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, redactUploadErr(fmt.Errorf("qbittorrent list torrents HTTP %d", resp.StatusCode), cfg.Password)
	}

	var torrents []QBTorrent
	if err := json.Unmarshal(body, &torrents); err != nil {
		return nil, fmt.Errorf("decode qbittorrent torrents/info: %w", err)
	}
	for i := range torrents {
		torrents[i].Hash = strings.ToLower(strings.TrimSpace(torrents[i].Hash))
		torrents[i].ClientID = cfg.ID
	}
	return torrents, nil
}

// DeleteTorrent calls POST /api/v2/torrents/delete for a single torrent hash.
func (c *HTTPQBClient) DeleteTorrent(ctx context.Context, clientID *int64, hash string, deleteFiles bool) error {
	h := strings.ToLower(strings.TrimSpace(hash))
	if h == "" {
		return nil
	}
	cfg, err := c.selectClient(ctx, clientID)
	if err != nil {
		return err
	}
	if cfg == nil {
		return errors.New("no enabled qbittorrent client found for torrent deletion")
	}
	baseURL := strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	if baseURL == "" {
		return errors.New("qbittorrent base_url is empty")
	}
	hc := c.httpClientFor(*cfg)
	if err := c.login(ctx, hc, *cfg); err != nil {
		return err
	}

	form := url.Values{}
	form.Set("hashes", h)
	form.Set("deleteFiles", strconv.FormatBool(deleteFiles))
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+"/api/v2/torrents/delete", strings.NewReader(form.Encode()))
	if err != nil {
		return redactUploadErr(err, cfg.Password)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Referer", baseURL)

	resp, err := hc.Do(req)
	if err != nil {
		return redactUploadErr(fmt.Errorf("qbittorrent delete torrent failed: %w", err), cfg.Password)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return redactUploadErr(fmt.Errorf("qbittorrent delete torrent HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body))), cfg.Password)
	}
	return nil
}
