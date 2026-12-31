package hhkan

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/sha1"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	nativeSignKey         = "ksggsr4tp6difdo1c3im8fqd3g"
	nativeAESKey          = "ayt5wy5afwmwrpb19k9s3psx3dymyd0n"
	nativeDeviceID        = "fa5fb46fc8a8a06a"
	nativeDeviceCreatedAt = "1797520644601"
	nativeUserID          = "59224580"
	nativeToken           = "NTkyMjQ1ODB8MTc5NzUyMzI4M3wxZDliNDZiMGVlMTM5ZmMzYmRkMTE0NTU5YzNmZjBiNTI3MGJkNzRhNTAxMDQwODhjZTllN2Q4ZmRmZWZhOGU4"
	nativeDeviceInfo      = "eyJicmFuZCI6Ikdvb2dsZSIsIm1vZGVsIjoic2RrX2dwaG9uZTY0X2FybTY0IiwidHlwZSI6InBob25lIiwicmVzb2x1dGlvblgiOiIxMDgwIiwicmVzb2x1dGlvblkiOiIyMjA5Iiwib3JpZW50YXRpb24iOiIxIiwib3NOYW1lIjoiYW5kcm9pZCIsIm9zVmVyc2lvbiI6IjE0Iiwib3NMZXZlbCI6IjM0IiwiYWJpIjoiYXJtNjQtdjhhIiwiYW5kcm9pZElkIjoiZmE1ZmI0NmZjOGE4YTA2YSIsInV1aWQiOiIzMmQ1MDQwMy03YTE3LTQ0MWEtYmM2OS0yYjE4NDM0MWIzY2QiLCJnYWlkIjoiIn0="
	nativeUserAgent       = "com.hkanC300000V261209.T120628/3.5.1 Dalvik/2.1.0 (Linux; U; Android 14; sdk_gphone64_arm64 Build/UE1A.230829.050)"
	nativePackage         = "com.hkanC300000V261209.T120628"
	nativeAPIPort         = 51010
)

var (
	defaultNativeHosts    = []string{"43.248.103.33", "103.39.111.180"}
	htmlTagRe             = regexp.MustCompile(`<[^>]+>`)
	ErrDailyQuotaExceeded = errors.New("好好看今日查阅已超上限")
)

// UpstreamToastError represents a business-level toast or message returned by
// upstream hhkan endpoints (such as daily magnet lookup quota exhaustion).
type UpstreamToastError struct {
	Message       string
	QuotaExceeded bool
}

func (e *UpstreamToastError) Error() string {
	if e == nil {
		return ""
	}
	if msg := strings.TrimSpace(e.Message); msg != "" {
		return msg
	}
	if e.QuotaExceeded {
		return ErrDailyQuotaExceeded.Error()
	}
	return "好好看返回提示信息"
}

func (e *UpstreamToastError) Unwrap() error {
	if e != nil && e.QuotaExceeded {
		return ErrDailyQuotaExceeded
	}
	return nil
}

func isQuotaExceededToast(msg string) bool {
	lower := strings.ToLower(strings.TrimSpace(msg))
	if lower == "" {
		return false
	}
	for _, kw := range []string{
		"今天查阅已超上限",
		"今日查阅已超上限",
		"今天已超上限",
		"今日已超上限",
		"明天再访问",
		"明日再访问",
		"今日上限",
		"今天上限",
		"今日查阅上限",
		"今天查阅上限",
		"今日次数已达上限",
		"今天次数已达上限",
		"今日次数已用完",
		"今天次数已用完",
		"每日上限",
		"日限额",
		"daily quota",
		"daily limit",
	} {
		if strings.Contains(lower, kw) {
			return true
		}
	}
	return false
}

func prefixHHKanToast(msg string) string {
	msg = strings.TrimSpace(msg)
	if msg == "" {
		return "好好看：上游返回业务提示，未提供磁力链接"
	}
	if strings.HasPrefix(msg, "好好看：") || strings.HasPrefix(msg, "好好看:") {
		return msg
	}
	return "好好看：" + msg
}

