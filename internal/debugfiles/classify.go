package debugfiles

import (
	"bytes"
	"debug/elf"
	"debug/macho"
	"io"
	"path"
	"strings"
)

// Which uploads are worth keeping: build
// directories carry the Flutter engine, Vulkan validation layers and other
// native libraries with full DWARF that symbolication never reads (v1 has no
// engine symbols, and they exceed MaxDWARFBytes anyway). They are accepted
// and dropped ("收下不存"), never stored.

// DefaultMaxDWARFBytes is the largest DWARF symbolication parses; larger
// dSYM / Dart ELF files are not kept. internal/symbolicate uses the same
// value as its default MaxDWARFBytes.
const DefaultMaxDWARFBytes = 64 << 20

// EnvIgnoreNames overrides DefaultIgnoreNames: comma-separated globs matched
// against the upload's base name ("" = ignore no name).
const EnvIgnoreNames = "HACHI_DEBUGFILES_IGNORE_NAMES"

// DefaultIgnoreNames are never Dart symbols.
var DefaultIgnoreNames = []string{"libflutter.so", "libVkLayer_*.so", "libdartjni.so"}

// Reasons a file is not kept (ingest_counters kind debugfile_ignored).
const (
	IgnoredName = "ignored_name" // base name in the ignore list (decided before upload)
	NotDartELF  = "not_dart_elf" // an ELF without Dart snapshot symbols (engine, native library)
	TooLarge    = "too_large"    // DWARF over MaxDWARFBytes
)

// Filter is the keep / drop configuration.
type Filter struct {
	IgnoreNames   []string // globs (path.Match) on the base name
	MaxDWARFBytes int64    // 0 = DefaultMaxDWARFBytes
}

// FilterFromEnv reads EnvIgnoreNames through lookup (os.LookupEnv): unset =
// DefaultIgnoreNames, set to "" = no name is ignored.
func FilterFromEnv(lookup func(string) (string, bool)) Filter {
	f := Filter{IgnoreNames: DefaultIgnoreNames, MaxDWARFBytes: DefaultMaxDWARFBytes}
	if v, ok := lookup(EnvIgnoreNames); ok {
		f.IgnoreNames = nil
		for _, g := range strings.Split(v, ",") {
			if g = strings.TrimSpace(g); g != "" {
				f.IgnoreNames = append(f.IgnoreNames, g)
			}
		}
	}
	return f
}

func (f Filter) maxDWARF() int64 {
	if f.MaxDWARFBytes > 0 {
		return f.MaxDWARFBytes
	}
	return DefaultMaxDWARFBytes
}

// IgnoredName reports whether name's base name (either slash) matches the
// ignore list.
func (f Filter) IgnoredName(name string) bool {
	base := path.Base(strings.ReplaceAll(strings.TrimSpace(name), "\\", "/"))
	if base == "" || base == "." || base == "/" {
		return false
	}
	for _, g := range f.IgnoreNames {
		if ok, _ := path.Match(g, base); ok {
			return true
		}
	}
	return false
}

// Verdict is Classify's answer.
type Verdict struct {
	Keep       bool
	Reason     string // IgnoredName, NotDartELF, TooLarge when !Keep
	SONAME     string // ELF DT_SONAME, for reports ("" if none)
	DWARFBytes int64  // .debug_* sections (ELF) / largest __DWARF segment (Mach-O)
}

// Detail is the human reason sentry-cli shows.
func (v Verdict) Detail() string {
	switch v.Reason {
	case IgnoredName:
		return "ignored: file name is on the server's ignore list (not a Dart symbol file)"
	case NotDartELF:
		return "ignored: not a Dart symbol file"
	case TooLarge:
		return "ignored: debug information larger than the server symbolicates"
	}
	return ""
}

