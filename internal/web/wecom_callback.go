package web

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"mediahub-go/internal/domain/community"
	"mediahub-go/internal/domain/plugins"
	"mediahub-go/internal/gateway/cloud115"
	"mediahub-go/internal/gateway/wecom"
	"mediahub-go/internal/platform/logx"
	"mediahub-go/internal/platform/throttle"
)

const (
	wecomClockSkew     = 5 * time.Minute
	wecomReplayTTL     = 15 * time.Minute
	wecomMaxReplayKeys = 8192
)

type wecomCloud115 interface {
	Cloud115CallbackTarget(context.Context, bool) (string, string, error)
	TransferCloud115Link(context.Context, plugins.Cloud115TransferRequest) (map[string]any, error)
	TransferCloud115Offline(context.Context, plugins.Cloud115OfflineRequest) (map[string]any, error)
}

type wecomCallback struct {
	config func(context.Context) (community.WeComCallbackSettings, error)
	drive  wecomCloud115
	logger *logx.Logger
	dryRun bool
	slots  chan struct{}

	mu sync.Mutex
	// An entry without an expiry is a link transfer that is still in flight.
	replays   map[[sha256.Size]byte]time.Time
	appConfig community.WeComAppSettings
	app       *wecom.HTTPClient
}

func newWeComCallback(deps Dependencies) *wecomCallback {
	handler := &wecomCallback{
		logger:  deps.Logger,
		slots:   make(chan struct{}, 8),
		replays: make(map[[sha256.Size]byte]time.Time),
	}
	if deps.Config != nil {
		handler.dryRun = deps.Config.Stage3DryRun || deps.Config.Stage2DryRun || deps.Config.NotifyDryRun
	}
	if deps.Community != nil {
		handler.config = deps.Community.WeComCallbackConfig
	}
	if deps.Plugins != nil {
		handler.drive = deps.Plugins
	}
	return handler
}

