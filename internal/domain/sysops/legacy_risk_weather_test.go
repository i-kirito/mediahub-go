package sysops

import (
	"context"
	"errors"
	"net/http"
	"testing"
)

func TestRiskLegacyLogsAndSummaryShape(t *testing.T) {
	svc, _, _ := setupCompatTestService(t, false)
	ctx := context.Background()
	if _, err := svc.store.mhWriter.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS risk_logs (
		id INTEGER PRIMARY KEY AUTOINCREMENT, user_id TEXT, username TEXT, action TEXT,
		reason TEXT, created_at DATETIME DEFAULT CURRENT_TIMESTAMP)`); err != nil {
		t.Fatalf("create risk_logs: %v", err)
	}
	_, _ = svc.store.mhWriter.ExecContext(ctx, `DELETE FROM risk_logs`)
	_, _ = svc.store.mhWriter.ExecContext(ctx, `DELETE FROM risk_events`)
	_, _ = svc.store.mhWriter.ExecContext(ctx, `DELETE FROM users_meta`)
	if _, err := svc.store.mhWriter.ExecContext(ctx, `
		INSERT INTO risk_logs (user_id, username, action, reason, created_at) VALUES
		('u1', 'alice', 'warn', 'too many devices', datetime('now', '-2 hours')),
		('u1', 'alice', 'kick', 'manual kick', datetime('now', '-1 hours')),
		('u2', 'bob', 'ban', 'shared account', datetime('now', '-30 minutes')),
		('u2', 'bob', 'kick', 'old kick', '2026-01-01 00:00:00')`); err != nil {
		t.Fatalf("seed risk_logs: %v", err)
	}
	_, _ = svc.store.mhWriter.ExecContext(ctx, `INSERT INTO users_meta (user_id, is_vip, points) VALUES ('u1', 1, 10), ('u2', 1, 0)`)

	h := svc.Routes()

	rr := doReq(t, h, http.MethodGet, "/api/risk/logs", nil)
	m := assertStatusSuccess(t, rr, "risk-legacy-logs")
	rows := m["data"].([]any)
	if len(rows) != 4 {
		t.Fatalf("expected 4 legacy risk logs, got %d: %v", len(rows), rows)
	}
	first := rows[0].(map[string]any)
	if first["username"] != "bob" || first["action"] != "ban" || first["reason"] != "shared account" || first["created_at"] == "" {
		t.Fatalf("unexpected legacy risk log row: %v", first)
	}
	foundKick := false
	for _, raw := range rows {
		row := raw.(map[string]any)
		if row["username"] == "alice" && row["action"] == "kick" {
			foundKick = true
		}
	}
	if !foundKick {
		t.Fatalf("expected legacy kick row for alice, got %v", rows)
	}

	rr = doReq(t, h, http.MethodGet, "/api/risk/summary", nil)
	m = assertStatusSuccess(t, rr, "risk-legacy-summary")
	today := m["today_stats"].(map[string]any)
	if int(today["warn"].(float64)) != 1 || int(today["kick"].(float64)) != 1 || int(today["ban"].(float64)) != 1 {
		t.Fatalf("unexpected today_stats: %v", today)
	}
	if int(m["vip_count"].(float64)) != 2 {
		t.Fatalf("expected vip_count=2, got %v", m["vip_count"])
	}
	if int(m["global_limit"].(float64)) != 2 {
		t.Fatalf("expected global_limit=2, got %v", m["global_limit"])
	}
	offenders := m["top_offenders"].([]any)
	if len(offenders) != 2 {
		t.Fatalf("expected 2 top offenders, got %v", offenders)
	}
	top := offenders[0].(map[string]any)
	if top["username"] != "alice" && top["username"] != "bob" {
		t.Fatalf("unexpected top offender: %v", top)
	}
	if int(top["total_violations"].(float64)) != 2 {
		t.Fatalf("expected total_violations=2, got %v", top)
	}
}

func TestWeatherLegacyNestedShapeAndFallback(t *testing.T) {
	svc, _, _ := setupCompatTestService(t, false)
	calls := 0
	svc.weatherFetcher = func(_ context.Context, city string) (map[string]any, error) {
		calls++
		return map[string]any{
			"city": city,
			"current_condition": []any{map[string]any{
				"temp_C":      "-3",
				"humidity":    "41",
				"weatherDesc": []any{map[string]any{"value": "Sunny"}},
				"lang_zh":     []any{map[string]any{"value": "晴"}},
			}},
			"forecast": []any{
				map[string]any{"date": "2026-12-15", "desc": "晴", "max": "2", "min": "-5"},
				map[string]any{"date": "2026-12-16", "desc": "多云", "max": "1", "min": "-6"},
			},
		}, nil
	}
	h := svc.Routes()

	rr := doReq(t, h, http.MethodGet, "/api/system/weather?city=testcity", nil)
	m := assertStatusSuccess(t, rr, "weather-root")
	if m["success"] != true {
		t.Fatalf("expected success=true: %v", m)
	}
	data := m["data"].(map[string]any)
	cc := data["current_condition"].([]any)[0].(map[string]any)
	if cc["temp_C"] != "-3" || cc["humidity"] != "41" {
		t.Fatalf("unexpected current_condition: %v", cc)
	}
	if len(cc["lang_zh"].([]any)) == 0 || len(cc["weatherDesc"].([]any)) == 0 {
		t.Fatalf("missing nested weather description: %v", cc)
	}
	if len(data["forecast"].([]any)) != 2 {
		t.Fatalf("unexpected forecast: %v", data["forecast"])
	}
	if data["temperature"].(float64) != -3 || data["city"] != "testcity" {
		t.Fatalf("flat compatibility fields mismatch: %v", data)
	}
	if calls != 1 {
		t.Fatalf("expected 1 fetch call, got %d", calls)
	}

	// Cached shaped payload returned without refetch.
	rr = doReq(t, h, http.MethodGet, "/api/system/weather?city=testcity", nil)
	_ = assertStatusSuccess(t, rr, "weather-cached")
	if calls != 1 {
		t.Fatalf("expected cached weather without refetch, got %d calls", calls)
	}

	// Refresh forces fetch and keeps legacy shape.
	rr = doReq(t, h, http.MethodPost, "/api/system/weather/refresh?city=testcity", nil)
	m = assertStatusSuccess(t, rr, "weather-refresh")
	if m["refreshed"] != true || calls != 2 {
		t.Fatalf("expected refresh fetch, refreshed=%v calls=%d", m["refreshed"], calls)
	}
	data = m["data"].(map[string]any)
	if len(data["current_condition"].([]any)) != 1 || len(data["forecast"].([]any)) != 2 {
		t.Fatalf("refresh missing nested shape: %v", data)
	}

	// Provider failure still returns a usable nested shape instead of breaking widgets.js.
	svc.weatherFetcher = func(_ context.Context, _ string) (map[string]any, error) {
		return nil, errors.New("upstream down")
	}
	rr = doReq(t, h, http.MethodPost, "/api/system/weather/refresh?city=fallbackcity", nil)
	m = assertStatusSuccess(t, rr, "weather-fallback")
	data = m["data"].(map[string]any)
	if len(data["current_condition"].([]any)) == 0 {
		t.Fatalf("fallback current_condition missing: %v", data)
	}
	if _, ok := data["forecast"].([]any); !ok {
		t.Fatalf("fallback forecast missing: %v", data)
	}
}
