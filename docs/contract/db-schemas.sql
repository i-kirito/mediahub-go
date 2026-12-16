-- =============================================================================
-- MediaHub-Go Stage 0 SQLite Full Schema Dump (DDL ONLY, ZERO ROW DATA)
-- Generated: 2026-12-15 (Read-Only URI mode=ro from NAS mediahub container)
-- =============================================================================

-- -----------------------------------------------------------------------------
-- DATABASE [CORE]: mediahub.db
-- Source Path: /workspace/data/mediahub.db
-- File Size: 133,435,392 bytes | Tables: 122 | Indexes: 65 | Views: 0 | Triggers: 0
-- -----------------------------------------------------------------------------

-- [mediahub.db] TABLE UserList
CREATE TABLE UserList (id INTEGER PRIMARY KEY AUTOINCREMENT, list_name TEXT, list_type TEXT, user_ids TEXT, created_at DATETIME DEFAULT CURRENT_TIMESTAMP);

-- [mediahub.db] TABLE announcement_reads
CREATE TABLE announcement_reads (
        id INTEGER PRIMARY KEY AUTOINCREMENT,
        announcement_id INTEGER NOT NULL,
        user_id TEXT NOT NULL,
        read_at TEXT DEFAULT CURRENT_TIMESTAMP,
        UNIQUE(announcement_id, user_id)
    );

-- [mediahub.db] TABLE announcements
CREATE TABLE announcements (
        id INTEGER PRIMARY KEY AUTOINCREMENT,
        title TEXT NOT NULL,
        content TEXT NOT NULL,
        is_active INTEGER DEFAULT 1,
        priority INTEGER DEFAULT 0,
        view_count INTEGER DEFAULT 0,
        created_by TEXT,
        created_by_name TEXT,
        created_at TEXT DEFAULT CURRENT_TIMESTAMP,
        updated_at TEXT DEFAULT CURRENT_TIMESTAMP
    );

-- [mediahub.db] TABLE api_tokens
CREATE TABLE api_tokens (
        id INTEGER PRIMARY KEY AUTOINCREMENT,
        user_id TEXT NOT NULL,
        token TEXT NOT NULL UNIQUE,
        name TEXT NOT NULL,
        expires_at DATETIME,
        created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
        last_used_at DATETIME, token_hash TEXT,
        FOREIGN KEY (user_id) REFERENCES users_meta(user_id)
    );

-- [mediahub.db] TABLE audit_logs
CREATE TABLE audit_logs (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    timestamp REAL NOT NULL,
    datetime TEXT NOT NULL,
    user_id TEXT,
    user_name TEXT,
    action TEXT NOT NULL,
    resource_type TEXT,
    resource_id TEXT,
    ip_address TEXT,
    user_agent TEXT,
    details TEXT,
    status TEXT DEFAULT 'success',
    created_at DATETIME DEFAULT CURRENT_TIMESTAMP
);

-- [mediahub.db] TABLE bot_notify_mutes
CREATE TABLE bot_notify_mutes (
            user_id TEXT,
            event_type TEXT,
            created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
            PRIMARY KEY (user_id, event_type)
        );

-- [mediahub.db] TABLE calendar_missing_subscribe_runs
CREATE TABLE calendar_missing_subscribe_runs (
                    dedupe_key TEXT PRIMARY KEY,
                    period TEXT NOT NULL,
                    tmdb_id INTEGER NOT NULL,
                    season INTEGER NOT NULL,
                    title TEXT DEFAULT '',
                    episodes TEXT DEFAULT '',
                    status TEXT NOT NULL,
                    message TEXT DEFAULT '',
                    updated_at TEXT NOT NULL
                );

-- [mediahub.db] TABLE calendar_missing_subscribe_state
CREATE TABLE calendar_missing_subscribe_state (
                    key TEXT PRIMARY KEY,
                    value TEXT NOT NULL,
                    updated_at TEXT NOT NULL
                );

-- [mediahub.db] TABLE calendar_notify_config
CREATE TABLE calendar_notify_config (
            id INTEGER PRIMARY KEY CHECK (id = 1),
            enabled INTEGER DEFAULT 0,
            notify_time TEXT DEFAULT '09:00',
            channels TEXT DEFAULT '["tg_bot"]',
            tg_chat_id TEXT,
            wecom_touser TEXT DEFAULT '@all',
            last_sent TEXT,
            created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
            updated_at DATETIME DEFAULT CURRENT_TIMESTAMP
        );

-- [mediahub.db] TABLE client_blacklist
CREATE TABLE client_blacklist (app_name TEXT PRIMARY KEY, created_at DATETIME DEFAULT CURRENT_TIMESTAMP);

-- [mediahub.db] TABLE client_whitelist
CREATE TABLE client_whitelist (
        id INTEGER PRIMARY KEY AUTOINCREMENT,
        user_id TEXT NOT NULL,
        user_name TEXT NOT NULL,
        created_at TEXT DEFAULT CURRENT_TIMESTAMP,
        UNIQUE(user_id)
    );

-- [mediahub.db] TABLE code_search_pushes
CREATE TABLE code_search_pushes (
  id          INTEGER PRIMARY KEY AUTOINCREMENT,
  user_id     TEXT    NOT NULL,
  username    TEXT    NOT NULL DEFAULT '',
  code        TEXT    NOT NULL,
  magnet_hash TEXT    NOT NULL,
  title       TEXT    NOT NULL DEFAULT '',
  save_path   TEXT    NOT NULL DEFAULT '',
  status      TEXT    NOT NULL DEFAULT 'pushed',
  message     TEXT    NOT NULL DEFAULT '',
  created_at  TEXT    NOT NULL DEFAULT CURRENT_TIMESTAMP
);

-- [mediahub.db] TABLE code_search_unlocks
CREATE TABLE code_search_unlocks (
  id          INTEGER PRIMARY KEY AUTOINCREMENT,
  user_id     TEXT    NOT NULL,
  username    TEXT    NOT NULL DEFAULT '',
  code        TEXT    NOT NULL,
  movie_id    TEXT    NOT NULL DEFAULT '',
  title       TEXT    NOT NULL DEFAULT '',
  points_cost INTEGER NOT NULL DEFAULT 0,
  created_at  TEXT    NOT NULL DEFAULT CURRENT_TIMESTAMP
);

-- [mediahub.db] TABLE dashboard_layout
CREATE TABLE dashboard_layout (user_id TEXT PRIMARY KEY, layout_json TEXT, updated_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP);

-- [mediahub.db] TABLE dedupe_config
CREATE TABLE dedupe_config (
            key TEXT PRIMARY KEY,
            value TEXT,
            updated_at DATETIME DEFAULT CURRENT_TIMESTAMP
        );

-- [mediahub.db] TABLE dedupe_results
CREATE TABLE dedupe_results (
            id INTEGER PRIMARY KEY AUTOINCREMENT,
            group_key TEXT,
            tmdb_id TEXT,
            media_type TEXT,
            title TEXT,
            season_num INTEGER,
            episode_num INTEGER,
            item_id TEXT,
            file_name TEXT,
            file_path TEXT,
            resolution TEXT,
            bitrate INTEGER,
            size_bytes REAL,
            video_codec TEXT,
            audio_codec TEXT,
            has_hdr INTEGER,
            has_dovi INTEGER,
            has_chi_sub INTEGER,
            has_ass_sub INTEGER,
            score INTEGER,
            is_recommended_del INTEGER DEFAULT 0,
            is_exempt INTEGER DEFAULT 0,
            created_at DATETIME DEFAULT CURRENT_TIMESTAMP
        , library_name TEXT DEFAULT '');

-- [mediahub.db] TABLE dedupe_whitelist
CREATE TABLE dedupe_whitelist (
                group_key TEXT PRIMARY KEY,
                title TEXT,
                created_at DATETIME DEFAULT CURRENT_TIMESTAMP
            );

-- [mediahub.db] TABLE download_clients
CREATE TABLE download_clients (
        id INTEGER PRIMARY KEY AUTOINCREMENT,
        name TEXT NOT NULL,
        client_type TEXT NOT NULL,
        base_url TEXT NOT NULL,
        username TEXT DEFAULT '',
        password_enc TEXT DEFAULT '',
        enabled INTEGER NOT NULL DEFAULT 1,
        is_default INTEGER NOT NULL DEFAULT 0,
        gap_intercept_enabled INTEGER NOT NULL DEFAULT 0,
        verify_tls INTEGER NOT NULL DEFAULT 1,
        default_category TEXT DEFAULT 'embypulse',
        created_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
        updated_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP
    );

-- [mediahub.db] TABLE download_task_events
CREATE TABLE download_task_events (
        id INTEGER PRIMARY KEY AUTOINCREMENT,
        client_id INTEGER NOT NULL,
        task_id TEXT NOT NULL,
        event_type TEXT NOT NULL,
        status TEXT DEFAULT '',
        message TEXT DEFAULT '',
        created_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP
    );

-- [mediahub.db] TABLE download_task_links
CREATE TABLE download_task_links (
        id INTEGER PRIMARY KEY AUTOINCREMENT,
        client_id INTEGER NOT NULL,
        task_id TEXT NOT NULL,
        request_id TEXT,
        auto_job_id INTEGER,
        tmdb_id TEXT DEFAULT '',
        season INTEGER NOT NULL DEFAULT 0,
        source TEXT DEFAULT '',
        title TEXT DEFAULT '',
        confidence TEXT DEFAULT 'exact',
        status TEXT DEFAULT '',
        progress REAL NOT NULL DEFAULT 0,
        download_speed INTEGER NOT NULL DEFAULT 0,
        eta INTEGER NOT NULL DEFAULT 0,
        created_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
        updated_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
        UNIQUE(client_id, task_id),
        FOREIGN KEY(client_id) REFERENCES download_clients(id) ON DELETE CASCADE
    );

-- [mediahub.db] TABLE download_traffic_samples
CREATE TABLE download_traffic_samples (
        client_id INTEGER NOT NULL,
        bucket_start INTEGER NOT NULL,
        download_bytes INTEGER NOT NULL DEFAULT 0,
        upload_bytes INTEGER NOT NULL DEFAULT 0,
        download_total INTEGER NOT NULL DEFAULT 0,
        upload_total INTEGER NOT NULL DEFAULT 0,
        sampled_at INTEGER NOT NULL,
        PRIMARY KEY(client_id, bucket_start),
        FOREIGN KEY(client_id) REFERENCES download_clients(id) ON DELETE CASCADE
    );

-- [mediahub.db] TABLE emby_restart_history
CREATE TABLE emby_restart_history (
                id INTEGER PRIMARY KEY AUTOINCREMENT,
                time TEXT NOT NULL,
                mode TEXT,
                success INTEGER,
                detail TEXT
            );

-- [mediahub.db] TABLE ep_calendar_series
CREATE TABLE ep_calendar_series (
                week TEXT NOT NULL, series_id TEXT NOT NULL, tmdb_id TEXT NOT NULL,
                payload TEXT NOT NULL, state TEXT NOT NULL DEFAULT 'pending', attempts INTEGER NOT NULL DEFAULT 0,
                checked_at REAL NOT NULL DEFAULT 0, next_at REAL NOT NULL DEFAULT 0,
                error_kind TEXT NOT NULL DEFAULT '', PRIMARY KEY(week,series_id));

-- [mediahub.db] TABLE ep_calendar_weeks
CREATE TABLE ep_calendar_weeks (
                week TEXT PRIMARY KEY, requested REAL NOT NULL, inventory_at REAL NOT NULL DEFAULT 0,
                inventory_retry REAL NOT NULL DEFAULT 0, inventory_error TEXT NOT NULL DEFAULT '',
                last_batch REAL NOT NULL DEFAULT 0, last_force REAL NOT NULL DEFAULT 0);

-- [mediahub.db] TABLE frontend_events
CREATE TABLE frontend_events (
        id INTEGER PRIMARY KEY AUTOINCREMENT,
        fingerprint TEXT NOT NULL UNIQUE,
        event_type TEXT DEFAULT 'frontend_error',
        message TEXT DEFAULT '',
        source TEXT DEFAULT '',
        page_url TEXT DEFAULT '',
        stack TEXT DEFAULT '',
        context TEXT DEFAULT '{}',
        source_ip TEXT DEFAULT '',
        user_agent TEXT DEFAULT '',
        user_id TEXT DEFAULT '',
        username TEXT DEFAULT '',
        occurrences INTEGER DEFAULT 1,
        first_seen DATETIME DEFAULT CURRENT_TIMESTAMP,
        last_seen DATETIME DEFAULT CURRENT_TIMESTAMP
    );

-- [mediahub.db] TABLE gap_config
CREATE TABLE gap_config (key TEXT PRIMARY KEY, value TEXT, updated_at DATETIME DEFAULT CURRENT_TIMESTAMP);

-- [mediahub.db] TABLE gap_perfect_series
CREATE TABLE gap_perfect_series (id INTEGER PRIMARY KEY AUTOINCREMENT, series_id TEXT, tmdb_id TEXT, series_name TEXT, total_seasons INTEGER, total_episodes INTEGER, marked_at DATETIME DEFAULT CURRENT_TIMESTAMP, UNIQUE(series_id));

-- [mediahub.db] TABLE gap_records
CREATE TABLE gap_records (id INTEGER PRIMARY KEY AUTOINCREMENT, series_id TEXT, series_name TEXT, season_number INTEGER, episode_number INTEGER, status INTEGER DEFAULT 0, created_at DATETIME DEFAULT CURRENT_TIMESTAMP, UNIQUE(series_id, season_number, episode_number));

-- [mediahub.db] TABLE gap_scan_cache
CREATE TABLE gap_scan_cache (id INTEGER PRIMARY KEY, result_json TEXT, updated_at DATETIME DEFAULT CURRENT_TIMESTAMP);

-- [mediahub.db] TABLE gap_series_settings
CREATE TABLE gap_series_settings (
            series_id TEXT PRIMARY KEY,
            tmdb_id TEXT NOT NULL,
            series_name TEXT DEFAULT '',
            episode_source TEXT NOT NULL DEFAULT 'standard',
            episode_group_id TEXT DEFAULT '',
            episode_group_name TEXT DEFAULT '',
            episode_group_type INTEGER DEFAULT 0,
            updated_at DATETIME DEFAULT CURRENT_TIMESTAMP
        );

