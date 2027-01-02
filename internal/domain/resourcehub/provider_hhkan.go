package resourcehub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"mediahub-go/internal/domain/resources"
	"mediahub-go/internal/domain/subscription"
	"mediahub-go/internal/gateway/hhkan"
)

const (
	hhkanDefaultLimitMin   = 1
	hhkanDefaultLimitMax   = 50
	hhkanDefaultLimitVal   = 20
	hhkanProbeMaxMin       = 1
	hhkanProbeMaxMax       = 50
	hhkanProbeMaxVal       = 5
	hhkanTimeoutSecondsMin = 5
	hhkanTimeoutSecondsMax = 120
	hhkanTimeoutSecondsVal = 30
)

var hhkanBTIHRe = regexp.MustCompile(`(?i)magnet:\?xt=urn:btih:([0-9a-zA-Z]{32,40})`)

// HHKanRuntimeConfig is the single-source-of-truth runtime configuration for hhkan.
type HHKanRuntimeConfig struct {
	Enabled          bool
	BaseURL          string
	Token            string
	DefaultLimit     int
	ProbeMax         int
	TimeoutSeconds   int
	OfflineTargetCID string
	OfflineDryRun    bool
	AllowWholeSeason bool
}

type hhkanExtraConfig struct {
	DefaultLimit     int
	ProbeMax         int
	TimeoutSeconds   int
	OfflineTargetCID string
	OfflineDryRun    bool
	AllowWholeSeason bool
}

type hhkanProvider struct {
	rt     providerRuntime
	native *hhkan.NativeClient
	nowFn  func() time.Time
}

func newHHKanProvider(rt providerRuntime) *hhkanProvider {
	native := hhkan.NewNative(time.Duration(hhkanTimeoutSecondsVal) * time.Second)
	native.SetMagnetCache(rt.loadHHKanMagnet, rt.saveHHKanMagnet)
	return &hhkanProvider{
		rt:     rt,
		native: native,
		nowFn:  time.Now,
	}
}

func (p *hhkanProvider) now() time.Time {
	if p != nil && p.nowFn != nil {
		return p.nowFn()
	}
	return time.Now()
}

func (p *hhkanProvider) Key() string         { return "hhkan" }
func (p *hhkanProvider) DisplayName() string { return "好好看 (HHKan)" }
func (p *hhkanProvider) Capabilities() Capabilities {
	return Capabilities{
		Search:         true,
		Ping:           true,
		Checkin:        false,
		Unlock:         false,
		SupportsMagnet: true,
		Supports115:    false,
	}
}

func normalizeHHKanBaseURL(raw string) string {
	trimmed := strings.TrimRight(strings.TrimSpace(raw), "/")
	switch strings.ToLower(trimmed) {
	case "", "builtin", "native", "http://127.0.0.1:8899", "http://localhost:8899":
		return ""
	default:
		return trimmed
	}
}

func hhkanExtraInt(v any) (int, bool) {
	switch x := v.(type) {
	case int:
		return x, true
	case int64:
		n := int(x)
		return n, int64(n) == x
	case float64:
		n := int(x)
		return n, float64(n) == x
	case json.Number:
		if n, err := x.Int64(); err == nil {
			return hhkanExtraInt(n)
		}
		if f, err := x.Float64(); err == nil {
			return hhkanExtraInt(f)
		}
	case string:
		n, err := strconv.Atoi(strings.TrimSpace(x))
		return n, err == nil
	}
	return 0, false
}

func hhkanExtraBool(v any, fallback bool) bool {
	switch x := v.(type) {
	case nil:
		return fallback
	case bool:
		return x
	case string:
		switch strings.ToLower(strings.TrimSpace(x)) {
		case "true", "1":
			return true
		case "false", "0", "":
			return false
		}
	default:
		if n, ok := hhkanExtraInt(x); ok && (n == 0 || n == 1) {
			return n == 1
		}
	}
	return fallback
}

func clampIntRange(v, minV, maxV int) int {
	if v < minV {
		return minV
	}
	if v > maxV {
		return maxV
	}
	return v
}

