package agent

import (
	"context"
	"iter"
	"strings"

	"github.com/Autumn-27/norma/llm"
)

// trimStaleThinking returns a request view with reasoning (thinking) blocks
// removed from every assistant message except the most recent one.
//
// Thinking is scratchpad: earlier turns' reasoning is not fed back into the
// model, so replaying it on every request is wasted upload at best and billed
// input tokens at worst (gateways differ on whether they count it — the
// current DeepSeek gateway strips it, others bill it verbatim). The latest
// assistant message keeps its thinking because thinking-mode tool loops echo
// back the reasoning that produced the pending tool calls (strict providers
// reject a tool_calls turn without it). The caller's slice and blocks are
// never mutated; the full history stays intact in memory and in the
// transcript.
func trimStaleThinking(msgs []llm.Message) []llm.Message {
	last := lastAssistantIndex(msgs)
	if last < 0 {
		return msgs
	}
	changed := false
	for i := 0; i < last; i++ {
		if msgs[i].Role == llm.RoleAssistant && hasThinking(msgs[i]) {
			changed = true
			break
		}
	}
	if !changed {
		return msgs
	}
	out := make([]llm.Message, 0, len(msgs))
	for i, m := range msgs {
		if i >= last || m.Role != llm.RoleAssistant || !hasThinking(m) {
			out = append(out, m)
			continue
		}
		blocks := make([]llm.ContentBlock, 0, len(m.Content))
		for _, b := range m.Content {
			if b.Type != llm.BlockThinking {
				blocks = append(blocks, b)
			}
		}
		// A thinking-only turn keeps its slot with no blocks left; the OpenAI
		// adapter renders an empty assistant turn as a "…" placeholder, so
		// user/assistant alternation survives without replaying the reasoning.
		m.Content = blocks
		out = append(out, m)
	}
	return out
}

func lastAssistantIndex(msgs []llm.Message) int {
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role == llm.RoleAssistant {
			return i
		}
	}
	return -1
}

func hasThinking(m llm.Message) bool {
	for _, b := range m.Content {
		if b.Type == llm.BlockThinking {
			return true
		}
	}
	return false
}

// staleThinkingProvider decorates an llm.Provider so every request carries only
// the latest assistant turn's reasoning (see trimStaleThinking). It is attached
// only to the OpenAI chat-completions provider — the wire format that replays
// reasoning_content verbatim and gets billed for it on every turn — and it sits
// below every caller (worker, planner, main agent, chat, compaction summarizer,
// noa), so it works regardless of which context manager is active.
type staleThinkingProvider struct{ inner llm.Provider }

func withStaleThinkingTrim(p llm.Provider) llm.Provider {
	if p == nil {
		return nil
	}
	return &staleThinkingProvider{inner: p}
}

func (p *staleThinkingProvider) Stream(ctx context.Context, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	req.Messages = trimStaleThinking(req.Messages)
	return p.inner.Stream(ctx, req)
}

func (p *staleThinkingProvider) Complete(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	req.Messages = trimStaleThinking(req.Messages)
	return p.inner.Complete(ctx, req)
}

// chineseOutputGuardProvider decorates an llm.Provider so every request carries
// the resident Chinese-output rule even when the caller builds its own system
// prompt (auxiliary completions, third-party wrappers). renderSystem already
// appends the same block, so the two must not stack.
type chineseOutputGuardProvider struct{ inner llm.Provider }

func withChineseOutputGuard(p llm.Provider) llm.Provider {
	if p == nil {
		return nil
	}
	return &chineseOutputGuardProvider{inner: p}
}

func (p *chineseOutputGuardProvider) Stream(ctx context.Context, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	return p.inner.Stream(ctx, ensureChineseOutput(req))
}

func (p *chineseOutputGuardProvider) Complete(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	return p.inner.Complete(ctx, ensureChineseOutput(req))
}

// ensureChineseOutput adds the language rule to a request that does not carry
// it yet. Off → the request passes through untouched.
func ensureChineseOutput(req llm.CompletionRequest) llm.CompletionRequest {
	block := chineseOutputConstraint()
	if block == "" {
		return req
	}
	for _, s := range req.System {
		if strings.Contains(s, chineseOutputBlock) {
			return req
		}
	}
	// 不动 DynamicBoundary：在末尾追加不改变既有缓存前缀的下标语义。
	req.System = append(append([]string(nil), req.System...), block)
	return req
}
