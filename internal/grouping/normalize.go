package grouping

import (
	"regexp"
	"strconv"
	"strings"
)

// FunctionRule rewrites an unstable part of a function (or module) name.
// The table is applied in order; each rule is one line of the table in
type FunctionRule struct {
	Name    string
	Pattern *regexp.Regexp
	Replace string
}

// FunctionRules is the normalization table for function and module names.
var FunctionRules = []FunctionRule{
	// Native symbolizers append the offset into the symbol: "foo + 123".
	{"symbol offset", regexp.MustCompile(`\s*\+\s*(0x[0-9a-fA-F]+|\d+)$`), ""},
	// Swift: "specialized Foo.bar()" is the same code as "Foo.bar()".
	{"swift specialized", regexp.MustCompile(`^(generic )?specialized `), ""},
	// Swift closures are numbered per enclosing function.
	{"swift closure index", regexp.MustCompile(`(implicit )?closure #\d+`), "closure"},
	// Java lambdas: lambda$onCreate$0 → lambda$onCreate$.
	{"java lambda index", regexp.MustCompile(`lambda\$([A-Za-z0-9_]*)\$\d+`), "lambda$$${1}$$"},
	// D8/R8 synthetic lambda classes: $$Lambda$Foo$123, $ExternalSyntheticLambda3.
	{"java synthetic lambda", regexp.MustCompile(`\$\$Lambda\$[A-Za-z0-9_$]*?(\$\d+)?(/0x[0-9a-fA-F]+)?(@[0-9a-fA-F]+)?$`), "$$$$Lambda"},
	{"java external synthetic lambda", regexp.MustCompile(`\$\$?ExternalSynthetic(Lambda|Outline|ApiModelOutline)\d+`), "$$$$ExternalSynthetic${1}"},
	// Anonymous / Kotlin coroutine classes: Foo$1, Foo$bar$1$2 → Foo$, Foo$bar$.
	{"java anonymous class index", regexp.MustCompile(`(\$\d+)+\b`), "$$"},
	// JVM hidden classes printed with their address.
	{"jvm hidden class address", regexp.MustCompile(`/0x[0-9a-fA-F]+`), ""},
}

// dartKeep are the angle-bracket tokens Dart uses in names; generic
// argument stripping must keep them.
var dartKeep = []string{"<anonymous closure>", "<asynchronous suspension>", "<optimized out>", "<anonymous>"}

// NormalizeFunction returns the stable form of a function name.
func NormalizeFunction(fn string) string {
	fn = strings.TrimSpace(fn)
	if fn == "" || fn == "<redacted>" || fn == "?" || fn == "<unknown>" {
		return ""
	}
	for _, r := range FunctionRules {
		fn = r.Pattern.ReplaceAllString(fn, r.Replace)
	}
	fn = stripBrackets(fn, '<', '>', dartKeep)
	fn = stripParams(fn)
	return strings.TrimSpace(fn)
}

// NormalizeModule applies the same table to a module / class name.
func NormalizeModule(m string) string {
	m = strings.TrimSpace(m)
	for _, r := range FunctionRules {
		m = r.Pattern.ReplaceAllString(m, r.Replace)
	}
	return stripBrackets(m, '<', '>', nil)
}

// stripBrackets removes balanced open…close groups (generic arguments)
// except the literal tokens in keep.
func stripBrackets(s string, open, close byte, keep []string) string {
	if strings.IndexByte(s, open) < 0 {
		return s
	}
	var b strings.Builder
	depth := 0
	for i := 0; i < len(s); i++ {
		if depth == 0 {
			kept := false
			for _, k := range keep {
				if strings.HasPrefix(s[i:], k) {
					b.WriteString(k)
					i += len(k) - 1
					kept = true
					break
				}
			}
			if kept {
				continue
			}
		}
		switch s[i] {
		case open:
			depth++
		case close:
			if depth > 0 {
				depth--
			} else {
				b.WriteByte(s[i])
			}
		default:
			if depth == 0 {
				b.WriteByte(s[i])
			}
		}
	}
	if depth != 0 { // unbalanced: leave it alone
		return s
	}
	return b.String()
}

