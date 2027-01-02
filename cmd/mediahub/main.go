package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	_ "time/tzdata"

	"github.com/robfig/cron/v3"

	"mediahub-go/internal/domain/analytics"
	"mediahub-go/internal/domain/auth"
	"mediahub-go/internal/domain/community"
	"mediahub-go/internal/domain/coverstudio"
	"mediahub-go/internal/domain/ingestion"
	"mediahub-go/internal/domain/library"
	"mediahub-go/internal/domain/notify"
	"mediahub-go/internal/domain/ops"
	"mediahub-go/internal/domain/plugins"
	"mediahub-go/internal/domain/ptsub"
	"mediahub-go/internal/domain/resourcehub"
	"mediahub-go/internal/domain/resources"
	"mediahub-go/internal/domain/subscription"
	"mediahub-go/internal/domain/sysops"
	"mediahub-go/internal/domain/upload115"
	"mediahub-go/internal/edge"
	"mediahub-go/internal/gateway/cloud115"
	"mediahub-go/internal/gateway/cms"
	"mediahub-go/internal/gateway/emby"
	"mediahub-go/internal/gateway/moviepilot"
	"mediahub-go/internal/gateway/quark"
	"mediahub-go/internal/gateway/telegram"
	"mediahub-go/internal/gateway/tmdb"
	"mediahub-go/internal/gateway/wecom"
	"mediahub-go/internal/platform/config"
	"mediahub-go/internal/platform/db"
	"mediahub-go/internal/platform/httpserver"
	"mediahub-go/internal/platform/legacycrypto"
	"mediahub-go/internal/platform/logx"
	"mediahub-go/internal/platform/playback"
	"mediahub-go/internal/platform/queue"
	"mediahub-go/internal/platform/throttle"
	"mediahub-go/internal/web"
	"mediahub-go/migrations"
)

var (
	version   = "2.1.70"
	commit    = "dev"
	buildTime = "unknown"
)

func main() {
	if len(os.Args) >= 2 && os.Args[1] == "backup-db" {
		if err := runBackupDBCommand(os.Args[2:]); err != nil {
			fmt.Fprintf(os.Stderr, "mediahub-go backup-db fatal: %v\n", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) >= 2 && os.Args[1] == "custom-rss" {
		if err := runCustomRSSCommand(os.Args[2:]); err != nil {
			fmt.Fprintf(os.Stderr, "mediahub-go custom-rss fatal: %v\n", err)
			os.Exit(1)
		}
		return
	}
	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "mediahub-go fatal: %v\n", err)
		if errors.Is(err, config.ErrInvalidEdgeConfig) ||
			errors.Is(err, edge.ErrEmptyTrustedCIDRs) ||
			errors.Is(err, config.ErrInvalidWebhookBridgeConfig) ||
			errors.Is(err, web.ErrNonLoopbackListenAddr) {
			os.Exit(2)
		}
		os.Exit(1)
	}
}

