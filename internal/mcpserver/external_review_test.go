package mcpserver

import (
	"testing"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/pipeline"
	"github.com/donwellus/aiw/internal/source"
	"github.com/donwellus/aiw/internal/state"
)

func seedExternalReviewPendingRun(t *testing.T, cfg *config.Config, store *state.Store, ids []string) *pipeline.RunState {
	t.Helper()
	run := &pipeline.RunState{
		ID:             "run-external-pending",
		Task:           source.Task{Source: "folder", ExternalID: "task-external", Title: "External"},
		Source:         "folder",
		Status:         "paused",
		Stage:          "deliver",
		ExternalReview: &pipeline.ExternalReviewState{PendingDecision: ids},
	}
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	if err := store.Put(state.TaskRecord{Source: "folder", ID: "task-external", Status: "paused", RunID: run.ID}); err != nil {
		t.Fatal(err)
	}
	return run
}

func externalReviewPendingList(t *testing.T, entry map[string]any, key string) []any {
	t.Helper()
	got, ok := entry[key].([]any)
	if !ok {
		t.Fatalf("%s ausente ou com tipo inesperado: %+v", key, entry)
	}
	return got
}

func assertExternalReviewPendingIDs(t *testing.T, got []any, want []string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("external_review_pending = %+v; esperado %v", got, want)
	}
	for i, id := range want {
		if got[i] != id {
			t.Fatalf("external_review_pending = %+v; esperado %v", got, want)
		}
	}
}

func TestSituationExposesExternalReviewPending(t *testing.T) {
	server, cfg, store := newTestServer(t)
	want := []string{"review:R_1", "thread-comment:C_1"}
	seedExternalReviewPendingRun(t, cfg, store, want)

	result := callToolResponse(t, server, "situation", "{}")
	paused, ok := result["paused"].([]any)
	if !ok {
		t.Fatalf("paused ausente: %+v", result["paused"])
	}
	for _, raw := range paused {
		entry, _ := raw.(map[string]any)
		if entry["id"] != "task-external" {
			continue
		}
		assertExternalReviewPendingIDs(t, externalReviewPendingList(t, entry, "external_review_pending"), want)
		return
	}
	t.Fatalf("task-external ausente de situation.paused: %+v", paused)
}

func TestRunShowExposesExternalReviewPending(t *testing.T) {
	server, cfg, store := newTestServer(t)
	want := []string{"review:R_1", "thread-comment:C_1"}
	seedExternalReviewPendingRun(t, cfg, store, want)

	result := callToolResponse(t, server, "run_show", `{"run_id":"run-external-pending"}`)
	run, ok := result["run"].(map[string]any)
	if !ok {
		t.Fatalf("run ausente: %+v", result)
	}
	external, ok := run["external_review"].(map[string]any)
	if !ok {
		t.Fatalf("external_review ausente: %+v", run)
	}
	assertExternalReviewPendingIDs(t, externalReviewPendingList(t, external, "pending_decision"), want)
}
