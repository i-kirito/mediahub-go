package web

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"mediahub-go/internal/domain/plugins"
	"mediahub-go/internal/domain/resources"
	"mediahub-go/internal/gateway/cloud115"
	"mediahub-go/internal/gateway/telegram"
	"mediahub-go/internal/platform/throttle"
)

// tgShareURLRe keeps only real cloud-drive/BT share links; channel posts often
// also link to preview bots (t.me/tpbox_bot) or posters, which must not be
// treated as transferable resources.
var tgShareURLRe = regexp.MustCompile(`(?i)^(?:https?://(?:www\.)?(?:115\.com|115cdn\.com|anxia\.com|pan\.quark\.cn)/s/|ed2k://|magnet:\?)`)
var tgSampleName = regexp.MustCompile(`(?i)\b(?:sample|trailer|pv)[0-9]*\b|预告|花絮|片花`)

// TGChannelAdapter feeds tg_channel_monitor with public Telegram channel posts
// scraped from the t.me web preview. The plugin used to be wired without any
// Telegram client, so every scan short-circuited to "0 messages"; this adapter
// makes the monitoring loop functional without requiring an MTProto session.
type TGChannelAdapter struct {
	fetcher      *telegram.ChannelFetcher
	mu           sync.Mutex
	proxyFetcher *telegram.ChannelFetcher
}

// TransferVerifiedTGShare checks the actual file names before saving a single
// matching episode. A channel caption cannot authorize receiving a whole share.
func (a *Cloud115PluginAdapter) TransferVerifiedTGShare(ctx context.Context, release resources.TGRelease, target plugins.TGTransferTarget) (string, error) {
	if !a.Configured() || a.dryRun || a.client.DryRun() || ctx.Err() != nil {
		return "", resources.ErrTransferNotStarted
	}
	_, code, passcode := cloud115.ParsePublicShareURL(release.ShareURL)
	if code == "" {
		return "", errors.Join(resources.ErrTransferNotStarted, resources.TGShareInvalid)
	}
	lookupCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	fileID, err := a.tgShareEpisodeFile(lookupCtx, release, code, passcode)
	cancel()
	if err != nil {
		return "", errors.Join(resources.ErrTransferNotStarted, err)
	}
	if ctx.Err() != nil {
		return "", resources.ErrTransferNotStarted
	}
	if fileID == "" {
		return "", errors.Join(resources.ErrTransferNotStarted, resources.NoMatch)
	}
	return a.receiveTGShare(ctx, cloud115.TransferShareRequest{
		ShareCode: code, ReceiveCode: passcode, FileIDs: []string{fileID},
	}, target)
}

// TransferTGWholeShare handles an admitted movie or season-pack import.
func (a *Cloud115PluginAdapter) TransferTGWholeShare(ctx context.Context, shareURL string, target plugins.TGTransferTarget) (string, error) {
	if !a.Configured() || a.dryRun || a.client.DryRun() || ctx.Err() != nil {
		return "", resources.ErrTransferNotStarted
	}
	_, code, passcode := cloud115.ParsePublicShareURL(shareURL)
	if code == "" {
		return "", errors.Join(resources.ErrTransferNotStarted, resources.TGShareInvalid)
	}
	lookupCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	snapshot, err := a.tgShareSnapshot(lookupCtx, cloud115.ShareSnapRequest{
		ShareCode: code, ReceiveCode: passcode, CID: "0", Limit: 1,
	})
	cancel()
	if err != nil {
		return "", errors.Join(resources.ErrTransferNotStarted, err)
	}
	if len(snapshot.Items) == 0 {
		return "", errors.Join(resources.ErrTransferNotStarted, resources.NoMatch)
	}
	return a.receiveTGShare(ctx, cloud115.TransferShareRequest{ShareCode: code, ReceiveCode: passcode}, target)
}

