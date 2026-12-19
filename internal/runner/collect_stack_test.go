package runner

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/pipeline"
	"github.com/donwellus/aiw/internal/source"
	"github.com/donwellus/aiw/internal/state"
)

type stackCollectSource struct {
	tasks map[string]*source.Task
	refs  []source.Ref
}

func (s *stackCollectSource) Name() string      { return "folder" }
func (s *stackCollectSource) Caps() source.Caps { return source.Caps{Dependencies: true} }
func (s *stackCollectSource) List(context.Context, source.Filter) ([]source.Ref, error) {
	return append([]source.Ref(nil), s.refs...), nil
}
func (s *stackCollectSource) Fetch(_ context.Context, ref source.Ref) (*source.Task, error) {
	task := s.tasks[ref.ID]
	if task == nil {
		return nil, os.ErrNotExist
	}
	copied := *task
	return &copied, nil
}

func installCollectFakeGH(t *testing.T, statusJSON string) {
	t.Helper()
	dir := t.TempDir()
	script := fmt.Sprintf(`#!/bin/sh
if [ "$1 $2" = "pr view" ]; then
  echo '%s'
  exit 0
fi
echo '{}'
`, statusJSON)
	if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func newCollectStackFixture(t *testing.T, mode string) (*Runner, *state.Store, *config.Config, string) {
	t.Helper()
	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{
		Root:     root,
		Defaults: config.Defaults{ClaimTTL: config.Duration(time.Hour)},
		Codebase: config.CodebaseConfig{Path: repo},
	}
	cfg.Dependencies.StartAfter = mode
	store, err := state.Open(cfg.StateDir())
	if err != nil {
		t.Fatal(err)
	}
	taskA := &source.Task{Source: "folder", ExternalID: "A", Title: "Pai", ClaimKey: "folder:A"}
	if err := pipeline.SaveRun(cfg, &pipeline.RunState{
		ID:               "run-a",
		Task:             *taskA,
		Source:           "folder",
		Ref:              source.Ref{Source: "folder", ID: "A", ClaimKey: "folder:A"},
		Repo:             repo,
		Branch:           "aiw/a",
		PRURL:            "https://github.com/owner/repo/pull/A",
		Status:           "paused",
		Stage:            "deliver",
		CodebaseProvider: "github",
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.Put(state.TaskRecord{Key: "folder:A", Source: "folder", ID: "A", Status: "paused", RunID: "run-a"}); err != nil {
		t.Fatal(err)
	}
	r := New(cfg, store, pipeline.New(cfg))
	return r, store, cfg, repo
}

func TestCollectPropagatesStackDecision(t *testing.T) {
	installCollectFakeGH(t, `{"state":"OPEN","mergeable":"MERGEABLE","headRefName":"aiw/head-a"}`)
	r, _, cfg, repo := newCollectStackFixture(t, "pr_open")
	tasks := &stackCollectSource{
		tasks: map[string]*source.Task{
			"A": {Source: "folder", ExternalID: "A", Title: "Pai", ClaimKey: "folder:A"},
			"B": {Source: "folder", ExternalID: "B", Title: "Filho", ClaimKey: "folder:B", DependsOn: []string{"A"}},
		},
		refs: []source.Ref{
			{Source: "folder", ID: "A", ClaimKey: "folder:A"},
			{Source: "folder", ID: "B", ClaimKey: "folder:B"},
		},
	}
	candidates, _, err := r.Collect(context.Background(), tasks, source.Filter{}, repo, false, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(candidates) != 1 || candidates[0].Task.ExternalID != "B" {
		t.Fatalf("candidates = %+v", candidates)
	}
	stack := candidates[0].Stack
	if stack == nil || stack.ParentTaskID != "A" || stack.ParentRunID != "run-a" || stack.ParentBranch != "aiw/head-a" {
		t.Fatalf("stack = %+v", stack)
	}
	req := PipelineStack(stack)
	if req == nil || req.ParentTaskID != "A" || req.ParentRunID != "run-a" || req.ParentBranch != "aiw/head-a" {
		t.Fatalf("PipelineStack = %+v", req)
	}
	if PipelineStack(nil) != nil {
		t.Fatal("PipelineStack(nil) deveria ser nil")
	}
	_ = cfg
}

func TestCollectDoneDoesNotPopulateStack(t *testing.T) {
	installCollectFakeGH(t, `{"state":"OPEN","mergeable":"MERGEABLE","headRefName":"aiw/head-a"}`)
	r, _, _, repo := newCollectStackFixture(t, "done")
	tasks := &stackCollectSource{
		tasks: map[string]*source.Task{
			"A": {Source: "folder", ExternalID: "A", Title: "Pai", ClaimKey: "folder:A"},
			"B": {Source: "folder", ExternalID: "B", Title: "Filho", ClaimKey: "folder:B", DependsOn: []string{"A"}},
		},
		refs: []source.Ref{
			{Source: "folder", ID: "A", ClaimKey: "folder:A"},
			{Source: "folder", ID: "B", ClaimKey: "folder:B"},
		},
	}
	candidates, skips, err := r.Collect(context.Background(), tasks, source.Filter{}, repo, false, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(candidates) != 0 {
		t.Fatalf("done não deveria liberar: %+v", candidates)
	}
	foundBlocked := false
	for _, skip := range skips {
		if skip.TaskID == "B" && skip.Status == "blocked" {
			foundBlocked = true
		}
	}
	if !foundBlocked {
		t.Fatalf("skips = %+v", skips)
	}
}
