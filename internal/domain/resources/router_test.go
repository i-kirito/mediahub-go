package resources

import (
	"context"
	"errors"
	"reflect"
	"testing"
)

func TestMultiSourceRouterOrdersAndFallback(t *testing.T) {
	for _, test := range []struct {
		order     string
		first     Code
		attempted []string
		match     string
	}{
		{"aiying_then_hdhive", "", []string{Aiying}, Aiying},
		{"hdhive_then_aiying", "", []string{HDHive}, HDHive},
		{"aiying_only", QuotaExhausted, []string{Aiying}, ""},
		{"hdhive_only", NoMatch, []string{HDHive}, ""},
		{"aiying_then_hdhive", QuotaExhausted, []string{Aiying, HDHive}, HDHive},
		{"aiying_then_hdhive", RateLimited, []string{Aiying, HDHive}, HDHive},
		{"aiying_then_hdhive", Disabled, []string{Aiying, HDHive}, HDHive},
		{"aiying_then_hdhive", Unauthorized, []string{Aiying, HDHive}, HDHive},
		{"aiying_then_hdhive", Timeout, []string{Aiying, HDHive}, HDHive},
		{"hdhive_then_aiying", NoMatch, []string{HDHive, Aiying}, Aiying},
		{"hdhive_then_aiying", PointsExceeded, []string{HDHive, Aiying}, Aiying},
		{"hdhive_then_aiying", Failed, []string{HDHive, Aiying}, Aiying},
	} {
		t.Run(test.order+"/"+string(test.first), func(t *testing.T) {
			var got []string
			search := func(name string) Searcher {
				return func(context.Context, Query) ([]map[string]any, error) {
					got = append(got, name)
					if len(got) == 1 && test.first != "" {
						switch test.first {
						case NoMatch:
							return nil, nil
						case Timeout:
							return nil, context.DeadlineExceeded
						case Failed:
							return nil, errors.New("some internal credential")
						default:
							return nil, test.first
						}
					}
					return []map[string]any{{"title": "Match"}}, nil
				}
			}
			r := MultiSourceRouter{Order: func(context.Context) string { return test.order }, Aiying: search(Aiying), HDHive: search(HDHive)}
			out := r.Search(context.Background(), Query{Title: "Match"})
			if !reflect.DeepEqual(out.AttemptedProviders, test.attempted) || !reflect.DeepEqual(got, test.attempted) ||
				out.MatchedProvider != test.match || out.FallbackUsed != (len(test.attempted) > 1) {
				t.Fatalf("got %+v called %v", out, got)
			}
			if out.FallbackUsed && out.FallbackReason != test.first {
				t.Fatalf("fallback reason=%s", out.FallbackReason)
			}
			if test.match != "" && (len(out.Items) != 1 || out.Items[0]["provider"] != test.match ||
				out.Items[0]["fallback_used"] != out.FallbackUsed) {
				t.Fatalf("wrong result %#v", out.Items)
			}
		})
	}
}

func TestMultiSourceRouterSearchAllConcurrent(t *testing.T) {
	r := MultiSourceRouter{
		HDHive: func(context.Context, Query) ([]map[string]any, error) {
			return []map[string]any{{"slug": "hd1", "title": "HD Item"}}, nil
		},
		Aiying: func(context.Context, Query) ([]map[string]any, error) {
			return nil, Disabled
		},
		HHKan: func(context.Context, Query) ([]map[string]any, error) {
			return []map[string]any{{"slug": "hhkan:1:0", "title": "HH Item"}}, nil
		},
		TG: func(context.Context, Query) ([]map[string]any, error) {
			return []map[string]any{{"slug": "tg:abc", "title": "TG Item"}}, nil
		},
	}
	out := r.SearchAll(context.Background(), Query{Title: "Dune", Mode: "all", Limit: 10})
	wantOrder := []string{HDHive, Aiying, HHKan, TGMonitor}
	if !reflect.DeepEqual(out.AttemptedProviders, wantOrder) {
		t.Fatalf("attempted=%v want %v", out.AttemptedProviders, wantOrder)
	}
	if len(out.Items) != 3 {
		t.Fatalf("expected 3 merged items, got %d (%+v)", len(out.Items), out.Items)
	}
	if out.Items[0]["provider"] != HDHive || out.Items[1]["provider"] != HHKan || out.Items[2]["provider"] != TGMonitor {
		t.Fatalf("unexpected provider order: %+v", out.Items)
	}
	if out.ProviderCounts[HDHive] != 1 || out.ProviderCounts[Aiying] != 0 || out.ProviderCounts[HHKan] != 1 || out.ProviderCounts[TGMonitor] != 1 {
		t.Fatalf("unexpected provider counts: %+v", out.ProviderCounts)
	}
	if out.Reasons[Aiying] != Disabled {
		t.Fatalf("expected aiying disabled reason, got %+v", out.Reasons)
	}
	wantLabels := DefaultProviderLabels()
	if !reflect.DeepEqual(out.ProviderLabels, wantLabels) {
		t.Fatalf("provider_labels=%+v want %+v", out.ProviderLabels, wantLabels)
	}
	if out.Items[0]["provider_label"] != "影巢" || out.Items[1]["provider_label"] != "好好看" || out.Items[2]["provider_label"] != "TG" {
		t.Fatalf("expected provider_label on default SearchAll items: %+v", out.Items)
	}
}

