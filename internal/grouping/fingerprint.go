package grouping

import (
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"strings"
)

// hashDomain is prefixed to every hash so hachi fingerprints can never
// collide with crashlite's (both are 64 hex) and a future algorithm change
// can bump it.
const hashDomain = "hachi-grouping/1"

// Compute returns the fingerprint, title and culprit of an event.
func Compute(in Input) Result {
	def, variant, defUnsym := defaultComponents(in)
	comps, unsym := def, defUnsym
	if fp := customFingerprint(in.Fingerprint); fp != nil {
		variant = VariantCustom
		comps = []string{"custom"}
		unsym = false
		for _, part := range fp {
			if isDefaultPlaceholder(part) {
				comps = append(comps, def...)
				unsym = defUnsym
				continue
			}
			comps = append(comps, "value:"+expandPlaceholder(part, in))
		}
	}
	r := Result{
		Fingerprint:    hashComponents(comps),
		Variant:        variant,
		Components:     comps,
		Unsymbolicated: unsym,
	}
	r.Title, r.Culprit, r.Metadata = describe(in)
	return r
}

func hashComponents(comps []string) string {
	h := sha256.New()
	h.Write([]byte(hashDomain))
	for _, c := range comps {
		// Length-prefixed so ["ab","c"] and ["a","bc"] differ.
		h.Write([]byte{0})
		h.Write([]byte(strconv.Itoa(len(c))))
		h.Write([]byte{':'})
		h.Write([]byte(c))
	}
	return hex.EncodeToString(h.Sum(nil))
}

// defaultComponents is Sentry's default grouping order: stack trace, then
// exception type + value, then message, then a fallback.
func defaultComponents(in Input) (comps []string, v Variant, unsym bool) {
	if len(in.Exceptions) > 0 {
		if c, u, ok := exceptionComponents(in.Exceptions); ok {
			return c, VariantStacktrace, u
		}
		if c := typeValueComponents(in.Exceptions); len(c) > 0 {
			return c, VariantException, false
		}
	}
	if m := messageKey(in.Message); m != "" {
		// The stack attached to a message (attachStacktrace) is where the
		// message was captured, not a crash: it does not contribute.
		return []string{"message:" + m}, VariantMessage, false
	}
	if t := groupingThread(in.Threads); t != nil {
		frames, u := stackComponents(t.Frames, anyInApp(t.Frames))
		if len(frames) > 0 {
			return append([]string{"thread"}, frames...), VariantStacktrace, u
		}
	}
	comps = []string{"fallback"}
	for _, kv := range [][2]string{{"transaction", in.Transaction}, {"logger", in.Logger}, {"level", in.Level}} {
		if s := strings.TrimSpace(kv[1]); s != "" {
			comps = append(comps, kv[0]+":"+s)
		}
	}
	return comps, VariantFallback, false
}

// exceptionComponents: for every exception of the chain its type and its
// contributing frames; an exception without frames contributes type + value.
// In-app frames only when the event has any, all frames otherwise. ok is
// false when no exception has a contributing frame.
func exceptionComponents(excs []Exception) (comps []string, unsym, ok bool) {
	inApp := false
	for _, e := range excs {
		if anyInApp(e.Frames) {
			inApp = true
			break
		}
	}
	for _, e := range excs {
		frames, u := stackComponents(e.Frames, inApp)
		unsym = unsym || u
		if t := exceptionType(e); t != "" {
			comps = append(comps, "type:"+t)
		}
		v := strings.TrimSpace(e.Value)
		if len(frames) > 0 {
			ok = true
			comps = append(comps, frames...)
			// Only system frames, all symbolicated: framework code that many
			// different bugs pass through. Sentry's app variant would use
			// type + value here and its system variant the frames; requiring
			// both is never coarser than either. Image + offset frames pin
			// an exact code location and do not need the value.
			if !inApp && !u && v != "" {
				comps = append(comps, "value:"+v)
			}
		} else if v != "" {
			comps = append(comps, "value:"+v)
		}
	}
	return comps, unsym, ok
}

