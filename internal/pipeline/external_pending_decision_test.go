package pipeline

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/source"
	"github.com/donwellus/aiw/internal/telemetry"
)

type readErrorReviewer struct{}

func (readErrorReviewer) ReadPullRequestReview(context.Context, source.PullRequest) (*source.PullRequestReview, error) {
	return nil, errors.New("falha simulada de leitura do review")
}

func (readErrorReviewer) ReplyPullRequestFeedback(context.Context, source.PullRequest, source.PullRequestFeedback, string) error {
	return nil
}

func writeEventsFile(t *testing.T, dir string, lines ...string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "events.jsonl"), []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestReadExternalReviewEvidence(t *testing.T) {
	t.Parallel()
	empty := t.TempDir()
	if got := readExternalReviewEvidence(empty); got.eventsOK || got.lastEvent != "" || got.hasConflict {
		t.Fatalf("arquivo ausente = %+v", got)
	}
	invalid := t.TempDir()
	writeEventsFile(t, invalid, `{"name":"external_review.limit"}`, `{inválido`)
	if got := readExternalReviewEvidence(invalid); got.eventsOK || got.lastEvent != "" || got.hasConflict {
		t.Fatalf("linha inválida = %+v", got)
	}
	dir := t.TempDir()
	writeEventsFile(t, dir,
		`{"name":"external_review.limit"}`,
		`{"name":"delivery.poll"}`,
		`{"name":"external_review.conflict"}`,
		`{"name":"external_review.limit"}`,
	)
	got := readExternalReviewEvidence(dir)
	if !got.eventsOK || got.lastEvent != "limit" || !got.hasConflict {
		t.Fatalf("evidência = %+v", got)
	}
	onlyOther := t.TempDir()
	writeEventsFile(t, onlyOther, `{"name":"guidance.recorded"}`)
	got = readExternalReviewEvidence(onlyOther)
	if !got.eventsOK || got.lastEvent != "" || got.hasConflict {
		t.Fatalf("sem eventos relevantes = %+v", got)
	}
}

func TestPendingDecisionEffectiveReasonsLegacy(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		mutate func(run *RunState, dir string)
		want   string
	}{
		{
			name:   "LastDecision CONFLICT",
			mutate: func(run *RunState, _ string) { run.ExternalReview.LastDecision = "CONFLICT" },
			want:   PendingDecisionReasonDecision,
		},
		{
			name:   "LastDecision NEEDS_CLARIFICATION",
			mutate: func(run *RunState, _ string) { run.ExternalReview.LastDecision = "NEEDS_CLARIFICATION" },
			want:   PendingDecisionReasonDecision,
		},
		{
			name: "evento limit",
			mutate: func(_ *RunState, dir string) {
				writeEventsFile(t, dir, `{"name":"external_review.limit"}`)
			},
			want: PendingDecisionReasonLimit,
		},
		{
			name: "evento conflict",
			mutate: func(_ *RunState, dir string) {
				writeEventsFile(t, dir, `{"name":"external_review.conflict"}`)
			},
			want: PendingDecisionReasonDecision,
		},
		{
			name: "limite por Delivery.Reason",
			mutate: func(run *RunState, _ string) {
				run.Delivery = &DeliveryState{Status: DeliveryStatusNeedsDecision, DecisionBlocker: DecisionBlockerExternal, Reason: "limite de rodadas do review externo"}
			},
			want: PendingDecisionReasonLimit,
		},
		{
			name: "conflito por Delivery.Reason",
			mutate: func(run *RunState, _ string) {
				run.Delivery = &DeliveryState{Status: DeliveryStatusNeedsDecision, DecisionBlocker: DecisionBlockerExternal, Reason: "review externo retornou CONFLICT"}
			},
			want: PendingDecisionReasonDecision,
		},
		{
			name: "freio NO_ACTION no teto sem conflito",
			mutate: func(run *RunState, dir string) {
				run.ExternalReview.LastDecision = "NO_ACTION"
				run.ExternalReview.NoProgress = map[string]int{"A": 3}
				writeEventsFile(t, dir, `{"name":"guidance.recorded"}`)
			},
			want: PendingDecisionReasonLimit,
		},
		{
			name: "freio NO_ACTION com conflito no histórico",
			mutate: func(run *RunState, dir string) {
				run.ExternalReview.LastDecision = "NO_ACTION"
				run.ExternalReview.NoProgress = map[string]int{"A": 3}
				writeEventsFile(t, dir, `{"name":"external_review.conflict"}`, `{"name":"guidance.recorded"}`)
			},
			want: PendingDecisionReasonDecision,
		},
		{
			name: "freio NO_ACTION no teto sem events.jsonl",
			mutate: func(run *RunState, _ string) {
				run.ExternalReview.LastDecision = "NO_ACTION"
				run.ExternalReview.NoProgress = map[string]int{"A": 3}
			},
			want: PendingDecisionReasonDecision,
		},
		{
			name: "freio NO_ACTION no teto com events.jsonl inválido",
			mutate: func(run *RunState, dir string) {
				run.ExternalReview.LastDecision = "NO_ACTION"
				run.ExternalReview.NoProgress = map[string]int{"A": 3}
				writeEventsFile(t, dir, `{inválido`)
			},
			want: PendingDecisionReasonDecision,
		},
		{
			name:   "ambíguo sem evidência",
			mutate: func(*RunState, string) {},
			want:   PendingDecisionReasonDecision,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			run := &RunState{
				ID:             "run-legacy-reason",
				ExternalReview: &ExternalReviewState{PendingDecision: []string{"A"}},
			}
			tc.mutate(run, dir)
			if got := inferExternalPendingReason(run, "A", readExternalReviewEvidence(dir), 3); got != tc.want {
				t.Fatalf("motivo = %q; esperado %q", got, tc.want)
			}
			reasons := pendingDecisionEffectiveReasons(run, dir, 3)
			if reasons["A"] != tc.want {
				t.Fatalf("reasons = %+v; esperado A=%q", reasons, tc.want)
			}
		})
	}
}

