package control

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/draining"
	"github.com/donwellus/aiw/internal/pause"
	"github.com/donwellus/aiw/internal/pipeline"
	"github.com/donwellus/aiw/internal/source"
	"github.com/donwellus/aiw/internal/state"
)

func seedRecoveryRun(t *testing.T, f *controlDeliveryFixture, runID, status, deliveryStatus string) (*pipeline.RunState, string) {
	t.Helper()
	task, ref := f.loadTask(t)
	worktreeDir := filepath.Join(f.root, "wt-"+runID)
	if err := os.MkdirAll(worktreeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	dirtyPath := filepath.Join(worktreeDir, "uncommitted.txt")
	if err := os.WriteFile(dirtyPath, []byte("trabalho em andamento\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	run := &pipeline.RunState{
		ID:               runID,
		Task:             *task,
		Source:           task.Source,
		Ref:              ref,
		Repo:             f.repo,
		Worktree:         worktreeDir,
		Branch:           "aiw/" + runID,
		Status:           status,
		Stage:            "deliver",
		DeliveryMode:     pipeline.DeliveryModePR,
		PRURL:            "https://github.com/owner/repo/pull/1",
		CodebaseRemote:   "origin",
		CodebaseProvider: "github",
		Delivery: &pipeline.DeliveryState{
			Provider:       "github",
			Kind:           "pull_request",
			URL:            "https://github.com/owner/repo/pull/1",
			Branch:         "aiw/" + runID,
			Status:         deliveryStatus,
			Round:          1,
			ReviewOrigin:   pipeline.ReviewOriginExternal,
			Reason:         "trabalho ativo",
			WorktreeInUse:  true,
			WorktreeReason: "trabalho ativo",
		},
		ExternalReview: &pipeline.ExternalReviewState{
			Rounds:          1,
			PendingDecision: []string{"review:R1"},
			Processed:       []string{"review:old"},
		},
		Gates:     map[string]string{"spec": "approved", "plan": "approved"},
		Artifacts: map[string]string{},
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := pipeline.SaveRun(f.cfg, run); err != nil {
		t.Fatal(err)
	}
	if err := f.store.Put(state.TaskRecord{
		Key:         ref.ClaimKey,
		Source:      task.Source,
		ID:          task.ExternalID,
		Title:       task.Title,
		Status:      "running",
		RunID:       runID,
		ContentHash: task.ContentHash,
	}); err != nil {
		t.Fatal(err)
	}
	return run, dirtyPath
}

func seedDeadLease(t *testing.T, f *controlDeliveryFixture, runID string) {
	t.Helper()
	path, err := f.ops.leases.path(runID)
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(leaseMetadata{RunID: runID, PID: 999999, StartedAt: time.Now().UTC()})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func seedRunningOrphanOperation(t *testing.T, f *controlDeliveryFixture, runID string) *Operation {
	t.Helper()
	if _, err := f.ops.Enqueue(ActionResume, runID, nil); err != nil {
		t.Fatal(err)
	}
	claimed, err := f.ops.ClaimNext()
	if err != nil || claimed == nil {
		t.Fatalf("ClaimNext: claimed=%+v err=%v", claimed, err)
	}
	// Simula o lease remanescente de outro processo (fora de held).
	f.ops.ReleaseLease(runID)
	seedDeadLease(t, f, runID)
	return claimed
}

func seedQueuedOrphanOperation(t *testing.T, f *controlDeliveryFixture, runID string) *Operation {
	t.Helper()
	op, err := f.ops.Enqueue(ActionResume, runID, nil)
	if err != nil {
		t.Fatal(err)
	}
	seedDeadLease(t, f, runID)
	return op
}

func seedOrphanClaim(t *testing.T, f *controlDeliveryFixture, run *pipeline.RunState, pid int) {
	t.Helper()
	claim, ok, err := f.store.ClaimByKey(source.IdentityKey(run.Ref, &run.Task), run.Task.Source, run.Task.ExternalID, run.ID, time.Hour)
	if err != nil || !ok {
		t.Fatalf("ClaimByKey: ok=%v err=%v", ok, err)
	}
	_ = claim
	entries, err := os.ReadDir(filepath.Join(f.cfg.StateDir(), "claims"))
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".lock") {
			continue
		}
		path := filepath.Join(f.cfg.StateDir(), "claims", entry.Name())
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var info state.ClaimInfo
		if err := json.Unmarshal(data, &info); err != nil {
			continue
		}
		if info.RunID != run.ID {
			continue
		}
		info.PID = pid
		updated, err := json.Marshal(info)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, updated, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	t.Fatalf("claim da run %s não encontrado", run.ID)
}

func activeOperations(t *testing.T, ops *OperationStore) []Operation {
	t.Helper()
	all, err := ops.List(0)
	if err != nil {
		t.Fatal(err)
	}
	active := make([]Operation, 0)
	for _, op := range all {
		if op.Status == StatusQueued || op.Status == StatusRunning {
			active = append(active, op)
		}
	}
	return active
}

func recoveryEventCount(events []map[string]any, name string) int {
	count := 0
	for _, ev := range events {
		if ev["name"] == name {
			count++
		}
	}
	return count
}

func TestRecoverOrphanStateFailsRunningAndQueuedOperations(t *testing.T) {
	for _, queued := range []bool{false, true} {
		name := "running"
		if queued {
			name = "queued"
		}
		t.Run(name, func(t *testing.T) {
			f := newControlDeliveryFixture(t, "pr", "manual")
			run, _ := seedRecoveryRun(t, f, "run-op-"+name, "paused", pipeline.DeliveryStatusAwaitingReview)
			run.Delivery.WorktreeInUse = false
			run.Delivery.WorktreeReason = ""
			if err := pipeline.SaveRun(f.cfg, run); err != nil {
				t.Fatal(err)
			}
			var op *Operation
			if queued {
				op = seedQueuedOrphanOperation(t, f, run.ID)
			} else {
				op = seedRunningOrphanOperation(t, f, run.ID)
			}
			res, err := RecoverOrphanState(context.Background(), f.cfg, f.store, f.ops, time.Now().UTC())
			if err != nil {
				t.Fatalf("RecoverOrphanState: %v", err)
			}
			if res.OperationsFailed != 1 {
				t.Fatalf("OperationsFailed = %d, esperado 1", res.OperationsFailed)
			}
			updated, err := f.ops.Get(op.ID)
			if err != nil {
				t.Fatal(err)
			}
			if updated.Status != StatusFailed {
				t.Fatalf("status = %s, esperado failed", updated.Status)
			}
			if updated.Result["orphan"] != true || updated.Result["interrupted"] != true || strings.TrimSpace(updated.Error) == "" {
				t.Fatalf("operação órfã sem resultado/motivo auditável: %+v result=%+v", updated, updated.Result)
			}
			if _, live := f.ops.leases.inspectLease(run.ID, time.Now().UTC()); live {
				t.Fatal("lease órfão deveria ter sido liberado")
			}
			events := readEventsRaw(t, filepath.Join(f.cfg.RunsDir(), run.ID, "events.jsonl"))
			if recoveryEventCount(events, "control.operation.recovered") != 1 {
				t.Fatalf("control.operation.recovered = %d, esperado 1", recoveryEventCount(events, "control.operation.recovered"))
			}
		})
	}
}

func TestRecoverOrphanStateReleasesDeadClaimWithoutWaitingTTL(t *testing.T) {
	f := newControlDeliveryFixture(t, "pr", "manual")
	run, _ := seedRecoveryRun(t, f, "run-claim-dead", "paused", pipeline.DeliveryStatusAwaitingReview)
	run.Delivery.WorktreeInUse = false
	run.Delivery.WorktreeReason = ""
	if err := pipeline.SaveRun(f.cfg, run); err != nil {
		t.Fatal(err)
	}
	seedOrphanClaim(t, f, run, 999999)
	liveClaim, ok, err := f.store.ClaimByKey("folder:live-claim", "folder", "live-claim", "run-live", time.Hour)
	if err != nil || !ok {
		t.Fatalf("claim vivo: ok=%v err=%v", ok, err)
	}
	defer func() { _ = liveClaim.Release() }()

	now := time.Now().UTC()
	res, err := RecoverOrphanState(context.Background(), f.cfg, f.store, f.ops, now)
	if err != nil {
		t.Fatalf("RecoverOrphanState: %v", err)
	}
	if res.ClaimsReleased != 1 {
		t.Fatalf("ClaimsReleased = %d, esperado 1", res.ClaimsReleased)
	}
	if _, exists, live := f.store.InspectClaimByRunID(run.ID, now, f.cfg.Defaults.ClaimTTL.Std()); exists || live {
		t.Fatalf("claim de PID morto deveria ter sido liberado: exists=%v live=%v", exists, live)
	}
	if _, exists, live := f.store.InspectClaimByRunID("run-live", now, f.cfg.Defaults.ClaimTTL.Std()); !exists || !live {
		t.Fatalf("claim de PID vivo alterado: exists=%v live=%v", exists, live)
	}
	events := readEventsRaw(t, filepath.Join(f.cfg.RunsDir(), run.ID, "events.jsonl"))
	if recoveryEventCount(events, "control.claim.recovered") != 1 {
		t.Fatalf("control.claim.recovered ausente: %+v", events)
	}
	record, found := f.store.FindByRunID(run.ID)
	if !found || record.Status != "paused" {
		t.Fatalf("TaskRecord deveria ser reconciliado para paused: %+v found=%v", record, found)
	}
}

func TestRecoverOrphanRunningDeliveryEnqueuesFollowUp(t *testing.T) {
	statuses := []string{
		pipeline.DeliveryStatusWaitingCI,
		pipeline.DeliveryStatusResolvingConflict,
		pipeline.DeliveryStatusRemediating,
		pipeline.DeliveryStatusMerging,
		pipeline.DeliveryStatusFixing,
	}
	for _, mode := range []string{"manual", "delegated", "auto"} {
		for _, status := range statuses {
			t.Run(mode+"_"+status, func(t *testing.T) {
				f := newControlDeliveryFixture(t, "pr", mode)
				run, dirtyPath := seedRecoveryRun(t, f, "run-delivery-"+mode+"-"+status, "running", status)
				op := seedRunningOrphanOperation(t, f, run.ID)
				seedOrphanClaim(t, f, run, 999999)

				res, err := RecoverOrphanState(context.Background(), f.cfg, f.store, f.ops, time.Now().UTC())
				if err != nil {
					t.Fatalf("RecoverOrphanState: %v", err)
				}
				if res.RunsRecovered != 1 || res.OperationsFailed != 1 || res.ClaimsReleased != 1 || res.OperationsEnqueued != 1 {
					t.Fatalf("resultado inesperado: %+v", res)
				}
				updatedOp, err := f.ops.Get(op.ID)
				if err != nil {
					t.Fatal(err)
				}
				if updatedOp.Status != StatusFailed {
					t.Fatalf("operação órfã status = %s", updatedOp.Status)
				}
				loaded, err := pipeline.LoadRun(f.cfg, run.ID)
				if err != nil {
					t.Fatal(err)
				}
				if loaded.Status != "paused" {
					t.Fatalf("run.Status = %s, esperado paused", loaded.Status)
				}
				if loaded.Delivery.Status != pipeline.DeliveryStatusAwaitingReview || loaded.Delivery.WorktreeInUse || loaded.Delivery.WorktreeReason != "" {
					t.Fatalf("delivery = %+v", loaded.Delivery)
				}
				if !strings.Contains(loaded.Delivery.Reason, "recuperada após interrupção do estado "+status) {
					t.Fatalf("reason = %q", loaded.Delivery.Reason)
				}
				if loaded.ExternalReview == nil || loaded.ExternalReview.Rounds != 1 ||
					!sameStrings(loaded.ExternalReview.PendingDecision, []string{"review:R1"}) ||
					!sameStrings(loaded.ExternalReview.Processed, []string{"review:old"}) {
					t.Fatalf("external review alterado: %+v", loaded.ExternalReview)
				}
				if data, err := os.ReadFile(dirtyPath); err != nil || string(data) != "trabalho em andamento\n" {
					t.Fatalf("worktree sujo alterado: %q err=%v", string(data), err)
				}
				events := readEventsRaw(t, filepath.Join(f.cfg.RunsDir(), run.ID, "events.jsonl"))
				for _, name := range []string{"run.recovered", "delivery.recovery.interrupted", "control.operation.recovered", "control.claim.recovered"} {
					if recoveryEventCount(events, name) != 1 {
						t.Fatalf("%s = %d, esperado 1 (events=%+v)", name, recoveryEventCount(events, name), events)
					}
				}
				operations := activeOperations(t, f.ops)
				if len(operations) != 1 {
					t.Fatalf("operações ativas = %+v, esperado 1", operations)
				}
				followUp := operations[0]
				if mode == "auto" {
					if followUp.Action != ActionResume || followUp.Args["recovery"] != true {
						t.Fatalf("auto deveria enfileirar resume recovery: %+v", followUp)
					}
				} else {
					if followUp.Action != ActionDeliveryPoll || isDeliveryReconcileOperation(&followUp) {
						t.Fatalf("%s deveria enfileirar delivery_poll periódico: %+v", mode, followUp)
					}
					if loaded.Delivery.NextPollAt.IsZero() {
						t.Fatal("delivery_poll deveria gravar next_poll_at")
					}
				}
				record, found := f.store.FindByRunID(run.ID)
				if !found || record.Status != "paused" || record.RunID != run.ID {
					t.Fatalf("TaskRecord não reconciliado: %+v found=%v", record, found)
				}
			})
		}
	}
}

func TestRecoverOrphanRunningWithoutDeliveryEnqueuesResume(t *testing.T) {
	f := newControlDeliveryFixture(t, "pr", "manual")
	run, dirtyPath := seedRecoveryRun(t, f, "run-no-delivery", "running", pipeline.DeliveryStatusAwaitingReview)
	run.Stage = "implement"
	run.Delivery = nil
	if err := pipeline.SaveRun(f.cfg, run); err != nil {
		t.Fatal(err)
	}
	res, err := RecoverOrphanState(context.Background(), f.cfg, f.store, f.ops, time.Now().UTC())
	if err != nil {
		t.Fatalf("RecoverOrphanState: %v", err)
	}
	if res.RunsRecovered != 1 || res.OperationsEnqueued != 1 {
		t.Fatalf("resultado inesperado: %+v", res)
	}
	loaded, err := pipeline.LoadRun(f.cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Status != "paused" || loaded.Stage != "implement" || loaded.Delivery != nil {
		t.Fatalf("run normalizada = %+v", loaded)
	}
	operations := activeOperations(t, f.ops)
	if len(operations) != 1 || operations[0].Action != ActionResume || operations[0].Args["recovery"] != true {
		t.Fatalf("operações = %+v", operations)
	}
	if data, err := os.ReadFile(dirtyPath); err != nil || string(data) != "trabalho em andamento\n" {
		t.Fatalf("worktree sujo alterado: %q err=%v", string(data), err)
	}
	events := readEventsRaw(t, filepath.Join(f.cfg.RunsDir(), run.ID, "events.jsonl"))
	if recoveryEventCount(events, "run.recovered") != 1 || recoveryEventCount(events, "delivery.recovery.interrupted") != 0 {
		t.Fatalf("eventos = %+v", events)
	}
}

func TestRecoverOrphanAutoKnownMergedEnqueuesReconcile(t *testing.T) {
	f := newControlDeliveryFixture(t, "pr", "auto")
	run, _ := seedRecoveryRun(t, f, "run-auto-merged", "running", pipeline.DeliveryStatusMerged)
	run.PRMerged = true
	if err := pipeline.SaveRun(f.cfg, run); err != nil {
		t.Fatal(err)
	}
	res, err := RecoverOrphanState(context.Background(), f.cfg, f.store, f.ops, time.Now().UTC())
	if err != nil {
		t.Fatalf("RecoverOrphanState: %v", err)
	}
	if res.RunsRecovered != 1 || res.OperationsEnqueued != 1 {
		t.Fatalf("resultado inesperado: %+v", res)
	}
	operations := activeOperations(t, f.ops)
	if len(operations) != 1 || operations[0].Action != ActionDeliveryPoll || !isDeliveryReconcileOperation(&operations[0]) {
		t.Fatalf("auto conhecido merged deveria enfileirar reconciliação: %+v", operations)
	}
}

func TestRecoverOrphanPausedWaitingCIOnlyWithOrphanEvidence(t *testing.T) {
	t.Run("healthy_untouched", func(t *testing.T) {
		f := newControlDeliveryFixture(t, "pr", "manual")
		run, _ := seedRecoveryRun(t, f, "run-healthy-waiting", "paused", pipeline.DeliveryStatusWaitingCI)
		if _, err := RecoverOrphanState(context.Background(), f.cfg, f.store, f.ops, time.Now().UTC()); err != nil {
			t.Fatal(err)
		}
		loaded, err := pipeline.LoadRun(f.cfg, run.ID)
		if err != nil {
			t.Fatal(err)
		}
		if loaded.Delivery.Status != pipeline.DeliveryStatusWaitingCI || loaded.Status != "paused" {
			t.Fatalf("run paused waiting_ci saudável alterada: %+v %+v", loaded, loaded.Delivery)
		}
		if len(activeOperations(t, f.ops)) != 0 {
			t.Fatal("run saudável não deveria enfileirar operação")
		}
	})
	t.Run("orphan_claim_normalizes", func(t *testing.T) {
		f := newControlDeliveryFixture(t, "pr", "manual")
		run, _ := seedRecoveryRun(t, f, "run-orphan-waiting", "paused", pipeline.DeliveryStatusWaitingCI)
		seedOrphanClaim(t, f, run, 999999)
		res, err := RecoverOrphanState(context.Background(), f.cfg, f.store, f.ops, time.Now().UTC())
		if err != nil {
			t.Fatal(err)
		}
		if res.RunsRecovered != 1 {
			t.Fatalf("RunsRecovered = %d, esperado 1", res.RunsRecovered)
		}
		loaded, err := pipeline.LoadRun(f.cfg, run.ID)
		if err != nil {
			t.Fatal(err)
		}
		if loaded.Delivery.Status != pipeline.DeliveryStatusAwaitingReview || loaded.Delivery.WorktreeInUse {
			t.Fatalf("delivery = %+v", loaded.Delivery)
		}
	})
}

func TestRecoverOrphanGatesBlockEnqueue(t *testing.T) {
	cases := []struct {
		name  string
		setup func(t *testing.T, f *controlDeliveryFixture, run *pipeline.RunState)
	}{
		{name: "global_pause", setup: func(t *testing.T, f *controlDeliveryFixture, _ *pipeline.RunState) {
			if err := pause.Set(f.cfg.DataDir(), "teste"); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "drain", setup: func(t *testing.T, f *controlDeliveryFixture, _ *pipeline.RunState) {
			if err := draining.Write(f.cfg.DataDir(), draining.State{RequestedAt: time.Now().UTC()}); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "hold_label", setup: func(t *testing.T, f *controlDeliveryFixture, run *pipeline.RunState) {
			run.Task.Labels = append(run.Task.Labels, source.HoldLabel)
			if err := pipeline.SaveRun(f.cfg, run); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "hold_source", setup: func(t *testing.T, f *controlDeliveryFixture, _ *pipeline.RunState) {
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
		}},
		{name: "pause_marker", setup: func(t *testing.T, f *controlDeliveryFixture, run *pipeline.RunState) {
			writeControlFile(t, filepath.Join(f.cfg.RunsDir(), run.ID, pipeline.PauseMarker), "pause\n")
		}},
		{name: "dependency_pending", setup: func(t *testing.T, f *controlDeliveryFixture, _ *pipeline.RunState) {
			writeControlFile(t, filepath.Join(f.root, "tasks", "002.md"), `---
id: 002
title: Dependência pendente
repo: ./demo
labels: ["aiw"]
acceptance:
  - O pipeline executa de ponta a ponta.
---
Implemente algo simples para validar o pipeline.
`)
			writeControlFile(t, filepath.Join(f.root, "tasks", "001.md"), `---
id: 001
title: Tarefa de controle
repo: ./demo
labels: ["aiw"]
depends_on: ["002"]
acceptance:
  - O pipeline executa de ponta a ponta.
---
Implemente algo simples para validar o pipeline.
`)
		}},
		{name: "needs_input", setup: func(t *testing.T, f *controlDeliveryFixture, run *pipeline.RunState) {
			run.Status = "needs_input"
			if err := pipeline.SaveRun(f.cfg, run); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "succeeded", setup: func(t *testing.T, f *controlDeliveryFixture, run *pipeline.RunState) {
			run.Status = "succeeded"
			if err := pipeline.SaveRun(f.cfg, run); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "failed", setup: func(t *testing.T, f *controlDeliveryFixture, run *pipeline.RunState) {
			run.Status = "failed"
			if err := pipeline.SaveRun(f.cfg, run); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "canceled", setup: func(t *testing.T, f *controlDeliveryFixture, run *pipeline.RunState) {
			run.Status = "canceled"
			if err := pipeline.SaveRun(f.cfg, run); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newControlDeliveryFixture(t, "pr", "manual")
			run, _ := seedRecoveryRun(t, f, "run-gate-"+tc.name, "running", pipeline.DeliveryStatusWaitingCI)
			op := seedRunningOrphanOperation(t, f, run.ID)
			seedOrphanClaim(t, f, run, 999999)
			tc.setup(t, f, run)
			res, err := RecoverOrphanState(context.Background(), f.cfg, f.store, f.ops, time.Now().UTC())
			if err != nil {
				t.Fatalf("RecoverOrphanState: %v", err)
			}
			if res.OperationsFailed != 1 || res.ClaimsReleased != 1 {
				t.Fatalf("órfãos deveriam ser normalizados/liberados: %+v", res)
			}
			if res.OperationsEnqueued != 0 {
				t.Fatalf("gate %s não deveria enfileirar retomada: %+v", tc.name, res)
			}
			if ops := activeOperations(t, f.ops); len(ops) != 0 {
				t.Fatalf("gate %s enfileirou operação: %+v", tc.name, ops)
			}
			updatedOp, err := f.ops.Get(op.ID)
			if err != nil {
				t.Fatal(err)
			}
			if updatedOp.Status != StatusFailed {
				t.Fatalf("operação órfã não falhou: %+v", updatedOp)
			}
			now := time.Now().UTC()
			if _, exists, live := f.store.InspectClaimByRunID(run.ID, now, f.cfg.Defaults.ClaimTTL.Std()); exists || live {
				t.Fatalf("claim órfão permaneceu: exists=%v live=%v", exists, live)
			}
		})
	}
}

func TestRecoverOrphanSkipsLiveOperationLeaseAndClaim(t *testing.T) {
	f := newControlDeliveryFixture(t, "pr", "manual")
	run, _ := seedRecoveryRun(t, f, "run-live-all", "running", pipeline.DeliveryStatusWaitingCI)
	if _, err := f.ops.Enqueue(ActionResume, run.ID, nil); err != nil {
		t.Fatal(err)
	}
	claimed, err := f.ops.ClaimNext()
	if err != nil || claimed == nil {
		t.Fatalf("ClaimNext: %+v %v", claimed, err)
	}
	seedOrphanClaim(t, f, run, os.Getpid())
	eventsBefore := len(depResumeEvents(t, f.cfg, run.ID))
	res, err := RecoverOrphanState(context.Background(), f.cfg, f.store, f.ops, time.Now().UTC())
	if err != nil {
		t.Fatalf("RecoverOrphanState: %v", err)
	}
	if res.OperationsFailed != 0 || res.LeasesReleased != 0 || res.ClaimsReleased != 0 || res.RunsRecovered != 0 || res.OperationsEnqueued != 0 {
		t.Fatalf("recurso vivo foi tocado: %+v", res)
	}
	loaded, err := pipeline.LoadRun(f.cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Status != "running" || loaded.Delivery.Status != pipeline.DeliveryStatusWaitingCI || !loaded.Delivery.WorktreeInUse {
		t.Fatalf("run/delivery vivos alterados: %+v %+v", loaded, loaded.Delivery)
	}
	op, err := f.ops.Get(claimed.ID)
	if err != nil || op.Status != StatusRunning {
		t.Fatalf("operação viva alterada: %+v err=%v", op, err)
	}
	if _, exists, live := f.store.InspectClaimByRunID(run.ID, time.Now().UTC(), f.cfg.Defaults.ClaimTTL.Std()); !exists || !live {
		t.Fatalf("claim vivo alterado: exists=%v live=%v", exists, live)
	}
	if after := len(depResumeEvents(t, f.cfg, run.ID)); after != eventsBefore {
		t.Fatalf("recuperação emitiu eventos com recursos vivos: antes=%d depois=%d", eventsBefore, after)
	}
}

func TestRecoverOrphanEventsIdempotentAndWorktreePreserved(t *testing.T) {
	f := newControlDeliveryFixture(t, "pr", "manual")
	run, dirtyPath := seedRecoveryRun(t, f, "run-idempotent", "running", pipeline.DeliveryStatusWaitingCI)
	seedRunningOrphanOperation(t, f, run.ID)
	seedOrphanClaim(t, f, run, 999999)
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)

	first, err := RecoverOrphanState(context.Background(), f.cfg, f.store, f.ops, now)
	if err != nil {
		t.Fatalf("primeira recuperação: %v", err)
	}
	if first.RunsRecovered != 1 || first.OperationsFailed != 1 || first.ClaimsReleased != 1 || first.OperationsEnqueued != 1 {
		t.Fatalf("primeira recuperação inesperada: %+v", first)
	}
	eventsAfterFirst := readEventsRaw(t, filepath.Join(f.cfg.RunsDir(), run.ID, "events.jsonl"))
	activeAfterFirst := activeOperations(t, f.ops)
	if len(activeAfterFirst) != 1 {
		t.Fatalf("operações ativas após primeira = %+v", activeAfterFirst)
	}
	dataBefore, err := os.ReadFile(dirtyPath)
	if err != nil {
		t.Fatal(err)
	}

	second, err := RecoverOrphanState(context.Background(), f.cfg, f.store, f.ops, now.Add(time.Minute))
	if err != nil {
		t.Fatalf("segunda recuperação: %v", err)
	}
	if second != (RecoveryResult{}) {
		t.Fatalf("segunda recuperação deveria ser no-op: %+v", second)
	}
	eventsAfterSecond := readEventsRaw(t, filepath.Join(f.cfg.RunsDir(), run.ID, "events.jsonl"))
	if len(eventsAfterSecond) != len(eventsAfterFirst) {
		t.Fatalf("segunda recuperação duplicou eventos: antes=%d depois=%d", len(eventsAfterFirst), len(eventsAfterSecond))
	}
	activeAfterSecond := activeOperations(t, f.ops)
	if len(activeAfterSecond) != 1 || activeAfterSecond[0].ID != activeAfterFirst[0].ID {
		t.Fatalf("segunda recuperação duplicou operação: %+v", activeAfterSecond)
	}
	dataAfter, err := os.ReadFile(dirtyPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(dataAfter) != string(dataBefore) {
		t.Fatalf("worktree sujo alterado: %q -> %q", string(dataBefore), string(dataAfter))
	}
}

func TestRecoverOrphanLeaseAndClaimWithoutOperation(t *testing.T) {
	f := newControlDeliveryFixture(t, "pr", "manual")
	run, _ := seedRecoveryRun(t, f, "run-no-op-orphans", "paused", pipeline.DeliveryStatusAwaitingReview)
	run.Delivery.WorktreeInUse = false
	run.Delivery.WorktreeReason = ""
	if err := pipeline.SaveRun(f.cfg, run); err != nil {
		t.Fatal(err)
	}
	seedDeadLease(t, f, run.ID)
	seedOrphanClaim(t, f, run, 999999)
	globalPath := filepath.Join(f.cfg.DataDir(), "control", "locks", "global.lock")
	data, err := json.Marshal(leaseMetadata{PID: 999999, StartedAt: time.Now().UTC()})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(globalPath, data, 0o644); err != nil {
		t.Fatal(err)
	}

	res, err := RecoverOrphanState(context.Background(), f.cfg, f.store, f.ops, time.Now().UTC())
	if err != nil {
		t.Fatalf("RecoverOrphanState: %v", err)
	}
	if res.LeasesReleased != 2 || res.ClaimsReleased != 1 {
		t.Fatalf("resultado inesperado: %+v", res)
	}
	if _, err := os.Stat(globalPath); !os.IsNotExist(err) {
		t.Fatalf("lease global órfão permaneceu: %v", err)
	}
	if _, live := f.ops.leases.inspectLease(run.ID, time.Now().UTC()); live {
		t.Fatal("lease da run permaneceu")
	}
	events := readEventsRaw(t, filepath.Join(f.cfg.RunsDir(), run.ID, "events.jsonl"))
	if recoveryEventCount(events, "control.lease.recovered") != 1 || recoveryEventCount(events, "control.claim.recovered") != 1 {
		t.Fatalf("eventos de lease/claim ausentes: %+v", events)
	}
}

func TestRecoverOrphanPollIntervalZeroEnqueuesResume(t *testing.T) {
	f := newControlDeliveryFixture(t, "pr", "manual")
	zero := config.Duration(0)
	f.cfg.Delivery.PollInterval = &zero
	run, _ := seedRecoveryRun(t, f, "run-no-poll", "running", pipeline.DeliveryStatusWaitingCI)
	if _, err := RecoverOrphanState(context.Background(), f.cfg, f.store, f.ops, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	operations := activeOperations(t, f.ops)
	if len(operations) != 1 || operations[0].Action != ActionResume || operations[0].Args["recovery"] != true {
		t.Fatalf("poll_interval=0 deveria enfileirar resume: %+v", operations)
	}
	loaded, err := pipeline.LoadRun(f.cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Delivery.Status != pipeline.DeliveryStatusAwaitingReview || !loaded.Delivery.NextPollAt.IsZero() {
		t.Fatalf("delivery = %+v", loaded.Delivery)
	}
}
