package notify

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"strings"
	"sync"
	"testing"
	"time"

	"mediahub-go/internal/gateway/emby"
	"mediahub-go/internal/gateway/telegram"
	"mediahub-go/internal/platform/db"
)

type fakeMediaLookup struct {
	libByPath map[string][2]string
	enriched  *EnrichedMediaInfo
}

func (f *fakeMediaLookup) ResolveLibrary(_ context.Context, _, _, itemPath string) (string, string) {
	if f == nil {
		return "", ""
	}
	if pair, ok := f.libByPath[itemPath]; ok {
		return pair[0], pair[1]
	}
	return "", ""
}

func (f *fakeMediaLookup) EnrichLibraryEvent(_ context.Context, _, _, _, _ string) (*EnrichedMediaInfo, error) {
	if f == nil {
		return nil, nil
	}
	return f.enriched, nil
}

type recordingTGClient struct {
	mu          sync.Mutex
	defaultChat string
	messages    []telegram.SendMessageRequest
	photos      []telegram.SendPhotoRequest
	deletes     [][2]string
}

func (r *recordingTGClient) Configured() bool      { return true }
func (r *recordingTGClient) DefaultChatID() string { return r.defaultChat }
func (r *recordingTGClient) SendMessage(_ context.Context, req telegram.SendMessageRequest) (*telegram.MessageResult, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.messages = append(r.messages, req)
	return &telegram.MessageResult{MessageID: int64(len(r.messages)), ChatID: req.ChatID}, nil
}
func (r *recordingTGClient) SendPhoto(_ context.Context, req telegram.SendPhotoRequest) (*telegram.MessageResult, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.photos = append(r.photos, req)
	return &telegram.MessageResult{MessageID: int64(len(r.photos)), ChatID: req.ChatID}, nil
}
func (r *recordingTGClient) DeleteMessage(_ context.Context, chatID string, _ int64) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.deletes = append(r.deletes, [2]string{chatID, "del"})
	return nil
}