func TestSetExternalPendingDecisionPreservesReasons(t *testing.T) {
	t.Parallel()
	p := &Pipeline{Cfg: &config.Config{}}
	run := &RunState{
		ID: "run-set-pending-reasons",
		ExternalReview: &ExternalReviewState{
			PendingDecision:        []string{"A", "B"},
			PendingDecisionReasons: map[string]string{"A": PendingDecisionReasonDecision, "B": PendingDecisionReasonLimit},
		},
	}
	// reason=limit preserva decision de item já em espera e aplica limit ao novo.
	p.setExternalPendingDecision(run, []source.PullRequestFeedback{{ID: "A"}, {ID: "B"}, {ID: "C"}}, PendingDecisionReasonLimit, nil)
	assertIDs(t, run.ExternalReview.PendingDecision, []string{"A", "B", "C"})
	if got := run.ExternalReview.PendingDecisionReasons; got["A"] != PendingDecisionReasonDecision ||
		got["B"] != PendingDecisionReasonLimit || got["C"] != PendingDecisionReasonLimit {
		t.Fatalf("reasons = %+v", got)
	}
	// reason=decision grava decision em todos.
	p.setExternalPendingDecision(run, []source.PullRequestFeedback{{ID: "A"}, {ID: "C"}}, PendingDecisionReasonDecision, nil)
	assertIDs(t, run.ExternalReview.PendingDecision, []string{"A", "C"})
	if got := run.ExternalReview.PendingDecisionReasons; len(got) != 2 ||
		got["A"] != PendingDecisionReasonDecision || got["C"] != PendingDecisionReasonDecision {
		t.Fatalf("reasons = %+v", got)
	}
	// Lista vazia limpa lista e mapa.
	p.setExternalPendingDecision(run, nil, "", nil)
	if run.ExternalReview.PendingDecision != nil || run.ExternalReview.PendingDecisionReasons != nil {
		t.Fatalf("estado = %+v; esperado lista e motivos vazios", run.ExternalReview)
	}
}

func TestPrunePendingDecisionClearsReasons(t *testing.T) {
	t.Parallel()
	p := &Pipeline{Cfg: &config.Config{}}
	run := &RunState{
		ID: "run-prune-reasons",
		ExternalReview: &ExternalReviewState{
			PendingDecision:        []string{"A", "B", "C"},
			PendingDecisionReasons: map[string]string{"A": PendingDecisionReasonLimit, "B": PendingDecisionReasonDecision, "C": PendingDecisionReasonLimit, "X": PendingDecisionReasonLimit},
		},
	}
	if !p.prunePendingDecision(run, []source.PullRequestFeedback{{ID: "B"}}) {
		t.Fatal("poda deveria mudar o estado")
	}
	assertIDs(t, run.ExternalReview.PendingDecision, []string{"B"})
	if got := run.ExternalReview.PendingDecisionReasons; len(got) != 1 || got["B"] != PendingDecisionReasonDecision {
		t.Fatalf("reasons = %+v", got)
	}
	if p.prunePendingDecision(run, []source.PullRequestFeedback{{ID: "B"}}) {
		t.Fatal("segunda poda não deveria mudar estado")
	}
	if !p.prunePendingDecision(run, nil) {
		t.Fatal("poda vazia deveria limpar pendência")
	}
	if run.ExternalReview.PendingDecision != nil || run.ExternalReview.PendingDecisionReasons != nil {
		t.Fatalf("estado = %+v; esperado nil", run.ExternalReview)
	}
}

func TestRemovePendingDecisionIDsClearsReasons(t *testing.T) {
	t.Parallel()
	state := &ExternalReviewState{
		PendingDecision:        []string{"A", "B"},
		PendingDecisionReasons: map[string]string{"A": PendingDecisionReasonLimit, "B": PendingDecisionReasonDecision},
	}
	if !removePendingDecisionIDs(state, map[string]bool{"A": true}) {
		t.Fatal("remoção deveria mudar estado")
	}
	assertIDs(t, state.PendingDecision, []string{"B"})
	if got := state.PendingDecisionReasons; len(got) != 1 || got["B"] != PendingDecisionReasonDecision {
		t.Fatalf("reasons = %+v", got)
	}
	if !removePendingDecisionIDs(state, map[string]bool{"B": true}) {
		t.Fatal("remoção final deveria mudar estado")
	}
	if state.PendingDecision != nil || state.PendingDecisionReasons != nil {
		t.Fatalf("estado = %+v; esperado nil", state)
	}
}

