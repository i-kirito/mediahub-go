package ptsub

import (
	"bytes"
	"crypto/sha256"
	"encoding/base32"
	"encoding/hex"
	"encoding/xml"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
)

var (
	btihHexRe         = regexp.MustCompile(`(?i)btih:([a-f0-9]{40})`)
	btihBase32Re      = regexp.MustCompile(`(?i)btih:([a-z2-7]{32})`)
	humanSizeRe       = regexp.MustCompile(`(?i)([0-9]+(?:\.[0-9]+)?)\s*(tb|tib|gb|gib|mb|mib|kb|kib)\b`)
	discount2xRe      = regexp.MustCompile(`(?i)(2x[\s._-]*free|_2x_free|free[\s._-]*2x|2x免费|2倍免费|双倍免费)`)
	discountFreeRe    = regexp.MustCompile(`(?i)(\[free\]|\(free\)|\bfree\b|免费下载|免费种|免费)`)
	seasonEpRangeRe   = regexp.MustCompile(`(?i)\bS(\d{1,2})[\s._-]*E(\d{1,3})(?:\s*[-~]\s*E?(\d{1,3}))?\b`)
	seasonOnlyRe      = regexp.MustCompile(`(?i)\bS(\d{1,2})\b`)
	epOnlyRe          = regexp.MustCompile(`(?i)\b(?:EP|E)(\d{1,3})(?:\s*[-~]\s*(?:EP|E)?(\d{1,3}))?\b`)
	cnSeasonEpRe      = regexp.MustCompile(`第\s*(\d{1,2})\s*季\s*第\s*(\d{1,3})\s*[集话話]`)
	cnEpOnlyRe        = regexp.MustCompile(`第\s*(\d{1,3})(?:\s*[-~至到]\s*(\d{1,3}))?\s*[集话話]`)
	bracketRangeRe    = regexp.MustCompile(`[\[\(【](\d{2,3})\s*[-~]\s*(\d{2,3})[\]\)】]`)
	htmlTagStripRe    = regexp.MustCompile(`<[^>]+>`)
	descTMDBLinkRe    = regexp.MustCompile(`(?i)themoviedb\.org/(movie|tv)/(\d+)`)
	descTMDBFullURLRe = regexp.MustCompile(`(?i)(?:https?://)?(?:[a-z0-9-]+\.)*themoviedb\.org/(?:movie|tv)/[^\s\)\]>}"'，。、；]*`)
)

// ParseFeedXML parses both RSS 2.0 (including Torznab attributes) and Atom feeds.
func ParseFeedXML(data []byte, site PTSite) ([]TorrentCandidate, error) {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return []TorrentCandidate{}, nil
	}
	// Strip UTF-8 BOM if present.
	trimmed = bytes.TrimPrefix(trimmed, []byte{0xEF, 0xBB, 0xBF})

	rootName, err := peekXMLRootName(trimmed)
	if err != nil {
		return nil, fmt.Errorf("RSS/Atom XML 解析失败: %w", err)
	}
	switch strings.ToLower(rootName) {
	case "rss", "rdf":
		return parseRSS2(trimmed, site)
	case "feed":
		return parseAtom(trimmed, site)
	default:
		return nil, fmt.Errorf("不支持的订阅源格式 <%s>（仅支持 RSS 2.0 与 Atom）", rootName)
	}
}

func peekXMLRootName(data []byte) (string, error) {
	dec := xml.NewDecoder(bytes.NewReader(data))
	for {
		tok, err := dec.Token()
		if err != nil {
			return "", err
		}
		if se, ok := tok.(xml.StartElement); ok {
			return se.Name.Local, nil
		}
	}
}

type rssDoc struct {
	Channel struct {
		Items []rssItem `xml:"item"`
	} `xml:"channel"`
	Items []rssItem `xml:"item"`
}

