package community_test

// quick_import_verify_test.go covers the pure verification helpers ported from
// season_preview.py / gaps.py / admin_quick_approval.py: title season parsing,
// episode parsing, inventory guards, and the approved-file verification rules.

import (
	"context"
	"strings"
	"testing"

	"mediahub-go/internal/domain/community"
)

func TestExplicitTitleSeasonsParsing(t *testing.T) {
	cases := []struct {
		title string
		want  []int
	}{
		{"Show.S01E01.mkv", []int{1}},
		{"Show S02E05 1080p", []int{2}},
		{"Show.Season.03.1080p.mkv", []int{3}},
		{"某某剧 第4季 全10集", []int{4}},
		{"Show.S01-S03.1080p", []int{1, 2, 3}},
		{"Show.Season.1-2.Complete", []int{1, 2}},
		{"某剧 第一二季合集", []int{1, 2}}, // 中文数字序列逐字展开（legacy 同行为）
		{"Show.2023.1080p.mkv", nil},
		{"xs01", nil}, // 边界保护：前置字母不算季号
	}
	for _, tc := range cases {
		got := community.ExplicitTitleSeasons(tc.title)
		if tc.want == nil {
			if len(got) != 0 {
				t.Errorf("%q: expected no seasons, got %v", tc.title, got)
			}
			continue
		}
		if len(got) != len(tc.want) {
			t.Errorf("%q: expected %v, got %v", tc.title, tc.want, got)
			continue
		}
		for i := range got {
			if got[i] != tc.want[i] {
				t.Errorf("%q: expected %v, got %v", tc.title, tc.want, got)
				break
			}
		}
	}
	// 中文数字季号（一二季）应展开为 [1,2]。
	if got := community.ExplicitTitleSeasons("某剧 一二季全集"); len(got) != 2 || got[0] != 1 || got[1] != 2 {
		t.Errorf("CN seasons: expected [1 2], got %v", got)
	}
}

func TestSeasonEpisodeFromTextParsing(t *testing.T) {
	cases := []struct {
		text         string
		fallback     int
		wantS, wantE int
	}{
		{"Show.S01E02.mkv", -1, 1, 2},
		{"Show s1e12 1080p", -1, 1, 12},
		{"Show.E03.mkv", 2, 2, 3},
		{"某剧 第5集.mkv", 1, 1, 5},
		{"Show.2023.mkv", 3, 3, -1},
		{"S0123", -1, -1, -1}, // 三位季号不是合法标记（返回 fallback,-1）
	}
	for _, tc := range cases {
		s, e := community.SeasonEpisodeFromText(tc.text, tc.fallback)
		if s != tc.wantS || e != tc.wantE {
			t.Errorf("%q fallback=%d: expected (%d,%d), got (%d,%d)", tc.text, tc.fallback, tc.wantS, tc.wantE, s, e)
		}
	}
}

func TestVerifyApprovedQuickFiles(t *testing.T) {
	mkSub := func(scope string, seasons []int, episodes []int) community.QuickSubmission {
		return community.QuickSubmission{
			ShareCode: "abc123XYZ", Scope: scope, Seasons: seasons, Episodes: episodes,
			TMDBID: 100, MediaType: "tv", Title: "Severance",
		}
	}
	t.Run("season coverage ok", func(t *testing.T) {
		reason, err := community.VerifyApprovedQuickFiles([]string{
			"Severance.S01E01.mkv", "Severance.S01E02.mkv",
		}, mkSub("season", []int{1}, nil))
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !strings.Contains(reason, "管理员审核通过") {
			t.Fatalf("unexpected reason: %s", reason)
		}
	})
	t.Run("multi season with extras noted", func(t *testing.T) {
		reason, err := community.VerifyApprovedQuickFiles([]string{
			"Severance.S01E01.mkv", "Severance.S02E01.mkv",
		}, mkSub("season", []int{1}, nil))
		if err != nil {
			t.Fatalf("season scope tolerates extras, got error: %v", err)
		}
		if !strings.Contains(reason, "S02") {
			t.Fatalf("expected extras note, got %s", reason)
		}
	})
	t.Run("missing season rejected", func(t *testing.T) {
		_, err := community.VerifyApprovedQuickFiles([]string{
			"Severance.S02E01.mkv",
		}, mkSub("season", []int{1, 2}, nil))
		if err == nil || !strings.Contains(err.Error(), "没有覆盖所选季") {
			t.Fatalf("expected coverage error, got %v", err)
		}
	})
	t.Run("no videos rejected", func(t *testing.T) {
		_, err := community.VerifyApprovedQuickFiles([]string{"readme.txt"}, mkSub("season", []int{1}, nil))
		if err == nil || !strings.Contains(err.Error(), "没有可核验的视频") {
			t.Fatalf("expected no-video error, got %v", err)
		}
	})
	t.Run("archive rejected", func(t *testing.T) {
		_, err := community.VerifyApprovedQuickFiles([]string{"Severance.S01.zip"}, mkSub("season", []int{1}, nil))
		if err == nil {
			t.Fatalf("expected archive rejection")
		}
	})
	t.Run("foreign tmdb id rejected", func(t *testing.T) {
		_, err := community.VerifyApprovedQuickFiles([]string{
			"Other.Show.tmdbid-999.S01E01.mkv",
		}, mkSub("season", []int{1}, nil))
		if err == nil || !strings.Contains(err.Error(), "文件影视编号与工单不一致") {
			t.Fatalf("expected foreign tmdb error, got %v", err)
		}
	})
	t.Run("movie single file", func(t *testing.T) {
		sub := community.QuickSubmission{Scope: "movie", Seasons: []int{0}, TMDBID: 100, MediaType: "movie", Title: "It"}
		if _, err := community.VerifyApprovedQuickFiles([]string{"It.2017.1080p.mkv"}, sub); err != nil {
			t.Fatalf("movie ok: %v", err)
		}
		if _, err := community.VerifyApprovedQuickFiles([]string{"It.part1.mkv", "It.part2.mkv"}, sub); err == nil {
			t.Fatalf("expected movie multi-file rejection")
		}
	})
	t.Run("episode scope exact match", func(t *testing.T) {
		sub := mkSub("episode", []int{1}, []int{3})
		if _, err := community.VerifyApprovedQuickFiles([]string{"Severance.S01E03.mkv"}, sub); err != nil {
			t.Fatalf("episode ok: %v", err)
		}
		if _, err := community.VerifyApprovedQuickFiles([]string{"Severance.S01E04.mkv"}, sub); err == nil {
			t.Fatalf("expected episode mismatch rejection")
		}
		if _, err := community.VerifyApprovedQuickFiles([]string{"Severance.S01E03.mkv", "Severance.S01E04.mkv"}, sub); err == nil {
			t.Fatalf("expected multi-video episode rejection")
		}
	})
}

