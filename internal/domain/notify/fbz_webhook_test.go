package notify

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

const (
	fbzMovieUUID   = "232db8f4-3ea3-448d-ad5e-dfceb9d75e3a"
	fbzSeriesUUID  = "b2822a1b-717d-4184-bf45-94bb2bf819c7"
	fbzEpisodeUUID = "4ba0b0f4-0430-4556-aef3-4f8b0abe4931"
)

func TestFBZRequestSyncReceivesLibraryArrivalIdentity(t *testing.T) {
	svc, _ := newFBZTestService(t, time.Second)
	var ids []int64
	var titles []string
	svc.AttachFBZRequestLibraryAdded(func(mediaType string, tmdbID int64, title string) {
		if mediaType != "movie" {
			t.Errorf("arrival media type=%q", mediaType)
		}
		ids, titles = append(ids, tmdbID), append(titles, title)
	})
	event, err := ParseWebhookPayload(fbZPayload("media.movie.added", map[string]any{
		"itemId": fbzMovieUUID, "title": "Fixture Movie", "tmdb_id": "4231",
	}))
	if err != nil {
		t.Fatal(err)
	}
	svc.HandleEvent(context.Background(), event)
	if len(ids) != 1 || ids[0] != 4231 || titles[0] != "Fixture Movie" {
		t.Fatalf("webhook identity: ids=%v titles=%v", ids, titles)
	}
}

func fbZPayload(event string, metadata map[string]any) []byte {
	raw := map[string]any{
		"specVersion": "1.0",
		"event":       event,
		"timestamp":   1796600000,
		"targetName":  "MediaHub 入库桥接",
		"requestId":   "9a7b4f12-3c5d-4e89-a123-456789abcdef",
		"level":       "info",
		"channel":     event,
		"title":       "《FX战士久留美》 (2026)",
		"message":     "FBZ test payload",
		"metadata":    metadata,
	}
	body, err := json.Marshal(raw)
	if err != nil {
		panic(err)
	}
	return body
}

func newFBZTestService(t *testing.T, debounce time.Duration) (*Service, *recordingTGClient) {
	t.Helper()
	tg := &recordingTGClient{defaultChat: "-100999"}
	svc := NewEngine(Config{
		LibraryNotifyBlockedLibraryNames: []string{"小姐姐"},
		LibraryNotifyChannels:            []string{"tg_channel"},
		NotifyChannels: []ChannelTarget{{
			ChatID:      "-1002083717355",
			Name:        "影院",
			Enabled:     true,
			NotifyTypes: []string{"movie", "series", "episode"},
		}},
		EmbyLinkBase:             "https://fbz.example.net",
		EmbyLinkStyle:            "fbz",
		EpisodeDebounceWindow:    debounce,
		LibraryNotifyDeleteAfter: -1,
	}, Dependencies{
		Telegram:    tg,
		MediaLookup: &fakeMediaLookup{},
	})
	t.Cleanup(func() { _ = svc.Close(context.Background()) })
	return svc, tg
}

func inlineButtonURL(t *testing.T, markup any) string {
	t.Helper()
	rm, ok := markup.(map[string]any)
	if !ok {
		t.Fatalf("expected inline keyboard markup, got %#v", markup)
	}
	rows, ok := rm["inline_keyboard"].([][]map[string]any)
	if !ok || len(rows) != 1 || len(rows[0]) != 1 {
		t.Fatalf("unexpected inline keyboard: %#v", rm)
	}
	url, _ := rows[0][0]["url"].(string)
	return url
}

