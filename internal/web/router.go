package web

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"mediahub-go/internal/domain/analytics"
	"mediahub-go/internal/domain/auth"
	"mediahub-go/internal/domain/community"
	"mediahub-go/internal/domain/coverstudio"
	"mediahub-go/internal/domain/ingestion"
	"mediahub-go/internal/domain/library"
	"mediahub-go/internal/domain/notify"
	"mediahub-go/internal/domain/ops"
	"mediahub-go/internal/domain/plugins"
	"mediahub-go/internal/domain/ptsub"
	"mediahub-go/internal/domain/resourcehub"
	"mediahub-go/internal/domain/subscription"
	"mediahub-go/internal/domain/sysops"
	"mediahub-go/internal/domain/upload115"
	"mediahub-go/internal/gateway/cloud115"
	"mediahub-go/internal/gateway/cms"
	"mediahub-go/internal/gateway/emby"
	"mediahub-go/internal/gateway/moviepilot"
	"mediahub-go/internal/gateway/quark"
	"mediahub-go/internal/gateway/tmdb"
	"mediahub-go/internal/gateway/wecom"
	"mediahub-go/internal/platform/config"
	"mediahub-go/internal/platform/db"
	"mediahub-go/internal/platform/httpserver"
	"mediahub-go/internal/platform/logx"
	"mediahub-go/internal/platform/playback"
	"mediahub-go/internal/platform/queue"
	"mediahub-go/internal/platform/throttle"
	webassets "mediahub-go/web"
)

// BuildInfo captures version metadata injected at compile time.
type BuildInfo struct {
	Version   string `json:"version"`
	Commit    string `json:"commit"`
	BuildTime string `json:"build_time"`
}

// DomainDescriptor describes a planned MediaHub domain slice for observability and gradual takeover.
type DomainDescriptor struct {
	Name      string   `json:"name"`
	Stage     string   `json:"stage"`
	Prefixes  []string `json:"prefixes"`
	TakenOver bool     `json:"taken_over"`
}

// Dependencies wires platform and Stage 1 domain services into the web router.
type Dependencies struct {
	Config           *config.Config
	DB               *db.Manager
	Queue            *queue.Queue
	Cloud115Throttle *throttle.BatchThrottle
	Strangler        *StranglerProxy
	Logger           *logx.Logger
	Build            BuildInfo
	StartedAt        time.Time

	// Stage 1 services
	Emby              emby.Client
	PlaybackSyncer    *playback.SnapshotSyncer
	Auth              *auth.Service
	Analytics         *analytics.Service
	Notify            *notify.Service
	WebhookTokenStore *WebhookTokenStore
	Templates         *TemplateEngine

	// Stage 2 gateways & domain services
	CMS        cms.Client
	TMDB       tmdb.Client
	Cloud115   cloud115.Client
	MoviePilot moviepilot.Client
	Library    *library.Service
	Ingestion  *ingestion.Service
	Ops        *ops.Service

	// Stage 3 gateways & domain services
	Quark        quark.Client
	Community    *community.Service
	Plugins      *plugins.Service
	SysOps       *sysops.Service
	Subscription *subscription.Service
	PTSub        *ptsub.Service
	ResourceHub  *resourcehub.Service
	CoverStudio  *coverstudio.Service
	Upload115    *upload115.Service
}