func parseHHKanExtra(extra map[string]any) hhkanExtraConfig {
	out := hhkanExtraConfig{
		DefaultLimit:     hhkanDefaultLimitVal,
		ProbeMax:         hhkanProbeMaxVal,
		TimeoutSeconds:   hhkanTimeoutSecondsVal,
		OfflineTargetCID: "",
		OfflineDryRun:    false,
		AllowWholeSeason: false,
	}
	if extra == nil {
		return out
	}
	if n, ok := hhkanExtraInt(extra["default_limit"]); ok {
		out.DefaultLimit = clampIntRange(n, hhkanDefaultLimitMin, hhkanDefaultLimitMax)
	}
	if n, ok := hhkanExtraInt(extra["probe_max"]); ok {
		out.ProbeMax = clampIntRange(n, hhkanProbeMaxMin, hhkanProbeMaxMax)
	}
	if n, ok := hhkanExtraInt(extra["timeout_seconds"]); ok {
		out.TimeoutSeconds = clampIntRange(n, hhkanTimeoutSecondsMin, hhkanTimeoutSecondsMax)
	}
	if s, ok := extra["offline_target_cid"].(string); ok {
		out.OfflineTargetCID = strings.TrimSpace(s)
	}
	if rawDry, exists := extra["offline_dry_run"]; exists {
		// Fail closed when offline_dry_run is explicitly present as null/invalid.
		out.OfflineDryRun = hhkanExtraBool(rawDry, true)
	}
	if rawPack, exists := extra["allow_whole_season"]; exists {
		out.AllowWholeSeason = hhkanExtraBool(rawPack, false)
	}
	return out
}

func (e hhkanExtraConfig) toMap() map[string]any {
	return map[string]any{
		"default_limit":      e.DefaultLimit,
		"probe_max":          e.ProbeMax,
		"timeout_seconds":    e.TimeoutSeconds,
		"offline_target_cid": e.OfflineTargetCID,
		"offline_dry_run":    e.OfflineDryRun,
		"allow_whole_season": e.AllowWholeSeason,
	}
}

func normalizeHHKanExtraMap(extra map[string]any) map[string]any {
	return parseHHKanExtra(extra).toMap()
}

func (p *hhkanProvider) buildClient(cfg ProviderConfig) (*hhkan.Client, hhkanExtraConfig, error) {
	extra := parseHHKanExtra(cfg.Extra)
	timeout := time.Duration(extra.TimeoutSeconds) * time.Second
	normBase := normalizeHHKanBaseURL(cfg.BaseURL)
	if normBase == "" {
		return hhkan.NewWithNative("", "", timeout, p.native), extra, nil
	}
	u, err := ValidateExternalURL(normBase, p.rt.allowPrivate)
	if err != nil {
		return nil, extra, fmt.Errorf("base_url 校验失败: %w", err)
	}
	hc, err := buildSafeHTTPClient(httpClientOptions{
		Timeout:        timeout,
		ProxyURL:       firstNonEmpty(cfg.ProxyURL, p.rt.globalProxyURL),
		AllowedURLs:    []*url.URL{u},
		AllowPrivate:   p.rt.allowPrivate,
		BaseHTTPClient: p.rt.baseHTTPClient,
	})
	if err != nil {
		return nil, extra, err
	}
	return hhkan.NewWithHTTPClient(u.String(), cfg.AppToken, timeout, hc), extra, nil
}

func (p *hhkanProvider) Ping(ctx context.Context, cfg ProviderConfig) (*PingResult, error) {
	start := time.Now()
	client, extra, err := p.buildClient(cfg)
	if err != nil {
		rErr := redactError(err, cfg.AppToken)
		return &PingResult{
			Provider:  p.Key(),
			OK:        false,
			Status:    statusFromErr(rErr),
			LatencyMS: time.Since(start).Milliseconds(),
			Message:   rErr.Error(),
		}, rErr
	}
	pingCtx, cancel := context.WithTimeout(ctx, time.Duration(extra.TimeoutSeconds)*time.Second)
	defer cancel()
	ok, detail := client.Health(pingCtx)
	lat := time.Since(start).Milliseconds()
	mode := client.Mode()
	if !ok {
		cleanDetail := strings.TrimSpace(redactSecretsText(detail, cfg.AppToken))
		msg := "好好看上游不可达"
		if cleanDetail != "" {
			msg = "好好看连通失败: " + cleanDetail
		}
		return &PingResult{
			Provider:  p.Key(),
			OK:        false,
			Status:    "error",
			LatencyMS: lat,
			Message:   msg,
			Details:   map[string]any{"mode": mode},
		}, errors.New(msg)
	}
	msg := "好好看内置协议直连正常"
	if mode == "sidecar" {
		msg = "好好看外部后端连通正常"
	}
	if strings.TrimSpace(detail) != "" {
		msg += " (" + strings.TrimSpace(detail) + ")"
	}
	return &PingResult{
		Provider:  p.Key(),
		OK:        true,
		Status:    "ok",
		LatencyMS: lat,
		Message:   msg,
		Details:   map[string]any{"mode": mode, "upstream": detail},
	}, nil
}

