package resources

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"
)

const (
	Aiying       = "aiying"
	HDHive       = "hdhive"
	HHKan        = "hhkan"
	Mikan        = "mikan"
	PT           = "pt"
	TGMonitor    = "tg_monitor"
	DefaultOrder = "hdhive_then_aiying"
)

type Query struct {
	AllowPack       bool     `json:"-"`
	Automatic       bool     `json:"-"`
	DryRun          bool     `json:"-"`
	Mode            string   `json:"mode,omitempty"`
	Providers       []string `json:"providers,omitempty"`
	Title           string   `json:"title"`
	OriginalTitle   string   `json:"original_title,omitempty"`
	Aliases         []string `json:"aliases,omitempty"`
	MediaType       string   `json:"media_type"`
	TMDBID          int      `json:"tmdb_id"`
	Year            int      `json:"year,omitempty"`
	SeriesID        string   `json:"series_id"`
	Season          int      `json:"season"`
	Episodes        []int    `json:"episodes"`
	MaxUnlockPoints *int     `json:"max_unlock_points,omitempty"`
	Limit           int      `json:"limit"`
}

type Searcher func(context.Context, Query) ([]map[string]any, error)

type Code string

func (c Code) Error() string { return string(c) }

func (c Code) IsThrottle() bool {
	return c == RateLimited || c == QuotaExhausted || c == MonthlyQuotaExhausted
}

const (
	Disabled              Code = "disabled"
	Unauthorized          Code = "unauthorized"
	AuthRequired          Code = "auth_required"
	Blocked               Code = "blocked"
	RegionBlocked         Code = "region_blocked"
	Skipped               Code = "skipped"
	RateLimited           Code = "rate_limited"
	QuotaExhausted        Code = "quota_exhausted"
	MonthlyQuotaExhausted Code = "monthly_quota_exhausted"
	PointsExceeded        Code = "points_exceeded"
	InsufficientPoints    Code = "insufficient_points"
	NoMatch               Code = "no_match"
	Timeout               Code = "timeout"
	Failed                Code = "search_failed"
)

type Result struct {
	Items              []map[string]any  `json:"results"`
	MatchedProvider    string            `json:"matched_provider"`
	FallbackUsed       bool              `json:"fallback_used"`
	FallbackReason     Code              `json:"fallback_reason,omitempty"`
	AttemptedProviders []string          `json:"attempted_providers"`
	ProviderLabels     map[string]string `json:"provider_labels,omitempty"`
	HDHiveRows         []map[string]any  `json:"-"`
	Reasons            map[string]Code   `json:"provider_reasons"`
	ProviderCounts     map[string]int    `json:"provider_counts,omitempty"`
}

type MultiSourceRouter struct {
	Order            func(context.Context) string
	Aiying           Searcher
	HDHive           Searcher
	HHKan            Searcher
	TG               Searcher
	AcceptHDHive     func(Query, map[string]any) bool
	DynamicSearchAll func(ctx context.Context, q Query) Result
}

// DefaultProviderLabels returns the canonical Chinese display labels for the
// built-in 4 legacy providers when DynamicSearchAll is not attached.
func DefaultProviderLabels() map[string]string {
	return map[string]string{
		HDHive:    "影巢",
		Aiying:    "爱影",
		HHKan:     "好好看",
		TGMonitor: "TG",
	}
}

func ValidOrder(order string) bool {
	switch order {
	case DefaultOrder, "aiying_then_hdhive", "aiying_only", "hdhive_only":
		return true
	}
	return false
}

func (r MultiSourceRouter) OrderedProviders(ctx context.Context) []string {
	order := DefaultOrder
	if r.Order != nil {
		order = r.Order(ctx)
	}
	switch order {
	case "aiying_then_hdhive":
		return []string{Aiying, HDHive}
	case "aiying_only":
		return []string{Aiying}
	case "hdhive_only":
		return []string{HDHive}
	}
	return []string{HDHive, Aiying}
}

func (r MultiSourceRouter) Search(ctx context.Context, q Query) Result {
	return r.searchOrdered(ctx, q, r.OrderedProviders(ctx))
}

// SearchProvider lets automated consumers choose the next source after inspecting transfer results.
func (r MultiSourceRouter) SearchProvider(ctx context.Context, q Query, provider string) Result {
	return r.searchOrdered(ctx, q, []string{provider})
}

func (r MultiSourceRouter) searchOrdered(ctx context.Context, q Query, sources []string) Result {
	out := Result{Items: []map[string]any{}, AttemptedProviders: []string{}, Reasons: map[string]Code{}}
	for i, name := range sources {
		if ctx.Err() != nil {
			break
		}
		fn, timeout := r.providerSearcher(name)
		out.AttemptedProviders = append(out.AttemptedProviders, name)
		if i > 0 {
			out.FallbackUsed = true
			out.FallbackReason = out.Reasons[sources[0]]
		}
		if fn == nil {
			out.Reasons[name] = Disabled
			continue
		}
		var items []map[string]any
		var err error
		if name == HDHive {
			attempt, cancel := context.WithTimeout(ctx, timeout)
			items, err = fn(attempt, q)
			cancel()
		} else {
			items, err = fn(ctx, q)
		}
		if err != nil {
			out.Reasons[name] = Reason(err)
			continue
		}
		if name == HDHive {
			out.HDHiveRows = items
			if r.AcceptHDHive != nil {
				filtered := make([]map[string]any, 0, len(items))
				for _, item := range items {
					if r.AcceptHDHive(q, item) {
						filtered = append(filtered, item)
					}
				}
				items = filtered
			}
		}
		if q.Limit > 0 && len(items) > q.Limit {
			items = items[:q.Limit]
		}
		if len(items) == 0 {
			out.Reasons[name] = NoMatch
			continue
		}
		out.MatchedProvider = name
		for _, row := range items {
			item := make(map[string]any, len(row)+3)
			for key, value := range row {
				item[key] = value
			}
			item["provider"] = name
			item["matched_provider"] = name
			item["fallback_used"] = out.FallbackUsed
			out.Items = append(out.Items, item)
		}
		break
	}
	return out
}

