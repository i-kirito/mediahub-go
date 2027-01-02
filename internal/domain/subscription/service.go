package subscription

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"mediahub-go/internal/gateway/moviepilot"
	"mediahub-go/internal/platform/logx"
)

// LibraryChecker abstracts Emby/FBZ in-library existence checks.
type LibraryChecker interface {
	IsInLibrary(ctx context.Context, mediaType string, tmdbID int64, season int) (exists bool, itemTitle string, err error)
}

// TMDBMetadataMatch holds TMDB enrichment metadata for subscription items.
type TMDBMetadataMatch struct {
	TMDBID         int64
	MediaType      string
	Title          string
	OriginalTitle  string
	Year           int
	PosterPath     string
	Overview       string
	LatestSeason   int
	SeasonEpisodes map[int]int
}

// TMDBResolver optionally enriches subscription items lacking tmdb_id by title & year.
type TMDBResolver interface {
	ResolveByTitle(ctx context.Context, title, mediaType string, year int) (*TMDBMetadataMatch, error)
}

// TMDBDetailResolver is an optional extension of TMDBResolver that fetches exact
// metadata (including TV latest season and episode counts) directly by TMDB ID.
type TMDBDetailResolver interface {
	ResolveByTMDBID(ctx context.Context, mediaType string, tmdbID int64) (*TMDBMetadataMatch, error)
}

// Service owns Subscription Center domain logic (contents, rules, MP import, FBZ sync).
type Service struct {
	store              *Store
	libraryChecker     LibraryChecker
	tmdbResolver       TMDBResolver
	moviepilot         moviepilot.Client
	mpHTTPClient       *http.Client
	resourceSearcher   ResourceSearchFunc
	resourceTransferer ResourceTransferFunc
	unifiedPipeline    *UnifiedResourcePipeline
	fbzSubscriptions   FBZSubscriptionsClient
	logger             *logx.Logger
	nowFn              func() time.Time

	fbzSyncMu        sync.Mutex
	fbzReconcileMu   sync.Mutex
	fbzBgSyncing     atomic.Bool
	fbzDelMu         sync.Mutex
	fbzRecentDeletes map[string]time.Time

	searchCacheMu sync.Mutex
	searchCache   map[int64]searchCacheEntry

	ptCloudMissMu    sync.Mutex
	ptCloudMissCache map[string]time.Time

	autoMu            sync.Mutex
	autoHandlers      AutoRunnerHandlers
	autoRunning       atomic.Bool
	washRunning       atomic.Bool
	autoRetryRequests atomic.Bool
	autoCancel        context.CancelFunc
	autoDone          chan struct{}
	libraryWake       chan struct{}
	requestWake       chan struct{}
	autoManualWake    chan struct{}
	reconcileMu       sync.Mutex
	requestReportMu   sync.Mutex

	assistant *AssistantService
}

// Option configures a Service.
type Option func(*Service)

func WithDB(reader, writer *sql.DB) Option {
	return func(s *Service) {
		s.store = NewStore(reader, writer, s.nowFn)
	}
}

func WithLibraryChecker(checker LibraryChecker) Option {
	return func(s *Service) { s.libraryChecker = checker }
}

func WithTMDBResolver(resolver TMDBResolver) Option {
	return func(s *Service) { s.tmdbResolver = resolver }
}

func WithMoviePilotClient(client moviepilot.Client) Option {
	return func(s *Service) { s.moviepilot = client }
}

func WithMoviePilotHTTPClient(client *http.Client) Option {
	return func(s *Service) { s.mpHTTPClient = client }
}

func WithResourceSearcher(fn ResourceSearchFunc) Option {
	return func(s *Service) { s.resourceSearcher = fn }
}

func WithResourceTransferer(fn ResourceTransferFunc) Option {
	return func(s *Service) { s.resourceTransferer = fn }
}

func WithFBZSubscriptionsClient(client FBZSubscriptionsClient) Option {
	return func(s *Service) {
		s.fbzSubscriptions = client
	}
}

func WithLogger(logger *logx.Logger) Option {
	return func(s *Service) { s.logger = logger }
}

func WithNowFunc(fn func() time.Time) Option {
	return func(s *Service) {
		if fn != nil {
			s.nowFn = fn
			if s.store != nil {
				s.store.nowFn = fn
			}
		}
	}
}

