package sentrycli_test

import (
	"archive/zip"
	"bytes"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/xcc3641/hachi/internal/debugfiles"
	"github.com/xcc3641/hachi/internal/debugfiles/elftest"
	"github.com/xcc3641/hachi/internal/sentrycli"
)

func (e *env) ignoredCount(reason string) int64 {
	e.t.Helper()
	var n int64
	if err := e.db.QueryRow(e.t.Context(), `SELECT coalesce(sum(n), 0) FROM ingest_counters
		WHERE project_id = $1 AND kind = 'debugfile_ignored' AND reason = $2`, e.proj.ID, reason).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

func TestIgnoredDebugFiles(t *testing.T) {
	e := newEnv(t, func(o *sentrycli.Options) {
		o.Filter = &debugfiles.Filter{IgnoreNames: debugfiles.DefaultIgnoreNames}
	})
	const id = "aee3b3ce-4ef8-5745-4e46-22561ee7caf8"

	// 1. Ignored name: done in the first assemble call, no chunk asked for.
	engine := bytes.Repeat([]byte("engine"), 1000)
	engineSum := sha1Hex(engine)
	_, res := e.assemble(e.token, "clipapp", map[string]any{
		engineSum: map[string]any{"name": "/b/merged_native_libs/release/out/lib/arm64-v8a/libflutter.so", "debug_id": id, "chunks": []string{engineSum}},
	})
	if r := res[engineSum]; r.State != "ok" || len(r.MissingChunks) != 0 || r.Detail == "" {
		t.Fatalf("ignored name = %+v", r)
	}
	if n := e.ignoredCount(debugfiles.IgnoredName); n != 1 {
		t.Fatalf("ignored_name count = %d", n)
	}

	// 2. A native ELF with DWARF but no Dart symbols: assembled, not stored.
	native := elftest.Build(elftest.Spec{SONAME: "libfoo.so", Dynsym: []string{"Java_foo"}, DebugBytes: 4096})
	nativeSum := sha1Hex(native)
	req := map[string]any{nativeSum: map[string]any{"name": "lib/arm64-v8a/libfoo.so", "debug_id": id, "chunks": []string{nativeSum}}}
	if _, res = e.assemble(e.token, "clipapp", req); res[nativeSum].State != "not_found" {
		t.Fatalf("native first assemble = %+v", res[nativeSum])
	}
	if code, _ := e.uploadChunks(e.token, [][]byte{native}, false); code != http.StatusOK {
		t.Fatal(code)
	}
	_, res = e.assemble(e.token, "clipapp", req)
	if r := res[nativeSum]; r.State != "ok" || r.Detail != "ignored: not a Dart symbol file" {
		t.Fatalf("native assemble = %+v", r)
	}
	if n := e.ignoredCount(debugfiles.NotDartELF); n != 1 || e.countDebugFiles() != 0 {
		t.Fatalf("not_dart_elf count %d, rows %d", n, e.countDebugFiles())
	}
	if _, err := os.Stat(filepath.Join(e.dataDir, "chunks", strconv.FormatInt(e.tokenID, 10), nativeSum)); err == nil {
		t.Fatal("chunk of an ignored file kept")
	}

	// 3. A real Dart symbol file is still stored.
	android := gunzipFixture(t, "../../third_party/dartsym/testdata/app.android-arm64.symbols.gz")
	sum := sha1Hex(android)
	e.uploadChunks(e.token, [][]byte{android}, true)
	_, res = e.assemble(e.token, "clipapp", map[string]any{sum: map[string]any{"name": "app.android-arm64.symbols", "chunks": []string{sum}}})
	if res[sum].State != "ok" || res[sum].Detail != "" || e.countDebugFiles() != 1 {
		t.Fatalf("dart assemble = %+v, rows %d", res[sum], e.countDebugFiles())
	}
	if !bytes.Equal(e.stored(id, debugfiles.KindDartELF), android) {
		t.Fatal("stored Dart file differs")
	}

	// 4. Old files/dsyms/ zip: an ignored name inside is counted and skipped.
	var zbuf bytes.Buffer
	zw := zip.NewWriter(&zbuf)
	w, _ := zw.Create("lib/libVkLayer_khronos_validation.so")
	_, _ = w.Write(native)
	_ = zw.Close()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	pw, _ := mw.CreateFormFile("file", "upload.zip")
	_, _ = pw.Write(zbuf.Bytes())
	_ = mw.Close()
	if code, b := e.do(http.MethodPost, "/api/0/projects/"+org+"/clipapp/files/dsyms/", e.token, &body, mw.FormDataContentType()); code != http.StatusOK || string(bytes.TrimSpace(b)) != "[]" {
		t.Fatalf("legacy upload = %d %s", code, b)
	}
	if n := e.ignoredCount(debugfiles.IgnoredName); n != 2 {
		t.Fatalf("ignored_name count after zip = %d", n)
	}
}

func TestOversizedDWARFNotStored(t *testing.T) {
	e := newEnv(t, func(o *sentrycli.Options) { o.Filter = &debugfiles.Filter{MaxDWARFBytes: 1000} })
	ios := gunzipFixture(t, "../../third_party/dartsym/testdata/app.ios-arm64.symbols.gz")
	sum := sha1Hex(ios)
	e.uploadChunks(e.token, [][]byte{ios}, true)
	_, res := e.assemble(e.token, "clipapp", map[string]any{sum: map[string]any{"name": "Flutter", "chunks": []string{sum}}})
	if res[sum].State != "ok" || res[sum].Detail == "" || e.countDebugFiles() != 0 || e.ignoredCount(debugfiles.TooLarge) != 1 {
		t.Fatalf("oversized dSYM = %+v, rows %d", res[sum], e.countDebugFiles())
	}
}
