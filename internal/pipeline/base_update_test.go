package pipeline

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/source"
	"github.com/donwellus/aiw/internal/worktree"
)

func sourceTaskForTest(id string) source.Task {
	return source.Task{Source: "folder", ExternalID: id, Title: id, ClaimKey: "folder:" + id}
}

func baseUpdatePolicyPtr(v string) *string { return &v }

func setupBaseUpdateFixture(t *testing.T, policy string, testCmd string) (*branchSyncFixture, *stubCIProvider, *RunState) {
	t.Helper()
	f := newBranchSyncFixture(t, nil)
	if testCmd != "" {
		f.cfg.Codebase.TestCommands = []string{testCmd}
	}
	f.cfg.Delivery.BaseUpdate.DefaultBranch = baseUpdatePolicyPtr(policy)
	head := strings.TrimSpace(runGitTest(t, f.wt.Path, "rev-parse", "HEAD"))
	stub := &stubCIProvider{}
	stub.Status = prStatus{
		State:          "OPEN",
		Mergeable:      "MERGEABLE",
		HeadRefOid:     head,
		BaseRefOid:     f.run.BaseCommit,
		ReviewDecision: "APPROVED",
		StatusChecks:   []prCheck{{Name: "verify", Status: "COMPLETED", Conclusion: "SUCCESS", HeadSHA: head}},
	}
	f.pipeline.CheckProvider = stub
	// Set delivery manually for manual review path checks.
	f.run.Delivery.Status = DeliveryStatusManualReview
	if err := SaveRun(f.cfg, f.run); err != nil {
		t.Fatal(err)
	}
	return f, stub, f.run
}

func readBaseUpdateEvents(t *testing.T, cfg *config.Config, runID string) []map[string]any {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(cfg.RunsDir(), runID, "events.jsonl"))
	if err != nil {
		return nil
	}
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var event map[string]any
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			t.Fatalf("evento inválido: %v", err)
		}
		if strings.HasPrefix(event["name"].(string), "base.update.") {
			out = append(out, event)
		}
	}
	return out
}

func requireBaseUpdateEventString(t *testing.T, ev map[string]any, field, want string) {
	t.Helper()
	got, ok := ev[field].(string)
	if !ok || got != strings.TrimSpace(want) {
		t.Fatalf("evento %v campo %s = %#v (%T), esperado %q; evento completo=%+v", ev["name"], field, ev[field], ev[field], strings.TrimSpace(want), ev)
	}
}

func assertBaseUpdateDeferredEvent(t *testing.T, ev map[string]any, head, base, kind, policy, reason, next string) {
	t.Helper()
	requireBaseUpdateEventString(t, ev, "name", "base.update.deferred")
	requireBaseUpdateEventString(t, ev, "head", head)
	requireBaseUpdateEventString(t, ev, "base", base)
	requireBaseUpdateEventString(t, ev, "base_kind", kind)
	requireBaseUpdateEventString(t, ev, "policy", policy)
	requireBaseUpdateEventString(t, ev, "reason", reason)
	requireBaseUpdateEventString(t, ev, "next_condition", next)
}

func assertBaseUpdateRejectedEvent(t *testing.T, ev map[string]any, head, base, kind, policy, reason, next string) {
	t.Helper()
	requireBaseUpdateEventString(t, ev, "name", "base.update.rejected")
	requireBaseUpdateEventString(t, ev, "head", head)
	requireBaseUpdateEventString(t, ev, "base", base)
	requireBaseUpdateEventString(t, ev, "base_kind", kind)
	requireBaseUpdateEventString(t, ev, "policy", policy)
	requireBaseUpdateEventString(t, ev, "reason", reason)
	requireBaseUpdateEventString(t, ev, "next_condition", next)
}

func assertBaseUpdateApprovalDismissedEvent(t *testing.T, ev map[string]any, head, base, kind, policy, review string) {
	t.Helper()
	requireBaseUpdateEventString(t, ev, "name", "base.update.approval_dismissed")
	requireBaseUpdateEventString(t, ev, "head", head)
	requireBaseUpdateEventString(t, ev, "base", base)
	requireBaseUpdateEventString(t, ev, "base_kind", kind)
	requireBaseUpdateEventString(t, ev, "policy", policy)
	requireBaseUpdateEventString(t, ev, "review_decision", review)
}

func TestBaseUpdateWaitDefersWithoutActions(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	sentinel := filepath.Join(dir, "tests-ran")
	script := filepath.Join(dir, "test.sh")
	if err := os.WriteFile(script, []byte(fmt.Sprintf("#!/bin/sh\nprintf ran > %q\nexit 0\n", sentinel)), 0o755); err != nil {
		t.Fatal(err)
	}
	ghDir := t.TempDir()
	ghLog := filepath.Join(ghDir, "gh.log")
	if err := os.WriteFile(filepath.Join(ghDir, "gh"), []byte(fmt.Sprintf("#!/bin/sh\necho \"$*\" >> %q\nexit 0\n", ghLog)), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", ghDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	f, _, _ := setupBaseUpdateFixture(t, "wait", script)
	newBase := f.advanceMain(t, "main.txt", "advance")
	headBefore := strings.TrimSpace(runGitTest(t, f.wt.Path, "rev-parse", "HEAD"))
	remoteBefore := f.remoteHead(t)
	run := f.reload(t)
	// stub BaseRefOid must reflect new base; update status
	stub := f.pipeline.checkProvider().(*stubCIProvider)
	stub.Status.BaseRefOid = newBase
	stub.Status.HeadRefOid = headBefore
	changed, err := f.pipeline.evaluateBaseUpdate(ctx, run, stub.Status, nil, config.BaseUpdateKindDefaultBranch)
	if err != nil || changed {
		t.Fatalf("wait changed=%v err=%v", changed, err)
	}
	if _, statErr := os.Stat(sentinel); !os.IsNotExist(statErr) {
		t.Fatalf("wait não podia executar test_commands (sentinel=%v)", statErr)
	}
	if head := strings.TrimSpace(runGitTest(t, f.wt.Path, "rev-parse", "HEAD")); head != headBefore {
		t.Fatalf("wait não podia fazer merge/reset: head=%s esperado=%s", head, headBefore)
	}
	if head := f.remoteHead(t); head != remoteBefore {
		t.Fatalf("wait não podia fazer push: remote=%q esperado=%q", head, remoteBefore)
	}
	if data, readErr := os.ReadFile(ghLog); readErr == nil && strings.Contains(string(data), "update-branch") {
		t.Fatalf("wait não podia chamar gh pr update-branch: %s", data)
	}
	loaded := f.reload(t)
	if loaded.BaseUpdate == nil || !loaded.BaseUpdate.Behind || loaded.BaseUpdate.Reason != BaseUpdateReasonWaitPolicy || loaded.BaseUpdate.NextCondition != BaseUpdateNextPolicyChange || len(loaded.BaseUpdate.Attempted) != 0 {
		t.Fatalf("estado = %+v", loaded.BaseUpdate)
	}
	if loaded.BaseCommit == newBase {
		t.Fatal("wait não podia alterar BaseCommit")
	}
	events := readBaseUpdateEvents(t, f.cfg, run.ID)
	if len(events) != 1 {
		t.Fatalf("eventos = %+v", events)
	}
	assertBaseUpdateDeferredEvent(t, events[0], headBefore, newBase, config.BaseUpdateKindDefaultBranch, config.BaseUpdatePolicyWait, BaseUpdateReasonWaitPolicy, BaseUpdateNextPolicyChange)
}

func TestBaseUpdateOnAdvanceAppliesWithMergeAndTests(t *testing.T) {
	t.Parallel()
	f, _, _ := setupBaseUpdateFixture(t, "on_advance", "true")
	newBase := f.advanceMain(t, "other.txt", "advance")
	run := f.reload(t)
	stub := f.pipeline.checkProvider().(*stubCIProvider)
	stub.Status.BaseRefOid = newBase
	oldHead := strings.TrimSpace(runGitTest(t, f.wt.Path, "rev-parse", "HEAD"))
	res, err := f.pipeline.ApplyBaseUpdate(context.Background(), run.ID, config.BaseUpdateKindDefaultBranch)
	if err != nil {
		t.Fatalf("ApplyBaseUpdate: %v", err)
	}
	if !res.Changed || res.Status != BaseUpdateStatusApplied || !res.Pushed {
		t.Fatalf("resultado = %+v", res)
	}
	loaded := f.reload(t)
	newHead := strings.TrimSpace(runGitTest(t, f.wt.Path, "rev-parse", "HEAD"))
	if newHead == oldHead || loaded.BaseCommit != newBase || loaded.BaseUpdate.Behind {
		t.Fatalf("estado loaded = %+v newHead=%s oldHead=%s", loaded, newHead, oldHead)
	}
	// Branch contém a base atual.
	contained, err := f.wt.IsAncestor(context.Background(), newBase, newHead)
	if err != nil || !contained {
		t.Fatalf("base não contida: contained=%v err=%v", contained, err)
	}
	// Exatamente um commit de merge --no-ff (dois parents).
	parents := strings.Fields(strings.TrimSpace(runGitTest(t, f.wt.Path, "rev-list", "--parents", "-n", "1", "HEAD")))
	if len(parents) != 3 {
		t.Fatalf("merge commit esperado (2 parents), rev-list=%v", parents)
	}
	// Remoto recebeu push.
	if f.remoteHead(t) != newHead {
		t.Fatalf("remote head=%s newHead=%s", f.remoteHead(t), newHead)
	}
	// Testes executados mesmo com diff não relacionado.
	if log := f.pipeline.readWork(loaded, "test.log"); !strings.Contains(log, "$ true") {
		t.Fatalf("test.log sem comando: %q", log)
	}
	events := readBaseUpdateEvents(t, f.cfg, run.ID)
	applied := false
	for _, ev := range events {
		if ev["name"] == "base.update.applied" {
			applied = true
			if ev["head"] != oldHead || ev["old_head"] != oldHead || ev["new_head"] != newHead || ev["base"] != newBase || ev["base_kind"] != "default_branch" || ev["policy"] != "on_advance" || ev["pushed"] != true {
				t.Fatalf("evento applied = %+v", ev)
			}
		}
	}
	if !applied {
		t.Fatalf("base.update.applied ausente: %+v", events)
	}
	if loaded81 := loaded.CIFix; loaded81 == nil || loaded81.LastHead != newHead || loaded81.LastHeadSource != "branch_sync" {
		t.Fatalf("CIFix = %+v", loaded.CIFix)
	}
}

func TestBaseUpdateWhenApprovedDefersAndApprovalDismissed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f, stub, _ := setupBaseUpdateFixture(t, "when_approved", "true")
	newBase := f.advanceMain(t, "other2.txt", "advance")
	run := f.reload(t)
	oldHead := strings.TrimSpace(runGitTest(t, f.wt.Path, "rev-parse", "HEAD"))
	stub.Status.BaseRefOid = newBase
	stub.Status.HeadRefOid = oldHead
	stub.Status.ReviewDecision = "REVIEW_REQUIRED"
	changed, err := f.pipeline.evaluateBaseUpdate(ctx, run, stub.Status, nil, config.BaseUpdateKindDefaultBranch)
	if err != nil || changed {
		t.Fatalf("changed=%v err=%v", changed, err)
	}
	loaded := f.reload(t)
	if loaded.BaseUpdate == nil || loaded.BaseUpdate.Reason != BaseUpdateReasonApprovalRequired || loaded.BaseUpdate.NextCondition != BaseUpdateNextApproval || len(loaded.BaseUpdate.Attempted) != 0 {
		t.Fatalf("estado = %+v", loaded.BaseUpdate)
	}
	events := readBaseUpdateEvents(t, f.cfg, run.ID)
	if len(events) != 1 {
		t.Fatalf("eventos de adiamento = %+v", events)
	}
	assertBaseUpdateDeferredEvent(t, events[0], oldHead, newBase, config.BaseUpdateKindDefaultBranch, config.BaseUpdatePolicyWhenApproved, BaseUpdateReasonApprovalRequired, BaseUpdateNextApproval)
	// Agora aprovado -> aplica; status pós-push sem aprovação -> dismiss.
	run = f.reload(t)
	stub.Status.ReviewDecision = "APPROVED"
	stub.StatusFn = func(context.Context, *RunState) (prStatus, error) {
		s := stub.Status
		s.ReviewDecision = "REVIEW_REQUIRED"
		s.HeadRefOid = strings.TrimSpace(runGitTest(t, f.wt.Path, "rev-parse", "HEAD"))
		return s, nil
	}
	changed, err = f.pipeline.evaluateBaseUpdate(ctx, run, stub.Status, nil, config.BaseUpdateKindDefaultBranch)
	if err != nil || !changed {
		t.Fatalf("approved changed=%v err=%v", changed, err)
	}
	loaded = f.reload(t)
	if loaded.BaseUpdate == nil || !loaded.BaseUpdate.ApprovalDismissed || loaded.BaseUpdate.Status != BaseUpdateStatusApplied {
		t.Fatalf("estado dismiss = %+v", loaded.BaseUpdate)
	}
	newHead := strings.TrimSpace(runGitTest(t, f.wt.Path, "rev-parse", "HEAD"))
	if newHead == oldHead {
		t.Fatal("atualização aprovada deveria mudar o head")
	}
	foundDismiss := false
	for _, ev := range readBaseUpdateEvents(t, f.cfg, run.ID) {
		if ev["name"] == "base.update.approval_dismissed" {
			foundDismiss = true
			assertBaseUpdateApprovalDismissedEvent(t, ev, newHead, newBase, config.BaseUpdateKindDefaultBranch, config.BaseUpdatePolicyWhenApproved, "REVIEW_REQUIRED")
		}
	}
	if !foundDismiss {
		t.Fatal("base.update.approval_dismissed ausente")
	}
}