func TestLibraryNotifyChannelRoutingPosterMosaicBlockAndNoiseSuppression(t *testing.T) {
	tg := &recordingTGClient{defaultChat: "5509078392"}
	lookup := &fakeMediaLookup{
		libByPath: map[string][2]string{
			"/media/电影/沙丘.mkv":      {"lib-movies", "外语电影"},
			"/media/里番/test.mkv":    {"420047", "里番"},
			"/media/小姐姐/secret.mkv": {"218692", "小姐姐"},
			"/media/动漫/ep1.mkv":     {"lib-anime", "动漫"},
		},
		enriched: &EnrichedMediaInfo{
			LibraryID:       "lib-movies",
			LibraryName:     "外语电影",
			Title:           "沙丘",
			Year:            2021,
			CommunityRating: 8.2,
			Genres:          []string{"科幻", "冒险"},
			Overview:        "保罗·厄崔迪前往厄拉科斯星球的史诗旅程。",
			PosterBytes:     []byte{0xff, 0xd8, 0xff, 0xe0, 0x00, 0x10},
			PosterFilename:  "poster.jpg",
		},
	}

	falseVal := false
	svc := NewEngine(Config{
		LibraryNotifyBlockedLibraryIDs: []string{"218692"},
		LibraryNotifyMosaicLibraryIDs:  []string{"420047"},
		LibraryNotifyChannels:          []string{"tg_channel"},
		NotifyChannels: []ChannelTarget{
			{
				ChatID:      "-1002083717355",
				Name:        "影院",
				Enabled:     true,
				NotifyTypes: []string{"movie", "series", "episode"},
			},
		},
		EmbyLinkBase:             "https://emby.example.com",
		NotifyItemDeleted:        &falseVal,
		NotifyUserLogin:          &falseVal,
		EpisodeDebounceWindow:    50 * time.Millisecond,
		LibraryNotifyDeleteAfter: -1,
	}, Dependencies{
		Telegram:    tg,
		MediaLookup: lookup,
	})
	defer svc.Close(context.Background())

	// 1. High-noise events (pause/unpause/progress) and disabled item.deleted MUST be ignored.
	for _, evType := range []string{"playback.pause", "playback.unpause", "playback.progress", "item.deleted", "user.authenticated"} {
		res := svc.HandleEvent(context.Background(), &Event{
			Source:    SourceEmby,
			EventType: evType,
			Title:     "noise",
		})
		if res.Outcome != OutcomeIgnored {
			t.Fatalf("expected %s to be ignored, got %+v", evType, res)
		}
	}
	if len(tg.messages) != 0 || len(tg.photos) != 0 {
		t.Fatalf("expected 0 telegram calls for ignored events, got msgs=%d photos=%d", len(tg.messages), len(tg.photos))
	}

	// 2. Blocked library resolved via MediaLookup (webhook omitted LibraryId/LibraryName).
	blockedRes := svc.HandleEvent(context.Background(), &Event{
		Source:    SourceEmby,
		EventType: EventLibraryNew,
		ItemID:    "item-blocked",
		ItemName:  "Secret",
		ItemType:  "Movie",
		Path:      "/media/小姐姐/secret.mkv",
	})
	if blockedRes.Outcome != OutcomeBlocked {
		t.Fatalf("expected resolved library 218692 to be blocked, got %+v", blockedRes)
	}

	// 3. Allowed Movie -> sent as PhotoBytes to channel -1002083717355 (NOT admin DM), no spoiler.
	movieRes := svc.HandleEvent(context.Background(), &Event{
		Source:    SourceEmby,
		EventType: EventLibraryNew,
		ItemID:    "m-101",
		ItemName:  "沙丘",
		ItemType:  "Movie",
		Path:      "/media/电影/沙丘.mkv",
	})
	if movieRes.Outcome != OutcomeSent || len(tg.photos) != 1 {
		t.Fatalf("expected 1 photo sent for movie, got res=%+v photos=%d", movieRes, len(tg.photos))
	}
	p0 := tg.photos[0]
	if p0.ChatID != "-1002083717355" {
		t.Errorf("expected channel chat_id -1002083717355, got %q", p0.ChatID)
	}
	if p0.HasSpoiler {
		t.Errorf("expected normal movie photo HasSpoiler=false")
	}
	if len(p0.PhotoBytes) == 0 || !strings.Contains(p0.Caption, "⭐ 8.2") || !strings.Contains(p0.Caption, "<blockquote expandable>") {
		t.Errorf("expected rich HTML movie caption with poster bytes and expandable blockquote, got %q (bytes=%d)", p0.Caption, len(p0.PhotoBytes))
	}
	if strings.Contains(p0.Caption, "https://emby.example.com") {
		t.Errorf("expected Emby link to be in inline button, not raw caption text: %q", p0.Caption)
	}
	rm, ok := p0.ReplyMarkup.(map[string]any)
	if !ok || rm == nil {
		t.Fatalf("expected inline_keyboard ReplyMarkup, got %#v", p0.ReplyMarkup)
	}
	rows, _ := rm["inline_keyboard"].([][]map[string]any)
	if len(rows) != 1 || len(rows[0]) != 1 || rows[0][0]["text"] != "🔗 跳转详情" || rows[0][0]["url"] != "https://emby.example.com/web/index.html#!/item?id=m-101" {
		t.Errorf("unexpected inline_keyboard button: %#v", rows)
	}

	// 4. Mosaic library -> sent as PhotoBytes with HasSpoiler=true.
	lookup.enriched = &EnrichedMediaInfo{
		LibraryID:   "420047",
		LibraryName: "里番",
		Title:       "MosaicTest",
		PosterBytes: []byte{0xff, 0xd8, 0xff, 0xe0},
	}
	mosaicRes := svc.HandleEvent(context.Background(), &Event{
		Source:    SourceEmby,
		EventType: EventLibraryNew,
		ItemID:    "m-mosaic",
		ItemName:  "MosaicTest",
		ItemType:  "Movie",
		Path:      "/media/里番/test.mkv",
	})
	if mosaicRes.Outcome != OutcomeSent || len(tg.photos) != 2 || !tg.photos[1].HasSpoiler {
		t.Fatalf("expected mosaic photo with HasSpoiler=true, got res=%+v photos=%+v", mosaicRes, tg.photos)
	}

	// 5. Multi-episode batch -> compacted range S01E01-E03 + Series poster to channel -1002083717355.
	lookup.enriched = &EnrichedMediaInfo{
		LibraryID:   "lib-anime",
		LibraryName: "动漫",
		SeriesID:    "s-200",
		SeriesName:  "超巡！超条前辈",
		Year:        2026,
		PosterBytes: []byte{0xff, 0xd8, 0xff, 0xe0},
	}
	for ep := 1; ep <= 3; ep++ {
		svc.HandleEvent(context.Background(), &Event{
			Source:        SourceEmby,
			EventType:     EventLibraryNew,
			ItemID:        "ep-" + string(rune('0'+ep)),
			ItemType:      "Episode",
			SeriesID:      "s-200",
			SeriesName:    "超巡！超条前辈",
			SeasonNumber:  1,
			EpisodeNumber: ep,
			Path:          "/media/动漫/ep1.mkv",
		})
	}
	if err := svc.Flush(context.Background()); err != nil {
		t.Fatalf("flush failed: %v", err)
	}
	if len(tg.photos) != 3 {
		t.Fatalf("expected 3rd photo for flushed episode batch, got %d", len(tg.photos))
	}
	p2 := tg.photos[2]
	if p2.ChatID != "-1002083717355" || !strings.Contains(p2.Caption, "S01E01-S01E03") || p2.ParseMode != "HTML" {
		t.Errorf("unexpected flushed batch photo: chat=%q mode=%q caption=%q", p2.ChatID, p2.ParseMode, p2.Caption)
	}
	rm2, _ := p2.ReplyMarkup.(map[string]any)
	rows2, _ := rm2["inline_keyboard"].([][]map[string]any)
	if len(rows2) != 1 || len(rows2[0]) != 1 || rows2[0][0]["url"] != "https://emby.example.com/web/index.html#!/item?id=s-200" {
		t.Errorf("unexpected flushed batch inline button: %#v", rows2)
	}
}

