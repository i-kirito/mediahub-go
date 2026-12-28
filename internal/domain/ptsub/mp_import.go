package ptsub

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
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
		getter, tempToken, err := s.resolveMPGetter(req.BaseURL, req.Token)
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
		}
		if cookie != "" {
			merged.Cookie = cookie
		}
		if apiKey != "" {
			merged.APIKey = apiKey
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
	return res, nil
}

// SyncMPSnapshot performs strictly read-only GET requests to MP /api/v1/site/ and
// /api/v1/site/userdata/latest, merging and persisting results into pt_site_snapshots.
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

	userdataRaw, udErr := getter.DoReadOnlyGet(ctx, "/api/v1/site/userdata/latest")
	userdataByDomain := make(map[string]rawMPSiteUserData)
	userdataByID := make(map[int64]rawMPSiteUserData)
	if udErr == nil && len(bytes.TrimSpace(userdataRaw)) > 0 {
		if udList, dErr := decodeMPUserDataPayload(userdataRaw); dErr == nil {
			for _, ud := range udList {
				if d := NormalizeDomain(ud.Domain); d != "" {
					userdataByDomain[d] = ud
				}
				if ud.SiteID > 0 {
					userdataByID[int64(ud.SiteID)] = ud
				}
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
		} else if udErr != nil {
			sn.Error = redactSecretsText(udErr.Error(), tempToken)
		}
		snaps = append(snaps, sn)
	}

	if err := s.store.UpsertSiteSnapshots(ctx, snaps); err != nil {
		return nil, err
	}
	return s.ListMPSnapshots(ctx)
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

func (s *Service) resolveMPGetter(baseURL, token string) (mpReadOnlyGetter, string, error) {
	b := strings.TrimSpace(baseURL)
	t := strings.TrimSpace(token)
	if b != "" || t != "" {
		if b == "" || t == "" {
			return nil, t, fmt.Errorf("%w: 使用临时 MoviePilot 拉取时必须同时提供 base_url 与 token", ErrInvalidArgument)
		}
		var hc *http.Client
		if s.mpHTTPClient != nil {
			hc = s.mpHTTPClient
		}
		c, err := moviepilot.NewClientWithOptions(moviepilot.Options{
			BaseURL:    b,
			Token:      t,
			Timeout:    15 * time.Second,
			HTTPClient: hc,
		})
		if err != nil {
			return nil, t, fmt.Errorf("%w: MoviePilot 连接参数无效: %v", ErrInvalidArgument, redactError(err, t))
		}
		return c, t, nil
	}
	if s.moviepilot != nil && s.moviepilot.Configured() {
		if g, ok := s.moviepilot.(mpReadOnlyGetter); ok {
			return g, "", nil
		}
	}
	return nil, "", fmt.Errorf("%w: 未配置 MoviePilot，请传入临时 base_url + token 或使用离线 JSON 导入", ErrInvalidArgument)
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
