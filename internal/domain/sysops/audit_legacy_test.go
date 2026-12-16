package sysops

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
)

func TestAuditMergesLegacyTableAndTelemetryShape(t *testing.T) {
	svc, _, _ := setupCompatTestService(t, false)
	ctx := context.Background()
	if _, err := svc.store.mhWriter.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS audit_logs (
		id INTEGER PRIMARY KEY AUTOINCREMENT, timestamp REAL NOT NULL, datetime TEXT NOT NULL,
		user_id TEXT, user_name TEXT, action TEXT NOT NULL, resource_type TEXT, resource_id TEXT,
		ip_address TEXT, user_agent TEXT, details TEXT, status TEXT DEFAULT 'success',
		created_at DATETIME DEFAULT CURRENT_TIMESTAMP)`); err != nil {
		t.Fatalf("create legacy audit_logs: %v", err)
	}
	now := svc.nowFn().UTC()
	ts := float64(now.Add(-2*3600*1e9).UnixNano()) / 1e9
	if _, err := svc.store.mhWriter.ExecContext(ctx, `
		INSERT INTO audit_logs (timestamp, datetime, user_id, user_name, action, resource_type, resource_id, ip_address, user_agent, details, status, created_at)
		VALUES (?, ?, 'u1', 'alice', 'login', '', '', '10.0.0.1', 'UA', '{"auth_type":"emby"}', 'success', ?)`,
		ts, now.Add(-2*3600e9).Format("2006-01-02 15:04:05"), now.Add(-2*3600e9).Format("2006-01-02 15:04:05")); err != nil {
		t.Fatalf("seed legacy audit success: %v", err)
	}
	if _, err := svc.store.mhWriter.ExecContext(ctx, `
		INSERT INTO audit_logs (timestamp, datetime, user_id, user_name, action, resource_type, resource_id, ip_address, user_agent, details, status, created_at)
		VALUES (?, ?, 'u2', 'bob', 'login_failed', 'session', 's1', '10.0.0.2', 'UA', '{"reason":"bad_password"}', 'failed', ?)`,
		ts+60, now.Add(-1*3600e9).Format("2006-01-02 15:04:05"), now.Add(-3600e9).Format("2006-01-02 15:04:05")); err != nil {
		t.Fatalf("seed legacy audit failed: %v", err)
	}
	if err := svc.RecordAudit(ctx, AuditEntry{
		UserID: "u3", UserName: "carol", Action: "config_update", ResourceType: "settings", Status: "success",
		DetailsMap: map[string]any{"key": "welcome_message"},
	}); err != nil {
		t.Fatalf("RecordAudit: %v", err)
	}

	h := svc.Routes()

	// Logs: legacy + telemetry merged, details decoded to object, user_id/action/days filters.
	rr := doReq(t, h, http.MethodGet, "/api/audit/logs?days=7&limit=50&offset=0", nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("audit/logs status=%d body=%s", rr.Code, rr.Body.String())
	}
	var list struct {
		Status string           `json:"status"`
		Data   []map[string]any `json:"data"`
		Total  int              `json:"total"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &list); err != nil {
		t.Fatalf("decode audit logs: %v", err)
	}
	if list.Status != "success" || list.Total != 3 || len(list.Data) != 3 {
		t.Fatalf("expected 3 merged audit logs, got %s", rr.Body.String())
	}
	byAction := make(map[string]map[string]any)
	for _, row := range list.Data {
		byAction[row["action"].(string)] = row
	}
	login := byAction["login"]
	if login == nil || login["user_name"] != "alice" || login["ip_address"] != "10.0.0.1" {
		t.Fatalf("missing legacy login row: %v", list.Data)
	}
	details, ok := login["details"].(map[string]any)
	if !ok || details["auth_type"] != "emby" {
		t.Fatalf("legacy details should be decoded object, got %#v", login["details"])
	}
	if byAction["login_failed"]["status"] != "failed" {
		t.Fatalf("expected failed legacy row: %v", byAction["login_failed"])
	}

	rr = doReq(t, h, http.MethodGet, "/api/audit/logs?days=7&action=login_failed", nil)
	if err := json.Unmarshal(rr.Body.Bytes(), &list); err != nil {
		t.Fatalf("decode filtered logs: %v", err)
	}
	if list.Total != 1 || len(list.Data) != 1 || list.Data[0]["user_id"] != "u2" {
		t.Fatalf("action filter failed: %s", rr.Body.String())
	}
	rr = doReq(t, h, http.MethodGet, "/api/audit/logs?days=7&user_id=alice", nil)
	if err := json.Unmarshal(rr.Body.Bytes(), &list); err != nil {
		t.Fatalf("decode user logs: %v", err)
	}
	if list.Total != 1 || len(list.Data) != 1 || list.Data[0]["action"] != "login" {
		t.Fatalf("user_id filter failed: %s", rr.Body.String())
	}

	// Stats: aggregated across both stores in the requested range.
	rr = doReq(t, h, http.MethodGet, "/api/audit/stats?days=7", nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("audit/stats status=%d body=%s", rr.Code, rr.Body.String())
	}
	var stats struct {
		Status string `json:"status"`
		Data   struct {
			Total       int              `json:"total"`
			FailedCount int              `json:"failed_count"`
			Failed      []map[string]any `json:"failed"`
			ByAction    []map[string]any `json:"by_action"`
			ByStatus    []map[string]any `json:"by_status"`
			TopUsers    []map[string]any `json:"top_users"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &stats); err != nil {
		t.Fatalf("decode audit stats: %v", err)
	}
	if stats.Status != "success" || stats.Data.Total != 3 || stats.Data.FailedCount != 1 || len(stats.Data.Failed) != 1 || len(stats.Data.ByAction) == 0 || len(stats.Data.ByStatus) == 0 || len(stats.Data.TopUsers) == 0 {
		t.Fatalf("unexpected audit stats: %s", rr.Body.String())
	}

	// Actions include dynamically discovered legacy actions.
	rr = doReq(t, h, http.MethodGet, "/api/audit/actions", nil)
	var actions struct {
		Status string            `json:"status"`
		Data   map[string]string `json:"data"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &actions); err != nil {
		t.Fatalf("decode audit actions: %v", err)
	}
	if actions.Status != "success" || actions.Data["login"] == "" || actions.Data["login_failed"] == "" || actions.Data["config_update"] == "" {
		t.Fatalf("unexpected audit actions: %s", rr.Body.String())
	}
}
