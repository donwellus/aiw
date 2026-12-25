package pipeline

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/source"
	"github.com/donwellus/aiw/internal/telemetry"
)

// holdReason é literal de propósito: prende o texto exposto em delivery.poll.
const holdReason = "feedback externo aguardando decisão humana"

type holdReviewer struct {
	fakeReviewer
	review source.PullRequestReview
}

func (r *holdReviewer) ReadPullRequestReview(context.Context, source.PullRequest) (*source.PullRequestReview, error) {
	review := r.review
	return &review, nil
}

type holdFixture struct {
	*deliveryPollFixture
	reviewer *holdReviewer
	dir      string
}

// newHoldFixture monta uma run pronta para merge (APPROVED, MERGEABLE, check
// verde), com remote para o push de FIXED e gh falso para o pedido de revisão.
func newHoldFixture(t *testing.T, merge, runID string) *holdFixture {
	t.Helper()
	installReReviewGH(t, 0)
	var base *deliveryPollFixture
	if merge == MergeModeManual {
		base = newManualDeliveryPollFixture(t, runID)
	} else {
		base = newDeliveryPollFixture(t, runID)
	}
	addGitHubRemoteMappedToBare(t, filepath.Join(base.cfg.Root, "demo"), "origin")
	f := &holdFixture{deliveryPollFixture: base, reviewer: &holdReviewer{}, dir: t.TempDir()}
	cfg := f.cfg
	cfg.Codebase.Remote = "origin"
	cfg.Delivery.ExternalReview = "consume"
	cfg.Delivery.ExternalReply = "auto"
	cfg.Delivery.MaxFixRounds = 5
	cfg.Delivery.RequireCI = boolPtr(true)
	cfg.Delivery.RequiredChecks = []string{"verify"}
	cfg.Defaults.MaxTestRetries = 0

	script := filepath.Join(f.dir, "fixer.sh")
	body := "#!/bin/sh\n" +
		"dir='" + f.dir + "'\n" +
		"n=$(( $(cat \"$dir/count\" 2>/dev/null || echo 0) + 1 ))\n" +
		"echo \"$n\" > \"$dir/count\"\n" +
		"printf '%s' \"$1\" > \"$dir/prompt-$n\"\n" +
		"if [ -f \"$dir/fail\" ]; then echo 'falha simulada' >&2; exit 1; fi\n" +
		"if grep -q 'DECISION: FIXED' \"$dir/verdict\"; then echo \"$n\" >> external-hold.txt; fi\n" +
		"cat \"$dir/verdict\"\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg.Engines["hold-fixer"] = config.EngineConfig{Driver: "exec", Command: []string{script}}
	cfg.Stages = map[string]config.StageConfig{"correct": {Engine: "hold-fixer"}}

	// O PR reflete o HEAD da branch; sem isso o resume espera o host sincronizar.
	f.stub.StatusFn = func(_ context.Context, run *RunState) (prStatus, error) {
		return prStatus{
			State: "OPEN", Mergeable: "MERGEABLE", ReviewDecision: "APPROVED",
			HeadRefOid:   strings.TrimSpace(runTestGit(t, run.Worktree, "rev-parse", "HEAD")),
			StatusChecks: []prCheck{{Name: "verify", Status: "COMPLETED", Conclusion: "SUCCESS"}},
		}, nil
	}
	f.reviewer.review.Decision = "APPROVED"
	f.pipeline.reviewerFn = func(*RunState) (source.PullRequestReviewer, error) { return f.reviewer, nil }
	return f
}

func (f *holdFixture) verdict(t *testing.T, lines ...string) {
	t.Helper()
	writeTestFile(t, filepath.Join(f.dir, "verdict"), strings.Join(lines, "\n")+"\n")
}

func (f *holdFixture) calls(t *testing.T) int {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(f.dir, "count"))
	if errors.Is(err, os.ErrNotExist) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func (f *holdFixture) prompt(t *testing.T, n int) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(f.dir, "prompt-"+strconv.Itoa(n)))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func (f *holdFixture) seedPending(t *testing.T, rounds int, ids ...string) {
	t.Helper()
	run := f.reload(t)
	run.ExternalReview = &ExternalReviewState{Rounds: rounds, PendingDecision: ids}
	if err := SaveRun(f.cfg, run); err != nil {
		t.Fatal(err)
	}
}

// restart troca o Pipeline; PollDelivery já relê a run do disco.
func (f *holdFixture) restart() {
	old := f.pipeline
	p := New(f.cfg)
	p.Telemetry = telemetry.NewRecorder()
	p.CheckProvider = f.stub
	p.Sources = old.Sources
	p.mergePRFn = old.mergePRFn
	p.reviewerFn = old.reviewerFn
	f.pipeline = p
}

func (f *holdFixture) poll(t *testing.T) *DeliveryPollResult {
	t.Helper()
	result, err := f.pipeline.PollDelivery(context.Background(), f.run.ID)
	if err != nil {
		t.Fatalf("PollDelivery: %v", err)
	}
	if result.Skipped {
		t.Fatalf("passagem pulada: %+v", result)
	}
	return result
}