func TestBaseUpdateWhenApprovedPendingFeedbackDefersThenClears(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()
	sentinel := filepath.Join(dir, "tests-ran")
	script := filepath.Join(dir, "test.sh")
	if err := os.WriteFile(script, []byte(fmt.Sprintf("#!/bin/sh\nprintf ran > %q\nexit 0\n", sentinel)), 0o755); err != nil {
		t.Fatal(err)
	}
	f, stub, _ := setupBaseUpdateFixture(t, "when_approved", script)
	newBase := f.advanceMain(t, "pending-feedback-base.txt", "advance\n")
	run := f.reload(t)
	run.ExternalReview = &ExternalReviewState{PendingDecision: []string{"feedback-item-1"}}
	if err := SaveRun(f.cfg, run); err != nil {
		t.Fatal(err)
	}
	headBefore := strings.TrimSpace(runGitTest(t, f.wt.Path, "rev-parse", "HEAD"))
	remoteBefore := f.remoteHead(t)
	stub.Status.BaseRefOid = newBase
	stub.Status.HeadRefOid = headBefore
	stub.Status.ReviewDecision = "APPROVED"

	changed, err := f.pipeline.evaluateBaseUpdate(ctx, run, stub.Status, nil, config.BaseUpdateKindDefaultBranch)
	if err != nil || changed {
		t.Fatalf("com feedback pendente changed=%v err=%v", changed, err)
	}
	if _, statErr := os.Stat(sentinel); !os.IsNotExist(statErr) {
		t.Fatalf("com feedback pendente não podia rodar test_commands: %v", statErr)
	}
	if head := strings.TrimSpace(runGitTest(t, f.wt.Path, "rev-parse", "HEAD")); head != headBefore {
		t.Fatalf("com feedback pendente não podia fazer merge: %s != %s", head, headBefore)
	}
	if head := f.remoteHead(t); head != remoteBefore {
		t.Fatalf("com feedback pendente não podia fazer push: %q -> %q", remoteBefore, head)
	}
	loaded := f.reload(t)
	if loaded.BaseUpdate == nil || loaded.BaseUpdate.Status != BaseUpdateStatusDeferred ||
		loaded.BaseUpdate.Reason != BaseUpdateReasonPendingFeedback ||
		loaded.BaseUpdate.NextCondition != BaseUpdateNextPendingFeedback ||
		!loaded.BaseUpdate.Behind || len(loaded.BaseUpdate.Attempted) != 0 {
		t.Fatalf("estado pendente = %+v", loaded.BaseUpdate)
	}
	events := readBaseUpdateEvents(t, f.cfg, loaded.ID)
	if len(events) != 1 {
		t.Fatalf("eventos pendente = %+v", events)
	}
	assertBaseUpdateDeferredEvent(t, events[0], headBefore, newBase, config.BaseUpdateKindDefaultBranch, config.BaseUpdatePolicyWhenApproved, BaseUpdateReasonPendingFeedback, BaseUpdateNextPendingFeedback)

	// Limpar o feedback mantém a mesma combinação head+base e deve aplicar.
	loaded.ExternalReview.PendingDecision = nil
	if err := SaveRun(f.cfg, loaded); err != nil {
		t.Fatal(err)
	}
	changed, err = f.pipeline.evaluateBaseUpdate(ctx, loaded, stub.Status, nil, config.BaseUpdateKindDefaultBranch)
	if err != nil || !changed {
		t.Fatalf("após limpar feedback changed=%v err=%v", changed, err)
	}
	final := f.reload(t)
	if final.BaseCommit != newBase || final.BaseUpdate == nil ||
		final.BaseUpdate.Status != BaseUpdateStatusApplied || final.BaseUpdate.Behind {
		t.Fatalf("estado final = %+v basecommit=%s", final.BaseUpdate, final.BaseCommit)
	}
	if _, statErr := os.Stat(sentinel); statErr != nil {
		t.Fatalf("após limpar feedback test_commands deveria rodar: %v", statErr)
	}
	if head := f.remoteHead(t); head == "" || head == headBefore {
		t.Fatalf("após limpar feedback deveria haver push: %q", head)
	}
}

func TestBaseUpdateFailureConsumesCombination(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f, _, _ := setupBaseUpdateFixture(t, "on_advance", "false")
	newBase := f.advanceMain(t, "other3.txt", "advance")
	run := f.reload(t)
	stub := f.pipeline.checkProvider().(*stubCIProvider)
	stub.Status.BaseRefOid = newBase
	oldHead := strings.TrimSpace(runGitTest(t, f.wt.Path, "rev-parse", "HEAD"))
	stub.Status.HeadRefOid = oldHead
	remoteBefore := f.remoteHead(t)
	_, err := f.pipeline.ApplyBaseUpdate(ctx, run.ID, config.BaseUpdateKindDefaultBranch)
	if err == nil || !strings.Contains(err.Error(), "tests_failed") {
		t.Fatalf("erro = %v", err)
	}
	loaded := f.reload(t)
	if loaded.Status != "paused" || loaded.BaseUpdate == nil || loaded.BaseUpdate.Status != BaseUpdateStatusRejected || loaded.BaseUpdate.Reason != BaseUpdateReasonTestsFailed || loaded.BaseUpdate.NextCondition != BaseUpdateNextNewHeadOrBase {
		t.Fatalf("estado = %+v", loaded.BaseUpdate)
	}
	curHead := strings.TrimSpace(runGitTest(t, f.wt.Path, "rev-parse", "HEAD"))
	if curHead != oldHead {
		t.Fatalf("worktree não resetou: %s != %s", curHead, oldHead)
	}
	if got := f.remoteHead(t); got != remoteBefore {
		t.Fatalf("não podia ter push: remoto %q -> %q", remoteBefore, got)
	}
	if len(loaded.BaseUpdate.Attempted) != 1 || loaded.BaseUpdate.Attempted[0].Head != oldHead || loaded.BaseUpdate.Attempted[0].Base != newBase {
		t.Fatalf("attempted = %+v", loaded.BaseUpdate.Attempted)
	}
	// Segunda passagem mesmo par: rejected combination_attempted sem executar.
	stub.Status.HeadRefOid = curHead
	_, err = f.pipeline.ApplyBaseUpdate(ctx, loaded.ID, config.BaseUpdateKindDefaultBranch)
	if err == nil || !strings.Contains(err.Error(), "combination_attempted") {
		t.Fatalf("erro segunda = %v", err)
	}
	loaded = f.reload(t)
	if loaded.BaseUpdate.Reason != BaseUpdateReasonCombinationAttempt {
		t.Fatalf("reason = %s", loaded.BaseUpdate.Reason)
	}
	if got := f.remoteHead(t); got != remoteBefore {
		t.Fatalf("rejeição por combinação tentada não podia fazer push: remoto %q -> %q", remoteBefore, got)
	}
	events := readBaseUpdateEvents(t, f.cfg, loaded.ID)
	var rejected []map[string]any
	for _, ev := range events {
		if ev["name"] == "base.update.rejected" {
			rejected = append(rejected, ev)
		}
	}
	if len(rejected) < 2 {
		t.Fatalf("rejeições = %+v", rejected)
	}
	assertBaseUpdateRejectedEvent(t, rejected[0], oldHead, newBase, config.BaseUpdateKindDefaultBranch, config.BaseUpdatePolicyOnAdvance, BaseUpdateReasonTestsFailed, BaseUpdateNextNewHeadOrBase)
	assertBaseUpdateRejectedEvent(t, rejected[len(rejected)-1], oldHead, newBase, config.BaseUpdateKindDefaultBranch, config.BaseUpdatePolicyOnAdvance, BaseUpdateReasonCombinationAttempt, BaseUpdateNextNewHeadOrBase)
}

