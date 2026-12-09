package mcpserver

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/control"
	"github.com/donwellus/aiw/internal/pipeline"
	"github.com/donwellus/aiw/internal/source"
	"github.com/donwellus/aiw/internal/state"
)

func writeControlOperationJSON(t *testing.T, cfg *config.Config, id, action, runID, status string, requestedAt time.Time) {
	t.Helper()
	dir := filepath.Join(cfg.DataDir(), "control", "operations")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(control.Operation{
		ID: id, Action: action, RunID: runID, Status: status, RequestedAt: requestedAt,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, id+".json"), data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func addRunTask(t *testing.T, cfg *config.Config, store *state.Store, taskID, runID, status string) {
	t.Helper()
	run := &pipeline.RunState{
		ID:     runID,
		Status: status,
		Stage:  "implement",
		Task:   source.Task{Source: "folder", ExternalID: taskID, Title: taskID},
	}
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	if err := store.Put(state.TaskRecord{Source: "folder", ID: taskID, Status: status, RunID: runID, Title: taskID}); err != nil {
		t.Fatal(err)
	}
}

func situationEntryByID(t *testing.T, result map[string]any, bucket, id string) map[string]any {
	t.Helper()
	entries, ok := result[bucket].([]any)
	if !ok {
		t.Fatalf("%s = %+v", bucket, result[bucket])
	}
	for _, raw := range entries {
		entry, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if entry["id"] == id {
			return entry
		}
	}
	return nil
}

func TestStatusExposesControlQueuedFields(t *testing.T) {
	server, cfg, store := newTestServer(t)
	addRunTask(t, cfg, store, "task-a", "run-a", "failed")
	addRunTask(t, cfg, store, "task-b", "run-b", "waiting_network")
	t1 := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	writeControlOperationJSON(t, cfg, "op-a", control.ActionResume, "run-a", control.StatusQueued, t1)
	writeControlOperationJSON(t, cfg, "op-b", control.ActionMerge, "run-b", control.StatusQueued, t1.Add(time.Minute))

	result := callToolResponse(t, server, "status", "{}")

	a := activeTaskByID(t, result, "task-a")
	if a == nil {
		t.Fatalf("task-a ausente: %+v", result["active"])
	}
	if got, _ := a["control_queued_position"].(float64); got != 1 {
		t.Fatalf("task-a position = %v", a["control_queued_position"])
	}
	if got, _ := a["control_queued_action"].(string); got != control.ActionResume {
		t.Fatalf("task-a action = %q", got)
	}
	if got, _ := a["control_queued_operation_id"].(string); got != "op-a" {
		t.Fatalf("task-a operation_id = %q", got)
	}
	for key, want := range map[string]string{
		"id":     "task-a",
		"status": "failed",
		"run_id": "run-a",
		"stage":  "implement",
	} {
		if got, _ := a[key].(string); got != want {
			t.Fatalf("task-a[%s] = %q, esperado %q", key, got, want)
		}
	}

	b := activeTaskByID(t, result, "task-b")
	if b == nil {
		t.Fatalf("task-b ausente: %+v", result["active"])
	}
	if got, _ := b["control_queued_position"].(float64); got != 2 {
		t.Fatalf("task-b position = %v", b["control_queued_position"])
	}
	if got, _ := b["control_queued_action"].(string); got != control.ActionMerge {
		t.Fatalf("task-b action = %q", got)
	}
	if got, _ := b["control_queued_operation_id"].(string); got != "op-b" {
		t.Fatalf("task-b operation_id = %q", got)
	}
}

func TestSituationExposesControlQueuedFields(t *testing.T) {
	server, cfg, store := newTestServer(t)
	addRunTask(t, cfg, store, "task-a", "run-a", "failed")
	addRunTask(t, cfg, store, "task-b", "run-b", "waiting_network")
	t1 := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	writeControlOperationJSON(t, cfg, "op-a", control.ActionResume, "run-a", control.StatusQueued, t1)
	writeControlOperationJSON(t, cfg, "op-b", control.ActionMerge, "run-b", control.StatusQueued, t1.Add(time.Minute))

	result := callToolResponse(t, server, "situation", "{}")

	failed := situationEntryByID(t, result, "failed", "task-a")
	if failed == nil {
		t.Fatalf("task-a ausente de situation.failed: %+v", result["failed"])
	}
	if got, _ := failed["control_queued_position"].(float64); got != 1 {
		t.Fatalf("task-a position = %v", failed["control_queued_position"])
	}
	if got, _ := failed["control_queued_action"].(string); got != control.ActionResume {
		t.Fatalf("task-a action = %q", got)
	}
	if got, _ := failed["control_queued_operation_id"].(string); got != "op-a" {
		t.Fatalf("task-a operation_id = %q", got)
	}

	network := situationEntryByID(t, result, "waiting_network", "task-b")
	if network == nil {
		t.Fatalf("task-b ausente de situation.waiting_network: %+v", result["waiting_network"])
	}
	if got, _ := network["control_queued_position"].(float64); got != 2 {
		t.Fatalf("task-b position = %v", network["control_queued_position"])
	}
	if got, _ := network["control_queued_operation_id"].(string); got != "op-b" {
		t.Fatalf("task-b operation_id = %q", got)
	}
}

func TestControlQueuedFieldsAbsentWithoutOperation(t *testing.T) {
	server, cfg, store := newTestServer(t)
	addRunTask(t, cfg, store, "task-a", "run-a", "failed")

	status := callToolResponse(t, server, "status", "{}")
	a := activeTaskByID(t, status, "task-a")
	if a == nil {
		t.Fatalf("task-a ausente: %+v", status["active"])
	}
	for _, key := range []string{"control_queued_position", "control_queued_action", "control_queued_operation_id"} {
		if _, ok := a[key]; ok {
			t.Fatalf("status expôs %s sem operação: %+v", key, a)
		}
	}

	situation := callToolResponse(t, server, "situation", "{}")
	failed := situationEntryByID(t, situation, "failed", "task-a")
	if failed == nil {
		t.Fatalf("task-a ausente de situation.failed")
	}
	for _, key := range []string{"control_queued_position", "control_queued_action", "control_queued_operation_id"} {
		if _, ok := failed[key]; ok {
			t.Fatalf("situation expôs %s sem operação: %+v", key, failed)
		}
	}
}

func TestControlQueuedSkipsRunning(t *testing.T) {
	server, cfg, store := newTestServer(t)
	addRunTask(t, cfg, store, "task-a", "run-a", "failed")
	t1 := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	writeControlOperationJSON(t, cfg, "op-running", control.ActionResume, "run-a", control.StatusRunning, t1)
	writeControlOperationJSON(t, cfg, "op-queued", control.ActionRefine, "run-a", control.StatusQueued, t1.Add(time.Minute))

	result := callToolResponse(t, server, "status", "{}")
	a := activeTaskByID(t, result, "task-a")
	if a == nil {
		t.Fatalf("task-a ausente")
	}
	if got, _ := a["control_queued_position"].(float64); got != 1 {
		t.Fatalf("posição deveria ignorar running: %v", a["control_queued_position"])
	}
	if got, _ := a["control_queued_action"].(string); got != control.ActionRefine {
		t.Fatalf("action = %q", got)
	}
	if got, _ := a["control_queued_operation_id"].(string); got != "op-queued" {
		t.Fatalf("operation_id = %q", got)
	}
}

func TestControlQueuedPositionTen(t *testing.T) {
	server, cfg, store := newTestServer(t)
	addRunTask(t, cfg, store, "task-target", "run-target", "failed")
	base := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	for i := 1; i <= 9; i++ {
		writeControlOperationJSON(t, cfg, fmt.Sprintf("op-other-%d", i), control.ActionResume, fmt.Sprintf("run-other-%d", i), control.StatusQueued, base.Add(time.Duration(i)*time.Minute))
	}
	writeControlOperationJSON(t, cfg, "op-target", control.ActionResume, "run-target", control.StatusQueued, base.Add(10*time.Minute))

	result := callToolResponse(t, server, "status", "{}")
	target := activeTaskByID(t, result, "task-target")
	if target == nil {
		t.Fatalf("task-target ausente")
	}
	if got, _ := target["control_queued_position"].(float64); got != 10 {
		t.Fatalf("posição = %v, esperado 10", target["control_queued_position"])
	}
}

func TestControlQueuedEmptyRunIDDoesNotContaminate(t *testing.T) {
	server, cfg, store := newTestServer(t)
	addRunTask(t, cfg, store, "task-target", "run-target", "failed")
	addRunTask(t, cfg, store, "task-other", "run-other", "failed")
	t1 := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	writeControlOperationJSON(t, cfg, "op-parent", control.ActionResumeAll, "", control.StatusQueued, t1)
	writeControlOperationJSON(t, cfg, "op-other", control.ActionResume, "run-other", control.StatusQueued, t1.Add(time.Minute))

	result := callToolResponse(t, server, "status", "{}")

	target := activeTaskByID(t, result, "task-target")
	if target == nil {
		t.Fatalf("task-target ausente")
	}
	for _, key := range []string{"control_queued_position", "control_queued_action", "control_queued_operation_id"} {
		if _, ok := target[key]; ok {
			t.Fatalf("operação sem run/outra run contaminou %s: %+v", key, target)
		}
	}

	other := activeTaskByID(t, result, "task-other")
	if other == nil {
		t.Fatalf("task-other ausente")
	}
	if got, _ := other["control_queued_position"].(float64); got != 2 {
		t.Fatalf("posição de task-other = %v, esperado 2", other["control_queued_position"])
	}
}
