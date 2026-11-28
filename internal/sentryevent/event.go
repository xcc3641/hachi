// Package sentryevent is hachi's model of a Sentry event payload (the JSON of
// an envelope "event" item or a /store/ body), written from the public event
// protocol (develop.sentry.dev, "Event Payloads").
//
// Symbolication rewrites frames in place; grouping and the crash pipeline read
// the rest. Every type keeps the members it does not model, and members whose
// value does not fit the typed field, as the exact bytes received, in the
// original order (see codec.go). Encode therefore changes nothing but what the
// caller changed: untouched members keep their bytes, numbers keep their
// precision, unknown members survive.
package sentryevent

import (
	"bytes"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"
)

// Frame symbolication status, stored in frame.data.symbolicator_status. The
// names and the location are crashlite's (internal/native), so events
// symbolicated by crashlite and by hachi look the same and grouping can read
// either.
const (
	// StatusSymbolicated: the frame was rewritten from a debug file.
	StatusSymbolicated = "symbolicated"
	// StatusMissing: the debug file was not uploaded (or could not be used)
	// when the event was processed. The frame keeps its address plus
	// data.relative_addr and data.debug_id, which are stable within one build,
	// so grouping stays stable and a later pass can still symbolicate it.
	StatusMissing = "missing"
)

// Event is the top level of an event payload.
type Event struct {
	EventID     string          `json:"event_id"`
	Timestamp   json.RawMessage `json:"timestamp"` // RFC 3339 string or Unix seconds; see Time
	Platform    string          `json:"platform"`
	Level       string          `json:"level"`
	Logger      string          `json:"logger"`
	Transaction string          `json:"transaction"`
	Release     string          `json:"release"`
	Dist        string          `json:"dist"`
	Environment string          `json:"environment"`
	Message     json.RawMessage `json:"message"` // string or {message, formatted, params}; see MessageText
	Logentry    *LogEntry       `json:"logentry"`
	Fingerprint []string        `json:"fingerprint"`
	Tags        json.RawMessage `json:"tags"` // object or [[key, value], ...]; see TagMap
	User        *User           `json:"user"`
	Contexts    *Contexts       `json:"contexts"`
	Breadcrumbs *Breadcrumbs    `json:"breadcrumbs"`
	SDK         *SDK            `json:"sdk"`
	Extra       json.RawMessage `json:"extra"`
	Exception   *ExceptionList  `json:"exception"`
	Threads     *ThreadList     `json:"threads"`
	Stacktrace  *Stacktrace     `json:"stacktrace"` // legacy top-level stack trace
	DebugMeta   *DebugMeta      `json:"debug_meta"`

	x   ext
	src []byte
}

// Parse decodes an event payload. Only a payload that is not a JSON object
// fails; any member with an unexpected shape is kept raw.
func Parse(b []byte) (*Event, error) {
	ev := &Event{}
	if err := ev.UnmarshalJSON(b); err != nil {
		return nil, err
	}
	ev.src = b
	return ev, nil
}

func (e *Event) UnmarshalJSON(b []byte) error { return decodeObject(b, e) }
func (e *Event) MarshalJSON() ([]byte, error) { return encodeObject(e) }

// Encode re-encodes the event with the caller's changes.
func (e *Event) Encode() ([]byte, error) { return e.MarshalJSON() }

// Source returns the bytes Parse was given (nil for events built otherwise).
func (e *Event) Source() []byte { return e.src }

// Raw returns a top-level member the model keeps raw (or that did not fit
// its typed field).
func (e *Event) Raw(key string) (json.RawMessage, bool) { return e.x.raw(key) }

// Has reports whether the payload has the top-level member key.
func (e *Event) Has(key string) bool { return e.x.has(key) }

// Exceptions returns exception.values (nil when absent).
func (e *Event) Exceptions() []*Exception {
	if e.Exception == nil {
		return nil
	}
	return e.Exception.Values
}

// ThreadValues returns threads.values (nil when absent).
func (e *Event) ThreadValues() []*Thread {
	if e.Threads == nil {
		return nil
	}
	return e.Threads.Values
}

// Images returns debug_meta.images (nil when absent).
func (e *Event) Images() []*Image {
	if e.DebugMeta == nil {
		return nil
	}
	return e.DebugMeta.Images
}

