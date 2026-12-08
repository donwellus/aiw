package control

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/pipeline"
	"github.com/donwellus/aiw/internal/state"
	"github.com/donwellus/aiw/internal/worktree"
)

func recoveryGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("git %v: %v: %s", args, err, stderr.String())
	}
}

func TestOperationOptionsBaseSync(t *testing.T) {
	options := operationOptions(map[string]any{"sync_base": true, "allow_needs_input": true})
	if !options.SyncBase || !options.AllowNeedsInput {
		t.Fatalf("options = %+v", options)
	}
}

func TestEnqueueBaseRecoveries(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	cfg := &config.Config{Root: root}
	repo := filepath.Join(root, "repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	recoveryGit(t, repo, "init", "-b", "main")
	recoveryGit(t, repo, "config", "user.email", "test@example.com")
	recoveryGit(t, repo, "config", "user.name", "Test")
	if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("base\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	recoveryGit(t, repo, "add", "-A")
	recoveryGit(t, repo, "commit", "-m", "initial")

	wt, err := worktree.Create(ctx, repo, cfg.DataDir(), "run-stale", "")
	if err != nil {
		t.Fatal(err)
	}
	run := &pipeline.RunState{
		ID:         "run-stale",
		Repo:       repo,
		Worktree:   wt.Path,
		Branch:     wt.Branch,
		BaseCommit: wt.BaseCommit,
		Status:     "needs_input",
		Stage:      "intake",
	}
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	store, err := state.Open(cfg.StateDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Put(state.TaskRecord{Source: "folder", ID: "1", Status: "needs_input", RunID: run.ID}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	recoveryGit(t, repo, "add", "-A")
	recoveryGit(t, repo, "commit", "-m", "main advance")

	ops, err := OpenOperationStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	count, err := EnqueueBaseRecoveries(ctx, cfg, store, ops)
	if err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("count = %d", count)
	}
	operations, err := ops.List(0)
	if err != nil || len(operations) != 1 {
		t.Fatalf("operations = %+v, err=%v", operations, err)
	}
	op := operations[0]
	if op.Action != ActionResume || op.RunID != run.ID || op.Args["sync_base"] != true || op.Args["allow_needs_input"] != true {
		t.Fatalf("operação = %+v", op)
	}
	count, err = EnqueueBaseRecoveries(ctx, cfg, store, ops)
	if err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("recuperação duplicada enfileirada: %d", count)
	}
}

func TestEnqueueNetworkRecoveriesRespectsNextRetryAt(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	cfg := &config.Config{Root: root}
	store, err := state.Open(cfg.StateDir())
	if err != nil {
		t.Fatal(err)
	}
	ops, err := OpenOperationStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()

	early := &pipeline.RunState{
		ID:     "run-early",
		Status: "waiting_network",
		Stage:  "intake",
		Network: &pipeline.NetworkState{
			Operation:   "engine",
			Attempts:    2,
			LastError:   "dial tcp: i/o timeout",
			NextRetryAt: now.Add(time.Hour),
			UpdatedAt:   now,
		},
	}
	ready := &pipeline.RunState{
		ID:     "run-ready",
		Status: "waiting_network",
		Stage:  "intake",
		Network: &pipeline.NetworkState{
			Operation:   "gh",
			Attempts:    1,
			LastError:   "error connecting to api.github.com",
			NextRetryAt: now.Add(-time.Minute),
			UpdatedAt:   now,
		},
	}
	for _, run := range []*pipeline.RunState{early, ready} {
		if err := pipeline.SaveRun(cfg, run); err != nil {
			t.Fatal(err)
		}
		if err := store.Put(state.TaskRecord{Source: "folder", ID: run.ID, Status: "waiting_network", RunID: run.ID}); err != nil {
			t.Fatal(err)
		}
	}

	enqueued, err := EnqueueNetworkRecoveries(ctx, cfg, store, ops, now)
	if err != nil {
		t.Fatalf("EnqueueNetworkRecoveries: %v", err)
	}
	if enqueued != 1 {
		t.Fatalf("enqueued = %d", enqueued)
	}
	if ops.HasActive(ActionResume, "run-early") {
		t.Fatal("run adiantada não deveria ser enfileirada")
	}
	if !ops.HasActive(ActionResume, "run-ready") {
		t.Fatal("run pronta deveria ser enfileirada")
	}
	events, err := os.ReadFile(filepath.Join(cfg.RunsDir(), "run-ready", "events.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(events, []byte("network.restored")) {
		t.Fatalf("esperava network.restored: %s", events)
	}

	enqueued, err = EnqueueNetworkRecoveries(ctx, cfg, store, ops, now)
	if err != nil {
		t.Fatal(err)
	}
	if enqueued != 0 {
		t.Fatalf("não deveria duplicar operação ativa, enqueued=%d", enqueued)
	}
}
