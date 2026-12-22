package analytics

import (
	"regexp"
	"strings"
)

var (
	adultCodePattern    = regexp.MustCompile(`(?i)(^|[^a-z0-9])(fc2[-_ ]?ppv[-_ ]?\d{4,7}|[a-z]{2,6}-\d{3,5})([^0-9]|$)`)
	adultKeywordPattern = regexp.MustCompile(`(?i)(jinricp|cospuri|18禁|無修正|无码|有码|里番|裏番|麻豆|皇家华人|蜜桃传媒|天美传媒|果冻传媒|星空传媒|精东影业|糖心|福利姬|脱衣舞|中出し|淫|肉便器|乱交|痴漢|調教|性交|強姦|强奸|玉蒲团|玉蒲團|蜜桃成熟时|蜜桃成熟時|聊斋艳谭|聊齋艷譚|满清十大酷刑|滿清十大酷刑|清宫性史|禁室培欲|千金肉奴隶|妻子的性幻想|色欲城市)`)
)

// IsAdultTitleOrCode reports whether a media title matches common AV product
// codes or explicit adult/Cat-III keywords that must never appear on the public
// portal shelves.
func IsAdultTitleOrCode(title string) bool {
	s := strings.TrimSpace(title)
	if s == "" {
		return false
	}
	return adultCodePattern.MatchString(s) || adultKeywordPattern.MatchString(s)
}