-- [mediahub.db] TABLE hdhive_account_cache
CREATE TABLE hdhive_account_cache (
                    account_id INTEGER NOT NULL,
                    cache_key TEXT NOT NULL,
                    payload TEXT NOT NULL DEFAULT '{}',
                    fetched_at REAL NOT NULL DEFAULT 0,
                    expires_at REAL NOT NULL DEFAULT 0,
                    PRIMARY KEY(account_id, cache_key),
                    FOREIGN KEY(account_id) REFERENCES hdhive_accounts(id) ON DELETE CASCADE
                );

-- [mediahub.db] TABLE hdhive_accounts
CREATE TABLE hdhive_accounts (
                    id INTEGER PRIMARY KEY AUTOINCREMENT,
                    remote_user_id TEXT,
                    nickname TEXT DEFAULT '',
                    account_hint TEXT DEFAULT '',
                    access_token TEXT DEFAULT '',
                    refresh_token TEXT DEFAULT '',
                    token_obtained_at REAL DEFAULT 0,
                    access_expires_at REAL DEFAULT 0,
                    refresh_expires_at REAL DEFAULT 0,
                    is_primary INTEGER NOT NULL DEFAULT 0,
                    checkin_enabled INTEGER NOT NULL DEFAULT 1,
                    checkin_mode TEXT NOT NULL DEFAULT 'normal',
                    last_checkin_date TEXT DEFAULT '',
                    last_checkin_at TEXT DEFAULT '',
                    last_checkin_status TEXT DEFAULT '',
                    last_expiry_notice_at REAL DEFAULT 0,
                    created_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
                    updated_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP
                );

-- [mediahub.db] TABLE hdhive_checkin_history
CREATE TABLE hdhive_checkin_history (
                    id INTEGER PRIMARY KEY AUTOINCREMENT,
                    account_id INTEGER NOT NULL,
                    checkin_date TEXT NOT NULL,
                    scheduled_at REAL NOT NULL DEFAULT 0,
                    executed_at REAL NOT NULL DEFAULT 0,
                    mode TEXT NOT NULL DEFAULT 'normal',
                    trigger_type TEXT NOT NULL DEFAULT 'auto',
                    status TEXT NOT NULL DEFAULT 'scheduled',
                    message TEXT DEFAULT '',
                    points_delta INTEGER NOT NULL DEFAULT 0,
                    total_points INTEGER NOT NULL DEFAULT 0,
                    attempt_count INTEGER NOT NULL DEFAULT 0,
                    created_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
                    updated_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
                    UNIQUE(account_id, checkin_date),
                    FOREIGN KEY(account_id) REFERENCES hdhive_accounts(id) ON DELETE CASCADE
                );

-- [mediahub.db] TABLE hdhive_oauth_states
CREATE TABLE hdhive_oauth_states (
                    state_hash TEXT PRIMARY KEY,
                    target_account_id INTEGER,
                    created_at REAL NOT NULL,
                    expires_at REAL NOT NULL,
                    FOREIGN KEY(target_account_id) REFERENCES hdhive_accounts(id) ON DELETE SET NULL
                );

-- [mediahub.db] TABLE hdhive_request_links
CREATE TABLE hdhive_request_links (
                    tmdb_id INTEGER NOT NULL,
                    season INTEGER NOT NULL DEFAULT 0,
                    media_type TEXT NOT NULL CHECK(media_type IN ('movie', 'tv')),
                    media_url TEXT NOT NULL DEFAULT '',
                    media_slug TEXT NOT NULL DEFAULT '',
                    updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
                    PRIMARY KEY (tmdb_id, season)
                );

-- [mediahub.db] TABLE hdhive_unlock_jobs
CREATE TABLE hdhive_unlock_jobs (
                    id INTEGER PRIMARY KEY AUTOINCREMENT,
                    account_id INTEGER NOT NULL,
                    slug TEXT NOT NULL,
                    title TEXT DEFAULT '',
                    points_cost INTEGER,
                    folder_id TEXT DEFAULT '',
                    origin TEXT NOT NULL DEFAULT 'panel',
                    status TEXT NOT NULL DEFAULT 'queued',
                    available_at REAL NOT NULL DEFAULT 0,
                    started_at REAL NOT NULL DEFAULT 0,
                    finished_at REAL NOT NULL DEFAULT 0,
                    attempts INTEGER NOT NULL DEFAULT 0,
                    request_data TEXT NOT NULL DEFAULT '{}',
                    result_data TEXT NOT NULL DEFAULT '{}',
                    error_message TEXT DEFAULT '',
                    created_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
                    updated_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
                    FOREIGN KEY(account_id) REFERENCES hdhive_accounts(id) ON DELETE CASCADE
                );

-- [mediahub.db] TABLE insight_ignores
CREATE TABLE insight_ignores (item_id TEXT PRIMARY KEY, item_name TEXT, ignored_at DATETIME DEFAULT CURRENT_TIMESTAMP);

-- [mediahub.db] TABLE invitations
CREATE TABLE invitations (
        code TEXT PRIMARY KEY,
        days INTEGER,
        used_count INTEGER DEFAULT 0,
        max_uses INTEGER DEFAULT 1,
        created_at TEXT,
        used_at DATETIME,
        used_by TEXT,
        status INTEGER DEFAULT 0,
        template_user_id TEXT,
        type TEXT DEFAULT 'register',
        routes TEXT,
        route_mode TEXT DEFAULT 'block',
        req_free INTEGER DEFAULT 0,
        req_free_count INTEGER DEFAULT -1
    );

-- [mediahub.db] TABLE keep_alive_violations
CREATE TABLE keep_alive_violations (
        id INTEGER PRIMARY KEY AUTOINCREMENT,
        user_id TEXT NOT NULL,
        user_name TEXT NOT NULL,
        year_month TEXT NOT NULL,
        hours REAL DEFAULT 0,
        days INTEGER DEFAULT 0,
        min_hours REAL DEFAULT 0,
        min_days INTEGER DEFAULT 0,
        action TEXT DEFAULT 'warn',
        disabled INTEGER DEFAULT 0,
        created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
        UNIQUE(user_id, year_month)
    );

-- [mediahub.db] TABLE local_users
CREATE TABLE local_users (
            id INTEGER PRIMARY KEY AUTOINCREMENT,
            username TEXT UNIQUE NOT NULL,
            password_hash TEXT NOT NULL,
            role TEXT DEFAULT 'admin',
            remark TEXT DEFAULT '',
            avatar TEXT DEFAULT '',
            is_enabled INTEGER DEFAULT 1,
            permissions TEXT DEFAULT '[]',
            created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
            updated_at DATETIME DEFAULT CURRENT_TIMESTAMP,
            last_login_at DATETIME,
            last_login_ip TEXT
        , totp_secret TEXT DEFAULT '', totp_enabled INTEGER DEFAULT 0);

-- [mediahub.db] TABLE login_failures
CREATE TABLE login_failures (
        id INTEGER PRIMARY KEY AUTOINCREMENT,
        lock_key TEXT NOT NULL UNIQUE,
        lock_type TEXT NOT NULL,
        failure_count INTEGER DEFAULT 0,
        locked_until DATETIME,
        created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
        updated_at DATETIME DEFAULT CURRENT_TIMESTAMP
    , first_fail_time TEXT);

-- [mediahub.db] TABLE lottery_results
CREATE TABLE lottery_results (
        id INTEGER PRIMARY KEY AUTOINCREMENT,
        draw_date TEXT NOT NULL UNIQUE,
        winning_numbers TEXT NOT NULL,
        total_pool INTEGER DEFAULT 0,
        created_at DATETIME DEFAULT CURRENT_TIMESTAMP
    );

-- [mediahub.db] TABLE lottery_tickets
CREATE TABLE lottery_tickets (
                    id INTEGER PRIMARY KEY AUTOINCREMENT,
                    user_id TEXT NOT NULL,
                    username TEXT,
                    numbers TEXT NOT NULL,
                    cost INTEGER,
                    draw_date TEXT,
                    created_at TEXT
                );

-- [mediahub.db] TABLE lottery_winners
CREATE TABLE lottery_winners (
        id INTEGER PRIMARY KEY AUTOINCREMENT,
        user_id TEXT NOT NULL,
        username TEXT,
        ticket_id INTEGER,
        prize_level INTEGER,
        prize_amount INTEGER,
        draw_date TEXT NOT NULL,
        created_at DATETIME DEFAULT CURRENT_TIMESTAMP
    );

-- [mediahub.db] TABLE media_feedback
CREATE TABLE media_feedback (
            id INTEGER PRIMARY KEY AUTOINCREMENT,
            item_name TEXT,
            user_id TEXT,
            username TEXT,
            issue_type TEXT,
            description TEXT,
            status INTEGER DEFAULT 0,
            poster_path TEXT,
            created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP
        );

-- [mediahub.db] TABLE media_request_events
CREATE TABLE media_request_events (
        id INTEGER PRIMARY KEY AUTOINCREMENT,
        tmdb_id INTEGER NOT NULL,
        season INTEGER DEFAULT 0,
        event_type TEXT NOT NULL,
        from_status INTEGER,
        to_status INTEGER,
        source TEXT DEFAULT 'system',
        actor_id TEXT DEFAULT '',
        actor_name TEXT DEFAULT '',
        message TEXT DEFAULT '',
        details TEXT DEFAULT '{}',
        created_at DATETIME DEFAULT CURRENT_TIMESTAMP
    );

-- [mediahub.db] TABLE media_requests
CREATE TABLE media_requests (
        tmdb_id INTEGER,
        media_type TEXT,
        title TEXT,
        year TEXT,
        poster_path TEXT,
        status INTEGER DEFAULT 0,
        season INTEGER DEFAULT 0,
        episodes TEXT DEFAULT '',
        request_type TEXT DEFAULT 'new',
        series_id TEXT DEFAULT '',
        reject_reason TEXT,
        created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
        updated_at DATETIME DEFAULT CURRENT_TIMESTAMP, assignee_id TEXT DEFAULT '', assignee_name TEXT DEFAULT '', accepted_at DATETIME, sla_due_at DATETIME, sla_reminded_at DATETIME,
        PRIMARY KEY (tmdb_id, season)
    );

-- [mediahub.db] TABLE msg_conversations
CREATE TABLE msg_conversations (
        id INTEGER PRIMARY KEY AUTOINCREMENT,
        user_id TEXT NOT NULL,
        username TEXT,
        user_avatar TEXT,
        last_message TEXT,
        last_time DATETIME DEFAULT CURRENT_TIMESTAMP,
        unread_admin INTEGER DEFAULT 0,
        unread_user INTEGER DEFAULT 0,
        created_at DATETIME DEFAULT CURRENT_TIMESTAMP
    );

-- [mediahub.db] TABLE msg_items
CREATE TABLE msg_items (
        id INTEGER PRIMARY KEY AUTOINCREMENT,
        conversation_id INTEGER,
        sender_type TEXT DEFAULT 'admin',
        sender_id TEXT,
        sender_name TEXT,
        content TEXT,
        created_at DATETIME DEFAULT CURRENT_TIMESTAMP
    );

-- [mediahub.db] TABLE msg_notify_block
CREATE TABLE msg_notify_block (
        id INTEGER PRIMARY KEY AUTOINCREMENT,
        user_id TEXT NOT NULL,
        created_at DATETIME DEFAULT CURRENT_TIMESTAMP
    );

-- [mediahub.db] TABLE notification_deliveries
CREATE TABLE notification_deliveries (
        id INTEGER PRIMARY KEY AUTOINCREMENT,
        channel TEXT NOT NULL,
        target_masked TEXT DEFAULT '',
        message_type TEXT DEFAULT 'text',
        status TEXT DEFAULT 'success',
        content_preview TEXT DEFAULT '',
        error TEXT DEFAULT '',
        response_code TEXT DEFAULT '',
        retry_payload TEXT DEFAULT '',
        retryable INTEGER DEFAULT 0,
        source TEXT DEFAULT 'system',
        parent_delivery_id INTEGER,
        retry_count INTEGER DEFAULT 0,
        created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
        updated_at DATETIME DEFAULT CURRENT_TIMESTAMP,
        last_retry_at DATETIME
    );

-- [mediahub.db] TABLE notify_msg_links
CREATE TABLE notify_msg_links (
        id INTEGER PRIMARY KEY AUTOINCREMENT,
        request_key TEXT NOT NULL,
        chat_id TEXT NOT NULL,
        message_id INTEGER NOT NULL,
        created_at DATETIME DEFAULT CURRENT_TIMESTAMP
    );

-- [mediahub.db] TABLE notify_mutes
CREATE TABLE notify_mutes (id INTEGER PRIMARY KEY AUTOINCREMENT, user_id TEXT, mute_type TEXT, mute_target TEXT, created_at DATETIME DEFAULT CURRENT_TIMESTAMP, UNIQUE(user_id, mute_type, mute_target));

-- [mediahub.db] TABLE notify_rules
CREATE TABLE notify_rules (
        id INTEGER PRIMARY KEY AUTOINCREMENT,
        notify_type TEXT UNIQUE NOT NULL,
        notify_name TEXT NOT NULL,
        channels TEXT DEFAULT '[]',
        enabled INTEGER DEFAULT 1,
        config TEXT DEFAULT '{}',
        created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
        updated_at DATETIME DEFAULT CURRENT_TIMESTAMP
    );

-- [mediahub.db] TABLE pk_invitations
CREATE TABLE pk_invitations (
            id INTEGER PRIMARY KEY AUTOINCREMENT,
            challenger_id TEXT,
            challenger_name TEXT,
            challenger_tg_name TEXT,
            target_id TEXT,
            target_name TEXT,
            target_tg_name TEXT,
            points INTEGER,
            chat_id TEXT,
            message_id TEXT,
            command_message_id TEXT,
            created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
            expires_at DATETIME,
            status TEXT DEFAULT 'pending'
        );