func TestFBZMovieAddedParsingAndFBZLink(t *testing.T) {
	body := fbZPayload("media.movie.added", map[string]any{
		"kind":         "movie_added",
		"event":        "media.movie.added",
		"itemId":       fbzMovieUUID,
		"title":        "Movie Title",
		"displayTitle": "Movie Title",
		"year":         2024,
		"rating":       8.9,
		"overview":     "An FBZ movie overview.",
		"imageUrl":     "https://image.tmdb.org/t/p/w1280/poster.jpg",
		"libraryId":    13,
		"libraryName":  "电影",
		"mediaType":    "电影",
		"isAdult":      false,
	})

	ev, err := ParseWebhookPayload(body)
	if err != nil {
		t.Fatalf("parse fbz movie webhook: %v", err)
	}
	if ev.Source != SourceEmby || ev.EventType != EventLibraryNew {
		t.Fatalf("unexpected source/event: source=%q event=%q", ev.Source, ev.EventType)
	}
	if ev.ItemType != "Movie" || ev.ItemID != fbzMovieUUID {
		t.Fatalf("unexpected movie item: type=%q id=%q", ev.ItemType, ev.ItemID)
	}
	if ev.ItemName != "Movie Title" || ev.LibraryName != "电影" || ev.LibraryID != "" {
		t.Fatalf("unexpected metadata mapping: %+v", ev)
	}
	if ev.ProductionYear != 2024 || ev.CommunityRating != 8.9 || ev.Overview == "" || ev.PosterURL == "" {
		t.Fatalf("missing rich metadata: %+v", ev)
	}

	svc, tg := newFBZTestService(t, -1)
	res := svc.HandleEvent(context.Background(), ev)
	if res.Outcome != OutcomeSent {
		t.Fatalf("expected movie notification sent, got %+v", res)
	}
	if len(tg.photos) != 1 {
		t.Fatalf("expected one movie photo, got %d", len(tg.photos))
	}
	wantURL := "https://fbz.example.net/movie/" + fbzMovieUUID
	if got := inlineButtonURL(t, tg.photos[0].ReplyMarkup); got != wantURL {
		t.Fatalf("movie button url = %q, want %q", got, wantURL)
	}
}

func TestFBZMovieBlockedByLibraryNameWithNumericLibraryID(t *testing.T) {
	cases := []struct {
		name      string
		library   string
		libraryID int
	}{
		{name: "cospuri default block", library: "Cospuri", libraryID: 15},
		{name: "explicit blocked name", library: "小姐姐", libraryID: 13},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body := fbZPayload("media.movie.added", map[string]any{
				"kind":         "movie_added",
				"itemId":       fbzMovieUUID,
				"title":        "Blocked Movie",
				"displayTitle": "Blocked Movie",
				"libraryId":    tc.libraryID,
				"libraryName":  tc.library,
			})
			ev, err := ParseWebhookPayload(body)
			if err != nil {
				t.Fatalf("parse blocked movie: %v", err)
			}
			if ev.LibraryID != "" {
				t.Fatalf("numeric FBZ libraryId must not become LibraryID, got %q", ev.LibraryID)
			}

			svc, tg := newFBZTestService(t, 30*time.Millisecond)
			res := svc.HandleEvent(context.Background(), ev)
			if res.Outcome != OutcomeBlocked {
				t.Fatalf("expected blocked outcome for %q, got %+v", tc.library, res)
			}
			if len(tg.messages) != 0 || len(tg.photos) != 0 {
				t.Fatalf("blocked movie must not notify Telegram, msgs=%d photos=%d", len(tg.messages), len(tg.photos))
			}
		})
	}
}

