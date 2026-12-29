package ptsub

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"mediahub-go/internal/gateway/moviepilot"
)

type mpReadOnlyGetter interface {
	DoReadOnlyGet(ctx context.Context, apiPath string) ([]byte, error)
}

type rawMPSite struct {
	ID          FlexInt64 `json:"id"`
	Name        string    `json:"name"`
	Domain      string    `json:"domain"`
	URL         string    `json:"url"`
	SiteURL     string    `json:"site_url"`
	RSS         string    `json:"rss"`
	RSSURL      string    `json:"rss_url"`
	Cookie      string    `json:"cookie"`
	APIKey      string    `json:"apikey"`
	APIKeyAlt   string    `json:"api_key"`
	Token       string    `json:"token"`
	UA          string    `json:"ua"`
	UserAgent   string    `json:"user_agent"`
	Proxy       FlexBool  `json:"proxy"`
	ProxyAlt    FlexBool  `json:"proxy_enabled"`
	IsActive    *FlexBool `json:"is_active"`
	Enabled     *FlexBool `json:"enabled"`
	Pri         FlexInt64 `json:"pri"`
	Priority    FlexInt64 `json:"priority"`
	AdapterType string    `json:"adapter_type"`
}

type rawMPSiteUserData struct {
	Domain        string      `json:"domain"`
	Name          string      `json:"name"`
	SiteID        FlexInt64   `json:"site_id"`
	Username      string      `json:"username"`
	UserLevel     string      `json:"user_level"`
	JoinAt        string      `json:"join_at"`
	Upload        FlexInt64   `json:"upload"`
	Download      FlexInt64   `json:"download"`
	Ratio         FlexFloat64 `json:"ratio"`
	Bonus         FlexFloat64 `json:"bonus"`
	Seeding       FlexInt64   `json:"seeding"`
	SeedingSize   FlexInt64   `json:"seeding_size"`
	Leeching      FlexInt64   `json:"leeching"`
	MessageUnread FlexInt64   `json:"message_unread"`
	UpdatedDay    string      `json:"updated_day"`
	UpdatedTime   string      `json:"updated_time"`
	ErrMsg        string      `json:"err_msg"`
}

// SyncFromMoviePilot syncs PT sites (and optionally stats and icons) from MoviePilot API.
func (s *Service) SyncFromMoviePilot(ctx context.Context, req MPImportSitesRequest) (*MPImportSitesResult, error) {
	if strings.TrimSpace(req.Mode) == "" {
		req.Mode = "api"
	}
	return s.ImportMPSites(ctx, req)
}

