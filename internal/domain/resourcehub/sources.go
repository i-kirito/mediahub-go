package resourcehub

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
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
}

var defaultSitePriority = map[string]int{
	"sidhub": 40, "hhkan": 50, "mikan": 60, "dian115": 70, "guanying": 80, "wn4k": 90,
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
	if err := st.migrateLegacyHHKanTx(ctx, tx); err != nil {
		return err
	}
	return tx.Commit()
}

func isNoSuchTableErr(err error) bool {
	if err == nil {
		return false
	}
	return strings.Contains(strings.ToLower(err.Error()), "no such table")
}

// migrateLegacyHHKanTx idempotently migrates hhkan settings from subscription_legacy_sources
// and plugin_state/plugin_configs into resource_provider_configs, then removes any legacy
// subscription_legacy_sources row for hhkan so ListSources() never returns duplicates.
func (st *store) migrateLegacyHHKanTx(ctx context.Context, tx *sql.Tx) error {
	var (
		hasLegacy       bool
		legacyEnabled   bool
		legacyPriority  = defaultSitePriority["hhkan"]
		legacyMaxCredit int
	)
	var legEnInt int
	err := tx.QueryRowContext(ctx, `
		SELECT enabled, priority, max_credit
		FROM subscription_legacy_sources
		WHERE source_key = 'hhkan'
	`).Scan(&legEnInt, &legacyPriority, &legacyMaxCredit)
	if err == nil {
		hasLegacy = true
		legacyEnabled = legEnInt != 0
	} else if !errors.Is(err, sql.ErrNoRows) && !isNoSuchTableErr(err) {
		return fmt.Errorf("resourcehub migrate hhkan legacy read: %w", err)
	}

	var (
		hasPluginState bool
		pluginEnabled  bool
		mergedCfg      = map[string]any{}
		hasStateCfg    bool
	)
	var psEnInt int
	var psCfgJSON string
	err = tx.QueryRowContext(ctx, `
		SELECT enabled, COALESCE(config, '')
		FROM plugin_state
		WHERE plugin_id = 'hhkan'
	`).Scan(&psEnInt, &psCfgJSON)
	if err == nil {
		hasPluginState = true
		pluginEnabled = psEnInt != 0
		if strings.TrimSpace(psCfgJSON) != "" {
			var m map[string]any
			if json.Unmarshal([]byte(psCfgJSON), &m) == nil && len(m) > 0 {
				hasStateCfg = true
				for k, v := range m {
					mergedCfg[k] = v
				}
			}
		}
	} else if !errors.Is(err, sql.ErrNoRows) && !isNoSuchTableErr(err) {
		return fmt.Errorf("resourcehub migrate hhkan plugin_state read: %w", err)
	}

	var (
		hasPluginCfg bool
		pcCfgJSON    string
		pcUpdatedBy  string
	)
	err = tx.QueryRowContext(ctx, `
		SELECT COALESCE(config_json, ''), COALESCE(updated_by, '')
		FROM plugin_configs
		WHERE plugin_id = 'hhkan'
	`).Scan(&pcCfgJSON, &pcUpdatedBy)
	if err == nil {
		hasPluginCfg = true
		if strings.TrimSpace(pcCfgJSON) != "" {
			var m map[string]any
			if json.Unmarshal([]byte(pcCfgJSON), &m) == nil && m != nil {
				if strings.EqualFold(strings.TrimSpace(pcUpdatedBy), "system") && hasStateCfg {
					for k, v := range m {
						if _, exists := mergedCfg[k]; !exists {
							mergedCfg[k] = v
						}
					}
				} else {
					for k, v := range m {
						mergedCfg[k] = v
					}
				}
			}
		}
	} else if !errors.Is(err, sql.ErrNoRows) && !isNoSuchTableErr(err) {
		return fmt.Errorf("resourcehub migrate hhkan plugin_configs read: %w", err)
	}

	// Only write into resource_provider_configs when hhkan row is newly seeded / unmodified (created_at == updated_at).
	var createdAt, updatedAt string
	rowErr := tx.QueryRowContext(ctx, `
		SELECT created_at, updated_at
		FROM resource_provider_configs
		WHERE provider_key = 'hhkan'
	`).Scan(&createdAt, &updatedAt)
	if rowErr == nil && createdAt == updatedAt && (hasLegacy || hasPluginState || hasPluginCfg) {
		migratedEnabled := false
		switch {
		case hasPluginState && hasLegacy:
			migratedEnabled = pluginEnabled && legacyEnabled
		case hasPluginState:
			migratedEnabled = pluginEnabled
		case hasLegacy:
			migratedEnabled = legacyEnabled
		}

		rawBase, _ := mergedCfg["base_url"].(string)
		migratedBase := normalizeHHKanBaseURL(rawBase)
		extra := parseHHKanExtra(mergedCfg)
		extraJSON, _ := json.Marshal(extra.toMap())

		var appTokenEnc string
		if rawTok, _ := mergedCfg["token"].(string); strings.TrimSpace(rawTok) != "" {
			tok := strings.TrimSpace(rawTok)
			switch {
			case strings.HasPrefix(tok, encPrefix):
				// Prefer decrypting with the legacy plugins-config key; fall back to resourcehub's cipher.
				var (
					plain     string
					decrypted bool
				)
				if st.legacyPluginCipher.hasKey {
					if p, ok := st.legacyPluginCipher.decrypt(tok); ok && strings.TrimSpace(p) != "" {
						plain = strings.TrimSpace(p)
						decrypted = true
					}
				}
				if !decrypted {
					if p, ok := st.cipher.decrypt(tok); ok && strings.TrimSpace(p) != "" {
						plain = strings.TrimSpace(p)
						decrypted = true
					}
				}
				if decrypted {
					if enc, encErr := st.cipher.encrypt(plain); encErr == nil {
						appTokenEnc = enc
					}
				}
			case strings.HasPrefix(tok, "ENC2:"):
				// Legacy Python ciphertext cannot be decrypted by resourcehub key; skip safely.
			default:
				if enc, encErr := st.cipher.encrypt(tok); encErr == nil {
					appTokenEnc = enc
				}
			}
		}

		enabledInt := 0
		if migratedEnabled {
			enabledInt = 1
		}
		migratedAt := st.nowFn().Format(time.RFC3339Nano)
		if migratedAt == createdAt {
			migratedAt = st.nowFn().Add(time.Nanosecond).Format(time.RFC3339Nano)
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE resource_provider_configs
			SET enabled = ?,
			    priority = ?,
			    max_credit = ?,
			    base_url = ?,
			    app_token_enc = CASE WHEN ? != '' THEN ? ELSE app_token_enc END,
			    extra_json = ?,
			    updated_at = ?
			WHERE provider_key = 'hhkan' AND created_at = updated_at
		`, enabledInt, legacyPriority, legacyMaxCredit, migratedBase, appTokenEnc, appTokenEnc, string(extraJSON), migratedAt); err != nil {
			return fmt.Errorf("resourcehub migrate hhkan update: %w", err)
		}
	}

	// Always purge any legacy subscription_legacy_sources row for hhkan so ListSources() never duplicates it.
	if _, err := tx.ExecContext(ctx, `DELETE FROM subscription_legacy_sources WHERE source_key = 'hhkan'`); err != nil && !isNoSuchTableErr(err) {
		return fmt.Errorf("resourcehub purge legacy hhkan source: %w", err)
	}
	return nil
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
