package resourcehub

import (
	"context"
	"fmt"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	defaultVerifyRetries  = 3
	defaultVerifyInterval = 1500 * time.Millisecond
)

// CloudFileEntry is a minimal representation of a file inside a 115 target directory.
type CloudFileEntry struct {
	FileID   string
	Name     string
	Size     int64
	PickCode string
	IsDir    bool
}

// OfflineTaskEntry represents a 115 cloud offline download task status entry.
type OfflineTaskEntry struct {
	InfoHash string
	Name     string
	URL      string
	Status   int     // 2 = completed in 115 offline API
	Percent  float64 // 100 = completed
	FileID   string
}

// CloudFileLister lists files inside a 115 target folder CID.
type CloudFileLister interface {
	ListTargetFiles(ctx context.Context, targetCID string, limit int) ([]CloudFileEntry, error)
}

// OfflineTaskLister queries current 115 cloud offline download tasks.
type OfflineTaskLister interface {
	ListOfflineTasks(ctx context.Context) ([]OfflineTaskEntry, error)
}

// ShareVerifyRequest configures post-transfer verification for a 115 share transfer.
type ShareVerifyRequest struct {
	TargetCID       string
	SelectedFileIDs []string
	ExpectedSizes   map[string]int64
	ExpectedNames   []string
	Season          int
	Episode         int
	ShowTitle       string
}

// ShareTransferVerifier verifies that files from a 115 share transfer actually landed
// in targetCID, prioritizing selected_file_ids + file_size and (season, episode)
// over fragile title matching (so English filenames are not rejected under Chinese titles).
type ShareTransferVerifier struct {
	lister   CloudFileLister
	retries  int
	interval time.Duration
}

// NewShareTransferVerifier creates a ShareTransferVerifier with default retries=3, interval=1.5s.
func NewShareTransferVerifier(lister CloudFileLister, retries int, interval time.Duration) *ShareTransferVerifier {
	if retries <= 0 {
		retries = defaultVerifyRetries
	}
	if interval <= 0 {
		interval = defaultVerifyInterval
	}
	return &ShareTransferVerifier{lister: lister, retries: retries, interval: interval}
}

func (v *ShareTransferVerifier) Verify(ctx context.Context, req ShareVerifyRequest) VerificationResult {
	start := time.Now()
	if v == nil || v.lister == nil {
		return VerificationResult{Verified: false, Method: "not_found", Message: "未配置 115 目录核验器"}
	}

	wantIDs := map[string]struct{}{}
	for _, id := range req.SelectedFileIDs {
		if t := strings.TrimSpace(id); t != "" {
			wantIDs[t] = struct{}{}
		}
	}

	for attempt := 1; attempt <= v.retries; attempt++ {
		files, err := v.lister.ListTargetFiles(ctx, req.TargetCID, 200)
		if err == nil && len(files) > 0 {
			// Priority 1: exact selected_file_ids (+ optional file_size validation)
			if len(wantIDs) > 0 {
				var matched []string
				for _, f := range files {
					if _, ok := wantIDs[strings.TrimSpace(f.FileID)]; !ok {
						continue
					}
					if expSize, hasSize := req.ExpectedSizes[f.FileID]; hasSize && expSize > 0 && f.Size > 0 && f.Size != expSize {
						continue
					}
					matched = append(matched, firstNonEmpty(f.Name, f.FileID))
				}
				if len(matched) > 0 {
					return VerificationResult{
						Verified:     true,
						Method:       "selected_file_ids",
						Attempts:     attempt,
						MatchedFiles: matched,
						Message:      fmt.Sprintf("已按 selected_file_ids 精确核验入盘（命中 %d 个文件）", len(matched)),
						Elapsed:      time.Since(start),
					}
				}
			}

			// Priority 2: target (season, episode) match — works regardless of CN/EN title mismatch
			if req.Season > 0 && req.Episode > 0 {
				var matched []string
				for _, f := range files {
					if f.IsDir {
						continue
					}
					if matchesSeasonEpisode(f.Name, req.Season, req.Episode) {
						matched = append(matched, f.Name)
					}
				}
				if len(matched) > 0 {
					return VerificationResult{
						Verified:     true,
						Method:       "season_episode",
						Attempts:     attempt,
						MatchedFiles: matched,
						Message:      fmt.Sprintf("已按 S%02dE%02d 精确核验入盘（命中 %d 个文件）", req.Season, req.Episode, len(matched)),
						Elapsed:      time.Since(start),
					}
				}
			}

			// Priority 3: exact expected filename match
			if len(req.ExpectedNames) > 0 {
				var matched []string
				for _, f := range files {
					for _, exp := range req.ExpectedNames {
						if equalNormalizedFilename(f.Name, exp) {
							matched = append(matched, f.Name)
							break
						}
					}
				}
				if len(matched) > 0 {
					return VerificationResult{
						Verified:     true,
						Method:       "exact_filename",
						Attempts:     attempt,
						MatchedFiles: matched,
						Message:      fmt.Sprintf("已按文件名核验入盘（命中 %d 个文件）", len(matched)),
						Elapsed:      time.Since(start),
					}
				}
			}

			// Priority 4: exact file size match (for English file under Chinese show title when IDs changed on copy)
			if len(req.ExpectedSizes) > 0 {
				wantSizeSet := map[int64]struct{}{}
				for _, sz := range req.ExpectedSizes {
					if sz > 0 {
						wantSizeSet[sz] = struct{}{}
					}
				}
				var matched []string
				for _, f := range files {
					if _, ok := wantSizeSet[f.Size]; ok && f.Size > 0 {
						matched = append(matched, f.Name)
					}
				}
				if len(matched) > 0 {
					return VerificationResult{
						Verified:     true,
						Method:       "size_match",
						Attempts:     attempt,
						MatchedFiles: matched,
						Message:      fmt.Sprintf("已按文件体积精确核验入盘（命中 %d 个文件）", len(matched)),
						Elapsed:      time.Since(start),
					}
				}
			}
		}

		if attempt < v.retries {
			timer := time.NewTimer(v.interval)
			select {
			case <-ctx.Done():
				timer.Stop()
				return VerificationResult{Verified: false, Method: "not_found", Attempts: attempt, Message: "核验被取消", Elapsed: time.Since(start)}
			case <-timer.C:
			}
		}
	}

	return VerificationResult{
		Verified: false,
		Method:   "not_found",
		Attempts: v.retries,
		Message:  fmt.Sprintf("经 %d 次重试未在目标目录确认分享转存文件", v.retries),
		Elapsed:  time.Since(start),
	}
}