// NewMainHandler constructs the primary Admin/Full HTTP handler (10307 / 10317 shadow)
// combining Go-native endpoints with the Strangler Fig reverse proxy fallback.
func NewMainHandler(deps Dependencies) http.Handler {
	if deps.StartedAt.IsZero() {
		deps.StartedAt = time.Now().UTC()
	}

	r := chi.NewRouter()
	// Public protocol endpoint with its own WeCom signature and recipient checks.
	callback := newWeComCallback(deps)
	r.Get(wecom.CallbackPath, callback.ServeHTTP)
	r.Post(wecom.CallbackPath, callback.ServeHTTP)

	r.Get("/healthz", func(w http.ResponseWriter, req *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{
			"status":         "ok",
			"service":        "mediahub-go",
			"version":        deps.Build.Version,
			"uptime_seconds": int64(time.Since(deps.StartedAt).Seconds()),
		})
	})

	if deps.Community != nil {
		// Telegram Bot API webhook (authenticated with the configured webhook_token).
		r.Post("/api/bot/webhook", deps.Community.HandleBotWebhook)
	}

	r.Get("/readyz", func(w http.ResponseWriter, req *http.Request) {
		if deps.DB != nil {
			if err := deps.DB.Ping(req.Context()); err != nil {
				writeJSON(w, http.StatusServiceUnavailable, map[string]any{
					"status": "not_ready",
					"error":  err.Error(),
				})
				return
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"status":  "ready",
			"service": "mediahub-go",
		})
	})

	r.Get("/api/go/status", func(w http.ResponseWriter, req *http.Request) {
		allowRemote := deps.Config != nil && deps.Config.StatusAllowRemote
		if !allowRemote && !isLoopbackRemoteAddr(req.RemoteAddr) {
			writeJSON(w, http.StatusForbidden, map[string]any{
				"error":   "forbidden",
				"message": "status endpoint is restricted to loopback addresses",
			})
			return
		}

		var mem runtime.MemStats
		runtime.ReadMemStats(&mem)
		rssBytes := readProcessRSSBytes()

		var policy *TakeoverPolicy
		upstream := ""
		if deps.Strangler != nil {
			policy = deps.Strangler.Policy()
			upstream = deps.Strangler.Upstream()
		}

		payload := map[string]any{
			"service":        "mediahub-go",
			"build":          deps.Build,
			"go_version":     runtime.Version(),
			"uptime_seconds": int64(time.Since(deps.StartedAt).Seconds()),
			"memory": map[string]any{
				"alloc_bytes":      mem.Alloc,
				"alloc_mib":        bytesToMiB(mem.Alloc),
				"heap_inuse_bytes": mem.HeapInuse,
				"sys_bytes":        mem.Sys,
				"rss_bytes":        rssBytes,
				"rss_mib":          bytesToMiB(uint64(maxInt64(rssBytes, 0))),
				"num_goroutine":    runtime.NumGoroutine(),
			},
			"strangler": map[string]any{
				"legacy_upstream":   upstream,
				"builtin_prefixes":  BuiltinPrefixes(),
				"takeover_prefixes": policyPrefixes(policy),
			},
			"domains": domainDescriptors(policy),
		}

		if deps.DB != nil {
			payload["databases"] = deps.DB.Status(req.Context())
		}
		if deps.Queue != nil {
			if qStats, err := deps.Queue.Stats(req.Context()); err == nil {
				payload["queue"] = qStats
			}
		}
		if deps.Cloud115Throttle != nil {
			payload["cloud115_throttle"] = deps.Cloud115Throttle.Snapshot()
		}
		if deps.Config != nil {
			payload["config"] = deps.Config.RedactedSummary()
		}
		payload["stage1"] = buildStage1Status(deps)
		payload["stage2"] = buildStage2Status(req.Context(), deps)
		payload["stage3"] = buildStage3Status(deps)

		writeJSON(w, http.StatusOK, payload)
	})

	// Embedded static asset preview route under /api/go/assets/
	fileServer := http.FileServer(http.FS(webassets.StaticFS()))
	r.Handle("/api/go/assets/*", http.StripPrefix("/api/go/assets/", fileServer))

	// Stage 1, Stage 2 & Stage 3 domain routes & SSR pages + static assets (only reached when enabled in TakeoverPolicy).
	if deps.Analytics != nil && (deps.Library != nil || deps.SysOps != nil) {
		libSvc := deps.Library
		sysSvc := deps.SysOps
		deps.Analytics.SetOnInsightIgnoreChanged(func() {
			if libSvc != nil {
				libSvc.InvalidateRefinerCache()
			}
			if sysSvc != nil {
				sysSvc.InvalidateInsightCache()
			}
		})
	}
	if deps.Library != nil && deps.SysOps != nil {
		sysSvc := deps.SysOps
		deps.Library.SetOnRefinerIgnoreChanged(func() {
			sysSvc.InvalidateInsightCache()
		})
	}
	if deps.Library != nil && deps.PTSub != nil {
		var dbReader *sql.DB
		if deps.DB != nil && deps.DB.MediaHub != nil {
			dbReader = deps.DB.MediaHub.Reader
		}
		deps.Library.AttachGapPTFallback(NewGapPTFallback(deps.PTSub, deps.Subscription, dbReader))
	}
	mountStage1Routes(r, deps)
	mountStage2Routes(r, deps)
	mountStage3Routes(r, deps)

	// Domain ping skeletons (only reached when enabled in TakeoverPolicy).
	registerDomainSkeletons(r)

	var core http.Handler = r
	if deps.Strangler != nil {
		core = deps.Strangler.Wrap(r)
	}

	return ResponseCompressionMiddleware()(wrapSharedSecurity(deps, core))
}