func parseToastFields(typ, msg string) (*UpstreamToastError, bool) {
	typ = strings.TrimSpace(typ)
	msg = strings.TrimSpace(msg)
	if !strings.EqualFold(typ, "toast") && msg == "" {
		return nil, false
	}
	return &UpstreamToastError{
		Message:       prefixHHKanToast(msg),
		QuotaExceeded: isQuotaExceededToast(msg),
	}, true
}

func parseUpstreamToast(md map[string]any) (*UpstreamToastError, bool) {
	if md == nil || strings.TrimSpace(flexString(md["magnet"])) != "" {
		return nil, false
	}
	return parseToastFields(flexString(md["type"]), flexString(md["message"]))
}

func nextShanghaiMidnight(now time.Time) time.Time {
	loc, err := time.LoadLocation("Asia/Shanghai")
	if err != nil || loc == nil {
		loc = time.FixedZone("CST", 8*3600)
	}
	localNow := now.In(loc)
	next := time.Date(localNow.Year(), localNow.Month(), localNow.Day()+1, 0, 0, 0, 0, loc)
	if !next.After(now) {
		next = next.Add(24 * time.Hour)
	}
	return next
}

func cloneMagnetResult(res MagnetResult) MagnetResult {
	cp := res
	if len(res.PanList) > 0 {
		cp.PanList = append([]string(nil), res.PanList...)
	}
	return cp
}

type queryPair struct {
	k string
	v string
}

// NativeClient directly implements the hhkan mobile HTTP/TLS API protocol
// (HMAC-SHA1 request signing + AES-256-CBC response decryption) in-process,
// removing the need for an external hhkan-api sidecar service.
type NativeClient struct {
	hosts     []string
	port      int
	scheme    string
	transport *http.Transport
	timeout   time.Duration
	nowFn     func() time.Time

	mu                sync.RWMutex
	lastItems         map[int]SearchItem
	lastBT            []BTItem
	lastNetdisk       []string
	magnetCache       map[string]MagnetResult
	quotaBlockedUntil time.Time
	lastQuotaMsg      string

	// Optional persistent cache callbacks (protected by mu when read/updated via SetMagnetCache).
	LoadCachedMagnet func(ctx context.Context, magnetID string) (MagnetResult, bool)
	SaveCachedMagnet func(ctx context.Context, magnetID string, res MagnetResult)
}

// NewNative creates an in-process hhkan protocol client.
func NewNative(timeout time.Duration) *NativeClient {
	if timeout <= 0 {
		timeout = 20 * time.Second
	}
	return &NativeClient{
		hosts:  append([]string(nil), defaultNativeHosts...),
		port:   nativeAPIPort,
		scheme: "https",
		transport: &http.Transport{
			TLSClientConfig:    &tls.Config{InsecureSkipVerify: true}, //nolint:gosec // upstream IP-pinned self-signed cert
			DisableCompression: true,
			DialContext: (&net.Dialer{
				Timeout:   8 * time.Second,
				KeepAlive: 30 * time.Second,
			}).DialContext,
			TLSHandshakeTimeout:   8 * time.Second,
			ResponseHeaderTimeout: timeout,
			MaxIdleConns:          8,
			IdleConnTimeout:       60 * time.Second,
		},
		timeout:     timeout,
		nowFn:       time.Now,
		lastItems:   make(map[int]SearchItem),
		magnetCache: make(map[string]MagnetResult),
	}
}

// SetUpstreamForTest overrides upstream host/port for local httptest servers in tests.
func (n *NativeClient) SetUpstreamForTest(hosts []string, port int) {
	if n == nil {
		return
	}
	n.mu.Lock()
	n.hosts = append([]string(nil), hosts...)
	n.port = port
	n.mu.Unlock()
}

// SetClockForTest overrides the clock used for signing and midnight circuit breaker checks.
func (n *NativeClient) SetClockForTest(fn func() time.Time) {
	if n == nil || fn == nil {
		return
	}
	n.mu.Lock()
	n.nowFn = fn
	n.mu.Unlock()
}

