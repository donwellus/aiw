package pipeline

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/draining"
	"github.com/donwellus/aiw/internal/pause"
	"github.com/donwellus/aiw/internal/source"
	"github.com/donwellus/aiw/internal/telemetry"
)

func newReconcileFixture(t *testing.T, runID, mergeMode, deliveryStatus string) *deliveryPollFixture {
	t.Helper()
	f := newDeliveryPollFixture(t, runID)
	if mergeMode != "" {
		f.cfg.Delivery.Merge = mergeMode
	}
	f.run.Delivery.Status = deliveryStatus
	if err := SaveRun(f.cfg, f.run); err != nil {
		t.Fatal(err)
	}
	return f
}

func eventCounts(t *testing.T, cfgRoot, runID string) map[string]int {
	t.Helper()
	counts := map[string]int{}
	for _, event := range readCIFixEvents(t, cfgRoot, runID) {
		name, _ := event["name"].(string)
		counts[name]++
	}
	return counts
}

func assertNoCompletionEvents(t *testing.T, cfgRoot, runID string) {
	t.Helper()
	counts := eventCounts(t, cfgRoot, runID)
	for _, name := range []string{
		"delivery.merged", "pr.merged", "run.succeeded", "writeback.done", "writeback.failed",
	} {
		if counts[name] != 0 {
			t.Fatalf("evento de conclusão %s emitido %d vez(es)", name, counts[name])
		}
	}
}

func TestNormalizeDeliveryReconcileMode(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"":            MergeModeManual,
		"manual":      MergeModeManual,
		" MANUAL ":    MergeModeManual,
		"delegated":   MergeModeDelegated,
		" DELEGATED ": MergeModeDelegated,
		"auto":        MergeModeAuto,
		" AUTO ":      MergeModeAuto,
		"bogus":       "",
		"other":       "",
	}
	for input, want := range cases {
		if got := NormalizeDeliveryReconcileMode(input); got != want {
			t.Fatalf("NormalizeDeliveryReconcileMode(%q) = %q, esperado %q", input, got, want)
		}
	}
}