type rssItem struct {
	Title       string         `xml:"title"`
	Link        string         `xml:"link"`
	GUID        string         `xml:"guid"`
	Description string         `xml:"description"`
	PubDate     string         `xml:"pubDate"`
	Category    string         `xml:"category"`
	Enclosures  []rssEnclosure `xml:"enclosure"`
	Attrs       []torznabAttr  `xml:"attr"`
}

type rssEnclosure struct {
	URL    string `xml:"url,attr"`
	Length string `xml:"length,attr"`
	Type   string `xml:"type,attr"`
}

type torznabAttr struct {
	Name  string `xml:"name,attr"`
	Value string `xml:"value,attr"`
}

func parseRSS2(data []byte, site PTSite) ([]TorrentCandidate, error) {
	var doc rssDoc
	if err := xml.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("RSS 2.0 解析失败: %w", err)
	}
	rawItems := doc.Channel.Items
	if len(rawItems) == 0 {
		rawItems = doc.Items
	}
	out := make([]TorrentCandidate, 0, len(rawItems))
	for _, it := range rawItems {
		title := strings.TrimSpace(it.Title)
		if title == "" {
			continue
		}
		desc := cleanDescription(it.Description)
		dlURL := ""
		magnetURL := ""
		var sizeBytes int64

		// Prefer enclosure URL, then link.
		for _, enc := range it.Enclosures {
			u := strings.TrimSpace(enc.URL)
			if u != "" && dlURL == "" {
				if strings.HasPrefix(strings.ToLower(u), "magnet:") {
					magnetURL = u
				} else {
					dlURL = u
				}
			}
			if enc.Length != "" && sizeBytes == 0 {
				if n, err := strconv.ParseInt(strings.TrimSpace(enc.Length), 10, 64); err == nil && n > 0 {
					sizeBytes = n
				}
			}
		}
		link := strings.TrimSpace(it.Link)
		if link != "" {
			if strings.HasPrefix(strings.ToLower(link), "magnet:") {
				if magnetURL == "" {
					magnetURL = link
				}
			} else if dlURL == "" {
				dlURL = link
			}
		}

		cand := TorrentCandidate{
			SiteID:      site.ID,
			SiteName:    site.Name,
			SiteDomain:  site.Domain,
			AdapterType: site.AdapterType,
			Title:       title,
			Subtitle:    desc,
			DownloadURL: dlURL,
			MagnetURL:   magnetURL,
			GUID:        strings.TrimSpace(it.GUID),
			PubDate:     strings.TrimSpace(it.PubDate),
			SizeBytes:   sizeBytes,
			MatchedTags: []string{},
		}

		// Parse optional Torznab attributes.
		var dlFactor, ulFactor string
		for _, a := range it.Attrs {
			val := strings.TrimSpace(a.Value)
			switch strings.ToLower(strings.TrimSpace(a.Name)) {
			case "size":
				if n, err := strconv.ParseInt(val, 10, 64); err == nil && n > 0 {
					cand.SizeBytes = n
				}
			case "seeders":
				if n, err := strconv.Atoi(val); err == nil {
					cand.Seeders = n
				}
			case "peers", "leechers":
				if n, err := strconv.Atoi(val); err == nil {
					cand.Leechers = n
				}
			case "infohash":
				if val != "" {
					cand.InfoHash = CanonicalizeInfoHash(val)
				}
			case "magneturl":
				if strings.HasPrefix(strings.ToLower(val), "magnet:") && cand.MagnetURL == "" {
					cand.MagnetURL = val
				}
			case "downloadvolumefactor":
				dlFactor = val
			case "uploadvolumefactor":
				ulFactor = val
			}
		}
		if dlFactor == "0" || dlFactor == "0.0" {
			cand.IsFree = true
			if ulFactor == "2" || ulFactor == "2.0" {
				cand.Is2xFree = true
				cand.Discount = "2xFree"
			} else {
				cand.Discount = "Free"
			}
		}

		enrichCandidateMetadata(&cand, it.Category)
		out = append(out, cand)
	}
	return out, nil
}

type atomFeed struct {
	Entries []atomEntry `xml:"entry"`
}

