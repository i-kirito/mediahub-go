package library

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"html"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"mediahub-go/internal/domain/resources"
	"mediahub-go/internal/gateway/cloud115"
)

type AiyingTransfers interface {
	AiyingReady(context.Context) bool
	AiyingCandidate(string) (resources.TransferCandidate, bool)
	TransferAiying(context.Context, resources.TransferCandidate) (map[string]any, error)
	IsCloud115DryRun(context.Context) bool
}

func (s *Service) AttachResourceRouter(router *resources.MultiSourceRouter, transfer AiyingTransfers) {
	s.resourceRouter, s.aiyingTransfers = router, transfer
}

func (s *Service) AttachRequestPendingMarker(fn func(context.Context, int64, int) error) {
	s.markRequestPending = fn
}

// ManualHDHiveTransferRequest carries full request context for admin-initiated
// HDHive unlock & transfer from /requests_admin or /gaps.
type ManualHDHiveTransferRequest struct {
	Slug      string
	Title     string
	TargetCID string
	MediaType string
	PanType   string
	TMDBID    int64
	DryRun    bool
}

// UnifiedManualTransferRequest carries full context for manual unlock/transfer/offline
// across any enabled resourcehub site source from /requests_admin, /gaps, and /refine.
type UnifiedManualTransferRequest struct {
	Provider        string
	Slug            string
	Title           string
	MediaType       string
	TMDBID          int64
	Year            int
	Season          int
	Episodes        []int
	ShareURL        string
	Passcode        string
	Magnet          string
	MagnetID        string
	PanType         string
	Locked          bool
	UnlockPoints    int
	UnlockMeta      map[string]any
	DetailURL       string
	TargetCID       string
	ExactTargetCID  bool
	SkipSTRMRebuild bool
	DryRun          bool
	SourceTag       string
}

func (s *Service) AttachManualHDHiveTransfer(fn func(ctx context.Context, slug, title, targetCID, mediaType string, dryRun bool) (map[string]any, error)) {
	s.manualHDHiveTransfer = fn
}

func (s *Service) AttachManualHDHiveTransferV2(fn func(ctx context.Context, req ManualHDHiveTransferRequest) (map[string]any, error)) {
	s.manualHDHiveTransferV2 = fn
}

// AttachUnifiedManualTransfer wires the shared subscription-center resourcehub transferer
// used by /requests_admin, /gaps, and /refine for all enabled site sources.
func (s *Service) AttachUnifiedManualTransfer(fn func(ctx context.Context, req UnifiedManualTransferRequest) (map[string]any, error)) {
	s.unifiedManualTransfer = fn
}

// TransferUnifiedManual executes a manual transfer through the attached unified transferer.
func (s *Service) TransferUnifiedManual(ctx context.Context, req UnifiedManualTransferRequest) (map[string]any, error) {
	if s == nil || s.unifiedManualTransfer == nil {
		return nil, errors.New("多源统一转存服务未就绪")
	}
	return s.unifiedManualTransfer(ctx, req)
}

func (s *Service) AttachTransferNotifier(fn func(ctx context.Context, message string) error) {
	s.transferNotifier = fn
}

func (s *Service) AttachTransferButtonNotifier(adminBaseURL string, fn func(ctx context.Context, message string, buttons []map[string]string) error) {
	s.adminBaseURL = strings.TrimRight(strings.TrimSpace(adminBaseURL), "/")
	s.transferButtonNotifier = fn
}

func (s *Service) buildTransferButtons(searchKeyword string, ok bool) []map[string]string {
	return buildTransferButtonsForBase(s.adminBaseURL, searchKeyword, ok)
}