func (a *Cloud115PluginAdapter) receiveTGShare(ctx context.Context, req cloud115.TransferShareRequest, target plugins.TGTransferTarget) (string, error) {
	if ctx.Err() != nil || target == nil {
		return "", resources.ErrTransferNotStarted
	}
	if a.client.ThrottleStats().State == throttle.StateCircuitOpen {
		return "", errors.Join(resources.ErrTransferNotStarted, resources.RateLimited)
	}
	req.TargetCID = strings.TrimSpace(target(ctx))
	if a.client.ThrottleStats().State == throttle.StateCircuitOpen {
		return "", errors.Join(resources.ErrTransferNotStarted, resources.RateLimited)
	}
	if ctx.Err() != nil || req.TargetCID == "" || req.TargetCID == "0" {
		return "", resources.ErrTransferNotStarted
	}
	result, err := a.client.TransferShare(ctx, req)
	if errors.Is(err, cloud115.ErrShareReceiveNotStarted) {
		return "", errors.Join(resources.ErrTransferNotStarted, resources.RateLimited)
	}
	if err != nil {
		return "", err
	}
	if result == nil || !result.OK || !result.Confirmed || result.DryRun {
		return "", errors.New("TG 115 transfer receipt unconfirmed")
	}
	return req.TargetCID, nil
}

func (a *Cloud115PluginAdapter) tgShareSnapshot(ctx context.Context, req cloud115.ShareSnapRequest) (*cloud115.ShareSnapResult, error) {
	if a.client.ThrottleStats().State == throttle.StateCircuitOpen {
		return nil, resources.RateLimited
	}
	if err := a.tgSnapshotThrottle.Acquire(ctx); err != nil {
		return nil, resources.Failed
	}
	snapshot, err := a.client.GetShareSnap(ctx, req)
	if err != nil || snapshot == nil {
		return nil, classifyTGShareSnapshot(err)
	}
	return snapshot, nil
}

func (a *Cloud115PluginAdapter) tgShareEpisodeFile(ctx context.Context, release resources.TGRelease, code, passcode string) (string, error) {
	const pageSize = 100
	type page struct {
		cid           string
		offset, depth int
	}
	queue := []page{{cid: "0"}}
	seen := map[string]bool{"0": true}
	var best cloud115.ShareSnapItem
	var tied bool
	for requests := 0; requests < 8 && len(queue) != 0 && ctx.Err() == nil; requests++ {
		next := queue[0]
		queue = queue[1:]
		result, err := a.tgShareSnapshot(ctx, cloud115.ShareSnapRequest{
			ShareCode: code, ReceiveCode: passcode, CID: next.cid, Offset: next.offset, Limit: pageSize,
		})
		if err != nil {
			return "", err
		}
		for _, item := range result.Items {
			if tgSampleName.MatchString(strings.ReplaceAll(item.Name, "_", " ")) {
				continue
			}
			if item.IsDir {
				if next.depth < 2 && item.CID != "" && !seen[item.CID] {
					seen[item.CID] = true
					queue = append(queue, page{cid: item.CID, depth: next.depth + 1})
				}
				continue
			}
			if item.FileID != "" && strings.Trim(item.FileID, "0123456789") == "" && release.MatchesVideo(item.Name) {
				switch {
				case best.FileID == "" || item.Size > best.Size:
					best, tied = item, false
				case item.Size == best.Size && item.FileID != best.FileID:
					tied = true
				}
			}
		}
		if len(result.Items) == pageSize && next.offset+pageSize < result.Count {
			queue = append(queue, page{cid: next.cid, offset: next.offset + pageSize, depth: next.depth})
		}
	}
	if ctx.Err() != nil || len(queue) != 0 {
		return "", resources.Failed
	}
	if tied {
		return "", nil
	}
	return best.FileID, nil
}

