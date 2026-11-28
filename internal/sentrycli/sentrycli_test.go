// Ported from crashlite internal/api/sentrycli_test.go and
// internal/api/crashlite_tokens_test.go @7ce0ebf (author: Hugo).

package sentrycli_test

import (
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/xcc3641/hachi/internal/auth"
	"github.com/xcc3641/hachi/internal/debugfiles"
	"github.com/xcc3641/hachi/internal/httpd"
	"github.com/xcc3641/hachi/internal/sentrycli"
	"github.com/xcc3641/hachi/internal/store/pg"
	"github.com/xcc3641/hachi/internal/testutil"
	"github.com/xcc3641/hachi/pkg/api"
)

const org = "crashlite" // any non-empty value works

type env struct {
	t       *testing.T
	srv     *httptest.Server
	h       *sentrycli.Handler
	svc     *auth.Service
	store   *debugfiles.Store
	pool    interface{ Close() }
	db      sentrycli.DB
	dataDir string
	proj    api.Project
	token   string // upload token of proj
	tokenID int64
}

type envOpt func(*sentrycli.Options)

func newEnv(t *testing.T, opts ...envOpt) *env {
	t.Helper()
	ctx := t.Context()
	pool := testutil.PG(t)
	if err := pg.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	svc := auth.New(pool, auth.Options{})
	e := &env{t: t, svc: svc, pool: pool, db: pool, dataDir: t.TempDir()}
	e.proj = e.createProject("clipapp", "CLIPAPP")
	e.token, e.tokenID = e.uploadToken("clipapp")
	e.store = debugfiles.New(e.dataDir, pool)
	o := sentrycli.Options{Auth: svc, Projects: svc, Store: e.store, DB: pool, DataDir: e.dataDir,
		Log: slog.New(slog.DiscardHandler)}
	for _, f := range opts {
		f(&o)
	}
	e.h = sentrycli.New(o)
	mux := http.NewServeMux()
	// Same mux as `hachi serve`: the envelope route must not conflict.
	mux.HandleFunc("POST /api/{project}/envelope/{$}", func(w http.ResponseWriter, r *http.Request) {})
	e.h.Register(mux)
	httpd.HandleFunc(mux, svc, httpd.Route(http.MethodGet, api.PathMe), func(w http.ResponseWriter, r *http.Request) {
		httpd.WriteJSON(w, http.StatusOK, map[string]any{})
	})
	mux.HandleFunc("/", httpd.NotFound)
	e.srv = httptest.NewServer(httpd.Handler(mux, slog.New(slog.DiscardHandler)))
	t.Cleanup(e.srv.Close)
	return e
}

func (e *env) createProject(slug, prefix string) api.Project {
	p, err := e.svc.CreateProject(e.t.Context(), auth.ServerActor, api.ProjectCreate{Slug: slug, ShortPrefix: prefix, Name: slug})
	if err != nil {
		e.t.Fatal(err)
	}
	return p
}

func (e *env) uploadToken(slug string) (string, int64) {
	c, err := e.svc.CreateToken(e.t.Context(), auth.ServerActor, api.TokenCreate{Kind: api.TokenUpload, Name: "ci", Projects: []string{slug}})
	if err != nil {
		e.t.Fatal(err)
	}
	return c.Secret, c.Token.ID
}

func (e *env) cliToken() string {
	c, err := e.svc.CreateToken(e.t.Context(), auth.ServerActor, api.TokenCreate{Kind: api.TokenCLI, Name: "lake", Role: api.RoleAdmin})
	if err != nil {
		e.t.Fatal(err)
	}
	return c.Secret
}

func (e *env) url(p string) string { return e.srv.URL + p }

func (e *env) chunkURL() string { return e.url("/api/0/organizations/" + org + "/chunk-upload/") }

