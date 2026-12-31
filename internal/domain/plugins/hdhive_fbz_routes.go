package plugins

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/go-chi/chi/v5"

	"mediahub-go/internal/platform/logx"
)

func (s *Service) activeFBZSlotManager(ctx context.Context) (HDHiveFBZSlotManager, error) {
	def, err := s.GetPlugin(ctx, "hdhive")
	if err != nil {
		return nil, err
	}
	if !def.Enabled {
		return nil, ErrPluginDisabled
	}
	if s.HDHiveSource(ctx) != "fbz" {
		return nil, fmt.Errorf("%w: 当前影巢来源不是 FBZ 插件模式", ErrInvalidStateTransition)
	}
	client := s.activeHDHiveClient(ctx)
	mgr, ok := client.(HDHiveFBZSlotManager)
	if !ok || client == nil || !client.Configured() {
		return nil, ErrDependencyNotConfigured
	}
	return mgr, nil
}

func (s *Service) activeFBZStorageRoutingManager(ctx context.Context) (HDHiveFBZStorageRoutingManager, error) {
	def, err := s.GetPlugin(ctx, "hdhive")
	if err != nil {
		return nil, err
	}
	if !def.Enabled {
		return nil, ErrPluginDisabled
	}
	if s.HDHiveSource(ctx) != "fbz" {
		return nil, fmt.Errorf("%w: 当前影巢来源不是 FBZ 插件模式", ErrInvalidStateTransition)
	}
	client := s.activeHDHiveClient(ctx)
	mgr, ok := client.(HDHiveFBZStorageRoutingManager)
	if !ok || client == nil || !client.Configured() {
		return nil, ErrDependencyNotConfigured
	}
	return mgr, nil
}

func (s *Service) activeFBZFilePreviewer(ctx context.Context) (HDHiveFBZFilePreviewer, error) {
	def, err := s.GetPlugin(ctx, "hdhive")
	if err != nil {
		return nil, err
	}
	if !def.Enabled {
		return nil, ErrPluginDisabled
	}
	client := s.activeHDHiveClient(ctx)
	previewer, ok := client.(HDHiveFBZFilePreviewer)
	if !ok || client == nil || !client.Configured() {
		return nil, ErrDependencyNotConfigured
	}
	return previewer, nil
}

func normalizeFBZAutoCheckinMode(mode string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "", "off":
		return "off", true
	case "normal":
		return "normal", true
	case "gambler":
		return "gambler", true
	default:
		return "", false
	}
}

func decodeSlotIDParam(r *http.Request) (string, error) {
	raw := strings.TrimSpace(chi.URLParam(r, "slot_id"))
	if r.URL.RawPath != "" {
		unescaped, err := url.PathUnescape(raw)
		if err != nil {
			return "", ErrInvalidArgument
		}
		raw = strings.TrimSpace(unescaped)
	}
	if raw == "" || strings.Contains(raw, "/") || strings.Contains(raw, "..") {
		return "", ErrInvalidArgument
	}
	return raw, nil
}

// ---------------- Module A: FBZ Multi-Slot Handlers ----------------

func (s *Service) handleHDHiveListFBZSlots(w http.ResponseWriter, r *http.Request) {
	mgr, err := s.activeFBZSlotManager(r.Context())
	if err != nil {
		writeDomainError(w, err)
		return
	}
	items, supported, err := mgr.ListFBZSlots(r.Context())
	if err != nil {
		writeDomainError(w, err)
		return
	}
	if items == nil {
		items = []HDHiveFBZSlot{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":    "success",
		"success":   true,
		"supported": supported,
		"items":     items,
		"slots":     items,
		"total":     len(items),
	})
}

func (s *Service) handleHDHiveCreateFBZSlot(w http.ResponseWriter, r *http.Request) {
	mgr, err := s.activeFBZSlotManager(r.Context())
	if err != nil {
		writeDomainError(w, err)
		return
	}
	var req HDHiveFBZCreateSlotRequest
	if err := decodeRequiredJSON(r, &req); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	req.Label = strings.TrimSpace(req.Label)
	if req.Label == "" {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "槽位名称不能为空")
		return
	}
	mode, ok := normalizeFBZAutoCheckinMode(req.AutoCheckinMode)
	if !ok {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "autoCheckinMode 仅支持 off / normal / gambler")
		return
	}
	req.AutoCheckinMode = mode
	item, items, err := mgr.CreateFBZSlot(r.Context(), req)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	if items == nil {
		items = []HDHiveFBZSlot{}
	}
	s.store.appendLog(r.Context(), "hdhive", "info", "created FBZ HDHive slot: "+logx.RedactInlineSecrets(req.Label))
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"success": true,
		"item":    item,
		"items":   items,
		"slots":   items,
		"message": "槽位创建成功",
	})
}

