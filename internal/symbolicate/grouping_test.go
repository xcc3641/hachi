// Ported from crashlite internal/issues/crashlite_native_internal_test.go @7ce0ebf (author: Hugo).
//
// crashlite's version computes the grouper's fingerprint (upstream code that
// hachi does not have; grouping is M3-3). Here the same scenarios assert the
// inputs that fingerprint is built from: the in-app function chain of
// symbolicated frames, and the (debug_id, relative_addr) chain of missing
// ones.

package symbolicate_test

import (
	"strings"
	"testing"

	"github.com/xcc3641/hachi/internal/debugfiles"
	"github.com/xcc3641/hachi/internal/sentryevent"
	"github.com/xcc3641/hachi/internal/symbolicate"
	"github.com/xcc3641/hachi/internal/symbolicate/symtest"
)

func androidCrash(typ, value string, shift uint64) symtest.Event {
	return symtest.Event{Stack: "android_arm64_stack.txt", ImageType: "elf", DebugID: androidDebug, Type: typ, Value: value, Shift: shift}
}

func process(t *testing.T, s *symbolicate.Symbolicator, ev *sentryevent.Event) (*sentryevent.Event, symbolicate.Result) {
	t.Helper()
	res, err := s.Process(t.Context(), project, ev)
	if err != nil {
		t.Fatal(err)
	}
	return ev, res
}

// inAppChain is "module.function" (or function) of the in-app frames of the
// raised exception, oldest first.
func inAppChain(ev *sentryevent.Event) string {
	exc := ev.Exceptions()
	var keys []string
	for _, f := range exc[len(exc)-1].Stacktrace.Frames {
		if f.InApp == nil || !*f.InApp {
			continue
		}
		k := f.Function
		if f.Module != "" {
			k = f.Module + "." + f.Function
		}
		keys = append(keys, k)
	}
	return strings.Join(keys, ">")
}

// missingChain is the debug id plus the relative addresses of missing frames.
func missingChain(ev *sentryevent.Event) string {
	exc := ev.Exceptions()
	var addrs []string
	id := ""
	for _, f := range exc[len(exc)-1].Stacktrace.Frames {
		if f.Status() != sentryevent.StatusMissing || f.Data.RelativeAddr == "" {
			continue
		}
		addrs = append(addrs, f.Data.RelativeAddr)
		if id == "" {
			id = f.Data.DebugID
		}
	}
	return id + "|" + strings.Join(addrs, ">")
}

func TestSymbolicatedDartFramesGroupAcrossBuildsAndMessages(t *testing.T) {
	store := &symtest.MemSource{}
	symtest.PutSymbols(t, store, project, androidDebug, debugfiles.KindDartELF, "app.android-arm64.symbols.gz")
	s := symbolicate.New(store, symbolicate.Options{})

	// Same bug: different messages, ASLR bases and obfuscated type names.
	a, _ := process(t, s, androidCrash("Dz", "Bad state: total too large: 18", 0).Parsed(t))
	b, _ := process(t, s, androidCrash("Dz", "Bad state: total too large: 942", 0x7000).Parsed(t))
	c, _ := process(t, s, androidCrash("qL", "Bad state: total too large: 3", 0x3000).Parsed(t))
	want := "main.<anonymous closure>>triggerCrash>PaymentProcessor.computeTotal>PaymentProcessor.validateTotal"
	for _, ev := range []*sentryevent.Event{a, b, c} {
		if got := inAppChain(ev); got != want {
			t.Fatalf("in-app chain = %q, want %q", got, want)
		}
	}
	other, _ := process(t, s, symtest.Event{Stack: "android_synthetic_stack.txt", ImageType: "elf", DebugID: androidDebug, Type: "Dz", Value: "x"}.Parsed(t))
	if inAppChain(other) == want {
		t.Fatal("a different stack got the same in-app chain")
	}
	// Every native frame carries relative_addr, which is what tells the
	// grouper to use the native key rather than the type.
	for _, f := range a.Exceptions()[0].Stacktrace.Frames {
		if f.Data == nil || f.Data.RelativeAddr == "" || f.Status() != sentryevent.StatusSymbolicated {
			t.Fatalf("frame without native bookkeeping: %+v", f)
		}
	}
}

