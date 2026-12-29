package control

import (
	"context"
	"strings"
	"testing"

	"github.com/donwellus/aiw/internal/pipeline"
)

func TestControlDeliveryPollDispatch(t *testing.T) {
	cases := []struct {
		name        string
		poll        func(*pipeline.RunState) *pipeline.DeliveryPollResult
		wantStatus  string
		wantResult  string
		wantCleanup bool
	}{
		{
			name: "pending",
			poll: func(run *pipeline.RunState) *pipeline.DeliveryPollResult {
				return &pipeline.DeliveryPollResult{
					TaskID:         run.Task.ExternalID,
					Result:         pipeline.DeliveryPollWaitingApproval,
					Reason:         "PR aguardando aprovação",
					RunStatus:      "paused",
					DeliveryStatus: pipeline.DeliveryStatusAwaitingReview,
					PRURL:          run.PRURL,
				}
			},
			wantStatus: "paused",
			wantResult: pipeline.DeliveryPollWaitingApproval,
		},
		{
			name: "ready_to_merge_manual",
			poll: func(run *pipeline.RunState) *pipeline.DeliveryPollResult {
				return &pipeline.DeliveryPollResult{
					TaskID:         run.Task.ExternalID,
					Result:         pipeline.DeliveryPollReadyToMerge,
					Reason:         "PR pronto para merge humano",
					RunStatus:      "paused",
					DeliveryStatus: pipeline.DeliveryStatusManualReview,
					PRURL:          run.PRURL,
				}
			},
			wantStatus: "paused",
			wantResult: pipeline.DeliveryPollReadyToMerge,
		},
		{
			name: "merged",
			poll: func(run *pipeline.RunState) *pipeline.DeliveryPollResult {
				return &pipeline.DeliveryPollResult{
					TaskID:         run.Task.ExternalID,
					Result:         pipeline.DeliveryPollMerged,
					Reason:         "PR mergeado pelo host",
					RunStatus:      "succeeded",
					DeliveryStatus: pipeline.DeliveryStatusMerged,
					PRURL:          run.PRURL,
					Merged:         true,
				}
			},
			wantStatus:  "succeeded",
			wantResult:  pipeline.DeliveryPollMerged,
			wantCleanup: true,
		},
		{
			name: "skipped",
			poll: func(run *pipeline.RunState) *pipeline.DeliveryPollResult {
				return &pipeline.DeliveryPollResult{
					TaskID:    run.Task.ExternalID,
					Result:    pipeline.DeliveryPollSkipped,
					Reason:    "run inelegível",
					RunStatus: "paused",
					Skipped:   true,
				}
			},
			wantStatus: "skipped",
			wantResult: pipeline.DeliveryPollSkipped,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newControlDeliveryFixture(t, "pr", "delegated")
			run := f.seedPollRun(t, "run-exec-poll-"+tc.name, nil)
			operation, err := f.ops.Enqueue(ActionDeliveryPoll, run.ID, nil)
			if err != nil {
				t.Fatal(err)
			}
			claimed, err := f.ops.ClaimNext()
			if err != nil || claimed == nil {
				t.Fatalf("claim: %+v %v", claimed, err)
			}
			var cleaned []string
			f.executor.SetCleanupHook(func(runID string) { cleaned = append(cleaned, runID) })
			f.executor.deliveryPoller = func(_ context.Context, runID string) (*pipeline.DeliveryPollResult, error) {
				loaded, err := pipeline.LoadRun(f.cfg, runID)
				if err != nil {
					t.Fatal(err)
				}
				result := tc.poll(loaded)
				if result.RunStatus == "succeeded" {
					loaded.Status = "succeeded"
					loaded.PRMerged = true
					loaded.Delivery.Status = pipeline.DeliveryStatusMerged
					if err := pipeline.SaveRun(f.cfg, loaded); err != nil {
						t.Fatal(err)
					}
				}
				return result, nil
			}
			f.executor.execute(context.Background(), claimed)
			finished, err := f.ops.Get(operation.ID)
			if err != nil {
				t.Fatal(err)
			}
			if finished.Status != StatusSucceeded {
				t.Fatalf("operação = %+v", finished)
			}
			if finished.Result["status"] != tc.wantStatus {
				t.Fatalf("status = %v, esperado %s", finished.Result["status"], tc.wantStatus)
			}
			if finished.Result["result"] != tc.wantResult {
				t.Fatalf("result = %v, esperado %s", finished.Result["result"], tc.wantResult)
			}
			if finished.Result["auto_merge_enabled"] != false {
				t.Fatalf("auto_merge_enabled = %v, esperado false", finished.Result["auto_merge_enabled"])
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
		})
	}
}

