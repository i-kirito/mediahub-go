package subscription

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"mediahub-go/internal/gateway/moviepilot"
	"mediahub-go/internal/platform/logx"
)

type rawMPSubscribeRecord struct {
	ID            int     `json:"id"`
	Name          string  `json:"name"`
	Title         string  `json:"title"`
	OriginalTitle string  `json:"original_title"`
	Year          FlexInt `json:"year"`
	Type          string  `json:"type"`
	MediaType     string  `json:"media_type"`
	TMDBID        FlexInt `json:"tmdbid"`
	TMDBIDAlt     FlexInt `json:"tmdb_id"`
	IMDBID        string  `json:"imdbid"`
	IMDBIDAlt     string  `json:"imdb_id"`
	Season        FlexInt `json:"season"`
	StartEpisode       FlexInt `json:"start_episode"`
	TotalEpisode       FlexInt `json:"total_episode"`
	TotalEpisodes      FlexInt `json:"total_episodes"`
	DownloadedEpisodes []int   `json:"downloaded_episodes"`
	Poster             string  `json:"poster"`
	PosterPath    string  `json:"poster_path"`
	Description   string  `json:"description"`
	Overview      string  `json:"overview"`
	Include       string  `json:"include"`
	IncludeRegex  string  `json:"include_regex"`
	Exclude       string  `json:"exclude"`
	ExcludeRegex  string  `json:"exclude_regex"`
	SavePath      string  `json:"save_path"`
	State         string  `json:"state"`
	Status        string  `json:"status"`
}

