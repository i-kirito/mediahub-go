package plugins

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type stubFBZBidirectionalClient struct {
	stubFBZ0270Client
	accountInfo         map[string]any
	checkinOutcome      *HDHiveCheckinOutcome
	listSlotsErr        error
	updateSlotErr       error
	updateSlotCalls     atomic.Int32
	lastUpdatedSlotID   string
	lastUpdateReq       HDHiveFBZUpdateSlotRequest
	checkinAllResult    *HDHiveFBZCheckinAllOutcome
}

func (c *stubFBZBidirectionalClient) AccountInfo(_ context.Context) (map[string]any, error) {
	if c.accountInfo == nil {
		return map[string]any{"authorized": true, "source": "fbz"}, nil
	}
	cp := make(map[string]any, len(c.accountInfo))
	for k, v := range c.accountInfo {
		cp[k] = v
	}
	return cp, nil
}

func (c *stubFBZBidirectionalClient) Checkin(_ context.Context, accountID, mode string) (*HDHiveCheckinOutcome, error) {
	c.checkinCalls.Add(1)
	c.lastSlotID = accountID
	c.lastMode = mode
	if c.checkinOutcome != nil {
		cp := *c.checkinOutcome
		return &cp, nil
	}
	return &HDHiveCheckinOutcome{Success: true, PointsEarned: 10, Message: "签到成功"}, nil
}

func (c *stubFBZBidirectionalClient) ListFBZSlots(_ context.Context) ([]HDHiveFBZSlot, bool, error) {
	if c.listSlotsErr != nil {
		return nil, false, c.listSlotsErr
	}
	if !c.slotsSupported {
		return []HDHiveFBZSlot{}, false, nil
	}
	return append([]HDHiveFBZSlot(nil), c.slots...), true, nil
}

func (c *stubFBZBidirectionalClient) UpdateFBZSlot(_ context.Context, slotID string, req HDHiveFBZUpdateSlotRequest) ([]HDHiveFBZSlot, error) {
	c.updateSlotCalls.Add(1)
	c.lastUpdatedSlotID = slotID
	c.lastUpdateReq = req
	if c.updateSlotErr != nil {
		return nil, c.updateSlotErr
	}
	for i := range c.slots {
		if c.slots[i].ID == slotID {
			if req.AutoCheckinMode != nil {
				c.slots[i].AutoCheckinMode = *req.AutoCheckinMode
			}
			if req.NotifyCheckin != nil {
				c.slots[i].NotifyCheckin = *req.NotifyCheckin
			}
		}
	}
	return append([]HDHiveFBZSlot(nil), c.slots...), nil
}

func (c *stubFBZBidirectionalClient) CheckinAllFBZSlots(_ context.Context) (*HDHiveFBZCheckinAllOutcome, error) {
	c.checkinAllHits.Add(1)
	if c.checkinAllResult != nil {
		return c.checkinAllResult, nil
	}
	return &HDHiveFBZCheckinAllOutcome{
		CheckedCount: len(c.slots),
		Summary:      "全槽位签到完成",
		Items:        append([]HDHiveFBZSlot(nil), c.slots...),
	}, nil
}