// Classify decides whether a debug file of kind is kept. name is the upload
// name ("" when unknown, e.g. a crashlite import); r reads the content.
// ProGuard mappings and Dart obfuscation maps are always kept. It is pure:
// it only reads r.
func Classify(name string, kind Kind, r io.ReaderAt, f Filter) Verdict {
	if f.IgnoredName(name) {
		return Verdict{Reason: IgnoredName}
	}
	switch kind {
	case KindDartELF:
		return classifyELF(r, f)
	case KindDSYM:
		return classifyMachO(r, f)
	}
	return Verdict{Keep: true}
}

func classifyELF(r io.ReaderAt, f Filter) Verdict {
	ef, err := elf.NewFile(r)
	if err != nil {
		return Verdict{Keep: true} // not ours to judge; symbolication reports parse errors
	}
	v := Verdict{Keep: true}
	if names, err := ef.DynString(elf.DT_SONAME); err == nil && len(names) > 0 {
		v.SONAME = names[0]
	}
	for _, s := range ef.Sections {
		if strings.HasPrefix(s.Name, ".debug_") || strings.HasPrefix(s.Name, ".zdebug_") {
			v.DWARFBytes += int64(s.Size)
		}
	}
	if !hasDartSymbol(ef) {
		v.Keep, v.Reason = false, NotDartELF
		return v
	}
	if v.DWARFBytes > f.maxDWARF() {
		v.Keep, v.Reason = false, TooLarge
	}
	return v
}

// dartPrefix starts every Dart snapshot symbol (_kDartVmSnapshotInstructions,
// _kDartIsolateSnapshotInstructions, ...; what third_party/dartsym looks up).
var dartPrefix = []byte("_kDart")

// hasDartSymbol scans .symtab and .dynsym for a _kDart… name without
// materializing every symbol (the engine has hundreds of thousands): the
// string table is searched for names starting with the prefix, and only
// then the symbol entries for one pointing at such a name.
func hasDartSymbol(ef *elf.File) bool {
	for _, typ := range []elf.SectionType{elf.SHT_SYMTAB, elf.SHT_DYNSYM} {
		for _, sym := range ef.Sections {
			if sym.Type != typ || int(sym.Link) >= len(ef.Sections) {
				continue
			}
			strtab, err := ef.Sections[sym.Link].Data()
			if err != nil {
				continue
			}
			offs := map[uint32]bool{}
			for i := 0; ; {
				j := bytes.Index(strtab[i:], dartPrefix)
				if j < 0 {
					break
				}
				at := i + j
				if at == 0 || strtab[at-1] == 0 {
					offs[uint32(at)] = true
				}
				i = at + 1
			}
			if len(offs) == 0 {
				continue
			}
			if symtabNames(ef, sym, offs) {
				return true
			}
		}
	}
	return false
}

// symtabNames reports whether any entry of sym has st_name in offs.
func symtabNames(ef *elf.File, sym *elf.Section, offs map[uint32]bool) bool {
	size := 16 // Elf32_Sym
	if ef.Class == elf.ELFCLASS64 {
		size = 24
	}
	rd := sym.Open()
	buf := make([]byte, size*1024)
	for {
		n, err := io.ReadFull(rd, buf)
		for e := 0; e+size <= n; e += size {
			if offs[ef.ByteOrder.Uint32(buf[e:])] { // st_name is the first word in both classes
				return true
			}
		}
		if err != nil {
			return false
		}
	}
}

func classifyMachO(r io.ReaderAt, f Filter) Verdict {
	var files []*macho.File
	if mf, err := macho.NewFile(r); err == nil {
		files = append(files, mf)
	} else if ff, err := macho.NewFatFile(r); err == nil {
		for _, a := range ff.Arches {
			files = append(files, a.File)
		}
	} else {
		return Verdict{Keep: true}
	}
	v := Verdict{Keep: true}
	for _, mf := range files {
		var n int64
		for _, s := range mf.Sections {
			if s.Seg == "__DWARF" {
				n += int64(s.Size)
			}
		}
		// One slice is parsed at a time; the largest decides.
		v.DWARFBytes = max(v.DWARFBytes, n)
	}
	if v.DWARFBytes > f.maxDWARF() {
		v.Keep, v.Reason = false, TooLarge
	}
	return v
}
