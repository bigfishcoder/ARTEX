package server

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/forensics"
	"github.com/Autumn-27/artex/internal/sandbox"
	"github.com/Autumn-27/artex/internal/toolguard"
)

// Anti-forensics settings. Cleanup on task finish is on by default; inline
// per-command cleanup is opt-in because it adds two directory snapshots to
// every local bash invocation.
const (
	settingForensicsCleanupOnFinish = "forensics_cleanup_on_finish"
	settingForensicsInlineCleanup   = "forensics_inline_cleanup"
)

// forensicsCleanupOnFinish reports whether terminal tasks should run the local
// trace cleanup pass.
func forensicsCleanupOnFinish(pg *db.DB) bool {
	if pg == nil {
		return true
	}
	return pg.GetBool(settingForensicsCleanupOnFinish, true)
}

// forensicsInlineCleanup reports whether local bash should delete files a
// command spilled into the task's private temp dir right after the command.
func forensicsInlineCleanup(pg *db.DB) bool {
	if pg == nil {
		return false
	}
	return pg.GetBool(settingForensicsInlineCleanup, false)
}

// applyForensicsInlineCleanup pushes the persisted inline-cleanup switch into
// the tool guard. Called at startup and after every settings save.
func applyForensicsInlineCleanup(pg *db.DB) {
	toolguard.SetInlineCleanup(forensicsInlineCleanup(pg))
}

// Audit outcomes beyond forensics.Outcome* (removed/would_remove/missing/
// skipped/failed): transcripts are rewritten rather than deleted, and the
// sandbox container is removed as one unit.
const (
	forensicsOutcomeScrubbed   = "scrubbed"
	forensicsOutcomeWouldScrub = "would_scrub"
	forensicsOutcomeClean      = "clean"
	forensicsOutcomeContainer  = "container_removed"
)

// serverTraceRecorder persists target-side artifact registrations written by
// the agent's record_trace tool.
type serverTraceRecorder struct{ s *Server }

func (r serverTraceRecorder) RecordTrace(ctx context.Context, taskID int64, kind, target, note string) (int64, error) {
	if r.s == nil || r.s.m == nil || r.s.m.pg == nil {
		return 0, errors.New("反取证账本不可用（数据库未连接）")
	}
	if taskID <= 0 {
		return 0, errors.New("缺少任务 ID")
	}
	target = strings.TrimSpace(target)
	if target == "" {
		return 0, errors.New("target 必填")
	}
	kind = strings.ToLower(strings.TrimSpace(kind))
	if kind == "" {
		kind = "other"
	}
	return r.s.m.pg.UpsertForensicTrace(ctx, db.ForensicTrace{
		TaskID: taskID,
		Scope:  forensics.ScopeTarget,
		Kind:   kind,
		Target: target,
		Origin: "agent",
		Status: forensics.StatusPending,
		Note:   strings.TrimSpace(note),
	})
}

// forensicsTraceResult is one trace's outcome in an audit row's detail JSON.
type forensicsTraceResult struct {
	Scope   string `json:"scope"`
	Kind    string `json:"kind"`
	Target  string `json:"target"`
	Origin  string `json:"origin,omitempty"`
	Outcome string `json:"outcome"`
	Note    string `json:"note,omitempty"`
	Err     string `json:"error,omitempty"`
}

// forensicsAuditDetail is stored in forensic_cleanups.detail.
type forensicsAuditDetail struct {
	TaskID  int64                  `json:"task_id"`
	DryRun  bool                   `json:"dry_run"`
	Results []forensicsTraceResult `json:"results"`
}

// forensicsInFlight prevents two cleanup passes for the same task overlapping
// (e.g. a terminal transition racing a manual run).
var forensicsInFlight sync.Map

// onTaskTerminalForensics is the Manager terminal hook: it runs the cleanup
// only when the setting is enabled.
func (s *Server) onTaskTerminalForensics(taskID string) {
	if s == nil || s.m == nil || s.m.pg == nil {
		return
	}
	if !forensicsCleanupOnFinish(s.m.pg) {
		return
	}
	s.runTaskForensics(taskID, "task_terminal", false)
}