func TestDeliveryReconcileEligibleMatrix(t *testing.T) {
	t.Parallel()
	base := func() *RunState {
		return &RunState{
			Status:       "paused",
			DeliveryMode: DeliveryModePR,
			PRURL:        "https://github.com/owner/repo/pull/1",
			Delivery:     &DeliveryState{Kind: "pull_request", Status: DeliveryStatusOpen},
		}
	}
	cases := []struct {
		name     string
		mode     string
		mutate   func(*RunState)
		eligible bool
	}{
		{name: "paused", mode: MergeModeManual, mutate: func(r *RunState) { r.Delivery.Status = "paused" }, eligible: true},
		{name: "waiting_ci", mode: MergeModeManual, mutate: func(r *RunState) { r.Delivery.Status = "waiting_ci" }, eligible: false},
		{name: "conflict", mode: MergeModeManual, mutate: func(r *RunState) { r.Delivery.Status = "conflict" }, eligible: true},
		{name: "resolving_conflict", mode: MergeModeManual, mutate: func(r *RunState) { r.Delivery.Status = "resolving_conflict" }, eligible: false},
		{name: "remediating", mode: MergeModeManual, mutate: func(r *RunState) { r.Delivery.Status = "remediating" }, eligible: false},
		{name: "merging", mode: MergeModeManual, mutate: func(r *RunState) { r.Delivery.Status = "merging" }, eligible: false},
		{name: "open", mode: MergeModeManual, mutate: func(r *RunState) { r.Delivery.Status = "open" }, eligible: true},
		{name: "empty", mode: MergeModeManual, mutate: func(r *RunState) { r.Delivery.Status = "" }, eligible: true},
		{name: "pr_review_manual", mode: MergeModeManual, mutate: func(r *RunState) { r.Delivery.Status = DeliveryStatusPRReview }, eligible: false},
		{name: "manual_review_delegated", mode: MergeModeDelegated, mutate: func(r *RunState) { r.Delivery.Status = DeliveryStatusManualReview }, eligible: false},
		{name: "merged_sem_prmerged", mode: MergeModeDelegated, mutate: func(r *RunState) { r.Delivery.Status = DeliveryStatusMerged }, eligible: true},
		{name: "manual_review_manual", mode: MergeModeManual, mutate: func(r *RunState) { r.Delivery.Status = DeliveryStatusManualReview }, eligible: false},
		{name: "pr_review_delegated", mode: MergeModeDelegated, mutate: func(r *RunState) { r.Delivery.Status = DeliveryStatusPRReview }, eligible: false},
		{name: "auto_merge_delegated", mode: MergeModeDelegated, mutate: func(r *RunState) { r.Delivery.Status = DeliveryStatusAutoMergeEnabled }, eligible: false},
		{name: "merged_com_prmerged", mode: MergeModeDelegated, mutate: func(r *RunState) {
			r.PRMerged = true
			r.Delivery.Status = DeliveryStatusMerged
		}, eligible: false},
		{name: "needs_input", mode: MergeModeManual, mutate: func(r *RunState) { r.Status = "needs_input" }},
		{name: "running", mode: MergeModeManual, mutate: func(r *RunState) { r.Status = "running" }},
		{name: "queued", mode: MergeModeManual, mutate: func(r *RunState) { r.Status = "queued" }},
		{name: "succeeded", mode: MergeModeManual, mutate: func(r *RunState) { r.Status = "succeeded" }},
		{name: "failed", mode: MergeModeManual, mutate: func(r *RunState) { r.Status = "failed" }},
		{name: "canceled", mode: MergeModeManual, mutate: func(r *RunState) { r.Status = "canceled" }},
		{name: "local", mode: MergeModeManual, mutate: func(r *RunState) { r.DeliveryMode = DeliveryModeLocal }},
		{name: "none", mode: MergeModeManual, mutate: func(r *RunState) { r.DeliveryMode = DeliveryModeNone }},
		{name: "sem_pr", mode: MergeModeManual, mutate: func(r *RunState) { r.PRURL = "" }},
		{name: "sem_delivery", mode: MergeModeManual, mutate: func(r *RunState) { r.Delivery = nil }},
		{name: "auto_paused", mode: MergeModeAuto, mutate: func(r *RunState) { r.Delivery.Status = "paused" }, eligible: true},
		{name: "auto_waiting_ci", mode: MergeModeAuto, mutate: func(r *RunState) { r.Delivery.Status = DeliveryStatusWaitingCI }, eligible: true},
		{name: "auto_conflict", mode: MergeModeAuto, mutate: func(r *RunState) { r.Delivery.Status = "conflict" }, eligible: true},
		{name: "auto_merged_sem_prmerged", mode: MergeModeAuto, mutate: func(r *RunState) { r.Delivery.Status = DeliveryStatusMerged }, eligible: true},
		{name: "auto_merged_com_prmerged", mode: MergeModeAuto, mutate: func(r *RunState) {
			r.PRMerged = true
			r.Delivery.Status = DeliveryStatusMerged
		}, eligible: true},
		{name: "auto_remediating", mode: MergeModeAuto, mutate: func(r *RunState) { r.Delivery.Status = "remediating" }, eligible: true},
		{name: "auto_needs_input", mode: MergeModeAuto, mutate: func(r *RunState) { r.Status = "needs_input" }},
		{name: "auto_local", mode: MergeModeAuto, mutate: func(r *RunState) { r.DeliveryMode = DeliveryModeLocal }},
		{name: "auto_sem_pr", mode: MergeModeAuto, mutate: func(r *RunState) { r.PRURL = "" }},
		{name: "auto_sem_delivery", mode: MergeModeAuto, mutate: func(r *RunState) { r.Delivery = nil }},
		{name: "merge_auto", mode: MergeModeAuto, eligible: true},
		{name: "merge_vazio", mode: "", eligible: false},
		{name: "merge_desconhecido", mode: "bogus"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			run := base()
			if tc.mutate != nil {
				tc.mutate(run)
			}
			eligible, reason := DeliveryReconcileEligible(run, tc.mode)
			if eligible != tc.eligible {
				t.Fatalf("eligible=%v (%s), esperado %v", eligible, reason, tc.eligible)
			}
		})
	}
	if eligible, _ := DeliveryReconcileEligible(nil, MergeModeManual); eligible {
		t.Fatal("run nil deveria ser inelegível")
	}
}

func TestReconcileMergedPRConcludesPausedRun(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		mode   string
		status string
	}{
		{name: "paused", mode: MergeModeDelegated, status: "paused"},
		{name: "conflict", mode: MergeModeDelegated, status: "conflict"},
		{name: "open", mode: MergeModeDelegated, status: "open"},
		{name: "empty", mode: MergeModeDelegated, status: ""},
		{name: "merged_sem_prmerged", mode: MergeModeDelegated, status: DeliveryStatusMerged},
		{name: "auto_paused", mode: MergeModeAuto, status: "paused"},
		{name: "auto_waiting_ci", mode: MergeModeAuto, status: DeliveryStatusWaitingCI},
		{name: "auto_conflict", mode: MergeModeAuto, status: "conflict"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newReconcileFixture(t, "run-reconcile-"+tc.name, tc.mode, tc.status)
			f.stub.Status = prStatus{State: "MERGED", Mergeable: "UNKNOWN"}
			f.run.Delivery.NextPollAt = time.Now().Add(5 * time.Minute).UTC()
			if err := SaveRun(f.cfg, f.run); err != nil {
				t.Fatal(err)
			}
			headBefore := runTestGit(t, f.run.Worktree, "rev-parse", "HEAD")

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
			if !loaded.Delivery.NextPollAt.IsZero() {
				t.Fatalf("next_poll_at deveria ser zero: %v", loaded.Delivery.NextPollAt)
			}
			if loaded.Stage != "done" {
				t.Fatalf("stage = %q, esperado done", loaded.Stage)
			}
			if stage := loaded.stage("deliver"); stage == nil || stage.Status != "done" {
				t.Fatalf("estágio deliver = %+v", stage)
			}
			if f.source.markDoneCount() != 1 {
				t.Fatalf("MarkDone chamado %d vez(es)", f.source.markDoneCount())
			}
			if calls := f.seam.mergeCalls(); len(calls) != 0 {
				t.Fatalf("varredura não deveria chamar gh pr merge: %+v", calls)
			}
			if f.stub.ChecksCalls != 1 || f.stub.FreshnessCalls != 0 || f.stub.RerunCalls != 0 || f.stub.RefreshCalls != 0 {
				t.Fatalf("provider calls: checks=%d freshness=%d rerun=%d refresh=%d",
					f.stub.ChecksCalls, f.stub.FreshnessCalls, f.stub.RerunCalls, f.stub.RefreshCalls)
			}
			counts := eventCounts(t, f.cfg.Root, f.run.ID)
			for _, name := range []string{"delivery.merged", "pr.merged", "run.succeeded", "delivery.reconcile", "writeback.done"} {
				if counts[name] != 1 {
					t.Fatalf("%s = %d, esperado 1 (eventos: %+v)", name, counts[name], counts)
				}
			}
			if counts["engine.call"] != 0 {
				t.Fatalf("engine.call emitido: %d", counts["engine.call"])
			}
			if success := lastEvent(t, f.cfg.Root, f.run.ID, "run.succeeded"); success["reason"] != "delivery_reconcile" {
				t.Fatalf("reason = %v", success["reason"])
			}
			if after := runTestGit(t, f.run.Worktree, "rev-parse", "HEAD"); after != headBefore {
				t.Fatalf("worktree HEAD mudou: %s -> %s", headBefore, after)
			}
			entries, err := os.ReadDir(f.cfg.RunsDir())
			if err != nil {
				t.Fatal(err)
			}
			if len(entries) != 1 {
				t.Fatalf("nova run criada: %d diretórios", len(entries))
			}
		})
	}
}

