package pipeline

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/source"
	"github.com/donwellus/aiw/internal/telemetry"
	"github.com/donwellus/aiw/internal/worktree"
)

func newExternalRoundsFixture(t *testing.T, runID string, maxFixRounds, maxTestRetries int, testBody string) (*Pipeline, *config.Config, *RunState, *worktree.Worktree, *retryRecordingReviewer, string) {
	t.Helper()
	p, cfg, run, wt, reviewer, state, _ := externalRetryFixture(t, runID, maxTestRetries, testBody)
	cfg.Delivery.MaxFixRounds = maxFixRounds
	return p, cfg, run, wt, reviewer, state
}

func installExternalRoundsEngine(t *testing.T, cfg *config.Config, stateDir, name, body string) {
	t.Helper()
	script := writeRetryScript(t, stateDir, name+".sh", body)
	cfg.Engines[name] = config.EngineConfig{Driver: "exec", Command: []string{script}}
	cfg.Stages = map[string]config.StageConfig{"correct": {Engine: name}}
}

func callExternalRounds(t *testing.T, ctx context.Context, p *Pipeline, run *RunState, wt *worktree.Worktree, reviewer source.PullRequestReviewer, feedback []source.PullRequestFeedback, origin passOrigin) (externalReviewOutcome, error) {
	t.Helper()
	trace := p.Telemetry.Start(ctx, telemetry.TraceInfo{ID: run.ID, Name: "test.external-rounds"})
	outcome, err := p.handleExternalReview(ctx, run, trace, wt, reviewer, source.PullRequest{URL: run.PRURL}, externalReviewRequest{Feedback: feedback, Origin: origin, FeedbackComplete: true}, 0)
	trace.End(nil, err)
	return outcome, err
}

func roundsFeedback(id string) source.PullRequestFeedback {
	return source.PullRequestFeedback{ID: id, Kind: "comment", Author: "ana", Body: "ponto " + id}
}

func roundsTestCounterBody(dir string) string {
	return fmt.Sprintf("#!/bin/sh\n%s\nexit 0\n", retryCounterScript(dir, "tests"))
}

func TestExternalReviewNoActionDoesNotConsumeRound(t *testing.T) {
	t.Run("A com ITEM_REPLY reconhecido", func(t *testing.T) {
		testDir := t.TempDir()
		p, cfg, run, wt, reviewer, engineDir := newExternalRoundsFixture(t, "run-196-noaction-a", 1, 0, roundsTestCounterBody(testDir))
		body := "#!/bin/sh\n" + retryCounterScript(engineDir, "engine") + `if [ "$n" -eq 1 ]; then
  printf 'DECISION: NO_ACTION\nREPLY: ok\nITEM_REPLY: pr-comment:A | DEFENDED | ok\nDETAILS: analise 1\n'
else
  printf 'fix externo\n' >> external-fix.txt
  printf 'DECISION: FIXED\nCOMMIT: fix(review): ajuste b\nREPLY: corrigido\nITEM_REPLY: pr-comment:B | FIXED | ok\nDETAILS: analise 2\n'
fi
`
		installExternalRoundsEngine(t, cfg, engineDir, "rounds-engine", body)
		outcome, err := callExternalRounds(t, context.Background(), p, run, wt, reviewer, []source.PullRequestFeedback{roundsFeedback("pr-comment:A")}, passRequested)
		if err != nil || !outcome.Handled || outcome.Fixed {
			t.Fatalf("primeira passagem = %+v, %v", outcome, err)
		}
		state := run.ExternalReview
		if state.Rounds != 0 || state.AnalysisSeq != 1 {
			t.Fatalf("estado = %+v; esperado Rounds=0 AnalysisSeq=1", state)
		}
		assertIDs(t, state.Processed, []string{"pr-comment:A"})
		if len(state.NoProgress) != 0 || len(state.PendingDecision) != 0 {
			t.Fatalf("estado = %+v; A reconhecido não pode ficar no freio/pendência", state)
		}
		for _, name := range []string{"external-review-feedback-round-1.md", "external-review-round-1.md"} {
			if _, err := os.Stat(filepath.Join(run.Worktree, ".aiw-run", name)); err != nil {
				t.Fatalf("%s ausente: %v", name, err)
			}
		}

		outcome, err = callExternalRounds(t, context.Background(), p, run, wt, reviewer, nil, passRequested)
		if err != nil || outcome.Handled {
			t.Fatalf("passagem sem feedback = %+v, %v", outcome, err)
		}
		if retryCounter(engineDir, "engine") != 1 {
			t.Fatalf("engine chamado %d vez(es) sem feedback novo", retryCounter(engineDir, "engine"))
		}
		if _, err := os.Stat(filepath.Join(run.Worktree, ".aiw-run", "external-review-round-2.md")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("round-2 não deveria existir: %v", err)
		}

		outcome, err = callExternalRounds(t, context.Background(), p, run, wt, reviewer, []source.PullRequestFeedback{roundsFeedback("pr-comment:B")}, passPeriodic)
		if err != nil || !outcome.Handled || !outcome.Fixed {
			t.Fatalf("passagem com B = %+v, %v", outcome, err)
		}
		loaded, err := LoadRun(cfg, run.ID)
		if err != nil {
			t.Fatal(err)
		}
		if loaded.ExternalReview.Rounds != 1 || loaded.ExternalReview.AnalysisSeq != 2 {
			t.Fatalf("estado = %+v; esperado Rounds=1 AnalysisSeq=2", loaded.ExternalReview)
		}
		assertIDs(t, loaded.ExternalReview.Processed, []string{"pr-comment:A", "pr-comment:B"})
		if got := retryCounter(testDir, "tests"); got != 1 {
			t.Fatalf("testes executados %d vez(es); esperado 1", got)
		}
		if got := strings.TrimSpace(runTestGit(t, run.Worktree, "log", "-1", "--format=%s")); got != "fix(review): ajuste b" {
			t.Fatalf("commit = %q", got)
		}
		head := strings.TrimSpace(runTestGit(t, run.Worktree, "rev-parse", "HEAD"))
		if remote, err := worktreeRemoteSHA(t, run.Repo, "origin", run.Branch); err != nil || strings.TrimSpace(remote) != head {
			t.Fatalf("remote = %q, %v; esperado %q", remote, err, head)
		}
		events := prJSONDeliveryEvents(t, cfg, run.ID)
		noAction := findPRJSONEvent(events, "external_review.no_action")
		if len(noAction) != 1 || noAction[0]["counted"] != false || noAction[0]["round"] != float64(1) {
			t.Fatalf("external_review.no_action = %+v", noAction)
		}
		fixed := findPRJSONEvent(events, "external_review.fixed")
		if len(fixed) != 1 || fixed[0]["counted"] != true || fixed[0]["round"] != float64(2) {
			t.Fatalf("external_review.fixed = %+v", fixed)
		}
	})

	t.Run("A sem ITEM_REPLY periódica com B distinto", func(t *testing.T) {
		testDir := t.TempDir()
		p, cfg, run, wt, reviewer, engineDir := newExternalRoundsFixture(t, "run-196-noaction-b-new", 1, 0, roundsTestCounterBody(testDir))
		body := "#!/bin/sh\n" + retryCounterScript(engineDir, "engine") + `if [ "$n" -eq 1 ]; then
  printf 'DECISION: NO_ACTION\nDETAILS: sem desfecho\n'
else
  printf 'fix externo\n' >> external-fix.txt
  printf 'DECISION: FIXED\nCOMMIT: fix(review): ajuste b\nREPLY: corrigido\nITEM_REPLY: pr-comment:B | FIXED | ok\nDETAILS: analise 2\n'
fi
`
		installExternalRoundsEngine(t, cfg, engineDir, "rounds-engine", body)
		outcome, err := callExternalRounds(t, context.Background(), p, run, wt, reviewer, []source.PullRequestFeedback{roundsFeedback("pr-comment:A")}, passRequested)
		if err != nil || !outcome.Handled || outcome.Fixed {
			t.Fatalf("primeira passagem = %+v, %v", outcome, err)
		}
		state := run.ExternalReview
		if state.Rounds != 0 || state.AnalysisSeq != 1 || state.NoProgress["pr-comment:A"] != 1 {
			t.Fatalf("estado = %+v; esperado Rounds=0 AnalysisSeq=1 NoProgress[A]=1", state)
		}
		if len(state.Processed) != 0 {
			t.Fatalf("Processed = %+v; A sem ITEM_REPLY não pode ser processado", state.Processed)
		}
		assertIDs(t, state.PendingDecision, []string{"pr-comment:A"})

		outcome, err = callExternalRounds(t, context.Background(), p, run, wt, reviewer, []source.PullRequestFeedback{roundsFeedback("pr-comment:A"), roundsFeedback("pr-comment:B")}, passPeriodic)
		if !errors.Is(err, ErrDeliveryPending) || !strings.Contains(err.Error(), externalDecisionPendingReason) || !outcome.Handled {
			t.Fatalf("passagem com B = %+v, %v; esperado pendência de decisão humana", outcome, err)
		}
		loaded, err := LoadRun(cfg, run.ID)
		if err != nil {
			t.Fatal(err)
		}
		if loaded.ExternalReview.Rounds != 0 || loaded.ExternalReview.AnalysisSeq != 1 {
			t.Fatalf("estado = %+v; esperado Rounds=0 AnalysisSeq=1 (pending_decision bloqueia reanálise)", loaded.ExternalReview)
		}
		if len(loaded.ExternalReview.Processed) != 0 {
			t.Fatalf("Processed = %+v; pending_decision não pode processar item novo", loaded.ExternalReview.Processed)
		}
		assertIDs(t, loaded.ExternalReview.PendingDecision, []string{"pr-comment:A"})
		if got := retryCounter(engineDir, "engine"); got != 1 {
			t.Fatalf("engine chamado %d vez(es); esperado 1", got)
		}
		if got := retryCounter(testDir, "tests"); got != 0 {
			t.Fatalf("testes executados %d vez(es); esperado 0", got)
		}
	})

	t.Run("A sem ITEM_REPLY forçada só com A", func(t *testing.T) {
		testDir := t.TempDir()
		p, cfg, run, wt, reviewer, engineDir := newExternalRoundsFixture(t, "run-196-noaction-b-forced", 1, 0, roundsTestCounterBody(testDir))
		body := "#!/bin/sh\n" + retryCounterScript(engineDir, "engine") + `if [ "$n" -eq 1 ]; then
  printf 'DECISION: NO_ACTION\nDETAILS: sem desfecho\n'
else
  printf 'fix externo\n' >> external-fix.txt
  printf 'DECISION: FIXED\nCOMMIT: fix(review): ajuste a\nREPLY: corrigido\nITEM_REPLY: pr-comment:A | FIXED | ok\nDETAILS: analise 2\n'
fi
`
		installExternalRoundsEngine(t, cfg, engineDir, "rounds-engine", body)
		if _, err := callExternalRounds(t, context.Background(), p, run, wt, reviewer, []source.PullRequestFeedback{roundsFeedback("pr-comment:A")}, passRequested); err != nil {
			t.Fatal(err)
		}
		if state := run.ExternalReview; state.Rounds != 0 || state.AnalysisSeq != 1 || state.NoProgress["pr-comment:A"] != 1 {
			t.Fatalf("estado = %+v", state)
		}
		assertIDs(t, run.ExternalReview.PendingDecision, []string{"pr-comment:A"})

		// O teto de NoProgress só curto-circuita a passagem periódica; não
		// incrementa Rounds, não bloqueia feedback novo nem passagem forçada
		// com Rounds < maxRounds.
		_, err := callExternalRounds(t, context.Background(), p, run, wt, reviewer, []source.PullRequestFeedback{roundsFeedback("pr-comment:A")}, passPeriodic)
		if !errors.Is(err, ErrDeliveryPending) || !strings.Contains(err.Error(), externalDecisionPendingReason) {
			t.Fatalf("periódica só com A = %v; esperado pendência de decisão humana", err)
		}
		if retryCounter(engineDir, "engine") != 1 {
			t.Fatalf("engine chamado %d vez(es) na periódica curto-circuitada", retryCounter(engineDir, "engine"))
		}
		if _, err := os.Stat(filepath.Join(run.Worktree, ".aiw-run", "external-review-round-2.md")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("round-2 não deveria existir após curto-circuito: %v", err)
		}

		// Com pending_decision preenchido, nem a passagem forçada reanalisa.
		outcome, err := callExternalRounds(t, context.Background(), p, run, wt, reviewer, []source.PullRequestFeedback{roundsFeedback("pr-comment:A")}, passRequested)
		if !errors.Is(err, ErrDeliveryPending) || !strings.Contains(err.Error(), externalDecisionPendingReason) || !outcome.Handled {
			t.Fatalf("forçada só com A = %+v, %v; esperado pendência de decisão humana", outcome, err)
		}
		loaded, err := LoadRun(cfg, run.ID)
		if err != nil {
			t.Fatal(err)
		}
		if loaded.ExternalReview.Rounds != 0 || loaded.ExternalReview.AnalysisSeq != 1 {
			t.Fatalf("estado = %+v; esperado Rounds=0 AnalysisSeq=1", loaded.ExternalReview)
		}
		if len(loaded.ExternalReview.Processed) != 0 {
			t.Fatalf("Processed = %+v; esperado vazio", loaded.ExternalReview.Processed)
		}
		if loaded.ExternalReview.NoProgress["pr-comment:A"] != 1 {
			t.Fatalf("NoProgress = %+v; esperado A=1", loaded.ExternalReview.NoProgress)
		}
		assertIDs(t, loaded.ExternalReview.PendingDecision, []string{"pr-comment:A"})
		if got := retryCounter(engineDir, "engine"); got != 1 {
			t.Fatalf("engine chamado %d vez(es); esperado 1", got)
		}
		if got := retryCounter(testDir, "tests"); got != 0 {
			t.Fatalf("testes executados %d vez(es); esperado 0", got)
		}
	})
}

