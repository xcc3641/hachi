package httpd

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"

	"github.com/xcc3641/hachi/pkg/api"
)

type bodyLimitKey struct{}

func bodyLimit(r *http.Request) int64 {
	if n, ok := r.Context().Value(bodyLimitKey{}).(int64); ok && n > 0 {
		return n
	}
	return DefaultBodyLimit
}

var errTooLarge = errors.New("body too large")

// ReadJSON decodes the JSON request body into v. It accepts
// Content-Encoding: gzip and caps the body (compressed and decompressed) at
// the route's BodyLimit (default 1MB). Unknown fields are ignored (wire.md
// §10). On failure it has already written 400 invalid_request or 413
// too_large and returns false.
func ReadJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	limit := bodyLimit(r)
	var rd io.Reader = http.MaxBytesReader(w, r.Body, limit)
	switch enc := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Encoding"))); enc {
	case "", "identity":
	case "gzip":
		zr, err := gzip.NewReader(rd)
		if err != nil {
			writeBodyError(w, err, "bad gzip body")
			return false
		}
		defer zr.Close()
		rd = &capReader{r: zr, left: limit}
	default:
		WriteError(w, http.StatusBadRequest, string(api.CodeInvalidRequest), "unsupported Content-Encoding "+enc)
		return false
	}
	data, err := io.ReadAll(rd)
	if err != nil {
		writeBodyError(w, err, "cannot read body")
		return false
	}
	if len(bytes.TrimSpace(data)) == 0 {
		WriteError(w, http.StatusBadRequest, string(api.CodeInvalidRequest), "empty body")
		return false
	}
	if err := json.Unmarshal(data, v); err != nil {
		WriteError(w, http.StatusBadRequest, string(api.CodeInvalidRequest), "bad JSON: "+err.Error())
		return false
	}
	return true
}

func writeBodyError(w http.ResponseWriter, err error, msg string) {
	var mbe *http.MaxBytesError
	if errors.As(err, &mbe) || errors.Is(err, errTooLarge) {
		WriteError(w, http.StatusRequestEntityTooLarge, string(api.CodeTooLarge), "request body too large")
		return
	}
	WriteError(w, http.StatusBadRequest, string(api.CodeInvalidRequest), msg)
}

// capReader fails with errTooLarge once more than left bytes come out.
type capReader struct {
	r    io.Reader
	left int64
}

func (c *capReader) Read(p []byte) (int, error) {
	if c.left < 0 {
		return 0, errTooLarge
	}
	if int64(len(p)) > c.left+1 {
		p = p[:c.left+1]
	}
	n, err := c.r.Read(p)
	c.left -= int64(n)
	if c.left < 0 {
		return n, errTooLarge
	}
	return n, err
}

// --- gzip responses ---

var gzPool = sync.Pool{New: func() any { return gzip.NewWriter(io.Discard) }}

// Gzip compresses the response when the client sent Accept-Encoding: gzip
// and the handler did not set its own Content-Encoding.
func Gzip(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !acceptsGzip(r.Header.Get("Accept-Encoding")) {
			next.ServeHTTP(w, r)
			return
		}
		gw := &gzipWriter{ResponseWriter: w}
		defer gw.close()
		next.ServeHTTP(gw, r)
	})
}

func acceptsGzip(h string) bool {
	for _, part := range strings.Split(h, ",") {
		name, params, _ := strings.Cut(strings.TrimSpace(part), ";")
		if !strings.EqualFold(strings.TrimSpace(name), "gzip") {
			continue
		}
		p := strings.ReplaceAll(params, " ", "")
		return p != "q=0" && p != "q=0.0" && p != "q=0.00" && p != "q=0.000"
	}
	return false
}

type gzipWriter struct {
	http.ResponseWriter
	zw      *gzip.Writer
	started bool
}

func (g *gzipWriter) WriteHeader(code int) {
	if g.started {
		return
	}
	g.started = true
	h := g.Header()
	h.Add("Vary", "Accept-Encoding")
	if h.Get("Content-Encoding") == "" && code >= 200 && code != http.StatusNoContent && code != http.StatusNotModified {
		h.Set("Content-Encoding", "gzip")
		h.Del("Content-Length")
		g.zw = gzPool.Get().(*gzip.Writer)
		g.zw.Reset(g.ResponseWriter)
	}
	g.ResponseWriter.WriteHeader(code)
}

func (g *gzipWriter) Write(b []byte) (int, error) {
	if !g.started {
		g.WriteHeader(http.StatusOK)
	}
	if g.zw != nil {
		return g.zw.Write(b)
	}
	return g.ResponseWriter.Write(b)
}

// Flush pushes compressed bytes through (http.ResponseController).
func (g *gzipWriter) Flush() {
	if g.zw != nil {
		_ = g.zw.Flush()
	}
	_ = http.NewResponseController(g.ResponseWriter).Flush()
}

func (g *gzipWriter) Unwrap() http.ResponseWriter { return g.ResponseWriter }

func (g *gzipWriter) close() {
	if g.zw != nil {
		_ = g.zw.Close()
		gzPool.Put(g.zw)
		g.zw = nil
	}
}
