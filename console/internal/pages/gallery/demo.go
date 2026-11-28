package gallery

import (
	"fmt"
	"time"

	"github.com/xcc3641/hachi/console/internal/widgets"
)

// The 100,000-row table and the stack view of the M0-6 spike.

// eventRow is one row of the fake event stream. Rows are computed from
// their index, so 100,000 of them cost no memory.
type eventRow struct {
	Time, Name, User, Platform, Version, Props string
}

var (
	eventNames = []string{"app_open", "editor_open", "clip_add", "export_start", "export_done", "share_tap", "paywall_view", "purchase", "settings_open", "template_pick"}
	versions   = []string{"2.4.1", "2.4.0", "2.3.9", "2.5.0-beta.2"}
	screens    = []string{"home", "editor", "export", "paywall", "settings", "templates"}
)

func splitmix(x uint64) uint64 {
	x += 0x9e3779b97f4a7c15
	x = (x ^ (x >> 30)) * 0xbf58476d1ce4e5b9
	x = (x ^ (x >> 27)) * 0x94d049bb133111eb
	return x ^ (x >> 31)
}

func eventAt(i int) eventRow {
	h := splitmix(uint64(i))
	t := base.Add(24*time.Hour - time.Duration(i)*2700*time.Millisecond - time.Duration(h%1000)*time.Millisecond)
	platform := "iOS"
	if h>>10%5 >= 3 {
		platform = "Android"
	}
	name := eventNames[h>>14%uint64(len(eventNames))]
	props := fmt.Sprintf(`{"screen":"%s","duration_ms":%d}`, screens[h>>20%uint64(len(screens))], h>>24%9000)
	if name == "purchase" {
		props = fmt.Sprintf(`{"product":"pro_yearly","price":%d,"currency":"JPY"}`, 3000+h>>24%5*1000)
	}
	return eventRow{
		Time:     t.Format("2006-01-02 15:04:05.000"),
		Name:     name,
		User:     fmt.Sprintf("u_%08x", uint32(h>>32)%0x3fffff),
		Platform: platform,
		Version:  versions[h>>40%uint64(len(versions))],
		Props:    props,
	}
}

const eventRows = 100_000

// crash is a realistic Dart / Flutter crash for the stack view.
var crashTitle = "_TypeError"
var crashMessage = "type 'Null' is not a subtype of type 'TimelineClip' in type cast"

var crashFrames = func() []widgets.Frame {
	app := func(fn, file string, line, col int) widgets.Frame {
		return widgets.Frame{Function: fn, File: "package:clipapp/" + file, Line: line, Column: col, InApp: true}
	}
	sys := func(fn, file string, line, col int) widgets.Frame {
		return widgets.Frame{Function: fn, File: file, Line: line, Column: col}
	}
	return []widgets.Frame{
		app("TimelineController.clipAt", "editor/timeline/timeline_controller.dart", 214, 37),
		app("TimelineController.splitAtPlayhead", "editor/timeline/timeline_controller.dart", 388, 18),
		app("_EditorToolbarState._onSplit", "editor/toolbar/editor_toolbar.dart", 142, 22),
		sys("_InkResponseState.handleTap", "package:flutter/src/material/ink_well.dart", 1176, 21),
		sys("GestureRecognizer.invokeCallback", "package:flutter/src/gestures/recognizer.dart", 351, 24),
		sys("TapGestureRecognizer.handleTapUp", "package:flutter/src/gestures/tap.dart", 656, 11),
		sys("BaseTapGestureRecognizer._checkUp", "package:flutter/src/gestures/tap.dart", 313, 5),
		sys("BaseTapGestureRecognizer.handlePrimaryPointer", "package:flutter/src/gestures/tap.dart", 246, 7),
		sys("PrimaryPointerGestureRecognizer.handleEvent", "package:flutter/src/gestures/recognizer.dart", 706, 9),
		sys("PointerRouter._dispatch", "package:flutter/src/gestures/pointer_router.dart", 97, 12),
		sys("PointerRouter._dispatchEventToRoutes.<anonymous closure>", "package:flutter/src/gestures/pointer_router.dart", 143, 9),
		sys("_LinkedHashMapMixin.forEach", "dart:collection-patch/compact_hash.dart", 633, 13),
		sys("PointerRouter._dispatchEventToRoutes", "package:flutter/src/gestures/pointer_router.dart", 141, 18),
		sys("PointerRouter.route", "package:flutter/src/gestures/pointer_router.dart", 127, 7),
		sys("GestureBinding.handleEvent", "package:flutter/src/gestures/binding.dart", 501, 19),
		sys("GestureBinding.dispatchEvent", "package:flutter/src/gestures/binding.dart", 481, 22),
		sys("RendererBinding.dispatchEvent", "package:flutter/src/rendering/binding.dart", 450, 11),
		sys("GestureBinding._handlePointerEventImmediately", "package:flutter/src/gestures/binding.dart", 426, 7),
		sys("GestureBinding.handlePointerEvent", "package:flutter/src/gestures/binding.dart", 389, 5),
		sys("GestureBinding._flushPointerEventQueue", "package:flutter/src/gestures/binding.dart", 336, 7),
		sys("GestureBinding._handlePointerDataPacket", "package:flutter/src/gestures/binding.dart", 305, 9),
		sys("_invoke1", "dart:ui/hooks.dart", 328, 13),
		sys("PlatformDispatcher._dispatchPointerDataPacket", "dart:ui/platform_dispatcher.dart", 442, 5),
		sys("_dispatchPointerDataPacket", "dart:ui/hooks.dart", 262, 31),
		app("ClipRepository.load", "data/clip_repository.dart", 77, 14),
		app("ClipRepository.restoreDraft", "data/clip_repository.dart", 121, 9),
		sys("_rootRunUnary", "dart:async/zone.dart", 1422, 47),
		sys("_CustomZone.runUnary", "dart:async/zone.dart", 1323, 19),
		sys("_FutureListener.handleValue", "dart:async/future_impl.dart", 162, 18),
		sys("Future._propagateToListeners.handleValueCallback", "dart:async/future_impl.dart", 846, 45),
		sys("Future._propagateToListeners", "dart:async/future_impl.dart", 875, 13),
		sys("Future._completeWithValue", "dart:async/future_impl.dart", 647, 5),
		sys("_AsyncAwaitCompleter.complete", "dart:async-patch/async_patch.dart", 50, 11),
		sys("_completeOnAsyncReturn", "dart:async-patch/async_patch.dart", 310, 13),
		app("DraftStore.read", "data/draft_store.dart", 58, 3),
		sys("_rootRunUnary", "dart:async/zone.dart", 1422, 47),
		sys("_CustomZone.runUnary", "dart:async/zone.dart", 1323, 19),
		sys("_FutureListener.handleValue", "dart:async/future_impl.dart", 162, 18),
		sys("Future._propagateToListeners", "dart:async/future_impl.dart", 875, 13),
		sys("Future._completeWithValue", "dart:async/future_impl.dart", 647, 5),
		sys("Future._asyncCompleteWithValue.<anonymous closure>", "dart:async/future_impl.dart", 721, 7),
		sys("_microtaskLoop", "dart:async/schedule_microtask.dart", 40, 21),
		sys("_startMicrotaskLoop", "dart:async/schedule_microtask.dart", 49, 5),
		app("main.<anonymous closure>", "main.dart", 31, 5),
	}
}()
