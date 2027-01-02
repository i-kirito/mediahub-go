package subscription

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"mediahub-go/internal/domain/resources"
)

var (
	recogAnimationSignalRe  = regexp.MustCompile(`(?i)(?:动漫|动画|番剧|国漫|日漫|新番|字幕组|\banime\b|\bbdrip\b|\braws?\b|\bova\b|\boad\b)`)
	recogLiveActionSignalRe = regexp.MustCompile(`(?i)(?:真人版|真人剧|live[\s._-]*action)`)
	recogSpecialSignalRe    = regexp.MustCompile(`(?i)(?:^|[\s._\-\[\(【（])(?:sp\d{0,2}|ova\d{0,2}|oad\d{0,2}|specials?|extra|nced|ncop|pv\d{0,2}|cm\d{0,2})(?:$|[\s._\-\]\)】）])`)
)

// ---------------- Management Policies (Domain 7B) ----------------

// ValidateManagementPolicyRequest strictly rejects bare DB-ID policies and validates
// stable identity dimensions and exclusion domain keys.
func ValidateManagementPolicyRequest(req ManagementPolicyRequest) (ManagementPolicy, error) {
	if req.SubscriptionID != nil && *req.SubscriptionID > 0 {
		return ManagementPolicy{}, fmt.Errorf("%w: 例外策略禁止仅使用易变数据库 subscription_id，请改用 tmdb_id + media_type + season 等稳定身份", ErrInvalidArgument)
	}
	if req.IDOnly != nil && *req.IDOnly > 0 {
		return ManagementPolicy{}, fmt.Errorf("%w: 例外策略禁止仅使用数据库 id", ErrInvalidArgument)
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		return ManagementPolicy{}, fmt.Errorf("%w: 策略名称不能为空", ErrInvalidArgument)
	}
	mt := strings.ToLower(strings.TrimSpace(req.MatchMediaType))
	if mt == "" {
		mt = "all"
	}
	if mt != "all" && mt != "movie" && mt != "tv" {
		return ManagementPolicy{}, fmt.Errorf("%w: match_media_type 仅支持 all / movie / tv", ErrInvalidArgument)
	}
	season := -1
	if req.MatchSeason != nil {
		season = *req.MatchSeason
	}
	if mt == "movie" {
		season = -1
	}
	src := strings.ToLower(strings.TrimSpace(req.MatchSourceTag))
	if src != "" && !validContentSource(src) {
		return ManagementPolicy{}, fmt.Errorf("%w: match_source_tag 无效: %q", ErrInvalidArgument, src)
	}
	reqName := strings.TrimSpace(req.MatchRequesterName)
	titlePat := strings.TrimSpace(req.MatchTitlePattern)
	if titlePat != "" {
		if _, err := regexp.Compile(titlePat); err != nil {
			return ManagementPolicy{}, fmt.Errorf("%w: match_title_pattern 正则无效: %v", ErrInvalidArgument, err)
		}
	}
	if req.MatchTMDBID <= 0 && mt == "all" && src == "" && reqName == "" && titlePat == "" {
		return ManagementPolicy{}, fmt.Errorf("%w: 请至少指定一个稳定匹配条件（tmdb_id、media_type、source_tag、requester_name 或 title_pattern）", ErrInvalidArgument)
	}

	excludeAll := true
	if req.ExcludeAll != nil {
		excludeAll = *req.ExcludeAll
	}
	domains := cleanLowerTokens(req.ExcludedDomains)
	for _, d := range domains {
		if !isValidExclusionDomain(d) {
			return ManagementPolicy{}, fmt.Errorf("%w: excluded_domains 包含无效域 %q", ErrInvalidArgument, d)
		}
	}
	if !excludeAll && len(domains) == 0 {
		return ManagementPolicy{}, fmt.Errorf("%w: 未勾选全部豁免时，请至少选择一个豁免域", ErrInvalidArgument)
	}
	enabled := true
	if req.Enabled != nil {
		enabled = *req.Enabled
	}
	priority := 100
	if req.Priority != nil {
		priority = *req.Priority
	}
	return ManagementPolicy{
		Name:               name,
		Enabled:            enabled,
		Priority:           priority,
		MatchTMDBID:        req.MatchTMDBID,
		MatchMediaType:     mt,
		MatchSeason:        season,
		MatchSourceTag:     src,
		MatchRequesterName: reqName,
		MatchTitlePattern:  titlePat,
		ExcludeAll:         excludeAll,
		ExcludedDomains:    domains,
		Note:               strings.TrimSpace(req.Note),
	}, nil
}

