package httpserver

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"sync"
	"time"

	"mediahub-go/internal/platform/logx"
)

// ServerConfig configures one managed HTTP listener inside the 3-in-1 process.
type ServerConfig struct {
	Name              string
	Addr              string
	Handler           http.Handler
	ReadHeaderTimeout time.Duration
	IdleTimeout       time.Duration
}

// ManagedServer wraps an http.Server with graceful shutdown and bound address tracking.
type ManagedServer struct {
	Name   string
	server *http.Server

	mu       sync.RWMutex
	listener net.Listener
	addr     string
}

// NewManagedServer creates a ManagedServer tuned for both normal APIs and long-lived SSE/WebSocket streams.
func NewManagedServer(cfg ServerConfig) *ManagedServer {
	readHeaderTimeout := cfg.ReadHeaderTimeout
	if readHeaderTimeout <= 0 {
		readHeaderTimeout = 10 * time.Second
	}
	idleTimeout := cfg.IdleTimeout
	if idleTimeout <= 0 {
		idleTimeout = 120 * time.Second
	}
	return &ManagedServer{
		Name: cfg.Name,
		addr: cfg.Addr,
		server: &http.Server{
			Addr:              cfg.Addr,
			Handler:           cfg.Handler,
			ReadHeaderTimeout: readHeaderTimeout,
			IdleTimeout:       idleTimeout,
			// WriteTimeout intentionally left 0 so SSE and streaming proxies are not terminated prematurely.
		},
	}
}

// NewManagedFromHTTPServer wraps an already-configured *http.Server (e.g. hardened WebhookBridge)
// so it participates in Group startup and graceful shutdown.
func NewManagedFromHTTPServer(name string, srv *http.Server) *ManagedServer {
	return &ManagedServer{
		Name:   name,
		addr:   srv.Addr,
		server: srv,
	}
}

// Addr returns the actual bound address once ListenAndServe has bound its socket.
func (m *ManagedServer) Addr() string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.addr
}

// Start binds the TCP listener synchronously and serves requests asynchronously.
func (m *ManagedServer) Start(errCh chan<- error) error {
	ln, err := net.Listen("tcp", m.server.Addr)
	if err != nil {
		return fmt.Errorf("listen %s (%s): %w", m.Name, m.server.Addr, err)
	}
	m.mu.Lock()
	m.listener = ln
	m.addr = ln.Addr().String()
	m.mu.Unlock()

	go func() {
		if err := m.server.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			select {
			case errCh <- fmt.Errorf("server %s failed: %w", m.Name, err):
			default:
			}
		}
	}()
	return nil
}

// Shutdown gracefully drains active HTTP connections within ctx.
func (m *ManagedServer) Shutdown(ctx context.Context) error {
	return m.server.Shutdown(ctx)
}

// Group coordinates startup and graceful shutdown across the 3-in-1 listeners
// (Main, optional Edge, optional Webhook Bridge).
type Group struct {
	servers []*ManagedServer
	logger  *logx.Logger
}

// NewGroup creates a server Group.
func NewGroup(logger *logx.Logger, servers ...*ManagedServer) *Group {
	return &Group{
		servers: servers,
		logger:  logger,
	}
}

// StartAll binds and starts every server in the group. If any bind fails, already-started
// servers are shut down before returning the error.
func (g *Group) StartAll(errCh chan<- error) error {
	started := make([]*ManagedServer, 0, len(g.servers))
	for _, srv := range g.servers {
		if err := srv.Start(errCh); err != nil {
			shutCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			for _, s := range started {
				_ = s.Shutdown(shutCtx)
			}
			cancel()
			return err
		}
		started = append(started, srv)
		if g.logger != nil {
			g.logger.Info("http listener started", "server", srv.Name, "addr", srv.Addr())
		}
	}
	return nil
}

// ShutdownAll gracefully stops all servers in parallel.
func (g *Group) ShutdownAll(ctx context.Context) error {
	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		errs []error
	)
	for _, srv := range g.servers {
		wg.Add(1)
		go func(s *ManagedServer) {
			defer wg.Done()
			if err := s.Shutdown(ctx); err != nil {
				mu.Lock()
				errs = append(errs, fmt.Errorf("shutdown %s: %w", s.Name, err))
				mu.Unlock()
			}
		}(srv)
	}
	wg.Wait()
	return errors.Join(errs...)
}

// RecoverMiddleware prevents panics from crashing the process and logs via logx.
func RecoverMiddleware(logger *logx.Logger) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer func() {
				if rec := recover(); rec != nil {
					if logger != nil {
						logger.ErrorRateLimited(r.Context(), "http:panic:"+r.URL.Path, "http handler panic recovered",
							"method", r.Method,
							"path", r.URL.Path,
							"panic", fmt.Sprint(rec),
						)
					}
					http.Error(w, `{"error":"internal server error"}`, http.StatusInternalServerError)
				}
			}()
			next.ServeHTTP(w, r)
		})
	}
}
