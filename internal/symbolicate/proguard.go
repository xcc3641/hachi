// Ported from crashlite internal/native/proguard.go @7ce0ebf (author: Hugo).

package symbolicate

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strconv"
	"strings"
	"sync"

	"github.com/xcc3641/hachi/internal/debugfiles"
)

const maxCachedProguardClasses = 256

// proguardIndex indexes a ProGuard/R8 mapping.txt file by obfuscated class
// name and byte range, parsing member lines lazily on lookup. A 90+ MB R8
// mapping typically has ~15k classes, so the index fits in a few MiB while
// stack trace lookups only read the handful of classes present in the trace.
type proguardIndex struct {
	file      debugfiles.File
	classes   map[string]pgClassMeta
	origFiles map[string]string // origClass -> explicit R8 sourceFile

	mu     sync.RWMutex
	closed bool
	parsed map[string]*pgParsedClass
}

type pgClassMeta struct {
	orig        string
	sourceFile  string
	blockStart  int64
	blockEnd    int64
	synthesized bool
}

type pgParsedClass struct {
	meta    pgClassMeta
	methods map[string][]pgMember
}

type pgMember struct {
	startLine        int
	endLine          int
	hasRange         bool
	origClass        string
	origMethod       string
	origStart        int
	origEnd          int
	hasOrigStart     bool
	hasOrigEnd       bool
	crossClass       bool
	synthesized      bool
	isOutline        bool
	outlinePositions map[int]int
	rewriteRules     []pgRewriteRule
}

type pgRewriteRule struct {
	throwsDesc        string // e.g. "Ljava/lang/NullPointerException;"
	removeInnerFrames int
}

// pgFrame is one remapped JVM frame (callee-first when returned in slices).
type pgFrame struct {
	Class       string
	Method      string
	File        string
	Line        int
	HasLine     bool
	Inlined     bool
	Synthesized bool
}

type pgRemapOutcome int

const (
	pgOutcomeNoMatch pgRemapOutcome = iota
	pgOutcomeFrames
	pgOutcomeOutline
	pgOutcomeRewriteCleared
)

// newProguardIndex scans f once to build the per-class offset index. On
// success, the returned index takes ownership of f until Close is called.
func newProguardIndex(f debugfiles.File) (*proguardIndex, error) {
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	br := bufio.NewReaderSize(f, 256*1024)
	classes := make(map[string]pgClassMeta)
	origFiles := make(map[string]string)

	var (
		offset    int64
		curObf    string
		curMeta   pgClassMeta
		hasCur    bool
		inHeader  bool // true between class header and first indented member line
		firstLine = true
	)

	flush := func(end int64) {
		if !hasCur {
			return
		}
		curMeta.blockEnd = end
		classes[curObf] = curMeta
		if curMeta.sourceFile != "" {
			origFiles[curMeta.orig] = curMeta.sourceFile
		}
		hasCur = false
	}

	for {
		raw, err := br.ReadBytes('\n')
		if len(raw) > 0 {
			lineStart := offset
			offset += int64(len(raw))
			lineBytes := raw
			if firstLine {
				firstLine = false
				lineBytes = bytes.TrimPrefix(lineBytes, []byte{0xef, 0xbb, 0xbf})
			}
			lineBytes = bytes.TrimRight(lineBytes, "\r\n")
			if len(lineBytes) > 0 {
				first := lineBytes[0]
				if first == ' ' || first == '\t' {
					inHeader = false
				} else if first == '#' {
					if hasCur && inHeader {
						if c, ok := parseR8Comment(string(lineBytes)); ok {
							switch c.ID {
							case "sourceFile":
								if c.FileName != "" {
									curMeta.sourceFile = c.FileName
								}
							case "com.android.tools.r8.synthesized":
								curMeta.synthesized = true
							}
						}
					}
				} else {
					if orig, obf, ok := parseClassHeader(string(lineBytes)); ok {
						flush(lineStart)
						curObf = obf
						curMeta = pgClassMeta{
							orig:       orig,
							blockStart: offset,
						}
						hasCur = true
						inHeader = true
					}
				}
			}
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
	}
	flush(offset)

	if len(classes) == 0 {
		return nil, errors.New("proguard mapping contains no class entries")
	}
	return &proguardIndex{
		file:      f,
		classes:   classes,
		origFiles: origFiles,
		parsed:    make(map[string]*pgParsedClass),
	}, nil
}

func (p *proguardIndex) Close() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return
	}
	p.closed = true
	p.parsed = nil
	if p.file != nil {
		_ = p.file.Close()
		p.file = nil
	}
}