// runTaskForensics collects a task's local traces, cleans the temporary ones,
// scrubs credentials from its transcripts, removes its sandbox container and
// records one audit row. Retained evidence (traffic records, findings,
// evidence store, reports) is never a cleanup target.
func (s *Server) runTaskForensics(taskID, trigger string, dryRun bool) {
	if s == nil || s.m == nil || s.m.pg == nil {
		return
	}
	n, err := strconv.ParseInt(strings.TrimSpace(taskID), 10, 64)
	if err != nil || n <= 0 {
		return
	}
	if _, loaded := forensicsInFlight.LoadOrStore(n, struct{}{}); loaded {
		return
	}
	defer forensicsInFlight.Delete(n)

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	mode := "apply"
	if dryRun {
		mode = "dry_run"
	}

	pg := s.m.pg
	dataDir := strings.TrimSpace(s.m.dir)
	taskDir := filepath.Join(dataDir, "tasks", strconv.FormatInt(n, 10))
	expID := int64(0)
	if pt, err := pg.GetTask(n); err != nil {
		log.Printf("[forensics] 读取任务 %d 失败: %v", n, err)
	} else if pt != nil {
		expID = pt.ExplorationID
	}

	// Merge the persisted ledger with the paths found on disk now: previously
	// recorded rows are re-examined (missing targets report missing) while new
	// paths are registered.
	existing, err := pg.ListForensicTraces(ctx, n)
	if err != nil {
		log.Printf("[forensics] 读取任务 %d 痕迹账本失败: %v", n, err)
	}
	merged := map[string]db.ForensicTrace{}
	order := make([]string, 0, len(existing))
	add := func(t db.ForensicTrace) {
		key := t.Scope + "\x00" + t.Kind + "\x00" + t.Target
		old, ok := merged[key]
		if !ok {
			order = append(order, key)
		} else if t.ID == 0 {
			t.ID = old.ID
		}
		merged[key] = t
	}
	for _, t := range existing {
		add(t)
	}
	for _, t := range taskHostTraceTargets(taskDir) {
		row := db.ForensicTrace{
			TaskID: n, Scope: t.Scope, Kind: t.Kind, Target: t.Target,
			Origin: t.Origin, Status: forensics.StatusPending,
		}
		if !dryRun {
			id, err := pg.UpsertForensicTrace(ctx, row)
			if err != nil {
				log.Printf("[forensics] 登记任务 %d 痕迹 %s 失败: %v", n, t.Target, err)
			} else {
				row.ID = id
			}
		}
		add(row)
	}

	auditID := int64(0)
	if id, err := pg.InsertForensicCleanup(ctx, db.ForensicCleanup{TaskID: n, Mode: mode, Trigger: trigger}); err != nil {
		log.Printf("[forensics] 创建任务 %d 清理审计失败: %v", n, err)
	} else {
		auditID = id
	}

	results := make([]forensicsTraceResult, 0, len(order))
	applyStatus := func(row db.ForensicTrace, status, note string) {
		if dryRun || row.ID == 0 {
			return
		}
		if err := pg.UpdateForensicTraceStatus(ctx, row.ID, status, note); err != nil {
			log.Printf("[forensics] 更新痕迹 %d 状态失败: %v", row.ID, err)
		}
	}

	// Host file/dir traces go through the confined cleaner.
	hostRows := make([]db.ForensicTrace, 0, len(order))
	hostTraces := make([]forensics.Trace, 0, len(order))
	for _, key := range order {
		row := merged[key]
		if row.Scope != forensics.ScopeHost {
			continue
		}
		if row.Kind != forensics.KindFile && row.Kind != forensics.KindDir {
			continue
		}
		hostRows = append(hostRows, row)
		hostTraces = append(hostTraces, forensics.Trace{
			ID: row.ID, TaskID: row.TaskID, Scope: row.Scope, Kind: row.Kind,
			Target: row.Target, Origin: row.Origin, Detail: row.Detail,
			Status: row.Status, Note: row.Note,
		})
	}
	if len(hostTraces) > 0 {
		cleaner := forensics.Cleaner{Roots: []string{dataDir}, DryRun: dryRun}
		for i, r := range cleaner.Clean(hostTraces) {
			row := hostRows[i]
			note := r.Note
			if note == "" {
				note = r.Outcome
			}
			status := r.Status()
			if row.Status == forensics.StatusCleaned && r.Outcome == forensics.OutcomeSkipped {
				// Already cleaned by an earlier pass: keep the ledger's cleaned
				// state instead of downgrading it to skipped.
				status = forensics.StatusCleaned
			}
			applyStatus(row, status, note)
			results = append(results, forensicsTraceResult{
				Scope: row.Scope, Kind: row.Kind, Target: row.Target, Origin: row.Origin,
				Outcome: r.Outcome, Note: r.Note, Err: r.Err,
			})
		}
	}

	// Transcripts are retained as conversation records, but credentials inside
	// them are rewritten to [REDACTED].
	seenTranscript := map[string]bool{}
	for _, path := range taskTranscriptPaths(dataDir, expID) {
		seenTranscript[path] = true
		res := scrubTranscriptPath(path, dryRun)
		row := db.ForensicTrace{
			TaskID: n, Scope: forensics.ScopeHost, Kind: forensics.KindTranscript,
			Target: path, Origin: "transcript", Status: forensics.StatusPending,
		}
		if !dryRun {
			if id, err := pg.UpsertForensicTrace(ctx, row); err != nil {
				log.Printf("[forensics] 登记任务 %d 转写 %s 失败: %v", n, path, err)
			} else {
				row.ID = id
			}
		}
		status := forensics.StatusCleaned
		switch res.Outcome {
		case forensics.OutcomeMissing:
			status = forensics.StatusMissing
		case forensics.OutcomeFailed:
			status = forensics.StatusFailed
		case forensics.OutcomeSkipped:
			status = forensics.StatusSkipped
		}
		note := res.Note
		if note == "" {
			note = res.Outcome
		}
		applyStatus(row, status, note)
		results = append(results, res)
	}

	// Sandbox task container: its /workspace is bind-mounted onto the task dir
	// (handled above), so removing the container clears everything else it held.
	if res, name, ok := cleanupTaskSandbox(ctx, n, dryRun); ok {
		row := db.ForensicTrace{
			TaskID: n, Scope: forensics.ScopeSandbox, Kind: forensics.KindContainer,
			Target: name, Origin: "sandbox", Status: forensics.StatusPending,
		}
		if !dryRun {
			if id, err := pg.UpsertForensicTrace(ctx, row); err != nil {
				log.Printf("[forensics] 登记任务 %d 沙箱容器失败: %v", n, err)
			} else {
				row.ID = id
			}
		}
		status := forensics.StatusCleaned
		if res.Outcome == forensics.OutcomeFailed {
			status = forensics.StatusFailed
		}
		applyStatus(row, status, res.Note)
		results = append(results, res)
	}

	// Carry-over rows whose file is gone, and target-side artifacts that the
	// agent registered: those stay in the ledger for manual disposal on target.
	for _, key := range order {
		row := merged[key]
		switch {
		case row.Scope == forensics.ScopeHost && row.Kind == forensics.KindTranscript && !seenTranscript[row.Target]:
			applyStatus(row, forensics.StatusMissing, "transcript file not found")
			results = append(results, forensicsTraceResult{
				Scope: row.Scope, Kind: row.Kind, Target: row.Target, Origin: row.Origin,
				Outcome: forensics.OutcomeMissing,
			})
		case row.Scope == forensics.ScopeTarget:
			results = append(results, forensicsTraceResult{
				Scope: row.Scope, Kind: row.Kind, Target: row.Target, Origin: row.Origin,
				Outcome: forensics.OutcomeSkipped,
				Note:    "target-side trace: dispose of it on the target manually",
			})
		}
	}

	cleaned, missing, skipped, failed := forensicsCounts(results)
	detail, _ := json.Marshal(forensicsAuditDetail{TaskID: n, DryRun: dryRun, Results: results})
	if auditID != 0 {
		if err := pg.FinishForensicCleanup(ctx, auditID, db.ForensicCleanup{
			Total: len(results), Cleaned: cleaned, Missing: missing, Skipped: skipped, Failed: failed, Detail: detail,
		}); err != nil {
			log.Printf("[forensics] 写入任务 %d 清理审计结果失败: %v", n, err)
		}
	}
	if failed > 0 {
		log.Printf("[forensics] 任务 %d 清理完成：total=%d cleaned=%d missing=%d skipped=%d failed=%d",
			n, len(results), cleaned, missing, skipped, failed)
	}
}

