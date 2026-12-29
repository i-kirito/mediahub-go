package web

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/go-chi/chi/v5"

	"mediahub-go/internal/gateway/emby"
)

const (
	maxProxyImageBytes   = 8 << 20 // 8 MiB per proxied poster
	maxProxyCacheEntries = 512
	proxyCacheTTL        = 30 * time.Minute
	// unversionedImageCacheTTL bounds how long artwork without a ?v= cache
	// buster (library covers) is reused, so regenerated covers appear quickly.
	unversionedImageCacheTTL = 5 * time.Minute
	tmdbPosterMemCacheTTL    = 24 * time.Hour
	tmdbPosterDiskCacheTTL   = 7 * 24 * time.Hour
	tmdbPosterBrowserCache   = "private, max-age=604800, immutable"
	maxTMDBPosterDiskFiles   = 2000
	remoteMissTTL            = 10 * time.Minute
	maxRemoteMissEntries     = 512
	maxPWAIconUploadBytes    = 10 << 20 // 10 MiB
	defaultImageMaxWidth     = 600
	defaultImageQuality      = 85
	pwaConfigKVKey           = "pwa_config"
	defaultPWAAppName        = "用户中心 - MediaHub"
	defaultPWAAppShortName   = "用户中心"
	// defaultUserAvatarURL is the local fallback when a user has no uploaded
	// avatar and the media server has no user image. The legacy Python build
	// pointed at an external image host whose link later turned into a
	// placeholder SVG, so keep this served from our own static assets.
	defaultUserAvatarURL = "/static/img/avatar-default.svg"
	// mediaHubUserAgent identifies MediaHub-Go to media servers / image hosts;
	// Go's default Go-http-client UA is blocked by FBZ client admission rules.
	mediaHubUserAgent = "MediaHub-Go/2.1.0"
	// externalPosterBrowserUserAgent is sent to allowlisted external poster hosts
	// (such as Douban CDN) that reject non-browser user agents with HTTP 418.
	externalPosterBrowserUserAgent = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/126.0.0.0 Safari/537.36"
	doubanPosterReferer            = "https://movie.douban.com/"
	// fbzAvatarMissTTL caches explicit FBZ 404 avatar misses briefly so repeated
	// user list renders do not re-hit FBZ for accounts without custom avatars.
	fbzAvatarMissTTL     = 60 * time.Second
	maxAvatarMissEntries = 512
)

