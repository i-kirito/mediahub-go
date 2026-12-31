package plugins

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

type stubFBZ0270Client struct {
	fakeHDHive
	slotsSupported bool
	slots          []HDHiveFBZSlot
	checkinAllHits atomic.Int32
	routing        HDHiveFBZStorageRouting
	accounts       []HDHiveFBZStorageAccount
	dirs           []HDHiveFBZCloudDir
	preview        HDHivePreviewFilesOutcome
	lastSlotID     string
	lastMode       string
}

func (c *stubFBZ0270Client) Checkin(_ context.Context, accountID, mode string) (*HDHiveCheckinOutcome, error) {
	c.checkinCalls.Add(1)
	c.lastSlotID = accountID
	c.lastMode = mode
	return &HDHiveCheckinOutcome{Success: true, PointsEarned: 11, Message: "slot checkin ok"}, nil
}

func (c *stubFBZ0270Client) ListFBZSlots(_ context.Context) ([]HDHiveFBZSlot, bool, error) {
	if !c.slotsSupported {
		return []HDHiveFBZSlot{}, false, nil
	}
	return append([]HDHiveFBZSlot(nil), c.slots...), true, nil
}

func (c *stubFBZ0270Client) CreateFBZSlot(_ context.Context, req HDHiveFBZCreateSlotRequest) (*HDHiveFBZSlot, []HDHiveFBZSlot, error) {
	item := HDHiveFBZSlot{ID: "slot-new", Label: req.Label, AutoCheckinMode: req.AutoCheckinMode, NotifyCheckin: req.NotifyCheckin != nil && *req.NotifyCheckin}
	c.slots = append(c.slots, item)
	return &item, append([]HDHiveFBZSlot(nil), c.slots...), nil
}

func (c *stubFBZ0270Client) UpdateFBZSlot(_ context.Context, slotID string, req HDHiveFBZUpdateSlotRequest) ([]HDHiveFBZSlot, error) {
	for i := range c.slots {
		if c.slots[i].ID == slotID {
			if req.AutoCheckinMode != nil {
				c.slots[i].AutoCheckinMode = *req.AutoCheckinMode
			}
			if req.IsPrimary != nil {
				c.slots[i].IsPrimary = *req.IsPrimary
			}
			if req.CheckinHour != nil {
				c.slots[i].CheckinHour = *req.CheckinHour
			}
			if req.CheckinMinute != nil {
				c.slots[i].CheckinMinute = *req.CheckinMinute
			}
		}
	}
	return append([]HDHiveFBZSlot(nil), c.slots...), nil
}

func (c *stubFBZ0270Client) DeleteFBZSlot(_ context.Context, slotID string) ([]HDHiveFBZSlot, error) {
	out := make([]HDHiveFBZSlot, 0, len(c.slots))
	for _, s := range c.slots {
		if s.ID != slotID {
			out = append(out, s)
		}
	}
	c.slots = out
	return out, nil
}

func (c *stubFBZ0270Client) CheckinAllFBZSlots(_ context.Context) (*HDHiveFBZCheckinAllOutcome, error) {
	c.checkinAllHits.Add(1)
	return &HDHiveFBZCheckinAllOutcome{CheckedCount: len(c.slots), Summary: "全部槽位签到完成", Items: c.slots}, nil
}

func (c *stubFBZ0270Client) StartFBZSlotAuth(_ context.Context, _ string) (*HDHiveFBZAuthStartOutcome, error) {
	return &HDHiveFBZAuthStartOutcome{SessionID: "sess-0270", AuthorizeURL: "https://re0.me/oauth?s=1", Status: "pending"}, nil
}

func (c *stubFBZ0270Client) PollFBZSlotAuth(_ context.Context, _, _ string) (*HDHiveFBZAuthPollOutcome, error) {
	return &HDHiveFBZAuthPollOutcome{Status: "authorized", Completed: true, Bound: true, Connected: true, Message: "绑定成功"}, nil
}

func (c *stubFBZ0270Client) RevokeFBZSlotAuth(_ context.Context, _ string) error {
	return nil
}

func (c *stubFBZ0270Client) GetFBZStorageRouting(_ context.Context) (*HDHiveFBZStorageRouting, error) {
	cp := c.routing
	return &cp, nil
}

func (c *stubFBZ0270Client) UpdateFBZStorageRouting(_ context.Context, cfg HDHiveFBZStorageRoutingConfig) (*HDHiveFBZStorageRouting, error) {
	c.routing.Config = cfg
	cp := c.routing
	return &cp, nil
}

func (c *stubFBZ0270Client) ListFBZAccounts(_ context.Context) ([]HDHiveFBZStorageAccount, error) {
	return c.accounts, nil
}

func (c *stubFBZ0270Client) ListFBZAccountDirs(_ context.Context, _, _, _ string) ([]HDHiveFBZCloudDir, error) {
	return c.dirs, nil
}

func (c *stubFBZ0270Client) PreviewFiles(_ context.Context, _ string, _ bool, _ []string) (*HDHivePreviewFilesOutcome, error) {
	cp := c.preview
	return &cp, nil
}

