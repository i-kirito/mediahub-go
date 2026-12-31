package resourcehub

import (
	"context"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
)

const (
	whitelistExpandTimeout     = 3500 * time.Millisecond
	whitelistExpandMaxDepth    = 2
	whitelistExpandConcurrency = 4
	maxExpandedPages           = 20
)

var (
	link115HTTPRe = regexp.MustCompile(`https?://(?:www\.)?115(?:cdn)?\.com/s/[A-Za-z0-9]+[^\s"'<>]*`)
	link115AppRe  = regexp.MustCompile(`115://[^\s"'<>]+`)
	linkMagnetRe  = regexp.MustCompile(`magnet:\?xt=urn:[A-Za-z0-9]+:[A-Za-z0-9]{32,64}[^\s"'<>]*`)
	linkED2KRe    = regexp.MustCompile(`ed2k://\|file\|[^<>"\r\n]+?\|\d+\|[A-Fa-f0-9]{32}\|/?`)
	genericHTTPRe = regexp.MustCompile(`https?://[^\s"'<>]+`)

	// Strict external page expansion whitelist — ONLY these 3 Telegraph-compatible hosts are allowed.
	whitelistExpandHosts = map[string]struct{}{
		"telegra.ph": {},
		"graph.org":  {},
		"tgraph.xyz": {},
	}
)

// ExtractedLink is one normalized resource link extracted from text or HTML.
type ExtractedLink struct {
	Kind         string `json:"kind"` // 115 | 115_app | magnet | ed2k
	URL          string `json:"url"`
	ShareCode    string `json:"share_code,omitempty"`
	Passcode     string `json:"passcode,omitempty"`
	ExpandedFrom string `json:"expanded_from,omitempty"`
}

// ClassifyLinkType categorizes a URL and reports whether it is transferable to MediaHub's 115 pipeline.
func ClassifyLinkType(raw string) (string, bool) {
	return classifyLinkType(raw)
}

// classifyLinkType categorizes a URL and reports whether it is transferable to MediaHub's 115 pipeline.
// Only 115 share links, magnet, and ed2k are marked transferable (other cloud drives like baidu/quark/alipan are excluded here).
func classifyLinkType(raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	lower := strings.ToLower(trimmed)
	switch {
	case strings.HasPrefix(lower, "magnet:?"):
		return "magnet", true
	case strings.HasPrefix(lower, "ed2k://"):
		return "ed2k", true
	case strings.HasPrefix(lower, "115://"):
		return "115_app", false
	}
	if u, err := url.Parse(trimmed); err == nil {
		host := strings.TrimPrefix(normalizeHost(u.Hostname()), "www.")
		if (host == "115.com" || host == "115cdn.com" || host == "anxia.com") && strings.HasPrefix(u.Path, "/s/") {
			return "115", true
		}
		if _, ok := whitelistExpandHosts[host]; ok {
			return "external", false
		}
	}
	return "other", false
}

// ExtractLinks extracts 115(cdn).com/s/..., 115://..., magnet:..., and ed2k:... links from arbitrary text/HTML.
func ExtractLinks(text string) []ExtractedLink {
	seen := map[string]struct{}{}
	var out []ExtractedLink

	add := func(kind, raw string) {
		cleaned := strings.TrimRight(strings.TrimSpace(raw), ".,;)]}>")
		if cleaned == "" {
			return
		}
		if _, dup := seen[cleaned]; dup {
			return
		}
		seen[cleaned] = struct{}{}
		entry := ExtractedLink{Kind: kind, URL: cleaned}
		if kind == "115" {
			entry.ShareCode, entry.Passcode = parse115CodeFromURL(cleaned)
		}
		out = append(out, entry)
	}

	for _, m := range link115HTTPRe.FindAllString(text, -1) {
		add("115", m)
	}
	for _, m := range link115AppRe.FindAllString(text, -1) {
		add("115_app", m)
	}
	for _, m := range linkMagnetRe.FindAllString(text, -1) {
		add("magnet", m)
	}
	for _, m := range linkED2KRe.FindAllString(text, -1) {
		add("ed2k", m)
	}
	return out
}

// IsWhitelistedExpandHost checks whether host is strictly one of telegra.ph, graph.org, or tgraph.xyz.
func IsWhitelistedExpandHost(rawURL string) bool {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return false
	}
	scheme := strings.ToLower(strings.TrimSpace(u.Scheme))
	if scheme != "http" && scheme != "https" {
		return false
	}
	host := strings.TrimPrefix(normalizeHost(u.Hostname()), "www.")
	_, ok := whitelistExpandHosts[host]
	return ok
}

// LinkExpander safely expands external pages ONLY on the 3 whitelisted hosts (telegra.ph, graph.org, tgraph.xyz).
type LinkExpander struct {
	allowPrivate       bool
	baseHTTPClient     *http.Client
	proxyURL           string
	extraAllowedHosts  map[string]struct{} // test-only seam for httptest.Server
	maxBodyBytes       int64
	maxDepth           int
	maxPages           int
	timeout            time.Duration
	concurrency        int
}

// NewLinkExpander creates a production-safe external link expander with strict whitelist, size, depth, and timeout caps.
func NewLinkExpander(proxyURL string, allowPrivate bool, baseClient *http.Client) *LinkExpander {
	return &LinkExpander{
		allowPrivate:   allowPrivate,
		baseHTTPClient: baseClient,
		proxyURL:       proxyURL,
		maxBodyBytes:   whitelistMaxBodyBytes,
		maxDepth:       whitelistExpandMaxDepth,
		maxPages:       maxExpandedPages,
		timeout:        whitelistExpandTimeout,
		concurrency:    whitelistExpandConcurrency,
	}
}

