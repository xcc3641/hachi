// Ported from crashlite internal/api/sentrycli.go @7ce0ebf (author: Hugo).

package sentrycli

import (
	"compress/gzip"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/xcc3641/hachi/internal/debugfiles"
)

// chunkStore stages sentry-cli chunks as <dir>/<token id>/<sha1>: written to
// a temp file, verified, then hard-linked into place (atomic, never
// overwrites, so concurrent uploads of one chunk are counted once). Chunks
// are scoped by upload token: assemble only sees chunks its own token
// uploaded.
type chunkStore struct {
	dir  string
	ttl  time.Duration
	max  int64
	log  *slog.Logger
	used atomic.Int64 // bytes staged; recounted on every prune

	initOnce sync.Once
	pruneMu  sync.Mutex
}

func newChunkStore(dir string, ttl time.Duration, max int64, log *slog.Logger) *chunkStore {
	return &chunkStore{dir: dir, ttl: ttl, max: max, log: log}
}

func scopeOf(tokenID int64) string { return strconv.FormatInt(tokenID, 10) }

func (c *chunkStore) path(scope, sha string) string { return filepath.Join(c.dir, scope, sha) }

// start counts what an earlier process left behind, once.
func (c *chunkStore) start() { c.initOnce.Do(c.recount) }

func (c *chunkStore) recount() {
	var n int64
	_ = filepath.WalkDir(c.dir, func(_ string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			if info, err := d.Info(); err == nil {
				n += info.Size()
			}
		}
		return nil
	})
	c.used.Store(n)
}

// prune drops chunks nobody referenced within ttl (assemble touches the
// chunks it sees) and recounts the total.
func (c *chunkStore) prune() {
	c.start()
	c.pruneMu.Lock()
	defer c.pruneMu.Unlock()
	files, bytes, err := debugfiles.PruneStaleFiles(c.dir, c.ttl)
	if err != nil {
		c.log.Warn("sentrycli: prune chunks", "err", err)
	}
	if files > 0 {
		c.log.Info("sentrycli: pruned stale chunks", "files", files, "bytes", bytes)
	}
	c.removeEmptyScopes()
	c.recount()
}

func (c *chunkStore) removeEmptyScopes() {
	entries, err := os.ReadDir(c.dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if e.IsDir() {
			_ = os.Remove(filepath.Join(c.dir, e.Name())) // fails unless empty
		}
	}
}

// room reports whether another chunk fits under the cap; when it does not, it
// prunes once and checks again.
func (c *chunkStore) room() bool {
	c.start()
	if c.used.Load()+ChunkSize <= c.max {
		return true
	}
	c.prune()
	return c.used.Load()+ChunkSize <= c.max
}

// has refreshes the chunk's mtime and reports whether it is staged. A chunk
// reported present must survive the prune that the following chunk-upload
// request may run (crashlite TestSentryCLIAssembleKeepsReportedChunksAcrossUpload).
func (c *chunkStore) has(scope, sha string) bool {
	now := time.Now()
	return os.Chtimes(c.path(scope, sha), now, now) == nil
}

func (c *chunkStore) remove(scope, sha string) {
	p := c.path(scope, sha)
	if info, err := os.Stat(p); err == nil && os.Remove(p) == nil {
		c.used.Add(-info.Size())
	}
}

type requestError struct {
	status int
	msg    string
}

func (e *requestError) Error() string { return e.msg }

func badRequest(format string, args ...any) error {
	return &requestError{http.StatusBadRequest, fmt.Sprintf(format, args...)}
}

// put stores one multipart part. want is the part's filename (the chunk's
// SHA-1, sentry-cli always sends it); gz says the part is gzip
// ("file_gzip"). An already staged chunk is drained and touched, not
// rewritten. Memory use is one copy buffer, whatever the chunk size.
func (c *chunkStore) put(scope string, part io.Reader, gz bool, want string) error {
	if want != "" && c.has(scope, want) {
		_, err := io.Copy(io.Discard, part)
		return err
	}
	dir := filepath.Join(c.dir, scope)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return err
	}
	src := part
	if gz {
		zr, err := gzip.NewReader(part)
		if err != nil {
			return badRequest("invalid gzip chunk")
		}
		defer zr.Close()
		src = zr
	}
	tmp, err := os.CreateTemp(dir, ".chunk-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	h := sha1.New()
	n, err := io.Copy(io.MultiWriter(tmp, h), io.LimitReader(src, ChunkSize+1))
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			return err
		}
		if gz {
			return badRequest("corrupt gzip chunk")
		}
		return err
	}
	if n > ChunkSize {
		return &requestError{http.StatusRequestEntityTooLarge, fmt.Sprintf("chunk exceeds %d bytes", ChunkSize)}
	}
	got := hex.EncodeToString(h.Sum(nil))
	if want != "" && got != want {
		return badRequest("chunk checksum mismatch")
	}
	switch err := os.Link(tmp.Name(), c.path(scope, got)); {
	case err == nil:
		c.used.Add(n)
	case errors.Is(err, fs.ErrExist):
		c.has(scope, got) // another request staged it first
	default:
		return err
	}
	return nil
}

