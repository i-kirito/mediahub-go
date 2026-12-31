package hhkan

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Client talks to the hhkan backend: by default it runs the built-in native
// HTTP/TLS protocol directly in-process (no sidecar required). If a custom
// non-local base_url is explicitly configured, it falls back to talking to
// that HTTP sidecar over /search, /open, /bt, /magnet.
type Client struct {
	baseURL string
	token   string
	timeout time.Duration
	http    *http.Client
	native  *NativeClient
}

// isBuiltinBaseURL reports whether baseURL selects the built-in native client.
// Empty values, explicit "builtin"/"native" markers, and the retired legacy
// local sidecar default ("http://127.0.0.1:8899" / "http://localhost:8899")
// all resolve to the built-in implementation so existing configs work out of
// the box without needing a separate container.
func isBuiltinBaseURL(baseURL string) bool {
	u := strings.ToLower(strings.TrimRight(strings.TrimSpace(baseURL), "/"))
	switch u {
	case "", "builtin", "native", "http://127.0.0.1:8899", "http://localhost:8899":
		return true
	default:
		return false
	}
}

func New(baseURL, token string, timeout time.Duration) *Client {
	return NewWithNative(baseURL, token, timeout, nil)
}

// NewWithHTTPClient creates a Client using the provided http.Client for external
// sidecar requests (falling back to the built-in native client when baseURL selects
// builtin mode). When hc is nil in sidecar mode, a default http.Client with timeout is used.
func NewWithHTTPClient(baseURL, token string, timeout time.Duration, hc *http.Client) *Client {
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	trimmed := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if isBuiltinBaseURL(trimmed) {
		return NewWithNative(baseURL, token, timeout, nil)
	}
	if hc == nil {
		hc = &http.Client{Timeout: timeout}
	}
	return &Client{
		baseURL: trimmed,
		token:   strings.TrimSpace(token),
		timeout: timeout,
		http:    hc,
	}
}

// NewWithNative creates a Client sharing an optional NativeClient instance so
// stateful index-based calls (/search -> /bt?i= -> /magnet?j=) keep state
// across requests while stateless vodId/magnetId calls remain fully concurrent.
func NewWithNative(baseURL, token string, timeout time.Duration, native *NativeClient) *Client {
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	trimmed := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if isBuiltinBaseURL(trimmed) {
		if native == nil {
			native = NewNative(timeout)
		}
		return &Client{
			timeout: timeout,
			native:  native,
		}
	}
	return &Client{
		baseURL: trimmed,
		token:   strings.TrimSpace(token),
		timeout: timeout,
		http:    &http.Client{Timeout: timeout},
	}
}

func (c *Client) Configured() bool {
	return c != nil && (c.native != nil || c.baseURL != "")
}

// Mode returns "builtin" when using the in-process protocol or "sidecar" when
// using an external HTTP sidecar URL.
func (c *Client) Mode() string {
	if c == nil {
		return "unconfigured"
	}
	if c.native != nil {
		return "builtin"
	}
	if c.baseURL != "" {
		return "sidecar"
	}
	return "unconfigured"
}

type sidecarBusinessError struct {
	msg string
}

func (e *sidecarBusinessError) Error() string {
	if e == nil {
		return ""
	}
	return e.msg
}