func TestNotifyTemplatePluginHTMLRendering(t *testing.T) {
	ctx := context.Background()
	mgr, err := db.Open(ctx, db.Options{DataDir: t.TempDir()})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer mgr.Close()
	mhDB := mgr.MediaHub

	_, err = mhDB.Writer.ExecContext(ctx, `
		CREATE TABLE IF NOT EXISTS plugin_state (
			plugin_id TEXT PRIMARY KEY,
			enabled INTEGER DEFAULT 0,
			config TEXT DEFAULT '{}',
			retired INTEGER DEFAULT 0,
			updated_at TEXT DEFAULT ''
		);
		INSERT OR REPLACE INTO plugin_state (plugin_id, enabled, config) VALUES (
			'notify_template',
			1,
			'{"notify_enabled":true,"style":"custom","playback_start":"▶️ <b>{username}</b> 开始播放\n📺 <b>{title}</b> ({year}){ep_info}\n🎞 {type_cn} · ⭐ {rating}\n⏳ {progress}\n📍 {location}\n📱 {client} · {device}\n🕒 {time}","playback_stop":"⏹️ <b>{username}</b> 播放结束\n📺 <b>{title}</b> ({year}){ep_info}\n⏳ 看到：{progress}\n🎞 {type_cn} · ⭐ {rating}\n📍 {location}\n📱 {client} · {device}\n🕒 {time}","library_new_episode":"<b>✅ 入库完成 · {card_title}</b>\n{divider_line}\n{episode_line}\n{rating_line}\n{genre_line}\n{region_line}\n{meta_line}\n{quality_line}\n{file_line}\n\n{overview_block}\n\n{tags_line}","library_new_item":"<b>✅ 入库完成 · {card_title}</b>\n{divider_line}\n{episode_line}\n{rating_line}\n{genre_line}\n{region_line}\n{meta_line}\n{quality_line}\n{file_line}\n\n{overview_block}\n\n{tags_line}"}'
		);
	`)
	if err != nil {
		t.Fatalf("seed plugin_state: %v", err)
	}

	tg := &recordingTGClient{defaultChat: "5509078392"}
	lookup := &fakeMediaLookup{
		libByPath: map[string][2]string{
			"/media/动漫/ep1.mkv": {"lib-anime", "动漫"},
		},
		enriched: &EnrichedMediaInfo{
			LibraryID:           "lib-anime",
			LibraryName:         "动漫",
			SeriesID:            "s-200",
			SeriesName:          "超巡！超条前辈",
			Year:                2026,
			CommunityRating:     8.4,
			Genres:              []string{"动画", "喜剧"},
			ProductionLocations: []string{"Japan"},
			Quality:             "1080p",
			VideoCodec:          "H265",
			ReleaseGroup:        "ANi",
			Overview:            "新宿东署超能力巡警的爆笑日常。",
			PosterBytes:         []byte{0xff, 0xd8, 0xff, 0xe0},
			PosterFilename:      "poster.jpg",
		},
	}

	svc := NewEngine(Config{
		LibraryNotifyChannels: []string{"tg_channel"},
		NotifyChannels: []ChannelTarget{
			{ChatID: "-1002083717355", Name: "影院", Enabled: true, NotifyTypes: []string{"movie", "series", "episode"}},
		},
		EpisodeDebounceWindow:    50 * time.Millisecond,
		LibraryNotifyDeleteAfter: -1,
	}, Dependencies{
		Telegram:    tg,
		MediaLookup: lookup,
		MediaHub:    mhDB,
	})
	defer svc.Close(ctx)

	// 1. Playback stop uses custom HTML template + ParseMode="HTML".
	pbRes := svc.HandleEvent(ctx, &Event{
		Source:          SourceEmby,
		EventType:       EventPlaybackStop,
		UserName:        "ikirito",
		ItemName:        "重新启程",
		ItemType:        "Episode",
		SeriesName:      "模范出租车",
		SeasonNumber:    2,
		EpisodeNumber:   2,
		ProductionYear:  2023,
		CommunityRating: 8.6,
		PositionTicks:   1800 * 10_000_000,
		RunTimeTicks:    3600 * 10_000_000,
		IPAddress:       "192.168.31.88",
		ClientName:      "Hills Windows",
		DeviceName:      "WIND",
	})
	if pbRes.Outcome != OutcomeSent || len(tg.messages) != 1 {
		t.Fatalf("expected 1 playback stop message, got res=%+v msgs=%d", pbRes, len(tg.messages))
	}
	m := tg.messages[0]
	if m.ParseMode != "HTML" {
		t.Errorf("expected ParseMode=HTML, got %q", m.ParseMode)
	}
	for _, want := range []string{
		"⏹️ <b>ikirito</b> 播放结束",
		"📺 <b>模范出租车</b> (2023) S02E02",
		"⏳ 看到：30:00 / 01:00:00 (50%)",
		"🎞 剧集 · ⭐ 8.6",
		"📍 局域网 (192.168.31.88)",
		"📱 Hills Windows · WIND",
	} {
		if !strings.Contains(m.Text, want) {
			t.Errorf("playback stop HTML missing %q\ngot:\n%s", want, m.Text)
		}
	}

	// 2. Library episode batch uses custom HTML card template + expandable blockquote + ParseMode="HTML".
	for ep := 1; ep <= 3; ep++ {
		svc.HandleEvent(ctx, &Event{
			Source:        SourceEmby,
			EventType:     EventLibraryNew,
			ItemID:        "ep-" + string(rune('0'+ep)),
			ItemType:      "Episode",
			SeriesID:      "s-200",
			SeriesName:    "超巡！超条前辈",
			SeasonNumber:  1,
			EpisodeNumber: ep,
			Path:          "/media/动漫/ep1.mkv",
		})
	}
	if err := svc.Flush(ctx); err != nil {
		t.Fatalf("flush: %v", err)
	}
	if len(tg.photos) != 1 {
		t.Fatalf("expected 1 photo for episode batch, got %d", len(tg.photos))
	}
	p := tg.photos[0]
	if p.ChatID != "-1002083717355" || p.ParseMode != "HTML" {
		t.Fatalf("expected channel -1002083717355 + HTML parse_mode, got chat=%q mode=%q", p.ChatID, p.ParseMode)
	}
	for _, want := range []string{
		"<b>✅ 入库完成 · 超巡！超条前辈 (2026)</b>",
		"━━━━━━━━━━━━━━",
		"📺 S01E01-S01E03 · 本次入库 3 集",
		"⭐ 评分：8.4 / 10",
		"🎭 类型：动画 / 喜剧",
		"🌏 地区：日本",
		"📚 媒体库：动漫",
		"💿 画质：1080p H265 · ANi",
		"📦 文件：3 个",
		"#超巡_超条前辈 #动画 #喜剧",
		"<b>📖 简介</b>\n<blockquote expandable>新宿东署超能力巡警的爆笑日常。</blockquote>",
	} {
		if !strings.Contains(p.Caption, want) {
			t.Errorf("library card HTML missing %q\ngot:\n%s", want, p.Caption)
		}
	}
}

