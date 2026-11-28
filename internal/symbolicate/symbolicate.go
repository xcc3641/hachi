// Ported from crashlite internal/native/symbolicate.go and the rewrite hook of
// internal/issues/crashlite_native.go @7ce0ebf (author: Hugo).

// Package symbolicate rewrites the frames of a Sentry event from uploaded
// debug files, before grouping and again when an event is read:
//
//   - Dart AOT frames (Flutter --obfuscate --split-debug-info): sentry_dart
//     sends {"platform":"native","instruction_addr":"0x…"} and lists the Dart
//     snapshot in debug_meta.images (type "elf" on Android, "macho" on iOS)
//     with image_addr = isolate_dso_base; the frames are resolved with
//     third_party/dartsym against the dart_elf / dsym file of that debug id;
//   - obfuscated Dart exception types, from the dart_symbol_map;
//   - native frames of an app's own dSYM that dartsym can read;
//   - Java/Kotlin frames and exception classes, from ProGuard/R8 mappings
//     (debug_meta.images of type "proguard").
//
// Missing debug files are not an error: the frames are marked missing (see
// sentryevent.StatusMissing) and keep their offset and debug id, so grouping
// stays stable and a later pass picks the file up. Process is idempotent.
//
// The core never touches a database: debug files come through Source.
package symbolicate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/xcc3641/hachi/internal/debugfiles"
	"github.com/xcc3641/hachi/internal/sentryevent"
	"github.com/xcc3641/hachi/third_party/dartsym"
)

// Source yields debug files by (project, debug id, kind). It returns
// debugfiles.ErrNotFound when nothing was uploaded. *debugfiles.Store
// implements it; tests use MemSource or a Store over a directory.
type Source interface {
	Open(ctx context.Context, p debugfiles.Project, debugID string, kind debugfiles.Kind) (debugfiles.File, error)
}

// Toucher is optionally implemented by a Source that records when a file was
// last used (retention keeps used files). *debugfiles.Store implements it.
type Toucher interface {
	TouchLastUsed(ctx context.Context, p debugfiles.Project, debugID string, kind debugfiles.Kind) error
}

// Options tunes the caches. Zero fields take the defaults, which are
// crashlite's constants.
type Options struct {
	// CacheSize is how many parsed DWARF files, and separately how many
	// ProGuard indices, stay loaded. A Dart symbolizer holds ~13–18 MiB.
	CacheSize int // default 2
	// CacheIdle drops cached files nobody asked for, to give memory back.
	CacheIdle time.Duration // default 10m
	// MapRecheck is how long a missing obfuscation map is remembered, so a
	// map uploaded after the symbols is picked up.
	MapRecheck time.Duration // default 1m
	// TouchEvery is how often a cached file refreshes its last-used time.
	TouchEvery time.Duration // default 24h
	// MaxDWARFBytes skips larger debug files (e.g. the 140 MB
	// Flutter.framework dSYM) to protect memory.
	MaxDWARFBytes int64 // default 64 MiB
	// MaxMapBytes caps an obfuscation map.
	MaxMapBytes int64 // default 64 MiB
	Logger      *slog.Logger
}

const (
	defaultCacheSize     = 2
	defaultCacheIdle     = 10 * time.Minute
	defaultMapRecheck    = time.Minute
	defaultTouchEvery    = 24 * time.Hour
	defaultMaxDWARFBytes = debugfiles.DefaultMaxDWARFBytes // uploads over it are not kept either
	defaultMaxMapBytes   = 64 << 20
)

func (o Options) withDefaults() Options {
	if o.CacheSize <= 0 {
		o.CacheSize = defaultCacheSize
	}
	if o.CacheIdle <= 0 {
		o.CacheIdle = defaultCacheIdle
	}
	if o.MapRecheck <= 0 {
		o.MapRecheck = defaultMapRecheck
	}
	if o.TouchEvery <= 0 {
		o.TouchEvery = defaultTouchEvery
	}
	if o.MaxDWARFBytes <= 0 {
		o.MaxDWARFBytes = defaultMaxDWARFBytes
	}
	if o.MaxMapBytes <= 0 {
		o.MaxMapBytes = defaultMaxMapBytes
	}
	if o.Logger == nil {
		o.Logger = slog.Default()
	}
	return o
}