// request é o pedido de uma pessoa: "resume" ou "merge".
func (f *holdFixture) request(how string) error {
	if how == "merge" {
		return f.pipeline.MergePR(context.Background(), f.run.ID)
	}
	_, err := f.pipeline.Resume(context.Background(), f.run.ID, Options{AutoApprove: true, DisableWriteBack: true})
	return err
}

func (f *holdFixture) events(t *testing.T, name string) int {
	t.Helper()
	count := 0
	for _, event := range readCIFixEvents(t, f.cfg.Root, f.run.ID) {
		if event["name"] == name {
			count++
		}
	}
	return count
}

type holdSnapshot struct {
	Calls, Rounds, Replies, Conflicts, Limits int
	Pending                                   string
}

func (f *holdFixture) snapshot(t *testing.T) holdSnapshot {
	t.Helper()
	s := holdSnapshot{
		Calls:     f.calls(t),
		Replies:   len(f.reviewer.calls),
		Conflicts: f.events(t, "external_review.conflict"),
		Limits:    f.events(t, "external_review.limit"),
	}
	if state := f.reload(t).ExternalReview; state != nil {
		s.Rounds = state.Rounds
		s.Pending = strings.Join(state.PendingDecision, ",")
	}
	return s
}

func (f *holdFixture) assertNotArmed(t *testing.T) {
	t.Helper()
	if calls := f.seam.mergeCalls(); len(calls) != 0 {
		t.Fatalf("gh pr merge não deveria ser chamado: %+v", calls)
	}
	if f.reload(t).Delivery.AutoMergeEnabled {
		t.Fatal("AutoMergeEnabled deveria ser falso")
	}
}

func (f *holdFixture) assertArmed(t *testing.T) {
	t.Helper()
	if len(f.seam.mergeCalls()) == 0 || !f.reload(t).Delivery.AutoMergeEnabled {
		t.Fatalf("auto-merge deveria estar armado: %+v", f.seam.mergeCalls())
	}
}

func assertHoldReason(t *testing.T, result *DeliveryPollResult) {
	t.Helper()
	if result.Result != DeliveryPollNeedsDecision || strings.TrimSpace(result.Reason) == "" {
		t.Fatalf("resultado = %+v; esperado needs_decision com motivo", result)
	}
}

// assertHeldPoll executa uma passagem periódica e exige que ela não tenha efeito.
func (f *holdFixture) assertHeldPoll(t *testing.T) {
	t.Helper()
	before := f.snapshot(t)
	result := f.poll(t)
	if after := f.snapshot(t); after != before {
		t.Fatalf("passagem teve efeito:\nantes  %+v\ndepois %+v", before, after)
	}
	assertHoldReason(t, result)
	event := lastEvent(t, f.cfg.Root, f.run.ID, "delivery.poll")
	if reason, _ := event["reason"].(string); strings.TrimSpace(reason) == "" || event["result"] != DeliveryPollNeedsDecision {
		t.Fatalf("delivery.poll = %+v", event)
	}
	run := f.reload(t)
	if eligible, reason := DeliveryPollEligible(run, NormalizeDeliveryPollMode(f.cfg.Delivery.Merge)); !eligible {
		t.Fatalf("run deveria seguir elegível: %s", reason)
	}
	f.assertNotArmed(t)
}

func reviewItem(id string) source.PullRequestFeedback {
	return source.PullRequestFeedback{ID: id, Kind: "review", Author: "bia", Body: "ponto " + id}
}

func threadItem(commentID, author string, bot bool) source.PullRequestFeedback {
	return source.PullRequestFeedback{ID: commentID, ThreadID: "THREAD_1", Kind: "review_thread", Author: author, IsBot: bot, Body: "conversa da thread"}
}

func openThread(comments ...source.PullRequestThreadComment) source.PullRequestThread {
	return source.PullRequestThread{ID: "THREAD_1", Conversation: "conversa da thread", Path: "a.go", Line: 10, Comments: comments}
}

var (
	commentC1  = source.PullRequestThreadComment{ID: "thread-comment:C1", Author: "ana"}
	commentC2  = source.PullRequestThreadComment{ID: "thread-comment:C2", Author: "ana"}
	commentBot = source.PullRequestThreadComment{ID: "thread-comment:CB", Author: "helper[bot]", IsBot: true}
)

func TestHoldRepeatedDecision(t *testing.T) {
	for _, merge := range []string{MergeModeManual, MergeModeDelegated} {
		for _, decision := range []string{"CONFLICT", "NEEDS_CLARIFICATION"} {
			t.Run(merge+"/"+decision, func(t *testing.T) {
				f := newHoldFixture(t, merge, "run-hold-repeat")
				f.reviewer.review.Feedback = []source.PullRequestFeedback{reviewItem("review:R1")}
				f.verdict(t, "DECISION: "+decision, "DETAILS: muda a spec")
				f.poll(t)
				first := f.snapshot(t)
				if first.Calls != 1 || first.Rounds != 1 || first.Conflicts != 1 || first.Pending != "review:R1" {
					t.Fatalf("primeira passagem = %+v", first)
				}
				f.assertHeldPoll(t)
				f.restart()
				f.assertHeldPoll(t)
			})
		}
	}
}

