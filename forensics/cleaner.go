// Package forensics tracks where a run leaves traces and cleans up the local
// ones while keeping retained evidence (traffic records, findings, evidence
// store, reports) intact.
package forensics

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// Trace scopes.
const (
	ScopeHost    = "host"    // local filesystem outside the sandbox container
	ScopeSandbox = "sandbox" // sandbox container
	ScopeTarget  = "target"  // artifact left on the tested target
)

// Trace kinds.
const (
	KindFile       = "file"
	KindDir        = "dir"
	KindContainer  = "container"
	KindTranscript = "transcript"
	KindNote       = "note"
)

// Ledger statuses.
const (
	StatusPending = "pending"
	StatusCleaned = "cleaned"
	StatusMissing = "missing"
	StatusSkipped = "skipped"
	StatusFailed  = "failed"
)

// Clean outcomes.
const (
	OutcomeWouldRemove = "would_remove"
	OutcomeRemoved     = "removed"
	OutcomeMissing     = "missing"
	OutcomeSkipped     = "skipped"
	OutcomeFailed      = "failed"
)

// Trace is one ledger row: a place a run may have left an artifact.
type Trace struct {
	ID     int64  `json:"id"`
	TaskID int64  `json:"task_id"`
	Scope  string `json:"scope"`
	Kind   string `json:"kind"`
	Target string `json:"target"` // absolute host path for host traces; label otherwise
	Origin string `json:"origin"` // producer: tmp, browser_profile, transcript, sandbox, agent, ...
	Detail string `json:"detail,omitempty"`
	Status string `json:"status"`
	Note   string `json:"note,omitempty"`
}

// Result is the outcome for one trace in a cleanup run.
type Result struct {
	Trace   Trace
	Outcome string
	Err     string
	Note    string
}

// Status maps an outcome onto the ledger status.
func (r Result) Status() string {
	switch r.Outcome {
	case OutcomeRemoved, OutcomeWouldRemove:
		return StatusCleaned
	case OutcomeMissing:
		return StatusMissing
	case OutcomeFailed:
		return StatusFailed
	default:
		return StatusSkipped
	}
}

// forbiddenComponents are retained-evidence directories a cleanup must never
// delete, even if a recorded trace points into them.
var forbiddenComponents = map[string]bool{
	"findings": true,
	"evidence": true,
}

// Cleaner removes the host-side file/dir traces that resolve inside Roots.
// Every other trace (target notes, transcripts, containers) is reported as
// skipped: those are handled by their own owner or cannot be reached from here.
type Cleaner struct {
	Roots  []string
	DryRun bool
}

// Clean processes traces independently. It is idempotent: an already absent
// target reports missing, a previously cleaned trace reports skipped, and a
// second run over the same input changes nothing.
func (c Cleaner) Clean(traces []Trace) []Result {
	out := make([]Result, 0, len(traces))
	for _, t := range traces {
		out = append(out, c.cleanOne(t))
	}
	return out
}

func (c Cleaner) cleanOne(t Trace) Result {
	res := Result{Trace: t}
	if t.Status == StatusCleaned {
		res.Outcome, res.Note = OutcomeSkipped, "already cleaned"
		return res
	}
	if t.Scope != ScopeHost || (t.Kind != KindFile && t.Kind != KindDir) {
		res.Outcome, res.Note = OutcomeSkipped, "not a host filesystem trace"
		return res
	}
	path, root, reason := confine(t.Target, c.Roots)
	if reason != "" {
		res.Outcome, res.Note = OutcomeSkipped, reason
		return res
	}
	if rel, err := filepath.Rel(root, path); err == nil {
		for _, seg := range strings.Split(filepath.ToSlash(rel), "/") {
			if forbiddenComponents[strings.ToLower(seg)] {
				res.Outcome, res.Note = OutcomeSkipped, "retained evidence path"
				return res
			}
		}
	}
	lfi, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			res.Outcome = OutcomeMissing
			return res
		}
		res.Outcome, res.Err = OutcomeFailed, err.Error()
		return res
	}
	if lfi.Mode()&os.ModeSymlink != 0 {
		res.Outcome, res.Note = OutcomeSkipped, "symlink refused"
		return res
	}
	if lfi.IsDir() && t.Kind != KindDir {
		res.Outcome, res.Note = OutcomeSkipped, "kind mismatch"
		return res
	}
	if !lfi.IsDir() && t.Kind != KindFile {
		res.Outcome, res.Note = OutcomeSkipped, "kind mismatch"
		return res
	}
	if c.DryRun {
		res.Outcome = OutcomeWouldRemove
		return res
	}
	if err := os.RemoveAll(path); err != nil {
		res.Outcome, res.Err = OutcomeFailed, err.Error()
		return res
	}
	if _, err := os.Lstat(path); err == nil {
		res.Outcome, res.Err = OutcomeFailed, "still present after remove"
		return res
	} else if !errors.Is(err, os.ErrNotExist) {
		res.Outcome, res.Err = OutcomeFailed, err.Error()
		return res
	}
	res.Outcome = OutcomeRemoved
	return res
}

// confine resolves candidate against the allowed roots. It refuses the root
// itself, anything outside every root, and symlink escapes (both the final
// component and any parent).
func confine(candidate string, roots []string) (path, root, reason string) {
	candidate = strings.TrimSpace(candidate)
	if candidate == "" {
		return "", "", "empty target"
	}
	candAbs, err := filepath.Abs(candidate)
	if err != nil {
		return "", "", "invalid target"
	}
	for _, r := range roots {
		r = strings.TrimSpace(r)
		if r == "" {
			continue
		}
		rootAbs, err := filepath.Abs(r)
		if err != nil {
			continue
		}
		rootReal, err := evalDeepest(rootAbs)
		if err != nil {
			continue
		}
		candReal, err := evalDeepest(candAbs)
		if err != nil {
			continue
		}
		if within(rootReal, candReal) {
			return candReal, rootReal, ""
		}
	}
	return "", "", "outside allowed roots"
}

func within(root, candidate string) bool {
	rel, err := filepath.Rel(root, candidate)
	if err != nil {
		return false
	}
	return rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator))
}

// evalDeepest resolves symlinks for the deepest existing ancestor of p and
// re-attaches any non-existent trailing components (same rule the sandbox path
// confinement uses).
func evalDeepest(p string) (string, error) {
	p = filepath.Clean(p)
	if real, err := filepath.EvalSymlinks(p); err == nil {
		return real, nil
	}
	var tail []string
	cur := p
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			return p, nil
		}
		tail = append([]string{filepath.Base(cur)}, tail...)
		cur = parent
		if real, err := filepath.EvalSymlinks(cur); err == nil {
			return filepath.Clean(filepath.Join(append([]string{real}, tail...)...)), nil
		}
	}
}