// NewPortalHandler constructs the isolated 10308 User Portal HTTP handler.
// PortalAllowlistMiddleware runs outermost so /health, /ready, /healthz, /readyz,
// /api/go/status, and all admin paths strictly return 404.
// Admin Stage 1/2 analytics/notify/library/ingestion/management routes are NEVER mounted on the Portal listener;
// Portal mounts only public read-only /api/auth/settings, user-safe /api/user/115-binding/* + /api/calendar/weekly,
// and /static/*, delegating remaining allowlisted user-portal endpoints to legacy user_portal_app via StranglerProxy.
func NewPortalHandler(deps Dependencies) http.Handler {
	r := chi.NewRouter()
	// Public WeCom protocol callback must also be reachable through the public
	// edge/portal listener; it carries its own signature and recipient checks.
	callback := newWeComCallback(deps)
	r.Get(wecom.CallbackPath, callback.ServeHTTP)
	r.Post(wecom.CallbackPath, callback.ServeHTTP)
	mountPortalRoutes(r, deps)

	var core http.Handler = r
	if deps.Strangler != nil {
		core = deps.Strangler.Wrap(r)
	}

	secured := RequestBodyLimitMiddleware(DefaultBodyLimitConfig())(
		HttpsEnforcementMiddleware(portalHTTPSConfigFromDeps(deps))(core),
	)
	return ResponseCompressionMiddleware()(
		httpserver.RecoverMiddleware(deps.Logger)(
			PortalAllowlistMiddleware()(secured),
		),
	)
}

func wrapSharedSecurity(deps Dependencies, next http.Handler) http.Handler {
	return httpserver.RecoverMiddleware(deps.Logger)(
		RequestBodyLimitMiddleware(DefaultBodyLimitConfig())(
			HttpsEnforcementMiddleware(httpsConfigFromDeps(deps))(next),
		),
	)
}

func httpsConfigFromDeps(deps Dependencies) HttpsEnforcementConfig {
	if deps.Config == nil {
		return HttpsEnforcementConfig{}
	}
	pulseURL := deps.Config.PulseURL
	return HttpsEnforcementConfig{
		Enabled:  pulseURL != "",
		PulseURL: pulseURL,
	}
}

func portalHTTPSConfigFromDeps(deps Dependencies) HttpsEnforcementConfig {
	cfg := httpsConfigFromDeps(deps)
	cfg.TrustedProxyMode = true
	cfg.TrustLoopbackAsLocal = BoolPtr(false)
	return cfg
}

func authUnavailableMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{
			"status": "error",
			"code":   "auth_service_unavailable",
			"error":  "authentication service is not configured",
		})
	})
}

func mountPortalRoutes(r chi.Router, deps Dependencies) {
	mountPublicCompatRoutes(r)
	proxyPWA := newProxyPWAHandler(deps)
	proxyPWA.portalOnly = true
	proxyPWA.mountPublicRoutes(r)
	if deps.Auth != nil {
		deps.Auth.MountPublicSettingsRoute(r)
	}
	if deps.Analytics != nil {
		if deps.Auth != nil {
			r.Group(func(portal chi.Router) {
				portal.Use(deps.Auth.AuthMiddleware())
				portal.Use(deps.Auth.RequireAuth())
				deps.Analytics.MountPortalUserStatsRoutes(portal)
			})
		} else {
			r.Group(func(portal chi.Router) {
				portal.Use(authUnavailableMiddleware)
				deps.Analytics.MountPortalUserStatsRoutes(portal)
			})
		}
	}
	if deps.Ops != nil {
		if deps.Auth != nil {
			r.Group(func(portal chi.Router) {
				portal.Use(deps.Auth.AuthMiddleware())
				deps.Ops.MountUserRoutes(portal)
			})
		} else {
			r.Group(func(portal chi.Router) {
				portal.Use(authUnavailableMiddleware)
				deps.Ops.MountUserRoutes(portal)
			})
		}
	}
	// Stage 3 Portal isolation: mount ONLY user-safe Community portal routes.
	// Admin community management, Plugins, and SysOps routes are NEVER mounted on :10308 Portal.
	if deps.Community != nil {
		if deps.Auth != nil {
			r.Group(func(portal chi.Router) {
				portal.Use(deps.Auth.CSRFMiddleware())
				portal.Use(deps.Auth.AuthMiddleware())
				deps.Community.MountPortalRoutes(portal)
			})
		} else {
			r.Group(func(portal chi.Router) {
				portal.Use(authUnavailableMiddleware)
				deps.Community.MountPortalRoutes(portal)
			})
		}
	}
	if deps.Templates != nil {
		if deps.Auth != nil {
			r.Group(func(portalPages chi.Router) {
				portalPages.Use(deps.Auth.AuthMiddleware())
				deps.Templates.MountPortalPages(portalPages)
			})
		} else {
			deps.Templates.MountPortalPages(r)
		}
	}
	var staticDirs []string
	if deps.Config != nil && len(deps.Config.StaticDirs) > 0 {
		staticDirs = deps.Config.StaticDirs
	}
	r.Handle("/static/*", http.StripPrefix("/static/", StaticAssetsHandler(staticDirs...)))
	mountLegacyStaticAssets(r, staticDirs)
}

