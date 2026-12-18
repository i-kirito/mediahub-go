package community

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"math/big"
	"net/http"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"mediahub-go/internal/gateway/wecom"
)

var botSecretFields = []string{
	"tg_bot_token",
	"wecom_corpsecret",
	"wecom_token",
	"wecom_aeskey",
	"wecom_callback_token",
	"wecom_callback_aes_key",
	"webhook_secret",
	"webhook_token",
	"bot_token",
}

func (s *Service) mountBotAdminCompatRoutes(r chi.Router) {
	// Library notification filters (6)
	r.Get("/api/bot/library-block-notify/libraries", s.handleBotLibraryBlockNotifyGet)
	r.Post("/api/bot/library-block-notify/libraries", s.handleBotLibraryBlockNotifySave)
	r.Get("/api/bot/library-notify/libraries", s.handleBotLibraryNotifyGet)
	r.Post("/api/bot/library-notify/libraries", s.handleBotLibraryNotifySave)
	r.Get("/api/bot/playback-notify/libraries", s.handleBotPlaybackNotifyGet)
	r.Post("/api/bot/playback-notify/libraries", s.handleBotPlaybackNotifySave)

	// Lottery & scratch card administration (6)
	r.Get("/api/bot/lottery_pool", s.handleBotLotteryPool)
	r.Post("/api/bot/lottery_draw", s.handleBotLotteryDraw)
	r.Post("/api/bot/lottery_fix_pool", s.handleBotLotteryFixPool)
	r.Post("/api/bot/lottery_init_pool", s.handleBotLotteryInitPool)
	r.Post("/api/bot/lottery_reset", s.handleBotLotteryReset)
	r.Post("/api/bot/scratch_clear", s.handleBotScratchClear)

	// Registration quota, logs & open-reg notification (6)
	r.Get("/api/bot/reg_logs", s.handleBotRegLogs)
	r.Post("/api/bot/reg_logs/clear", s.handleBotRegLogsClear)
	r.Get("/api/bot/reg_quota_status", s.handleBotRegQuotaStatus)
	r.Get("/api/bot/reg_stats", s.handleBotRegStats)
	r.Post("/api/bot/reg_batch_reset", s.handleBotRegBatchReset)
	r.Post("/api/bot/open_reg_notify", s.handleBotOpenRegNotify)

	// Bot settings, bindings, tests & blacklist (10)
	r.Get("/api/bot/settings", s.handleBotSettingsGet)
	r.Post("/api/bot/settings", s.handleBotSettingsSave)
	r.Post("/api/bot/sync_tg_usernames", s.handleBotSyncTGUsernames)
	r.Get("/api/bot/tg_bindings", s.handleBotTGBindings)
	r.Post("/api/bot/test", s.handleBotTest)
	r.Post("/api/bot/test_channel", s.handleBotTestChannel)
	r.Post("/api/bot/test_wecom", s.handleBotTestWeCom)
	r.Get("/api/bot/user_blacklist", s.handleBotUserBlacklistGet)
	r.Post("/api/bot/user_blacklist/add", s.handleBotUserBlacklistAdd)
	r.Post("/api/bot/user_blacklist/remove", s.handleBotUserBlacklistRemove)
}

// ---------------- Library Notification Filters ----------------

func (s *Service) defaultLibrariesList() []map[string]any {
	return []map[string]any{
		{"id": "movies", "name": "电影", "type": "movies", "collection_type": "movies"},
		{"id": "tvshows", "name": "剧集", "type": "tvshows", "collection_type": "tvshows"},
		{"id": "anime", "name": "动漫", "type": "tvshows", "collection_type": "tvshows"},
	}
}

func (s *Service) loadConfigFileMap() map[string]any {
	if s == nil || strings.TrimSpace(s.configFile) == "" {
		return nil
	}
	data, err := os.ReadFile(s.configFile)
	if err != nil || len(strings.TrimSpace(string(data))) == 0 {
		return nil
	}
	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil
	}
	return raw
}

func extractStringSliceAny(v any) []string {
	switch x := v.(type) {
	case nil:
		return []string{}
	case []string:
		return normalizeStringSlice(x)
	case []any:
		out := make([]string, 0, len(x))
		for _, item := range x {
			if s := strings.TrimSpace(anyToString(item)); s != "" {
				out = append(out, s)
			}
		}
		return normalizeStringSlice(out)
	case string:
		trimmed := strings.TrimSpace(x)
		if trimmed == "" {
			return []string{}
		}
		if strings.HasPrefix(trimmed, "[") {
			var arr []any
			if err := json.Unmarshal([]byte(trimmed), &arr); err == nil {
				return extractStringSliceAny(arr)
			}
		}
		return normalizeStringSlice(strings.Split(trimmed, ","))
	default:
		return []string{}
	}
}

func (s *Service) resolveEmbyLibraries(ctx context.Context) []map[string]any {
	var libs []map[string]any
	if s != nil && s.embyLibraries != nil {
		if got, err := s.embyLibraries(ctx); err == nil && len(got) > 0 {
			libs = got
		}
	}
	if len(libs) == 0 {
		libs = s.defaultLibrariesList()
	}
	out := make([]map[string]any, 0, len(libs))
	for _, lib := range libs {
		cp := make(map[string]any, len(lib)+1)
		for k, v := range lib {
			cp[k] = v
		}
		ct := firstNonEmptyStr(anyToString(cp["collection_type"]), anyToString(cp["type"]))
		if ct != "" {
			cp["collection_type"] = ct
			if _, ok := cp["type"]; !ok {
				cp["type"] = ct
			}
		}
		out = append(out, cp)
	}
	return out
}

func (s *Service) loadEffectiveBlockedLibraryIDs(ctx context.Context) []string {
	var stored struct {
		BlockedIDs []string `json:"blocked_library_ids"`
	}
	if ok, err := s.getKVJSON(ctx, "bot_library_block_notify", &stored); err == nil && ok {
		return normalizeStringSlice(stored.BlockedIDs)
	}
	if cfgMap := s.loadConfigFileMap(); cfgMap != nil {
		return extractStringSliceAny(cfgMap["library_notify_blocked_library_ids"])
	}
	return []string{}
}

