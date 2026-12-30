package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"regexp"
	"strings"
	"syscall"
	"time"

	"mediahub-go/internal/domain/auth"
	"mediahub-go/internal/domain/ingestion"
	"mediahub-go/internal/domain/ptsub"
	"mediahub-go/internal/domain/subscription"
	"mediahub-go/internal/gateway/emby"
	"mediahub-go/internal/gateway/tmdb"
	"mediahub-go/internal/platform/config"
	"mediahub-go/internal/platform/db"
	"mediahub-go/internal/platform/logx"
	"mediahub-go/internal/web"
	"mediahub-go/migrations"
)

const (
	customRSSUpsertMaxBytes   int64 = 1 << 20  // 1 MiB
	customRSSImportMPMaxBytes int64 = 16 << 20 // 16 MiB (aligned with ptsub.maxImportMPStateBytes)
	customRSSUsage                  = "usage: mediahub custom-rss <list|upsert|import-mp|run> [flags]"
)

var (
	reCustomRSSQuerySecret = regexp.MustCompile(`(?i)([?&;](?:passkey|rsskey|authkey|torrent_pass|dlkey|auth|sign|par|dl|key|token|apikey|api_key|secret)(?:=|%3d))([^&;\s"'<>]+)`)
	reCustomRSSJSONSecret  = regexp.MustCompile(`(?i)(["'](?:passkey|rsskey|authkey|torrent_pass|dlkey)["']\s*:\s*["'])([^"'\r\n]+)(["'])`)
	reCustomRSSKVSecret    = regexp.MustCompile(`(?i)\b((?:passkey|rsskey|authkey|torrent_pass|dlkey)\s*[=:]\s*)(\[REDACTED\]|[^\s&;,"'\]\)\}]+)`)
)

// runCustomRSSCommand implements `mediahub custom-rss <list|upsert|import-mp|run> [flags]`
// for zero-plaintext server-side operations over SSH stdin pipes without starting HTTP listeners
// or background schedulers.
func runCustomRSSCommand(args []string) error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	return runCustomRSSCommandWithIO(ctx, args, os.Stdin, os.Stdout, os.Stderr)
}

func runCustomRSSCommandWithIO(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if stdout == nil {
		stdout = os.Stdout
	}
	if stderr == nil {
		stderr = os.Stderr
	}

	if len(args) == 0 {
		return fmt.Errorf("custom-rss: missing subcommand (%s)", customRSSUsage)
	}

	subcmd := strings.ToLower(strings.TrimSpace(args[0]))
	subArgs := args[1:]

	switch subcmd {
	case "list":
		return runCustomRSSList(ctx, subArgs, stdout, stderr)
	case "upsert":
		return runCustomRSSUpsert(ctx, subArgs, stdin, stdout, stderr)
	case "import-mp":
		return runCustomRSSImportMP(ctx, subArgs, stdin, stdout, stderr)
	case "run":
		return runCustomRSSExecute(ctx, subArgs, stdout, stderr)
	default:
		return fmt.Errorf("custom-rss: unknown subcommand %q (%s)", sanitizeCLIErrorText(subcmd), customRSSUsage)
	}
}

func parseCustomRSSFlags(fs *flag.FlagSet, args []string, stderr io.Writer) error {
	fs.SetOutput(io.Discard)
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fs.SetOutput(stderr)
			fs.Usage()
			return err
		}
		return redactCustomRSSCLIError(err)
	}
	return nil
}

func unmarshalCustomRSSJSONObject(raw []byte, dst any) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return errors.New("expected JSON object")
	}
	return json.Unmarshal(trimmed, dst)
}

func runCustomRSSList(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("custom-rss list", flag.ContinueOnError)
	if err := parseCustomRSSFlags(fs, args, stderr); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return errors.New("custom-rss list: unexpected positional arguments (usage: mediahub custom-rss list)")
	}

	ptsubSvc, cleanup, err := initCustomRSSCLIService(ctx, stderr)
	if err != nil {
		return redactCustomRSSCLIError(err)
	}
	defer cleanup()

	views, err := ptsubSvc.ListCustomRSSTaskViews(ctx)
	if err != nil {
		return redactCustomRSSCLIError(err)
	}
	if views == nil {
		views = []ptsub.CustomRSSTaskView{}
	}
	return writeCustomRSSCLIJSON(stdout, views)
}

