package notify

import (
	"context"
	"strings"
	"testing"

	"mediahub-go/internal/gateway/emby"
)

type fakeWashMediaLookup struct {
	files map[string]*WashCurrentFile
}

func (f *fakeWashMediaLookup) ResolveLibrary(_ context.Context, _, _, _ string) (string, string) {
	return "", ""
}

func (f *fakeWashMediaLookup) EnrichLibraryEvent(_ context.Context, _, _, _, _ string) (*EnrichedMediaInfo, error) {
	return nil, nil
}

func (f *fakeWashMediaLookup) LookupWashCurrentFile(_ context.Context, title string, _, _ int, _ string) (*WashCurrentFile, error) {
	return f.files[title], nil
}

func TestParseFBZWashDeletedAndFormatQualityDiff(t *testing.T) {
	rawPayload := `{
		"title": "洗版替换：《星球大战：安多 S01E01–E12（共 12 集）》",
		"message": "来源：洗版自动替换\n媒体库：欧美剧\n替换旧版文件 12 个 · 已保留新版入库\n• 星球大战：安多 - S01E10 - 2160p.HEVC.TrueHD 7.1.HDR.mkv\n• 星球大战：安多 - S01E11 - 2160p.HEVC.TrueHD 7.1.HDR.mkv\n• ... 共 12 个文件",
		"event": "media.item.deleted",
		"metadata": {
			"deleteSummary": "替换旧版文件 12 个 · 已保留新版入库",
			"displayTitle": "[洗版替换] 星球大战：安多 S01E01–E12（共 12 集）",
			"event": "media.item.deleted",
			"eventTime": "2026-12-21 13:37:50",
			"isWash": true,
			"kind": "media_washed",
			"libraryName": "欧美剧",
			"purgedFiles": 12,
			"source": "洗版自动替换",
			"username": "洗版自动替换"
		}
	}`

	ev, err := ParseWebhookPayload([]byte(rawPayload))
	if err != nil {
		t.Fatalf("ParseWebhookPayload: %v", err)
	}
	if !ev.FBZDelete || !ev.IsWash {
		t.Fatalf("expected FBZDelete=true IsWash=true, got %+v", ev)
	}
	if len(ev.OldFiles) != 2 {
		t.Fatalf("expected 2 old bullet files, got %d: %#v", len(ev.OldFiles), ev.OldFiles)
	}

	svc := NewEngine(Config{DryRun: false}, Dependencies{
		MediaLookup: &fakeWashMediaLookup{
			files: map[string]*WashCurrentFile{
				"星球大战：安多": {
					BaseName:  "星球大战：安多 - S01E10 - 2160p.WEB-DL.DV.H265.DDP 5.1 Atmos.mkv",
					SizeBytes: 4666489246,
				},
			},
		},
	})
	msg := svc.formatWashDeletedMessage(context.Background(), ev)
	for _, want := range []string{
		"洗版替换：《星球大战：安多 S01E01–E12（共 12 集）》",
		"洗版前：2160p · HDR · HEVC · TrueHD 7.1",
		"洗版后：2160p · WEB-DL · DV · HEVC · DDP 5.1 Atmos (4.35 GB)",
		"旧版示例：<code>星球大战：安多 - S01E10 - 2160p.HEVC.TrueHD 7.1.HDR.mkv</code>",
		"新版示例：<code>星球大战：安多 - S01E10 - 2160p.WEB-DL.DV.H265.DDP 5.1 Atmos.mkv</code>",
		"2026-12-21 13:37:50",
	} {
		if !strings.Contains(msg, want) {
			t.Fatalf("formatted wash message missing %q\nfull message:\n%s", want, msg)
		}
	}
}

func TestParseMediaQualitySpec_StreamFallback(t *testing.T) {
	spec := ParseMediaQualitySpec("一念永恒 - S01E100 - 2160p.mp4", []emby.MediaStream{
		{Type: "Video", Codec: "hevc", Width: 3840, Height: 2160, VideoRange: "HDR"},
		{Type: "Audio", Codec: "aac", Channels: 2},
	}, 1024*1024*1024)
	got := spec.Summary()
	want := "2160p · HDR · HEVC · AAC 2.0 (1.00 GB)"
	if got != want {
		t.Fatalf("Summary() = %q, want %q", got, want)
	}
}