func TestControlDeliveryPollPropagatesDeliveryState(t *testing.T) {
	cases := []struct {
		name         string
		status       string
		reason       string
		wantOwner    string
		wantWorktree bool
	}{
		{
			name:         "active_fixing",
			status:       pipeline.DeliveryStatusFixing,
			reason:       "corretor corrigindo feedback de review",
			wantOwner:    pipeline.DeliveryOwnerAIW,
			wantWorktree: true,
		},
		{
			name:         "active_remediating",
			status:       pipeline.DeliveryStatusRemediating,
			reason:       "corrigindo check verify",
			wantOwner:    pipeline.DeliveryOwnerAIW,
			wantWorktree: true,
		},
		{
			name:      "needs_decision",
			status:    pipeline.DeliveryStatusNeedsDecision,
			reason:    "feedback externo aguardando decisão humana",
			wantOwner: pipeline.DeliveryOwnerHuman,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newControlDeliveryFixture(t, "pr", "manual")
			run := f.seedPollRun(t, "run-exec-poll-state-"+tc.name, func(_ *testing.T, _ *controlDeliveryFixture, run *pipeline.RunState) {
				run.Delivery.Status = tc.status
				run.Delivery.Round = 2
				run.Delivery.ReviewOrigin = pipeline.ReviewOriginExternal
				run.Delivery.Reason = tc.reason
				run.Delivery.WorktreeInUse = tc.wantWorktree
				if tc.wantWorktree {
					run.Delivery.WorktreeReason = tc.reason
				}
			})
			operation, err := f.ops.Enqueue(ActionDeliveryPoll, run.ID, nil)
			if err != nil {
				t.Fatal(err)
			}
			claimed, err := f.ops.ClaimNext()
			if err != nil || claimed == nil {
				t.Fatalf("claim: %+v %v", claimed, err)
			}
			f.executor.deliveryPoller = func(_ context.Context, runID string) (*pipeline.DeliveryPollResult, error) {
				loaded, err := pipeline.LoadRun(f.cfg, runID)
				if err != nil {
					t.Fatal(err)
				}
				result := &pipeline.DeliveryPollResult{
					TaskID:         loaded.Task.ExternalID,
					Result:         pipeline.DeliveryPollChanged,
					Reason:         tc.reason,
					RunStatus:      loaded.Status,
					DeliveryStatus: tc.status,
					PRURL:          loaded.PRURL,
					DeliveryState:  pipeline.DeriveDeliveryStateView(loaded),
				}
				return result, nil
			}
			f.executor.execute(context.Background(), claimed)
			finished, err := f.ops.Get(operation.ID)
			if err != nil {
				t.Fatal(err)
			}
			if finished.Status != StatusSucceeded {
				t.Fatalf("operação = %+v", finished)
			}
			ds, ok := finished.Result["delivery_state"].(map[string]any)
			if !ok {
				t.Fatalf("delivery_state ausente: %+v", finished.Result)
			}
			if ds["status"] != tc.status || ds["owner"] != tc.wantOwner {
				t.Fatalf("delivery_state status/owner = %+v", ds)
			}
			worktree, _ := ds["worktree_in_use"].(bool)
			if worktree != tc.wantWorktree {
				t.Fatalf("worktree_in_use = %v, esperado %v (%+v)", worktree, tc.wantWorktree, ds)
			}
			if tc.wantWorktree && (ds["worktree_reason"] == "" || ds["reason"] == "") {
				t.Fatalf("motivo ativo vazio: %+v", ds)
			}
			if tc.wantWorktree {
				lower := strings.ToLower(ds["reason"].(string) + " " + ds["worktree_reason"].(string))
				if strings.Contains(lower, "pausada") || strings.Contains(lower, "aguardando humano") {
					t.Fatalf("motivo genérico: %+v", ds)
				}
			}
			if ds["round"] != float64(2) || ds["review_origin"] != pipeline.ReviewOriginExternal {
				t.Fatalf("metadados = %+v", ds)
			}
		})
	}
}
