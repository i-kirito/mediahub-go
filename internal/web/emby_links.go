package web

import (
	"strings"

	"mediahub-go/internal/gateway/emby"
)

// EmbyLinkStyle aliases the gateway-level link style so web-layer code can keep
// referring to web.EmbyLinkStyle while the canonical implementation lives in
// gateway/emby (shared with the notify domain).
type EmbyLinkStyle = emby.EmbyLinkStyle

const (
	EmbyLinkStyleEmby = emby.EmbyLinkStyleEmby
	EmbyLinkStyleFBZ  = emby.EmbyLinkStyleFBZ
	EmbyLinkStyleAuto = emby.EmbyLinkStyleAuto
)

// NormalizeEmbyLinkStyle maps free-form config/env values onto a concrete style.
func NormalizeEmbyLinkStyle(raw string) EmbyLinkStyle {
	return emby.NormalizeEmbyLinkStyle(raw)
}

// ResolveEmbyLinkStyle decides the concrete link style from config + server info.
func ResolveEmbyLinkStyle(configured, serverName, productName string) EmbyLinkStyle {
	return emby.ResolveEmbyLinkStyle(configured, serverName, productName)
}

// BuildEmbyItemURL returns the absolute web URL that opens one media item.
func BuildEmbyItemURL(style EmbyLinkStyle, base, itemID, itemType string) string {
	return emby.BuildItemURL(style, base, itemID, itemType)
}

// BuildEmbyLibraryURL returns the absolute web URL that opens one library.
func BuildEmbyLibraryURL(style EmbyLinkStyle, base, libraryID string) string {
	return emby.BuildLibraryURL(style, base, libraryID)
}

// ItemURLBuilder builds absolute media-server item URLs for dashboard cards.
// It is injected into the analytics domain so API responses can carry ready-made
// jump URLs without the domain depending on the web/gateway layers.
type ItemURLBuilder struct {
	style EmbyLinkStyle
	base  string
}

// NewItemURLBuilder constructs an ItemURLBuilder for the given style and base URL.
func NewItemURLBuilder(style EmbyLinkStyle, base string) *ItemURLBuilder {
	return &ItemURLBuilder{style: style, base: strings.TrimRight(strings.TrimSpace(base), "/")}
}

// BuildItemURL implements the analytics-domain link-builder contract.
func (b *ItemURLBuilder) BuildItemURL(itemID, itemType string) string {
	if b == nil {
		return ""
	}
	return emby.BuildItemURL(b.style, b.base, itemID, itemType)
}

// BuildLibraryURL implements the analytics-domain library-link contract.
func (b *ItemURLBuilder) BuildLibraryURL(libraryID string) string {
	if b == nil {
		return ""
	}
	return emby.BuildLibraryURL(b.style, b.base, libraryID)
}
