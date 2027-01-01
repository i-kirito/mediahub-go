package web

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"regexp"
	"sort"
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
	fbzHDHiveRoutingTTL  = 30 * time.Second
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

	routing       *emby.FBZStorageRoutingResponse
	routingExpiry time.Time
	routingRev    uint64

	slugCache map[string]fbzHDHiveSlugMeta
}

var (
	_ plugins.HDHiveClient                   = (*FBZHDHiveAdapter)(nil)
	_ plugins.HDHiveQueryResolver            = (*FBZHDHiveAdapter)(nil)
	_ plugins.HDHiveAccountProvider          = (*FBZHDHiveAdapter)(nil)
	_ plugins.HDHiveAccountRefresher         = (*FBZHDHiveAdapter)(nil)
	_ plugins.HDHiveAuthorizationProvider    = (*FBZHDHiveAdapter)(nil)
	_ plugins.HDHiveFBZFulfiller             = (*FBZHDHiveAdapter)(nil)
	_ plugins.HDHiveFBZSlotManager           = (*FBZHDHiveAdapter)(nil)
	_ plugins.HDHiveFBZStorageRoutingManager = (*FBZHDHiveAdapter)(nil)
	_ plugins.HDHiveFBZFilePreviewer         = (*FBZHDHiveAdapter)(nil)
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
// When accountID is a valid FBZ multi-account slot ID (not empty / "primary"), it forwards slotId.
func (a *FBZHDHiveAdapter) Checkin(ctx context.Context, accountID string, mode string) (*plugins.HDHiveCheckinOutcome, error) {
	if !a.Configured() {
		return nil, emby.ErrNotConfigured
	}
	isGambler := strings.EqualFold(strings.TrimSpace(mode), "gambler")
	slotID := strings.TrimSpace(accountID)
	if slotID == "" || strings.EqualFold(slotID, "primary") || !emby.ValidFBZResourceSlotID(slotID) {
		slotID = ""
	}
	res, err := a.fbz.FBZResourceSourceCheckinForSlot(ctx, a.pluginID, isGambler, slotID)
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
		Success:          true,
		AlreadyCheckedIn: res.AlreadyCheckedIn,
		PointsEarned:     res.PointsEarned,
		Message:          msg,
	}, nil
}

func mapFBZSlotToPlugin(s emby.FBZResourceSourceSlot) plugins.HDHiveFBZSlot {
	var pts *int
	if s.LastPoints != nil {
		v := *s.LastPoints
		pts = &v
	}
	return plugins.HDHiveFBZSlot{
		ID:                 string(s.ID),
		PluginID:           s.PluginID,
		SlotKey:            s.SlotKey,
		Label:              s.Label,
		IsPrimary:          s.IsPrimary,
		Priority:           s.Priority,
		AutoCheckinMode:    s.AutoCheckinMode,
		CheckinHour:        s.CheckinHour,
		CheckinMinute:      s.CheckinMinute,
		NotifyCheckin:      s.NotifyCheckin,
		Bound:              s.Bound,
		LastNickname:       s.LastNickname,
		LastUsername:       s.LastUsername,
		LastPoints:         pts,
		IsVIP:              s.IsVIP,
		CheckedInToday:     s.CheckedInToday,
		LastCheckinDate:    s.LastCheckinDate,
		LastCheckinSummary: s.LastCheckinSummary,
		LastCheckinAt:      s.LastCheckinAt,
	}
}

func mapFBZSlotsToPlugin(items []emby.FBZResourceSourceSlot) []plugins.HDHiveFBZSlot {
	out := make([]plugins.HDHiveFBZSlot, 0, len(items))
	for _, it := range items {
		out = append(out, mapFBZSlotToPlugin(it))
	}
	return out
}

func mapFBZAdapterError(err error) error {
	if err == nil {
		return nil
	}
	switch {
	case errors.Is(err, emby.ErrNotConfigured):
		return fmt.Errorf("%w: %v", plugins.ErrDependencyNotConfigured, err)
	case errors.Is(err, emby.ErrInvalidArgument):
		return fmt.Errorf("%w: %v", plugins.ErrInvalidArgument, err)
	case emby.IsFBZResourceSourceNotFound(err):
		return fmt.Errorf("%w: %v", plugins.ErrNotFound, err)
	default:
		return err
	}
}

