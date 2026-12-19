package cli

import (
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/pipeline"
	"github.com/donwellus/aiw/internal/source"
	"github.com/donwellus/aiw/internal/state"
)

func TestCLIMergeParentClosedReconcilesChildTaskRecord(t *testing.T) {
	_, cfg, parent, logPath := seedCLIMergeRun(t, "manual")
	now := time.Now().UTC()
	child := &pipeline.RunState{
		ID:          "run-cli-child-closed",
		Task:        source.Task{Source: "folder", ExternalID: "79", Title: "Filho"},
		Source:      "folder",
		Repo:        parent.Repo,
		BaseBranch:  "aiw/parent",
		Status:      "paused",
		Stage:       "deliver",
		StackParent: &pipeline.StackParentState{TaskID: "78", RunID: parent.ID},
		Stacked:     true,
		Gates:       map[string]string{},
		Artifacts:   map[string]string{},
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	if err := pipeline.SaveRun(cfg, child); err != nil {
		t.Fatal(err)
	}
	store, err := state.Open(cfg.StateDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Put(state.TaskRecord{Source: "folder", ID: "79", Title: "Filho", Status: "paused", RunID: child.ID}); err != nil {
		t.Fatal(err)
	}
	installCLIMergeGH(t, logPath, `{"state":"CLOSED","mergeable":"UNKNOWN"}`, `null`)
	_, err = executeRoot(t, "--root", cfg.Root, "merge", parent.ID)
	if err == nil {
		t.Fatal("merge manual de PR CLOSED deveria retornar pendência")
	}
	loadedChild, err := pipeline.LoadRun(cfg, child.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loadedChild.Status != "needs_input" || loadedChild.Error == "" {
		t.Fatalf("filho não foi para needs_input: %+v", loadedChild)
	}
	record, found := store.FindByRunID(child.ID)
	if !found {
		t.Fatal("TaskRecord do filho ausente")
	}
	if record.Status != "needs_input" || record.BlockedReason != loadedChild.Error {
		t.Fatalf("TaskRecord do filho desatualizado: %+v (run.Error=%q)", record, loadedChild.Error)
	}
}

func TestCLIMergeMismergedTargetReconcilesTaskRecord(t *testing.T) {
	_, cfg, run, logPath := seedCLIMergeRun(t, "manual")
	run.Stacked = true
	run.BaseBranch = "aiw/parent"
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	installCLIMergeGH(t, logPath, `{"state":"MERGED","mergeable":"MERGEABLE","baseRefName":"aiw/parent"}`, `null`)
	_, err := executeRoot(t, "--root", cfg.Root, "merge", run.ID)
	if err == nil {
		t.Fatal("merge de filho empilhado na base errada deveria falhar")
	}
	loaded, err := pipeline.LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Status != "needs_input" || !loaded.StackMismerged || loaded.Error == "" {
		t.Fatalf("run não registrou mismerge: %+v", loaded)
	}
	store, err := state.Open(cfg.StateDir())
	if err != nil {
		t.Fatal(err)
	}
	record, found := store.FindByRunID(run.ID)
	if !found {
		t.Fatal("TaskRecord da run ausente")
	}
	if record.Status != "needs_input" || record.BlockedReason != loaded.Error {
		t.Fatalf("TaskRecord da run desatualizado: %+v (run.Error=%q)", record, loaded.Error)
	}
}