// PreviewMPImport parses offline MoviePilot JSON or performs an in-memory read-only
// fetch against a MoviePilot instance. Tokens are NEVER persisted, logged, or echoed.
func (s *Service) PreviewMPImport(ctx context.Context, req MPImportPreviewRequest) (*MPImportPreviewResponse, error) {
	mode := strings.ToLower(strings.TrimSpace(req.Mode))
	if mode == "" {
		if strings.TrimSpace(req.RawJSON) != "" || len(req.Items) > 0 {
			mode = "json"
		} else {
			mode = "api"
		}
	}

	var rawRecords []rawMPSubscribeRecord
	resp := &MPImportPreviewResponse{
		Items:    []MPPreviewItem{},
		Warnings: []string{},
	}

	switch mode {
	case "json":
		resp.Source = "json"
		parsed, err := parseMPJSONInput(req.RawJSON, req.Items)
		if err != nil {
			return nil, fmt.Errorf("%w: %v", ErrInvalidArgument, err)
		}
		rawRecords = parsed

	case "api":
		resp.Source = "moviepilot_api"
		baseURL := strings.TrimSpace(req.BaseURL)
		token := strings.TrimSpace(req.Token)

		var mpClient moviepilot.Client
		if baseURL != "" || token != "" {
			if baseURL == "" || token == "" {
				return nil, fmt.Errorf("%w: 使用临时 MoviePilot 地址拉取时必须同时提供 base_url 与 token", ErrInvalidArgument)
			}
			validatedURL, vErr := validateMPBaseURL(baseURL)
			if vErr != nil {
				return nil, fmt.Errorf("%w: %v", ErrInvalidArgument, vErr)
			}
			var clonedClient http.Client
			if s.mpHTTPClient != nil {
				clonedClient = *s.mpHTTPClient
			} else {
				clonedClient = http.Client{Timeout: 15 * time.Second}
			}
			// Never follow HTTP redirects on ad-hoc MP requests so X-API-KEY cannot leak cross-host.
			clonedClient.CheckRedirect = func(_ *http.Request, _ []*http.Request) error {
				return http.ErrUseLastResponse
			}
			c, err := moviepilot.NewClientWithOptions(moviepilot.Options{
				BaseURL:    validatedURL,
				Token:      token,
				Timeout:    15 * time.Second,
				HTTPClient: &clonedClient,
			})
			if err != nil {
				return nil, fmt.Errorf("%w: MoviePilot 连接参数无效: %v", ErrInvalidArgument, err)
			}
			mpClient = c
			resp.BaseURL = c.BaseURL()
		} else if s.moviepilot != nil && s.moviepilot.Configured() {
			mpClient = s.moviepilot
			resp.BaseURL = s.moviepilot.BaseURL()
		} else {
			return nil, fmt.Errorf("%w: 未配置 MoviePilot，请填写临时 Base URL + API Token 或切换到 JSON 导入模式", ErrInvalidArgument)
		}

		subItems, err := mpClient.ListSubscribes(ctx)
		if err != nil {
			return nil, fmt.Errorf("MoviePilot 订阅拉取失败: %s", redactChartError(err, token).Error())
		}
		rawRecords = make([]rawMPSubscribeRecord, 0, len(subItems))
		for _, it := range subItems {
			year := parseYearFromDate(it.Year)
			rawRecords = append(rawRecords, rawMPSubscribeRecord{
				ID:           it.ID,
				Name:         it.Name,
				Year:         FlexInt(year),
				Type:         it.Type,
				TMDBID:       FlexInt(it.TMDBID),
				IMDBID:       it.IMDBID,
				Season:       FlexInt(it.Season),
				TotalEpisode: FlexInt(it.TotalEpisode),
				Include:      it.Include,
				Exclude:      it.Exclude,
				SavePath:     it.SavePath,
				State:        it.State,
			})
		}

	default:
		return nil, fmt.Errorf("%w: 不支持的预览模式 %q（仅支持 json 或 api）", ErrInvalidArgument, req.Mode)
	}

	seenKeys := make(map[string]struct{}, len(rawRecords))
	for idx, rec := range rawRecords {
		title := firstNonEmpty(rec.Name, rec.Title)
		if title == "" {
			continue
		}
		mt := normalizeMediaType(firstNonEmpty(rec.MediaType, rec.Type))
		tmdbID := int64(rec.TMDBID)
		if tmdbID <= 0 {
			tmdbID = int64(rec.TMDBIDAlt)
		}
		season := int(rec.Season)
		if mt == "movie" {
			season = 0
		} else if season <= 0 {
			season = 1
		}
		totalEp := int(rec.TotalEpisode)
		if totalEp <= 0 {
			totalEp = int(rec.TotalEpisodes)
		}

		key := fmt.Sprintf("%s:%d:%d:%s:%d", mt, tmdbID, season, NormalizeTitleKey(title), int(rec.Year))
		if _, dup := seenKeys[key]; dup {
			key = fmt.Sprintf("%s#%d", key, idx)
		}
		seenKeys[key] = struct{}{}

		item := MPPreviewItem{
			Key:             key,
			MPID:            rec.ID,
			Title:           title,
			OriginalTitle:   strings.TrimSpace(rec.OriginalTitle),
			MediaType:       mt,
			TMDBID:          tmdbID,
			IMDBID:          firstNonEmpty(rec.IMDBID, rec.IMDBIDAlt),
			Year:            int(rec.Year),
			Season:             season,
			StartEpisode:       int(rec.StartEpisode),
			TotalEpisodes:      totalEp,
			DownloadedEpisodes: nonNilIntSlice(rec.DownloadedEpisodes),
			PosterPath:         firstNonEmpty(rec.PosterPath, rec.Poster),
			Overview:        firstNonEmpty(rec.Overview, rec.Description),
			IncludeRegex:    firstNonEmpty(rec.IncludeRegex, rec.Include),
			ExcludeRegex:    firstNonEmpty(rec.ExcludeRegex, rec.Exclude),
			SaveDirOverride: strings.TrimSpace(rec.SavePath),
			MPState:         firstNonEmpty(rec.State, rec.Status),
		}

		if dup, err := s.store.FindDuplicateContent(ctx, item.MediaType, item.TMDBID, item.Season, item.Title, item.Year, 0); err == nil && dup != nil {
			item.AlreadyInMediaHub = true
			resp.AlreadyInMediaHubNum++
		}
		if s.libraryChecker != nil && item.TMDBID > 0 {
			if inLib, _, err := s.libraryChecker.IsInLibrary(ctx, item.MediaType, item.TMDBID, item.Season); err == nil && inLib {
				item.AlreadyInLibrary = true
				resp.AlreadyInLibraryNum++
			}
		}
		resp.Items = append(resp.Items, item)
	}
	resp.Total = len(resp.Items)
	return resp, nil
}

