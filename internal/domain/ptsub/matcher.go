package ptsub

import (
	"context"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"mediahub-go/internal/domain/subscription"
)

var (
	yearTokenRe = regexp.MustCompile(`\b(19[5-9]\d|20[0-3]\d)\b`)
	tvMarkerRe  = regexp.MustCompile(`(?i)(\bS\d{1,2}E\d{1,3}\b|\bS\d{1,2}\s*[-~]?\s*Complete\b|\bEP?\d{1,3}\b|第\s*\d{1,3}\s*[集话話])`)
)

// CandidateMatch describes the best matching subscription & rule evaluation for a PT candidate.
type CandidateMatch struct {
	Subscription subscription.ContentSubscription
	Eval         subscription.RuleEvalResult
}

// MatchCandidateToSubscriptions checks whether cand matches any active subscription
// (title/original_title + year ±1 + media_type/season) and passes that subscription's compiled rule.
func MatchCandidateToSubscriptions(
	ctx context.Context,
	subSvc *subscription.Service,
	subs []subscription.ContentSubscription,
	compiledCache map[int64]*subscription.CompiledRule,
	cand TorrentCandidate,
) (*CandidateMatch, string) {
	if len(subs) == 0 {
		return nil, "无活跃内容订阅"
	}
	var best *CandidateMatch
	var lastReject string

	for _, sub := range subs {
		if !sub.Enabled || !strings.EqualFold(strings.TrimSpace(sub.Status), "active") {
			continue
		}
		if !candidateMatchesSubscriptionMeta(cand, sub) {
			continue
		}
		rule := compiledCache[sub.ID]
		if rule == nil && subSvc != nil {
			r, err := subSvc.CompileEffectiveRuleForSubscription(ctx, sub)
			if err != nil {
				lastReject = err.Error()
				continue
			}
			rule = r
			compiledCache[sub.ID] = rule
		}
		if rule == nil {
			continue
		}
		eval := rule.Evaluate(subscription.RuleTestSample{
			Title:     strings.TrimSpace(cand.Title + " " + cand.Subtitle),
			Filename:  cand.Title,
			SizeBytes: cand.SizeBytes,
			SizeGB:    cand.SizeGB,
		})
		if !eval.Matched {
			lastReject = eval.RejectReason
			continue
		}
		if subSvc != nil {
			dec := subSvc.ReviewPTCandidate(ctx, sub, subscription.RecognitionCandidate{
				Channel:    "pt",
				Provider:   cand.SiteName,
				Title:      cand.Title,
				Subtitle:   cand.Subtitle,
				InfoHash:   cand.InfoHash,
				GUID:       cand.GUID,
				Season:     cand.Season,
				Episode:    cand.Episode,
				EpisodeEnd: cand.EpisodeEnd,
			})
			if !dec.Allowed {
				lastReject = dec.ReasonDetail
				continue
			}
		}
		if best == nil || eval.Score > best.Eval.Score {
			subCopy := sub
			best = &CandidateMatch{
				Subscription: subCopy,
				Eval:         eval,
			}
		}
	}
	return best, lastReject
}

// CandidateMatchesSubscriptionMeta reports whether cand aligns with sub's title/original_title,
// year (±1), media type, and season metadata.
func CandidateMatchesSubscriptionMeta(cand TorrentCandidate, sub subscription.ContentSubscription) bool {
	return candidateMatchesSubscriptionMeta(cand, sub)
}

func candidateMatchesSubscriptionMeta(cand TorrentCandidate, sub subscription.ContentSubscription) bool {
	haystackRaw := strings.TrimSpace(cand.Title + " " + cand.Subtitle)
	if haystackRaw == "" {
		return false
	}

	// 1. Title / OriginalTitle match.
	titleMatched := false
	for _, needle := range []string{sub.Title, sub.OriginalTitle} {
		if matchTitleInText(needle, haystackRaw) {
			titleMatched = true
			break
		}
	}
	if !titleMatched {
		return false
	}

	// 2. Year tolerance (±1) when both subscription and candidate carry a 4-digit year.
	if sub.Year > 0 {
		years := extractCandidateYears(cand.Title)
		if len(years) > 0 {
			yearOK := false
			for _, y := range years {
				diff := y - sub.Year
				if diff < 0 {
					diff = -diff
				}
				if diff <= 1 {
					yearOK = true
					break
				}
			}
			if !yearOK {
				return false
			}
		}
	}

	// 3. Media type & season alignment.
	mt := strings.ToLower(strings.TrimSpace(sub.MediaType))
	switch mt {
	case "movie":
		// Reject obvious TV episode torrents for movie subscriptions.
		if cand.Season > 0 || cand.Episode > 0 || tvMarkerRe.MatchString(cand.Title) {
			return false
		}
	case "tv":
		if sub.Season > 0 && cand.Season > 0 && cand.Season != sub.Season {
			return false
		}
		// If subscription is for Season > 1 and torrent has no season marker at all, avoid mixing S01/movie.
		if sub.Season > 1 && cand.Season == 0 {
			return false
		}
	}
	return true
}

func matchTitleInText(needle, haystack string) bool {
	normNeedle := normalizeMatchKey(needle)
	if normNeedle == "" {
		return false
	}
	// Enforce word-boundary token matching for ALL pure-ASCII titles (including 4+ char
	// titles like "Heat", "Flow", "Dark") so they never false-match substrings such as
	// "Cheaters", "Overflow", or "Afterdark", while still matching separator variants
	// ("Three-Body" / "Three.Body" / "Three Body" / "ThreeBody").
	if isPureASCII(normNeedle) {
		hayTokens := tokenizeASCII(haystack)
		for i := range hayTokens {
			var sb strings.Builder
			for j := i; j < len(hayTokens); j++ {
				sb.WriteString(hayTokens[j])
				joined := sb.String()
				if joined == normNeedle {
					return true
				}
				if len(joined) >= len(normNeedle) {
					break
				}
			}
		}
		return false
	}
	normHay := normalizeMatchKey(haystack)
	if normHay == "" {
		return false
	}
	return strings.Contains(normHay, normNeedle)
}

func normalizeMatchKey(s string) string {
	var sb strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(s)) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			sb.WriteRune(r)
		}
	}
	return sb.String()
}

func isPureASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 128 {
			return false
		}
	}
	return true
}

func tokenizeASCII(s string) []string {
	var out []string
	var cur strings.Builder
	for _, r := range strings.ToLower(s) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			cur.WriteRune(r)
		} else if cur.Len() > 0 {
			out = append(out, cur.String())
			cur.Reset()
		}
	}
	if cur.Len() > 0 {
		out = append(out, cur.String())
	}
	return out
}

func extractCandidateYears(title string) []int {
	matches := yearTokenRe.FindAllStringSubmatch(title, -1)
	if len(matches) == 0 {
		return nil
	}
	out := make([]int, 0, len(matches))
	for _, m := range matches {
		if y, err := strconv.Atoi(m[1]); err == nil {
			// Avoid misreading resolution "2160" (already excluded by regex 1950..2039).
			out = append(out, y)
		}
	}
	return out
}