// Reproduz o auto-merge armado com decisão em aberto: a thread some de Feedback
// porque o último comentário é do aiw ou de bot fora da allowlist.
func TestHoldThreadOutsideFeedback(t *testing.T) {
	cases := map[string]struct {
		feedback []source.PullRequestFeedback
		thread   source.PullRequestThread
	}{
		"resposta do aiw por último": {nil, openThread(commentC1)},
		"bot ignorado por último": {
			[]source.PullRequestFeedback{threadItem(commentBot.ID, commentBot.Author, true)},
			openThread(commentC1, commentBot),
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			f := newHoldFixture(t, MergeModeDelegated, "run-hold-thread")
			f.reviewer.review.Feedback = []source.PullRequestFeedback{threadItem(commentC1.ID, "ana", false)}
			f.reviewer.review.Threads = []source.PullRequestThread{openThread(commentC1)}
			f.verdict(t, "DECISION: CONFLICT", "DETAILS: muda a spec")
			f.poll(t)

			f.reviewer.review.Feedback = tc.feedback
			f.reviewer.review.Threads = []source.PullRequestThread{tc.thread}
			f.assertHeldPoll(t)
			f.restart()
			f.assertHeldPoll(t)

			// Resolvida ou desatualizada: o host deixa de devolver a thread.
			f.reviewer.review.Feedback = nil
			f.reviewer.review.Threads = nil
			f.poll(t)
			if s := f.snapshot(t); s.Pending != "" || s.Calls != 1 {
				t.Fatalf("liberação = %+v", s)
			}
			f.assertArmed(t)
		})
	}
}

func TestHoldIgnoresThreadAlreadyHandled(t *testing.T) {
	for name, verdict := range map[string][]string{
		"FIXED":    {"DECISION: FIXED", "COMMIT: fix: ajuste", "ITEM_REPLY: thread-comment:C1 | FIXED | ajustado"},
		"DEFENDED": {"DECISION: NO_ACTION", "ITEM_REPLY: thread-comment:C1 | DEFENDED | já atendido"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newHoldFixture(t, MergeModeDelegated, "run-hold-handled")
			f.reviewer.review.Feedback = []source.PullRequestFeedback{threadItem(commentC1.ID, "ana", false)}
			f.reviewer.review.Threads = []source.PullRequestThread{openThread(commentC1)}
			f.verdict(t, verdict...)
			f.poll(t)
			f.reviewer.review.Feedback = nil
			f.poll(t)
			if s := f.snapshot(t); s.Calls != 1 || s.Pending != "" {
				t.Fatalf("thread tratada voltou à fila: %+v", s)
			}
			f.assertArmed(t)
		})
	}
}

func TestHoldReopensWithNewFeedback(t *testing.T) {
	t.Run("comentário novo no PR", func(t *testing.T) {
		f := newHoldFixture(t, MergeModeDelegated, "run-hold-new-comment")
		f.seedPending(t, 1, commentC1.ID, "review:R1")
		f.reviewer.review.Feedback = []source.PullRequestFeedback{
			reviewItem("review:R1"),
			{ID: "pr-comment:N1", Kind: "comment", Author: "caio", Body: "ponto novo"},
		}
		f.reviewer.review.Threads = []source.PullRequestThread{openThread(commentC1)}
		f.verdict(t, "DECISION: CONFLICT", "DETAILS: muda a spec")
		f.poll(t)
		if s := f.snapshot(t); s.Calls != 1 || s.Pending != "review:R1,pr-comment:N1,thread-comment:C1" {
			t.Fatalf("estado = %+v", s)
		}
		prompt := f.prompt(t, 1)
		for _, id := range []string{"review:R1", "pr-comment:N1", "thread-comment:C1"} {
			if strings.Count(prompt, "### "+id+" — ") != 1 {
				t.Fatalf("prompt deveria conter %s uma vez:\n%s", id, prompt)
			}
		}
	})
	t.Run("réplica na thread", func(t *testing.T) {
		f := newHoldFixture(t, MergeModeDelegated, "run-hold-reply")
		f.seedPending(t, 1, commentC1.ID)
		f.reviewer.review.Feedback = []source.PullRequestFeedback{threadItem(commentC2.ID, "ana", false)}
		f.reviewer.review.Threads = []source.PullRequestThread{openThread(commentC1, commentC2)}
		f.verdict(t, "DECISION: CONFLICT", "DETAILS: muda a spec")
		f.poll(t)
		if s := f.snapshot(t); s.Calls != 1 || s.Pending != commentC2.ID {
			t.Fatalf("estado = %+v", s)
		}
		prompt := f.prompt(t, 1)
		if strings.Count(prompt, "### thread-comment:C2 — ") != 1 || strings.Contains(prompt, "### thread-comment:C1 — ") {
			t.Fatalf("a thread deveria aparecer uma vez, com o ID novo:\n%s", prompt)
		}
	})
}

