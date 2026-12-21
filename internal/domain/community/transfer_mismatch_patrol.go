package community

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"mediahub-go/internal/gateway/moviepilot"
)

const (
	defaultTransferPatrolMinAge      = 15 * time.Minute
	defaultTransferPatrolMaxAge      = 72 * time.Hour
	defaultTransferPatrolHistorySize = 100
	transferPatrolEventMismatch      = "transfer_tmdb_mismatch"
	transferPatrolEventFailed        = "transfer_failed"
)

var (
	patrolTMDBAnchorRe = regexp.MustCompile(`(?i)[\{\[]\s*tmdb(?:id)?\s*[=:-]\s*(\d+)\s*[\}\]]`)
)

// TransferHistoryClient is the minimal MoviePilot read interface needed by the
// waiting_library transfer mismatch & failure patrol.
type TransferHistoryClient interface {
	Configured() bool
	ListTransferHistory(ctx context.Context, page, count int) ([]moviepilot.TransferHistoryItem, error)
}

type transferMismatchPatrol struct {
	mu     sync.Mutex
	client TransferHistoryClient
	notify func(context.Context, string) error
	minAge time.Duration
}

// AttachTransferMismatchPatrol wires MoviePilot transfer history inspection +
// admin Telegram alerting onto waiting_library (status=7) requests.
func (s *Service) AttachTransferMismatchPatrol(client TransferHistoryClient, notify func(context.Context, string) error) {
	if s == nil {
		return
	}
	s.transferPatrol.mu.Lock()
	s.transferPatrol.client = client
	s.transferPatrol.notify = notify
	if s.transferPatrol.minAge <= 0 {
		s.transferPatrol.minAge = defaultTransferPatrolMinAge
	}
	s.transferPatrol.mu.Unlock()
}

type waitingLibraryCandidate struct {
	TMDBID        int64
	Season        int
	MediaType     string
	Title         string
	OriginalTitle string
	Year          string
	UpdatedAt     time.Time
}

func (s *Service) patrolWaitingLibraryTransfers(ctx context.Context) {
	if s == nil || !s.store.hasSQL() {
		return
	}
	s.transferPatrol.mu.Lock()
	client := s.transferPatrol.client
	notify := s.transferPatrol.notify
	minAge := s.transferPatrol.minAge
	s.transferPatrol.mu.Unlock()
	if client == nil || !client.Configured() || notify == nil {
		return
	}
	if minAge <= 0 {
		minAge = defaultTransferPatrolMinAge
	}

	candidates := s.listWaitingLibraryPatrolCandidates(ctx, minAge)
	if len(candidates) == 0 {
		return
	}

	records, err := client.ListTransferHistory(ctx, 1, defaultTransferPatrolHistorySize)
	if err != nil {
		if s.logger != nil {
			s.logger.WarnRateLimited(ctx, "transfer_patrol:mp_history", "巡检 MoviePilot 整理历史失败", "error", err.Error())
		}
		return
	}
	if len(records) == 0 {
		return
	}

	for _, cand := range candidates {
		s.inspectWaitingCandidateAgainstTransfers(ctx, cand, records, notify)
	}
}

func (s *Service) listWaitingLibraryPatrolCandidates(ctx context.Context, minAge time.Duration) []waitingLibraryCandidate {
	now := s.nowFn().UTC()
	rows, err := s.store.reader.QueryContext(ctx, `
		SELECT mr.tmdb_id, mr.season, mr.media_type, mr.title, mr.year, mr.updated_at,
		       COALESCE(fs.metadata, '')
		FROM media_requests mr
		LEFT JOIN fbz_request_sync_state fs
		       ON fs.tmdb_id = mr.tmdb_id AND fs.ticket_season = mr.season
		WHERE mr.status = ?
		ORDER BY mr.updated_at DESC
		LIMIT 100`, 7)
	if err != nil {
		return nil
	}
	defer rows.Close()

	out := make([]waitingLibraryCandidate, 0)
	for rows.Next() {
		var (
			c          waitingLibraryCandidate
			updatedRaw string
			metaJSON   string
		)
		if err := rows.Scan(&c.TMDBID, &c.Season, &c.MediaType, &c.Title, &c.Year, &updatedRaw, &metaJSON); err != nil {
			continue
		}
		updatedAt := parsePatrolTimestamp(updatedRaw)
		if updatedAt.IsZero() {
			continue
		}
		age := now.Sub(updatedAt)
		if age < minAge || age > defaultTransferPatrolMaxAge {
			continue
		}
		c.UpdatedAt = updatedAt
		if strings.TrimSpace(metaJSON) != "" {
			var meta struct {
				OriginalTitle string `json:"originalTitle"`
			}
			if json.Unmarshal([]byte(metaJSON), &meta) == nil {
				c.OriginalTitle = strings.TrimSpace(meta.OriginalTitle)
			}
		}
		out = append(out, c)
	}
	return out
}

