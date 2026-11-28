package grouping

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// ParseSentryEvent maps a Sentry event JSON (as the SDK sends it, after
// symbolication) to Input. It is the reference mapping for the pipeline and
// what the replay evaluator uses on crashlite's stored payloads. Field table:
func ParseSentryEvent(raw []byte) (Input, error) {
	var ev sentryEvent
	if err := json.Unmarshal(raw, &ev); err != nil {
		return Input{}, fmt.Errorf("grouping: decode sentry event: %w", err)
	}
	images := ev.DebugMeta.images()
	in := Input{
		Platform:    ev.Platform,
		Level:       ev.Level,
		Transaction: ev.Transaction,
		Logger:      ev.Logger,
		Tags:        ev.Tags.m,
		Fingerprint: ev.Fingerprint.list,
	}
	for _, e := range ev.Exception.list {
		x := Exception{
			Type:   e.Type,
			Value:  e.Value.s,
			Module: e.Module,
		}
		if e.Mechanism != nil {
			x.Mechanism = e.Mechanism.Type
			x.Handled = e.Mechanism.Handled
		}
		if e.Stacktrace != nil {
			x.Frames = convertFrames(e.Stacktrace.Frames, images, ev.Platform)
		}
		x.TypeObfuscated = looksObfuscatedDartType(x.Type, x.Frames)
		in.Exceptions = append(in.Exceptions, x)
	}
	for _, t := range ev.Threads.list {
		th := Thread{ID: t.ID.s, Name: t.Name, Crashed: t.Crashed, Current: t.Current}
		if t.Stacktrace != nil {
			th.Frames = convertFrames(t.Stacktrace.Frames, images, ev.Platform)
		}
		in.Threads = append(in.Threads, th)
	}
	// logentry is the newer name of message; either may be a string or an
	// object with message (template) / formatted / params.
	for _, m := range []*sentryMessage{ev.Logentry, ev.Message} {
		if m == nil {
			continue
		}
		if in.Message.Template == "" {
			in.Message.Template = m.Message
		}
		if in.Message.Formatted == "" {
			in.Message.Formatted = m.Formatted
		}
		if in.Message.Params == nil {
			in.Message.Params = m.Params
		}
	}
	// A template without placeholders is just the text.
	if in.Message.Formatted == "" {
		in.Message.Formatted = in.Message.Template
	}
	return in, nil
}

func convertFrames(fs []sentryFrame, images []sentryImage, platform string) []Frame {
	out := make([]Frame, 0, len(fs))
	for _, f := range fs {
		fr := Frame{
			Function:        f.Function,
			RawFunction:     f.RawFunction,
			Module:          f.Module,
			Package:         f.Package,
			Filename:        f.Filename,
			AbsPath:         f.AbsPath,
			Lineno:          int(f.Lineno.i),
			InApp:           f.InApp != nil && *f.InApp,
			Platform:        f.Platform,
			InstructionAddr: f.InstructionAddr,
			ImageAddr:       f.ImageAddr,
			DebugID:         f.Data.DebugID,
			RelativeAddr:    f.Data.RelativeAddr,
			Image:           f.Package,
		}
		switch strings.ToLower(firstNonEmpty(f.Symbolication, f.Data.Status)) {
		case "symbolicated", "ok":
			fr.Symbol = SymbolOK
		case "missing", "failed":
			fr.Symbol = SymbolMissing
		}
		if fr.DebugID == "" || fr.Image == "" {
			if img := findImage(images, fr.InstructionAddr); img != nil {
				if fr.DebugID == "" {
					fr.DebugID = img.DebugID
				}
				if fr.Image == "" {
					fr.Image = img.CodeFile
				}
				if fr.ImageAddr == "" {
					fr.ImageAddr = img.ImageAddr
				}
			}
		}
		out = append(out, fr)
	}
	return out
}

func findImage(images []sentryImage, addr string) *sentryImage {
	a, ok := normalizeHex(addr)
	if !ok || a == 0 {
		return nil
	}
	for i := range images {
		base, ok := normalizeHex(images[i].ImageAddr)
		if !ok || base == 0 || images[i].ImageSize.i <= 0 {
			continue
		}
		if a >= base && a < base+uint64(images[i].ImageSize.i) {
			return &images[i]
		}
	}
	return nil
}

var obfuscatedName = regexp.MustCompile(`^[A-Za-z_$][A-Za-z0-9_$]{0,2}$`)

