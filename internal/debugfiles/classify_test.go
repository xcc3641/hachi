package debugfiles_test

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/xcc3641/hachi/internal/debugfiles"
	"github.com/xcc3641/hachi/internal/debugfiles/elftest"
)

func gunzip(t *testing.T, path string) []byte {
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

func TestClassify(t *testing.T) {
	dartELF := gunzip(t, filepath.Join("..", "..", "third_party", "dartsym", "testdata", "app.android-arm64.symbols.gz"))
	e2eELF := gunzip(t, filepath.Join("..", "symbolicate", "testdata", "e2e", "app.android-arm64.symbols.gz"))
	dsym := gunzip(t, filepath.Join("..", "..", "third_party", "dartsym", "testdata", "app.ios-arm64.symbols.gz"))
	def := debugfiles.Filter{IgnoreNames: debugfiles.DefaultIgnoreNames}
	tiny := debugfiles.Filter{MaxDWARFBytes: 1000}
	cases := []struct {
		name   string
		upload string
		kind   debugfiles.Kind
		data   []byte
		f      debugfiles.Filter
		keep   bool
		reason string
		soname string
	}{
		{"real Dart split-debug-info", "app.android-arm64.symbols", debugfiles.KindDartELF, dartELF, def, true, "", ""},
		{"real e2e Dart symbols", "app.android-arm64.symbols", debugfiles.KindDartELF, e2eELF, def, true, "", ""},
		{"real iOS Dart dSYM", "app.ios-arm64.symbols", debugfiles.KindDSYM, dsym, def, true, "", ""},
		{"Dart ELF over the DWARF cap", "x.symbols", debugfiles.KindDartELF, dartELF, tiny, false, debugfiles.TooLarge, ""},
		{"dSYM over the DWARF cap", "App", debugfiles.KindDSYM, dsym, tiny, false, debugfiles.TooLarge, ""},
		{"engine by name", "build/app/intermediates/merged_native_libs/release/out/lib/arm64-v8a/libflutter.so", debugfiles.KindDartELF, dartELF, def, false, debugfiles.IgnoredName, ""},
		{"Vulkan layer glob, windows path", `C:\b\lib\x86_64\libVkLayer_khronos_validation.so`, debugfiles.KindDartELF, nil, def, false, debugfiles.IgnoredName, ""},
		{"engine by content (no name)", "", debugfiles.KindDartELF, elftest.Build(elftest.Spec{SONAME: "libflutter.so", Dynsym: []string{"JNI_OnLoad"}}), def, false, debugfiles.NotDartELF, "libflutter.so"},
		{"string table mentions _kDart but no symbol uses it", "", debugfiles.KindDartELF,
			elftest.Build(elftest.Spec{Dynsym: []string{"JNI_OnLoad"}, ExtraStrings: []string{"_kDartVmSnapshotData"}}), def, false, debugfiles.NotDartELF, ""},
		{"suffix of a longer name is not a Dart symbol", "", debugfiles.KindDartELF,
			elftest.Build(elftest.Spec{Symtab: []string{"foo_kDartVmSnapshotInstructions"}}), def, false, debugfiles.NotDartELF, ""},
		{"synthetic Dart ELF (static symtab)", "", debugfiles.KindDartELF,
			elftest.Build(elftest.Spec{Symtab: []string{"_kDartIsolateSnapshotInstructions"}, DebugBytes: 1 << 20}), def, true, "", ""},
		{"synthetic Dart ELF with 100 MiB declared DWARF", "", debugfiles.KindDartELF,
			elftest.Build(elftest.Spec{Dynsym: []string{"_kDartVmSnapshotInstructions"}, DebugBytes: 100 << 20}), def, false, debugfiles.TooLarge, ""},
		{"proguard is always kept", "libflutter.txt", debugfiles.KindProguard, []byte("a -> b:\n"), tiny, true, "", ""},
		{"obfuscation map is always kept", "", debugfiles.KindDartSymbolMap, []byte(`["A","b"]`), tiny, true, "", ""},
		{"unparsable ELF is left to symbolication", "", debugfiles.KindDartELF, []byte("\x7fELF garbage"), def, true, "", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			v := debugfiles.Classify(c.upload, c.kind, bytes.NewReader(c.data), c.f)
			if v.Keep != c.keep || v.Reason != c.reason || v.SONAME != c.soname {
				t.Fatalf("Classify = %+v, want keep=%v reason=%q soname=%q", v, c.keep, c.reason, c.soname)
			}
			if !v.Keep && v.Detail() == "" {
				t.Fatal("no detail for an ignored file")
			}
		})
	}
}

func TestFilterFromEnv(t *testing.T) {
	unset := func(string) (string, bool) { return "", false }
	if f := debugfiles.FilterFromEnv(unset); !f.IgnoredName("libdartjni.so") || f.MaxDWARFBytes != debugfiles.DefaultMaxDWARFBytes {
		t.Fatalf("default filter %+v", f)
	}
	empty := func(string) (string, bool) { return "", true }
	if f := debugfiles.FilterFromEnv(empty); f.IgnoredName("libflutter.so") {
		t.Fatal("empty variable must ignore nothing")
	}
	custom := func(string) (string, bool) { return " libfoo*.so , ,bar.so", true }
	f := debugfiles.FilterFromEnv(custom)
	if !f.IgnoredName("/x/libfoo_1.so") || !f.IgnoredName("bar.so") || f.IgnoredName("libflutter.so") || f.IgnoredName("") {
		t.Fatalf("custom filter %+v", f)
	}
}

// The builder's output is what debug/elf reads (guards the helper itself).
func TestELFTestBuilder(t *testing.T) {
	b := elftest.Build(elftest.Spec{SONAME: "libx.so", Dynsym: []string{"a"}, Symtab: []string{"b"}, DebugBytes: 5})
	if binary.LittleEndian.Uint16(b[16:]) != 3 {
		t.Fatal("not ET_DYN")
	}
}
