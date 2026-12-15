package agent

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"iter"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/Autumn-27/norma/llm"
)

// Stale tool results are the dominant re-sent payload of a long worker run:
// every turn replays the whole history, so an old Bash/Read output is billed
// again on every following turn until the session ends. The provider-level
// trim keeps the last few turns verbatim (that is the work in progress), and
// cuts older results down to a head+tail slice so the command and its verdict
// stay visible. The full text is parked once under <runDir>/.th/ and named in
// the stub, so the agent can still Read it when a detail matters.
//
// The same idea applies to three other replayed blocks:
//   - old tool_use inputs (long Bash scripts) keep the tool name and the head
//     of the arguments plus a pointer to the archived full JSON;
//   - very old tool results shrink further by age tier (still head+tail);
//   - the launch overview message (the worker's only global situational view)
//     is folded after a few turns into a compact digest + pointer to the full
//     snapshot under <runDir>/.th/.
const (
	staleToolKeepTurns = 5    // assistant turns whose tool results stay verbatim
	staleToolCapChars  = 1000 // age 6..15: older results keep head+tail
	staleToolHeadChars = 500
	staleToolTailChars = 500

	staleToolMidCapChars  = 400 // age 16..30
	staleToolMidHeadChars = 250
	staleToolMidTailChars = 150

	staleToolOldCapChars  = 250 // age > 30
	staleToolOldHeadChars = 150
	staleToolOldTailChars = 100

	staleToolUseCapChars = 160 // per-string cap for old tool_use arguments
	overviewFoldTurns    = 5   // keep the launch overview verbatim for this many turns
	overviewDigestItems  = 20  // open intents kept in the folded overview digest
)

// trailingNoaRefRE matches the noa ref tag appended to a message body. The tag
// must survive truncation or noa can no longer address the message for Compress.
var trailingNoaRefRE = regexp.MustCompile(`(?s)(\n<noa-ref\s+id="m\d{5}"[^>]*/>)\s*$`)
var overviewArchiveNameRE = regexp.MustCompile(`^[0-9a-f]{12}\.json$`)

// staleToolTrim holds the knobs for trimStaleToolResults. archive maps a full
// tool result to a path the agent can Read later; archiveJSON does the same for
// a full tool_use input. A nil writer or empty path keeps the original content.
type staleToolTrim struct {
	keepTurns   int
	capChars    int
	headChars   int
	tailChars   int
	useCapChars int
	archive     func(string) string
	archiveJSON func(string) string
}

func defaultStaleToolTrim(archive, archiveJSON func(string) string) staleToolTrim {
	return staleToolTrim{
		keepTurns:   staleToolKeepTurns,
		capChars:    staleToolCapChars,
		headChars:   staleToolHeadChars,
		tailChars:   staleToolTailChars,
		useCapChars: staleToolUseCapChars,
		archive:     archive,
		archiveJSON: archiveJSON,
	}
}

// trimStaleToolResults returns a request view with tool results and tool_use
// arguments older than keepTurns assistant turns cut down. The caller's
// messages and blocks are never mutated; full history stays intact in memory
// and in the transcript.
func trimStaleToolResults(msgs []llm.Message, opt staleToolTrim) []llm.Message {
	if opt.capChars <= 0 || opt.keepTurns < 0 {
		return msgs
	}
	totalAssistants := 0
	for _, m := range msgs {
		if m.Role == llm.RoleAssistant {
			totalAssistants++
		}
	}
	if totalAssistants == 0 {
		return msgs
	}
	seen := 0
	changed := false
	out := make([]llm.Message, len(msgs))
	copy(out, msgs)
	for i, m := range msgs {
		if m.Role == llm.RoleAssistant {
			seen++
			age := totalAssistants - seen + 1
			if age <= opt.keepTurns {
				continue
			}
			var blocks []llm.ContentBlock
			for j, b := range m.Content {
				if b.Type != llm.BlockToolUse {
					continue
				}
				nb, ok := opt.trimToolUse(b)
				if !ok {
					continue
				}
				if blocks == nil {
					blocks = append([]llm.ContentBlock(nil), m.Content...)
				}
				blocks[j] = nb
			}
			if blocks != nil {
				out[i] = llm.Message{Role: m.Role, Content: blocks}
				changed = true
			}
			continue
		}
		// A tool result sits right after the assistant turn that issued the
		// call; age 1 is the most recent completed turn.
		age := totalAssistants - seen + 1
		if age <= opt.keepTurns {
			continue
		}
		capChars, headChars, tailChars := opt.tierFor(age)
		var blocks []llm.ContentBlock
		for j, b := range m.Content {
			if b.Type != llm.BlockToolResult {
				continue
			}
			nb, ok := opt.trimToolResult(b, capChars, headChars, tailChars)
			if !ok {
				continue
			}
			if blocks == nil {
				blocks = append([]llm.ContentBlock(nil), m.Content...)
			}
			blocks[j] = nb
		}
		if blocks != nil {
			out[i] = llm.Message{Role: m.Role, Content: blocks}
			changed = true
		}
	}
	if !changed {
		return msgs
	}
	return out
}

