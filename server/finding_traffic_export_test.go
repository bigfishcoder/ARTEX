package server

import (
	"path/filepath"
	"testing"
)

func TestRedactExportPath(t *testing.T) {
	ws := filepath.Join(t.TempDir(), "workspace")
	inWorkspace := filepath.Join(ws, "sessions", "s1", "findings", "screenshots", "shot.png")
	outside := filepath.Join(t.TempDir(), "secret", "shot.png")

	cases := []struct {
		name string
		raw  string
		want string
	}{
		{"empty", "", ""},
		{"relative", "findings/screenshots/shot.png", "findings/screenshots/shot.png"},
		{"workspace scheme", "workspace://findings/screenshots/shot.png", "findings/screenshots/shot.png"},
		{"absolute inside workspace", inWorkspace, "sessions/s1/findings/screenshots/shot.png"},
		{"absolute outside workspace", outside, "shot.png"},
		{"file scheme outside workspace", "file://" + filepath.ToSlash(outside), "shot.png"},
	}
	for _, tc := range cases {
		if got := redactExportPath(ws, tc.raw); got != tc.want {
			t.Fatalf("%s: redactExportPath(%q) = %q, want %q", tc.name, tc.raw, got, tc.want)
		}
	}
}