func TestBaseUpdateFailedCombinationReleasedByNewHeadOrBase(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	t.Run("novo head após tests_failed", func(t *testing.T) {
		f, stub, _ := setupBaseUpdateFixture(t, "on_advance", "false")
		newBase := f.advanceMain(t, "release-head-base.txt", "advance\n")
		run := f.reload(t)
		oldHead := strings.TrimSpace(runGitTest(t, f.wt.Path, "rev-parse", "HEAD"))
		stub.Status.BaseRefOid = newBase
		stub.Status.HeadRefOid = oldHead
		remoteBefore := f.remoteHead(t)
		_, err := f.pipeline.ApplyBaseUpdate(ctx, run.ID, config.BaseUpdateKindDefaultBranch)
		if err == nil || !strings.Contains(err.Error(), "tests_failed") {
			t.Fatalf("primeira falha = %v", err)
		}
		failed := f.reload(t)
		if failed.BaseUpdate == nil || failed.BaseUpdate.Reason != BaseUpdateReasonTestsFailed || len(failed.BaseUpdate.Attempted) != 1 {
			t.Fatalf("estado falha = %+v", failed.BaseUpdate)
		}
		if got := f.remoteHead(t); got != remoteBefore {
			t.Fatalf("falha não podia fazer push: %q -> %q", remoteBefore, got)
		}

		// Novo head (correção local) com a mesma base libera nova tentativa.
		writeBranchSyncFile(t, filepath.Join(f.wt.Path, "fix-head.txt"), "fix\n")
		commitAllTest(t, f.wt.Path, "fix after failed base update")
		newHead := strings.TrimSpace(runGitTest(t, f.wt.Path, "rev-parse", "HEAD"))
		if newHead == oldHead {
			t.Fatal("novo head deveria diferir do anterior")
		}
		stub.Status.HeadRefOid = newHead
		f.cfg.Codebase.TestCommands = []string{"true"}
		res, err := f.pipeline.ApplyBaseUpdate(ctx, failed.ID, config.BaseUpdateKindDefaultBranch)
		if err != nil || !res.Changed || res.Status != BaseUpdateStatusApplied || !res.Pushed {
			t.Fatalf("nova tentativa por novo head = %+v err=%v", res, err)
		}
		final := f.reload(t)
		if final.BaseCommit != newBase || final.BaseUpdate == nil || final.BaseUpdate.Status != BaseUpdateStatusApplied || len(final.BaseUpdate.Attempted) != 2 {
			t.Fatalf("estado final = %+v attempted=%+v", final.BaseUpdate, final.BaseUpdate)
		}
		if final.BaseUpdate.Attempted[0].Head != oldHead || final.BaseUpdate.Attempted[0].Base != newBase ||
			final.BaseUpdate.Attempted[1].Head != newHead || final.BaseUpdate.Attempted[1].Base != newBase {
			t.Fatalf("attempted = %+v", final.BaseUpdate.Attempted)
		}
		reasons := baseUpdateRejectedReasons(t, f.cfg, failed.ID)
		for _, reason := range reasons {
			if reason == BaseUpdateReasonCombinationAttempt {
				t.Fatalf("novo head não podia ser recusado como combinação tentada: %v", reasons)
			}
		}
		events := readBaseUpdateEvents(t, f.cfg, failed.ID)
		foundApplied := false
		for _, ev := range events {
			if ev["name"] == "base.update.applied" {
				foundApplied = true
				if ev["head"] != newHead || ev["base"] != newBase || ev["base_kind"] != config.BaseUpdateKindDefaultBranch || ev["policy"] != config.BaseUpdatePolicyOnAdvance || ev["pushed"] != true {
					t.Fatalf("evento applied = %+v", ev)
				}
			}
		}
		if !foundApplied {
			t.Fatalf("base.update.applied ausente após novo head: %+v", events)
		}
	})

	t.Run("nova base após tests_failed", func(t *testing.T) {
		f, stub, _ := setupBaseUpdateFixture(t, "on_advance", "false")
		newBase := f.advanceMain(t, "release-base1.txt", "advance1\n")
		run := f.reload(t)
		oldHead := strings.TrimSpace(runGitTest(t, f.wt.Path, "rev-parse", "HEAD"))
		stub.Status.BaseRefOid = newBase
		stub.Status.HeadRefOid = oldHead
		_, err := f.pipeline.ApplyBaseUpdate(ctx, run.ID, config.BaseUpdateKindDefaultBranch)
		if err == nil || !strings.Contains(err.Error(), "tests_failed") {
			t.Fatalf("primeira falha = %v", err)
		}
		failed := f.reload(t)
		if failed.BaseUpdate == nil || len(failed.BaseUpdate.Attempted) != 1 {
			t.Fatalf("estado falha = %+v", failed.BaseUpdate)
		}

		newBase2 := f.advanceMain(t, "release-base2.txt", "advance2\n")
		stub.Status.BaseRefOid = newBase2
		stub.Status.HeadRefOid = oldHead
		f.cfg.Codebase.TestCommands = []string{"true"}
		res, err := f.pipeline.ApplyBaseUpdate(ctx, failed.ID, config.BaseUpdateKindDefaultBranch)
		if err != nil || !res.Changed || res.Status != BaseUpdateStatusApplied || !res.Pushed {
			t.Fatalf("nova tentativa por nova base = %+v err=%v", res, err)
		}
		final := f.reload(t)
		if final.BaseCommit != newBase2 || final.BaseUpdate == nil || final.BaseUpdate.Status != BaseUpdateStatusApplied || len(final.BaseUpdate.Attempted) != 2 {
			t.Fatalf("estado final = %+v attempted=%+v", final.BaseUpdate, final.BaseUpdate)
		}
		if final.BaseUpdate.Attempted[1].Head != oldHead || final.BaseUpdate.Attempted[1].Base != newBase2 {
			t.Fatalf("attempted = %+v", final.BaseUpdate.Attempted)
		}
		reasons := baseUpdateRejectedReasons(t, f.cfg, failed.ID)
		for _, reason := range reasons {
			if reason == BaseUpdateReasonCombinationAttempt {
				t.Fatalf("nova base não podia ser recusada como combinação tentada: %v", reasons)
			}
		}
	})

	t.Run("novo head após conflict_unresolved", func(t *testing.T) {
		f := newBranchSyncFixture(t, func(repo string) {
			writeBranchSyncFile(t, filepath.Join(repo, "conflict.txt"), "base\n")
		})
		f.cfg.Codebase.TestCommands = []string{"false"}
		f.cfg.Delivery.ResolveConflicts = "off"
		f.cfg.Delivery.BaseUpdate.DefaultBranch = baseUpdatePolicyPtr("on_advance")
		writeBranchSyncFile(t, filepath.Join(f.wt.Path, "conflict.txt"), "feature\n")
		commitAllTest(t, f.wt.Path, "feature conflict")
		oldHead := strings.TrimSpace(runGitTest(t, f.wt.Path, "rev-parse", "HEAD"))
		stub := &stubCIProvider{Status: prStatus{
			State:          "OPEN",
			Mergeable:      "MERGEABLE",
			HeadRefOid:     oldHead,
			ReviewDecision: "APPROVED",
			StatusChecks:   []prCheck{{Name: "verify", Status: "COMPLETED", Conclusion: "SUCCESS", HeadSHA: oldHead}},
		}}
		f.pipeline.CheckProvider = stub
		f.run.Delivery.Status = DeliveryStatusManualReview
		if err := SaveRun(f.cfg, f.run); err != nil {
			t.Fatal(err)
		}
		newBase := f.advanceMain(t, "conflict.txt", "main\n")
		stub.Status.BaseRefOid = newBase
		remoteBefore := f.remoteHead(t)

		_, err := f.pipeline.ApplyBaseUpdate(ctx, f.run.ID, config.BaseUpdateKindDefaultBranch)
		if err == nil || !strings.Contains(err.Error(), "conflict_unresolved") {
			t.Fatalf("primeira falha = %v", err)
		}
		failed := f.reload(t)
		if failed.BaseUpdate == nil || failed.BaseUpdate.Reason != BaseUpdateReasonConflictUnresolved || len(failed.BaseUpdate.Attempted) != 1 {
			t.Fatalf("estado conflito = %+v", failed.BaseUpdate)
		}
		if got := f.remoteHead(t); got != remoteBefore {
			t.Fatalf("conflito não podia fazer push: %q -> %q", remoteBefore, got)
		}

		// Novo head resolve o conflito (mesmo conteúdo da base) e libera tentativa.
		writeBranchSyncFile(t, filepath.Join(f.wt.Path, "conflict.txt"), "main\n")
		commitAllTest(t, f.wt.Path, "resolve conflict")
		newHead := strings.TrimSpace(runGitTest(t, f.wt.Path, "rev-parse", "HEAD"))
		if newHead == oldHead {
			t.Fatal("novo head deveria diferir")
		}
		stub.Status.HeadRefOid = newHead
		f.cfg.Codebase.TestCommands = []string{"true"}
		res, err := f.pipeline.ApplyBaseUpdate(ctx, failed.ID, config.BaseUpdateKindDefaultBranch)
		if err != nil || !res.Changed || res.Status != BaseUpdateStatusApplied || !res.Pushed {
			t.Fatalf("nova tentativa após conflito = %+v err=%v", res, err)
		}
		final := f.reload(t)
		if final.BaseCommit != newBase || final.BaseUpdate == nil || final.BaseUpdate.Status != BaseUpdateStatusApplied || len(final.BaseUpdate.Attempted) != 2 {
			t.Fatalf("estado final conflito = %+v", final.BaseUpdate)
		}
		if got := f.remoteHead(t); got == "" || got == remoteBefore {
			t.Fatalf("novo head deveria ter sido enviado: %q", got)
		}
	})
}

func baseUpdateRejectedReasons(t *testing.T, cfg *config.Config, runID string) []string {
	t.Helper()
	var reasons []string
	for _, ev := range readBaseUpdateEvents(t, cfg, runID) {
		if ev["name"] == "base.update.rejected" {
			reasons = append(reasons, fmt.Sprint(ev["reason"]))
		}
	}
	return reasons
}

