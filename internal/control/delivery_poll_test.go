package control

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/draining"
	"github.com/donwellus/aiw/internal/pause"
	"github.com/donwellus/aiw/internal/pipeline"
	"github.com/donwellus/aiw/internal/source"
)

func (f *controlDeliveryFixture) seedPollRun(t *testing.T, runID string, mutate func(*testing.T, *controlDeliveryFixture, *pipeline.RunState)) *pipeline.RunState {
	t.Helper()
	task, ref := f.loadTask(t)
	now := time.Now().UTC()
	run := &pipeline.RunState{
		ID:               runID,
		Task:             *task,
		Source:           task.Source,
		Ref:              ref,
		Repo:             f.repo,
		Branch:           "aiw/" + runID,
		Status:           "paused",
		Stage:            "deliver",
		DeliveryMode:     pipeline.DeliveryModePR,
		CodebaseRemote:   "origin",
		CodebaseProvider: "github",
		PRURL:            "https://github.com/owner/repo/pull/9",
		Delivery: &pipeline.DeliveryState{
			Provider: "github",
			Kind:     "pull_request",
			URL:      "https://github.com/owner/repo/pull/9",
			Branch:   "aiw/" + runID,
			Status:   pipeline.DeliveryStatusAwaitingReview,
		},
		Gates:     map[string]string{"spec": "approved", "plan": "approved"},
		Artifacts: map[string]string{},
		CreatedAt: now,
		UpdatedAt: now,
	}
	if mutate != nil {
		mutate(t, f, run)
	}
	if err := pipeline.SaveRun(f.cfg, run); err != nil {
		t.Fatal(err)
	}
	f.saveStoreRecord(t, task, ref, runID)
	return run
}

