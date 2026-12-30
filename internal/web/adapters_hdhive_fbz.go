package web

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"mediahub-go/internal/domain/plugins"
	"mediahub-go/internal/domain/resources"
	"mediahub-go/internal/gateway/emby"
	"mediahub-go/internal/gateway/tmdb"
)

const (
	fbzHDHiveSnapshotTTL = time.Minute
	fbzHDHiveMetaTTL     = time.Minute
	fbzHDHiveSlugTTL     = 30 * time.Minute
	fbzHDHiveSlugMaxSize = 512
)

type fbzHDHiveSlugMeta struct {
	mediaType       string
	tmdbID          int64
	panType         string
	title           string
	effectivePoints *int
	expiresAt       time.Time
	insertedAt      time.Time
}

// FBZHDHiveAdapter implements MediaHub's HDHive plugin contracts on top of FBZ's
// native resource-source plugin API (/api/resource-sources/community.source.hdhive/*).
type FBZHDHiveAdapter struct {
	fbz      *emby.HTTPClient
	tmdb     *tmdb.HTTPClient
	pluginID string
	nowFn    func() time.Time

	mu             sync.Mutex
	snapshot       map[string]any
	snapshotExpiry time.Time
	snapshotRev    uint64

	accounts       []emby.FBZResourceSourceAccount
	accountsExpiry time.Time
	libraries      []emby.FBZResourceSourceLibrary
	libsExpiry     time.Time

	slugCache map[string]fbzHDHiveSlugMeta
}

var (
	_ plugins.HDHiveClient                = (*FBZHDHiveAdapter)(nil)
	_ plugins.HDHiveQueryResolver         = (*FBZHDHiveAdapter)(nil)
	_ plugins.HDHiveAccountProvider       = (*FBZHDHiveAdapter)(nil)
	_ plugins.HDHiveAccountRefresher      = (*FBZHDHiveAdapter)(nil)
	_ plugins.HDHiveAuthorizationProvider = (*FBZHDHiveAdapter)(nil)
	_ plugins.HDHiveFBZFulfiller          = (*FBZHDHiveAdapter)(nil)
)

// NewFBZHDHiveAdapter constructs an HDHive adapter backed by FBZ's native
// community.source.hdhive plugin and MediaHub's TMDB search client.
func NewFBZHDHiveAdapter(fbzClient *emby.HTTPClient, tmdbClient *tmdb.HTTPClient) *FBZHDHiveAdapter {
	return &FBZHDHiveAdapter{
		fbz:       fbzClient,
		tmdb:      tmdbClient,
		pluginID:  emby.DefaultFBZHDHivePluginID,
		nowFn:     time.Now,
		slugCache: make(map[string]fbzHDHiveSlugMeta),
	}
}

func (a *FBZHDHiveAdapter) now() time.Time {
	if a != nil && a.nowFn != nil {
		return a.nowFn()
	}
	return time.Now()
}

func (a *FBZHDHiveAdapter) Configured() bool {
	return a != nil && a.fbz != nil && a.fbz.Configured()
}

// ResolveQuery turns a free-text title into TMDB movie/tv candidates.
func (a *FBZHDHiveAdapter) ResolveQuery(ctx context.Context, query string) ([]plugins.HDHiveSearchCandidate, error) {
	q := strings.TrimSpace(query)
	if q == "" {
		return nil, nil
	}
	if a == nil || a.tmdb == nil || !a.tmdb.Configured() {
		return nil, fmt.Errorf("tmdb client is not configured")
	}
	resp, err := a.tmdb.SearchMulti(ctx, q, 1)
	if err != nil {
		return nil, err
	}
	out := make([]plugins.HDHiveSearchCandidate, 0, 8)
	for _, it := range resp.Results {
		mt := strings.ToLower(strings.TrimSpace(it.MediaType))
		if mt != "movie" && mt != "tv" {
			continue
		}
		title := strings.TrimSpace(it.Title)
		if title == "" {
			title = strings.TrimSpace(it.Name)
		}
		date := strings.TrimSpace(it.ReleaseDate)
		if mt == "tv" {
			date = strings.TrimSpace(it.FirstAirDate)
		}
		year := ""
		if len(date) >= 4 {
			year = date[:4]
		}
		out = append(out, plugins.HDHiveSearchCandidate{
			ID:           it.ID,
			Type:         mt,
			Title:        title,
			Year:         year,
			Overview:     it.Overview,
			PosterPath:   it.PosterPath,
			BackdropPath: it.BackdropPath,
		})
		if len(out) >= 8 {
			break
		}
	}
	return out, nil
}

// Authorized reports whether the FBZ HDHive plugin is currently bound and connected.
func (a *FBZHDHiveAdapter) Authorized(ctx context.Context) bool {
	if !a.Configured() {
		return false
	}
	info, err := a.AccountInfo(ctx)
	if err != nil {
		return false
	}
	auth, _ := info["authorized"].(bool)
	return auth
}

// AccountInfo returns a 60s-cached account snapshot from FBZ's HDHive plugin.
func (a *FBZHDHiveAdapter) AccountInfo(ctx context.Context) (map[string]any, error) {
	return a.accountInfo(ctx, false)
}

