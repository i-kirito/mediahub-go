package emby

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestFBZ0270SlotsStorageRoutingPreviewAndIgnoreSeason(t *testing.T) {
	const token = "fbz-0270-secret-api-token"

	var gotIgnoreSeasonBody map[string]any
	var gotPreviewBody map[string]any
	var gotFulfillInbox map[string]any
	var gotDirsQuery string
	var gotDefaultDirQuery string
	var gotSlotCheckinBody map[string]any
	var gotPutRouting map[string]any

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Emby-Token") != token {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/resource-sources/community.source.hdhive/slots":
			_, _ = io.WriteString(w, `{"items":[{"id":"slot-1","pluginId":"community.source.hdhive","slotKey":"primary","label":"主号 `+token+`","isPrimary":true,"priority":1,"autoCheckinMode":"gambler","checkinHour":0,"checkinMinute":15,"notifyCheckin":true,"bound":true,"lastNickname":"Alice","lastUsername":"alice","lastPoints":320,"isVip":true,"checkedInToday":true,"lastCheckinDate":"2026-12-31","lastCheckinSummary":"赌狗签到 +18","lastCheckinAt":"2026-12-31T00:15:00Z"}]}`)
		case r.Method == http.MethodPost && r.URL.Path == "/api/resource-sources/community.source.hdhive/slots":
			_, _ = io.WriteString(w, `{"item":{"id":"slot-2","label":"备用号","autoCheckinMode":"normal","notifyCheckin":true},"items":[{"id":"slot-1","label":"主号"},{"id":"slot-2","label":"备用号"}]}`)
		case r.Method == http.MethodPatch && r.URL.Path == "/api/resource-sources/community.source.hdhive/slots/slot-2":
			_, _ = io.WriteString(w, `{"items":[{"id":"slot-1","isPrimary":false},{"id":"slot-2","isPrimary":true,"priority":10,"autoCheckinMode":"gambler","checkinHour":1,"checkinMinute":30,"notifyCheckin":false}]}`)
		case r.Method == http.MethodDelete && r.URL.Path == "/api/resource-sources/community.source.hdhive/slots/slot-2":
			_, _ = io.WriteString(w, `{"items":[{"id":"slot-1","isPrimary":true}]}`)
		case r.Method == http.MethodPost && r.URL.Path == "/api/resource-sources/community.source.hdhive/slots/checkin-all":
			_, _ = io.WriteString(w, `{"checkedCount":2,"summary":"已签到 2 个槽位","items":[{"id":"slot-1","checkedInToday":true}]}`)
		case r.Method == http.MethodPost && r.URL.Path == "/api/resource-sources/community.source.hdhive/auth/start":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["slotId"] == "bad-scheme" {
				_, _ = io.WriteString(w, `{"data":{"sessionId":"sess-bad","authorizeUrl":"javascript:alert(1)"}}`)
				return
			}
			_, _ = io.WriteString(w, `{"data":{"sessionId":"sess-1","authorizeUrl":"https://re0.me/oauth/authorize?state=abc","status":"pending"}}`)
		case r.Method == http.MethodPost && r.URL.Path == "/api/resource-sources/community.source.hdhive/auth/poll":
			_, _ = io.WriteString(w, `{"data":{"status":"authorized","completed":true,"bound":true,"connected":true,"message":"绑定成功"}}`)
		case r.Method == http.MethodPost && r.URL.Path == "/api/resource-sources/community.source.hdhive/auth/revoke":
			_, _ = io.WriteString(w, `{"ok":true}`)
		case r.Method == http.MethodPost && r.URL.Path == "/api/resource-sources/community.source.hdhive/account/checkin":
			_ = json.NewDecoder(r.Body).Decode(&gotSlotCheckinBody)
			_, _ = io.WriteString(w, `{"ok":true,"data":{"points_earned":15,"message":"槽位签到成功"}}`)
		case r.Method == http.MethodGet && r.URL.Path == "/api/resource-sources/storage-routing":
			_, _ = io.WriteString(w, `{"config":{"defaultDeliveryAction":"save_inbox","defaultMovieLibraryId":"lib-m","defaultTvLibraryId":"lib-t","autoWakeOrganizer":true,"preferSeriesDirForMissing":true,"channels":{"115":{"accountRefKind":"v1","accountId":"acc-115","accountProvider":"cloud115","accountName":"主115","movieDirId":"dir-m","movieDirName":"/Inbox/Movies","tvDirId":"dir-t","tvDirName":"/Inbox/TV","createSubfolder":true}}},"monitorHints":[{"level":"info","text":"inbox ready"}]}`)
		case r.Method == http.MethodPut && r.URL.Path == "/api/resource-sources/storage-routing":
			_ = json.NewDecoder(r.Body).Decode(&gotPutRouting)
			_, _ = io.WriteString(w, `{"config":{"defaultDeliveryAction":"save_inbox","autoWakeOrganizer":true,"channels":{"offline":{"accountRefKind":"v1","accountId":"acc-115","movieDirId":"dir-off-m","tvDirId":"dir-off-t"}}},"monitorHints":[]}`)
		case r.Method == http.MethodGet && r.URL.Path == "/api/resource-sources/accounts/v1/acc-115/dirs":
			gotDirsQuery = r.URL.RawQuery
			_, _ = io.WriteString(w, `{"items":[{"id":"dir-1","name":"收件箱","path":"/收件箱"}]}`)
		case r.Method == http.MethodGet && r.URL.Path == "/api/resource-sources/default-target-dir":
			gotDefaultDirQuery = r.URL.RawQuery
			_, _ = io.WriteString(w, `{"data":{"dirId":"dir-m","dirName":"/Inbox/Movies"}}`)
		case r.Method == http.MethodPost && r.URL.Path == "/api/resource-sources/community.source.hdhive/fulfill":
			_ = json.NewDecoder(r.Body).Decode(&gotFulfillInbox)
			_, _ = io.WriteString(w, `{"ok":true,"data":{"summary":"收件箱投递成功","jobId":"job-inbox-1","deliveryMode":"offline_ed2k"}}`)
		case r.Method == http.MethodPost && r.URL.Path == "/api/resource-sources/community.source.hdhive/preview-files":
			_ = json.NewDecoder(r.Body).Decode(&gotPreviewBody)
			_, _ = io.WriteString(w, `{"data":{"files":[{"fileId":"f1","name":"Show.S01E01.mkv","path":"/Show/Show.S01E01.mkv","size":"2147483648","sha1":"abc123","episodes":["S01E01"]}],"matchedMissingCount":1,"panType":"ed2k"}}`)
		case r.Method == http.MethodPost && r.URL.Path == "/api/resource-sources/community.source.hdhive/unlock":
			_, _ = io.WriteString(w, `{"ok":true,"data":{"urls":["ed2k://|file|Show.S01E01.mkv|2147483648|ABCDEF|/","ed2k://|file|Show.S01E02.mkv|2147483648|123456|/"],"pointsCost":0,"alreadyOwned":true}}`)
		case r.Method == http.MethodPost && r.URL.Path == "/api/admin/missing-episodes/series/ser-99/ignore-season":
			_ = json.NewDecoder(r.Body).Decode(&gotIgnoreSeasonBody)
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, `{"ok":true}`)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c, err := NewClientWithOptions(Options{BaseURL: srv.URL + "/emby", APIKey: token})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	// Module A: Slots CRUD + checkin-all + auth start/poll/revoke + slot checkin
	slots, err := c.FBZResourceSourceListSlots(ctx, DefaultFBZHDHivePluginID)
	if err != nil || len(slots) != 1 || slots[0].ID != "slot-1" || !slots[0].IsPrimary || slots[0].AutoCheckinMode != "gambler" || slots[0].CheckinMinute != 15 {
		t.Fatalf("ListSlots: %+v, %v", slots, err)
	}
	if strings.Contains(slots[0].Label, token) {
		t.Fatalf("slot label leaked api key: %q", slots[0].Label)
	}
	notifyTrue := true
	created, err := c.FBZResourceSourceCreateSlot(ctx, DefaultFBZHDHivePluginID, FBZResourceSourceCreateSlotRequest{
		Label: "备用号", AutoCheckinMode: "normal", NotifyCheckin: &notifyTrue,
	})
	if err != nil || created.Item == nil || created.Item.ID != "slot-2" || len(created.Items) != 2 {
		t.Fatalf("CreateSlot: %+v, %v", created, err)
	}
	isPri := true
	updated, err := c.FBZResourceSourceUpdateSlot(ctx, DefaultFBZHDHivePluginID, "slot-2", FBZResourceSourceUpdateSlotRequest{IsPrimary: &isPri})
	if err != nil || len(updated) != 2 || !updated[1].IsPrimary {
		t.Fatalf("UpdateSlot: %+v, %v", updated, err)
	}
	deleted, err := c.FBZResourceSourceDeleteSlot(ctx, DefaultFBZHDHivePluginID, "slot-2")
	if err != nil || len(deleted) != 1 {
		t.Fatalf("DeleteSlot: %+v, %v", deleted, err)
	}
	allRes, err := c.FBZResourceSourceCheckinAllSlots(ctx, DefaultFBZHDHivePluginID)
	if err != nil || allRes.CheckedCount != 2 || len(allRes.Items) != 1 {
		t.Fatalf("CheckinAllSlots: %+v, %v", allRes, err)
	}
	startRes, err := c.FBZResourceSourceAuthStart(ctx, DefaultFBZHDHivePluginID, "slot-1")
	if err != nil || startRes.SessionID != "sess-1" || !strings.HasPrefix(startRes.AuthorizeURL, "https://") {
		t.Fatalf("AuthStart: %+v, %v", startRes, err)
	}
	if _, err := c.FBZResourceSourceAuthStart(ctx, DefaultFBZHDHivePluginID, "bad-scheme"); err == nil {
		t.Fatal("expected AuthStart to reject javascript: authorizeUrl")
	}
	pollRes, err := c.FBZResourceSourceAuthPoll(ctx, DefaultFBZHDHivePluginID, "sess-1", "slot-1")
	if err != nil || !pollRes.Completed || !pollRes.Bound {
		t.Fatalf("AuthPoll: %+v, %v", pollRes, err)
	}
	if err := c.FBZResourceSourceAuthRevoke(ctx, DefaultFBZHDHivePluginID, "slot-1"); err != nil {
		t.Fatalf("AuthRevoke: %v", err)
	}
	slotCheckin, err := c.FBZResourceSourceCheckinForSlot(ctx, DefaultFBZHDHivePluginID, true, "slot-1")
	if err != nil || slotCheckin.PointsEarned != 15 || gotSlotCheckinBody["slotId"] != "slot-1" || gotSlotCheckinBody["isGambler"] != true {
		t.Fatalf("CheckinForSlot: %+v, body=%+v, err=%v", slotCheckin, gotSlotCheckinBody, err)
	}

	// Reject traversal slot IDs
	if _, err := c.FBZResourceSourceDeleteSlot(ctx, DefaultFBZHDHivePluginID, "../evil"); err == nil {
		t.Fatal("expected traversal slotId to be rejected")
	}

	// Module B: Storage routing + account dirs + default target dir + inbox fulfill (empty targetLibraryId)
	routing, err := c.FBZResourceSourceGetStorageRouting(ctx)
	if err != nil || routing.Config.DefaultDeliveryAction != "save_inbox" || !routing.Config.AutoWakeOrganizer || routing.Config.Channels["115"].MovieDirID != "dir-m" {
		t.Fatalf("GetStorageRouting: %+v, %v", routing, err)
	}
	updatedRouting, err := c.FBZResourceSourceUpdateStorageRouting(ctx, FBZStorageRoutingConfig{
		DefaultDeliveryAction: "save_inbox",
		AutoWakeOrganizer:     true,
	})
	if err != nil || updatedRouting.Config.DefaultDeliveryAction != "save_inbox" || gotPutRouting["defaultDeliveryAction"] != "save_inbox" {
		t.Fatalf("UpdateStorageRouting: %+v, req=%+v, err=%v", updatedRouting, gotPutRouting, err)
	}
	dirs, err := c.FBZResourceSourceListAccountDirs(ctx, "v1", "acc-115", "parent-0")
	if err != nil || len(dirs) != 1 || dirs[0].ID != "dir-1" || gotDirsQuery != "parentId=parent-0" {
		t.Fatalf("ListAccountDirs: %+v, query=%q, err=%v", dirs, gotDirsQuery, err)
	}
	defDir, err := c.FBZResourceSourceDefaultTargetDir(ctx, FBZDefaultTargetDirQuery{AccountRefKind: "v1", AccountID: "acc-115", LibraryID: "lib-m"})
	if err != nil || defDir["dirId"] != "dir-m" || !strings.Contains(gotDefaultDirQuery, "accountId=acc-115") {
		t.Fatalf("DefaultTargetDir: %+v, query=%q, err=%v", defDir, gotDefaultDirQuery, err)
	}
	fulfillInboxRes, err := c.FBZResourceSourceFulfill(ctx, DefaultFBZHDHivePluginID, FBZResourceSourceFulfillRequest{
		MediaType:       "tv",
		TMDBID:          95396,
		Title:           "Severance",
		Slug:            "ed2k-slug-1",
		PanType:         "ed2k",
		DeliveryMode:    "offline_ed2k",
		LandingMode:     "inbox",
		AccountRefKind:  "v1",
		AccountID:       "acc-115",
		AccountProvider: "cloud115",
		TargetDirID:     "dir-t",
	})
	if err != nil || !fulfillInboxRes.OK || gotFulfillInbox["landingMode"] != "inbox" {
		t.Fatalf("Fulfill inbox: %+v, req=%+v, err=%v", fulfillInboxRes, gotFulfillInbox, err)
	}
	if _, hasLib := gotFulfillInbox["targetLibraryId"]; hasLib {
		t.Fatalf("expected targetLibraryId omitted in inbox mode, got %+v", gotFulfillInbox)
	}

	// Module C: 0-point preview-files & multi-link ed2k unlock
	previewRes, err := c.FBZResourceSourcePreviewFiles(ctx, DefaultFBZHDHivePluginID, "ed2k-slug-1", true, []string{"S01E01"})
	if err != nil || len(previewRes.Files) != 1 || previewRes.Files[0].Size != 2147483648 || previewRes.MatchedMissingCount != 1 || gotPreviewBody["slug"] != "ed2k-slug-1" {
		t.Fatalf("PreviewFiles: %+v, body=%+v, err=%v", previewRes, gotPreviewBody, err)
	}
	unlockRes, err := c.FBZResourceSourceUnlock(ctx, DefaultFBZHDHivePluginID, "ed2k-slug-1")
	if err != nil || len(unlockRes.URLs) != 2 || !strings.HasPrefix(unlockRes.URL, "ed2k://") {
		t.Fatalf("Unlock ed2k multi-link: %+v, err=%v", unlockRes, err)
	}

	// Module D: ignore-season
	if err := c.FBZIgnoreMissingSeason(ctx, "ser-99", 2); err != nil {
		t.Fatalf("FBZIgnoreMissingSeason: %v", err)
	}
	if gotIgnoreSeasonBody["seasonNumber"] != float64(2) {
		t.Fatalf("expected seasonNumber=2, got %+v", gotIgnoreSeasonBody)
	}
}