-- [mediahub.db] TABLE pk_logs
CREATE TABLE pk_logs (
            id INTEGER PRIMARY KEY AUTOINCREMENT,
            challenger_id TEXT,
            challenger_name TEXT,
            target_id TEXT,
            target_name TEXT,
            points INTEGER,
            challenger_roll INTEGER,
            target_roll INTEGER,
            winner_id TEXT,
            winner_name TEXT,
            tax INTEGER,
            created_at DATETIME DEFAULT CURRENT_TIMESTAMP
        );

-- [mediahub.db] TABLE plugin_logs
CREATE TABLE plugin_logs (
        id INTEGER PRIMARY KEY AUTOINCREMENT,
        plugin_id TEXT NOT NULL,
        level TEXT DEFAULT 'info',
        message TEXT NOT NULL,
        created_at DATETIME DEFAULT CURRENT_TIMESTAMP
    );

-- [mediahub.db] TABLE plugin_state
CREATE TABLE plugin_state (plugin_id TEXT PRIMARY KEY, enabled INTEGER DEFAULT 0, config TEXT DEFAULT '{}');

-- [mediahub.db] TABLE point_checkin_streak
CREATE TABLE point_checkin_streak (
            user_id TEXT PRIMARY KEY,
            streak_count INTEGER DEFAULT 0,
            last_checkin DATE
        );

-- [mediahub.db] TABLE point_config
CREATE TABLE point_config (key TEXT PRIMARY KEY, value TEXT);

-- [mediahub.db] TABLE point_logs
CREATE TABLE point_logs (id INTEGER PRIMARY KEY AUTOINCREMENT, user_id TEXT, username TEXT, action TEXT, amount INTEGER, balance INTEGER, created_at DATETIME DEFAULT CURRENT_TIMESTAMP);

-- [mediahub.db] TABLE point_red_packet_logs
CREATE TABLE point_red_packet_logs (
            id INTEGER PRIMARY KEY AUTOINCREMENT,
            packet_id INTEGER,
            user_id TEXT,
            user_name TEXT,
            amount INTEGER,
            created_at DATETIME DEFAULT CURRENT_TIMESTAMP
        );

-- [mediahub.db] TABLE point_red_packets
CREATE TABLE point_red_packets (
            id INTEGER PRIMARY KEY AUTOINCREMENT,
            total_amount INTEGER,
            remain_amount INTEGER,
            total_count INTEGER,
            remain_count INTEGER,
            creator_id TEXT,
            creator_name TEXT,
            chat_id TEXT,
            message_id TEXT,
            created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
            expires_at DATETIME
        );

-- [mediahub.db] TABLE point_redemptions
CREATE TABLE point_redemptions (
        user_id TEXT NOT NULL, request_id TEXT NOT NULL, item_id TEXT NOT NULL,
        response TEXT NOT NULL, sync_status TEXT NOT NULL DEFAULT 'none',
        attempts INTEGER NOT NULL DEFAULT 0, next_attempt REAL NOT NULL DEFAULT 0,
        created_at REAL NOT NULL, PRIMARY KEY(user_id, request_id)
    );

-- [mediahub.db] TABLE point_rob_logs
CREATE TABLE point_rob_logs (
            id INTEGER PRIMARY KEY AUTOINCREMENT,
            from_user_id TEXT,
            from_user_name TEXT,
            to_user_id TEXT,
            to_user_name TEXT,
            amount INTEGER,
            success INTEGER DEFAULT 0,
            counter_amount INTEGER DEFAULT 0,
            created_at DATETIME DEFAULT CURRENT_TIMESTAMP
        );

-- [mediahub.db] TABLE point_transfer_logs
CREATE TABLE point_transfer_logs (
            id INTEGER PRIMARY KEY AUTOINCREMENT,
            from_user_id TEXT,
            from_user_name TEXT,
            to_user_id TEXT,
            to_user_name TEXT,
            amount INTEGER,
            fee INTEGER,
            created_at DATETIME DEFAULT CURRENT_TIMESTAMP
        );

-- [mediahub.db] TABLE pwa_config
CREATE TABLE pwa_config (
                key TEXT PRIMARY KEY,
                value TEXT
            );

-- [mediahub.db] TABLE rate_limit_records
CREATE TABLE rate_limit_records (
                ip_address TEXT NOT NULL,
                path TEXT NOT NULL,
                timestamp REAL NOT NULL
            );

-- [mediahub.db] TABLE renewal_code_receipts
CREATE TABLE renewal_code_receipts (
        request_id TEXT PRIMARY KEY, user_id TEXT NOT NULL, code_hash TEXT NOT NULL,
        response TEXT NOT NULL, sync_status TEXT NOT NULL DEFAULT 'pending',
        attempts INTEGER NOT NULL DEFAULT 0, next_attempt REAL NOT NULL DEFAULT 0,
        last_error TEXT NOT NULL DEFAULT '', created_at REAL NOT NULL
    );

-- [mediahub.db] TABLE request_auto_jobs
CREATE TABLE request_auto_jobs (id INTEGER PRIMARY KEY AUTOINCREMENT, dedupe_key TEXT NOT NULL, tmdb_id INTEGER NOT NULL, season INTEGER NOT NULL DEFAULT 0, media_type TEXT NOT NULL, title TEXT DEFAULT '', year TEXT DEFAULT '', request_type TEXT DEFAULT 'new', episodes TEXT DEFAULT '', provider TEXT DEFAULT '', status TEXT NOT NULL DEFAULT 'queued', selected_slug TEXT DEFAULT '', selected_title TEXT DEFAULT '', selected_score INTEGER, attempts INTEGER NOT NULL DEFAULT 0, available_at REAL NOT NULL DEFAULT 0, started_at REAL NOT NULL DEFAULT 0, finished_at REAL NOT NULL DEFAULT 0, lease_until REAL NOT NULL DEFAULT 0, details TEXT NOT NULL DEFAULT '{}', error_message TEXT DEFAULT '', created_at DATETIME DEFAULT CURRENT_TIMESTAMP, updated_at DATETIME DEFAULT CURRENT_TIMESTAMP);

-- [mediahub.db] TABLE request_auto_settings
CREATE TABLE request_auto_settings (id INTEGER PRIMARY KEY CHECK(id = 1), enabled INTEGER NOT NULL DEFAULT 0, config TEXT NOT NULL DEFAULT '{}', updated_at DATETIME DEFAULT CURRENT_TIMESTAMP);

-- [mediahub.db] TABLE request_overdue_auto_checks
CREATE TABLE request_overdue_auto_checks (
                    tmdb_id INTEGER NOT NULL,
                    season INTEGER NOT NULL DEFAULT 0,
                    check_date TEXT NOT NULL,
                    checked_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
                    request_status INTEGER NOT NULL DEFAULT 0,
                    result TEXT NOT NULL DEFAULT 'checking',
                    resource_count INTEGER NOT NULL DEFAULT 0,
                    selected_title TEXT DEFAULT '',
                    selected_score INTEGER,
                    auto_job_id INTEGER,
                    message TEXT DEFAULT '',
                    updated_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
                    PRIMARY KEY (tmdb_id, season, check_date)
                );

-- [mediahub.db] TABLE request_overdue_auto_runs
CREATE TABLE request_overdue_auto_runs (
                    run_date TEXT PRIMARY KEY,
                    status TEXT NOT NULL DEFAULT 'running',
                    started_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
                    finished_at TEXT,
                    scanned INTEGER NOT NULL DEFAULT 0,
                    checked INTEGER NOT NULL DEFAULT 0,
                    no_resource INTEGER NOT NULL DEFAULT 0,
                    filtered INTEGER NOT NULL DEFAULT 0,
                    queued INTEGER NOT NULL DEFAULT 0,
                    skipped INTEGER NOT NULL DEFAULT 0,
                    errors INTEGER NOT NULL DEFAULT 0,
                    message TEXT DEFAULT '',
                    updated_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP
                );

-- [mediahub.db] TABLE request_quick_approvals
CREATE TABLE request_quick_approvals (
            id INTEGER PRIMARY KEY, source TEXT UNIQUE NOT NULL,
            event_id INTEGER NOT NULL, tmdb_id INTEGER NOT NULL, season INTEGER NOT NULL,
            status TEXT NOT NULL DEFAULT 'queued', submission TEXT NOT NULL,
            actor_id TEXT, actor_name TEXT, message TEXT DEFAULT '',
            transfer_started INTEGER NOT NULL DEFAULT 0,
            created_at TEXT DEFAULT CURRENT_TIMESTAMP, updated_at TEXT DEFAULT CURRENT_TIMESTAMP);

-- [mediahub.db] TABLE request_users
CREATE TABLE request_users (id INTEGER PRIMARY KEY AUTOINCREMENT, tmdb_id INTEGER, user_id TEXT, username TEXT, season INTEGER DEFAULT 0, requested_at DATETIME DEFAULT CURRENT_TIMESTAMP, UNIQUE(tmdb_id, user_id, season));

-- [mediahub.db] TABLE risk_logs
CREATE TABLE risk_logs (id INTEGER PRIMARY KEY AUTOINCREMENT, user_id TEXT, username TEXT, action TEXT, reason TEXT, created_at DATETIME DEFAULT CURRENT_TIMESTAMP);

-- [mediahub.db] TABLE scratch_card_slots
CREATE TABLE scratch_card_slots (
        id INTEGER PRIMARY KEY AUTOINCREMENT,
        card_id INTEGER NOT NULL,
        slot_number INTEGER NOT NULL,
        prize_amount INTEGER NOT NULL,
        is_scratched INTEGER DEFAULT 0,
        user_id TEXT,
        username TEXT,
        scratched_at DATETIME,
        created_at DATETIME DEFAULT CURRENT_TIMESTAMP
    );

-- [mediahub.db] TABLE scratch_cards
CREATE TABLE scratch_cards (
        id INTEGER PRIMARY KEY AUTOINCREMENT,
        total_slots INTEGER DEFAULT 9,
        filled_slots INTEGER DEFAULT 0,
        price INTEGER DEFAULT 100,
        status TEXT DEFAULT 'active',
        created_by TEXT,
        chat_id TEXT DEFAULT '',
        message_id INTEGER DEFAULT 0,
        created_at DATETIME DEFAULT CURRENT_TIMESTAMP
    );

-- [mediahub.db] TABLE season_poster_cache
CREATE TABLE season_poster_cache (
                series_id TEXT PRIMARY KEY,
                series_name TEXT,
                season_count INTEGER,
                last_season_number INTEGER,
                last_updated TEXT
            );

-- [mediahub.db] TABLE season_poster_logs
CREATE TABLE season_poster_logs (
                id INTEGER PRIMARY KEY AUTOINCREMENT,
                time TEXT NOT NULL,
                series_id TEXT,
                series_name TEXT,
                season_number INTEGER,
                old_poster TEXT,
                new_poster TEXT,
                success INTEGER,
                message TEXT
            );

-- [mediahub.db] TABLE sessions
CREATE TABLE sessions (
        session_id TEXT PRIMARY KEY,
        data TEXT NOT NULL DEFAULT '{}',
        created_at REAL NOT NULL,
        expires_at REAL NOT NULL
    , signature TEXT NOT NULL DEFAULT '', user_id TEXT DEFAULT '');

-- [mediahub.db] TABLE smart_collection_items
CREATE TABLE smart_collection_items (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    collection_id INTEGER NOT NULL,
    item_id TEXT NOT NULL,
    tmdb_id TEXT,
    title TEXT,
    sort_order INTEGER DEFAULT 0,
    added_at TEXT,
    FOREIGN KEY (collection_id) REFERENCES smart_collections(id) ON DELETE CASCADE,
    UNIQUE(collection_id, item_id)
);

-- [mediahub.db] TABLE smart_collection_sync_logs
CREATE TABLE smart_collection_sync_logs (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    collection_id INTEGER,
    action TEXT,
    status TEXT,
    message TEXT,
    count INTEGER DEFAULT 0,
    created_at TEXT
);

-- [mediahub.db] TABLE smart_collections
CREATE TABLE smart_collections (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    name TEXT NOT NULL UNIQUE,
    icon TEXT DEFAULT 'fa-layer-group',
    icon_color TEXT DEFAULT 'from-purple-500 to-pink-500',
    source_type TEXT DEFAULT 'tmdb_trending',
    source_config TEXT DEFAULT '{}',
    min_rating REAL DEFAULT 7.0,
    update_mode TEXT DEFAULT 'incremental',
    is_enabled INTEGER DEFAULT 1,
    last_sync TEXT,
    last_count INTEGER DEFAULT 0,
    created_at TEXT,
    updated_at TEXT
);

-- [mediahub.db] TABLE studio_checkin_runs
CREATE TABLE studio_checkin_runs (
                account_key TEXT, day TEXT, mode TEXT, trigger_type TEXT, status TEXT,
                attempts INTEGER DEFAULT 0, reward INTEGER, balance INTEGER, message TEXT,
                attempted_at TEXT, finished_at TEXT, next_retry REAL DEFAULT 0,
                PRIMARY KEY(account_key,day));

-- [mediahub.db] TABLE studio_forward_jobs
CREATE TABLE studio_forward_jobs (
                fingerprint TEXT PRIMARY KEY, title TEXT, status TEXT, resource_id TEXT,
                resource_url TEXT, message TEXT, created_at TEXT DEFAULT CURRENT_TIMESTAMP,
                updated_at TEXT DEFAULT CURRENT_TIMESTAMP);

-- [mediahub.db] TABLE studio_rss_items
CREATE TABLE studio_rss_items (
              run_id TEXT, item_key TEXT, rank INTEGER, source TEXT, title TEXT,
              stage TEXT DEFAULT 'pending', data TEXT, message TEXT DEFAULT '',
              remote_id TEXT, resource_url TEXT, updated_at TEXT DEFAULT CURRENT_TIMESTAMP,
              PRIMARY KEY(run_id,item_key));