// NewService constructs a Subscription Center Service.
func NewService(opts ...Option) *Service {
	svc := &Service{
		nowFn:          func() time.Time { return time.Now().UTC() },
		libraryWake:    make(chan struct{}, 1),
		requestWake:    make(chan struct{}, 1),
		autoManualWake: make(chan struct{}, 1),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(svc)
		}
	}
	svc.assistant = newAssistantService(svc)
	return svc
}

// Assistant returns the integrated Subscription Assistant Enhanced service.
func (s *Service) Assistant() *AssistantService {
	if s == nil {
		return nil
	}
	if s.assistant == nil {
		s.assistant = newAssistantService(s)
	}
	return s.assistant
}

// AttachAssistantDeps wires TMDB, downloader, PT bridge, upload115, notifier, and run-slot
// dependencies into the Subscription Assistant service.
func (s *Service) AttachAssistantDeps(deps AssistantDeps) {
	if s == nil {
		return
	}
	s.Assistant().AttachDeps(deps)
}

// ReviewPTCandidate exposes RecognitionGuard + 24h deleted fingerprint admission checks for ptsub.
func (s *Service) ReviewPTCandidate(ctx context.Context, sub ContentSubscription, cand RecognitionCandidate) RecognitionDecision {
	if s == nil {
		return RecognitionDecision{Allowed: true, Decision: RecognitionDecisionAllow}
	}
	cand.Channel = "pt"
	return s.Assistant().ReviewCandidate(ctx, sub, cand)
}

// StartScheduler is retained as a lifecycle compatibility hook; content checks,
// wash upgrades, and FBZ subscription sync run via StartContentAutoScheduler.
func (s *Service) StartScheduler(_ context.Context) {}

// StopScheduler stops background subscription schedulers cleanly.
func (s *Service) StopScheduler() {
	if s == nil {
		return
	}
	s.StopContentAutoScheduler()
}

// EnsureSchema creates tables, indexes, and preset rule templates idempotently.
func (s *Service) EnsureSchema(ctx context.Context) error {
	if s == nil || s.store == nil {
		return nil
	}
	return s.store.EnsureSchema(ctx)
}

// ---------------- Rule Template Operations ----------------

func (s *Service) ListRuleTemplates(ctx context.Context) ([]RuleTemplate, error) {
	return s.store.ListRuleTemplates(ctx)
}

func (s *Service) CreateRuleTemplate(ctx context.Context, req RuleTemplateRequest) (*RuleTemplate, error) {
	tpl, err := validateRuleTemplateRequest(req)
	if err != nil {
		return nil, err
	}
	return s.store.CreateRuleTemplate(ctx, tpl)
}

func (s *Service) UpdateRuleTemplate(ctx context.Context, id int64, req RuleTemplateRequest) (*RuleTemplate, error) {
	tpl, err := validateRuleTemplateRequest(req)
	if err != nil {
		return nil, err
	}
	return s.store.UpdateRuleTemplate(ctx, id, tpl)
}

func (s *Service) DeleteRuleTemplate(ctx context.Context, id int64) error {
	return s.store.DeleteRuleTemplate(ctx, id)
}

func (s *Service) CompileRuleRequest(ctx context.Context, req RuleCompileRequest) (*CompiledRule, error) {
	cfg := RuleConfig{}
	inc := strings.TrimSpace(req.IncludeRegex)
	exc := strings.TrimSpace(req.ExcludeRegex)

	if req.TemplateID != nil && *req.TemplateID > 0 {
		tpl, err := s.store.GetRuleTemplate(ctx, *req.TemplateID)
		if err != nil {
			return nil, err
		}
		var over RuleConfig
		if req.RuleConfig != nil {
			over = *req.RuleConfig
		}
		mergedCfg, incList, excList := MergeRuleConfigs(tpl.RuleConfig, tpl.IncludeRegex, tpl.ExcludeRegex, over, inc, exc)
		return CompileRulePatterns(mergedCfg, incList, excList)
	}
	if req.RuleConfig != nil {
		cfg = *req.RuleConfig
	}
	return CompileRule(cfg, inc, exc)
}

