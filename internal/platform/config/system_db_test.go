package config

import (
	"path/filepath"
	"testing"
)

func TestMediaHubDBPathHonorsEPSystemDB(t *testing.T) {
	tmp := t.TempDir()
	customDB := filepath.Join(tmp, "custom", "legacy-mediahub.db")

	cfg, err := LoadWithLookup(func(k string) (string, bool) {
		switch k {
		case "MH_DATA_DIR":
			return filepath.Join(tmp, "data"), true
		case "MH_CONFIG_DIR":
			return filepath.Join(tmp, "config"), true
		case "EP_SYSTEM_DB":
			return customDB, true
		default:
			return "", false
		}
	})
	if err != nil {
		t.Fatalf("LoadWithLookup: %v", err)
	}
	if got := cfg.MediaHubDBPath(); got != customDB {
		t.Fatalf("expected MediaHubDBPath()=%q when EP_SYSTEM_DB is set, got %q", customDB, got)
	}

	cfgDefault, err := LoadWithLookup(func(k string) (string, bool) {
		switch k {
		case "MH_DATA_DIR":
			return filepath.Join(tmp, "data"), true
		case "MH_CONFIG_DIR":
			return filepath.Join(tmp, "config"), true
		default:
			return "", false
		}
	})
	if err != nil {
		t.Fatalf("LoadWithLookup default: %v", err)
	}
	wantDefault := filepath.Join(tmp, "data", "mediahub.db")
	if got := cfgDefault.MediaHubDBPath(); got != wantDefault {
		t.Fatalf("expected default MediaHubDBPath()=%q, got %q", wantDefault, got)
	}
}