func TestBaseUpdateWorktreeBehindPR(t *testing.T) {
	t.Parallel()
	f, stub, _ := setupBaseUpdateFixture(t, "on_advance", "true")
	newBase := f.advanceMain(t, "other4.txt", "advance")
	// Cria commit externo no PR além do head local.
	externalDir := t.TempDir()
	work := filepath.Join(externalDir, "work")
	runGitTest(t, externalDir, "clone", f.cfg.Root, work)
	runGitTest(t, work, "config", "user.email", "test@example.com")
	runGitTest(t, work, "config", "user.name", "Test")
	runGitTest(t, work, "checkout", "-b", f.wt.Branch)
	writeBranchSyncFile(t, filepath.Join(work, "pr.txt"), "pr\n")
	commitAllTest(t, work, "pr commit")
	prHead := strings.TrimSpace(runGitTest(t, work, "rev-parse", "HEAD"))
	stub.Status.BaseRefOid = newBase
	stub.Status.HeadRefOid = prHead
	run := f.reload(t)
	changed, err := f.pipeline.evaluateBaseUpdate(context.Background(), run, stub.Status, nil, config.BaseUpdateKindDefaultBranch)
	if err != nil || changed {
		t.Fatalf("changed=%v err=%v", changed, err)
	}
	loaded := f.reload(t)
	if loaded.BaseUpdate == nil || loaded.BaseUpdate.Reason != BaseUpdateReasonWorktreeBehindPR || loaded.BaseUpdate.NextCondition != BaseUpdateNextWorktreeAligned {
		t.Fatalf("estado = %+v", loaded.BaseUpdate)
	}
	events := readBaseUpdateEvents(t, f.cfg, run.ID)
	if len(events) != 1 {
		t.Fatalf("eventos = %+v", events)
	}
	assertBaseUpdateDeferredEvent(t, events[0], prHead, newBase, config.BaseUpdateKindDefaultBranch, config.BaseUpdatePolicyOnAdvance, BaseUpdateReasonWorktreeBehindPR, BaseUpdateNextWorktreeAligned)
}

func TestBaseUpdateDeferredReasonsDoNotConsumeAttempted(t *testing.T) {
	ctx := context.Background()
	const requestID = config.BaseUpdateKindDefaultBranch
	t.Run("operation_active", func(t *testing.T) {
		f, stub, _ := setupBaseUpdateFixture(t, "on_advance", "true")
		newBase := f.advanceMain(t, "defer-op.txt", "advance\n")
		headBefore := strings.TrimSpace(runGitTest(t, f.wt.Path, "rev-parse", "HEAD"))
		stub.Status.BaseRefOid = newBase
		stub.Status.HeadRefOid = headBefore
		run := f.reload(t)
		run.Delivery.Status = "remediating"
		if err := SaveRun(f.cfg, run); err != nil {
			t.Fatal(err)
		}
		changed, err := f.pipeline.evaluateBaseUpdate(ctx, run, stub.Status, nil, config.BaseUpdateKindDefaultBranch)
		if err != nil || changed {
			t.Fatalf("changed=%v err=%v", changed, err)
		}
		loaded := f.reload(t)
		if loaded.BaseUpdate == nil || loaded.BaseUpdate.Reason != BaseUpdateReasonOperationActive ||
			loaded.BaseUpdate.NextCondition != BaseUpdateNextOperationIdle || len(loaded.BaseUpdate.Attempted) != 0 {
			t.Fatalf("estado = %+v", loaded.BaseUpdate)
		}
		if f.remoteHead(t) != "" {
			t.Fatalf("deferral não podia fazer push: %s", f.remoteHead(t))
		}
		events := readBaseUpdateEvents(t, f.cfg, loaded.ID)
		if len(events) != 1 {
			t.Fatalf("eventos = %+v", events)
		}
		assertBaseUpdateDeferredEvent(t, events[0], headBefore, newBase, config.BaseUpdateKindDefaultBranch, config.BaseUpdatePolicyOnAdvance, BaseUpdateReasonOperationActive, BaseUpdateNextOperationIdle)
		loaded.Delivery.Status = DeliveryStatusManualReview
		if err := SaveRun(f.cfg, loaded); err != nil {
			t.Fatal(err)
		}
		res, err := f.pipeline.ApplyBaseUpdate(ctx, loaded.ID, requestID)
		if err != nil || !res.Changed || res.Status != BaseUpdateStatusApplied {
			t.Fatalf("aplicação após liberar = %+v err=%v", res, err)
		}
		final := f.reload(t)
		if final.BaseUpdate.Status != BaseUpdateStatusApplied || final.BaseCommit != newBase ||
			len(final.BaseUpdate.Attempted) != 1 || final.BaseUpdate.Attempted[0].Base != newBase {
			t.Fatalf("estado final = %+v", final.BaseUpdate)
		}
	})
	t.Run("dirty_worktree", func(t *testing.T) {
		f, stub, _ := setupBaseUpdateFixture(t, "on_advance", "true")
		newBase := f.advanceMain(t, "defer-dirty.txt", "advance\n")
		headBefore := strings.TrimSpace(runGitTest(t, f.wt.Path, "rev-parse", "HEAD"))
		stub.Status.BaseRefOid = newBase
		stub.Status.HeadRefOid = headBefore
		dirty := filepath.Join(f.wt.Path, "dirty.txt")
		writeBranchSyncFile(t, dirty, "dirty\n")
		run := f.reload(t)
		changed, err := f.pipeline.evaluateBaseUpdate(ctx, run, stub.Status, nil, config.BaseUpdateKindDefaultBranch)
		if err != nil || changed {
			t.Fatalf("changed=%v err=%v", changed, err)
		}
		loaded := f.reload(t)
		if loaded.BaseUpdate == nil || loaded.BaseUpdate.Reason != BaseUpdateReasonDirtyWorktree ||
			loaded.BaseUpdate.NextCondition != BaseUpdateNextWorktreeAligned || len(loaded.BaseUpdate.Attempted) != 0 {
			t.Fatalf("estado = %+v", loaded.BaseUpdate)
		}
		if f.remoteHead(t) != "" {
			t.Fatal("worktree sujo não podia fazer push")
		}
		events := readBaseUpdateEvents(t, f.cfg, loaded.ID)
		if len(events) != 1 {
			t.Fatalf("eventos = %+v", events)
		}
		assertBaseUpdateDeferredEvent(t, events[0], headBefore, newBase, config.BaseUpdateKindDefaultBranch, config.BaseUpdatePolicyOnAdvance, BaseUpdateReasonDirtyWorktree, BaseUpdateNextWorktreeAligned)
		if err := os.Remove(dirty); err != nil {
			t.Fatal(err)
		}
		res, err := f.pipeline.ApplyBaseUpdate(ctx, loaded.ID, requestID)
		if err != nil || !res.Changed || res.Status != BaseUpdateStatusApplied {
			t.Fatalf("aplicação após limpar = %+v err=%v", res, err)
		}
	})
	t.Run("worktree_not_aligned", func(t *testing.T) {
		f, stub, _ := setupBaseUpdateFixture(t, "on_advance", "true")
		newBase := f.advanceMain(t, "defer-align.txt", "advance\n")
		oldHead := strings.TrimSpace(runGitTest(t, f.wt.Path, "rev-parse", "HEAD"))
		writeBranchSyncFile(t, filepath.Join(f.wt.Path, "ahead.txt"), "ahead\n")
		commitAllTest(t, f.wt.Path, "local ahead")
		localAhead := strings.TrimSpace(runGitTest(t, f.wt.Path, "rev-parse", "HEAD"))
		stub.Status.BaseRefOid = newBase
		stub.Status.HeadRefOid = oldHead
		run := f.reload(t)
		changed, err := f.pipeline.evaluateBaseUpdate(ctx, run, stub.Status, nil, config.BaseUpdateKindDefaultBranch)
		if err != nil || changed {
			t.Fatalf("changed=%v err=%v", changed, err)
		}
		loaded := f.reload(t)
		if loaded.BaseUpdate == nil || loaded.BaseUpdate.Reason != BaseUpdateReasonWorktreeNotAligned ||
			loaded.BaseUpdate.NextCondition != BaseUpdateNextWorktreeAligned || len(loaded.BaseUpdate.Attempted) != 0 {
			t.Fatalf("estado = %+v", loaded.BaseUpdate)
		}
		events := readBaseUpdateEvents(t, f.cfg, loaded.ID)
		if len(events) != 1 {
			t.Fatalf("eventos = %+v", events)
		}
		assertBaseUpdateDeferredEvent(t, events[0], oldHead, newBase, config.BaseUpdateKindDefaultBranch, config.BaseUpdatePolicyOnAdvance, BaseUpdateReasonWorktreeNotAligned, BaseUpdateNextWorktreeAligned)
		stub.Status.HeadRefOid = localAhead
		res, err := f.pipeline.ApplyBaseUpdate(ctx, loaded.ID, requestID)
		if err != nil || !res.Changed || res.Status != BaseUpdateStatusApplied {
			t.Fatalf("aplicação após alinhar = %+v err=%v", res, err)
		}
		headAfter := strings.TrimSpace(runGitTest(t, f.wt.Path, "rev-parse", "HEAD"))
		if headAfter == localAhead || headAfter == oldHead {
			t.Fatalf("head após atualização deveria ser novo merge: %s", headAfter)
		}
		if remote := f.remoteHead(t); remote == "" || remote != headAfter {
			t.Fatalf("push esperado após alinhar: remote=%q head=%q", remote, headAfter)
		}
		containedLocal, err := f.wt.IsAncestor(ctx, localAhead, headAfter)
		if err != nil || !containedLocal {
			t.Fatalf("novo head deveria conter localAhead %s: contained=%v err=%v", localAhead, containedLocal, err)
		}
		containedBase, err := f.wt.IsAncestor(ctx, newBase, headAfter)
		if err != nil || !containedBase {
			t.Fatalf("novo head deveria conter base %s: contained=%v err=%v", newBase, containedBase, err)
		}
	})
	t.Run("base_unverifiable", func(t *testing.T) {
		f, stub, _ := setupBaseUpdateFixture(t, "on_advance", "true")
		newBase := f.advanceMain(t, "defer-unver.txt", "advance\n")
		headBefore := strings.TrimSpace(runGitTest(t, f.wt.Path, "rev-parse", "HEAD"))
		stub.Status.BaseRefOid = newBase
		stub.Status.HeadRefOid = headBefore
		run := f.reload(t)
		run.CodebaseRemote = "missing"
		if err := SaveRun(f.cfg, run); err != nil {
			t.Fatal(err)
		}
		changed, err := f.pipeline.evaluateBaseUpdate(ctx, run, stub.Status, nil, config.BaseUpdateKindDefaultBranch)
		if err != nil || changed {
			t.Fatalf("changed=%v err=%v", changed, err)
		}
		loaded := f.reload(t)
		if loaded.BaseUpdate == nil || loaded.BaseUpdate.Reason != BaseUpdateReasonBaseUnverifiable ||
			loaded.BaseUpdate.NextCondition != BaseUpdateNextBaseVerifiable || len(loaded.BaseUpdate.Attempted) != 0 {
			t.Fatalf("estado = %+v", loaded.BaseUpdate)
		}
		events := readBaseUpdateEvents(t, f.cfg, loaded.ID)
		if len(events) != 1 {
			t.Fatalf("eventos = %+v", events)
		}
		assertBaseUpdateDeferredEvent(t, events[0], headBefore, newBase, config.BaseUpdateKindDefaultBranch, config.BaseUpdatePolicyOnAdvance, BaseUpdateReasonBaseUnverifiable, BaseUpdateNextBaseVerifiable)
		loaded.CodebaseRemote = "origin"
		if err := SaveRun(f.cfg, loaded); err != nil {
			t.Fatal(err)
		}
		res, err := f.pipeline.ApplyBaseUpdate(ctx, loaded.ID, requestID)
		if err != nil || !res.Changed || res.Status != BaseUpdateStatusApplied {
			t.Fatalf("aplicação após restaurar remote = %+v err=%v", res, err)
		}
	})
	t.Run("lock_busy", func(t *testing.T) {
		f, stub, _ := setupBaseUpdateFixture(t, "on_advance", "true")
		newBase := f.advanceMain(t, "defer-lock.txt", "advance\n")
		headBefore := strings.TrimSpace(runGitTest(t, f.wt.Path, "rev-parse", "HEAD"))
		stub.Status.BaseRefOid = newBase
		stub.Status.HeadRefOid = headBefore
		unlock, err := worktree.LockRepo(ctx, f.cfg.Root)
		if err != nil {
			t.Fatal(err)
		}
		oldWait := baseUpdateLockWait
		baseUpdateLockWait = 40 * time.Millisecond
		defer func() { baseUpdateLockWait = oldWait }()
		run := f.reload(t)
		changed, err := f.pipeline.evaluateBaseUpdate(ctx, run, stub.Status, nil, config.BaseUpdateKindDefaultBranch)
		if err != nil || changed {
			t.Fatalf("changed=%v err=%v", changed, err)
		}
		loaded := f.reload(t)
		if loaded.BaseUpdate == nil || loaded.BaseUpdate.Reason != BaseUpdateReasonLockBusy ||
			loaded.BaseUpdate.NextCondition != BaseUpdateNextLockFree || len(loaded.BaseUpdate.Attempted) != 0 {
			t.Fatalf("estado = %+v", loaded.BaseUpdate)
		}
		events := readBaseUpdateEvents(t, f.cfg, loaded.ID)
		if len(events) != 1 {
			t.Fatalf("eventos = %+v", events)
		}
		assertBaseUpdateDeferredEvent(t, events[0], headBefore, newBase, config.BaseUpdateKindDefaultBranch, config.BaseUpdatePolicyOnAdvance, BaseUpdateReasonLockBusy, BaseUpdateNextLockFree)
		unlock()
		res, err := f.pipeline.ApplyBaseUpdate(ctx, loaded.ID, requestID)
		if err != nil || !res.Changed || res.Status != BaseUpdateStatusApplied {
			t.Fatalf("aplicação após liberar lock = %+v err=%v", res, err)
		}
	})
}