-- [mediahub.db] TABLE studio_rss_runs
CREATE TABLE studio_rss_runs (
              id TEXT PRIMARY KEY, day TEXT NOT NULL, trigger TEXT, status TEXT,
              limit_n INTEGER, config TEXT, feeds_loaded INTEGER DEFAULT 0,
              stop_requested INTEGER DEFAULT 0, message TEXT DEFAULT '',
              created_at TEXT DEFAULT CURRENT_TIMESTAMP, updated_at TEXT DEFAULT CURRENT_TIMESTAMP);

-- [mediahub.db] TABLE studio_rss_schedule
CREATE TABLE studio_rss_schedule (day TEXT PRIMARY KEY, run_id TEXT);

-- [mediahub.db] TABLE studio_tg_channels
CREATE TABLE studio_tg_channels (
                    channel TEXT PRIMARY KEY, initialized INTEGER NOT NULL DEFAULT 0,
                    watermark INTEGER NOT NULL DEFAULT 0, scan_head INTEGER NOT NULL DEFAULT 0,
                    scan_floor INTEGER NOT NULL DEFAULT 0, before_id INTEGER,
                    next_poll REAL NOT NULL DEFAULT 0, last_check REAL,
                    failures INTEGER NOT NULL DEFAULT 0, error TEXT NOT NULL DEFAULT '');

-- [mediahub.db] TABLE studio_tg_claims
CREATE TABLE studio_tg_claims (
                    share_key TEXT PRIMARY KEY, status TEXT NOT NULL,
                    resource_id TEXT, item_id TEXT, updated_at REAL NOT NULL);

-- [mediahub.db] TABLE studio_tg_items
CREATE TABLE studio_tg_items (
                    id TEXT PRIMARY KEY, channel TEXT NOT NULL, message_id INTEGER NOT NULL,
                    share_key TEXT, status TEXT NOT NULL DEFAULT 'pending', payload TEXT NOT NULL,
                    message TEXT NOT NULL DEFAULT '', resource_id TEXT, created_at REAL NOT NULL,
                    updated_at REAL NOT NULL, attempts INTEGER NOT NULL DEFAULT 0,
                    next_attempt REAL NOT NULL DEFAULT 0);

-- [mediahub.db] TABLE studio_tg_migrations
CREATE TABLE studio_tg_migrations (name TEXT PRIMARY KEY, applied_at REAL NOT NULL, affected INTEGER NOT NULL);

-- [mediahub.db] TABLE studio_tg_source_migrations
CREATE TABLE studio_tg_source_migrations(name TEXT PRIMARY KEY,applied_at REAL,affected INTEGER);

-- [mediahub.db] TABLE sys_dashboard
CREATE TABLE sys_dashboard (id INTEGER PRIMARY KEY DEFAULT 1, layout_json TEXT);

-- [mediahub.db] TABLE sys_license
CREATE TABLE sys_license (
                        license_key TEXT,
                        machine_id TEXT,
                        pro_token TEXT,
                        status TEXT DEFAULT 'free',
                        expire_date DATETIME,
                        last_checked DATETIME DEFAULT CURRENT_TIMESTAMP
                    , max_devices INTEGER, current_devices INTEGER);

-- [mediahub.db] TABLE sys_notifications
CREATE TABLE sys_notifications (
            id INTEGER PRIMARY KEY AUTOINCREMENT,
            type TEXT,
            title TEXT,
            message TEXT,
            is_read INTEGER DEFAULT 0,
            action_url TEXT,
            created_at DATETIME DEFAULT CURRENT_TIMESTAMP
        , is_cleared INTEGER DEFAULT 0, snoozed_until DATETIME, source_id TEXT DEFAULT '');

-- [mediahub.db] TABLE task_config
CREATE TABLE task_config (key TEXT PRIMARY KEY, value TEXT);

-- [mediahub.db] TABLE task_translations
CREATE TABLE task_translations (original_name TEXT PRIMARY KEY, translated_name TEXT);

-- [mediahub.db] TABLE temp_account_password_history
CREATE TABLE temp_account_password_history (
                    id INTEGER PRIMARY KEY AUTOINCREMENT,
                    account_id INTEGER NOT NULL,
                    old_password TEXT,
                    new_password TEXT NOT NULL,
                    updated_at TEXT NOT NULL,
                    notify_sent INTEGER DEFAULT 0,
                    FOREIGN KEY (account_id) REFERENCES temp_accounts(id)
                );

-- [mediahub.db] TABLE temp_accounts
CREATE TABLE temp_accounts (
                    id INTEGER PRIMARY KEY AUTOINCREMENT,
                    username TEXT NOT NULL UNIQUE,
                    emby_user_id TEXT,
                    current_password TEXT NOT NULL,
                    template_user_id TEXT,
                    allow_routes TEXT DEFAULT '',
                    block_routes TEXT DEFAULT '',
                    req_free INTEGER DEFAULT 0,
                    req_free_count INTEGER DEFAULT -1,
                    auto_update_enabled INTEGER DEFAULT 1,
                    update_interval_hours INTEGER DEFAULT 24,
                    update_interval_minutes INTEGER DEFAULT 0,
                    last_password_update TEXT,
                    next_password_update TEXT,
                    notify_tg INTEGER DEFAULT 1,
                    notify_wecom INTEGER DEFAULT 0,
                    enabled INTEGER DEFAULT 1,
                    created_at TEXT NOT NULL,
                    remark TEXT DEFAULT '临时账号',
                    tags TEXT DEFAULT ''
                , expires_at TEXT DEFAULT NULL, password_chars TEXT DEFAULT '');

-- [mediahub.db] TABLE tg_bot_users
CREATE TABLE tg_bot_users (
            tg_user_id TEXT PRIMARY KEY,
            tg_name TEXT DEFAULT '',
            first_seen DATETIME DEFAULT CURRENT_TIMESTAMP,
            last_seen DATETIME DEFAULT CURRENT_TIMESTAMP
        );

-- [mediahub.db] TABLE tg_channel_bindings
CREATE TABLE tg_channel_bindings (
            channel_id TEXT PRIMARY KEY,
            tg_user_id TEXT,
            channel_title TEXT DEFAULT '',
            bound_at DATETIME DEFAULT CURRENT_TIMESTAMP
        );

-- [mediahub.db] TABLE tg_rebind_requests
CREATE TABLE tg_rebind_requests (id INTEGER PRIMARY KEY AUTOINCREMENT, tg_user_id TEXT NOT NULL, tg_username TEXT DEFAULT '', tg_display_name TEXT DEFAULT '', old_emby_user_id TEXT, old_emby_username TEXT, new_emby_user_id TEXT NOT NULL, new_emby_username TEXT NOT NULL, status TEXT DEFAULT 'pending', reject_reason TEXT DEFAULT '', created_at DATETIME DEFAULT CURRENT_TIMESTAMP, updated_at DATETIME DEFAULT CURRENT_TIMESTAMP);

-- [mediahub.db] TABLE tg_reg_logs
CREATE TABLE tg_reg_logs (
            id INTEGER PRIMARY KEY AUTOINCREMENT,
            tg_user_id TEXT,
            emby_username TEXT,
            emby_user_id TEXT,
            reg_type TEXT DEFAULT 'open',
            created_at DATETIME DEFAULT CURRENT_TIMESTAMP
        );

-- [mediahub.db] TABLE tg_user_bindings
CREATE TABLE tg_user_bindings (
            tg_user_id TEXT PRIMARY KEY,
            emby_user_id TEXT,
            emby_username TEXT,
            tg_username TEXT,
            tg_display_name TEXT,
            init_password TEXT DEFAULT '',
            bound_at DATETIME DEFAULT CURRENT_TIMESTAMP
        , notify_enabled INTEGER DEFAULT 0);

-- [mediahub.db] TABLE tg_user_blacklist
CREATE TABLE tg_user_blacklist (
            tg_user_id TEXT PRIMARY KEY,
            reason TEXT DEFAULT '',
            created_at DATETIME DEFAULT CURRENT_TIMESTAMP
        );

-- [mediahub.db] TABLE tv_calendar_cache
CREATE TABLE tv_calendar_cache (id TEXT PRIMARY KEY, series_id TEXT, season INTEGER, episode INTEGER, air_date TEXT, status TEXT, data_json TEXT);

-- [mediahub.db] TABLE tv_calendar_refresh_receipts
CREATE TABLE tv_calendar_refresh_receipts (
        week_start TEXT PRIMARY KEY, checked_at REAL NOT NULL, retry_after REAL NOT NULL,
        warning TEXT NOT NULL DEFAULT '', error TEXT NOT NULL DEFAULT '', series_ids TEXT NOT NULL
    );

-- [mediahub.db] TABLE tv_calendar_sync_state
CREATE TABLE tv_calendar_sync_state (week_start TEXT PRIMARY KEY, checked_at REAL NOT NULL, series_ids TEXT NOT NULL);

-- [mediahub.db] TABLE tv_series_status
CREATE TABLE tv_series_status (tmdb_id TEXT PRIMARY KEY, series_name TEXT, status TEXT DEFAULT 'continuing', last_checked TEXT, updated_at TEXT);

-- [mediahub.db] TABLE user_achievement_unlocks
CREATE TABLE user_achievement_unlocks (
        user_id TEXT NOT NULL,
        achievement_key TEXT NOT NULL,
        achievement_name TEXT DEFAULT '',
        unlocked_at DATETIME DEFAULT CURRENT_TIMESTAMP,
        notified INTEGER DEFAULT 0,
        rewarded INTEGER DEFAULT 0,
        PRIMARY KEY(user_id, achievement_key)
    );

-- [mediahub.db] TABLE user_audit_logs
CREATE TABLE user_audit_logs (
        id INTEGER PRIMARY KEY AUTOINCREMENT,
        admin_id TEXT NOT NULL,
        admin_name TEXT NOT NULL,
        action TEXT NOT NULL,
        target_user_id TEXT,
        target_user_name TEXT,
        target_count INTEGER DEFAULT 0,
        details TEXT DEFAULT '',
        ip_address TEXT DEFAULT '',
        created_at TEXT NOT NULL
    );

-- [mediahub.db] TABLE user_health_snapshots
CREATE TABLE user_health_snapshots (
        id INTEGER PRIMARY KEY AUTOINCREMENT,
        user_id TEXT NOT NULL,
        snapshot_date TEXT NOT NULL,
        score INTEGER NOT NULL DEFAULT 0,
        segment TEXT NOT NULL DEFAULT 'active',
        level_name TEXT DEFAULT '',
        month_xp INTEGER DEFAULT 0,
        metrics_json TEXT DEFAULT '{}',
        created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
        updated_at DATETIME DEFAULT CURRENT_TIMESTAMP,
        UNIQUE(user_id, snapshot_date)
    );

-- [mediahub.db] TABLE user_mutes
CREATE TABLE user_mutes (
        id INTEGER PRIMARY KEY AUTOINCREMENT,
        user_id TEXT NOT NULL,
        username TEXT,
        is_muted INTEGER DEFAULT 1,
        muted_until TEXT,
        muted_reason TEXT,
        muted_by TEXT,
        muted_by_name TEXT,
        muted_at TEXT DEFAULT CURRENT_TIMESTAMP,
        created_at TEXT DEFAULT CURRENT_TIMESTAMP,
        UNIQUE(user_id)
    );

-- [mediahub.db] TABLE user_operations_alert_state
CREATE TABLE user_operations_alert_state (
        user_id TEXT NOT NULL,
        alert_type TEXT NOT NULL,
        fingerprint TEXT DEFAULT '',
        last_sent_at DATETIME,
        PRIMARY KEY(user_id, alert_type)
    );

-- [mediahub.db] TABLE user_operations_settings
CREATE TABLE user_operations_settings (
        key TEXT PRIMARY KEY,
        value TEXT DEFAULT '',
        updated_at DATETIME DEFAULT CURRENT_TIMESTAMP
    );

-- [mediahub.db] TABLE user_operations_views
CREATE TABLE user_operations_views (
        id INTEGER PRIMARY KEY AUTOINCREMENT,
        name TEXT NOT NULL,
        owner_id TEXT DEFAULT 'admin',
        filters_json TEXT DEFAULT '{}',
        created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
        updated_at DATETIME DEFAULT CURRENT_TIMESTAMP
    );

-- [mediahub.db] TABLE user_tags
CREATE TABLE user_tags (id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT UNIQUE NOT NULL, color TEXT DEFAULT 'blue', created_at DATETIME DEFAULT CURRENT_TIMESTAMP);

-- [mediahub.db] TABLE users_meta
CREATE TABLE users_meta (user_id TEXT PRIMARY KEY, expire_date TEXT, note TEXT, created_at TEXT, max_concurrent INTEGER, risk_level TEXT DEFAULT 'safe', is_vip INTEGER DEFAULT 0, points INTEGER DEFAULT 0, block_routes TEXT DEFAULT '', allow_routes TEXT DEFAULT '', remark TEXT DEFAULT '', admin_disabled INTEGER DEFAULT 0, req_free INTEGER DEFAULT 0, req_free_count INTEGER DEFAULT -1, tags TEXT DEFAULT '', admin_enabled_folders TEXT, hidden_libraries TEXT);

-- [mediahub.db] TABLE webhook_dispatches
CREATE TABLE webhook_dispatches (
        event_key TEXT NOT NULL, handler_key TEXT NOT NULL, event_type TEXT NOT NULL,
        payload TEXT NOT NULL, status TEXT NOT NULL DEFAULT 'pending', error TEXT NOT NULL DEFAULT '',
        created_at REAL NOT NULL, updated_at REAL NOT NULL,
        PRIMARY KEY(event_key, handler_key)
    );

-- [mediahub.db] TABLE webhook_events
CREATE TABLE webhook_events (
        id INTEGER PRIMARY KEY AUTOINCREMENT,
        event_uid TEXT NOT NULL,
        event_name TEXT DEFAULT '',
        status TEXT DEFAULT 'received',
        source_ip TEXT DEFAULT '',
        content_type TEXT DEFAULT '',
        payload TEXT DEFAULT '{}',
        payload_size INTEGER DEFAULT 0,
        message TEXT DEFAULT '',
        is_replay INTEGER DEFAULT 0,
        parent_event_id INTEGER,
        replay_count INTEGER DEFAULT 0,
        received_at DATETIME DEFAULT CURRENT_TIMESTAMP,
        processed_at DATETIME,
        last_replayed_at DATETIME
    );