func TestPollDeliveryConcludesLegacyReviewStatuses(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		mode   string
		status string
	}{
		{name: "pr_review_manual", mode: MergeModeManual, status: DeliveryStatusPRReview},
		{name: "manual_review_delegated", mode: MergeModeDelegated, status: DeliveryStatusManualReview},
		{name: "pr_review_delegated", mode: MergeModeDelegated, status: DeliveryStatusPRReview},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newReconcileFixture(t, "run-poll-legacy-"+tc.name, tc.mode, tc.status)
			f.stub.Status = prStatus{State: "MERGED", Mergeable: "UNKNOWN"}
			result, err := f.pipeline.PollDelivery(context.Background(), f.run.ID)
			if err != nil {
				t.Fatalf("PollDelivery: %v", err)
			}
			if result.Result != DeliveryPollMerged || !result.Merged || result.Skipped {
				t.Fatalf("resultado = %+v", result)
			}
			loaded := f.reload(t)
			if loaded.Status != "succeeded" || !loaded.PRMerged || loaded.Delivery.Status != DeliveryStatusMerged {
				t.Fatalf("run não concluída: %+v %+v", loaded, loaded.Delivery)
			}
			counts := eventCounts(t, f.cfg.Root, f.run.ID)
			if counts["delivery.merged"] != 1 || counts["delivery.reconcile"] != 0 {
				t.Fatalf("eventos = %+v", counts)
			}
		})
	}
}

func TestReconcileMergedPRPendingDecision(t *testing.T) {
	t.Parallel()
	t.Run("confidence_pending_decision", func(t *testing.T) {
		f := newReconcileFixture(t, "run-reconcile-conflict-decision", MergeModeDelegated, "conflict")
		f.run.Conflict = &ConflictState{
			Attempts:        1,
			PendingDecision: true,
			PendingHead:     "head-1",
			PendingBase:     "main",
		}
		if err := SaveRun(f.cfg, f.run); err != nil {
			t.Fatal(err)
		}
		f.stub.Status = prStatus{State: "MERGED", Mergeable: "UNKNOWN"}

		result, err := f.pipeline.ReconcileMergedPR(context.Background(), f.run.ID)
		if err != nil {
			t.Fatalf("ReconcileMergedPR: %v", err)
		}
		if result.Result != DeliveryPollMerged || !result.Merged {
			t.Fatalf("resultado = %+v", result)
		}
		loaded := f.reload(t)
		if loaded.Status != "succeeded" {
			t.Fatalf("status = %q, esperado succeeded", loaded.Status)
		}
		if loaded.Conflict == nil || !loaded.Conflict.PendingDecision || loaded.Conflict.PendingHead != "head-1" {
			t.Fatalf("Conflict.PendingDecision deveria permanecer intacto: %+v", loaded.Conflict)
		}
	})

	t.Run("external_review_pending_decision_periodic", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			mode   string
			status string
		}{
			{name: "manual", mode: MergeModeManual, status: DeliveryStatusManualReview},
			{name: "delegated", mode: MergeModeDelegated, status: DeliveryStatusPRReview},
		} {
			t.Run(tc.name, func(t *testing.T) {
				f := newReconcileFixture(t, "run-reconcile-ext-"+tc.name, tc.mode, tc.status)
				f.run.ExternalReview = &ExternalReviewState{
					Rounds:          1,
					PendingDecision: []string{"thread-comment:C1"},
				}
				if err := SaveRun(f.cfg, f.run); err != nil {
					t.Fatal(err)
				}
				f.stub.Status = prStatus{State: "MERGED", Mergeable: "UNKNOWN"}

				result, err := f.pipeline.ReconcileMergedPR(context.Background(), f.run.ID)
				if err != nil {
					t.Fatalf("ReconcileMergedPR: %v", err)
				}
				if !result.Skipped || f.stub.ChecksCalls != 0 {
					t.Fatalf("varredura deveria ignorar estado da passagem: result=%+v calls=%d", result, f.stub.ChecksCalls)
				}

				poll, err := f.pipeline.PollDelivery(context.Background(), f.run.ID)
				if err != nil {
					t.Fatalf("PollDelivery: %v", err)
				}
				if poll.Result != DeliveryPollMerged || !poll.Merged {
					t.Fatalf("resultado = %+v", poll)
				}
				loaded := f.reload(t)
				if loaded.Status != "succeeded" {
					t.Fatalf("status = %q, esperado succeeded", loaded.Status)
				}
				if loaded.ExternalReview == nil || len(loaded.ExternalReview.PendingDecision) != 1 || loaded.ExternalReview.PendingDecision[0] != "thread-comment:C1" {
					t.Fatalf("PendingDecision deveria permanecer intacto: %+v", loaded.ExternalReview)
				}
				counts := eventCounts(t, f.cfg.Root, f.run.ID)
				if counts["delivery.merged"] != 1 || counts["pr.merged"] != 1 || counts["run.succeeded"] != 1 {
					t.Fatalf("eventos = %+v", counts)
				}
				if counts["delivery.reconcile"] != 0 {
					t.Fatalf("passagem periódica não deveria emitir delivery.reconcile: %+v", counts)
				}
			})
		}
	})
}