// RefreshAccountInfo bypasses the snapshot cache and fetches fresh account state from FBZ.
func (a *FBZHDHiveAdapter) RefreshAccountInfo(ctx context.Context) (map[string]any, error) {
	return a.accountInfo(ctx, true)
}

func (a *FBZHDHiveAdapter) invalidateSnapshot() {
	if a == nil {
		return
	}
	a.mu.Lock()
	a.snapshotRev++
	a.snapshot = nil
	a.snapshotExpiry = time.Time{}
	a.mu.Unlock()
}

func (a *FBZHDHiveAdapter) accountInfo(ctx context.Context, refresh bool) (map[string]any, error) {
	if !a.Configured() {
		return nil, emby.ErrNotConfigured
	}
	now := a.now()
	a.mu.Lock()
	if !refresh && a.snapshot != nil && now.Before(a.snapshotExpiry) {
		cloned := maps.Clone(a.snapshot)
		a.mu.Unlock()
		return cloned, nil
	}
	if refresh {
		a.snapshotRev++
		a.snapshot = nil
		a.snapshotExpiry = time.Time{}
	}
	rev := a.snapshotRev
	a.mu.Unlock()

	status, err := a.fbz.FBZResourceSourceAuthStatus(ctx, a.pluginID)
	if err != nil {
		return nil, err
	}

	fetchedAt := a.now()
	info := map[string]any{
		"source":             "fbz",
		"provider_label":     "FBZ 插件",
		"bound":              status.Bound,
		"connected":          status.Connected,
		"bridge_ready":       status.BridgeReady,
		"today_points_spent": status.TodayPointsSpent,
		"fetched_at":         fetchedAt.UTC().Format(time.RFC3339),
	}
	if status.Status != "" {
		info["status"] = status.Status
	}

	if !status.Bound || !status.Connected {
		info["authorized"] = false
		a.storeSnapshot(rev, info, fetchedAt)
		return maps.Clone(info), nil
	}

	info["authorized"] = true
	if me, meErr := a.fbz.FBZResourceSourceAccountMe(ctx, a.pluginID); meErr == nil && me != nil {
		applyFBZAccountMe(info, me)
	} else {
		applyFBZAuthFallbackProfile(info, status)
	}

	// Ensure basic identity fallback from auth/status if missing in /account/me.
	if info["id"] == nil && strings.TrimSpace(string(status.HDHiveUserID)) != "" {
		info["id"] = string(status.HDHiveUserID)
	}
	if info["username"] == nil && strings.TrimSpace(status.HDHiveUsername) != "" {
		info["username"] = strings.TrimSpace(status.HDHiveUsername)
	}
	if info["nickname"] == nil && strings.TrimSpace(status.HDHiveNickname) != "" {
		info["nickname"] = strings.TrimSpace(status.HDHiveNickname)
	}
	if blocked, ok := info["is_blocked"].(bool); ok && blocked {
		info["authorized"] = false
	}

	a.storeSnapshot(rev, info, fetchedAt)
	return maps.Clone(info), nil
}

func (a *FBZHDHiveAdapter) storeSnapshot(rev uint64, info map[string]any, fetchedAt time.Time) {
	a.mu.Lock()
	if rev == a.snapshotRev {
		a.snapshot = maps.Clone(info)
		a.snapshotExpiry = fetchedAt.Add(fbzHDHiveSnapshotTTL)
	}
	a.mu.Unlock()
}

func applyFBZAccountMe(dst map[string]any, me *emby.FBZResourceSourceAccountMe) {
	if strings.TrimSpace(string(me.ID)) != "" {
		dst["id"] = string(me.ID)
	}
	if strings.TrimSpace(me.Username) != "" {
		dst["username"] = strings.TrimSpace(me.Username)
	}
	if strings.TrimSpace(me.Nickname) != "" {
		dst["nickname"] = strings.TrimSpace(me.Nickname)
	}
	if strings.TrimSpace(me.AvatarURL) != "" {
		dst["avatar_url"] = strings.TrimSpace(me.AvatarURL)
	}
	if me.Points != nil {
		dst["points"] = *me.Points
	}
	if me.SigninDaysTotal != nil {
		dst["signin_days_total"] = *me.SigninDaysTotal
	}
	if me.ShareNum != nil {
		dst["share_num"] = *me.ShareNum
	}
	if me.Level != nil {
		dst["level"] = me.Level
	}
	if me.IsForeverVIP != nil {
		dst["is_forever_vip"] = *me.IsForeverVIP
	}
	if me.IsVIP != nil {
		dst["is_vip"] = *me.IsVIP
	}
	if me.IsBlocked != nil {
		dst["is_blocked"] = *me.IsBlocked
	}
	if me.CheckedInToday != nil {
		dst["checked_in_today"] = *me.CheckedInToday
	}
	if me.WeeklyFreeQuota != nil {
		dst["weekly_free_quota"] = *me.WeeklyFreeQuota
	}
	if me.WeeklyFreeQuotaRemaining != nil {
		dst["weekly_free_quota_remaining"] = *me.WeeklyFreeQuotaRemaining
	}
	if me.WeeklyFreeQuotaUnlimited != nil {
		dst["weekly_free_quota_unlimited"] = *me.WeeklyFreeQuotaUnlimited
	}
	if me.BonusQuota != nil {
		dst["bonus_quota"] = *me.BonusQuota
	}
	if strings.TrimSpace(me.VIPExpirationDate) != "" {
		dst["vip_expiration_date"] = strings.TrimSpace(me.VIPExpirationDate)
	}
	// Tolerate nested user_meta in case upstream forwards raw RE0 /me payload.
	if meta, ok := me.Raw["user_meta"].(map[string]any); ok {
		for _, k := range []string{"points", "signin_days_total", "share_num", "checked_in_today", "bonus_quota"} {
			if dst[k] == nil {
				copyHDHiveScalar(dst, k, meta, k)
			}
		}
	}
}