func (h *wecomCallback) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if h.config == nil {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	query := r.URL.Query()
	stamp, err := strconv.ParseInt(query.Get("timestamp"), 10, 64)
	now := time.Now()
	if err != nil || stamp < now.Add(-wecomClockSkew).Unix() || stamp > now.Add(wecomClockSkew).Unix() {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	cfg, err := h.config(ctx)
	if err != nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	if !cfg.Enabled {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	codec, err := wecom.NewCallbackCodec(cfg.Token, cfg.AESKey, cfg.App.CorpID)
	if err != nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	signature, timestamp, nonce := query.Get("msg_signature"), query.Get("timestamp"), query.Get("nonce")
	switch r.Method {
	case http.MethodGet:
		plain, err := codec.Open(signature, timestamp, nonce, query.Get("echostr"))
		if err != nil {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(plain)
	case http.MethodPost:
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 64<<10))
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		msg, err := codec.OpenMessage(signature, timestamp, nonce, body)
		if err != nil || (cfg.App.AgentID != "" && msg.AgentID != "" && cfg.App.AgentID != msg.AgentID) {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if msg.Type != "text" {
			w.WriteHeader(http.StatusOK)
			return
		}
		if msg.ID == "" || len(msg.ID) > 64 || !wecom.ValidCallbackUserID(msg.FromUser) {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if h.dryRun {
			w.WriteHeader(http.StatusOK)
			return
		}
		key := "message\x00" + cfg.App.CorpID + "\x00" + cfg.App.AgentID + "\x00" + msg.ID
		claimed, busy := h.claim(key, now, true)
		if busy {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
		if claimed {
			go h.process(cfg, msg)
		}
	default:
		w.Header().Set("Allow", "GET, POST")
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

// claim reserves an expiring message and its worker, or an in-flight link.
func (h *wecomCallback) claim(value string, now time.Time, message bool) (claimed bool, busy bool) {
	key := sha256.Sum256([]byte(value))
	h.mu.Lock()
	defer h.mu.Unlock()
	for k, expires := range h.replays {
		if !expires.IsZero() && !now.Before(expires) {
			delete(h.replays, k)
		}
	}
	if _, present := h.replays[key]; present {
		return false, false
	}
	if len(h.replays) >= wecomMaxReplayKeys {
		return false, true
	}
	var expires time.Time
	if message {
		select {
		case h.slots <- struct{}{}:
		default:
			return false, true
		}
		expires = now.Add(wecomReplayTTL)
	}
	h.replays[key] = expires
	return true, false
}

func (h *wecomCallback) finishLink(value string, now time.Time, succeeded bool) {
	key := sha256.Sum256([]byte(value))
	h.mu.Lock()
	defer h.mu.Unlock()
	if succeeded {
		h.replays[key] = now.Add(wecomReplayTTL)
	} else {
		delete(h.replays, key)
	}
}

func wecomAdmin(allowlist, user string) (allowed bool, configured bool) {
	for _, id := range strings.Split(allowlist, ",") {
		id = strings.TrimSpace(id)
		if id != "" {
			configured = true
			if id == user {
				return true, true
			}
		}
	}
	return false, configured
}

func (h *wecomCallback) appClient(cfg community.WeComAppSettings) *wecom.HTTPClient {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.app == nil || h.appConfig != cfg {
		h.app, _ = wecom.NewClientWithConfig(wecom.Config{
			CorpID: cfg.CorpID, Secret: cfg.Secret, AgentID: cfg.AgentID, BaseURL: cfg.BaseURL,
		})
		h.appConfig = cfg
	}
	return h.app
}

func (h *wecomCallback) process(cfg community.WeComCallbackSettings, msg wecom.CallbackMessage) {
	defer func() {
		<-h.slots
		if recover() != nil && h.logger != nil {
			h.logger.Error("企业微信回调后台处理异常")
		}
	}()
	app := h.appClient(cfg.App)
	if !app.AppConfigured() {
		if h.logger != nil {
			h.logger.Warn("企微回调需要企业应用的 CorpID、Secret 和 AgentID")
		}
		return
	}

	allowed, configured := wecomAdmin(cfg.AdminUsers, msg.FromUser)
	if !configured {
		h.reply(app, msg.FromUser, "请在 MediaHub 通知中心配置企业微信管理员 UserID 白名单。")
		return
	}
	if !allowed {
		h.reply(app, msg.FromUser, "此账号未获授权执行 115 转存。")
		return
	}
	links := extractWeCom115Links(msg.Content)
	if len(links) == 0 {
		h.reply(app, msg.FromUser, "未找到 115 分享链接、磁力链接或 ed2k 链接。")
		return
	}
	if h.drive == nil {
		h.reply(app, msg.FromUser, "115 插件当前不可用。")
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	var report strings.Builder
	for i, link := range links {
		result := fmt.Sprintf("%d. %s", i+1, h.transfer(ctx, cfg.App.CorpID, link))
		if report.Len()+len(result)+1 > 1500 {
			h.reply(app, msg.FromUser, strings.TrimSpace(report.String()))
			report.Reset()
		}
		report.WriteString(result)
		report.WriteByte('\n')
	}
	h.reply(app, msg.FromUser, strings.TrimSpace(report.String()))
}

func (h *wecomCallback) reply(app wecom.Client, user, message string) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := app.SendAppMessage(ctx, wecom.AppMessageRequest{ToUser: user, Content: message}); err != nil && h.logger != nil {
		h.logger.Warn("企业微信回调结果推送失败")
	}
}

func (h *wecomCallback) transfer(ctx context.Context, corpID string, link wecom115Link) string {
	cid, name, err := h.drive.Cloud115CallbackTarget(ctx, link.offline)
	if err != nil {
		return wecom115Error(err)
	}
	target := fmt.Sprintf("目录 CID %s", cid)
	if name != "" {
		target = fmt.Sprintf("%s（CID %s）", name, cid)
	}
	if len([]rune(target)) > 80 {
		target = string([]rune(target)[:80]) + "…"
	}
	key := "link\x00" + corpID + "\x00" + cid + "\x00" + link.key
	claimed, busy := h.claim(key, time.Now(), false)
	if busy {
		return "暂未提交，回调去重容量已满 · " + target
	}
	if !claimed {
		return "跳过重复链接 · " + target
	}
	succeeded := false
	defer func() { h.finishLink(key, time.Now(), succeeded) }()

	linkCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var out map[string]any
	if link.offline {
		out, err = h.drive.TransferCloud115Offline(linkCtx, plugins.Cloud115OfflineRequest{URL: link.url, TargetCID: cid})
	} else {
		rebuild := false
		out, err = h.drive.TransferCloud115Link(cloud115.WithTransferSource(linkCtx, "wecom"), plugins.Cloud115TransferRequest{
			ShareURL: link.url, Passcode: link.passcode, TargetCID: cid, RebuildSTRM: &rebuild,
		})
	}
	if err != nil {
		return wecom115Error(err) + " · " + target
	}
	if out["dry_run"] == true {
		return "预演完成 · " + target
	}
	if link.offline {
		result, _ := out["result"].(map[string]any)
		if out["submitted"] == true && result["ok"] == true && result["dry_run"] != true {
			succeeded = true
			return "已提交离线下载 · " + target
		}
	} else if result, ok := out["result"].(*plugins.Cloud115TransferResult); out["transferred"] == true && ok && result != nil && result.Success {
		succeeded = true
		return "转存成功 · " + target
	}
	return "115 未确认结果，请核查目标目录 · " + target
}

func wecom115Error(err error) string {
	switch {
	case errors.Is(err, plugins.ErrPluginDisabled):
		return "115 插件未启用"
	case errors.Is(err, plugins.ErrDependencyNotConfigured), errors.Is(err, cloud115.ErrNotConfigured):
		return "115 客户端尚未配置"
	case errors.Is(err, plugins.ErrInvalidArgument):
		return strings.TrimSpace(strings.TrimPrefix(err.Error(), plugins.ErrInvalidArgument.Error()+":"))
	case errors.Is(err, cloud115.ErrInvalidArgument):
		return "115 链接或目录参数无效"
	case errors.Is(err, throttle.ErrRateLimited):
		return "115 请求受限，请检查插件状态"
	default:
		var upstream *cloud115.APIError
		if errors.As(err, &upstream) && upstream.ErrNo != 0 {
			return fmt.Sprintf("115 拒绝请求（错误码 %d）", upstream.ErrNo)
		}
		return "115 请求未获确认，请核查插件日志和目标目录"
	}
}