func (s *Service) TestRuleSandbox(ctx context.Context, req RuleTestRequest) (*CompiledRuleSummary, []RuleEvalResult, error) {
	compiled, err := s.CompileRuleRequest(ctx, RuleCompileRequest{
		TemplateID:   req.TemplateID,
		RuleConfig:   req.RuleConfig,
		IncludeRegex: req.IncludeRegex,
		ExcludeRegex: req.ExcludeRegex,
	})
	if err != nil {
		return nil, nil, err
	}
	results := make([]RuleEvalResult, 0, len(req.Samples))
	for _, sample := range req.Samples {
		results = append(results, compiled.Evaluate(sample))
	}
	return &compiled.Summary, results, nil
}

func (s *Service) CompileEffectiveRuleForSubscription(ctx context.Context, sub ContentSubscription) (*CompiledRule, error) {
	baseCfg := RuleConfig{MustExclude: append([]string(nil), DefaultExcludeKeywords...)}
	var baseInc, baseExc string

	if sub.RuleTemplateID != nil && *sub.RuleTemplateID > 0 {
		if tpl, err := s.store.GetRuleTemplate(ctx, *sub.RuleTemplateID); err == nil && tpl != nil {
			baseCfg = tpl.RuleConfig
			baseInc = tpl.IncludeRegex
			baseExc = tpl.ExcludeRegex
		}
	} else if tpl, err := s.store.GetDefaultRuleTemplate(ctx, sub.MediaType); err == nil && tpl != nil {
		baseCfg = tpl.RuleConfig
		baseInc = tpl.IncludeRegex
		baseExc = tpl.ExcludeRegex
	}

	merged, incList, excList := MergeRuleConfigs(baseCfg, baseInc, baseExc, sub.RuleConfig, sub.IncludeRegex, sub.ExcludeRegex)
	return CompileRulePatterns(merged, incList, excList)
}

func validateRuleTemplateRequest(req RuleTemplateRequest) (RuleTemplate, error) {
	name := strings.TrimSpace(req.Name)
	if name == "" {
		return RuleTemplate{}, fmt.Errorf("%w: 规则模板名称不能为空", ErrInvalidArgument)
	}
	mt := strings.ToLower(strings.TrimSpace(req.MediaType))
	if mt == "" {
		mt = "all"
	}
	if mt != "all" && mt != "movie" && mt != "tv" {
		return RuleTemplate{}, fmt.Errorf("%w: media_type 仅支持 all / movie / tv", ErrInvalidArgument)
	}
	cfg := RuleConfig{}
	if req.RuleConfig != nil {
		cfg = *req.RuleConfig
	}
	inc := strings.TrimSpace(req.IncludeRegex)
	exc := strings.TrimSpace(req.ExcludeRegex)
	cfgInc := strings.TrimSpace(cfg.IncludeRegex)
	cfgExc := strings.TrimSpace(cfg.ExcludeRegex)
	if inc == "" && cfgInc != "" {
		inc = cfgInc
	} else if inc != "" && cfgInc == "" {
		cfg.IncludeRegex = inc
	} else {
		cfg.IncludeRegex = cfgInc
	}
	if exc == "" && cfgExc != "" {
		exc = cfgExc
	} else if exc != "" && cfgExc == "" {
		cfg.ExcludeRegex = exc
	} else {
		cfg.ExcludeRegex = cfgExc
	}
	if _, err := CompileRule(cfg, inc, exc); err != nil {
		return RuleTemplate{}, err
	}
	isDef := false
	if req.IsDefault != nil {
		isDef = *req.IsDefault
	}
	return RuleTemplate{
		Name:         name,
		Description:  strings.TrimSpace(req.Description),
		IsDefault:    isDef,
		MediaType:    mt,
		RuleConfig:   cfg,
		IncludeRegex: inc,
		ExcludeRegex: exc,
	}, nil
}

// ---------------- Content Subscription Operations ----------------

func (s *Service) ListContents(ctx context.Context, f ContentFilter) (*ContentListResult, error) {
	return s.store.ListContents(ctx, f)
}