func (p *proguardIndex) isClosed() bool {
	p.mu.RLock()
	closed := p.closed
	p.mu.RUnlock()
	return closed
}

// RemapClass translates an obfuscated JVM class name to its original name.
func (p *proguardIndex) RemapClass(obfClass string) (string, bool) {
	meta, ok := p.classes[obfClass]
	if !ok {
		return "", false
	}
	return meta.orig, true
}

// SourceFile returns the explicit R8 sourceFile recorded for origClass, if any.
func (p *proguardIndex) SourceFile(origClass string) string {
	return p.origFiles[origClass]
}

// loadClass returns the parsed member table for obfClass, reading only its
// slice of the backing mapping file on a cache miss.
func (p *proguardIndex) loadClass(obfClass string) (*pgParsedClass, bool) {
	meta, ok := p.classes[obfClass]
	if !ok {
		return nil, false
	}

	p.mu.RLock()
	if p.closed {
		p.mu.RUnlock()
		return nil, false
	}
	if cached, found := p.parsed[obfClass]; found {
		p.mu.RUnlock()
		return cached, true
	}
	blockLen := meta.blockEnd - meta.blockStart
	var raw []byte
	if blockLen > 0 {
		raw = make([]byte, blockLen)
		n, err := p.file.ReadAt(raw, meta.blockStart)
		if err != nil && !errors.Is(err, io.EOF) {
			p.mu.RUnlock()
			return nil, false
		}
		raw = raw[:n]
	}
	p.mu.RUnlock()

	cls := parseClassBlock(meta, raw)

	p.mu.Lock()
	if !p.closed {
		if len(p.parsed) >= maxCachedProguardClasses {
			p.parsed = make(map[string]*pgParsedClass, maxCachedProguardClasses/2)
		}
		p.parsed[obfClass] = cls
	}
	p.mu.Unlock()
	return cls, true
}

func parseClassBlock(meta pgClassMeta, raw []byte) *pgParsedClass {
	cls := &pgParsedClass{
		meta:    meta,
		methods: make(map[string][]pgMember),
	}
	var (
		lastObf string
		lastIdx = -1
	)
	rest := string(raw)
	for len(rest) > 0 {
		line, next, _ := strings.Cut(rest, "\n")
		rest = next
		line = strings.TrimRight(line, "\r")
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		if trimmed[0] == '#' {
			if lastIdx >= 0 {
				if c, ok := parseR8Comment(trimmed); ok {
					m := &cls.methods[lastObf][lastIdx]
					applyMemberComment(m, c)
				}
			}
			continue
		}
		member, obfName, ok := parseMemberLine(trimmed, meta.orig)
		if !ok {
			// Field mapping or unrecognized line: clear lastIdx so any
			// following field-level comment does not attach to an earlier method.
			lastIdx = -1
			continue
		}
		if meta.synthesized && !member.crossClass {
			member.synthesized = true
		}
		list := append(cls.methods[obfName], member)
		cls.methods[obfName] = list
		lastObf = obfName
		lastIdx = len(list) - 1
	}
	return cls
}

func applyMemberComment(m *pgMember, c r8Comment) {
	switch c.ID {
	case "com.android.tools.r8.synthesized":
		m.synthesized = true
	case "com.android.tools.r8.outline":
		m.isOutline = true
	case "com.android.tools.r8.outlineCallsite":
		if len(c.Positions) > 0 {
			if m.outlinePositions == nil {
				m.outlinePositions = make(map[int]int, len(c.Positions))
			}
			for k, v := range c.Positions {
				if ki, err := strconv.Atoi(k); err == nil {
					m.outlinePositions[ki] = v
				}
			}
		}
	case "com.android.tools.r8.rewriteFrame":
		rule := parseRewriteRule(c)
		if rule.removeInnerFrames > 0 {
			m.rewriteRules = append(m.rewriteRules, rule)
		}
	}
}