func TestExternalReviewConflictPreservesRoundsAndWorktree(t *testing.T) {
	for _, decision := range []string{"CONFLICT", "NEEDS_CLARIFICATION"} {
		t.Run(decision, func(t *testing.T) {
			p, cfg, run, wt, reviewer, engineDir := newExternalRoundsFixture(t, "run-196-conflict-"+decision, 3, 0, roundsTestCounterBody(t.TempDir()))
			run.ExternalReview = &ExternalReviewState{Rounds: 1}
			if err := SaveRun(cfg, run); err != nil {
				t.Fatal(err)
			}
			expectedSeq := p.externalNextAnalysisSeq(run, run.ExternalReview)
			initialHead := strings.TrimSpace(runTestGit(t, run.Worktree, "rev-parse", "HEAD"))
			remoteBefore, err := worktreeRemoteSHA(t, run.Repo, "origin", run.Branch)
			if err != nil {
				t.Fatal(err)
			}
			body := "#!/bin/sh\n" + retryCounterScript(engineDir, "engine") + `printf 'alterado pelo engine\n' > worktree-change.txt
printf 'DECISION: ` + decision + `\nREPLY: conflito\nDETAILS: muda a spec\n'
`
			installExternalRoundsEngine(t, cfg, engineDir, "rounds-engine", body)
			_, err = callExternalRounds(t, context.Background(), p, run, wt, reviewer, []source.PullRequestFeedback{roundsFeedback("pr-comment:A")}, passRequested)
			if !errors.Is(err, ErrDeliveryPending) {
				t.Fatalf("err = %v; esperado ErrDeliveryPending", err)
			}
			loaded, err := LoadRun(cfg, run.ID)
			if err != nil {
				t.Fatal(err)
			}
			if loaded.ExternalReview.Rounds != 1 {
				t.Fatalf("Rounds = %d; conflito não pode consumir rodada", loaded.ExternalReview.Rounds)
			}
			if loaded.ExternalReview.AnalysisSeq != expectedSeq {
				t.Fatalf("AnalysisSeq = %d; esperado %d", loaded.ExternalReview.AnalysisSeq, expectedSeq)
			}
			if _, err := os.Stat(filepath.Join(run.Worktree, "worktree-change.txt")); err != nil {
				t.Fatalf("alteração do engine deveria ser preservada para decisão humana: %v", err)
			}
			if head := strings.TrimSpace(runTestGit(t, run.Worktree, "rev-parse", "HEAD")); head != initialHead {
				t.Fatalf("HEAD mudou: %s -> %s", initialHead, head)
			}
			remoteAfter, err := worktreeRemoteSHA(t, run.Repo, "origin", run.Branch)
			if err != nil {
				t.Fatal(err)
			}
			if strings.TrimSpace(remoteAfter) != strings.TrimSpace(remoteBefore) {
				t.Fatalf("remote mudou: %q -> %q", remoteBefore, remoteAfter)
			}
			assertIDs(t, loaded.ExternalReview.PendingDecision, []string{"pr-comment:A"})
			if _, err := os.Stat(filepath.Join(run.Worktree, ".aiw-run", "external-review-conflict.md")); err != nil {
				t.Fatalf("external-review-conflict.md ausente: %v", err)
			}
			events := findPRJSONEvent(prJSONDeliveryEvents(t, cfg, run.ID), "external_review.conflict")
			if len(events) != 1 || events[0]["counted"] != false || events[0]["round"] != float64(expectedSeq) || events[0]["decision"] != decision {
				t.Fatalf("external_review.conflict = %+v", events)
			}
		})
	}
}