func TestFBZEpisodeAddedParsingAndSeriesLink(t *testing.T) {
	baseMeta := map[string]any{
		"kind":           "episode_added",
		"seriesPublicId": fbzSeriesUUID,
		"itemIds":        []string{fbzEpisodeUUID},
		"dedupeKeys":     []string{"ep:tmdb:311842:s1e12"},
		"seriesTitle":    "FX战士久留美",
		"displayTitle":   "FX战士久留美",
		"seasonNumber":   1,
		"episodeRange":   "E12",
		"episodeCount":   1,
		"imageUrl":       "https://image.tmdb.org/t/p/w1280/episode.jpg",
		"libraryId":      3,
		"libraryName":    "动漫",
	}
	ev, err := ParseWebhookPayload(fbZPayload("media.episode.added", baseMeta))
	if err != nil {
		t.Fatalf("parse fbz episode webhook: %v", err)
	}
	if ev.EventType != EventLibraryNew || ev.ItemType != "Episode" {
		t.Fatalf("unexpected event/item: event=%q type=%q", ev.EventType, ev.ItemType)
	}
	if ev.SeriesID != fbzSeriesUUID || ev.ItemID != fbzEpisodeUUID || ev.SeasonNumber != 1 || ev.EpisodeNumber != 12 {
		t.Fatalf("unexpected episode mapping: %+v", ev)
	}
	if ev.SeriesName != "FX战士久留美" || ev.LibraryName != "动漫" || ev.LibraryID != "" {
		t.Fatalf("unexpected episode metadata: %+v", ev)
	}

	svc, tg := newFBZTestService(t, -1)
	res := svc.HandleEvent(context.Background(), ev)
	if res.Outcome != OutcomeSent {
		t.Fatalf("expected single episode notification sent, got %+v", res)
	}
	if len(tg.photos) != 1 {
		t.Fatalf("expected one episode photo, got %d", len(tg.photos))
	}
	wantURL := "https://fbz.example.net/tv/" + fbzSeriesUUID
	if got := inlineButtonURL(t, tg.photos[0].ReplyMarkup); got != wantURL {
		t.Fatalf("episode button url = %q, want %q", got, wantURL)
	}

	delete(baseMeta, "seriesPublicId")
	baseMeta["imagePath"] = "/Items/" + fbzSeriesUUID + "/Images/Primary"
	ev2, err := ParseWebhookPayload(fbZPayload("media.episode.added", baseMeta))
	if err != nil {
		t.Fatalf("parse fbz episode webhook with image path: %v", err)
	}
	if ev2.SeriesID != fbzSeriesUUID {
		t.Fatalf("series id fallback from imagePath = %q, want %q", ev2.SeriesID, fbzSeriesUUID)
	}
}

func TestFBZEpisodesDigestExpandsIntoDebouncedBatch(t *testing.T) {
	dedupeKeys := make([]string, 0, 8)
	itemIDs := make([]string, 0, 8)
	for ep := 1; ep <= 8; ep++ {
		dedupeKeys = append(dedupeKeys, "ep:tmdb:335154:s1e"+strconv.Itoa(ep))
		itemIDs = append(itemIDs, fbzEpisodeUUID+"-"+strconv.Itoa(ep))
	}
	body := fbZPayload("media.library.digest", map[string]any{
		"kind":           "episodes_digest",
		"itemIds":        itemIDs,
		"dedupeKeys":     dedupeKeys,
		"seriesPublicId": fbzSeriesUUID,
		"seriesTitle":    "FX战士久留美",
		"displayTitle":   "FX战士久留美",
		"seasonNumber":   1,
		"episodeRange":   "E01-E08",
		"episodeCount":   8,
		"imageUrl":       "https://image.tmdb.org/t/p/w1280/digest.jpg",
		"libraryId":      3,
		"libraryName":    "动漫",
	})

	events, err := ParseWebhookEvents(body)
	if err != nil {
		t.Fatalf("parse fbz digest: %v", err)
	}
	if len(events) != 8 {
		t.Fatalf("expected 8 expanded events, got %d", len(events))
	}
	for i, ev := range events {
		if ev.EventType != EventLibraryNew || ev.ItemType != "Episode" {
			t.Fatalf("event %d unexpected type=%q item=%q", i, ev.EventType, ev.ItemType)
		}
		if ev.SeriesID != fbzSeriesUUID || ev.SeasonNumber != 1 || ev.EpisodeNumber != i+1 {
			t.Fatalf("event %d unexpected episode mapping: %+v", i, ev)
		}
		if ev.ItemID != itemIDs[i] {
			t.Fatalf("event %d item id = %q, want %q", i, ev.ItemID, itemIDs[i])
		}
	}

	svc, tg := newFBZTestService(t, 40*time.Millisecond)
	for _, ev := range events {
		res := svc.HandleEvent(context.Background(), ev)
		if res.Outcome != OutcomeAggregated {
			t.Fatalf("expected episode aggregation, got %+v", res)
		}
	}
	waitForFBZBatchPhoto(t, tg)
	if len(tg.photos) != 1 {
		t.Fatalf("expected one aggregated photo, got %d", len(tg.photos))
	}
	photo := tg.photos[0]
	if !strings.Contains(photo.Caption, "S01E01-S01E08") {
		t.Fatalf("expected aggregated range in caption, got %q", photo.Caption)
	}
	wantURL := "https://fbz.example.net/tv/" + fbzSeriesUUID
	if got := inlineButtonURL(t, photo.ReplyMarkup); got != wantURL {
		t.Fatalf("digest button url = %q, want %q", got, wantURL)
	}
}

