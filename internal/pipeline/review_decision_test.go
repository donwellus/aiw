package pipeline

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/source"
)

const (
	rdSpecBefore = "# Spec\n\n- requisito base\n"
	rdPlanBefore = "# Plano\n\n- passo base\n"
	rdSpecAfter  = "# Spec\n\n- requisito base\n- requisito emendado por decisão humana\n"
	rdPlanAfter  = "# Plano\n\n- passo base\n- passo emendado por decisão humana\n"
)

type reviewDecisionFixture struct {
	*holdFixture
	workDir string
}

func reviewDecisionScripts(t *testing.T, dir string) (string, string) {
	t.Helper()
	correctBody := `#!/bin/sh
dir='` + dir + `'
n=$(( $(cat "$dir/correct.count" 2>/dev/null || echo 0) + 1 ))
echo "$n" > "$dir/correct.count"
printf '%s' "$1" > "$dir/correct-prompt-$n"
case "$1" in
  *"JSON estrito"*)
    pwd > "$dir/preview-workdir"
    touch sentinel-preview.txt
    cat "$dir/preview.json"
    ;;
  *)
    if [ -f "$dir/spec.seen" ]; then :; fi
    if [ -f .aiw-run/spec.md ]; then cp .aiw-run/spec.md "$dir/spec-seen-$n"; fi
    printf 'corrigido %s\n' "$n" >> external-fix.txt
    if [ -f "$dir/verdict-retry" ] && [ "$n" -ge 3 ]; then
      cat "$dir/verdict-retry"
    else
      cat "$dir/verdict"
    fi
    ;;
esac
`
	reviewBody := `#!/bin/sh
dir='` + dir + `'
n=$(( $(cat "$dir/review.count" 2>/dev/null || echo 0) + 1 ))
echo "$n" > "$dir/review.count"
printf '%s' "$1" > "$dir/review-prompt-$n"
cat "$dir/review.verdict"
`
	return correctBody, reviewBody
}

func newReviewDecisionFixture(t *testing.T, runID string) *reviewDecisionFixture {
	t.Helper()
	h := newHoldFixture(t, MergeModeDelegated, runID)
	dir := t.TempDir()
	f := &reviewDecisionFixture{holdFixture: h, workDir: dir}
	correctBody, reviewBody := reviewDecisionScripts(t, dir)
	writeTestFile(t, filepath.Join(dir, "correct.sh"), correctBody)
	writeTestFile(t, filepath.Join(dir, "review.sh"), reviewBody)
	_ = os.Chmod(filepath.Join(dir, "correct.sh"), 0o755)
	_ = os.Chmod(filepath.Join(dir, "review.sh"), 0o755)
	h.cfg.Engines["rd-correct"] = config.EngineConfig{Driver: "exec", Command: []string{filepath.Join(dir, "correct.sh")}}
	h.cfg.Engines["rd-review"] = config.EngineConfig{Driver: "exec", Command: []string{filepath.Join(dir, "review.sh")}}
	h.cfg.Stages = map[string]config.StageConfig{
		"correct": {Engine: "rd-correct"},
		"review":  {Engine: "rd-review"},
	}
	h.cfg.Delivery.ExternalReply = "auto"
	h.cfg.Delivery.MaxFixRounds = 5
	h.cfg.Delivery.RequireCI = boolPtr(false)

	run := h.reload(t)
	writeTestFile(t, filepath.Join(run.Worktree, ".aiw-run", "spec.md"), rdSpecBefore)
	writeTestFile(t, filepath.Join(run.Worktree, ".aiw-run", "plan.md"), rdPlanBefore)
	writeTestFile(t, filepath.Join(run.Worktree, ".aiw-run", "intake.md"), "# Intake\n")
	writeTestFile(t, filepath.Join(run.Worktree, ".aiw-run", "pr.md"), "feat: entrega de teste\n")
	run.ExternalReview = &ExternalReviewState{Rounds: 0, PendingDecision: []string{"review:R1"}}
	if err := SaveRun(h.cfg, run); err != nil {
		t.Fatal(err)
	}
	h.run = run
	h.reviewer.review = source.PullRequestReview{
		Decision: "CHANGES_REQUESTED",
		Feedback: []source.PullRequestFeedback{{
			ID: "review:R1", Kind: "review", Author: "bia", Body: "Ajuste o parser.", URL: "u1",
		}},
	}
	h.pipeline.reviewerFn = func(*RunState) (source.PullRequestReviewer, error) { return h.reviewer, nil }
	f.setPreviewOutput(t, "OK", "", rdSpecAfter, rdPlanAfter)
	f.setVerdict(t, "DECISION: FIXED", "COMMIT: fix(review): ajuste por decisão", "ITEM_REPLY: review:R1 | FIXED | corrigido conforme emenda", "DETAILS: ajuste aplicado")
	f.setReviewVerdict(t, "DECISION: APPROVED")
	return f
}

func (f *reviewDecisionFixture) setPreviewOutput(t *testing.T, scope, reason, spec, plan string) {
	t.Helper()
	payload, err := json.Marshal(map[string]any{
		"scope":        scope,
		"scope_reason": reason,
		"spec":         spec,
		"plan":         plan,
	})
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(f.workDir, "preview.json"), string(payload))
}

func (f *reviewDecisionFixture) setVerdict(t *testing.T, lines ...string) {
	t.Helper()
	writeTestFile(t, filepath.Join(f.workDir, "verdict"), strings.Join(lines, "\n")+"\n")
}

func (f *reviewDecisionFixture) setReviewVerdict(t *testing.T, text string) {
	t.Helper()
	writeTestFile(t, filepath.Join(f.workDir, "review.verdict"), text+"\n")
}

func (f *reviewDecisionFixture) setRetryVerdict(t *testing.T, lines ...string) {
	t.Helper()
	writeTestFile(t, filepath.Join(f.workDir, "verdict-retry"), strings.Join(lines, "\n")+"\n")
}

func (f *reviewDecisionFixture) correctCalls(t *testing.T) int {
	t.Helper()
	return readCountFile(t, filepath.Join(f.workDir, "correct.count"))
}

func (f *reviewDecisionFixture) reviewCalls(t *testing.T) int {
	t.Helper()
	return readCountFile(t, filepath.Join(f.workDir, "review.count"))
}

func readCountFile(t *testing.T, path string) int {
	t.Helper()
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	_, _ = fmt.Sscanf(strings.TrimSpace(string(data)), "%d", &n)
	return n
}

func (f *reviewDecisionFixture) acceptedInput() ReviewDecisionPreviewInput {
	return ReviewDecisionPreviewInput{
		Origin: "cli",
		Decisions: []ReviewDecisionInput{{
			ItemID: "review:R1", Decision: "ACCEPT", Reason: "manter o parser estrito",
		}},
	}
}

func readEventsNamed(t *testing.T, cfg *config.Config, runID, name string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, event := range readCIFixEvents(t, cfg.Root, runID) {
		if event["name"] == name {
			out = append(out, event)
		}
	}
	return out
}