func (s *Service) handleHDHiveUpdateFBZSlot(w http.ResponseWriter, r *http.Request) {
	mgr, err := s.activeFBZSlotManager(r.Context())
	if err != nil {
		writeDomainError(w, err)
		return
	}
	slotID, err := decodeSlotIDParam(r)
	if err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "无效的 slot_id")
		return
	}
	var req HDHiveFBZUpdateSlotRequest
	if err := decodeRequiredJSON(r, &req); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	if req.AutoCheckinMode != nil {
		mode, ok := normalizeFBZAutoCheckinMode(*req.AutoCheckinMode)
		if !ok {
			writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "autoCheckinMode 仅支持 off / normal / gambler")
			return
		}
		req.AutoCheckinMode = &mode
	}
	if req.CheckinHour != nil && (*req.CheckinHour < 0 || *req.CheckinHour > 23) {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "checkinHour 必须在 0-23 之间")
		return
	}
	if req.CheckinMinute != nil && (*req.CheckinMinute < 0 || *req.CheckinMinute > 59) {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "checkinMinute 必须在 0-59 之间")
		return
	}
	items, err := mgr.UpdateFBZSlot(r.Context(), slotID, req)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	if items == nil {
		items = []HDHiveFBZSlot{}
	}
	s.store.appendLog(r.Context(), "hdhive", "info", "updated FBZ HDHive slot")
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"success": true,
		"items":   items,
		"slots":   items,
		"message": "槽位配置已更新",
	})
}

func (s *Service) handleHDHiveDeleteFBZSlot(w http.ResponseWriter, r *http.Request) {
	mgr, err := s.activeFBZSlotManager(r.Context())
	if err != nil {
		writeDomainError(w, err)
		return
	}
	slotID, err := decodeSlotIDParam(r)
	if err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "无效的 slot_id")
		return
	}
	items, err := mgr.DeleteFBZSlot(r.Context(), slotID)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	if items == nil {
		items = []HDHiveFBZSlot{}
	}
	s.store.appendLog(r.Context(), "hdhive", "info", "deleted FBZ HDHive slot")
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"success": true,
		"items":   items,
		"slots":   items,
		"message": "槽位已删除",
	})
}

func (s *Service) handleHDHiveCheckinAllFBZSlots(w http.ResponseWriter, r *http.Request) {
	mgr, err := s.activeFBZSlotManager(r.Context())
	if err != nil {
		writeDomainError(w, err)
		return
	}
	var req struct {
		DryRun *bool `json:"dry_run,omitempty"`
	}
	if err := decodeOptionalJSON(r, &req); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	dryRun := s.dryRun
	if req.DryRun != nil {
		dryRun = s.dryRun || *req.DryRun
	} else {
		dryRun = s.dryRun || s.configBool(r.Context(), "hdhive", "dry_run", true)
	}
	if dryRun {
		writeJSON(w, http.StatusOK, map[string]any{
			"status":       "success",
			"success":      true,
			"dry_run":      true,
			"checkedCount": 0,
			"summary":      "dry_run 演练模式：已跳过上游 FBZ 全槽位签到",
			"message":      "dry_run 演练模式：已跳过上游 FBZ 全槽位签到",
			"items":        []HDHiveFBZSlot{},
		})
		return
	}
	res, err := mgr.CheckinAllFBZSlots(r.Context())
	if err != nil {
		writeDomainError(w, err)
		return
	}
	s.clearHDHiveInsufficientPoints()
	summary := logx.RedactInlineSecrets(strings.TrimSpace(res.Summary))
	if summary == "" {
		summary = fmt.Sprintf("全槽位签到完成，共处理 %d 个槽位", res.CheckedCount)
	}
	s.store.appendLog(r.Context(), "hdhive", "info", summary)
	writeJSON(w, http.StatusOK, map[string]any{
		"status":       "success",
		"success":      true,
		"dry_run":      false,
		"checkedCount": res.CheckedCount,
		"summary":      summary,
		"message":      summary,
		"items":        res.Items,
		"slots":        res.Items,
	})
}