func TestHDHiveFBZCheckinHistorySyncIdempotencyAndInference(t *testing.T) {
	ctx := context.Background()
	mgr := openTestDB(t)
	now := time.Date(2026, 12, 31, 1, 0, 0, 0, time.UTC)

	client := &stubFBZBidirectionalClient{}
	client.slotsSupported = true
	client.slots = []HDHiveFBZSlot{
		{
			ID:                 "uuid-primary-1111",
			Label:              "默认主号",
			IsPrimary:          true,
			Bound:              true,
			LastNickname:       "ikirito",
			AutoCheckinMode:    "gambler",
			CheckedInToday:     true,
			LastCheckinDate:    "2026-12-31",
			LastCheckinSummary: "赌狗签到获得 12 积分",
			LastCheckinAt:      "2026-12-31T00:05:00Z",
		},
		{
			ID:                 "uuid-alt-2222",
			Label:              "备用小号",
			IsPrimary:          false,
			Bound:              true,
			LastNickname:       "alt_user",
			AutoCheckinMode:    "normal",
			CheckedInToday:     true,
			LastCheckinDate:    "2026-12-31",
			LastCheckinSummary: "今日已签到，无需重复",
			LastCheckinAt:      "2026-12-31T00:10:00Z",
		},
		{
			ID:                 "uuid-alt-3333",
			Label:              "赌狗三号",
			IsPrimary:          false,
			Bound:              true,
			LastUsername:       "third_acc",
			AutoCheckinMode:    "gambler",
			CheckedInToday:     true,
			LastCheckinDate:    "2026-12-31",
			LastCheckinSummary: "赌狗失败 -5",
			LastCheckinAt:      "2026-12-31T00:15:00Z",
		},
		{
			ID:                 "uuid-unbound-4444",
			Label:              "未绑定槽位",
			Bound:              false,
			CheckedInToday:     true,
			LastCheckinDate:    "2026-12-31",
			LastCheckinSummary: "+99",
		},
		{
			ID:              "uuid-nodate-5555",
			Label:           "无日期槽位",
			Bound:           true,
			CheckedInToday:  true,
			LastCheckinDate: "",
		},
	}

	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		WithHDHiveClient(client),
		WithSecretKey([]byte("hdhive-sync-test-secret-key-32b")),
		WithClock(func() time.Time { return now }),
	)
	if err := svc.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SavePluginConfig(ctx, "hdhive", map[string]any{"account_source": "fbz", "dry_run": false}, "test"); err != nil {
		t.Fatal(err)
	}

	// First sync inserts 3 rows (skips unbound and missing date).
	inserted := svc.syncFBZSlotsCheckinHistory(ctx, client.slots)
	if inserted != 3 {
		t.Fatalf("expected 3 synced rows, got %d", inserted)
	}
	// Second sync is strictly idempotent (0 new rows).
	if again := svc.syncFBZSlotsCheckinHistory(ctx, client.slots); again != 0 {
		t.Fatalf("expected 0 duplicate rows on repeated sync, got %d", again)
	}

	rows, err := svc.listLocalHDHiveCheckinHistory(ctx, 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 3 {
		t.Fatalf("expected 3 persisted checkin rows, got %d: %+v", len(rows), rows)
	}
	byAcc := make(map[string]HDHiveCheckinRecord, len(rows))
	for _, r := range rows {
		byAcc[r.AccountID] = r
	}

	r1 := byAcc["uuid-primary-1111"]
	if r1.TriggerType != "fbz_sync" || r1.Mode != "gambler" || r1.Status != "success" || r1.PointsEarned != 12 || r1.PointsDelta != 12 || r1.CheckinDate != "2026-12-31" {
		t.Fatalf("unexpected primary synced record: %+v", r1)
	}
	r2 := byAcc["uuid-alt-2222"]
	if r2.TriggerType != "fbz_sync" || r2.Mode != "normal" || r2.Status != "already" || r2.PointsEarned != 0 {
		t.Fatalf("unexpected alt2 synced record: %+v", r2)
	}
	r3 := byAcc["uuid-alt-3333"]
	if r3.TriggerType != "fbz_sync" || r3.Mode != "gambler" || r3.Status != "success" || r3.PointsEarned != -5 || r3.PointsDelta != -5 {
		t.Fatalf("unexpected alt3 synced record: %+v", r3)
	}

	// Primary slot deduplication against an existing "primary" same-date row.
	if _, err := svc.store.addHDHiveCheckin(ctx, HDHiveCheckinRecord{
		AccountID:    "primary",
		CheckinDate:  "2027-01-01",
		TriggerType:  "manual",
		Mode:         "normal",
		PointsEarned: 8,
		Status:       "success",
		DryRun:       false,
		Message:      "手动签到成功",
		CreatedAt:    "2027-01-01T00:01:00.000000000Z",
	}); err != nil {
		t.Fatal(err)
	}
	primaryNextDay := []HDHiveFBZSlot{{
		ID:                 "uuid-primary-1111",
		Label:              "默认主号",
		IsPrimary:          true,
		Bound:              true,
		AutoCheckinMode:    "gambler",
		CheckedInToday:     true,
		LastCheckinDate:    "2027-01-01",
		LastCheckinSummary: "赌狗签到 +15",
		LastCheckinAt:      "2027-01-01T00:05:00Z",
	}}
	if ins := svc.syncFBZSlotsCheckinHistory(ctx, primaryNextDay); ins != 0 {
		t.Fatalf("expected primary slot to dedupe against existing account_id=primary row on same date, inserted=%d", ins)
	}

	// Verify date tokens inside summary do not produce bogus negative points.
	if got := parseFBZCheckinPoints("2026-12-31 08:05 签到成功"); got != 0 {
		t.Fatalf("expected 0 points for date-only summary, got %d", got)
	}
	if got := parseFBZCheckinPoints("2026-12-31 08:05 赌狗签到 +18"); got != 18 {
		t.Fatalf("expected 18 points, got %d", got)
	}
	if got := parseFBZCheckinPoints("扣除 7 积分"); got != -7 {
		t.Fatalf("expected -7 points, got %d", got)
	}
}

