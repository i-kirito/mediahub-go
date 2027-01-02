package web

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"mediahub-go/internal/domain/library"
	"mediahub-go/internal/domain/plugins"
	"mediahub-go/internal/domain/resources"
	"mediahub-go/internal/gateway/cloud115"
	"mediahub-go/internal/gateway/emby"
	"mediahub-go/internal/platform/db"
	"mediahub-go/migrations"
)

func TestHHKanGapUsesFBZSeriesOriginalTitleThroughOfflineSubmission(t *testing.T) {
	const (
		seriesID = "84d1b0a6-4938-412b-b8f7-0d19718294fa"
		series   = `{"Id":"84d1b0a6-4938-412b-b8f7-0d19718294fa","Name":"玛雅帮","Type":"Series","OriginalTitle":"Mayans M C","ProductionYear":2018}`
		name     = "[第05集] · Mayans.M.C.S05E05.1080p.WEB.h264-ETHEL"
		dn       = "Mayans.M.C.S05E05.1080p.WEB.h264-ETHEL.mkv"
	)
	ctx := context.Background()
	magnet := "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567&dn=" + url.QueryEscape(dn)
	offlineRequests := make(chan string, 2)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		q := r.URL.Query()
		switch r.URL.Path {
		case "/Items":
			switch q.Get("IncludeItemTypes") {
			case "Series":
				fields := strings.Split(q.Get("Fields"), ",")
				if !slices.Contains(fields, "OriginalTitle") || !slices.Contains(fields, "ProductionYear") {
					t.Error("series inventory request did not request the original title and production year")
					http.Error(w, "missing fields", http.StatusBadRequest)
					return
				}
				_, _ = io.WriteString(w, `{"Items":[`+series+`]}`)
			case "Episode":
				if q.Get("SeriesId") != seriesID || q.Get("ParentId") != seriesID {
					t.Error("episode inventory request used the wrong series")
					http.Error(w, "wrong series", http.StatusBadRequest)
					return
				}
				_, _ = io.WriteString(w, `{"Items":[]}`)
			default:
				http.NotFound(w, r)
			}
		case "/search":
			if q.Get("q") != "玛雅帮" {
				http.NotFound(w, r)
				return
			}
			_, _ = io.WriteString(w, `{"items":[{"vodId":"171422","title":"玛雅帮第五季","type":"","year":"2023","episodes":"第1集","texts":["剧情","惊悚","犯罪","玛雅帮第五季","2023","美国","第1集"]}]}`)
		case "/bt":
			if q.Get("vodId") != "171422" {
				http.NotFound(w, r)
				return
			}
			_ = json.NewEncoder(w).Encode(plugins.HHKanBTResult{
				Title: "玛雅帮第五季", HasBT: true, Count: 1,
				Items: []plugins.HHKanBTItem{{MagnetID: "mayans-s05e05", Name: name}},
			})
		case "/magnet":
			if q.Get("magnetId") != "mayans-s05e05" {
				http.NotFound(w, r)
				return
			}
			_ = json.NewEncoder(w).Encode(plugins.HHKanMagnetResult{Magnet: magnet, Name: name})
		case "/":
			if q.Get("ac") != "space" {
				http.NotFound(w, r)
				return
			}
			_, _ = io.WriteString(w, `{"state":true,"sign":"fixture","time":123}`)
		case "/web/lixian/":
			if r.Method != http.MethodPost || q.Get("ac") != "add_task_url" || r.FormValue("wp_path_id") != "987" {
				t.Error("unexpected offline request")
				http.Error(w, "wrong request", http.StatusBadRequest)
				return
			}
			offlineRequests <- r.FormValue("url")
			_, _ = io.WriteString(w, `{"state":true}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(upstream.Close)

	mgr, err := db.Open(ctx, db.Options{
		DataDir: t.TempDir(), MediaHubMigrations: migrations.MediaHubFS(), TelemetryMigrations: migrations.TelemetryFS(),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = mgr.Close() })
	reader, writer := mgr.MediaHub.Reader, mgr.MediaHub.Writer
	embyClient := emby.NewClient(upstream.URL, "fixture", 5*time.Second)
	cloudClient, err := cloud115.NewClientWithOptions(cloud115.Options{
		Cookie: "UID=fixture; CID=fixture", OfflineBaseURL: upstream.URL, Timeout: 5 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	pluginSvc := plugins.NewService(plugins.WithDB(reader, writer), plugins.WithDryRun(false),
		plugins.WithCloud115Client(NewCloud115PluginAdapter(cloudClient, false)))
	t.Cleanup(pluginSvc.CloseAiying)
	if _, err := pluginSvc.EnablePlugin(ctx, "cloud115"); err != nil {
		t.Fatal(err)
	}
	if _, err := pluginSvc.SavePluginConfig(ctx, "cloud115", map[string]any{"dry_run": false}, "test"); err != nil {
		t.Fatal(err)
	}
	pluginSvc.SetHHKanConfigProvider(func(context.Context) (plugins.HHKanRuntimeConfig, error) {
		return plugins.HHKanRuntimeConfig{
			Enabled:          true,
			BaseURL:          upstream.URL,
			DefaultLimit:     20,
			ProbeMax:         5,
			TimeoutSeconds:   30,
			OfflineTargetCID: "987",
			OfflineDryRun:    false,
		}, nil
	})

	svc := library.NewService(library.WithDB(reader, writer), library.WithEmbyClient(NewEmbyLibraryAdapter(embyClient)))
	if err := svc.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	if err := library.NewStore(reader, writer, nil).ReplaceGapRecords(ctx, []library.GapRecord{
		{SeriesID: seriesID, SeriesName: "玛雅帮", SeasonNumber: 5, EpisodeNumber: 5, SeriesStatus: "Ended", SeriesState: "ended"},
	}); err != nil {
		t.Fatal(err)
	}
	svc.AttachResourceRouter(&resources.MultiSourceRouter{
		Order: func(context.Context) string { return "aiying_only" },
		Aiying: func(context.Context, resources.Query) ([]map[string]any, error) {
			return nil, resources.NoMatch
		},
	}, nil)
	ingested := make(chan string, 1)
	svc.AttachHHKanGapSource(pluginSvc.HHKanGapSource, pluginSvc.TransferHHKanGap, func(source string) { ingested <- source })
	svc.StartGapAutoFillWorker(ctx)
	t.Cleanup(svc.StopGapAutoFillWorker)

	router := chi.NewRouter()
	svc.MountGapsCompatRoutes(router)
	request := func(method, path, body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(method, path, strings.NewReader(body)))
		return rec
	}
	if rec := request(http.MethodPost, "/api/gaps/auto-fill/toggle-all", `{"enabled":true}`); rec.Code != http.StatusOK {
		t.Fatalf("enable autofill: %d %s", rec.Code, rec.Body)
	}
	if rec := request(http.MethodPost, "/api/gaps/auto-fill/run", `{"dry_run":false}`); rec.Code != http.StatusAccepted {
		t.Fatalf("start autofill: %d %s", rec.Code, rec.Body)
	}
	select {
	case source := <-ingested:
		if source != "gap_autofill" {
			t.Errorf("unexpected ingestion source %q", source)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("no verified Mayans submission: %s", request(http.MethodGet, "/api/gaps/auto-fill/status", "").Body)
	}
	if len(offlineRequests) != 1 || <-offlineRequests != magnet {
		t.Fatal("expected one offline request with the exact Mayans dn")
	}
	marks, err := svc.ListTransferMarks(ctx)
	if err != nil || len(marks) != 1 || marks[0].SeriesID != seriesID || marks[0].SeasonNumber != 5 ||
		!slices.Equal(marks[0].EpisodeNumbers, []int{5}) || marks[0].Status != "autofill_transferred" {
		t.Fatalf("unexpected transfer marks: %+v, err=%v", marks, err)
	}
}