func typeValueComponents(excs []Exception) []string {
	var comps []string
	for _, e := range excs {
		if t := exceptionType(e); t != "" {
			comps = append(comps, "type:"+t)
		}
		if v := strings.TrimSpace(e.Value); v != "" {
			comps = append(comps, "value:"+v)
		}
	}
	return comps
}

func exceptionType(e Exception) string {
	if e.TypeObfuscated {
		return ""
	}
	return strings.TrimSpace(e.Type)
}

func anyInApp(frames []Frame) bool {
	for _, f := range frames {
		if f.InApp {
			return true
		}
	}
	return false
}

// stackComponents normalizes the frames that count: in-app ones when inApp,
// all of them otherwise; runtime trampolines dropped (when not in-app),
// frames with no stable identity dropped, direct recursion collapsed.
func stackComponents(frames []Frame, inApp bool) (comps []string, unsym bool) {
	for _, f := range frames {
		if inApp && !f.InApp {
			continue
		}
		if !f.InApp && IsNoiseFrame(NormalizeFunction(f.Function)) {
			continue
		}
		c, addr := frameComponent(f)
		if c == "" {
			continue
		}
		if n := len(comps); n > 0 && comps[n-1] == c {
			continue // recursion
		}
		unsym = unsym || addr
		comps = append(comps, c)
	}
	return comps, unsym
}

// groupingThread: the crashed thread, else the only / current one.
func groupingThread(ts []Thread) *Thread {
	for i := range ts {
		if ts[i].Crashed {
			return &ts[i]
		}
	}
	if len(ts) == 1 {
		return &ts[0]
	}
	for i := range ts {
		if ts[i].Current {
			return &ts[i]
		}
	}
	return nil
}

// messageKey prefers the parameterized template over the rendered text, so
// "user 1 failed" and "user 2 failed" logged as "user %s failed" group. An
// OS diagnostic (diagnosticMessage) groups on its stable part only.
func messageKey(m Message) string {
	k := strings.TrimSpace(m.Template)
	if k == "" {
		k = strings.TrimSpace(m.Formatted)
	}
	if d, _, ok := diagnosticMessage(k); ok {
		return d
	}
	return k
}

// customFingerprint returns the SDK fingerprint when it is set; an empty
// array (or only blanks) means "use the default".
func customFingerprint(fp []string) []string {
	var out []string
	for _, s := range fp {
		if strings.TrimSpace(s) != "" {
			out = append(out, s)
		}
	}
	return out
}

func placeholderName(s string) (string, bool) {
	s = strings.TrimSpace(s)
	if !strings.HasPrefix(s, "{{") || !strings.HasSuffix(s, "}}") {
		return "", false
	}
	return strings.TrimSpace(s[2 : len(s)-2]), true
}

func isDefaultPlaceholder(s string) bool {
	n, ok := placeholderName(s)
	return ok && n == "default"
}

// expandPlaceholder resolves the fingerprint variables of Sentry's
// fingerprint rules; anything else stays literal.
func expandPlaceholder(s string, in Input) string {
	name, ok := placeholderName(s)
	if !ok {
		return s
	}
	main := mainException(in)
	frame := culpritFrame(in)
	switch name {
	case "type", "error.type":
		if main != nil {
			return main.Type
		}
	case "value", "error.value":
		if main != nil {
			return main.Value
		}
	case "message":
		if m := messageKey(in.Message); m != "" {
			return m
		}
		if main != nil {
			return main.Value
		}
	case "transaction":
		return in.Transaction
	case "logger":
		return in.Logger
	case "level":
		return in.Level
	case "function", "stack.function":
		if frame != nil {
			return NormalizeFunction(frame.Function)
		}
	case "module", "stack.module":
		if frame != nil {
			return frame.Module
		}
	case "package", "stack.package":
		if frame != nil {
			return baseName(frame.Package)
		}
	case "path", "stack.abs_path":
		if frame != nil {
			return frame.AbsPath
		}
	case "stack.filename":
		if frame != nil {
			return NormalizeFilename(frame.Filename)
		}
	default:
		if tag, ok := strings.CutPrefix(name, "tags."); ok {
			return in.Tags[tag]
		}
		return s
	}
	return "<no value>"
}
