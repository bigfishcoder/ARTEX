package agent

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	actool "github.com/Autumn-27/norma/tool"
)

// workerRoster mirrors the default SDK tools worker hands to agentcore (see
// defaultToolsExcept in execute): Bash, Read, Write, Edit, LS, sleep.
func workerRoster() []actool.CoreTool {
	return defaultToolsExcept("MultiEdit", "Glob", "Grep")
}

func TestWorkerDeferBuiltins(t *testing.T) {
	t.Setenv("AGENT_CORE_DISABLE_BACKGROUND_TASKS", "")
	roster := workerRoster()
	unlock := actool.NewUnlockSet()
	def := workerDeferBuiltins(DeferredInfo{Deferred: []string{"mcp__x__y"}, GlobalNames: []string{"mcp__x__y"}, Unlock: unlock}, roster)
	want := workerDeferredToolNames(roster)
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
	again := workerDeferBuiltins(def, roster)
	if len(again.Deferred) != len(def.Deferred) || len(again.GlobalNames) != len(def.GlobalNames) {
		t.Fatalf("not idempotent: %d→%d / %d→%d", len(def.Deferred), len(again.Deferred), len(def.GlobalNames), len(again.GlobalNames))
	}
	// nil UnlockSet 不 panic（SDK 会用全部 DeferredTools 自行 seed）。
	_ = workerDeferBuiltins(DeferredInfo{}, roster)
}

func TestWorkerDeferBuiltinsSystem(t *testing.T) {
	t.Setenv("AGENT_CORE_DISABLE_BACKGROUND_TASKS", "")
	roster := workerRoster()
	sysText := "SYS"
	sys, boundary := deferredSystem(sysText, workerDeferBuiltins(DeferredInfo{}, roster))
	if len(sys) != 2 || sys[0] != sysText {
		t.Fatalf("expected [SYS, block], got %v", sys)
	}
	if !strings.Contains(sys[1], "<available-deferred-tools>") {
		t.Fatalf("block missing <available-deferred-tools>:\n%s", sys[1])
	}
	for _, n := range workerDeferredToolNames(roster) {
		if !strings.Contains(sys[1], "\n"+n+"\n") {
			t.Fatalf("block missing deferred name %s:\n%s", n, sys[1])
		}
	}
	if boundary != len(sys) {
		t.Fatalf("boundary=%d want %d (whole prompt cached)", boundary, len(sys))
	}
}

func TestWorkerDeferredToolNames(t *testing.T) {
	roster := workerRoster()
	t.Setenv("AGENT_CORE_DISABLE_BACKGROUND_TASKS", "1")
	off := workerDeferredToolNames(roster)
	if len(off) != 5 {
		t.Fatalf("disabled background tasks → want 5 names, got %v", off)
	}
	for _, n := range []string{"LS", "sleep", "Edit", "TodoWrite", "WebFetch"} {
		if !slices.Contains(off, n) {
			t.Fatalf("missing %s in %v", n, off)
		}
	}
	for _, n := range sdkBackgroundTaskToolNames {
		if slices.Contains(off, n) {
			t.Fatalf("%s must be absent when background tasks are disabled: %v", n, off)
		}
	}
	t.Setenv("AGENT_CORE_DISABLE_BACKGROUND_TASKS", "")
	on := workerDeferredToolNames(roster)
	for _, n := range []string{"LS", "sleep", "Edit", "TodoWrite", "WebFetch", "TaskOutput", "TaskStop", "TaskList", "Monitor"} {
		if !slices.Contains(on, n) {
			t.Fatalf("missing %s in %v", n, on)
		}
	}
}

// A roster tool missing from the resolved tools slice (e.g. dropped by DB
// binding) must not be listed as deferred — otherwise the prompt block names a
// tool no session can resolve. Non-candidate roster tools stay undeferred.
func TestWorkerDeferredRosterFiltered(t *testing.T) {
	t.Setenv("AGENT_CORE_DISABLE_BACKGROUND_TASKS", "")
	// Roster with Edit dropped: Bash/Read/Write/LS/sleep remain.
	var roster []actool.CoreTool
	for _, td := range workerRoster() {
		if td.Name() != "Edit" {
			roster = append(roster, td)
		}
	}
	names := workerDeferredToolNames(roster)
	if slices.Contains(names, "Edit") {
		t.Fatalf("Edit absent from roster yet deferral persists: %v", names)
	}
	for _, n := range []string{"Bash", "Read", "Write"} {
		if slices.Contains(names, n) {
			t.Fatalf("core tool %s must not be deferred: %v", n, names)
		}
	}
	for _, n := range []string{"LS", "sleep", "TodoWrite", "WebFetch"} {
		if !slices.Contains(names, n) {
			t.Fatalf("missing %s in %v", n, names)
		}
	}
}

// When the SDK cannot initialize its per-session task manager (probed through
// the same constructor the SDK uses), agentcore.NewSession does not register
// TaskOutput/TaskStop/TaskList/Monitor; the deferred list must omit them
// instead of listing four unresolvable names.
func TestWorkerDeferredNoDanglingTaskTools(t *testing.T) {
	t.Setenv("AGENT_CORE_DISABLE_BACKGROUND_TASKS", "")
	roster := workerRoster()
	if !sdkTaskToolsReady() {
		t.Fatal("fresh temp dir: sdkTaskToolsReady() should be true")
	}
	if got := workerDeferredToolNames(roster); len(got) != 9 {
		t.Fatalf("want 9 deferred names, got %v", got)
	}
	// Point TempDir at a plain file so tool.NewManager's MkdirAll fails.
	blocker := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(blocker, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TEMP", blocker)
	t.Setenv("TMP", blocker)
	t.Setenv("TMPDIR", blocker)
	if _, err := actool.NewManager("sdk-parity"); err == nil {
		t.Fatal("expected tool.NewManager to fail when TempDir is a file")
	}
	got := workerDeferredToolNames(roster)
	for _, n := range sdkBackgroundTaskToolNames {
		if slices.Contains(got, n) {
			t.Fatalf("dangling deferred name %s: %v", n, got)
		}
	}
	for _, n := range []string{"LS", "sleep", "Edit", "TodoWrite", "WebFetch"} {
		if !slices.Contains(got, n) {
			t.Fatalf("missing %s in %v", n, got)
		}
	}
}