func TestHoldPrunesItemsThatLeftThePR(t *testing.T) {
	f := newHoldFixture(t, MergeModeDelegated, "run-hold-prune")
	f.seedPending(t, 1, "review:R1", "review:R2")
	f.reviewer.review.Feedback = []source.PullRequestFeedback{reviewItem("review:R2")}
	assertHoldReason(t, f.poll(t))
	s := f.snapshot(t)
	if s.Pending != "review:R2" || s.Calls != 0 || s.Replies != 0 || s.Conflicts != 0 || s.Limits != 0 || s.Rounds != 1 {
		t.Fatalf("estado = %+v", s)
	}
	f.assertHeldPoll(t)
}

func TestHoldHumanRequestRespectsAllRegistered(t *testing.T) {
	for _, tc := range []struct{ merge, how string }{
		{MergeModeManual, "resume"}, {MergeModeDelegated, "resume"}, {MergeModeDelegated, "merge"},
	} {
		t.Run(tc.merge+"/"+tc.how+"/sem novidade", func(t *testing.T) {
			f := newHoldFixture(t, tc.merge, "run-hold-request-noop")
			f.seedPending(t, 1, commentC1.ID)
			f.reviewer.review.Threads = []source.PullRequestThread{openThread(commentC1)}
			f.verdict(t, "DECISION: CONFLICT", "DETAILS: muda a spec")
			if err := f.request(tc.how); !errors.Is(err, ErrDeliveryPending) {
				t.Fatalf("err = %v; esperado ErrDeliveryPending", err)
			}
			s := f.snapshot(t)
			if s.Calls != 0 || s.Rounds != 1 || s.Pending != commentC1.ID {
				t.Fatalf("resume/merge sem novidade não pode reanalisar: %+v", s)
			}
			f.assertNotArmed(t)
		})
		t.Run(tc.merge+"/"+tc.how+"/com feedback novo", func(t *testing.T) {
			f := newHoldFixture(t, tc.merge, "run-hold-request-new")
			f.seedPending(t, 1, commentC1.ID)
			f.reviewer.review.Threads = []source.PullRequestThread{openThread(commentC1)}
			f.reviewer.review.Feedback = []source.PullRequestFeedback{
				{ID: "pr-comment:N1", Kind: "comment", Author: "caio", Body: "ponto novo"},
			}
			f.verdict(t, "DECISION: CONFLICT", "DETAILS: muda a spec")
			if err := f.request(tc.how); !errors.Is(err, ErrDeliveryPending) {
				t.Fatalf("err = %v", err)
			}
			first := f.snapshot(t)
			if first.Calls != 1 || first.Rounds != 2 {
				t.Fatalf("feedback novo deveria iniciar rodada: %+v", first)
			}
			if !strings.Contains(first.Pending, commentC1.ID) || !strings.Contains(first.Pending, "pr-comment:N1") {
				t.Fatalf("pending = %q", first.Pending)
			}
			f.assertNotArmed(t)
		})
	}
}

func TestHoldLimitPublishesOnce(t *testing.T) {
	f := newHoldFixture(t, MergeModeDelegated, "run-hold-limit")
	f.cfg.Delivery.MaxFixRounds = 2
	f.seedPending(t, 2)
	f.reviewer.review.Feedback = []source.PullRequestFeedback{reviewItem("review:R1")}
	f.poll(t)
	if s := f.snapshot(t); s.Calls != 0 || s.Replies != 1 || s.Limits != 1 || s.Pending != "review:R1" {
		t.Fatalf("primeira passagem no limite = %+v", s)
	}
	f.assertHeldPoll(t)
	f.restart()
	f.assertHeldPoll(t)
}

func TestExternalQueueFilters(t *testing.T) {
	p := &Pipeline{Cfg: &config.Config{}}
	run := &RunState{ExternalReview: &ExternalReviewState{
		Processed:       []string{commentC1.ID},
		PendingDecision: []string{commentC1.ID, commentBot.ID, ""},
	}}
	queue := p.buildExternalQueue(run, externalReviewRequest{
		Threads: []source.PullRequestThread{openThread(commentC1, commentBot)},
	})
	if len(queue.Items) != 0 {
		t.Fatalf("Processed e bot fora da allowlist não entram: %+v", queue.Items)
	}
	p.Cfg.Delivery.ExternalReviewBots = []string{"helper[bot]"}
	queue = p.buildExternalQueue(run, externalReviewRequest{
		Threads: []source.PullRequestThread{openThread(commentC1, commentBot)},
	})
	if len(queue.Held) != 1 || queue.Held[0].ID != commentBot.ID || !queue.allRegistered() {
		t.Fatalf("bot liberado deveria seguir em espera: %+v", queue)
	}
	queue = p.buildExternalQueue(run, externalReviewRequest{
		Feedback: []source.PullRequestFeedback{{ID: "", Kind: "comment", Author: "ana", Body: "sem id"}},
	})
	if len(queue.Items) != 1 || queue.allRegistered() {
		t.Fatalf("item sem ID nunca conta como já em pending_decision: %+v", queue)
	}
}

