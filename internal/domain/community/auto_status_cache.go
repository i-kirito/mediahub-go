package community

import (
	"context"
	"sync"
	"time"

	"mediahub-go/internal/domain/resources"
)

const (
	autoStatusMPCacheTTL       = 5 * time.Minute
	autoStatusMPErrRetryTTL    = 30 * time.Second
	autoStatusHDHiveCacheTTL   = 1 * time.Hour
	autoStatusHDHiveStaggerGap = 15 * time.Second
	autoStatusWarmInterval     = 5 * time.Minute
	autoStatusProbeTimeout     = 30 * time.Second
)

type cachedHDHiveAutoStatus struct {
	hdhive          map[string]any
	resources       *resources.Result
	matchedProvider string
	checkedAt       time.Time
}

type autoStatusCacheRuntime struct {
	mu            sync.Mutex
	mpByKey       map[string]map[string]any
	mpErr         bool
	mpFetchedAt   time.Time
	hdCache       map[string]cachedHDHiveAutoStatus
	pendingKeys   map[string]struct{}
	queue         []AutoStatusItem
	workerRunning bool
	workerCtx     context.Context
	lastProbeAt   time.Time
	staggerGap    time.Duration
}

func (s *Service) autoStatusStagger() time.Duration {
	s.autoStatusCache.mu.Lock()
	gap := s.autoStatusCache.staggerGap
	s.autoStatusCache.mu.Unlock()
	if gap <= 0 {
		return autoStatusHDHiveStaggerGap
	}
	return gap
}

func (s *Service) setAutoStatusWorkerContext(ctx context.Context) {
	s.autoStatusCache.mu.Lock()
	s.autoStatusCache.workerCtx = ctx
	s.autoStatusCache.mu.Unlock()
}

func (s *Service) cachedMoviePilotStatuses(ctx context.Context, force bool) (map[string]map[string]any, bool) {
	if s.autoStatus == nil {
		return map[string]map[string]any{}, false
	}
	now := s.nowFn()
	if !force {
		s.autoStatusCache.mu.Lock()
		ttl := autoStatusMPCacheTTL
		if s.autoStatusCache.mpErr {
			ttl = autoStatusMPErrRetryTTL
		}
		if !s.autoStatusCache.mpFetchedAt.IsZero() && now.Sub(s.autoStatusCache.mpFetchedAt) < ttl {
			cached := s.autoStatusCache.mpByKey
			wasErr := s.autoStatusCache.mpErr
			s.autoStatusCache.mu.Unlock()
			return cached, wasErr
		}
		s.autoStatusCache.mu.Unlock()
	}

	mp, err := s.autoStatus.MoviePilotStatuses(ctx)
	s.autoStatusCache.mu.Lock()
	defer s.autoStatusCache.mu.Unlock()
	s.autoStatusCache.mpFetchedAt = s.nowFn()
	if err != nil || mp == nil {
		s.autoStatusCache.mpErr = true
		if s.autoStatusCache.mpByKey != nil {
			return s.autoStatusCache.mpByKey, false
		}
		return map[string]map[string]any{}, true
	}
	s.autoStatusCache.mpByKey = mp
	s.autoStatusCache.mpErr = false
	return mp, false
}

