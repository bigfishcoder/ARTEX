package agent

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/Autumn-27/norma/llm"
)

func toolResultTurnN(id, result string) []llm.Message {
	return []llm.Message{
		{Role: llm.RoleAssistant, Content: []llm.ContentBlock{
			{Type: llm.BlockToolUse, ID: id, Name: "Bash", Input: []byte(`{"command":"echo"}`)},
		}},
		{Role: llm.RoleUser, Content: []llm.ContentBlock{llm.ToolResultText(id, result, false)}},
	}
}

func bigResult(head, tail string, n int) string {
	return head + strings.Repeat("x", n) + tail
}

func resultText(t *testing.T, m llm.Message) string {
	t.Helper()
	for _, b := range m.Content {
		if b.Type == llm.BlockToolResult && len(b.Content) > 0 {
			return b.Content[0].Text
		}
	}
	t.Fatalf("no tool result in %+v", m.Content)
	return ""
}

func TestTrimStaleToolResultsKeepsRecentAndTruncatesOld(t *testing.T) {
	msgs := []llm.Message{llm.UserText("task")}
	old := bigResult("OLDHEAD", "OLDTAIL", 4000)
	tagged := bigResult("TAGHEAD", "TAGTAIL", 3000) + "\n" + `<noa-ref id="m00003" tokens="9.9K" src="Bash"/>`
	msgs = append(msgs, toolResultTurnN("c1", old)...)
	msgs = append(msgs, toolResultTurnN("c2", "ok")...)
	msgs = append(msgs, toolResultTurnN("c3", tagged)...)
	for i := 4; i <= 8; i++ {
		msgs = append(msgs, toolResultTurnN(fmt.Sprintf("c%d", i), bigResult("R", "R", 3000))...)
	}

	ri := RunInfo{WorkDir: t.TempDir(), DisplayDir: "/w"}
	got := trimStaleToolResults(msgs, defaultStaleToolTrim(archiveWriter(ri, "txt"), archiveWriter(ri, "json")))
	if len(got) != len(msgs) {
		t.Fatalf("message count changed: %d -> %d", len(msgs), len(got))
	}

	// Age 8: truncated to head+tail with a marker naming the original size.
	gotOld := resultText(t, got[2])
	if !strings.HasPrefix(gotOld, "OLDHEAD") || !strings.HasSuffix(gotOld, "OLDTAIL") {
		t.Fatalf("head/tail lost: %q", gotOld[:60])
	}
	if strings.Contains(gotOld, strings.Repeat("x", 1000)) {
		t.Fatal("middle body survived truncation")
	}
	if !strings.Contains(gotOld, fmt.Sprintf("+%d chars", len([]rune(old)))) {
		t.Fatalf("marker missing original size: %q", gotOld)
	}
	if len([]rune(gotOld)) > staleToolCapChars+120 {
		t.Fatalf("truncated result still %d runes", len([]rune(gotOld)))
	}

	// Short old result stays untouched.
	if s := resultText(t, got[4]); s != "ok" {
		t.Fatalf("short result changed: %q", s)
	}

	// The noa ref tag must survive so Compress can still address the message.
	gotTagged := resultText(t, got[6])
	if !strings.HasSuffix(gotTagged, `<noa-ref id="m00003" tokens="9.9K" src="Bash"/>`) {
		t.Fatalf("noa tag lost: %q", gotTagged[len(gotTagged)-80:])
	}
	if strings.Contains(gotTagged, strings.Repeat("x", 1000)) {
		t.Fatal("tagged old result was not truncated")
	}

	// The last 5 turns stay verbatim.
	for i := 7; i < len(msgs); i++ {
		if msgs[i].Role != llm.RoleUser {
			continue
		}
		if got[i].Content[0].Content[0].Text != msgs[i].Content[0].Content[0].Text {
			t.Fatalf("recent result at msg %d was trimmed", i)
		}
	}

	// Tool calls are untouched.
	for i, m := range msgs {
		if m.Role == llm.RoleAssistant && string(got[i].Content[0].Input) != string(m.Content[0].Input) {
			t.Fatalf("tool_use at msg %d changed", i)
		}
	}

	// Input history must stay intact (transcript/resume rely on it).
	if s := resultText(t, msgs[2]); s != old {
		t.Fatal("input messages were mutated")
	}
}