// SetMagnetCache threadsafely configures persistent magnet cache callbacks.
func (n *NativeClient) SetMagnetCache(
	load func(ctx context.Context, magnetID string) (MagnetResult, bool),
	save func(ctx context.Context, magnetID string, res MagnetResult),
) {
	if n == nil {
		return
	}
	n.mu.Lock()
	n.LoadCachedMagnet = load
	n.SaveCachedMagnet = save
	n.mu.Unlock()
}

// LookupCachedMagnet checks only local in-memory and persistent caches (0 network requests).
func (n *NativeClient) LookupCachedMagnet(ctx context.Context, magnetID string) (MagnetResult, bool) {
	magnetID = strings.TrimSpace(magnetID)
	if n == nil || magnetID == "" {
		return MagnetResult{}, false
	}
	n.mu.RLock()
	if cached, ok := n.magnetCache[magnetID]; ok && strings.TrimSpace(cached.Magnet) != "" {
		cp := cloneMagnetResult(cached)
		n.mu.RUnlock()
		return cp, true
	}
	loadFn := n.LoadCachedMagnet
	n.mu.RUnlock()

	if loadFn != nil {
		if cached, ok := loadFn(ctx, magnetID); ok && strings.TrimSpace(cached.Magnet) != "" {
			cached.MagnetID = magnetID
			cached.Magnet = strings.TrimSpace(cached.Magnet)
			cp := cloneMagnetResult(cached)
			n.mu.Lock()
			if n.magnetCache == nil {
				n.magnetCache = make(map[string]MagnetResult)
			}
			n.magnetCache[magnetID] = cloneMagnetResult(cp)
			n.mu.Unlock()
			return cp, true
		}
	}
	return MagnetResult{}, false
}

// CacheMagnet stores a resolved magnet in memory and invokes SaveCachedMagnet if configured.
func (n *NativeClient) CacheMagnet(ctx context.Context, magnetID string, res MagnetResult) {
	magnetID = strings.TrimSpace(magnetID)
	res.Magnet = strings.TrimSpace(res.Magnet)
	if n == nil || magnetID == "" || res.Magnet == "" {
		return
	}
	res.MagnetID = magnetID
	cp := cloneMagnetResult(res)
	n.mu.Lock()
	if n.magnetCache == nil {
		n.magnetCache = make(map[string]MagnetResult)
	}
	n.magnetCache[magnetID] = cloneMagnetResult(cp)
	saveFn := n.SaveCachedMagnet
	n.mu.Unlock()
	if saveFn != nil {
		saveFn(ctx, magnetID, cp)
	}
}

func (n *NativeClient) now() time.Time {
	if n == nil {
		return time.Now()
	}
	n.mu.RLock()
	fn := n.nowFn
	n.mu.RUnlock()
	if fn != nil {
		return fn()
	}
	return time.Now()
}

func (n *NativeClient) upstreamSnapshot() ([]string, int, string) {
	if n == nil {
		return nil, 0, "https"
	}
	n.mu.RLock()
	hosts := append([]string(nil), n.hosts...)
	port := n.port
	scheme := n.scheme
	n.mu.RUnlock()
	if scheme == "" {
		scheme = "https"
	}
	return hosts, port, scheme
}

// CheckQuotaBlocked returns a quota UpstreamToastError if the daily quota circuit breaker is active.
func (n *NativeClient) CheckQuotaBlocked() error {
	if n == nil {
		return nil
	}
	n.mu.RLock()
	fn := n.nowFn
	blockedUntil := n.quotaBlockedUntil
	msg := n.lastQuotaMsg
	n.mu.RUnlock()
	now := time.Now()
	if fn != nil {
		now = fn()
	}
	if now.Before(blockedUntil) {
		if strings.TrimSpace(msg) == "" {
			msg = ErrDailyQuotaExceeded.Error()
		}
		return &UpstreamToastError{
			Message:       msg,
			QuotaExceeded: true,
		}
	}
	return nil
}

// RecordQuotaBlocked activates the daily quota circuit breaker until the next Asia/Shanghai midnight.
func (n *NativeClient) RecordQuotaBlocked(msg string) {
	if n == nil {
		return
	}
	now := n.now()
	fullMsg := prefixHHKanToast(msg)
	n.mu.Lock()
	n.quotaBlockedUntil = nextShanghaiMidnight(now)
	n.lastQuotaMsg = fullMsg
	n.mu.Unlock()
}

