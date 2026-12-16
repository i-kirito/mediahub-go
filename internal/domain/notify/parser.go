package notify

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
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
	ItemID             string         `json:"item_id,omitempty"`
	ItemName           string         `json:"item_name,omitempty"`
	ItemType           string         `json:"item_type,omitempty"`
	SeriesID           string         `json:"series_id,omitempty"`
	SeriesName         string         `json:"series_name,omitempty"`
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

	ev := &Event{
		Timestamp: time.Now().UTC(),
		Raw:       raw,
	}

	rawEventType := firstStringCI(raw, "Event", "event", "event_type", "type")
	ev.EventType = normalizeEventType(rawEventType)
	ev.Source = detectSource(raw, ev.EventType)
	ev.Title = firstStringCI(raw, "Title", "title", "subject")
	ev.Description = firstStringCI(raw, "Description", "description", "text", "message", "body")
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
