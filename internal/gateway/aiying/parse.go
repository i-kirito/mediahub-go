package aiying

import (
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"mediahub-go/internal/domain/resources"
)

type Entity struct{ Label, URL string }
type Button struct{ Text, Data string }
type Message struct {
	ID       int32
	Text     string
	Entities []Entity
	Buttons  []Button
}

type Candidate struct {
	Title    string
	URL      string
	Password string
	Kind     string
	Quality  string
	Size     string
	Scope    string
	Season   int
	Episodes []int
	Through  int
}

var (
	shareLink      = regexp.MustCompile(`(?i)(?:https?://)?(?:www\.)?(?:115\.com|115cdn\.com|anxia\.com)/s/[a-z0-9_-]+(?:\?[^\s<>"'\x60，。；【】]*)?`)
	ed2kLink       = regexp.MustCompile(`(?i)ed2k://\|file\|[^|\r\n]+\|[0-9]+\|[a-f0-9]{32}(?:\|h=[a-z2-7]{32})?\|/[^\s<>\x60，。；【】]*`)
	passcode       = regexp.MustCompile(`(?i)(?:提取码|访问码|密码|password)\s*[:：=]?\s*([a-z0-9]{3,12})`)
	tmdbLabel      = regexp.MustCompile(`(?i)(?:tmdb(?:[ _-]*id)?[\s_:#=-]*|themoviedb\.org/(?:tv|movie)/)([0-9]+)`)
	seasonLabel    = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])S([0-9]{1,2})(?:\b|E|[^a-z0-9])|第\s*([0-9]{1,2}|[一二两三四五六七八九十]+)\s*季`)
	episodeTail    = regexp.MustCompile(`(?i)^E(?:P)?[0-9]|^[0-9]`)
	episodeLabel   = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])(?:S[0-9]{1,2}[ ._-]*)?E(?:P)?([0-9]{1,3})(?:\s*[-~–—]\s*E?(?:P)?([0-9]{1,3}))?|第\s*([0-9]{1,3})(?:\s*[-~–—]\s*([0-9]{1,3}))?\s*集`)
	packTotalLabel = regexp.MustCompile(`全\s*([0-9]+)\s*集`)
	packLabel      = regexp.MustCompile(`(?i)全集|全季|整季|完结|complete(?:\s+season)?|全\s*[0-9]+\s*集`)
	ongoingLabel   = regexp.MustCompile(`更(?:新)?至\s*(?:第\s*)?([0-9]+)\s*集|热更`)
	qualityLabel   = regexp.MustCompile(`(?i)2160p|1080p|720p|4K|8K|remux`)
	sizeLabel      = regexp.MustCompile(`(?i)[0-9]+(?:\.[0-9]+)?\s*(?:[TGM](?:i?B)?)\b`)
	unsafeSearch   = regexp.MustCompile(`(?i)://|(?:115\.com|115cdn\.com|anxia\.com)\s*/|^[/!@]`)
	movieLabel     = regexp.MustCompile(`(?i)[\[【]\s*(?:[^\s\]】]{0,12}电影|movie|film)\s*[\]】]`)
	tvLabel        = regexp.MustCompile(`(?i)[\[【]\s*(?:电视剧|剧集|连续剧|短剧|国产剧|美剧|韩剧|日剧|动漫|综艺|tv)\s*[\]】]`)
)

