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

func TestEnqueueDeliveryReconcileMatrix(t *testing.T) {
	cases := []struct {
		name   string
		mode   string
		want   string
		merge  string
		status string
		mutate func(*testing.T, *controlDeliveryFixture, *pipeline.RunState)
	}{
		{name: "paused", status: "paused", want: "reconcile"},
		{name: "waiting_ci", status: "waiting_ci", want: "reconcile"},
		{name: "conflict", status: "conflict", want: "reconcile"},
		{name: "resolving_conflict", status: "resolving_conflict", want: "reconcile"},
		{name: "remediating", status: "remediating", want: "reconcile"},
		{name: "merging", status: "merging", want: "reconcile"},
		{name: "open", status: pipeline.DeliveryStatusOpen, want: "reconcile"},
		{name: "empty", status: "", want: "reconcile"},
		{name: "merged_sem_prmerged", status: pipeline.DeliveryStatusMerged, want: "reconcile"},
		{name: "incompatible_manual_pr_review", mode: "manual", status: pipeline.DeliveryStatusPRReview, want: "reconcile"},
		{name: "incompatible_delegated_manual_review", status: pipeline.DeliveryStatusManualReview, want: "reconcile"},
		{name: "poll_manual_review_manual", mode: "manual", status: pipeline.DeliveryStatusManualReview, want: "poll"},
		{name: "poll_pr_review_delegated", status: pipeline.DeliveryStatusPRReview, want: "poll"},
		{name: "poll_auto_merge_delegated", status: pipeline.DeliveryStatusAutoMergeEnabled, want: "poll"},
		{name: "poll_merged_recovery", status: pipeline.DeliveryStatusMerged, want: "poll", mutate: func(_ *testing.T, _ *controlDeliveryFixture, run *pipeline.RunState) {
			run.PRMerged = true
		}},
		{name: "needs_input", status: "waiting_ci", want: "none", mutate: func(_ *testing.T, _ *controlDeliveryFixture, run *pipeline.RunState) {
			run.Status = "needs_input"
		}},
		{name: "running", status: "waiting_ci", want: "none", mutate: func(_ *testing.T, _ *controlDeliveryFixture, run *pipeline.RunState) {
			run.Status = "running"
		}},
		{name: "succeeded", status: "waiting_ci", want: "none", mutate: func(_ *testing.T, _ *controlDeliveryFixture, run *pipeline.RunState) {
			run.Status = "succeeded"
		}},
		{name: "failed", status: "waiting_ci", want: "none", mutate: func(_ *testing.T, _ *controlDeliveryFixture, run *pipeline.RunState) {
			run.Status = "failed"
		}},
		{name: "canceled", status: "waiting_ci", want: "none", mutate: func(_ *testing.T, _ *controlDeliveryFixture, run *pipeline.RunState) {
			run.Status = "canceled"
		}},
		{name: "sem_pr", status: "waiting_ci", want: "none", mutate: func(_ *testing.T, _ *controlDeliveryFixture, run *pipeline.RunState) {
			run.PRURL = ""
		}},
		{name: "mode_local", status: "waiting_ci", want: "none", mutate: func(_ *testing.T, _ *controlDeliveryFixture, run *pipeline.RunState) {
			run.DeliveryMode = pipeline.DeliveryModeLocal
		}},
		{name: "mode_none", status: "waiting_ci", want: "none", mutate: func(_ *testing.T, _ *controlDeliveryFixture, run *pipeline.RunState) {
			run.DeliveryMode = pipeline.DeliveryModeNone
		}},
		{name: "delivery_nil", status: "waiting_ci", want: "none", mutate: func(_ *testing.T, _ *controlDeliveryFixture, run *pipeline.RunState) {
			run.Delivery = nil
		}},
		{name: "merge_auto", merge: "auto", status: "waiting_ci", want: "none"},
		{name: "merge_bogus", merge: "bogus", status: "waiting_ci", want: "none"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mode := "delegated"
			if tc.mode != "" {
				mode = tc.mode
			}
			f := newControlDeliveryFixture(t, "pr", mode)
			if tc.merge != "" {
				f.cfg.Delivery.Merge = tc.merge
			}
			next := time.Now().Add(10 * time.Minute).UTC()
			run := f.seedPollRun(t, "run-reconcile-"+tc.name, func(_ *testing.T, _ *controlDeliveryFixture, run *pipeline.RunState) {
				run.Delivery.Status = tc.status
				run.Delivery.NextPollAt = next
				if tc.mutate != nil {
					tc.mutate(t, f, run)
				}
			})
			// seedPollRun salva antes da mutação do label/callback? SaveRun ocorre
			// depois do mutate, então o estado final já está persistido.
			now := time.Date(2026, 12, 8, 15, 0, 0, 0, time.UTC)
			enqueued, err := EnqueueDeliveryPolls(context.Background(), f.cfg, f.store, f.ops, now)
			if err != nil {
				t.Fatalf("EnqueueDeliveryPolls: %v", err)
			}
			operations, listErr := f.ops.List(0)
			if listErr != nil {
				t.Fatal(listErr)
			}
			switch tc.want {
			case "none":
				if enqueued != 0 || len(operations) != 0 {
					t.Fatalf("enqueued=%d operations=%+v; esperado nenhum", enqueued, operations)
				}
			case "reconcile":
				if enqueued != 1 || len(operations) != 1 {
					t.Fatalf("enqueued=%d operations=%+v; esperado 1", enqueued, operations)
				}
				if operations[0].Action != ActionDeliveryPoll || !isDeliveryReconcileOperation(&operations[0]) || operations[0].Args["reconcile"] != deliveryReconcileMergedPR {
					t.Fatalf("operação inesperada: %+v", operations[0])
				}
				loaded, loadErr := pipeline.LoadRun(f.cfg, run.ID)
				if loadErr != nil {
					t.Fatal(loadErr)
				}
				if !loaded.Delivery.NextPollAt.Equal(next) {
					t.Fatalf("next_poll_at = %v, esperado preservado %v", loaded.Delivery.NextPollAt, next)
				}
			case "poll":
				if enqueued != 1 || len(operations) != 1 {
					t.Fatalf("enqueued=%d operations=%+v; esperado 1", enqueued, operations)
				}
				if operations[0].Action != ActionDeliveryPoll || isDeliveryReconcileOperation(&operations[0]) {
					t.Fatalf("passagem periódica deveria ser operação sem reconcile: %+v", operations[0])
				}
				loaded, loadErr := pipeline.LoadRun(f.cfg, run.ID)
				if loadErr != nil {
					t.Fatal(loadErr)
				}
				want := now.Add(f.cfg.Delivery.PollIntervalValue())
				if !loaded.Delivery.NextPollAt.Equal(want) {
					t.Fatalf("next_poll_at = %v, esperado %v", loaded.Delivery.NextPollAt, want)
				}
			}
		})
	}
}