// ListFBZSlots lists multi-account HDHive slots from FBZ v0.2.70+.
// When an older FBZ server returns 404/405/501, it returns (empty, false, nil) for smooth degradation.
func (a *FBZHDHiveAdapter) ListFBZSlots(ctx context.Context) ([]plugins.HDHiveFBZSlot, bool, error) {
	if !a.Configured() {
		return nil, false, mapFBZAdapterError(emby.ErrNotConfigured)
	}
	items, err := a.fbz.FBZResourceSourceListSlots(ctx, a.pluginID)
	if err != nil {
		if emby.IsFBZResourceSourceNotFound(err) {
			return []plugins.HDHiveFBZSlot{}, false, nil
		}
		return nil, false, mapFBZAdapterError(err)
	}
	return mapFBZSlotsToPlugin(items), true, nil
}

// CreateFBZSlot creates a new HDHive account slot on FBZ.
func (a *FBZHDHiveAdapter) CreateFBZSlot(ctx context.Context, req plugins.HDHiveFBZCreateSlotRequest) (*plugins.HDHiveFBZSlot, []plugins.HDHiveFBZSlot, error) {
	if !a.Configured() {
		return nil, nil, mapFBZAdapterError(emby.ErrNotConfigured)
	}
	res, err := a.fbz.FBZResourceSourceCreateSlot(ctx, a.pluginID, emby.FBZResourceSourceCreateSlotRequest{
		Label:           req.Label,
		AutoCheckinMode: req.AutoCheckinMode,
		NotifyCheckin:   req.NotifyCheckin,
	})
	a.invalidateSnapshot()
	if err != nil {
		return nil, nil, mapFBZAdapterError(err)
	}
	var item *plugins.HDHiveFBZSlot
	if res.Item != nil {
		mapped := mapFBZSlotToPlugin(*res.Item)
		item = &mapped
	}
	return item, mapFBZSlotsToPlugin(res.Items), nil
}

// UpdateFBZSlot updates an existing HDHive slot on FBZ.
func (a *FBZHDHiveAdapter) UpdateFBZSlot(ctx context.Context, slotID string, req plugins.HDHiveFBZUpdateSlotRequest) ([]plugins.HDHiveFBZSlot, error) {
	if !a.Configured() {
		return nil, mapFBZAdapterError(emby.ErrNotConfigured)
	}
	items, err := a.fbz.FBZResourceSourceUpdateSlot(ctx, a.pluginID, slotID, emby.FBZResourceSourceUpdateSlotRequest{
		Label:           req.Label,
		IsPrimary:       req.IsPrimary,
		Priority:        req.Priority,
		AutoCheckinMode: req.AutoCheckinMode,
		CheckinHour:     req.CheckinHour,
		CheckinMinute:   req.CheckinMinute,
		NotifyCheckin:   req.NotifyCheckin,
	})
	a.invalidateSnapshot()
	if err != nil {
		return nil, mapFBZAdapterError(err)
	}
	return mapFBZSlotsToPlugin(items), nil
}

// DeleteFBZSlot deletes an HDHive slot on FBZ.
func (a *FBZHDHiveAdapter) DeleteFBZSlot(ctx context.Context, slotID string) ([]plugins.HDHiveFBZSlot, error) {
	if !a.Configured() {
		return nil, mapFBZAdapterError(emby.ErrNotConfigured)
	}
	items, err := a.fbz.FBZResourceSourceDeleteSlot(ctx, a.pluginID, slotID)
	a.invalidateSnapshot()
	if err != nil {
		return nil, mapFBZAdapterError(err)
	}
	return mapFBZSlotsToPlugin(items), nil
}

// CheckinAllFBZSlots triggers check-in across all bound FBZ slots.
func (a *FBZHDHiveAdapter) CheckinAllFBZSlots(ctx context.Context) (*plugins.HDHiveFBZCheckinAllOutcome, error) {
	if !a.Configured() {
		return nil, mapFBZAdapterError(emby.ErrNotConfigured)
	}
	res, err := a.fbz.FBZResourceSourceCheckinAllSlots(ctx, a.pluginID)
	a.invalidateSnapshot()
	if err != nil {
		return nil, mapFBZAdapterError(err)
	}
	return &plugins.HDHiveFBZCheckinAllOutcome{
		CheckedCount: res.CheckedCount,
		Summary:      res.Summary,
		Items:        mapFBZSlotsToPlugin(res.Items),
	}, nil
}

// StartFBZSlotAuth starts OAuth binding for a specific FBZ HDHive slot.
func (a *FBZHDHiveAdapter) StartFBZSlotAuth(ctx context.Context, slotID string) (*plugins.HDHiveFBZAuthStartOutcome, error) {
	if !a.Configured() {
		return nil, mapFBZAdapterError(emby.ErrNotConfigured)
	}
	res, err := a.fbz.FBZResourceSourceAuthStart(ctx, a.pluginID, slotID)
	if err != nil {
		return nil, mapFBZAdapterError(err)
	}
	return &plugins.HDHiveFBZAuthStartOutcome{
		SessionID:    res.SessionID,
		AuthorizeURL: res.AuthorizeURL,
		ExpiresAt:    res.ExpiresAt,
		Status:       res.Status,
		Data:         res.Data,
	}, nil
}