func TestBaseUpdateConflictUnresolvedConsumesCombination(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newBranchSyncFixture(t, func(repo string) {
		writeBranchSyncFile(t, filepath.Join(repo, "conflict.txt"), "base\n")
	})
	f.cfg.Codebase.TestCommands = []string{"true"}
	f.cfg.Delivery.ResolveConflicts = "off"
	f.cfg.Delivery.BaseUpdate.DefaultBranch = baseUpdatePolicyPtr("on_advance")
	writeBranchSyncFile(t, filepath.Join(f.wt.Path, "conflict.txt"), "feature\n")
	commitAllTest(t, f.wt.Path, "feature conflict")
	oldHead := strings.TrimSpace(runGitTest(t, f.wt.Path, "rev-parse", "HEAD"))
	stub := &stubCIProvider{Status: prStatus{
		State:          "OPEN",
		Mergeable:      "MERGEABLE",
		HeadRefOid:     oldHead,
		ReviewDecision: "APPROVED",
		StatusChecks:   []prCheck{{Name: "verify", Status: "COMPLETED", Conclusion: "SUCCESS", HeadSHA: oldHead}},
	}}
	f.pipeline.CheckProvider = stub
	newBase := f.advanceMain(t, "conflict.txt", "main\n")
	stub.Status.BaseRefOid = newBase
	remoteBefore := f.remoteHead(t)

	_, err := f.pipeline.ApplyBaseUpdate(ctx, f.run.ID, config.BaseUpdateKindDefaultBranch)
	if err == nil || !strings.Contains(err.Error(), "conflict_unresolved") {
		t.Fatalf("erro = %v", err)
	}
	loaded := f.reload(t)
	if loaded.BaseUpdate == nil || loaded.BaseUpdate.Status != BaseUpdateStatusRejected ||
		loaded.BaseUpdate.Reason != BaseUpdateReasonConflictUnresolved ||
		loaded.BaseUpdate.NextCondition != BaseUpdateNextNewHeadOrBase || len(loaded.BaseUpdate.Attempted) != 1 {
		t.Fatalf("estado = %+v", loaded.BaseUpdate)
	}
	if head := strings.TrimSpace(runGitTest(t, f.wt.Path, "rev-parse", "HEAD")); head != oldHead {
		t.Fatalf("worktree não resetou: %s != %s", head, oldHead)
	}
	if f.remoteHead(t) != remoteBefore {
		t.Fatalf("conflito não podia fazer push: %s -> %s", remoteBefore, f.remoteHead(t))
	}
	// Mesma combinação não repete merge/testes/push.
	_, err = f.pipeline.ApplyBaseUpdate(ctx, loaded.ID, config.BaseUpdateKindDefaultBranch)
	if err == nil || !strings.Contains(err.Error(), "combination_attempted") {
		t.Fatalf("erro segunda = %v", err)
	}
	final := f.reload(t)
	if final.BaseUpdate.Reason != BaseUpdateReasonCombinationAttempt || len(final.BaseUpdate.Attempted) != 1 {
		t.Fatalf("estado final = %+v", final.BaseUpdate)
	}
	var rejected []map[string]any
	for _, ev := range readBaseUpdateEvents(t, f.cfg, loaded.ID) {
		if ev["name"] == "base.update.rejected" {
			rejected = append(rejected, ev)
		}
	}
	if len(rejected) != 2 {
		t.Fatalf("rejeições = %+v", rejected)
	}
	assertBaseUpdateRejectedEvent(t, rejected[0], oldHead, newBase, config.BaseUpdateKindDefaultBranch, config.BaseUpdatePolicyOnAdvance, BaseUpdateReasonConflictUnresolved, BaseUpdateNextNewHeadOrBase)
	assertBaseUpdateRejectedEvent(t, rejected[1], oldHead, newBase, config.BaseUpdateKindDefaultBranch, config.BaseUpdatePolicyOnAdvance, BaseUpdateReasonCombinationAttempt, BaseUpdateNextNewHeadOrBase)
}

func TestBaseUpdateApprovalDismissedBlocksNewBaseUntilNewApproval(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f, stub, _ := setupBaseUpdateFixture(t, "when_approved", "true")
	newBase := f.advanceMain(t, "approve1.txt", "advance1\n")
	run := f.reload(t)
	stub.Status.BaseRefOid = newBase
	stub.Status.ReviewDecision = "APPROVED"
	stub.StatusFn = func(context.Context, *RunState) (prStatus, error) {
		s := stub.Status
		s.ReviewDecision = "REVIEW_REQUIRED"
		s.HeadRefOid = strings.TrimSpace(runGitTest(t, f.wt.Path, "rev-parse", "HEAD"))
		return s, nil
	}
	changed, err := f.pipeline.evaluateBaseUpdate(ctx, run, stub.Status, nil, config.BaseUpdateKindDefaultBranch)
	if err != nil || !changed {
		t.Fatalf("primeira atualização changed=%v err=%v", changed, err)
	}
	loaded := f.reload(t)
	if loaded.BaseUpdate == nil || !loaded.BaseUpdate.ApprovalDismissed || loaded.BaseUpdate.Status != BaseUpdateStatusApplied {
		t.Fatalf("estado dismiss = %+v", loaded.BaseUpdate)
	}
	headAfterFirst := strings.TrimSpace(runGitTest(t, f.wt.Path, "rev-parse", "HEAD"))
	remoteAfterFirst := f.remoteHead(t)
	dismissedFound := false
	for _, ev := range readBaseUpdateEvents(t, f.cfg, run.ID) {
		if ev["name"] == "base.update.approval_dismissed" {
			dismissedFound = true
			assertBaseUpdateApprovalDismissedEvent(t, ev, headAfterFirst, newBase, config.BaseUpdateKindDefaultBranch, config.BaseUpdatePolicyWhenApproved, "REVIEW_REQUIRED")
		}
	}
	if !dismissedFound {
		t.Fatalf("base.update.approval_dismissed ausente: %+v", readBaseUpdateEvents(t, f.cfg, run.ID))
	}

	// Nova base avança, mas host continua sem aprovação: trava impede novo update.
	newBase2 := f.advanceMain(t, "approve2.txt", "advance2\n")
	stub.StatusFn = nil
	stub.Status.BaseRefOid = newBase2
	stub.Status.ReviewDecision = "REVIEW_REQUIRED"
	stub.Status.HeadRefOid = headAfterFirst
	run = f.reload(t)
	changed, err = f.pipeline.evaluateBaseUpdate(ctx, run, stub.Status, nil, config.BaseUpdateKindDefaultBranch)
	if err != nil || changed {
		t.Fatalf("com trava changed=%v err=%v", changed, err)
	}
	blocked := f.reload(t)
	if blocked.BaseUpdate == nil || blocked.BaseUpdate.Reason != BaseUpdateReasonApprovalDismissed ||
		blocked.BaseUpdate.NextCondition != BaseUpdateNextNewApproval || !blocked.BaseUpdate.ApprovalDismissed {
		t.Fatalf("estado bloqueado = %+v", blocked.BaseUpdate)
	}
	blockedEventFound := false
	for _, ev := range readBaseUpdateEvents(t, f.cfg, run.ID) {
		if ev["name"] == "base.update.deferred" && ev["reason"] == BaseUpdateReasonApprovalDismissed {
			blockedEventFound = true
			assertBaseUpdateDeferredEvent(t, ev, headAfterFirst, newBase2, config.BaseUpdateKindDefaultBranch, config.BaseUpdatePolicyWhenApproved, BaseUpdateReasonApprovalDismissed, BaseUpdateNextNewApproval)
		}
	}
	if !blockedEventFound {
		t.Fatalf("evento deferred approval_dismissed ausente: %+v", readBaseUpdateEvents(t, f.cfg, run.ID))
	}
	if head := strings.TrimSpace(runGitTest(t, f.wt.Path, "rev-parse", "HEAD")); head != headAfterFirst {
		t.Fatalf("com trava não podia atualizar: %s != %s", head, headAfterFirst)
	}
	if f.remoteHead(t) != remoteAfterFirst {
		t.Fatal("com trava não podia fazer push")
	}

	// Nova aprovação limpa a trava e atualiza a base nova.
	stub.Status.ReviewDecision = "APPROVED"
	stub.Status.BaseRefOid = newBase2
	stub.Status.HeadRefOid = headAfterFirst
	run = f.reload(t)
	changed, err = f.pipeline.evaluateBaseUpdate(ctx, run, stub.Status, nil, config.BaseUpdateKindDefaultBranch)
	if err != nil || !changed {
		t.Fatalf("com nova aprovação changed=%v err=%v", changed, err)
	}
	final := f.reload(t)
	if final.BaseUpdate == nil || final.BaseUpdate.ApprovalDismissed || final.BaseUpdate.Status != BaseUpdateStatusApplied {
		t.Fatalf("estado final = %+v", final.BaseUpdate)
	}
	if final.BaseCommit != newBase2 {
		t.Fatalf("BaseCommit = %s, esperado %s", final.BaseCommit, newBase2)
	}
	if f.remoteHead(t) == remoteAfterFirst {
		t.Fatal("nova aprovação deveria permitir novo push")
	}
}

