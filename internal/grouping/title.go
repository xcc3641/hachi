package grouping

import (
	"strings"
	"unicode/utf8"
)

// MaxTitleRunes is the title length; longer titles end in "…" (crashlite
// stores the same: 199 runes + "…").
const MaxTitleRunes = 200

// mainException is the last exception of the chain (Sentry order).
func mainException(in Input) *Exception {
	if n := len(in.Exceptions); n > 0 {
		return &in.Exceptions[n-1]
	}
	return nil
}

// describe builds title, culprit and metadata.
//
//   - exception: "Type: value" of the main exception (only one of them when
//     the other is empty);
//   - otherwise the formatted message (falling back to the template);
//   - otherwise the transaction, else "<unlabeled event>".
func describe(in Input) (title, culprit string, md Metadata) {
	if e := mainException(in); e != nil {
		md.Type = strings.TrimSpace(e.Type)
		md.Value = strings.TrimSpace(e.Value)
		switch {
		case md.Type != "" && md.Value != "":
			title = md.Type + ": " + md.Value
		case md.Type != "":
			title = md.Type
		default:
			title = md.Value
		}
	}
	if title == "" {
		title = strings.TrimSpace(in.Message.Formatted)
		if title == "" {
			title = strings.TrimSpace(in.Message.Template)
		}
		// The event keeps the full text; the issue is named by the reason.
		if _, t, ok := diagnosticMessage(title); ok {
			title = t
		}
	}
	if title == "" {
		title = strings.TrimSpace(in.Transaction)
	}
	if title == "" {
		title = "<unlabeled event>"
	}
	title = Truncate(title, MaxTitleRunes)

	if f := culpritFrame(in); f != nil {
		fn := NormalizeFunction(f.Function)
		loc := strings.TrimSpace(f.Module)
		if loc == "" {
			loc = NormalizeFilename(f.Filename)
		}
		md.Function = fn
		md.Filename = NormalizeFilename(f.Filename)
		switch {
		case loc != "" && fn != "":
			culprit = loc + " in " + fn
		case fn != "":
			culprit = fn
		default:
			culprit = loc
		}
	}
	if culprit == "" {
		culprit = strings.TrimSpace(in.Transaction)
	}
	return title, culprit, md
}

// culpritFrame is the frame closest to the crash site that is in-app,
// else the closest one with a function name: main exception first, then
// the rest of the chain, then the grouping thread.
func culpritFrame(in Input) *Frame {
	var stacks [][]Frame
	for i := len(in.Exceptions) - 1; i >= 0; i-- {
		stacks = append(stacks, in.Exceptions[i].Frames)
	}
	if t := groupingThread(in.Threads); t != nil {
		stacks = append(stacks, t.Frames)
	}
	for _, inAppOnly := range []bool{true, false} {
		for _, frames := range stacks {
			for i := len(frames) - 1; i >= 0; i-- {
				f := &frames[i]
				if inAppOnly && !f.InApp {
					continue
				}
				if NormalizeFunction(f.Function) == "" {
					continue
				}
				return f
			}
		}
	}
	return nil
}

// Truncate cuts s to at most n runes, ending in "…" when cut.
func Truncate(s string, n int) string {
	if n <= 0 || utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return string(r[:n-1]) + "…"
}