func TestTrimPreservesEvidenceWhenArchiveUnavailable(t *testing.T) {
	result := bigResult("HEAD", "TAIL", 4000) + "\n" + `<noa-ref id="m00003"/>`
	raw := `{"command":"` + strings.Repeat("A", 1800) + `SECRET"}`
	msgs := toolResultTurnN("u1", result)
	msgs[0].Content[0].Input = json.RawMessage(raw)
	for i := 0; i < 6; i++ {
		msgs = append(msgs, toolResultTurnN(fmt.Sprint(i), "ok")...)
	}

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".th"), []byte("not a directory"), 0o644); err != nil {
		t.Fatal(err)
	}
	badDir := RunInfo{WorkDir: dir}
	corruptDir := t.TempDir()
	if err := os.Mkdir(filepath.Join(corruptDir, ".th"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, payload := range []struct{ text, ext string }{
		{bigResult("HEAD", "TAIL", 4000), "txt"},
		{raw, "json"},
	} {
		sum := sha1.Sum([]byte(payload.text))
		path := filepath.Join(corruptDir, ".th", hex.EncodeToString(sum[:6])+"."+payload.ext)
		if err := os.WriteFile(path, []byte("corrupt"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	corrupt := RunInfo{WorkDir: corruptDir}
	for _, tc := range []struct {
		name string
		opt  staleToolTrim
	}{
		{"nil", defaultStaleToolTrim(nil, nil)},
		{"failure", defaultStaleToolTrim(func(string) string { return "" }, func(string) string { return "" })},
		{"unusable directory", defaultStaleToolTrim(archiveWriter(badDir, "txt"), archiveWriter(badDir, "json"))},
		{"corrupt archive", defaultStaleToolTrim(archiveWriter(corrupt, "txt"), archiveWriter(corrupt, "json"))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := trimStaleToolResults(msgs, tc.opt)
			if string(got[0].Content[0].Input) != raw {
				t.Error("tool input changed despite unavailable archive")
			}
			if resultText(t, got[1]) != result {
				t.Error("tool result changed despite unavailable archive")
			}
			if string(msgs[0].Content[0].Input) != raw || resultText(t, msgs[1]) != result {
				t.Error("original history was mutated")
			}
		})
	}
}

func TestArchiveRejectsExistingMismatchedFile(t *testing.T) {
	for _, existing := range []string{"", "wrong content"} {
		t.Run(fmt.Sprintf("existing_%d", len(existing)), func(t *testing.T) {
			dir := t.TempDir()
			archiveDir := filepath.Join(dir, ".th")
			if err := os.Mkdir(archiveDir, 0o755); err != nil {
				t.Fatal(err)
			}
			full := strings.Repeat("full content", 200)
			sum := sha1.Sum([]byte(full))
			path := filepath.Join(archiveDir, hex.EncodeToString(sum[:6])+".txt")
			if err := os.WriteFile(path, []byte(existing), 0o644); err != nil {
				t.Fatal(err)
			}
			if p := archiveWriter(RunInfo{WorkDir: dir}, "txt")(full); p != "" {
				t.Errorf("accepted mismatched archive: %q", p)
			}
			got, err := os.ReadFile(path)
			if err != nil || string(got) != existing {
				t.Errorf("existing archive changed: %q, %v", got, err)
			}
		})
	}
}

func TestArchiveConcurrentReadersGetFullContent(t *testing.T) {
	dir := t.TempDir()
	archive := archiveWriter(RunInfo{WorkDir: dir, DisplayDir: "/workspace/i12"}, "txt")
	full := strings.Repeat("complete data", 100000)
	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			p := archive(full)
			if p == "" {
				t.Error("concurrent archive failed")
				return
			}
			if !strings.HasPrefix(p, "/workspace/i12/.th/") {
				t.Errorf("archive pointer has incorrect display directory: %q", p)
				return
			}
			got, err := os.ReadFile(filepath.Join(dir, ".th", filepath.Base(p)))
			if err != nil || string(got) != full {
				t.Errorf("archive pointer was not immediately readable as full content: %v (bytes=%d)", err, len(got))
			}
		}()
	}
	wg.Wait()
}

func TestTrimLeavesNonObjectToolInputWithoutPointer(t *testing.T) {
	raw := `["` + strings.Repeat("long", 500) + `"]`
	b := llm.ContentBlock{Type: llm.BlockToolUse, Input: json.RawMessage(raw)}
	opt := defaultStaleToolTrim(nil, archiveWriter(RunInfo{WorkDir: t.TempDir()}, "json"))
	got, changed := opt.trimToolUse(b)
	if changed || string(got.Input) != raw {
		t.Fatal("non-object input was truncated without a retrievable pointer")
	}
}

func TestStaleToolArchiveWritesFullText(t *testing.T) {
	dir := t.TempDir()
	ri := RunInfo{IntentID: 1, WorkDir: dir, DisplayDir: "/workspace/i1"}
	arch := archiveToolResult(ri)
	full := bigResult("FULLHEAD", "FULLTAIL", 5000)
	p1 := arch(full)
	if !strings.HasPrefix(p1, "/workspace/i1/.th/") || !strings.HasSuffix(p1, ".txt") {
		t.Fatalf("pointer = %q", p1)
	}
	file := filepath.Join(dir, ".th", filepath.Base(p1))
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatalf("archive file: %v", err)
	}
	if string(b) != full {
		t.Fatal("archive content differs from full text")
	}
	if p2 := arch(full); p2 != p1 {
		t.Fatalf("archive not content-addressed: %q vs %q", p1, p2)
	}
	if p3 := arch(full + "other"); p3 == p1 {
		t.Fatal("different content collided on the same archive path")
	}
	if archiveToolResult(RunInfo{IntentID: 1}) != nil {
		t.Fatal("empty WorkDir must disable archiving")
	}
}