func parseRewriteRule(c r8Comment) pgRewriteRule {
	var rule pgRewriteRule
	for _, cond := range c.Conditions {
		cond = strings.TrimSpace(cond)
		if inner, ok := strings.CutPrefix(cond, "throws("); ok {
			if desc, ok := strings.CutSuffix(inner, ")"); ok {
				rule.throwsDesc = strings.TrimSpace(desc)
			}
		}
	}
	for _, act := range c.Actions {
		act = strings.TrimSpace(act)
		if inner, ok := strings.CutPrefix(act, "removeInnerFrames("); ok {
			if numStr, ok := strings.CutSuffix(inner, ")"); ok {
				if n, err := strconv.Atoi(strings.TrimSpace(numStr)); err == nil && n > 0 {
					rule.removeInnerFrames += n
				}
			}
		}
	}
	return rule
}

// RemapFrame remaps one obfuscated JVM frame. It returns callee-first frames
// (so inlined callees precede their callers) and updates carriedOutlinePos for
// R8 outline/outlineCallsite pairs.
func (p *proguardIndex) RemapFrame(
	obfClass, obfMethod string,
	line int,
	hasLine bool,
	origFilename string,
	excDescriptor string,
	applyRewrite bool,
	carriedOutlinePos *int,
) ([]pgFrame, pgRemapOutcome) {
	cls, ok := p.loadClass(obfClass)
	if !ok {
		return nil, pgOutcomeNoMatch
	}

	methods := cls.methods[obfMethod]
	if len(methods) > 0 && hasLine && line > 0 {
		matched := matchMembersByLine(methods, line)
		if len(matched) > 0 {
			// Check for outline frame.
			if matched[0].isOutline {
				if carriedOutlinePos != nil {
					*carriedOutlinePos = line
				}
				return nil, pgOutcomeOutline
			}
			// If previous frame was an outline, resolve via outlineCallsite positions.
			if carriedOutlinePos != nil && *carriedOutlinePos > 0 {
				if remappedLine, ok := findOutlineCallsitePos(matched, *carriedOutlinePos); ok {
					*carriedOutlinePos = 0
					line = remappedLine
					matched = matchMembersByLine(methods, line)
				} else {
					*carriedOutlinePos = 0
				}
			}
			if len(matched) > 0 {
				return p.materializeMatched(cls.meta, matched, line, origFilename, excDescriptor, applyRewrite)
			}
		}
	}

	// Clear any unconsumed outline position if we fell through to non-range lookup.
	if carriedOutlinePos != nil && *carriedOutlinePos > 0 {
		*carriedOutlinePos = 0
	}

	// Fallback 1: unambiguous method mapping (when line info is missing or did not match a range).
	if len(methods) > 0 {
		if origClass, origMethod, ok := unambiguousMethod(methods); ok {
			file := p.resolveFile(origClass, cls.meta, origFilename, origClass != cls.meta.orig)
			return []pgFrame{{
				Class:   origClass,
				Method:  origMethod,
				File:    file,
				Line:    line,
				HasLine: hasLine && line > 0,
			}}, pgOutcomeFrames
		}
	}

	// Fallback 2: remap the class name only.
	file := p.resolveFile(cls.meta.orig, cls.meta, origFilename, false)
	return []pgFrame{{
		Class:   cls.meta.orig,
		Method:  obfMethod,
		File:    file,
		Line:    line,
		HasLine: hasLine && line > 0,
	}}, pgOutcomeFrames
}