// Image outcome in Result.
const (
	ImageOK      = "ok"      // debug file loaded and used
	ImageMissing = "missing" // nothing uploaded for the debug id (yet)
	ImageSkipped = "skipped" // uploaded but not usable; see ImageResult.Reason
)

// Skip reasons.
const (
	ReasonTooLarge   = "too_large"   // over MaxDWARFBytes
	ReasonParseError = "parse_error" // dartsym or the ProGuard parser rejected it
	ReasonOpenError  = "open_error"  // the Source failed with something other than not-found
)

// ImageResult is what one pass did with one debug file.
type ImageResult struct {
	DebugID string
	Kind    debugfiles.Kind
	Status  string // ImageOK, ImageMissing, ImageSkipped
	Reason  string // set when Status is ImageSkipped
	// Frames counts the input frames that pointed into this image and needed
	// symbolication; Symbolicated of them were rewritten.
	Frames       int
	Symbolicated int
}

// Result reports one Process call.
type Result struct {
	// Changed is true when the event was modified (frames symbolicated or
	// newly marked missing, exception types restored). When false the event
	// is untouched and the caller can keep the original bytes.
	Changed bool
	Images  []ImageResult
}

// Symbolicator rewrites events. It is safe for concurrent use.
type Symbolicator struct {
	src  Source
	opt  Options
	log  *slog.Logger
	now  func() time.Time
	load singleflight.Group

	mu        sync.Mutex
	entries   []*entry              // parsed DWARF, most recently used first
	pgEntries []*pgEntry            // ProGuard/R8 indices, most recently used first
	typeMaps  map[string]*typeEntry // project/debugID -> cached dart_symbol_map
	sweep     *time.Timer
	closed    bool
	stats     CacheStats
}

// CacheStats counts cache activity since New.
type CacheStats struct {
	Loads     int // debug files parsed (DWARF, ProGuard, obfuscation maps)
	Hits      int // lookups served from the cache
	Evictions int // entries dropped for size or idleness
}

type typeEntry struct {
	types map[string]string
	at    time.Time
	used  time.Time
}

type entry struct {
	key     string
	used    time.Time // guarded by Symbolicator.mu
	touched time.Time // guarded by Symbolicator.mu

	mu  sync.Mutex // dartsym.Symbolizer is not safe for concurrent use
	sym *dartsym.Symbolizer
}

// New returns a Symbolicator reading debug files from src.
func New(src Source, opt Options) *Symbolicator {
	opt = opt.withDefaults()
	return &Symbolicator{src: src, opt: opt, log: opt.Logger, now: time.Now}
}

// Close drops every cached file and stops the idle timer. Process keeps
// working afterwards but caches nothing.
func (s *Symbolicator) Close() {
	s.mu.Lock()
	s.closed = true
	if s.sweep != nil {
		s.sweep.Stop()
		s.sweep = nil
	}
	pg := s.pgEntries
	s.entries, s.pgEntries, s.typeMaps = nil, nil, nil
	s.mu.Unlock()
	for _, e := range pg {
		e.evict()
	}
}

// Stats returns the cache counters.
func (s *Symbolicator) Stats() CacheStats {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stats
}

type image struct {
	kind    debugfiles.Kind
	debugID string
	addr    uint64
	size    uint64
}

