package report

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestRedactHostPathsNativeAndAlternateSlash(t *testing.T) {
	roots := map[string]string{
		`C:\Users\analyst\artex\data`: "<workspace>",
		`C:\Users\analyst`:            "~",
	}
	in := strings.Join([]string{
		`PoC wrote C:\Users\analyst\artex\data\sessions\s1\shot.png`,
		`curl -o C:/Users/analyst/artex/data/payload.bin http://target/`,
		`notes in C:\Users\analyst\Desktop\plan.txt`,
		`target artifact /tmp/webshell.php stays`,
	}, "\n")
	got := RedactHostPaths(in, roots)
	for _, want := range []string{
		`<workspace>\sessions\s1\shot.png`,
		`<workspace>/payload.bin`,
		`~\Desktop\plan.txt`,
		`/tmp/webshell.php`,
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("redacted text missing %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "analyst") {
		t.Fatalf("host user name leaked:\n%s", got)
	}
}

func TestRedactHostPathsNoOps(t *testing.T) {
	if got := RedactHostPaths("plain text", nil); got != "plain text" {
		t.Fatalf("nil roots changed text: %q", got)
	}
	if got := RedactHostPaths("", map[string]string{"/data": "<workspace>"}); got != "" {
		t.Fatalf("empty text changed: %q", got)
	}
	if got := RedactHostPaths("nothing local here", map[string]string{"  ": "<x>"}); got != "nothing local here" {
		t.Fatalf("blank root changed text: %q", got)
	}
	// Trailing separators on a root are ignored so the prefix still matches.
	got := RedactHostPaths("read /srv/artex/data/report.md", map[string]string{"/srv/artex/data/": "<workspace>"})
	if got != "read <workspace>/report.md" {
		t.Fatalf("trailing separator root = %q", got)
	}
}

func TestRedactHostPathsJSONEscaped(t *testing.T) {
	roots := map[string]string{
		`C:\Users\analyst\artex\data`: "<workspace>",
		`C:\Users\analyst`:            "~",
	}
	payload := map[string]string{
		"poc": `type C:\Users\analyst\artex\data\payload.txt`,
		"raw": "/tmp/target.sh",
	}
	encoded, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	redacted := RedactHostPaths(string(encoded), roots)
	if strings.Contains(redacted, "analyst") {
		t.Fatalf("host user name leaked through JSON:\n%s", redacted)
	}
	var decoded map[string]string
	if err := json.Unmarshal([]byte(redacted), &decoded); err != nil {
		t.Fatalf("redacted JSON is invalid: %v\n%s", err, redacted)
	}
	if !strings.Contains(decoded["poc"], "<workspace>") {
		t.Fatalf("workspace root not masked: %q", decoded["poc"])
	}
	if decoded["raw"] != "/tmp/target.sh" {
		t.Fatalf("target-side path was rewritten: %q", decoded["raw"])
	}
}

func TestHostPathReplacementsUsesWorkspace(t *testing.T) {
	roots := HostPathReplacements(`C:\Users\analyst\artex\data`)
	if got := roots[`C:\Users\analyst\artex\data`]; got != "<workspace>" {
		t.Fatalf("workspace placeholder = %q", got)
	}
	if got := HostPathReplacements("  ")[""]; got != "" {
		t.Fatalf("blank workspace produced a root: %q", got)
	}
}
