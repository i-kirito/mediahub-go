package resourcehub

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"mediahub-go/internal/gateway/hhkan"
)

type store struct {
	reader             *sql.DB
	writer             *sql.DB
	cipher             secretCipher
	legacyPluginCipher secretCipher
	nowFn              func() time.Time
}

func newStore(reader, writer *sql.DB, secretKey []byte, nowFn func() time.Time) *store {
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	return &store{
		reader: reader,
		writer: writer,
		cipher: newSecretCipher(secretKey),
		nowFn:  nowFn,
	}
}

type defaultProviderSeed struct {
	Key         string
	DisplayName string
	BaseURL     string
	Mirrors     []string
	Priority    int
}

var defaultProviderSeeds = []defaultProviderSeed{
	{
		Key:         "hhkan",
		DisplayName: "好好看 (HHKan)",
		BaseURL:     "",
		Mirrors:     []string{},
		Priority:    50,
	},
	{
		Key:         "mikan",
		DisplayName: "蜜柑计划 (Mikan)",
		BaseURL:     "https://mikanani.me/",
		Mirrors:     []string{},
		Priority:    10,
	},
	{
		Key:         "guanying",
		DisplayName: "观影 (Guanying)",
		BaseURL:     "https://www.xn--wcv59z.com/",
		Mirrors:     append([]string(nil), defaultGuanyingMirrors...),
		Priority:    20,
	},
	{
		Key:         "wn4k",
		DisplayName: "蜗牛4K (WN4K)",
		BaseURL:     "https://wn4k.com",
		Mirrors:     []string{},
		Priority:    30,
	},
	{
		Key:         "framehdr",
		DisplayName: "帧影 (FrameHDR)",
		BaseURL:     "https://framehdr.com/",
		Mirrors:     []string{},
		Priority:    40,
	},
	{
		Key:         "quanyibao",
		DisplayName: "权益宝 (Quanyibao)",
		BaseURL:     "https://www.quanyibao.com",
		Mirrors:     []string{},
		Priority:    50,
	},
	{
		Key:         "juying",
		DisplayName: "聚影 (Juying)",
		BaseURL:     "https://www.jying.top/",
		Mirrors:     []string{},
		Priority:    60,
	},
	{
		Key:         "sidhub",
		DisplayName: "SeedHub / SidHub",
		BaseURL:     "https://seedog.cc/",
		Mirrors:     append([]string(nil), defaultSidhubMirrors...),
		Priority:    70,
	},
	{
		Key:         "gimy",
		DisplayName: "剧迷 (Gimy)",
		BaseURL:     "https://www.gimy115.top/",
		Mirrors:     []string{},
		Priority:    80,
	},
	{
		Key:         "dian115",
		DisplayName: "癫影 (Dian115 · Cookie)",
		BaseURL:     defaultDian115BaseURL,
		Mirrors:     []string{},
		Priority:    90,
	},
}

