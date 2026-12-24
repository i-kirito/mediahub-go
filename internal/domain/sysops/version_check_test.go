package sysops

import (
	"context"
	"testing"
	"time"
)

func TestCompareVersionLabels(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"v2.0.3", "v2.0.2", 1},
		{"v2.0.2", "v2.0.3", -1},
		{"v2.0.3", "v2.0.3", 0},
		{"v2.0.10", "v2.0.9", 1},
		{"2.1", "2.0.9", 1},
	}
	for _, c := range cases {
		if got := compareVersionLabels(c.a, c.b); got != c.want {
			t.Fatalf("compareVersionLabels(%q,%q)=%d want %d", c.a, c.b, got, c.want)
		}
	}
}

func TestNormalizeVersionLabel(t *testing.T) {
	if got := normalizeVersionLabel("2.0.3"); got != "v2.0.3" {
		t.Fatalf("expected v2.0.3, got %q", got)
	}
	if got := normalizeVersionLabel("v2.0.3"); got != "v2.0.3" {
		t.Fatalf("expected v2.0.3, got %q", got)
	}
}

func TestSystemVersionCheckCacheUsesInjectedClock(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	svc := NewService(WithClock(func() time.Time { return now }))
	svc.updateCheckResult = map[string]any{
		"status":         "success",
		"latest_version": "v2.1.7",
	}
	svc.updateCheckAt = now

	// Advance injected clock within TTL -> cache hit even though real wall clock is far from 2026-06-01.
	now = now.Add(updateCheckCacheTTL - time.Minute)
	got, err := svc.SystemVersionCheck(context.Background(), false)
	if err != nil {
		t.Fatalf("expected cached result within injected TTL, got err=%v", err)
	}
	if got["cached"] != true || got["latest_version"] != "v2.1.7" {
		t.Fatalf("unexpected cached payload: %+v", got)
	}
}