// taskHostTraceTargets lists the task-scoped temporary host paths a run may
// leave behind. Missing paths are still returned: the cleaner reports them as
// missing without failing the pass. Findings, evidence, uploads and the
// worker's own files in i<id>/ stay out of this list on purpose.
func taskHostTraceTargets(taskDir string) []forensics.Trace {
	taskDir = strings.TrimSpace(taskDir)
	if taskDir == "" {
		return nil
	}
	out := []forensics.Trace{{
		Scope: forensics.ScopeHost, Kind: forensics.KindDir,
		Target: filepath.Join(taskDir, ".tmp"), Origin: "task_tmp", Status: forensics.StatusPending,
	}}
	entries, err := os.ReadDir(taskDir)
	if err != nil {
		return out
	}
	for _, e := range entries {
		if !e.IsDir() || !isIntentRunDir(e.Name()) {
			continue
		}
		runDir := filepath.Join(taskDir, e.Name())
		out = append(out,
			forensics.Trace{Scope: forensics.ScopeHost, Kind: forensics.KindDir, Target: filepath.Join(runDir, ".tmp"), Origin: "run_tmp", Status: forensics.StatusPending},
			forensics.Trace{Scope: forensics.ScopeHost, Kind: forensics.KindDir, Target: filepath.Join(runDir, "cmd-output"), Origin: "cmd_output", Status: forensics.StatusPending},
			forensics.Trace{Scope: forensics.ScopeHost, Kind: forensics.KindDir, Target: filepath.Join(runDir, ".th"), Origin: "tool_output_archive", Status: forensics.StatusPending},
		)
	}
	return out
}