func TestEnqueueDeliveryPollsMatrix(t *testing.T) {
	cases := []struct {
		name      string
		eligible  bool
		reconcile bool
		mutate    func(*testing.T, *controlDeliveryFixture, *pipeline.RunState)
	}{
		{name: "awaiting_review", eligible: true},
		{name: "legacy_pr_review", eligible: true, mutate: func(_ *testing.T, _ *controlDeliveryFixture, run *pipeline.RunState) {
			run.Delivery.Status = pipeline.DeliveryStatusPRReview
		}},
		{name: "auto_merge_enabled", eligible: true, mutate: func(_ *testing.T, _ *controlDeliveryFixture, run *pipeline.RunState) {
			run.Delivery.Status = pipeline.DeliveryStatusAutoMergeEnabled
		}},
		{name: "merged_recovery", eligible: true, mutate: func(_ *testing.T, _ *controlDeliveryFixture, run *pipeline.RunState) {
			run.PRMerged = true
			run.Delivery.Status = pipeline.DeliveryStatusMerged
		}},
		{name: "legacy_mode", eligible: true, mutate: func(_ *testing.T, _ *controlDeliveryFixture, run *pipeline.RunState) {
			run.DeliveryMode = ""
			run.Delivery.Kind = "pull_request"
		}},
		{name: "manual_review_manual", eligible: true, mutate: func(_ *testing.T, f *controlDeliveryFixture, run *pipeline.RunState) {
			f.cfg.Delivery.Merge = "manual"
			run.Delivery.Status = pipeline.DeliveryStatusManualReview
		}},
		{name: "manual_review_manual_upper", eligible: true, mutate: func(_ *testing.T, f *controlDeliveryFixture, run *pipeline.RunState) {
			f.cfg.Delivery.Merge = " MANUAL "
			run.Delivery.Status = pipeline.DeliveryStatusManualReview
		}},
		{name: "merged_recovery_manual", eligible: true, mutate: func(_ *testing.T, f *controlDeliveryFixture, run *pipeline.RunState) {
			f.cfg.Delivery.Merge = "manual"
			run.PRMerged = true
			run.Delivery.Status = pipeline.DeliveryStatusMerged
		}},
		{name: "legacy_mode_manual", eligible: true, mutate: func(_ *testing.T, f *controlDeliveryFixture, run *pipeline.RunState) {
			f.cfg.Delivery.Merge = "manual"
			run.DeliveryMode = ""
			run.Delivery.Kind = "pull_request"
			run.Delivery.Status = pipeline.DeliveryStatusManualReview
		}},
		{name: "awaiting_review_manual", eligible: true, mutate: func(_ *testing.T, f *controlDeliveryFixture, _ *pipeline.RunState) {
			f.cfg.Delivery.Merge = "manual"
		}},
		{name: "pr_review_manual", eligible: true, mutate: func(_ *testing.T, f *controlDeliveryFixture, run *pipeline.RunState) {
			f.cfg.Delivery.Merge = "manual"
			run.Delivery.Status = pipeline.DeliveryStatusPRReview
		}},
		{name: "manual_review_delegated", eligible: true, mutate: func(_ *testing.T, _ *controlDeliveryFixture, run *pipeline.RunState) {
			run.Delivery.Status = pipeline.DeliveryStatusManualReview
		}},
		{name: "manual_review_auto", eligible: true, reconcile: true, mutate: func(_ *testing.T, f *controlDeliveryFixture, run *pipeline.RunState) {
			f.cfg.Delivery.Merge = "auto"
			run.Delivery.Status = pipeline.DeliveryStatusManualReview
		}},
		{name: "merged_recovery_auto", eligible: true, reconcile: true, mutate: func(_ *testing.T, f *controlDeliveryFixture, run *pipeline.RunState) {
			f.cfg.Delivery.Merge = "auto"
			run.PRMerged = true
			run.Delivery.Status = pipeline.DeliveryStatusMerged
		}},
		{name: "manual_review_bogus", mutate: func(_ *testing.T, f *controlDeliveryFixture, run *pipeline.RunState) {
			f.cfg.Delivery.Merge = "bogus"
			run.Delivery.Status = pipeline.DeliveryStatusManualReview
		}},
		{name: "merge_bogus", mutate: func(_ *testing.T, f *controlDeliveryFixture, _ *pipeline.RunState) { f.cfg.Delivery.Merge = "bogus" }},
		{name: "local_manual_review_manual", mutate: func(_ *testing.T, f *controlDeliveryFixture, run *pipeline.RunState) {
			f.cfg.Delivery.Merge = "manual"
			run.DeliveryMode = pipeline.DeliveryModeLocal
			run.Delivery.Status = pipeline.DeliveryStatusManualReview
		}},
		{name: "merge_manual", eligible: true, mutate: func(_ *testing.T, f *controlDeliveryFixture, _ *pipeline.RunState) { f.cfg.Delivery.Merge = "manual" }},
		{name: "merge_auto", eligible: true, reconcile: true, mutate: func(_ *testing.T, f *controlDeliveryFixture, _ *pipeline.RunState) { f.cfg.Delivery.Merge = "auto" }},
		{name: "merge_auto_paused", eligible: true, reconcile: true, mutate: func(_ *testing.T, f *controlDeliveryFixture, run *pipeline.RunState) {
			f.cfg.Delivery.Merge = "auto"
			run.Delivery.Status = "paused"
		}},
		{name: "merge_auto_needs_input", mutate: func(_ *testing.T, f *controlDeliveryFixture, run *pipeline.RunState) {
			f.cfg.Delivery.Merge = "auto"
			run.Status = "needs_input"
		}},
		{name: "needs_input", mutate: func(_ *testing.T, _ *controlDeliveryFixture, run *pipeline.RunState) { run.Status = "needs_input" }},
		{name: "needs_input_manual", mutate: func(_ *testing.T, f *controlDeliveryFixture, run *pipeline.RunState) {
			f.cfg.Delivery.Merge = "manual"
			run.Delivery.Status = pipeline.DeliveryStatusManualReview
			run.Status = "needs_input"
		}},
		{name: "succeeded", mutate: func(_ *testing.T, _ *controlDeliveryFixture, run *pipeline.RunState) { run.Status = "succeeded" }},
		{name: "failed", mutate: func(_ *testing.T, _ *controlDeliveryFixture, run *pipeline.RunState) { run.Status = "failed" }},
		{name: "canceled", mutate: func(_ *testing.T, _ *controlDeliveryFixture, run *pipeline.RunState) { run.Status = "canceled" }},
		{name: "delivery_nil", mutate: func(_ *testing.T, _ *controlDeliveryFixture, run *pipeline.RunState) { run.Delivery = nil }},
		{name: "pr_empty", mutate: func(_ *testing.T, _ *controlDeliveryFixture, run *pipeline.RunState) { run.PRURL = "" }},
		{name: "mode_local", mutate: func(_ *testing.T, _ *controlDeliveryFixture, run *pipeline.RunState) {
			run.DeliveryMode = pipeline.DeliveryModeLocal
		}},
		{name: "delivery_open", eligible: true, reconcile: true, mutate: func(_ *testing.T, _ *controlDeliveryFixture, run *pipeline.RunState) {
			run.Delivery.Status = pipeline.DeliveryStatusOpen
		}},
		{name: "pause_marker", mutate: func(t *testing.T, f *controlDeliveryFixture, run *pipeline.RunState) {
			dir := filepath.Join(f.cfg.RunsDir(), run.ID)
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, pipeline.PauseMarker), []byte("pause\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "pause_marker_manual", mutate: func(t *testing.T, f *controlDeliveryFixture, run *pipeline.RunState) {
			f.cfg.Delivery.Merge = "manual"
			run.Delivery.Status = pipeline.DeliveryStatusManualReview
			dir := filepath.Join(f.cfg.RunsDir(), run.ID)
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, pipeline.PauseMarker), []byte("pause\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "hold_cache", mutate: func(_ *testing.T, _ *controlDeliveryFixture, run *pipeline.RunState) {
			run.Task.Labels = append(run.Task.Labels, source.HoldLabel)
		}},
		{name: "hold_cache_manual", mutate: func(_ *testing.T, f *controlDeliveryFixture, run *pipeline.RunState) {
			f.cfg.Delivery.Merge = "manual"
			run.Delivery.Status = pipeline.DeliveryStatusManualReview
			run.Task.Labels = append(run.Task.Labels, source.HoldLabel)
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newControlDeliveryFixture(t, "pr", "delegated")
			run := f.seedPollRun(t, "run-poll-"+tc.name, func(_ *testing.T, f2 *controlDeliveryFixture, run *pipeline.RunState) {
				if tc.mutate != nil {
					tc.mutate(t, f2, run)
				}
			})
			now := time.Date(2026, 12, 8, 15, 0, 0, 0, time.UTC)
			enqueued, err := EnqueueDeliveryPolls(context.Background(), f.cfg, f.store, f.ops, now)
			if err != nil {
				t.Fatalf("EnqueueDeliveryPolls: %v", err)
			}
			operations, listErr := f.ops.List(0)
			if listErr != nil {
				t.Fatal(listErr)
			}
			if tc.eligible {
				if enqueued != 1 || len(operations) != 1 {
					t.Fatalf("enqueued=%d operations=%+v; esperado 1", enqueued, operations)
				}
				loaded, loadErr := pipeline.LoadRun(f.cfg, run.ID)
				if loadErr != nil {
					t.Fatal(loadErr)
				}
				if tc.reconcile {
					if operations[0].Args["reconcile"] != "merged_pr" || isDeliveryReconcileOperation(&operations[0]) == false {
						t.Fatalf("args = %+v; esperado reconcile=merged_pr", operations[0].Args)
					}
					if !loaded.Delivery.NextPollAt.IsZero() {
						t.Fatalf("reconciliação não deveria gravar next_poll_at: %v", loaded.Delivery.NextPollAt)
					}
					return
				}
				if isDeliveryReconcileOperation(&operations[0]) {
					t.Fatalf("passagem periódica não deveria marcar reconcile: %+v", operations[0].Args)
				}
				want := now.Add(f.cfg.Delivery.PollIntervalValue())
				if !loaded.Delivery.NextPollAt.Equal(want) {
					t.Fatalf("next_poll_at = %v, esperado %v", loaded.Delivery.NextPollAt, want)
				}
				return
			}
			if enqueued != 0 || len(operations) != 0 {
				t.Fatalf("enqueued=%d operations=%+v; esperado nenhum", enqueued, operations)
			}
		})
	}
}

