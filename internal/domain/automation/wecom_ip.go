package automation

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/robfig/cron/v3"
)

var defaultPublicIPSources = []string{
	"https://4.ipw.cn",
	"https://myip.ipip.net",
	"https://ddns.oray.com/checkip",
	"https://ip.3322.net",
}

var (
	reIPv4Candidate = regexp.MustCompile(`(?:[0-9]{1,3}\.){3}[0-9]{1,3}`)
	reIPDelimiter   = regexp.MustCompile(`[;；,，\s]+`)
)

// ExtractSinglePublicIPv4 scans text for boundary-checked IPv4 literals and returns
// the unique public unicast IPv4 if and only if exactly one distinct valid public IPv4 is present.
func ExtractSinglePublicIPv4(text string) (string, error) {
	matches := reIPv4Candidate.FindAllStringIndex(text, -1)
	if len(matches) == 0 {
		return "", errors.New("未提取到 IPv4 地址")
	}
	seen := make(map[string]struct{}, len(matches))
	var valid []string
	var invalidCount int
	for _, span := range matches {
		start, end := span[0], span[1]
		// Boundary check matching (?<![0-9.:]) and (?![0-9.])
		if start > 0 {
			prev := text[start-1]
			if (prev >= '0' && prev <= '9') || prev == '.' || prev == ':' {
				continue
			}
		}
		if end < len(text) {
			next := text[end]
			if (next >= '0' && next <= '9') || next == '.' {
				continue
			}
		}
		cand := text[start:end]
		addr, err := netip.ParseAddr(cand)
		if err != nil || !addr.Is4() {
			invalidCount++
			continue
		}
		if !isPublicUnicastIPv4(addr) {
			invalidCount++
			continue
		}
		norm := addr.String()
		if _, dup := seen[norm]; !dup {
			seen[norm] = struct{}{}
			valid = append(valid, norm)
		}
	}
	if len(valid) == 0 {
		if invalidCount > 0 {
			return "", errors.New("提取到的 IP 为内网/保留/无效地址")
		}
		return "", errors.New("未提取到有效公网 IPv4 地址")
	}
	if len(valid) > 1 {
		return "", fmt.Errorf("检测到多个不同公网 IPv4 (%d 个)", len(valid))
	}
	return valid[0], nil
}

func isPublicUnicastIPv4(addr netip.Addr) bool {
	if !addr.IsValid() || !addr.Is4() {
		return false
	}
	if isBlockedAddr(addr) {
		return false
	}
	return addr.IsGlobalUnicast() && !addr.IsPrivate() && !addr.IsMulticast() && !addr.IsLoopback()
}

// ComputeIPConsensus evaluates strict majority consensus across IPv4 votes:
// winner MUST have >= 2 votes AND strictly more votes than the runner-up.
func ComputeIPConsensus(votes map[string]int) (string, error) {
	if len(votes) == 0 {
		return "", fmt.Errorf("%w: 所有探测源均未返回有效公网 IPv4", ErrConsensusFailed)
	}
	type pair struct {
		ip    string
		count int
	}
	ranked := make([]pair, 0, len(votes))
	for ip, c := range votes {
		if c > 0 {
			ranked = append(ranked, pair{ip: ip, count: c})
		}
	}
	sort.Slice(ranked, func(i, j int) bool {
		if ranked[i].count != ranked[j].count {
			return ranked[i].count > ranked[j].count
		}
		return ranked[i].ip < ranked[j].ip
	})
	if len(ranked) == 0 || ranked[0].count < 2 {
		return "", fmt.Errorf("%w: 最高票数不足 2 票，拒绝采信", ErrConsensusFailed)
	}
	if len(ranked) > 1 && ranked[0].count == ranked[1].count {
		return "", fmt.Errorf("%w: 出现平票 (%s=%d vs %s=%d)，拒绝采信", ErrConsensusFailed, ranked[0].ip, ranked[0].count, ranked[1].ip, ranked[1].count)
	}
	return ranked[0].ip, nil
}

// ParseIPList splits a raw IP string by [;；,，\s]+ and deduplicates preserving order.
func ParseIPList(raw string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return []string{}
	}
	parts := reIPDelimiter.Split(raw, -1)
	seen := make(map[string]struct{}, len(parts))
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if _, dup := seen[p]; dup {
			continue
		}
		seen[p] = struct{}{}
		out = append(out, p)
	}
	return out
}