func TestMissingSymbolsAreStablePerBuild(t *testing.T) {
	s := symbolicate.New(&symtest.MemSource{}, symbolicate.Options{})
	a, res := process(t, s, androidCrash("Dz", "Bad state: total too large: 18", 0).Parsed(t))
	b, _ := process(t, s, androidCrash("Dz", "Bad state: total too large: 942", 0x5000).Parsed(t))
	if missingChain(a) != missingChain(b) || !strings.HasPrefix(missingChain(a), androidDebug+"|0x") {
		t.Fatalf("unsymbolicated events of one build split on message or load address: %q vs %q", missingChain(a), missingChain(b))
	}
	if len(res.Images) != 1 || res.Images[0].Status != symbolicate.ImageMissing || res.Images[0].Frames == 0 {
		t.Fatalf("result = %+v", res)
	}
	other := androidCrash("Dz", "Bad state: total too large: 18", 0)
	other.DebugID = "11111111-2222-3333-4444-555555555555"
	if c, _ := process(t, s, other.Parsed(t)); missingChain(c) == missingChain(a) {
		t.Fatal("different builds must not share an address-based key")
	}
}

func TestOrdinaryEventsCarryNoNativeBookkeeping(t *testing.T) {
	s := symbolicate.New(&symtest.MemSource{}, symbolicate.Options{})
	ev, res := process(t, s, symtest.MustParse(t, []byte(`{"exception":{"values":[{"type":"StateError","value":"x","stacktrace":{"frames":[{"function":"main","in_app":true}]}}]}}`)))
	if res.Changed || ev.Exceptions()[0].Stacktrace.Frames[0].Data != nil {
		t.Fatal("ordinary Dart event treated as native")
	}
}

func TestProguardGroupingAcrossObfuscatedBuilds(t *testing.T) {
	store := &symtest.MemSource{}
	const (
		uuidBuild1 = "11111111-2222-5333-8444-555555555551"
		uuidBuild2 = "11111111-2222-5333-8444-555555555552"
	)
	store.PutString(project, uuidBuild1, debugfiles.KindProguard, "# compiler: R8\ncom.example.shop.CheckoutRejectedException -> a:\ncom.example.shop.Checkout -> b:\n    1:10:void submitOrder():30:39 -> a\n    1:10:void onClick():12 -> a\n")
	store.PutString(project, uuidBuild2, debugfiles.KindProguard, "# compiler: R8\ncom.example.shop.CheckoutRejectedException -> z:\ncom.example.shop.Checkout -> y:\n    5:15:void submitOrder():30:40 -> x\n    5:15:void onClick():12 -> x\n")
	s := symbolicate.New(store, symbolicate.Options{})

	ev1 := `{"platform":"java","release":"com.example.shop@1.0.0+1","debug_meta":{"images":[{"type":"proguard","uuid":"` + uuidBuild1 + `"}]},"exception":{"values":[{"type":"a","value":"order #1 failed","stacktrace":{"frames":[{"module":"android.os.Handler","function":"dispatchMessage","lineno":106,"in_app":false},{"module":"b","function":"a","lineno":4,"in_app":false}]}}]}}`
	ev2 := `{"platform":"java","release":"com.example.shop@1.0.1+2","debug_meta":{"images":[{"type":"proguard","uuid":"` + uuidBuild2 + `"}]},"exception":{"values":[{"type":"z","value":"order #999 failed","stacktrace":{"frames":[{"module":"android.os.Handler","function":"dispatchMessage","lineno":106,"in_app":false},{"module":"y","function":"x","lineno":9,"in_app":false}]}}]}}`

	keyOf := func(raw string) string {
		ev, res := process(t, s, symtest.MustParse(t, []byte(raw)))
		if !res.Changed {
			t.Fatal("proguard payload not rewritten")
		}
		for _, f := range ev.Exceptions()[0].Stacktrace.Frames {
			if f.Data != nil && f.Data.RelativeAddr != "" {
				t.Fatal("JVM frames must not carry relative_addr (they group by class/method, not the native key)")
			}
		}
		return ev.Exceptions()[0].Type + "|" + inAppChain(ev)
	}
	k1, k2 := keyOf(ev1), keyOf(ev2)
	if k1 != k2 {
		t.Fatalf("same bug across two obfuscated builds: %s vs %s", k1, k2)
	}
	if want := "CheckoutRejectedException|com.example.shop.Checkout.onClick>com.example.shop.Checkout.submitOrder"; k1 != want {
		t.Fatalf("key = %s, want %s", k1, want)
	}
}
