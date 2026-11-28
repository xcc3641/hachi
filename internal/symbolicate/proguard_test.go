// Ported from crashlite internal/native/proguard_test.go @7ce0ebf (author: Hugo).

package symbolicate_test

import (
	"encoding/json"
	"testing"

	"github.com/xcc3641/hachi/internal/debugfiles"
	"github.com/xcc3641/hachi/internal/sentryevent"
	"github.com/xcc3641/hachi/internal/symbolicate"
	"github.com/xcc3641/hachi/internal/symbolicate/symtest"
)

const proguardUUID = "4e0bb91a-1c53-5d1c-88f8-ca92dbef3f47"

const sampleR8Mapping = `# compiler: R8
# compiler_version: 8.11.18
# min_api: 24
# {"id":"com.android.tools.r8.mapping","version":"2.2"}
com.example.shop.CheckoutRejectedException -> a:
# {"id":"sourceFile","fileName":"Checkout.kt"}
com.example.shop.DiscountRule -> b:
# {"id":"sourceFile","fileName":"DiscountRule.kt"}
com.example.shop.CheckoutCoordinator -> c:
# {"id":"sourceFile","fileName":"Checkout.kt"}
    int counter -> f
    # {"id":"com.android.tools.r8.synthesized"}
    1:5:void validateCoupon(java.lang.String):21:25 -> a
    6:12:void com.example.shop.DiscountRule.checkLimit(int):44:44 -> a
    6:12:void com.example.shop.PricingCalculator.compute(int):18 -> a
    6:12:void submitOrder(java.lang.String):32 -> a
    6:12:void submitOrderBridge(java.lang.Object):0 -> a
      # {"id":"com.android.tools.r8.synthesized"}
    13:18:java.lang.Object kotlin.collections.ArraysKt.firstOrNull(java.lang.Object[]):1400:1400 -> a
    13:18:void submitOrder(java.lang.String):35 -> a
    20:20:void submitOrder(java.lang.String):0:0 -> a
      # {"id":"com.android.tools.r8.outlineCallsite","positions":{"1":8,"2":15},"outline":"Ld;a()V"}
    0:65535:void cancelOrder(java.lang.String):90:90 -> b
com.example.shop.OutlineHelper -> d:
    1:2:void outline() -> a
      # {"id":"com.android.tools.r8.outline"}
com.example.shop.RewriteTarget -> e:
# {"id":"sourceFile","fileName":"RewriteTarget.kt"}
    4:4:void com.example.shop.Inlinee.boom():10:10 -> a
    4:4:void caller():55 -> a
      # {'id':'com.android.tools.r8.rewriteFrame','conditions':['throws(Ljava/lang/NullPointerException;)'],'actions':['removeInnerFrames(1)']}
com.example.shop.PricingCalculator -> f:
# {"id":"sourceFile","fileName":"Pricing.kt"}
`

type jvmOutFrame struct {
	Module   string         `json:"module"`
	Function string         `json:"function"`
	Filename string         `json:"filename"`
	AbsPath  string         `json:"abs_path"`
	Lineno   int            `json:"lineno"`
	InApp    bool           `json:"in_app"`
	Data     map[string]any `json:"data"`
}

func decodeJVMException(t testing.TB, payload []byte) (excModule, excType string, frames []jvmOutFrame) {
	t.Helper()
	var ev struct {
		Exception struct {
			Values []struct {
				Module     string `json:"module"`
				Type       string `json:"type"`
				Stacktrace struct {
					Frames []jvmOutFrame `json:"frames"`
				} `json:"stacktrace"`
			} `json:"values"`
		} `json:"exception"`
	}
	if err := json.Unmarshal(payload, &ev); err != nil {
		t.Fatal(err)
	}
	v := ev.Exception.Values[0]
	return v.Module, v.Type, v.Stacktrace.Frames
}

func putProguard(s *symtest.MemSource, uuid, mapping string) {
	s.PutString(project, uuid, debugfiles.KindProguard, mapping)
}

