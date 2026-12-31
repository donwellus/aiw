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

	"github.com/donwellus/aiw/internal/engine"
	"github.com/donwellus/aiw/internal/source"
)

func setGuidanceForTest(run *RunState, text string, rounds int, baseCost float64) {
	externalBase := 0
	if run.ExternalReview != nil {
		externalBase = run.ExternalReview.Rounds
	}
	conflictBase := 0
	if run.Conflict != nil {
		conflictBase = run.Conflict.CumulativeAttempts()
	}
	entry := GuidanceEntry{
		Text:                   text,
		Rounds:                 rounds,
		Origin:                 GuidanceOriginInformed,
		Actor:                  "alice",
		Channel:                GuidanceChannelCLI,
		At:                     time.Now().UTC(),
		BaseCostUSD:            baseCost,
		ExternalReviewBase:     externalBase,
		ExternalReviewReleased: rounds,
		ConflictBase:           conflictBase,
		ConflictReleased:       rounds,
	}
	if run.Guidance == nil {
		run.Guidance = &GuidanceState{}
	}
	run.Guidance.History = append(run.Guidance.History, entry)
}

func TestExternalReviewGuidanceAllowsOneNewRoundAndPausesAtNewLimit(t *testing.T) {
	testDir := t.TempDir()
	p, cfg, run, wt, reviewer, engineDir := newExternalRoundsFixture(t, "run-guide-external", 1, 0, roundsTestCounterBody(testDir))
	scriptDir := t.TempDir()
	body := "#!/bin/sh\n" + retryCounterScript(engineDir, "engine") + fmt.Sprintf(`printf '%%s' "$1" > '%s/prompt-'"$n"'.txt'
if [ "$n" -eq 1 ]; then
  printf 'fix guiado\n' >> external-fix.txt
  printf 'DECISION: FIXED\nCOMMIT: fix(review): guia\nITEM_REPLY: pr-comment:A | FIXED | ok\nDETAILS: ok\n'
else
  printf 'DECISION: FIXED\nDETAILS: triagem no novo limite\n'
fi
`, scriptDir)
	installExternalRoundsEngine(t, cfg, engineDir, "guidance-engine", body)
	run.ExternalReview = &ExternalReviewState{
		Rounds:       1,
		AnalysisSeq:  1,
		NoProgress:   map[string]int{"pr-comment:A": 1},
		PendingRetry: true,
	}
	setGuidanceForTest(run, "Priorize compatibilidade e não altere a spec.", 1, 0.5)
	run.Usage.CostUSD = 1.25
	if err := SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}

	outcome, err := callExternalRounds(t, context.Background(), p, run, wt, reviewer, []source.PullRequestFeedback{roundsFeedback("pr-comment:A")}, passPeriodic)
	if err != nil || !outcome.Handled || !outcome.Fixed {
		t.Fatalf("passagem guiada = %+v, %v", outcome, err)
	}
	if got := retryCounter(engineDir, "engine"); got != 1 {
		t.Fatalf("engine chamado %d vez(es), esperado 1", got)
	}
	if state := run.ExternalReview; state.Rounds != 2 || state.AnalysisSeq != 2 || state.PendingRetry || len(state.NoProgress) != 0 {
		t.Fatalf("estado após rodada guiada = %+v", state)
	}
	if len(run.ExternalReview.Processed) != 1 || run.ExternalReview.Processed[0] != "pr-comment:A" {
		t.Fatalf("Processed = %+v", run.ExternalReview.Processed)
	}
	promptBytes, err := os.ReadFile(filepath.Join(scriptDir, "prompt-1.txt"))
	if err != nil {
		t.Fatal(err)
	}
	prompt := string(promptBytes)
	if !strings.Contains(prompt, "Priorize compatibilidade e não altere a spec.") {
		t.Fatalf("prompt sem orientação:\n%s", prompt)
	}
	if strings.Index(prompt, "Orientação humana vigente") > strings.Index(prompt, "Feedback externo:") {
		t.Fatalf("orientação deveria aparecer antes do feedback:\n%s", prompt)
	}
	if !strings.Contains(prompt, "prioridade sobre o comentário do revisor") || !strings.Contains(prompt, "intake.md") {
		t.Fatalf("prompt sem precedência/proibição:\n%s", prompt)
	}

	run.Usage.CostUSD = 2.0
	_, err = callExternalRounds(t, context.Background(), p, run, wt, reviewer, []source.PullRequestFeedback{roundsFeedback("pr-comment:B")}, passPeriodic)
	if !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("novo limite deveria pausar: %v", err)
	}
	for _, want := range []string{"liberadas=1", "usadas=1", "restantes=0", "Custo desde a orientação: US$ 1.5000", "pr-comment:B"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("erro sem %q: %v", want, err)
		}
	}
	if got := retryCounter(engineDir, "engine"); got != 2 {
		t.Fatalf("engine chamado %d vez(es), esperado 2", got)
	}
	artifact, err := os.ReadFile(filepath.Join(run.Worktree, ".aiw-run", "external-review-limit.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"liberadas=1", "usadas=1", "restantes=0", "pr-comment:B"} {
		if !strings.Contains(string(artifact), want) {
			t.Fatalf("artefato sem %q:\n%s", want, artifact)
		}
	}
}