func TestStaleToolProviderOnlyTrimsWorkers(t *testing.T) {
	inner := &captureProvider{}
	prov := withStaleToolTrim(inner)
	msgs := []llm.Message{llm.UserText("task")}
	old := bigResult("OLDHEAD", "OLDTAIL", 4000)
	msgs = append(msgs, toolResultTurnN("c1", old)...)
	for i := 2; i <= 7; i++ {
		msgs = append(msgs, toolResultTurnN(fmt.Sprintf("c%d", i), "recent")...)
	}

	workerCtx := WithRunInfo(context.Background(), RunInfo{IntentID: 7, WorkDir: t.TempDir(), DisplayDir: "/workspace/i7"})
	for range prov.Stream(workerCtx, llm.CompletionRequest{Messages: msgs}) {
	}
	if _, _, _, err := prov.Complete(workerCtx, llm.CompletionRequest{Messages: msgs}); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := prov.Complete(context.Background(), llm.CompletionRequest{Messages: msgs}); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := prov.Complete(WithRunInfo(context.Background(), RunInfo{TaskID: 1}), llm.CompletionRequest{Messages: msgs}); err != nil {
		t.Fatal(err)
	}
	if len(inner.reqs) != 4 {
		t.Fatalf("inner calls = %d, want 4", len(inner.reqs))
	}
	for k := 0; k < 2; k++ {
		if s := resultText(t, inner.reqs[k].Messages[2]); !strings.Contains(s, "full:") {
			t.Fatalf("worker request %d was not trimmed", k)
		}
	}
	for k := 2; k < 4; k++ {
		if s := resultText(t, inner.reqs[k].Messages[2]); s != old {
			t.Fatalf("non-worker request %d was trimmed", k)
		}
	}
}

// End-to-end on the wire: an old tool result is cut in the outgoing body, its
// full text lands under <runDir>/.th/, and the latest results stay verbatim.
func TestProviderWireTrimsStaleToolResults(t *testing.T) {
	t.Setenv("ARTEX_TRIM_STALE_TOOLS", "")
	var body string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		body = string(b)
		w.Header().Set("content-type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`)
	}))
	defer srv.Close()

	cfg := Config{Format: llm.FormatOpenAI, BaseURL: srv.URL, APIKey: "k", Model: "m", Stream: true}
	client := srv.Client()
	client.Transport = http.DefaultTransport
	prov, err := cfg.newProvider(client, nil)
	if err != nil {
		t.Fatalf("provider: %v", err)
	}
	dir := t.TempDir()
	msgs := []llm.Message{llm.UserText("task")}
	msgs = append(msgs, toolResultTurnN("c1", "OLDHEAD"+strings.Repeat("y", 1500)+"MIDDLE_SECRET_MARKER"+strings.Repeat("y", 1500)+"OLDTAIL")...)
	for i := 2; i <= 7; i++ {
		msgs = append(msgs, toolResultTurnN(fmt.Sprintf("c%d", i), "recent "+fmt.Sprint(i)+" RECENT_MARKER")...)
	}
	ctx := WithRunInfo(context.Background(), RunInfo{IntentID: 3, WorkDir: dir, DisplayDir: "/workspace/i3"})
	if _, _, _, err := prov.Complete(ctx, llm.CompletionRequest{Messages: msgs}); err != nil {
		t.Fatalf("complete: %v", err)
	}
	if strings.Contains(body, "MIDDLE_SECRET_MARKER") {
		t.Fatalf("stale tool body reached the wire: %s", body)
	}
	if !strings.Contains(body, "OLDHEAD") || !strings.Contains(body, "OLDTAIL") {
		t.Fatal("head/tail missing from the wire")
	}
	if !strings.Contains(body, "/workspace/i3/.th/") {
		t.Fatal("archive pointer missing from the wire")
	}
	if !strings.Contains(body, "RECENT_MARKER") {
		t.Fatal("recent tool result was trimmed")
	}
	// The full text must be readable on disk.
	entries, err := os.ReadDir(filepath.Join(dir, ".th"))
	if err != nil || len(entries) != 1 {
		t.Fatalf("archive dir: entries=%v err=%v", entries, err)
	}
	full, err := os.ReadFile(filepath.Join(dir, ".th", entries[0].Name()))
	if err != nil || !strings.Contains(string(full), "MIDDLE_SECRET_MARKER") {
		t.Fatalf("archive file missing full text: %v", err)
	}

	// Same request without a worker RunInfo must go out untouched.
	if _, _, _, err := prov.Complete(context.Background(), llm.CompletionRequest{Messages: msgs}); err != nil {
		t.Fatalf("complete: %v", err)
	}
	if !strings.Contains(body, "MIDDLE_SECRET_MARKER") {
		t.Fatal("non-worker request was trimmed")
	}
}

func TestStaleToolTrimCanBeDisabled(t *testing.T) {
	t.Setenv("ARTEX_TRIM_STALE_TOOLS", "0")
	t.Setenv("ARTEX_TRIM_STALE_THINKING", "0")
	cfg := Config{Format: llm.FormatOpenAI, BaseURL: "http://127.0.0.1:1", APIKey: "k", Model: "m"}
	prov, err := cfg.newProvider(&http.Client{}, nil)
	if err != nil {
		t.Fatalf("provider: %v", err)
	}
	if _, wrapped := prov.(*staleToolProvider); wrapped {
		t.Fatal("ARTEX_TRIM_STALE_TOOLS=0 must disable the wrapper")
	}
}

