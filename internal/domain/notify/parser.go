package notify

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	SourceEmby       = "emby"
	SourceMoviePilot = "moviepilot"
	SourceSystem     = "system"

	EventLibraryNew             = "library.new"
	EventPlaybackStart          = "playback.start"
	EventPlaybackStop           = "playback.stop"
	EventSystemNotificationTest = "system.notificationtest"
	EventItemDeleted            = "item.deleted"
	EventMoviePilot             = "moviepilot.event"
	EventSystem                 = "system.event"
	EventFBZLibraryDigest       = "media.library.digest"
	EventFBZSeriesBatchDigest   = "media.library.series_batch_digest"
	EventFBZRequestCreated      = "hosting.request.created"
	EventFBZRequestApproved     = "hosting.request.approved"
	EventFBZRequestFulfilled    = "hosting.request.fulfilled"
	EventFBZRequestRejected     = "hosting.request.rejected"
	EventUserAuthenticated      = "user.authenticated"
)

// Event is the normalized notification event parsed from Emby, MoviePilot, or internal system webhooks.
type Event struct {
	Source             string         `json:"source"`
	EventType          string         `json:"event_type"`
	Title              string         `json:"title"`
	Description        string         `json:"description,omitempty"`
	ServerName         string         `json:"server_name,omitempty"`
	ServerID           string         `json:"server_id,omitempty"`
	UserName           string         `json:"user_name,omitempty"`
	UserID             string         `json:"user_id,omitempty"`
	DeviceName         string         `json:"device_name,omitempty"`
	ClientName         string         `json:"client_name,omitempty"`
	IPAddress          string         `json:"ip_address,omitempty"`
	TMDBID             int64          `json:"tmdb_id,omitempty"`
	ItemID             string         `json:"item_id,omitempty"`
	ItemName           string         `json:"item_name,omitempty"`
	ItemType           string         `json:"item_type,omitempty"`
	SeriesID           string         `json:"series_id,omitempty"`
	SeriesName         string         `json:"series_name,omitempty"`
	SeasonKnown        bool           `json:"-"`
	SeasonNumber       int            `json:"season_number,omitempty"`
	EpisodeNumber      int            `json:"episode_number,omitempty"`
	ProductionYear     int            `json:"production_year,omitempty"`
	CommunityRating    float64        `json:"community_rating,omitempty"`
	Overview           string         `json:"overview,omitempty"`
	Path               string         `json:"path,omitempty"`
	LibraryID          string         `json:"library_id,omitempty"`
	LibraryName        string         `json:"library_name,omitempty"`
	PosterURL          string         `json:"poster_url,omitempty"`
	PlayedToCompletion bool           `json:"played_to_completion,omitempty"`
	PositionTicks      int64          `json:"position_ticks,omitempty"`
	RunTimeTicks       int64          `json:"run_time_ticks,omitempty"`
	FBZDelete          bool           `json:"fbz_delete,omitempty"`
	IsWash             bool           `json:"is_wash,omitempty"`
	DeleteSummary      string         `json:"delete_summary,omitempty"`
	PurgedFiles        int            `json:"purged_files,omitempty"`
	OldFiles           []string       `json:"old_files,omitempty"`
	EventTimeText      string         `json:"event_time_text,omitempty"`
	Timestamp          time.Time      `json:"timestamp"`
	Raw                map[string]any `json:"-"`
}

// IsEpisode reports whether the event represents a TV series episode.
func (e *Event) IsEpisode() bool {
	if e == nil {
		return false
	}
	if strings.EqualFold(e.ItemType, "Episode") {
		return true
	}
	return e.SeriesName != "" && (e.EpisodeNumber > 0 || e.SeasonNumber > 0)
}

// SeriesAggregationKey returns a stable grouping key for episode debounce aggregation.
func (e *Event) SeriesAggregationKey() string {
	if e == nil {
		return ""
	}
	if strings.TrimSpace(e.SeriesID) != "" {
		return "id:" + strings.TrimSpace(e.SeriesID)
	}
	if strings.TrimSpace(e.SeriesName) != "" {
		return "name:" + strings.ToLower(strings.TrimSpace(e.SeriesName))
	}
	return ""
}