func mountStage3Routes(r chi.Router, deps Dependencies) {
	if deps.Community != nil {
		if deps.Auth != nil {
			r.Group(func(admin chi.Router) {
				admin.Use(deps.Auth.CSRFMiddleware())
				admin.Use(deps.Auth.AuthMiddleware())
				admin.Use(deps.Auth.RequireAdminOrPermission())
				deps.Community.MountAdminRoutes(admin)
			})
			r.Group(func(portal chi.Router) {
				portal.Use(deps.Auth.CSRFMiddleware())
				portal.Use(deps.Auth.AuthMiddleware())
				deps.Community.MountPortalRoutes(portal)
			})
		} else {
			r.Group(func(guarded chi.Router) {
				guarded.Use(authUnavailableMiddleware)
				deps.Community.MountAdminRoutes(guarded)
				deps.Community.MountPortalRoutes(guarded)
			})
		}
	}
	if deps.Plugins != nil {
		if deps.Auth != nil {
			// hhkan resource search: admin or any holder of the "gaps" permission (sub_admin).
			// Uses the shared persisted-permission middleware so permission edits take
			// effect immediately and other roles are denied by default.
			r.Group(func(gaps chi.Router) {
				gaps.Use(deps.Auth.CSRFMiddleware())
				gaps.Use(deps.Auth.AuthMiddleware())
				gaps.Use(deps.Auth.RequireAdminOrPermission())
				deps.Plugins.MountResourceSearchRoutes(gaps)
			})
			r.Group(func(admin chi.Router) {
				admin.Use(deps.Auth.CSRFMiddleware())
				admin.Use(deps.Auth.AuthMiddleware())
				admin.Use(deps.Auth.RequireAdminOrPermission())
				deps.Plugins.MountRoutes(admin)
			})
		} else {
			r.Group(func(guarded chi.Router) {
				guarded.Use(authUnavailableMiddleware)
				deps.Plugins.MountRoutes(guarded)
			})
		}
	}
	if deps.SysOps != nil {
		if deps.Auth != nil {
			r.Group(func(admin chi.Router) {
				admin.Use(deps.Auth.CSRFMiddleware())
				admin.Use(deps.Auth.AuthMiddleware())
				admin.Use(deps.Auth.RequireAdminOrPermission())
				deps.SysOps.MountRoutes(admin)
			})
		} else {
			r.Group(func(guarded chi.Router) {
				guarded.Use(authUnavailableMiddleware)
				deps.SysOps.MountRoutes(guarded)
			})
		}
	}
	if deps.Subscription != nil {
		if deps.Auth != nil {
			r.Group(func(admin chi.Router) {
				admin.Use(deps.Auth.CSRFMiddleware())
				admin.Use(deps.Auth.AuthMiddleware())
				admin.Use(deps.Auth.RequireAdminOrPermission())
				deps.Subscription.MountRoutes(admin)
			})
			r.Group(func(adminOnly chi.Router) {
				adminOnly.Use(deps.Auth.CSRFMiddleware())
				adminOnly.Use(deps.Auth.AuthMiddleware())
				adminOnly.Use(deps.Auth.RequireAdmin())
				adminOnly.Post("/api/subscription-center/gaps/{series_id}/promote", newGapPromoteHandler(deps))
				deps.Subscription.MountAssistantRoutes(adminOnly)
			})
		} else {
			r.Group(func(guarded chi.Router) {
				guarded.Use(authUnavailableMiddleware)
				deps.Subscription.MountRoutes(guarded)
				deps.Subscription.MountAssistantRoutes(guarded)
				guarded.Post("/api/subscription-center/gaps/{series_id}/promote", newGapPromoteHandler(deps))
			})
		}
	}
	if deps.PTSub != nil {
		if deps.Auth != nil {
			r.Group(func(admin chi.Router) {
				admin.Use(deps.Auth.CSRFMiddleware())
				admin.Use(deps.Auth.AuthMiddleware())
				admin.Use(deps.Auth.RequireAdminOrPermission())
				deps.PTSub.MountRoutes(admin)
			})
		} else {
			r.Group(func(guarded chi.Router) {
				guarded.Use(authUnavailableMiddleware)
				deps.PTSub.MountRoutes(guarded)
			})
		}
	}
	if deps.ResourceHub != nil {
		if deps.Auth != nil {
			r.Group(func(admin chi.Router) {
				admin.Use(deps.Auth.CSRFMiddleware())
				admin.Use(deps.Auth.AuthMiddleware())
				admin.Use(deps.Auth.RequireAdmin())
				deps.ResourceHub.MountRoutes(admin)
			})
		} else {
			r.Group(func(guarded chi.Router) {
				guarded.Use(authUnavailableMiddleware)
				deps.ResourceHub.MountRoutes(guarded)
			})
		}
	}
	if deps.CoverStudio != nil {
		if deps.Auth != nil {
			r.Group(func(admin chi.Router) {
				admin.Use(deps.Auth.CSRFMiddleware())
				admin.Use(deps.Auth.AuthMiddleware())
				admin.Use(deps.Auth.RequireAdmin())
				deps.CoverStudio.MountRoutes(admin)
			})
		} else {
			r.Group(func(guarded chi.Router) {
				guarded.Use(authUnavailableMiddleware)
				deps.CoverStudio.MountRoutes(guarded)
			})
		}
	}
	if deps.Upload115 != nil {
		if deps.Auth != nil {
			r.Group(func(admin chi.Router) {
				admin.Use(deps.Auth.CSRFMiddleware())
				admin.Use(deps.Auth.AuthMiddleware())
				admin.Use(deps.Auth.RequireAdmin())
				deps.Upload115.MountRoutes(admin)
			})
		} else {
			r.Group(func(guarded chi.Router) {
				guarded.Use(authUnavailableMiddleware)
				deps.Upload115.MountRoutes(guarded)
			})
		}
	}
}

