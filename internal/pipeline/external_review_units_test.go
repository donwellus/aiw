package pipeline

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/source"
	"github.com/donwellus/aiw/internal/telemetry"
	"github.com/donwellus/aiw/internal/worktree"
)

func TestPendingExternalFeedbackFiltersBotsByDefault(t *testing.T) {
	t.Parallel()
	p := &Pipeline{Cfg: &config.Config{}}
	run := &RunState{}
	feedback := []source.PullRequestFeedback{
		{ID: "review:human", Author: "ana", Body: "ajuste humano"},
		{ID: "review:app", Author: "review-app", IsBot: true, Body: "aviso de app"},
		{ID: "pr-comment:dependabot", Author: "dependabot[bot]", Body: "bump de dependência"},
		{ID: "thread-comment:renovate", Author: "Renovate[BOT]", Body: "update de dependência"},
	}
	pending := p.pendingExternalFeedback(run, feedback)
	if len(pending) != 1 || pending[0].ID != "review:human" {
		t.Fatalf("pending = %+v; esperado apenas o item humano", pending)
	}
	p.markExternalProcessed(run, pending)
	if len(run.ExternalReview.Processed) != 1 || run.ExternalReview.Processed[0] != "review:human" {
		t.Fatalf("processed = %v; bot filtrado não pode ser gravado", run.ExternalReview.Processed)
	}
}

func TestPendingExternalFeedbackAllowsConfiguredBots(t *testing.T) {
	t.Parallel()
	p := &Pipeline{Cfg: &config.Config{Delivery: config.DeliveryConfig{
		ExternalReviewBots: []string{" Review-App ", "dependabot[bot]"},
	}}}
	run := &RunState{}
	feedback := []source.PullRequestFeedback{
		{ID: "review:app", Author: "review-app", IsBot: true, Body: "review de app"},
		{ID: "pr-comment:dep", Author: "Dependabot[BOT]", Body: "aviso do dependabot"},
		{ID: "review:human", Author: "ana", Body: "ajuste humano"},
	}
	pending := p.pendingExternalFeedback(run, feedback)
	if len(pending) != 3 {
		t.Fatalf("pending = %+v; allowlist com trim/case deveria manter os três", pending)
	}

	p = &Pipeline{Cfg: &config.Config{Delivery: config.DeliveryConfig{
		ExternalReviewBots: []string{"dependabot"},
	}}}
	pending = p.pendingExternalFeedback(&RunState{}, []source.PullRequestFeedback{
		{ID: "pr-comment:dep", Author: "Dependabot[BOT]", Body: "aviso do dependabot"},
	})
	if len(pending) != 0 {
		t.Fatalf("pending = %+v; `dependabot` não pode liberar `dependabot[bot]`", pending)
	}
}

func TestPendingExternalFeedbackBotOnlyDoesNotStartRound(t *testing.T) {
	t.Parallel()
	p := &Pipeline{Cfg: &config.Config{}}
	run := &RunState{ID: "run-bot-only", Worktree: t.TempDir()}
	reviewer := &fakeReviewer{}
	outcome, err := p.handleExternalReview(
		context.Background(),
		run,
		nil,
		nil,
		reviewer,
		source.PullRequest{URL: "https://github.com/o/r/pull/1"},
		externalReviewRequest{Feedback: []source.PullRequestFeedback{{ID: "pr-comment:IC_bot", Author: "review-app", IsBot: true, Body: "automatic reviews paused"}}},
		0,
	)
	if err != nil {
		t.Fatal(err)
	}
	if outcome.Handled {
		t.Fatalf("outcome = %+v; rodada só com bot não deveria ser tratada", outcome)
	}
	if len(reviewer.calls) != 0 {
		t.Fatalf("respostas = %+v; bot filtrado não pode receber resposta", reviewer.calls)
	}
	if run.ExternalReview != nil && (len(run.ExternalReview.Processed) != 0 || run.ExternalReview.Rounds != 0) {
		t.Fatalf("estado = %+v; bot filtrado não pode iniciar rodada", run.ExternalReview)
	}
}

func TestReplyExternalReviewPublishesFixedAndDefendedInThread(t *testing.T) {
	t.Parallel()
	p := &Pipeline{Cfg: &config.Config{Delivery: config.DeliveryConfig{ExternalReply: "auto"}}}
	reviewer := &fakeReviewer{}
	feedback := []source.PullRequestFeedback{
		{ID: "thread-comment:C1", ThreadID: "THREAD_1", Kind: "review_thread", Body: "a"},
		{ID: "thread-comment:C2", ThreadID: "THREAD_2", Kind: "review_thread", Body: "b"},
		{ID: "thread-comment:C3", ThreadID: "THREAD_3", Kind: "review_thread", Body: "c"},
		{ID: "thread-comment:C4", ThreadID: "THREAD_4", Kind: "review_thread", Body: "d"},
	}
	p.replyExternalReview(context.Background(), reviewer, source.PullRequest{}, feedback, "REPLY_GLOBAL", map[string]externalItemOutcome{
		"thread-comment:C1": {Outcome: "FIXED", Text: "corrigi"},
		"thread-comment:C2": {Outcome: "DEFENDED", Text: "defendo"},
		"thread-comment:C3": {Outcome: "SKIP"},
	}, "abc123", false)

	if len(reviewer.calls) != 2 {
		t.Fatalf("chamadas = %+v; esperado FIXED e DEFENDED", reviewer.calls)
	}
	got := map[string]string{}
	for _, call := range reviewer.calls {
		got[call.feedback.ID] = call.body
	}
	if got["thread-comment:C1"] != "corrigi\n\nCorrigido em abc123." {
		t.Fatalf("FIXED = %q; esperado texto com SHA", got["thread-comment:C1"])
	}
	if got["thread-comment:C2"] != "defendo" {
		t.Fatalf("DEFENDED = %q; esperado texto sem SHA", got["thread-comment:C2"])
	}
	for _, call := range reviewer.calls {
		if call.feedback.ID == "thread-comment:C3" || call.feedback.ID == "thread-comment:C4" {
			t.Fatalf("item SKIP/sem desfecho publicado: %+v", call)
		}
	}
}

