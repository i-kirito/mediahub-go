package web

import (
	"context"
	"errors"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"mediahub-go/internal/domain/plugins"
	"mediahub-go/internal/domain/resources"
	"mediahub-go/internal/gateway/cloud115"
	"mediahub-go/internal/gateway/telegram"
)

// tgShareURLRe keeps only real cloud-drive/BT share links; channel posts often
// also link to preview bots (t.me/tpbox_bot) or posters, which must not be
// treated as transferable resources.
var tgShareURLRe = regexp.MustCompile(`(?i)^(?:https?://(?:www\.)?(?:115\.com|115cdn\.com|anxia\.com|pan\.quark\.cn)/s/|ed2k://|magnet:\?)`)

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
func (a *Cloud115PluginAdapter) TransferVerifiedTGShare(ctx context.Context, release resources.TGRelease, cid string) error {
	code := resources.TG115ShareCode(release.ShareURL)
	if code == "" || !a.Configured() || a.dryRun || a.client.DryRun() {
		return resources.ErrTransferNotStarted
	}
	u, _ := url.Parse(release.ShareURL)
	query := u.Query()
	passcode := firstNonEmptyWeb(query.Get("password"), query.Get("pwd"), query.Get("receive_code"))
	lookupCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	fileID, err := a.tgShareEpisodeFile(lookupCtx, release, code, passcode)
	cancel()
	if err != nil || ctx.Err() != nil {
		return resources.ErrTransferNotStarted
	}
	if fileID == "" {
		return errors.Join(resources.ErrTransferNotStarted, resources.NoMatch)
	}
	result, err := a.client.TransferShare(ctx, cloud115.TransferShareRequest{
		ShareCode: code, ReceiveCode: passcode, TargetCID: cid, FileIDs: []string{fileID},
	})
	if err != nil {
		return err
	}
	if result == nil || !result.OK || !result.Confirmed || result.DryRun {
		return errors.New("TG 115 transfer receipt unconfirmed")
	}
	return nil
}

func (a *Cloud115PluginAdapter) tgShareEpisodeFile(ctx context.Context, release resources.TGRelease, code, passcode string) (string, error) {
	const pageSize = 100
	type page struct {
		cid           string
		offset, depth int
	}
	queue := []page{{cid: "0"}}
	seen := map[string]bool{"0": true}
	for requests := 0; requests < 8 && len(queue) != 0 && ctx.Err() == nil; requests++ {
		next := queue[0]
		queue = queue[1:]
		result, err := a.client.GetShareSnap(ctx, cloud115.ShareSnapRequest{
			ShareCode: code, ReceiveCode: passcode, CID: next.cid, Offset: next.offset, Limit: pageSize,
		})
		if err != nil || result == nil {
			return "", resources.Failed
		}
		for _, item := range result.Items {
			if item.IsDir {
				if next.depth < 2 && item.CID != "" && !seen[item.CID] {
					seen[item.CID] = true
					queue = append(queue, page{cid: item.CID, depth: next.depth + 1})
				}
				continue
			}
			if item.FileID != "" && strings.Trim(item.FileID, "0123456789") == "" && release.MatchesVideo(item.Name) {
				return item.FileID, nil
			}
		}
		if len(result.Items) == pageSize && next.offset+pageSize < result.Count {
			queue = append(queue, page{cid: next.cid, offset: next.offset + pageSize, depth: next.depth})
		}
	}
	if len(queue) != 0 {
		return "", resources.Failed
	}
	return "", nil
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
				articleCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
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