// PlanIPs computes the next trusted IP list under rotate / append / overwrite modes.
func PlanIPs(existing []string, previousIP, newIP, mode string) []string {
	newIP = strings.TrimSpace(newIP)
	previousIP = strings.TrimSpace(previousIP)
	mode = strings.ToLower(strings.TrimSpace(mode))

	// Normalize & deduplicate existing entries (also splitting any delimited strings).
	joined := strings.Join(existing, ";")
	deduped := ParseIPList(joined)

	switch mode {
	case "overwrite":
		if newIP == "" {
			return []string{}
		}
		return []string{newIP}
	case "append":
		out := append([]string(nil), deduped...)
		if newIP != "" && !containsString(out, newIP) {
			out = append(out, newIP)
		}
		return out
	default: // "rotate"
		out := make([]string, 0, len(deduped)+1)
		for _, ip := range deduped {
			if previousIP != "" && previousIP != newIP && ip == previousIP {
				continue
			}
			out = append(out, ip)
		}
		if newIP != "" && !containsString(out, newIP) {
			out = append(out, newIP)
		}
		return out
	}
}

func containsString(list []string, target string) bool {
	for _, s := range list {
		if s == target {
			return true
		}
	}
	return false
}

// DetectPublicIP queries all configured IPv4 sources concurrently over direct transport
// and requires strict majority consensus (>= 2 votes and > runner-up).
func (s *Service) DetectPublicIP(ctx context.Context) (*IPDetectionResult, error) {
	sources := s.ipSources
	if len(sources) == 0 {
		sources = defaultPublicIPSources
	}

	totalCtx, cancelTotal := context.WithTimeout(ctx, IPTotalTimeout)
	defer cancelTotal()

	hc := newDirectNoRedirectClient(IPSourceTimeout, s.allowPrivate, s.baseHTTPClient)
	results := make([]IPVoteSource, len(sources))
	var wg sync.WaitGroup
	for i, src := range sources {
		wg.Add(1)
		go func(idx int, endpoint string) {
			defer wg.Done()
			ip, err := fetchSingleIPSource(totalCtx, hc, endpoint, s.allowPrivate)
			if err != nil {
				results[idx] = IPVoteSource{Source: endpoint, Error: truncateRunes(err.Error(), 180)}
				return
			}
			results[idx] = IPVoteSource{Source: endpoint, IP: ip}
		}(i, src)
	}
	wg.Wait()

	votes := make(map[string]int)
	for _, r := range results {
		if r.IP != "" {
			votes[r.IP]++
		}
	}

	consensusIP, err := ComputeIPConsensus(votes)
	res := &IPDetectionResult{
		ConsensusIP: consensusIP,
		Votes:       votes,
		Sources:     results,
	}
	if err != nil {
		res.Message = err.Error()
		return res, err
	}
	res.Message = fmt.Sprintf("多源共识探测成功：%s（%d 票）", consensusIP, votes[consensusIP])
	return res, nil
}

func fetchSingleIPSource(ctx context.Context, hc *http.Client, endpoint string, allowPrivate bool) (string, error) {
	if _, err := ValidateExternalURL(endpoint, allowPrivate); err != nil {
		return "", err
	}
	reqCtx, cancel := context.WithTimeout(ctx, IPSourceTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, endpoint, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "MediaHub-WeComIP/2.0")
	resp, err := hc.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return "", fmt.Errorf("拒绝重定向 (HTTP %d)", resp.StatusCode)
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, IPMaxBodyBytes))
	if err != nil {
		return "", err
	}
	return ExtractSinglePublicIPv4(string(body))
}

// GetWeComIPConfig returns the redacted API view of the WeCom IP detector config.
func (s *Service) GetWeComIPConfig(ctx context.Context) (*WeComIPConfigView, error) {
	cfg, err := s.store.GetWeComIPConfig(ctx)
	if err != nil {
		return nil, err
	}
	v := toWeComIPConfigView(*cfg)
	return &v, nil
}

