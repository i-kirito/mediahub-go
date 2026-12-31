package resourcehub

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"time"

	"golang.org/x/net/html"

	"mediahub-go/internal/gateway/hhkan"
)

// providerRuntime holds shared execution options injected by Service into provider adapters.
type providerRuntime struct {
	allowPrivate     bool
	baseHTTPClient   *http.Client
	globalProxyURL   string
	powMinDuration   time.Duration
	onTokenRefreshed func(providerKey, newToken string)
	loadHHKanMagnet  func(ctx context.Context, magnetID string) (hhkan.MagnetResult, bool)
	saveHHKanMagnet  func(ctx context.Context, magnetID string, res hhkan.MagnetResult)
}

func (rt providerRuntime) effectiveProxy(cfg ProviderConfig) string {
	if p := strings.TrimSpace(cfg.ProxyURL); p != "" {
		return p
	}
	return strings.TrimSpace(rt.globalProxyURL)
}

func (rt providerRuntime) buildClient(cfg ProviderConfig, allowed []*url.URL, timeout time.Duration, useJar bool) (*http.Client, error) {
	return buildSafeHTTPClient(httpClientOptions{
		Timeout:        timeout,
		ProxyURL:       rt.effectiveProxy(cfg),
		AllowedURLs:    allowed,
		AllowPrivate:   rt.allowPrivate,
		UseCookieJar:   useJar,
		BaseHTTPClient: rt.baseHTTPClient,
	})
}

func parseHTML(body string) *html.Node {
	doc, err := html.Parse(strings.NewReader(body))
	if err != nil {
		return nil
	}
	return doc
}

func getAttr(n *html.Node, key string) string {
	if n == nil {
		return ""
	}
	for _, a := range n.Attr {
		if strings.EqualFold(a.Key, key) {
			return a.Val
		}
	}
	return ""
}

func hasClass(n *html.Node, className string) bool {
	if n == nil || className == "" {
		return false
	}
	cls := getAttr(n, "class")
	if cls == "" {
		return false
	}
	for _, tok := range strings.Fields(cls) {
		if tok == className {
			return true
		}
	}
	return false
}

func nodeText(n *html.Node) string {
	if n == nil {
		return ""
	}
	var b strings.Builder
	var walk func(*html.Node)
	walk = func(cur *html.Node) {
		if cur.Type == html.TextNode {
			b.WriteString(cur.Data)
		}
		for c := cur.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(n)
	return strings.TrimSpace(strings.Join(strings.Fields(b.String()), " "))
}

func findNodes(root *html.Node, match func(*html.Node) bool) []*html.Node {
	if root == nil {
		return nil
	}
	var out []*html.Node
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if match(n) {
			out = append(out, n)
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(root)
	return out
}

func findFirstNode(root *html.Node, match func(*html.Node) bool) *html.Node {
	if root == nil {
		return nil
	}
	var found *html.Node
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if found != nil {
			return
		}
		if match(n) {
			found = n
			return
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(root)
	return found
}

func directChildrenByTag(n *html.Node, tag string) []*html.Node {
	if n == nil {
		return nil
	}
	var out []*html.Node
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == html.ElementNode && strings.EqualFold(c.Data, tag) {
			out = append(out, c)
		}
	}
	return out
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if t := strings.TrimSpace(v); t != "" {
			return t
		}
	}
	return ""
}