// EpisodeCode formats S01E02 (or E02 / item name fallback).
func (e *Event) EpisodeCode() string {
	if e.SeasonNumber > 0 && e.EpisodeNumber > 0 {
		return fmt.Sprintf("S%02dE%02d", e.SeasonNumber, e.EpisodeNumber)
	}
	if e.EpisodeNumber > 0 {
		return fmt.Sprintf("E%02d", e.EpisodeNumber)
	}
	if e.ItemName != "" {
		return e.ItemName
	}
	return e.Title
}

// ParseHTTPWebhookRequest extracts a webhook Event from either application/json
// or multipart/form-data (Emby Webhooks plugin frequently posts JSON in the "data" field).
func ParseHTTPWebhookRequest(r *http.Request, maxBytes int64) (*Event, error) {
	if maxBytes <= 0 {
		maxBytes = DefaultWebhookMaxBodyBytes
	}
	ct := r.Header.Get("Content-Type")
	mediaType, params, _ := mime.ParseMediaType(ct)

	if strings.HasPrefix(mediaType, "multipart/") {
		boundary := params["boundary"]
		if boundary == "" {
			return nil, errors.New("notify: missing multipart boundary")
		}
		mr := multipart.NewReader(io.LimitReader(r.Body, maxBytes), boundary)
		for {
			part, err := mr.NextPart()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				return nil, fmt.Errorf("notify: read multipart webhook: %w", err)
			}
			name := strings.ToLower(strings.TrimSpace(part.FormName()))
			if name == "data" || name == "payload" || name == "json" {
				payload, rErr := io.ReadAll(io.LimitReader(part, maxBytes))
				_ = part.Close()
				if rErr != nil {
					return nil, fmt.Errorf("notify: read multipart data: %w", rErr)
				}
				return ParseWebhookPayload(payload)
			}
			_ = part.Close()
		}
		return nil, errors.New("notify: multipart webhook missing data field")
	}

	body, err := io.ReadAll(io.LimitReader(r.Body, maxBytes))
	if err != nil {
		return nil, fmt.Errorf("notify: read webhook body: %w", err)
	}
	return ParseWebhookPayload(body)
}

// ParseHTTPWebhookEvents extracts one or more webhook Events from application/json
// or multipart/form-data. FBZ media.library.digest episodes_digest payloads expand
// into one Event per added episode.
func ParseHTTPWebhookEvents(r *http.Request, maxBytes int64) ([]*Event, error) {
	if maxBytes <= 0 {
		maxBytes = DefaultWebhookMaxBodyBytes
	}
	ct := r.Header.Get("Content-Type")
	mediaType, params, _ := mime.ParseMediaType(ct)

	if strings.HasPrefix(mediaType, "multipart/") {
		boundary := params["boundary"]
		if boundary == "" {
			return nil, errors.New("notify: missing multipart boundary")
		}
		mr := multipart.NewReader(io.LimitReader(r.Body, maxBytes), boundary)
		for {
			part, err := mr.NextPart()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				return nil, fmt.Errorf("notify: read multipart webhook: %w", err)
			}
			name := strings.ToLower(strings.TrimSpace(part.FormName()))
			if name == "data" || name == "payload" || name == "json" {
				payload, rErr := io.ReadAll(io.LimitReader(part, maxBytes))
				_ = part.Close()
				if rErr != nil {
					return nil, fmt.Errorf("notify: read multipart data: %w", rErr)
				}
				return ParseWebhookEvents(payload)
			}
			_ = part.Close()
		}
		return nil, errors.New("notify: multipart webhook missing data field")
	}

	body, err := io.ReadAll(io.LimitReader(r.Body, maxBytes))
	if err != nil {
		return nil, fmt.Errorf("notify: read webhook body: %w", err)
	}
	return ParseWebhookEvents(body)
}

// ParseWebhookPayload parses an Emby, MoviePilot, or internal system JSON webhook payload.
func ParseWebhookPayload(body []byte) (*Event, error) {
	trimmed := strings.TrimSpace(string(body))
	if trimmed == "" {
		return nil, errors.New("notify: empty webhook payload")
	}

	raw := make(map[string]any)
	if err := json.Unmarshal([]byte(trimmed), &raw); err != nil {
		return nil, fmt.Errorf("notify: invalid webhook JSON: %w", err)
	}
	return parseWebhookRaw(raw)
}

