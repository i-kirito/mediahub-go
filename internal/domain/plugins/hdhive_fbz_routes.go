package plugins

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"mediahub-go/internal/platform/logx"
)

var (
	beijingTZ                   = time.FixedZone("Asia/Shanghai", 8*3600)
	reFBZCheckinDateStrip       = regexp.MustCompile(`\b\d{4}-\d{1,2}-\d{1,2}\b`)
	reFBZCheckinTimeStrip       = regexp.MustCompile(`\b\d{1,2}:\d{2}(?::\d{2})?\b`)
	reFBZCheckinLossPoints      = regexp.MustCompile(`(?:扣除|失去|损失|减少)\s*([+-]?\d+)\s*(?:点|个)?(?:积分|分)?`)
	reFBZCheckinGainPoints      = regexp.MustCompile(`(?:获得|奖励|增加|赢得|赚取)\s*([+-]?\d+)\s*(?:点|个)?(?:积分|分)?`)
	reFBZCheckinUnitPoints      = regexp.MustCompile(`(?:^|[^\d])([+-]?\d+)\s*(?:点|个)?(?:积分|分)`)
	reFBZCheckinSignedPoints    = regexp.MustCompile(`(?:^|[^\d])([+-]\s*\d+)`)
)

func beijingDateString(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.In(beijingTZ).Format("2006-01-02")
}

func normalizeFBZCheckinTimestamp(raw string, fallback time.Time) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return formatSQLiteTime(fallback)
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
		if ts, err := time.Parse(layout, trimmed); err == nil {
			return formatSQLiteTime(ts)
		}
	}
	for _, layout := range []string{"2006-01-02 15:04:05", "2006-01-02 15:04"} {
		if ts, err := time.ParseInLocation(layout, trimmed, beijingTZ); err == nil {
			return formatSQLiteTime(ts)
		}
	}
	return trimmed
}

func findPrimaryBoundFBZSlot(slots []HDHiveFBZSlot) *HDHiveFBZSlot {
	for i := range slots {
		if slots[i].Bound && slots[i].IsPrimary {
			cp := slots[i]
			return &cp
		}
	}
	return nil
}

func findFBZSlotForAccount(slots []HDHiveFBZSlot, accountID string) *HDHiveFBZSlot {
	id := strings.TrimSpace(accountID)
	if id == "" || strings.EqualFold(id, "primary") {
		if primary := findPrimaryBoundFBZSlot(slots); primary != nil {
			return primary
		}
		for i := range slots {
			if slots[i].Bound {
				cp := slots[i]
				return &cp
			}
		}
		for i := range slots {
			if slots[i].IsPrimary {
				cp := slots[i]
				return &cp
			}
		}
		return nil
	}
	for i := range slots {
		if strings.TrimSpace(slots[i].ID) == id {
			cp := slots[i]
			return &cp
		}
	}
	return nil
}

func (s *Service) resolveFBZDefaultCheckinMode(ctx context.Context, accountID string) string {
	if s == nil {
		return ""
	}
	client := s.activeHDHiveClient(ctx)
	slotMgr, ok := client.(HDHiveFBZSlotManager)
	if !ok || client == nil || !client.Configured() {
		return ""
	}
	slots, supported, err := slotMgr.ListFBZSlots(ctx)
	if err != nil || !supported || len(slots) == 0 {
		return ""
	}
	slot := findFBZSlotForAccount(slots, accountID)
	if slot == nil {
		return ""
	}
	switch strings.ToLower(strings.TrimSpace(slot.AutoCheckinMode)) {
	case "gambler":
		return "gambler"
	case "normal":
		return "normal"
	default:
		return ""
	}
}

func inferFBZCheckinMode(summary, autoCheckinMode string) string {
	trimmed := strings.TrimSpace(summary)
	lower := strings.ToLower(trimmed)
	if strings.Contains(trimmed, "赌狗") || strings.Contains(lower, "gambler") {
		return "gambler"
	}
	if strings.Contains(trimmed, "普通") || strings.Contains(lower, "normal") {
		return "normal"
	}
	switch strings.ToLower(strings.TrimSpace(autoCheckinMode)) {
	case "gambler":
		return "gambler"
	case "normal":
		return "normal"
	default:
		return "normal"
	}
}