// Time parses timestamp (RFC 3339 string or Unix seconds, possibly
// fractional).
func (e *Event) Time() (time.Time, bool) {
	t := bytes.TrimSpace(e.Timestamp)
	if len(t) == 0 {
		return time.Time{}, false
	}
	if t[0] == '"' {
		var s string
		if json.Unmarshal(t, &s) != nil {
			return time.Time{}, false
		}
		for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05.999999999"} {
			if ts, err := time.Parse(layout, s); err == nil {
				return ts.UTC(), true
			}
		}
		return time.Time{}, false
	}
	f, err := strconv.ParseFloat(string(t), 64)
	if err != nil {
		return time.Time{}, false
	}
	sec := int64(f)
	return time.Unix(sec, int64((f-float64(sec))*1e9)).UTC(), true
}

// MessageText returns the event message: logentry.formatted, then
// logentry.message, then message (string or object form).
func (e *Event) MessageText() string {
	if e.Logentry != nil {
		if e.Logentry.Formatted != "" {
			return e.Logentry.Formatted
		}
		if e.Logentry.Message != "" {
			return e.Logentry.Message
		}
	}
	m := bytes.TrimSpace(e.Message)
	if len(m) == 0 {
		return ""
	}
	var s string
	if json.Unmarshal(m, &s) == nil {
		return s
	}
	var obj struct {
		Formatted string `json:"formatted"`
		Message   string `json:"message"`
	}
	if json.Unmarshal(m, &obj) == nil {
		if obj.Formatted != "" {
			return obj.Formatted
		}
		return obj.Message
	}
	return ""
}

// TagMap returns tags in either protocol form. Non-string values are
// rendered as their JSON text.
func (e *Event) TagMap() map[string]string {
	t := bytes.TrimSpace(e.Tags)
	if len(t) == 0 {
		return nil
	}
	out := map[string]string{}
	if isArray(t) {
		var pairs [][]json.RawMessage
		if json.Unmarshal(t, &pairs) != nil {
			return nil
		}
		for _, p := range pairs {
			if len(p) == 2 {
				out[looseString(p[0])] = looseString(p[1])
			}
		}
		return out
	}
	var m map[string]json.RawMessage
	if json.Unmarshal(t, &m) != nil {
		return nil
	}
	for k, v := range m {
		out[k] = looseString(v)
	}
	return out
}

func looseString(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	return string(bytes.TrimSpace(raw))
}

// LogEntry is the logentry interface.
type LogEntry struct {
	Message   string          `json:"message"`
	Formatted string          `json:"formatted"`
	Params    json.RawMessage `json:"params"`
	x         ext
}

func (l *LogEntry) UnmarshalJSON(b []byte) error { return decodeObject(b, l) }
func (l *LogEntry) MarshalJSON() ([]byte, error) { return encodeObject(l) }

// User is the user interface. id may be a string or a number in the wild,
// so it stays raw; see UserID.
type User struct {
	ID        json.RawMessage `json:"id"`
	Username  string          `json:"username"`
	Email     string          `json:"email"`
	IPAddress string          `json:"ip_address"`
	Name      string          `json:"name"`
	Geo       json.RawMessage `json:"geo"`
	Data      json.RawMessage `json:"data"`
	x         ext
}

func (u *User) UnmarshalJSON(b []byte) error { return decodeObject(b, u) }
func (u *User) MarshalJSON() ([]byte, error) { return encodeObject(u) }

// UserID returns user.id as text ("" when absent).
func (u *User) UserID() string {
	if u == nil || len(u.ID) == 0 {
		return ""
	}
	return looseString(u.ID)
}

// Contexts is the contexts object: context name -> context. Contexts are
// kept raw; Get and the typed helpers decode on demand.
type Contexts struct {
	x ext
}

func (c *Contexts) UnmarshalJSON(b []byte) error { return decodeObject(b, c) }
func (c *Contexts) MarshalJSON() ([]byte, error) { return encodeObject(c) }

// Names returns the context names in payload order.
func (c *Contexts) Names() []string {
	if c == nil {
		return nil
	}
	return append([]string(nil), c.x.order...)
}

// Get returns one context's raw JSON.
func (c *Contexts) Get(name string) (json.RawMessage, bool) {
	if c == nil {
		return nil, false
	}
	return c.x.raw(name)
}