func TestMultiSourceRouterDynamicSearchAllDelegation(t *testing.T) {
	called := false
	r := MultiSourceRouter{
		HDHive: func(context.Context, Query) ([]map[string]any, error) {
			t.Fatal("legacy HDHive must not be called when DynamicSearchAll is set")
			return nil, nil
		},
		DynamicSearchAll: func(_ context.Context, q Query) Result {
			called = true
			return Result{
				Items:              []map[string]any{{"provider": "sidhub", "provider_label": "SidHub", "title": q.Title}},
				MatchedProvider:    "sidhub",
				AttemptedProviders: []string{"sidhub", "mikan"},
				ProviderLabels:     map[string]string{"sidhub": "SidHub", "mikan": "蜜柑计划"},
				ProviderCounts:     map[string]int{"sidhub": 1, "mikan": 0},
				Reasons:            map[string]Code{"mikan": NoMatch},
			}
		},
	}
	out := r.SearchAll(context.Background(), Query{Title: "Frieren", Mode: "all"})
	if !called {
		t.Fatal("expected DynamicSearchAll to be called")
	}
	if !reflect.DeepEqual(out.AttemptedProviders, []string{"sidhub", "mikan"}) {
		t.Fatalf("unexpected attempted=%v", out.AttemptedProviders)
	}
	if out.ProviderLabels["sidhub"] != "SidHub" || out.ProviderLabels["mikan"] != "蜜柑计划" {
		t.Fatalf("unexpected provider_labels=%+v", out.ProviderLabels)
	}
	if out.MatchedProvider != "sidhub" || len(out.Items) != 1 {
		t.Fatalf("unexpected result=%+v", out)
	}
}

func TestHDHiveInsufficientPointsAndFreeCandidateClassification(t *testing.T) {
	if Reason(ErrHDHiveInsufficientPoints) != InsufficientPoints || InsufficientPoints.IsThrottle() {
		t.Fatalf("Reason=%s IsThrottle=%t", Reason(ErrHDHiveInsufficientPoints), InsufficientPoints.IsThrottle())
	}
	if !IsInsufficientPointsError(ErrHDHiveInsufficientPoints) || !IsInsufficientPointsError(InsufficientPoints) {
		t.Fatal("sentinel insufficient-points errors were not recognized")
	}
	for _, positive := range []string{"INSUFFICIENT_POINTS", "insufficient points", "影巢积分不足", "账户余额不足", "HTTP 402", "status 402"} {
		if !IsInsufficientPointsText(positive) {
			t.Fatalf("expected insufficient points match for %q", positive)
		}
	}
	for _, negative := range []string{"", "ok", "已提交 115_share 转存（消耗 4 积分）", "slug402abc"} {
		if IsInsufficientPointsText(negative) {
			t.Fatalf("unexpected insufficient points match for %q", negative)
		}
	}
	if !IsInsufficientPointsValue(map[string]any{"data": map[string]any{"raw_result": []any{map[string]any{"code": "INSUFFICIENT_POINTS"}}}}) {
		t.Fatal("nested JSON INSUFFICIENT_POINTS was not recognized")
	}
	if IsInsufficientPointsValue(map[string]any{"title": "积分不足", "description": "INSUFFICIENT_POINTS", "data": map[string]any{"target_folder": "余额不足"}}) {
		t.Fatal("unrelated title/description/folder fields must not trigger insufficient points")
	}
	for _, tc := range []struct {
		name string
		row  map[string]any
		want bool
	}{
		{"confirmed free 0pt", map[string]any{"unlock_points": 0, "unlock_points_known": true}, true},
		{"explicit 0pt", map[string]any{"points": float64(0)}, true},
		{"direct 115 share", map[string]any{"share_url": "https://115.com/s/abcdef", "points": 10}, true},
		{"unverified is_unlocked without direct 115 link", map[string]any{"is_unlocked": true, "unlock_points": 5}, false},
		{"paid", map[string]any{"unlock_points": 4, "unlock_points_known": true}, false},
		{"contradictory points keys", map[string]any{"unlock_points": 0, "points": 5}, false},
		{"unknown flag false", map[string]any{"unlock_points": 0, "unlock_points_known": false}, false},
		{"missing points", map[string]any{"slug": "abc"}, false},
		{"nil points", map[string]any{"points": nil}, false},
		{"fractional points", map[string]any{"points": 0.5}, false},
		{"fractional string points", map[string]any{"unlock_points": "0.5"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := HDHiveCandidateFreeOrDirect(tc.row); got != tc.want {
				t.Fatalf("HDHiveCandidateFreeOrDirect(%+v) = %t, want %t", tc.row, got, tc.want)
			}
		})
	}
}