func (s *Service) loadEffectiveMosaicLibraryIDs(ctx context.Context) []string {
	var stored struct {
		MosaicIDs []string `json:"mosaic_library_ids"`
	}
	if ok, err := s.getKVJSON(ctx, "bot_library_notify", &stored); err == nil && ok {
		return normalizeStringSlice(stored.MosaicIDs)
	}
	if cfgMap := s.loadConfigFileMap(); cfgMap != nil {
		return extractStringSliceAny(cfgMap["library_notify_mosaic_library_ids"])
	}
	return []string{}
}

func (s *Service) loadEffectivePlaybackExcludedLibraryIDs(ctx context.Context) []string {
	var stored struct {
		ExcludedIDs []string `json:"excluded_library_ids"`
	}
	if ok, err := s.getKVJSON(ctx, "bot_playback_notify", &stored); err == nil && ok {
		return normalizeStringSlice(stored.ExcludedIDs)
	}
	if cfgMap := s.loadConfigFileMap(); cfgMap != nil {
		return extractStringSliceAny(cfgMap["playback_notify_excluded_library_ids"])
	}
	return []string{}
}

func (s *Service) triggerNotifyReloader(ctx context.Context) {
	if s == nil || s.notifyReloader == nil {
		return
	}
	settings, err := s.loadRawBotSettings(ctx)
	if err != nil {
		return
	}
	blockedIDs := s.loadEffectiveBlockedLibraryIDs(ctx)
	mosaicIDs := s.loadEffectiveMosaicLibraryIDs(ctx)
	playbackExcludedIDs := s.loadEffectivePlaybackExcludedLibraryIDs(ctx)
	s.notifyReloader(ctx, settings, blockedIDs, mosaicIDs, playbackExcludedIDs)
}

func (s *Service) handleBotLibraryBlockNotifyGet(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminIfPresent(w, r) {
		return
	}
	blockedIDs := s.loadEffectiveBlockedLibraryIDs(r.Context())
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data": map[string]any{
			"libraries":            s.resolveEmbyLibraries(r.Context()),
			"blocked_library_ids":  blockedIDs,
			"excluded_library_ids": blockedIDs,
		},
	})
}

func (s *Service) handleBotLibraryBlockNotifySave(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminIfPresent(w, r) {
		return
	}
	var body struct {
		BlockedIDs  []string `json:"blocked_library_ids"`
		ExcludedIDs []string `json:"excluded_library_ids"`
	}
	if err := decodeRequiredJSON(r, &body); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	ids := body.BlockedIDs
	if len(ids) == 0 && len(body.ExcludedIDs) > 0 {
		ids = body.ExcludedIDs
	}
	ids = normalizeStringSlice(ids)
	if err := s.setKVJSON(r.Context(), "bot_library_block_notify", map[string]any{"blocked_library_ids": ids}); err != nil {
		writeDomainError(w, err)
		return
	}
	s.triggerNotifyReloader(r.Context())
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"message": "入库通知屏蔽库已保存",
		"data": map[string]any{
			"blocked_library_ids":  ids,
			"excluded_library_ids": ids,
		},
	})
}

func (s *Service) handleBotLibraryNotifyGet(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminIfPresent(w, r) {
		return
	}
	mosaicIDs := s.loadEffectiveMosaicLibraryIDs(r.Context())
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data": map[string]any{
			"libraries":            s.resolveEmbyLibraries(r.Context()),
			"mosaic_library_ids":   mosaicIDs,
			"excluded_library_ids": mosaicIDs,
		},
	})
}

func (s *Service) handleBotLibraryNotifySave(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminIfPresent(w, r) {
		return
	}
	var body struct {
		MosaicIDs   []string `json:"mosaic_library_ids"`
		ExcludedIDs []string `json:"excluded_library_ids"`
	}
	if err := decodeRequiredJSON(r, &body); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	ids := body.MosaicIDs
	if len(ids) == 0 && len(body.ExcludedIDs) > 0 {
		ids = body.ExcludedIDs
	}
	ids = normalizeStringSlice(ids)
	if err := s.setKVJSON(r.Context(), "bot_library_notify", map[string]any{"mosaic_library_ids": ids}); err != nil {
		writeDomainError(w, err)
		return
	}
	s.triggerNotifyReloader(r.Context())
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"message": "入库通知媒体库配置已保存",
		"data": map[string]any{
			"mosaic_library_ids":   ids,
			"excluded_library_ids": ids,
		},
	})
}

func (s *Service) handleBotPlaybackNotifyGet(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminIfPresent(w, r) {
		return
	}
	excludedIDs := s.loadEffectivePlaybackExcludedLibraryIDs(r.Context())
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data": map[string]any{
			"libraries":            s.resolveEmbyLibraries(r.Context()),
			"excluded_library_ids": excludedIDs,
		},
	})
}

func (s *Service) handleBotPlaybackNotifySave(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminIfPresent(w, r) {
		return
	}
	var body struct {
		ExcludedIDs []string `json:"excluded_library_ids"`
	}
	if err := decodeRequiredJSON(r, &body); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	ids := normalizeStringSlice(body.ExcludedIDs)
	if err := s.setKVJSON(r.Context(), "bot_playback_notify", map[string]any{"excluded_library_ids": ids}); err != nil {
		writeDomainError(w, err)
		return
	}
	s.triggerNotifyReloader(r.Context())
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"message": "播放通知媒体库过滤配置已保存",
		"data": map[string]any{
			"excluded_library_ids": ids,
		},
	})
}

// ---------------- Lottery & Scratch Card Admin ----------------

type lotteryPoolState struct {
	InitPool int `json:"init_pool"`
}

