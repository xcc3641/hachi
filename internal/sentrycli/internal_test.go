package sentrycli

import (
	"bytes"
	"crypto/sha1"
	"crypto/tls"
	"encoding/hex"
	"io"
	"log/slog"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestBaseURL(t *testing.T) {
	cases := []struct {
		name, public, host string
		hdr                map[string]string
		tls                bool
		want               string
	}{
		{"direct local", "", "127.0.0.1:18125", nil, false, "http://127.0.0.1:18125"},
		{"direct local ignores public host", "sentry.example.com", "127.0.0.1:18125", nil, false, "http://127.0.0.1:18125"},
		{"tunnel keeps Host", "", "sentry.example.com", map[string]string{"X-Forwarded-Proto": "https"}, false, "https://sentry.example.com"},
		{"tunnel rewrote Host to loopback", "sentry.example.com", "127.0.0.1:18100", map[string]string{"X-Forwarded-Proto": "https"}, false, "https://sentry.example.com"},
		{"X-Forwarded-Host", "", "127.0.0.1", map[string]string{"X-Forwarded-Proto": "https", "X-Forwarded-Host": "up.example.com"}, false, "https://up.example.com"},
		{"bogus X-Forwarded-Host ignored", "", "h.example.com", map[string]string{"X-Forwarded-Host": "a b/c"}, false, "http://h.example.com"},
		{"bogus proto ignored", "", "h.example.com", map[string]string{"X-Forwarded-Proto": "gopher"}, false, "http://h.example.com"},
		{"TLS", "", "h.example.com", nil, true, "https://h.example.com"},
	}
	for _, c := range cases {
		h := New(Options{PublicHost: c.public, DataDir: t.TempDir()})
		r := httptest.NewRequest("GET", "/", nil)
		r.Host = c.host
		for k, v := range c.hdr {
			r.Header.Set(k, v)
		}
		if c.tls {
			r.TLS = &tls.ConnectionState{}
		}
		if got := h.baseURL(r); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

func TestPathPattern(t *testing.T) {
	for in, want := range map[string]string{
		"/api/0/": "/api/0/",
		"/api/0/projects/crashlite/clipapp/files/dsyms/unknown/":  "/api/0/projects/{org}/{project}/files/dsyms/unknown/",
		"/api/0/organizations/crashlite/releases/a%2B1/files/":    "/api/0/organizations/{org}/releases/{version}/files/",
		"/api/0/organizations/x/issues/12345/":                    "/api/0/organizations/{org}/issues/{id}/",
		"/api/0/organizations/x/chunk-upload/0eb85352-5a3b-88e7/": "/api/0/organizations/{org}/chunk-upload/{id}/",
	} {
		if got := pathPattern(in); got != want {
			t.Errorf("pathPattern(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestCatFileReadAt(t *testing.T) {
	dir := t.TempDir()
	cs := newChunkStore(dir, DefaultChunkTTL, DefaultMaxStaged, slog.New(slog.DiscardHandler))
	parts := [][]byte{[]byte("hello "), []byte("chunked "), []byte("world")}
	var sums []string
	for _, p := range parts {
		if err := cs.put("1", bytes.NewReader(p), false, ""); err != nil {
			t.Fatal(err)
		}
		sums = append(sums, sha1Of(p))
	}
	cat, err := openChunks(cs, "1", sums)
	if err != nil {
		t.Fatal(err)
	}
	defer cat.Close()
	whole := []byte("hello chunked world")
	for off := 0; off <= len(whole); off++ {
		for n := 0; n <= len(whole)-off+2; n++ {
			buf := make([]byte, n)
			got, err := cat.ReadAt(buf, int64(off))
			wantN := min(n, len(whole)-off)
			if got != wantN || !bytes.Equal(buf[:got], whole[off:off+wantN]) {
				t.Fatalf("ReadAt(%d, %d) = %d %q", off, n, got, buf[:got])
			}
			if (wantN < n) != (err == io.EOF) {
				t.Fatalf("ReadAt(%d, %d) err = %v", off, n, err)
			}
		}
	}
	if bad, ok, err := cat.verify(sha1Of(whole)); bad != "" || !ok || err != nil {
		t.Fatalf("verify = %q %v %v", bad, ok, err)
	}
	if cs.used.Load() != int64(len(whole)) {
		t.Fatalf("used = %d", cs.used.Load())
	}
	// prune: stale chunks go, the counter follows
	old := filepath.Join(dir, "1", sums[0])
	if err := os.Chtimes(old, timeAgo(48), timeAgo(48)); err != nil {
		t.Fatal(err)
	}
	cs.prune()
	if _, err := os.Stat(old); err == nil || cs.used.Load() != int64(len(whole)-len(parts[0])) {
		t.Fatalf("after prune: used = %d", cs.used.Load())
	}
}

func sha1Of(b []byte) string {
	s := sha1.Sum(b)
	return hex.EncodeToString(s[:])
}

func timeAgo(hours int) time.Time { return time.Now().Add(-time.Duration(hours) * time.Hour) }