func runCustomRSSUpsert(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("custom-rss upsert", flag.ContinueOnError)
	id := fs.Int64("id", 0, "existing custom RSS task ID to update (0 to create)")
	filePath := fs.String("file", "", "path to CustomRSSTaskUpsertRequest JSON file, or '-' for stdin")
	if err := parseCustomRSSFlags(fs, args, stderr); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return errors.New("custom-rss upsert: unexpected positional arguments (usage: mediahub custom-rss upsert [--id <int64>] --file <path|->)")
	}
	if *id < 0 {
		return errors.New("custom-rss upsert: --id must be >= 0 (usage: mediahub custom-rss upsert [--id <int64>] --file <path|->)")
	}
	path := strings.TrimSpace(*filePath)
	if path == "" {
		return errors.New("custom-rss upsert: --file is required (usage: mediahub custom-rss upsert [--id <int64>] --file <path|->)")
	}

	raw, err := readCustomRSSPayload(path, stdin, customRSSUpsertMaxBytes)
	if err != nil {
		return fmt.Errorf("custom-rss upsert: %w", redactCustomRSSCLIError(err))
	}

	var req ptsub.CustomRSSTaskUpsertRequest
	if err := unmarshalCustomRSSJSONObject(raw, &req); err != nil {
		return fmt.Errorf("custom-rss upsert: invalid JSON payload: %s", sanitizeCLIErrorText(err.Error()))
	}

	ptsubSvc, cleanup, err := initCustomRSSCLIService(ctx, stderr)
	if err != nil {
		return redactCustomRSSCLIError(err)
	}
	defer cleanup()

	var view *ptsub.CustomRSSTaskView
	if *id == 0 {
		view, err = ptsubSvc.CreateCustomRSSTask(ctx, req)
	} else {
		view, err = ptsubSvc.UpdateCustomRSSTask(ctx, *id, req)
	}
	if err != nil {
		return redactCustomRSSCLIError(err)
	}
	return writeCustomRSSCLIJSON(stdout, view)
}

func runCustomRSSImportMP(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("custom-rss import-mp", flag.ContinueOnError)
	id := fs.Int64("id", 0, "target custom RSS task ID (required, > 0)")
	filePath := fs.String("file", "", "path to MoviePilot plugindata JSON file, or '-' for stdin")
	if err := parseCustomRSSFlags(fs, args, stderr); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return errors.New("custom-rss import-mp: unexpected positional arguments (usage: mediahub custom-rss import-mp --id <int64> --file <path|->)")
	}
	if *id <= 0 {
		return errors.New("custom-rss import-mp: --id (> 0) is required (usage: mediahub custom-rss import-mp --id <int64> --file <path|->)")
	}
	path := strings.TrimSpace(*filePath)
	if path == "" {
		return errors.New("custom-rss import-mp: --file is required (usage: mediahub custom-rss import-mp --id <int64> --file <path|->)")
	}

	raw, err := readCustomRSSPayload(path, stdin, customRSSImportMPMaxBytes)
	if err != nil {
		return fmt.Errorf("custom-rss import-mp: %w", redactCustomRSSCLIError(err))
	}

	var req ptsub.CustomRSSImportMPStateRequest
	if err := unmarshalCustomRSSJSONObject(raw, &req); err != nil {
		return fmt.Errorf("custom-rss import-mp: invalid JSON payload: %s", sanitizeCLIErrorText(err.Error()))
	}

	ptsubSvc, cleanup, err := initCustomRSSCLIService(ctx, stderr)
	if err != nil {
		return redactCustomRSSCLIError(err)
	}
	defer cleanup()

	res, err := ptsubSvc.ImportCustomRSSMPState(ctx, *id, req)
	if err != nil {
		return redactCustomRSSCLIError(err)
	}
	return writeCustomRSSCLIJSON(stdout, res)
}

