package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/Autumn-27/artex/db"
)

func TestIntelligenceGateRemovesTokenOverheadAndRejectsLiveWrites(t *testing.T) {
	oldEnabled, oldRecord := IntelligenceEnabled, IntelligenceRecord
	oldResolve, oldAugment := ToolResolve, ToolAugment
	defer func() {
		IntelligenceEnabled, IntelligenceRecord = oldEnabled, oldRecord
		ToolResolve, ToolAugment = oldResolve, oldAugment
	}()
	ToolResolve = nil
	ToolAugment = nil
	enabled := false
	calls := 0
	IntelligenceEnabled = func() bool { return enabled }
	IntelligenceRecord = func(_ context.Context, taskID, nodeID int64, worker string, in db.IntelligenceInput) (int64, error) {
		calls++
		if taskID != 42 || nodeID != 7 || worker != "qa" {
			t.Fatalf("bad attribution: %d %d %s", taskID, nodeID, worker)
		}
		return 123, nil
	}
	ts := NewToolSet(nil, "qa")
	ts.SetTaskID(42)
	ts.SetOwnerNode(7)
	ctx := WithRunInfo(context.Background(), RunInfo{TaskID: 42, IntentID: 7})
	tools, def, cleanup := AugmentTools(ctx, "worker", ts.WorkerTools())
	cleanup()
	if def.IntelligenceGuidance != "" {
		t.Fatal("disabled prompt overhead")
	}
	for _, tool := range tools {
		if tool.Name() == "record_intelligence" {
			t.Fatal("disabled tool exposed")
		}
		if tool.Name() == "record_fact" && strings.Contains(mustJSON(tool.InputSchema()), "intelligence") {
			t.Fatal("disabled schema overhead")
		}
	}
	enabled = true
	tools, def, cleanup = AugmentTools(ctx, "worker", ts.WorkerTools())
	cleanup()
	if def.IntelligenceGuidance == "" {
		t.Fatal("missing guidance")
	}
	input := json.RawMessage(`{"kind":"lead","title":"config path","content":"/tmp/qa","evidence":"fixture","confidence":"observed"}`)
	found := false
	for _, tool := range tools {
		if tool.Name() != "record_intelligence" {
			continue
		}
		found = true
		result, err := tool.Call(ctx, input, nil)
		if err != nil || result.IsError || calls != 1 || ts.Writes().Total() != 1 {
			t.Fatal("record failed", err, result.Flatten())
		}
		enabled = false
		result, err = tool.Call(ctx, input, nil)
		if err != nil || !result.IsError || calls != 1 {
			t.Fatal("live disable did not block write")
		}
	}
	if !found {
		t.Fatal("missing enabled tool")
	}
	enabled = true
	tools, def, cleanup = AugmentTools(context.Background(), "worker", ts.WorkerTools())
	cleanup()
	if def.IntelligenceGuidance != "" {
		t.Fatal("taskless guidance")
	}
	for _, tool := range tools {
		if tool.Name() == "record_intelligence" {
			t.Fatal("taskless tool")
		}
	}
}
func mustJSON(v any) string { b, _ := json.Marshal(v); return string(b) }
func TestIntelligenceUpdateToolGateAndCall(t *testing.T) {
	oldEnabled, oldUpdate := IntelligenceEnabled, IntelligenceUpdate
	oldResolve, oldAugment := ToolResolve, ToolAugment
	defer func() {
		IntelligenceEnabled, IntelligenceUpdate = oldEnabled, oldUpdate
		ToolResolve, ToolAugment = oldResolve, oldAugment
	}()
	ToolResolve = nil
	ToolAugment = nil
	enabled := false
	var gotTask, gotID int64
	var gotStatus string
	calls := 0
	IntelligenceEnabled = func() bool { return enabled }
	IntelligenceUpdate = func(_ context.Context, taskID, id int64, status string) error {
		calls++
		gotTask, gotID, gotStatus = taskID, id, status
		return nil
	}
	ts := NewToolSet(nil, "qa")
	ts.SetTaskID(42)
	ctx := WithRunInfo(context.Background(), RunInfo{TaskID: 42, IntentID: 7})
	tools, def, cleanup := AugmentTools(ctx, "worker", ts.WorkerTools())
	cleanup()
	if def.IntelligenceGuidance != "" {
		t.Fatal("disabled prompt overhead")
	}
	for _, tool := range tools {
		if tool.Name() == "update_intelligence" {
			t.Fatal("disabled update tool exposed")
		}
	}
	enabled = true
	tools, def, cleanup = AugmentTools(ctx, "worker", ts.WorkerTools())
	cleanup()
	if def.IntelligenceGuidance == "" {
		t.Fatal("missing guidance")
	}
	found := false
	for _, tool := range tools {
		if tool.Name() != "update_intelligence" {
			continue
		}
		found = true
		res, err := tool.Call(ctx, json.RawMessage(`{"id":7,"status":"in_progress"}`), nil)
		if err != nil || res.IsError || calls != 1 || gotTask != 42 || gotID != 7 || gotStatus != "in_progress" {
			t.Fatal("update failed", err, res.Flatten(), gotTask, gotID, gotStatus)
		}
		enabled = false
		res, err = tool.Call(ctx, json.RawMessage(`{"id":7,"status":"in_progress"}`), nil)
		if err != nil || !res.IsError || calls != 1 {
			t.Fatal("live disable did not block update")
		}
	}
	if !found {
		t.Fatal("missing enabled update tool")
	}
	enabled = true
	tools, def, cleanup = AugmentTools(context.Background(), "worker", NewToolSet(nil, "qa").WorkerTools())
	cleanup()
	if def.IntelligenceGuidance != "" {
		t.Fatal("taskless guidance")
	}
	for _, tool := range tools {
		if tool.Name() == "update_intelligence" {
			t.Fatal("taskless update tool")
		}
	}
}
func TestIntelligenceUpdateStatusPersistsViaTool(t *testing.T) {
	d := testDB(t)
	defer d.Close()
	task, err := d.CreateTask("intelligence update", "local fixtures", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer d.DeleteTask(task.ID)
	oldEnabled, oldUpdate := IntelligenceEnabled, IntelligenceUpdate
	defer func() { IntelligenceEnabled, IntelligenceUpdate = oldEnabled, oldUpdate }()
	IntelligenceEnabled = func() bool { return true }
	IntelligenceUpdate = func(ctx context.Context, taskID, id int64, status string) error {
		return d.UpdateIntelligenceStatus(ctx, taskID, id, status)
	}
	ctx := WithRunInfo(context.Background(), RunInfo{TaskID: task.ID})
	lead, err := d.RecordIntelligence(ctx, task.ID, 0, "qa", db.IntelligenceInput{Kind: "lead", Title: "update fixture", Content: "follow-up seed", Evidence: "local fixture", Confidence: "observed"})
	if err != nil || lead.Status != "pending" {
		t.Fatalf("seed lead: %+v %v", lead, err)
	}
	ts := NewToolSet(d.Exploration(task.ExplorationID), "qa")
	ts.SetTaskID(task.ID)
	res, err := ts.updateIntelligence().Call(ctx, json.RawMessage(fmt.Sprintf(`{"id":%d,"status":"in_progress"}`, lead.ID)), nil)
	if err != nil || res.IsError {
		t.Fatal("update failed", err, res.Flatten())
	}
	got, err := d.GetIntelligence(ctx, lead.ID)
	if err != nil || got.Status != "in_progress" {
		t.Fatalf("status=%s err=%v, want in_progress", got.Status, err)
	}
	res, err = ts.updateIntelligence().Call(ctx, json.RawMessage(fmt.Sprintf(`{"id":%d,"status":"verified"}`, lead.ID)), nil)
	if err != nil || !res.IsError {
		t.Fatal("cross-kind status accepted", res.Flatten())
	}
	other := NewToolSet(d.Exploration(task.ExplorationID), "qa")
	other.SetTaskID(task.ID + 1000)
	res, err = other.updateIntelligence().Call(ctx, json.RawMessage(fmt.Sprintf(`{"id":%d,"status":"converted"}`, lead.ID)), nil)
	if err != nil || !res.IsError {
		t.Fatal("foreign task update accepted", res.Flatten())
	}
	if got, err = d.GetIntelligence(ctx, lead.ID); err != nil || got.Status != "in_progress" {
		t.Fatalf("rejected update changed status: %s %v", got.Status, err)
	}
}
func TestIntelligenceAssetAndFactWriteback(t *testing.T) {
	d := testDB(t)
	defer d.Close()
	task, err := d.CreateTask("intelligence tool integration", "local fixtures", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer d.DeleteTask(task.ID)
	ts := NewToolSet(d.Exploration(task.ExplorationID), "qa")
	ts.SetTaskID(task.ID)
	ts.SetAssetStore(d.Assets(), d.Companies())
	node, err := d.Exploration(task.ExplorationID).AddIntent(map[string]any{"summary": "fixture"}, 5, nil, "qa")
	if err != nil {
		t.Fatal(err)
	}
	ts.SetOwnerNode(node)
	oldEnabled, oldRecord := IntelligenceEnabled, IntelligenceRecord
	defer func() { IntelligenceEnabled, IntelligenceRecord = oldEnabled, oldRecord }()
	IntelligenceEnabled = func() bool { return true }
	IntelligenceRecord = func(ctx context.Context, tid, nid int64, w string, in db.IntelligenceInput) (int64, error) {
		item, err := d.RecordIntelligence(ctx, tid, nid, w, in)
		if err != nil {
			return 0, err
		}
		return item.ID, nil
	}
	defer d.Exec(`DELETE FROM assets WHERE domain='intelligence-tool.example' OR root_domain='intelligence-tool.example'`)
	result := callInsertAssets(t, ts, map[string]any{"assets": []any{map[string]any{"type": "service", "url": "https://intelligence-tool.example", "auth": []any{map[string]any{"username": "qa", "password": "fixture"}}}}})
	if errs, ok := result["errors"].([]any); ok && len(errs) > 0 {
		t.Fatal(result)
	}
	raw := json.RawMessage(`{"summary":"found useful fixture","intelligence":[{"kind":"lead","title":"fixture path","content":"/tmp/config","evidence":"read fixture","confidence":"observed"}]}`)
	res, err := ts.recordFact().Call(context.Background(), raw, nil)
	if err != nil || res.IsError {
		t.Fatal("fact intelligence", err, res.Flatten())
	}
	page, err := d.ListIntelligence(t.Context(), db.IntelligenceFilter{TaskID: task.ID})
	if err != nil || page.Total != 2 || page.Counts["credential"] != 1 || page.Counts["lead"] != 1 {
		t.Fatalf("writebacks missing: %+v %v", page, err)
	}
	for _, item := range page.Items {
		if item.NodeID == nil {
			t.Fatal("lost source node")
		}
	}
}