// ExecuteMPImport idempotently creates content_subscriptions for selected MP preview items.
func (s *Service) ExecuteMPImport(ctx context.Context, req MPImportExecuteRequest) (*MPImportExecuteResponse, error) {
	if len(req.Items) == 0 {
		return nil, fmt.Errorf("%w: 请至少选择一条待导入的订阅", ErrInvalidArgument)
	}
	if req.RuleTemplateID != nil && *req.RuleTemplateID > 0 {
		if _, err := s.store.GetRuleTemplate(ctx, *req.RuleTemplateID); err != nil {
			return nil, fmt.Errorf("%w: 指定的规则模板不存在", ErrInvalidArgument)
		}
	}
	defaultEnabled := true
	if req.Enabled != nil {
		defaultEnabled = *req.Enabled
	}

	res := &MPImportExecuteResponse{
		Items: make([]ImportItemResult, 0, len(req.Items)),
	}
	for _, item := range req.Items {
		title := strings.TrimSpace(item.Title)
		mt := normalizeMediaType(item.MediaType)
		season := item.Season
		if mt == "movie" {
			season = 0
		} else if season <= 0 {
			season = 1
		}
		if title == "" {
			res.Failed++
			res.Items = append(res.Items, ImportItemResult{
				Title:     title,
				MediaType: mt,
				TMDBID:    item.TMDBID,
				Season:    season,
				Action:    "failed",
				Reason:    "标题为空",
			})
			continue
		}

		// Validate any imported regexes so malformed regex doesn't corrupt the subscription.
		incRe := strings.TrimSpace(item.IncludeRegex)
		excRe := strings.TrimSpace(item.ExcludeRegex)
		if _, err := CompileRule(RuleConfig{}, incRe, excRe); err != nil {
			res.Failed++
			res.Items = append(res.Items, ImportItemResult{
				Title:     title,
				MediaType: mt,
				TMDBID:    item.TMDBID,
				Season:    season,
				Action:    "failed",
				Reason:    err.Error(),
			})
			continue
		}

		if dup, err := s.store.FindDuplicateContent(ctx, mt, item.TMDBID, season, title, item.Year, 0); err == nil && dup != nil {
			res.Skipped++
			res.Items = append(res.Items, ImportItemResult{
				Title:          title,
				MediaType:      mt,
				TMDBID:         item.TMDBID,
				Season:         season,
				Action:         "skipped",
				Reason:         fmt.Sprintf("已存在订阅 #%d", dup.ID),
				SubscriptionID: dup.ID,
			})
			continue
		}

		itemStatus, itemEnabled := resolveMPImportStatus(item.MPState, defaultEnabled)
		newSub := ContentSubscription{
			Title:              title,
			OriginalTitle:      strings.TrimSpace(item.OriginalTitle),
			MediaType:          mt,
			TMDBID:             item.TMDBID,
			IMDBID:             strings.TrimSpace(item.IMDBID),
			Year:               item.Year,
			PosterPath:         strings.TrimSpace(item.PosterPath),
			Overview:           strings.TrimSpace(item.Overview),
			Season:             season,
			StartEpisode:       item.StartEpisode,
			TotalEpisodes:      item.TotalEpisodes,
			DownloadedEpisodes: nonNilIntSlice(item.DownloadedEpisodes),
			RuleTemplateID:     req.RuleTemplateID,
			IncludeRegex:       incRe,
			ExcludeRegex:       excRe,
			SaveDirOverride:    strings.TrimSpace(item.SaveDirOverride),
			SourceTag:          "mp_import",
			Enabled:            itemEnabled,
			Status:             itemStatus,
		}
		convergeCompleteTVSubscription(&newSub)
		created, err := s.store.CreateContent(ctx, newSub)
		if err != nil {
			res.Failed++
			res.Items = append(res.Items, ImportItemResult{
				Title:     title,
				MediaType: mt,
				TMDBID:    item.TMDBID,
				Season:    season,
				Action:    "failed",
				Reason:    err.Error(),
			})
			continue
		}
		res.Added++
		res.Items = append(res.Items, ImportItemResult{
			Title:          created.Title,
			MediaType:      created.MediaType,
			TMDBID:         created.TMDBID,
			Season:         created.Season,
			Action:         "added",
			SubscriptionID: created.ID,
		})
	}
	return res, nil
}

// resolveMPImportStatus maps MoviePilot subscribe state/status values into MediaHub content
// subscription status/enabled pairs. Completed MoviePilot items enter the wash_pending queue.
func resolveMPImportStatus(mpState string, defaultEnabled bool) (status string, enabled bool) {
	switch strings.ToLower(strings.TrimSpace(mpState)) {
	case "c", "completed", "complete", "finished", "done", "已完成",
		StatusWashPending, "washing", "待洗版", "洗版中":
		return StatusWashPending, false
	case "s", "paused", "stopped", "暂停", "已暂停":
		return StatusPaused, false
	default:
		if defaultEnabled {
			return StatusActive, true
		}
		return StatusPaused, false
	}
}

