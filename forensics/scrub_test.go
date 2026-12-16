package forensics

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestScrubSecretsRedactsCredentials(t *testing.T) {
	cases := []struct {
		name   string
		in     string
		absent []string
	}{
		{
			name:   "plain header text",
			in:     `{"text":"Authorization: Bearer eyJhbGciOiJIUzI1NiJ9.payload.sig"}`,
			absent: []string{"eyJhbGciOiJIUzI1NiJ9"},
		},
		{
			name:   "header after escaped newline",
			in:     `{"text":"GET /api HTTP/1.1\nHost: target.example\nAuthorization: Bearer eyJhbGciOiJIUzI1NiJ9.payload.sig"}`,
			absent: []string{"eyJhbGciOiJIUzI1NiJ9"},
		},
		{
			name:   "escaped json header",
			in:     `{"text":"{\"authorization\":\"Bearer secret12345\"}"}`,
			absent: []string{"secret12345"},
		},
		{
			name:   "json credential fields",
			in:     `{"cookie":"SESSION=abc123; csrf=xyz","password":"hunter2","token":"tok_123456"}`,
			absent: []string{"SESSION=abc123", "hunter2", "tok_123456"},
		},
		{
			name:   "cookie header line",
			in:     `{"text":"Cookie: session=abc123; theme=dark\nnext line"}`,
			absent: []string{"session=abc123"},
		},
		{
			name:   "query parameter",
			in:     `{"url":"https://target/login?token=abcdef123&next=home"}`,
			absent: []string{"abcdef123"},
		},
		{
			name:   "command assignment",
			in:     `{"command":"mysql -u root --password=hunter2 -e 'select 1'"}`,
			absent: []string{"hunter2"},
		},
	}
	for _, tc := range cases {
		out, changed := ScrubSecrets(tc.in)
		if !changed {
			t.Fatalf("%s: not changed: %s", tc.name, tc.in)
		}
		if !strings.Contains(out, Redacted) {
			t.Fatalf("%s: missing placeholder: %s", tc.name, out)
		}
		for _, secret := range tc.absent {
			if strings.Contains(out, secret) {
				t.Fatalf("%s: secret %q survived: %s", tc.name, secret, out)
			}
		}
		if json.Valid([]byte(tc.in)) && !json.Valid([]byte(out)) {
			t.Fatalf("%s: scrubbed output is not valid JSON: %s", tc.name, out)
		}
		if again, changedAgain := ScrubSecrets(out); changedAgain || again != out {
			t.Fatalf("%s: not idempotent: %q -> %q", tc.name, out, again)
		}
	}
}

func TestScrubSecretsLeavesOrdinaryTextAlone(t *testing.T) {
	in := `{"text":"GET /api/users HTTP/1.1\nHost: target.example\nAccept: application/json"}`
	out, changed := ScrubSecrets(in)
	if changed || out != in {
		t.Fatalf("ordinary text changed: %s", out)
	}
}

func TestScrubTranscriptFileAtomicAndIdempotent(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "exp1-worker-i2.jsonl")
	dirty := `{"type":"message","message":{"content":"Authorization: Bearer abcdef123456"}}`
	clean := `{"type":"boundary","note":"nothing secret here"}`
	if err := os.WriteFile(path, []byte(dirty+"\n"+clean+"\n"), 0o640); err != nil {
		t.Fatal(err)
	}

	changed, err := ScrubTranscriptFile(path)
	if err != nil || !changed {
		t.Fatalf("scrub = (%v, %v), want (true, nil)", changed, err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	if len(lines) != 2 {
		t.Fatalf("line count = %d, want 2", len(lines))
	}
	for i, line := range lines {
		if !json.Valid([]byte(line)) {
			t.Fatalf("line %d is not valid JSON after scrub: %s", i, line)
		}
	}
	if strings.Contains(string(data), "abcdef123456") {
		t.Fatalf("secret survived: %s", data)
	}
	if lines[1] != clean {
		t.Fatalf("clean line changed: %s", lines[1])
	}
	if runtime.GOOS != "windows" {
		if st, err := os.Stat(path); err != nil || st.Mode().Perm() != 0o640 {
			t.Fatalf("mode = %v (err %v), want 0640", st, err)
		}
	}

	changed, err = ScrubTranscriptFile(path)
	if err != nil || changed {
		t.Fatalf("second scrub = (%v, %v), want (false, nil)", changed, err)
	}
	after, _ := os.ReadFile(path)
	if string(after) != string(data) {
		t.Fatalf("idempotent rerun rewrote the file")
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Fatalf("leftover temp files: %v", entries)
	}
}