func applyFBZAuthFallbackProfile(dst map[string]any, status *emby.FBZResourceSourceAuthStatus) {
	if status == nil || len(status.Profile) == 0 {
		return
	}
	keys := []string{
		"id", "username", "nickname", "avatar_url", "points", "signin_days_total",
		"share_num", "level", "is_vip", "is_forever_vip", "is_blocked",
		"checked_in_today", "weekly_free_quota", "weekly_free_quota_remaining",
		"weekly_free_quota_unlimited", "bonus_quota", "vip_expiration_date",
	}
	for _, k := range keys {
		copyHDHiveScalar(dst, k, status.Profile, k)
	}
	if meta, ok := status.Profile["user_meta"].(map[string]any); ok {
		for _, k := range []string{"points", "signin_days_total", "share_num", "checked_in_today", "bonus_quota"} {
			if dst[k] == nil {
				copyHDHiveScalar(dst, k, meta, k)
			}
		}
	}
}

// Checkin executes daily HDHive check-in through FBZ and invalidates cached account state.
func (a *FBZHDHiveAdapter) Checkin(ctx context.Context, _ string, mode string) (*plugins.HDHiveCheckinOutcome, error) {
	if !a.Configured() {
		return nil, emby.ErrNotConfigured
	}
	isGambler := strings.EqualFold(strings.TrimSpace(mode), "gambler")
	res, err := a.fbz.FBZResourceSourceCheckin(ctx, a.pluginID, isGambler)
	a.invalidateSnapshot()
	if err != nil {
		return nil, err
	}
	msg := strings.TrimSpace(res.Message)
	if msg == "" {
		if res.AlreadyCheckedIn {
			msg = "今日已签到"
		} else {
			msg = "签到成功"
		}
	}
	return &plugins.HDHiveCheckinOutcome{
		Success:      true,
		PointsEarned: res.PointsEarned,
		Message:      msg,
	}, nil
}

// Search queries HDHive resources for a TMDB ID through FBZ's native plugin.
func (a *FBZHDHiveAdapter) Search(ctx context.Context, req plugins.HDHiveSearchRequest) ([]plugins.HDHiveSearchItem, error) {
	if !a.Configured() {
		return nil, emby.ErrNotConfigured
	}
	tmdbStr := strings.TrimSpace(req.TMDBID)
	if tmdbStr == "" {
		return []plugins.HDHiveSearchItem{}, nil
	}
	tmdbID, err := strconv.ParseInt(tmdbStr, 10, 64)
	if err != nil || tmdbID <= 0 {
		return []plugins.HDHiveSearchItem{}, nil
	}
	mediaType := strings.ToLower(strings.TrimSpace(req.MediaType))
	if mediaType != "tv" {
		mediaType = "movie"
	}

	res, err := a.fbz.FBZResourceSourceSearch(ctx, a.pluginID, mediaType, tmdbID)
	if err != nil {
		return nil, err
	}

	items := make([]plugins.HDHiveSearchItem, 0, len(res.Items))
	for _, entry := range res.Items {
		if entry == nil {
			continue
		}
		item, slugMeta := a.mapFBZSearchEntry(entry, mediaType, tmdbID)
		if item.Slug != "" {
			a.putSlugMeta(item.Slug, slugMeta)
		}
		items = append(items, item)
	}
	return items, nil
}