func TestHoldFixedNotConcluded(t *testing.T) {
	for name, tc := range map[string]struct {
		test    string
		verdict []string
	}{
		"teste falha":     {"false", []string{"DECISION: FIXED", "COMMIT: fix: ajuste"}},
		"COMMIT inválido": {"true", []string{"DECISION: FIXED"}},
	} {
		t.Run(name+"/grupo 1 volta ao corretor", func(t *testing.T) {
			f := newHoldFixture(t, MergeModeDelegated, "run-hold-fixed-g1")
			f.seedPending(t, 1, "review:R1")
			f.reviewer.review.Feedback = []source.PullRequestFeedback{
				reviewItem("review:R1"),
				{ID: "pr-comment:N1", Kind: "comment", Author: "caio", Body: "ponto novo"},
			}
			f.cfg.Codebase.TestCommands = []string{tc.test}
			f.verdict(t, tc.verdict...)
			if err := f.request("resume"); !errors.Is(err, ErrDeliveryPending) {
				t.Fatalf("err = %v", err)
			}
			loaded := f.reload(t)
			if loaded.Delivery == nil || loaded.Delivery.Status == DeliveryStatusNeedsDecision || loaded.Delivery.Status != DeliveryStatusPRReview {
				t.Fatalf("delivery = %+v; esperado PRReview sem needs_decision", loaded.Delivery)
			}
			wantOutcome := "tests_failed"
			if name == "COMMIT inválido" {
				wantOutcome = "commit_invalid"
			}
			ended := findPRJSONEvent(prJSONDeliveryEvents(t, f.cfg, f.run.ID), "external_review.round.ended")
			if len(ended) == 0 || ended[len(ended)-1]["outcome"] != wantOutcome {
				t.Fatalf("external_review.round.ended = %+v; esperado outcome %s", ended, wantOutcome)
			}
			before := f.snapshot(t)
			if before.Pending != "" {
				t.Fatalf("grupo 1 deveria sair da lista: %+v", before)
			}
			f.poll(t)
			if after := f.snapshot(t); after.Calls <= before.Calls {
				t.Fatalf("a passagem deveria chamar o corretor: %+v", after)
			}
			f.assertNotArmed(t)
		})
		t.Run(name+"/grupo 2 continua em espera", func(t *testing.T) {
			f := newHoldFixture(t, MergeModeDelegated, "run-hold-fixed-g2")
			f.seedPending(t, 1, commentC1.ID)
			f.reviewer.review.Threads = []source.PullRequestThread{openThread(commentC1)}
			f.reviewer.review.Feedback = []source.PullRequestFeedback{
				{ID: "pr-comment:N1", Kind: "comment", Author: "caio", Body: "ponto novo"},
			}
			f.cfg.Codebase.TestCommands = []string{tc.test}
			f.verdict(t, tc.verdict...)
			if err := f.request("resume"); !errors.Is(err, ErrDeliveryPending) {
				t.Fatalf("err = %v", err)
			}
			if s := f.snapshot(t); s.Pending != commentC1.ID {
				t.Fatalf("grupo 2 deveria continuar na lista: %+v", s)
			}
			f.reviewer.review.Feedback = nil
			f.assertHeldPoll(t)
		})
	}
}

func TestHoldNoActionWithoutOutcome(t *testing.T) {
	groups := map[string]func(*holdFixture){
		"grupo 1": func(f *holdFixture) {
			f.cfg.Delivery.ExternalReply = "auto_unless_conflict"
			f.reviewer.review.Feedback = []source.PullRequestFeedback{threadItem(commentC1.ID, "ana", false)}
		},
		"grupo 2": func(*holdFixture) {},
	}
	for name, setup := range groups {
		for _, origin := range []string{"resume", "periódica"} {
			t.Run(name+"/"+origin, func(t *testing.T) {
				f := newHoldFixture(t, MergeModeDelegated, "run-hold-no-action")
				f.seedPending(t, 1, commentC1.ID)
				f.reviewer.review.Threads = []source.PullRequestThread{openThread(commentC1)}
				setup(f)
				if origin == "resume" {
					f.reviewer.review.Feedback = append(f.reviewer.review.Feedback,
						source.PullRequestFeedback{ID: "pr-comment:N1", Kind: "comment", Author: "caio", Body: "ponto novo"})
					f.verdict(t, "DECISION: NO_ACTION", "DETAILS: nada a fazer")
					err := f.request("resume")
					if !errors.Is(err, ErrDeliveryPending) || !strings.Contains(err.Error(), holdReason) {
						t.Fatalf("err = %v", err)
					}
					// Retira a novidade para a próxima passagem comprovar a espera.
					f.reviewer.review.Feedback = nil
				} else {
					f.reviewer.review.Feedback = append(f.reviewer.review.Feedback,
						source.PullRequestFeedback{ID: "pr-comment:N1", Kind: "comment", Author: "caio", Body: "ponto novo"})
					f.verdict(t, "DECISION: NO_ACTION", "ITEM_REPLY: pr-comment:N1 | DEFENDED | já atendido")
					assertHoldReason(t, f.poll(t))
					assertIDs(t, f.reload(t).ExternalReview.Processed, []string{"pr-comment:N1"})
				}
				if s := f.snapshot(t); s.Calls != 1 || s.Pending != commentC1.ID {
					t.Fatalf("estado = %+v", s)
				}
				f.assertNotArmed(t)
				f.assertHeldPoll(t)
				f.restart()
				f.assertHeldPoll(t)
			})
		}
	}
}