// Process symbolicates every unsymbolicated frame of ev in place: native
// (Dart / dSYM) frames of exceptions and threads, JVM frames of exceptions,
// threads and the top-level stack trace. Errors loading a debug file are
// logged and reported in Result.Images, never returned, so a bad upload
// cannot stall the pipeline; the only error is a cancelled ctx.
func (s *Symbolicator) Process(ctx context.Context, p debugfiles.Project, ev *sentryevent.Event) (Result, error) {
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	if ev == nil || ev.DebugMeta == nil {
		return Result{}, nil
	}
	rec := newRecorder()
	changed := false
	if hasNativeFrames(ev) {
		if images := dartImages(ev); len(images) > 0 {
			r := rewriter{s: s, ctx: ctx, project: p, images: images, rec: rec}
			for _, ex := range ev.Exceptions() {
				if ex == nil || ex.Stacktrace == nil {
					continue
				}
				if out, did := r.frames(ex.Stacktrace.Frames); did {
					ex.Stacktrace.Frames = out
					r.changed = true
				}
				r.restoreType(ex)
			}
			for _, th := range ev.ThreadValues() {
				if th == nil || th.Stacktrace == nil {
					continue
				}
				if out, did := r.frames(th.Stacktrace.Frames); did {
					th.Stacktrace.Frames = out
					r.changed = true
				}
			}
			changed = r.changed
		}
	}
	if pgIDs := proguardImageIDs(ev); len(pgIDs) > 0 {
		if s.rewriteJVM(ctx, p, ev, pgIDs, rec) {
			changed = true
		}
	}
	return Result{Changed: changed, Images: rec.list}, ctx.Err()
}

// hasNativeFrames stands in for crashlite's `"instruction_addr"` substring
// test: native rewriting (and the type restore that rides on it) only runs
// when some frame carries an address.
func hasNativeFrames(ev *sentryevent.Event) bool {
	for _, st := range ev.AllStacktraces() {
		for _, f := range st.Frames {
			if f != nil && f.Has("instruction_addr") {
				return true
			}
		}
	}
	return false
}

type recorder struct {
	list []ImageResult
	at   map[string]int
}

func newRecorder() *recorder { return &recorder{at: map[string]int{}} }

func (r *recorder) get(debugID string, kind debugfiles.Kind) *ImageResult {
	k := debugID + "/" + string(kind)
	i, ok := r.at[k]
	if !ok {
		i = len(r.list)
		r.at[k] = i
		r.list = append(r.list, ImageResult{DebugID: debugID, Kind: kind})
	}
	return &r.list[i]
}

func (r *recorder) status(debugID string, kind debugfiles.Kind, status, reason string) *ImageResult {
	ir := r.get(debugID, kind)
	ir.Status, ir.Reason = status, reason
	return ir
}

func dartImages(ev *sentryevent.Event) []image {
	var out []image
	for _, img := range ev.Images() {
		if img == nil {
			continue
		}
		var kind debugfiles.Kind
		switch img.Type {
		case "elf":
			kind = debugfiles.KindDartELF
		case "macho":
			kind = debugfiles.KindDSYM
		default:
			continue
		}
		id, err := debugfiles.NormalizeDebugID(img.DebugID)
		addr, ok := img.ImageAddr.Uint64()
		if err != nil || !ok {
			continue
		}
		sz, _ := img.ImageSize.Uint64()
		out = append(out, image{kind: kind, debugID: id, addr: addr, size: sz})
	}
	return out
}

type rewriter struct {
	s       *Symbolicator
	ctx     context.Context
	project debugfiles.Project
	images  []image
	rec     *recorder
	changed bool
}

// imageFor picks the image covering addr (checking image_size when present),
// choosing the highest base at or below addr.
func (r *rewriter) imageFor(addr uint64) (image, bool) {
	var best image
	found := false
	for _, img := range r.images {
		if addr < img.addr {
			continue
		}
		if img.size > 0 && addr-img.addr >= img.size {
			continue
		}
		if !found || img.addr > best.addr {
			best, found = img, true
		}
	}
	return best, found
}

func needsSymbolication(f *sentryevent.Frame) bool {
	if f.Status() == sentryevent.StatusSymbolicated {
		return false
	}
	return f.Function == "" || f.Function == "<redacted>"
}