func (a *FBZHDHiveAdapter) mapFBZSearchEntry(entry map[string]any, mediaType string, tmdbID int64) (plugins.HDHiveSearchItem, fbzHDHiveSlugMeta) {
	raw := maps.Clone(entry)
	if raw == nil {
		raw = map[string]any{}
	}

	// CRITICAL PITFALL 1: FBZ emits quality ranking as "score". Never leave "score"
	// (or ambiguous alias keys) in raw because plugins.hdhiveRawPointsCost reads "score"
	// as unlock points.
	if scoreVal, hasScore := raw["score"]; hasScore {
		raw["fbz_score"] = scoreVal
		delete(raw, "score")
	}
	delete(raw, "points")
	delete(raw, "points_cost")
	delete(raw, "cost")

	slug := hdhiveStr(raw, "slug")
	title := hdhiveStr(raw, "title", "resourceTitle", "resource_title", "name")
	panType := hdhiveStr(raw, "panType", "pan_type", "website")
	website := hdhiveStr(raw, "website", "panType", "pan_type")
	shareSize := hdhiveStr(raw, "shareSize", "share_size", "size")
	remark := hdhiveStr(raw, "remark")
	mediaURL := hdhiveStr(raw, "mediaUrl", "media_url", "pageUrl", "page_url")
	isUnlocked := hdhiveBool(raw, "isUnlocked", "is_unlocked")
	isOfficial := hdhiveBool(raw, "isOfficial", "is_official")

	unlockPoints, hasUnlock := fbzLookupInt(raw, "unlockPoints", "unlock_points")
	if hasUnlock && unlockPoints < 0 {
		hasUnlock = false
	}
	effectivePoints, hasEffective := fbzLookupInt(raw, "effectivePoints", "effective_points")
	if hasEffective && effectivePoints < 0 {
		hasEffective = false
	}
	pointsKnown := hasEffective || hasUnlock || isUnlocked
	pointsCost := 0
	var cachedEffectivePoints *int

	raw["slug"] = slug
	raw["title"] = title
	if panType != "" {
		raw["pan_type"] = panType
	}
	if website != "" {
		raw["website"] = website
	}
	if shareSize != "" {
		raw["share_size"] = shareSize
	}
	if !pointsKnown {
		raw["unlock_points_known"] = false
		delete(raw, "unlock_points")
		delete(raw, "effective_points")
	} else {
		resolvedPoints := unlockPoints
		if hasEffective {
			resolvedPoints = effectivePoints
		} else if isUnlocked {
			resolvedPoints = 0
		}
		pointsCost = resolvedPoints
		raw["unlock_points"] = pointsCost
		raw["effective_points"] = resolvedPoints
		raw["unlock_points_known"] = true
		epCopy := resolvedPoints
		cachedEffectivePoints = &epCopy
	}
	raw["is_unlocked"] = isUnlocked
	raw["is_official"] = isOfficial
	if remark != "" {
		raw["remark"] = remark
	}
	if mediaURL != "" {
		raw["media_url"] = mediaURL
	}
	raw["media_type"] = mediaType
	raw["tmdb_id"] = strconv.FormatInt(tmdbID, 10)

	if v, ok := raw["supportedByFbz"]; ok && v != nil {
		raw["supported_by_fbz"] = v
	}
	if v, ok := raw["supportedDeliveryModes"]; ok && v != nil {
		raw["supported_delivery_modes"] = v
	}
	if v, ok := raw["canPreviewFiles"]; ok && v != nil {
		raw["can_preview_files"] = v
	}
	if panLabel := hdhiveStr(raw, "panLabel", "pan_label"); panLabel != "" {
		raw["pan_label"] = panLabel
	}
	if panTone := hdhiveStr(raw, "panTone", "pan_tone"); panTone != "" {
		raw["pan_tone"] = panTone
	}
	if panHint := hdhiveStr(raw, "panHint", "pan_hint"); panHint != "" {
		raw["pan_hint"] = panHint
	}
	if unlockedCount, ok := fbzLookupInt(raw, "unlockedUsersCount", "unlocked_users_count"); ok {
		raw["unlocked_users_count"] = unlockedCount
	}
	if v := hdhiveStr(raw, "validateMessage", "validate_message"); v != "" {
		raw["validate_message"] = v
	}
	if v := hdhiveStr(raw, "lastValidatedAt", "last_validated_at"); v != "" {
		raw["last_validated_at"] = v
	}
	if v := hdhiveStr(raw, "createdAt", "created_at"); v != "" {
		raw["created_at"] = v
	}
	if v := hdhiveStr(raw, "updatedAt", "updated_at"); v != "" {
		raw["updated_at"] = v
	}
	if sharer, ok := raw["sharer"].(map[string]any); ok && len(sharer) > 0 {
		if _, hasUser := raw["user"]; !hasUser || raw["user"] == nil {
			raw["user"] = sharer
		}
	}

	// CRITICAL PITFALL 2: FBZ maps unknown/null validate_status to "pending",
	// whereas plugins/resource_search.go rejects non-empty values != "valid".
	rawStatus := strings.TrimSpace(hdhiveStr(raw, "validateStatus", "validate_status"))
	switch strings.ToLower(rawStatus) {
	case "valid", "有效":
		raw["validate_status"] = "valid"
	case "invalid", "无效":
		raw["validate_status"] = "invalid"
	case "pending":
		raw["validate_status"] = ""
		raw["fbz_validate_status"] = "pending"
	case "":
		raw["validate_status"] = ""
	default:
		raw["validate_status"] = rawStatus
	}

	// Extract resolution / source / subtitle / HDR / codec tags from FBZ tags array.
	resolutions, sources, subtitles, hdrs, videoCodecs, audioCodecs := extractFBZTags(raw)
	if len(resolutions) > 0 {
		raw["video_resolution"] = toAnySlice(resolutions)
	}
	if len(sources) > 0 {
		raw["source"] = toAnySlice(sources)
	}
	if len(subtitles) > 0 {
		raw["subtitle_language"] = toAnySlice(subtitles)
	}
	if len(videoCodecs) > 0 {
		raw["video_codec"] = toAnySlice(videoCodecs)
	}
	if len(audioCodecs) > 0 {
		raw["audio_codec"] = toAnySlice(audioCodecs)
	}

	qualityParts := make([]string, 0, 3)
	if len(resolutions) > 0 {
		qualityParts = append(qualityParts, resolutions[0])
	}
	if len(sources) > 0 {
		qualityParts = append(qualityParts, sources[0])
	}
	if len(hdrs) > 0 {
		qualityParts = append(qualityParts, hdrs[0])
	}
	quality := strings.Join(qualityParts, " ")

	meta := fbzHDHiveSlugMeta{
		mediaType:       mediaType,
		tmdbID:          tmdbID,
		panType:         panType,
		title:           title,
		effectivePoints: cachedEffectivePoints,
	}

	item := plugins.HDHiveSearchItem{
		Slug:        slug,
		ResourceID:  hdhiveStr(raw, "resourceId", "resource_id", "id"),
		Title:       title,
		MediaType:   mediaType,
		TMDBID:      strconv.FormatInt(tmdbID, 10),
		Quality:     quality,
		Size:        shareSize,
		PointsCost:  pointsCost,
		Unlocked:    isUnlocked,
		SourceGroup: hdhiveStr(raw, "sourceGroup", "source_group", "remark"),
		Raw:         raw,
	}
	return item, meta
}