func (s *Service) loadLotteryPoolState(ctx context.Context) (todayPool, todayTickets, initPool int, targetDate string, err error) {
	if err := s.ensureCompatSchema(ctx); err != nil {
		return 0, 0, 0, "", err
	}
	targetDate = s.nowFn().UTC().Format("2006-01-02")
	var st lotteryPoolState
	_, _ = s.getKVJSON(ctx, "bot_lottery_pool_state", &st)
	initPool = st.InitPool

	ticketSum := 0
	if !s.store.hasSQL() {
		cs := s.compatState()
		cs.mu.RLock()
		for _, t := range cs.lotteryTickets {
			if t.DrawDate == targetDate {
				todayTickets++
				ticketSum += t.Cost
			}
		}
		cs.mu.RUnlock()
	} else {
		_ = s.store.reader.QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(SUM(cost), 0) FROM lottery_tickets WHERE draw_date = ?`, targetDate).
			Scan(&todayTickets, &ticketSum)
	}
	todayPool = initPool + ticketSum
	if todayPool < 0 {
		todayPool = 0
	}
	return todayPool, todayTickets, initPool, targetDate, nil
}

func (s *Service) handleBotLotteryPool(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminIfPresent(w, r) {
		return
	}
	todayPool, todayTickets, initPool, targetDate, err := s.loadLotteryPoolState(r.Context())
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data": map[string]any{
			"today_pool":     todayPool,
			"today_tickets":  todayTickets,
			"init_pool":      initPool,
			"target_date":    targetDate,
			"next_draw_time": "每天 20:00 开奖",
		},
	})
}

func (s *Service) handleBotLotteryInitPool(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminIfPresent(w, r) {
		return
	}
	var body struct {
		InitPool int `json:"init_pool"`
		Delta    int `json:"delta"`
	}
	if err := decodeRequiredJSON(r, &body); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	delta := body.InitPool
	if delta == 0 {
		delta = body.Delta
	}
	var st lotteryPoolState
	_, _ = s.getKVJSON(r.Context(), "bot_lottery_pool_state", &st)
	st.InitPool += delta
	if st.InitPool < 0 {
		st.InitPool = 0
	}
	if err := s.setKVJSON(r.Context(), "bot_lottery_pool_state", st); err != nil {
		writeDomainError(w, err)
		return
	}
	todayPool, _, _, _, _ := s.loadLotteryPoolState(r.Context())
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"message": fmt.Sprintf("奖池已调整，当前奖池：%d 积分", todayPool),
		"data": map[string]any{
			"new_pool":  todayPool,
			"init_pool": st.InitPool,
		},
	})
}

func (s *Service) handleBotLotteryFixPool(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminIfPresent(w, r) {
		return
	}
	var st lotteryPoolState
	_, _ = s.getKVJSON(r.Context(), "bot_lottery_pool_state", &st)
	if st.InitPool < 0 {
		st.InitPool = 0
		_ = s.setKVJSON(r.Context(), "bot_lottery_pool_state", st)
	}
	todayPool, todayTickets, _, targetDate, err := s.loadLotteryPoolState(r.Context())
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"message": "奖池一致性校验修复完成",
		"data": map[string]any{
			"today_pool":    todayPool,
			"today_tickets": todayTickets,
			"target_date":   targetDate,
		},
	})
}

func (s *Service) handleBotLotteryDraw(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminIfPresent(w, r) {
		return
	}
	targetDate := s.nowFn().In(time.Local).Format("2006-01-02")
	pcfg := s.botPointConfigs(r.Context())
	if !cfgEnabled(pcfg, "enable_lottery", false) {
		writeJSON(w, http.StatusOK, map[string]any{
			"status":  "error",
			"message": "彩票功能未开启",
		})
		return
	}
	winning, winnerCount, remaining, err := s.botDrawLottery(r.Context(), pcfg, targetDate)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	if strings.TrimSpace(winning) == "" {
		writeJSON(w, http.StatusOK, map[string]any{
			"status":  "success",
			"message": "今日没有彩票，跳过开奖",
			"data": map[string]any{
				"draw_date":       targetDate,
				"winning_numbers": "",
				"total_pool":      0,
				"winner_count":    0,
			},
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"message": fmt.Sprintf("开奖完成：%s，中奖 %d 人，剩余奖池 %d", winning, winnerCount, remaining),
		"data": map[string]any{
			"draw_date":       targetDate,
			"winning_numbers": winning,
			"total_pool":      remaining,
			"winner_count":    winnerCount,
		},
	})
}

func (s *Service) handleBotLotteryReset(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminIfPresent(w, r) {
		return
	}
	if err := s.ensureCompatSchema(r.Context()); err != nil {
		writeDomainError(w, err)
		return
	}
	targetDate := s.nowFn().UTC().Format("2006-01-02")
	_ = s.setKVJSON(r.Context(), "bot_lottery_pool_state", lotteryPoolState{InitPool: 0})
	if !s.store.hasSQL() {
		cs := s.compatState()
		cs.mu.Lock()
		delete(cs.lotteryResults, targetDate)
		kept := make([]LotteryTicket, 0)
		for _, t := range cs.lotteryTickets {
			if t.DrawDate != targetDate {
				kept = append(kept, t)
			}
		}
		cs.lotteryTickets = kept
		cs.mu.Unlock()
	} else {
		s.store.writeMu.Lock()
		_, _ = s.store.writer.ExecContext(r.Context(), `DELETE FROM lottery_results WHERE draw_date = ?`, targetDate)
		_, _ = s.store.writer.ExecContext(r.Context(), `DELETE FROM lottery_tickets WHERE draw_date = ?`, targetDate)
		_, _ = s.store.writer.ExecContext(r.Context(), `DELETE FROM lottery_winners WHERE draw_date = ?`, targetDate)
		s.store.writeMu.Unlock()
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"message": "今日乐透已重置",
	})
}

func (s *Service) handleBotScratchClear(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminIfPresent(w, r) {
		return
	}
	if err := s.ensureCompatSchema(r.Context()); err != nil {
		writeDomainError(w, err)
		return
	}
	cleared := 0
	if !s.store.hasSQL() {
		cs := s.compatState()
		cs.mu.Lock()
		cleared = len(cs.scratchCards)
		cs.scratchCards = nil
		cs.mu.Unlock()
	} else {
		s.store.writeMu.Lock()
		_ = s.store.writer.QueryRowContext(r.Context(), `SELECT COUNT(*) FROM scratch_cards WHERE status = 'active'`).Scan(&cleared)
		_, _ = s.store.writer.ExecContext(r.Context(), `UPDATE scratch_cards SET status = 'cleared' WHERE status = 'active'`)
		s.store.writeMu.Unlock()
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"cleared": cleared,
		"message": fmt.Sprintf("已清理 %d 张未完成刮刮乐", cleared),
	})
}

func generateLotteryNumbers() string {
	picked := make(map[int]bool)
	nums := make([]int, 0, 5)
	for len(nums) < 5 {
		nBig, err := rand.Int(rand.Reader, big.NewInt(35))
		v := 1
		if err == nil {
			v = int(nBig.Int64()) + 1
		}
		if !picked[v] {
			picked[v] = true
			nums = append(nums, v)
		}
	}
	sort.Ints(nums)
	parts := make([]string, len(nums))
	for i, n := range nums {
		parts[i] = fmt.Sprintf("%02d", n)
	}
	return strings.Join(parts, " ")
}

// ---------------- Bot Registration Quota, Logs & Stats ----------------

func (s *Service) handleBotRegLogs(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminIfPresent(w, r) {
		return
	}
	if err := s.ensureCompatSchema(r.Context()); err != nil {
		writeDomainError(w, err)
		return
	}
	days := parseIntQuery(r, "days", 30)
	if days <= 0 {
		days = 30
	}
	cutoff := formatSQLiteTime(s.nowFn().UTC().AddDate(0, 0, -days))
	out := make([]RegLogEntry, 0)
	if !s.store.hasSQL() {
		cs := s.compatState()
		cs.mu.RLock()
		for _, item := range cs.regLogs {
			if item.CreatedAt >= cutoff {
				out = append(out, item)
			}
		}
		cs.mu.RUnlock()
	} else {
		rows, err := s.store.reader.QueryContext(r.Context(), `
			SELECT id, COALESCE(tg_user_id,''), COALESCE(emby_username,''), COALESCE(emby_user_id,''), COALESCE(reg_type,'open'), COALESCE(created_at,'')
			FROM tg_reg_logs WHERE created_at >= ? ORDER BY id DESC LIMIT 200`, cutoff)
		if err != nil {
			writeDomainError(w, err)
			return
		}
		defer rows.Close()
		for rows.Next() {
			var e RegLogEntry
			if err := rows.Scan(&e.ID, &e.TGUserID, &e.EmbyUsername, &e.EmbyUserID, &e.RegType, &e.CreatedAt); err != nil {
				writeDomainError(w, err)
				return
			}
			out = append(out, e)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data":   out,
		"items":  out,
		"total":  len(out),
		"days":   days,
	})
}

func (s *Service) handleBotRegLogsClear(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminIfPresent(w, r) {
		return
	}
	if err := s.ensureCompatSchema(r.Context()); err != nil {
		writeDomainError(w, err)
		return
	}
	if !s.store.hasSQL() {
		cs := s.compatState()
		cs.mu.Lock()
		cs.regLogs = nil
		cs.mu.Unlock()
	} else {
		s.store.writeMu.Lock()
		_, _ = s.store.writer.ExecContext(r.Context(), `DELETE FROM tg_reg_logs`)
		s.store.writeMu.Unlock()
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"message": "注册日志已清空",
	})
}

func (s *Service) handleBotRegQuotaStatus(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminIfPresent(w, r) {
		return
	}
	cfg, _ := s.loadRawBotSettings(r.Context())
	openReg := anyToBool(cfg["user_bot_open_reg"], false)
	mode := strings.ToLower(strings.TrimSpace(anyToString(cfg["user_bot_reg_quota_mode"])))
	if mode == "" {
		mode = "total"
	}
	quota := anyToInt(cfg["user_bot_reg_quota"], 0)
	dailyLimit := anyToInt(cfg["user_bot_reg_daily_limit"], 0)
	totalLimit := anyToInt(cfg["user_bot_reg_total_limit"], 0)
	if quota <= 0 {
		if mode == "batch" && dailyLimit > 0 {
			quota = dailyLimit
		} else if totalLimit > 0 {
			quota = totalLimit
		}
	}
	todayPrefix := s.nowFn().In(time.Local).Format("2006-01-02")
	usedToday, totalUsed := 0, 0
	if err := s.ensureCompatSchema(r.Context()); err == nil {
		if !s.store.hasSQL() {
			cs := s.compatState()
			cs.mu.RLock()
			totalUsed = len(cs.regLogs)
			for _, l := range cs.regLogs {
				if strings.HasPrefix(l.CreatedAt, todayPrefix) {
					usedToday++
				}
			}
			cs.mu.RUnlock()
		} else {
			_ = s.store.reader.QueryRowContext(r.Context(), `SELECT COUNT(*) FROM tg_reg_logs`).Scan(&totalUsed)
			_ = s.store.reader.QueryRowContext(r.Context(), `SELECT COUNT(*) FROM tg_reg_logs WHERE date(created_at,'localtime') = ?`, todayPrefix).Scan(&usedToday)
		}
	}
	totalUsers := 0
	if s.botEmby != nil && s.botEmby.Configured() {
		if users, err := s.botEmby.GetUsers(r.Context()); err == nil {
			totalUsers = len(users)
		}
	}
	if totalUsers == 0 {
		if all, err := s.botAllBindings(r.Context()); err == nil {
			totalUsers = len(all)
		}
	}
	batchUsed := anyToInt(cfg["user_bot_reg_batch_used"], 0)
	if batchUsed == 0 && usedToday > 0 {
		batchUsed = usedToday
	}
	remaining := 0
	if quota > 0 {
		used := totalUsers
		if mode == "batch" {
			used = batchUsed
		}
		remaining = quota - used
		if remaining < 0 {
			remaining = 0
		}
	}
	if dailyLimit > 0 {
		rem := dailyLimit - usedToday
		if rem < 0 {
			rem = 0
		}
		if dailyLimit == quota {
			remaining = rem
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data": map[string]any{
			"open_reg":    openReg,
			"quota_mode":  mode,
			"quota":       quota,
			"batch_used":  batchUsed,
			"total_users": totalUsers,
			"remaining":   remaining,
			"daily_limit": dailyLimit,
			"used_today":  usedToday,
			"total_limit": totalLimit,
			"total_used":  totalUsed,
		},
	})
}

func (s *Service) handleBotRegStats(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminIfPresent(w, r) {
		return
	}
	if err := s.ensureCompatSchema(r.Context()); err != nil {
		writeDomainError(w, err)
		return
	}
	now := s.nowFn().UTC()
	todayPrefix := now.Format("2006-01-02")
	weekCutoff := formatSQLiteTime(now.AddDate(0, 0, -7))
	monthCutoff := formatSQLiteTime(now.AddDate(0, 0, -30))

	total, today, week, month := 0, 0, 0, 0
	byType := map[string]int{}
	if !s.store.hasSQL() {
		cs := s.compatState()
		cs.mu.RLock()
		for _, l := range cs.regLogs {
			total++
			byType[firstNonEmptyStr(l.RegType, "open")]++
			if strings.HasPrefix(l.CreatedAt, todayPrefix) {
				today++
			}
			if l.CreatedAt >= weekCutoff {
				week++
			}
			if l.CreatedAt >= monthCutoff {
				month++
			}
		}
		cs.mu.RUnlock()
	} else {
		rows, err := s.store.reader.QueryContext(r.Context(), `SELECT COALESCE(reg_type,'open'), COALESCE(created_at,'') FROM tg_reg_logs`)
		if err == nil {
			defer rows.Close()
			for rows.Next() {
				var rt, ca string
				if rows.Scan(&rt, &ca) == nil {
					total++
					byType[firstNonEmptyStr(rt, "open")]++
					if strings.HasPrefix(ca, todayPrefix) {
						today++
					}
					if ca >= weekCutoff {
						week++
					}
					if ca >= monthCutoff {
						month++
					}
				}
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data": map[string]any{
			"total":   total,
			"today":   today,
			"week":    week,
			"month":   month,
			"by_type": byType,
			"daily":   []map[string]any{},
		},
	})
}

func (s *Service) handleBotRegBatchReset(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminIfPresent(w, r) {
		return
	}
	s.botSettingsMu.Lock()
	defer s.botSettingsMu.Unlock()
	cfg, err := s.loadRawBotSettings(r.Context())
	if err != nil {
		writeDomainError(w, err)
		return
	}
	cfg["reg_batch_reset_at"] = formatSQLiteTime(s.nowFn())
	cfg["user_bot_reg_batch_used"] = 0
	if err := s.setKVJSON(r.Context(), "bot_settings", s.botSettingsKVPayload(cfg)); err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"message": "注册批次配额已重置",
	})
}

func (s *Service) handleBotOpenRegNotify(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminIfPresent(w, r) {
		return
	}
	var body struct {
		IsOpen bool `json:"is_open"`
	}
	_ = decodeOptionalJSON(r, &body)
	if s.dryRun {
		writeJSON(w, http.StatusOK, map[string]any{
			"status":  "success",
			"is_open": body.IsOpen,
			"dry_run": true,
			"message": ternaryStr(body.IsOpen, "dry-run: 已触发开放注册通知", "dry-run: 已触发关闭注册通知"),
		})
		return
	}
	cfg, _ := s.loadRawBotSettings(r.Context())
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	sent, targets, err := s.sendBotOpenRegNotify(ctx, cfg, body.IsOpen)
	if err != nil && sent == 0 {
		writeJSON(w, http.StatusOK, map[string]any{
			"status":  "error",
			"is_open": body.IsOpen,
			"dry_run": false,
			"sent":    sent,
			"targets": targets,
			"message": "通知发送失败: " + err.Error(),
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"is_open": body.IsOpen,
		"dry_run": false,
		"sent":    sent,
		"targets": targets,
		"message": fmt.Sprintf("%s（已发送 %d/%d）", ternaryStr(body.IsOpen, "已触发开放注册通知", "已触发关闭注册通知"), sent, targets),
	})
}

// ---------------- Bot Settings (STRICT SECRET MASKING) ----------------

func (s *Service) loadRawBotSettings(ctx context.Context) (map[string]any, error) {
	defaults := map[string]any{
		"tg_bot_token":                   "",
		"tg_chat_id":                     "",
		"wecom_corpid":                   "",
		"wecom_corpsecret":               "",
		"wecom_agentid":                  "",
		"wecom_touser":                   "@all",
		"wecom_proxy_url":                "https://qyapi.weixin.qq.com",
		"wecom_token":                    "",
		"wecom_aeskey":                   "",
		"wecom_callback_enabled":         false,
		"wecom_callback_token":           "",
		"wecom_callback_aes_key":         "",
		"wecom_admin_users":              "",
		"webhook_token":                  "",
		"enable_bot":                     false,
		"enable_notify":                  false,
		"enable_library_notify":          false,
		"library_notify_channels":        `["tg_bot"]`,
		"notify_channels":                "",
		"notify_groups":                  "",
		"user_bot_template_user":         "",
		"user_bot_portal_url":            "",
		"user_bot_route_mode":            "block",
		"user_bot_allow_routes":          "",
		"user_bot_block_routes":          "",
		"user_bot_reg_days":              30,
		"user_bot_open_reg":              false,
		"user_bot_open_reg_notify_user":  false,
		"user_bot_open_reg_notify_group": false,
		"user_bot_reg_quota_mode":        "total",
		"user_bot_reg_quota":             0,
		"user_bot_max_reg":               0,
		"user_bot_reg_batch_used":        0,
		"user_bot_reg_daily_limit":       0,
		"user_bot_reg_total_limit":       0,
		"user_bot_group_enabled":         false,
		"user_bot_allowed_groups":        "",
		"user_bot_group_commands":        "checkin,help",
		"user_bot_welcome_msg":           "",
		"user_bot_group_delete_delay":    30,
		"user_bot_restriction_enabled":   false,
		"user_bot_required_channels":     "",
		"user_bot_required_groups":       "",
		"user_bot_restriction_cache_ttl": 120,
	}

	if fileMap := s.loadConfigFileMap(); fileMap != nil {
		for k := range defaults {
			if v, ok := fileMap[k]; ok && v != nil {
				defaults[k] = v
			}
		}
		// Legacy single-bot migration: an old deployment may only have a user
		// bot token; promote it to the unified tg_bot_token, then ignore the
		// retired per-role token keys entirely.
		if strings.TrimSpace(anyToString(defaults["tg_bot_token"])) == "" {
			for _, legacyKey := range []string{"tg_user_bot_token", "user_bot_token"} {
				if v, ok := fileMap[legacyKey]; ok && strings.TrimSpace(anyToString(v)) != "" {
					defaults["tg_bot_token"] = v
					break
				}
			}
		}
		// Copy any additional user_bot_* keys stored in config.json.
		for k, v := range fileMap {
			if k == "tg_user_bot_token" || k == "user_bot_token" {
				continue
			}
			if strings.HasPrefix(k, "user_bot_") && v != nil {
				if _, exists := defaults[k]; !exists {
					defaults[k] = v
				}
			}
		}
		// Map legacy config.json aliases when canonical keys are empty.
		legacyAliases := [][2]string{
			{"telegram_bot_token", "tg_bot_token"},
			{"telegram_chat_id", "tg_chat_id"},
			{"wecom_corp_id", "wecom_corpid"},
			{"wecom_secret", "wecom_corpsecret"},
			{"wecom_agent_id", "wecom_agentid"},
			{"wecom_to_user", "wecom_touser"},
		}
		for _, pair := range legacyAliases {
			if strings.TrimSpace(anyToString(defaults[pair[1]])) == "" {
				if v, ok := fileMap[pair[0]]; ok && strings.TrimSpace(anyToString(v)) != "" {
					defaults[pair[1]] = v
				}
			}
		}
	}

	if cfg := s.wecomDefaults; cfg != nil {
		defaults["wecom_callback_enabled"] = cfg.WeComCallbackEnabled
		defaults["wecom_callback_token"] = cfg.WeComCallbackToken
		defaults["wecom_callback_aes_key"] = cfg.WeComCallbackAESKey
		defaults["wecom_admin_users"] = cfg.WeComAdminUsers
		for key, value := range map[string]string{
			"wecom_corpid":     cfg.WeComCorpID,
			"wecom_corpsecret": cfg.WeComSecret,
			"wecom_agentid":    cfg.WeComAgentID,
			"wecom_proxy_url":  cfg.WeComProxyURL,
		} {
			if value != "" {
				defaults[key] = value
			}
		}
	}
	secretSet := make(map[string]bool, len(botSecretFields))
	for _, f := range botSecretFields {
		secretSet[f] = true
	}

	var stored map[string]any
	if ok, err := s.getKVJSON(ctx, "bot_settings", &stored); err != nil {
		return nil, err
	} else if ok {
		for k, v := range stored {
			if k == "tg_user_bot_token" || k == "user_bot_token" {
				continue
			}
			if secretSet[k] || k == "webhook_token" {
				if strings.TrimSpace(anyToString(v)) == "" && strings.TrimSpace(anyToString(defaults[k])) != "" {
					continue
				}
			}
			defaults[k] = v
		}
	}
	return defaults, nil
}

// botSettingsKVPayload returns the minimal override payload persisted to
// community_kv_config. Unchanged secrets stay only in config.json instead of
// being duplicated in plaintext inside SQLite.
func (s *Service) botSettingsKVPayload(cur map[string]any) map[string]any {
	fileMap := s.loadConfigFileMap()
	secretSet := make(map[string]bool, len(botSecretFields)+1)
	for _, f := range botSecretFields {
		secretSet[f] = true
	}
	secretSet["webhook_token"] = true
	out := make(map[string]any, len(cur))
	for k, v := range cur {
		if cfg := s.wecomDefaults; cfg != nil &&
			((k == "wecom_callback_enabled" && anyToBool(v, false) == cfg.WeComCallbackEnabled) ||
				(k == "wecom_admin_users" && anyToString(v) == cfg.WeComAdminUsers)) {
			continue
		}
		if secretSet[k] {
			sv := strings.TrimSpace(anyToString(v))
			if sv == "" {
				continue
			}
			if cfg := s.wecomDefaults; cfg != nil {
				if (k == "wecom_callback_token" && sv == cfg.WeComCallbackToken) ||
					(k == "wecom_callback_aes_key" && sv == cfg.WeComCallbackAESKey) ||
					(k == "wecom_corpsecret" && sv == cfg.WeComSecret) {
					continue
				}
			}
			if fileMap != nil {
				if fv, ok := fileMap[k]; ok && strings.TrimSpace(anyToString(fv)) == sv {
					continue
				}
			}
		}
		out[k] = v
	}
	return out
}

func maskBotSettingsForResponse(raw map[string]any) map[string]any {
	out := make(map[string]any, len(raw)+len(botSecretFields))
	for k, v := range raw {
		out[k] = v
	}
	for _, field := range botSecretFields {
		val := strings.TrimSpace(anyToString(out[field]))
		has := val != ""
		out["has_"+field] = has
		out[field+"_readonly"] = false
		out[field] = maskSecretValue(val)
	}
	return out
}

func (s *Service) handleBotSettingsGet(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminIfPresent(w, r) {
		return
	}
	raw, err := s.loadRawBotSettings(r.Context())
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data":   maskBotSettingsForResponse(raw),
	})
}

func (s *Service) handleBotSettingsSave(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminIfPresent(w, r) {
		return
	}
	var payload map[string]any
	if err := decodeRequiredJSON(r, &payload); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	s.botSettingsMu.Lock()
	defer s.botSettingsMu.Unlock()
	cur, err := s.loadRawBotSettings(r.Context())
	if err != nil {
		writeDomainError(w, err)
		return
	}
	prevBatchUsed := anyToInt(cur["user_bot_reg_batch_used"], 0)
	secretSet := make(map[string]bool, len(botSecretFields))
	for _, f := range botSecretFields {
		secretSet[f] = true
	}
	for k, v := range payload {
		if strings.HasPrefix(k, "has_") || strings.HasSuffix(k, "_readonly") {
			continue
		}
		if k == "tg_user_bot_token" || k == "user_bot_token" {
			continue
		}
		if secretSet[k] {
			sv := strings.TrimSpace(anyToString(v))
			if isMaskedSecretPlaceholder(sv) {
				// Preserve previously saved secret when UI sends blank or masked placeholder.
				continue
			}
			cur[k] = sv
			continue
		}
		cur[k] = v
	}
	if _, enabled := payload["wecom_callback_enabled"]; enabled && anyToBool(cur["wecom_callback_enabled"], false) {
		if _, err := wecom.NewCallbackCodec(anyToString(cur["wecom_callback_token"]), anyToString(cur["wecom_callback_aes_key"]), anyToString(cur["wecom_corpid"])); err != nil {
			writeErrorJSON(w, http.StatusBadRequest, "invalid_wecom_callback", "启用企微回调需要配置 CorpID、Token 和有效的 43 位 EncodingAESKey")
			return
		}
	}
	// The legacy UI always submits user_bot_reg_batch_used=0 on save; preserve
	// the real counter unless the dedicated reset endpoint is used.
	if anyToInt(cur["user_bot_reg_batch_used"], 0) == 0 && prevBatchUsed > 0 {
		cur["user_bot_reg_batch_used"] = prevBatchUsed
	}
	if err := s.setKVJSON(r.Context(), "bot_settings", s.botSettingsKVPayload(cur)); err != nil {
		writeDomainError(w, err)
		return
	}
	s.triggerNotifyReloader(r.Context())
	s.signalBotReload()
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"message": "机器人配置已保存",
		"data":    maskBotSettingsForResponse(cur),
	})
}

// ---------------- Bot Bindings, Sync, Test & Blacklist ----------------

func (s *Service) handleBotTGBindings(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminIfPresent(w, r) {
		return
	}
	if err := s.ensureCompatSchema(r.Context()); err != nil {
		writeDomainError(w, err)
		return
	}
	out := make([]TGBinding, 0)
	if !s.store.hasSQL() {
		cs := s.compatState()
		cs.mu.RLock()
		for _, b := range cs.tgBindings {
			out = append(out, *b)
		}
		cs.mu.RUnlock()
		sort.Slice(out, func(i, j int) bool { return out[i].BoundAt > out[j].BoundAt })
	} else {
		// Note: init_password is intentionally NOT selected or returned.
		rows, err := s.store.reader.QueryContext(r.Context(), `
			SELECT tg_user_id, COALESCE(emby_user_id,''), COALESCE(emby_username,''), COALESCE(tg_username,''), COALESCE(tg_display_name,''), COALESCE(notify_enabled,0), COALESCE(bound_at,'')
			FROM tg_user_bindings ORDER BY bound_at DESC`)
		if err != nil {
			writeDomainError(w, err)
			return
		}
		defer rows.Close()
		for rows.Next() {
			var b TGBinding
			var notify int
			if err := rows.Scan(&b.TGUserID, &b.EmbyUserID, &b.EmbyUsername, &b.TGUsername, &b.TGDisplayName, &notify, &b.BoundAt); err != nil {
				writeDomainError(w, err)
				return
			}
			b.NotifyEnabled = notify != 0
			out = append(out, b)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data":   out,
		"items":  out,
		"total":  len(out),
	})
}

func (s *Service) handleBotSyncTGUsernames(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminIfPresent(w, r) {
		return
	}
	if s.dryRun {
		writeJSON(w, http.StatusOK, map[string]any{
			"status":  "success",
			"synced":  0,
			"dry_run": true,
			"data":    map[string]any{"updated": 0, "skipped": 0, "failed": 0},
			"message": "dry-run: 未实际同步 Telegram 用户名",
		})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()
	updated, skipped, failed, err := s.syncBotTGUsernames(ctx)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"status":  "error",
			"synced":  0,
			"dry_run": false,
			"data":    map[string]any{"updated": 0, "skipped": 0, "failed": 0},
			"message": "同步失败: " + err.Error(),
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"synced":  updated,
		"dry_run": false,
		"data": map[string]any{
			"updated": updated,
			"skipped": skipped,
			"failed":  failed,
			"total":   updated + skipped + failed,
		},
		"message": fmt.Sprintf("Telegram 用户名同步完成：更新 %d，跳过 %d，失败 %d", updated, skipped, failed),
	})
}

func splitCSVTrimmed(raw string) []string {
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if t := strings.TrimSpace(p); t != "" {
			out = append(out, t)
		}
	}
	return out
}

func (s *Service) handleBotTest(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminIfPresent(w, r) {
		return
	}
	cfg, _ := s.loadRawBotSettings(r.Context())
	botToken := strings.TrimSpace(anyToString(cfg["tg_bot_token"]))
	chatIDs := splitCSVTrimmed(anyToString(cfg["tg_chat_id"]))
	configured := botToken != "" && len(chatIDs) > 0

	if !s.dryRun && s.tgSender != nil {
		if !configured {
			writeJSON(w, http.StatusOK, map[string]any{
				"status":     "error",
				"configured": false,
				"dry_run":    false,
				"message":    "Telegram Bot Token 或 Chat ID 尚未配置",
			})
			return
		}
		sentCount := 0
		var lastErr error
		for _, cid := range chatIDs {
			if err := s.tgSender(r.Context(), botToken, cid, "✅ MediaHub-Go Telegram 机器人连通性测试成功"); err != nil {
				lastErr = err
			} else {
				sentCount++
			}
		}
		if sentCount == 0 {
			writeJSON(w, http.StatusOK, map[string]any{
				"status":     "error",
				"configured": true,
				"dry_run":    false,
				"message":    fmt.Sprintf("Telegram 测试消息发送失败: %v", lastErr),
			})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"status":     "success",
			"configured": true,
			"dry_run":    false,
			"sent":       sentCount,
			"message":    "Telegram 机器人测试消息已发送",
		})
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"status":     "success",
		"configured": configured,
		"dry_run":    s.dryRun,
		"message":    ternaryStr(configured, "Telegram 机器人测试通知已触发", "Telegram Bot Token 或 Chat ID 尚未配置"),
	})
}

func (s *Service) handleBotTestChannel(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminIfPresent(w, r) {
		return
	}
	var body struct {
		Channel string `json:"channel"`
		ChatID  string `json:"chat_id"`
		Name    string `json:"name"`
	}
	_ = decodeOptionalJSON(r, &body)
	chatID := strings.TrimSpace(body.ChatID)
	channelLabel := firstNonEmptyStr(body.Channel, body.Name, "tg_bot")

	if !s.dryRun && s.tgSender != nil {
		cfg, _ := s.loadRawBotSettings(r.Context())
		botToken := strings.TrimSpace(anyToString(cfg["tg_bot_token"]))
		if botToken == "" {
			writeJSON(w, http.StatusOK, map[string]any{
				"status":  "error",
				"channel": channelLabel,
				"chat_id": chatID,
				"dry_run": false,
				"message": "Telegram Bot Token 尚未配置",
			})
			return
		}
		if chatID == "" {
			writeJSON(w, http.StatusOK, map[string]any{
				"status":  "error",
				"channel": channelLabel,
				"chat_id": chatID,
				"dry_run": false,
				"message": "目标频道或群聊 Chat ID 不能为空",
			})
			return
		}
		if err := s.tgSender(r.Context(), botToken, chatID, "✅ MediaHub-Go 频道/群聊通知测试成功"); err != nil {
			writeJSON(w, http.StatusOK, map[string]any{
				"status":  "error",
				"channel": channelLabel,
				"chat_id": chatID,
				"dry_run": false,
				"message": fmt.Sprintf("频道/群聊测试消息发送失败: %v", err),
			})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"status":  "success",
			"channel": channelLabel,
			"chat_id": chatID,
			"dry_run": false,
			"message": "频道/群聊测试消息已发送",
		})
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"channel": channelLabel,
		"chat_id": chatID,
		"dry_run": s.dryRun,
		"message": "测试渠道推送已执行",
	})
}

func (s *Service) handleBotTestWeCom(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminIfPresent(w, r) {
		return
	}
	cfg, _ := s.loadRawBotSettings(r.Context())
	configured := strings.TrimSpace(anyToString(cfg["wecom_corpid"])) != "" && strings.TrimSpace(anyToString(cfg["wecom_corpsecret"])) != ""
	if !configured {
		writeJSON(w, http.StatusOK, map[string]any{
			"status":     "error",
			"configured": false,
			"dry_run":    s.dryRun,
			"message":    "企业微信 CorpID 或 CorpSecret 尚未配置",
		})
		return
	}
	if s.dryRun || s.botWeComTest == nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"status":     "success",
			"configured": true,
			"dry_run":    s.dryRun,
			"message":    ternaryStr(s.dryRun, "dry-run: 企业微信测试通知已触发", "企业微信测试发送器未接入，已跳过实际发送"),
		})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	if err := s.botWeComTest(ctx, cfg); err != nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"status":     "error",
			"configured": true,
			"dry_run":    false,
			"message":    "企业微信测试消息发送失败: " + err.Error(),
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":     "success",
		"configured": true,
		"dry_run":    false,
		"message":    "企业微信测试消息已发送",
	})
}

func (s *Service) handleBotUserBlacklistGet(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminIfPresent(w, r) {
		return
	}
	if err := s.ensureCompatSchema(r.Context()); err != nil {
		writeDomainError(w, err)
		return
	}
	out := make([]TGBlacklistEntry, 0)
	if !s.store.hasSQL() {
		cs := s.compatState()
		cs.mu.RLock()
		for _, e := range cs.tgBlacklist {
			out = append(out, *e)
		}
		cs.mu.RUnlock()
		sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt > out[j].CreatedAt })
	} else {
		rows, err := s.store.reader.QueryContext(r.Context(), `SELECT tg_user_id, COALESCE(reason,''), COALESCE(created_at,'') FROM tg_user_blacklist ORDER BY created_at DESC`)
		if err != nil {
			writeDomainError(w, err)
			return
		}
		defer rows.Close()
		for rows.Next() {
			var e TGBlacklistEntry
			if err := rows.Scan(&e.TGUserID, &e.Reason, &e.CreatedAt); err != nil {
				writeDomainError(w, err)
				return
			}
			out = append(out, e)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data":   out,
		"items":  out,
		"total":  len(out),
	})
}

func (s *Service) handleBotUserBlacklistAdd(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminIfPresent(w, r) {
		return
	}
	var body struct {
		TGUserID string `json:"tg_user_id"`
		UserID   string `json:"user_id"`
		Reason   string `json:"reason"`
	}
	if err := decodeRequiredJSON(r, &body); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	tgID := firstNonEmptyStr(body.TGUserID, body.UserID)
	if tgID == "" {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "tg_user_id is required")
		return
	}
	if err := s.ensureCompatSchema(r.Context()); err != nil {
		writeDomainError(w, err)
		return
	}
	nowStr := formatSQLiteTime(s.nowFn())
	entry := TGBlacklistEntry{TGUserID: tgID, Reason: strings.TrimSpace(body.Reason), CreatedAt: nowStr}
	if !s.store.hasSQL() {
		cs := s.compatState()
		cs.mu.Lock()
		cs.tgBlacklist[tgID] = &entry
		cs.mu.Unlock()
	} else {
		s.store.writeMu.Lock()
		_, err := s.store.writer.ExecContext(r.Context(), `
			INSERT INTO tg_user_blacklist (tg_user_id, reason, created_at)
			VALUES (?, ?, ?)
			ON CONFLICT(tg_user_id) DO UPDATE SET reason = excluded.reason`,
			entry.TGUserID, entry.Reason, entry.CreatedAt)
		s.store.writeMu.Unlock()
		if err != nil {
			writeDomainError(w, err)
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"message": "已加入黑名单",
		"data":    entry,
	})
}

func (s *Service) handleBotUserBlacklistRemove(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminIfPresent(w, r) {
		return
	}
	var body struct {
		TGUserID string `json:"tg_user_id"`
		UserID   string `json:"user_id"`
	}
	if err := decodeRequiredJSON(r, &body); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	tgID := firstNonEmptyStr(body.TGUserID, body.UserID)
	if tgID == "" {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "tg_user_id is required")
		return
	}
	if err := s.ensureCompatSchema(r.Context()); err != nil {
		writeDomainError(w, err)
		return
	}
	if !s.store.hasSQL() {
		cs := s.compatState()
		cs.mu.Lock()
		delete(cs.tgBlacklist, tgID)
		cs.mu.Unlock()
	} else {
		s.store.writeMu.Lock()
		_, err := s.store.writer.ExecContext(r.Context(), `DELETE FROM tg_user_blacklist WHERE tg_user_id = ?`, tgID)
		s.store.writeMu.Unlock()
		if err != nil {
			writeDomainError(w, err)
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"message": "已移出黑名单",
	})
}
