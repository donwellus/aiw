package pipeline

import (
	"context"
	"strings"
	"testing"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/source"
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
