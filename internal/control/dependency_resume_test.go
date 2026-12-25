package control

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/draining"
	"github.com/donwellus/aiw/internal/pause"
	"github.com/donwellus/aiw/internal/pipeline"
	"github.com/donwellus/aiw/internal/runner"
	"github.com/donwellus/aiw/internal/source"
	"github.com/donwellus/aiw/internal/state"
)

type depResumeFixture struct {
	cfg      *config.Config
	store    *state.Store
	ops      *OperationStore
	root     string
	repo     string
	tasksDir string
}

func newDepResumeFixture(t *testing.T, mode string) *depResumeFixture {
	t.Helper()
	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	tasksDir := filepath.Join(root, "tasks")
	if err := os.MkdirAll(tasksDir, 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{
		Root:     root,
		Defaults: config.Defaults{ClaimTTL: config.Duration(time.Hour)},
		Codebase: config.CodebaseConfig{Path: repo},
		Sources: map[string]config.SourceConfig{
			"folder": {
				Driver:    "folder",
				Path:      "./tasks",
				DoingDir:  "./tasks/doing",
				DoneDir:   "./tasks/done",
				FailedDir: "./tasks/failed",
			},
		},
	}
	cfg.Dependencies.StartAfter = mode
	store, err := state.Open(cfg.StateDir())
	if err != nil {
		t.Fatal(err)
	}
	ops, err := OpenOperationStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return &depResumeFixture{cfg: cfg, store: store, ops: ops, root: root, repo: repo, tasksDir: tasksDir}
}

func (f *depResumeFixture) writeTask(t *testing.T, id string, dependsOn, labels []string, location string) {
	t.Helper()
	dir := f.tasksDir
	if location != "" {
		dir = filepath.Join(f.tasksDir, location)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	b.WriteString("---\n")
	b.WriteString("id: " + id + "\n")
	b.WriteString("title: Tarefa " + id + "\n")
	b.WriteString("repo: ./repo\n")
	if len(dependsOn) > 0 {
		b.WriteString("depends_on:\n")
		for _, dep := range dependsOn {
			b.WriteString("  - \"" + dep + "\"\n")
		}
	}
	if len(labels) > 0 {
		b.WriteString("labels:\n")
		for _, label := range labels {
			b.WriteString("  - \"" + label + "\"\n")
		}
	}
	b.WriteString("---\nImplemente.\n")
	if err := os.WriteFile(filepath.Join(dir, id+".md"), []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
}

func (f *depResumeFixture) saveRun(t *testing.T, runID, taskID, status, stage string) *pipeline.RunState {
	t.Helper()
	run := &pipeline.RunState{
		ID:     runID,
		Task:   source.Task{Source: "folder", ExternalID: taskID, Title: "Tarefa " + taskID},
		Source: "folder",
		Ref:    source.Ref{Source: "folder", ID: taskID},
		Repo:   f.repo,
		Status: status,
		Stage:  stage,
		Branch: "aiw/" + runID,
	}
	if err := pipeline.SaveRun(f.cfg, run); err != nil {
		t.Fatal(err)
	}
	return run
}

func (f *depResumeFixture) putPausedRecord(t *testing.T, taskID, runID string, dependsOn, blockedBy []string) {
	t.Helper()
	if err := f.store.Put(state.TaskRecord{
		Source:        "folder",
		ID:            taskID,
		Title:         "Tarefa " + taskID,
		Status:        "paused",
		RunID:         runID,
		DependsOn:     dependsOn,
		BlockedBy:     blockedBy,
		BlockedReason: "aguardando dependência",
	}); err != nil {
		t.Fatal(err)
	}
}

func depResumeEvents(t *testing.T, cfg *config.Config, runID string) []map[string]any {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(cfg.RunsDir(), runID, "events.jsonl"))
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		t.Fatal(err)
	}
	events := make([]map[string]any, 0)
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var event map[string]any
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			t.Fatal(err)
		}
		events = append(events, event)
	}
	return events
}

func countEventsNamed(events []map[string]any, name string) int {
	count := 0
	for _, event := range events {
		if event["name"] == name {
			count++
		}
	}
	return count
}

