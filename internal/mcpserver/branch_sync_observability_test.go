package mcpserver

import (
	"strings"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/pipeline"
	"github.com/donwellus/aiw/internal/source"
	"github.com/donwellus/aiw/internal/state"
)

func TestSituationAndRunShowExposeBranchSyncFailure(t *testing.T) {
	server, cfg, store := newTestServer(t)
	action := "novo commit na base (branch do pai) ou na branch da run, ou pedido explícito sync_branch/resume"
	run := &pipeline.RunState{
		ID:     "run-branch-sync-fail",
		Task:   source.Task{Source: "folder", ExternalID: "sync-fail", Title: "Sync Fail"},
		Source: "folder",
		Status: "paused",
		Stage:  "deliver",
		Error:  "sync de branch falhou (tests): testes falharam; ação: " + action,
		BaseSync: &pipeline.BaseSyncState{
			Status:  "synced",
			BaseRef: "aiw/a",
		},
		BranchSync: &pipeline.BranchSyncState{
			Status:         "failed",
			Strategy:       "merge",
			BaseRef:        "aiw/a",
			FromHead:       "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
			ToCommit:       "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
			Stage:          "tests",
			FailureKind:    pipeline.BranchSyncFailureTest,
			Attempts:       1,
			ExpectedAction: action,
			LastError:      "testes falharam",
			UpdatedAt:      time.Now().UTC(),
		},
		CreatedAt: time.Now().UTC(),
	}
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	if err := store.Put(state.TaskRecord{Source: "folder", ID: "sync-fail", Status: "paused", RunID: run.ID, Title: "Sync Fail"}); err != nil {
		t.Fatal(err)
	}

	situation := callToolResponse(t, server, "situation", `{}`)
	paused, ok := situation["paused"].([]any)
	if !ok || len(paused) != 1 {
		t.Fatalf("paused = %#v", situation["paused"])
	}
	entry, _ := paused[0].(map[string]any)
	branchSync, ok := entry["branch_sync"].(map[string]any)
	if !ok {
		t.Fatalf("branch_sync ausente em situation: %#v", entry)
	}
	if branchSync["status"] != "failed" || branchSync["stage"] != "tests" ||
		branchSync["from_head"] != run.BranchSync.FromHead || branchSync["to_commit"] != run.BranchSync.ToCommit ||
		branchSync["last_error"] != "testes falharam" || branchSync["expected_action"] != action {
		t.Fatalf("branch_sync = %#v", branchSync)
	}
	if entry["base_sync"] == nil {
		t.Fatalf("base_sync existente deveria permanecer: %#v", entry)
	}
	reason, _ := entry["reason"].(string)
	if !strings.Contains(reason, "sync de branch falhou") || !strings.Contains(reason, action) {
		t.Fatalf("reason = %q", reason)
	}

	shown := callToolResponse(t, server, "run_show", `{"run_id":"`+run.ID+`"}`)
	if _, ok := shown["run"].(map[string]any); !ok {
		t.Fatalf("run_show.run = %#v", shown["run"])
	}
	if _, ok := shown["events"]; !ok {
		t.Fatalf("run_show.events ausente: %#v", shown)
	}
	topSync, ok := shown["branch_sync"].(map[string]any)
	if !ok || topSync["stage"] != "tests" {
		t.Fatalf("run_show.branch_sync = %#v", shown["branch_sync"])
	}
	if shown["branch_sync_action"] != action {
		t.Fatalf("run_show.branch_sync_action = %#v", shown["branch_sync_action"])
	}
}