func TestHDHiveFBZCheckinAllSyncsHistoryImmediately(t *testing.T) {
	ctx := context.Background()
	mgr := openTestDB(t)
	client := &stubFBZBidirectionalClient{}
	client.slotsSupported = true
	client.checkinAllResult = &HDHiveFBZCheckinAllOutcome{
		CheckedCount: 2,
		Summary:      "2 个槽位签到完成",
		Items: []HDHiveFBZSlot{
			{
				ID:                 "slot-a",
				Label:              "主号",
				IsPrimary:          true,
				Bound:              true,
				AutoCheckinMode:    "gambler",
				CheckedInToday:     true,
				LastCheckinDate:    "2026-12-31",
				LastCheckinSummary: "赌狗签到 +20",
				LastCheckinAt:      "2026-12-31T00:20:00Z",
			},
			{
				ID:                 "slot-b",
				Label:              "副号",
				IsPrimary:          false,
				Bound:              true,
				AutoCheckinMode:    "normal",
				CheckedInToday:     true,
				LastCheckinDate:    "2026-12-31",
				LastCheckinSummary: "已经签到过啦",
				LastCheckinAt:      "2026-12-31T00:21:00Z",
			},
		},
	}

	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		WithHDHiveClient(client),
		WithSecretKey([]byte("hdhive-checkinall-secret-key-32b")),
	)
	if err := svc.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SavePluginConfig(ctx, "hdhive", map[string]any{"account_source": "fbz", "dry_run": false}, "test"); err != nil {
		t.Fatal(err)
	}

	r := svc.Routes()
	rec := doJSONReq(t, r, http.MethodPost, "/api/plugins/hdhive/fbz-slots/checkin-all", map[string]any{})
	if rec.Code != http.StatusOK {
		t.Fatalf("POST checkin-all failed: %d %s", rec.Code, rec.Body.String())
	}
	history, err := svc.listLocalHDHiveCheckinHistory(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(history) != 2 {
		t.Fatalf("expected CheckinAllFBZSlots to immediately persist 2 history rows, got %d: %+v", len(history), history)
	}
	for _, h := range history {
		if h.TriggerType != "fbz_sync" {
			t.Fatalf("expected trigger_type=fbz_sync, got %+v", h)
		}
	}
}

