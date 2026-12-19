package report

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/pipeline"
	"github.com/donwellus/aiw/internal/source"
	"github.com/donwellus/aiw/internal/state"
)

func TestBuildExposesStackParentAndBaseBranch(t *testing.T) {
	cfg := testConfig(t)
	store, err := state.Open(cfg.StateDir())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	run := &pipeline.RunState{
		ID:         "run-stack-report",
		Task:       source.Task{Source: "folder", ExternalID: "child-1", Title: "Filho", ClaimKey: "folder:child-1"},
		Source:     "folder",
		Repo:       cfg.Root,
		BaseBranch: "aiw/parent",
		Status:     "paused",
		Stage:      "deliver",
		StackParent: &pipeline.StackParentState{
			TaskID: "parent-1",
			RunID:  "run-parent-report",
		},
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	if err := store.Put(state.TaskRecord{Source: "folder", ID: "child-1", Status: "paused", RunID: run.ID, Key: "folder:child-1"}); err != nil {
		t.Fatal(err)
	}
	built, err := Build(cfg, store, Options{})
	if err != nil {
		t.Fatal(err)
	}
	var task *Task
	for i := range built.Tasks {
		if built.Tasks[i].ID == "child-1" {
			task = &built.Tasks[i]
		}
	}
	if task == nil {
		t.Fatalf("tarefa ausente: %+v", built.Tasks)
	}
	if task.BaseBranch != "aiw/parent" || task.StackParent == nil || task.StackParent.TaskID != "parent-1" || task.StackParent.RunID != "run-parent-report" {
		t.Fatalf("task = %+v", task)
	}
	encoded, err := json.Marshal(built)
	if err != nil {
		t.Fatal(err)
	}
	text := string(encoded)
	if !strings.Contains(text, `"base_branch":"aiw/parent"`) || !strings.Contains(text, `"stack_parent":{"task_id":"parent-1","run_id":"run-parent-report"}`) {
		t.Fatalf("JSON do report sem base/stack_parent: %s", text)
	}
}
