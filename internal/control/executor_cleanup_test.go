package control

import (
	"context"
	"errors"
	"testing"

	"github.com/donwellus/aiw/internal/state"
)

func TestExecutorCleanupHookAfterSuccess(t *testing.T) {
	executor, _, ops, _ := newTestExecutor(t)
	op, err := ops.Enqueue(ActionResume, "run-1", nil)
	if err != nil {
		t.Fatal(err)
	}
	executor.operationRunner = func(ctx context.Context, operation *Operation) (map[string]any, error) {
		return map[string]any{"run_id": "run-1", "status": "succeeded"}, nil
	}
	var hooked []string
	executor.SetCleanupHook(func(runID string) { hooked = append(hooked, runID) })
	executor.execute(context.Background(), op)
	if len(hooked) != 1 || hooked[0] != "run-1" {
		t.Fatalf("hook = %v", hooked)
	}
}

func TestExecutorCleanupHookResumeAll(t *testing.T) {
	executor, _, ops, _ := newTestExecutor(t)
	executor.runner = nil
	if err := executor.store.Put(state.TaskRecord{Source: "folder", ID: "a", Status: "paused", RunID: "run-1"}); err != nil {
		t.Fatal(err)
	}
	if err := executor.store.Put(state.TaskRecord{Source: "folder", ID: "b", Status: "todo", RunID: "run-2"}); err != nil {
		t.Fatal(err)
	}
	op, err := ops.Enqueue(ActionResumeAll, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := ops.ClaimNext()
	if err != nil || claimed == nil || claimed.ID != op.ID {
		t.Fatalf("claim = %+v %v", claimed, err)
	}
	var hooked []string
	executor.SetCleanupHook(func(runID string) { hooked = append(hooked, runID) })
	executor.execute(context.Background(), claimed)
	if len(hooked) != 0 {
		t.Fatalf("o pai do fan-out não deveria disparar cleanup: %v", hooked)
	}
	stored, err := ops.Get(op.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Status != StatusSucceeded {
		t.Fatalf("pai = %s", stored.Status)
	}
	if count, _ := stored.Result["count"].(float64); count != 2 {
		t.Fatalf("count = %v, esperado 2", stored.Result["count"])
	}
	runs, ok := stored.Result["runs"].([]any)
	if !ok || len(runs) != 2 {
		t.Fatalf("runs = %#v", stored.Result["runs"])
	}
	for _, raw := range runs {
		entry := raw.(map[string]any)
		if entry["status"] != resumeAllStatusEnqueued {
			t.Fatalf("status do pai deveria ser de enfileiramento: %+v", entry)
		}
	}
}

func TestExecutorCleanupHookSkipsFailureAndCancel(t *testing.T) {
	executor, _, ops, _ := newTestExecutor(t)
	var hooked []string
	executor.SetCleanupHook(func(runID string) { hooked = append(hooked, runID) })

	failed, err := ops.Enqueue(ActionResume, "run-fail", nil)
	if err != nil {
		t.Fatal(err)
	}
	executor.operationRunner = func(ctx context.Context, operation *Operation) (map[string]any, error) {
		return map[string]any{"run_id": "run-fail", "status": "succeeded"}, errors.New("falha")
	}
	executor.execute(context.Background(), failed)

	canceled, err := ops.Enqueue(ActionResume, "run-cancel", nil)
	if err != nil {
		t.Fatal(err)
	}
	executor.operationRunner = func(ctx context.Context, operation *Operation) (map[string]any, error) {
		return map[string]any{"run_id": "run-cancel", "status": "succeeded"}, nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	executor.execute(ctx, canceled)

	if len(hooked) != 0 {
		t.Fatalf("hook não deveria rodar em falha/cancelamento: %v", hooked)
	}
}

func TestSuccessfulRunIDsShapes(t *testing.T) {
	if got := successfulRunIDs(nil); len(got) != 0 {
		t.Fatalf("nil = %v", got)
	}
	if got := successfulRunIDs(map[string]any{"run_id": "run-1", "status": "succeeded"}); len(got) != 1 || got[0] != "run-1" {
		t.Fatalf("single = %v", got)
	}
	if got := successfulRunIDs(map[string]any{"run_id": "run-1", "status": "failed"}); len(got) != 0 {
		t.Fatalf("failed = %v", got)
	}
	got := successfulRunIDs(map[string]any{
		"runs": []any{
			map[string]any{"run_id": "run-a", "status": "succeeded"},
			map[string]any{"run_id": "run-b", "status": "canceled"},
		},
	})
	if len(got) != 1 || got[0] != "run-a" {
		t.Fatalf("[]any = %v", got)
	}
	parent := successfulRunIDs(map[string]any{
		"runs": []map[string]any{
			{"run_id": "run-a", "status": "enqueued"},
			{"run_id": "run-b", "status": "busy"},
			{"run_id": "run-c", "status": "ignored"},
		},
	})
	if len(parent) != 0 {
		t.Fatalf("resultado do pai não deveria produzir run IDs: %v", parent)
	}
}