func run() error {
	startedAt := time.Now().UTC()

	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}

	logger := logx.New(logx.Options{
		Level:            cfg.LogLevel,
		Format:           cfg.LogFormat,
		RateLimitWindow:  60 * time.Second,
		RateLimitBurst:   3,
		RateLimitMaxKeys: 1024,
	})

	stage2DryRun := cfg.Stage2DryRun || cfg.NotifyDryRun
	stage3DryRun := cfg.Stage3DryRun || stage2DryRun

	logger.Info("starting mediahub-go",
		"version", version,
		"commit", commit,
		"listen", cfg.ListenAddr(),
		"portal_listen", cfg.PortalListen,
		"edge_listen", cfg.EdgeListen,
		"webhook_bridge_listen", cfg.WebhookBridgeListen,
		"config_loaded", cfg.ConfigLoaded,
		"notify_dry_run", cfg.NotifyDryRun,
		"stage2_dry_run", stage2DryRun,
		"stage3_dry_run", stage3DryRun,
		"private_mode", cfg.PrivateMode,
		"takeover_prefixes", cfg.TakeoverPrefixes,
		"routes_file", cfg.RoutesFile,
	)

	sigCtx, stopSignals := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stopSignals()

	ctx, cancelRun := context.WithCancel(sigCtx)
	defer cancelRun()

	// 1. Open dual SQLite WAL databases (mediahub.db + telemetry.db) and run 0001 -> 0002 migrations.
	dbMgr, err := db.Open(ctx, db.Options{
		DataDir:             cfg.DataDir,
		MediaHubDBPath:      cfg.MediaHubDBPath(),
		TelemetryDBPath:     cfg.TelemetryDBPath(),
		MediaHubMigrations:  migrations.MediaHubFS(),
		TelemetryMigrations: migrations.TelemetryFS(),
	})
	if err != nil {
		return fmt.Errorf("open dual sqlite databases: %w", err)
	}
	defer func() {
		if cErr := dbMgr.Close(); cErr != nil {
			logger.Error("close databases failed", "error", cErr.Error())
		}
	}()

	// 1b. Read-only hydrate legacy plugin_state credentials (115 cookie & Quark cookie) when not set via config.json/env.
	hydrateLegacyPluginCredentials(ctx, dbMgr.MediaHub, cfg, logger)

	// 2. Initialize persistent SQLite job queue and recover any expired running leases.
	jobQueue := queue.New(dbMgr.MediaHub, queue.Options{
		Concurrency:  cfg.QueueConcurrency,
		PollInterval: 250 * time.Millisecond,
		Logger:       logger,
	})
	if recovered, rErr := jobQueue.RecoverStaleRunning(ctx); rErr != nil {
		logger.Warn("recover stale running jobs failed", "error", rErr.Error())
	} else if recovered > 0 {
		logger.Info("recovered stale running jobs", "count", recovered)
	}
	jobQueue.Start(ctx)

	// 3. Start PlaybackReporting atomic snapshot syncer & read-only PlaybackReader.
	playbackSyncer := playback.NewSnapshotSyncer(playback.SyncerConfig{
		SourcePath:   cfg.PlaybackDBSource,
		SnapshotPath: cfg.PlaybackSnapshotPath,
		Interval:     cfg.PlaybackSnapshotInterval,
		Logger:       logger,
	})
	initSyncCtx, cancelInitSync := context.WithTimeout(ctx, 10*time.Second)
	if syncRes, sErr := playbackSyncer.SyncOnce(initSyncCtx); sErr != nil {
		logger.Warn("initial playback snapshot sync failed (will retry in background)", "error", sErr.Error())
	} else if syncRes.Synced {
		logger.Info("initial playback snapshot synced",
			"snapshot_path", cfg.PlaybackSnapshotPath,
			"snapshot_bytes", syncRes.SnapshotBytes,
		)
	}
	cancelInitSync()
	playbackSyncer.Start(ctx)

	playbackReader := playback.NewPlaybackReader(playback.ReaderConfig{
		SnapshotPath: cfg.PlaybackSnapshotPath,
	})
	defer func() {
		_ = playbackReader.Close()
	}()

	// 4. Initialize 115 anti-risk batch throttler and external gateways.
	cloud115Throttle := throttle.NewBatchThrottle(throttle.Config{
		BatchSize:            cfg.Cloud115BatchSize,
		BatchCooldown:        cfg.Cloud115BatchCooldown,
		CircuitBreakDuration: cfg.Cloud115CircuitBreak,
	})

	// The 媒体服务器核心 setting can pin the media-server flavour (emby /
	// jellyfin / fbz). Env/config values win; otherwise fall back to what the
	// owner saved in the UI so FBZ-specific adaptations survive restarts.
	if strings.TrimSpace(cfg.EmbyLinkStyle) == "" && dbMgr != nil && dbMgr.MediaHub != nil && dbMgr.MediaHub.Reader != nil {
		if st := web.StoredMediaServerType(ctx, dbMgr.MediaHub.Reader); st == "fbz" {
			cfg.EmbyLinkStyle = "fbz"
			logger.Info("media-server type pinned to fbz from settings")
		}
	}

	embyClient, err := emby.NewClientWithOptions(emby.Options{
		BaseURL:       cfg.EmbyHost,
		APIKey:        cfg.EmbyAPIKey,
		Timeout:       10 * time.Second,
		Logger:        logger,
		ClientVersion: version,
	})
	if err != nil {
		return fmt.Errorf("init emby client: %w", err)
	}
	fbzBridge := emby.NewFBZBridgeClient(cfg.FBZBridgeURL, cfg.FBZBridgeToken, nil)

	// Media-server link base + style. FBZ serves a history-mode SPA whose item
	// routes are /movie/:id, /tv/:id, /library/:id, while Emby 4.x uses the hash
	// router (/web/index.html#!/item?id=...). Every jump link MediaHub generates
	// (dashboard ItemUrl, community library links, notification buttons) must
	// target the UI the owner actually serves, so the flavor is detected once
	// from /System/Info (or forced via EP_EMBY_LINK_STYLE=fbz|emby).
	mediaLinkBase := strings.TrimSpace(os.Getenv("EP_EMBY_LINK_BASE"))
	if mediaLinkBase == "" {
		mediaLinkBase = strings.TrimSpace(cfg.EmbyPublicURL)
	}
	if mediaLinkBase == "" {
		mediaLinkBase = strings.TrimSpace(cfg.EmbyHost)
	}
	mediaLinkBase = web.NormalizeEmbyLinkBase(mediaLinkBase)
	mediaLinkStyle := web.EmbyLinkStyleEmby
	mediaServerName := ""
	mediaProductName := ""
	detected := false
	if embyClient.Configured() {
		infoStyleCtx, infoStyleCancel := context.WithTimeout(ctx, 5*time.Second)
		info, infoErr := embyClient.GetSystemInfo(infoStyleCtx)
		infoStyleCancel()
		if infoErr == nil && info != nil {
			mediaLinkStyle = web.ResolveEmbyLinkStyle(cfg.EmbyLinkStyle, info.ServerName, info.ProductName)
			mediaServerName = strings.TrimSpace(info.ServerName)
			mediaProductName = strings.TrimSpace(info.ProductName)
			detected = true
		}
	}
	if !detected {
		mediaLinkStyle = web.ResolveEmbyLinkStyle(cfg.EmbyLinkStyle, "", "")
		// Detection failed (e.g. FBZ not up yet at container start): fall back to
		// the link-base host heuristic — EP_EMBY_LINK_BASE pointing at an fbz
		// host implies the FBZ SPA.
		if mediaLinkStyle != web.EmbyLinkStyleFBZ && strings.Contains(strings.ToLower(mediaLinkBase), "fbz") {
			mediaLinkStyle = web.EmbyLinkStyleFBZ
		}
	}
	logger.Info("media-server link style resolved", "style", string(mediaLinkStyle), "base", mediaLinkBase)

	// Legacy Emby users.db bridge: playback rows written during the Emby era carry
	// 32-hex user IDs that never match FBZ UUIDs; resolve them to display names
	// from the local (read-only mounted) Emby users.db and mediahub.db historical
	// binding tables when available.
	legacyUsersDBPath := web.ResolveLegacyEmbyUsersDBPath(cfg.LegacyEmbyUsersDB, cfg.PlaybackDBSource)
	legacyUserDir := web.NewLegacyEmbyUserDirectory(legacyUsersDBPath)
	if dbMgr != nil && dbMgr.MediaHub != nil {
		mhDB := dbMgr.MediaHub.Reader
		if mhDB == nil {
			mhDB = dbMgr.MediaHub.Writer
		}
		if mhDB != nil {
			legacyUserDir.SetMediaHubDB(mhDB)
			logger.Info("legacy Emby user directory mediahub.db fallback attached", "users_db_present", legacyUsersDBPath != "")
		}
	}
	if legacyUsersDBPath != "" {
		logger.Info("legacy Emby user directory enabled", "path", legacyUsersDBPath)
	}

	tgClient, err := telegram.NewClientWithConfig(telegram.Config{
		BotToken: cfg.TGBotToken,
		ChatID:   cfg.TGChatID,
		ProxyURL: cfg.ProxyURL,
	})
	if err != nil {
		logger.Warn("telegram client proxy init failed, falling back to direct transport", "error", err.Error())
		tgClient = telegram.NewClient(cfg.TGBotToken, cfg.TGChatID)
	}

	// wecom_proxy_url in MediaHub config.json is the WeCom API base/reverse-proxy URL
	// (default https://qyapi.weixin.qq.com), NOT an HTTP forward proxy.
	wecomClient, err := wecom.NewClientWithConfig(wecom.Config{
		CorpID:     cfg.WeComCorpID,
		Secret:     cfg.WeComSecret,
		AgentID:    cfg.WeComAgentID,
		ToUser:     cfg.WeComToUser,
		WebhookURL: cfg.WeComWebhook,
		BaseURL:    cfg.WeComProxyURL,
	})
	if err != nil {
		logger.Warn("wecom client init failed, falling back to default transport", "error", err.Error())
		wecomClient = wecom.NewClient(cfg.WeComCorpID, cfg.WeComSecret, cfg.WeComAgentID, cfg.WeComWebhook)
	}

	// Stage 2 gateways:
	// - Local LAN services (CMS, MoviePilot) and domestic Cloud115 connect directly (never via foreign proxy_url).
	// - External TMDB API uses cfg.ProxyURL when configured.
	cmsClient, err := cms.NewClientWithOptions(cms.Options{
		BaseURL:  cfg.CMSURL,
		Token:    cfg.CMSToken,
		Username: cfg.CMSUsername,
		Password: cfg.CMSPassword,
		Logger:   logger,
	})
	if err != nil {
		logger.Warn("cms client init failed, falling back to default transport", "error", err.Error())
		cmsClient = cms.NewClient(cfg.CMSURL, cfg.CMSToken)
	}

	tmdbClient, err := tmdb.NewClientWithOptions(tmdb.Options{
		APIKey:   cfg.TMDBAPIKey,
		ProxyURL: cfg.ProxyURL,
		Logger:   logger,
	})
	if err != nil {
		logger.Warn("tmdb client init failed, falling back to default transport", "error", err.Error())
		tmdbClient = tmdb.NewClient(cfg.TMDBAPIKey)
	}

	cloud115Client, err := cloud115.NewClientWithOptions(cloud115.Options{
		Cookie:   cfg.Cloud115Cookie,
		Throttle: cloud115Throttle,
		DryRun:   stage2DryRun,
		Logger:   logger,
	})
	if err != nil {
		logger.Warn("cloud115 client init failed, falling back to direct dry-run transport", "error", err.Error())
		cloud115Client, _ = cloud115.NewClientWithOptions(cloud115.Options{
			Cookie:   cfg.Cloud115Cookie,
			Throttle: cloud115Throttle,
			DryRun:   stage2DryRun,
			Logger:   logger,
		})
	}

	moviepilotClient, err := moviepilot.NewClientWithOptions(moviepilot.Options{
		BaseURL: cfg.MoviePilotURL,
		Token:   cfg.MoviePilotToken,
		Logger:  logger,
	})
	if err != nil {
		logger.Warn("moviepilot client init failed, falling back to default transport", "error", err.Error())
		moviepilotClient = moviepilot.NewClient(cfg.MoviePilotURL, cfg.MoviePilotToken)
	}
	// Domestic Quark Pan connects directly (never via external cfg.ProxyURL).
	quarkClient, err := quark.NewClientWithOptions(quark.Options{
		Cookie: cfg.QuarkCookie,
		DryRun: &stage3DryRun,
		Logger: logger,
	})
	if err != nil {
		logger.Warn("quark client init failed, falling back to direct dry-run transport", "error", err.Error())
		quarkClient = quark.NewClient(cfg.QuarkCookie)
	}

	// 5. Initialize Stage 1 domain services: notify, auth, analytics, and template engine.
	notifyChannelTargets := make([]notify.ChannelTarget, 0, len(cfg.NotifyChannels))
	for _, ch := range cfg.NotifyChannels {
		notifyChannelTargets = append(notifyChannelTargets, notify.ChannelTarget{
			ChatID:      ch.ChatID,
			Name:        ch.Name,
			Platform:    ch.Platform,
			Enabled:     ch.Enabled,
			NotifyTypes: append([]string(nil), ch.NotifyTypes...),
		})
	}
	embyLinkForNotify := mediaLinkBase

	enableNotify := cfg.EnableNotify
	enableLibraryNotify := cfg.EnableLibraryNotify
	notifyItemDeleted := cfg.NotifyItemDeleted
	notifyUserLogin := cfg.NotifyUserLogin

	var notifyMediaLookup notify.MediaLookup
	if embyClient.Configured() {
		notifyMediaLookup = notify.NewEmbyMediaLookup(embyClient, tmdbClient, cfg.ProxyURL)
	}

	webhookTokenStore := web.NewWebhookTokenStore(cfg.WebhookToken, cfg.ConfigFile, strings.TrimSpace(os.Getenv("EP_WEBHOOK_TOKEN")) != "")

	notifySvc := notify.NewEngine(notify.Config{
		DryRun:                           cfg.NotifyDryRun,
		TGChatID:                         cfg.TGChatID,
		LibraryNotifyBlockedLibraryIDs:   mergeUniqueStrings(cfg.LibraryNotifyBlockedIDs, cfg.ExcludedLibraries),
		LibraryNotifyMosaicLibraryIDs:    cfg.LibraryNotifyMosaicIDs,
		LibraryNotifyChannels:            cfg.LibraryNotifyChannels,
		NotifyChannels:                   notifyChannelTargets,
		EmbyLinkBase:                     embyLinkForNotify,
		EmbyLinkStyle:                    string(mediaLinkStyle),
		EnableNotify:                     &enableNotify,
		EnableLibraryNotify:              &enableLibraryNotify,
		NotifyItemDeleted:                &notifyItemDeleted,
		NotifyUserLogin:                  &notifyUserLogin,
		DisableDefaultCospuriBlock:       false,
		PlaybackNotifyExcludedLibraryIDs: cfg.PlaybackNotifyExcludedIDs,
		EpisodeDebounceWindow:            secondsToNotifyDuration(cfg.EpisodeDebounceSeconds),
		LibraryNotifyDeleteAfter:         secondsToNotifyDuration(cfg.NotifyDeleteAfterSeconds),
		WebhookAuthEnabled:               true,
		WebhookAuth: notify.WebhookAuthConfig{
			Token:           cfg.WebhookToken,
			TokenProvider:   webhookTokenStore.Get,
			AllowQueryToken: cfg.WebhookAllowQueryToken,
			Logger:          logger,
		},
	}, notify.Dependencies{
		Telegram:    tgClient,
		WeCom:       wecomClient,
		MediaLookup: notifyMediaLookup,
		Telemetry:   dbMgr.Telemetry,
		MediaHub:    dbMgr.MediaHub,
		Logger:      logger,
	})
	// The unified Telegram bot runtime owns the single getUpdates poller and
	// feeds channel-forward updates to notifySvc.HandleTelegramUpdate (wired below).

	var embyAuth auth.EmbyAuthenticator
	if embyClient.Configured() {
		embyAuth = embyClient
	}
	localAuthEnabled := cfg.LocalAuthEnabled
	defaultServerType := web.ResolveDefaultMediaServerType(cfg.EmbyLinkStyle, mediaServerName, mediaProductName, mediaLinkStyle)
	authSvc, err := auth.NewService(ctx, auth.ServiceConfig{
		DB:                 dbMgr.MediaHub,
		Emby:               embyAuth,
		JWTSecret:          cfg.JWTSecret,
		LocalAuthEnabled:   &localAuthEnabled,
		LocalAdminUsername: cfg.LocalAdminUsername,
		LocalAdminPassword: cfg.LocalAdminPassword,
		ServerTypeProvider: func() string {
			if dbMgr != nil && dbMgr.MediaHub != nil && dbMgr.MediaHub.Reader != nil {
				readCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				defer cancel()
				if st := web.StoredMediaServerType(readCtx, dbMgr.MediaHub.Reader); st != "" {
					return st
				}
			}
			return defaultServerType
		},
		Logger: logger,
	})
	if err != nil {
		return fmt.Errorf("init auth service: %w", err)
	}
	// Purge expired sessions and legacy Python-era rows (blank user_id / `{}`
	// payload) so stale cookies can never authenticate or linger in the table.
	if cleaned, cErr := authSvc.CleanupStaleSessions(ctx); cErr != nil {
		logger.Warn("cleanup stale sessions failed", "error", cErr.Error())
	} else if cleaned > 0 {
		logger.Info("cleaned stale sessions", "count", cleaned)
	}

	var embyProv analytics.EmbyProvider
	var embyAnalyticsAdapter *web.EmbyAnalyticsAdapter
	if embyClient.Configured() {
		embyAnalyticsAdapter = web.NewEmbyAnalyticsAdapter(embyClient)
		embyAnalyticsAdapter.ConfigureLinkStyle(mediaLinkStyle, mediaLinkBase)
		embyAnalyticsAdapter.SetLegacyUserDirectory(legacyUserDir)
		embyProv = embyAnalyticsAdapter
	}
	// Optional FBZ live-session & playback activity-log source.
	fbzPlaybackBase := strings.TrimSpace(cfg.FBZHost)
	fbzPlaybackKey := strings.TrimSpace(cfg.FBZAPIKey)
	if fbzPlaybackBase == "" && mediaLinkStyle == emby.EmbyLinkStyleFBZ {
		fbzPlaybackBase = strings.TrimSpace(cfg.EmbyHost)
		if fbzPlaybackKey == "" {
			fbzPlaybackKey = strings.TrimSpace(cfg.EmbyAPIKey)
		}
	}
	if fbzHost := strings.TrimSpace(cfg.FBZHost); fbzHost != "" && strings.TrimSpace(cfg.FBZAPIKey) != "" {
		fbzProv := web.NewFBZLiveAdapter(fbzHost, strings.TrimSpace(cfg.FBZAPIKey))
		if embyProv != nil {
			embyProv = web.NewMultiEmbyAnalyticsAdapter(embyProv, fbzProv)
		} else {
			embyProv = fbzProv
		}
	}
	playbackAnalytics := web.NewPlaybackAnalyticsAdapter(playbackReader)
	if fbzPlaybackBase != "" && fbzPlaybackKey != "" {
		playbackAnalytics.SetFBZPlaybackSource(web.NewFBZPlaybackSource(fbzPlaybackBase, fbzPlaybackKey))
	}
	if embyProv != nil {
		if userProv, ok := embyProv.(analytics.EmbyUsersProvider); ok {
			playbackAnalytics.SetUserNameLookup(func(lookupCtx context.Context, uid string) string {
				users, err := userProv.GetUsers(lookupCtx)
				if err != nil {
					return ""
				}
				for _, u := range users {
					if strings.EqualFold(strings.TrimSpace(u.ID), uid) {
						return strings.TrimSpace(u.Name)
					}
				}
				return ""
			})
		}
	}
	var adultItemFilter analytics.AdultItemFilter
	if af, ok := embyProv.(analytics.AdultItemFilter); ok {
		adultItemFilter = af
	}
	analyticsSvc := analytics.NewService(
		analytics.WithEmbyProvider(embyProv),
		analytics.WithAdultItemFilter(adultItemFilter),
		analytics.WithPlaybackReader(playbackAnalytics),
		analytics.WithLayoutStore(analytics.NewSQLiteLayoutStore(dbMgr.MediaHub.Reader, dbMgr.MediaHub.Writer)),
		analytics.WithDB(dbMgr.MediaHub.Reader, dbMgr.MediaHub.Writer),
		analytics.WithVersion(version),
		analytics.WithItemLinkBuilder(web.NewItemURLBuilder(mediaLinkStyle, mediaLinkBase)),
		analytics.WithPrincipalResolver(func(r *http.Request) (string, bool) {
			if p, ok := auth.PrincipalFromContext(r.Context()); ok && p != nil {
				return p.UserID, p.IsAdmin()
			}
			return "", false
		}),
	)

	// Warm the dashboard first-screen cache in the background; each aggregation is
	// an upstream round-trip, so a cold start otherwise blocks the first visit.
	go func() {
		warmCtx, warmCancel := context.WithTimeout(ctx, 90*time.Second)
		defer warmCancel()
		analyticsSvc.WarmDashboard(warmCtx)
	}()

	var templateDirs []string
	if strings.TrimSpace(cfg.TemplatesDir) != "" {
		templateDirs = append(templateDirs, cfg.TemplatesDir)
	}
	var changelogPaths []string
	if strings.TrimSpace(cfg.ChangelogPath) != "" {
		changelogPaths = append(changelogPaths, cfg.ChangelogPath)
	}
	if strings.TrimSpace(cfg.AppVersion) == "" {
		cfg.AppVersion = version
	}
	assetVer := cfg.AppVersion
	if c := strings.TrimSpace(commit); c != "" && c != "dev" {
		assetVer = cfg.AppVersion + "-" + c
	}
	templateEngine := web.NewTemplateEngine(web.TemplateEngineOptions{
		TemplateDirs:     templateDirs,
		EmbyLinkBase:     cfg.EmbyPublicURL,
		EmbyHost:         cfg.EmbyHost,
		EmbyLinkStyle:    string(mediaLinkStyle),
		MediaServerName:  mediaServerName,
		MediaProductName: mediaProductName,
		AppVersion:       cfg.AppVersion,
		AssetVersion:     assetVer,
		ChangelogPaths:   changelogPaths,
	})

	// 5b. Initialize Stage 2 domain services: library, ingestion, and ops (strictly enforcing stage2DryRun).
	// The quality-wash (洗版) page shares the 影巢 client with the hdhive plugin (backed by FBZ native plugin).
	fbzHDHive := web.NewFBZHDHiveAdapter(embyClient, tmdbClient)
	refinerAdapter := web.NewRefinerResourceAdapter(
		fbzHDHive,
		fbzHDHive,
		web.NewCloud115PluginAdapter(cloud115Client, stage3DryRun),
		"",
	)
	librarySvc := library.NewService(
		library.WithDB(dbMgr.MediaHub.Reader, dbMgr.MediaHub.Writer),
		library.WithEmbyClient(web.NewEmbyLibraryAdapter(embyClient)),
		library.WithFBZMissingClient(embyClient),
		library.WithTMDBClient(web.NewTMDBLibraryAdapter(tmdbClient)),
		library.WithCMSClient(web.NewCMSLibraryAdapter(cmsClient, stage2DryRun)),
		library.WithCloud115Client(web.NewCloud115LibraryAdapter(cloud115Client, stage2DryRun)),
		library.WithLocalFileOps(web.NewSafeLocalFileOps(stage2DryRun)),
		library.WithRefinerSearcher(refinerAdapter),
		library.WithRefinerTransferer(refinerAdapter),
		library.WithMediaServerStyle(string(mediaLinkStyle)),
		library.WithMediaServerStyleProvider(func(c context.Context) string {
			if st := web.StoredMediaServerType(c, dbMgr.MediaHub.Reader); st != "" {
				return st
			}
			return string(mediaLinkStyle)
		}),
		library.WithDryRun(stage2DryRun),
		library.WithLogger(logger),
	)
	if err := librarySvc.EnsureSchema(ctx); err != nil {
		return fmt.Errorf("ensure library schema: %w", err)
	}

	ingestionSecretKey := authSvc.DeriveKey("ingestion-transfer-settings")
	downloaderAdapter := web.NewDownloaderAdapter(stage2DryRun)
	ingestionSvc := ingestion.NewService(
		ingestion.WithDB(dbMgr.MediaHub.Reader, dbMgr.MediaHub.Writer),
		ingestion.WithTelemetryDB(dbMgr.Telemetry.Reader, dbMgr.Telemetry.Writer),
		ingestion.WithSecretKey(ingestionSecretKey),
		ingestion.WithLegacySecretKey(resolveLegacySecretKey()),
		ingestion.WithDownloader(downloaderAdapter),
		ingestion.WithTransferTester(web.NewTransferTesterAdapter()),
		ingestion.WithThrottle(cloud115Throttle),
		ingestion.WithDryRun(stage2DryRun),
		ingestion.WithInitialTransferSettings(ingestion.TransferSettings{
			DefaultBackend:          "115",
			Cloud115Enabled:         cfg.Cloud115Cookie != "",
			Cloud115Cookie:          cfg.Cloud115Cookie,
			Cloud115BatchSize:       cfg.Cloud115BatchSize,
			Cloud115BatchCooldownMS: cfg.Cloud115BatchCooldown.Milliseconds(),
			CMSEnabled:              cfg.CMSURL != "" && (cfg.CMSToken != "" || (cfg.CMSUsername != "" && cfg.CMSPassword != "")),
			CMSBaseURL:              cfg.CMSURL,
			CMSAPIToken:             cfg.CMSToken,
			MoviePilotEnabled:       cfg.MoviePilotURL != "" && cfg.MoviePilotToken != "",
			MoviePilotBaseURL:       cfg.MoviePilotURL,
			MoviePilotToken:         cfg.MoviePilotToken,
			QuarkEnabled:            cfg.QuarkCookie != "",
			QuarkCookie:             cfg.QuarkCookie,
		}),
		ingestion.WithLogger(logger),
	)
	if err := ingestionSvc.EnsureSchema(ctx); err != nil {
		return fmt.Errorf("ensure ingestion schema: %w", err)
	}

	var opsSvc *ops.Service
	opsSvc = ops.NewService(
		ops.WithDB(dbMgr.MediaHub.Reader, dbMgr.MediaHub.Writer),
		ops.WithEmbyUsers(web.NewEmbyUsersAdapter(embyClient).WithFBZBridge(fbzBridge)),
		ops.WithEmbyTaskProvider(web.NewEmbyTasksAdapter(embyClient)),
		ops.WithCalendarProvider(web.NewOpsCalendarAdapter(embyClient)),
		ops.WithSearchProvider("emby", web.NewEmbySearchAdapter(embyClient)),
		ops.WithSearchProvider("tmdb", web.NewTMDBSearchAdapter(tmdbClient)),
		ops.WithPrincipalResolver(func(r *http.Request) (*auth.Principal, bool) {
			return auth.PrincipalFromContext(r.Context())
		}),
		ops.WithLogger(logger),
		ops.WithTask(ops.TaskDefinition{
			ID:          "playback_snapshot_sync",
			Name:        "playback_snapshot_sync",
			DisplayName: "播放记录快照同步",
			Description: "同步 Emby playback_reporting.db 到本地只读快照库",
			Category:    "analytics",
			IntervalSec: int(cfg.PlaybackSnapshotInterval.Seconds()),
			Enabled:     true,
		}, func(tCtx context.Context) (ops.TaskRunResult, error) {
			res, sErr := playbackSyncer.SyncOnce(tCtx)
			if sErr != nil {
				return ops.TaskRunResult{}, sErr
			}
			return ops.TaskRunResult{
				Summary: fmt.Sprintf("synced=%v bytes=%d", res.Synced, res.SnapshotBytes),
			}, nil
		}),
		ops.WithTask(ops.TaskDefinition{
			ID:          "telemetry_cleanup",
			Name:        "telemetry_cleanup",
			DisplayName: "遥测日志 TTL 清理",
			Description: "按保留周期清理 telemetry.db 过期事件并执行增量回收",
			Category:    "maintenance",
			CronExpr:    "30 3 * * *",
			Enabled:     true,
		}, func(tCtx context.Context) (ops.TaskRunResult, error) {
			res, cErr := dbMgr.CleanupTelemetry(tCtx, time.Now().UTC(), cfg.TelemetryRetentionDays, 512)
			if cErr != nil {
				return ops.TaskRunResult{}, cErr
			}
			return ops.TaskRunResult{
				Summary: fmt.Sprintf("deleted=%d cutoff=%s", res.TotalDeleted, res.CutoffUTC),
			}, nil
		}),
		ops.WithTask(ops.TaskDefinition{
			ID:          "download_cleanup",
			Name:        "download_cleanup",
			DisplayName: "下载假种与死种巡检",
			Description: "检测下载器中的卡死任务与假种陷阱并记录清理历史",
			Category:    "ingestion",
			IntervalSec: 900,
			Enabled:     true,
		}, func(tCtx context.Context) (ops.TaskRunResult, error) {
			dr := true
			res, rErr := ingestionSvc.RunCleanup(tCtx, ingestion.CleanupRunRequest{DryRun: &dr}, "ops_task")
			if rErr != nil {
				return ops.TaskRunResult{}, rErr
			}
			return ops.TaskRunResult{
				Summary: fmt.Sprintf("dry_run=%v matched=%d deleted=%d", res.DryRun, res.Run.MatchedCount, res.Run.DeletedCount),
			}, nil
		}),
		ops.WithTask(ops.TaskDefinition{
			ID:          "calendar_weekly_sync",
			Name:        "calendar_weekly_sync",
			DisplayName: "追剧日历周表刷新",
			Description: "刷新本周追剧日历与入库状态缓存",
			Category:    "media",
			IntervalSec: 1800,
			Enabled:     true,
		}, func(tCtx context.Context) (ops.TaskRunResult, error) {
			cal, cErr := opsSvc.GetWeeklyCalendar(tCtx, "", true)
			if cErr != nil {
				return ops.TaskRunResult{}, cErr
			}
			return ops.TaskRunResult{
				Summary: fmt.Sprintf("week=%s..%s total=%d", cal.WeekStart, cal.WeekEnd, cal.Total),
			}, nil
		}),
	)
	if err := opsSvc.EnsureSchema(ctx); err != nil {
		return fmt.Errorf("ensure ops schema: %w", err)
	}

	// 5c. Initialize Stage 3 domain services: community, plugins (14-plugin registry), and sysops.
	embyCommunityChecker := web.NewEmbyCommunityAdapter(embyClient, mediaLinkBase)
	embyCommunityChecker.SetLinkStyle(mediaLinkStyle)
	embyCommunityUserLister := web.NewEmbyCommunityAdapter(embyClient, mediaLinkBase)
	embyCommunityUserLister.SetLinkStyle(mediaLinkStyle)
	communitySvc := community.NewService(
		community.WithDB(dbMgr.MediaHub.Reader, dbMgr.MediaHub.Writer),
		community.WithTMDBSearcher(web.NewTMDBCommunityAdapter(tmdbClient)),
		community.WithEmbyChecker(embyCommunityChecker),
		community.WithEmbyUserLister(embyCommunityUserLister),
		community.WithEmbyUserAdmin(embyClient),
		community.WithFBZBridge(fbzBridge),
		community.WithConfigFile(cfg.ConfigFile),
		community.WithWeComDefaults(cfg),
		community.WithEmbyLibraries(func(ctx context.Context) ([]map[string]any, error) {
			if embyClient == nil || !embyClient.Configured() {
				return nil, nil
			}
			libCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			// Bot library selectors follow the owner's configured home order.
			folders, err := embyClient.GetOrderedVirtualFolders(libCtx)
			if err != nil {
				return nil, err
			}
			libraries := make([]map[string]any, 0, len(folders))
			for _, folder := range folders {
				libraries = append(libraries, map[string]any{
					"id":   folder.ItemID,
					"name": folder.Name,
					"type": folder.CollectionType,
				})
			}
			return libraries, nil
		}),
		community.WithTelegramSender(func(ctx context.Context, botToken, chatID, text string) error {
			client, err := telegram.NewClientWithConfig(telegram.Config{
				BotToken: botToken,
				ChatID:   chatID,
				ProxyURL: cfg.ProxyURL,
			})
			if err != nil {
				return err
			}
			sendCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
			defer cancel()
			_, err = client.SendMessage(sendCtx, telegram.SendMessageRequest{ChatID: chatID, Text: text})
			return err
		}),
		community.WithNotifyReloader(func(_ context.Context, settings map[string]any, blockedIDs, mosaicIDs, playbackExcludedIDs []string) {
			notifySvc.ApplyBotConfigUpdate(buildNotifyRuntimeUpdate(settings, blockedIDs, mosaicIDs, playbackExcludedIDs))
		}),
		community.WithPrivateMode(cfg.PrivateMode),
		community.WithDryRun(stage3DryRun),
		community.WithLogger(logger),
		community.WithBotMediaServer(embyClient),
		community.WithBotMediaServerLink(mediaLinkBase, string(mediaLinkStyle)),
		community.WithBotAnalyticsProvider(web.NewBotAnalyticsAdapter(analyticsSvc).WithMediaServer(embyClient)),
		community.WithBotCalendarProvider(web.NewBotCalendarAdapter(opsSvc)),
		community.WithBotProxyURL(cfg.ProxyURL),
		community.WithBotUpdateSink(func(ctx context.Context, upd telegram.Update) {
			notifySvc.HandleTelegramUpdate(ctx, upd)
		}),
		community.WithBotWeComTester(func(tCtx context.Context, raw map[string]any) error {
			get := func(key string) string {
				if v, ok := parseRuntimeString(raw[key]); ok {
					return strings.TrimSpace(v)
				}
				return ""
			}
			baseURL := get("wecom_proxy_url")
			client, err := wecom.NewClientWithConfig(wecom.Config{
				CorpID:   get("wecom_corpid"),
				Secret:   get("wecom_corpsecret"),
				AgentID:  get("wecom_agentid"),
				ToUser:   get("wecom_touser"),
				BaseURL:  baseURL,
				ProxyURL: cfg.ProxyURL,
			})
			if err != nil {
				return err
			}
			sendCtx, cancel := context.WithTimeout(tCtx, 15*time.Second)
			defer cancel()
			return client.SendText(sendCtx, "✅ MediaHub-Go 企业微信连通性测试成功")
		}),
		community.WithQuickImportDrive(web.NewQuickImportDriveAdapter(cloud115Client)),
		community.WithTMDBSeasonCounter(web.NewTMDBSeasonCounterAdapter(tmdbClient)),
	)
	if err := communitySvc.EnsureSchema(ctx); err != nil {
		return fmt.Errorf("ensure community schema: %w", err)
	}
	pluginsSecretKey := authSvc.DeriveKey("plugins-config")
	var upload115Svc *upload115.Service
	var pluginsSvc *plugins.Service
	pluginsSvc = plugins.NewService(
		plugins.WithDB(dbMgr.MediaHub.Reader, dbMgr.MediaHub.Writer),
		plugins.WithSecretKey(pluginsSecretKey),
		plugins.WithThrottle(cloud115Throttle),
		plugins.WithDryRun(stage3DryRun),
		plugins.WithBackupDir(cfg.BackupDir),
		plugins.WithTemplatesDir(cfg.TemplatesDir),
		plugins.WithEmbyRestarter(web.NewEmbyRestarterAdapter(embyClient, stage3DryRun)),
		plugins.WithQuarkClient(web.NewQuarkPluginAdapter(quarkClient, stage3DryRun)),
		plugins.WithCloud115Client(web.NewCloud115PluginAdapter(cloud115Client, stage3DryRun)),
		plugins.WithCloud115CookieObserver(cloud115Client.SetCookie),
		plugins.WithQuarkCookieObserver(quarkClient.SetCookie),
		plugins.WithStorageRoutingObserver(func(obsCtx context.Context, routingCfg plugins.HDHiveFBZStorageRoutingConfig) {
			if upload115Svc == nil {
				return
			}
			if ch115, ok := routingCfg.Channels["115"]; ok {
				if syncErr := upload115Svc.SyncInheritedTargetCIDs(obsCtx, ch115.MovieDirID, ch115.TVDirID); syncErr != nil && logger != nil {
					logger.Warn("sync unified storage routing to upload115 failed", "error", syncErr.Error())
				}
			}
		}),
		plugins.WithCMSClient(web.NewCMSPluginAdapter(cmsClient, stage3DryRun)),
		plugins.WithHDHiveClient(fbzHDHive),
		plugins.WithUserDirectory(web.NewEmbyUserDirAdapter(embyClient, stage3DryRun)),
		plugins.WithTelegramClient(web.NewTGChannelAdapter(cfg.ProxyURL)),
		plugins.WithGapMatcher(web.NewTGChannelGapMatcher(
			dbMgr.MediaHub.Reader,
			tmdbClient,
			embyClient,
			func(ctx context.Context) bool {
				if pluginsSvc == nil {
					return true
				}
				cfgRow, err := pluginsSvc.GetPluginConfig(ctx, "tg_channel_monitor")
				if err != nil {
					return true
				}
				if v, ok := cfgRow.Config["auto_new_enabled"].(bool); ok {
					return v
				}
				return true
			},
		)),
		plugins.WithAiyingProxy(cfg.ProxyURL),
		plugins.WithAiyingDataDir(cfg.DataDir),
		plugins.WithReportProvider(web.NewPlaybackReportAdapter(playbackReader)),
		plugins.WithLibraryLister(func(lCtx context.Context) ([]map[string]any, error) {
			if embyClient == nil || !embyClient.Configured() {
				return nil, nil
			}
			folders, lErr := embyClient.GetOrderedVirtualFolders(lCtx)
			if lErr != nil {
				return nil, lErr
			}
			libs := make([]map[string]any, 0, len(folders))
			for _, f := range folders {
				libs = append(libs, map[string]any{
					"id":    f.ItemID,
					"value": f.ItemID,
					"name":  f.Name,
					"label": f.Name,
				})
			}
			return libs, nil
		}),
		plugins.WithServerTypeProvider(func(sCtx context.Context) string {
			return web.StoredMediaServerType(sCtx, dbMgr.MediaHub.Reader)
		}),
		plugins.WithNotifier(pluginNotifyAdapter{notifySvc: notifySvc}),
		plugins.WithLogger(logger),
	)
	// Wire the admin request "自动接单状态" card provider (MoviePilot + HDHive)
	// now that pluginsSvc exists; the community service is constructed below.
	autoStatusProvider := web.NewAutoStatusAdapter(moviepilotClient, pluginsSvc)
	communitySvc.SetAutoStatusProvider(autoStatusProvider)

	directHDHive := web.NewDirectHDHiveAdapter(pluginsSvc.HDHiveDirectSettings, fbzHDHive)
	directHDHive.SetRelayProvider(pluginsSvc.HDHiveDirectRelaySettings)
	directHDHive.SetProxyProvider(pluginsSvc.HDHiveDirectProxy)
	directHDHive.SetTokenRefresher(pluginsSvc.RefreshHDHiveDirectToken)
	pluginsSvc.SetHDHiveDirectClient(directHDHive)
	if err := pluginsSvc.EnsureSchema(ctx); err != nil {
		return fmt.Errorf("ensure plugins schema: %w", err)
	}
	pluginsSvc.HydrateRuntimeCookies(ctx)
	communitySvc.StartFBZOrganizer(ctx, embyClient, pluginsSvc.IsCloud115DryRun)
	defer communitySvc.StopFBZOrganizer()
	cloud115Client.SetTransferSuccessObserver(communitySvc.NotifyCloud115TransferSuccess)
	pluginsSvc.SetHDHiveIngestSuccessObserver(communitySvc.NotifyCloud115TransferSuccess)

	// Start transfer callers after the organizer observer is wired.
	communitySvc.StartQuickImportWorker()
	communitySvc.StartBotRuntime(ctx)
	communitySvc.StartWatchSampler(ctx)
	pluginsSvc.StartHDHiveAutoCheckin(ctx)
	resourceRouter := &resources.MultiSourceRouter{
		Order:        librarySvc.ResourceSourceOrder,
		Aiying:       pluginsSvc.SearchAiying,
		HDHive:       pluginsSvc.SearchHDHiveResources,
		HHKan:        web.NewHHKanMultiSearcher(pluginsSvc),
		TG:           web.NewTGMultiSearcher(dbMgr.MediaHub.Reader, pluginsSvc),
		AcceptHDHive: community.HDHiveResourceMatches,
	}
	librarySvc.AttachResourceRouter(resourceRouter, pluginsSvc)
	librarySvc.AttachGapAutoFill(pluginsSvc.TransferHDHiveGap, community.HDHiveGapCoverage, pluginsSvc.HDHiveGapDryRun,
		pluginsSvc.HDHiveGapPointsLimit, notifySvc.SendGapAutoFillSummary)
	librarySvc.AttachTGGapSource(pluginsSvc.TGGapSource, pluginsSvc.TransferTGGap)
	librarySvc.AttachHHKanGapSource(pluginsSvc.HHKanGapSource, pluginsSvc.TransferHHKanGap, communitySvc.NotifyCloud115TransferSuccess)
	notifySvc.AttachGapEpisodeAdded(librarySvc.GapEpisodeAdded)
	librarySvc.StartRefinerAutoRescan(ctx)
	defer librarySvc.StopRefinerAutoRescan()
	librarySvc.AttachRequestPendingMarker(communitySvc.MarkRequestWaitingLibrary)
	librarySvc.AttachManualHDHiveTransfer(pluginsSvc.TransferHDHiveManualWithMediaType)
	librarySvc.AttachManualHDHiveTransferV2(func(ctx context.Context, req library.ManualHDHiveTransferRequest) (map[string]any, error) {
		return pluginsSvc.TransferHDHiveManualWithOptions(ctx, plugins.HDHiveManualTransferOptions{
			Slug:        req.Slug,
			Title:       req.Title,
			TargetCID:   req.TargetCID,
			MediaType:   req.MediaType,
			PanType:     req.PanType,
			TMDBID:      req.TMDBID,
			RebuildSTRM: true,
			DryRun:      req.DryRun,
		})
	})
	librarySvc.AttachHHKanMagnetByID(web.NewHHKanMagnetByIDResolver(pluginsSvc))
	librarySvc.AttachManualShareTransfer(web.NewTGShareTransferer(pluginsSvc))
	librarySvc.AttachTransferNotifier(notifySvc.SendTransferNotice)
	adminPublicBase := firstNonEmptyEnv(
		os.Getenv("EP_ADMIN_PUBLIC_URL"),
		os.Getenv("EP_HDHIVE_OAUTH_CALLBACK_BASE"),
		os.Getenv("EP_PUBLIC_BASE_URL"),
	)
	librarySvc.AttachTransferButtonNotifier(adminPublicBase, notifySvc.SendTransferNoticeWithButtons)
	communitySvc.AttachResourceRouter(resourceRouter, librarySvc.TransferAiyingResource)
	communitySvc.AttachFBZRequestSync(embyClient, pluginsSvc.TransferHDHiveGap, pluginsSvc.IsCloud115DryRun,
		pluginsSvc.HDHiveGapDryRun, notifySvc.SendFBZRequestSyncNotice)
	communitySvc.AttachOngoingFollow(web.NewTMDBSeasonCounterAdapter(tmdbClient), embyClient)
	communitySvc.AttachTransferMismatchPatrol(moviepilotClient, notifySvc.SendTransferNotice)
	notifySvc.AttachFBZRequestEvent(communitySvc.FBZRequestWebhookEvent)
	notifySvc.AttachRefinerWebhookSignalHook(func(hCtx context.Context, sig notify.RefinerWebhookSignal) {
		librarySvc.HandleRefinerWebhookEvent(hCtx, library.RefinerWebhookEvent{
			EventType:   sig.EventType,
			ItemID:      sig.ItemID,
			ItemType:    sig.ItemType,
			LibraryID:   sig.LibraryID,
			LibraryName: sig.LibraryName,
			Path:        sig.Path,
			OldFiles:    sig.OldFiles,
			IsWash:      sig.IsWash,
		})
	})
	communitySvc.AttachAutoDispatcher(web.BuildAutoDispatchDeps(
		dbMgr.MediaHub.Reader,
		pluginsSvc,
		moviepilotClient,
		adminPublicBase,
		notifySvc.SendTransferNoticeWithButtons,
		notifySvc.SendTransferNotice,
	))

	// 洗版转存目标目录复用 cloud115 插件的 target_cid，并接入 4 源搜片 + 115 原生分类/TMDB 锚点转存。
	refinerAdapter.SetTargetCIDProvider(func() string {
		cfg, err := pluginsSvc.GetPluginConfig(context.Background(), "cloud115")
		if err != nil {
			return ""
		}
		if v, ok := cfg.Config["target_cid"].(string); ok {
			return strings.TrimSpace(v)
		}
		return ""
	})
	librarySvc.AttachRefinerTMDBResolver(web.NewRefinerTMDBResolver(fbzHDHive))
	librarySvc.AttachRefinerNativeTransfer(web.NewRefinerNativeTransferer(
		pluginsSvc,
		librarySvc,
		web.NewHHKanMagnetByIDResolver(pluginsSvc),
	))

	// Wire the hhkan resource-search plugin into the gaps page (缺集管理 → 搜索资源 / 预览 / 下载).
	librarySvc.AttachGapResources(web.NewHHKanGapsAdapter(pluginsSvc))
	librarySvc.AttachGapOfflineSubmitter(web.NewHHKanOfflineSubmitter(pluginsSvc))

	sysopsSvc := sysops.NewService(
		sysops.WithDBManager(web.NewDBManagerSysOpsAdapter(dbMgr)),
		sysops.WithEmbyProvider(web.NewEmbySysOpsAdapter(embyClient, stage3DryRun)),
		sysops.WithPlaybackProvider(web.NewPlaybackSysOpsAdapter(playbackReader)),
		sysops.WithBackupDir(cfg.BackupDir),
		sysops.WithChangelogPath(cfg.ChangelogPath),
		sysops.WithConfigDir(cfg.ConfigDir),
		sysops.WithUpdateCheckProxy(cfg.ProxyURL),
		sysops.WithUpdateCheckImage(firstNonEmptyEnv(os.Getenv("EP_UPDATE_DOCKER_IMAGE"), "ikirito/mediahub")),
		sysops.WithUpdateCheckGitHubToken(firstNonEmptyEnv(os.Getenv("EP_UPDATE_GITHUB_TOKEN"), os.Getenv("GITHUB_TOKEN"))),
		sysops.WithDryRun(stage3DryRun),
		sysops.WithLogger(logger),
	)
	if err := sysopsSvc.EnsureSchema(ctx); err != nil {
		return fmt.Errorf("ensure sysops schema: %w", err)
	}
	analyticsSvc.SetOnInsightIgnoreChanged(func() {
		if librarySvc != nil {
			librarySvc.InvalidateRefinerCache()
		}
		if sysopsSvc != nil {
			sysopsSvc.InvalidateInsightCache()
		}
	})
	librarySvc.SetOnRefinerIgnoreChanged(func() {
		if sysopsSvc != nil {
			sysopsSvc.InvalidateInsightCache()
		}
	})

	// Wire the hhkan plugin into 全局搜索 as an extra "resources" group.
	sysopsSvc.AttachResourceSearchers(web.NewHHKanGlobalSearchAdapter(pluginsSvc))

	// Initialize Phase 1A Subscription Center (content subscriptions, rule engine, MP import).
	subscriptionSvc := subscription.NewService(
		subscription.WithDB(dbMgr.MediaHub.Reader, dbMgr.MediaHub.Writer),
		subscription.WithLibraryChecker(web.NewSubscriptionLibraryAdapter(embyCommunityChecker)),
		subscription.WithTMDBResolver(web.NewSubscriptionTMDBAdapter(tmdbClient)),
		subscription.WithFBZSubscriptionsClient(web.NewSubscriptionFBZSubscriptionsAdapter(embyClient)),
		subscription.WithMoviePilotClient(moviepilotClient),
		subscription.WithLogger(logger),
	)
	if err := subscriptionSvc.EnsureSchema(ctx); err != nil {
		return fmt.Errorf("ensure subscription schema: %w", err)
	}
	subscriptionSvc.StartScheduler(ctx)
	defer subscriptionSvc.StopScheduler()

	// Initialize Native 115 Local Upload Engine (safe default: enabled=false until explicitly turned on).
	upload115Svc = upload115.NewService(
		upload115.WithDB(dbMgr.MediaHub.Reader, dbMgr.MediaHub.Writer),
		upload115.WithCookieProvider(func(cCtx context.Context) string {
			if ck := pluginsSvc.GetCloud115Cookie(cCtx); ck != "" {
				return ck
			}
			return strings.TrimSpace(cfg.Cloud115Cookie)
		}),
		upload115.WithUnifiedRoutingProvider(pluginsSvc.GetFBZUnified115Dirs),
		upload115.WithQBClient(upload115.NewHTTPQBClient(func(qCtx context.Context) ([]upload115.QBClientConfig, error) {
			if ingestionSvc == nil {
				return nil, nil
			}
			clients, err := ingestionSvc.ListClientsForDispatch(qCtx, false)
			if err != nil {
				return nil, err
			}
			out := make([]upload115.QBClientConfig, 0, len(clients))
			for _, cl := range clients {
				out = append(out, upload115.QBClientConfig{
					ID:         cl.ID,
					Name:       cl.Name,
					ClientType: cl.ClientType,
					BaseURL:    cl.BaseURL,
					Username:   cl.Username,
					Password:   cl.Password,
					Enabled:    cl.Enabled,
					IsDefault:  cl.IsDefault,
					VerifyTLS:  cl.VerifyTLS,
				})
			}
			return out, nil
		}, nil)),
		upload115.WithLogger(logger),
	)
	if err := upload115Svc.EnsureSchema(ctx); err != nil {
		return fmt.Errorf("ensure upload115 schema: %w", err)
	}
	upload115Svc.Start(ctx)
	defer upload115Svc.Stop()

	// Initialize native PT Subscription Engine (sites, RSS/search matching, MP site import/snapshot, qBittorrent dispatch).
	ptsubSecretKey := authSvc.DeriveKey("ptsub-site-credentials")
	ptsubSvc := ptsub.NewService(
		ptsub.WithDB(dbMgr.MediaHub.Reader, dbMgr.MediaHub.Writer, ptsubSecretKey),
		ptsub.WithSubscriptionService(subscriptionSvc),
		ptsub.WithLibraryChecker(web.NewSubscriptionLibraryAdapter(embyCommunityChecker)),
		ptsub.WithMediaRecognizer(web.NewPTMediaRecognizerAdapter(tmdbClient)),
		ptsub.WithLibraryBaselineInspector(web.NewPTLibraryBaselineAdapter(embyClient)),
		ptsub.WithCustomRSSNotifier(web.NewPTCustomRSSNotifierAdapter(notifySvc)),
		ptsub.WithUploadJobLookup(ptsubUploadJobLookupAdapter{svc: upload115Svc}),
		ptsub.WithDownloadClientProvider(web.NewPTDownloadClientAdapter(ingestionSvc)),
		ptsub.WithMoviePilotClient(moviepilotClient),
		ptsub.WithProxyURL(cfg.ProxyURL),
		ptsub.WithLogger(logger),
	)
	if err := ptsubSvc.EnsureSchema(ctx); err != nil {
		return fmt.Errorf("ensure ptsub schema: %w", err)
	}
	ptsubSvc.StartScheduler(ctx)
	defer ptsubSvc.StopScheduler()

	// Initialize SubX Phase 1B Resource Providers Hub (8 clean-room resource sites, 115 batch checker, snapshots, verifiers).
	resourceHubSecretKey := authSvc.DeriveKey("resourcehub-provider-credentials")
	rhCloudLister := web.NewResourceHubCloud115Lister(cloud115Client)
	resourceHubSvc := resourcehub.NewService(
		resourcehub.WithDB(dbMgr.MediaHub.Reader, dbMgr.MediaHub.Writer, resourceHubSecretKey),
		resourcehub.WithLegacyPluginSecretKey(pluginsSecretKey),
		resourcehub.WithSubscriptionService(subscriptionSvc),
		resourcehub.WithHDHiveBridge(web.NewResourceHubHDHiveBridge(pluginsSvc)),
		resourcehub.WithAiyingBridge(web.NewResourceHubAiyingBridge(pluginsSvc)),
		resourcehub.WithTransferVerifiers(
			resourcehub.NewShareTransferVerifier(rhCloudLister, 3, 1500*time.Millisecond),
			resourcehub.NewOfflineTransferVerifier(rhCloudLister, rhCloudLister, 3, 1500*time.Millisecond),
		),
		resourcehub.WithProxyURL(cfg.ProxyURL),
		resourcehub.WithLogger(logger.Logger),
	)
	if err := resourceHubSvc.EnsureSchema(ctx); err != nil {
		return fmt.Errorf("ensure resourcehub schema: %w", err)
	}
	if hdhiveDef, hErr := pluginsSvc.GetPlugin(ctx, "hdhive"); hErr == nil {
		if rErr := resourceHubSvc.ReconcileHDHiveEnabled(ctx, hdhiveDef.Enabled); rErr != nil {
			logger.Warn("reconcile hdhive enabled state failed", "error", rErr.Error())
		}
	}
	if aiyingDef, aErr := pluginsSvc.GetPlugin(ctx, "aiying"); aErr == nil {
		if rErr := resourceHubSvc.ReconcileAiyingEnabled(ctx, aiyingDef.Enabled); rErr != nil {
			logger.Warn("reconcile aiying enabled state failed", "error", rErr.Error())
		}
	}
	pluginsSvc.SetHHKanConfigProvider(func(pCtx context.Context) (plugins.HHKanRuntimeConfig, error) {
		rc, err := resourceHubSvc.GetHHKanRuntimeConfig(pCtx)
		if err != nil {
			return plugins.HHKanRuntimeConfig{OfflineDryRun: true}, err
		}
		return plugins.HHKanRuntimeConfig{
			Enabled:          rc.Enabled,
			BaseURL:          rc.BaseURL,
			Token:            rc.Token,
			DefaultLimit:     rc.DefaultLimit,
			ProbeMax:         rc.ProbeMax,
			TimeoutSeconds:   rc.TimeoutSeconds,
			OfflineTargetCID: rc.OfflineTargetCID,
			OfflineDryRun:    rc.OfflineDryRun,
			AllowWholeSeason: rc.AllowWholeSeason,
		}, nil
	})
	pluginsSvc.SetHHKanMagnetCache(resourceHubSvc.GetCachedHHKanMagnet, resourceHubSvc.SaveCachedHHKanMagnetResult)
	resourceRouter.DynamicSearchAll = web.NewDynamicMultiSourceSearchAll(
		resourceRouter, resourceHubSvc, pluginsSvc, librarySvc, dbMgr.MediaHub.Reader,
	)
	librarySvc.AttachUnifiedManualTransfer(web.NewUnifiedManualTransferer(
		resourceRouter, resourceHubSvc, pluginsSvc, librarySvc, dbMgr.MediaHub.Reader,
	))
	communitySvc.AttachUnifiedAutoDispatchFallback(web.NewUnifiedAutoDispatchFallback(
		resourceRouter, resourceHubSvc, pluginsSvc, librarySvc, dbMgr.MediaHub.Reader,
	))
	unifiedPipeline := web.NewUnifiedResourcePipeline(
		resourceRouter, resourceHubSvc, pluginsSvc, librarySvc, dbMgr.MediaHub.Reader,
	)
	librarySvc.AttachGapResourcePipeline(web.NewGapResourcePipeline(
		resourceRouter, resourceHubSvc, pluginsSvc, librarySvc, dbMgr.MediaHub.Reader,
	))
	librarySvc.StartGapAutoFillWorker(ctx)
	defer librarySvc.StopGapAutoFillWorker()
	pluginsSvc.SetTGGapProcessor(librarySvc.ProcessTGMonitorGap)
	pluginsSvc.StartTGChannelMonitor(ctx)
	defer pluginsSvc.StopTGChannelMonitor()
	subscriptionSvc.AttachUnifiedResourcePipeline(unifiedPipeline)
	resourceHubSvc.AttachUnifiedTransferer(unifiedPipeline.Transfer)
	communitySvc.AttachSubscriptionRequests(subscriptionSvc)
	if err := communitySvc.BridgeExistingSubscriptionRequests(ctx); err != nil {
		return fmt.Errorf("bridge approved subscriptions: %w", err)
	}
	notifySvc.AttachFBZRequestLibraryAdded(func(mediaType string, tmdbID int64, title string) {
		communitySvc.FBZRequestLibraryAdded(mediaType, tmdbID, title)
		subscriptionSvc.NotifyLibraryAdded()
	})
	communitySvc.StartFBZRequestSync(ctx)
	defer communitySvc.StopFBZRequestSync()
	communitySvc.StartAutoDispatcher(ctx)
	defer communitySvc.StopAutoDispatcher()
	subscriptionSvc.AttachAssistantDeps(subscription.AssistantDeps{
		TMDB:             web.NewSubscriptionTMDBLifecycleAdapter(tmdbClient, dbMgr.MediaHub.Reader, dbMgr.MediaHub.Writer),
		Downloader:       web.NewSubscriptionAssistantDownloaderAdapter(ingestionSvc, downloaderAdapter),
		PTBridge:         ptsubSvc,
		Upload115Checker: web.NewSubscriptionAssistantUpload115Checker(dbMgr.MediaHub.Reader),
		Notifier:         notifySvc.SendSubscriptionAssistantNotice,
		WithRunSlot:      librarySvc.WithGapRunSlot,
	})
	subscriptionSvc.StartContentAutoScheduler(ctx, subscription.AutoRunnerHandlers{
		WithRunSlot:     librarySvc.WithGapRunSlot,
		MovieInLibrary:  web.NewSubscriptionLibraryAdapter(embyCommunityChecker).MovieInLibrary,
		MovieQuality:    web.NewSubscriptionMovieQuality(embyClient),
		SeasonInventory: web.NewSubscriptionSeasonInventory(web.NewTMDBSeasonCounterAdapter(tmdbClient), embyClient),
		WashPTSearch:    web.NewSubscriptionWashPTHandler(ptsubSvc),
		SyncRequests:    communitySvc.BridgeExistingSubscriptionRequests,
		RequestComplete: communitySvc.FulfillSubscriptionRequest,
		RequestTransfer: communitySvc.MarkSubscriptionRequestTransferred,
	})
	defer subscriptionSvc.StopContentAutoScheduler()

	// Initialize Cover Studio plugin service (FBZ dynamic covers + SubX Cover Studio).
	coverStudioSvc := coverstudio.NewService(
		coverstudio.WithDB(dbMgr.MediaHub.Reader, dbMgr.MediaHub.Writer),
		coverstudio.WithDataDir(cfg.DataDir),
		coverstudio.WithMediaGateway(coverstudio.NewEmbyMediaGateway(embyClient, func(sCtx context.Context) string {
			if st := web.StoredMediaServerType(sCtx, dbMgr.MediaHub.Reader); st != "" {
				return st
			}
			return string(mediaLinkStyle)
		})),
		coverstudio.WithLogger(logger),
	)
	if err := coverStudioSvc.EnsureSchema(ctx); err != nil {
		return fmt.Errorf("ensure cover_studio schema: %w", err)
	}
	coverStudioSvc.StartScheduler(ctx)
	defer coverStudioSvc.StopScheduler()

	// 6. Schedule daily telemetry.db TTL cleanup + PRAGMA incremental_vacuum (03:30 daily).
	scheduler := cron.New()
	if _, err := scheduler.AddFunc("30 3 * * *", func() {
		cleanCtx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		res, cErr := dbMgr.CleanupTelemetry(cleanCtx, time.Now().UTC(), cfg.TelemetryRetentionDays, 512)
		if cErr != nil {
			logger.ErrorRateLimited(cleanCtx, "telemetry:cleanup:error", "telemetry TTL cleanup failed", "error", cErr.Error())
			return
		}
		logger.Info("telemetry TTL cleanup completed",
			"total_deleted", res.TotalDeleted,
			"cutoff_utc", res.CutoffUTC,
			"vacuum_pages", res.VacuumPages,
		)
	}); err != nil {
		return fmt.Errorf("register telemetry cleanup cron: %w", err)
	}
	scheduler.Start()

	// 7. Construct Strangler Fig reverse proxy (when MH_LEGACY_UPSTREAM is set), dynamic routes hot-reloader, and 3-in-1 HTTP/TCP listeners.
	policy := web.NewTakeoverPolicy(cfg.TakeoverPrefixes)
	var strangler *web.StranglerProxy
	if strings.TrimSpace(cfg.LegacyUpstream) != "" {
		strangler, err = web.NewStranglerProxy(cfg.LegacyUpstream, policy, logger)
		if err != nil {
			return fmt.Errorf("init strangler proxy: %w", err)
		}
	}

	var routesReloader *web.RoutesReloader
	if cfg.RoutesFile != "" {
		routesReloader = web.NewRoutesReloader(cfg.RoutesFile, policy, cfg.RoutesReloadInterval, logger)
		routesReloader.Start(ctx)
	}

	deps := web.Dependencies{
		Config:           cfg,
		DB:               dbMgr,
		Queue:            jobQueue,
		Cloud115Throttle: cloud115Throttle,
		Strangler:        strangler,
		Logger:           logger,
		Build: web.BuildInfo{
			Version:   version,
			Commit:    commit,
			BuildTime: buildTime,
		},
		StartedAt:         startedAt,
		Emby:              embyClient,
		PlaybackSyncer:    playbackSyncer,
		Auth:              authSvc,
		Analytics:         analyticsSvc,
		Notify:            notifySvc,
		WebhookTokenStore: webhookTokenStore,
		Templates:         templateEngine,
		CMS:               cmsClient,
		TMDB:              tmdbClient,
		Cloud115:          cloud115Client,
		MoviePilot:        moviepilotClient,
		Library:           librarySvc,
		Ingestion:         ingestionSvc,
		Ops:               opsSvc,
		Quark:             quarkClient,
		Community:         communitySvc,
		Plugins:           pluginsSvc,
		SysOps:            sysopsSvc,
		Subscription:      subscriptionSvc,
		PTSub:             ptsubSvc,
		ResourceHub:       resourceHubSvc,
		CoverStudio:       coverStudioSvc,
		Upload115:         upload115Svc,
	}

	cleanupBackground := func() {
		cancelRun()
		upload115Svc.Stop()
		coverStudioSvc.StopScheduler()
		ptsubSvc.StopScheduler()
		subscriptionSvc.StopScheduler()
		pluginsSvc.StopTGChannelMonitor()
		communitySvc.StopFBZOrganizer()
		librarySvc.StopRefinerAutoRescan()
		librarySvc.StopGapAutoFillWorker()
		pluginsSvc.StopHDHiveAutoCheckin()
		pluginsSvc.StopCloud115RelayVerifiers()
		communitySvc.StopFBZRequestSync()
		pluginsSvc.CloseAiying()
		communitySvc.StopWatchSampler()
		communitySvc.StopBotRuntime()
		communitySvc.StopQuickImportWorker()
		routesReloader.Wait()
		playbackSyncer.Wait()
		shutNotifyCtx, cancelNotify := context.WithTimeout(context.Background(), 5*time.Second)
		_ = notifySvc.Close(shutNotifyCtx)
		cancelNotify()
		scheduler.Stop()
		_ = jobQueue.Stop(context.Background())
	}

	servers := []*httpserver.ManagedServer{
		httpserver.NewManagedServer(httpserver.ServerConfig{
			Name:    "main",
			Addr:    cfg.ListenAddr(),
			Handler: web.NewMainHandler(deps),
		}),
	}
	if cfg.PortalListen != "" {
		servers = append(servers, httpserver.NewManagedServer(httpserver.ServerConfig{
			Name:    "portal",
			Addr:    cfg.PortalListen,
			Handler: web.NewPortalHandler(deps),
		}))
	}
	if cfg.WebhookBridgeListen != "" {
		bridgeUpstream := strings.TrimSpace(cfg.WebhookBridgeUpstream)
		if bridgeUpstream == "" {
			bridgeUpstream = fmt.Sprintf("http://127.0.0.1:%d", cfg.Port)
		}
		bridgeSrv, _, bErr := web.NewWebhookBridgeServer(web.WebhookBridgeConfig{
			ListenAddr:  cfg.WebhookBridgeListen,
			UpstreamURL: bridgeUpstream,
			ConfigPath:  cfg.ConfigFile,
			Logger:      logger,
		})
		if bErr != nil {
			cleanupBackground()
			return fmt.Errorf("%w: %v", config.ErrInvalidWebhookBridgeConfig, bErr)
		}
		servers = append(servers, httpserver.NewManagedFromHTTPServer("webhook-bridge", bridgeSrv))
	}

	var edgeServer *edge.Server
	if cfg.EdgeListen != "" {
		edgeServer, err = edge.NewServer(edge.Config{
			ListenAddr:    cfg.EdgeListen,
			UpstreamAddr:  cfg.EdgeUpstream,
			TrustedCIDRs:  cfg.EdgeTrusted,
			HeaderTimeout: cfg.EdgeHeaderTimeout,
			Logger:        logger,
		})
		if err != nil {
			cleanupBackground()
			return fmt.Errorf("%w: %v", config.ErrInvalidEdgeConfig, err)
		}
	}

	group := httpserver.NewGroup(logger, servers...)
	errCh := make(chan error, len(servers)+1)
	if err := group.StartAll(errCh); err != nil {
		cleanupBackground()
		return err
	}

	if edgeServer != nil {
		if err := edgeServer.Start(errCh); err != nil {
			shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			_ = group.ShutdownAll(shutCtx)
			cancel()
			cleanupBackground()
			return err
		}
	}

	// Wait for termination signal or fatal server error.
	var runErr error
	select {
	case <-ctx.Done():
		logger.Info("shutdown signal received, draining services")
	case srvErr := <-errCh:
		logger.Error("server listener terminated unexpectedly", "error", srvErr.Error())
		runErr = srvErr
		cancelRun()
	}

	// Graceful ordered shutdown:
	// Edge TCP -> HTTP listeners -> Routes Reloader -> Playback Syncer -> Notify Service -> Cron -> Job Queue -> Databases.
	shutCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	if edgeServer != nil {
		if eErr := edgeServer.Shutdown(shutCtx); eErr != nil {
			logger.Error("edge server shutdown error", "error", eErr.Error())
		}
	}

	if sErr := group.ShutdownAll(shutCtx); sErr != nil {
		logger.Error("http server shutdown error", "error", sErr.Error())
	}

	cancelRun()
	upload115Svc.Stop()
	coverStudioSvc.StopScheduler()
	ptsubSvc.StopScheduler()
	subscriptionSvc.StopScheduler()
	pluginsSvc.StopTGChannelMonitor()
	communitySvc.StopFBZOrganizer()
	librarySvc.StopRefinerAutoRescan()
	librarySvc.StopGapAutoFillWorker()
	pluginsSvc.StopHDHiveAutoCheckin()
	pluginsSvc.StopCloud115RelayVerifiers()
	communitySvc.StopFBZRequestSync()
	pluginsSvc.CloseAiying()
	communitySvc.StopWatchSampler()
	communitySvc.StopBotRuntime()
	communitySvc.StopQuickImportWorker()
	routesReloader.Wait()
	playbackSyncer.Wait()

	if nErr := notifySvc.Close(shutCtx); nErr != nil {
		logger.Error("notify service shutdown error", "error", nErr.Error())
	}

	cronCtx := scheduler.Stop()
	select {
	case <-cronCtx.Done():
	case <-shutCtx.Done():
	}

	if qErr := jobQueue.Stop(shutCtx); qErr != nil {
		logger.Error("job queue shutdown error", "error", qErr.Error())
	}

	logger.Info("mediahub-go stopped cleanly")
	return runErr
}

