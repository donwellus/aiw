package mcpserver

import (
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/pipeline"
	"github.com/donwellus/aiw/internal/source"
	"github.com/donwellus/aiw/internal/state"
)

func TestRunShowAndSituationExposeScope(t *testing.T) {
	server, cfg, store := newTestServer(t)
	run := &pipeline.RunState{
		ID:     "run-scope",
		Task:   source.Task{Source: "folder", ExternalID: "scope-task", Title: "Scope"},
		Source: "folder",
		Status: "paused",
		Stage:  "requirements",
		Scope: &pipeline.ScopeState{
			Class:     pipeline.ScopeBounded,
			Reason:    "ajuste no fluxo existente",
			Origin:    pipeline.ScopeOriginIntake,
			Mode:      pipeline.ScopeModeShortcut,
			Escalated: true,
		},
		CreatedAt: time.Now().UTC(),
	}
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	if err := store.Put(state.TaskRecord{Source: "folder", ID: "scope-task", Status: "paused", RunID: run.ID, Title: "Scope"}); err != nil {
		t.Fatal(err)
	}

	result := callToolResponse(t, server, "run_show", `{"run_id":"run-scope"}`)
	loaded, ok := result["run"].(map[string]any)
	if !ok {
		t.Fatalf("run = %#v", result["run"])
	}
	scope, ok := loaded["scope"].(map[string]any)
	if !ok {
		t.Fatalf("run.scope = %#v", loaded["scope"])
	}
	if scope["class"] != pipeline.ScopeBounded || scope["reason"] != "ajuste no fluxo existente" || scope["origin"] != pipeline.ScopeOriginIntake || scope["mode"] != pipeline.ScopeModeShortcut || scope["escalated"] != true {
		t.Fatalf("scope = %#v", scope)
	}

	situation := callToolResponse(t, server, "situation", `{}`)
	paused, ok := situation["paused"].([]any)
	if !ok {
		t.Fatalf("paused = %#v", situation["paused"])
	}
	found := false
	for _, raw := range paused {
		entry, _ := raw.(map[string]any)
		if entry["id"] != "scope-task" {
			continue
		}
		found = true
		taskScope, ok := entry["scope"].(map[string]any)
		if !ok || taskScope["class"] != pipeline.ScopeBounded || taskScope["reason"] != "ajuste no fluxo existente" {
			t.Fatalf("task.scope = %#v", entry["scope"])
		}
	}
	if !found {
		t.Fatalf("tarefa scope-task ausente: %#v", paused)
	}
}

func TestScopeOmittedWhenAbsent(t *testing.T) {
	server, cfg, store := newTestServer(t)
	run := &pipeline.RunState{
		ID:        "run-legacy",
		Task:      source.Task{Source: "folder", ExternalID: "legacy", Title: "Legacy"},
		Source:    "folder",
		Status:    "paused",
		Stage:     "requirements",
		CreatedAt: time.Now().UTC(),
	}
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	if err := store.Put(state.TaskRecord{Source: "folder", ID: "legacy", Status: "paused", RunID: run.ID, Title: "Legacy"}); err != nil {
		t.Fatal(err)
	}
	result := callToolResponse(t, server, "run_show", `{"run_id":"run-legacy"}`)
	loaded, _ := result["run"].(map[string]any)
	if _, ok := loaded["scope"]; ok {
		t.Fatalf("run sem scope não deveria expor campo: %#v", loaded["scope"])
	}
	situation := callToolResponse(t, server, "situation", `{}`)
	paused, _ := situation["paused"].([]any)
	for _, raw := range paused {
		entry, _ := raw.(map[string]any)
		if entry["id"] != "legacy" {
			continue
		}
		if _, ok := entry["scope"]; ok {
			t.Fatalf("task sem scope não deveria expor campo: %#v", entry["scope"])
		}
	}
}
