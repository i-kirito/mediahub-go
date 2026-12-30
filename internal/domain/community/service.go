package community

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"mediahub-go/internal/domain/auth"
	"mediahub-go/internal/domain/resources"
	"mediahub-go/internal/domain/subscription"
	"mediahub-go/internal/gateway/emby"
	"mediahub-go/internal/gateway/telegram"
	"mediahub-go/internal/platform/config"
	"mediahub-go/internal/platform/logx"
)

// Option configures a community domain Service instance.
type Option func(*Service)

// WithDB wires reader and writer handles for mediahub.db persistence.
func WithDB(reader, writer *sql.DB) Option {
	return func(s *Service) {
		s.dbReader = reader
		s.dbWriter = writer
	}
}

// WithPrincipalResolver overrides how authenticated callers are resolved from HTTP requests.
// Defaults to auth.PrincipalFromContext(r.Context()).
func WithPrincipalResolver(fn func(*http.Request) (*auth.Principal, bool)) Option {
	return func(s *Service) {
		s.principalResolver = fn
	}
}

// WithPrivateMode enables or disables private mode (strictly disables points/lottery endpoints with 404).
func WithPrivateMode(enabled bool) Option {
	return func(s *Service) {
		s.privateMode = enabled
	}
}

// WithDryRun forces mutating external actions (e.g. MOMO CD2 push) into non-mutating DryRun mode.
func WithDryRun(dryRun bool) Option {
	return func(s *Service) {
		s.dryRun = dryRun
	}
}

// WithLogger injects a structured logger.
func WithLogger(logger *logx.Logger) Option {
	return func(s *Service) {
		s.logger = logger
	}
}

// WithTMDBSearcher injects a TMDB metadata search provider.
func WithTMDBSearcher(t TMDBSearcher) Option {
	return func(s *Service) {
		s.tmdb = t
	}
}

// WithPortalExploreProvider injects Emby/playback-backed shelves for the portal home page.
func WithPortalExploreProvider(p PortalExploreProvider) Option {
	return func(s *Service) {
		s.portalExplore = p
	}
}

// WithEmbyChecker injects an Emby library existence/link checker.
func WithEmbyChecker(e EmbyLibraryChecker) Option {
	return func(s *Service) {
		s.emby = e
	}
}

// WithEmbyUserLister injects an optional Emby user listing provider for legacy points views.
func WithEmbyUserLister(l EmbyUserLister) Option {
	return func(s *Service) {
		s.embyUsers = l
	}
}

// EmbyUserAdmin is the small media-server user administration surface used by
// the user portal so portal accounts/passwords stay aligned with FBZ (小A猪崽)
// instead of living in a separate local-only credential store.
type EmbyUserAdmin interface {
	Configured() bool
	CreateUserWithPassword(ctx context.Context, name, password string) (*emby.User, error)
	SetUserPasswordWithToken(ctx context.Context, userID, currentPw, newPw, accessToken string) error
	AuthenticateByName(ctx context.Context, username, password string) (*emby.AuthResult, error)
	GetUsers(ctx context.Context) ([]emby.User, error)
	DeleteUser(ctx context.Context, userID string) error
}

// WithEmbyUserAdmin injects the media-server user administration client.
func WithEmbyUserAdmin(c EmbyUserAdmin) Option {
	return func(s *Service) {
		s.embyAdmin = c
	}
}

// WithMomoSearcher injects a MOMO code search provider.
func WithMomoSearcher(m MomoCodeSearcher) Option {
	return func(s *Service) {
		s.momo = m
	}
}

// WithCD2Pusher injects a CloudDrive2 magnet push provider.
func WithCD2Pusher(p CD2Pusher) Option {
	return func(s *Service) {
		s.cd2 = p
	}
}

// WithAutoStatusProvider injects MoviePilot/HDHive availability state for the
// admin request "自动接单状态" card (POST /api/manage/requests/auto-status).
func WithAutoStatusProvider(p AutoStatusProvider) Option {
	return func(s *Service) {
		s.autoStatus = p
	}
}

// SetAutoStatusProvider wires the auto-status provider after construction. It
// exists because the plugins service (HDHive) is built after community in main,
// and the provider is only needed when the admin auto-status endpoint is hit.
func (s *Service) SetAutoStatusProvider(p AutoStatusProvider) {
	if s == nil {
		return
	}
	s.autoStatus = p
}

// WithQuickImportDrive wires the 115 drive used by the quick-import worker
// (manual approval queue + user_quick_import auto jobs).
func WithQuickImportDrive(d QuickImportDrive) Option {
	return func(s *Service) {
		s.quickDrive = d
	}
}

// WithTMDBSeasonCounter wires per-season episode counts used by the automatic
// quick-import path to confirm whole-season completeness.
func WithTMDBSeasonCounter(c TMDBSeasonCounter) Option {
	return func(s *Service) {
		s.tmdbSeasons = c
	}
}

// WithQuickImportWorkerInterval overrides the background executor period
// (default QuickImportWorkerInterval). Values <= 0 keep the default.
func WithQuickImportWorkerInterval(d time.Duration) Option {
	return func(s *Service) {
		if d > 0 {
			s.quickWorkerInterval = d
		}
	}
}

