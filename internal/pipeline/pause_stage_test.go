package pipeline

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/donwellus/aiw/internal/config"
)

type runOutcome struct {
	res *Result
	err error
}

func assertPausedRun(t *testing.T, cfg *config.Config, runID, stage string, got runOutcome) *RunState {
	t.Helper()
	if !errors.Is(got.err, ErrPauseRequested) || got.res == nil || got.res.Status != "paused" {
		t.Fatalf("resultado = %+v, %v; esperado run pausada", got.res, got.err)
	}
	run, err := LoadRun(cfg, runID)
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != "paused" || run.Error != "" || run.Stage != stage {
		t.Fatalf("run = %s/%s erro=%q; esperado paused/%s sem erro", run.Status, run.Stage, run.Error, stage)
	}
	if st := run.stage(stage); st.Status != "pending" || st.Error != "" {
		t.Fatalf("estágio = %+v; esperado pending sem erro", st)
	}
	requested := reviewEventsNamed(t, cfg, runID, "run.pause_requested")
	if len(requested) != 1 || requested[0]["stage"] != stage {
		t.Fatalf("run.pause_requested = %+v", requested)
	}
	for _, name := range []string{"stage.failed", "run.failed"} {
		if got := countEvents(t, cfg, runID, name); got != 0 {
			t.Fatalf("%s = %d", name, got)
		}
	}
	return run
}

func resumeToEnd(t *testing.T, p *Pipeline, runID string) *RunState {
	t.Helper()
	res, err := p.Resume(context.Background(), runID, Options{AutoApprove: true, DisableWriteBack: true, DrainFile: true})
	if err != nil || res.Status != "succeeded" {
		t.Fatalf("Resume = %+v, %v", res, err)
	}
	run, err := LoadRun(p.Cfg, runID)
	if err != nil {
		t.Fatal(err)
	}
	return run
}

func TestPauseInsideStage(t *testing.T) {
	t.Parallel()
	for _, stage := range []string{"intake", "requirements", "architect", "implement"} {
		t.Run(stage, func(t *testing.T) {
			_, cfg, ref, task := setupProject(t, "    spec: false\n    plan: false\n")
			cfg.Engines["held"] = config.EngineConfig{Driver: "fake", MaxConcurrency: 1}
			cfg.Stages = map[string]config.StageConfig{stage: {Engine: "held"}}
			p := New(cfg)
			probe := probeCalls(p)
			release, err := p.Limiter.Acquire(context.Background(), "engine:held", 1)
			if err != nil {
				t.Fatal(err)
			}
			sw := newPauseSwitch(t, "run", cfg, "run-stage")
			done := make(chan runOutcome, 1)
			go func() {
				res, err := p.Run(context.Background(), task, ref, "", sw.options())
				done <- runOutcome{res, err}
			}()
			waitForEvent(t, cfg, sw.runID, "stage.start", stage)
			sw.on()
			assertPausedRun(t, cfg, sw.runID, stage, <-done)
			if got := probe.count("stage." + stage); got != 0 {
				t.Fatalf("engine chamada %d vez(es) com a pausa ligada", got)
			}
			release()
			sw.off()
			resumeToEnd(t, p, sw.runID)
			if got := probe.count("stage." + stage); got != 1 {
				t.Fatalf("chamadas após o resume = %d", got)
			}
		})
	}
}

func TestPauseBeforeValidator(t *testing.T) {
	t.Parallel()
	for stage, validator := range map[string]string{"requirements": "spec-validator", "architect": "plan-validator"} {
		t.Run(stage, func(t *testing.T) {
			_, cfg, ref, task := setupProject(t, "    spec: false\n    plan: false\n")
			p := New(cfg)
			probe := probeCalls(p)
			sw := newPauseSwitch(t, "run", cfg, "run-validator")
			probe.during("stage."+stage+"#1", sw.on)
			res, err := p.Run(context.Background(), task, ref, "", sw.options())
			run := assertPausedRun(t, cfg, sw.runID, stage, runOutcome{res, err})
			if got := probe.count("stage." + validator); got != 0 {
				t.Fatalf("validador chamado %d vez(es)", got)
			}
			for gate, status := range run.Gates {
				if status == "escalated" {
					t.Fatalf("gate %s escalado", gate)
				}
			}
			resumeToEnd(t, p, sw.runID)
		})
	}
}

