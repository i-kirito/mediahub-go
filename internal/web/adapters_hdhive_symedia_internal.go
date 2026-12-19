package web

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"mediahub-go/internal/domain/plugins"
	"mediahub-go/internal/platform/logx"
)

const (
	symediaLoginPath   = "/api/v1/login/access-token"
	symediaStatusPath  = "/api/v1/plugin/hdhive/status"
	symediaHistoryPath = "/api/v1/plugin/hdhive/checkin/history"
	symediaCheckinPath = "/api/v1/plugin/hdhive/checkin/run"
)

var (
	errSymediaLogin              = errors.New("Symedia 内部登录未成功，请检查 Symedia 账密及登录设置")
	errSymediaCheckinUnavailable = errors.New("Symedia Open API 暂不支持影巢签到，请在 Symedia 内完成签到")
	symediaPointsPattern         = regexp.MustCompile(`(?:获得|奖励|\+)\s*([0-9]+)\s*积分`)
	symediaShanghai              = func() *time.Location {
		loc, err := time.LoadLocation("Asia/Shanghai")
		if err != nil {
			return time.FixedZone("Asia/Shanghai", 8*60*60)
		}
		return loc
	}()
)

type symediaLoginKey struct {
	baseURL, username string
	passwordHash      [sha256.Size]byte
}

type symediaJWT struct {
	value string
}

func (cfg SymediaHDHiveConfig) loginKey() symediaLoginKey {
	if cfg.BaseURL == "" || cfg.Username == "" || cfg.Password == "" {
		return symediaLoginKey{}
	}
	return symediaLoginKey{cfg.BaseURL, cfg.Username, sha256.Sum256([]byte(cfg.Password))}
}

