// Ported from crashlite dartsym/dartsym.go @7ce0ebf (author: Hugo). MIT, see LICENSE.

// Package dartsym symbolizes non-symbolic Dart AOT stack traces (Flutter
// release builds with --obfuscate --split-debug-info) using only the Go
// standard library. It reads the DWARF that gen_snapshot writes into
// app.<platform>-<arch>.symbols: an ELF file on Android, a Mach-O dSYM
// companion on iOS.
//
// Semantics mirror package:native_stack_traces 0.7.1 (`decode translate`),
// which is what `flutter symbolize` uses: inlined frames are expanded innermost
// first and artificial (VM-internal) frames are dropped.
package dartsym

import (
	"bufio"
	"bytes"
	"debug/dwarf"
	"debug/elf"
	"debug/macho"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Frame is one symbolized Dart call.
type Frame struct {
	Function string
	File     string
	Line     int
	Column   int
	Inlined  bool
	internal bool
}

func (f Frame) String() string {
	var b strings.Builder
	b.WriteString(f.Function)
	b.WriteString(" (")
	b.WriteString(f.File)
	if f.Line > 0 {
		fmt.Fprintf(&b, ":%d", f.Line)
		if f.Column > 0 {
			fmt.Fprintf(&b, ":%d", f.Column)
		}
	}
	b.WriteString(")")
	return b.String()
}

type unit struct {
	lr    *dwarf.LineReader
	files []*dwarf.LineFile
}

func (u *unit) file(i int) string {
	if i < 0 || i >= len(u.files) || u.files[i] == nil {
		return "<unknown file>"
	}
	return u.files[i].Name
}

// node is a concrete subprogram or inlined_subroutine DIE with a PC range.
type node struct {
	inlined    bool
	origin     dwarf.Offset
	spec       dwarf.Offset
	name       string
	low, high  uint64
	artificial bool
	callFile   int
	callLine   int
	callCol    int
	children   []*node
	cu         *unit
}

type symEntry struct {
	addr uint64
	name string
}

// Symbolizer resolves virtual addresses in one Dart snapshot or native binary.
// It is not safe for concurrent use: dwarf.LineReader is stateful, so a
// server should guard each Symbolizer with a mutex or keep one per worker.
type Symbolizer struct {
	BuildID    string // ELF GNU build-id or Mach-O UUID, lowercase hex without dashes
	isELF      bool
	textVMAddr uint64
	symbols    map[string]uint64
	symtab     []symEntry // non-Dart Mach-O symbol fallback, sorted by addr
	names      map[dwarf.Offset]string
	links      map[dwarf.Offset]dwarf.Offset
	funcs      []*node // top-level concrete subprograms sorted by low PC
}

// IsDart reports whether this debug file is a Flutter Dart AOT snapshot
// (carrying _kDart* snapshot symbols), as opposed to a general native binary.
func (s *Symbolizer) IsDart() bool {
	return len(s.symbols) > 0
}

// New parses an ELF or Mach-O debug file.
func New(r io.ReaderAt) (*Symbolizer, error) {
	s := &Symbolizer{
		symbols: map[string]uint64{},
		names:   map[dwarf.Offset]string{},
		links:   map[dwarf.Offset]dwarf.Offset{},
	}
	var d *dwarf.Data
	if ef, err := elf.NewFile(r); err == nil {
		s.isELF = true
		if d, err = ef.DWARF(); err != nil {
			return nil, err
		}
		syms, _ := ef.Symbols()
		dyn, _ := ef.DynamicSymbols()
		for _, sym := range append(syms, dyn...) {
			if strings.HasPrefix(sym.Name, "_kDart") {
				s.symbols[sym.Name] = sym.Value
			}
		}
		if sec := ef.Section(".note.gnu.build-id"); sec != nil {
			if b, err := sec.Data(); err == nil && len(b) >= 16 {
				nameSz := binary.LittleEndian.Uint32(b[0:])
				descSz := binary.LittleEndian.Uint32(b[4:])
				off := 12 + (nameSz+3)&^3
				if int(off+descSz) <= len(b) {
					s.BuildID = hex.EncodeToString(b[off : off+descSz])
				}
			}
		}
	} else if mf, err := macho.NewFile(r); err == nil {
		if d, err = mf.DWARF(); err != nil {
			return nil, err
		}
		if mf.Symtab != nil {
			for _, sym := range mf.Symtab.Syms {
				// Mach-O C symbols may carry an extra leading underscore.
				name := sym.Name
				if strings.HasPrefix(name, "__kDart") {
					name = name[1:]
				}
				if strings.HasPrefix(name, "_kDart") {
					s.symbols[name] = sym.Value
				}
			}
		}
		for _, l := range mf.Loads {
			if seg, ok := l.(*macho.Segment); ok && seg.Name == "__TEXT" {
				s.textVMAddr = seg.Addr
			}
			raw := l.Raw()
			if len(raw) >= 24 && binary.LittleEndian.Uint32(raw) == 0x1b { // LC_UUID
				s.BuildID = hex.EncodeToString(raw[8:24])
			}
		}
		if len(s.symbols) == 0 && mf.Symtab != nil {
			for _, sym := range mf.Symtab.Syms {
				// Skip STAB debug entries (Type&0xe0 != 0) and undefined symbols.
				if sym.Type&0xe0 != 0 || sym.Sect == 0 || sym.Value == 0 || sym.Name == "" {
					continue
				}
				name := strings.TrimPrefix(sym.Name, "_")
				if name != "" {
					s.symtab = append(s.symtab, symEntry{addr: sym.Value, name: name})
				}
			}
			sort.Slice(s.symtab, func(i, j int) bool { return s.symtab[i].addr < s.symtab[j].addr })
		}
	} else {
		return nil, errors.New("dartsym: neither ELF nor Mach-O")
	}
	if err := s.index(d); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *Symbolizer) index(d *dwarf.Data) error {
	r := d.Reader()
	var cu *unit
	// parents mirrors DIE nesting; each slot holds the nearest tracked ancestor.
	var parents []*node
	for {
		e, err := r.Next()
		if err != nil {
			return err
		}
		if e == nil {
			break
		}
		if e.Tag == 0 {
			if len(parents) > 0 { // tolerate trailing padding NULLs
				parents = parents[:len(parents)-1]
			}
			continue
		}
		if name, ok := e.Val(dwarf.AttrName).(string); ok && name != "" {
			s.names[e.Offset] = name
		} else if lname, ok := e.Val(dwarf.AttrLinkageName).(string); ok && lname != "" {
			s.names[e.Offset] = lname
		}
		if origin, ok := e.Val(dwarf.AttrAbstractOrigin).(dwarf.Offset); ok {
			s.links[e.Offset] = origin
		} else if spec, ok := e.Val(dwarf.AttrSpecification).(dwarf.Offset); ok {
			s.links[e.Offset] = spec
		}
		var parent *node
		if len(parents) > 0 {
			parent = parents[len(parents)-1]
		}
		cur := parent
		switch e.Tag {
		case dwarf.TagCompileUnit:
			lr, err := d.LineReader(e)
			if err != nil {
				return fmt.Errorf("dartsym: line table: %v", err)
			}
			if lr != nil {
				cu = &unit{lr: lr, files: lr.Files()}
			} else {
				cu = &unit{}
			}
		case dwarf.TagSubprogram, dwarf.TagInlinedSubroutine:
			rs, err := d.Ranges(e)
			if err != nil || len(rs) == 0 {
				break
			}
			origin, _ := e.Val(dwarf.AttrAbstractOrigin).(dwarf.Offset)
			spec, _ := e.Val(dwarf.AttrSpecification).(dwarf.Offset)
			name, _ := e.Val(dwarf.AttrName).(string)
			if name == "" {
				name, _ = e.Val(dwarf.AttrLinkageName).(string)
			}
			artificial, _ := e.Val(dwarf.AttrArtificial).(bool)
			callFile := intAttr(e, dwarf.AttrCallFile)
			callLine := intAttr(e, dwarf.AttrCallLine)
			callCol := intAttr(e, dwarf.AttrCallColumn)
			for i, rng := range rs {
				n := &node{
					inlined:    e.Tag == dwarf.TagInlinedSubroutine,
					low:        rng[0],
					high:       rng[1],
					cu:         cu,
					callFile:   callFile,
					callLine:   callLine,
					callCol:    callCol,
					origin:     origin,
					spec:       spec,
					name:       name,
					artificial: artificial,
				}
				if parent == nil {
					s.funcs = append(s.funcs, n)
				} else {
					parent.children = append(parent.children, n)
				}
				if i == 0 {
					cur = n
				}
			}
		}
		if e.Children {
			parents = append(parents, cur)
		}
	}
	sort.Slice(s.funcs, func(i, j int) bool { return s.funcs[i].low < s.funcs[j].low })
	return nil
}

func intAttr(e *dwarf.Entry, a dwarf.Attr) int {
	v, _ := e.Val(a).(int64)
	return int(v)
}

func (s *Symbolizer) fnName(n *node) string {
	if n.name != "" {
		return n.name
	}
	off := n.origin
	if off == 0 {
		off = n.spec
	}
	for range 8 {
		if off == 0 {
			break
		}
		if name, ok := s.names[off]; ok && name != "" {
			return name
		}
		off = s.links[off]
	}
	return ""
}

func (s *Symbolizer) lookupSymtab(addr uint64) string {
	if len(s.symtab) == 0 {
		return ""
	}
	i := sort.Search(len(s.symtab), func(i int) bool { return s.symtab[i].addr > addr }) - 1
	if i < 0 {
		return ""
	}
	return s.symtab[i].name
}

func (s *Symbolizer) callInfo(n *node, addr uint64) []Frame {
	if addr < n.low || addr >= n.high {
		return nil
	}
	for _, c := range n.children {
		if fs := s.callInfo(c, addr); fs != nil {
			file := "<unknown file>"
			if n.cu != nil {
				file = n.cu.file(c.callFile)
			}
			return append(fs, Frame{
				Function: s.fnName(n), Inlined: n.inlined, internal: n.artificial,
				File: file, Line: c.callLine, Column: c.callCol,
			})
		}
	}
	var le dwarf.LineEntry
	name := s.fnName(n)
	if name == "" && !s.IsDart() {
		name = s.lookupSymtab(addr)
	}
	f := Frame{Function: name, Inlined: n.inlined, internal: n.artificial && addr != n.low}
	if n.cu != nil && n.cu.lr != nil {
		if err := n.cu.lr.SeekPC(addr, &le); err == nil && le.File != nil {
			f.File, f.Line, f.Column = le.File.Name, le.Line, le.Column
		}
	}
	return []Frame{f}
}

// Lookup returns the user-visible frames at a virtual address, innermost first.
// ok is false when no DWARF function covers addr (e.g. VM stubs).
func (s *Symbolizer) Lookup(addr uint64) (frames []Frame, ok bool) {
	i := sort.Search(len(s.funcs), func(i int) bool { return s.funcs[i].low > addr }) - 1
	if i < 0 {
		return nil, false
	}
	var all []Frame
	for j := i; j >= 0 && j >= i-8; j-- {
		if all = s.callInfo(s.funcs[j], addr); all != nil {
			break
		}
	}
	if all == nil {
		return nil, false
	}
	for _, f := range all {
		if !f.internal {
			frames = append(frames, f)
		}
	}
	return frames, true
}

// LookupRelative resolves an offset relative to the loaded image base (i.e.
// instruction_addr - image_addr), adding the Mach-O __TEXT segment vmaddr when
// non-zero (e.g. 0x100000000 for arm64 executables).
func (s *Symbolizer) LookupRelative(rel uint64) ([]Frame, bool) {
	return s.Lookup(s.textVMAddr + rel)
}

// SymbolicateSentryFrame resolves a frame as sentry_dart reports it for
// obfuscated builds: frame.instruction_addr (absolute PC) plus the matching
// debug_meta.images[].image_addr (isolate_dso_base). Returned frames are
// innermost first; Sentry's frames array is oldest first, so callers reverse.
func (s *Symbolizer) SymbolicateSentryFrame(instructionAddr, imageAddr uint64) ([]Frame, bool) {
	if instructionAddr < imageAddr {
		return nil, false
	}
	return s.LookupRelative(instructionAddr - imageAddr)
}

// DebugID returns the Sentry debug_id for this file, i.e. the value sentry_dart
// puts in debug_meta.images[].debug_id. ELF build-ids are truncated/padded to
// 16 bytes and the first three UUID fields byte-swapped (little-endian arch);
// Mach-O UUIDs are used as-is.
func (s *Symbolizer) DebugID() string {
	b, err := hex.DecodeString(s.BuildID)
	if err != nil {
		return ""
	}
	id := make([]byte, 16)
	copy(id, b)
	if s.isELF {
		for _, r := range [][2]int{{0, 4}, {4, 6}, {6, 8}} {
			for i, j := r[0], r[1]-1; i < j; i, j = i+1, j-1 {
				id[i], id[j] = id[j], id[i]
			}
		}
	}
	h := hex.EncodeToString(id)
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}

const headerStart = "*** *** *** *** *** *** *** *** *** *** *** *** *** *** *** ***"

var (
	frameRE  = regexp.MustCompile(`#(\d+) abs ([\da-f]+)(?: unit \d+)?(?: virt ([\da-f]+))?(?: (.*))?$`)
	symOffRE = regexp.MustCompile(`^(\S+)\+0x([\da-f]+)`)
	instrRE  = regexp.MustCompile(`isolate_instructions(?:=|: )([\da-f]+)`)
)

// Translate rewrites every non-symbolic frame line in r into symbolic frames
// and copies all other lines unchanged.
func (s *Symbolizer) Translate(r io.Reader, w io.Writer) error {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	bw := bufio.NewWriter(w)
	defer bw.Flush()
	var instr uint64
	depth := 0
	for sc.Scan() {
		line := sc.Text()
		if strings.Contains(line, headerStart) {
			depth, instr = 0, 0
		}
		if m := instrRE.FindStringSubmatch(line); m != nil {
			instr, _ = strconv.ParseUint(m[1], 16, 64)
		}
		loc := frameRE.FindStringSubmatchIndex(line)
		if loc == nil {
			fmt.Fprintln(bw, line)
			continue
		}
		addr, ok := s.addressOf(line, loc, instr)
		if !ok {
			fmt.Fprintln(bw, line)
			continue
		}
		frames, found := s.Lookup(addr)
		if !found {
			// No DWARF function: VM stub, treated as internal like the reference.
			continue
		}
		prefix := strings.TrimRight(line[:loc[0]], " \t")
		if prefix != "" {
			prefix += " "
		}
		for _, f := range frames {
			fmt.Fprintf(bw, "%s#%-6d %s\n", prefix, depth, f)
			depth++
		}
	}
	return sc.Err()
}

func (s *Symbolizer) addressOf(line string, loc []int, instr uint64) (uint64, bool) {
	group := func(i int) string {
		if loc[2*i] < 0 {
			return ""
		}
		return line[loc[2*i]:loc[2*i+1]]
	}
	// 1. symbol+offset, e.g. "_kDartSnapshotText+0x26f67".
	if m := symOffRE.FindStringSubmatch(group(4)); m != nil {
		if base, ok := s.symbols[m[1]]; ok {
			off, _ := strconv.ParseUint(m[2], 16, 64)
			return base + off, true
		}
	}
	text, hasText := s.textBase()
	// 2. absolute PC relative to isolate_instructions from the header.
	if instr != 0 && hasText {
		abs, _ := strconv.ParseUint(group(2), 16, 64)
		if abs >= instr {
			return text + abs - instr, true
		}
	}
	// 3. virtual address printed by the VM.
	if v := group(3); v != "" {
		a, err := strconv.ParseUint(v, 16, 64)
		return a, err == nil
	}
	return 0, false
}

func (s *Symbolizer) textBase() (uint64, bool) {
	for _, n := range []string{"_kDartSnapshotText", "_kDartIsolateSnapshotInstructions"} {
		if v, ok := s.symbols[n]; ok {
			return v, true
		}
	}
	return 0, false
}

// TranslateString is a convenience wrapper around Translate.
func (s *Symbolizer) TranslateString(in string) (string, error) {
	var b bytes.Buffer
	err := s.Translate(strings.NewReader(in), &b)
	return b.String(), err
}
