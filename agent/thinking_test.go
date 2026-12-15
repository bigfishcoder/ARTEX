package agent

import (
	"context"
	"io"
	"iter"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Autumn-27/norma/llm"
)

func thinkingTurn(id, think string) llm.Message {
	return llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{
		{Type: llm.BlockThinking, Thinking: think},
		{Type: llm.BlockText, Text: "calling " + id},
		{Type: llm.BlockToolUse, ID: id, Name: "Bash", Input: []byte(`{"command":"id"}`)},
	}}
}

func toolResultTurn(id string) llm.Message {
	return llm.Message{Role: llm.RoleUser, Content: []llm.ContentBlock{
		llm.ToolResultText(id, "uid=0(root)", false),
	}}
}

func TestTrimStaleThinkingKeepsLatestOnly(t *testing.T) {
	msgs := []llm.Message{
		llm.UserText("task"),
		thinkingTurn("c1", "old reasoning one"),
		toolResultTurn("c1"),
		thinkingTurn("c2", "old reasoning two"),
		toolResultTurn("c2"),
		thinkingTurn("c3", "latest reasoning"),
		toolResultTurn("c3"),
	}
	got := trimStaleThinking(msgs)
	if len(got) != len(msgs) {
		t.Fatalf("message count changed: %d -> %d", len(msgs), len(got))
	}
	for i, m := range got {
		if m.Role != llm.RoleAssistant {
			continue
		}
		wantThinking := i == len(msgs)-2 // only the latest assistant message keeps it
		if hasThinking(m) != wantThinking {
			t.Fatalf("msg %d: hasThinking=%v, want %v", i, hasThinking(m), wantThinking)
		}
		if len(m.ToolUses()) != 1 {
			t.Fatalf("msg %d: tool_use dropped: %+v", i, m.Content)
		}
	}
	// Input history must stay intact (the transcript and resume rely on it).
	for i, m := range msgs {
		if m.Role == llm.RoleAssistant && !hasThinking(m) {
			t.Fatalf("input mutated at msg %d", i)
		}
	}
}

func TestTrimStaleThinkingNoop(t *testing.T) {
	msgs := []llm.Message{
		llm.UserText("task"),
		thinkingTurn("c1", "only reasoning"),
		toolResultTurn("c1"),
	}
	got := trimStaleThinking(msgs)
	if len(got) != len(msgs) || !hasThinking(got[1]) {
		t.Fatalf("latest reasoning must be kept: %+v", got)
	}
	plain := []llm.Message{llm.UserText("a"), llm.UserText("b")}
	if got := trimStaleThinking(plain); len(got) != 2 {
		t.Fatalf("no-assistant history changed: %+v", got)
	}
}

func TestTrimStaleThinkingEmptiesThinkingOnlyTurn(t *testing.T) {
	msgs := []llm.Message{
		llm.UserText("task"),
		{Role: llm.RoleAssistant, Content: []llm.ContentBlock{{Type: llm.BlockThinking, Thinking: "only"}}},
		llm.UserText("next"),
		thinkingTurn("c1", "latest"),
		toolResultTurn("c1"),
	}
	got := trimStaleThinking(msgs)
	if len(got) != len(msgs) {
		t.Fatalf("message count changed: %d -> %d", len(msgs), len(got))
	}
	if len(got[1].Content) != 0 {
		t.Fatalf("stale thinking-only turn kept content: %+v", got[1].Content)
	}
	if !hasThinking(got[3]) {
		t.Fatalf("latest reasoning was stripped: %+v", got[3].Content)
	}
	if !hasThinking(msgs[1]) {
		t.Fatalf("input mutated: %+v", msgs[1].Content)
	}
}

type captureProvider struct {
	reqs []llm.CompletionRequest
}

func (p *captureProvider) Stream(ctx context.Context, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	p.reqs = append(p.reqs, req)
	return func(yield func(llm.StreamEvent, error) bool) {
		yield(llm.StreamEvent{Type: llm.SEMessageStop}, nil)
	}
}

func (p *captureProvider) Complete(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	p.reqs = append(p.reqs, req)
	return llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock("ok")}}, "end_turn", llm.Usage{}, nil
}

