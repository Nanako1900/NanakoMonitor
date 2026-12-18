package server

import (
	"context"
	"encoding/json"
	"io/fs"
	"log/slog"
	"net/http"
	"path"
	"strings"
	"time"

	"github.com/Nanako1900/NanakoMonitor/internal/auth"
	"github.com/Nanako1900/NanakoMonitor/internal/version"
)

const healthCheckTimeout = 2 * time.Second

const fallbackHTML = `<!doctype html><html lang="zh-CN"><head><meta charset="UTF-8"><meta name="viewport" content="width=device-width, initial-scale=1.0"><title>NanakoMonitor</title></head><body><div id="root">NanakoMonitor</div></body></html>`

// HealthChecker probes backing storage availability for GET /healthz.
type HealthChecker interface {
	HealthCheck(ctx context.Context) error
}

// Option configures optional routes and services on the HTTP server handler.
type Option func(*handlerConfig)

type handlerConfig struct {
	authSvc      *auth.Service
	adminRoutes  []func(adminMux *http.ServeMux, authSvc *auth.Service)
	publicRoutes []func(mux *http.ServeMux)
}

// WithAuth wires Nanako OAuth login/callback, /admin entry guard, and /api/v1/admin/*
// authentication + Origin validation middleware into the server handler.
func WithAuth(authSvc *auth.Service) Option {
	return func(cfg *handlerConfig) {
		cfg.authSvc = authSvc
	}
}

// WithAdminRoutes registers additional authenticated /api/v1/admin/* endpoints
// onto the RequireAdmin-protected adminMux.
//
// SECURITY INVARIANT: All /api/v1/admin/* endpoints MUST be registered exclusively
// via WithAdminRoutes onto adminMux — NEVER onto NewHandler's outer ServeMux (nor via
// WithPublicRoutes). Go's http.ServeMux matches more specific patterns before the
// "/api/v1/admin/" prefix, so any admin pattern registered on the outer mux would
// completely bypass RequireAdmin authentication, ADMIN_SUBS verification, and Origin checks.
func WithAdminRoutes(register func(adminMux *http.ServeMux, authSvc *auth.Service)) Option {
	return func(cfg *handlerConfig) {
		if register != nil {
			cfg.adminRoutes = append(cfg.adminRoutes, register)
		}
	}
}

// WithPublicRoutes registers non-admin routes (such as /api/v1/public/* and /api/v1/agent/ws)
// onto the outer ServeMux. Never register /api/v1/admin/* or /admin* routes here; use
// WithAdminRoutes instead so RequireAdmin cannot be bypassed.
func WithPublicRoutes(register func(mux *http.ServeMux)) Option {
	return func(cfg *handlerConfig) {
		if register != nil {
			cfg.publicRoutes = append(cfg.publicRoutes, register)
		}
	}
}

type healthResponse struct {
	Status  string `json:"status"`
	Version string `json:"version"`
}

type errorBody struct {
	Code    string         `json:"code"`
	Message string         `json:"message"`
	Details map[string]any `json:"details,omitempty"`
}

type errorResponse struct {
	Error errorBody `json:"error"`
}

