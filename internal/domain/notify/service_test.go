package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"mediahub-go/internal/gateway/telegram"
	"mediahub-go/internal/gateway/wecom"
	"mediahub-go/internal/platform/logx"
)

type fakeTelegram struct {
	mu           sync.Mutex
	sentMessages []telegram.SendMessageRequest
	sentPhotos   []telegram.SendPhotoRequest
	deletedIDs   []int64
	nextMsgID    atomic.Int64
	notifyCh     chan string
	deleteCh     chan int64
}

func newFakeTelegram() *fakeTelegram {
	return &fakeTelegram{
		notifyCh: make(chan string, 32),
		deleteCh: make(chan int64, 32),
	}
}

func (f *fakeTelegram) Configured() bool      { return true }
func (f *fakeTelegram) DefaultChatID() string { return "-100999" }

func (f *fakeTelegram) SendMessage(ctx context.Context, req telegram.SendMessageRequest) (*telegram.MessageResult, error) {
	id := f.nextMsgID.Add(1)
	f.mu.Lock()
	f.sentMessages = append(f.sentMessages, req)
	f.mu.Unlock()
	f.notifyCh <- req.Text
	return &telegram.MessageResult{MessageID: id, ChatID: f.DefaultChatID()}, nil
}

func (f *fakeTelegram) SendPhoto(ctx context.Context, req telegram.SendPhotoRequest) (*telegram.MessageResult, error) {
	id := f.nextMsgID.Add(1)
	f.mu.Lock()
	f.sentPhotos = append(f.sentPhotos, req)
	f.mu.Unlock()
	f.notifyCh <- req.Caption
	return &telegram.MessageResult{MessageID: id, ChatID: f.DefaultChatID()}, nil
}

func (f *fakeTelegram) DeleteMessage(ctx context.Context, chatID string, messageID int64) error {
	f.mu.Lock()
	f.deletedIDs = append(f.deletedIDs, messageID)
	f.mu.Unlock()
	f.deleteCh <- messageID
	return nil
}

func (f *fakeTelegram) totalSent() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.sentMessages) + len(f.sentPhotos)
}

type fakeWeCom struct {
	mu    sync.Mutex
	texts []string
}

func (f *fakeWeCom) Configured() bool { return true }
func (f *fakeWeCom) SendAppMessage(ctx context.Context, req wecom.AppMessageRequest) error {
	f.mu.Lock()
	f.texts = append(f.texts, req.Content)
	f.mu.Unlock()
	return nil
}
func (f *fakeWeCom) SendWebhook(ctx context.Context, req wecom.WebhookMessageRequest) error {
	f.mu.Lock()
	f.texts = append(f.texts, req.Content)
	f.mu.Unlock()
	return nil
}
func (f *fakeWeCom) SendText(ctx context.Context, content string) error {
	f.mu.Lock()
	f.texts = append(f.texts, content)
	f.mu.Unlock()
	return nil
}
func (f *fakeWeCom) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.texts)
}

func TestCospuriDefaultBlockedAndPlaybackLibraryFilter(t *testing.T) {
	tg := newFakeTelegram()
	wc := &fakeWeCom{}

	svc := NewEngine(Config{
		LibraryNotifyBlockedLibraryIDs:   []string{"lib-blocked-99"},
		PlaybackNotifyExcludedLibraryIDs: []string{"lib-adult-88"},
		EpisodeDebounceWindow:            -1,
		LibraryNotifyDeleteAfter:         -1,
	}, Dependencies{
		Telegram: tg,
		WeCom:    wc,
	})
	defer svc.Close(context.Background())

	// 1. Default Cospuri block by LibraryName (no extra config required).
	res := svc.HandleEvent(context.Background(), &Event{
		Source:      SourceEmby,
		EventType:   EventLibraryNew,
		ItemName:    "Cospuri Set 01",
		LibraryName: "Cospuri",
	})
	if res.Outcome != OutcomeBlocked {
		t.Fatalf("expected Cospuri library.new to be blocked by default, got %+v", res)
	}

	// 2. Default Cospuri block by file path even when LibraryName is missing.
	res = svc.HandleEvent(context.Background(), &Event{
		Source:    SourceEmby,
		EventType: EventLibraryNew,
		ItemName:  "Cosplay Clip",
		Path:      "/media/115/Cospuri/2026/clip.mp4",
	})
	if res.Outcome != OutcomeBlocked {
		t.Fatalf("expected Cospuri path to be blocked by default, got %+v", res)
	}

	// 3. Explicit blocked library_id.
	res = svc.HandleEvent(context.Background(), &Event{
		Source:    SourceEmby,
		EventType: EventLibraryNew,
		ItemName:  "Secret Movie",
		LibraryID: "lib-blocked-99",
	})
	if res.Outcome != OutcomeBlocked {
		t.Fatalf("expected blocked library ID to be blocked, got %+v", res)
	}

	// 4. Playback notification excluded library_id.
	res = svc.HandleEvent(context.Background(), &Event{
		Source:    SourceEmby,
		EventType: EventPlaybackStart,
		ItemName:  "Private Video",
		UserName:  "alice",
		LibraryID: "lib-adult-88",
	})
	if res.Outcome != OutcomeBlocked {
		t.Fatalf("expected playback excluded library to be blocked, got %+v", res)
	}

	if tg.totalSent() != 0 || wc.count() != 0 {
		t.Fatalf("expected 0 external notifications for blocked libraries, got tg=%d wecom=%d", tg.totalSent(), wc.count())
	}

	// 5. Normal Movies library passes through and delivers to both Telegram and WeCom.
	res = svc.HandleEvent(context.Background(), &Event{
		Source:      SourceEmby,
		EventType:   EventLibraryNew,
		ItemType:    "Movie",
		ItemName:    "Interstellar",
		LibraryName: "Movies",
		LibraryID:   "lib-movies-1",
	})
	if res.Outcome != OutcomeSent || tg.totalSent() != 1 || wc.count() != 1 {
		t.Fatalf("expected allowed movie to send via TG+WeCom, got res=%+v tg=%d wecom=%d", res, tg.totalSent(), wc.count())
	}
}