func (n *NativeClient) effectiveTimeout(override time.Duration) time.Duration {
	if override > 0 {
		return override
	}
	if n != nil && n.timeout > 0 {
		return n.timeout
	}
	return 20 * time.Second
}

// Health verifies connectivity to at least one upstream hhkan API host.
func (n *NativeClient) Health(ctx context.Context) (bool, string) {
	hosts, port, _ := n.upstreamSnapshot()
	if len(hosts) == 0 {
		return false, "no hhkan upstream hosts configured"
	}
	var lastErr error
	for _, host := range hosts {
		addr := net.JoinHostPort(host, strconv.Itoa(port))
		dialCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		dialer := &tls.Dialer{
			NetDialer: &net.Dialer{Timeout: 5 * time.Second},
			Config:    &tls.Config{InsecureSkipVerify: true}, //nolint:gosec
		}
		conn, err := dialer.DialContext(dialCtx, "tcp", addr)
		cancel()
		if err == nil {
			_ = conn.Close()
			return true, "builtin:" + host
		}
		lastErr = err
	}
	if lastErr != nil {
		return false, fmt.Sprintf("builtin upstream unreachable: %v", lastErr)
	}
	return false, "builtin upstream unreachable"
}

// Search queries /vod/search/query and stores results for legacy index-based calls.
func (n *NativeClient) Search(ctx context.Context, query string, limit int, timeout time.Duration) ([]SearchItem, string, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return nil, "", errors.New("q required")
	}
	if limit <= 0 {
		limit = 20
	}
	params := []queryPair{
		{k: "appId", v: "hkan"},
		{k: "channelId", v: "0"},
		{k: "k", v: query},
		{k: "next", v: ""},
		{k: "os", v: "android"},
		{k: "userChannel", v: "c300000"},
		{k: "userLevel", v: "2"},
	}
	obj, err := n.callAnyHost(ctx, "/vod/search/query", params, timeout, func(m map[string]any) bool {
		if m == nil {
			return false
		}
		_, hasItems := m["items"]
		return hasItems
	})
	if err != nil {
		return nil, "", err
	}
	rawItems, _ := obj["items"].([]any)
	items := make([]SearchItem, 0, min(len(rawItems), limit))
	for _, raw := range rawItems {
		m, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		title := strings.TrimSpace(stripHTMLTags(flexString(m["title"])))
		vid := strings.TrimSpace(flexString(m["id"]))
		if title == "" || vid == "" || vid == "0" {
			continue // skip ad placeholders (id=0)
		}
		channelName := strings.TrimSpace(flexString(m["channelName"]))
		bottomLabel := strings.TrimSpace(flexString(m["bottomLabel"]))
		year := ""
		if ym, ok := m["year"].(map[string]any); ok {
			year = strings.TrimSpace(flexString(ym["name"]))
		}
		var labels []string
		if rawLabels, ok := m["labels"].([]any); ok {
			for _, rl := range rawLabels {
				if lm, ok := rl.(map[string]any); ok {
					if name := strings.TrimSpace(flexString(lm["name"])); name != "" {
						labels = append(labels, name)
					}
				}
			}
		}
		var areas []string
		if rawAreas, ok := m["area"].([]any); ok {
			for _, ra := range rawAreas {
				if am, ok := ra.(map[string]any); ok {
					if name := strings.TrimSpace(flexString(am["name"])); name != "" {
						areas = append(areas, name)
					}
				}
			}
		}
		areaStr := strings.Join(areas, ", ")
		texts := make([]string, 0, 5+len(labels))
		if channelName != "" {
			texts = append(texts, channelName)
		}
		texts = append(texts, labels...)
		texts = append(texts, title)
		if year != "" {
			texts = append(texts, year)
		}
		if areaStr != "" {
			texts = append(texts, areaStr)
		}
		if bottomLabel != "" {
			texts = append(texts, bottomLabel)
		}
		it := SearchItem{
			I:       len(items),
			VodID:   vid,
			Title:   title,
			Texts:   texts,
			Year:    year,
			Type:    channelName,
			Regions: areaStr,
		}
		decorate(&it)
		if it.Year == "" && year != "" {
			it.Year = year
		}
		if it.Type == "" && channelName != "" {
			it.Type = channelName
		}
		if it.Regions == "" && areaStr != "" {
			it.Regions = areaStr
		}
		items = append(items, it)
		if len(items) >= limit {
			break
		}
	}

	n.mu.Lock()
	n.lastItems = make(map[int]SearchItem, len(items))
	for _, it := range items {
		n.lastItems[it.I] = it
	}
	n.mu.Unlock()

	return items, "", nil
}