// WithQuickImportTiming overrides the share-snapshot retry backoff and the
// transfer-visibility poll delay (both default to the legacy values). Used by
// tests to keep worker runs fast; nil/<=0 keep the defaults.
func WithQuickImportTiming(retryDelays []time.Duration, verifyDelay time.Duration) Option {
	return func(s *Service) {
		if len(retryDelays) > 0 {
			s.quickShareRetryDelays = retryDelays
		}
		if verifyDelay >= 0 {
			s.quickVerifyDelay = verifyDelay
		}
	}
}

// SetQuickImportDrive wires the 115 drive after construction.
func (s *Service) SetQuickImportDrive(d QuickImportDrive) {
	if s == nil {
		return
	}
	s.quickDrive = d
}

// SetTMDBSeasonCounter wires the season-count provider after construction.
func (s *Service) SetTMDBSeasonCounter(c TMDBSeasonCounter) {
	if s == nil {
		return
	}
	s.tmdbSeasons = c
}

// WithClock overrides the clock for deterministic testing.
func WithClock(now func() time.Time) Option {
	return func(s *Service) {
		if now != nil {
			s.nowFn = now
		}
	}
}

// WithMomoUnlockCost configures the default points required to unlock a MOMO code.
func WithMomoUnlockCost(cost int) Option {
	return func(s *Service) {
		if cost >= 0 {
			s.momoUnlockCost = cost
		}
	}
}

// WithCheckinReward configures the points awarded per daily check-in.
func WithCheckinReward(reward int) Option {
	return func(s *Service) {
		if reward > 0 {
			s.checkinReward = reward
		}
	}
}

// WithConfigFile sets the legacy config.json path used to hydrate default bot settings
// and library notification filters before UI overrides are saved to KV state.
func WithConfigFile(path string) Option {
	return func(s *Service) {
		s.configFile = strings.TrimSpace(path)
	}
}

// WithWeComDefaults supplies startup app and callback configuration for bot settings.
func WithWeComDefaults(cfg *config.Config) Option {
	return func(s *Service) { s.wecomDefaults = cfg }
}

// WithEmbyLibraries injects a provider returning live Emby libraries for the bot library filter pickers.
func WithEmbyLibraries(fn func(ctx context.Context) ([]map[string]any, error)) Option {
	return func(s *Service) {
		s.embyLibraries = fn
	}
}

// WithTelegramSender injects a real Telegram Bot message sender used by /api/bot/test and /api/bot/test_channel.
func WithTelegramSender(fn func(ctx context.Context, botToken, chatID, text string) error) Option {
	return func(s *Service) {
		s.tgSender = fn
	}
}

// WithNotifyReloader registers a callback invoked whenever bot settings or library filters are saved,
// allowing the live notify.Service to hot-reload without restarting.
func WithNotifyReloader(fn func(ctx context.Context, settings map[string]any, blockedIDs, mosaicIDs, playbackExcludedIDs []string)) Option {
	return func(s *Service) {
		s.notifyReloader = fn
	}
}

// Service implements the MediaHub community portal, requests, announcements,
// user inbox/feedback, MOMO code search/unlock/push, and points/checkin domain.
type Service struct {
	subscriptionRequests *subscription.Service

	fbzSync           fbzSyncWorker
	transferPatrol    transferMismatchPatrol
	ongoingFollow     ongoingFollowRuntime
	autoStatusCache   autoStatusCacheRuntime
	fbzOrganizer      *fbzOrganizerTrigger
	autoDisp          autoDispatcherRuntime
	resourceRouter    *resources.MultiSourceRouter
	transferAiying    func(context.Context, string, bool) (map[string]any, error)
	dbReader          *sql.DB
	dbWriter          *sql.DB
	store             *Store
	compat            *compatState
	principalResolver func(*http.Request) (*auth.Principal, bool)
	privateMode       bool
	dryRun            bool
	logger            *logx.Logger
	nowFn             func() time.Time

	tmdb          TMDBSearcher
	tmdbSeasons   TMDBSeasonCounter
	portalExplore PortalExploreProvider
	emby          EmbyLibraryChecker
	embyUsers     EmbyUserLister
	embyAdmin     EmbyUserAdmin
	momo          MomoCodeSearcher
	cd2           CD2Pusher
	autoStatus    AutoStatusProvider
	quickDrive    QuickImportDrive

	quickWorker           *QuickImportWorker
	workerMu              sync.Mutex
	quickWorkerInterval   time.Duration
	quickShareRetryDelays []time.Duration
	quickVerifyDelay      time.Duration

	configFile     string
	wecomDefaults  *config.Config
	botSettingsMu  sync.Mutex
	embyLibraries  func(ctx context.Context) ([]map[string]any, error)
	tgSender       func(ctx context.Context, botToken, chatID, text string) error
	notifyReloader func(ctx context.Context, settings map[string]any, blockedIDs, mosaicIDs, playbackExcludedIDs []string)

	momoUnlockCost int
	checkinReward  int

	// Interactive Telegram bot runtime (unified single bot token).
	botEmby          BotMediaServer
	botMediaBaseURL  string
	botMediaStyle    string
	watchCancel      context.CancelFunc
	botUserLocksMu   sync.Mutex
	botUserLocks     map[string]*botUserLockEntry
	botAnalytics     BotAnalyticsProvider
	botCalendar      BotCalendarProvider
	botProxyURL      string
	botTGNew         func(token string) (BotTelegramAPI, error)
	botWeComTest     func(ctx context.Context, cfg map[string]any) error
	botUpdateSink    func(ctx context.Context, upd telegram.Update)
	botMu            sync.Mutex
	botCancel        context.CancelFunc
	botWG            sync.WaitGroup
	botReloadCh      chan struct{}
	botStateMu       sync.Mutex
	botStates        map[string]botStateEntry
	botRestrictMu    sync.Mutex
	botRestrictCache map[string]time.Time
}