func inferFBZCheckinStatus(summary string) string {
	trimmed := strings.TrimSpace(summary)
	lower := strings.ToLower(trimmed)
	for _, token := range []string{"已经签到", "已签到过", "今日已签到", "今天已签到", "重复签到"} {
		if strings.Contains(trimmed, token) {
			return "already"
		}
	}
	for _, token := range []string{"already checked", "already_checked_in"} {
		if strings.Contains(lower, token) {
			return "already"
		}
	}
	return "success"
}

func parseFBZCheckinPoints(summary string) int {
	trimmed := strings.TrimSpace(summary)
	if trimmed == "" {
		return 0
	}
	cleaned := reFBZCheckinDateStrip.ReplaceAllString(trimmed, " ")
	cleaned = reFBZCheckinTimeStrip.ReplaceAllString(cleaned, " ")
	if m := reFBZCheckinLossPoints.FindStringSubmatch(cleaned); len(m) > 1 {
		if n, err := strconv.Atoi(strings.ReplaceAll(m[1], " ", "")); err == nil {
			if n > 0 {
				return -n
			}
			return n
		}
	}
	if m := reFBZCheckinGainPoints.FindStringSubmatch(cleaned); len(m) > 1 {
		if n, err := strconv.Atoi(strings.ReplaceAll(m[1], " ", "")); err == nil {
			return n
		}
	}
	if m := reFBZCheckinUnitPoints.FindStringSubmatch(cleaned); len(m) > 1 {
		if n, err := strconv.Atoi(strings.ReplaceAll(m[1], " ", "")); err == nil {
			return n
		}
	}
	if m := reFBZCheckinSignedPoints.FindStringSubmatch(cleaned); len(m) > 1 {
		if n, err := strconv.Atoi(strings.ReplaceAll(m[1], " ", "")); err == nil {
			return n
		}
	}
	return 0
}

func formatFBZSlotDisplayName(slot HDHiveFBZSlot) (accountName string, nickname string) {
	label := strings.TrimSpace(slot.Label)
	nick := strings.TrimSpace(slot.LastNickname)
	user := strings.TrimSpace(slot.LastUsername)
	identity := nick
	if identity == "" {
		identity = user
	}
	switch {
	case label != "" && identity != "" && !strings.EqualFold(label, identity):
		accountName = fmt.Sprintf("%s (%s)", label, identity)
	case label != "":
		accountName = label
	case identity != "":
		accountName = identity
	case slot.IsPrimary:
		accountName = "默认主号"
	default:
		accountName = "FBZ 账号"
	}
	nickname = identity
	if nickname == "" {
		nickname = accountName
	}
	return accountName, nickname
}

func enrichHDHiveCheckinsWithFBZSlots(checkins []HDHiveCheckinRecord, slots []HDHiveFBZSlot, cmsAccount map[string]any) {
	if len(checkins) == 0 {
		return
	}
	lookup := make(map[string]HDHiveFBZSlot, len(slots)+1)
	var primarySlot *HDHiveFBZSlot
	for i := range slots {
		id := strings.TrimSpace(slots[i].ID)
		if id != "" {
			lookup[id] = slots[i]
		}
		if slots[i].IsPrimary && (primarySlot == nil || slots[i].Bound) {
			cp := slots[i]
			primarySlot = &cp
		}
	}
	if primarySlot == nil {
		for i := range slots {
			if slots[i].Bound {
				cp := slots[i]
				primarySlot = &cp
				break
			}
		}
	}
	if primarySlot != nil {
		lookup["primary"] = *primarySlot
	}
	for i := range checkins {
		accID := strings.TrimSpace(checkins[i].AccountID)
		if slot, ok := lookup[accID]; ok {
			accName, nick := formatFBZSlotDisplayName(slot)
			if strings.TrimSpace(checkins[i].AccountName) == "" || checkins[i].AccountName == accID {
				checkins[i].AccountName = accName
			}
			if strings.TrimSpace(checkins[i].Nickname) == "" || checkins[i].Nickname == accID {
				checkins[i].Nickname = nick
			}
			continue
		}
		if (accID == "" || strings.EqualFold(accID, "primary")) && cmsAccount != nil {
			nick, _ := cmsAccount["nickname"].(string)
			user, _ := cmsAccount["username"].(string)
			display := firstNonEmpty(nick, user)
			if display != "" {
				if strings.TrimSpace(checkins[i].AccountName) == "" {
					checkins[i].AccountName = display
				}
				if strings.TrimSpace(checkins[i].Nickname) == "" {
					checkins[i].Nickname = display
				}
			}
		}
	}
}

