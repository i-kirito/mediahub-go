package web

import (
	"context"
	"regexp"
	"strings"
	"time"

	"mediahub-go/internal/domain/plugins"
	"mediahub-go/internal/gateway/telegram"
)

// tgShareURLRe keeps only real cloud-drive/BT share links; channel posts often
// also link to preview bots (t.me/tpbox_bot) or posters, which must not be
// treated as transferable resources.
var tgShareURLRe = regexp.MustCompile(`(?i)^(?:https?://(?:115\.com|115cdn\.com|anxia\.com|pan\.quark\.cn)/s/|ed2k://|magnet:\?)`)

// tgArticleURLRe matches resource article hosts that hold the real share links.
var tgArticleURLRe = regexp.MustCompile(`(?i)^https?://(?:telegra\.ph|telegram\.space|www\.telegra\.ph)/`)

// TGChannelAdapter feeds tg_channel_monitor with public Telegram channel posts
// scraped from the t.me web preview. The plugin used to be wired without any
// Telegram client, so every scan short-circuited to "0 messages"; this adapter
// makes the monitoring loop functional without requiring an MTProto session.
type TGChannelAdapter struct {
	fetcher *telegram.ChannelFetcher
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
	return a != nil && a.fetcher != nil && a.fetcher.Configured()
}

// FetchChannelMessages returns posts newer than sinceMessageID, oldest first.
func (a *TGChannelAdapter) FetchChannelMessages(ctx context.Context, channel plugins.TGChannelConfig, sinceMessageID int64, limit int) ([]plugins.TGChannelMessage, error) {
	if !a.Configured() {
		return nil, nil
	}
	target := strings.TrimSpace(channel.Name)
	if target == "" {
		target = strings.TrimSpace(channel.URL)
	}
	if target == "" {
		return nil, nil
	}
	raw, err := a.fetcher.Fetch(ctx, target, sinceMessageID, limit)
	if err != nil {
		return nil, err
	}
	out := make([]plugins.TGChannelMessage, 0, len(raw))
	for _, msg := range raw {
		name := strings.TrimSpace(channel.Name)
		if name == "" {
			name = msg.Channel
		}
		shares := make([]string, 0, len(msg.URLs))
		var articleURL string
		for _, u := range msg.URLs {
			u = strings.TrimSpace(u)
			if tgShareURLRe.MatchString(u) {
				shares = append(shares, u)
				continue
			}
			if articleURL == "" && tgArticleURLRe.MatchString(u) {
				articleURL = u
			}
		}
		if len(shares) == 0 && articleURL != "" {
			// Channel posts sometimes only link to a resource article page; keep a
			// tight timeout so slow telegraph hosts never starve other channels.
			articleCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
			resolved, rErr := a.fetcher.ResolveArticleShareLinks(articleCtx, articleURL)
			cancel()
			if rErr == nil {
				shares = append(shares, resolved...)
			}
		}
		out = append(out, plugins.TGChannelMessage{
			Channel:   name,
			MessageID: msg.MessageID,
			Text:      msg.Text,
			ShareURLs: shares,
			PostedAt:  msg.PostedAt,
		})
	}
	return out, nil
}