func TestEnqueueDeliveryPollsLiveHold(t *testing.T) {
	f := newControlDeliveryFixture(t, "pr", "delegated")
	f.seedPollRun(t, "run-poll-live-hold", nil)
	writeControlFile(t, filepath.Join(f.root, "tasks", "001.md"), `---
id: 001
title: Tarefa de controle
repo: ./demo
labels: ["aiw", "aiw:hold"]
acceptance:
  - O pipeline executa de ponta a ponta.
---
Implemente algo simples para validar o pipeline.
`)
	enqueued, err := EnqueueDeliveryPolls(context.Background(), f.cfg, f.store, f.ops, time.Now().UTC())
	if err != nil {
		t.Fatalf("EnqueueDeliveryPolls: %v", err)
	}
	if enqueued != 0 {
		t.Fatalf("hold ao vivo deveria pular; enqueued=%d", enqueued)
	}
}

func TestEnqueueDeliveryPollsGlobalPauseDrainAndInterval(t *testing.T) {
	t.Run("global_pause", func(t *testing.T) {
		f := newControlDeliveryFixture(t, "pr", "delegated")
		f.seedPollRun(t, "run-poll-global-pause", nil)
		if err := pause.Set(f.cfg.DataDir(), "teste"); err != nil {
			t.Fatal(err)
		}
		if enqueued, err := EnqueueDeliveryPolls(context.Background(), f.cfg, f.store, f.ops, time.Now()); err != nil || enqueued != 0 {
			t.Fatalf("enqueued=%d err=%v", enqueued, err)
		}
	})
	t.Run("drain", func(t *testing.T) {
		f := newControlDeliveryFixture(t, "pr", "delegated")
		f.seedPollRun(t, "run-poll-drain", nil)
		if err := draining.Write(f.cfg.DataDir(), draining.State{RequestedAt: time.Now().UTC()}); err != nil {
			t.Fatal(err)
		}
		if enqueued, err := EnqueueDeliveryPolls(context.Background(), f.cfg, f.store, f.ops, time.Now()); err != nil || enqueued != 0 {
			t.Fatalf("enqueued=%d err=%v", enqueued, err)
		}
	})
	t.Run("interval_zero", func(t *testing.T) {
		f := newControlDeliveryFixture(t, "pr", "delegated")
		f.seedPollRun(t, "run-poll-interval-zero", nil)
		zero := config.Duration(0)
		f.cfg.Delivery.PollInterval = &zero
		if enqueued, err := EnqueueDeliveryPolls(context.Background(), f.cfg, f.store, f.ops, time.Now()); err != nil || enqueued != 0 {
			t.Fatalf("enqueued=%d err=%v", enqueued, err)
		}
	})
	t.Run("record_not_paused", func(t *testing.T) {
		f := newControlDeliveryFixture(t, "pr", "delegated")
		run := f.seedPollRun(t, "run-poll-record-status", nil)
		record, found := f.store.FindByRunID(run.ID)
		if !found {
			t.Fatal("registro ausente")
		}
		record.Status = "needs_approval"
		if err := f.store.Put(record); err != nil {
			t.Fatal(err)
		}
		if enqueued, err := EnqueueDeliveryPolls(context.Background(), f.cfg, f.store, f.ops, time.Now()); err != nil || enqueued != 0 {
			t.Fatalf("enqueued=%d err=%v", enqueued, err)
		}
	})
}

