package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"mediahub-go/internal/domain/auth"
	"mediahub-go/internal/gateway/emby"
	"mediahub-go/internal/platform/config"
	"mediahub-go/internal/platform/db"
	"mediahub-go/migrations"
)

func TestHandleLibraryOpenFBZResolvesEpisodeAndStaleID(t *testing.T) {
	embySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		w.Header().Set("Content-Type", "application/json")
		if ids := q.Get("Ids"); ids != "" {
			switch ids {
			case "live-ep-1":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"Items": []map[string]any{
						{"Id": "live-ep-1", "Name": "第 1 集", "Type": "Episode", "SeriesId": "live-series-99"},
					},
				})
				return
			case "live-movie-2":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"Items": []map[string]any{
						{"Id": "live-movie-2", "Name": "Dune", "Type": "Movie"},
					},
				})
				return
			default:
				_ = json.NewEncoder(w).Encode(map[string]any{"Items": []any{}})
				return
			}
		}
		if term := q.Get("SearchTerm"); term != "" {
			switch term {
			case "火影忍者":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"Items": []map[string]any{
						{"Id": "wrong-movie", "Name": "火影忍者剧场版", "Type": "Movie", "ProviderIds": map[string]string{"Tmdb": "17581"}},
						{"Id": "live-naruto-series", "Name": "火影忍者", "Type": "Series", "ProviderIds": map[string]string{"Tmdb": "46260"}},
					},
				})
				return
			case "聊斋艳谭之月宫宝盒":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"Items": []map[string]any{
						{"Id": "live-movie-liaozhai", "Name": "聊斋艳谭之月宫宝盒", "Type": "Movie", "ProviderIds": map[string]string{"Tmdb": "1551947"}},
					},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"Items": []any{}})
			return
		}
		http.NotFound(w, r)
	}))
	defer embySrv.Close()

	embyClient, err := emby.NewClientWithOptions(emby.Options{
		BaseURL: embySrv.URL,
		APIKey:  "test-key",
	})
	if err != nil {
		t.Fatalf("emby client: %v", err)
	}
	tpl := NewTemplateEngine(TemplateEngineOptions{
		EmbyLinkBase:  "https://fbz.other.test",
		EmbyLinkStyle: "fbz",
	})
	h := newProxyPWAHandler(Dependencies{
		Emby:      embyClient,
		Templates: tpl,
	})
	r := chi.NewRouter()
	h.mountAdminRoutes(r)

	t.Run("live episode redirects to parent series /tv/ with host-aware apex", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/library/open/live-ep-1?media_type=Episode", nil)
		req.Host = "mh.example.org"
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusFound {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
		if got, want := rec.Header().Get("Location"), "https://fbz.example.org/tv/live-series-99"; got != want {
			t.Fatalf("Location=%q want %q", got, want)
		}
	})

	t.Run("live movie redirects to /movie/", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/library/open/live-movie-2?media_type=Movie", nil)
		req.Host = "mh.example.org"
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusFound {
			t.Fatalf("status=%d", rec.Code)
		}
		if got, want := rec.Header().Get("Location"), "https://fbz.example.org/movie/live-movie-2"; got != want {
			t.Fatalf("Location=%q want %q", got, want)
		}
	})

	t.Run("stale UUID resolves live series by TMDB + name", func(t *testing.T) {
		u := "/api/library/open/stale-old-uuid?name=" + url.QueryEscape("火影忍者") + "&tmdb_id=46260&media_type=Episode"
		req := httptest.NewRequest(http.MethodGet, u, nil)
		req.Host = "mh.example.org"
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusFound {
			t.Fatalf("status=%d", rec.Code)
		}
		if got, want := rec.Header().Get("Location"), "https://fbz.example.org/tv/live-naruto-series"; got != want {
			t.Fatalf("Location=%q want %q", got, want)
		}
	})

	t.Run("resolve sentinel jumps directly to live series detail without GetItemDetail", func(t *testing.T) {
		u := "/api/library/open/resolve?name=" + url.QueryEscape("火影忍者") + "&tmdb_id=46260&media_type=tv"
		req := httptest.NewRequest(http.MethodGet, u, nil)
		req.Host = "mh.example.org"
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusFound {
			t.Fatalf("status=%d", rec.Code)
		}
		if got, want := rec.Header().Get("Location"), "https://fbz.example.org/tv/live-naruto-series"; got != want {
			t.Fatalf("Location=%q want %q", got, want)
		}
	})

	t.Run("admin jump does not false-block movie titles", func(t *testing.T) {
		u := "/api/library/open/stale-old-movie?name=" + url.QueryEscape("聊斋艳谭之月宫宝盒") + "&tmdb_id=1551947&media_type=Movie"
		req := httptest.NewRequest(http.MethodGet, u, nil)
		req.Host = "mh.example.org"
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusFound {
			t.Fatalf("status=%d", rec.Code)
		}
		if got, want := rec.Header().Get("Location"), "https://fbz.example.org/movie/live-movie-liaozhai"; got != want {
			t.Fatalf("Location=%q want %q", got, want)
		}
	})

	t.Run("missing item falls back to FBZ search instead of dead 404", func(t *testing.T) {
		u := "/api/library/open/deleted-uuid?name=" + url.QueryEscape("已删除电影") + "&media_type=Movie"
		req := httptest.NewRequest(http.MethodGet, u, nil)
		req.Host = "mh.example.org"
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusFound {
			t.Fatalf("status=%d", rec.Code)
		}
		loc := rec.Header().Get("Location")
		if !strings.HasPrefix(loc, "https://fbz.example.org/search?q=") {
			t.Fatalf("expected FBZ search fallback, got %q", loc)
		}
	})
}