func TestRenderWorkerGraphOverviewCompacts(t *testing.T) {
	longIntent := strings.Repeat("意", 400)
	longFact := strings.Repeat("f", 400)
	longDigest := strings.Repeat("d", 900)
	longGoal := strings.Repeat("g", 500)
	data := map[string]any{
		"open_intents": []map[string]any{{"id": int64(7), "state": "open", "summary": longIntent, "asset_ids": []any{1}}},
		"recent_facts": []map[string]any{{"id": int64(9), "summary": longFact}},
		"cold_digests": []map[string]any{{"id": int64(3), "body": longDigest, "member_count": 4}},
		"goals":        []map[string]any{{"id": int64(1), "state": "open", "text": longGoal}},
		"hints":        []map[string]any{},
		"task":         map[string]any{"description": "d", "goal": "g"},
		"coverage":     map[string]any{"denominator": 5},
	}
	text, full := renderWorkerGraphOverview(data)
	if text == "" || full == "" {
		t.Fatal("overview render failed")
	}
	if len(text) >= len(full) {
		t.Fatalf("compacted text not smaller: %d vs %d", len(text), len(full))
	}
	if strings.Contains(text, "coverage") || strings.Contains(full, "coverage") {
		t.Fatal("coverage must be dropped from the worker view")
	}
	if !strings.Contains(text, `"id":7`) || !strings.Contains(text, `"asset_ids":[1]`) {
		t.Fatal("ids must survive compaction")
	}
	if !strings.Contains(text, strings.Repeat("意", workerOvIntentSummary)+"…") {
		t.Fatal("intent summary was not cut to the cap")
	}
	if strings.Contains(text, longIntent) {
		t.Fatal("full long summary leaked into compact view")
	}
	if !strings.Contains(full, longIntent) || !strings.Contains(full, longDigest) {
		t.Fatal("full snapshot lost detail")
	}
	// The compact payload embedded in the message must stay valid JSON.
	i := strings.Index(text, "{")
	if i < 0 {
		t.Fatal("no JSON in overview text")
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(text[i:]), &parsed); err != nil {
		t.Fatalf("compact JSON invalid: %v", err)
	}
}

func TestTrimStaleToolResultsTieredByAge(t *testing.T) {
	msgs := []llm.Message{llm.UserText("task")}
	var originals []string
	for i := 1; i <= 35; i++ {
		res := fmt.Sprintf("H%02d", i) + strings.Repeat("m", 2000) + fmt.Sprintf("T%02d", i)
		originals = append(originals, res)
		msgs = append(msgs, toolResultTurnN(fmt.Sprintf("c%d", i), res)...)
	}
	ri := RunInfo{WorkDir: t.TempDir(), DisplayDir: "/w"}
	got := trimStaleToolResults(msgs, defaultStaleToolTrim(archiveWriter(ri, "txt"), archiveWriter(ri, "json")))

	// Turn 1 has age 35 (oldest tier: head 150 + tail 100), turn 10 age 26
	// (mid tier), turn 25 age 11 (first tier).
	checkTier := func(turn int, maxRunes int) {
		t.Helper()
		idx := 1 + (turn-1)*2 + 1 // user msg carrying result of this turn
		s := resultText(t, got[idx])
		if !strings.HasPrefix(s, fmt.Sprintf("H%02d", turn)) || !strings.HasSuffix(s, fmt.Sprintf("T%02d", turn)) {
			t.Fatalf("turn %d head/tail lost: %q", turn, s)
		}
		if !strings.Contains(s, fmt.Sprintf("+%d chars", len([]rune(originals[turn-1])))) {
			t.Fatalf("turn %d marker missing original size", turn)
		}
		if n := len([]rune(s)); n > maxRunes {
			t.Fatalf("turn %d trimmed result %d runes, want <= %d", turn, n, maxRunes)
		}
	}
	checkTier(1, 380)   // 150 + marker + 100
	checkTier(10, 520)  // 250 + marker + 150
	checkTier(25, 1120) // 500 + marker + 500

	// The last 5 turns stay verbatim.
	for turn := 31; turn <= 35; turn++ {
		idx := 1 + (turn-1)*2 + 1
		if s := resultText(t, got[idx]); s != originals[turn-1] {
			t.Fatalf("recent turn %d was trimmed", turn)
		}
	}
	if resultText(t, msgs[2]) != originals[0] {
		t.Fatal("input messages were mutated")
	}
}

