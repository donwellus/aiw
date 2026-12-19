package mcpserver

import (
	"strings"
	"testing"

	"github.com/donwellus/aiw/internal/pipeline"
	"github.com/donwellus/aiw/internal/source"
	"github.com/donwellus/aiw/internal/state"
)

func TestMCPConfigGetDependenciesStartAfter(t *testing.T) {
	// default sem a chave
	server, cfg := newConfigTestServer(t, false, mcpConfigBase)
	result := callToolResponse(t, server, "config_get", `{}`)
	if deps, ok := result["config"].(map[string]any)["dependencies"].(map[string]any); !ok || deps["start_after"] != "done" {
		t.Fatalf("config_get default = %#v", result["config"])
	}
	// explícito normalizado
	server, _ = newConfigTestServer(t, false, mcpConfigBase+"dependencies:\n  start_after: \" PR_APPROVED \"\n")
	result = callToolResponse(t, server, "config_get", `{}`)
	if deps, ok := result["config"].(map[string]any)["dependencies"].(map[string]any); !ok || deps["start_after"] != "pr_approved" {
		t.Fatalf("config_get explícito = %#v", result["config"])
	}

	// preview + apply e config_get subsequente com cfg em memória desatualizado
	server, cfg = newConfigTestServer(t, true, mcpConfigBase)
	preview := callToolResponse(t, server, "config_preview", `{"set":{"dependencies.start_after":"PR_OPEN"}}`)
	previewID, _ := preview["preview_id"].(string)
	if !strings.HasPrefix(previewID, "cp-") {
		t.Fatalf("preview = %#v", preview)
	}
	apply := callToolResponse(t, server, "config_apply", `{"preview_id":"`+previewID+`","confirm":true,"reason":"teste"}`)
	if ok, _ := apply["applied"].(bool); !ok {
		t.Fatalf("apply = %#v", apply)
	}
	result = callToolResponse(t, server, "config_get", `{}`)
	if deps, ok := result["config"].(map[string]any)["dependencies"].(map[string]any); !ok || deps["start_after"] != "pr_open" {
		t.Fatalf("config_get pós-apply = %#v", result["config"])
	}
	_ = cfg
}

func TestMCPSituationAndRunShowStackFields(t *testing.T) {
	server, cfg, store := newTestServer(t)
	run := &pipeline.RunState{
		ID:                "run-stack",
		Task:              source.Task{Source: "folder", ExternalID: "task-stack", Title: "Empilhada", ClaimKey: "folder:task-stack"},
		Source:            "folder",
		Repo:              cfg.Root,
		Branch:            "aiw/child",
		BaseBranch:        "aiw/parent",
		Status:            "paused",
		Stage:             "deliver",
		StackParent:       &pipeline.StackParentState{TaskID: "task-parent", RunID: "run-parent"},
		StackRetargetBase: "main",
		StackSyncPending:  true,
		Gates:             map[string]string{},
	}
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	if err := store.Put(state.TaskRecord{Source: "folder", ID: "task-stack", Status: "paused", RunID: run.ID, Title: "Empilhada"}); err != nil {
		t.Fatal(err)
	}
	situation := callToolResponse(t, server, "situation", `{}`)
	paused, _ := situation["paused"].([]any)
	found := false
	for _, raw := range paused {
		entry, ok := raw.(map[string]any)
		if !ok || entry["id"] != "task-stack" {
			continue
		}
		found = true
		if entry["base_branch"] != "aiw/parent" {
			t.Fatalf("base_branch = %#v", entry["base_branch"])
		}
		parent, _ := entry["stack_parent"].(map[string]any)
		if parent["task_id"] != "task-parent" || parent["run_id"] != "run-parent" {
			t.Fatalf("stack_parent = %#v", entry["stack_parent"])
		}
	}
	if !found {
		t.Fatalf("run ausente de situation.paused: %#v", paused)
	}
	shown := callToolResponse(t, server, "run_show", `{"run_id":"run-stack"}`)
	runData, _ := shown["run"].(map[string]any)
	if runData["base_branch"] != "aiw/parent" || runData["stack_retarget_base"] != "main" || runData["stack_sync_pending"] != true {
		t.Fatalf("run_show = %#v", shown)
	}
	parent, _ := runData["stack_parent"].(map[string]any)
	if parent["task_id"] != "task-parent" || parent["run_id"] != "run-parent" {
		t.Fatalf("run_show.stack_parent = %#v", runData["stack_parent"])
	}
}