func TestBuildPosterCardShrinksPosterOnLandscapeCanvas(t *testing.T) {
	// Build a valid 300x450 poster (bright red center on dark blue border).
	src := image.NewRGBA(image.Rect(0, 0, 300, 450))
	for y := 0; y < 450; y++ {
		for x := 0; x < 300; x++ {
			if x > 60 && x < 240 && y > 90 && y < 360 {
				src.SetRGBA(x, y, color.RGBA{R: 240, G: 60, B: 60, A: 255})
			} else {
				src.SetRGBA(x, y, color.RGBA{R: 20, G: 30, B: 90, A: 255})
			}
		}
	}
	var in bytes.Buffer
	if err := png.Encode(&in, src); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	out := buildPosterCard(in.Bytes())
	if len(out) == 0 {
		t.Fatalf("expected composed card bytes")
	}
	img, err := jpeg.Decode(bytes.NewReader(out))
	if err != nil {
		t.Fatalf("decode card jpeg: %v", err)
	}
	b := img.Bounds()
	if b.Dx() != posterCardWidth || b.Dy() != posterCardHeight {
		t.Fatalf("expected %dx%d canvas, got %dx%d", posterCardWidth, posterCardHeight, b.Dx(), b.Dy())
	}
	// Center pixel is the poster (bright red).
	cr, cg, cb, _ := img.At(b.Dx()/2, b.Dy()/2).RGBA()
	if cr>>8 < 180 || cg>>8 > 120 {
		t.Errorf("expected bright poster at center, got rgb(%d,%d,%d)", cr>>8, cg>>8, cb>>8)
	}
	// Far corner is darkened blurred background (dark blue), not the bright poster.
	kr, kg, kb, _ := img.At(4, 4).RGBA()
	if kr>>8 > 90 || kg>>8 > 90 {
		t.Errorf("expected dark blurred background at corner, got rgb(%d,%d,%d)", kr>>8, kg>>8, kb>>8)
	}
	// Invalid bytes fall back to nil so caller keeps the original image.
	if got := buildPosterCard([]byte{0xff, 0xd8, 0xff, 0xe0}); got != nil {
		t.Errorf("expected nil for invalid image bytes, got %d bytes", len(got))
	}
}