func TestFBZ0270SecurityRedactionAndInboxValidation(t *testing.T) {
	const token = "fbz-0270-super-secret-token"
	var gotFulfill map[string]any

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Emby-Token") != token {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/resource-sources/community.source.hdhive/auth/start":
			_, _ = io.WriteString(w, `{"data":{"sessionId":"sess-sec","authorizeUrl":"https://re0.me/oauth","status":"pending","access_token":"oauth-secret-start"}}`)
		case r.Method == http.MethodPost && r.URL.Path == "/api/resource-sources/community.source.hdhive/auth/poll":
			_, _ = io.WriteString(w, `{"data":{"status":"authorized","completed":true,"bound":true,"message":"ok `+token+`","refresh_token":"oauth-secret-poll"}}`)
		case r.Method == http.MethodGet && r.URL.Path == "/api/resource-sources/storage-routing":
			_, _ = io.WriteString(w, `{"config":{"defaultDeliveryAction":"save_inbox","channels":{"115":{"accountRefKind":"v1","accountId":"acc-1","accountName":"主号 `+token+`","movieDirId":"m1","movieDirName":"/Movies/`+token+`","tvDirId":"t1","tvDirName":"/TV/`+token+`"}}},"monitorHints":["hint `+token+`",{"nested":"val `+token+`","arr":["item `+token+`"]}]}`)
		case r.Method == http.MethodPut && r.URL.Path == "/api/resource-sources/storage-routing":
			_, _ = io.WriteString(w, `{"config":{"defaultDeliveryAction":"save_inbox","channels":{"115":{"accountRefKind":"v1","accountId":"acc-1","accountName":"PUT `+token+`","movieDirName":"/PUTM/`+token+`","tvDirName":"/PUTT/`+token+`"}}},"monitorHints":[{"msg":"put `+token+`"}]}`)
		case r.Method == http.MethodPost && r.URL.Path == "/api/resource-sources/community.source.hdhive/fulfill":
			gotFulfill = nil
			_ = json.NewDecoder(r.Body).Decode(&gotFulfill)
			_, _ = io.WriteString(w, `{"ok":true,"data":{"summary":"done","jobId":"j-1"}}`)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c, err := NewClientWithOptions(Options{BaseURL: srv.URL + "/emby", APIKey: token})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	// Reject traversal refKind & seriesID
	if _, err := c.FBZResourceSourceListAccountDirs(ctx, "..", "acc-1", ""); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("expected ErrInvalidArgument for refKind=.., got %v", err)
	}
	if _, err := c.FBZResourceSourceListAccountDirs(ctx, "a..b", "acc-1", ""); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("expected ErrInvalidArgument for refKind=a..b, got %v", err)
	}
	for _, badSID := range []string{"..", ".", "a/b", `a\b`, "ser..1"} {
		if err := c.FBZIgnoreMissingSeason(ctx, badSID, 1); !errors.Is(err, ErrInvalidArgument) {
			t.Fatalf("expected ErrInvalidArgument for seriesID=%q, got %v", badSID, err)
		}
	}

	// AuthStart / AuthPoll must not expose raw upstream src map in Data
	startRes, err := c.FBZResourceSourceAuthStart(ctx, DefaultFBZHDHivePluginID, "slot-1")
	if err != nil || startRes.Data != nil {
		t.Fatalf("expected AuthStart Data == nil, got res=%+v err=%v", startRes, err)
	}
	pollRes, err := c.FBZResourceSourceAuthPoll(ctx, DefaultFBZHDHivePluginID, "sess-sec", "slot-1")
	if err != nil || pollRes.Data != nil || strings.Contains(pollRes.Message, token) {
		t.Fatalf("expected AuthPoll Data == nil and redacted message, got res=%+v err=%v", pollRes, err)
	}

	// Storage routing GET & PUT redaction across channels and nested monitorHints
	gotRouting, err := c.FBZResourceSourceGetStorageRouting(ctx)
	if err != nil {
		t.Fatalf("GetStorageRouting: %v", err)
	}
	rawGet, _ := json.Marshal(gotRouting)
	if strings.Contains(string(rawGet), token) {
		t.Fatalf("GetStorageRouting leaked token: %s", string(rawGet))
	}
	putRouting, err := c.FBZResourceSourceUpdateStorageRouting(ctx, FBZStorageRoutingConfig{DefaultDeliveryAction: "save_inbox"})
	if err != nil {
		t.Fatalf("UpdateStorageRouting: %v", err)
	}
	rawPut, _ := json.Marshal(putRouting)
	if strings.Contains(string(rawPut), token) {
		t.Fatalf("UpdateStorageRouting leaked token: %s", string(rawPut))
	}

	// Fulfill inbox mode requires TargetDirID and strips TargetLibraryID
	if _, err := c.FBZResourceSourceFulfill(ctx, DefaultFBZHDHivePluginID, FBZResourceSourceFulfillRequest{
		MediaType:       "movie",
		TMDBID:          100,
		Slug:            "slug-inbox-missing-dir",
		LandingMode:     "inbox",
		TargetLibraryID: "lib-m",
	}); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("expected ErrInvalidArgument when inbox TargetDirID missing, got %v", err)
	}
	if _, err := c.FBZResourceSourceFulfill(ctx, DefaultFBZHDHivePluginID, FBZResourceSourceFulfillRequest{
		MediaType:       "movie",
		TMDBID:          100,
		Slug:            "slug-inbox-strip-lib",
		LandingMode:     "inbox",
		TargetDirID:     "dir-1",
		TargetLibraryID: "lib-should-be-cleared",
	}); err != nil {
		t.Fatalf("Fulfill inbox with TargetDirID failed: %v", err)
	}
	if _, hasLib := gotFulfill["targetLibraryId"]; hasLib {
		t.Fatalf("expected targetLibraryId cleared in inbox mode, got %+v", gotFulfill)
	}
}