// ImportMPSites imports PT sites from offline MoviePilot JSON or a read-only MoviePilot API call.
// Temporary tokens are kept strictly in memory, NEVER persisted, logged, or echoed.
func (s *Service) ImportMPSites(ctx context.Context, req MPImportSitesRequest) (*MPImportSitesResult, error) {
	mode := strings.ToLower(strings.TrimSpace(req.Mode))
	if mode == "" {
		if strings.TrimSpace(req.RawJSON) != "" || len(req.Sites) > 0 || len(req.Items) > 0 {
			mode = "json"
		} else {
			mode = "api"
		}
	}

	var rawSites []rawMPSite
	var getter mpReadOnlyGetter
	var tempToken string
	res := &MPImportSitesResult{
		Items: []MPImportedSiteSummary{},
	}

	switch mode {
	case "json":
		res.Source = "json"
		parsed, err := parseMPSitesJSON(req.RawJSON, req.Sites, req.Items)
		if err != nil {
			return nil, fmt.Errorf("%w: %v", ErrInvalidArgument, err)
		}
		rawSites = parsed

	case "api":
		res.Source = "moviepilot_api"
		var err error
		getter, tempToken, err = s.resolveMPGetter(req.BaseURL, req.Token)
		if err != nil {
			return nil, err
		}
		body, err := getter.DoReadOnlyGet(ctx, "/api/v1/site/")
		if err != nil {
			return nil, redactError(fmt.Errorf("MoviePilot 站点列表只读拉取失败: %w", err), tempToken)
		}
		parsed, err := decodeMPSitesPayload(body)
		if err != nil {
			return nil, redactError(fmt.Errorf("解析 MoviePilot 站点数据失败: %w", err), tempToken)
		}
		rawSites = parsed

	default:
		return nil, fmt.Errorf("%w: 不支持的导入模式 %q（仅支持 json 或 api）", ErrInvalidArgument, req.Mode)
	}

	iconTargets := make([]iconSyncTarget, 0, len(rawSites))
	for _, raw := range rawSites {
		siteURL := firstNonEmpty(raw.URL, raw.SiteURL)
		domain := NormalizeDomain(firstNonEmpty(raw.Domain, siteURL))
		name := strings.TrimSpace(raw.Name)
		if name == "" {
			name = domain
		}
		if domain == "" || name == "" {
			res.Skipped++
			continue
		}
		if siteURL == "" {
			siteURL = "https://" + domain
		}

		rssURL := firstNonEmpty(raw.RSS, raw.RSSURL)
		cookie := strings.TrimSpace(raw.Cookie)
		apiKey := firstNonEmpty(raw.APIKey, raw.APIKeyAlt, raw.Token)
		ua := firstNonEmpty(raw.UA, raw.UserAgent)
		proxyEnabled := bool(raw.Proxy) || bool(raw.ProxyAlt)
		enabled := true
		if raw.IsActive != nil {
			enabled = bool(*raw.IsActive)
		} else if raw.Enabled != nil {
			enabled = bool(*raw.Enabled)
		}
		if !enabled && !req.IncludeInactive {
			res.Skipped++
			continue
		}
		priority := int(raw.Pri)
		if priority <= 0 {
			priority = int(raw.Priority)
		}
		if priority <= 0 {
			priority = 100
		}
		var mpIDPtr *int64
		if raw.ID > 0 {
			v := int64(raw.ID)
			mpIDPtr = &v
			iconTargets = append(iconTargets, iconSyncTarget{Domain: domain, MPSiteID: v})
		}
		adapterType := NormalizeAdapterType(raw.AdapterType, domain)

		existing, err := s.store.GetSiteByDomain(ctx, domain)
		if err != nil && !errors.Is(err, ErrNotFound) {
			return nil, err
		}

		if existing == nil {
			created, cErr := s.store.CreateSite(ctx, PTSite{
				Name:          name,
				Domain:        domain,
				SiteURL:       strings.TrimRight(siteURL, "/"),
				AdapterType:   adapterType,
				RSSURL:        rssURL,
				Cookie:        cookie,
				APIKey:        apiKey,
				UserAgent:     ua,
				ProxyEnabled:  proxyEnabled,
				RSSEnabled:    rssURL != "",
				SearchEnabled: true,
				Priority:      priority,
				Enabled:       enabled,
				MPSiteID:      mpIDPtr,
			})
			if cErr != nil {
				return nil, cErr
			}
			res.Added++
			res.Items = append(res.Items, MPImportedSiteSummary{
				ID:          created.ID,
				Name:        created.Name,
				Domain:      created.Domain,
				AdapterType: created.AdapterType,
				Action:      "added",
				HasRSSURL:   strings.TrimSpace(created.RSSURL) != "",
				HasCookie:   strings.TrimSpace(created.Cookie) != "",
				HasAPIKey:   strings.TrimSpace(created.APIKey) != "",
			})
			continue
		}

		// Idempotent update by normalized domain; preserve stored secrets if incoming field is empty.
		merged := *existing
		merged.Name = name
		merged.SiteURL = strings.TrimRight(siteURL, "/")
		merged.AdapterType = adapterType
		if rssURL != "" {
			merged.RSSURL = rssURL
			merged.rawRSSURLEnc = ""
		}
		if cookie != "" {
			merged.Cookie = cookie
			merged.rawCookieEnc = ""
		}
		if apiKey != "" {
			merged.APIKey = apiKey
			merged.rawAPIKeyEnc = ""
		}
		if ua != "" {
			merged.UserAgent = ua
		}
		merged.ProxyEnabled = proxyEnabled
		merged.Priority = priority
		merged.Enabled = enabled
		if mpIDPtr != nil {
			merged.MPSiteID = mpIDPtr
		}
		if merged.RSSURL != "" {
			merged.RSSEnabled = true
		}

		updated, uErr := s.store.UpdateSite(ctx, existing.ID, merged)
		if uErr != nil {
			return nil, uErr
		}
		res.Updated++
		res.Items = append(res.Items, MPImportedSiteSummary{
			ID:          updated.ID,
			Name:        updated.Name,
			Domain:      updated.Domain,
			AdapterType: updated.AdapterType,
			Action:      "updated",
			HasRSSURL:   strings.TrimSpace(updated.RSSURL) != "",
			HasCookie:   strings.TrimSpace(updated.Cookie) != "",
			HasAPIKey:   strings.TrimSpace(updated.APIKey) != "",
		})
	}

	if mode == "api" && getter != nil {
		if req.SyncStats {
			count, sErr := s.syncSnapshotsFromMPSites(ctx, getter, tempToken, rawSites)
			if sErr != nil {
				res.StatsError = redactError(sErr, tempToken).Error()
			} else {
				res.StatsSynced = count
			}
		}
		if req.SyncIcons {
			iconStats := s.syncSiteIconsFromMP(ctx, getter, iconTargets, req.ForceIcons)
			res.IconsSynced = iconStats.Synced
			res.IconsSkipped = iconStats.Skipped
			res.IconsFailed = iconStats.Failed
		}
	}

	return res, nil
}