func TestReplyExternalReviewAggregatesOnlyPublishableThreadless(t *testing.T) {
	t.Parallel()
	p := &Pipeline{Cfg: &config.Config{Delivery: config.DeliveryConfig{ExternalReply: "auto"}}}
	reviewer := &fakeReviewer{}
	feedback := []source.PullRequestFeedback{
		{ID: "review:R1", Kind: "review", Author: "ana", URL: "u1", Body: "corpo R1"},
		{ID: "pr-comment:IC1", Kind: "comment", Author: "caio", URL: "u2", Body: "corpo IC1"},
		{ID: "review:R2", Kind: "review", Author: "bia", Body: "corpo R2"},
		{ID: "review:R3", Kind: "review", Author: "dani", Body: "corpo R3"},
		{ID: "thread-comment:C1", ThreadID: "THREAD_1", Kind: "review_thread", Body: "corpo C1"},
	}
	p.replyExternalReview(context.Background(), reviewer, source.PullRequest{}, feedback, "REPLY_GLOBAL", map[string]externalItemOutcome{
		"review:R1":         {Outcome: "DEFENDED", Text: "ITEM_R1"},
		"pr-comment:IC1":    {Outcome: "DEFENDED", Text: "ITEM_IC1"},
		"review:R2":         {Outcome: "SKIP"},
		"thread-comment:C1": {Outcome: "FIXED", Text: "ITEM_C1"},
	}, "abc123", false)

	if len(reviewer.calls) != 2 {
		t.Fatalf("chamadas = %+v; esperado 1 thread + 1 agregado", reviewer.calls)
	}
	threadCall := reviewer.calls[0]
	if threadCall.feedback.ID != "thread-comment:C1" || !strings.Contains(threadCall.body, "Corrigido em abc123.") {
		t.Fatalf("resposta de thread = %+v; esperado FIXED com SHA", threadCall)
	}
	aggregate := reviewer.calls[1]
	if aggregate.feedback.ID != externalAggregateFeedbackID || aggregate.feedback.ThreadID != "" {
		t.Fatalf("item do agregado = %+v", aggregate.feedback)
	}
	for _, want := range []string{"review:R1", "pr-comment:IC1", "ITEM_R1", "ITEM_IC1", "REPLY_GLOBAL"} {
		if !strings.Contains(aggregate.body, want) {
			t.Fatalf("agregado sem %q:\n%s", want, aggregate.body)
		}
	}
	if strings.Contains(aggregate.body, "Corrigido em") {
		t.Fatalf("SHA não pode aparecer no agregado:\n%s", aggregate.body)
	}
	for _, unwanted := range []string{"review:R2", "review:R3", "thread-comment:C1", "ITEM_C1"} {
		if strings.Contains(aggregate.body, unwanted) {
			t.Fatalf("agregado não pode citar %q:\n%s", unwanted, aggregate.body)
		}
	}
}

func TestReplyExternalReviewDoesNotFallbackToGlobalReply(t *testing.T) {
	t.Parallel()
	p := &Pipeline{Cfg: &config.Config{Delivery: config.DeliveryConfig{ExternalReply: "auto"}}}
	reviewer := &fakeReviewer{}
	feedback := []source.PullRequestFeedback{
		{ID: "thread-comment:C1", ThreadID: "THREAD_1", Kind: "review_thread", Body: "a"},
		{ID: "review:R1", Kind: "review", Author: "ana", Body: "b"},
	}
	p.replyExternalReview(context.Background(), reviewer, source.PullRequest{}, feedback, "REPLY_GLOBAL", nil, "abc123", false)
	if len(reviewer.calls) != 0 {
		t.Fatalf("sem ITEM_REPLY não pode publicar: %+v", reviewer.calls)
	}
}

func TestReplyExternalReviewWithoutReplyHeaderStartsWithList(t *testing.T) {
	t.Parallel()
	p := &Pipeline{Cfg: &config.Config{Delivery: config.DeliveryConfig{ExternalReply: "auto"}}}
	reviewer := &fakeReviewer{}
	p.replyExternalReview(context.Background(), reviewer, source.PullRequest{}, []source.PullRequestFeedback{
		{ID: "review:R1", Kind: "review", Author: "ana", Body: "corpo"},
	}, "", map[string]externalItemOutcome{
		"review:R1": {Outcome: "DEFENDED", Text: "ITEM_R1"},
	}, "", false)
	if len(reviewer.calls) != 1 {
		t.Fatalf("chamadas = %+v; esperado apenas o agregado", reviewer.calls)
	}
	body := reviewer.calls[0].body
	if !strings.HasPrefix(body, "Itens de feedback sem thread nesta rodada:") {
		t.Fatalf("agregado deveria começar pela lista:\n%s", body)
	}
	if strings.Contains(body, "feedback verificado") {
		t.Fatalf("agregado não pode usar a mensagem padrão antiga:\n%s", body)
	}
}

