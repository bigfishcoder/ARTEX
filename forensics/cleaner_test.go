package forensics

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func writeFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestCleanerRemovesInsideRootAndVerifies(t *testing.T) {
	root := t.TempDir()
	tmpDir := filepath.Join(root, ".tmp")
	file := filepath.Join(tmpDir, "a.txt")
	writeFile(t, file, "x")

	c := Cleaner{Roots: []string{root}}
	res := c.Clean([]Trace{
		{TaskID: 1, Scope: ScopeHost, Kind: KindFile, Target: file, Status: StatusPending},
		{TaskID: 1, Scope: ScopeHost, Kind: KindDir, Target: tmpDir, Status: StatusPending},
	})
	if len(res) != 2 {
		t.Fatalf("results = %d, want 2", len(res))
	}
	if res[0].Outcome != OutcomeRemoved || res[1].Outcome != OutcomeRemoved {
		t.Fatalf("outcomes = %+v, want removed", res)
	}
	for _, p := range []string{file, tmpDir} {
		if _, err := os.Lstat(p); !os.IsNotExist(err) {
			t.Fatalf("%s still present (err=%v)", p, err)
		}
	}

	again := c.Clean([]Trace{{TaskID: 1, Scope: ScopeHost, Kind: KindFile, Target: file}})
	if again[0].Outcome != OutcomeMissing {
		t.Fatalf("rerun outcome = %s, want missing", again[0].Outcome)
	}
}

func TestCleanerDryRunKeepsFiles(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, ".tmp")
	writeFile(t, filepath.Join(dir, "a.txt"), "x")
	c := Cleaner{Roots: []string{root}, DryRun: true}
	res := c.Clean([]Trace{{Scope: ScopeHost, Kind: KindDir, Target: dir}})
	if res[0].Outcome != OutcomeWouldRemove || res[0].Status() != StatusCleaned {
		t.Fatalf("dry-run result = %+v", res[0])
	}
	if _, err := os.Stat(dir); err != nil {
		t.Fatalf("dry-run deleted target: %v", err)
	}
}

func TestCleanerRefusesEscapesAndEvidence(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	outFile := filepath.Join(outside, "keep.txt")
	writeFile(t, outFile, "keep")
	findings := filepath.Join(root, "findings", "finding-1-report.md")
	writeFile(t, findings, "report")
	nested := filepath.Join(root, ".tmp", "sub")
	writeFile(t, nested, "x")

	var traces []Trace
	// outside root
	traces = append(traces, Trace{Scope: ScopeHost, Kind: KindFile, Target: outFile})
	// retained evidence directory
	traces = append(traces, Trace{Scope: ScopeHost, Kind: KindFile, Target: findings})
	// the root itself
	traces = append(traces, Trace{Scope: ScopeHost, Kind: KindDir, Target: root})
	// non-host scopes / kinds
	traces = append(traces, Trace{Scope: ScopeTarget, Kind: KindNote, Target: "/admin/backdoor.php"})
	traces = append(traces, Trace{Scope: ScopeSandbox, Kind: KindContainer, Target: "task:1"})
	traces = append(traces, Trace{Scope: ScopeHost, Kind: KindTranscript, Target: filepath.Join(root, "x.jsonl")})
	// already cleaned
	traces = append(traces, Trace{Scope: ScopeHost, Kind: KindDir, Target: nested, Status: StatusCleaned})
	// kind mismatch: recorded as file but path is a dir
	traces = append(traces, Trace{Scope: ScopeHost, Kind: KindFile, Target: filepath.Join(root, ".tmp")})

	res := Cleaner{Roots: []string{root}}.Clean(traces)
	for i, r := range res {
		if r.Outcome != OutcomeSkipped {
			t.Fatalf("trace %d (%+v) outcome = %s (%s), want skipped", i, r.Trace, r.Outcome, r.Note)
		}
	}
	for _, p := range []string{outFile, findings, nested} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("%s should be untouched: %v", p, err)
		}
	}

	if runtime.GOOS != "windows" {
		link := filepath.Join(root, "escape")
		if err := os.Symlink(outside, link); err == nil {
			r := Cleaner{Roots: []string{root}}.Clean([]Trace{{
				Scope: ScopeHost, Kind: KindFile, Target: filepath.Join(link, "keep.txt"),
			}})
			if r[0].Outcome != OutcomeSkipped {
				t.Fatalf("symlink escape outcome = %s (%s), want skipped", r[0].Outcome, r[0].Note)
			}
			if _, err := os.Stat(outFile); err != nil {
				t.Fatalf("outside file deleted through symlink: %v", err)
			}
		}
	}
}

func TestCleanerEmptyRootsSkipsEverything(t *testing.T) {
	file := filepath.Join(t.TempDir(), "x.txt")
	writeFile(t, file, "x")
	res := Cleaner{}.Clean([]Trace{{Scope: ScopeHost, Kind: KindFile, Target: file}})
	if res[0].Outcome != OutcomeSkipped {
		t.Fatalf("outcome = %s, want skipped", res[0].Outcome)
	}
	if _, err := os.Stat(file); err != nil {
		t.Fatalf("file was deleted without roots: %v", err)
	}
}
