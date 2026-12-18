package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/Nanako1900/NanakoMonitor/internal/version"
)

type stubChecker struct {
	err error
}

func (s stubChecker) HealthCheck(context.Context) error {
	return s.err
}

func TestHealthzOK(t *testing.T) {
	h := NewHandler(stubChecker{}, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Fatalf("Content-Type = %q, want application/json", ct)
	}

	var got map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode json: %v", err)
	}
	if len(got) != 2 || got["status"] != "ok" || got["version"] != version.Version {
		t.Fatalf("body = %v, want status=ok version=%s", got, version.Version)
	}
}

func TestHealthzDBUnavailable(t *testing.T) {
	h := NewHandler(stubChecker{err: errors.New("sqlite closed")}, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", rec.Code)
	}

	var got errorResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode json: %v", err)
	}
	if got.Error.Code != "DB_UNAVAILABLE" || got.Error.Message == "" {
		t.Fatalf("error body = %+v, want code=DB_UNAVAILABLE", got)
	}
}

func TestSPAServesStaticAssetsAndBlocksDotfilesAndUnknownAPI(t *testing.T) {
	fsys := fstest.MapFS{
		".keep":         {Data: []byte("")},
		"index.html":    {Data: []byte("<!doctype html><title>SPA</title>")},
		"assets/app.js": {Data: []byte("console.log('ok');")},
	}
	h := NewHandler(stubChecker{}, fsys, slog.New(slog.NewTextHandler(io.Discard, nil)))

	// Root returns index.html.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "<title>SPA</title>") {
		t.Fatalf("GET / = %d %q", rec.Code, rec.Body.String())
	}

	// Static asset returns exact JS file.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/assets/app.js", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "console.log('ok');") {
		t.Fatalf("GET /assets/app.js = %d %q", rec.Code, rec.Body.String())
	}

	// Dotfile (.keep) must return 404.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/.keep", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("GET /.keep = %d, want 404", rec.Code)
	}

	// Unimplemented /api/* must return 404 rather than SPA HTML.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/unknown", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("GET /api/v1/unknown = %d, want 404", rec.Code)
	}

	// Bare handler without WithAuth must fail closed on /admin (403) and /api/v1/admin/* (401).
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/admin", nil))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("GET /admin without WithAuth = %d, want 403", rec.Code)
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/admin/session", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("GET /api/v1/admin/session without WithAuth = %d, want 401", rec.Code)
	}
}

func TestMultipleWithPublicRoutesCompose(t *testing.T) {
	h := NewHandler(
		stubChecker{},
		nil,
		slog.New(slog.NewTextHandler(io.Discard, nil)),
		WithPublicRoutes(func(mux *http.ServeMux) {
			mux.HandleFunc("GET /api/v1/public/a", func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte("a"))
			})
		}),
		WithPublicRoutes(func(mux *http.ServeMux) {
			mux.HandleFunc("GET /api/v1/public/b", func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte("b"))
			})
		}),
	)

	for _, path := range []string{"/api/v1/public/a", "/api/v1/public/b"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s = %d, want 200", path, rec.Code)
		}
	}
}