// OfflineVerifyRequest configures post-transfer verification for a 115 offline download.
type OfflineVerifyRequest struct {
	TargetCID    string
	SourceURL    string // ed2k:// or magnet:?
	DisplayTitle string
	Season       int
	Episode      int
}

// OfflineTransferVerifier verifies offline downloads by checking exact filename from ED2K/magnet/display name,
// then falling back to completed cloud offline tasks and (season, episode) matching.
type OfflineTransferVerifier struct {
	files    CloudFileLister
	tasks    OfflineTaskLister
	retries  int
	interval time.Duration
}

// NewOfflineTransferVerifier creates an OfflineTransferVerifier with default retries=3, interval=1.5s.
func NewOfflineTransferVerifier(files CloudFileLister, tasks OfflineTaskLister, retries int, interval time.Duration) *OfflineTransferVerifier {
	if retries <= 0 {
		retries = defaultVerifyRetries
	}
	if interval <= 0 {
		interval = defaultVerifyInterval
	}
	return &OfflineTransferVerifier{files: files, tasks: tasks, retries: retries, interval: interval}
}

func (v *OfflineTransferVerifier) Verify(ctx context.Context, req OfflineVerifyRequest) VerificationResult {
	start := time.Now()
	if v == nil || (v.files == nil && v.tasks == nil) {
		return VerificationResult{Verified: false, Method: "not_found", Message: "未配置离线入盘核验器"}
	}

	exactName := ExtractExpectedOfflineFilename(req.SourceURL, req.DisplayTitle)
	wantHash := extractMagnetHash(req.SourceURL)

	for attempt := 1; attempt <= v.retries; attempt++ {
		if v.files != nil {
			files, err := v.files.ListTargetFiles(ctx, req.TargetCID, 200)
			if err == nil && len(files) > 0 {
				// Priority 1: exact filename from ED2K/magnet/display name
				if exactName != "" {
					var matched []string
					for _, f := range files {
						if equalNormalizedFilename(f.Name, exactName) {
							matched = append(matched, f.Name)
						}
					}
					if len(matched) > 0 {
						return VerificationResult{
							Verified:     true,
							Method:       "exact_filename",
							Attempts:     attempt,
							MatchedFiles: matched,
							Message:      fmt.Sprintf("已按精确文件名核验离线入盘: %s", matched[0]),
							Elapsed:      time.Since(start),
						}
					}
				}
			}
		}

		// Priority 2: completed cloud offline task check
		if v.tasks != nil {
			tasks, err := v.tasks.ListOfflineTasks(ctx)
			if err == nil {
				for _, tk := range tasks {
					completed := tk.Status == 2 || tk.Percent >= 100
					if !completed {
						continue
					}
					if wantHash != "" && strings.EqualFold(strings.TrimSpace(tk.InfoHash), wantHash) {
						return VerificationResult{
							Verified:     true,
							Method:       "offline_task",
							Attempts:     attempt,
							MatchedFiles: []string{firstNonEmpty(tk.Name, tk.InfoHash)},
							Message:      "云离线任务已完成（按 info_hash 匹配）",
							Elapsed:      time.Since(start),
						}
					}
					if exactName != "" && equalNormalizedFilename(tk.Name, exactName) {
						return VerificationResult{
							Verified:     true,
							Method:       "offline_task",
							Attempts:     attempt,
							MatchedFiles: []string{tk.Name},
							Message:      "云离线任务已完成（按文件名匹配）",
							Elapsed:      time.Since(start),
						}
					}
				}
			}
		}

		// Priority 3: (season, episode) fallback in target directory
		if v.files != nil && req.Season > 0 && req.Episode > 0 {
			files, err := v.files.ListTargetFiles(ctx, req.TargetCID, 200)
			if err == nil {
				var matched []string
				for _, f := range files {
					if !f.IsDir && matchesSeasonEpisode(f.Name, req.Season, req.Episode) {
						matched = append(matched, f.Name)
					}
				}
				if len(matched) > 0 {
					return VerificationResult{
						Verified:     true,
						Method:       "season_episode",
						Attempts:     attempt,
						MatchedFiles: matched,
						Message:      fmt.Sprintf("已按 S%02dE%02d 核验离线入盘（命中 %d 个文件）", req.Season, req.Episode, len(matched)),
						Elapsed:      time.Since(start),
					}
				}
			}
		}

		if attempt < v.retries {
			timer := time.NewTimer(v.interval)
			select {
			case <-ctx.Done():
				timer.Stop()
				return VerificationResult{Verified: false, Method: "not_found", Attempts: attempt, Message: "核验被取消", Elapsed: time.Since(start)}
			case <-timer.C:
			}
		}
	}

	return VerificationResult{
		Verified: false,
		Method:   "not_found",
		Attempts: v.retries,
		Message:  fmt.Sprintf("经 %d 次重试未确认离线文件入盘", v.retries),
		Elapsed:  time.Since(start),
	}
}

