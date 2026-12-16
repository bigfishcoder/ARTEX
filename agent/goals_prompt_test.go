package agent

import (
	"strings"
	"testing"
)

func TestGoalsPromptRequiresVerbatimGoalText(t *testing.T) {
	for _, want := range []string{"text 必须原样使用任务目标原文", "不得把「任务描述」里的域名", "add_task_scope 登记"} {
		if !strings.Contains(goalsDefaultTmpl, want) {
			t.Fatalf("goals prompt missing verbatim-text rule fragment %q", want)
		}
	}
}