// SyncMPSnapshot performs strictly read-only GET requests to MP /api/v1/site/ and
// /api/v1/site/userdata/latest, merging and persisting results into pt_site_snapshots,
// and optionally caching validated site icons into pt_site_icons.
func (s *Service) SyncMPSnapshot(ctx context.Context, req MPSnapshotSyncRequest) (*MPSnapshotResponse, error) {
	getter, tempToken, err := s.resolveMPGetter(req.BaseURL, req.Token)
	if err != nil {
		return nil, err
	}
	sitesRaw, err := getter.DoReadOnlyGet(ctx, "/api/v1/site/")
	if err != nil {
		return nil, redactError(fmt.Errorf("拉取 MoviePilot 站点清单失败: %w", err), tempToken)
	}
	sites, err := decodeMPSitesPayload(sitesRaw)
	if err != nil {
		return nil, redactError(fmt.Errorf("解析 MoviePilot 站点清单失败: %w", err), tempToken)
	}

	if _, err := s.syncSnapshotsFromMPSites(ctx, getter, tempToken, sites); err != nil {
		return nil, err
	}

	var iconStats iconSyncStats
	if req.SyncIcons == nil || *req.SyncIcons {
		targets := s.resolveIconTargetsForSnapshotSync(ctx, sites, req.SiteID)
		iconStats = s.syncSiteIconsFromMP(ctx, getter, targets, req.ForceIcons)
	}

	resp, err := s.ListMPSnapshots(ctx)
	if err != nil {
		return nil, err
	}
	resp.IconsSynced = iconStats.Synced
	resp.IconsSkipped = iconStats.Skipped
	resp.IconsFailed = iconStats.Failed
	return resp, nil
}

func (s *Service) resolveIconTargetsForSnapshotSync(ctx context.Context, mpSites []rawMPSite, siteID int64) []iconSyncTarget {
	if siteID > 0 {
		localSite, err := s.store.GetSite(ctx, siteID)
		if err != nil || localSite == nil {
			return nil
		}
		if localSite.MPSiteID != nil && *localSite.MPSiteID > 0 {
			return []iconSyncTarget{{Domain: localSite.Domain, MPSiteID: *localSite.MPSiteID}}
		}
		localNorm := NormalizeDomain(localSite.Domain)
		for _, ms := range mpSites {
			if ms.ID <= 0 {
				continue
			}
			d := NormalizeDomain(firstNonEmpty(ms.Domain, ms.URL, ms.SiteURL))
			if d != "" && d == localNorm {
				return []iconSyncTarget{{Domain: d, MPSiteID: int64(ms.ID)}}
			}
		}
		return nil
	}

	targets := make([]iconSyncTarget, 0, len(mpSites))
	for _, ms := range mpSites {
		if ms.ID <= 0 {
			continue
		}
		d := NormalizeDomain(firstNonEmpty(ms.Domain, ms.URL, ms.SiteURL))
		if d == "" {
			continue
		}
		targets = append(targets, iconSyncTarget{Domain: d, MPSiteID: int64(ms.ID)})
	}
	return targets
}