func TestTrimStaleToolUseInputs(t *testing.T) {
	dir := t.TempDir()
	ri := RunInfo{IntentID: 1, WorkDir: dir, DisplayDir: "/workspace/i1"}
	opt := defaultStaleToolTrim(archiveWriter(ri, "txt"), archiveWriter(ri, "json"))

	raw := `{"command":"` + strings.Repeat("A", 1800) + `OLD_CMD_TAIL","description":"run"}`
	msgs := []llm.Message{llm.UserText("task")}
	msgs = append(msgs, llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{
		{Type: llm.BlockToolUse, ID: "u1", Name: "Bash", Input: json.RawMessage(raw)},
	}})
	msgs = append(msgs, llm.Message{Role: llm.RoleUser, Content: []llm.ContentBlock{llm.ToolResultText("u1", "ok", false)}})
	recentInput := `{"command":"` + strings.Repeat("B", 1800) + `RECENT_TAIL"}`
	for i := 2; i <= 7; i++ {
		in := json.RawMessage(recentInput)
		if i > 3 {
			in = json.RawMessage(`{"command":"echo"}`)
		}
		msgs = append(msgs, llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{
			{Type: llm.BlockToolUse, ID: fmt.Sprintf("u%d", i), Name: "Bash", Input: in},
		}})
		msgs = append(msgs, llm.Message{Role: llm.RoleUser, Content: []llm.ContentBlock{llm.ToolResultText(fmt.Sprintf("u%d", i), "ok", false)}})
	}

	got := trimStaleToolResults(msgs, opt)
	if string(got[1].Content[0].Input) == raw {
		t.Fatal("old tool_use input was not trimmed")
	}
	if string(msgs[1].Content[0].Input) != raw {
		t.Fatal("input messages were mutated")
	}
	var parsed map[string]any
	if err := json.Unmarshal(got[1].Content[0].Input, &parsed); err != nil {
		t.Fatalf("trimmed tool_use input is not valid JSON: %v", err)
	}
	cmd, _ := parsed["command"].(string)
	if !strings.HasPrefix(cmd, strings.Repeat("A", staleToolUseCapChars)) || strings.Contains(cmd, "OLD_CMD_TAIL") {
		t.Fatalf("command not cut to head: %q", cmd[:80])
	}
	note, _ := parsed["_trimmed"].(string)
	if !strings.Contains(note, "/workspace/i1/.th/") || !strings.Contains(note, ".json") {
		t.Fatalf("pointer missing from note: %q", note)
	}
	// Full raw JSON is archived.
	name := filepath.Base(strings.SplitN(note, "/.th/", 2)[1])
	b, err := os.ReadFile(filepath.Join(dir, ".th", name))
	if err != nil || string(b) != raw {
		t.Fatalf("archived tool_use JSON mismatch: err=%v", err)
	}
	// The most recent turns stay verbatim (u3 is the 5th from the end).
	if string(got[5].Content[0].Input) != recentInput {
		t.Fatal("recent tool_use input was trimmed")
	}
}

func TestFoldOverviewPreservesAppendedInstructions(t *testing.T) {
	payload := `{"task":{"goal":"你好🌍","nested":{"note":"汉字🍀"}},"cold_digests":[{"id":1,"body":"` + strings.Repeat("长🍀", 900) + `"}]}`
	suffix := "\n\n（上面是压缩版态势；完整版已存至 /workspace/i2/.th/0123456789ab.json，需要细节时用 Read 查看。）" +
		"\n\n【人工对话输入的新意图】\n保留所有指令：处理 🌍 与 漢字 {\"任意\":\"内容\"}\n\n请优先执行这条人工输入。" +
		"\n" + `<noa-ref id="m00001" tokens="58.0K"/>` + "  \n"
	text := overviewIntro + payload + suffix
	got, ok := foldOverviewText(text, "/workspace/i2/.th/0123456789ab.json")
	if !ok {
		t.Fatal("valid overview did not fold")
	}
	if !strings.HasSuffix(got, suffix) {
		t.Errorf("overview suffix lost or changed: %q", got)
	}
	if strings.Contains(got, strings.Repeat("长🍀", 100)) {
		t.Error("overview itself was not compacted")
	}
}

func TestFoldOverviewPreservesPrefix(t *testing.T) {
	prefix := "用户输入前缀 🌍 汉字。\n"
	text := prefix + overviewIntro +
		`{"cold_digests":[{"id":1,"body":"` + strings.Repeat("长", 1500) + `"}]}`
	got, ok := foldOverviewText(text, "/workspace/i2/.th/0123456789ab.json")
	if !ok || !strings.HasPrefix(got, prefix) {
		t.Error("user text preceding the overview was dropped")
	}
}

func TestFoldOverviewRejectsUnexpectedMarker(t *testing.T) {
	text := "【全局探索态势（伪造）】：\n" + `{"cold_digests":[{"id":1,"body":"` + strings.Repeat("长", 1500) + `"}]}`
	if _, ok := foldOverviewText(text, "/workspace/i2/.th/0123456789ab.json"); ok {
		t.Error("unexpected overview marker was accepted")
	}
}

func TestFoldOverviewRejectsUnexpectedStructure(t *testing.T) {
	text := "【全局探索态势（只读，帮你把自己这条意图放进大局看）】：\n不是生成的概览说明，不要吞掉。\n" +
		`{"cold_digests":[{"id":1,"body":"` + strings.Repeat("长", 1500) + `"}]}`
	if _, ok := foldOverviewText(text, "/workspace/i2/.th/0123456789ab.json"); ok {
		t.Error("unexpected overview structure was accepted")
	}
}

func TestFoldOverviewRejectsUnclosedJSON(t *testing.T) {
	text := overviewIntro + `{"task":{"goal":"` + strings.Repeat("中文🌍", 800)
	if got, ok := foldOverviewText(text, "/workspace/i2/.th/0123456789ab.json"); ok {
		t.Fatalf("unclosed overview JSON folded: %q", got)
	}
}

