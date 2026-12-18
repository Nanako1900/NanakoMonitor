package history

import (
	"compress/gzip"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
)

var gzipWriterPool = sync.Pool{
	New: func() any {
		return gzip.NewWriter(io.Discard)
	},
}

// withGzip compresses HTTP responses with gzip when the client advertises
// support via Accept-Encoding, and sets Vary: Accept-Encoding on the response.
func withGzip(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		addVaryAcceptEncoding(w.Header())

		if r.Method == http.MethodHead ||
			r.Header.Get("Upgrade") != "" ||
			r.Header.Get("Range") != "" ||
			!acceptsGzip(r.Header) {
			next.ServeHTTP(w, r)
			return
		}

		gw := &gzipResponseWriter{ResponseWriter: w}
		defer gw.Close()
		next.ServeHTTP(gw, r)
	})
}

func addVaryAcceptEncoding(h http.Header) {
	for _, line := range h.Values("Vary") {
		for _, token := range strings.Split(line, ",") {
			if strings.EqualFold(strings.TrimSpace(token), "Accept-Encoding") {
				return
			}
		}
	}
	h.Add("Vary", "Accept-Encoding")
}

func acceptsGzip(header http.Header) bool {
	found := false
	for _, line := range header.Values("Accept-Encoding") {
		for _, part := range strings.Split(line, ",") {
			part = strings.TrimSpace(part)
			if part == "" {
				continue
			}
			coding, params, hasParams := strings.Cut(part, ";")
			if !strings.EqualFold(strings.TrimSpace(coding), "gzip") {
				continue
			}
			q := 1.0
			if hasParams {
				var ok bool
				q, ok = parseQValue(params)
				if !ok {
					continue
				}
			}
			if q == 0 {
				return false
			}
			found = true
		}
	}
	return found
}

func parseQValue(params string) (float64, bool) {
	q := 1.0
	seenQ := false
	for _, rawParam := range strings.Split(params, ";") {
		rawParam = strings.TrimSpace(rawParam)
		if rawParam == "" {
			continue
		}
		k, v, ok := strings.Cut(rawParam, "=")
		if !ok {
			if strings.EqualFold(rawParam, "q") {
				return 0, false
			}
			continue
		}
		if !strings.EqualFold(strings.TrimSpace(k), "q") {
			continue
		}
		if seenQ {
			return 0, false
		}
		seenQ = true
		parsed, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
		if err != nil || math.IsNaN(parsed) || parsed < 0 || parsed > 1 {
			return 0, false
		}
		q = parsed
	}
	return q, true
}

type gzipResponseWriter struct {
	http.ResponseWriter
	gz          *gzip.Writer
	wroteHeader bool
	compress    bool
}

func (g *gzipResponseWriter) WriteHeader(code int) {
	if g.wroteHeader {
		return
	}
	g.wroteHeader = true

	if statusAllowsCompressedBody(code) && g.Header().Get("Content-Encoding") == "" {
		g.Header().Del("Content-Length")
		g.Header().Set("Content-Encoding", "gzip")
		g.compress = true
	}
	g.ResponseWriter.WriteHeader(code)
}

func (g *gzipResponseWriter) Write(b []byte) (int, error) {
	if !g.wroteHeader {
		if g.Header().Get("Content-Type") == "" {
			g.Header().Set("Content-Type", http.DetectContentType(b))
		}
		g.WriteHeader(http.StatusOK)
	}
	if !g.compress {
		return g.ResponseWriter.Write(b)
	}
	g.ensureWriter()
	return g.gz.Write(b)
}

func (g *gzipResponseWriter) ensureWriter() {
	if g.gz == nil {
		gz := gzipWriterPool.Get().(*gzip.Writer)
		gz.Reset(g.ResponseWriter)
		g.gz = gz
	}
}

func (g *gzipResponseWriter) Flush() {
	if g.gz != nil {
		_ = g.gz.Flush()
	}
	if flusher, ok := g.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

func (g *gzipResponseWriter) Unwrap() http.ResponseWriter {
	return g.ResponseWriter
}

func (g *gzipResponseWriter) Close() {
	if g.compress && g.gz == nil {
		g.ensureWriter()
	}
	if g.gz != nil {
		_ = g.gz.Close()
		g.gz.Reset(io.Discard)
		gzipWriterPool.Put(g.gz)
		g.gz = nil
	}
}

func statusAllowsCompressedBody(code int) bool {
	return code >= 200 && code != http.StatusNoContent && code != http.StatusNotModified
}