// ParseWebhookEvents parses a webhook payload and expands FBZ episodes_digest
// events into one library.new Event per episode so they enter the normal
// episode debounce aggregator.
func ParseWebhookEvents(body []byte) ([]*Event, error) {
	trimmed := strings.TrimSpace(string(body))
	if trimmed == "" {
		return nil, errors.New("notify: empty webhook payload")
	}

	raw := make(map[string]any)
	if err := json.Unmarshal([]byte(trimmed), &raw); err != nil {
		return nil, fmt.Errorf("notify: invalid webhook JSON: %w", err)
	}

	ev, err := parseWebhookRaw(raw)
	if err != nil {
		return nil, err
	}
	if isFBZEnvelope(raw) && fbzRawEvent(raw) == "media.library.digest" {
		meta := nestedMapCI(raw, "metadata", "Metadata")
		if fbzDigestKind(meta) == "episodes_digest" {
			topTitle := firstStringCI(raw, "Title", "title", "subject")
			entries := extractFBZEpisodes(meta, topTitle)
			if len(entries) > 0 {
				events := make([]*Event, 0, len(entries))
				for _, entry := range entries {
					expanded := *ev
					applyFBZEpisodeEvent(&expanded, meta, topTitle, entry)
					expanded.EventType = EventLibraryNew
					expanded.EpisodeNumber = entry.episode
					events = append(events, &expanded)
				}
				return events, nil
			}
		}
	}
	return []*Event{ev}, nil
}

func parseWebhookRaw(raw map[string]any) (*Event, error) {
	ev := &Event{
		Timestamp: time.Now().UTC(),
		Raw:       raw,
	}

	rawEventType := firstStringCI(raw, "Event", "event", "event_type", "type")
	ev.EventType = normalizeEventType(rawEventType)
	ev.Source = detectSource(raw, ev.EventType)
	ev.Title = firstStringCI(raw, "Title", "title", "subject")
	ev.Description = firstStringCI(raw, "Description", "description", "text", "message", "body")
	ev.TMDBID = firstInt64CI(raw, "tmdb_id", "tmdbId")
	ev.PosterURL = firstStringCI(raw, "PosterUrl", "poster_url", "image", "picurl")

	if srv := nestedMapCI(raw, "Server", "server"); srv != nil {
		ev.ServerName = firstStringCI(srv, "Name", "name")
		ev.ServerID = firstStringCI(srv, "Id", "id")
	}
	if user := nestedMapCI(raw, "User", "user"); user != nil {
		ev.UserName = firstStringCI(user, "Name", "name")
		ev.UserID = firstStringCI(user, "Id", "id")
	}
	if sess := nestedMapCI(raw, "Session", "session"); sess != nil {
		ev.DeviceName = firstStringCI(sess, "DeviceName", "device_name")
		ev.ClientName = firstStringCI(sess, "Client", "client")
		ev.IPAddress = firstStringCI(sess, "RemoteEndPoint", "remote_end_point", "ip")
	}
	if pb := nestedMapCI(raw, "PlaybackInfo", "playback_info"); pb != nil {
		if b, ok := firstBoolCI(pb, "PlayedToCompletion", "played_to_completion"); ok {
			ev.PlayedToCompletion = b
		}
		ev.PositionTicks = firstInt64CI(pb, "PositionTicks", "position_ticks")
	}

	if item := nestedMapCI(raw, "Item", "item"); item != nil {
		ev.ItemID = firstStringCI(item, "Id", "id")
		ev.ItemName = firstStringCI(item, "Name", "name")
		ev.ItemType = firstStringCI(item, "Type", "type")
		ev.SeriesID = firstStringCI(item, "SeriesId", "series_id")
		ev.SeriesName = firstStringCI(item, "SeriesName", "series_name")
		ev.SeasonNumber = firstIntCI(item, "ParentIndexNumber", "season_number", "season")
		ev.SeasonKnown = explicitZero(item, "ParentIndexNumber", "season_number", "season")
		ev.EpisodeNumber = firstIntCI(item, "IndexNumber", "episode_number", "episode")
		ev.ProductionYear = firstIntCI(item, "ProductionYear", "production_year", "year")
		ev.CommunityRating = firstFloat64CI(item, "CommunityRating", "community_rating", "rating")
		ev.RunTimeTicks = firstInt64CI(item, "RunTimeTicks", "run_time_ticks")
		ev.Overview = firstStringCI(item, "Overview", "overview")
		ev.Path = firstStringCI(item, "Path", "path")
		ev.LibraryID = firstStringCI(item, "LibraryId", "library_id", "ParentLibraryId", "parent_library_id")
		ev.LibraryName = firstStringCI(item, "LibraryName", "library_name")
	}

	// Allow top-level library_id / library_name overrides as used by some plugins and tests.
	if ev.LibraryID == "" {
		ev.LibraryID = firstStringCI(raw, "LibraryId", "library_id", "ParentId", "parent_id")
	}
	if ev.LibraryName == "" {
		ev.LibraryName = firstStringCI(raw, "LibraryName", "library_name")
	}
	if ev.Path == "" {
		ev.Path = firstStringCI(raw, "Path", "path")
	}
	if isFBZEnvelope(raw) {
		applyFBZWebhook(raw, ev)
	}
	if ev.Title == "" {
		if ev.SeriesName != "" && ev.IsEpisode() {
			ev.Title = fmt.Sprintf("%s %s", ev.SeriesName, ev.EpisodeCode())
		} else if ev.ItemName != "" {
			ev.Title = ev.ItemName
		} else {
			ev.Title = ev.EventType
		}
	}
	if ev.EventType == "" {
		if ev.Source == SourceMoviePilot {
			ev.EventType = EventMoviePilot
		} else {
			ev.EventType = EventSystem
		}
	}

	return ev, nil
}