func buildTransferButtonsForBase(adminBaseURL, searchKeyword string, ok bool) []map[string]string {
	base := strings.TrimRight(strings.TrimSpace(adminBaseURL), "/")
	if base == "" {
		return nil
	}
	kw := strings.TrimSpace(searchKeyword)
	if !ok {
		if kw != "" {
			q := url.Values{}
			q.Set("search", kw)
			return []map[string]string{
				{"text": "排查该工单", "url": base + "/requests_admin?" + q.Encode()},
				{"text": "前往工单大厅", "url": base + "/requests_admin"},
			}
		}
		return []map[string]string{
			{"text": "前往工单大厅排查", "url": base + "/requests_admin"},
		}
	}
	q := url.Values{}
	q.Set("filter", "7")
	if kw != "" {
		q.Set("search", kw)
	}
	btns := []map[string]string{
		{"text": "查看该待入库工单", "url": base + "/requests_admin?" + q.Encode()},
	}
	if kw != "" {
		btns = append(btns, map[string]string{"text": "全部待入库", "url": base + "/requests_admin?filter=7"})
	}
	return btns
}

func firstForwardedToken(v string) string {
	if idx := strings.IndexByte(v, ','); idx >= 0 {
		v = v[:idx]
	}
	return strings.TrimSpace(v)
}

func parsePublicAdminHost(raw string) (hostPort string, hostOnly string, ok bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" || strings.ContainsAny(raw, " \t\r\n/@\\") {
		return "", "", false
	}
	host := raw
	port := ""
	if strings.Contains(raw, ":") {
		h, p, err := net.SplitHostPort(raw)
		if err != nil {
			return "", "", false
		}
		pNum, err := strconv.Atoi(p)
		if err != nil || pNum <= 0 || pNum > 65535 {
			return "", "", false
		}
		host = h
		port = p
	}
	host = strings.ToLower(strings.TrimSpace(host))
	if host == "" || !strings.Contains(host, ".") || host == "localhost" || host == "example.com" {
		return "", "", false
	}
	if strings.HasSuffix(host, ".local") || strings.HasSuffix(host, ".lan") || strings.HasSuffix(host, ".internal") || strings.HasSuffix(host, ".localhost") {
		return "", "", false
	}
	if net.ParseIP(host) != nil {
		return "", "", false
	}
	if strings.HasPrefix(host, ".") || strings.HasSuffix(host, ".") || strings.Contains(host, "..") {
		return "", "", false
	}
	for _, r := range host {
		if !((r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '.' || r == '-') {
			return "", "", false
		}
	}
	if port != "" && port != "443" && port != "80" {
		return host + ":" + port, host, true
	}
	return host, host, true
}

func isKnownAdminHost(hostOnly, configuredBase string) bool {
	if u, err := url.Parse(strings.TrimSpace(configuredBase)); err == nil {
		cfgHost := strings.ToLower(strings.TrimSpace(u.Hostname()))
		if cfgHost != "" && cfgHost == hostOnly {
			return true
		}
		cfgParts := strings.Split(cfgHost, ".")
		gotParts := strings.Split(hostOnly, ".")
		if len(cfgParts) >= 2 && len(gotParts) >= 2 {
			cfgApex := cfgParts[len(cfgParts)-2] + "." + cfgParts[len(cfgParts)-1]
			gotApex := gotParts[len(gotParts)-2] + "." + gotParts[len(gotParts)-1]
			if cfgApex == gotApex {
				return true
			}
		}
	}
	return false
}

func resolveTransferAdminBase(r *http.Request, configuredBase string) string {
	fallback := strings.TrimRight(strings.TrimSpace(configuredBase), "/")
	if r == nil {
		return fallback
	}
	proto := strings.ToLower(firstForwardedToken(r.Header.Get("X-Forwarded-Proto")))
	if proto != "http" && proto != "https" {
		proto = "https"
	}
	if xfh := firstForwardedToken(r.Header.Get("X-Forwarded-Host")); xfh != "" {
		if hp, _, ok := parsePublicAdminHost(xfh); ok {
			return proto + "://" + hp
		}
	}
	if hp, hostOnly, ok := parsePublicAdminHost(r.Host); ok {
		if fallback == "" || isKnownAdminHost(hostOnly, fallback) {
			return proto + "://" + hp
		}
	}
	return fallback
}