var (
	ed2kNameRe    = regexp.MustCompile(`(?i)^ed2k://\|file\|([^|]+)\|`)
	btihHashRe    = regexp.MustCompile(`(?i)xt=urn:btih:([A-Za-z0-9]{32,40})`)
	seasonEpPairR = regexp.MustCompile(`(?i)S(\d{1,2})\s*E(\d{1,3})`)
	epOnlyRe      = regexp.MustCompile(`(?i)(?:^|[\s._\-\[\(])(?:E|EP)(\d{1,3})(?:$|[\s._\-\]\)])`)
)

// ExtractExpectedOfflineFilename extracts the filename from an ED2K link, magnet dn=, or fallback display title.
func ExtractExpectedOfflineFilename(sourceURL, displayTitle string) string {
	trimmed := strings.TrimSpace(sourceURL)
	if m := ed2kNameRe.FindStringSubmatch(trimmed); len(m) == 2 {
		if unesc, err := url.QueryUnescape(m[1]); err == nil && strings.TrimSpace(unesc) != "" {
			return path.Base(strings.TrimSpace(unesc))
		}
		return path.Base(strings.TrimSpace(m[1]))
	}
	if strings.HasPrefix(strings.ToLower(trimmed), "magnet:?") {
		if u, err := url.Parse(trimmed); err == nil {
			if dn := strings.TrimSpace(u.Query().Get("dn")); dn != "" {
				return path.Base(dn)
			}
		}
	}
	return strings.TrimSpace(displayTitle)
}

func extractMagnetHash(sourceURL string) string {
	if m := btihHashRe.FindStringSubmatch(sourceURL); len(m) == 2 {
		return strings.ToLower(m[1])
	}
	return ""
}

func equalNormalizedFilename(a, b string) bool {
	na := strings.ToLower(strings.TrimSpace(path.Base(strings.ReplaceAll(a, "\\", "/"))))
	nb := strings.ToLower(strings.TrimSpace(path.Base(strings.ReplaceAll(b, "\\", "/"))))
	if na == "" || nb == "" {
		return false
	}
	return na == nb
}

func matchesSeasonEpisode(filename string, wantSeason, wantEpisode int) bool {
	if wantSeason <= 0 || wantEpisode <= 0 {
		return false
	}
	for _, m := range seasonEpPairR.FindAllStringSubmatch(filename, -1) {
		if len(m) == 3 {
			s, err1 := strconv.Atoi(m[1])
			e, err2 := strconv.Atoi(m[2])
			if err1 == nil && err2 == nil && s == wantSeason && e == wantEpisode {
				return true
			}
		}
	}
	// If season == 1 and filename uses EP02 without season prefix
	if wantSeason == 1 {
		for _, m := range epOnlyRe.FindAllStringSubmatch(filename, -1) {
			if len(m) == 2 {
				if e, err := strconv.Atoi(m[1]); err == nil && e == wantEpisode {
					return true
				}
			}
		}
	}
	return false
}