type atomEntry struct {
	ID        string     `xml:"id"`
	Title     string     `xml:"title"`
	Summary   string     `xml:"summary"`
	Content   string     `xml:"content"`
	Updated   string     `xml:"updated"`
	Published string     `xml:"published"`
	Links     []atomLink `xml:"link"`
}

type atomLink struct {
	Href   string `xml:"href,attr"`
	Rel    string `xml:"rel,attr"`
	Type   string `xml:"type,attr"`
	Length string `xml:"length,attr"`
}

func parseAtom(data []byte, site PTSite) ([]TorrentCandidate, error) {
	var feed atomFeed
	if err := xml.Unmarshal(data, &feed); err != nil {
		return nil, fmt.Errorf("Atom 解析失败: %w", err)
	}
	out := make([]TorrentCandidate, 0, len(feed.Entries))
	for _, e := range feed.Entries {
		title := strings.TrimSpace(e.Title)
		if title == "" {
			continue
		}
		var dlURL, magnetURL, fallbackURL string
		var sizeBytes int64
		for _, lnk := range e.Links {
			href := strings.TrimSpace(lnk.Href)
			if href == "" {
				continue
			}
			rel := strings.ToLower(strings.TrimSpace(lnk.Rel))
			if strings.HasPrefix(strings.ToLower(href), "magnet:") {
				if magnetURL == "" {
					magnetURL = href
				}
				continue
			}
			if rel == "enclosure" || strings.Contains(strings.ToLower(lnk.Type), "bittorrent") {
				if dlURL == "" {
					dlURL = href
				}
				if lnk.Length != "" && sizeBytes == 0 {
					if n, err := strconv.ParseInt(strings.TrimSpace(lnk.Length), 10, 64); err == nil && n > 0 {
						sizeBytes = n
					}
				}
			} else if fallbackURL == "" {
				fallbackURL = href
			}
		}
		if dlURL == "" {
			dlURL = fallbackURL
		}
		pubDate := strings.TrimSpace(e.Published)
		if pubDate == "" {
			pubDate = strings.TrimSpace(e.Updated)
		}
		desc := cleanDescription(e.Summary)
		if desc == "" {
			desc = cleanDescription(e.Content)
		}
		cand := TorrentCandidate{
			SiteID:      site.ID,
			SiteName:    site.Name,
			SiteDomain:  site.Domain,
			AdapterType: site.AdapterType,
			Title:       title,
			Subtitle:    desc,
			DownloadURL: dlURL,
			MagnetURL:   magnetURL,
			GUID:        strings.TrimSpace(e.ID),
			PubDate:     pubDate,
			SizeBytes:   sizeBytes,
			MatchedTags: []string{},
		}
		enrichCandidateMetadata(&cand)
		out = append(out, cand)
	}
	return out, nil
}

func enrichCandidateMetadata(cand *TorrentCandidate, extraTexts ...string) {
	if cand == nil {
		return
	}
	if cand.SizeBytes <= 0 {
		cand.SizeBytes = ParseSizeBytes(cand.Title + " " + cand.Subtitle)
	}
	if cand.SizeBytes > 0 {
		cand.SizeGB = math.Round((float64(cand.SizeBytes)/(1024*1024*1024))*100) / 100
	}
	if cand.InfoHash == "" {
		cand.InfoHash = ExtractInfoHash(cand.MagnetURL, cand.DownloadURL, cand.GUID, cand.Subtitle)
	}
	if !cand.IsFree && !cand.Is2xFree {
		texts := append([]string{cand.Title, cand.Subtitle, cand.Discount}, extraTexts...)
		disc, isFree, is2x := DetectDiscount(texts...)
		if disc != "" {
			cand.Discount = disc
			cand.IsFree = isFree
			cand.Is2xFree = is2x
		}
	}
	if cand.Season == 0 && cand.Episode == 0 {
		s, ep, epEnd := ParseSeasonEpisode(cand.Title)
		if s == 0 && ep == 0 && strings.TrimSpace(cand.Subtitle) != "" {
			s, ep, epEnd = ParseExplicitSeasonEpisode(cand.Subtitle)
		}
		cand.Season = s
		cand.Episode = ep
		cand.EpisodeEnd = epEnd
	}
	if cand.GUID == "" {
		cand.GUID = ComputeRSSItemKey(*cand)
	}
}