func TestEpisodeDebounceAggregationWindowAndFlushOnClose(t *testing.T) {
	tg := newFakeTelegram()
	wc := &fakeWeCom{}

	// Use short 90ms debounce window to test the 300s aggregation semantics deterministically.
	svc := NewEngine(Config{
		EpisodeDebounceWindow:    90 * time.Millisecond,
		LibraryNotifyDeleteAfter: -1,
	}, Dependencies{
		Telegram: tg,
		WeCom:    wc,
	})

	// Send 3 episodes of the same series spaced 25ms apart (<90ms quiet window).
	for ep := 1; ep <= 3; ep++ {
		res := svc.HandleEvent(context.Background(), &Event{
			Source:        SourceEmby,
			EventType:     EventLibraryNew,
			ItemType:      "Episode",
			ItemID:        fmt.Sprintf("ep-%d", ep),
			ItemName:      fmt.Sprintf("Episode %d", ep),
			SeriesID:      "series-100",
			SeriesName:    "Severance",
			SeasonNumber:  2,
			EpisodeNumber: ep,
			LibraryName:   "TV Shows",
		})
		if res.Outcome != OutcomeAggregated {
			t.Fatalf("expected episode %d to be aggregated, got %+v", ep, res)
		}
		time.Sleep(25 * time.Millisecond)
	}

	// Wait for quiet window to fire once and collapse all 3 episodes into 1 notification.
	select {
	case msg := <-tg.notifyCh:
		if !strings.Contains(msg, "Severance") || !strings.Contains(msg, "共 3 集") || !strings.Contains(msg, "S02E01") || !strings.Contains(msg, "S02E03") {
			t.Fatalf("unexpected aggregated episode summary: %q", msg)
		}
	case <-time.After(1 * time.Second):
		t.Fatalf("timed out waiting for debounced episode batch notification")
	}

	if tg.totalSent() != 1 || wc.count() != 1 {
		t.Fatalf("expected exactly 1 aggregated send per channel, got tg=%d wecom=%d", tg.totalSent(), wc.count())
	}

	// Enqueue another episode and immediately Close() -> must flush synchronously before exit!
	svc.HandleEvent(context.Background(), &Event{
		Source:        SourceEmby,
		EventType:     EventLibraryNew,
		ItemType:      "Episode",
		ItemID:        "ep-flush-1",
		SeriesID:      "series-200",
		SeriesName:    "Andor",
		SeasonNumber:  2,
		EpisodeNumber: 1,
	})
	if err := svc.Close(context.Background()); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if tg.totalSent() != 2 {
		t.Fatalf("expected Close() to flush pending episode batch, got tg=%d", tg.totalSent())
	}
}

