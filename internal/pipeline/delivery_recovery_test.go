package pipeline

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func recoverySameStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func recoveryEventCounts(t *testing.T, cfgRoot, runID string) map[string]int {
	t.Helper()
	return eventCounts(t, cfgRoot, runID)
}

func TestRecoverInterruptedRunPreservesWorktreeAndData(t *testing.T) {
	t.Parallel()
	for _, deliveryStatus := range []string{
		DeliveryStatusWaitingCI,
		DeliveryStatusResolvingConflict,
		DeliveryStatusRemediating,
		DeliveryStatusMerging,
		DeliveryStatusFixing,
	} {
		t.Run(deliveryStatus, func(t *testing.T) {
			f := newDeliveryPollFixture(t, "run-recover-"+deliveryStatus)
			f.run.Status = "running"
			f.run.Delivery.Status = deliveryStatus
			f.run.Delivery.Round = 2
			f.run.Delivery.ReviewOrigin = ReviewOriginExternal
			f.run.Delivery.WorktreeInUse = true
			f.run.Delivery.WorktreeReason = "trabalho ativo"
			f.run.Delivery.Reason = "trabalho ativo"
			f.run.ExternalReview = &ExternalReviewState{
				Rounds:          2,
				PendingDecision: []string{"review:R1"},
				Processed:       []string{"review:old"},
			}
			if err := SaveRun(f.cfg, f.run); err != nil {
				t.Fatal(err)
			}
			dirtyPath := filepath.Join(f.run.Worktree, "dirty-recovery.txt")
			if err := os.WriteFile(dirtyPath, []byte("trabalho local\n"), 0o644); err != nil {
				t.Fatal(err)
			}

			res, err := RecoverInterruptedRun(f.cfg, f.run.ID, false)
			if err != nil {
				t.Fatalf("RecoverInterruptedRun: %v", err)
			}
			if !res.Changed || res.PreviousRunStatus != "running" || res.RunStatus != "paused" ||
				res.PreviousDeliveryStatus != deliveryStatus || res.DeliveryStatus != DeliveryStatusAwaitingReview {
				t.Fatalf("resultado = %+v", res)
			}
			loaded := f.reload(t)
			if loaded.Status != "paused" || loaded.Delivery.Status != DeliveryStatusAwaitingReview ||
				loaded.Delivery.WorktreeInUse || loaded.Delivery.WorktreeReason != "" {
				t.Fatalf("run/delivery = %+v %+v", loaded, loaded.Delivery)
			}
			if !strings.Contains(loaded.Delivery.Reason, "recuperada após interrupção do estado "+deliveryStatus) {
				t.Fatalf("reason = %q", loaded.Delivery.Reason)
			}
			if loaded.Delivery.Round != 2 || loaded.Delivery.ReviewOrigin != ReviewOriginExternal {
				t.Fatalf("metadados de delivery perdidos: %+v", loaded.Delivery)
			}
			if loaded.ExternalReview == nil || loaded.ExternalReview.Rounds != 2 ||
				!recoverySameStrings(loaded.ExternalReview.PendingDecision, []string{"review:R1"}) ||
				!recoverySameStrings(loaded.ExternalReview.Processed, []string{"review:old"}) {
				t.Fatalf("external review alterado: %+v", loaded.ExternalReview)
			}
			if data, err := os.ReadFile(dirtyPath); err != nil || string(data) != "trabalho local\n" {
				t.Fatalf("worktree sujo alterado: %q err=%v", string(data), err)
			}
			counts := recoveryEventCounts(t, f.cfg.Root, f.run.ID)
			if counts["run.recovered"] != 1 || counts["delivery.recovery.interrupted"] != 1 {
				t.Fatalf("eventos = %+v", counts)
			}
			if counts["engine.call"] != 0 {
				t.Fatalf("recuperação não pode chamar engine: %+v", counts)
			}
			// Idempotente: segunda chamada não altera nem emite eventos.
			beforeEvents := len(readCIFixEvents(t, f.cfg.Root, f.run.ID))
			second, err := RecoverInterruptedRun(f.cfg, f.run.ID, false)
			if err != nil {
				t.Fatal(err)
			}
			if second.Changed {
				t.Fatalf("segunda chamada deveria ser no-op: %+v", second)
			}
			if after := len(readCIFixEvents(t, f.cfg.Root, f.run.ID)); after != beforeEvents {
				t.Fatalf("segunda chamada duplicou eventos: antes=%d depois=%d", beforeEvents, after)
			}
		})
	}
}