func isFBZEnvelope(raw map[string]any) bool {
	meta := nestedMapCI(raw, "metadata", "Metadata")
	if meta == nil {
		return false
	}
	if strings.TrimSpace(firstStringCI(raw, "specVersion", "spec_version")) != "" {
		return true
	}
	eventType := fbzRawEvent(raw)
	switch {
	case strings.HasPrefix(eventType, "media."),
		strings.HasPrefix(eventType, "library.scan."),
		strings.HasPrefix(eventType, "hosting.request."),
		eventType == "playback.started",
		eventType == "playback.stopped",
		eventType == "user.login",
		strings.HasPrefix(eventType, "security.login."):
		return true
	default:
		return false
	}
}

func fbzRawEvent(raw map[string]any) string {
	return strings.ToLower(strings.TrimSpace(firstStringCI(raw, "event", "event_type", "type")))
}

func fbzDigestKind(meta map[string]any) string {
	return strings.ToLower(strings.TrimSpace(firstStringCI(meta, "kind", "Kind")))
}

func applyFBZWebhook(raw map[string]any, ev *Event) {
	meta := nestedMapCI(raw, "metadata", "Metadata")
	if meta == nil {
		return
	}
	eventType := fbzRawEvent(raw)
	topTitle := firstStringCI(raw, "Title", "title", "subject")

	ev.Source = SourceEmby
	if id := firstInt64CI(meta, "tmdb_id", "tmdbId"); id > 0 {
		ev.TMDBID = id
	}
	ev.LibraryName = firstStringCI(meta, "libraryName", "library_name")
	// FBZ uses numeric virtual-folder IDs here. MediaHub expects UUIDs so
	// resolveEventLibrary can fill the real UUID via mediaLookup instead.
	if libID := firstStringCI(meta, "libraryId", "library_id"); strings.Contains(libID, "-") {
		ev.LibraryID = libID
	}
	ev.ProductionYear = firstIntCI(meta, "year", "productionYear", "production_year")
	ev.CommunityRating = firstFloat64CI(meta, "rating", "communityRating", "community_rating")
	ev.Overview = firstStringCI(meta, "overview")
	ev.PosterURL = firstStringCI(meta, "imageUrl", "image_url", "posterUrl", "poster_url")
	if ts := firstInt64CI(raw, "timestamp", "Timestamp"); ts > 0 {
		ev.Timestamp = time.Unix(ts, 0).UTC()
	}

	switch eventType {
	case "media.movie.added":
		ev.EventType = EventLibraryNew
		ev.ItemType = "Movie"
		ev.ItemID = firstNonEmpty(
			firstStringCI(meta, "itemId", "item_id"),
			extractUUIDFromImagePath(firstStringCI(meta, "imagePath", "image_path")),
		)
		ev.ItemName = firstNonEmpty(
			firstStringCI(meta, "displayTitle", "display_title"),
			firstStringCI(meta, "title"),
			stripBrackets(topTitle),
		)

	case "media.episode.added":
		ev.EventType = EventLibraryNew
		entries := extractFBZEpisodes(meta, topTitle)
		if len(entries) > 0 {
			applyFBZEpisodeEvent(ev, meta, topTitle, entries[0])
			if len(entries) > 1 {
				ev.EpisodeNumber = 0
			}
		} else {
			itemIDs := stringSliceCI(meta, "itemIds", "item_ids")
			applyFBZEpisodeEvent(ev, meta, topTitle, fbzEpisodeEntry{
				season: firstIntCI(meta, "seasonNumber", "season_number"),
				itemID: firstNonEmpty(stringAt(itemIDs, 0), firstStringCI(meta, "itemId", "item_id")),
			})
		}

	case "media.library.digest":
		switch fbzDigestKind(meta) {
		case "episodes_digest":
			ev.EventType = EventLibraryNew
			entries := extractFBZEpisodes(meta, topTitle)
			if len(entries) > 0 {
				applyFBZEpisodeEvent(ev, meta, topTitle, entries[0])
			} else {
				applyFBZEpisodeEvent(ev, meta, topTitle, fbzEpisodeEntry{
					season: firstIntCI(meta, "seasonNumber", "season_number"),
				})
			}
		case "series_batch_digest":
			ev.EventType = EventFBZSeriesBatchDigest
		default:
			ev.EventType = EventFBZLibraryDigest
		}

	case "media.item.deleted":
		ev.EventType = EventItemDeleted
		ev.FBZDelete = true
		ev.ItemID = firstNonEmpty(
			firstStringCI(meta, "itemId", "item_id"),
			extractUUIDFromImagePath(firstStringCI(meta, "imagePath", "image_path")),
		)
		ev.ItemName = firstNonEmpty(firstStringCI(meta, "displayTitle", "display_title"), firstStringCI(meta, "title"), stripBrackets(topTitle))
		ev.UserName = firstNonEmpty(firstStringCI(meta, "source"), firstStringCI(meta, "username"), ev.UserName)
		ev.DeleteSummary = firstStringCI(meta, "deleteSummary", "delete_summary")
		ev.PurgedFiles = firstIntCI(meta, "purgedFiles", "purged_files")
		ev.EventTimeText = firstStringCI(meta, "eventTime", "event_time")
		kind := strings.ToLower(firstStringCI(meta, "kind"))
		isWashFlag, _ := firstBoolCI(meta, "isWash", "is_wash")
		ev.IsWash = isWashFlag ||
			kind == "media_washed" ||
			strings.Contains(topTitle, "洗版替换") ||
			strings.Contains(ev.ItemName, "洗版替换")
		ev.OldFiles = parseFBZDeletedBulletFiles(firstStringCI(raw, "message", "Message", "description", "Description"))

	case "playback.started":
		ev.EventType = EventPlaybackStart
		ev.ItemID = firstStringCI(meta, "itemId", "item_id")
		ev.ItemName = firstNonEmpty(firstStringCI(meta, "displayTitle", "display_title"), firstStringCI(meta, "title"), stripBrackets(topTitle))

	case "playback.stopped":
		ev.EventType = EventPlaybackStop
		ev.ItemID = firstStringCI(meta, "itemId", "item_id")
		ev.ItemName = firstNonEmpty(firstStringCI(meta, "displayTitle", "display_title"), firstStringCI(meta, "title"), stripBrackets(topTitle))

	case EventFBZRequestCreated, EventFBZRequestApproved, EventFBZRequestFulfilled, EventFBZRequestRejected:
		ev.EventType = eventType
		ev.ItemID = firstStringCI(meta, "requestId", "request_id", "id")
		ev.ItemName = firstNonEmpty(
			firstStringCI(meta, "displayTitle", "display_title"),
			firstStringCI(meta, "title"),
			stripBrackets(topTitle),
		)

	case "user.login":
		ev.EventType = EventUserAuthenticated

	case "notification.test":
		ev.EventType = EventSystemNotificationTest

	default:
		ev.EventType = normalizeEventType(eventType)
	}
}

