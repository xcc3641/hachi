package grouping

import (
	"fmt"
	"strings"
	"testing"
)

// terminateGracefully is a MetricKit crash message as the app sends it
// (captureMessage of "MetricKit crash: " + terminationReason).
func terminateGracefully(pid int, cpu, app string) string {
	return fmt.Sprintf("MetricKit crash: <RBSTerminateContext| domain:10 code:0x8BADF00D explanation:[app<com.example.app>:%d] Failed to terminate gracefully after 5.0s\n"+
		"ProcessVisibility: Unknown\nProcessState: Running\nWatchdogEvent: process-exit\nWatchdogVisibility: Foreground\n"+
		"WatchdogCPUStatistics: (\n\"Elapsed total CPU time (seconds): %s (user 9.340, system 6.700), 45%% CPU\",\n\"Elapsed application CPU time (seconds): %s, 0%% CPU\"\n)\n"+
		"ThermalInfo: (\n\"Thermal Level:   5\",\n\"Thermal State:   serious\"\n) reportType:CrashLog maxTerminationResistance:Interactive>", pid, cpu, app)
}

func sceneUpdate(uuid string, pid int, visibility, thermal string) string {
	return fmt.Sprintf("MetricKit crash: <RBSTerminateContext| domain:10 code:0x8BADF00D explanation:scene-update watchdog transgression: app<com.example.app(%s)>:%d exhausted real (wall clock) time allowance of 10.00 seconds\n"+
		"ProcessVisibility: %s\nProcessState: Running\nWatchdogEvent: scene-update\nWatchdogVisibility: Background\n"+
		"WatchdogCPUStatistics: (\n\"Elapsed total CPU time (seconds): 23.230 (user 14.570, system 8.660), 39%% CPU\",\n\"Elapsed application CPU time (seconds): 0.055, 0%% CPU\"\n)\n"+
		"ThermalInfo: (\n\"Thermal Level:   %s\",\n\"Thermal State:   nominal\"\n) reportType:CrashLog maxTerminationResistance:Interactive>", uuid, pid, visibility, thermal)
}

func msg(s string) Input {
	return Input{Message: Message{Formatted: s}, Tags: map[string]string{"metrickit": "crash"}}
}

func TestMetricKitTerminateGroupsAcrossProcesses(t *testing.T) {
	a := Compute(msg(terminateGracefully(33645, "16.040", "0.015")))
	b := Compute(msg(terminateGracefully(33711, "11.350", "0.054")))
	c := Compute(msg(terminateGracefully(33694, "3.290", "0.012")))
	if a.Fingerprint != b.Fingerprint || a.Fingerprint != c.Fingerprint {
		t.Fatalf("same watchdog kill split by pid / CPU stats: %v", []string{a.Fingerprint, b.Fingerprint, c.Fingerprint})
	}
	if want := "MetricKit crash: 0x8BADF00D Failed to terminate gracefully after 5.0s"; a.Title != want {
		t.Fatalf("title %q, want %q", a.Title, want)
	}
	if a.Variant != VariantMessage {
		t.Fatalf("variant %s", a.Variant)
	}
}

func TestMetricKitSceneWatchdogGroupsAcrossScenes(t *testing.T) {
	a := Compute(msg(sceneUpdate("11111111-2222-4333-8444-555555555555", 686, "Background", "0")))
	b := Compute(msg(sceneUpdate("AAAAAAAA-BBBB-4CCC-8DDD-EEEEEEEEEEEE", 14200, "Foreground", "3")))
	if a.Fingerprint != b.Fingerprint {
		t.Fatalf("scene-update watchdog split by scene UUID / pid: %v vs %v", a.Components, b.Components)
	}
	if want := "MetricKit crash: 0x8BADF00D scene-update watchdog transgression: exhausted real (wall clock) time allowance of 10.00 seconds"; a.Title != want {
		t.Fatalf("title %q, want %q", a.Title, want)
	}
	other := Compute(msg(terminateGracefully(33645, "16.040", "0.015")))
	if a.Fingerprint == other.Fingerprint {
		t.Fatal("scene-update watchdog merged with failed-to-terminate")
	}
}

func TestMetricKitKeepsCodeDomainAndReason(t *testing.T) {
	base := terminateGracefully(1, "1.0", "0.1")
	variants := map[string]string{
		"code":   "code:0xDEAD10CC",
		"domain": "domain:15",
	}
	fpBase := fp(msg(base))
	for name, repl := range variants {
		from := map[string]string{"code": "code:0x8BADF00D", "domain": "domain:10"}[name]
		s := replaceOnce(t, base, from, repl)
		if fp(msg(s)) == fpBase {
			t.Errorf("different %s merged", name)
		}
	}
	reason := replaceOnce(t, base, "Failed to terminate gracefully", "Failed to launch")
	if fp(msg(reason)) == fpBase {
		t.Error("different explanation merged")
	}
	// Code case does not matter.
	lower := replaceOnce(t, base, "code:0x8BADF00D", "code:0x8badf00d")
	if fp(msg(lower)) != fpBase {
		t.Error("code case split")
	}
}

func TestMetricKitAllowanceNumbersDoNotSplit(t *testing.T) {
	a := sceneUpdate("11111111-2222-4333-8444-555555555555", 1, "Background", "0")
	b := replaceOnce(t, a, "10.00 seconds", "9.97 seconds")
	if fp(msg(a)) != fp(msg(b)) {
		t.Fatal("allowance timing split the watchdog")
	}
}

func TestMetricKitHangGroupsAcrossDurations(t *testing.T) {
	a := Compute(msg("MetricKit hang 3.52 sec"))
	b := Compute(msg("MetricKit hang 12 sec"))
	if a.Fingerprint != b.Fingerprint || a.Title != "MetricKit hang" {
		t.Fatalf("hangs split: %q %q", a.Title, b.Title)
	}
	if a.Fingerprint == Compute(msg("MetricKit crash (type 1, code 0, signal 11)")).Fingerprint {
		t.Fatal("hang merged with a crash")
	}
}

func TestOtherMessagesUnchanged(t *testing.T) {
	// Signal crashes keep their numbers; plain messages keep their ids.
	if fp(msg("MetricKit crash (type 1, code 0, signal 11)")) == fp(msg("MetricKit crash (type 1, code 0, signal 6)")) {
		t.Fatal("different signals merged")
	}
	in := Input{Message: Message{Formatted: "MetricKit hangover"}}
	if got := Compute(in).Components; len(got) != 1 || got[0] != "message:MetricKit hangover" {
		t.Fatalf("components %v", got)
	}
}

func replaceOnce(t *testing.T, s, from, to string) string {
	t.Helper()
	if !strings.Contains(s, from) {
		t.Fatalf("%q not in message", from)
	}
	return strings.Replace(s, from, to, 1)
}