// MatchManagementPolicy reports whether sub matches p using stable identity attributes.
func MatchManagementPolicy(sub ContentSubscription, p ManagementPolicy) bool {
	if !p.Enabled {
		return false
	}
	if p.MatchTMDBID > 0 && sub.TMDBID != p.MatchTMDBID {
		return false
	}
	if p.MatchMediaType != "" && p.MatchMediaType != "all" && !strings.EqualFold(sub.MediaType, p.MatchMediaType) {
		return false
	}
	if p.MatchSeason >= 0 && sub.MediaType == "tv" && sub.Season != p.MatchSeason {
		return false
	}
	if p.MatchSourceTag != "" && !strings.EqualFold(sub.SourceTag, p.MatchSourceTag) {
		return false
	}
	if p.MatchRequesterName != "" {
		subReq := strings.ToLower(strings.TrimSpace(sub.RequesterName))
		wantReq := strings.ToLower(strings.TrimSpace(p.MatchRequesterName))
		if subReq == "" || (!strings.EqualFold(subReq, wantReq) && !strings.Contains(subReq, wantReq)) {
			return false
		}
	}
	if p.MatchTitlePattern != "" {
		re, err := regexp.Compile(p.MatchTitlePattern)
		if err != nil {
			return false
		}
		if !re.MatchString(sub.Title) && !re.MatchString(sub.OriginalTitle) {
			return false
		}
	}
	return true
}

// MatchTopDownManagementPolicy returns the first enabled policy (in priority ASC, id ASC order) matching sub.
func MatchTopDownManagementPolicy(sub ContentSubscription, policies []ManagementPolicy) *ManagementPolicy {
	for i := range policies {
		if MatchManagementPolicy(sub, policies[i]) {
			cp := policies[i]
			return &cp
		}
	}
	return nil
}

// IsDomainExcluded reports whether domain is excluded for sub by the first matching policy.
func IsDomainExcluded(sub ContentSubscription, domain string, policies []ManagementPolicy) bool {
	p := MatchTopDownManagementPolicy(sub, policies)
	if p == nil {
		return false
	}
	if p.ExcludeAll {
		return true
	}
	return slices.Contains(p.ExcludedDomains, strings.ToLower(strings.TrimSpace(domain)))
}

// PreviewManagementPolicies evaluates draft policies against all current subscriptions without persisting.
func (a *AssistantService) PreviewManagementPolicies(ctx context.Context, req ManagementPolicyPreviewRequest) (*ManagementPolicyPreviewResult, error) {
	drafts := make([]ManagementPolicy, 0, len(req.Policies)+1)
	if req.Policy != nil {
		p, err := ValidateManagementPolicyRequest(*req.Policy)
		if err != nil {
			return nil, err
		}
		drafts = append(drafts, p)
	}
	for _, r := range req.Policies {
		p, err := ValidateManagementPolicyRequest(r)
		if err != nil {
			return nil, err
		}
		drafts = append(drafts, p)
	}
	if len(drafts) == 0 {
		return nil, fmt.Errorf("%w: 请提供至少一条待预览策略", ErrInvalidArgument)
	}
	subs, err := a.sub.store.ListAllContents(ctx)
	if err != nil {
		return nil, err
	}
	items := make([]ManagementPolicyPreviewItem, 0)
	for _, sub := range subs {
		matched := MatchTopDownManagementPolicy(sub, drafts)
		if matched == nil {
			continue
		}
		domains := append([]string(nil), matched.ExcludedDomains...)
		if matched.ExcludeAll {
			domains = append([]string(nil), ValidExclusionDomains...)
		}
		items = append(items, ManagementPolicyPreviewItem{
			SubscriptionID:  sub.ID,
			Title:           sub.Title,
			MediaType:       sub.MediaType,
			TMDBID:          sub.TMDBID,
			Season:          sub.Season,
			SourceTag:       sub.SourceTag,
			RequesterName:   sub.RequesterName,
			PolicyName:      matched.Name,
			ExcludeAll:      matched.ExcludeAll,
			ExcludedDomains: domains,
		})
	}
	return &ManagementPolicyPreviewResult{
		MatchedTotal: len(items),
		Items:        items,
	}, nil
}