func TestReviewDecisionPreviewApplyExactResumeAndPreserveWorktree(t *testing.T) {
	f := newReviewDecisionFixture(t, "run-rd-accept")
	origin := f.pipeline.Cfg
	_ = origin
	run := f.reload(t)
	// Alterações não commitadas e untracked preservadas.
	writeTestFile(t, filepath.Join(run.Worktree, "human-note.txt"), "nota humana\n")
	runTestGit(t, run.Worktree, "add", "human-note.txt")
	runTestGit(t, run.Worktree, "commit", "-m", "human")
	writeTestFile(t, filepath.Join(run.Worktree, "human-note.txt"), "nota humana editada\n")
	writeTestFile(t, filepath.Join(run.Worktree, "untracked.txt"), "novo arquivo\n")

	runJSONBefore, _ := os.ReadFile(filepath.Join(f.cfg.RunsDir(), run.ID, "run.json"))
	eventsBefore := len(readCIFixEvents(t, f.cfg.Root, run.ID))

	preview, err := f.pipeline.PreviewReviewDecision(context.Background(), run.ID, f.acceptedInput())
	if err != nil {
		t.Fatalf("PreviewReviewDecision: %v", err)
	}
	if !strings.HasPrefix(preview.PreviewID, "rd-") || len(preview.PreviewID) != 19 {
		t.Fatalf("preview_id = %q", preview.PreviewID)
	}
	if preview.Scope != ReviewDecisionScopeOK || preview.SpecAfter != rdSpecAfter || preview.PlanAfter != rdPlanAfter {
		t.Fatalf("preview = %+v", preview)
	}
	if preview.SpecDiff == "" || preview.PlanDiff == "" || !strings.Contains(preview.SpecDiff, "requisito emendado") {
		t.Fatalf("diffs ausentes: spec=%q plan=%q", preview.SpecDiff, preview.PlanDiff)
	}
	if !strings.HasPrefix(preview.FeedbackFingerprint, "ff-") || len(preview.FeedbackFingerprint) != 67 {
		t.Fatalf("fingerprint = %q", preview.FeedbackFingerprint)
	}
	if !preview.ExpiresAt.Equal(preview.CreatedAt.Add(reviewDecisionPreviewTTL)) {
		t.Fatalf("TTL divergente: %v -> %v", preview.CreatedAt, preview.ExpiresAt)
	}
	if preview.Usage == nil {
		t.Fatal("preview deveria devolver o Usage do engine do preview")
	}
	previewPath := reviewDecisionPreviewPath(f.pipeline.runDir(run), preview.PreviewID)
	previewBytes, err := os.ReadFile(previewPath)
	if err != nil {
		t.Fatalf("preview não persistido em %s: %v", previewPath, err)
	}
	if !strings.Contains(string(previewBytes), `"usage"`) {
		t.Fatalf("preview persistido sem campo usage: %s", string(previewBytes))
	}
	// Preview não tocou spec.md/plan.md, run.json, events.jsonl nem worktree real.
	if got, _ := os.ReadFile(filepath.Join(run.Worktree, ".aiw-run", "spec.md")); string(got) != rdSpecBefore {
		t.Fatalf("preview alterou spec.md: %q", string(got))
	}
	if got, _ := os.ReadFile(filepath.Join(run.Worktree, ".aiw-run", "plan.md")); string(got) != rdPlanBefore {
		t.Fatalf("preview alterou plan.md: %q", string(got))
	}
	runJSONAfter, _ := os.ReadFile(filepath.Join(f.cfg.RunsDir(), run.ID, "run.json"))
	if string(runJSONAfter) != string(runJSONBefore) {
		t.Fatal("preview alterou run.json")
	}
	if eventsAfter := len(readCIFixEvents(t, f.cfg.Root, run.ID)); eventsAfter != eventsBefore {
		t.Fatalf("preview emitiu eventos: %d -> %d", eventsBefore, eventsAfter)
	}
	if _, err := os.Stat(filepath.Join(run.Worktree, "sentinel-preview.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("engine do preview deveria rodar em diretório isolado")
	}
	previewWorkdirBytes, _ := os.ReadFile(filepath.Join(f.workDir, "preview-workdir"))
	previewWorkdir := strings.TrimSpace(string(previewWorkdirBytes))
	if previewWorkdir == "" || previewWorkdir == run.Worktree {
		t.Fatalf("workdir do preview = %q; worktree = %q", previewWorkdir, run.Worktree)
	}
	if _, err := os.Stat(previewWorkdir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("diretório temporário do preview não foi descartado: %s", previewWorkdir)
	}

	callsBeforeApply := f.correctCalls(t)
	result, err := f.pipeline.ApplyReviewDecision(context.Background(), run.ID, preview.PreviewID)
	if err != nil {
		t.Fatalf("ApplyReviewDecision: %v", err)
	}
	if f.correctCalls(t) != callsBeforeApply {
		t.Fatalf("apply não pode chamar engine: %d -> %d", callsBeforeApply, f.correctCalls(t))
	}
	if !result.Applied || !result.NeedsResume || result.AmendmentID == "" || len(result.PendingDecision) != 0 {
		t.Fatalf("result = %+v", result)
	}
	if got, _ := os.ReadFile(filepath.Join(run.Worktree, ".aiw-run", "spec.md")); string(got) != rdSpecAfter {
		t.Fatalf("spec.md = %q", string(got))
	}
	if got, _ := os.ReadFile(filepath.Join(run.Worktree, ".aiw-run", "plan.md")); string(got) != rdPlanAfter {
		t.Fatalf("plan.md = %q", string(got))
	}
	if got, _ := os.ReadFile(filepath.Join(run.Worktree, ".aiw-run", "intake.md")); string(got) != "# Intake\n" {
		t.Fatalf("intake.md alterado: %q", string(got))
	}
	if _, err := os.Stat(previewPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("preview deveria ser removido após uso único")
	}
	historyDir := filepath.Join(f.cfg.RunsDir(), run.ID, "amendments", result.AmendmentID)
	for _, name := range []string{"spec.before.md", "plan.before.md", "spec.after.md", "plan.after.md", "spec.diff", "plan.diff", "amendment.json", "amendment.md"} {
		if _, err := os.Stat(filepath.Join(historyDir, name)); err != nil {
			t.Fatalf("histórico sem %s: %v", name, err)
		}
	}
	if _, err := f.pipeline.ApplyReviewDecision(context.Background(), run.ID, preview.PreviewID); err == nil {
		t.Fatal("segundo apply com mesmo preview_id deveria falhar (uso único)")
	}
	loaded := f.reload(t)
	st := loaded.ExternalReview
	if st == nil || len(st.Decisions) != 1 || len(st.Amendments) != 1 || st.DecisionResume == nil {
		t.Fatalf("estado persistido = %+v", st)
	}
	decision := st.Decisions[0]
	if decision.Status != ReviewDecisionStatusAcceptedPendingCorrection || decision.Feedback == nil || decision.Feedback.Body != "Ajuste o parser." {
		t.Fatalf("decisão = %+v", decision)
	}
	if len(st.PendingDecision) != 0 || st.DecisionResume.Phase != DecisionResumePhasePendingCorrection || len(st.Processed) != 0 {
		t.Fatalf("resume/pending/processed = %+v", st)
	}
	if _, err := os.Stat(filepath.Join(f.cfg.RunsDir(), run.ID, "external-review-pending.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("não deveria existir external-review-pending.json")
	}

	f.restart()
	_, _ = f.pipeline.Resume(context.Background(), run.ID, Options{AutoApprove: true, DisableWriteBack: true, BudgetUSD: 5})
	loaded = f.reload(t)
	st = loaded.ExternalReview
	if st == nil || st.DecisionResume != nil {
		t.Fatalf("decision_resume deveria ser limpo: %+v", st)
	}
	if len(st.Decisions) != 1 || st.Decisions[0].Status != ReviewDecisionStatusFixed || st.Decisions[0].FixedSHA == "" {
		t.Fatalf("decisão ACCEPT não concluiu: %+v", st.Decisions)
	}
	if len(st.Processed) != 1 || st.Processed[0] != "review:R1" {
		t.Fatalf("processed = %+v", st.Processed)
	}
	if st.Rounds != 0 {
		t.Fatalf("Rounds não deveria aumentar na rodada de decisão: %d", st.Rounds)
	}
	// Estágios done preservados, sem novos stage.start.
	for _, event := range readCIFixEvents(t, f.cfg.Root, run.ID) {
		if event["name"] == "stage.start" {
			stage, _ := event["stage"].(string)
			if stage != "deliver" {
				t.Fatalf("estágio reexecutado: %s", stage)
			}
		}
	}
	// Prompt do corretor teve HumanDecisions, spec emendada e feedback do snapshot.
	promptBytes, err := os.ReadFile(filepath.Join(f.workDir, "correct-prompt-2"))
	if err != nil {
		t.Fatalf("prompt do corretor: %v", err)
	}
	correctionPrompt := string(promptBytes)
	for _, fragment := range []string{"HumanDecisions", "review:R1", "manter o parser estrito", "ACCEPT", "decided_by"} {
		if !strings.Contains(correctionPrompt, fragment) {
			t.Fatalf("prompt do corretor sem %q:\n%s", fragment, correctionPrompt)
		}
	}
	if seen, _ := os.ReadFile(filepath.Join(f.workDir, "spec-seen-2")); string(seen) != rdSpecAfter {
		t.Fatalf("corretor não leu spec emendada: %q", string(seen))
	}
	reviewPromptBytes, err := os.ReadFile(filepath.Join(f.workDir, "review-prompt-1"))
	if err != nil {
		t.Fatalf("prompt da revisão proporcional: %v", err)
	}
	reviewPrompt := string(reviewPromptBytes)
	if !strings.Contains(reviewPrompt, "requisito emendado") || !strings.Contains(reviewPrompt, "external-fix.txt") {
		t.Fatalf("revisão proporcional sem diff esperado:\n%s", reviewPrompt)
	}
	if len(readEventsNamed(t, f.cfg, run.ID, "external_review.decision_recorded")) != 1 ||
		len(readEventsNamed(t, f.cfg, run.ID, "external_review.amendment_applied")) != 1 ||
		len(readEventsNamed(t, f.cfg, run.ID, "external_review.decision_correction")) != 1 ||
		len(readEventsNamed(t, f.cfg, run.ID, "external_review.proportional_approved")) != 1 ||
		len(readEventsNamed(t, f.cfg, run.ID, "external_review.decision_items_fixed")) != 1 {
		t.Fatalf("eventos ausentes: %+v", readCIFixEvents(t, f.cfg.Root, run.ID))
	}
	correctionEvent := readEventsNamed(t, f.cfg, run.ID, "external_review.decision_correction")[0]
	if correctionEvent["consumes_max_fix_rounds"] != false {
		t.Fatalf("decision_correction = %+v", correctionEvent)
	}
	// Respostas ACCEPT com SHA e emenda.
	repliedFixed := false
	for _, call := range f.reviewer.calls {
		if strings.Contains(call.body, "Corrigido em "+st.Decisions[0].FixedSHA) && strings.Contains(call.body, result.AmendmentID) {
			repliedFixed = true
		}
	}
	if !repliedFixed {
		t.Fatalf("resposta ACCEPT sem SHA/emenda: %+v", f.reviewer.calls)
	}
	// Worktree preservado (conteúdo da edição humana e untracked não descartado).
	if got, _ := os.ReadFile(filepath.Join(run.Worktree, "human-note.txt")); string(got) != "nota humana editada\n" {
		t.Fatalf("edição humana perdida: %q", string(got))
	}
	if got, _ := os.ReadFile(filepath.Join(run.Worktree, "untracked.txt")); string(got) != "novo arquivo\n" {
		t.Fatalf("untracked perdido: %q", string(got))
	}
}

func TestReviewDecisionRejectDeferNoAmendmentAndPartial(t *testing.T) {
	for _, replyPolicy := range []string{"auto", "auto_unless_conflict", "never"} {
		t.Run(replyPolicy, func(t *testing.T) {
			f := newReviewDecisionFixture(t, "run-rd-reject")
			f.cfg.Delivery.ExternalReply = replyPolicy
			run := f.reload(t)
			writeTestFile(t, filepath.Join(run.Worktree, "untracked.txt"), "preservar\n")
			run.ExternalReview.PendingDecision = []string{"review:R1", "review:R2"}
			if err := SaveRun(f.cfg, run); err != nil {
				t.Fatal(err)
			}
			f.reviewer.review.Feedback = append(f.reviewer.review.Feedback, source.PullRequestFeedback{
				ID: "review:R2", Kind: "review", Author: "bia", Body: "Outro ponto.", URL: "u2",
			})
			specBefore, _ := os.ReadFile(filepath.Join(run.Worktree, ".aiw-run", "spec.md"))
			planBefore, _ := os.ReadFile(filepath.Join(run.Worktree, ".aiw-run", "plan.md"))
			preview, err := f.pipeline.PreviewReviewDecision(context.Background(), run.ID, ReviewDecisionPreviewInput{
				Origin: "cli",
				Decisions: []ReviewDecisionInput{
					{ItemID: "review:R1", Decision: "REJECT", Reason: "fora do escopo"},
				},
			})
			if err != nil {
				t.Fatalf("preview: %v", err)
			}
			if f.correctCalls(t) != 0 {
				t.Fatalf("lote sem ACCEPT não pode chamar modelo: %d", f.correctCalls(t))
			}
			if preview.Scope != ReviewDecisionScopeOK || preview.SpecDiff != "" || preview.PlanDiff != "" {
				t.Fatalf("preview sem ACCEPT = %+v", preview)
			}
			result, err := f.pipeline.ApplyReviewDecision(context.Background(), run.ID, preview.PreviewID)
			if err != nil {
				t.Fatalf("apply: %v", err)
			}
			if result.NeedsResume || result.AmendmentID != "" || len(result.PendingDecision) != 1 || result.PendingDecision[0] != "review:R2" {
				t.Fatalf("result = %+v", result)
			}
			loaded := f.reload(t)
			st := loaded.ExternalReview
			if st.DecisionResume != nil || len(st.Amendments) != 0 {
				t.Fatalf("lote sem ACCEPT não gera emenda/resume: %+v", st)
			}
			if len(st.Processed) != 1 || st.Processed[0] != "review:R1" || st.Decisions[0].Status != ReviewDecisionStatusRejected {
				t.Fatalf("estado = %+v", st)
			}
			if len(st.PendingDecision) != 1 || st.PendingDecision[0] != "review:R2" {
				t.Fatalf("pending_decision = %+v", st.PendingDecision)
			}
			if got, _ := os.ReadFile(filepath.Join(run.Worktree, ".aiw-run", "spec.md")); string(got) != string(specBefore) {
				t.Fatal("spec.md não deveria mudar")
			}
			if got, _ := os.ReadFile(filepath.Join(run.Worktree, ".aiw-run", "plan.md")); string(got) != string(planBefore) {
				t.Fatal("plan.md não deveria mudar")
			}
			if _, err := os.Stat(filepath.Join(f.cfg.RunsDir(), run.ID, "amendments")); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("não deveria existir diretório amendments")
			}
			if replyPolicy == "never" {
				if len(f.reviewer.calls) != 0 {
					t.Fatalf("never não deveria publicar: %+v", f.reviewer.calls)
				}
			} else {
				if len(f.reviewer.calls) == 0 {
					t.Fatal("resposta de decisão deveria ser publicada")
				}
				found := false
				for _, call := range f.reviewer.calls {
					if strings.Contains(call.body, "REJECT") && strings.Contains(call.body, "fora do escopo") {
						found = true
					}
				}
				if !found {
					t.Fatalf("resposta sem ação/justificativa: %+v", f.reviewer.calls)
				}
			}
			// Decisão parcial bloqueia a passagem periódica e auto-merge.
			callsBeforePoll := f.correctCalls(t)
			if result, err := f.pipeline.PollDelivery(context.Background(), run.ID); err != nil || result.Result != DeliveryPollNeedsDecision || !strings.Contains(result.Reason, holdReason) {
				t.Fatalf("poll parcial = %+v err=%v", result, err)
			}
			if f.correctCalls(t) != callsBeforePoll {
				t.Fatalf("poll parcial não pode chamar corretor: %d -> %d", callsBeforePoll, f.correctCalls(t))
			}
			f.assertNotArmed(t)
			// Decidir o restante (sem decision_resume ativo) conclui sem corretor.
			preview2, err := f.pipeline.PreviewReviewDecision(context.Background(), run.ID, ReviewDecisionPreviewInput{
				Origin:    "cli",
				Decisions: []ReviewDecisionInput{{ItemID: "review:R2", Decision: "DEFER", Reason: "tratar depois"}},
			})
			if err != nil {
				t.Fatalf("preview restante: %v", err)
			}
			result2, err := f.pipeline.ApplyReviewDecision(context.Background(), run.ID, preview2.PreviewID)
			if err != nil {
				t.Fatalf("apply restante: %v", err)
			}
			if !result2.NeedsResume || len(result2.PendingDecision) != 0 || result2.AmendmentID != "" {
				t.Fatalf("result restante = %+v", result2)
			}
			run2 := f.reload(t)
			if run2.ExternalReview.DecisionResume != nil || len(run2.ExternalReview.PendingDecision) != 0 {
				t.Fatalf("restante deveria concluir sem resume: %+v", run2.ExternalReview)
			}
			if len(run2.ExternalReview.Decisions) != 2 || run2.ExternalReview.Decisions[1].Status != ReviewDecisionStatusDeferred {
				t.Fatalf("decisões = %+v", run2.ExternalReview.Decisions)
			}
			if f.correctCalls(t) != 0 {
				t.Fatalf("lote sem ACCEPT não chama corretor externo: %d", f.correctCalls(t))
			}
		})
	}
}

func TestReviewDecisionFingerprintChangedAndReadFailure(t *testing.T) {
	t.Run("feedback alterado invalida preview", func(t *testing.T) {
		f := newReviewDecisionFixture(t, "run-rd-changed")
		run := f.reload(t)
		preview, err := f.pipeline.PreviewReviewDecision(context.Background(), run.ID, f.acceptedInput())
		if err != nil {
			t.Fatal(err)
		}
		f.reviewer.review.Feedback[0].Body = "Corpo editado no PR."
		if _, err := f.pipeline.ApplyReviewDecision(context.Background(), run.ID, preview.PreviewID); err == nil || !strings.Contains(err.Error(), "preview expirado ou inválido") {
			t.Fatalf("err = %v", err)
		}
		if len(readEventsNamed(t, f.cfg, run.ID, "external_review.amendment_applied")) != 0 {
			t.Fatal("não poderia aplicar emenda")
		}
		refused := readEventsNamed(t, f.cfg, run.ID, "external_review.amendment_refused")
		if len(refused) != 1 || refused[0]["reason"] != "feedback_changed" {
			t.Fatalf("refused = %+v", refused)
		}
		if _, err := os.Stat(reviewDecisionPreviewPath(f.pipeline.runDir(run), preview.PreviewID)); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("preview inválido deveria ser removido")
		}
		loaded := f.reload(t)
		if loaded.ExternalReview.DecisionResume != nil || len(loaded.ExternalReview.Decisions) != 0 || len(loaded.ExternalReview.PendingDecision) != 1 {
			t.Fatalf("estado foi alterado: %+v", loaded.ExternalReview)
		}
	})
	t.Run("falha de leitura no preview e no apply", func(t *testing.T) {
		f := newReviewDecisionFixture(t, "run-rd-readfail")
		run := f.reload(t)
		preview, err := f.pipeline.PreviewReviewDecision(context.Background(), run.ID, f.acceptedInput())
		if err != nil {
			t.Fatal(err)
		}
		failing := &failingReadReviewer{err: errors.New("host fora")}
		f.pipeline.reviewerFn = func(*RunState) (source.PullRequestReviewer, error) { return failing, nil }
		// Preview novo falha sem persistir outro preview.
		before, _ := os.ReadDir(reviewDecisionPreviewDir(f.pipeline.runDir(run)))
		if _, err := f.pipeline.PreviewReviewDecision(context.Background(), run.ID, f.acceptedInput()); err == nil {
			t.Fatal("preview deveria falhar na leitura do host")
		}
		after, _ := os.ReadDir(reviewDecisionPreviewDir(f.pipeline.runDir(run)))
		if len(after) != len(before) {
			t.Fatalf("preview falho não deveria persistir arquivo: %d -> %d", len(before), len(after))
		}
		if _, err := f.pipeline.ApplyReviewDecision(context.Background(), run.ID, preview.PreviewID); err == nil {
			t.Fatal("apply deveria falhar na leitura do host")
		}
		refused := readEventsNamed(t, f.cfg, run.ID, "external_review.amendment_refused")
		if len(refused) != 1 || refused[0]["reason"] != "feedback_read_failed" {
			t.Fatalf("refused = %+v", refused)
		}
		if _, err := os.Stat(reviewDecisionPreviewPath(f.pipeline.runDir(run), preview.PreviewID)); err != nil {
			t.Fatal("falha transitória deveria manter preview para retry")
		}
		loaded := f.reload(t)
		if loaded.ExternalReview.DecisionResume != nil || len(loaded.ExternalReview.Decisions) != 0 || len(loaded.ExternalReview.PendingDecision) != 1 {
			t.Fatalf("estado não deveria mudar: %+v", loaded.ExternalReview)
		}
	})
}