func (s *Service) inspectWaitingCandidateAgainstTransfers(
	ctx context.Context,
	cand waitingLibraryCandidate,
	records []moviepilot.TransferHistoryItem,
	notify func(context.Context, string) error,
) {
	cutoff := cand.UpdatedAt.Add(-5 * time.Minute)
	for _, rec := range records {
		if !isIntakeTransferSource(rec.Src) {
			continue
		}
		recTime := parsePatrolTimestamp(rec.Date)
		if !recTime.IsZero() && recTime.Before(cutoff) {
			continue
		}
		if !transferRecordMatchesCandidate(rec, cand) {
			continue
		}

		// Case 1: Organizer succeeded, but identified a DIFFERENT TMDB ID.
		if rec.Status && rec.TMDBID > 0 && int64(rec.TMDBID) != cand.TMDBID {
			dedupeKey := fmt.Sprintf("mp_transfer:%d:%d", rec.ID, rec.TMDBID)
			if s.hasPatrolEventAlerted(ctx, cand.TMDBID, cand.Season, transferPatrolEventMismatch, dedupeKey) {
				return
			}
			expectedLabel := formatPatrolMediaLabel(cand.Title, cand.Year, cand.TMDBID)
			actualLabel := formatPatrolMediaLabel(rec.Title, rec.Year, int64(rec.TMDBID))
			msg := strings.Join([]string{
				"<b>⚠️ 疑似 TMDB 误识别入库（MediaHub 巡检）</b>",
				"求片期望：" + html.EscapeString(expectedLabel),
				"实际整理：" + html.EscapeString(actualLabel),
				fmt.Sprintf("MP 记录 ID：%d", rec.ID),
				"源路径：" + html.EscapeString(rec.Src),
				"目标路径：" + html.EscapeString(rec.Dest),
			}, "\n")
			_ = notify(ctx, msg)
			s.RecordRequestEvent(ctx, RequestEvent{
				TMDBID:    cand.TMDBID,
				Season:    cand.Season,
				EventType: transferPatrolEventMismatch,
				Source:    "transfer_patrol",
				ActorName: "入库错配巡检",
				Message:   fmt.Sprintf("检测到疑似 TMDB 误识别：期望 %s，实际整理为 %s", expectedLabel, actualLabel),
				Details: map[string]any{
					"dedupe_key":  dedupeKey,
					"transfer_id": rec.ID,
					"actual_tmdb": rec.TMDBID,
					"actual_name": rec.Title,
					"actual_year": rec.Year,
					"src":         rec.Src,
					"dest":        rec.Dest,
				},
			})
			return
		}

		// Case 2: Organizer explicitly failed for this candidate's source file.
		if !rec.Status {
			dedupeKey := fmt.Sprintf("mp_fail:%d", rec.ID)
			if s.hasPatrolEventAlerted(ctx, cand.TMDBID, cand.Season, transferPatrolEventFailed, dedupeKey) {
				return
			}
			expectedLabel := formatPatrolMediaLabel(cand.Title, cand.Year, cand.TMDBID)
			errText := strings.TrimSpace(rec.ErrMsg)
			if errText == "" {
				errText = "MoviePilot 整理返回失败（无详细错误）"
			}
			msg := strings.Join([]string{
				"<b>⚠️ 求片整理入库失败（MediaHub 巡检）</b>",
				"求片目标：" + html.EscapeString(expectedLabel),
				fmt.Sprintf("MP 记录 ID：%d", rec.ID),
				"失败原因：" + html.EscapeString(errText),
				"源路径：" + html.EscapeString(rec.Src),
			}, "\n")
			_ = notify(ctx, msg)
			s.RecordRequestEvent(ctx, RequestEvent{
				TMDBID:    cand.TMDBID,
				Season:    cand.Season,
				EventType: transferPatrolEventFailed,
				Source:    "transfer_patrol",
				ActorName: "入库错配巡检",
				Message:   fmt.Sprintf("MoviePilot 整理失败：%s", errText),
				Details: map[string]any{
					"dedupe_key":  dedupeKey,
					"transfer_id": rec.ID,
					"errmsg":      errText,
					"src":         rec.Src,
				},
			})
			return
		}
	}
}

func (s *Service) hasPatrolEventAlerted(ctx context.Context, tmdbID int64, season int, eventType, dedupeKey string) bool {
	if s == nil || !s.store.hasSQL() {
		return false
	}
	var cnt int
	err := s.store.reader.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM media_request_events
		WHERE tmdb_id = ? AND season = ? AND event_type = ? AND details LIKE ?`,
		tmdbID, season, eventType, "%"+dedupeKey+"%").Scan(&cnt)
	return err == nil && cnt > 0
}

func isIntakeTransferSource(src string) bool {
	s := strings.TrimSpace(src)
	if s == "" {
		return false
	}
	return strings.Contains(s, "115转存") || strings.Contains(s, "/待上传/")
}

func transferRecordMatchesCandidate(rec moviepilot.TransferHistoryItem, cand waitingLibraryCandidate) bool {
	src := strings.TrimSpace(rec.Src)
	if src == "" {
		return false
	}
	// 1. Exact TMDB anchor in source path (highest confidence).
	if m := patrolTMDBAnchorRe.FindStringSubmatch(src); len(m) == 2 {
		if anchoredID, err := strconv.ParseInt(m[1], 10, 64); err == nil && anchoredID > 0 {
			return anchoredID == cand.TMDBID
		}
	}
	// 2. Normalized title or original title match in source path.
	normSrc := normalizePatrolKey(src)
	if normSrc == "" {
		return false
	}
	for _, rawTitle := range []string{cand.Title, cand.OriginalTitle} {
		normTitle := normalizePatrolKey(rawTitle)
		if len([]rune(normTitle)) < 2 {
			continue
		}
		if strings.Contains(normSrc, normTitle) {
			return true
		}
	}
	return false
}

func normalizePatrolKey(raw string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(raw)) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func formatPatrolMediaLabel(title, year string, tmdbID int64) string {
	t := strings.TrimSpace(title)
	if t == "" {
		t = "未知标题"
	}
	if y := strings.TrimSpace(year); y != "" {
		t += " (" + y + ")"
	}
	if tmdbID > 0 {
		t += fmt.Sprintf(" [tmdb:%d]", tmdbID)
	}
	return t
}

func parsePatrolTimestamp(raw string) time.Time {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}
	}
	for _, layout := range []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02 15:04:05",
	} {
		if t, err := time.ParseInLocation(layout, s, time.Local); err == nil {
			return t.UTC()
		}
	}
	return time.Time{}
}