// Set replaces (or adds) one context.
func (c *Contexts) Set(name string, raw json.RawMessage) { c.x.setRaw(name, raw) }

// AppContext holds the app context members hachi reads.
type AppContext struct {
	AppIdentifier string `json:"app_identifier"`
	AppName       string `json:"app_name"`
	AppVersion    string `json:"app_version"`
	AppBuild      string `json:"app_build"`
}

// OSContext holds the os context members hachi reads.
type OSContext struct {
	Name    string `json:"name"`
	Version string `json:"version"`
	Build   string `json:"build"`
}

// DeviceContext holds the device context members hachi reads.
type DeviceContext struct {
	Model  string   `json:"model"`
	Family string   `json:"family"`
	Arch   string   `json:"arch"`
	Archs  []string `json:"archs"`
}

// App decodes contexts.app (zero value when absent or malformed).
func (c *Contexts) App() AppContext {
	var v AppContext
	c.decode("app", &v)
	return v
}

// OS decodes contexts.os.
func (c *Contexts) OS() OSContext {
	var v OSContext
	c.decode("os", &v)
	return v
}

// Device decodes contexts.device.
func (c *Contexts) Device() DeviceContext {
	var v DeviceContext
	c.decode("device", &v)
	return v
}

func (c *Contexts) decode(name string, v any) {
	if raw, ok := c.Get(name); ok {
		_ = json.Unmarshal(raw, v) // best effort: wrong member types leave zero values
	}
}

// Breadcrumbs is {"values": [...]} or the bare list.
type Breadcrumbs struct {
	Values []*Breadcrumb `json:"values"`
	x      ext
	bare   bool
}

func (b *Breadcrumbs) UnmarshalJSON(raw []byte) error {
	if isArray(raw) {
		b.bare = true
		return json.Unmarshal(raw, &b.Values)
	}
	return decodeObject(raw, b)
}

func (b *Breadcrumbs) MarshalJSON() ([]byte, error) {
	if b.bare {
		return marshal(b.Values)
	}
	return encodeObject(b)
}

// Breadcrumb is one breadcrumb.
type Breadcrumb struct {
	Timestamp json.RawMessage `json:"timestamp"`
	Type      string          `json:"type"`
	Category  string          `json:"category"`
	Message   string          `json:"message"`
	Level     string          `json:"level"`
	Data      json.RawMessage `json:"data"`
	x         ext
}

func (b *Breadcrumb) UnmarshalJSON(raw []byte) error { return decodeObject(raw, b) }
func (b *Breadcrumb) MarshalJSON() ([]byte, error)   { return encodeObject(b) }

// SDK is the sdk interface.
type SDK struct {
	Name         string        `json:"name"`
	Version      string        `json:"version"`
	Integrations []string      `json:"integrations"`
	Packages     []*SDKPackage `json:"packages"`
	x            ext
}

func (s *SDK) UnmarshalJSON(b []byte) error { return decodeObject(b, s) }
func (s *SDK) MarshalJSON() ([]byte, error) { return encodeObject(s) }

// SDKPackage is one entry of sdk.packages.
type SDKPackage struct {
	Name    string `json:"name"`
	Version string `json:"version"`
	x       ext
}

func (p *SDKPackage) UnmarshalJSON(b []byte) error { return decodeObject(b, p) }
func (p *SDKPackage) MarshalJSON() ([]byte, error) { return encodeObject(p) }

// ExceptionList is {"values": [...]} or the bare list; the form is kept.
type ExceptionList struct {
	Values []*Exception `json:"values"`
	x      ext
	bare   bool
}

func (l *ExceptionList) UnmarshalJSON(b []byte) error {
	if isArray(b) {
		l.bare = true
		return json.Unmarshal(b, &l.Values)
	}
	return decodeObject(b, l)
}

func (l *ExceptionList) MarshalJSON() ([]byte, error) {
	if l.bare {
		return marshal(l.Values)
	}
	return encodeObject(l)
}

// Exception is one exception value. The last value is the one that was
// raised; earlier ones are its causes.
type Exception struct {
	Type       string          `json:"type"`
	Value      string          `json:"value"`
	Module     string          `json:"module"`
	ThreadID   json.RawMessage `json:"thread_id"`
	Mechanism  *Mechanism      `json:"mechanism"`
	Stacktrace *Stacktrace     `json:"stacktrace"`
	x          ext
}

