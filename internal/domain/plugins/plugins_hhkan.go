package plugins

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"mediahub-go/internal/gateway/hhkan"
)

// HHKanSearchItem mirrors one result card on the app's search page.
type HHKanSearchItem struct {
	I        int      `json:"i"`
	Title    string   `json:"title"`
	Texts    []string `json:"texts"`
	Year     string   `json:"year,omitempty"`
	Type     string   `json:"type,omitempty"`
	Rating   string   `json:"rating,omitempty"`
	Episodes string   `json:"episodes,omitempty"`
	Cast     string   `json:"cast,omitempty"`
	Regions  string   `json:"regions,omitempty"`
}

// HHKanOpenResult is a detail page (has_bt tells whether the server gave this title a cloud/BT entry).
type HHKanOpenResult struct {
	Title    string   `json:"title"`
	Activity string   `json:"activity"`
	HasBT    bool     `json:"has_bt"`
	Texts    []string `json:"texts"`
}

// HHKanBTItem is one torrent entry on the app's "网盘下载" page.
type HHKanBTItem struct {
	J    int    `json:"j"`
	Name string `json:"name"`
	Size string `json:"size"`
}

// HHKanBTResult is the "网盘下载" page of a title.
type HHKanBTResult struct {
	Title string        `json:"title"`
	HasBT bool          `json:"has_bt"`
	Count int           `json:"count"`
	Items []HHKanBTItem `json:"bt_items"`
	Note  string        `json:"note,omitempty"`
}

// HHKanMagnetResult is the resource detail: magnet link + which cloud drives the app can hand off to.
type HHKanMagnetResult struct {
	Name    string   `json:"name"`
	Magnet  string   `json:"magnet"`
	Size    string   `json:"size"`
	PanList []string `json:"pan_list"`
}

var hhkanMagnetRe = regexp.MustCompile(`magnet:\?xt=urn:btih:([0-9a-zA-Z]{32,40})`)

// HHKanInfoHash extracts the btih info-hash from a magnet link (empty if absent).
func HHKanInfoHash(magnet string) string {
	m := hhkanMagnetRe.FindStringSubmatch(magnet)
	if len(m) < 2 {
		return ""
	}
	return strings.ToLower(m[1])
}

// HHKanEnabled reports whether the hhkan plugin is enabled and its sidecar is configured.
func (s *Service) HHKanEnabled(ctx context.Context) (bool, error) {
	return s.hhkanEnabled(ctx)
}

// hhkanEnabled reports whether the plugin is enabled and its sidecar is configured.
func (s *Service) hhkanEnabled(ctx context.Context) (bool, error) {
	def, err := s.GetPlugin(ctx, "hhkan")
	if err != nil {
		return false, err
	}
	if !def.Enabled {
		return false, ErrPluginDisabled
	}
	c := s.hhkanSidecar(ctx)
	if c == nil || !c.Configured() {
		return false, nil
	}
	return true, nil
}

// HHKanStatus is the plugin status payload.
func (s *Service) HHKanStatus(ctx context.Context) map[string]any {
	def, err := s.GetPlugin(ctx, "hhkan")
	enabled := err == nil && def.Enabled
	cfg := s.hhkanConfig(ctx)
	baseURL, _ := cfg["base_url"].(string)
	timeout, _ := cfg["timeout_seconds"].(float64)
	sidecar := s.hhkanSidecar(ctx)
	configuredBt := sidecar != nil && sidecar.Configured()

	out := map[string]any{
		"plugin_id":       "hhkan",
		"enabled":         enabled,
		"configured":      configuredBt,
		"base_url":        baseURL,
		"timeout_seconds": timeout,
	}
	if enabled && configuredBt {
		ok, msg := sidecar.Health(ctx)
		out["sidecar_ok"] = ok
		if !ok {
			out["sidecar_error"] = msg
		}
	} else {
		out["sidecar_ok"] = false
		if !configuredBt {
			out["message"] = "hhkan sidecar base_url is not configured"
		}
	}
	return out
}

// HHKanSearch runs a search and returns normalized items. limit<=0 -> 20.
func (s *Service) HHKanSearch(ctx context.Context, query string, limit int) (map[string]any, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return nil, fmt.Errorf("%w: query is required", ErrInvalidArgument)
	}
	if limit <= 0 || limit > 50 {
		limit = 20
	}
	ok, err := s.hhkanEnabled(ctx)
	if err != nil {
		return nil, err
	}
	if !ok {
		return map[string]any{
			"status":  "success",
			"plugin":  "hhkan",
			"query":   query,
			"items":   []HHKanSearchItem{},
			"total":   0,
			"message": "hhkan plugin is disabled or sidecar base_url is not configured",
		}, nil
	}
	sidecar := s.hhkanSidecar(ctx)
	raw, note, err := sidecar.Search(ctx, query, limit)
	if err != nil {
		return nil, fmt.Errorf("hhkan search failed: %w", err)
	}
	items := make([]HHKanSearchItem, 0, len(raw))
	for _, it := range raw {
		items = append(items, HHKanSearchItem{
			I: it.I, Title: it.Title, Texts: it.Texts, Year: it.Year, Type: it.Type,
			Rating: it.Rating, Episodes: it.Episodes, Cast: it.Cast, Regions: it.Regions,
		})
	}
	out := map[string]any{
		"status": "success",
		"plugin": "hhkan",
		"query":  query,
		"items":  items,
		"total":  len(items),
	}
	if note != "" {
		out["message"] = note
	}
	return out, nil
}

