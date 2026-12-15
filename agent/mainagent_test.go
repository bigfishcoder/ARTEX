package agent

import (
	"strings"
	"testing"
)

// TestMainAgentPromptNoPoll guards the guideline that the main agent ends its turn
// right after dispatching intents instead of sleep-polling for a free worker slot.
func TestMainAgentPromptNoPoll(t *testing.T) {
	for _, want := range []string{"下发完就结束本轮", "不要用 sleep", "get_worker_output"} {
		if !strings.Contains(mainAgentDefaultTmpl, want) {
			t.Errorf("mainAgentDefaultTmpl missing %q", want)
		}
	}
}

// TestMainAgentBaseToolsExcludeSleep ensures the SDK sleep tool is dropped from the
// main agent's base tool set while the other default tools stay available.
func TestMainAgentBaseToolsExcludeSleep(t *testing.T) {
	base := withoutToolNames(guardedDefaultTools(), "sleep")
	hasBash := false
	for _, tool := range base {
		if tool.Name() == "sleep" {
			t.Fatal("sleep tool must not be offered to mainagent")
		}
		if tool.Name() == "Bash" {
			hasBash = true
		}
	}
	if !hasBash {
		t.Fatal("Bash should remain in mainagent base tools")
	}
}