func TestReplyExternalReviewTreatsWhitespaceThreadAsTopLevel(t *testing.T) {
	t.Parallel()
	p := &Pipeline{Cfg: &config.Config{Delivery: config.DeliveryConfig{ExternalReply: "auto"}}}
	reviewer := &fakeReviewer{}
	feedback := []source.PullRequestFeedback{
		{ID: "pr-comment:IC1", ThreadID: "   ", Kind: "comment", Body: "a"},
	}
	p.replyExternalReview(context.Background(), reviewer, source.PullRequest{}, feedback, "REPLY_GLOBAL", map[string]externalItemOutcome{
		"pr-comment:IC1": {Outcome: "DEFENDED", Text: "ITEM_IC1"},
	}, "", false)

	if len(reviewer.calls) != 1 {
		t.Fatalf("chamadas = %+v; esperado apenas o agregado", reviewer.calls)
	}
	if reviewer.calls[0].feedback.ID != externalAggregateFeedbackID || reviewer.calls[0].feedback.ThreadID != "" {
		t.Fatalf("chamada = %+v; thread só com espaços deve entrar no agregado", reviewer.calls[0])
	}
	if !strings.Contains(reviewer.calls[0].body, "pr-comment:IC1") {
		t.Fatalf("agregado sem o ID:\n%s", reviewer.calls[0].body)
	}
}

func TestReplyExternalReviewNeverDoesNotPublish(t *testing.T) {
	t.Parallel()
	p := &Pipeline{Cfg: &config.Config{Delivery: config.DeliveryConfig{ExternalReply: "never"}}}
	reviewer := &fakeReviewer{}
	feedback := []source.PullRequestFeedback{
		{ID: "thread-comment:C1", ThreadID: "THREAD_1", Kind: "review_thread", Body: "a"},
		{ID: "pr-comment:IC1", Kind: "comment", Body: "b"},
	}
	p.replyExternalReview(context.Background(), reviewer, source.PullRequest{}, feedback, "REPLY", map[string]externalItemOutcome{
		"thread-comment:C1": {Outcome: "FIXED", Text: "corrigi"},
		"pr-comment:IC1":    {Outcome: "DEFENDED", Text: "defendo"},
	}, "abc", false)
	if len(reviewer.calls) != 0 {
		t.Fatalf("external_reply=never publicou: %+v", reviewer.calls)
	}
}

func TestReplyExternalReviewConflictDoesNotPublish(t *testing.T) {
	t.Parallel()
	p := &Pipeline{Cfg: &config.Config{Delivery: config.DeliveryConfig{ExternalReply: "auto_unless_conflict"}}}
	reviewer := &fakeReviewer{}
	feedback := []source.PullRequestFeedback{
		{ID: "thread-comment:C1", ThreadID: "THREAD_1", Kind: "review_thread", Body: "a"},
		{ID: "pr-comment:IC1", Kind: "comment", Body: "b"},
	}
	p.replyExternalReview(context.Background(), reviewer, source.PullRequest{}, feedback, "REPLY", nil, "", true)
	if len(reviewer.calls) != 0 {
		t.Fatalf("conflito publicou: %+v", reviewer.calls)
	}
}

func TestReplyExternalReviewConflictPublishesGlobalMessage(t *testing.T) {
	t.Parallel()
	p := &Pipeline{Cfg: &config.Config{Delivery: config.DeliveryConfig{ExternalReply: "auto"}}}
	reviewer := &fakeReviewer{}
	feedback := []source.PullRequestFeedback{
		{ID: "thread-comment:C1", ThreadID: "THREAD_1", Kind: "review_thread", Body: "a"},
		{ID: "pr-comment:IC1", Kind: "comment", Body: "b"},
	}
	p.replyExternalReview(context.Background(), reviewer, source.PullRequest{}, feedback, "MENSAGEM_GLOBAL", map[string]externalItemOutcome{
		"thread-comment:C1": {Outcome: "SKIP"},
	}, "abc", true)
	if len(reviewer.calls) != 2 {
		t.Fatalf("chamadas = %+v; conflito deve responder thread e agregado", reviewer.calls)
	}
	for _, call := range reviewer.calls {
		if call.body != "MENSAGEM_GLOBAL" && !strings.HasPrefix(call.body, "MENSAGEM_GLOBAL\n\n") {
			t.Fatalf("conflito deveria publicar a mensagem global: %+v", call)
		}
	}
	if !strings.Contains(reviewer.calls[1].body, "pr-comment:IC1") {
		t.Fatalf("agregado de conflito sem o item sem thread:\n%s", reviewer.calls[1].body)
	}
}

func TestReplyExternalReviewRepliesAllowlistedBot(t *testing.T) {
	t.Parallel()
	p := &Pipeline{Cfg: &config.Config{Delivery: config.DeliveryConfig{
		ExternalReply:      "auto",
		ExternalReviewBots: []string{"review-app"},
	}}}
	run := &RunState{}
	pending := p.pendingExternalFeedback(run, []source.PullRequestFeedback{
		{ID: "review:bot", Kind: "review", Author: "review-app", IsBot: true, Body: "review de app"},
		{ID: "pr-comment:human", Kind: "comment", Author: "ana", Body: "ajuste humano"},
	})
	if len(pending) != 2 {
		t.Fatalf("pending = %+v; bot allowlistado deveria passar", pending)
	}
	reviewer := &fakeReviewer{}
	p.replyExternalReview(context.Background(), reviewer, source.PullRequest{}, pending, "REPLY", map[string]externalItemOutcome{
		"review:bot":       {Outcome: "DEFENDED", Text: "ITEM_BOT"},
		"pr-comment:human": {Outcome: "FIXED", Text: "ITEM_HUMAN"},
	}, "abc", false)
	if len(reviewer.calls) != 1 {
		t.Fatalf("chamadas = %+v; esperado um agregado", reviewer.calls)
	}
	for _, want := range []string{"review:bot", "pr-comment:human", "ITEM_BOT", "ITEM_HUMAN"} {
		if !strings.Contains(reviewer.calls[0].body, want) {
			t.Fatalf("agregado sem %q:\n%s", want, reviewer.calls[0].body)
		}
	}
}