// NewService constructs a community domain Service.
// Calling NewService() with zero arguments remains valid for lightweight/skeleton initialization.
func NewService(opts ...Option) *Service {
	s := &Service{
		nowFn:            func() time.Time { return time.Now().UTC() },
		momoUnlockCost:   defaultMomoUnlockCost,
		checkinReward:    defaultCheckinReward,
		quickVerifyDelay: 2 * time.Second,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(s)
		}
	}
	s.store = NewStore(s.dbReader, s.dbWriter, s.nowFn)
	s.compat = newCompatState()
	return s
}

// EnsureSchema idempotently initializes all community SQLite tables and indexes.
func (s *Service) EnsureSchema(ctx context.Context) error {
	if err := s.store.EnsureSchema(ctx); err != nil {
		return err
	}
	return s.ensureCompatSchema(ctx)
}

// PrivateMode reports whether private mode is active (points/lottery routes return 404).
func (s *Service) PrivateMode() bool {
	return s != nil && s.privateMode
}

// DryRun reports whether service-wide forced DryRun mode is enabled.
func (s *Service) DryRun() bool {
	return s != nil && s.dryRun
}

// CountPendingRequests counts media_requests in pending or manual-intervention states (status IN (0, 4))
// for the sidebar/mobile badge endpoint GET /api/manage/requests/badge.
func (s *Service) CountPendingRequests(ctx context.Context) (int, error) {
	if s == nil || s.dbReader == nil {
		return 0, nil
	}
	var count int
	if err := s.dbReader.QueryRowContext(ctx, `SELECT COUNT(*) FROM media_requests WHERE status IN (0, 4)`).Scan(&count); err != nil {
		return 0, err
	}
	return count, nil
}

// GrantPoints adjusts a user's points balance (useful for admin rewards or test setup).
func (s *Service) GrantPoints(ctx context.Context, userID, username string, delta int, action, note string) (*PointsBalance, error) {
	if strings.TrimSpace(userID) == "" {
		return nil, fmt.Errorf("%w: user_id is required", ErrInvalidArgument)
	}
	if s.legacyPointsMode(ctx) {
		resolved := s.resolveLegacyPointsUserID(ctx, userID, username)
		reason := firstNonEmptyStr(note, action, "管理员操作")
		if _, err := s.legacyBatchUpdatePoints(ctx, resolved, delta, reason); err != nil {
			return nil, err
		}
		return s.legacyGetPointsBalance(ctx, userID, username)
	}
	return s.store.GrantPoints(ctx, strings.TrimSpace(userID), strings.TrimSpace(username), delta, action, note)
}

// SendUserMessage inserts a system or admin notification into a user's inbox.
func (s *Service) SendUserMessage(ctx context.Context, msg UserMessage) (*UserMessage, error) {
	if strings.TrimSpace(msg.UserID) == "" || strings.TrimSpace(msg.Content) == "" {
		return nil, fmt.Errorf("%w: user_id and content are required", ErrInvalidArgument)
	}
	return s.store.CreateMessage(ctx, msg)
}

// ---------------- Announcements ----------------

func (s *Service) ListAnnouncements(ctx context.Context, activeOnly bool, limit, offset int) ([]Announcement, int, error) {
	return s.store.ListAnnouncements(ctx, activeOnly, limit, offset)
}

func (s *Service) SaveAnnouncement(ctx context.Context, input SaveAnnouncementInput, actorID, actorName string) (*Announcement, error) {
	input.Title = strings.TrimSpace(input.Title)
	input.Content = strings.TrimSpace(input.Content)
	if input.Title == "" || input.Content == "" {
		return nil, fmt.Errorf("%w: title and content are required", ErrInvalidArgument)
	}
	return s.store.SaveAnnouncement(ctx, input, strings.TrimSpace(actorID), strings.TrimSpace(actorName))
}

func (s *Service) DeleteAnnouncement(ctx context.Context, id int64) error {
	if id <= 0 {
		return fmt.Errorf("%w: invalid announcement id", ErrInvalidArgument)
	}
	return s.store.DeleteAnnouncement(ctx, id)
}

// ---------------- Media Requests & Search ----------------

func (s *Service) ListRequests(ctx context.Context, f RequestFilter) ([]MediaRequest, int, error) {
	return s.store.ListRequests(ctx, f)
}

