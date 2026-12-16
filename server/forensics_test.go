package server

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/Autumn-27/artex/forensics"
)

func forensicsWrite(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func TestForensicsDefaultsWithoutDB(t *testing.T) {
	if !forensicsCleanupOnFinish(nil) {
		t.Fatal("forensicsCleanupOnFinish(nil) = false, want true")
	}
	if forensicsInlineCleanup(nil) {
		t.Fatal("forensicsInlineCleanup(nil) = true, want false")
	}
}

func TestServerTraceRecorderRejectsMissingContext(t *testing.T) {
	ctx := context.Background()
	if _, err := (serverTraceRecorder{}).RecordTrace(ctx, 1, "file", "/x", ""); err == nil {
		t.Fatal("recorder without server accepted a trace")
	}
	noDB := serverTraceRecorder{s: &Server{m: &Manager{}}}
	if _, err := noDB.RecordTrace(ctx, 1, "file", "/x", ""); err == nil {
		t.Fatal("recorder without database accepted a trace")
	}
}

func TestIsIntentRunDir(t *testing.T) {
	want := map[string]bool{
		"i1": true, "i42": true, "i0": true,
		"i": false, "iabc": false, "i1x": false, "x1": false, "findings": false,
	}
	for name, ok := range want {
		if got := isIntentRunDir(name); got != ok {
			t.Errorf("isIntentRunDir(%q) = %v, want %v", name, got, ok)
		}
	}
}

func TestTaskHostTraceTargetsKeepsRetainedEvidence(t *testing.T) {
	dataDir := t.TempDir()
	taskDir := filepath.Join(dataDir, "tasks", "7")
	tempFiles := map[string]string{
		filepath.Join(taskDir, ".tmp", "spill.txt"):           "tmp",
		filepath.Join(taskDir, "i3", ".tmp", "scratch.bin"):   "scratch",
		filepath.Join(taskDir, "i3", "cmd-output", "out.txt"): "big output",
		filepath.Join(taskDir, "i3", ".th", "full.txt"):       "full text",
	}
	retained := map[string]string{
		filepath.Join(taskDir, "i3", "script.py"):                  "payload",
		filepath.Join(taskDir, "findings", "screenshots", "a.png"): "png",
		filepath.Join(taskDir, "evidence", "blob.bin"):             "evidence",
		filepath.Join(taskDir, "uploads", "input.txt"):             "upload",
	}
	for p, body := range tempFiles {
		forensicsWrite(t, p, body)
	}
	for p, body := range retained {
		forensicsWrite(t, p, body)
	}

	targets := taskHostTraceTargets(taskDir)
	seen := map[string]bool{}
	for _, tr := range targets {
		seen[tr.Target] = true
		if tr.Scope != forensics.ScopeHost || tr.Kind != forensics.KindDir {
			t.Fatalf("unexpected trace %+v", tr)
		}
	}
	wantTargets := []string{
		filepath.Join(taskDir, ".tmp"),
		filepath.Join(taskDir, "i3", ".tmp"),
		filepath.Join(taskDir, "i3", "cmd-output"),
		filepath.Join(taskDir, "i3", ".th"),
	}
	if len(targets) != len(wantTargets) {
		t.Fatalf("taskHostTraceTargets = %d targets, want %d", len(targets), len(wantTargets))
	}
	for _, p := range wantTargets {
		if !seen[p] {
			t.Fatalf("temporary dir %s was not discovered", p)
		}
	}
	for p := range retained {
		if seen[p] {
			t.Fatalf("retained path %s must not be a cleanup target", p)
		}
	}

	// Dry run reports the removals without touching anything.
	dry := forensics.Cleaner{Roots: []string{dataDir}, DryRun: true}.Clean(targets)
	if len(dry) != len(targets) {
		t.Fatalf("dry run returned %d results, want %d", len(dry), len(targets))
	}
	for _, r := range dry {
		if r.Outcome != forensics.OutcomeWouldRemove {
			t.Fatalf("dry run outcome for %s = %s, want would_remove", r.Trace.Target, r.Outcome)
		}
	}
	for p := range tempFiles {
		if _, err := os.Lstat(p); err != nil {
			t.Fatalf("dry run removed %s", p)
		}
	}

	// Apply removes exactly the temporary directories.
	for _, r := range (forensics.Cleaner{Roots: []string{dataDir}}).Clean(targets) {
		if r.Outcome != forensics.OutcomeRemoved {
			t.Fatalf("outcome for %s = %s (%s), want removed", r.Trace.Target, r.Outcome, r.Err)
		}
	}
	for p := range tempFiles {
		if _, err := os.Lstat(p); !os.IsNotExist(err) {
			t.Fatalf("temporary path %s still exists after cleanup", p)
		}
	}
	if _, err := os.Stat(filepath.Join(taskDir, "i3")); err != nil {
		t.Fatalf("run dir i3 was removed: %v", err)
	}
	for p := range retained {
		if _, err := os.Lstat(p); err != nil {
			t.Fatalf("retained path %s was removed: %v", p, err)
		}
	}

	// A second pass is idempotent: everything is missing, nothing fails.
	for _, r := range (forensics.Cleaner{Roots: []string{dataDir}}).Clean(targets) {
		if r.Outcome != forensics.OutcomeMissing {
			t.Fatalf("second pass outcome for %s = %s, want missing", r.Trace.Target, r.Outcome)
		}
	}
}

func TestTaskTranscriptPathsMatchOnlyOwnExploration(t *testing.T) {
	dataDir := t.TempDir()
	tdir := filepath.Join(dataDir, "transcripts")
	forensicsWrite(t, filepath.Join(tdir, "exp12-main.jsonl"), "{}")
	forensicsWrite(t, filepath.Join(tdir, "exp12-worker-i3.jsonl"), "{}")
	forensicsWrite(t, filepath.Join(tdir, "exp12-worker-i3", "sidechain.jsonl"), "{}")
	forensicsWrite(t, filepath.Join(tdir, "exp12-planner", "skip.txt"), "x")
	forensicsWrite(t, filepath.Join(tdir, "exp123-main.jsonl"), "{}")
	forensicsWrite(t, filepath.Join(tdir, "exp12-planner.txt"), "{}")
	forensicsWrite(t, filepath.Join(tdir, "conv-12.jsonl"), "{}")

	got := taskTranscriptPaths(dataDir, 12)
	want := map[string]bool{
		filepath.Join(tdir, "exp12-main.jsonl"):      true,
		filepath.Join(tdir, "exp12-worker-i3.jsonl"): true,
		filepath.Join(tdir, "exp12-worker-i3"):       true,
		filepath.Join(tdir, "exp12-planner"):         true,
		filepath.Join(tdir, "exp12-planner.txt"):     false,
		filepath.Join(tdir, "exp123-main.jsonl"):     false,
		filepath.Join(tdir, "conv-12.jsonl"):         false,
	}
	if len(got) != 4 {
		t.Fatalf("taskTranscriptPaths = %v, want 4 entries", got)
	}
	for _, p := range got {
		if !want[p] {
			t.Fatalf("unexpected transcript path %s", p)
		}
	}
	if got := taskTranscriptPaths(dataDir, 0); len(got) != 0 {
		t.Fatalf("expID 0 matched %v", got)
	}
}

func TestScrubTranscriptPathRedactsAndKeepsRecord(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "exp5-main.jsonl")
	secret := "Authorization: Bearer abcdef1234567890"
	record := `{"type":"tool","message":"GET /api HTTP/1.1\n` + secret + `\nHost: x"}`
	forensicsWrite(t, file, record+"\n")

	// Dry run reports the finding and leaves the bytes alone.
	dry := scrubTranscriptPath(file, true)
	if dry.Outcome != forensicsOutcomeWouldScrub {
		t.Fatalf("dry outcome = %s, want %s", dry.Outcome, forensicsOutcomeWouldScrub)
	}
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if string(raw) != record+"\n" {
		t.Fatal("dry run modified the transcript")
	}

	// Apply redacts the credential but keeps the JSONL line valid.
	applied := scrubTranscriptPath(file, false)
	if applied.Outcome != forensicsOutcomeScrubbed {
		t.Fatalf("apply outcome = %s (%s), want %s", applied.Outcome, applied.Err, forensicsOutcomeScrubbed)
	}
	raw, err = os.ReadFile(file)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if strings.Contains(string(raw), "abcdef1234567890") {
		t.Fatal("credential survived the scrub")
	}
	if !strings.Contains(string(raw), forensics.Redacted) {
		t.Fatal("redaction placeholder missing")
	}
	if strings.TrimSpace(string(raw)) == "" || !strings.HasSuffix(string(raw), "\n") {
		t.Fatal("transcript was truncated or lost its trailing newline")
	}

	// Second apply is a no-op.
	again := scrubTranscriptPath(file, false)
	if again.Outcome != forensicsOutcomeClean {
		t.Fatalf("second apply outcome = %s, want %s", again.Outcome, forensicsOutcomeClean)
	}
}