func TestParseExternalVerdictCommit(t *testing.T) {
	t.Parallel()
	verdict := parseExternalVerdict(strings.Join([]string{
		"DECISION: FIXED",
		"commit: fix(review): primeiro",
		"  COMMIT: fix(review): último  ",
		"DETAILS: x",
	}, "\n"))
	if !verdict.CommitPresent {
		t.Fatal("COMMIT ausente não foi capturado")
	}
	if verdict.Commit != "fix(review): último" {
		t.Fatalf("Commit = %q; esperado a última linha", verdict.Commit)
	}
	if got := parseExternalVerdict("DECISION: NO_ACTION\n"); got.CommitPresent {
		t.Fatalf("COMMIT inexistente não deveria ser marcado: %+v", got)
	}
}

func TestExternalCommitSubject(t *testing.T) {
	t.Parallel()
	if _, failure := externalCommitSubject(externalVerdict{Decision: "FIXED"}); failure.Reason != "missing" {
		t.Fatalf("failure = %+v; esperado missing", failure)
	}
	if _, failure := externalCommitSubject(externalVerdict{CommitPresent: true, Commit: "AIW: x"}); failure.Reason != "aiw_prefix" {
		t.Fatalf("failure = %+v; esperado aiw_prefix", failure)
	}
	if subject, failure := externalCommitSubject(externalVerdict{CommitPresent: true, Commit: " fix(review): ok "}); !failure.ok() || subject != "fix(review): ok" {
		t.Fatalf("subject = %q failure = %+v", subject, failure)
	}
}

func TestParseExternalVerdictItemOutcomes(t *testing.T) {
	t.Parallel()
	text := strings.Join([]string{
		"decision: fixed",
		"REPLY: corrigido",
		"  ITEM_REPLY: review:R_1 | FIXED | parsing corrigido",
		"item_reply: thread-comment:C_external | defended | timeout | coberto",
		"ITEM_REPLY: pr-comment:IC_1 | SKIP |",
		"ITEM_REPLY: review:R_1 | DEFENDED | mudou de ideia",
		"ITEM_REPLY: review:R_2 | FIXED |",
		"ITEM_REPLY: review:R_3 | UNKNOWN | x",
		"ITEM_REPLY: review:R_4 | texto antigo",
		"ITEM_REPLY: sem separador",
		"ITEM_REPLY:  | FIXED | sem id",
		"ITEM_REPLY: review:R_5",
		"DETAILS:",
		"- ajuste aplicado",
	}, "\n")
	verdict := parseExternalVerdict(text)
	if verdict.Decision != "FIXED" || verdict.Reply != "corrigido" {
		t.Fatalf("verdict = %+v", verdict)
	}
	want := map[string]externalItemOutcome{
		"review:R_1":                {Outcome: "DEFENDED", Text: "mudou de ideia"},
		"thread-comment:C_external": {Outcome: "DEFENDED", Text: "timeout | coberto"},
		"pr-comment:IC_1":           {Outcome: "SKIP"},
	}
	if len(verdict.ItemOutcomes) != len(want) {
		t.Fatalf("ItemOutcomes = %+v", verdict.ItemOutcomes)
	}
	for id, expected := range want {
		if got := verdict.ItemOutcomes[id]; got != expected {
			t.Fatalf("ItemOutcomes[%q] = %+v; esperado %+v", id, got, expected)
		}
	}
	if !strings.Contains(verdict.Details, "ajuste aplicado") {
		t.Fatalf("Details = %q", verdict.Details)
	}
}

func TestParseExternalVerdictInitializesItemOutcomes(t *testing.T) {
	t.Parallel()
	verdict := parseExternalVerdict("DECISION: NO_ACTION\n")
	if verdict.ItemOutcomes == nil {
		t.Fatal("ItemOutcomes deveria ser inicializado")
	}
	if len(verdict.ItemOutcomes) != 0 {
		t.Fatalf("ItemOutcomes = %+v; esperado vazio", verdict.ItemOutcomes)
	}
}