func TestHoldNoActionWithOutcomeForAll(t *testing.T) {
	f := newHoldFixture(t, MergeModeDelegated, "run-hold-no-action-all")
	f.seedPending(t, 1, commentC1.ID, "review:R1")
	f.reviewer.review.Feedback = []source.PullRequestFeedback{
		reviewItem("review:R1"),
		{ID: "pr-comment:N1", Kind: "comment", Author: "caio", Body: "ponto novo"},
	}
	f.reviewer.review.Threads = []source.PullRequestThread{openThread(commentC1)}
	f.verdict(t, "DECISION: NO_ACTION",
		"ITEM_REPLY: review:R1 | DEFENDED | já atendido",
		"ITEM_REPLY: pr-comment:N1 | DEFENDED | já atendido",
		"ITEM_REPLY: thread-comment:C1 | SKIP |")
	if err := f.request("resume"); !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("err = %v", err)
	}
	state := f.reload(t).ExternalReview
	if len(state.PendingDecision) != 0 {
		t.Fatalf("pending_decision = %v", state.PendingDecision)
	}
	for _, id := range []string{"review:R1", "pr-comment:N1", commentC1.ID} {
		found := false
		for _, got := range state.Processed {
			if got == id {
				found = true
			}
		}
		if !found {
			t.Fatalf("Processed = %v; esperado conter %s", state.Processed, id)
		}
	}
	f.assertArmed(t)
}

func TestHoldNewReplyWithoutOutcome(t *testing.T) {
	f := newHoldFixture(t, MergeModeDelegated, "run-hold-reply-no-outcome")
	f.seedPending(t, 1, commentC1.ID)
	f.reviewer.review.Feedback = []source.PullRequestFeedback{threadItem(commentC2.ID, "ana", false)}
	f.reviewer.review.Threads = []source.PullRequestThread{openThread(commentC1, commentC2)}
	f.verdict(t, "DECISION: NO_ACTION", "DETAILS: nada a fazer")
	assertHoldReason(t, f.poll(t))
	if s := f.snapshot(t); s.Pending != commentC2.ID {
		t.Fatalf("o ID da réplica deveria substituir o antigo: %+v", s)
	}
	f.assertNotArmed(t)
	f.assertHeldPoll(t)
}

func TestHoldPartialFixed(t *testing.T) {
	f := newHoldFixture(t, MergeModeDelegated, "run-hold-partial-fixed")
	f.seedPending(t, 1, "review:R1")
	f.reviewer.review.Feedback = []source.PullRequestFeedback{
		reviewItem("review:R1"),
		{ID: "pr-comment:N1", Kind: "comment", Author: "caio", Body: "ponto novo"},
	}
	f.verdict(t, "DECISION: FIXED", "COMMIT: fix: ajuste", "ITEM_REPLY: pr-comment:N1 | FIXED | ajustado")
	if result := f.poll(t); result.Result != DeliveryPollChanged {
		t.Fatalf("resultado = %+v; esperado changed", result)
	}
	if s := f.snapshot(t); s.Pending != "review:R1" {
		t.Fatalf("estado = %+v", s)
	}
	f.assertHeldPoll(t)
}

func TestHoldCommonItemWithoutOutcomeReturns(t *testing.T) {
	f := newHoldFixture(t, MergeModeManual, "run-hold-common")
	f.reviewer.review.Feedback = []source.PullRequestFeedback{reviewItem("review:R1")}
	f.verdict(t, "DECISION: NO_ACTION", "DETAILS: nada a fazer")
	f.poll(t)
	f.poll(t)
	if s := f.snapshot(t); s.Pending != "" || s.Calls != 2 {
		t.Fatalf("item comum deveria voltar ao corretor: %+v", s)
	}
}

// aiw merge mantém a run pausada após erro de engine; resume a deixa failed, e
// aí a passagem periódica nem é elegível. Os dois caminhos preservam a lista.
func TestHoldEngineErrorKeepsPendingDecision(t *testing.T) {
	for _, how := range []string{"merge", "resume"} {
		t.Run(how, func(t *testing.T) {
			f := newHoldFixture(t, MergeModeDelegated, "run-hold-engine-error")
			f.reviewer.review.Feedback = []source.PullRequestFeedback{reviewItem("review:R1")}
			f.verdict(t, "DECISION: CONFLICT", "DETAILS: muda a spec")
			f.poll(t)
			// Feedback novo reabre a rodada; a falha da engine preserva o pending.
			f.reviewer.review.Feedback = append(f.reviewer.review.Feedback, reviewItem("review:R2"))
			writeTestFile(t, filepath.Join(f.dir, "fail"), "1")
			if err := f.request(how); err == nil || errors.Is(err, ErrDeliveryPending) {
				t.Fatalf("err = %v; esperado erro da engine", err)
			}
			if s := f.snapshot(t); s.Pending != "review:R1" || s.Calls != 2 {
				t.Fatalf("estado = %+v", s)
			}
			f.reviewer.review.Feedback = []source.PullRequestFeedback{reviewItem("review:R1")}
			if how == "merge" {
				f.assertHeldPoll(t)
				return
			}
			result, err := f.pipeline.PollDelivery(context.Background(), f.run.ID)
			if err != nil || !result.Skipped || f.calls(t) != 2 {
				t.Fatalf("poll = %+v, %v", result, err)
			}
			f.assertNotArmed(t)
		})
	}
}