func TestHDHiveFBZDashboardEnrichmentAlignmentAndConfigMirroring(t *testing.T) {
	ctx := context.Background()
	mgr := openTestDB(t)
	client := &stubFBZBidirectionalClient{
		accountInfo: map[string]any{
			"authorized":       true,
			"source":           "fbz",
			"username":         "ikirito",
			"nickname":         "ikirito",
			"checked_in_today": false, // stale false from /account/me; primary slot has true
		},
	}
	client.slotsSupported = true
	client.slots = []HDHiveFBZSlot{
		{
			ID:                 "550e8400-e29b-41d4-a716-446655440000",
			Label:              "默认主号",
			IsPrimary:          true,
			Bound:              true,
			LastNickname:       "ikirito",
			LastUsername:       "ikirito_u",
			AutoCheckinMode:    "gambler",
			CheckinHour:        8,
			CheckinMinute:      5,
			NotifyCheckin:      true,
			CheckedInToday:     true,
			LastCheckinDate:    "2026-12-31",
			LastCheckinSummary: "赌狗签到 +16",
			LastCheckinAt:      "2026-12-31T00:05:00Z",
		},
		{
			ID:                 "660e8400-e29b-41d4-a716-446655441111",
			Label:              "小号二",
			IsPrimary:          false,
			Bound:              true,
			LastUsername:       "sub_two",
			AutoCheckinMode:    "normal",
			CheckedInToday:     true,
			LastCheckinDate:    "2026-12-31",
			LastCheckinSummary: "普通签到获得 5 积分",
			LastCheckinAt:      "2026-12-31T00:06:00Z",
		},
	}

	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		WithHDHiveClient(client),
		WithSecretKey([]byte("hdhive-dash-sync-secret-key-32bb")),
	)
	if err := svc.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	// Seed secret + custom setting to verify syncPrimaryFBZSlotConfigToLocal preserves them untouched.
	if _, err := svc.SavePluginConfig(ctx, "hdhive", map[string]any{
		"account_source":      "fbz",
		"dry_run":             false,
		"unlock_points_limit": 42,
		"direct_api_key":      "super-secret-api-key-1234",
	}, "test"); err != nil {
		t.Fatal(err)
	}

	// Also insert an existing "primary" checkin row on another date to verify "primary" enrichment.
	if _, err := svc.store.addHDHiveCheckin(ctx, HDHiveCheckinRecord{
		AccountID:    "primary",
		CheckinDate:  "2026-12-30",
		TriggerType:  "manual",
		Mode:         "gambler",
		PointsEarned: 9,
		Status:       "success",
		DryRun:       false,
		Message:      "手动签到",
		CreatedAt:    "2026-12-30T00:05:00.000000000Z",
	}); err != nil {
		t.Fatal(err)
	}

	r := svc.Routes()
	dashRec := doJSONReq(t, r, http.MethodGet, "/api/plugins/hdhive/dashboard", nil)
	if dashRec.Code != http.StatusOK {
		t.Fatalf("GET dashboard failed: %d %s", dashRec.Code, dashRec.Body.String())
	}
	var dash struct {
		CMSAccount map[string]any        `json:"cms_account"`
		Checkins   []HDHiveCheckinRecord `json:"checkins"`
		Settings   map[string]any        `json:"settings"`
	}
	if err := json.Unmarshal(dashRec.Body.Bytes(), &dash); err != nil {
		t.Fatal(err)
	}

	// 1. cms_account.checked_in_today aligned to true from primary FBZ slot.
	if checked, _ := dash.CMSAccount["checked_in_today"].(bool); !checked {
		t.Fatalf("expected cms_account.checked_in_today=true from primary slot, got %+v", dash.CMSAccount)
	}

	// 2. checkins enriched with human-readable account_name & nickname (no raw UUIDs).
	if len(dash.Checkins) != 3 {
		t.Fatalf("expected 3 checkins (2 synced + 1 manual), got %d: %+v", len(dash.Checkins), dash.Checkins)
	}
	byID := map[string]HDHiveCheckinRecord{}
	for _, c := range dash.Checkins {
		byID[c.AccountID] = c
	}
	if got := byID["550e8400-e29b-41d4-a716-446655440000"]; got.AccountName != "默认主号 (ikirito)" || got.Nickname != "ikirito" {
		t.Fatalf("expected primary UUID enriched as 默认主号 (ikirito), got %+v", got)
	}
	if got := byID["primary"]; got.AccountName != "默认主号 (ikirito)" || got.Nickname != "ikirito" {
		t.Fatalf("expected primary row enriched as 默认主号 (ikirito), got %+v", got)
	}
	if got := byID["660e8400-e29b-41d4-a716-446655441111"]; got.AccountName != "小号二 (sub_two)" || got.Nickname != "sub_two" {
		t.Fatalf("expected secondary UUID enriched as 小号二 (sub_two), got %+v", got)
	}

	// 3. syncPrimaryFBZSlotConfigToLocal mirrored auto_checkin / checkin_mode / notify_enabled without disturbing other keys or secrets.
	if dash.Settings["auto_checkin"] != true || dash.Settings["checkin_mode"] != "gambler" || dash.Settings["notify_enabled"] != true {
		t.Fatalf("expected synced settings in dashboard, got %+v", dash.Settings)
	}
	if dash.Settings["has_direct_api_key"] != true {
		t.Fatalf("expected encrypted secret preserved during local sync, got %+v", dash.Settings)
	}
	rawRow, err := svc.store.getRawConfig(ctx, "hdhive")
	if err != nil {
		t.Fatal(err)
	}
	if lim, ok := rawRow.Config["unlock_points_limit"].(float64); !ok || int(lim) != 42 {
		t.Fatalf("expected unlock_points_limit=42 preserved, got %#v", rawRow.Config["unlock_points_limit"])
	}
	encKey, _ := rawRow.Config["direct_api_key"].(string)
	if !strings.HasPrefix(encKey, "enc:v1:") {
		t.Fatalf("expected direct_api_key to remain encrypted, got %q", encKey)
	}

	// 4. Calling syncPrimaryFBZSlotConfigToLocal again with unchanged values writes nothing (returns false).
	if changed := svc.syncPrimaryFBZSlotConfigToLocal(ctx, client.slots); changed {
		t.Fatalf("expected syncPrimaryFBZSlotConfigToLocal to return false when values already match")
	}

	// 5. When primary slot switches to "off", auto_checkin becomes false while checkin_mode stays "gambler".
	client.slots[0].AutoCheckinMode = "off"
	if changed := svc.syncPrimaryFBZSlotConfigToLocal(ctx, client.slots); !changed {
		t.Fatalf("expected syncPrimaryFBZSlotConfigToLocal to update auto_checkin=false")
	}
	rawRow2, err := svc.store.getRawConfig(ctx, "hdhive")
	if err != nil {
		t.Fatal(err)
	}
	if rawRow2.Config["auto_checkin"] != false || rawRow2.Config["checkin_mode"] != "gambler" {
		t.Fatalf("expected auto_checkin=false and checkin_mode preserved as gambler, got %+v", rawRow2.Config)
	}
}