var (
	safeEmbyIDRe            = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,128}$`)
	safePWAIconIDRe         = regexp.MustCompile(`^custom_icon_[A-Za-z0-9_-]{1,64}$`)
	safePWAFileRe           = regexp.MustCompile(`^custom_icon_[A-Za-z0-9_-]{1,64}\.png$`)
	safeDoubanPosterHostRe  = regexp.MustCompile(`^img[1-9]\.doubanio\.com$`)
	safeDoubanPosterPathRe  = regexp.MustCompile(`(?i)^/view/photo/[A-Za-z0-9_-]{1,40}/public/p[0-9]{4,16}\.(jpg|jpeg|png|webp)$`)
	safeBangumiPosterPathRe = regexp.MustCompile(`(?i)^/pic/cover/[lcmsg]/[0-9a-f]{2}/[0-9a-f]{2}/[A-Za-z0-9_-]{4,80}\.(jpg|jpeg|png|webp)$`)
	allowedImgTypes         = map[string]string{
		"primary":  "Primary",
		"backdrop": "Backdrop",
		"thumb":    "Thumb",
		"banner":   "Banner",
		"logo":     "Logo",
		"art":      "Art",
		"disc":     "Disc",
	}
)

type cachedImage struct {
	contentType string
	body        []byte
	expiresAt   time.Time
}

type imageRenderParams struct {
	query string
	cache string
}

func parseImageRenderParams(r *http.Request) imageRenderParams {
	maxWidth := defaultImageMaxWidth
	if v, err := strconv.Atoi(strings.TrimSpace(r.URL.Query().Get("w"))); err == nil && v >= 64 && v <= 1200 {
		maxWidth = v
	}
	quality := defaultImageQuality
	if v, err := strconv.Atoi(strings.TrimSpace(r.URL.Query().Get("q"))); err == nil && v >= 30 && v <= 90 {
		quality = v
	}
	if maxWidth == defaultImageMaxWidth && quality == defaultImageQuality {
		return imageRenderParams{query: fmt.Sprintf("?maxWidth=%d&quality=%d", maxWidth, quality)}
	}
	return imageRenderParams{
		query: fmt.Sprintf("?maxWidth=%d&quality=%d&format=Webp", maxWidth, quality),
		cache: fmt.Sprintf(":w%dq%d", maxWidth, quality),
	}
}

type imageProxyCache struct {
	mu    sync.RWMutex
	items map[string]cachedImage
}

func newImageProxyCache() *imageProxyCache {
	return &imageProxyCache{items: make(map[string]cachedImage)}
}

func (c *imageProxyCache) get(key string) (cachedImage, bool) {
	c.mu.RLock()
	ent, ok := c.items[key]
	c.mu.RUnlock()
	if !ok || time.Now().After(ent.expiresAt) {
		return cachedImage{}, false
	}
	return ent, true
}

func (c *imageProxyCache) set(key string, img cachedImage) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.items) >= maxProxyCacheEntries {
		// Evict expired first, otherwise clear half to stay bounded.
		now := time.Now()
		for k, v := range c.items {
			if now.After(v.expiresAt) {
				delete(c.items, k)
			}
		}
		if len(c.items) >= maxProxyCacheEntries {
			n := 0
			for k := range c.items {
				delete(c.items, k)
				n++
				if n >= maxProxyCacheEntries/2 {
					break
				}
			}
		}
	}
	c.items[key] = img
}

func (c *imageProxyCache) clear() int {
	c.mu.Lock()
	n := len(c.items)
	c.items = make(map[string]cachedImage)
	c.mu.Unlock()
	return n
}

type pwaConfigState struct {
	DefaultIcon  string `json:"default_icon"`
	AppName      string `json:"app_name"`
	AppShortName string `json:"app_short_name"`
}

type pwaIconInfo struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	URL  string `json:"url"`
}

type proxyPWAHandler struct {
	deps         Dependencies
	portalOnly   bool
	cache        *imageProxyCache
	httpClient   *http.Client
	remoteImages *http.Client
	imageGate    chan struct{}
	imageMu      sync.Mutex
	imageFlights map[string]*imageFlight

	// Remote image single-flight deduplication, bounded 404 negative cache,
	// and persistent TMDB poster disk-cache pruning lock.
	remoteMu      sync.Mutex
	remoteFlights map[string]*imageFlight
	remoteMisses  map[string]time.Time
	diskCacheMu   sync.Mutex

	pwaMu  sync.RWMutex
	pwaCfg pwaConfigState

	// smart_image title resolution cache: stale Emby item IDs from history are
	// mapped to current library items by title, which is expensive to query
	// repeatedly (FBZ aggregation searches are slow).
	smartMu   sync.Mutex
	smartIDs  map[string]smartTitleTarget
	smartGate chan struct{}

	// Short-TTL negative cache for explicit FBZ 404 avatar misses.
	avatarMissMu sync.Mutex
	avatarMisses map[string]time.Time
}

// smartTitleTarget caches which Emby item a historical title resolves to.
type smartTitleTarget struct {
	id        string
	expiresAt time.Time
}

func newProxyPWAHandler(deps Dependencies) *proxyPWAHandler {
	var proxyURL string
	if deps.Config != nil {
		proxyURL = strings.TrimSpace(deps.Config.ProxyURL)
	}
	h := &proxyPWAHandler{
		deps:         deps,
		cache:         newImageProxyCache(),
		imageGate:     make(chan struct{}, 8),
		imageFlights:  make(map[string]*imageFlight),
		remoteFlights: make(map[string]*imageFlight),
		remoteMisses:  make(map[string]time.Time),
		smartIDs:      make(map[string]smartTitleTarget),
		smartGate:    make(chan struct{}, 6),
		avatarMisses: make(map[string]time.Time),
		httpClient:   newImageClient(nil),
		remoteImages: newRemoteImageClient(proxyURL),
		pwaCfg: pwaConfigState{
			DefaultIcon:  "default",
			AppName:      defaultPWAAppName,
			AppShortName: defaultPWAAppShortName,
		},
	}
	h.loadPWAConfig(context.Background())
	return h
}

func newImageClient(transport http.RoundTripper) *http.Client {
	return &http.Client{
		Timeout:   15 * time.Second,
		Transport: transport,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func newRemoteImageClient(proxyURL string) *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.MaxIdleConns = 64
	transport.MaxIdleConnsPerHost = 24
	transport.MaxConnsPerHost = 24
	transport.IdleConnTimeout = 90 * time.Second
	transport.Proxy = nil
	if proxyURL != "" {
		// The configured proxy is trusted to resolve the exact allowlisted host.
		proxy, err := url.Parse(proxyURL)
		if err != nil || proxy.Hostname() == "" ||
			(proxy.Scheme != "http" && proxy.Scheme != "https" && proxy.Scheme != "socks5" && proxy.Scheme != "socks5h") {
			transport.Proxy = func(*http.Request) (*url.URL, error) {
				return nil, fmt.Errorf("invalid remote image proxy URL")
			}
		} else {
			transport.Proxy = http.ProxyURL(proxy)
		}
	} else {
		// Inspect the resolved address at dial time so a private DNS answer
		// cannot turn even an allowlisted host into a local request.
		dialer := &net.Dialer{KeepAlive: 30 * time.Second, Control: guardRemoteImageDial}
		transport.DialContext = dialer.DialContext
	}
	return newImageClient(transport)
}

var remoteImageBlockedPrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("64:ff9b::/96"),
	netip.MustParsePrefix("2002::/16"),
}

func guardRemoteImageDial(_, addr string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return err
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return err
	}
	ip = ip.Unmap()
	if !ip.IsGlobalUnicast() || ip.IsPrivate() {
		return fmt.Errorf("remote image resolved to a non-public address")
	}
	for _, prefix := range remoteImageBlockedPrefixes {
		if prefix.Contains(ip) {
			return fmt.Errorf("remote image resolved to a non-public address")
		}
	}
	return nil
}

func (h *proxyPWAHandler) mountPublicRoutes(r chi.Router) {
	// Emby image proxy routes (SSRF-safe: strictly validated IDs, EmbyHost only).
	r.Get("/api/proxy/image/{item_id}/{img_type}", h.handleProxyItemImage)
	r.Get("/api/proxy/smart_image", h.handleProxySmartImage)
	r.Get("/api/proxy/user_image", h.handleProxyUserImageQuery)
	r.Get("/api/proxy/user_image/{user_id}", h.handleProxyUserImagePath)
	r.Get("/api/library/image/{item_id}", h.handleLibraryImage)
	r.Get("/api/gaps/poster/{item_id}", h.handleGapPoster)

	// PWA public read routes (safe on both Main and Portal).
	r.Get("/api/pwa/config", h.handlePWAConfig)
	r.Get("/api/pwa/icons", h.handlePWAIcons)
	r.Get("/api/pwa/manifest.json", h.handlePWAManifest)
	r.Get("/api/pwa/icon/{filename}", h.handlePWAGetIcon)
	r.Get("/api/pwa/user_icon", h.handlePWAUserIcon)
	r.Post("/api/pwa/set_user_icon", h.handlePWASetUserIcon)

	// Standard PWA/manifest/icon routes.
	r.Get("/manifest.json", h.handleMainManifest)
	r.Get("/request_manifest.json", func(w http.ResponseWriter, req *http.Request) {
		http.Redirect(w, req, "/api/pwa/manifest.json", http.StatusTemporaryRedirect)
	})
	r.Get("/favicon.ico", func(w http.ResponseWriter, req *http.Request) {
		http.Redirect(w, req, "/static/img/logo-app.png", http.StatusFound)
	})
	r.Get("/apple-touch-icon.png", func(w http.ResponseWriter, req *http.Request) {
		http.Redirect(w, req, "/static/img/logo-app.png", http.StatusFound)
	})
}

func (h *proxyPWAHandler) mountAdminRoutes(admin chi.Router) {
	admin.Get("/api/library/open/{item_id}", h.handleLibraryOpen)
	admin.Get("/api/proxy/tmdb_poster", h.handleProxyTMDBPoster)
	admin.Get("/api/proxy/external_poster", h.handleProxyExternalPoster)
	admin.Post("/api/proxy/clear_cache", h.handleClearProxyCache)
	admin.Post("/api/pwa/set_default_icon", h.handlePWASetDefaultIcon)
	admin.Post("/api/pwa/set_app_name", h.handlePWASetAppName)
	admin.Post("/api/pwa/upload_icon", h.handlePWAUploadIcon)
	admin.Delete("/api/pwa/delete_icon/{icon_id}", h.handlePWADeleteIcon)
}

func normalizeExternalPosterURL(raw string) (canonicalURL, referer, userAgent string, ok bool) {
	s := strings.TrimSpace(raw)
	var afterScheme string
	var isHTTP bool
	switch {
	case strings.HasPrefix(s, "https://"):
		afterScheme = strings.TrimPrefix(s, "https://")
	case strings.HasPrefix(s, "http://"):
		afterScheme = strings.TrimPrefix(s, "http://")
		isHTTP = true
	default:
		return "", "", "", false
	}
	if strings.ContainsAny(s, "?#\\@% \t\r\n") {
		return "", "", "", false
	}
	if afterScheme == "" || strings.Contains(afterScheme, "//") || strings.Contains(afterScheme, "..") {
		return "", "", "", false
	}
	u, err := url.Parse(s)
	if err != nil || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.RawPath != "" {
		return "", "", "", false
	}
	if (isHTTP && u.Scheme != "http") || (!isHTTP && u.Scheme != "https") {
		return "", "", "", false
	}
	if strings.HasSuffix(u.Host, ":") {
		return "", "", "", false
	}
	port := u.Port()
	host := strings.ToLower(u.Hostname())
	path := u.Path
	if host == "" || path == "" || strings.Contains(path, "..") || strings.Contains(path, "//") || strings.Contains(path, "\\") {
		return "", "", "", false
	}
	if isHTTP {
		if (port != "" && port != "80") || host != "lain.bgm.tv" || !safeBangumiPosterPathRe.MatchString(path) {
			return "", "", "", false
		}
		return "https://" + host + path, "", "", true
	}
	if port != "" && port != "443" {
		return "", "", "", false
	}
	if safeDoubanPosterHostRe.MatchString(host) && safeDoubanPosterPathRe.MatchString(path) {
		return "https://" + host + path, doubanPosterReferer, externalPosterBrowserUserAgent, true
	}
	if host == "lain.bgm.tv" && safeBangumiPosterPathRe.MatchString(path) {
		return "https://" + host + path, "", "", true
	}
	return "", "", "", false
}

func (h *proxyPWAHandler) handleProxyTMDBPoster(w http.ResponseWriter, r *http.Request) {
	posterPath := strings.TrimSpace(r.URL.Query().Get("path"))
	if !safeTMDBPosterPathRe.MatchString(posterPath) {
		http.Error(w, "invalid poster path", http.StatusBadRequest)
		return
	}
	size := strings.TrimSpace(r.URL.Query().Get("size"))
	if size == "" {
		size = "w185"
	} else if size != "w185" && size != "w342" {
		http.Error(w, "invalid poster size", http.StatusBadRequest)
		return
	}
	imageURL := "https://image.tmdb.org/t/p/" + size + posterPath
	diskPath, _ := h.tmdbPosterDiskFilePath(size, posterPath)
	status := h.proxyRemoteImageWithOptions(w, r, "tmdb-poster:"+size+":"+posterPath, imageURL, remoteImageOptions{
		memTTL:           tmdbPosterMemCacheTTL,
		cacheControl:     tmdbPosterBrowserCache,
		diskPath:         diskPath,
		negativeCache404: true,
	})
	if status != http.StatusOK {
		w.Header().Set("Cache-Control", "no-store")
		http.NotFound(w, r)
	}
}

func (h *proxyPWAHandler) handleProxyExternalPoster(w http.ResponseWriter, r *http.Request) {
	rawURL := strings.TrimSpace(r.URL.Query().Get("url"))
	canonicalURL, referer, userAgent, ok := normalizeExternalPosterURL(rawURL)
	if !ok {
		http.Error(w, "invalid poster url", http.StatusBadRequest)
		return
	}
	diskPath, _ := h.externalPosterDiskFilePath(canonicalURL)
	status := h.proxyRemoteImageWithOptions(w, r, "ext-poster:"+canonicalURL, canonicalURL, remoteImageOptions{
		memTTL:           tmdbPosterMemCacheTTL,
		cacheControl:     tmdbPosterBrowserCache,
		diskPath:         diskPath,
		negativeCache404: true,
		referer:          referer,
		userAgent:        userAgent,
	})
	if status != http.StatusOK {
		w.Header().Set("Cache-Control", "no-store")
		http.NotFound(w, r)
	}
}

// ---------------- Image Proxy (strict Emby-host SSRF protection) ----------------

func (h *proxyPWAHandler) embyBaseAndKey() (string, string, bool) {
	if h.deps.Config == nil {
		return "", "", false
	}
	rawHost := strings.TrimSpace(h.deps.Config.EmbyHost)
	if rawHost == "" {
		return "", "", false
	}
	u, err := url.Parse(rawHost)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", "", false
	}
	return strings.TrimRight(u.String(), "/"), strings.TrimSpace(h.deps.Config.EmbyAPIKey), true
}

type imageFlight struct {
	done    chan struct{}
	cancel  context.CancelFunc
	waiters int
	image   cachedImage
	status  int
}

func (h *proxyPWAHandler) proxyEmbyImage(w http.ResponseWriter, r *http.Request, cacheKey, embyRelPath string) bool {
	return h.proxyEmbyImageStatus(w, r, cacheKey, embyRelPath) == http.StatusOK
}

func (h *proxyPWAHandler) proxyEmbyImageStatus(w http.ResponseWriter, r *http.Request, key, path string) int {
	if r.Context().Err() != nil {
		return 0
	}
	cacheTTL, cacheControl := proxyCacheTTL, "public, max-age=86400"
	versionedGap := strings.HasPrefix(key, "gap-poster:") && safeEmbyIDRe.MatchString(strings.TrimSpace(r.URL.Query().Get("tag")))
	if strings.TrimSpace(r.URL.Query().Get("v")) == "" && !versionedGap {
		cacheTTL, cacheControl = unversionedImageCacheTTL, "public, max-age=300"
		key = "unversioned:" + key
	}
	if strings.Contains(key, ":admin:") {
		cacheControl = "private, max-age=300"
	}
	h.imageMu.Lock()
	if img, ok := h.cache.get(key); ok {
		h.imageMu.Unlock()
		writeProxyImage(w, img, "HIT", cacheControl)
		return http.StatusOK
	}
	flight := h.imageFlights[key]
	if flight == nil {
		ctx, cancel := context.WithCancel(context.WithoutCancel(r.Context()))
		flight = &imageFlight{done: make(chan struct{}), cancel: cancel}
		h.imageFlights[key] = flight
		go func() {
			defer cancel()
			img, status := h.fetchProxyImage(ctx, path)
			h.imageMu.Lock()
			if h.imageFlights[key] == flight {
				if status == http.StatusOK {
					img.expiresAt = time.Now().Add(cacheTTL)
					h.cache.set(key, img)
				}
				delete(h.imageFlights, key)
			}
			flight.image, flight.status = img, status
			close(flight.done)
			h.imageMu.Unlock()
		}()
	}
	flight.waiters++
	h.imageMu.Unlock()

	select {
	case <-r.Context().Done():
		h.imageMu.Lock()
		flight.waiters--
		if flight.waiters == 0 && h.imageFlights[key] == flight {
			delete(h.imageFlights, key)
			flight.cancel()
		}
		h.imageMu.Unlock()
		return 0
	case <-flight.done:
		if r.Context().Err() != nil {
			return 0
		}
		if flight.status == http.StatusOK {
			writeProxyImage(w, flight.image, "MISS", cacheControl)
		}
		return flight.status
	}
}

func writeProxyImage(w http.ResponseWriter, img cachedImage, cache, cacheControl string) {
	w.Header().Set("Content-Type", img.contentType)
	w.Header().Set("Cache-Control", cacheControl)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
	if cache != "" {
		w.Header().Set("X-Proxy-Cache", cache)
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(img.body)
}

func (h *proxyPWAHandler) fetchProxyImage(ctx context.Context, path string) (cachedImage, int) {
	select {
	case h.imageGate <- struct{}{}:
		defer func() { <-h.imageGate }()
	case <-ctx.Done():
		return cachedImage{}, 0
	}
	baseURL, apiKey, ok := h.embyBaseAndKey()
	if !ok {
		return cachedImage{}, 0
	}
	ctx, cancel := context.WithTimeout(ctx, h.httpClient.Timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+path, nil)
	if err != nil {
		return cachedImage{}, 0
	}
	req.Header.Set("User-Agent", mediaHubUserAgent)
	if apiKey != "" {
		req.Header.Set("X-Emby-Token", apiKey)
	}
	resp, err := h.httpClient.Do(req)
	if err != nil {
		return cachedImage{}, 0
	}
	switch resp.StatusCode {
	case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther, http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
		location := resp.Header.Get("Location")
		resp.Body.Close()
		if img, ok := h.fetchRemoteImage(ctx, location); ok {
			return img, http.StatusOK
		}
		return cachedImage{}, resp.StatusCode
	}
	defer resp.Body.Close()
	return readProxyImage(resp)
}

func readProxyImage(resp *http.Response) (cachedImage, int) {
	if resp.StatusCode != http.StatusOK {
		return cachedImage{}, resp.StatusCode
	}
	ct := proxyImageMediaType(resp.Header.Get("Content-Type"))
	if ct == "" {
		return cachedImage{}, 0
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxProxyImageBytes+1))
	if err != nil || len(body) > maxProxyImageBytes || !matchesProxyImageType(ct, body) {
		return cachedImage{}, 0
	}
	return cachedImage{contentType: ct, body: body}, http.StatusOK
}

func proxyImageMediaType(raw string) string {
	ct, _, err := mime.ParseMediaType(raw)
	if err != nil {
		return ""
	}
	switch ct {
	case "image/jpeg", "image/png", "image/webp", "image/gif", "image/avif", "image/bmp":
		return ct
	}
	return ""
}

func matchesProxyImageType(ct string, body []byte) bool {
	if http.DetectContentType(body) == ct {
		return true
	}
	// Go's sniffer does not recognize AVIF. Inspect its first FileTypeBox
	// for an AVIF major or compatible brand and skip the minor version.
	if ct != "image/avif" || len(body) < 16 || string(body[4:8]) != "ftyp" {
		return false
	}
	size := binary.BigEndian.Uint32(body[:4])
	if size < 16 || uint64(size) > uint64(len(body)) || size%4 != 0 {
		return false
	}
	if brand := string(body[8:12]); brand == "avif" || brand == "avis" {
		return true
	}
	for offset := uint32(16); offset < size; offset += 4 {
		if brand := string(body[offset : offset+4]); brand == "avif" || brand == "avis" {
			return true
		}
	}
	return false
}

func (h *proxyPWAHandler) handleProxyItemImage(w http.ResponseWriter, r *http.Request) {
	itemID := strings.TrimSpace(chi.URLParam(r, "item_id"))
	rawType := strings.ToLower(strings.TrimSpace(chi.URLParam(r, "img_type")))
	if !safeEmbyIDRe.MatchString(itemID) {
		http.Error(w, "invalid item_id", http.StatusBadRequest)
		return
	}
	imgType, ok := allowedImgTypes[rawType]
	if !ok {
		http.Error(w, "invalid img_type", http.StatusBadRequest)
		return
	}
	tag := strings.TrimSpace(r.URL.Query().Get("v"))
	render := parseImageRenderParams(r)
	rel := fmt.Sprintf("/Items/%s/Images/%s%s", url.PathEscape(itemID), imgType, render.query)
	if tag != "" && safeEmbyIDRe.MatchString(tag) {
		rel += "&tag=" + url.QueryEscape(tag)
	}
	if !h.proxyEmbyImage(w, r, "item:"+itemID+":"+imgType+":"+tag+render.cache, rel) {
		// Missing artwork is common for stale library rows. Redirect to the local
		// placeholder so browsers do not retry a 404 and delay the rest of the page.
		http.Redirect(w, r, "/static/img/logo-app-320.png", http.StatusFound)
	}
}

func (h *proxyPWAHandler) handleGapPoster(w http.ResponseWriter, r *http.Request) {
	itemID := strings.TrimSpace(chi.URLParam(r, "item_id"))
	if itemID == "" || !safeEmbyIDRe.MatchString(itemID) {
		http.NotFound(w, r)
		return
	}
	render := imageRenderParams{query: "?maxWidth=300&quality=78", cache: ":w300q78"}
	tag := strings.TrimSpace(r.URL.Query().Get("tag"))
	if safeEmbyIDRe.MatchString(tag) {
		render.query += "&tag=" + url.QueryEscape(tag)
		render.cache += ":" + tag
	}
	rel := fmt.Sprintf("/Items/%s/Images/Primary%s", url.PathEscape(itemID), render.query)
	status := h.proxyEmbyImageStatus(w, r, "gap-poster:"+itemID+render.cache, rel)
	if status == http.StatusOK {
		return
	}
	name := strings.TrimSpace(r.URL.Query().Get("name"))
	tmdbID := strings.TrimSpace(r.URL.Query().Get("tmdb_id"))
	fallback := imageRenderParams{query: "?maxWidth=300&quality=78", cache: ":w300q78"}
	if status == http.StatusNotFound && r.Context().Err() == nil && (name != "" || tmdbID != "") &&
		h.trySmartImageFallbackWithHint(w, r, itemID, "Primary", name, tmdbID, "Series", fallback) {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, "/static/img/logo-app.png", http.StatusFound)
}

func (h *proxyPWAHandler) handleLibraryImage(w http.ResponseWriter, r *http.Request) {
	itemID := strings.TrimSpace(chi.URLParam(r, "item_id"))
	if !safeEmbyIDRe.MatchString(itemID) {
		http.Error(w, "invalid item_id", http.StatusBadRequest)
		return
	}
	render := parseImageRenderParams(r)
	rel := fmt.Sprintf("/Items/%s/Images/Primary%s", url.PathEscape(itemID), render.query)
	status := h.proxyEmbyImageStatus(w, r, "item:"+itemID+":Primary:"+render.cache, rel)
	if status == http.StatusOK {
		return
	}
	name := strings.TrimSpace(r.URL.Query().Get("name"))
	tmdbID := strings.TrimSpace(r.URL.Query().Get("tmdb_id"))
	mediaType := strings.TrimSpace(r.URL.Query().Get("media_type"))
	if status == http.StatusNotFound && r.Context().Err() == nil && (name != "" || tmdbID != "") &&
		h.trySmartImageFallbackWithOptions(w, r, itemID, "Primary", name, tmdbID, mediaType, render, h.isAdminViewer(r)) {
		return
	}
	http.Redirect(w, r, "/static/img/logo-app-320.png", http.StatusFound)
}

func (h *proxyPWAHandler) isAdminViewer(r *http.Request) bool {
	if h == nil || h.portalOnly || h.deps.Auth == nil || r == nil {
		return false
	}
	p, err := h.deps.Auth.AuthenticateRequest(r)
	if err != nil || p == nil {
		return false
	}
	return p.IsAdmin() || strings.EqualFold(strings.TrimSpace(p.Role), "sub_admin") || strings.EqualFold(strings.TrimSpace(p.Role), "subadmin") || len(p.Permissions) > 0
}

// handleLibraryOpen resolves an item ID (which may be an Episode UUID or a
// stale pre-migration UUID) against the live Emby/FBZ server and redirects to
// the exact web UI detail page (or FBZ search when the item no longer exists).
func (h *proxyPWAHandler) handleLibraryOpen(w http.ResponseWriter, r *http.Request) {
	itemID := strings.TrimSpace(chi.URLParam(r, "item_id"))
	if !safeEmbyIDRe.MatchString(itemID) {
		http.Error(w, "invalid item_id", http.StatusBadRequest)
		return
	}

	style := EmbyLinkStyleEmby
	if h.deps.Templates != nil {
		style = h.deps.Templates.EmbyLinkStyleValue()
	}
	if h.deps.DB != nil && h.deps.DB.MediaHub != nil && h.deps.DB.MediaHub.Reader != nil {
		if st := StoredMediaServerType(r.Context(), h.deps.DB.MediaHub.Reader); st != "" {
			if st == "fbz" {
				style = EmbyLinkStyleFBZ
			} else {
				style = EmbyLinkStyleEmby
			}
		}
	}

	rawBase := ""
	if h.deps.Templates != nil {
		rawBase = h.deps.Templates.EmbyLinkBase()
	}
	if rawBase == "" && h.deps.Config != nil {
		rawBase = NormalizeEmbyLinkBase(strings.TrimSpace(h.deps.Config.EmbyPublicURL))
		if rawBase == "" {
			rawBase = NormalizeEmbyLinkBase(strings.TrimSpace(h.deps.Config.EmbyHost))
		}
	}
	base := resolveRequestHostAwareFBZBase(r, rawBase, style)
	if base == "" {
		http.NotFound(w, r)
		return
	}

	name := strings.TrimSpace(r.URL.Query().Get("name"))
	tmdbID := strings.TrimSpace(r.URL.Query().Get("tmdb_id"))
	mediaType := strings.TrimSpace(r.URL.Query().Get("media_type"))
	serverID := strings.TrimSpace(r.URL.Query().Get("server_id"))
	if serverID != "" && !safeEmbyIDRe.MatchString(serverID) {
		serverID = ""
	}

	buildDest := func(id, itemType string) string {
		dest := BuildEmbyItemURL(style, base, id, itemType)
		if dest != "" && style != EmbyLinkStyleFBZ && serverID != "" {
			dest += "&serverId=" + url.QueryEscape(serverID)
		}
		return dest
	}

	w.Header().Set("Cache-Control", "no-store")
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()

	isResolveOnly := strings.EqualFold(itemID, "resolve") || strings.EqualFold(itemID, "lookup")

	// 1. Live lookup by item_id: for FBZ Episode/Season items, jump to the parent
	// Series page (/tv/{seriesId}) so the SPA renders full series/season context
	// rather than failing on an episode UUID.
	if h.deps.Emby != nil && h.deps.Emby.Configured() {
		if !isResolveOnly {
			if detail, err := h.deps.Emby.GetItemDetail(ctx, itemID); err == nil && detail != nil && strings.TrimSpace(detail.ID) != "" {
				targetID := strings.TrimSpace(detail.ID)
				targetType := strings.TrimSpace(detail.Type)
				if style == EmbyLinkStyleFBZ {
					switch strings.ToLower(targetType) {
					case "episode":
						if sid := strings.TrimSpace(detail.SeriesID); sid != "" && safeEmbyIDRe.MatchString(sid) {
							targetID = sid
							targetType = "Series"
						}
					case "season":
						if sid := strings.TrimSpace(detail.SeriesID); sid != "" && safeEmbyIDRe.MatchString(sid) {
							targetID = sid
							targetType = "Series"
						} else if pid := strings.TrimSpace(detail.ParentID); pid != "" && safeEmbyIDRe.MatchString(pid) {
							targetID = pid
							targetType = "Series"
						}
					}
				}
				if dest := buildDest(targetID, targetType); dest != "" {
					http.Redirect(w, r, dest, http.StatusFound)
					return
				}
			}
		}

		// 2. Stale UUID / resolve-by-metadata fallback:
		// resolve live FBZ/Emby item by TMDB ID + title.
		cleanName := smartTitleKey(name)
		if cleanName != "" || tmdbID != "" {
			if liveID, liveType, ok := h.resolveOpenTarget(ctx, cleanName, tmdbID, mediaType); ok {
				if dest := buildDest(liveID, liveType); dest != "" {
					http.Redirect(w, r, dest, http.StatusFound)
					return
				}
			}
			// 3. Item not found by ID or title: redirect to media-server search
			// instead of a dead 404 detail page.
			if cleanName != "" {
				if style == EmbyLinkStyleFBZ {
					http.Redirect(w, r, strings.TrimRight(base, "/")+"/search?q="+url.QueryEscape(cleanName), http.StatusFound)
					return
				}
				http.Redirect(w, r, strings.TrimRight(base, "/")+"/web/index.html#!/search?query="+url.QueryEscape(cleanName), http.StatusFound)
				return
			}
		}
	}

	if isResolveOnly {
		if cleanName := smartTitleKey(name); cleanName != "" {
			if style == EmbyLinkStyleFBZ {
				http.Redirect(w, r, strings.TrimRight(base, "/")+"/search?q="+url.QueryEscape(cleanName), http.StatusFound)
				return
			}
			http.Redirect(w, r, strings.TrimRight(base, "/")+"/web/index.html#!/search?query="+url.QueryEscape(cleanName), http.StatusFound)
			return
		}
		http.NotFound(w, r)
		return
	}

	if dest := buildDest(itemID, mediaType); dest != "" {
		http.Redirect(w, r, dest, http.StatusFound)
		return
	}
	http.NotFound(w, r)
}

// resolveOpenTarget finds a live Emby/FBZ item ID + Type matching title/TMDB ID
// for admin jump links (no adult title block since caller is authenticated admin).
func (h *proxyPWAHandler) resolveOpenTarget(ctx context.Context, cleanName, tmdbID, preferredType string) (string, string, bool) {
	if h.deps.Emby == nil || !h.deps.Emby.Configured() || cleanName == "" {
		return "", "", false
	}
	pref := strings.ToLower(strings.TrimSpace(preferredType))
	wantSeries := pref == "series" || pref == "episode" || pref == "tv" || pref == "season"
	wantMovie := pref == "movie"
	wantBoxSet := pref == "boxset" || pref == "collection"

	includeTypes := []string{"Series", "Movie"}
	if wantBoxSet {
		includeTypes = []string{"BoxSet", "Movie", "Series"}
	}

	searchTerms := []string{cleanName}
	asciiName := strings.NewReplacer("：", ":", "；", ";", "（", "(", "）", ")").Replace(cleanName)
	if asciiName != cleanName {
		searchTerms = append(searchTerms, asciiName)
	}

	lowerClean := strings.ToLower(strings.TrimSpace(cleanName))
	lowerASCII := strings.ToLower(strings.TrimSpace(asciiName))

	for _, term := range searchTerms {
		items, err := h.deps.Emby.QueryItems(ctx, emby.ItemQueryOptions{
			SearchTerm:   term,
			IncludeTypes: includeTypes,
			Recursive:    true,
			Limit:        10,
			Fields:       "Path,ParentId,SeriesId,SeriesName,ProviderIds",
		})
		if err != nil || len(items) == 0 {
			continue
		}
		bestID := ""
		bestType := ""
		bestScore := -1
		for _, it := range items {
			id := strings.TrimSpace(it.ID)
			if id == "" || !safeEmbyIDRe.MatchString(id) {
				continue
			}
			itemType := strings.TrimSpace(it.Type)
			lowerType := strings.ToLower(itemType)
			score := 0
			if tmdbID != "" && strings.EqualFold(strings.TrimSpace(embyItemTMDB(it)), tmdbID) {
				score += 100
			}
			itNameLower := strings.ToLower(strings.TrimSpace(it.Name))
			if itNameLower == lowerClean || itNameLower == lowerASCII {
				score += 40
			} else if strings.HasPrefix(itNameLower, lowerClean) || strings.HasPrefix(itNameLower, lowerASCII) {
				score += 10
			}
			if wantSeries && lowerType == "series" {
				score += 25
			} else if wantMovie && lowerType == "movie" {
				score += 25
			} else if wantBoxSet && lowerType == "boxset" {
				score += 25
			}
			if score > bestScore {
				bestScore = score
				bestID = id
				bestType = itemType
			}
		}
		if bestID != "" {
			return bestID, bestType, true
		}
	}
	return "", "", false
}

// resolveRequestHostAwareFBZBase mirrors frontend emby-links.js host-aware apex
// rewriting so server-side redirects match the browser's current domain.
func resolveRequestHostAwareFBZBase(r *http.Request, rawBase string, style EmbyLinkStyle) string {
	normalized := NormalizeEmbyLinkBase(rawBase)
	if normalized == "" {
		return ""
	}
	parsed, err := url.Parse(normalized)
	if err != nil || parsed.Hostname() == "" {
		return normalized
	}
	targetHost := strings.ToLower(parsed.Hostname())
	isFBZTarget := style == EmbyLinkStyleFBZ || strings.Contains(targetHost, "fbz")
	if !isFBZTarget || r == nil {
		return normalized
	}
	reqHost := strings.TrimSpace(r.Header.Get("X-Forwarded-Host"))
	if reqHost == "" {
		reqHost = strings.TrimSpace(r.Host)
	}
	if comma := strings.IndexByte(reqHost, ','); comma > 0 {
		reqHost = strings.TrimSpace(reqHost[:comma])
	}
	if u, err := url.Parse("https://" + reqHost); err == nil && u.Hostname() != "" {
		reqHost = strings.ToLower(u.Hostname())
	} else {
		reqHost = strings.ToLower(reqHost)
	}
	if reqHost == "" {
		return normalized
	}
	isPrivate := func(host string) bool {
		return host == "localhost" ||
			strings.HasPrefix(host, "127.") ||
			strings.HasPrefix(host, "10.") ||
			strings.HasPrefix(host, "192.168.") ||
			strings.HasPrefix(host, "172.16.") || strings.HasPrefix(host, "172.17.") ||
			strings.HasPrefix(host, "172.18.") || strings.HasPrefix(host, "172.19.") ||
			strings.HasPrefix(host, "172.2") || strings.HasPrefix(host, "172.30.") || strings.HasPrefix(host, "172.31.")
	}
	apexOf := func(host string) string {
		parts := strings.Split(host, ".")
		if len(parts) < 2 {
			return ""
		}
		return parts[len(parts)-2] + "." + parts[len(parts)-1]
	}
	if isPrivate(reqHost) {
		return normalized
	}
	pageApex := apexOf(reqHost)
	targetApex := apexOf(targetHost)
	if pageApex != "" && (isPrivate(targetHost) || (targetApex != "" && targetApex != pageApex && strings.HasPrefix(targetHost, "fbz."))) {
		return "https://fbz." + pageApex
	}
	return normalized
}

func (h *proxyPWAHandler) handleProxySmartImage(w http.ResponseWriter, r *http.Request) {
	itemID := strings.TrimSpace(r.URL.Query().Get("item_id"))
	if itemID == "" || itemID == "undefined" || itemID == "null" || !safeEmbyIDRe.MatchString(itemID) {
		http.Redirect(w, r, "/static/img/logo-app.png", http.StatusFound)
		return
	}
	rawType := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("type")))
	imgType, ok := allowedImgTypes[rawType]
	if !ok {
		imgType = "Primary"
	}
	name := strings.TrimSpace(r.URL.Query().Get("name"))
	if isAdultTitleOrCode(name) {
		http.NotFound(w, r)
		return
	}
	render := parseImageRenderParams(r)
	rel := fmt.Sprintf("/Items/%s/Images/%s%s", url.PathEscape(itemID), imgType, render.query)
	if h.proxyEmbyImage(w, r, "smart:"+itemID+":"+imgType+render.cache, rel) {
		return
	}
	// Legacy Python fallback: resolve a real item by title (Emby search, then TMDB).
	if h.trySmartImageFallback(w, r, itemID, imgType, name, render) {
		return
	}
	http.NotFound(w, r)
}

// smartTitleCacheTTL keeps title->item resolutions far longer than poster bytes
// so sibling episodes of the same series never re-run an Emby search.
const smartTitleCacheTTL = 6 * time.Hour

// trySmartImageFallback mirrors legacy proxy_smart_image's title fallback for stale
// or missing Emby item IDs (e.g. heavily watched historical rows).
//
// FBZ aggregation answers Series/Movie searches in ~150ms but Episode searches in
// 1.2-2.6s, so the fast series/movie pass runs first and the episode pass is only
// used as a last resort. Resolutions are cached per cleaned title, and concurrent
// Emby queries are bounded so a ranking page with dozens of posters cannot
// saturate the aggregator (which used to make every poster time out to a logo).
func (h *proxyPWAHandler) trySmartImageFallback(w http.ResponseWriter, r *http.Request, itemID, imgType, name string, render imageRenderParams) bool {
	return h.trySmartImageFallbackWithHint(w, r, itemID, imgType, name, "", "", render)
}

func (h *proxyPWAHandler) trySmartImageFallbackWithHint(w http.ResponseWriter, r *http.Request, itemID, imgType, name, tmdbID, preferredType string, render imageRenderParams) bool {
	return h.trySmartImageFallbackWithOptions(w, r, itemID, imgType, name, tmdbID, preferredType, render, false)
}

func (h *proxyPWAHandler) trySmartImageFallbackWithOptions(w http.ResponseWriter, r *http.Request, itemID, imgType, name, tmdbID, preferredType string, render imageRenderParams, allowAdminItems bool) bool {
	if !allowAdminItems && isAdultTitleOrCode(name) {
		return false
	}
	cleanName := smartTitleKey(name)
	if cleanName == "" || (!allowAdminItems && isAdultTitleOrCode(cleanName)) {
		return false
	}
	cleanTMDB := strings.TrimSpace(tmdbID)
	pref := strings.ToLower(strings.TrimSpace(preferredType))
	cachePrefix := ""
	if allowAdminItems {
		cachePrefix = "admin:"
	}
	cacheKey := cachePrefix + cleanName
	if pref != "" {
		cacheKey = cachePrefix + pref + "|" + cleanName
	}
	if cleanTMDB != "" {
		cacheKey = cacheKey + "|tmdb:" + cleanTMDB
	}

	serveKeyItem := itemID
	if allowAdminItems {
		serveKeyItem = "admin:" + itemID
	}
	if id, ok := h.cachedSmartTarget(cacheKey); ok && h.serveSmartTarget(w, r, serveKeyItem, id, imgType, render) {
		return true
	}
	if cacheKey != cachePrefix+cleanName {
		if id, ok := h.cachedSmartTarget(cachePrefix + cleanName); ok && h.serveSmartTarget(w, r, serveKeyItem, id, imgType, render) {
			return true
		}
	}

	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()

	if id, ok := h.resolveSmartTargetWithOptions(ctx, cleanName, cleanTMDB, pref, allowAdminItems); ok {
		h.storeSmartTarget(cacheKey, id)
		if h.serveSmartTarget(w, r, serveKeyItem, id, imgType, render) {
			return true
		}
	}

	if h.deps.TMDB != nil && h.deps.TMDB.Configured() {
		resp, err := h.deps.TMDB.SearchMulti(ctx, cleanName, 1)
		if err == nil && resp != nil {
			for _, res := range resp.Results {
				if !allowAdminItems && isAdultTitleOrCode(res.DisplayTitle()) {
					continue
				}
				path := strings.TrimSpace(res.PosterPath)
				if strings.EqualFold(imgType, "Backdrop") && strings.TrimSpace(res.BackdropPath) != "" {
					path = strings.TrimSpace(res.BackdropPath)
				}
				if path == "" {
					continue
				}
				imgURL := h.deps.TMDB.PosterURL(path, "w500")
				if h.proxyRemoteImage(w, r, "smart:"+serveKeyItem+":"+imgType+render.cache, imgURL) {
					return true
				}
			}
		}
	}
	return false
}

// smartTitleKey normalises a ranking title ("黑袍纠察队 - s05e07 - 第 7 集") into the
// series/movie name used for Emby and TMDB lookups.
func smartTitleKey(name string) string {
	clean := strings.TrimSpace(strings.Split(name, " - ")[0])
	clean = strings.TrimSpace(strings.TrimSuffix(clean, "-"))
	if len([]rune(clean)) < 1 {
		return ""
	}
	return clean
}

func (h *proxyPWAHandler) cachedSmartTarget(cleanName string) (string, bool) {
	h.smartMu.Lock()
	defer h.smartMu.Unlock()
	ent, ok := h.smartIDs[cleanName]
	if !ok || time.Now().After(ent.expiresAt) {
		delete(h.smartIDs, cleanName)
		return "", false
	}
	return ent.id, true
}

func (h *proxyPWAHandler) storeSmartTarget(cleanName, id string) {
	h.smartMu.Lock()
	defer h.smartMu.Unlock()
	if len(h.smartIDs) >= 2048 {
		h.smartIDs = make(map[string]smartTitleTarget)
	}
	h.smartIDs[cleanName] = smartTitleTarget{id: id, expiresAt: time.Now().Add(smartTitleCacheTTL)}
}

// resolveSmartTarget asks Emby for the item matching cleanName. Series and movies
// are searched first (fast on FBZ); episodes are only searched when that misses.
func (h *proxyPWAHandler) resolveSmartTarget(ctx context.Context, cleanName string) (string, bool) {
	return h.resolveSmartTargetWithHint(ctx, cleanName, "", "")
}

func (h *proxyPWAHandler) resolveSmartTargetWithHint(ctx context.Context, cleanName, tmdbID, preferredType string) (string, bool) {
	return h.resolveSmartTargetWithOptions(ctx, cleanName, tmdbID, preferredType, false)
}

func (h *proxyPWAHandler) resolveSmartTargetWithOptions(ctx context.Context, cleanName, tmdbID, preferredType string, allowAdminItems bool) (string, bool) {
	if h.deps.Emby == nil || !h.deps.Emby.Configured() {
		return "", false
	}
	select {
	case h.smartGate <- struct{}{}:
		defer func() { <-h.smartGate }()
	case <-ctx.Done():
		return "", false
	}

	adultParents := defaultAdultParentIDs()
	includeTypes := []string{"Series", "Movie"}
	wantSeries := preferredType == "series" || preferredType == "episode" || preferredType == "tv"
	wantMovie := preferredType == "movie"
	if wantSeries {
		includeTypes = []string{"Series", "Movie"}
	}
	items, err := h.deps.Emby.QueryItems(ctx, emby.ItemQueryOptions{
		SearchTerm:   cleanName,
		IncludeTypes: includeTypes,
		Recursive:    true,
		Limit:        10,
		Fields:       "Path,ParentId,OfficialRating,Genres,IsAdult,SeriesId,SeriesName,ProviderIds",
	})
	if err == nil && len(items) > 0 {
		bestID := ""
		bestScore := -1
		lowerClean := strings.ToLower(strings.TrimSpace(cleanName))
		for _, it := range items {
			if !allowAdminItems && isAdultEmbyItem(it, adultParents) {
				continue
			}
			id := strings.TrimSpace(it.ID)
			if id == "" || !safeEmbyIDRe.MatchString(id) {
				continue
			}
			score := 0
			itemType := strings.ToLower(strings.TrimSpace(it.Type))
			if tmdbID != "" && strings.EqualFold(strings.TrimSpace(embyItemTMDB(it)), tmdbID) {
				score += 100
			}
			if strings.EqualFold(strings.TrimSpace(it.Name), cleanName) {
				score += 40
			} else if strings.HasPrefix(strings.ToLower(strings.TrimSpace(it.Name)), lowerClean) {
				score += 10
			}
			if wantSeries && itemType == "series" {
				score += 25
			} else if wantMovie && itemType == "movie" {
				score += 25
			}
			if score > bestScore {
				bestScore = score
				bestID = id
			}
		}
		if bestID != "" {
			return bestID, true
		}
	}

	items, err = h.deps.Emby.QueryItems(ctx, emby.ItemQueryOptions{
		SearchTerm:   cleanName,
		IncludeTypes: []string{"Episode"},
		Recursive:    true,
		Limit:        5,
		Fields:       "SeriesId,ParentId,Type,Name,SeriesName,Path,OfficialRating,Genres,IsAdult",
	})
	if err != nil {
		return "", false
	}
	for _, it := range items {
		if !allowAdminItems && isAdultEmbyItem(it, adultParents) {
			continue
		}
		targetID := strings.TrimSpace(it.SeriesID)
		if targetID == "" {
			targetID = strings.TrimSpace(it.ParentID)
		}
		if targetID != "" && safeEmbyIDRe.MatchString(targetID) {
			return targetID, true
		}
	}
	return "", false
}

func embyItemTMDB(it emby.MediaItem) string {
	for k, v := range it.ProviderIDs {
		if strings.EqualFold(strings.TrimSpace(k), "tmdb") && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func (h *proxyPWAHandler) serveSmartTarget(w http.ResponseWriter, r *http.Request, itemID, targetID, imgType string, render imageRenderParams) bool {
	rel := fmt.Sprintf("/Items/%s/Images/%s%s", url.PathEscape(targetID), imgType, render.query)
	return h.proxyEmbyImage(w, r, "smart:"+itemID+":"+imgType+render.cache, rel)
}

type remoteImageOptions struct {
	memTTL           time.Duration
	cacheControl     string
	diskPath         string
	negativeCache404 bool
	referer          string
	userAgent        string
}

func (h *proxyPWAHandler) tmdbPosterCacheDir() string {
	if h == nil || h.deps.Config == nil || strings.TrimSpace(h.deps.Config.DataDir) == "" {
		return ""
	}
	return filepath.Join(strings.TrimSpace(h.deps.Config.DataDir), "tmdb_poster_cache")
}

func (h *proxyPWAHandler) tmdbPosterDiskFilePath(size, posterPath string) (string, bool) {
	dir := h.tmdbPosterCacheDir()
	if dir == "" {
		return "", false
	}
	if size != "w185" && size != "w342" {
		return "", false
	}
	if !safeTMDBPosterPathRe.MatchString(posterPath) {
		return "", false
	}
	base := strings.TrimPrefix(posterPath, "/")
	if base == "" || base == "." || base == ".." || base != filepath.Base(base) || strings.ContainsAny(base, `/\`) {
		return "", false
	}
	cleanDir := filepath.Clean(dir)
	full := filepath.Clean(filepath.Join(cleanDir, size+"_"+base))
	if !strings.HasPrefix(full, cleanDir+string(filepath.Separator)) {
		return "", false
	}
	return full, true
}

func (h *proxyPWAHandler) externalPosterDiskFilePath(canonicalURL string) (string, bool) {
	dir := h.tmdbPosterCacheDir()
	if dir == "" || canonicalURL == "" {
		return "", false
	}
	sum := sha256.Sum256([]byte(canonicalURL))
	cleanDir := filepath.Clean(dir)
	full := filepath.Clean(filepath.Join(cleanDir, "ext_"+hex.EncodeToString(sum[:])+".img"))
	if !strings.HasPrefix(full, cleanDir+string(filepath.Separator)) {
		return "", false
	}
	return full, true
}

func readTMDBPosterDiskCache(fullPath string) (cachedImage, bool) {
	info, err := os.Stat(fullPath)
	if err != nil || info.IsDir() {
		return cachedImage{}, false
	}
	if time.Since(info.ModTime()) > tmdbPosterDiskCacheTTL {
		_ = os.Remove(fullPath)
		return cachedImage{}, false
	}
	body, err := os.ReadFile(fullPath)
	if err != nil || len(body) == 0 || len(body) > maxProxyImageBytes {
		return cachedImage{}, false
	}
	ct := proxyImageMediaType(http.DetectContentType(body))
	if ct == "" && matchesProxyImageType("image/avif", body) {
		ct = "image/avif"
	}
	if ct == "" || !matchesProxyImageType(ct, body) {
		_ = os.Remove(fullPath)
		return cachedImage{}, false
	}
	return cachedImage{
		contentType: ct,
		body:        body,
		expiresAt:   time.Now().Add(tmdbPosterMemCacheTTL),
	}, true
}

func (h *proxyPWAHandler) writeTMDBPosterDiskCache(fullPath string, body []byte) {
	if fullPath == "" || len(body) == 0 || len(body) > maxProxyImageBytes {
		return
	}
	dir := filepath.Dir(fullPath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return
	}
	tmp, err := os.CreateTemp(dir, ".poster-*.tmp")
	if err != nil {
		return
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(body); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return
	}
	if err := os.Rename(tmpName, fullPath); err != nil {
		_ = os.Remove(tmpName)
		return
	}
	h.pruneTMDBPosterDiskCache(dir)
}

func (h *proxyPWAHandler) pruneTMDBPosterDiskCache(dir string) {
	h.diskCacheMu.Lock()
	defer h.diskCacheMu.Unlock()
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	type diskEntry struct {
		path    string
		modTime time.Time
	}
	var files []diskEntry
	for _, ent := range entries {
		if ent.IsDir() || strings.HasPrefix(ent.Name(), ".poster-") {
			continue
		}
		info, err := ent.Info()
		if err != nil {
			continue
		}
		files = append(files, diskEntry{
			path:    filepath.Join(dir, ent.Name()),
			modTime: info.ModTime(),
		})
	}
	if len(files) <= maxTMDBPosterDiskFiles {
		return
	}
	sort.Slice(files, func(i, j int) bool {
		return files[i].modTime.Before(files[j].modTime)
	})
	excess := len(files) - maxTMDBPosterDiskFiles
	for i := 0; i < excess; i++ {
		_ = os.Remove(files[i].path)
	}
}

func (h *proxyPWAHandler) clearTMDBPosterDiskCache() int {
	dir := h.tmdbPosterCacheDir()
	if dir == "" {
		return 0
	}
	h.diskCacheMu.Lock()
	defer h.diskCacheMu.Unlock()
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	removed := 0
	for _, ent := range entries {
		if ent.IsDir() {
			continue
		}
		if err := os.Remove(filepath.Join(dir, ent.Name())); err == nil {
			removed++
		}
	}
	return removed
}

func (h *proxyPWAHandler) isRemoteMissLocked(key string) bool {
	if h.remoteMisses == nil {
		return false
	}
	exp, ok := h.remoteMisses[key]
	if !ok {
		return false
	}
	if time.Now().After(exp) {
		delete(h.remoteMisses, key)
		return false
	}
	return true
}

func (h *proxyPWAHandler) isRemoteMissCached(key string) bool {
	h.remoteMu.Lock()
	defer h.remoteMu.Unlock()
	return h.isRemoteMissLocked(key)
}

func (h *proxyPWAHandler) markRemoteMissLocked(key string) {
	if h.remoteMisses == nil {
		h.remoteMisses = make(map[string]time.Time)
	}
	now := time.Now()
	if len(h.remoteMisses) >= maxRemoteMissEntries {
		for k, exp := range h.remoteMisses {
			if now.After(exp) {
				delete(h.remoteMisses, k)
			}
		}
		if len(h.remoteMisses) >= maxRemoteMissEntries {
			n := 0
			for k := range h.remoteMisses {
				delete(h.remoteMisses, k)
				n++
				if n >= maxRemoteMissEntries/2 {
					break
				}
			}
		}
	}
	h.remoteMisses[key] = now.Add(remoteMissTTL)
}

func (h *proxyPWAHandler) clearRemoteMisses() {
	h.remoteMu.Lock()
	h.remoteMisses = make(map[string]time.Time)
	h.remoteMu.Unlock()
}

// proxyRemoteImage downloads and caches an allowlisted remote image URL.
func (h *proxyPWAHandler) proxyRemoteImage(w http.ResponseWriter, r *http.Request, cacheKey, imageURL string) bool {
	return h.proxyRemoteImageWithOptions(w, r, cacheKey, imageURL, remoteImageOptions{
		memTTL:       proxyCacheTTL,
		cacheControl: "public, max-age=86400",
	}) == http.StatusOK
}

func (h *proxyPWAHandler) proxyRemoteImageWithOptions(w http.ResponseWriter, r *http.Request, cacheKey, imageURL string, opts remoteImageOptions) int {
	if r.Context().Err() != nil {
		return 0
	}
	if opts.memTTL <= 0 {
		opts.memTTL = proxyCacheTTL
	}
	if opts.cacheControl == "" {
		opts.cacheControl = "public, max-age=86400"
	}

	if cached, ok := h.cache.get(cacheKey); ok {
		writeProxyImage(w, cached, "HIT", opts.cacheControl)
		return http.StatusOK
	}
	if opts.negativeCache404 && h.isRemoteMissCached(cacheKey) {
		return http.StatusNotFound
	}
	if opts.diskPath != "" {
		if diskImg, ok := readTMDBPosterDiskCache(opts.diskPath); ok {
			diskImg.expiresAt = time.Now().Add(opts.memTTL)
			h.cache.set(cacheKey, diskImg)
			writeProxyImage(w, diskImg, "DISK", opts.cacheControl)
			return http.StatusOK
		}
	}

	h.remoteMu.Lock()
	if cached, ok := h.cache.get(cacheKey); ok {
		h.remoteMu.Unlock()
		writeProxyImage(w, cached, "HIT", opts.cacheControl)
		return http.StatusOK
	}
	if opts.negativeCache404 && h.isRemoteMissLocked(cacheKey) {
		h.remoteMu.Unlock()
		return http.StatusNotFound
	}
	if h.remoteFlights == nil {
		h.remoteFlights = make(map[string]*imageFlight)
	}
	flight := h.remoteFlights[cacheKey]
	if flight == nil {
		ctx, cancel := context.WithCancel(context.WithoutCancel(r.Context()))
		flight = &imageFlight{done: make(chan struct{}), cancel: cancel}
		h.remoteFlights[cacheKey] = flight
		go func() {
			defer cancel()
			img, status := h.fetchRemoteImageStatusWithOptions(ctx, imageURL, opts)
			if status == http.StatusOK {
				img.expiresAt = time.Now().Add(opts.memTTL)
				if opts.diskPath != "" {
					h.writeTMDBPosterDiskCache(opts.diskPath, img.body)
				}
			}
			h.remoteMu.Lock()
			if h.remoteFlights[cacheKey] == flight {
				if status == http.StatusOK {
					h.cache.set(cacheKey, img)
					delete(h.remoteMisses, cacheKey)
				} else if status == http.StatusNotFound && opts.negativeCache404 {
					h.markRemoteMissLocked(cacheKey)
				}
				delete(h.remoteFlights, cacheKey)
			}
			flight.image, flight.status = img, status
			close(flight.done)
			h.remoteMu.Unlock()
		}()
	}
	flight.waiters++
	h.remoteMu.Unlock()

	select {
	case <-r.Context().Done():
		h.remoteMu.Lock()
		flight.waiters--
		if flight.waiters == 0 && h.remoteFlights[cacheKey] == flight {
			delete(h.remoteFlights, cacheKey)
			flight.cancel()
		}
		h.remoteMu.Unlock()
		return 0
	case <-flight.done:
		if r.Context().Err() != nil {
			return 0
		}
		if flight.status == http.StatusOK {
			writeProxyImage(w, flight.image, "MISS", opts.cacheControl)
		}
		return flight.status
	}
}

func (h *proxyPWAHandler) fetchRemoteImage(ctx context.Context, imageURL string) (cachedImage, bool) {
	img, status := h.fetchRemoteImageStatus(ctx, imageURL)
	return img, status == http.StatusOK
}

func (h *proxyPWAHandler) fetchRemoteImageStatus(ctx context.Context, imageURL string) (cachedImage, int) {
	return h.fetchRemoteImageStatusWithOptions(ctx, imageURL, remoteImageOptions{})
}

func (h *proxyPWAHandler) fetchRemoteImageStatusWithOptions(ctx context.Context, imageURL string, opts remoteImageOptions) (cachedImage, int) {
	var fetchURL string
	var referer string
	var userAgent string

	if target, err := url.Parse(imageURL); err == nil && target.Scheme == "https" && target.User == nil &&
		(target.Host == "image.tmdb.org" || target.Host == "image.tmdb.org:443") {
		fetchURL = target.String()
		userAgent = mediaHubUserAgent
	} else if canonicalURL, normReferer, normUA, ok := normalizeExternalPosterURL(imageURL); ok {
		fetchURL = canonicalURL
		referer = normReferer
		userAgent = normUA
		if trimmedRef := strings.TrimSpace(opts.referer); trimmedRef != "" && normReferer != "" {
			referer = trimmedRef
		}
		if trimmedUA := strings.TrimSpace(opts.userAgent); trimmedUA != "" && (normUA != "" || normReferer != "") {
			userAgent = trimmedUA
		}
		if userAgent == "" {
			userAgent = mediaHubUserAgent
		}
	} else {
		return cachedImage{}, 0
	}

	// Build a fresh request without any headers or cookies from Emby or the browser.
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fetchURL, nil)
	if err != nil {
		return cachedImage{}, 0
	}
	req.Header.Set("User-Agent", userAgent)
	if referer != "" {
		req.Header.Set("Referer", referer)
	}
	resp, err := h.remoteImages.Do(req)
	if err != nil {
		return cachedImage{}, 0
	}
	defer resp.Body.Close()
	return readProxyImage(resp)
}

func (h *proxyPWAHandler) handleProxyUserImageQuery(w http.ResponseWriter, r *http.Request) {
	uid := strings.TrimSpace(r.URL.Query().Get("user_id"))
	h.serveUserImage(w, r, uid)
}

func (h *proxyPWAHandler) handleProxyUserImagePath(w http.ResponseWriter, r *http.Request) {
	uid := strings.TrimSpace(chi.URLParam(r, "user_id"))
	h.serveUserImage(w, r, uid)
}

// formatCanonicalUUID normalizes a 36-char hyphenated UUID or a 32-char hex
// UUID to lowercase canonical 8-4-4-4-12 format.
func formatCanonicalUUID(raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	isHex := func(b byte) bool {
		return (b >= '0' && b <= '9') || (b >= 'a' && b <= 'f') || (b >= 'A' && b <= 'F')
	}
	switch len(s) {
	case 36:
		for i := 0; i < 36; i++ {
			if i == 8 || i == 13 || i == 18 || i == 23 {
				if s[i] != '-' {
					return "", false
				}
				continue
			}
			if !isHex(s[i]) {
				return "", false
			}
		}
		return strings.ToLower(s), true
	case 32:
		for i := 0; i < 32; i++ {
			if !isHex(s[i]) {
				return "", false
			}
		}
		lower := strings.ToLower(s)
		return lower[0:8] + "-" + lower[8:12] + "-" + lower[12:16] + "-" + lower[16:20] + "-" + lower[20:32], true
	default:
		return "", false
	}
}

func (h *proxyPWAHandler) isFBZMediaServer(r *http.Request) bool {
	if h == nil {
		return false
	}
	if h.deps.DB != nil && h.deps.DB.MediaHub != nil && h.deps.DB.MediaHub.Reader != nil {
		ctx := context.Background()
		if r != nil {
			ctx = r.Context()
		}
		if st := StoredMediaServerType(ctx, h.deps.DB.MediaHub.Reader); st != "" {
			return st == "fbz"
		}
	}
	if h.deps.Templates != nil && h.deps.Templates.EmbyLinkStyleValue() == EmbyLinkStyleFBZ {
		return true
	}
	if h.deps.Config != nil && NormalizeEmbyLinkStyle(h.deps.Config.EmbyLinkStyle) == EmbyLinkStyleFBZ {
		return true
	}
	return false
}

func (h *proxyPWAHandler) isFBZAvatarMissCached(key string) bool {
	h.avatarMissMu.Lock()
	defer h.avatarMissMu.Unlock()
	if h.avatarMisses == nil {
		return false
	}
	exp, ok := h.avatarMisses[key]
	if !ok {
		return false
	}
	if time.Now().After(exp) {
		delete(h.avatarMisses, key)
		return false
	}
	return true
}

func (h *proxyPWAHandler) markFBZAvatarMiss(key string) {
	h.avatarMissMu.Lock()
	defer h.avatarMissMu.Unlock()
	if h.avatarMisses == nil {
		h.avatarMisses = make(map[string]time.Time)
	}
	now := time.Now()
	if len(h.avatarMisses) >= maxAvatarMissEntries {
		for k, exp := range h.avatarMisses {
			if now.After(exp) {
				delete(h.avatarMisses, k)
			}
		}
		if len(h.avatarMisses) >= maxAvatarMissEntries {
			n := 0
			for k := range h.avatarMisses {
				delete(h.avatarMisses, k)
				n++
				if n >= maxAvatarMissEntries/2 {
					break
				}
			}
		}
	}
	h.avatarMisses[key] = now.Add(fbzAvatarMissTTL)
}

func (h *proxyPWAHandler) clearFBZAvatarMisses() {
	h.avatarMissMu.Lock()
	h.avatarMisses = make(map[string]time.Time)
	h.avatarMissMu.Unlock()
}

func (h *proxyPWAHandler) serveUserImage(w http.ResponseWriter, r *http.Request, userID string) {
	if userID == "" || userID == "undefined" || userID == "null" || !safeEmbyIDRe.MatchString(userID) {
		http.Redirect(w, r, defaultUserAvatarURL, http.StatusFound)
		return
	}
	// Locally uploaded avatars take precedence over media-server avatars.
	if h.serveStoredUserAvatar(w, r, userID) {
		return
	}
	canonical, isUUID := formatCanonicalUUID(userID)
	if isUUID {
		if canonical != userID && h.serveStoredUserAvatar(w, r, canonical) {
			return
		}
		hexID := strings.ReplaceAll(canonical, "-", "")
		if hexID != userID && hexID != canonical && h.serveStoredUserAvatar(w, r, hexID) {
			return
		}
	}
	isFBZ := h.isFBZMediaServer(r)
	if isFBZ && isUUID {
		missKey := "avatar:miss:" + canonical
		if h.isFBZAvatarMissCached(missKey) {
			http.Redirect(w, r, defaultUserAvatarURL, http.StatusFound)
			return
		}
		fbzRel := fmt.Sprintf("/api/users/%s/avatar", url.PathEscape(canonical))
		status := h.proxyEmbyImageStatus(w, r, "user:fbz:"+canonical, fbzRel)
		if status == http.StatusOK {
			return
		}
		if status == http.StatusNotFound {
			h.markFBZAvatarMiss(missKey)
			http.Redirect(w, r, defaultUserAvatarURL, http.StatusFound)
			return
		}
		if status == http.StatusUnauthorized || status == http.StatusForbidden {
			http.Redirect(w, r, defaultUserAvatarURL, http.StatusFound)
			return
		}
	}
	tag := strings.TrimSpace(r.URL.Query().Get("tag"))
	if tag != "" && !safeEmbyIDRe.MatchString(tag) {
		tag = ""
	}
	cacheKey := "user:" + userID
	if tag != "" {
		cacheKey += ":" + tag
	}
	rel := fmt.Sprintf("/Users/%s/Images/Primary?width=200&height=200&mode=Crop&quality=90", url.PathEscape(userID))
	if tag != "" {
		rel += "&tag=" + url.QueryEscape(tag)
	}
	if !h.proxyEmbyImage(w, r, cacheKey, rel) {
		http.Redirect(w, r, defaultUserAvatarURL, http.StatusFound)
	}
}

// serveStoredUserAvatar writes a locally stored (uploaded) avatar for userID.
// It returns false when no stored avatar exists or it cannot be decoded, so the
// caller falls back to the media server image and then the default avatar.
func (h *proxyPWAHandler) serveStoredUserAvatar(w http.ResponseWriter, r *http.Request, userID string) bool {
	if h.deps.DB == nil || h.deps.DB.MediaHub == nil || h.deps.DB.MediaHub.Reader == nil {
		return false
	}
	var raw string
	if err := h.deps.DB.MediaHub.Reader.QueryRowContext(
		r.Context(),
		`SELECT value_json FROM kv_state WHERE key = ?`,
		"avatar:"+userID,
	).Scan(&raw); err != nil || strings.TrimSpace(raw) == "" {
		return false
	}
	var avatar string
	if json.Unmarshal([]byte(raw), &avatar) != nil {
		avatar = strings.TrimSpace(raw)
	}
	if !strings.HasPrefix(avatar, "data:image/") {
		return false
	}
	comma := strings.IndexByte(avatar, ',')
	if comma <= 0 {
		return false
	}
	meta := avatar[len("data:"):comma]
	ct := proxyImageMediaType(strings.TrimSuffix(meta, ";base64"))
	if ct == "" {
		return false
	}
	decoded, err := base64.StdEncoding.DecodeString(avatar[comma+1:])
	if err != nil || len(decoded) > maxProxyImageBytes || !matchesProxyImageType(ct, decoded) {
		return false
	}
	w.Header().Set("X-Avatar-Source", "upload")
	writeProxyImage(w, cachedImage{contentType: ct, body: decoded}, "", "private, max-age=60")
	return true
}

func (h *proxyPWAHandler) handleClearProxyCache(w http.ResponseWriter, r *http.Request) {
	cleared := h.cache.clear()
	cleared += h.clearTMDBPosterDiskCache()
	h.clearFBZAvatarMisses()
	h.clearRemoteMisses()
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"cleared": cleared,
		"message": fmt.Sprintf("已清除 %d 个缓存文件", cleared),
	})
}

// ---------------- PWA Config, Icons & Manifest ----------------

func (h *proxyPWAHandler) pwaIconsDir() string {
	base := "."
	if h.deps.Config != nil && strings.TrimSpace(h.deps.Config.DataDir) != "" {
		base = h.deps.Config.DataDir
	}
	return filepath.Join(base, "pwa_icons")
}

func (h *proxyPWAHandler) loadPWAConfig(ctx context.Context) {
	if h.deps.DB == nil || h.deps.DB.MediaHub == nil || h.deps.DB.MediaHub.Reader == nil {
		return
	}
	var raw string
	err := h.deps.DB.MediaHub.Reader.QueryRowContext(ctx, `SELECT value_json FROM kv_state WHERE key = ?`, pwaConfigKVKey).Scan(&raw)
	if err != nil || strings.TrimSpace(raw) == "" {
		return
	}
	var cfg pwaConfigState
	if json.Unmarshal([]byte(raw), &cfg) != nil {
		return
	}
	h.pwaMu.Lock()
	if strings.TrimSpace(cfg.DefaultIcon) != "" {
		h.pwaCfg.DefaultIcon = cfg.DefaultIcon
	}
	if strings.TrimSpace(cfg.AppName) != "" {
		h.pwaCfg.AppName = cfg.AppName
	}
	if strings.TrimSpace(cfg.AppShortName) != "" {
		h.pwaCfg.AppShortName = cfg.AppShortName
	}
	h.pwaMu.Unlock()
}

func (h *proxyPWAHandler) savePWAConfig(ctx context.Context, cfg pwaConfigState) error {
	h.pwaMu.Lock()
	h.pwaCfg = cfg
	h.pwaMu.Unlock()

	if h.deps.DB == nil || h.deps.DB.MediaHub == nil || h.deps.DB.MediaHub.Writer == nil {
		return nil
	}
	raw, err := json.Marshal(cfg)
	if err != nil {
		return err
	}
	_, err = h.deps.DB.MediaHub.Writer.ExecContext(
		ctx,
		`INSERT INTO kv_state (key, value_json, updated_at) VALUES (?, ?, ?)
		 ON CONFLICT(key) DO UPDATE SET value_json = excluded.value_json, updated_at = excluded.updated_at`,
		pwaConfigKVKey, string(raw), time.Now().UTC().Format(time.RFC3339),
	)
	return err
}

func (h *proxyPWAHandler) getPWAConfig() pwaConfigState {
	h.pwaMu.RLock()
	cfg := h.pwaCfg
	h.pwaMu.RUnlock()
	if cfg.DefaultIcon == "" {
		cfg.DefaultIcon = "default"
	}
	if cfg.AppName == "" {
		cfg.AppName = defaultPWAAppName
	}
	if cfg.AppShortName == "" {
		cfg.AppShortName = defaultPWAAppShortName
	}
	return cfg
}

func (h *proxyPWAHandler) listPWAIcons() []pwaIconInfo {
	icons := []pwaIconInfo{
		{ID: "default", Name: "默认图标", URL: "/static/img/logo-app-2.png"},
		{ID: "classic", Name: "经典图标", URL: "/static/img/logo-app.png"},
		{ID: "light", Name: "浅色图标", URL: "/static/img/logo-light.png"},
	}
	entries, err := os.ReadDir(h.pwaIconsDir())
	if err != nil {
		return icons
	}
	var customNames []string
	for _, ent := range entries {
		if ent.IsDir() {
			continue
		}
		if safePWAFileRe.MatchString(ent.Name()) {
			customNames = append(customNames, ent.Name())
		}
	}
	sort.Strings(customNames)
	for _, fn := range customNames {
		id := strings.TrimSuffix(fn, ".png")
		suffix := strings.TrimPrefix(id, "custom_icon_")
		icons = append(icons, pwaIconInfo{
			ID:   id,
			Name: "自定义 " + suffix,
			URL:  "/api/pwa/icon/" + fn,
		})
	}
	return icons
}

func (h *proxyPWAHandler) resolveIconURL(iconID string) string {
	for _, ic := range h.listPWAIcons() {
		if ic.ID == iconID {
			return ic.URL
		}
	}
	return "/static/img/logo-app-2.png"
}

func (h *proxyPWAHandler) handlePWAConfig(w http.ResponseWriter, r *http.Request) {
	cfg := h.getPWAConfig()
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"config": cfg,
		"icons":  h.listPWAIcons(),
	})
}

func (h *proxyPWAHandler) handlePWAIcons(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"icons":  h.listPWAIcons(),
	})
}

func (h *proxyPWAHandler) handlePWAManifest(w http.ResponseWriter, r *http.Request) {
	cfg := h.getPWAConfig()
	iconURL := h.resolveIconURL(cfg.DefaultIcon)
	w.Header().Set("Content-Type", "application/manifest+json; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"name":             cfg.AppName,
		"short_name":       cfg.AppShortName,
		"start_url":        "/request",
		"display":          "standalone",
		"background_color": "#f8fafc",
		"theme_color":      "#4f46e5",
		"icons": []map[string]string{
			{"src": iconURL, "sizes": "192x192", "type": "image/png"},
			{"src": iconURL, "sizes": "512x512", "type": "image/png"},
		},
	})
}

func (h *proxyPWAHandler) handleMainManifest(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/manifest+json; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"name":             "MediaHub",
		"short_name":       "MediaHub",
		"start_url":        "/?v=2",
		"display":          "standalone",
		"background_color": "#ffffff",
		"theme_color":      "#4f46e5",
		"icons": []map[string]string{
			{"src": "/static/img/logo-app.png", "sizes": "180x180", "type": "image/png"},
			{"src": "/static/img/logo-app.png", "sizes": "512x512", "type": "image/png"},
		},
	})
}

func (h *proxyPWAHandler) handlePWAGetIcon(w http.ResponseWriter, r *http.Request) {
	fn := strings.TrimSpace(chi.URLParam(r, "filename"))
	if !safePWAFileRe.MatchString(fn) {
		http.Error(w, "非法文件名", http.StatusBadRequest)
		return
	}
	dir := filepath.Clean(h.pwaIconsDir())
	full := filepath.Join(dir, fn)
	if !strings.HasPrefix(full, dir+string(filepath.Separator)) {
		http.Error(w, "访问被拒绝", http.StatusForbidden)
		return
	}
	data, err := os.ReadFile(full)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

func (h *proxyPWAHandler) handlePWAUserIcon(w http.ResponseWriter, r *http.Request) {
	cfg := h.getPWAConfig()
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"icon_id": cfg.DefaultIcon,
		"message": "PWA 图标由管理员统一设置",
	})
}

func (h *proxyPWAHandler) handlePWASetUserIcon(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"message": "PWA 图标在安装时确定，无法为每个用户个性化。请联系管理员设置默认图标。",
	})
}

func (h *proxyPWAHandler) handlePWASetDefaultIcon(w http.ResponseWriter, r *http.Request) {
	var body struct {
		IconID string `json:"icon_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || strings.TrimSpace(body.IconID) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": "无效的图标 ID"})
		return
	}
	cfg := h.getPWAConfig()
	cfg.DefaultIcon = strings.TrimSpace(body.IconID)
	if err := h.savePWAConfig(r.Context(), cfg); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"status": "error", "message": "保存失败"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"message": "已设置默认图标",
	})
}