func (r *rewriter) frames(frames []*sentryevent.Frame) ([]*sentryevent.Frame, bool) {
	out := make([]*sentryevent.Frame, 0, len(frames))
	changed := false
	for _, f := range frames {
		if f == nil {
			out = append(out, f)
			continue
		}
		addr, ok := f.InstructionAddr.Uint64()
		if !ok || !needsSymbolication(f) {
			out = append(out, f)
			continue
		}
		img, ok := r.imageFor(addr)
		if !ok {
			out = append(out, f)
			continue
		}
		rel := addr - img.addr
		e, status, reason := r.s.get(r.ctx, r.project, img)
		ir := r.rec.status(img.debugID, img.kind, status, reason)
		ir.Frames++
		if e == nil {
			// Only mark missing when the frame had no placeholder function
			// (unsymbolicated Dart/native frames), so iOS system frames with
			// "<redacted>" do not enter Dart's missing-symbol grouping key.
			if f.Function == "" && f.Status() != sentryevent.StatusMissing {
				setData(f, sentryevent.StatusMissing, rel, img.debugID)
				changed = true
			}
			out = append(out, f)
			continue
		}
		e.mu.Lock()
		syms, found := e.sym.LookupRelative(rel)
		isDart := e.sym.IsDart()
		e.mu.Unlock()
		if isDart {
			changed = true
			if !found {
				// No DWARF covers the address: a VM stub. `flutter symbolize`
				// drops these too.
				continue
			}
			ir.Symbolicated++
			// dartsym returns innermost first; Sentry frames are oldest first.
			for i := len(syms) - 1; i >= 0; i-- {
				out = append(out, dartFrame(syms[i], f, rel, img.debugID))
			}
			continue
		}
		if !found || len(syms) == 0 {
			out = append(out, f)
			continue
		}
		changed = true
		ir.Symbolicated++
		for i := len(syms) - 1; i >= 0; i-- {
			out = append(out, nativeFrame(syms[i], f, img.debugID))
		}
	}
	return out, changed
}

func boolp(b bool) *bool { return &b }

func nativeFrame(sf dartsym.Frame, orig *sentryevent.Frame, debugID string) *sentryevent.Frame {
	f := &sentryevent.Frame{}
	f.CopyFrom(orig, "package", "image_addr", "instruction_addr", "symbol_addr", "platform", "in_app")
	if sf.Function != "" {
		f.Function = sf.Function
	}
	if sf.File != "" && sf.File != "<unknown file>" {
		f.Filename = nativeShortPath(sf.File)
		f.AbsPath = sf.File
	}
	if sf.Line > 0 {
		f.Lineno = sf.Line
	}
	if sf.Column > 0 {
		f.Colno = sf.Column
	}
	d := f.EnsureData()
	d.SymbolicatorStatus = sentryevent.StatusSymbolicated
	d.DebugID = debugID
	d.Inlined = sf.Inlined
	return f
}

func nativeShortPath(file string) string {
	for _, marker := range []string{"/ios/", "/macos/", "/android/", "/src/", "/Sources/"} {
		if _, rest, ok := strings.Cut(file, marker); ok && rest != "" {
			return strings.TrimPrefix(marker, "/") + rest
		}
	}
	if i := strings.LastIndexByte(file, '/'); i >= 0 && i+1 < len(file) {
		return file[i+1:]
	}
	return file
}

func dartFrame(sf dartsym.Frame, orig *sentryevent.Frame, rel uint64, debugID string) *sentryevent.Frame {
	f := &sentryevent.Frame{
		Function: sf.Function,
		Filename: shortPath(sf.File),
		AbsPath:  sf.File,
		InApp:    boolp(inApp(sf.File)),
		Platform: "dart",
	}
	f.MarkPresent("function", "filename", "abs_path", "in_app", "platform")
	if sf.Line > 0 {
		f.Lineno = sf.Line
	}
	if sf.Column > 0 {
		f.Colno = sf.Column
	}
	f.CopyFrom(orig, "instruction_addr")
	setData(f, sentryevent.StatusSymbolicated, rel, debugID)
	if sf.Inlined {
		f.Data.Inlined = true
	}
	return f
}

