package db

import (
	"context"
	"encoding/json"
)

// ForensicTrace is one row of the anti-forensics ledger: where a task may have
// left an artifact and what cleanup did about it.
type ForensicTrace struct {
	ID     int64
	TaskID int64
	Scope  string
	Kind   string
	Target string
	Origin string
	Detail string
	Status string
	Note   string
}

// ForensicCleanup is one run's audit row (including dry runs).
type ForensicCleanup struct {
	ID      int64
	TaskID  int64
	Mode    string // dry_run | apply
	Trigger string // task_terminal | manual | ...
	Total   int
	Cleaned int
	Missing int
	Skipped int
	Failed  int
	Detail  json.RawMessage
}

func detailJSON(raw []byte) string {
	if len(raw) == 0 || !json.Valid(raw) {
		return "{}"
	}
	return string(raw)
}

// UpsertForensicTrace records a trace, idempotent on (task_id, scope, kind,
// target). Re-recording an existing trace resets it to pending so a later
// cleanup pass re-examines it (e.g. after a task is reopened and writes the
// same path again).
func (d *DB) UpsertForensicTrace(ctx context.Context, t ForensicTrace) (int64, error) {
	status := t.Status
	if status == "" {
		status = "pending"
	}
	var id int64
	err := d.QueryRowContext(ctx, `
INSERT INTO forensic_traces (task_id, scope, kind, target, origin, detail, status, note)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
ON CONFLICT (task_id, scope, kind, target) DO UPDATE
SET origin = EXCLUDED.origin,
    detail = EXCLUDED.detail,
    status = EXCLUDED.status,
    note = EXCLUDED.note,
    updated_at = now()
RETURNING id`,
		t.TaskID, t.Scope, t.Kind, t.Target, t.Origin, t.Detail, status, t.Note).Scan(&id)
	return id, err
}

// ListForensicTraces returns a task's ledger rows in creation order.
func (d *DB) ListForensicTraces(ctx context.Context, taskID int64) ([]ForensicTrace, error) {
	rows, err := d.QueryContext(ctx, `
SELECT id, task_id, scope, kind, target, origin, detail, status, note
FROM forensic_traces WHERE task_id = $1 ORDER BY id`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ForensicTrace
	for rows.Next() {
		var t ForensicTrace
		if err := rows.Scan(&t.ID, &t.TaskID, &t.Scope, &t.Kind, &t.Target, &t.Origin, &t.Detail, &t.Status, &t.Note); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// UpdateForensicTraceStatus writes the outcome of a cleanup pass for one row.
func (d *DB) UpdateForensicTraceStatus(ctx context.Context, id int64, status, note string) error {
	_, err := d.ExecContext(ctx, `
UPDATE forensic_traces
SET status = $2,
    note = $3,
    updated_at = now(),
    cleaned_at = CASE WHEN $2 IN ('cleaned', 'missing') THEN COALESCE(cleaned_at, now()) ELSE cleaned_at END
WHERE id = $1`, id, status, note)
	return err
}

// InsertForensicCleanup opens an audit row for a cleanup run and returns its id.
func (d *DB) InsertForensicCleanup(ctx context.Context, c ForensicCleanup) (int64, error) {
	var id int64
	err := d.QueryRowContext(ctx, `
INSERT INTO forensic_cleanups (task_id, mode, trigger_kind, detail)
VALUES ($1, $2, $3, $4::jsonb)
RETURNING id`, c.TaskID, c.Mode, c.Trigger, detailJSON(c.Detail)).Scan(&id)
	return id, err
}

// FinishForensicCleanup closes an audit row with the run's counters.
func (d *DB) FinishForensicCleanup(ctx context.Context, id int64, c ForensicCleanup) error {
	_, err := d.ExecContext(ctx, `
UPDATE forensic_cleanups
SET total = $2, cleaned = $3, missing = $4, skipped = $5, failed = $6,
    detail = $7::jsonb, finished_at = now()
WHERE id = $1`, id, c.Total, c.Cleaned, c.Missing, c.Skipped, c.Failed, detailJSON(c.Detail))
	return err
}