// ListActiveContents returns all enabled subscriptions whose status is 'active'.
func (s *Service) ListActiveContents(ctx context.Context) ([]ContentSubscription, error) {
	if s == nil || s.store == nil {
		return nil, nil
	}
	all, err := s.store.ListAllContents(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]ContentSubscription, 0, len(all))
	for _, sub := range all {
		if sub.Enabled && strings.EqualFold(strings.TrimSpace(sub.Status), StatusActive) {
			out = append(out, sub)
		}
	}
	return out, nil
}

// RecordMatchOutcome updates a subscription's check/match counters and last_error.
func (s *Service) RecordMatchOutcome(ctx context.Context, id int64, matchedCount int, lastErr string) error {
	if s == nil || s.store == nil || id <= 0 {
		return nil
	}
	return s.store.RecordSearchOutcome(ctx, id, matchedCount, lastErr)
}

func (s *Service) GetContent(ctx context.Context, id int64) (*ContentSubscription, error) {
	return s.store.GetContent(ctx, id)
}

func (s *Service) CreateContent(ctx context.Context, req ContentUpsertRequest) (*ContentSubscription, error) {
	sub, err := s.validateContentUpsert(ctx, req)
	if err != nil {
		return nil, err
	}
	convergeCompleteTVSubscription(&sub)
	return s.store.CreateContent(ctx, sub)
}

func (s *Service) UpdateContent(ctx context.Context, id int64, req ContentUpsertRequest) (*ContentSubscription, error) {
	existing, err := s.store.GetContent(ctx, id)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(req.SourceTag) == "" {
		req.SourceTag = existing.SourceTag
	}
	// Preserve episode progress metadata when omitted by partial edit payloads (e.g. UI modal edits).
	if req.StartEpisode == nil {
		v := FlexInt(existing.StartEpisode)
		req.StartEpisode = &v
	}
	if req.TotalEpisodes == nil {
		v := FlexInt(existing.TotalEpisodes)
		req.TotalEpisodes = &v
	}
	if req.DownloadedEpisodes == nil {
		req.DownloadedEpisodes = append([]int(nil), existing.DownloadedEpisodes...)
	}
	// Preserve structured rule_config when omitted by partial edit payloads.
	if req.RuleConfig == nil {
		rc := existing.RuleConfig
		req.RuleConfig = &rc
	}
	sub, err := s.validateContentUpsert(ctx, req)
	if err != nil {
		return nil, err
	}
	if blocked, _, _ := s.store.HasBlockingPendingSource(ctx, id); !blocked {
		convergeCompleteTVSubscription(&sub)
	}
	updated, err := s.store.UpdateContent(ctx, id, sub)
	if err != nil {
		return nil, err
	}
	wasActive := existing.Enabled && existing.Status == StatusActive
	isActive := updated.Enabled && updated.Status == StatusActive
	if wasActive && !isActive && updated.Status == StatusPaused {
		_ = s.Assistant().RecordManualPause(ctx, []int64{id}, "手动暂停")
	} else if !wasActive && isActive {
		_ = s.Assistant().RecordManualResume(ctx, []int64{id})
	} else if updated.Status == StatusWashPending && existing.Status != StatusWashPending {
		_ = s.Assistant().OnEnteredWashPending(ctx, id)
	}
	if (wasActive && !isActive) || (!isActive && (updated.Status == StatusWashPending || updated.Status == StatusCompleted)) {
		s.syncFBZPauseForSubscriptionIDs(ctx, []int64{id})
	} else if !wasActive && isActive {
		s.syncFBZResumeForSubscriptionIDs(ctx, []int64{id})
	}
	return updated, nil
}

// isTVEpisodesComplete reports whether downloaded covers every episode in
// max(1, startEp)..totalEp when totalEp > 0.
func isTVEpisodesComplete(startEp, totalEp int, downloaded []int) bool {
	if totalEp <= 0 || len(downloaded) == 0 {
		return false
	}
	start := max(1, startEp)
	if totalEp < start {
		return false
	}
	seen := make(map[int]struct{}, len(downloaded))
	for _, ep := range downloaded {
		if ep >= start && ep <= totalEp {
			seen[ep] = struct{}{}
		}
	}
	return len(seen) == totalEp-start+1
}

