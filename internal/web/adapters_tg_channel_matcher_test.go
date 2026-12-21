package web

import (
	"testing"

	"mediahub-go/internal/domain/plugins"
)

func TestParseTGChannelPost_RealChannelFormats(t *testing.T) {
	cases := []struct {
		name        string
		text        string
		wantTitle   string
		wantYear    string
		wantType    string
		wantSeason  int
		wantInclS01 bool
	}{
		{
			name:      "qukanmovie movie with 4K spec",
			text:      "🎬 复仇者联盟 (2012) ✨ 4K TRUEHD ATMOS 55.99 GB 🌟 评分：8.1",
			wantTitle: "复仇者联盟",
			wantYear:  "2012",
		},
		{
			name:        "qukanmovie multi-season full pack",
			text:        "🎬 真爱如血 (2008) 7季已刮削811.23GB 🌟 评分：7.6 📽 类型：Sci-Fi & Fantasy",
			wantTitle:   "真爱如血",
			wantYear:    "2008",
			wantType:    "tv",
			wantSeason:  1,
			wantInclS01: true,
		},
		{
			name:        "S03 only without S01",
			text:        "📺 权力的游戏 (2011) S03 2160p REMUX",
			wantTitle:   "权力的游戏",
			wantYear:    "2011",
			wantType:    "tv",
			wantSeason:  3,
			wantInclS01: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := parseTGChannelPost(plugins.TGChannelMessage{Text: tc.text})
			if got.Title != tc.wantTitle || got.Year != tc.wantYear || got.MediaType != tc.wantType || got.Season != tc.wantSeason || got.IncludesS01 != tc.wantInclS01 {
				t.Fatalf("parseTGChannelPost = %+v, want title=%q year=%q type=%q season=%d inclS01=%v",
					got, tc.wantTitle, tc.wantYear, tc.wantType, tc.wantSeason, tc.wantInclS01)
			}
		})
	}
}