// delivery.merge: auto não liga BlockOnDecision: NO_ACTION segue devolvendo
// sucesso ao laço de awaitAndMergePR.
func TestHoldAutoModeNoActionKeepsSuccess(t *testing.T) {
	p, _, run, wt, reviewer, trace := externalReviewHandlerScenario(t, "run-hold-auto", "auto", 0, 3)
	run.ExternalReview.PendingDecision = []string{"review:R1"}
	writeTestFile(t, filepath.Join(run.Worktree, ".aiw-run", "external-review-round-1.md"), "DECISION: NO_ACTION\n")
	// Feedback novo garante que a rodada rode; BlockOnDecision continua
	// desligado no auto, então NO_ACTION devolve sucesso ao laço.
	outcome, err := p.handleExternalReview(context.Background(), run, trace, wt, reviewer,
		source.PullRequest{URL: "https://github.com/o/r/pull/1"},
		externalReviewRequest{Feedback: []source.PullRequestFeedback{reviewItem("review:R1"), reviewItem("review:R2")}}, 0)
	if err != nil || !outcome.Handled {
		t.Fatalf("outcome = %+v, err = %v", outcome, err)
	}
	assertIDs(t, run.ExternalReview.PendingDecision, []string{"review:R1"})
}

func holdThreadJSON(resolved, outdated, replied bool) string {
	reply := ""
	if replied {
		reply = `,{"id":"C_aiw","body":"` + source.ExternalReplyMarker + ` aguarda decisão","path":"a.go","line":10,"createdAt":"2026-01-04T00:00:00Z","author":{"login":"dev"}}`
	}
	return `{"data":{"repository":{"pullRequest":{"reviewDecision":"APPROVED","reviews":{"nodes":[]},"comments":{"nodes":[]},` +
		`"reviewThreads":{"nodes":[{"id":"THREAD_open","isResolved":` + strconv.FormatBool(resolved) + `,"isOutdated":` + strconv.FormatBool(outdated) +
		`,"comments":{"nodes":[{"id":"C_external","body":"Mude a spec.","path":"a.go","line":10,"createdAt":"2026-01-03T00:00:00Z","author":{"login":"ana"}}` +
		reply + `]}}]}}}}}`
}

