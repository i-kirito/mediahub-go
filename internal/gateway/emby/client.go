package emby

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"mediahub-go/internal/platform/logx"
)

const (
	DefaultTimeout              = 10 * time.Second
	DefaultPlaybackFailCacheTTL = 5 * time.Minute
	DefaultPlaybackFailCacheMax = 2048
	DefaultItemTypeCacheMax     = 4096
	defaultMaxResponseBodyBytes = 16 << 20 // 16 MiB
	defaultMaxErrorBodyBytes    = 4096
	defaultClientName           = "MediaHub-Go"
	defaultDeviceName           = "MediaHub-Server"
	defaultDeviceID             = "mediahub-go-server"
	defaultClientVersion        = "2.1.0"
	ephemeralCleanupTimeout     = 3 * time.Second

	// DefaultQueryPageSize is the default page size for paginated GET /Items scans.
	DefaultQueryPageSize = 500
	// MinQueryPageSize is the lower bound for adaptive page-size shrinking when a
	// single Emby response exceeds defaultMaxResponseBodyBytes.
	MinQueryPageSize = 25
	// MaxQueryPages is the hard safety guard on page fetches in ForEachItemPage.
	// Sized so even an 80k-100k library that shrinks to MinQueryPageSize (25)
	// can complete without tripping the loop guard prematurely.
	MaxQueryPages = 4000
)

var (
	// ErrNotConfigured is returned when Emby host or API key is missing.
	ErrNotConfigured = errors.New("emby: client not configured")
	// ErrInvalidArgument indicates a missing required identifier such as itemID or username.
	ErrInvalidArgument = errors.New("emby: invalid argument")
	// ErrPlaybackInfoCached wraps a cached PlaybackInfo failure so callers know Emby was not re-queried.
	ErrPlaybackInfoCached = errors.New("emby: playback info failure cached")
	// ErrClientBlocked indicates the media server rejected the request through its
	// client-admission rules (e.g. FBZ 403 CLIENT_BLOCKED).
	ErrClientBlocked = errors.New("emby: client blocked by media server")
	// ErrResponseBodyTooLarge is returned when a single HTTP response exceeds the
	// client's per-response body cap.
	ErrResponseBodyTooLarge = errors.New("emby: response body too large")
)

type itemTypeContextKey struct{}

// WithItemType attaches a known Emby item Type (e.g., "Series", "Season", "Episode", "Movie")
// to ctx so GetPlaybackInfo can skip non-playable container items without hitting Emby.
func WithItemType(ctx context.Context, itemType string) context.Context {
	return context.WithValue(ctx, itemTypeContextKey{}, strings.TrimSpace(itemType))
}

func itemTypeFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	v, _ := ctx.Value(itemTypeContextKey{}).(string)
	return strings.TrimSpace(v)
}

// IsNonPlayableContainerType reports whether an Emby item type is a container
// (Series, Season, BoxSet, CollectionFolder, Folder, etc.) that cannot be passed
// to /Items/{id}/PlaybackInfo without triggering Emby HTTP 500 floods.
func IsNonPlayableContainerType(itemType string) bool {
	switch strings.ToLower(strings.TrimSpace(itemType)) {
	case "series", "season", "boxset", "collectionfolder", "folder", "person", "genre", "studio", "playlist":
		return true
	default:
		return false
	}
}

// ItemQueryOptions filters Emby GET /Items queries.
type ItemQueryOptions struct {
	IDs                    []string
	ParentID               string
	SeriesID               string
	IncludeTypes           []string
	Recursive              bool
	StartIndex             int
	Limit                  int
	EnableTotalRecordCount bool
	SearchTerm             string
	AnyProviderIdEquals    string
	MinPremiereDate        string
	MaxPremiereDate        string
	Fields                 string
	SortBy                 string
	SortOrder              string
}

// ItemQueryPage represents a single page returned by Emby GET /Items.
type ItemQueryPage struct {
	Items            []MediaItem `json:"Items"`
	TotalRecordCount int         `json:"TotalRecordCount"`
	StartIndex       int         `json:"StartIndex"`
}

// Client defines the unified Emby Media Server gateway interface.
type Client interface {
	BaseURL() string
	Configured() bool
	Ping(ctx context.Context) error
	GetSystemInfo(ctx context.Context) (*SystemInfo, error)
	GetItemCounts(ctx context.Context) (*ItemCounts, error)
	GetVirtualFolders(ctx context.Context) ([]VirtualFolder, error)
	GetUsers(ctx context.Context) ([]User, error)
	GetUserByID(ctx context.Context, userID string) (*User, error)
	AuthenticateByName(ctx context.Context, username, password string) (*AuthResult, error)
	GetActiveSessions(ctx context.Context) ([]SessionInfo, error)
	GetLatestItems(ctx context.Context, userID, libraryID string, limit int) ([]MediaItem, error)
	QueryItems(ctx context.Context, opts ItemQueryOptions) ([]MediaItem, error)
	GetItemDetail(ctx context.Context, itemID string) (*MediaItem, error)
	RefreshItem(ctx context.Context, itemID string) error
	GetPlaybackInfo(ctx context.Context, itemID, userID string) (*PlaybackInfoResponse, error)
	RestartServer(ctx context.Context) error
	UpdateUserPolicy(ctx context.Context, userID string, policy UserPolicy) error
	CreateUser(ctx context.Context, name string) (*User, error)
	CreateUserWithPassword(ctx context.Context, name, password string) (*User, error)
	SetUserPassword(ctx context.Context, userID, password string) error
	SetUserPasswordWithToken(ctx context.Context, userID, currentPw, newPw, accessToken string) error
	DeleteUser(ctx context.Context, userID string) error
	GetScheduledTasks(ctx context.Context) ([]map[string]any, error)
	GetScheduledTask(ctx context.Context, taskID string) (map[string]any, error)
	StartScheduledTask(ctx context.Context, taskID string) error
	StopScheduledTask(ctx context.Context, taskID string) error
	UpdateScheduledTask(ctx context.Context, taskID string, task map[string]any) error
}

// Options configures a production-grade Emby HTTPClient.
type Options struct {
	BaseURL                  string
	APIKey                   string
	ProxyURL                 string
	Timeout                  time.Duration
	HTTPClient               *http.Client
	Logger                   *logx.Logger
	PlaybackFailCacheTTL     time.Duration
	PlaybackFailCacheMaxSize int
	NowFunc                  func() time.Time
	ClientName               string
	DeviceName               string
	DeviceID                 string
	ClientVersion            string
}

type failCacheEntry struct {
	err       error
	expiresAt time.Time
	lastSeen  time.Time
}

type itemTypeEntry struct {
	itemType string
	lastSeen time.Time
}

// HTTPClient is the default Emby gateway client.
type HTTPClient struct {
	baseURL       string
	apiKey        string
	httpClient    *http.Client
	logger        *logx.Logger
	clientName    string
	deviceName    string
	deviceID      string
	clientVersion string

	failCacheTTL time.Duration
	failCacheMax int
	nowFn        func() time.Time

	cacheMu   sync.RWMutex
	failCache map[string]failCacheEntry
	itemTypes map[string]itemTypeEntry

	userViewOrder        []string
	userViewOrderFetched bool
	userViewOrderAt      time.Time

	usersCacheMu  sync.RWMutex
	usersCache    []User
	usersCacheAt  time.Time
	usersCacheTTL time.Duration
}

// Compile-time check that HTTPClient implements Client.
var _ Client = (*HTTPClient)(nil)

// NewClient creates an Emby HTTPClient with sensible defaults. Credentials are never logged.
func NewClient(baseURL, apiKey string, timeout time.Duration) *HTTPClient {
	c, _ := NewClientWithOptions(Options{
		BaseURL: baseURL,
		APIKey:  apiKey,
		Timeout: timeout,
	})
	return c
}