func (e *Exception) UnmarshalJSON(b []byte) error { return decodeObject(b, e) }
func (e *Exception) MarshalJSON() ([]byte, error) { return encodeObject(e) }

// Has reports whether the exception has member key.
func (e *Exception) Has(key string) bool { return e.x.has(key) }

// DropModule removes the module member.
func (e *Exception) DropModule() { e.Module = ""; e.x.drop("module") }

// Mechanism is exception.mechanism.
type Mechanism struct {
	Type      string          `json:"type"`
	Handled   *bool           `json:"handled"`
	Synthetic *bool           `json:"synthetic"`
	Data      json.RawMessage `json:"data"`
	x         ext
}

func (m *Mechanism) UnmarshalJSON(b []byte) error { return decodeObject(b, m) }
func (m *Mechanism) MarshalJSON() ([]byte, error) { return encodeObject(m) }

// ThreadList is {"values": [...]} or the bare list.
type ThreadList struct {
	Values []*Thread `json:"values"`
	x      ext
	bare   bool
}

func (l *ThreadList) UnmarshalJSON(b []byte) error {
	if isArray(b) {
		l.bare = true
		return json.Unmarshal(b, &l.Values)
	}
	return decodeObject(b, l)
}

func (l *ThreadList) MarshalJSON() ([]byte, error) {
	if l.bare {
		return marshal(l.Values)
	}
	return encodeObject(l)
}

// Thread is one threads value. id is a number or a string, so it stays raw.
type Thread struct {
	ID         json.RawMessage `json:"id"`
	Name       string          `json:"name"`
	Crashed    *bool           `json:"crashed"`
	Current    *bool           `json:"current"`
	Main       *bool           `json:"main"`
	Stacktrace *Stacktrace     `json:"stacktrace"`
	x          ext
}

func (t *Thread) UnmarshalJSON(b []byte) error { return decodeObject(b, t) }
func (t *Thread) MarshalJSON() ([]byte, error) { return encodeObject(t) }

// Stacktrace holds frames oldest (outermost caller) first.
type Stacktrace struct {
	Frames    []*Frame        `json:"frames"`
	Registers json.RawMessage `json:"registers"`
	x         ext
}

func (s *Stacktrace) UnmarshalJSON(b []byte) error { return decodeObject(b, s) }
func (s *Stacktrace) MarshalJSON() ([]byte, error) { return encodeObject(s) }

// Frame is one stack frame.
type Frame struct {
	Function        string     `json:"function"`
	RawFunction     string     `json:"raw_function"`
	Symbol          string     `json:"symbol"`
	Module          string     `json:"module"`
	Package         string     `json:"package"`
	Filename        string     `json:"filename"`
	AbsPath         string     `json:"abs_path"`
	Lineno          int        `json:"lineno"`
	Colno           int        `json:"colno"`
	InApp           *bool      `json:"in_app"`
	InstructionAddr Addr       `json:"instruction_addr"`
	SymbolAddr      Addr       `json:"symbol_addr"`
	ImageAddr       Addr       `json:"image_addr"`
	AddrMode        string     `json:"addr_mode"`
	Platform        string     `json:"platform"`
	Data            *FrameData `json:"data"`
	x               ext
}

func (f *Frame) UnmarshalJSON(b []byte) error { return decodeObject(b, f) }
func (f *Frame) MarshalJSON() ([]byte, error) { return encodeObject(f) }

// MarkPresent makes Encode write the typed members keys even when they hold
// the zero value (e.g. `"filename": ""` on a frame built from scratch).
func (f *Frame) MarkPresent(keys ...string) {
	for _, k := range keys {
		f.x.markPresent(k)
	}
}

// Has reports whether the frame has member key.
func (f *Frame) Has(key string) bool { return f.x.has(key) }

// Raw returns a member kept raw (unknown, or did not fit its typed field).
func (f *Frame) Raw(key string) (json.RawMessage, bool) { return f.x.raw(key) }

// Clone returns a deep copy.
func (f *Frame) Clone() *Frame {
	c := *f
	c.x = f.x.clone()
	if f.InApp != nil {
		v := *f.InApp
		c.InApp = &v
	}
	if f.Data != nil {
		d := *f.Data
		d.x = f.Data.x.clone()
		c.Data = &d
	}
	return &c
}

