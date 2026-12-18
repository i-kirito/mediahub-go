package telegram

import (
	"context"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// ErrChannelNotFound indicates the public channel preview is unavailable
// (private channel, wrong username, or Telegram returned no widget markup).
var ErrChannelNotFound = errors.New("telegram: public channel preview not available")

const (
	// DefaultPreviewBase is the public web preview host used for public channels.
	DefaultPreviewBase = "https://t.me"
	maxPreviewBytes    = 4 << 20
)

var (
	rePostAttr    = regexp.MustCompile(`data-post="([^"/]+)/([0-9]+)"`)
	reTimeAttr    = regexp.MustCompile(`<time[^>]*datetime="([^"]+)"`)
	reMessageText = regexp.MustCompile(`(?s)<div class="tgme_widget_message_text[^"]*"[^>]*>(.*?)</div>`)
	reHref        = regexp.MustCompile(`(?i)href="([^"]+)"`)
	reTag         = regexp.MustCompile(`(?s)<[^>]*>`)
	reShareLink   = regexp.MustCompile(`(?i)(?:https?://(?:115\.com|115cdn\.com|anxia\.com|pan\.quark\.cn)/s/[A-Za-z0-9_\-]+|ed2k://[^\s"'<>]+|magnet:\?[^\s"'<>]+)`)
	rePreviewHost = regexp.MustCompile(`(?i)^https?://(?:www\.)?(?:t|telegram)\.me/(?:s/)?`)
)

// ChannelMessage is one post scraped from a public Telegram channel preview.
type ChannelMessage struct {
	Channel   string
	MessageID int64
	Text      string
	URLs      []string
	PostedAt  string
}

// ChannelFetcher reads public Telegram channels through the t.me web preview.
// It needs no bot token or MTProto session, which keeps the monitor usable on a
// plain deployment; private channels are rejected by Telegram with no markup.
type ChannelFetcher struct {
	client  *http.Client
	baseURL string
	proxy   string
}

// NewChannelFetcher builds a fetcher. proxyURL may be empty, an http(s) proxy or
// a socks5 proxy URL and is reused from the global Telegram proxy setting.
func NewChannelFetcher(proxyURL string) (*ChannelFetcher, error) {
	proxyURL = strings.TrimSpace(proxyURL)
	transport := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		MaxIdleConns:          8,
		IdleConnTimeout:       60 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 20 * time.Second,
	}
	if proxyURL != "" {
		parsed, err := url.Parse(proxyURL)
		if err != nil || parsed.Host == "" {
			return nil, fmt.Errorf("%w: %s", ErrInvalidProxyURL, proxyURL)
		}
		switch strings.ToLower(parsed.Scheme) {
		case "http", "https", "socks5", "socks5h":
		default:
			return nil, fmt.Errorf("%w: unsupported scheme %q", ErrInvalidProxyURL, parsed.Scheme)
		}
		transport.Proxy = http.ProxyURL(parsed)
	}
	return &ChannelFetcher{
		client:  &http.Client{Transport: transport, Timeout: 30 * time.Second},
		baseURL: DefaultPreviewBase,
		proxy:   proxyURL,
	}, nil
}

// Configured reports whether the fetcher is ready to scrape previews.
func (f *ChannelFetcher) Configured() bool {
	return f != nil && f.client != nil
}

// ProxyURL exposes the configured proxy (used for diagnostics only).
func (f *ChannelFetcher) ProxyURL() string {
	if f == nil {
		return ""
	}
	return f.proxy
}

// Fetch returns the newest messages of a public channel, oldest first, that are
// newer than sinceMessageID (0 means "everything the preview shows").
func (f *ChannelFetcher) Fetch(ctx context.Context, channel string, sinceMessageID int64, limit int) ([]ChannelMessage, error) {
	if !f.Configured() {
		return nil, ErrNotConfigured
	}
	name := NormalizeChannelName(channel)
	if name == "" {
		return nil, fmt.Errorf("%w: empty channel name", ErrChannelNotFound)
	}
	endpoint := fmt.Sprintf("%s/s/%s", strings.TrimRight(f.baseURL, "/"), url.PathEscape(name))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0 Safari/537.36")
	req.Header.Set("Accept-Language", "zh-CN,zh;q=0.9,en;q=0.8")

	resp, err := f.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%w: http %d", ErrChannelNotFound, resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxPreviewBytes))
	if err != nil {
		return nil, err
	}
	messages := ParseChannelPreview(string(body), name)
	if sinceMessageID > 0 {
		kept := make([]ChannelMessage, 0, len(messages))
		for _, m := range messages {
			if m.MessageID > sinceMessageID {
				kept = append(kept, m)
			}
		}
		messages = kept
	}
	if limit > 0 && len(messages) > limit {
		messages = messages[len(messages)-limit:]
	}
	return messages, nil
}

