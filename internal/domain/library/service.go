package library

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"sync/atomic"
	"time"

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
	emby       EmbyClient
	tmdb       TMDBClient
	cms        CMSClient
	cloud115   Cloud115Client
	localFiles LocalFileOps
	logger     *logx.Logger
	nowFn      func() time.Time
	dryRun     bool

	dbReader *sql.DB
	dbWriter *sql.DB
	store    *Store

	gapScanActive    atomic.Bool
	dedupeScanActive atomic.Bool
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

// DryRun reports whether service-wide forced DryRun mode is enabled.
func (s *Service) DryRun() bool {
	return s != nil && s.dryRun
}
