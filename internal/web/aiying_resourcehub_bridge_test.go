package web

import (
	"context"
	"encoding/base64"
	"errors"
	"net"
	"path/filepath"
	"strings"
	"testing"

	"mediahub-go/internal/domain/plugins"
	"mediahub-go/internal/domain/resourcehub"
	"mediahub-go/internal/domain/resources"
	"mediahub-go/internal/gateway/aiying"
	"mediahub-go/internal/platform/db"
	"mediahub-go/migrations"
)

type stubAiyingConversation struct {
	text string
	err  error
}

func (s stubAiyingConversation) Send(context.Context, string) (int32, error) { return 1, nil }
func (s stubAiyingConversation) Next(context.Context, int32, *aiying.Message) (aiying.Message, error) {
	if s.err != nil {
		return aiying.Message{}, s.err
	}
	return aiying.Message{ID: 2, Text: s.text}, nil
}
func (s stubAiyingConversation) Click(context.Context, aiying.Message, aiying.Button) error { return nil }
func (s stubAiyingConversation) Close()                                                     {}

func makeTestTelethonSession() string {
	raw := append([]byte{2}, net.ParseIP("192.0.2.1").To4()...)
	raw = append(raw, 1, 187)
	raw = append(raw, []byte(strings.Repeat("k", 256))...)
	return "1" + base64.RawURLEncoding.EncodeToString(raw)
}

func TestResourceHubAiyingBridgeEndToEnd(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	mgr, err := db.Open(ctx, db.Options{
		MediaHubDBPath:      filepath.Join(dir, "mediahub.db"),
		TelemetryDBPath:     filepath.Join(dir, "telemetry.db"),
		MediaHubMigrations:  migrations.MediaHubFS(),
		TelemetryMigrations: migrations.TelemetryFS(),
	})
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer mgr.Close()

	conv := stubAiyingConversation{
		text: "沙丘2 2160p HDR 24.5 GB https://115.com/s/swaydune01?password=8899\n" +
			"沙丘2 1080p 8.2 GB ed2k://|file|Dune.Part.Two.2024.1080p.mkv|8804682956|0123456789ABCDEF0123456789ABCDEF|/",
	}
	pluginsSvc := plugins.NewService(
		plugins.WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		plugins.WithSecretKey([]byte("aiying-bridge-test-secret-key-32")),
		plugins.WithDryRun(false),
		plugins.WithAiyingConversation(func(context.Context, aiying.Config) (aiying.Conversation, error) {
			return conv, nil
		}),
	)
	defer pluginsSvc.CloseAiying()
	if err := pluginsSvc.EnsureSchema(ctx); err != nil {
		t.Fatalf("pluginsSvc.EnsureSchema: %v", err)
	}

	bridge := NewResourceHubAiyingBridge(pluginsSvc)
	rhSvc := resourcehub.NewService(
		resourcehub.WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer, []byte("web-aiying-bridge-key")),
		resourcehub.WithAiyingBridge(bridge),
	)
	if err := rhSvc.EnsureSchema(ctx); err != nil {
		t.Fatalf("rhSvc.EnsureSchema: %v", err)
	}

	// 1. Startup reconcile: plugin_state('aiying') is disabled by default -> tightens subscription_legacy_sources to disabled.
	ayDef, err := pluginsSvc.GetPlugin(ctx, "aiying")
	if err != nil || ayDef.Enabled {
		t.Fatalf("expected aiying disabled by default, got def=%+v err=%v", ayDef, err)
	}
	if err := rhSvc.ReconcileAiyingEnabled(ctx, ayDef.Enabled); err != nil {
		t.Fatalf("ReconcileAiyingEnabled: %v", err)
	}
	sources, err := rhSvc.ListSources(ctx)
	if err != nil {
		t.Fatalf("ListSources: %v", err)
	}
	for _, s := range sources {
		if s.Key == "aiying" && s.Enabled {
			t.Fatalf("expected aiying disabled in sources after startup reconcile, got %+v", s)
		}
	}

	// 2. Ping returns disabled when plugin is disabled.
	pingDisabled, err := rhSvc.PingProvider(ctx, "aiying")
	if err != nil || pingDisabled.OK || pingDisabled.Status != "disabled" {
		t.Fatalf("PingProvider(disabled) unexpected: %+v err=%v", pingDisabled, err)
	}

	// 3. Enable without credentials -> auth_required.
	if err := bridge.SyncEnabled(ctx, true); err != nil {
		t.Fatalf("SyncEnabled(true): %v", err)
	}
	pingNoCreds, err := rhSvc.PingProvider(ctx, "aiying")
	if err != nil || pingNoCreds.OK || pingNoCreds.Status != "auth_required" {
		t.Fatalf("PingProvider(no creds) unexpected: %+v err=%v", pingNoCreds, err)
	}

	// 4. Configure credentials -> Ping returns ok.
	if _, err := pluginsSvc.SavePluginConfig(ctx, "aiying", map[string]any{
		"enabled":        true,
		"api_id":         42,
		"api_hash":       "test-api-hash-secret",
		"session_string": makeTestTelethonSession(),
	}, "admin"); err != nil {
		t.Fatalf("SavePluginConfig(aiying): %v", err)
	}
	pingOK, err := rhSvc.PingProvider(ctx, "aiying")
	if err != nil || !pingOK.OK || pingOK.Status != "ok" {
		t.Fatalf("PingProvider(ok) unexpected: %+v err=%v", pingOK, err)
	}

	// 5. Search maps both 115 share (with real URL & passcode) and ed2k candidates + writes snapshot.
	searchRes, err := rhSvc.Search(ctx, resourcehub.SearchQuery{
		Keyword:      "沙丘2",
		Providers:    []string{"aiying"},
		SaveSnapshot: true,
	})
	if err != nil {
		t.Fatalf("Search(aiying): %v", err)
	}
	if searchRes.Total != 2 || searchRes.SnapshotID <= 0 {
		t.Fatalf("expected 2 candidates + snapshot, got total=%d snap=%d statuses=%+v", searchRes.Total, searchRes.SnapshotID, searchRes.ProviderStatuses)
	}
	found115 := false
	foundED2K := false
	for _, c := range searchRes.Candidates {
		if c.Provider != "aiying" || !strings.HasPrefix(c.ID, "aiying:") {
			t.Fatalf("unexpected provider/id: %+v", c)
		}
		if c.UnlockMeta == nil || c.UnlockMeta["slug"] != c.ID {
			t.Fatalf("missing unlock_meta slug: %+v", c)
		}
		switch c.LinkType {
		case "115":
			found115 = true
			if !c.Transferable || !strings.Contains(c.ShareURL, "115.com/s/swaydune01") || c.Passcode != "8899" || c.SizeGB < 24 {
				t.Fatalf("unexpected 115 candidate: %+v", c)
			}
		case "ed2k":
			foundED2K = true
			if !c.Transferable || !strings.HasPrefix(c.ED2K, "ed2k://") || c.SizeGB < 8 {
				t.Fatalf("unexpected ed2k candidate: %+v", c)
			}
		default:
			t.Fatalf("unexpected link type %q: %+v", c.LinkType, c)
		}
	}
	if !found115 || !foundED2K {
		t.Fatalf("expected both 115 and ed2k candidates, got %+v", searchRes.Candidates)
	}
}