// Open fetches detail metadata for a search result by index.
func (n *NativeClient) Open(ctx context.Context, idx int, timeout time.Duration) (*OpenResult, error) {
	n.mu.RLock()
	it, ok := n.lastItems[idx]
	n.mu.RUnlock()
	if !ok {
		return nil, errors.New("index not found (search first)")
	}
	detail, err := n.fetchDetail(ctx, it.VodID, timeout)
	if err != nil {
		return nil, err
	}
	mu := strings.TrimSpace(flexString(detail["magnetUrl"]))
	summary := strings.TrimSpace(flexString(detail["summary"]))
	var texts []string
	if summary != "" {
		texts = []string{summary}
	}
	return &OpenResult{
		Title: it.Title,
		HasBT: mu != "",
		Texts: texts,
	}, nil
}

// BTByVod fetches the torrent/magnet list for a vodId (stateless).
func (n *NativeClient) BTByVod(ctx context.Context, vodID string, timeout time.Duration) (*BTResult, error) {
	return n.btForVod(ctx, strings.TrimSpace(vodID), "", timeout)
}

// BT fetches the torrent/magnet list for a search result index.
func (n *NativeClient) BT(ctx context.Context, idx int, timeout time.Duration) (*BTResult, error) {
	n.mu.RLock()
	it, ok := n.lastItems[idx]
	n.mu.RUnlock()
	if !ok {
		return nil, errors.New("index not found (search first)")
	}
	return n.btForVod(ctx, it.VodID, it.Title, timeout)
}

func (n *NativeClient) btForVod(ctx context.Context, vodID, fallbackTitle string, timeout time.Duration) (*BTResult, error) {
	if vodID == "" {
		return nil, errors.New("vodId is required")
	}
	detail, err := n.fetchDetail(ctx, vodID, timeout)
	if err != nil {
		return nil, err
	}
	title := strings.TrimSpace(fallbackTitle)
	if title == "" {
		title = strings.TrimSpace(stripHTMLTags(flexString(detail["title"])))
	}
	magnetURL := strings.TrimSpace(flexString(detail["magnetUrl"]))
	if magnetURL == "" {
		return &BTResult{
			Title: title,
			HasBT: false,
			Count: 0,
			Items: []BTItem{},
			Note:  "该资源没有网盘/BT 入口（服务端未下发）",
		}, nil
	}
	magnetKey := extractMagnetKey(magnetURL)
	if magnetKey == "" {
		return &BTResult{
			Title: title,
			HasBT: false,
			Count: 0,
			Items: []BTItem{},
			Note:  "该资源没有有效的 BT 入口参数",
		}, nil
	}
	mg, err := n.fetchMagnets(ctx, magnetKey, timeout)
	if err != nil {
		return nil, err
	}
	entries := make([]BTItem, 0, 8)
	if rawGroups, ok := mg["magnets"].([]any); ok {
		for _, rg := range rawGroups {
			gm, ok := rg.(map[string]any)
			if !ok {
				continue
			}
			rawItems, _ := gm["items"].([]any)
			for _, ri := range rawItems {
				im, ok := ri.(map[string]any)
				if !ok {
					continue
				}
				entries = append(entries, BTItem{
					J:        len(entries),
					MagnetID: strings.TrimSpace(flexString(im["id"])),
					Name:     strings.TrimSpace(flexString(im["fileName"])),
					Size:     strings.TrimSpace(flexString(im["fileSize"])),
				})
			}
		}
	}
	var netdisk []string
	if rawNetdisk, ok := mg["netdisk"].([]any); ok {
		for _, rn := range rawNetdisk {
			if nm, ok := rn.(map[string]any); ok {
				if t := strings.TrimSpace(flexString(nm["title"])); t != "" {
					netdisk = append(netdisk, t)
				}
			}
		}
	}

	n.mu.Lock()
	n.lastBT = append([]BTItem(nil), entries...)
	n.lastNetdisk = netdisk
	n.mu.Unlock()

	return &BTResult{
		Title: title,
		HasBT: true,
		Count: len(entries),
		Items: entries,
	}, nil
}