// failingOnce instala um comando de teste vermelho só na primeira execução.
func failingOnce(t *testing.T, cfg *config.Config) {
	t.Helper()
	dir := t.TempDir()
	cfg.Codebase.TestCommands = []string{writeRetryScript(t, dir, "test.sh",
		"#!/bin/sh\n"+retryCounterScript(dir, "test-count")+"[ \"$n\" -gt 1 ]\n")}
}

func TestPauseDuringRedTests(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name           string
		call           string
		implement      int
		retries        int
		implementTotal int
	}{
		{"durante os testes", "stage.test#1", 1, 0, 1},
		{"durante a correção", "stage.implement#2", 2, 1, 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, cfg, ref, task := setupProject(t, "    spec: false\n    plan: false\n")
			failingOnce(t, cfg)
			p := New(cfg)
			probe := probeCalls(p)
			sw := newPauseSwitch(t, "run", cfg, "run-red")
			probe.during(tc.call, sw.on)
			res, err := p.Run(context.Background(), task, ref, "", sw.options())
			assertPausedRun(t, cfg, sw.runID, "test", runOutcome{res, err})
			if got := probe.count("stage.implement"); got != tc.implement {
				t.Fatalf("chamadas de implement = %d; esperado %d", got, tc.implement)
			}
			if got := probe.count("stage.test"); got != 1 {
				t.Fatalf("testes executados %d vez(es) antes do resume", got)
			}
			if got := countEvents(t, cfg, sw.runID, "tests.retry"); got != tc.retries {
				t.Fatalf("tests.retry = %d; esperado %d", got, tc.retries)
			}
			resumeToEnd(t, p, sw.runID)
			if got := probe.count("stage.implement"); got != tc.implementTotal {
				t.Fatalf("o resume deveria começar pelos testes; implement = %d", got)
			}
		})
	}
}

func TestPauseWaitingSlotRestoresTestRounds(t *testing.T) {
	t.Parallel()
	_, cfg, ref, task := setupProject(t, "    spec: false\n    plan: false\n")
	failingOnce(t, cfg)
	cfg.Engines["held"] = config.EngineConfig{Driver: "fake", MaxConcurrency: 1}
	cfg.Stages = map[string]config.StageConfig{"implement": {Engine: "held"}}
	p := New(cfg)
	probe := probeCalls(p)
	probe.during("stage.test#1", func() {
		if _, err := p.Limiter.Acquire(context.Background(), "engine:held", 1); err != nil {
			t.Error(err)
		}
	})
	sw := newPauseSwitch(t, "run", cfg, "run-rounds")
	done := make(chan runOutcome, 1)
	go func() {
		res, err := p.Run(context.Background(), task, ref, "", sw.options())
		done <- runOutcome{res, err}
	}()
	waitForEvent(t, cfg, sw.runID, "tests.retry", "implement")
	sw.on()
	run := assertPausedRun(t, cfg, sw.runID, "test", <-done)
	if got := run.stage("test").Rounds; got != 0 {
		t.Fatalf("Rounds = %d; a tentativa interrompida não deveria contar", got)
	}
}

// reviewPending devolve a run semeada ao início do review, para exercitar o
// estágio por Resume.
func reviewPending(t *testing.T, cfg *config.Config, run *RunState) {
	t.Helper()
	run.Stage = "review"
	run.stage("review").Status = "pending"
	if err := SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
}

func pauseReview(t *testing.T, p *Pipeline, sw *pauseSwitch, probe *callProbe, call string) *RunState {
	t.Helper()
	probe.during(call, sw.on)
	res, err := p.Resume(context.Background(), sw.runID, sw.options())
	return assertPausedRun(t, p.Cfg, sw.runID, "review", runOutcome{res, err})
}

