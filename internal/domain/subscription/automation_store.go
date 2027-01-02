package subscription

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
)

const migrationCompletedToWashPending = "202604_completed_to_wash_pending_v1"

func validContentSource(source string) bool {
	switch source {
	case "manual", "popular", "mp_import", "request", "gap_autofill", "fbz_subscription":
		return true
	}
	return false
}

func (st *Store) ensureAutomationSchema(ctx context.Context) error {
	var ddl string
	if err := st.writer.QueryRowContext(ctx, "SELECT sql FROM sqlite_schema WHERE name = 'content_subscriptions'").Scan(&ddl); err != nil {
		return err
	}

	const oldTagsV1 = "source_tag IN ('manual', 'popular', 'mp_import')"
	const oldTagsV2 = "source_tag IN ('manual', 'popular', 'mp_import', 'request', 'gap_autofill')"
	const newTags = "source_tag IN ('manual', 'popular', 'mp_import', 'request', 'gap_autofill', 'fbz_subscription')"
	const oldStatuses = "status IN ('active', 'paused', 'completed')"
	const newStatuses = "status IN ('active', 'paused', 'wash_pending', 'completed')"

	needTagRebuild := !strings.Contains(ddl, newTags)
	matchedOldTags := ""
	if needTagRebuild {
		switch {
		case strings.Contains(ddl, oldTagsV2):
			matchedOldTags = oldTagsV2
		case strings.Contains(ddl, oldTagsV1):
			matchedOldTags = oldTagsV1
		default:
			return fmt.Errorf("content_subscriptions: unexpected source_tag constraint")
		}
	}
	needStatusRebuild := !strings.Contains(ddl, newStatuses)
	if needStatusRebuild && !strings.Contains(ddl, oldStatuses) {
		return fmt.Errorf("content_subscriptions: unexpected status constraint")
	}

	needRebuild := needTagRebuild || needStatusRebuild
	if needRebuild {
		if err := st.upgradeContentSubscriptionsSchema(ctx, ddl, needTagRebuild, matchedOldTags, newTags, needStatusRebuild, oldStatuses, newStatuses); err != nil {
			return err
		}
	} else {
		for _, column := range []string{"external_ref", "next_check_at", "last_provider", "requester_name"} {
			if !strings.Contains(ddl, column+" TEXT") {
				if _, err := st.writer.ExecContext(ctx, "ALTER TABLE content_subscriptions ADD COLUMN "+column+" TEXT NOT NULL DEFAULT ''"); err != nil {
					return err
				}
			}
		}
	}

	tx, err := st.writer.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	for _, stmt := range []string{
		`CREATE TABLE IF NOT EXISTS subscription_auto_config (
			id INTEGER PRIMARY KEY CHECK (id = 1),
			enabled INTEGER NOT NULL DEFAULT 0,
			interval_minutes INTEGER NOT NULL DEFAULT 30,
			max_per_run INTEGER NOT NULL DEFAULT 10,
			cooldown_minutes INTEGER NOT NULL DEFAULT 120
		)`,
		`INSERT OR IGNORE INTO subscription_auto_config (id) VALUES (1)`,
		`CREATE TABLE IF NOT EXISTS subscription_request_links (
			external_ref TEXT NOT NULL,
			subscription_id INTEGER NOT NULL REFERENCES content_subscriptions(id) ON DELETE CASCADE,
			episodes_json TEXT NOT NULL DEFAULT '[]',
			ready INTEGER NOT NULL DEFAULT 0,
			fulfilled INTEGER NOT NULL DEFAULT 0,
			PRIMARY KEY (external_ref, subscription_id)
		)`,
		`CREATE INDEX IF NOT EXISTS idx_subscription_request_links_sub ON subscription_request_links(subscription_id)`,
		`CREATE TABLE IF NOT EXISTS subscription_fbz_links (
			fbz_sub_id TEXT NOT NULL,
			subscription_id INTEGER NOT NULL REFERENCES content_subscriptions(id) ON DELETE CASCADE,
			plugin_id TEXT NOT NULL DEFAULT '',
			fbz_enabled INTEGER NOT NULL DEFAULT 1,
			fbz_last_status TEXT NOT NULL DEFAULT '',
			fbz_last_message TEXT NOT NULL DEFAULT '',
			pending_action TEXT NOT NULL DEFAULT '',
			fbz_fulfilled_at TEXT NOT NULL DEFAULT '',
			synced_at TEXT NOT NULL DEFAULT '',
			PRIMARY KEY (fbz_sub_id, subscription_id)
		)`,
		`CREATE INDEX IF NOT EXISTS idx_subscription_fbz_links_sub ON subscription_fbz_links(subscription_id)`,
		`CREATE TABLE IF NOT EXISTS subscription_fbz_pending_deletes (
			fbz_sub_id TEXT PRIMARY KEY,
			created_at TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE TABLE IF NOT EXISTS subscription_migrations (
			name TEXT PRIMARY KEY,
			applied_at TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE TABLE IF NOT EXISTS subscription_wash_config (
			id INTEGER PRIMARY KEY CHECK (id = 1),
			enabled INTEGER NOT NULL DEFAULT 0,
			source TEXT NOT NULL DEFAULT 'cloud_first',
			target_quality TEXT NOT NULL DEFAULT '4k',
			interval_minutes INTEGER NOT NULL DEFAULT 180,
			max_per_run INTEGER NOT NULL DEFAULT 10,
			updated_at TEXT NOT NULL DEFAULT ''
		)`,
		`INSERT OR IGNORE INTO subscription_wash_config (id) VALUES (1)`,
	} {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return err
		}
	}

	hasPendingAction := false
	hasFBZFulfilledAt := false
	infoRows, err := tx.QueryContext(ctx, `PRAGMA table_info(subscription_fbz_links)`)
	if err != nil {
		return err
	}
	for infoRows.Next() {
		var cid, notNull, pk int
		var name, colType string
		var dflt sql.NullString
		if err := infoRows.Scan(&cid, &name, &colType, &notNull, &dflt, &pk); err != nil {
			infoRows.Close()
			return err
		}
		if strings.EqualFold(name, "pending_action") {
			hasPendingAction = true
		}
		if strings.EqualFold(name, "fbz_fulfilled_at") {
			hasFBZFulfilledAt = true
		}
	}
	if err := infoRows.Err(); err != nil {
		infoRows.Close()
		return err
	}
	if err := infoRows.Close(); err != nil {
		return err
	}
	if !hasPendingAction {
		if _, err := tx.ExecContext(ctx, `ALTER TABLE subscription_fbz_links ADD COLUMN pending_action TEXT NOT NULL DEFAULT ''`); err != nil {
			return err
		}
	}
	if !hasFBZFulfilledAt {
		if _, err := tx.ExecContext(ctx, `ALTER TABLE subscription_fbz_links ADD COLUMN fbz_fulfilled_at TEXT NOT NULL DEFAULT ''`); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE subscription_fbz_links
		SET fbz_fulfilled_at = synced_at
		WHERE LOWER(TRIM(fbz_last_status)) IN ('fulfilled', 'transferred', 'completed', 'in_progress', 'processing', 'saving')
		  AND fbz_fulfilled_at = ''
		  AND synced_at != ''
	`); err != nil {
		return err
	}

	if err := st.migrateCompletedToWashPendingTx(ctx, tx); err != nil {
		return err
	}
	if err := st.migrateCompleteTVActiveToWashPendingTx(ctx, tx); err != nil {
		return err
	}

	if err := tx.Commit(); err != nil {
		return err
	}
	return st.ensureAssistantSchema(ctx)
}

func (st *Store) upgradeContentSubscriptionsSchema(
	ctx context.Context,
	initialDDL string,
	needTagRebuild bool, oldTags, newTags string,
	needStatusRebuild bool, oldStatuses, newStatuses string,
) error {
	// Per SQLite's 12-step ALTER TABLE procedure, PRAGMA foreign_keys MUST be
	// toggled outside a transaction on a dedicated connection so DROP TABLE
	// does not fail or cascade-delete referencing rows in subscription_request_links.
	conn, err := st.writer.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()

	var fkEnabled int
	if err := conn.QueryRowContext(ctx, "PRAGMA foreign_keys").Scan(&fkEnabled); err != nil {
		return fmt.Errorf("query foreign_keys pragma: %w", err)
	}
	if fkEnabled != 0 {
		if _, err := conn.ExecContext(ctx, "PRAGMA foreign_keys = OFF"); err != nil {
			return fmt.Errorf("disable foreign_keys for content_subscriptions rebuild: %w", err)
		}
		defer func() {
			_, _ = conn.ExecContext(context.WithoutCancel(ctx), "PRAGMA foreign_keys = ON")
		}()
	}

	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	for _, column := range []string{"external_ref", "next_check_at", "last_provider", "requester_name"} {
		if !strings.Contains(initialDDL, column+" TEXT") {
			if _, err := tx.ExecContext(ctx, "ALTER TABLE content_subscriptions ADD COLUMN "+column+" TEXT NOT NULL DEFAULT ''"); err != nil {
				return err
			}
		}
	}

	var replacements [][2]string
	if needTagRebuild {
		replacements = append(replacements, [2]string{oldTags, newTags})
	}
	if needStatusRebuild {
		replacements = append(replacements, [2]string{oldStatuses, newStatuses})
	}
	if err := rebuildContentSubscriptions(ctx, tx, replacements); err != nil {
		return err
	}

	if err := checkContentSubscriptionForeignKeys(ctx, tx); err != nil {
		return err
	}
	return tx.Commit()
}

func checkContentSubscriptionForeignKeys(ctx context.Context, tx *sql.Tx) error {
	tables := []string{"content_subscriptions"}
	for _, refTable := range []string{
		"subscription_request_links",
		"subscription_fbz_links",
		"subscription_lifecycle_states",
		"subscription_completion_snapshots",
		"subscription_episode_volatility",
		"subscription_deleted_fingerprints",
		"subscription_recognition_audits",
	} {
		var exists int
		if err := tx.QueryRowContext(
			ctx,
			`SELECT COUNT(1) FROM sqlite_schema WHERE type = 'table' AND name = ?`,
			refTable,
		).Scan(&exists); err != nil {
			return fmt.Errorf("check %s table existence: %w", refTable, err)
		}
		if exists > 0 {
			tables = append(tables, refTable)
		}
	}

	for _, table := range tables {
		rows, err := tx.QueryContext(ctx, "PRAGMA foreign_key_check("+table+")")
		if err != nil {
			return fmt.Errorf("foreign_key_check(%s) after content_subscriptions rebuild: %w", table, err)
		}
		hasFKViolation := rows.Next()
		rowsErr := rows.Err()
		closeErr := rows.Close()
		if rowsErr != nil {
			return fmt.Errorf("foreign_key_check(%s) rows error: %w", table, rowsErr)
		}
		if closeErr != nil {
			return fmt.Errorf("foreign_key_check(%s) close rows: %w", table, closeErr)
		}
		if hasFKViolation {
			return fmt.Errorf("content_subscriptions rebuild violated foreign key constraints on %s", table)
		}
	}
	return nil
}

func (st *Store) migrateCompletedToWashPendingTx(ctx context.Context, tx *sql.Tx) error {
	var applied int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(1) FROM subscription_migrations WHERE name = ?`, migrationCompletedToWashPending).Scan(&applied); err != nil {
		return fmt.Errorf("check subscription migration %s: %w", migrationCompletedToWashPending, err)
	}
	if applied > 0 {
		return nil
	}
	now := st.nowText()
	if _, err := tx.ExecContext(ctx, `
		UPDATE content_subscriptions
		SET status = ?, enabled = 0, next_check_at = '', updated_at = ?
		WHERE status = ?
	`, StatusWashPending, now, StatusCompleted); err != nil {
		return fmt.Errorf("migrate completed subscriptions to wash_pending: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO subscription_migrations (name, applied_at) VALUES (?, ?)
	`, migrationCompletedToWashPending, now); err != nil {
		return fmt.Errorf("record subscription migration %s: %w", migrationCompletedToWashPending, err)
	}
	return nil
}

// migrateCompleteTVActiveToWashPendingTx idempotently converges any active TV
// subscription whose downloaded episodes already cover start_episode..total_episodes
// into wash_pending without touching paused, completed, undetermined-total rows,
// or rows protected by active guard_veto / download_pending lifecycle states.
func (st *Store) migrateCompleteTVActiveToWashPendingTx(ctx context.Context, tx *sql.Tx) error {
	var hasLifecycle int
	_ = tx.QueryRowContext(ctx, `SELECT COUNT(1) FROM sqlite_schema WHERE type = 'table' AND name = 'subscription_lifecycle_states'`).Scan(&hasLifecycle)
	query := `
		SELECT id, start_episode, total_episodes, downloaded_episodes_json
		FROM content_subscriptions
		WHERE media_type = 'tv' AND status = ? AND total_episodes > 0
	`
	if hasLifecycle > 0 {
		query = `
			SELECT c.id, c.start_episode, c.total_episodes, c.downloaded_episodes_json
			FROM content_subscriptions c
			LEFT JOIN subscription_lifecycle_states ls ON ls.subscription_id = c.id
			WHERE c.media_type = 'tv' AND c.status = ? AND c.total_episodes > 0
			  AND COALESCE(ls.pending_sources_json, '[]') NOT LIKE '%"guard_veto"%'
			  AND COALESCE(ls.pending_sources_json, '[]') NOT LIKE '%"download_pending"%'
		`
	}
	rows, err := tx.QueryContext(ctx, query, StatusActive)
	if err != nil {
		return fmt.Errorf("scan active tv subscriptions for wash_pending migration: %w", err)
	}
	var toMigrate []int64
	for rows.Next() {
		var id int64
		var startEp, totalEp int
		var dlJSON string
		if scanErr := rows.Scan(&id, &startEp, &totalEp, &dlJSON); scanErr != nil {
			rows.Close()
			return scanErr
		}
		var downloaded []int
		if strings.TrimSpace(dlJSON) != "" {
			_ = json.Unmarshal([]byte(dlJSON), &downloaded)
		}
		if isTVEpisodesComplete(startEp, totalEp, downloaded) {
			toMigrate = append(toMigrate, id)
		}
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(toMigrate) == 0 {
		return nil
	}
	now := st.nowText()
	for _, id := range toMigrate {
		if _, err := tx.ExecContext(ctx, `
			UPDATE content_subscriptions
			SET status = ?, enabled = 0, next_check_at = '', last_error = '', updated_at = ?
			WHERE id = ? AND status = ?
		`, StatusWashPending, now, id, StatusActive); err != nil {
			return fmt.Errorf("migrate complete active tv subscription %d to wash_pending: %w", id, err)
		}
	}
	return nil
}

func rebuildContentSubscriptions(ctx context.Context, tx *sql.Tx, replacements [][2]string) error {
	var ddl string
	if err := tx.QueryRowContext(ctx, "SELECT sql FROM sqlite_schema WHERE name = 'content_subscriptions'").Scan(&ddl); err != nil {
		return err
	}
	var sequence int64
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT seq FROM sqlite_sequence WHERE name = 'content_subscriptions'), 0)`).Scan(&sequence); err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, `SELECT sql FROM sqlite_schema
		WHERE tbl_name = 'content_subscriptions' AND type IN ('index', 'trigger') AND sql IS NOT NULL`)
	if err != nil {
		return err
	}
	var definitions []string
	for rows.Next() {
		var definition string
		if err := rows.Scan(&definition); err != nil {
			rows.Close()
			return err
		}
		definitions = append(definitions, definition)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	start := strings.IndexByte(ddl, '(')
	if start < 0 {
		return fmt.Errorf("content_subscriptions: invalid schema")
	}
	newBody := ddl[start:]
	for _, rep := range replacements {
		newBody = strings.Replace(newBody, rep[0], rep[1], 1)
	}
	statements := []string{
		"CREATE TABLE content_subscriptions_new " + newBody,
		"INSERT INTO content_subscriptions_new SELECT * FROM content_subscriptions",
		"DROP TABLE content_subscriptions",
		"ALTER TABLE content_subscriptions_new RENAME TO content_subscriptions",
	}
	for _, stmt := range append(statements, definitions...) {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("rebuild content_subscriptions: %w", err)
		}
	}
	if sequence > 0 {
		if _, err := tx.ExecContext(ctx, `INSERT INTO sqlite_sequence(name, seq)
			SELECT 'content_subscriptions', ? WHERE NOT EXISTS (SELECT 1 FROM sqlite_sequence WHERE name = 'content_subscriptions')`, sequence); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE sqlite_sequence SET seq = MAX(seq, ?) WHERE name = 'content_subscriptions'", sequence); err != nil {
			return err
		}
	}
	return nil
}
