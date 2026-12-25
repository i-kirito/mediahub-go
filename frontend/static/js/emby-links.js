/* EmbyPulse local beta: one explicit builder for LAN/WAN web navigation. */
(function (root) {
    'use strict';
    let base = '', serverId = '', linkStyle = 'emby';
    const text = value => value == null ? '' : String(value).trim();
    function normalizeBase(value) {
        if (typeof value !== 'string' || !value.trim()) return '';
        try {
            const url = new URL(value.trim());
            if (!['http:', 'https:'].includes(url.protocol) || !url.hostname || url.username || url.password) return '';
            url.pathname = url.pathname.replace(/\/+$/, '').replace(/\/web(?:\/index\.html)?$/i, '').replace(/\/+$/, '');
            url.search = ''; url.hash = '';
            return url.href.replace(/\/+$/, '');
        } catch (_) { return ''; }
    }
    function resolveHostAwareBase(rawBase, style) {
        const normalized = normalizeBase(rawBase);
        if (!normalized) return '';
        try {
            const pageHost = String(root.location && root.location.hostname || '').toLowerCase();
            if (!pageHost) return normalized;
            const parsed = new URL(normalized);
            const targetHost = parsed.hostname.toLowerCase();
            const isFbzTarget = style === 'fbz' || /fbz/i.test(targetHost);
            if (!isFbzTarget) return normalized;
            const isPrivateHost = host => /^(localhost|127\.|10\.|172\.(1[6-9]|2[0-9]|3[01])\.|192\.168\.)/i.test(host);
            const apexOf = host => {
                const parts = host.split('.').filter(Boolean);
                return parts.length >= 2 ? parts.slice(-2).join('.') : '';
            };
            const pageApex = !isPrivateHost(pageHost) ? apexOf(pageHost) : '';
            const targetApex = !isPrivateHost(targetHost) ? apexOf(targetHost) : '';
            if (pageApex && (isPrivateHost(targetHost) || (targetApex && targetApex !== pageApex && /^fbz\./i.test(targetHost)))) {
                return 'https://fbz.' + pageApex;
            }
        } catch (_) { /* keep normalized */ }
        return normalized;
    }
    function configure(value, id, style) {
        if (style !== undefined) {
            linkStyle = text(style) === 'fbz' ? 'fbz' : 'emby';
        }
        base = resolveHostAwareBase(value, linkStyle);
        serverId = text(id);
    }
    function isFbzBase() {
        return linkStyle === 'fbz' || /fbz/i.test(base);
    }
    function build(route, key, id, sid, mediaType) {
        if (!base || !text(id)) return '#';
        if (isFbzBase()) {
            if (route === 'videos') return base + '/library/' + encodeURIComponent(text(id));
            const mt = text(mediaType).toLowerCase();
            if (mt === 'series' || mt === 'tv' || mt === 'season' || mt === 'episode') {
                return base + '/tv/' + encodeURIComponent(text(id));
            }
            if (mt === 'boxset' || mt === 'collection') {
                return base + '/collection/' + encodeURIComponent(text(id));
            }
            if (mt === 'musicalbum' || mt === 'audio' || mt === 'album') {
                return base + '/album/' + encodeURIComponent(text(id));
            }
            if (mt === 'book' || mt === 'audiobook') {
                return base + '/book/' + encodeURIComponent(text(id));
            }
            return base + '/movie/' + encodeURIComponent(text(id));
        }
        const params = new URLSearchParams({[key]: text(id)});
        const resolvedServer = text(sid) || serverId;
        if (resolvedServer) params.set('serverId', resolvedServer);
        return base + '/web/index.html#!/' + route + '?' + params.toString();
    }
    function item(id, sid, mediaType) { return build('item', 'id', id, sid, mediaType); }
    function openPath(id, opts) {
        const cleanId = text(id);
        if (!cleanId) return '#';
        const o = opts && typeof opts === 'object' ? opts : {};
        const params = new URLSearchParams();
        if (text(o.name)) params.set('name', text(o.name));
        if (text(o.tmdbId || o.tmdb_id)) params.set('tmdb_id', text(o.tmdbId || o.tmdb_id));
        if (text(o.mediaType || o.media_type)) params.set('media_type', text(o.mediaType || o.media_type));
        const resolvedServer = text(o.serverId || o.sid) || serverId;
        if (resolvedServer) params.set('server_id', resolvedServer);
        const qs = params.toString();
        return '/api/library/open/' + encodeURIComponent(cleanId) + (qs ? ('?' + qs) : '');
    }
    function library(id, sid) { return build('videos', 'parentId', id, sid); }
    function search(query) {
        const q = text(query);
        if (!base || !q) return '';
        if (isFbzBase()) {
            return base + '/search?q=' + encodeURIComponent(q);
        }
        return base + '/web/index.html#!/search?' + new URLSearchParams({query: q}).toString();
    }
    function fromUrl(value, fallbackId, fallbackMediaType) {
        if (!base) return '#';
        try {
            const original = new URL(text(value), base + '/');
            if (!['http:', 'https:'].includes(original.protocol) || original.username || original.password) return '#';
            const match = original.hash.match(/^#!?\/(item|videos)\?(.+)$/);
            if (match) {
                const p = new URLSearchParams(match[2]);
                return match[1] === 'videos'
                    ? library(p.get('parentId'), p.get('serverId'))
                    : item(p.get('id'), p.get('serverId'), fallbackMediaType);
            }
            const fbzMatch = original.pathname.match(/^\/(movie|tv|collection|album|book|library)\/([^/?#]+)\/?$/i);
            if (fbzMatch) {
                const kind = fbzMatch[1].toLowerCase();
                const decodedId = decodeURIComponent(fbzMatch[2]);
                return kind === 'library' ? library(decodedId) : item(decodedId, undefined, kind);
            }
        } catch (_) { /* An explicit item ID is the only safe fallback. */ }
        return fallbackId ? item(fallbackId, undefined, fallbackMediaType) : '#';
    }
    function open(url) {
        if (url === '#') return false;
        root.open(url, '_blank', 'noopener,noreferrer');
        return true;
    }
    function serverLabel() {
        if (isFbzBase()) return 'FBZ';
        return linkStyle === 'jellyfin' ? 'Jellyfin' : 'Emby';
    }
    root.EmbyLinks = Object.freeze({
        configure, normalizeBase, item, openPath, library, search, fromUrl,
        openItem: (id, sid, mediaType) => open(item(id, sid, mediaType)),
        openLibrary: (id, sid) => open(library(id, sid)),
        get base() { return base; },
        get serverId() { return serverId; },
        get style() { return isFbzBase() ? 'fbz' : linkStyle; },
        get serverLabel() { return serverLabel(); }
    });
})(window);
