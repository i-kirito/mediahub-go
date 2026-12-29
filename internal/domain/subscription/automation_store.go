package subscription

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
)

func validContentSource(source string) bool {
	switch source {
	case "manual", "popular", "mp_import", "request", "gap_autofill":
		return true
	}
	return false
}

func (st *Store) ensureAutomationSchema(ctx context.Context) error {
	tx, err := st.writer.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var ddl string
	if err := tx.QueryRowContext(ctx, "SELECT sql FROM sqlite_schema WHERE name = 'content_subscriptions'").Scan(&ddl); err != nil {
		return err
	}
	for _, column := range []string{"external_ref", "next_check_at", "last_provider", "requester_name"} {
		if !strings.Contains(ddl, column+" TEXT") {
			if _, err := tx.ExecContext(ctx, "ALTER TABLE content_subscriptions ADD COLUMN "+column+" TEXT NOT NULL DEFAULT ''"); err != nil {
				return err
			}
		}
	}
	const oldTags = "source_tag IN ('manual', 'popular', 'mp_import')"
	const newTags = "source_tag IN ('manual', 'popular', 'mp_import', 'request', 'gap_autofill')"
	if !strings.Contains(ddl, newTags) {
		if !strings.Contains(ddl, oldTags) {
			return fmt.Errorf("content_subscriptions: unexpected source_tag constraint")
		}
		if err := rebuildContentSubscriptions(ctx, tx, oldTags, newTags); err != nil {
			return err
		}
	}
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
	} {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func rebuildContentSubscriptions(ctx context.Context, tx *sql.Tx, oldTags, newTags string) error {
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
	statements := []string{
		"CREATE TABLE content_subscriptions_new " + strings.Replace(ddl[start:], oldTags, newTags, 1),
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