func (s *Service) SearchMedia(ctx context.Context, query, mediaType string, page int) ([]TMDBSearchItem, int, error) {
	q := strings.TrimSpace(query)
	if q == "" {
		return nil, 0, fmt.Errorf("%w: query is required", ErrInvalidArgument)
	}
	if page <= 0 {
		page = 1
	}
	if s.tmdb == nil {
		return nil, 0, fmt.Errorf("%w: tmdb search provider not configured", ErrServiceUnavailable)
	}

	items, total, err := s.tmdb.SearchMulti(ctx, q, page)
	if err != nil {
		return nil, 0, err
	}

	mtFilter := strings.ToLower(strings.TrimSpace(mediaType))
	filtered := make([]TMDBSearchItem, 0, len(items))
	tmdbIDs := make([]int64, 0, len(items))
	for _, it := range items {
		if mtFilter != "" && mtFilter != "all" && !strings.EqualFold(it.MediaType, mtFilter) {
			continue
		}
		filtered = append(filtered, it)
		if it.TMDBID > 0 {
			tmdbIDs = append(tmdbIDs, it.TMDBID)
		}
	}

	if len(tmdbIDs) > 0 {
		if reqMap, err := s.store.LookupRequestStatusesByTMDB(ctx, tmdbIDs); err == nil {
			for i := range filtered {
				if r, ok := reqMap[filtered[i].TMDBID]; ok {
					filtered[i].Requested = true
					st := r.Status
					filtered[i].RequestStatus = &st
				}
			}
		}
		if s.emby != nil {
			if links, err := s.emby.ListLibraryLinks(ctx, tmdbIDs); err == nil {
				inLibTyped := make(map[string]bool, len(links))
				inLibUntyped := make(map[int64]bool, len(links))
				for _, l := range links {
					if !l.Exists {
						continue
					}
					if mt := normalizeSearchMediaType(l.MediaType); mt != "" {
						inLibTyped[fmt.Sprintf("%s:%d", mt, l.TMDBID)] = true
					} else {
						inLibUntyped[l.TMDBID] = true
					}
				}
				for i := range filtered {
					mt := normalizeSearchMediaType(filtered[i].MediaType)
					if (mt != "" && inLibTyped[fmt.Sprintf("%s:%d", mt, filtered[i].TMDBID)]) || inLibUntyped[filtered[i].TMDBID] {
						filtered[i].InLibrary = true
						filtered[i].LocalStatus = 1
					}
				}
			}
		}
	}

	now := s.nowFn()
	for i := range filtered {
		filtered[i].IsUnreleased = IsReleaseDateUnreleased(filtered[i].ReleaseDate, now)
		switch {
		case filtered[i].InLibrary:
			filtered[i].AvailabilityStatus = "in_library"
		case filtered[i].IsUnreleased:
			filtered[i].AvailabilityStatus = "unreleased"
		default:
			filtered[i].AvailabilityStatus = "not_in_library"
		}
	}

	return filtered, total, nil
}

func normalizeSearchMediaType(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "movie", "film":
		return "movie"
	case "tv", "series", "show":
		return "tv"
	default:
		return ""
	}
}