func TestDryRunShadowSwitchNeverCallsExternalClients(t *testing.T) {
	tg := newFakeTelegram()
	wc := &fakeWeCom{}
	var logBuf bytes.Buffer
	logger := logx.New(logx.Options{Writer: &logBuf})

	svc := NewEngine(Config{
		DryRun:                   true,
		EpisodeDebounceWindow:    40 * time.Millisecond,
		LibraryNotifyDeleteAfter: 40 * time.Millisecond,
	}, Dependencies{
		Telegram: tg,
		WeCom:    wc,
		Logger:   logger,
	})

	// 1. Movie library.new in DryRun mode.
	res := svc.HandleEvent(context.Background(), &Event{
		Source:      SourceEmby,
		EventType:   EventLibraryNew,
		ItemType:    "Movie",
		ItemName:    "Dune",
		LibraryName: "Movies",
		PosterURL:   "https://img/dune.jpg",
	})
	if res.Outcome != OutcomeDryRun || !res.DryRun {
		t.Fatalf("expected OutcomeDryRun, got %+v", res)
	}

	// 2. Episode aggregation in DryRun mode.
	svc.HandleEvent(context.Background(), &Event{
		Source:        SourceEmby,
		EventType:     EventLibraryNew,
		ItemType:      "Episode",
		ItemID:        "ep-dry-1",
		SeriesID:      "series-dry",
		SeriesName:    "Fallout",
		SeasonNumber:  1,
		EpisodeNumber: 1,
	})
	time.Sleep(100 * time.Millisecond)

	if err := svc.Close(context.Background()); err != nil {
		t.Fatalf("Close: %v", err)
	}

	if tg.totalSent() != 0 || wc.count() != 0 {
		t.Fatalf("DryRun MUST NEVER call external TG/WeCom clients, got tg=%d wecom=%d", tg.totalSent(), wc.count())
	}
	stats := svc.Stats()
	if stats.DryRunSent != 2 || stats.DryRunDeleted != 2 {
		t.Fatalf("expected DryRunSent=2 and DryRunDeleted=2, got %+v", stats)
	}
	if len(svc.RecentDeliveries()) < 2 {
		t.Fatalf("expected delivery records captured in DryRun mode, got %d", len(svc.RecentDeliveries()))
	}
}

func TestAutoDeleteQueueCallsTelegramDeleteMessage(t *testing.T) {
	tg := newFakeTelegram()

	svc := NewEngine(Config{
		EpisodeDebounceWindow:    -1,
		LibraryNotifyDeleteAfter: 60 * time.Millisecond,
	}, Dependencies{
		Telegram: tg,
	})
	defer svc.Close(context.Background())

	res := svc.HandleEvent(context.Background(), &Event{
		Source:      SourceEmby,
		EventType:   EventLibraryNew,
		ItemType:    "Movie",
		ItemName:    "Temporary Alert Movie",
		LibraryName: "Movies",
	})
	if res.Outcome != OutcomeSent {
		t.Fatalf("expected sent outcome, got %+v", res)
	}

	select {
	case deletedID := <-tg.deleteCh:
		if deletedID != 1 {
			t.Fatalf("expected deleted message_id=1, got %d", deletedID)
		}
	case <-time.After(1 * time.Second):
		t.Fatalf("timed out waiting for auto-delete queue to invoke Telegram DeleteMessage")
	}

	// Wait briefly for stats increment after deleteCh send.
	deadline := time.Now().Add(500 * time.Millisecond)
	for time.Now().Before(deadline) {
		if svc.Stats().Deleted == 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if svc.Stats().Deleted != 1 {
		t.Fatalf("expected stats.Deleted=1, got %+v", svc.Stats())
	}
}

func TestWebhookAuthMiddlewareAllThreeModesAndReplayProtection(t *testing.T) {
	const token = "webhook-auth-secret-2026"
	fixedNow := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)

	var lastMode string
	var lastQuery string
	mw := WebhookAuthMiddleware(WebhookAuthConfig{
		Token:            token,
		AllowQueryToken:  true,
		MaxTimestampSkew: 300 * time.Second,
		NowFunc:          func() time.Time { return fixedNow },
	})
	h := mw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lastMode = r.Header.Get("X-EP-Webhook-Auth-Mode")
		lastQuery = r.URL.RawQuery
		w.WriteHeader(http.StatusOK)
	}))

	// 1. Header X-Webhook-Token (valid)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/webhook", strings.NewReader(`{}`))
	req.Header.Set("X-Webhook-Token", token)
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || lastMode != "header" {
		t.Fatalf("expected header auth 200 mode=header, got code=%d mode=%q", rec.Code, lastMode)
	}

	// 2. Header X-Webhook-Token (wrong -> 403)
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/v1/webhook", strings.NewReader(`{}`))
	req.Header.Set("X-Webhook-Token", "wrong-token")
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for bad header token, got %d", rec.Code)
	}

	// 3. HMAC-SHA256 valid signature
	body := []byte(`{"Event":"library.new","Title":"Signed"}`)
	ts := strconv.FormatInt(fixedNow.Unix(), 10)
	sig := ComputeWebhookSignature(token, ts, body)

	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/v1/webhook", bytes.NewReader(body))
	req.Header.Set("X-Webhook-Timestamp", ts)
	req.Header.Set("X-Webhook-Signature", "sha256="+sig)
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || lastMode != "signature" {
		t.Fatalf("expected HMAC auth 200 mode=signature, got code=%d mode=%q", rec.Code, lastMode)
	}

	// 4. HMAC-SHA256 replay of identical (ts, sig) -> 403!
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/v1/webhook", bytes.NewReader(body))
	req.Header.Set("X-Webhook-Timestamp", ts)
	req.Header.Set("X-Webhook-Signature", "sha256="+sig)
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for replayed HMAC signature, got %d", rec.Code)
	}

	// 5. HMAC-SHA256 expired timestamp (>300s old) -> 403!
	oldTS := strconv.FormatInt(fixedNow.Add(-305*time.Second).Unix(), 10)
	oldSig := ComputeWebhookSignature(token, oldTS, body)
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/v1/webhook", bytes.NewReader(body))
	req.Header.Set("X-Webhook-Timestamp", oldTS)
	req.Header.Set("X-Webhook-Signature", oldSig)
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for expired HMAC timestamp, got %d", rec.Code)
	}

	// 6. Loopback query ?token= allowed on loopback & strips token from query!
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/v1/webhook?token="+token+"&src=emby", bytes.NewReader(body))
	req.RemoteAddr = "127.0.0.1:50001"
	req = req.WithContext(context.WithValue(req.Context(), http.LocalAddrContextKey, &net.TCPAddr{IP: net.ParseIP("127.0.0.1"), Port: 10307}))
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || lastMode != "query" || strings.Contains(lastQuery, "token") || lastQuery != "src=emby" {
		t.Fatalf("expected loopback query auth 200 + stripped token, got code=%d mode=%q query=%q", rec.Code, lastMode, lastQuery)
	}

	// 7. Query ?token= rejected for non-loopback client!
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/v1/webhook?token="+token, bytes.NewReader(body))
	req.RemoteAddr = "192.168.31.50:50002"
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-loopback query token, got %d", rec.Code)
	}
}