func TestExternalReviewFixedConsumesExactlyOneRound(t *testing.T) {
	testDir := t.TempDir()
	p, cfg, run, wt, reviewer, engineDir := newExternalRoundsFixture(t, "run-196-fixed-once", 3, 0, roundsTestCounterBody(testDir))
	body := "#!/bin/sh\n" + retryCounterScript(engineDir, "engine") + `printf 'fix externo\n' >> external-fix.txt
printf 'DECISION: FIXED\nCOMMIT: fix(review): ajuste\nREPLY: corrigido\nITEM_REPLY: pr-comment:A | FIXED | ok\nDETAILS: aplicado\n'
`
	installExternalRoundsEngine(t, cfg, engineDir, "rounds-engine", body)
	outcome, err := callExternalRounds(t, context.Background(), p, run, wt, reviewer, []source.PullRequestFeedback{roundsFeedback("pr-comment:A")}, passRequested)
	if err != nil || !outcome.Handled || !outcome.Fixed {
		t.Fatalf("FIXED = %+v, %v", outcome, err)
	}
	loaded, err := LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.ExternalReview.Rounds != 1 || loaded.ExternalReview.AnalysisSeq != 1 {
		t.Fatalf("estado = %+v; esperado Rounds=1 AnalysisSeq=1", loaded.ExternalReview)
	}
	if retryCounter(engineDir, "engine") != 1 || retryCounter(testDir, "tests") != 1 {
		t.Fatalf("engine=%d testes=%d; esperado 1 e 1", retryCounter(engineDir, "engine"), retryCounter(testDir, "tests"))
	}
	head := strings.TrimSpace(runTestGit(t, run.Worktree, "rev-parse", "HEAD"))
	if got := strings.TrimSpace(runTestGit(t, run.Worktree, "log", "-1", "--format=%s")); got != "fix(review): ajuste" {
		t.Fatalf("commit = %q", got)
	}
	if remote, err := worktreeRemoteSHA(t, run.Repo, "origin", run.Branch); err != nil || strings.TrimSpace(remote) != head {
		t.Fatalf("remote = %q, %v; esperado %q", remote, err, head)
	}
	events := prJSONDeliveryEvents(t, cfg, run.ID)
	fixed := findPRJSONEvent(events, "external_review.fixed")
	if len(fixed) != 1 || fixed[0]["counted"] != true || fixed[0]["round"] != float64(1) || fixed[0]["feedback"] != float64(1) {
		t.Fatalf("external_review.fixed = %+v", fixed)
	}
	rereview := rereviewEvents(t, cfg, run.ID)
	if len(rereview) != 1 || rereview[0]["counted"] != true || rereview[0]["round"] != float64(1) {
		t.Fatalf("external_review.rereview = %+v", rereview)
	}
}

func TestExternalReviewCorrectionFailureConsumesOneRound(t *testing.T) {
	cases := []struct {
		name        string
		maxRetries  int
		testBody    string
		scriptBody  func(engineDir string) string
		changeWT    bool
		failRemote  bool
		wantBlocked bool
	}{
		{
			name: "erro de engine",
			scriptBody: func(engineDir string) string {
				return "#!/bin/sh\n" + retryCounterScript(engineDir, "engine") + "mkdir -p .aiw-run\nprintf 'saida parcial\\n' >> .aiw-run/external-review-round-1.md\necho 'falha de engine' >&2\nexit 1\n"
			},
		},
		{
			name:        "testes vermelhos",
			testBody:    "#!/bin/sh\nexit 1\n",
			wantBlocked: true,
			scriptBody: func(engineDir string) string {
				return "#!/bin/sh\n" + retryCounterScript(engineDir, "engine") + "printf 'fix\\n' >> external-fix.txt\nprintf 'DECISION: FIXED\\nCOMMIT: fix(review): ajuste\\nDETAILS: ok\\n'\n"
			},
		},
		{
			name: "commit sem alteração",
			scriptBody: func(engineDir string) string {
				return "#!/bin/sh\n" + retryCounterScript(engineDir, "engine") + "printf 'DECISION: FIXED\\nCOMMIT: fix(review): ajuste\\nDETAILS: ok\\n'\n"
			},
		},
		{
			name:       "falha de push",
			failRemote: true,
			scriptBody: func(engineDir string) string {
				return "#!/bin/sh\n" + retryCounterScript(engineDir, "engine") + "printf 'fix\\n' >> external-fix.txt\nprintf 'DECISION: FIXED\\nCOMMIT: fix(review): ajuste\\nDETAILS: ok\\n'\n"
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			testBody := tc.testBody
			if testBody == "" {
				testBody = "#!/bin/sh\nexit 0\n"
			}
			p, cfg, run, wt, reviewer, engineDir := newExternalRoundsFixture(t, "run-196-fail-"+SanitizeCheckName(tc.name), 3, tc.maxRetries, testBody)
			installExternalRoundsEngine(t, cfg, engineDir, "rounds-engine", tc.scriptBody(engineDir))
			initialHead := strings.TrimSpace(runTestGit(t, run.Worktree, "rev-parse", "HEAD"))
			remoteBefore, err := worktreeRemoteSHA(t, run.Repo, "origin", run.Branch)
			if err != nil {
				t.Fatal(err)
			}
			if tc.failRemote {
				wt.Remote = "remote-inexistente"
			}
			_, err = callExternalRounds(t, context.Background(), p, run, wt, reviewer, []source.PullRequestFeedback{roundsFeedback("pr-comment:A")}, passRequested)
			if err == nil || errors.Is(err, ErrPauseRequested) {
				t.Fatalf("err = %v; esperado falha não-pausa", err)
			}
			loaded, err := LoadRun(cfg, run.ID)
			if err != nil {
				t.Fatal(err)
			}
			if loaded.ExternalReview == nil || loaded.ExternalReview.Rounds != 1 || loaded.ExternalReview.AnalysisSeq != 1 {
				t.Fatalf("estado persistido = %+v; esperado Rounds=1 AnalysisSeq=1", loaded.ExternalReview)
			}
			for _, name := range []string{"external-review-feedback-round-1.md", "external-review-round-1.md"} {
				if _, err := os.Stat(filepath.Join(run.Worktree, ".aiw-run", name)); err != nil {
					t.Fatalf("%s preservado ausente: %v", name, err)
				}
			}
			blocked := filepath.Join(run.Worktree, ".aiw-run", "external-review-blocked.md")
			if tc.wantBlocked {
				if _, err := os.Stat(blocked); err != nil {
					t.Fatalf("external-review-blocked.md ausente: %v", err)
				}
			} else if _, err := os.Stat(blocked); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("external-review-blocked.md não deveria existir: %v", err)
			}
			if tc.failRemote {
				if head := strings.TrimSpace(runTestGit(t, run.Worktree, "rev-parse", "HEAD")); head == initialHead {
					t.Fatal("commit local da tentativa deveria existir antes da falha de push")
				}
				remoteAfter, err := worktreeRemoteSHA(t, run.Repo, "origin", run.Branch)
				if err != nil {
					t.Fatal(err)
				}
				if strings.TrimSpace(remoteAfter) != strings.TrimSpace(remoteBefore) {
					t.Fatalf("remote mudou: %q -> %q", remoteBefore, remoteAfter)
				}
			}
		})
	}
}