func TestBaseUpdateFreshnessContainedAndConservativeFallback(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, tc := range []struct {
		name       string
		withUpdate bool
	}{
		{name: "sem base_update"},
		{name: "com base_update", withUpdate: true},
	} {
		t.Run("contencao/"+tc.name, func(t *testing.T) {
			f := newBranchSyncFixture(t, nil)
			f.cfg.Delivery.RequireCI = boolPtr(true)
			if tc.withUpdate {
				f.cfg.Delivery.BaseUpdate.DefaultBranch = baseUpdatePolicyPtr("on_advance")
			}
			newBase := f.advanceMain(t, "contained.txt", "base advance\n")
			runGitTest(t, f.wt.Path, "fetch", "origin")
			runGitTest(t, f.wt.Path, "merge", "--no-ff", "--no-edit", "origin/main")
			head := strings.TrimSpace(runGitTest(t, f.wt.Path, "rev-parse", "HEAD"))
			run := f.reload(t)
			if run.BaseCommit == newBase {
				t.Fatal("BaseCommit deveria permanecer antigo")
			}
			status := prStatus{
				State:        "OPEN",
				HeadRefOid:   head,
				BaseRefOid:   newBase,
				StatusChecks: []prCheck{{Name: "verify", Status: "COMPLETED", Conclusion: "SUCCESS", HeadSHA: head}},
			}
			provider := &githubCIProvider{p: f.pipeline}
			result, err := provider.Freshness(ctx, run, status)
			if err != nil {
				t.Fatal(err)
			}
			if result.State != FreshnessFresh || result.BaseAhead || result.HeadStale || result.BaseUnverifiable {
				t.Fatalf("freshness = %+v checks=%+v", result, result.Checks)
			}
			for _, check := range result.Checks {
				if check.State == FreshnessStale || check.Cause == "stale_base" {
					t.Fatalf("contenção não podia ser stale: %+v", check)
				}
			}
		})
	}

	t.Run("base nao contida continua stale", func(t *testing.T) {
		for _, withUpdate := range []bool{false, true} {
			f := newBranchSyncFixture(t, nil)
			f.cfg.Delivery.RequireCI = boolPtr(true)
			if withUpdate {
				f.cfg.Delivery.BaseUpdate.DefaultBranch = baseUpdatePolicyPtr("on_advance")
			}
			newBase := f.advanceMain(t, "not-contained.txt", "base advance\n")
			head := strings.TrimSpace(runGitTest(t, f.wt.Path, "rev-parse", "HEAD"))
			run := f.reload(t)
			status := prStatus{
				State:        "OPEN",
				HeadRefOid:   head,
				BaseRefOid:   newBase,
				StatusChecks: []prCheck{{Name: "verify", Status: "COMPLETED", Conclusion: "SUCCESS", HeadSHA: head}},
			}
			provider := &githubCIProvider{p: f.pipeline}
			result, err := provider.Freshness(ctx, run, status)
			if err != nil {
				t.Fatal(err)
			}
			if result.State != FreshnessStale || !result.BaseAhead || result.BaseUnverifiable {
				t.Fatalf("withUpdate=%v freshness = %+v", withUpdate, result)
			}
			found := false
			for _, check := range result.Checks {
				if check.State == FreshnessStale && check.Cause == "stale_base" {
					found = true
				}
			}
			if !found {
				t.Fatalf("withUpdate=%v checks = %+v", withUpdate, result.Checks)
			}
		}
	})

	t.Run("fallback conservador", func(t *testing.T) {
		root := t.TempDir()
		no := true
		p := newResumePipeline(t, root, nil)
		p.Cfg.Delivery.RequireCI = &no
		run := newResumeRun(root, filepath.Join(root, "missing-worktree"))
		run.BaseCommit = "b1"
		status := prStatus{
			State:        "OPEN",
			HeadRefOid:   "h",
			BaseRefOid:   "b2",
			StatusChecks: []prCheck{{Name: "verify", Status: "COMPLETED", Conclusion: "SUCCESS", HeadSHA: "h"}},
		}
		provider := &githubCIProvider{p: p}
		result, err := provider.Freshness(ctx, run, status)
		if err != nil {
			t.Fatal(err)
		}
		if result.State != FreshnessStale || !result.BaseAhead || !result.BaseUnverifiable {
			t.Fatalf("fallback = %+v", result)
		}
		state, reason := classifyCheck(status.StatusChecks[0], "h", "b2", "b1")
		if state != FreshnessStale || !strings.Contains(reason, "base avançou") {
			t.Fatalf("classifyCheck = %q %q", state, reason)
		}
	})
}

func TestResumePolicyRefreshWithBaseUpdateDoesNotRefreshBehindBase(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	status := prStatus{
		State:        "OPEN",
		HeadRefOid:   "h",
		BaseRefOid:   "b2",
		StatusChecks: []prCheck{{Name: "verify", TypeName: "CheckRun", Status: "COMPLETED", Conclusion: "SUCCESS", HeadSHA: "h"}},
	}
	t.Run("base atrasada nao dispara Refresh", func(t *testing.T) {
		stub := &stubCIProvider{}
		stub.FreshnessFn = func(context.Context, *RunState, prStatus) (FreshnessResult, error) {
			return FreshnessResult{
				State:       FreshnessStale,
				CurrentHead: "h",
				CurrentBase: "b2",
				BranchBase:  "b1",
				BaseAhead:   true,
				Cause:       "stale_base",
				Checks:      []CheckFreshness{{Name: "verify", State: FreshnessStale, HeadSHA: "h", Reason: "verify: base avançou", Cause: "stale_base"}},
			}, nil
		}
		p := newResumePipeline(t, t.TempDir(), stub)
		p.Cfg.Delivery.ResumePolicy = "refresh"
		p.Cfg.Delivery.BaseUpdate.DefaultBranch = baseUpdatePolicyPtr("when_approved")
		run := newResumeRun(t.TempDir(), t.TempDir())
		run.BaseCommit = "b1"
		changed, err := p.applyResumePolicy(ctx, run, status, nil)
		if err != nil || changed {
			t.Fatalf("changed=%v err=%v", changed, err)
		}
		if stub.RefreshCalls != 0 {
			t.Fatalf("RefreshCalls = %d, esperado 0 com base_update definido", stub.RefreshCalls)
		}
	})
	t.Run("legado sem base_update continua Refresh", func(t *testing.T) {
		stub := &stubCIProvider{}
		stub.FreshnessFn = func(context.Context, *RunState, prStatus) (FreshnessResult, error) {
			return FreshnessResult{
				State:       FreshnessStale,
				CurrentHead: "h",
				CurrentBase: "b2",
				BranchBase:  "b1",
				BaseAhead:   true,
				Cause:       "stale_base",
				Checks:      []CheckFreshness{{Name: "verify", State: FreshnessStale, HeadSHA: "h", Reason: "verify: base avançou", Cause: "stale_base"}},
			}, nil
		}
		p := newResumePipeline(t, t.TempDir(), stub)
		p.Cfg.Delivery.ResumePolicy = "refresh"
		run := newResumeRun(t.TempDir(), t.TempDir())
		run.BaseCommit = "b1"
		changed, err := p.applyResumePolicy(ctx, run, status, nil)
		if err != nil || !changed {
			t.Fatalf("legado changed=%v err=%v", changed, err)
		}
		if stub.RefreshCalls != 1 {
			t.Fatalf("RefreshCalls = %d, esperado 1 no legado", stub.RefreshCalls)
		}
	})
	t.Run("stale_head continua Refresh com base_update", func(t *testing.T) {
		stub := &stubCIProvider{}
		stub.FreshnessFn = func(context.Context, *RunState, prStatus) (FreshnessResult, error) {
			return FreshnessResult{
				State:       FreshnessStale,
				CurrentHead: "h",
				CurrentBase: "b",
				BranchBase:  "b",
				HeadStale:   true,
				Cause:       "stale_head",
				Checks:      []CheckFreshness{{Name: "verify", State: FreshnessStale, HeadSHA: "h1", Reason: "verify: resultado de outro head", Cause: "stale_head"}},
			}, nil
		}
		p := newResumePipeline(t, t.TempDir(), stub)
		p.Cfg.Delivery.ResumePolicy = "refresh"
		p.Cfg.Delivery.BaseUpdate.DefaultBranch = baseUpdatePolicyPtr("on_advance")
		run := newResumeRun(t.TempDir(), t.TempDir())
		run.BaseCommit = "b"
		changed, err := p.applyResumePolicy(ctx, run, status, nil)
		if err != nil || !changed {
			t.Fatalf("stale_head changed=%v err=%v", changed, err)
		}
		if stub.RefreshCalls != 1 {
			t.Fatalf("RefreshCalls = %d, esperado 1 para stale_head", stub.RefreshCalls)
		}
	})
	t.Run("rerun transitorio continua com base_update", func(t *testing.T) {
		stub := &stubCIProvider{}
		stub.FreshnessFn = func(context.Context, *RunState, prStatus) (FreshnessResult, error) {
			return FreshnessResult{
				State:       FreshnessTransient,
				CurrentHead: "h",
				Checks:      []CheckFreshness{{Name: "verify", State: FreshnessTransient, HeadSHA: "h", Reason: "verify: transitório"}},
			}, nil
		}
		p := newResumePipeline(t, t.TempDir(), stub)
		p.Cfg.Delivery.ResumePolicy = "rerun"
		p.Cfg.Delivery.BaseUpdate.DefaultBranch = baseUpdatePolicyPtr("on_advance")
		run := newResumeRun(t.TempDir(), t.TempDir())
		failed := prStatus{
			State:        "OPEN",
			HeadRefOid:   "h",
			StatusChecks: []prCheck{{Name: "verify", TypeName: "CheckRun", Status: "COMPLETED", Conclusion: "CANCELLED", HeadSHA: "h"}},
		}
		changed, err := p.applyResumePolicy(ctx, run, failed, nil)
		if err != nil || !changed {
			t.Fatalf("rerun changed=%v err=%v", changed, err)
		}
		if stub.RerunCalls != 1 {
			t.Fatalf("RerunCalls = %d, esperado 1", stub.RerunCalls)
		}
	})
}

