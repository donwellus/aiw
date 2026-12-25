package runner

import (
	"context"
	"testing"

	"github.com/donwellus/aiw/internal/source"
	"github.com/donwellus/aiw/internal/state"
)

func TestCheckSkipsHoldEvenWithForce(t *testing.T) {
	run, _ := newTestRunner(t)
	task := testTask("001")
	task.Labels = []string{"AIW:HOLD"}

	for _, force := range []bool{false, true} {
		outcome, skip := run.Check(task, force)
		if !skip {
			t.Fatalf("force=%v: esperava skip", force)
		}
		if outcome.TaskID != task.ExternalID || outcome.Title != task.Title {
			t.Fatalf("force=%v: outcome inesperado: %+v", force, outcome)
		}
		if outcome.Status != "skipped" || outcome.Reason != "em hold (aiw:hold)" {
			t.Fatalf("force=%v: outcome inesperado: %+v", force, outcome)
		}
	}
}

func TestCheckHoldOverridesOtherSkipReasons(t *testing.T) {
	run, store := newTestRunner(t)
	task := testTask("001")
	task.Labels = []string{"aiw:hold"}
	if err := store.Put(state.TaskRecord{
		Source:      task.Source,
		ID:          task.ExternalID,
		Status:      "succeeded",
		RunID:       "run-1",
		ContentHash: task.ContentHash,
	}); err != nil {
		t.Fatal(err)
	}
	outcome, skip := run.Check(task, false)
	if !skip || outcome.Status != "skipped" || outcome.Reason != "em hold (aiw:hold)" {
		t.Fatalf("outcome = %+v skip=%v", outcome, skip)
	}
}

func TestCollectSkipsHoldWithoutExcludeLabels(t *testing.T) {
	run, store := newTestRunner(t)
	task := testTask("1")
	task.Source = "github"
	task.ClaimKey = "github:1"
	task.Labels = []string{"aiw:hold"}
	src := fakePRSource{task: task}

	candidates, skips, err := run.Collect(context.Background(), src, source.Filter{}, "/tmp", false, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(candidates) != 0 {
		t.Fatalf("candidates = %+v", candidates)
	}
	if len(skips) != 1 || skips[0].Status != "skipped" || skips[0].Reason != "em hold (aiw:hold)" {
		t.Fatalf("skips = %+v", skips)
	}
	if _, found := store.Get("github", "1"); found {
		t.Fatal("hold não deveria persistir estado")
	}

	task.Labels = nil
	candidates, skips, err = run.Collect(context.Background(), src, source.Filter{}, "/tmp", false, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(candidates) != 1 || candidates[0].Task.ExternalID != "1" || len(skips) != 0 {
		t.Fatalf("sem hold: candidates=%+v skips=%+v", candidates, skips)
	}
}

func TestCollectHoldWithForceStillSkipped(t *testing.T) {
	run, _ := newTestRunner(t)
	held := testTask("1")
	held.Labels = []string{"aiw:hold"}
	unheld := testTask("2")
	src := fakeDependencySource{tasks: []*source.Task{held, unheld}}

	candidates, skips, err := run.Collect(context.Background(), src, source.Filter{}, "/tmp", true, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(candidates) != 1 || candidates[0].Task.ExternalID != "2" {
		t.Fatalf("candidates = %+v", candidates)
	}
	if len(skips) != 1 || skips[0].TaskID != "1" || skips[0].Status != "skipped" || skips[0].Reason != "em hold (aiw:hold)" {
		t.Fatalf("skips = %+v", skips)
	}
}

func TestExecuteSkipsHold(t *testing.T) {
	run, store := newTestRunner(t)
	task := testTask("001")
	task.Labels = []string{"aiw:hold"}

	outcome := run.Execute(context.Background(), Request{Task: task, Repo: "/tmp"})
	if outcome.Status != "skipped" || outcome.Reason != "em hold (aiw:hold)" {
		t.Fatalf("outcome = %+v", outcome)
	}
	if _, found := store.Get(task.Source, task.ExternalID); found {
		t.Fatal("hold não deveria gravar estado")
	}
}
