package daemonstop

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/draining"
	"github.com/donwellus/aiw/internal/pipeline"
	"github.com/donwellus/aiw/internal/source"
	"github.com/donwellus/aiw/internal/state"
)

func activeRunFixture(t *testing.T, cfg *config.Config, runID, taskID, stage string) {
	t.Helper()
	putRecord(t, cfg, state.TaskRecord{ID: taskID, Title: "Tarefa " + taskID, Status: "running", RunID: runID})
	saveTestRun(t, cfg, &pipeline.RunState{
		ID:        runID,
		Task:      source.Task{ExternalID: taskID, Title: "Tarefa " + taskID},
		Status:    "running",
		Stage:     stage,
		Stages:    []pipeline.StageState{{Name: stage, StartedAt: time.Now()}},
		CreatedAt: time.Now(),
	})
}

func TestStageObserverPollRecordsTransition(t *testing.T) {
	cfg := testConfig(t)
	activeRunFixture(t, cfg, "run-a", "task-a", "intake")
	result := newResult()
	result.ActiveRuns = []ActiveRun{{RunID: "run-a", TaskID: "task-a", Stage: "intake"}}
	var events []Event
	observer := newStageObserver(cfg, Options{OnEvent: func(event Event) {
		events = append(events, event)
	}}, result, 42, time.Now())

	observer.poll()
	if len(result.Transitions) != 0 {
		t.Fatalf("primeiro poll não deveria gerar transição: %+v", result.Transitions)
	}

	run, err := pipeline.LoadRun(cfg, "run-a")
	if err != nil {
		t.Fatal(err)
	}
	run.Stage = "requirements"
	run.Stages = append(run.Stages, pipeline.StageState{Name: "requirements", StartedAt: time.Now()})
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}

	observer.poll()
	if len(result.Transitions) != 1 {
		t.Fatalf("transitions = %+v", result.Transitions)
	}
	transition := result.Transitions[0]
	if transition.RunID != "run-a" || transition.TaskID != "task-a" || transition.From != "intake" || transition.To != "requirements" {
		t.Fatalf("transition = %+v", transition)
	}
	if len(events) != 1 || events[0].Kind != EventTransition || events[0].Transition == nil || events[0].Transition.To != "requirements" {
		t.Fatalf("events = %+v", events)
	}

	observer.poll()
	if len(result.Transitions) != 1 {
		t.Fatalf("poll sem mudança não deveria duplicar: %+v", result.Transitions)
	}
}

func TestStageObserverIgnoresEmptyAndInvalid(t *testing.T) {
	cfg := testConfig(t)
	activeRunFixture(t, cfg, "run-a", "task-a", "intake")
	result := newResult()
	result.ActiveRuns = []ActiveRun{{RunID: "run-a", TaskID: "task-a", Stage: "intake"}}
	observer := newStageObserver(cfg, Options{}, result, 42, time.Now())

	run, err := pipeline.LoadRun(cfg, "run-a")
	if err != nil {
		t.Fatal(err)
	}
	run.Stage = ""
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	observer.poll()

	path := filepath.Join(cfg.RunsDir(), "run-a", "run.json")
	if err := os.WriteFile(path, []byte("{invalid"), 0o644); err != nil {
		t.Fatal(err)
	}
	observer.poll()

	if len(result.Transitions) != 0 {
		t.Fatalf("transitions = %+v", result.Transitions)
	}
}

func TestStageObserverUnknownPreviousStage(t *testing.T) {
	cfg := testConfig(t)
	activeRunFixture(t, cfg, "run-a", "task-a", "requirements")
	result := newResult()
	result.ActiveRuns = []ActiveRun{{RunID: "run-a", TaskID: "task-a"}}
	observer := newStageObserver(cfg, Options{}, result, 42, time.Now())

	observer.poll()
	if len(result.Transitions) != 0 {
		t.Fatalf("estágio desconhecido não deveria gerar transição: %+v", result.Transitions)
	}

	run, err := pipeline.LoadRun(cfg, "run-a")
	if err != nil {
		t.Fatal(err)
	}
	run.Stage = "test"
	run.Stages = append(run.Stages, pipeline.StageState{Name: "test", StartedAt: time.Now()})
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	observer.poll()
	if len(result.Transitions) != 1 {
		t.Fatalf("transitions = %+v", result.Transitions)
	}
	if result.Transitions[0].From != "requirements" || result.Transitions[0].To != "test" {
		t.Fatalf("transition = %+v", result.Transitions[0])
	}
}

func TestStartObservationHeartbeat(t *testing.T) {
	result := newResult()
	events := make(chan Event, 32)
	stop := startObservation(testConfig(t), Options{
		HeartbeatInterval: 10 * time.Millisecond,
		OnEvent: func(event Event) {
			events <- event
		},
	}, result, 42, time.Now())
	defer stop()

	deadline := time.After(2 * time.Second)
	for {
		select {
		case event := <-events:
			if event.Kind != EventHeartbeat {
				continue
			}
			if event.PID != 42 {
				t.Fatalf("pid = %d", event.PID)
			}
			if event.Elapsed <= 0 || event.At.IsZero() {
				t.Fatalf("heartbeat = %+v", event)
			}
			return
		case <-deadline:
			t.Fatal("heartbeat não emitido")
		}
	}
}

func TestStopSnapshotWithoutDaemon(t *testing.T) {
	cfg := testConfig(t)
	activeRunFixture(t, cfg, "run-a", "task-a", "intake")

	result, err := Stop(context.Background(), cfg, Options{Timeout: 100 * time.Millisecond})
	if err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if result.ActiveRuns == nil || result.QueuedTasks == nil || result.Transitions == nil {
		t.Fatalf("arrays não podem ser nil: %+v", result)
	}
	if len(result.ActiveRuns) != 0 || len(result.QueuedTasks) != 0 || len(result.Transitions) != 0 {
		t.Fatalf("sem daemon vivo não deveria coletar snapshot: %+v", result)
	}
}

