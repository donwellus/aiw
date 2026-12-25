package report

import (
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/pipeline"
	"github.com/donwellus/aiw/internal/source"
	"github.com/donwellus/aiw/internal/state"
)

func TestBuildReportPropagatesBranchSyncAndAction(t *testing.T) {
	cfg := testConfig(t)
	store, err := state.Open(cfg.StateDir())
	if err != nil {
		t.Fatal(err)
	}
	action := "novo commit na base (branch do pai) ou na branch da run, ou pedido explícito sync_branch/resume"
	now := time.Now().UTC()
	run := &pipeline.RunState{
		ID:     "run-branch-sync",
		Task:   source.Task{Source: "folder", ExternalID: "branch-sync", Title: "Branch Sync", ClaimKey: "folder:branch-sync"},
		Source: "folder",
		Status: "paused",
		Stage:  "deliver",
		BranchSync: &pipeline.BranchSyncState{
			Status:         "failed",
			Stage:          "tests",
			FailureKind:    pipeline.BranchSyncFailureTest,
			FromHead:       "aaaa",
			ToCommit:       "bbbb",
			LastError:      "testes falharam",
			ExpectedAction: action,
		},
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	putRecord(t, store, "branch-sync", "paused", run.ID, "folder:branch-sync")
	built, err := Build(cfg, store, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if len(built.Tasks) != 1 {
		t.Fatalf("tasks = %+v", built.Tasks)
	}
	task := built.Tasks[0]
	if task.BranchSync == nil || task.BranchSync.Status != "failed" || task.BranchSync.Stage != "tests" {
		t.Fatalf("branch_sync = %+v", task.BranchSync)
	}
	if task.BranchSyncAction != action {
		t.Fatalf("branch_sync_action = %q", task.BranchSyncAction)
	}
}
