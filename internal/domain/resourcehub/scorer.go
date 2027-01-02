package resourcehub

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"mediahub-go/internal/domain/subscription"
)

var (
	sc8KRe       = regexp.MustCompile(`(?i)\b8k\b|4320p`)
	sc4KRe       = regexp.MustCompile(`(?i)\b4k\b|2160p|\buhd\b`)
	sc1080Re     = regexp.MustCompile(`(?i)1080[pi]`)
	sc720Re      = regexp.MustCompile(`(?i)720p`)
	scRemuxRe    = regexp.MustCompile(`(?i)\bremux\b`)
	scBluRayRe   = regexp.MustCompile(`(?i)blu-?ray`)
	scWebDLRe    = regexp.MustCompile(`(?i)web-?dl`)
	scWebRipRe   = regexp.MustCompile(`(?i)webrip`)
	scHDTVRe     = regexp.MustCompile(`(?i)\bhdtv\b`)
	scDoViFullRe = regexp.MustCompile(`(?i)dolby[\s._-]*vision|dovi`)
	scHDR10Re    = regexp.MustCompile(`(?i)hdr10\+?`)
	scDVShortRe  = regexp.MustCompile(`(?i)\bdv\b`)
	scHDRRe      = regexp.MustCompile(`(?i)\bhdr\b`)
	scAtmosRe    = regexp.MustCompile(`(?i)\batmos\b|truehd`)
	scDTSHDRe    = regexp.MustCompile(`(?i)dts-?hd`)
	scCNSubRe    = regexp.MustCompile(`中字|简繁|双语|中英|特效字幕`)
	scCHSRe      = regexp.MustCompile(`(?i)\bchs\b|\bcht\b`)
	episodeTagRe = regexp.MustCompile(`(?i)(?:S(\d{1,2}))?E(\d{1,3})`)
	collectionRe = regexp.MustCompile(`(?i)(合集|全集|全\d+集|complete|s\d{1,2}\s*-\s*s\d{1,2})`)
)

// ScoreCandidate scores a resource candidate using the exact SubX Phase 1B weights:
// - Resolution: 8K +90, 4K/2160P +80, 1080P +60, 720P +40
// - Source: REMUX +35, BLURAY/BLU-RAY +28, WEB-DL/WEBDL +22, WEBRIP +16, HDTV +8
// - HDR/Audio: DOLBY VISION +16, HDR10 +14, DV +12, HDR +10, ATMOS/TRUEHD +8, DTS-HD +6
// - Subtitles: 中字 +20, CHS +14
// - Popularity: min(use_count, 30)
// - Delivery preference: unlocked 115 direct link (+25) > locked 115 (+10) > unlocked magnet/ed2k (+5)
func ScoreCandidate(c Candidate) (int, []string) {
	text := strings.TrimSpace(c.Title + " " + c.Filename + " " + strings.Join(c.Tags, " "))
	score := 0
	var tags []string
	addTag := func(t string) {
		for _, cur := range tags {
			if strings.EqualFold(cur, t) {
				return
			}
		}
		tags = append(tags, t)
	}

	// Resolution
	switch {
	case sc8KRe.MatchString(text):
		score += 90
		addTag("8K")
	case sc4KRe.MatchString(text):
		score += 80
		addTag("4K/2160P")
	case sc1080Re.MatchString(text):
		score += 60
		addTag("1080P")
	case sc720Re.MatchString(text):
		score += 40
		addTag("720P")
	}

	// Source / media
	switch {
	case scRemuxRe.MatchString(text):
		score += 35
		addTag("REMUX")
	case scBluRayRe.MatchString(text):
		score += 28
		addTag("BluRay")
	case scWebDLRe.MatchString(text):
		score += 22
		addTag("WEB-DL")
	case scWebRipRe.MatchString(text):
		score += 16
		addTag("WEBRip")
	case scHDTVRe.MatchString(text):
		score += 8
		addTag("HDTV")
	}

	// HDR / Audio
	if scDoViFullRe.MatchString(text) {
		score += 16
		addTag("DolbyVision")
	} else if scDVShortRe.MatchString(text) {
		score += 12
		addTag("DV")
	}
	if scHDR10Re.MatchString(text) {
		score += 14
		addTag("HDR10")
	} else if scHDRRe.MatchString(text) {
		score += 10
		addTag("HDR")
	}
	if scAtmosRe.MatchString(text) {
		score += 8
		addTag("Atmos/TrueHD")
	}
	if scDTSHDRe.MatchString(text) {
		score += 6
		addTag("DTS-HD")
	}

	// Subtitles
	if scCNSubRe.MatchString(text) {
		score += 20
		addTag("中字")
	} else if scCHSRe.MatchString(text) {
		score += 14
		addTag("CHS")
	}

	// Popularity bonus: min(use_count, 30)
	pop := c.UseCount
	if pop <= 0 && c.Seeders > 0 {
		pop = c.Seeders
	}
	if pop > 30 {
		pop = 30
	}
	if pop > 0 {
		score += pop
	}

	// Unlocked & 115 direct link preference
	if c.LinkType == "115" && !c.Locked {
		score += 25
		addTag("115直链")
	} else if c.LinkType == "115" && c.Locked {
		score += 10
	} else if (c.LinkType == "magnet" || c.LinkType == "ed2k") && !c.Locked {
		score += 5
	}

	return score, tags
}