-- [mediahub.db] INDEX ep_calendar_due
CREATE INDEX ep_calendar_due ON ep_calendar_series(week,state,next_at);

-- [mediahub.db] INDEX idx_api_tokens_hash
CREATE INDEX idx_api_tokens_hash ON api_tokens(token_hash);

-- [mediahub.db] INDEX idx_api_tokens_token
CREATE INDEX idx_api_tokens_token ON api_tokens(token);

-- [mediahub.db] INDEX idx_api_tokens_user
CREATE INDEX idx_api_tokens_user ON api_tokens(user_id);

-- [mediahub.db] INDEX idx_audit_action
CREATE INDEX idx_audit_action ON audit_logs(action);

-- [mediahub.db] INDEX idx_audit_timestamp
CREATE INDEX idx_audit_timestamp ON audit_logs(timestamp);

-- [mediahub.db] INDEX idx_audit_user_id
CREATE INDEX idx_audit_user_id ON audit_logs(user_id);

-- [mediahub.db] INDEX idx_calendar_air_date
CREATE INDEX idx_calendar_air_date ON tv_calendar_cache(air_date);

-- [mediahub.db] INDEX idx_calendar_series_id
CREATE INDEX idx_calendar_series_id ON tv_calendar_cache(series_id);

-- [mediahub.db] INDEX idx_code_push_user
CREATE INDEX idx_code_push_user
  ON code_search_pushes(user_id, created_at DESC);

-- [mediahub.db] INDEX idx_code_push_user_hash
CREATE UNIQUE INDEX idx_code_push_user_hash
  ON code_search_pushes(user_id, magnet_hash);

-- [mediahub.db] INDEX idx_code_unlock_user
CREATE INDEX idx_code_unlock_user
  ON code_search_unlocks(user_id, created_at DESC);

-- [mediahub.db] INDEX idx_code_unlock_user_code
CREATE UNIQUE INDEX idx_code_unlock_user_code
  ON code_search_unlocks(user_id, code);

-- [mediahub.db] INDEX idx_download_links_request
CREATE INDEX idx_download_links_request ON download_task_links(request_id);

-- [mediahub.db] INDEX idx_download_links_tmdb
CREATE INDEX idx_download_links_tmdb ON download_task_links(tmdb_id, season);

-- [mediahub.db] INDEX idx_download_traffic_bucket
CREATE INDEX idx_download_traffic_bucket ON download_traffic_samples(bucket_start);

-- [mediahub.db] INDEX idx_frontend_events_last_seen
CREATE INDEX idx_frontend_events_last_seen ON frontend_events(last_seen DESC);

-- [mediahub.db] INDEX idx_frontend_events_type
CREATE INDEX idx_frontend_events_type ON frontend_events(event_type, last_seen DESC);

-- [mediahub.db] INDEX idx_hdhive_accounts_primary
CREATE UNIQUE INDEX idx_hdhive_accounts_primary
                    ON hdhive_accounts(is_primary) WHERE is_primary = 1;

-- [mediahub.db] INDEX idx_hdhive_accounts_remote
CREATE UNIQUE INDEX idx_hdhive_accounts_remote
                    ON hdhive_accounts(remote_user_id)
                    WHERE remote_user_id IS NOT NULL AND remote_user_id != '';

-- [mediahub.db] INDEX idx_hdhive_checkin_due
CREATE INDEX idx_hdhive_checkin_due
                    ON hdhive_checkin_history(status, scheduled_at);

-- [mediahub.db] INDEX idx_hdhive_unlock_due
CREATE INDEX idx_hdhive_unlock_due
                    ON hdhive_unlock_jobs(status, available_at, id);

-- [mediahub.db] INDEX idx_hdhive_unlock_recent
CREATE INDEX idx_hdhive_unlock_recent
                    ON hdhive_unlock_jobs(account_id, started_at);

-- [mediahub.db] INDEX idx_login_failures_key
CREATE INDEX idx_login_failures_key ON login_failures(lock_key);

-- [mediahub.db] INDEX idx_login_failures_locked
CREATE INDEX idx_login_failures_locked ON login_failures(locked_until);

-- [mediahub.db] INDEX idx_login_failures_type
CREATE INDEX idx_login_failures_type ON login_failures(lock_type);

-- [mediahub.db] INDEX idx_media_request_events_target
CREATE INDEX idx_media_request_events_target ON media_request_events(tmdb_id, season, id DESC);

-- [mediahub.db] INDEX idx_media_requests_status
CREATE INDEX idx_media_requests_status ON media_requests(status);

-- [mediahub.db] INDEX idx_media_requests_status_created
CREATE INDEX idx_media_requests_status_created ON media_requests(status, created_at DESC);

-- [mediahub.db] INDEX idx_media_requests_status_sla
CREATE INDEX idx_media_requests_status_sla ON media_requests(status, sla_due_at);

-- [mediahub.db] INDEX idx_media_requests_type_created
CREATE INDEX idx_media_requests_type_created ON media_requests(request_type, created_at DESC);

-- [mediahub.db] INDEX idx_msg_conversations_user
CREATE INDEX idx_msg_conversations_user ON msg_conversations(user_id);

-- [mediahub.db] INDEX idx_msg_items_conv
CREATE INDEX idx_msg_items_conv ON msg_items(conversation_id);

-- [mediahub.db] INDEX idx_msg_items_conv_id
CREATE INDEX idx_msg_items_conv_id ON msg_items(conversation_id, id);

-- [mediahub.db] INDEX idx_notification_deliveries_channel_status
CREATE INDEX idx_notification_deliveries_channel_status ON notification_deliveries(channel, status);

-- [mediahub.db] INDEX idx_notification_deliveries_created
CREATE INDEX idx_notification_deliveries_created ON notification_deliveries(id DESC);

-- [mediahub.db] INDEX idx_notify_links_key
CREATE INDEX idx_notify_links_key ON notify_msg_links(request_key);

-- [mediahub.db] INDEX idx_plugin_logs_plugin_id
CREATE INDEX idx_plugin_logs_plugin_id ON plugin_logs(plugin_id);

-- [mediahub.db] INDEX idx_point_logs_uid
CREATE INDEX idx_point_logs_uid ON point_logs(user_id, created_at);

-- [mediahub.db] INDEX idx_point_logs_user
CREATE INDEX idx_point_logs_user ON point_logs(user_id);

-- [mediahub.db] INDEX idx_point_redemption_pending
CREATE INDEX idx_point_redemption_pending ON point_redemptions(sync_status,next_attempt);

-- [mediahub.db] INDEX idx_rate_limit_ip_ts
CREATE INDEX idx_rate_limit_ip_ts
                ON rate_limit_records(ip_address, timestamp);

-- [mediahub.db] INDEX idx_red_packet_logs_pid
CREATE INDEX idx_red_packet_logs_pid ON point_red_packet_logs(packet_id, user_id);

-- [mediahub.db] INDEX idx_renewal_code_pending
CREATE INDEX idx_renewal_code_pending ON renewal_code_receipts(sync_status,next_attempt);

-- [mediahub.db] INDEX idx_request_auto_jobs_active_target
CREATE UNIQUE INDEX idx_request_auto_jobs_active_target ON request_auto_jobs(tmdb_id, season) WHERE status IN ('queued', 'processing', 'mp_subscribed', 'hdhive_queued', 'waiting_library', 'manual_required');

-- [mediahub.db] INDEX idx_request_auto_jobs_status_available
CREATE INDEX idx_request_auto_jobs_status_available ON request_auto_jobs(status, available_at, id);

-- [mediahub.db] INDEX idx_request_auto_jobs_target
CREATE INDEX idx_request_auto_jobs_target ON request_auto_jobs(tmdb_id, season, id DESC);

-- [mediahub.db] INDEX idx_request_overdue_auto_checks_recent
CREATE INDEX idx_request_overdue_auto_checks_recent
                    ON request_overdue_auto_checks(checked_at DESC);

-- [mediahub.db] INDEX idx_request_users_target
CREATE INDEX idx_request_users_target ON request_users(tmdb_id, season);

-- [mediahub.db] INDEX idx_risk_logs_time
CREATE INDEX idx_risk_logs_time ON risk_logs(created_at);

-- [mediahub.db] INDEX idx_risk_logs_user
CREATE INDEX idx_risk_logs_user ON risk_logs(user_id);

-- [mediahub.db] INDEX idx_rob_logs_from
CREATE INDEX idx_rob_logs_from ON point_rob_logs(from_user_id, created_at);

-- [mediahub.db] INDEX idx_rob_logs_to
CREATE INDEX idx_rob_logs_to ON point_rob_logs(to_user_id, created_at);

-- [mediahub.db] INDEX idx_series_status_tmdb
CREATE INDEX idx_series_status_tmdb ON tv_series_status(tmdb_id);

-- [mediahub.db] INDEX idx_sessions_expires
CREATE INDEX idx_sessions_expires ON sessions(expires_at);

-- [mediahub.db] INDEX idx_sessions_user_id
CREATE INDEX idx_sessions_user_id ON sessions(user_id);

-- [mediahub.db] INDEX idx_tv_calendar_air_date
CREATE INDEX idx_tv_calendar_air_date ON tv_calendar_cache(air_date);

-- [mediahub.db] INDEX idx_tv_calendar_series_id
CREATE INDEX idx_tv_calendar_series_id ON tv_calendar_cache(series_id);

-- [mediahub.db] INDEX idx_user_health_snapshots_user_date
CREATE INDEX idx_user_health_snapshots_user_date ON user_health_snapshots(user_id, snapshot_date DESC);

-- [mediahub.db] INDEX idx_users_meta_expire
CREATE INDEX idx_users_meta_expire ON users_meta(expire_date);

-- [mediahub.db] INDEX idx_webhook_dispatch_status
CREATE INDEX idx_webhook_dispatch_status ON webhook_dispatches(status,created_at);

-- [mediahub.db] INDEX idx_webhook_events_name_status
CREATE INDEX idx_webhook_events_name_status ON webhook_events(event_name, status);

-- [mediahub.db] INDEX idx_webhook_events_received
CREATE INDEX idx_webhook_events_received ON webhook_events(id DESC);

-- [mediahub.db] INDEX studio_rss_media
CREATE INDEX studio_rss_media ON studio_rss_items(remote_id,stage);

-- [mediahub.db] INDEX studio_tg_pending
CREATE INDEX studio_tg_pending ON studio_tg_items(status,next_attempt,created_at);

-- -----------------------------------------------------------------------------
-- DATABASE [AUX]: mediahub-115-gates.sqlite3
-- Source Path: /workspace/data/mediahub-115-gates.sqlite3
-- File Size: 57,344 bytes | Tables: 2 | Indexes: 3 | Views: 0 | Triggers: 0
-- -----------------------------------------------------------------------------

-- [mediahub-115-gates.sqlite3] TABLE gate_notification_state
CREATE TABLE gate_notification_state (
                    emby_id TEXT NOT NULL,
                    event TEXT NOT NULL,
                    last_attempt_at REAL,
                    sent_at REAL,
                    attempts INTEGER NOT NULL DEFAULT 0
                        CHECK (attempts >= 0),
                    PRIMARY KEY (emby_id, event),
                    FOREIGN KEY (emby_id)
                        REFERENCES gate_records (emby_id)
                        ON DELETE CASCADE
                );

-- [mediahub-115-gates.sqlite3] TABLE gate_records
CREATE TABLE gate_records (
                    emby_id TEXT PRIMARY KEY NOT NULL,
                    username TEXT NOT NULL,
                    channel TEXT NOT NULL
                        CHECK (channel IN ('web', 'tg')),
                    subject_id TEXT NOT NULL,
                    state TEXT NOT NULL
                        CHECK (
                            state IN (
                                'disabled_pending_bind',
                                'cms_bound_pending_activation',
                                'activation_failed',
                                'activated'
                            )
                        ),
                    original_policy_json TEXT,
                    recovery_token_digest TEXT NOT NULL UNIQUE
                        CHECK (length(recovery_token_digest) = 64),
                    client_key TEXT NOT NULL,
                    resume_expires_at REAL,
                    telegram_chat_id INTEGER,
                    telegram_message_id INTEGER,
                    created_at REAL NOT NULL,
                    updated_at REAL NOT NULL,
                    last_error TEXT,
                    version INTEGER NOT NULL DEFAULT 1
                        CHECK (version >= 1),
                    CHECK (
                        (
                            channel = 'web'
                            AND resume_expires_at IS NOT NULL
                        )
                        OR (
                            channel = 'tg'
                            AND resume_expires_at IS NULL
                        )
                    )
                );

-- [mediahub-115-gates.sqlite3] INDEX gate_notification_state_due
CREATE INDEX gate_notification_state_due
                    ON gate_notification_state (event, sent_at, last_attempt_at);

-- [mediahub-115-gates.sqlite3] INDEX gate_records_client_key
CREATE INDEX gate_records_client_key
                    ON gate_records (client_key);

-- [mediahub-115-gates.sqlite3] INDEX gate_records_tg_pending
CREATE INDEX gate_records_tg_pending
                    ON gate_records (
                        channel,
                        subject_id,
                        state,
                        updated_at DESC
                    );

-- -----------------------------------------------------------------------------
-- DATABASE [AUX]: mediahub-115-gates.sqlite3.playback.sqlite3
-- Source Path: /workspace/data/mediahub-115-gates.sqlite3.playback.sqlite3
-- File Size: 12,288 bytes | Tables: 1 | Indexes: 0 | Views: 0 | Triggers: 0
-- -----------------------------------------------------------------------------

-- [mediahub-115-gates.sqlite3.playback.sqlite3] TABLE playback_modes
CREATE TABLE playback_modes (user_id TEXT PRIMARY KEY, phase TEXT NOT NULL, before_policy TEXT NOT NULL, created_at REAL NOT NULL);