func TestExternalPendingBlocksDeliveryGuards(t *testing.T) {
	t.Parallel()
	p := &Pipeline{Cfg: &config.Config{Delivery: config.DeliveryConfig{MaxFixRounds: 1}}}
	withGuidance := func(run *RunState) {
		run.ExternalReview.Rounds = 1
		setGuidanceForTest(run, "guia", 1, 0)
		run.ExternalReview.PendingRetry = true
	}
	cases := []struct {
		name string
		run  func() *RunState
		want bool
	}{
		{
			name: "limite liberado por orientação",
			run: func() *RunState {
				run := &RunState{ID: "run-guard-limit-release", ExternalReview: &ExternalReviewState{
					PendingDecision:        []string{"A"},
					PendingDecisionReasons: map[string]string{"A": PendingDecisionReasonLimit},
				}}
				withGuidance(run)
				return run
			},
			want: false,
		},
		{
			name: "limite sem orientação",
			run: func() *RunState {
				return &RunState{ID: "run-guard-limit", ExternalReview: &ExternalReviewState{
					PendingDecision:        []string{"A"},
					PendingDecisionReasons: map[string]string{"A": PendingDecisionReasonLimit},
				}}
			},
			want: true,
		},
		{
			name: "decisão com orientação",
			run: func() *RunState {
				run := &RunState{ID: "run-guard-decision", ExternalReview: &ExternalReviewState{
					PendingDecision:        []string{"A"},
					PendingDecisionReasons: map[string]string{"A": PendingDecisionReasonDecision},
				}}
				withGuidance(run)
				return run
			},
			want: true,
		},
		{
			name: "mista com orientação",
			run: func() *RunState {
				run := &RunState{ID: "run-guard-mixed", ExternalReview: &ExternalReviewState{
					PendingDecision:        []string{"A", "B"},
					PendingDecisionReasons: map[string]string{"A": PendingDecisionReasonDecision, "B": PendingDecisionReasonLimit},
				}}
				withGuidance(run)
				return run
			},
			want: true,
		},
		{
			name: "sem pendência",
			run: func() *RunState {
				return &RunState{ID: "run-guard-empty", ExternalReview: &ExternalReviewState{}}
			},
			want: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			run := tc.run()
			if got := p.externalPendingBlocksDelivery(run); got != tc.want {
				t.Fatalf("externalPendingBlocksDelivery = %v; esperado %v", got, tc.want)
			}
			if got := p.baseUpdatePendingFeedback(run); got != tc.want {
				t.Fatalf("baseUpdatePendingFeedback = %v; esperado %v", got, tc.want)
			}
		})
	}
}

func installPromptRecordingEngine(t *testing.T, cfg *config.Config, engineDir, name, promptDir, script string) {
	t.Helper()
	body := "#!/bin/sh\n" + retryCounterScript(engineDir, "engine") +
		fmt.Sprintf("printf '%%s' \"$1\" > '%s/prompt-'\"$n\"'.txt'\n", promptDir) + script
	installExternalRoundsEngine(t, cfg, engineDir, name, body)
}

func TestExternalReviewLimitGuideAllowsNextRound(t *testing.T) {
	for _, origin := range []passOrigin{passPeriodic, passRequested} {
		name := "periodic"
		if origin == passRequested {
			name = "requested"
		}
		t.Run(name, func(t *testing.T) {
			testDir := t.TempDir()
			promptDir := t.TempDir()
			p, cfg, run, wt, reviewer, engineDir := newExternalRoundsFixture(t, "run-limit-guide-"+name, 1, 0, roundsTestCounterBody(testDir))
			installPromptRecordingEngine(t, cfg, engineDir, "limit-guide-engine", promptDir, `
if [ "$n" -eq 1 ]; then
  printf 'DECISION: FIXED\nDETAILS: correção necessária\n'
else
  printf 'DECISION: NO_ACTION\nREPLY: ok\nITEM_REPLY: pr-comment:A | DEFENDED | ok\nDETAILS: triagem\n'
fi
`)
			run.ExternalReview = &ExternalReviewState{Rounds: 1, AnalysisSeq: 1}
			if err := SaveRun(cfg, run); err != nil {
				t.Fatal(err)
			}
			feedback := []source.PullRequestFeedback{roundsFeedback("pr-comment:A")}

			_, err := callExternalRounds(t, context.Background(), p, run, wt, reviewer, feedback, origin)
			if !errors.Is(err, ErrDeliveryPending) || !strings.Contains(err.Error(), "review externo excedeu 1 rodada(s); este ponto aguarda decisão humana.") {
				t.Fatalf("primeira passagem = %v; esperado limite", err)
			}
			if retryCounter(engineDir, "engine") != 1 {
				t.Fatalf("engine chamado %d vez(es), esperado 1", retryCounter(engineDir, "engine"))
			}
			assertIDs(t, run.ExternalReview.PendingDecision, []string{"pr-comment:A"})
			if got := run.ExternalReview.PendingDecisionReasons["pr-comment:A"]; got != PendingDecisionReasonLimit {
				t.Fatalf("motivo = %q; esperado limit", got)
			}

			// Sem orientação nova, nova passagem não chama engine nem altera a pendência.
			_, err = callExternalRounds(t, context.Background(), p, run, wt, reviewer, feedback, origin)
			if !errors.Is(err, ErrDeliveryPending) {
				t.Fatalf("limite sem orientação = %v", err)
			}
			if retryCounter(engineDir, "engine") != 1 {
				t.Fatalf("limite sem orientação chamou engine: %d", retryCounter(engineDir, "engine"))
			}
			assertIDs(t, run.ExternalReview.PendingDecision, []string{"pr-comment:A"})
			if got := run.ExternalReview.PendingDecisionReasons["pr-comment:A"]; got != PendingDecisionReasonLimit {
				t.Fatalf("motivo após bloqueio = %q", got)
			}

			setGuidanceForTest(run, "priorize compatibilidade e não altere a spec", 1, 0)
			run.ExternalReview.PendingRetry = true
			outcome, err := callExternalRounds(t, context.Background(), p, run, wt, reviewer, feedback, origin)
			if err != nil || !outcome.Handled {
				t.Fatalf("passagem guiada = %+v, %v", outcome, err)
			}
			if retryCounter(engineDir, "engine") != 2 {
				t.Fatalf("engine chamado %d vez(es), esperado 2", retryCounter(engineDir, "engine"))
			}
			if len(run.ExternalReview.PendingDecision) != 0 || len(run.ExternalReview.PendingDecisionReasons) != 0 {
				t.Fatalf("pendência = %v motivos = %v; esperado vazio",
					run.ExternalReview.PendingDecision, run.ExternalReview.PendingDecisionReasons)
			}
			prompt, err := os.ReadFile(filepath.Join(promptDir, "prompt-2.txt"))
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(prompt), "priorize compatibilidade e não altere a spec") {
				t.Fatalf("prompt sem orientação:\n%s", prompt)
			}
		})
	}
}