func extractFBZTags(raw map[string]any) (resolutions, sources, subtitles, hdrs, videoCodecs, audioCodecs []string) {
	appendUnique := func(dst *[]string, s string) {
		s = strings.TrimSpace(s)
		if s == "" {
			return
		}
		for _, existing := range *dst {
			if strings.EqualFold(existing, s) {
				return
			}
		}
		*dst = append(*dst, s)
	}
	collectExisting := func(dst *[]string, keys ...string) {
		for _, k := range keys {
			switch v := raw[k].(type) {
			case string:
				appendUnique(dst, v)
			case []any:
				for _, entry := range v {
					if s, ok := entry.(string); ok {
						appendUnique(dst, s)
					}
				}
			case []string:
				for _, s := range v {
					appendUnique(dst, s)
				}
			}
		}
	}
	collectExisting(&resolutions, "video_resolution", "videoResolution")
	collectExisting(&sources, "source")
	collectExisting(&subtitles, "subtitle_language", "subtitleLanguage")
	collectExisting(&videoCodecs, "video_codec", "videoCodec")
	collectExisting(&audioCodecs, "audio_codec", "audioCodec")

	if tags, ok := raw["tags"].([]any); ok {
		for _, entry := range tags {
			tm, ok := entry.(map[string]any)
			if !ok {
				continue
			}
			cat := strings.ToLower(strings.TrimSpace(hdhiveStr(tm, "category", "type", "group")))
			label := hdhiveStr(tm, "label", "name", "value", "text")
			if label == "" {
				continue
			}
			switch cat {
			case "resolution", "video_resolution":
				appendUnique(&resolutions, label)
			case "source", "media_source":
				appendUnique(&sources, label)
			case "subtitle", "subtitles", "subtitle_language":
				appendUnique(&subtitles, label)
			case "hdr", "dynamic_range", "video_range":
				appendUnique(&hdrs, label)
			case "codec", "video_codec", "encode":
				appendUnique(&videoCodecs, label)
			case "audio", "audio_codec":
				appendUnique(&audioCodecs, label)
			}
		}
	}
	return resolutions, sources, subtitles, hdrs, videoCodecs, audioCodecs
}

func toAnySlice(vals []string) []any {
	out := make([]any, len(vals))
	for i, v := range vals {
		out[i] = v
	}
	return out
}

func fbzLookupInt(m map[string]any, keys ...string) (int, bool) {
	for _, k := range keys {
		switch v := m[k].(type) {
		case int:
			return v, true
		case int64:
			return int(v), true
		case float64:
			return int(v), true
		}
	}
	return 0, false
}

func (a *FBZHDHiveAdapter) putSlugMeta(slug string, meta fbzHDHiveSlugMeta) {
	if a == nil || slug == "" {
		return
	}
	now := a.now()
	meta.insertedAt = now
	meta.expiresAt = now.Add(fbzHDHiveSlugTTL)
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.slugCache == nil {
		a.slugCache = make(map[string]fbzHDHiveSlugMeta)
	}
	if len(a.slugCache) >= fbzHDHiveSlugMaxSize {
		// Evict expired first.
		for k, v := range a.slugCache {
			if !now.Before(v.expiresAt) {
				delete(a.slugCache, k)
			}
		}
		// If still at capacity, evict oldest inserted entry.
		if len(a.slugCache) >= fbzHDHiveSlugMaxSize {
			var oldestKey string
			var oldestTime time.Time
			first := true
			for k, v := range a.slugCache {
				if first || v.insertedAt.Before(oldestTime) {
					oldestKey = k
					oldestTime = v.insertedAt
					first = false
				}
			}
			if !first {
				delete(a.slugCache, oldestKey)
			}
		}
	}
	a.slugCache[slug] = meta
}