func (e *LinkExpander) isAllowedURL(rawURL string) (*url.URL, bool) {
	u, err := ValidateExternalURL(rawURL, e.allowPrivate)
	if err != nil {
		return nil, false
	}
	host := strings.TrimPrefix(normalizeHost(u.Hostname()), "www.")
	if _, ok := whitelistExpandHosts[host]; ok {
		return u, true
	}
	if e.allowPrivate && e.extraAllowedHosts != nil {
		if _, ok := e.extraAllowedHosts[host]; ok {
			return u, true
		}
		if _, ok := e.extraAllowedHosts[u.Host]; ok {
			return u, true
		}
	}
	return nil, false
}

// ExpandURLs fetches whitelisted external URLs up to maxDepth (2), extracting resource links safely.
// Any non-whitelisted host, non-text/html|text/plain content-type, or SSRF/cross-host redirect is rejected.
func (e *LinkExpander) ExpandURLs(ctx context.Context, seedURLs []string) []ExtractedLink {
	if e == nil || len(seedURLs) == 0 {
		return nil
	}
	client, err := buildSafeHTTPClient(httpClientOptions{
		Timeout:        e.timeout,
		ProxyURL:       e.proxyURL,
		AllowPrivate:   e.allowPrivate,
		NoRedirect:     true, // enforce explicit whitelist check on every hop
		BaseHTTPClient: e.baseHTTPClient,
	})
	if err != nil {
		return nil
	}

	type workItem struct {
		url   string
		depth int
		root  string
	}

	var (
		mu      sync.Mutex
		visited = map[string]struct{}{}
		seenOut = map[string]struct{}{}
		results []ExtractedLink
	)

	maxPages := e.maxPages
	if maxPages <= 0 {
		maxPages = maxExpandedPages
	}
	currentLayer := make([]workItem, 0, len(seedURLs))
	for _, raw := range seedURLs {
		if len(visited) >= maxPages {
			break
		}
		u, ok := e.isAllowedURL(raw)
		if !ok {
			continue
		}
		s := u.String()
		if _, dup := visited[s]; dup {
			continue
		}
		visited[s] = struct{}{}
		currentLayer = append(currentLayer, workItem{url: s, depth: 1, root: s})
	}

	maxDepth := e.maxDepth
	if maxDepth <= 0 {
		maxDepth = whitelistExpandMaxDepth
	}
	conc := e.concurrency
	if conc <= 0 {
		conc = whitelistExpandConcurrency
	}
	capBytes := e.maxBodyBytes
	if capBytes <= 0 {
		capBytes = whitelistMaxBodyBytes
	}

	for depth := 1; depth <= maxDepth && len(currentLayer) > 0; depth++ {
		var nextLayer []workItem
		sem := make(chan struct{}, conc)
		var wg sync.WaitGroup

		for _, item := range currentLayer {
			wg.Add(1)
			go func(wi workItem) {
				defer wg.Done()
				select {
				case sem <- struct{}{}:
					defer func() { <-sem }()
				case <-ctx.Done():
					return
				}

				reqCtx, cancel := context.WithTimeout(ctx, e.timeout)
				defer cancel()
				req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, wi.url, nil)
				if err != nil {
					return
				}
				req.Header.Set("User-Agent", defaultUserAgent)
				req.Header.Set("Accept", "text/html, text/plain;q=0.9")

				resp, err := client.Do(req)
				if err != nil {
					return
				}
				raw, _, rErr := readBodyCapped(resp.Body, capBytes)
				resp.Body.Close()
				if rErr != nil {
					return
				}

				// Handle 3xx redirect ONLY if destination is also on the strict whitelist.
				if resp.StatusCode >= 300 && resp.StatusCode < 400 {
					if loc := strings.TrimSpace(resp.Header.Get("Location")); loc != "" {
						baseU, _ := url.Parse(wi.url)
						if targetU, uErr := resolveURL(baseU, loc); uErr == nil {
							if _, ok := e.isAllowedURL(targetU.String()); ok && wi.depth < maxDepth {
								mu.Lock()
								if len(visited) < maxPages {
									if _, dup := visited[targetU.String()]; !dup {
										visited[targetU.String()] = struct{}{}
										nextLayer = append(nextLayer, workItem{url: targetU.String(), depth: wi.depth + 1, root: wi.root})
									}
								}
								mu.Unlock()
							}
						}
					}
					return
				}
				if resp.StatusCode >= 400 {
					return
				}

				// Strictly require explicit text/html or text/plain Content-Type (reject missing/empty).
				ct := strings.ToLower(strings.TrimSpace(resp.Header.Get("Content-Type")))
				if ct == "" || (!strings.Contains(ct, "text/html") && !strings.Contains(ct, "text/plain")) {
					return
				}

				body := string(raw)
				extracted := ExtractLinks(body)
				mu.Lock()
				for _, link := range extracted {
					if _, dup := seenOut[link.URL]; dup {
						continue
					}
					seenOut[link.URL] = struct{}{}
					link.ExpandedFrom = wi.root
					results = append(results, link)
				}
				if wi.depth < maxDepth {
					for _, rawSub := range genericHTTPRe.FindAllString(body, -1) {
						if len(visited) >= maxPages {
							break
						}
						cleaned := strings.TrimRight(strings.TrimSpace(rawSub), ".,;)]}>")
						if subU, ok := e.isAllowedURL(cleaned); ok {
							if _, dup := visited[subU.String()]; !dup {
								visited[subU.String()] = struct{}{}
								nextLayer = append(nextLayer, workItem{url: subU.String(), depth: wi.depth + 1, root: wi.root})
							}
						}
					}
				}
				mu.Unlock()
			}(item)
		}
		wg.Wait()
		currentLayer = nextLayer
	}
	return results
}