// --- GET /api/0/organizations/{org}/chunk-upload/ ---

func (h *Handler) handleChunkOptions(w http.ResponseWriter, r *http.Request) {
	org := r.PathValue("org")
	writeJSON(w, http.StatusOK, map[string]any{
		"url":              h.baseURL(r) + "/api/0/organizations/" + url.PathEscape(org) + "/chunk-upload/",
		"chunkSize":        ChunkSize,
		"chunksPerRequest": ChunksPerRequest,
		"maxFileSize":      MaxFileSize,
		"maxRequestSize":   MaxRequestSize,
		"concurrency":      Concurrency,
		"hashAlgorithm":    "sha1",
		"compression":      []string{"gzip"},
		"accept": []string{
			"debug_files", "release_files", "pdbs", "sources", "bcsymbolmaps",
			"il2cpp", "portablepdbs", "artifact_bundles", "proguard", "dartsymbolmap",
		},
	})
}

// baseURL is the scheme://host sentry-cli must POST chunks to. Behind the
// Cloudflare tunnel the Host header is the public one and X-Forwarded-Proto
// is https. PublicHost only fills in when a proxy rewrote Host to loopback;
// a direct request to 127.0.0.1 keeps its own address (never redirect a local
// upload to production).
func (h *Handler) baseURL(r *http.Request) string {
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	proto := strings.ToLower(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")))
	if proto == "http" || proto == "https" {
		scheme = proto
	}
	host := r.Host
	if fh := strings.TrimSpace(r.Header.Get("X-Forwarded-Host")); validHost(fh) {
		host = fh
	}
	if h.o.PublicHost != "" && (host == "" || (proto != "" && isLoopback(host))) {
		host = h.o.PublicHost
	}
	return scheme + "://" + host
}

func validHost(s string) bool {
	if s == "" || len(s) > 255 {
		return false
	}
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune(".-:[]", c)) {
			return false
		}
	}
	return true
}

func isLoopback(host string) bool {
	h := host
	if i := strings.LastIndexByte(h, ':'); i >= 0 && !strings.HasSuffix(h, "]") {
		h = h[:i]
	}
	h = strings.Trim(h, "[]")
	return h == "localhost" || h == "::1" || strings.HasPrefix(h, "127.")
}

// --- POST /api/0/organizations/{org}/chunk-upload/ ---

func (h *Handler) handleChunkUpload(w http.ResponseWriter, r *http.Request) {
	scope := scopeOf(principal(r).TokenID)
	r.Body = http.MaxBytesReader(w, r.Body, MaxRequestSize+1<<20)
	mr, err := r.MultipartReader()
	if err != nil {
		writeDetail(w, http.StatusBadRequest, "expected multipart/form-data")
		return
	}
	count := 0
	for {
		part, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			h.chunkError(w, r, err)
			return
		}
		if err := h.chunkPart(scope, part, &count); err != nil {
			_ = part.Close()
			h.chunkError(w, r, err)
			return
		}
		_ = part.Close()
	}
	writeJSON(w, http.StatusOK, map[string]any{})
}

func (h *Handler) chunkPart(scope string, part *multipart.Part, count *int) error {
	field := part.FormName()
	if field != "file" && field != "file_gzip" {
		return nil
	}
	if *count++; *count > ChunksPerRequest {
		return badRequest("more than %d chunks in one request", ChunksPerRequest)
	}
	want := strings.ToLower(strings.TrimSpace(part.FileName()))
	if want != "" && !isSHA1Hex(want) {
		return badRequest("chunk filename must be its sha1")
	}
	if !h.chunks.room() {
		return &requestError{http.StatusServiceUnavailable, "chunk staging area is full, retry later"}
	}
	return h.chunks.put(scope, part, field == "file_gzip", want)
}

func (h *Handler) chunkError(w http.ResponseWriter, r *http.Request, err error) {
	var re *requestError
	var mbe *http.MaxBytesError
	switch {
	case errors.As(err, &re):
		if re.status == http.StatusServiceUnavailable {
			w.Header().Set("Retry-After", "60")
		}
		writeDetail(w, re.status, re.msg)
	case errors.As(err, &mbe):
		writeDetail(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("request exceeds %d bytes", MaxRequestSize))
	case errors.Is(err, io.ErrUnexpectedEOF), strings.Contains(err.Error(), "multipart"):
		writeDetail(w, http.StatusBadRequest, "invalid multipart body")
	default:
		h.internal(w, r, "store chunk", err)
	}
}

func isSHA1Hex(s string) bool {
	if len(s) != 40 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}
