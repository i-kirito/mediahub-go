package community

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"strings"
	"time"

	"mediahub-go/internal/gateway/telegram"
)

// HandleBotWebhook accepts Telegram Bot API updates pushed to /api/bot/webhook.
// It is authenticated with the configured webhook_token (secret header or query).
func (s *Service) HandleBotWebhook(w http.ResponseWriter, r *http.Request) {
	if s == nil {
		http.Error(w, "bot runtime unavailable", http.StatusServiceUnavailable)
		return
	}
	cfg, err := s.loadRawBotSettings(r.Context())
	if err != nil {
		http.Error(w, "settings unavailable", http.StatusServiceUnavailable)
		return
	}
	expected := strings.TrimSpace(anyToString(cfg["webhook_token"]))
	if expected == "" {
		http.Error(w, "webhook token not configured", http.StatusServiceUnavailable)
		return
	}
	provided := strings.TrimSpace(r.Header.Get("X-Telegram-Bot-Api-Secret-Token"))
	if provided == "" {
		provided = strings.TrimSpace(r.Header.Get("X-Webhook-Token"))
	}
	if provided == "" {
		provided = strings.TrimSpace(r.URL.Query().Get("token"))
	}
	if subtle.ConstantTimeCompare([]byte(provided), []byte(expected)) != 1 {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if r.Body == nil {
		http.Error(w, "empty body", http.StatusBadRequest)
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		http.Error(w, "read body failed", http.StatusBadRequest)
		return
	}
	var update telegram.Update
	if err := json.Unmarshal(raw, &update); err != nil {
		http.Error(w, "invalid update", http.StatusBadRequest)
		return
	}
	token := strings.TrimSpace(anyToString(cfg["tg_bot_token"]))
	if token == "" {
		http.Error(w, "bot token not configured", http.StatusServiceUnavailable)
		return
	}
	api, err := s.newBotTelegramAPI(token)
	if err != nil {
		http.Error(w, "telegram client unavailable", http.StatusServiceUnavailable)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	unlock := s.lockBotUser(botUpdateLockKey(update))
	defer unlock()
	s.processBotUpdate(ctx, api, cfg, update)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// syncBotTGUsernames refreshes tg_username/tg_display_name from Telegram getChat.
func (s *Service) syncBotTGUsernames(ctx context.Context) (updated, skipped, failed int, err error) {
	cfg, err := s.loadRawBotSettings(ctx)
	if err != nil {
		return 0, 0, 0, err
	}
	token := strings.TrimSpace(anyToString(cfg["tg_bot_token"]))
	if token == "" {
		return 0, 0, 0, fmt.Errorf("Telegram Bot Token 尚未配置")
	}
	api, err := s.newBotTelegramAPI(token)
	if err != nil {
		return 0, 0, 0, err
	}
	bindings, err := s.botAllBindings(ctx)
	if err != nil {
		return 0, 0, 0, err
	}
	for _, b := range bindings {
		chat, cErr := api.GetChat(ctx, b.TGUserID)
		if cErr != nil || chat == nil {
			failed++
			continue
		}
		username := strings.TrimSpace(chat.Username)
		display := strings.TrimSpace(chat.Title)
		if display == "" {
			display = strings.TrimSpace(chat.Username)
		}
		if username == strings.TrimSpace(b.TGUsername) && (display == "" || display == strings.TrimSpace(b.TGDisplayName)) {
			skipped++
			continue
		}
		if display == "" {
			display = b.TGDisplayName
		}
		if s.store.hasSQL() {
			s.store.writeMu.Lock()
			_, uErr := s.store.writer.ExecContext(ctx, `UPDATE tg_user_bindings SET tg_username = ?, tg_display_name = ? WHERE tg_user_id = ?`, username, display, b.TGUserID)
			s.store.writeMu.Unlock()
			if uErr != nil {
				failed++
				continue
			}
		}
		updated++
	}
	return updated, skipped, failed, nil
}

// sendBotOpenRegNotify sends the open/closed registration announcement.
func (s *Service) sendBotOpenRegNotify(ctx context.Context, cfg map[string]any, isOpen bool) (sent int, targets int, err error) {
	token := strings.TrimSpace(anyToString(cfg["tg_bot_token"]))
	if token == "" {
		return 0, 0, fmt.Errorf("Telegram Bot Token 尚未配置")
	}
	var targetList []string
	for _, id := range splitCSVTrimmed(anyToString(cfg["tg_chat_id"])) {
		targetList = append(targetList, id)
	}
	if anyToBool(cfg["user_bot_open_reg_notify_group"], false) {
		for _, id := range splitBotList(anyToString(cfg["user_bot_allowed_groups"])) {
			targetList = append(targetList, id)
		}
	}
	targetList = normalizeStringSlice(targetList)
	targets = len(targetList)
	if targets == 0 {
		return 0, 0, fmt.Errorf("未配置通知目标 Chat ID")
	}
	text := "🔓 <b>开放注册已开启</b>\n\n现在可以通过机器人 /register 注册新账号。"
	if !isOpen {
		text = "🔒 <b>开放注册已关闭</b>\n\n机器人 /register 注册入口已关闭。"
	}
	if s.tgSender != nil {
		for _, target := range targetList {
			if sendErr := s.tgSender(ctx, token, target, text); sendErr == nil {
				sent++
			} else {
				err = sendErr
			}
		}
		return sent, targets, err
	}
	api, cErr := s.newBotTelegramAPI(token)
	if cErr != nil {
		return 0, targets, cErr
	}
	for _, target := range targetList {
		if _, sendErr := s.botSend(ctx, api, target, text, nil); sendErr == nil {
			sent++
		} else {
			err = sendErr
		}
	}
	return sent, targets, err
}

func escapeBotHTML(raw string) string { return html.EscapeString(raw) }
