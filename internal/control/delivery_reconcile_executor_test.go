package control

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/pipeline"
)

func TestControlDeliveryReconcileDispatch(t *testing.T) {
	cases := []struct {
		name        string
		merge       string
		result      *pipeline.DeliveryPollResult
		runErr      error
		saveSuccess bool
		wantStatus  string
		wantResult  string
		wantCleanup bool
	}{
		{
			name:  "auto_merged",
			merge: "auto",
			result: &pipeline.DeliveryPollResult{
				Result:         pipeline.DeliveryPollMerged,
				Reason:         "PR mergeado pelo host",
				RunStatus:      "succeeded",
				DeliveryStatus: pipeline.DeliveryStatusMerged,
				Merged:         true,
			},
			saveSuccess: true,
			wantStatus:  StatusSucceeded,
			wantResult:  pipeline.DeliveryPollMerged,
			wantCleanup: true,
		},
		{
			name:  "auto_open",
			merge: "auto",
			result: &pipeline.DeliveryPollResult{
				Result:         pipeline.DeliveryReconcileOpen,
				Reason:         "PR aberto (OPEN)",
				RunStatus:      "paused",
				DeliveryStatus: "waiting_ci",
			},
			wantStatus: StatusSucceeded,
			wantResult: pipeline.DeliveryReconcileOpen,
		},
		{
			name: "merged",
			result: &pipeline.DeliveryPollResult{
				Result:         pipeline.DeliveryPollMerged,
				Reason:         "PR mergeado pelo host",
				RunStatus:      "succeeded",
				DeliveryStatus: pipeline.DeliveryStatusMerged,
				Merged:         true,
			},
			saveSuccess: true,
			wantStatus:  StatusSucceeded,
			wantResult:  pipeline.DeliveryPollMerged,
			wantCleanup: true,
		},
		{
			name: "open",
			result: &pipeline.DeliveryPollResult{
				Result:         pipeline.DeliveryReconcileOpen,
				Reason:         "PR aberto (OPEN)",
				RunStatus:      "paused",
				DeliveryStatus: "waiting_ci",
			},
			wantStatus: StatusSucceeded,
			wantResult: pipeline.DeliveryReconcileOpen,
		},
		{
			name: "transient_error",
			result: &pipeline.DeliveryPollResult{
				Result:         pipeline.DeliveryPollError,
				Reason:         "falha temporária",
				RunStatus:      "paused",
				DeliveryStatus: "waiting_ci",
			},
			runErr:     errors.New("falha temporária"),
			wantStatus: StatusFailed,
			wantResult: pipeline.DeliveryPollError,
		},
		{
			name: "skipped",
			result: &pipeline.DeliveryPollResult{
				Result:    pipeline.DeliveryPollSkipped,
				Reason:    "gate ativo",
				RunStatus: "paused",
				Skipped:   true,
			},
			wantStatus: StatusSucceeded,
			wantResult: pipeline.DeliveryPollSkipped,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mode := tc.merge
			if mode == "" {
				mode = "delegated"
			}
			f := newControlDeliveryFixture(t, "pr", mode)
			run := f.seedPollRun(t, "run-exec-reconcile-"+tc.name, func(_ *testing.T, _ *controlDeliveryFixture, run *pipeline.RunState) {
				run.Delivery.Status = "waiting_ci"
			})
			operation, err := f.ops.Enqueue(ActionDeliveryPoll, run.ID, deliveryReconcileArgs())
			if err != nil {
				t.Fatal(err)
			}
			claimed, err := f.ops.ClaimNext()
			if err != nil || claimed == nil {
				t.Fatalf("claim: %+v %v", claimed, err)
			}
			pollerCalled := false
			f.executor.deliveryPoller = func(context.Context, string) (*pipeline.DeliveryPollResult, error) {
				pollerCalled = true
				return nil, errors.New("não deveria chamar PollDelivery")
			}
			reconcilerCalled := 0
			f.executor.deliveryReconciler = func(_ context.Context, runID string) (*pipeline.DeliveryPollResult, error) {
				reconcilerCalled++
				if tc.saveSuccess {
					loaded, loadErr := pipeline.LoadRun(f.cfg, runID)
					if loadErr != nil {
						t.Fatal(loadErr)
					}
					loaded.Status = "succeeded"
					loaded.PRMerged = true
					loaded.Delivery.Status = pipeline.DeliveryStatusMerged
					loaded.Delivery.NextPollAt = time.Time{}
					if saveErr := pipeline.SaveRun(f.cfg, loaded); saveErr != nil {
						t.Fatal(saveErr)
					}
				}
				return tc.result, tc.runErr
			}
			var cleaned []string
			f.executor.SetCleanupHook(func(runID string) { cleaned = append(cleaned, runID) })

			f.executor.execute(context.Background(), claimed)

			if pollerCalled {
				t.Fatal("operação de reconciliação não deveria chamar deliveryPoller")
			}
			if reconcilerCalled != 1 {
				t.Fatalf("reconciler chamado %d vez(es)", reconcilerCalled)
			}
			finished, err := f.ops.Get(operation.ID)
			if err != nil {
				t.Fatal(err)
			}
			if finished.Status != tc.wantStatus {
				t.Fatalf("operação = %+v, esperado status %s", finished, tc.wantStatus)
			}
			if finished.Result["result"] != tc.wantResult {
				t.Fatalf("result = %v, esperado %s", finished.Result["result"], tc.wantResult)
			}
			if finished.Result["reconcile"] != true {
				t.Fatalf("reconcile flag ausente: %+v", finished.Result)
			}
			if finished.Result["run_id"] != run.ID {
				t.Fatalf("run_id = %v", finished.Result["run_id"])
			}
			record, found := f.store.FindByRunID(run.ID)
			if !found {
				t.Fatal("registro ausente")
			}
			if tc.wantCleanup {
				if len(cleaned) != 1 || cleaned[0] != run.ID {
					t.Fatalf("cleanup = %+v", cleaned)
				}
				if record.Status != "succeeded" {
					t.Fatalf("registro = %+v", record)
				}
			} else {
				if len(cleaned) != 0 {
					t.Fatalf("cleanup inesperado: %+v", cleaned)
				}
				if record.Status != "paused" {
					t.Fatalf("registro alterado: %+v", record)
				}
			}
			// Nenhuma operação ActionResume criada.
			ops, err := f.ops.List(0)
			if err != nil {
				t.Fatal(err)
			}
			if len(ops) != 1 || ops[0].Action != ActionDeliveryPoll {
				t.Fatalf("operações = %+v", ops)
			}
		})
	}

	t.Run("poll_path_lingers_on_deliveryPoller", func(t *testing.T) {
		f := newControlDeliveryFixture(t, "pr", "delegated")
		run := f.seedPollRun(t, "run-exec-poll-normal", nil)
		operation, err := f.ops.Enqueue(ActionDeliveryPoll, run.ID, nil)
		if err != nil {
			t.Fatal(err)
		}
		claimed, err := f.ops.ClaimNext()
		if err != nil || claimed == nil {
			t.Fatalf("claim: %+v %v", claimed, err)
		}
		reconcilerCalled := false
		f.executor.deliveryReconciler = func(context.Context, string) (*pipeline.DeliveryPollResult, error) {
			reconcilerCalled = true
			return nil, errors.New("não deveria chamar reconciliação")
		}
		f.executor.deliveryPoller = func(context.Context, string) (*pipeline.DeliveryPollResult, error) {
			return &pipeline.DeliveryPollResult{
				Result:         pipeline.DeliveryPollWaitingApproval,
				RunStatus:      "paused",
				DeliveryStatus: pipeline.DeliveryStatusAwaitingReview,
			}, nil
		}
		f.executor.execute(context.Background(), claimed)
		if reconcilerCalled {
			t.Fatal("passagem periódica não deveria chamar reconciler")
		}
		finished, err := f.ops.Get(operation.ID)
		if err != nil {
			t.Fatal(err)
		}
		if finished.Status != StatusSucceeded {
			t.Fatalf("operação = %+v", finished)
		}
		if _, ok := finished.Result["reconcile"]; ok {
			t.Fatalf("resultado de poll não deveria ter reconcile: %+v", finished.Result)
		}
	})
}
