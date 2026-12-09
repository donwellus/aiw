package mcpserver

import (
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/pipeline"
	"github.com/donwellus/aiw/internal/source"
	"github.com/donwellus/aiw/internal/state"
)

func TestSituationExposesBaseCommitAndBranch(t *testing.T) {
	server, cfg, store := newTestServer(t)
	run := &pipeline.RunState{
		ID:         "run-base",
		Task:       source.Task{Source: "folder", ExternalID: "base", Title: "Base"},
		Source:     "folder",
		Status:     "paused",
		Stage:      "spec",
		BaseCommit: "0123456789abcdef0123456789abcdef01234567",
		BaseBranch: "main",
		CreatedAt:  time.Now().UTC(),
	}
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	if err := store.Put(state.TaskRecord{Source: "folder", ID: "base", Status: "paused", RunID: run.ID, Title: "Base"}); err != nil {
		t.Fatal(err)
	}

	result := callToolResponse(t, server, "situation", `{}`)
	paused, ok := result["paused"].([]any)
	if !ok {
		t.Fatalf("paused = %#v", result["paused"])
	}
	for _, raw := range paused {
		entry, _ := raw.(map[string]any)
		if entry["id"] != "base" {
			continue
		}
		if entry["base_commit"] != run.BaseCommit {
			t.Fatalf("base_commit = %#v, esperado %q", entry["base_commit"], run.BaseCommit)
		}
		if entry["base_branch"] != run.BaseBranch {
			t.Fatalf("base_branch = %#v, esperado %q", entry["base_branch"], run.BaseBranch)
		}
		return
	}
	t.Fatalf("tarefa base ausente do bucket paused: %#v", paused)
}

func TestRunShowExposesBaseCommit(t *testing.T) {
	server, cfg, _ := newTestServer(t)
	run := &pipeline.RunState{
		ID:         "run-base",
		Task:       source.Task{Source: "folder", ExternalID: "base", Title: "Base"},
		Source:     "folder",
		Status:     "paused",
		Stage:      "spec",
		BaseCommit: "0123456789abcdef0123456789abcdef01234567",
		BaseBranch: "main",
		CreatedAt:  time.Now().UTC(),
	}
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}

	result := callToolResponse(t, server, "run_show", `{"run_id":"run-base"}`)
	loaded, ok := result["run"].(map[string]any)
	if !ok {
		t.Fatalf("run = %#v", result["run"])
	}
	if loaded["base_commit"] != run.BaseCommit {
		t.Fatalf("base_commit = %#v, esperado %q", loaded["base_commit"], run.BaseCommit)
	}
	if loaded["base_branch"] != run.BaseBranch {
		t.Fatalf("base_branch = %#v, esperado %q", loaded["base_branch"], run.BaseBranch)
	}
}