func mountStage2Routes(r chi.Router, deps Dependencies) {
	if deps.Library != nil {
		if deps.Auth != nil {
			r.Group(func(admin chi.Router) {
				admin.Use(deps.Auth.CSRFMiddleware())
				admin.Use(deps.Auth.AuthMiddleware())
				admin.Use(deps.Auth.RequireAdminOrPermission())
				deps.Library.MountRoutes(admin)
			})
		} else {
			r.Group(func(admin chi.Router) {
				admin.Use(authUnavailableMiddleware)
				deps.Library.MountRoutes(admin)
			})
		}
	}
	if deps.Ingestion != nil {
		if deps.Auth != nil {
			r.Group(func(admin chi.Router) {
				admin.Use(deps.Auth.CSRFMiddleware())
				admin.Use(deps.Auth.AuthMiddleware())
				admin.Use(deps.Auth.RequireAdminOrPermission())
				deps.Ingestion.MountRoutes(admin)
			})
		} else {
			r.Group(func(admin chi.Router) {
				admin.Use(authUnavailableMiddleware)
				deps.Ingestion.MountRoutes(admin)
			})
		}
	}
	if deps.Ops != nil {
		if deps.Auth != nil {
			r.Group(func(admin chi.Router) {
				admin.Use(deps.Auth.CSRFMiddleware())
				admin.Use(deps.Auth.AuthMiddleware())
				admin.Use(deps.Auth.RequireAdminOrPermission())
				deps.Ops.MountAdminRoutes(admin)
			})
			r.Group(func(user chi.Router) {
				user.Use(deps.Auth.AuthMiddleware())
				deps.Ops.MountUserBindingRoutes(user)
			})
		} else {
			r.Group(func(guarded chi.Router) {
				guarded.Use(authUnavailableMiddleware)
				deps.Ops.MountRoutes(guarded)
			})
		}
	}
}

func mountStage1Routes(r chi.Router, deps Dependencies) {
	mountPublicCompatRoutes(r)
	proxyPWA := newProxyPWAHandler(deps)
	proxyPWA.mountPublicRoutes(r)
	settingsCompat := newSettingsCompatHandler(deps)

	if deps.Auth != nil {
		deps.Auth.MountRoutes(r)
		r.Group(func(admin chi.Router) {
			admin.Use(deps.Auth.CSRFMiddleware())
			admin.Use(deps.Auth.AuthMiddleware())
			admin.Use(deps.Auth.RequireAdminOrPermission())
			proxyPWA.mountAdminRoutes(admin)
			settingsCompat.mountAdminRoutes(admin)
		})
	} else {
		r.Group(func(admin chi.Router) {
			admin.Use(authUnavailableMiddleware)
			proxyPWA.mountAdminRoutes(admin)
			settingsCompat.mountAdminRoutes(admin)
		})
	}
	dashboardOverview := newDashboardOverviewHandler(deps)
	if deps.Auth != nil {
		// Stage 1 site-wide analytics, dashboard layout, overview cards, and watch history are admin-only.
		r.Group(func(admin chi.Router) {
			admin.Use(deps.Auth.CSRFMiddleware())
			admin.Use(deps.Auth.AuthMiddleware())
			admin.Use(deps.Auth.RequireAdminOrPermission())
			if deps.Analytics != nil {
				deps.Analytics.MountRoutes(admin)
			}
			dashboardOverview.mountRoutes(admin)
		})
	} else {
		r.Group(func(admin chi.Router) {
			admin.Use(authUnavailableMiddleware)
			if deps.Analytics != nil {
				deps.Analytics.MountRoutes(admin)
			}
			dashboardOverview.mountRoutes(admin)
		})
	}
	if deps.Notify != nil {
		deps.Notify.MountWebhookRoute(r)
		if deps.Auth != nil {
			r.Group(func(admin chi.Router) {
				admin.Use(deps.Auth.AuthMiddleware())
				admin.Use(deps.Auth.RequireAdminOrPermission())
				deps.Notify.MountStatusRoute(admin)
			})
			r.Group(func(admin chi.Router) {
				admin.Use(deps.Auth.CSRFMiddleware())
				admin.Use(deps.Auth.AuthMiddleware())
				admin.Use(deps.Auth.RequireAdminOrPermission())
				deps.Notify.MountTestRoute(admin)
				deps.Notify.MountInboxRoutes(admin)
			})
		} else {
			r.Group(func(admin chi.Router) {
				admin.Use(authUnavailableMiddleware)
				deps.Notify.MountStatusRoute(admin)
				deps.Notify.MountTestRoute(admin)
				deps.Notify.MountInboxRoutes(admin)
			})
		}
	}
	if deps.Templates != nil {
		if deps.Auth != nil {
			isAuthed := func(req *http.Request) bool {
				_, ok := auth.PrincipalFromContext(req.Context())
				return ok
			}
			deps.Templates.MountStage1PagesWithAuth(r, deps.Auth.AuthMiddleware(), isAuthed)
			r.Group(func(portalPages chi.Router) {
				portalPages.Use(deps.Auth.AuthMiddleware())
				deps.Templates.MountPortalPages(portalPages)
			})
			deps.Templates.MountStage23PagesWithAuth(r, deps.Auth.AuthMiddleware(), isAuthed)
		} else {
			deps.Templates.MountStage1Pages(r)
			deps.Templates.MountPortalPages(r)
			deps.Templates.MountStage23Pages(r)
		}
	}
	var staticDirs []string
	if deps.Config != nil && len(deps.Config.StaticDirs) > 0 {
		staticDirs = deps.Config.StaticDirs
	}
	r.Handle("/static/*", http.StripPrefix("/static/", StaticAssetsHandler(staticDirs...)))
	mountLegacyStaticAssets(r, staticDirs)
}