// PollFBZSlotAuth polls OAuth completion for a specific FBZ HDHive slot.
func (a *FBZHDHiveAdapter) PollFBZSlotAuth(ctx context.Context, slotID, sessionID string) (*plugins.HDHiveFBZAuthPollOutcome, error) {
	if !a.Configured() {
		return nil, mapFBZAdapterError(emby.ErrNotConfigured)
	}
	res, err := a.fbz.FBZResourceSourceAuthPoll(ctx, a.pluginID, sessionID, slotID)
	if err != nil {
		return nil, mapFBZAdapterError(err)
	}
	if res.Completed || res.Bound || res.Connected {
		a.invalidateSnapshot()
	}
	return &plugins.HDHiveFBZAuthPollOutcome{
		Status:    res.Status,
		Completed: res.Completed,
		Bound:     res.Bound,
		Connected: res.Connected,
		Message:   res.Message,
		Data:      res.Data,
	}, nil
}

// RevokeFBZSlotAuth revokes OAuth authorization for a specific FBZ HDHive slot.
func (a *FBZHDHiveAdapter) RevokeFBZSlotAuth(ctx context.Context, slotID string) error {
	if !a.Configured() {
		return mapFBZAdapterError(emby.ErrNotConfigured)
	}
	err := a.fbz.FBZResourceSourceAuthRevoke(ctx, a.pluginID, slotID)
	a.invalidateSnapshot()
	return mapFBZAdapterError(err)
}

func (a *FBZHDHiveAdapter) invalidateStorageRouting() {
	if a == nil {
		return
	}
	a.mu.Lock()
	a.routingRev++
	a.routing = nil
	a.routingExpiry = time.Time{}
	a.mu.Unlock()
}

func cloneFBZStorageRoutingResponse(src *emby.FBZStorageRoutingResponse) *emby.FBZStorageRoutingResponse {
	if src == nil {
		return nil
	}
	cp := *src
	cp.Config.Channels = maps.Clone(src.Config.Channels)
	if src.MonitorHints != nil {
		cp.MonitorHints = append([]any(nil), src.MonitorHints...)
	}
	return &cp
}

func (a *FBZHDHiveAdapter) getCachedStorageRouting(ctx context.Context) (*emby.FBZStorageRoutingResponse, error) {
	if !a.Configured() {
		return nil, emby.ErrNotConfigured
	}
	now := a.now()
	a.mu.Lock()
	if a.routing != nil && now.Before(a.routingExpiry) {
		cloned := cloneFBZStorageRoutingResponse(a.routing)
		a.mu.Unlock()
		return cloned, nil
	}
	rev := a.routingRev
	a.mu.Unlock()

	res, err := a.fbz.FBZResourceSourceGetStorageRouting(ctx)
	if err != nil {
		return nil, err
	}
	a.mu.Lock()
	if rev == a.routingRev {
		a.routing = cloneFBZStorageRoutingResponse(res)
		a.routingExpiry = a.now().Add(fbzHDHiveRoutingTTL)
	}
	a.mu.Unlock()
	return cloneFBZStorageRoutingResponse(res), nil
}

func mapEmbyStorageRoutingToPlugin(res *emby.FBZStorageRoutingResponse) *plugins.HDHiveFBZStorageRouting {
	if res == nil {
		return &plugins.HDHiveFBZStorageRouting{
			Config: plugins.HDHiveFBZStorageRoutingConfig{
				Channels: map[string]plugins.HDHiveFBZStorageRoutingChannel{},
			},
			MonitorHints: []any{},
		}
	}
	channels := make(map[string]plugins.HDHiveFBZStorageRoutingChannel, len(res.Config.Channels))
	for k, ch := range res.Config.Channels {
		channels[k] = plugins.HDHiveFBZStorageRoutingChannel{
			AccountRefKind:  ch.AccountRefKind,
			AccountID:       string(ch.AccountID),
			AccountProvider: ch.AccountProvider,
			AccountName:     ch.AccountName,
			MovieDirID:      ch.MovieDirID,
			MovieDirName:    ch.MovieDirName,
			TVDirID:         ch.TVDirID,
			TVDirName:       ch.TVDirName,
			CreateSubfolder: ch.CreateSubfolder,
		}
	}
	hints := res.MonitorHints
	if hints == nil {
		hints = []any{}
	}
	return &plugins.HDHiveFBZStorageRouting{
		Config: plugins.HDHiveFBZStorageRoutingConfig{
			DefaultDeliveryAction:     res.Config.DefaultDeliveryAction,
			DefaultMovieLibraryID:     res.Config.DefaultMovieLibraryID,
			DefaultTVLibraryID:        res.Config.DefaultTVLibraryID,
			AutoWakeOrganizer:         res.Config.AutoWakeOrganizer,
			PreferSeriesDirForMissing: res.Config.PreferSeriesDirForMissing,
			Channels:                  channels,
		},
		MonitorHints: hints,
	}
}