-- -----------------------------------------------------------------------------
-- DATABASE [AUX]: cms-115-health.sqlite3
-- Source Path: /workspace/data/cms-115-health.sqlite3
-- File Size: 12,288 bytes | Tables: 1 | Indexes: 0 | Views: 0 | Triggers: 0
-- -----------------------------------------------------------------------------

-- [cms-115-health.sqlite3] TABLE binding_health
CREATE TABLE binding_health (
                emby_id TEXT PRIMARY KEY, bind_id INTEGER NOT NULL, stamp TEXT NOT NULL,
                recipient TEXT NOT NULL, state TEXT NOT NULL, bad_checks INTEGER NOT NULL,
                checked_at REAL NOT NULL, next_check REAL NOT NULL, sent_at REAL NOT NULL DEFAULT 0,
                sending_until REAL NOT NULL DEFAULT 0, delivery TEXT NOT NULL DEFAULT '');

-- -----------------------------------------------------------------------------
-- DATABASE [AUX]: gaps-quick-import.sqlite3
-- Source Path: /workspace/data/gaps-quick-import.sqlite3
-- File Size: 45,056 bytes | Tables: 1 | Indexes: 0 | Views: 0 | Triggers: 0
-- -----------------------------------------------------------------------------

-- [gaps-quick-import.sqlite3] TABLE jobs
CREATE TABLE jobs (
                id INTEGER PRIMARY KEY, fingerprint TEXT UNIQUE NOT NULL,
                status TEXT NOT NULL, submission TEXT NOT NULL,
                transfer_started INTEGER NOT NULL DEFAULT 0,
                message TEXT NOT NULL DEFAULT '', coverage TEXT NOT NULL DEFAULT '{}',
                created_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
                updated_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP, reconcile_after REAL NOT NULL DEFAULT 0, reconcile_attempts INTEGER NOT NULL DEFAULT 0);

-- -----------------------------------------------------------------------------
-- DATABASE [AUX]: gaps-ai-import.sqlite3
-- Source Path: /workspace/data/gaps-ai-import.sqlite3
-- File Size: 16,384 bytes | Tables: 1 | Indexes: 1 | Views: 0 | Triggers: 0
-- -----------------------------------------------------------------------------

-- [gaps-ai-import.sqlite3] TABLE ai_jobs
CREATE TABLE ai_jobs (
                id INTEGER PRIMARY KEY AUTOINCREMENT,
                status TEXT NOT NULL,
                stage TEXT NOT NULL DEFAULT 'analyze',
                message TEXT NOT NULL DEFAULT '',
                stages_json TEXT NOT NULL DEFAULT '[]',
                result_json TEXT NOT NULL DEFAULT '{}',
                created_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
                updated_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP
            , fingerprint TEXT, request_json TEXT NOT NULL DEFAULT '{}', checkpoint_json TEXT NOT NULL DEFAULT '{}', transfer_started INTEGER NOT NULL DEFAULT 0, retry_after REAL NOT NULL DEFAULT 0, attempts INTEGER NOT NULL DEFAULT 0);

-- [gaps-ai-import.sqlite3] INDEX ai_job_fingerprint
CREATE UNIQUE INDEX ai_job_fingerprint ON ai_jobs(fingerprint);

-- -----------------------------------------------------------------------------
-- DATABASE [AUX]: request-ai-assistant.sqlite3
-- Source Path: /workspace/data/request-ai-assistant.sqlite3
-- File Size: 1,073,152 bytes | Tables: 4 | Indexes: 7 | Views: 0 | Triggers: 0
-- -----------------------------------------------------------------------------

-- [request-ai-assistant.sqlite3] TABLE ai_analyses
CREATE TABLE ai_analyses (
                    id INTEGER PRIMARY KEY AUTOINCREMENT,
                    ticket_type TEXT NOT NULL,
                    ticket_key TEXT NOT NULL,
                    tmdb_id INTEGER NOT NULL DEFAULT 0,
                    season INTEGER NOT NULL DEFAULT 0,
                    feedback_id INTEGER NOT NULL DEFAULT 0,
                    media_type TEXT NOT NULL DEFAULT 'tv',
                    title TEXT NOT NULL DEFAULT '',
                    engine TEXT NOT NULL DEFAULT '',
                    model TEXT NOT NULL DEFAULT '',
                    summary TEXT NOT NULL DEFAULT '',
                    diagnosis_json TEXT NOT NULL DEFAULT '{}',
                    actor_id TEXT NOT NULL DEFAULT '',
                    actor_name TEXT NOT NULL DEFAULT '',
                    created_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP
                );

-- [request-ai-assistant.sqlite3] TABLE ai_delete_approvals
CREATE TABLE ai_delete_approvals (
                    id INTEGER PRIMARY KEY AUTOINCREMENT,
                    ticket_type TEXT NOT NULL,
                    ticket_key TEXT NOT NULL,
                    tmdb_id INTEGER NOT NULL DEFAULT 0,
                    season INTEGER NOT NULL DEFAULT 0,
                    feedback_id INTEGER NOT NULL DEFAULT 0,
                    title TEXT NOT NULL DEFAULT '',
                    reason TEXT NOT NULL DEFAULT '',
                    status TEXT NOT NULL DEFAULT 'pending',
                    targets_json TEXT NOT NULL DEFAULT '[]',
                    selected_json TEXT NOT NULL DEFAULT '{}',
                    execution_json TEXT NOT NULL DEFAULT '{}',
                    requested_by_id TEXT NOT NULL DEFAULT '',
                    requested_by_name TEXT NOT NULL DEFAULT '',
                    requested_by_role TEXT NOT NULL DEFAULT '',
                    reviewed_by_id TEXT NOT NULL DEFAULT '',
                    reviewed_by_name TEXT NOT NULL DEFAULT '',
                    review_note TEXT NOT NULL DEFAULT '',
                    created_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
                    reviewed_at TEXT DEFAULT NULL,
                    executed_at TEXT DEFAULT NULL
                );

-- [request-ai-assistant.sqlite3] TABLE ai_transfer_jobs
CREATE TABLE ai_transfer_jobs (
                    id INTEGER PRIMARY KEY AUTOINCREMENT,
                    plan_id TEXT NOT NULL,
                    plan_hash TEXT NOT NULL,
                    ticket_type TEXT NOT NULL,
                    ticket_key TEXT NOT NULL,
                    tmdb_id INTEGER NOT NULL DEFAULT 0,
                    season INTEGER NOT NULL DEFAULT 0,
                    feedback_id INTEGER NOT NULL DEFAULT 0,
                    media_type TEXT NOT NULL DEFAULT 'tv',
                    title TEXT NOT NULL DEFAULT '',
                    source_kind TEXT NOT NULL DEFAULT 'cloud115',
                    share_code TEXT NOT NULL DEFAULT '',
                    receive_code TEXT NOT NULL DEFAULT '',
                    status TEXT NOT NULL DEFAULT 'queued',
                    stage TEXT NOT NULL DEFAULT 'locked_plan',
                    message TEXT NOT NULL DEFAULT '',
                    stages_json TEXT NOT NULL DEFAULT '[]',
                    request_json TEXT NOT NULL DEFAULT '{}',
                    checkpoint_json TEXT NOT NULL DEFAULT '{}',
                    result_json TEXT NOT NULL DEFAULT '{}',
                    transfer_started INTEGER NOT NULL DEFAULT 0,
                    retry_after REAL NOT NULL DEFAULT 0,
                    attempts INTEGER NOT NULL DEFAULT 0,
                    fingerprint TEXT,
                    actor_id TEXT NOT NULL DEFAULT '',
                    actor_name TEXT NOT NULL DEFAULT '',
                    event_recorded INTEGER NOT NULL DEFAULT 0,
                    created_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
                    updated_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP
                );

-- [request-ai-assistant.sqlite3] TABLE ai_transfer_plans
CREATE TABLE ai_transfer_plans (
                    plan_id TEXT PRIMARY KEY,
                    plan_hash TEXT NOT NULL,
                    ticket_type TEXT NOT NULL,
                    ticket_key TEXT NOT NULL,
                    tmdb_id INTEGER NOT NULL DEFAULT 0,
                    season INTEGER NOT NULL DEFAULT 0,
                    feedback_id INTEGER NOT NULL DEFAULT 0,
                    media_type TEXT NOT NULL DEFAULT 'tv',
                    title TEXT NOT NULL DEFAULT '',
                    source_kind TEXT NOT NULL DEFAULT 'cloud115',
                    original_input TEXT NOT NULL DEFAULT '',
                    resolved_share_url TEXT NOT NULL DEFAULT '',
                    share_code TEXT NOT NULL DEFAULT '',
                    receive_code TEXT NOT NULL DEFAULT '',
                    hdhive_slug TEXT NOT NULL DEFAULT '',
                    library_name TEXT NOT NULL DEFAULT '',
                    target_115_path TEXT NOT NULL DEFAULT '',
                    local_emby_path TEXT NOT NULL DEFAULT '',
                    plan_json TEXT NOT NULL DEFAULT '{}',
                    created_by_id TEXT NOT NULL DEFAULT '',
                    created_by_name TEXT NOT NULL DEFAULT '',
                    created_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP
                );

-- [request-ai-assistant.sqlite3] INDEX idx_ai_analyses_ticket
CREATE INDEX idx_ai_analyses_ticket ON ai_analyses(ticket_key, id DESC);

-- [request-ai-assistant.sqlite3] INDEX idx_ai_approvals_status
CREATE INDEX idx_ai_approvals_status ON ai_delete_approvals(status, id DESC);

-- [request-ai-assistant.sqlite3] INDEX idx_ai_jobs_status
CREATE INDEX idx_ai_jobs_status ON ai_transfer_jobs(status, retry_after);

-- [request-ai-assistant.sqlite3] INDEX idx_ai_jobs_ticket
CREATE INDEX idx_ai_jobs_ticket ON ai_transfer_jobs(ticket_key, id DESC);

-- [request-ai-assistant.sqlite3] INDEX idx_ai_jobs_tmdb
CREATE INDEX idx_ai_jobs_tmdb ON ai_transfer_jobs(ticket_type, tmdb_id, id DESC);

-- [request-ai-assistant.sqlite3] INDEX idx_ai_plans_ticket
CREATE INDEX idx_ai_plans_ticket ON ai_transfer_plans(ticket_key, created_at DESC);

-- [request-ai-assistant.sqlite3] INDEX idx_ai_plans_tmdb
CREATE INDEX idx_ai_plans_tmdb ON ai_transfer_plans(ticket_type, tmdb_id, created_at DESC);

-- -----------------------------------------------------------------------------
-- DATABASE [AUX]: download-cleanup.sqlite3
-- Source Path: /workspace/data/download-cleanup.sqlite3
-- File Size: 1,564,672 bytes | Tables: 3 | Indexes: 0 | Views: 0 | Triggers: 0
-- -----------------------------------------------------------------------------

-- [download-cleanup.sqlite3] TABLE cleanup_runs
CREATE TABLE cleanup_runs(run_id TEXT PRIMARY KEY,started INTEGER,payload TEXT);

-- [download-cleanup.sqlite3] TABLE history
CREATE TABLE history (
      id INTEGER PRIMARY KEY, timestamp INTEGER, hash TEXT, name TEXT,
      reason TEXT, progress REAL, save_path TEXT, result TEXT);

-- [download-cleanup.sqlite3] TABLE observations
CREATE TABLE observations (
      hash TEXT PRIMARY KEY, added INTEGER, completed INTEGER,
      downloaded INTEGER, last_progress INTEGER, last_seen INTEGER);

-- -----------------------------------------------------------------------------
-- DATABASE [AUX]: ep_library_notification_deletes.sqlite3
-- Source Path: /workspace/data/ep_library_notification_deletes.sqlite3
-- File Size: 77,824 bytes | Tables: 1 | Indexes: 0 | Views: 0 | Triggers: 0
-- -----------------------------------------------------------------------------

-- [ep_library_notification_deletes.sqlite3] TABLE library_notification_deletes
CREATE TABLE library_notification_deletes (
            chat_id TEXT NOT NULL,
            message_id INTEGER NOT NULL,
            due_at REAL NOT NULL,
            attempts INTEGER NOT NULL DEFAULT 0,
            last_error TEXT NOT NULL DEFAULT '', source TEXT NOT NULL DEFAULT 'library_notify', bot_token_key TEXT NOT NULL DEFAULT 'tg_bot_token',
            PRIMARY KEY (chat_id, message_id)
        );

-- -----------------------------------------------------------------------------
-- DATABASE [AUX]: emby-scrape-history.sqlite3
-- Source Path: /workspace/data/emby-scrape-history.sqlite3
-- File Size: 833,015,808 bytes | Tables: 7 | Indexes: 8 | Views: 1 | Triggers: 0
-- -----------------------------------------------------------------------------

-- [emby-scrape-history.sqlite3] TABLE bulk_items
CREATE TABLE bulk_items (
              run_id TEXT NOT NULL, key TEXT NOT NULL, position INTEGER NOT NULL,
              state TEXT NOT NULL DEFAULT 'pending', attempt INTEGER NOT NULL DEFAULT 0,
              detail TEXT NOT NULL DEFAULT '', PRIMARY KEY(run_id,key));

-- [emby-scrape-history.sqlite3] TABLE bulk_runs
CREATE TABLE bulk_runs (
              id TEXT PRIMARY KEY, server TEXT NOT NULL, action TEXT NOT NULL,
              filters TEXT NOT NULL, max_rowid INTEGER NOT NULL, matched INTEGER NOT NULL,
              total INTEGER NOT NULL, state TEXT NOT NULL, created REAL NOT NULL,
              updated REAL NOT NULL, error TEXT NOT NULL DEFAULT '');

-- [emby-scrape-history.sqlite3] TABLE events
CREATE TABLE events (
              id INTEGER PRIMARY KEY, key TEXT NOT NULL, at REAL NOT NULL, event TEXT NOT NULL, detail TEXT NOT NULL);