type ptsubUploadJobLookupAdapter struct {
	svc *upload115.Service
}

func (a ptsubUploadJobLookupAdapter) BatchLatestUploadJobs(ctx context.Context, infoHashes []string) (map[string]ptsub.UploadJobSummary, error) {
	if a.svc == nil || len(infoHashes) == 0 {
		return map[string]ptsub.UploadJobSummary{}, nil
	}
	raw, err := a.svc.BatchLatestSummaryByInfoHashes(ctx, infoHashes)
	if err != nil {
		return nil, err
	}
	out := make(map[string]ptsub.UploadJobSummary, len(raw))
	for hash, sum := range raw {
		out[hash] = ptsub.UploadJobSummary{
			ID:              sum.ID,
			Status:          sum.Status,
			UploadMode:      sum.UploadMode,
			ProgressPercent: sum.ProgressPercent,
			UploadedBytes:   sum.UploadedBytes,
			TotalBytes:      sum.TotalBytes,
			SpeedBPS:        sum.SpeedBPS,
			ETASeconds:      sum.ETASeconds,
			FileCount:       sum.FileCount,
			CompletedFiles:  sum.CompletedFiles,
			CurrentFile:     sum.CurrentFile,
			TargetPath:      sum.TargetPath,
			ErrorMessage:    sum.ErrorMessage,
			DurationMS:      sum.DurationMS,
			FinishedAt:      sum.FinishedAt,
		}
	}
	return out, nil
}