// MagnetByID resolves a magnet link by magnetId (stateless).
func (n *NativeClient) MagnetByID(ctx context.Context, magnetID string, timeout time.Duration) (*MagnetResult, error) {
	magnetID = strings.TrimSpace(magnetID)
	if magnetID == "" {
		return nil, errors.New("magnetId is required")
	}
	if cached, ok := n.LookupCachedMagnet(ctx, magnetID); ok {
		return &cached, nil
	}
	if quotaErr := n.CheckQuotaBlocked(); quotaErr != nil {
		return nil, quotaErr
	}
	md, err := n.fetchMagnetDetail(ctx, magnetID, timeout)
	if err != nil {
		return nil, err
	}
	if toastErr, ok := parseUpstreamToast(md); ok {
		if toastErr.QuotaExceeded {
			n.RecordQuotaBlocked(toastErr.Message)
		}
		return nil, toastErr
	}
	name := strings.TrimSpace(flexString(md["fileName"]))
	n.mu.RLock()
	panList := append([]string(nil), n.lastNetdisk...)
	n.mu.RUnlock()
	res := MagnetResult{
		BT:       name,
		Name:     name,
		MagnetID: magnetID,
		Magnet:   strings.TrimSpace(flexString(md["magnet"])),
		Size:     strings.TrimSpace(flexString(md["fileSize"])),
		PanList:  panList,
	}
	if res.Magnet != "" {
		n.CacheMagnet(ctx, magnetID, res)
	}
	return &res, nil
}

// Magnet resolves a magnet link by index j from the last BT call.
func (n *NativeClient) Magnet(ctx context.Context, j int, timeout time.Duration) (*MagnetResult, error) {
	n.mu.RLock()
	var magnetID string
	if j >= 0 && j < len(n.lastBT) {
		magnetID = n.lastBT[j].MagnetID
	}
	n.mu.RUnlock()
	if magnetID == "" {
		return nil, errors.New("magnetId / vodId+j required (call /bt first)")
	}
	return n.MagnetByID(ctx, magnetID, timeout)
}

func (n *NativeClient) fetchDetail(ctx context.Context, vodID string, timeout time.Duration) (map[string]any, error) {
	params := []queryPair{
		{k: "vodId", v: vodID},
		{k: "os", v: "android"},
		{k: "appId", v: "hkan"},
		{k: "userLevel", v: "2"},
	}
	return n.callAnyHost(ctx, "/v2/vod/detail.capi", params, timeout, func(m map[string]any) bool {
		return m != nil && strings.TrimSpace(flexString(m["id"])) != ""
	})
}

func (n *NativeClient) fetchMagnets(ctx context.Context, magnetKey string, timeout time.Duration) (map[string]any, error) {
	params := append([]queryPair{{k: "id", v: magnetKey}}, nativeBaseParams()...)
	return n.callAnyHost(ctx, "/vod/magnets.capi", params, timeout, func(m map[string]any) bool {
		if m == nil {
			return false
		}
		_, hasM := m["magnets"]
		_, hasN := m["netdisk"]
		return hasM || hasN
	})
}

func (n *NativeClient) fetchMagnetDetail(ctx context.Context, magnetID string, timeout time.Duration) (map[string]any, error) {
	params := append([]queryPair{{k: "magnetId", v: magnetID}}, nativeBaseParams()...)
	return n.callAnyHost(ctx, "/vod/magnet/detail", params, timeout, func(m map[string]any) bool {
		if m == nil {
			return false
		}
		if strings.TrimSpace(flexString(m["magnet"])) != "" {
			return true
		}
		_, isToast := parseUpstreamToast(m)
		return isToast
	})
}

