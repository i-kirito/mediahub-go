package plugins

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
)

type quarkQRSession struct {
	Token     string  `json:"token"`
	Status    string  `json:"status"`
	Nickname  string  `json:"nickname,omitempty"`
	CreatedAt float64 `json:"created_at"`
	ExpiresAt float64 `json:"expires_at"`
}

// =========================================================================
// quark115 QR login session & series gap routes
// =========================================================================

// POST /api/plugins/quark115/qr
func (s *Service) handleQuarkQRCreate(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if err := s.compat.ensureSchema(ctx); err != nil {
		writeDomainError(w, err)
		return
	}
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		writeErrorJSON(w, http.StatusInternalServerError, "qr_error", "无法生成二维码令牌")
		return
	}
	token := "qr_" + hex.EncodeToString(raw)
	now := s.nowFn().UTC()
	exp := now.Add(5 * time.Minute)
	sess := quarkQRSession{
		Token:     token,
		Status:    "pending",
		CreatedAt: float64(now.Unix()),
		ExpiresAt: float64(exp.Unix()),
	}

	if s.compat.writer == nil {
		s.compat.mu.Lock()
		s.compat.memQuarkQRSessions[token] = sess
		s.compat.mu.Unlock()
	} else {
		_, err := s.compat.writer.ExecContext(ctx, `
			INSERT INTO quark115_qr_sessions (token, status, nickname, created_at, expires_at)
			VALUES (?, ?, '', ?, ?)
		`, sess.Token, sess.Status, sess.CreatedAt, sess.ExpiresAt)
		if err != nil {
			writeDomainError(w, err)
			return
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"status":     "pending",
		"token":      token,
		"expires_in": 300,
		"image_url":  "/api/plugins/quark115/qr/" + token + "/image",
	})
}

// GET /api/plugins/quark115/qr/{token}
func (s *Service) handleQuarkQRStatus(w http.ResponseWriter, r *http.Request) {
	token := strings.TrimSpace(chi.URLParam(r, "token"))
	if token == "" || !reSafeQRID.MatchString(token) {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "无效的二维码令牌")
		return
	}
	ctx := r.Context()
	if err := s.compat.ensureSchema(ctx); err != nil {
		writeDomainError(w, err)
		return
	}

	var sess quarkQRSession
	var found bool
	if s.compat.reader == nil {
		s.compat.mu.RLock()
		sess, found = s.compat.memQuarkQRSessions[token]
		s.compat.mu.RUnlock()
	} else {
		err := s.compat.reader.QueryRowContext(ctx, `
			SELECT token, status, COALESCE(nickname, ''), created_at, expires_at
			FROM quark115_qr_sessions WHERE token = ?
		`, token).Scan(&sess.Token, &sess.Status, &sess.Nickname, &sess.CreatedAt, &sess.ExpiresAt)
		if err == nil {
			found = true
		} else if !errors.Is(err, sql.ErrNoRows) {
			writeDomainError(w, err)
			return
		}
	}
	if !found {
		writeErrorJSON(w, http.StatusNotFound, "not_found", "二维码已失效或不存在")
		return
	}
	if float64(s.nowFn().UTC().Unix()) > sess.ExpiresAt && sess.Status != "confirmed" {
		writeErrorJSON(w, http.StatusGone, "qr_expired", "二维码已过期，请刷新重试")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"token":    sess.Token,
		"status":   sess.Status,
		"nickname": sess.Nickname,
	})
}

// GET /api/plugins/quark115/series
func (s *Service) handleQuarkSeries(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	items := make([]map[string]any, 0)

	// Best-effort read of missing series gaps if media_gaps table exists in SQLite.
	if s.dbReader != nil {
		rows, err := s.dbReader.QueryContext(ctx, `
			SELECT series_id, COALESCE(series_name, ''), COALESCE(library_name, ''), COALESCE(year, 0),
			       COALESCE(season_number, 0), COALESCE(episode_number, 0)
			FROM media_gaps
			WHERE COALESCE(status, 'missing') != 'ignored'
			ORDER BY series_name ASC, season_number ASC, episode_number ASC
		`)
		if err == nil {
			defer rows.Close()
			type seriesAcc struct {
				id      string
				name    string
				library string
				year    int
				gaps    []map[string]any
			}
			order := make([]string, 0)
			byID := make(map[string]*seriesAcc)
			for rows.Next() {
				var sid, name, lib string
				var year, season, ep int
				if rows.Scan(&sid, &name, &lib, &year, &season, &ep) != nil || strings.TrimSpace(sid) == "" {
					continue
				}
				acc, exists := byID[sid]
				if !exists {
					acc = &seriesAcc{id: sid, name: firstNonEmpty(name, sid), library: lib, year: year, gaps: make([]map[string]any, 0)}
					byID[sid] = acc
					order = append(order, sid)
				}
				if season > 0 && ep > 0 {
					acc.gaps = append(acc.gaps, map[string]any{"s": season, "e": ep})
				}
			}
			for _, sid := range order {
				acc := byID[sid]
				items = append(items, map[string]any{
					"series_id": acc.id,
					"name":      acc.name,
					"library":   acc.library,
					"year":      acc.year,
					"gap_count": len(acc.gaps),
					"gaps":      acc.gaps,
				})
			}
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"items":  items,
		"total":  len(items),
	})
}