func (p *hhkanProvider) Checkin(_ context.Context, _ ProviderConfig) (*CheckinResult, error) {
	return &CheckinResult{
		Provider: p.Key(),
		OK:       false,
		Status:   "unsupported",
		Message:  "好好看无签到功能",
	}, nil
}

func (p *hhkanProvider) Unlock(_ context.Context, _ ProviderConfig, _ UnlockRequest) (*UnlockResult, error) {
	return &UnlockResult{
		Provider: p.Key(),
		OK:       false,
		Status:   "error",
		Message:  "好好看为公开磁力资源，无需积分解锁",
	}, nil
}

func (p *hhkanProvider) Search(ctx context.Context, cfg ProviderConfig, q SearchQuery) (*SearchResult, error) {
	kw := strings.TrimSpace(q.Keyword)
	if kw == "" {
		return nil, fmt.Errorf("%w: 搜索关键词不能为空", ErrInvalidArgument)
	}
	client, extra, err := p.buildClient(cfg)
	if err != nil {
		return nil, redactError(err, cfg.AppToken)
	}
	searchCtx, cancel := context.WithTimeout(ctx, time.Duration(extra.TimeoutSeconds)*time.Second)
	defer cancel()

	searchLimit := extra.DefaultLimit
	maxCandidates := extra.DefaultLimit
	if q.Limit > 0 {
		clamped := clampIntRange(q.Limit, hhkanDefaultLimitMin, hhkanDefaultLimitMax)
		maxCandidates = clamped
		if clamped < searchLimit {
			searchLimit = clamped
		}
	}

	target := resources.HHKanMatchTarget{
		Title:         kw,
		OriginalTitle: strings.TrimSpace(q.OriginalTitle),
		Aliases:       q.Aliases,
		MediaType:     strings.TrimSpace(q.MediaType),
		TMDBID:        q.TMDBID,
		Year:          q.Year,
		Season:        q.Season,
		PremiereDate:  strings.TrimSpace(q.PremiereDate),
		Now:           p.now(),
	}
	strictMode := q.StrictMatch || q.SubscriptionID > 0 || q.TMDBID > 0 || q.Year > 0 || q.Season > 0 ||
		target.OriginalTitle != "" || len(target.Aliases) > 0 || target.PremiereDate != ""
	if strictMode && resources.IsUnreleasedFutureMovie(target) {
		return &SearchResult{
			Provider:   p.Key(),
			Candidates: []Candidate{},
			Message:    fmt.Sprintf("未上映未来年份电影 (%d)，暂缓匹配", target.Year),
		}, nil
	}

	seen := make(map[string]struct{}, 16)
	candidates, note, err := p.searchOnce(searchCtx, client, extra, q, target, strictMode, kw, searchLimit, maxCandidates, seen)
	if err != nil {
		return nil, redactError(err, cfg.AppToken)
	}
	if strictMode && len(candidates) == 0 && target.OriginalTitle != "" &&
		!strings.EqualFold(target.OriginalTitle, kw) && searchCtx.Err() == nil {
		origCands, origNote, origErr := p.searchOnce(searchCtx, client, extra, q, target, strictMode, target.OriginalTitle, searchLimit, maxCandidates, seen)
		if origErr == nil {
			candidates = append(candidates, origCands...)
			if note == "" {
				note = origNote
			}
		}
	}
	return &SearchResult{
		Provider:   p.Key(),
		Candidates: candidates,
		Message:    note,
	}, nil
}