type fbzEpisodeEntry struct {
	seasonKnown bool
	season      int
	episode     int
	itemID      string
}

var (
	fbzDedupeEpisodeRe       = regexp.MustCompile(`(?i)s(\d+)e(\d+)`)
	fbzTrailingEpisodeCodeRe = regexp.MustCompile(`(?i)\s+s\d+e\d+$`)
)

var (
	fbzRangeWithSeasonRe = regexp.MustCompile(`^S(\d+)E(\d+)-S?(\d+)E(\d+)$`)
	fbzRangeSameSeasonRe = regexp.MustCompile(`^S(\d+)E(\d+)-E?(\d+)$`)
	fbzSingleSeasonRe    = regexp.MustCompile(`^S(\d+)E(\d+)$`)
	fbzRangeNoSeasonRe   = regexp.MustCompile(`^E(\d+)-E?(\d+)$`)
	fbzSingleNoSeasonRe  = regexp.MustCompile(`^E(\d+)$`)
)

func extractFBZEpisodes(meta map[string]any, fallbackTexts ...string) []fbzEpisodeEntry {
	if meta == nil {
		return nil
	}
	itemIDs := stringSliceCI(meta, "itemIds", "item_ids")
	fallbackItemID := firstNonEmpty(stringAt(itemIDs, 0), firstStringCI(meta, "itemId", "item_id"))
	dedupeKeys := stringSliceCI(meta, "dedupeKeys", "dedupe_keys")
	defaultSeason := firstIntCI(meta, "seasonNumber", "season_number")

	entries := make([]fbzEpisodeEntry, 0, len(dedupeKeys))
	for i, key := range dedupeKeys {
		m := fbzDedupeEpisodeRe.FindStringSubmatch(key)
		if len(m) != 3 {
			continue
		}
		season, _ := strconv.Atoi(m[1])
		episode, _ := strconv.Atoi(m[2])
		entries = append(entries, fbzEpisodeEntry{
			season: season, seasonKnown: true,
			episode: episode,
			itemID:  stringAt(itemIDs, i),
		})
	}
	if len(entries) > 0 {
		return entries
	}

	episodeRange := firstStringCI(meta, "episodeRange", "episode_range")
	if episodeRange != "" {
		numbers := parseFBZEpisodeRange(defaultSeason, episodeRange)
		if len(numbers) > 0 {
			entries = make([]fbzEpisodeEntry, 0, len(numbers))
			for i, entry := range numbers {
				entry.itemID = stringAt(itemIDs, i)
				entries = append(entries, entry)
			}
			return entries
		}
	}

	if epNum := firstIntCI(meta, "episodeNumber", "episode_number"); epNum > 0 {
		return []fbzEpisodeEntry{{
			season:      defaultSeason,
			seasonKnown: explicitZero(meta, "seasonNumber", "season_number") || defaultSeason > 0,
			episode:     epNum,
			itemID:      fallbackItemID,
		}}
	}

	candidates := make([]string, 0, 2+len(fallbackTexts))
	candidates = append(candidates,
		firstStringCI(meta, "displayTitle", "display_title"),
		firstStringCI(meta, "title"),
	)
	candidates = append(candidates, fallbackTexts...)
	for _, text := range candidates {
		m := fbzDedupeEpisodeRe.FindStringSubmatch(text)
		if len(m) != 3 {
			continue
		}
		season, _ := strconv.Atoi(m[1])
		episode, _ := strconv.Atoi(m[2])
		if episode <= 0 {
			continue
		}
		return []fbzEpisodeEntry{{
			season:      season,
			seasonKnown: true,
			episode:     episode,
			itemID:      fallbackItemID,
		}}
	}

	if len(itemIDs) > 0 || defaultSeason > 0 {
		return []fbzEpisodeEntry{{
			season: defaultSeason,
			itemID: fallbackItemID,
		}}
	}
	return nil
}