func TestExternalReviewPendingResolvedInPRPruned(t *testing.T) {
	t.Run("caso B", func(t *testing.T) {
		testDir := t.TempDir()
		p, cfg, run, wt, reviewer, engineDir := newExternalRoundsFixture(t, "run-case-b", 5, 0, roundsTestCounterBody(testDir))
		installExternalRoundsEngine(t, cfg, engineDir, "case-b-engine", "#!/bin/sh\n"+retryCounterScript(engineDir, "engine")+
			"printf 'DECISION: NO_ACTION\\nREPLY: ok\\nITEM_REPLY: pr-comment:B | DEFENDED | ok\\nDETAILS: ok\\n'\n")
		run.ExternalReview = &ExternalReviewState{
			Rounds:                 1,
			PendingDecision:        []string{"pr-comment:A"},
			PendingDecisionReasons: map[string]string{"pr-comment:A": PendingDecisionReasonLimit},
		}
		if err := SaveRun(cfg, run); err != nil {
			t.Fatal(err)
		}
		outcome, err := callExternalRounds(t, context.Background(), p, run, wt, reviewer, []source.PullRequestFeedback{roundsFeedback("pr-comment:B")}, passRequested)
		if err != nil || !outcome.Handled {
			t.Fatalf("passagem = %+v, %v", outcome, err)
		}
		if retryCounter(engineDir, "engine") != 1 {
			t.Fatalf("engine chamado %d vez(es), esperado 1", retryCounter(engineDir, "engine"))
		}
		if len(run.ExternalReview.PendingDecision) != 0 || len(run.ExternalReview.PendingDecisionReasons) != 0 {
			t.Fatalf("pendência = %v motivos = %v; esperado vazio",
				run.ExternalReview.PendingDecision, run.ExternalReview.PendingDecisionReasons)
		}
		assertIDs(t, run.ExternalReview.Processed, []string{"pr-comment:B"})
	})

	t.Run("caso C", func(t *testing.T) {
		testDir := t.TempDir()
		p, cfg, run, wt, reviewer, engineDir := newExternalRoundsFixture(t, "run-case-c", 5, 0, roundsTestCounterBody(testDir))
		installExternalRoundsEngine(t, cfg, engineDir, "unused-case-c", "#!/bin/sh\nexit 0\n")
		run.ExternalReview = &ExternalReviewState{
			Rounds:                 1,
			PendingDecision:        []string{"pr-comment:A"},
			PendingDecisionReasons: map[string]string{"pr-comment:A": PendingDecisionReasonLimit},
		}
		if err := SaveRun(cfg, run); err != nil {
			t.Fatal(err)
		}
		outcome, err := callExternalRounds(t, context.Background(), p, run, wt, reviewer, nil, passRequested)
		if err != nil || outcome.Handled {
			t.Fatalf("passagem = %+v, %v; esperado entrega normal sem engine", outcome, err)
		}
		if retryCounter(engineDir, "engine") != 0 {
			t.Fatalf("engine chamado %d vez(es), esperado 0", retryCounter(engineDir, "engine"))
		}
		loaded, err := LoadRun(cfg, run.ID)
		if err != nil {
			t.Fatal(err)
		}
		if len(loaded.ExternalReview.PendingDecision) != 0 || len(loaded.ExternalReview.PendingDecisionReasons) != 0 {
			t.Fatalf("pendência persistida = %v motivos = %v; esperado vazio",
				loaded.ExternalReview.PendingDecision, loaded.ExternalReview.PendingDecisionReasons)
		}
	})
}

func TestExternalReviewPartialReadPreservesPendingDecision(t *testing.T) {
	testDir := t.TempDir()
	p, cfg, run, wt, reviewer, _, _ := externalRetryFixture(t, "run-partial-read", 0, roundsTestCounterBody(testDir))
	installExternalRoundsEngine(t, cfg, t.TempDir(), "unused-partial", "#!/bin/sh\nexit 0\n")
	run.ExternalReview = &ExternalReviewState{
		Rounds:                 1,
		PendingDecision:        []string{"pr-comment:A"},
		PendingDecisionReasons: map[string]string{"pr-comment:A": PendingDecisionReasonLimit},
		PendingRetry:           true,
	}
	setGuidanceForTest(run, "guia vigente", 1, 0)
	if err := SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	trace := p.Telemetry.Start(context.Background(), telemetry.TraceInfo{ID: run.ID, Name: "test.partial"})
	defer trace.End(nil, nil)
	outcome, err := p.handleExternalReview(context.Background(), run, trace, wt, reviewer, source.PullRequest{URL: run.PRURL},
		externalReviewRequest{Feedback: nil, FeedbackComplete: false}, 0)
	if !errors.Is(err, ErrDeliveryPending) || !outcome.Handled {
		t.Fatalf("passagem parcial = %+v, %v; esperado ErrDeliveryPending", outcome, err)
	}
	if len(run.ExternalReview.PendingDecision) != 1 || run.ExternalReview.PendingDecision[0] != "pr-comment:A" ||
		run.ExternalReview.PendingDecisionReasons["pr-comment:A"] != PendingDecisionReasonLimit ||
		!run.ExternalReview.PendingRetry {
		t.Fatalf("estado em memória alterado: %+v", run.ExternalReview)
	}
	loaded, err := LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded.ExternalReview.PendingDecision) != 1 || loaded.ExternalReview.PendingDecision[0] != "pr-comment:A" ||
		loaded.ExternalReview.PendingDecisionReasons["pr-comment:A"] != PendingDecisionReasonLimit ||
		!loaded.ExternalReview.PendingRetry {
		t.Fatalf("run.json alterado: %+v", loaded.ExternalReview)
	}
}

