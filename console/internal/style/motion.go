package style

import (
	"time"

	"github.com/egoist/mygo/ui"
)

// Motion durations: crisp, restrained, interruptible, and native to macOS.
// See docs/console-design.md §3.10 for the full specification.
const (
	DurationMicro   = 130 * time.Millisecond // hover, active highlight, border/opacity micro-states
	DurationTooltip = 140 * time.Millisecond // chart tooltip & lightweight hint enter
	DurationTipExit = 100 * time.Millisecond // chart tooltip exit
	DurationPopover = 180 * time.Millisecond // dropdowns, popovers, content reveal, tab switch
	DurationPopExit = 130 * time.Millisecond // dropdowns, popovers, banners exit
	DurationPage    = 200 * time.Millisecond // router page switches, modal enter
	DurationModExit = 140 * time.Millisecond // modal exit
	DurationChart   = 300 * time.Millisecond // chart data morphing & initial growth
	DurationPulse   = 1400 * time.Millisecond
)

// AnimMicro is the curve for interactive state changes (hover, selection,
// chevron rotation, tooltip gliding). Respects ReduceMotion automatically.
func AnimMicro() ui.Animation {
	return ui.Animation{Duration: DurationMicro, Ease: ui.EaseOut}
}

// AnimMicroFade is a non-positional opacity/fade micro-animation that still
// animates softly when ReduceMotion is enabled.
func AnimMicroFade() ui.Animation {
	return ui.Animation{Duration: DurationMicro, Ease: ui.EaseOut, NonMotion: true}
}

// AnimPage is the curve for router page transitions.
func AnimPage() ui.Animation {
	return ui.Animation{Duration: DurationPage, Ease: ui.EaseOut}
}

// AnimChart is the curve for chart value interpolation and bar/meter widths.
func AnimChart() ui.Animation {
	return ui.Animation{Duration: DurationChart, Ease: ui.EaseOut}
}

// TransitionHover smoothly animates background, border, and shadow changes on
// hover/selected controls (non-positional, so it remains active under ReduceMotion).
func TransitionHover() ui.ElementTransition {
	return ui.ElementTransition{
		Duration: DurationMicro,
		Ease:     ui.EaseOut,
		Colors:   true,
		Shadows:  true,
	}
}

// TransitionReveal fades content in with a subtle upward lift (4 DIPs) when
// appearing inside an existing container (loading -> data, tab switch, detail
// card). Under ReduceMotion, mygo strips Y movement and keeps a clean fade.
func TransitionReveal() ui.ElementTransition {
	return ui.ElementTransition{
		Duration:     DurationPopover,
		Ease:         ui.EaseOut,
		ExitDuration: DurationPopExit,
		ExitEase:     ui.EaseIn,
		Enter:        &ui.Motion{Y: 4},
	}
}

// TransitionPopover animates dropdowns and popovers from their attached edge.
// Flip mirrors the Y slide when a popover opens above its anchor; under
// ReduceMotion, scale and translation collapse into an in-place fade.
func TransitionPopover() ui.ElementTransition {
	return ui.ElementTransition{
		Duration:     DurationPopover,
		Ease:         ui.EaseOut,
		ExitDuration: DurationPopExit,
		ExitEase:     ui.EaseIn,
		Enter:        &ui.Motion{Y: -4, Scale: 0.97, Flip: true},
		Exit:         &ui.Motion{Y: -4, Scale: 0.97, Flip: true},
	}
}

// TransitionBackdrop fades a modal's scrim in and out.
func TransitionBackdrop() ui.ElementTransition {
	return ui.ElementTransition{
		Duration:     DurationPage,
		Ease:         ui.EaseOut,
		ExitDuration: DurationModExit,
		ExitEase:     ui.EaseIn,
		Enter:        &ui.Motion{},
		Exit:         &ui.Motion{},
	}
}

// TransitionModal enters a dialog with a subtle scale + lift and exits faster.
func TransitionModal() ui.ElementTransition {
	return ui.ElementTransition{
		Duration:     DurationPage,
		Ease:         ui.EaseOut,
		ExitDuration: DurationModExit,
		ExitEase:     ui.EaseIn,
		Enter:        &ui.Motion{Y: 6, Scale: 0.97},
		Exit:         &ui.Motion{Y: 4, Scale: 0.98},
	}
}

// TransitionTooltip animates chart hover tooltips in and out cleanly.
func TransitionTooltip() ui.ElementTransition {
	return ui.ElementTransition{
		Duration:     DurationTooltip,
		Ease:         ui.EaseOut,
		ExitDuration: DurationTipExit,
		ExitEase:     ui.EaseIn,
		Enter:        &ui.Motion{Y: 4, Scale: 0.98},
		Exit:         &ui.Motion{Y: 4, Scale: 0.98},
	}
}

// TransitionCollapse smoothly reveals rows, banners, filter conditions, and
// folded stack groups without zero-height clipping on frame 0 (never blocking
// input), and collapses them cleanly on exit. Under ReduceMotion, mygo strips
// motion and completes the exit collapse immediately.
func TransitionCollapse() ui.ElementTransition {
	return ui.ElementTransition{
		Duration:     DurationPopover,
		Ease:         ui.EaseOut,
		ExitDuration: DurationPopExit,
		ExitEase:     ui.EaseIn,
		Enter:        &ui.Motion{Y: -4},
		Exit:         &ui.Motion{Collapse: true},
	}
}

// TransitionChip smoothly enters and exits horizontal filter chips.
func TransitionChip() ui.ElementTransition {
	return ui.ElementTransition{
		Duration:     DurationMicro,
		Ease:         ui.EaseOut,
		ExitDuration: DurationTipExit,
		ExitEase:     ui.EaseIn,
		Enter:        &ui.Motion{Scale: 0.92},
		Exit:         &ui.Motion{Scale: 0.92},
	}
}

// SkeletonPulse applies a quiet breathing opacity pulse to a loading
// placeholder block. Under ReduceMotion it rests at full opacity.
func SkeletonPulse(el ui.Element) ui.Element {
	op := el.Keyframes("skeleton-pulse", []ui.Keyframe{
		{At: 0, Value: 1.0},
		{At: DurationPulse / 2, Value: 0.48, Ease: ui.EaseInOut},
		{At: DurationPulse, Value: 1.0, Ease: ui.EaseInOut},
	}, ui.KeyframeOptions{Repeat: ui.RepeatForever})
	return el.Opacity(op)
}