func TestHDHiveDefaultSlotCheckinModeAndAlreadyStatus(t *testing.T) {
	ctx := context.Background()
	mgr := openTestDB(t)
	client := &stubFBZBidirectionalClient{
		checkinOutcome: &HDHiveCheckinOutcome{
			Success:          true,
			AlreadyCheckedIn: true,
			PointsEarned:     0,
			Message:          "今日已签到",
		},
	}
	client.slotsSupported = true
	client.slots = []HDHiveFBZSlot{
		{
			ID:              "slot-primary",
			Label:           "主号",
			IsPrimary:       true,
			Bound:           true,
			AutoCheckinMode: "gambler",
		},
		{
			ID:              "slot-normal",
			Label:           "普通副号",
			IsPrimary:       false,
			Bound:           true,
			AutoCheckinMode: "normal",
		},
	}

	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		WithHDHiveClient(client),
		WithSecretKey([]byte("hdhive-mode-test-secret-key-32bb")),
	)
	if err := svc.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	// Local config has checkin_mode="normal", but FBZ primary slot is "gambler".
	if _, err := svc.SavePluginConfig(ctx, "hdhive", map[string]any{
		"account_source": "fbz",
		"dry_run":        false,
		"checkin_mode":   "normal",
	}, "test"); err != nil {
		t.Fatal(err)
	}

	// Empty mode + primary account resolves to primary FBZ slot's "gambler" mode and persists status="already".
	rec, err := svc.CheckinHDHive(ctx, HDHiveCheckinRequest{AccountID: "primary", Mode: ""})
	if err != nil {
		t.Fatalf("CheckinHDHive primary: %v", err)
	}
	if client.lastMode != "gambler" {
		t.Fatalf("expected resolved mode=gambler from primary FBZ slot, got %q", client.lastMode)
	}
	if rec.Mode != "gambler" || rec.Status != "already" {
		t.Fatalf("expected rec.Mode=gambler and rec.Status=already, got %+v", rec)
	}

	// Empty mode + specific slot resolves that slot's AutoCheckinMode ("normal").
	client.checkinOutcome = &HDHiveCheckinOutcome{Success: true, AlreadyCheckedIn: false, PointsEarned: 10, Message: "签到成功"}
	rec2, err := svc.CheckinHDHive(ctx, HDHiveCheckinRequest{AccountID: "slot-normal", Mode: ""})
	if err != nil {
		t.Fatalf("CheckinHDHive slot-normal: %v", err)
	}
	if client.lastMode != "normal" || rec2.Status != "success" {
		t.Fatalf("expected resolved mode=normal and status=success, got lastMode=%q rec=%+v", client.lastMode, rec2)
	}
}