func TestRecoverInterruptedRunWithoutDelivery(t *testing.T) {
	t.Parallel()
	f := newDeliveryPollFixture(t, "run-recover-no-delivery")
	f.run.Status = "running"
	f.run.Stage = "implement"
	f.run.Delivery = nil
	if err := SaveRun(f.cfg, f.run); err != nil {
		t.Fatal(err)
	}
	dirtyPath := filepath.Join(f.run.Worktree, "dirty-no-delivery.txt")
	if err := os.WriteFile(dirtyPath, []byte("diff preservado\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := RecoverInterruptedRun(f.cfg, f.run.ID, false)
	if err != nil {
		t.Fatalf("RecoverInterruptedRun: %v", err)
	}
	if !res.Changed || res.RunStatus != "paused" {
		t.Fatalf("resultado = %+v", res)
	}
	loaded := f.reload(t)
	if loaded.Status != "paused" || loaded.Stage != "implement" || loaded.Delivery != nil {
		t.Fatalf("run = %+v", loaded)
	}
	counts := recoveryEventCounts(t, f.cfg.Root, f.run.ID)
	if counts["run.recovered"] != 1 || counts["delivery.recovery.interrupted"] != 0 {
		t.Fatalf("eventos = %+v", counts)
	}
	if data, err := os.ReadFile(dirtyPath); err != nil || string(data) != "diff preservado\n" {
		t.Fatalf("worktree alterado: %q err=%v", string(data), err)
	}
	second, err := RecoverInterruptedRun(f.cfg, f.run.ID, false)
	if err != nil || second.Changed {
		t.Fatalf("segunda chamada = %+v err=%v", second, err)
	}
}

func TestRecoverInterruptedRunPausedWaitingCIOnlyWithInterrupted(t *testing.T) {
	t.Parallel()
	f := newDeliveryPollFixture(t, "run-recover-paused-waiting")
	f.run.Status = "paused"
	f.run.Delivery.Status = DeliveryStatusWaitingCI
	if err := SaveRun(f.cfg, f.run); err != nil {
		t.Fatal(err)
	}
	before := len(readCIFixEvents(t, f.cfg.Root, f.run.ID))
	res, err := RecoverInterruptedRun(f.cfg, f.run.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if res.Changed {
		t.Fatalf("run paused waiting_ci saudável não deveria ser normalizada: %+v", res)
	}
	if after := len(readCIFixEvents(t, f.cfg.Root, f.run.ID)); after != before {
		t.Fatalf("no-op emitiu eventos: antes=%d depois=%d", before, after)
	}
	res, err = RecoverInterruptedRun(f.cfg, f.run.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Changed || res.DeliveryStatus != DeliveryStatusAwaitingReview {
		t.Fatalf("com evidência de interrupção deveria normalizar: %+v", res)
	}
	loaded := f.reload(t)
	if loaded.Delivery.Status != DeliveryStatusAwaitingReview || loaded.Delivery.WorktreeInUse {
		t.Fatalf("delivery = %+v", loaded.Delivery)
	}
	counts := recoveryEventCounts(t, f.cfg.Root, f.run.ID)
	if counts["delivery.recovery.interrupted"] != 1 || counts["run.recovered"] != 0 {
		t.Fatalf("eventos = %+v", counts)
	}
	second, err := RecoverInterruptedRun(f.cfg, f.run.ID, true)
	if err != nil || second.Changed {
		t.Fatalf("segunda chamada = %+v err=%v", second, err)
	}
}

func TestRecoverInterruptedRunSkipsTerminalAndNeedsInput(t *testing.T) {
	t.Parallel()
	for _, status := range []string{"succeeded", "failed", "canceled", "needs_input", "waiting_network"} {
		t.Run(status, func(t *testing.T) {
			f := newDeliveryPollFixture(t, "run-recover-skip-"+status)
			f.run.Status = status
			f.run.Delivery.Status = DeliveryStatusWaitingCI
			if err := SaveRun(f.cfg, f.run); err != nil {
				t.Fatal(err)
			}
			res, err := RecoverInterruptedRun(f.cfg, f.run.ID, true)
			if err != nil {
				t.Fatal(err)
			}
			if res.Changed {
				t.Fatalf("status %s não deveria ser recuperado: %+v", status, res)
			}
			loaded := f.reload(t)
			if loaded.Status != status || loaded.Delivery.Status != DeliveryStatusWaitingCI {
				t.Fatalf("estado terminal alterado: %+v %+v", loaded, loaded.Delivery)
			}
		})
	}
}

func TestDeliveryPollAfterRecoveryCIFailureRemediates(t *testing.T) {
	t.Parallel()
	script := `#!/bin/sh
printf 'correção ci\n' >> ci-fix.txt
printf 'DECISION: FIX_CODE\nCOMMIT: fix(ci): corrige check\n'
`
	f := newCICycleFixture(t, "run-recovery-ci-failure", MergeModeManual, script)
	f.run.Status = "running"
	f.run.Delivery.Status = DeliveryStatusWaitingCI
	if err := SaveRun(f.cfg, f.run); err != nil {
		t.Fatal(err)
	}
	res, err := RecoverInterruptedRun(f.cfg, f.run.ID, false)
	if err != nil {
		t.Fatalf("RecoverInterruptedRun: %v", err)
	}
	if !res.Changed {
		t.Fatalf("recuperação deveria normalizar: %+v", res)
	}
	ciProvider := f.pipeline.CI.(*fakeCIProvider)
	beforeRequests := len(ciProvider.requests())
	result, err := f.pipeline.PollDelivery(context.Background(), f.run.ID)
	if err != nil {
		t.Fatalf("PollDelivery: %v", err)
	}
	if result.Result != DeliveryPollChanged || result.Skipped {
		t.Fatalf("resultado = %+v", result)
	}
	if len(ciProvider.requests()) <= beforeRequests {
		t.Fatal("fluxo de correção deveria capturar o log do check falho")
	}
	if _, err := os.Stat(filepath.Join(f.run.Worktree, "ci-fix.txt")); err != nil {
		t.Fatalf("ci-correct não foi acionado: %v", err)
	}
	loaded := f.reload(t)
	if loaded.Delivery.Status != DeliveryStatusWaitingCI || loaded.Delivery.WorktreeInUse {
		t.Fatalf("delivery após remediação = %+v", loaded.Delivery)
	}
	if loaded.Status != "paused" {
		t.Fatalf("run.status = %q, esperado paused", loaded.Status)
	}
}

func TestReconcileAfterRecoveryMergedConcludes(t *testing.T) {
	t.Parallel()
	f := newReconcileFixture(t, "run-recovery-merged", MergeModeAuto, DeliveryStatusWaitingCI)
	f.run.Status = "running"
	if err := SaveRun(f.cfg, f.run); err != nil {
		t.Fatal(err)
	}
	res, err := RecoverInterruptedRun(f.cfg, f.run.ID, false)
	if err != nil || !res.Changed {
		t.Fatalf("recuperação: %+v err=%v", res, err)
	}
	headBefore := runTestGit(t, f.run.Worktree, "rev-parse", "HEAD")
	f.stub.Status = prStatus{State: "MERGED", Mergeable: "UNKNOWN"}
	result, err := f.pipeline.ReconcileMergedPR(context.Background(), f.run.ID)
	if err != nil {
		t.Fatalf("ReconcileMergedPR: %v", err)
	}
	if result.Result != DeliveryPollMerged || !result.Merged || result.Skipped {
		t.Fatalf("resultado = %+v", result)
	}
	loaded := f.reload(t)
	if loaded.Status != "succeeded" || !loaded.PRMerged || loaded.Delivery.Status != DeliveryStatusMerged {
		t.Fatalf("run não concluída: %+v %+v", loaded, loaded.Delivery)
	}
	if f.source.markDoneCount() != 1 {
		t.Fatalf("MarkDone chamado %d vez(es)", f.source.markDoneCount())
	}
	if after := runTestGit(t, f.run.Worktree, "rev-parse", "HEAD"); after != headBefore {
		t.Fatalf("worktree alterado: %s -> %s", headBefore, after)
	}
	counts := recoveryEventCounts(t, f.cfg.Root, f.run.ID)
	if counts["run.recovered"] != 1 || counts["delivery.recovery.interrupted"] != 1 || counts["delivery.merged"] != 1 {
		t.Fatalf("eventos = %+v", counts)
	}
	if counts["engine.call"] != 0 {
		t.Fatalf("reconciliação não pode chamar engine: %+v", counts)
	}
	before := len(readCIFixEvents(t, f.cfg.Root, f.run.ID))
	second, err := f.pipeline.ReconcileMergedPR(context.Background(), f.run.ID)
	if err != nil {
		t.Fatalf("segunda reconciliação: %v", err)
	}
	if !second.Skipped {
		t.Fatalf("segunda reconciliação deveria ser skip: %+v", second)
	}
	if f.source.markDoneCount() != 1 {
		t.Fatalf("MarkDone duplicado: %d", f.source.markDoneCount())
	}
	if after := len(readCIFixEvents(t, f.cfg.Root, f.run.ID)); after != before {
		t.Fatalf("segunda reconciliação duplicou eventos: antes=%d depois=%d", before, after)
	}
}

func TestRecoveredAutoOpenPRDoesNotMerge(t *testing.T) {
	t.Parallel()
	f := newReconcileFixture(t, "run-recovery-auto-open", MergeModeAuto, DeliveryStatusWaitingCI)
	f.run.Status = "running"
	if err := SaveRun(f.cfg, f.run); err != nil {
		t.Fatal(err)
	}
	if res, err := RecoverInterruptedRun(f.cfg, f.run.ID, false); err != nil || !res.Changed {
		t.Fatalf("recuperação: %+v err=%v", res, err)
	}
	f.stub.Status = prStatus{State: "OPEN", Mergeable: "MERGEABLE", ReviewDecision: "APPROVED"}
	result, err := f.pipeline.ReconcileMergedPR(context.Background(), f.run.ID)
	if err != nil {
		t.Fatalf("ReconcileMergedPR: %v", err)
	}
	if result.Result != DeliveryReconcileOpen || result.Merged {
		t.Fatalf("resultado = %+v", result)
	}
	if calls := f.seam.mergeCalls(); len(calls) != 0 {
		t.Fatalf("auto não pode mergear PR OPEN: %+v", calls)
	}
	loaded := f.reload(t)
	if loaded.Status != "paused" || loaded.Delivery.Status != DeliveryStatusAwaitingReview {
		t.Fatalf("run alterada: %+v %+v", loaded, loaded.Delivery)
	}
	counts := recoveryEventCounts(t, f.cfg.Root, f.run.ID)
	if counts["engine.call"] != 0 || counts["delivery.merged"] != 0 {
		t.Fatalf("eventos = %+v", counts)
	}
}