func (p *hhkanProvider) searchOnce(
	searchCtx context.Context,
	client *hhkan.Client,
	extra hhkanExtraConfig,
	q SearchQuery,
	target resources.HHKanMatchTarget,
	strictMode bool,
	queryText string,
	searchLimit int,
	maxCandidates int,
	seen map[string]struct{},
) ([]Candidate, string, error) {
	items, note, err := client.Search(searchCtx, queryText, searchLimit)
	if err != nil {
		return nil, "", err
	}
	if len(items) == 0 {
		return []Candidate{}, note, nil
	}

	var tier1, tier2 []hhkan.SearchItem
	allowTier2 := strictMode && resources.TargetHasForeignAlias(target)
	for _, item := range items {
		cardMeta := resources.HHKanMatchCandidate{
			CardTitle:      item.Title,
			CardType:       item.Type,
			CardSourceType: item.SourceType,
			CardYear:       item.Year,
			CardEpisodes:   item.Episodes,
			CardTexts:      item.Texts,
		}
		if strictMode {
			ok, titleMatched, _ := resources.ValidateHHKanCard(target, cardMeta)
			if !ok {
				continue
			}
			if titleMatched {
				tier1 = append(tier1, item)
			} else if allowTier2 {
				tier2 = append(tier2, item)
			}
			continue
		}
		// Non-strict free-text console search: still enforce media-type guard and short-drama policy.
		if q.TMDBID <= 0 && resources.HasShortDramaSignal(append([]string{item.Type, item.SourceType, item.Title, item.Episodes}, item.Texts...)...) {
			continue
		}
		if !hhkanCardMatchesMediaType(q.MediaType, cardMeta) {
			continue
		}
		tier1 = append(tier1, item)
	}
	orderedItems := make([]hhkan.SearchItem, 0, len(tier1)+len(tier2))
	orderedItems = append(orderedItems, tier1...)
	orderedItems = append(orderedItems, tier2...)

	probeMax := extra.ProbeMax
	candidates := make([]Candidate, 0, min(maxCandidates, 16))
	var lastProbeErr error
	probedCount := 0
	probeFailures := 0

	for _, item := range orderedItems {
		if probedCount >= probeMax || len(candidates) >= maxCandidates {
			break
		}
		if err := searchCtx.Err(); err != nil {
			if len(candidates) == 0 {
				return nil, "", err
			}
			break
		}
		probedCount++
		var bt *hhkan.BTResult
		var btErr error
		if strings.TrimSpace(item.VodID) != "" {
			bt, btErr = client.BTByVod(searchCtx, item.VodID)
		} else {
			bt, btErr = client.BT(searchCtx, item.I)
		}
		if btErr != nil {
			probeFailures++
			lastProbeErr = btErr
			continue
		}
		if bt == nil || !bt.HasBT || len(bt.Items) == 0 {
			continue
		}

		for _, b := range bt.Items {
			if len(candidates) >= maxCandidates || searchCtx.Err() != nil {
				break
			}
			mid := strings.TrimSpace(b.MagnetID)
			var cached hhkan.MagnetResult
			var hasCached bool
			if mid != "" && p.native != nil {
				cached, hasCached = p.native.LookupCachedMagnet(searchCtx, mid)
			}
			if !hasCached && mid == "" {
				continue
			}

			btName := strings.TrimSpace(firstNonEmpty(b.Name, cached.Name))
			if q.TMDBID <= 0 && resources.HasShortDramaSignal(btName, item.Title, item.Type) {
				continue
			}
			if strings.EqualFold(strings.TrimSpace(q.MediaType), "movie") && resources.HasTVEpisodicSignal(btName) {
				continue
			}
			if strictMode {
				candCheck := resources.ValidateHHKanCandidate(target, resources.HHKanMatchCandidate{
					CardTitle:      item.Title,
					CardType:       item.Type,
					CardSourceType: item.SourceType,
					CardYear:       item.Year,
					CardEpisodes:   item.Episodes,
					CardTexts:      item.Texts,
					Title:          formatHHKanCandidateTitle(item.Title, btName),
					Filename:       btName,
					Year:           strings.TrimSpace(item.Year),
				})
				if !candCheck.Matched {
					continue
				}
			}

			link := ""
			lt := "magnet"
			lazyMagnet := true
			if hasCached && strings.TrimSpace(cached.Magnet) != "" {
				candLink := strings.TrimSpace(cached.Magnet)
				if clt, ok := classifyLinkType(candLink); ok && (clt == "magnet" || clt == "ed2k") {
					link = candLink
					lt = clt
					lazyMagnet = false
				}
			}

			candID := hhkanCandidateID(link, item.VodID, mid, item.I, b.J)
			dedupeKey := strings.ToLower(candID)
			if _, dup := seen[dedupeKey]; dup {
				continue
			}
			seen[dedupeKey] = struct{}{}

			displayTitle := formatHHKanCandidateTitle(item.Title, btName)
			sizeText := strings.TrimSpace(firstNonEmpty(cached.Size, b.Size))
			tags := buildHHKanTags(item, btName)

			meta := map[string]any{
				"vod_id":    strings.TrimSpace(item.VodID),
				"magnet_id": mid,
			}
			if t := strings.TrimSpace(item.Title); t != "" {
				meta["card_title"] = t
			}
			if t := strings.TrimSpace(item.Type); t != "" {
				meta["card_type"] = t
			}
			if t := strings.TrimSpace(item.Year); t != "" {
				meta["card_year"] = t
			}
			if t := strings.TrimSpace(item.Episodes); t != "" {
				meta["card_episodes"] = t
			}
			if lazyMagnet {
				meta["lazy_magnet"] = true
			}

			cand := Candidate{
				ID:           candID,
				Provider:     p.Key(),
				Title:        displayTitle,
				Filename:     btName,
				LinkType:     lt,
				URL:          link,
				SizeText:     sizeText,
				SizeGB:       subscription.ParseSizeToGB(sizeText),
				Year:         strings.TrimSpace(item.Year),
				Tags:         tags,
				Transferable: true,
				Locked:       false,
				UnlockMeta:   meta,
			}
			if link != "" {
				if lt == "magnet" {
					cand.Magnet = link
				} else if lt == "ed2k" {
					cand.ED2K = link
				}
			}
			candidates = append(candidates, cand)
		}
	}

	if len(candidates) == 0 && probedCount > 0 && probeFailures == probedCount && lastProbeErr != nil {
		return nil, "", lastProbeErr
	}
	return candidates, note, nil
}