func TestReconcileMergedPRBogusModeRejected(t *testing.T) {
	t.Parallel()
	f := newReconcileFixture(t, "run-reconcile-bogus", "bogus", "conflict")
	f.stub.Status = prStatus{State: "MERGED", Mergeable: "UNKNOWN"}
	path := filepath.Join(f.cfg.RunsDir(), f.run.ID, "run.json")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	result, err := f.pipeline.ReconcileMergedPR(context.Background(), f.run.ID)
	if err != nil {
		t.Fatalf("ReconcileMergedPR: %v", err)
	}
	if !result.Skipped || result.Result != DeliveryPollSkipped {
		t.Fatalf("resultado = %+v", result)
	}
	if f.stub.ChecksCalls != 0 {
		t.Fatalf("Checks chamado %d vez(es)", f.stub.ChecksCalls)
	}
	after, _ := os.ReadFile(path)
	if string(before) != string(after) {
		t.Fatalf("run.json alterado com merge bogus")
	}
	assertNoCompletionEvents(t, f.cfg.Root, f.run.ID)
	if counts := eventCounts(t, f.cfg.Root, f.run.ID); counts[DeliveryReconcileEvent] != 0 {
		t.Fatalf("delivery.reconcile emitido com bogus: %+v", counts)
	}
}

func TestReconcileMergedPROpenPreservesState(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{MergeModeDelegated, MergeModeAuto} {
		t.Run(mode, func(t *testing.T) {
			f := newReconcileFixture(t, "run-reconcile-open-"+mode, mode, "conflict")
			next := time.Now().Add(5 * time.Minute).UTC()
			f.run.Delivery.NextPollAt = next
			if err := SaveRun(f.cfg, f.run); err != nil {
				t.Fatal(err)
			}
			f.stub.Status = prStatus{State: "OPEN", Mergeable: "MERGEABLE"}
			path := filepath.Join(f.cfg.RunsDir(), f.run.ID, "run.json")
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}

			result, err := f.pipeline.ReconcileMergedPR(context.Background(), f.run.ID)
			if err != nil {
				t.Fatalf("ReconcileMergedPR: %v", err)
			}
			if result.Result != DeliveryReconcileOpen || result.Skipped || result.Merged {
				t.Fatalf("resultado = %+v", result)
			}
			after, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if string(before) != string(after) {
				t.Fatalf("run.json alterado em OPEN:\nantes=%s\ndepois=%s", before, after)
			}
			assertNoCompletionEvents(t, f.cfg.Root, f.run.ID)
			if f.source.markDoneCount() != 0 || len(f.seam.mergeCalls()) != 0 {
				t.Fatalf("OPEN não deveria escrever/mergear: markDone=%d merge=%d", f.source.markDoneCount(), len(f.seam.mergeCalls()))
			}
			if f.stub.ChecksCalls != 1 || f.stub.FreshnessCalls != 0 || f.stub.RerunCalls != 0 || f.stub.RefreshCalls != 0 {
				t.Fatalf("provider calls: checks=%d freshness=%d rerun=%d refresh=%d",
					f.stub.ChecksCalls, f.stub.FreshnessCalls, f.stub.RerunCalls, f.stub.RefreshCalls)
			}
			event := lastEvent(t, f.cfg.Root, f.run.ID, DeliveryReconcileEvent)
			if event["result"] != DeliveryReconcileOpen || event["state"] != "OPEN" {
				t.Fatalf("evento = %+v", event)
			}
		})
	}
}

