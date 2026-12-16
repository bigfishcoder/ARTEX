package toolguard

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	actool "github.com/Autumn-27/norma/tool"
)

func TestHistoryEnvDisablesKnownHistories(t *testing.T) {
	got := map[string]string{}
	for _, kv := range HistoryEnv() {
		k, v, ok := strings.Cut(kv, "=")
		if !ok {
			t.Fatalf("malformed entry %q", kv)
		}
		got[k] = v
	}
	wantValues := map[string]string{
		"HISTFILE":          "/dev/null",
		"HISTSIZE":          "0",
		"HISTFILESIZE":      "0",
		"SAVEHIST":          "0",
		"PYTHONHISTFILE":    "/dev/null",
		"MYSQL_HISTFILE":    "/dev/null",
		"PSQL_HISTORY":      "/dev/null",
		"SQLITE_HISTORY":    "/dev/null",
		"NODE_REPL_HISTORY": "/dev/null",
		"LESSHISTFILE":      "-",
	}
	for key, want := range wantValues {
		v, ok := got[key]
		if !ok || v != want {
			t.Fatalf("%s = %q (present=%v), want %q", key, v, ok, want)
		}
	}
	merged := MergeEnv([]string{"HISTFILE=/home/u/.bash_history", "PATH=/bin"}, HistoryEnv())
	n := 0
	for _, kv := range merged {
		if strings.HasPrefix(kv, "HISTFILE=") {
			n++
			if kv != "HISTFILE=/dev/null" {
				t.Fatalf("host HISTFILE won: %q", kv)
			}
		}
	}
	if n != 1 {
		t.Fatalf("HISTFILE entries = %d, want 1", n)
	}
}

func TestCheckShellProfileWrite(t *testing.T) {
	blocked := []string{
		`echo 'payload' >> ~/.bashrc`,
		`printf 'x' >> ~/.bash_profile`,
		`sed -i 's/a/b/' ~/.zshrc`,
		`tee -a ~/.profile < payload`,
		`cat payload.txt > /etc/profile.d/scan.sh`,
		`cp payload.sh ~/.bashrc`,
		`Add-Content $PROFILE -Value 'x'`,
		`Set-Content -Path $PROFILE -Value 'x'`,
		`Copy-Item payload.ps1 $PROFILE`,
		`Out-File -Append -FilePath ~/.bashrc`,
	}
	for _, cmd := range blocked {
		if err := CheckShellProfileWrite(cmd); err == nil {
			t.Fatalf("expected block for %q", cmd)
		}
	}
	allowed := []string{
		`cat ~/.bashrc`,
		`grep -n export ~/.zshrc`,
		`source ~/.bashrc`,
		`ls -la /etc/profile.d`,
		`echo hello world`,
		`curl -s https://target.example/robots.txt`,
	}
	for _, cmd := range allowed {
		if err := CheckShellProfileWrite(cmd); err != nil {
			t.Fatalf("unexpected block for %q: %v", cmd, err)
		}
	}
}

func TestInlineTempDirOnlyUsesDefault(t *testing.T) {
	wd := t.TempDir()
	if got := inlineTempDir(wd, nil); got != filepath.Join(wd, ".tmp") {
		t.Fatalf("default inline tmp dir = %q", got)
	}
	if got := inlineTempDir(wd, []string{"TMPDIR=/shared/tmp"}); got != "" {
		t.Fatalf("custom TMPDIR must not be swept, got %q", got)
	}
	if got := inlineTempDir("", nil); got != "" {
		t.Fatalf("empty workdir must disable sweeping, got %q", got)
	}
}

func TestRemoveNewEntriesKeepsPreexisting(t *testing.T) {
	dir := t.TempDir()
	keep := filepath.Join(dir, "keep.txt")
	if err := os.WriteFile(keep, []byte("k"), 0o644); err != nil {
		t.Fatal(err)
	}
	before := snapshotDirNames(dir)
	if err := os.WriteFile(filepath.Join(dir, "new.txt"), []byte("n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "newdir", "inner"), 0o755); err != nil {
		t.Fatal(err)
	}
	if removed := removeNewEntries(dir, before); removed != 2 {
		t.Fatalf("removed = %d, want 2", removed)
	}
	if _, err := os.Stat(keep); err != nil {
		t.Fatalf("pre-existing file removed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "new.txt")); !os.IsNotExist(err) {
		t.Fatalf("new file survived: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "newdir")); !os.IsNotExist(err) {
		t.Fatalf("new dir survived: %v", err)
	}
}

func TestBashInlineCleanupAndHistoryEnv(t *testing.T) {
	t.Setenv(EnvToolMemoryLimitMB, "0")
	t.Setenv(EnvToolPidsLimit, "0")
	wd := t.TempDir()
	SetInlineCleanup(true)
	defer SetInlineCleanup(false)
	tc := &actool.ToolContext{WorkingDir: wd}
	cmd := `printf '%s' "$HISTFILE" > hist.out; printf '%s' "$TMPDIR" > tmp.out; printf x > "$TMPDIR/spill.bin"`
	if runtime.GOOS == "windows" {
		cmd = `Set-Content -NoNewline -Path hist.out -Value $env:HISTFILE; Set-Content -NoNewline -Path tmp.out -Value $env:TMPDIR; Set-Content -Path "$env:TMPDIR\spill.bin" -Value x`
	}
	in, _ := json.Marshal(map[string]any{"command": cmd})
	res, err := NewBash().Call(context.Background(), in, tc)
	if err != nil || res.IsError {
		t.Fatalf("bash call failed: %s %v", res.Flatten(), err)
	}
	hist, err := os.ReadFile(filepath.Join(wd, "hist.out"))
	if err != nil || strings.TrimSpace(string(hist)) != "/dev/null" {
		t.Fatalf("HISTFILE = %q (err %v), want /dev/null", hist, err)
	}
	tmpOut, err := os.ReadFile(filepath.Join(wd, "tmp.out"))
	if err != nil {
		t.Fatal(err)
	}
	if got, want := strings.TrimSpace(string(tmpOut)), filepath.Join(wd, ".tmp"); got != want {
		t.Fatalf("TMPDIR = %q, want %q", got, want)
	}
	if _, err := os.Stat(filepath.Join(wd, ".tmp", "spill.bin")); !os.IsNotExist(err) {
		t.Fatalf("inline cleanup left spill.bin: %v", err)
	}
	if _, err := os.Stat(filepath.Join(wd, "hist.out")); err != nil {
		t.Fatalf("inline cleanup touched workdir file: %v", err)
	}
}