func (a *FBZHDHiveAdapter) getSlugMeta(slug string) (fbzHDHiveSlugMeta, bool) {
	if a == nil || slug == "" {
		return fbzHDHiveSlugMeta{}, false
	}
	now := a.now()
	a.mu.Lock()
	defer a.mu.Unlock()
	meta, ok := a.slugCache[slug]
	if !ok {
		return fbzHDHiveSlugMeta{}, false
	}
	if !now.Before(meta.expiresAt) {
		delete(a.slugCache, slug)
		return fbzHDHiveSlugMeta{}, false
	}
	return meta, true
}

func (a *FBZHDHiveAdapter) getAccountsAndLibraries(ctx context.Context) ([]emby.FBZResourceSourceAccount, []emby.FBZResourceSourceLibrary, error) {
	now := a.now()
	a.mu.Lock()
	cachedAccounts := a.accounts
	accountsValid := a.accounts != nil && now.Before(a.accountsExpiry)
	cachedLibs := a.libraries
	libsValid := a.libraries != nil && now.Before(a.libsExpiry)
	a.mu.Unlock()

	var err error
	if !accountsValid {
		cachedAccounts, err = a.fbz.FBZResourceSourceAccounts(ctx)
		if err != nil {
			return nil, nil, err
		}
		a.mu.Lock()
		a.accounts = cachedAccounts
		a.accountsExpiry = a.now().Add(fbzHDHiveMetaTTL)
		a.mu.Unlock()
	}
	if !libsValid {
		cachedLibs, err = a.fbz.FBZResourceSourceLibraries(ctx)
		if err != nil {
			return nil, nil, err
		}
		a.mu.Lock()
		a.libraries = cachedLibs
		a.libsExpiry = a.now().Add(fbzHDHiveMetaTTL)
		a.mu.Unlock()
	}
	return cachedAccounts, cachedLibs, nil
}

// FulfillHDHive executes atomic unlock + transfer + scan/ingest via FBZ's native
// resource-source plugin API.
func (a *FBZHDHiveAdapter) FulfillHDHive(ctx context.Context, req plugins.HDHiveFBZFulfillRequest) (*plugins.HDHiveFBZFulfillOutcome, error) {
	if !a.Configured() {
		return nil, emby.ErrNotConfigured
	}
	slug := strings.TrimSpace(req.Slug)
	if slug == "" {
		return nil, fmt.Errorf("%w: 缺少影巢资源标识（slug）", plugins.ErrInvalidArgument)
	}

	mediaType := strings.ToLower(strings.TrimSpace(req.MediaType))
	tmdbID := req.TMDBID
	panType := strings.TrimSpace(req.PanType)
	title := strings.TrimSpace(req.Title)
	expectedPoints := req.ExpectedPoints

	if cached, ok := a.getSlugMeta(slug); ok {
		if mediaType == "" {
			mediaType = cached.mediaType
		}
		if tmdbID <= 0 {
			tmdbID = cached.tmdbID
		}
		if panType == "" {
			panType = cached.panType
		}
		if title == "" {
			title = cached.title
		}
		if expectedPoints == nil && cached.effectivePoints != nil {
			v := *cached.effectivePoints
			expectedPoints = &v
		}
	}

	if mediaType != "movie" && mediaType != "tv" {
		return nil, fmt.Errorf("%w: 缺少有效的媒体类型（movie/tv），无法通过 FBZ 影巢插件执行入库", plugins.ErrInvalidArgument)
	}
	if tmdbID <= 0 {
		return nil, fmt.Errorf("%w: 缺少有效的 TMDB ID，无法通过 FBZ 影巢插件执行入库", plugins.ErrInvalidArgument)
	}
	if title == "" {
		title = strings.TrimSpace(req.ResourceTitle)
	}
	if title == "" {
		title = slug
	}
	panType = normalizeFBZPanType(panType)

	accounts, libraries, err := a.getAccountsAndLibraries(ctx)
	if err != nil {
		return nil, err
	}

	account, ok := selectFBZResourceAccount(accounts, panType)
	if !ok {
		return nil, fmt.Errorf("FBZ 未找到可用于 %s 的就绪存储账号，请在 FBZ 存储管理中检查账号状态", panType)
	}
	library, ok := selectFBZResourceLibrary(libraries, mediaType)
	if !ok {
		return nil, fmt.Errorf("FBZ 未找到匹配 %s 的目标媒体库，请先在 FBZ 中配置对应媒体库", mediaType)
	}

	selectedEpisodes := make([]string, 0, len(req.SelectedEpisodes)+len(req.TargetEpisodes))
	for _, ep := range req.SelectedEpisodes {
		if s := strings.TrimSpace(ep); s != "" {
			selectedEpisodes = append(selectedEpisodes, s)
		}
	}
	if len(selectedEpisodes) == 0 && req.TargetSeason > 0 && len(req.TargetEpisodes) > 0 {
		for _, ep := range req.TargetEpisodes {
			if ep > 0 {
				selectedEpisodes = append(selectedEpisodes, fmt.Sprintf("S%02dE%02d", req.TargetSeason, ep))
			}
		}
	}

	deliveryMode := selectFBZDeliveryMode(account, panType, mediaType, selectedEpisodes)
	fulfillReq := emby.FBZResourceSourceFulfillRequest{
		MediaType:       mediaType,
		TMDBID:          tmdbID,
		Title:           title,
		Slug:            slug,
		ResourceTitle:   strings.TrimSpace(req.ResourceTitle),
		PanType:         panType,
		ExpectedPoints:  expectedPoints,
		DeliveryMode:    deliveryMode,
		AccountRefKind:  account.RefKind,
		AccountID:       string(account.ID),
		AccountProvider: account.Provider,
		TargetLibraryID: library.ID,
	}
	if deliveryMode == "transfer_missing" || deliveryMode == "share_missing" {
		fulfillReq.SelectedEpisodes = selectedEpisodes
	}
	if cid := strings.TrimSpace(req.TargetCID); cid != "" && cid != "0" &&
		isFBZAccount115(account) &&
		(deliveryMode == "transfer_full" || deliveryMode == "transfer_missing" || deliveryMode == "offline_ed2k") {
		fulfillReq.TargetDirID = cid
	}
	if sub := strings.TrimSpace(req.SubfolderName); sub != "" {
		fulfillReq.SubfolderName = sub
	}

	res, err := a.fbz.FBZResourceSourceFulfill(ctx, a.pluginID, fulfillReq)
	if err != nil {
		if emby.IsFBZInsufficientPointsError(err) {
			return nil, fmt.Errorf("%w: %s", resources.ErrHDHiveInsufficientPoints, err.Error())
		}
		return nil, err
	}

	a.invalidateSnapshot()
	summary := strings.TrimSpace(res.Summary)
	if summary == "" {
		summary = fmt.Sprintf("已通过 FBZ 插件（%s）提交转存入库至「%s」", deliveryMode, library.Name)
	}
	return &plugins.HDHiveFBZFulfillOutcome{
		Success:      true,
		Summary:      summary,
		JobID:        string(res.JobID),
		DeliveryMode: res.DeliveryMode,
		AccountID:    string(account.ID),
		AccountName:  account.Name,
		LibraryID:    library.ID,
		LibraryName:  library.Name,
		PointsCost:   res.PointsCost,
		AlreadyOwned: res.AlreadyOwned,
	}, nil
}