func normalizeTransferPanType(panType, provider, shareURL, detail string) string {
	check := func(v string) string {
		s := strings.ToLower(strings.TrimSpace(v))
		switch {
		case s == "":
			return ""
		case strings.Contains(s, "quark") || strings.Contains(s, "夸克"):
			return "quark"
		case strings.Contains(s, "offline") || strings.Contains(s, "离线") || strings.Contains(s, "magnet") || strings.Contains(s, "ed2k"):
			return "offline"
		case strings.Contains(s, "115"):
			return "115"
		default:
			return ""
		}
	}
	if p := check(panType); p != "" {
		return p
	}
	if u, err := url.Parse(strings.TrimSpace(shareURL)); err == nil {
		host := strings.TrimPrefix(strings.ToLower(u.Hostname()), "www.")
		if host == "pan.quark.cn" || host == "quark.cn" {
			return "quark"
		}
		if host == "115.com" || host == "115cdn.com" || host == "anxia.com" {
			return "115"
		}
	}
	if p := check(provider); p != "" {
		return p
	}
	if p := check(detail); p != "" {
		return p
	}
	return "115"
}

func transferPanPresentation(panType string, ok bool) (heading, panLabel, statusLabel string) {
	switch panType {
	case "quark":
		if ok {
			return "夸克转存完成", "夸克网盘", "已提交夸克转存，等待媒体入库"
		}
		return "夸克转存失败", "夸克网盘", "转存失败"
	case "offline":
		if ok {
			return "115 离线转存完成", "115离线", "已提交 115 离线，等待媒体入库"
		}
		return "115 离线转存失败", "115离线", "转存失败"
	default:
		if ok {
			return "115 转存完成", "115网盘", "已转存至 115，等待媒体入库"
		}
		return "115 转存失败", "115网盘", "转存失败"
	}
}

func (s *Service) sendTransferNotice(ctx context.Context, provider, title, searchKeyword string, season int, ok bool, detail string) {
	s.sendTransferNoticeWithBase(ctx, s.adminBaseURL, provider, "", title, searchKeyword, season, ok, detail)
}

func (s *Service) sendTransferNoticeForRequest(r *http.Request, provider, panType, title, searchKeyword string, season int, ok bool, detail string) {
	ctx := context.Background()
	if r != nil {
		ctx = r.Context()
	}
	s.sendTransferNoticeWithBase(ctx, resolveTransferAdminBase(r, s.adminBaseURL), provider, panType, title, searchKeyword, season, ok, detail)
}

func (s *Service) sendTransferNoticeWithBase(ctx context.Context, adminBase, provider, panType, title, searchKeyword string, season int, ok bool, detail string) {
	if s == nil || (s.transferButtonNotifier == nil && s.transferNotifier == nil) {
		return
	}
	normPan := normalizeTransferPanType(panType, provider, "", detail)
	heading, panLabel, statusLabel := transferPanPresentation(normPan, ok)
	lines := []string{
		fmt.Sprintf("<b>%s</b>", html.EscapeString(heading)),
		fmt.Sprintf("来源：%s", html.EscapeString(provider)),
		fmt.Sprintf("网盘：%s", html.EscapeString(panLabel)),
	}
	if strings.TrimSpace(title) != "" {
		lines = append(lines, fmt.Sprintf("标题：<code>%s</code>", html.EscapeString(strings.TrimSpace(title))))
	}
	if season > 0 {
		lines = append(lines, fmt.Sprintf("季号：S%02d", season))
	}
	lines = append(lines, fmt.Sprintf("状态：%s", html.EscapeString(statusLabel)))
	if strings.TrimSpace(detail) != "" {
		lines = append(lines, fmt.Sprintf("详情：%s", html.EscapeString(strings.TrimSpace(detail))))
	}
	msg := strings.Join(lines, "\n")
	buttons := buildTransferButtonsForBase(adminBase, searchKeyword, ok)
	go func() {
		notifyCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 60*time.Second)
		defer cancel()
		var err error
		if s.transferButtonNotifier != nil {
			err = s.transferButtonNotifier(notifyCtx, msg, buttons)
		} else {
			err = s.transferNotifier(notifyCtx, msg)
		}
		if err != nil && s.logger != nil {
			s.logger.Warn("transfer notification failed", "provider", provider, "pan_type", normPan, "ok", ok, "error", err.Error())
		}
	}()
}