// ---------------- Recognition Guard (Domain 7A) ----------------

// ReviewCandidate performs unified admission review across cloud and PT providers.
// Always enforces 24h deleted fingerprints, then applies RecognitionGuard when enabled.
// Reuses resources (hhkan_match.go) exported helpers without duplicating regexes.
func (a *AssistantService) ReviewCandidate(ctx context.Context, sub ContentSubscription, cand RecognitionCandidate) RecognitionDecision {
	if a == nil || a.sub == nil || a.sub.store == nil {
		return RecognitionDecision{Allowed: true, Decision: RecognitionDecisionAllow}
	}
	now := a.now().UTC()
	fullTitle := strings.TrimSpace(cand.Title + " " + cand.Subtitle + " " + cand.Filename)

	// 1. Always skip recently deleted bad torrent fingerprints (24h retention by default).
	if blocked, fpReason, err := a.sub.store.IsCandidateFingerprinted(ctx, sub.ID, cand.InfoHash, cand.GUID, cand.Title, now); err == nil && blocked {
		dec := RecognitionDecision{
			Allowed:      false,
			Decision:     RecognitionDecisionBlock,
			ReasonCode:   "deleted_fingerprint",
			ReasonDetail: "命中近期已清理坏种指纹: " + fpReason,
			MatchedRule:  "fingerprint_24h",
		}
		a.recordAuditAndNotify(ctx, sub, cand, "fingerprint", dec)
		return dec
	}

	cfg, err := a.sub.store.GetAssistantConfig(ctx)
	if err != nil || cfg.RecognitionMode == RecognitionModeOff {
		return RecognitionDecision{Allowed: true, Decision: RecognitionDecisionAllow}
	}
	policies, _ := a.sub.store.ListManagementPolicies(ctx, true)
	if IsDomainExcluded(sub, DomainRecognitionGuard, policies) {
		return RecognitionDecision{Allowed: true, Decision: RecognitionDecisionAllow}
	}

	mode := cfg.RecognitionMode
	auditOnly := mode == RecognitionModeAudit

	// 2. hard_block keywords (highest priority: cannot be overridden by allow keywords).
	if kw, hit := matchAnyKeyword(fullTitle, cfg.RecognitionHardBlockKeywords); hit {
		dec := RecognitionDecision{
			Allowed:      false,
			Decision:     RecognitionDecisionHardBlock,
			ReasonCode:   "hard_block_keyword",
			ReasonDetail: fmt.Sprintf("命中硬阻断关键词: %s", kw),
			MatchedRule:  "hard_block:" + kw,
		}
		a.recordAuditAndNotify(ctx, sub, cand, mode, dec)
		return dec
	}

	// 3. allow keywords override soft/heuristic checks and regular block keywords.
	if kw, hit := matchAnyKeyword(fullTitle, cfg.RecognitionAllowKeywords); hit {
		dec := RecognitionDecision{
			Allowed:      true,
			Decision:     RecognitionDecisionAllow,
			ReasonCode:   "allow_keyword",
			ReasonDetail: fmt.Sprintf("命中白名单关键词放行: %s", kw),
			MatchedRule:  "allow:" + kw,
		}
		return dec
	}

	// 4. Regular block keywords.
	if kw, hit := matchAnyKeyword(fullTitle, cfg.RecognitionBlockKeywords); hit {
		return a.finalizeRecognitionReject(ctx, sub, cand, mode, auditOnly, "block_keyword", fmt.Sprintf("命中阻断关键词: %s", kw), "block:"+kw)
	}

	// 5. Media type consistency (reusing resources.HasTVEpisodicSignal / HasShortDramaSignal).
	if cfg.RecognitionCheckMediaType {
		isMovie := strings.EqualFold(sub.MediaType, "movie")
		if isMovie && (cand.Season > 0 || cand.Episode > 0 || resources.HasTVEpisodicSignal(cand.Title) || resources.HasTVEpisodicSignal(cand.Filename)) {
			return a.finalizeRecognitionReject(ctx, sub, cand, mode, auditOnly, "media_type_mismatch", "电影订阅检测到剧集/分集特征", "media_type")
		}
		if resources.HasShortDramaSignal(cand.Title, cand.Filename, cand.Remark, cand.CardTitle, cand.CardType) {
			if isMovie || sub.TMDBID <= 0 {
				return a.finalizeRecognitionReject(ctx, sub, cand, mode, auditOnly, "short_drama_blocked", "短剧特征不符合准入策略", "short_drama")
			}
		}
	}

	// 6. Season/episode & SP/OVA scope check (reusing resources.ParseEpisodeCoverage).
	if cfg.RecognitionCheckSeasonEpisode && sub.MediaType == "tv" && sub.Season > 0 {
		if recogSpecialSignalRe.MatchString(cand.Title) && !recogSpecialSignalRe.MatchString(sub.Title) {
			if mode == RecognitionModeBalanced || mode == RecognitionModeStrict || auditOnly {
				return a.finalizeRecognitionReject(ctx, sub, cand, mode, auditOnly, "special_ova_scope", "疑似 SP/OVA/特别篇混入正片季", "season_episode")
			}
		}
		cov := resources.ParseEpisodeCoverage(fullTitle, sub.Season)
		if cov.HasOtherSeasonOnly || (cand.Season > 0 && cand.Season != sub.Season) {
			return a.finalizeRecognitionReject(ctx, sub, cand, mode, auditOnly, "season_mismatch", fmt.Sprintf("候选季号与目标 S%02d 不符", sub.Season), "season_episode")
		}
	}

	// 7. Live-action vs Animation format check (via TMDB Genre ID 16).
	if cfg.RecognitionCheckFormat && a.deps.TMDB != nil && sub.TMDBID > 0 {
		if meta, mErr := a.deps.TMDB.GetMediaMetadata(ctx, sub.MediaType, sub.TMDBID, sub.Season); mErr == nil && meta != nil {
			targetIsAnime := slices.Contains(meta.Genres, TMDBGenreAnimationID)
			candHasLiveAction := recogLiveActionSignalRe.MatchString(fullTitle)
			candHasAnime := recogAnimationSignalRe.MatchString(fullTitle)
			if targetIsAnime && candHasLiveAction {
				return a.finalizeRecognitionReject(ctx, sub, cand, mode, auditOnly, "format_mismatch", "目标为动画(Genre 16)，候选标记真人版", "format_live_vs_anime")
			}
			if !targetIsAnime && candHasAnime && (mode == RecognitionModeBalanced || mode == RecognitionModeStrict || auditOnly) {
				return a.finalizeRecognitionReject(ctx, sub, cand, mode, auditOnly, "format_mismatch", "目标为真人作品，候选携带强动画/番剧特征", "format_live_vs_anime")
			}
		}
	}

	// 8. Sequel & year check (reusing resources.ExtractSequelNumber / ExtractCandidateYears).
	if mode == RecognitionModeBalanced || mode == RecognitionModeStrict || auditOnly {
		tSeq, tHasSeq := resources.ExtractSequelNumber(sub.Title)
		cSeq, cHasSeq := resources.ExtractSequelNumber(cand.Title)
		if cHasSeq && (!tHasSeq && cSeq >= 2 || (tHasSeq && tSeq != cSeq)) {
			return a.finalizeRecognitionReject(ctx, sub, cand, mode, auditOnly, "sequel_mismatch", fmt.Sprintf("续作序号不匹配 (目标=%d, 候选=%d)", tSeq, cSeq), "sequel_check")
		}
		if sub.Year > 0 && mode == RecognitionModeStrict {
			years := resources.ExtractCandidateYears(cand.Title, nil)
			if len(years) > 0 {
				okYear := false
				for _, y := range years {
					if y >= sub.Year-1 && y <= sub.Year+1 {
						okYear = true
						break
					}
				}
				if !okYear {
					return a.finalizeRecognitionReject(ctx, sub, cand, mode, auditOnly, "year_mismatch", fmt.Sprintf("年份超出容忍范围 (目标=%d, 候选=%v)", sub.Year, years), "year_check")
				}
			}
		}
	}

	// 9. TMDB title recheck (strict or audit mode only to avoid excessive API calls).
	if cfg.RecognitionCheckTMDB && a.deps.TMDB != nil && sub.TMDBID > 0 && (mode == RecognitionModeStrict || auditOnly) {
		variants := resources.ExtractHHKanTitleVariants(cand.Title, sub.MediaType == "tv")
		if len(variants) > 0 {
			recheckYear := 0
			if ys := resources.ExtractCandidateYears(cand.Title, nil); len(ys) > 0 {
				recheckYear = ys[0]
			}
			if gotID, rErr := a.deps.TMDB.RecheckTitleTMDBID(ctx, variants[0], sub.MediaType, recheckYear); rErr == nil && gotID > 0 && gotID != sub.TMDBID {
				return a.finalizeRecognitionReject(ctx, sub, cand, mode, auditOnly, "tmdb_recheck_mismatch", fmt.Sprintf("TMDB 复核指向不同条目 (目标=%d, 候选=%d)", sub.TMDBID, gotID), "tmdb_recheck")
			}
		}
	}

	return RecognitionDecision{Allowed: true, Decision: RecognitionDecisionAllow}
}

