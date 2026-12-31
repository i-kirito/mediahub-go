package library

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"mediahub-go/internal/domain/resources"
	"mediahub-go/internal/platform/logx"
)

// DomainName identifies the media library, STRM, gaps, dedupe, and refiner domain.
const DomainName = "library"

// Option configures a library domain Service instance.
type Option func(*Service)

// WithDB wires reader and writer handles for mediahub.db persistence.
func WithDB(reader, writer *sql.DB) Option {
	return func(s *Service) {
		s.dbReader = reader
		s.dbWriter = writer
	}
}

// WithEmbyClient injects an Emby gateway client.
func WithEmbyClient(c EmbyClient) Option {
	return func(s *Service) { s.emby = c }
}

// WithTMDBClient injects a TMDB metadata client.
func WithTMDBClient(c TMDBClient) Option {
	return func(s *Service) { s.tmdb = c }
}

// WithCMSClient injects a Cloud Media Sync (CMS) client for .strm rebuilds.
func WithCMSClient(c CMSClient) Option {
	return func(s *Service) { s.cms = c }
}

// WithCloud115Client injects a 115 Cloud Drive client.
func WithCloud115Client(c Cloud115Client) Option {
	return func(s *Service) { s.cloud115 = c }
}

// WithRefinerSearcher injects the external upgrade-resource provider used by the
// quality-wash (洗版) search endpoints.
func WithRefinerSearcher(s RefinerSearcher) Option {
	return func(svc *Service) { svc.refinerSearcher = s }
}

// WithRefinerTransferer injects the unlock+transfer implementation used when the
// operator asks the quality-wash page to actually download a resource.
func WithRefinerTransferer(t RefinerTransferer) Option {
	return func(svc *Service) { svc.refinerTransferer = t }
}

// WithLocalFileOps injects a local filesystem abstraction (defaults to osLocalFileOps).
func WithLocalFileOps(ops LocalFileOps) Option {
	return func(s *Service) {
		if ops != nil {
			s.localFiles = ops
		}
	}
}

// WithClock overrides the clock for deterministic testing.
func WithClock(now func() time.Time) Option {
	return func(s *Service) {
		if now != nil {
			s.nowFn = now
		}
	}
}

// WithLogger injects a structured logger.
func WithLogger(logger *logx.Logger) Option {
	return func(s *Service) { s.logger = logger }
}

// WithDryRun forces all destructive deduplication and refiner operations into non-mutating DryRun mode.
func WithDryRun(dryRun bool) Option {
	return func(s *Service) { s.dryRun = dryRun }
}

// WithMediaServerStyle pins the detected/configured media server flavour ("fbz", "emby", "jellyfin").
// FBZ native cloud115 refiner mode is only allowed when this resolves to "fbz" AND fbz_native_takeover is enabled.
func WithMediaServerStyle(style string) Option {
	return func(s *Service) { s.mediaServerStyle = strings.ToLower(strings.TrimSpace(style)) }
}

// WithMediaServerStyleProvider supplies a dynamic media-server flavour lookup (e.g. from persisted settings)
// so switching between Emby / Jellyfin / FBZ in system settings takes effect immediately without restart.
func WithMediaServerStyleProvider(fn func(context.Context) string) Option {
	return func(s *Service) { s.mediaServerStyleFn = fn }
}

// WithLocalProbeRoots overrides local mount directories searched for zero-QPS
// container header probing before falling back to 115 HTTP Range requests.
func WithLocalProbeRoots(roots ...string) Option {
	return func(s *Service) {
		s.localProbeRoots = append([]string(nil), roots...)
	}
}

// GapResourceSearcher is an external resource provider used by the gaps page
// (缺集管理 → 搜索资源). hhkan plugin implements it.
type GapResourceSearcher interface {
	Name() string
	Search(ctx context.Context, query string, limit int) ([]GapResourceItem, error)
	// BT returns the cloud/BT entries for a search result idx, and Magnet resolves entry j.
	BT(ctx context.Context, idx int) ([]GapResourceBT, bool, error)
	Magnet(ctx context.Context, idx, j int) (string, error)
}

// GapResourceExpander is an optional capability: turn search hits into one row per
// torrent/file so the gaps list shows real resources (with size) instead of titles.
type GapResourceExpander interface {
	Expand(ctx context.Context, query string, limit int) ([]GapResourceItem, error)
}

type GapResourceItem struct {
	Idx      int    `json:"idx"`
	J        int    `json:"j,omitempty"`
	Slug     string `json:"slug,omitempty"`
	Title    string `json:"title"`
	Size     string `json:"size,omitempty"`
	Year     string `json:"year,omitempty"`
	Type     string `json:"type,omitempty"`
	Rating   string `json:"rating,omitempty"`
	Episodes string `json:"episodes,omitempty"`
	Summary  string `json:"summary,omitempty"`
}

type GapResourceBT struct {
	J    int    `json:"j"`
	Name string `json:"name"`
	Size string `json:"size"`
}