func (s *Service) ResourceSourceOrder(ctx context.Context) string {
	order := s.gapSetting(ctx, "resource_source_order", resources.DefaultOrder)
	if !resources.ValidOrder(order) {
		return resources.DefaultOrder
	}
	return order
}

func (s *Service) TransferAiyingResource(ctx context.Context, slug string, dryRun bool) (map[string]any, error) {
	return s.transferAiyingResource(ctx, slug, dryRun, false)
}

func (s *Service) transferAiyingResource(ctx context.Context, slug string, dryRun, worker bool) (map[string]any, error) {
	if s.aiyingTransfers == nil {
		return nil, errors.New("爱影转存未配置")
	}
	candidate, ok := s.aiyingTransfers.AiyingCandidate(slug)
	if !ok || !strings.HasPrefix(slug, "aiying:") {
		return nil, fmt.Errorf("%w：爱影候选已过期，请重新搜索", resources.ErrTransferNotStarted)
	}
	if dryRun || s.dryRun || s.aiyingTransfers.IsCloud115DryRun(ctx) {
		return map[string]any{"status": "success", "dry_run": true, "message": "模拟执行，未提交 115", "provider": "aiying"}, nil
	}
	s.aiyingTransferMu.Lock()
	defer s.aiyingTransferMu.Unlock()
	if ctx.Err() != nil {
		return nil, errors.New("爱影转存请求已取消")
	}
	if _, ok := s.aiyingTransfers.AiyingCandidate(slug); !ok {
		return nil, fmt.Errorf("%w：爱影候选已过期，请重新搜索", resources.ErrTransferNotStarted)
	}

	key := aiyingTransferKey(candidate)
	unifiedKey := ""
	if candidate.Kind == "ed2k" {
		unifiedKey = resources.HHKanOfflineKey(candidate.URL)
	} else if code := resources.TG115ShareCode(candidate.URL); code != "" {
		digest := sha256.Sum256([]byte("115\x00" + code))
		unifiedKey = "aiying:" + hex.EncodeToString(digest[:])
	}
	marks, err := s.ListTransferMarks(ctx)
	if err != nil {
		return nil, errors.New("无法检查转存标记")
	}
	for _, m := range marks {
		if m.ResourceKey != key && (unifiedKey == "" || m.ResourceKey != unifiedKey) {
			continue
		}
		if m.Status == "aiying_pending" || m.Status == "subscription_pending" {
			return nil, errors.New("上一次提交结果待核验，请先检查 115 与转存标记")
		}
		return map[string]any{"status": "success", "provider": "aiying", "already_transferred": true, "message": "资源已提交过 115"}, nil
	}
	mark := CreateTransferMarkRequest{
		ResourceKey: key, ResourceTitle: candidate.Title, SeriesID: candidate.Query.SeriesID,
		SeriesName: candidate.Query.Title, SeasonNumber: candidate.Season, EpisodeNumbers: candidate.Episodes,
		Status: "aiying_pending",
	}
	if _, err = s.CreateTransferMark(ctx, mark); err != nil {
		return nil, errors.New("无法保存转存标记，尚未提交 115")
	}
	response, err := s.aiyingTransfers.TransferAiying(ctx, candidate)
	// A disconnected HTTP caller cannot discard a durable successful receipt.
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if errors.Is(err, resources.ErrTransferNotStarted) {
		if deleteErr := s.DeleteTransferMark(writeCtx, key); deleteErr != nil {
			return nil, errors.New("请求尚未发送，但清理转存标记失败")
		}
		if !worker {
			return nil, errors.New("请求尚未发送，请检查 115 配置与目标目录")
		}
		return nil, resources.ErrTransferNotStarted
	}
	if err != nil {
		return nil, errors.New("115 提交结果待核验，请先检查 115 与转存标记")
	}
	if response["dry_run"] == true {
		if err = s.DeleteTransferMark(writeCtx, key); err != nil {
			return nil, errors.New("模拟执行已完成，清理临时转存标记失败")
		}
		return map[string]any{"status": "success", "dry_run": true, "message": "模拟执行，未提交 115", "provider": "aiying"}, nil
	}
	message := "已保存到 115，等待媒体入库"
	switch {
	case candidate.Kind == "ed2k" && response["submitted"] == true:
		mark.Status = "submitted"
		message = "已提交 115 离线任务，等待下载"
	case candidate.Kind == "115" && response["transferred"] == true:
		mark.Status = "transferred"
	default:
		return nil, errors.New("115 未返回明确回执，请先检查 115 与转存标记")
	}
	if worker {
		mark.Status = "autofill_" + mark.Status
	}
	if _, err = s.CreateTransferMark(writeCtx, mark); err != nil {
		return nil, errors.New("115 已确认提交，转存标记更新失败，请勿重复提交")
	}
	return map[string]any{"status": "success", "provider": "aiying", "data": map[string]any{"status": mark.Status},
		"resource_kind": candidate.Kind, "message": message, "transferred": true, "target_cid": response["target_cid"]}, nil
}

