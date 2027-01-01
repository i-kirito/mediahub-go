package plugins

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"time"

	"mediahub-go/internal/domain/resources"
	"mediahub-go/internal/gateway/cloud115"
	"mediahub-go/internal/gateway/emby"
)

// Cloud115FolderCreator is an optional capability interface on Cloud115Client
// allowing automatic creation of media category subfolders ("电影" / "剧集")
// under the configured 115 intake directory so MoviePilot can organize files.
type Cloud115FolderCreator interface {
	CreateFolder(ctx context.Context, name, parentCID string) (string, error)
}

// Cloud115FolderSearcher is an optional capability interface on Cloud115Client
// used when ListFolders' 115-item window doesn't include an older category folder.
type Cloud115FolderSearcher interface {
	SearchFolder(ctx context.Context, name, parentCID string) (string, error)
}

// Cloud115FolderDeleter is an optional capability interface on Cloud115Client
// used to safely roll back a newly created empty anchor/season folder when a
// transfer definitely failed before any file was received or enqueued.
type Cloud115FolderDeleter interface {
	DeleteFiles(ctx context.Context, parentCID string, fileIDs []string) error
}

// Cloud115StrictEmptyDirChecker is an optional capability interface on Cloud115Client
// that verifies a directory is strictly empty directly against raw 115 API responses
// (state == true && count == 0 && len(data) == 0, zero decode errors).
type Cloud115StrictEmptyDirChecker interface {
	IsDirStrictlyEmpty(ctx context.Context, cid string) (bool, error)
}

// IsDefinitePreSubmitTransferError reports whether err is a deterministic
// pre-submission/pre-receive failure where 115 could not have accepted files.
// Timeouts, context cancellations, and ambiguous/unknown receipts ALWAYS return false.
func IsDefinitePreSubmitTransferError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return false
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return false
	}
	if errors.Is(err, resources.ErrTransferNotStarted) ||
		errors.Is(err, resources.ErrTransferRejected) ||
		errors.Is(err, resources.ErrHDHiveInsufficientPoints) ||
		emby.IsFBZPreSubmitValidationError(err) ||
		errors.Is(err, cloud115.ErrOfflineRequestNotSent) ||
		errors.Is(err, cloud115.ErrOfflineNotSubmitted) ||
		errors.Is(err, cloud115.ErrNotConfigured) ||
		errors.Is(err, cloud115.ErrDryRun) ||
		errors.Is(err, cloud115.ErrInvalidArgument) ||
		errors.Is(err, ErrPluginDisabled) ||
		errors.Is(err, ErrDependencyNotConfigured) ||
		errors.Is(err, ErrInvalidArgument) ||
		errors.Is(err, ErrShareMissingTargetEpisodes) {
		return true
	}
	reason := resources.Reason(err)
	return reason == resources.PointsExceeded || reason == resources.InsufficientPoints
}

type cloud115CatEntry struct {
	cid       string
	expiresAt time.Time
}

type cloud115CatCall struct {
	done chan struct{}
	cid  string
	leaf string
}

const cloud115CategoryCacheTTL = 5 * time.Minute

// Cloud115CategoryLeaf maps mediaType to the 115 intake subfolder name ("电影" or "剧集").
// Returns "" when mediaType is empty or unrecognized.
func Cloud115CategoryLeaf(mediaType string) string {
	switch strings.ToLower(strings.TrimSpace(mediaType)) {
	case "movie", "film", "影片", "电影":
		return "电影"
	case "tv", "series", "show", "anime", "episode", "剧集", "电视剧", "番剧", "动漫", "单集":
		return "剧集"
	default:
		return ""
	}
}