func (p *proguardIndex) materializeMatched(
	meta pgClassMeta,
	matched []pgMember,
	line int,
	origFilename string,
	excDescriptor string,
	applyRewrite bool,
) ([]pgFrame, pgRemapOutcome) {
	// Collect rewrite rules from all members in the matched inline group.
	removeInner := 0
	if applyRewrite && excDescriptor != "" {
		for _, m := range matched {
			for _, rule := range m.rewriteRules {
				if rule.throwsDesc == "" || rule.throwsDesc == excDescriptor {
					removeInner += rule.removeInnerFrames
				}
			}
		}
	}

	frames := make([]pgFrame, 0, len(matched))
	for i, m := range matched {
		mappedLine := remapLine(m, line)
		file := p.resolveFile(m.origClass, meta, origFilename, m.crossClass)
		frames = append(frames, pgFrame{
			Class:       m.origClass,
			Method:      m.origMethod,
			File:        file,
			Line:        mappedLine,
			HasLine:     mappedLine > 0,
			Inlined:     len(matched) > 1 && i < len(matched)-1,
			Synthesized: m.synthesized,
		})
	}

	if removeInner > 0 {
		if removeInner >= len(frames) {
			return nil, pgOutcomeRewriteCleared
		}
		frames = frames[removeInner:]
		// Recompute Inlined flags after stripping inner frames.
		for i := range frames {
			frames[i].Inlined = len(frames) > 1 && i < len(frames)-1
		}
	}
	return frames, pgOutcomeFrames
}

// matchMembersByLine finds the first contiguous group of entries whose
// obfuscated line range covers line. In R8/ProGuard mappings, inlined frames
// share the exact same startLine:endLine and appear callee-first.
func matchMembersByLine(methods []pgMember, line int) []pgMember {
	for i, m := range methods {
		if !m.hasRange || line < m.startLine || line > m.endLine {
			continue
		}
		end := i + 1
		for end < len(methods) &&
			methods[end].hasRange &&
			methods[end].startLine == m.startLine &&
			methods[end].endLine == m.endLine {
			end++
		}
		return methods[i:end]
	}
	return nil
}

func findOutlineCallsitePos(matched []pgMember, outlinePos int) (int, bool) {
	for _, m := range matched {
		if m.outlinePositions != nil {
			if pos, ok := m.outlinePositions[outlinePos]; ok {
				return pos, true
			}
		}
	}
	return 0, false
}

// unambiguousMethod returns (origClass, origMethod, true) when all entries
// (or all non-inlined outer entries) agree on a single original method.
func unambiguousMethod(methods []pgMember) (string, string, bool) {
	// First prefer entries without line ranges (direct method renames).
	var class, method string
	found := false
	for _, m := range methods {
		if m.hasRange {
			continue
		}
		if !found {
			class, method, found = m.origClass, m.origMethod, true
		} else if class != m.origClass || method != m.origMethod {
			return "", "", false
		}
	}
	if found {
		return class, method, true
	}

	// Otherwise check if every range group has the same outermost caller
	// (ignoring cross-class inlined callees and synthesized bridges).
	for i := 0; i < len(methods); {
		m := methods[i]
		end := i + 1
		for end < len(methods) &&
			methods[end].hasRange &&
			methods[end].startLine == m.startLine &&
			methods[end].endLine == m.endLine {
			end++
		}
		// Pick the outermost non-synthesized member of this inline group.
		var outer pgMember
		picked := false
		for j := end - 1; j >= i; j-- {
			if !methods[j].synthesized {
				outer = methods[j]
				picked = true
				break
			}
		}
		if !picked {
			outer = methods[end-1]
		}
		if !found {
			class, method, found = outer.origClass, outer.origMethod, true
		} else if class != outer.origClass || method != outer.origMethod {
			return "", "", false
		}
		i = end
	}
	return class, method, found
}

func remapLine(m pgMember, frameLine int) int {
	if !m.hasOrigStart {
		return frameLine
	}
	if m.origStart == 0 && (!m.hasOrigEnd || m.origEnd == 0) {
		return 0
	}
	if !m.hasOrigEnd || m.origEnd == m.origStart {
		return m.origStart
	}
	if m.hasRange {
		mapped := m.origStart + (frameLine - m.startLine)
		if mapped < m.origStart {
			return m.origStart
		}
		return mapped
	}
	return m.origStart
}

