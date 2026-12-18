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

// Client talks to the hhkan sidecar (search_api.py running next to the
// Android emulator that hosts the hhkan app). The sidecar drives the app's
// UI over adb and exposes /search, /open, /bt, /magnet as JSON.
type Client struct {
	baseURL string
	token   string
	http    *http.Client
}

func New(baseURL, token string, timeout time.Duration) *Client {
	if timeout <= 0 {
		timeout = 150 * time.Second
	}
	return &Client{
		baseURL: strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		token:   strings.TrimSpace(token),
		http:    &http.Client{Timeout: timeout},
	}
}

func (c *Client) Configured() bool { return c != nil && c.baseURL != "" }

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
		return errors.New(env.Error)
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

// Health probes the sidecar.
func (c *Client) Health(ctx context.Context) (bool, string) {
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
	I        int      `json:"i"`
	VodID    string   `json:"vodId"`
	Title    string   `json:"title"`
	Texts    []string `json:"texts"`
	Tap      []int    `json:"tap"`
	Year     string   `json:"year,omitempty"`
	Type     string   `json:"type,omitempty"`
	Rating   string   `json:"rating,omitempty"`
	Episodes string   `json:"episodes,omitempty"`
	Cast     string   `json:"cast,omitempty"`
	Regions  string   `json:"regions,omitempty"`
}

type searchResp struct {
	Query string       `json:"query"`
	Count int          `json:"count"`
	Items []SearchItem `json:"items"`
	Note  string       `json:"note,omitempty"`
	Error string       `json:"error,omitempty"`
}

func (c *Client) Search(ctx context.Context, query string, limit int) ([]SearchItem, string, error) {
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
	Error    string   `json:"error,omitempty"`
}

// MagnetByID resolves a magnet directly by magnetId (stateless; preferred over j).
func (c *Client) MagnetByID(ctx context.Context, magnetID string) (*MagnetResult, error) {
	var out MagnetResult
	if err := c.get(ctx, "/magnet", url.Values{"magnetId": {magnetID}}, &out); err != nil {
		return nil, err
	}
	if out.Error != "" {
		return nil, errors.New(out.Error)
	}
	return &out, nil
}

func (c *Client) Magnet(ctx context.Context, j int) (*MagnetResult, error) {
	var out MagnetResult
	if err := c.get(ctx, "/magnet", url.Values{"j": {fmt.Sprint(j)}}, &out); err != nil {
		return nil, err
	}
	if out.Error != "" {
		return nil, errors.New(out.Error)
	}
	return &out, nil
}
