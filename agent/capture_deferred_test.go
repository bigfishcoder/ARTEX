package agent

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/norma/agentcore"
	"github.com/Autumn-27/norma/llm"
	"github.com/Autumn-27/norma/permission"
	"github.com/Autumn-27/norma/tool"
)

// A deferred tool invoked through ExecuteExtraTool must surface in the activity
// records under its real name and params, not the wrapper.
func TestCaptureUnwrapsDeferredToolCall(t *testing.T) {
	turn := 0
	provider := captureUsageProvider{stream: func(_ context.Context, yield func(llm.StreamEvent, error) bool) {
		turn++
		events := []llm.StreamEvent{{Type: llm.SETextDelta, Text: "done"}, {Type: llm.SEMessageDelta, StopReason: "end_turn"}}
		if turn == 1 {
			events = []llm.StreamEvent{
				{Type: llm.SEToolUseStart, ToolID: "call-1", ToolName: "ExecuteExtraTool"},
				{Type: llm.SEToolInputJSON, Text: `{"tool_name":"echo","params":{"msg":"hi"}}`},
				{Type: llm.SEMessageDelta, StopReason: "tool_use"},
			}
		}
		for _, ev := range events {
			if !yield(ev, nil) {
				return
			}
		}
	}}
	echo := tool.Build(tool.Spec{
		Name: "echo",
		Schema: map[string]any{
			"type":       "object",
			"properties": map[string]any{"msg": map[string]any{"type": "string"}},
			"required":   []any{"msg"},
		},
		Run: func(_ context.Context, in json.RawMessage, _ *tool.ToolContext) (tool.Result, error) {
			return tool.Text("echo:" + string(in)), nil
		},
	})
	var acts []db.Activity
	_, _, err := captureRun(context.Background(), agentcore.Options{
		Provider:       provider,
		Tools:          []tool.CoreTool{echo},
		DeferredTools:  []string{"echo"},
		PermissionMode: permission.ModeBypass,
		MaxTurns:       2,
	}, "hi", func(a db.Activity) { acts = append(acts, a) })
	if err != nil {
		t.Fatal(err)
	}
	var uses []db.Activity
	for _, a := range acts {
		if a.Tool == "ExecuteExtraTool" {
			t.Fatalf("wrapper name leaked into activity: %+v", a)
		}
		if a.Kind == "tool_use" {
			uses = append(uses, a)
		}
	}
	if len(uses) != 1 || uses[0].Tool != "echo" || uses[0].Detail != `{"msg":"hi"}` {
		t.Fatalf("tool_use activity not unwrapped: %+v", uses)
	}
	for _, a := range acts {
		if a.Kind == "tool_result" && a.Tool != "echo" {
			t.Fatalf("tool_result should be labelled echo: %+v", a)
		}
	}
}
