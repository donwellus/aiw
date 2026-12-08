package mcpserver

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/clean"
	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/daemonevents"
	"github.com/donwellus/aiw/internal/pipeline"
	"github.com/donwellus/aiw/internal/source"
	"github.com/donwellus/aiw/internal/state"
	"github.com/donwellus/aiw/internal/worktree"
)

func runGitMCP(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return string(out)
}

// newCleanSquashServer cria um repositório git real com worktree e branch
// squash-merged entregue, para que clean_preview/clean_apply exercitem a
// herança da correção de squash sem gravar cleanup.json nem eventos.
func newCleanSquashServer(t *testing.T) (*Server, *config.Config, *pipeline.RunState) {
	t.Helper()
	root := t.TempDir()
	runGitMCP(t, root, "init", "-b", "main")
	runGitMCP(t, root, "config", "user.email", "test@example.com")
	runGitMCP(t, root, "config", "user.name", "Test")
	if err := os.WriteFile(filepath.Join(root, "README.md"), []byte("# repo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitMCP(t, root, "add", "-A")
	runGitMCP(t, root, "commit", "-m", "initial")

	cfg := &config.Config{
		Root:     root,
		Defaults: config.Defaults{ClaimTTL: config.Duration(time.Hour)},
	}
	store, err := state.Open(cfg.StateDir())
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	wt, err := worktree.Create(ctx, root, cfg.DataDir(), "run-squash", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wt.Path, "squash.txt"), []byte("squash\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := wt.Commit(ctx, "aiw: squash"); err != nil {
		t.Fatal(err)
	}
	runGitMCP(t, root, "merge", "--squash", wt.Branch)
	runGitMCP(t, root, "commit", "-m", "squash task")

	run := &pipeline.RunState{
		ID:        "run-squash",
		Task:      source.Task{Source: "folder", ExternalID: "task-squash", Title: "Tarefa squash", ClaimKey: "folder:task-squash"},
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
	if err := store.Put(state.TaskRecord{
		Source: "folder",
		ID:     run.Task.ExternalID,
		Status: "succeeded",
		RunID:  run.ID,
		Key:    run.Task.ClaimKey,
	}); err != nil {
		t.Fatal(err)
	}
	server := New(cfg, store, "test", false, strings.NewReader(""), &bytes.Buffer{})
	return server, cfg, run
}

func assertNoCleanupArtifacts(t *testing.T, cfg *config.Config) {
	t.Helper()
	if _, err := os.Stat(clean.RecordPath(cfg)); !os.IsNotExist(err) {
		t.Fatalf("cleanup.json não deveria existir: %v", err)
	}
	if _, err := os.Stat(daemonevents.Path(cfg)); !os.IsNotExist(err) {
		t.Fatalf("eventos de cleanup não deveriam existir: %v", err)
	}
}

func TestCleanPreviewSquash(t *testing.T) {
	server, cfg, run := newCleanSquashServer(t)
	ctx := context.Background()

	value, rpcErr := server.toolClean(ctx, nil, false)
	if rpcErr != nil {
		t.Fatalf("clean_preview: %+v", rpcErr)
	}
	call, ok := value.(map[string]any)
	if !ok {
		t.Fatalf("resultado inesperado: %#v", value)
	}
	result, ok := call["structuredContent"].(*clean.Result)
	if !ok {
		t.Fatalf("structuredContent inesperado: %#v", call["structuredContent"])
	}
	if !result.DryRun {
		t.Fatal("clean_preview deveria ser dry-run")
	}
	if len(result.Actions) != 1 {
		t.Fatalf("ações inesperadas: %+v", result.Actions)
	}
	action := result.Actions[0]
	if action.WorktreeAction != "remove" || action.BranchAction != "delete" {
		t.Fatalf("squash deveria indicar remoção sem --force: %+v", action)
	}
	if !strings.Contains(action.Reason, "entregue (squash)") {
		t.Fatalf("motivo de squash ausente: %+v", action)
	}
	if _, err := os.Stat(run.Worktree); err != nil {
		t.Fatalf("clean_preview não pode remover worktree: %v", err)
	}
	if exists, err := worktree.BranchExists(ctx, cfg.Root, run.Branch); err != nil || !exists {
		t.Fatalf("clean_preview não pode remover branch: %v %v", exists, err)
	}
	assertNoCleanupArtifacts(t, cfg)
}

func TestCleanToolsDoNotRecord(t *testing.T) {
	server, cfg, run := newCleanSquashServer(t)
	ctx := context.Background()

	if _, rpcErr := server.toolClean(ctx, nil, false); rpcErr != nil {
		t.Fatalf("clean_preview: %+v", rpcErr)
	}
	if _, err := os.Stat(run.Worktree); err != nil {
		t.Fatalf("clean_preview não pode remover worktree: %v", err)
	}
	assertNoCleanupArtifacts(t, cfg)

	if _, rpcErr := server.toolClean(ctx, []byte(`{"confirm":true}`), true); rpcErr != nil {
		t.Fatalf("clean_apply: %+v", rpcErr)
	}
	if _, err := os.Stat(run.Worktree); !os.IsNotExist(err) {
		t.Fatalf("clean_apply deveria remover o worktree: %v", err)
	}
	if exists, err := worktree.BranchExists(ctx, cfg.Root, run.Branch); err != nil || exists {
		t.Fatalf("clean_apply deveria remover a branch squash entregue: %v %v", exists, err)
	}
	assertNoCleanupArtifacts(t, cfg)
}