func (a *AssistantService) finalizeRecognitionReject(
	ctx context.Context,
	sub ContentSubscription,
	cand RecognitionCandidate,
	mode string,
	auditOnly bool,
	reasonCode, reasonDetail, matchedRule string,
) RecognitionDecision {
	decision := RecognitionDecisionBlock
	allowed := false
	if auditOnly {
		decision = RecognitionDecisionAudit
		allowed = true
	}
	dec := RecognitionDecision{
		Allowed:      allowed,
		Decision:     decision,
		ReasonCode:   reasonCode,
		ReasonDetail: reasonDetail,
		MatchedRule:  matchedRule,
		AuditOnly:    auditOnly,
	}
	a.recordAuditAndNotify(ctx, sub, cand, mode, dec)
	return dec
}

func (a *AssistantService) recordAuditAndNotify(ctx context.Context, sub ContentSubscription, cand RecognitionCandidate, mode string, dec RecognitionDecision) {
	subID := sub.ID
	channel := strings.ToLower(strings.TrimSpace(cand.Channel))
	if channel != "pt" {
		channel = "cloud"
	}
	_ = a.sub.store.RecordRecognitionAudit(ctx, RecognitionAudit{
		SubscriptionID: &subID,
		TMDBID:         sub.TMDBID,
		MediaType:      sub.MediaType,
		Season:         sub.Season,
		Provider:       cand.Provider,
		Channel:        channel,
		Mode:           mode,
		Decision:       dec.Decision,
		ReasonCode:     dec.ReasonCode,
		ReasonDetail:   dec.ReasonDetail,
		CandidateTitle: cand.Title,
		CandidateYear:  cand.Year,
		MatchedRule:    dec.MatchedRule,
	})
	a.bufferRecognitionSummaryNotice(ctx, sub.Title, dec)
}