// resolveCloud115DirectCategoryCID returns the synced direct leaf category CID
// (already pointing at e.g. /115转存/电影 or /115转存/剧集) when configured, either
// from the persisted cloud115 config or on demand from FBZ default storage routing.
// Callers hitting a direct leaf CID MUST NOT invoke ResolveCloud115CategoryCID again.
func (s *Service) resolveCloud115DirectCategoryCID(ctx context.Context, mediaType string, offline bool) string {
	leaf := Cloud115CategoryLeaf(mediaType)
	if leaf == "" {
		return ""
	}
	var cfgKey string
	switch leaf {
	case "电影":
		if offline {
			cfgKey = "offline_movie_target_cid"
		} else {
			cfgKey = "movie_target_cid"
		}
	case "剧集":
		if offline {
			cfgKey = "offline_tv_target_cid"
		} else {
			cfgKey = "tv_target_cid"
		}
	default:
		return ""
	}
	if cid := strings.TrimSpace(s.configString(ctx, "cloud115", cfgKey, "")); cid != "" && cid != "0" {
		return cid
	}
	mgr, err := s.activeFBZStorageRoutingManager(ctx)
	if err != nil {
		return ""
	}
	routing, err := mgr.GetFBZStorageRouting(ctx)
	if err != nil || routing == nil || len(routing.Config.Channels) == 0 {
		return ""
	}
	channelKey := "115"
	if offline {
		channelKey = "offline"
	}
	ch, exists := routing.Config.Channels[channelKey]
	if !exists {
		return ""
	}
	var dirID string
	if leaf == "电影" {
		dirID = strings.TrimSpace(ch.MovieDirID)
	} else {
		dirID = strings.TrimSpace(ch.TVDirID)
	}
	if dirID == "" || dirID == "0" {
		return ""
	}
	return dirID
}

func (s *Service) isCloud115CircuitOpen() bool {
	if s == nil || s.cloud115 == nil {
		return false
	}
	if obs, ok := s.cloud115.(interface{ CircuitOpen() bool }); ok {
		return obs.CircuitOpen()
	}
	return false
}

func (s *Service) shouldAbortCloud115FolderOp(ctx context.Context, err error) bool {
	if ctx.Err() != nil || s.isCloud115CircuitOpen() {
		return true
	}
	if err == nil {
		return false
	}
	return errors.Is(err, cloud115.ErrRiskControl) || isRateLimitErr(err)
}

// ResolveCloud115CategoryCID resolves (and creates if missing) the "电影" or "剧集"
// subfolder under baseCID using per-key singleflight coalescing so concurrent
// transfers never race to create duplicate folders. Falls back safely to baseCID
// on error or when mediaType is unspecified.
func (s *Service) ResolveCloud115CategoryCID(ctx context.Context, baseCID, mediaType string) (string, string) {
	baseCID = strings.TrimSpace(baseCID)
	leaf := Cloud115CategoryLeaf(mediaType)
	if baseCID == "" || baseCID == "0" || leaf == "" || s.cloud115 == nil || !s.cloud115.Configured() {
		return baseCID, ""
	}
	now := s.nowFn()
	cacheKey := baseCID + "|" + leaf

	s.catFolderMu.Lock()
	if entry, ok := s.catFolders[cacheKey]; ok && entry.cid != "" && now.Before(entry.expiresAt) {
		s.catFolderMu.Unlock()
		return entry.cid, leaf
	}
	s.catFolderMu.Unlock()

	if ctx.Err() != nil || s.isCloud115CircuitOpen() {
		return baseCID, ""
	}

	s.catFolderMu.Lock()
	if entry, ok := s.catFolders[cacheKey]; ok && entry.cid != "" && now.Before(entry.expiresAt) {
		s.catFolderMu.Unlock()
		return entry.cid, leaf
	}
	if inflight, ok := s.catInflight[cacheKey]; ok {
		s.catFolderMu.Unlock()
		select {
		case <-inflight.done:
			if inflight.cid != "" {
				return inflight.cid, inflight.leaf
			}
			return baseCID, ""
		case <-ctx.Done():
			return baseCID, ""
		}
	}
	call := &cloud115CatCall{done: make(chan struct{})}
	if s.catInflight == nil {
		s.catInflight = make(map[string]*cloud115CatCall)
	}
	s.catInflight[cacheKey] = call
	s.catFolderMu.Unlock()

	resolvedCID, resolvedLeaf := s.lookupOrCreateCategoryFolder(ctx, baseCID, leaf)
	call.cid = resolvedCID
	call.leaf = resolvedLeaf

	s.catFolderMu.Lock()
	if resolvedLeaf != "" && resolvedCID != "" {
		if s.catFolders == nil {
			s.catFolders = make(map[string]cloud115CatEntry)
		}
		s.catFolders[cacheKey] = cloud115CatEntry{cid: resolvedCID, expiresAt: s.nowFn().Add(cloud115CategoryCacheTTL)}
	}
	delete(s.catInflight, cacheKey)
	close(call.done)
	s.catFolderMu.Unlock()

	if resolvedLeaf != "" && resolvedCID != "" {
		return resolvedCID, resolvedLeaf
	}
	return baseCID, ""
}