// convergeCompleteTVSubscription moves an active TV subscription whose episodes
// are already complete into wash_pending (disabled), leaving paused/completed untouched.
func convergeCompleteTVSubscription(sub *ContentSubscription) {
	if sub == nil || sub.MediaType != "tv" || sub.Status != StatusActive {
		return
	}
	if isTVEpisodesComplete(sub.StartEpisode, sub.TotalEpisodes, sub.DownloadedEpisodes) {
		sub.Status = StatusWashPending
		sub.Enabled = false
		sub.NextCheckAt = ""
	}
}

func (s *Service) DeleteContent(ctx context.Context, id int64) error {
	linkedFBZ := s.listLinkedFBZSubIDs(ctx, []int64{id})
	if err := s.store.DeleteContent(ctx, id); err != nil {
		return err
	}
	s.syncFBZDeleteOrphanedSubIDs(ctx, linkedFBZ)
	return nil
}

func (s *Service) BatchContents(ctx context.Context, req BatchContentRequest) (*BatchContentResult, error) {
	action := strings.ToLower(strings.TrimSpace(req.Action))
	var linkedFBZ []string
	if action == "delete" {
		linkedFBZ = s.listLinkedFBZSubIDs(ctx, req.IDs)
	}
	res, err := s.store.BatchContents(ctx, req)
	if err != nil {
		return nil, err
	}
	switch action {
	case "delete":
		s.syncFBZDeleteOrphanedSubIDs(ctx, linkedFBZ)
	case "pause", "disable":
		_ = s.Assistant().RecordManualPause(ctx, req.IDs, "批量手动暂停")
		s.syncFBZPauseForSubscriptionIDs(ctx, req.IDs)
	case StatusWashPending:
		for _, id := range req.IDs {
			_ = s.Assistant().OnEnteredWashPending(ctx, id)
		}
		s.syncFBZPauseForSubscriptionIDs(ctx, req.IDs)
	case "complete":
		s.syncFBZPauseForSubscriptionIDs(ctx, req.IDs)
	case "enable", "resume":
		_ = s.Assistant().RecordManualResume(ctx, req.IDs)
		s.syncFBZResumeForSubscriptionIDs(ctx, req.IDs)
	case "set_status":
		targetStatus := strings.ToLower(strings.TrimSpace(req.Status))
		if targetStatus == StatusActive {
			_ = s.Assistant().RecordManualResume(ctx, req.IDs)
			s.syncFBZResumeForSubscriptionIDs(ctx, req.IDs)
		} else {
			if targetStatus == StatusPaused {
				_ = s.Assistant().RecordManualPause(ctx, req.IDs, "批量手动暂停")
			} else if targetStatus == StatusWashPending {
				for _, id := range req.IDs {
					_ = s.Assistant().OnEnteredWashPending(ctx, id)
				}
			}
			s.syncFBZPauseForSubscriptionIDs(ctx, req.IDs)
		}
	}
	return res, nil
}

func (s *Service) ExportBackup(ctx context.Context) (*BackupPayload, error) {
	subs, err := s.store.ListAllContents(ctx)
	if err != nil {
		return nil, err
	}
	tpls, err := s.store.ListRuleTemplates(ctx)
	if err != nil {
		return nil, err
	}
	return &BackupPayload{
		SchemaVersion: 1,
		ExportedAt:    s.nowFn().UTC().Format(time.RFC3339),
		Templates:     tpls,
		Subscriptions: subs,
	}, nil
}