// WithGapResourceSearchers registers external resource providers for the gaps page.
func WithGapResourceSearchers(rs ...GapResourceSearcher) Option {
	return func(s *Service) { s.gapResources = append(s.gapResources, rs...) }
}

// GapOfflineSubmitter hands a magnet/ed2k to 115 offline download (implemented by the plugins
// service via cloud115). dry_run is controlled by the cloud115 plugin config.
type GapOfflineSubmitter func(ctx context.Context, url, targetCID, mediaType string) (map[string]any, error)

// WithGapOfflineSubmitter enables 缺集管理 → hhkan → "下载到 115".
func WithGapOfflineSubmitter(fn GapOfflineSubmitter) Option {
	return func(s *Service) { s.gapOffline = fn }
}

// AttachGapResources registers providers after construction (library.Service is built before
// plugins.Service in main, so the adapters are attached later).
func (s *Service) AttachGapResources(rs ...GapResourceSearcher) {
	s.gapResources = append(s.gapResources, rs...)
}

// AttachGapOfflineSubmitter wires the 115 offline submitter after construction.
func (s *Service) AttachGapOfflineSubmitter(fn GapOfflineSubmitter) {
	s.gapOffline = fn
}

// AttachHHKanMagnetByID wires stable magnet_id resolution for HHKan manual transfers.
func (s *Service) AttachHHKanMagnetByID(fn func(ctx context.Context, magnetID string) (string, error)) {
	s.hhkanMagnetByID = fn
}

// AttachManualShareTransfer wires manual 115 / Quark share link transfers (e.g. TG results).
func (s *Service) AttachManualShareTransfer(fn func(ctx context.Context, shareURL, passcode, targetCID, mediaType, title string, dryRun bool) (map[string]any, error)) {
	s.manualShareTransfer = fn
}

type osLocalFileOps struct{}

func (osLocalFileOps) FileExists(_ context.Context, path string) (bool, error) {
	info, err := os.Stat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	return !info.IsDir(), nil
}

func (osLocalFileOps) RemoveFile(_ context.Context, path string) error {
	return os.Remove(path)
}

// Service implements Core Media Library Ops (gaps, dedupe, and refiner).
type Service struct {
	emby                   EmbyClient
	tmdb                   TMDBClient
	cms                    CMSClient
	cloud115               Cloud115Client
	gapResources           []GapResourceSearcher
	resourceRouter         *resources.MultiSourceRouter
	aiyingTransfers        AiyingTransfers
	manualHDHiveTransfer   func(ctx context.Context, slug, title, targetCID, mediaType string, dryRun bool) (map[string]any, error)
	manualHDHiveTransferV2 func(ctx context.Context, req ManualHDHiveTransferRequest) (map[string]any, error)
	unifiedManualTransfer  func(ctx context.Context, req UnifiedManualTransferRequest) (map[string]any, error)
	hhkanMagnetByID        func(ctx context.Context, magnetID string) (string, error)
	manualShareTransfer    func(ctx context.Context, shareURL, passcode, targetCID, mediaType, title string, dryRun bool) (map[string]any, error)
	transferNotifier       func(ctx context.Context, message string) error
	transferButtonNotifier func(ctx context.Context, message string, buttons []map[string]string) error
	adminBaseURL           string
	markRequestPending     func(context.Context, int64, int) error
	aiyingTransferMu       sync.Mutex
	fbz                    FBZMissingClient
	fbzCache               fbzGapCache
	fbzTMDBMu              sync.Mutex
	fbzTMDB                map[string]fbzSeriesTMDBEntry
	autoFill               gapAutoFillWorker
	gapOffline             GapOfflineSubmitter
	refinerSearcher        RefinerSearcher
	refinerTransferer      RefinerTransferer
	localFiles             LocalFileOps
	logger                 *logx.Logger
	nowFn                  func() time.Time
	dryRun                 bool
	mediaServerStyle       string
	mediaServerStyleFn     func(context.Context) string
	localProbeRoots        []string

	dbReader *sql.DB
	dbWriter *sql.DB
	store    *Store

	gapScanActive    atomic.Bool
	dedupeScanActive atomic.Bool
	dedupeScan       dedupeScanState

	// refinerScan tracks the in-flight quality scan started by
	// POST /api/refiner/scan/start (legacy refiner_engine "Start Scan").
	refinerScan refinerScanState

	// autoRescan coordinates debounced, cooldown-protected automatic refiner
	// rescans triggered by Emby/FBZ ingest webhooks and wash actions.
	autoRescan refinerAutoRescanState

	// refinerProbe tracks the in-flight 115 native quality probe batch.
	refinerProbeMu    sync.Mutex
	refinerProbe      refinerProbeState
	refinerProbeDelay time.Duration // optional override for tests; defaults to 450ms

	// refinerTMDBResolver resolves a keyword to TMDB ID + media type for 4-source wash search.
	refinerTMDBResolver func(ctx context.Context, keyword string) (tmdbID int, mediaType, title, year string, err error)

	// refinerTransfer115 resolves category + TMDB anchor folder under target_cid and
	// runs native 115 share transfer or offline download for wash upgrades.
	refinerTransfer115 func(ctx context.Context, req RefinerNativeTransferRequest) (RefinerTransferResult, error)

	// virtualFoldersCache caches Emby/FBZ GetVirtualFolders responses for
	// resolveExcludedLibraryTokens so /api/refiner/scan/items avoids a live
	// HTTP round-trip on every page/filter refresh.
	virtualFoldersMu        sync.Mutex
	virtualFoldersCache     []EmbyLibrary
	virtualFoldersExpiresAt time.Time

	refinerIgnoreHookMu    sync.RWMutex
	onRefinerIgnoreChanged func()
}