func (st *store) EnsureSchema(ctx context.Context) error {
	if st == nil || st.writer == nil {
		return nil
	}
	ddls := []string{
		`CREATE TABLE IF NOT EXISTS resource_provider_configs (
			provider_key TEXT PRIMARY KEY,
			display_name TEXT NOT NULL,
			enabled INTEGER NOT NULL DEFAULT 0,
			base_url TEXT NOT NULL DEFAULT '',
			mirror_urls_json TEXT NOT NULL DEFAULT '[]',
			proxy_url TEXT NOT NULL DEFAULT '',
			cookie_enc TEXT NOT NULL DEFAULT '',
			username TEXT NOT NULL DEFAULT '',
			password_enc TEXT NOT NULL DEFAULT '',
			api_id_enc TEXT NOT NULL DEFAULT '',
			api_key_enc TEXT NOT NULL DEFAULT '',
			app_token_enc TEXT NOT NULL DEFAULT '',
			priority INTEGER NOT NULL DEFAULT 100,
			max_credit INTEGER NOT NULL DEFAULT 0,
			extra_json TEXT NOT NULL DEFAULT '{}',
			last_checkin_at TEXT NOT NULL DEFAULT '',
			last_checkin_status TEXT NOT NULL DEFAULT '',
			last_status TEXT NOT NULL DEFAULT '',
			last_error TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL DEFAULT '',
			updated_at TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE INDEX IF NOT EXISTS idx_resource_provider_configs_enabled_priority
			ON resource_provider_configs (enabled DESC, priority ASC, provider_key ASC)`,
		`CREATE TABLE IF NOT EXISTS resource_selection_snapshots (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			subscription_id INTEGER NOT NULL DEFAULT 0,
			trigger_mode TEXT NOT NULL DEFAULT 'manual',
			status TEXT NOT NULL DEFAULT 'ok',
			message TEXT NOT NULL DEFAULT '',
			decisions_json TEXT NOT NULL DEFAULT '[]',
			created_at TEXT NOT NULL DEFAULT '',
			updated_at TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE INDEX IF NOT EXISTS idx_resource_selection_snapshots_sub_created
			ON resource_selection_snapshots (subscription_id, created_at DESC, id DESC)`,
		`CREATE TABLE IF NOT EXISTS hhkan_magnet_cache (
			magnet_id TEXT PRIMARY KEY,
			name TEXT NOT NULL DEFAULT '',
			size TEXT NOT NULL DEFAULT '',
			magnet TEXT NOT NULL,
			updated_at TEXT NOT NULL DEFAULT ''
		)`,
	}
	for _, ddl := range ddls {
		if _, err := st.writer.ExecContext(ctx, ddl); err != nil {
			return fmt.Errorf("resourcehub ensure schema: %w", err)
		}
	}
	now := st.nowFn().Format(time.RFC3339Nano)
	for _, seed := range defaultProviderSeeds {
		mirrorsJSON, _ := json.Marshal(seed.Mirrors)
		if _, err := st.writer.ExecContext(ctx, `
			INSERT OR IGNORE INTO resource_provider_configs (
				provider_key, display_name, enabled, base_url, mirror_urls_json,
				priority, max_credit, extra_json, created_at, updated_at
			) VALUES (?, ?, 0, ?, ?, ?, 0, '{}', ?, ?)
		`, seed.Key, seed.DisplayName, seed.BaseURL, string(mirrorsJSON), seed.Priority, now, now); err != nil {
			return fmt.Errorf("resourcehub seed provider %s: %w", seed.Key, err)
		}
	}
	return st.ensureSourceSettings(ctx)
}

func (st *store) readDB() *sql.DB {
	if st == nil {
		return nil
	}
	if st.reader != nil {
		return st.reader
	}
	return st.writer
}

func (st *store) GetHHKanMagnetCache(ctx context.Context, magnetID string) (hhkan.MagnetResult, bool) {
	db := st.readDB()
	magnetID = strings.TrimSpace(magnetID)
	if db == nil || magnetID == "" {
		return hhkan.MagnetResult{}, false
	}
	var (
		id     string
		name   string
		size   string
		magnet string
	)
	err := db.QueryRowContext(ctx, `
		SELECT magnet_id, name, size, magnet
		FROM hhkan_magnet_cache
		WHERE magnet_id = ?
	`, magnetID).Scan(&id, &name, &size, &magnet)
	if err != nil || strings.TrimSpace(magnet) == "" {
		return hhkan.MagnetResult{}, false
	}
	return hhkan.MagnetResult{
		MagnetID: strings.TrimSpace(id),
		Name:     strings.TrimSpace(name),
		BT:       strings.TrimSpace(name),
		Size:     strings.TrimSpace(size),
		Magnet:   strings.TrimSpace(magnet),
	}, true
}

func (st *store) SaveHHKanMagnetCache(ctx context.Context, magnetID, name, size, magnet string) error {
	if st == nil || st.writer == nil {
		return nil
	}
	magnetID = strings.TrimSpace(magnetID)
	magnet = strings.TrimSpace(magnet)
	if magnetID == "" || magnet == "" {
		return nil
	}
	now := st.nowFn().Format(time.RFC3339Nano)
	_, err := st.writer.ExecContext(ctx, `
		INSERT INTO hhkan_magnet_cache (magnet_id, name, size, magnet, updated_at)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(magnet_id) DO UPDATE SET
			name = CASE WHEN excluded.name != '' THEN excluded.name ELSE hhkan_magnet_cache.name END,
			size = CASE WHEN excluded.size != '' THEN excluded.size ELSE hhkan_magnet_cache.size END,
			magnet = excluded.magnet,
			updated_at = excluded.updated_at
	`, magnetID, strings.TrimSpace(name), strings.TrimSpace(size), magnet, now)
	return err
}