func TestHandleLibraryImageAdminFallbackAllowsNormalLibraryAdultFlag(t *testing.T) {
	// Minimal valid 1x1 JPEG bytes accepted by http.DetectContentType -> image/jpeg.
	jpegBytes := []byte{
		0xFF, 0xD8, 0xFF, 0xE0, 0x00, 0x10, 'J', 'F', 'I', 'F', 0x00, 0x01,
		0x01, 0x00, 0x00, 0x01, 0x00, 0x01, 0x00, 0x00, 0xFF, 0xD9,
	}
	embySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/Items/stale-hk-movie/Images/Primary":
			http.NotFound(w, r)
		case r.URL.Path == "/Items/live-hk-movie/Images/Primary":
			w.Header().Set("Content-Type", "image/jpeg")
			_, _ = w.Write(jpegBytes)
		case r.URL.Path == "/Items" && r.URL.Query().Get("SearchTerm") != "":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"Items": []map[string]any{
					{
						"Id":          "live-hk-movie",
						"Name":        "聊斋艳谭之月宫宝盒",
						"Type":        "Movie",
						"IsAdult":     true,
						"Path":        "华语电影/聊斋艳谭之月宫宝盒 (2003) {tmdbid=1551947}/movie.mkv",
						"ProviderIds": map[string]string{"Tmdb": "1551947"},
					},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer embySrv.Close()

	embyClient, err := emby.NewClientWithOptions(emby.Options{BaseURL: embySrv.URL, APIKey: "k"})
	if err != nil {
		t.Fatalf("emby client: %v", err)
	}
	ctx := context.Background()
	tmp := t.TempDir()
	dbMgr, err := db.Open(ctx, db.Options{
		DataDir:             filepath.Join(tmp, "data"),
		MediaHubDBPath:      filepath.Join(tmp, "data", "mediahub.db"),
		TelemetryDBPath:     filepath.Join(tmp, "data", "telemetry.db"),
		MediaHubMigrations:  migrations.MediaHubFS(),
		TelemetryMigrations: migrations.TelemetryFS(),
	})
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer dbMgr.Close()
	enabled := true
	authSvc, err := auth.NewService(ctx, auth.ServiceConfig{
		DB:                 dbMgr.MediaHub,
		JWTSecret:          "test-library-image-secret",
		LocalAuthEnabled:   &enabled,
		LocalAdminUsername: "admin",
		LocalAdminPassword: "password123",
	})
	if err != nil {
		t.Fatalf("auth.NewService: %v", err)
	}
	loginRes, err := authSvc.Login(ctx, auth.LoginRequest{Username: "admin", Password: "password123"})
	if err != nil {
		t.Fatalf("admin login: %v", err)
	}

	deps := Dependencies{
		Config: &config.Config{EmbyHost: embySrv.URL, EmbyAPIKey: "k"},
		Emby:   embyClient,
		Auth:   authSvc,
	}

	// 1. Main admin handler with admin session cookie -> serves real poster (200 image/jpeg).
	mainH := newProxyPWAHandler(deps)
	mainR := chi.NewRouter()
	mainH.mountPublicRoutes(mainR)

	imgURL := "/api/library/image/stale-hk-movie?w=240&q=78&name=" + url.QueryEscape("聊斋艳谭之月宫宝盒") + "&tmdb_id=1551947&media_type=Movie"
	adminReq := httptest.NewRequest(http.MethodGet, imgURL, nil)
	adminReq.AddCookie(&http.Cookie{Name: "session_id", Value: loginRes.Session.ID})
	adminRec := httptest.NewRecorder()
	mainR.ServeHTTP(adminRec, adminReq)
	if adminRec.Code != http.StatusOK || !strings.HasPrefix(adminRec.Header().Get("Content-Type"), "image/jpeg") {
		t.Fatalf("admin viewer expected 200 image/jpeg, got status=%d ct=%q loc=%q", adminRec.Code, adminRec.Header().Get("Content-Type"), adminRec.Header().Get("Location"))
	}

	// 2. Unauthenticated request on main handler -> still blocked (302 logo).
	anonReq := httptest.NewRequest(http.MethodGet, imgURL, nil)
	anonRec := httptest.NewRecorder()
	mainR.ServeHTTP(anonRec, anonReq)
	if anonRec.Code != http.StatusFound || anonRec.Header().Get("Location") != "/static/img/logo-app-320.png" {
		t.Fatalf("unauthenticated viewer should be guarded, got status=%d loc=%q", anonRec.Code, anonRec.Header().Get("Location"))
	}

	// 3. Portal handler even with admin cookie -> still blocked (302 logo).
	portalH := newProxyPWAHandler(deps)
	portalH.portalOnly = true
	portalR := chi.NewRouter()
	portalH.mountPublicRoutes(portalR)
	portalReq := httptest.NewRequest(http.MethodGet, imgURL, nil)
	portalReq.AddCookie(&http.Cookie{Name: "session_id", Value: loginRes.Session.ID})
	portalRec := httptest.NewRecorder()
	portalR.ServeHTTP(portalRec, portalReq)
	if portalRec.Code != http.StatusFound || portalRec.Header().Get("Location") != "/static/img/logo-app-320.png" {
		t.Fatalf("portal viewer should always be guarded, got status=%d loc=%q", portalRec.Code, portalRec.Header().Get("Location"))
	}
}