-- [emby-scrape-history.sqlite3] TABLE history_episode_totals
CREATE TABLE history_episode_totals (
              tmdb TEXT PRIMARY KEY, total INTEGER, checked_at REAL NOT NULL DEFAULT 0,
              next_at REAL NOT NULL DEFAULT 0, requested_at REAL NOT NULL,
              error TEXT NOT NULL DEFAULT '', catalog_seen REAL NOT NULL DEFAULT 0, queued_at REAL NOT NULL DEFAULT 0);

-- [emby-scrape-history.sqlite3] TABLE jobs
CREATE TABLE jobs (
              key TEXT PRIMARY KEY, state TEXT NOT NULL, created REAL NOT NULL, updated REAL NOT NULL,
              next_check REAL NOT NULL, deadline REAL NOT NULL, attempts INTEGER NOT NULL DEFAULT 0, error TEXT NOT NULL DEFAULT '');

-- [emby-scrape-history.sqlite3] TABLE meta
CREATE TABLE meta (key TEXT PRIMARY KEY, value TEXT NOT NULL);

-- [emby-scrape-history.sqlite3] TABLE observations
CREATE TABLE observations (
              key TEXT PRIMARY KEY, server TEXT NOT NULL, item_id TEXT NOT NULL DEFAULT '',
              library_id TEXT NOT NULL, library_name TEXT NOT NULL, path TEXT NOT NULL,
              name TEXT NOT NULL, kind TEXT NOT NULL, tmdb TEXT NOT NULL DEFAULT '',
              season INTEGER, episode INTEGER, state TEXT NOT NULL, reasons TEXT NOT NULL,
              fingerprint TEXT NOT NULL, snapshot TEXT NOT NULL, first_seen REAL NOT NULL,
              checked_at REAL NOT NULL, source_seen REAL NOT NULL DEFAULT 0);

-- [emby-scrape-history.sqlite3] INDEX bulk_one_active
CREATE UNIQUE INDEX bulk_one_active ON bulk_runs(server)
              WHERE state IN ('running','cancelling');

-- [emby-scrape-history.sqlite3] INDEX bulk_work
CREATE INDEX bulk_work ON bulk_items(run_id,state,position);

-- [emby-scrape-history.sqlite3] INDEX events_key
CREATE INDEX events_key ON events(key,id);

-- [emby-scrape-history.sqlite3] INDEX history_episode_catalog
CREATE INDEX history_episode_catalog ON observations(server,library_id,tmdb) WHERE kind='Series' AND item_id!='' AND state NOT IN ('removed','unindexed');

-- [emby-scrape-history.sqlite3] INDEX history_episode_totals_due
CREATE INDEX history_episode_totals_due ON history_episode_totals(next_at,queued_at);

-- [emby-scrape-history.sqlite3] INDEX observation_filter
CREATE INDEX observation_filter ON observations(server,library_id,state,checked_at);

-- [emby-scrape-history.sqlite3] INDEX observation_group_v1
CREATE INDEX observation_group_v1 ON observations(server,library_id,(CASE
 WHEN kind='Series' AND item_id!='' THEN 'series:'||item_id
 WHEN kind='Episode' AND COALESCE(json_extract(snapshot,'$.SeriesId'),'')!=''
 THEN 'series:'||CAST(json_extract(snapshot,'$.SeriesId') AS TEXT)
 ELSE 'item:'||key END),checked_at DESC);

-- [emby-scrape-history.sqlite3] INDEX observation_items
CREATE INDEX observation_items ON observations(server,item_id);

-- [emby-scrape-history.sqlite3] VIEW grouped_observations_v1
CREATE VIEW grouped_observations_v1 AS SELECT *,(CASE
 WHEN kind='Series' AND item_id!='' THEN 'series:'||item_id
 WHEN kind='Episode' AND COALESCE(json_extract(snapshot,'$.SeriesId'),'')!=''
 THEN 'series:'||CAST(json_extract(snapshot,'$.SeriesId') AS TEXT)
 ELSE 'item:'||key END) AS group_identity FROM observations;

-- -----------------------------------------------------------------------------
-- DATABASE [AUX]: app/data/quark115/jobs.db
-- Source Path: /workspace/app/data/quark115/jobs.db
-- File Size: 77,824 bytes | Tables: 2 | Indexes: 0 | Views: 0 | Triggers: 0
-- -----------------------------------------------------------------------------

-- [app/data/quark115/jobs.db] TABLE items
CREATE TABLE items (
                    job_id text not null,
                    idx integer not null,
                    fid text not null,
                    fid_token text not null default '',
                    src_name text not null,
                    size integer not null default 0,
                    season integer not null,
                    episode integer not null,
                    dst text not null default '',
                    status text not null default 'pending',
                    stage text not null default '',
                    bytes_done integer not null default 0,
                    error text not null default '',
                    fid115 text not null default '',
                    pick_code text not null default '',
                    strm_path text not null default '',
                    updated_at real not null default 0,
                    primary key (job_id, idx)
                );

-- [app/data/quark115/jobs.db] TABLE jobs
CREATE TABLE jobs (
                    id text primary key,
                    created_at real not null,
                    updated_at real not null,
                    status text not null,
                    series_id text not null,
                    series_name text not null,
                    share_url text not null,
                    passcode text not null default '',
                    total integer not null default 0,
                    done integer not null default 0,
                    failed integer not null default 0,
                    error text not null default '',
                    payload text not null default '{}',
                    cancel_requested integer not null default 0
                );

-- -----------------------------------------------------------------------------
-- DATABASE [AUX]: app/data/tg_channel_monitor/state.db
-- Source Path: /workspace/app/data/tg_channel_monitor/state.db
-- File Size: 266,240 bytes | Tables: 4 | Indexes: 1 | Views: 0 | Triggers: 0
-- -----------------------------------------------------------------------------

-- [app/data/tg_channel_monitor/state.db] TABLE channels
CREATE TABLE channels (
                    name text primary key,
                    url text not null,
                    enabled integer not null default 1,
                    last_message_id integer not null default 0,
                    last_seen_message_id integer not null default 0,
                    last_scan_at real not null default 0,
                    last_status text not null default '',
                    last_error text not null default '',
                    scanned_total integer not null default 0,
                    parsed_total integer not null default 0,
                    matched_total integer not null default 0,
                    next_scan_at real not null default 0,
                    failures integer not null default 0
                );

-- [app/data/tg_channel_monitor/state.db] TABLE messages
CREATE TABLE messages (
                    channel text not null,
                    message_id integer not null,
                    fingerprint text not null,
                    title text not null default '',
                    year text not null default '',
                    media_type text not null default '',
                    tmdb_id text not null default '',
                    share_url text not null default '',
                    code text not null default '',
                    link_type text not null default '',
                    status text not null default 'observed',
                    reason_code text not null default '',
                    reason text not null default '',
                    match_kind text not null default '',
                    target_label text not null default '',
                    seasons text not null default '[]',
                    episodes text not null default '[]',
                    job_ref text not null default '',
                    payload text not null default '{}',
                    created_at real not null,
                    updated_at real not null,
                    primary key (channel, message_id, fingerprint)
                );

-- [app/data/tg_channel_monitor/state.db] TABLE meta
CREATE TABLE meta (key text primary key, value text not null);

-- [app/data/tg_channel_monitor/state.db] TABLE movie_jobs
CREATE TABLE movie_jobs (
                    id integer primary key autoincrement,
                    tmdb_id text not null, title text not null default '', year text not null default '',
                    original_language text not null default '', genres text not null default '[]',
                    share_code text not null, receive_code text not null default '',
                    status text not null default 'queued', message text not null default '',
                    attempts integer not null default 0, created_at real not null, updated_at real not null
                , media_type text not null default 'movie', mode text not null default 'new', season integer not null default 0, episode_count integer not null default 0, wash_reason text not null default '', replace_json text not null default '[]');

-- [app/data/tg_channel_monitor/state.db] INDEX messages_status
CREATE INDEX messages_status on messages(status, updated_at);

-- -----------------------------------------------------------------------------
-- DATABASE [AUX]: tg115-cid-drafts.sqlite3
-- Source Path: /workspace/data/tg115-cid-drafts.sqlite3
-- File Size: 12,288 bytes | Tables: 1 | Indexes: 0 | Views: 0 | Triggers: 0
-- -----------------------------------------------------------------------------

-- [tg115-cid-drafts.sqlite3] TABLE drafts
CREATE TABLE drafts(tg_id TEXT,emby_id TEXT,cid TEXT,PRIMARY KEY(tg_id,emby_id));

-- -----------------------------------------------------------------------------
-- DATABASE [EXTRA_ACTIVE]: refiner/refiner.db
-- Source Path: /workspace/data/refiner/refiner.db
-- File Size: 29,016,064 bytes | Tables: 15 | Indexes: 7 | Views: 0 | Triggers: 0
-- -----------------------------------------------------------------------------

-- [refiner/refiner.db] TABLE download_tasks
CREATE TABLE download_tasks (
                id TEXT PRIMARY KEY,
                plan_id TEXT NOT NULL,
                source TEXT NOT NULL,
                torrent_url TEXT DEFAULT '',
                status TEXT DEFAULT 'pending',
                progress REAL DEFAULT 0.0,
                message TEXT DEFAULT '',
                created_at DATETIME DEFAULT CURRENT_TIMESTAMP
            );

-- [refiner/refiner.db] TABLE gap_auto_fill_jobs
CREATE TABLE gap_auto_fill_jobs (
                series_id TEXT NOT NULL,
                season_number INTEGER NOT NULL,
                series_name TEXT NOT NULL DEFAULT '',
                year TEXT NOT NULL DEFAULT '',
                tmdb_id INTEGER NOT NULL DEFAULT 0,
                imdb_id TEXT NOT NULL DEFAULT '',
                library_name TEXT NOT NULL DEFAULT '',
                enabled INTEGER NOT NULL DEFAULT 1,
                status TEXT NOT NULL DEFAULT 'waiting',
                attempts INTEGER NOT NULL DEFAULT 0,
                last_message TEXT NOT NULL DEFAULT '',
                last_resource_title TEXT NOT NULL DEFAULT '',
                last_run_at DATETIME,
                created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
                updated_at DATETIME DEFAULT CURRENT_TIMESTAMP, last_results_json TEXT NOT NULL DEFAULT '[]', episodes_json TEXT NOT NULL DEFAULT '[]',
                PRIMARY KEY (series_id, season_number)
            );

-- [refiner/refiner.db] TABLE gap_download_bindings
CREATE TABLE gap_download_bindings (
                resource_key TEXT PRIMARY KEY,
                task_id TEXT NOT NULL DEFAULT '',
                task_name TEXT NOT NULL DEFAULT '',
                downloader_name TEXT NOT NULL DEFAULT '',
                downloader_type TEXT NOT NULL DEFAULT '',
                created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
                updated_at DATETIME DEFAULT CURRENT_TIMESTAMP
            );

-- [refiner/refiner.db] TABLE gap_ignores
CREATE TABLE gap_ignores (
                id INTEGER PRIMARY KEY AUTOINCREMENT,
                target_type TEXT NOT NULL,
                target_id TEXT NOT NULL UNIQUE,
                series_id TEXT NOT NULL,
                series_name TEXT NOT NULL,
                season_number INTEGER DEFAULT 0,
                episode_number INTEGER DEFAULT 0,
                ignored_at DATETIME DEFAULT CURRENT_TIMESTAMP
            );

-- [refiner/refiner.db] TABLE gap_scan_cache
CREATE TABLE gap_scan_cache (
                id INTEGER PRIMARY KEY CHECK (id = 1),
                result_json TEXT NOT NULL DEFAULT '[]',
                summary_json TEXT NOT NULL DEFAULT '{}',
                created_at DATETIME DEFAULT CURRENT_TIMESTAMP
            );

-- [refiner/refiner.db] TABLE gap_transfer_marks
CREATE TABLE gap_transfer_marks (
                resource_key TEXT PRIMARY KEY,
                resource_title TEXT NOT NULL DEFAULT '',
                series_name TEXT NOT NULL DEFAULT '',
                season_number INTEGER DEFAULT 0,
                episode_numbers_json TEXT NOT NULL DEFAULT '[]',
                status TEXT NOT NULL DEFAULT '',
                response_json TEXT NOT NULL DEFAULT '{}',
                updated_at DATETIME DEFAULT CURRENT_TIMESTAMP
            );

-- [refiner/refiner.db] TABLE ignore_items
CREATE TABLE ignore_items (
                emby_id TEXT PRIMARY KEY,
                item_name TEXT NOT NULL,
                ignored_at DATETIME DEFAULT CURRENT_TIMESTAMP
            );

-- [refiner/refiner.db] TABLE quality_cache
CREATE TABLE quality_cache (
                id INTEGER PRIMARY KEY AUTOINCREMENT,
                result_json TEXT NOT NULL,
                summary_json TEXT NOT NULL,
                created_at DATETIME DEFAULT CURRENT_TIMESTAMP
            );

-- [refiner/refiner.db] TABLE rejected_results
CREATE TABLE rejected_results (
                id INTEGER PRIMARY KEY AUTOINCREMENT,
                item_id TEXT NOT NULL,
                result_key TEXT NOT NULL,
                result_label TEXT DEFAULT '',
                created_at DATETIME DEFAULT CURRENT_TIMESTAMP
            );

-- [refiner/refiner.db] TABLE scan_config
CREATE TABLE scan_config (
                key TEXT PRIMARY KEY,
                value TEXT NOT NULL
            );

-- [refiner/refiner.db] TABLE subscribe_ignore
CREATE TABLE subscribe_ignore (
                rule_id TEXT NOT NULL,
                item_id TEXT NOT NULL,
                item_name TEXT NOT NULL,
                ignored_at DATETIME DEFAULT CURRENT_TIMESTAMP,
                PRIMARY KEY (rule_id, item_id)
            );

-- [refiner/refiner.db] TABLE subscribe_logs
CREATE TABLE subscribe_logs (
                id INTEGER PRIMARY KEY AUTOINCREMENT,
                rule_id TEXT,
                rule_name TEXT,
                action TEXT NOT NULL,
                item_name TEXT DEFAULT '',
                item_id TEXT DEFAULT '',
                message TEXT DEFAULT '',
                created_at DATETIME DEFAULT CURRENT_TIMESTAMP
            );