func TestVerifyQuickInventoryCompleteness(t *testing.T) {
	paths := []string{"Show.S01E01.mkv", "Show.S01E02.mkv", "Show.S01E03.mkv"}
	if ok, why := community.VerifyQuickInventoryCompleteness(paths, 1, 3); !ok {
		t.Fatalf("expected complete season, got %s", why)
	}
	if ok, why := community.VerifyQuickInventoryCompleteness(paths[:2], 1, 3); ok || !strings.Contains(why, "未完整覆盖") {
		t.Fatalf("expected incomplete coverage, got ok=%v %s", ok, why)
	}
	if ok, why := community.VerifyQuickInventoryCompleteness(paths, 1, 0); ok || !strings.Contains(why, "总集数未知") {
		t.Fatalf("expected unknown-count rejection, got ok=%v %s", ok, why)
	}
	if ok, why := community.VerifyQuickInventoryCompleteness(
		[]string{"Show.S01E01.mkv", "Show.S01E02-E03.mkv"}, 1, 3); ok || !strings.Contains(why, "合并集") {
		t.Fatalf("expected merged-episode rejection, got ok=%v %s", ok, why)
	}
	if ok, why := community.VerifyQuickInventoryCompleteness(
		[]string{"Show.S02E01.mkv", "Show.S02E02.mkv"}, 1, 2); ok || !strings.Contains(why, "其他季") {
		t.Fatalf("expected foreign-season rejection, got ok=%v %s", ok, why)
	}
}

func TestQuickTransferVisibleMatching(t *testing.T) {
	if !community.QuickTransferVisible([]string{"Severance"}, []string{"Severance.S01E01.mkv"}) {
		t.Fatalf("expected title containment match")
	}
	if community.QuickTransferVisible([]string{"Severance"}, []string{"Something.Else.mkv"}) {
		t.Fatalf("expected no match for unrelated name")
	}
	// CJK titles match on normalized containment.
	if !community.QuickTransferVisible([]string{"隐秘的角落"}, []string{"隐秘的角落.S01E01.mkv"}) {
		t.Fatalf("expected CJK containment match")
	}
}

func TestReadQuickShareInventoryGuards(t *testing.T) {
	ctx := context.Background()
	// Definitive share error short-circuits without retries.
	reader := failReader{err: errShareGone{}}
	_, err := community.ReadQuickShareInventory(ctx, reader, "abc123XYZ", "", nil)
	if err == nil || !strings.Contains(err.Error(), "文件预览读取失败") {
		t.Fatalf("expected definitive error, got %v", err)
	}

	// Cycle detection: folder pointing at itself.
	cyclic := mapReader{pages: map[string][]community.QuickShareItem{
		"0": {{Name: "loop", CID: "0", IsDir: true}},
	}}
	_, err = community.ReadQuickShareInventory(ctx, cyclic, "abc123XYZ", "", nil)
	if err == nil || !strings.Contains(err.Error(), "目录过深或目录循环") {
		t.Fatalf("expected cycle error, got %v", err)
	}

	// Happy path: nested folders collected recursively.
	nested := mapReader{pages: map[string][]community.QuickShareItem{
		"0": {{Name: "Show", CID: "11", IsDir: true}},
		"11": {
			{Name: "Show.S01E01.mkv", FileID: "1"},
			{Name: "Sub", CID: "22", IsDir: true},
		},
		"22": {{Name: "Show.S01E02.mkv", FileID: "2"}},
	}}
	paths, err := community.ReadQuickShareInventory(ctx, nested, "abc123XYZ", "", nil)
	if err != nil {
		t.Fatalf("nested inventory: %v", err)
	}
	if len(paths) != 2 {
		t.Fatalf("expected 2 files, got %v", paths)
	}
}

type errShareGone struct{}

func (errShareGone) Error() string { return "115: 分享已失效" }

type failReader struct{ err error }

func (f failReader) SharePage(ctx context.Context, shareCode, receiveCode, cid string, offset, limit int) (community.QuickSharePage, error) {
	return community.QuickSharePage{}, f.err
}

type mapReader struct {
	pages map[string][]community.QuickShareItem
}

func (m mapReader) SharePage(ctx context.Context, shareCode, receiveCode, cid string, offset, limit int) (community.QuickSharePage, error) {
	items := m.pages[cid]
	count := len(items)
	if offset >= count {
		return community.QuickSharePage{Items: []community.QuickShareItem{}, Count: count, Offset: offset}, nil
	}
	end := offset + limit
	if end > count {
		end = count
	}
	return community.QuickSharePage{Items: items[offset:end], Count: count, Offset: offset}, nil
}