func TestWorkerOverviewRenderArchiveFoldPreservesUserText(t *testing.T) {
	ri := RunInfo{IntentID: 17, WorkDir: t.TempDir(), DisplayDir: "/workspace/i17"}
	intents := make([]map[string]any, 40)
	for i := range intents {
		intents[i] = map[string]any{"id": i, "summary": strings.Repeat("意图🌍", 50)}
	}
	data := map[string]any{
		"task": map[string]any{"goal": "完整目标"}, "open_intents": intents,
		"cold_digests": []map[string]any{{"id": 5, "body": strings.Repeat("快照细节🍀", 200)}},
	}
	overview, full := renderWorkerGraphOverview(data)
	bound := workerOverviewWithArchive(overview, full, ri)
	const marker = "完整版已存至 "
	_, rest, ok := strings.Cut(bound, marker)
	if !ok {
		t.Fatal("worker did not bind an overview snapshot")
	}
	path, _, ok := strings.Cut(rest, "，需要细节时用 Read 查看。）")
	if !ok || !strings.HasPrefix(path, "/workspace/i17/.th/") {
		t.Fatalf("unexpected overview snapshot path: %q", path)
	}
	archived, err := os.ReadFile(filepath.Join(ri.WorkDir, ".th", filepath.Base(path)))
	if err != nil || string(archived) != full {
		t.Fatalf("snapshot differs from original: %v", err)
	}
	prefix := "用户前缀 {\"嵌套\":{\"值\":\"汉字🌍\"}}\n保留此段。"
	suffix := "\n\n【人工对话输入的新意图】保留这条指令 🍀 {\"x\":1}\n" + `<noa-ref id="m00001"/>` + "  \n"
	text := prefix + bound + suffix
	msgs := []llm.Message{llm.UserText(text)}
	for i := 0; i < 6; i++ {
		msgs = append(msgs, llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock("step")}})
	}
	got := foldStaleOverview(msgs, ri)[0].Content[0].Text
	if got == text || !strings.Contains(got, "已折叠为摘要；完整快照见 "+path) {
		t.Error("rendered and archived overview was not folded to its snapshot")
	}
	if !strings.HasPrefix(got, prefix) || !strings.HasSuffix(got, suffix) {
		t.Error("user text before or after overview was lost")
	}
	if msgs[0].Content[0].Text != text {
		t.Error("original history was mutated")
	}
}

func TestFoldStaleOverviewRequiresBoundValidSnapshot(t *testing.T) {
	dir := t.TempDir()
	ri := RunInfo{IntentID: 2, WorkDir: dir, DisplayDir: "/workspace/i2"}
	archive := archiveWriter(ri, "json")
	validPath := archive(`{"task":{"goal":"full snapshot"}}`)
	invalidJSONPath := archive(`{"broken":`)
	if validPath == "" || invalidJSONPath == "" {
		t.Fatal("could not prepare archive files")
	}
	if err := os.WriteFile(filepath.Join(dir, "overview.json"), []byte(`{"old":true}`), 0o644); err != nil {
		t.Fatal(err)
	}
	sum := sha1.Sum([]byte(`{"expected":true}`))
	badName := hex.EncodeToString(sum[:6]) + ".json"
	if err := os.WriteFile(filepath.Join(dir, ".th", badName), []byte(`{"unexpected":true}`), 0o644); err != nil {
		t.Fatal(err)
	}
	compact := `{"task":{"goal":"短目标"},"cold_digests":[{"id":1,"body":"` + strings.Repeat("内容🌍", 500) + `"}]}`
	prefix := overviewIntro + compact
	marker := func(path string) string {
		return "\n\n（上面是压缩版态势；完整版已存至 " + path + "，需要细节时用 Read 查看。）"
	}
	for _, tc := range []struct {
		name, suffix string
		fold         bool
	}{
		{"valid", marker(validPath) + "\n\n【人工对话输入的新意图】\n处理汉字和🌍 {\"一层\":{\"二层\":\"保留\"}}\n" + `<noa-ref id="m00001"/>` + "  \n", true},
		{"legacy", marker("/workspace/i2/overview.json"), false},
		{"missing marker", "", false},
		{"wrong run", marker(strings.Replace(validPath, "/workspace/i2/", "/workspace/i3/", 1)), false},
		{"traversal", marker("/workspace/i2/.th/../.th/" + filepath.Base(validPath)), false},
		{"missing file", marker("/workspace/i2/.th/0123456789ab.json"), false},
		{"content mismatch", marker("/workspace/i2/.th/" + badName), false},
		{"invalid snapshot JSON", marker(invalidJSONPath), false},
		{"marker in user input", "\n\n【人工对话输入的新意图】" + marker(validPath), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			text := prefix + tc.suffix
			msgs := []llm.Message{llm.UserText(text)}
			for i := 0; i < 6; i++ {
				msgs = append(msgs, llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock("step")}})
			}
			got := foldStaleOverview(msgs, ri)[0].Content[0].Text
			if tc.fold {
				if got == text || !strings.Contains(got, "已折叠为摘要；完整快照见 "+validPath) || !strings.HasSuffix(got, tc.suffix) {
					t.Error("valid bound snapshot was not preserved in folded message")
				}
			} else if got != text {
				t.Errorf("unverifiable snapshot caused folding: %q", got)
			}
			if msgs[0].Content[0].Text != text {
				t.Error("original history was mutated")
			}
		})
	}
}