// syncFBZSlotsCheckinHistory idempotently mirrors FBZ slot check-in outcomes into local hdhive_checkin_history.
func (s *Service) syncFBZSlotsCheckinHistory(ctx context.Context, slots []HDHiveFBZSlot) int {
	if s == nil || s.store == nil || len(slots) == 0 {
		return 0
	}
	s.fbzCheckinSyncMu.Lock()
	defer s.fbzCheckinSyncMu.Unlock()

	primarySlot := findPrimaryBoundFBZSlot(slots)
	inserted := 0
	now := s.nowFn()
	for _, slot := range slots {
		if !slot.Bound {
			continue
		}
		checkinDate := strings.TrimSpace(slot.LastCheckinDate)
		if len(checkinDate) > 10 {
			checkinDate = checkinDate[:10]
		}
		if checkinDate == "" {
			continue
		}
		summary := strings.TrimSpace(slot.LastCheckinSummary)
		lastAt := strings.TrimSpace(slot.LastCheckinAt)
		if summary == "" && lastAt == "" && !slot.CheckedInToday {
			continue
		}
		slotID := strings.TrimSpace(slot.ID)
		if slotID == "" {
			slotID = "primary"
		}
		dedupeIDs := []string{slotID}
		if slot.IsPrimary || (primarySlot != nil && primarySlot.ID == slot.ID) {
			dedupeIDs = append(dedupeIDs, "primary")
		}
		exists, err := s.store.hasHDHiveCheckinForDate(ctx, dedupeIDs, checkinDate)
		if err != nil || exists {
			continue
		}
		points := parseFBZCheckinPoints(summary)
		rec := HDHiveCheckinRecord{
			AccountID:    slotID,
			CheckinDate:  checkinDate,
			TriggerType:  "fbz_sync",
			Mode:         inferFBZCheckinMode(summary, slot.AutoCheckinMode),
			PointsEarned: points,
			PointsDelta:  points,
			Status:       inferFBZCheckinStatus(summary),
			DryRun:       false,
			Message:      logx.RedactInlineSecrets(summary),
			CreatedAt:    normalizeFBZCheckinTimestamp(lastAt, now),
		}
		if _, err := s.store.addHDHiveCheckin(ctx, rec); err == nil {
			inserted++
		}
	}
	return inserted
}

// syncPrimaryFBZSlotConfigToLocal mirrors the primary bound FBZ slot's auto check-in strategy
// into local hdhive plugin config only when values differ, preserving all secrets and other keys.
func (s *Service) syncPrimaryFBZSlotConfigToLocal(ctx context.Context, slots []HDHiveFBZSlot) bool {
	if s == nil || s.store == nil || len(slots) == 0 {
		return false
	}
	if s.HDHiveSource(ctx) != "fbz" {
		return false
	}
	primary := findPrimaryBoundFBZSlot(slots)
	if primary == nil {
		return false
	}
	rawMode := strings.ToLower(strings.TrimSpace(primary.AutoCheckinMode))
	wantAuto := rawMode == "normal" || rawMode == "gambler"
	wantMode := ""
	if rawMode == "gambler" || rawMode == "normal" {
		wantMode = rawMode
	}
	wantNotify := primary.NotifyCheckin

	s.configMu.Lock()
	defer s.configMu.Unlock()

	row, err := s.store.getRawConfig(ctx, "hdhive")
	if err != nil {
		return false
	}
	merged := cloneMap(row.Config)
	if merged == nil {
		merged = make(map[string]any)
	}
	changed := false
	curAuto, hasAuto := merged["auto_checkin"].(bool)
	if !hasAuto || curAuto != wantAuto {
		merged["auto_checkin"] = wantAuto
		changed = true
	}
	if wantMode != "" {
		curMode, _ := merged["checkin_mode"].(string)
		if strings.ToLower(strings.TrimSpace(curMode)) != wantMode {
			merged["checkin_mode"] = wantMode
			changed = true
		}
	}
	curNotify, hasNotify := merged["notify_enabled"].(bool)
	if !hasNotify || curNotify != wantNotify {
		merged["notify_enabled"] = wantNotify
		changed = true
	}
	if !changed {
		return false
	}
	_, err = s.store.saveRawConfig(ctx, "hdhive", merged, "fbz_slot_sync")
	return err == nil
}