// ResolveMagnet lazily resolves a single hhkan magnetId using memory cache,
// persistent SQLite cache, and daily quota circuit breaker protection.
func (p *hhkanProvider) ResolveMagnet(ctx context.Context, cfg ProviderConfig, magnetID string) (*hhkan.MagnetResult, error) {
	magnetID = strings.TrimSpace(magnetID)
	if magnetID == "" {
		return nil, fmt.Errorf("%w: magnet_id 不能为空", ErrInvalidArgument)
	}
	if p.native != nil {
		if cached, ok := p.native.LookupCachedMagnet(ctx, magnetID); ok {
			return &cached, nil
		}
		if quotaErr := p.native.CheckQuotaBlocked(); quotaErr != nil {
			return nil, quotaErr
		}
	}
	client, extra, err := p.buildClient(cfg)
	if err != nil {
		return nil, redactError(err, cfg.AppToken)
	}
	resolveCtx, cancel := context.WithTimeout(ctx, time.Duration(extra.TimeoutSeconds)*time.Second)
	defer cancel()

	res, err := client.MagnetByID(resolveCtx, magnetID)
	if err != nil {
		var toastErr *hhkan.UpstreamToastError
		if errors.As(err, &toastErr) {
			if toastErr.QuotaExceeded && p.native != nil {
				p.native.RecordQuotaBlocked(toastErr.Message)
			}
			return nil, toastErr
		}
		if errors.Is(err, hhkan.ErrDailyQuotaExceeded) {
			if p.native != nil {
				p.native.RecordQuotaBlocked(err.Error())
			}
			return nil, err
		}
		return nil, redactError(err, cfg.AppToken)
	}
	if res != nil && strings.TrimSpace(res.Magnet) != "" && p.native != nil && client.Mode() != "builtin" {
		p.native.CacheMagnet(ctx, magnetID, *res)
	}
	return res, nil
}

func hhkanCardMatchesMediaType(mediaType string, card resources.HHKanMatchCandidate) bool {
	mt := strings.ToLower(strings.TrimSpace(mediaType))
	if mt == "" {
		return true
	}
	switch mt {
	case "movie", "film":
		return !resources.CardHasTVSignal(card)
	case "tv", "series":
		return !resources.CardHasMovieSignal(card)
	}
	return true
}

func hhkanCandidateID(link, vodID, magnetID string, idx, j int) string {
	if m := hhkanBTIHRe.FindStringSubmatch(link); len(m) >= 2 {
		return strings.ToLower(m[1])
	}
	if mid := strings.TrimSpace(magnetID); mid != "" {
		return "mid:" + mid
	}
	if vid := strings.TrimSpace(vodID); vid != "" {
		return fmt.Sprintf("%s-%d", vid, j)
	}
	return fmt.Sprintf("item-%d-%d", idx, j)
}

func formatHHKanCandidateTitle(itemTitle, btName string) string {
	t := strings.TrimSpace(itemTitle)
	b := strings.TrimSpace(btName)
	switch {
	case t == "":
		return b
	case b == "":
		return t
	case strings.Contains(b, t):
		return b
	default:
		return t + " · " + b
	}
}

func buildHHKanTags(item hhkan.SearchItem, btName string) []string {
	var tags []string
	add := func(s string) {
		s = strings.TrimSpace(s)
		if s == "" {
			return
		}
		for _, cur := range tags {
			if strings.EqualFold(cur, s) {
				return
			}
		}
		tags = append(tags, s)
	}
	if item.Type != "" {
		add(item.Type)
	}
	if item.Episodes != "" {
		add(item.Episodes)
	}
	if item.Rating != "" {
		add(item.Rating + "分")
	}
	upper := strings.ToUpper(btName)
	for _, kw := range []string{"2160P", "4K", "1080P", "REMUX", "HDR", "DV", "HEVC", "X265"} {
		if strings.Contains(upper, kw) {
			add(kw)
		}
	}
	return tags
}