func TestExternalReviewResumeWithoutGuidanceAtLimitDoesNotCallEngine(t *testing.T) {
	p, cfg, run, wt, reviewer, engineDir := newExternalRoundsFixture(t, "run-no-guide-limit", 1, 0, roundsTestCounterBody(t.TempDir()))
	installExternalRoundsEngine(t, cfg, engineDir, "unused-engine", "#!/bin/sh\nexit 0\n")
	run.ExternalReview = &ExternalReviewState{Rounds: 1, PendingDecision: []string{"pr-comment:A"}}
	outcome, err := callExternalRounds(t, context.Background(), p, run, wt, reviewer, []source.PullRequestFeedback{roundsFeedback("pr-comment:A")}, passRequested)
	if !errors.Is(err, ErrDeliveryPending) || !outcome.Handled {
		t.Fatalf("resume no limite = %+v, %v", outcome, err)
	}
	if got := retryCounter(engineDir, "engine"); got != 0 {
		t.Fatalf("engine chamado %d vez(es), esperado 0", got)
	}
	if run.ExternalReview.Rounds != 1 {
		t.Fatalf("Rounds = %d", run.ExternalReview.Rounds)
	}
}

func TestExternalReviewGuidanceConflictBlocksForcedResumeUntilNewGuidanceOrFeedback(t *testing.T) {
	p, cfg, run, wt, reviewer, engineDir := newExternalRoundsFixture(t, "run-guide-conflict-resume", 3, 0, roundsTestCounterBody(t.TempDir()))
	body := "#!/bin/sh\n" + retryCounterScript(engineDir, "engine") + `printf 'DECISION: CONFLICT\nREPLY: conflito\nDETAILS: aguarde orientação\n'
`
	installExternalRoundsEngine(t, cfg, engineDir, "guidance-conflict-engine", body)

	run.ExternalReview = &ExternalReviewState{Rounds: 1}
	setGuidanceForTest(run, "orientação inicial", 2, 0)
	run.ExternalReview.PendingRetry = true
	if err := SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	feedback := []source.PullRequestFeedback{roundsFeedback("pr-comment:A")}

	_, err := callExternalRounds(t, context.Background(), p, run, wt, reviewer, feedback, passRequested)
	if !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("CONFLICT deveria pausar: %v", err)
	}
	if got := retryCounter(engineDir, "engine"); got != 1 {
		t.Fatalf("engine chamado %d vez(es), esperado 1", got)
	}
	if run.ExternalReview.Rounds != 1 {
		t.Fatalf("Rounds = %d; CONFLICT não pode consumir rodada", run.ExternalReview.Rounds)
	}
	assertIDs(t, run.ExternalReview.PendingDecision, []string{"pr-comment:A"})
	if run.ExternalReview.PendingRetry {
		t.Fatal("PendingRetry deveria ter sido limpo ao iniciar a análise")
	}

	// Resume forçado sem nova orientação/feedback não pode repetir o gasto.
	_, err = callExternalRounds(t, context.Background(), p, run, wt, reviewer, feedback, passRequested)
	if !errors.Is(err, ErrDeliveryPending) || !strings.Contains(err.Error(), externalDecisionPendingReason) {
		t.Fatalf("resume com pendência guiada = %v; esperado pendência de decisão", err)
	}
	if got := retryCounter(engineDir, "engine"); got != 1 {
		t.Fatalf("engine chamado %d vez(es) no resume bloqueado, esperado 1", got)
	}

	// Nova orientação não reabre item em pending_decision: pelo contrato do
	// fluxo review-decision, só decisão humana registrada via CLI/MCP o retira.
	setGuidanceForTest(run, "orientação nova", 1, 0)
	run.ExternalReview.PendingRetry = true
	_, err = callExternalRounds(t, context.Background(), p, run, wt, reviewer, feedback, passRequested)
	if !errors.Is(err, ErrDeliveryPending) || !strings.Contains(err.Error(), externalDecisionPendingReason) {
		t.Fatalf("CONFLICT após nova orientação deveria aguardar decisão humana: %v", err)
	}
	if got := retryCounter(engineDir, "engine"); got != 1 {
		t.Fatalf("engine chamado %d vez(es) após nova orientação com pending_decision, esperado 1", got)
	}
	assertIDs(t, run.ExternalReview.PendingDecision, []string{"pr-comment:A"})

	// Feedback novo (allRegistered falso) tampouco libera pending_decision.
	fresh := []source.PullRequestFeedback{roundsFeedback("pr-comment:A"), roundsFeedback("pr-comment:B")}
	_, err = callExternalRounds(t, context.Background(), p, run, wt, reviewer, fresh, passRequested)
	if !errors.Is(err, ErrDeliveryPending) || !strings.Contains(err.Error(), externalDecisionPendingReason) {
		t.Fatalf("CONFLICT com feedback novo deveria aguardar decisão humana: %v", err)
	}
	if got := retryCounter(engineDir, "engine"); got != 1 {
		t.Fatalf("engine chamado %d vez(es) com feedback novo e pending_decision, esperado 1", got)
	}
	assertIDs(t, run.ExternalReview.PendingDecision, []string{"pr-comment:A"})
}

