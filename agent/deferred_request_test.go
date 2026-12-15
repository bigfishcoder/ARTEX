package agent

import (
	"context"
	"encoding/json"
	"iter"
	"strings"
	"testing"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/norma/agentcore"
	"github.com/Autumn-27/norma/llm"
	"github.com/Autumn-27/norma/permission"
	"github.com/Autumn-27/norma/tool"
)

// recordingProvider captures every CompletionRequest the SDK sends to the model
// provider so tests can assert what the model actually sees.
type recordingProvider struct {
	captureUsageProvider
	reqs []llm.CompletionRequest
}

func (p *recordingProvider) Stream(ctx context.Context, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	p.reqs = append(p.reqs, req)
	return p.captureUsageProvider.Stream(ctx, req)
}

// End-to-end through agentcore: a deferred tool's schema must be absent from
// every model-facing request (req.Tools), the two access meta-tools must be
// present, and the deferred tool must still run via ExecuteExtraTool.
func TestModelRequestsOmitDeferredSchemas(t *testing.T) {
	turn := 0
	fake := captureUsageProvider{stream: func(_ context.Context, yield func(llm.StreamEvent, error) bool) {
		turn++
		events := []llm.StreamEvent{{Type: llm.SETextDelta, Text: "done"}, {Type: llm.SEMessageDelta, StopReason: "end_turn"}}
		if turn == 1 {
			events = []llm.StreamEvent{
				{Type: llm.SEToolUseStart, ToolID: "call-1", ToolName: tool.ExecuteExtraToolName},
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
	provider := &recordingProvider{captureUsageProvider: fake}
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
	if len(provider.reqs) < 2 {
		t.Fatalf("want ≥2 model requests (tool turn + final), got %d", len(provider.reqs))
	}
	for i, req := range provider.reqs {
		names := make(map[string]bool, len(req.Tools))
		for _, s := range req.Tools {
			names[s.Name] = true
		}
		if names["echo"] {
			t.Fatalf("request #%d exposes deferred schema echo: %v", i, names)
		}
		for _, want := range []string{tool.SearchExtraToolsName, tool.ExecuteExtraToolName} {
			if !names[want] {
				t.Fatalf("request #%d missing meta tool %s: %v", i, want, names)
			}
		}
	}
	// The deferred tool still executed through ExecuteExtraTool.
	ran := false
	for _, a := range acts {
		if a.Kind == "tool_result" && a.Tool == "echo" && !a.IsError && strings.Contains(a.Detail, `echo:{"msg":"hi"}`) {
			ran = true
		}
	}
	if !ran {
		t.Fatalf("deferred echo did not run via ExecuteExtraTool: %+v", acts)
	}
}