func matchAnyKeyword(text string, keywords []string) (string, bool) {
	if text == "" || len(keywords) == 0 {
		return "", false
	}
	lower := strings.ToLower(text)
	for _, kw := range keywords {
		trimmed := strings.TrimSpace(kw)
		if trimmed == "" {
			continue
		}
		if strings.Contains(lower, strings.ToLower(trimmed)) {
			return trimmed, true
		}
	}
	return "", false
}

func (a *AssistantService) bufferRecognitionSummaryNotice(ctx context.Context, title string, dec RecognitionDecision) {
	cfg, err := a.sub.store.GetAssistantConfig(ctx)
	if err != nil || !cfg.NotifyEnabled || a.deps.Notifier == nil {
		return
	}
	cooldown := time.Duration(max(1, cfg.RecognitionNotifyCooldownMinutes)) * time.Minute
	now := a.now().UTC()

	a.notifyMu.Lock()
	a.recogDigestCount++
	if a.recogDigestLast == "" {
		a.recogDigestLast = fmt.Sprintf("%s: %s", title, dec.ReasonDetail)
	}
	shouldSend := a.recogDigestSentAt.IsZero() || now.Sub(a.recogDigestSentAt) >= cooldown
	var count int
	var sample string
	if shouldSend {
		count = a.recogDigestCount
		sample = a.recogDigestLast
		a.recogDigestCount = 0
		a.recogDigestLast = ""
		a.recogDigestSentAt = now
	}
	a.notifyMu.Unlock()

	if shouldSend && count > 0 {
		msg := fmt.Sprintf("[订阅助手] 识别守卫汇总：新增 %d 条审查记录（示例：%s）", count, sample)
		_ = a.deps.Notifier(ctx, "recognition_digest", msg)
	}
}
