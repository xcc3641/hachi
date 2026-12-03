package kit

import (
	"github.com/egoist/mygo/ui"

	"github.com/xcc3641/hachi/console/internal/style"
)

// Popover shows fn in an animated panel anchored to anchor while *open is
// true. It mirrors ui.Popover's look and dismissal behavior while adding
// edge-attached scale/fade enter and exit transitions (falling back to a
// pure fade under ReduceMotion).
func Popover(c *ui.Context, anchor ui.Element, open *bool, fn func()) ui.Element {
	if !*open {
		return ui.Element{}
	}
	t := style.PopoverTheme(c.Theme())
	return ui.PopoverBase(c, anchor, open, func(panel ui.Element) {
		panel.MinWidth(anchor.Bounds().W).AttachEdgeMargin(12).
			Margin(t.Space(1), 0, 0, 0).Padding(t.Space(1.5)).
			Radius(t.Radius+2).Background(t.Background).Border(1, t.Border).
			Shadow(0, 8, 24, 0, style.PopoverShadow(t)).
			AttachedOrigin().Transition(style.TransitionPopover())
		ui.Themed(c, t).Children(fn)
	})
}

// Modal shows fn in an animated dialog over a dimmed backdrop while *open is
// true, matching ui.Modal's styling, keyboard trapping, and Dismissed signal.
func Modal(c *ui.Context, open *bool, fn func()) ui.Element {
	if !*open {
		return ui.Element{}
	}
	t := c.Theme()
	return ui.DialogBase(c, open, func(back, panel ui.Element) {
		back.Background(style.BackdropOf(t)).Transition(style.TransitionBackdrop())
		panel.Padding(t.Space(5)).Gap(t.Space(3)).Radius(t.Space(2.5)).
			Background(t.Background).Border(1, style.Hairline(t)).
			Shadow(0, 10, 30, 0, style.ModalShadow(t)).
			Transition(style.TransitionModal())
		fn()
	})
}

// Chevron draws a 14px muted dropdown chevron that smoothly rotates 180° when
// open (snapping immediately under ReduceMotion).
func Chevron(c *ui.Context, open bool) ui.Element {
	t := c.Theme()
	ic := ui.Icon(c, IconChevron).Size(IconSM, IconSM).TextColor(t.TextMuted).Shrink(0)
	target := float32(0)
	if open {
		target = 180
	}
	deg := ic.AnimateTo("chevron-open", target, style.AnimMicro())
	if deg != 0 {
		ic.Transform(ui.Rotation(deg))
	}
	return ic
}