func (c *Client) get(ctx context.Context, path string, q url.Values, out any) error {
	if !c.Configured() {
		return errors.New("hhkan sidecar base_url is not configured")
	}
	u := c.baseURL + path
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	req.Header.Set("Accept", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("hhkan sidecar unreachable: %w", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("hhkan sidecar %s: HTTP %d: %s", path, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	if out == nil {
		return nil
	}
	var env struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(body, &env); err == nil && env.Error != "" {
		return &sidecarBusinessError{msg: env.Error}
	}
	return json.Unmarshal(body, out)
}

func (c *Client) post(ctx context.Context, path string, payload any, out any) error {
	if !c.Configured() {
		return errors.New("hhkan sidecar base_url is not configured")
	}
	var rdr io.Reader
	if payload != nil {
		b, _ := json.Marshal(payload)
		rdr = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+path, rdr)
	if err != nil {
		return err
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("hhkan sidecar unreachable: %w", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("hhkan sidecar %s: HTTP %d: %s", path, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(body, out)
}

// Health probes the built-in upstream or configured sidecar.
func (c *Client) Health(ctx context.Context) (bool, string) {
	if c != nil && c.native != nil {
		return c.native.Health(ctx)
	}
	var out struct {
		OK  bool   `json:"ok"`
		PID string `json:"pid"`
	}
	if err := c.get(ctx, "/healthz", nil, &out); err != nil {
		return false, err.Error()
	}
	return out.OK, out.PID
}

// SearchItem is one result card from the app's search page.
type SearchItem struct {
	I          int      `json:"i"`
	VodID      string   `json:"vodId"`
	Title      string   `json:"title"`
	Texts      []string `json:"texts"`
	Tap        []int    `json:"tap"`
	Year       string   `json:"year,omitempty"`
	Type       string   `json:"type,omitempty"`
	SourceType string   `json:"-"` // Type supplied before labels are applied.
	Rating     string   `json:"rating,omitempty"`
	Episodes   string   `json:"episodes,omitempty"`
	Cast       string   `json:"cast,omitempty"`
	Regions    string   `json:"regions,omitempty"`
}

type searchResp struct {
	Query string       `json:"query"`
	Count int          `json:"count"`
	Items []SearchItem `json:"items"`
	Note  string       `json:"note,omitempty"`
	Error string       `json:"error,omitempty"`
}

func (c *Client) Search(ctx context.Context, query string, limit int) ([]SearchItem, string, error) {
	if c != nil && c.native != nil {
		return c.native.Search(ctx, query, limit, c.timeout)
	}
	q := url.Values{"q": {query}}
	if limit > 0 {
		q.Set("limit", fmt.Sprint(limit))
	}
	var out searchResp
	if err := c.get(ctx, "/search", q, &out); err != nil {
		return nil, "", err
	}
	for k := range out.Items {
		decorate(&out.Items[k])
	}
	return out.Items, out.Note, nil
}

// decorate extracts year/type/rating from the card's text list produced by the app.
func decorate(it *SearchItem) {
	it.SourceType = it.Type
	for _, t := range it.Texts {
		switch {
		case strings.HasSuffix(t, "分"):
			it.Rating = strings.TrimSuffix(t, "分")
		case t == "电影" || t == "剧集" || t == "动漫" || t == "短剧" || t == "综艺纪录" || t == "综艺" || t == "纪录片":
			it.Type = t
		case strings.HasPrefix(t, "第") || strings.HasPrefix(t, "更新") || strings.HasPrefix(t, "全"):
			it.Episodes = t
		case strings.HasPrefix(t, "演员"):
			it.Cast = strings.TrimPrefix(strings.TrimPrefix(t, "演员："), "演员:")
		case strings.Contains(t, " / "):
			parts := strings.Split(t, " / ")
			if len(parts) > 0 && len(parts[0]) == 4 {
				it.Year = parts[0]
			}
			if len(parts) > 1 {
				it.Regions = strings.Join(parts[1:], " / ")
			}
		}
	}
}

// OpenResult describes a detail page.
type OpenResult struct {
	Title    string   `json:"title"`
	Activity string   `json:"activity"`
	HasBT    bool     `json:"has_bt"`
	BTTap    []int    `json:"bt_tap,omitempty"`
	Texts    []string `json:"texts"`
	Error    string   `json:"error,omitempty"`
}

func (c *Client) Open(ctx context.Context, idx int) (*OpenResult, error) {
	if c != nil && c.native != nil {
		return c.native.Open(ctx, idx, c.timeout)
	}
	var out OpenResult
	if err := c.get(ctx, "/open", url.Values{"i": {fmt.Sprint(idx)}}, &out); err != nil {
		return nil, err
	}
	if out.Error != "" {
		return nil, errors.New(out.Error)
	}
	return &out, nil
}

// BTItem is one torrent entry on the app's "网盘下载" page.
type BTItem struct {
	J        int    `json:"j"`
	MagnetID string `json:"magnetId"`
	Name     string `json:"name"`
	Size     string `json:"size"`
	Tap      []int  `json:"tap"`
}

// BTResult is the "网盘下载" page payload.
type BTResult struct {
	Title string   `json:"title"`
	HasBT bool     `json:"has_bt"`
	Count int      `json:"count"`
	Items []BTItem `json:"bt_items"`
	Note  string   `json:"note,omitempty"`
	Error string   `json:"error,omitempty"`
}

// BTByVod returns the torrent page for a vodId (stateless; preferred over idx).
func (c *Client) BTByVod(ctx context.Context, vodID string) (*BTResult, error) {
	if c != nil && c.native != nil {
		return c.native.BTByVod(ctx, vodID, c.timeout)
	}
	var out BTResult
	if err := c.get(ctx, "/bt", url.Values{"vodId": {vodID}}, &out); err != nil {
		return nil, err
	}
	if out.Error != "" {
		return nil, errors.New(out.Error)
	}
	return &out, nil
}

func (c *Client) BT(ctx context.Context, idx int) (*BTResult, error) {
	if c != nil && c.native != nil {
		return c.native.BT(ctx, idx, c.timeout)
	}
	var out BTResult
	if err := c.get(ctx, "/bt", url.Values{"i": {fmt.Sprint(idx)}}, &out); err != nil {
		return nil, err
	}
	if out.Error != "" {
		return nil, errors.New(out.Error)
	}
	return &out, nil
}

// MagnetResult is the resource detail: magnet link + cloud-drive list.
type MagnetResult struct {
	Name     string   `json:"name"`
	Magnet   string   `json:"magnet"`
	MagnetID string   `json:"magnetId"`
	Size     string   `json:"size"`
	BT       string   `json:"bt"`
	PanList  []string `json:"pan_list"`
	Activity string   `json:"activity"`
	Type     string   `json:"type,omitempty"`
	Message  string   `json:"message,omitempty"`
	Error    string   `json:"error,omitempty"`
}

func checkSidecarMagnetResult(out *MagnetResult, err error) (*MagnetResult, error) {
	if err != nil {
		if errors.Is(err, ErrDailyQuotaExceeded) {
			return nil, err
		}
		var bizErr *sidecarBusinessError
		if errors.As(err, &bizErr) {
			if isQuotaExceededToast(bizErr.msg) {
				return nil, &UpstreamToastError{
					Message:       prefixHHKanToast(bizErr.msg),
					QuotaExceeded: true,
				}
			}
			return nil, errors.New(bizErr.msg)
		}
		return nil, err
	}
	if out == nil {
		return nil, nil
	}
	if out.Error != "" {
		if isQuotaExceededToast(out.Error) {
			return nil, &UpstreamToastError{
				Message:       prefixHHKanToast(out.Error),
				QuotaExceeded: true,
			}
		}
		return nil, errors.New(out.Error)
	}
	if strings.TrimSpace(out.Magnet) == "" {
		if toastErr, ok := parseToastFields(out.Type, out.Message); ok {
			return nil, toastErr
		}
	}
	return out, nil
}

// MagnetByID resolves a magnet directly by magnetId (stateless; preferred over j).
func (c *Client) MagnetByID(ctx context.Context, magnetID string) (*MagnetResult, error) {
	if c != nil && c.native != nil {
		return c.native.MagnetByID(ctx, magnetID, c.timeout)
	}
	var out MagnetResult
	err := c.get(ctx, "/magnet", url.Values{"magnetId": {magnetID}}, &out)
	return checkSidecarMagnetResult(&out, err)
}

func (c *Client) Magnet(ctx context.Context, j int) (*MagnetResult, error) {
	if c != nil && c.native != nil {
		return c.native.Magnet(ctx, j, c.timeout)
	}
	var out MagnetResult
	err := c.get(ctx, "/magnet", url.Values{"j": {fmt.Sprint(j)}}, &out)
	return checkSidecarMagnetResult(&out, err)
}