// syncLocalHDHiveConfigToFBZPrimarySlot best-effort pushes explicit MediaHub changes of
// auto_checkin / checkin_mode / notify_enabled back to FBZ's primary bound slot.
func (s *Service) syncLocalHDHiveConfigToFBZPrimarySlot(ctx context.Context, prevCfg, incoming, savedCfg map[string]any) {
	if s == nil || len(incoming) == 0 {
		return
	}
	if s.HDHiveSource(ctx) != "fbz" {
		return
	}
	_, autoIn := incoming["auto_checkin"]
	_, modeIn := incoming["checkin_mode"]
	_, notifyIn := incoming["notify_enabled"]
	if !autoIn && !modeIn && !notifyIn {
		return
	}

	prevAuto, hadPrevAuto := prevCfg["auto_checkin"].(bool)
	newAuto, _ := savedCfg["auto_checkin"].(bool)
	autoChanged := autoIn && (!hadPrevAuto || newAuto != prevAuto)

	prevModeRaw, _ := prevCfg["checkin_mode"].(string)
	newModeRaw, _ := savedCfg["checkin_mode"].(string)
	prevMode := strings.ToLower(strings.TrimSpace(prevModeRaw))
	newMode := strings.ToLower(strings.TrimSpace(newModeRaw))
	modeChanged := modeIn && newMode != prevMode

	prevNotify, hadPrevNotify := prevCfg["notify_enabled"].(bool)
	newNotify, hasNewNotify := savedCfg["notify_enabled"].(bool)
	notifyChanged := notifyIn && hasNewNotify && (!hadPrevNotify || newNotify != prevNotify)

	if !autoChanged && !modeChanged && !notifyChanged {
		return
	}

	client := s.activeHDHiveClient(ctx)
	slotMgr, ok := client.(HDHiveFBZSlotManager)
	if !ok || client == nil || !client.Configured() {
		return
	}
	slots, supported, err := slotMgr.ListFBZSlots(ctx)
	if err != nil {
		if s.logger != nil {
			s.logger.Warn("反向同步影巢签到配置到 FBZ 时获取槽位失败", "error", logx.RedactInlineSecrets(err.Error()))
		}
		s.store.appendLog(ctx, "hdhive", "warn", "反向同步签到配置到 FBZ 失败: "+logx.RedactInlineSecrets(err.Error()))
		return
	}
	if !supported || len(slots) == 0 {
		return
	}
	primary := findPrimaryBoundFBZSlot(slots)
	if primary == nil {
		return
	}

	var patch HDHiveFBZUpdateSlotRequest
	needUpdate := false
	if autoChanged || modeChanged {
		effectiveAuto := newAuto
		if !autoChanged && !autoIn {
			curFBZMode := strings.ToLower(strings.TrimSpace(primary.AutoCheckinMode))
			if curFBZMode == "normal" || curFBZMode == "gambler" {
				effectiveAuto = true
			}
		}
		targetMode := "off"
		if effectiveAuto {
			if newMode == "gambler" {
				targetMode = "gambler"
			} else {
				targetMode = "normal"
			}
		}
		if strings.ToLower(strings.TrimSpace(primary.AutoCheckinMode)) != targetMode {
			patch.AutoCheckinMode = &targetMode
			needUpdate = true
		}
	}
	if notifyChanged && primary.NotifyCheckin != newNotify {
		v := newNotify
		patch.NotifyCheckin = &v
		needUpdate = true
	}
	if !needUpdate {
		return
	}
	if _, err := slotMgr.UpdateFBZSlot(ctx, primary.ID, patch); err != nil {
		if s.logger != nil {
			s.logger.Warn("反向同步影巢签到配置到 FBZ 主槽位失败", "slot_id", primary.ID, "error", logx.RedactInlineSecrets(err.Error()))
		}
		s.store.appendLog(ctx, "hdhive", "warn", "反向同步签到配置到 FBZ 主槽位失败: "+logx.RedactInlineSecrets(err.Error()))
		return
	}
	s.store.appendLog(ctx, "hdhive", "info", "已将签到配置反向同步至 FBZ 主槽位")
}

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
	s.syncPrimaryFBZSlotConfigToLocal(r.Context(), items)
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
	s.syncPrimaryFBZSlotConfigToLocal(r.Context(), items)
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
	s.syncPrimaryFBZSlotConfigToLocal(r.Context(), items)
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
	s.syncFBZSlotsCheckinHistory(r.Context(), res.Items)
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
	if !rec.DryRun {
		if mgr, mErr := s.activeFBZSlotManager(r.Context()); mErr == nil {
			if slots, supported, lErr := mgr.ListFBZSlots(r.Context()); lErr == nil && supported && len(slots) > 0 {
				s.syncFBZSlotsCheckinHistory(r.Context(), slots)
			}
		}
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
	savedCfg := cfg
	if res != nil {
		savedCfg = res.Config
	}
	s.syncStorageRoutingToCloud115(r.Context(), savedCfg)
	s.notifyStorageRoutingObserver(r.Context(), savedCfg)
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

func (s *Service) syncStorageRoutingToCloud115(ctx context.Context, cfg HDHiveFBZStorageRoutingConfig) {
	if s == nil || s.store == nil || len(cfg.Channels) == 0 {
		return
	}
	normalizeCID := func(raw string) string {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "0" {
			return ""
		}
		return trimmed
	}
	updates := make(map[string]string, 4)
	if ch115, ok := cfg.Channels["115"]; ok {
		updates["movie_target_cid"] = normalizeCID(ch115.MovieDirID)
		updates["tv_target_cid"] = normalizeCID(ch115.TVDirID)
	}
	if chOff, ok := cfg.Channels["offline"]; ok {
		updates["offline_movie_target_cid"] = normalizeCID(chOff.MovieDirID)
		updates["offline_tv_target_cid"] = normalizeCID(chOff.TVDirID)
	}
	if len(updates) == 0 {
		return
	}
	s.configMu.Lock()
	defer s.configMu.Unlock()
	row, err := s.store.getRawConfig(ctx, "cloud115")
	if err != nil {
		return
	}
	merged := cloneMap(row.Config)
	if merged == nil {
		merged = make(map[string]any)
	}
	for k, v := range updates {
		merged[k] = v
	}
	_, _ = s.store.saveRawConfig(ctx, "cloud115", merged, "storage_routing_sync")
}

func (s *Service) notifyStorageRoutingObserver(ctx context.Context, cfg HDHiveFBZStorageRoutingConfig) {
	if s == nil {
		return
	}
	s.storageRoutingObsMu.RLock()
	fn := s.storageRoutingObserver
	s.storageRoutingObsMu.RUnlock()
	if fn != nil {
		fn(ctx, cfg)
	}
}

// GetFBZUnified115Dirs returns the unified 115 channel movie/TV directory IDs and names
// from FBZ default storage routing, falling back to cached cloud115 leaf target CIDs.
func (s *Service) GetFBZUnified115Dirs(ctx context.Context) (movieCID, movieName, tvCID, tvName string, ok bool) {
	if s == nil {
		return "", "", "", "", false
	}
	cleanCID := func(raw string) string {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "0" {
			return ""
		}
		return trimmed
	}
	if mgr, err := s.activeFBZStorageRoutingManager(ctx); err == nil {
		if res, rErr := mgr.GetFBZStorageRouting(ctx); rErr == nil && res != nil && res.Config.Channels != nil {
			if ch, exists := res.Config.Channels["115"]; exists {
				movieCID = cleanCID(ch.MovieDirID)
				movieName = strings.TrimSpace(ch.MovieDirName)
				tvCID = cleanCID(ch.TVDirID)
				tvName = strings.TrimSpace(ch.TVDirName)
				if movieCID != "" || tvCID != "" {
					return movieCID, movieName, tvCID, tvName, true
				}
			}
		}
	}
	movieCID = cleanCID(s.configString(ctx, "cloud115", "movie_target_cid", ""))
	tvCID = cleanCID(s.configString(ctx, "cloud115", "tv_target_cid", ""))
	if movieCID != "" || tvCID != "" {
		return movieCID, "", tvCID, "", true
	}
	return "", "", "", "", false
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
