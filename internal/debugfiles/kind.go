// Ported from crashlite internal/debugfiles/store.go @7ce0ebf (author: Hugo).

// Package debugfiles stores the debug information files (DIFs) that
// symbolication reads: Flutter's split-debug-info ELF, iOS App.framework
// dSYMs, Dart obfuscation maps and ProGuard/R8 mappings. The sentry-cli
// upload API only writes (Store.Put); symbolication only reads (Store.Open,
// through internal/symbolicate.Source). Key = (project, debug_id, kind), as in
// crashlite docs/contract.md.
package debugfiles

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io"
	"strings"
)

// Kind tells which parser a stored file is meant for.
type Kind string

const (
	// KindDartELF is app.android-<arch>.symbols from --split-debug-info.
	KindDartELF Kind = "dart_elf"
	// KindDSYM is the Mach-O DWARF file of App.framework.dSYM (or
	// app.ios-arm64.symbols, which has the same format).
	KindDSYM Kind = "dsym"
	// KindDartSymbolMap is the JSON obfuscation map from
	// --extra-gen-snapshot-options=--save-obfuscation-map, used to restore
	// exception type names. Optional.
	KindDartSymbolMap Kind = "dart_symbol_map"
	// KindProguard is a ProGuard/R8 mapping.txt file keyed by its mapping UUID.
	KindProguard Kind = "proguard"
)

func (k Kind) Valid() bool {
	switch k {
	case KindDartELF, KindDSYM, KindDartSymbolMap, KindProguard:
		return true
	}
	return false
}

var (
	ErrNotFound       = errors.New("debug file not found")
	ErrInvalidDebugID = errors.New("invalid debug id")
	ErrInvalidKind    = errors.New("invalid debug file kind")
)

// File is an opened debug file. dartsym.New needs io.ReaderAt.
type File interface {
	io.Reader
	io.ReaderAt
	io.Seeker
	io.Closer
}

// Kinds lists every kind, in the order of the debug_files CHECK constraint.
var Kinds = []Kind{KindDartELF, KindDSYM, KindDartSymbolMap, KindProguard}

// NormalizeDebugID returns the canonical lowercase UUID form Sentry uses
// ("aee3b3ce-4ef8-5745-4e46-22561ee7caf8"). It accepts upper case, missing
// dashes and Breakpad's trailing age ("...-0" or a 33rd+ hex digit); the age
// is dropped because Dart snapshots always have age 0.
func NormalizeDebugID(id string) (string, error) {
	h := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(id), "-", ""))
	if len(h) < 32 || len(h) > 40 {
		return "", ErrInvalidDebugID
	}
	h = h[:32]
	if _, err := hex.DecodeString(h); err != nil {
		return "", ErrInvalidDebugID
	}
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32], nil
}

// Detect classifies a file by its leading bytes; ok is false for anything
// symbolication cannot use (sentry-cli source bundles, PDBs, ...).
func Detect(head []byte) (Kind, bool) {
	switch {
	case bytes.HasPrefix(head, []byte("\x7fELF")):
		return KindDartELF, true
	case len(head) >= 4 && isMachOMagic(binary.BigEndian.Uint32(head)):
		return KindDSYM, true
	}
	if t := bytes.TrimLeft(head, " \t\r\n"); len(t) > 0 && t[0] == '[' {
		return KindDartSymbolMap, true
	}
	if isProguardMapping(head) {
		return KindProguard, true
	}
	return "", false
}

// isProguardMapping reports whether head looks like the beginning of a
// ProGuard or R8 mapping.txt file. Callers should pass at least a few KiB so
// R8 header comments fit before the first class mapping line.
func isProguardMapping(head []byte) bool {
	if len(head) == 0 || bytes.IndexByte(head, 0) >= 0 {
		return false
	}
	head = bytes.TrimPrefix(head, []byte{0xef, 0xbb, 0xbf}) // UTF-8 BOM
	rest := string(head)
	for len(rest) > 0 {
		line, next, hasNL := strings.Cut(rest, "\n")
		rest = next
		line = strings.TrimRight(line, "\r")
		if strings.TrimSpace(line) == "" {
			continue
		}
		if strings.HasPrefix(line, "#") {
			if strings.Contains(line, "com.android.tools.r8.mapping") ||
				strings.HasPrefix(line, "# compiler: R8") ||
				strings.HasPrefix(line, "# compiler: ProGuard") {
				return true
			}
			continue
		}
		// Class mapping lines are never indented; an indented line before any
		// class header means this is not a ProGuard mapping file.
		if line[0] == ' ' || line[0] == '\t' {
			return false
		}
		// If the line was truncated by the head buffer without a newline, only
		// accept if it is already complete (ends with ':').
		_ = hasNL
		return isProguardClassHeader(line)
	}
	return false
}

func isProguardClassHeader(line string) bool {
	line = strings.TrimSpace(line)
	body, ok := strings.CutSuffix(line, ":")
	if !ok {
		return false
	}
	orig, obf, ok := strings.Cut(body, " -> ")
	if !ok || orig == "" || obf == "" {
		return false
	}
	return isJavaClassToken(orig) && isJavaClassToken(obf)
}

func isJavaClassToken(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c <= ' ' || c >= 0x7f || c == ':' || c == '(' || c == ')' || c == '/' || c == '\\' {
			return false
		}
	}
	return true
}

func isMachOMagic(m uint32) bool {
	switch m {
	case 0xfeedface, 0xfeedfacf, 0xcefaedfe, 0xcffaedfe, // thin, either endianness
		0xcafebabe, 0xcafebabf: // fat
		return true
	}
	return false
}