func TestExternalReviewSequentialAnalysesPreserveArtifacts(t *testing.T) {
	p, cfg, run, wt, reviewer, engineDir := newExternalRoundsFixture(t, "run-196-seq-artifacts", 3, 0, roundsTestCounterBody(t.TempDir()))
	body := "#!/bin/sh\n" + retryCounterScript(engineDir, "engine") + `if [ "$n" -eq 1 ]; then
  printf 'DECISION: NO_ACTION\nREPLY: ok\nITEM_REPLY: pr-comment:A | DEFENDED | ok\nDETAILS: analise 1\n'
else
  printf 'DECISION: NO_ACTION\nREPLY: ok\nITEM_REPLY: pr-comment:B | SKIP |\nDETAILS: analise 2\n'
fi
`
	installExternalRoundsEngine(t, cfg, engineDir, "rounds-engine", body)
	if _, err := callExternalRounds(t, context.Background(), p, run, wt, reviewer, []source.PullRequestFeedback{roundsFeedback("pr-comment:A")}, passRequested); err != nil {
		t.Fatal(err)
	}
	round1Before, err := os.ReadFile(filepath.Join(run.Worktree, ".aiw-run", "external-review-round-1.md"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := callExternalRounds(t, context.Background(), p, run, wt, reviewer, []source.PullRequestFeedback{roundsFeedback("pr-comment:B")}, passPeriodic); err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.ExternalReview.Rounds != 0 || loaded.ExternalReview.AnalysisSeq != 2 {
		t.Fatalf("estado = %+v; esperado Rounds=0 AnalysisSeq=2", loaded.ExternalReview)
	}
	assertIDs(t, loaded.ExternalReview.Processed, []string{"pr-comment:A", "pr-comment:B"})
	files := map[string]string{}
	for _, name := range []string{
		"external-review-feedback-round-1.md",
		"external-review-feedback-round-2.md",
		"external-review-round-1.md",
		"external-review-round-2.md",
	} {
		data, err := os.ReadFile(filepath.Join(run.Worktree, ".aiw-run", name))
		if err != nil {
			t.Fatalf("%s ausente: %v", name, err)
		}
		files[name] = string(data)
	}
	if files["external-review-feedback-round-1.md"] == files["external-review-feedback-round-2.md"] {
		t.Fatalf("feedback das análises 1 e 2 deveria ser distinto: %q", files["external-review-feedback-round-1.md"])
	}
	if !strings.Contains(files["external-review-feedback-round-1.md"], "pr-comment:A") || strings.Contains(files["external-review-feedback-round-1.md"], "pr-comment:B") {
		t.Fatalf("feedback round-1 sobrescrito:\n%s", files["external-review-feedback-round-1.md"])
	}
	if !strings.Contains(files["external-review-feedback-round-2.md"], "pr-comment:B") {
		t.Fatalf("feedback round-2 sem B:\n%s", files["external-review-feedback-round-2.md"])
	}
	round1After, err := os.ReadFile(filepath.Join(run.Worktree, ".aiw-run", "external-review-round-1.md"))
	if err != nil {
		t.Fatal(err)
	}
	if string(round1After) != string(round1Before) || !strings.Contains(files["external-review-round-1.md"], "analise 1") {
		t.Fatalf("round-1 foi sobrescrito:\n%s", files["external-review-round-1.md"])
	}
	if !strings.Contains(files["external-review-round-2.md"], "analise 2") {
		t.Fatalf("round-2 sem conteúdo da análise 2:\n%s", files["external-review-round-2.md"])
	}
}

func TestExternalReviewNoProgressBrake(t *testing.T) {
	t.Run("teto 2 interrompe repetição", func(t *testing.T) {
		p, cfg, run, wt, reviewer, engineDir := newExternalRoundsFixture(t, "run-196-no-progress-2", 2, 0, roundsTestCounterBody(t.TempDir()))
		body := "#!/bin/sh\n" + retryCounterScript(engineDir, "engine") + "printf 'DECISION: NO_ACTION\\nDETAILS: nada\\n'\n"
		installExternalRoundsEngine(t, cfg, engineDir, "rounds-engine", body)
		feedback := []source.PullRequestFeedback{roundsFeedback("pr-comment:A")}
		if _, err := callExternalRounds(t, context.Background(), p, run, wt, reviewer, feedback, passPeriodic); err != nil {
			t.Fatal(err)
		}
		if state := run.ExternalReview; state.NoProgress["pr-comment:A"] != 1 || len(state.PendingDecision) != 0 || state.Rounds != 0 || state.AnalysisSeq != 1 {
			t.Fatalf("passagem 1 = %+v", state)
		}
		if _, err := callExternalRounds(t, context.Background(), p, run, wt, reviewer, feedback, passPeriodic); err != nil {
			t.Fatal(err)
		}
		if state := run.ExternalReview; state.NoProgress["pr-comment:A"] != 2 || len(state.PendingDecision) != 1 || state.PendingDecision[0] != "pr-comment:A" || state.Rounds != 0 || state.AnalysisSeq != 2 {
			t.Fatalf("passagem 2 = %+v", state)
		}
		_, err := callExternalRounds(t, context.Background(), p, run, wt, reviewer, feedback, passPeriodic)
		if !errors.Is(err, ErrDeliveryPending) || !strings.Contains(err.Error(), externalDecisionPendingReason) {
			t.Fatalf("passagem 3 = %v; esperado pendência de decisão humana", err)
		}
		if retryCounter(engineDir, "engine") != 2 {
			t.Fatalf("engine chamado %d vez(es); esperado 2", retryCounter(engineDir, "engine"))
		}
		if _, err := os.Stat(filepath.Join(run.Worktree, ".aiw-run", "external-review-round-3.md")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("round-3 não deveria existir: %v", err)
		}
	})

	t.Run("teto 1 já retém na primeira passagem", func(t *testing.T) {
		p, cfg, run, wt, reviewer, engineDir := newExternalRoundsFixture(t, "run-196-no-progress-1", 1, 0, roundsTestCounterBody(t.TempDir()))
		body := "#!/bin/sh\n" + retryCounterScript(engineDir, "engine") + "printf 'DECISION: NO_ACTION\\nDETAILS: nada\\n'\n"
		installExternalRoundsEngine(t, cfg, engineDir, "rounds-engine", body)
		feedback := []source.PullRequestFeedback{roundsFeedback("pr-comment:A")}
		if _, err := callExternalRounds(t, context.Background(), p, run, wt, reviewer, feedback, passPeriodic); err != nil {
			t.Fatal(err)
		}
		if state := run.ExternalReview; state.NoProgress["pr-comment:A"] != 1 || len(state.PendingDecision) != 1 || state.Rounds != 0 || state.AnalysisSeq != 1 {
			t.Fatalf("passagem 1 = %+v", state)
		}
		_, err := callExternalRounds(t, context.Background(), p, run, wt, reviewer, feedback, passPeriodic)
		if !errors.Is(err, ErrDeliveryPending) || !strings.Contains(err.Error(), externalDecisionPendingReason) {
			t.Fatalf("passagem 2 = %v; esperado pendência de decisão humana", err)
		}
		if retryCounter(engineDir, "engine") != 1 {
			t.Fatalf("engine chamado %d vez(es); esperado 1", retryCounter(engineDir, "engine"))
		}
	})

	t.Run("ITEM_REPLY reconhecido remove NoProgress", func(t *testing.T) {
		p, cfg, run, wt, reviewer, engineDir := newExternalRoundsFixture(t, "run-196-no-progress-clear", 2, 0, roundsTestCounterBody(t.TempDir()))
		body := "#!/bin/sh\n" + retryCounterScript(engineDir, "engine") + `if [ "$n" -eq 1 ]; then
  printf 'DECISION: NO_ACTION\nDETAILS: nada\n'
else
  printf 'DECISION: NO_ACTION\nREPLY: ok\nITEM_REPLY: pr-comment:A | DEFENDED | ok\nDETAILS: resolvido\n'
fi
`
		installExternalRoundsEngine(t, cfg, engineDir, "rounds-engine", body)
		feedback := []source.PullRequestFeedback{roundsFeedback("pr-comment:A")}
		if _, err := callExternalRounds(t, context.Background(), p, run, wt, reviewer, feedback, passPeriodic); err != nil {
			t.Fatal(err)
		}
		if state := run.ExternalReview; state.NoProgress["pr-comment:A"] != 1 {
			t.Fatalf("NoProgress = %+v", state.NoProgress)
		}
		if _, err := callExternalRounds(t, context.Background(), p, run, wt, reviewer, feedback, passRequested); err != nil {
			t.Fatal(err)
		}
		loaded, err := LoadRun(cfg, run.ID)
		if err != nil {
			t.Fatal(err)
		}
		if len(loaded.ExternalReview.NoProgress) != 0 || len(loaded.ExternalReview.PendingDecision) != 0 {
			t.Fatalf("estado = %+v; NoProgress/PendingDecision deveriam sumir", loaded.ExternalReview)
		}
		assertIDs(t, loaded.ExternalReview.Processed, []string{"pr-comment:A"})
		if loaded.ExternalReview.Rounds != 0 || loaded.ExternalReview.AnalysisSeq != 2 {
			t.Fatalf("estado = %+v; esperado Rounds=0 AnalysisSeq=2", loaded.ExternalReview)
		}
	})

	t.Run("forçada mantém pending_decision sem reanalisar", func(t *testing.T) {
		p, cfg, run, wt, reviewer, engineDir := newExternalRoundsFixture(t, "run-196-no-progress-forced", 1, 0, roundsTestCounterBody(t.TempDir()))
		body := "#!/bin/sh\n" + retryCounterScript(engineDir, "engine") + `if [ "$n" -eq 1 ]; then
  printf 'DECISION: NO_ACTION\nDETAILS: nada\n'
else
  printf 'DECISION: NO_ACTION\nREPLY: ok\nITEM_REPLY: pr-comment:A | DEFENDED | ok\nDETAILS: resolvido\n'
fi
`
		installExternalRoundsEngine(t, cfg, engineDir, "rounds-engine", body)
		feedback := []source.PullRequestFeedback{roundsFeedback("pr-comment:A")}
		if _, err := callExternalRounds(t, context.Background(), p, run, wt, reviewer, feedback, passPeriodic); err != nil {
			t.Fatal(err)
		}
		if state := run.ExternalReview; len(state.PendingDecision) != 1 || state.Rounds != 0 {
			t.Fatalf("estado = %+v", state)
		}
		outcome, err := callExternalRounds(t, context.Background(), p, run, wt, reviewer, feedback, passRequested)
		if !errors.Is(err, ErrDeliveryPending) || !strings.Contains(err.Error(), externalDecisionPendingReason) || !outcome.Handled {
			t.Fatalf("forçada = %+v, %v; esperado pendência de decisão humana", outcome, err)
		}
		if retryCounter(engineDir, "engine") != 1 {
			t.Fatalf("engine chamado %d vez(es); esperado 1", retryCounter(engineDir, "engine"))
		}
		loaded, err := LoadRun(cfg, run.ID)
		if err != nil {
			t.Fatal(err)
		}
		if len(loaded.ExternalReview.Processed) != 0 {
			t.Fatalf("Processed = %+v; esperado vazio", loaded.ExternalReview.Processed)
		}
		assertIDs(t, loaded.ExternalReview.PendingDecision, []string{"pr-comment:A"})
		if loaded.ExternalReview.Rounds != 0 || loaded.ExternalReview.AnalysisSeq != 1 || loaded.ExternalReview.NoProgress["pr-comment:A"] != 1 {
			t.Fatalf("estado = %+v; esperado Rounds=0 AnalysisSeq=1 NoProgress[A]=1", loaded.ExternalReview)
		}
	})
}

func TestExternalReviewTriageAtLimit(t *testing.T) {
	t.Run("NO_ACTION com ITEM_REPLY", func(t *testing.T) {
		testDir := t.TempDir()
		p, cfg, run, wt, reviewer, engineDir := newExternalRoundsFixture(t, "run-196-triage-noaction", 2, 0, roundsTestCounterBody(testDir))
		run.ExternalReview = &ExternalReviewState{Rounds: 2}
		if err := SaveRun(cfg, run); err != nil {
			t.Fatal(err)
		}
		expectedSeq := p.externalNextAnalysisSeq(run, run.ExternalReview)
		initialHead := strings.TrimSpace(runTestGit(t, run.Worktree, "rev-parse", "HEAD"))
		remoteBefore, err := worktreeRemoteSHA(t, run.Repo, "origin", run.Branch)
		if err != nil {
			t.Fatal(err)
		}
		promptPath := filepath.Join(engineDir, "prompt.txt")
		body := "#!/bin/sh\n" + retryCounterScript(engineDir, "engine") + "printf '%s' \"$1\" > '" + promptPath + "'\nprintf 'DECISION: NO_ACTION\\nREPLY: ok\\nITEM_REPLY: pr-comment:NEW | DEFENDED | ok\\nDETAILS: triagem\\n'\n"
		installExternalRoundsEngine(t, cfg, engineDir, "rounds-engine", body)
		feedback := []source.PullRequestFeedback{roundsFeedback("pr-comment:NEW")}
		outcome, err := callExternalRounds(t, context.Background(), p, run, wt, reviewer, feedback, passPeriodic)
		if err != nil || !outcome.Handled || outcome.Fixed {
			t.Fatalf("triagem NO_ACTION = %+v, %v", outcome, err)
		}
		loaded, err := LoadRun(cfg, run.ID)
		if err != nil {
			t.Fatal(err)
		}
		if loaded.ExternalReview.Rounds != 2 || loaded.ExternalReview.AnalysisSeq != expectedSeq {
			t.Fatalf("estado = %+v; esperado Rounds=2 AnalysisSeq=%d", loaded.ExternalReview, expectedSeq)
		}
		assertIDs(t, loaded.ExternalReview.Processed, []string{"pr-comment:NEW"})
		if len(loaded.ExternalReview.PendingDecision) != 0 {
			t.Fatalf("PendingDecision = %+v; esperado vazio", loaded.ExternalReview.PendingDecision)
		}
		if got := retryCounter(testDir, "tests"); got != 0 {
			t.Fatalf("triagem executou testes %d vez(es)", got)
		}
		if head := strings.TrimSpace(runTestGit(t, run.Worktree, "rev-parse", "HEAD")); head != initialHead {
			t.Fatalf("HEAD mudou na triagem: %s -> %s", initialHead, head)
		}
		if remote, err := worktreeRemoteSHA(t, run.Repo, "origin", run.Branch); err != nil || strings.TrimSpace(remote) != strings.TrimSpace(remoteBefore) {
			t.Fatalf("remote mudou na triagem: %q -> %q, %v", remoteBefore, remote, err)
		}
		prompt, err := os.ReadFile(promptPath)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(prompt), externalTriageInstruction) {
			t.Fatalf("prompt de triagem sem externalTriageInstruction:\n%s", prompt)
		}
		for _, name := range []string{
			fmt.Sprintf("external-review-feedback-round-%d.md", expectedSeq),
			fmt.Sprintf("external-review-round-%d.md", expectedSeq),
		} {
			if _, err := os.Stat(filepath.Join(run.Worktree, ".aiw-run", name)); err != nil {
				t.Fatalf("%s ausente: %v", name, err)
			}
		}
		events := findPRJSONEvent(prJSONDeliveryEvents(t, cfg, run.ID), "external_review.no_action")
		if len(events) != 1 || events[0]["counted"] != false || events[0]["round"] != float64(expectedSeq) {
			t.Fatalf("external_review.no_action = %+v", events)
		}
	})

	t.Run("FIXED pausa em pending_decision", func(t *testing.T) {
		testDir := t.TempDir()
		p, cfg, run, wt, reviewer, engineDir := newExternalRoundsFixture(t, "run-196-triage-fixed", 2, 0, roundsTestCounterBody(testDir))
		run.ExternalReview = &ExternalReviewState{Rounds: 2}
		if err := SaveRun(cfg, run); err != nil {
			t.Fatal(err)
		}
		expectedSeq := p.externalNextAnalysisSeq(run, run.ExternalReview)
		initialHead := strings.TrimSpace(runTestGit(t, run.Worktree, "rev-parse", "HEAD"))
		remoteBefore, err := worktreeRemoteSHA(t, run.Repo, "origin", run.Branch)
		if err != nil {
			t.Fatal(err)
		}
		promptPath := filepath.Join(engineDir, "prompt.txt")
		body := "#!/bin/sh\n" + retryCounterScript(engineDir, "engine") + "printf '%s' \"$1\" > '" + promptPath + "'\nprintf 'DECISION: FIXED\\nCOMMIT: fix(review): nao executar\\nITEM_REPLY: pr-comment:NEW | FIXED | ok\\nDETAILS: correção necessária\\n'\n"
		installExternalRoundsEngine(t, cfg, engineDir, "rounds-engine", body)
		feedback := []source.PullRequestFeedback{roundsFeedback("pr-comment:NEW")}
		_, err = callExternalRounds(t, context.Background(), p, run, wt, reviewer, feedback, passRequested)
		if !errors.Is(err, ErrDeliveryPending) {
			t.Fatalf("err = %v; esperado ErrDeliveryPending", err)
		}
		loaded, err := LoadRun(cfg, run.ID)
		if err != nil {
			t.Fatal(err)
		}
		if loaded.ExternalReview.Rounds != 2 || loaded.ExternalReview.AnalysisSeq != expectedSeq {
			t.Fatalf("estado = %+v; esperado Rounds=2 AnalysisSeq=%d", loaded.ExternalReview, expectedSeq)
		}
		if len(loaded.ExternalReview.Processed) != 0 {
			t.Fatalf("Processed = %+v; triagem FIXED não pode marcar itens", loaded.ExternalReview.Processed)
		}
		assertIDs(t, loaded.ExternalReview.PendingDecision, []string{"pr-comment:NEW"})
		if got := retryCounter(testDir, "tests"); got != 0 {
			t.Fatalf("triagem executou testes %d vez(es)", got)
		}
		if head := strings.TrimSpace(runTestGit(t, run.Worktree, "rev-parse", "HEAD")); head != initialHead {
			t.Fatalf("HEAD mudou na triagem FIXED: %s -> %s", initialHead, head)
		}
		if remote, err := worktreeRemoteSHA(t, run.Repo, "origin", run.Branch); err != nil || strings.TrimSpace(remote) != strings.TrimSpace(remoteBefore) {
			t.Fatalf("remote mudou na triagem FIXED: %q -> %q, %v", remoteBefore, remote, err)
		}
		limitArtifact, err := os.ReadFile(filepath.Join(run.Worktree, ".aiw-run", "external-review-limit.md"))
		if err != nil {
			t.Fatalf("external-review-limit.md ausente: %v", err)
		}
		for _, want := range []string{externalLimitMessage(2), "pr-comment:NEW"} {
			if !strings.Contains(string(limitArtifact), want) {
				t.Fatalf("limit artifact sem %q:\n%s", want, limitArtifact)
			}
		}
		prompt, err := os.ReadFile(promptPath)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(prompt), externalTriageInstruction) {
			t.Fatalf("prompt de triagem sem externalTriageInstruction:\n%s", prompt)
		}
		events := findPRJSONEvent(prJSONDeliveryEvents(t, cfg, run.ID), "external_review.limit")
		if len(events) != 1 || events[0]["counted"] != false || events[0]["round"] != float64(expectedSeq) || events[0]["feedback"] != float64(1) {
			t.Fatalf("external_review.limit = %+v", events)
		}
		if fixed := findPRJSONEvent(prJSONDeliveryEvents(t, cfg, run.ID), "external_review.fixed"); len(fixed) != 0 {
			t.Fatalf("triagem FIXED não pode emitir fixed: %+v", fixed)
		}
	})

	t.Run("pending_decision mantém limite sem engine nem resposta", func(t *testing.T) {
		p, cfg, run, wt, reviewer, engineDir := newExternalRoundsFixture(t, "run-196-triage-no-new", 2, 0, roundsTestCounterBody(t.TempDir()))
		run.ExternalReview = &ExternalReviewState{Rounds: 2, PendingDecision: []string{"pr-comment:OLD"}}
		if err := SaveRun(cfg, run); err != nil {
			t.Fatal(err)
		}
		body := "#!/bin/sh\n" + retryCounterScript(engineDir, "engine") + "printf 'DECISION: NO_ACTION\\n'\n"
		installExternalRoundsEngine(t, cfg, engineDir, "rounds-engine", body)
		feedback := []source.PullRequestFeedback{roundsFeedback("pr-comment:OLD")}
		_, err := callExternalRounds(t, context.Background(), p, run, wt, reviewer, feedback, passPeriodic)
		if !errors.Is(err, ErrDeliveryPending) || !strings.Contains(err.Error(), externalDecisionPendingReason) {
			t.Fatalf("periódica = %v; esperado pendência de decisão humana", err)
		}
		if retryCounter(engineDir, "engine") != 0 {
			t.Fatalf("engine chamado na periódica com pending_decision")
		}
		if events := findPRJSONEvent(prJSONDeliveryEvents(t, cfg, run.ID), "external_review.limit"); len(events) != 0 {
			t.Fatalf("pending_decision não pode emitir limit: %+v", events)
		}
		_, err = callExternalRounds(t, context.Background(), p, run, wt, reviewer, feedback, passRequested)
		if !errors.Is(err, ErrDeliveryPending) || !strings.Contains(err.Error(), externalDecisionPendingReason) {
			t.Fatalf("forçada com pending_decision = %v; esperado pendência de decisão humana", err)
		}
		if retryCounter(engineDir, "engine") != 0 {
			t.Fatalf("engine chamado na forçada com pending_decision")
		}
		if events := findPRJSONEvent(prJSONDeliveryEvents(t, cfg, run.ID), "external_review.limit"); len(events) != 0 {
			t.Fatalf("pending_decision não pode emitir limit na forçada: %+v", events)
		}
		if _, err := os.Stat(filepath.Join(run.Worktree, ".aiw-run", "external-review-limit.md")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("external-review-limit.md não deveria existir com pending_decision: %v", err)
		}
		if run.ExternalReview.AnalysisSeq != 0 {
			t.Fatalf("AnalysisSeq = %d; limite sem análise não pode avançar", run.ExternalReview.AnalysisSeq)
		}
	})
}

