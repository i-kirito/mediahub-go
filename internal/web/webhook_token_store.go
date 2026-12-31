package web

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"unicode"
)

var (
	// ErrWebhookTokenEnvLocked indicates webhook_token is controlled by EP_WEBHOOK_TOKEN and read-only in UI.
	ErrWebhookTokenEnvLocked = errors.New("webhook token is locked by EP_WEBHOOK_TOKEN environment variable")
	// ErrInvalidWebhookToken indicates webhook_token failed format validation.
	ErrInvalidWebhookToken = errors.New("webhook token must be 8-256 characters without whitespace or control characters")
	// ErrWebhookConfigPathMissing indicates config.json path is not configured for persistence.
	ErrWebhookConfigPathMissing = errors.New("webhook token config path is not configured")
)

// WebhookTokenStore manages runtime hot-reload and atomic config.json persistence for webhook_token.
type WebhookTokenStore struct {
	mu         sync.RWMutex
	token      string
	configPath string
	envLocked  bool
}

// NewWebhookTokenStore creates a thread-safe WebhookTokenStore initialized with the startup token.
func NewWebhookTokenStore(initialToken, configPath string, envLocked bool) *WebhookTokenStore {
	return &WebhookTokenStore{
		token:      strings.TrimSpace(initialToken),
		configPath: strings.TrimSpace(configPath),
		envLocked:  envLocked,
	}
}

// Get returns the current active webhook_token in a concurrency-safe manner.
func (s *WebhookTokenStore) Get() string {
	if s == nil {
		return ""
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.token
}

// EnvLocked reports whether webhook_token is locked by EP_WEBHOOK_TOKEN.
func (s *WebhookTokenStore) EnvLocked() bool {
	if s == nil {
		return false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.envLocked
}

// ValidateWebhookToken validates that a webhook token (after TrimSpace) has length 8..256
// and contains no whitespace or ASCII control characters (< 0x20 or 0x7f).
func ValidateWebhookToken(token string) error {
	trimmed := strings.TrimSpace(token)
	if len(trimmed) < 8 || len(trimmed) > 256 {
		return fmt.Errorf("%w: length must be between 8 and 256 characters", ErrInvalidWebhookToken)
	}
	for _, r := range trimmed {
		if unicode.IsSpace(r) || r < 0x20 || r == 0x7f {
			return fmt.Errorf("%w: whitespace and control characters are forbidden", ErrInvalidWebhookToken)
		}
	}
	return nil
}

// Update validates newToken, atomically persists it into config.json (0600) while preserving
// all other fields, and updates the in-memory token only after disk persistence succeeds.
func (s *WebhookTokenStore) Update(newToken string) error {
	if s == nil {
		return ErrWebhookConfigPathMissing
	}
	if s.EnvLocked() {
		return ErrWebhookTokenEnvLocked
	}
	trimmed := strings.TrimSpace(newToken)
	if err := ValidateWebhookToken(trimmed); err != nil {
		return err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if s.envLocked {
		return ErrWebhookTokenEnvLocked
	}
	if s.configPath == "" {
		return ErrWebhookConfigPathMissing
	}

	obj := make(map[string]any)
	raw, err := os.ReadFile(s.configPath)
	if err != nil {
		if !os.IsNotExist(err) {
			return fmt.Errorf("read config file: %w", err)
		}
	} else if len(bytes.TrimSpace(raw)) > 0 {
		var parsed map[string]any
		if err := json.Unmarshal(raw, &parsed); err != nil || parsed == nil {
			return errors.New("config file must contain a valid JSON object")
		}
		obj = parsed
	}

	obj["webhook_token"] = trimmed

	encoded, err := json.MarshalIndent(obj, "", "  ")
	if err != nil {
		return fmt.Errorf("encode config JSON: %w", err)
	}
	encoded = append(encoded, '\n')

	dir := filepath.Dir(s.configPath)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return fmt.Errorf("create config directory: %w", err)
	}

	tmpFile, err := os.CreateTemp(dir, ".config-*.json.tmp")
	if err != nil {
		return fmt.Errorf("create temporary config file: %w", err)
	}
	tmpPath := tmpFile.Name()
	cleanupTmp := func() {
		_ = tmpFile.Close()
		_ = os.Remove(tmpPath)
	}

	if err := tmpFile.Chmod(0o600); err != nil {
		cleanupTmp()
		return fmt.Errorf("set config file permissions: %w", err)
	}
	if _, err := tmpFile.Write(encoded); err != nil {
		cleanupTmp()
		return fmt.Errorf("write temporary config file: %w", err)
	}
	if err := tmpFile.Sync(); err != nil {
		cleanupTmp()
		return fmt.Errorf("sync temporary config file: %w", err)
	}
	if err := tmpFile.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("close temporary config file: %w", err)
	}
	if err := os.Rename(tmpPath, s.configPath); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("replace config file: %w", err)
	}

	s.token = trimmed
	return nil
}