// refinerScanState is the in-memory single-flight state of the refiner
// quality scan. The legacy engine ran the scan as a background task and the
// frontend polled GET /api/refiner/scan/status for progress; Go keeps the
// same contract with an in-process worker (no persistent job queue).
type refinerScanState struct {
	mu           sync.Mutex
	scanning     bool
	startedAt    time.Time
	finishedAt   time.Time
	scannedCount int
	totalCount   int
	lastError    string
}

// dedupeScanState tracks single-flight dedupe scan execution and real-time progress.
type dedupeScanState struct {
	mu           sync.Mutex
	stopped      bool
	scanning     bool
	hasRun       bool
	scanID       string
	progress     int
	message      string
	scannedItems int
	groupsFound  int
	lastError    string
	startedAt    time.Time
	updatedAt    time.Time
	cancelFn     context.CancelFunc
	done         chan struct{}
}

// NewService constructs a library domain Service.
// Calling NewService() with zero arguments remains valid for lightweight/skeleton initialization.
func NewService(opts ...Option) *Service {
	s := &Service{
		localFiles: osLocalFileOps{},
		nowFn:      func() time.Time { return time.Now().UTC() },
	}
	for _, opt := range opts {
		if opt != nil {
			opt(s)
		}
	}
	s.store = NewStore(s.dbReader, s.dbWriter, s.nowFn)
	return s
}

// EnsureSchema idempotently ensures all library SQLite tables and indexes exist.
func (s *Service) EnsureSchema(ctx context.Context) error {
	return s.store.EnsureSchema(ctx)
}

// InvalidateRefinerCache clears cached refiner summary and count queries.
// Called whenever external domains (e.g. /api/insight/ignore_batch) mutate shared insight_ignores state.
func (s *Service) InvalidateRefinerCache() {
	if s == nil || s.store == nil {
		return
	}
	s.store.InvalidateRefinerCache()
}

// SetOnRefinerIgnoreChanged registers a callback invoked immediately after
// /api/refiner/ignore_batch or /api/refiner/unignore_batch mutates insight_ignores,
// allowing external domain caches (e.g. sysops insight cache) to invalidate with zero delay.
func (s *Service) SetOnRefinerIgnoreChanged(fn func()) {
	if s == nil {
		return
	}
	s.refinerIgnoreHookMu.Lock()
	s.onRefinerIgnoreChanged = fn
	s.refinerIgnoreHookMu.Unlock()
}

func (s *Service) notifyRefinerIgnoreChanged() {
	if s == nil {
		return
	}
	s.refinerIgnoreHookMu.RLock()
	fn := s.onRefinerIgnoreChanged
	s.refinerIgnoreHookMu.RUnlock()
	if fn != nil {
		fn()
	}
}

// DryRun reports whether service-wide forced DryRun mode is enabled.
func (s *Service) DryRun() bool {
	return s != nil && s.dryRun
}

// currentMediaServerStyle returns the effective media-server flavour ("fbz", "emby", "jellyfin").
func (s *Service) currentMediaServerStyle(ctx context.Context) string {
	if s == nil {
		return "emby"
	}
	if s.mediaServerStyleFn != nil {
		if st := strings.ToLower(strings.TrimSpace(s.mediaServerStyleFn(ctx))); st != "" {
			return st
		}
	}
	if st := strings.ToLower(strings.TrimSpace(s.mediaServerStyle)); st != "" {
		return st
	}
	return "emby"
}

// isFBZServer reports whether the configured media server is FBZ.
func (s *Service) isFBZServer(ctx context.Context) bool {
	return s.currentMediaServerStyle(ctx) == "fbz"
}

// isFBZNativeTakeoverActive reports whether FBZ native cloud115 wash mode (no STRM)
// is active: requires BOTH server_type == "fbz" AND refiner_config.fbz_native_takeover == true.
func (s *Service) isFBZNativeTakeoverActive(ctx context.Context) bool {
	if !s.isFBZServer(ctx) {
		return false
	}
	cfg, err := s.GetRefinerConfig(ctx)
	if err != nil {
		return false
	}
	return cfg.FBZNativeTakeover
}