-- [refiner/refiner.db] TABLE subscribe_reviews
CREATE TABLE subscribe_reviews (
                id INTEGER PRIMARY KEY AUTOINCREMENT,
                rule_id TEXT DEFAULT '',
                rule_name TEXT DEFAULT '',
                item_id TEXT DEFAULT '',
                item_name TEXT DEFAULT '',
                current_quality TEXT DEFAULT '{}',
                search_result TEXT DEFAULT '{}',
                source TEXT DEFAULT '',
                action_type TEXT DEFAULT '',
                status TEXT DEFAULT 'pending',
                message TEXT DEFAULT '',
                created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
                updated_at DATETIME DEFAULT CURRENT_TIMESTAMP
            , media_key TEXT DEFAULT '', candidate_rank TEXT DEFAULT '[]');

-- [refiner/refiner.db] TABLE subscribe_rules
CREATE TABLE subscribe_rules (
                id TEXT PRIMARY KEY,
                name TEXT NOT NULL,
                data_json TEXT NOT NULL,
                created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
                updated_at DATETIME DEFAULT CURRENT_TIMESTAMP
            );

-- [refiner/refiner.db] TABLE upgrade_plans
CREATE TABLE upgrade_plans (
                id TEXT PRIMARY KEY,
                emby_item_id TEXT NOT NULL,
                current_quality_json TEXT NOT NULL,
                target_quality TEXT NOT NULL DEFAULT '2160p',
                search_results_json TEXT DEFAULT '[]',
                selected_index INTEGER DEFAULT -1,
                status TEXT DEFAULT 'pending',
                progress TEXT DEFAULT '',
                created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
                updated_at DATETIME DEFAULT CURRENT_TIMESTAMP
            );

-- [refiner/refiner.db] INDEX idx_gap_auto_fill_enabled
CREATE INDEX idx_gap_auto_fill_enabled ON gap_auto_fill_jobs(enabled, updated_at);

-- [refiner/refiner.db] INDEX idx_gap_download_bindings_task
CREATE INDEX idx_gap_download_bindings_task ON gap_download_bindings(task_id);

-- [refiner/refiner.db] INDEX idx_gap_ignores_series
CREATE INDEX idx_gap_ignores_series ON gap_ignores(series_id);

-- [refiner/refiner.db] INDEX idx_gap_transfer_marks_updated
CREATE INDEX idx_gap_transfer_marks_updated ON gap_transfer_marks(updated_at);

-- [refiner/refiner.db] INDEX idx_logs_item_action
CREATE INDEX idx_logs_item_action ON subscribe_logs(item_id, action);

-- [refiner/refiner.db] INDEX idx_rejected_item
CREATE INDEX idx_rejected_item ON rejected_results(item_id);

-- [refiner/refiner.db] INDEX idx_subscribe_reviews_media
CREATE INDEX idx_subscribe_reviews_media ON subscribe_reviews(rule_id, media_key, status);

-- -----------------------------------------------------------------------------
-- DATABASE [EXTRA_ACTIVE]: app/data/metadata_translate/translations.sqlite3
-- Source Path: /workspace/app/data/metadata_translate/translations.sqlite3
-- File Size: 1,417,216 bytes | Tables: 3 | Indexes: 1 | Views: 0 | Triggers: 0
-- -----------------------------------------------------------------------------

-- [app/data/metadata_translate/translations.sqlite3] TABLE cache
CREATE TABLE cache (key TEXT PRIMARY KEY, result TEXT NOT NULL, created REAL NOT NULL);

-- [app/data/metadata_translate/translations.sqlite3] TABLE jobs
CREATE TABLE jobs (id INTEGER PRIMARY KEY AUTOINCREMENT, item_id TEXT NOT NULL, status TEXT NOT NULL, detail TEXT NOT NULL, updated REAL NOT NULL);

-- [app/data/metadata_translate/translations.sqlite3] TABLE state
CREATE TABLE state (key TEXT PRIMARY KEY, value TEXT NOT NULL);

-- [app/data/metadata_translate/translations.sqlite3] INDEX job_item
CREATE INDEX job_item ON jobs(item_id,id);

-- -----------------------------------------------------------------------------
-- DATABASE [EXTRA_ACTIVE]: playback.db
-- Source Path: /workspace/data/playback.db
-- File Size: 2,850,816 bytes | Tables: 1 | Indexes: 0 | Views: 0 | Triggers: 0
-- -----------------------------------------------------------------------------

-- [playback.db] TABLE PlaybackActivity
CREATE TABLE PlaybackActivity (
            Id INTEGER PRIMARY KEY AUTOINCREMENT,
            UserId TEXT,
            UserName TEXT,
            ItemId TEXT,
            ItemName TEXT,
            PlayDuration INTEGER,
            DateCreated DATETIME DEFAULT CURRENT_TIMESTAMP,
            Client TEXT,
            DeviceName TEXT,
            RemoteEndPoint TEXT,
            ItemType TEXT,
            Location TEXT,
            ISP TEXT
        );

-- -----------------------------------------------------------------------------
-- DATABASE [EXTRA_ACTIVE]: playback-reporting.snapshot.db
-- Source Path: /workspace/data/playback-reporting.snapshot.db
-- File Size: 3,710,976 bytes | Tables: 20 | Indexes: 7 | Views: 0 | Triggers: 0
-- -----------------------------------------------------------------------------

-- [playback-reporting.snapshot.db] TABLE PlaybackActivity
CREATE TABLE PlaybackActivity (DateCreated DATETIME NOT NULL, UserId TEXT, ItemId TEXT, ItemType TEXT, ItemName TEXT, PlaybackMethod TEXT, ClientName TEXT, DeviceName TEXT, PlayDuration INT, PauseDuration INT, RemoteAddress TEXT, TranscodeReasons TEXT, UserName TEXT, Client TEXT, Location TEXT, ISP TEXT, RemoteEndPoint TEXT, PlayPositionTicks INTEGER, AudioCodec TEXT, VideoCodec TEXT, SubtitleCodec TEXT, AudioChannels INTEGER, Height INTEGER, Width INTEGER, VideoRange TEXT, Season TEXT, Episode TEXT, RunTimeTicks INTEGER, IsActive INTEGER, PlaySessionId TEXT);

-- [playback-reporting.snapshot.db] TABLE UserList
CREATE TABLE UserList (UserId TEXT, UserName TEXT);

-- [playback-reporting.snapshot.db] TABLE gap_records
CREATE TABLE gap_records (id INTEGER PRIMARY KEY AUTOINCREMENT, series_id TEXT, series_name TEXT, season_number INTEGER, episode_number INTEGER, status INTEGER DEFAULT 0, created_at DATETIME DEFAULT CURRENT_TIMESTAMP, UNIQUE(series_id, season_number, episode_number));

-- [playback-reporting.snapshot.db] TABLE insight_ignores
CREATE TABLE insight_ignores (item_id TEXT PRIMARY KEY, item_name TEXT, ignored_at DATETIME DEFAULT CURRENT_TIMESTAMP);

-- [playback-reporting.snapshot.db] TABLE invitations
CREATE TABLE invitations (code TEXT PRIMARY KEY, days INTEGER, used_count INTEGER DEFAULT 0, max_uses INTEGER DEFAULT 1, created_at TEXT, used_at DATETIME, used_by TEXT, status INTEGER DEFAULT 0, template_user_id TEXT, type TEXT DEFAULT 'register', routes TEXT, route_mode TEXT DEFAULT 'block');

-- [playback-reporting.snapshot.db] TABLE media_requests
CREATE TABLE media_requests (tmdb_id INTEGER, media_type TEXT, title TEXT, year TEXT, poster_path TEXT, status INTEGER DEFAULT 0, season INTEGER DEFAULT 0, reject_reason TEXT, created_at DATETIME DEFAULT CURRENT_TIMESTAMP, updated_at DATETIME DEFAULT CURRENT_TIMESTAMP, PRIMARY KEY (tmdb_id, season));

-- [playback-reporting.snapshot.db] TABLE plugin_state
CREATE TABLE plugin_state (plugin_id TEXT PRIMARY KEY, enabled INTEGER DEFAULT 0, config TEXT DEFAULT '{}');

-- [playback-reporting.snapshot.db] TABLE point_config
CREATE TABLE point_config (key TEXT PRIMARY KEY, value TEXT);

-- [playback-reporting.snapshot.db] TABLE point_logs
CREATE TABLE point_logs (id INTEGER PRIMARY KEY AUTOINCREMENT, user_id TEXT, username TEXT, action TEXT, amount INTEGER, balance INTEGER, created_at DATETIME DEFAULT CURRENT_TIMESTAMP);

-- [playback-reporting.snapshot.db] TABLE request_users
CREATE TABLE request_users (id INTEGER PRIMARY KEY AUTOINCREMENT, tmdb_id INTEGER, user_id TEXT, username TEXT, season INTEGER DEFAULT 0, requested_at DATETIME DEFAULT CURRENT_TIMESTAMP, UNIQUE(tmdb_id, user_id, season));

-- [playback-reporting.snapshot.db] TABLE risk_logs
CREATE TABLE risk_logs (id INTEGER PRIMARY KEY AUTOINCREMENT, user_id TEXT, username TEXT, action TEXT, reason TEXT, created_at DATETIME DEFAULT CURRENT_TIMESTAMP);

-- [playback-reporting.snapshot.db] TABLE sqlite_stat1
CREATE TABLE sqlite_stat1(tbl,idx,stat);

-- [playback-reporting.snapshot.db] TABLE sys_dashboard
CREATE TABLE sys_dashboard (id INTEGER PRIMARY KEY DEFAULT 1, layout_json TEXT);

-- [playback-reporting.snapshot.db] TABLE sys_license
CREATE TABLE sys_license (
            license_key TEXT,
            machine_id TEXT,
            pro_token TEXT,
            status TEXT DEFAULT 'free',
            expire_date DATETIME,
            last_checked DATETIME DEFAULT CURRENT_TIMESTAMP
        );

-- [playback-reporting.snapshot.db] TABLE sys_notifications
CREATE TABLE sys_notifications (id INTEGER PRIMARY KEY AUTOINCREMENT, type TEXT, title TEXT, message TEXT, is_read INTEGER DEFAULT 0, action_url TEXT, created_at DATETIME DEFAULT CURRENT_TIMESTAMP);

-- [playback-reporting.snapshot.db] TABLE tg_rebind_requests
CREATE TABLE tg_rebind_requests (id INTEGER PRIMARY KEY AUTOINCREMENT, tg_user_id TEXT NOT NULL, tg_username TEXT DEFAULT '', tg_display_name TEXT DEFAULT '', old_emby_user_id TEXT, old_emby_username TEXT, new_emby_user_id TEXT NOT NULL, new_emby_username TEXT NOT NULL, status TEXT DEFAULT 'pending', reject_reason TEXT DEFAULT '', created_at DATETIME DEFAULT CURRENT_TIMESTAMP, updated_at DATETIME DEFAULT CURRENT_TIMESTAMP);

-- [playback-reporting.snapshot.db] TABLE tg_reg_logs
CREATE TABLE tg_reg_logs (id INTEGER PRIMARY KEY AUTOINCREMENT, tg_user_id TEXT, emby_username TEXT, emby_user_id TEXT, reg_type TEXT DEFAULT 'open', created_at DATETIME DEFAULT CURRENT_TIMESTAMP);

-- [playback-reporting.snapshot.db] TABLE tg_user_bindings
CREATE TABLE tg_user_bindings (tg_user_id TEXT PRIMARY KEY, tg_username TEXT DEFAULT '', emby_user_id TEXT, emby_username TEXT, init_password TEXT DEFAULT '', bound_at DATETIME DEFAULT CURRENT_TIMESTAMP, tg_display_name TEXT DEFAULT '', notify_enabled INTEGER DEFAULT 0);

-- [playback-reporting.snapshot.db] TABLE tg_user_blacklist
CREATE TABLE tg_user_blacklist (tg_user_id TEXT PRIMARY KEY, reason TEXT DEFAULT '', created_at DATETIME DEFAULT CURRENT_TIMESTAMP);

-- [playback-reporting.snapshot.db] TABLE tv_calendar_cache
CREATE TABLE tv_calendar_cache (id TEXT PRIMARY KEY, series_id TEXT, season INTEGER, episode INTEGER, air_date TEXT, status TEXT, data_json TEXT);

-- [playback-reporting.snapshot.db] TABLE users_meta
CREATE TABLE users_meta (user_id TEXT PRIMARY KEY, expire_date TEXT, note TEXT, created_at TEXT, max_concurrent INTEGER, risk_level TEXT DEFAULT 'safe', is_vip INTEGER DEFAULT 0, admin_disabled INTEGER DEFAULT 0, points INTEGER DEFAULT 0, block_routes TEXT DEFAULT '', allow_routes TEXT DEFAULT '', remark TEXT DEFAULT '');

-- [playback-reporting.snapshot.db] INDEX idx_playback_date
CREATE INDEX idx_playback_date ON PlaybackActivity(DateCreated);

-- [playback-reporting.snapshot.db] INDEX idx_playback_item
CREATE INDEX idx_playback_item ON PlaybackActivity(ItemId);

-- [playback-reporting.snapshot.db] INDEX idx_playback_itemtype
CREATE INDEX idx_playback_itemtype ON PlaybackActivity(ItemType);

-- [playback-reporting.snapshot.db] INDEX idx_playback_user_date
CREATE INDEX idx_playback_user_date ON PlaybackActivity(UserId, DateCreated);

-- [playback-reporting.snapshot.db] INDEX idx_tv_calendar_air_date
CREATE INDEX idx_tv_calendar_air_date ON tv_calendar_cache(air_date);

-- [playback-reporting.snapshot.db] INDEX idx_tv_calendar_series_id
CREATE INDEX idx_tv_calendar_series_id ON tv_calendar_cache(series_id);

-- [playback-reporting.snapshot.db] INDEX idx_users_meta_expire
CREATE INDEX idx_users_meta_expire ON users_meta(expire_date);

