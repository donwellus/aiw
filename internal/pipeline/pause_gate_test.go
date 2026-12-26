package pipeline

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/draining"
	"github.com/donwellus/aiw/internal/pause"
	"github.com/donwellus/aiw/internal/source"
	"github.com/donwellus/aiw/internal/telemetry"
)

var pauseKinds = []string{"global", "run", "drain", "drain-file"}

// pauseSwitch liga e desliga uma das fontes de pausa.
type pauseSwitch struct {
	t     *testing.T
	kind  string
	cfg   *config.Config
	runID string
	drain chan struct{}
	once  sync.Once
}

func newPauseSwitch(t *testing.T, kind string, cfg *config.Config, runID string) *pauseSwitch {
	t.Helper()
	return &pauseSwitch{t: t, kind: kind, cfg: cfg, runID: runID, drain: make(chan struct{})}
}

func (s *pauseSwitch) sources() PauseSources {
	sources := PauseSources{RunMarker: true, DrainFile: true, cancelMarker: true}
	if s.kind == "drain" {
		sources.Drain = s.drain
	}
	return sources
}

func (s *pauseSwitch) options() Options {
	options := Options{RunID: s.runID, DrainFile: true, DisableWriteBack: true}
	if s.kind == "drain" {
		options.Drain = s.drain
	}
	return options
}

func (s *pauseSwitch) on() {
	var err error
	switch s.kind {
	case "global":
		err = pause.Set(s.cfg.DataDir(), "teste")
	case "run":
		err = os.WriteFile(filepath.Join(s.cfg.RunsDir(), s.runID, PauseMarker), nil, 0o644)
	case "drain":
		s.once.Do(func() { close(s.drain) })
	case "drain-file":
		err = draining.Write(s.cfg.DataDir(), draining.State{PID: 1, Reason: "stop"})
	}
	if err != nil {
		s.t.Errorf("ligando pausa %s: %v", s.kind, err)
	}
}

func (s *pauseSwitch) off() {
	s.t.Helper()
	marker := filepath.Join(s.cfg.RunsDir(), s.runID, PauseMarker)
	if err := os.Remove(marker); err != nil && !errors.Is(err, os.ErrNotExist) {
		s.t.Fatal(err)
	}
	if err := errors.Join(pause.Clear(s.cfg.DataDir()), draining.Clear(s.cfg.DataDir())); err != nil {
		s.t.Fatal(err)
	}
	s.drain = make(chan struct{})
	s.once = sync.Once{}
}

// callProbe observa os spans do trace. O span de uma chamada de engine e o dos
// testes abrem logo antes da execução, então agir em "stage.x#n" equivale a
// agir durante a n-ésima execução de stage.x.
type callProbe struct {
	telemetry.Client
	mu    sync.Mutex
	calls map[string]int
	at    map[string]func()
}

func probeCalls(p *Pipeline) *callProbe {
	probe := &callProbe{Client: telemetry.NewRecorder(), calls: map[string]int{}, at: map[string]func(){}}
	p.Telemetry = probe
	return probe
}

func (c *callProbe) during(call string, action func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.at[call] = action
}

func (c *callProbe) count(name string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.calls[name]
}

func (c *callProbe) Start(ctx context.Context, info telemetry.TraceInfo) telemetry.Trace {
	return probedTrace{Trace: c.Client.Start(ctx, info), probe: c}
}

type probedTrace struct {
	telemetry.Trace
	probe *callProbe
}

func (t probedTrace) Span(name string, input any) telemetry.Span {
	t.probe.mu.Lock()
	t.probe.calls[name]++
	action := t.probe.at[fmt.Sprintf("%s#%d", name, t.probe.calls[name])]
	t.probe.mu.Unlock()
	if action != nil {
		action()
	}
	return t.Trace.Span(name, input)
}

func countEvents(t *testing.T, cfg *config.Config, runID, name string) int {
	t.Helper()
	return len(reviewEventsNamed(t, cfg, runID, name))
}