func TestExternalReviewLegacyRunCompatibility(t *testing.T) {
	t.Run("Rounds=1 e sufixo 1 derivam round-2 e FIXED passa a Rounds=2", func(t *testing.T) {
		p, cfg, run, wt, reviewer, engineDir := newExternalRoundsFixture(t, "run-196-legacy-fixed", 2, 0, roundsTestCounterBody(t.TempDir()))
		run.ExternalReview = &ExternalReviewState{Rounds: 1}
		if err := SaveRun(cfg, run); err != nil {
			t.Fatal(err)
		}
		legacy := filepath.Join(run.Worktree, ".aiw-run", "external-review-round-1.md")
		writeTestFile(t, legacy, "DECISION: NO_ACTION\nDETAILS: legado\n")
		loaded, err := LoadRun(cfg, run.ID)
		if err != nil {
			t.Fatal(err)
		}
		if loaded.ExternalReview.Rounds != 1 || loaded.ExternalReview.AnalysisSeq != 0 || len(loaded.ExternalReview.NoProgress) != 0 {
			t.Fatalf("run antiga carregada = %+v", loaded.ExternalReview)
		}
		if got := p.externalNextAnalysisSeq(loaded, loaded.ExternalReview); got != 2 {
			t.Fatalf("próximo seq = %d; esperado 2", got)
		}
		body := "#!/bin/sh\n" + retryCounterScript(engineDir, "engine") + "printf 'fix\\n' >> external-fix.txt\nprintf 'DECISION: FIXED\\nCOMMIT: fix(review): legado\\nREPLY: ok\\nITEM_REPLY: pr-comment:A | FIXED | ok\\nDETAILS: ok\\n'\n"
		installExternalRoundsEngine(t, cfg, engineDir, "rounds-engine", body)
		outcome, err := callExternalRounds(t, context.Background(), p, loaded, wt, reviewer, []source.PullRequestFeedback{roundsFeedback("pr-comment:A")}, passRequested)
		if err != nil || !outcome.Handled || !outcome.Fixed {
			t.Fatalf("FIXED em run antiga = %+v, %v", outcome, err)
		}
		saved, err := LoadRun(cfg, run.ID)
		if err != nil {
			t.Fatal(err)
		}
		if saved.ExternalReview.Rounds != 2 || saved.ExternalReview.AnalysisSeq != 2 {
			t.Fatalf("estado = %+v; esperado Rounds=2 AnalysisSeq=2", saved.ExternalReview)
		}
		for _, name := range []string{"external-review-feedback-round-2.md", "external-review-round-2.md"} {
			if _, err := os.Stat(filepath.Join(run.Worktree, ".aiw-run", name)); err != nil {
				t.Fatalf("%s ausente: %v", name, err)
			}
		}
		data, err := os.ReadFile(legacy)
		if err != nil || string(data) != "DECISION: NO_ACTION\nDETAILS: legado\n" {
			t.Fatalf("artefato legado foi sobrescrito: %q, %v", data, err)
		}
	})

	t.Run("Rounds=2 no limite com feedback novo entra em triagem", func(t *testing.T) {
		p, cfg, run, wt, reviewer, engineDir := newExternalRoundsFixture(t, "run-196-legacy-triage", 2, 0, roundsTestCounterBody(t.TempDir()))
		run.ExternalReview = &ExternalReviewState{Rounds: 2}
		if err := SaveRun(cfg, run); err != nil {
			t.Fatal(err)
		}
		writeTestFile(t, filepath.Join(run.Worktree, ".aiw-run", "external-review-round-2.md"), "legado 2\n")
		loaded, err := LoadRun(cfg, run.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got := p.externalNextAnalysisSeq(loaded, loaded.ExternalReview); got != 3 {
			t.Fatalf("próximo seq = %d; esperado 3", got)
		}
		body := "#!/bin/sh\n" + retryCounterScript(engineDir, "engine") + "printf 'DECISION: NO_ACTION\\nREPLY: ok\\nITEM_REPLY: pr-comment:A | DEFENDED | ok\\nDETAILS: triagem\\n'\n"
		installExternalRoundsEngine(t, cfg, engineDir, "rounds-engine", body)
		if _, err := callExternalRounds(t, context.Background(), p, loaded, wt, reviewer, []source.PullRequestFeedback{roundsFeedback("pr-comment:A")}, passRequested); err != nil {
			t.Fatal(err)
		}
		saved, err := LoadRun(cfg, run.ID)
		if err != nil {
			t.Fatal(err)
		}
		if saved.ExternalReview.Rounds != 2 || saved.ExternalReview.AnalysisSeq != 3 {
			t.Fatalf("estado = %+v; esperado Rounds=2 AnalysisSeq=3", saved.ExternalReview)
		}
		if _, err := os.Stat(filepath.Join(run.Worktree, ".aiw-run", "external-review-round-3.md")); err != nil {
			t.Fatalf("round-3 ausente: %v", err)
		}
	})
}

func TestExternalReviewPauseRollsBackStateArtifactsAndBufferedEvents(t *testing.T) {
	p, cfg, run, wt, reviewer, engineDir := newExternalRoundsFixture(t, "run-196-pause-buffer", 3, 0, roundsTestCounterBody(t.TempDir()))
	oldTime := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	run.ExternalReview = &ExternalReviewState{
		Processed:      []string{"old-done"},
		Rounds:         1,
		AnalysisSeq:    1,
		LastDecision:   "NO_ACTION",
		LastFeedbackAt: oldTime,
		ConflictPath:   "/old/conflict.md",
		NoProgress:     map[string]int{"pr-comment:OLD": 2},
	}
	if err := SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	legacyFiles := map[string]string{
		"external-review-feedback-round-2.md": "old feedback",
		"test.log":                            "old test",
		"external-review-conflict.md":         "old conflict",
		"external-review-limit.md":            "old limit",
		"external-review-blocked.md":          "old blocked",
	}
	for name, content := range legacyFiles {
		writeTestFile(t, filepath.Join(run.Worktree, ".aiw-run", name), content)
		writeTestFile(t, filepath.Join(p.runDir(run), name), "run: "+content)
	}
	before := &ExternalReviewState{
		Processed:       append([]string(nil), run.ExternalReview.Processed...),
		Rounds:          run.ExternalReview.Rounds,
		AnalysisSeq:     run.ExternalReview.AnalysisSeq,
		LastDecision:    run.ExternalReview.LastDecision,
		LastFeedbackAt:  run.ExternalReview.LastFeedbackAt,
		ConflictPath:    run.ExternalReview.ConflictPath,
		PendingDecision: append([]string(nil), run.ExternalReview.PendingDecision...),
		NoProgress:      map[string]int{"pr-comment:OLD": 2},
	}
	initialHead := strings.TrimSpace(runTestGit(t, run.Worktree, "rev-parse", "HEAD"))
	body := "#!/bin/sh\n" + retryCounterScript(engineDir, "engine") + `printf 'fix externo\n' >> external-fix.txt
if [ "$n" -eq 1 ]; then
  printf 'DECISION: FIXED\nREPLY: sem commit\nDETAILS: tentativa 1 inválida\n'
else
  printf 'DECISION: FIXED\nCOMMIT: fix(review): retry valido\nREPLY: ok\nITEM_REPLY: pr-comment:A | FIXED | ok\nDETAILS: retry\n'
fi
`
	installExternalRoundsEngine(t, cfg, engineDir, "rounds-engine", body)
	sw := newPauseSwitch(t, "run", cfg, run.ID)
	ctx := WithPauseSources(context.Background(), sw.sources())
	probe := probeCalls(p)
	// A pausa é ativada durante a chamada de retry (2ª chamada de engine):
	// commit_invalid da tentativa 1 já está no buffer e deve ser descartado.
	probe.during("stage.external-review#2", sw.on)
	_, err := callExternalRounds(t, ctx, p, run, wt, reviewer, []source.PullRequestFeedback{roundsFeedback("pr-comment:A")}, passRequested)
	if !errors.Is(err, ErrPauseRequested) {
		t.Fatalf("err = %v; esperado ErrPauseRequested no checkpoint antes do commit", err)
	}
	if retryCounter(engineDir, "engine") != 2 {
		t.Fatalf("engine chamado %d vez(es); esperado 2", retryCounter(engineDir, "engine"))
	}
	if head := strings.TrimSpace(runTestGit(t, run.Worktree, "rev-parse", "HEAD")); head != initialHead {
		t.Fatalf("HEAD mudou após pausa: %s -> %s", initialHead, head)
	}
	if _, err := os.Stat(filepath.Join(run.Worktree, "external-fix.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("worktree não restaurado: external-fix.txt existe (%v)", err)
	}
	saved, err := LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	for name, state := range map[string]*ExternalReviewState{"memória": run.ExternalReview, "run.json": saved.ExternalReview} {
		if state == nil || !reflectStateEqual(state, before) {
			t.Fatalf("estado em %s após pausa = %+v; esperado %+v", name, state, before)
		}
	}
	for name, content := range legacyFiles {
		data, err := os.ReadFile(filepath.Join(run.Worktree, ".aiw-run", name))
		if err != nil || string(data) != content {
			t.Fatalf("artefato worktree %s = %q, %v; esperado %q", name, data, err, content)
		}
		runData, err := os.ReadFile(filepath.Join(p.runDir(run), name))
		if err != nil || string(runData) != "run: "+content {
			t.Fatalf("artefato runDir %s = %q, %v; esperado %q", name, runData, err, "run: "+content)
		}
	}
	if _, err := os.Stat(filepath.Join(run.Worktree, ".aiw-run", "external-review-round-2.md")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("external-review-round-2.md deveria ter sido removido no rollback: %v", err)
	}
	if _, err := os.Stat(filepath.Join(p.runDir(run), "external-review-round-2.md")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("external-review-round-2.md no runDir deveria ter sido removido no rollback: %v", err)
	}
	for _, name := range []string{"external_review.commit_invalid", "external_review.fixed", "external_review.rereview"} {
		if got := countEvents(t, cfg, run.ID, name); got != 0 {
			t.Fatalf("%s = %d; evento bufferizado não podia ser gravado na pausa", name, got)
		}
	}

	// Desliga a pausa, zera o contador do script de teste e refaz a análise:
	// mesma numeração (AnalysisSeq) e eventos só da execução concluída.
	sw.off()
	if err := os.Remove(filepath.Join(engineDir, "engine")); err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	ctx = WithPauseSources(context.Background(), sw.sources())
	outcome, err := callExternalRounds(t, ctx, p, run, wt, reviewer, []source.PullRequestFeedback{roundsFeedback("pr-comment:A")}, passRequested)
	if err != nil || !outcome.Handled || !outcome.Fixed {
		t.Fatalf("análise refeita = %+v, %v", outcome, err)
	}
	saved, err = LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if saved.ExternalReview.Rounds != 2 || saved.ExternalReview.AnalysisSeq != 2 {
		t.Fatalf("estado final = %+v; esperado Rounds=2 AnalysisSeq=2", saved.ExternalReview)
	}
	commitInvalid := findPRJSONEvent(prJSONDeliveryEvents(t, cfg, run.ID), "external_review.commit_invalid")
	if len(commitInvalid) != 1 || commitInvalid[0]["attempt"] != float64(1) || commitInvalid[0]["blocked"] != false || commitInvalid[0]["counted"] != true || commitInvalid[0]["round"] != float64(2) {
		t.Fatalf("external_review.commit_invalid = %+v", commitInvalid)
	}
	fixed := findPRJSONEvent(prJSONDeliveryEvents(t, cfg, run.ID), "external_review.fixed")
	if len(fixed) != 1 || fixed[0]["counted"] != true || fixed[0]["round"] != float64(2) {
		t.Fatalf("external_review.fixed = %+v", fixed)
	}
}

func reflectStateEqual(a, b *ExternalReviewState) bool {
	if a == nil || b == nil {
		return a == b
	}
	if a.Rounds != b.Rounds || a.AnalysisSeq != b.AnalysisSeq || a.LastDecision != b.LastDecision ||
		!a.LastFeedbackAt.Equal(b.LastFeedbackAt) || a.ConflictPath != b.ConflictPath {
		return false
	}
	if strings.Join(a.Processed, "\x00") != strings.Join(b.Processed, "\x00") {
		return false
	}
	if strings.Join(a.PendingDecision, "\x00") != strings.Join(b.PendingDecision, "\x00") {
		return false
	}
	if len(a.NoProgress) != len(b.NoProgress) {
		return false
	}
	for id, count := range a.NoProgress {
		if b.NoProgress[id] != count {
			return false
		}
	}
	return true
}

func TestExternalReviewPauseDuringEngineWithoutCommitConcludesAnalysis(t *testing.T) {
	cases := []struct {
		name        string
		maxRounds   int
		rounds      int
		verdict     string
		feedbackA   source.PullRequestFeedback
		wantErr     func(error) bool
		wantEvent   string
		wantProcess bool
		triage      bool
	}{
		{
			name:        "NO_ACTION normal",
			maxRounds:   3,
			verdict:     "DECISION: NO_ACTION\nREPLY: ok\nITEM_REPLY: pr-comment:A | DEFENDED | ok\nDETAILS: nada\n",
			feedbackA:   roundsFeedback("pr-comment:A"),
			wantEvent:   "external_review.no_action",
			wantProcess: true,
		},
		{
			name:      "CONFLICT normal",
			maxRounds: 3,
			verdict:   "DECISION: CONFLICT\nREPLY: conflito\nDETAILS: muda a spec\n",
			feedbackA: roundsFeedback("pr-comment:A"),
			wantErr: func(err error) bool {
				return errors.Is(err, ErrDeliveryPending) && !errors.Is(err, ErrPauseRequested)
			},
			wantEvent: "external_review.conflict",
		},
		{
			name:        "triagem NO_ACTION",
			maxRounds:   2,
			rounds:      2,
			verdict:     "DECISION: NO_ACTION\nREPLY: ok\nITEM_REPLY: pr-comment:A | DEFENDED | ok\nDETAILS: triagem\n",
			feedbackA:   roundsFeedback("pr-comment:A"),
			wantEvent:   "external_review.no_action",
			wantProcess: true,
			triage:      true,
		},
		{
			name:      "triagem FIXED",
			maxRounds: 2,
			rounds:    2,
			verdict:   "DECISION: FIXED\nCOMMIT: fix(review): nao executar\nITEM_REPLY: pr-comment:A | FIXED | ok\nDETAILS: correção necessária\n",
			feedbackA: roundsFeedback("pr-comment:A"),
			wantErr: func(err error) bool {
				return errors.Is(err, ErrDeliveryPending) && !errors.Is(err, ErrPauseRequested)
			},
			wantEvent: "external_review.limit",
			triage:    true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			testDir := t.TempDir()
			p, cfg, run, wt, reviewer, engineDir := newExternalRoundsFixture(t, "run-196-pause-engine-"+SanitizeCheckName(tc.name), tc.maxRounds, 0, roundsTestCounterBody(testDir))
			if tc.rounds > 0 {
				run.ExternalReview = &ExternalReviewState{Rounds: tc.rounds}
				if err := SaveRun(cfg, run); err != nil {
					t.Fatal(err)
				}
			}
			expectedSeq := p.externalNextAnalysisSeq(run, p.externalState(run))
			body := "#!/bin/sh\n" + retryCounterScript(engineDir, "engine") + "cat <<'EOF'\n" + tc.verdict + "EOF\n"
			installExternalRoundsEngine(t, cfg, engineDir, "rounds-engine", body)
			sw := newPauseSwitch(t, "run", cfg, run.ID)
			ctx := WithPauseSources(context.Background(), sw.sources())
			probe := probeCalls(p)
			probe.during("stage.external-review#1", sw.on)
			outcome, err := callExternalRounds(t, ctx, p, run, wt, reviewer, []source.PullRequestFeedback{tc.feedbackA}, passRequested)
			if tc.wantErr != nil {
				if !tc.wantErr(err) {
					t.Fatalf("err = %v; inesperado", err)
				}
			} else if err != nil {
				t.Fatalf("err = %v; ramo sem commit/push deveria concluir sem rollback", err)
			}
			if !outcome.Handled {
				t.Fatalf("outcome = %+v; esperado Handled", outcome)
			}
			loaded, err := LoadRun(cfg, run.ID)
			if err != nil {
				t.Fatal(err)
			}
			if loaded.ExternalReview.Rounds != tc.rounds || loaded.ExternalReview.AnalysisSeq != expectedSeq {
				t.Fatalf("estado = %+v; esperado Rounds=%d AnalysisSeq=%d", loaded.ExternalReview, tc.rounds, expectedSeq)
			}
			if tc.wantProcess {
				assertIDs(t, loaded.ExternalReview.Processed, []string{"pr-comment:A"})
			} else if len(loaded.ExternalReview.Processed) != 0 {
				t.Fatalf("Processed = %+v", loaded.ExternalReview.Processed)
			}
			events := findPRJSONEvent(prJSONDeliveryEvents(t, cfg, run.ID), tc.wantEvent)
			if len(events) != 1 || events[0]["counted"] != false || events[0]["round"] != float64(expectedSeq) {
				t.Fatalf("%s = %+v", tc.wantEvent, events)
			}
			if retryCounter(testDir, "tests") != 0 {
				t.Fatalf("ramo %s não deveria rodar testes", tc.name)
			}
			if _, err := os.Stat(filepath.Join(cfg.RunsDir(), run.ID, PauseMarker)); err != nil {
				t.Fatalf("pausa não ficou ativa: %v", err)
			}

			// A pausa ativa é observada na próxima chamada de engine, sem mutar o
			// estado da análise concluída. Com pending_decision preenchido, a
			// pendência de decisão humana bloqueia antes do checkpoint de pausa.
			beforeCalls := retryCounter(engineDir, "engine")
			nextFeedback := []source.PullRequestFeedback{roundsFeedback("pr-comment:B")}
			if len(loaded.ExternalReview.PendingDecision) > 0 {
				// O retrato completo do PR mantém o item retido aberto.
				nextFeedback = append(nextFeedback, tc.feedbackA)
			}
			outcome, err = callExternalRounds(t, ctx, p, run, wt, reviewer, nextFeedback, passRequested)
			if len(loaded.ExternalReview.PendingDecision) > 0 {
				if !errors.Is(err, ErrDeliveryPending) || !strings.Contains(err.Error(), externalDecisionPendingReason) {
					t.Fatalf("próxima passagem com pending_decision = %+v, %v; esperado pendência de decisão", outcome, err)
				}
			} else if !errors.Is(err, ErrPauseRequested) {
				t.Fatalf("próxima chamada de engine = %+v, %v; esperado ErrPauseRequested", outcome, err)
			}
			if retryCounter(engineDir, "engine") != beforeCalls {
				t.Fatal("engine chamada com a pausa ativa")
			}
			loaded, err = LoadRun(cfg, run.ID)
			if err != nil {
				t.Fatal(err)
			}
			if loaded.ExternalReview.Rounds != tc.rounds || loaded.ExternalReview.AnalysisSeq != expectedSeq {
				t.Fatalf("rollback da passagem pausada mutou estado: %+v", loaded.ExternalReview)
			}
			sw.off()
		})
	}
}