func (s *Service) syncSnapshotsFromMPSites(ctx context.Context, getter mpReadOnlyGetter, tempToken string, sites []rawMPSite) (int, error) {
	userdataRaw, udErr := getter.DoReadOnlyGet(ctx, "/api/v1/site/userdata/latest")
	if udErr != nil {
		return 0, redactError(fmt.Errorf("拉取 MoviePilot 站点统计快照失败（已保留上次成功快照）: %w", udErr), tempToken)
	}
	if len(bytes.TrimSpace(userdataRaw)) == 0 {
		return 0, fmt.Errorf("MoviePilot 站点统计接口返回空数据（已保留上次成功快照）")
	}
	udList, dErr := decodeMPUserDataPayload(userdataRaw)
	if dErr != nil {
		return 0, redactError(fmt.Errorf("解析 MoviePilot 站点统计快照失败（已保留上次成功快照）: %w", dErr), tempToken)
	}

	userdataByDomain := make(map[string]rawMPSiteUserData, len(udList))
	userdataByID := make(map[int64]rawMPSiteUserData, len(udList))
	for _, ud := range udList {
		if d := NormalizeDomain(ud.Domain); d != "" {
			userdataByDomain[d] = ud
		}
		if ud.SiteID > 0 {
			userdataByID[int64(ud.SiteID)] = ud
		}
	}

	// Load existing snapshots so any site missing from the latest userdata list preserves its prior good metrics.
	prevByID := make(map[int64]PTSiteSnapshot)
	prevByDomain := make(map[string]PTSiteSnapshot)
	if existingSnaps, lErr := s.store.ListSiteSnapshots(ctx); lErr == nil {
		for _, prev := range existingSnaps {
			if prev.MPSiteID > 0 {
				prevByID[prev.MPSiteID] = prev
			}
			if prev.Domain != "" {
				prevByDomain[prev.Domain] = prev
			}
		}
	}

	now := s.nowFn().UTC().Format(time.RFC3339Nano)
	snaps := make([]PTSiteSnapshot, 0, len(sites))
	for idx, site := range sites {
		mpID := int64(site.ID)
		if mpID <= 0 {
			mpID = int64(idx + 1)
		}
		siteURL := firstNonEmpty(site.URL, site.SiteURL)
		domain := NormalizeDomain(firstNonEmpty(site.Domain, siteURL))
		enabled := true
		if site.IsActive != nil {
			enabled = bool(*site.IsActive)
		} else if site.Enabled != nil {
			enabled = bool(*site.Enabled)
		}
		sn := PTSiteSnapshot{
			MPSiteID: mpID,
			Name:     firstNonEmpty(site.Name, domain),
			Domain:   domain,
			SiteURL:  strings.TrimRight(siteURL, "/"),
			Enabled:  enabled,
			SyncedAt: now,
		}
		ud, ok := userdataByDomain[domain]
		if !ok {
			ud, ok = userdataByID[mpID]
		}
		if ok {
			sn.Username = strings.TrimSpace(ud.Username)
			sn.UserLevel = strings.TrimSpace(ud.UserLevel)
			sn.UploadBytes = int64(ud.Upload)
			sn.DownloadBytes = int64(ud.Download)
			sn.Ratio = float64(ud.Ratio)
			sn.RatioInfinite = sn.UploadBytes > 0 && sn.DownloadBytes == 0 && sn.Ratio == 0
			sn.Bonus = float64(ud.Bonus)
			sn.Seeding = int(ud.Seeding)
			sn.SeedingSizeBytes = int64(ud.SeedingSize)
			sn.Leeching = int(ud.Leeching)
			sn.MessageUnread = int(ud.MessageUnread)
			sn.JoinAt = strings.TrimSpace(ud.JoinAt)
			sn.UpdatedAtRemote = strings.TrimSpace(strings.TrimSpace(ud.UpdatedDay) + " " + strings.TrimSpace(ud.UpdatedTime))
			sn.Error = strings.TrimSpace(ud.ErrMsg)
			sn.HasData = sn.Username != "" || sn.UploadBytes > 0 || sn.DownloadBytes > 0 || sn.Seeding > 0 || sn.Bonus > 0
		} else {
			prev, hasPrev := prevByID[mpID]
			if !hasPrev && domain != "" {
				prev, hasPrev = prevByDomain[domain]
			}
			if hasPrev && prev.HasData {
				sn.Username = prev.Username
				sn.UserLevel = prev.UserLevel
				sn.UploadBytes = prev.UploadBytes
				sn.DownloadBytes = prev.DownloadBytes
				sn.Ratio = prev.Ratio
				sn.RatioInfinite = prev.RatioInfinite
				sn.Bonus = prev.Bonus
				sn.Seeding = prev.Seeding
				sn.SeedingSizeBytes = prev.SeedingSizeBytes
				sn.Leeching = prev.Leeching
				sn.MessageUnread = prev.MessageUnread
				sn.JoinAt = prev.JoinAt
				sn.UpdatedAtRemote = prev.UpdatedAtRemote
				sn.HasData = prev.HasData
				sn.Error = prev.Error
				if prev.SyncedAt != "" {
					sn.SyncedAt = prev.SyncedAt
				}
			}
		}
		snaps = append(snaps, sn)
	}

	if err := s.store.UpsertSiteSnapshots(ctx, snaps); err != nil {
		return 0, err
	}
	return len(snaps), nil
}