func (e *env) do(method, path, token string, body io.Reader, contentType string) (int, []byte) {
	e.t.Helper()
	req, err := http.NewRequest(method, e.url(path), body)
	if err != nil {
		e.t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.Header.Get("X-Hachi") != "1" {
		e.t.Errorf("%s %s: no X-Hachi header", method, path)
	}
	return resp.StatusCode, b
}

func (e *env) json(method, path, token string, v any) (int, []byte) {
	e.t.Helper()
	raw, _ := json.Marshal(v)
	return e.do(method, path, token, bytes.NewReader(raw), "application/json")
}

func sha1Hex(b []byte) string {
	s := sha1.Sum(b)
	return hex.EncodeToString(s[:])
}

func gunzipFixture(t *testing.T, path string) []byte {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	zr, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(zr)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func multipartChunks(t *testing.T, chunks [][]byte, gz bool) (*bytes.Buffer, string) {
	t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	field := "file"
	if gz {
		field = "file_gzip"
	}
	for _, raw := range chunks {
		pw, err := mw.CreateFormFile(field, sha1Hex(raw))
		if err != nil {
			t.Fatal(err)
		}
		if gz {
			zw := gzip.NewWriter(pw)
			_, _ = zw.Write(raw)
			_ = zw.Close()
		} else {
			_, _ = pw.Write(raw)
		}
	}
	_ = mw.Close()
	return &body, mw.FormDataContentType()
}

func (e *env) uploadChunks(token string, chunks [][]byte, gz bool) (int, []byte) {
	e.t.Helper()
	body, ct := multipartChunks(e.t, chunks, gz)
	return e.do(http.MethodPost, "/api/0/organizations/"+org+"/chunk-upload/", token, body, ct)
}

type fileState struct {
	State         string   `json:"state"`
	MissingChunks []string `json:"missingChunks"`
	Detail        string   `json:"detail"`
}

func (e *env) assemble(token, project string, payload any) (int, map[string]fileState) {
	e.t.Helper()
	code, b := e.json(http.MethodPost, "/api/0/projects/"+org+"/"+project+"/files/difs/assemble/", token, payload)
	if code != http.StatusOK {
		return code, nil
	}
	var out map[string]fileState
	if err := json.Unmarshal(b, &out); err != nil {
		e.t.Fatalf("assemble body %s: %v", b, err)
	}
	return code, out
}

func (e *env) stored(debugID string, kind debugfiles.Kind) []byte {
	e.t.Helper()
	f, err := e.store.Open(e.t.Context(), debugfiles.Project{ID: e.proj.ID, SentryProject: e.proj.SentryProject}, debugID, kind)
	if err != nil {
		e.t.Fatalf("Open(%s, %s): %v", debugID, kind, err)
	}
	defer f.Close()
	b, _ := io.ReadAll(f)
	return b
}

func (e *env) countDebugFiles() int {
	e.t.Helper()
	var n int
	if err := e.db.QueryRow(e.t.Context(), `SELECT count(*) FROM debug_files WHERE project_id = $1`, e.proj.ID).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

func detail(t *testing.T, b []byte) string {
	t.Helper()
	var d struct {
		Detail string `json:"detail"`
	}
	if err := json.Unmarshal(b, &d); err != nil || d.Detail == "" {
		t.Fatalf("not a Sentry error body: %s", b)
	}
	return d.Detail
}

// --- ported: TestSentryCLIAuthAndOptions ---

func TestAuthAndOptions(t *testing.T) {
	e := newEnv(t)

	code, b := e.do(http.MethodGet, "/api/0/", "", nil, "")
	if code != http.StatusUnauthorized {
		t.Fatalf("GET /api/0/ without auth = %d", code)
	}
	detail(t, b)

	code, b = e.do(http.MethodGet, "/api/0/", e.token, nil, "")
	if code != http.StatusOK {
		t.Fatalf("GET /api/0/ = %d %s", code, b)
	}
	var info struct {
		Auth struct {
			Scopes []string `json:"scopes"`
		} `json:"auth"`
	}
	if json.Unmarshal(b, &info) != nil || len(info.Auth.Scopes) == 0 {
		t.Fatalf("info body %s", b)
	}

	// crashlite's read-only token has no hachi equivalent; the token kinds
	// that must not get in are CLI and device tokens.
	cli := e.cliToken()
	for _, p := range []string{"/api/0/", "/api/0/organizations/" + org + "/chunk-upload/"} {
		if code, b := e.do(http.MethodGet, p, cli, nil, ""); code != http.StatusForbidden {
			t.Fatalf("CLI token GET %s = %d", p, code)
		} else {
			detail(t, b)
		}
	}
	if code, _ := e.assemble(cli, "clipapp", map[string]any{}); code != http.StatusForbidden {
		t.Fatalf("CLI token assemble = %d", code)
	}

	code, b = e.do(http.MethodGet, "/api/0/organizations/"+org+"/chunk-upload/", e.token, nil, "")
	if code != http.StatusOK {
		t.Fatalf("chunk-upload options = %d", code)
	}
	var opts struct {
		URL              string   `json:"url"`
		ChunkSize        int      `json:"chunkSize"`
		ChunksPerRequest int      `json:"chunksPerRequest"`
		MaxFileSize      int64    `json:"maxFileSize"`
		MaxRequestSize   int      `json:"maxRequestSize"`
		Concurrency      int      `json:"concurrency"`
		HashAlgorithm    string   `json:"hashAlgorithm"`
		Compression      []string `json:"compression"`
		Accept           []string `json:"accept"`
	}
	if err := json.Unmarshal(b, &opts); err != nil {
		t.Fatal(err)
	}
	if opts.URL != e.chunkURL() {
		t.Fatalf("url = %q, want %q", opts.URL, e.chunkURL())
	}
	if opts.HashAlgorithm != "sha1" || opts.ChunkSize != sentrycli.ChunkSize || opts.ChunksPerRequest <= 0 ||
		opts.MaxFileSize <= 0 || opts.MaxRequestSize <= 0 || opts.Concurrency <= 0 || len(opts.Compression) != 1 {
		t.Fatalf("options %+v", opts)
	}
	for _, want := range []string{"debug_files", "proguard", "dartsymbolmap"} {
		found := false
		for _, a := range opts.Accept {
			found = found || a == want
		}
		if !found {
			t.Fatalf("accept %v lacks %s", opts.Accept, want)
		}
	}
}

// --- ported: TestUploadOnlyTokenIsLimitedToSentryCLIEndpoints ---

func TestUploadTokenOnlyReachesAPI0(t *testing.T) {
	e := newEnv(t)
	if code, _ := e.do(http.MethodGet, "/v1/me", e.token, nil, ""); code != http.StatusForbidden {
		t.Fatalf("upload token on /v1/me = %d, want 403", code)
	}
	if code, _ := e.do(http.MethodGet, "/v1/me", e.cliToken(), nil, ""); code != http.StatusOK {
		t.Fatalf("CLI token on /v1/me = %d, want 200", code)
	}
	for _, p := range []string{"/api/0/", "/api/0/organizations/any/chunk-upload/"} {
		if code, _ := e.do(http.MethodGet, p, e.token, nil, ""); code != http.StatusOK {
			t.Fatalf("upload token on %s = %d", p, code)
		}
	}
}

// --- ported: TestSentryCLIChunkUploadAndAssembleRealFixtures ---

func TestChunkUploadAndAssembleRealFixtures(t *testing.T) {
	e := newEnv(t)
	android := gunzipFixture(t, "../../third_party/dartsym/testdata/app.android-arm64.symbols.gz")
	ios := gunzipFixture(t, "../../third_party/dartsym/testdata/app.ios-arm64.symbols.gz")
	dartMap := []byte(`["MyClass","Dz","PaymentProcessor","Px"]`)
	sourceZip := []byte("PK\x03\x04fake-source-bundle-bytes")
	const (
		androidID = "aee3b3ce-4ef8-5745-4e46-22561ee7caf8"
		iosID     = "0eb85352-5a3b-88e7-ef3f-c2cabd0b5fea"
	)
	mid := len(android) / 2
	c1, c2 := android[:mid], android[mid:]
	elfSum, iosSum, mapSum, zipSum := sha1Hex(android), sha1Hex(ios), sha1Hex(dartMap), sha1Hex(sourceZip)
	req := map[string]any{
		// empty client debug_id: the server reads it from the binary
		elfSum: map[string]any{"name": "app.android-arm64.symbols", "debug_id": "", "chunks": []string{sha1Hex(c1), sha1Hex(c2)}},
		iosSum: map[string]any{"name": "app.ios-arm64.symbols", "debug_id": "", "chunks": []string{iosSum}},
		mapSum: map[string]any{"name": "obfuscation.map.json", "debug_id": androidID, "chunks": []string{mapSum}},
		zipSum: map[string]any{"name": "app.android-arm64.src.zip", "debug_id": androidID, "chunks": []string{zipSum}},
	}

	_, res := e.assemble(e.token, "clipapp", req)
	if res[elfSum].State != "not_found" || len(res[elfSum].MissingChunks) != 2 || res[iosSum].State != "not_found" {
		t.Fatalf("first assemble = %+v", res)
	}
	if code, b := e.uploadChunks(e.token, [][]byte{c1, c2, ios}, true); code != http.StatusOK || string(bytes.TrimSpace(b)) != "{}" {
		t.Fatalf("gzip chunk upload = %d %s", code, b)
	}
	if code, _ := e.uploadChunks(e.token, [][]byte{dartMap, sourceZip}, false); code != http.StatusOK {
		t.Fatalf("raw chunk upload = %d", code)
	}
	_, res = e.assemble(e.token, "clipapp", req)
	for k, v := range res {
		if v.State != "ok" || v.MissingChunks == nil {
			t.Fatalf("assemble[%s] = %+v", k, v)
		}
	}
	if n := e.countDebugFiles(); n != 3 {
		t.Fatalf("stored %d debug files, want 3 (elf, dsym, map; not the source bundle)", n)
	}
	for _, c := range []struct {
		id   string
		kind debugfiles.Kind
		want []byte
	}{{androidID, debugfiles.KindDartELF, android}, {iosID, debugfiles.KindDSYM, ios}, {androidID, debugfiles.KindDartSymbolMap, dartMap}} {
		if got := e.stored(c.id, c.kind); !bytes.Equal(got, c.want) {
			t.Fatalf("stored %s/%s: %d bytes, want %d", c.id, c.kind, len(got), len(c.want))
		}
	}
	info, err := e.store.Get(t.Context(), e.proj.ID, androidID, debugfiles.KindDartELF)
	if err != nil || info.Checksum != elfSum || info.Arch != "arm64" || info.ObjectName != "app.android-arm64.symbols" {
		t.Fatalf("index row %+v %v", info, err)
	}
	// Stored files' chunks are freed; the source bundle's stay for the TTL.
	for _, c := range [][]byte{c1, c2, ios, dartMap} {
		if _, err := os.Stat(filepath.Join(e.dataDir, "chunks", strconv.FormatInt(e.tokenID, 10), sha1Hex(c))); err == nil {
			t.Fatalf("chunk %s not removed after store", sha1Hex(c))
		}
	}

	// Re-running sentry-cli: everything already stored → ok without chunks.
	_, res = e.assemble(e.token, "clipapp", map[string]any{
		elfSum: map[string]any{"name": "app.android-arm64.symbols", "debug_id": androidID, "chunks": []string{sha1Hex(c1), sha1Hex(c2)}},
	})
	if res[elfSum].State != "ok" {
		t.Fatalf("re-assemble stored file = %+v", res[elfSum])
	}

	// A stripped ELF with the same debug_id is accepted but never replaces
	// the DWARF file.
	stripped := []byte("\x7fELF\x02\x01\x01\x00not-a-dwarf-elf-body")
	e.uploadChunks(e.token, [][]byte{stripped}, false)
	_, res = e.assemble(e.token, "clipapp", map[string]any{
		sha1Hex(stripped): map[string]any{"name": "stripped/libapp.so", "debug_id": androidID, "chunks": []string{sha1Hex(stripped)}},
	})
	if res[sha1Hex(stripped)].State != "ok" {
		t.Fatalf("stripped ELF = %+v", res)
	}
	if got := e.stored(androidID, debugfiles.KindDartELF); !bytes.Equal(got, android) {
		t.Fatal("stripped ELF replaced the DWARF file")
	}
}

// --- ported: TestSentryCLIProguardUploadAndAssemble ---

func TestProguardAssemble(t *testing.T) {
	e := newEnv(t)
	const uuid = "4e0bb91a-1c53-5d1c-88f8-ca92dbef3f47"
	mapping := []byte("# compiler: R8\n# {\"id\":\"com.android.tools.r8.mapping\",\"version\":\"2.2\"}\ncom.example.Checkout -> a.b:\n    1:5:void submit():42:46 -> a\n")
	sum := sha1Hex(mapping)
	// sentry-cli 3.x upload-proguard: no debug_id, UUID in name.
	req := map[string]any{sum: map[string]any{"name": "/proguard/" + uuid + ".txt", "chunks": []string{sum}}}
	if _, res := e.assemble(e.token, "clipapp", req); res[sum].State != "not_found" {
		t.Fatalf("first = %+v", res)
	}
	e.uploadChunks(e.token, [][]byte{mapping}, true)
	if _, res := e.assemble(e.token, "clipapp", req); res[sum].State != "ok" {
		t.Fatalf("second = %+v", res)
	}
	if got := e.stored(uuid, debugfiles.KindProguard); !bytes.Equal(got, mapping) {
		t.Fatalf("stored %q", got)
	}
	// Same content under another UUID (Gradle plugin --uuid): stored again,
	// not short-circuited by checksum.
	const uuid2 = "62c33ca8-1122-5334-8556-778899aabbcd"
	req2 := map[string]any{sum: map[string]any{"name": "/proguard/" + uuid2 + ".txt", "chunks": []string{sum}}}
	if _, res := e.assemble(e.token, "clipapp", req2); res[sum].State != "not_found" {
		t.Fatalf("other uuid, chunks freed = %+v", res)
	}
	e.uploadChunks(e.token, [][]byte{mapping}, true)
	if _, res := e.assemble(e.token, "clipapp", req2); res[sum].State != "ok" {
		t.Fatalf("other uuid = %+v", res)
	}
	e.stored(uuid2, debugfiles.KindProguard)
}

// sentry-cli 2.x upload-proguard posts a zip to the legacy files/dsyms/.
func TestLegacyDsymsProguardZip(t *testing.T) {
	e := newEnv(t)
	const uuid = "d85d7f8e-1657-50ff-9c2c-2e4697f83cfd"
	mapping := gunzipFixture(t, "../symbolicate/testdata/proguard/mapping.txt.gz")
	var zbuf bytes.Buffer
	zw := zip.NewWriter(&zbuf)
	w, _ := zw.Create("proguard/" + uuid + ".txt")
	_, _ = w.Write(mapping)
	w, _ = zw.Create("README.txt") // not a mapping: skipped
	_, _ = w.Write([]byte("hello"))
	_ = zw.Close()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	pw, _ := mw.CreateFormFile("file", "archive.zip")
	_, _ = pw.Write(zbuf.Bytes())
	_ = mw.Close()

	code, b := e.do(http.MethodPost, "/api/0/projects/"+org+"/clipapp/files/dsyms/", e.token, &body, mw.FormDataContentType())
	if code != http.StatusOK {
		t.Fatalf("legacy upload = %d %s", code, b)
	}
	var difs []map[string]any
	if err := json.Unmarshal(b, &difs); err != nil || len(difs) != 1 {
		t.Fatalf("response %s", b)
	}
	for _, k := range []string{"id", "uuid", "debugId", "objectName", "cpuName", "symbolType", "headers", "size", "sha1", "dateCreated"} {
		if _, ok := difs[0][k]; !ok {
			t.Fatalf("dif lacks %s: %v", k, difs[0])
		}
	}
	if difs[0]["uuid"] != uuid || difs[0]["sha1"] != sha1Hex(mapping) {
		t.Fatalf("dif %v", difs[0])
	}
	if got := e.stored(uuid, debugfiles.KindProguard); !bytes.Equal(got, mapping) {
		t.Fatal("stored mapping differs")
	}

	// not a zip → 400 with a detail
	body.Reset()
	mw = multipart.NewWriter(&body)
	pw, _ = mw.CreateFormFile("file", "archive.zip")
	_, _ = pw.Write([]byte("not a zip"))
	_ = mw.Close()
	code, b = e.do(http.MethodPost, "/api/0/projects/"+org+"/clipapp/files/dsyms/", e.token, &body, mw.FormDataContentType())
	if code != http.StatusBadRequest {
		t.Fatalf("non-zip = %d %s", code, b)
	}
	detail(t, b)
}

// --- ported: TestSentryCLIChecksumMismatchAndCrossProjectIsolation ---

func TestChecksumMismatchAndProjectScope(t *testing.T) {
	e := newEnv(t)
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	pw, _ := mw.CreateFormFile("file", sha1Hex([]byte("different")))
	_, _ = pw.Write([]byte("actual-content"))
	_ = mw.Close()
	if code, b := e.do(http.MethodPost, "/api/0/organizations/"+org+"/chunk-upload/", e.token, &body, mw.FormDataContentType()); code != http.StatusBadRequest {
		t.Fatalf("mismatched chunk = %d", code)
	} else {
		detail(t, b)
	}

	e.createProject("notepad", "NOTEPAD")
	other, _ := e.uploadToken("notepad")
	if code, _ := e.assemble(other, "clipapp", map[string]any{}); code != http.StatusForbidden {
		t.Fatalf("other project's token assemble = %d, want 403", code)
	}
	if code, _ := e.json(http.MethodPost, "/api/0/projects/"+org+"/clipapp/releases/", other, map[string]any{"version": "a@1"}); code != http.StatusForbidden {
		t.Fatalf("other project's token release = %d, want 403", code)
	}
	if code, _ := e.json(http.MethodPost, "/api/0/organizations/"+org+"/releases/", other, map[string]any{"version": "a@1", "projects": []string{"clipapp"}}); code != http.StatusForbidden {
		t.Fatalf("other project's token org release = %d, want 403", code)
	}
	if code, b := e.assemble(e.token, "nope", map[string]any{}); code != http.StatusNotFound {
		t.Fatalf("unknown project = %d %v", code, b)
	}
	if code, b := e.json(http.MethodPost, "/api/0/organizations/"+org+"/releases/", e.token, map[string]any{"version": "a@1", "projects": []string{"nope"}}); code != http.StatusBadRequest {
		t.Fatalf("org release, unknown project = %d %s", code, b)
	}
	// Chunks are per token: notepad's token cannot assemble clipapp's chunks
	// into its own project.
	data := []byte("[\"a\",\"b\"]")
	e.uploadChunks(e.token, [][]byte{data}, false)
	_, res := e.assemble(other, "notepad", map[string]any{
		sha1Hex(data): map[string]any{"name": "m.json", "debug_id": "aee3b3ce-4ef8-5745-4e46-22561ee7caf8", "chunks": []string{sha1Hex(data)}},
	})
	if res[sha1Hex(data)].State != "not_found" {
		t.Fatalf("cross-token chunk = %+v", res)
	}
}

// --- ported: TestSentryCLIReleases ---

func TestReleases(t *testing.T) {
	e := newEnv(t)
	const v = "com.acme.tide@1.5.1+27"
	for i := 0; i < 2; i++ { // new is idempotent
		code, b := e.json(http.MethodPost, "/api/0/projects/"+org+"/clipapp/releases/", e.token, map[string]any{"version": v, "projects": []string{"clipapp"}})
		if code != http.StatusCreated {
			t.Fatalf("new = %d %s", code, b)
		}
		var got struct {
			Version     string `json:"version"`
			DateCreated string `json:"dateCreated"`
			Projects    []struct{ Slug, Name string }
		}
		if err := json.Unmarshal(b, &got); err != nil || got.Version != v || got.DateCreated == "" || len(got.Projects) != 1 || got.Projects[0].Slug != "clipapp" {
			t.Fatalf("new body %s", b)
		}
	}
	code, b := e.json(http.MethodPut, "/api/0/projects/"+org+"/clipapp/releases/com.acme.tide@1.5.1%2B27/", e.token,
		map[string]any{"projects": []string{"clipapp"}, "dateReleased": "2026-11-21T00:00:01Z"})
	if code != http.StatusOK {
		t.Fatalf("finalize = %d %s", code, b)
	}
	var fin struct {
		Version      string `json:"version"`
		DateReleased string `json:"dateReleased"`
	}
	_ = json.Unmarshal(b, &fin)
	if fin.Version != v || fin.DateReleased != "2026-11-21T00:00:01Z" {
		t.Fatalf("finalize body %s", b)
	}
	// set-commits: PUT without dateReleased keeps it.
	if code, _ := e.json(http.MethodPut, "/api/0/organizations/"+org+"/releases/com.acme.tide@1.5.1%2B27/", e.token,
		map[string]any{"projects": []string{"clipapp"}, "refs": []any{map[string]any{"repository": "x", "commit": "abc"}}}); code != http.StatusOK {
		t.Fatalf("set-commits = %d", code)
	}
	var released time.Time
	var n int
	if err := e.db.QueryRow(t.Context(), `SELECT count(*), max(date_released) FROM releases WHERE project_id = $1 AND version = $2`, e.proj.ID, v).Scan(&n, &released); err != nil {
		t.Fatal(err)
	}
	if n != 1 || !released.Equal(time.Date(2026, 11, 21, 0, 0, 1, 0, time.UTC)) {
		t.Fatalf("row: n=%d released=%v", n, released)
	}
	// org-level new without projects uses the token's project
	if code, b := e.json(http.MethodPost, "/api/0/organizations/"+org+"/releases/", e.token, map[string]any{"version": "x@1.0.0"}); code != http.StatusCreated {
		t.Fatalf("org new = %d %s", code, b)
	}
	if code, _ := e.do(http.MethodGet, "/api/0/projects/"+org+"/clipapp/releases/com.acme.tide@1.5.1%2B27/", e.token, nil, ""); code != http.StatusOK {
		t.Fatalf("info = %d", code)
	}
	if code, b := e.do(http.MethodGet, "/api/0/organizations/"+org+"/releases/nope/", e.token, nil, ""); code != http.StatusNotFound {
		t.Fatalf("info missing = %d", code)
	} else {
		detail(t, b)
	}
	code, b = e.do(http.MethodGet, "/api/0/projects/"+org+"/clipapp/releases/", e.token, nil, "")
	var list []map[string]any
	if code != http.StatusOK || json.Unmarshal(b, &list) != nil || len(list) != 2 {
		t.Fatalf("list = %d %s", code, b)
	}
	for _, bad := range []string{"", "a/b", "latest"} {
		if code, _ := e.json(http.MethodPost, "/api/0/projects/"+org+"/clipapp/releases/", e.token, map[string]any{"version": bad}); code != http.StatusBadRequest {
			t.Fatalf("version %q = %d", bad, code)
		}
	}
	// accepted-but-ignored
	if code, _ := e.json(http.MethodPost, "/api/0/organizations/"+org+"/releases/x@1.0.0/deploys/", e.token, map[string]any{"environment": "production"}); code != http.StatusCreated {
		t.Fatalf("deploys = %d", code)
	}
	if code, b := e.do(http.MethodGet, "/api/0/organizations/"+org+"/repos/", e.token, nil, ""); code != http.StatusOK || string(bytes.TrimSpace(b)) != "[]" {
		t.Fatalf("repos = %d %s", code, b)
	}
}

// --- ported: TestSentryCLIAssembleKeepsReportedChunksAcrossUpload ---

func TestAssembleKeepsReportedChunksAcrossUpload(t *testing.T) {
	e := newEnv(t)
	oldChunk, newChunk := []byte(`["shared with a previous build",`), []byte(`"only in this build"]`)
	whole := append(append([]byte{}, oldChunk...), newChunk...)
	sum := sha1Hex(whole)
	e.uploadChunks(e.token, [][]byte{oldChunk}, false)
	staged := filepath.Join(e.dataDir, "chunks", strconv.FormatInt(e.tokenID, 10), sha1Hex(oldChunk))
	stale := time.Now().Add(-48 * time.Hour)
	if err := os.Chtimes(staged, stale, stale); err != nil {
		t.Fatal(err)
	}
	payload := map[string]any{sum: map[string]any{"name": "m.json", "debug_id": "aee3b3ce-4ef8-5745-4e46-22561ee7caf8",
		"chunks": []string{sha1Hex(oldChunk), sha1Hex(newChunk)}}}
	if _, out := e.assemble(e.token, "clipapp", payload); out[sum].State != "not_found" || len(out[sum].MissingChunks) != 1 || out[sum].MissingChunks[0] != sha1Hex(newChunk) {
		t.Fatalf("first = %+v", out[sum])
	}
	// Simulate the hourly prune running between the probe and the upload.
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_ = e.h.Run(ctx)
	e.uploadChunks(e.token, [][]byte{newChunk}, false)
	if _, out := e.assemble(e.token, "clipapp", payload); out[sum].State != "ok" {
		t.Fatalf("second = %+v", out[sum])
	}
}

// --- new: state machine ---

func TestAssembleStates(t *testing.T) {
	e := newEnv(t)
	const id = "aee3b3ce-4ef8-5745-4e46-22561ee7caf8"
	mapA := []byte(`["A","a"]`)
	mapB := []byte(`["B","b"]`)
	unsupported := []byte("MZ not a debug file")
	corrupt := []byte(`["will","be","damaged"]`)
	e.uploadChunks(e.token, [][]byte{mapA, mapB, unsupported, corrupt}, false)
	if err := os.WriteFile(filepath.Join(e.dataDir, "chunks", strconv.FormatInt(e.tokenID, 10), sha1Hex(corrupt)), []byte("torn"), 0o600); err != nil {
		t.Fatal(err)
	}
	missing := sha1Hex([]byte("never uploaded"))
	ab := append(append([]byte{}, mapA...), mapB...)

	cases := []struct {
		name, key  string
		file       map[string]any
		state      string
		missing    []string
		wantDetail string
	}{
		{"bad file checksum", "xyz", map[string]any{"chunks": []string{sha1Hex(mapA)}}, "error", nil, "invalid file checksum"},
		{"no chunks", sha1Hex(mapA), map[string]any{"chunks": []string{}}, "error", nil, "empty chunks list"},
		{"bad chunk checksum", sha1Hex(mapA), map[string]any{"chunks": []string{"nothex"}}, "error", nil, "invalid chunk checksum"},
		{"missing chunk, deduplicated", sha1Hex(ab), map[string]any{"debug_id": id, "chunks": []string{sha1Hex(mapA), missing, missing}}, "not_found", []string{missing}, ""},
		{"whole checksum mismatch", sha1Hex([]byte("other")), map[string]any{"debug_id": id, "chunks": []string{sha1Hex(mapA)}}, "error", nil, "assembled file checksum mismatch"},
		{"damaged staged chunk", sha1Hex(corrupt), map[string]any{"debug_id": id, "chunks": []string{sha1Hex(corrupt)}}, "not_found", []string{sha1Hex(corrupt)}, ""},
		{"unsupported kind", sha1Hex(unsupported), map[string]any{"chunks": []string{sha1Hex(unsupported)}}, "ok", []string{}, ""},
		{"map without debug_id", sha1Hex(mapB), map[string]any{"chunks": []string{sha1Hex(mapB)}}, "error", nil, "could not determine debug_id"},
		{"multi-chunk ok", sha1Hex(ab), map[string]any{"debug_id": id, "chunks": []string{sha1Hex(mapA), sha1Hex(mapB)}}, "ok", []string{}, ""},
		{"already stored, chunks gone", sha1Hex(ab), map[string]any{"debug_id": id, "chunks": []string{sha1Hex(mapA), sha1Hex(mapB)}}, "ok", []string{}, ""},
	}
	for _, c := range cases {
		code, res := e.assemble(e.token, "clipapp", map[string]any{c.key: c.file})
		got := res[c.key]
		if code != http.StatusOK || got.State != c.state || got.Detail != c.wantDetail {
			t.Errorf("%s: %d %+v, want %s %q", c.name, code, got, c.state, c.wantDetail)
			continue
		}
		if c.missing != nil && (len(got.MissingChunks) != len(c.missing) || (len(c.missing) > 0 && got.MissingChunks[0] != c.missing[0])) {
			t.Errorf("%s: missing %v, want %v", c.name, got.MissingChunks, c.missing)
		}
		if got.MissingChunks == nil {
			t.Errorf("%s: missingChunks must be an array, not null", c.name)
		}
	}
	if got := e.stored(id, debugfiles.KindDartSymbolMap); !bytes.Equal(got, ab) {
		t.Fatalf("stored %q", got)
	}
	if code, _ := e.do(http.MethodPost, "/api/0/projects/"+org+"/clipapp/files/difs/assemble/", e.token, bytes.NewReader([]byte("{")), "application/json"); code != http.StatusBadRequest {
		t.Fatalf("bad json = %d", code)
	}
}

func TestChunkUploadLimits(t *testing.T) {
	e := newEnv(t)
	big := bytes.Repeat([]byte{'x'}, sentrycli.ChunkSize+1)
	if code, b := e.uploadChunks(e.token, [][]byte{big}, true); code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized chunk = %d %s", code, b)
	}
	many := make([][]byte, sentrycli.ChunksPerRequest+1)
	for i := range many {
		many[i] = []byte(strconv.Itoa(i))
	}
	if code, _ := e.uploadChunks(e.token, many, false); code != http.StatusBadRequest {
		t.Fatalf("too many chunks = %d", code)
	}
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	pw, _ := mw.CreateFormFile("file_gzip", sha1Hex([]byte("x")))
	_, _ = pw.Write([]byte("not gzip"))
	_ = mw.Close()
	if code, _ := e.do(http.MethodPost, "/api/0/organizations/"+org+"/chunk-upload/", e.token, &body, mw.FormDataContentType()); code != http.StatusBadRequest {
		t.Fatalf("bad gzip = %d", code)
	}
	if code, _ := e.do(http.MethodPost, "/api/0/organizations/"+org+"/chunk-upload/", e.token, bytes.NewReader([]byte("{}")), "application/json"); code != http.StatusBadRequest {
		t.Fatalf("not multipart = %d", code)
	}
}

func TestChunkStagingCap(t *testing.T) {
	e := newEnv(t, func(o *sentrycli.Options) { o.MaxStaged = sentrycli.ChunkSize + 5 })
	if code, _ := e.uploadChunks(e.token, [][]byte{[]byte("first fits")}, false); code != http.StatusOK {
		t.Fatalf("first = %d", code)
	}
	code, b := e.uploadChunks(e.token, [][]byte{[]byte("second does not")}, false)
	if code != http.StatusServiceUnavailable {
		t.Fatalf("over cap = %d %s", code, b)
	}
	detail(t, b)
}

// Duplicate and concurrent uploads of one chunk: all succeed, one file.
func TestChunkUploadIdempotentAndConcurrent(t *testing.T) {
	e := newEnv(t)
	chunk := bytes.Repeat([]byte("hachi"), 1000)
	var wg sync.WaitGroup
	codes := make([]int, 8)
	for i := range codes {
		wg.Add(1)
		go func() {
			defer wg.Done()
			codes[i], _ = e.uploadChunks(e.token, [][]byte{chunk}, i%2 == 0)
		}()
	}
	wg.Wait()
	for i, c := range codes {
		if c != http.StatusOK {
			t.Fatalf("upload %d = %d", i, c)
		}
	}
	dir := filepath.Join(e.dataDir, "chunks", strconv.FormatInt(e.tokenID, 10))
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 || entries[0].Name() != sha1Hex(chunk) {
		t.Fatalf("staged %v", entries)
	}
	got, _ := os.ReadFile(filepath.Join(dir, sha1Hex(chunk)))
	if !bytes.Equal(got, chunk) {
		t.Fatal("staged chunk differs")
	}
}

// A few-MB file over several gzip chunks, the way sentry-cli sends a large
// mapping: assembled by streaming and stored byte for byte.
func TestMultiChunkStreaming(t *testing.T) {
	e := newEnv(t)
	mapping := gunzipFixture(t, "../symbolicate/testdata/proguard/mapping.txt.gz") // ~4.8 MiB
	const part = 1 << 20
	var chunks [][]byte
	var sums []string
	for off := 0; off < len(mapping); off += part {
		c := mapping[off:min(off+part, len(mapping))]
		chunks = append(chunks, c)
		sums = append(sums, sha1Hex(c))
	}
	const uuid = "4e0bb91a-1c53-5d1c-88f8-ca92dbef3f47"
	req := map[string]any{sha1Hex(mapping): map[string]any{"name": "/proguard/" + uuid + ".txt", "chunks": sums}}
	if _, res := e.assemble(e.token, "clipapp", req); len(res[sha1Hex(mapping)].MissingChunks) != len(chunks) {
		t.Fatalf("probe = %+v", res)
	}
	// two requests, like sentry-cli's parallel batches
	e.uploadChunks(e.token, chunks[:2], true)
	e.uploadChunks(e.token, chunks[2:], true)
	if _, res := e.assemble(e.token, "clipapp", req); res[sha1Hex(mapping)].State != "ok" {
		t.Fatalf("assemble = %+v", res)
	}
	if got := e.stored(uuid, debugfiles.KindProguard); !bytes.Equal(got, mapping) {
		t.Fatal("stored file differs")
	}
}

func TestUnhandledEndpoint(t *testing.T) {
	e := newEnv(t)
	if code, _ := e.do(http.MethodGet, "/api/0/projects/"+org+"/clipapp/files/dsyms/unknown/?checksums=abc", "", nil, ""); code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated unknown = %d", code)
	}
	for i := 0; i < 2; i++ {
		code, b := e.do(http.MethodGet, "/api/0/projects/"+org+"/clipapp/files/dsyms/unknown/?checksums=abc", e.token, nil, "")
		if code != http.StatusNotFound {
			t.Fatalf("unknown = %d", code)
		}
		detail(t, b)
	}
	e.do(http.MethodDelete, "/api/0/", e.token, nil, "")
	e.do(http.MethodPost, "/api/0/organizations/"+org+"/releases/a%2B1/files/", e.token, nil, "")
	got := e.h.Unhandled()
	want := map[string]int64{
		"GET /api/0/projects/{org}/{project}/files/dsyms/unknown/": 2,
		"DELETE /api/0/": 1,
		"POST /api/0/organizations/{org}/releases/{version}/files/": 1,
	}
	for k, v := range want {
		if got[k] != v {
			t.Fatalf("Unhandled()[%q] = %d, all %v", k, got[k], got)
		}
	}
}