func TestFoldStaleOverview(t *testing.T) {
	dir := t.TempDir()
	ri := RunInfo{IntentID: 2, WorkDir: dir, DisplayDir: "/workspace/i2"}

	openIntents := make([]map[string]any, 0, 25)
	for i := 1; i <= 25; i++ {
		openIntents = append(openIntents, map[string]any{
			"id": i, "state": "open", "asset_ids": []any{1},
			"summary": fmt.Sprintf("意图%d", i) + strings.Repeat("长", 120),
		})
	}
	payload := map[string]any{
		"task":                map[string]any{"goal": "g"},
		"goals":               []map[string]any{{"id": 1, "state": "open", "text": strings.Repeat("目", 300)}},
		"hints":               []map[string]any{{"id": 2, "state": "open", "text": "hint"}},
		"open_intents":        openIntents,
		"recent_facts":        []map[string]any{{"id": 9, "summary": strings.Repeat("事", 200)}},
		"recent_done_intents": []map[string]any{{"id": 8, "state": "done", "summary": strings.Repeat("完", 200)}},
		"cold_digests":        []map[string]any{{"id": 3, "body": "OLD_DIGEST_SECRET" + strings.Repeat("d", 900), "member_count": 4}},
		"finding_list":        []map[string]any{{"id": 5, "summary": strings.Repeat("洞", 200)}},
		"frontier_open":       25,
		"done_intents_total":  40,
		"facts":               12,
		"findings_total":      3,
	}
	jb, _ := json.Marshal(payload)
	path := archiveWriter(ri, "json")(string(jb))
	if path == "" {
		t.Fatal("failed to create snapshot")
	}
	overview := "\n\n" + overviewIntro + string(jb) +
		"\n\n（上面是压缩版态势；完整版已存至 " + path + "，需要细节时用 Read 查看。）"
	msgs := []llm.Message{llm.UserText(overview)}
	for i := 1; i <= 6; i++ {
		msgs = append(msgs, llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock("step")}})
		msgs = append(msgs, llm.Message{Role: llm.RoleUser, Content: []llm.ContentBlock{llm.TextBlock("ok")}})
	}

	// Six turns: folded into a digest + pointer.
	got := foldStaleOverview(msgs, ri)
	txt := got[0].Content[0].Text
	if len([]rune(txt)) >= len([]rune(overview)) {
		t.Fatalf("overview not shrunk: %d vs %d", len([]rune(txt)), len([]rune(overview)))
	}
	if !strings.Contains(txt, path) || !strings.Contains(txt, "已折叠为摘要") {
		t.Fatalf("pointer/header missing: %q", txt[:120])
	}
	if strings.Contains(txt, "OLD_DIGEST_SECRET") {
		t.Fatal("cold digest body leaked into folded overview")
	}
	i := strings.Index(txt, "{")
	if i < 0 {
		t.Fatal("no digest JSON")
	}
	var d map[string]any
	if err := json.NewDecoder(strings.NewReader(txt[i:])).Decode(&d); err != nil {
		t.Fatalf("digest JSON invalid: %v", err)
	}
	ois, _ := d["open_intents"].([]any)
	if len(ois) != overviewDigestItems {
		t.Fatalf("open_intents kept %d, want %d", len(ois), overviewDigestItems)
	}
	first, _ := ois[0].(map[string]any)
	if first["id"] == nil || first["asset_ids"] == nil {
		t.Fatalf("digest lost id/asset_ids: %v", first)
	}
	if s, _ := first["summary"].(string); len([]rune(s)) > 41 {
		t.Fatalf("digest summary not capped: %d runes", len([]rune(s)))
	}
	if d["frontier_open"] == nil || d["findings_total"] == nil {
		t.Fatalf("digest lost counts: %v", d)
	}
	// Cold digests stay addressable by id/count even though their bodies are folded.
	cds, _ := d["cold_digests"].([]any)
	if len(cds) != 1 {
		t.Fatalf("digest lost cold_digests identity: %v", d["cold_digests"])
	}
	if cd, _ := cds[0].(map[string]any); cd["id"] == nil || cd["member_count"] == nil {
		t.Fatalf("cold digest identity incomplete: %v", cds[0])
	}
	// Findings list stays present (summaries capped) so the worker still sees them.
	fls, _ := d["finding_list"].([]any)
	if len(fls) != 1 {
		t.Fatalf("digest lost finding_list: %v", d["finding_list"])
	}
	// Input history must stay intact.
	if msgs[0].Content[0].Text != overview {
		t.Fatal("input messages were mutated")
	}

	// Five turns: still verbatim.
	short := msgs[:1+5*2]
	if g := foldStaleOverview(short, ri); g[0].Content[0].Text != overview {
		t.Fatal("overview folded too early")
	}
	// Missing snapshot: never fold (nothing would be reachable).
	riMissing := ri
	riMissing.WorkDir = t.TempDir()
	if g := foldStaleOverview(msgs, riMissing); g[0].Content[0].Text != overview {
		t.Fatal("folded without the referenced snapshot on disk")
	}
	// The noa ref tag on the launch message must survive folding.
	tagged := overview + "\n" + `<noa-ref id="m00001" tokens="58.0K"/>`
	tmsgs := append([]llm.Message{llm.UserText(tagged)}, msgs[1:]...)
	tg := foldStaleOverview(tmsgs, ri)
	if !strings.HasSuffix(tg[0].Content[0].Text, `<noa-ref id="m00001" tokens="58.0K"/>`) {
		t.Fatalf("noa tag lost when folding overview: %q", tg[0].Content[0].Text[len(tg[0].Content[0].Text)-80:])
	}
}