func Parse(m Message, q resources.Query, allowPack bool) []Candidate {
	out := []Candidate{}
	add := func(label, link, extra string) {
		label = strings.TrimSpace(label)
		c := Candidate{Title: label}
		if strings.HasPrefix(strings.ToLower(link), "ed2k://") {
			if ed2kLink.FindString(link) != link || !strings.HasSuffix(link, "|/") {
				return
			}
			fields := strings.Split(link, "|")
			size, err := strconv.ParseUint(fields[3], 10, 64)
			name, nameErr := url.PathUnescape(fields[2])
			if err != nil || nameErr != nil || size == 0 || size > 1<<63-1 || len(name) > 1024 || !utf8.ValidString(name) ||
				strings.Trim(name, " ") != name || name == "" || name == "." || name == ".." ||
				strings.ContainsAny(name, "/\\|%:\"<>\x60") || strings.IndexFunc(name, func(r rune) bool {
				return unicode.Is(unicode.C, r) || (r != ' ' && unicode.IsSpace(r))
			}) >= 0 {
				return
			}
			normalizedName := strings.ReplaceAll(url.QueryEscape(name), "+", "%20")
			aich := ""
			if len(fields) == 7 {
				aich = "|h=" + strings.ToUpper(strings.TrimPrefix(strings.ToLower(fields[5]), "h="))
			}
			c.Title, c.Kind, c.URL = name, "ed2k", fmt.Sprintf("ed2k://|file|%s|%d|%s%s|/", normalizedName, size, strings.ToUpper(fields[4]), aich)
			c.Size = fmt.Sprintf("%.2f GB", float64(size)/(1<<30))
		} else {
			if shareLink.FindString(link) != link {
				return
			}
			if !strings.Contains(link, "://") {
				link = "https://" + link
			}
			u, err := url.Parse(link)
			if err != nil || u.User != nil {
				return
			}
			switch strings.ToLower(u.Host) {
			case "115.com", "www.115.com", "115cdn.com", "www.115cdn.com", "anxia.com", "www.anxia.com":
			default:
				return
			}
			c.Kind = "115"
			c.Password = u.Query().Get("password")
			if c.Password == "" {
				c.Password = u.Query().Get("pwd")
			}
			if c.Password == "" {
				c.Password = firstMatch(passcode, label+" "+extra)
			}
			u.Scheme, u.Host, u.RawQuery, u.Fragment = "https", strings.TrimPrefix(strings.ToLower(u.Host), "www."), "", ""
			c.URL = u.String()
		}
		identity := c.Title
		if c.Kind == "ed2k" {
			identity += " " + label
		}
		if !matchesTitle(identity, q) {
			return
		}
		if !matchScope(&c, c.Title, q, allowPack) || (c.Kind == "ed2k" && q.MediaType == "tv" && len(c.Episodes) == 0) {
			return
		}
		c.Quality = qualityLabel.FindString(c.Title + " " + extra)
		if c.Size == "" {
			c.Size = sizeLabel.FindString(c.Title + " " + extra)
		}
		out = append(out, c)
	}
	for _, e := range m.Entities {
		if e.Label != "" && e.Label != e.URL {
			add(e.Label, e.URL, "")
		}
	}
	lines := strings.Split(m.Text, "\n")
	for i, line := range lines {
		links := shareLink.FindAllStringIndex(line, -1)
		for j, span := range links {
			if span[0] > 0 && strings.ContainsRune("abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_.-@/", rune(line[span[0]-1])) {
				continue
			}
			start := 0
			if j > 0 {
				start = links[j-1][1]
			}
			label := strings.TrimSpace(line[start:span[0]])
			if label == "" && i > 0 {
				label = strings.TrimSpace(lines[i-1])
			}
			end := len(line)
			if j+1 < len(links) {
				end = links[j+1][0]
			}
			extra := line[span[1]:end]
			if j == len(links)-1 && i+1 < len(lines) && passcode.MatchString(strings.TrimSpace(lines[i+1])) && !shareLink.MatchString(lines[i+1]) {
				extra += " " + lines[i+1]
			}
			add(label, line[span[0]:span[1]], extra)
		}
		for _, span := range ed2kLink.FindAllStringIndex(line, -1) {
			label := strings.TrimSpace(line[:span[0]])
			if label == "" && i > 0 && !ed2kLink.MatchString(lines[i-1]) {
				label = lines[i-1]
			}
			add(label, line[span[0]:span[1]], "")
		}
	}
	return out
}

func firstMatch(p *regexp.Regexp, text string) string {
	if m := p.FindStringSubmatch(text); len(m) > 1 {
		return m[1]
	}
	return ""
}