// Unlock unlocks an HDHive resource through FBZ's native /unlock endpoint
// (POST /api/resource-sources/community.source.hdhive/unlock) and returns the
// resolved 115/quark/pan share URL (with accessCode attached when applicable)
// or magnet/ed2k offline link.
func (a *FBZHDHiveAdapter) Unlock(ctx context.Context, req plugins.HDHiveUnlockRequest) (*plugins.HDHiveUnlockOutcome, error) {
	if !a.Configured() {
		return nil, emby.ErrNotConfigured
	}
	slug := strings.TrimSpace(req.Slug)
	if slug == "" {
		return nil, fmt.Errorf("%w: 缺少影巢资源标识（slug）", plugins.ErrInvalidArgument)
	}
	res, err := a.fbz.FBZResourceSourceUnlock(ctx, a.pluginID, slug)
	a.invalidateSnapshot()
	if err != nil {
		if emby.IsFBZInsufficientPointsError(err) {
			return nil, fmt.Errorf("%w: %s", resources.ErrHDHiveInsufficientPoints, err.Error())
		}
		return nil, err
	}
	rawLink := strings.TrimSpace(res.FullURL)
	if rawLink == "" {
		rawLink = strings.TrimSpace(res.URL)
	}
	if rawLink == "" {
		return nil, errors.New("FBZ 影巢插件解锁成功但未返回有效链接")
	}

	accessCode := strings.TrimSpace(res.AccessCode)
	finalLink := rawLink
	lowerLink := strings.ToLower(rawLink)
	if !strings.HasPrefix(lowerLink, "magnet:") && !strings.HasPrefix(lowerLink, "ed2k:") {
		parsed, parseErr := url.Parse(rawLink)
		if parseErr != nil || (parsed.Scheme != "https" && parsed.Scheme != "http") || parsed.Host == "" || parsed.User != nil {
			return nil, errors.New("FBZ 影巢插件未返回有效的解锁链接")
		}
		if accessCode != "" {
			q := parsed.Query()
			if q.Get("password") == "" && q.Get("pwd") == "" {
				q.Set("password", accessCode)
				parsed.RawQuery = q.Encode()
			}
		}
		finalLink = parsed.String()
	}

	msg := strings.TrimSpace(res.Message)
	if msg == "" {
		if res.AlreadyOwned {
			msg = "资源已解锁（已拥有，未重复扣分）"
		} else {
			msg = "解锁成功"
		}
	}
	return &plugins.HDHiveUnlockOutcome{
		Success:      true,
		ShareURL:     finalLink,
		AccessCode:   accessCode,
		AlreadyOwned: res.AlreadyOwned,
		PointsCost:   res.PointsCost,
		Message:      msg,
	}, nil
}