func TestStaleThinkingProviderTrimsBothPaths(t *testing.T) {
	inner := &captureProvider{}
	prov := withStaleThinkingTrim(inner)
	msgs := []llm.Message{
		llm.UserText("task"),
		thinkingTurn("c1", "stale"),
		toolResultTurn("c1"),
		thinkingTurn("c2", "fresh"),
		toolResultTurn("c2"),
	}
	for range prov.Stream(context.Background(), llm.CompletionRequest{Messages: msgs}) {
	}
	if _, _, _, err := prov.Complete(context.Background(), llm.CompletionRequest{Messages: msgs}); err != nil {
		t.Fatal(err)
	}
	if len(inner.reqs) != 2 {
		t.Fatalf("inner calls = %d, want 2", len(inner.reqs))
	}
	for k, req := range inner.reqs {
		if hasThinking(req.Messages[1]) {
			t.Fatalf("req %d: stale reasoning reached provider", k)
		}
		if !hasThinking(req.Messages[3]) {
			t.Fatalf("req %d: latest reasoning was stripped", k)
		}
	}
}

// End-to-end on the wire: the OpenAI request body must not carry earlier
// turns' reasoning_content, while the latest assistant turn keeps its own.
func TestProviderWireDropsStaleReasoning(t *testing.T) {
	var body string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		body = string(b)
		w.Header().Set("content-type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`)
	}))
	defer srv.Close()

	cfg := Config{Format: llm.FormatOpenAI, BaseURL: srv.URL, APIKey: "k", Model: "m", ThinkingType: "enabled", Stream: true}
	client := srv.Client()
	client.Transport = http.DefaultTransport
	prov, err := cfg.newProvider(client, nil)
	if err != nil {
		t.Fatalf("provider: %v", err)
	}
	msgs := []llm.Message{
		llm.UserText("task"),
		{Role: llm.RoleAssistant, Content: []llm.ContentBlock{{Type: llm.BlockThinking, Thinking: "only stale secret"}}},
		llm.UserText("continue"),
		thinkingTurn("c1", "stale reasoning"),
		toolResultTurn("c1"),
		thinkingTurn("c2", "fresh reasoning"),
		toolResultTurn("c2"),
	}
	if _, _, _, err := prov.Complete(context.Background(), llm.CompletionRequest{Messages: msgs}); err != nil {
		t.Fatalf("complete: %v", err)
	}
	if strings.Contains(body, "only stale secret") {
		t.Fatalf("stale thinking-only turn reached the wire: %s", body)
	}
	if strings.Contains(body, "stale reasoning") {
		t.Fatalf("stale reasoning reached the wire: %s", body)
	}
	if !strings.Contains(body, "fresh reasoning") {
		t.Fatalf("latest reasoning missing from the wire: %s", body)
	}
}

// Only the OpenAI chat-completions provider is wrapped: Anthropic and Responses
// do not replay reasoning text, and Gemini reuses thinking blocks for thought
// signatures that function-call replay depends on.
func TestStaleThinkingTrimOnlyOnOpenAI(t *testing.T) {
	t.Setenv("ARTEX_TRIM_STALE_THINKING", "")
	for _, tc := range []struct {
		format llm.Format
		wrap   bool
	}{
		{llm.FormatOpenAI, true},
		{llm.FormatAnthropic, false},
		{llm.FormatOpenAIResponses, false},
		{FormatGemini, false},
	} {
		cfg := Config{Format: tc.format, BaseURL: "http://127.0.0.1:1", APIKey: "k", Model: "m"}
		prov, err := cfg.newProvider(&http.Client{}, nil)
		if err != nil {
			t.Fatalf("%s: %v", tc.format, err)
		}
		_, wrapped := prov.(*staleThinkingProvider)
		if wrapped != tc.wrap {
			t.Fatalf("%s: wrapped=%v, want %v", tc.format, wrapped, tc.wrap)
		}
	}
}

// Escape hatch: a strict gateway that demands original reasoning_content can
// turn the trim off without a code change.
func TestStaleThinkingTrimCanBeDisabled(t *testing.T) {
	t.Setenv("ARTEX_TRIM_STALE_THINKING", "0")
	cfg := Config{Format: llm.FormatOpenAI, BaseURL: "http://127.0.0.1:1", APIKey: "k", Model: "m"}
	prov, err := cfg.newProvider(&http.Client{}, nil)
	if err != nil {
		t.Fatalf("provider: %v", err)
	}
	if _, wrapped := prov.(*staleThinkingProvider); wrapped {
		t.Fatal("ARTEX_TRIM_STALE_THINKING=0 must disable the wrapper")
	}
}