func TestEnqueueDependencyResumeRecoveriesUnblocksPausedRun(t *testing.T) {
	ctx := context.Background()
	f := newDepResumeFixture(t, "done")
	f.writeTask(t, "dep", nil, nil, "done")
	f.writeTask(t, "child", []string{"dep"}, nil, "")
	f.saveRun(t, "run-child", "child", "paused", "implement")
	f.putPausedRecord(t, "child", "run-child", []string{"dep"}, []string{"dep"})
	if err := f.store.Put(state.TaskRecord{Source: "folder", ID: "dep", Status: "succeeded"}); err != nil {
		t.Fatal(err)
	}

	enqueued, err := EnqueueDependencyResumeRecoveries(ctx, f.cfg, f.store, f.ops)
	if err != nil {
		t.Fatal(err)
	}
	if enqueued != 1 {
		t.Fatalf("enqueued = %d", enqueued)
	}
	operations, err := f.ops.List(0)
	if err != nil || len(operations) != 1 {
		t.Fatalf("operations = %+v err=%v", operations, err)
	}
	op := operations[0]
	if op.Action != ActionResume || op.RunID != "run-child" || op.Args["dependency_unblocked"] != true {
		t.Fatalf("op = %+v", op)
	}
	record, found := f.store.Get("folder", "child")
	if !found || record.Status != "paused" || record.RunID != "run-child" || len(record.BlockedBy) != 0 || record.BlockedReason != "" || len(record.DependsOn) != 1 || record.DependsOn[0] != "dep" {
		t.Fatalf("record = %+v found=%v", record, found)
	}
	events := depResumeEvents(t, f.cfg, "run-child")
	if len(events) != 1 || events[0]["name"] != runner.ResumeUnblockedEvent {
		t.Fatalf("events = %+v", events)
	}
	if events[0]["run_id"] != "run-child" || events[0]["stage"] != "implement" || events[0]["operation_id"] != op.ID {
		t.Fatalf("event = %+v", events[0])
	}
	blockedBy, _ := events[0]["blocked_by"].([]any)
	dependsOn, _ := events[0]["depends_on"].([]any)
	if len(blockedBy) != 1 || blockedBy[0] != "dep" || len(dependsOn) != 1 || dependsOn[0] != "dep" {
		t.Fatalf("event payload = %+v", events[0])
	}
	runEntries, err := os.ReadDir(f.cfg.RunsDir())
	if err != nil || len(runEntries) != 1 || runEntries[0].Name() != "run-child" {
		t.Fatalf("nova run criada? entries=%+v err=%v", runEntries, err)
	}

	enqueued, err = EnqueueDependencyResumeRecoveries(ctx, f.cfg, f.store, f.ops)
	if err != nil || enqueued != 0 {
		t.Fatalf("segundo sweep: enqueued=%d err=%v", enqueued, err)
	}
	operations, _ = f.ops.List(0)
	if len(operations) != 1 {
		t.Fatalf("operations após retry = %+v", operations)
	}
	if events := depResumeEvents(t, f.cfg, "run-child"); len(events) != 1 {
		t.Fatalf("eventos duplicados: %+v", events)
	}
}

