package control

import (
	"context"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/pipeline"
	"github.com/donwellus/aiw/internal/runlease"
	"github.com/donwellus/aiw/internal/runner"
	"github.com/donwellus/aiw/internal/source"
	"github.com/donwellus/aiw/internal/state"
	"github.com/donwellus/aiw/internal/telemetry"
	"github.com/donwellus/aiw/internal/worktree"
)

func TestEnqueueStackPropagationsAutoResumeOnce(t *testing.T) {
	ctx := context.Background()
	cfg := testConfig(t)
	cfg.Delivery.Merge = "auto"
	store, err := state.Open(cfg.StateDir())
	if err != nil {
		t.Fatal(err)
	}
	ops, err := OpenOperationStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	run := &pipeline.RunState{
		ID:                 "run-auto-resume",
		Task:               source.Task{Source: "folder", ExternalID: "task-auto"},
		Source:             "folder",
		Status:             "paused",
		Stage:              "deliver",
		DeliveryMode:       pipeline.DeliveryModePR,
		PRURL:              "https://github.com/owner/repo/pull/1",
		StackResumePending: true,
		Delivery:           &pipeline.DeliveryState{Status: "waiting_ci"},
	}
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	if err := store.Put(state.TaskRecord{Source: "folder", ID: "task-auto", Status: "paused", RunID: run.ID}); err != nil {
		t.Fatal(err)
	}
	count, err := EnqueueStackPropagations(ctx, cfg, store, ops)
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if count != 1 {
		t.Fatalf("count = %d, esperado 1", count)
	}
	operations, err := ops.List(0)
	if err != nil || len(operations) != 1 {
		t.Fatalf("operations = %+v err=%v", operations, err)
	}
	if operations[0].Action != ActionResume || operations[0].RunID != run.ID {
		t.Fatalf("operação = %+v", operations[0])
	}
	loaded, err := pipeline.LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.StackResumePending {
		t.Fatal("prepare deveria ter limpado StackResumePending sob lease")
	}
	count, err = EnqueueStackPropagations(ctx, cfg, store, ops)
	if err != nil || count != 0 {
		t.Fatalf("segundo sweep count=%d err=%v (não deveria duplicar)", count, err)
	}
}

func TestEnqueueStackPropagationsSkipsPreImplementationAndRunning(t *testing.T) {
	ctx := context.Background()
	cfg := testConfig(t)
	store, err := state.Open(cfg.StateDir())
	if err != nil {
		t.Fatal(err)
	}
	ops, err := OpenOperationStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	for _, run := range []*pipeline.RunState{
		{ID: "run-preimpl", Status: "paused", Stage: "intake", StackParent: &pipeline.StackParentState{TaskID: "A", RunID: "run-a"}, BaseBranch: "main"},
		{ID: "run-running", Status: "running", Stage: "deliver", StackParent: &pipeline.StackParentState{TaskID: "A", RunID: "run-a"}, BaseBranch: "main"},
	} {
		if err := pipeline.SaveRun(cfg, run); err != nil {
			t.Fatal(err)
		}
	}
	count, err := EnqueueStackPropagations(ctx, cfg, store, ops)
	if err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("não deveria enfileirar resume forçado: count=%d", count)
	}
}