// looksObfuscatedDartType: Dart --obfuscate renames types to one to three
// characters ("Dz", "qL") that change with every build. Only trusted when
// the stack itself came from an AOT snapshot (frames carry image offsets).
func looksObfuscatedDartType(t string, frames []Frame) bool {
	if !obfuscatedName.MatchString(t) {
		return false
	}
	for _, f := range frames {
		if f.RelativeAddr != "" && (f.Platform == "dart" || f.Platform == "") {
			return true
		}
	}
	return false
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

// --- loose Sentry JSON shapes ---

type sentryEvent struct {
	Platform    string                     `json:"platform"`
	Level       string                     `json:"level"`
	Transaction string                     `json:"transaction"`
	Logger      string                     `json:"logger"`
	Tags        looseTags                  `json:"tags"`
	Fingerprint looseStrings               `json:"fingerprint"`
	Exception   looseList[sentryException] `json:"exception"`
	Threads     looseList[sentryThread]    `json:"threads"`
	Message     *sentryMessage             `json:"message"`
	Logentry    *sentryMessage             `json:"logentry"`
	DebugMeta   sentryDebugMeta            `json:"debug_meta"`
}

type sentryException struct {
	Type      string      `json:"type"`
	Value     looseString `json:"value"`
	Module    string      `json:"module"`
	Mechanism *struct {
		Type    string `json:"type"`
		Handled *bool  `json:"handled"`
	} `json:"mechanism"`
	Stacktrace *sentryStack `json:"stacktrace"`
}

type sentryThread struct {
	ID         looseString  `json:"id"`
	Name       string       `json:"name"`
	Crashed    bool         `json:"crashed"`
	Current    bool         `json:"current"`
	Stacktrace *sentryStack `json:"stacktrace"`
}

type sentryStack struct {
	Frames []sentryFrame `json:"frames"`
}

type sentryFrame struct {
	Function        string   `json:"function"`
	RawFunction     string   `json:"raw_function"`
	Module          string   `json:"module"`
	Package         string   `json:"package"`
	Filename        string   `json:"filename"`
	AbsPath         string   `json:"abs_path"`
	Lineno          looseInt `json:"lineno"`
	InApp           *bool    `json:"in_app"`
	Platform        string   `json:"platform"`
	InstructionAddr string   `json:"instruction_addr"`
	ImageAddr       string   `json:"image_addr"`
	Symbolication   string   `json:"symbolication"` // hachi's stored frames
	Data            struct {
		Status       string `json:"symbolicator_status"` // crashlite / Sentry
		RelativeAddr string `json:"relative_addr"`
		DebugID      string `json:"debug_id"`
	} `json:"data"`
}

type sentryDebugMeta struct {
	Images []sentryImage `json:"images"`
}

func (d sentryDebugMeta) images() []sentryImage { return d.Images }

type sentryImage struct {
	Type      string   `json:"type"`
	DebugID   string   `json:"debug_id"`
	CodeFile  string   `json:"code_file"`
	ImageAddr string   `json:"image_addr"`
	ImageSize looseInt `json:"image_size"`
}

// sentryMessage accepts "text" or {"message","formatted","params"}.
type sentryMessage struct {
	Message   string
	Formatted string
	Params    []string
}

func (m *sentryMessage) UnmarshalJSON(b []byte) error {
	var s string
	if json.Unmarshal(b, &s) == nil {
		m.Formatted = s
		return nil
	}
	var o struct {
		Message   string            `json:"message"`
		Formatted string            `json:"formatted"`
		Params    []json.RawMessage `json:"params"`
	}
	if err := json.Unmarshal(b, &o); err != nil {
		return nil // unusable message: ignore, do not fail the event
	}
	m.Message, m.Formatted = o.Message, o.Formatted
	for _, p := range o.Params {
		var ps string
		if json.Unmarshal(p, &ps) == nil {
			m.Params = append(m.Params, ps)
		} else {
			m.Params = append(m.Params, string(p))
		}
	}
	return nil
}

// looseList accepts {"values":[...]} or a bare list.
type looseList[T any] struct{ list []T }

func (l *looseList[T]) UnmarshalJSON(b []byte) error {
	var wrapped struct {
		Values []T `json:"values"`
	}
	if json.Unmarshal(b, &wrapped) == nil && wrapped.Values != nil {
		l.list = wrapped.Values
		return nil
	}
	var list []T
	if json.Unmarshal(b, &list) == nil {
		l.list = list
	}
	return nil
}

// looseTags accepts {"k":"v"} or [["k","v"], …].
type looseTags struct{ m map[string]string }

func (t *looseTags) UnmarshalJSON(b []byte) error {
	var obj map[string]json.RawMessage
	if json.Unmarshal(b, &obj) == nil {
		t.m = make(map[string]string, len(obj))
		for k, v := range obj {
			t.m[k] = rawString(v)
		}
		return nil
	}
	var pairs [][]json.RawMessage
	if json.Unmarshal(b, &pairs) == nil {
		t.m = make(map[string]string, len(pairs))
		for _, p := range pairs {
			if len(p) == 2 {
				t.m[rawString(p[0])] = rawString(p[1])
			}
		}
	}
	return nil
}

// looseStrings accepts a list of strings (non-strings are stringified) or a
// single string.
type looseStrings struct{ list []string }

func (s *looseStrings) UnmarshalJSON(b []byte) error {
	var raw []json.RawMessage
	if json.Unmarshal(b, &raw) == nil {
		s.list = make([]string, 0, len(raw))
		for _, r := range raw {
			s.list = append(s.list, rawString(r))
		}
		return nil
	}
	var one string
	if json.Unmarshal(b, &one) == nil {
		s.list = []string{one}
	}
	return nil
}

type looseString struct{ s string }

func (s *looseString) UnmarshalJSON(b []byte) error {
	s.s = rawString(b)
	return nil
}

type looseInt struct{ i int64 }

func (n *looseInt) UnmarshalJSON(b []byte) error {
	str := strings.Trim(string(b), `"`)
	if v, err := strconv.ParseInt(str, 10, 64); err == nil {
		n.i = v
	} else if f, err := strconv.ParseFloat(str, 64); err == nil {
		n.i = int64(f)
	}
	return nil
}

func rawString(b json.RawMessage) string {
	var s string
	if json.Unmarshal(b, &s) == nil {
		return s
	}
	if string(b) == "null" {
		return ""
	}
	return string(b)
}