func runCustomRSSExecute(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("custom-rss run", flag.ContinueOnError)
	id := fs.Int64("id", 0, "target custom RSS task ID (required, > 0)")
	dryRun := fs.Bool("dry-run", true, "execute in dry-run mode without dispatching downloads (default true)")
	timeout := fs.Duration("timeout", 5*time.Minute, "execution timeout")
	if err := parseCustomRSSFlags(fs, args, stderr); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return errors.New("custom-rss run: unexpected positional arguments (usage: mediahub custom-rss run --id <int64> [--dry-run=true] [--timeout 5m])")
	}
	if *id <= 0 {
		return errors.New("custom-rss run: --id (> 0) is required (usage: mediahub custom-rss run --id <int64> [--dry-run=true] [--timeout 5m])")
	}
	if *timeout <= 0 {
		return errors.New("custom-rss run: --timeout must be positive")
	}

	runCtx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()

	ptsubSvc, cleanup, err := initCustomRSSCLIService(runCtx, stderr)
	if err != nil {
		return redactCustomRSSCLIError(err)
	}
	defer cleanup()

	dr := *dryRun
	res, err := ptsubSvc.RunCustomRSSTask(runCtx, *id, ptsub.CustomRSSRunRequest{
		DryRun: &dr,
	})
	if err != nil {
		return redactCustomRSSCLIError(err)
	}
	return writeCustomRSSCLIJSON(stdout, res)
}

