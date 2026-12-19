package web

import (
	"context"
	"fmt"
	"strings"

	"mediahub-go/internal/domain/library"
	"mediahub-go/internal/domain/plugins"
	"mediahub-go/internal/domain/sysops"
)

// ---------------------------------------------------------------------------
// hhkan plugin adapters: expose the plugin to 全局搜索 (sysops) and 缺集管理 (library)
// without making those packages depend on plugins.
// ---------------------------------------------------------------------------

// hhkanResourceSearcher adapts *plugins.Service to sysops.ResourceSearcher.
type hhkanResourceSearcher struct {
	svc *plugins.Service
}

// NewHHKanGlobalSearchAdapter returns the provider wired into /api/global-search.
// Returns nil when the plugin is disabled so global search skips it entirely.
func NewHHKanGlobalSearchAdapter(svc *plugins.Service) sysops.ResourceSearcher {
	if svc == nil {
		return nil
	}
	return &hhkanResourceSearcher{svc: svc}
}

func (h *hhkanResourceSearcher) Name() string { return "hhkan" }

func (h *hhkanResourceSearcher) Search(ctx context.Context, query string, limit int) ([]sysops.ResourceSearchItem, error) {
	res, err := h.svc.HHKanSearch(ctx, query, limit)
	if err != nil {
		return nil, err
	}
	items, _ := res["items"].([]plugins.HHKanSearchItem)
	out := make([]sysops.ResourceSearchItem, 0, len(items))
	for _, it := range items {
		out = append(out, sysops.ResourceSearchItem{
			Source:   "hhkan",
			Idx:      it.I,
			Title:    it.Title,
			Year:     it.Year,
			Type:     it.Type,
			Rating:   it.Rating,
			Episodes: it.Episodes,
			Cast:     it.Cast,
			Regions:  it.Regions,
			Summary:  hhkanSummary(it.Texts),
		})
	}
	return out, nil
}

// hhkanSummary picks the longest free-text line on a card (the app prints the synopsis last).
func hhkanSummary(texts []string) string {
	best := ""
	for _, t := range texts {
		if len([]rune(t)) > 40 && len([]rune(t)) > len([]rune(best)) {
			best = t
		}
	}
	if len([]rune(best)) > 120 {
		best = string([]rune(best)[:120]) + "…"
	}
	return best
}

// hhkanGapResource adapts *plugins.Service to library.GapResourceSearcher.
type hhkanGapResource struct {
	svc *plugins.Service
}

// NewHHKanGapsAdapter returns the provider wired into 缺集管理 → 搜索资源 / 预览 / 下载.
func NewHHKanGapsAdapter(svc *plugins.Service) library.GapResourceSearcher {
	if svc == nil {
		return nil
	}
	return &hhkanGapResource{svc: svc}
}

func (h *hhkanGapResource) Name() string { return "hhkan" }

func (h *hhkanGapResource) Search(ctx context.Context, query string, limit int) ([]library.GapResourceItem, error) {
	res, err := h.svc.HHKanSearch(ctx, query, limit)
	if err != nil {
		return nil, err
	}
	items, _ := res["items"].([]plugins.HHKanSearchItem)
	out := make([]library.GapResourceItem, 0, len(items))
	for _, it := range items {
		out = append(out, library.GapResourceItem{
			Idx: it.I, Title: it.Title, Year: it.Year, Type: it.Type, Rating: it.Rating,
			Episodes: it.Episodes, Summary: hhkanSummary(it.Texts),
		})
	}
	return out, nil
}

func (h *hhkanGapResource) BT(ctx context.Context, idx int) ([]library.GapResourceBT, bool, error) {
	ok, err := h.svc.HHKanEnabled(ctx)
	if err != nil || !ok {
		return nil, false, fmt.Errorf("hhkan plugin is disabled or not configured")
	}
	bt, err := h.svc.HHKanBT(ctx, idx)
	if err != nil {
		return nil, false, err
	}
	out := make([]library.GapResourceBT, 0, len(bt.Items))
	for _, b := range bt.Items {
		out = append(out, library.GapResourceBT{J: b.J, Name: b.Name, Size: b.Size})
	}
	return out, bt.HasBT, nil
}

func (h *hhkanGapResource) Magnet(ctx context.Context, idx, j int) (string, error) {
	res, err := h.svc.HHKanMagnet(ctx, idx, j)
	if err != nil {
		return "", err
	}
	m, _ := res["magnet"].(string)
	if m == "" {
		return "", fmt.Errorf("no magnet link on this resource")
	}
	return m, nil
}

// Expand turns each search hit into one row per torrent (so the gaps list shows real
// resources with size instead of naked titles). Probing is capped by the plugin's probe_max.
func (h *hhkanGapResource) Expand(ctx context.Context, query string, limit int) ([]library.GapResourceItem, error) {
	res, err := h.svc.HHKanSearchWithBT(ctx, query, limit, 0)
	if err != nil {
		return nil, err
	}
	out := make([]library.GapResourceItem, 0, 16)
	probed, _ := res["probed"].([]map[string]any)
	for _, row := range probed {
		idx, _ := row["i"].(int)
		title, _ := row["title"].(string)
		year, _ := row["year"].(string)
		typ, _ := row["type"].(string)
		rating, _ := row["rating"].(string)
		items, _ := row["bt_items"].([]plugins.HHKanBTItem)
		for _, b := range items {
			out = append(out, library.GapResourceItem{
				Idx: idx, J: b.J,
				Slug:  fmt.Sprintf("hhkan:%d:%d", idx, b.J),
				Title: fmt.Sprintf("%s%s", title, hhkanSuffix(b.Name, title)),
				Size:  b.Size,
				Year:  year, Type: typ, Rating: rating,
				Summary: b.Name,
			})
		}
	}
	return out, nil
}

// hhkanSuffix keeps the torrent name visible but avoids repeating the title.
func hhkanSuffix(btName, title string) string {
	if btName == "" || strings.Contains(btName, title) {
		return ""
	}
	return " · " + btName
}

// NewHHKanOfflineSubmitter returns the callback used by 缺集管理 → hhkan → 下载到 115.
func NewHHKanOfflineSubmitter(svc *plugins.Service) library.GapOfflineSubmitter {
	if svc == nil {
		return nil
	}
	return func(ctx context.Context, url, targetCID, mediaType string) (map[string]any, error) {
		res, err := svc.TransferCloud115Offline(ctx, plugins.Cloud115OfflineRequest{
			URL:       url,
			TargetCID: targetCID,
			MediaType: firstNonEmptyWeb(mediaType, "tv"),
		})
		if err != nil {
			return nil, err
		}
		return res, nil
	}
}
