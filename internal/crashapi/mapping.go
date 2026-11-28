package crashapi

import (
	"bytes"
	"encoding/json"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/xcc3641/hachi/internal/debugfiles"
	"github.com/xcc3641/hachi/internal/grouping"
	"github.com/xcc3641/hachi/internal/pipeline/crash"
	"github.com/xcc3641/hachi/internal/sentryevent"
	"github.com/xcc3641/hachi/internal/symbolicate"
	"github.com/xcc3641/hachi/pkg/api"
)

// MapEvent builds the payload part of a CrashEvent from a (symbolicated)
// Sentry event: exception chain, threads, breadcrumbs, tags, contexts, extra,
// user without IP, sdk, release / dist / environment, title / culprit and
// the symbolication summary. res is the read-time Process result (nil when
// it did not run); images it could not use mark their frames failed.
// Row-level fields (ids, ts, project, attachments) are the caller's.
func MapEvent(ev *sentryevent.Event, res *symbolicate.Result) api.CrashEvent {
	failed := map[string]bool{}
	if res != nil {
		for _, im := range res.Images {
			if im.Status == symbolicate.ImageSkipped {
				failed[normID(im.DebugID)] = true
			}
		}
	}
	out := api.CrashEvent{
		Level:       api.Level(crash.NormalizeLevel(ev.Level)),
		Platform:    ev.Platform,
		Message:     ev.MessageText(),
		Release:     ev.Release,
		Dist:        ev.Dist,
		Environment: ev.Environment,
		Tags:        ev.TagMap(),
		Fingerprint: ev.Fingerprint,
	}
	if raw, err := ev.Encode(); err == nil {
		if in, err := grouping.ParseSentryEvent(raw); err == nil {
			r := grouping.Compute(in)
			out.Title, out.Culprit = r.Title, r.Culprit
		}
	}
	st := &symStats{failed: failed, missing: map[string]bool{}}
	for _, ex := range ev.Exceptions() {
		if ex == nil {
			continue
		}
		e := api.Exception{Type: ex.Type, Value: ex.Value, Module: ex.Module, ThreadID: looseText(ex.ThreadID)}
		if m := ex.Mechanism; m != nil {
			e.Mechanism = &api.Mechanism{Type: m.Type, Handled: m.Handled}
		}
		e.Stacktrace = st.stack(ex.Stacktrace)
		out.Exceptions = append(out.Exceptions, e)
	}
	for _, th := range ev.ThreadValues() {
		if th == nil {
			continue
		}
		out.Threads = append(out.Threads, api.Thread{
			ID: looseText(th.ID), Name: th.Name, Crashed: isTrue(th.Crashed), Current: isTrue(th.Current),
			Stacktrace: st.stack(th.Stacktrace),
		})
	}
	if ev.Stacktrace != nil && len(ev.Stacktrace.Frames) > 0 { // legacy top-level stack trace
		out.Threads = append(out.Threads, api.Thread{ID: "stacktrace", Current: true, Stacktrace: st.stack(ev.Stacktrace)})
	}
	if ev.Breadcrumbs != nil {
		for _, b := range ev.Breadcrumbs.Values {
			if b == nil {
				continue
			}
			bc := api.Breadcrumb{TS: rawTimeMs(b.Timestamp), Type: b.Type, Category: b.Category, Message: b.Message, Data: rawObject(b.Data)}
			if b.Level != "" {
				bc.Level = api.Level(crash.NormalizeLevel(b.Level))
			}
			out.Breadcrumbs = append(out.Breadcrumbs, bc)
		}
	}
	if ev.Contexts != nil {
		for _, name := range ev.Contexts.Names() {
			if raw, ok := ev.Contexts.Get(name); ok {
				if out.Contexts == nil {
					out.Contexts = map[string]json.RawMessage{}
				}
				out.Contexts[name] = raw
			}
		}
	}
	out.Extra = rawObject(ev.Extra)
	if u := ev.User; u != nil { // ip_address never leaves
		cu := api.CrashUser{ID: u.UserID(), Username: u.Username, Email: u.Email, Data: rawObject(u.Data)}
		if cu.ID != "" || cu.Username != "" || cu.Email != "" || cu.Data != nil {
			out.User = &cu
		}
	}
	if s := ev.SDK; s != nil {
		info := api.SDKInfo{Name: s.Name, Version: s.Version}
		for _, p := range s.Packages {
			if p != nil {
				info.Packages = append(info.Packages, api.SDKPackage{Name: p.Name, Version: p.Version})
			}
		}
		out.SDK = &info
	}
	out.Symbolication = st.event()
	for id := range st.missing {
		out.MissingDebugIDs = append(out.MissingDebugIDs, id)
	}
	sort.Strings(out.MissingDebugIDs)
	return out
}