func (s *Service) ImportBackup(ctx context.Context, req BackupImportRequest) (*BackupImportResult, error) {
	mode := strings.ToLower(strings.TrimSpace(req.Mode))
	if mode == "" {
		mode = "skip_existing"
	}
	if mode != "skip_existing" && mode != "upsert" {
		return nil, fmt.Errorf("%w: mode 仅支持 skip_existing 或 upsert", ErrInvalidArgument)
	}

	subs := req.Subscriptions
	if len(subs) == 0 && len(req.Items) > 0 {
		subs = req.Items
	}
	if len(subs) == 0 && req.Backup != nil {
		subs = req.Backup.Subscriptions
	}
	if len(subs) == 0 {
		return nil, fmt.Errorf("%w: 导入数据中未包含任何订阅条目", ErrInvalidArgument)
	}

	backupTpls := req.Templates
	if len(backupTpls) == 0 && req.Backup != nil {
		backupTpls = req.Backup.Templates
	}

	result := &BackupImportResult{
		Mode:  mode,
		Items: make([]ImportItemResult, 0, len(subs)),
	}

	// Load existing templates, then idempotently import/align any templates included in the backup
	// so cross-instance restores preserve custom template references via oldID -> newID and name -> newID maps.
	existingTpls, _ := s.store.ListRuleTemplates(ctx)
	tplByName := make(map[string]int64, len(existingTpls))
	tplByID := make(map[int64]bool, len(existingTpls))
	for _, t := range existingTpls {
		tplByName[strings.ToLower(strings.TrimSpace(t.Name))] = t.ID
		tplByID[t.ID] = true
	}
	oldToNewTplID := make(map[int64]int64, len(backupTpls))

	for _, bt := range backupTpls {
		tName := strings.TrimSpace(bt.Name)
		if tName == "" {
			continue
		}
		tMT := strings.ToLower(strings.TrimSpace(bt.MediaType))
		if tMT != "all" && tMT != "movie" && tMT != "tv" {
			tMT = "all"
		}
		tInc := strings.TrimSpace(bt.IncludeRegex)
		tExc := strings.TrimSpace(bt.ExcludeRegex)
		if _, err := CompileRule(bt.RuleConfig, tInc, tExc); err != nil {
			result.Errors = append(result.Errors, fmt.Sprintf("模板 %s 规则无效: %s", tName, err.Error()))
			continue
		}
		nameKey := strings.ToLower(tName)
		if existingID, exists := tplByName[nameKey]; exists {
			if mode == "upsert" {
				if updatedTpl, uErr := s.store.UpdateRuleTemplate(ctx, existingID, RuleTemplate{
					Name:         tName,
					Description:  strings.TrimSpace(bt.Description),
					IsDefault:    bt.IsDefault,
					MediaType:    tMT,
					RuleConfig:   bt.RuleConfig,
					IncludeRegex: tInc,
					ExcludeRegex: tExc,
				}); uErr != nil {
					result.Errors = append(result.Errors, fmt.Sprintf("模板 %s 更新失败: %s", tName, uErr.Error()))
				} else if updatedTpl != nil {
					result.TemplatesUpdated++
					existingID = updatedTpl.ID
				}
			}
			if bt.ID > 0 {
				oldToNewTplID[bt.ID] = existingID
			}
			continue
		}

		createdTpl, cErr := s.store.CreateRuleTemplate(ctx, RuleTemplate{
			Name:         tName,
			Description:  strings.TrimSpace(bt.Description),
			IsDefault:    bt.IsDefault,
			MediaType:    tMT,
			RuleConfig:   bt.RuleConfig,
			IncludeRegex: tInc,
			ExcludeRegex: tExc,
		})
		if cErr != nil {
			result.Errors = append(result.Errors, fmt.Sprintf("模板 %s 导入失败: %s", tName, cErr.Error()))
			continue
		}
		result.TemplatesAdded++
		tplByName[nameKey] = createdTpl.ID
		tplByID[createdTpl.ID] = true
		if bt.ID > 0 {
			oldToNewTplID[bt.ID] = createdTpl.ID
		}
	}

	for _, raw := range subs {
		title := strings.TrimSpace(raw.Title)
		mt := normalizeMediaType(raw.MediaType)
		season := raw.Season
		if mt == "movie" {
			season = 0
		} else if season <= 0 {
			season = 1
		}
		if title == "" {
			result.Failed++
			result.Errors = append(result.Errors, "跳过标题为空的条目")
			result.Items = append(result.Items, ImportItemResult{Action: "failed", Reason: "标题为空"})
			continue
		}
		if _, err := CompileRule(raw.RuleConfig, raw.IncludeRegex, raw.ExcludeRegex); err != nil {
			result.Failed++
			result.Errors = append(result.Errors, fmt.Sprintf("%s: %s", title, err.Error()))
			result.Items = append(result.Items, ImportItemResult{
				Title: title, MediaType: mt, TMDBID: raw.TMDBID, Season: season,
				Action: "failed", Reason: err.Error(),
			})
			continue
		}

		var tplID *int64
		if raw.RuleTemplateID != nil {
			if mappedID, ok := oldToNewTplID[*raw.RuleTemplateID]; ok {
				v := mappedID
				tplID = &v
			}
		}
		if tplID == nil {
			if nameKey := strings.ToLower(strings.TrimSpace(raw.RuleTemplateName)); nameKey != "" {
				if mappedID, ok := tplByName[nameKey]; ok {
					v := mappedID
					tplID = &v
				}
			}
		}
		if tplID == nil && raw.RuleTemplateID != nil && tplByID[*raw.RuleTemplateID] {
			v := *raw.RuleTemplateID
			tplID = &v
		}

		srcTag := strings.ToLower(strings.TrimSpace(raw.SourceTag))
		if !validContentSource(srcTag) {
			srcTag = "manual"
		}
		status := strings.ToLower(strings.TrimSpace(raw.Status))
		if !IsValidContentStatus(status) {
			status = ""
		}
		enabled := raw.Enabled
		if !raw.enabledSet && !raw.Enabled {
			// JSON omitted "enabled" (or Go literal left default): infer from status to avoid enabled=false,status=active contradiction.
			switch status {
			case StatusPaused, StatusWashPending, StatusCompleted:
				enabled = false
			default:
				enabled = true
				if status == "" {
					status = StatusActive
				}
			}
		} else {
			if status == "" {
				if enabled {
					status = StatusActive
				} else {
					status = StatusPaused
				}
			} else if !enabled && status == StatusActive {
				// Prevent contradictory enabled=false + status="active" state on import.
				status = StatusPaused
			} else if status == StatusWashPending || status == StatusCompleted {
				enabled = false
			}
		}

		cleanSub := ContentSubscription{
			Title:              title,
			OriginalTitle:      strings.TrimSpace(raw.OriginalTitle),
			MediaType:          mt,
			TMDBID:             raw.TMDBID,
			IMDBID:             strings.TrimSpace(raw.IMDBID),
			Year:               raw.Year,
			PosterPath:         strings.TrimSpace(raw.PosterPath),
			Overview:           strings.TrimSpace(raw.Overview),
			Season:             season,
			StartEpisode:       raw.StartEpisode,
			TotalEpisodes:      raw.TotalEpisodes,
			DownloadedEpisodes: nonNilIntSlice(raw.DownloadedEpisodes),
			RuleTemplateID:     tplID,
			IncludeRegex:       strings.TrimSpace(raw.IncludeRegex),
			ExcludeRegex:       strings.TrimSpace(raw.ExcludeRegex),
			RuleConfig:         raw.RuleConfig,
			SaveDirOverride:    strings.TrimSpace(raw.SaveDirOverride),
			SourceTag:          srcTag,
			Enabled:            enabled,
			Status:             status,
		}
		convergeCompleteTVSubscription(&cleanSub)

		dup, err := s.store.FindDuplicateContent(ctx, mt, raw.TMDBID, season, title, raw.Year, 0)
		if err != nil {
			result.Failed++
			result.Errors = append(result.Errors, fmt.Sprintf("%s: %s", title, err.Error()))
			continue
		}
		if dup != nil {
			if mode == "skip_existing" {
				result.Skipped++
				result.Items = append(result.Items, ImportItemResult{
					Title: title, MediaType: mt, TMDBID: raw.TMDBID, Season: season,
					Action: "skipped", Reason: fmt.Sprintf("已存在订阅 #%d", dup.ID), SubscriptionID: dup.ID,
				})
				continue
			}
			updated, uErr := s.store.UpdateContent(ctx, dup.ID, cleanSub)
			if uErr != nil {
				result.Failed++
				result.Errors = append(result.Errors, fmt.Sprintf("%s: %s", title, uErr.Error()))
				result.Items = append(result.Items, ImportItemResult{
					Title: title, MediaType: mt, TMDBID: raw.TMDBID, Season: season,
					Action: "failed", Reason: uErr.Error(),
				})
				continue
			}
			result.Updated++
			result.Items = append(result.Items, ImportItemResult{
				Title: updated.Title, MediaType: updated.MediaType, TMDBID: updated.TMDBID, Season: updated.Season,
				Action: "updated", SubscriptionID: updated.ID,
			})
			continue
		}

		created, cErr := s.store.CreateContent(ctx, cleanSub)
		if cErr != nil {
			result.Failed++
			result.Errors = append(result.Errors, fmt.Sprintf("%s: %s", title, cErr.Error()))
			result.Items = append(result.Items, ImportItemResult{
				Title: title, MediaType: mt, TMDBID: raw.TMDBID, Season: season,
				Action: "failed", Reason: cErr.Error(),
			})
			continue
		}
		result.Added++
		result.Items = append(result.Items, ImportItemResult{
			Title: created.Title, MediaType: created.MediaType, TMDBID: created.TMDBID, Season: created.Season,
			Action: "added", SubscriptionID: created.ID,
		})
	}
	return result, nil
}

