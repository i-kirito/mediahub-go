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
}