func aiyingTransferKey(candidate resources.TransferCandidate) string {
	identity := candidate.URL
	if candidate.Kind == "ed2k" {
		if fields := strings.Split(identity, "|"); len(fields) >= 6 {
			identity = strings.ToLower(fields[4])
		}
	} else if _, code, ok := strings.Cut(identity, "/s/"); ok {
		identity = code
	}
	digest := sha256.Sum256([]byte(candidate.Kind + "\x00" + identity))
	return "aiying:" + hex.EncodeToString(digest[:])
}

func (s *Service) handleAiyingGapDownload(w http.ResponseWriter, r *http.Request, slug, title, searchKeyword, hintPanType string, dryRun bool, tmdbID int64, season int, markRequestPending bool) {
	effectiveDry := dryRun || s.dryRun
	data, err := s.TransferAiyingResource(cloud115.WithTransferSource(r.Context(), "gap_manual"), slug, dryRun)
	if err != nil {
		if !effectiveDry {
			panType := normalizeTransferPanType(hintPanType, "爱影", "", err.Error())
			s.sendTransferNoticeForRequest(r, "爱影", panType, title, searchKeyword, season, false, err.Error())
		}
		writeJSON(w, http.StatusConflict, map[string]any{"status": "error", "message": err.Error()})
		return
	}
	if data["dry_run"] != true {
		if markRequestPending && tmdbID > 0 && s.markRequestPending != nil {
			if mErr := s.markRequestPending(r.Context(), tmdbID, season); mErr == nil {
				data["request_marked_waiting"] = true
			}
		}
		if data["already_transferred"] != true {
			detail, _ := data["message"].(string)
			kind, _ := data["resource_kind"].(string)
			panType := normalizeTransferPanType(firstNonEmptyString(kind, hintPanType), "爱影", "", detail)
			s.sendTransferNoticeForRequest(r, "爱影", panType, title, searchKeyword, season, true, detail)
		}
	}
	writeJSON(w, http.StatusOK, data)
}