func TestScrubTranscriptPathWalksSidechainDir(t *testing.T) {
	dir := t.TempDir()
	sub := filepath.Join(dir, "exp9-worker-i2")
	file := filepath.Join(sub, "sidechain.jsonl")
	forensicsWrite(t, file, `{"password":"hunter2secret"}`+"\n")
	forensicsWrite(t, filepath.Join(sub, "notes.txt"), "untouched")

	res := scrubTranscriptPath(sub, false)
	if res.Outcome != forensicsOutcomeScrubbed {
		t.Fatalf("outcome = %s (%s), want %s", res.Outcome, res.Err, forensicsOutcomeScrubbed)
	}
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if strings.Contains(string(raw), "hunter2secret") {
		t.Fatal("credential inside sidechain dir survived")
	}
	raw, err = os.ReadFile(filepath.Join(sub, "notes.txt"))
	if err != nil || string(raw) != "untouched" {
		t.Fatalf("non-jsonl file was modified: %v %q", err, string(raw))
	}
}

func TestScrubTranscriptPathRefusesSymlink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink creation requires privileges on Windows")
	}
	dir := t.TempDir()
	target := filepath.Join(dir, "real.jsonl")
	forensicsWrite(t, target, `{"token":"abc12345"}`+"\n")
	link := filepath.Join(dir, "link.jsonl")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	res := scrubTranscriptPath(link, false)
	if res.Outcome != forensics.OutcomeSkipped {
		t.Fatalf("outcome = %s, want skipped", res.Outcome)
	}
	raw, _ := os.ReadFile(target)
	if !strings.Contains(string(raw), "abc12345") {
		t.Fatal("symlink target was scrubbed through the link")
	}
}

func TestForensicsCountsBuckets(t *testing.T) {
	results := []forensicsTraceResult{
		{Outcome: forensics.OutcomeRemoved},
		{Outcome: forensics.OutcomeWouldRemove},
		{Outcome: forensicsOutcomeScrubbed},
		{Outcome: forensicsOutcomeWouldScrub},
		{Outcome: forensicsOutcomeClean},
		{Outcome: forensicsOutcomeContainer},
		{Outcome: forensics.OutcomeMissing},
		{Outcome: forensics.OutcomeSkipped},
		{Outcome: forensics.OutcomeFailed},
	}
	cleaned, missing, skipped, failed := forensicsCounts(results)
	if cleaned != 6 || missing != 1 || skipped != 1 || failed != 1 {
		t.Fatalf("counts = %d/%d/%d/%d, want 6/1/1/1", cleaned, missing, skipped, failed)
	}
}