func (a *SymediaHDHiveAdapter) internalToken(ctx context.Context, cfg SymediaHDHiveConfig, client *http.Client) (*symediaJWT, error) {
	key := cfg.loginKey()
	a.loginMu.Lock()
	defer a.loginMu.Unlock()
	a.authMu.Lock()
	token, current := a.jwt, key == a.loginKey && cfg.loginGeneration == a.loginGeneration
	a.authMu.Unlock()
	if key == (symediaLoginKey{}) || !current {
		return nil, errSymediaLogin
	}
	if token != nil {
		return token, nil
	}

	form := url.Values{"username": {cfg.Username}, "password": {cfg.Password}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, cfg.BaseURL+symediaLoginPath, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, errSymediaLogin
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := client.Do(req)
	if err != nil {
		return nil, errSymediaLogin
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, errSymediaLogin
	}
	var reply struct {
		AccessToken string `json:"access_token"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&reply); err != nil || strings.TrimSpace(reply.AccessToken) == "" {
		return nil, errSymediaLogin
	}
	a.authMu.Lock()
	defer a.authMu.Unlock()
	if cfg.loginGeneration != a.loginGeneration {
		return nil, errSymediaLogin
	}
	a.jwt = &symediaJWT{value: reply.AccessToken}
	return a.jwt, nil
}

func (a *SymediaHDHiveAdapter) internalJSON(ctx context.Context, cfg SymediaHDHiveConfig, method, path string, out any) (string, error) {
	client := a.httpClient(cfg)
	for attempt := 0; attempt < 2; attempt++ {
		token, err := a.internalToken(ctx, cfg, client)
		if err != nil {
			return "", err
		}
		status, err := symediaInternalRequest(ctx, client, cfg.BaseURL+path, method, token.value, out)
		if status != http.StatusUnauthorized {
			return token.value, err
		}
		a.authMu.Lock()
		// Another caller may have replaced this token while the request was in flight.
		if a.jwt == token {
			a.jwt = nil
		}
		a.authMu.Unlock()
	}
	return "", errSymediaLogin
}

func symediaInternalRequest(ctx context.Context, client *http.Client, endpoint, method, jwt string, out any) (int, error) {
	req, err := http.NewRequestWithContext(ctx, method, endpoint, nil)
	if err != nil {
		return 0, errors.New("Symedia 内部请求地址无效")
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+jwt)
	resp, err := client.Do(req)
	if err != nil {
		return 0, errors.New("Symedia 内部接口请求失败")
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return resp.StatusCode, fmt.Errorf("Symedia 内部接口返回 HTTP %d", resp.StatusCode)
	}
	decoder := json.NewDecoder(io.LimitReader(resp.Body, 4<<20))
	decoder.UseNumber()
	if err := decoder.Decode(out); err != nil {
		return resp.StatusCode, errors.New("Symedia 内部接口返回了无效数据")
	}
	return resp.StatusCode, nil
}

func (a *SymediaHDHiveAdapter) AccountInfo(ctx context.Context) (map[string]any, error) {
	info, _, err := a.AccountInfoWithCheckinHistory(ctx)
	return info, err
}

func (a *SymediaHDHiveAdapter) AccountInfoWithCheckinHistory(ctx context.Context) (map[string]any, []plugins.HDHiveCheckinRecord, error) {
	cfg := a.load(ctx)
	info, openErr := a.openAccountInfo(ctx, cfg)
	if cfg.loginKey() == (symediaLoginKey{}) {
		return info, nil, openErr
	}
	if info != nil {
		info["symedia_internal_enabled"] = true
	}
	var status map[string]any
	_, statusErr := a.internalJSON(ctx, cfg, http.MethodGet, symediaStatusPath, &status)
	if errors.Is(statusErr, errSymediaLogin) {
		if info != nil {
			info["symedia_internal_warning"] = errSymediaLogin.Error()
		}
		return info, nil, openErr
	}
	if info != nil && statusErr == nil {
		symediaMergeAccountStatus(info, symediaData(status))
	}
	history, historyErr := a.readCheckinHistory(ctx, cfg)
	if info != nil {
		info["symedia_checkin_available"] = statusErr == nil || historyErr == nil
		switch {
		case errors.Is(historyErr, errSymediaLogin):
			info["symedia_checkin_available"] = false
			info["symedia_internal_warning"] = errSymediaLogin.Error()
		case statusErr != nil:
			info["symedia_internal_warning"] = "暂时无法同步 Symedia 影巢账号资料"
		}
		if historyErr == nil {
			symediaApplyCheckinStats(info, history, time.Now())
		}
	}
	return info, symediaCheckinRecords(history), openErr
}

func symediaMergeAccountStatus(info, status map[string]any) {
	var account map[string]any
	resourceID := symediaFirstString(status, "resource_account_id")
	accounts, _ := status["accounts"].([]any)
	for _, raw := range accounts {
		item, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if account == nil {
			account = item
		}
		if resourceID != "" && (resourceID == symediaFirstString(item, "id") || resourceID == symediaFirstString(item, "userid")) {
			account = item
			break
		}
	}
	if id := symediaFirstString(account, "id", "userid"); id != "" {
		info["id"] = id
	} else if resourceID != "" {
		info["id"] = resourceID
	} else if id := symediaFirstString(status, "userid", "local_userid"); id != "" {
		info["id"] = id
	}
	if id := symediaFirstString(account, "userid", "id"); id != "" {
		info["userid"] = id
	} else if id := symediaFirstString(info, "id"); id != "" {
		info["userid"] = id
	}
	if username := symediaFirstString(account, "username"); username != "" {
		info["username"] = username
	}
	if name := symediaFirstString(account, "nickname", "display_name", "username"); name != "" {
		info["nickname"] = name
	}
	if name := symediaFirstString(account, "display_name", "nickname", "username"); name != "" {
		info["display_name"] = name
	}
	copyHDHiveScalar(info, "refresh_expires_at", status, "refresh_expires_at")
	copyHDHiveScalar(info, "refresh_expires_at", account, "refresh_expires_at")
	copyHDHiveScalar(info, "signin_days_total", status, "signin_days_total")
	copyHDHiveScalar(info, "signin_days_total", account, "signin_days_total")
	copyHDHiveScalar(info, "checked_in_today", status, "checked_in_today")
	copyHDHiveScalar(info, "checked_in_today", account, "checked_in_today")
}

type symediaCheckinEntry struct {
	record  plugins.HDHiveCheckinRecord
	at      time.Time
	success bool
}

func (a *SymediaHDHiveAdapter) CheckinHistory(ctx context.Context) ([]plugins.HDHiveCheckinRecord, error) {
	cfg := a.load(ctx)
	if cfg.loginKey() == (symediaLoginKey{}) {
		return nil, nil
	}
	history, err := a.readCheckinHistory(ctx, cfg)
	if err != nil {
		return nil, err
	}
	return symediaCheckinRecords(history), nil
}

func (a *SymediaHDHiveAdapter) readCheckinHistory(ctx context.Context, cfg SymediaHDHiveConfig) ([]symediaCheckinEntry, error) {
	var payload any
	jwt, err := a.internalJSON(ctx, cfg, http.MethodGet, symediaHistoryPath, &payload)
	if err != nil {
		return nil, err
	}
	if envelope, ok := payload.(map[string]any); ok {
		payload = envelope["data"]
		if data, nested := payload.(map[string]any); nested {
			payload = data["history"]
		}
		if payload == nil {
			payload = envelope["history"]
		}
	}
	rows, ok := payload.([]any)
	if !ok {
		return nil, errors.New("Symedia 签到历史格式无效")
	}
	entries := make([]symediaCheckinEntry, 0, len(rows))
	for _, raw := range rows {
		row, ok := raw.(map[string]any)
		if !ok {
			return nil, errors.New("Symedia 签到历史格式无效")
		}
		createdAt := symediaFirstString(row, "time")
		at, err := time.Parse(time.RFC3339, createdAt)
		if err != nil {
			return nil, errors.New("Symedia 签到历史格式无效")
		}
		id, _ := strconv.ParseInt(symediaFirstString(row, "id"), 10, 64)
		status, success := symediaCheckinStatus(row)
		mode := "normal"
		if symediaFirstBool(row, "is_gambler") {
			mode = "gambler"
		}
		source := symediaSafeMessage(symediaFirstString(row, "source"), cfg, jwt)
		if source == "" {
			source = "Symedia"
		}
		trigger := ""
		if source == "manual" || source == "auto" {
			trigger = source
		}
		message := symediaSafeMessage(symediaFirstString(row, "message"), cfg, jwt)
		points := symediaEarnedPoints(message)
		entries = append(entries, symediaCheckinEntry{record: plugins.HDHiveCheckinRecord{
			ID: id, AccountID: symediaFirstString(row, "account_id"),
			AccountName: symediaSafeMessage(symediaFirstString(row, "account_name"), cfg, jwt),
			Source:      source, TriggerType: trigger, CreatedAt: createdAt,
			CheckinDate: at.In(symediaShanghai).Format(time.DateOnly), Mode: mode, Status: status,
			Message: message, PointsEarned: points, PointsDelta: points,
		}, at: at, success: success})
	}
	slices.SortStableFunc(entries, func(a, b symediaCheckinEntry) int { return b.at.Compare(a.at) })
	return entries, nil
}

func symediaCheckinRecords(history []symediaCheckinEntry) []plugins.HDHiveCheckinRecord {
	if history == nil {
		return nil
	}
	records := make([]plugins.HDHiveCheckinRecord, len(history))
	for i, entry := range history {
		records[i] = entry.record
	}
	return records
}

func symediaCheckinStatus(row map[string]any) (string, bool) {
	status := strings.ToLower(symediaFirstString(row, "status"))
	if status == "" {
		if symediaFirstBool(row, "success") {
			return "success", true
		}
		return "failed", false
	}
	switch status {
	case "success", "already", "already_checked", "ok":
		return status, true
	default:
		return status, false
	}
}

func symediaApplyCheckinStats(info map[string]any, history []symediaCheckinEntry, now time.Time) {
	today := now.In(symediaShanghai).Format(time.DateOnly)
	id := symediaFirstString(info, "id")
	userID := symediaFirstString(info, "userid", "user_id")
	days := make(map[string]struct{})
	for _, entry := range history {
		record := entry.record
		if !entry.success {
			continue
		}
		if record.AccountID != "" && (id != "" || userID != "") && record.AccountID != id && record.AccountID != userID {
			continue
		}
		days[record.CheckinDate] = struct{}{}
	}
	_, info["checked_in_today"] = days[today]
	if info["signin_days_total"] == nil {
		info["signin_days_total"] = len(days)
	}
}

func (a *SymediaHDHiveAdapter) Checkin(ctx context.Context, accountID, _ string) (*plugins.HDHiveCheckinOutcome, error) {
	cfg := a.load(ctx)
	if cfg.loginKey() == (symediaLoginKey{}) {
		return nil, errSymediaCheckinUnavailable
	}
	path := symediaCheckinPath
	switch accountID = strings.TrimSpace(accountID); accountID {
	case "", "primary":
		// The panel and scheduler use "primary" as a local default-account sentinel.
	case ".", "..":
		return nil, fmt.Errorf("%w: 影巢账号 ID 无效", plugins.ErrInvalidArgument)
	default:
		path += "/" + url.PathEscape(accountID)
	}
	var reply struct {
		Success bool   `json:"success"`
		Message string `json:"message"`
	}
	jwt, err := a.internalJSON(ctx, cfg, http.MethodPost, path, &reply)
	if err != nil {
		return nil, err
	}
	message := symediaSafeMessage(reply.Message, cfg, jwt)
	if !reply.Success {
		if message == "" {
			message = "Symedia 未确认影巢签到成功"
		}
		return nil, errors.New(message)
	}
	return &plugins.HDHiveCheckinOutcome{
		Success: true, Message: message, PointsEarned: symediaEarnedPoints(message),
	}, nil
}

func symediaSafeMessage(message string, cfg SymediaHDHiveConfig, jwt string) string {
	for _, value := range []string{jwt, cfg.Password, cfg.APIKey} {
		if value != "" {
			message = strings.ReplaceAll(message, value, logx.RedactedValue)
		}
	}
	return logx.RedactInlineSecrets(message)
}

func symediaEarnedPoints(message string) int {
	match := symediaPointsPattern.FindStringSubmatch(message)
	if len(match) == 0 {
		return 0
	}
	points, err := strconv.Atoi(match[1])
	if err != nil {
		return 0
	}
	return points
}