func TestPollReviewReadErrorDoesNotPrunePendingDecision(t *testing.T) {
	f := newHoldFixture(t, MergeModeManual, "run-read-error")
	run := f.reload(t)
	run.Delivery.Status = DeliveryStatusNeedsDecision
	run.Delivery.Reason = "limite de rodadas do review externo"
	run.Delivery.DecisionBlocker = DecisionBlockerExternal
	run.ExternalReview = &ExternalReviewState{
		Rounds:                 1,
		PendingDecision:        []string{"review:R1"},
		PendingDecisionReasons: map[string]string{"review:R1": PendingDecisionReasonLimit},
		PendingRetry:           true,
	}
	setGuidanceForTest(run, "guia", 1, 0)
	if err := SaveRun(f.cfg, run); err != nil {
		t.Fatal(err)
	}
	f.pipeline.reviewerFn = func(*RunState) (source.PullRequestReviewer, error) { return readErrorReviewer{}, nil }
	f.poll(t)
	if f.calls(t) != 0 {
		t.Fatalf("engine chamado %d vez(es) após erro de leitura", f.calls(t))
	}
	loaded := f.reload(t)
	if len(loaded.ExternalReview.PendingDecision) != 1 || loaded.ExternalReview.PendingDecision[0] != "review:R1" ||
		loaded.ExternalReview.PendingDecisionReasons["review:R1"] != PendingDecisionReasonLimit ||
		!loaded.ExternalReview.PendingRetry {
		t.Fatalf("estado após erro de leitura = %+v", loaded.ExternalReview)
	}
}

func TestExternalReviewLegacyLimitInferenceAfterGuide(t *testing.T) {
	t.Run("evento limit", func(t *testing.T) {
		testDir := t.TempDir()
		promptDir := t.TempDir()
		p, cfg, run, wt, reviewer, engineDir := newExternalRoundsFixture(t, "run-legacy-limit-event", 1, 0, roundsTestCounterBody(testDir))
		installPromptRecordingEngine(t, cfg, engineDir, "legacy-limit-engine", promptDir,
			"printf 'DECISION: NO_ACTION\\nREPLY: ok\\nITEM_REPLY: pr-comment:A | DEFENDED | ok\\nDETAILS: ok\\n'\n")
		run.ExternalReview = &ExternalReviewState{
			Rounds:          1,
			AnalysisSeq:     1,
			PendingDecision: []string{"pr-comment:A"},
			PendingRetry:    true,
		}
		run.Delivery = &DeliveryState{
			Status:          DeliveryStatusNeedsDecision,
			Reason:          "limite de rodadas do review externo",
			DecisionBlocker: DecisionBlockerExternal,
		}
		setGuidanceForTest(run, "orientação legada", 1, 0)
		if err := SaveRun(cfg, run); err != nil {
			t.Fatal(err)
		}
		appendExternalEvent(p.runDir(run), "external_review.limit", map[string]any{"round": 1, "feedback": 1}, false)
		_, err := callExternalRounds(t, context.Background(), p, run, wt, reviewer, []source.PullRequestFeedback{roundsFeedback("pr-comment:A")}, passRequested)
		if err != nil {
			t.Fatalf("passagem legada = %v", err)
		}
		if retryCounter(engineDir, "engine") != 1 {
			t.Fatalf("engine chamado %d vez(es), esperado 1", retryCounter(engineDir, "engine"))
		}
		prompt, err := os.ReadFile(filepath.Join(promptDir, "prompt-1.txt"))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(prompt), "orientação legada") {
			t.Fatalf("prompt sem orientação:\n%s", prompt)
		}
	})

	t.Run("Delivery.Reason limite", func(t *testing.T) {
		testDir := t.TempDir()
		p, cfg, run, wt, reviewer, engineDir := newExternalRoundsFixture(t, "run-legacy-limit-delivery", 1, 0, roundsTestCounterBody(testDir))
		installExternalRoundsEngine(t, cfg, engineDir, "legacy-limit-delivery-engine", "#!/bin/sh\n"+retryCounterScript(engineDir, "engine")+
			"printf 'DECISION: NO_ACTION\\nREPLY: ok\\nITEM_REPLY: pr-comment:A | DEFENDED | ok\\nDETAILS: ok\\n'\n")
		run.ExternalReview = &ExternalReviewState{
			Rounds:          1,
			PendingDecision: []string{"pr-comment:A"},
			PendingRetry:    true,
		}
		run.Delivery = &DeliveryState{
			Status:          DeliveryStatusNeedsDecision,
			Reason:          "limite de rodadas do review externo",
			DecisionBlocker: DecisionBlockerExternal,
		}
		setGuidanceForTest(run, "orientação legada", 1, 0)
		if err := SaveRun(cfg, run); err != nil {
			t.Fatal(err)
		}
		if _, err := callExternalRounds(t, context.Background(), p, run, wt, reviewer, []source.PullRequestFeedback{roundsFeedback("pr-comment:A")}, passRequested); err != nil {
			t.Fatalf("passagem legada = %v", err)
		}
		if retryCounter(engineDir, "engine") != 1 {
			t.Fatalf("engine chamado %d vez(es), esperado 1", retryCounter(engineDir, "engine"))
		}
	})
}