// NewHandler constructs the root HTTP handler for the panel server.
//
// SECURITY INVARIANT: Never register /api/v1/admin/* handlers directly on the outer mux
// returned by NewHandler. Go's http.ServeMux gives precedence to more specific patterns
// (e.g. "GET /api/v1/admin/machines") over the "/api/v1/admin/" subtree handler, which
// would completely bypass RequireAdmin. Always register admin endpoints on adminMux via
// WithAdminRoutes.
func NewHandler(checker HealthChecker, staticFS fs.FS, logger *slog.Logger, opts ...Option) http.Handler {
	if logger == nil {
		logger = slog.Default()
	}

	var cfg handlerConfig
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}

	spaHandler := newSPAHandler(staticFS)

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), healthCheckTimeout)
		defer cancel()

		if checker == nil {
			writeJSON(w, http.StatusServiceUnavailable, errorResponse{
				Error: errorBody{
					Code:    "DB_UNAVAILABLE",
					Message: "数据库暂不可用",
				},
			})
			return
		}
		if err := checker.HealthCheck(ctx); err != nil {
			logger.ErrorContext(r.Context(), "healthz database check failed", slog.Any("error", err))
			writeJSON(w, http.StatusServiceUnavailable, errorResponse{
				Error: errorBody{
					Code:    "DB_UNAVAILABLE",
					Message: "数据库暂不可用",
				},
			})
			return
		}

		writeJSON(w, http.StatusOK, healthResponse{
			Status:  "ok",
			Version: version.Version,
		})
	})

	if cfg.authSvc != nil {
		mux.HandleFunc("/auth/login", cfg.authSvc.HandleLogin)
		mux.HandleFunc("/auth/callback", cfg.authSvc.HandleCallback)

		adminPageHandler := cfg.authSvc.GuardAdminPage(spaHandler)
		mux.Handle("/admin", adminPageHandler)
		mux.Handle("/admin/", adminPageHandler)

		adminMux := http.NewServeMux()
		adminMux.HandleFunc("/api/v1/admin/session", cfg.authSvc.HandleGetSession)
		adminMux.HandleFunc("/api/v1/admin/session/logout", cfg.authSvc.HandleLogout)
		for _, register := range cfg.adminRoutes {
			register(adminMux, cfg.authSvc)
		}

		protectedAdminAPI := cfg.authSvc.RequireAdmin(adminMux)
		mux.Handle("/api/v1/admin", protectedAdminAPI)
		mux.Handle("/api/v1/admin/", protectedAdminAPI)
	} else {
		// Fail closed on /admin and /api/v1/admin/* even if constructed without WithAuth in bare tests.
		failClosedAdminPage := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "Forbidden", http.StatusForbidden)
		})
		mux.Handle("/admin", failClosedAdminPage)
		mux.Handle("/admin/", failClosedAdminPage)

		failClosedAdminAPI := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			writeJSON(w, http.StatusUnauthorized, errorResponse{
				Error: errorBody{
					Code:    "UNAUTHORIZED",
					Message: "未登录或会话已失效",
				},
			})
		})
		mux.Handle("/api/v1/admin", failClosedAdminAPI)
		mux.Handle("/api/v1/admin/", failClosedAdminAPI)
	}

	for _, register := range cfg.publicRoutes {
		register(mux)
	}

	mux.Handle("/", spaHandler)
	return mux
}

func newSPAHandler(staticFS fs.FS) http.Handler {
	var fileServer http.Handler
	if staticFS != nil {
		fileServer = http.FileServerFS(staticFS)
	}

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.NotFound(w, r)
			return
		}

		cleanPath := path.Clean("/" + r.URL.Path)
		if cleanPath == "/api" || strings.HasPrefix(cleanPath, "/api/") ||
			cleanPath == "/auth" || strings.HasPrefix(cleanPath, "/auth/") ||
			hasHiddenSegment(cleanPath) {
			http.NotFound(w, r)
			return
		}

		if staticFS != nil && cleanPath != "/" {
			relPath := strings.TrimPrefix(cleanPath, "/")
			if info, err := fs.Stat(staticFS, relPath); err == nil && !info.IsDir() {
				fileServer.ServeHTTP(w, r)
				return
			}
		}

		if staticFS != nil {
			if indexBytes, err := fs.ReadFile(staticFS, "index.html"); err == nil {
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				w.WriteHeader(http.StatusOK)
				if r.Method == http.MethodGet {
					_, _ = w.Write(indexBytes)
				}
				return
			}
		}

		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		if r.Method == http.MethodGet {
			_, _ = w.Write([]byte(fallbackHTML))
		}
	})
}

func hasHiddenSegment(cleanPath string) bool {
	for _, seg := range strings.Split(cleanPath, "/") {
		if strings.HasPrefix(seg, ".") {
			return true
		}
	}
	return false
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}
