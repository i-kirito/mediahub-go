package web

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"mediahub-go/internal/domain/plugins"
	"mediahub-go/internal/domain/resources"
	"mediahub-go/internal/gateway/emby"
)

func TestFBZHDHiveAdapter0270InboxRoutingCacheAndED2K(t *testing.T) {
	var routingGetCalls atomic.Int32
	var lastFulfill map[string]any
	var lastCheckinBody map[string]any
	var lastPreviewBody map[string]any
	deliveryAction := "save_inbox"

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/resource-sources/storage-routing":
			routingGetCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"config": map[string]any{
					"defaultDeliveryAction":     deliveryAction,
					"autoWakeOrganizer":         true,
					"preferSeriesDirForMissing": true,
					"channels": map[string]any{
						"115": map[string]any{
							"accountRefKind":  "v1",
							"accountId":       "acc-115-main",
							"accountProvider": "cloud115",
							"accountName":     "主115",
							"movieDirId":      "inbox-movie-115",
							"movieDirName":    "/Inbox/Movies",
							"tvDirId":         "inbox-tv-115",
							"tvDirName":       "/Inbox/TV",
							"createSubfolder": true,
						},
						"offline": map[string]any{
							"accountRefKind":  "v1",
							"accountId":       "acc-115-off",
							"accountProvider": "cloud115",
							"accountName":     "离线专用115",
							"movieDirId":      "inbox-off-movie",
							"movieDirName":    "/Inbox/OfflineMovies",
							"tvDirId":         "inbox-off-tv",
							"tvDirName":       "/Inbox/OfflineTV",
							"createSubfolder": true,
						},
					},
				},
				"monitorHints": []any{},
			})
		case r.Method == http.MethodPut && r.URL.Path == "/api/resource-sources/storage-routing":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if act, ok := body["defaultDeliveryAction"].(string); ok && act != "" {
				deliveryAction = act
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"config":       body,
				"monitorHints": []any{},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/resource-sources/accounts":
			_, _ = io.WriteString(w, `{"items":[
				{"refKind":"v1","id":"acc-115-main","panType":"115","provider":"cloud115","name":"主115","status":"ready","supportsTransfer":true,"supportsUnpackTransfer":true,"supportsEd2kOffline":true},
				{"refKind":"v1","id":"acc-115-off","panType":"115","provider":"cloud115","name":"离线专用115","status":"ready","supportsTransfer":true,"supportsEd2kOffline":true}
			]}`)
		case r.Method == http.MethodGet && r.URL.Path == "/api/resource-sources/libraries":
			_, _ = io.WriteString(w, `{"items":[
				{"id":"lib-m","internalId":1,"libraryType":"movies","name":"电影"},
				{"id":"lib-t","internalId":2,"libraryType":"tvshows","name":"剧集"}
			]}`)
		case r.Method == http.MethodPost && r.URL.Path == "/api/resource-sources/community.source.hdhive/fulfill":
			lastFulfill = nil
			_ = json.NewDecoder(r.Body).Decode(&lastFulfill)
			_, _ = io.WriteString(w, `{"ok":true,"data":{"summary":"ok","jobId":"j-inbox","deliveryMode":"offline_ed2k"}}`)
		case r.Method == http.MethodPost && r.URL.Path == "/api/resource-sources/community.source.hdhive/account/checkin":
			lastCheckinBody = nil
			_ = json.NewDecoder(r.Body).Decode(&lastCheckinBody)
			_, _ = io.WriteString(w, `{"ok":true,"data":{"points_earned":9,"message":"slot ok"}}`)
		case r.Method == http.MethodPost && r.URL.Path == "/api/resource-sources/community.source.hdhive/preview-files":
			lastPreviewBody = nil
			_ = json.NewDecoder(r.Body).Decode(&lastPreviewBody)
			_, _ = io.WriteString(w, `{"data":{"files":[{"fileId":"f1","name":"Movie.2160p.mkv","size":102400,"episodes":["S01E01"]}],"matchedMissingCount":1,"panType":"ed2k"}}`)
		case r.Method == http.MethodGet && r.URL.Path == "/api/resource-sources/community.source.hdhive/slots":
			http.NotFound(w, r)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	now := time.Date(2026, 12, 31, 9, 0, 0, 0, time.UTC)
	adapter := NewFBZHDHiveAdapter(emby.NewClient(srv.URL, "secret-key", 0), nil)
	adapter.nowFn = func() time.Time { return now }
	ctx := context.Background()

	// 1. Older FBZ 404 on /slots smoothly degrades to empty slice + supported=false without error.
	slots, supported, err := adapter.ListFBZSlots(ctx)
	if err != nil || supported || len(slots) != 0 {
		t.Fatalf("expected 404 smooth downgrade for slots, got slots=%+v supported=%v err=%v", slots, supported, err)
	}

	// 2. Checkin forwards slotId when accountID is a valid slot ID, omits for "primary".
	if _, err := adapter.Checkin(ctx, "slot-42", "gambler"); err != nil {
		t.Fatalf("Checkin slot-42: %v", err)
	}
	if lastCheckinBody["slotId"] != "slot-42" || lastCheckinBody["isGambler"] != true {
		t.Fatalf("expected slotId=slot-42, got %+v", lastCheckinBody)
	}
	if _, err := adapter.Checkin(ctx, "primary", "normal"); err != nil {
		t.Fatalf("Checkin primary: %v", err)
	}
	if _, hasSlot := lastCheckinBody["slotId"]; hasSlot {
		t.Fatalf("expected slotId omitted for primary, got %+v", lastCheckinBody)
	}

	// 3. FulfillHDHive with save_inbox routes ed2k:// to offline inbox channel and omits targetLibraryId.
	out, err := adapter.FulfillHDHive(ctx, plugins.HDHiveFBZFulfillRequest{
		Slug:      "ed2k-movie",
		Title:     "Dune",
		MediaType: "movie",
		TMDBID:    693134,
		PanType:   "ed2k://|file|Dune.mkv|123|ABC|/",
	})
	if err != nil || !out.Success {
		t.Fatalf("FulfillHDHive inbox ed2k: out=%+v err=%v", out, err)
	}
	if lastFulfill["landingMode"] != "inbox" || lastFulfill["deliveryMode"] != "offline_ed2k" ||
		lastFulfill["accountId"] != "acc-115-off" || lastFulfill["targetDirId"] != "inbox-off-movie" {
		t.Fatalf("unexpected inbox fulfill payload: %+v", lastFulfill)
	}
	if _, hasLib := lastFulfill["targetLibraryId"]; hasLib {
		t.Fatalf("expected targetLibraryId omitted in inbox mode: %+v", lastFulfill)
	}

	// 4. Second call within 30s reuses cached storage-routing (routingGetCalls stays 1).
	if _, err := adapter.FulfillHDHive(ctx, plugins.HDHiveFBZFulfillRequest{
		Slug:      "115-tv",
		Title:     "Show",
		MediaType: "tv",
		TMDBID:    95396,
		PanType:   "115",
	}); err != nil {
		t.Fatalf("FulfillHDHive inbox tv: %v", err)
	}
	if routingGetCalls.Load() != 1 || lastFulfill["targetDirId"] != "inbox-tv-115" {
		t.Fatalf("expected routing cache hit and inbox-tv-115, calls=%d req=%+v", routingGetCalls.Load(), lastFulfill)
	}

	// 5. PUT storage-routing switches to save_and_mount and invalidates cache; next fulfill falls back to direct_library
	//    while still preferring the configured offline account for 电驴/ed2k.
	if _, err := adapter.UpdateFBZStorageRouting(ctx, plugins.HDHiveFBZStorageRoutingConfig{
		DefaultDeliveryAction: "save_and_mount",
		Channels: map[string]plugins.HDHiveFBZStorageRoutingChannel{
			"offline": {AccountRefKind: "v1", AccountID: "acc-115-off", AccountProvider: "cloud115"},
		},
	}); err != nil {
		t.Fatalf("UpdateFBZStorageRouting: %v", err)
	}
	if _, err := adapter.FulfillHDHive(ctx, plugins.HDHiveFBZFulfillRequest{
		Slug:      "ed2k-direct",
		Title:     "Dune 2",
		MediaType: "movie",
		TMDBID:    693134,
		PanType:   "电驴",
	}); err != nil {
		t.Fatalf("FulfillHDHive direct_library fallback: %v", err)
	}
	if lastFulfill["targetLibraryId"] != "lib-m" || lastFulfill["accountId"] != "acc-115-off" || lastFulfill["deliveryMode"] != "offline_ed2k" {
		t.Fatalf("expected direct_library fallback with offline account, got %+v", lastFulfill)
	}

	// 6. PreviewFiles passes slug, refresh, missingEpisodes cleanly.
	preview, err := adapter.PreviewFiles(ctx, "ed2k-movie", true, []string{"S01E01"})
	if err != nil || len(preview.Files) != 1 || preview.MatchedMissingCount != 1 || lastPreviewBody["slug"] != "ed2k-movie" {
		t.Fatalf("PreviewFiles: res=%+v req=%+v err=%v", preview, lastPreviewBody, err)
	}
}