func TestNotifyRouterEndpointsAndMultipartAndMoviePilot(t *testing.T) {
	const token = "router-tok-123"
	tg := newFakeTelegram()
	svc := NewEngine(Config{
		DryRun:             false,
		WebhookAuthEnabled: true,
		WebhookAuth: WebhookAuthConfig{
			Token:           token,
			AllowQueryToken: false,
		},
		EpisodeDebounceWindow:    -1,
		LibraryNotifyDeleteAfter: -1,
	}, Dependencies{
		Telegram: tg,
	})
	defer svc.Close(context.Background())

	router := svc.Routes()

	// 1. POST /api/v1/webhook with multipart/form-data ("data" field) like Emby Webhooks plugin.
	var mpBuf bytes.Buffer
	mw := multipart.NewWriter(&mpBuf)
	_ = mw.WriteField("data", `{"Event":"playback.start","User":{"Name":"ikirito"},"Item":{"Name":"Matrix","Type":"Movie","LibraryName":"Movies"}}`)
	_ = mw.Close()

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/webhook", &mpBuf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("X-Webhook-Token", token)
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for multipart Emby webhook, got %d body=%s", rec.Code, rec.Body.String())
	}

	// 2. POST /api/v1/webhook with MoviePilot JSON event.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/v1/webhook", strings.NewReader(`{"source":"moviepilot","type":"moviepilot.download","title":"Oppenheimer 4K","text":"Download completed"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Webhook-Token", token)
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for MoviePilot webhook, got %d body=%s", rec.Code, rec.Body.String())
	}

	// 3. POST /api/notify/test
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/notify/test", strings.NewReader(`{"title":"Ping Test"}`))
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on /api/notify/test, got %d body=%s", rec.Code, rec.Body.String())
	}

	// 4. GET /api/notify/status
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/notify/status", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on /api/notify/status, got %d", rec.Code)
	}
	var status map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &status); err != nil {
		t.Fatalf("unmarshal status: %v", err)
	}
	if status["domain"] != DomainName || status["telegram_configured"] != true {
		t.Fatalf("unexpected /api/notify/status payload: %v", status)
	}
	if tg.totalSent() != 3 {
		t.Fatalf("expected 3 total Telegram deliveries (multipart + moviepilot + test), got %d", tg.totalSent())
	}
}