func (p *proguardIndex) resolveFile(origClass string, outerMeta pgClassMeta, origFilename string, crossClass bool) string {
	if f := p.origFiles[origClass]; f != "" {
		return f
	}
	if !crossClass && outerMeta.sourceFile != "" {
		return outerMeta.sourceFile
	}
	if !crossClass && isMeaningfulSourceFile(origFilename) {
		return origFilename
	}
	return synthesizeJavaSourceFile(origClass)
}

func isMeaningfulSourceFile(name string) bool {
	if name == "" || name == "SourceFile" || name == "Unknown Source" {
		return false
	}
	return strings.Contains(name, ".")
}

// synthesizeJavaSourceFile derives "Outer.java" from "com.pkg.Outer$Inner".
func synthesizeJavaSourceFile(origClass string) string {
	name := origClass
	if dot := strings.LastIndexByte(name, '.'); dot >= 0 {
		name = name[dot+1:]
	}
	if dollar := strings.IndexByte(name, '$'); dollar >= 0 {
		name = name[:dollar]
	}
	if name == "" {
		return ""
	}
	return name + ".java"
}

// classNameToDescriptor turns "java.lang.NullPointerException" into
// "Ljava/lang/NullPointerException;".
func classNameToDescriptor(fullClass string) string {
	if fullClass == "" {
		return ""
	}
	return "L" + strings.ReplaceAll(fullClass, ".", "/") + ";"
}

func parseClassHeader(line string) (orig, obf string, ok bool) {
	body, hasColon := strings.CutSuffix(strings.TrimSpace(line), ":")
	if !hasColon {
		return "", "", false
	}
	orig, obf, ok = strings.Cut(body, " -> ")
	if !ok || orig == "" || obf == "" {
		return "", "", false
	}
	if strings.ContainsAny(orig, " \t") || strings.ContainsAny(obf, " \t") {
		return "", "", false
	}
	return orig, obf, true
}

// parseMemberLine parses a ProGuard/R8 method mapping line:
//
//	[startLine:endLine:]<returnType> [<origClass>.]<origMethod>(<params>)[:origStart[:origEnd]] -> <obfMethod>
func parseMemberLine(line, currentOrigClass string) (pgMember, string, bool) {
	arrow := strings.LastIndex(line, " -> ")
	if arrow < 0 {
		return pgMember{}, "", false
	}
	left := strings.TrimSpace(line[:arrow])
	obfMethod := strings.TrimSpace(line[arrow+4:])
	if obfMethod == "" {
		return pgMember{}, "", false
	}
	// Strip trailing comma seen in rare residual-signature examples.
	obfMethod = strings.TrimSuffix(obfMethod, ",")

	lparen := strings.IndexByte(left, '(')
	rparen := strings.LastIndexByte(left, ')')
	if lparen < 0 || rparen < lparen {
		// Field mapping.
		return pgMember{}, "", false
	}

	var m pgMember

	// Optional leading "start:end:" before return type.
	if sp := strings.IndexByte(left[:lparen], ' '); sp > 0 {
		prefix := left[:sp]
		if c1 := strings.IndexByte(prefix, ':'); c1 > 0 {
			if c2 := strings.IndexByte(prefix[c1+1:], ':'); c2 > 0 {
				s1, err1 := strconv.Atoi(prefix[:c1])
				s2, err2 := strconv.Atoi(prefix[c1+1 : c1+1+c2])
				if err1 == nil && err2 == nil && s1 >= 0 && s2 >= s1 {
					m.startLine = s1
					m.endLine = s2
					m.hasRange = true
					left = left[c1+1+c2+1:]
					lparen -= c1 + 1 + c2 + 1
					rparen -= c1 + 1 + c2 + 1
				}
			}
		}
	}

	// Between return type and '(': [<origClass>.]<origMethod>.
	sp := strings.LastIndexByte(left[:lparen], ' ')
	if sp < 0 || sp+1 >= lparen {
		return pgMember{}, "", false
	}
	methodPart := left[sp+1 : lparen]
	if dot := strings.LastIndexByte(methodPart, '.'); dot >= 0 {
		clsName := methodPart[:dot]
		m.origMethod = methodPart[dot+1:]
		// R8 occasionally writes an unqualified simple class name for members
		// of the enclosing class (e.g. "MainActivity$$ExternalSyntheticLambda1.run").
		if clsName == currentOrigClass || (!strings.Contains(clsName, ".") && strings.HasSuffix(currentOrigClass, "."+clsName)) {
			m.origClass = currentOrigClass
			m.crossClass = false
		} else {
			m.origClass = clsName
			m.crossClass = true
		}
	} else {
		m.origClass = currentOrigClass
		m.origMethod = methodPart
	}
	if m.origClass == "" || m.origMethod == "" {
		return pgMember{}, "", false
	}

	// Optional trailing ":origStart" or ":origStart:origEnd" after ')'.
	after := left[rparen+1:]
	if tail, ok := strings.CutPrefix(after, ":"); ok && tail != "" {
		if a, b, hasSecond := strings.Cut(tail, ":"); hasSecond {
			n1, err1 := strconv.Atoi(a)
			n2, err2 := strconv.Atoi(b)
			if err1 == nil && err2 == nil && n1 >= 0 && n2 >= 0 {
				m.origStart = n1
				m.origEnd = n2
				m.hasOrigStart = true
				m.hasOrigEnd = true
			}
		} else if n1, err1 := strconv.Atoi(tail); err1 == nil && n1 >= 0 {
			m.origStart = n1
			m.hasOrigStart = true
		}
	}

	return m, obfMethod, true
}