func TestExternalReviewSkipMarksProcessedSilently(t *testing.T) {
	t.Parallel()
	p, _, run, wt, reviewer, trace := externalReviewHandlerScenario(t, "run-skip", "auto", 0, 3)
	feedback := []source.PullRequestFeedback{
		{ID: "thread-comment:C1", ThreadID: "THREAD_1", Kind: "review_thread", Author: "ana", Body: "já corrigido"},
		{ID: "pr-comment:IC1", Kind: "comment", Author: "bia", Body: "pedido de revisão"},
	}
	run.ExternalReview.AnalysisSeq = 1
	writeTestFile(t, filepath.Join(run.Worktree, ".aiw-run", "external-review-round-2.md"),
		"DECISION: NO_ACTION\nREPLY: ok\n"+
			"ITEM_REPLY: thread-comment:C1 | SKIP | já respondido\n"+
			"ITEM_REPLY: pr-comment:IC1 | SKIP | pedido de revisão\n"+
			"DETAILS: nada a fazer\n")

	outcome, err := p.handleExternalReview(context.Background(), run, trace, wt, reviewer, source.PullRequest{URL: "https://github.com/o/r/pull/1"}, externalReviewRequest{Feedback: feedback}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !outcome.Handled || outcome.Fixed {
		t.Fatalf("outcome = %+v", outcome)
	}
	if len(reviewer.calls) != 0 {
		t.Fatalf("SKIP não pode publicar: %+v", reviewer.calls)
	}
	assertIDs(t, run.ExternalReview.Processed, []string{"thread-comment:C1", "pr-comment:IC1"})
	if len(run.ExternalReview.PendingDecision) != 0 {
		t.Fatalf("PendingDecision = %+v; esperado vazio", run.ExternalReview.PendingDecision)
	}
}

func TestExternalReviewNoActionProcessesOnlyRecognizedOutcomes(t *testing.T) {
	t.Parallel()
	p, _, run, wt, reviewer, trace := externalReviewHandlerScenario(t, "run-selective", "auto", 0, 3)
	feedback := []source.PullRequestFeedback{
		{ID: "thread-comment:C1", ThreadID: "THREAD_1", Kind: "review_thread", Author: "ana", Body: "ponto"},
		{ID: "pr-comment:IC1", Kind: "comment", Author: "bia", Body: "corrigir"},
		{ID: "pr-comment:IC2", Kind: "comment", Author: "caio", Body: "sem desfecho"},
	}
	run.ExternalReview.AnalysisSeq = 1
	writeTestFile(t, filepath.Join(run.Worktree, ".aiw-run", "external-review-round-2.md"),
		"DECISION: NO_ACTION\nREPLY: CABEÇALHO\n"+
			"ITEM_REPLY: thread-comment:C1 | DEFENDED | defesa técnica\n"+
			"ITEM_REPLY: pr-comment:IC1 | FIXED | corrigido na rodada\n"+
			"DETAILS: ajuste aplicado\n")

	outcome, err := p.handleExternalReview(context.Background(), run, trace, wt, reviewer, source.PullRequest{URL: "https://github.com/o/r/pull/1"}, externalReviewRequest{Feedback: feedback}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !outcome.Handled || outcome.Fixed {
		t.Fatalf("outcome = %+v", outcome)
	}
	if len(reviewer.calls) != 2 {
		t.Fatalf("chamadas = %+v; esperado thread + agregado", reviewer.calls)
	}
	if reviewer.calls[0].feedback.ID != "thread-comment:C1" || reviewer.calls[0].body != "defesa técnica" {
		t.Fatalf("thread = %+v", reviewer.calls[0])
	}
	aggregate := reviewer.calls[1]
	if !strings.Contains(aggregate.body, "pr-comment:IC1") || !strings.Contains(aggregate.body, "corrigido na rodada") {
		t.Fatalf("agregado sem o item publicável:\n%s", aggregate.body)
	}
	if strings.Contains(aggregate.body, "pr-comment:IC2") || strings.Contains(aggregate.body, "thread-comment:C1") {
		t.Fatalf("agregado não pode citar item sem desfecho/com thread:\n%s", aggregate.body)
	}
	assertIDs(t, run.ExternalReview.Processed, []string{"thread-comment:C1", "pr-comment:IC1"})
	if pending := p.pendingExternalFeedback(run, feedback); len(pending) != 1 || pending[0].ID != "pr-comment:IC2" {
		t.Fatalf("item sem desfecho deveria continuar pendente: %+v", pending)
	}
}

func externalReviewHandlerScenario(t *testing.T, runID, replyPolicy string, rounds, maxRounds int) (*Pipeline, *config.Config, *RunState, *worktree.Worktree, *fakeReviewer, telemetry.Trace) {
	t.Helper()
	_, cfg, ref, task := setupProject(t, "    spec: false\n    plan: false\n")
	cfg.Delivery.ExternalReply = replyPolicy
	cfg.Delivery.MaxFixRounds = maxRounds
	run, wt := seedDeliveryRun(t, cfg, task, ref, runID, DeliveryModeLocal)
	run.ExternalReview = &ExternalReviewState{Rounds: rounds}
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()
	trace := p.Telemetry.Start(context.Background(), telemetry.TraceInfo{ID: runID, Name: "test.external"})
	t.Cleanup(func() { trace.End(nil, nil) })
	return p, cfg, run, wt, &fakeReviewer{}, trace
}

func externalReviewConflictFeedback() []source.PullRequestFeedback {
	return []source.PullRequestFeedback{
		{ID: "thread-comment:C_external", ThreadID: "THREAD_open", Kind: "review_thread", Body: "force-conflict: cubra o timeout"},
		{ID: "review:R_changes", Kind: "review", Body: "force-conflict: ajuste o parsing"},
	}
}

func assertIDs(t *testing.T, got, want []string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("IDs = %v; esperado %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("IDs = %v; esperado %v", got, want)
		}
	}
}

func TestExternalReviewConflictRepliesWithAuto(t *testing.T) {
	t.Parallel()
	p, cfg, run, wt, reviewer, trace := externalReviewHandlerScenario(t, "run-conflict-auto", "auto", 0, 3)
	feedback := externalReviewConflictFeedback()
	run.ExternalReview.AnalysisSeq = 1
	writeTestFile(t, filepath.Join(run.Worktree, ".aiw-run", "external-review-round-2.md"),
		"DECISION: CONFLICT\nREPLY: conflito de escopo\n"+
			"ITEM_REPLY: thread-comment:C_external | precisa decidir o timeout\n"+
			"DETAILS: o pedido muda a spec\n")

	outcome, err := p.handleExternalReview(context.Background(), run, trace, wt, reviewer, source.PullRequest{URL: "https://github.com/o/r/pull/1"}, externalReviewRequest{Feedback: feedback}, 0)
	if !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("err = %v; esperado ErrDeliveryPending", err)
	}
	if !outcome.Handled {
		t.Fatalf("outcome = %+v; esperado Handled", outcome)
	}

	if len(reviewer.calls) != 2 {
		t.Fatalf("chamadas = %+v; esperado 1 thread + 1 agregado", reviewer.calls)
	}
	threadCall := reviewer.calls[0]
	if threadCall.feedback.ID != "thread-comment:C_external" || threadCall.feedback.ThreadID != "THREAD_open" {
		t.Fatalf("resposta de thread = %+v", threadCall)
	}
	for _, want := range []string{"CONFLICT", "aguarda decisão humana", "o pedido muda a spec"} {
		if !strings.Contains(threadCall.body, want) {
			t.Fatalf("corpo da thread sem %q:\n%s", want, threadCall.body)
		}
	}
	if strings.Contains(threadCall.body, "precisa decidir o timeout") {
		t.Fatalf("conflito não pode usar o ITEM_REPLY local:\n%s", threadCall.body)
	}
	aggregate := reviewer.calls[1]
	if aggregate.feedback.ID != externalAggregateFeedbackID || aggregate.feedback.ThreadID != "" {
		t.Fatalf("item do agregado = %+v", aggregate.feedback)
	}
	for _, want := range []string{"review:R_changes", "o pedido muda a spec", "decisão humana"} {
		if !strings.Contains(aggregate.body, want) {
			t.Fatalf("agregado sem %q:\n%s", want, aggregate.body)
		}
	}
	if strings.Contains(aggregate.body, "thread-comment:C_external") {
		t.Fatalf("agregado não pode citar item com thread:\n%s", aggregate.body)
	}

	if run.ExternalReview.ConflictPath == "" {
		t.Fatalf("ConflictPath vazio: %+v", run.ExternalReview)
	}
	if len(run.ExternalReview.Processed) != 0 {
		t.Fatalf("conflito não pode marcar Processed: %+v", run.ExternalReview.Processed)
	}
	assertIDs(t, run.ExternalReview.PendingDecision, []string{"thread-comment:C_external", "review:R_changes"})

	pending := p.pendingExternalFeedback(run, feedback)
	if len(pending) != 2 {
		t.Fatalf("pending = %+v; conflito não pode esvaziar a fila", pending)
	}

	loaded, err := LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	assertIDs(t, loaded.ExternalReview.PendingDecision, []string{"thread-comment:C_external", "review:R_changes"})
}