// ComputeRSSItemKey computes a stable, credential-free deduplication key for pt_rss_seen.
func ComputeRSSItemKey(c TorrentCandidate) string {
	if ih := CanonicalizeInfoHash(c.InfoHash); ih != "" {
		return "btih:" + ih
	}
	if g := sanitizeGUID(c.GUID); g != "" {
		return "guid:" + g
	}
	raw := maskMagnetURL(c.MagnetURL)
	if raw == "" {
		raw = maskRSSURL(c.DownloadURL)
	}
	if raw == "" {
		raw = strings.ToLower(strings.TrimSpace(c.Title))
	}
	sum := sha256.Sum256([]byte(raw))
	return "urlsha:" + hex.EncodeToString(sum[:16])
}

// CanonicalizeInfoHash normalizes a BitTorrent v1 info_hash to 40-char lowercase hex,
// decoding 32-char base32 BTIH encodings when present.
func CanonicalizeInfoHash(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return ""
	}
	if len(s) == 32 {
		if decoded, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(strings.ToUpper(s)); err == nil && len(decoded) == 20 {
			return hex.EncodeToString(decoded)
		}
	}
	return s
}

// ExtractInfoHash extracts a BitTorrent info_hash (40 hex or 32 base32 chars) from magnet/URL strings
// and always returns the canonical 40-char lowercase hex representation.
func ExtractInfoHash(texts ...string) string {
	for _, t := range texts {
		if m := btihHexRe.FindStringSubmatch(t); len(m) == 2 {
			return CanonicalizeInfoHash(m[1])
		}
		if m := btihBase32Re.FindStringSubmatch(t); len(m) == 2 {
			return CanonicalizeInfoHash(m[1])
		}
	}
	return ""
}

// DetectDiscount inspects torrent title/subtitle/badges for Free / 2xFree promotion indicators.
func DetectDiscount(texts ...string) (label string, isFree bool, is2xFree bool) {
	combined := strings.Join(texts, " ")
	if strings.TrimSpace(combined) == "" {
		return "", false, false
	}
	if discount2xRe.MatchString(combined) {
		return "2xFree", true, true
	}
	if discountFreeRe.MatchString(combined) {
		return "Free", true, false
	}
	return "", false, false
}

// ParseExplicitSeasonEpisode extracts only explicit season/episode markers (S01E02, 第1季第2集, EP03, 第04集)
// without applying loose bracketed ranges, suitable for movie/torrent descriptions.
func ParseExplicitSeasonEpisode(text string) (season int, episode int, epEnd int) {
	if m := seasonEpRangeRe.FindStringSubmatch(text); len(m) >= 3 {
		season, _ = strconv.Atoi(m[1])
		episode, _ = strconv.Atoi(m[2])
		if len(m) >= 4 && m[3] != "" {
			epEnd, _ = strconv.Atoi(m[3])
		}
		return season, episode, epEnd
	}
	if m := cnSeasonEpRe.FindStringSubmatch(text); len(m) == 3 {
		season, _ = strconv.Atoi(m[1])
		episode, _ = strconv.Atoi(m[2])
		return season, episode, 0
	}
	if m := seasonOnlyRe.FindStringSubmatch(text); len(m) == 2 {
		season, _ = strconv.Atoi(m[1])
	}
	if m := epOnlyRe.FindStringSubmatch(text); len(m) >= 2 {
		episode, _ = strconv.Atoi(m[1])
		if len(m) >= 3 && m[2] != "" {
			epEnd, _ = strconv.Atoi(m[2])
		}
		if season == 0 {
			season = 1
		}
		return season, episode, epEnd
	}
	if m := cnEpOnlyRe.FindStringSubmatch(text); len(m) >= 2 {
		episode, _ = strconv.Atoi(m[1])
		if len(m) >= 3 && m[2] != "" {
			epEnd, _ = strconv.Atoi(m[2])
		}
		if season == 0 {
			season = 1
		}
		return season, episode, epEnd
	}
	return season, episode, epEnd
}

