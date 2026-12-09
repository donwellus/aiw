package daemonstop

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/pipeline"
	"github.com/donwellus/aiw/internal/source"
	"github.com/donwellus/aiw/internal/state"
)

func putRecord(t *testing.T, cfg *config.Config, record state.TaskRecord) {
	t.Helper()
	store, err := state.Open(cfg.StateDir())
	if err != nil {
		t.Fatal(err)
	}
	if record.Source == "" {
		record.Source = "folder"
	}
	if err := store.Put(record); err != nil {
		t.Fatal(err)
	}
}

func saveTestRun(t *testing.T, cfg *config.Config, run *pipeline.RunState) {
	t.Helper()
	if run.Source == "" {
		run.Source = "folder"
	}
	if run.Repo == "" {
		run.Repo = cfg.Root
	}
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
}

func TestCollectSnapshotEmpty(t *testing.T) {
	cfg := testConfig(t)
	runs, queued := collectSnapshot(cfg, time.Now())
	if runs == nil || queued == nil {
		t.Fatal("arrays não podem ser nil")
	}
	if len(runs) != 0 || len(queued) != 0 {
		t.Fatalf("runs=%v queued=%v", runs, queued)
	}
	data, err := json.Marshal(newResult())
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"active_runs":[]`, `"queued_tasks":[]`, `"transitions":[]`} {
		if !strings.Contains(string(data), want) {
			t.Fatalf("JSON sem %s: %s", want, data)
		}
	}
}

func TestCollectSnapshotActiveRuns(t *testing.T) {
	now := time.Now()

	t.Run("uma run", func(t *testing.T) {
		cfg := testConfig(t)
		start := now.Add(-2 * time.Minute)
		putRecord(t, cfg, state.TaskRecord{ID: "task-a", Title: "Tarefa A", Status: "running", RunID: "run-a"})
		saveTestRun(t, cfg, &pipeline.RunState{
			ID:        "run-a",
			Task:      source.Task{ExternalID: "task-a", Title: "Tarefa A"},
			Status:    "running",
			Stage:     "implement",
			Stages:    []pipeline.StageState{{Name: "implement", StartedAt: start}},
			Gates:     map[string]string{"spec": "approved", "plan": "ESCALATED"},
			Delivery:  &pipeline.DeliveryState{Status: "pr_open"},
			CreatedAt: start,
		})

		runs, queued := collectSnapshot(cfg, now)
		if len(queued) != 0 {
			t.Fatalf("queued = %+v", queued)
		}
		if len(runs) != 1 {
			t.Fatalf("runs = %+v", runs)
		}
		run := runs[0]
		if run.RunID != "run-a" || run.TaskID != "task-a" || run.Title != "Tarefa A" {
			t.Fatalf("run = %+v", run)
		}
		if run.Stage != "implement" || run.Status != "running" {
			t.Fatalf("run = %+v", run)
		}
		if run.Gate != "plan" || run.Delivery != "pr_open" {
			t.Fatalf("gate/delivery = %+v", run)
		}
		if run.StageStartedAt == nil || !run.StageStartedAt.Equal(start) {
			t.Fatalf("stage_started_at = %v, quer %v", run.StageStartedAt, start)
		}
		if run.Elapsed != now.Sub(start) {
			t.Fatalf("elapsed = %s, quer %s", run.Elapsed, now.Sub(start))
		}
	})

	t.Run("duas runs", func(t *testing.T) {
		cfg := testConfig(t)
		startA := now.Add(-time.Minute)
		startB := now.Add(-30 * time.Second)
		putRecord(t, cfg, state.TaskRecord{ID: "task-a", Title: "Tarefa A", Status: "running", RunID: "run-a"})
		putRecord(t, cfg, state.TaskRecord{ID: "task-b", Title: "Tarefa B", Status: "running", RunID: "run-b"})
		saveTestRun(t, cfg, &pipeline.RunState{
			ID: "run-a", Task: source.Task{ExternalID: "task-a", Title: "Tarefa A"},
			Status: "running", Stage: "review",
			Stages: []pipeline.StageState{{Name: "review", StartedAt: startA}},
			Gates:  map[string]string{"spec": "ESCALATED"}, CreatedAt: startA,
		})
		saveTestRun(t, cfg, &pipeline.RunState{
			ID: "run-b", Task: source.Task{ExternalID: "task-b", Title: "Tarefa B"},
			Status: "running", Stage: "test",
			Stages: []pipeline.StageState{{Name: "test", StartedAt: startB}},
			Gates:  map[string]string{}, CreatedAt: startB,
		})

		runs, _ := collectSnapshot(cfg, now)
		if len(runs) != 2 {
			t.Fatalf("runs = %+v", runs)
		}
		if runs[0].RunID != "run-a" || runs[1].RunID != "run-b" {
			t.Fatalf("ordem inesperada: %+v", runs)
		}
		if runs[0].Gate != "spec" || runs[0].Delivery != "" {
			t.Fatalf("run-a = %+v", runs[0])
		}
		if runs[1].Gate != "" || runs[1].Stage != "test" {
			t.Fatalf("run-b = %+v", runs[1])
		}
	})
}

func TestCollectSnapshotQueueAndFilters(t *testing.T) {
	cfg := testConfig(t)
	// Regra da spec §2 passo 3: o filtro de ActiveRuns considera somente
	// RunID vazio e status terminal. Queued com RunID entra em ActiveRuns;
	// queued sem RunID entra em QueuedTasks.
	putRecord(t, cfg, state.TaskRecord{ID: "task-canceled", Status: "canceled", RunID: "run-canceled"})
	putRecord(t, cfg, state.TaskRecord{ID: "task-failed", Status: "failed", RunID: "run-failed"})
	putRecord(t, cfg, state.TaskRecord{ID: "task-no-run", Status: "running"})
	putRecord(t, cfg, state.TaskRecord{ID: "task-paused", Title: "Pausada", Status: "paused", RunID: "run-paused"})
	putRecord(t, cfg, state.TaskRecord{ID: "task-queued-no-run", Title: "Na fila", Status: "queued"})
	putRecord(t, cfg, state.TaskRecord{ID: "task-queued-run", Title: "Queued com run", Status: "queued", RunID: "run-queued"})
	putRecord(t, cfg, state.TaskRecord{ID: "task-succeeded", Status: "succeeded", RunID: "run-succeeded"})

	runs, queued := collectSnapshot(cfg, time.Now())
	if len(runs) != 2 {
		t.Fatalf("active_runs = %+v", runs)
	}
	if runs[0].RunID != "run-paused" || runs[0].Status != "paused" {
		t.Fatalf("active_runs[0] = %+v", runs[0])
	}
	if runs[1].RunID != "run-queued" || runs[1].Status != "queued" {
		t.Fatalf("active_runs[1] = %+v", runs[1])
	}
	if len(queued) != 1 {
		t.Fatalf("queued_tasks = %+v", queued)
	}
	want := QueuedTask{TaskID: "task-queued-no-run", Title: "Na fila", Source: "folder", Status: "queued"}
	if queued[0] != want {
		t.Fatalf("queued[0] = %+v, quer %+v", queued[0], want)
	}
}

func TestCollectSnapshotDedupe(t *testing.T) {
	cfg := testConfig(t)
	tasksDir := filepath.Join(cfg.StateDir(), "tasks")
	if err := os.MkdirAll(tasksDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeRecord := func(name string, record map[string]any) {
		t.Helper()
		data, err := json.Marshal(record)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(tasksDir, name), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeRecord("a.json", map[string]any{
		"source": "folder", "id": "task-a", "title": "Antiga", "status": "running",
		"run_id": "run-shared", "updated_at": "2026-01-01T00:00:00Z",
	})
	writeRecord("b.json", map[string]any{
		"source": "folder", "id": "task-b", "title": "Mais recente", "status": "running",
		"run_id": "run-shared", "updated_at": "2026-01-02T00:00:00Z",
	})
	writeRecord("c.json", map[string]any{
		"source": "folder", "id": "task-tie-a", "status": "running",
		"run_id": "run-tie", "updated_at": "2026-01-03T00:00:00Z",
	})
	writeRecord("d.json", map[string]any{
		"source": "folder", "id": "task-tie-b", "status": "running",
		"run_id": "run-tie", "updated_at": "2026-01-03T00:00:00Z",
	})

	runs, _ := collectSnapshot(cfg, time.Now())
	if len(runs) != 2 {
		t.Fatalf("active_runs = %+v", runs)
	}
	if runs[0].RunID != "run-shared" || runs[0].TaskID != "task-b" || runs[0].Title != "Mais recente" {
		t.Fatalf("dedupe shared = %+v", runs[0])
	}
	// Empate de UpdatedAt mantém o primeiro registro do store.
	if runs[1].RunID != "run-tie" || runs[1].TaskID != "task-tie-a" {
		t.Fatalf("dedupe tie = %+v", runs[1])
	}
}

func TestCollectSnapshotTolerantRunJSON(t *testing.T) {
	cfg := testConfig(t)
	for _, id := range []string{"run-missing", "run-invalid", "run-noid"} {
		putRecord(t, cfg, state.TaskRecord{ID: "task-" + id, Status: "running", RunID: id})
	}
	invalidDir := filepath.Join(cfg.RunsDir(), "run-invalid")
	if err := os.MkdirAll(invalidDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(invalidDir, "run.json"), []byte("{not-json"), 0o644); err != nil {
		t.Fatal(err)
	}
	noidDir := filepath.Join(cfg.RunsDir(), "run-noid")
	if err := os.MkdirAll(noidDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(noidDir, "run.json"), []byte(`{"id":""}`), 0o644); err != nil {
		t.Fatal(err)
	}

	runs, queued := collectSnapshot(cfg, time.Now())
	if len(queued) != 0 {
		t.Fatalf("queued = %+v", queued)
	}
	if len(runs) != 3 {
		t.Fatalf("runs = %+v", runs)
	}
	for _, run := range runs {
		if run.Stage != "" || run.Gate != "" || run.Delivery != "" {
			t.Fatalf("run deveria ter apenas dados do store: %+v", run)
		}
		if run.StageStartedAt != nil || run.Elapsed != 0 {
			t.Fatalf("run sem run.json não deveria ter elapsed: %+v", run)
		}
	}
}

func TestCollectSnapshotElapsedFallback(t *testing.T) {
	now := time.Now()
	cfg := testConfig(t)
	stageStart := now.Add(-90 * time.Second)
	createdAt := now.Add(-3 * time.Minute)
	putRecord(t, cfg, state.TaskRecord{ID: "task-stage", Status: "running", RunID: "run-stage"})
	putRecord(t, cfg, state.TaskRecord{ID: "task-created", Status: "running", RunID: "run-created"})
	putRecord(t, cfg, state.TaskRecord{ID: "task-none", Status: "running", RunID: "run-none"})
	saveTestRun(t, cfg, &pipeline.RunState{
		ID: "run-stage", Status: "running", Stage: "implement",
		Stages: []pipeline.StageState{{Name: "implement", StartedAt: stageStart}}, CreatedAt: createdAt,
	})
	saveTestRun(t, cfg, &pipeline.RunState{
		ID: "run-created", Status: "running", Stage: "implement",
		Stages: []pipeline.StageState{{Name: "implement"}}, CreatedAt: createdAt,
	})
	saveTestRun(t, cfg, &pipeline.RunState{
		ID: "run-none", Status: "running", Stage: "implement",
		Stages: []pipeline.StageState{{Name: "implement"}},
	})

	runs, _ := collectSnapshot(cfg, now)
	if len(runs) != 3 {
		t.Fatalf("runs = %+v", runs)
	}
	// Ordem do store: task-created, task-none, task-stage.
	if runs[0].RunID != "run-created" || runs[0].StageStartedAt == nil || !runs[0].StageStartedAt.Equal(createdAt) {
		t.Fatalf("run-created = %+v", runs[0])
	}
	if runs[0].Elapsed != now.Sub(createdAt) {
		t.Fatalf("run-created elapsed = %s", runs[0].Elapsed)
	}
	if runs[1].RunID != "run-none" || runs[1].StageStartedAt != nil || runs[1].Elapsed != 0 {
		t.Fatalf("run-none = %+v", runs[1])
	}
	if runs[2].RunID != "run-stage" || runs[2].StageStartedAt == nil || !runs[2].StageStartedAt.Equal(stageStart) {
		t.Fatalf("run-stage = %+v", runs[2])
	}
	if runs[2].Elapsed != now.Sub(stageStart) {
		t.Fatalf("run-stage elapsed = %s", runs[2].Elapsed)
	}
}

func TestCollectSnapshotNilConfig(t *testing.T) {
	runs, queued := collectSnapshot(nil, time.Now())
	if runs == nil || queued == nil {
		t.Fatal("arrays não podem ser nil")
	}
	if len(runs) != 0 || len(queued) != 0 {
		t.Fatalf("runs=%v queued=%v", runs, queued)
	}
}
