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
		{name: "waiting_ci", status: "waiting_ci", want: "poll"},
		{name: "conflict", status: "conflict", want: "reconcile"},
		{name: "resolving_conflict", status: "resolving_conflict", want: "poll"},
		{name: "remediating", status: "remediating", want: "poll"},
		{name: "merging", status: "merging", want: "poll"},
		{name: "open", status: pipeline.DeliveryStatusOpen, want: "reconcile"},
		{name: "empty", status: "", want: "reconcile"},
		{name: "merged_sem_prmerged", status: pipeline.DeliveryStatusMerged, want: "reconcile"},
		{name: "incompatible_manual_pr_review", mode: "manual", status: pipeline.DeliveryStatusPRReview, want: "poll"},
		{name: "incompatible_delegated_manual_review", status: pipeline.DeliveryStatusManualReview, want: "poll"},
		{name: "poll_manual_review_manual", mode: "manual", status: pipeline.DeliveryStatusManualReview, want: "poll"},
		{name: "poll_pr_review_delegated", status: pipeline.DeliveryStatusPRReview, want: "poll"},
		{name: "poll_awaiting_review_manual", mode: "manual", status: pipeline.DeliveryStatusAwaitingReview, want: "poll"},
		{name: "poll_awaiting_review_delegated", status: pipeline.DeliveryStatusAwaitingReview, want: "poll"},
		{name: "poll_auto_merge_delegated", status: pipeline.DeliveryStatusAutoMergeEnabled, want: "poll"},
		{name: "poll_merged_recovery", status: pipeline.DeliveryStatusMerged, want: "poll", mutate: func(_ *testing.T, _ *controlDeliveryFixture, run *pipeline.RunState) {
			run.PRMerged = true
		}},
		{name: "needs_input", status: "waiting_ci", want: "none", mutate: func(_ *testing.T, _ *controlDeliveryFixture, run *pipeline.RunState) {
			run.Status = "needs_input"
		}},
		{name: "running", status: "waiting_ci", want: "poll", mutate: func(_ *testing.T, _ *controlDeliveryFixture, run *pipeline.RunState) {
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
		{name: "merge_auto", merge: "auto", status: "waiting_ci", want: "reconcile"},
		{name: "auto_paused", merge: "auto", status: "paused", want: "reconcile"},
		{name: "auto_conflict", merge: "auto", status: "conflict", want: "reconcile"},
		{name: "auto_manual_review", merge: "auto", status: pipeline.DeliveryStatusManualReview, want: "reconcile"},
		{name: "auto_pr_review", merge: "auto", status: pipeline.DeliveryStatusPRReview, want: "reconcile"},
		{name: "auto_merge_enabled", merge: "auto", status: pipeline.DeliveryStatusAutoMergeEnabled, want: "reconcile"},
		{name: "auto_merged_sem_prmerged", merge: "auto", status: pipeline.DeliveryStatusMerged, want: "reconcile"},
		{name: "auto_merged_com_prmerged", merge: "auto", status: pipeline.DeliveryStatusMerged, want: "reconcile", mutate: func(_ *testing.T, _ *controlDeliveryFixture, run *pipeline.RunState) {
			run.PRMerged = true
		}},
		{name: "auto_needs_input", merge: "auto", status: "waiting_ci", want: "none", mutate: func(_ *testing.T, _ *controlDeliveryFixture, run *pipeline.RunState) {
			run.Status = "needs_input"
		}},
		{name: "auto_succeeded", merge: "auto", status: "waiting_ci", want: "none", mutate: func(_ *testing.T, _ *controlDeliveryFixture, run *pipeline.RunState) {
			run.Status = "succeeded"
		}},
		{name: "auto_failed", merge: "auto", status: "waiting_ci", want: "none", mutate: func(_ *testing.T, _ *controlDeliveryFixture, run *pipeline.RunState) {
			run.Status = "failed"
		}},
		{name: "auto_sem_pr", merge: "auto", status: "waiting_ci", want: "none", mutate: func(_ *testing.T, _ *controlDeliveryFixture, run *pipeline.RunState) {
			run.PRURL = ""
		}},
		{name: "auto_delivery_nil", merge: "auto", status: "waiting_ci", want: "none", mutate: func(_ *testing.T, _ *controlDeliveryFixture, run *pipeline.RunState) {
			run.Delivery = nil
		}},
		{name: "auto_mode_local", merge: "auto", status: "waiting_ci", want: "none", mutate: func(_ *testing.T, _ *controlDeliveryFixture, run *pipeline.RunState) {
			run.DeliveryMode = pipeline.DeliveryModeLocal
		}},
		{name: "auto_mode_none", merge: "auto", status: "waiting_ci", want: "none", mutate: func(_ *testing.T, _ *controlDeliveryFixture, run *pipeline.RunState) {
			run.DeliveryMode = pipeline.DeliveryModeNone
		}},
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
	seed := func(t *testing.T, runID, mode string) (*controlDeliveryFixture, *pipeline.RunState) {
		t.Helper()
		f := newControlDeliveryFixture(t, "pr", mode)
		run := f.seedPollRun(t, runID, func(_ *testing.T, _ *controlDeliveryFixture, run *pipeline.RunState) {
			run.Delivery.Status = "conflict"
		})
		return f, run
	}
	for _, mode := range []string{"delegated", "auto"} {
		t.Run("global_pause_"+mode, func(t *testing.T) {
			f, _ := seed(t, "run-reconcile-gate-pause-"+mode, mode)
			if err := pause.Set(f.cfg.DataDir(), "teste"); err != nil {
				t.Fatal(err)
			}
			if n, err := EnqueueDeliveryPolls(context.Background(), f.cfg, f.store, f.ops, time.Now()); err != nil || n != 0 {
				t.Fatalf("n=%d err=%v", n, err)
			}
		})
		t.Run("drain_"+mode, func(t *testing.T) {
			f, _ := seed(t, "run-reconcile-gate-drain-"+mode, mode)
			if err := draining.Write(f.cfg.DataDir(), draining.State{RequestedAt: time.Now().UTC()}); err != nil {
				t.Fatal(err)
			}
			if n, err := EnqueueDeliveryPolls(context.Background(), f.cfg, f.store, f.ops, time.Now()); err != nil || n != 0 {
				t.Fatalf("n=%d err=%v", n, err)
			}
		})
		t.Run("run_pause_marker_"+mode, func(t *testing.T) {
			f, run := seed(t, "run-reconcile-gate-marker-"+mode, mode)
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
		t.Run("hold_cache_"+mode, func(t *testing.T) {
			f, run := seed(t, "run-reconcile-gate-hold-cache-"+mode, mode)
			// Atualiza o cache no state/run para conter aiw:hold.
			loaded, err := pipeline.LoadRun(f.cfg, run.ID)
			if err != nil {
				t.Fatal(err)
			}
			loaded.Task.Labels = append(loaded.Task.Labels, source.HoldLabel)
			if err := pipeline.SaveRun(f.cfg, loaded); err != nil {
				t.Fatal(err)
			}
			if n, err := EnqueueDeliveryPolls(context.Background(), f.cfg, f.store, f.ops, time.Now()); err != nil || n != 0 {
				t.Fatalf("n=%d err=%v", n, err)
			}
		})
		t.Run("live_hold_"+mode, func(t *testing.T) {
			f, _ := seed(t, "run-reconcile-gate-hold-live-"+mode, mode)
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
		t.Run("fetch_error_uses_cache_"+mode, func(t *testing.T) {
			f, run := seed(t, "run-reconcile-gate-fetch-error-"+mode, mode)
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
}

func TestEnqueueDeliveryReconcileAutoNeverEnqueuesPeriodic(t *testing.T) {
	for _, status := range []string{
		pipeline.DeliveryStatusPRReview,
		pipeline.DeliveryStatusAutoMergeEnabled,
		pipeline.DeliveryStatusMerged,
		pipeline.DeliveryStatusOpen,
		pipeline.DeliveryStatusWaitingCI,
	} {
		t.Run(status, func(t *testing.T) {
			f := newControlDeliveryFixture(t, "pr", "auto")
			f.seedPollRun(t, "run-reconcile-auto-periodic-"+status, func(_ *testing.T, _ *controlDeliveryFixture, run *pipeline.RunState) {
				run.Delivery.Status = status
				if status == pipeline.DeliveryStatusMerged {
					run.PRMerged = true
				}
			})
			enqueued, err := EnqueueDeliveryPolls(context.Background(), f.cfg, f.store, f.ops, time.Now())
			if err != nil {
				t.Fatalf("EnqueueDeliveryPolls: %v", err)
			}
			operations, err := f.ops.List(0)
			if err != nil {
				t.Fatal(err)
			}
			if enqueued != 1 || len(operations) != 1 {
				t.Fatalf("enqueued=%d operations=%+v; esperado 1 reconcile", enqueued, operations)
			}
			if operations[0].Action != ActionDeliveryPoll || !isDeliveryReconcileOperation(&operations[0]) {
				t.Fatalf("auto enfileirou operação não-reconcile: %+v", operations[0])
			}
		})
	}
}

func TestEnqueueDeliveryReconcileAutoNoOrphanRecovery(t *testing.T) {
	f := newControlDeliveryFixture(t, "pr", "auto")
	run := f.seedPollRun(t, "run-reconcile-auto-orphan", func(_ *testing.T, _ *controlDeliveryFixture, run *pipeline.RunState) {
		run.Delivery.Status = "remediating"
	})
	if n, err := EnqueueDeliveryPolls(context.Background(), f.cfg, f.store, f.ops, time.Now()); err != nil || n != 1 {
		t.Fatalf("enqueued=%d err=%v", n, err)
	}
	loaded, err := pipeline.LoadRun(f.cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Delivery.Status != "remediating" {
		t.Fatalf("auto não deveria recuperar órfão no tick: status=%q", loaded.Delivery.Status)
	}

	delegated := newControlDeliveryFixture(t, "pr", "delegated")
	drun := delegated.seedPollRun(t, "run-reconcile-delegated-orphan", func(_ *testing.T, _ *controlDeliveryFixture, run *pipeline.RunState) {
		run.Delivery.Status = "remediating"
	})
	if _, err := EnqueueDeliveryPolls(context.Background(), delegated.cfg, delegated.store, delegated.ops, time.Now()); err != nil {
		t.Fatalf("EnqueueDeliveryPolls delegated: %v", err)
	}
	dloaded, err := pipeline.LoadRun(delegated.cfg, drun.ID)
	if err != nil {
		t.Fatal(err)
	}
	if dloaded.Delivery.Status == "remediating" {
		t.Fatalf("delegated deveria recuperar órfão no tick: status=%q", dloaded.Delivery.Status)
	}
}

func TestEnqueueDeliveryReconcileDedupeAndRetry(t *testing.T) {
	t.Run("interval_zero", func(t *testing.T) {
		for _, mode := range []string{"delegated", "auto"} {
			f := newControlDeliveryFixture(t, "pr", mode)
			f.seedPollRun(t, "run-reconcile-interval-zero-"+mode, func(_ *testing.T, _ *controlDeliveryFixture, run *pipeline.RunState) {
				run.Delivery.Status = "conflict"
			})
			zero := config.Duration(0)
			f.cfg.Delivery.PollInterval = &zero
			if n, err := EnqueueDeliveryPolls(context.Background(), f.cfg, f.store, f.ops, time.Now()); err != nil || n != 0 {
				t.Fatalf("%s: n=%d err=%v", mode, n, err)
			}
		}
	})
	t.Run("dedupe_and_reenqueue", func(t *testing.T) {
		for _, mode := range []string{"delegated", "auto"} {
			t.Run(mode, func(t *testing.T) {
				f := newControlDeliveryFixture(t, "pr", mode)
				run := f.seedPollRun(t, "run-reconcile-dedupe-"+mode, func(_ *testing.T, _ *controlDeliveryFixture, run *pipeline.RunState) {
					run.Delivery.Status = "conflict"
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
		}
	})
	t.Run("completed_run_not_reenqueued", func(t *testing.T) {
		for _, mode := range []string{"delegated", "auto"} {
			t.Run(mode, func(t *testing.T) {
				f := newControlDeliveryFixture(t, "pr", mode)
				run := f.seedPollRun(t, "run-reconcile-completed-race-"+mode, func(_ *testing.T, _ *controlDeliveryFixture, run *pipeline.RunState) {
					run.Delivery.Status = "conflict"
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
		}
	})
	t.Run("needs_input_and_pause_marker_between_ticks", func(t *testing.T) {
		for _, mode := range []string{"delegated", "auto"} {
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
				t.Run(tc.name+"_"+mode, func(t *testing.T) {
					f := newControlDeliveryFixture(t, "pr", mode)
					run := f.seedPollRun(t, "run-reconcile-race-"+tc.name+"-"+mode, func(_ *testing.T, _ *controlDeliveryFixture, run *pipeline.RunState) {
						run.Delivery.Status = "conflict"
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
		}
	})
}
