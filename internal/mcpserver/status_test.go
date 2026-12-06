package mcpserver

import (
	"testing"

	"github.com/donwellus/aiw/internal/pipeline"
	"github.com/donwellus/aiw/internal/source"
	"github.com/donwellus/aiw/internal/state"
)

func activeTaskByID(t *testing.T, result map[string]any, id string) map[string]any {
	t.Helper()
	active, ok := result["active"].([]any)
	if !ok {
		t.Fatalf("active = %+v", result["active"])
	}
	for _, item := range active {
		entry, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if entry["id"] == id {
			return entry
		}
	}
	return nil
}

func TestStatusActiveIncludesFailedAndBlocked(t *testing.T) {
	server, cfg, store := newTestServer(t)
	if err := pipeline.SaveRun(cfg, &pipeline.RunState{
		ID:     "run-failed",
		Status: "failed",
		Stage:  "implement",
		Error:  "falha simulada",
		Task:   source.Task{Source: "folder", ExternalID: "task-failed", Title: "Falhou"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.Put(state.TaskRecord{Source: "folder", ID: "task-failed", Status: "failed", RunID: "run-failed", Title: "Falhou"}); err != nil {
		t.Fatal(err)
	}
	if err := store.Put(state.TaskRecord{Source: "folder", ID: "task-blocked", Status: "blocked", DependsOn: []string{"task-failed"}, Title: "Bloqueada"}); err != nil {
		t.Fatal(err)
	}

	result := callToolResponse(t, server, "status", "{}")

	failed := activeTaskByID(t, result, "task-failed")
	if failed == nil {
		t.Fatalf("failed ausente de status.active: %+v", result["active"])
	}
	for key, want := range map[string]string{
		"status": "failed",
		"stage":  "implement",
		"error":  "falha simulada",
		"run_id": "run-failed",
	} {
		if got, _ := failed[key].(string); got != want {
			t.Fatalf("failed[%s] = %q, esperado %q (item=%+v)", key, got, want, failed)
		}
	}

	blocked := activeTaskByID(t, result, "task-blocked")
	if blocked == nil {
		t.Fatalf("blocked ausente de status.active: %+v", result["active"])
	}
	if got, _ := blocked["status"].(string); got != "blocked" {
		t.Fatalf("blocked.status = %q, esperado %q", got, "blocked")
	}
}

func TestStatusActiveFailedDisappearsAfterTerminal(t *testing.T) {
	cases := []struct {
		name   string
		status string
	}{
		{name: "succeeded", status: "succeeded"},
		{name: "canceled", status: "canceled"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server, _, store := newTestServer(t)
			if err := store.Put(state.TaskRecord{Source: "folder", ID: "task-failed-2", Status: "failed", Title: "Falhou"}); err != nil {
				t.Fatal(err)
			}
			result := callToolResponse(t, server, "status", "{}")
			if activeTaskByID(t, result, "task-failed-2") == nil {
				t.Fatalf("failed ausente de status.active: %+v", result["active"])
			}

			if err := store.Put(state.TaskRecord{Source: "folder", ID: "task-failed-2", Status: tc.status, Title: "Falhou"}); err != nil {
				t.Fatal(err)
			}
			result = callToolResponse(t, server, "status", "{}")
			if activeTaskByID(t, result, "task-failed-2") != nil {
				t.Fatalf("%s ainda aparece em status.active: %+v", tc.status, result["active"])
			}
		})
	}
}