// tierFor picks the head+tail budget for a stale tool result by age. Older
// results keep less inline but always retain a tail (exit status / verdict)
// and a pointer to the archived full text.
func (o staleToolTrim) tierFor(age int) (capChars, headChars, tailChars int) {
	switch {
	case age <= 15:
		return o.capChars, o.headChars, o.tailChars
	case age <= 30:
		return staleToolMidCapChars, staleToolMidHeadChars, staleToolMidTailChars
	default:
		return staleToolOldCapChars, staleToolOldHeadChars, staleToolOldTailChars
	}
}

func (o staleToolTrim) trimToolResult(b llm.ContentBlock, capChars, headChars, tailChars int) (llm.ContentBlock, bool) {
	changed := false
	content := make([]llm.ContentBlock, len(b.Content))
	copy(content, b.Content)
	for k, c := range content {
		if c.Type != llm.BlockText {
			continue
		}
		if t := o.trimText(c.Text, capChars, headChars, tailChars); t != c.Text {
			content[k] = llm.ContentBlock{Type: llm.BlockText, Text: t}
			changed = true
		}
	}
	if !changed {
		return b, false
	}
	b.Content = content
	return b, true
}

func (o staleToolTrim) trimText(s string, capChars, headChars, tailChars int) string {
	tag := ""
	body := s
	if m := trailingNoaRefRE.FindStringSubmatch(s); m != nil {
		tag = m[1]
		body = s[:len(s)-len(m[0])]
	}
	r := []rune(body)
	if len(r) <= capChars || headChars+tailChars >= len(r) {
		return s
	}
	if headChars < 0 {
		headChars = 0
	}
	if tailChars < 0 {
		tailChars = 0
	}
	if o.archive == nil {
		return s
	}
	p := o.archive(body)
	if p == "" {
		return s
	}
	head := string(r[:headChars])
	tail := string(r[len(r)-tailChars:])
	marker := fmt.Sprintf("\n…[+%d chars; full: %s]…\n", len(r), p)
	return head + marker + tail + tag
}

// trimToolUse cuts long string arguments of an old tool_use (typically a Bash
// script) to useCapChars runes and appends a pointer to the archived full JSON.
// The result stays valid JSON, and recent turns are never touched by the
// caller. Unparseable inputs are left alone.
func (o staleToolTrim) trimToolUse(b llm.ContentBlock) (llm.ContentBlock, bool) {
	if o.useCapChars <= 0 || len(b.Input) == 0 {
		return b, false
	}
	raw := string(b.Input)
	if len([]rune(raw)) <= o.useCapChars+80 {
		return b, false
	}
	var v any
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&v); err != nil {
		return b, false
	}
	trimmed, changed := truncateJSONStrings(v, o.useCapChars)
	m, ok := trimmed.(map[string]any)
	if !changed || !ok || o.archiveJSON == nil {
		return b, false
	}
	pointer := o.archiveJSON(raw)
	if pointer == "" {
		return b, false
	}
	m["_trimmed"] = "旧工具参数已截断，完整 JSON 见 " + pointer
	nb, err := json.Marshal(trimmed)
	if err != nil || len(nb) >= len(b.Input) {
		return b, false
	}
	b.Input = nb
	return b, true
}