func nativeBaseParams() []queryPair {
	return []queryPair{
		{k: "os", v: "android"},
		{k: "appId", v: "hkan"},
		{k: "userChannel", v: "c300000"},
		{k: "userLevel", v: "2"},
	}
}

func (n *NativeClient) callAnyHost(
	ctx context.Context,
	path string,
	params []queryPair,
	timeout time.Duration,
	valid func(map[string]any) bool,
) (map[string]any, error) {
	hosts, _, _ := n.upstreamSnapshot()
	if len(hosts) == 0 {
		return nil, errors.New("hhkan upstream hosts not configured")
	}
	var lastErr error
	var lastObj map[string]any
	for _, host := range hosts {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		obj, err := n.callHost(ctx, host, path, params, timeout)
		if err != nil {
			lastErr = err
			continue
		}
		if valid == nil || valid(obj) {
			return obj, nil
		}
		lastObj = obj
	}
	if lastObj != nil {
		return lastObj, nil
	}
	if lastErr != nil {
		return nil, lastErr
	}
	return nil, fmt.Errorf("hhkan upstream %s returned empty payload", path)
}

func (n *NativeClient) callHost(
	ctx context.Context,
	host, path string,
	params []queryPair,
	timeout time.Duration,
) (map[string]any, error) {
	reqTimeout := n.effectiveTimeout(timeout)
	reqCtx, cancel := context.WithTimeout(ctx, reqTimeout)
	defer cancel()

	ordered := buildOrderedQuery(params)
	ts := strconv.FormatInt(n.now().UnixMilli(), 10)
	sign := signNativeRequest(path, params, ts)

	_, port, scheme := n.upstreamSnapshot()
	hostPort := host
	if port > 0 {
		hostPort = net.JoinHostPort(host, strconv.Itoa(port))
	}
	rawURL := fmt.Sprintf("%s://%s%s?%s", scheme, hostPort, path, ordered)
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	req.Host = hostPort
	// Preserve exact header names expected by the hhkan upstream gateway.
	req.Header["x-cdn"] = []string{"1"}
	req.Header["x-token"] = []string{nativeToken}
	req.Header["user-agent"] = []string{nativeUserAgent}
	req.Header["appid"] = []string{"hkan"}
	req.Header["os"] = []string{"android"}
	req.Header["appversion"] = []string{"3.5.1"}
	req.Header["package"] = []string{nativePackage}
	req.Header["deviceid"] = []string{nativeDeviceID}
	req.Header["devicecreatedat"] = []string{nativeDeviceCreatedAt}
	req.Header["userid"] = []string{nativeUserID}
	req.Header["deviceinfo"] = []string{nativeDeviceInfo}
	req.Header["channelid"] = []string{"c300000"}
	req.Header["apiver"] = []string{"v2"}
	req.Header["x-d-video"] = []string{"1"}
	req.Header["st"] = []string{"2"}
	req.Header["ts"] = []string{ts}
	req.Header["sign"] = []string{sign}

	client := &http.Client{Transport: n.transport, Timeout: reqTimeout}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("hhkan upstream %s failed: %w", host, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, fmt.Errorf("hhkan read %s failed: %w", path, err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("hhkan upstream %s %s: HTTP %d", host, path, resp.StatusCode)
	}
	if strings.EqualFold(strings.TrimSpace(resp.Header.Get("encrypted")), "1") {
		decrypted, err := decryptAES256CBC([]byte(nativeAESKey), body)
		if err != nil {
			return nil, fmt.Errorf("hhkan decrypt %s failed: %w", path, err)
		}
		body = decrypted
	}
	obj, err := parseLeadingJSONObject(body)
	if err != nil {
		return nil, fmt.Errorf("hhkan decode %s failed: %w", path, err)
	}
	return obj, nil
}

func buildOrderedQuery(params []queryPair) string {
	parts := make([]string, 0, len(params))
	for _, p := range params {
		parts = append(parts, p.k+"="+quoteAll(p.v))
	}
	return strings.Join(parts, "&")
}

// quoteAll mirrors Python's urllib.parse.quote(s, safe=''), leaving only
// RFC 3986 unreserved characters (ALPHA / DIGIT / '-' / '.' / '_' / '~') intact.
func quoteAll(s string) string {
	const hexChars = "0123456789ABCDEF"
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') ||
			c == '-' || c == '.' || c == '_' || c == '~' {
			b.WriteByte(c)
		} else {
			b.WriteByte('%')
			b.WriteByte(hexChars[c>>4])
			b.WriteByte(hexChars[c&0x0f])
		}
	}
	return b.String()
}

