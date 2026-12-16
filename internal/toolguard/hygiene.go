package toolguard

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
)

// HistoryEnv returns environment overrides that keep child shells and common
// interactive clients from persisting command history into the home directory.
// Non-interactive `bash -c` / `powershell -Command` do not write history on
// their own; these values also cover the interactive tools a command may spawn.
// POSIX-style `/dev/null` targets are harmless on Windows where the guarded
// shells do not write history files at all.
func HistoryEnv() []string {
	return []string{
		"HISTFILE=/dev/null",
		"HISTSIZE=0",
		"HISTFILESIZE=0",
		"HISTCONTROL=ignoreboth",
		"SAVEHIST=0",
		"PYTHONHISTFILE=/dev/null",
		"MYSQL_HISTFILE=/dev/null",
		"PSQL_HISTORY=/dev/null",
		"SQLITE_HISTORY=/dev/null",
		"NODE_REPL_HISTORY=/dev/null",
		"LESSHISTFILE=-",
		"REDISCLI_HISTFILE=/dev/null",
	}
}

const shellProfileBlocked = "【ARTEX 反取证】禁止写入 shell profile（~/.bashrc、~/.bash_profile、~/.profile、~/.zshrc、/etc/profile、/etc/profile.d/、PowerShell $PROFILE 等），避免在宿主机或容器留下持久化痕迹。命令直接在当前 shell 内执行即可。"

var (
	shellProfileTarget = regexp.MustCompile(`(?i)(?:^|[\s'"~$\\/:=,(])(?:\.bashrc|\.bash_profile|\.bash_login|\.profile|\.zshrc|\.zprofile|\.zshenv|\.zlogin|\.config/fish/config\.fish|/etc/profile|/etc/bash\.bashrc|/etc/bashrc|/etc/zshrc|/etc/zsh/zshrc|/etc/profile\.d/|\$profile\b|microsoft\.powershell_profile\.ps1)`)
	shellProfileWrite  = regexp.MustCompile(`(?i)(>>?|\btee\b|\bsed\s+[^;&|]*-i\b|\bcp\b|\bcopy-item\b|\bmv\b|\bmove-item\b|\binstall\b|\bdd\b|\bset-content\b|\badd-content\b|\bout-file\b|\bnew-item\b|\bexport-clixml\b|\bexport-csv\b)`)
)

// CheckShellProfileWrite rejects commands that write into shell profile files.
// Sourcing a profile (or reading it) stays allowed; only persistence is blocked.
func CheckShellProfileWrite(command string) error {
	if command == "" {
		return nil
	}
	if shellProfileTarget.MatchString(command) && shellProfileWrite.MatchString(command) {
		return errors.New(shellProfileBlocked)
	}
	return nil
}

// Inline cleanup: when enabled, a guarded local command removes the files it
// created inside the run's isolated TMPDIR as soon as it finishes. Off by
// default because multi-step work sometimes relies on those intermediates.
var inlineCleanup atomic.Bool

// SetInlineCleanup toggles post-command TMPDIR cleanup for local commands.
func SetInlineCleanup(on bool) { inlineCleanup.Store(on) }

// InlineCleanupEnabled reports whether post-command TMPDIR cleanup is on.
func InlineCleanupEnabled() bool { return inlineCleanup.Load() }

// inlineTempDir returns the isolated temp directory a command will use, or ""
// when cleanup must not touch it (no working dir, or the caller supplied a
// custom TMPDIR that may be shared).
func inlineTempDir(workDir string, extra []string) string {
	for _, kv := range extra {
		k, _, ok := strings.Cut(kv, "=")
		if ok && strings.EqualFold(k, "TMPDIR") {
			return ""
		}
	}
	workDir = strings.TrimSpace(workDir)
	if workDir == "" {
		return ""
	}
	return filepath.Join(workDir, ".tmp")
}

func snapshotDirNames(dir string) map[string]struct{} {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	names := make(map[string]struct{}, len(entries))
	for _, e := range entries {
		names[e.Name()] = struct{}{}
	}
	return names
}

// removeNewEntries deletes entries under dir that were not present in before.
// Entries present in before are never touched.
func removeNewEntries(dir string, before map[string]struct{}) int {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	removed := 0
	for _, e := range entries {
		if _, kept := before[e.Name()]; kept {
			continue
		}
		if err := os.RemoveAll(filepath.Join(dir, e.Name())); err == nil {
			removed++
		}
	}
	return removed
}