func (h *proxyPWAHandler) handlePWASetAppName(w http.ResponseWriter, r *http.Request) {
	var body struct {
		AppName      string `json:"app_name"`
		AppShortName string `json:"app_short_name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": "请求参数格式错误"})
		return
	}
	cfg := h.getPWAConfig()
	if name := strings.TrimSpace(body.AppName); name != "" {
		cfg.AppName = name
	}
	if short := strings.TrimSpace(body.AppShortName); short != "" {
		cfg.AppShortName = short
	} else if cfg.AppShortName == "" {
		cfg.AppShortName = cfg.AppName
	}
	if err := h.savePWAConfig(r.Context(), cfg); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"status": "error", "message": "保存失败"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"message": "应用名称已更新",
	})
}

func (h *proxyPWAHandler) handlePWAUploadIcon(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseMultipartForm(maxPWAIconUploadBytes); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": "无法解析上传文件"})
		return
	}
	file, _, err := r.FormFile("file")
	if err != nil {
		file, _, err = r.FormFile("icon")
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": "请上传图片文件"})
			return
		}
	}
	defer file.Close()

	data, err := io.ReadAll(io.LimitReader(file, maxPWAIconUploadBytes+1))
	if err != nil || len(data) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": "文件内容为空"})
		return
	}
	if len(data) > maxPWAIconUploadBytes {
		writeJSON(w, http.StatusRequestEntityTooLarge, map[string]any{"status": "error", "message": "图标文件不能超过 10MB"})
		return
	}
	detected := strings.ToLower(http.DetectContentType(data))
	if !strings.HasPrefix(detected, "image/") {
		writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": "仅支持 PNG、JPEG、GIF、WebP 格式的图片"})
		return
	}

	dir := h.pwaIconsDir()
	if err := os.MkdirAll(dir, 0o750); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"status": "error", "message": "图标上传失败"})
		return
	}
	var rnd [4]byte
	_, _ = rand.Read(rnd[:])
	suffix := hex.EncodeToString(rnd[:])
	iconID := "custom_icon_" + suffix
	fn := iconID + ".png"
	if err := os.WriteFile(filepath.Join(dir, fn), data, 0o640); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"status": "error", "message": "图标上传失败"})
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"message": "图标上传成功",
		"icon": pwaIconInfo{
			ID:   iconID,
			Name: "自定义 " + suffix,
			URL:  "/api/pwa/icon/" + fn,
		},
	})
}

func (h *proxyPWAHandler) handlePWADeleteIcon(w http.ResponseWriter, r *http.Request) {
	iconID := strings.TrimSpace(chi.URLParam(r, "icon_id"))
	if !safePWAIconIDRe.MatchString(iconID) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": "不能删除内置图标"})
		return
	}
	dir := filepath.Clean(h.pwaIconsDir())
	full := filepath.Join(dir, iconID+".png")
	if !strings.HasPrefix(full, dir+string(filepath.Separator)) {
		writeJSON(w, http.StatusForbidden, map[string]any{"status": "error", "message": "访问被拒绝"})
		return
	}
	if err := os.Remove(full); err != nil {
		if os.IsNotExist(err) {
			writeJSON(w, http.StatusNotFound, map[string]any{"status": "error", "message": "图标不存在"})
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]any{"status": "error", "message": "删除图标失败"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"message": "图标已删除",
	})
}

// ensureSQLNullUsed keeps database/sql imported cleanly if needed in future expansions.
var _ = sql.ErrNoRows
