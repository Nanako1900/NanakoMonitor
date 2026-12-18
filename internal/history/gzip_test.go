package history_test

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/Nanako1900/NanakoMonitor/internal/auth"
	"github.com/Nanako1900/NanakoMonitor/internal/history"
	"github.com/Nanako1900/NanakoMonitor/internal/machines"
	"github.com/Nanako1900/NanakoMonitor/internal/protocol"
	"github.com/Nanako1900/NanakoMonitor/internal/server"
)

func TestHistoryGzip_WithGzip_WithoutGzip_AndOutOfScopeRoutes(t *testing.T) {
	store, _ := openTestStore(t)
	ctx := context.Background()

	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	nowUnix := now.Unix()

	const publicURL = "https://monitor.example.com"

	authSvc, err := auth.NewService(auth.Config{
		PublicURL:    publicURL,
		OAuthBaseURL: "https://api.nanako.org",
		ClientID:     "cid",
		ClientSecret: "csecret",
		AdminSubs:    []string{"admin-sub-1"},
		PanelVersion: "v0.1.0",
	}, store, discardLogger())
	if err != nil {
		t.Fatalf("auth.NewService: %v", err)
	}

	histSvc, err := history.NewService(history.Config{
		Now: func() time.Time { return now },
	}, store, discardLogger())
	if err != nil {
		t.Fatalf("history.NewService: %v", err)
	}

	machSvc, err := machines.NewService(machines.Config{
		PublicURL:        publicURL,
		SessionValidator: authSvc.IsSessionValid,
		Now:              func() time.Time { return now },
		OnMetricsBatch:   histSvc.IngestMetricsBatch,
		OnPingBatch:      histSvc.IngestPingBatch,
	}, store, discardLogger())
	if err != nil {
		t.Fatalf("machines.NewService: %v", err)
	}
	defer machSvc.Close()

	pubMachine, err := machSvc.CreateMachine(ctx, machines.CreateMachineParams{Name: "公开节点", IsPublic: true})
	if err != nil {
		t.Fatalf("CreateMachine public: %v", err)
	}
	privMachine, err := machSvc.CreateMachine(ctx, machines.CreateMachineParams{Name: "私有节点", IsPublic: false})
	if err != nil {
		t.Fatalf("CreateMachine private: %v", err)
	}
	insertTestTarget(t, store, "target-1", "all", 1, false)

	// Populate enough data points so gzip compression measurably shrinks the JSON payload.
	var metricPts []protocol.MetricsPoint
	var pingRecs []protocol.PingRecord
	for i := 60; i >= 1; i-- {
		metricPts = append(metricPts, samplePoint(nowUnix-int64(i)*30, 35.5, 125000, 64000))
		pingRecs = append(pingRecs, pingRecord("target-1", nowUnix-int64(i)*60, 60, 1, 24.5))
	}
	for _, mid := range []string{pubMachine.Machine.ID, privMachine.Machine.ID} {
		if _, err := histSvc.IngestMetricsBatch(ctx, mid, protocol.MetricsBatchPayload{
			BatchID: "m-seed",
			Points:  metricPts,
		}); err != nil {
			t.Fatalf("IngestMetricsBatch %s: %v", mid, err)
		}
		if _, err := histSvc.IngestPingBatch(ctx, mid, protocol.PingBatchPayload{
			BatchID: "p-seed",
			Records: pingRecs,
		}); err != nil {
			t.Fatalf("IngestPingBatch %s: %v", mid, err)
		}
	}
	if err := histSvc.CatchUpRollup(ctx, now); err != nil {
		t.Fatalf("CatchUpRollup: %v", err)
	}

	staticFS := fstest.MapFS{
		"index.html":    {Data: []byte("<!doctype html><title>NanakoMonitor</title>" + strings.Repeat(" ", 512))},
		"assets/app.js": {Data: []byte("console.log('nanako');" + strings.Repeat(" ", 512))},
	}

	handler := server.NewHandler(
		store,
		staticFS,
		discardLogger(),
		server.WithAuth(authSvc),
		server.WithPublicRoutes(machSvc.RegisterPublicRoutes),
		server.WithPublicRoutes(histSvc.RegisterPublicRoutes),
		server.WithAdminRoutes(machSvc.RegisterAdminRoutes),
		server.WithAdminRoutes(histSvc.RegisterAdminRoutes),
	)

	ts := httptest.NewServer(handler)
	defer ts.Close()

	// Disable automatic Transport compression/decompression so tests inspect exact wire headers and bytes.
	rawClient := &http.Client{
		Transport: &http.Transport{DisableCompression: true},
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	mintSession := func(rawToken, sub string) {
		t.Helper()
		sum := sha256.Sum256([]byte(rawToken))
		hash := hex.EncodeToString(sum[:])
		if _, err := store.Writer.ExecContext(ctx,
			"INSERT INTO sessions (token_hash, sub, name, picture, created_at, expires_at) VALUES (?, ?, 'admin', '', ?, ?)",
			hash, sub, nowUnix, nowUnix+604800,
		); err != nil {
			t.Fatalf("insert session: %v", err)
		}
	}

	adminToken := "s_valid_admin_token_for_gzip_test"
	mintSession(adminToken, "admin-sub-1")
	removedAdminToken := "s_removed_admin_token_for_gzip_test"
	mintSession(removedAdminToken, "removed-sub")

	doRequest := func(method, path, acceptEncoding, sessionCookie string, extraHeaders map[string]string) (*http.Response, []byte) {
		t.Helper()
		req, err := http.NewRequest(method, ts.URL+path, nil)
		if err != nil {
			t.Fatalf("NewRequest %s %s: %v", method, path, err)
		}
		if acceptEncoding != "" {
			req.Header.Set("Accept-Encoding", acceptEncoding)
		}
		if sessionCookie != "" {
			req.AddCookie(&http.Cookie{Name: "nanako_session", Value: sessionCookie})
		}
		for k, v := range extraHeaders {
			req.Header.Set(k, v)
		}
		resp, err := rawClient.Do(req)
		if err != nil {
			t.Fatalf("Do %s %s: %v", method, path, err)
		}
		defer func() { _ = resp.Body.Close() }()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("ReadAll %s %s: %v", method, path, err)
		}
		return resp, body
	}

	hasVaryAcceptEncoding := func(h http.Header) bool {
		for _, line := range h.Values("Vary") {
			for _, tok := range strings.Split(line, ",") {
				if strings.EqualFold(strings.TrimSpace(tok), "Accept-Encoding") {
					return true
				}
			}
		}
		return false
	}

	decompressGzip := func(raw []byte) []byte {
		t.Helper()
		if len(raw) < 2 || raw[0] != 0x1f || raw[1] != 0x8b {
			t.Fatalf("expected gzip magic bytes 1f 8b, got prefix %x (len=%d)", raw[:min(len(raw), 8)], len(raw))
		}
		zr, err := gzip.NewReader(bytes.NewReader(raw))
		if err != nil {
			t.Fatalf("gzip.NewReader: %v", err)
		}
		defer func() { _ = zr.Close() }()
		plain, err := io.ReadAll(zr)
		if err != nil {
			t.Fatalf("read gzip stream: %v", err)
		}
		return plain
	}

	historyRoutes := []struct {
		name   string
		path   string
		cookie string
	}{
		{
			name: "public metrics",
			path: fmt.Sprintf("/api/v1/public/machines/%s/metrics?range=1h", pubMachine.Machine.ID),
		},
		{
			name: "public ping",
			path: fmt.Sprintf("/api/v1/public/machines/%s/ping?range=1h", pubMachine.Machine.ID),
		},
		{
			name:   "admin metrics",
			path:   fmt.Sprintf("/api/v1/admin/machines/%s/metrics?range=1h", privMachine.Machine.ID),
			cookie: adminToken,
		},
		{
			name:   "admin ping",
			path:   fmt.Sprintf("/api/v1/admin/machines/%s/ping?range=1h", privMachine.Machine.ID),
			cookie: adminToken,
		},
	}

	// 1. Without gzip (missing header, non-gzip encodings, q=0, malformed q): uncompressed JSON.
	nonGzipHeaders := []string{
		"",
		"identity",
		"br, zstd",
		"gzip;q=0",
		"gzip; q=0.000, identity;q=1.0",
		"gzip;q=invalid",
	}
	uncompressedBodies := make(map[string][]byte, len(historyRoutes))

	for _, rt := range historyRoutes {
		for _, ae := range nonGzipHeaders {
			resp, raw := doRequest(http.MethodGet, rt.path, ae, rt.cookie, nil)
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("%s (AE=%q): status = %d, want 200; body=%s", rt.name, ae, resp.StatusCode, string(raw))
			}
			if gotCE := resp.Header.Get("Content-Encoding"); gotCE != "" {
				t.Fatalf("%s (AE=%q): Content-Encoding = %q, want empty", rt.name, ae, gotCE)
			}
			if !hasVaryAcceptEncoding(resp.Header) {
				t.Fatalf("%s (AE=%q): missing Vary: Accept-Encoding (got Vary=%v)", rt.name, ae, resp.Header.Values("Vary"))
			}
			if !json.Valid(raw) {
				t.Fatalf("%s (AE=%q): body is not valid uncompressed JSON", rt.name, ae)
			}
			if ae == "" {
				uncompressedBodies[rt.name] = raw
			}
		}
	}

	// 2. With gzip (exact "gzip", multi-coding "deflate, gzip, br", case-insensitive "GZIP;q=0.8"):
	// returns Content-Encoding: gzip + Vary: Accept-Encoding, smaller wire payload, exact JSON after gunzip.
	gzipHeaders := []string{
		"gzip",
		"deflate, gzip, br, zstd",
		"br;q=1.0, GZIP;q=0.8",
	}
	for _, rt := range historyRoutes {
		wantPlain := uncompressedBodies[rt.name]
		for _, ae := range gzipHeaders {
			resp, raw := doRequest(http.MethodGet, rt.path, ae, rt.cookie, nil)
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("%s (AE=%q): status = %d, want 200", rt.name, ae, resp.StatusCode)
			}
			if gotCE := resp.Header.Get("Content-Encoding"); gotCE != "gzip" {
				t.Fatalf("%s (AE=%q): Content-Encoding = %q, want gzip", rt.name, ae, gotCE)
			}
			if !hasVaryAcceptEncoding(resp.Header) {
				t.Fatalf("%s (AE=%q): missing Vary: Accept-Encoding (got Vary=%v)", rt.name, ae, resp.Header.Values("Vary"))
			}
			if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
				t.Fatalf("%s (AE=%q): Content-Type = %q, want application/json", rt.name, ae, ct)
			}
			if cc := resp.Header.Get("Cache-Control"); cc != "no-store" {
				t.Fatalf("%s (AE=%q): Cache-Control = %q, want no-store", rt.name, ae, cc)
			}
			if len(raw) >= len(wantPlain) {
				t.Fatalf("%s (AE=%q): compressed len=%d is not smaller than uncompressed len=%d", rt.name, ae, len(raw), len(wantPlain))
			}
			plain := decompressGzip(raw)
			if !bytes.Equal(plain, wantPlain) {
				t.Fatalf("%s (AE=%q): decompressed payload differs from uncompressed payload", rt.name, ae)
			}
		}
	}

	// Verify 30d and 1y ranges as well as 400/404 error responses on history endpoints with gzip.
	for _, path := range []string{
		fmt.Sprintf("/api/v1/public/machines/%s/metrics?range=30d", pubMachine.Machine.ID),
		fmt.Sprintf("/api/v1/public/machines/%s/metrics?range=1y", pubMachine.Machine.ID),
		fmt.Sprintf("/api/v1/public/machines/%s/ping?range=30d", pubMachine.Machine.ID),
		fmt.Sprintf("/api/v1/public/machines/%s/ping?range=1y", pubMachine.Machine.ID),
	} {
		resp, raw := doRequest(http.MethodGet, path, "gzip", "", nil)
		if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Encoding") != "gzip" || !hasVaryAcceptEncoding(resp.Header) {
			t.Fatalf("GET %s: status=%d CE=%q Vary=%v", path, resp.StatusCode, resp.Header.Get("Content-Encoding"), resp.Header.Values("Vary"))
		}
		if !json.Valid(decompressGzip(raw)) {
			t.Fatalf("GET %s: decompressed payload is not valid JSON", path)
		}
	}

	// Error and unauthorized-visibility paths on public history routes (400 INVALID_RANGE, 404 private machine).
	respBadRange, rawBadRange := doRequest(http.MethodGet, fmt.Sprintf("/api/v1/public/machines/%s/metrics?range=bad", pubMachine.Machine.ID), "gzip", "", nil)
	if respBadRange.StatusCode != http.StatusBadRequest || respBadRange.Header.Get("Content-Encoding") != "gzip" || !hasVaryAcceptEncoding(respBadRange.Header) {
		t.Fatalf("400 bad range with gzip: status=%d CE=%q Vary=%v", respBadRange.StatusCode, respBadRange.Header.Get("Content-Encoding"), respBadRange.Header.Values("Vary"))
	}
	if !strings.Contains(string(decompressGzip(rawBadRange)), "INVALID_RANGE") {
		t.Fatalf("400 bad range body missing INVALID_RANGE")
	}

	respPrivOnPub, rawPrivOnPub := doRequest(http.MethodGet, fmt.Sprintf("/api/v1/public/machines/%s/ping?range=1h", privMachine.Machine.ID), "gzip", "", nil)
	if respPrivOnPub.StatusCode != http.StatusNotFound || respPrivOnPub.Header.Get("Content-Encoding") != "gzip" {
		t.Fatalf("404 private machine on public ping: status=%d CE=%q", respPrivOnPub.StatusCode, respPrivOnPub.Header.Get("Content-Encoding"))
	}
	if !strings.Contains(string(decompressGzip(rawPrivOnPub)), "MACHINE_NOT_FOUND") {
		t.Fatalf("404 private machine body missing MACHINE_NOT_FOUND")
	}

	// HEAD request with Accept-Encoding: gzip must not emit a gzip body.
	respHead, rawHead := doRequest(http.MethodHead, fmt.Sprintf("/api/v1/public/machines/%s/metrics?range=1h", pubMachine.Machine.ID), "gzip", "", nil)
	if respHead.StatusCode != http.StatusOK || len(rawHead) != 0 || respHead.Header.Get("Content-Encoding") != "" || !hasVaryAcceptEncoding(respHead.Header) {
		t.Fatalf("HEAD metrics with gzip: status=%d len=%d CE=%q Vary=%v",
			respHead.StatusCode, len(rawHead), respHead.Header.Get("Content-Encoding"), respHead.Header.Values("Vary"))
	}

	// 3. Out-of-scope routes MUST NOT compress even when Accept-Encoding: gzip is sent
	// (including other APIs, WebSocket endpoints, OAuth/login/session routes, SPA assets,
	// and unauthenticated/forbidden RequireAdmin rejections before reaching adminMux).
	outOfScopeCases := []struct {
		name       string
		method     string
		path       string
		cookie     string
		headers    map[string]string
		wantStatus int
	}{
		{name: "healthz", method: http.MethodGet, path: "/healthz", wantStatus: http.StatusOK},
		{name: "spa index", method: http.MethodGet, path: "/", wantStatus: http.StatusOK},
		{name: "static asset", method: http.MethodGet, path: "/assets/app.js", wantStatus: http.StatusOK},
		{name: "oauth login redirect", method: http.MethodGet, path: "/auth/login", wantStatus: http.StatusFound},
		{name: "admin page redirect unauth", method: http.MethodGet, path: "/admin", wantStatus: http.StatusFound},
		{name: "admin page html auth", method: http.MethodGet, path: "/admin", cookie: adminToken, wantStatus: http.StatusOK},
		{name: "public machines list", method: http.MethodGet, path: "/api/v1/public/machines", wantStatus: http.StatusOK},
		{name: "public machine detail", method: http.MethodGet, path: "/api/v1/public/machines/" + pubMachine.Machine.ID, wantStatus: http.StatusOK},
		{name: "public ws non-upgrade", method: http.MethodGet, path: "/api/v1/public/ws", wantStatus: http.StatusBadRequest},
		{name: "agent ws unauthorized", method: http.MethodGet, path: "/api/v1/agent/ws", wantStatus: http.StatusUnauthorized},
		{name: "admin session unauth", method: http.MethodGet, path: "/api/v1/admin/session", wantStatus: http.StatusUnauthorized},
		{name: "admin session auth", method: http.MethodGet, path: "/api/v1/admin/session", cookie: adminToken, wantStatus: http.StatusOK},
		{name: "admin machines list", method: http.MethodGet, path: "/api/v1/admin/machines", cookie: adminToken, wantStatus: http.StatusOK},
		{name: "admin machine detail", method: http.MethodGet, path: "/api/v1/admin/machines/" + privMachine.Machine.ID, cookie: adminToken, wantStatus: http.StatusOK},
		{name: "admin ping targets list", method: http.MethodGet, path: "/api/v1/admin/ping-targets", cookie: adminToken, wantStatus: http.StatusOK},
		{
			name:       "admin ws non-upgrade",
			method:     http.MethodGet,
			path:       "/api/v1/admin/ws",
			cookie:     adminToken,
			headers:    map[string]string{"Origin": publicURL},
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "admin metrics unauthenticated 401",
			method:     http.MethodGet,
			path:       fmt.Sprintf("/api/v1/admin/machines/%s/metrics?range=1h", privMachine.Machine.ID),
			wantStatus: http.StatusUnauthorized,
		},
		{
			name:       "admin ping unauthenticated 401",
			method:     http.MethodGet,
			path:       fmt.Sprintf("/api/v1/admin/machines/%s/ping?range=1h", privMachine.Machine.ID),
			wantStatus: http.StatusUnauthorized,
		},
		{
			name:       "admin metrics removed sub 403",
			method:     http.MethodGet,
			path:       fmt.Sprintf("/api/v1/admin/machines/%s/metrics?range=1h", privMachine.Machine.ID),
			cookie:     removedAdminToken,
			wantStatus: http.StatusForbidden,
		},
		{
			name:       "admin session logout",
			method:     http.MethodPost,
			path:       "/api/v1/admin/session/logout",
			cookie:     adminToken,
			headers:    map[string]string{"Origin": publicURL},
			wantStatus: http.StatusNoContent,
		},
	}

	for _, tc := range outOfScopeCases {
		resp, raw := doRequest(tc.method, tc.path, "gzip, deflate, br", tc.cookie, tc.headers)
		if resp.StatusCode != tc.wantStatus {
			t.Fatalf("out-of-scope %s (%s %s): status = %d, want %d; body=%s",
				tc.name, tc.method, tc.path, resp.StatusCode, tc.wantStatus, string(raw))
		}
		if gotCE := resp.Header.Get("Content-Encoding"); gotCE != "" {
			t.Fatalf("out-of-scope %s (%s %s): Content-Encoding = %q, want empty (must not compress)",
				tc.name, tc.method, tc.path, gotCE)
		}
		if len(raw) >= 2 && raw[0] == 0x1f && raw[1] == 0x8b {
			t.Fatalf("out-of-scope %s (%s %s): body unexpectedly starts with gzip magic bytes",
				tc.name, tc.method, tc.path)
		}
	}
}
