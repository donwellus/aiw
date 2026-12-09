package daemonstop

import (
	"strings"
	"sync"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/pipeline"
)

const defaultObserveInterval = time.Second

type EventKind string

const (
	EventSnapshot   EventKind = "snapshot"
	EventTransition EventKind = "transition"
	EventHeartbeat  EventKind = "heartbeat"
)

// Event é emitido para Options.OnEvent. Com Kind == EventTransition,
// Transition aponta para a transição observada. Com Kind == EventHeartbeat,
// Elapsed é o tempo decorrido desde o início de Stop.
type Event struct {
	Kind        EventKind
	PID         int
	Forced      bool
	Timeout     time.Duration
	ActiveRuns  []ActiveRun
	QueuedTasks []QueuedTask
	Transition  *StageTransition
	Elapsed     time.Duration
	At          time.Time
}

type stageObserver struct {
	cfg       *config.Config
	options   Options
	result    *Result
	pid       int
	started   time.Time
	runs      []ActiveRun
	lastStage map[string]string
	taskByRun map[string]string
}

func newStageObserver(cfg *config.Config, options Options, result *Result, pid int, started time.Time) *stageObserver {
	observer := &stageObserver{
		cfg:       cfg,
		options:   options,
		result:    result,
		pid:       pid,
		started:   started,
		runs:      append([]ActiveRun{}, result.ActiveRuns...),
		lastStage: make(map[string]string, len(result.ActiveRuns)),
		taskByRun: make(map[string]string, len(result.ActiveRuns)),
	}
	for _, run := range observer.runs {
		observer.lastStage[run.RunID] = run.Stage
		observer.taskByRun[run.RunID] = run.TaskID
	}
	return observer
}

// poll relê run.json das runs do snapshot e acumula transições de estágio.
// Erros e estágios vazios são ignorados.
func (o *stageObserver) poll() {
	for i := range o.runs {
		run := o.runs[i]
		loaded, err := pipeline.LoadRun(o.cfg, run.RunID)
		if err != nil {
			continue
		}
		stage := strings.TrimSpace(loaded.Stage)
		if stage == "" {
			continue
		}
		previous := o.lastStage[run.RunID]
		if previous == "" {
			o.lastStage[run.RunID] = stage
			continue
		}
		if previous == stage {
			continue
		}
		taskID := o.taskByRun[run.RunID]
		if taskID == "" {
			taskID = loaded.Task.ExternalID
		}
		transition := StageTransition{
			RunID:  run.RunID,
			TaskID: taskID,
			From:   previous,
			To:     stage,
			At:     time.Now(),
		}
		o.result.Transitions = append(o.result.Transitions, transition)
		o.lastStage[run.RunID] = stage
		emitEvent(o.options, Event{
			Kind:       EventTransition,
			PID:        o.pid,
			Transition: &transition,
			At:         transition.At,
		})
	}
}

func (o *stageObserver) heartbeat() {
	emitEvent(o.options, Event{
		Kind:    EventHeartbeat,
		PID:     o.pid,
		Elapsed: time.Since(o.started),
		At:      time.Now(),
	})
}

// emitEvent chama o callback de forma síncrona. O callback deve ser rápido.
func emitEvent(options Options, event Event) {
	if options.OnEvent == nil {
		return
	}
	options.OnEvent(event)
}

// startObservation inicia a goroutine de observação e devolve uma função
// idempotente que a encerra e aguarda o join. A observação continua ativa sem
// OnEvent para acumular Result.Transitions.
func startObservation(cfg *config.Config, options Options, result *Result, pid int, started time.Time) func() {
	if result == nil {
		return func() {}
	}
	interval := options.ObserveInterval
	if interval <= 0 {
		interval = defaultObserveInterval
	}
	observer := newStageObserver(cfg, options, result, pid, started)
	hasRuns := len(observer.runs) > 0
	hasHeartbeat := options.HeartbeatInterval > 0
	if !hasRuns && !hasHeartbeat {
		return func() {}
	}

	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		var observeC <-chan time.Time
		if hasRuns {
			ticker := time.NewTicker(interval)
			defer ticker.Stop()
			observeC = ticker.C
		}
		var heartbeatC <-chan time.Time
		if hasHeartbeat {
			ticker := time.NewTicker(options.HeartbeatInterval)
			defer ticker.Stop()
			heartbeatC = ticker.C
		}
		for {
			select {
			case <-stop:
				return
			case <-observeC:
				observer.poll()
			case <-heartbeatC:
				observer.heartbeat()
			}
		}
	}()

	var once sync.Once
	return func() {
		once.Do(func() {
			close(stop)
			<-done
		})
	}
}