// stripParams turns "foo(int, char const*)" / "Foo.bar(x:y:)" into "foo()"
// so overloads printed with their argument types stay one frame. Objective-C
// selectors ("-[A b:]") have no parentheses and are untouched.
func stripParams(s string) string {
	if !strings.Contains(s, "(") {
		return s
	}
	var b strings.Builder
	depth := 0
	for i := 0; i < len(s); i++ {
		switch c := s[i]; c {
		case '(':
			if depth == 0 {
				b.WriteByte('(')
			}
			depth++
		case ')':
			if depth > 0 {
				depth--
				if depth == 0 {
					b.WriteByte(')')
				}
			}
		default:
			if depth == 0 {
				b.WriteByte(c)
			}
		}
	}
	if depth != 0 {
		return s
	}
	return b.String()
}

// noiseFrames are runtime trampolines that appear in any order between the
// same two pieces of code (Dart zones, the microtask and timer loops). They
// only matter when grouping falls back to all frames.
var noiseFramePrefixes = []string{
	"_rootRun", "_CustomZone.", "_RootZone.", "_ZoneDelegate.", "_rootHandleError",
	"_microtaskLoop", "_startMicrotaskLoop", "_runPendingImmediateCallback",
	"_RawReceivePort._handleMessage", "_RawReceivePortImpl._handleMessage",
	"_Timer._runTimers", "_Timer._handleMessage",
}

// IsNoiseFrame reports whether a normalized function is a runtime trampoline.
func IsNoiseFrame(fn string) bool {
	for _, p := range noiseFramePrefixes {
		if strings.HasPrefix(fn, p) {
			return true
		}
	}
	return false
}

var hashSegment = regexp.MustCompile(`[.-][0-9a-fA-F]{7,}(\.|$)`)

// NormalizeFilename keeps the stable part of a source file name: Dart
// "package:" URIs as they are, otherwise the base name without build hashes
// ("main.3f2a1b9c.js" → "main.js"). Absolute paths contain user names and
// install directories, so they never count.
func NormalizeFilename(f string) string {
	f = strings.TrimSpace(f)
	if f == "" || strings.HasPrefix(f, "<") {
		return ""
	}
	if i := strings.IndexAny(f, "?#"); i >= 0 {
		f = f[:i]
	}
	if strings.HasPrefix(f, "package:") || strings.HasPrefix(f, "dart:") {
		return f
	}
	if i := strings.LastIndexAny(f, `/\`); i >= 0 {
		f = f[i+1:]
	}
	for {
		g := hashSegment.ReplaceAllString(f, "$1")
		if g == f {
			break
		}
		f = g
	}
	return f
}

// baseName of an image path ("/usr/lib/libc.so" → "libc.so").
func baseName(p string) string {
	p = strings.TrimSpace(p)
	if i := strings.LastIndexAny(p, `/\`); i >= 0 {
		return p[i+1:]
	}
	return p
}

// normalizeHex lower-cases a hex address and drops leading zeros.
func normalizeHex(s string) (uint64, bool) {
	s = strings.TrimSpace(strings.ToLower(s))
	s = strings.TrimPrefix(s, "0x")
	if s == "" {
		return 0, false
	}
	v, err := strconv.ParseUint(s, 16, 64)
	return v, err == nil
}

// relativeAddr is the frame's offset into its image: relative_addr when the
// symbolicator reported it, else instruction_addr − image_addr.
func relativeAddr(f Frame) string {
	if v, ok := normalizeHex(f.RelativeAddr); ok {
		return "0x" + strconv.FormatUint(v, 16)
	}
	ia, ok1 := normalizeHex(f.InstructionAddr)
	ba, ok2 := normalizeHex(f.ImageAddr)
	if ok1 && ok2 && ba > 0 && ia >= ba {
		return "0x" + strconv.FormatUint(ia-ba, 16)
	}
	return ""
}

// frameComponent is the grouping identity of one frame, "" when the frame
// carries nothing stable. addr reports an image+offset identity.
func frameComponent(f Frame) (c string, addr bool) {
	fn := NormalizeFunction(f.Function)
	if fn == "" && f.Symbol != SymbolOK {
		// No symbol: identify the frame by where it is in which binary.
		// Stable within one build.
		off := relativeAddr(f)
		img := strings.ToLower(strings.TrimSpace(f.DebugID))
		if img == "" {
			img = baseName(f.Image)
		}
		if img == "" {
			img = baseName(f.Package)
		}
		if off == "" || img == "" {
			return "", false
		}
		return "addr:" + img + "+" + off, true
	}
	if fn == "" {
		return "", false
	}
	loc := NormalizeModule(f.Module)
	if loc == "" {
		loc = NormalizeFilename(f.Filename)
	}
	if loc == "" {
		return "frame:" + fn, false
	}
	return "frame:" + loc + "|" + fn, false
}
