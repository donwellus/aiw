package control

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/pipeline"
	"github.com/donwellus/aiw/internal/state"
	"github.com/donwellus/aiw/internal/worktree"
)

type stackGateFixture struct {
	cfg           *config.Config
	ops           *OperationStore
	store         *state.Store
	p             *pipeline.Pipeline
	run           *pipeline.RunState
	wt            *worktree.Worktree
	childHead     string
	parentNewHead string
}

func installStackSyncResolver(t *testing.T, cfg *config.Config, file, content string) {
	t.Helper()
	dir := t.TempDir()
	script := filepath.Join(dir, "resolve.sh")
	quoted := "'" + strings.ReplaceAll(content, "'", `'\''`) + "'"
	body := "#!/bin/sh\nprintf '%s\\n' " + quoted + " > \"$PWD/" + file + "\"\nprintf 'DECISION: RESOLVED\\n'\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	if cfg.Engines == nil {
		cfg.Engines = map[string]config.EngineConfig{}
	}
	cfg.Engines["resolver"] = config.EngineConfig{Driver: "exec", Command: []string{script}}
	if cfg.Stages == nil {
		cfg.Stages = map[string]config.StageConfig{}
	}
	cfg.Stages["correct"] = config.StageConfig{Engine: "resolver"}
}