func TestReconcileMergedPRClosedNoop(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{MergeModeDelegated, MergeModeAuto} {
		t.Run(mode, func(t *testing.T) {
			f := newReconcileFixture(t, "run-reconcile-closed-"+mode, mode, "conflict")
			child := &RunState{
				ID:           "run-reconcile-closed-child-" + mode,
				Task:         f.run.Task,
				Source:       f.run.Source,
				Ref:          f.run.Ref,
				Repo:         f.run.Repo,
				Branch:       "aiw/child",
				Status:       "paused",
				Stage:        "deliver",
				DeliveryMode: DeliveryModePR,
				StackParent:  &StackParentState{TaskID: f.run.Task.ExternalID, RunID: f.run.ID},
				PRURL:        "https://github.com/owner/repo/pull/43",
				Delivery:     &DeliveryState{Provider: "github", Kind: "pull_request", Status: DeliveryStatusAwaitingReview},
				Gates:        map[string]string{"spec": "approved", "plan": "approved"},
				Artifacts:    map[string]string{},
				CreatedAt:    time.Now().UTC(),
				UpdatedAt:    time.Now().UTC(),
			}
			if err := SaveRun(f.cfg, child); err != nil {
				t.Fatal(err)
			}
			f.stub.Status = prStatus{State: "CLOSED", Mergeable: "UNKNOWN"}
			parentPath := filepath.Join(f.cfg.RunsDir(), f.run.ID, "run.json")
			childPath := filepath.Join(f.cfg.RunsDir(), child.ID, "run.json")
			parentBefore, err := os.ReadFile(parentPath)
			if err != nil {
				t.Fatal(err)
			}
			childBefore, err := os.ReadFile(childPath)
			if err != nil {
				t.Fatal(err)
			}

			result, err := f.pipeline.ReconcileMergedPR(context.Background(), f.run.ID)
			if err != nil {
				t.Fatalf("ReconcileMergedPR: %v", err)
			}
			if result.Result != DeliveryReconcileClosed || result.Skipped || result.Merged {
				t.Fatalf("resultado = %+v", result)
			}
			parentAfter, _ := os.ReadFile(parentPath)
			childAfter, _ := os.ReadFile(childPath)
			if string(parentBefore) != string(parentAfter) {
				t.Fatalf("run pai alterada em CLOSED")
			}
			if string(childBefore) != string(childAfter) {
				t.Fatalf("run filha alterada em CLOSED")
			}
			assertNoCompletionEvents(t, f.cfg.Root, f.run.ID)
			childCounts := eventCounts(t, f.cfg.Root, child.ID)
			if childCounts["run.needs_input"] != 0 {
				t.Fatalf("recordPRClosed não deveria ser chamado pela varredura: %+v", childCounts)
			}
			if f.source.markDoneCount() != 0 || len(f.seam.mergeCalls()) != 0 {
				t.Fatalf("CLOSED não deveria escrever/mergear")
			}
		})
	}
}

func TestReconcileMergedPRTransientError(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{MergeModeDelegated, MergeModeAuto} {
		t.Run(mode, func(t *testing.T) {
			f := newReconcileFixture(t, "run-reconcile-error-"+mode, mode, "conflict")
			path := filepath.Join(f.cfg.RunsDir(), f.run.ID, "run.json")
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			checks := 0
			f.stub.StatusFn = func(context.Context, *RunState) (prStatus, error) {
				checks++
				if checks == 1 {
					return prStatus{}, errors.New("falha temporária no host")
				}
				return prStatus{State: "MERGED", Mergeable: "UNKNOWN"}, nil
			}

			result, err := f.pipeline.ReconcileMergedPR(context.Background(), f.run.ID)
			if err == nil {
				t.Fatal("esperava erro transitório")
			}
			if result == nil || result.Result != DeliveryPollError || result.Reason == "" {
				t.Fatalf("resultado = %+v", result)
			}
			after, _ := os.ReadFile(path)
			if string(before) != string(after) {
				t.Fatalf("run.json alterado em erro transitório")
			}
			assertNoCompletionEvents(t, f.cfg.Root, f.run.ID)
			event := lastEvent(t, f.cfg.Root, f.run.ID, DeliveryReconcileEvent)
			if event["result"] != DeliveryPollError || event["state"] != "" {
				t.Fatalf("evento = %+v", event)
			}
			if f.stub.ChecksCalls != 1 {
				t.Fatalf("Checks = %d, esperado 1", f.stub.ChecksCalls)
			}

			result, err = f.pipeline.ReconcileMergedPR(context.Background(), f.run.ID)
			if err != nil {
				t.Fatalf("segundo ciclo: %v", err)
			}
			if result.Result != DeliveryPollMerged || !result.Merged {
				t.Fatalf("resultado = %+v", result)
			}
			loaded := f.reload(t)
			if loaded.Status != "succeeded" {
				t.Fatalf("status = %q", loaded.Status)
			}
			if f.stub.ChecksCalls != 2 {
				t.Fatalf("Checks = %d, esperado 2", f.stub.ChecksCalls)
			}
		})
	}
}