func TestFBZIgnoredNoiseEvents(t *testing.T) {
	cases := []struct {
		name  string
		event string
		kind  string
	}{
		{name: "series batch digest", event: "media.library.digest", kind: "series_batch_digest"},
		{name: "scan started", event: "library.scan.started"},
		{name: "scan completed", event: "library.scan.completed"},
		{name: "scan digest", event: "library.scan.digest"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			metadata := map[string]any{"kind": tc.kind, "libraryName": "动漫"}
			if tc.kind == "" {
				metadata = map[string]any{"libraryName": "动漫"}
			}
			ev, err := ParseWebhookPayload(fbZPayload(tc.event, metadata))
			if err != nil {
				t.Fatalf("parse noise event: %v", err)
			}
			svc, tg := newFBZTestService(t, 30*time.Millisecond)
			res := svc.HandleEvent(context.Background(), ev)
			if res.Outcome != OutcomeIgnored {
				t.Fatalf("expected ignored outcome, got %+v", res)
			}
			if len(tg.messages) != 0 || len(tg.photos) != 0 {
				t.Fatalf("noise event must not notify, msgs=%d photos=%d", len(tg.messages), len(tg.photos))
			}
		})
	}
}

func TestFBZNotificationTestMapsToSystemTest(t *testing.T) {
	ev, err := ParseWebhookPayload(fbZPayload("notification.test", map[string]any{"kind": "test"}))
	if err != nil {
		t.Fatalf("parse notification.test: %v", err)
	}
	if ev.EventType != EventSystemNotificationTest {
		t.Fatalf("event = %q, want %q", ev.EventType, EventSystemNotificationTest)
	}
}