func (s *Service) ListMPSnapshots(ctx context.Context) (*MPSnapshotResponse, error) {
	items, err := s.store.ListSiteSnapshots(ctx)
	if err != nil {
		return nil, err
	}
	syncedAt := ""
	for _, it := range items {
		if it.SyncedAt > syncedAt {
			syncedAt = it.SyncedAt
		}
	}
	return &MPSnapshotResponse{
		SyncedAt: syncedAt,
		Total:    len(items),
		Items:    items,
	}, nil
}

var awsIPv6MetadataAddr = netip.MustParseAddr("fd00:ec2::254")

// validateTemporaryMPBaseURL validates a user-supplied temporary MoviePilot URL:
// only http/https schemes with non-empty host, no userinfo/query/fragment,
// and blocks link-local / cloud metadata IPs (169.254.0.0/16, fe80::/10, fd00:ec2::254).
func validateTemporaryMPBaseURL(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	u, err := url.Parse(trimmed)
	if err != nil {
		return "", fmt.Errorf("%w: MoviePilot 地址格式无效", ErrInvalidArgument)
	}
	scheme := strings.ToLower(strings.TrimSpace(u.Scheme))
	if scheme != "http" && scheme != "https" {
		return "", fmt.Errorf("%w: MoviePilot 地址仅支持 http 或 https 协议", ErrInvalidArgument)
	}
	host := strings.TrimSpace(u.Hostname())
	if host == "" {
		return "", fmt.Errorf("%w: MoviePilot 地址缺少有效主机名", ErrInvalidArgument)
	}
	if u.User != nil {
		return "", fmt.Errorf("%w: MoviePilot 地址禁止包含用户名/密码凭据", ErrInvalidArgument)
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("%w: MoviePilot 地址禁止包含查询参数或锚点", ErrInvalidArgument)
	}
	lowerHost := strings.ToLower(strings.TrimSuffix(host, "."))
	if lowerHost == "metadata.google.internal" || lowerHost == "metadata.goog" {
		return "", fmt.Errorf("%w: MoviePilot 地址禁止指向云元数据服务", ErrInvalidArgument)
	}
	if addr, parseErr := netip.ParseAddr(host); parseErr == nil {
		unmapped := addr.Unmap()
		if unmapped.IsLinkLocalUnicast() || unmapped.IsLinkLocalMulticast() || unmapped.IsUnspecified() || unmapped == awsIPv6MetadataAddr {
			return "", fmt.Errorf("%w: MoviePilot 地址禁止指向链路本地或云元数据地址", ErrInvalidArgument)
		}
	}
	return strings.TrimRight(u.String(), "/"), nil
}

func noRedirectMPHTTPClient(base *http.Client, timeout time.Duration) *http.Client {
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	var hc http.Client
	if base != nil {
		hc = *base
	} else {
		hc = http.Client{Timeout: timeout}
	}
	if hc.Timeout <= 0 {
		hc.Timeout = timeout
	}
	hc.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	return &hc
}