func TestExtractTechMetadataPathFallbackAndRegionMapping(t *testing.T) {
	info := &EnrichedMediaInfo{
		FilePath: "/media/115/115影视/电影/动画电影/八星报喜 (1988) {tmdbid=93487}/八星报喜.The.Eighth.Happiness.1988.USA.UHD.Bluray.REMUX.2160p.HEVC.DV.HDR.DTS-HD.MA.7.1.8Audio-LGNB@oSpecialCN.strm",
	}
	extractTechMetadata(info, &emby.MediaItem{})
	if info.Quality != "2160p" {
		t.Errorf("expected path-fallback Quality=2160p, got %q", info.Quality)
	}
	if info.VideoCodec != "H265" {
		t.Errorf("expected path-fallback VideoCodec=H265, got %q", info.VideoCodec)
	}
	if info.ReleaseGroup != "LGNB" {
		t.Errorf("expected path-fallback ReleaseGroup=LGNB, got %q", info.ReleaseGroup)
	}
	svc := &Service{nowFn: time.Now}
	vals := svc.buildLibraryCardValues(false, "八星报喜", "动画电影", "方家三兄弟的欢喜故事。", 1988,
		nil, &EnrichedMediaInfo{CommunityRating: 6.3, Genres: []string{"喜剧", "爱情"}, ProductionLocations: []string{"Hong Kong SAR China"}, Quality: "2160p", VideoCodec: "H265", ReleaseGroup: "LGNB"})
	if !strings.Contains(vals["region_line"], "中国香港") {
		t.Errorf("expected mapped region 中国香港, got %q", vals["region_line"])
	}
	if !strings.Contains(vals["rating_line"], "⭐ 评分：6.3 / 10") {
		t.Errorf("unexpected rating_line %q", vals["rating_line"])
	}
	if !strings.Contains(vals["meta_line"], "📚 媒体库：动画电影") {
		t.Errorf("unexpected meta_line %q", vals["meta_line"])
	}
	if !strings.Contains(vals["overview_block"], "<b>📖 简介</b>") || !strings.Contains(vals["overview_block"], "<blockquote expandable>") {
		t.Errorf("unexpected overview_block %q", vals["overview_block"])
	}
}