// UpdateWeComIPConfig validates settings (including confirm_overwrite & SSRF) and saves config.
func (s *Service) UpdateWeComIPConfig(ctx context.Context, req WeComIPConfigUpdateRequest) (*WeComIPConfigView, error) {
	existing, err := s.store.GetWeComIPConfig(ctx)
	if err != nil {
		return nil, err
	}
	if req.CronExpr != nil {
		expr := strings.TrimSpace(*req.CronExpr)
		if expr == "" {
			expr = DefaultWeComCron
		}
		if _, err := cron.ParseStandard(expr); err != nil {
			return nil, fmt.Errorf("%w: Cron 表达式无效 (%v)", ErrInvalidArgument, err)
		}
		req.CronExpr = &expr
	}
	if req.Mode != nil {
		mode := strings.ToLower(strings.TrimSpace(*req.Mode))
		switch mode {
		case "rotate", "append":
		case "overwrite":
			if !req.ConfirmOverwrite {
				return nil, fmt.Errorf("%w: 切换为 overwrite 覆写模式必须明确传入 confirm_overwrite=true", ErrInvalidArgument)
			}
		default:
			return nil, fmt.Errorf("%w: mode 仅支持 rotate / append / overwrite", ErrInvalidArgument)
		}
		req.Mode = &mode
	}
	if req.CookieCloudURL != nil && strings.TrimSpace(*req.CookieCloudURL) != "" {
		if _, err := ValidateCookieCloudURL(*req.CookieCloudURL, s.allowPrivate); err != nil {
			return nil, fmt.Errorf("cookiecloud_url 校验失败: %w", err)
		}
	}
	if !req.ClearWebhookURL && !isPlaceholderSecret(req.WebhookURL, existing.WebhookURL) {
		if _, err := ValidateExternalURL(req.WebhookURL, s.allowPrivate); err != nil {
			return nil, fmt.Errorf("webhook_url 校验失败: %w", redactError(err, req.WebhookURL))
		}
	}

	updated, err := s.store.UpdateWeComIPConfig(ctx, req)
	if err != nil {
		return nil, redactError(err, req.CookieCloudUUID, req.CookieCloudPassword, req.WebhookURL)
	}
	v := toWeComIPConfigView(*updated)
	return &v, nil
}