// mountLegacyStaticAssets serves legacy Python overlay asset trees that are not
// present in the embedded web/static bundle (refiner engine UI).
// Each route maps to a dedicated subdirectory under every configured static dir
// and reuses StaticAssetsHandler for traversal/symlink protection.
func mountLegacyStaticAssets(r chi.Router, staticDirs []string) {
	refinerDirs := staticSubdirs(staticDirs, "refiner-static")
	r.Handle("/refiner-static/*", http.StripPrefix("/refiner-static/", StaticAssetsHandler(refinerDirs...)))
}

func staticSubdirs(staticDirs []string, sub string) []string {
	out := make([]string, 0, len(staticDirs))
	for _, d := range staticDirs {
		d = strings.TrimSpace(d)
		if d == "" {
			continue
		}
		out = append(out, filepath.Join(d, sub))
	}
	return out
}

const legacyServiceWorkerJS = `const RESET_VERSION = 'v564-20261125';

async function clearCaches() {
  const keys = await caches.keys();
  await Promise.all(keys.map((key) => caches.delete(key)));
}

self.addEventListener('install', (event) => {
  self.skipWaiting();
  event.waitUntil(clearCaches());
});

self.addEventListener('activate', (event) => {
  event.waitUntil((async () => {
    await clearCaches();
    try {
      await self.registration.unregister();
    } catch (_) {}
    const clients = await self.clients.matchAll({
      type: 'window',
      includeUncontrolled: true,
    });
    await Promise.allSettled(clients.map((client) => client.navigate(client.url)));
  })());
});
`

var defaultWallpapers = []struct {
	URL   string
	Title string
}{
	{
		URL:   "https://images.unsplash.com/photo-1536440136628-849c177e76a1?q=80&w=1925&auto=format&fit=crop",
		Title: "电影之夜 - Unsplash",
	},
	{
		URL:   "https://images.unsplash.com/photo-1489599849927-2ee91cede3ba?q=80&w=2070&auto=format&fit=crop",
		Title: "家庭影院 - Unsplash",
	},
}

func mountPublicCompatRoutes(r chi.Router) {
	r.Get("/sw.js", func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate, max-age=0")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(legacyServiceWorkerJS))
	})
	r.Get("/api/wallpaper", func(w http.ResponseWriter, req *http.Request) {
		idx := int(time.Now().Unix()/300) % len(defaultWallpapers)
		if idx < 0 {
			idx = 0
		}
		wp := defaultWallpapers[idx]
		writeJSON(w, http.StatusOK, map[string]any{
			"status": "success",
			"url":    wp.URL,
			"title":  wp.Title,
		})
	})
}