func TestApplyBotConfigUpdateHotReloadAndConcurrency(t *testing.T) {
	tg := &recordingTGClient{defaultChat: "100001"}
	trueVal := true
	svc := NewEngine(Config{
		EnableNotify:                     &trueVal,
		EnableLibraryNotify:              &trueVal,
		LibraryNotifyBlockedLibraryIDs:   []string{"218692"},
		LibraryNotifyMosaicLibraryIDs:    []string{"420047"},
		PlaybackNotifyExcludedLibraryIDs: []string{"pb-old"},
		LibraryNotifyChannels:            []string{"tg_channel"},
		NotifyChannels: []ChannelTarget{
			{ChatID: "-100111", Name: "旧频道", Enabled: true, NotifyTypes: []string{"movie", "episode"}},
		},
		EpisodeDebounceWindow:    -1,
		LibraryNotifyDeleteAfter: -1,
	}, Dependencies{Telegram: tg})
	defer svc.Close(context.Background())

	// Initial state: 218692 blocked, 420047 mosaic, pb-old excluded.
	if blocked, _ := svc.ShouldBlockLibraryNew(&Event{LibraryID: "218692"}); !blocked {
		t.Fatalf("expected 218692 initially blocked")
	}
	if blocked, _ := svc.ShouldBlockPlayback(&Event{LibraryID: "pb-old"}); !blocked {
		t.Fatalf("expected pb-old initially excluded")
	}

	// Hot-reload: swap blocklist, mosaic, playback excluded, route to tg_group + tg_bot with new TGChatID.
	newChatID := "998877"
	svc.ApplyBotConfigUpdate(RuntimeBotConfigUpdate{
		LibraryNotifyChannels: []string{"tg_group", "tg_bot"},
		NotifyChannels:        []ChannelTarget{{ChatID: "-100222", Name: "新频道", Enabled: true}},
		NotifyGroups:          []ChannelTarget{{ChatID: "-100999", Name: "测试群", Enabled: true}},
		TGChatID:              &newChatID,
		LibraryBlockedIDs:     []string{"lib-blocked-new"},
		LibraryMosaicIDs:      []string{"lib-movies"},
		PlaybackExcludedIDs:   []string{"pb-new"},
	})

	// 1. Blocklists & Cospuri default block.
	if blocked, _ := svc.ShouldBlockLibraryNew(&Event{LibraryID: "218692"}); blocked {
		t.Fatalf("expected 218692 unblocked after hot-reload")
	}
	if blocked, _ := svc.ShouldBlockLibraryNew(&Event{LibraryID: "lib-blocked-new"}); !blocked {
		t.Fatalf("expected lib-blocked-new blocked after hot-reload")
	}
	if blocked, _ := svc.ShouldBlockLibraryNew(&Event{LibraryName: "Cospuri"}); !blocked {
		t.Fatalf("expected built-in Cospuri block preserved after hot-reload")
	}
	if blocked, _ := svc.ShouldBlockPlayback(&Event{LibraryID: "pb-old"}); blocked {
		t.Fatalf("expected pb-old unblocked after hot-reload")
	}
	if blocked, _ := svc.ShouldBlockPlayback(&Event{LibraryID: "pb-new"}); !blocked {
		t.Fatalf("expected pb-new excluded after hot-reload")
	}

	// 2. Library.new routes to hot-reloaded tg_group (-100999) + tg_bot (998877) with spoiler=true for lib-movies.
	libRes := svc.HandleEvent(context.Background(), &Event{
		Source:      SourceEmby,
		EventType:   EventLibraryNew,
		ItemID:      "m-hot",
		ItemName:    "HotReloadMovie",
		ItemType:    "Movie",
		LibraryID:   "lib-movies",
		LibraryName: "电影",
		PosterURL:   "https://example.com/poster.jpg",
	})
	if libRes.Outcome != OutcomeSent {
		t.Fatalf("expected library.new sent, got %+v", libRes)
	}
	tg.mu.Lock()
	if len(tg.photos) != 2 {
		tg.mu.Unlock()
		t.Fatalf("expected 2 photos (tg_group + tg_bot), got %d: %+v", len(tg.photos), tg.photos)
	}
	gotChats := map[string]bool{tg.photos[0].ChatID: true, tg.photos[1].ChatID: true}
	if !gotChats["-100999"] || !gotChats["998877"] {
		tg.mu.Unlock()
		t.Fatalf("expected deliveries to -100999 and 998877, got %+v", tg.photos)
	}
	if !tg.photos[0].HasSpoiler || !tg.photos[1].HasSpoiler {
		tg.mu.Unlock()
		t.Fatalf("expected HasSpoiler=true for hot-reloaded mosaic library lib-movies")
	}
	tg.mu.Unlock()

	// 3. Playback start routes to hot-reloaded TGChatID (998877).
	pbRes := svc.HandleEvent(context.Background(), &Event{
		Source:    SourceEmby,
		EventType: EventPlaybackStart,
		UserName:  "alice",
		ItemName:  "HotReloadMovie",
		LibraryID: "lib-movies",
	})
	if pbRes.Outcome != OutcomeSent {
		t.Fatalf("expected playback.start sent, got %+v", pbRes)
	}
	tg.mu.Lock()
	if len(tg.messages) != 1 || tg.messages[0].ChatID != "998877" {
		tg.mu.Unlock()
		t.Fatalf("expected playback message to 998877, got %+v", tg.messages)
	}
	tg.mu.Unlock()

	// 4. Disable both switches via hot-reload -> both events ignored immediately.
	falseVal := false
	svc.ApplyBotConfigUpdate(RuntimeBotConfigUpdate{
		EnableNotify:        &falseVal,
		EnableLibraryNotify: &falseVal,
	})
	if res := svc.HandleEvent(context.Background(), &Event{Source: SourceEmby, EventType: EventLibraryNew, ItemName: "X", LibraryID: "lib-movies"}); res.Outcome != OutcomeIgnored || res.Reason != "library_notify_disabled" {
		t.Fatalf("expected library.new ignored after disable, got %+v", res)
	}
	if res := svc.HandleEvent(context.Background(), &Event{Source: SourceEmby, EventType: EventPlaybackStart, ItemName: "X", LibraryID: "lib-movies"}); res.Outcome != OutcomeIgnored || res.Reason != "notify_disabled" {
		t.Fatalf("expected playback.start ignored after disable, got %+v", res)
	}

	// 5. Concurrent reads and hot-reload writes must be race-free under -race.
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			for j := 0; j < 25; j++ {
				en := (j+idx)%2 == 0
				cid := "998877"
				svc.ApplyBotConfigUpdate(RuntimeBotConfigUpdate{
					EnableNotify:          &en,
					EnableLibraryNotify:   &en,
					LibraryNotifyChannels: []string{"tg_channel", "tg_group", "tg_bot"},
					NotifyChannels:        []ChannelTarget{{ChatID: "-100222", Enabled: true}},
					NotifyGroups:          []ChannelTarget{{ChatID: "-100999", Enabled: true}},
					TGChatID:              &cid,
					LibraryBlockedIDs:     []string{"blk-a"},
					LibraryMosaicIDs:      []string{"mos-a"},
					PlaybackExcludedIDs:   []string{"pb-a"},
				})
			}
		}(i)
	}
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 25; j++ {
				svc.ShouldBlockLibraryNew(&Event{LibraryID: "blk-a"})
				svc.ShouldBlockPlayback(&Event{LibraryID: "pb-a"})
				_ = svc.StatusSnapshot()
				_ = svc.HandleEvent(context.Background(), &Event{
					Source:    SourceEmby,
					EventType: EventLibraryNew,
					ItemID:    "race-item",
					ItemName:  "RaceTest",
					ItemType:  "Movie",
					LibraryID: "mos-a",
				})
			}
		}()
	}
	wg.Wait()
}