func TestStopTransitionDuringDrain(t *testing.T) {
	cfg := testConfig(t)
	drainPath := draining.Path(cfg.DataDir())
	marker := filepath.Join(t.TempDir(), "done")
	proc := startProcess(t, "sh", "-c", `while [ ! -f "$1" ]; do sleep 0.02; done; while [ ! -f "$2" ]; do sleep 0.02; done`, "sh", drainPath, marker)
	writeInfo(t, cfg, proc.Process.Pid)
	activeRunFixture(t, cfg, "run-a", "task-a", "intake")

	transitionErr := make(chan error, 1)
	go func() {
		deadline := time.Now().Add(3 * time.Second)
		for !draining.Active(cfg.DataDir()) {
			if time.Now().After(deadline) {
				transitionErr <- errors.New("drain não iniciou")
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		run, err := pipeline.LoadRun(cfg, "run-a")
		if err != nil {
			transitionErr <- err
			return
		}
		run.Stage = "requirements"
		run.Stages = append(run.Stages, pipeline.StageState{Name: "requirements", StartedAt: time.Now()})
		if err := pipeline.SaveRun(cfg, run); err != nil {
			transitionErr <- err
			return
		}
		time.Sleep(200 * time.Millisecond)
		transitionErr <- os.WriteFile(marker, []byte("ok"), 0o644)
	}()

	result, err := Stop(context.Background(), cfg, Options{Timeout: 5 * time.Second, ObserveInterval: 10 * time.Millisecond})
	if err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if err := <-transitionErr; err != nil {
		t.Fatalf("transição: %v", err)
	}
	if !result.Drained {
		t.Fatalf("result = %+v", result)
	}
	if len(result.Transitions) != 1 {
		t.Fatalf("transitions = %+v", result.Transitions)
	}
	transition := result.Transitions[0]
	if transition.RunID != "run-a" || transition.TaskID != "task-a" || transition.From != "intake" || transition.To != "requirements" {
		t.Fatalf("transition = %+v", transition)
	}
}

func TestStopForceEmitsSnapshotOnly(t *testing.T) {
	shortenGraces(t)
	cfg := testConfig(t)
	proc := startProcess(t, "sh", "-c", `trap "" TERM; while :; do sleep 0.1; done`)
	writeInfo(t, cfg, proc.Process.Pid)
	activeRunFixture(t, cfg, "run-a", "task-a", "intake")

	var mu sync.Mutex
	var events []Event
	result, err := Stop(context.Background(), cfg, Options{
		Force: true,
		OnEvent: func(event Event) {
			mu.Lock()
			events = append(events, event)
			mu.Unlock()
		},
	})
	if err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if !result.Forced || result.Drained {
		t.Fatalf("result = %+v", result)
	}
	if len(result.ActiveRuns) != 1 || result.ActiveRuns[0].RunID != "run-a" {
		t.Fatalf("active_runs = %+v", result.ActiveRuns)
	}
	if result.Transitions == nil || len(result.Transitions) != 0 {
		t.Fatalf("transitions = %+v", result.Transitions)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(events) != 1 {
		t.Fatalf("events = %+v", events)
	}
	if events[0].Kind != EventSnapshot || !events[0].Forced || len(events[0].ActiveRuns) != 1 {
		t.Fatalf("event = %+v", events[0])
	}
}

func TestStopNoEventsAfterReturn(t *testing.T) {
	cfg := testConfig(t)
	proc := startProcess(t, "sh", "-c", `while [ ! -f "$1" ]; do sleep 0.01; done; sleep 0.4`, "sh", draining.Path(cfg.DataDir()))
	writeInfo(t, cfg, proc.Process.Pid)

	var mu sync.Mutex
	count := 0
	result, err := Stop(context.Background(), cfg, Options{
		Timeout:           5 * time.Second,
		ObserveInterval:   10 * time.Millisecond,
		HeartbeatInterval: 10 * time.Millisecond,
		OnEvent: func(Event) {
			mu.Lock()
			count++
			mu.Unlock()
		},
	})
	if err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if !result.Drained {
		t.Fatalf("result = %+v", result)
	}
	mu.Lock()
	before := count
	mu.Unlock()
	if before == 0 {
		t.Fatal("nenhum evento emitido durante o drain")
	}
	time.Sleep(100 * time.Millisecond)
	mu.Lock()
	after := count
	mu.Unlock()
	if after != before {
		t.Fatalf("eventos após o retorno: antes=%d depois=%d", before, after)
	}
}

func TestStopTolerantRunJSON(t *testing.T) {
	cfg := testConfig(t)
	proc := startProcess(t, "sh", "-c", `while [ ! -f "$1" ]; do sleep 0.05; done`, "sh", draining.Path(cfg.DataDir()))
	writeInfo(t, cfg, proc.Process.Pid)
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

	result, err := Stop(context.Background(), cfg, Options{Timeout: 5 * time.Second})
	if err != nil {
		t.Fatalf("Stop não deveria falhar por run.json inválido: %v", err)
	}
	if !result.Drained {
		t.Fatalf("result = %+v", result)
	}
	if len(result.ActiveRuns) != 3 {
		t.Fatalf("active_runs = %+v", result.ActiveRuns)
	}
	for _, run := range result.ActiveRuns {
		if run.Stage != "" || run.Gate != "" || run.Delivery != "" || run.StageStartedAt != nil || run.Elapsed != 0 {
			t.Fatalf("run deveria conter apenas dados do store: %+v", run)
		}
	}
}