func TestEnqueueStackPropagationsCompletesAlreadyCurrent(t *testing.T) {
	ctx := context.Background()
	executor, cfg, ops, _ := newSyncBranchExecutor(t)
	cfg.Delivery.Merge = "manual"
	cfg.Codebase.Branch = "main"
	wt, err := worktree.Create(ctx, cfg.Root, cfg.DataDir(), "run-current", "")
	if err != nil {
		t.Fatal(err)
	}
	run := saveSyncBranchRun(t, cfg, "run-current", wt)
	run.DeliveryMode = pipeline.DeliveryModePR
	run.PRURL = "https://github.com/owner/repo/pull/500"
	run.Stacked = true
	run.StackSyncPending = true
	run.Delivery = &pipeline.DeliveryState{Provider: "github", Kind: "pull_request", URL: run.PRURL, Branch: run.Branch, Status: "waiting_ci"}
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	count, err := EnqueueStackPropagations(ctx, cfg, executor.store, ops)
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if count != 0 {
		t.Fatalf("already_current não deveria enfileirar operação: %d", count)
	}
	loaded, err := pipeline.LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.StackSyncPending || loaded.Delivery == nil || loaded.Delivery.Status != pipeline.DeliveryStatusAwaitingReview {
		t.Fatalf("run não concluiu pending/transição: %+v delivery=%+v", loaded, loaded.Delivery)
	}
	if ok, reason := pipeline.DeliveryPollEligible(loaded, pipeline.MergeModeManual); !ok {
		t.Fatalf("não elegível ao poll: %s", reason)
	}
	events, err := os.ReadFile(filepath.Join(cfg.RunsDir(), run.ID, "events.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(events), `"name":"stack.synced"`) || !strings.Contains(string(events), `"already_current":true`) {
		t.Fatalf("stack.synced already_current ausente: %s", events)
	}
}

func TestEnqueueStackPropagationsSkipsBusyRunAndRetries(t *testing.T) {
	ctx := context.Background()
	executor, cfg, ops, _ := newSyncBranchExecutor(t)
	cfg.Delivery.Merge = "manual"
	cfg.Codebase.Branch = "main"
	wt, err := worktree.Create(ctx, cfg.Root, cfg.DataDir(), "run-busy-sweep", "")
	if err != nil {
		t.Fatal(err)
	}
	run := saveSyncBranchRun(t, cfg, "run-busy-sweep", wt)
	run.DeliveryMode = pipeline.DeliveryModePR
	run.PRURL = "https://github.com/owner/repo/pull/501"
	run.Stacked = true
	run.StackSyncPending = true
	run.Delivery = &pipeline.DeliveryState{Provider: "github", Kind: "pull_request", URL: run.PRURL, Branch: run.Branch, Status: "waiting_ci"}
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	guard, ok, err := runlease.Acquire(cfg, run.ID, "", "", "")
	if err != nil || !ok {
		t.Fatalf("lease: %v %v", ok, err)
	}
	count, err := EnqueueStackPropagations(ctx, cfg, executor.store, ops)
	if err != nil || count != 0 {
		t.Fatalf("sweep com run ocupada: count=%d err=%v", count, err)
	}
	loaded, err := pipeline.LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !loaded.StackSyncPending {
		t.Fatal("sweep não podia alterar run ocupada")
	}
	guard.Release()
	if _, err := EnqueueStackPropagations(ctx, cfg, executor.store, ops); err != nil {
		t.Fatalf("sweep após release: %v", err)
	}
	loaded, err = pipeline.LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.StackSyncPending || loaded.Delivery.Status != pipeline.DeliveryStatusAwaitingReview {
		t.Fatalf("sweep deveria concluir após release: %+v delivery=%+v", loaded, loaded.Delivery)
	}
}

func TestEnqueueStackPropagationsConflictBlocksReenqueue(t *testing.T) {
	ctx := context.Background()
	_, cfg, ops, store := newSyncBranchExecutor(t)
	cfg.Codebase.Branch = "main"
	wt, err := worktree.Create(ctx, cfg.Root, cfg.DataDir(), "run-conflict-block", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfg.Root, "advance.txt"), []byte("main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	recoveryGit(t, cfg.Root, "add", "advance.txt")
	recoveryGit(t, cfg.Root, "commit", "-m", "advance")
	recoveryGit(t, cfg.Root, "push", "origin", "main")
	recoveryGit(t, cfg.Root, "fetch", "origin")
	target := strings.TrimSpace(runGitOut(t, cfg.Root, "rev-parse", "origin/main"))
	run := saveSyncBranchRun(t, cfg, "run-conflict-block", wt)
	run.StackParent = &pipeline.StackParentState{TaskID: "A", RunID: "run-a"}
	run.Stacked = true
	run.BaseBranch = "main"
	run.BaseSync = &pipeline.BaseSyncState{Status: "conflict", ToCommit: target}
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	count, err := EnqueueStackPropagations(ctx, cfg, store, ops)
	if err != nil {
		t.Fatal(err)
	}
	if count != 0 || ops.HasActive(ActionSyncBranch, run.ID) {
		t.Fatalf("conflito existente não podia reenfileirar: count=%d", count)
	}
}

func execGit(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func runGitOut(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := execGit(dir, args...)
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return out
}

func TestRunSyncBranchStackArgPropagates(t *testing.T) {
	ctx := context.Background()
	executor, cfg, ops, _ := newSyncBranchExecutor(t)
	cfg.Delivery.Merge = "manual"
	cfg.Codebase.Branch = "main"
	wt, err := worktree.Create(ctx, cfg.Root, cfg.DataDir(), "run-sync-stack", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfg.Root, "main-change.txt"), []byte("main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	recoveryGit(t, cfg.Root, "add", "main-change.txt")
	recoveryGit(t, cfg.Root, "commit", "-m", "main change")
	recoveryGit(t, cfg.Root, "push", "origin", "main")
	run := saveSyncBranchRun(t, cfg, "run-sync-stack", wt)
	run.DeliveryMode = pipeline.DeliveryModePR
	run.BaseBranch = "main"
	run.StackParent = &pipeline.StackParentState{TaskID: "A", RunID: "run-a"}
	run.Stacked = true
	run.StackSyncPending = true
	run.Delivery = &pipeline.DeliveryState{Provider: "github", Kind: "pull_request", URL: run.PRURL, Branch: run.Branch, Status: "waiting_ci"}
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	operation, err := ops.Enqueue(ActionSyncBranch, run.ID, map[string]any{"strategy": "merge", "force": false, "stack": true})
	if err != nil {
		t.Fatal(err)
	}
	executor.execute(ctx, operation)
	stored, err := ops.Get(operation.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Status != StatusSucceeded || stored.Result["result"] != "synced" {
		t.Fatalf("operação = status %s result %+v error %s", stored.Status, stored.Result, stored.Error)
	}
	loaded, err := pipeline.LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.StackSyncPending || loaded.Delivery == nil || loaded.Delivery.Status != pipeline.DeliveryStatusAwaitingReview {
		t.Fatalf("run = %+v delivery=%+v", loaded, loaded.Delivery)
	}
	events, err := os.ReadFile(filepath.Join(cfg.RunsDir(), run.ID, "events.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(events), `"name":"stack.synced"`) {
		t.Fatalf("stack.synced ausente: %s", events)
	}
	// sincronização de pilha nunca aceita force/rebase
	bad, err := ops.Enqueue(ActionSyncBranch, run.ID, map[string]any{"strategy": "rebase", "force": true, "stack": true})
	if err != nil {
		t.Fatal(err)
	}
	executor.execute(ctx, bad)
	storedBad, err := ops.Get(bad.ID)
	if err != nil {
		t.Fatal(err)
	}
	if storedBad.Status != StatusFailed {
		t.Fatalf("stack+rebase/force deveria falhar: %+v", storedBad)
	}
}

func TestExecutorReconcilesStackTaskRecords(t *testing.T) {
	ctx := context.Background()
	executor, cfg, ops, _ := newTestExecutor(t)
	parent := &pipeline.RunState{
		ID:     "run-reconcile-parent",
		Task:   source.Task{Source: "folder", ExternalID: "parent-rec", Title: "Pai"},
		Source: "folder",
		Status: "paused",
		Stage:  "deliver",
	}
	child := &pipeline.RunState{
		ID:          "run-reconcile-child",
		Task:        source.Task{Source: "folder", ExternalID: "child-rec", Title: "Filho"},
		Source:      "folder",
		Status:      "paused",
		Stage:       "deliver",
		StackParent: &pipeline.StackParentState{TaskID: "parent-rec", RunID: parent.ID},
		Stacked:     true,
	}
	for _, run := range []*pipeline.RunState{parent, child} {
		if err := pipeline.SaveRun(cfg, run); err != nil {
			t.Fatal(err)
		}
	}
	if err := executor.store.Put(state.TaskRecord{Source: "folder", ID: "parent-rec", Status: "paused", RunID: parent.ID}); err != nil {
		t.Fatal(err)
	}
	if err := executor.store.Put(state.TaskRecord{Source: "folder", ID: "child-rec", Status: "paused", RunID: child.ID}); err != nil {
		t.Fatal(err)
	}
	executor.deliveryPoller = func(_ context.Context, runID string) (*pipeline.DeliveryPollResult, error) {
		loadedParent, err := pipeline.LoadRun(cfg, runID)
		if err != nil {
			t.Fatal(err)
		}
		loadedParent.Status = "needs_input"
		loadedParent.Error = "mismerge do pai"
		if err := pipeline.SaveRun(cfg, loadedParent); err != nil {
			t.Fatal(err)
		}
		loadedChild, err := pipeline.LoadRun(cfg, child.ID)
		if err != nil {
			t.Fatal(err)
		}
		loadedChild.Status = "needs_input"
		loadedChild.Error = "PR do pai fechado sem merge"
		if err := pipeline.SaveRun(cfg, loadedChild); err != nil {
			t.Fatal(err)
		}
		return &pipeline.DeliveryPollResult{TaskID: loadedParent.Task.ExternalID, Result: pipeline.DeliveryPollClosed, RunStatus: "needs_input", DeliveryStatus: pipeline.DeliveryStatusAwaitingReview}, nil
	}
	operation, err := ops.Enqueue(ActionDeliveryPoll, parent.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	executor.execute(ctx, operation)
	for id, want := range map[string]string{"parent-rec": "mismerge do pai", "child-rec": "PR do pai fechado sem merge"} {
		record, found := executor.store.FindByID(id)
		if !found {
			t.Fatalf("registro %s ausente", id)
		}
		if record.Status != "needs_input" || record.BlockedReason != want {
			t.Fatalf("registro %s = %+v, esperado needs_input/%q", id, record, want)
		}
	}
}

func TestEnqueueStackPropagationsCascadeABC(t *testing.T) {
	ctx := context.Background()
	base := t.TempDir()
	origin := filepath.Join(base, "origin.git")
	recoveryGit(t, base, "init", "--bare", origin)
	repo := filepath.Join(base, "repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	recoveryGit(t, repo, "init", "-b", "main")
	recoveryGit(t, repo, "config", "user.email", "test@example.com")
	recoveryGit(t, repo, "config", "user.name", "Test")
	if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("# repo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	recoveryGit(t, repo, "add", "README.md")
	recoveryGit(t, repo, "commit", "-m", "initial")
	recoveryGit(t, repo, "remote", "add", "origin", origin)
	recoveryGit(t, repo, "push", "-u", "origin", "main")
	recoveryGit(t, repo, "remote", "set-head", "origin", "main")

	cfg := &config.Config{
		Root:     repo,
		Defaults: config.Defaults{ClaimTTL: config.Duration(time.Hour)},
		Codebase: config.CodebaseConfig{Path: repo, Branch: "main", Remote: "origin", TestCommands: []string{"true"}},
		Sources:  map[string]config.SourceConfig{"folder": {Driver: "folder"}},
		Delivery: config.DeliveryConfig{Merge: "manual", RequireCI: boolPtrTest(false), ExternalReview: "ignore", ResolveConflicts: "off"},
	}
	store, err := state.Open(cfg.StateDir())
	if err != nil {
		t.Fatal(err)
	}
	ops, err := OpenOperationStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	executor := NewExecutor(cfg, store, ops, runner.New(cfg, store, pipeline.New(cfg)), slog.New(slog.NewTextHandler(io.Discard, nil)), telemetry.NewRecorder(), nil)

	// A: branch pai no remote
	recoveryGit(t, repo, "checkout", "-b", "aiw/a")
	if err := os.WriteFile(filepath.Join(repo, "a.txt"), []byte("A\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	recoveryGit(t, repo, "add", "a.txt")
	recoveryGit(t, repo, "commit", "-m", "A1")
	recoveryGit(t, repo, "push", "-u", "origin", "aiw/a")
	aBase := strings.TrimSpace(runGitOut(t, repo, "rev-parse", "HEAD"))
	recoveryGit(t, repo, "checkout", "main")

	// B nasce de A
	wtB, err := worktree.CreateWithBranch(ctx, repo, cfg.DataDir(), "run-b", aBase, "aiw/b")
	if err != nil {
		t.Fatal(err)
	}
	wtB.Remote = "origin"
	if err := os.WriteFile(filepath.Join(wtB.Path, "b.txt"), []byte("B\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runTestGitControl(t, wtB.Path, "add", "b.txt")
	runTestGitControl(t, wtB.Path, "commit", "-m", "B1")
	if err := wtB.Push(ctx); err != nil {
		t.Fatal(err)
	}
	bHead, err := wtB.Head(ctx)
	if err != nil {
		t.Fatal(err)
	}
	runB := stackedControlRun("run-b", "B", wtB, "aiw/a", aBase, "run-a")
	if err := pipeline.SaveRun(cfg, runB); err != nil {
		t.Fatal(err)
	}

	// C nasce de B
	wtC, err := worktree.CreateWithBranch(ctx, repo, cfg.DataDir(), "run-c", bHead, "aiw/c")
	if err != nil {
		t.Fatal(err)
	}
	wtC.Remote = "origin"
	if err := os.WriteFile(filepath.Join(wtC.Path, "c.txt"), []byte("C\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runTestGitControl(t, wtC.Path, "add", "c.txt")
	runTestGitControl(t, wtC.Path, "commit", "-m", "C1")
	if err := wtC.Push(ctx); err != nil {
		t.Fatal(err)
	}
	runC := stackedControlRun("run-c", "C", wtC, "aiw/b", bHead, "run-b")
	if err := pipeline.SaveRun(cfg, runC); err != nil {
		t.Fatal(err)
	}
	recoveryGit(t, repo, "fetch", "origin")

	// A recebe commit novo
	recoveryGit(t, repo, "checkout", "aiw/a")
	if err := os.WriteFile(filepath.Join(repo, "a2.txt"), []byte("A2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	recoveryGit(t, repo, "add", "a2.txt")
	recoveryGit(t, repo, "commit", "-m", "A2")
	recoveryGit(t, repo, "push", "origin", "aiw/a")
	aNew := strings.TrimSpace(runGitOut(t, repo, "rev-parse", "HEAD"))
	recoveryGit(t, repo, "checkout", "main")
	recoveryGit(t, repo, "fetch", "origin")

	// Ciclo 1: enfileira B (não C)
	count, err := EnqueueStackPropagations(ctx, cfg, store, ops)
	if err != nil || count != 1 {
		t.Fatalf("ciclo 1: count=%d err=%v", count, err)
	}
	if !ops.HasActive(ActionSyncBranch, runB.ID) || ops.HasActive(ActionSyncBranch, runC.ID) {
		t.Fatalf("ciclo 1 deveria enfileirar só B")
	}
	runOperations := func() {
		t.Helper()
		for {
			op, err := ops.ClaimNext()
			if err != nil {
				t.Fatal(err)
			}
			if op == nil {
				return
			}
			executor.execute(ctx, op)
		}
	}
	runOperations()
	loadedB, err := pipeline.LoadRun(cfg, runB.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loadedB.Delivery.Status != pipeline.DeliveryStatusAwaitingReview {
		t.Fatalf("B delivery = %+v", loadedB.Delivery)
	}
	containsA, err := wtB.Contains(ctx, aNew)
	if err != nil || !containsA {
		t.Fatalf("B não recebeu commit de A: %v %v", containsA, err)
	}

	// Ciclo 2: agora C está atrás de B
	count, err = EnqueueStackPropagations(ctx, cfg, store, ops)
	if err != nil || count != 1 {
		t.Fatalf("ciclo 2: count=%d err=%v", count, err)
	}
	if !ops.HasActive(ActionSyncBranch, runC.ID) {
		t.Fatalf("ciclo 2 deveria enfileirar C")
	}
	runOperations()
	loadedC, err := pipeline.LoadRun(cfg, runC.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loadedC.StackSyncPending {
		t.Fatal("C deveria ter limpo StackSyncPending")
	}
	containsAInC, err := wtC.Contains(ctx, aNew)
	if err != nil || !containsAInC {
		t.Fatalf("C não recebeu commit de A via cascata: %v %v", containsAInC, err)
	}
}

func boolPtrTest(v bool) *bool { return &v }

func stackedControlRun(id, taskID string, wt *worktree.Worktree, baseBranch, baseCommit, parentRun string) *pipeline.RunState {
	now := time.Now().UTC()
	return &pipeline.RunState{
		ID:               id,
		Task:             source.Task{Source: "folder", ExternalID: taskID, Title: taskID, ClaimKey: "folder:" + taskID},
		Source:           "folder",
		Ref:              source.Ref{Source: "folder", ID: taskID, ClaimKey: "folder:" + taskID},
		Repo:             wt.Repo,
		Worktree:         wt.Path,
		Branch:           wt.Branch,
		BaseCommit:       baseCommit,
		BaseBranch:       baseBranch,
		CodebaseRemote:   "origin",
		CodebaseProvider: "github",
		DeliveryMode:     pipeline.DeliveryModePR,
		Status:           "paused",
		Stage:            "deliver",
		StackParent:      &pipeline.StackParentState{TaskID: "parent-" + taskID, RunID: parentRun},
		Stacked:          true,
		Delivery: &pipeline.DeliveryState{
			Provider: "github",
			Kind:     "pull_request",
			URL:      "https://github.com/owner/repo/pull/" + taskID,
			Branch:   wt.Branch,
			Status:   pipeline.DeliveryStatusAwaitingReview,
		},
		Gates:     map[string]string{"spec": "approved", "plan": "approved"},
		Artifacts: map[string]string{},
		CreatedAt: now,
		UpdatedAt: now,
	}
}

func runTestGitControl(t *testing.T, dir string, args ...string) {
	t.Helper()
	out, err := execGit(dir, args...)
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
}

func TestStackBaseUpdateSweepPolicies(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		policy     string
		wantCount  int
		wantReason string
	}{
		{policy: "wait", wantCount: 0, wantReason: pipeline.BaseUpdateReasonWaitPolicy},
		{policy: "on_advance", wantCount: 1},
		{policy: "when_approved", wantCount: 1},
	} {
		t.Run(tc.policy, func(t *testing.T) {
			f := newControlBaseUpdateFixture(t, tc.policy)
			f.advanceParentBranch(t)
			count, err := EnqueueStackPropagations(ctx, f.cfg, f.store, f.ops)
			if err != nil {
				t.Fatalf("sweep: %v", err)
			}
			if count != tc.wantCount {
				t.Fatalf("count = %d, esperado %d", count, tc.wantCount)
			}
			updates := f.operationsFor(ActionBaseUpdate, f.child.ID)
			if tc.wantCount == 1 {
				if len(updates) != 1 || updates[0].Status != StatusQueued {
					t.Fatalf("ActionBaseUpdate = %+v", updates)
				}
				if kind, _ := updates[0].Args["base_kind"].(string); kind != pipeline.BaseUpdateKindStacked {
					t.Fatalf("args = %+v", updates[0].Args)
				}
			} else if len(updates) != 0 {
				t.Fatalf("não deveria enfileirar: %+v", updates)
			}
			loaded := f.loadChild(t)
			if tc.wantReason != "" {
				if loaded.BaseUpdate == nil || loaded.BaseUpdate.Reason != tc.wantReason ||
					loaded.BaseUpdate.NextCondition != pipeline.BaseUpdateNextPolicyChange {
					t.Fatalf("estado = %+v", loaded.BaseUpdate)
				}
			}
		})
	}
}