func truncateJSONStrings(v any, cap int) (any, bool) {
	switch x := v.(type) {
	case string:
		r := []rune(x)
		if len(r) <= cap {
			return x, false
		}
		return string(r[:cap]) + "…", true
	case []any:
		changed := false
		out := make([]any, len(x))
		for i, it := range x {
			nv, c := truncateJSONStrings(it, cap)
			out[i] = nv
			changed = changed || c
		}
		return out, changed
	case map[string]any:
		changed := false
		out := make(map[string]any, len(x))
		for k, val := range x {
			nv, c := truncateJSONStrings(val, cap)
			out[k] = nv
			changed = changed || c
		}
		return out, changed
	default:
		return v, false
	}
}

// staleToolProvider decorates an llm.Provider so worker requests replay old
// tool results and old tool_use arguments as compact stubs (see
// trimStaleToolResults) and fold the launch overview message into a digest
// after a few turns. Only worker runs (RunInfo.IntentID > 0) are trimmed:
// planner rounds are short-lived, and main-agent/chat histories are
// human-facing.
type staleToolProvider struct{ inner llm.Provider }

func withStaleToolTrim(p llm.Provider) llm.Provider {
	if p == nil {
		return nil
	}
	return &staleToolProvider{inner: p}
}

func (p *staleToolProvider) Stream(ctx context.Context, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	req.Messages = p.trim(ctx, req.Messages)
	return p.inner.Stream(ctx, req)
}

func (p *staleToolProvider) Complete(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	req.Messages = p.trim(ctx, req.Messages)
	return p.inner.Complete(ctx, req)
}

func (p *staleToolProvider) trim(ctx context.Context, msgs []llm.Message) []llm.Message {
	ri := RunInfoFrom(ctx)
	if ri.IntentID <= 0 {
		return msgs
	}
	msgs = trimStaleToolResults(msgs, defaultStaleToolTrim(archiveWriter(ri, "txt"), archiveWriter(ri, "json")))
	return foldStaleOverview(msgs, ri)
}

// archiveWriter returns a writer that parks a full payload under
// <WorkDir>/.th/ (content-addressed, written once) and returns the path as the
// agent sees it (DisplayDir, e.g. /workspace/i153 inside the sandbox).
func archiveWriter(ri RunInfo, ext string) func(string) string {
	if ri.WorkDir == "" {
		return nil
	}
	dir := filepath.Join(ri.WorkDir, ".th")
	display := ri.DisplayDir
	if display == "" {
		display = ri.WorkDir
	}
	return func(full string) string {
		sum := sha1.Sum([]byte(full))
		name := hex.EncodeToString(sum[:6]) + "." + ext
		path := filepath.Join(dir, name)
		content, err := os.ReadFile(path)
		if os.IsNotExist(err) {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return ""
			}
			tmp, tmpErr := os.CreateTemp(dir, ".archive-*")
			if tmpErr != nil {
				return ""
			}
			defer os.Remove(tmp.Name())
			_, writeErr := tmp.WriteString(full)
			if writeErr == nil {
				writeErr = tmp.Chmod(0o644)
			}
			closeErr := tmp.Close()
			if writeErr != nil || closeErr != nil {
				return ""
			}
			if err := os.Link(tmp.Name(), path); err != nil && !os.IsExist(err) {
				return ""
			}
			content, err = os.ReadFile(path)
		}
		if err != nil || string(content) != full {
			return ""
		}
		return filepath.ToSlash(filepath.Join(display, ".th", name))
	}
}

// archiveToolResult keeps the text-archive helper name used by tests.
func archiveToolResult(ri RunInfo) func(string) string {
	return archiveWriter(ri, "txt")
}