type symStats struct {
	failed            map[string]bool // debug ids whose file is present but unusable
	missing           map[string]bool
	ok, miss, failCnt int
}

func (s *symStats) stack(in *sentryevent.Stacktrace) *api.Stacktrace {
	if in == nil {
		return nil
	}
	out := &api.Stacktrace{Frames: make([]api.Frame, 0, len(in.Frames))}
	for _, f := range in.Frames {
		if f != nil {
			out.Frames = append(out.Frames, s.frame(f))
		}
	}
	return out
}

func (s *symStats) frame(f *sentryevent.Frame) api.Frame {
	fr := api.Frame{
		Function: f.Function, Module: f.Module, Package: f.Package, Filename: f.Filename, AbsPath: f.AbsPath,
		Colno: f.Colno, InApp: isTrue(f.InApp), Platform: f.Platform, RawFunction: f.RawFunction,
		InstructionAddr: addrText(f.InstructionAddr), SymbolAddr: addrText(f.SymbolAddr), ImageAddr: addrText(f.ImageAddr),
	}
	if n, ok := f.Line(); ok {
		fr.Lineno = n
	}
	id := ""
	if f.Data != nil {
		id = normID(f.Data.DebugID)
	}
	switch f.Status() {
	case sentryevent.StatusSymbolicated:
		fr.Symbolication = api.SymOK
		s.ok++
	case sentryevent.StatusMissing:
		if s.failed[id] {
			fr.Symbolication = api.SymFailed
			s.failCnt++
		} else {
			fr.Symbolication = api.SymMissing
			s.miss++
			if id != "" {
				s.missing[id] = true
			}
		}
	}
	return fr
}

// event is the event-level status: all symbolicated, all missing, all
// failed, a mix (partial), or nothing to do (skipped).
func (s *symStats) event() api.SymbolicationStatus {
	switch {
	case s.ok+s.miss+s.failCnt == 0:
		return api.SymSkipped
	case s.miss+s.failCnt == 0:
		return api.SymOK
	case s.ok == 0 && s.failCnt == 0:
		return api.SymMissing
	case s.ok == 0 && s.miss == 0:
		return api.SymFailed
	}
	return api.SymPartial
}

func normID(id string) string {
	if n, err := debugfiles.NormalizeDebugID(id); err == nil {
		return n
	}
	return strings.ToLower(strings.TrimSpace(id))
}

func isTrue(b *bool) bool { return b != nil && *b }

// looseText renders a raw JSON scalar as text ("" for absent / null).
func looseText(raw json.RawMessage) string {
	t := bytes.TrimSpace(raw)
	if len(t) == 0 || string(t) == "null" {
		return ""
	}
	var s string
	if json.Unmarshal(t, &s) == nil {
		return s
	}
	return string(t)
}

func addrText(a sentryevent.Addr) string { return looseText(json.RawMessage(a)) }

// rawObject returns the members of a JSON object (nil when not an object or empty).
func rawObject(raw json.RawMessage) map[string]json.RawMessage {
	t := bytes.TrimSpace(raw)
	if len(t) == 0 || t[0] != '{' {
		return nil
	}
	var m map[string]json.RawMessage
	if json.Unmarshal(t, &m) != nil || len(m) == 0 {
		return nil
	}
	return m
}

// rawTimeMs parses an RFC 3339 string or Unix seconds (possibly fractional).
func rawTimeMs(raw json.RawMessage) int64 {
	t := bytes.TrimSpace(raw)
	if len(t) == 0 {
		return 0
	}
	if t[0] == '"' {
		var s string
		if json.Unmarshal(t, &s) != nil {
			return 0
		}
		for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05.999999999"} {
			if ts, err := time.Parse(layout, s); err == nil {
				return ts.UnixMilli()
			}
		}
		return 0
	}
	f, err := strconv.ParseFloat(string(t), 64)
	if err != nil {
		return 0
	}
	return int64(f * 1000)
}
