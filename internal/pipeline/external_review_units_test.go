package pipeline

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/source"
	"github.com/donwellus/aiw/internal/telemetry"
	"github.com/donwellus/aiw/internal/worktree"
)

func TestPendingExternalFeedbackFiltersBotsByDefault(t *testing.T) {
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
		[]source.PullRequestFeedback{{ID: "pr-comment:IC_bot", Author: "review-app", IsBot: true, Body: "automatic reviews paused"}},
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

func TestReplyExternalReviewAggregatesThreadlessFeedback(t *testing.T) {
	p := &Pipeline{Cfg: &config.Config{Delivery: config.DeliveryConfig{ExternalReply: "auto"}}}
	reviewer := &fakeReviewer{}
	feedback := []source.PullRequestFeedback{
		{ID: "review:R1", Kind: "review", Author: "ana", URL: "u1", Body: "corpo R1"},
		{ID: "pr-comment:IC1", Kind: "comment", Author: "caio", URL: "u2", Body: "corpo IC1"},
		{ID: "thread-comment:C1", ThreadID: "THREAD_1", Kind: "review_thread", Body: "corpo C1"},
	}
	p.replyExternalReview(context.Background(), reviewer, source.PullRequest{URL: "https://github.com/o/r/pull/1"}, feedback, "REPLY_GLOBAL_UNICA", map[string]string{
		"pr-comment:IC1":    "ITEM_REPLY_IC1",
		"thread-comment:C1": "ITEM_REPLY_THREAD",
	}, false)

	if len(reviewer.calls) != 2 {
		t.Fatalf("chamadas = %+v; esperado 1 thread + 1 agregado", reviewer.calls)
	}
	threadCall := reviewer.calls[0]
	if threadCall.feedback.ID != "thread-comment:C1" || threadCall.feedback.ThreadID != "THREAD_1" || threadCall.body != "ITEM_REPLY_THREAD" {
		t.Fatalf("resposta de thread = %+v", threadCall)
	}
	aggregate := reviewer.calls[1]
	if aggregate.feedback.ID != externalAggregateFeedbackID || aggregate.feedback.ThreadID != "" {
		t.Fatalf("item do agregado = %+v", aggregate.feedback)
	}
	for _, want := range []string{"review:R1", "pr-comment:IC1", "ITEM_REPLY_IC1", "REPLY_GLOBAL_UNICA"} {
		if !strings.Contains(aggregate.body, want) {
			t.Fatalf("agregado sem %q:\n%s", want, aggregate.body)
		}
	}
	if strings.Contains(aggregate.body, "thread-comment:C1") || strings.Contains(aggregate.body, "ITEM_REPLY_THREAD") {
		t.Fatalf("agregado não pode citar item com thread:\n%s", aggregate.body)
	}
	if count := strings.Count(aggregate.body, "REPLY_GLOBAL_UNICA"); count != 1 {
		t.Fatalf("REPLY global aparece %d vez(es):\n%s", count, aggregate.body)
	}
}

func TestReplyExternalReviewThreadFallback(t *testing.T) {
	p := &Pipeline{Cfg: &config.Config{Delivery: config.DeliveryConfig{ExternalReply: "auto"}}}
	reviewer := &fakeReviewer{}
	feedback := []source.PullRequestFeedback{
		{ID: "thread-comment:C1", ThreadID: "THREAD_1", Kind: "review_thread", Body: "a"},
		{ID: "thread-comment:C2", ThreadID: "THREAD_2", Kind: "review_thread", Body: "b"},
	}
	p.replyExternalReview(context.Background(), reviewer, source.PullRequest{}, feedback, "REPLY_GLOBAL", map[string]string{
		"thread-comment:C1": "ITEM_REPLY_C1",
	}, false)

	if len(reviewer.calls) != 2 {
		t.Fatalf("chamadas = %+v; esperado uma por thread e nenhum topo", reviewer.calls)
	}
	if reviewer.calls[0].feedback.ThreadID != "THREAD_1" || reviewer.calls[0].body != "ITEM_REPLY_C1" {
		t.Fatalf("thread 1 = %+v", reviewer.calls[0])
	}
	if reviewer.calls[1].feedback.ThreadID != "THREAD_2" || reviewer.calls[1].body != "REPLY_GLOBAL" {
		t.Fatalf("thread 2 = %+v; esperado fallback global", reviewer.calls[1])
	}
	for _, call := range reviewer.calls {
		if call.feedback.ID == externalAggregateFeedbackID {
			t.Fatalf("não deveria haver agregado: %+v", reviewer.calls)
		}
	}
}

func TestReplyExternalReviewThreadSpecificReplies(t *testing.T) {
	p := &Pipeline{Cfg: &config.Config{Delivery: config.DeliveryConfig{ExternalReply: "auto"}}}
	reviewer := &fakeReviewer{}
	feedback := []source.PullRequestFeedback{
		{ID: "thread-comment:C1", ThreadID: "THREAD_1", Kind: "review_thread", Body: "a"},
		{ID: "thread-comment:C2", ThreadID: "THREAD_2", Kind: "review_thread", Body: "b"},
	}
	p.replyExternalReview(context.Background(), reviewer, source.PullRequest{}, feedback, "REPLY_GLOBAL", map[string]string{
		"thread-comment:C1": "ITEM_REPLY_C1",
		"thread-comment:C2": "ITEM_REPLY_C2",
	}, false)

	if len(reviewer.calls) != 2 {
		t.Fatalf("chamadas = %+v; esperado uma por thread", reviewer.calls)
	}
	got := map[string]string{}
	for _, call := range reviewer.calls {
		got[call.feedback.ThreadID] = call.body
	}
	if got["THREAD_1"] != "ITEM_REPLY_C1" || got["THREAD_2"] != "ITEM_REPLY_C2" {
		t.Fatalf("corpos por thread = %+v; esperado respostas específicas", got)
	}
}

func TestReplyExternalReviewTreatsWhitespaceThreadAsTopLevel(t *testing.T) {
	p := &Pipeline{Cfg: &config.Config{Delivery: config.DeliveryConfig{ExternalReply: "auto"}}}
	reviewer := &fakeReviewer{}
	feedback := []source.PullRequestFeedback{
		{ID: "pr-comment:IC1", ThreadID: "   ", Kind: "comment", Body: "a"},
	}
	p.replyExternalReview(context.Background(), reviewer, source.PullRequest{}, feedback, "REPLY_GLOBAL", nil, false)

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
	p := &Pipeline{Cfg: &config.Config{Delivery: config.DeliveryConfig{ExternalReply: "never"}}}
	reviewer := &fakeReviewer{}
	feedback := []source.PullRequestFeedback{
		{ID: "thread-comment:C1", ThreadID: "THREAD_1", Kind: "review_thread", Body: "a"},
		{ID: "pr-comment:IC1", Kind: "comment", Body: "b"},
	}
	p.replyExternalReview(context.Background(), reviewer, source.PullRequest{}, feedback, "REPLY", nil, false)
	if len(reviewer.calls) != 0 {
		t.Fatalf("external_reply=never publicou: %+v", reviewer.calls)
	}
}

func TestReplyExternalReviewConflictDoesNotPublish(t *testing.T) {
	p := &Pipeline{Cfg: &config.Config{Delivery: config.DeliveryConfig{ExternalReply: "auto_unless_conflict"}}}
	reviewer := &fakeReviewer{}
	feedback := []source.PullRequestFeedback{
		{ID: "thread-comment:C1", ThreadID: "THREAD_1", Kind: "review_thread", Body: "a"},
		{ID: "pr-comment:IC1", Kind: "comment", Body: "b"},
	}
	p.replyExternalReview(context.Background(), reviewer, source.PullRequest{}, feedback, "REPLY", nil, true)
	if len(reviewer.calls) != 0 {
		t.Fatalf("conflito publicou: %+v", reviewer.calls)
	}
}

func TestReplyExternalReviewRepliesAllowlistedBot(t *testing.T) {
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
	p.replyExternalReview(context.Background(), reviewer, source.PullRequest{}, pending, "REPLY", nil, false)
	if len(reviewer.calls) != 1 {
		t.Fatalf("chamadas = %+v; esperado um agregado", reviewer.calls)
	}
	for _, want := range []string{"review:bot", "pr-comment:human"} {
		if !strings.Contains(reviewer.calls[0].body, want) {
			t.Fatalf("agregado sem %q:\n%s", want, reviewer.calls[0].body)
		}
	}
}

func TestParseExternalVerdictCommit(t *testing.T) {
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

func TestParseExternalVerdictItemReplies(t *testing.T) {
	text := strings.Join([]string{
		"decision: fixed",
		"REPLY: corrigido",
		"  ITEM_REPLY: review:R_1 | parsing corrigido",
		"item_reply: thread-comment:C_external | timeout | coberto",
		"ITEM_REPLY: pr-comment:IC_1 | sem ação necessária",
		"ITEM_REPLY: sem separador",
		"ITEM_REPLY:  | texto sem id",
		"ITEM_REPLY: review:R_2 | ",
		"ITEM_REPLY: review:R_1 | última resposta",
		"DETAILS:",
		"- ajuste aplicado",
	}, "\n")
	verdict := parseExternalVerdict(text)
	if verdict.Decision != "FIXED" || verdict.Reply != "corrigido" {
		t.Fatalf("verdict = %+v", verdict)
	}
	want := map[string]string{
		"review:R_1":                "última resposta",
		"thread-comment:C_external": "timeout | coberto",
		"pr-comment:IC_1":           "sem ação necessária",
	}
	if len(verdict.ItemReplies) != len(want) {
		t.Fatalf("ItemReplies = %+v", verdict.ItemReplies)
	}
	for id, body := range want {
		if got := verdict.ItemReplies[id]; got != body {
			t.Fatalf("ItemReplies[%q] = %q; esperado %q", id, got, body)
		}
	}
	if !strings.Contains(verdict.Details, "ajuste aplicado") {
		t.Fatalf("Details = %q", verdict.Details)
	}
}

func TestParseExternalVerdictInitializesItemReplies(t *testing.T) {
	verdict := parseExternalVerdict("DECISION: NO_ACTION\n")
	if verdict.ItemReplies == nil {
		t.Fatal("ItemReplies deveria ser inicializado")
	}
	if len(verdict.ItemReplies) != 0 {
		t.Fatalf("ItemReplies = %+v; esperado vazio", verdict.ItemReplies)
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
	p, cfg, run, wt, reviewer, trace := externalReviewHandlerScenario(t, "run-conflict-auto", "auto", 0, 3)
	feedback := externalReviewConflictFeedback()
	writeTestFile(t, filepath.Join(run.Worktree, ".aiw-run", "external-review-round-1.md"),
		"DECISION: CONFLICT\nREPLY: conflito de escopo\n"+
			"ITEM_REPLY: thread-comment:C_external | precisa decidir o timeout\n"+
			"DETAILS: o pedido muda a spec\n")

	outcome, err := p.handleExternalReview(context.Background(), run, trace, wt, reviewer, source.PullRequest{URL: "https://github.com/o/r/pull/1"}, feedback, 0)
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
	if threadCall.body != "precisa decidir o timeout" {
		t.Fatalf("corpo da thread = %q; esperado o ITEM_REPLY", threadCall.body)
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
	for _, policy := range []string{"auto_unless_conflict", "never"} {
		t.Run(policy, func(t *testing.T) {
			p, _, run, wt, reviewer, trace := externalReviewHandlerScenario(t, "run-conflict-"+policy, policy, 0, 3)
			feedback := externalReviewConflictFeedback()

			_, err := p.handleExternalReview(context.Background(), run, trace, wt, reviewer, source.PullRequest{URL: "https://github.com/o/r/pull/1"}, feedback, 0)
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
	p, cfg, run, wt, reviewer, trace := externalReviewHandlerScenario(t, "run-limit-auto", "auto", 2, 2)
	feedback := externalReviewConflictFeedback()

	outcome, err := p.handleExternalReview(context.Background(), run, trace, wt, reviewer, source.PullRequest{URL: "https://github.com/o/r/pull/1"}, feedback, 0)
	if !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("err = %v; esperado ErrDeliveryPending", err)
	}
	if !outcome.Handled {
		t.Fatalf("outcome = %+v; esperado Handled", outcome)
	}
	if len(reviewer.calls) != 2 {
		t.Fatalf("chamadas = %+v; esperado 1 thread + 1 agregado", reviewer.calls)
	}
	if reviewer.calls[0].feedback.ThreadID != "THREAD_open" {
		t.Fatalf("primeira chamada = %+v; esperado a thread", reviewer.calls[0])
	}
	if reviewer.calls[1].feedback.ID != externalAggregateFeedbackID || reviewer.calls[1].feedback.ThreadID != "" {
		t.Fatalf("item do agregado = %+v", reviewer.calls[1].feedback)
	}
	for _, want := range []string{"review externo excedeu 2 rodada(s)", "decisão humana"} {
		for _, call := range reviewer.calls {
			if !strings.Contains(call.body, want) {
				t.Fatalf("corpo sem %q:\n%s", want, call.body)
			}
		}
	}
	if !strings.Contains(reviewer.calls[1].body, "review:R_changes") {
		t.Fatalf("agregado sem o ID sem thread:\n%s", reviewer.calls[1].body)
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

	if _, err := p.handleExternalReview(context.Background(), loaded, trace, wt, reviewer, source.PullRequest{URL: "https://github.com/o/r/pull/1"}, feedback, 0); !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("segunda passagem = %v; esperado ErrDeliveryPending", err)
	}
	if loaded.ExternalReview.Rounds != 2 {
		t.Fatalf("Rounds = %d; limite não pode resetar", loaded.ExternalReview.Rounds)
	}
	if len(reviewer.calls) != 4 {
		t.Fatalf("chamadas = %d; esperado 4 (respostas repetidas são consequência aceita)", len(reviewer.calls))
	}
	if pending := p.pendingExternalFeedback(loaded, feedback); len(pending) != 2 {
		t.Fatalf("pending = %+v; limite não pode esvaziar a fila", pending)
	}
}

func TestExternalReviewLimitReplyPolicy(t *testing.T) {
	for _, policy := range []string{"auto_unless_conflict", "never"} {
		t.Run(policy, func(t *testing.T) {
			p, _, run, wt, reviewer, trace := externalReviewHandlerScenario(t, "run-limit-"+policy, policy, 2, 2)
			feedback := externalReviewConflictFeedback()

			_, err := p.handleExternalReview(context.Background(), run, trace, wt, reviewer, source.PullRequest{URL: "https://github.com/o/r/pull/1"}, feedback, 0)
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

func TestExternalReviewNoPendingClearsPendingDecision(t *testing.T) {
	p, cfg, run, wt, reviewer, trace := externalReviewHandlerScenario(t, "run-no-pending", "auto_unless_conflict", 1, 3)
	run.ExternalReview.PendingDecision = []string{"review:old"}
	if err := SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}

	outcome, err := p.handleExternalReview(context.Background(), run, trace, wt, reviewer, source.PullRequest{URL: "https://github.com/o/r/pull/1"}, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	if outcome.Handled {
		t.Fatalf("outcome = %+v; sem feedback não deveria ser tratado", outcome)
	}
	if len(run.ExternalReview.PendingDecision) != 0 {
		t.Fatalf("PendingDecision = %+v; esperado vazio", run.ExternalReview.PendingDecision)
	}
	loaded, err := LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded.ExternalReview.PendingDecision) != 0 {
		t.Fatalf("PendingDecision persistido = %+v; esperado vazio", loaded.ExternalReview.PendingDecision)
	}

	t.Run("sem estado de review externo", func(t *testing.T) {
		p, cfg, run, wt, reviewer, trace := externalReviewHandlerScenario(t, "run-no-external-state", "auto_unless_conflict", 0, 3)
		run.ExternalReview = nil
		if err := SaveRun(cfg, run); err != nil {
			t.Fatal(err)
		}
		outcome, err := p.handleExternalReview(context.Background(), run, trace, wt, reviewer, source.PullRequest{URL: "https://github.com/o/r/pull/1"}, nil, 0)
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
	p := &Pipeline{Cfg: &config.Config{}}
	run := &RunState{}
	p.setExternalPendingDecision(run, []source.PullRequestFeedback{
		{ID: "review:R1"},
		{ID: ""},
		{ID: "   "},
		{ID: externalAggregateFeedbackID},
		{ID: "review:R1"},
	})
	assertIDs(t, run.ExternalReview.PendingDecision, []string{"review:R1"})
}