func matchesTitle(label string, q resources.Query) bool {
	ids := tmdbLabel.FindAllStringSubmatch(label, -1)
	if q.TMDBID > 0 && len(ids) > 0 {
		for _, id := range ids {
			if id[1] != strconv.Itoa(q.TMDBID) {
				return false
			}
		}
		return true
	}
	normalize := func(s string) string {
		return strings.Map(func(r rune) rune {
			if unicode.IsLetter(r) || unicode.IsNumber(r) {
				return unicode.ToLower(r)
			}
			return ' '
		}, s)
	}
	title := strings.Join(strings.Fields(normalize(q.Title)), " ")
	value := strings.Join(strings.Fields(normalize(label)), " ")
	if title == "" {
		return false
	}
	if strings.IndexFunc(title, func(r rune) bool { return unicode.Is(unicode.Han, r) }) >= 0 {
		return strings.Contains(strings.ReplaceAll(value, " ", ""), strings.ReplaceAll(title, " ", ""))
	}
	return strings.Contains(" "+value+" ", " "+title+" ")
}

func matchScope(c *Candidate, label string, q resources.Query, allowPack bool) bool {
	season := 0
	for _, m := range seasonLabel.FindAllStringSubmatch(label, -1) {
		n, _ := strconv.Atoi(m[1] + m[2])
		if n == 0 && m[2] != "" {
			n = chineseSeason(m[2])
		}
		if season > 0 && n != season {
			return false
		}
		season = n
	}
	episodes := []int{}
	episodeText := ongoingLabel.ReplaceAllString(label, " ")
	for _, span := range episodeLabel.FindAllStringIndex(episodeText, -1) {
		if episodeTail.MatchString(episodeText[span[1]:]) {
			return false
		}
		m := episodeLabel.FindStringSubmatch(episodeText[span[0]:span[1]])
		first, _ := strconv.Atoi(m[1] + m[3])
		last, _ := strconv.Atoi(m[2] + m[4])
		if last == 0 {
			last = first
		}
		if first == 0 || last < first || last-first > 100 {
			return false
		}
		for ep := first; ep <= last; ep++ {
			episodes = append(episodes, ep)
		}
	}
	if q.MediaType == "movie" {
		return season == 0 && len(episodes) == 0 && !tvLabel.MatchString(label)
	}
	if q.MediaType == "tv" && movieLabel.MatchString(label) {
		return false
	}
	pack := packLabel.MatchString(label)
	if season == 0 && q.MediaType == "tv" && q.Season == 1 && allowPack && (pack || ongoingLabel.MatchString(label)) {
		season, pack = 1, true

	}
	if q.Season > 0 && season != q.Season {
		return false
	}
	if q.MediaType == "tv" && season == 0 {
		return false
	}
	if season > 0 && len(episodes) == 0 && !pack {
		return false
	}
	if len(episodes) == 0 && season > 0 && pack {
		c.Through, _ = strconv.Atoi(firstMatch(ongoingLabel, label))
		if c.Through == 0 {
			c.Through, _ = strconv.Atoi(firstMatch(packTotalLabel, label))
		}
	}
	if len(q.Episodes) > 0 {
		if c.Through > 0 && !slices.ContainsFunc(q.Episodes, func(ep int) bool { return ep <= c.Through }) {
			return false
		}
		if len(episodes) == 0 && (!allowPack || !pack) {
			return false
		}
		for _, ep := range episodes {
			if !slices.Contains(q.Episodes, ep) {
				return false
			}
		}
	}
	slices.Sort(episodes)
	c.Season, c.Episodes = season, slices.Compact(episodes)
	if season > 0 {
		c.Scope = fmt.Sprintf("S%02d", season)
		if len(c.Episodes) == 0 {
			c.Scope += " 全季"
		}
		for _, ep := range c.Episodes {
			c.Scope += fmt.Sprintf(" E%02d", ep)
		}
	}
	return true
}

func chineseSeason(s string) int {
	n := 0
	for _, r := range strings.ReplaceAll(s, "两", "二") {
		if r == '十' {
			n = max(1, n) * 10
			continue
		}
		n += strings.IndexRune("零一二三四五六七八九", r) / 3
	}
	return n
}