func (s *Service) findCategoryFolder(ctx context.Context, baseCID, leaf string) (string, bool) {
	if ctx.Err() != nil || s.isCloud115CircuitOpen() {
		return "", true
	}
	folders, err := s.cloud115.ListFolders(ctx, baseCID)
	if err != nil {
		if s.shouldAbortCloud115FolderOp(ctx, err) {
			return "", true
		}
	} else {
		for _, f := range folders {
			if strings.EqualFold(strings.TrimSpace(f.Name), leaf) && strings.TrimSpace(f.CID) != "" {
				return strings.TrimSpace(f.CID), false
			}
		}
	}
	if ctx.Err() != nil || s.isCloud115CircuitOpen() {
		return "", true
	}
	if searcher, ok := s.cloud115.(Cloud115FolderSearcher); ok {
		found, sErr := searcher.SearchFolder(ctx, leaf, baseCID)
		if sErr != nil {
			if s.shouldAbortCloud115FolderOp(ctx, sErr) {
				return "", true
			}
		} else if strings.TrimSpace(found) != "" {
			return strings.TrimSpace(found), false
		}
	}
	return "", false
}

func (s *Service) lookupOrCreateCategoryFolder(ctx context.Context, baseCID, leaf string) (string, string) {
	cid, name, _ := s.lookupOrCreateCategoryFolderDetailed(ctx, baseCID, leaf)
	return cid, name
}

func (s *Service) lookupOrCreateCategoryFolderDetailed(ctx context.Context, baseCID, leaf string) (string, string, bool) {
	cid, abort := s.findCategoryFolder(ctx, baseCID, leaf)
	if cid != "" {
		return cid, leaf, false
	}
	if abort {
		return baseCID, "", false
	}
	if creator, ok := s.cloud115.(Cloud115FolderCreator); ok {
		if ctx.Err() != nil || s.isCloud115CircuitOpen() {
			return baseCID, "", false
		}
		createdCID, cErr := creator.CreateFolder(ctx, leaf, baseCID)
		if cErr == nil && strings.TrimSpace(createdCID) != "" {
			return strings.TrimSpace(createdCID), leaf, true
		}
		if s.shouldAbortCloud115FolderOp(ctx, cErr) {
			return baseCID, "", false
		}
		// Re-check in case another process/client created the folder concurrently.
		if cid, _ := s.findCategoryFolder(ctx, baseCID, leaf); cid != "" {
			return cid, leaf, false
		}
	}
	return baseCID, "", false
}

// FormatCloud115TMDBFolderName builds a safe MoviePilot/Emby-recognized anchor
// directory name such as "三傻大闹宝莱坞 (2009) {tmdbid=20453}" so downstream
// organizers lock onto the exact TMDB ID instead of guessing from raw share names.
func FormatCloud115TMDBFolderName(title, year string, tmdbID int64) string {
	if tmdbID <= 0 {
		return ""
	}
	cleanTitle := sanitizeCloud115FolderName(title)
	cleanYear := strings.TrimSpace(year)
	if len(cleanYear) >= 4 {
		cleanYear = cleanYear[:4]
	}
	var b strings.Builder
	if cleanTitle != "" {
		b.WriteString(cleanTitle)
		b.WriteByte(' ')
	}
	if len(cleanYear) == 4 && cleanYear[0] >= '1' && cleanYear[0] <= '2' {
		b.WriteByte('(')
		b.WriteString(cleanYear)
		b.WriteString(") ")
	}
	fmt.Fprintf(&b, "{tmdbid=%d}", tmdbID)
	return strings.TrimSpace(b.String())
}