// foldStaleOverview replaces the launch overview with a compact digest only
// when its referenced full snapshot is verified and can be read later.
func foldStaleOverview(msgs []llm.Message, ri RunInfo) []llm.Message {
	if ri.WorkDir == "" {
		return msgs
	}
	totalAssistants := 0
	for _, m := range msgs {
		if m.Role == llm.RoleAssistant {
			totalAssistants++
		}
	}
	if totalAssistants <= overviewFoldTurns {
		return msgs
	}
	out := make([]llm.Message, len(msgs))
	copy(out, msgs)
	changed := false
	for i, m := range msgs {
		if m.Role != llm.RoleUser {
			continue
		}
		var blocks []llm.ContentBlock
		for j, b := range m.Content {
			if b.Type != llm.BlockText {
				continue
			}
			overviewPath := overviewSnapshotPath(b.Text, ri)
			if overviewPath == "" {
				continue
			}
			nt, ok := foldOverviewText(b.Text, overviewPath)
			if !ok {
				continue
			}
			if blocks == nil {
				blocks = append([]llm.ContentBlock(nil), m.Content...)
			}
			blocks[j] = llm.ContentBlock{Type: llm.BlockText, Text: nt}
		}
		if blocks != nil {
			out[i] = llm.Message{Role: m.Role, Content: blocks}
			changed = true
		}
		break
	}
	if !changed {
		return msgs
	}
	return out
}

const overviewIntro = "【全局探索态势（只读，帮你把自己这条意图放进大局看）】：\n" +
	"下面是整个任务当前的探索概况。用途有两个：一是知道别人已发现什么，别重复；二是让你探自己这条意图时，能联想到它和全局的关系。\n" +
	"**发散是好事**：探本意图时尽管深想、多联想。唯一的界线是——别真的动手去执行别的意图（那是别的 worker 的事，由规划者调度）。但凡你联想到有价值的线索（跨资产的联动、疑似另一条利用链的入口、全局层面的可疑点），**务必写进 fact 交规划者**——这是你重要的产出，不是可有可无。宁可多报一条让规划者判断，也别自己咽下去。\n"

func overviewSection(text string) (int, int, map[string]any, bool) {
	start := strings.Index(text, overviewIntro)
	if start < 0 {
		return 0, 0, nil, false
	}
	i := start + len(overviewIntro)
	if !strings.HasPrefix(text[i:], "{") {
		return 0, 0, nil, false
	}
	dec := json.NewDecoder(strings.NewReader(text[i:]))
	var compact map[string]any
	if err := dec.Decode(&compact); err != nil || compact == nil {
		return 0, 0, nil, false
	}
	return start, i + int(dec.InputOffset()), compact, true
}

func overviewSnapshotPath(text string, ri RunInfo) string {
	_, endOffset, _, ok := overviewSection(text)
	if !ok {
		return ""
	}
	suffix := strings.TrimLeft(text[endOffset:], " \t\r\n")
	const prefix = "（上面是压缩版态势；完整版已存至 "
	const end = "，需要细节时用 Read 查看。）"
	if !strings.HasPrefix(suffix, prefix) {
		return ""
	}
	path, _, ok := strings.Cut(strings.TrimPrefix(suffix, prefix), end)
	if !ok {
		return ""
	}
	display := ri.DisplayDir
	if display == "" {
		display = ri.WorkDir
	}
	displayPrefix := filepath.ToSlash(filepath.Join(display, ".th")) + "/"
	name, ok := strings.CutPrefix(path, displayPrefix)
	if !ok || !overviewArchiveNameRE.MatchString(name) {
		return ""
	}
	dir := filepath.Join(ri.WorkDir, ".th")
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() {
		return ""
	}
	file := filepath.Join(dir, name)
	info, err = os.Lstat(file)
	if err != nil || !info.Mode().IsRegular() {
		return ""
	}
	data, err := os.ReadFile(file)
	if err != nil || !json.Valid(data) {
		return ""
	}
	sum := sha1.Sum(data)
	if hex.EncodeToString(sum[:6])+".json" != name {
		return ""
	}
	return path
}

