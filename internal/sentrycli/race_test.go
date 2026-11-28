package sentrycli_test

import (
	"net/http"
	"testing"

	"github.com/xcc3641/hachi/internal/debugfiles"
	"github.com/xcc3641/hachi/internal/debugfiles/elftest"
)

// Two CI builds of one project upload the same debug files with the same
// upload token at the same time. Both chunk uploads land before either
// assemble (the second is deduplicated), build A assembles and frees the
// chunks, then build B polls assemble. B must get "ok" for every file, not
// not_found with missing chunks (sentry-cli: "Some uploaded files are now
// missing on the server").
func TestConcurrentBuildsAssembleSameFiles(t *testing.T) {
	e := newEnv(t)
	android := gunzipFixture(t, "../../third_party/dartsym/testdata/app.android-arm64.symbols.gz")
	// Accepted, not stored (like an oversized Flutter.framework.dSYM): no
	// row remembers it once its chunks are freed.
	native := elftest.Build(elftest.Spec{SONAME: "libfoo.so", Dynsym: []string{"Java_foo"}, DebugBytes: 4096})
	const androidID = "aee3b3ce-4ef8-5745-4e46-22561ee7caf8"
	elfSum, nativeSum := sha1Hex(android), sha1Hex(native)
	req := map[string]any{
		// no client debug_id: the server reads it from the binary
		elfSum:    map[string]any{"name": "app.android-arm64.symbols", "chunks": []string{elfSum}},
		nativeSum: map[string]any{"name": "lib/arm64-v8a/libfoo.so", "debug_id": androidID, "chunks": []string{nativeSum}},
	}

	for _, build := range []string{"A", "B"} {
		if _, res := e.assemble(e.token, "clipapp", req); res[elfSum].State != "not_found" || res[nativeSum].State != "not_found" {
			t.Fatalf("build %s probe = %+v", build, res)
		}
	}
	for _, build := range []string{"A", "B"} {
		if code, _ := e.uploadChunks(e.token, [][]byte{android, native}, true); code != http.StatusOK {
			t.Fatalf("build %s chunk upload = %d", build, code)
		}
	}
	for _, build := range []string{"A", "B"} {
		_, res := e.assemble(e.token, "clipapp", req)
		for k, v := range res {
			if v.State != "ok" || len(v.MissingChunks) != 0 {
				t.Fatalf("build %s assemble[%s] = %+v", build, k, v)
			}
		}
		if res[nativeSum].Detail != "ignored: not a Dart symbol file" {
			t.Fatalf("build %s: native ELF not reported as ignored: %+v", build, res[nativeSum])
		}
	}
	if n := e.countDebugFiles(); n != 1 {
		t.Fatalf("stored %d debug files, want 1", n)
	}

	// A finished file whose row is gone since (deleted, retention) is not
	// reported ok from memory: the client must upload it again.
	if _, err := e.store.Delete(t.Context(), e.proj.ID, androidID, debugfiles.KindDartELF); err != nil {
		t.Fatal(err)
	}
	if _, res := e.assemble(e.token, "clipapp", req); res[elfSum].State != "not_found" {
		t.Fatalf("after delete = %+v", res[elfSum])
	}
	e.uploadChunks(e.token, [][]byte{android}, true)
	if _, res := e.assemble(e.token, "clipapp", req); res[elfSum].State != "ok" || e.countDebugFiles() != 1 {
		t.Fatalf("re-upload after delete = %+v, rows %d", res[elfSum], e.countDebugFiles())
	}
}
