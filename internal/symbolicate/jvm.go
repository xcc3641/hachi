// Ported from crashlite internal/native/jvm.go @7ce0ebf (author: Hugo).

package symbolicate

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/xcc3641/hachi/internal/debugfiles"
	"github.com/xcc3641/hachi/internal/sentryevent"
)

// pgEntry is a cached ProGuard index. It is reference counted so an
// eviction never closes a mapping another goroutine is reading; the index
// closes when it is both evicted and released.
type pgEntry struct {
	key     string
	used    time.Time // guarded by Symbolicator.mu
	touched time.Time // guarded by Symbolicator.mu
	index   *proguardIndex

	mu      sync.Mutex
	refs    int
	evicted bool
}

func (e *pgEntry) acquire() { e.mu.Lock(); e.refs++; e.mu.Unlock() }

func (e *pgEntry) release() {
	e.mu.Lock()
	e.refs--
	closeNow := e.evicted && e.refs == 0
	e.mu.Unlock()
	if closeNow {
		e.index.Close()
	}
}

func (e *pgEntry) evict() {
	e.mu.Lock()
	e.evicted = true
	closeNow := e.refs == 0
	e.mu.Unlock()
	if closeNow {
		e.index.Close()
	}
}

// proguardImageIDs extracts normalized, deduplicated UUIDs for all
// debug_meta.images entries with type == "proguard".
func proguardImageIDs(ev *sentryevent.Event) []string {
	var out []string
	seen := make(map[string]struct{})
	for _, img := range ev.Images() {
		if img == nil || img.Type != "proguard" {
			continue
		}
		rawID := img.UUID
		if rawID == "" {
			rawID = img.DebugID
		}
		id, err := debugfiles.NormalizeDebugID(rawID)
		if err != nil {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	return out
}

type loadedProguardMapper struct {
	uuid  string
	entry *pgEntry
	ir    *ImageResult
}

// rewriteJVM deobfuscates Java/Kotlin exceptions and stack traces in ev using
// ProGuard/R8 mappings stored under debugfiles.KindProguard.
func (s *Symbolicator) rewriteJVM(ctx context.Context, p debugfiles.Project, ev *sentryevent.Event, pgIDs []string, rec *recorder) bool {
	eventPlatform := ev.Platform
	appPkg := extractAppPackage(ev)

	var mappers []loadedProguardMapper
	var missingID string
	for _, id := range pgIDs {
		e, status, reason := s.getProguard(ctx, p, id)
		ir := rec.status(id, debugfiles.KindProguard, status, reason)
		if e != nil {
			defer e.release()
			mappers = append(mappers, loadedProguardMapper{uuid: id, entry: e, ir: ir})
		} else if missingID == "" {
			missingID = id
		}
	}
	// Frames counted against the first image when no mapping is loaded.
	var missingIR *ImageResult
	if len(mappers) == 0 {
		missingIR = rec.get(pgIDs[0], debugfiles.KindProguard)
	}

	changed := false
	lookupClass := func(cls string) (string, bool) {
		for _, m := range mappers {
			if orig, ok := m.entry.index.RemapClass(cls); ok {
				return orig, true
			}
		}
		return "", false
	}

	// Remap the exception type first so rewriteFrame conditions see the
	// deobfuscated exception descriptor.
	for _, exc := range ev.Exceptions() {
		if exc == nil {
			continue
		}
		excDesc := ""
		if len(mappers) > 0 {
			if mappedFull, didMap := remapJVMException(exc, lookupClass); didMap {
				changed = true
				excDesc = classNameToDescriptor(mappedFull)
			} else if full := fullExceptionClass(exc); full != "" {
				excDesc = classNameToDescriptor(full)
			}
		}
		st := exc.Stacktrace
		if st == nil || len(st.Frames) == 0 {
			continue
		}
		if out, did := rewriteJVMFrames(st.Frames, eventPlatform, appPkg, excDesc, mappers, missingID, missingIR); did {
			st.Frames = out
			changed = true
		}
	}

	// Threads and the optional top-level stack trace.
	sts := make([]*sentryevent.Stacktrace, 0, len(ev.ThreadValues())+1)
	for _, th := range ev.ThreadValues() {
		if th != nil {
			sts = append(sts, th.Stacktrace)
		}
	}
	sts = append(sts, ev.Stacktrace)
	for _, st := range sts {
		if st == nil || len(st.Frames) == 0 {
			continue
		}
		if out, did := rewriteJVMFrames(st.Frames, eventPlatform, appPkg, "", mappers, missingID, missingIR); did {
			st.Frames = out
			changed = true
		}
	}
	return changed
}

func fullExceptionClass(exc *sentryevent.Exception) string {
	if exc.Type == "" {
		return ""
	}
	if exc.Module != "" && !strings.Contains(exc.Type, ".") {
		return exc.Module + "." + exc.Type
	}
	return exc.Type
}

func remapJVMException(exc *sentryevent.Exception, lookup func(string) (string, bool)) (string, bool) {
	full := fullExceptionClass(exc)
	if full == "" {
		return "", false
	}
	orig, ok := lookup(full)
	if !ok || orig == full {
		return full, false
	}
	if dot := strings.LastIndexByte(orig, '.'); dot >= 0 {
		exc.Module = orig[:dot]
		exc.Type = orig[dot+1:]
	} else {
		exc.DropModule()
		exc.Type = orig
	}
	return orig, true
}

func isJVMFrame(f *sentryevent.Frame, eventPlatform string) bool {
	if f == nil {
		return false
	}
	if _, hasAddr := f.InstructionAddr.Uint64(); hasAddr {
		return false
	}
	if f.Module == "" || f.Function == "" {
		return false
	}
	fp := f.Platform
	if fp == "" {
		fp = eventPlatform
	}
	return fp == "java"
}

func rewriteJVMFrames(
	frames []*sentryevent.Frame,
	eventPlatform string,
	appPkg string,
	excDescriptor string,
	mappers []loadedProguardMapper,
	missingID string,
	missingIR *ImageResult,
) ([]*sentryevent.Frame, bool) {
	if len(mappers) == 0 {
		// Mapping not uploaded yet: mark eligible frames as missing so a later
		// read path can symbolicate once the mapping arrives, without
		// rewriting repeatedly while still missing.
		changed := false
		for _, f := range frames {
			if !isJVMFrame(f, eventPlatform) {
				continue
			}
			st := f.Status()
			if st == sentryevent.StatusSymbolicated || st == sentryevent.StatusMissing {
				continue
			}
			missingIR.Frames++
			setJVMData(f, sentryevent.StatusMissing, missingID, false)
			changed = true
		}
		return frames, changed
	}

	// Sentry frames are caller-first (oldest first). ProGuard/R8 outline and
	// rewriteFrame semantics walk callee-first (innermost first), then reverse.
	carriedOutline := make([]int, len(mappers))
	nextCanRewrite := excDescriptor != ""
	revOut := make([]*sentryevent.Frame, 0, len(frames))
	changed := false

	for i := len(frames) - 1; i >= 0; i-- {
		f := frames[i]
		if !isJVMFrame(f, eventPlatform) || f.Status() == sentryevent.StatusSymbolicated {
			revOut = append(revOut, f)
			nextCanRewrite = false
			continue
		}

		obfClass := f.Module
		obfMethod := f.Function
		line, hasLine := f.Line()
		origFilename := f.Filename
		if origFilename == "" {
			origFilename = f.AbsPath
		}

		var (
			remapped   []pgFrame
			matched    *loadedProguardMapper
			skipped    bool
			didOutline bool
		)
		for mi := range mappers {
			m := &mappers[mi]
			res, outcome := m.entry.index.RemapFrame(
				obfClass, obfMethod,
				line, hasLine,
				origFilename,
				excDescriptor,
				nextCanRewrite,
				&carriedOutline[mi],
			)
			switch outcome {
			case pgOutcomeOutline:
				didOutline = true
				skipped = true
			case pgOutcomeRewriteCleared:
				skipped = true
				nextCanRewrite = false
			case pgOutcomeFrames:
				remapped = res
				matched = m
			case pgOutcomeNoMatch:
				continue
			}
			if matched == nil {
				matched = m
			}
			break
		}
		if matched != nil {
			matched.ir.Frames++
		}

		if didOutline {
			// Outline frames are removed while preserving rewrite eligibility
			// for the immediately enclosing callsite frame.
			changed = true
			continue
		}
		nextCanRewrite = false
		if skipped {
			changed = true
			continue
		}

		if len(remapped) == 0 {
			// Frame was not in any mapping (e.g. an un-obfuscated Android SDK
			// frame such as android.os.Handler); keep as is, clearing any stale
			// missing marker now that the mapping is loaded.
			if f.Status() == sentryevent.StatusMissing && f.Data != nil {
				f.Data.Drop("symbolicator_status")
				f.Data.Drop("debug_id")
				if f.Data.Empty() {
					f.DropData()
				}
				changed = true
			}
			revOut = append(revOut, f)
			continue
		}

		// Drop compiler-synthesized frames (e.g. R8 synthetic bridge methods)
		// when line numbers are present, matching R8 Retrace / Symbolicator.
		if hasLine && line > 0 {
			kept := remapped[:0]
			for _, pf := range remapped {
				if !pf.Synthesized {
					kept = append(kept, pf)
				}
			}
			remapped = kept
			if len(remapped) == 0 {
				changed = true
				continue
			}
			for j := range remapped {
				remapped[j].Inlined = len(remapped) > 1 && j < len(remapped)-1
			}
		}

		changed = true
		matched.ir.Symbolicated++
		for _, pf := range remapped {
			revOut = append(revOut, buildJVMFrame(f, pf, matched.uuid, appPkg))
		}
	}

	if !changed {
		return frames, false
	}

	// Reverse back to Sentry's caller-first order.
	for i, j := 0, len(revOut)-1; i < j; i, j = i+1, j-1 {
		revOut[i], revOut[j] = revOut[j], revOut[i]
	}
	return revOut, true
}

func buildJVMFrame(orig *sentryevent.Frame, mapped pgFrame, debugID, appPkg string) *sentryevent.Frame {
	f := orig.Clone()
	f.Module = mapped.Class
	f.Function = mapped.Method
	if mapped.File != "" {
		f.Filename = mapped.File
		f.AbsPath = mapped.File
	}
	if mapped.HasLine && mapped.Line > 0 {
		f.Lineno = mapped.Line
	}
	f.InApp = boolp(jvmInApp(mapped.Class, appPkg))
	setJVMData(f, sentryevent.StatusSymbolicated, debugID, mapped.Inlined)
	return f
}

func setJVMData(f *sentryevent.Frame, status, debugID string, inlined bool) {
	d := f.EnsureData()
	d.SymbolicatorStatus = status
	if debugID != "" {
		d.DebugID = debugID
	}
	if inlined {
		d.Inlined = true
	} else {
		d.Drop("inlined")
	}
}

// extractAppPackage determines the Android application package prefix from
// contexts.app.app_identifier or release ("<package>@<version>").
func extractAppPackage(ev *sentryevent.Event) string {
	if ev.Contexts != nil {
		if id := strings.TrimSpace(ev.Contexts.App().AppIdentifier); id != "" {
			return id
		}
	}
	if rel := strings.TrimSpace(ev.Release); rel != "" {
		if pkg, _, ok := strings.Cut(rel, "@"); ok && pkg != "" {
			return pkg
		}
	}
	return ""
}

// jvmInApp classifies a deobfuscated JVM class name as app code vs system,
// SDK, or framework code.
func jvmInApp(className, appPkg string) bool {
	if className == "" {
		return false
	}
	if appPkg != "" && (className == appPkg || strings.HasPrefix(className, appPkg+".")) {
		return true
	}
	for _, prefix := range jvmSystemPrefixes {
		if strings.HasPrefix(className, prefix) {
			return false
		}
	}
	return true
}

var jvmSystemPrefixes = []string{
	"java.",
	"javax.",
	"jdk.",
	"sun.",
	"com.sun.",
	"android.",
	"androidx.",
	"com.android.",
	"dalvik.",
	"libcore.",
	"kotlin.",
	"kotlinx.",
	"io.flutter.",
	"io.sentry.",
	"com.google.android.",
	"com.google.firebase.",
	"com.google.gson.",
	"com.google.protobuf.",
	"com.google.common.",
	"okhttp3.",
	"okio.",
	"retrofit2.",
	"org.apache.",
	"org.chromium.",
	"org.jetbrains.",
	"org.json.",
}

// getProguard returns the cached ProGuard entry for debugID (acquired: the
// caller releases it), loading it on a miss, plus the image status.
func (s *Symbolicator) getProguard(ctx context.Context, p debugfiles.Project, debugID string) (*pgEntry, string, string) {
	key := cacheKey(p, debugID, debugfiles.KindProguard)
	if e := s.lookupProguard(ctx, p, debugID, key); e != nil {
		return e, ImageOK, ""
	}
	type loaded struct {
		status, reason string
	}
	v, _, _ := s.load.Do(key, func() (any, error) {
		if e := s.lookupProguard(ctx, p, debugID, key); e != nil {
			e.release()
			return loaded{ImageOK, ""}, nil
		}
		status, reason := s.loadProguard(ctx, p, debugID, key)
		return loaded{status, reason}, nil
	})
	l := v.(loaded)
	if l.status != ImageOK {
		return nil, l.status, l.reason
	}
	if e := s.lookupProguard(ctx, p, debugID, key); e != nil {
		return e, ImageOK, ""
	}
	// Loaded but evicted (or the symbolicator closed) before we got to it:
	// load a private copy.
	f, err := s.src.Open(ctx, p, debugID, debugfiles.KindProguard)
	if err != nil {
		return nil, ImageMissing, ""
	}
	idx, err := newProguardIndex(f)
	if err != nil {
		_ = f.Close()
		return nil, ImageSkipped, ReasonParseError
	}
	e := &pgEntry{key: key, index: idx, refs: 1, evicted: true}
	return e, ImageOK, ""
}

// lookupProguard returns an acquired cached entry or nil.
func (s *Symbolicator) lookupProguard(ctx context.Context, p debugfiles.Project, debugID, key string) *pgEntry {
	s.mu.Lock()
	for i, e := range s.pgEntries {
		if e.key == key {
			copy(s.pgEntries[1:i+1], s.pgEntries[:i])
			s.pgEntries[0] = e
			e.used = s.now()
			touch := e.used.Sub(e.touched) >= s.opt.TouchEvery
			if touch {
				e.touched = e.used
			}
			e.acquire()
			s.stats.Hits++
			s.mu.Unlock()
			if touch {
				s.touch(ctx, p, debugID, debugfiles.KindProguard)
			}
			return e
		}
	}
	s.mu.Unlock()
	return nil
}

func (s *Symbolicator) loadProguard(ctx context.Context, p debugfiles.Project, debugID, key string) (string, string) {
	f, err := s.src.Open(ctx, p, debugID, debugfiles.KindProguard)
	if err != nil {
		if errors.Is(err, debugfiles.ErrNotFound) {
			return ImageMissing, ""
		}
		s.log.Warn("open proguard mapping", "project", p.SentryProject, "debug_id", debugID, "err", err)
		return ImageSkipped, ReasonOpenError
	}
	idx, err := newProguardIndex(f)
	if err != nil {
		_ = f.Close()
		s.log.Warn("parse proguard mapping", "project", p.SentryProject, "debug_id", debugID, "err", err)
		return ImageSkipped, ReasonParseError
	}
	s.touch(ctx, p, debugID, debugfiles.KindProguard)

	var evicted []*pgEntry
	s.mu.Lock()
	s.stats.Loads++
	now := s.now()
	e := &pgEntry{key: key, used: now, touched: now, index: idx}
	if s.closed {
		s.mu.Unlock()
		e.evict()
		return ImageOK, "" // the caller loads a private copy
	}
	s.pgEntries = append([]*pgEntry{e}, s.pgEntries...)
	if len(s.pgEntries) > s.opt.CacheSize {
		evicted = append(evicted, s.pgEntries[s.opt.CacheSize:]...)
		s.stats.Evictions += len(evicted)
		clear(s.pgEntries[s.opt.CacheSize:])
		s.pgEntries = s.pgEntries[:s.opt.CacheSize]
	}
	s.armSweep()
	s.mu.Unlock()

	for _, old := range evicted {
		old.evict()
	}
	return ImageOK, ""
}