func TestFBZWebhookHTTPDigestEndpoint(t *testing.T) {
	dedupeKeys := []string{"ep:tmdb:335154:s1e1", "ep:tmdb:335154:s1e2"}
	itemIDs := []string{"item-1", "item-2"}
	body := fbZPayload("media.library.digest", map[string]any{
		"kind":           "episodes_digest",
		"seriesPublicId": fbzSeriesUUID,
		"seriesTitle":    "FX战士久留美",
		"dedupeKeys":     dedupeKeys,
		"itemIds":        itemIDs,
		"seasonNumber":   1,
		"episodeRange":   "E01-E02",
		"imageUrl":       "https://image.tmdb.org/t/p/w1280/digest.jpg",
		"libraryName":    "动漫",
	})
	svc, tg := newFBZTestService(t, 30*time.Millisecond)
	arrivals := 0
	svc.AttachFBZRequestLibraryAdded(func(mediaType string, _ int64, title string) {
		arrivals++
		if mediaType != "tv" || title != "FX战士久留美" {
			t.Errorf("wrong digest arrival: type=%q title=%q", mediaType, title)
		}
	})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/webhook", strings.NewReader(string(body)))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	svc.handleWebhookHTTP(rec, req)
	if arrivals != 1 {
		t.Fatalf("expanded digest submitted %d arrivals", arrivals)
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("expected HTTP 200, got %d body=%s", rec.Code, rec.Body.String())
	}

	var payload struct {
		Status string         `json:"status"`
		Result DispatchResult `json:"result"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode webhook response: %v body=%s", err, rec.Body.String())
	}
	if payload.Status != "ok" || payload.Result.Outcome != OutcomeAggregated {
		t.Fatalf("unexpected webhook response: %+v", payload)
	}

	waitForFBZBatchPhoto(t, tg)
	photo := tg.photos[0]
	if !strings.Contains(photo.Caption, "S01E01-S01E02") {
		t.Fatalf("expected aggregated range in caption, got %q", photo.Caption)
	}
	wantURL := "https://fbz.example.net/tv/" + fbzSeriesUUID
	if got := inlineButtonURL(t, photo.ReplyMarkup); got != wantURL {
		t.Fatalf("digest button url = %q, want %q", got, wantURL)
	}
}

func waitForFBZBatchPhoto(t *testing.T, tg *recordingTGClient) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tg.mu.Lock()
		count := len(tg.photos)
		tg.mu.Unlock()
		if count >= 1 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for flushed FBZ digest batch photo")
}

func TestFBZWebhookHostingRequestDispatchesWithoutChannelNoise(t *testing.T) {
	body := fbZPayload(EventFBZRequestCreated, map[string]any{
		"requestId": "3bc66b41-3392-4c3c-92a6-b1c89149a305",
		"tmdbId":    279405,
		"title":     "心诉",
	})
	svc, tg := newFBZTestService(t, 30*time.Millisecond)
	var gotEvent, gotReqID, gotTitle string
	var gotTMDB int64
	svc.AttachFBZRequestEvent(func(evType, reqID string, tmdbID int64, title string) {
		gotEvent, gotReqID, gotTMDB, gotTitle = evType, reqID, tmdbID, title
	})

	req := httptest.NewRequest(http.MethodPost, "/api/v1/webhook", strings.NewReader(string(body)))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	svc.handleWebhookHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected HTTP 200, got %d body=%s", rec.Code, rec.Body.String())
	}
	if gotEvent != EventFBZRequestCreated || gotReqID != "3bc66b41-3392-4c3c-92a6-b1c89149a305" || gotTMDB != 279405 || gotTitle != "心诉" {
		t.Fatalf("callback got (%q, %q, %d, %q)", gotEvent, gotReqID, gotTMDB, gotTitle)
	}
	tg.mu.Lock()
	defer tg.mu.Unlock()
	if len(tg.messages) != 0 || len(tg.photos) != 0 {
		t.Fatalf("expected zero TG channel spam for hosting.request webhook, got msgs=%d photos=%d", len(tg.messages), len(tg.photos))
	}
}

func TestFBZGraceFallbackEpisodeAddedParsesCleanSeriesAndNoDuplicateCode(t *testing.T) {
	body := fbZPayload("media.episode.added", map[string]any{
		"kind":           "episode_added",
		"seriesPublicId": fbzSeriesUUID,
		"displayTitle":   "凡人修仙传 S03E02",
		"overview":       "",
		"imageUrl":       "https://image.tmdb.org/t/p/w1280/fanren.jpg",
		"libraryName":    "动漫",
	})

	ev, err := ParseWebhookPayload(body)
	if err != nil {
		t.Fatalf("parse grace fallback episode webhook: %v", err)
	}
	if ev.EventType != EventLibraryNew || ev.ItemType != "Episode" {
		t.Fatalf("unexpected event/item: event=%q type=%q", ev.EventType, ev.ItemType)
	}
	if ev.SeriesName != "凡人修仙传" {
		t.Fatalf("SeriesName = %q, want %q", ev.SeriesName, "凡人修仙传")
	}
	if ev.SeasonNumber != 3 || !ev.SeasonKnown || ev.EpisodeNumber != 2 {
		t.Fatalf("unexpected S/E: season=%d known=%v ep=%d", ev.SeasonNumber, ev.SeasonKnown, ev.EpisodeNumber)
	}
	if ev.SeriesID != fbzSeriesUUID {
		t.Fatalf("SeriesID = %q, want %q", ev.SeriesID, fbzSeriesUUID)
	}

	// Single immediate dispatch (OutcomeSent)
	svc, tg := newFBZTestService(t, -1)
	res := svc.HandleEvent(context.Background(), ev)
	if res.Outcome != OutcomeSent {
		t.Fatalf("expected OutcomeSent, got %+v", res)
	}
	if len(tg.photos) != 1 {
		t.Fatalf("expected 1 photo, got %d (msgs=%d)", len(tg.photos), len(tg.messages))
	}
	if !strings.Contains(tg.photos[0].Caption, "凡人修仙传") {
		t.Fatalf("caption missing series name: %q", tg.photos[0].Caption)
	}
	if count := strings.Count(tg.photos[0].Caption, "S03E02"); count != 1 {
		t.Fatalf("expected S03E02 once in single caption, got count=%d caption=%q", count, tg.photos[0].Caption)
	}
	wantURL := "https://fbz.example.net/tv/" + fbzSeriesUUID
	if got := inlineButtonURL(t, tg.photos[0].ReplyMarkup); got != wantURL {
		t.Fatalf("button url = %q, want %q", got, wantURL)
	}

	// Debounced episode batch dispatch must also avoid duplicating S03E02
	svcBatch, tgBatch := newFBZTestService(t, 30*time.Millisecond)
	batchRes := svcBatch.HandleEvent(context.Background(), ev)
	if batchRes.Outcome != OutcomeAggregated {
		t.Fatalf("expected OutcomeAggregated, got %+v", batchRes)
	}
	waitForFBZBatchPhoto(t, tgBatch)
	if !strings.Contains(tgBatch.photos[0].Caption, "凡人修仙传") {
		t.Fatalf("batch caption missing series name: %q", tgBatch.photos[0].Caption)
	}
	if count := strings.Count(tgBatch.photos[0].Caption, "S03E02"); count != 1 {
		t.Fatalf("expected S03E02 once in batch caption, got count=%d caption=%q", count, tgBatch.photos[0].Caption)
	}
}

func TestFBZGraceFallbackEpisodesDigestExpandsAndTriggersLibraryAdded(t *testing.T) {
	body := fbZPayload("media.library.digest", map[string]any{
		"kind":           "episodes_digest",
		"seriesPublicId": fbzSeriesUUID,
		"dedupeKeys":     []string{"series:abc:s03e02"},
		"seriesTitle":    "凡人修仙传",
		"displayTitle":   "凡人修仙传 S03E02",
		"overview":       "",
		"imageUrl":       "https://image.tmdb.org/t/p/w1280/fanren.jpg",
		"libraryName":    "动漫",
	})

	events, err := ParseWebhookEvents(body)
	if err != nil {
		t.Fatalf("parse fallback episodes_digest: %v", err)
	}
	if len(events) != 1 {
		t.Fatalf("expected 1 expanded event, got %d", len(events))
	}
	if events[0].SeriesName != "凡人修仙传" || events[0].SeasonNumber != 3 || events[0].EpisodeNumber != 2 {
		t.Fatalf("unexpected expanded fallback event: %+v", events[0])
	}

	svc, tg := newFBZTestService(t, 30*time.Millisecond)
	var arrivals []string
	svc.AttachFBZRequestLibraryAdded(func(mediaType string, _ int64, title string) {
		arrivals = append(arrivals, mediaType+":"+title)
	})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/webhook", strings.NewReader(string(body)))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	svc.handleWebhookHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected HTTP 200, got %d body=%s", rec.Code, rec.Body.String())
	}
	if len(arrivals) != 1 || arrivals[0] != "tv:凡人修仙传" {
		t.Fatalf("unexpected AttachFBZRequestLibraryAdded calls: %v", arrivals)
	}

	waitForFBZBatchPhoto(t, tg)
	if !strings.Contains(tg.photos[0].Caption, "凡人修仙传") {
		t.Fatalf("digest caption missing series name: %q", tg.photos[0].Caption)
	}
	if count := strings.Count(tg.photos[0].Caption, "S03E02"); count != 1 {
		t.Fatalf("expected S03E02 once in digest caption, got count=%d caption=%q", count, tg.photos[0].Caption)
	}
}

func TestFBZEpisodeExplicitSeasonAndEpisodeNumberFallback(t *testing.T) {
	body := fbZPayload("media.episode.added", map[string]any{
		"kind":           "episode_added",
		"seriesPublicId": fbzSeriesUUID,
		"itemId":         fbzEpisodeUUID,
		"seriesTitle":    "凡人修仙传",
		"displayTitle":   "凡人修仙传",
		"seasonNumber":   3,
		"episodeNumber":  2,
		"libraryName":    "动漫",
	})

	ev, err := ParseWebhookPayload(body)
	if err != nil {
		t.Fatalf("parse explicit seasonNumber/episodeNumber webhook: %v", err)
	}
	if ev.EventType != EventLibraryNew || ev.ItemType != "Episode" {
		t.Fatalf("unexpected event/item: event=%q type=%q", ev.EventType, ev.ItemType)
	}
	if ev.SeriesName != "凡人修仙传" || ev.SeasonNumber != 3 || !ev.SeasonKnown || ev.EpisodeNumber != 2 {
		t.Fatalf("unexpected episode fields: %+v", ev)
	}
	if ev.ItemID != fbzEpisodeUUID {
		t.Fatalf("ItemID = %q, want %q", ev.ItemID, fbzEpisodeUUID)
	}
}