// ResolveArticleShareLinks fetches an intermediate resource page (telegra.ph and
// friends) referenced by a channel post and returns the cloud-drive links inside
// it. Some channels only publish a summary plus a link to such a page.
func (f *ChannelFetcher) ResolveArticleShareLinks(ctx context.Context, pageURL string) ([]string, error) {
	if !f.Configured() {
		return nil, ErrNotConfigured
	}
	pageURL = strings.TrimSpace(pageURL)
	if !strings.HasPrefix(pageURL, "http://") && !strings.HasPrefix(pageURL, "https://") {
		return nil, ErrChannelNotFound
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, pageURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0 Safari/537.36")
	resp, err := f.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%w: http %d", ErrChannelNotFound, resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxPreviewBytes))
	if err != nil {
		return nil, err
	}
	htmlDoc := html.UnescapeString(string(body))
	found := make([]string, 0, 4)
	for _, u := range reShareLink.FindAllString(htmlDoc, -1) {
		found = append(found, strings.TrimRight(u, ".,);"))
	}
	return dedupeStrings(found), nil
}

// NormalizeChannelName accepts t.me URLs, @handles, or bare names.
func NormalizeChannelName(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	s = rePreviewHost.ReplaceAllString(s, "")
	s = strings.TrimPrefix(s, "@")
	s = strings.ToLower(s)
	if i := strings.IndexAny(s, "/?#"); i >= 0 {
		s = s[:i]
	}
	return strings.TrimSpace(s)
}

// ParseChannelPreview extracts messages from a t.me/s/<channel> HTML page.
func ParseChannelPreview(page, channel string) []ChannelMessage {
	idx := rePostAttr.FindAllStringSubmatchIndex(page, -1)
	if len(idx) == 0 {
		return nil
	}
	out := make([]ChannelMessage, 0, len(idx))
	seen := make(map[int64]struct{}, len(idx))
	for i, m := range idx {
		start := m[0]
		end := len(page)
		if i+1 < len(idx) {
			end = idx[i+1][0]
		}
		block := page[start:end]
		postChannel := page[m[2]:m[3]]
		idText := page[m[4]:m[5]]
		id, err := strconv.ParseInt(idText, 10, 64)
		if err != nil || id <= 0 {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		name := strings.ToLower(strings.TrimSpace(postChannel))
		if name == "" {
			name = channel
		}
		msg := ChannelMessage{Channel: name, MessageID: id}
		if tm := reTimeAttr.FindStringSubmatch(block); len(tm) == 2 {
			msg.PostedAt = strings.TrimSpace(tm[1])
		}
		if tm := reMessageText.FindStringSubmatch(block); len(tm) == 2 {
			inner := tm[1]
			urls := make([]string, 0, 4)
			for _, hm := range reHref.FindAllStringSubmatch(inner, -1) {
				if u := strings.TrimSpace(html.UnescapeString(hm[1])); strings.HasPrefix(u, "http") {
					urls = append(urls, u)
				}
			}
			text := html.UnescapeString(reTag.ReplaceAllString(inner, " "))
			text = strings.Join(strings.Fields(text), " ")
			msg.Text = text
			for _, u := range reShareLink.FindAllString(text+" "+strings.Join(urls, " "), -1) {
				urls = append(urls, strings.TrimRight(u, ".,);"))
			}
			msg.URLs = dedupeStrings(urls)
		}
		out = append(out, msg)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].MessageID < out[j].MessageID })
	return out
}

func dedupeStrings(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	// Links scraped from plain text lose their query string (the password), so
	// collapse entries that share the same base URL and keep the richest form.
	byBase := make(map[string]int, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		base := s
		if i := strings.Index(base, "?"); i > 0 {
			base = base[:i]
		}
		if idx, ok := byBase[base]; ok {
			if len(s) > len(out[idx]) {
				out[idx] = s
			}
			continue
		}
		byBase[base] = len(out)
		out = append(out, s)
	}
	return out
}