func (st *store) ListConfigs(ctx context.Context) ([]ProviderConfig, error) {
	db := st.readDB()
	if db == nil {
		return nil, nil
	}
	rows, err := db.QueryContext(ctx, `
		SELECT provider_key, display_name, enabled, base_url, mirror_urls_json, proxy_url,
		       cookie_enc, username, password_enc, api_id_enc, api_key_enc, app_token_enc,
		       priority, max_credit, extra_json, last_checkin_at, last_checkin_status,
		       last_status, last_error, created_at, updated_at
		FROM resource_provider_configs
		ORDER BY priority ASC, provider_key ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []ProviderConfig
	for rows.Next() {
		cfg, err := st.scanConfig(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, cfg)
	}
	return out, rows.Err()
}

func (st *store) GetConfig(ctx context.Context, key string) (*ProviderConfig, error) {
	db := st.readDB()
	if db == nil {
		return nil, ErrNotFound
	}
	row := db.QueryRowContext(ctx, `
		SELECT provider_key, display_name, enabled, base_url, mirror_urls_json, proxy_url,
		       cookie_enc, username, password_enc, api_id_enc, api_key_enc, app_token_enc,
		       priority, max_credit, extra_json, last_checkin_at, last_checkin_status,
		       last_status, last_error, created_at, updated_at
		FROM resource_provider_configs
		WHERE provider_key = ?
	`, strings.ToLower(strings.TrimSpace(key)))
	cfg, err := st.scanConfig(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("%w: 资源站 %s 不存在", ErrNotFound, key)
		}
		return nil, err
	}
	return &cfg, nil
}

type rowScanner interface {
	Scan(dest ...any) error
}

func (st *store) scanConfig(sc rowScanner) (ProviderConfig, error) {
	var (
		cfg         ProviderConfig
		enabledInt  int
		mirrorsJSON string
		extraJSON   string
	)
	if err := sc.Scan(
		&cfg.ProviderKey,
		&cfg.DisplayName,
		&enabledInt,
		&cfg.BaseURL,
		&mirrorsJSON,
		&cfg.ProxyURL,
		&cfg.rawCookieEnc,
		&cfg.Username,
		&cfg.rawPasswordEnc,
		&cfg.rawAPIIDEnc,
		&cfg.rawAPIKeyEnc,
		&cfg.rawAppTokenEnc,
		&cfg.Priority,
		&cfg.MaxCredit,
		&extraJSON,
		&cfg.LastCheckinAt,
		&cfg.LastCheckinStatus,
		&cfg.LastStatus,
		&cfg.LastError,
		&cfg.CreatedAt,
		&cfg.UpdatedAt,
	); err != nil {
		return cfg, err
	}
	cfg.Enabled = enabledInt != 0
	cfg.MirrorURLs = []string{}
	if strings.TrimSpace(mirrorsJSON) != "" {
		_ = json.Unmarshal([]byte(mirrorsJSON), &cfg.MirrorURLs)
	}
	cfg.Extra = map[string]any{}
	if strings.TrimSpace(extraJSON) != "" {
		_ = json.Unmarshal([]byte(extraJSON), &cfg.Extra)
	}

	if plain, ok := st.cipher.decrypt(cfg.rawCookieEnc); ok {
		cfg.Cookie = plain
	} else {
		cfg.cookieDecErr = true
	}
	if plain, ok := st.cipher.decrypt(cfg.rawPasswordEnc); ok {
		cfg.Password = plain
	} else {
		cfg.passwordDecErr = true
	}
	if plain, ok := st.cipher.decrypt(cfg.rawAPIIDEnc); ok {
		cfg.APIID = plain
	} else {
		cfg.apiIDDecErr = true
	}
	if plain, ok := st.cipher.decrypt(cfg.rawAPIKeyEnc); ok {
		cfg.APIKey = plain
	} else {
		cfg.apiKeyDecErr = true
	}
	if plain, ok := st.cipher.decrypt(cfg.rawAppTokenEnc); ok {
		cfg.AppToken = plain
	} else {
		cfg.appTokenDecErr = true
	}
	return cfg, nil
}

func (st *store) resolveSecretEnc(incoming string, clearFlag bool, existingPlain, existingRawEnc string) (string, error) {
	if clearFlag {
		return "", nil
	}
	if isPlaceholderSecret(incoming, existingPlain) {
		// Preserve raw ciphertext verbatim even when decryption failed!
		return existingRawEnc, nil
	}
	return st.cipher.encrypt(strings.TrimSpace(incoming))
}

func (st *store) UpdateConfig(ctx context.Context, key string, req ProviderConfigUpdateRequest) (*ProviderConfig, error) {
	if st == nil || st.writer == nil {
		return nil, fmt.Errorf("%w: 存储未初始化", ErrInvalidArgument)
	}
	existing, err := st.GetConfig(ctx, key)
	if err != nil {
		return nil, err
	}

	next := *existing
	if req.DisplayName != nil && strings.TrimSpace(*req.DisplayName) != "" {
		next.DisplayName = strings.TrimSpace(*req.DisplayName)
	}
	if req.Enabled != nil {
		next.Enabled = *req.Enabled
	}
	if req.BaseURL != nil {
		next.BaseURL = strings.TrimSpace(*req.BaseURL)
	}
	if req.HasMirrorURLs || req.MirrorURLs != nil {
		cleaned := make([]string, 0, len(req.MirrorURLs))
		for _, m := range req.MirrorURLs {
			if t := strings.TrimSpace(m); t != "" {
				cleaned = append(cleaned, t)
			}
		}
		next.MirrorURLs = cleaned
	}
	if req.ProxyURL != nil {
		next.ProxyURL = strings.TrimSpace(*req.ProxyURL)
	}
	if req.Username != nil {
		next.Username = strings.TrimSpace(*req.Username)
	}
	if req.Priority != nil {
		if *req.Priority < 0 || *req.Priority > 9999 {
			return nil, fmt.Errorf("%w: priority 范围须在 0..9999", ErrInvalidArgument)
		}
		next.Priority = *req.Priority
	}
	if req.MaxCredit != nil {
		if *req.MaxCredit < 0 {
			return nil, fmt.Errorf("%w: max_credit 不能为负数", ErrInvalidArgument)
		}
		next.MaxCredit = *req.MaxCredit
	}
	if req.Extra != nil {
		next.Extra = req.Extra
	}

	cookieEnc, err := st.resolveSecretEnc(req.Cookie, req.ClearCookie, existing.Cookie, existing.rawCookieEnc)
	if err != nil {
		return nil, err
	}
	passwordEnc, err := st.resolveSecretEnc(req.Password, req.ClearPassword, existing.Password, existing.rawPasswordEnc)
	if err != nil {
		return nil, err
	}
	apiIDEnc, err := st.resolveSecretEnc(req.APIID, req.ClearAPIID, existing.APIID, existing.rawAPIIDEnc)
	if err != nil {
		return nil, err
	}
	apiKeyEnc, err := st.resolveSecretEnc(req.APIKey, req.ClearAPIKey, existing.APIKey, existing.rawAPIKeyEnc)
	if err != nil {
		return nil, err
	}
	appTokenEnc, err := st.resolveSecretEnc(req.AppToken, req.ClearAppToken, existing.AppToken, existing.rawAppTokenEnc)
	if err != nil {
		return nil, err
	}

	mirrorsJSON, _ := json.Marshal(next.MirrorURLs)
	if next.Extra == nil {
		next.Extra = map[string]any{}
	}
	extraJSON, _ := json.Marshal(next.Extra)
	now := st.nowFn().Format(time.RFC3339Nano)
	enabledInt := 0
	if next.Enabled {
		enabledInt = 1
	}

	if _, err := st.writer.ExecContext(ctx, `
		UPDATE resource_provider_configs
		SET display_name = ?,
		    enabled = ?,
		    base_url = ?,
		    mirror_urls_json = ?,
		    proxy_url = ?,
		    cookie_enc = ?,
		    username = ?,
		    password_enc = ?,
		    api_id_enc = ?,
		    api_key_enc = ?,
		    app_token_enc = ?,
		    priority = ?,
		    max_credit = ?,
		    extra_json = ?,
		    updated_at = ?
		WHERE provider_key = ?
	`,
		next.DisplayName,
		enabledInt,
		next.BaseURL,
		string(mirrorsJSON),
		next.ProxyURL,
		cookieEnc,
		next.Username,
		passwordEnc,
		apiIDEnc,
		apiKeyEnc,
		appTokenEnc,
		next.Priority,
		next.MaxCredit,
		string(extraJSON),
		now,
		existing.ProviderKey,
	); err != nil {
		return nil, err
	}
	return st.GetConfig(ctx, existing.ProviderKey)
}

func (st *store) RecordStatus(ctx context.Context, key, status, lastErr string) error {
	if st == nil || st.writer == nil {
		return nil
	}
	now := st.nowFn().Format(time.RFC3339Nano)
	_, err := st.writer.ExecContext(ctx, `
		UPDATE resource_provider_configs
		SET last_status = ?, last_error = ?, updated_at = ?
		WHERE provider_key = ?
	`, truncateRunes(status, 64), truncateRunes(lastErr, 400), now, strings.ToLower(strings.TrimSpace(key)))
	return err
}

func (st *store) RecordCheckin(ctx context.Context, key, status, lastErr string) error {
	if st == nil || st.writer == nil {
		return nil
	}
	now := st.nowFn().Format(time.RFC3339Nano)
	_, err := st.writer.ExecContext(ctx, `
		UPDATE resource_provider_configs
		SET last_checkin_at = ?, last_checkin_status = ?, last_status = ?, last_error = ?, updated_at = ?
		WHERE provider_key = ?
	`, now, truncateRunes(status, 64), truncateRunes(status, 64), truncateRunes(lastErr, 400), now, strings.ToLower(strings.TrimSpace(key)))
	return err
}

func (st *store) RotateAppToken(ctx context.Context, key, newToken string) error {
	if st == nil || st.writer == nil || strings.TrimSpace(newToken) == "" {
		return nil
	}
	enc, err := st.cipher.encrypt(strings.TrimSpace(newToken))
	if err != nil {
		return err
	}
	now := st.nowFn().Format(time.RFC3339Nano)
	_, err = st.writer.ExecContext(ctx, `
		UPDATE resource_provider_configs
		SET app_token_enc = ?, updated_at = ?
		WHERE provider_key = ?
	`, enc, now, strings.ToLower(strings.TrimSpace(key)))
	return err
}

func (st *store) SaveSnapshot(ctx context.Context, snap SelectionSnapshot) (*SelectionSnapshot, error) {
	if st == nil || st.writer == nil {
		return &snap, nil
	}
	now := st.nowFn().Format(time.RFC3339Nano)
	if snap.TriggerMode == "" {
		snap.TriggerMode = "manual"
	}
	if snap.Status == "" {
		snap.Status = "ok"
	}
	if snap.Decisions == nil {
		snap.Decisions = []SelectionDecision{}
	}
	decJSON, err := json.Marshal(snap.Decisions)
	if err != nil {
		return nil, err
	}
	res, err := st.writer.ExecContext(ctx, `
		INSERT INTO resource_selection_snapshots (
			subscription_id, trigger_mode, status, message, decisions_json, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?)
	`, snap.SubscriptionID, snap.TriggerMode, snap.Status, truncateRunes(snap.Message, 400), string(decJSON), now, now)
	if err != nil {
		return nil, err
	}
	id, _ := res.LastInsertId()
	snap.ID = id
	snap.CreatedAt = now
	snap.UpdatedAt = now
	return &snap, nil
}

func (st *store) ListSnapshots(ctx context.Context, subscriptionID int64, limit int) ([]SelectionSnapshot, error) {
	db := st.readDB()
	if db == nil {
		return []SelectionSnapshot{}, nil
	}
	if limit <= 0 {
		limit = 20
	}
	if limit > 100 {
		limit = 100
	}
	var (
		rows *sql.Rows
		err  error
	)
	if subscriptionID > 0 {
		rows, err = db.QueryContext(ctx, `
			SELECT id, subscription_id, trigger_mode, status, message, decisions_json, created_at, updated_at
			FROM resource_selection_snapshots
			WHERE subscription_id = ?
			ORDER BY created_at DESC, id DESC
			LIMIT ?
		`, subscriptionID, limit)
	} else {
		rows, err = db.QueryContext(ctx, `
			SELECT id, subscription_id, trigger_mode, status, message, decisions_json, created_at, updated_at
			FROM resource_selection_snapshots
			ORDER BY created_at DESC, id DESC
			LIMIT ?
		`, limit)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]SelectionSnapshot, 0)
	for rows.Next() {
		var (
			snap    SelectionSnapshot
			decJSON string
		)
		if err := rows.Scan(&snap.ID, &snap.SubscriptionID, &snap.TriggerMode, &snap.Status, &snap.Message, &decJSON, &snap.CreatedAt, &snap.UpdatedAt); err != nil {
			return nil, err
		}
		snap.Decisions = []SelectionDecision{}
		if strings.TrimSpace(decJSON) != "" {
			_ = json.Unmarshal([]byte(decJSON), &snap.Decisions)
		}
		out = append(out, snap)
	}
	return out, rows.Err()
}

func (st *store) GetSnapshot(ctx context.Context, id int64) (*SelectionSnapshot, error) {
	db := st.readDB()
	if db == nil {
		return nil, ErrNotFound
	}
	var (
		snap    SelectionSnapshot
		decJSON string
	)
	err := db.QueryRowContext(ctx, `
		SELECT id, subscription_id, trigger_mode, status, message, decisions_json, created_at, updated_at
		FROM resource_selection_snapshots
		WHERE id = ?
	`, id).Scan(&snap.ID, &snap.SubscriptionID, &snap.TriggerMode, &snap.Status, &snap.Message, &decJSON, &snap.CreatedAt, &snap.UpdatedAt)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("%w: 快照 #%d 不存在", ErrNotFound, id)
		}
		return nil, err
	}
	snap.Decisions = []SelectionDecision{}
	if strings.TrimSpace(decJSON) != "" {
		_ = json.Unmarshal([]byte(decJSON), &snap.Decisions)
	}
	return &snap, nil
}

func toConfigView(cfg ProviderConfig, caps Capabilities) ProviderConfigView {
	maskField := func(plain, rawEnc string) (bool, string) {
		if plain != "" {
			return true, maskSecret(plain)
		}
		if rawEnc != "" {
			// Ciphertext exists even if key changed / decryption failed -> expose masked placeholder!
			return true, "****"
		}
		return false, ""
	}
	hasCookie, cookieMasked := maskField(cfg.Cookie, cfg.rawCookieEnc)
	hasPassword, passwordMasked := maskField(cfg.Password, cfg.rawPasswordEnc)
	hasAPIID, apiIDMasked := maskField(cfg.APIID, cfg.rawAPIIDEnc)
	hasAPIKey, apiKeyMasked := maskField(cfg.APIKey, cfg.rawAPIKeyEnc)
	hasAppToken, appTokenMasked := maskField(cfg.AppToken, cfg.rawAppTokenEnc)

	mirrors := cfg.MirrorURLs
	if mirrors == nil {
		mirrors = []string{}
	}
	extra := cfg.Extra
	if extra == nil {
		extra = map[string]any{}
	}
	if cfg.ProviderKey == "hhkan" {
		extra = parseHHKanExtra(extra).toMap()
	}
	return ProviderConfigView{
		ProviderKey:       cfg.ProviderKey,
		DisplayName:       cfg.DisplayName,
		Enabled:           cfg.Enabled,
		BaseURL:           cfg.BaseURL,
		MirrorURLs:        mirrors,
		ProxyURL:          cfg.ProxyURL,
		Username:          cfg.Username,
		HasCookie:         hasCookie,
		CookieMasked:      cookieMasked,
		HasPassword:       hasPassword,
		PasswordMasked:    passwordMasked,
		HasAPIID:          hasAPIID,
		APIIDMasked:       apiIDMasked,
		HasAPIKey:         hasAPIKey,
		APIKeyMasked:      apiKeyMasked,
		HasAppToken:       hasAppToken,
		AppTokenMasked:    appTokenMasked,
		Priority:          cfg.Priority,
		MaxCredit:         cfg.MaxCredit,
		Extra:             extra,
		Capabilities:      caps,
		LastCheckinAt:     cfg.LastCheckinAt,
		LastCheckinStatus: cfg.LastCheckinStatus,
		LastStatus:        cfg.LastStatus,
		LastError:         cfg.LastError,
		CreatedAt:         cfg.CreatedAt,
		UpdatedAt:         cfg.UpdatedAt,
	}
}