// GetFBZStorageRouting reads FBZ v0.2.70+ default storage routing settings.
func (a *FBZHDHiveAdapter) GetFBZStorageRouting(ctx context.Context) (*plugins.HDHiveFBZStorageRouting, error) {
	res, err := a.getCachedStorageRouting(ctx)
	if err != nil {
		return nil, mapFBZAdapterError(err)
	}
	return mapEmbyStorageRoutingToPlugin(res), nil
}

// UpdateFBZStorageRouting updates FBZ storage routing and invalidates the 30s cache.
func (a *FBZHDHiveAdapter) UpdateFBZStorageRouting(ctx context.Context, cfg plugins.HDHiveFBZStorageRoutingConfig) (*plugins.HDHiveFBZStorageRouting, error) {
	if !a.Configured() {
		return nil, mapFBZAdapterError(emby.ErrNotConfigured)
	}
	channels := make(map[string]emby.FBZStorageRoutingChannel, len(cfg.Channels))
	for k, ch := range cfg.Channels {
		channels[k] = emby.FBZStorageRoutingChannel{
			AccountRefKind:  strings.TrimSpace(ch.AccountRefKind),
			AccountID:       emby.FBZID(strings.TrimSpace(ch.AccountID)),
			AccountProvider: strings.TrimSpace(ch.AccountProvider),
			AccountName:     strings.TrimSpace(ch.AccountName),
			MovieDirID:      strings.TrimSpace(ch.MovieDirID),
			MovieDirName:    strings.TrimSpace(ch.MovieDirName),
			TVDirID:         strings.TrimSpace(ch.TVDirID),
			TVDirName:       strings.TrimSpace(ch.TVDirName),
			CreateSubfolder: ch.CreateSubfolder,
		}
	}
	embyCfg := emby.FBZStorageRoutingConfig{
		DefaultDeliveryAction:     strings.TrimSpace(cfg.DefaultDeliveryAction),
		DefaultMovieLibraryID:     strings.TrimSpace(cfg.DefaultMovieLibraryID),
		DefaultTVLibraryID:        strings.TrimSpace(cfg.DefaultTVLibraryID),
		AutoWakeOrganizer:         cfg.AutoWakeOrganizer,
		PreferSeriesDirForMissing: cfg.PreferSeriesDirForMissing,
		Channels:                  channels,
	}
	res, err := a.fbz.FBZResourceSourceUpdateStorageRouting(ctx, embyCfg)
	if err != nil {
		a.invalidateStorageRouting()
		return nil, mapFBZAdapterError(err)
	}
	a.mu.Lock()
	a.routingRev++
	a.routing = cloneFBZStorageRoutingResponse(res)
	a.routingExpiry = a.now().Add(fbzHDHiveRoutingTTL)
	a.mu.Unlock()
	return mapEmbyStorageRoutingToPlugin(res), nil
}

// ListFBZAccounts returns sanitized FBZ storage accounts for routing/UI selection.
func (a *FBZHDHiveAdapter) ListFBZAccounts(ctx context.Context) ([]plugins.HDHiveFBZStorageAccount, error) {
	if !a.Configured() {
		return nil, mapFBZAdapterError(emby.ErrNotConfigured)
	}
	items, err := a.fbz.FBZResourceSourceAccounts(ctx)
	if err != nil {
		return nil, mapFBZAdapterError(err)
	}
	out := make([]plugins.HDHiveFBZStorageAccount, 0, len(items))
	for _, it := range items {
		out = append(out, plugins.HDHiveFBZStorageAccount{
			RefKind:                it.RefKind,
			ID:                     string(it.ID),
			PanType:                it.PanType,
			Provider:               it.Provider,
			Name:                   it.Name,
			Status:                 it.Status,
			Ownership:              it.Ownership,
			SupportsTransfer:       it.SupportsTransfer,
			SupportsUnpackTransfer: it.SupportsUnpackTransfer,
			SupportsDirectShare:    it.SupportsDirectShare,
			SupportsEd2kOffline:    it.SupportsEd2kOffline,
		})
	}
	return out, nil
}