func TestExternalReviewLegacyNoActionBrakeAfterGuideCallsEngine(t *testing.T) {
	testDir := t.TempDir()
	promptDir := t.TempDir()
	p, cfg, run, wt, reviewer, engineDir := newExternalRoundsFixture(t, "run-legacy-noaction-brake", 3, 0, roundsTestCounterBody(testDir))
	installPromptRecordingEngine(t, cfg, engineDir, "legacy-brake-engine", promptDir,
		"printf 'DECISION: NO_ACTION\\nREPLY: ok\\nITEM_REPLY: pr-comment:A | DEFENDED | ok\\nDETAILS: ok\\n'\n")
	run.ExternalReview = &ExternalReviewState{
		Rounds:          1,
		PendingDecision: []string{"pr-comment:A"},
		LastDecision:    "NO_ACTION",
		NoProgress:      map[string]int{"pr-comment:A": 3},
	}
	run.Delivery = &DeliveryState{
		Status:          DeliveryStatusNeedsDecision,
		Reason:          externalDecisionPendingReason,
		DecisionBlocker: DecisionBlockerExternal,
	}
	if err := SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	// Histórico verificável sem conflito para permitir a inferência do freio NO_ACTION.
	writeEventsFile(t, p.runDir(run), `{"name":"guidance.recorded"}`)
	// Sequência do Guide: normaliza motivos antes de zerar NoProgress e ativar PendingRetry.
	decisionIDs, limitIDs := NormalizeExternalPendingDecisionReasons(run, p.runDir(run), 3)
	if len(decisionIDs) != 0 || len(limitIDs) != 1 || limitIDs[0] != "pr-comment:A" {
		t.Fatalf("normalização = decision=%v limit=%v", decisionIDs, limitIDs)
	}
	if got := run.ExternalReview.PendingDecisionReasons["pr-comment:A"]; got != PendingDecisionReasonLimit {
		t.Fatalf("motivo normalizado = %q; esperado limit", got)
	}
	run.ExternalReview.NoProgress = nil
	run.ExternalReview.PendingRetry = true
	setGuidanceForTest(run, "orientação pós-freio", 1, 0)
	if _, err := callExternalRounds(t, context.Background(), p, run, wt, reviewer, []source.PullRequestFeedback{roundsFeedback("pr-comment:A")}, passRequested); err != nil {
		t.Fatalf("passagem após freio = %v", err)
	}
	if retryCounter(engineDir, "engine") != 1 {
		t.Fatalf("engine chamado %d vez(es), esperado 1", retryCounter(engineDir, "engine"))
	}
	prompt, err := os.ReadFile(filepath.Join(promptDir, "prompt-1.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(prompt), "orientação pós-freio") {
		t.Fatalf("prompt sem orientação:\n%s", prompt)
	}
}

func TestExternalReviewLegacyConflictStillWaitsAfterGuide(t *testing.T) {
	for name, mutate := range map[string]func(run *RunState, dir string){
		"LastDecision": func(run *RunState, _ string) { run.ExternalReview.LastDecision = "CONFLICT" },
		"evento conflict": func(_ *RunState, dir string) {
			writeEventsFile(t, dir, `{"name":"external_review.conflict"}`)
		},
		"ambíguo": func(*RunState, string) {},
	} {
		t.Run(name, func(t *testing.T) {
			testDir := t.TempDir()
			p, cfg, run, wt, reviewer, engineDir := newExternalRoundsFixture(t, "run-legacy-conflict-"+SanitizeCheckName(name), 3, 0, roundsTestCounterBody(testDir))
			installExternalRoundsEngine(t, cfg, engineDir, "unused-legacy-conflict", "#!/bin/sh\nexit 0\n")
			run.ExternalReview = &ExternalReviewState{
				Rounds:          1,
				PendingDecision: []string{"pr-comment:A"},
				PendingRetry:    true,
			}
			mutate(run, p.runDir(run))
			setGuidanceForTest(run, "orientação nova", 1, 0)
			if err := SaveRun(cfg, run); err != nil {
				t.Fatal(err)
			}
			_, err := callExternalRounds(t, context.Background(), p, run, wt, reviewer, []source.PullRequestFeedback{roundsFeedback("pr-comment:A")}, passRequested)
			if !errors.Is(err, ErrDeliveryPending) {
				t.Fatalf("err = %v; esperado ErrDeliveryPending", err)
			}
			if retryCounter(engineDir, "engine") != 0 {
				t.Fatalf("engine chamado %d vez(es), esperado 0", retryCounter(engineDir, "engine"))
			}
			assertIDs(t, run.ExternalReview.PendingDecision, []string{"pr-comment:A"})
		})
	}
}

func TestExternalReviewMixedPendingBlocksAndCitesDecisionIDs(t *testing.T) {
	testDir := t.TempDir()
	p, cfg, run, wt, reviewer, engineDir := newExternalRoundsFixture(t, "run-mixed-pending", 1, 0, roundsTestCounterBody(testDir))
	installExternalRoundsEngine(t, cfg, engineDir, "unused-mixed", "#!/bin/sh\nexit 0\n")
	run.ExternalReview = &ExternalReviewState{
		Rounds:                 1,
		PendingDecision:        []string{"review:A", "review:B"},
		PendingDecisionReasons: map[string]string{"review:A": PendingDecisionReasonDecision, "review:B": PendingDecisionReasonLimit},
		PendingRetry:           true,
	}
	setGuidanceForTest(run, "orientação", 1, 0)
	if err := SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	feedback := []source.PullRequestFeedback{roundsFeedback("review:A"), roundsFeedback("review:B")}
	_, err := callExternalRounds(t, context.Background(), p, run, wt, reviewer, feedback, passRequested)
	if !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("err = %v; esperado ErrDeliveryPending", err)
	}
	if !strings.Contains(err.Error(), "aiw_review_decision") || !strings.Contains(err.Error(), "review:A") ||
		strings.Contains(err.Error(), "review:B") {
		t.Fatalf("mensagem mista = %v; deveria citar só review:A", err)
	}
	if retryCounter(engineDir, "engine") != 0 {
		t.Fatalf("engine chamado %d vez(es), esperado 0", retryCounter(engineDir, "engine"))
	}
	assertIDs(t, run.ExternalReview.PendingDecision, []string{"review:A", "review:B"})
}