type failingReadReviewer struct {
	err error
}

func (r *failingReadReviewer) ReadPullRequestReview(context.Context, source.PullRequest) (*source.PullRequestReview, error) {
	return nil, r.err
}

func (r *failingReadReviewer) ReplyPullRequestFeedback(context.Context, source.PullRequest, source.PullRequestFeedback, string) error {
	return nil
}

func TestReviewDecisionScopeChangeRefused(t *testing.T) {
	f := newReviewDecisionFixture(t, "run-rd-scope")
	f.setPreviewOutput(t, "SCOPE_CHANGE", "muda o objetivo da tarefa", rdSpecAfter, rdPlanAfter)
	run := f.reload(t)
	runJSONBefore, _ := os.ReadFile(filepath.Join(f.cfg.RunsDir(), run.ID, "run.json"))
	preview, err := f.pipeline.PreviewReviewDecision(context.Background(), run.ID, f.acceptedInput())
	if err != nil {
		t.Fatal(err)
	}
	if preview.Scope != ReviewDecisionScopeChange || preview.ScopeReason != "muda o objetivo da tarefa" || preview.SpecDiff == "" {
		t.Fatalf("preview = %+v", preview)
	}
	if _, err := f.pipeline.ApplyReviewDecision(context.Background(), run.ID, preview.PreviewID); err == nil || !strings.Contains(err.Error(), "nova run") {
		t.Fatalf("err = %v", err)
	}
	refused := readEventsNamed(t, f.cfg, run.ID, "external_review.amendment_refused")
	if len(refused) != 1 || refused[0]["reason"] != "scope_change" {
		t.Fatalf("refused = %+v", refused)
	}
	runJSONAfter, _ := os.ReadFile(filepath.Join(f.cfg.RunsDir(), run.ID, "run.json"))
	if string(runJSONBefore) != string(runJSONAfter) {
		t.Fatal("run.json deveria permanecer intacto")
	}
	if got, _ := os.ReadFile(filepath.Join(run.Worktree, ".aiw-run", "spec.md")); string(got) != rdSpecBefore {
		t.Fatal("spec.md deveria ficar intacta")
	}
	if _, err := os.Stat(filepath.Join(f.cfg.RunsDir(), run.ID, "amendments")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("histórico não deveria existir")
	}
}