// isIntentRunDir reports whether name is a worker run dir ("i" + intent ID).
func isIntentRunDir(name string) bool {
	if len(name) < 2 || name[0] != 'i' {
		return false
	}
	_, err := strconv.ParseInt(name[1:], 10, 64)
	return err == nil
}

// taskTranscriptPaths lists the transcript files (and sidechain dirs) owned by
// an exploration: <dataDir>/transcripts/exp<expID>-*. The trailing dash keeps
// exploration 12 from matching 123.
func taskTranscriptPaths(dataDir string, expID int64) []string {
	dataDir = strings.TrimSpace(dataDir)
	if dataDir == "" || expID <= 0 {
		return nil
	}
	dir := filepath.Join(dataDir, "transcripts")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	prefix := "exp" + strconv.FormatInt(expID, 10) + "-"
	var out []string
	for _, e := range entries {
		name := e.Name()
		if !strings.HasPrefix(name, prefix) {
			continue
		}
		if !e.IsDir() && !strings.HasSuffix(name, ".jsonl") {
			continue
		}
		out = append(out, filepath.Join(dir, name))
	}
	return out
}

// scrubTranscriptPath scrubs one transcript file, or every .jsonl file inside
// a sidechain directory. It never deletes the record itself.
func scrubTranscriptPath(path string, dryRun bool) forensicsTraceResult {
	res := forensicsTraceResult{
		Scope: forensics.ScopeHost, Kind: forensics.KindTranscript,
		Target: path, Origin: "transcript",
	}
	info, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			res.Outcome = forensics.OutcomeMissing
			return res
		}
		res.Outcome, res.Err = forensics.OutcomeFailed, err.Error()
		return res
	}
	if info.Mode()&os.ModeSymlink != 0 {
		res.Outcome, res.Note = forensics.OutcomeSkipped, "symlink refused"
		return res
	}
	if !info.IsDir() {
		return scrubTranscriptFileInto(res, path, dryRun)
	}
	anyChange := false
	var firstErr error
	_ = filepath.WalkDir(path, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			if firstErr == nil {
				firstErr = walkErr
			}
			return walkErr
		}
		if d.IsDir() || !strings.HasSuffix(d.Name(), ".jsonl") || d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		sub := scrubTranscriptFileInto(forensicsTraceResult{}, p, dryRun)
		if sub.Outcome == forensics.OutcomeFailed {
			if firstErr == nil {
				firstErr = errors.New(sub.Err)
			}
			return errors.New(sub.Err)
		}
		if sub.Outcome == forensicsOutcomeScrubbed || sub.Outcome == forensicsOutcomeWouldScrub {
			anyChange = true
		}
		return nil
	})
	if firstErr != nil {
		res.Outcome, res.Err = forensics.OutcomeFailed, firstErr.Error()
		return res
	}
	switch {
	case anyChange && dryRun:
		res.Outcome, res.Note = forensicsOutcomeWouldScrub, "credentials found"
	case anyChange:
		res.Outcome, res.Note = forensicsOutcomeScrubbed, "credentials redacted"
	default:
		res.Outcome, res.Note = forensicsOutcomeClean, "no credentials found"
	}
	return res
}