func sanitizeCloud115FolderName(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(s))
	lastSpace := false
	for _, r := range s {
		switch r {
		case '/', '\\', ':', '*', '?', '"', '<', '>', '|', '\r', '\n', '\t':
			if !lastSpace {
				b.WriteByte(' ')
				lastSpace = true
			}
		default:
			if r == ' ' {
				if !lastSpace {
					b.WriteByte(' ')
					lastSpace = true
				}
			} else {
				b.WriteRune(r)
				lastSpace = false
			}
		}
	}
	out := strings.Trim(strings.TrimSpace(b.String()), ".")
	runes := []rune(out)
	if len(runes) > 80 {
		out = strings.TrimSpace(string(runes[:80]))
	}
	return out
}

// ResolveCloud115PathCID resolves a 115 folder path (e.g. "/115转存/自定义") or
// explicit numeric CID (e.g. "29182736") into a concrete target CID, creating
// missing path segments from root ("0") when supported. Unlike category helpers,
// this method returns an error rather than silently falling back to a default CID
// so callers never report an override path that was not actually routed.
func (s *Service) ResolveCloud115PathCID(ctx context.Context, pathOrCID string) (string, string, error) {
	raw := strings.TrimSpace(pathOrCID)
	if raw == "" {
		return "", "", fmt.Errorf("115 保存目录不能为空")
	}
	if isNumericCloud115CID(raw) {
		if raw == "0" {
			return "", "", fmt.Errorf("无效的 115 目录 CID: 0")
		}
		return raw, raw, nil
	}
	normalized := strings.ReplaceAll(raw, "\\", "/")
	parts := strings.Split(normalized, "/")
	segments := make([]string, 0, len(parts))
	for _, seg := range parts {
		seg = strings.TrimSpace(seg)
		if seg == "" {
			continue
		}
		if seg == "." || seg == ".." {
			return "", "", fmt.Errorf("非法 115 路径段: %q", seg)
		}
		segments = append(segments, seg)
	}
	if len(segments) == 0 {
		return "", "", fmt.Errorf("无效的 115 保存路径: %q", pathOrCID)
	}
	if s == nil || s.cloud115 == nil || !s.cloud115.Configured() {
		return "", "", fmt.Errorf("115 网盘未配置，无法解析自定义目录 %q", pathOrCID)
	}
	curCID := "0"
	for _, seg := range segments {
		nextCID, leaf := s.lookupOrCreateCategoryFolder(ctx, curCID, seg)
		if leaf == "" || strings.TrimSpace(nextCID) == "" || nextCID == curCID {
			return "", "", fmt.Errorf("无法在 115 中定位或创建目录段 %q (path=%q)", seg, "/"+strings.Join(segments, "/"))
		}
		curCID = strings.TrimSpace(nextCID)
	}
	return curCID, "/" + strings.Join(segments, "/"), nil
}