func normalizeFBZPanType(raw string) string {
	lower := strings.ToLower(strings.TrimSpace(raw))
	switch lower {
	case "", "115", "cloud115", "115网盘", "115pan":
		return "115"
	case "quark", "夸克", "夸克网盘", "quarkpan":
		return "quark"
	case "ed2k":
		return "ed2k"
	case "magnet":
		return "magnet"
	default:
		return lower
	}
}

func isFBZAccount115(acc emby.FBZResourceSourceAccount) bool {
	pan := strings.ToLower(strings.TrimSpace(acc.PanType))
	prov := strings.ToLower(strings.TrimSpace(acc.Provider))
	ref := strings.ToLower(strings.TrimSpace(acc.RefKind))
	return pan == "115" || pan == "cloud115" || prov == "cloud115" || prov == "115" || ref == "share_115"
}

func selectFBZResourceAccount(accounts []emby.FBZResourceSourceAccount, panType string) (emby.FBZResourceSourceAccount, bool) {
	ready := make([]emby.FBZResourceSourceAccount, 0, len(accounts))
	for _, acc := range accounts {
		if strings.EqualFold(strings.TrimSpace(acc.Status), "ready") {
			ready = append(ready, acc)
		}
	}
	pan := strings.ToLower(strings.TrimSpace(panType))
	switch pan {
	case "", "115", "cloud115", "115网盘", "115pan":
		// 1. Prefer v1 cloud115 with transfer support.
		for _, acc := range ready {
			if strings.EqualFold(acc.RefKind, "v1") && strings.EqualFold(acc.Provider, "cloud115") && acc.SupportsTransfer {
				return acc, true
			}
		}
		// 2. Fallback to any ready 115 account supporting transfer.
		for _, acc := range ready {
			if isFBZAccount115(acc) && acc.SupportsTransfer {
				return acc, true
			}
		}
		// 3. Fallback to direct-share 115 account (e.g. share_115).
		for _, acc := range ready {
			if isFBZAccount115(acc) && acc.SupportsDirectShare {
				return acc, true
			}
		}
		return emby.FBZResourceSourceAccount{}, false
	case "ed2k", "magnet":
		for _, acc := range ready {
			if strings.EqualFold(acc.RefKind, "v1") && strings.EqualFold(acc.Provider, "cloud115") && acc.SupportsEd2kOffline {
				return acc, true
			}
		}
		for _, acc := range ready {
			if acc.SupportsEd2kOffline {
				return acc, true
			}
		}
		return emby.FBZResourceSourceAccount{}, false
	default:
		for _, acc := range ready {
			if (strings.EqualFold(acc.PanType, pan) || strings.EqualFold(acc.Provider, pan)) && acc.SupportsTransfer {
				return acc, true
			}
		}
		for _, acc := range ready {
			if (strings.EqualFold(acc.PanType, pan) || strings.EqualFold(acc.Provider, pan)) && acc.SupportsDirectShare {
				return acc, true
			}
		}
		return emby.FBZResourceSourceAccount{}, false
	}
}

func selectFBZDeliveryMode(acc emby.FBZResourceSourceAccount, panType, mediaType string, selectedEpisodes []string) string {
	pan := strings.ToLower(strings.TrimSpace(panType))
	if pan == "ed2k" || pan == "magnet" {
		return "offline_ed2k"
	}
	wantMissing := mediaType == "tv" && len(selectedEpisodes) > 0
	if acc.SupportsTransfer {
		if wantMissing && acc.SupportsUnpackTransfer {
			return "transfer_missing"
		}
		return "transfer_full"
	}
	if acc.SupportsDirectShare {
		if wantMissing {
			return "share_missing"
		}
		return "share_full"
	}
	return "transfer_full"
}

func isFBZAdultLibraryName(name string) bool {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return false
	}
	for _, kw := range []string{"麻豆", "合集", "里番", "小姐姐"} {
		if strings.Contains(trimmed, kw) {
			return true
		}
	}
	lower := strings.ToLower(trimmed)
	for _, kw := range []string{"cospuri", "adult", "r18", "jav", "nsfw"} {
		if strings.Contains(lower, kw) {
			return true
		}
	}
	return false
}

func selectFBZResourceLibrary(libraries []emby.FBZResourceSourceLibrary, mediaType string) (emby.FBZResourceSourceLibrary, bool) {
	wantType := "movies"
	if strings.EqualFold(strings.TrimSpace(mediaType), "tv") {
		wantType = "tvshows"
	}
	// 1. Exact non-adult match.
	for _, lib := range libraries {
		if strings.EqualFold(strings.TrimSpace(lib.LibraryType), wantType) && !lib.IsAdult && !isFBZAdultLibraryName(lib.Name) {
			return lib, true
		}
	}
	// 2. Mixed non-adult fallback.
	for _, lib := range libraries {
		if strings.EqualFold(strings.TrimSpace(lib.LibraryType), "mixed") && !lib.IsAdult && !isFBZAdultLibraryName(lib.Name) {
			return lib, true
		}
	}
	return emby.FBZResourceSourceLibrary{}, false
}