// CopyFrom copies the named members (typed value and presence) from src.
// Keys without a typed field are copied raw.
func (f *Frame) CopyFrom(src *Frame, keys ...string) {
	for _, k := range keys {
		switch k {
		case "function":
			f.Function = src.Function
		case "raw_function":
			f.RawFunction = src.RawFunction
		case "symbol":
			f.Symbol = src.Symbol
		case "module":
			f.Module = src.Module
		case "package":
			f.Package = src.Package
		case "filename":
			f.Filename = src.Filename
		case "abs_path":
			f.AbsPath = src.AbsPath
		case "lineno":
			f.Lineno = src.Lineno
		case "colno":
			f.Colno = src.Colno
		case "in_app":
			if src.InApp != nil {
				v := *src.InApp
				f.InApp = &v
			}
		case "instruction_addr":
			f.InstructionAddr = src.InstructionAddr
		case "symbol_addr":
			f.SymbolAddr = src.SymbolAddr
		case "image_addr":
			f.ImageAddr = src.ImageAddr
		case "addr_mode":
			f.AddrMode = src.AddrMode
		case "platform":
			f.Platform = src.Platform
		case "data":
			if src.Data != nil {
				f.Data = src.Clone().Data
			}
		}
		copyKeys(&f.x, &src.x, k)
	}
}

// Status returns data.symbolicator_status ("" when not set).
func (f *Frame) Status() string {
	if f.Data == nil {
		return ""
	}
	return f.Data.SymbolicatorStatus
}

// Line returns lineno, also accepting a numeric string (some SDKs send one).
func (f *Frame) Line() (int, bool) {
	if f.Lineno != 0 || (f.x.has("lineno") && !f.hasRaw("lineno")) {
		return f.Lineno, true
	}
	raw, ok := f.x.raw("lineno")
	if !ok {
		return 0, false
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		if n, err := strconv.Atoi(strings.TrimSpace(s)); err == nil {
			return n, true
		}
		return 0, false
	}
	// A number that is not an integer (12.0, 1e3) does not count, as in
	// crashlite's parseIntField over json.Number.
	if n, err := strconv.ParseInt(string(bytes.TrimSpace(raw)), 10, 64); err == nil {
		return int(n), true
	}
	return 0, false
}

func (f *Frame) hasRaw(key string) bool { _, ok := f.x.raw(key); return ok }

// EnsureData returns frame.data, creating it when absent.
func (f *Frame) EnsureData() *FrameData {
	if f.Data == nil {
		f.Data = &FrameData{}
	}
	return f.Data
}

// DropData removes frame.data.
func (f *Frame) DropData() { f.Data = nil; f.x.drop("data") }

// FrameData is frame.data. hachi (like crashlite) keeps its symbolication
// bookkeeping here; other members are kept as received.
type FrameData struct {
	SymbolicatorStatus string `json:"symbolicator_status"`
	RelativeAddr       string `json:"relative_addr"` // "0x…" offset into the image
	DebugID            string `json:"debug_id"`
	Inlined            bool   `json:"inlined"`
	x                  ext
}

func (d *FrameData) UnmarshalJSON(b []byte) error { return decodeObject(b, d) }
func (d *FrameData) MarshalJSON() ([]byte, error) { return encodeObject(d) }

// Drop removes member key (one of the typed ones or a raw one).
func (d *FrameData) Drop(key string) {
	switch key {
	case "symbolicator_status":
		d.SymbolicatorStatus = ""
	case "relative_addr":
		d.RelativeAddr = ""
	case "debug_id":
		d.DebugID = ""
	case "inlined":
		d.Inlined = false
	}
	d.x.drop(key)
}

// Empty reports whether no member is left.
func (d *FrameData) Empty() bool {
	return len(d.x.order) == 0 && d.SymbolicatorStatus == "" && d.RelativeAddr == "" && d.DebugID == "" && !d.Inlined
}

// DebugMeta is debug_meta.
type DebugMeta struct {
	Images  []*Image        `json:"images"`
	SDKInfo json.RawMessage `json:"sdk_info"`
	x       ext
}