func TestRewriteProguardInlineExceptionAndSynthesized(t *testing.T) {
	store := &symtest.MemSource{}
	putProguard(store, proguardUUID, sampleR8Mapping)
	s := symbolicate.New(store, symbolicate.Options{})

	raw := `{
		"platform": "java",
		"release": "com.example.shop@1.0.0+1",
		"debug_meta": {"images": [{"type": "proguard", "uuid": "` + proguardUUID + `"}]},
		"exception": {"values": [{
			"type": "a",
			"value": "coupon rejected",
			"stacktrace": {"frames": [
				{"module": "android.os.Handler", "function": "dispatchMessage", "filename": "Handler.java", "lineno": 106, "in_app": false},
				{"module": "c", "function": "b", "filename": "SourceFile", "lineno": 77, "in_app": false},
				{"module": "c", "function": "a", "filename": "SourceFile", "lineno": 9, "in_app": false}
			]}
		}]}
	}`

	out, changed := rewrite(t, s, []byte(raw))
	if !changed {
		t.Fatal("expected ProGuard Rewrite to change payload")
	}
	// Second pass must be idempotent.
	if _, again := rewrite(t, s, out); again {
		t.Fatal("second Rewrite on already symbolicated JVM event should be a no-op")
	}

	excMod, excTyp, frames := decodeJVMException(t, out)
	if excMod != "com.example.shop" || excTyp != "CheckoutRejectedException" {
		t.Fatalf("exception = %s.%s, want com.example.shop.CheckoutRejectedException", excMod, excTyp)
	}

	// Expected caller-first order:
	// 0: android.os.Handler.dispatchMessage (untouched)
	// 1: com.example.shop.CheckoutCoordinator.cancelOrder (Checkout.kt:90 via catch-all 0:65535)
	// 2: com.example.shop.CheckoutCoordinator.submitOrder (Checkout.kt:32)  [outermost non-synthesized; bridge dropped]
	// 3: com.example.shop.PricingCalculator.compute (Pricing.kt:18, inlined=true)
	// 4: com.example.shop.DiscountRule.checkLimit (DiscountRule.kt:44, inlined=true)
	want := []struct {
		mod, fn, file string
		line          int
		inApp         bool
		inlined       bool
	}{
		{"android.os.Handler", "dispatchMessage", "Handler.java", 106, false, false},
		{"com.example.shop.CheckoutCoordinator", "cancelOrder", "Checkout.kt", 90, true, false},
		{"com.example.shop.CheckoutCoordinator", "submitOrder", "Checkout.kt", 32, true, false},
		{"com.example.shop.PricingCalculator", "compute", "Pricing.kt", 18, true, true},
		{"com.example.shop.DiscountRule", "checkLimit", "DiscountRule.kt", 44, true, true},
	}
	if len(frames) != len(want) {
		t.Fatalf("got %d frames, want %d:\n%+v", len(frames), len(want), frames)
	}
	for i, w := range want {
		f := frames[i]
		gotInlined, _ := f.Data["inlined"].(bool)
		if f.Module != w.mod || f.Function != w.fn || f.Filename != w.file || f.Lineno != w.line || f.InApp != w.inApp || gotInlined != w.inlined {
			t.Errorf("frame[%d] = %s.%s (%s:%d in_app=%v inlined=%v); want %s.%s (%s:%d in_app=%v inlined=%v)",
				i, f.Module, f.Function, f.Filename, f.Lineno, f.InApp, gotInlined,
				w.mod, w.fn, w.file, w.line, w.inApp, w.inlined)
		}
	}
}