func buildStage1Status(deps Dependencies) map[string]any {
	snapshotReady := false
	var syncSummary map[string]any
	if deps.PlaybackSyncer != nil {
		st := deps.PlaybackSyncer.Status()
		if fi, err := os.Stat(st.SnapshotPath); err == nil && !fi.IsDir() && fi.Size() > 0 {
			snapshotReady = true
		}
		syncSummary = map[string]any{
			"source_path":   st.SourcePath,
			"snapshot_path": st.SnapshotPath,
			"interval":      st.Interval,
			"sync_count":    st.SyncCount,
			"skip_count":    st.SkipCount,
			"error_count":   st.ErrorCount,
		}
		if !st.LastSyncAt.IsZero() {
			syncSummary["last_sync_at"] = st.LastSyncAt.UTC().Format(time.RFC3339)
		}
		if st.LastError != "" {
			syncSummary["last_error"] = st.LastError
		}
	}

	notifyDryRun := false
	if deps.Config != nil {
		notifyDryRun = deps.Config.NotifyDryRun
	}
	if deps.Notify != nil {
		if snap := deps.Notify.StatusSnapshot(); snap != nil {
			if dr, ok := snap["dry_run"].(bool); ok {
				notifyDryRun = dr
			}
		}
	}

	embyConfigured := false
	if deps.Emby != nil {
		embyConfigured = deps.Emby.Configured()
	} else if deps.Config != nil {
		embyConfigured = deps.Config.EmbyHost != "" && deps.Config.EmbyAPIKey != ""
	}

	templatesLoaded := deps.Templates != nil
	externalTemplatesConfigured := deps.Config != nil && deps.Config.TemplatesDir != ""

	status := map[string]any{
		"playback_snapshot_ready":       snapshotReady,
		"notify_dry_run":                notifyDryRun,
		"emby_configured":               embyConfigured,
		"templates_loaded":              templatesLoaded,
		"external_templates_configured": externalTemplatesConfigured,
		"auth_ready":                    deps.Auth != nil,
		"analytics_ready":               deps.Analytics != nil,
		"notify_ready":                  deps.Notify != nil,
	}
	if syncSummary != nil {
		status["playback_sync"] = syncSummary
	}
	if deps.Templates != nil {
		appVer := deps.Templates.AppVersion()
		if appVer == "" {
			appVer = deps.Build.Version
		}
		status["app_version"] = appVer
		status["emby_link_base"] = deps.Templates.EmbyLinkBase()
		status["emby_link_style"] = string(deps.Templates.EmbyLinkStyleValue())
		status["changelog_entries"] = len(deps.Templates.ChangelogEntries())
	} else if deps.Build.Version != "" {
		status["app_version"] = deps.Build.Version
	}
	return status
}

func buildStage2Status(ctx context.Context, deps Dependencies) map[string]any {
	stage2DryRun := false
	if deps.Config != nil {
		stage2DryRun = deps.Config.Stage2DryRun || deps.Config.NotifyDryRun
	}
	if deps.Cloud115 != nil && deps.Cloud115.DryRun() {
		stage2DryRun = true
	}
	if deps.Library != nil && deps.Library.DryRun() {
		stage2DryRun = true
	}
	if deps.Ingestion != nil && deps.Ingestion.DryRun() {
		stage2DryRun = true
	}

	cmsConfigured := deps.CMS != nil && deps.CMS.Configured()
	cmsAuthOK := false
	var cmsLatencyMS int64
	cmsErrMsg := ""
	if cmsConfigured {
		probeCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		hRes, hErr := deps.CMS.Health(probeCtx)
		cancel()
		if hErr == nil && hRes != nil && hRes.OK {
			cmsAuthOK = true
			cmsLatencyMS = hRes.LatencyMS
		} else if hErr != nil {
			cmsErrMsg = hErr.Error()
		}
	}

	res := map[string]any{
		"library_ready":         deps.Library != nil,
		"ingestion_ready":       deps.Ingestion != nil,
		"ops_ready":             deps.Ops != nil,
		"stage2_dry_run":        stage2DryRun,
		"cms_configured":        cmsConfigured,
		"cms_auth_ok":           cmsAuthOK,
		"cms_latency_ms":        cmsLatencyMS,
		"tmdb_configured":       deps.TMDB != nil && deps.TMDB.Configured(),
		"cloud115_configured":   deps.Cloud115 != nil && deps.Cloud115.Configured(),
		"moviepilot_configured": deps.MoviePilot != nil && deps.MoviePilot.Configured(),
	}
	if cmsErrMsg != "" {
		res["cms_error"] = cmsErrMsg
	}
	return res
}