func TestResourceHubAiyingBridgeErrorMappings(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name           string
		enabled        bool
		conv           stubAiyingConversation
		wantErr        bool
		wantAuthErr    bool
		wantEmptyMsg   string
		wantErrContain string
	}{
		{
			name:           "disabled",
			enabled:        false,
			wantErr:        true,
			wantErrContain: "停用",
		},
		{
			name:        "unauthorized",
			enabled:     true,
			conv:        stubAiyingConversation{err: resources.Unauthorized},
			wantErr:     true,
			wantAuthErr: true,
		},
		{
			name:         "no_match",
			enabled:      true,
			conv:         stubAiyingConversation{text: "没有找到相关资源"},
			wantErr:      false,
			wantEmptyMsg: "未找到匹配资源",
		},
		{
			name:           "rate_limited",
			enabled:        true,
			conv:           stubAiyingConversation{text: "搜索太频繁，请 12 秒后再试"},
			wantErr:        true,
			wantErrContain: "限流",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			mgr, err := db.Open(ctx, db.Options{
				MediaHubDBPath:      filepath.Join(dir, "mediahub.db"),
				TelemetryDBPath:     filepath.Join(dir, "telemetry.db"),
				MediaHubMigrations:  migrations.MediaHubFS(),
				TelemetryMigrations: migrations.TelemetryFS(),
			})
			if err != nil {
				t.Fatalf("db.Open: %v", err)
			}
			defer mgr.Close()

			svc := plugins.NewService(
				plugins.WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
				plugins.WithSecretKey([]byte("aiying-err-map-secret-key-32byte")),
				plugins.WithAiyingConversation(func(context.Context, aiying.Config) (aiying.Conversation, error) {
					return tc.conv, nil
				}),
			)
			defer svc.CloseAiying()
			if err := svc.EnsureSchema(ctx); err != nil {
				t.Fatalf("EnsureSchema: %v", err)
			}
			if _, err := svc.SavePluginConfig(ctx, "aiying", map[string]any{
				"enabled":        tc.enabled,
				"api_id":         42,
				"api_hash":       "hash-fixture",
				"session_string": makeTestTelethonSession(),
			}, "admin"); err != nil {
				t.Fatalf("SavePluginConfig: %v", err)
			}

			bridge := NewResourceHubAiyingBridge(svc)
			cands, msg, err := bridge.Search(ctx, resourcehub.SearchQuery{Keyword: "测试片名"})
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error, got cands=%+v msg=%q", cands, msg)
				}
				if tc.wantAuthErr && !errors.Is(err, resourcehub.ErrAuthRequired) {
					t.Fatalf("expected ErrAuthRequired, got %v", err)
				}
				if tc.wantErrContain != "" && !strings.Contains(err.Error(), tc.wantErrContain) {
					t.Fatalf("expected error containing %q, got %v", tc.wantErrContain, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected err: %v", err)
			}
			if len(cands) != 0 || msg != tc.wantEmptyMsg {
				t.Fatalf("expected empty candidates with msg=%q, got len=%d msg=%q", tc.wantEmptyMsg, len(cands), msg)
			}
		})
	}
}