func setData(f *sentryevent.Frame, status string, rel uint64, debugID string) {
	d := f.EnsureData()
	d.SymbolicatorStatus = status
	d.RelativeAddr = fmt.Sprintf("0x%x", rel)
	d.DebugID = debugID
}

// restoreType replaces an obfuscated exception type with its original class
// name when an obfuscation map was uploaded for the snapshot. It opens only
// dart_symbol_map files, so unreferenced DWARF binaries (e.g. a 140 MB
// Flutter.framework.dSYM) are never parsed just to check exception types.
func (r *rewriter) restoreType(exc *sentryevent.Exception) {
	if exc.Type == "" {
		return
	}
	seen := make(map[string]struct{}, len(r.images))
	for _, img := range r.images {
		if _, dup := seen[img.debugID]; dup {
			continue
		}
		seen[img.debugID] = struct{}{}
		types := r.s.typeMapFor(r.ctx, r.project, img.debugID)
		if orig, ok := types[exc.Type]; ok && orig != exc.Type {
			exc.Type = orig
			r.changed = true
			return
		}
	}
}

func cacheKey(p debugfiles.Project, debugID string, kind debugfiles.Kind) string {
	return fmt.Sprintf("%d/%s/%s/%s", p.ID, p.SentryProject, debugID, kind)
}

// get returns the cached symbolizer for img, loading it on a miss, plus the
// image status for Result; nil when no debug file was uploaded, it exceeds
// MaxDWARFBytes, or it cannot be parsed. Concurrent misses for one key load
// once.
func (s *Symbolicator) get(ctx context.Context, p debugfiles.Project, img image) (*entry, string, string) {
	key := cacheKey(p, img.debugID, img.kind)
	if e := s.lookup(ctx, p, img.debugID, img.kind, key); e != nil {
		return e, ImageOK, ""
	}
	type loaded struct {
		e              *entry
		status, reason string
	}
	v, _, _ := s.load.Do(key, func() (any, error) {
		if e := s.lookup(ctx, p, img.debugID, img.kind, key); e != nil {
			return loaded{e, ImageOK, ""}, nil
		}
		e, status, reason := s.loadDWARF(ctx, p, img, key)
		return loaded{e, status, reason}, nil
	})
	l := v.(loaded)
	return l.e, l.status, l.reason
}

func (s *Symbolicator) lookup(ctx context.Context, p debugfiles.Project, debugID string, kind debugfiles.Kind, key string) *entry {
	s.mu.Lock()
	for i, e := range s.entries {
		if e.key == key {
			copy(s.entries[1:i+1], s.entries[:i])
			s.entries[0] = e
			e.used = s.now()
			touch := e.used.Sub(e.touched) >= s.opt.TouchEvery
			if touch {
				e.touched = e.used
			}
			s.stats.Hits++
			s.mu.Unlock()
			if touch {
				s.touch(ctx, p, debugID, kind)
			}
			return e
		}
	}
	s.mu.Unlock()
	return nil
}

func (s *Symbolicator) loadDWARF(ctx context.Context, p debugfiles.Project, img image, key string) (*entry, string, string) {
	f, err := s.src.Open(ctx, p, img.debugID, img.kind)
	if err != nil {
		if errors.Is(err, debugfiles.ErrNotFound) {
			return nil, ImageMissing, ""
		}
		s.log.Warn("open debug file", "project", p.SentryProject, "debug_id", img.debugID, "kind", img.kind, "err", err)
		return nil, ImageSkipped, ReasonOpenError
	}
	defer f.Close()
	if sz, err := f.Seek(0, io.SeekEnd); err == nil {
		if sz > s.opt.MaxDWARFBytes {
			s.log.Debug("skip oversized debug file", "project", p.SentryProject, "debug_id", img.debugID, "kind", img.kind, "bytes", sz)
			return nil, ImageSkipped, ReasonTooLarge
		}
		_, _ = f.Seek(0, io.SeekStart)
	}
	sym, err := dartsym.New(f)
	if err != nil {
		s.log.Warn("parse debug file", "project", p.SentryProject, "debug_id", img.debugID, "kind", img.kind, "err", err)
		return nil, ImageSkipped, ReasonParseError
	}
	e := &entry{key: key, sym: sym}
	s.touch(ctx, p, img.debugID, img.kind)

	s.mu.Lock()
	defer s.mu.Unlock()
	s.stats.Loads++
	if s.closed {
		return e, ImageOK, ""
	}
	e.used = s.now()
	e.touched = e.used
	s.entries = append([]*entry{e}, s.entries...)
	if len(s.entries) > s.opt.CacheSize {
		s.stats.Evictions += len(s.entries) - s.opt.CacheSize
		clear(s.entries[s.opt.CacheSize:])
		s.entries = s.entries[:s.opt.CacheSize]
	}
	s.armSweep()
	return e, ImageOK, ""
}

