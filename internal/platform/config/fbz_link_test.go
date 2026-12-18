package config

import "testing"

// TestLoadFBZLinkStyleAndLegacyUsersDBEnv verifies the two round-4 environment
// knobs: EP_EMBY_LINK_STYLE (media-server link style) and
// EP_LEGACY_EMBY_USERS_DB (legacy Emby users.db bridge for pre-FBZ playback
// user IDs).
func TestLoadFBZLinkStyleAndLegacyUsersDBEnv(t *testing.T) {
	env := map[string]string{
		"EP_EMBY_LINK_STYLE":      "fbz",
		"EP_LEGACY_EMBY_USERS_DB": "/emby-data/users.db",
	}
	cfg, err := LoadWithLookup(func(k string) (string, bool) {
		v, ok := env[k]
		return v, ok
	})
	if err != nil {
		t.Fatalf("LoadWithLookup: %v", err)
	}
	if cfg.EmbyLinkStyle != "fbz" {
		t.Fatalf("EmbyLinkStyle = %q, want fbz", cfg.EmbyLinkStyle)
	}
	if cfg.LegacyEmbyUsersDB != "/emby-data/users.db" {
		t.Fatalf("LegacyEmbyUsersDB = %q", cfg.LegacyEmbyUsersDB)
	}

	// Unset → empty (auto-detect / Emby default downstream).
	cfg2, err := LoadWithLookup(func(string) (string, bool) { return "", false })
	if err != nil {
		t.Fatalf("LoadWithLookup(empty): %v", err)
	}
	if cfg2.EmbyLinkStyle != "" || cfg2.LegacyEmbyUsersDB != "" {
		t.Fatalf("unset knobs must be empty, got %q / %q", cfg2.EmbyLinkStyle, cfg2.LegacyEmbyUsersDB)
	}
}