func assertReviewProgress(t *testing.T, run *RunState, want ReviewProgressState) {
	t.Helper()
	if run.ReviewProgress == nil || !reflect.DeepEqual(*run.ReviewProgress, want) {
		t.Fatalf("ReviewProgress = %+v; esperado %+v", run.ReviewProgress, want)
	}
}

func TestReviewPauseBetweenParts(t *testing.T) {
	t.Parallel()
	eachPauseKind(t, func(t *testing.T, kind string) {
		p, cfg, run, state := reviewResumeFixture(t, "run-pause-parts", 260, 2, approvePartReviewerTail(""), "")
		for _, dir := range []string{"a", "b", "c", "d", "e"} {
			writeTestFile(t, filepath.Join(run.Worktree, dir, "file.txt"), strings.Repeat(dir, 200)+"\n")
		}
		reviewPending(t, cfg, run)
		probe := probeCalls(p)
		sw := newPauseSwitch(t, kind, cfg, run.ID)
		paused := pauseReview(t, p, sw, probe, "stage.review#2")
		assertReviewProgress(t, paused, ReviewProgressState{Round: 0, Step: ReviewStepReview, Part: 2, Total: 5})
		if got := probe.count("stage.review"); got != 2 {
			t.Fatalf("partes revisadas com a pausa ligada = %d; esperado 2", got)
		}
		for _, event := range reviewEventsNamed(t, cfg, run.ID, "review.part.started") {
			if event["round"] == float64(0) && event["part"] == float64(3) {
				t.Fatalf("parte 3 não deveria ter started antes da retomada: %+v", event)
			}
		}
		sw.off()
		resumeToEnd(t, p, run.ID)
		reused := reviewEventsNamed(t, cfg, run.ID, "review.part.reused")
		if len(reused) != 2 || reused[0]["part"] != float64(1) || reused[1]["part"] != float64(2) || reused[0]["total"] != float64(5) {
			t.Fatalf("review.part.reused = %+v", reused)
		}
		for _, part := range []string{"1", "2", "3", "4", "5"} {
			if got := callCount(t, state, "review-part-"+part+".md"); got != 1 {
				t.Fatalf("parte %s chamada %d vez(es); esperado 1", part, got)
			}
		}
	})
}

func TestReviewPauseBeforeCorrection(t *testing.T) {
	t.Parallel()
	eachPauseKind(t, func(t *testing.T, kind string) {
		p, cfg, run, state := internalRetryFixture(t, "run-pause-correct", 1)
		reviewPending(t, cfg, run)
		probe := probeCalls(p)
		sw := newPauseSwitch(t, kind, cfg, run.ID)
		paused := pauseReview(t, p, sw, probe, "stage.review#1")
		assertReviewProgress(t, paused, ReviewProgressState{Round: 1, Step: ReviewStepCorrect, Blockers: []string{"BLOCKING: [CRITICAL] corrigir parsing"}, CorrectionInputs: []string{"BLOCKING: [CRITICAL] corrigir parsing"}})
		if got := retryCounter(state, "correct-count"); got != 0 {
			t.Fatalf("correção chamada %d vez(es) com a pausa ligada", got)
		}
		sw.off()
		probe.during("stage.correction#1", func() {
			if got := probe.count("stage.review"); got != 1 {
				t.Errorf("o resume deveria começar pela correção; revisões = %d", got)
			}
		})
		resumeToEnd(t, p, run.ID)
		if got := retryCounter(state, "correct-count"); got != 1 {
			t.Fatalf("correções = %d; esperado 1", got)
		}
		if got := countEvents(t, cfg, run.ID, "review.blocking"); got != 1 {
			t.Fatalf("review.blocking = %d; esperado 1", got)
		}
	})
}