func (s *Service) handleHDHiveFBZSlotAuthStart(w http.ResponseWriter, r *http.Request) {
	mgr, err := s.activeFBZSlotManager(r.Context())
	if err != nil {
		writeDomainError(w, err)
		return
	}
	slotID, err := decodeSlotIDParam(r)
	if err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "无效的 slot_id")
		return
	}
	res, err := mgr.StartFBZSlotAuth(r.Context(), slotID)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":       "success",
		"success":      true,
		"sessionId":    res.SessionID,
		"authorizeUrl": res.AuthorizeURL,
		"expiresAt":    res.ExpiresAt,
		"data": map[string]any{
			"sessionId":    res.SessionID,
			"authorizeUrl": res.AuthorizeURL,
			"expiresAt":    res.ExpiresAt,
			"status":       res.Status,
		},
	})
}

func (s *Service) handleHDHiveFBZSlotAuthPoll(w http.ResponseWriter, r *http.Request) {
	mgr, err := s.activeFBZSlotManager(r.Context())
	if err != nil {
		writeDomainError(w, err)
		return
	}
	slotID, err := decodeSlotIDParam(r)
	if err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "无效的 slot_id")
		return
	}
	var req struct {
		SessionID      string `json:"sessionId"`
		SessionIDSnake string `json:"session_id"`
	}
	if err := decodeRequiredJSON(r, &req); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	sessionID := firstNonEmpty(req.SessionID, req.SessionIDSnake)
	if sessionID == "" {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "缺少 sessionId")
		return
	}
	res, err := mgr.PollFBZSlotAuth(r.Context(), slotID, sessionID)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":    "success",
		"success":   true,
		"completed": res.Completed,
		"bound":     res.Bound,
		"connected": res.Connected,
		"message":   res.Message,
		"data": map[string]any{
			"status":    res.Status,
			"completed": res.Completed,
			"bound":     res.Bound,
			"connected": res.Connected,
			"message":   res.Message,
		},
	})
}

func (s *Service) handleHDHiveFBZSlotAuthRevoke(w http.ResponseWriter, r *http.Request) {
	mgr, err := s.activeFBZSlotManager(r.Context())
	if err != nil {
		writeDomainError(w, err)
		return
	}
	slotID, err := decodeSlotIDParam(r)
	if err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "无效的 slot_id")
		return
	}
	if err := mgr.RevokeFBZSlotAuth(r.Context(), slotID); err != nil {
		writeDomainError(w, err)
		return
	}
	s.store.appendLog(r.Context(), "hdhive", "info", "revoked FBZ HDHive slot authorization")
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"success": true,
		"message": "槽位授权已解绑",
	})
}

func (s *Service) handleHDHiveFBZSlotCheckin(w http.ResponseWriter, r *http.Request) {
	if _, err := s.activeFBZSlotManager(r.Context()); err != nil {
		writeDomainError(w, err)
		return
	}
	slotID, err := decodeSlotIDParam(r)
	if err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "无效的 slot_id")
		return
	}
	var req struct {
		Mode      string `json:"mode"`
		IsGambler *bool  `json:"is_gambler"`
		DryRun    *bool  `json:"dry_run"`
	}
	if err := decodeOptionalJSON(r, &req); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	mode := strings.ToLower(strings.TrimSpace(req.Mode))
	if mode == "" && req.IsGambler != nil {
		if *req.IsGambler {
			mode = "gambler"
		} else {
			mode = "normal"
		}
	}
	if mode != "" && mode != "normal" && mode != "gambler" {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "mode 仅支持 normal 或 gambler")
		return
	}
	rec, err := s.CheckinHDHive(r.Context(), HDHiveCheckinRequest{
		AccountID:   slotID,
		Mode:        mode,
		DryRun:      req.DryRun,
		TriggerType: "manual",
	})
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"success": true,
		"checkin": rec,
		"data":    rec,
		"message": rec.Message,
	})
}

// ---------------- Module B: Storage Routing & Cloud Dir Handlers ----------------