func (s *Service) probeSingleHDHiveStatus(ctx context.Context, item AutoStatusItem) cachedHDHiveAutoStatus {
	entry := cachedHDHiveAutoStatus{
		hdhive:    hdhiveStatusError(),
		checkedAt: s.nowFn(),
	}
	// Background auto-status must NEVER trigger live Telegram bot searches via Aiying;
	// only explicit admin resource search endpoints route through Aiying.
	if s.resourceRouter != nil && s.resourceRouter.HDHive != nil {
		hdOnly := resources.MultiSourceRouter{
			Order:        func(context.Context) string { return "hdhive_only" },
			HDHive:       s.resourceRouter.HDHive,
			AcceptHDHive: s.resourceRouter.AcceptHDHive,
		}
		out := hdOnly.Search(ctx, resources.Query{
			Title: item.Title, TMDBID: int(item.TMDBID), MediaType: item.MediaType, Season: item.Season, Episodes: item.Episodes, Limit: 20,
		})
		entry.resources = &out
		entry.matchedProvider = out.MatchedProvider
		if _, attempted := out.Reasons[resources.HDHive]; !attempted || out.HDHiveRows != nil || out.Reasons[resources.HDHive] == resources.NoMatch {
			entry.hdhive = hdhiveStatus(out.HDHiveRows, item.Season, item.Episodes)
		}
	} else if s.autoStatus != nil {
		if results, err := s.autoStatus.HDHiveResults(ctx, item); err == nil {
			entry.hdhive = hdhiveStatus(results, item.Season, item.Episodes)
		}
	}
	now := s.nowFn()
	entry.checkedAt = now
	s.autoStatusCache.mu.Lock()
	if s.autoStatusCache.hdCache == nil {
		s.autoStatusCache.hdCache = make(map[string]cachedHDHiveAutoStatus)
	}
	s.autoStatusCache.hdCache[item.Key] = entry
	s.autoStatusCache.lastProbeAt = now
	s.autoStatusCache.mu.Unlock()
	return entry
}

func (s *Service) enqueueHDHiveStatusProbe(item AutoStatusItem) {
	if item.Key == "" {
		return
	}
	s.autoStatusCache.mu.Lock()
	if s.autoStatusCache.pendingKeys == nil {
		s.autoStatusCache.pendingKeys = make(map[string]struct{})
	}
	if _, dup := s.autoStatusCache.pendingKeys[item.Key]; dup {
		s.autoStatusCache.mu.Unlock()
		return
	}
	s.autoStatusCache.pendingKeys[item.Key] = struct{}{}
	s.autoStatusCache.queue = append(s.autoStatusCache.queue, item)
	start := !s.autoStatusCache.workerRunning
	if start {
		s.autoStatusCache.workerRunning = true
	}
	rootCtx := s.autoStatusCache.workerCtx
	s.autoStatusCache.mu.Unlock()
	if start {
		if rootCtx == nil {
			rootCtx = context.Background()
		}
		go s.runHDHiveStatusWorker(rootCtx)
	}
}

func (s *Service) runHDHiveStatusWorker(rootCtx context.Context) {
	defer func() {
		s.autoStatusCache.mu.Lock()
		s.autoStatusCache.workerRunning = false
		s.autoStatusCache.mu.Unlock()
	}()
	for {
		if rootCtx.Err() != nil {
			return
		}
		s.autoStatusCache.mu.Lock()
		if len(s.autoStatusCache.queue) == 0 {
			s.autoStatusCache.workerRunning = false
			s.autoStatusCache.mu.Unlock()
			return
		}
		item := s.autoStatusCache.queue[0]
		s.autoStatusCache.queue = s.autoStatusCache.queue[1:]
		delete(s.autoStatusCache.pendingKeys, item.Key)
		// Skip if already freshly populated while waiting in queue.
		if cached, ok := s.autoStatusCache.hdCache[item.Key]; ok && s.nowFn().Sub(cached.checkedAt) < autoStatusHDHiveCacheTTL {
			s.autoStatusCache.mu.Unlock()
			continue
		}
		lastAt := s.autoStatusCache.lastProbeAt
		gap := s.autoStatusCache.staggerGap
		if gap <= 0 {
			gap = autoStatusHDHiveStaggerGap
		}
		s.autoStatusCache.mu.Unlock()

		if !lastAt.IsZero() {
			wait := gap - s.nowFn().Sub(lastAt)
			if wait > 0 {
				timer := time.NewTimer(wait)
				select {
				case <-rootCtx.Done():
					timer.Stop()
					return
				case <-timer.C:
				}
			}
		}

		probeCtx, cancel := context.WithTimeout(rootCtx, autoStatusProbeTimeout)
		s.probeSingleHDHiveStatus(probeCtx, item)
		cancel()
	}
}

func hdhiveStatusQueued() map[string]any {
	return map[string]any{
		"status": "queued",
		"label":  "影巢错峰队列中",
		"detail": "1 小时缓存 · 多资源分开依次检索",
	}
}

