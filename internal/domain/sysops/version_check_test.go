package sysops

import "testing"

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