func firstNonEmptyEnv(values ...string) string {
	for _, value := range values {
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func mergeUniqueStrings(lists ...[]string) []string {
	seen := make(map[string]struct{})
	out := make([]string, 0)
	for _, list := range lists {
		for _, item := range list {
			trimmed := strings.TrimSpace(item)
			if trimmed == "" {
				continue
			}
			key := strings.ToLower(trimmed)
			if _, ok := seen[key]; !ok {
				seen[key] = struct{}{}
				out = append(out, trimmed)
			}
		}
	}
	return out
}

func secondsToNotifyDuration(sec int) time.Duration {
	if sec < 0 {
		return -1
	}
	if sec == 0 {
		return 0
	}
	return time.Duration(sec) * time.Second
}

func buildNotifyRuntimeUpdate(settings map[string]any, blockedIDs, mosaicIDs, playbackExcludedIDs []string) notify.RuntimeBotConfigUpdate {
	update := notify.RuntimeBotConfigUpdate{}
	if blockedIDs != nil {
		update.LibraryBlockedIDs = blockedIDs
	}
	if mosaicIDs != nil {
		update.LibraryMosaicIDs = mosaicIDs
	}
	if playbackExcludedIDs != nil {
		update.PlaybackExcludedIDs = playbackExcludedIDs
	}
	if settings == nil {
		return update
	}
	if raw, ok := settings["enable_notify"]; ok && raw != nil {
		if value, ok := parseRuntimeBool(raw); ok {
			update.EnableNotify = &value
		}
	}
	if raw, ok := settings["enable_library_notify"]; ok && raw != nil {
		if value, ok := parseRuntimeBool(raw); ok {
			update.EnableLibraryNotify = &value
		}
	}
	if raw, ok := settings["library_notify_channels"]; ok && raw != nil {
		if channels, ok := parseRuntimeStringList(raw); ok {
			update.LibraryNotifyChannels = channels
		}
	}
	if raw, ok := settings["notify_channels"]; ok && raw != nil {
		if channels, ok := parseRuntimeChannelTargets(raw, true); ok {
			update.NotifyChannels = channels
		}
	}
	if raw, ok := settings["notify_groups"]; ok && raw != nil {
		if groups, ok := parseRuntimeChannelTargets(raw, false); ok {
			update.NotifyGroups = groups
		}
	}
	if raw, ok := settings["tg_chat_id"]; ok && raw != nil {
		if chatID, ok := parseRuntimeString(raw); ok {
			update.TGChatID = &chatID
		}
	}
	return update
}

func parseRuntimeBool(raw any) (bool, bool) {
	switch value := raw.(type) {
	case bool:
		return value, true
	case string:
		switch strings.ToLower(strings.TrimSpace(value)) {
		case "true", "1", "yes", "on":
			return true, true
		case "false", "0", "no", "off":
			return false, true
		}
	case float64:
		if value == 1 {
			return true, true
		}
		if value == 0 {
			return false, true
		}
	case int:
		if value == 1 {
			return true, true
		}
		if value == 0 {
			return false, true
		}
	}
	return false, false
}

func parseRuntimeString(raw any) (string, bool) {
	switch value := raw.(type) {
	case string:
		return value, true
	case float64:
		return fmt.Sprintf("%.0f", value), true
	case int:
		return fmt.Sprintf("%d", value), true
	case int64:
		return fmt.Sprintf("%d", value), true
	case json.Number:
		return value.String(), true
	default:
		return "", false
	}
}

func parseRuntimeStringList(raw any) ([]string, bool) {
	switch value := raw.(type) {
	case []string:
		return normalizeRuntimeStringList(value), true
	case []any:
		out := make([]string, 0, len(value))
		for _, item := range value {
			text, ok := parseRuntimeString(item)
			if !ok {
				continue
			}
			if trimmed := strings.TrimSpace(text); trimmed != "" {
				out = append(out, trimmed)
			}
		}
		return out, true
	case string:
		trimmed := strings.TrimSpace(value)
		if trimmed == "" {
			return []string{}, true
		}
		if strings.HasPrefix(trimmed, "[") {
			var parsed []any
			if err := json.Unmarshal([]byte(trimmed), &parsed); err != nil {
				return nil, false
			}
			return parseRuntimeStringList(parsed)
		}
		return normalizeRuntimeStringList(strings.Split(trimmed, ",")), true
	default:
		return nil, false
	}
}

func normalizeRuntimeStringList(items []string) []string {
	out := make([]string, 0, len(items))
	for _, item := range items {
		if trimmed := strings.TrimSpace(item); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

func parseRuntimeChannelTargets(raw any, includePlatform bool) ([]notify.ChannelTarget, bool) {
	var entries []map[string]any
	switch value := raw.(type) {
	case string:
		trimmed := strings.TrimSpace(value)
		if trimmed == "" {
			return []notify.ChannelTarget{}, true
		}
		if err := json.Unmarshal([]byte(trimmed), &entries); err != nil {
			return nil, false
		}
	case []map[string]any:
		entries = value
	case []any:
		entries = make([]map[string]any, 0, len(value))
		for _, item := range value {
			entry, ok := item.(map[string]any)
			if !ok {
				return nil, false
			}
			entries = append(entries, entry)
		}
	default:
		return nil, false
	}
	out := make([]notify.ChannelTarget, 0, len(entries))
	for _, entry := range entries {
		chatID, _ := parseRuntimeString(entry["chat_id"])
		chatID = strings.TrimSpace(chatID)
		if chatID == "" {
			continue
		}
		name, _ := parseRuntimeString(entry["name"])
		enabled := true
		if rawEnabled, ok := entry["enabled"]; ok && rawEnabled != nil {
			if value, ok := parseRuntimeBool(rawEnabled); ok {
				enabled = value
			}
		}
		notifyTypes, _ := parseRuntimeStringList(entry["notify_types"])
		target := notify.ChannelTarget{
			ChatID:      chatID,
			Name:        strings.TrimSpace(name),
			Enabled:     enabled,
			NotifyTypes: notifyTypes,
		}
		if includePlatform {
			platform, _ := parseRuntimeString(entry["platform"])
			target.Platform = strings.TrimSpace(platform)
		}
		out = append(out, target)
	}
	return out, true
}

// hydrateLegacyPluginCredentials reads existing legacy plugin_state rows (cloud115.cookie,
// quark115.quark_cookie) in memory when not already configured via config.json or environment
// variables, without logging or modifying any secret values.
func hydrateLegacyPluginCredentials(ctx context.Context, mhDB *db.SQLiteDB, cfg *config.Config, logger *logx.Logger) {
	if mhDB == nil || mhDB.Reader == nil || cfg == nil {
		return
	}
	readPluginKey := func(pluginID string, keys ...string) string {
		var rawCfg string
		if err := mhDB.Reader.QueryRowContext(ctx, `SELECT COALESCE(config, '{}') FROM plugin_state WHERE plugin_id = ? LIMIT 1`, pluginID).Scan(&rawCfg); err != nil {
			return ""
		}
		var obj map[string]any
		if err := json.Unmarshal([]byte(rawCfg), &obj); err != nil {
			return ""
		}
		for _, k := range keys {
			if s, ok := obj[k].(string); ok && strings.TrimSpace(s) != "" {
				return strings.TrimSpace(s)
			}
		}
		return ""
	}
	if cfg.Cloud115Cookie == "" {
		if c := readPluginKey("cloud115", "cookie", "cloud115_cookie", "115_cookie"); c != "" {
			if plain := decryptLegacyCredential(c, cfg, logger, "cloud115.cookie"); plain != "" {
				cfg.Cloud115Cookie = plain
				logger.Info("hydrated cloud115 cookie from legacy plugin_state")
			}
		}
	}
	if cfg.QuarkCookie == "" {
		if c := readPluginKey("quark115", "quark_cookie", "cookie"); c != "" {
			if plain := decryptLegacyCredential(c, cfg, logger, "quark115.quark_cookie"); plain != "" {
				cfg.QuarkCookie = plain
				logger.Info("hydrated quark cookie from legacy plugin_state")
			}
		}
	}
}

// resolveLegacySecretKey reads the legacy Python SECRET_KEY from environment/files in order:
// 1. MH_LEGACY_SECRET_KEY
// 2. MH_LEGACY_SECRET_KEY_FILE
// 3. filepath.Join(MH_LEGACY_CONFIG_DIR, ".secret_key")
func resolveLegacySecretKey() string {
	if sk := strings.TrimSpace(os.Getenv("MH_LEGACY_SECRET_KEY")); sk != "" {
		return sk
	}
	if f := strings.TrimSpace(os.Getenv("MH_LEGACY_SECRET_KEY_FILE")); f != "" {
		if b, err := os.ReadFile(f); err == nil {
			if sk := strings.TrimSpace(string(b)); sk != "" {
				return sk
			}
		}
	}
	if dir := strings.TrimSpace(os.Getenv("MH_LEGACY_CONFIG_DIR")); dir != "" {
		if b, err := os.ReadFile(filepath.Join(dir, ".secret_key")); err == nil {
			if sk := strings.TrimSpace(string(b)); sk != "" {
				return sk
			}
		}
	}
	return ""
}

// decryptLegacyCredential unwraps legacy Python ENC2: values. The legacy stack stores plugin secrets
// AES-256-GCM sealed under PBKDF2(SECRET_KEY); that key lives in <legacy config>/.secret_key and is
// exposed to us as MH_LEGACY_SECRET_KEY (or MH_LEGACY_CONFIG_DIR/.secret_key). Go-side enc:v1:
// ciphertexts are skipped here (returning "") so pluginsSvc.HydrateRuntimeCookies decrypts them
// after authSvc derives the plugins-config key. Plaintext values are returned unchanged.
func decryptLegacyCredential(v string, cfg *config.Config, logger *logx.Logger, label string) string {
	v = strings.TrimSpace(v)
	if strings.HasPrefix(v, "enc:v1:") {
		return ""
	}
	if !legacycrypto.IsEncrypted(v) {
		return v
	}
	sk := resolveLegacySecretKey()
	if sk == "" {
		logger.Warn("legacy credential is ENC2 encrypted but MH_LEGACY_SECRET_KEY is not set", "field", label)
		return ""
	}
	pt, err := legacycrypto.Decrypt(v, sk)
	if err != nil {
		logger.Warn("failed to decrypt legacy ENC2 credential", "field", label, "error", err.Error())
		return ""
	}
	return pt
}

type pluginNotifyAdapter struct {
	notifySvc *notify.Service
}

func (a pluginNotifyAdapter) Configured() bool {
	return a.notifySvc != nil && a.notifySvc.HasActiveChannel()
}

func (a pluginNotifyAdapter) DryRun() bool {
	return a.notifySvc != nil && a.notifySvc.IsDryRun()
}

func (a pluginNotifyAdapter) Send(ctx context.Context, msg plugins.NotifyMessage) error {
	if a.notifySvc == nil {
		return nil
	}
	text := strings.TrimSpace(msg.Body)
	if title := strings.TrimSpace(msg.Title); title != "" && !strings.HasPrefix(text, title) {
		if text != "" {
			text = title + "\n" + text
		} else {
			text = title
		}
	}
	return a.notifySvc.SendTransferNotice(ctx, text)
}