// ParseSeasonEpisode extracts season and episode numbers (including bracketed ranges like [01-12] or S01E02-E05).
func ParseSeasonEpisode(text string) (season int, episode int, epEnd int) {
	season, episode, epEnd = ParseExplicitSeasonEpisode(text)
	if episode > 0 {
		return season, episode, epEnd
	}
	if m := bracketRangeRe.FindStringSubmatch(text); len(m) == 3 {
		start, _ := strconv.Atoi(m[1])
		end, _ := strconv.Atoi(m[2])
		if start >= 1 && end > start && end <= 200 {
			if season == 0 {
				season = 1
			}
			return season, start, end
		}
	}
	return season, episode, epEnd
}

// ParseSizeBytes parses human-readable sizes ("42.5 GB", "850 MB", "1.2 TiB") into bytes.
func ParseSizeBytes(text string) int64 {
	m := humanSizeRe.FindStringSubmatch(text)
	if len(m) != 3 {
		return 0
	}
	val, err := strconv.ParseFloat(m[1], 64)
	if err != nil || val <= 0 {
		return 0
	}
	switch strings.ToLower(m[2]) {
	case "tb", "tib":
		return int64(val * 1024 * 1024 * 1024 * 1024)
	case "gb", "gib":
		return int64(val * 1024 * 1024 * 1024)
	case "mb", "mib":
		return int64(val * 1024 * 1024)
	case "kb", "kib":
		return int64(val * 1024)
	default:
		return 0
	}
}

func cleanDescription(raw string) string {
	const maxDescRunes = 400

	// Extract explicit TMDB link BEFORE stripping HTML tags (e.g. <a href="https://www.themoviedb.org/tv/225399">TMDB</a>)
	// and rebuild strictly as canonical URL without query parameters or extra paths.
	var canonicalTMDB string
	if m := descTMDBLinkRe.FindStringSubmatch(raw); len(m) == 3 {
		canonicalTMDB = "https://www.themoviedb.org/" + strings.ToLower(m[1]) + "/" + m[2]
	}

	s := htmlTagStripRe.ReplaceAllString(raw, " ")
	s = strings.Join(strings.Fields(s), " ")
	runes := []rune(s)

	if canonicalTMDB == "" {
		if len(runes) > maxDescRunes {
			s = string(runes[:maxDescRunes])
		}
		return strings.TrimSpace(s)
	}

	truncated := s
	if len(runes) > maxDescRunes {
		truncated = string(runes[:maxDescRunes])
	}
	if m := descTMDBLinkRe.FindStringSubmatch(truncated); len(m) == 3 {
		foundCanon := "https://www.themoviedb.org/" + strings.ToLower(m[1]) + "/" + m[2]
		if foundCanon == canonicalTMDB {
			return strings.TrimSpace(truncated)
		}
	}

	tmdbRunes := []rune(canonicalTMDB)
	if len(tmdbRunes) >= maxDescRunes {
		return string(tmdbRunes[:maxDescRunes])
	}
	cleaned := strings.Join(strings.Fields(descTMDBFullURLRe.ReplaceAllString(s, " ")), " ")
	cleanedRunes := []rune(cleaned)
	if len(cleanedRunes) == 0 {
		return canonicalTMDB
	}
	maxPrefix := maxDescRunes - len(tmdbRunes) - 1
	if maxPrefix <= 0 {
		return canonicalTMDB
	}
	if len(cleanedRunes) > maxPrefix {
		cleanedRunes = cleanedRunes[:maxPrefix]
	}
	prefix := strings.TrimSpace(string(cleanedRunes))
	if prefix == "" {
		return canonicalTMDB
	}
	return prefix + " " + canonicalTMDB
}