type baseUpdateMultiFixture struct {
	cfg          *config.Config
	repo         string
	origin       string
	parentBranch string
	parentHead   string
}

func newBaseUpdateMultiFixture(t *testing.T, testCmd string) *baseUpdateMultiFixture {
	t.Helper()
	if strings.TrimSpace(testCmd) == "" {
		testCmd = "true"
	}
	base := t.TempDir()
	origin := filepath.Join(base, "origin.git")
	runGitTest(t, base, "init", "--bare", origin)
	repo := filepath.Join(base, "repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, repo, "init", "-b", "main")
	runGitTest(t, repo, "config", "user.email", "test@example.com")
	runGitTest(t, repo, "config", "user.name", "Test")
	writeBranchSyncFile(t, filepath.Join(repo, "README.md"), "# repo\n")
	runGitTest(t, repo, "add", "README.md")
	runGitTest(t, repo, "commit", "-m", "initial")
	runGitTest(t, repo, "remote", "add", "origin", origin)
	runGitTest(t, repo, "push", "-u", "origin", "main")
	runGitTest(t, repo, "remote", "set-head", "origin", "main")

	parentBranch := "aiw/parent"
	runGitTest(t, repo, "checkout", "-b", parentBranch)
	writeBranchSyncFile(t, filepath.Join(repo, "parent.txt"), "parent\n")
	runGitTest(t, repo, "add", "parent.txt")
	runGitTest(t, repo, "commit", "-m", "parent1")
	runGitTest(t, repo, "push", "-u", "origin", parentBranch)
	parentHead := strings.TrimSpace(runGitTest(t, repo, "rev-parse", "HEAD"))
	runGitTest(t, repo, "checkout", "main")

	cfg := &config.Config{
		Root:     repo,
		Defaults: config.Defaults{ClaimTTL: config.Duration(time.Hour)},
		Codebase: config.CodebaseConfig{Path: repo, Branch: "main", Remote: "origin", TestCommands: []string{testCmd}},
		Sources:  map[string]config.SourceConfig{"folder": {Driver: "folder"}},
		Delivery: config.DeliveryConfig{Merge: "manual", RequireCI: boolPtr(false), ExternalReview: "ignore", ResolveConflicts: "auto"},
	}
	return &baseUpdateMultiFixture{
		cfg:          cfg,
		repo:         repo,
		origin:       origin,
		parentBranch: parentBranch,
		parentHead:   parentHead,
	}
}

func (f *baseUpdateMultiFixture) newPipelineWithApprovedStub() *Pipeline {
	p := New(f.cfg)
	stub := &stubCIProvider{}
	stub.StatusFn = func(_ context.Context, run *RunState) (prStatus, error) {
		out, err := runGitTestErr(run.Worktree, "rev-parse", "HEAD")
		if err != nil {
			return prStatus{}, err
		}
		head := strings.TrimSpace(out)
		return prStatus{
			State:          "OPEN",
			Mergeable:      "MERGEABLE",
			HeadRefOid:     head,
			ReviewDecision: "APPROVED",
			StatusChecks:   []prCheck{{Name: "verify", TypeName: "CheckRun", Status: "COMPLETED", Conclusion: "SUCCESS", HeadSHA: head}},
		}, nil
	}
	p.CheckProvider = stub
	return p
}

func (f *baseUpdateMultiFixture) addRun(t *testing.T, id, baseBranch, baseRef string, stacked bool) *RunState {
	t.Helper()
	ctx := context.Background()
	wt, err := worktree.Create(ctx, f.repo, f.cfg.DataDir(), id, baseRef)
	if err != nil {
		t.Fatal(err)
	}
	writeBranchSyncFile(t, filepath.Join(wt.Path, "feature-"+id+".txt"), id+"\n")
	runGitTest(t, wt.Path, "add", "feature-"+id+".txt")
	runGitTest(t, wt.Path, "commit", "-m", "feature "+id)
	run := &RunState{
		ID:               id,
		Task:             sourceTaskForTest(id),
		Source:           "folder",
		Repo:             f.repo,
		Worktree:         wt.Path,
		Branch:           wt.Branch,
		BaseCommit:       wt.BaseCommit,
		BaseBranch:       baseBranch,
		CodebaseRemote:   "origin",
		CodebaseProvider: "github",
		Status:           "paused",
		Stage:            "deliver",
		PRURL:            "https://github.com/owner/repo/pull/" + id,
		Delivery: &DeliveryState{
			Provider: "github",
			Kind:     "pull_request",
			URL:      "https://github.com/owner/repo/pull/" + id,
			Branch:   wt.Branch,
			Status:   DeliveryStatusManualReview,
		},
		Stacked:   stacked,
		CreatedAt: time.Now().UTC(),
		UpdatedAt: time.Now().UTC(),
	}
	if stacked {
		run.StackParent = &StackParentState{TaskID: "parent-task", RunID: "run-parent"}
	}
	if err := SaveRun(f.cfg, run); err != nil {
		t.Fatal(err)
	}
	return run
}

func (f *baseUpdateMultiFixture) advanceBranch(t *testing.T, branch, file, content string) string {
	t.Helper()
	if branch != "main" {
		runGitTest(t, f.repo, "checkout", branch)
	}
	writeBranchSyncFile(t, filepath.Join(f.repo, file), content)
	runGitTest(t, f.repo, "add", file)
	runGitTest(t, f.repo, "commit", "-m", "advance "+branch)
	runGitTest(t, f.repo, "push", "origin", branch)
	head := strings.TrimSpace(runGitTest(t, f.repo, "rev-parse", "HEAD"))
	if branch != "main" {
		runGitTest(t, f.repo, "checkout", "main")
	}
	return head
}

func (f *baseUpdateMultiFixture) remoteBranchHead(t *testing.T, branch string) string {
	t.Helper()
	out := strings.TrimSpace(runGitTest(t, f.repo, "ls-remote", "origin", "refs/heads/"+branch))
	fields := strings.Fields(out)
	if len(fields) == 0 {
		return ""
	}
	return fields[0]
}

func TestBaseUpdateStackedAndDefaultPoliciesAreIndependent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newBaseUpdateMultiFixture(t, "true")
	normal := f.addRun(t, "run-main-policy", "main", "", false)
	child := f.addRun(t, "run-stacked-policy", f.parentBranch, f.parentHead, true)
	mainNew := f.advanceBranch(t, "main", "main-indep.txt", "main\n")
	parentNew := f.advanceBranch(t, f.parentBranch, "parent-indep.txt", "parent\n")

	f.cfg.Delivery.BaseUpdate.DefaultBranch = baseUpdatePolicyPtr("wait")
	f.cfg.Delivery.BaseUpdate.Stacked = baseUpdatePolicyPtr("on_advance")
	p := f.newPipelineWithApprovedStub()

	resNormal, err := p.ApplyBaseUpdate(ctx, normal.ID, config.BaseUpdateKindDefaultBranch)
	if err != nil || resNormal.Changed || resNormal.Status != BaseUpdateStatusDeferred {
		t.Fatalf("default_branch wait = %+v err=%v", resNormal, err)
	}
	loadedNormal, err := LoadRun(f.cfg, normal.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loadedNormal.BaseUpdate == nil || loadedNormal.BaseUpdate.Reason != BaseUpdateReasonWaitPolicy ||
		loadedNormal.BaseCommit == mainNew || loadedNormal.BaseUpdate.Attempted != nil {
		t.Fatalf("estado normal wait = %+v basecommit=%s", loadedNormal.BaseUpdate, loadedNormal.BaseCommit)
	}
	resChild, err := p.ApplyBaseUpdate(ctx, child.ID, config.BaseUpdateKindStacked)
	if err != nil || !resChild.Changed || resChild.Status != BaseUpdateStatusApplied || resChild.BaseKind != BaseUpdateKindStacked {
		t.Fatalf("stacked on_advance = %+v err=%v", resChild, err)
	}
	loadedChild, err := LoadRun(f.cfg, child.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loadedChild.BaseCommit != parentNew || loadedChild.BaseUpdate == nil || loadedChild.BaseUpdate.Status != BaseUpdateStatusApplied {
		t.Fatalf("estado filho = %+v basecommit=%s", loadedChild.BaseUpdate, loadedChild.BaseCommit)
	}
	if loadedChild.BaseCommit == mainNew {
		t.Fatal("filho não podia absorver base default_branch")
	}
	childHeadAfterFirst := strings.TrimSpace(runGitTest(t, loadedChild.Worktree, "rev-parse", "HEAD"))
	if head := f.remoteBranchHead(t, "aiw/run-stacked-policy"); head != childHeadAfterFirst {
		t.Fatalf("push do filho = %s, esperado %s", head, childHeadAfterFirst)
	}

	// Políticas distintas invertidas: principal atualiza, empilhado espera.
	f.cfg.Delivery.BaseUpdate.DefaultBranch = baseUpdatePolicyPtr("on_advance")
	f.cfg.Delivery.BaseUpdate.Stacked = baseUpdatePolicyPtr("wait")
	resNormal, err = p.ApplyBaseUpdate(ctx, normal.ID, config.BaseUpdateKindDefaultBranch)
	if err != nil || !resNormal.Changed || resNormal.Status != BaseUpdateStatusApplied {
		t.Fatalf("default_branch on_advance = %+v err=%v", resNormal, err)
	}
	loadedNormal, err = LoadRun(f.cfg, normal.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loadedNormal.BaseCommit != mainNew {
		t.Fatalf("normal BaseCommit = %s, esperado %s", loadedNormal.BaseCommit, mainNew)
	}
	parentNew2 := f.advanceBranch(t, f.parentBranch, "parent-indep2.txt", "parent2\n")
	resChild, err = p.ApplyBaseUpdate(ctx, child.ID, config.BaseUpdateKindStacked)
	if err != nil || resChild.Changed || resChild.Status != BaseUpdateStatusDeferred {
		t.Fatalf("stacked wait = %+v err=%v", resChild, err)
	}
	loadedChild, err = LoadRun(f.cfg, child.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loadedChild.BaseUpdate == nil || loadedChild.BaseUpdate.Reason != BaseUpdateReasonWaitPolicy || loadedChild.BaseUpdate.Base != parentNew2 {
		t.Fatalf("estado filho wait = %+v", loadedChild.BaseUpdate)
	}
	if head := f.remoteBranchHead(t, "aiw/run-stacked-policy"); head != childHeadAfterFirst {
		t.Fatalf("stacked wait não podia fazer push: %s != %s", head, childHeadAfterFirst)
	}
}

func TestBaseUpdateSerializesConcurrentRuns(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()
	marker := filepath.Join(dir, "tests-running")
	scriptPath := filepath.Join(dir, "slow-test.sh")
	body := fmt.Sprintf("#!/bin/sh\nif ! mkdir %q 2>/dev/null; then\n  echo overlap >> %q\nfi\nsleep 0.2\nrmdir %q 2>/dev/null || true\n", marker, marker+".overlap", marker)
	if err := os.WriteFile(scriptPath, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	f := newBaseUpdateMultiFixture(t, scriptPath)
	f.cfg.Delivery.BaseUpdate.DefaultBranch = baseUpdatePolicyPtr("when_approved")
	run1 := f.addRun(t, "run-serial-1", "main", "", false)
	run2 := f.addRun(t, "run-serial-2", "main", "", false)
	newMain := f.advanceBranch(t, "main", "serial-main.txt", "main\n")

	type outcome struct {
		res *BaseUpdateResult
		err error
	}
	results := make([]outcome, 2)
	var wg sync.WaitGroup
	for i, runID := range []string{run1.ID, run2.ID} {
		wg.Add(1)
		go func(idx int, id string) {
			defer wg.Done()
			p := f.newPipelineWithApprovedStub()
			res, err := p.ApplyBaseUpdate(ctx, id, config.BaseUpdateKindDefaultBranch)
			results[idx] = outcome{res: res, err: err}
		}(i, runID)
	}
	wg.Wait()
	for i, got := range results {
		if got.err != nil {
			t.Fatalf("run %d erro: %v", i+1, got.err)
		}
		if got.res == nil || !got.res.Changed || got.res.Status != BaseUpdateStatusApplied || !got.res.Pushed {
			t.Fatalf("run %d resultado = %+v", i+1, got.res)
		}
	}
	if data, err := os.ReadFile(marker + ".overlap"); err == nil && strings.TrimSpace(string(data)) != "" {
		t.Fatalf("testes/merge/push sobrepostos entre runs:\n%s", data)
	}
	for _, tc := range []struct {
		runID  string
		branch string
	}{
		{runID: run1.ID, branch: "aiw/run-serial-1"},
		{runID: run2.ID, branch: "aiw/run-serial-2"},
	} {
		loaded, err := LoadRun(f.cfg, tc.runID)
		if err != nil {
			t.Fatal(err)
		}
		if loaded.BaseCommit != newMain || loaded.BaseUpdate == nil || loaded.BaseUpdate.Status != BaseUpdateStatusApplied {
			t.Fatalf("run %s estado = %+v basecommit=%s", tc.runID, loaded.BaseUpdate, loaded.BaseCommit)
		}
		head := strings.TrimSpace(runGitTest(t, loaded.Worktree, "rev-parse", "HEAD"))
		if f.remoteBranchHead(t, tc.branch) != head {
			t.Fatalf("run %s push não refletiu: remote=%s local=%s", tc.runID, f.remoteBranchHead(t, tc.branch), head)
		}
		contains, err := runIsAncestorGit(f.repo, newMain, head)
		if err != nil || !contains {
			t.Fatalf("run %s head não contém base nova: contains=%v err=%v", tc.runID, contains, err)
		}
	}
}

func runIsAncestorGit(dir, ancestor, descendant string) (bool, error) {
	out, err := runGitTestErr(dir, "merge-base", "--is-ancestor", ancestor, descendant)
	if err != nil {
		if strings.TrimSpace(out) == "" {
			return false, err
		}
		return false, err
	}
	return true, nil
}

func TestBaseUpdateFetchesRemoteOnlyAdvanceWithStaleTrackingRef(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	t.Run("on_advance aplica base só no remoto", func(t *testing.T) {
		f, stub, _ := setupBaseUpdateFixture(t, "on_advance", "true")
		oldMain := strings.TrimSpace(runGitTest(t, f.cfg.Root, "rev-parse", "refs/remotes/origin/main"))
		newBase := advanceOriginBranchFile(t, f.origin, "main", "remote-only.txt", "remote base\n", "remote advance")
		if newBase == oldMain {
			t.Fatal("novo commit remoto deveria diferir do antigo")
		}
		if got := strings.TrimSpace(runGitTest(t, f.cfg.Root, "rev-parse", "refs/remotes/origin/main")); got != oldMain {
			t.Fatalf("ref de rastreamento deveria começar defasada: %q, esperado %q", got, oldMain)
		}
		stub.Status.BaseRefOid = newBase
		run := f.reload(t)
		res, err := f.pipeline.ApplyBaseUpdate(ctx, run.ID, config.BaseUpdateKindDefaultBranch)
		if err != nil || !res.Changed || res.Status != BaseUpdateStatusApplied || !res.Pushed {
			t.Fatalf("resultado = %+v err=%v", res, err)
		}
		loaded := f.reload(t)
		if loaded.BaseCommit != newBase || loaded.BaseUpdate == nil || loaded.BaseUpdate.Base != newBase ||
			loaded.BaseUpdate.Status != BaseUpdateStatusApplied {
			t.Fatalf("estado = %+v basecommit=%s", loaded.BaseUpdate, loaded.BaseCommit)
		}
		if got := strings.TrimSpace(runGitTest(t, f.cfg.Root, "rev-parse", "refs/remotes/origin/main")); got != newBase {
			t.Fatalf("ref de rastreamento não atualizou: %q != %q", got, newBase)
		}
		contains, err := f.wt.IsAncestor(ctx, newBase, strings.TrimSpace(runGitTest(t, f.wt.Path, "rev-parse", "HEAD")))
		if err != nil || !contains {
			t.Fatalf("branch não contém base remota: contains=%v err=%v", contains, err)
		}
		if data, err := os.ReadFile(filepath.Join(f.wt.Path, "remote-only.txt")); err != nil || string(data) != "remote base\n" {
			t.Fatalf("remote-only.txt = %q err=%v", data, err)
		}
		if head := f.remoteHead(t); head != strings.TrimSpace(runGitTest(t, f.wt.Path, "rev-parse", "HEAD")) {
			t.Fatalf("push não refletiu no remoto: %s", head)
		}
	})
	t.Run("wait classifica wait_policy em vez de base_unverifiable", func(t *testing.T) {
		f, stub, _ := setupBaseUpdateFixture(t, "wait", "true")
		oldMain := strings.TrimSpace(runGitTest(t, f.cfg.Root, "rev-parse", "refs/remotes/origin/main"))
		newBase := advanceOriginBranchFile(t, f.origin, "main", "remote-wait.txt", "remote wait\n", "remote advance wait")
		if got := strings.TrimSpace(runGitTest(t, f.cfg.Root, "rev-parse", "refs/remotes/origin/main")); got != oldMain {
			t.Fatalf("ref de rastreamento deveria começar defasada: %q", got)
		}
		stub.Status.BaseRefOid = newBase
		run := f.reload(t)
		headBefore := strings.TrimSpace(runGitTest(t, f.wt.Path, "rev-parse", "HEAD"))
		stub.Status.HeadRefOid = headBefore
		changed, err := f.pipeline.evaluateBaseUpdate(ctx, run, stub.Status, nil, config.BaseUpdateKindDefaultBranch)
		if err != nil || changed {
			t.Fatalf("changed=%v err=%v", changed, err)
		}
		loaded := f.reload(t)
		if loaded.BaseUpdate == nil || loaded.BaseUpdate.Reason != BaseUpdateReasonWaitPolicy ||
			loaded.BaseUpdate.NextCondition != BaseUpdateNextPolicyChange ||
			!loaded.BaseUpdate.Behind || loaded.BaseUpdate.Base != newBase || len(loaded.BaseUpdate.Attempted) != 0 {
			t.Fatalf("estado wait = %+v", loaded.BaseUpdate)
		}
		if loaded.BaseUpdate.Reason == BaseUpdateReasonBaseUnverifiable {
			t.Fatal("wait não podia registrar base_unverifiable para avanço só no remoto")
		}
		events := readBaseUpdateEvents(t, f.cfg, run.ID)
		if len(events) != 1 {
			t.Fatalf("eventos wait = %+v", events)
		}
		assertBaseUpdateDeferredEvent(t, events[0], headBefore, newBase, config.BaseUpdateKindDefaultBranch, config.BaseUpdatePolicyWait, BaseUpdateReasonWaitPolicy, BaseUpdateNextPolicyChange)
	})
}

func TestBaseUpdateLockCancelPropagates(t *testing.T) {
	f, stub, _ := setupBaseUpdateFixture(t, "on_advance", "true")
	newBase := f.advanceMain(t, "cancel-lock.txt", "advance\n")
	stub.Status.BaseRefOid = newBase
	ctx, cancel := context.WithCancel(context.Background())
	unlock, err := worktree.LockRepo(context.Background(), f.cfg.Root)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	oldWait := baseUpdateLockWait
	baseUpdateLockWait = time.Second
	defer func() { baseUpdateLockWait = oldWait }()
	run := f.reload(t)
	go func() {
		time.Sleep(30 * time.Millisecond)
		cancel()
	}()
	_, err = f.pipeline.evaluateBaseUpdate(ctx, run, stub.Status, nil, config.BaseUpdateKindDefaultBranch)
	if err != context.Canceled {
		t.Fatalf("erro = %v, esperado context.Canceled", err)
	}
	if loaded := f.reload(t); loaded.BaseUpdate != nil {
		t.Fatalf("cancelamento não podia persistir estado: %+v", loaded.BaseUpdate)
	}
}