func TestHDHiveReverseConfigSyncToFBZPrimarySlotAndNonFatalError(t *testing.T) {
	ctx := context.Background()
	mgr := openTestDB(t)
	client := &stubFBZBidirectionalClient{}
	client.slotsSupported = true
	client.slots = []HDHiveFBZSlot{
		{
			ID:              "slot-primary",
			Label:           "默认主号",
			IsPrimary:       true,
			Bound:           true,
			AutoCheckinMode: "off",
			NotifyCheckin:   true,
		},
	}

	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		WithHDHiveClient(client),
		WithSecretKey([]byte("hdhive-reverse-sync-secret-32bbb")),
	)
	if err := svc.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}

	// 1. Saving unrelated config does NOT call UpdateFBZSlot.
	if _, err := svc.SavePluginConfig(ctx, "hdhive", map[string]any{
		"account_source":      "fbz",
		"unlock_points_limit": 30,
	}, "admin"); err != nil {
		t.Fatal(err)
	}
	if client.updateSlotCalls.Load() != 0 {
		t.Fatalf("expected 0 UpdateFBZSlot calls for unrelated config change, got %d", client.updateSlotCalls.Load())
	}

	// 2. Explicitly enabling auto_checkin + gambler + notify_enabled=false pushes to primary FBZ slot.
	if _, err := svc.SavePluginConfig(ctx, "hdhive", map[string]any{
		"auto_checkin":   true,
		"checkin_mode":   "gambler",
		"notify_enabled": false,
	}, "admin"); err != nil {
		t.Fatal(err)
	}
	if client.updateSlotCalls.Load() != 1 || client.lastUpdatedSlotID != "slot-primary" {
		t.Fatalf("expected 1 UpdateFBZSlot call on slot-primary, got calls=%d slot=%q", client.updateSlotCalls.Load(), client.lastUpdatedSlotID)
	}
	if client.lastUpdateReq.AutoCheckinMode == nil || *client.lastUpdateReq.AutoCheckinMode != "gambler" {
		t.Fatalf("expected autoCheckinMode=gambler, got %+v", client.lastUpdateReq.AutoCheckinMode)
	}
	if client.lastUpdateReq.NotifyCheckin == nil || *client.lastUpdateReq.NotifyCheckin != false {
		t.Fatalf("expected notifyCheckin=false, got %+v", client.lastUpdateReq.NotifyCheckin)
	}

	// 3. Turning off auto_checkin pushes autoCheckinMode="off".
	if _, err := svc.SavePluginConfig(ctx, "hdhive", map[string]any{
		"auto_checkin": false,
	}, "admin"); err != nil {
		t.Fatal(err)
	}
	if client.updateSlotCalls.Load() != 2 || client.lastUpdateReq.AutoCheckinMode == nil || *client.lastUpdateReq.AutoCheckinMode != "off" {
		t.Fatalf("expected autoCheckinMode=off push, calls=%d req=%+v", client.updateSlotCalls.Load(), client.lastUpdateReq)
	}

	// 4. FBZ error during reverse sync logs warning and does NOT fail local SavePluginConfig.
	client.updateSlotErr = errors.New("fbz upstream unreachable")
	view, err := svc.SavePluginConfig(ctx, "hdhive", map[string]any{
		"auto_checkin": true,
		"checkin_mode": "normal",
	}, "admin")
	if err != nil {
		t.Fatalf("expected SavePluginConfig to succeed despite FBZ error, got err=%v", err)
	}
	if view.Config["auto_checkin"] != true || view.Config["checkin_mode"] != "normal" {
		t.Fatalf("expected local config saved even when FBZ failed, got %+v", view.Config)
	}
	logs, err := svc.ListPluginLogs(ctx, "hdhive", "warn", 10)
	if err != nil || len(logs) == 0 {
		t.Fatalf("expected warning log recorded when FBZ reverse sync failed, logs=%+v err=%v", logs, err)
	}
}

func TestHDHiveBackgroundFBZPeriodicSync(t *testing.T) {
	ctx := context.Background()
	mgr := openTestDB(t)
	client := &stubFBZBidirectionalClient{}
	client.slotsSupported = true
	client.slots = []HDHiveFBZSlot{
		{
			ID:                 "slot-bg-1",
			Label:              "后台主号",
			IsPrimary:          true,
			Bound:              true,
			AutoCheckinMode:    "gambler",
			NotifyCheckin:      true,
			CheckedInToday:     true,
			LastCheckinDate:    "2026-12-31",
			LastCheckinSummary: "赌狗签到 +14",
			LastCheckinAt:      "2026-12-31T00:08:00Z",
		},
	}

	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		WithHDHiveClient(client),
		WithSecretKey([]byte("hdhive-bg-sync-secret-key-32bbbb")),
	)
	if err := svc.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SavePluginConfig(ctx, "hdhive", map[string]any{"account_source": "fbz"}, "test"); err != nil {
		t.Fatal(err)
	}

	// Simulate periodic tick.
	svc.syncFBZCheckinState(ctx)
	history, err := svc.listLocalHDHiveCheckinHistory(ctx, 10)
	if err != nil || len(history) != 1 || history[0].TriggerType != "fbz_sync" || history[0].PointsEarned != 14 {
		t.Fatalf("expected background sync to mirror checkin history, got %+v err=%v", history, err)
	}
	// Error during tick must not panic or stop future ticks.
	client.listSlotsErr = errors.New("temporary network error")
	svc.syncFBZCheckinState(ctx)
}