func TestEnqueueDeliveryReconcileGates(t *testing.T) {
	seed := func(t *testing.T, runID string) (*controlDeliveryFixture, *pipeline.RunState) {
		t.Helper()
		f := newControlDeliveryFixture(t, "pr", "delegated")
		run := f.seedPollRun(t, runID, func(_ *testing.T, _ *controlDeliveryFixture, run *pipeline.RunState) {
			run.Delivery.Status = "waiting_ci"
		})
		return f, run
	}
	t.Run("global_pause", func(t *testing.T) {
		f, _ := seed(t, "run-reconcile-gate-pause")
		if err := pause.Set(f.cfg.DataDir(), "teste"); err != nil {
			t.Fatal(err)
		}
		if n, err := EnqueueDeliveryPolls(context.Background(), f.cfg, f.store, f.ops, time.Now()); err != nil || n != 0 {
			t.Fatalf("n=%d err=%v", n, err)
		}
	})
	t.Run("drain", func(t *testing.T) {
		f, _ := seed(t, "run-reconcile-gate-drain")
		if err := draining.Write(f.cfg.DataDir(), draining.State{RequestedAt: time.Now().UTC()}); err != nil {
			t.Fatal(err)
		}
		if n, err := EnqueueDeliveryPolls(context.Background(), f.cfg, f.store, f.ops, time.Now()); err != nil || n != 0 {
			t.Fatalf("n=%d err=%v", n, err)
		}
	})
	t.Run("run_pause_marker", func(t *testing.T) {
		f, run := seed(t, "run-reconcile-gate-marker")
		dir := filepath.Join(f.cfg.RunsDir(), run.ID)
		if err := os.WriteFile(filepath.Join(dir, pipeline.PauseMarker), []byte("pause\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if n, err := EnqueueDeliveryPolls(context.Background(), f.cfg, f.store, f.ops, time.Now()); err != nil || n != 0 {
			t.Fatalf("n=%d err=%v", n, err)
		}
		if _, err := os.Stat(filepath.Join(dir, pipeline.PauseMarker)); err != nil {
			t.Fatalf("marcador PAUSE removido: %v", err)
		}
	})
	t.Run("hold_cache", func(t *testing.T) {
		f, _ := seed(t, "run-reconcile-gate-hold-cache")
		// Atualiza o cache no state/run para conter aiw:hold.
		run, err := pipeline.LoadRun(f.cfg, "run-reconcile-gate-hold-cache")
		if err != nil {
			t.Fatal(err)
		}
		run.Task.Labels = append(run.Task.Labels, source.HoldLabel)
		if err := pipeline.SaveRun(f.cfg, run); err != nil {
			t.Fatal(err)
		}
		if n, err := EnqueueDeliveryPolls(context.Background(), f.cfg, f.store, f.ops, time.Now()); err != nil || n != 0 {
			t.Fatalf("n=%d err=%v", n, err)
		}
	})
	t.Run("live_hold", func(t *testing.T) {
		f, _ := seed(t, "run-reconcile-gate-hold-live")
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
		if n, err := EnqueueDeliveryPolls(context.Background(), f.cfg, f.store, f.ops, time.Now().UTC()); err != nil || n != 0 {
			t.Fatalf("n=%d err=%v", n, err)
		}
	})
	t.Run("fetch_error_uses_cache", func(t *testing.T) {
		f, run := seed(t, "run-reconcile-gate-fetch-error")
		// Fonte inválida/arquivo ausente: Fetch falha e cai só no cache.
		if err := os.Remove(filepath.Join(f.root, "tasks", "001.md")); err != nil {
			t.Fatal(err)
		}
		if n, err := EnqueueDeliveryPolls(context.Background(), f.cfg, f.store, f.ops, time.Now().UTC()); err != nil || n != 1 {
			t.Fatalf("n=%d err=%v", n, err)
		}
		operations, err := f.ops.List(0)
		if err != nil || len(operations) != 1 || !isDeliveryReconcileOperation(&operations[0]) || operations[0].RunID != run.ID {
			t.Fatalf("operations=%+v err=%v", operations, err)
		}
	})
}

func TestEnqueueDeliveryReconcileDedupeAndRetry(t *testing.T) {
	t.Run("interval_zero", func(t *testing.T) {
		f := newControlDeliveryFixture(t, "pr", "delegated")
		f.seedPollRun(t, "run-reconcile-interval-zero", func(_ *testing.T, _ *controlDeliveryFixture, run *pipeline.RunState) {
			run.Delivery.Status = "waiting_ci"
		})
		zero := config.Duration(0)
		f.cfg.Delivery.PollInterval = &zero
		if n, err := EnqueueDeliveryPolls(context.Background(), f.cfg, f.store, f.ops, time.Now()); err != nil || n != 0 {
			t.Fatalf("n=%d err=%v", n, err)
		}
	})
	t.Run("dedupe_and_reenqueue", func(t *testing.T) {
		f := newControlDeliveryFixture(t, "pr", "delegated")
		run := f.seedPollRun(t, "run-reconcile-dedupe", func(_ *testing.T, _ *controlDeliveryFixture, run *pipeline.RunState) {
			run.Delivery.Status = "waiting_ci"
		})
		now := time.Now().UTC()
		if n, err := EnqueueDeliveryPolls(context.Background(), f.cfg, f.store, f.ops, now); err != nil || n != 1 {
			t.Fatalf("primeiro tick: n=%d err=%v", n, err)
		}
		if n, err := EnqueueDeliveryPolls(context.Background(), f.cfg, f.store, f.ops, now.Add(time.Minute)); err != nil || n != 0 {
			t.Fatalf("segundo tick: n=%d err=%v", n, err)
		}
		op, err := f.ops.ClaimNext()
		if err != nil || op == nil {
			t.Fatalf("claim: %+v err=%v", op, err)
		}
		if err := f.ops.Finish(op.ID, StatusSucceeded, map[string]any{"status": "paused", "result": pipeline.DeliveryReconcileOpen}, ""); err != nil {
			t.Fatal(err)
		}
		if n, err := EnqueueDeliveryPolls(context.Background(), f.cfg, f.store, f.ops, now.Add(2*time.Minute)); err != nil || n != 1 {
			t.Fatalf("após OPEN novo tick deveria enfileirar: n=%d err=%v", n, err)
		}
		operations, err := f.ops.List(0)
		if err != nil {
			t.Fatal(err)
		}
		var queued *Operation
		for i := range operations {
			if operations[i].Status == StatusQueued {
				queued = &operations[i]
			}
		}
		if queued == nil || queued.RunID != run.ID || !isDeliveryReconcileOperation(queued) {
			t.Fatalf("operação enfileirada = %+v", operations)
		}
		claimed, err := f.ops.ClaimNext()
		if err != nil || claimed == nil {
			t.Fatalf("claim 2: %+v err=%v", claimed, err)
		}
		if err := f.ops.Finish(claimed.ID, StatusFailed, map[string]any{"result": pipeline.DeliveryPollError}, "falha transitória"); err != nil {
			t.Fatal(err)
		}
		if n, err := EnqueueDeliveryPolls(context.Background(), f.cfg, f.store, f.ops, now.Add(3*time.Minute)); err != nil || n != 1 {
			t.Fatalf("após erro novo tick deveria enfileirar: n=%d err=%v", n, err)
		}
	})
	t.Run("completed_run_not_reenqueued", func(t *testing.T) {
		f := newControlDeliveryFixture(t, "pr", "delegated")
		run := f.seedPollRun(t, "run-reconcile-completed-race", func(_ *testing.T, _ *controlDeliveryFixture, run *pipeline.RunState) {
			run.Delivery.Status = "waiting_ci"
		})
		now := time.Now().UTC()
		if n, err := EnqueueDeliveryPolls(context.Background(), f.cfg, f.store, f.ops, now); err != nil || n != 1 {
			t.Fatalf("enqueue: n=%d err=%v", n, err)
		}
		op, err := f.ops.ClaimNext()
		if err != nil || op == nil {
			t.Fatalf("claim: %+v err=%v", op, err)
		}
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
		if err := f.ops.Finish(op.ID, StatusSucceeded, nil, ""); err != nil {
			t.Fatal(err)
		}
		if n, err := EnqueueDeliveryPolls(context.Background(), f.cfg, f.store, f.ops, now.Add(time.Minute)); err != nil || n != 0 {
			t.Fatalf("run concluída não deveria reenfileirar: n=%d err=%v", n, err)
		}
		loaded, err := pipeline.LoadRun(f.cfg, run.ID)
		if err != nil {
			t.Fatal(err)
		}
		if loaded.Status != "succeeded" || !loaded.PRMerged || loaded.Delivery.Status != pipeline.DeliveryStatusMerged || !loaded.Delivery.NextPollAt.IsZero() {
			t.Fatalf("run.json regrediu: %+v %+v", loaded, loaded.Delivery)
		}
	})
	t.Run("needs_input_and_pause_marker_between_ticks", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			mutate func(*testing.T, *controlDeliveryFixture, *pipeline.RunState)
		}{
			{name: "needs_input", mutate: func(_ *testing.T, _ *controlDeliveryFixture, run *pipeline.RunState) {
				run.Status = "needs_input"
			}},
			{name: "pause_marker", mutate: func(t *testing.T, f *controlDeliveryFixture, run *pipeline.RunState) {
				if err := os.WriteFile(filepath.Join(f.cfg.RunsDir(), run.ID, pipeline.PauseMarker), []byte("pause\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				f := newControlDeliveryFixture(t, "pr", "delegated")
				run := f.seedPollRun(t, "run-reconcile-race-"+tc.name, func(_ *testing.T, _ *controlDeliveryFixture, run *pipeline.RunState) {
					run.Delivery.Status = "waiting_ci"
				})
				if n, err := EnqueueDeliveryPolls(context.Background(), f.cfg, f.store, f.ops, time.Now()); err != nil || n != 1 {
					t.Fatalf("enqueue: n=%d err=%v", n, err)
				}
				op, err := f.ops.ClaimNext()
				if err != nil || op == nil {
					t.Fatalf("claim: %+v err=%v", op, err)
				}
				current, err := pipeline.LoadRun(f.cfg, run.ID)
				if err != nil {
					t.Fatal(err)
				}
				tc.mutate(t, f, current)
				if err := pipeline.SaveRun(f.cfg, current); err != nil {
					t.Fatal(err)
				}
				if err := f.ops.Finish(op.ID, StatusSucceeded, nil, ""); err != nil {
					t.Fatal(err)
				}
				if n, err := EnqueueDeliveryPolls(context.Background(), f.cfg, f.store, f.ops, time.Now().Add(time.Minute)); err != nil || n != 0 {
					t.Fatalf("n=%d err=%v; esperado 0", n, err)
				}
			})
		}
	})
}