// HHKanSearchWithBT searches then probes each result for a cloud/BT entry, returning
// only titles that have at least one torrent. maxProbe bounds the number of detail pages opened.
func (s *Service) HHKanSearchWithBT(ctx context.Context, query string, limit, maxProbe int) (map[string]any, error) {
	res, err := s.HHKanSearch(ctx, query, limit)
	if err != nil {
		return nil, err
	}
	if msg, _ := res["message"].(string); msg != "" && res["total"] == 0 {
		return res, nil
	}
	rawItems, _ := res["items"].([]HHKanSearchItem)
	if maxProbe <= 0 {
		maxProbe = 5
	}
	if maxProbe > len(rawItems) {
		maxProbe = len(rawItems)
	}
	probed := make([]map[string]any, 0, maxProbe)
	withBT := 0
	for k := 0; k < maxProbe; k++ {
		it := rawItems[k]
		bt, err := s.hhkanBT(ctx, it.I)
		entry := map[string]any{
			"i":        it.I,
			"title":    it.Title,
			"year":     it.Year,
			"type":     it.Type,
			"rating":   it.Rating,
			"has_bt":   false,
			"bt_count": 0,
			"bt_items": []HHKanBTItem{},
		}
		if err == nil && bt != nil {
			entry["has_bt"] = bt.HasBT
			entry["bt_count"] = bt.Count
			if bt.Items != nil {
				entry["bt_items"] = bt.Items
			}
			if bt.HasBT && bt.Count > 0 {
				withBT++
			}
		} else if err != nil {
			entry["error"] = err.Error()
		}
		probed = append(probed, entry)
	}
	out := map[string]any{
		"status":         "success",
		"plugin":         "hhkan",
		"query":          query,
		"items":          rawItems,
		"total":          len(rawItems),
		"probed":         probed,
		"probed_with_bt": withBT,
	}
	if msg, _ := res["message"].(string); msg != "" {
		out["message"] = msg
	}
	return out, nil
}

// HHKanMagnet resolves the magnet link for title idx / torrent j.
func (s *Service) HHKanMagnet(ctx context.Context, idx, j int) (map[string]any, error) {
	ok, err := s.hhkanEnabled(ctx)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, errors.New("hhkan plugin is disabled or sidecar base_url is not configured")
	}
	m, err := s.hhkanMagnet(ctx, j)
	if err != nil {
		return nil, fmt.Errorf("hhkan magnet failed: %w", err)
	}
	if m.Magnet == "" {
		return nil, errors.New("no magnet link on this resource")
	}
	return map[string]any{
		"status":    "success",
		"plugin":    "hhkan",
		"title_idx": idx,
		"bt_idx":    j,
		"name":      m.Name,
		"magnet":    m.Magnet,
		"info_hash": HHKanInfoHash(m.Magnet),
		"size":      m.Size,
		"pan_list":  m.PanList,
	}, nil
}

// HHKanBT returns the cloud/BT page for search result idx (nil-safe wrapper for adapters).
func (s *Service) HHKanBT(ctx context.Context, idx int) (*HHKanBTResult, error) {
	ok, err := s.hhkanEnabled(ctx)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, errors.New("hhkan plugin is disabled or sidecar base_url is not configured")
	}
	return s.hhkanBT(ctx, idx)
}

// hhkanBT converts the gateway BT page into the plugin-facing type.
func (s *Service) hhkanBT(ctx context.Context, idx int) (*HHKanBTResult, error) {
	c := s.hhkanSidecar(ctx)
	if c == nil {
		return nil, errors.New("hhkan sidecar is not configured")
	}
	raw, err := c.BT(ctx, idx)
	if err != nil {
		return nil, err
	}
	out := &HHKanBTResult{Title: raw.Title, HasBT: raw.HasBT, Count: raw.Count, Note: raw.Note}
	out.Items = make([]HHKanBTItem, 0, len(raw.Items))
	for _, b := range raw.Items {
		out.Items = append(out.Items, HHKanBTItem{J: b.J, Name: b.Name, Size: b.Size})
	}
	return out, nil
}

// hhkanMagnet converts the gateway magnet payload into the plugin-facing type.
func (s *Service) hhkanMagnet(ctx context.Context, j int) (*HHKanMagnetResult, error) {
	c := s.hhkanSidecar(ctx)
	if c == nil {
		return nil, errors.New("hhkan sidecar is not configured")
	}
	raw, err := c.Magnet(ctx, j)
	if err != nil {
		return nil, err
	}
	return &HHKanMagnetResult{Name: raw.Name, Magnet: raw.Magnet, Size: raw.Size, PanList: raw.PanList}, nil
}

// hhkanSidecar resolves the sidecar client from the plugin's raw config (base_url + token
// are editable at runtime through the plugin panel, so the client is rebuilt per call).
func (s *Service) hhkanSidecar(ctx context.Context) *hhkan.Client {
	row, err := s.store.getRawConfig(ctx, "hhkan")
	if err != nil {
		return nil
	}
	baseURL, _ := row.Config["base_url"].(string)
	token, _ := row.Config["token"].(string)
	timeout := 150.0
	if v, ok := row.Config["timeout_seconds"].(float64); ok && v > 0 {
		timeout = v
	}
	c := hhkan.New(baseURL, token, time.Duration(timeout)*time.Second)
	return c
}

// HHKanRawConfig returns the raw (unredacted) hhkan config for internal wiring.
func (s *Service) HHKanRawConfig(ctx context.Context) map[string]any {
	row, err := s.store.getRawConfig(ctx, "hhkan")
	if err != nil {
		return map[string]any{}
	}
	return row.Config
}