// End-to-end on the wire: old tool_use arguments and the launch overview are
// folded in the outgoing body, full payloads land under <runDir>/.th/ and
// the referenced overview snapshot remains available, while recent turns stay verbatim.
func TestProviderWireFoldsOldToolUseAndOverview(t *testing.T) {
	t.Setenv("ARTEX_TRIM_STALE_TOOLS", "")
	var body string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		body = string(b)
		w.Header().Set("content-type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`)
	}))
	defer srv.Close()

	cfg := Config{Format: llm.FormatOpenAI, BaseURL: srv.URL, APIKey: "k", Model: "m", Stream: true}
	client := srv.Client()
	client.Transport = http.DefaultTransport
	prov, err := cfg.newProvider(client, nil)
	if err != nil {
		t.Fatalf("provider: %v", err)
	}
	dir := t.TempDir()
	ri := RunInfo{IntentID: 4, WorkDir: dir, DisplayDir: "/workspace/i4"}
	ovJSON, _ := json.Marshal(map[string]any{
		"task":           map[string]any{"goal": "g"},
		"open_intents":   []map[string]any{{"id": 7, "state": "open", "summary": "s"}},
		"cold_digests":   []map[string]any{{"id": 3, "body": "OLD_DIGEST_SECRET" + strings.Repeat("d", 1500)}},
		"findings_total": 1,
	})
	path := archiveWriter(ri, "json")(string(ovJSON))
	if path == "" {
		t.Fatal("failed to create snapshot")
	}
	overview := "\n\n" + overviewIntro + string(ovJSON) +
		"\n\n（上面是压缩版态势；完整版已存至 " + path + "，需要细节时用 Read 查看。）"
	msgs := []llm.Message{llm.UserText(overview)}
	cmd := `{"command":"` + strings.Repeat("c", 1500) + `OLD_CMD_SECRET"}`
	msgs = append(msgs, llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{
		{Type: llm.BlockToolUse, ID: "u1", Name: "Bash", Input: json.RawMessage(cmd)},
	}})
	msgs = append(msgs, llm.Message{Role: llm.RoleUser, Content: []llm.ContentBlock{llm.ToolResultText("u1", "OLDHEAD"+strings.Repeat("z", 3000)+"OLDTAIL", false)}})
	for i := 2; i <= 8; i++ {
		msgs = append(msgs, llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{
			{Type: llm.BlockToolUse, ID: fmt.Sprintf("u%d", i), Name: "Bash", Input: json.RawMessage(`{"command":"echo RECENT_MARKER"}`)},
		}})
		msgs = append(msgs, llm.Message{Role: llm.RoleUser, Content: []llm.ContentBlock{llm.ToolResultText(fmt.Sprintf("u%d", i), "recent ok", false)}})
	}
	ctx := WithRunInfo(context.Background(), ri)
	if _, _, _, err := prov.Complete(ctx, llm.CompletionRequest{Messages: msgs}); err != nil {
		t.Fatalf("complete: %v", err)
	}
	if strings.Contains(body, "OLD_CMD_SECRET") {
		t.Fatal("old tool_use command body reached the wire")
	}
	if !strings.Contains(body, "_trimmed") || !strings.Contains(body, "/workspace/i4/.th/") || !strings.Contains(body, ".json") {
		t.Fatal("tool_use trim note/pointer missing from wire")
	}
	if strings.Contains(body, "OLD_DIGEST_SECRET") {
		t.Fatal("full overview body reached the wire")
	}
	if !strings.Contains(body, "已折叠为摘要") || !strings.Contains(body, path) {
		t.Fatal("folded overview pointer missing from wire")
	}
	if !strings.Contains(body, "RECENT_MARKER") {
		t.Fatal("recent tool_use was trimmed")
	}
	// Archive holds both the full tool result (.txt) and the full command (.json).
	entries, err := os.ReadDir(filepath.Join(dir, ".th"))
	if err != nil {
		t.Fatalf("archive dir: %v", err)
	}
	var sawTxt, sawJSON bool
	for _, e := range entries {
		switch filepath.Ext(e.Name()) {
		case ".txt":
			sawTxt = true
		case ".json":
			sawJSON = true
		}
	}
	if !sawTxt || !sawJSON {
		t.Fatalf("archive missing full payloads: %v", entries)
	}
	// Non-worker request must go out untouched.
	if _, _, _, err := prov.Complete(context.Background(), llm.CompletionRequest{Messages: msgs}); err != nil {
		t.Fatalf("complete: %v", err)
	}
	if !strings.Contains(body, "OLD_CMD_SECRET") || !strings.Contains(body, "OLD_DIGEST_SECRET") {
		t.Fatal("non-worker request was trimmed")
	}
}