func TestExternalReviewConflictReplyPolicy(t *testing.T) {
	t.Parallel()
	for _, policy := range []string{"auto_unless_conflict", "never"} {
		t.Run(policy, func(t *testing.T) {
			p, _, run, wt, reviewer, trace := externalReviewHandlerScenario(t, "run-conflict-"+policy, policy, 0, 3)
			feedback := externalReviewConflictFeedback()

			_, err := p.handleExternalReview(context.Background(), run, trace, wt, reviewer, source.PullRequest{URL: "https://github.com/o/r/pull/1"}, externalReviewRequest{Feedback: feedback}, 0)
			if !errors.Is(err, ErrDeliveryPending) {
				t.Fatalf("err = %v; esperado ErrDeliveryPending", err)
			}
			if len(reviewer.calls) != 0 || len(reviewer.replies) != 0 {
				t.Fatalf("política %s publicou em conflito: %+v", policy, reviewer.calls)
			}
			if len(run.ExternalReview.Processed) != 0 {
				t.Fatalf("conflito não pode marcar Processed: %+v", run.ExternalReview.Processed)
			}
			assertIDs(t, run.ExternalReview.PendingDecision, []string{"thread-comment:C_external", "review:R_changes"})
			if pending := p.pendingExternalFeedback(run, feedback); len(pending) != 2 {
				t.Fatalf("pending = %+v; conflito não pode esvaziar a fila", pending)
			}
		})
	}
}

func TestExternalReviewLimitRepliesWithAuto(t *testing.T) {
	t.Parallel()
	p, cfg, run, wt, reviewer, trace := externalReviewHandlerScenario(t, "run-limit-auto", "auto", 2, 2)
	feedback := externalReviewConflictFeedback()
	run.ExternalReview.PendingDecision = []string{"thread-comment:C_external", "review:R_changes"}
	if err := SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}

	outcome, err := p.handleExternalReview(context.Background(), run, trace, wt, reviewer, source.PullRequest{URL: "https://github.com/o/r/pull/1"}, externalReviewRequest{Feedback: feedback}, 0)
	if !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("err = %v; esperado ErrDeliveryPending", err)
	}
	if !outcome.Handled {
		t.Fatalf("outcome = %+v; esperado Handled", outcome)
	}
	if len(reviewer.calls) != 0 {
		t.Fatalf("chamadas = %+v; pendência de decisão humana não pode responder de novo", reviewer.calls)
	}
	if run.ExternalReview.Rounds != 2 {
		t.Fatalf("Rounds = %d; esperado 2", run.ExternalReview.Rounds)
	}
	if len(run.ExternalReview.Processed) != 0 {
		t.Fatalf("limite não pode marcar Processed: %+v", run.ExternalReview.Processed)
	}
	assertIDs(t, run.ExternalReview.PendingDecision, []string{"thread-comment:C_external", "review:R_changes"})

	loaded, err := LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.ExternalReview.Rounds != 2 {
		t.Fatalf("Rounds persistido = %d; esperado 2", loaded.ExternalReview.Rounds)
	}
	assertIDs(t, loaded.ExternalReview.PendingDecision, []string{"thread-comment:C_external", "review:R_changes"})

	if _, err := p.handleExternalReview(context.Background(), loaded, trace, wt, reviewer, source.PullRequest{URL: "https://github.com/o/r/pull/1"}, externalReviewRequest{Feedback: feedback}, 0); !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("segunda passagem = %v; esperado ErrDeliveryPending", err)
	}
	if loaded.ExternalReview.Rounds != 2 {
		t.Fatalf("Rounds = %d; limite não pode resetar", loaded.ExternalReview.Rounds)
	}
	if len(reviewer.calls) != 0 {
		t.Fatalf("chamadas = %d; esperado 0 (pending_decision bloqueia nova passagem)", len(reviewer.calls))
	}
	if pending := p.pendingExternalFeedback(loaded, feedback); len(pending) != 2 {
		t.Fatalf("pending = %+v; limite não pode esvaziar a fila", pending)
	}
}