func signNativeRequest(path string, params []queryPair, ts string) string {
	sorted := append([]queryPair(nil), params...)
	sort.SliceStable(sorted, func(i, j int) bool {
		if sorted[i].k != sorted[j].k {
			return sorted[i].k < sorted[j].k
		}
		return sorted[i].v < sorted[j].v
	})
	qParts := make([]string, 0, len(sorted))
	for _, p := range sorted {
		qParts = append(qParts, p.k+"="+p.v)
	}
	q := strings.Join(qParts, "&")
	body := fmt.Sprintf("appId=hkan&deviceCreatedAt=%s&deviceId=%s&st=2&userId=%s",
		nativeDeviceCreatedAt, nativeDeviceID, nativeUserID)
	payload := fmt.Sprintf("get|%s|%s|%s|%s|", path, q, ts, body)
	mac := hmac.New(sha1.New, []byte(nativeSignKey))
	_, _ = mac.Write([]byte(payload))
	return hex.EncodeToString(mac.Sum(nil))
}

func decryptAES256CBC(key, data []byte) ([]byte, error) {
	if len(data) <= 32 {
		return data, nil
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	n := (len(data) / aes.BlockSize) * aes.BlockSize
	if n <= aes.BlockSize {
		return data, nil
	}
	iv := data[:aes.BlockSize]
	ct := data[aes.BlockSize:n]
	out := make([]byte, len(ct))
	cipher.NewCBCDecrypter(block, iv).CryptBlocks(out, ct)
	if len(out) > 0 {
		pad := int(out[len(out)-1])
		if pad >= 1 && pad <= aes.BlockSize && len(out) >= pad {
			validPad := true
			for i := len(out) - pad; i < len(out); i++ {
				if int(out[i]) != pad {
					validPad = false
					break
				}
			}
			if validPad {
				out = out[:len(out)-pad]
			}
		}
	}
	return out, nil
}

func parseLeadingJSONObject(raw []byte) (map[string]any, error) {
	idx := bytes.IndexByte(raw, '{')
	if idx < 0 {
		return nil, errors.New("no JSON object found in response")
	}
	dec := json.NewDecoder(bytes.NewReader(raw[idx:]))
	dec.UseNumber()
	var obj map[string]any
	if err := dec.Decode(&obj); err != nil {
		return nil, err
	}
	return obj, nil
}

func stripHTMLTags(s string) string {
	return htmlTagRe.ReplaceAllString(s, "")
}

func extractMagnetKey(magnetURL string) string {
	magnetURL = strings.TrimSpace(magnetURL)
	if magnetURL == "" {
		return ""
	}
	if u, err := url.Parse(magnetURL); err == nil {
		if id := strings.TrimSpace(u.Query().Get("id")); id != "" {
			return id
		}
	}
	if idx := strings.LastIndex(magnetURL, "id="); idx >= 0 {
		rest := magnetURL[idx+3:]
		if amp := strings.IndexByte(rest, '&'); amp >= 0 {
			rest = rest[:amp]
		}
		return strings.TrimSpace(rest)
	}
	return ""
}

func flexString(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case json.Number:
		return x.String()
	case float64:
		if x == float64(int64(x)) {
			return strconv.FormatInt(int64(x), 10)
		}
		return strconv.FormatFloat(x, 'f', -1, 64)
	case int:
		return strconv.Itoa(x)
	case int64:
		return strconv.FormatInt(x, 10)
	default:
		return fmt.Sprint(x)
	}
}