func waitForEvent(t *testing.T, cfg *config.Config, runID, name, stage string) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		data, _ := os.ReadFile(filepath.Join(cfg.RunsDir(), runID, "events.jsonl"))
		for _, line := range strings.Split(string(data), "\n") {
			if strings.Contains(line, `"`+name+`"`) && strings.Contains(line, `"`+stage+`"`) {
				return
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("evento %s de %s não apareceu", name, stage)
}

type gateFixture struct {
	p     *Pipeline
	run   *RunState
	probe *callProbe
	trace telemetry.Trace
}

func newGateFixture(t *testing.T, maxConcurrency int) *gateFixture {
	t.Helper()
	cfg := &config.Config{
		Root:     t.TempDir(),
		Engines:  map[string]config.EngineConfig{"fake": {Driver: "fake", MaxConcurrency: maxConcurrency}},
		Defaults: config.Defaults{Engine: "fake", Timeout: config.Duration(time.Minute)},
	}
	p := New(cfg)
	f := &gateFixture{p: p, probe: probeCalls(p), run: newGateRun(t, cfg, "run-gate")}
	f.trace = p.Telemetry.Start(context.Background(), telemetry.TraceInfo{ID: f.run.ID, Name: "test.gate"})
	return f
}

func newGateRun(t *testing.T, cfg *config.Config, id string) *RunState {
	t.Helper()
	run := newRunState(id, &source.Task{Source: "folder", Title: "t"}, source.Ref{Source: "folder", ID: "t"}, "folder", "repo")
	run.Worktree = t.TempDir()
	if err := SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	appendEvent(filepath.Join(cfg.RunsDir(), id), "run.start", nil)
	return run
}

func (f *gateFixture) call(ctx context.Context, budget float64) error {
	_, err := f.p.callEngineNamed(ctx, f.run, f.trace, "implement", "implement", "fake", "", "prompt", budget)
	return err
}

func (f *gateFixture) assertNoCall(t *testing.T) {
	t.Helper()
	if got := f.probe.count("stage.implement"); got != 0 {
		t.Errorf("engine chamada %d vez(es)", got)
	}
	if got := countEvents(t, f.p.Cfg, f.run.ID, "engine.call"); got != 0 {
		t.Errorf("engine.call = %d", got)
	}
}

func eachPauseKind(t *testing.T, test func(t *testing.T, kind string)) {
	t.Helper()
	for _, kind := range pauseKinds {
		t.Run(kind, func(t *testing.T) { test(t, kind) })
	}
}

func TestCallEnginePausedBeforeCall(t *testing.T) {
	t.Parallel()
	for _, limit := range []int{0, 1} {
		t.Run(fmt.Sprintf("max_concurrency %d", limit), func(t *testing.T) {
			eachPauseKind(t, func(t *testing.T, kind string) {
				f := newGateFixture(t, limit)
				sw := newPauseSwitch(t, kind, f.p.Cfg, f.run.ID)
				ctx := WithPauseSources(context.Background(), sw.sources())
				sw.on()
				if err := f.call(ctx, 0); !errors.Is(err, ErrPauseRequested) {
					t.Fatalf("err = %v; esperado ErrPauseRequested", err)
				}
				f.assertNoCall(t)
				sw.off()
				if err := f.call(WithPauseSources(context.Background(), sw.sources()), 0); err != nil {
					t.Fatalf("chamada sem pausa: %v", err)
				}
			})
		})
	}
}

func (f *gateFixture) holdSlot(t *testing.T) func() {
	t.Helper()
	release, err := f.p.Limiter.Acquire(context.Background(), "engine:fake", 1)
	if err != nil {
		t.Fatal(err)
	}
	return release
}

func (f *gateFixture) assertSlotFree(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	release, err := f.p.Limiter.Acquire(ctx, "engine:fake", 1)
	if err != nil {
		t.Fatalf("vaga retida: %v", err)
	}
	release()
}

// queueContext avisa quando Done é pedido, o que só acontece depois da primeira
// consulta à pausa, ao montar a espera por vaga.
type queueContext struct {
	context.Context
	once   sync.Once
	queued chan struct{}
}

func newQueueContext(sources PauseSources) *queueContext {
	return &queueContext{Context: WithPauseSources(context.Background(), sources), queued: make(chan struct{})}
}

func (c *queueContext) Done() <-chan struct{} {
	c.once.Do(func() { close(c.queued) })
	return c.Context.Done()
}

func TestCallEnginePauseWhileWaitingSlot(t *testing.T) {
	t.Parallel()
	eachPauseKind(t, func(t *testing.T, kind string) {
		f := newGateFixture(t, 1)
		release := f.holdSlot(t)
		sw := newPauseSwitch(t, kind, f.p.Cfg, f.run.ID)
		ctx := newQueueContext(sw.sources())
		done := make(chan error, 1)
		go func() { done <- f.call(ctx, 0) }()
		<-ctx.queued
		sw.on()
		select {
		case err := <-done:
			if !errors.Is(err, ErrPauseRequested) {
				t.Fatalf("err = %v; esperado ErrPauseRequested", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("a espera por vaga não terminou com a pausa")
		}
		f.assertNoCall(t)
		release()
		f.assertSlotFree(t)
	})
}

func TestCallEnginePauseReleasesSlot(t *testing.T) {
	t.Parallel()
	eachPauseKind(t, func(t *testing.T, kind string) {
		f := newGateFixture(t, 1)
		release := f.holdSlot(t)
		sw := newPauseSwitch(t, kind, f.p.Cfg, f.run.ID)
		ctx := newQueueContext(sw.sources())
		done := make(chan error, 1)
		go func() { done <- f.call(ctx, 0) }()
		<-ctx.queued
		sw.on()
		release()
		if err := <-done; !errors.Is(err, ErrPauseRequested) {
			t.Fatalf("err = %v; esperado ErrPauseRequested", err)
		}
		f.assertNoCall(t)
		f.assertSlotFree(t)
	})
}

func TestPauseSourcesDefaultToGlobalOnly(t *testing.T) {
	t.Parallel()
	f := newGateFixture(t, 1)
	newPauseSwitch(t, "run", f.p.Cfg, f.run.ID).on()
	newPauseSwitch(t, "drain-file", f.p.Cfg, f.run.ID).on()
	writeTestFile(t, filepath.Join(f.p.Cfg.RunsDir(), f.run.ID, CancelMarker), "")
	if err := f.call(context.Background(), 0); err != nil {
		t.Fatalf("marcadores não declarados não deveriam pausar: %v", err)
	}
	newPauseSwitch(t, "global", f.p.Cfg, f.run.ID).on()
	if err := f.call(context.Background(), 0); !errors.Is(err, ErrPauseRequested) {
		t.Fatalf("err = %v; esperado ErrPauseRequested", err)
	}
}

func TestPausePrecedence(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		budget float64
		set    func(t *testing.T, cfg *config.Config, runID string, cancel context.CancelFunc)
		status string
	}{
		{"contexto cancelado", 0, func(_ *testing.T, _ *config.Config, _ string, cancel context.CancelFunc) { cancel() }, "canceled"},
		{"marcador CANCEL", 0, func(t *testing.T, cfg *config.Config, runID string, _ context.CancelFunc) {
			writeTestFile(t, filepath.Join(cfg.RunsDir(), runID, CancelMarker), "")
		}, "canceled"},
		{"orçamento estourado", 0.01, func(*testing.T, *config.Config, string, context.CancelFunc) {}, "paused"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, cfg, ref, task := setupProject(t, "    spec: false\n    plan: false\n")
			cfg.Engines["fake"] = config.EngineConfig{Driver: "fake", MaxConcurrency: 1}
			p := New(cfg)
			probeCalls(p)
			release, err := p.Limiter.Acquire(context.Background(), "engine:fake", 1)
			if err != nil {
				t.Fatal(err)
			}
			defer release()
			sw := newPauseSwitch(t, "run", cfg, "run-precedence")
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			opts := sw.options()
			opts.BudgetUSD = tc.budget
			type outcome struct {
				res *Result
				err error
			}
			done := make(chan outcome, 1)
			go func() {
				res, err := p.Run(ctx, task, ref, "", opts)
				done <- outcome{res, err}
			}()
			waitForEvent(t, cfg, sw.runID, "stage.start", "intake")
			tc.set(t, cfg, sw.runID, cancel)
			sw.on()
			got := <-done
			if got.res == nil || got.res.Status != tc.status {
				t.Fatalf("Run = %+v, %v; esperado %s", got.res, got.err, tc.status)
			}
		})
	}
}

// midCheckContext age logo depois da primeira leitura de Err, ou seja, no meio
// de uma consulta de parada.
type midCheckContext struct {
	context.Context
	once   sync.Once
	action func()
}

func (c *midCheckContext) Err() error {
	err := c.Context.Err()
	c.once.Do(c.action)
	return err
}

func TestStopRequestedCancelDuringCheckBeatsPause(t *testing.T) {
	t.Parallel()
	eachPauseKind(t, func(t *testing.T, kind string) {
		f := newGateFixture(t, 0)
		sw := newPauseSwitch(t, kind, f.p.Cfg, f.run.ID)
		parent, cancel := context.WithCancel(context.Background())
		defer cancel()
		ctx := &midCheckContext{Context: WithPauseSources(parent, sw.sources()), action: func() {
			cancel()
			sw.on()
		}}
		runDir := f.p.runDir(f.run)
		if err := f.p.stopRequested(ctx, runDir); err != nil && !errors.Is(err, context.Canceled) {
			t.Fatalf("consulta em curso: err = %v; o cancelamento chegou antes da pausa", err)
		}
		if err := f.p.stopRequested(ctx, runDir); !errors.Is(err, context.Canceled) {
			t.Fatalf("consulta seguinte: err = %v; esperado context.Canceled", err)
		}
	})
}

func TestPauseBeatsBudget(t *testing.T) {
	t.Parallel()
	f := newGateFixture(t, 0)
	f.run.Usage.CostUSD = 2
	sw := newPauseSwitch(t, "run", f.p.Cfg, f.run.ID)
	ctx := WithPauseSources(context.Background(), sw.sources())
	if err := f.call(ctx, 1); err == nil || errors.Is(err, ErrPauseRequested) {
		t.Fatalf("sem pausa, err = %v; esperado orçamento", err)
	}
	sw.on()
	if err := f.call(ctx, 1); !errors.Is(err, ErrPauseRequested) {
		t.Fatalf("err = %v; esperado ErrPauseRequested", err)
	}
}

func TestPauseIsPerRun(t *testing.T) {
	t.Parallel()
	f := newGateFixture(t, 1)
	other := newGateRun(t, f.p.Cfg, "run-other")
	release := f.holdSlot(t)
	sources := PauseSources{RunMarker: true}
	paused, free := make(chan error, 1), make(chan error, 1)
	go func() { paused <- f.call(WithPauseSources(context.Background(), sources), 0) }()
	go func() {
		_, err := f.p.callEngineNamed(WithPauseSources(context.Background(), sources), other, f.trace, "review", "review", "fake", "", "prompt", 0)
		free <- err
	}()
	newPauseSwitch(t, "run", f.p.Cfg, f.run.ID).on()
	if err := <-paused; !errors.Is(err, ErrPauseRequested) {
		t.Fatalf("run pausada: err = %v", err)
	}
	release()
	if err := <-free; err != nil {
		t.Fatalf("a outra run deveria chamar a engine: %v", err)
	}
	f.assertNoCall(t)
	if got := f.probe.count("stage.review"); got != 1 {
		t.Fatalf("chamadas da outra run = %d", got)
	}
}

func TestPauseDuringCallKeepsOutputAndCost(t *testing.T) {
	t.Parallel()
	f := newGateFixture(t, 1)
	bin := writeFakeOpencode(t,
		`{"type":"text","part":{"type":"text","text":"resposta"}}`,
		`{"type":"step_finish","part":{"type":"step-finish","cost":0.5,"tokens":{"input":10,"output":5}}}`)
	f.p.Cfg.Engines["cara"] = config.EngineConfig{Driver: "opencode", Bin: bin}
	sw := newPauseSwitch(t, "run", f.p.Cfg, f.run.ID)
	f.probe.during("stage.implement#1", sw.on)
	ctx := WithPauseSources(context.Background(), sw.sources())
	res, err := f.p.callEngineNamed(ctx, f.run, f.trace, "implement", "implement", "cara", "", "prompt", 0)
	if err != nil {
		t.Fatalf("a chamada em andamento deveria terminar: %v", err)
	}
	if !strings.Contains(res.Output, "resposta") || f.run.Usage.CostUSD != 0.5 {
		t.Fatalf("saída = %q, custo = %v", res.Output, f.run.Usage.CostUSD)
	}
	if got := countEvents(t, f.p.Cfg, f.run.ID, "engine.call"); got != 1 {
		t.Fatalf("engine.call = %d", got)
	}
	if err := f.call(ctx, 0); !errors.Is(err, ErrPauseRequested) {
		t.Fatalf("chamada seguinte: err = %v", err)
	}
}