func TestExternalReviewLimitReplyPolicy(t *testing.T) {
	t.Parallel()
	for _, policy := range []string{"auto_unless_conflict", "never"} {
		t.Run(policy, func(t *testing.T) {
			p, _, run, wt, reviewer, trace := externalReviewHandlerScenario(t, "run-limit-"+policy, policy, 2, 2)
			feedback := externalReviewConflictFeedback()
			run.ExternalReview.PendingDecision = []string{"thread-comment:C_external", "review:R_changes"}

			_, err := p.handleExternalReview(context.Background(), run, trace, wt, reviewer, source.PullRequest{URL: "https://github.com/o/r/pull/1"}, externalReviewRequest{Feedback: feedback}, 0)
			if !errors.Is(err, ErrDeliveryPending) {
				t.Fatalf("err = %v; esperado ErrDeliveryPending", err)
			}
			if len(reviewer.calls) != 0 || len(reviewer.replies) != 0 {
				t.Fatalf("política %s publicou no limite: %+v", policy, reviewer.calls)
			}
			if run.ExternalReview.Rounds != 2 {
				t.Fatalf("Rounds = %d; esperado 2", run.ExternalReview.Rounds)
			}
			if len(run.ExternalReview.Processed) != 0 {
				t.Fatalf("limite não pode marcar Processed: %+v", run.ExternalReview.Processed)
			}
			assertIDs(t, run.ExternalReview.PendingDecision, []string{"thread-comment:C_external", "review:R_changes"})
			if pending := p.pendingExternalFeedback(run, feedback); len(pending) != 2 {
				t.Fatalf("pending = %+v; limite não pode esvaziar a fila", pending)
			}
		})
	}
}

func TestExternalReviewNoPendingKeepsPendingDecision(t *testing.T) {
	t.Parallel()
	p, cfg, run, wt, reviewer, trace := externalReviewHandlerScenario(t, "run-no-pending", "auto_unless_conflict", 1, 3)
	run.ExternalReview.PendingDecision = []string{"review:old"}
	if err := SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}

	outcome, err := p.handleExternalReview(context.Background(), run, trace, wt, reviewer, source.PullRequest{URL: "https://github.com/o/r/pull/1"}, externalReviewRequest{}, 0)
	if !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("err = %v; esperado ErrDeliveryPending", err)
	}
	if !outcome.Handled {
		t.Fatalf("outcome = %+v; pendência de decisão deveria ser tratada", outcome)
	}
	if len(run.ExternalReview.PendingDecision) != 1 || run.ExternalReview.PendingDecision[0] != "review:old" {
		t.Fatalf("PendingDecision = %+v; esperado intacto", run.ExternalReview.PendingDecision)
	}
	loaded, err := LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded.ExternalReview.PendingDecision) != 1 || loaded.ExternalReview.PendingDecision[0] != "review:old" {
		t.Fatalf("PendingDecision persistido = %+v; esperado intacto", loaded.ExternalReview.PendingDecision)
	}

	t.Run("sem estado de review externo", func(t *testing.T) {
		p, cfg, run, wt, reviewer, trace := externalReviewHandlerScenario(t, "run-no-external-state", "auto_unless_conflict", 0, 3)
		run.ExternalReview = nil
		if err := SaveRun(cfg, run); err != nil {
			t.Fatal(err)
		}
		outcome, err := p.handleExternalReview(context.Background(), run, trace, wt, reviewer, source.PullRequest{URL: "https://github.com/o/r/pull/1"}, externalReviewRequest{}, 0)
		if err != nil {
			t.Fatal(err)
		}
		if outcome.Handled {
			t.Fatalf("outcome = %+v; sem feedback não deveria ser tratado", outcome)
		}
		loaded, err := LoadRun(cfg, run.ID)
		if err != nil {
			t.Fatal(err)
		}
		if loaded.ExternalReview != nil {
			t.Fatalf("run sem review externo não deveria persistir estado: %+v", loaded.ExternalReview)
		}
	})
}

func TestSetExternalPendingDecisionFiltersSyntheticIDs(t *testing.T) {
	t.Parallel()
	p := &Pipeline{Cfg: &config.Config{}}
	run := &RunState{}
	p.setExternalPendingDecision(run, []source.PullRequestFeedback{
		{ID: "review:R1"},
		{ID: ""},
		{ID: "   "},
		{ID: externalAggregateFeedbackID},
		{ID: "review:R1"},
	}, PendingDecisionReasonLimit, nil)
	assertIDs(t, run.ExternalReview.PendingDecision, []string{"review:R1"})
	if got := run.ExternalReview.PendingDecisionReasons["review:R1"]; got != PendingDecisionReasonLimit {
		t.Fatalf("motivo = %q; esperado %q", got, PendingDecisionReasonLimit)
	}
}