type r8Comment struct {
	ID         string         `json:"id"`
	FileName   string         `json:"fileName"`
	Positions  map[string]int `json:"positions"`
	Outline    string         `json:"outline"`
	Conditions []string       `json:"conditions"`
	Actions    []string       `json:"actions"`
}

func parseR8Comment(line string) (r8Comment, bool) {
	s := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "#"))
	if len(s) < 2 || s[0] != '{' || s[len(s)-1] != '}' {
		return r8Comment{}, false
	}
	var c r8Comment
	if json.Unmarshal([]byte(s), &c) == nil && c.ID != "" {
		return c, true
	}
	// R8 spec examples sometimes use single quotes or unquoted keys.
	norm := normalizeR8JSON(s)
	if json.Unmarshal([]byte(norm), &c) == nil && c.ID != "" {
		return c, true
	}
	return r8Comment{}, false
}

// normalizeR8JSON converts single-quoted strings and simple unquoted object
// keys used in R8 doc/legacy comments into valid JSON.
func normalizeR8JSON(s string) string {
	var b strings.Builder
	b.Grow(len(s) + 16)
	inSingle := false
	inDouble := false
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if inSingle {
			if ch == '\\' && i+1 < len(s) {
				next := s[i+1]
				if next == '\'' {
					b.WriteByte('\'')
				} else {
					b.WriteByte('\\')
					b.WriteByte(next)
				}
				i++
				continue
			}
			if ch == '\'' {
				b.WriteByte('"')
				inSingle = false
				continue
			}
			if ch == '"' {
				b.WriteString(`\"`)
				continue
			}
			b.WriteByte(ch)
			continue
		}
		if inDouble {
			b.WriteByte(ch)
			if ch == '\\' && i+1 < len(s) {
				i++
				b.WriteByte(s[i])
			} else if ch == '"' {
				inDouble = false
			}
			continue
		}
		switch ch {
		case '\'':
			b.WriteByte('"')
			inSingle = true
		case '"':
			b.WriteByte('"')
			inDouble = true
		default:
			// Quote bare identifier keys immediately followed by ':'.
			if (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || ch == '_' {
				j := i + 1
				for j < len(s) && ((s[j] >= 'a' && s[j] <= 'z') || (s[j] >= 'A' && s[j] <= 'Z') || (s[j] >= '0' && s[j] <= '9') || s[j] == '_') {
					j++
				}
				k := j
				for k < len(s) && (s[k] == ' ' || s[k] == '\t') {
					k++
				}
				if k < len(s) && s[k] == ':' {
					b.WriteByte('"')
					b.WriteString(s[i:j])
					b.WriteByte('"')
					i = j - 1
					continue
				}
			}
			b.WriteByte(ch)
		}
	}
	return b.String()
}
