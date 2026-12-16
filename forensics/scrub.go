package forensics

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
)

// Redacted replaces credential values in stored conversation transcripts.
const Redacted = "[REDACTED]"

var (
	// JSON field forms first: verbose tool payloads often carry whole headers
	// or credentials as object members, either as plain JSON or as JSON
	// embedded in a message string (whose quotes arrive backslash-escaped).
	jsonAuthField   = regexp.MustCompile(`(?i)(\\*"(?:proxy-)?authorization\\*"\s*:\s*\\*")(bearer|basic|digest|token)(\s+)[^"\\]{4,}(\\*")`)
	jsonCookieField = regexp.MustCompile(`(?i)(\\*"(?:set-cookie|cookie)\\*"\s*:\s*\\*")[^"\\]{4,}(\\*")`)
	jsonSecretField = regexp.MustCompile(`(?i)(\\*"(?:password|passwd|pass|secret|api[_-]?key|apikey|token|access_token|refresh_token|session_token|session_id)\\*"\s*:\s*\\*")[^"\\]+(\\*")`)

	// Textual header lines captured inside messages or tool output. The leading
	// \"\\n\" alternative lets a header that follows an escaped newline inside a
	// JSON string still match (the escape's trailing \"n\" is a word character,
	// so \\b would not fire there).
	authHeaderText   = regexp.MustCompile(`(?i)(\\n|\b)(proxy-authorization|authorization)(\s*:\s*)(bearer|basic|digest|token)(\s+)[A-Za-z0-9._~+/=-]{8,}`)
	cookieHeaderText = regexp.MustCompile(`(?i)(\\n|\b)(set-cookie|cookie)(\s*:\s*)[^\r\n"\\]{4,}`)

	// URL query / form encoded credentials.
	querySecret = regexp.MustCompile(`(?i)([?&](?:password|passwd|pass|secret|token|access_token|refresh_token|api[_-]?key|apikey|session[_-]?id)=)[^&\s"'<>\\]{4,}`)
	// key=value / key: value assignments in command lines and logs.
	assignSecret = regexp.MustCompile(`(?i)(\\n|\b)(password|passwd|secret|token|api[_-]?key|apikey|access[_-]?token|refresh[_-]?token)(\s*[=:]\s*)[^\s"'&;,\\<>]{4,}`)
)

// ScrubSecrets replaces credential-looking values in text. Replacements only
// insert the placeholder inside existing values, never quotes, backslashes or
// newlines, so a JSON string or JSONL record that was valid stays valid.
// Running it twice produces the same output.
func ScrubSecrets(text string) (string, bool) {
	if text == "" {
		return text, false
	}
	out := text
	out = jsonAuthField.ReplaceAllString(out, `${1}${2}${3}`+Redacted+`${4}`)
	out = jsonCookieField.ReplaceAllString(out, `${1}`+Redacted+`${2}`)
	out = jsonSecretField.ReplaceAllString(out, `${1}`+Redacted+`${2}`)
	out = authHeaderText.ReplaceAllString(out, `${1}${2}${3}${4}${5}`+Redacted)
	out = cookieHeaderText.ReplaceAllString(out, `${1}${2}${3}`+Redacted)
	out = querySecret.ReplaceAllString(out, `${1}`+Redacted)
	out = assignSecret.ReplaceAllString(out, `${1}${2}${3}`+Redacted)
	return out, out != text
}

// ScrubTranscriptFile rewrites a JSONL transcript in place, redacting
// credential-looking values line by line. A line that was valid JSON is kept
// byte-identical if scrubbing would make it invalid. changed=false means
// nothing matched and the file is untouched.
func ScrubTranscriptFile(path string) (changed bool, err error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return false, err
	}
	lines := bytes.Split(data, []byte("\n"))
	out := make([][]byte, len(lines))
	for i, line := range lines {
		if len(bytes.TrimSpace(line)) == 0 {
			out[i] = line
			continue
		}
		wasValid := json.Valid(line)
		scrubbed, lineChanged := ScrubSecrets(string(line))
		if lineChanged && wasValid && !json.Valid([]byte(scrubbed)) {
			scrubbed, lineChanged = string(line), false
		}
		if lineChanged {
			changed = true
		}
		out[i] = []byte(scrubbed)
	}
	if !changed {
		return false, nil
	}
	st, err := os.Stat(path)
	if err != nil {
		return false, err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".scrub-*.tmp")
	if err != nil {
		return false, err
	}
	tmpName := tmp.Name()
	defer func() {
		if err != nil {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err = tmp.Write(bytes.Join(out, []byte("\n"))); err != nil {
		_ = tmp.Close()
		return false, err
	}
	if err = tmp.Chmod(st.Mode().Perm()); err != nil {
		_ = tmp.Close()
		return false, err
	}
	if err = tmp.Sync(); err != nil {
		_ = tmp.Close()
		return false, err
	}
	if err = tmp.Close(); err != nil {
		return false, err
	}
	if err = os.Rename(tmpName, path); err != nil {
		return false, fmt.Errorf("replace transcript: %w", err)
	}
	return true, nil
}
