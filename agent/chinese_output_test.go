package agent

import (
	"context"
	"strings"
	"testing"

	"github.com/Autumn-27/norma/llm"
)

func saveChineseGlobals(t *testing.T) {
	t.Helper()
	oldOverride := PromptOverride
	oldAlignment := AlignmentEnabled
	oldOpsec := OpsecEnabled
	oldChinese := ChineseOutputEnabled
	t.Cleanup(func() {
		PromptOverride = oldOverride
		AlignmentEnabled = oldAlignment
		OpsecEnabled = oldOpsec
		ChineseOutputEnabled = oldChinese
	})
}

func TestChineseOutputOffByDefault(t *testing.T) {
	saveChineseGlobals(t)
	PromptOverride = nil
	AlignmentEnabled = nil
	OpsecEnabled = nil
	ChineseOutputEnabled = nil

	got := renderSystem("planner", "DEFAULT", PlannerVars{Goal: "g"})
	if got != "DEFAULT" {
		t.Fatalf("nil switch should leave prompt unchanged, got %q", got)
	}
	if strings.Contains(got, chineseOutputBlock) {
		t.Fatalf("chinese block must not be injected when nil")
	}
}

func TestChineseOutputAppendedAfterOpsecAndNotRemovable(t *testing.T) {
	saveChineseGlobals(t)
	AlignmentEnabled = func() bool { return true }
	OpsecEnabled = func() bool { return true }
	ChineseOutputEnabled = func() bool { return true }
	// 模板渲染失败（worker 没有 {{.Goal}}）会回退到内置默认正文，这里只验尾部顺序。
	PromptOverride = func(string) (string, bool) { return "自定义正文", true }

	got := renderSystem("worker", "DEFAULT", WorkerVars{})
	if n := strings.Count(got, chineseOutputBlock); n != 1 {
		t.Fatalf("chinese block count = %d, want 1", n)
	}
	want := "自定义正文\n\n" + alignmentPromptBlock + "\n\n" + opsecPromptBlock + "\n\n" + chineseOutputBlock
	if got != want {
		t.Fatalf("tail ordering mismatch:\n got %q\nwant %q", got, want)
	}
}

func TestEnsureChineseOutputAddsOnlyWhenMissing(t *testing.T) {
	saveChineseGlobals(t)
	ChineseOutputEnabled = func() bool { return true }

	req := llm.CompletionRequest{System: []string{"既有系统提示"}, Messages: []llm.Message{llm.UserText("hi")}}
	out := ensureChineseOutput(req)
	if len(out.System) != 2 || out.System[1] != "\n\n"+chineseOutputBlock {
		t.Fatalf("system not appended: %#v", out.System)
	}
	if len(req.System) != 1 {
		t.Fatalf("input request mutated: %#v", req.System)
	}
	again := ensureChineseOutput(out)
	if len(again.System) != 2 {
		t.Fatalf("block duplicated: %#v", again.System)
	}
	empty := ensureChineseOutput(llm.CompletionRequest{})
	if len(empty.System) != 1 {
		t.Fatalf("empty system should get block: %#v", empty.System)
	}

	ChineseOutputEnabled = func() bool { return false }
	off := ensureChineseOutput(req)
	if len(off.System) != 1 {
		t.Fatalf("disabled must pass through untouched: %#v", off.System)
	}
}

func TestChineseOutputGuardProvider(t *testing.T) {
	saveChineseGlobals(t)
	ChineseOutputEnabled = func() bool { return true }
	inner := &captureProvider{}
	p := withChineseOutputGuard(inner)

	req := llm.CompletionRequest{Messages: []llm.Message{llm.UserText("q")}}
	for range p.Stream(context.Background(), req) {
	}
	if len(inner.reqs) != 1 || len(inner.reqs[0].System) != 1 || !strings.Contains(inner.reqs[0].System[0], chineseOutputBlock) {
		t.Fatalf("stream request missing chinese block: %#v", inner.reqs)
	}
	if len(req.System) != 0 {
		t.Fatalf("caller request mutated: %#v", req.System)
	}
	_, _, _, err := p.Complete(context.Background(), req)
	if err != nil || len(inner.reqs) != 2 || len(inner.reqs[1].System) != 1 {
		t.Fatalf("complete request missing chinese block: err=%v reqs=%#v", err, inner.reqs)
	}
}