func newReReviewTestPipeline(t *testing.T, commands map[string]string) (*Pipeline, *config.Config, *RunState) {
	t.Helper()
	cfg := &config.Config{Root: t.TempDir(), Delivery: config.DeliveryConfig{
		ExternalReply:             "never",
		ExternalReviewBotCommands: commands,
	}}
	run := &RunState{ID: "run-rereview", Worktree: t.TempDir(), PRURL: "https://github.com/o/r/pull/1"}
	if err := os.MkdirAll(filepath.Join(cfg.RunsDir(), run.ID), 0o755); err != nil {
		t.Fatal(err)
	}
	p := &Pipeline{Cfg: cfg, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	return p, cfg, run
}

func installReReviewGH(t *testing.T, exitCode int) string {
	t.Helper()
	dir := t.TempDir()
	logPath := filepath.Join(dir, "gh.log")
	script := fmt.Sprintf("#!/bin/sh\necho \"$@\" >> \"$GH_LOG\"\nexit %d\n", exitCode)
	if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("GH_LOG", logPath)
	return logPath
}

func rereviewEvents(t *testing.T, cfg *config.Config, runID string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, event := range readEvents(t, cfg, runID) {
		if event["name"] == "external_review.rereview" {
			out = append(out, event)
		}
	}
	return out
}

func TestRequestExternalReReviewHumansAndBots(t *testing.T) {
	logPath := installReReviewGH(t, 0)
	p, cfg, run := newReReviewTestPipeline(t, map[string]string{
		"review-app": "@review-app review",
	})
	reviewer := &fakeReviewer{}
	feedback := []source.PullRequestFeedback{
		{ID: "review:R1", Author: "ana"},
		{ID: "review:R2", Author: "ANA"},
		{ID: "review:R3", Author: "review-app", IsBot: true},
		{ID: "review:R4", Author: "caio"},
		{ID: "review:R5", Author: "bot2[bot]"},
	}
	outcomes := map[string]externalItemOutcome{
		"review:R1": {Outcome: "FIXED", Text: "x"},
		"review:R2": {Outcome: "FIXED", Text: "x"},
		"review:R3": {Outcome: "FIXED", Text: "x"},
		"review:R4": {Outcome: "DEFENDED", Text: "y"},
		"review:R5": {Outcome: "SKIP"},
	}
	p.requestExternalReReview(context.Background(), run, &worktree.Worktree{Path: run.Worktree}, reviewer, source.PullRequest{URL: run.PRURL}, feedback, outcomes, 2, nil)

	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	log := string(data)
	if !strings.Contains(log, "pr edit https://github.com/o/r/pull/1 --add-reviewer ana") {
		t.Fatalf("pedido humano ausente:\n%s", log)
	}
	if strings.Count(log, "--add-reviewer ana") != 1 {
		t.Fatalf("dedupe case-insensitive não aplicado:\n%s", log)
	}
	for _, unwanted := range []string{"caio", "bot2"} {
		if strings.Contains(log, unwanted) {
			t.Fatalf("autor %q não deveria receber pedido:\n%s", unwanted, log)
		}
	}
	if len(reviewer.calls) != 1 {
		t.Fatalf("comentários de bot = %+v; esperado um", reviewer.calls)
	}
	if reviewer.calls[0].feedback.ID != "external-review:rereview" || reviewer.calls[0].feedback.ThreadID != "" || reviewer.calls[0].body != "@review-app review" {
		t.Fatalf("comentário de bot = %+v", reviewer.calls[0])
	}

	events := rereviewEvents(t, cfg, run.ID)
	if len(events) != 2 {
		t.Fatalf("eventos = %+v; esperado humano e bot", events)
	}
	byKind := map[string]map[string]any{}
	for _, event := range events {
		byKind[event["kind"].(string)] = event
	}
	if byKind["human"]["status"] != "requested" || byKind["bot"]["status"] != "requested" {
		t.Fatalf("eventos = %+v", events)
	}
}

func TestRequestExternalReReviewBotWithoutCommandWarns(t *testing.T) {
	t.Parallel()
	p, cfg, run := newReReviewTestPipeline(t, nil)
	reviewer := &fakeReviewer{}
	feedback := []source.PullRequestFeedback{{ID: "review:R1", Author: "review-app", IsBot: true}}
	outcomes := map[string]externalItemOutcome{"review:R1": {Outcome: "FIXED", Text: "x"}}
	p.requestExternalReReview(context.Background(), run, &worktree.Worktree{Path: run.Worktree}, reviewer, source.PullRequest{URL: run.PRURL}, feedback, outcomes, 1, nil)

	if len(reviewer.calls) != 0 {
		t.Fatalf("bot sem comando não deveria publicar: %+v", reviewer.calls)
	}
	events := rereviewEvents(t, cfg, run.ID)
	if len(events) != 1 || events[0]["status"] != "skipped" || events[0]["reason"] != "bot_command_missing" {
		t.Fatalf("evento = %+v; esperado skipped/bot_command_missing", events)
	}
}

func TestRequestExternalReReviewHumanFailureDoesNotBlock(t *testing.T) {
	installReReviewGH(t, 1)
	p, cfg, run := newReReviewTestPipeline(t, nil)
	reviewer := &fakeReviewer{}
	feedback := []source.PullRequestFeedback{{ID: "review:R1", Author: "ana"}}
	outcomes := map[string]externalItemOutcome{"review:R1": {Outcome: "FIXED", Text: "x"}}
	p.requestExternalReReview(context.Background(), run, &worktree.Worktree{Path: run.Worktree}, reviewer, source.PullRequest{URL: run.PRURL}, feedback, outcomes, 1, nil)

	events := rereviewEvents(t, cfg, run.ID)
	if len(events) != 1 || events[0]["status"] != "failed" {
		t.Fatalf("evento = %+v; esperado failed", events)
	}
	if message, _ := events[0]["error"].(string); message == "" {
		t.Fatalf("evento de falha sem erro: %+v", events[0])
	}
}