func TestEnqueueDeliveryPollsDeduplicates(t *testing.T) {
	f := newControlDeliveryFixture(t, "pr", "delegated")
	f.seedPollRun(t, "run-poll-dedupe", nil)
	now := time.Now().UTC()
	if enqueued, err := EnqueueDeliveryPolls(context.Background(), f.cfg, f.store, f.ops, now); err != nil || enqueued != 1 {
		t.Fatalf("primeiro tick: %d %v", enqueued, err)
	}
	if enqueued, err := EnqueueDeliveryPolls(context.Background(), f.cfg, f.store, f.ops, now.Add(time.Minute)); err != nil || enqueued != 0 {
		t.Fatalf("segundo tick: %d %v", enqueued, err)
	}
	operations, err := f.ops.List(0)
	if err != nil || len(operations) != 1 {
		t.Fatalf("operações = %+v %v", operations, err)
	}
}

func TestEnqueueDeliveryPollsDoesNotOverwriteCompletedRun(t *testing.T) {
	f := newControlDeliveryFixture(t, "pr", "delegated")
	run := f.seedPollRun(t, "run-poll-completed-race", nil)
	now := time.Now().UTC()
	if enqueued, err := EnqueueDeliveryPolls(context.Background(), f.cfg, f.store, f.ops, now); err != nil || enqueued != 1 {
		t.Fatalf("enqueue: %d %v", enqueued, err)
	}
	operation, err := f.ops.ClaimNext()
	if err != nil || operation == nil {
		t.Fatalf("claim: %+v %v", operation, err)
	}
	// Simula a passagem concluindo imediatamente após o claim.
	completed, err := pipeline.LoadRun(f.cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	completed.Status = "succeeded"
	completed.PRMerged = true
	completed.Delivery.Status = pipeline.DeliveryStatusMerged
	completed.Delivery.NextPollAt = time.Time{}
	if err := pipeline.SaveRun(f.cfg, completed); err != nil {
		t.Fatal(err)
	}
	if err := f.ops.Finish(operation.ID, StatusSucceeded, nil, ""); err != nil {
		t.Fatal(err)
	}
	// O state.Store ainda diz paused; a nova varredura não pode regravar a run
	// como paused nem zerar a conclusão.
	enqueued, err := EnqueueDeliveryPolls(context.Background(), f.cfg, f.store, f.ops, now.Add(time.Minute))
	if err != nil {
		t.Fatalf("segunda varredura: %v", err)
	}
	if enqueued != 0 {
		t.Fatalf("run concluída não deveria ser enfileirada: %d", enqueued)
	}
	loaded, err := pipeline.LoadRun(f.cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Status != "succeeded" || !loaded.PRMerged || loaded.Delivery.Status != pipeline.DeliveryStatusMerged {
		t.Fatalf("run.json regrediu: %+v %+v", loaded, loaded.Delivery)
	}
	if !loaded.Delivery.NextPollAt.IsZero() {
		t.Fatalf("next_poll_at regravado: %v", loaded.Delivery.NextPollAt)
	}
}

func seedManualPollRun(t *testing.T, f *controlDeliveryFixture, runID string) *pipeline.RunState {
	t.Helper()
	task, ref := f.loadTask(t)
	now := time.Now().UTC()
	run := &pipeline.RunState{
		ID:               runID,
		Task:             *task,
		Source:           task.Source,
		Ref:              ref,
		Repo:             f.repo,
		Branch:           "aiw/" + runID,
		Status:           "paused",
		Stage:            "deliver",
		DeliveryMode:     pipeline.DeliveryModePR,
		CodebaseRemote:   "origin",
		CodebaseProvider: "github",
		PRURL:            "https://github.com/owner/repo/pull/10",
		Delivery: &pipeline.DeliveryState{
			Provider: "github",
			Kind:     "pull_request",
			URL:      "https://github.com/owner/repo/pull/10",
			Branch:   "aiw/" + runID,
			Status:   pipeline.DeliveryStatusManualReview,
		},
		Gates:     map[string]string{"spec": "approved", "plan": "approved"},
		Artifacts: map[string]string{},
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := pipeline.SaveRun(f.cfg, run); err != nil {
		t.Fatal(err)
	}
	f.saveStoreRecord(t, task, ref, runID)
	return run
}

func TestEnqueueDeliveryPollsManualGates(t *testing.T) {
	t.Run("global_pause", func(t *testing.T) {
		f := newControlDeliveryFixture(t, "pr", "manual")
		seedManualPollRun(t, f, "run-poll-manual-global-pause")
		if err := pause.Set(f.cfg.DataDir(), "teste"); err != nil {
			t.Fatal(err)
		}
		if enqueued, err := EnqueueDeliveryPolls(context.Background(), f.cfg, f.store, f.ops, time.Now()); err != nil || enqueued != 0 {
			t.Fatalf("enqueued=%d err=%v", enqueued, err)
		}
	})
	t.Run("drain", func(t *testing.T) {
		f := newControlDeliveryFixture(t, "pr", "manual")
		seedManualPollRun(t, f, "run-poll-manual-drain")
		if err := draining.Write(f.cfg.DataDir(), draining.State{RequestedAt: time.Now().UTC()}); err != nil {
			t.Fatal(err)
		}
		if enqueued, err := EnqueueDeliveryPolls(context.Background(), f.cfg, f.store, f.ops, time.Now()); err != nil || enqueued != 0 {
			t.Fatalf("enqueued=%d err=%v", enqueued, err)
		}
	})
	for _, mode := range []string{"manual", "delegated"} {
		t.Run("interval_zero_"+mode, func(t *testing.T) {
			f := newControlDeliveryFixture(t, "pr", mode)
			if mode == "manual" {
				seedManualPollRun(t, f, "run-poll-"+mode+"-interval-zero")
			} else {
				f.seedPollRun(t, "run-poll-"+mode+"-interval-zero", nil)
			}
			zero := config.Duration(0)
			f.cfg.Delivery.PollInterval = &zero
			if enqueued, err := EnqueueDeliveryPolls(context.Background(), f.cfg, f.store, f.ops, time.Now()); err != nil || enqueued != 0 {
				t.Fatalf("enqueued=%d err=%v", enqueued, err)
			}
		})
	}
	for _, mode := range []string{"manual", "delegated"} {
		t.Run("deduplicates_"+mode, func(t *testing.T) {
			f := newControlDeliveryFixture(t, "pr", mode)
			if mode == "manual" {
				seedManualPollRun(t, f, "run-poll-"+mode+"-dedupe")
			} else {
				f.seedPollRun(t, "run-poll-"+mode+"-dedupe", nil)
			}
			now := time.Now().UTC()
			if enqueued, err := EnqueueDeliveryPolls(context.Background(), f.cfg, f.store, f.ops, now); err != nil || enqueued != 1 {
				t.Fatalf("primeiro tick: %d %v", enqueued, err)
			}
			if enqueued, err := EnqueueDeliveryPolls(context.Background(), f.cfg, f.store, f.ops, now.Add(time.Minute)); err != nil || enqueued != 0 {
				t.Fatalf("segundo tick: %d %v", enqueued, err)
			}
			operations, err := f.ops.List(0)
			if err != nil || len(operations) != 1 {
				t.Fatalf("operações = %+v %v", operations, err)
			}
		})
	}
	t.Run("live_hold_manual", func(t *testing.T) {
		f := newControlDeliveryFixture(t, "pr", "manual")
		seedManualPollRun(t, f, "run-poll-manual-live-hold")
		writeControlFile(t, filepath.Join(f.root, "tasks", "001.md"), `---
id: 001
title: Tarefa de controle
repo: ./demo
labels: ["aiw", "aiw:hold"]
acceptance:
  - O pipeline executa de ponta a ponta.
---
Implemente algo simples para validar o pipeline.
`)
		enqueued, err := EnqueueDeliveryPolls(context.Background(), f.cfg, f.store, f.ops, time.Now().UTC())
		if err != nil {
			t.Fatalf("EnqueueDeliveryPolls: %v", err)
		}
		if enqueued != 0 {
			t.Fatalf("hold ao vivo deveria pular; enqueued=%d", enqueued)
		}
	})
}