func parseFBZEpisodeRange(defaultSeason int, raw string) []fbzEpisodeEntry {
	s := strings.ToUpper(strings.TrimSpace(raw))
	s = strings.NewReplacer("–", "-", "—", "-", " ", "").Replace(s)

	if m := fbzRangeWithSeasonRe.FindStringSubmatch(s); len(m) == 5 {
		season, _ := strconv.Atoi(m[1])
		start, _ := strconv.Atoi(m[2])
		end, _ := strconv.Atoi(m[4])
		return episodeEntries(season, start, end, true)
	}
	if m := fbzRangeSameSeasonRe.FindStringSubmatch(s); len(m) == 4 {
		season, _ := strconv.Atoi(m[1])
		start, _ := strconv.Atoi(m[2])
		end, _ := strconv.Atoi(m[3])
		return episodeEntries(season, start, end, true)
	}
	if m := fbzSingleSeasonRe.FindStringSubmatch(s); len(m) == 3 {
		season, _ := strconv.Atoi(m[1])
		episode, _ := strconv.Atoi(m[2])
		return []fbzEpisodeEntry{{season: season, seasonKnown: true, episode: episode}}
	}
	if m := fbzRangeNoSeasonRe.FindStringSubmatch(s); len(m) == 3 {
		season := defaultSeason
		start, _ := strconv.Atoi(m[1])
		end, _ := strconv.Atoi(m[2])
		return episodeEntries(season, start, end, false)
	}
	if m := fbzSingleNoSeasonRe.FindStringSubmatch(s); len(m) == 2 {
		episode, _ := strconv.Atoi(m[1])
		return []fbzEpisodeEntry{{season: defaultSeason, episode: episode}}
	}
	return nil
}