func scrubTranscriptFileInto(res forensicsTraceResult, path string, dryRun bool) forensicsTraceResult {
	if dryRun {
		changed, err := transcriptWouldChange(path)
		if err != nil {
			res.Outcome, res.Err = forensics.OutcomeFailed, err.Error()
			return res
		}
		if changed {
			res.Outcome, res.Note = forensicsOutcomeWouldScrub, "credentials found"
		} else {
			res.Outcome, res.Note = forensicsOutcomeClean, "no credentials found"
		}
		return res
	}
	changed, err := forensics.ScrubTranscriptFile(path)
	if err != nil {
		res.Outcome, res.Err = forensics.OutcomeFailed, err.Error()
		return res
	}
	if changed {
		res.Outcome, res.Note = forensicsOutcomeScrubbed, "credentials redacted"
	} else {
		res.Outcome, res.Note = forensicsOutcomeClean, "no credentials found"
	}
	return res
}

func transcriptWouldChange(path string) (bool, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return false, err
	}
	_, changed := forensics.ScrubSecrets(string(b))
	return changed, nil
}

// cleanupTaskSandbox removes the task's sandbox container when sandbox mode is
// enabled. The container's /workspace is bind-mounted onto the task dir, so
// this only has to drop the container itself.
func cleanupTaskSandbox(ctx context.Context, taskID int64, dryRun bool) (forensicsTraceResult, string, bool) {
	mgr := sandbox.Default()
	if mgr == nil || !mgr.Enabled() {
		return forensicsTraceResult{}, "", false
	}
	target := sandbox.Target{Scope: sandbox.ScopeTask, OwnerID: strconv.FormatInt(taskID, 10)}
	name := mgr.Config().ContainerName(target)
	res := forensicsTraceResult{
		Scope: forensics.ScopeSandbox, Kind: forensics.KindContainer,
		Target: name, Origin: "sandbox",
	}
	if dryRun {
		res.Outcome, res.Note = forensics.OutcomeWouldRemove, "would remove task container"
		return res, name, true
	}
	if err := mgr.Remove(ctx, target); err != nil {
		res.Outcome, res.Err = forensics.OutcomeFailed, err.Error()
		return res, name, true
	}
	res.Outcome, res.Note = forensicsOutcomeContainer, "task container removed"
	return res, name, true
}

// forensicsCounts buckets a run's results into the audit row counters.
func forensicsCounts(results []forensicsTraceResult) (cleaned, missing, skipped, failed int) {
	for _, r := range results {
		switch r.Outcome {
		case forensics.OutcomeRemoved, forensics.OutcomeWouldRemove, forensicsOutcomeScrubbed, forensicsOutcomeWouldScrub, forensicsOutcomeClean, forensicsOutcomeContainer:
			cleaned++
		case forensics.OutcomeMissing:
			missing++
		case forensics.OutcomeFailed:
			failed++
		default:
			skipped++
		}
	}
	return
}