func newStackGateFixture(t *testing.T, testCommand string) *stackGateFixture {
	t.Helper()
	ctx := context.Background()
	_, cfg, ops, store := newSyncBranchExecutor(t)
	cfg.Delivery.ResolveConflicts = "auto"
	cfg.Network.MaxRetries = 5
	installStackSyncResolver(t, cfg, "conflict.txt", "resolved\n")
	repo := cfg.Root

	if err := os.WriteFile(filepath.Join(repo, "conflict.txt"), []byte("base\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	recoveryGit(t, repo, "add", "conflict.txt")
	recoveryGit(t, repo, "commit", "-m", "main conflict base")
	recoveryGit(t, repo, "push", "origin", "main")
	parentBase := strings.TrimSpace(runGitOut(t, repo, "rev-parse", "HEAD"))

	recoveryGit(t, repo, "checkout", "-b", "aiw/a")
	recoveryGit(t, repo, "push", "-u", "origin", "aiw/a")

	wt, err := worktree.CreateWithBranch(ctx, repo, cfg.DataDir(), "run-child", parentBase, "aiw/child")
	if err != nil {
		t.Fatal(err)
	}
	wt.Remote = "origin"
	if err := os.WriteFile(filepath.Join(wt.Path, "conflict.txt"), []byte("feature\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runTestGitControl(t, wt.Path, "add", "conflict.txt")
	runTestGitControl(t, wt.Path, "commit", "-m", "child feature")
	childHead, err := wt.Head(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := wt.Push(ctx); err != nil {
		t.Fatal(err)
	}

	recoveryGit(t, repo, "checkout", "aiw/a")
	if err := os.WriteFile(filepath.Join(repo, "conflict.txt"), []byte("parent\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	recoveryGit(t, repo, "add", "conflict.txt")
	recoveryGit(t, repo, "commit", "-m", "parent advance")
	parentNewHead := strings.TrimSpace(runGitOut(t, repo, "rev-parse", "HEAD"))
	recoveryGit(t, repo, "push", "origin", "aiw/a")

	run := saveSyncBranchRun(t, cfg, "run-child", wt)
	run.Status = "paused"
	run.Stage = "deliver"
	run.BaseBranch = "aiw/a"
	run.BaseCommit = parentBase
	run.DeliveryMode = pipeline.DeliveryModePR
	run.Delivery = &pipeline.DeliveryState{
		Provider: "github",
		Kind:     "pull_request",
		Branch:   run.Branch,
		Status:   pipeline.DeliveryStatusManualReview,
	}
	run.StackParent = &pipeline.StackParentState{TaskID: "parent", RunID: "run-parent"}
	run.Stacked = true
	run.StackSyncPending = true
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	cfg.Codebase.TestCommands = []string{testCommand}
	return &stackGateFixture{
		cfg:           cfg,
		ops:           ops,
		store:         store,
		p:             pipeline.New(cfg),
		run:           run,
		wt:            wt,
		childHead:     childHead,
		parentNewHead: parentNewHead,
	}
}

func stackGateEvents(t *testing.T, f *stackGateFixture) []map[string]any {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(f.cfg.RunsDir(), f.run.ID, "events.jsonl"))
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		t.Fatal(err)
	}
	var events []map[string]any
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var entry map[string]any
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatalf("evento inválido %q: %v", line, err)
		}
		events = append(events, entry)
	}
	return events
}

func stackGateCount(events []map[string]any, name string) int {
	total := 0
	for _, event := range events {
		if event["name"] == name {
			total++
		}
	}
	return total
}

func stackGateConflictCalls(events []map[string]any) int {
	total := 0
	for _, event := range events {
		if event["name"] == "engine.call" && event["step"] == "conflict" {
			total++
		}
	}
	return total
}

func TestEnqueueStackPropagationsSkipsSameTestFailureOnce(t *testing.T) {
	ctx := context.Background()
	f := newStackGateFixture(t, "false")
	if _, err := f.p.SyncBranch(ctx, f.run.ID, pipeline.SyncBranchOptions{Strategy: pipeline.SyncBranchMerge, StackPropagation: true, Automatic: true}); err == nil {
		t.Fatal("falha de teste esperada")
	}
	loaded, err := pipeline.LoadRun(f.cfg, f.run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Status != "paused" || loaded.BranchSync == nil || loaded.BranchSync.Status != "failed" || loaded.BranchSync.Stage != "tests" ||
		loaded.BranchSync.FromHead != f.childHead || loaded.BranchSync.ToCommit != f.parentNewHead || loaded.BranchSync.ResolutionCommit == "" {
		t.Fatalf("estado de falha = %+v sync=%+v", loaded, loaded.BranchSync)
	}
	for i := 0; i < 3; i++ {
		count, err := EnqueueStackPropagations(ctx, f.cfg, f.store, f.ops)
		if err != nil {
			t.Fatalf("sweep %d: %v", i, err)
		}
		if count != 0 || f.ops.HasActive(ActionSyncBranch, f.run.ID) {
			t.Fatalf("sweep %d não deveria enfileirar: count=%d", i, count)
		}
	}
	reloaded, err := pipeline.LoadRun(f.cfg, f.run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !reloaded.BranchSync.SkipNotified {
		t.Fatal("SkipNotified deveria estar persistido após reload")
	}
	events := stackGateEvents(t, f)
	if got := stackGateCount(events, "branch.sync.failed"); got != 1 {
		t.Fatalf("branch.sync.failed = %d, esperado 1", got)
	}
	if got := stackGateCount(events, "branch.sync.skipped"); got != 1 {
		t.Fatalf("branch.sync.skipped = %d, esperado 1", got)
	}
	if got := stackGateConflictCalls(events); got != 1 {
		t.Fatalf("engine.call conflict = %d, esperado 1", got)
	}
	if got := stackGateCount(events, "tests.result"); got != 1 {
		t.Fatalf("tests.result = %d, esperado 1", got)
	}
	// Simula restart: novo sweep abre store/ops do disco e recarrega runs.
	ops2, err := OpenOperationStore(f.cfg)
	if err != nil {
		t.Fatal(err)
	}
	store2, err := state.Open(f.cfg.StateDir())
	if err != nil {
		t.Fatal(err)
	}
	count, err := EnqueueStackPropagations(ctx, f.cfg, store2, ops2)
	if err != nil || count != 0 {
		t.Fatalf("sweep pós-restart: count=%d err=%v", count, err)
	}
	if got := stackGateCount(stackGateEvents(t, f), "branch.sync.skipped"); got != 1 {
		t.Fatalf("branch.sync.skipped pós-restart = %d, esperado 1", got)
	}
	remote := strings.Fields(runGitOut(t, f.cfg.Root, "ls-remote", "origin", "refs/heads/"+f.wt.Branch))
	if len(remote) == 0 || remote[0] != f.childHead {
		t.Fatalf("head remoto mudou: %v, esperado %q", remote, f.childHead)
	}
}

func TestEnqueueStackPropagationsReleasesOnNewParentOrRunCommit(t *testing.T) {
	ctx := context.Background()
	t.Run("commit novo na base", func(t *testing.T) {
		f := newStackGateFixture(t, "false")
		if _, err := f.p.SyncBranch(ctx, f.run.ID, pipeline.SyncBranchOptions{Strategy: pipeline.SyncBranchMerge, StackPropagation: true, Automatic: true}); err == nil {
			t.Fatal("falha de teste esperada")
		}
		if err := os.WriteFile(filepath.Join(f.cfg.Root, "parent-new.txt"), []byte("novo\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		recoveryGit(t, f.cfg.Root, "add", "parent-new.txt")
		recoveryGit(t, f.cfg.Root, "commit", "-m", "parent new")
		recoveryGit(t, f.cfg.Root, "push", "origin", "aiw/a")
		count, err := EnqueueStackPropagations(ctx, f.cfg, f.store, f.ops)
		if err != nil {
			t.Fatal(err)
		}
		if count != 1 || !f.ops.HasActive(ActionSyncBranch, f.run.ID) {
			t.Fatalf("commit novo na base deveria liberar sync: count=%d", count)
		}
	})
	t.Run("commit novo na branch da run", func(t *testing.T) {
		f := newStackGateFixture(t, "false")
		if _, err := f.p.SyncBranch(ctx, f.run.ID, pipeline.SyncBranchOptions{Strategy: pipeline.SyncBranchMerge, StackPropagation: true, Automatic: true}); err == nil {
			t.Fatal("falha de teste esperada")
		}
		if err := os.WriteFile(filepath.Join(f.wt.Path, "child-new.txt"), []byte("novo\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		runTestGitControl(t, f.wt.Path, "add", "child-new.txt")
		runTestGitControl(t, f.wt.Path, "commit", "-m", "child new")
		count, err := EnqueueStackPropagations(ctx, f.cfg, f.store, f.ops)
		if err != nil {
			t.Fatal(err)
		}
		if count != 1 || !f.ops.HasActive(ActionSyncBranch, f.run.ID) {
			t.Fatalf("commit novo na branch deveria liberar sync: count=%d", count)
		}
	})
}

func TestEnqueueStackPropagationsTransientBackoffAndLimit(t *testing.T) {
	ctx := context.Background()
	t.Run("respeita backoff futuro", func(t *testing.T) {
		f := newStackGateFixture(t, "true")
		run, err := pipeline.LoadRun(f.cfg, f.run.ID)
		if err != nil {
			t.Fatal(err)
		}
		run.BranchSync = &pipeline.BranchSyncState{
			Status:         "failed",
			BaseRef:        "aiw/a",
			FromHead:       f.childHead,
			ToCommit:       f.parentNewHead,
			Stage:          "push",
			FailureKind:    pipeline.BranchSyncFailureTransient,
			Attempts:       1,
			NextRetryAt:    time.Now().UTC().Add(10 * time.Minute),
			ExpectedAction: "aguardar",
		}
		if err := pipeline.SaveRun(f.cfg, run); err != nil {
			t.Fatal(err)
		}
		count, err := EnqueueStackPropagations(ctx, f.cfg, f.store, f.ops)
		if err != nil || count != 0 {
			t.Fatalf("backoff futuro não podia enfileirar: count=%d err=%v", count, err)
		}
		if got := stackGateCount(stackGateEvents(t, f), "branch.sync.skipped"); got != 0 {
			t.Fatalf("skip durante backoff = %d, esperado 0", got)
		}

		run.BranchSync.NextRetryAt = time.Now().UTC().Add(-time.Minute)
		if err := pipeline.SaveRun(f.cfg, run); err != nil {
			t.Fatal(err)
		}
		count, err = EnqueueStackPropagations(ctx, f.cfg, f.store, f.ops)
		if err != nil || count != 1 || !f.ops.HasActive(ActionSyncBranch, f.run.ID) {
			t.Fatalf("retry vencido deveria enfileirar: count=%d err=%v", count, err)
		}
	})
	t.Run("limite esgotado para e emite skip", func(t *testing.T) {
		f := newStackGateFixture(t, "true")
		f.cfg.Network.MaxRetries = 2
		run, err := pipeline.LoadRun(f.cfg, f.run.ID)
		if err != nil {
			t.Fatal(err)
		}
		run.BranchSync = &pipeline.BranchSyncState{
			Status:         "failed",
			BaseRef:        "aiw/a",
			FromHead:       f.childHead,
			ToCommit:       f.parentNewHead,
			Stage:          "push",
			FailureKind:    pipeline.BranchSyncFailureTransient,
			Attempts:       2,
			ExpectedAction: "limite esgotado",
		}
		if err := pipeline.SaveRun(f.cfg, run); err != nil {
			t.Fatal(err)
		}
		count, err := EnqueueStackPropagations(ctx, f.cfg, f.store, f.ops)
		if err != nil || count != 0 {
			t.Fatalf("limite esgotado não podia enfileirar: count=%d err=%v", count, err)
		}
		if got := stackGateCount(stackGateEvents(t, f), "branch.sync.skipped"); got != 1 {
			t.Fatalf("branch.sync.skipped = %d, esperado 1", got)
		}
	})
}

func TestEnqueueStackPropagationsNewPairEmitsNewSkipEvent(t *testing.T) {
	ctx := context.Background()
	f := newStackGateFixture(t, "false")
	if _, err := f.p.SyncBranch(ctx, f.run.ID, pipeline.SyncBranchOptions{Strategy: pipeline.SyncBranchMerge, StackPropagation: true, Automatic: true}); err == nil {
		t.Fatal("falha de teste esperada")
	}
	for i := 0; i < 2; i++ {
		count, err := EnqueueStackPropagations(ctx, f.cfg, f.store, f.ops)
		if err != nil || count != 0 {
			t.Fatalf("sweep %d: count=%d err=%v", i, count, err)
		}
	}
	if got := stackGateCount(stackGateEvents(t, f), "branch.sync.skipped"); got != 1 {
		t.Fatalf("branch.sync.skipped inicial = %d, esperado 1", got)
	}
	if err := os.WriteFile(filepath.Join(f.cfg.Root, "parent-next.txt"), []byte("novo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	recoveryGit(t, f.cfg.Root, "add", "parent-next.txt")
	recoveryGit(t, f.cfg.Root, "commit", "-m", "parent next")
	recoveryGit(t, f.cfg.Root, "push", "origin", "aiw/a")
	if _, err := f.p.SyncBranch(ctx, f.run.ID, pipeline.SyncBranchOptions{Strategy: pipeline.SyncBranchMerge, StackPropagation: true, Automatic: true}); err == nil {
		t.Fatal("falha de teste no novo par esperada")
	}
	reloaded, err := pipeline.LoadRun(f.cfg, f.run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.BranchSync == nil || reloaded.BranchSync.SkipNotified {
		t.Fatalf("novo par deveria resetar SkipNotified: %+v", reloaded.BranchSync)
	}
	count, err := EnqueueStackPropagations(ctx, f.cfg, f.store, f.ops)
	if err != nil || count != 0 {
		t.Fatalf("sweep novo par: count=%d err=%v", count, err)
	}
	if got := stackGateCount(stackGateEvents(t, f), "branch.sync.skipped"); got != 2 {
		t.Fatalf("branch.sync.skipped = %d, esperado 2", got)
	}
	events := stackGateEvents(t, f)
	if got := stackGateConflictCalls(events); got != 2 {
		t.Fatalf("engine.call conflict = %d, esperado 2", got)
	}
}