func episodeEntries(season, start, end int, seasonKnown bool) []fbzEpisodeEntry {
	if start <= 0 || end < start {
		return nil
	}
	entries := make([]fbzEpisodeEntry, 0, end-start+1)
	for ep := start; ep <= end; ep++ {
		entries = append(entries, fbzEpisodeEntry{season: season, seasonKnown: seasonKnown, episode: ep})
	}
	return entries
}

func applyFBZEpisodeEvent(ev *Event, meta map[string]any, topTitle string, entry fbzEpisodeEntry) {
	ev.ItemType = "Episode"
	ev.SeriesID = firstNonEmpty(
		firstStringCI(meta, "seriesPublicId", "series_public_id"),
		extractUUIDFromImagePath(firstStringCI(meta, "imagePath", "image_path")),
	)
	seriesTitle := firstStringCI(meta, "seriesTitle", "series_title")
	displayTitle := firstStringCI(meta, "displayTitle", "display_title")
	if seriesTitle != "" {
		ev.SeriesName = seriesTitle
	} else {
		fallbackName := firstNonEmpty(displayTitle, stripBrackets(topTitle))
		if stripped := strings.TrimSpace(fbzTrailingEpisodeCodeRe.ReplaceAllString(fallbackName, "")); stripped != "" {
			fallbackName = stripped
		}
		ev.SeriesName = fallbackName
	}
	ev.ItemName = firstNonEmpty(
		displayTitle,
		seriesTitle,
		stripBrackets(topTitle),
	)
	ev.SeasonNumber = entry.season
	ev.SeasonKnown = explicitZero(meta, "seasonNumber", "season_number") || entry.seasonKnown
	ev.EpisodeNumber = entry.episode
	ev.ItemID = entry.itemID
	if ev.Title == "" {
		ev.Title = firstNonEmpty(topTitle, ev.SeriesName)
	}
}

func extractUUIDFromImagePath(imagePath string) string {
	imagePath = strings.TrimSpace(imagePath)
	if imagePath == "" {
		return ""
	}
	parts := strings.Split(imagePath, "/")
	for i, part := range parts {
		if strings.EqualFold(part, "Items") && i+1 < len(parts) {
			candidate := strings.TrimSpace(parts[i+1])
			if strings.Contains(candidate, "-") {
				return candidate
			}
		}
	}
	return ""
}

func stringSliceCI(m map[string]any, keys ...string) []string {
	for _, key := range keys {
		v, ok := lookupCI(m, key)
		if !ok || v == nil {
			continue
		}
		items, ok := v.([]any)
		if !ok {
			continue
		}
		out := make([]string, 0, len(items))
		for _, item := range items {
			if s, ok := item.(string); ok {
				out = append(out, strings.TrimSpace(s))
			}
		}
		return out
	}
	return nil
}

