package cli

import (
	"testing"

	"github.com/donwellus/aiw/internal/dependency"
	"github.com/donwellus/aiw/internal/pipeline"
	"github.com/donwellus/aiw/internal/runner"
	"github.com/donwellus/aiw/internal/source"
)

func TestBuildWorkJobPropagatesStack(t *testing.T) {
	task := &source.Task{Source: "folder", ExternalID: "B", Title: "Filho"}
	candidate := runner.Candidate{
		Task: task,
		Ref:  source.Ref{Source: "folder", ID: "B"},
		Repo: "/work/repo",
		Stack: &dependency.StackDecision{
			ParentTaskID: "A",
			ParentRunID:  "run-a",
			ParentBranch: "aiw/a",
		},
	}
	job := buildWorkJob(candidate, true, pipeline.Options{AutoApprove: true, BudgetUSD: 2})
	if job.Task != task || job.Repo != "/work/repo" || !job.Force || !job.Options.AutoApprove {
		t.Fatalf("job = %+v", job)
	}
	if job.Options.Stack == nil {
		t.Fatal("aiw work perdeu Stack ao montar o job")
	}
	if job.Options.Stack.ParentTaskID != "A" || job.Options.Stack.ParentRunID != "run-a" || job.Options.Stack.ParentBranch != "aiw/a" {
		t.Fatalf("stack = %+v", job.Options.Stack)
	}

	noStack := buildWorkJob(runner.Candidate{Task: task}, false, pipeline.Options{})
	if noStack.Options.Stack != nil {
		t.Fatalf("stack inesperado: %+v", noStack.Options.Stack)
	}
}
