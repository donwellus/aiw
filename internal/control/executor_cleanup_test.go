package control

import (
	"context"
	"errors"
	"testing"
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
	op, err := ops.Enqueue(ActionResumeAll, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	executor.operationRunner = func(ctx context.Context, operation *Operation) (map[string]any, error) {
		return map[string]any{
			"count": 3,
			"runs": []map[string]any{
				{"run_id": "run-1", "status": "succeeded"},
				{"run_id": "run-2", "status": "failed"},
				{"run_id": "run-3", "status": "succeeded"},
			},
		}, nil
	}
	var hooked []string
	executor.SetCleanupHook(func(runID string) { hooked = append(hooked, runID) })
	executor.execute(context.Background(), op)
	if len(hooked) != 2 || hooked[0] != "run-1" || hooked[1] != "run-3" {
		t.Fatalf("hook = %v", hooked)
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
}