func (d *DebugMeta) UnmarshalJSON(b []byte) error { return decodeObject(b, d) }
func (d *DebugMeta) MarshalJSON() ([]byte, error) { return encodeObject(d) }

// Image is one debug_meta.images entry: a loaded binary (type elf, macho,
// pe, …) or a ProGuard mapping reference (type proguard, keyed by uuid).
type Image struct {
	Type        string `json:"type"`
	DebugID     string `json:"debug_id"`
	DebugFile   string `json:"debug_file"`
	CodeID      string `json:"code_id"`
	CodeFile    string `json:"code_file"`
	ImageAddr   Addr   `json:"image_addr"`
	ImageSize   Addr   `json:"image_size"`
	ImageVMAddr Addr   `json:"image_vmaddr"`
	Arch        string `json:"arch"`
	UUID        string `json:"uuid"`
	x           ext
}

func (i *Image) UnmarshalJSON(b []byte) error { return decodeObject(b, i) }
func (i *Image) MarshalJSON() ([]byte, error) { return encodeObject(i) }

// Addr is an address or size member: a "0x…" hex string (what SDKs send),
// a decimal string or a JSON number. It is kept as the raw JSON value.
type Addr []byte

func (a Addr) MarshalJSON() ([]byte, error) {
	if len(a) == 0 {
		return nullJSON, nil
	}
	return a, nil
}

func (a *Addr) UnmarshalJSON(b []byte) error {
	t := bytes.TrimSpace(b)
	if len(t) == 0 || (t[0] != '"' && (t[0] < '0' || t[0] > '9')) {
		return errNotAddr
	}
	*a = append((*a)[:0], t...)
	return nil
}

var errNotAddr = errors.New("sentryevent: address must be a string or a number")

// HexAddr returns v as a "0x…" address.
func HexAddr(v uint64) Addr { return Addr(`"0x` + strconv.FormatUint(v, 16) + `"`) }

// Uint64 parses the address: "0x…" hex, decimal string or number.
func (a Addr) Uint64() (uint64, bool) {
	t := bytes.TrimSpace(a)
	if len(t) == 0 {
		return 0, false
	}
	s := string(t)
	if t[0] == '"' {
		if json.Unmarshal(t, &s) != nil {
			return 0, false
		}
		s = strings.TrimSpace(s)
		if h, ok := strings.CutPrefix(strings.ToLower(s), "0x"); ok {
			n, err := strconv.ParseUint(h, 16, 64)
			return n, err == nil
		}
	}
	n, err := strconv.ParseUint(s, 10, 64)
	return n, err == nil
}

// AllStacktraces returns every stack trace in the event: each exception
// value's, each thread's and the top-level one, in that order.
func (e *Event) AllStacktraces() []*Stacktrace {
	var out []*Stacktrace
	for _, ex := range e.Exceptions() {
		if ex != nil && ex.Stacktrace != nil {
			out = append(out, ex.Stacktrace)
		}
	}
	for _, th := range e.ThreadValues() {
		if th != nil && th.Stacktrace != nil {
			out = append(out, th.Stacktrace)
		}
	}
	if e.Stacktrace != nil {
		out = append(out, e.Stacktrace)
	}
	return out
}

func (e *Event) extp() *ext         { return &e.x }
func (l *LogEntry) extp() *ext      { return &l.x }
func (u *User) extp() *ext          { return &u.x }
func (c *Contexts) extp() *ext      { return &c.x }
func (b *Breadcrumbs) extp() *ext   { return &b.x }
func (b *Breadcrumb) extp() *ext    { return &b.x }
func (s *SDK) extp() *ext           { return &s.x }
func (p *SDKPackage) extp() *ext    { return &p.x }
func (l *ExceptionList) extp() *ext { return &l.x }
func (e *Exception) extp() *ext     { return &e.x }
func (m *Mechanism) extp() *ext     { return &m.x }
func (l *ThreadList) extp() *ext    { return &l.x }
func (t *Thread) extp() *ext        { return &t.x }
func (s *Stacktrace) extp() *ext    { return &s.x }
func (f *Frame) extp() *ext         { return &f.x }
func (d *FrameData) extp() *ext     { return &d.x }
func (d *DebugMeta) extp() *ext     { return &d.x }
func (i *Image) extp() *ext         { return &i.x }