func (s *Service) handleHDHiveGetStorageRouting(w http.ResponseWriter, r *http.Request) {
	mgr, err := s.activeFBZStorageRoutingManager(r.Context())
	if err != nil {
		writeDomainError(w, err)
		return
	}
	res, err := mgr.GetFBZStorageRouting(r.Context())
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":       "success",
		"success":      true,
		"config":       res.Config,
		"monitorHints": res.MonitorHints,
		"data":         res,
	})
}

func (s *Service) handleHDHiveUpdateStorageRouting(w http.ResponseWriter, r *http.Request) {
	mgr, err := s.activeFBZStorageRoutingManager(r.Context())
	if err != nil {
		writeDomainError(w, err)
		return
	}
	var raw struct {
		Config *HDHiveFBZStorageRoutingConfig `json:"config"`
		HDHiveFBZStorageRoutingConfig
	}
	if err := decodeRequiredJSON(r, &raw); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	cfg := raw.HDHiveFBZStorageRoutingConfig
	if raw.Config != nil {
		cfg = *raw.Config
	}
	switch strings.TrimSpace(cfg.DefaultDeliveryAction) {
	case "", "save_inbox", "direct_share", "save_and_mount":
	default:
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "defaultDeliveryAction 仅支持 save_inbox / direct_share / save_and_mount")
		return
	}
	res, err := mgr.UpdateFBZStorageRouting(r.Context(), cfg)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	s.store.appendLog(r.Context(), "hdhive", "info", "updated FBZ storage-routing config")
	writeJSON(w, http.StatusOK, map[string]any{
		"status":       "success",
		"success":      true,
		"config":       res.Config,
		"monitorHints": res.MonitorHints,
		"data":         res,
		"message":      "默认存储路由已保存",
	})
}

func (s *Service) handleHDHiveListFBZAccounts(w http.ResponseWriter, r *http.Request) {
	mgr, err := s.activeFBZStorageRoutingManager(r.Context())
	if err != nil {
		writeDomainError(w, err)
		return
	}
	items, err := mgr.ListFBZAccounts(r.Context())
	if err != nil {
		writeDomainError(w, err)
		return
	}
	if items == nil {
		items = []HDHiveFBZStorageAccount{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":   "success",
		"success":  true,
		"items":    items,
		"accounts": items,
		"total":    len(items),
	})
}

func (s *Service) handleHDHiveListFBZAccountDirs(w http.ResponseWriter, r *http.Request) {
	mgr, err := s.activeFBZStorageRoutingManager(r.Context())
	if err != nil {
		writeDomainError(w, err)
		return
	}
	q := r.URL.Query()
	refKind := firstNonEmpty(q.Get("ref_kind"), q.Get("refKind"))
	accountID := firstNonEmpty(q.Get("account_id"), q.Get("accountId"))
	parentID := firstNonEmpty(q.Get("parent_id"), q.Get("parentId"))
	if refKind == "" || accountID == "" {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "缺少 ref_kind 或 account_id 参数")
		return
	}
	items, err := mgr.ListFBZAccountDirs(r.Context(), refKind, accountID, parentID)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	if items == nil {
		items = []HDHiveFBZCloudDir{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"success": true,
		"items":   items,
		"dirs":    items,
		"total":   len(items),
	})
}

// ---------------- Module C: 0-Point File List Preview Handler ----------------

func (s *Service) handleHDHivePreviewFiles(w http.ResponseWriter, r *http.Request) {
	previewer, err := s.activeFBZFilePreviewer(r.Context())
	if err != nil {
		writeDomainError(w, err)
		return
	}
	var req struct {
		Slug                 string   `json:"slug"`
		Refresh              bool     `json:"refresh"`
		MissingEpisodes      []string `json:"missing_episodes"`
		MissingEpisodesCamel []string `json:"missingEpisodes"`
	}
	if err := decodeRequiredJSON(r, &req); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	slug := strings.TrimSpace(req.Slug)
	if slug == "" {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "缺少 slug 参数")
		return
	}
	missing := req.MissingEpisodes
	if len(missing) == 0 {
		missing = req.MissingEpisodesCamel
	}
	res, err := previewer.PreviewFiles(r.Context(), slug, req.Refresh, missing)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":              "success",
		"success":             true,
		"files":               res.Files,
		"matchedMissingCount": res.MatchedMissingCount,
		"totalFiles":          res.TotalFiles,
		"panType":             res.PanType,
		"message":             res.Message,
		"data":                res,
	})
}
