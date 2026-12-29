package pipeline

import (
	"context"
	"encoding/json"
	"errors"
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

func setupBaseUpdatePRFixture(t *testing.T, policy, testCmd string) (*branchSyncFixture, *stubCIProvider, *RunState) {
	t.Helper()
	f, stub, _ := setupBaseUpdateFixture(t, policy, testCmd)
	run := f.reload(t)
	run.PRURL = "https://example.test/pr/1"
	run.DeliveryMode = DeliveryModePR
	if run.Delivery != nil {
		run.Delivery.URL = run.PRURL
	}
	if strings.TrimSpace(run.Source) == "" {
		run.Source = "folder"
	}
	if err := SaveRun(f.cfg, run); err != nil {
		t.Fatal(err)
	}
	return f, stub, run
}

func dynamicApprovedStatusFn(t *testing.T, worktreePath, base, reviewDecision string) func(context.Context, *RunState) (prStatus, error) {
	t.Helper()
	return func(context.Context, *RunState) (prStatus, error) {
		head := strings.TrimSpace(runGitTest(t, worktreePath, "rev-parse", "HEAD"))
		return prStatus{
			State:          "OPEN",
			Mergeable:      "MERGEABLE",
			HeadRefOid:     head,
			BaseRefOid:     base,
			ReviewDecision: reviewDecision,
			StatusChecks:   []prCheck{{Name: "verify", TypeName: "CheckRun", Status: "COMPLETED", Conclusion: "SUCCESS", HeadSHA: head}},
		}, nil
	}
}

func writeRunningMergeOperation(t *testing.T, cfg *config.Config, runID string) {
	t.Helper()
	dir := filepath.Join(cfg.DataDir(), "control", "operations")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(map[string]any{
		"id":           "op-merge-running",
		"action":       "merge",
		"run_id":       runID,
		"status":       "running",
		"requested_at": time.Now().UTC(),
		"started_at":   time.Now().UTC(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "op-merge-running.json"), payload, 0o644); err != nil {
		t.Fatal(err)
	}
	leaseDir := filepath.Join(cfg.DataDir(), "control", "locks", "runs")
	if err := os.MkdirAll(leaseDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(leaseDir, runID+".lock"), []byte("running"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestBaseUpdatePrReviewPassIntegration(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	t.Run("on_advance aplica no resume da passagem", func(t *testing.T) {
		f, stub, _ := setupBaseUpdatePRFixture(t, "on_advance", "true")
		newBase := f.advanceMain(t, "prpass-apply.txt", "advance\n")
		run := f.reload(t)
		oldHead := strings.TrimSpace(runGitTest(t, f.wt.Path, "rev-parse", "HEAD"))
		remoteBefore := f.remoteHead(t)
		stub.Status = prStatus{
			State:          "OPEN",
			Mergeable:      "MERGEABLE",
			HeadRefOid:     oldHead,
			BaseRefOid:     newBase,
			ReviewDecision: "APPROVED",
			StatusChecks:   []prCheck{{Name: "verify", Status: "COMPLETED", Conclusion: "SUCCESS", HeadSHA: oldHead}},
		}
		out, err := f.pipeline.prReviewPass(ctx, run, nil, 0, true, passPeriodic)
		if err != nil {
			t.Fatalf("prReviewPass: %v", err)
		}
		if !out.Changed || out.Result != DeliveryPollChanged || strings.TrimSpace(out.Reason) == "" {
			t.Fatalf("outcome = %+v", out)
		}
		loaded := f.reload(t)
		if loaded.BaseCommit != newBase || loaded.BaseUpdate == nil || loaded.BaseUpdate.Status != BaseUpdateStatusApplied || loaded.BaseUpdate.Behind {
			t.Fatalf("estado = %+v basecommit=%s", loaded.BaseUpdate, loaded.BaseCommit)
		}
		newHead := strings.TrimSpace(runGitTest(t, f.wt.Path, "rev-parse", "HEAD"))
		if newHead == oldHead {
			t.Fatal("head deveria mudar")
		}
		if got := f.remoteHead(t); got == remoteBefore || got != newHead {
			t.Fatalf("push não refletiu no remoto: before=%q after=%q head=%q", remoteBefore, got, newHead)
		}
		contains, err := f.wt.IsAncestor(ctx, newBase, newHead)
		if err != nil || !contains {
			t.Fatalf("branch não contém base: contains=%v err=%v", contains, err)
		}
	})

	t.Run("when_approved sem aprovação adia sem executar", func(t *testing.T) {
		f, stub, _ := setupBaseUpdatePRFixture(t, "when_approved", "true")
		newBase := f.advanceMain(t, "prpass-defer.txt", "advance\n")
		run := f.reload(t)
		oldHead := strings.TrimSpace(runGitTest(t, f.wt.Path, "rev-parse", "HEAD"))
		remoteBefore := f.remoteHead(t)
		stub.Status = prStatus{
			State:          "OPEN",
			Mergeable:      "MERGEABLE",
			HeadRefOid:     oldHead,
			BaseRefOid:     newBase,
			ReviewDecision: "REVIEW_REQUIRED",
			StatusChecks:   []prCheck{{Name: "verify", Status: "COMPLETED", Conclusion: "SUCCESS", HeadSHA: oldHead}},
		}
		out, err := f.pipeline.prReviewPass(ctx, run, nil, 0, true, passPeriodic)
		if err != nil {
			t.Fatalf("prReviewPass: %v", err)
		}
		if out.Changed {
			t.Fatalf("não podia aplicar: %+v", out)
		}
		loaded := f.reload(t)
		if loaded.BaseUpdate == nil || loaded.BaseUpdate.Status != BaseUpdateStatusDeferred ||
			loaded.BaseUpdate.Reason != BaseUpdateReasonApprovalRequired ||
			loaded.BaseUpdate.NextCondition != BaseUpdateNextApproval || len(loaded.BaseUpdate.Attempted) != 0 {
			t.Fatalf("estado = %+v", loaded.BaseUpdate)
		}
		if head := strings.TrimSpace(runGitTest(t, f.wt.Path, "rev-parse", "HEAD")); head != oldHead {
			t.Fatalf("head mudou no adiamento: %s != %s", head, oldHead)
		}
		if got := f.remoteHead(t); got != remoteBefore {
			t.Fatalf("adiamento não podia fazer push: %q -> %q", remoteBefore, got)
		}
	})

	t.Run("tests_failed pausa com ErrDeliveryPending", func(t *testing.T) {
		f, stub, _ := setupBaseUpdatePRFixture(t, "on_advance", "false")
		newBase := f.advanceMain(t, "prpass-fail.txt", "advance\n")
		run := f.reload(t)
		oldHead := strings.TrimSpace(runGitTest(t, f.wt.Path, "rev-parse", "HEAD"))
		remoteBefore := f.remoteHead(t)
		stub.Status = prStatus{
			State:          "OPEN",
			Mergeable:      "MERGEABLE",
			HeadRefOid:     oldHead,
			BaseRefOid:     newBase,
			ReviewDecision: "APPROVED",
			StatusChecks:   []prCheck{{Name: "verify", Status: "COMPLETED", Conclusion: "SUCCESS", HeadSHA: oldHead}},
		}
		_, err := f.pipeline.prReviewPass(ctx, run, nil, 0, true, passPeriodic)
		if !errors.Is(err, ErrDeliveryPending) {
			t.Fatalf("err = %v; esperado ErrDeliveryPending", err)
		}
		loaded := f.reload(t)
		if loaded.Status != "paused" || loaded.BaseUpdate == nil ||
			loaded.BaseUpdate.Status != BaseUpdateStatusRejected ||
			loaded.BaseUpdate.Reason != BaseUpdateReasonTestsFailed ||
			loaded.BaseUpdate.NextCondition != BaseUpdateNextNewHeadOrBase ||
			len(loaded.BaseUpdate.Attempted) != 1 ||
			loaded.BaseUpdate.Attempted[0].Head != oldHead ||
			loaded.BaseUpdate.Attempted[0].Base != newBase {
			t.Fatalf("estado = %+v", loaded.BaseUpdate)
		}
		if head := strings.TrimSpace(runGitTest(t, f.wt.Path, "rev-parse", "HEAD")); head != oldHead {
			t.Fatalf("worktree deveria resetar: %s != %s", head, oldHead)
		}
		if got := f.remoteHead(t); got != remoteBefore {
			t.Fatalf("falha não podia fazer push: %q -> %q", remoteBefore, got)
		}
		if loaded.CIFix == nil || loaded.CIFix.LastError == "" || loaded.CIFix.BlockersPath == "" {
			t.Fatalf("motivo não persistido: %+v", loaded.CIFix)
		}
	})
}

func TestBaseUpdatePollDeliveryIntegration(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	t.Run("manual on_advance aplica no periódico", func(t *testing.T) {
		f, stub, run := setupBaseUpdatePRFixture(t, "on_advance", "true")
		newBase := f.advanceMain(t, "poll-apply.txt", "advance\n")
		headBefore := strings.TrimSpace(runGitTest(t, f.wt.Path, "rev-parse", "HEAD"))
		remoteBefore := f.remoteHead(t)
		stub.Status = prStatus{
			State:          "OPEN",
			Mergeable:      "MERGEABLE",
			HeadRefOid:     headBefore,
			BaseRefOid:     newBase,
			ReviewDecision: "APPROVED",
			StatusChecks:   []prCheck{{Name: "verify", Status: "COMPLETED", Conclusion: "SUCCESS", HeadSHA: headBefore}},
		}
		result, err := f.pipeline.PollDelivery(ctx, run.ID)
		if err != nil {
			t.Fatalf("PollDelivery: %v", err)
		}
		if result.Result != DeliveryPollChanged {
			t.Fatalf("resultado = %+v", result)
		}
		loaded := f.reload(t)
		if loaded.BaseCommit != newBase || loaded.BaseUpdate == nil || loaded.BaseUpdate.Status != BaseUpdateStatusApplied || loaded.BaseUpdate.Behind {
			t.Fatalf("estado = %+v basecommit=%s", loaded.BaseUpdate, loaded.BaseCommit)
		}
		newHead := strings.TrimSpace(runGitTest(t, f.wt.Path, "rev-parse", "HEAD"))
		if newHead == headBefore {
			t.Fatal("head deveria mudar")
		}
		if got := f.remoteHead(t); got == remoteBefore || got != newHead {
			t.Fatalf("push no periódico não refletiu: before=%q after=%q head=%q", remoteBefore, got, newHead)
		}
	})

	t.Run("delegated on_advance aplica no periódico", func(t *testing.T) {
		f, stub, _ := setupBaseUpdatePRFixture(t, "on_advance", "true")
		f.cfg.Delivery.Merge = MergeModeDelegated
		run := f.reload(t)
		run.Delivery.Status = DeliveryStatusAwaitingReview
		if err := SaveRun(f.cfg, run); err != nil {
			t.Fatal(err)
		}
		newBase := f.advanceMain(t, "poll-delegated-apply.txt", "advance\n")
		headBefore := strings.TrimSpace(runGitTest(t, f.wt.Path, "rev-parse", "HEAD"))
		remoteBefore := f.remoteHead(t)
		stub.Status = prStatus{
			State:          "OPEN",
			Mergeable:      "MERGEABLE",
			HeadRefOid:     headBefore,
			BaseRefOid:     newBase,
			ReviewDecision: "APPROVED",
			StatusChecks:   []prCheck{{Name: "verify", Status: "COMPLETED", Conclusion: "SUCCESS", HeadSHA: headBefore}},
		}
		result, err := f.pipeline.PollDelivery(ctx, run.ID)
		if err != nil {
			t.Fatalf("PollDelivery: %v", err)
		}
		if result.Result != DeliveryPollChanged {
			t.Fatalf("resultado = %+v", result)
		}
		loaded := f.reload(t)
		if loaded.BaseCommit != newBase || loaded.BaseUpdate == nil || loaded.BaseUpdate.Status != BaseUpdateStatusApplied {
			t.Fatalf("estado = %+v basecommit=%s", loaded.BaseUpdate, loaded.BaseCommit)
		}
		newHead := strings.TrimSpace(runGitTest(t, f.wt.Path, "rev-parse", "HEAD"))
		if newHead == headBefore {
			t.Fatal("head deveria mudar")
		}
		if got := f.remoteHead(t); got == remoteBefore || got != newHead {
			t.Fatalf("push delegated não refletiu: before=%q after=%q head=%q", remoteBefore, got, newHead)
		}
	})

	t.Run("manual when_approved adia no periódico", func(t *testing.T) {
		f, stub, run := setupBaseUpdatePRFixture(t, "when_approved", "true")
		newBase := f.advanceMain(t, "poll-defer.txt", "advance\n")
		headBefore := strings.TrimSpace(runGitTest(t, f.wt.Path, "rev-parse", "HEAD"))
		remoteBefore := f.remoteHead(t)
		stub.Status = prStatus{
			State:          "OPEN",
			Mergeable:      "MERGEABLE",
			HeadRefOid:     headBefore,
			BaseRefOid:     newBase,
			ReviewDecision: "REVIEW_REQUIRED",
			StatusChecks:   []prCheck{{Name: "verify", Status: "COMPLETED", Conclusion: "SUCCESS", HeadSHA: headBefore}},
		}
		result, err := f.pipeline.PollDelivery(ctx, run.ID)
		if err != nil {
			t.Fatalf("PollDelivery: %v", err)
		}
		if result.Result != DeliveryPollWaitingApproval {
			t.Fatalf("resultado = %+v", result)
		}
		loaded := f.reload(t)
		if loaded.BaseUpdate == nil || loaded.BaseUpdate.Status != BaseUpdateStatusDeferred ||
			loaded.BaseUpdate.Reason != BaseUpdateReasonApprovalRequired ||
			loaded.BaseUpdate.NextCondition != BaseUpdateNextApproval || len(loaded.BaseUpdate.Attempted) != 0 {
			t.Fatalf("estado = %+v", loaded.BaseUpdate)
		}
		if head := strings.TrimSpace(runGitTest(t, f.wt.Path, "rev-parse", "HEAD")); head != headBefore {
			t.Fatalf("head mudou no adiamento: %s != %s", head, headBefore)
		}
		if got := f.remoteHead(t); got != remoteBefore {
			t.Fatalf("adiamento não podia fazer push: %q -> %q", remoteBefore, got)
		}
	})

	t.Run("manual tests_failed pausa no periódico", func(t *testing.T) {
		f, stub, run := setupBaseUpdatePRFixture(t, "on_advance", "false")
		newBase := f.advanceMain(t, "poll-fail.txt", "advance\n")
		headBefore := strings.TrimSpace(runGitTest(t, f.wt.Path, "rev-parse", "HEAD"))
		remoteBefore := f.remoteHead(t)
		stub.Status = prStatus{
			State:          "OPEN",
			Mergeable:      "MERGEABLE",
			HeadRefOid:     headBefore,
			BaseRefOid:     newBase,
			ReviewDecision: "APPROVED",
			StatusChecks:   []prCheck{{Name: "verify", Status: "COMPLETED", Conclusion: "SUCCESS", HeadSHA: headBefore}},
		}
		result, err := f.pipeline.PollDelivery(ctx, run.ID)
		if err != nil {
			t.Fatalf("PollDelivery: %v", err)
		}
		if result.Result != DeliveryPollChecksFailed {
			t.Fatalf("resultado = %+v", result)
		}
		loaded := f.reload(t)
		if loaded.Status != "paused" || loaded.BaseUpdate == nil ||
			loaded.BaseUpdate.Status != BaseUpdateStatusRejected ||
			loaded.BaseUpdate.Reason != BaseUpdateReasonTestsFailed ||
			len(loaded.BaseUpdate.Attempted) != 1 {
			t.Fatalf("estado = %+v status=%s", loaded.BaseUpdate, loaded.Status)
		}
		if head := strings.TrimSpace(runGitTest(t, f.wt.Path, "rev-parse", "HEAD")); head != headBefore {
			t.Fatalf("worktree deveria resetar: %s != %s", head, headBefore)
		}
		if got := f.remoteHead(t); got != remoteBefore {
			t.Fatalf("falha não podia fazer push: %q -> %q", remoteBefore, got)
		}
	})
}

func TestBaseUpdateAwaitAndMergePRIntegration(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	t.Run("on_advance atualiza e envia antes de concluir o merge", func(t *testing.T) {
		f, stub, run := setupBaseUpdatePRFixture(t, "on_advance", "true")
		f.cfg.Delivery.Merge = "auto"
		newBase := f.advanceMain(t, "await-apply.txt", "advance\n")
		oldHead := strings.TrimSpace(runGitTest(t, f.wt.Path, "rev-parse", "HEAD"))
		stub.StatusFn = dynamicApprovedStatusFn(t, f.wt.Path, newBase, "APPROVED")
		var mergeHeads []string
		var mergeRemotes []string
		f.pipeline.mergePRFn = func(context.Context, string, []string) (string, string, error) {
			mergeHeads = append(mergeHeads, strings.TrimSpace(runGitTest(t, f.wt.Path, "rev-parse", "HEAD")))
			mergeRemotes = append(mergeRemotes, f.remoteHead(t))
			return "", "", nil
		}
		if err := f.pipeline.awaitAndMergePR(ctx, run, nil, 0, true); err != nil {
			t.Fatalf("awaitAndMergePR: %v", err)
		}
		if len(mergeHeads) != 1 {
			t.Fatalf("merge chamado %d vezes", len(mergeHeads))
		}
		if mergeHeads[0] == oldHead || mergeRemotes[0] != mergeHeads[0] {
			t.Fatalf("merge ocorreu antes da atualização/push: headNoMerge=%q remoto=%q old=%q", mergeHeads[0], mergeRemotes[0], oldHead)
		}
		contains, err := f.wt.IsAncestor(ctx, newBase, mergeHeads[0])
		if err != nil || !contains {
			t.Fatalf("head no merge deveria conter base: contained=%v err=%v", contains, err)
		}
		loaded := f.reload(t)
		if loaded.BaseCommit != newBase || loaded.BaseUpdate == nil || loaded.BaseUpdate.Status != BaseUpdateStatusApplied || !loaded.PRMerged {
			t.Fatalf("estado = %+v prmerged=%v", loaded.BaseUpdate, loaded.PRMerged)
		}
	})

	t.Run("when_approved sem aprovação adia e não faz merge", func(t *testing.T) {
		f, stub, run := setupBaseUpdatePRFixture(t, "when_approved", "true")
		f.cfg.Delivery.Merge = "auto"
		f.cfg.Delivery.ExternalReview = "require"
		f.cfg.Delivery.CITimeout = config.Duration(60 * time.Millisecond)
		f.cfg.Delivery.CIPollInterval = config.Duration(time.Millisecond)
		f.pipeline.reviewerFn = func(*RunState) (source.PullRequestReviewer, error) { return nil, nil }
		newBase := f.advanceMain(t, "await-defer.txt", "advance\n")
		oldHead := strings.TrimSpace(runGitTest(t, f.wt.Path, "rev-parse", "HEAD"))
		remoteBefore := f.remoteHead(t)
		stub.Status = prStatus{
			State:          "OPEN",
			Mergeable:      "MERGEABLE",
			HeadRefOid:     oldHead,
			BaseRefOid:     newBase,
			ReviewDecision: "REVIEW_REQUIRED",
			StatusChecks:   []prCheck{{Name: "verify", Status: "COMPLETED", Conclusion: "SUCCESS", HeadSHA: oldHead}},
		}
		merges := 0
		f.pipeline.mergePRFn = func(context.Context, string, []string) (string, string, error) {
			merges++
			return "", "", nil
		}
		err := f.pipeline.awaitAndMergePR(ctx, run, nil, 0, true)
		if !errors.Is(err, ErrDeliveryPending) {
			t.Fatalf("err = %v; esperado ErrDeliveryPending", err)
		}
		if merges != 0 {
			t.Fatalf("merge não podia ocorrer: %d", merges)
		}
		loaded := f.reload(t)
		if loaded.BaseUpdate == nil || loaded.BaseUpdate.Status != BaseUpdateStatusDeferred ||
			loaded.BaseUpdate.Reason != BaseUpdateReasonApprovalRequired ||
			loaded.BaseUpdate.NextCondition != BaseUpdateNextApproval || len(loaded.BaseUpdate.Attempted) != 0 {
			t.Fatalf("estado = %+v", loaded.BaseUpdate)
		}
		if merged := f.reload(t); merged.PRMerged {
			t.Fatal("run não podia estar mergeada")
		}
		if head := strings.TrimSpace(runGitTest(t, f.wt.Path, "rev-parse", "HEAD")); head != oldHead {
			t.Fatalf("head mudou: %s != %s", head, oldHead)
		}
		if got := f.remoteHead(t); got != remoteBefore {
			t.Fatalf("adiamento não podia fazer push: %q -> %q", remoteBefore, got)
		}
	})

	t.Run("tests_failed pausa com ErrDeliveryPending sem merge", func(t *testing.T) {
		f, stub, run := setupBaseUpdatePRFixture(t, "on_advance", "false")
		f.cfg.Delivery.Merge = "auto"
		newBase := f.advanceMain(t, "await-fail.txt", "advance\n")
		oldHead := strings.TrimSpace(runGitTest(t, f.wt.Path, "rev-parse", "HEAD"))
		remoteBefore := f.remoteHead(t)
		stub.Status = prStatus{
			State:          "OPEN",
			Mergeable:      "MERGEABLE",
			HeadRefOid:     oldHead,
			BaseRefOid:     newBase,
			ReviewDecision: "APPROVED",
			StatusChecks:   []prCheck{{Name: "verify", Status: "COMPLETED", Conclusion: "SUCCESS", HeadSHA: oldHead}},
		}
		merges := 0
		f.pipeline.mergePRFn = func(context.Context, string, []string) (string, string, error) {
			merges++
			return "", "", nil
		}
		err := f.pipeline.awaitAndMergePR(ctx, run, nil, 0, true)
		if !errors.Is(err, ErrDeliveryPending) {
			t.Fatalf("err = %v; esperado ErrDeliveryPending", err)
		}
		if merges != 0 {
			t.Fatalf("falha não podia chamar merge: %d", merges)
		}
		loaded := f.reload(t)
		if loaded.Status != "paused" || loaded.BaseUpdate == nil ||
			loaded.BaseUpdate.Status != BaseUpdateStatusRejected ||
			loaded.BaseUpdate.Reason != BaseUpdateReasonTestsFailed ||
			loaded.BaseUpdate.NextCondition != BaseUpdateNextNewHeadOrBase ||
			len(loaded.BaseUpdate.Attempted) != 1 {
			t.Fatalf("estado = %+v status=%s", loaded.BaseUpdate, loaded.Status)
		}
		if head := strings.TrimSpace(runGitTest(t, f.wt.Path, "rev-parse", "HEAD")); head != oldHead {
			t.Fatalf("worktree deveria resetar: %s != %s", head, oldHead)
		}
		if got := f.remoteHead(t); got != remoteBefore {
			t.Fatalf("falha não podia fazer push: %q -> %q", remoteBefore, got)
		}
		if loaded.PRMerged {
			t.Fatal("run não podia estar mergeada")
		}
	})
}

func TestBaseUpdateMergePRAutoAllowsOwnMergeOperation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, policy := range []string{config.BaseUpdatePolicyOnAdvance, config.BaseUpdatePolicyWhenApproved} {
		t.Run(policy, func(t *testing.T) {
			f, stub, run := setupBaseUpdatePRFixture(t, policy, "true")
			f.cfg.Delivery.Merge = "auto"
			writeRunningMergeOperation(t, f.cfg, run.ID)
			newBase := f.advanceMain(t, "mergepr-"+policy+".txt", "advance\n")
			oldHead := strings.TrimSpace(runGitTest(t, f.wt.Path, "rev-parse", "HEAD"))
			stub.StatusFn = dynamicApprovedStatusFn(t, f.wt.Path, newBase, "APPROVED")
			var mergeHeads []string
			var mergeRemotes []string
			f.pipeline.mergePRFn = func(context.Context, string, []string) (string, string, error) {
				mergeHeads = append(mergeHeads, strings.TrimSpace(runGitTest(t, f.wt.Path, "rev-parse", "HEAD")))
				mergeRemotes = append(mergeRemotes, f.remoteHead(t))
				return "", "", nil
			}
			if err := f.pipeline.MergePR(ctx, run.ID); err != nil {
				t.Fatalf("MergePR: %v", err)
			}
			if len(mergeHeads) != 1 {
				t.Fatalf("merge chamado %d vezes", len(mergeHeads))
			}
			if mergeHeads[0] == oldHead || mergeRemotes[0] != mergeHeads[0] {
				t.Fatalf("merge concluiu antes da atualização/push: headNoMerge=%q remoto=%q old=%q", mergeHeads[0], mergeRemotes[0], oldHead)
			}
			contains, err := f.wt.IsAncestor(ctx, newBase, mergeHeads[0])
			if err != nil || !contains {
				t.Fatalf("head no merge deveria conter base: contained=%v err=%v", contains, err)
			}
			loaded := f.reload(t)
			if loaded.BaseCommit != newBase || loaded.BaseUpdate == nil ||
				loaded.BaseUpdate.Status != BaseUpdateStatusApplied || loaded.BaseUpdate.Behind {
				t.Fatalf("estado = %+v basecommit=%s", loaded.BaseUpdate, loaded.BaseCommit)
			}
			if loaded.BaseUpdate.Reason == BaseUpdateReasonOperationActive {
				t.Fatalf("própria operação merge foi classificada como active: %+v", loaded.BaseUpdate)
			}
			if !loaded.PRMerged || loaded.Status != "succeeded" {
				t.Fatalf("run não concluiu: status=%s prmerged=%v", loaded.Status, loaded.PRMerged)
			}
		})
	}
}

func TestBaseUpdateLegacyGatesIntegration(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	for _, policy := range []string{config.BaseUpdatePolicyWait, config.BaseUpdatePolicyWhenApproved} {
		t.Run("syncBaseWorktree não atualiza base governada em PR pós-implementação/"+policy, func(t *testing.T) {
			f, _, _ := setupBaseUpdatePRFixture(t, policy, "true")
			newBase := f.advanceMain(t, "gate-syncbase-"+policy+".txt", "advance\n")
			run := f.reload(t)
			oldBase := run.BaseCommit
			trace := f.pipeline.Telemetry.Start(ctx, telemetry.TraceInfo{ID: run.ID, Name: "test.base_update.gate"})
			if err := f.pipeline.syncBaseWorktree(ctx, run, trace, Options{SyncBase: true}, 1, true); err != nil {
				t.Fatalf("syncBaseWorktree: %v", err)
			}
			if _, err := os.Stat(filepath.Join(f.wt.Path, "gate-syncbase-"+policy+".txt")); !os.IsNotExist(err) {
				t.Fatalf("base não podia ser mergeada por caminho legado: %v", err)
			}
			loaded := f.reload(t)
			if loaded.BaseCommit != oldBase || loaded.BaseCommit == newBase {
				t.Fatalf("BaseCommit mudou por caminho legado: %q -> %q (nova base %q)", oldBase, loaded.BaseCommit, newBase)
			}
			for _, ev := range readCIFixEvents(t, f.cfg.Root, run.ID) {
				if ev["name"] == "base.sync.start" {
					t.Fatalf("sync legado não podia iniciar: %+v", ev)
				}
			}
		})
	}

	for _, policy := range []string{config.BaseUpdatePolicyWait, config.BaseUpdatePolicyWhenApproved} {
		t.Run("ensureBaseInBranch respeita política e não usa Refresh legado/"+policy, func(t *testing.T) {
			f, stub, _ := setupBaseUpdatePRFixture(t, policy, "true")
			run := f.reload(t)
			runGitTest(t, f.wt.Path, "push", "-u", "origin", f.wt.Branch)
			localHead := strings.TrimSpace(runGitTest(t, f.wt.Path, "rev-parse", "HEAD"))
			newBase := f.advanceMain(t, "gate-refresh-"+policy+".txt", "advance\n")
			oldBase := run.BaseCommit
			stub.RefreshFn = func(context.Context, *RunState, prStatus, string) (ProviderAction, error) {
				return ProviderAction{Kind: "refresh", Reason: "update-branch"}, nil
			}
			stub.Status = prStatus{
				State:          "OPEN",
				Mergeable:      "MERGEABLE",
				HeadRefOid:     "external-head-after-local",
				BaseRefOid:     newBase,
				ReviewDecision: "REVIEW_REQUIRED",
				StatusChecks:   []prCheck{{Name: "verify", Status: "COMPLETED", Conclusion: "SUCCESS", HeadSHA: "external-head-after-local"}},
			}
			wt := &worktree.Worktree{Repo: run.Repo, Path: run.Worktree, Branch: run.Branch, BaseCommit: run.BaseCommit, Remote: remoteEfetivo(run)}
			if err := f.pipeline.ensureBaseInBranch(ctx, run, wt, nil, Options{SyncBase: true}, 0); err != nil {
				t.Fatalf("ensureBaseInBranch: %v", err)
			}
			if stub.RefreshCalls != 0 {
				t.Fatalf("Refresh legado chamado %d vezes com base_update=%s", stub.RefreshCalls, policy)
			}
			if head := strings.TrimSpace(runGitTest(t, f.wt.Path, "rev-parse", "HEAD")); head != localHead {
				t.Fatalf("worktree não deveria ser atualizado pela base: %s != %s", head, localHead)
			}
			loaded := f.reload(t)
			if loaded.BaseCommit != oldBase || loaded.BaseCommit == newBase {
				t.Fatalf("BaseCommit mudou por caminho legado: %q -> %q", oldBase, loaded.BaseCommit)
			}
			if got := f.remoteHead(t); got != localHead {
				t.Fatalf("remote não deveria mudar: %q != %q", got, localHead)
			}
		})

		t.Run("ensureBaseInBranch preserva push de commits locais e espera head/"+policy, func(t *testing.T) {
			f, stub, _ := setupBaseUpdatePRFixture(t, policy, "true")
			run := f.reload(t)
			oldHead := strings.TrimSpace(runGitTest(t, f.wt.Path, "rev-parse", "HEAD"))
			runGitTest(t, f.wt.Path, "push", "-u", "origin", f.wt.Branch)
			writeBranchSyncFile(t, filepath.Join(f.wt.Path, "local-commit.txt"), "local\n")
			commitAllTest(t, f.wt.Path, "local commit ahead of remote")
			localAhead := strings.TrimSpace(runGitTest(t, f.wt.Path, "rev-parse", "HEAD"))
			newBase := f.advanceMain(t, "gate-push-"+policy+".txt", "advance\n")
			oldBase := run.BaseCommit
			checks := 0
			stub.StatusFn = func(context.Context, *RunState) (prStatus, error) {
				checks++
				if checks == 1 {
					return prStatus{
						State:          "OPEN",
						Mergeable:      "MERGEABLE",
						HeadRefOid:     oldHead,
						BaseRefOid:     newBase,
						ReviewDecision: "REVIEW_REQUIRED",
						StatusChecks:   []prCheck{{Name: "verify", Status: "COMPLETED", Conclusion: "SUCCESS", HeadSHA: oldHead}},
					}, nil
				}
				return prStatus{
					State:          "OPEN",
					Mergeable:      "MERGEABLE",
					HeadRefOid:     localAhead,
					BaseRefOid:     newBase,
					ReviewDecision: "REVIEW_REQUIRED",
					StatusChecks:   []prCheck{{Name: "verify", Status: "COMPLETED", Conclusion: "SUCCESS", HeadSHA: localAhead}},
				}, nil
			}
			wt := &worktree.Worktree{Repo: run.Repo, Path: run.Worktree, Branch: run.Branch, BaseCommit: run.BaseCommit, Remote: remoteEfetivo(run)}
			if err := f.pipeline.ensureBaseInBranch(ctx, run, wt, nil, Options{SyncBase: true}, 0); err != nil {
				t.Fatalf("ensureBaseInBranch: %v", err)
			}
			if checks < 2 {
				t.Fatalf("deveria aguardar head do PR após push: checks=%d", checks)
			}
			if got := f.remoteHead(t); got != localAhead {
				t.Fatalf("push de commits locais deveria ser preservado: remote=%q esperado=%q", got, localAhead)
			}
			if stub.RefreshCalls != 0 {
				t.Fatalf("Refresh legado não podia ser chamado: %d", stub.RefreshCalls)
			}
			loaded := f.reload(t)
			if loaded.BaseCommit != oldBase || loaded.BaseCommit == newBase {
				t.Fatalf("BaseCommit não podia ser atualizado por caminho legado: %q", loaded.BaseCommit)
			}
			foundPushed := false
			for _, ev := range readCIFixEvents(t, f.cfg.Root, run.ID) {
				if ev["name"] == "base.sync.pushed" {
					foundPushed = true
				}
			}
			if !foundPushed {
				t.Fatalf("evento base.sync.pushed ausente: %+v", readCIFixEvents(t, f.cfg.Root, run.ID))
			}
		})
	}

	t.Run("modo local mantém sync legado com base_update configurado", func(t *testing.T) {
		f, _, _ := setupBaseUpdateFixture(t, "wait", "true")
		run := f.reload(t)
		run.DeliveryMode = DeliveryModeLocal
		if err := SaveRun(f.cfg, run); err != nil {
			t.Fatal(err)
		}
		newBase := f.advanceMain(t, "local-mode-base.txt", "advance\n")
		trace := f.pipeline.Telemetry.Start(ctx, telemetry.TraceInfo{ID: run.ID, Name: "test.base_update.local"})
		if err := f.pipeline.syncBaseIfNeeded(ctx, run, trace, Options{SyncBase: true}, 1); err != nil {
			t.Fatalf("syncBaseIfNeeded local: %v", err)
		}
		if data, err := os.ReadFile(filepath.Join(f.wt.Path, "local-mode-base.txt")); err != nil || string(data) != "advance\n" {
			t.Fatalf("base não foi mergeada no modo local: data=%q err=%v", data, err)
		}
		loaded := f.reload(t)
		if loaded.BaseCommit != newBase {
			t.Fatalf("BaseCommit local = %q, esperado %q", loaded.BaseCommit, newBase)
		}
	})

	t.Run("pré-implementação mantém sync ADR 040 com base_update configurado", func(t *testing.T) {
		f, _, _ := setupBaseUpdatePRFixture(t, "wait", "true")
		run := f.reload(t)
		run.Stage = "requirements"
		if err := SaveRun(f.cfg, run); err != nil {
			t.Fatal(err)
		}
		newBase := f.advanceMain(t, "preimpl-base.txt", "advance\n")
		trace := f.pipeline.Telemetry.Start(ctx, telemetry.TraceInfo{ID: run.ID, Name: "test.base_update.preimpl"})
		if err := f.pipeline.syncBaseIfNeeded(ctx, run, trace, Options{SyncBase: true}, 1); err != nil {
			t.Fatalf("syncBaseIfNeeded pré-impl: %v", err)
		}
		if data, err := os.ReadFile(filepath.Join(f.wt.Path, "preimpl-base.txt")); err != nil || string(data) != "advance\n" {
			t.Fatalf("base não foi mergeada na pré-implementação: data=%q err=%v", data, err)
		}
		loaded := f.reload(t)
		if loaded.BaseCommit != newBase {
			t.Fatalf("BaseCommit pré-impl = %q, esperado %q", loaded.BaseCommit, newBase)
		}
	})

	t.Run("baseUpdateBlocksLegacyBaseSync exige modo PR pós-implementação", func(t *testing.T) {
		f, _, _ := setupBaseUpdatePRFixture(t, "wait", "true")
		run := f.reload(t)
		if !f.pipeline.baseUpdateBlocksLegacyBaseSync(run) {
			t.Fatal("PR pós-implementação com base_update deveria bloquear legado")
		}
		run.DeliveryMode = DeliveryModeLocal
		if f.pipeline.baseUpdateBlocksLegacyBaseSync(run) {
			t.Fatal("modo local não podia ser bloqueado")
		}
		run.DeliveryMode = DeliveryModeNone
		if f.pipeline.baseUpdateBlocksLegacyBaseSync(run) {
			t.Fatal("modo none não podia ser bloqueado")
		}
		run.DeliveryMode = DeliveryModePR
		run.Stage = "requirements"
		if f.pipeline.baseUpdateBlocksLegacyBaseSync(run) {
			t.Fatal("pré-implementação não podia ser bloqueada")
		}
	})
}
