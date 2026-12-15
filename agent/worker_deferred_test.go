package agent

import (
	"slices"
	"strings"
	"testing"

	actool "github.com/Autumn-27/norma/tool"
)

func TestWorkerDeferBuiltins(t *testing.T) {
	t.Setenv("AGENT_CORE_DISABLE_BACKGROUND_TASKS", "")
	unlock := actool.NewUnlockSet()
	def := workerDeferBuiltins(DeferredInfo{Deferred: []string{"mcp__x__y"}, GlobalNames: []string{"mcp__x__y"}, Unlock: unlock})
	want := workerDeferredToolNames()
	if len(want) != 9 {
		t.Fatalf("expected 9 deferred names, got %v", want)
	}
	for _, n := range want {
		if !slices.Contains(def.Deferred, n) {
			t.Fatalf("Deferred missing %s: %v", n, def.Deferred)
		}
		if !slices.Contains(def.GlobalNames, n) {
			t.Fatalf("GlobalNames missing %s: %v", n, def.GlobalNames)
		}
		if !unlock.Has(n) {
			t.Fatalf("UnlockSet missing %s", n)
		}
	}
	if !slices.Contains(def.Deferred, "mcp__x__y") || !slices.Contains(def.GlobalNames, "mcp__x__y") {
		t.Fatalf("existing names must be kept: %v / %v", def.Deferred, def.GlobalNames)
	}
	// 幂等：第二次调用不追加重复项。
	again := workerDeferBuiltins(def)
	if len(again.Deferred) != len(def.Deferred) || len(again.GlobalNames) != len(def.GlobalNames) {
		t.Fatalf("not idempotent: %d→%d / %d→%d", len(def.Deferred), len(again.Deferred), len(def.GlobalNames), len(again.GlobalNames))
	}
	// nil UnlockSet 不 panic（SDK 会用全部 DeferredTools 自行 seed）。
	_ = workerDeferBuiltins(DeferredInfo{})
}

func TestWorkerDeferBuiltinsSystem(t *testing.T) {
	t.Setenv("AGENT_CORE_DISABLE_BACKGROUND_TASKS", "")
	sysText := "SYS"
	sys, boundary := deferredSystem(sysText, workerDeferBuiltins(DeferredInfo{}))
	if len(sys) != 2 || sys[0] != sysText {
		t.Fatalf("expected [SYS, block], got %v", sys)
	}
	if !strings.Contains(sys[1], "<available-deferred-tools>") {
		t.Fatalf("block missing <available-deferred-tools>:\n%s", sys[1])
	}
	for _, n := range workerDeferredToolNames() {
		if !strings.Contains(sys[1], "\n"+n+"\n") {
			t.Fatalf("block missing deferred name %s:\n%s", n, sys[1])
		}
	}
	if boundary != len(sys) {
		t.Fatalf("boundary=%d want %d (whole prompt cached)", boundary, len(sys))
	}
}

func TestWorkerDeferredToolNames(t *testing.T) {
	t.Setenv("AGENT_CORE_DISABLE_BACKGROUND_TASKS", "1")
	off := workerDeferredToolNames()
	if len(off) != 5 {
		t.Fatalf("disabled background tasks → want 5 names, got %v", off)
	}
	for _, n := range []string{"LS", "sleep", "Edit", "TodoWrite", "WebFetch"} {
		if !slices.Contains(off, n) {
			t.Fatalf("missing %s in %v", n, off)
		}
	}
	for _, n := range []string{"TaskOutput", "TaskStop", "TaskList", "Monitor"} {
		if slices.Contains(off, n) {
			t.Fatalf("%s must be absent when background tasks are disabled: %v", n, off)
		}
	}
	t.Setenv("AGENT_CORE_DISABLE_BACKGROUND_TASKS", "")
	on := workerDeferredToolNames()
	for _, n := range []string{"LS", "sleep", "Edit", "TodoWrite", "WebFetch", "TaskOutput", "TaskStop", "TaskList", "Monitor"} {
		if !slices.Contains(on, n) {
			t.Fatalf("missing %s in %v", n, on)
		}
	}
}