func buildStage3Status(deps Dependencies) map[string]any {
	stage3DryRun := false
	privateMode := false
	backupDir := ""
	if deps.Config != nil {
		stage3DryRun = deps.Config.Stage3DryRun || deps.Config.Stage2DryRun || deps.Config.NotifyDryRun
		privateMode = deps.Config.PrivateMode
		backupDir = deps.Config.BackupDir
	}
	if deps.Community != nil {
		if deps.Community.DryRun() {
			stage3DryRun = true
		}
		if deps.Community.PrivateMode() {
			privateMode = true
		}
	}
	if deps.Plugins != nil && deps.Plugins.DryRun() {
		stage3DryRun = true
	}
	if deps.SysOps != nil && deps.SysOps.DryRun() {
		stage3DryRun = true
	}
	pluginCount := 0
	if deps.Plugins != nil {
		pluginCount = 14
	}
	return map[string]any{
		"community_ready":    deps.Community != nil,
		"plugins_ready":      deps.Plugins != nil,
		"sysops_ready":       deps.SysOps != nil,
		"subscription_ready": deps.Subscription != nil,
		"ptsub_ready":        deps.PTSub != nil,
		"resourcehub_ready":  deps.ResourceHub != nil,
		"cover_studio_ready": deps.CoverStudio != nil,
		"upload115_ready":    deps.Upload115 != nil,
		"stage3_dry_run":     stage3DryRun,
		"private_mode":       privateMode,
		"quark_configured":   deps.Quark != nil && deps.Quark.Configured(),
		"plugin_count":       pluginCount,
		"backup_dir":         backupDir,
	}
}

// NewWebhookBridgeHandler builds the Stage 0 optional Webhook Bridge listener router.
func NewWebhookBridgeHandler(deps Dependencies) http.Handler {
	r := chi.NewRouter()
	r.Use(httpserver.RecoverMiddleware(deps.Logger))
	r.Get("/healthz", func(w http.ResponseWriter, req *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{
			"status":  "ok",
			"service": "mediahub-go-webhook-bridge",
			"version": deps.Build.Version,
		})
	})
	return r
}

func registerDomainSkeletons(r chi.Router) {
	for _, d := range baseDomains() {
		if d.Stage != "stage0-skeleton" {
			continue
		}
		domainName := d.Name
		for _, prefix := range d.Prefixes {
			p := prefix
			r.Get(p+"/ping", func(w http.ResponseWriter, req *http.Request) {
				writeJSON(w, http.StatusOK, map[string]any{
					"domain": domainName,
					"stage":  "stage0-skeleton",
					"status": "ok",
				})
			})
		}
	}
	r.Get("/api/ops/ping", func(w http.ResponseWriter, req *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{
			"domain": ops.DomainName,
			"stage":  "stage2",
			"status": "ok",
		})
	})
}

func baseDomains() []DomainDescriptor {
	return []DomainDescriptor{
		{Name: auth.DomainName, Stage: "stage1", Prefixes: []string{"/api/auth", "/api/login", "/api/tokens"}},
		{Name: analytics.DomainName, Stage: "stage1", Prefixes: []string{"/api/analytics", "/api/stats", "/api/dashboard", "/api/history"}},
		{Name: library.DomainName, Stage: "stage2", Prefixes: []string{"/api/gaps", "/api/dedupe", "/api/refiner", "/api/library"}},
		{Name: ingestion.DomainName, Stage: "stage2", Prefixes: []string{"/api/download-center", "/api/system/transfer-settings", "/api/ingestion", "/api/downloads"}},
		{Name: community.DomainName, Stage: "stage3", Prefixes: []string{"/api/requests", "/api/announcements", "/api/messages", "/api/feedback", "/api/points", "/api/manage/requests", "/api/manage/announcements", "/api/manage/feedback", "/api/user/messages", "/api/user/feedback"}},
		{Name: notify.DomainName, Stage: "stage1", Prefixes: []string{"/api/notify", "/api/v1/webhook"}},
		{Name: ops.DomainName, Stage: "stage2", Prefixes: []string{"/api/115-playback-guard", "/api/manage/115-binding", "/api/user/115-binding", "/api/calendar/weekly", "/api/search", "/api/tasks", "/api/ops"}},
		{Name: plugins.DomainName, Stage: "stage3", Prefixes: []string{"/api/plugins", "/api/plugin-center"}},
		{Name: sysops.DomainName, Stage: "stage3", Prefixes: []string{"/api/audit", "/api/risk", "/api/insight", "/api/db", "/api/users", "/api/invites"}},
		{Name: subscription.DomainName, Stage: "stage3", Prefixes: []string{"/api/subscription-center"}},
		{Name: upload115.DomainName, Stage: "stage3", Prefixes: []string{"/api/upload115"}},
	}
}

func domainDescriptors(policy *TakeoverPolicy) []DomainDescriptor {
	domains := baseDomains()
	if policy == nil {
		return domains
	}
	for i := range domains {
		for _, p := range domains[i].Prefixes {
			if policy.ShouldHandleInGo(p) {
				domains[i].TakenOver = true
				break
			}
		}
	}
	return domains
}

func policyPrefixes(policy *TakeoverPolicy) []string {
	if policy == nil {
		return []string{}
	}
	return policy.Prefixes()
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func bytesToMiB(b uint64) float64 {
	return float64(int64(float64(b)/(1024*1024)*100)) / 100
}

func maxInt64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}