// armSweep starts the idle timer; s.mu must be held.
func (s *Symbolicator) armSweep() {
	if s.sweep == nil && !s.closed {
		s.sweep = time.AfterFunc(s.opt.CacheIdle, s.evictIdle)
	}
}

// touch records the use for debug file retention; failures only cost an
// earlier purge, so they are logged and ignored.
func (s *Symbolicator) touch(ctx context.Context, p debugfiles.Project, debugID string, kind debugfiles.Kind) {
	t, ok := s.src.(Toucher)
	if !ok {
		return
	}
	if err := t.TouchLastUsed(ctx, p, debugID, kind); err != nil {
		s.log.Warn("touch debug file", "project", p.SentryProject, "debug_id", debugID, "kind", kind, "err", err)
	}
}

func (s *Symbolicator) evictIdle() {
	var closedPG []*pgEntry
	s.mu.Lock()
	cutoff := s.now().Add(-s.opt.CacheIdle)
	kept := s.entries[:0]
	for _, e := range s.entries {
		if e.used.After(cutoff) {
			kept = append(kept, e)
		} else {
			s.stats.Evictions++
		}
	}
	clear(s.entries[len(kept):])
	s.entries = kept

	keptPG := s.pgEntries[:0]
	for _, e := range s.pgEntries {
		if e.used.After(cutoff) {
			keptPG = append(keptPG, e)
		} else {
			closedPG = append(closedPG, e)
			s.stats.Evictions++
		}
	}
	clear(s.pgEntries[len(keptPG):])
	s.pgEntries = keptPG

	for k, tm := range s.typeMaps {
		if !tm.used.After(cutoff) {
			delete(s.typeMaps, k)
		}
	}

	if s.sweep != nil {
		if len(s.entries) > 0 || len(s.pgEntries) > 0 || len(s.typeMaps) > 0 {
			s.sweep.Reset(s.opt.CacheIdle)
		} else {
			s.sweep = nil
		}
	}
	s.mu.Unlock()

	for _, e := range closedPG {
		e.evict()
	}
}

// typeMapFor loads the optional obfuscation map for debugID without loading
// its DWARF binary. A miss is cached for MapRecheck so a map uploaded later
// is picked up automatically.
func (s *Symbolicator) typeMapFor(ctx context.Context, p debugfiles.Project, debugID string) map[string]string {
	key := cacheKey(p, debugID, debugfiles.KindDartSymbolMap)
	now := s.now()
	s.mu.Lock()
	if tm, ok := s.typeMaps[key]; ok {
		if tm.types != nil || now.Sub(tm.at) < s.opt.MapRecheck {
			tm.used = now
			types := tm.types
			s.stats.Hits++
			s.mu.Unlock()
			return types
		}
	}
	s.mu.Unlock()

	v, _, _ := s.load.Do(key, func() (any, error) {
		var types map[string]string
		f, err := s.src.Open(ctx, p, debugID, debugfiles.KindDartSymbolMap)
		if err == nil {
			defer f.Close()
			parsed, perr := parseObfuscationMap(f, s.opt.MaxMapBytes)
			if perr != nil {
				s.log.Warn("parse dart symbol map", "project", p.SentryProject, "debug_id", debugID, "err", perr)
			} else {
				types = parsed
				s.touch(ctx, p, debugID, debugfiles.KindDartSymbolMap)
			}
		} else if !errors.Is(err, debugfiles.ErrNotFound) {
			s.log.Warn("open dart symbol map", "project", p.SentryProject, "debug_id", debugID, "err", err)
		}
		s.mu.Lock()
		if types != nil {
			s.stats.Loads++
		}
		if !s.closed {
			if s.typeMaps == nil {
				s.typeMaps = map[string]*typeEntry{}
			}
			s.typeMaps[key] = &typeEntry{types: types, at: now, used: now}
			s.armSweep()
		}
		s.mu.Unlock()
		return types, nil
	})
	types, _ := v.(map[string]string)
	return types
}

