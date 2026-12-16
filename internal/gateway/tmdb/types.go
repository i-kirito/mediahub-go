package tmdb

import (
	"fmt"
	"net/url"
	"strings"

	"mediahub-go/internal/platform/logx"
)

// APIError represents a non-2xx HTTP response returned by TMDB.
// Secrets such as api_key are always redacted in Error().
type APIError struct {
	StatusCode    int
	TMDBStatus    int
	Method        string
	Path          string
	StatusMessage string
	apiKey        string
}

func (e *APIError) Error() string {
	msg := strings.TrimSpace(e.StatusMessage)
	if e.apiKey != "" {
		msg = strings.ReplaceAll(msg, e.apiKey, logx.RedactedValue)
		msg = strings.ReplaceAll(msg, url.QueryEscape(e.apiKey), logx.RedactedValue)
	}
	msg = logx.RedactInlineSecrets(msg)
	if len(msg) > 256 {
		msg = msg[:256] + "..."
	}
	if msg == "" {
		return fmt.Sprintf("tmdb %s %s: status %d", e.Method, e.Path, e.StatusCode)
	}
	return fmt.Sprintf("tmdb %s %s: status %d (code %d): %s", e.Method, e.Path, e.StatusCode, e.TMDBStatus, msg)
}

// Genre represents a TMDB movie or TV genre.
type Genre struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
}

// SearchItem represents a single movie, TV show, or person entry in TMDB search results.
type SearchItem struct {
	ID               int     `json:"id"`
	MediaType        string  `json:"media_type,omitempty"`
	Title            string  `json:"title,omitempty"`
	OriginalTitle    string  `json:"original_title,omitempty"`
	Name             string  `json:"name,omitempty"`
	OriginalName     string  `json:"original_name,omitempty"`
	Overview         string  `json:"overview,omitempty"`
	PosterPath       string  `json:"poster_path,omitempty"`
	BackdropPath     string  `json:"backdrop_path,omitempty"`
	ReleaseDate      string  `json:"release_date,omitempty"`
	FirstAirDate     string  `json:"first_air_date,omitempty"`
	OriginalLanguage string  `json:"original_language,omitempty"`
	VoteAverage      float64 `json:"vote_average,omitempty"`
	VoteCount        int     `json:"vote_count,omitempty"`
	Popularity       float64 `json:"popularity,omitempty"`
	GenreIDs         []int   `json:"genre_ids,omitempty"`
}

// DisplayTitle returns the best localized title across movie/TV fields.
func (s SearchItem) DisplayTitle() string {
	if t := strings.TrimSpace(s.Title); t != "" {
		return t
	}
	if n := strings.TrimSpace(s.Name); n != "" {
		return n
	}
	if t := strings.TrimSpace(s.OriginalTitle); t != "" {
		return t
	}
	return strings.TrimSpace(s.OriginalName)
}

// SearchResponse mirrors TMDB /search/multi, /search/movie, and /search/tv paginated responses.
type SearchResponse struct {
	Page         int          `json:"page"`
	TotalPages   int          `json:"total_pages"`
	TotalResults int          `json:"total_results"`
	Results      []SearchItem `json:"results"`
}

// MovieDetail mirrors TMDB /movie/{movie_id}.
type MovieDetail struct {
	ID               int     `json:"id"`
	IMDbID           string  `json:"imdb_id,omitempty"`
	Title            string  `json:"title"`
	OriginalTitle    string  `json:"original_title"`
	Overview         string  `json:"overview"`
	PosterPath       string  `json:"poster_path"`
	BackdropPath     string  `json:"backdrop_path"`
	ReleaseDate      string  `json:"release_date"`
	Runtime          int     `json:"runtime"`
	Status           string  `json:"status"`
	OriginalLanguage string  `json:"original_language"`
	VoteAverage      float64 `json:"vote_average"`
	VoteCount        int     `json:"vote_count"`
	Genres           []Genre `json:"genres,omitempty"`
	Tagline          string  `json:"tagline,omitempty"`
}

// SeasonSummary represents a season summary entry inside TVDetail.
type SeasonSummary struct {
	ID           int    `json:"id"`
	Name         string `json:"name"`
	Overview     string `json:"overview"`
	PosterPath   string `json:"poster_path"`
	AirDate      string `json:"air_date"`
	SeasonNumber int    `json:"season_number"`
	EpisodeCount int    `json:"episode_count"`
}

// TVDetail mirrors TMDB /tv/{tv_id}.
type TVDetail struct {
	ID               int             `json:"id"`
	Name             string          `json:"name"`
	OriginalName     string          `json:"original_name"`
	Overview         string          `json:"overview"`
	PosterPath       string          `json:"poster_path"`
	BackdropPath     string          `json:"backdrop_path"`
	FirstAirDate     string          `json:"first_air_date"`
	LastAirDate      string          `json:"last_air_date"`
	NumberOfSeasons  int             `json:"number_of_seasons"`
	NumberOfEpisodes int             `json:"number_of_episodes"`
	Status           string          `json:"status"`
	OriginalLanguage string          `json:"original_language"`
	VoteAverage      float64         `json:"vote_average"`
	VoteCount        int             `json:"vote_count"`
	Genres           []Genre         `json:"genres,omitempty"`
	Seasons          []SeasonSummary `json:"seasons,omitempty"`
}

// Episode represents a single episode inside TVSeasonDetail.
type Episode struct {
	ID            int     `json:"id"`
	Name          string  `json:"name"`
	Overview      string  `json:"overview"`
	AirDate       string  `json:"air_date"`
	SeasonNumber  int     `json:"season_number"`
	EpisodeNumber int     `json:"episode_number"`
	Runtime       int     `json:"runtime"`
	StillPath     string  `json:"still_path"`
	VoteAverage   float64 `json:"vote_average"`
}

// TVSeasonDetail mirrors TMDB /tv/{tv_id}/season/{season_number}.
type TVSeasonDetail struct {
	ID           int       `json:"id"`
	Name         string    `json:"name"`
	Overview     string    `json:"overview"`
	PosterPath   string    `json:"poster_path"`
	AirDate      string    `json:"air_date"`
	SeasonNumber int       `json:"season_number"`
	Episodes     []Episode `json:"episodes,omitempty"`
}