func isNumericCloud115CID(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// ResolveCloud115TMDBFolderCID resolves or creates a "{Title} ({Year}) {tmdbid=X}"
// subfolder under parentCID. Falls back safely to parentCID if tmdbID <= 0 or if
// folder creation fails so transfers are never blocked.
func (s *Service) ResolveCloud115TMDBFolderCID(ctx context.Context, parentCID, title, year string, tmdbID int64) (string, string) {
	cid, name, _ := s.ResolveCloud115TMDBFolderCIDWithCreated(ctx, parentCID, title, year, tmdbID)
	return cid, name
}

// ResolveCloud115TMDBFolderCIDWithCreated resolves or creates the TMDB anchor
// subfolder and reports whether this call newly created the folder.
func (s *Service) ResolveCloud115TMDBFolderCIDWithCreated(ctx context.Context, parentCID, title, year string, tmdbID int64) (string, string, bool) {
	parentCID = strings.TrimSpace(parentCID)
	folderName := FormatCloud115TMDBFolderName(title, year, tmdbID)
	if parentCID == "" || parentCID == "0" || folderName == "" || s.cloud115 == nil || !s.cloud115.Configured() ||
		ctx.Err() != nil || s.isCloud115CircuitOpen() {
		return parentCID, "", false
	}
	resolvedCID, resolvedName, created := s.lookupOrCreateCategoryFolderDetailed(ctx, parentCID, folderName)
	if resolvedName != "" && resolvedCID != "" {
		return resolvedCID, resolvedName, created
	}
	return parentCID, "", false
}

// CleanupEmptyCloud115Folder safely removes a folder that was newly created
// during the current operation ONLY when ctx is not canceled, the caller
// confirmed a definite pre-submit failure, AND IsDirStrictlyEmpty confirms
// (true, nil). Pre-existing, non-empty, or unverifiable folders are never removed.
func (s *Service) CleanupEmptyCloud115Folder(ctx context.Context, parentCID, folderCID string) {
	if ctx == nil || ctx.Err() != nil {
		return
	}
	parentCID = strings.TrimSpace(parentCID)
	folderCID = strings.TrimSpace(folderCID)
	if s == nil || s.cloud115 == nil || !s.cloud115.Configured() || s.dryRun ||
		parentCID == "" || folderCID == "" || folderCID == "0" || folderCID == parentCID {
		return
	}
	deleter, ok := s.cloud115.(Cloud115FolderDeleter)
	if !ok {
		return
	}
	checker, ok := s.cloud115.(Cloud115StrictEmptyDirChecker)
	if !ok {
		return
	}
	empty, err := checker.IsDirStrictlyEmpty(ctx, folderCID)
	if err != nil || !empty || ctx.Err() != nil {
		return
	}
	_ = deleter.DeleteFiles(ctx, parentCID, []string{folderCID})
}

// Cloud115CallbackTarget uses the plugin's default CID or its sole named
// folder. A list without a default needs an explicit choice in the web UI.
func (s *Service) Cloud115CallbackTarget(ctx context.Context, offline bool) (cid, name string, err error) {
	if offline && !s.configBool(ctx, "cloud115", "auto_offline", false) {
		return "", "", fmt.Errorf("%w: 115 自动离线下载未开启", ErrInvalidArgument)
	}
	return s.cloud115Target(ctx, offline)
}

func (s *Service) cloud115Target(ctx context.Context, offline bool) (cid, name string, err error) {
	def, err := s.GetPlugin(ctx, "cloud115")
	if err != nil {
		return "", "", err
	}
	if !def.Enabled {
		return "", "", ErrPluginDisabled
	}
	row, err := s.store.getRawConfig(ctx, "cloud115")
	if err != nil {
		return "", "", err
	}
	get := func(key string) string {
		value, _ := row.Config[key].(string)
		return strings.TrimSpace(value)
	}
	folders := get("folders")
	cid = get("target_cid")
	if offline {
		if offlineFolders := get("offline_folders"); offlineFolders != "" {
			folders = offlineFolders
			cid = ""
		}
	}

	choices := make(map[string]string)
	for _, entry := range strings.Split(folders, ",") {
		folderName, folderCID, ok := strings.Cut(entry, ":")
		if ok && strings.TrimSpace(folderCID) != "" {
			choices[strings.TrimSpace(folderCID)] = strings.TrimSpace(folderName)
		}
	}
	if cid == "" || cid == "0" {
		switch len(choices) {
		case 0:
			if folders != "" {
				return "", "", fmt.Errorf("%w: 115 目标文件夹格式无效", ErrInvalidArgument)
			}
			cid = "0"
		case 1:
			for onlyCID := range choices {
				cid = onlyCID
			}
		default:
			return "", "", fmt.Errorf("%w: 请配置唯一的 115 目标文件夹或默认目录 CID", ErrInvalidArgument)
		}
	}
	name = choices[cid]
	if cid == "0" {
		name = "根目录"
	}
	return cid, name, nil
}
