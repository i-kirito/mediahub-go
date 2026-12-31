package emby

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

const (
	defaultFBZBridgeTimeout      = 5 * time.Second
	defaultFBZBridgeMaxBodyBytes = 4 << 20 // 4 MiB
)

// FBZUser115BindingRecord mirrors one read-only, zero-secret row returned by
// nono-fbz-bridge GET /users/cloud115-bindings.
type FBZUser115BindingRecord struct {
	UserID               string `json:"user_id"`
	Username             string `json:"username"`
	DisplayName          string `json:"display_name,omitempty"`
	IsDisabled           bool   `json:"is_disabled"`
	HasPreferred         bool   `json:"has_preferred"`
	PreferredAccountID   string `json:"preferred_account_id,omitempty"`
	PreferredAccountName string `json:"preferred_account_name,omitempty"`
	PreferredStatus      string `json:"preferred_status,omitempty"`
	PreferredCloudUserID string `json:"preferred_cloud_user_id,omitempty"`
	HasPersonal          bool   `json:"has_personal"`
	PersonalAccountID    string `json:"personal_account_id,omitempty"`
	PersonalAccountName  string `json:"personal_account_name,omitempty"`
	PersonalStatus       string `json:"personal_status,omitempty"`
	PersonalCloudUserID  string `json:"personal_cloud_user_id,omitempty"`
	PersonalAuthMode     string `json:"personal_auth_mode,omitempty"`
	PersonalUpdatedAt    string `json:"personal_updated_at,omitempty"`
}

// FBZBridgeClient queries the read-only nono-fbz-bridge sidecar for authoritative
// FBZ personal + assigned 115 binding statuses without exposing any credentials.
type FBZBridgeClient struct {
	baseURL    string
	token      string
	httpClient *http.Client
}

// NewFBZBridgeClient constructs a read-only FBZBridgeClient.
// It always enforces a finite timeout (default 5s) and disables HTTP redirects so
// Bearer tokens can never be forwarded to another origin.
func NewFBZBridgeClient(baseURL, token string, httpClient *http.Client) *FBZBridgeClient {
	var hc http.Client
	if httpClient != nil {
		hc = *httpClient
	}
	if hc.Timeout <= 0 {
		hc.Timeout = defaultFBZBridgeTimeout
	}
	hc.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	return &FBZBridgeClient{
		baseURL:    strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		token:      strings.TrimSpace(token),
		httpClient: &hc,
	}
}

// Configured reports whether a bridge base URL has been configured.
func (c *FBZBridgeClient) Configured() bool {
	return c != nil && c.baseURL != ""
}

// ListUser115Bindings fetches GET <baseURL>/users/cloud115-bindings and decodes
// either a raw JSON array, {"items":[...]}, or {"data":[...]}.
func (c *FBZBridgeClient) ListUser115Bindings(ctx context.Context) ([]FBZUser115BindingRecord, error) {
	if !c.Configured() {
		return nil, nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/users/cloud115-bindings", nil)
	if err != nil {
		return nil, errors.New("emby: build fbz bridge request failed")
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", defaultClientName+"/"+defaultClientVersion)
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, errors.New("emby: fbz bridge request failed")
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, defaultFBZBridgeMaxBodyBytes+1))
	if err != nil {
		return nil, errors.New("emby: read fbz bridge response failed")
	}
	if len(body) > defaultFBZBridgeMaxBodyBytes {
		return nil, errors.New("emby: fbz bridge response body too large")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("emby: fbz bridge returned status %d", resp.StatusCode)
	}

	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		return []FBZUser115BindingRecord{}, nil
	}

	var list []FBZUser115BindingRecord
	if err := json.Unmarshal(trimmed, &list); err == nil {
		if list == nil {
			return []FBZUser115BindingRecord{}, nil
		}
		return list, nil
	}

	var env struct {
		Items []FBZUser115BindingRecord `json:"items"`
		Data  []FBZUser115BindingRecord `json:"data"`
	}
	if err := json.Unmarshal(trimmed, &env); err != nil {
		return nil, errors.New("emby: decode fbz bridge response failed")
	}
	if env.Items != nil {
		return env.Items, nil
	}
	if env.Data != nil {
		return env.Data, nil
	}
	return []FBZUser115BindingRecord{}, nil
}