func TestExternalReviewTriageFixedPreservesDecisionReasonUnderStructuralBypass(t *testing.T) {
	testDir := t.TempDir()
	p, cfg, run, wt, reviewer, engineDir := newExternalRoundsFixture(t, "run-triage-preserve", 1, 0, roundsTestCounterBody(testDir))
	installExternalRoundsEngine(t, cfg, engineDir, "triage-preserve-engine", "#!/bin/sh\n"+retryCounterScript(engineDir, "engine")+
		"printf 'DECISION: FIXED\\nDETAILS: correção necessária\\n'\n")
	run.Delivery = &DeliveryState{Status: DeliveryStatusNeedsDecision, DecisionBlocker: DecisionBlockerCI, Reason: "check falhou"}
	run.ExternalReview = &ExternalReviewState{
		Rounds:                 1,
		PendingDecision:        []string{"review:A", "review:B"},
		PendingDecisionReasons: map[string]string{"review:A": PendingDecisionReasonDecision, "review:B": PendingDecisionReasonLimit},
	}
	if err := SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	feedback := []source.PullRequestFeedback{roundsFeedback("review:A"), roundsFeedback("review:B"), roundsFeedback("review:C")}
	_, err := callExternalRounds(t, context.Background(), p, run, wt, reviewer, feedback, passRequested)
	if !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("triagem = %v; esperado ErrDeliveryPending", err)
	}
	if retryCounter(engineDir, "engine") != 1 {
		t.Fatalf("engine chamado %d vez(es), esperado 1", retryCounter(engineDir, "engine"))
	}
	got := run.ExternalReview.PendingDecisionReasons
	if got["review:A"] != PendingDecisionReasonDecision || got["review:B"] != PendingDecisionReasonLimit || got["review:C"] != PendingDecisionReasonLimit {
		t.Fatalf("reasons após triagem = %+v", got)
	}
	// Nova orientação libera só os de limite; A (decision) continua bloqueando.
	setGuidanceForTest(run, "orientação nova", 1, 0)
	run.ExternalReview.PendingRetry = true
	_, err = callExternalRounds(t, context.Background(), p, run, wt, reviewer, feedback, passRequested)
	if !errors.Is(err, ErrDeliveryPending) || !strings.Contains(err.Error(), "review:A") || strings.Contains(err.Error(), "review:B") {
		t.Fatalf("segundo bloqueio = %v; esperado citar só review:A", err)
	}
	if retryCounter(engineDir, "engine") != 1 {
		t.Fatalf("engine chamado %d vez(es), esperado 1", retryCounter(engineDir, "engine"))
	}
}

func TestExternalReviewExhaustedGuidanceStopsAtNewLimit(t *testing.T) {
	testDir := t.TempDir()
	p, cfg, run, wt, reviewer, engineDir := newExternalRoundsFixture(t, "run-exhausted-guidance", 1, 0, roundsTestCounterBody(testDir))
	installExternalRoundsEngine(t, cfg, engineDir, "exhausted-engine", "#!/bin/sh\n"+retryCounterScript(engineDir, "engine")+
		"printf 'fix guiado\\n' >> external-fix.txt\n"+
		"printf 'DECISION: FIXED\\nCOMMIT: fix(review): guia\\nREPLY: ok\\nDETAILS: ok\\n'\n")
	run.ExternalReview = &ExternalReviewState{
		Rounds:                 1,
		PendingDecision:        []string{"pr-comment:A"},
		PendingDecisionReasons: map[string]string{"pr-comment:A": PendingDecisionReasonLimit},
		PendingRetry:           true,
	}
	setGuidanceForTest(run, "guia", 1, 0)
	if err := SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	feedback := []source.PullRequestFeedback{roundsFeedback("pr-comment:A")}
	outcome, err := callExternalRounds(t, context.Background(), p, run, wt, reviewer, feedback, passRequested)
	if err != nil || !outcome.Fixed {
		t.Fatalf("rodada guiada = %+v, %v", outcome, err)
	}
	if retryCounter(engineDir, "engine") != 1 {
		t.Fatalf("engine chamado %d vez(es), esperado 1", retryCounter(engineDir, "engine"))
	}
	if run.ExternalReview.Rounds != 2 {
		t.Fatalf("Rounds = %d; esperado 2", run.ExternalReview.Rounds)
	}
	// A não teve ITEM_REPLY reconhecido: segue retido pelo limite, mas o saldo
	// guiado acabou; nova passagem não chama engine.
	assertIDs(t, run.ExternalReview.PendingDecision, []string{"pr-comment:A"})
	_, err = callExternalRounds(t, context.Background(), p, run, wt, reviewer, feedback, passRequested)
	if !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("novo limite = %v; esperado ErrDeliveryPending", err)
	}
	if retryCounter(engineDir, "engine") != 1 {
		t.Fatalf("engine chamado %d vez(es) no saldo esgotado, esperado 1", retryCounter(engineDir, "engine"))
	}
}