// NewClientWithOptions creates an Emby HTTPClient supporting optional HTTP proxy,
// rate-limited error logging, and PlaybackInfo failure caching.
func NewClientWithOptions(opts Options) (*HTTPClient, error) {
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	failTTL := opts.PlaybackFailCacheTTL
	if failTTL <= 0 {
		failTTL = DefaultPlaybackFailCacheTTL
	}
	failMax := opts.PlaybackFailCacheMaxSize
	if failMax <= 0 {
		failMax = DefaultPlaybackFailCacheMax
	}
	nowFn := opts.NowFunc
	if nowFn == nil {
		nowFn = time.Now
	}

	httpClient := opts.HTTPClient
	if httpClient == nil {
		transport := http.DefaultTransport.(*http.Transport).Clone()
		if rawProxy := strings.TrimSpace(opts.ProxyURL); rawProxy != "" {
			parsedProxy, err := url.Parse(rawProxy)
			if err != nil || parsedProxy.Scheme == "" || parsedProxy.Host == "" {
				return nil, fmt.Errorf("emby: invalid proxy url")
			}
			transport.Proxy = http.ProxyURL(parsedProxy)
		}
		httpClient = &http.Client{
			Timeout:   timeout,
			Transport: transport,
		}
	}

	clientName := strings.TrimSpace(opts.ClientName)
	if clientName == "" {
		clientName = defaultClientName
	}
	deviceName := strings.TrimSpace(opts.DeviceName)
	if deviceName == "" {
		deviceName = defaultDeviceName
	}
	deviceID := strings.TrimSpace(opts.DeviceID)
	if deviceID == "" {
		deviceID = defaultDeviceID
	}
	clientVersion := strings.TrimSpace(opts.ClientVersion)
	if clientVersion == "" {
		clientVersion = defaultClientVersion
	}

	return &HTTPClient{
		baseURL:       strings.TrimRight(strings.TrimSpace(opts.BaseURL), "/"),
		apiKey:        strings.TrimSpace(opts.APIKey),
		httpClient:    httpClient,
		logger:        opts.Logger,
		clientName:    clientName,
		deviceName:    deviceName,
		deviceID:      deviceID,
		clientVersion: clientVersion,
		failCacheTTL:  failTTL,
		failCacheMax:  failMax,
		nowFn:         nowFn,
		failCache:     make(map[string]failCacheEntry),
		itemTypes:     make(map[string]itemTypeEntry),
	}, nil
}

func (c *HTTPClient) BaseURL() string  { return c.baseURL }
func (c *HTTPClient) Configured() bool { return c.baseURL != "" && c.apiKey != "" }

// RegisterItemType records the Emby Type of an itemID (e.g., "Series", "Season", "Episode")
// so subsequent GetPlaybackInfo calls automatically skip non-playable container items.
func (c *HTTPClient) RegisterItemType(itemID, itemType string) {
	id := strings.TrimSpace(itemID)
	typ := strings.TrimSpace(itemType)
	if id == "" || typ == "" {
		return
	}
	now := c.nowFn()
	c.cacheMu.Lock()
	defer c.cacheMu.Unlock()
	if len(c.itemTypes) >= DefaultItemTypeCacheMax {
		c.evictOldestItemTypeLocked()
	}
	c.itemTypes[id] = itemTypeEntry{itemType: typ, lastSeen: now}
}

func (c *HTTPClient) lookupItemType(itemID string) string {
	c.cacheMu.RLock()
	entry, ok := c.itemTypes[itemID]
	c.cacheMu.RUnlock()
	if !ok {
		return ""
	}
	return entry.itemType
}

// Ping probes /System/Ping to verify Emby reachability.
func (c *HTTPClient) Ping(ctx context.Context) error {
	if !c.Configured() {
		return nil
	}
	req, err := c.newRequest(ctx, http.MethodGet, "/System/Ping", nil, nil, true)
	if err != nil {
		return err
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, defaultMaxErrorBodyBytes))
	if resp.StatusCode >= 400 {
		return &APIError{
			StatusCode: resp.StatusCode,
			Method:     http.MethodGet,
			Path:       "/System/Ping",
		}
	}
	return nil
}