func foldOverviewText(text, overviewPath string) (string, bool) {
	if len([]rune(text)) <= 1200 {
		return "", false
	}
	start, end, d, ok := overviewSection(text)
	if !ok {
		return "", false
	}
	suffix := text[end:]
	digest := map[string]any{}
	for _, k := range []string{"task", "frontier_open", "done_intents_total", "facts", "findings_total", "findings", "recent_facts", "recent_done_intents"} {
		if v, ok := d[k]; ok {
			digest[k] = v
		}
	}
	// recent_facts / recent_done_intents can still be long lists; keep them
	// short so the digest stays a digest.
	if v, ok := digest["recent_facts"]; ok {
		digest["recent_facts"] = capOverviewItems(v, "summary", 40, 10)
	}
	if v, ok := digest["recent_done_intents"]; ok {
		digest["recent_done_intents"] = capOverviewItems(v, "summary", 40, 8)
	}
	if v, ok := d["goals"]; ok {
		digest["goals"] = capOverviewItems(v, "text", 120, 20)
	}
	if v, ok := d["hints"]; ok {
		digest["hints"] = capOverviewItems(v, "text", 120, 20)
	}
	if oi, ok := d["open_intents"]; ok {
		digest["open_intents"] = capOverviewItems(oi, "summary", 40, overviewDigestItems)
	}
	if fl, ok := d["finding_list"]; ok {
		digest["finding_list"] = capOverviewItems(fl, "summary", 40, 10)
	}
	// Cold digests are the compressed knowledge of folded cold areas: keep their
	// ids and member counts so the worker knows they exist and can expand them
	// via node_detail/Read; the long bodies stay in the archived snapshot.
	if cd, ok := d["cold_digests"]; ok {
		digest["cold_digests"] = digestColdDigests(cd)
	}
	b, err := json.Marshal(digest)
	if err != nil {
		return "", false
	}
	header := "【全局探索态势（已折叠为摘要；完整快照见 " + overviewPath + "，需要细节用 Read 查看）】：\n" +
		"只读参考：只做本意图；跨资产的线索/联动请写进 fact 交规划者。摘要：\n"
	nt := text[:start] + header + string(b) + suffix
	if len([]rune(nt)) >= len([]rune(text)) {
		return "", false
	}
	return nt, true
}

// capOverviewItems works on both decoded JSON ([]any of map[string]any) and
// in-memory overview slices ([]map[string]any).
func capOverviewItems(v any, field string, capRunes, maxItems int) any {
	switch items := v.(type) {
	case []map[string]any:
		out := make([]map[string]any, 0, len(items))
		for n, it := range items {
			if n >= maxItems {
				break
			}
			m := make(map[string]any, len(it))
			for k, val := range it {
				m[k] = val
			}
			if s, ok := m[field].(string); ok {
				m[field] = truncateRunes(s, capRunes)
			}
			out = append(out, m)
		}
		return out
	case []any:
		out := make([]any, 0, len(items))
		for n, it := range items {
			if n >= maxItems {
				break
			}
			m, ok := it.(map[string]any)
			if !ok {
				out = append(out, it)
				continue
			}
			cp := make(map[string]any, len(m))
			for k, val := range m {
				cp[k] = val
			}
			if s, ok := cp[field].(string); ok {
				cp[field] = truncateRunes(s, capRunes)
			}
			out = append(out, cp)
		}
		return out
	default:
		return v
	}
}

// digestColdDigests keeps only the addressable identity of each cold digest
// (id + member_count) so the folded overview stays tiny without hiding that a
// cold area exists. Bodies remain reachable through the bound snapshot.
func digestColdDigests(v any) any {
	pick := func(it map[string]any) map[string]any {
		m := map[string]any{}
		if id, ok := it["id"]; ok {
			m["id"] = id
		}
		if mc, ok := it["member_count"]; ok {
			m["member_count"] = mc
		}
		return m
	}
	switch items := v.(type) {
	case []map[string]any:
		out := make([]map[string]any, 0, len(items))
		for n, it := range items {
			if n >= 15 {
				break
			}
			out = append(out, pick(it))
		}
		return out
	case []any:
		out := make([]any, 0, len(items))
		for n, it := range items {
			if n >= 15 {
				break
			}
			m, ok := it.(map[string]any)
			if !ok {
				continue
			}
			out = append(out, pick(m))
		}
		return out
	default:
		return v
	}
}

// trimStaleToolsEnabled reports whether the stale-tool trim is active;
// ARTEX_TRIM_STALE_TOOLS=0/false/off is the escape hatch.
func trimStaleToolsEnabled() bool {
	return !isFalsy(os.Getenv("ARTEX_TRIM_STALE_TOOLS"))
}