func TestClearDependencyBlockForResumeRechecksRecord(t *testing.T) {
	f := newDepResumeFixture(t, "done")
	gate := runner.DependencyGate{DependsOn: []string{"dep", "outra"}}
	base := state.TaskRecord{
		Key: "folder:child", Source: "folder", ID: "child", Title: "Tarefa child",
		Status: "paused", RunID: "run-child", DependsOn: []string{"dep"},
		BlockedBy: []string{"dep"}, BlockedReason: "pendente", ContentHash: "h1",
	}
	if err := f.store.Put(base); err != nil {
		t.Fatal(err)
	}
	if err := clearDependencyBlockForResume(f.store, base, gate); err != nil {
		t.Fatal(err)
	}
	cleared, _ := f.store.Get("folder", "child")
	if cleared.Status != "paused" || cleared.RunID != "run-child" || len(cleared.BlockedBy) != 0 || cleared.BlockedReason != "" || len(cleared.DependsOn) != 2 || cleared.ContentHash != "h1" || cleared.Key != "folder:child" {
		t.Fatalf("cleared = %+v", cleared)
	}

	t.Run("record running concorrente", func(t *testing.T) {
		f := newDepResumeFixture(t, "done")
		observed := state.TaskRecord{Source: "folder", ID: "child", Status: "paused", RunID: "run-child", BlockedBy: []string{"dep"}, BlockedReason: "pendente"}
		current := observed
		current.Status = "running"
		if err := f.store.Put(current); err != nil {
			t.Fatal(err)
		}
		if err := clearDependencyBlockForResume(f.store, observed, gate); err != errDependencyResumeNotEligible {
			t.Fatalf("err = %v", err)
		}
		got, _ := f.store.Get("folder", "child")
		if got.Status != "running" || len(got.BlockedBy) != 1 {
			t.Fatalf("record alterado = %+v", got)
		}
	})

	t.Run("conjunto diferente", func(t *testing.T) {
		f := newDepResumeFixture(t, "done")
		observed := state.TaskRecord{Source: "folder", ID: "child", Status: "paused", RunID: "run-child", BlockedBy: []string{"dep"}, BlockedReason: "pendente"}
		current := observed
		current.BlockedBy = []string{"outra"}
		if err := f.store.Put(current); err != nil {
			t.Fatal(err)
		}
		if err := clearDependencyBlockForResume(f.store, observed, gate); err != errDependencyResumeNotEligible {
			t.Fatalf("err = %v", err)
		}
		if got, _ := f.store.Get("folder", "child"); len(got.BlockedBy) != 1 || got.BlockedBy[0] != "outra" {
			t.Fatalf("record alterado = %+v", got)
		}
	})

	t.Run("mesmo conjunto em ordem diferente", func(t *testing.T) {
		f := newDepResumeFixture(t, "done")
		observed := state.TaskRecord{Source: "folder", ID: "child", Status: "paused", RunID: "run-child", BlockedBy: []string{"a", "b"}, BlockedReason: "pendente"}
		current := observed
		current.BlockedBy = []string{"b", "a"}
		if err := f.store.Put(current); err != nil {
			t.Fatal(err)
		}
		if err := clearDependencyBlockForResume(f.store, observed, gate); err != nil {
			t.Fatalf("err = %v", err)
		}
		if got, _ := f.store.Get("folder", "child"); len(got.BlockedBy) != 0 {
			t.Fatalf("record não limpo = %+v", got)
		}
	})

	t.Run("run_id diferente", func(t *testing.T) {
		f := newDepResumeFixture(t, "done")
		observed := state.TaskRecord{Source: "folder", ID: "child", Status: "paused", RunID: "run-child", BlockedBy: []string{"dep"}}
		current := observed
		current.RunID = "outra-run"
		if err := f.store.Put(current); err != nil {
			t.Fatal(err)
		}
		if err := clearDependencyBlockForResume(f.store, observed, gate); err != errDependencyResumeNotEligible {
			t.Fatalf("err = %v", err)
		}
		if got, _ := f.store.Get("folder", "child"); got.RunID != "outra-run" || len(got.BlockedBy) != 1 {
			t.Fatalf("record alterado = %+v", got)
		}
	})

	t.Run("record removido", func(t *testing.T) {
		f := newDepResumeFixture(t, "done")
		observed := state.TaskRecord{Source: "folder", ID: "child", Status: "paused", RunID: "run-child", BlockedBy: []string{"dep"}}
		if err := clearDependencyBlockForResume(f.store, observed, gate); err != errDependencyResumeNotEligible {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestEnqueueDependencyResumeRecoveriesRespectsRunLease(t *testing.T) {
	ctx := context.Background()
	f := newDepResumeFixture(t, "done")
	f.writeTask(t, "dep", nil, nil, "done")
	f.writeTask(t, "child", []string{"dep"}, nil, "")
	f.saveRun(t, "run-child", "child", "paused", "implement")
	f.putPausedRecord(t, "child", "run-child", []string{"dep"}, []string{"dep"})
	if err := f.store.Put(state.TaskRecord{Source: "folder", ID: "dep", Status: "succeeded"}); err != nil {
		t.Fatal(err)
	}
	acquired, err := f.ops.AcquireLease("run-child")
	if err != nil || !acquired {
		t.Fatalf("lease: acquired=%v err=%v", acquired, err)
	}
	enqueued, err := EnqueueDependencyResumeRecoveries(ctx, f.cfg, f.store, f.ops)
	if err != nil || enqueued != 0 {
		t.Fatalf("com lease: enqueued=%d err=%v", enqueued, err)
	}
	if ops, _ := f.ops.List(0); len(ops) != 0 {
		t.Fatalf("ops = %+v", ops)
	}
	if events := depResumeEvents(t, f.cfg, "run-child"); len(events) != 0 {
		t.Fatalf("events = %+v", events)
	}
	if record, _ := f.store.Get("folder", "child"); len(record.BlockedBy) != 1 || record.BlockedReason == "" {
		t.Fatalf("record perdeu bloqueio: %+v", record)
	}
	f.ops.ReleaseLease("run-child")
	enqueued, err = EnqueueDependencyResumeRecoveries(ctx, f.cfg, f.store, f.ops)
	if err != nil || enqueued != 1 {
		t.Fatalf("após lease: enqueued=%d err=%v", enqueued, err)
	}
	if record, _ := f.store.Get("folder", "child"); len(record.BlockedBy) != 0 {
		t.Fatalf("record não limpo: %+v", record)
	}
}

func TestEnqueueDependencyResumeRecoveriesDoesNotOverwriteNewerRecord(t *testing.T) {
	ctx := context.Background()
	f := newDepResumeFixture(t, "done")
	f.writeTask(t, "dep", nil, nil, "done")
	f.writeTask(t, "child", []string{"dep"}, nil, "")
	f.saveRun(t, "run-child", "child", "paused", "implement")
	f.putPausedRecord(t, "child", "run-child", []string{"dep"}, []string{"dep"})
	if err := f.store.Put(state.TaskRecord{Source: "folder", ID: "dep", Status: "succeeded"}); err != nil {
		t.Fatal(err)
	}
	if enqueued, err := EnqueueDependencyResumeRecoveries(ctx, f.cfg, f.store, f.ops); err != nil || enqueued != 1 {
		t.Fatalf("enqueued=%d err=%v", enqueued, err)
	}
	newer := state.TaskRecord{
		Source: "folder", ID: "child", Title: "Tarefa child", Status: "running",
		RunID: "run-child", DependsOn: []string{"dep"}, BlockedBy: []string{"outra"}, BlockedReason: "novo",
	}
	if err := f.store.Put(newer); err != nil {
		t.Fatal(err)
	}
	if enqueued, err := EnqueueDependencyResumeRecoveries(ctx, f.cfg, f.store, f.ops); err != nil || enqueued != 0 {
		t.Fatalf("segundo sweep: enqueued=%d err=%v", enqueued, err)
	}
	got, _ := f.store.Get("folder", "child")
	if got.Status != "running" || len(got.BlockedBy) != 1 || got.BlockedBy[0] != "outra" {
		t.Fatalf("record sobrescrito: %+v", got)
	}
}

func TestEnqueueDependencyResumeRecoveriesBusyOperationRetries(t *testing.T) {
	ctx := context.Background()
	f := newDepResumeFixture(t, "done")
	f.writeTask(t, "dep", nil, nil, "done")
	f.writeTask(t, "child", []string{"dep"}, nil, "")
	f.saveRun(t, "run-child", "child", "paused", "implement")
	f.putPausedRecord(t, "child", "run-child", []string{"dep"}, []string{"dep"})
	if err := f.store.Put(state.TaskRecord{Source: "folder", ID: "dep", Status: "succeeded"}); err != nil {
		t.Fatal(err)
	}
	active, err := f.ops.Enqueue(ActionDeliveryPoll, "run-child", nil)
	if err != nil {
		t.Fatal(err)
	}
	if enqueued, err := EnqueueDependencyResumeRecoveries(ctx, f.cfg, f.store, f.ops); err != nil || enqueued != 0 {
		t.Fatalf("busy: enqueued=%d err=%v", enqueued, err)
	}
	if ops, _ := f.ops.List(0); len(ops) != 1 || ops[0].ID != active.ID {
		t.Fatalf("ops = %+v", ops)
	}
	if events := depResumeEvents(t, f.cfg, "run-child"); countEventsNamed(events, runner.ResumeUnblockedEvent) != 0 {
		t.Fatalf("evento emitido com operação busy: %+v", events)
	}
	if record, _ := f.store.Get("folder", "child"); len(record.BlockedBy) != 1 {
		t.Fatalf("record limpo indevidamente: %+v", record)
	}
	claimed, err := f.ops.ClaimNext()
	if err != nil || claimed == nil || claimed.ID != active.ID {
		t.Fatalf("claim = %+v err=%v", claimed, err)
	}
	if err := f.ops.Finish(active.ID, StatusSucceeded, map[string]any{}, ""); err != nil {
		t.Fatal(err)
	}
	if enqueued, err := EnqueueDependencyResumeRecoveries(ctx, f.cfg, f.store, f.ops); err != nil || enqueued != 1 {
		t.Fatalf("após idle: enqueued=%d err=%v", enqueued, err)
	}
	ops, _ := f.ops.List(0)
	resumes := 0
	for _, op := range ops {
		if op.Action == ActionResume && op.RunID == "run-child" {
			resumes++
		}
	}
	if resumes != 1 {
		t.Fatalf("resumes = %d ops=%+v", resumes, ops)
	}
	events := depResumeEvents(t, f.cfg, "run-child")
	if countEventsNamed(events, runner.ResumeUnblockedEvent) != 1 {
		t.Fatalf("events = %+v", events)
	}
	if record, _ := f.store.Get("folder", "child"); len(record.BlockedBy) != 0 {
		t.Fatalf("record não limpo: %+v", record)
	}
}

func TestEnqueueDependencyResumeRecoveriesRespectsOperationalGates(t *testing.T) {
	ctx := context.Background()
	type gateFixture struct {
		name string
		// setup aplica o gate; clear remove o gate se transitório.
		setup func(t *testing.T, f *depResumeFixture)
		clear func(t *testing.T, f *depResumeFixture)
	}
	cases := []gateFixture{
		{
			name: "pause_global",
			setup: func(t *testing.T, f *depResumeFixture) {
				if err := pause.Set(f.cfg.DataDir(), "manual"); err != nil {
					t.Fatal(err)
				}
			},
			clear: func(t *testing.T, f *depResumeFixture) {
				if err := pause.Clear(f.cfg.DataDir()); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "drain",
			setup: func(t *testing.T, f *depResumeFixture) {
				if err := draining.Write(f.cfg.DataDir(), draining.State{RequestedAt: time.Now().UTC(), Reason: "teste"}); err != nil {
					t.Fatal(err)
				}
			},
			clear: func(t *testing.T, f *depResumeFixture) {
				if err := draining.Clear(f.cfg.DataDir()); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "aiw_hold",
			setup: func(t *testing.T, f *depResumeFixture) {
				f.writeTask(t, "child", []string{"dep"}, []string{source.HoldLabel}, "")
			},
			clear: func(t *testing.T, f *depResumeFixture) {
				f.writeTask(t, "child", []string{"dep"}, nil, "")
			},
		},
		{
			name: "manual_pause_marker",
			setup: func(t *testing.T, f *depResumeFixture) {
				if err := os.WriteFile(filepath.Join(f.cfg.RunsDir(), "run-child", pipeline.PauseMarker), []byte("paused\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			},
			clear: func(t *testing.T, f *depResumeFixture) {
				if err := os.Remove(filepath.Join(f.cfg.RunsDir(), "run-child", pipeline.PauseMarker)); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "needs_input",
			setup: func(t *testing.T, f *depResumeFixture) {
				run, err := pipeline.LoadRun(f.cfg, "run-child")
				if err != nil {
					t.Fatal(err)
				}
				run.Status = "needs_input"
				if err := pipeline.SaveRun(f.cfg, run); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "terminal_succeeded",
			setup: func(t *testing.T, f *depResumeFixture) {
				setRunStatus(t, f.cfg, "run-child", "succeeded")
			},
		},
		{
			name: "terminal_failed",
			setup: func(t *testing.T, f *depResumeFixture) {
				setRunStatus(t, f.cfg, "run-child", "failed")
			},
		},
		{
			name: "terminal_canceled",
			setup: func(t *testing.T, f *depResumeFixture) {
				setRunStatus(t, f.cfg, "run-child", "canceled")
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newDepResumeFixture(t, "done")
			f.writeTask(t, "dep", nil, nil, "done")
			f.writeTask(t, "child", []string{"dep"}, nil, "")
			f.saveRun(t, "run-child", "child", "paused", "implement")
			f.putPausedRecord(t, "child", "run-child", []string{"dep"}, []string{"dep"})
			if err := f.store.Put(state.TaskRecord{Source: "folder", ID: "dep", Status: "succeeded"}); err != nil {
				t.Fatal(err)
			}
			tc.setup(t, f)
			enqueued, err := EnqueueDependencyResumeRecoveries(ctx, f.cfg, f.store, f.ops)
			if err != nil || enqueued != 0 {
				t.Fatalf("com gate: enqueued=%d err=%v", enqueued, err)
			}
			if ops, _ := f.ops.List(0); len(ops) != 0 {
				t.Fatalf("ops = %+v", ops)
			}
			if events := depResumeEvents(t, f.cfg, "run-child"); countEventsNamed(events, runner.ResumeUnblockedEvent) != 0 {
				t.Fatalf("evento indevido: %+v", events)
			}
			record, _ := f.store.Get("folder", "child")
			if len(record.BlockedBy) != 1 || record.BlockedBy[0] != "dep" {
				t.Fatalf("blocked_by não preservado: %+v", record)
			}
			if tc.clear != nil {
				tc.clear(t, f)
				enqueued, err = EnqueueDependencyResumeRecoveries(ctx, f.cfg, f.store, f.ops)
				if err != nil || enqueued != 1 {
					t.Fatalf("após limpar gate: enqueued=%d err=%v", enqueued, err)
				}
				record, _ := f.store.Get("folder", "child")
				if len(record.BlockedBy) != 0 {
					t.Fatalf("record não limpo após gate: %+v", record)
				}
			}
		})
	}
}

func setRunStatus(t *testing.T, cfg *config.Config, runID, status string) {
	t.Helper()
	run, err := pipeline.LoadRun(cfg, runID)
	if err != nil {
		t.Fatal(err)
	}
	run.Status = status
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
}

func TestEnqueueDependencyResumeRecoveriesKeepsPendingDependency(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name     string
		deps     []string
		files    []string
		records  []state.TaskRecord
		startaft string
	}{
		{
			name:    "pendente",
			deps:    []string{"dep"},
			files:   []string{"inbox:dep", "inbox:child"},
			records: []state.TaskRecord{{Source: "folder", ID: "dep", Status: "todo"}},
		},
		{
			name:    "duas dependencias pendentes",
			deps:    []string{"dep", "dep2"},
			files:   []string{"inbox:dep", "inbox:dep2", "inbox:child"},
			records: []state.TaskRecord{{Source: "folder", ID: "dep", Status: "todo"}, {Source: "folder", ID: "dep2", Status: "todo"}},
		},
		{
			name:  "dependencia ausente",
			deps:  []string{"missing"},
			files: []string{"inbox:child"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newDepResumeFixture(t, tc.startaft)
			for _, file := range tc.files {
				parts := strings.SplitN(file, ":", 2)
				location := parts[0]
				if location == "inbox" {
					location = ""
				}
				if parts[1] == "child" {
					continue
				}
				f.writeTask(t, parts[1], nil, nil, location)
			}
			f.writeTask(t, "child", tc.deps, nil, "")
			f.saveRun(t, "run-child", "child", "paused", "implement")
			f.putPausedRecord(t, "child", "run-child", tc.deps, tc.deps)
			for _, record := range tc.records {
				if err := f.store.Put(record); err != nil {
					t.Fatal(err)
				}
			}
			enqueued, err := EnqueueDependencyResumeRecoveries(ctx, f.cfg, f.store, f.ops)
			if err != nil || enqueued != 0 {
				t.Fatalf("enqueued=%d err=%v", enqueued, err)
			}
			if ops, _ := f.ops.List(0); len(ops) != 0 {
				t.Fatalf("ops = %+v", ops)
			}
			if events := depResumeEvents(t, f.cfg, "run-child"); len(events) != 0 {
				t.Fatalf("events = %+v", events)
			}
			record, _ := f.store.Get("folder", "child")
			if record.Status != "paused" || len(record.BlockedBy) != len(tc.deps) || record.BlockedReason == "" {
				t.Fatalf("record = %+v", record)
			}
			run, err := pipeline.LoadRun(f.cfg, "run-child")
			if err != nil || run.Status != "paused" {
				t.Fatalf("run = %+v err=%v", run, err)
			}
		})
	}
}

func TestEnqueueDependencyResumeRecoveriesStartAfterAndStack(t *testing.T) {
	ctx := context.Background()
	for _, mode := range []string{"pr_open", "pr_approved"} {
		t.Run(mode, func(t *testing.T) {
			statusFile := filepath.Join(t.TempDir(), "status.json")
			binDir := filepath.Join(t.TempDir(), "bin")
			if err := os.MkdirAll(binDir, 0o755); err != nil {
				t.Fatal(err)
			}
			script := fmt.Sprintf("#!/bin/sh\ncat %q\n", statusFile)
			if err := os.WriteFile(filepath.Join(binDir, "gh"), []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
			setStatus := func(raw string) {
				if err := os.WriteFile(statusFile, []byte(raw), 0o644); err != nil {
					t.Fatal(err)
				}
			}

			f := newDepResumeFixture(t, mode)
			f.writeTask(t, "A", nil, nil, "")
			f.writeTask(t, "child", []string{"A"}, nil, "")
			parentRun := &pipeline.RunState{
				ID:               "run-parent",
				Task:             source.Task{Source: "folder", ExternalID: "A", Title: "Tarefa A"},
				Source:           "folder",
				Ref:              source.Ref{Source: "folder", ID: "A"},
				Repo:             f.repo,
				Branch:           "aiw/head-a",
				PRURL:            "https://github.com/owner/repo/pull/A",
				Status:           "paused",
				Stage:            "deliver",
				CodebaseProvider: "github",
			}
			if err := pipeline.SaveRun(f.cfg, parentRun); err != nil {
				t.Fatal(err)
			}
			if err := f.store.Put(state.TaskRecord{Source: "folder", ID: "A", Status: "paused", RunID: "run-parent"}); err != nil {
				t.Fatal(err)
			}
			f.saveRun(t, "run-child", "child", "paused", "implement")
			f.putPausedRecord(t, "child", "run-child", []string{"A"}, []string{"A"})

			if mode == "pr_open" {
				setStatus(`{"state":"CLOSED","headRefName":"aiw/head-a","baseRefName":"main"}`)
			} else {
				setStatus(`{"state":"OPEN","headRefName":"aiw/head-a","baseRefName":"main","reviewDecision":"REVIEW_REQUIRED"}`)
			}
			if enqueued, err := EnqueueDependencyResumeRecoveries(ctx, f.cfg, f.store, f.ops); err != nil || enqueued != 0 {
				t.Fatalf("bloqueado: enqueued=%d err=%v", enqueued, err)
			}
			if ops, _ := f.ops.List(0); len(ops) != 0 {
				t.Fatalf("ops bloqueado = %+v", ops)
			}
			if events := depResumeEvents(t, f.cfg, "run-child"); countEventsNamed(events, runner.ResumeUnblockedEvent) != 0 {
				t.Fatalf("evento com bloqueio: %+v", events)
			}

			if mode == "pr_open" {
				setStatus(`{"state":"OPEN","headRefName":"aiw/head-a","baseRefName":"main"}`)
			} else {
				setStatus(`{"state":"OPEN","headRefName":"aiw/head-a","baseRefName":"main","reviewDecision":"APPROVED"}`)
			}
			if enqueued, err := EnqueueDependencyResumeRecoveries(ctx, f.cfg, f.store, f.ops); err != nil || enqueued != 1 {
				t.Fatalf("liberado: enqueued=%d err=%v", enqueued, err)
			}
			if ops, _ := f.ops.List(0); len(ops) != 1 || ops[0].Action != ActionResume || ops[0].RunID != "run-child" {
				t.Fatalf("ops liberado = %+v", ops)
			}
			if events := depResumeEvents(t, f.cfg, "run-child"); countEventsNamed(events, runner.ResumeUnblockedEvent) != 1 {
				t.Fatalf("evento ausente: %+v", events)
			}
		})
	}
}

func TestEnqueueDependencyResumeRecoveriesReevaluationBlockedOnExecution(t *testing.T) {
	ctx := context.Background()
	f := newDepResumeFixture(t, "done")
	f.writeTask(t, "dep", nil, nil, "done")
	f.writeTask(t, "child", []string{"dep"}, nil, "")
	f.saveRun(t, "run-child", "child", "paused", "implement")
	f.putPausedRecord(t, "child", "run-child", []string{"dep"}, []string{"dep"})
	if err := f.store.Put(state.TaskRecord{Source: "folder", ID: "dep", Status: "succeeded"}); err != nil {
		t.Fatal(err)
	}
	if enqueued, err := EnqueueDependencyResumeRecoveries(ctx, f.cfg, f.store, f.ops); err != nil || enqueued != 1 {
		t.Fatalf("enqueued=%d err=%v", enqueued, err)
	}
	if err := os.Remove(filepath.Join(f.tasksDir, "done", "dep.md")); err != nil {
		t.Fatal(err)
	}
	if err := f.store.Put(state.TaskRecord{Source: "folder", ID: "dep", Status: "todo"}); err != nil {
		t.Fatal(err)
	}
	executor := NewExecutor(f.cfg, f.store, f.ops, runner.New(f.cfg, f.store, nil), slog.New(slog.NewTextHandler(io.Discard, nil)), nil, nil)
	executor.tick(ctx)
	ops, err := f.ops.List(0)
	if err != nil || len(ops) != 1 {
		t.Fatalf("ops = %+v err=%v", ops, err)
	}
	if ops[0].Status != StatusSucceeded || ops[0].Result["status"] != "blocked" || ops[0].Result["blocked"] != true {
		t.Fatalf("op = %+v result=%+v", ops[0], ops[0].Result)
	}
	blockedBy, _ := ops[0].Result["blocked_by"].([]any)
	if len(blockedBy) == 0 {
		t.Fatalf("blocked_by vazio: %+v", ops[0].Result)
	}
	run, err := pipeline.LoadRun(f.cfg, "run-child")
	if err != nil || run.Status != "paused" {
		t.Fatalf("run = %+v err=%v", run, err)
	}
	record, _ := f.store.Get("folder", "child")
	if record.Status != "paused" || len(record.BlockedBy) == 0 || record.BlockedReason == "" {
		t.Fatalf("record = %+v", record)
	}
	events := depResumeEvents(t, f.cfg, "run-child")
	if countEventsNamed(events, "resume.blocked") != 1 {
		t.Fatalf("events = %+v", events)
	}
}

func TestEnqueueDependencyResumeRecoveriesSkipsRunWithoutPreviousBlockedBy(t *testing.T) {
	ctx := context.Background()
	f := newDepResumeFixture(t, "done")
	f.writeTask(t, "dep", nil, nil, "done")
	f.writeTask(t, "child", []string{"dep"}, nil, "")
	f.saveRun(t, "run-child", "child", "paused", "implement")
	if err := f.store.Put(state.TaskRecord{Source: "folder", ID: "dep", Status: "succeeded"}); err != nil {
		t.Fatal(err)
	}
	if err := f.store.Put(state.TaskRecord{
		Source: "folder", ID: "child", Status: "paused", RunID: "run-child", DependsOn: []string{"dep"},
	}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if enqueued, err := EnqueueDependencyResumeRecoveries(ctx, f.cfg, f.store, f.ops); err != nil || enqueued != 0 {
			t.Fatalf("sweep %d: enqueued=%d err=%v", i, enqueued, err)
		}
	}
	if ops, _ := f.ops.List(0); len(ops) != 0 {
		t.Fatalf("ops = %+v", ops)
	}
	if events := depResumeEvents(t, f.cfg, "run-child"); len(events) != 0 {
		t.Fatalf("events = %+v", events)
	}
	run, _ := pipeline.LoadRun(f.cfg, "run-child")
	if run.Status != "paused" {
		t.Fatalf("run = %+v", run)
	}
}

func TestEnqueueDependencyResumeRecoveriesFailClosed(t *testing.T) {
	ctx := context.Background()
	f := newDepResumeFixture(t, "done")
	f.writeTask(t, "dep", nil, nil, "done")
	// Task child ausente na fonte, mas record e run têm fallback de dependência.
	f.saveRun(t, "run-child", "child", "paused", "implement")
	f.putPausedRecord(t, "child", "run-child", []string{"dep"}, []string{"dep"})
	if err := f.store.Put(state.TaskRecord{Source: "folder", ID: "dep", Status: "succeeded"}); err != nil {
		t.Fatal(err)
	}
	enqueued, err := EnqueueDependencyResumeRecoveries(ctx, f.cfg, f.store, f.ops)
	if err != nil || enqueued != 0 {
		t.Fatalf("enqueued=%d err=%v", enqueued, err)
	}
	if ops, _ := f.ops.List(0); len(ops) != 0 {
		t.Fatalf("ops = %+v", ops)
	}
	events := depResumeEvents(t, f.cfg, "run-child")
	if countEventsNamed(events, runner.ResumeUnblockedEvent) != 0 {
		t.Fatalf("eventos = %+v", events)
	}
	run, _ := pipeline.LoadRun(f.cfg, "run-child")
	if run.Status != "paused" {
		t.Fatalf("run = %+v", run)
	}
	gate := runner.EvaluateDependencies(ctx, f.cfg, f.store, run)
	if !gate.Blocked || !strings.Contains(gate.Reason, "falha ao ler dependências atuais") {
		t.Fatalf("gate = %+v", gate)
	}
	record, _ := f.store.Get("folder", "child")
	if len(record.BlockedBy) != 1 || record.BlockedBy[0] != "dep" || record.BlockedReason == "" {
		t.Fatalf("record = %+v", record)
	}
}

func TestPreservePausedDependencyBlocked(t *testing.T) {
	cfg := &config.Config{Root: t.TempDir()}
	if err := pipeline.SaveRun(cfg, &pipeline.RunState{ID: "run-paused", Status: "paused"}); err != nil {
		t.Fatal(err)
	}
	if err := pipeline.SaveRun(cfg, &pipeline.RunState{ID: "run-needs", Status: "needs_input"}); err != nil {
		t.Fatal(err)
	}
	for _, status := range []string{"succeeded", "failed", "canceled"} {
		if err := pipeline.SaveRun(cfg, &pipeline.RunState{ID: "run-" + status, Status: status}); err != nil {
			t.Fatal(err)
		}
	}
	base := state.TaskRecord{Source: "folder", ID: "child", Status: "paused", RunID: "run-paused", BlockedBy: []string{"dep"}}
	if !PreservePausedDependencyBlocked(cfg, base) {
		t.Fatal("run paused deveria preservar")
	}
	for _, id := range []string{"run-needs", "run-succeeded", "run-failed", "run-canceled", "inexistente"} {
		record := base
		record.RunID = id
		if PreservePausedDependencyBlocked(cfg, record) {
			t.Fatalf("run %s não deveria preservar", id)
		}
	}
	record := base
	record.Status = "running"
	if PreservePausedDependencyBlocked(cfg, record) {
		t.Fatal("record não paused não deveria preservar")
	}
	if PreservePausedDependencyBlocked(nil, base) {
		t.Fatal("cfg nil não deveria preservar")
	}
}

func TestEnqueueDependencyResumeRecoveriesResumesExistingRun(t *testing.T) {
	ctx := context.Background()
	f := newControlDeliveryFixture(t, pipeline.DeliveryModeLocal, "auto")
	fixtureTask := `---
id: 001
title: Tarefa de controle
repo: ./demo
depends_on:
  - "dep"
labels: [aiw]
acceptance:
  - O pipeline executa de ponta a ponta.
---
Implemente algo simples para validar o pipeline.
`
	writeControlFile(t, filepath.Join(f.root, "tasks", "001.md"), fixtureTask)
	run := f.seedResumeRun(t, "run-child", pipeline.DeliveryModeLocal)
	run.Stage = "implement"
	run.Stages = []pipeline.StageState{
		{Name: "intake", Status: "done"},
		{Name: "requirements", Status: "done"},
		{Name: "architect", Status: "done"},
		{Name: "implement", Status: "pending"},
		{Name: "test", Status: "pending"},
		{Name: "review", Status: "pending"},
		{Name: "deliver", Status: "pending"},
	}
	if err := pipeline.SaveRun(f.cfg, run); err != nil {
		t.Fatal(err)
	}
	changePath := filepath.Join(run.Worktree, "AIW_FAKE_CHANGE.md")
	if _, err := os.Stat(changePath); err == nil {
		t.Fatal("mudança do engine fake não deveria existir antes do resume")
	}
	if err := f.store.Put(state.TaskRecord{Source: "folder", ID: "dep", Status: "succeeded"}); err != nil {
		t.Fatal(err)
	}
	if err := f.store.Put(state.TaskRecord{
		Key: "folder:001", Source: "folder", ID: "001", Title: "Tarefa de controle",
		Status: "paused", RunID: run.ID, DependsOn: []string{"dep"},
		BlockedBy: []string{"dep"}, BlockedReason: "pendente",
	}); err != nil {
		t.Fatal(err)
	}
	enqueued, err := EnqueueDependencyResumeRecoveries(ctx, f.cfg, f.store, f.ops)
	if err != nil || enqueued != 1 {
		t.Fatalf("enqueued=%d err=%v", enqueued, err)
	}
	f.executor.tick(ctx)
	ops, err := f.ops.List(0)
	if err != nil || len(ops) != 1 {
		t.Fatalf("ops = %+v err=%v", ops, err)
	}
	if ops[0].Status != StatusSucceeded || ops[0].Action != ActionResume || ops[0].RunID != "run-child" {
		t.Fatalf("op = %+v", ops[0])
	}
	if ops[0].Result["run_id"] != "run-child" {
		t.Fatalf("result = %+v", ops[0].Result)
	}
	loaded, err := pipeline.LoadRun(f.cfg, "run-child")
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Status != "succeeded" || loaded.ID != "run-child" {
		t.Fatalf("run = %+v", loaded)
	}
	if _, err := os.Stat(changePath); err != nil {
		t.Fatalf("engine fake não executou o estágio implement: %v", err)
	}
	entries, err := os.ReadDir(f.cfg.RunsDir())
	if err != nil || len(entries) != 1 {
		t.Fatalf("runs = %+v err=%v", entries, err)
	}
	record, _ := f.store.Get("folder", "001")
	if record.Status == "paused" && len(record.BlockedBy) > 0 {
		t.Fatalf("record regrediu: %+v", record)
	}
}
