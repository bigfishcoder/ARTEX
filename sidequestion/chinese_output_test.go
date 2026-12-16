package sidequestion

import (
	"strings"
	"testing"
)

func TestBuildRequestCarriesChineseRuleOnlyWhenEnabled(t *testing.T) {
	old := ChineseOutput
	t.Cleanup(func() { ChineseOutput = old })

	snap := Snapshot{Request: fixture(), Model: Model{WindowTokens: 100000}}

	ChineseOutput = nil
	off, err := BuildRequest(snap, nil, "进度？")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(off.Messages[len(off.Messages)-1].Text(), "简体中文") {
		t.Fatalf("disabled rule leaked into question: %q", off.Messages[len(off.Messages)-1].Text())
	}

	rule := "\n\n语言：思考过程与回答一律使用简体中文；代码、命令、URL、工具名与材料原文保持原样。"
	ChineseOutput = func() string { return rule }
	on, err := BuildRequest(snap, nil, "进度？")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(on.Messages[len(on.Messages)-1].Text(), rule) {
		t.Fatalf("enabled rule missing from question: %q", on.Messages[len(on.Messages)-1].Text())
	}
	// 摘要指令本身也带中文要求，保证旁路压缩后的历史也是中文。
	if !strings.Contains(summaryInstruction, "简体中文") {
		t.Fatalf("summaryInstruction must require Chinese output")
	}
}