// RunWeComIPCheck performs 4-source consensus IP detection, plans IPs, persists history,
// and on verified change triggers MediaHub notification and optional external runner webhook.
// Serialized by wecomOpMu so concurrent cron + manual runs never emit duplicate alerts.
func (s *Service) RunWeComIPCheck(ctx context.Context, triggerMode string) (*IPDetectionResult, error) {
	s.wecomOpMu.Lock()
	defer s.wecomOpMu.Unlock()

	cfg, err := s.store.GetWeComIPConfig(ctx)
	if err != nil {
		return nil, err
	}
	if triggerMode == "" {
		triggerMode = "manual"
	}

	det, detErr := s.DetectPublicIP(ctx)
	nowStr := s.nowFn().UTC().Format(time.RFC3339Nano)
	if detErr != nil {
		// Fail-closed: NEVER overwrite last_detected_ip or previous_ip on consensus error!
		errMsg := truncateRunes(detErr.Error(), 300)
		_ = s.store.UpdateWeComIPCheckFailure(ctx, nowStr, errMsg)
		_ = s.store.InsertWeComIPHistory(ctx, WeComIPHistory{
			DetectedIP: "",
			PreviousIP: cfg.LastDetectedIP,
			Mode:       cfg.Mode,
			PlannedIPs: cfg.PlannedIPs,
			Status:     "failed",
			Votes:      det.Votes,
			Message:    errMsg,
			CreatedAt:  nowStr,
		})
		return det, detErr
	}

	changed := cfg.LastDetectedIP != det.ConsensusIP
	prevIP := cfg.PreviousIP
	if changed && cfg.LastDetectedIP != "" {
		prevIP = cfg.LastDetectedIP
	}
	planned := PlanIPs(cfg.PlannedIPs, prevIP, det.ConsensusIP, cfg.Mode)

	det.Changed = changed
	det.PreviousIP = prevIP
	det.Mode = cfg.Mode
	det.PlannedIPs = planned

	status := "unchanged"
	msg := fmt.Sprintf("公网 IP 未变化：%s", det.ConsensusIP)
	if changed {
		status = "changed"
		if prevIP != "" {
			msg = fmt.Sprintf("检测到公网 IP 变更：%s -> %s（策略 %s，计划列表 %s）", prevIP, det.ConsensusIP, cfg.Mode, strings.Join(planned, ";"))
		} else {
			msg = fmt.Sprintf("首次检测到公网 IP：%s（策略 %s，计划列表 %s）", det.ConsensusIP, cfg.Mode, strings.Join(planned, ";"))
		}
	}

	if err := s.store.UpdateWeComIPCheckSuccess(ctx, det.ConsensusIP, prevIP, planned, nowStr, status); err != nil {
		return det, err
	}

	var postNotes []string
	if changed && cfg.AlertOnChange {
		if s.alertFn != nil {
			alertMsg := fmt.Sprintf("[MediaHub 企微动态 IP 告警]\n%s\n票数分布：%v", msg, det.Votes)
			if aErr := s.alertFn(ctx, "wecom_ip_changed", alertMsg); aErr != nil {
				postNotes = append(postNotes, "告警推送失败: "+truncateRunes(redactSecretsText(aErr.Error(), cfg.WebhookURL), 120))
			} else {
				det.AlertSent = true
			}
		}
		if strings.TrimSpace(cfg.WebhookURL) != "" {
			if wErr := s.postWeComWebhook(ctx, cfg.WebhookURL, map[string]any{
				"event":       "wecom_ip_changed",
				"trigger":     triggerMode,
				"detected_ip": det.ConsensusIP,
				"previous_ip": prevIP,
				"mode":        cfg.Mode,
				"planned_ips": planned,
				"votes":       det.Votes,
				"checked_at":  nowStr,
			}); wErr != nil {
				postNotes = append(postNotes, "Webhook 回调失败: "+truncateRunes(redactSecretsText(wErr.Error(), cfg.WebhookURL), 120))
			} else {
				det.WebhookSent = true
			}
		}
	}
	if len(postNotes) > 0 {
		msg = msg + "；" + strings.Join(postNotes, "；")
	}
	det.Message = msg

	_ = s.store.InsertWeComIPHistory(ctx, WeComIPHistory{
		DetectedIP: det.ConsensusIP,
		PreviousIP: prevIP,
		Mode:       cfg.Mode,
		PlannedIPs: planned,
		Status:     status,
		Votes:      det.Votes,
		Message:    msg,
		CreatedAt:  nowStr,
	})
	return det, nil
}

func (s *Service) postWeComWebhook(ctx context.Context, webhookURL string, payload map[string]any) error {
	if _, err := ValidateExternalURL(webhookURL, s.allowPrivate); err != nil {
		return redactError(err, webhookURL)
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	hc := newDirectNoRedirectClient(WebhookTimeout, s.allowPrivate, s.baseHTTPClient)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, webhookURL, bytes.NewReader(body))
	if err != nil {
		return redactError(err, webhookURL)
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	resp, err := hc.Do(req)
	if err != nil {
		return redactError(err, webhookURL)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return fmt.Errorf("%w: webhook 不允许重定向 (HTTP %d)", ErrSSRFBlocked, resp.StatusCode)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("webhook 返回 HTTP %d", resp.StatusCode)
	}
	return nil
}

// TestCookieCloud fetches and decrypts the configured CookieCloud endpoint, returning ONLY a redacted summary.
func (s *Service) TestCookieCloud(ctx context.Context) (*CookieCloudSummary, error) {
	cfg, err := s.store.GetWeComIPConfig(ctx)
	if err != nil {
		return nil, err
	}
	summary, err := FetchCookieCloudSummary(ctx, cfg.CookieCloudURL, cfg.CookieCloudUUID, cfg.CookieCloudPassword, s.allowPrivate, s.baseHTTPClient, s.nowFn())
	if err != nil {
		return nil, redactError(err, cfg.CookieCloudUUID, cfg.CookieCloudPassword)
	}
	return &summary, nil
}

// ListWeComIPHistory returns recent WeCom IP detection/change records.
func (s *Service) ListWeComIPHistory(ctx context.Context, limit int) ([]WeComIPHistory, error) {
	return s.store.ListWeComIPHistory(ctx, limit)
}
