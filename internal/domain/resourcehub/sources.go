package resourcehub

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"time"
)

// SourceSettings is shared by the unified search dispatcher and admin controls.
type SourceSettings struct {
	Key       string `json:"key"`
	Name      string `json:"name"`
	Enabled   bool   `json:"enabled"`
	Priority  int    `json:"priority"`
	MaxCredit int    `json:"max_credit"`
	Legacy    bool   `json:"legacy"`
}

var legacySources = []SourceSettings{
	{Key: "aiying", Name: "爱影", Enabled: true, Priority: 10, Legacy: true},
	{Key: "hdhive", Name: "影巢", Enabled: true, Priority: 20, Legacy: true},
	{Key: "tg_monitor", Name: "TG", Enabled: true, Priority: 30, Legacy: true},
	{Key: "hhkan", Name: "好好看", Enabled: true, Priority: 50, Legacy: true},
}

var defaultSitePriority = map[string]int{
	"sidhub": 40, "mikan": 60, "dian115": 70, "guanying": 80, "wn4k": 90,
	"framehdr": 100, "quanyibao": 110, "juying": 120, "gimy": 130,
}

func (st *store) ensureSourceSettings(ctx context.Context) error {
	tx, err := st.writer.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS subscription_legacy_sources (
		source_key TEXT PRIMARY KEY,
		enabled INTEGER NOT NULL DEFAULT 1,
		priority INTEGER NOT NULL,
		max_credit INTEGER NOT NULL DEFAULT 0
	)`); err != nil {
		return err
	}
	var existing int
	if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM subscription_legacy_sources").Scan(&existing); err != nil {
		return err
	}
	if existing == 0 {
		for _, seed := range defaultProviderSeeds {
			// A touched SidHub row may represent an explicit disable in the old UI.
			_, err := tx.ExecContext(ctx, `UPDATE resource_provider_configs SET
				priority = CASE WHEN priority = ? THEN ? ELSE priority END,
				enabled = CASE WHEN provider_key = 'sidhub' AND created_at = updated_at THEN 1 ELSE enabled END
				WHERE provider_key = ?`, seed.Priority, defaultSitePriority[seed.Key], seed.Key)
			if err != nil {
				return err
			}
		}
	}
	for _, src := range legacySources {
		if _, err := tx.ExecContext(ctx, "INSERT OR IGNORE INTO subscription_legacy_sources (source_key, priority) VALUES (?, ?)", src.Key, src.Priority); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Service) ListSources(ctx context.Context) ([]SourceSettings, error) {
	if s.store == nil {
		return nil, ErrInvalidArgument
	}
	db := s.store.readDB()
	legacy := make(map[string]string, len(legacySources))
	for _, src := range legacySources {
		legacy[src.Key] = src.Name
	}
	rows, err := db.QueryContext(ctx, `SELECT source_key, '', enabled, priority, max_credit, 1 FROM subscription_legacy_sources
		UNION ALL
		SELECT provider_key, display_name, enabled, priority, max_credit, 0 FROM resource_provider_configs`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var sources []SourceSettings
	for rows.Next() {
		var src SourceSettings
		if err := rows.Scan(&src.Key, &src.Name, &src.Enabled, &src.Priority, &src.MaxCredit, &src.Legacy); err != nil {
			return nil, err
		}
		if src.Legacy {
			src.Name = legacy[src.Key]
		}
		sources = append(sources, src)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	sort.Slice(sources, func(i, j int) bool {
		if sources[i].Priority != sources[j].Priority {
			return sources[i].Priority < sources[j].Priority
		}
		return sources[i].Key < sources[j].Key
	})
	return sources, nil
}

type sourceUpdate struct {
	Key       string `json:"key"`
	Enabled   *bool  `json:"enabled"`
	Priority  *int   `json:"priority"`
	MaxCredit *int   `json:"max_credit"`
}

func (s *Service) updateSources(ctx context.Context, patches []sourceUpdate) error {
	if s.store == nil || len(patches) == 0 || len(patches) > 13 {
		return ErrInvalidArgument
	}
	tx, err := s.store.writer.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, p := range patches {
		if p.Priority != nil && (*p.Priority < 0 || *p.Priority > 9999) || p.MaxCredit != nil && *p.MaxCredit < 0 {
			return ErrInvalidArgument
		}
		var changed int64
		if _, isSite := defaultSitePriority[p.Key]; isSite {
			result, err := tx.ExecContext(ctx, `UPDATE resource_provider_configs SET enabled = COALESCE(?, enabled),
				priority = COALESCE(?, priority), max_credit = COALESCE(?, max_credit), updated_at = ?
				WHERE provider_key = ?`, p.Enabled, p.Priority, p.MaxCredit, s.store.nowFn().UTC().Format(time.RFC3339Nano), p.Key)
			if err != nil {
				return err
			}
			changed, err = result.RowsAffected()
			if err != nil {
				return err
			}
		} else {
			result, err := tx.ExecContext(ctx, `UPDATE subscription_legacy_sources SET enabled = COALESCE(?, enabled),
				priority = COALESCE(?, priority), max_credit = COALESCE(?, max_credit)
				WHERE source_key = ?`, p.Enabled, p.Priority, p.MaxCredit, p.Key)
			if err != nil {
				return err
			}
			changed, err = result.RowsAffected()
			if err != nil {
				return err
			}
		}
		if changed != 1 {
			return fmt.Errorf("%w: 未知资源源", ErrInvalidArgument)
		}
	}
	return tx.Commit()
}

func (s *Service) handleSources(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPut {
		var body struct {
			sourceUpdate
			Items []sourceUpdate `json:"items"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&body); err != nil {
			writeRHError(w, ErrInvalidArgument)
			return
		}
		if body.Key != "" {
			body.Items = append(body.Items, body.sourceUpdate)
		}
		if err := s.updateSources(r.Context(), body.Items); err != nil {
			writeRHError(w, err)
			return
		}
	}
	items, err := s.ListSources(r.Context())
	if err != nil {
		writeRHError(w, err)
		return
	}
	writeRHJSON(w, http.StatusOK, map[string]any{"status": "success", "items": items})
}
