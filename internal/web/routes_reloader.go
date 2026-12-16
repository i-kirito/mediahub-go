package web

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"gopkg.in/yaml.v3"

	"mediahub-go/internal/platform/logx"
)

const DefaultRoutesReloadInterval = 2 * time.Second

// RoutesReloader watches MH_ROUTES_FILE on a fixed interval, deduplicates reloads
// using file mtime + SHA-256 digest, atomically updates TakeoverPolicy on change,
// and retains last-good prefixes with rate-limited warnings on read or parse errors.
type RoutesReloader struct {
	filePath string
	policy   *TakeoverPolicy
	interval time.Duration
	logger   *logx.Logger

	mu          sync.Mutex
	initialized bool
	lastMtime   time.Time
	lastSize    int64
	lastHash    [32]byte
	hasHash     bool

	wg sync.WaitGroup
}

// NewRoutesReloader creates a hot reloader for filePath targeting policy.
func NewRoutesReloader(filePath string, policy *TakeoverPolicy, interval time.Duration, logger *logx.Logger) *RoutesReloader {
	if interval <= 0 {
		interval = DefaultRoutesReloadInterval
	}
	return &RoutesReloader{
		filePath: strings.TrimSpace(filePath),
		policy:   policy,
		interval: interval,
		logger:   logger,
	}
}

// Start launches the background watcher loop tied to ctx.
// Call Wait() during shutdown to ensure clean termination.
func (r *RoutesReloader) Start(ctx context.Context) {
	if r == nil || r.filePath == "" || r.policy == nil {
		return
	}
	// Perform an initial baseline check so initial file hash is recorded.
	_, _ = r.ReloadOnce(ctx)

	r.wg.Add(1)
	go func() {
		defer r.wg.Done()
		ticker := time.NewTicker(r.interval)
		defer ticker.Stop()

		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				_, _ = r.ReloadOnce(ctx)
			}
		}
	}()
}

// Wait blocks until the background reloader goroutine exits.
func (r *RoutesReloader) Wait() {
	if r == nil {
		return
	}
	r.wg.Wait()
}

// ReloadOnce inspects the routes file and applies new prefixes if the content hash changed.
// Returns (changed, err). On read/parse failure, the existing last-good policy is preserved.
func (r *RoutesReloader) ReloadOnce(ctx context.Context) (bool, error) {
	if r == nil || r.filePath == "" || r.policy == nil {
		return false, nil
	}

	fi, err := os.Stat(r.filePath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			r.warnRateLimited(ctx, "routes:reload:missing", "routes file not found; keeping last-good takeover policy",
				"path", r.filePath,
				"error", err.Error(),
			)
		} else {
			r.warnRateLimited(ctx, "routes:reload:stat_error", "stat routes file failed; keeping last-good takeover policy",
				"path", r.filePath,
				"error", err.Error(),
			)
		}
		return false, err
	}

	mtime := fi.ModTime()
	size := fi.Size()

	r.mu.Lock()
	unchangedFast := r.initialized && r.hasHash && mtime.Equal(r.lastMtime) && size == r.lastSize && time.Since(mtime) > 2*time.Second
	r.mu.Unlock()
	if unchangedFast {
		return false, nil
	}

	data, err := os.ReadFile(r.filePath)
	if err != nil {
		r.warnRateLimited(ctx, "routes:reload:read_error", "read routes file failed; keeping last-good takeover policy",
			"path", r.filePath,
			"error", err.Error(),
		)
		return false, err
	}

	digest := sha256.Sum256(data)

	r.mu.Lock()
	if r.hasHash && digest == r.lastHash {
		r.lastMtime = mtime
		r.lastSize = size
		r.initialized = true
		r.mu.Unlock()
		return false, nil
	}
	r.mu.Unlock()

	prefixes, err := parseTakeoverPrefixes(r.filePath, data)
	if err != nil {
		r.warnRateLimited(ctx, "routes:reload:parse_error", "parse routes file failed; keeping last-good takeover policy",
			"path", r.filePath,
			"error", err.Error(),
		)
		return false, err
	}

	r.policy.SetPrefixes(prefixes)

	r.mu.Lock()
	r.lastMtime = mtime
	r.lastSize = size
	r.lastHash = digest
	r.hasHash = true
	r.initialized = true
	r.mu.Unlock()

	if r.logger != nil {
		r.logger.Info("reloaded takeover routes policy",
			"path", r.filePath,
			"takeover_prefixes", r.policy.Prefixes(),
		)
	}
	return true, nil
}

func (r *RoutesReloader) warnRateLimited(ctx context.Context, key, msg string, args ...any) {
	if r.logger != nil {
		r.logger.WarnRateLimited(ctx, key, msg, args...)
	}
}

func parseTakeoverPrefixes(path string, data []byte) ([]string, error) {
	trimmed := strings.TrimSpace(string(data))
	ext := strings.ToLower(filepath.Ext(path))
	switch ext {
	case ".yaml", ".yml":
		if trimmed == "" {
			// An empty YAML routes file explicitly rolls back all dynamic takeover prefixes.
			return nil, nil
		}
		var doc struct {
			TakeoverPrefixes []string `yaml:"takeover_prefixes"`
		}
		if err := yaml.Unmarshal(data, &doc); err != nil {
			return nil, fmt.Errorf("parse yaml takeover policy: %w", err)
		}
		return doc.TakeoverPrefixes, nil
	default:
		if trimmed == "" {
			return nil, nil
		}
		var doc struct {
			GoTakeoverPrefixes []string `json:"go_takeover_prefixes"`
			TakeoverPrefixes   []string `json:"takeover_prefixes"`
		}
		if err := json.Unmarshal(data, &doc); err != nil {
			return nil, fmt.Errorf("parse json takeover policy: %w", err)
		}
		if len(doc.GoTakeoverPrefixes) > 0 {
			return doc.GoTakeoverPrefixes, nil
		}
		return doc.TakeoverPrefixes, nil
	}
}