func parseMPJSONInput(rawJSON string, rawItems []json.RawMessage) ([]rawMPSubscribeRecord, error) {
	if len(rawItems) > 0 {
		out := make([]rawMPSubscribeRecord, 0, len(rawItems))
		for _, raw := range rawItems {
			var rec rawMPSubscribeRecord
			if err := json.Unmarshal(raw, &rec); err != nil {
				return nil, fmt.Errorf("JSON 数组条目解析失败: %w", err)
			}
			out = append(out, rec)
		}
		return out, nil
	}
	trimmed := strings.TrimSpace(rawJSON)
	if trimmed == "" {
		return nil, fmt.Errorf("请粘贴 MoviePilot 导出的 JSON 订阅数据")
	}
	if strings.HasPrefix(trimmed, "[") {
		var out []rawMPSubscribeRecord
		if err := json.Unmarshal([]byte(trimmed), &out); err != nil {
			return nil, fmt.Errorf("JSON 数组解析失败: %w", err)
		}
		return out, nil
	}
	var envelope struct {
		Data          []rawMPSubscribeRecord `json:"data"`
		Items         []rawMPSubscribeRecord `json:"items"`
		Subscriptions []rawMPSubscribeRecord `json:"subscriptions"`
	}
	if err := json.Unmarshal([]byte(trimmed), &envelope); err != nil {
		return nil, fmt.Errorf("JSON 对象解析失败: %w", err)
	}
	switch {
	case len(envelope.Data) > 0:
		return envelope.Data, nil
	case len(envelope.Items) > 0:
		return envelope.Items, nil
	case len(envelope.Subscriptions) > 0:
		return envelope.Subscriptions, nil
	default:
		return []rawMPSubscribeRecord{}, nil
	}
}

var (
	imdsV4Prefix   = netip.MustParsePrefix("169.254.0.0/16")
	linkLocalV6Pfx = netip.MustParsePrefix("fe80::/10")
	awsIMDSV6Addr  = netip.MustParseAddr("fd00:ec2::254")
)

func validateMPBaseURL(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	u, err := url.Parse(trimmed)
	if err != nil {
		return "", fmt.Errorf("MoviePilot Base URL 格式无效: %v", err)
	}
	scheme := strings.ToLower(strings.TrimSpace(u.Scheme))
	if scheme != "http" && scheme != "https" {
		return "", fmt.Errorf("MoviePilot Base URL 仅支持 http/https 协议")
	}
	if strings.TrimSpace(u.Host) == "" || strings.TrimSpace(u.Hostname()) == "" {
		return "", fmt.Errorf("MoviePilot Base URL 缺少有效主机名")
	}
	if u.User != nil {
		return "", fmt.Errorf("MoviePilot Base URL 不允许携带内嵌凭据")
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("MoviePilot Base URL 不允许包含查询参数或锚点")
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	if host == "metadata.google.internal" || host == "metadata.goog" || host == "instance-data" {
		return "", fmt.Errorf("禁止访问云元数据地址 (%s)", host)
	}
	// Strip IPv6 zone if present before parsing.
	hostNoZone := host
	if i := strings.IndexByte(hostNoZone, '%'); i >= 0 {
		hostNoZone = hostNoZone[:i]
	}
	if addr, parseErr := netip.ParseAddr(hostNoZone); parseErr == nil {
		addr = addr.Unmap()
		if imdsV4Prefix.Contains(addr) || linkLocalV6Pfx.Contains(addr) || addr == awsIMDSV6Addr {
			return "", fmt.Errorf("禁止访问链路本地或云元数据地址 (%s)", addr.String())
		}
	}
	return strings.TrimRight(u.String(), "/"), nil
}

func parseYearFromDate(raw string) int {
	s := strings.TrimSpace(raw)
	if len(s) < 4 {
		return 0
	}
	y, err := strconv.Atoi(s[:4])
	if err != nil || y < 1900 || y > 2100 {
		return 0
	}
	return y
}

var proxyCredsRe = regexp.MustCompile(`(?i)\b([a-z][a-z0-9+.-]*://)([^/\s@]+)@`)

func redactChartError(err error, secret string) error {
	if err == nil {
		return nil
	}
	msg := err.Error()
	if s := strings.TrimSpace(secret); s != "" {
		msg = strings.ReplaceAll(msg, s, logx.RedactedValue)
		msg = strings.ReplaceAll(msg, url.QueryEscape(s), logx.RedactedValue)
	}
	msg = proxyCredsRe.ReplaceAllString(msg, "${1}"+logx.RedactedValue+"@")
	msg = logx.RedactInlineSecrets(msg)
	return errors.New(msg)
}