func TestRewriteProguardOutlineRewriteAndInApp(t *testing.T) {
	store := &symtest.MemSource{}
	putProguard(store, proguardUUID, sampleR8Mapping)
	s := symbolicate.New(store, symbolicate.Options{})

	// Outline call at d.a:2 -> callsite c.a:20 -> position 15 ->
	// caller CheckoutCoordinator.submitOrder:35 (in_app=true) + inlined kotlin.collections.ArraysKt.firstOrNull:1400 (in_app=false).
	outlinePayload := `{
		"platform": "java",
		"release": "com.example.shop@1.0.0+1",
		"debug_meta": {"images": [{"type": "proguard", "uuid": "` + proguardUUID + `"}]},
		"exception": {"values": [{
			"module": "java.lang",
			"type": "IllegalStateException",
			"stacktrace": {"frames": [
				{"module": "c", "function": "a", "filename": "SourceFile", "lineno": 20},
				{"module": "d", "function": "a", "filename": "SourceFile", "lineno": 2}
			]}
		}]}
	}`
	out, changed := rewrite(t, s, []byte(outlinePayload))
	if !changed {
		t.Fatal("outline event not rewritten")
	}
	_, _, frames := decodeJVMException(t, out)
	if len(frames) != 2 {
		t.Fatalf("outline frames = %d (%+v), want 2", len(frames), frames)
	}
	if frames[0].Module != "com.example.shop.CheckoutCoordinator" || frames[0].Function != "submitOrder" || frames[0].Lineno != 35 || !frames[0].InApp {
		t.Fatalf("frame[0] = %+v", frames[0])
	}
	if frames[1].Module != "kotlin.collections.ArraysKt" || frames[1].Function != "firstOrNull" || frames[1].Lineno != 1400 || frames[1].InApp {
		t.Fatalf("frame[1] = %+v (expected kotlin.* in_app=false)", frames[1])
	}

	// rewriteFrame: NullPointerException drops Inlinee.boom and leaves caller:55.
	rewritePayload := `{
		"platform": "java",
		"debug_meta": {"images": [{"type": "proguard", "uuid": "` + proguardUUID + `"}]},
		"exception": {"values": [{
			"module": "java.lang",
			"type": "NullPointerException",
			"stacktrace": {"frames": [
				{"module": "e", "function": "a", "filename": "SourceFile", "lineno": 4}
			]}
		}]}
	}`
	out, changed = rewrite(t, s, []byte(rewritePayload))
	if !changed {
		t.Fatal("rewriteFrame event not rewritten")
	}
	_, _, frames = decodeJVMException(t, out)
	if len(frames) != 1 || frames[0].Function != "caller" || frames[0].Lineno != 55 {
		t.Fatalf("rewriteFrame result = %+v, want single caller:55 frame", frames)
	}
}

func TestRewriteProguardMissingThenLateUploadAndTouch(t *testing.T) {
	store := &symtest.TouchingSource{}
	s := symbolicate.New(store, symbolicate.Options{})

	raw := `{
		"platform": "java",
		"debug_meta": {"images": [{"type": "proguard", "uuid": "` + proguardUUID + `"}]},
		"exception": {"values": [{
			"type": "IllegalStateException",
			"stacktrace": {"frames": [
				{"module": "android.os.Looper", "function": "loop", "lineno": 200, "in_app": false},
				{"module": "c", "function": "a", "lineno": 3}
			]}
		}]}
	}`

	// Before upload: frames marked missing; second pass is a no-op.
	marked, changed := rewrite(t, s, []byte(raw))
	if !changed {
		t.Fatal("expected missing markers to be written")
	}
	_, _, frames := decodeJVMException(t, marked)
	if frames[1].Data["symbolicator_status"] != sentryevent.StatusMissing {
		t.Fatalf("frame[1] status = %v, want missing", frames[1].Data)
	}
	if _, again := rewrite(t, s, marked); again {
		t.Fatal("second pass while still missing should be a no-op")
	}

	// Late upload: read path symbolicates the previously marked event and records Touch.
	putProguard(&store.MemSource, proguardUUID, sampleR8Mapping)
	late, changed := rewrite(t, s, marked)
	if !changed {
		t.Fatal("expected late ProGuard mapping to symbolicate marked payload")
	}
	_, _, frames = decodeJVMException(t, late)
	if frames[1].Module != "com.example.shop.CheckoutCoordinator" || frames[1].Function != "validateCoupon" || frames[1].Lineno != 23 {
		t.Fatalf("late frame[1] = %+v, want validateCoupon:23", frames[1])
	}
	if frames[0].Data["symbolicator_status"] != nil {
		t.Fatalf("unmapped SDK frame kept stale status: %+v", frames[0].Data)
	}

	// Repeated lookups hit cache and only touch once.
	for range 4 {
		rewrite(t, s, []byte(raw))
	}
	wantTouch := project.SentryProject + "/" + proguardUUID + "/proguard"
	if got := store.Touches(); len(got) != 1 || got[0] != wantTouch {
		t.Fatalf("touches = %v, want [%s]", got, wantTouch)
	}
}