func TestGuidancePromptIsolationAndLatestOnly(t *testing.T) {
	t.Parallel()
	_, cfg, _, task := setupProject(t, "    spec: false\n    plan: false\n")
	p := New(cfg)
	run := &RunState{
		ID:       "run-guide-prompts",
		Task:     *task,
		Stage:    "deliver",
		Worktree: t.TempDir(),
	}
	setGuidanceForTest(run, "orientação antiga", 1, 0)
	setGuidanceForTest(run, "orientação nova", 2, 0)
	prompt, _, err := p.externalCorrectionPrompt(run, 1, "feedback do revisor")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(prompt, "orientação nova") || strings.Contains(prompt, "orientação antiga") {
		t.Fatalf("prompt externo deveria conter só a última orientação:\n%s", prompt)
	}
	data := p.promptData(run)
	if strings.Contains(data.Guidance, "orientação") {
		t.Fatal("promptData não deveria popular Guidance")
	}
	for _, name := range []string{"intake", "requirements", "architect", "ci-correct"} {
		rendered, err := p.renderPrompt(run, name, p.promptData(run))
		if err != nil {
			t.Fatalf("render %s: %v", name, err)
		}
		if strings.Contains(rendered, "orientação nova") || strings.Contains(rendered, "Orientação humana vigente") {
			t.Fatalf("%s não deveria receber orientação:\n%s", name, rendered)
		}
	}
	conflictData := p.promptData(run)
	conflictData.Guidance = currentGuidanceText(run)
	conflictData.ConflictFiles = "a.go"
	conflict, err := p.renderPrompt(run, "conflict-correct", conflictData)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(conflict, "orientação nova") || strings.Contains(conflict, "orientação antiga") {
		t.Fatalf("prompt conflito deveria conter só a última orientação:\n%s", conflict)
	}
	if strings.Index(conflict, "Orientação humana vigente") > strings.Index(conflict, "Arquivos em conflito:") {
		t.Fatalf("orientação deveria aparecer antes dos arquivos de conflito:\n%s", conflict)
	}
	if !strings.Contains(conflict, "prioridade sobre os dados do conflito") || !strings.Contains(conflict, "intake.md") {
		t.Fatalf("prompt conflito sem precedência/proibição:\n%s", conflict)
	}
}