func (s *Service) resolveMPGetter(baseURL, token string) (mpReadOnlyGetter, string, error) {
	b := strings.TrimSpace(baseURL)
	t := strings.TrimSpace(token)

	// No temporary overrides: reuse configured MoviePilot client with redirects disabled
	// so X-API-KEY / Authorization headers cannot leak on cross-host 3xx redirects.
	if b == "" && t == "" {
		if cfgClient, ok := s.moviepilot.(*moviepilot.HTTPClient); ok && cfgClient != nil && cfgClient.Configured() {
			c, err := cfgClient.CloneNoRedirect("", "", s.mpHTTPClient)
			if err != nil {
				return nil, "", fmt.Errorf("%w: MoviePilot 连接参数无效: %v", ErrInvalidArgument, err)
			}
			return c, "", nil
		}
		if s.moviepilot != nil && s.moviepilot.Configured() {
			if g, ok := s.moviepilot.(mpReadOnlyGetter); ok {
				return g, "", nil
			}
		}
		return nil, "", fmt.Errorf("%w: 未配置 MoviePilot，请传入临时 base_url + token 或使用离线 JSON 导入", ErrInvalidArgument)
	}

	// Validate user-supplied temporary base_url before any outbound request.
	if b != "" {
		validated, err := validateTemporaryMPBaseURL(b)
		if err != nil {
			return nil, t, err
		}
		b = validated
	}

	// Allow base_url and token to independently fall back to the configured MoviePilot client.
	if cfgClient, ok := s.moviepilot.(*moviepilot.HTTPClient); ok && cfgClient != nil {
		if b == "" && strings.TrimSpace(cfgClient.BaseURL()) == "" {
			return nil, t, fmt.Errorf("%w: 未配置系统 MoviePilot 地址，请提供临时 base_url", ErrInvalidArgument)
		}
		if t == "" && !cfgClient.HasToken() {
			return nil, t, fmt.Errorf("%w: 未配置系统 MoviePilot API Token，请提供临时 token", ErrInvalidArgument)
		}
		c, err := cfgClient.CloneNoRedirect(b, t, s.mpHTTPClient)
		if err != nil {
			return nil, t, fmt.Errorf("%w: MoviePilot 连接参数无效: %v", ErrInvalidArgument, redactError(err, t))
		}
		return c, t, nil
	}

	noRedirClient := noRedirectMPHTTPClient(s.mpHTTPClient, 15*time.Second)
	if b == "" && s.moviepilot != nil {
		b = strings.TrimSpace(s.moviepilot.BaseURL())
	}
	if b == "" || t == "" {
		return nil, t, fmt.Errorf("%w: 缺少 MoviePilot 地址或 API Token，请补全临时参数或先配置系统 MoviePilot", ErrInvalidArgument)
	}
	c, err := moviepilot.NewClientWithOptions(moviepilot.Options{
		BaseURL:    b,
		Token:      t,
		Timeout:    15 * time.Second,
		HTTPClient: noRedirClient,
	})
	if err != nil {
		return nil, t, fmt.Errorf("%w: MoviePilot 连接参数无效: %v", ErrInvalidArgument, redactError(err, t))
	}
	return c, t, nil
}

func parseMPSitesJSON(rawJSON string, sitesArr, itemsArr []json.RawMessage) ([]rawMPSite, error) {
	arr := sitesArr
	if len(arr) == 0 {
		arr = itemsArr
	}
	if len(arr) > 0 {
		out := make([]rawMPSite, 0, len(arr))
		for _, raw := range arr {
			var s rawMPSite
			if err := json.Unmarshal(raw, &s); err != nil {
				return nil, fmt.Errorf("站点 JSON 数组元素解析失败: %w", err)
			}
			out = append(out, s)
		}
		return out, nil
	}
	trimmed := strings.TrimSpace(rawJSON)
	if trimmed == "" {
		return nil, fmt.Errorf("请粘贴 MoviePilot 导出的站点 JSON 数据")
	}
	return decodeMPSitesPayload([]byte(trimmed))
}

func decodeMPSitesPayload(data []byte) ([]rawMPSite, error) {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return []rawMPSite{}, nil
	}
	if trimmed[0] == '[' {
		var out []rawMPSite
		if err := json.Unmarshal(trimmed, &out); err != nil {
			return nil, err
		}
		return out, nil
	}
	var env struct {
		Data  []rawMPSite `json:"data"`
		Items []rawMPSite `json:"items"`
		Sites []rawMPSite `json:"sites"`
	}
	if err := json.Unmarshal(trimmed, &env); err != nil {
		return nil, err
	}
	switch {
	case len(env.Data) > 0:
		return env.Data, nil
	case len(env.Items) > 0:
		return env.Items, nil
	case len(env.Sites) > 0:
		return env.Sites, nil
	default:
		return []rawMPSite{}, nil
	}
}

func decodeMPUserDataPayload(data []byte) ([]rawMPSiteUserData, error) {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return []rawMPSiteUserData{}, nil
	}
	if trimmed[0] == '[' {
		var out []rawMPSiteUserData
		if err := json.Unmarshal(trimmed, &out); err != nil {
			return nil, err
		}
		return out, nil
	}
	var env struct {
		Data  []rawMPSiteUserData `json:"data"`
		Items []rawMPSiteUserData `json:"items"`
	}
	if err := json.Unmarshal(trimmed, &env); err != nil {
		return nil, err
	}
	if len(env.Data) > 0 {
		return env.Data, nil
	}
	return env.Items, nil
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}
