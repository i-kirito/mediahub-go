package resources

import (
	"context"
	"errors"
	"time"
)

const (
	Aiying       = "aiying"
	HDHive       = "hdhive"
	DefaultOrder = "hdhive_then_aiying"
)

type Query struct {
	AllowPack       bool   `json:"-"`
	StopOnLimit     bool   `json:"-"`
	Automatic       bool   `json:"-"`
	Title           string `json:"title"`
	MediaType       string `json:"media_type"`
	TMDBID          int    `json:"tmdb_id"`
	SeriesID        string `json:"series_id"`
	Season          int    `json:"season"`
	Episodes        []int  `json:"episodes"`
	MaxUnlockPoints *int   `json:"max_unlock_points,omitempty"`
	Limit           int    `json:"limit"`
}

type Searcher func(context.Context, Query) ([]map[string]any, error)

type Code string

func (c Code) Error() string { return string(c) }

const (
	Disabled       Code = "disabled"
	Unauthorized   Code = "unauthorized"
	RateLimited    Code = "rate_limited"
	QuotaExhausted Code = "quota_exhausted"
	PointsExceeded Code = "points_exceeded"
	NoMatch        Code = "no_match"
	Timeout        Code = "timeout"
	Failed         Code = "search_failed"
)

type Result struct {
	Items              []map[string]any `json:"results"`
	MatchedProvider    string           `json:"matched_provider"`
	FallbackUsed       bool             `json:"fallback_used"`
	FallbackReason     Code             `json:"fallback_reason,omitempty"`
	AttemptedProviders []string         `json:"attempted_providers"`
	HDHiveRows         []map[string]any `json:"-"`
	Reasons            map[string]Code  `json:"provider_reasons"`
}

type MultiSourceRouter struct {
	Order        func(context.Context) string
	Aiying       Searcher
	HDHive       Searcher
	AcceptHDHive func(Query, map[string]any) bool
}

func ValidOrder(order string) bool {
	switch order {
	case DefaultOrder, "aiying_then_hdhive", "aiying_only", "hdhive_only":
		return true
	}
	return false
}

func (r MultiSourceRouter) Search(ctx context.Context, q Query) Result {
	order := DefaultOrder
	if r.Order != nil {
		order = r.Order(ctx)
	}
	sources := []string{HDHive, Aiying}
	switch order {
	case "aiying_then_hdhive":
		sources = []string{Aiying, HDHive}
	case "aiying_only":
		sources = []string{Aiying}
	case "hdhive_only":
		sources = []string{HDHive}
	}
	out := Result{Items: []map[string]any{}, AttemptedProviders: []string{}, Reasons: map[string]Code{}}
	for i, name := range sources {
		if ctx.Err() != nil {
			break
		}
		fn := r.HDHive
		if name == Aiying {
			fn = r.Aiying
		}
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
			attempt, cancel := context.WithTimeout(ctx, 45*time.Second)
			items, err = fn(attempt, q)
			cancel()
		} else {
			items, err = fn(ctx, q)
		}
		if err != nil {
			out.Reasons[name] = Reason(err)
			if q.StopOnLimit && (out.Reasons[name] == RateLimited || out.Reasons[name] == QuotaExhausted) {
				break
			}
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

func Reason(err error) Code {
	var code Code
	if errors.As(err, &code) {
		switch code {
		case Disabled, Unauthorized, RateLimited, QuotaExhausted, PointsExceeded, NoMatch, Timeout, Failed:
			return code
		}
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return Timeout
	}
	return Failed
}
