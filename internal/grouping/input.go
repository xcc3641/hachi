// Package grouping computes crash fingerprints, compares release versions and
// decides regressions. Everything here is a pure function over plain structs:
// no I/O, no dependencies outside the standard library. The pipeline (M3-4)
// fills Input from a Sentry event (ParseSentryEvent is the reference mapping)
// and stores what Compute returns.
//
// Algorithm and sources are described in the comments of this package.
package grouping

// SymbolStatus is the per-frame symbolication state that matters for grouping.
type SymbolStatus string

const (
	SymbolUnknown SymbolStatus = ""        // not reported / nothing to do
	SymbolOK      SymbolStatus = "ok"      // rewritten from debug files
	SymbolMissing SymbolStatus = "missing" // debug file not uploaded (yet)
)

// Frame is one stack frame. Frames are in Sentry order: oldest call first,
// crash site last.
type Frame struct {
	Function    string `json:"function,omitempty"`
	RawFunction string `json:"raw_function,omitempty"`
	Module      string `json:"module,omitempty"`
	Package     string `json:"package,omitempty"` // object file / binary path
	Filename    string `json:"filename,omitempty"`
	AbsPath     string `json:"abs_path,omitempty"`
	Lineno      int    `json:"lineno,omitempty"`
	InApp       bool   `json:"in_app,omitempty"`
	Platform    string `json:"platform,omitempty"`

	Symbol SymbolStatus `json:"symbol,omitempty"`
	// Native frames: the image the address belongs to and the offset into it.
	// Used as the frame's identity when it has no symbol.
	DebugID         string `json:"debug_id,omitempty"`
	Image           string `json:"image,omitempty"`         // image name or path
	RelativeAddr    string `json:"relative_addr,omitempty"` // "0x…", offset into the image
	InstructionAddr string `json:"instruction_addr,omitempty"`
	ImageAddr       string `json:"image_addr,omitempty"`
}

// Exception is one entry of the chain, in Sentry order (the last one is the
// exception thrown last, which names the event).
type Exception struct {
	Type      string  `json:"type,omitempty"`
	Value     string  `json:"value,omitempty"`
	Module    string  `json:"module,omitempty"`
	Handled   *bool   `json:"handled,omitempty"`
	Mechanism string  `json:"mechanism,omitempty"`
	Frames    []Frame `json:"frames,omitempty"`
	// TypeObfuscated: Type is a generated name (Dart --obfuscate without a
	// symbol map) that changes between builds, so it must not be grouped on.
	TypeObfuscated bool `json:"type_obfuscated,omitempty"`
}

// Thread is a thread stack; used only when the event has no exception and no
// message.
type Thread struct {
	ID      string  `json:"id,omitempty"`
	Name    string  `json:"name,omitempty"`
	Crashed bool    `json:"crashed,omitempty"`
	Current bool    `json:"current,omitempty"`
	Frames  []Frame `json:"frames,omitempty"`
}

// Message is Sentry's logentry / message. Template is the parameterized
// form ("user %s failed"); Formatted the rendered text.
type Message struct {
	Template  string   `json:"template,omitempty"`
	Formatted string   `json:"formatted,omitempty"`
	Params    []string `json:"params,omitempty"`
}

// Input is everything grouping looks at.
type Input struct {
	Platform    string            `json:"platform,omitempty"`
	Level       string            `json:"level,omitempty"`
	Exceptions  []Exception       `json:"exceptions,omitempty"`
	Threads     []Thread          `json:"threads,omitempty"`
	Message     Message           `json:"message,omitzero"`
	Fingerprint []string          `json:"fingerprint,omitempty"` // as sent by the SDK
	Transaction string            `json:"transaction,omitempty"`
	Logger      string            `json:"logger,omitempty"`
	Tags        map[string]string `json:"tags,omitempty"`
}

// Variant names the strategy that produced a fingerprint.
type Variant string

const (
	VariantCustom     Variant = "custom"     // SDK fingerprint (possibly with {{ default }})
	VariantStacktrace Variant = "stacktrace" // exception type + normalized frames
	VariantException  Variant = "exception"  // exception type + value, no usable frames
	VariantMessage    Variant = "message"    // message template
	VariantFallback   Variant = "fallback"   // nothing usable: transaction / logger / level
)

// Metadata is what the issue list shows next to the title.
type Metadata struct {
	Type     string `json:"type,omitempty"`
	Value    string `json:"value,omitempty"`
	Filename string `json:"filename,omitempty"`
	Function string `json:"function,omitempty"`
}

// Result of Compute.
type Result struct {
	Fingerprint string  `json:"fingerprint"` // 64 lowercase hex
	Variant     Variant `json:"variant"`
	// Components are the normalized values that went into the hash, in
	// order ("type:StateError", "frame:package:app/x.dart|Foo.bar", …).
	Components []string `json:"components"`
	Title      string   `json:"title"`
	Culprit    string   `json:"culprit,omitempty"`
	Metadata   Metadata `json:"metadata"`
	// Unsymbolicated: at least one frame was keyed by image + address
	// because its symbols were missing. After the debug file arrives a
	// reprocess yields a different fingerprint, which must be added to the
	// same issue.
	Unsymbolicated bool `json:"unsymbolicated,omitempty"`
}