// initCustomRSSCLIService wires the minimal database and domain services required for custom RSS CLI
// operations, matching main.go's config/encryption/adapter wiring while sending all logs to stderr
// and never starting HTTP servers, Telegram pollers, or background schedulers.
func initCustomRSSCLIService(ctx context.Context, stderr io.Writer) (*ptsub.Service, func(), error) {
	cfg, err := config.Load()
	if err != nil {
		return nil, nil, fmt.Errorf("load config: %w", err)
	}

	logWriter := stderr
	if logWriter == nil {
		logWriter = os.Stderr
	}
	logger := logx.New(logx.Options{
		Level:            cfg.LogLevel,
		Format:           cfg.LogFormat,
		Writer:           logWriter,
		RateLimitWindow:  60 * time.Second,
		RateLimitBurst:   3,
		RateLimitMaxKeys: 1024,
	})

	dbMgr, err := db.Open(ctx, db.Options{
		DataDir:             cfg.DataDir,
		MediaHubDBPath:      cfg.MediaHubDBPath(),
		TelemetryDBPath:     cfg.TelemetryDBPath(),
		MediaHubMigrations:  migrations.MediaHubFS(),
		TelemetryMigrations: migrations.TelemetryFS(),
	})
	if err != nil {
		return nil, nil, fmt.Errorf("open dual sqlite databases: %w", err)
	}

	cleanup := func() {
		if cErr := dbMgr.Close(); cErr != nil {
			logger.Error("close databases failed", "error", cErr.Error())
		}
	}

	if strings.TrimSpace(cfg.EmbyLinkStyle) == "" && dbMgr != nil && dbMgr.MediaHub != nil && dbMgr.MediaHub.Reader != nil {
		if st := web.StoredMediaServerType(ctx, dbMgr.MediaHub.Reader); st == "fbz" {
			cfg.EmbyLinkStyle = "fbz"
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
		cleanup()
		return nil, nil, fmt.Errorf("init emby client: %w", err)
	}

	mediaLinkBase := strings.TrimSpace(os.Getenv("EP_EMBY_LINK_BASE"))
	if mediaLinkBase == "" {
		mediaLinkBase = strings.TrimSpace(cfg.EmbyPublicURL)
	}
	if mediaLinkBase == "" {
		mediaLinkBase = strings.TrimSpace(cfg.EmbyHost)
	}
	mediaLinkBase = web.NormalizeEmbyLinkBase(mediaLinkBase)
	mediaLinkStyle := web.ResolveEmbyLinkStyle(cfg.EmbyLinkStyle, "", "")
	if mediaLinkStyle != web.EmbyLinkStyleFBZ && strings.Contains(strings.ToLower(mediaLinkBase), "fbz") {
		mediaLinkStyle = web.EmbyLinkStyleFBZ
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

	// authSvc is constructed solely to derive deterministic encryption keys matching the main server;
	// never touch api_tokens or sessions rows from this CLI path.
	authSvc, err := auth.NewService(ctx, auth.ServiceConfig{
		DB:        dbMgr.MediaHub,
		JWTSecret: cfg.JWTSecret,
		Logger:    logger,
	})
	if err != nil {
		cleanup()
		return nil, nil, fmt.Errorf("init auth service: %w", err)
	}

	embyCommunityChecker := web.NewEmbyCommunityAdapter(embyClient, mediaLinkBase)
	embyCommunityChecker.SetLinkStyle(mediaLinkStyle)

	stage2DryRun := cfg.Stage2DryRun || cfg.NotifyDryRun
	ingestionSecretKey := authSvc.DeriveKey("ingestion-transfer-settings")
	ingestionSvc := ingestion.NewService(
		ingestion.WithDB(dbMgr.MediaHub.Reader, dbMgr.MediaHub.Writer),
		ingestion.WithTelemetryDB(dbMgr.Telemetry.Reader, dbMgr.Telemetry.Writer),
		ingestion.WithSecretKey(ingestionSecretKey),
		ingestion.WithLegacySecretKey(resolveLegacySecretKey()),
		ingestion.WithDownloader(web.NewDownloaderAdapter(stage2DryRun)),
		ingestion.WithTransferTester(web.NewTransferTesterAdapter()),
		ingestion.WithDryRun(stage2DryRun),
		ingestion.WithLogger(logger),
	)
	if err := ingestionSvc.EnsureSchema(ctx); err != nil {
		cleanup()
		return nil, nil, fmt.Errorf("ensure ingestion schema: %w", err)
	}

	subscriptionSvc := subscription.NewService(
		subscription.WithDB(dbMgr.MediaHub.Reader, dbMgr.MediaHub.Writer),
		subscription.WithLibraryChecker(web.NewSubscriptionLibraryAdapter(embyCommunityChecker)),
		subscription.WithTMDBResolver(web.NewSubscriptionTMDBAdapter(tmdbClient)),
		subscription.WithFBZRankingsClient(web.NewSubscriptionFBZRankingsAdapter(embyClient)),
		subscription.WithLogger(logger),
	)
	if err := subscriptionSvc.EnsureSchema(ctx); err != nil {
		cleanup()
		return nil, nil, fmt.Errorf("ensure subscription schema: %w", err)
	}

	ptsubSecretKey := authSvc.DeriveKey("ptsub-site-credentials")
	ptsubSvc := ptsub.NewService(
		ptsub.WithDB(dbMgr.MediaHub.Reader, dbMgr.MediaHub.Writer, ptsubSecretKey),
		ptsub.WithSubscriptionService(subscriptionSvc),
		ptsub.WithLibraryChecker(web.NewSubscriptionLibraryAdapter(embyCommunityChecker)),
		ptsub.WithMediaRecognizer(web.NewPTMediaRecognizerAdapter(tmdbClient)),
		ptsub.WithLibraryBaselineInspector(web.NewPTLibraryBaselineAdapter(embyClient)),
		ptsub.WithDownloadClientProvider(web.NewPTDownloadClientAdapter(ingestionSvc)),
		ptsub.WithProxyURL(cfg.ProxyURL),
		ptsub.WithLogger(logger),
	)
	if err := ptsubSvc.EnsureSchema(ctx); err != nil {
		cleanup()
		return nil, nil, fmt.Errorf("ensure ptsub schema: %w", err)
	}

	return ptsubSvc, cleanup, nil
}

func readCustomRSSPayload(filePath string, stdin io.Reader, maxBytes int64) ([]byte, error) {
	var r io.Reader
	if filePath == "-" {
		if stdin == nil {
			return nil, errors.New("stdin reader is nil")
		}
		r = stdin
	} else {
		f, err := os.Open(filePath)
		if err != nil {
			return nil, fmt.Errorf("open input file %q: %w", filePath, err)
		}
		defer f.Close()
		r = f
	}

	data, err := io.ReadAll(io.LimitReader(r, maxBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read payload: %w", err)
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("payload exceeds %d bytes limit", maxBytes)
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return nil, errors.New("empty JSON payload")
	}
	return data, nil
}

func writeCustomRSSCLIJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func sanitizeCLIErrorText(msg string) string {
	out := logx.RedactInlineSecrets(msg)
	out = reCustomRSSQuerySecret.ReplaceAllString(out, "${1}"+logx.RedactedValue)
	out = reCustomRSSJSONSecret.ReplaceAllString(out, "${1}"+logx.RedactedValue+"${3}")
	out = reCustomRSSKVSecret.ReplaceAllString(out, "${1}"+logx.RedactedValue)
	return out
}

func redactCustomRSSCLIError(err error) error {
	if err == nil {
		return nil
	}
	return errors.New(sanitizeCLIErrorText(err.Error()))
}
