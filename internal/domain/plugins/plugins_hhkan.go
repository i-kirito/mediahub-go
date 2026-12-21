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
	VodID    string   `json:"vodId"`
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
	J        int    `json:"j"`
	MagnetID string `json:"magnetId"`
	Name     string `json:"name"`
	Size     string `json:"size"`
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
	mode := "unconfigured"
	if sidecar != nil {
		mode = sidecar.Mode()
	}

	overrideCID, _ := cfg["offline_target_cid"].(string)
	overrideCID = strings.TrimSpace(overrideCID)
	effectiveCID := overrideCID
	usingGlobalTarget := false
	if effectiveCID == "" || effectiveCID == "0" {
		usingGlobalTarget = true
		if resolved, _, tErr := s.cloud115Target(ctx, true); tErr == nil && strings.TrimSpace(resolved) != "" {
			effectiveCID = strings.TrimSpace(resolved)
		} else {
			effectiveCID = strings.TrimSpace(s.configString(ctx, "cloud115", "target_cid", ""))
		}
	}
	hhkanDry, _ := cfg["offline_dry_run"].(bool)
	effectiveDry := s.dryRun || hhkanDry || s.configBool(ctx, "cloud115", "dry_run", true)

	out := map[string]any{
		"plugin_id":               "hhkan",
		"enabled":                 enabled,
		"configured":              configuredBt,
		"mode":                    mode,
		"base_url":                baseURL,
		"timeout_seconds":         timeout,
		"offline_target_cid":      overrideCID,
		"effective_target_cid":    effectiveCID,
		"using_global_115_target": usingGlobalTarget,
		"offline_dry_run":         hhkanDry,
		"effective_dry_run":       effectiveDry,
	}
	if enabled && configuredBt {
		ok, msg := sidecar.Health(ctx)
		out["sidecar_ok"] = ok
		if ok {
			out["upstream"] = msg
		} else {
			out["sidecar_error"] = msg
		}
	} else {
		out["sidecar_ok"] = false
		if !configuredBt {
			out["message"] = "hhkan backend is not configured"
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
			I: it.I, VodID: it.VodID, Title: it.Title, Texts: it.Texts, Year: it.Year, Type: it.Type,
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

// HHKanSearchWithBT searches then probes every result for a cloud/BT entry, returning
// only titles that have at least one torrent. probeMax bounds the number of detail pages opened
// (0 -> plugin config probe_max; -1 -> unlimited).
func (s *Service) HHKanSearchWithBT(ctx context.Context, query string, limit, probeMax int) (map[string]any, error) {
	res, err := s.HHKanSearch(ctx, query, limit)
	if err != nil {
		return nil, err
	}
	if msg, _ := res["message"].(string); msg != "" && res["total"] == 0 {
		return res, nil
	}
	rawItems, _ := res["items"].([]HHKanSearchItem)
	if probeMax == 0 {
		probeMax = s.hhkanProbeMax(ctx)
	}
	if probeMax < 0 || probeMax > len(rawItems) {
		probeMax = len(rawItems)
	}
	probed := make([]map[string]any, 0, probeMax)
	withBT := 0
	probeErrCount := 0
	var lastProbeErr error
	for k := 0; k < probeMax; k++ {
		if err := ctx.Err(); err != nil {
			if withBT == 0 {
				return nil, err
			}
			break
		}
		it := rawItems[k]
		entry := map[string]any{
			"i":        it.I,
			"vodId":    it.VodID,
			"title":    it.Title,
			"year":     it.Year,
			"episodes": it.Episodes,
			"type":     it.Type,
			"rating":   it.Rating,
			"has_bt":   false,
			"bt_count": 0,
			"bt_items": []HHKanBTItem{},
		}
		var bt *HHKanBTResult
		var err error
		if it.VodID != "" {
			bt, err = s.HHKanBTByVod(ctx, it.VodID)
		} else {
			bt, err = s.HHKanBT(ctx, it.I)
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
			probeErrCount++
			lastProbeErr = err
			entry["error"] = err.Error()
		}
		probed = append(probed, entry)
	}
	if probeMax > 0 && withBT == 0 && probeErrCount == len(probed) && lastProbeErr != nil {
		return nil, lastProbeErr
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

// HHKanBTByVod returns the torrent page for a vodId (stateless).
func (s *Service) HHKanBTByVod(ctx context.Context, vodID string) (*HHKanBTResult, error) {
	ok, err := s.hhkanEnabled(ctx)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, errors.New("hhkan plugin is disabled or sidecar base_url is not configured")
	}
	c := s.hhkanSidecar(ctx)
	raw, err := c.BTByVod(ctx, vodID)
	if err != nil {
		return nil, err
	}
	return hhkanBTFrom(raw), nil
}

func hhkanBTFrom(raw *hhkan.BTResult) *HHKanBTResult {
	out := &HHKanBTResult{Title: raw.Title, HasBT: raw.HasBT, Count: raw.Count, Note: raw.Note}
	out.Items = make([]HHKanBTItem, 0, len(raw.Items))
	for _, b := range raw.Items {
		out.Items = append(out.Items, HHKanBTItem{J: b.J, MagnetID: b.MagnetID, Name: b.Name, Size: b.Size})
	}
	return out
}

// HHKanMagnetByID resolves a magnet by magnetId (stateless).
func (s *Service) HHKanMagnetByID(ctx context.Context, magnetID string) (map[string]any, error) {
	ok, err := s.hhkanEnabled(ctx)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, errors.New("hhkan plugin is disabled or sidecar base_url is not configured")
	}
	m, err := s.hhkanSidecar(ctx).MagnetByID(ctx, magnetID)
	if err != nil {
		return nil, fmt.Errorf("hhkan magnet failed: %w", err)
	}
	if m.Magnet == "" {
		return nil, errors.New("no magnet link on this resource")
	}
	return map[string]any{
		"status":    "success",
		"plugin":    "hhkan",
		"magnet_id": magnetID,
		"name":      m.Name,
		"magnet":    m.Magnet,
		"info_hash": HHKanInfoHash(m.Magnet),
		"size":      m.Size,
		"pan_list":  m.PanList,
	}, nil
}

// hhkanSidecar resolves the hhkan client from the plugin's raw config.
// By default (empty base_url or retired local 127.0.0.1:8899), it uses the
// shared in-process NativeClient so no external sidecar service is needed.
func (s *Service) hhkanSidecar(ctx context.Context) *hhkan.Client {
	row, err := s.store.getRawConfig(ctx, "hhkan")
	if err != nil {
		return hhkan.NewWithNative("", "", 30*time.Second, s.hhkanNative)
	}
	baseURL, _ := row.Config["base_url"].(string)
	token, _ := row.Config["token"].(string)
	timeout := 30.0
	if v, ok := row.Config["timeout_seconds"].(float64); ok && v > 0 {
		timeout = v
	}
	return hhkan.NewWithNative(baseURL, token, time.Duration(timeout)*time.Second, s.hhkanNative)
}

// hhkanConfig returns the plugin's raw config map (merged with defaults), or nil.
func (s *Service) hhkanConfig(ctx context.Context) map[string]any {
	row, err := s.store.getRawConfig(ctx, "hhkan")
	if err != nil {
		return map[string]any{}
	}
	if row.Config == nil {
		return map[string]any{}
	}
	return row.Config
}

// HHKanBT returns the cloud/BT page for search result idx (falls back to the last search).
func (s *Service) HHKanBT(ctx context.Context, idx int) (*HHKanBTResult, error) {
	ok, err := s.hhkanEnabled(ctx)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, errors.New("hhkan plugin is disabled or sidecar base_url is not configured")
	}
	raw, err := s.hhkanSidecar(ctx).BT(ctx, idx)
	if err != nil {
		return nil, err
	}
	return hhkanBTFrom(raw), nil
}

// HHKanMagnet resolves the magnet link for torrent j of the last /bt page (legacy, stateful).
func (s *Service) HHKanMagnet(ctx context.Context, idx, j int) (map[string]any, error) {
	ok, err := s.hhkanEnabled(ctx)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, errors.New("hhkan plugin is disabled or sidecar base_url is not configured")
	}
	m, err := s.hhkanSidecar(ctx).Magnet(ctx, j)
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