func (s *Service) resolveAutoStatusItems(ctx context.Context, items []AutoStatusItem) map[string]any {
	mpByKey, mpErr := s.cachedMoviePilotStatuses(ctx, false)
	now := s.nowFn()
	gap := s.autoStatusStagger()
	data := make(map[string]any, len(items))
	probedSync := false

	serverName := s.mediaServerDisplayName(ctx)
	for _, item := range items {
		mp := moviePilotStatus(mpByKey[item.Key], serverName)
		if mpErr {
			mp = moviePilotStatusError()
		}

		s.autoStatusCache.mu.Lock()
		cached, hasCached := s.autoStatusCache.hdCache[item.Key]
		lastAt := s.autoStatusCache.lastProbeAt
		s.autoStatusCache.mu.Unlock()

		// Fresh 1-hour cache hit: zero upstream HDHive calls.
		if hasCached && now.Sub(cached.checkedAt) < autoStatusHDHiveCacheTTL {
			data[item.Key] = AutoStatusState{
				MP:              mp,
				HDHive:          cached.hdhive,
				Resources:       cached.resources,
				MatchedProvider: cached.matchedProvider,
				CheckedAt:       cached.checkedAt.Unix(),
			}
			continue
		}

		// Staggered multi-resource protection: probe at most 1 uncached item synchronously
		// when outside the stagger window; queue all remaining items to run serially one by one.
		canProbeNow := !probedSync && (lastAt.IsZero() || now.Sub(lastAt) >= gap)
		if canProbeNow {
			probedSync = true
			fresh := s.probeSingleHDHiveStatus(ctx, item)
			data[item.Key] = AutoStatusState{
				MP:              mp,
				HDHive:          fresh.hdhive,
				Resources:       fresh.resources,
				MatchedProvider: fresh.matchedProvider,
				CheckedAt:       fresh.checkedAt.Unix(),
			}
			continue
		}

		s.enqueueHDHiveStatusProbe(item)
		if hasCached {
			data[item.Key] = AutoStatusState{
				MP:              mp,
				HDHive:          cached.hdhive,
				Resources:       cached.resources,
				MatchedProvider: cached.matchedProvider,
				CheckedAt:       cached.checkedAt.Unix(),
			}
		} else {
			data[item.Key] = AutoStatusState{
				MP:        mp,
				HDHive:    hdhiveStatusQueued(),
				CheckedAt: now.Unix(),
			}
		}
	}
	return data
}

// warmActiveAutoStatuses refreshes MoviePilot subscription cache (5m cadence) and
// enqueues expired/uncached status=1 requests for staggered 1-hour HDHive checks.
func (s *Service) warmActiveAutoStatuses(ctx context.Context) {
	if s == nil || !s.store.hasSQL() || ctx.Err() != nil {
		return
	}
	if s.autoStatus == nil && (s.resourceRouter == nil || s.resourceRouter.HDHive == nil) {
		return
	}
	rows, err := s.store.reader.QueryContext(ctx, `
		SELECT tmdb_id, COALESCE(season,0), LOWER(COALESCE(media_type,'')), COALESCE(title,'')
		FROM media_requests
		WHERE status = 1 AND tmdb_id > 0
		ORDER BY updated_at DESC
		LIMIT 24`)
	if err != nil {
		return
	}
	var raw []AutoStatusItem
	for rows.Next() {
		var it AutoStatusItem
		if rows.Scan(&it.TMDBID, &it.Season, &it.MediaType, &it.Title) == nil {
			raw = append(raw, it)
		}
	}
	_ = rows.Close()
	if len(raw) == 0 {
		return
	}
	items := normalizeAutoStatusItems(raw)
	if len(items) == 0 {
		return
	}

	// 1. Refresh MoviePilot subscription cache automatically in background.
	if s.autoStatus != nil {
		mpCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		_, _ = s.cachedMoviePilotStatuses(mpCtx, true)
		cancel()
	}

	// 2. Queue only uncached / >1h-expired items into the serial staggered HDHive worker.
	now := s.nowFn()
	for _, it := range items {
		s.autoStatusCache.mu.Lock()
		cached, ok := s.autoStatusCache.hdCache[it.Key]
		s.autoStatusCache.mu.Unlock()
		if ok && now.Sub(cached.checkedAt) < autoStatusHDHiveCacheTTL {
			continue
		}
		s.enqueueHDHiveStatusProbe(it)
	}
}