func TestReviewDecisionApplyRollbackAndRetryIdempotent(t *testing.T) {
	for _, failStep := range []string{"plan_renamed", "history_published", "save"} {
		t.Run(failStep, func(t *testing.T) {
			f := newReviewDecisionFixture(t, "run-rd-rollback-"+failStep)
			run := f.reload(t)
			origSpec := rdSpecBefore
			origPlan := rdPlanBefore
			runJSONBefore, _ := os.ReadFile(filepath.Join(f.cfg.RunsDir(), run.ID, "run.json"))
			preview, err := f.pipeline.PreviewReviewDecision(context.Background(), run.ID, f.acceptedInput())
			if err != nil {
				t.Fatal(err)
			}
			if failStep == "save" {
				f.pipeline.saveRunFn = func(*RunState, string) error { return errors.New("falha de save injetada") }
			} else {
				reviewDecisionApplyHook = func(step string) error {
					if step == failStep {
						return errors.New("falha injetada em " + step)
					}
					return nil
				}
			}
			defer func() {
				reviewDecisionApplyHook = nil
				f.pipeline.saveRunFn = nil
			}()
			if _, err := f.pipeline.ApplyReviewDecision(context.Background(), run.ID, preview.PreviewID); err == nil {
				t.Fatal("apply deveria falhar")
			}
			if got, _ := os.ReadFile(filepath.Join(run.Worktree, ".aiw-run", "spec.md")); string(got) != origSpec {
				t.Fatalf("spec.md não restaurada: %q", string(got))
			}
			if got, _ := os.ReadFile(filepath.Join(run.Worktree, ".aiw-run", "plan.md")); string(got) != origPlan {
				t.Fatalf("plan.md não restaurado: %q", string(got))
			}
			runJSONAfter, _ := os.ReadFile(filepath.Join(f.cfg.RunsDir(), run.ID, "run.json"))
			if string(runJSONAfter) != string(runJSONBefore) {
				t.Fatal("run.json deveria voltar ao estado anterior")
			}
			entries, _ := os.ReadDir(filepath.Join(f.cfg.RunsDir(), run.ID, "amendments"))
			if len(entries) != 0 {
				t.Fatalf("histórico não deveria sobrar: %+v", entries)
			}
			if got := readEventsNamed(t, f.cfg, run.ID, "external_review.amendment_refused"); len(got) != 1 || got[0]["reason"] != "apply_failed" {
				t.Fatalf("refused = %+v", got)
			}
			if got := readEventsNamed(t, f.cfg, run.ID, "external_review.amendment_rollback"); len(got) != 1 {
				t.Fatalf("rollback = %+v", got)
			}
			if _, err := os.Stat(reviewDecisionPreviewPath(f.pipeline.runDir(run), preview.PreviewID)); err != nil {
				t.Fatal("preview deveria ser mantido para retry")
			}
			reviewDecisionApplyHook = nil
			f.pipeline.saveRunFn = nil
			result, err := f.pipeline.ApplyReviewDecision(context.Background(), run.ID, preview.PreviewID)
			if err != nil || !result.Applied {
				t.Fatalf("retry: result=%+v err=%v", result, err)
			}
			if len(readEventsNamed(t, f.cfg, run.ID, "external_review.amendment_applied")) != 1 {
				t.Fatal("retry não deveria duplicar eventos de sucesso")
			}
			loaded := f.reload(t)
			if len(loaded.ExternalReview.Amendments) != 1 || len(loaded.ExternalReview.Decisions) != 1 {
				t.Fatalf("retry duplicou estado: %+v", loaded.ExternalReview)
			}
		})
	}
}

