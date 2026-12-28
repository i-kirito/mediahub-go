package ptsub

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strings"
	"time"
)

// DownloadClientProvider exposes existing download_clients with decrypted passwords.
type DownloadClientProvider interface {
	ListDownloadClients(ctx context.Context, enabledOnly bool) ([]DownloadClientInfo, error)
}

// QBPusher uploads magnets or .torrent files to a qBittorrent WebUI v2 client.
type QBPusher struct {
	httpClient *http.Client // optional override for tests
	timeout    time.Duration
}

func NewQBPusher(httpClient *http.Client) *QBPusher {
	return &QBPusher{
		httpClient: httpClient,
		timeout:    20 * time.Second,
	}
}

func (p *QBPusher) clientFor(cfg DownloadClientInfo) *http.Client {
	jar, _ := cookiejar.New(nil)
	if p != nil && p.httpClient != nil {
		// Reuse injected transport while providing a fresh cookie jar per push.
		cloned := *p.httpClient
		cloned.Jar = jar
		return &cloned
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	if !cfg.VerifyTLS {
		tr.TLSClientConfig = &tls.Config{InsecureSkipVerify: true}
	}
	timeout := p.timeout
	if timeout <= 0 {
		timeout = 20 * time.Second
	}
	return &http.Client{
		Timeout:   timeout,
		Transport: tr,
		Jar:       jar,
	}
}

func (p *QBPusher) login(ctx context.Context, hc *http.Client, baseURL, username, password string) error {
	if strings.TrimSpace(username) == "" && password == "" {
		return nil
	}
	if trimmed := strings.TrimSpace(password); strings.HasPrefix(trimmed, "ENC2:") || strings.HasPrefix(trimmed, "enc:v1:") {
		return errors.New("qBittorrent 密码解密失败，拒绝发送密文")
	}
	form := url.Values{}
	form.Set("username", username)
	form.Set("password", password)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+"/api/v2/auth/login", strings.NewReader(form.Encode()))
	if err != nil {
		return redactError(err, password)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Referer", baseURL)

	resp, err := hc.Do(req)
	if err != nil {
		return redactError(fmt.Errorf("qBittorrent 登录请求失败: %w", err), password)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
	if err := validateQBResponse("登录认证", resp, body, false); err != nil {
		return err
	}
	return nil
}

// AddMagnet pushes a magnet: URI to qBittorrent via POST /api/v2/torrents/add.
func (p *QBPusher) AddMagnet(ctx context.Context, client DownloadClientInfo, magnetURL, savePath, category string) error {
	baseURL := strings.TrimRight(strings.TrimSpace(client.BaseURL), "/")
	if baseURL == "" {
		return errors.New("qBittorrent base_url 为空")
	}
	hc := p.clientFor(client)
	if err := p.login(ctx, hc, baseURL, client.Username, client.Password); err != nil {
		return err
	}

	form := url.Values{}
	form.Set("urls", strings.TrimSpace(magnetURL))
	if sp := strings.TrimSpace(savePath); sp != "" {
		form.Set("savepath", sp)
	}
	if cat := strings.TrimSpace(category); cat != "" {
		form.Set("category", cat)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+"/api/v2/torrents/add", strings.NewReader(form.Encode()))
	if err != nil {
		return redactError(err, client.Password)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Referer", baseURL)

	resp, err := hc.Do(req)
	if err != nil {
		return redactError(fmt.Errorf("qBittorrent 推送磁链失败: %w", err), client.Password)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
	if err := validateQBResponse("推送磁链任务", resp, body, true); err != nil {
		return err
	}
	return nil
}

// AddTorrentFile uploads raw .torrent bytes to qBittorrent via multipart POST /api/v2/torrents/add.
func (p *QBPusher) AddTorrentFile(ctx context.Context, client DownloadClientInfo, filename string, torrentBytes []byte, savePath, category string) error {
	baseURL := strings.TrimRight(strings.TrimSpace(client.BaseURL), "/")
	if baseURL == "" {
		return errors.New("qBittorrent base_url 为空")
	}
	if len(torrentBytes) == 0 {
		return errors.New("种子文件内容为空")
	}
	hc := p.clientFor(client)
	if err := p.login(ctx, hc, baseURL, client.Username, client.Password); err != nil {
		return err
	}

	safeName := sanitizeTorrentFilename(filename)
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, err := mw.CreateFormFile("torrents", safeName)
	if err != nil {
		return fmt.Errorf("构造 multipart 种子表单失败: %w", err)
	}
	if _, err := fw.Write(torrentBytes); err != nil {
		return fmt.Errorf("写入 multipart 种子数据失败: %w", err)
	}
	if sp := strings.TrimSpace(savePath); sp != "" {
		_ = mw.WriteField("savepath", sp)
	}
	if cat := strings.TrimSpace(category); cat != "" {
		_ = mw.WriteField("category", cat)
	}
	if err := mw.Close(); err != nil {
		return fmt.Errorf("关闭 multipart writer 失败: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+"/api/v2/torrents/add", &buf)
	if err != nil {
		return redactError(err, client.Password)
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("Referer", baseURL)

	resp, err := hc.Do(req)
	if err != nil {
		return redactError(fmt.Errorf("qBittorrent 上传种子失败: %w", err), client.Password)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
	if err := validateQBResponse("上传种子文件", resp, body, true); err != nil {
		return err
	}
	return nil
}

func validateQBResponse(action string, resp *http.Response, body []byte, allowEmpty bool) error {
	ct := strings.ToLower(strings.TrimSpace(resp.Header.Get("Content-Type")))
	trimmed := strings.TrimSpace(string(body))
	lowerBody := strings.ToLower(trimmed)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("qBittorrent %s失败 (HTTP %d: %s)", action, resp.StatusCode, trimmed)
	}
	if strings.Contains(ct, "text/html") || strings.HasPrefix(lowerBody, "<!doctype") || strings.HasPrefix(lowerBody, "<html") {
		return fmt.Errorf("qBittorrent %s返回了 HTML 页面（可能被反向代理或认证页拦截，HTTP %d）", action, resp.StatusCode)
	}
	if strings.EqualFold(trimmed, "Ok.") {
		return nil
	}
	if resp.StatusCode == http.StatusNoContent && trimmed == "" {
		return nil
	}
	if allowEmpty && trimmed == "" {
		return nil
	}
	return fmt.Errorf("qBittorrent %s返回异常响应 (HTTP %d: %s)", action, resp.StatusCode, trimmed)
}

func sanitizeTorrentFilename(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "mediahub.torrent"
	}
	replacer := strings.NewReplacer("/", "_", "\\", "_", ":", "_", "*", "_", "?", "_", "\"", "_", "<", "_", ">", "_", "|", "_")
	s = replacer.Replace(s)
	lower := strings.ToLower(s)
	if strings.HasSuffix(lower, ".torrent") {
		s = s[:len(s)-len(".torrent")]
	}
	runes := []rune(s)
	const maxBaseRunes = 112
	if len(runes) > maxBaseRunes {
		s = string(runes[:maxBaseRunes])
	}
	if strings.TrimSpace(s) == "" {
		return "mediahub.torrent"
	}
	return s + ".torrent"
}

func selectQBClient(clients []DownloadClientInfo, requestedID *int64, defaultID *int64) (*DownloadClientInfo, error) {
	qbClients := make([]DownloadClientInfo, 0, len(clients))
	for _, c := range clients {
		ct := strings.ToLower(strings.TrimSpace(c.ClientType))
		if ct == "qbittorrent" || ct == "qb" {
			qbClients = append(qbClients, c)
		}
	}
	if len(qbClients) == 0 {
		return nil, fmt.Errorf("未找到可用的 qBittorrent 下载器，请先在 download_clients 中配置")
	}
	if requestedID != nil && *requestedID > 0 {
		for i := range qbClients {
			if qbClients[i].ID == *requestedID {
				if !qbClients[i].Enabled {
					return nil, fmt.Errorf("指定的 qBittorrent 下载器 %q (#%d) 已禁用，请先启用后再推送", qbClients[i].Name, qbClients[i].ID)
				}
				return &qbClients[i], nil
			}
		}
		return nil, fmt.Errorf("指定的 qBittorrent 下载器 #%d 不存在", *requestedID)
	}
	if defaultID != nil && *defaultID > 0 {
		for i := range qbClients {
			if qbClients[i].ID == *defaultID && qbClients[i].Enabled {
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
	return nil, fmt.Errorf("所有已配置的 qBittorrent 下载器均已禁用，请先启用至少一个 qBittorrent 客户端")
}