func TestReconcileMergedPRGates(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		mutate func(*testing.T, *deliveryPollFixture)
		check  func(*testing.T, *deliveryPollFixture)
	}{
		{
			name: "global_pause",
			mutate: func(t *testing.T, f *deliveryPollFixture) {
				if err := pause.Set(f.cfg.DataDir(), "teste"); err != nil {
					t.Fatal(err)
				}
			},
			check: func(t *testing.T, f *deliveryPollFixture) {
				if !pause.Active(f.cfg.DataDir()) {
					t.Fatal("marcador de pausa global removido")
				}
			},
		},
		{
			name: "drain",
			mutate: func(t *testing.T, f *deliveryPollFixture) {
				if err := draining.Write(f.cfg.DataDir(), draining.State{RequestedAt: time.Now().UTC(), Reason: "teste"}); err != nil {
					t.Fatal(err)
				}
			},
			check: func(t *testing.T, f *deliveryPollFixture) {
				if !draining.Active(f.cfg.DataDir()) {
					t.Fatal("marcador de drain removido")
				}
			},
		},
		{
			name: "run_pause_marker",
			mutate: func(t *testing.T, f *deliveryPollFixture) {
				if err := os.WriteFile(filepath.Join(f.cfg.RunsDir(), f.run.ID, PauseMarker), []byte("pause\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			},
			check: func(t *testing.T, f *deliveryPollFixture) {
				if !fileExists(filepath.Join(f.cfg.RunsDir(), f.run.ID, PauseMarker)) {
					t.Fatal("marcador PAUSE da run removido")
				}
			},
		},
		{
			name: "hold_cache",
			mutate: func(t *testing.T, f *deliveryPollFixture) {
				f.run.Task.Labels = append(f.run.Task.Labels, source.HoldLabel)
				if err := SaveRun(f.cfg, f.run); err != nil {
					t.Fatal(err)
				}
			},
			check: func(t *testing.T, f *deliveryPollFixture) {
				if !source.HasLabel(f.reload(t).Task.Labels, source.HoldLabel) {
					t.Fatal("label aiw:hold removido")
				}
			},
		},
	}
	for _, tc := range cases {
		for _, mode := range []string{MergeModeDelegated, MergeModeAuto} {
			t.Run(tc.name+"_"+mode, func(t *testing.T) {
				f := newReconcileFixture(t, "run-reconcile-gate-"+tc.name+"-"+mode, mode, "conflict")
				f.stub.Status = prStatus{State: "MERGED", Mergeable: "UNKNOWN"}
				tc.mutate(t, f)
				path := filepath.Join(f.cfg.RunsDir(), f.run.ID, "run.json")
				before, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				result, err := f.pipeline.ReconcileMergedPR(context.Background(), f.run.ID)
				if err != nil {
					t.Fatalf("ReconcileMergedPR: %v", err)
				}
				if !result.Skipped || result.Result != DeliveryPollSkipped {
					t.Fatalf("resultado = %+v", result)
				}
				if f.stub.ChecksCalls != 0 {
					t.Fatalf("Checks chamado %d vez(es)", f.stub.ChecksCalls)
				}
				after, _ := os.ReadFile(path)
				if string(before) != string(after) {
					t.Fatalf("run.json alterado com gate ativo")
				}
				assertNoCompletionEvents(t, f.cfg.Root, f.run.ID)
				tc.check(t, f)
			})
		}
	}
}

func TestReconcileMergedPRSelectionExclusions(t *testing.T) {
	t.Parallel()
	t.Run("status_exclusions", func(t *testing.T) {
		cases := []struct {
			name   string
			mutate func(*deliveryPollFixture)
		}{
			{name: "needs_input", mutate: func(f *deliveryPollFixture) { f.run.Status = "needs_input" }},
			{name: "running", mutate: func(f *deliveryPollFixture) { f.run.Status = "running" }},
			{name: "queued", mutate: func(f *deliveryPollFixture) { f.run.Status = "queued" }},
			{name: "succeeded", mutate: func(f *deliveryPollFixture) { f.run.Status = "succeeded" }},
			{name: "failed", mutate: func(f *deliveryPollFixture) { f.run.Status = "failed" }},
			{name: "canceled", mutate: func(f *deliveryPollFixture) { f.run.Status = "canceled" }},
			{name: "sem_pr", mutate: func(f *deliveryPollFixture) { f.run.PRURL = "" }},
			{name: "delivery_mode_local", mutate: func(f *deliveryPollFixture) { f.run.DeliveryMode = DeliveryModeLocal }},
			{name: "delivery_nil", mutate: func(f *deliveryPollFixture) { f.run.Delivery = nil }},
			{name: "manual_review_manual", mutate: func(f *deliveryPollFixture) {
				f.cfg.Delivery.Merge = MergeModeManual
				f.run.Delivery.Status = DeliveryStatusManualReview
			}},
			{name: "pr_review_manual", mutate: func(f *deliveryPollFixture) {
				f.cfg.Delivery.Merge = MergeModeManual
				f.run.Delivery.Status = DeliveryStatusPRReview
			}},
			{name: "pr_review_delegated", mutate: func(f *deliveryPollFixture) {
				f.run.Delivery.Status = DeliveryStatusPRReview
			}},
			{name: "manual_review_delegated", mutate: func(f *deliveryPollFixture) {
				f.run.Delivery.Status = DeliveryStatusManualReview
			}},
			{name: "auto_merge_delegated", mutate: func(f *deliveryPollFixture) {
				f.run.Delivery.Status = DeliveryStatusAutoMergeEnabled
			}},
			{name: "merged_prmerged", mutate: func(f *deliveryPollFixture) {
				f.run.PRMerged = true
				f.run.Delivery.Status = DeliveryStatusMerged
			}},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				f := newReconcileFixture(t, "run-reconcile-sel-"+tc.name, MergeModeDelegated, "conflict")
				f.stub.Status = prStatus{State: "MERGED", Mergeable: "UNKNOWN"}
				tc.mutate(f)
				if err := SaveRun(f.cfg, f.run); err != nil {
					t.Fatal(err)
				}
				result, err := f.pipeline.ReconcileMergedPR(context.Background(), f.run.ID)
				if err != nil {
					t.Fatalf("ReconcileMergedPR: %v", err)
				}
				if !result.Skipped || f.stub.ChecksCalls != 0 {
					t.Fatalf("resultado=%+v checks=%d; esperado skip sem consulta", result, f.stub.ChecksCalls)
				}
				loaded := f.reload(t)
				if loaded.Status != f.run.Status {
					t.Fatalf("status alterado: %q -> %q", f.run.Status, loaded.Status)
				}
				assertNoCompletionEvents(t, f.cfg.Root, f.run.ID)
			})
		}
	})

	t.Run("stack_mismerge", func(t *testing.T) {
		f := newReconcileFixture(t, "run-reconcile-stack-mismerge", MergeModeDelegated, "conflict")
		f.run.Stacked = true
		if err := SaveRun(f.cfg, f.run); err != nil {
			t.Fatal(err)
		}
		f.stub.Status = prStatus{State: "MERGED", Mergeable: "UNKNOWN", BaseRefName: "wrong-base"}
		result, err := f.pipeline.ReconcileMergedPR(context.Background(), f.run.ID)
		if err == nil || !errors.Is(err, ErrNeedsInput) {
			t.Fatalf("esperava ErrNeedsInput, got result=%+v err=%v", result, err)
		}
		loaded := f.reload(t)
		if loaded.Status != "needs_input" || !loaded.StackMismerged || loaded.PRMerged {
			t.Fatalf("run deveria ficar needs_input/mismerged: %+v", loaded)
		}
		counts := eventCounts(t, f.cfg.Root, f.run.ID)
		if counts["delivery.merged"] != 0 || counts["run.succeeded"] != 0 {
			t.Fatalf("não deveria concluir: %+v", counts)
		}
		beforeCalls := f.stub.ChecksCalls
		second, err := f.pipeline.ReconcileMergedPR(context.Background(), f.run.ID)
		if err != nil {
			t.Fatalf("segunda chamada: %v", err)
		}
		if !second.Skipped || f.stub.ChecksCalls != beforeCalls {
			t.Fatalf("segunda chamada deveria ser skipped sem Checks: %+v calls=%d", second, f.stub.ChecksCalls)
		}
	})

	t.Run("stack_mismerged_flag", func(t *testing.T) {
		f := newReconcileFixture(t, "run-reconcile-stack-flag", MergeModeDelegated, "conflict")
		f.run.StackMismerged = true
		if err := SaveRun(f.cfg, f.run); err != nil {
			t.Fatal(err)
		}
		f.stub.Status = prStatus{State: "MERGED", Mergeable: "UNKNOWN"}
		result, err := f.pipeline.ReconcileMergedPR(context.Background(), f.run.ID)
		if err == nil {
			t.Fatalf("finishDeliverySuccess deveria recusar StackMismerged: %+v", result)
		}
		loaded := f.reload(t)
		if loaded.Status != "paused" || loaded.Status == "succeeded" {
			t.Fatalf("run deveria permanecer paused: %+v", loaded)
		}
		counts := eventCounts(t, f.cfg.Root, f.run.ID)
		if counts["run.succeeded"] != 0 {
			t.Fatalf("run.succeeded não deveria ser emitido: %+v", counts)
		}
	})
}

