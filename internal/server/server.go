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

	"github.com/Nanako1900/NanakoMonitor/internal/version"
)

const healthCheckTimeout = 2 * time.Second

const fallbackHTML = `<!doctype html><html lang="zh-CN"><head><meta charset="UTF-8"><meta name="viewport" content="width=device-width, initial-scale=1.0"><title>NanakoMonitor</title></head><body><div id="root">NanakoMonitor</div></body></html>`

// HealthChecker probes backing storage availability for GET /healthz.
type HealthChecker interface {
	HealthCheck(ctx context.Context) error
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
func NewHandler(checker HealthChecker, staticFS fs.FS, logger *slog.Logger) http.Handler {
	if logger == nil {
		logger = slog.Default()
	}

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

	mux.Handle("/", newSPAHandler(staticFS))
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
		if cleanPath == "/api" || strings.HasPrefix(cleanPath, "/api/") || hasHiddenSegment(cleanPath) {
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
