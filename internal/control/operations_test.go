package control

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/config"
)

func testConfig(t *testing.T) *config.Config {
	t.Helper()
	return &config.Config{Root: t.TempDir()}
}

func TestOperationLifecycle(t *testing.T) {
	store, err := OpenOperationStore(testConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	operation, err := store.Enqueue(ActionResume, "run-1", map[string]any{"auto": true})
	if err != nil {
		t.Fatal(err)
	}
	if !ValidOperationID(operation.ID) {
		t.Fatalf("id inválido: %s", operation.ID)
	}
	listed, err := store.List(10)
	if err != nil {
		t.Fatal(err)
	}
	if len(listed) != 1 || listed[0].Status != StatusQueued {
		t.Fatalf("lista inesperada: %+v", listed)
	}
	claimed, err := store.ClaimNext()
	if err != nil {
		t.Fatal(err)
	}
	if claimed == nil || claimed.ID != operation.ID || claimed.Status != StatusRunning {
		t.Fatalf("claim inesperado: %+v", claimed)
	}
	if next, err := store.ClaimNext(); err != nil || next != nil {
		t.Fatalf("segundo claim: %+v %v", next, err)
	}
	if err := store.Finish(operation.ID, StatusSucceeded, map[string]any{"run_id": "run-1"}, ""); err != nil {
		t.Fatal(err)
	}
	finished, err := store.Get(operation.ID)
	if err != nil {
		t.Fatal(err)
	}
	if finished.Status != StatusSucceeded || finished.FinishedAt == nil {
		t.Fatalf("finalização inesperada: %+v", finished)
	}
}

func TestCancelQueuedAndRunning(t *testing.T) {
	store, err := OpenOperationStore(testConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	queued, err := store.Enqueue(ActionResume, "run-1", nil)
	if err != nil {
		t.Fatal(err)
	}
	canceled, err := store.Cancel(queued.ID)
	if err != nil {
		t.Fatal(err)
	}
	if canceled.Status != StatusCanceled {
		t.Fatalf("queued cancel = %+v", canceled)
	}
	if next, err := store.ClaimNext(); err != nil || next != nil {
		t.Fatalf("cancelada não deveria ser claimada: %+v %v", next, err)
	}

	running, err := store.Enqueue(ActionResume, "run-2", nil)
	if err != nil {
		t.Fatal(err)
	}
	if claimed, err := store.ClaimNext(); err != nil || claimed == nil {
		t.Fatalf("claim: %+v %v", claimed, err)
	}
	if _, err := store.Cancel(running.ID); err != nil {
		t.Fatal(err)
	}
	if !store.CancelRequested(running.ID) {
		t.Fatal("marcador de cancelamento ausente")
	}
	if err := store.Finish(running.ID, StatusCanceled, nil, ""); err != nil {
		t.Fatal(err)
	}
	if store.CancelRequested(running.ID) {
		t.Fatal("marcador de cancelamento deveria sumir")
	}
}

func TestConcurrentClaims(t *testing.T) {
	store, err := OpenOperationStore(testConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 10; i++ {
		if _, err := store.Enqueue(ActionResume, fmt.Sprintf("run-%d", i), nil); err != nil {
			t.Fatal(err)
		}
	}
	var mu sync.Mutex
	claimed := map[string]bool{}
	var wg sync.WaitGroup
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			operation, err := store.ClaimNext()
			if err != nil || operation == nil {
				return
			}
			mu.Lock()
			if claimed[operation.ID] {
				t.Errorf("operação claimada duas vezes: %s", operation.ID)
			}
			claimed[operation.ID] = true
			mu.Unlock()
		}()
	}
	wg.Wait()
	if len(claimed) != 5 {
		t.Fatalf("claims = %d, esperado 5", len(claimed))
	}
}

func TestDaemonStatus(t *testing.T) {
	cfg := testConfig(t)
	info := DaemonInfo{PID: os.Getpid(), StartedAt: time.Now().UTC(), Workers: 2, Interval: "1m"}
	if err := WriteDaemonInfo(cfg, info); err != nil {
		t.Fatal(err)
	}
	if got, active := DaemonActive(cfg, 15*time.Second); !active || got.PID != info.PID {
		t.Fatalf("daemon deveria estar ativo: %+v %v", got, active)
	}
	stale := info
	stale.HeartbeatAt = time.Now().Add(-time.Hour)
	data, err := json.Marshal(stale)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfg.DataDir(), "daemon.json"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, active := DaemonActive(cfg, 15*time.Second); active {
		t.Fatal("heartbeat antigo deveria estar inativo")
	}
	RemoveDaemonInfo(cfg, info.PID)
}

func TestClaimNextSerializesSameRun(t *testing.T) {
	store, err := OpenOperationStore(testConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	first, err := store.Enqueue(ActionResume, "run-1", nil)
	if err != nil {
		t.Fatal(err)
	}
	second, err := store.Enqueue(ActionResume, "run-1", nil)
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := store.ClaimNext()
	if err != nil || claimed == nil || claimed.ID != first.ID {
		t.Fatalf("primeiro claim = %+v %v", claimed, err)
	}
	if next, err := store.ClaimNext(); err != nil || next != nil {
		t.Fatalf("segunda operação da mesma run não deveria ser claimada: %+v %v", next, err)
	}
	if err := store.Finish(first.ID, StatusSucceeded, nil, ""); err != nil {
		t.Fatal(err)
	}
	claimed, err = store.ClaimNext()
	if err != nil || claimed == nil || claimed.ID != second.ID {
		t.Fatalf("claim após Finish = %+v %v", claimed, err)
	}
}

func TestClaimNextSkipsLeasedRunPreservingFIFO(t *testing.T) {
	store, err := OpenOperationStore(testConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := store.AcquireLease("run-locked"); err != nil || !ok {
		t.Fatalf("lease run-locked: %v %v", ok, err)
	}
	locked, err := store.Enqueue(ActionResume, "run-locked", nil)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Millisecond)
	old, err := store.Enqueue(ActionResume, "run-old", nil)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Millisecond)
	newer, err := store.Enqueue(ActionResume, "run-new", nil)
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := store.ClaimNext()
	if err != nil || claimed == nil || claimed.ID != old.ID {
		t.Fatalf("primeiro claim deveria pular run bloqueada e pegar a mais antiga elegível: %+v %v", claimed, err)
	}
	claimed, err = store.ClaimNext()
	if err != nil || claimed == nil || claimed.ID != newer.ID {
		t.Fatalf("segundo claim inesperado: %+v %v", claimed, err)
	}
	if next, err := store.ClaimNext(); err != nil || next != nil {
		t.Fatalf("run bloqueada não deveria ser claimada: %+v %v", next, err)
	}
	store.ReleaseLease("run-locked")
	claimed, err = store.ClaimNext()
	if err != nil || claimed == nil || claimed.ID != locked.ID {
		t.Fatalf("claim após liberar lease = %+v %v", claimed, err)
	}
}

func TestClaimNextResumeAllBlocksRunLease(t *testing.T) {
	store, err := OpenOperationStore(testConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	runOp, err := store.Enqueue(ActionResume, "run-1", nil)
	if err != nil {
		t.Fatal(err)
	}
	allOp, err := store.Enqueue(ActionResumeAll, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := store.AcquireLease(""); err != nil || !ok {
		t.Fatalf("lease global: %v %v", ok, err)
	}
	if next, err := store.ClaimNext(); err != nil || next != nil {
		t.Fatalf("lease global deveria bloquear todos os claims: %+v %v", next, err)
	}
	store.ReleaseLease("")

	claimed, err := store.ClaimNext()
	if err != nil || claimed == nil || claimed.ID != runOp.ID {
		t.Fatalf("claim esperado da run mais antiga: %+v %v", claimed, err)
	}
	if next, err := store.ClaimNext(); err != nil || next != nil {
		t.Fatalf("resume_all deveria ficar bloqueado pelo lease da run: %+v %v", next, err)
	}
	if err := store.Finish(claimed.ID, StatusSucceeded, nil, ""); err != nil {
		t.Fatal(err)
	}
	claimed, err = store.ClaimNext()
	if err != nil || claimed == nil || claimed.ID != allOp.ID {
		t.Fatalf("resume_all deveria ser claimado após liberar lease da run: %+v %v", claimed, err)
	}
}

func TestEnqueueIfIdleLifecycle(t *testing.T) {
	store, err := OpenOperationStore(testConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	first, ok, err := store.EnqueueIfIdle(ActionDeliveryPoll, "run-1", nil, nil)
	if err != nil || !ok || first == nil {
		t.Fatalf("primeiro enqueue = %+v %v %v", first, ok, err)
	}
	second, ok, err := store.EnqueueIfIdle(ActionDeliveryPoll, "run-1", nil, nil)
	if err != nil || ok || second != nil {
		t.Fatalf("segundo enqueue = %+v %v %v; esperado busy", second, ok, err)
	}
	claimed, err := store.ClaimNext()
	if err != nil || claimed == nil || claimed.ID != first.ID {
		t.Fatalf("claim = %+v %v", claimed, err)
	}
	if _, ok, err := store.EnqueueIfIdle(ActionDeliveryPoll, "run-1", nil, nil); err != nil || ok {
		t.Fatalf("running deveria bloquear: ok=%v err=%v", ok, err)
	}
	if err := store.Finish(first.ID, StatusSucceeded, nil, ""); err != nil {
		t.Fatal(err)
	}
	third, ok, err := store.EnqueueIfIdle(ActionDeliveryPoll, "run-1", nil, nil)
	if err != nil || !ok || third == nil {
		t.Fatalf("após Finish = %+v %v %v", third, ok, err)
	}
}

func TestEnqueueIfIdlePrepareBeforePublish(t *testing.T) {
	store, err := OpenOperationStore(testConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	listedDuringPrepare := -1
	operation, ok, err := store.EnqueueIfIdle(ActionDeliveryPoll, "run-1", nil, func() error {
		operations, err := store.List(0)
		if err != nil {
			return err
		}
		listedDuringPrepare = len(operations)
		return nil
	})
	if err != nil || !ok || operation == nil {
		t.Fatalf("enqueue = %+v %v %v", operation, ok, err)
	}
	if listedDuringPrepare != 0 {
		t.Fatalf("operação visível durante prepare: %d", listedDuringPrepare)
	}
	operations, err := store.List(0)
	if err != nil || len(operations) != 1 {
		t.Fatalf("após prepare: %+v %v", operations, err)
	}
}

func TestEnqueueIfIdlePrepareError(t *testing.T) {
	store, err := OpenOperationStore(testConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	wantErr := errors.New("prepare falhou")
	operation, ok, err := store.EnqueueIfIdle(ActionDeliveryPoll, "run-1", nil, func() error {
		return wantErr
	})
	if !errors.Is(err, wantErr) || ok || operation != nil {
		t.Fatalf("enqueue = %+v %v %v", operation, ok, err)
	}
	// O lease foi liberado: outro enqueue deve funcionar.
	if _, ok, err := store.EnqueueIfIdle(ActionDeliveryPoll, "run-1", nil, nil); err != nil || !ok {
		t.Fatalf("lease não liberado: ok=%v err=%v", ok, err)
	}
}

func TestEnqueueIfIdleBusyLease(t *testing.T) {
	store, err := OpenOperationStore(testConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := store.AcquireLease("run-1"); err != nil || !ok {
		t.Fatalf("lease: %v %v", ok, err)
	}
	defer store.ReleaseLease("run-1")
	if operation, ok, err := store.EnqueueIfIdle(ActionDeliveryPoll, "run-1", nil, nil); err != nil || ok || operation != nil {
		t.Fatalf("lease ocupado deveria bloquear: %+v %v %v", operation, ok, err)
	}
}

func TestEnqueueIfIdleResumeAllOnlyBlocksDuringEnqueue(t *testing.T) {
	store, err := OpenOperationStore(testConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	parent, err := store.Enqueue(ActionResumeAll, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if operation, ok, err := store.EnqueueIfIdle(ActionDeliveryPoll, "run-1", nil, nil); err != nil || !ok || operation == nil {
		t.Fatalf("resume_all queued não deveria bloquear outra run: %+v %v %v", operation, ok, err)
	}

	claimed, err := store.ClaimNext()
	if err != nil || claimed == nil || claimed.ID != parent.ID {
		t.Fatalf("claim do resume_all = %+v %v", claimed, err)
	}
	if operation, ok, err := store.EnqueueIfIdle(ActionResume, "run-2", nil, nil); err != nil || ok || operation != nil {
		t.Fatalf("lease global deveria bloquear durante o enfileiramento: %+v %v %v", operation, ok, err)
	}
	if err := store.Finish(parent.ID, StatusSucceeded, nil, ""); err != nil {
		t.Fatal(err)
	}
	if operation, ok, err := store.EnqueueIfIdle(ActionDeliveryPoll, "run-2", nil, nil); err != nil || !ok || operation == nil {
		t.Fatalf("após Finish o enqueue deveria voltar a funcionar: %+v %v %v", operation, ok, err)
	}
}

func TestEnqueueIfIdleRejectsOnlyBusyRun(t *testing.T) {
	store, err := OpenOperationStore(testConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	first, err := store.Enqueue(ActionResume, "run-1", nil)
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := store.ClaimNext()
	if err != nil || claimed == nil || claimed.ID != first.ID {
		t.Fatalf("claim = %+v %v", claimed, err)
	}
	if operation, ok, err := store.EnqueueIfIdle(ActionResume, "run-1", nil, nil); err != nil || ok || operation != nil {
		t.Fatalf("run ocupada deveria ser recusada: %+v %v %v", operation, ok, err)
	}
	other, ok, err := store.EnqueueIfIdle(ActionResume, "run-2", nil, nil)
	if err != nil || !ok || other == nil {
		t.Fatalf("outra run deveria ser aceita: %+v %v %v", other, ok, err)
	}
	if err := store.Finish(first.ID, StatusSucceeded, nil, ""); err != nil {
		t.Fatal(err)
	}
}

func TestEnqueueResumeAllChildRequiresGlobalLease(t *testing.T) {
	cfg := testConfig(t)
	store, err := OpenOperationStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.enqueueResumeAllChild("run-1", map[string]any{"auto": true}); !errors.Is(err, errGlobalLeaseRequired) {
		t.Fatalf("sem global: err = %v, esperado errGlobalLeaseRequired", err)
	}

	if ok, err := store.AcquireLease(""); err != nil || !ok {
		t.Fatalf("lease global: %v %v", ok, err)
	}
	child, ok, err := store.enqueueResumeAllChild("run-1", map[string]any{"auto": true, "budget_usd": 5.5})
	if err != nil || !ok || child == nil {
		t.Fatalf("filha = %+v %v %v", child, ok, err)
	}
	if child.Action != ActionResume || child.RunID != "run-1" || child.Status != StatusQueued {
		t.Fatalf("filha inesperada: %+v", child)
	}
	if child.Args["auto"] != true || child.Args["budget_usd"] != 5.5 {
		t.Fatalf("args da filha = %+v", child.Args)
	}
	if second, ok, err := store.enqueueResumeAllChild("run-1", nil); err != nil || ok || second != nil {
		t.Fatalf("segunda filha para a mesma run deveria ser recusada: %+v %v %v", second, ok, err)
	}

	lockPath := filepath.Join(cfg.DataDir(), "control", "locks", "runs", "run-2.lock")
	if err := os.WriteFile(lockPath, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if third, ok, err := store.enqueueResumeAllChild("run-2", nil); err != nil || ok || third != nil {
		t.Fatalf("lease da run já detido deveria recusar: %+v %v %v", third, ok, err)
	}
	if err := os.Remove(lockPath); err != nil {
		t.Fatal(err)
	}

	if next, err := store.ClaimNext(); err != nil || next != nil {
		t.Fatalf("filha não deveria ser claimável com o global ativo: %+v %v", next, err)
	}
	store.ReleaseLease("")
	claimed, err := store.ClaimNext()
	if err != nil || claimed == nil || claimed.ID != child.ID {
		t.Fatalf("filha deveria ser claimada após liberar o global: %+v %v", claimed, err)
	}
	if err := store.Finish(claimed.ID, StatusSucceeded, nil, ""); err != nil {
		t.Fatal(err)
	}
}

func TestEnqueueIfIdleConcurrentAcrossStores(t *testing.T) {
	cfg := testConfig(t)
	first, err := OpenOperationStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	second, err := OpenOperationStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	stores := []*OperationStore{first, second, first, second}
	var wg sync.WaitGroup
	var mu sync.Mutex
	created := 0
	for i := 0; i < 8; i++ {
		store := stores[i%len(stores)]
		wg.Add(1)
		go func() {
			defer wg.Done()
			operation, ok, err := store.EnqueueIfIdle(ActionDeliveryPoll, "run-concurrent", nil, nil)
			if err != nil {
				t.Errorf("enqueue: %v", err)
				return
			}
			if ok && operation != nil {
				mu.Lock()
				created++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if created != 1 {
		t.Fatalf("operações criadas = %d; esperado 1", created)
	}
	operations, err := first.List(0)
	if err != nil || len(operations) != 1 {
		t.Fatalf("lista = %+v %v", operations, err)
	}
}