func TestReviewDecisionBlocksNewDecisionsWhileActive(t *testing.T) {
	f := newReviewDecisionFixture(t, "run-rd-active")
	run := f.reload(t)
	run.ExternalReview.PendingDecision = []string{"review:R1", "review:R2"}
	if err := SaveRun(f.cfg, run); err != nil {
		t.Fatal(err)
	}
	f.reviewer.review.Feedback = append(f.reviewer.review.Feedback, source.PullRequestFeedback{
		ID: "review:R2", Kind: "review", Author: "bia", Body: "Outro.", URL: "u2",
	})
	// Preview do segundo item antes de ativar a retomada.
	preview2, err := f.pipeline.PreviewReviewDecision(context.Background(), run.ID, ReviewDecisionPreviewInput{
		Origin:    "cli",
		Decisions: []ReviewDecisionInput{{ItemID: "review:R2", Decision: "REJECT", Reason: "depois"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	preview1, err := f.pipeline.PreviewReviewDecision(context.Background(), run.ID, f.acceptedInput())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.pipeline.ApplyReviewDecision(context.Background(), run.ID, preview1.PreviewID); err != nil {
		t.Fatal(err)
	}
	// Em pending_correction: preview e apply novos são recusados citando fase/amendment.
	if _, err := f.pipeline.PreviewReviewDecision(context.Background(), run.ID, ReviewDecisionPreviewInput{
		Origin:    "cli",
		Decisions: []ReviewDecisionInput{{ItemID: "review:R2", Decision: "REJECT", Reason: "depois"}},
	}); err == nil || !strings.Contains(err.Error(), "decision_resume") || !strings.Contains(err.Error(), "pending_correction") {
		t.Fatalf("preview deveria ser recusado: %v", err)
	}
	if _, err := f.pipeline.ApplyReviewDecision(context.Background(), run.ID, preview2.PreviewID); err == nil {
		t.Fatal("apply de outro preview deveria ser recusado")
	}
	loaded := f.reload(t)
	if len(loaded.ExternalReview.PendingDecision) != 1 || loaded.ExternalReview.PendingDecision[0] != "review:R2" || loaded.ExternalReview.DecisionResume == nil {
		t.Fatalf("estado foi alterado: %+v", loaded.ExternalReview)
	}
}

func TestReviewDecisionCorrectionBlockedAndExplicitResume(t *testing.T) {
	f := newReviewDecisionFixture(t, "run-rd-blocked")
	f.cfg.Delivery.MaxFixRounds = 0
	f.setVerdict(t, "DECISION: FIXED", "COMMIT: fix(review): ajuste", "ITEM_REPLY: review:R1 | FIXED | corrigido")
	// Sem ITEM_REPLY FIXED? Tem. Vamos remover para bloquear por replies incompletos.
	f.setVerdict(t, "DECISION: FIXED", "COMMIT: fix(review): ajuste")
	run := f.reload(t)
	preview, err := f.pipeline.PreviewReviewDecision(context.Background(), run.ID, f.acceptedInput())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.pipeline.ApplyReviewDecision(context.Background(), run.ID, preview.PreviewID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pipeline.Resume(context.Background(), run.ID, Options{AutoApprove: true, DisableWriteBack: true}); !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("resume bloqueado deveria retornar ErrDeliveryPending: %v", err)
	}
	loaded := f.reload(t)
	st := loaded.ExternalReview
	if st.DecisionResume == nil || st.DecisionResume.Phase != DecisionResumePhaseCorrectionBlocked || st.DecisionResume.LastError != "incomplete_item_replies" {
		t.Fatalf("decision_resume = %+v", st.DecisionResume)
	}
	if len(st.Decisions) != 1 || st.Decisions[0].Status != ReviewDecisionStatusAcceptedPendingCorrection {
		t.Fatalf("status ACCEPT deveria continuar pendente: %+v", st.Decisions)
	}
	if len(st.PendingDecision) != 0 || st.Processed != nil {
		t.Fatalf("ACCEPT não deveria voltar para pending_decision/processed: %+v", st)
	}
	if _, err := os.Stat(st.DecisionResume.ArtifactPath); err != nil {
		t.Fatalf("artefato de bloqueio: %v", err)
	}
	if got := readEventsNamed(t, f.cfg, run.ID, "external_review.decision_correction_blocked"); len(got) != 1 || got[0]["reason"] != "incomplete_item_replies" {
		t.Fatalf("eventos blocked = %+v", got)
	}
	// Passagem periódica não reexecuta nem arma auto-merge.
	callsBefore := f.correctCalls(t)
	result, err := f.pipeline.PollDelivery(context.Background(), run.ID)
	if err != nil || result.Result != DeliveryPollChecksFailed || !strings.Contains(result.Reason, "correction_blocked") {
		t.Fatalf("poll = %+v err=%v", result, err)
	}
	if f.correctCalls(t) != callsBefore {
		t.Fatal("passagem periódica não pode reexecutar corretor")
	}
	f.assertNotArmed(t)
	// aiw resume explícito executa uma nova rodada e conclui.
	f.setVerdict(t, "DECISION: FIXED", "COMMIT: fix(review): ajuste", "ITEM_REPLY: review:R1 | FIXED | corrigido")
	_, _ = f.pipeline.Resume(context.Background(), run.ID, Options{AutoApprove: true, DisableWriteBack: true})
	loaded = f.reload(t)
	st = loaded.ExternalReview
	if st.DecisionResume != nil {
		t.Fatalf("decision_resume deveria ser limpo após novo FIXED: %+v", st.DecisionResume)
	}
	if st.Decisions[0].Status != ReviewDecisionStatusFixed || st.Decisions[0].FixedSHA == "" {
		t.Fatalf("decisão não concluiu: %+v", st.Decisions)
	}
	if st.Rounds != 0 {
		t.Fatalf("Rounds não pode aumentar: %d", st.Rounds)
	}
}

func TestReviewDecisionProportionalBlockedAndResume(t *testing.T) {
	f := newReviewDecisionFixture(t, "run-rd-proportional")
	f.setReviewVerdict(t, "DECISION: BLOCKED\nBLOCKING: falta cobrir caso de erro")
	run := f.reload(t)
	headBeforeBlock := strings.TrimSpace(runTestGit(t, run.Worktree, "rev-parse", "HEAD"))
	preview, err := f.pipeline.PreviewReviewDecision(context.Background(), run.ID, f.acceptedInput())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.pipeline.ApplyReviewDecision(context.Background(), run.ID, preview.PreviewID); err != nil {
		t.Fatal(err)
	}
	_, _ = f.pipeline.Resume(context.Background(), run.ID, Options{AutoApprove: true, DisableWriteBack: true})
	loaded := f.reload(t)
	st := loaded.ExternalReview
	if st.DecisionResume == nil || st.DecisionResume.Phase != DecisionResumePhaseProportionalBlocked || st.DecisionResume.ProportionalAttempts != 1 || st.DecisionResume.LastError != "review_blocked" {
		t.Fatalf("decision_resume = %+v", st.DecisionResume)
	}
	if len(f.reviewer.calls) != 0 {
		t.Fatalf("bloqueio proporcional não pode responder ACCEPT: %+v", f.reviewer.calls)
	}
	if headAtBlock := strings.TrimSpace(runTestGit(t, run.Worktree, "rev-parse", "HEAD")); headAtBlock != headBeforeBlock {
		t.Fatalf("bloqueio proporcional não pode criar commit: %s -> %s", headBeforeBlock, headAtBlock)
	}
	if st.Decisions[0].Status != ReviewDecisionStatusAcceptedPendingCorrection {
		t.Fatalf("status = %+v", st.Decisions[0])
	}
	if _, err := os.Stat(st.DecisionResume.ArtifactPath); err != nil {
		t.Fatalf("artefato proporcional: %v", err)
	}
	if got := readEventsNamed(t, f.cfg, run.ID, "external_review.proportional_blocked"); len(got) != 1 || got[0]["reason"] != "review_blocked" {
		t.Fatalf("eventos blocked = %+v", got)
	}
	correctBefore := f.correctCalls(t)
	headBefore := strings.TrimSpace(runTestGit(t, run.Worktree, "rev-parse", "HEAD"))
	// Poll não reexecuta nem arma.
	if result, err := f.pipeline.PollDelivery(context.Background(), run.ID); err != nil || result.Result != DeliveryPollChecksFailed || !strings.Contains(result.Reason, "proportional_blocked") {
		t.Fatalf("poll = %+v err=%v", result, err)
	}
	if f.correctCalls(t) != correctBefore || f.reviewCalls(t) != 1 {
		t.Fatal("poll não pode reexecutar validação")
	}
	f.assertNotArmed(t)
	// Resume explícito: nova tentativa apenas da validação, sem corretor.
	f.setReviewVerdict(t, "DECISION: APPROVED")
	_, _ = f.pipeline.Resume(context.Background(), run.ID, Options{AutoApprove: true, DisableWriteBack: true})
	loaded = f.reload(t)
	st = loaded.ExternalReview
	if st.DecisionResume != nil {
		t.Fatalf("decision_resume deveria limpar após aprovação: %+v", st.DecisionResume)
	}
	if st.Decisions[0].Status != ReviewDecisionStatusFixed || st.Decisions[0].FixedSHA == "" {
		t.Fatalf("decisão não concluiu: %+v", st.Decisions)
	}
	if f.correctCalls(t) != correctBefore {
		t.Fatalf("resume proporcional não deve chamar corretor: antes=%d depois=%d", correctBefore, f.correctCalls(t))
	}
	if f.reviewCalls(t) != 2 {
		t.Fatalf("revisão proporcional deveria rodar 2 vezes: %d", f.reviewCalls(t))
	}
	if st.Rounds != 0 {
		t.Fatalf("Rounds não pode aumentar: %d", st.Rounds)
	}
	if resumed := readEventsNamed(t, f.cfg, run.ID, "external_review.proportional_resumed"); len(resumed) != 1 || resumed[0]["attempt"] != float64(2) {
		t.Fatalf("proportional_resumed = %+v", resumed)
	}
	blockedEvents := readEventsNamed(t, f.cfg, run.ID, "external_review.proportional_blocked")
	if len(blockedEvents) != 1 {
		t.Fatalf("proportional_blocked duplicado: %+v", blockedEvents)
	}
	headAfter := strings.TrimSpace(runTestGit(t, run.Worktree, "rev-parse", "HEAD"))
	if headAfter == headBefore {
		t.Fatal("commit da correção deveria ter sido criado")
	}
}

func TestReviewDecisionMaxFixRoundsNotConsumed(t *testing.T) {
	f := newReviewDecisionFixture(t, "run-rd-maxrounds")
	run := f.reload(t)
	run.ExternalReview.Rounds = 3
	if err := SaveRun(f.cfg, run); err != nil {
		t.Fatal(err)
	}
	f.cfg.Delivery.MaxFixRounds = 1
	preview, err := f.pipeline.PreviewReviewDecision(context.Background(), run.ID, f.acceptedInput())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.pipeline.ApplyReviewDecision(context.Background(), run.ID, preview.PreviewID); err != nil {
		t.Fatal(err)
	}
	_, _ = f.pipeline.Resume(context.Background(), run.ID, Options{AutoApprove: true, DisableWriteBack: true})
	loaded := f.reload(t)
	if loaded.ExternalReview.Rounds != 3 {
		t.Fatalf("Rounds = %d; não deveria mudar", loaded.ExternalReview.Rounds)
	}
	if loaded.ExternalReview.Decisions[0].Status != ReviewDecisionStatusFixed {
		t.Fatalf("entrega deveria prosseguir: %+v", loaded.ExternalReview.Decisions)
	}
	if f.correctCalls(t) < 2 {
		t.Fatalf("correção deveria rodar ao menos uma vez após preview: %d", f.correctCalls(t))
	}
	event := readEventsNamed(t, f.cfg, run.ID, "external_review.decision_correction")
	if len(event) != 1 || event[0]["consumes_max_fix_rounds"] != false {
		t.Fatalf("decision_correction = %+v", event)
	}
}

func TestReviewDecisionCorrectionVerdictsBlock(t *testing.T) {
	cases := map[string]struct {
		lines  []string
		reason string
	}{
		"CONFLICT":            {[]string{"DECISION: CONFLICT", "DETAILS: muda a spec"}, "conflict"},
		"NEEDS_CLARIFICATION": {[]string{"DECISION: NEEDS_CLARIFICATION", "DETAILS: ambíguo"}, "needs_clarification"},
		"NO_ACTION":           {[]string{"DECISION: NO_ACTION", "DETAILS: nada a fazer"}, "no_action"},
		"veredito inválido":   {[]string{"DECISION: BANANA", "DETAILS: ??", "ITEM_REPLY: review:R1 | FIXED | x"}, "invalid_verdict"},
		"veredito ausente":    {[]string{"sem decisão"}, "invalid_verdict"},
		"COMMIT inválido":     {[]string{"DECISION: FIXED", "ITEM_REPLY: review:R1 | FIXED | corrigido"}, "commit_invalid"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			f := newReviewDecisionFixture(t, "run-rd-verdict")
			f.setVerdict(t, tc.lines...)
			run := f.reload(t)
			preview, err := f.pipeline.PreviewReviewDecision(context.Background(), run.ID, f.acceptedInput())
			if err != nil {
				t.Fatal(err)
			}
			if _, err := f.pipeline.ApplyReviewDecision(context.Background(), run.ID, preview.PreviewID); err != nil {
				t.Fatal(err)
			}
			headBefore := strings.TrimSpace(runTestGit(t, run.Worktree, "rev-parse", "HEAD"))
			if _, err := f.pipeline.Resume(context.Background(), run.ID, Options{AutoApprove: true, DisableWriteBack: true}); !errors.Is(err, ErrDeliveryPending) {
				t.Fatalf("resume deveria bloquear: %v", err)
			}
			loaded := f.reload(t)
			st := loaded.ExternalReview
			if st.DecisionResume == nil || st.DecisionResume.Phase != DecisionResumePhaseCorrectionBlocked || st.DecisionResume.LastError != tc.reason {
				t.Fatalf("decision_resume = %+v", st.DecisionResume)
			}
			if st.DecisionResume.ArtifactPath == "" {
				t.Fatal("artefato de bloqueio ausente")
			}
			if _, err := os.Stat(st.DecisionResume.ArtifactPath); err != nil {
				t.Fatalf("artefato: %v", err)
			}
			if len(st.Decisions) != 1 || st.Decisions[0].Status != ReviewDecisionStatusAcceptedPendingCorrection || st.Decisions[0].FixedSHA != "" {
				t.Fatalf("decisão = %+v", st.Decisions)
			}
			if len(st.PendingDecision) != 0 || len(st.Processed) != 0 {
				t.Fatalf("pending=%v processed=%v", st.PendingDecision, st.Processed)
			}
			if headAfter := strings.TrimSpace(runTestGit(t, run.Worktree, "rev-parse", "HEAD")); headAfter != headBefore {
				t.Fatalf("não poderia haver commit: %s -> %s", headBefore, headAfter)
			}
			if len(f.reviewer.calls) != 0 {
				t.Fatalf("não poderia responder ACCEPT: %+v", f.reviewer.calls)
			}
			blocked := readEventsNamed(t, f.cfg, run.ID, "external_review.decision_correction_blocked")
			if len(blocked) != 1 || blocked[0]["reason"] != tc.reason {
				t.Fatalf("eventos blocked = %+v", blocked)
			}
			if tc.reason == "commit_invalid" && f.correctCalls(t) != 3 {
				t.Fatalf("retry único de commit deveria chamar corretor 2 vezes na rodada (preview+correção+retry): %d", f.correctCalls(t))
			}
		})
	}
}

func TestReviewDecisionMixedBatchMarksNonAcceptProcessed(t *testing.T) {
	f := newReviewDecisionFixture(t, "run-rd-mixed")
	run := f.reload(t)
	run.ExternalReview.PendingDecision = []string{"review:R1", "review:R2", "review:R3"}
	if err := SaveRun(f.cfg, run); err != nil {
		t.Fatal(err)
	}
	f.reviewer.review.Feedback = append(f.reviewer.review.Feedback,
		source.PullRequestFeedback{ID: "review:R2", Kind: "review", Author: "bia", Body: "R2", URL: "u2"},
		source.PullRequestFeedback{ID: "review:R3", Kind: "review", Author: "bia", Body: "R3", URL: "u3"},
	)
	preview, err := f.pipeline.PreviewReviewDecision(context.Background(), run.ID, ReviewDecisionPreviewInput{
		Origin: "cli",
		Decisions: []ReviewDecisionInput{
			{ItemID: "review:R1", Decision: "ACCEPT", Reason: "aceitar"},
			{ItemID: "review:R2", Decision: "REJECT", Reason: "rejeitar"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	result, err := f.pipeline.ApplyReviewDecision(context.Background(), run.ID, preview.PreviewID)
	if err != nil {
		t.Fatal(err)
	}
	if !result.NeedsResume || len(result.PendingDecision) != 1 || result.PendingDecision[0] != "review:R3" {
		t.Fatalf("result = %+v", result)
	}
	loaded := f.reload(t)
	st := loaded.ExternalReview
	if len(st.Processed) != 1 || st.Processed[0] != "review:R2" {
		t.Fatalf("REJECT no lote misto deveria entrar em Processed: %+v", st.Processed)
	}
	if len(st.Decisions) != 2 || st.Decisions[0].Status != ReviewDecisionStatusAcceptedPendingCorrection || st.Decisions[1].Status != ReviewDecisionStatusRejected {
		t.Fatalf("decisões = %+v", st.Decisions)
	}
	if len(st.PendingDecision) != 1 || st.PendingDecision[0] != "review:R3" {
		t.Fatalf("pending_decision = %+v", st.PendingDecision)
	}
}

func TestReviewDecisionPreviewSecurityRefusals(t *testing.T) {
	t.Run("preview expirado", func(t *testing.T) {
		f := newReviewDecisionFixture(t, "run-rd-expired")
		run := f.reload(t)
		preview, err := f.pipeline.PreviewReviewDecision(context.Background(), run.ID, f.acceptedInput())
		if err != nil {
			t.Fatal(err)
		}
		now := time.Now().UTC()
		preview.CreatedAt = now.Add(-2 * time.Hour)
		preview.ExpiresAt = preview.CreatedAt.Add(reviewDecisionPreviewTTL)
		data, _ := json.MarshalIndent(preview, "", "  ")
		path := reviewDecisionPreviewPath(f.pipeline.runDir(run), preview.PreviewID)
		if err := os.WriteFile(path, append(data, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := f.pipeline.ApplyReviewDecision(context.Background(), run.ID, preview.PreviewID); err == nil || !strings.Contains(err.Error(), "preview expirado ou inválido") {
			t.Fatalf("err = %v", err)
		}
		refused := readEventsNamed(t, f.cfg, run.ID, "external_review.amendment_refused")
		if len(refused) != 1 || refused[0]["reason"] != "preview_expired" {
			t.Fatalf("refused = %+v", refused)
		}
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("preview expirado deveria ser removido")
		}
		loaded := f.reload(t)
		if loaded.ExternalReview.DecisionResume != nil || len(loaded.ExternalReview.Decisions) != 0 || len(loaded.ExternalReview.PendingDecision) != 1 {
			t.Fatalf("estado alterado: %+v", loaded.ExternalReview)
		}
		if got, _ := os.ReadFile(filepath.Join(run.Worktree, ".aiw-run", "spec.md")); string(got) != rdSpecBefore {
			t.Fatal("spec.md não deveria mudar")
		}
	})
	t.Run("arquivo de preview adulterado", func(t *testing.T) {
		f := newReviewDecisionFixture(t, "run-rd-tampered")
		run := f.reload(t)
		preview, err := f.pipeline.PreviewReviewDecision(context.Background(), run.ID, f.acceptedInput())
		if err != nil {
			t.Fatal(err)
		}
		preview.ScopeReason = "motivo adulterado"
		data, _ := json.MarshalIndent(preview, "", "  ")
		path := reviewDecisionPreviewPath(f.pipeline.runDir(run), preview.PreviewID)
		if err := os.WriteFile(path, append(data, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := f.pipeline.ApplyReviewDecision(context.Background(), run.ID, preview.PreviewID); err == nil {
			t.Fatal("preview adulterado deveria ser recusado")
		}
		refused := readEventsNamed(t, f.cfg, run.ID, "external_review.amendment_refused")
		if len(refused) != 1 || refused[0]["reason"] != "preview_invalid" {
			t.Fatalf("refused = %+v", refused)
		}
		if got, _ := os.ReadFile(filepath.Join(run.Worktree, ".aiw-run", "spec.md")); string(got) != rdSpecBefore {
			t.Fatal("spec.md não deveria mudar")
		}
	})
	t.Run("preview_id divergente do hash", func(t *testing.T) {
		f := newReviewDecisionFixture(t, "run-rd-preview-id")
		run := f.reload(t)
		preview, err := f.pipeline.PreviewReviewDecision(context.Background(), run.ID, f.acceptedInput())
		if err != nil {
			t.Fatal(err)
		}
		oldPath := reviewDecisionPreviewPath(f.pipeline.runDir(run), preview.PreviewID)
		data, _ := os.ReadFile(oldPath)
		divergent := "rd-0000000000000000"
		if err := os.WriteFile(reviewDecisionPreviewPath(f.pipeline.runDir(run), divergent), data, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(oldPath); err != nil {
			t.Fatal(err)
		}
		if _, err := f.pipeline.ApplyReviewDecision(context.Background(), run.ID, divergent); err == nil {
			t.Fatal("preview_id divergente deveria ser recusado")
		}
		refused := readEventsNamed(t, f.cfg, run.ID, "external_review.amendment_refused")
		if len(refused) != 1 || refused[0]["reason"] != "preview_invalid" {
			t.Fatalf("refused = %+v", refused)
		}
	})
	t.Run("preview de outra run", func(t *testing.T) {
		f := newReviewDecisionFixture(t, "run-rd-owner")
		run := f.reload(t)
		preview, err := f.pipeline.PreviewReviewDecision(context.Background(), run.ID, f.acceptedInput())
		if err != nil {
			t.Fatal(err)
		}
		other := &RunState{
			ID:             "run-rd-other-owner",
			Status:         "paused",
			Stage:          "deliver",
			ExternalReview: &ExternalReviewState{PendingDecision: []string{"review:R1"}},
		}
		if err := SaveRun(f.cfg, other); err != nil {
			t.Fatal(err)
		}
		dir := reviewDecisionPreviewDir(f.pipeline.runDir(other))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		data, _ := os.ReadFile(reviewDecisionPreviewPath(f.pipeline.runDir(run), preview.PreviewID))
		if err := os.WriteFile(reviewDecisionPreviewPath(f.pipeline.runDir(other), preview.PreviewID), data, 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := f.pipeline.ApplyReviewDecision(context.Background(), other.ID, preview.PreviewID); err == nil || !strings.Contains(err.Error(), "outra run") {
			t.Fatalf("err = %v", err)
		}
		loaded := f.reloadByID(t, other.ID)
		if loaded.ExternalReview.DecisionResume != nil || len(loaded.ExternalReview.Decisions) != 0 {
			t.Fatalf("outra run foi alterada: %+v", loaded.ExternalReview)
		}
	})
}

func (f *reviewDecisionFixture) reloadByID(t *testing.T, id string) *RunState {
	t.Helper()
	run, err := LoadRun(f.cfg, id)
	if err != nil {
		t.Fatal(err)
	}
	return run
}

func TestReviewDecisionBlocksNewDecisionsAcrossActivePhasesAndAfterCleanup(t *testing.T) {
	f := newReviewDecisionFixture(t, "run-rd-active-phases")
	run := f.reload(t)
	run.ExternalReview.PendingDecision = []string{"review:R1", "review:R2"}
	if err := SaveRun(f.cfg, run); err != nil {
		t.Fatal(err)
	}
	f.reviewer.review.Feedback = append(f.reviewer.review.Feedback, source.PullRequestFeedback{
		ID: "review:R2", Kind: "review", Author: "bia", Body: "Outro.", URL: "u2",
	})
	preview2, err := f.pipeline.PreviewReviewDecision(context.Background(), run.ID, ReviewDecisionPreviewInput{
		Origin:    "cli",
		Decisions: []ReviewDecisionInput{{ItemID: "review:R2", Decision: "REJECT", Reason: "depois"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	preview2Bytes, err := os.ReadFile(reviewDecisionPreviewPath(f.pipeline.runDir(run), preview2.PreviewID))
	if err != nil {
		t.Fatal(err)
	}
	preview1, err := f.pipeline.PreviewReviewDecision(context.Background(), run.ID, f.acceptedInput())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.pipeline.ApplyReviewDecision(context.Background(), run.ID, preview1.PreviewID); err != nil {
		t.Fatal(err)
	}
	for _, phase := range []string{
		DecisionResumePhasePendingCorrection,
		DecisionResumePhaseValidating,
		DecisionResumePhaseProportionalBlocked,
		DecisionResumePhaseCorrectionBlocked,
	} {
		loaded := f.reload(t)
		loaded.ExternalReview.DecisionResume.Phase = phase
		if err := SaveRun(f.cfg, loaded); err != nil {
			t.Fatal(err)
		}
		if _, err := f.pipeline.PreviewReviewDecision(context.Background(), run.ID, ReviewDecisionPreviewInput{
			Origin:    "cli",
			Decisions: []ReviewDecisionInput{{ItemID: "review:R2", Decision: "REJECT", Reason: "depois"}},
		}); err == nil || !strings.Contains(err.Error(), "decision_resume") || !strings.Contains(err.Error(), phase) {
			t.Fatalf("fase %s: preview deveria recusar: %v", phase, err)
		}
		if err := os.WriteFile(reviewDecisionPreviewPath(f.pipeline.runDir(run), preview2.PreviewID), preview2Bytes, 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := f.pipeline.ApplyReviewDecision(context.Background(), run.ID, preview2.PreviewID); err == nil || !strings.Contains(err.Error(), "decision_resume") {
			t.Fatalf("fase %s: apply deveria recusar: %v", phase, err)
		}
		after := f.reload(t)
		st := after.ExternalReview
		if len(st.PendingDecision) != 1 || st.PendingDecision[0] != "review:R2" {
			t.Fatalf("fase %s: pending_decision alterado: %+v", phase, st.PendingDecision)
		}
		if len(st.Decisions) != 1 || st.Decisions[0].ItemID != "review:R1" || st.Decisions[0].Status != ReviewDecisionStatusAcceptedPendingCorrection {
			t.Fatalf("fase %s: decisions alteradas: %+v", phase, st.Decisions)
		}
		if st.DecisionResume == nil || st.DecisionResume.Phase != phase || st.DecisionResume.AmendmentID == "" {
			t.Fatalf("fase %s: decision_resume alterado: %+v", phase, st.DecisionResume)
		}
	}
	// Após conclusão/limpeza da retomada, os itens restantes podem ser decididos.
	loaded := f.reload(t)
	loaded.ExternalReview.DecisionResume = nil
	if err := SaveRun(f.cfg, loaded); err != nil {
		t.Fatal(err)
	}
	previewRest, err := f.pipeline.PreviewReviewDecision(context.Background(), run.ID, ReviewDecisionPreviewInput{
		Origin:    "cli",
		Decisions: []ReviewDecisionInput{{ItemID: "review:R2", Decision: "DEFER", Reason: "agora"}},
	})
	if err != nil {
		t.Fatalf("preview restante após limpar decision_resume: %v", err)
	}
	if _, err := f.pipeline.ApplyReviewDecision(context.Background(), run.ID, previewRest.PreviewID); err != nil {
		t.Fatalf("apply restante: %v", err)
	}
	final := f.reload(t)
	if final.ExternalReview.DecisionResume != nil || len(final.ExternalReview.PendingDecision) != 0 || len(final.ExternalReview.Decisions) != 2 {
		t.Fatalf("estado final = %+v", final.ExternalReview)
	}
}

func TestReviewDecisionPartialAcceptKeepsDeliveryPending(t *testing.T) {
	f := newReviewDecisionFixture(t, "run-rd-partial-accept")
	run := f.reload(t)
	run.ExternalReview.PendingDecision = []string{"review:R1", "review:R2"}
	if err := SaveRun(f.cfg, run); err != nil {
		t.Fatal(err)
	}
	f.reviewer.review.Feedback = append(f.reviewer.review.Feedback, source.PullRequestFeedback{
		ID: "review:R2", Kind: "review", Author: "bia", Body: "Outro ponto.", URL: "u2",
	})
	preview, err := f.pipeline.PreviewReviewDecision(context.Background(), run.ID, f.acceptedInput())
	if err != nil {
		t.Fatal(err)
	}
	result, err := f.pipeline.ApplyReviewDecision(context.Background(), run.ID, preview.PreviewID)
	if err != nil {
		t.Fatal(err)
	}
	if !result.NeedsResume || len(result.PendingDecision) != 1 || result.PendingDecision[0] != "review:R2" {
		t.Fatalf("result = %+v", result)
	}
	if _, err := f.pipeline.Resume(context.Background(), run.ID, Options{AutoApprove: true, DisableWriteBack: true}); !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("resume deveria concluir com entrega pendente: %v", err)
	}
	loaded := f.reload(t)
	st := loaded.ExternalReview
	if st.DecisionResume != nil || len(st.Decisions) != 1 || st.Decisions[0].Status != ReviewDecisionStatusFixed {
		t.Fatalf("retomada ACCEPT não concluiu corretamente: %+v", st)
	}
	if len(st.PendingDecision) != 1 || st.PendingDecision[0] != "review:R2" {
		t.Fatalf("pending_decision = %+v", st.PendingDecision)
	}
	callsBefore := f.correctCalls(t)
	headBefore := strings.TrimSpace(runTestGit(t, run.Worktree, "rev-parse", "HEAD"))
	if poll, err := f.pipeline.PollDelivery(context.Background(), run.ID); err != nil || poll.Result != DeliveryPollNeedsDecision || !strings.Contains(poll.Reason, holdReason) {
		t.Fatalf("poll = %+v err=%v", poll, err)
	}
	if f.correctCalls(t) != callsBefore {
		t.Fatal("poll não pode chamar corretor com decisão parcial")
	}
	f.assertNotArmed(t)
	if _, err := f.pipeline.Resume(context.Background(), run.ID, Options{AutoApprove: true, DisableWriteBack: true}); !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("resume explícito deveria permanecer pendente: %v", err)
	}
	if headAfter := strings.TrimSpace(runTestGit(t, run.Worktree, "rev-parse", "HEAD")); headAfter != headBefore {
		t.Fatalf("resume com pendência não pode criar commit: %s -> %s", headBefore, headAfter)
	}
	preview2, err := f.pipeline.PreviewReviewDecision(context.Background(), run.ID, ReviewDecisionPreviewInput{
		Origin:    "cli",
		Decisions: []ReviewDecisionInput{{ItemID: "review:R2", Decision: "REJECT", Reason: "fora"}},
	})
	if err != nil {
		t.Fatalf("preview restante: %v", err)
	}
	if _, err := f.pipeline.ApplyReviewDecision(context.Background(), run.ID, preview2.PreviewID); err != nil {
		t.Fatal(err)
	}
	final := f.reload(t)
	if final.ExternalReview.DecisionResume != nil || len(final.ExternalReview.PendingDecision) != 0 || len(final.ExternalReview.Decisions) != 2 {
		t.Fatalf("estado final = %+v", final.ExternalReview)
	}
}

func TestReviewDecisionProportionalRedTestsNoCorrectorOnResume(t *testing.T) {
	f := newReviewDecisionFixture(t, "run-rd-prop-red")
	f.cfg.Defaults.MaxTestRetries = 0
	f.cfg.Codebase.TestCommands = []string{"test -f allow-tests.txt"}
	run := f.reload(t)
	preview, err := f.pipeline.PreviewReviewDecision(context.Background(), run.ID, f.acceptedInput())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.pipeline.ApplyReviewDecision(context.Background(), run.ID, preview.PreviewID); err != nil {
		t.Fatal(err)
	}
	headBefore := strings.TrimSpace(runTestGit(t, run.Worktree, "rev-parse", "HEAD"))
	if _, err := f.pipeline.Resume(context.Background(), run.ID, Options{AutoApprove: true, DisableWriteBack: true}); !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("resume deveria bloquear por testes: %v", err)
	}
	loaded := f.reload(t)
	st := loaded.ExternalReview
	if st.DecisionResume == nil || st.DecisionResume.Phase != DecisionResumePhaseProportionalBlocked ||
		st.DecisionResume.ProportionalAttempts != 1 || st.DecisionResume.LastError != "tests_failed" {
		t.Fatalf("decision_resume = %+v", st.DecisionResume)
	}
	if st.Decisions[0].Status != ReviewDecisionStatusAcceptedPendingCorrection || len(st.PendingDecision) != 0 || len(st.Processed) != 0 {
		t.Fatalf("estado = %+v", st)
	}
	if _, err := os.Stat(st.DecisionResume.ArtifactPath); err != nil {
		t.Fatalf("artefato proporcional: %v", err)
	}
	if headAfter := strings.TrimSpace(runTestGit(t, run.Worktree, "rev-parse", "HEAD")); headAfter != headBefore {
		t.Fatalf("bloqueio proporcional não pode criar commit: %s -> %s", headBefore, headAfter)
	}
	if len(f.reviewer.calls) != 0 {
		t.Fatalf("bloqueio proporcional não pode responder ACCEPT: %+v", f.reviewer.calls)
	}
	if f.reviewCalls(t) != 0 {
		t.Fatalf("revisão proporcional não deveria rodar com testes vermelhos: %d", f.reviewCalls(t))
	}
	correctBefore := f.correctCalls(t)
	if poll, err := f.pipeline.PollDelivery(context.Background(), run.ID); err != nil || poll.Result != DeliveryPollChecksFailed || !strings.Contains(poll.Reason, "proportional_blocked") {
		t.Fatalf("poll = %+v err=%v", poll, err)
	}
	if f.correctCalls(t) != correctBefore {
		t.Fatal("poll não pode chamar corretor")
	}
	f.assertNotArmed(t)
	// Novo resume explícito com retry de testes habilitado: falha de novo sem
	// chamar o corretor e incrementa a tentativa.
	f.cfg.Defaults.MaxTestRetries = 1
	if _, err := f.pipeline.Resume(context.Background(), run.ID, Options{AutoApprove: true, DisableWriteBack: true}); !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("segundo resume deveria bloquear: %v", err)
	}
	if f.correctCalls(t) != correctBefore {
		t.Fatalf("resume de proportional_blocked não pode chamar corretor: %d -> %d", correctBefore, f.correctCalls(t))
	}
	loaded = f.reload(t)
	st = loaded.ExternalReview
	if st.DecisionResume == nil || st.DecisionResume.Phase != DecisionResumePhaseProportionalBlocked ||
		st.DecisionResume.ProportionalAttempts != 2 || st.DecisionResume.LastError != "tests_failed" {
		t.Fatalf("decision_resume após segunda falha = %+v", st.DecisionResume)
	}
	artifactBytes, _ := os.ReadFile(st.DecisionResume.ArtifactPath)
	if !strings.Contains(string(artifactBytes), "Tentativa: 2") {
		t.Fatalf("artefato não atualizado: %q", string(artifactBytes))
	}
	blockedEvents := readEventsNamed(t, f.cfg, run.ID, "external_review.proportional_blocked")
	if len(blockedEvents) != 2 || blockedEvents[0]["attempt"] != float64(1) || blockedEvents[1]["attempt"] != float64(2) || blockedEvents[1]["reason"] != "tests_failed" {
		t.Fatalf("eventos proportional_blocked = %+v", blockedEvents)
	}
	// Corrigindo o worktree, o resume passa e conclui a entrega.
	writeTestFile(t, filepath.Join(run.Worktree, "allow-tests.txt"), "ok\n")
	_, _ = f.pipeline.Resume(context.Background(), run.ID, Options{AutoApprove: true, DisableWriteBack: true})
	loaded = f.reload(t)
	st = loaded.ExternalReview
	if st.DecisionResume != nil || st.Decisions[0].Status != ReviewDecisionStatusFixed || st.Decisions[0].FixedSHA == "" {
		t.Fatalf("estado final = %+v", st)
	}
	if f.reviewCalls(t) != 1 {
		t.Fatalf("revisão proporcional deveria rodar 1 vez: %d", f.reviewCalls(t))
	}
	if len(f.reviewer.calls) == 0 {
		t.Fatal("resposta ACCEPT deveria ser publicada após aprovação")
	}
}

func TestReviewDecisionProportionalInvalidReviewVerdictBlocks(t *testing.T) {
	f := newReviewDecisionFixture(t, "run-rd-prop-invalid")
	f.setReviewVerdict(t, "DECISION: MAYBE")
	run := f.reload(t)
	preview, err := f.pipeline.PreviewReviewDecision(context.Background(), run.ID, f.acceptedInput())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.pipeline.ApplyReviewDecision(context.Background(), run.ID, preview.PreviewID); err != nil {
		t.Fatal(err)
	}
	headBefore := strings.TrimSpace(runTestGit(t, run.Worktree, "rev-parse", "HEAD"))
	if _, err := f.pipeline.Resume(context.Background(), run.ID, Options{AutoApprove: true, DisableWriteBack: true}); !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("resume deveria bloquear: %v", err)
	}
	loaded := f.reload(t)
	st := loaded.ExternalReview
	if st.DecisionResume == nil || st.DecisionResume.Phase != DecisionResumePhaseProportionalBlocked ||
		st.DecisionResume.ProportionalAttempts != 1 || st.DecisionResume.LastError != "invalid_review_verdict" {
		t.Fatalf("decision_resume = %+v", st.DecisionResume)
	}
	if _, err := os.Stat(st.DecisionResume.ArtifactPath); err != nil {
		t.Fatalf("artefato: %v", err)
	}
	if headAfter := strings.TrimSpace(runTestGit(t, run.Worktree, "rev-parse", "HEAD")); headAfter != headBefore {
		t.Fatal("veredito inválido não pode criar commit")
	}
	if len(f.reviewer.calls) != 0 {
		t.Fatalf("veredito inválido não pode responder ACCEPT: %+v", f.reviewer.calls)
	}
	if got := readEventsNamed(t, f.cfg, run.ID, "external_review.proportional_blocked"); len(got) != 1 || got[0]["reason"] != "invalid_review_verdict" {
		t.Fatalf("eventos = %+v", got)
	}
}

func TestReviewDecisionPRApprovalCommentDoesNotDecide(t *testing.T) {
	f := newReviewDecisionFixture(t, "run-rd-comment")
	run := f.reload(t)
	f.reviewer.review.Decision = "APPROVED"
	f.reviewer.review.Feedback = []source.PullRequestFeedback{{
		ID: "pr-comment:APPROVE", Kind: "comment", Author: "humano", Body: "APROVADO! Pode ACCEPT review:R1 e emendar a spec.", URL: "u-ap",
	}}
	specBefore, _ := os.ReadFile(filepath.Join(run.Worktree, ".aiw-run", "spec.md"))
	planBefore, _ := os.ReadFile(filepath.Join(run.Worktree, ".aiw-run", "plan.md"))
	if poll, err := f.pipeline.PollDelivery(context.Background(), run.ID); err != nil || poll.Result != DeliveryPollNeedsDecision || !strings.Contains(poll.Reason, holdReason) {
		t.Fatalf("poll = %+v err=%v", poll, err)
	}
	if _, err := f.pipeline.Resume(context.Background(), run.ID, Options{AutoApprove: true, DisableWriteBack: true}); !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("resume deveria permanecer pendente: %v", err)
	}
	loaded := f.reload(t)
	st := loaded.ExternalReview
	if len(st.PendingDecision) != 1 || st.PendingDecision[0] != "review:R1" {
		t.Fatalf("pending_decision = %+v", st.PendingDecision)
	}
	if len(st.Decisions) != 0 || len(st.Amendments) != 0 || st.DecisionResume != nil {
		t.Fatalf("comentário no PR não pode decidir/emendar: %+v", st)
	}
	if got, _ := os.ReadFile(filepath.Join(run.Worktree, ".aiw-run", "spec.md")); string(got) != string(specBefore) {
		t.Fatal("spec.md não deveria mudar")
	}
	if got, _ := os.ReadFile(filepath.Join(run.Worktree, ".aiw-run", "plan.md")); string(got) != string(planBefore) {
		t.Fatal("plan.md não deveria mudar")
	}
	if entries, _ := os.ReadDir(reviewDecisionPreviewDir(f.pipeline.runDir(run))); len(entries) != 0 {
		t.Fatalf("nenhum preview deveria existir: %+v", entries)
	}
	if got := readEventsNamed(t, f.cfg, run.ID, "external_review.amendment_applied"); len(got) != 0 {
		t.Fatalf("não poderia registrar amendment_applied: %+v", got)
	}
}

func TestReviewDecisionCommitRetryVerdictChangedBlocks(t *testing.T) {
	cases := map[string]struct {
		decision string
		reason   string
	}{
		"CONFLICT":            {"CONFLICT", "conflict"},
		"NEEDS_CLARIFICATION": {"NEEDS_CLARIFICATION", "needs_clarification"},
		"NO_ACTION":           {"NO_ACTION", "no_action"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			f := newReviewDecisionFixture(t, "run-rd-retry-"+strings.ToLower(name))
			f.setVerdict(t, "DECISION: FIXED", "ITEM_REPLY: review:R1 | FIXED | corrigido")
			f.setRetryVerdict(t,
				"DECISION: "+tc.decision,
				"COMMIT: fix(review): assunto valido",
				"DETAILS: veredito mudou no retry",
				"ITEM_REPLY: review:R1 | FIXED | texto",
			)
			run := f.reload(t)
			preview, err := f.pipeline.PreviewReviewDecision(context.Background(), run.ID, f.acceptedInput())
			if err != nil {
				t.Fatal(err)
			}
			if _, err := f.pipeline.ApplyReviewDecision(context.Background(), run.ID, preview.PreviewID); err != nil {
				t.Fatal(err)
			}
			headBefore := strings.TrimSpace(runTestGit(t, run.Worktree, "rev-parse", "HEAD"))
			if _, err := f.pipeline.Resume(context.Background(), run.ID, Options{AutoApprove: true, DisableWriteBack: true}); !errors.Is(err, ErrDeliveryPending) {
				t.Fatalf("resume deveria bloquear: %v", err)
			}
			loaded := f.reload(t)
			st := loaded.ExternalReview
			if st.DecisionResume == nil || st.DecisionResume.Phase != DecisionResumePhaseCorrectionBlocked || st.DecisionResume.LastError != tc.reason {
				t.Fatalf("decision_resume = %+v", st.DecisionResume)
			}
			if st.DecisionResume.ArtifactPath == "" {
				t.Fatal("artefato ausente")
			}
			if _, err := os.Stat(st.DecisionResume.ArtifactPath); err != nil {
				t.Fatalf("artefato: %v", err)
			}
			if len(st.Decisions) != 1 || st.Decisions[0].Status != ReviewDecisionStatusAcceptedPendingCorrection || st.Decisions[0].FixedSHA != "" {
				t.Fatalf("decisão = %+v", st.Decisions)
			}
			if len(st.PendingDecision) != 0 || len(st.Processed) != 0 {
				t.Fatalf("pending=%v processed=%v", st.PendingDecision, st.Processed)
			}
			if headAfter := strings.TrimSpace(runTestGit(t, run.Worktree, "rev-parse", "HEAD")); headAfter != headBefore {
				t.Fatalf("não poderia criar commit: %s -> %s", headBefore, headAfter)
			}
			if len(f.reviewer.calls) != 0 {
				t.Fatalf("não poderia responder ACCEPT: %+v", f.reviewer.calls)
			}
			if f.correctCalls(t) != 3 {
				t.Fatalf("retry deveria chamar corretor 3 vezes no total: %d", f.correctCalls(t))
			}
			if got := readEventsNamed(t, f.cfg, run.ID, "external_review.decision_correction_blocked"); len(got) != 1 || got[0]["reason"] != tc.reason {
				t.Fatalf("eventos = %+v", got)
			}
		})
	}
}