func TestHoldLimitGuidanceAllowsPeriodicPass(t *testing.T) {
	f := newHoldFixture(t, MergeModeManual, "run-hold-limit-guide")
	f.cfg.Delivery.MaxFixRounds = 5
	run := f.reload(t)
	run.Delivery.Status = DeliveryStatusNeedsDecision
	run.Delivery.Reason = "limite de rodadas do review externo"
	run.Delivery.DecisionBlocker = DecisionBlockerExternal
	run.ExternalReview = &ExternalReviewState{
		Rounds:                 1,
		AnalysisSeq:            1,
		PendingDecision:        []string{"review:R1"},
		PendingDecisionReasons: map[string]string{"review:R1": PendingDecisionReasonLimit},
		PendingRetry:           true,
	}
	setGuidanceForTest(run, "guia periódico", 1, 0)
	if err := SaveRun(f.cfg, run); err != nil {
		t.Fatal(err)
	}
	f.reviewer.review.Feedback = []source.PullRequestFeedback{reviewItem("review:R1")}
	f.verdict(t, "DECISION: NO_ACTION", "ITEM_REPLY: review:R1 | DEFENDED | ok")
	f.poll(t)
	if f.calls(t) != 1 {
		t.Fatalf("engine chamado %d vez(es), esperado 1", f.calls(t))
	}
	loaded := f.reload(t)
	if len(loaded.ExternalReview.PendingDecision) != 0 {
		t.Fatalf("PendingDecision = %v; esperado vazio", loaded.ExternalReview.PendingDecision)
	}
}

func TestHoldLimitWithoutGuidanceAndDecisionWithGuidanceRemainBlocked(t *testing.T) {
	for _, tc := range []struct {
		name    string
		reason  string
		guide   bool
		blocked bool
	}{
		{"limite sem orientação", PendingDecisionReasonLimit, false, true},
		{"decisão com orientação", PendingDecisionReasonDecision, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newHoldFixture(t, MergeModeManual, "run-hold-blocked-"+SanitizeCheckName(tc.name))
			f.cfg.Delivery.MaxFixRounds = 1
			run := f.reload(t)
			run.Delivery.Status = DeliveryStatusNeedsDecision
			run.Delivery.Reason = externalDecisionPendingReason
			run.Delivery.DecisionBlocker = DecisionBlockerExternal
			run.ExternalReview = &ExternalReviewState{
				Rounds:                 1,
				PendingDecision:        []string{"review:R1"},
				PendingDecisionReasons: map[string]string{"review:R1": tc.reason},
				PendingRetry:           tc.guide,
			}
			if tc.guide {
				setGuidanceForTest(run, "guia", 1, 0)
			}
			if err := SaveRun(f.cfg, run); err != nil {
				t.Fatal(err)
			}
			f.reviewer.review.Feedback = []source.PullRequestFeedback{reviewItem("review:R1")}
			result := f.poll(t)
			assertHoldReason(t, result)
			if f.calls(t) != 0 {
				t.Fatalf("engine chamado %d vez(es), esperado 0", f.calls(t))
			}
			loaded := f.reload(t)
			assertIDs(t, loaded.ExternalReview.PendingDecision, []string{"review:R1"})
			if loaded.ExternalReview.PendingDecisionReasons["review:R1"] != tc.reason {
				t.Fatalf("motivo alterado: %+v", loaded.ExternalReview.PendingDecisionReasons)
			}
		})
	}
}

func TestHoldReadyGuardConsidersPendingGuidanceRelease(t *testing.T) {
	for _, tc := range []struct {
		name       string
		reason     string
		guide      bool
		wantResult string
	}{
		{"limite liberado arma auto-merge", PendingDecisionReasonLimit, true, DeliveryPollAutoMerge},
		{"limite sem orientação segura", PendingDecisionReasonLimit, false, DeliveryPollNeedsDecision},
		{"decisão com orientação segura", PendingDecisionReasonDecision, true, DeliveryPollNeedsDecision},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newHoldFixture(t, MergeModeDelegated, "run-hold-ready-"+SanitizeCheckName(tc.name))
			f.cfg.Delivery.MaxFixRounds = 5
			f.cfg.Delivery.ExternalReview = "ignore"
			run := f.reload(t)
			run.Delivery.Status = DeliveryStatusNeedsDecision
			run.Delivery.Reason = "limite de rodadas do review externo"
			run.Delivery.DecisionBlocker = DecisionBlockerExternal
			run.ExternalReview = &ExternalReviewState{
				Rounds:                 1,
				PendingDecision:        []string{"review:R1"},
				PendingDecisionReasons: map[string]string{"review:R1": tc.reason},
				PendingRetry:           tc.guide,
			}
			if tc.guide {
				setGuidanceForTest(run, "guia", 1, 0)
			}
			if err := SaveRun(f.cfg, run); err != nil {
				t.Fatal(err)
			}
			result := f.poll(t)
			if result.Result != tc.wantResult {
				t.Fatalf("resultado = %+v; esperado %s", result, tc.wantResult)
			}
			if tc.wantResult == DeliveryPollNeedsDecision {
				f.assertNotArmed(t)
			} else {
				f.assertArmed(t)
			}
		})
	}
}

func TestNormalizeExternalPendingDecisionReasonsPersistsLimit(t *testing.T) {
	t.Parallel()
	run := &RunState{
		ID: "run-normalize",
		ExternalReview: &ExternalReviewState{
			LastDecision:           "NO_ACTION",
			NoProgress:             map[string]int{"B": 1},
			PendingDecision:        []string{"A", "B"},
			PendingDecisionReasons: map[string]string{"A": PendingDecisionReasonDecision, "ORPHAN": PendingDecisionReasonLimit},
		},
	}
	dir := t.TempDir()
	writeEventsFile(t, dir, `{"name":"guidance.recorded"}`)
	decisionIDs, limitIDs := NormalizeExternalPendingDecisionReasons(run, dir, 1)
	assertIDs(t, decisionIDs, []string{"A"})
	assertIDs(t, limitIDs, []string{"B"})
	if got := run.ExternalReview.PendingDecisionReasons; len(got) != 2 ||
		got["A"] != PendingDecisionReasonDecision || got["B"] != PendingDecisionReasonLimit {
		t.Fatalf("reasons = %+v; esperado A=decision e B=limit", got)
	}
	assertIDs(t, run.ExternalReview.PendingDecision, []string{"A", "B"})
}