// SearchAll concurrently queries all requested (or all four default) providers
// and merges their results in deterministic provider order for manual selection.
// When DynamicSearchAll is configured, it delegates directly to the dynamic
// subscription-center source dispatcher.
func (r MultiSourceRouter) SearchAll(ctx context.Context, q Query) Result {
	if r.DynamicSearchAll != nil {
		return r.DynamicSearchAll(ctx, q)
	}
	sources := normalizeProviders(q.Providers)
	defaultLabels := DefaultProviderLabels()
	labels := make(map[string]string, len(sources))
	for _, s := range sources {
		if l, ok := defaultLabels[s]; ok {
			labels[s] = l
		} else {
			labels[s] = s
		}
	}
	out := Result{
		Items:              []map[string]any{},
		AttemptedProviders: append([]string(nil), sources...),
		ProviderLabels:     labels,
		Reasons:            make(map[string]Code, len(sources)),
		ProviderCounts:     make(map[string]int, len(sources)),
	}
	if len(sources) == 0 {
		return out
	}

	type providerResult struct {
		name       string
		items      []map[string]any
		hdhiveRows []map[string]any
		reason     Code
	}
	slot := make([]providerResult, len(sources))

	var wg sync.WaitGroup
	for idx, name := range sources {
		wg.Add(1)
		go func(i int, prov string) {
			defer wg.Done()
			fn, timeout := r.providerSearcher(prov)
			if fn == nil {
				slot[i] = providerResult{name: prov, reason: Disabled}
				return
			}
			pCtx, cancel := context.WithTimeout(ctx, timeout)
			defer cancel()
			rows, err := fn(pCtx, q)
			if err != nil {
				slot[i] = providerResult{name: prov, reason: Reason(err)}
				return
			}
			var rawHD []map[string]any
			if prov == HDHive {
				rawHD = rows
				if r.AcceptHDHive != nil {
					filtered := make([]map[string]any, 0, len(rows))
					for _, row := range rows {
						if r.AcceptHDHive(q, row) {
							filtered = append(filtered, row)
						}
					}
					rows = filtered
				}
			}
			if q.Limit > 0 && len(rows) > q.Limit {
				rows = rows[:q.Limit]
			}
			if len(rows) == 0 {
				slot[i] = providerResult{name: prov, hdhiveRows: rawHD, reason: NoMatch}
				return
			}
			tagged := make([]map[string]any, 0, len(rows))
			for _, row := range rows {
				item := make(map[string]any, len(row)+4)
				for key, value := range row {
					item[key] = value
				}
				item["provider"] = prov
				if _, ok := item["provider_label"]; !ok {
					if l, ok := defaultLabels[prov]; ok {
						item["provider_label"] = l
					} else {
						item["provider_label"] = prov
					}
				}
				item["matched_provider"] = prov
				item["fallback_used"] = false
				tagged = append(tagged, item)
			}
			slot[i] = providerResult{name: prov, items: tagged, hdhiveRows: rawHD}
		}(idx, name)
	}
	wg.Wait()

	for _, pr := range slot {
		if pr.name == HDHive && len(pr.hdhiveRows) > 0 {
			out.HDHiveRows = pr.hdhiveRows
		}
		out.ProviderCounts[pr.name] = len(pr.items)
		if pr.reason != "" {
			out.Reasons[pr.name] = pr.reason
		}
		if len(pr.items) > 0 {
			if out.MatchedProvider == "" {
				out.MatchedProvider = pr.name
			}
			out.Items = append(out.Items, pr.items...)
		}
	}
	return out
}

func (r MultiSourceRouter) providerSearcher(name string) (Searcher, time.Duration) {
	switch name {
	case HDHive:
		return r.HDHive, 45 * time.Second
	case Aiying:
		return r.Aiying, 25 * time.Second
	case HHKan:
		return r.HHKan, 35 * time.Second
	case TGMonitor:
		return r.TG, 10 * time.Second
	default:
		return nil, 15 * time.Second
	}
}

func normalizeProviders(raw []string) []string {
	defaults := []string{HDHive, Aiying, HHKan, TGMonitor}
	if len(raw) == 0 {
		return defaults
	}
	seen := make(map[string]struct{}, len(raw))
	out := make([]string, 0, len(raw))
	for _, entry := range raw {
		p := strings.ToLower(strings.TrimSpace(entry))
		if p == "tg" {
			p = TGMonitor
		}
		switch p {
		case HDHive, Aiying, HHKan, TGMonitor:
			if _, ok := seen[p]; !ok {
				seen[p] = struct{}{}
				out = append(out, p)
			}
		}
	}
	if len(out) == 0 {
		return defaults
	}
	return out
}

func Reason(err error) Code {
	var code Code
	if errors.As(err, &code) {
		switch code {
		case Disabled, Unauthorized, AuthRequired, Blocked, RegionBlocked, Skipped, RateLimited, QuotaExhausted, MonthlyQuotaExhausted, PointsExceeded, InsufficientPoints, NoMatch, Timeout, Failed, TGShareInvalid:
			return code
		}
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return Timeout
	}
	return Failed
}
