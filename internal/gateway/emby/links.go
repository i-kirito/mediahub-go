package emby

import (
	"net/url"
	"strings"
)

// EmbyLinkStyle identifies which media-server web UI generated item/library
// links must target. MediaHub historically linked into Emby 4.x's hash-router
// web client ({base}/web/index.html#!/item?id=...). FBZ serves a different
// history-mode SPA whose item routes are /movie/:id, /tv/:id, /library/:id …
// (verified against FBZ 0.2.25: /web/index.html#!/… lands on the SPA
// "未找到页面" catch-all because the pathname never matches a route).
type EmbyLinkStyle string

const (
	// EmbyLinkStyleEmby builds Emby 4.x hash-router URLs (default).
	EmbyLinkStyleEmby EmbyLinkStyle = "emby"
	// EmbyLinkStyleFBZ builds FBZ history-mode SPA URLs.
	EmbyLinkStyleFBZ EmbyLinkStyle = "fbz"
	// EmbyLinkStyleAuto asks ResolveEmbyLinkStyle to detect the server flavor.
	EmbyLinkStyleAuto EmbyLinkStyle = "auto"
)

// NormalizeEmbyLinkStyle maps free-form config/env values onto a concrete style.
// Unknown or empty values resolve to EmbyLinkStyleAuto (detection at runtime).
func NormalizeEmbyLinkStyle(raw string) EmbyLinkStyle {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "fbz":
		return EmbyLinkStyleFBZ
	case "emby":
		return EmbyLinkStyleEmby
	default:
		return EmbyLinkStyleAuto
	}
}

// ResolveEmbyLinkStyle decides the concrete link style. An explicit "fbz"/"emby"
// config always wins; otherwise the server identity is detected from
// /System/Info (FBZ reports ServerName "FBZ" / ProductName containing "FBZ"),
// falling back to the Emby style when detection is unavailable.
func ResolveEmbyLinkStyle(configured, serverName, productName string) EmbyLinkStyle {
	switch NormalizeEmbyLinkStyle(configured) {
	case EmbyLinkStyleFBZ:
		return EmbyLinkStyleFBZ
	case EmbyLinkStyleEmby:
		return EmbyLinkStyleEmby
	}
	haystack := strings.ToLower(strings.TrimSpace(serverName) + " " + strings.TrimSpace(productName))
	if strings.Contains(haystack, "fbz") {
		return EmbyLinkStyleFBZ
	}
	return EmbyLinkStyleEmby
}

// BuildItemURL returns the absolute web URL that opens one media item in the
// target server's UI.
//
// Emby style: {base}/web/index.html#!/item?id={id} (hash router, type-agnostic).
//
// FBZ style: the SPA route depends on the item type —
//   - Series/Season/Episode  → {base}/tv/{id}   (episodes link to their series page)
//   - MusicAlbum/Audio       → {base}/album/{id}
//   - Book/AudioBook         → {base}/book/{id}
//   - everything else        → {base}/movie/{id}
//
// FBZ's detail pages are type-tolerant (movie-detail redirects non-movie items to
// the matching route), so an approximate type still lands on the right page;
// passing the exact type simply avoids the extra redirect.
func BuildItemURL(style EmbyLinkStyle, base, itemID, itemType string) string {
	b := strings.TrimRight(strings.TrimSpace(base), "/")
	id := strings.TrimSpace(itemID)
	if b == "" || id == "" {
		return ""
	}
	if style != EmbyLinkStyleFBZ {
		return b + "/web/index.html#!/item?id=" + url.QueryEscape(id)
	}
	switch strings.ToLower(strings.TrimSpace(itemType)) {
	case "series", "season", "episode":
		return b + "/tv/" + url.PathEscape(id)
	case "musicalbum", "audio":
		return b + "/album/" + url.PathEscape(id)
	case "book", "audiobook":
		return b + "/book/" + url.PathEscape(id)
	default:
		return b + "/movie/" + url.PathEscape(id)
	}
}

// BuildLibraryURL returns the absolute web URL that opens one library in the
// target server's UI.
//
// Emby style: {base}/web/index.html#!/videos?parentId={id}
// FBZ style:  {base}/library/{id}
func BuildLibraryURL(style EmbyLinkStyle, base, libraryID string) string {
	b := strings.TrimRight(strings.TrimSpace(base), "/")
	id := strings.TrimSpace(libraryID)
	if b == "" || id == "" {
		return ""
	}
	if style != EmbyLinkStyleFBZ {
		return b + "/web/index.html#!/videos?parentId=" + url.QueryEscape(id)
	}
	return b + "/library/" + url.PathEscape(id)
}
