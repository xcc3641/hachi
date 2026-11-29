package widgets

import (
	"fmt"
	"strings"

	"github.com/egoist/mygo/ui"

	"github.com/xcc3641/hachi/console/internal/style"
)

// Frame is one frame of a stack trace, innermost first.
type Frame struct {
	Function string
	File     string // package:clipapp/editor/timeline.dart or dart:async/zone.dart
	Line     int
	Column   int
	InApp    bool
}

// Where is file:line[:col].
func (f Frame) Where() string {
	s := f.File
	if f.Line > 0 {
		s += fmt.Sprintf(":%d", f.Line)
	}
	if f.Column > 0 {
		s += fmt.Sprintf(":%d", f.Column)
	}
	return s
}

// StackState keeps which runs of system frames are open, by the index
// of their first frame.
type StackState struct {
	Open map[int]bool
}

// group is a run of frames: one in-app frame, or system frames together.
type group struct {
	start, end int // frames[start:end]
	inApp      bool
}

func groups(frames []Frame) []group {
	var gs []group
	for i := 0; i < len(frames); {
		j := i + 1
		if !frames[i].InApp {
			for j < len(frames) && !frames[j].InApp {
				j++
			}
		}
		gs = append(gs, group{i, j, frames[i].InApp})
		i = j
	}
	return gs
}

// StackTrace shows frames with in-app ones marked, runs of system frames
// folded, file:line on the right, all of it selectable and copyable.
// Use it inside a scroll view (not a List: a list's selection only spans
// the rows it built).
func StackTrace(c *ui.Context, s *StackState, frames []Frame) ui.Element {
	if s.Open == nil {
		s.Open = map[int]bool{}
	}
	pal := PaletteFor(c.Theme())
	mono := "monospace"
	return ui.Column(c).Selectable().Gap(1).Children(func() {
		for _, g := range groups(frames) {
			if g.inApp {
				frameRow(c, pal, mono, g.start, frames[g.start], true)
				continue
			}
			open := s.Open[g.start]
			count := g.end - g.start
			// A run of one system frame is shown as is.
			if count == 1 {
				frameRow(c, pal, mono, g.start, frames[g.start], false)
				continue
			}
			arrow := "▸"
			if open {
				arrow = "▾"
			}
			hdr := ui.Row(c.Key(fmt.Sprint("g", g.start))).Gap(8).Padding(3, 8).Radius(4).Unselectable().Cursor(ui.CursorPointer).
				Transition(style.TransitionHover())
			if hdr.Hovered() {
				hdr.Background(pal.Text.Alpha(0.05))
			}
			hdr.Children(func() {
				ui.Text(c, fmt.Sprintf("%s %d 个系统帧", arrow, count)).NoWrap().FontSize(12).TextColor(pal.Muted)
				ui.Text(c, libs(frames[g.start:g.end])).NoWrap().FontSize(12).TextColor(pal.Muted.Alpha(0.8)).MaxLines(1).Grow(1)
			})
			hdr.Label(fmt.Sprintf("%d 个系统帧", count))
			if hdr.Clicked() {
				s.Open[g.start] = !open
			}
			if open {
				ui.Column(c.Key(fmt.Sprint("gf", g.start))).Gap(1).Transition(style.TransitionCollapse()).Children(func() {
					for i := g.start; i < g.end; i++ {
						frameRow(c, pal, mono, i, frames[i], false)
					}
				})
			}
		}
	})
}

func frameRow(c *ui.Context, pal Palette, mono string, i int, f Frame, inApp bool) {
	row := ui.Row(c.Key(i)).Gap(10).Padding(3, 8).Radius(4)
	fn := pal.Muted
	if inApp {
		row.Background(pal.Accent.Alpha(0.08)).BorderWidth(0, 0, 0, 3).BorderColor(pal.Accent)
		fn = pal.Text
	}
	row.Children(func() {
		ui.Text(c, fmt.Sprintf("#%-2d", i)).NoWrap().Font(mono).FontSize(12).TextColor(pal.Muted).Width(34)
		t := ui.Text(c, f.Function).Font(mono).FontSize(12).TextColor(fn).Grow(1).Shrink(1).MaxLines(1)
		if inApp {
			t.Bold()
		}
		ui.Text(c, f.Where()).NoWrap().Font(mono).FontSize(12).TextColor(pal.Muted).TextAlign(ui.End)
	})
}

// libs names the libraries of a run of system frames, as "dart:async, flutter".
func libs(frames []Frame) string {
	seen := map[string]bool{}
	var out []string
	for _, f := range frames {
		l := f.File
		if strings.HasPrefix(l, "package:") {
			l = strings.TrimPrefix(l, "package:")
		}
		if k := strings.IndexAny(l, "/"); k >= 0 {
			l = l[:k]
		}
		if !seen[l] {
			seen[l] = true
			out = append(out, l)
		}
	}
	return strings.Join(out, ", ")
}

// StackMarkdown writes the exception and frames as Markdown, for pasting
// into an issue or a chat.
func StackMarkdown(title, message string, frames []Frame) string {
	var b strings.Builder
	fmt.Fprintf(&b, "**%s**: %s\n\n```\n", title, message)
	for i, f := range frames {
		mark := "  "
		if f.InApp {
			mark = "> "
		}
		fmt.Fprintf(&b, "%s#%-2d %s (%s)\n", mark, i, f.Function, f.Where())
	}
	b.WriteString("```\n")
	return b.String()
}