func TestReconcileMergedPRIdempotentAndRestart(t *testing.T) {
	t.Parallel()
	f := newReconcileFixture(t, "run-reconcile-idem", MergeModeDelegated, "conflict")
	f.stub.Status = prStatus{State: "MERGED", Mergeable: "UNKNOWN"}
	if _, err := f.pipeline.ReconcileMergedPR(context.Background(), f.run.ID); err != nil {
		t.Fatalf("primeira chamada: %v", err)
	}
	counts := eventCounts(t, f.cfg.Root, f.run.ID)
	if counts["delivery.merged"] != 1 || counts["pr.merged"] != 1 || counts["run.succeeded"] != 1 || counts["writeback.done"] != 1 {
		t.Fatalf("eventos após primeira conclusão: %+v", counts)
	}
	callsAfterFirst := f.stub.ChecksCalls
	path := filepath.Join(f.cfg.RunsDir(), f.run.ID, "run.json")
	before, _ := os.ReadFile(path)

	second, err := f.pipeline.ReconcileMergedPR(context.Background(), f.run.ID)
	if err != nil {
		t.Fatalf("segunda chamada: %v", err)
	}
	if !second.Skipped || f.stub.ChecksCalls != callsAfterFirst {
		t.Fatalf("segunda chamada deveria ser skipped: %+v calls=%d", second, f.stub.ChecksCalls)
	}
	after, _ := os.ReadFile(path)
	if string(before) != string(after) {
		t.Fatalf("run.json alterado na segunda chamada")
	}
	countsAfter := eventCounts(t, f.cfg.Root, f.run.ID)
	if countsAfter["delivery.merged"] != 1 || countsAfter["pr.merged"] != 1 || countsAfter["run.succeeded"] != 1 || countsAfter["writeback.done"] != 1 {
		t.Fatalf("eventos duplicados na segunda chamada: %+v", countsAfter)
	}

	// Restart: novo Pipeline e store recarregados do disco.
	restarted := New(f.cfg)
	restarted.Telemetry = telemetry.NewRecorder()
	restarted.CheckProvider = f.stub
	restarted.Sources = netTestOpener{src: f.source}
	third, err := restarted.ReconcileMergedPR(context.Background(), f.run.ID)
	if err != nil {
		t.Fatalf("chamada após restart: %v", err)
	}
	if !third.Skipped || f.stub.ChecksCalls != callsAfterFirst {
		t.Fatalf("após restart deveria ser skipped: %+v calls=%d", third, f.stub.ChecksCalls)
	}
	if f.source.markDoneCount() != 1 {
		t.Fatalf("MarkDone chamado %d vez(es)", f.source.markDoneCount())
	}

	// Crash recovery: PRMerged + delivery.status=merged ainda paused conclui
	// pela passagem periódica sem consultar o PR.
	recovery := newReconcileFixture(t, "run-reconcile-recovery", MergeModeDelegated, DeliveryStatusMerged)
	recovery.run.PRMerged = true
	recovery.run.Delivery.MergedAt = time.Now().UTC()
	if err := SaveRun(recovery.cfg, recovery.run); err != nil {
		t.Fatal(err)
	}
	recovery.stub.StatusFn = func(context.Context, *RunState) (prStatus, error) {
		return prStatus{}, errors.New("a recuperação não deveria consultar o PR")
	}
	skipped, err := recovery.pipeline.ReconcileMergedPR(context.Background(), recovery.run.ID)
	if err != nil {
		t.Fatalf("ReconcileMergedPR recovery: %v", err)
	}
	if !skipped.Skipped || recovery.stub.ChecksCalls != 0 {
		t.Fatalf("varredura deveria ignorar recuperação: %+v calls=%d", skipped, recovery.stub.ChecksCalls)
	}
	poll, err := recovery.pipeline.PollDelivery(context.Background(), recovery.run.ID)
	if err != nil {
		t.Fatalf("PollDelivery recovery: %v", err)
	}
	if poll.Result != DeliveryPollMerged || !poll.Merged {
		t.Fatalf("resultado recovery = %+v", poll)
	}
	if recovery.stub.ChecksCalls != 0 || recovery.source.markDoneCount() != 1 {
		t.Fatalf("recovery calls=%d markDone=%d", recovery.stub.ChecksCalls, recovery.source.markDoneCount())
	}
	recCounts := eventCounts(t, recovery.cfg.Root, recovery.run.ID)
	if recCounts["delivery.merged"] != 0 || recCounts["pr.merged"] != 0 || recCounts["run.succeeded"] != 1 {
		t.Fatalf("recovery não deveria duplicar merge: %+v", recCounts)
	}
	if success := lastEvent(t, recovery.cfg.Root, recovery.run.ID, "run.succeeded"); !strings.Contains(success["reason"].(string), "delivery_poll_recovery") {
		t.Fatalf("reason = %v", success["reason"])
	}

	t.Run("auto_crash_recovery_queries_provider", func(t *testing.T) {
		f := newReconcileFixture(t, "run-reconcile-auto-recovery", MergeModeAuto, DeliveryStatusMerged)
		f.run.PRMerged = true
		f.run.Delivery.MergedAt = time.Now().UTC()
		if err := SaveRun(f.cfg, f.run); err != nil {
			t.Fatal(err)
		}
		f.stub.Status = prStatus{State: "MERGED", Mergeable: "UNKNOWN"}
		result, err := f.pipeline.ReconcileMergedPR(context.Background(), f.run.ID)
		if err != nil {
			t.Fatalf("ReconcileMergedPR recovery auto: %v", err)
		}
		if result.Result != DeliveryPollMerged || !result.Merged || f.stub.ChecksCalls != 1 {
			t.Fatalf("resultado=%+v checks=%d", result, f.stub.ChecksCalls)
		}
		loaded := f.reload(t)
		if loaded.Status != "succeeded" || f.source.markDoneCount() != 1 {
			t.Fatalf("run não concluída: %+v markDone=%d", loaded, f.source.markDoneCount())
		}
		second, err := f.pipeline.ReconcileMergedPR(context.Background(), f.run.ID)
		if err != nil {
			t.Fatalf("segunda chamada: %v", err)
		}
		if !second.Skipped || f.stub.ChecksCalls != 1 {
			t.Fatalf("segunda chamada deveria ser skipped: %+v calls=%d", second, f.stub.ChecksCalls)
		}
		recCounts := eventCounts(t, f.cfg.Root, f.run.ID)
		if recCounts["delivery.merged"] != 0 || recCounts["pr.merged"] != 0 || recCounts["run.succeeded"] != 1 {
			t.Fatalf("recuperação auto não deveria duplicar merge: %+v", recCounts)
		}
	})
}
