package control

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/state"
)

func writeOperationWithPriority(t *testing.T, store *OperationStore, id, action, runID, status string, priority int, requestedAt time.Time) *Operation {
	t.Helper()
	operation := &Operation{
		ID:          id,
		Action:      action,
		RunID:       runID,
		Status:      status,
		Priority:    priority,
		RequestedAt: requestedAt,
	}
	if err := store.write(operation); err != nil {
		t.Fatal(err)
	}
	return operation
}

func TestEnqueuePersistsPriority(t *testing.T) {
	cfg := testConfig(t)
	store, err := OpenOperationStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	operation, err := store.Enqueue(ActionResume, "run-1", nil, 7)
	if err != nil {
		t.Fatal(err)
	}
	if operation.Priority != 7 {
		t.Fatalf("priority = %d, esperado 7", operation.Priority)
	}
	reopened, err := OpenOperationStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	stored, err := reopened.Get(operation.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Priority != 7 {
		t.Fatalf("priority persistida = %d, esperado 7", stored.Priority)
	}
	data, err := os.ReadFile(filepath.Join(cfg.DataDir(), "control", "operations", operation.ID+".json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"priority": 7`) {
		t.Fatalf("JSON sem priority: %s", data)
	}
	defaultOp, err := store.Enqueue(ActionResume, "run-2", nil)
	if err != nil {
		t.Fatal(err)
	}
	if defaultOp.Priority != 0 {
		t.Fatalf("priority default = %d", defaultOp.Priority)
	}
	data, err = os.ReadFile(filepath.Join(cfg.DataDir(), "control", "operations", defaultOp.ID+".json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), `"priority"`) {
		t.Fatalf("priority 0 deveria ser omitida: %s", data)
	}
}

func TestEnqueueIfIdlePriority(t *testing.T) {
	store := queuedTestStore(t)
	operation, ok, err := store.EnqueueIfIdle(ActionDeliveryPoll, "run-1", nil, nil, 5)
	if err != nil || !ok || operation == nil {
		t.Fatalf("enqueue = %+v %v %v", operation, ok, err)
	}
	if operation.Priority != 5 {
		t.Fatalf("priority = %d, esperado 5", operation.Priority)
	}
	busy, ok, err := store.EnqueueIfIdle(ActionDeliveryPoll, "run-1", nil, nil)
	if err != nil || ok || busy != nil {
		t.Fatalf("busy = %+v %v %v", busy, ok, err)
	}
	if err := store.Finish(operation.ID, StatusSucceeded, nil, ""); err != nil {
		t.Fatal(err)
	}
	// Finish exige a operação claimada; claim antes para finalizar corretamente.
}

func TestClaimNextPriorityDescThenFIFO(t *testing.T) {
	store := queuedTestStore(t)
	base := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	writeOperationWithPriority(t, store, "op-neg", ActionResume, "run-neg", StatusQueued, -1, base)
	writeOperationWithPriority(t, store, "op-zero", ActionResume, "run-zero", StatusQueued, 0, base.Add(time.Minute))
	writeOperationWithPriority(t, store, "op-five-old", ActionResume, "run-five-old", StatusQueued, 5, base.Add(2*time.Minute))
	writeOperationWithPriority(t, store, "op-five-new", ActionResume, "run-five-new", StatusQueued, 5, base.Add(3*time.Minute))
	writeOperationWithPriority(t, store, "op-ten", ActionResume, "run-ten", StatusQueued, 10, base.Add(4*time.Minute))

	want := []string{"op-ten", "op-five-old", "op-five-new", "op-zero", "op-neg"}
	for _, id := range want {
		claimed, err := store.ClaimNext()
		if err != nil || claimed == nil || claimed.ID != id {
			t.Fatalf("claim = %+v %v, esperado %s", claimed, err, id)
		}
		if err := store.Finish(claimed.ID, StatusSucceeded, nil, ""); err != nil {
			t.Fatal(err)
		}
	}
	if next, err := store.ClaimNext(); err != nil || next != nil {
		t.Fatalf("fila deveria estar vazia: %+v %v", next, err)
	}
}

func TestClaimNextPriorityTieBreakByRequestedAtAndID(t *testing.T) {
	store := queuedTestStore(t)
	t1 := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	t2 := t1.Add(time.Minute)
	writeOperationWithPriority(t, store, "op-bbb", ActionResume, "run-bbb", StatusQueued, 0, t1)
	writeOperationWithPriority(t, store, "op-aaa", ActionResume, "run-aaa", StatusQueued, 0, t1)
	writeOperationWithPriority(t, store, "op-early", ActionResume, "run-early", StatusQueued, 0, t1.Add(-time.Minute))
	writeOperationWithPriority(t, store, "op-later", ActionResume, "run-later", StatusQueued, 0, t2)

	want := []string{"op-early", "op-aaa", "op-bbb", "op-later"}
	for _, id := range want {
		claimed, err := store.ClaimNext()
		if err != nil || claimed == nil || claimed.ID != id {
			t.Fatalf("claim = %+v %v, esperado %s", claimed, err, id)
		}
		if err := store.Finish(claimed.ID, StatusSucceeded, nil, ""); err != nil {
			t.Fatal(err)
		}
	}
}

func TestClaimNextSameRunSerializationWithPriority(t *testing.T) {
	store := queuedTestStore(t)
	base := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	writeOperationWithPriority(t, store, "op-low", ActionResume, "run-same", StatusQueued, 0, base)
	writeOperationWithPriority(t, store, "op-high", ActionRefine, "run-same", StatusQueued, 9, base.Add(time.Minute))

	first, err := store.ClaimNext()
	if err != nil || first == nil || first.ID != "op-high" {
		t.Fatalf("primeiro claim = %+v %v, esperado op-high", first, err)
	}
	if next, err := store.ClaimNext(); err != nil || next != nil {
		t.Fatalf("segunda operação da mesma run não deveria ser claimada: %+v %v", next, err)
	}
	if err := store.Finish(first.ID, StatusSucceeded, nil, ""); err != nil {
		t.Fatal(err)
	}
	second, err := store.ClaimNext()
	if err != nil || second == nil || second.ID != "op-low" {
		t.Fatalf("claim após Finish = %+v %v, esperado op-low", second, err)
	}
	if err := store.Finish(second.ID, StatusSucceeded, nil, ""); err != nil {
		t.Fatal(err)
	}
}

func TestListKeepsHistoryOrder(t *testing.T) {
	store := queuedTestStore(t)
	base := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	writeOperationWithPriority(t, store, "op-old-high", ActionResume, "run-old", StatusQueued, 100, base)
	writeOperationWithPriority(t, store, "op-new-low", ActionResume, "run-new", StatusQueued, -100, base.Add(time.Hour))

	listed, err := store.List(0)
	if err != nil {
		t.Fatal(err)
	}
	if len(listed) != 2 || listed[0].ID != "op-new-low" || listed[1].ID != "op-old-high" {
		t.Fatalf("List deveria manter histórico mais recente primeiro: %+v", listed)
	}
}

func TestSetPriorityPromotesQueued(t *testing.T) {
	store := queuedTestStore(t)
	base := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	writeOperationWithPriority(t, store, "op-old", ActionResume, "run-old", StatusQueued, 0, base)
	writeOperationWithPriority(t, store, "op-new", ActionRefine, "run-new", StatusQueued, 0, base.Add(time.Minute))
	original, err := store.Get("op-new")
	if err != nil {
		t.Fatal(err)
	}
	original.Args = map[string]any{"auto": true}
	if err := store.write(original); err != nil {
		t.Fatal(err)
	}

	updated, err := store.SetPriority("op-new", 10)
	if err != nil {
		t.Fatal(err)
	}
	if updated.Priority != 10 || updated.ID != "op-new" || updated.Action != ActionRefine ||
		updated.RunID != "run-new" || updated.Status != StatusQueued ||
		!updated.RequestedAt.Equal(original.RequestedAt) || updated.Args["auto"] != true {
		t.Fatalf("operação atualizada = %+v", updated)
	}
	stored, err := store.Get("op-new")
	if err != nil {
		t.Fatal(err)
	}
	if stored.Priority != 10 || !stored.RequestedAt.Equal(original.RequestedAt) {
		t.Fatalf("persistência = %+v", stored)
	}
	if _, err := os.Stat(store.claimPath("op-new")); !os.IsNotExist(err) {
		t.Fatalf("marker .claim residual: %v", err)
	}
	claimed, err := store.ClaimNext()
	if err != nil || claimed == nil || claimed.ID != "op-new" || claimed.Priority != 10 {
		t.Fatalf("claim = %+v %v, esperado op-new prioridade 10", claimed, err)
	}
}

func TestSetPriorityAcceptsZeroAndNegative(t *testing.T) {
	store := queuedTestStore(t)
	base := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	writeOperationWithPriority(t, store, "op-a", ActionResume, "run-a", StatusQueued, 8, base)
	writeOperationWithPriority(t, store, "op-b", ActionResume, "run-b", StatusQueued, 0, base.Add(time.Minute))

	if _, err := store.SetPriority("op-a", 0); err != nil {
		t.Fatal(err)
	}
	if stored, err := store.Get("op-a"); err != nil || stored.Priority != 0 {
		t.Fatalf("priority 0: %+v %v", stored, err)
	}
	if _, err := store.SetPriority("op-a", -5); err != nil {
		t.Fatal(err)
	}
	if stored, err := store.Get("op-a"); err != nil || stored.Priority != -5 {
		t.Fatalf("priority -5: %+v %v", stored, err)
	}
	claimed, err := store.ClaimNext()
	if err != nil || claimed == nil || claimed.ID != "op-b" {
		t.Fatalf("negativo deveria ficar abaixo de 0: %+v %v", claimed, err)
	}
}

func TestSetPriorityRejectsNonQueued(t *testing.T) {
	store := queuedTestStore(t)
	base := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	writeOperationWithPriority(t, store, "op-running", ActionResume, "run-running", StatusQueued, 1, base)
	if claimed, err := store.ClaimNext(); err != nil || claimed == nil || claimed.ID != "op-running" {
		t.Fatalf("claim: %+v %v", claimed, err)
	}
	writeOperationWithPriority(t, store, "op-succeeded", ActionResume, "run-succeeded", StatusSucceeded, 2, base)
	writeOperationWithPriority(t, store, "op-failed", ActionResume, "run-failed", StatusFailed, 3, base)
	writeOperationWithPriority(t, store, "op-canceled", ActionResume, "run-canceled", StatusCanceled, 4, base)
	writeOperationWithPriority(t, store, "op-weird", ActionResume, "run-weird", "weird", 5, base)

	cases := []string{"op-running", "op-succeeded", "op-failed", "op-canceled", "op-weird", "bad", "op-missing"}
	for _, id := range cases {
		before, beforeErr := store.Get(id)
		if _, err := store.SetPriority(id, 99); err == nil {
			t.Fatalf("SetPriority(%s) deveria falhar", id)
		}
		if beforeErr == nil {
			after, err := store.Get(id)
			if err != nil {
				t.Fatalf("Get(%s): %v", id, err)
			}
			if after.Priority != before.Priority || after.Status != before.Status {
				t.Fatalf("rejeição alterou %s: antes=%+v depois=%+v", id, before, after)
			}
		}
	}
	if _, err := os.Stat(store.claimPath("op-weird")); !os.IsNotExist(err) {
		t.Fatalf("marker residual para operação inválida: %v", err)
	}
}

func TestSetPriorityWhileSameRunHasRunningOperation(t *testing.T) {
	store := queuedTestStore(t)
	base := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	writeOperationWithPriority(t, store, "op-a", ActionResume, "run-1", StatusQueued, 0, base)
	writeOperationWithPriority(t, store, "op-b", ActionResume, "run-1", StatusQueued, 0, base.Add(time.Minute))

	first, err := store.ClaimNext()
	if err != nil || first == nil || first.ID != "op-a" {
		t.Fatalf("claim inicial = %+v %v", first, err)
	}
	updated, err := store.SetPriority("op-b", 8)
	if err != nil {
		t.Fatalf("SetPriority com operação running na mesma run: %v", err)
	}
	if updated.Priority != 8 {
		t.Fatalf("priority = %d", updated.Priority)
	}
	if err := store.Finish(first.ID, StatusSucceeded, nil, ""); err != nil {
		t.Fatal(err)
	}
	second, err := store.ClaimNext()
	if err != nil || second == nil || second.ID != "op-b" || second.Priority != 8 {
		t.Fatalf("segundo claim = %+v %v, esperado op-b prioridade 8", second, err)
	}
}

func TestSetPriorityMarkerConflict(t *testing.T) {
	store := queuedTestStore(t)
	base := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	writeOperationWithPriority(t, store, "op-a", ActionResume, "run-1", StatusQueued, 3, base)
	markedID := "op-marked"
	writeOperationWithPriority(t, store, markedID, ActionResume, "run-2", StatusQueued, 4, base)
	marker := store.claimPath(markedID)
	if err := os.WriteFile(marker, []byte("busy"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := store.SetPriority(markedID, 20); err == nil {
		t.Fatal("conflito de marker deveria retornar erro")
	}
	if stored, err := store.Get(markedID); err != nil || stored.Priority != 4 {
		t.Fatalf("arquivo alterado durante conflito: %+v %v", stored, err)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("marker de terceiro não deveria ser removido: %v", err)
	}
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	updated, err := store.SetPriority(markedID, 20)
	if err != nil || updated.Priority != 20 {
		t.Fatalf("após remover marker = %+v %v", updated, err)
	}
}

func TestSetPriorityConcurrentWithClaimNext(t *testing.T) {
	store := queuedTestStore(t)
	base := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	const count = 20
	originalRequested := map[string]time.Time{}
	for i := 0; i < count; i++ {
		id := fmt.Sprintf("op-%03d", i)
		runID := fmt.Sprintf("run-%03d", i)
		requestedAt := base.Add(time.Duration(i) * time.Second)
		writeOperationWithPriority(t, store, id, ActionResume, runID, StatusQueued, 0, requestedAt)
		originalRequested[id] = requestedAt
	}

	var mu sync.Mutex
	setResults := map[string]error{}
	claimedPriorities := map[string]int{}
	var wg sync.WaitGroup
	start := make(chan struct{})

	for i := 0; i < count; i++ {
		id := fmt.Sprintf("op-%03d", i)
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, err := store.SetPriority(id, 10)
			mu.Lock()
			setResults[id] = err
			mu.Unlock()
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		<-start
		deadline := time.Now().Add(5 * time.Second)
		for {
			operation, err := store.ClaimNext()
			if err != nil {
				t.Errorf("ClaimNext: %v", err)
				return
			}
			if operation == nil {
				mu.Lock()
				drained := len(claimedPriorities) == count
				mu.Unlock()
				if drained {
					return
				}
				if time.Now().After(deadline) {
					t.Errorf("timeout drenando fila")
					return
				}
				time.Sleep(time.Millisecond)
				continue
			}
			mu.Lock()
			if _, dup := claimedPriorities[operation.ID]; dup {
				t.Errorf("operação claimada duas vezes: %s", operation.ID)
			}
			claimedPriorities[operation.ID] = operation.Priority
			mu.Unlock()
			if !operation.RequestedAt.Equal(originalRequested[operation.ID]) {
				t.Errorf("RequestedAt alterado em %s: %v", operation.ID, operation.RequestedAt)
			}
			if operation.Priority != 0 && operation.Priority != 10 {
				t.Errorf("prioridade inesperada em %s: %d", operation.ID, operation.Priority)
			}
			if err := store.Finish(operation.ID, StatusSucceeded, nil, ""); err != nil {
				t.Errorf("Finish(%s): %v", operation.ID, err)
			}
		}
	}()

	close(start)
	wg.Wait()
	if len(claimedPriorities) != count {
		t.Fatalf("claims = %d, esperado %d", len(claimedPriorities), count)
	}
	for id, priority := range claimedPriorities {
		setErr := setResults[id]
		if setErr == nil && priority != 10 {
			t.Fatalf("%s: SetPriority sucesso mas claim viu prioridade %d", id, priority)
		}
		if setErr != nil && priority != 0 {
			t.Fatalf("%s: SetPriority erro %v mas claim viu prioridade %d", id, setErr, priority)
		}
	}
	entries, err := os.ReadDir(store.dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".claim") {
			t.Fatalf("marker residual: %s", entry.Name())
		}
	}
}

func TestSetPriorityConcurrentWithCancel(t *testing.T) {
	store := queuedTestStore(t)
	base := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	for round := 0; round < 25; round++ {
		id := fmt.Sprintf("op-cancel-%02d", round)
		requestedAt := base.Add(time.Duration(round) * time.Minute)
		writeOperationWithPriority(t, store, id, ActionResume, fmt.Sprintf("run-%02d", round), StatusQueued, 0, requestedAt)

		start := make(chan struct{})
		var setErr, cancelErr error
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			_, setErr = store.SetPriority(id, 7)
		}()
		go func() {
			defer wg.Done()
			<-start
			_, cancelErr = store.Cancel(id)
		}()
		close(start)
		wg.Wait()

		stored, err := store.Get(id)
		if err != nil {
			t.Fatalf("operação %s desapareceu: %v", id, err)
		}
		if !stored.RequestedAt.Equal(requestedAt) {
			t.Fatalf("RequestedAt alterado em %s", id)
		}
		if stored.Status != StatusQueued && stored.Status != StatusCanceled {
			t.Fatalf("status inválido em %s: %s (set=%v cancel=%v)", id, stored.Status, setErr, cancelErr)
		}
		if stored.Priority != 0 && stored.Priority != 7 {
			t.Fatalf("prioridade inválida em %s: %d", id, stored.Priority)
		}
		if setErr != nil && cancelErr != nil {
			t.Fatalf("ambos falharam em %s: set=%v cancel=%v", id, setErr, cancelErr)
		}
		// Força o próximo round a usar outro id; remove a operação e marcadores
		// de cancelamento para manter o store limpo.
		_ = os.Remove(store.cancelPath(id))
		_ = os.Remove(store.claimPath(id))
		_ = os.Remove(store.path(id))
	}
}

func TestResumeAllDoesNotPropagatePriorityInControl(t *testing.T) {
	childArgs := resumeAllChildArgs(map[string]any{
		"auto":       true,
		"budget_usd": 5.5,
		"priority":   9,
	})
	if _, ok := childArgs["priority"]; ok {
		t.Fatalf("resumeAllChildArgs copiou priority: %+v", childArgs)
	}
	if childArgs["auto"] != true || childArgs["budget_usd"] != 5.5 {
		t.Fatalf("resumeAllChildArgs = %+v", childArgs)
	}

	executor, ops := newConcurrencyExecutor(t, 1)
	seedResumeCandidates(t, executor,
		state.TaskRecord{Source: "folder", ID: "a", Status: "paused", RunID: "run-a"},
		state.TaskRecord{Source: "folder", ID: "b", Status: "todo", RunID: "run-b"},
	)
	parent, err := ops.Enqueue(ActionResumeAll, "", map[string]any{
		"auto":       true,
		"budget_usd": 5.5,
		"priority":   9,
	})
	if err != nil {
		t.Fatal(err)
	}
	if parent.Priority != 0 {
		t.Fatalf("pai resume_all priority = %d, esperado 0", parent.Priority)
	}
	claimed, err := ops.ClaimNext()
	if err != nil || claimed == nil || claimed.ID != parent.ID {
		t.Fatalf("claim do pai = %+v %v", claimed, err)
	}
	result, err := executor.runResumeAll(context.Background(), claimed)
	if err != nil {
		t.Fatal(err)
	}
	children := childOperations(t, ops, parent.ID)
	if len(children) != 2 {
		t.Fatalf("filhas = %d, esperado 2", len(children))
	}
	for _, child := range children {
		if child.Priority != 0 {
			t.Fatalf("filha %s priority = %d, esperado 0", child.ID, child.Priority)
		}
		if _, ok := child.Args["priority"]; ok {
			t.Fatalf("args da filha %s contém priority: %+v", child.ID, child.Args)
		}
	}
	if err := ops.Finish(parent.ID, StatusSucceeded, result, ""); err != nil {
		t.Fatal(err)
	}
}

func TestQueuedByRunPriorityOrderAndField(t *testing.T) {
	store := queuedTestStore(t)
	base := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	writeOperationWithPriority(t, store, "op-a", ActionResume, "run-a", StatusQueued, 0, base)
	writeOperationWithPriority(t, store, "op-b", ActionMerge, "run-b", StatusQueued, 10, base.Add(time.Minute))

	got := QueuedByRun(store)
	if info := got["run-b"]; info.Position != 1 || info.Priority != 10 {
		t.Fatalf("run-b = %+v", info)
	}
	if info := got["run-a"]; info.Position != 2 || info.Priority != 0 {
		t.Fatalf("run-a = %+v", info)
	}

	writeOperationWithPriority(t, store, "op-parent", ActionResumeAll, "", StatusQueued, 20, base.Add(2*time.Minute))
	got = QueuedByRun(store)
	if info := got["run-b"]; info.Position != 2 {
		t.Fatalf("run-b após operação sem RunID = %+v", info)
	}
	if info := got["run-a"]; info.Position != 3 {
		t.Fatalf("run-a após operação sem RunID = %+v", info)
	}
}

func TestBuildControlSnapshotPriorityOrderAndField(t *testing.T) {
	store := queuedTestStore(t)
	base := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	writeOperationWithPriority(t, store, "op-a", ActionResume, "run-a", StatusQueued, 0, base)
	writeOperationWithPriority(t, store, "op-b", ActionMerge, "run-b", StatusQueued, 5, base.Add(time.Minute))

	snapshot := BuildControlSnapshot(store, true)
	if len(snapshot.RetainedOperations) != 2 {
		t.Fatalf("retained = %+v", snapshot.RetainedOperations)
	}
	if snapshot.RetainedOperations[0].OperationID != "op-b" || snapshot.RetainedOperations[0].Priority != 5 {
		t.Fatalf("primeiro retained = %+v", snapshot.RetainedOperations[0])
	}
	if snapshot.RetainedOperations[1].OperationID != "op-a" || snapshot.RetainedOperations[1].Priority != 0 {
		t.Fatalf("segundo retained = %+v", snapshot.RetainedOperations[1])
	}
	data, err := json.Marshal(snapshot.RetainedOperations[0])
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"priority":5`) {
		t.Fatalf("priority 5 ausente: %s", data)
	}
	data, err = json.Marshal(snapshot.RetainedOperations[1])
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), `"priority"`) {
		t.Fatalf("priority 0 deveria ser omitida: %s", data)
	}
}