func TestGuidanceSummaryDerivedCostAndPending(t *testing.T) {
	t.Parallel()
	run := &RunState{
		ID:             "run-summary",
		Usage:          engine.Usage{CostUSD: 2.0},
		ExternalReview: &ExternalReviewState{Rounds: 4, PendingDecision: []string{"pr-comment:A"}},
		Conflict:       &ConflictState{Attempts: 2, Files: []string{"a.go"}},
	}
	run.Guidance = &GuidanceState{History: []GuidanceEntry{{
		Text: "guia", Rounds: 3, Origin: GuidanceOriginConfig, Actor: "humano", Channel: GuidanceChannelMCP,
		At: time.Now().UTC(), BaseCostUSD: 0.25,
		ExternalReviewBase: 2, ExternalReviewReleased: 3, ConflictBase: 1, ConflictReleased: 3,
	}}}
	summary := BuildGuidanceSummary(run)
	if summary == nil {
		t.Fatal("summary nil")
	}
	if summary.CostSinceGuidanceUSD != 1.75 {
		t.Fatalf("cost = %v", summary.CostSinceGuidanceUSD)
	}
	if summary.ExternalReview == nil || summary.ExternalReview.Used != 2 || summary.ExternalReview.Remaining != 1 || len(summary.ExternalReview.PendingItems) != 1 {
		t.Fatalf("external = %+v", summary.ExternalReview)
	}
	if summary.Conflict == nil || summary.Conflict.Used != 1 || summary.Conflict.Remaining != 2 || len(summary.Conflict.PendingItems) != 1 {
		t.Fatalf("conflict = %+v", summary.Conflict)
	}
	run.Usage.CostUSD = 0.1
	if got := BuildGuidanceSummary(run).CostSinceGuidanceUSD; got != 0 {
		t.Fatalf("custo negativo deveria ser 0: %v", got)
	}
}

func TestConflictGuidanceBalanceStableAcrossCycleReset(t *testing.T) {
	t.Parallel()
	run := &RunState{
		ID:       "run-guidance-reset",
		Conflict: &ConflictState{Attempts: 2, LifetimeAttempts: 2, RoundSeq: 2},
		Guidance: &GuidanceState{History: []GuidanceEntry{{
			Text: "guia", Rounds: 2, Origin: GuidanceOriginConfig,
			ConflictBase: 1, ConflictReleased: 2,
		}}},
	}
	summary := BuildGuidanceSummary(run)
	if summary == nil || summary.Conflict == nil {
		t.Fatal("summary ausente")
	}
	if summary.Conflict.Released != 2 || summary.Conflict.Used != 1 || summary.Conflict.Remaining != 1 {
		t.Fatalf("summary antes do reset = %+v", summary.Conflict)
	}
	if conflictLimitReached(run, run.Conflict, 2) {
		t.Fatal("saldo guiado não deveria bloquear com used=1 < released=2")
	}
	limited := &RunState{
		ID:       "run-guidance-limited",
		Conflict: &ConflictState{Attempts: 2, LifetimeAttempts: 2},
		Guidance: &GuidanceState{History: []GuidanceEntry{{
			ConflictBase: 1, ConflictReleased: 1,
		}}},
	}
	if !conflictLimitReached(limited, limited.Conflict, 2) {
		t.Fatal("saldo guiado esgotado deveria bloquear")
	}

	// Reset do ciclo: Attempts zera, cumulativo permanece.
	run.Conflict.Attempts = 0
	after := BuildGuidanceSummary(run)
	if after.Conflict.Released != 2 || after.Conflict.Used != 1 || after.Conflict.Remaining != 1 {
		t.Fatalf("summary após reset = %+v", after.Conflict)
	}
	if conflictLimitReached(run, run.Conflict, 2) {
		t.Fatal("reset não deveria alterar bloqueio guiado")
	}

	// Nova orientação congela ConflictBase no cumulativo (2), não no ciclo (0).
	run.Guidance.History = append(run.Guidance.History, GuidanceEntry{
		Text: "nova", Rounds: 1, Origin: GuidanceOriginConfig,
		ConflictBase: run.Conflict.CumulativeAttempts(), ConflictReleased: 1,
	})
	newSummary := BuildGuidanceSummary(run)
	if newSummary.Conflict.Used != 0 || newSummary.Conflict.Remaining != 1 {
		t.Fatalf("summary após nova orientação = %+v", newSummary.Conflict)
	}
	if run.Guidance.History[1].ConflictBase != 2 {
		t.Fatalf("ConflictBase congelado = %d, esperado 2", run.Guidance.History[1].ConflictBase)
	}

	// Sem orientação, o limite configurado compara com o ciclo atual.
	plain := &RunState{ID: "sem-guia", Conflict: &ConflictState{Attempts: 1, LifetimeAttempts: 5}}
	if conflictLimitReached(plain, plain.Conflict, 2) {
		t.Fatal("sem orientação, limite configurado deve usar Attempts do ciclo")
	}
	plain.Conflict.Attempts = 2
	if !conflictLimitReached(plain, plain.Conflict, 2) {
		t.Fatal("limite configurado deveria ser atingido com Attempts=2")
	}
}