func classifyTGShareSnapshot(err error) resources.Code {
	if errors.Is(err, throttle.ErrRateLimited) {
		return resources.RateLimited
	}
	var apiErr *cloud115.APIError
	if !errors.As(err, &apiErr) || apiErr.Path != "/share/snap" {
		return resources.Failed
	}
	if apiErr.StatusCode == http.StatusNotFound || apiErr.StatusCode == http.StatusGone {
		return resources.TGShareInvalid
	}
	msg := strings.ToLower(apiErr.Message)
	for _, marker := range []string{"密码错误", "提取码错误", "提取码不正确", "访问码错误", "分享失效", "分享已失效", "分享不存在",
		"分享已取消", "分享已被取消", "取消分享", "分享已过期", "请输入访问码", "请输入提取码",
		"invalid password", "incorrect password", "invalid receive code", "share not found", "share expired", "share cancelled"} {
		if strings.Contains(msg, marker) {
			return resources.TGShareInvalid
		}
	}
	return resources.Failed
}

// NewTGChannelAdapter builds the adapter. proxyURL is the global Telegram proxy
// (http/https/socks5); an invalid proxy falls back to an unconfigured adapter
// instead of breaking startup.
func NewTGChannelAdapter(proxyURL string) *TGChannelAdapter {
	fetcher, err := telegram.NewChannelFetcher(proxyURL)
	if err != nil || fetcher == nil {
		return &TGChannelAdapter{}
	}
	return &TGChannelAdapter{fetcher: fetcher}
}

// Configured reports whether channel previews can be fetched.
func (a *TGChannelAdapter) Configured() bool {
	return a != nil
}

// FetchChannelMessages returns posts newer than sinceMessageID, oldest first.
func (a *TGChannelAdapter) FetchChannelMessages(ctx context.Context, channel plugins.TGChannelConfig, sinceMessageID int64, limit int) ([]plugins.TGChannelMessage, error) {
	if !a.Configured() {
		return nil, nil
	}
	fetcher := a.fetcher
	if channel.Proxy != "" {
		a.mu.Lock()
		if a.proxyFetcher == nil || a.proxyFetcher.ProxyURL() != channel.Proxy {
			var err error
			a.proxyFetcher, err = telegram.NewChannelFetcher(channel.Proxy)
			if err != nil {
				a.mu.Unlock()
				return nil, err
			}
		}
		fetcher = a.proxyFetcher
		a.mu.Unlock()
	}
	if fetcher == nil {
		return nil, telegram.ErrInvalidProxyURL
	}
	target := telegram.NormalizeChannelName(channel.Name)
	if channel.URL != "" {
		target = telegram.NormalizeChannelName(channel.URL)
	}
	if target == "" {
		return nil, nil
	}
	raw, err := fetcher.Fetch(ctx, target, sinceMessageID, limit)
	if err != nil {
		return nil, err
	}
	out := make([]plugins.TGChannelMessage, len(raw))
	articles := make(map[string][]string)
	for i := len(raw) - 1; i >= 0; i-- {
		msg := raw[i]
		name := strings.TrimSpace(channel.Name)
		if name == "" {
			name = msg.Channel
		}
		shares := make([]string, 0, len(msg.URLs))
		var articleURL string
		has115 := false
		for _, u := range msg.URLs {
			u = strings.TrimSpace(u)
			if tgShareURLRe.MatchString(u) {
				shares = append(shares, u)
				has115 = has115 || resources.TG115ShareCode(u) != ""
				continue
			}
			if articleURL == "" && telegram.IsArticleURL(u) {
				articleURL = u
			}
		}
		if !has115 && articleURL != "" {
			resolved, seen := articles[articleURL]
			if !seen && len(articles) < 6 && ctx.Err() == nil {
				articleCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
				resolved, _ = fetcher.ResolveArticleShareLinks(articleCtx, articleURL)
				cancel()
				articles[articleURL] = resolved
			}
			shares = append(shares, resolved...)
		}
		out[i] = plugins.TGChannelMessage{
			Channel:   name,
			MessageID: msg.MessageID,
			Text:      msg.Text,
			ShareURLs: shares,
			PostedAt:  msg.PostedAt,
		}
	}
	return out, nil
}