func TestFBZHDHiveAdapter0270InboxFallbackAndErrorMapping(t *testing.T) {
	var lastFulfill map[string]any
	accountsJSON := `{"items":[
		{"refKind":"v1","id":"acc-unready","panType":"115","provider":"cloud115","name":"失效115","status":"expired","supportsTransfer":true},
		{"refKind":"v1","id":"acc-share-only","panType":"115","provider":"cloud115","name":"仅分享115","status":"ready","supportsTransfer":false,"supportsDirectShare":true},
		{"refKind":"v1","id":"acc-ready-backup","panType":"115","provider":"cloud115","name":"可用备用115","status":"ready","supportsTransfer":true}
	]}`
	channelAccID := "acc-unready"

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/resource-sources/storage-routing":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"config": map[string]any{
					"defaultDeliveryAction": "save_inbox",
					"channels": map[string]any{
						"115": map[string]any{
							"accountRefKind":  "v1",
							"accountId":       channelAccID,
							"accountProvider": "cloud115",
							"accountName":     "Configured",
							"movieDirId":      "inbox-m",
							"movieDirName":    "/Inbox/Movies",
						},
					},
				},
				"monitorHints": []any{},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/resource-sources/accounts":
			_, _ = io.WriteString(w, accountsJSON)
		case r.Method == http.MethodGet && r.URL.Path == "/api/resource-sources/libraries":
			_, _ = io.WriteString(w, `{"items":[{"id":"lib-m","internalId":1,"libraryType":"movies","name":"电影"}]}`)
		case r.Method == http.MethodPost && r.URL.Path == "/api/resource-sources/community.source.hdhive/fulfill":
			lastFulfill = nil
			_ = json.NewDecoder(r.Body).Decode(&lastFulfill)
			_, _ = io.WriteString(w, `{"ok":true,"data":{"summary":"ok","jobId":"j-fb"}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	ctx := context.Background()
	adapter := NewFBZHDHiveAdapter(emby.NewClient(srv.URL, "secret-key", 0), nil)

	// 1. Inbox account status != "ready" falls back to direct_library using ready backup account.
	if _, err := adapter.FulfillHDHive(ctx, plugins.HDHiveFBZFulfillRequest{
		Slug: "slug-unready", Title: "Movie A", MediaType: "movie", TMDBID: 101, PanType: "115",
	}); err != nil {
		t.Fatalf("FulfillHDHive unready fallback: %v", err)
	}
	if lastFulfill["landingMode"] != nil && lastFulfill["landingMode"] != "" {
		t.Fatalf("expected direct_library fallback (empty landingMode), got %+v", lastFulfill)
	}
	if lastFulfill["targetLibraryId"] != "lib-m" || lastFulfill["accountId"] != "acc-ready-backup" {
		t.Fatalf("expected direct_library with acc-ready-backup, got %+v", lastFulfill)
	}

	// 2. Inbox account that is share-only (selectFBZDeliveryMode -> share_full) falls back to direct_library.
	channelAccID = "acc-share-only"
	adapter.invalidateStorageRouting()
	if _, err := adapter.FulfillHDHive(ctx, plugins.HDHiveFBZFulfillRequest{
		Slug: "slug-share-only", Title: "Movie B", MediaType: "movie", TMDBID: 102, PanType: "115",
	}); err != nil {
		t.Fatalf("FulfillHDHive share-only fallback: %v", err)
	}
	if lastFulfill["landingMode"] != nil && lastFulfill["landingMode"] != "" {
		t.Fatalf("expected share-only inbox account to fall back to direct_library, got %+v", lastFulfill)
	}
	if lastFulfill["targetLibraryId"] != "lib-m" {
		t.Fatalf("expected targetLibraryId=lib-m on share-only fallback, got %+v", lastFulfill)
	}

	// 3. Error mapping: 404 -> plugins.ErrNotFound, ErrInvalidArgument -> plugins.ErrInvalidArgument, ErrNotConfigured -> plugins.ErrDependencyNotConfigured.
	if _, err := adapter.PreviewFiles(ctx, "slug-404", false, nil); !errors.Is(err, plugins.ErrNotFound) {
		t.Fatalf("expected plugins.ErrNotFound for 404, got %v", err)
	}
	if _, err := adapter.ListFBZAccountDirs(ctx, "..", "acc-1", ""); !errors.Is(err, plugins.ErrInvalidArgument) {
		t.Fatalf("expected plugins.ErrInvalidArgument for invalid refKind, got %v", err)
	}
	unconfigured := NewFBZHDHiveAdapter(emby.NewClient("", "", 0), nil)
	if _, err := unconfigured.GetFBZStorageRouting(ctx); !errors.Is(err, plugins.ErrDependencyNotConfigured) {
		t.Fatalf("expected plugins.ErrDependencyNotConfigured when unconfigured, got %v", err)
	}
}

func TestFBZHDHiveAdapterCheckinAlreadyCheckedInPassThrough(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/api/resource-sources/community.source.hdhive/account/checkin" {
			_, _ = io.WriteString(w, `{"ok":true,"data":{"already_checked_in":true,"points_earned":0,"message":"今日已签到"}}`)
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	adapter := NewFBZHDHiveAdapter(emby.NewClient(srv.URL, "secret-key", 0), nil)
	out, err := adapter.Checkin(context.Background(), "slot-1", "gambler")
	if err != nil {
		t.Fatalf("Checkin: %v", err)
	}
	if !out.Success || !out.AlreadyCheckedIn || out.Message != "今日已签到" {
		t.Fatalf("expected AlreadyCheckedIn=true pass-through, got %+v", out)
	}
}

func TestFBZHDHiveAdapterMissingEpisodesPreviewAndSelectedFiles(t *testing.T) {
	ctx := context.Background()

	runScenario := func(
		t *testing.T,
		deliveryAction string,
		accountsJSON string,
		previewStatus int,
		previewBody string,
	) (previewCalls int, fulfillCalls int, lastFulfill map[string]any, err error) {
		t.Helper()
		var pCalls, fCalls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodGet && r.URL.Path == "/api/resource-sources/storage-routing":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"config": map[string]any{
						"defaultDeliveryAction": deliveryAction,
						"channels": map[string]any{
							"115": map[string]any{
								"accountRefKind":  "v1",
								"accountId":       "acc-115",
								"accountProvider": "cloud115",
								"accountName":     "主115",
								"tvDirId":         "inbox-tv-115",
								"tvDirName":       "/Inbox/TV",
							},
						},
					},
					"monitorHints": []any{},
				})
			case r.Method == http.MethodGet && r.URL.Path == "/api/resource-sources/accounts":
				_, _ = io.WriteString(w, accountsJSON)
			case r.Method == http.MethodGet && r.URL.Path == "/api/resource-sources/libraries":
				_, _ = io.WriteString(w, `{"items":[{"id":"lib-tv","internalId":2,"libraryType":"tvshows","name":"剧集"}]}`)
			case r.Method == http.MethodPost && r.URL.Path == "/api/resource-sources/community.source.hdhive/preview-files":
				pCalls.Add(1)
				w.WriteHeader(previewStatus)
				_, _ = io.WriteString(w, previewBody)
			case r.Method == http.MethodPost && r.URL.Path == "/api/resource-sources/community.source.hdhive/fulfill":
				fCalls.Add(1)
				lastFulfill = nil
				_ = json.NewDecoder(r.Body).Decode(&lastFulfill)
				_, _ = io.WriteString(w, `{"ok":true,"data":{"summary":"ok","jobId":"j-miss"}}`)
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		adapter := NewFBZHDHiveAdapter(emby.NewClient(srv.URL, "secret-key", 0), nil)
		_, err = adapter.FulfillHDHive(ctx, plugins.HDHiveFBZFulfillRequest{
			Slug:           "show-s02",
			Title:          "Test Show",
			MediaType:      "tv",
			TMDBID:         95396,
			PanType:        "115",
			TargetSeason:   2,
			TargetEpisodes: []int{1, 2},
		})
		return int(pCalls.Load()), int(fCalls.Load()), lastFulfill, err
	}

	transferAccounts := `{"items":[{"refKind":"v1","id":"acc-115","panType":"115","provider":"cloud115","name":"主115","status":"ready","supportsTransfer":true,"supportsUnpackTransfer":true}]}`
	shareAccounts := `{"items":[{"refKind":"share_115","id":"acc-share","panType":"115","provider":"share_115","name":"分享115","status":"ready","supportsTransfer":false,"supportsDirectShare":true}]}`
	richPreview := `{"ok":true,"data":{"files":[
		{"fileId":"nfo-1","name":"Show.S02E01.nfo","path":"/S2/Show.S02E01.nfo","size":1024,"episodes":["S02E01"],"isVideo":false,"matchesMissing":true},
		{"fileId":"f-e1-1080","name":"Show.S02E01.1080p.mkv","path":"/S2/1080p/Show.S02E01.1080p.mkv","size":1000,"sha1":"sha-1080","episodes":["s02e01"],"isVideo":true,"matchesMissing":true},
		{"fileId":"f-e1-2160","name":"Show.S02E01.2160p.mkv","path":"/S2/4K/Show.S02E01.2160p.mkv","size":2000,"sha1":"sha-2160","episodes":["S02E01"],"isVideo":true,"matchesMissing":true},
		{"fileId":"f-e2-small","name":"Show.S02E02.1080p.mkv","path":"/S2/a/Show.S02E02.1080p.mkv","size":1500,"sha1":"sha-e2-s","episodes":["S02E02"],"isVideo":true,"matchesMissing":true},
		{"fileId":"f-e2-large","name":"Show.S02E02.1080p.mkv","path":"/S2/b/Show.S02E02.1080p.mkv","size":3000,"sha1":"sha-e2-l","episodes":["S02E02"],"isVideo":true,"matchesMissing":true},
		{"fileId":"f-e3","name":"Show.S02E03.2160p.mkv","path":"/S2/Show.S02E03.2160p.mkv","size":4000,"episodes":["S02E03"],"isVideo":true,"matchesMissing":false}
	],"matchedMissingCount":5}}`

	assertSelected := func(t *testing.T, payload map[string]any) {
		t.Helper()
		rawFiles, ok := payload["selectedFiles"].([]any)
		if !ok || len(rawFiles) != 2 {
			t.Fatalf("expected 2 selectedFiles (best variant per episode), got %#v", payload["selectedFiles"])
		}
		f0 := rawFiles[0].(map[string]any)
		f1 := rawFiles[1].(map[string]any)
		if f0["fileId"] != "f-e1-2160" || f0["sha1"] != "sha-2160" || f0["path"] != "/S2/4K/Show.S02E01.2160p.mkv" || f0["size"] != float64(2000) {
			t.Fatalf("unexpected selectedFiles[0]: %+v", f0)
		}
		if f1["fileId"] != "f-e2-large" || f1["sha1"] != "sha-e2-l" || f1["size"] != float64(3000) {
			t.Fatalf("unexpected selectedFiles[1]: %+v", f1)
		}
		eps, _ := payload["selectedEpisodes"].([]any)
		if len(eps) != 2 || eps[0] != "S02E01" || eps[1] != "S02E02" {
			t.Fatalf("unexpected selectedEpisodes: %+v", payload["selectedEpisodes"])
		}
	}

	t.Run("save_inbox transfer_missing previews and deduplicates quality variants", func(t *testing.T) {
		pCalls, fCalls, payload, err := runScenario(t, "save_inbox", transferAccounts, http.StatusOK, richPreview)
		if err != nil || pCalls != 1 || fCalls != 1 {
			t.Fatalf("save_inbox: pCalls=%d fCalls=%d err=%v", pCalls, fCalls, err)
		}
		if payload["landingMode"] != "inbox" || payload["deliveryMode"] != "transfer_missing" {
			t.Fatalf("unexpected routing fields: %+v", payload)
		}
		assertSelected(t, payload)
	})

	t.Run("direct_library transfer_missing previews and sends selectedFiles", func(t *testing.T) {
		pCalls, fCalls, payload, err := runScenario(t, "save_and_mount", transferAccounts, http.StatusOK, richPreview)
		if err != nil || pCalls != 1 || fCalls != 1 {
			t.Fatalf("direct_library: pCalls=%d fCalls=%d err=%v", pCalls, fCalls, err)
		}
		if payload["targetLibraryId"] != "lib-tv" || payload["deliveryMode"] != "transfer_missing" {
			t.Fatalf("unexpected routing fields: %+v", payload)
		}
		assertSelected(t, payload)
	})

	t.Run("direct_library share_missing previews and sends selectedFiles", func(t *testing.T) {
		pCalls, fCalls, payload, err := runScenario(t, "save_and_mount", shareAccounts, http.StatusOK, richPreview)
		if err != nil || pCalls != 1 || fCalls != 1 {
			t.Fatalf("share_missing: pCalls=%d fCalls=%d err=%v", pCalls, fCalls, err)
		}
		if payload["deliveryMode"] != "share_missing" {
			t.Fatalf("expected share_missing, got %+v", payload)
		}
		assertSelected(t, payload)
	})

	t.Run("zero matching preview files aborts before fulfill with ErrTransferNotStarted", func(t *testing.T) {
		noMatch := `{"ok":true,"data":{"files":[{"fileId":"f-e9","name":"Show.S02E09.mkv","size":999,"episodes":["S02E09"],"isVideo":true,"matchesMissing":false}],"matchedMissingCount":0}}`
		pCalls, fCalls, _, err := runScenario(t, "save_and_mount", transferAccounts, http.StatusOK, noMatch)
		if !errors.Is(err, resources.ErrTransferNotStarted) || pCalls != 1 || fCalls != 0 {
			t.Fatalf("expected ErrTransferNotStarted without fulfill call, pCalls=%d fCalls=%d err=%v", pCalls, fCalls, err)
		}
	})

	t.Run("preview 404 older FBZ degrades gracefully", func(t *testing.T) {
		pCalls, fCalls, payload, err := runScenario(t, "save_and_mount", transferAccounts, http.StatusNotFound, `{"message":"not found"}`)
		if err != nil || pCalls != 1 || fCalls != 1 {
			t.Fatalf("preview 404: pCalls=%d fCalls=%d err=%v", pCalls, fCalls, err)
		}
		if _, hasFiles := payload["selectedFiles"]; hasFiles {
			t.Fatalf("expected selectedFiles omitted on 404 fallback, got %+v", payload)
		}
		eps, _ := payload["selectedEpisodes"].([]any)
		if len(eps) != 2 || eps[0] != "S02E01" || eps[1] != "S02E02" {
			t.Fatalf("expected selectedEpisodes preserved on 404 fallback, got %+v", payload["selectedEpisodes"])
		}
	})

	t.Run("preview 500 wraps ErrTransferNotStarted without calling fulfill", func(t *testing.T) {
		pCalls, fCalls, _, err := runScenario(t, "save_and_mount", transferAccounts, http.StatusInternalServerError, `{"message":"boom"}`)
		if !errors.Is(err, resources.ErrTransferNotStarted) || pCalls != 1 || fCalls != 0 {
			t.Fatalf("expected ErrTransferNotStarted on preview 500, pCalls=%d fCalls=%d err=%v", pCalls, fCalls, err)
		}
	})
}