func (s *Service) validateContentUpsert(ctx context.Context, req ContentUpsertRequest) (ContentSubscription, error) {
	title := strings.TrimSpace(req.Title)
	if title == "" {
		return ContentSubscription{}, fmt.Errorf("%w: 订阅标题不能为空", ErrInvalidArgument)
	}
	mt := strings.ToLower(strings.TrimSpace(req.MediaType))
	if mt == "" {
		mt = "movie"
	}
	if mt != "movie" && mt != "tv" {
		return ContentSubscription{}, fmt.Errorf("%w: media_type 仅支持 movie 或 tv", ErrInvalidArgument)
	}
	season := int(req.Season)
	if mt == "movie" {
		season = 0
	} else if season <= 0 {
		season = 1
	}

	if req.RuleTemplateID != nil && *req.RuleTemplateID > 0 {
		if _, err := s.store.GetRuleTemplate(ctx, *req.RuleTemplateID); err != nil {
			return ContentSubscription{}, fmt.Errorf("%w: 指定的规则模板不存在", ErrInvalidArgument)
		}
	}

	rc := RuleConfig{}
	if req.RuleConfig != nil {
		rc = *req.RuleConfig
	}
	inc := strings.TrimSpace(req.IncludeRegex)
	exc := strings.TrimSpace(req.ExcludeRegex)
	if _, err := CompileRule(rc, inc, exc); err != nil {
		return ContentSubscription{}, err
	}

	srcTag := strings.ToLower(strings.TrimSpace(req.SourceTag))
	if srcTag == "" {
		srcTag = "manual"
	}
	if !validContentSource(srcTag) {
		return ContentSubscription{}, fmt.Errorf("%w: source_tag 仅支持 manual / popular / mp_import / request / gap_autofill / fbz_subscription", ErrInvalidArgument)
	}

	status := strings.ToLower(strings.TrimSpace(req.Status))
	if status != "" && !IsValidContentStatus(status) {
		return ContentSubscription{}, fmt.Errorf("%w: status 仅支持 active / paused / wash_pending / completed", ErrInvalidArgument)
	}
	enabled := true
	if req.Enabled != nil {
		enabled = *req.Enabled
	} else if status == StatusPaused || status == StatusWashPending || status == StatusCompleted {
		enabled = false
	}
	if status == "" {
		if enabled {
			status = StatusActive
		} else {
			status = StatusPaused
		}
	}
	if status == StatusWashPending || status == StatusCompleted {
		enabled = false
	}

	startEp := 0
	if req.StartEpisode != nil {
		startEp = int(*req.StartEpisode)
	}
	totalEp := 0
	if req.TotalEpisodes != nil {
		totalEp = int(*req.TotalEpisodes)
	}
	year := int(req.Year)
	if year < 0 {
		year = 0
	}

	return ContentSubscription{
		Title:              title,
		OriginalTitle:      strings.TrimSpace(req.OriginalTitle),
		MediaType:          mt,
		TMDBID:             int64(req.TMDBID),
		IMDBID:             strings.TrimSpace(req.IMDBID),
		Year:               year,
		PosterPath:         strings.TrimSpace(req.PosterPath),
		Overview:           strings.TrimSpace(req.Overview),
		Season:             season,
		StartEpisode:       startEp,
		TotalEpisodes:      totalEp,
		DownloadedEpisodes: nonNilIntSlice(req.DownloadedEpisodes),
		RuleTemplateID:     req.RuleTemplateID,
		IncludeRegex:       inc,
		ExcludeRegex:       exc,
		RuleConfig:         rc,
		SaveDirOverride:    strings.TrimSpace(req.SaveDirOverride),
		SourceTag:          srcTag,
		Enabled:            enabled,
		Status:             status,
	}, nil
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}