func TestHDHiveFBZ0270RoutesDashboardAndAutoCheckinSkip(t *testing.T) {
	ctx := context.Background()
	mgr := openTestDB(t)
	pts := 240
	client := &stubFBZ0270Client{
		slotsSupported: true,
		slots: []HDHiveFBZSlot{
			{
				ID:              "slot-1",
				Label:           "主槽位",
				IsPrimary:       true,
				Bound:           true,
				AutoCheckinMode: "gambler",
				CheckinHour:     0,
				CheckinMinute:   20,
				LastPoints:      &pts,
			},
		},
		routing: HDHiveFBZStorageRouting{
			Config: HDHiveFBZStorageRoutingConfig{
				DefaultDeliveryAction: "save_inbox",
				AutoWakeOrganizer:     true,
				Channels: map[string]HDHiveFBZStorageRoutingChannel{
					"115": {AccountRefKind: "v1", AccountID: "acc-1", MovieDirID: "m1", MovieDirName: "/Inbox/Movies"},
				},
			},
			MonitorHints: []any{},
		},
		accounts: []HDHiveFBZStorageAccount{
			{RefKind: "v1", ID: "acc-1", PanType: "115", Provider: "cloud115", Name: "主115", Status: "ready", SupportsTransfer: true, SupportsEd2kOffline: true},
		},
		dirs: []HDHiveFBZCloudDir{
			{ID: "d-1", Name: "收件箱", Path: "/收件箱"},
		},
		preview: HDHivePreviewFilesOutcome{
			Files: []HDHivePreviewFile{
				{FileID: "f1", Name: "Ep01.mkv", Size: 1048576, Episodes: []string{"S01E01"}},
			},
			MatchedMissingCount: 1,
			TotalFiles:          1,
			PanType:             "ed2k",
		},
	}
	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		WithHDHiveClient(client),
		WithSecretKey([]byte("fixture-0270-secret-key")),
	)
	if err := svc.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SavePluginConfig(ctx, "hdhive", map[string]any{"account_source": "fbz", "dry_run": false}, "test"); err != nil {
		t.Fatal(err)
	}

	// 1. AutoCheckinHDHive skips local duplicate check-in when FBZ has bound slot with autoCheckinMode != "off".
	recs, err := svc.AutoCheckinHDHive(ctx)
	if err != nil || len(recs) != 0 || client.checkinCalls.Load() != 0 {
		t.Fatalf("expected local auto-checkin skipped when FBZ slot manages auto-checkin, got recs=%+v calls=%d err=%v", recs, client.checkinCalls.Load(), err)
	}

	// 2. When all FBZ slots have autoCheckinMode == "off", AutoCheckinHDHive runs normally.
	client.slots[0].AutoCheckinMode = "off"
	recs, err = svc.AutoCheckinHDHive(ctx)
	if err != nil || len(recs) != 1 || client.checkinCalls.Load() != 1 {
		t.Fatalf("expected auto-checkin to run when FBZ slot autoCheckinMode=off, got recs=%+v calls=%d err=%v", recs, client.checkinCalls.Load(), err)
	}

	r := svc.Routes()

	// 3. Dashboard includes fbz_slots when supported, and smoothly degrades to [] when unsupported.
	dash := doJSONReq(t, r, http.MethodGet, "/api/plugins/hdhive/dashboard", nil)
	if dash.Code != http.StatusOK || !strings.Contains(dash.Body.String(), `"fbz_slots_supported":true`) || !strings.Contains(dash.Body.String(), `"slot-1"`) {
		t.Fatalf("dashboard missing fbz_slots: %d %s", dash.Code, dash.Body.String())
	}
	client.slotsSupported = false
	dashOld := doJSONReq(t, r, http.MethodGet, "/api/plugins/hdhive/dashboard", nil)
	if dashOld.Code != http.StatusOK || !strings.Contains(dashOld.Body.String(), `"fbz_slots":[]`) || !strings.Contains(dashOld.Body.String(), `"fbz_slots_supported":false`) {
		t.Fatalf("dashboard failed smooth 404 downgrade: %d %s", dashOld.Code, dashOld.Body.String())
	}
	client.slotsSupported = true

	// 4. Module A routes: list, create, patch, checkin-all, auth start/poll/revoke, slot checkin, delete
	if rec := doJSONReq(t, r, http.MethodGet, "/api/plugins/hdhive/fbz-slots", nil); rec.Code != http.StatusOK {
		t.Fatalf("GET fbz-slots: %d %s", rec.Code, rec.Body.String())
	}
	if rec := doJSONReq(t, r, http.MethodPost, "/api/plugins/hdhive/fbz-slots", map[string]any{"label": "小号", "autoCheckinMode": "normal", "notifyCheckin": true}); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"slot-new"`) {
		t.Fatalf("POST fbz-slots: %d %s", rec.Code, rec.Body.String())
	}
	if rec := doJSONReq(t, r, http.MethodPatch, "/api/plugins/hdhive/fbz-slots/slot-new", map[string]any{"autoCheckinMode": "gambler", "checkinHour": 1, "checkinMinute": 25}); rec.Code != http.StatusOK {
		t.Fatalf("PATCH fbz-slots: %d %s", rec.Code, rec.Body.String())
	}
	if rec := doJSONReq(t, r, http.MethodPost, "/api/plugins/hdhive/fbz-slots/checkin-all", map[string]any{}); rec.Code != http.StatusOK || client.checkinAllHits.Load() != 1 {
		t.Fatalf("POST checkin-all: %d %s", rec.Code, rec.Body.String())
	}
	badReq := httptest.NewRequest(http.MethodPost, "/api/plugins/hdhive/fbz-slots/checkin-all", strings.NewReader("{bad-json"))
	badReq.Header.Set("Content-Type", "application/json")
	badRec := httptest.NewRecorder()
	r.ServeHTTP(badRec, badReq)
	if badRec.Code != http.StatusBadRequest || !strings.Contains(badRec.Body.String(), "invalid_json") {
		t.Fatalf("expected 400 invalid_json for malformed checkin-all body, got %d %s", badRec.Code, badRec.Body.String())
	}
	if rec := doJSONReq(t, r, http.MethodPost, "/api/plugins/hdhive/fbz-slots/slot-1/auth/start", map[string]any{}); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"sess-0270"`) {
		t.Fatalf("POST auth/start: %d %s", rec.Code, rec.Body.String())
	}
	if rec := doJSONReq(t, r, http.MethodPost, "/api/plugins/hdhive/fbz-slots/slot-1/auth/poll", map[string]any{"sessionId": "sess-0270"}); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"completed":true`) {
		t.Fatalf("POST auth/poll: %d %s", rec.Code, rec.Body.String())
	}
	if rec := doJSONReq(t, r, http.MethodPost, "/api/plugins/hdhive/fbz-slots/slot-1/auth/revoke", map[string]any{}); rec.Code != http.StatusOK {
		t.Fatalf("POST auth/revoke: %d %s", rec.Code, rec.Body.String())
	}
	if rec := doJSONReq(t, r, http.MethodPost, "/api/plugins/hdhive/fbz-slots/slot-1/checkin", map[string]any{"mode": "gambler"}); rec.Code != http.StatusOK || client.lastSlotID != "slot-1" || client.lastMode != "gambler" {
		t.Fatalf("POST slot checkin: %d %s (slot=%q mode=%q)", rec.Code, rec.Body.String(), client.lastSlotID, client.lastMode)
	}
	if rec := doJSONReq(t, r, http.MethodDelete, "/api/plugins/hdhive/fbz-slots/slot-new", nil); rec.Code != http.StatusOK {
		t.Fatalf("DELETE fbz-slots: %d %s", rec.Code, rec.Body.String())
	}

	// 5. Module B routes: storage-routing GET/PUT, accounts, account-dirs
	if rec := doJSONReq(t, r, http.MethodGet, "/api/plugins/hdhive/storage-routing", nil); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"save_inbox"`) {
		t.Fatalf("GET storage-routing: %d %s", rec.Code, rec.Body.String())
	}
	if rec := doJSONReq(t, r, http.MethodPut, "/api/plugins/hdhive/storage-routing", map[string]any{"defaultDeliveryAction": "save_and_mount", "autoWakeOrganizer": false}); rec.Code != http.StatusOK {
		t.Fatalf("PUT storage-routing: %d %s", rec.Code, rec.Body.String())
	}
	if rec := doJSONReq(t, r, http.MethodGet, "/api/plugins/hdhive/accounts", nil); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"acc-1"`) {
		t.Fatalf("GET accounts: %d %s", rec.Code, rec.Body.String())
	}
	if rec := doJSONReq(t, r, http.MethodGet, "/api/plugins/hdhive/account-dirs?ref_kind=v1&account_id=acc-1&parent_id=0", nil); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"收件箱"`) {
		t.Fatalf("GET account-dirs: %d %s", rec.Code, rec.Body.String())
	}

	// 6. Module C route: preview-files (0-point file preview)
	prevRec := doJSONReq(t, r, http.MethodPost, "/api/plugins/hdhive/preview-files", map[string]any{
		"slug":             "ed2k-slug",
		"refresh":          true,
		"missing_episodes": []string{"S01E01"},
	})
	if prevRec.Code != http.StatusOK {
		t.Fatalf("POST preview-files: %d %s", prevRec.Code, prevRec.Body.String())
	}
	var prevBody struct {
		Files               []HDHivePreviewFile `json:"files"`
		MatchedMissingCount int                 `json:"matchedMissingCount"`
	}
	if err := json.Unmarshal(prevRec.Body.Bytes(), &prevBody); err != nil || len(prevBody.Files) != 1 || prevBody.MatchedMissingCount != 1 {
		t.Fatalf("unexpected preview-files response: %+v err=%v", prevBody, err)
	}
}