// IsReleaseDateUnreleased reports whether a TMDB release_date / first_air_date
// represents an unreleased title (empty/missing date, or strictly later than today).
func IsReleaseDateUnreleased(releaseDate string, now time.Time) bool {
	trimmed := strings.TrimSpace(releaseDate)
	if trimmed == "" {
		return true
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if len(trimmed) >= 10 {
		datePart := trimmed[:10]
		if parsed, err := time.Parse("2006-01-02", datePart); err == nil {
			todayStr := now.Format("2006-01-02")
			if today, tErr := time.Parse("2006-01-02", todayStr); tErr == nil {
				return parsed.After(today)
			}
		}
	}
	if len(trimmed) == 4 {
		var yr int
		if _, err := fmt.Sscanf(trimmed, "%4d", &yr); err == nil && yr > 0 {
			return yr > now.Year()
		}
	}
	return false
}

func (s *Service) SubmitRequest(ctx context.Context, input SubmitRequestInput, userID, username string) (*MediaRequest, bool, error) {
	if strings.TrimSpace(userID) == "" {
		return nil, false, ErrUnauthorized
	}
	if input.TMDBID <= 0 {
		return nil, false, fmt.Errorf("%w: valid tmdb_id is required", ErrInvalidArgument)
	}
	mt := strings.ToLower(strings.TrimSpace(input.MediaType))
	if mt == "" {
		mt = "movie"
	}
	if mt != "movie" && mt != "tv" {
		return nil, false, fmt.Errorf("%w: media_type must be movie or tv", ErrInvalidArgument)
	}
	input.MediaType = mt
	input.Title = strings.TrimSpace(input.Title)
	if input.Title == "" && s.tmdb != nil {
		if detail, err := s.tmdb.GetDetail(ctx, mt, input.TMDBID); err == nil && detail != nil {
			input.Title = strings.TrimSpace(detail.Title)
			if input.Year == "" {
				input.Year = detail.Year
			}
			if input.PosterPath == "" {
				input.PosterPath = detail.PosterPath
			}
			if input.Overview == "" {
				input.Overview = detail.Overview
			}
		}
	}
	if input.Title == "" {
		return nil, false, fmt.Errorf("%w: title is required", ErrInvalidArgument)
	}
	if input.Season < 0 {
		return nil, false, fmt.Errorf("%w: season cannot be negative", ErrInvalidArgument)
	}
	rec, created, err := s.store.SubmitRequest(ctx, input, strings.TrimSpace(userID), strings.TrimSpace(username))
	if err == nil && created && rec != nil {
		s.maybeAutoApproveNewRequest(ctx, rec)
	}
	return rec, created, err
}

func (s *Service) VoteRequest(ctx context.Context, rawID, userID, username string) (*VoteResult, error) {
	if strings.TrimSpace(userID) == "" {
		return nil, ErrUnauthorized
	}
	if strings.TrimSpace(rawID) == "" {
		return nil, fmt.Errorf("%w: request id is required", ErrInvalidArgument)
	}
	return s.store.VoteRequest(ctx, rawID, strings.TrimSpace(userID), strings.TrimSpace(username))
}

// AIAssist produces a strictly read-only frozen snapshot recommendation without writing to the database or triggering downloads.
func (s *Service) AIAssist(ctx context.Context, req AIAssistRequest) (*AIAssistResponse, error) {
	q := strings.TrimSpace(req.Query)
	if q == "" {
		q = strings.TrimSpace(req.Prompt)
	}
	if q == "" {
		return nil, fmt.Errorf("%w: query or prompt is required", ErrInvalidArgument)
	}
	limit := clampInt(req.Limit, 5, 1, 20)

	existingReqs, _, err := s.store.ListRequests(ctx, RequestFilter{Limit: 100})
	if err != nil {
		return nil, err
	}
	reqByTMDB := make(map[int64]MediaRequest, len(existingReqs))
	for _, r := range existingReqs {
		if _, exists := reqByTMDB[r.TMDBID]; !exists {
			reqByTMDB[r.TMDBID] = r
		}
	}

	recs := make([]AIAssistRecommendation, 0, limit)
	seen := make(map[int64]struct{})

	if s.tmdb != nil {
		tmdbItems, _, tErr := s.tmdb.SearchMulti(ctx, q, 1)
		if tErr == nil {
			ids := make([]int64, 0, len(tmdbItems))
			for _, it := range tmdbItems {
				if req.MediaType != "" && req.MediaType != "all" && !strings.EqualFold(it.MediaType, req.MediaType) {
					continue
				}
				ids = append(ids, it.TMDBID)
			}
			inLib := make(map[int64]bool)
			if s.emby != nil && len(ids) > 0 {
				if links, lErr := s.emby.ListLibraryLinks(ctx, ids); lErr == nil {
					for _, l := range links {
						if l.Exists {
							inLib[l.TMDBID] = true
						}
					}
				}
			}
			for _, it := range tmdbItems {
				if len(recs) >= limit {
					break
				}
				if req.MediaType != "" && req.MediaType != "all" && !strings.EqualFold(it.MediaType, req.MediaType) {
					continue
				}
				if _, dup := seen[it.TMDBID]; dup {
					continue
				}
				seen[it.TMDBID] = struct{}{}
				rInfo, alreadyReq := reqByTMDB[it.TMDBID]
				isInLib := it.InLibrary || inLib[it.TMDBID]
				reason := "TMDB 匹配结果（只读快照推荐，未自动入库或下片）"
				if isInLib {
					reason = "媒体库已收录（只读快照核验）"
				} else if alreadyReq {
					reason = fmt.Sprintf("已有 %d 人求片（状态: %s），可直接投票支持", rInfo.VoteCount, rInfo.StatusLabel)
				}
				recs = append(recs, AIAssistRecommendation{
					TMDBID:       it.TMDBID,
					MediaType:    it.MediaType,
					Title:        it.Title,
					Year:         it.Year,
					PosterPath:   it.PosterPath,
					VoteAverage:  it.VoteAverage,
					InLibrary:    isInLib,
					AlreadyReq:   alreadyReq,
					RequestVotes: rInfo.VoteCount,
					Reason:       reason,
					SnapshotOnly: true,
				})
			}
		}
	}

	// Fallback/supplement from existing read-only requests snapshot matching query.
	if len(recs) < limit {
		qLower := strings.ToLower(q)
		for _, r := range existingReqs {
			if len(recs) >= limit {
				break
			}
			if _, dup := seen[r.TMDBID]; dup {
				continue
			}
			if !strings.Contains(strings.ToLower(r.Title), qLower) {
				continue
			}
			seen[r.TMDBID] = struct{}{}
			recs = append(recs, AIAssistRecommendation{
				TMDBID:       r.TMDBID,
				MediaType:    r.MediaType,
				Title:        r.Title,
				Year:         r.Year,
				PosterPath:   r.PosterPath,
				AlreadyReq:   true,
				RequestVotes: r.VoteCount,
				Reason:       fmt.Sprintf("社区已有求片（%d 票，%s），只读快照参考", r.VoteCount, r.StatusLabel),
				SnapshotOnly: true,
			})
		}
	}

	return &AIAssistResponse{
		Status:          "success",
		ReadOnly:        true,
		AutoSubmitted:   false,
		AutoDownloaded:  false,
		SnapshotAt:      formatSQLiteTime(s.nowFn()),
		Query:           q,
		Summary:         fmt.Sprintf("基于当前只读快照为 %q 生成 %d 条推荐（零自动写库、零自动下片）", q, len(recs)),
		Recommendations: recs,
	}, nil
}

func (s *Service) UpdateRequestStatus(ctx context.Context, rawID string, input UpdateRequestStatusInput) (*MediaRequest, error) {
	return s.updateRequestStatus(ctx, rawID, input, true)
}

func (s *Service) updateRequestStatus(ctx context.Context, rawID string, input UpdateRequestStatusInput, syncSubscription bool) (*MediaRequest, error) {
	status, ok := parseRequestStatus(input.Status)
	if !ok {
		return nil, fmt.Errorf("%w: invalid request status", ErrInvalidArgument)
	}
	updated, err := s.store.UpdateRequestStatus(ctx, rawID, status, strings.TrimSpace(input.RejectReason), strings.TrimSpace(input.AssigneeID), strings.TrimSpace(input.AssigneeName))
	if err != nil {
		return nil, err
	}
	if syncSubscription && (status == RequestStatusPending || status == RequestStatusApproved || status == RequestStatusCompleted || status == RequestStatusRejected || status == 4) {
		if err := s.bridgePortalApproval(ctx, *updated); err != nil {
			return updated, err
		}
	}
	if updated.RequestedBy != "" {
		title := fmt.Sprintf("求片状态更新：%s", updated.Title)
		content := fmt.Sprintf("您提交的求片《%s》当前状态已更新为 %s。", updated.Title, updated.StatusLabel)
		if updated.Status == RequestStatusRejected && updated.RejectReason != "" {
			content += " 原因：" + updated.RejectReason
		}
		_, _ = s.store.CreateMessage(ctx, UserMessage{
			UserID:   updated.RequestedBy,
			Username: updated.RequestedByName,
			Category: "request",
			Title:    title,
			Content:  content,
			RefType:  "media_request",
			RefID:    fmt.Sprintf("%d:%d", updated.TMDBID, updated.Season),
		})
	}
	return updated, nil
}

func (s *Service) ListHDHiveLinks(ctx context.Context, tmdbID int64, season *int) ([]HDHiveRequestLink, error) {
	return s.store.ListHDHiveLinks(ctx, tmdbID, season)
}

func (s *Service) SaveHDHiveLink(ctx context.Context, link HDHiveRequestLink) (*HDHiveRequestLink, error) {
	if link.TMDBID <= 0 {
		return nil, fmt.Errorf("%w: tmdb_id is required", ErrInvalidArgument)
	}
	if link.Season < 0 {
		return nil, fmt.Errorf("%w: season cannot be negative", ErrInvalidArgument)
	}
	mt := strings.ToLower(strings.TrimSpace(link.MediaType))
	if mt == "" {
		if link.Season > 0 {
			mt = "tv"
		} else {
			mt = "movie"
		}
	}
	if mt != "movie" && mt != "tv" {
		return nil, fmt.Errorf("%w: media_type must be movie or tv", ErrInvalidArgument)
	}
	link.MediaType = mt
	link.MediaURL = strings.TrimSpace(link.MediaURL)
	link.MediaSlug = strings.TrimSpace(link.MediaSlug)
	if link.MediaURL == "" && link.MediaSlug == "" {
		return nil, fmt.Errorf("%w: media_url or media_slug is required", ErrInvalidArgument)
	}
	return s.store.SaveHDHiveLink(ctx, link)
}

func (s *Service) ListLibraryLinks(ctx context.Context, tmdbIDs []int64) ([]LibraryLink, error) {
	if len(tmdbIDs) == 0 {
		reqs, _, err := s.store.ListRequests(ctx, RequestFilter{Limit: 100})
		if err != nil {
			return nil, err
		}
		seen := make(map[int64]struct{}, len(reqs))
		for _, r := range reqs {
			if _, ok := seen[r.TMDBID]; !ok {
				seen[r.TMDBID] = struct{}{}
				tmdbIDs = append(tmdbIDs, r.TMDBID)
			}
		}
	}
	if s.emby == nil || len(tmdbIDs) == 0 {
		return []LibraryLink{}, nil
	}
	return s.emby.ListLibraryLinks(ctx, tmdbIDs)
}

// ---------------- Messages & Feedback ----------------

func (s *Service) ListInboxMessages(ctx context.Context, userID string, unreadOnly bool, limit, offset int) ([]UserMessage, int, int, error) {
	if strings.TrimSpace(userID) == "" {
		return nil, 0, 0, ErrUnauthorized
	}
	return s.store.ListUserMessages(ctx, strings.TrimSpace(userID), unreadOnly, limit, offset)
}

func (s *Service) MarkMessageRead(ctx context.Context, msgID int64, userID string) (*UserMessage, error) {
	if strings.TrimSpace(userID) == "" {
		return nil, ErrUnauthorized
	}
	if msgID <= 0 {
		return nil, fmt.Errorf("%w: invalid message id", ErrInvalidArgument)
	}
	return s.store.MarkMessageRead(ctx, msgID, strings.TrimSpace(userID))
}

func (s *Service) SubmitFeedback(ctx context.Context, input SubmitFeedbackInput, userID, username string) (*UserFeedback, error) {
	if strings.TrimSpace(userID) == "" {
		return nil, ErrUnauthorized
	}
	if strings.TrimSpace(input.ItemName) == "" || strings.TrimSpace(input.Description) == "" {
		return nil, fmt.Errorf("%w: item_name and description are required", ErrInvalidArgument)
	}
	return s.store.SubmitFeedback(ctx, input, strings.TrimSpace(userID), strings.TrimSpace(username))
}

func (s *Service) ListFeedback(ctx context.Context, statusFilter, q string, limit, offset int) ([]UserFeedback, int, error) {
	return s.store.ListFeedback(ctx, statusFilter, q, limit, offset)
}

func (s *Service) ReplyFeedback(ctx context.Context, id int64, input ReplyFeedbackInput, adminID, adminName string) (*UserFeedback, error) {
	if id <= 0 {
		return nil, fmt.Errorf("%w: invalid feedback id", ErrInvalidArgument)
	}
	reply := strings.TrimSpace(input.Reply)
	if reply == "" {
		reply = strings.TrimSpace(input.AdminReply)
	}
	if reply == "" {
		return nil, fmt.Errorf("%w: reply is required", ErrInvalidArgument)
	}
	fb, err := s.store.ReplyFeedback(ctx, id, reply, strings.TrimSpace(input.Status), strings.TrimSpace(adminID), strings.TrimSpace(adminName))
	if err != nil {
		return nil, err
	}
	if fb.UserID != "" {
		_, _ = s.store.CreateMessage(ctx, UserMessage{
			UserID:     fb.UserID,
			Username:   fb.Username,
			SenderID:   adminID,
			SenderName: firstNonEmptyStr(adminName, "管理员"),
			Category:   "feedback_reply",
			Title:      fmt.Sprintf("反馈回复：%s", fb.ItemName),
			Content:    reply,
			RefType:    "user_feedback",
			RefID:      fmt.Sprintf("%d", fb.ID),
		})
	}
	return fb, nil
}

// ---------------- Points & Check-in ----------------

func (s *Service) GetPointsBalance(ctx context.Context, userID, username string) (*PointsBalance, error) {
	if s.privateMode {
		return nil, ErrPrivateModeDisabled
	}
	if strings.TrimSpace(userID) == "" {
		return nil, ErrUnauthorized
	}
	if s.legacyPointsMode(ctx) {
		return s.legacyGetPointsBalance(ctx, strings.TrimSpace(userID), strings.TrimSpace(username))
	}
	return s.store.GetPointsBalance(ctx, strings.TrimSpace(userID), strings.TrimSpace(username))
}

func (s *Service) CheckinPoints(ctx context.Context, userID, username string) (*CheckinResult, error) {
	if s.privateMode {
		return nil, ErrPrivateModeDisabled
	}
	if strings.TrimSpace(userID) == "" {
		return nil, ErrUnauthorized
	}
	if s.legacyPointsMode(ctx) {
		return s.legacyCheckinPoints(ctx, strings.TrimSpace(userID), strings.TrimSpace(username))
	}
	return s.store.CheckinPoints(ctx, strings.TrimSpace(userID), strings.TrimSpace(username), s.checkinReward)
}

// ---------------- MOMO Code Search, Unlock & Push ----------------

func normalizeMomoCode(raw string) string {
	return strings.ToUpper(strings.TrimSpace(raw))
}

func (s *Service) SearchMomoCode(ctx context.Context, rawCode, viewerUserID string) (*MomoCodeSearchResponse, error) {
	code := normalizeMomoCode(rawCode)
	if code == "" {
		return nil, fmt.Errorf("%w: code is required", ErrInvalidArgument)
	}
	if s.momo == nil {
		return nil, fmt.Errorf("%w: momo search provider not configured", ErrServiceUnavailable)
	}

	res, err := s.momo.SearchCode(ctx, code)
	if err != nil {
		return nil, err
	}
	if res == nil {
		return nil, ErrNotFound
	}

	unlocked := false
	if strings.TrimSpace(viewerUserID) != "" {
		u, _, uErr := s.store.IsMomoCodeUnlocked(ctx, strings.TrimSpace(viewerUserID), code)
		if uErr == nil {
			unlocked = u
		}
	}

	cost := res.UnlockCost
	if cost <= 0 {
		cost = s.momoUnlockCost
	}
	magnetCount := res.MagnetCount
	if magnetCount == 0 && len(res.Magnets) > 0 {
		magnetCount = len(res.Magnets)
	}

	out := &MomoCodeSearchResponse{
		Status:      "success",
		Code:        firstNonEmptyStr(normalizeMomoCode(res.Code), code),
		MovieID:     res.MovieID,
		Title:       res.Title,
		Actresses:   res.Actresses,
		ReleaseDate: res.ReleaseDate,
		DurationMin: res.DurationMin,
		CoverURL:    res.CoverURL,
		Studio:      res.Studio,
		Tags:        res.Tags,
		MagnetCount: magnetCount,
		UnlockCost:  cost,
		Unlocked:    unlocked,
	}

	if unlocked {
		out.Magnets = append([]MomoMagnet(nil), res.Magnets...)
	} else if len(res.Magnets) > 0 {
		masked := make([]MomoMaskedMagnet, 0, len(res.Magnets))
		for _, m := range res.Magnets {
			masked = append(masked, MomoMaskedMagnet{
				Name:      m.Name,
				Size:      m.Size,
				SizeBytes: m.SizeBytes,
				Date:      m.Date,
				HasSub:    m.HasSub,
				HD:        m.HD,
				Masked:    true,
			})
		}
		out.MaskedMagnets = masked
	}
	return out, nil
}

func (s *Service) GetMomoUnlockState(ctx context.Context, rawCode, userID, username string) (*MomoUnlockState, error) {
	if strings.TrimSpace(userID) == "" {
		return nil, ErrUnauthorized
	}
	code := normalizeMomoCode(rawCode)
	if code == "" {
		return nil, fmt.Errorf("%w: code is required", ErrInvalidArgument)
	}
	unlocked, unlockedAt, err := s.store.IsMomoCodeUnlocked(ctx, strings.TrimSpace(userID), code)
	if err != nil {
		return nil, err
	}
	pb, err := s.GetPointsBalance(ctx, strings.TrimSpace(userID), strings.TrimSpace(username))
	if err != nil {
		return nil, err
	}

	cost := s.momoUnlockCost
	var magnets []MomoMagnet
	if s.momo != nil {
		if res, mErr := s.momo.SearchCode(ctx, code); mErr == nil && res != nil {
			if res.UnlockCost > 0 {
				cost = res.UnlockCost
			}
			if unlocked {
				magnets = append([]MomoMagnet(nil), res.Magnets...)
			}
		}
	}

	return &MomoUnlockState{
		Status:        "success",
		Code:          code,
		Unlocked:      unlocked,
		PointsCost:    cost,
		PointsBalance: pb.Balance,
		UnlockedAt:    unlockedAt,
		Magnets:       magnets,
	}, nil
}

func (s *Service) UnlockMomoCode(ctx context.Context, rawCode, userID, username string) (*MomoUnlockState, error) {
	if strings.TrimSpace(userID) == "" {
		return nil, ErrUnauthorized
	}
	code := normalizeMomoCode(rawCode)
	if code == "" {
		return nil, fmt.Errorf("%w: code is required", ErrInvalidArgument)
	}

	cost := s.momoUnlockCost
	var movieID, title string
	var magnets []MomoMagnet
	if s.momo != nil {
		res, err := s.momo.SearchCode(ctx, code)
		if err != nil {
			if !errors.Is(err, ErrNotFound) {
				return nil, err
			}
		} else if res != nil {
			movieID = res.MovieID
			title = res.Title
			if res.UnlockCost > 0 {
				cost = res.UnlockCost
			}
			magnets = append([]MomoMagnet(nil), res.Magnets...)
		}
	}

	bal, unlockedAt, already, err := s.store.UnlockMomoCode(ctx, strings.TrimSpace(userID), strings.TrimSpace(username), code, movieID, title, cost)
	if err != nil {
		return nil, err
	}
	charged := cost
	if already {
		charged = 0
	}
	return &MomoUnlockState{
		Status:          "success",
		Code:            code,
		Unlocked:        true,
		AlreadyUnlocked: already,
		PointsCost:      charged,
		PointsBalance:   bal,
		UnlockedAt:      unlockedAt,
		Magnets:         magnets,
	}, nil
}

func (s *Service) PushMomoCode(ctx context.Context, userID string, input MomoPushInput) (*MomoPushResponse, error) {
	if strings.TrimSpace(userID) == "" {
		return nil, ErrUnauthorized
	}
	code := normalizeMomoCode(input.Code)
	if code == "" {
		return nil, fmt.Errorf("%w: code is required", ErrInvalidArgument)
	}

	unlocked, _, err := s.store.IsMomoCodeUnlocked(ctx, strings.TrimSpace(userID), code)
	if err != nil {
		return nil, err
	}
	if !unlocked {
		return nil, ErrCodeNotUnlocked
	}

	targetHash := strings.TrimSpace(input.MagnetHash)
	targetMagnet := strings.TrimSpace(input.Magnet)
	var title string

	if s.momo != nil {
		if res, mErr := s.momo.SearchCode(ctx, code); mErr == nil && res != nil {
			title = res.Title
			if len(res.Magnets) > 0 {
				var matched *MomoMagnet
				for i := range res.Magnets {
					m := &res.Magnets[i]
					if targetHash != "" && strings.EqualFold(m.Hash, targetHash) {
						matched = m
						break
					}
					if targetMagnet != "" && strings.EqualFold(m.Magnet, targetMagnet) {
						matched = m
						break
					}
				}
				if matched == nil {
					if targetHash == "" && targetMagnet == "" {
						matched = &res.Magnets[0]
					} else {
						return nil, fmt.Errorf("%w: requested magnet does not belong to unlocked code %s", ErrInvalidArgument, code)
					}
				}
				targetHash = matched.Hash
				targetMagnet = matched.Magnet
			}
		}
	}

	if targetMagnet == "" && targetHash != "" {
		targetMagnet = "magnet:?xt=urn:btih:" + targetHash
	}
	if targetMagnet == "" {
		return nil, fmt.Errorf("%w: no magnet available to push", ErrInvalidArgument)
	}

	savePath := strings.TrimSpace(input.SavePath)
	effectiveDryRun := s.dryRun || input.DryRun
	if effectiveDryRun {
		return &MomoPushResponse{
			Status:   "success",
			OK:       true,
			DryRun:   true,
			Pushed:   false,
			Code:     code,
			SavePath: savePath,
			Message:  "dry-run: zero outbound push executed",
		}, nil
	}

	if s.cd2 == nil {
		return nil, fmt.Errorf("%w: cd2 push provider not configured", ErrServiceUnavailable)
	}

	pushRes, err := s.cd2.PushMagnet(ctx, CD2PushRequest{
		Code:       code,
		Title:      title,
		Magnet:     targetMagnet,
		MagnetHash: targetHash,
		SavePath:   savePath,
		UserID:     strings.TrimSpace(userID),
	})
	if err != nil {
		return nil, err
	}
	_ = s.store.RecordMomoPush(ctx, strings.TrimSpace(userID), code, savePath)

	return &MomoPushResponse{
		Status:   "success",
		OK:       pushRes != nil && pushRes.OK,
		DryRun:   false,
		Pushed:   true,
		Code:     code,
		TaskID:   pushRes.TaskID,
		SavePath: savePath,
		Message:  firstNonEmptyStr(pushRes.Message, "pushed"),
	}, nil
}

func firstNonEmptyStr(vals ...string) string {
	for _, v := range vals {
		if t := strings.TrimSpace(v); t != "" {
			return t
		}
	}
	return ""
}