// GetSystemInfo retrieves Emby server metadata via GET /System/Info.
func (c *HTTPClient) GetSystemInfo(ctx context.Context) (*SystemInfo, error) {
	if !c.Configured() {
		return nil, ErrNotConfigured
	}
	var out SystemInfo
	if err := c.doJSON(ctx, http.MethodGet, "/System/Info", nil, nil, true, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// GetItemCounts retrieves library item counts via GET /Items/Counts.
func (c *HTTPClient) GetItemCounts(ctx context.Context) (*ItemCounts, error) {
	if !c.Configured() {
		return nil, ErrNotConfigured
	}
	var out ItemCounts
	if err := c.doJSON(ctx, http.MethodGet, "/Items/Counts", nil, nil, true, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// GetVirtualFolders retrieves configured media libraries via GET /Library/VirtualFolders.
func (c *HTTPClient) GetVirtualFolders(ctx context.Context) ([]VirtualFolder, error) {
	if !c.Configured() {
		return nil, ErrNotConfigured
	}
	var out []VirtualFolder
	if err := c.doJSON(ctx, http.MethodGet, "/Library/VirtualFolders", nil, nil, true, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// userViewOrderCacheTTL bounds how long a fetched Configuration.OrderedViews
// snapshot is reused. Library order changes rarely; a short TTL keeps the
// dashboard responsive without hammering /Users on every render.
const userViewOrderCacheTTL = 10 * time.Minute

// GetOrderedVirtualFolders returns the server's virtual folders sorted by the
// first user's Configuration.OrderedViews (the FBZ/Emby home-layout order the
// owner configured), falling back to the server-default order when no user has
// a configured order. Music libraries are always moved to the end because the
// owner's home layout keeps 音乐 last.
//
// This is the ordering source for every user-visible library list (dashboard
// "我的媒体库", library selectors); internal scans keep using GetVirtualFolders
// where order is irrelevant.
func (c *HTTPClient) GetOrderedVirtualFolders(ctx context.Context) ([]VirtualFolder, error) {
	folders, err := c.GetVirtualFolders(ctx)
	if err != nil {
		return nil, err
	}
	order := c.cachedUserViewOrder(ctx)
	return OrderVirtualFolders(folders, order), nil
}

// OrderVirtualFolders stably sorts folders by the given ordered-view IDs:
// folders present in `order` come first in that order, remaining folders keep
// their relative server order afterwards. Music-type libraries are moved to the
// very end in both cases (owner preference: 音乐最后). An empty `order` keeps the
// server order (with music last), which is the documented fallback.
func OrderVirtualFolders(folders []VirtualFolder, order []string) []VirtualFolder {
	if len(folders) == 0 {
		return folders
	}
	pos := make(map[string]int, len(order))
	for i, id := range order {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		if _, dup := pos[id]; !dup {
			pos[id] = i
		}
	}
	out := make([]VirtualFolder, 0, len(folders))
	// First pass: folders that appear in the configured order.
	used := make(map[string]bool, len(order))
	for _, id := range order {
		id = strings.TrimSpace(id)
		if id == "" || used[id] {
			continue
		}
		used[id] = true
		for _, f := range folders {
			if strings.TrimSpace(f.ItemID) == id {
				out = append(out, f)
				break
			}
		}
	}
	// Second pass: everything else in server order, music last.
	var rest, musicRest []VirtualFolder
	for _, f := range folders {
		if used[strings.TrimSpace(f.ItemID)] {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(f.CollectionType), "music") {
			musicRest = append(musicRest, f)
		} else {
			rest = append(rest, f)
		}
	}
	out = append(out, rest...)
	out = append(out, musicRest...)
	return out
}

// cachedUserViewOrder returns the first configured Configuration.OrderedViews
// across all users, cached for userViewOrderCacheTTL. A successful fetch with
// no configured order is cached as "empty" (avoids re-fetching /Users on every
// call); transport errors are NOT cached so the next call retries.
func (c *HTTPClient) cachedUserViewOrder(ctx context.Context) []string {
	c.cacheMu.RLock()
	fetched := c.userViewOrderFetched
	cached := c.userViewOrder
	cachedAt := c.userViewOrderAt
	c.cacheMu.RUnlock()
	now := c.nowFn()
	if fetched && now.Sub(cachedAt) < userViewOrderCacheTTL {
		return cached
	}
	order, err := c.fetchUserViewOrder(ctx)
	if err != nil {
		return nil
	}
	c.cacheMu.Lock()
	c.userViewOrderFetched = true
	c.userViewOrder = order
	c.userViewOrderAt = now
	c.cacheMu.Unlock()
	return order
}

func (c *HTTPClient) fetchUserViewOrder(ctx context.Context) ([]string, error) {
	users, err := c.GetUsers(ctx)
	if err != nil {
		return nil, err
	}
	for _, u := range users {
		if u.Configuration == nil {
			continue
		}
		order := make([]string, 0, len(u.Configuration.OrderedViews))
		seen := make(map[string]bool, len(u.Configuration.OrderedViews))
		for _, id := range u.Configuration.OrderedViews {
			id = strings.TrimSpace(id)
			if id == "" || seen[id] {
				continue
			}
			seen[id] = true
			order = append(order, id)
		}
		if len(order) > 0 {
			return order, nil
		}
	}
	return nil, nil
}

// GetLibraryFolderTotal returns the recursive item count for one Emby virtual
// folder via GET /Items?ParentId={folder}&Recursive=true&Limit=1, reading the
// TotalRecordCount envelope field. It is used to populate per-library counts
// that GET /Items/Counts does not expose.
func (c *HTTPClient) GetLibraryFolderTotal(ctx context.Context, folderID string) (int, error) {
	if !c.Configured() {
		return 0, ErrNotConfigured
	}
	folderID = strings.TrimSpace(folderID)
	if folderID == "" {
		return 0, nil
	}
	q := url.Values{}
	q.Set("ParentId", folderID)
	q.Set("Recursive", "true")
	q.Set("Limit", "1")
	q.Set("Fields", "Path")
	var wrapped struct {
		TotalRecordCount int `json:"TotalRecordCount"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/Items", q, nil, true, &wrapped); err != nil {
		return 0, err
	}
	if wrapped.TotalRecordCount < 0 {
		return 0, nil
	}
	return wrapped.TotalRecordCount, nil
}

// GetUsers retrieves all Emby users via GET /Users.
func (c *HTTPClient) GetUsers(ctx context.Context) ([]User, error) {
	if !c.Configured() {
		return nil, ErrNotConfigured
	}
	var out []User
	if err := c.doJSON(ctx, http.MethodGet, "/Users", nil, nil, true, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// GetPlayedItems returns a user's played items ordered by most recent playback.
// It reads FBZ/Emby directly, so it reflects the live media server rather than
// any legacy playback database.
func (c *HTTPClient) GetPlayedItems(ctx context.Context, userID string, limit int) ([]PlayedItem, int, error) {
	if !c.Configured() {
		return nil, 0, ErrNotConfigured
	}
	uid := strings.TrimSpace(userID)
	if uid == "" {
		return nil, 0, fmt.Errorf("%w: userID is required", ErrInvalidArgument)
	}
	if limit <= 0 {
		limit = 20
	}
	query := url.Values{}
	query.Set("SortBy", "DatePlayed")
	query.Set("SortOrder", "Descending")
	query.Set("Filters", "IsPlayed")
	query.Set("Recursive", "true")
	query.Set("Fields", "UserData,SeriesName,ProductionYear")
	query.Set("Limit", fmt.Sprintf("%d", limit))
	var out struct {
		Items            []PlayedItem `json:"Items"`
		TotalRecordCount int          `json:"TotalRecordCount"`
	}
	path := "/Users/" + url.PathEscape(uid) + "/Items"
	if err := c.doJSON(ctx, http.MethodGet, path, query, nil, true, &out); err != nil {
		return nil, 0, err
	}
	return out.Items, out.TotalRecordCount, nil
}

// CountPlayedItems counts how many items of the given types (e.g. "Movie",
// "Episode") the user has played. It issues a single-item query and reads
// TotalRecordCount, so it stays cheap on large libraries.
func (c *HTTPClient) CountPlayedItems(ctx context.Context, userID, itemTypes string) (int, error) {
	if !c.Configured() {
		return 0, ErrNotConfigured
	}
	uid := strings.TrimSpace(userID)
	if uid == "" {
		return 0, fmt.Errorf("%w: userID is required", ErrInvalidArgument)
	}
	query := url.Values{}
	query.Set("Recursive", "true")
	query.Set("Filters", "IsPlayed")
	query.Set("Limit", "1")
	query.Set("EnableImages", "false")
	if types := strings.TrimSpace(itemTypes); types != "" {
		query.Set("IncludeItemTypes", types)
	}
	var out struct {
		TotalRecordCount int `json:"TotalRecordCount"`
	}
	path := "/Users/" + url.PathEscape(uid) + "/Items"
	if err := c.doJSON(ctx, http.MethodGet, path, query, nil, true, &out); err != nil {
		return 0, err
	}
	return out.TotalRecordCount, nil
}

// GetHostingProfile reads one user's FBZ hosting profile (Telegram binding,
// device limits). Servers without the hosting route return an error.
func (c *HTTPClient) GetHostingProfile(ctx context.Context, userID string) (*HostingProfile, error) {
	if !c.Configured() {
		return nil, ErrNotConfigured
	}
	uid := strings.TrimSpace(userID)
	if uid == "" {
		return nil, fmt.Errorf("%w: userID is required", ErrInvalidArgument)
	}
	var out HostingProfile
	path := "/api/admin/hosting/users/" + url.PathEscape(uid) + "/profile"
	if err := c.doJSON(ctx, http.MethodGet, path, nil, nil, true, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// UpdateHostingTelegramUserID mirrors a bot binding into FBZ so the media
// server and MediaHub share one Telegram binding. Empty tgUserID clears it.
func (c *HTTPClient) UpdateHostingTelegramUserID(ctx context.Context, userID, tgUserID string) error {
	if !c.Configured() {
		return ErrNotConfigured
	}
	uid := strings.TrimSpace(userID)
	if uid == "" {
		return fmt.Errorf("%w: userID is required", ErrInvalidArgument)
	}
	// FBZ treats null as "leave unchanged"; an empty string clears the binding.
	body := map[string]any{"telegramUserId": strings.TrimSpace(tgUserID)}
	path := "/api/admin/hosting/users/" + url.PathEscape(uid) + "/profile"
	return c.doJSON(ctx, http.MethodPut, path, nil, body, true, nil)
}

// GetAdminUsers lists users from FBZ's admin API, which exposes the per-user
// 115 playback account (preferredCloud115AccountId) used by the binding gate.
// Servers without the admin route return ErrNotFound-style errors.
func (c *HTTPClient) GetAdminUsers(ctx context.Context) ([]AdminUser, error) {
	if !c.Configured() {
		return nil, ErrNotConfigured
	}
	var out []AdminUser
	err := c.doJSON(ctx, http.MethodGet, "/api/admin/users", nil, nil, true, &out)
	if err != nil && strings.HasSuffix(c.baseURL, "/emby") {
		root := c.fbzNoRedirect(strings.TrimSuffix(c.baseURL, "/emby"))
		if rErr := root.doJSON(ctx, http.MethodGet, "/api/admin/users", nil, nil, true, &out); rErr == nil {
			return out, nil
		}
	}
	if err != nil {
		return nil, err
	}
	return out, nil
}

// GetAdminLibraries lists configured libraries from FBZ's admin API, including
// each library's authoritative isAdult classification.
func (c *HTTPClient) GetAdminLibraries(ctx context.Context) ([]AdminLibrary, error) {
	if !c.Configured() {
		return nil, ErrNotConfigured
	}
	raw, err := c.doRaw(ctx, http.MethodGet, "/api/admin/libraries", nil, nil, true)
	if err != nil && strings.HasSuffix(c.baseURL, "/emby") {
		root := c.fbzNoRedirect(strings.TrimSuffix(c.baseURL, "/emby"))
		if rootRaw, rErr := root.doRaw(ctx, http.MethodGet, "/api/admin/libraries", nil, nil, true); rErr == nil {
			raw, err = rootRaw, nil
		}
	}
	if err != nil {
		return nil, err
	}
	var list []AdminLibrary
	if err := json.Unmarshal(raw, &list); err == nil {
		return list, nil
	}
	var env struct {
		Items     []AdminLibrary `json:"items"`
		Libraries []AdminLibrary `json:"libraries"`
		Data      []AdminLibrary `json:"data"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, err
	}
	switch {
	case len(env.Items) > 0:
		return env.Items, nil
	case len(env.Libraries) > 0:
		return env.Libraries, nil
	default:
		return env.Data, nil
	}
}

// usersCacheWindow bounds how long GetUsersCached reuses the user list. Bot
// commands hit the media server several times per reply, so a short cache
// removes most of the round trips without hiding account changes for long.
const usersCacheWindow = 2 * time.Minute

// GetUsersCached is GetUsers with a short TTL cache.
func (c *HTTPClient) GetUsersCached(ctx context.Context) ([]User, error) {
	if !c.Configured() {
		return nil, ErrNotConfigured
	}
	ttl := c.usersCacheTTL
	if ttl <= 0 {
		ttl = usersCacheWindow
	}
	now := c.nowFn()
	c.usersCacheMu.RLock()
	if len(c.usersCache) > 0 && now.Sub(c.usersCacheAt) < ttl {
		cached := c.usersCache
		c.usersCacheMu.RUnlock()
		return cached, nil
	}
	c.usersCacheMu.RUnlock()

	users, err := c.GetUsers(ctx)
	if err != nil {
		return nil, err
	}
	c.usersCacheMu.Lock()
	c.usersCache = users
	c.usersCacheAt = now
	c.usersCacheMu.Unlock()
	return users, nil
}

// GetUserByID retrieves a single Emby user via GET /Users/{userID}.
func (c *HTTPClient) GetUserByID(ctx context.Context, userID string) (*User, error) {
	if !c.Configured() {
		return nil, ErrNotConfigured
	}
	uid := strings.TrimSpace(userID)
	if uid == "" {
		return nil, fmt.Errorf("%w: userID is required", ErrInvalidArgument)
	}
	var out User
	path := "/Users/" + url.PathEscape(uid)
	if err := c.doJSON(ctx, http.MethodGet, path, nil, nil, true, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// AuthenticateSession authenticates an Emby/FBZ user via POST /Users/AuthenticateByName
// and returns the live AuthResult (including AccessToken) without revoking it.
// Callers that only verify credentials should use AuthenticateByName instead;
// callers using AuthenticateSession (e.g. SetUserPasswordWithToken) MUST defer
// CleanupEphemeralSession so the temporary server session/device does not linger.
// Neither password nor returned AccessToken is ever written to logs or error messages.
func (c *HTTPClient) AuthenticateSession(ctx context.Context, username, password string) (*AuthResult, error) {
	if c.baseURL == "" {
		return nil, ErrNotConfigured
	}
	user := strings.TrimSpace(username)
	if user == "" {
		return nil, fmt.Errorf("%w: username is required", ErrInvalidArgument)
	}
	payload := map[string]string{
		"Username": user,
		"Pw":       password,
	}
	var out AuthResult
	if err := c.doJSON(ctx, http.MethodPost, "/Users/AuthenticateByName", nil, payload, false, &out); err != nil {
		// Never expose password or token in error messages.
		var apiErr *APIError
		if errors.As(err, &apiErr) {
			if apiErr.StatusCode == http.StatusForbidden && strings.Contains(strings.ToUpper(apiErr.Message), "CLIENT_BLOCKED") {
				return nil, fmt.Errorf("%w: status=%d", ErrClientBlocked, apiErr.StatusCode)
			}
			return nil, &APIError{
				StatusCode: apiErr.StatusCode,
				Method:     apiErr.Method,
				Path:       apiErr.Path,
				Message:    "authentication failed",
			}
		}
		return nil, errors.New("emby: authenticate by name request failed")
	}
	return &out, nil
}

// AuthenticateByName authenticates an Emby/FBZ user via POST /Users/AuthenticateByName
// and immediately performs best-effort cleanup of the ephemeral server session and
// device entry (POST /Sessions/Logout + FBZ hosting device delete for this client's
// DeviceId only). Cleanup failures never fail authentication, and out.AccessToken is
// cleared before returning so callers cannot reuse a revoked token.
// Neither password nor returned AccessToken is ever written to logs or error messages.
func (c *HTTPClient) AuthenticateByName(ctx context.Context, username, password string) (*AuthResult, error) {
	out, err := c.AuthenticateSession(ctx, username, password)
	if err != nil {
		return nil, err
	}
	_ = c.CleanupEphemeralSession(ctx, out.User.ID, out.AccessToken)
	out.AccessToken = ""
	return out, nil
}

// LogoutSession revokes a user session via POST /Sessions/Logout using the issued
// AccessToken. Bounded by ephemeralCleanupTimeout and never leaks the token in
// error messages or logs.
func (c *HTTPClient) LogoutSession(ctx context.Context, accessToken string) error {
	if c.baseURL == "" {
		return ErrNotConfigured
	}
	token := strings.TrimSpace(accessToken)
	if token == "" {
		return nil
	}
	baseCtx := context.Background()
	if ctx != nil {
		baseCtx = context.WithoutCancel(ctx)
	}
	logoutCtx, cancel := context.WithTimeout(baseCtx, ephemeralCleanupTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(logoutCtx, http.MethodPost, c.baseURL+"/Sessions/Logout", nil)
	if err != nil {
		return errors.New("emby: build logout session request failed")
	}
	authHeader := c.authHeaderValueWithToken(token)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", c.userAgentValue())
	req.Header.Set("X-Emby-Authorization", authHeader)
	req.Header.Set("Authorization", authHeader)
	req.Header.Set("X-Emby-Token", token)

	resp, err := c.fbzNoRedirect(c.baseURL).httpClient.Do(req)
	if err != nil {
		return errors.New("emby: logout session request failed")
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, defaultMaxErrorBodyBytes))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return &APIError{
			StatusCode: resp.StatusCode,
			Method:     http.MethodPost,
			Path:       "/Sessions/Logout",
			Message:    "session logout failed",
		}
	}
	return nil
}

// CleanupEphemeralSession performs best-effort cleanup for a short-lived MediaHub-Go
// authentication session: first revoking the token via POST /Sessions/Logout, then
// deleting ONLY this client's ephemeral device (matching c.deviceID, e.g.
// "mediahub-go-server") for userID via FBZ's admin hosting device endpoint when
// supported. Real user devices are never touched, and tokens/keys are never leaked.
func (c *HTTPClient) CleanupEphemeralSession(ctx context.Context, userID, accessToken string) error {
	baseCtx := context.Background()
	if ctx != nil {
		baseCtx = context.WithoutCancel(ctx)
	}
	cleanupCtx, cancel := context.WithTimeout(baseCtx, ephemeralCleanupTimeout)
	defer cancel()

	var firstErr error
	if strings.TrimSpace(accessToken) != "" {
		if err := c.LogoutSession(cleanupCtx, accessToken); err != nil {
			firstErr = err
		}
	}
	if err := c.deleteEphemeralHostingDevice(cleanupCtx, userID); err != nil && firstErr == nil {
		firstErr = err
	}
	return firstErr
}

func (c *HTTPClient) deleteEphemeralHostingDevice(ctx context.Context, userID string) error {
	if !c.Configured() {
		return nil
	}
	uid := normalizeFBZUUID(userID)
	targetDeviceID := strings.TrimSpace(c.deviceID)
	if uid == "" || targetDeviceID == "" {
		return nil
	}
	root := c.fbzNoRedirect(strings.TrimSuffix(c.baseURL, "/emby"))
	listPath := "/api/admin/hosting/users/" + url.PathEscape(uid) + "/devices"
	raw, err := root.doRaw(ctx, http.MethodGet, listPath, nil, nil, true)
	if err != nil {
		var apiErr *APIError
		if errors.As(err, &apiErr) && (apiErr.StatusCode == http.StatusNotFound || apiErr.StatusCode == http.StatusMethodNotAllowed) {
			return nil
		}
		return errors.New("emby: list hosting devices failed")
	}
	var resp struct {
		Devices []struct {
			ID       string `json:"id"`
			DeviceID string `json:"deviceId"`
		} `json:"devices"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return nil
	}
	var firstErr error
	for _, dev := range resp.Devices {
		if strings.TrimSpace(dev.DeviceID) != targetDeviceID {
			continue
		}
		devPublicID := strings.TrimSpace(dev.ID)
		if devPublicID == "" {
			continue
		}
		delPath := listPath + "/" + url.PathEscape(devPublicID)
		if _, err := root.doRaw(ctx, http.MethodDelete, delPath, nil, nil, true); err != nil {
			var apiErr *APIError
			if errors.As(err, &apiErr) && (apiErr.StatusCode == http.StatusNotFound || apiErr.StatusCode == http.StatusMethodNotAllowed) {
				continue
			}
			if firstErr == nil {
				firstErr = errors.New("emby: delete ephemeral hosting device failed")
			}
		}
	}
	return firstErr
}

// GetActiveSessions retrieves active Emby sessions via GET /Sessions.
func (c *HTTPClient) GetActiveSessions(ctx context.Context) ([]SessionInfo, error) {
	if !c.Configured() {
		return nil, ErrNotConfigured
	}
	var out []SessionInfo
	if err := c.doJSON(ctx, http.MethodGet, "/Sessions", nil, nil, true, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// GetLatestItems retrieves recently added media items.
// When userID is provided, it queries GET /Users/{userID}/Items/Latest; otherwise GET /Items.
// Item ID -> Type mappings from returned items are cached to protect subsequent GetPlaybackInfo calls.
func (c *HTTPClient) GetLatestItems(ctx context.Context, userID, libraryID string, limit int) ([]MediaItem, error) {
	if !c.Configured() {
		return nil, ErrNotConfigured
	}
	if limit <= 0 {
		limit = 20
	}
	q := url.Values{}
	q.Set("Limit", strconv.Itoa(limit))
	q.Set("Fields", "PrimaryImageAspectRatio,BasicSyncInfo,Overview,DateCreated,ProductionYear,ProviderIds,Path,ParentId,OfficialRating,Genres,IsAdult")
	if lib := strings.TrimSpace(libraryID); lib != "" {
		q.Set("ParentId", lib)
	}

	uid := strings.TrimSpace(userID)
	var items []MediaItem
	if uid != "" {
		path := "/Users/" + url.PathEscape(uid) + "/Items/Latest"
		raw, err := c.doRaw(ctx, http.MethodGet, path, q, nil, true)
		if err != nil {
			return nil, err
		}
		trimmed := bytes.TrimSpace(raw)
		if len(trimmed) > 0 && trimmed[0] == '[' {
			if err := json.Unmarshal(trimmed, &items); err != nil {
				return nil, fmt.Errorf("emby: decode latest items array: %w", err)
			}
		} else {
			var wrapped struct {
				Items []MediaItem `json:"Items"`
			}
			if err := json.Unmarshal(trimmed, &wrapped); err != nil {
				return nil, fmt.Errorf("emby: decode latest items envelope: %w", err)
			}
			items = wrapped.Items
		}
	} else {
		q.Set("Recursive", "true")
		q.Set("SortBy", "DateCreated")
		q.Set("SortOrder", "Descending")
		q.Set("IncludeItemTypes", "Movie,Episode,Series")
		var wrapped struct {
			Items []MediaItem `json:"Items"`
		}
		if err := c.doJSON(ctx, http.MethodGet, "/Items", q, nil, true, &wrapped); err != nil {
			return nil, err
		}
		items = wrapped.Items
	}

	for _, it := range items {
		if it.ID != "" && it.Type != "" {
			c.RegisterItemType(it.ID, it.Type)
		}
	}
	return items, nil
}

func buildItemQueryValues(opts ItemQueryOptions) url.Values {
	fields := strings.TrimSpace(opts.Fields)
	if fields == "" {
		fields = "ProviderIds,Path,MediaSources,MediaStreams,ParentId,Overview,ProductionYear,PremiereDate,DateCreated"
	}
	q := url.Values{}
	q.Set("Fields", fields)
	if len(opts.IDs) > 0 {
		q.Set("Ids", strings.Join(opts.IDs, ","))
	}
	if opts.Recursive {
		q.Set("Recursive", "true")
	}
	pid := strings.TrimSpace(opts.ParentID)
	sid := strings.TrimSpace(opts.SeriesID)
	if pid == "" && sid != "" {
		// FBZ /emby/Items ignores SeriesId unless ParentId is also supplied,
		// falling back to returning episodes from unrelated series across the server.
		pid = sid
	}
	if pid != "" {
		q.Set("ParentId", pid)
	}
	if sid != "" {
		q.Set("SeriesId", sid)
	}
	if len(opts.IncludeTypes) > 0 {
		q.Set("IncludeItemTypes", strings.Join(opts.IncludeTypes, ","))
	}
	if opts.StartIndex > 0 {
		q.Set("StartIndex", strconv.Itoa(opts.StartIndex))
	}
	if opts.Limit > 0 {
		q.Set("Limit", strconv.Itoa(opts.Limit))
	}
	if opts.EnableTotalRecordCount {
		q.Set("EnableTotalRecordCount", "true")
	}
	if term := strings.TrimSpace(opts.SearchTerm); term != "" {
		q.Set("SearchTerm", term)
	}
	if pid := strings.TrimSpace(opts.AnyProviderIdEquals); pid != "" {
		q.Set("AnyProviderIdEquals", pid)
	}
	if minD := strings.TrimSpace(opts.MinPremiereDate); minD != "" {
		q.Set("MinPremiereDate", minD)
	}
	if maxD := strings.TrimSpace(opts.MaxPremiereDate); maxD != "" {
		q.Set("MaxPremiereDate", maxD)
	}
	if sortBy := strings.TrimSpace(opts.SortBy); sortBy != "" {
		q.Set("SortBy", sortBy)
	}
	if sortOrder := strings.TrimSpace(opts.SortOrder); sortOrder != "" {
		q.Set("SortOrder", sortOrder)
	}
	return q
}

// QueryItemsPage queries a single page of Emby items via GET /Items and returns
// both the items and server-reported TotalRecordCount.
func (c *HTTPClient) QueryItemsPage(ctx context.Context, opts ItemQueryOptions) (*ItemQueryPage, error) {
	if !c.Configured() {
		return nil, ErrNotConfigured
	}
	q := buildItemQueryValues(opts)
	var wrapped ItemQueryPage
	if err := c.doJSON(ctx, http.MethodGet, "/Items", q, nil, true, &wrapped); err != nil {
		return nil, err
	}
	for _, it := range wrapped.Items {
		if it.ID != "" && it.Type != "" {
			c.RegisterItemType(it.ID, it.Type)
		}
	}
	if wrapped.Items == nil {
		wrapped.Items = []MediaItem{}
	}
	if wrapped.StartIndex == 0 && opts.StartIndex > 0 {
		wrapped.StartIndex = opts.StartIndex
	}
	return &wrapped, nil
}

// QueryItems queries Emby items via GET /Items with optional filters.
func (c *HTTPClient) QueryItems(ctx context.Context, opts ItemQueryOptions) ([]MediaItem, error) {
	page, err := c.QueryItemsPage(ctx, opts)
	if err != nil {
		return nil, err
	}
	return page.Items, nil
}

// ForEachItemPage paginates GET /Items in bounded pages (defaulting to
// DefaultQueryPageSize) and invokes fn for each non-empty page. If a single
// page response exceeds the client's body cap (ErrResponseBodyTooLarge), the
// page size is adaptively halved down to MinQueryPageSize and the same
// StartIndex is retried.
func (c *HTTPClient) ForEachItemPage(ctx context.Context, opts ItemQueryOptions, fn func(page *ItemQueryPage) error) error {
	return c.forEachItemPageWithMaxPages(ctx, opts, MaxQueryPages, fn)
}

func (c *HTTPClient) forEachItemPageWithMaxPages(ctx context.Context, opts ItemQueryOptions, maxPages int, fn func(page *ItemQueryPage) error) error {
	if !c.Configured() {
		return ErrNotConfigured
	}
	if maxPages <= 0 {
		maxPages = MaxQueryPages
	}
	startIndex := opts.StartIndex
	if startIndex < 0 {
		startIndex = 0
	}
	initialStart := startIndex
	pageSize := opts.Limit
	if pageSize <= 0 {
		pageSize = DefaultQueryPageSize
	}

	for reqCount := 0; reqCount < maxPages; reqCount++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		pageOpts := opts
		pageOpts.StartIndex = startIndex
		pageOpts.Limit = pageSize
		pageOpts.EnableTotalRecordCount = true

		page, err := c.QueryItemsPage(ctx, pageOpts)
		if err != nil {
			if errors.Is(err, ErrResponseBodyTooLarge) && pageSize > MinQueryPageSize {
				nextSize := pageSize / 2
				if nextSize < MinQueryPageSize {
					nextSize = MinQueryPageSize
				}
				pageSize = nextSize
				continue
			}
			return err
		}
		if len(page.Items) == 0 {
			return nil
		}
		if fn != nil {
			if err := fn(page); err != nil {
				return err
			}
		}
		startIndex += len(page.Items)
		if len(page.Items) < pageSize {
			return nil
		}
		if page.TotalRecordCount > 0 && startIndex >= page.TotalRecordCount {
			return nil
		}
	}
	return fmt.Errorf("emby: item pagination exceeded safety limit (%d pages, %d items fetched)", maxPages, startIndex-initialStart)
}

// QueryItemsPaginated fetches all matching items across bounded pages using
// ForEachItemPage. For large full-library scans, prefer ForEachItemPage so raw
// pages can be transformed and discarded incrementally.
func (c *HTTPClient) QueryItemsPaginated(ctx context.Context, opts ItemQueryOptions) ([]MediaItem, error) {
	var all []MediaItem
	err := c.ForEachItemPage(ctx, opts, func(page *ItemQueryPage) error {
		all = append(all, page.Items...)
		return nil
	})
	if err != nil {
		return nil, err
	}
	if all == nil {
		return []MediaItem{}, nil
	}
	return all, nil
}

// GetItemDetail retrieves full metadata for a single item via GET /Items?Ids={itemID}.
func (c *HTTPClient) GetItemDetail(ctx context.Context, itemID string) (*MediaItem, error) {
	if !c.Configured() {
		return nil, ErrNotConfigured
	}
	id := strings.TrimSpace(itemID)
	if id == "" {
		return nil, fmt.Errorf("%w: itemID is required", ErrInvalidArgument)
	}
	q := url.Values{}
	q.Set("Ids", id)
	q.Set("Fields", "ProviderIds,Path,MediaSources,MediaStreams,ParentId,Overview,ProductionYear,PremiereDate,DateCreated,SeriesId,SeriesName,SeriesPrimaryImageTag,CommunityRating,OfficialRating,Genres,ProductionLocations,IsAdult")
	var wrapped struct {
		Items []MediaItem `json:"Items"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/Items", q, nil, true, &wrapped); err != nil {
		return nil, err
	}
	if len(wrapped.Items) == 0 {
		return nil, &APIError{
			StatusCode: http.StatusNotFound,
			Method:     http.MethodGet,
			Path:       "/Items",
			Message:    "item not found",
		}
	}
	item := wrapped.Items[0]
	if item.ID != "" && item.Type != "" {
		c.RegisterItemType(item.ID, item.Type)
	}
	return &item, nil
}

// GetItemsByIDs retrieves multiple items in one GET /Items?Ids=... request.
func (c *HTTPClient) GetItemsByIDs(ctx context.Context, ids []string) ([]MediaItem, error) {
	if !c.Configured() {
		return nil, ErrNotConfigured
	}
	cleaned := make([]string, 0, len(ids))
	for _, id := range ids {
		if id = strings.TrimSpace(id); id != "" {
			cleaned = append(cleaned, id)
		}
	}
	if len(cleaned) == 0 {
		return []MediaItem{}, nil
	}
	q := url.Values{}
	q.Set("Ids", strings.Join(cleaned, ","))
	q.Set("Fields", "ProviderIds,Path,ParentId,OriginalTitle,Overview,ProductionYear,PremiereDate,DateCreated,SeriesId,SeriesName,SeasonId,SeriesPrimaryImageTag,OfficialRating,Genres,Tags,IsAdult")
	var wrapped struct {
		Items []MediaItem `json:"Items"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/Items", q, nil, true, &wrapped); err != nil {
		return nil, err
	}
	for _, it := range wrapped.Items {
		if it.ID != "" && it.Type != "" {
			c.RegisterItemType(it.ID, it.Type)
		}
	}
	if wrapped.Items == nil {
		return []MediaItem{}, nil
	}
	return wrapped.Items, nil
}

// GetItemAncestors retrieves an item's ancestor chain (including its top-level library)
// via GET /Items/{itemID}/Ancestors.
func (c *HTTPClient) GetItemAncestors(ctx context.Context, itemID string) ([]MediaItem, error) {
	if !c.Configured() {
		return nil, ErrNotConfigured
	}
	id := strings.TrimSpace(itemID)
	if id == "" {
		return nil, fmt.Errorf("%w: itemID is required", ErrInvalidArgument)
	}
	var out []MediaItem
	path := "/Items/" + url.PathEscape(id) + "/Ancestors"
	if err := c.doJSON(ctx, http.MethodGet, path, nil, nil, true, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// FetchItemImage downloads an Emby item's image bytes (e.g., Primary poster) via
// GET /Items/{itemID}/Images/{imageType}.
func (c *HTTPClient) FetchItemImage(ctx context.Context, itemID, imageType string, maxWidth int) ([]byte, string, error) {
	if !c.Configured() {
		return nil, "", ErrNotConfigured
	}
	id := strings.TrimSpace(itemID)
	if id == "" {
		return nil, "", fmt.Errorf("%w: itemID is required", ErrInvalidArgument)
	}
	imgType := strings.TrimSpace(imageType)
	if imgType == "" {
		imgType = "Primary"
	}
	if maxWidth <= 0 {
		maxWidth = 600
	}
	q := url.Values{}
	q.Set("maxWidth", strconv.Itoa(maxWidth))
	q.Set("quality", "85")
	path := fmt.Sprintf("/Items/%s/Images/%s", url.PathEscape(id), url.PathEscape(imgType))
	raw, err := c.doRaw(ctx, http.MethodGet, path, q, nil, true)
	if err != nil {
		return nil, "", err
	}
	if len(raw) == 0 {
		return nil, "", fmt.Errorf("emby: empty image for item %s", id)
	}
	ext := ".jpg"
	if len(raw) >= 4 && raw[0] == 0x89 && raw[1] == 0x50 && raw[2] == 0x4e && raw[3] == 0x47 {
		ext = ".png"
	} else if len(raw) >= 12 && string(raw[0:4]) == "RIFF" && string(raw[8:12]) == "WEBP" {
		ext = ".webp"
	}
	return raw, "poster" + ext, nil
}

// RefreshItem triggers an Emby metadata refresh via POST /Items/{itemID}/Refresh.
func (c *HTTPClient) RefreshItem(ctx context.Context, itemID string) error {
	if !c.Configured() {
		return ErrNotConfigured
	}
	id := strings.TrimSpace(itemID)
	if id == "" {
		return fmt.Errorf("%w: itemID is required", ErrInvalidArgument)
	}
	q := url.Values{}
	q.Set("Recursive", "false")
	q.Set("MetadataRefreshMode", "Default")
	q.Set("ImageRefreshMode", "Default")
	path := "/Items/" + url.PathEscape(id) + "/Refresh"
	_, err := c.doRaw(ctx, http.MethodPost, path, q, nil, true)
	return err
}

// RestartServer triggers an Emby server restart via POST /System/Restart.
func (c *HTTPClient) RestartServer(ctx context.Context) error {
	if !c.Configured() {
		return ErrNotConfigured
	}
	_, err := c.doRaw(ctx, http.MethodPost, "/System/Restart", nil, nil, true)
	return err
}

// UpdateUserPolicy updates an Emby user's policy via POST /Users/{userID}/Policy.
func (c *HTTPClient) UpdateUserPolicy(ctx context.Context, userID string, policy UserPolicy) error {
	if !c.Configured() {
		return ErrNotConfigured
	}
	id := strings.TrimSpace(userID)
	if id == "" {
		return fmt.Errorf("%w: userID is required", ErrInvalidArgument)
	}
	path := "/Users/" + url.PathEscape(id) + "/Policy"
	_, err := c.doRaw(ctx, http.MethodPost, path, nil, policy, true)
	return err
}

// CreateUser creates a media-server user via POST /Users/New (used by the Telegram bot registration flow).
func (c *HTTPClient) CreateUser(ctx context.Context, name string) (*User, error) {
	if !c.Configured() {
		return nil, ErrNotConfigured
	}
	username := strings.TrimSpace(name)
	if username == "" {
		return nil, fmt.Errorf("%w: username is required", ErrInvalidArgument)
	}
	var out User
	if err := c.doJSON(ctx, http.MethodPost, "/Users/New", nil, map[string]any{"Name": username}, true, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// SetUserPassword sets (or resets) a user's password via POST /Users/{userID}/Password.
// The password value is never logged or embedded in errors.
func (c *HTTPClient) SetUserPassword(ctx context.Context, userID, password string) error {
	if !c.Configured() {
		return ErrNotConfigured
	}
	id := strings.TrimSpace(userID)
	if id == "" {
		return fmt.Errorf("%w: userID is required", ErrInvalidArgument)
	}
	if strings.TrimSpace(password) == "" {
		return fmt.Errorf("%w: password is required", ErrInvalidArgument)
	}
	path := "/Users/" + url.PathEscape(id) + "/Password"
	_, err := c.doRaw(ctx, http.MethodPost, path, nil, map[string]any{"CurrentPw": "", "NewPw": password}, true)
	return err
}

// CreateUserWithPassword creates a user with an initial password. It first
// tries FBZ's admin API (POST /api/admin/users) because FBZ blocks the Emby
// /Users/{id}/Password endpoint for API-token callers; on plain Emby servers
// (404/405) it falls back to /Users/New followed by /Users/{id}/Password.
func (c *HTTPClient) CreateUserWithPassword(ctx context.Context, name, password string) (*User, error) {
	if !c.Configured() {
		return nil, ErrNotConfigured
	}
	username := strings.TrimSpace(name)
	if username == "" {
		return nil, fmt.Errorf("%w: username is required", ErrInvalidArgument)
	}
	if strings.TrimSpace(password) == "" {
		return nil, fmt.Errorf("%w: password is required", ErrInvalidArgument)
	}
	payload := map[string]any{
		"username":                 username,
		"password":                 password,
		"role":                     "user",
		"canViewPhysicalLibraries": true,
		"enableAllRuleLibraries":   true,
		"allowDownload":            true,
		"allowTranscode":           true,
		"allowNewDeviceLogin":      true,
	}
	var fbz struct {
		ID       string `json:"id"`
		Username string `json:"username"`
	}
	err := c.doJSON(ctx, http.MethodPost, "/api/admin/users", nil, payload, true, &fbz)
	if err == nil && strings.TrimSpace(fbz.ID) != "" {
		return &User{ID: strings.TrimSpace(fbz.ID), Name: firstNonEmptyString(fbz.Username, username)}, nil
	}
	var apiErr *APIError
	if err != nil && !(errors.As(err, &apiErr) && (apiErr.StatusCode == http.StatusNotFound || apiErr.StatusCode == http.StatusMethodNotAllowed)) {
		return nil, err
	}
	// Plain Emby fallback.
	u, createErr := c.CreateUser(ctx, username)
	if createErr != nil {
		return nil, createErr
	}
	if pwErr := c.SetUserPassword(ctx, u.ID, password); pwErr != nil {
		_ = c.DeleteUser(ctx, u.ID)
		return nil, pwErr
	}
	return u, nil
}

// SetUserPasswordWithToken changes a password using an interactive session
// access token (required by FBZ's high-risk-operation guard). When accessToken
// is empty it falls back to the API-key path.
func (c *HTTPClient) SetUserPasswordWithToken(ctx context.Context, userID, currentPw, newPw, accessToken string) error {
	token := strings.TrimSpace(accessToken)
	if token == "" {
		return c.SetUserPassword(ctx, userID, newPw)
	}
	if !c.Configured() {
		return ErrNotConfigured
	}
	id := strings.TrimSpace(userID)
	if id == "" {
		return fmt.Errorf("%w: userID is required", ErrInvalidArgument)
	}
	if strings.TrimSpace(newPw) == "" {
		return fmt.Errorf("%w: password is required", ErrInvalidArgument)
	}
	body, err := json.Marshal(map[string]any{"CurrentPw": currentPw, "NewPw": newPw})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/Users/"+url.PathEscape(id)+"/Password", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", c.userAgentValue())
	req.Header.Set("X-Emby-Authorization", c.authHeaderValue())
	req.Header.Set("X-Emby-Token", token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, defaultMaxErrorBodyBytes))
		return &APIError{StatusCode: resp.StatusCode, Method: http.MethodPost, Path: "/Users/{id}/Password", Message: string(errBody)}
	}
	return nil
}

func firstNonEmptyString(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// DeleteUser removes a media-server user via DELETE /Users/{userID}, falling
// back to FBZ's admin API when the Emby route is unavailable.
func (c *HTTPClient) DeleteUser(ctx context.Context, userID string) error {
	if !c.Configured() {
		return ErrNotConfigured
	}
	id := strings.TrimSpace(userID)
	if id == "" {
		return fmt.Errorf("%w: userID is required", ErrInvalidArgument)
	}
	path := "/Users/" + url.PathEscape(id)
	if _, err := c.doRaw(ctx, http.MethodDelete, path, nil, nil, true); err == nil {
		return nil
	} else {
		var apiErr *APIError
		if !errors.As(err, &apiErr) || (apiErr.StatusCode != http.StatusNotFound && apiErr.StatusCode != http.StatusMethodNotAllowed) {
			return err
		}
	}
	_, err := c.doRaw(ctx, http.MethodDelete, "/api/admin/users/"+url.PathEscape(id), nil, nil, true)
	return err
}

// GetPlaybackInfoWithType fetches /Items/{itemID}/PlaybackInfo after checking the explicit itemType
// against non-playable container types (Series/Season/BoxSet/Folder).
func (c *HTTPClient) GetPlaybackInfoWithType(ctx context.Context, itemID, userID, itemType string) (*PlaybackInfoResponse, error) {
	if strings.TrimSpace(itemType) != "" {
		ctx = WithItemType(ctx, itemType)
	}
	return c.GetPlaybackInfo(ctx, itemID, userID)
}

// GetPlaybackInfo retrieves media stream metadata via GET /Items/{itemID}/PlaybackInfo.
// It incorporates the MediaHub v1.1.3 stability protections:
//  1. Skips Series/Season/BoxSet/Folder container items (via context itemType or cached item types).
//  2. Caches server errors (especially HTTP 500) for 5 minutes to prevent repeated Emby error floods.
//  3. Logs failures via logx.ErrorRateLimited so upstream 500s never flood logs.
func (c *HTTPClient) GetPlaybackInfo(ctx context.Context, itemID, userID string) (*PlaybackInfoResponse, error) {
	if !c.Configured() {
		return nil, ErrNotConfigured
	}
	id := strings.TrimSpace(itemID)
	if id == "" {
		return nil, fmt.Errorf("%w: itemID is required", ErrInvalidArgument)
	}
	uid := strings.TrimSpace(userID)

	// 1. Container-item guard: Series/Season/etc. cannot be queried via PlaybackInfo.
	knownType := itemTypeFromContext(ctx)
	if knownType == "" {
		knownType = c.lookupItemType(id)
	}
	if IsNonPlayableContainerType(knownType) {
		return &PlaybackInfoResponse{
			MediaSources: []MediaSource{},
			Skipped:      true,
			SkipReason:   "skipped non-playable container type: " + knownType,
		}, nil
	}

	// 2. Failure cache check (5-minute default TTL).
	cacheKey := id + "|" + uid
	if cachedErr, ok := c.getCachedFailure(cacheKey); ok {
		return nil, fmt.Errorf("%w: %v", ErrPlaybackInfoCached, cachedErr)
	}

	q := url.Values{}
	if uid != "" {
		q.Set("UserId", uid)
	}
	path := "/Items/" + url.PathEscape(id) + "/PlaybackInfo"
	var out PlaybackInfoResponse
	if err := c.doJSON(ctx, http.MethodGet, path, q, nil, true, &out); err != nil {
		// Do not cache caller-initiated context cancellations or deadlines.
		if !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
			c.putCachedFailure(cacheKey, err)
		}
		if c.logger != nil {
			statusCode := 0
			var apiErr *APIError
			if errors.As(err, &apiErr) {
				statusCode = apiErr.StatusCode
			}
			c.logger.ErrorRateLimited(
				ctx,
				"emby:playback_info:"+id,
				"emby GetPlaybackInfo failed",
				"item_id", id,
				"user_id", uid,
				"status_code", statusCode,
				"error", err.Error(),
			)
		}
		return nil, err
	}
	return &out, nil
}

func (c *HTTPClient) getCachedFailure(key string) (error, bool) {
	now := c.nowFn()
	c.cacheMu.RLock()
	entry, ok := c.failCache[key]
	c.cacheMu.RUnlock()
	if !ok {
		return nil, false
	}
	if now.After(entry.expiresAt) || now.Equal(entry.expiresAt) {
		c.cacheMu.Lock()
		if cur, still := c.failCache[key]; still && !now.Before(cur.expiresAt) {
			delete(c.failCache, key)
		}
		c.cacheMu.Unlock()
		return nil, false
	}
	return entry.err, true
}

func (c *HTTPClient) putCachedFailure(key string, err error) {
	now := c.nowFn()
	c.cacheMu.Lock()
	defer c.cacheMu.Unlock()
	if len(c.failCache) >= c.failCacheMax {
		c.evictExpiredOrOldestFailLocked(now)
	}
	c.failCache[key] = failCacheEntry{
		err:       err,
		expiresAt: now.Add(c.failCacheTTL),
		lastSeen:  now,
	}
}

func (c *HTTPClient) evictExpiredOrOldestFailLocked(now time.Time) {
	evicted := false
	for k, v := range c.failCache {
		if !now.Before(v.expiresAt) {
			delete(c.failCache, k)
			evicted = true
		}
	}
	if evicted && len(c.failCache) < c.failCacheMax {
		return
	}
	var oldestKey string
	var oldestTime time.Time
	first := true
	for k, v := range c.failCache {
		if first || v.lastSeen.Before(oldestTime) {
			oldestKey = k
			oldestTime = v.lastSeen
			first = false
		}
	}
	if !first {
		delete(c.failCache, oldestKey)
	}
}

func (c *HTTPClient) evictOldestItemTypeLocked() {
	var oldestKey string
	var oldestTime time.Time
	first := true
	for k, v := range c.itemTypes {
		if first || v.lastSeen.Before(oldestTime) {
			oldestKey = k
			oldestTime = v.lastSeen
			first = false
		}
	}
	if !first {
		delete(c.itemTypes, oldestKey)
	}
}

// userAgentValue returns an explicit, stable User-Agent. Go's default
// "Go-http-client/1.1" is blocked by media-server client admission rules (FBZ
// 403 CLIENT_BLOCKED); identifying MediaHub-Go lets those rules whitelist us.
func (c *HTTPClient) userAgentValue() string {
	name := strings.TrimSpace(c.clientName)
	if name == "" {
		name = defaultClientName
	}
	ver := strings.TrimSpace(c.clientVersion)
	if ver == "" {
		ver = defaultClientVersion
	}
	return name + "/" + ver
}

func (c *HTTPClient) authHeaderValue() string {
	return fmt.Sprintf(
		`MediaBrowser Client="%s", Device="%s", DeviceId="%s", Version="%s"`,
		c.clientName,
		c.deviceName,
		c.deviceID,
		c.clientVersion,
	)
}

func (c *HTTPClient) authHeaderValueWithToken(token string) string {
	t := strings.NewReplacer("\r", "", "\n", "", `"`, "").Replace(strings.TrimSpace(token))
	if t == "" {
		return c.authHeaderValue()
	}
	return fmt.Sprintf(`%s, Token="%s"`, c.authHeaderValue(), t)
}

func (c *HTTPClient) newRequest(ctx context.Context, method, path string, query url.Values, body any, withAPIKey bool) (*http.Request, error) {
	fullURL := c.baseURL + path
	if len(query) > 0 {
		fullURL += "?" + query.Encode()
	}

	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("emby: marshal request body: %w", err)
		}
		reader = bytes.NewReader(raw)
	}

	req, err := http.NewRequestWithContext(ctx, method, fullURL, reader)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", c.userAgentValue())
	req.Header.Set("X-Emby-Authorization", c.authHeaderValue())
	if withAPIKey && c.apiKey != "" {
		req.Header.Set("X-Emby-Token", c.apiKey)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	return req, nil
}

func (c *HTTPClient) doRaw(ctx context.Context, method, path string, query url.Values, body any, withAPIKey bool) ([]byte, error) {
	return c.doRawLimited(ctx, method, path, query, body, withAPIKey, defaultMaxResponseBodyBytes)
}

func (c *HTTPClient) doRawLimited(ctx context.Context, method, path string, query url.Values, body any, withAPIKey bool, limit int) ([]byte, error) {
	req, err := c.newRequest(ctx, method, path, query, body, withAPIKey)
	if err != nil {
		return nil, err
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, defaultMaxErrorBodyBytes))
		return nil, &APIError{
			StatusCode: resp.StatusCode,
			Method:     method,
			Path:       path,
			Message:    string(errBody),
		}
	}

	data, err := io.ReadAll(io.LimitReader(resp.Body, int64(limit)+1))
	if err != nil {
		return nil, fmt.Errorf("emby: read response body: %w", err)
	}
	if len(data) > limit {
		return nil, ErrResponseBodyTooLarge
	}
	return data, nil
}

func (c *HTTPClient) doJSON(ctx context.Context, method, path string, query url.Values, body any, withAPIKey bool, out any) error {
	data, err := c.doRaw(ctx, method, path, query, body, withAPIKey)
	if err != nil {
		return err
	}
	if out == nil || len(bytes.TrimSpace(data)) == 0 {
		return nil
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("emby: decode response for %s %s: %w", method, path, err)
	}
	return nil
}

func validateScheduledTaskID(taskID string) (string, error) {
	id := strings.TrimSpace(taskID)
	if id == "" {
		return "", fmt.Errorf("%w: taskID is required", ErrInvalidArgument)
	}
	if len(id) > 128 {
		return "", fmt.Errorf("%w: taskID too long", ErrInvalidArgument)
	}
	return id, nil
}

// GetScheduledTasks lists Emby /ScheduledTasks preserving the raw task payload.
func (c *HTTPClient) GetScheduledTasks(ctx context.Context) ([]map[string]any, error) {
	if !c.Configured() {
		return nil, ErrNotConfigured
	}
	var out []map[string]any
	if err := c.doJSON(ctx, http.MethodGet, "/ScheduledTasks", nil, nil, true, &out); err != nil {
		return nil, err
	}
	if out == nil {
		return []map[string]any{}, nil
	}
	return out, nil
}

// GetScheduledTask retrieves a single Emby scheduled task including Triggers.
func (c *HTTPClient) GetScheduledTask(ctx context.Context, taskID string) (map[string]any, error) {
	if !c.Configured() {
		return nil, ErrNotConfigured
	}
	id, err := validateScheduledTaskID(taskID)
	if err != nil {
		return nil, err
	}
	var out map[string]any
	if err := c.doJSON(ctx, http.MethodGet, "/ScheduledTasks/"+url.PathEscape(id), nil, nil, true, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// StartScheduledTask asks Emby to run the scheduled task immediately.
func (c *HTTPClient) StartScheduledTask(ctx context.Context, taskID string) error {
	if !c.Configured() {
		return ErrNotConfigured
	}
	id, err := validateScheduledTaskID(taskID)
	if err != nil {
		return err
	}
	return c.doJSON(ctx, http.MethodPost, "/ScheduledTasks/Running/"+url.PathEscape(id), nil, nil, true, nil)
}

// StopScheduledTask cancels a running Emby scheduled task.
func (c *HTTPClient) StopScheduledTask(ctx context.Context, taskID string) error {
	if !c.Configured() {
		return ErrNotConfigured
	}
	id, err := validateScheduledTaskID(taskID)
	if err != nil {
		return err
	}
	return c.doJSON(ctx, http.MethodDelete, "/ScheduledTasks/Running/"+url.PathEscape(id), nil, nil, true, nil)
}

// UpdateScheduledTask writes back the full Emby task payload (with Triggers replaced).
func (c *HTTPClient) UpdateScheduledTask(ctx context.Context, taskID string, task map[string]any) error {
	if !c.Configured() {
		return ErrNotConfigured
	}
	id, err := validateScheduledTaskID(taskID)
	if err != nil {
		return err
	}
	return c.doJSON(ctx, http.MethodPut, "/ScheduledTasks/"+url.PathEscape(id), nil, task, true, nil)
}