// parseObfuscationMap reads the JSON written by
// --extra-gen-snapshot-options=--save-obfuscation-map: a flat list of
// [original, obfuscated, original, obfuscated, ...]. sentry_dart_plugin may
// prepend a marker pair carrying the debug id; unknown pairs are harmless.
func parseObfuscationMap(r io.Reader, limit int64) (map[string]string, error) {
	var flat []string
	if err := json.NewDecoder(&limitReader{r: r, n: limit}).Decode(&flat); err != nil {
		return nil, err
	}
	types := make(map[string]string, len(flat)/2)
	for i := 0; i+1 < len(flat); i += 2 {
		types[flat[i+1]] = flat[i]
	}
	return types, nil
}

type limitReader struct {
	r io.Reader
	n int64
}

func (l *limitReader) Read(p []byte) (int, error) {
	if l.n <= 0 {
		return 0, errors.New("obfuscation map too large")
	}
	if int64(len(p)) > l.n {
		p = p[:l.n]
	}
	n, err := l.r.Read(p)
	l.n -= int64(n)
	return n, err
}

// inApp tells app code from SDK, engine and package code. DWARF file names are
// build-machine paths: the Dart SDK is "third_party/dart/sdk/...", dart:ui is
// "lib/ui/...", the Flutter framework lives in <flutter>/packages/flutter*/,
// and pub dependencies in a .pub-cache.
func inApp(file string) bool {
	switch {
	case file == "",
		strings.HasPrefix(file, "third_party/"),
		strings.HasPrefix(file, "lib/ui/"),
		strings.HasPrefix(file, "dart:"),
		strings.HasPrefix(file, "org-dartlang-sdk:"),
		strings.Contains(file, "/.pub-cache/"),
		strings.Contains(file, "/packages/flutter/lib/"),
		strings.Contains(file, "/packages/flutter_"),
		strings.Contains(file, "/bin/cache/pkg/"):
		return false
	}
	return true
}

// shortPath turns a build-machine path into something readable and stable:
// pub packages and the framework become package: URIs, the Dart SDK becomes
// dart:<lib>/..., app code keeps the part from its lib/ directory.
func shortPath(file string) string {
	if _, rest, ok := strings.Cut(file, "/.pub-cache/hosted/"); ok {
		// pub.dev/<name>-<version>/lib/<path>
		if _, rest, ok = strings.Cut(rest, "/"); ok {
			if pkg, path, ok := strings.Cut(rest, "/lib/"); ok {
				if i := strings.LastIndexByte(pkg, '-'); i > 0 {
					pkg = pkg[:i]
				}
				return "package:" + pkg + "/" + path
			}
		}
	}
	if _, rest, ok := strings.Cut(file, "/packages/flutter/lib/"); ok {
		return "package:flutter/" + rest
	}
	if rest, ok := strings.CutPrefix(file, "third_party/dart/sdk/lib/"); ok {
		rest = strings.TrimPrefix(rest, "_internal/vm/lib/")
		return "dart:" + rest
	}
	if i := strings.LastIndex(file, "/lib/"); i >= 0 && strings.HasPrefix(file, "/") {
		return file[i+1:]
	}
	return file
}