// DefaultPhase1AGateRule returns the baseline Phase 1A CompiledRule that allows single-file .iso
// and blocks /BDMV/, /VIDEO_TS/, .m2ts, .vob, and gambling ad keywords.
func DefaultPhase1AGateRule() (*subscription.CompiledRule, error) {
	allowISO := true
	blockDisc := true
	return subscription.CompileRule(subscription.RuleConfig{
		MustExclude:        append([]string(nil), subscription.DefaultExcludeKeywords...),
		AllowSingleISO:     &allowISO,
		BlockDiscFragments: &blockDisc,
	}, "", "")
}

// EvaluateAndRankCandidates runs Phase 1A rule gating + Phase 1B scoring, sorts candidates,
// and builds SelectionDecision records for snapshot persistence.
func EvaluateAndRankCandidates(candidates []Candidate, rule *subscription.CompiledRule) ([]Candidate, []SelectionDecision) {
	if rule == nil {
		rule, _ = DefaultPhase1AGateRule()
	}
	out := make([]Candidate, len(candidates))
	for i, c := range candidates {
		score, scoreTags := ScoreCandidate(c)
		c.Score = score
		c.ScoreTags = scoreTags

		if subscription.IsCAMOrTSRelease(c.Title, c.Filename) {
			c.RuleMatched = false
			c.RuleReject = "命中 CAM/TS 排除规则"
		} else if rule != nil {
			eval := rule.Evaluate(subscription.RuleTestSample{
				Title:    c.Title,
				Filename: c.Filename,
				SizeGB:   c.SizeGB,
			})
			c.RuleMatched = eval.Matched
			c.RuleReject = eval.RejectReason
			for _, t := range eval.MatchedTags {
				found := false
				for _, existing := range c.ScoreTags {
					if strings.EqualFold(existing, t) {
						found = true
						break
					}
				}
				if !found {
					c.ScoreTags = append(c.ScoreTags, t)
				}
			}
		} else {
			c.RuleMatched = true
		}
		out[i] = c
	}

	sort.SliceStable(out, func(i, j int) bool {
		if out[i].RuleMatched != out[j].RuleMatched {
			return out[i].RuleMatched
		}
		// Validated invalid 115 links sink below valid/unchecked ones
		invI := out[i].Check115Status == "invalid"
		invJ := out[j].Check115Status == "invalid"
		if invI != invJ {
			return !invI
		}
		if out[i].Score != out[j].Score {
			return out[i].Score > out[j].Score
		}
		return out[i].Title < out[j].Title
	})

	decisions := make([]SelectionDecision, 0, len(out))
	selectedChosen := false
	for idx, c := range out {
		dec := SelectionDecision{
			Title:      c.Title,
			Source:     c.Provider,
			Priority:   idx + 1,
			Score:      c.Score,
			LinkType:   c.LinkType,
			Episodes:   extractEpisodesFromTitle(c.Title),
			Collection: collectionRe.MatchString(c.Title),
		}
		switch {
		case !c.RuleMatched:
			dec.Outcome = "skipped"
			dec.Reason = firstNonEmpty(c.RuleReject, "未通过 Phase 1A 规则门控")
		case c.Check115Status == "invalid":
			dec.Outcome = "skipped"
			dec.Reason = firstNonEmpty("115 链接失效: "+c.Check115Message, "115 分享链接已失效")
		case !selectedChosen:
			selectedChosen = true
			dec.Outcome = "selected"
			dec.Reason = fmt.Sprintf("择优命中（评分 %d，类型 %s）", c.Score, firstNonEmpty(c.LinkType, "unknown"))
		default:
			dec.Outcome = "skipped"
			dec.Reason = fmt.Sprintf("备选候选（评分 %d，次于已选最优源）", c.Score)
		}
		decisions = append(decisions, dec)
	}
	return out, decisions
}

func extractEpisodesFromTitle(title string) []int {
	matches := episodeTagRe.FindAllStringSubmatch(title, -1)
	if len(matches) == 0 {
		return nil
	}
	seen := map[int]struct{}{}
	var eps []int
	for _, m := range matches {
		if len(m) >= 3 {
			if ep, err := strconv.Atoi(m[2]); err == nil && ep > 0 {
				if _, dup := seen[ep]; !dup {
					seen[ep] = struct{}{}
					eps = append(eps, ep)
				}
			}
		}
	}
	sort.Ints(eps)
	return eps
}
