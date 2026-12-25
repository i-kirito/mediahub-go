package main

import (
	"context"
	"io"
	"testing"

	"mediahub-go/internal/domain/notify"
	"mediahub-go/internal/gateway/telegram"
	"mediahub-go/internal/platform/config"
	"mediahub-go/internal/platform/logx"
)

func TestDecryptLegacyCredentialSkipsEncV1(t *testing.T) {
	logger := logx.New(logx.Options{Writer: io.Discard})
	cfg := &config.Config{}

	if got := decryptLegacyCredential("enc:v1:synthetic-ciphertext-payload", cfg, logger, "cloud115.cookie"); got != "" {
		t.Fatalf("expected enc:v1: ciphertext to be skipped as empty string, got %q", got)
	}
	if got := decryptLegacyCredential("  enc:v1:another-synthetic-value  ", cfg, logger, "quark115.quark_cookie"); got != "" {
		t.Fatalf("expected padded enc:v1: ciphertext to be skipped, got %q", got)
	}
	if got := decryptLegacyCredential("UID=synthetic_legacy_plain", cfg, logger, "cloud115.cookie"); got != "UID=synthetic_legacy_plain" {
		t.Fatalf("expected plaintext credential unchanged, got %q", got)
	}
}

func TestPluginNotifyAdapterConfiguredAndDryRun(t *testing.T) {
	// 1. No channels configured -> Configured() must be false.
	noChannelSvc := notify.NewEngine(notify.Config{DryRun: false}, notify.Dependencies{})
	t.Cleanup(func() { _ = noChannelSvc.Close(context.Background()) })
	noChanAdapter := pluginNotifyAdapter{notifySvc: noChannelSvc}
	if noChanAdapter.Configured() {
		t.Fatalf("expected pluginNotifyAdapter.Configured() == false when no channels are configured")
	}
	if noChanAdapter.DryRun() {
		t.Fatalf("expected pluginNotifyAdapter.DryRun() == false when NotifyDryRun is false")
	}

	// 2. Telegram configured + global notifications disabled -> Configured() must be false.
	disabled := false
	tgClient := telegram.NewClient("synthetic-bot-token", "123456")
	disabledSvc := notify.NewEngine(notify.Config{
		DryRun:       false,
		EnableNotify: &disabled,
	}, notify.Dependencies{Telegram: tgClient})
	t.Cleanup(func() { _ = disabledSvc.Close(context.Background()) })
	if (pluginNotifyAdapter{notifySvc: disabledSvc}).Configured() {
		t.Fatalf("expected pluginNotifyAdapter.Configured() == false when global EnableNotify is false")
	}

	// 3. Telegram configured + enabled + DryRun=true -> Configured() == true and DryRun() == true.
	enabled := true
	dryRunSvc := notify.NewEngine(notify.Config{
		DryRun:       true,
		EnableNotify: &enabled,
	}, notify.Dependencies{Telegram: tgClient})
	t.Cleanup(func() { _ = dryRunSvc.Close(context.Background()) })
	dryAdapter := pluginNotifyAdapter{notifySvc: dryRunSvc}
	if !dryAdapter.Configured() {
		t.Fatalf("expected pluginNotifyAdapter.Configured() == true when Telegram is configured and enabled")
	}
	if !dryAdapter.DryRun() {
		t.Fatalf("expected pluginNotifyAdapter.DryRun() == true when notify.Config.DryRun is true")
	}
}
