package sysops

import (
	"context"
	"net/http"
	"strings"
)

// RecordScrapeEvent records an Emby scrape event into telemetry.db emby_scrape_events
// and automatically evicts expired events older than the 30-day TTL.
func (s *Service) RecordScrapeEvent(ctx context.Context, input ScrapeEventInput) (ScrapeEvent, int64, error) {
	return s.store.InsertScrapeEvent(ctx, input, defaultScrapeTTLDays)
}

// PruneScrapeHistory removes emby_scrape_events older than retentionDays (defaults to 30).
func (s *Service) PruneScrapeHistory(ctx context.Context, retentionDays int) (int64, error) {
	return s.store.PruneScrapeEvents(ctx, retentionDays)
}

// ListScrapeEvents queries paginated scrape history events from telemetry.db.
func (s *Service) ListScrapeEvents(ctx context.Context, f ScrapeHistoryFilter) (ScrapeHistoryListResponse, error) {
	return s.store.ListScrapeEvents(ctx, f)
}

// GetScrapeSummary aggregates summary stats over telemetry.db emby_scrape_events.
func (s *Service) GetScrapeSummary(ctx context.Context) (ScrapeSummaryResponse, error) {
	return s.store.GetScrapeSummary(ctx)
}

func (s *Service) handleListScrapeEvents(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	f := ScrapeHistoryFilter{
		ItemKey:   strings.TrimSpace(q.Get("item_key")),
		EventType: strings.TrimSpace(q.Get("event_type")),
		Since:     strings.TrimSpace(q.Get("since")),
		Query:     firstNonEmpty(q.Get("q"), q.Get("search")),
		Limit:     parseIntQuery(r, "limit", defaultPageLimit),
		Offset:    parseIntQuery(r, "offset", 0),
	}
	res, err := s.ListScrapeEvents(r.Context(), f)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Service) handleScrapeSummary(w http.ResponseWriter, r *http.Request) {
	res, err := s.GetScrapeSummary(r.Context())
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Service) handleRecordScrapeEvent(w http.ResponseWriter, r *http.Request) {
	var req ScrapeEventInput
	if err := decodeRequiredJSON(r, &req); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	ev, pruned, err := s.RecordScrapeEvent(r.Context(), req)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":       "success",
		"event":        ev,
		"pruned_count": pruned,
	})
}
