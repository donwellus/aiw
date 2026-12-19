package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/clean"
	"github.com/donwellus/aiw/internal/pipeline"
	"github.com/donwellus/aiw/internal/source"
	"github.com/donwellus/aiw/internal/state"
	"github.com/donwellus/aiw/internal/worktree"
)

func runGitCLI(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("git %v: %v: %s", args, err, stderr.String())
	}
	return stdout.String()
}

func TestCleanCommandSquashMergedBranchWithoutForce(t *testing.T) {
	root, cfg := setupCleanupRunProject(t, "manual", "    spec: auto\n    plan: auto\n", "  enabled: false\n  interval: 0\n")
	ctx := context.Background()

	repo := filepath.Join(root, "demo")
	wt, err := worktree.Create(ctx, repo, cfg.DataDir(), "run-clean-squash", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wt.Path, "clean-squash.txt"), []byte("squash\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := wt.Commit(ctx, "aiw: clean squash"); err != nil {
		t.Fatal(err)
	}
	runGitCLI(t, repo, "merge", "--squash", wt.Branch)
	runGitCLI(t, repo, "commit", "-m", "squash clean")

	run := &pipeline.RunState{
		ID:        "run-clean-squash",
		Task:      source.Task{Source: "folder", ExternalID: "task-clean-squash", Title: "Clean squash", ClaimKey: "folder:task-clean-squash"},
		Source:    "folder",
		Repo:      wt.Repo,
		Worktree:  wt.Path,
		Branch:    wt.Branch,
		Status:    "succeeded",
		PRMerged:  true,
		CreatedAt: time.Now().UTC(),
	}
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	store, err := state.Open(cfg.StateDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Put(state.TaskRecord{
		Source: "folder",
		ID:     run.Task.ExternalID,
		Status: "succeeded",
		RunID:  run.ID,
		Key:    run.Task.ClaimKey,
	}); err != nil {
		t.Fatal(err)
	}
	if merged, err := worktree.BranchMerged(ctx, repo, wt.Branch, "main"); err != nil || merged {
		t.Fatalf("fixture deveria simular squash não ancestral: merged=%v err=%v", merged, err)
	}

	out, err := executeRoot(t, "--root", root, "clean", "--json")
	if err != nil {
		t.Fatalf("clean: %v\n%s", err, out)
	}
	var result clean.Result
	if err := json.Unmarshal([]byte(out), &result); err != nil {
		t.Fatalf("JSON do clean inválido: %v\n%s", err, out)
	}
	if result.DryRun || result.Summary.WorktreesRemoved != 1 || result.Summary.BranchesDeleted != 1 {
		t.Fatalf("clean squash inesperado: %+v", result.Summary)
	}
	if len(result.Actions) != 1 || !strings.Contains(result.Actions[0].Reason, "entregue (squash)") {
		t.Fatalf("motivo de squash ausente: %+v", result.Actions)
	}
	if _, err := os.Stat(wt.Path); !os.IsNotExist(err) {
		t.Fatalf("worktree deveria ter sido removido: %v", err)
	}
	if ok, err := worktree.BranchExists(ctx, repo, wt.Branch); err != nil || ok {
		t.Fatalf("branch squash deveria ter sido apagada: %v %v", ok, err)
	}
	record, ok := clean.ReadRecord(cfg)
	if !ok || record.Trigger != "manual" || record.Summary.BranchesDeleted != 1 {
		t.Fatalf("cleanup.json manual inesperado: %+v ok=%v", record, ok)
	}
	if len(record.Actions) != 1 || record.Actions[0].RunID != run.ID {
		t.Fatalf("ação manual inesperada: %+v", record.Actions)
	}
}

func TestCleanCommandMissingLocalBase(t *testing.T) {
	root, cfg := setupCleanupRunProject(t, "manual", "    spec: auto\n    plan: auto\n", "  enabled: false\n  interval: 0\n")
	ctx := context.Background()

	repo := filepath.Join(root, "demo")
	wt, err := worktree.Create(ctx, repo, cfg.DataDir(), "run-clean-no-base", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wt.Path, "clean-no-base.txt"), []byte("squash\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := wt.Commit(ctx, "aiw: clean no base"); err != nil {
		t.Fatal(err)
	}
	baseSHA := strings.TrimSpace(runGitCLI(t, repo, "rev-parse", "main"))
	runGitCLI(t, repo, "update-ref", "refs/remotes/upstream/release", baseSHA)
	runGitCLI(t, repo, "merge", "--squash", wt.Branch)
	runGitCLI(t, repo, "commit", "-m", "squash clean no base")

	run := &pipeline.RunState{
		ID:               "run-clean-no-base",
		Task:             source.Task{Source: "folder", ExternalID: "task-clean-no-base", Title: "Clean no base", ClaimKey: "folder:task-clean-no-base"},
		Source:           "folder",
		Repo:             wt.Repo,
		Worktree:         wt.Path,
		Branch:           wt.Branch,
		BaseBranch:       "release",
		CodebaseRemote:   "upstream",
		CodebaseProvider: "github",
		Status:           "succeeded",
		PRMerged:         true,
		CreatedAt:        time.Now().UTC(),
	}
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	store, err := state.Open(cfg.StateDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Put(state.TaskRecord{
		Source: "folder",
		ID:     run.Task.ExternalID,
		Status: "succeeded",
		RunID:  run.ID,
		Key:    run.Task.ClaimKey,
	}); err != nil {
		t.Fatal(err)
	}

	out, err := executeRoot(t, "--root", root, "clean", "--json")
	if err != nil {
		t.Fatalf("clean: %v\n%s", err, out)
	}
	var result clean.Result
	if err := json.Unmarshal([]byte(out), &result); err != nil {
		t.Fatalf("JSON do clean inválido: %v\n%s", err, out)
	}
	if result.Summary.BranchesDeleted != 1 || result.Summary.Errors != 0 {
		t.Fatalf("resumo inesperado: %+v", result.Summary)
	}
	if len(result.Actions) != 1 || result.Actions[0].BranchAction != "delete" || result.Actions[0].Error != "" {
		t.Fatalf("ação inesperada: %+v", result.Actions)
	}
	if ok, err := worktree.BranchExists(ctx, repo, wt.Branch); err != nil || ok {
		t.Fatalf("branch deveria ter sido apagada: %v %v", ok, err)
	}
	record, ok := clean.ReadRecord(cfg)
	if !ok || record.Summary.Errors != 0 || len(record.Errors) != 0 || len(record.Actions) != 1 || record.Actions[0].Error != "" {
		t.Fatalf("cleanup.json inesperado: %+v ok=%v", record, ok)
	}
}