// ListFBZAccountDirs lists subdirectories of a cloud drive account via FBZ.
func (a *FBZHDHiveAdapter) ListFBZAccountDirs(ctx context.Context, refKind, accountID, parentID string) ([]plugins.HDHiveFBZCloudDir, error) {
	if !a.Configured() {
		return nil, mapFBZAdapterError(emby.ErrNotConfigured)
	}
	items, err := a.fbz.FBZResourceSourceListAccountDirs(ctx, refKind, accountID, parentID)
	if err != nil {
		return nil, mapFBZAdapterError(err)
	}
	out := make([]plugins.HDHiveFBZCloudDir, 0, len(items))
	for _, it := range items {
		out = append(out, plugins.HDHiveFBZCloudDir{
			ID:       string(it.ID),
			Name:     it.Name,
			Path:     it.Path,
			ParentID: string(it.ParentID),
			IsDir:    it.IsDir,
		})
	}
	return out, nil
}

// PreviewFiles previews files inside an HDHive resource at 0 points cost via FBZ v0.2.70+.
func (a *FBZHDHiveAdapter) PreviewFiles(ctx context.Context, slug string, refresh bool, missingEpisodes []string) (*plugins.HDHivePreviewFilesOutcome, error) {
	if !a.Configured() {
		return nil, mapFBZAdapterError(emby.ErrNotConfigured)
	}
	res, err := a.fbz.FBZResourceSourcePreviewFiles(ctx, a.pluginID, slug, refresh, missingEpisodes)
	if err != nil {
		return nil, mapFBZAdapterError(err)
	}
	files := make([]plugins.HDHivePreviewFile, 0, len(res.Files))
	for _, f := range res.Files {
		files = append(files, plugins.HDHivePreviewFile{
			FileID:   string(f.FileID),
			Name:     f.Name,
			Path:     f.Path,
			Size:     f.Size,
			SizeText: f.SizeText,
			SHA1:     f.SHA1,
			Episodes: f.Episodes,
		})
	}
	return &plugins.HDHivePreviewFilesOutcome{
		Files:               files,
		MatchedMissingCount: res.MatchedMissingCount,
		TotalFiles:          res.TotalFiles,
		PanType:             res.PanType,
		Message:             res.Message,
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

var fbzEpisodeTagRe = regexp.MustCompile(`(?i)^s(\d+)e(\d+)$`)

func normalizeFBZEpisodeTag(raw string) string {
	s := strings.ToUpper(strings.TrimSpace(raw))
	if s == "" {
		return ""
	}
	if m := fbzEpisodeTagRe.FindStringSubmatch(s); len(m) == 3 {
		season, sErr := strconv.Atoi(m[1])
		ep, eErr := strconv.Atoi(m[2])
		if sErr == nil && eErr == nil && season > 0 && ep > 0 {
			return fmt.Sprintf("S%02dE%02d", season, ep)
		}
	}
	return s
}

func (a *FBZHDHiveAdapter) resolveFBZMissingSelectedFiles(ctx context.Context, slug string, selectedEpisodes []string) (files []emby.FBZResourceSourceSelectedFile, coveredEpisodes []string, unsupportedPreview bool, err error) {
	targetOrder := make([]string, 0, len(selectedEpisodes))
	targetSet := make(map[string]struct{}, len(selectedEpisodes))
	for _, raw := range selectedEpisodes {
		norm := normalizeFBZEpisodeTag(raw)
		if norm == "" {
			continue
		}
		if _, exists := targetSet[norm]; exists {
			continue
		}
		targetSet[norm] = struct{}{}
		targetOrder = append(targetOrder, norm)
	}

	preview, previewErr := a.fbz.FBZResourceSourcePreviewFiles(ctx, a.pluginID, slug, false, selectedEpisodes)
	if previewErr != nil {
		if emby.IsFBZInsufficientPointsError(previewErr) {
			return nil, nil, false, fmt.Errorf("%w: %s", resources.ErrHDHiveInsufficientPoints, previewErr.Error())
		}
		if emby.IsFBZResourceSourceNotFound(previewErr) {
			return nil, nil, true, nil
		}
		return nil, nil, false, fmt.Errorf("%w: FBZ 影巢文件预览失败: %w", resources.ErrTransferNotStarted, previewErr)
	}
	if preview == nil || len(preview.Files) == 0 {
		return nil, nil, false, fmt.Errorf("%w: 影巢资源预览未命中目标缺失集数", resources.ErrTransferNotStarted)
	}

	type previewCandidate struct {
		idx      int
		file     emby.FBZResourceSourcePreviewFile
		episodes []string
		height   int
	}
	var pass1, pass2 []previewCandidate
	for idx, f := range preview.Files {
		if f.IsVideo != nil && !*f.IsVideo {
			continue
		}
		eps := make([]string, 0, len(f.Episodes))
		seenEp := make(map[string]struct{}, len(f.Episodes))
		for _, raw := range f.Episodes {
			norm := normalizeFBZEpisodeTag(raw)
			if norm == "" {
				continue
			}
			if _, dup := seenEp[norm]; dup {
				continue
			}
			seenEp[norm] = struct{}{}
			eps = append(eps, norm)
		}
		height := max(resources.ParseResolutionHeight(f.Name), resources.ParseResolutionHeight(f.Path))
		cand := previewCandidate{idx: idx, file: f, episodes: eps, height: height}

		allInTarget := len(eps) > 0
		anyInTarget := false
		for _, ep := range eps {
			if _, ok := targetSet[ep]; ok {
				anyInTarget = true
			} else {
				allInTarget = false
			}
		}
		if allInTarget && (f.MatchesMissing == nil || *f.MatchesMissing) {
			pass1 = append(pass1, cand)
		}
		if (f.MatchesMissing != nil && *f.MatchesMissing) || anyInTarget {
			pass2 = append(pass2, cand)
		}
	}

	pool := pass1
	if len(pool) == 0 {
		pool = pass2
	}
	if len(pool) == 0 {
		return nil, nil, false, fmt.Errorf("%w: 影巢资源预览未命中目标缺失集数", resources.ErrTransferNotStarted)
	}

	sort.Slice(pool, func(i, j int) bool {
		if pool[i].height != pool[j].height {
			return pool[i].height > pool[j].height
		}
		if pool[i].file.Size != pool[j].file.Size {
			return pool[i].file.Size > pool[j].file.Size
		}
		return pool[i].idx < pool[j].idx
	})

	claimed := make(map[string]struct{})
	seenNoEp := make(map[string]struct{})
	chosen := make([]previewCandidate, 0, len(pool))
	for _, cand := range pool {
		var keyEps []string
		for _, ep := range cand.episodes {
			if _, ok := targetSet[ep]; ok {
				keyEps = append(keyEps, ep)
			}
		}
		if len(keyEps) == 0 {
			keyEps = cand.episodes
		}
		if len(keyEps) > 0 {
			hasNew := false
			for _, ep := range keyEps {
				if _, used := claimed[ep]; !used {
					hasNew = true
					break
				}
			}
			if !hasNew {
				continue
			}
			chosen = append(chosen, cand)
			for _, ep := range keyEps {
				claimed[ep] = struct{}{}
			}
			for _, ep := range cand.episodes {
				claimed[ep] = struct{}{}
			}
		} else {
			key := strings.TrimSpace(string(cand.file.FileID))
			if key == "" {
				key = cand.file.Path + "\x00" + cand.file.Name
			}
			if _, dup := seenNoEp[key]; dup {
				continue
			}
			seenNoEp[key] = struct{}{}
			chosen = append(chosen, cand)
		}
	}

	if len(chosen) == 0 {
		return nil, nil, false, fmt.Errorf("%w: 影巢资源预览未命中目标缺失集数", resources.ErrTransferNotStarted)
	}

	sort.Slice(chosen, func(i, j int) bool {
		return chosen[i].idx < chosen[j].idx
	})

	selectedFiles := make([]emby.FBZResourceSourceSelectedFile, 0, len(chosen))
	unionSet := make(map[string]struct{})
	for _, cand := range chosen {
		eps := make([]string, len(cand.episodes))
		copy(eps, cand.episodes)
		for _, ep := range eps {
			unionSet[ep] = struct{}{}
		}
		selectedFiles = append(selectedFiles, emby.FBZResourceSourceSelectedFile{
			FileID:   strings.TrimSpace(string(cand.file.FileID)),
			Name:     cand.file.Name,
			Path:     cand.file.Path,
			Size:     cand.file.Size,
			SHA1:     strings.TrimSpace(cand.file.SHA1),
			Episodes: eps,
		})
	}

	covered := make([]string, 0, len(unionSet))
	emitted := make(map[string]struct{}, len(unionSet))
	for _, ep := range targetOrder {
		if _, ok := unionSet[ep]; ok {
			covered = append(covered, ep)
			emitted[ep] = struct{}{}
		}
	}
	for _, sf := range selectedFiles {
		for _, ep := range sf.Episodes {
			if _, dup := emitted[ep]; !dup {
				covered = append(covered, ep)
				emitted[ep] = struct{}{}
			}
		}
	}
	return selectedFiles, covered, false, nil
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

	// Best-effort read of FBZ v0.2.70+ storage-routing (30s TTL cache). Older FBZ builds
	// returning 404 or transient errors gracefully fall back to direct_library routing.
	var routing *emby.FBZStorageRoutingResponse
	if r, rErr := a.getCachedStorageRouting(ctx); rErr == nil && r != nil {
		routing = r
	}

	channelKey := fbzStorageRoutingChannelKey(panType)
	if routing != nil && strings.EqualFold(strings.TrimSpace(routing.Config.DefaultDeliveryAction), "save_inbox") && channelKey != "" {
		if ch, ok := lookupFBZRoutingChannel(routing.Config.Channels, channelKey); ok {
			dirID := strings.TrimSpace(ch.MovieDirID)
			dirName := strings.TrimSpace(ch.MovieDirName)
			if mediaType == "tv" {
				dirID = strings.TrimSpace(ch.TVDirID)
				dirName = strings.TrimSpace(ch.TVDirName)
			}
			chAccID := strings.TrimSpace(string(ch.AccountID))
			if chAccID != "" && dirID != "" {
				var account emby.FBZResourceSourceAccount
				inboxAccountOK := false
				if accs, _, aErr := a.getAccountsAndLibraries(ctx); aErr == nil {
					if matched, found := findFBZAccountByID(accs, ch.AccountRefKind, chAccID); found &&
						strings.EqualFold(strings.TrimSpace(matched.Status), "ready") {
						account = matched
						inboxAccountOK = true
					}
				} else if strings.TrimSpace(ch.AccountRefKind) != "" && strings.TrimSpace(ch.AccountProvider) != "" {
					account = emby.FBZResourceSourceAccount{
						RefKind:          strings.TrimSpace(ch.AccountRefKind),
						ID:               emby.FBZID(chAccID),
						Provider:         strings.TrimSpace(ch.AccountProvider),
						Name:             strings.TrimSpace(ch.AccountName),
						PanType:          panType,
						Status:           "ready",
						SupportsTransfer: true,
					}
					inboxAccountOK = true
				}
				if inboxAccountOK {
					deliveryMode := selectFBZDeliveryMode(account, panType, mediaType, selectedEpisodes)
					if deliveryMode == "transfer_full" || deliveryMode == "transfer_missing" || deliveryMode == "offline_ed2k" {
						fulfillReq := emby.FBZResourceSourceFulfillRequest{
							MediaType:       mediaType,
							TMDBID:          tmdbID,
							Title:           title,
							Slug:            slug,
							ResourceTitle:   strings.TrimSpace(req.ResourceTitle),
							PanType:         panType,
							ExpectedPoints:  expectedPoints,
							DeliveryMode:    deliveryMode,
							LandingMode:     "inbox",
							AccountRefKind:  account.RefKind,
							AccountID:       string(account.ID),
							AccountProvider: account.Provider,
							TargetDirID:     dirID,
						}
						if deliveryMode == "transfer_missing" || deliveryMode == "share_missing" {
							selectedFiles, coveredEpisodes, _, selErr := a.resolveFBZMissingSelectedFiles(ctx, slug, selectedEpisodes)
							if selErr != nil {
								return nil, selErr
							}
							if len(selectedFiles) > 0 {
								fulfillReq.SelectedFiles = selectedFiles
							}
							if len(coveredEpisodes) > 0 {
								fulfillReq.SelectedEpisodes = coveredEpisodes
							} else {
								fulfillReq.SelectedEpisodes = selectedEpisodes
							}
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
							targetLabel := dirName
							if targetLabel == "" {
								targetLabel = "收件箱"
							}
							summary = fmt.Sprintf("已通过 FBZ 收件箱模式（%s）提交至「%s」", deliveryMode, targetLabel)
						}
						return &plugins.HDHiveFBZFulfillOutcome{
							Success:      true,
							Summary:      summary,
							JobID:        string(res.JobID),
							DeliveryMode: res.DeliveryMode,
							AccountID:    string(account.ID),
							AccountName:  account.Name,
							LibraryName:  dirName,
							PointsCost:   res.PointsCost,
							AlreadyOwned: res.AlreadyOwned,
						}, nil
					}
				}
			}
		}
	}

	accounts, libraries, err := a.getAccountsAndLibraries(ctx)
	if err != nil {
		return nil, err
	}

	var routingChannels map[string]emby.FBZStorageRoutingChannel
	if routing != nil {
		routingChannels = routing.Config.Channels
	}
	account, ok := selectFBZResourceAccountWithRouting(accounts, panType, routingChannels)
	if !ok {
		return nil, fmt.Errorf("FBZ 未找到可用于 %s 的就绪存储账号，请在 FBZ 存储管理中检查账号状态", panType)
	}
	library, ok := selectFBZResourceLibrary(libraries, mediaType)
	if !ok {
		return nil, fmt.Errorf("FBZ 未找到匹配 %s 的目标媒体库，请先在 FBZ 中配置对应媒体库", mediaType)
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
		selectedFiles, coveredEpisodes, _, selErr := a.resolveFBZMissingSelectedFiles(ctx, slug, selectedEpisodes)
		if selErr != nil {
			return nil, selErr
		}
		if len(selectedFiles) > 0 {
			fulfillReq.SelectedFiles = selectedFiles
		}
		if len(coveredEpisodes) > 0 {
			fulfillReq.SelectedEpisodes = coveredEpisodes
		} else {
			fulfillReq.SelectedEpisodes = selectedEpisodes
		}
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
	if strings.HasPrefix(lower, "ed2k://") || strings.HasPrefix(lower, "ed2k:") {
		return "ed2k"
	}
	if strings.HasPrefix(lower, "magnet:") {
		return "magnet"
	}
	switch lower {
	case "", "115", "cloud115", "115网盘", "115pan":
		return "115"
	case "quark", "夸克", "夸克网盘", "quarkpan":
		return "quark"
	case "ed2k", "电驴", "ed2k离线", "电驴离线":
		return "ed2k"
	case "magnet", "磁力", "磁力链接":
		return "magnet"
	case "123", "123pan", "123云盘":
		return "123"
	case "guangya", "光鸭", "光鸭云盘":
		return "guangya"
	default:
		return lower
	}
}

func fbzStorageRoutingChannelKey(panType string) string {
	switch normalizeFBZPanType(panType) {
	case "115":
		return "115"
	case "guangya":
		return "guangYa"
	case "123":
		return "123"
	case "ed2k", "magnet":
		return "offline"
	default:
		return ""
	}
}

func lookupFBZRoutingChannel(channels map[string]emby.FBZStorageRoutingChannel, key string) (emby.FBZStorageRoutingChannel, bool) {
	if len(channels) == 0 || key == "" {
		return emby.FBZStorageRoutingChannel{}, false
	}
	if ch, ok := channels[key]; ok {
		return ch, true
	}
	for k, ch := range channels {
		if strings.EqualFold(strings.TrimSpace(k), key) {
			return ch, true
		}
	}
	return emby.FBZStorageRoutingChannel{}, false
}

func findFBZAccountByID(accounts []emby.FBZResourceSourceAccount, refKind, accountID string) (emby.FBZResourceSourceAccount, bool) {
	accID := strings.TrimSpace(accountID)
	rk := strings.TrimSpace(refKind)
	if accID == "" {
		return emby.FBZResourceSourceAccount{}, false
	}
	for _, acc := range accounts {
		if strings.TrimSpace(string(acc.ID)) == accID && (rk == "" || strings.EqualFold(strings.TrimSpace(acc.RefKind), rk)) {
			return acc, true
		}
	}
	return emby.FBZResourceSourceAccount{}, false
}

func isFBZAccount115(acc emby.FBZResourceSourceAccount) bool {
	pan := strings.ToLower(strings.TrimSpace(acc.PanType))
	prov := strings.ToLower(strings.TrimSpace(acc.Provider))
	ref := strings.ToLower(strings.TrimSpace(acc.RefKind))
	return pan == "115" || pan == "cloud115" || prov == "cloud115" || prov == "115" || ref == "share_115"
}

func selectFBZResourceAccountWithRouting(accounts []emby.FBZResourceSourceAccount, panType string, channels map[string]emby.FBZStorageRoutingChannel) (emby.FBZResourceSourceAccount, bool) {
	pan := normalizeFBZPanType(panType)
	if (pan == "ed2k" || pan == "magnet") && len(channels) > 0 {
		if ch, ok := lookupFBZRoutingChannel(channels, "offline"); ok {
			if acc, found := findFBZAccountByID(accounts, ch.AccountRefKind, string(ch.AccountID)); found && strings.EqualFold(strings.TrimSpace(acc.Status), "ready") {
				return acc, true
			}
		}
	}
	return selectFBZResourceAccount(accounts, pan)
}

func selectFBZResourceAccount(accounts []emby.FBZResourceSourceAccount, panType string) (emby.FBZResourceSourceAccount, bool) {
	ready := make([]emby.FBZResourceSourceAccount, 0, len(accounts))
	for _, acc := range accounts {
		if strings.EqualFold(strings.TrimSpace(acc.Status), "ready") {
			ready = append(ready, acc)
		}
	}
	pan := normalizeFBZPanType(panType)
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
		// Fallback to any ready 115 transfer account when upstream omits supportsEd2kOffline.
		for _, acc := range ready {
			if isFBZAccount115(acc) && acc.SupportsTransfer {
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