func TestHoldGitHubThreadAnsweredByAIW(t *testing.T) {
	for name, final := range map[string]string{
		"resolvida":     holdThreadJSON(true, false, true),
		"desatualizada": holdThreadJSON(false, true, true),
	} {
		t.Run(name, func(t *testing.T) {
			p, cfg, run, stub, logPath, reviewFile := externalReviewFixture(t, "run-hold-github", "linear", holdThreadJSON(false, false, false))
			script := filepath.Join(t.TempDir(), "conflict.sh")
			if err := os.WriteFile(script, []byte("#!/bin/sh\nprintf 'DECISION: CONFLICT\\nDETAILS: muda a spec\\n'\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			cfg.Engines["conflict-fixer"] = config.EngineConfig{Driver: "exec", Command: []string{script}}
			cfg.Stages = map[string]config.StageConfig{"correct": {Engine: "conflict-fixer"}}
			cfg.Delivery.ExternalReply = "auto"
			stub.Status.ReviewDecision = "APPROVED"
			run.Delivery.Status = DeliveryStatusPRReview
			if err := SaveRun(cfg, run); err != nil {
				t.Fatal(err)
			}
			poll := func(review string) *DeliveryPollResult {
				t.Helper()
				if err := os.WriteFile(reviewFile, []byte(review), 0o644); err != nil {
					t.Fatal(err)
				}
				result, err := p.PollDelivery(context.Background(), run.ID)
				if err != nil {
					t.Fatalf("PollDelivery: %v", err)
				}
				return result
			}

			poll(holdThreadJSON(false, false, false))
			assertHoldReason(t, poll(holdThreadJSON(false, false, true)))
			log := readMaybe(logPath)
			if strings.Contains(log, "pr merge") {
				t.Fatalf("auto-merge armado com decisão em aberto:\n%s", log)
			}
			if count := strings.Count(log, "addPullRequestReviewThreadReply(input"); count != 1 {
				t.Fatalf("respostas na thread = %d; esperado 1:\n%s", count, log)
			}
			loaded, err := LoadRun(cfg, run.ID)
			if err != nil {
				t.Fatal(err)
			}
			assertIDs(t, loaded.ExternalReview.PendingDecision, []string{"thread-comment:C_external"})

			poll(final)
			if !ghLogContains(t, logPath, "pr merge https://github.com/owner/repo/pull/42 --auto --squash") {
				t.Fatalf("a thread encerrada deveria liberar o auto-merge:\n%s", readMaybe(logPath))
			}
		})
	}
}

func TestHoldNeedsDecisionNewFeedbackBypassesStructuralHold(t *testing.T) {
	f := newHoldFixture(t, MergeModeManual, "run-hold-structural-new-feedback")
	run := f.reload(t)
	run.Delivery.Status = DeliveryStatusNeedsDecision
	run.Delivery.DecisionBlocker = DecisionBlockerSync
	run.Delivery.Reason = "testes falharam após sincronizar a base"
	run.BranchSync = &BranchSyncState{Status: "failed", LastError: "testes falharam"}
	run.ExternalReview = &ExternalReviewState{Rounds: 1, PendingDecision: []string{"review:R1"}}
	if err := SaveRun(f.cfg, run); err != nil {
		t.Fatal(err)
	}
	f.reviewer.review.Decision = "CHANGES_REQUESTED"
	f.reviewer.review.Feedback = []source.PullRequestFeedback{reviewItem("review:R2")}
	f.verdict(t, "DECISION: NO_ACTION",
		"ITEM_REPLY: review:R2 | DEFENDED | já atendido")
	result := f.poll(t)
	if result.Skipped {
		t.Fatalf("passagem pulada: %+v", result)
	}
	if calls := f.calls(t); calls != 1 {
		t.Fatalf("engine chamado %d vez(es), esperado 1", calls)
	}
	loaded := f.reload(t)
	if loaded.ExternalReview == nil || loaded.ExternalReview.Rounds != 2 {
		t.Fatalf("ExternalReview = %+v, esperado round 2", loaded.ExternalReview)
	}
	if loaded.Delivery.Round != 2 || loaded.Delivery.ReviewOrigin != ReviewOriginExternal {
		t.Fatalf("delivery = %+v, esperado round 2/external", loaded.Delivery)
	}
	if loaded.Delivery.Status == DeliveryStatusNeedsDecision {
		t.Fatalf("run continuou em needs_decision após feedback novo: %+v", loaded.Delivery)
	}
}

func TestHoldExternalNoNoveltySkipsSideEffects(t *testing.T) {
	f := newHoldFixture(t, MergeModeManual, "run-hold-ext-no-novelty")
	run := f.reload(t)
	head := strings.TrimSpace(runTestGit(t, run.Worktree, "rev-parse", "HEAD"))
	started := time.Now().Add(-time.Hour).UTC()
	run.Delivery.Status = DeliveryStatusNeedsDecision
	run.Delivery.Reason = holdReason
	run.Delivery.DecisionBlocker = DecisionBlockerExternal
	run.Delivery.Round = 1
	run.Delivery.StartedAt = started
	run.CIFix = &CIFixState{LastHead: head}
	run.ExternalReview = &ExternalReviewState{Rounds: 1, PendingDecision: []string{"review:R1"}}
	if err := SaveRun(f.cfg, run); err != nil {
		t.Fatal(err)
	}
	f.cfg.Delivery.ResolveConflicts = "auto"
	f.cfg.Delivery.RequireCI = boolPtr(true)
	f.cfg.Delivery.RequiredChecks = []string{"verify"}
	f.reviewer.review.Decision = "CHANGES_REQUESTED"
	f.reviewer.review.Feedback = []source.PullRequestFeedback{reviewItem("review:R1")}
	f.stub.StatusFn = func(context.Context, *RunState) (prStatus, error) {
		return prStatus{
			State: "OPEN", Mergeable: "CONFLICTING", ReviewDecision: "CHANGES_REQUESTED",
			HeadRefOid:   "external-head",
			StatusChecks: []prCheck{{Name: "verify", Status: "COMPLETED", Conclusion: "FAILURE"}},
		}, nil
	}
	eventsBefore := len(readCIFixEvents(t, f.cfg.Root, f.run.ID))
	result := f.poll(t)
	if result.Result != DeliveryPollNeedsDecision || result.Reason != holdReason {
		t.Fatalf("resultado = %+v, esperado needs_decision com motivo do hold", result)
	}
	if calls := f.calls(t); calls != 0 {
		t.Fatalf("engine chamado %d vez(es) sem feedback novo", calls)
	}
	loaded := f.reload(t)
	if loaded.Delivery.Status != DeliveryStatusNeedsDecision ||
		loaded.Delivery.DecisionBlocker != DecisionBlockerExternal ||
		loaded.Delivery.Reason != holdReason ||
		loaded.Delivery.Round != 1 ||
		!loaded.Delivery.StartedAt.Equal(started) {
		t.Fatalf("hold alterou delivery: %+v", loaded.Delivery)
	}
	for _, ev := range readCIFixEvents(t, f.cfg.Root, f.run.ID)[eventsBefore:] {
		name, _ := ev["name"].(string)
		if strings.HasPrefix(name, "delivery.state.") || name == "delivery.status" ||
			strings.HasPrefix(name, "conflict.") {
			t.Fatalf("hold sem novidade emitiu evento %s: %+v", name, ev)
		}
	}
}