func TestReviewPauseBeforeTests(t *testing.T) {
	t.Parallel()
	eachPauseKind(t, func(t *testing.T, kind string) {
		p, cfg, run, state := internalRetryFixture(t, "run-pause-tests", 1)
		reviewPending(t, cfg, run)
		probe := probeCalls(p)
		sw := newPauseSwitch(t, kind, cfg, run.ID)
		paused := pauseReview(t, p, sw, probe, "stage.correction#1")
		assertReviewProgress(t, paused, ReviewProgressState{Round: 1, Step: ReviewStepTests, Blockers: []string{"BLOCKING: [CRITICAL] corrigir parsing"}, CorrectionInputs: []string{"BLOCKING: [CRITICAL] corrigir parsing"}})
		if got := probe.count("stage.test"); got != 0 {
			t.Fatalf("testes executados %d vez(es) com a pausa ligada", got)
		}
		sw.off()
		resumeToEnd(t, p, run.ID)
		if got := retryCounter(state, "correct-count"); got != 1 {
			t.Fatalf("correções = %d; o resume deveria começar pelos testes", got)
		}
	})
}

func TestReviewPauseDuringTests(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name        string
		red         bool
		call        string
		step        string
		corrections int
		retries     int
	}{
		{"verde", false, "stage.test#1", ReviewStepReview, 1, 0},
		{"vermelho", true, "stage.test#1", ReviewStepTests, 1, 0},
		{"correção do vermelho", true, "stage.correction#2", ReviewStepTests, 2, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p, cfg, run, state := internalRetryFixture(t, "run-pause-during-tests", 1)
			if tc.red {
				failingOnce(t, cfg)
			}
			reviewPending(t, cfg, run)
			probe := probeCalls(p)
			sw := newPauseSwitch(t, "run", cfg, run.ID)
			paused := pauseReview(t, p, sw, probe, tc.call)
			if got := paused.ReviewProgress; got == nil || got.Round != 1 || got.Step != tc.step {
				t.Fatalf("ReviewProgress = %+v; esperado rodada 1, passo %s", got, tc.step)
			}
			if got := probe.count("stage.test"); got != 1 {
				t.Fatalf("testes executados %d vez(es); esperado 1", got)
			}
			if got := probe.count("stage.review"); got != 1 {
				t.Fatalf("revisões com a pausa ligada = %d; esperado 1", got)
			}
			if got := countEvents(t, cfg, run.ID, "tests.retry"); got != tc.retries {
				t.Fatalf("tests.retry = %d; esperado %d", got, tc.retries)
			}
			resumed := resumeToEnd(t, p, run.ID)
			if got := retryCounter(state, "correct-count"); got != tc.corrections {
				t.Fatalf("correções = %d; esperado %d", got, tc.corrections)
			}
			if got := resumed.ReviewProgress; got == nil || got.Round != 1 {
				t.Fatalf("rodada após o resume = %+v; esperado 1", got)
			}
		})
	}
}

func TestReviewPauseDuringLastReview(t *testing.T) {
	t.Parallel()
	t.Run("aprovada", func(t *testing.T) {
		p, cfg, run, _ := reviewResumeFixture(t, "run-pause-approved", 100000, 1, "printf 'APROVADO\\n' > .aiw-run/review.md\n", "")
		reviewPending(t, cfg, run)
		writeTestFile(t, filepath.Join(run.Worktree, "a.txt"), "a\n")
		probe := probeCalls(p)
		sw := newPauseSwitch(t, "run", cfg, run.ID)
		probe.during("stage.review#1", sw.on)
		res, err := p.Resume(context.Background(), run.ID, sw.options())
		paused := assertPausedRun(t, cfg, run.ID, "deliver", runOutcome{res, err})
		if got := paused.stage("review").Status; got != "done" {
			t.Fatalf("review = %s; esperado done", got)
		}
	})
	t.Run("bloqueada no limite", func(t *testing.T) {
		p, cfg, run, _ := internalRetryFixture(t, "run-pause-limit", 1)
		cfg.Defaults.MaxReviewRounds = 0
		reviewPending(t, cfg, run)
		probe := probeCalls(p)
		sw := newPauseSwitch(t, "run", cfg, run.ID)
		probe.during("stage.review#1", sw.on)
		if _, err := p.Resume(context.Background(), run.ID, sw.options()); !errors.Is(err, ErrPaused) {
			t.Fatalf("err = %v; esperado ErrPaused", err)
		}
		loaded, err := LoadRun(cfg, run.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got := loaded.stage("review").Status; got != "gated" {
			t.Fatalf("review = %s; esperado gated", got)
		}
	})
}