func stringAt(items []string, idx int) string {
	if idx >= 0 && idx < len(items) {
		return items[idx]
	}
	if len(items) > 0 {
		return items[0]
	}
	return ""
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func stripBrackets(title string) string {
	title = strings.TrimSpace(title)
	title = strings.ReplaceAll(title, "《", "")
	title = strings.ReplaceAll(title, "》", "")
	title = strings.TrimSpace(title)
	for {
		trimmed := strings.TrimSpace(title)
		open := strings.LastIndex(trimmed, "(")
		if open < 0 || !strings.HasSuffix(trimmed, ")") {
			break
		}
		year := strings.TrimSpace(trimmed[open+1 : len(trimmed)-1])
		if _, err := strconv.Atoi(year); err != nil {
			break
		}
		title = strings.TrimSpace(trimmed[:open])
	}
	return title
}

func normalizeEventType(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	switch s {
	case "library.new", "item.added":
		return EventLibraryNew
	case "playback.start":
		return EventPlaybackStart
	case "playback.stop":
		return EventPlaybackStop
	case "system.notificationtest", "notification.test":
		return EventSystemNotificationTest
	case "item.deleted", "library.deleted":
		return EventItemDeleted
	default:
		return s
	}
}

func detectSource(raw map[string]any, eventType string) string {
	if explicit := strings.ToLower(firstStringCI(raw, "source", "Source")); explicit != "" {
		return explicit
	}
	if nestedMapCI(raw, "Item", "item") != nil || nestedMapCI(raw, "Server", "server") != nil ||
		strings.HasPrefix(eventType, "library.") || strings.HasPrefix(eventType, "playback.") ||
		strings.HasPrefix(eventType, "system.notification") || strings.HasPrefix(eventType, "item.") {
		return SourceEmby
	}
	if strings.HasPrefix(eventType, "moviepilot") || firstStringCI(raw, "mtype", "download_hash", "torrent_name") != "" {
		return SourceMoviePilot
	}
	return SourceSystem
}

func nestedMapCI(m map[string]any, keys ...string) map[string]any {
	for _, k := range keys {
		if v, ok := lookupCI(m, k); ok {
			if sub, ok := v.(map[string]any); ok {
				return sub
			}
		}
	}
	return nil
}

func firstStringCI(m map[string]any, keys ...string) string {
	for _, k := range keys {
		v, ok := lookupCI(m, k)
		if !ok || v == nil {
			continue
		}
		switch val := v.(type) {
		case string:
			if s := strings.TrimSpace(val); s != "" {
				return s
			}
		case float64:
			return strconv.FormatInt(int64(val), 10)
		}
	}
	return ""
}

func firstIntCI(m map[string]any, keys ...string) int {
	for _, k := range keys {
		v, ok := lookupCI(m, k)
		if !ok || v == nil {
			continue
		}
		switch val := v.(type) {
		case float64:
			return int(val)
		case int:
			return val
		case string:
			if n, err := strconv.Atoi(strings.TrimSpace(val)); err == nil {
				return n
			}
		}
	}
	return 0
}

func firstInt64CI(m map[string]any, keys ...string) int64 {
	for _, k := range keys {
		v, ok := lookupCI(m, k)
		if !ok || v == nil {
			continue
		}
		switch val := v.(type) {
		case float64:
			return int64(val)
		case int64:
			return val
		case int:
			return int64(val)
		case string:
			if n, err := strconv.ParseInt(strings.TrimSpace(val), 10, 64); err == nil {
				return n
			}
		}
	}
	return 0
}

func firstFloat64CI(m map[string]any, keys ...string) float64 {
	for _, k := range keys {
		v, ok := lookupCI(m, k)
		if !ok || v == nil {
			continue
		}
		switch val := v.(type) {
		case float64:
			return val
		case int:
			return float64(val)
		case string:
			if f, err := strconv.ParseFloat(strings.TrimSpace(val), 64); err == nil {
				return f
			}
		}
	}
	return 0
}

func firstBoolCI(m map[string]any, keys ...string) (bool, bool) {
	for _, k := range keys {
		v, ok := lookupCI(m, k)
		if !ok || v == nil {
			continue
		}
		switch val := v.(type) {
		case bool:
			return val, true
		case string:
			if b, err := strconv.ParseBool(strings.TrimSpace(val)); err == nil {
				return b, true
			}
		}
	}
	return false, false
}

func explicitZero(m map[string]any, keys ...string) bool {
	for _, key := range keys {
		if value, ok := lookupCI(m, key); ok && value != nil {
			return fmt.Sprint(value) == "0"
		}
	}
	return false
}

func lookupCI(m map[string]any, key string) (any, bool) {
	if v, ok := m[key]; ok {
		return v, true
	}
	for k, v := range m {
		if strings.EqualFold(k, key) {
			return v, true
		}
	}
	return nil, false
}
