package control

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/pipeline"
	"github.com/donwellus/aiw/internal/source"
	"github.com/donwellus/aiw/internal/state"
	"github.com/donwellus/aiw/internal/worktree"
)

func savePausedDependencyRun(t *testing.T, cfg *config.Config, runID, taskID string, deps []string) *pipeline.RunState {
	t.Helper()
	run := &pipeline.RunState{
		ID:     runID,
		Task:   source.Task{Source: "folder", ExternalID: taskID, Title: taskID, DependsOn: deps},
		Source: "folder",
		Ref:    source.Ref{Source: "folder", ID: taskID},
		Status: "paused",
		Stage:  "implement",
		Branch: "aiw/" + runID,
	}
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	return run
}

func TestRunResumeAllBlocksDependentCandidate(t *testing.T) {
	executor, ops := newConcurrencyExecutor(t, 2)
	blockedRun := savePausedDependencyRun(t, executor.cfg, "run-blocked", "task-blocked", []string{"227"})
	if err := executor.store.Put(state.TaskRecord{
		Source: "folder", ID: "task-blocked", Status: "paused", RunID: blockedRun.ID, DependsOn: []string{"227"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := executor.store.Put(state.TaskRecord{
		Source: "folder", ID: "task-free", Status: "paused", RunID: "run-free",
	}); err != nil {
		t.Fatal(err)
	}
	parent, err := ops.Enqueue(ActionResumeAll, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := ops.ClaimNext()
	if err != nil || claimed == nil || claimed.ID != parent.ID {
		t.Fatalf("claim = %+v err=%v", claimed, err)
	}
	executor.execute(context.Background(), claimed)
	stored, err := ops.Get(parent.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Status != StatusSucceeded {
		t.Fatalf("pai = %+v", stored)
	}
	runs, ok := stored.Result["runs"].([]any)
	if !ok || len(runs) != 2 {
		t.Fatalf("runs = %#v", stored.Result["runs"])
	}
	var blockedEntry map[string]any
	for _, raw := range runs {
		entry, _ := raw.(map[string]any)
		if entry["run_id"] == blockedRun.ID {
			blockedEntry = entry
		}
	}
	if blockedEntry == nil || blockedEntry["status"] != resumeAllStatusBlocked {
		t.Fatalf("entrada bloqueada = %#v (runs=%#v)", blockedEntry, runs)
	}
	blockedBy, _ := blockedEntry["blocked_by"].([]any)
	if len(blockedBy) != 1 || blockedBy[0] != "227" || blockedEntry["reason"] == "" {
		t.Fatalf("entrada bloqueada = %#v", blockedEntry)
	}
	children := childOperations(t, ops, parent.ID)
	if len(children) != 1 || children[0].RunID != "run-free" {
		t.Fatalf("filhas = %+v", children)
	}
	record, found := executor.store.Get("folder", "task-blocked")
	if !found || record.Status != "paused" || record.RunID != blockedRun.ID || len(record.BlockedBy) != 1 {
		t.Fatalf("record = %+v found=%v", record, found)
	}
	events, err := os.ReadFile(filepath.Join(executor.cfg.RunsDir(), blockedRun.ID, "events.jsonl"))
	if err != nil || !strings.Contains(string(events), "resume.blocked") {
		t.Fatalf("events = %s err=%v", events, err)
	}
}

func TestRunResumeOperationBlockedDoesNotRunEngine(t *testing.T) {
	executor, cfg, ops, _ := newTestExecutor(t)
	run := savePausedDependencyRun(t, cfg, "run-blocked", "task-blocked", []string{"227"})
	if err := executor.store.Put(state.TaskRecord{
		Source: "folder", ID: "task-blocked", Status: "paused", RunID: run.ID, DependsOn: []string{"227"},
	}); err != nil {
		t.Fatal(err)
	}
	runDir := filepath.Join(cfg.RunsDir(), run.ID)
	before, err := os.ReadFile(filepath.Join(runDir, "run.json"))
	if err != nil {
		t.Fatal(err)
	}
	operation, err := ops.Enqueue(ActionResume, run.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	executor.tick(context.Background())
	stored, err := ops.Get(operation.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Status != StatusSucceeded {
		t.Fatalf("operação = %+v", stored)
	}
	if stored.Result["status"] != "blocked" || stored.Result["blocked"] != true {
		t.Fatalf("result = %#v", stored.Result)
	}
	blockedBy, _ := stored.Result["blocked_by"].([]any)
	if len(blockedBy) != 1 || blockedBy[0] != "227" || stored.Result["reason"] == "" {
		t.Fatalf("result = %#v", stored.Result)
	}
	after, err := os.ReadFile(filepath.Join(runDir, "run.json"))
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatalf("run.json alterado")
	}
}

func TestEnqueueBaseRecoveriesSkipsBlocked(t *testing.T) {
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
		Task:       source.Task{Source: "folder", ExternalID: "1", DependsOn: []string{"227"}},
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
	if err := store.Put(state.TaskRecord{
		Source: "folder", ID: "1", Status: "needs_input", RunID: run.ID, DependsOn: []string{"227"},
	}); err != nil {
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
	if count != 0 {
		t.Fatalf("count = %d", count)
	}
	operations, err := ops.List(0)
	if err != nil || len(operations) != 0 {
		t.Fatalf("operations = %+v err=%v", operations, err)
	}
	events, err := os.ReadFile(filepath.Join(cfg.RunsDir(), run.ID, "events.jsonl"))
	if err != nil || !strings.Contains(string(events), "resume.blocked") {
		t.Fatalf("events = %s err=%v", events, err)
	}
}

func TestEnqueueNetworkRecoveriesSkipsBlocked(t *testing.T) {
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
	now := time.Now().UTC()
	run := &pipeline.RunState{
		ID:     "run-net",
		Task:   source.Task{Source: "folder", ExternalID: "task-net", DependsOn: []string{"227"}},
		Status: "waiting_network",
		Stage:  "intake",
		Network: &pipeline.NetworkState{
			Operation:   "gh",
			Attempts:    1,
			LastError:   "falha",
			NextRetryAt: now.Add(-time.Minute),
			UpdatedAt:   now,
		},
	}
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	if err := store.Put(state.TaskRecord{
		Source: "folder", ID: "task-net", Status: "waiting_network", RunID: run.ID, DependsOn: []string{"227"},
	}); err != nil {
		t.Fatal(err)
	}
	enqueued, err := EnqueueNetworkRecoveries(ctx, cfg, store, ops, now)
	if err != nil {
		t.Fatal(err)
	}
	if enqueued != 0 {
		t.Fatalf("enqueued = %d", enqueued)
	}
	operations, err := ops.List(0)
	if err != nil || len(operations) != 0 {
		t.Fatalf("operations = %+v err=%v", operations, err)
	}
	events, err := os.ReadFile(filepath.Join(cfg.RunsDir(), run.ID, "events.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(events), "network.restored") {
		t.Fatalf("network.restored não deveria ser emitido: %s", events)
	}
	if !strings.Contains(string(events), "resume.blocked") {
		t.Fatalf("resume.blocked ausente: %s", events)
	}
	record, _ := store.Get("folder", "task-net")
	if len(record.BlockedBy) != 1 || record.BlockedBy[0] != "227" || record.BlockedReason == "" {
		t.Fatalf("record = %+v", record)
	}
}

func TestResumeDrainPausedReportsBlocked(t *testing.T) {
	cfg := drainCancelConfig(t)
	run := &pipeline.RunState{
		ID:                  "run-drain",
		Task:                source.Task{Source: "folder", ExternalID: "task-drain", DependsOn: []string{"227"}},
		Source:              "folder",
		Status:              "paused",
		Stage:               "implement",
		DrainPauseRequestID: "req-1",
	}
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	store, err := state.Open(cfg.StateDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Put(state.TaskRecord{
		Source: "folder", ID: "task-drain", Status: "paused", RunID: run.ID, DependsOn: []string{"227"},
	}); err != nil {
		t.Fatal(err)
	}
	result, err := ResumeDrainPaused(context.Background(), cfg, "req-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Runs) != 1 {
		t.Fatalf("runs = %+v", result.Runs)
	}
	entry := result.Runs[0]
	if entry.Status != DrainResumeBlocked || entry.Reason == "" || len(entry.BlockedBy) != 1 || entry.BlockedBy[0] != "227" {
		t.Fatalf("entry = %+v", entry)
	}
	ops, err := OpenOperationStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	operations, err := ops.List(0)
	if err != nil || len(operations) != 0 {
		t.Fatalf("operations = %+v err=%v", operations, err)
	}
	loaded, err := pipeline.LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Status != "paused" || loaded.DrainPauseRequestID != "req-1" {
		t.Fatalf("run alterada: %+v", loaded)
	}
}

func TestEnqueueStackPropagationsSkipsBlocked(t *testing.T) {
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
		ID:                 "run-auto",
		Task:               source.Task{Source: "folder", ExternalID: "task-auto", DependsOn: []string{"227"}},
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
	if err := store.Put(state.TaskRecord{
		Source: "folder", ID: "task-auto", Status: "paused", RunID: run.ID, DependsOn: []string{"227"},
	}); err != nil {
		t.Fatal(err)
	}
	count, err := EnqueueStackPropagations(ctx, cfg, store, ops)
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if count != 0 {
		t.Fatalf("count = %d", count)
	}
	operations, err := ops.List(0)
	if err != nil || len(operations) != 0 {
		t.Fatalf("operations = %+v err=%v", operations, err)
	}
	loaded, err := pipeline.LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !loaded.StackResumePending {
		t.Fatal("StackResumePending não deveria ser limpo")
	}
	events, err := os.ReadFile(filepath.Join(cfg.RunsDir(), run.ID, "events.jsonl"))
	if err != nil || !strings.Contains(string(events), "resume.blocked") {
		t.Fatalf("events = %s err=%v", events, err)
	}
}
