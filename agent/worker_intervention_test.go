package agent

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Autumn-27/norma/llm"
)

func TestWorkerOverviewSnapshotsAreImmutable(t *testing.T) {
	dir := t.TempDir()
	ri := RunInfo{IntentID: 12, WorkDir: dir, DisplayDir: "/workspace/i12"}
	first := `{"version":"first","detail":"original"}`
	second := `{"version":"second","detail":"updated"}`
	one := workerOverviewWithArchive("overview", first, ri)
	two := workerOverviewWithArchive("overview", second, ri)
	archive := archiveWriter(ri, "json")
	firstPath := archive(first)
	secondPath := archive(second)
	if firstPath == "" || secondPath == "" || firstPath == secondPath {
		t.Fatalf("snapshots not individually addressable: %q %q", firstPath, secondPath)
	}
	if !strings.Contains(one, firstPath) || !strings.Contains(two, secondPath) {
		t.Fatalf("missing bound snapshot references: %q %q", one, two)
	}
	for _, item := range []struct{ path, want string }{{firstPath, first}, {secondPath, second}} {
		got, err := os.ReadFile(filepath.Join(dir, ".th", filepath.Base(item.path)))
		if err != nil || string(got) != item.want {
			t.Fatalf("snapshot = %q, err = %v, want %q", got, err, item.want)
		}
	}
}

func TestWorkerOverviewArchiveFailureKeepsFullSnapshot(t *testing.T) {
	parent := t.TempDir()
	blocker := filepath.Join(parent, "not-a-directory")
	if err := os.WriteFile(blocker, []byte("blocked"), 0o600); err != nil {
		t.Fatal(err)
	}
	full := `{"detail":"unabridged data"}`
	for _, ri := range []RunInfo{{}, {IntentID: 1, WorkDir: blocker}} {
		got := workerOverviewWithArchive("overview", full, ri)
		if !strings.Contains(got, full) || strings.Contains(got, "完整版已存至") {
			t.Fatalf("failed archive did not preserve full snapshot: %q", got)
		}
	}
}

func TestWorkerSessionIDIsStablePerIntent(t *testing.T) {
	if got := WorkerSessionID(12, 34); got != "exp12-worker-i34" {
		t.Fatalf("session id = %q, want exp12-worker-i34", got)
	}
}

func TestWorkerChatMarkerOnlyMatchesItsNormalUserTurn(t *testing.T) {
	requestID := "worker-message-123"
	messages := []llm.Message{
		{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock(workerChatMarker(requestID))}},
		llm.UserText(workerChatMarker("worker-message-other") + "\nother"),
		llm.UserText(workerChatMarker(requestID) + "\nnew intent"),
	}
	if !hasWorkerChatMessage(messages, requestID) {
		t.Fatal("expected the matching user turn to be detected")
	}
	if hasWorkerChatMessage(messages, "worker-message-missing") {
		t.Fatal("unrelated request id matched a Worker user turn")
	}
}
