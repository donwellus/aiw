package control

import (
	"fmt"
	"testing"
	"time"
)

func queuedTestStore(t *testing.T) *OperationStore {
	t.Helper()
	store, err := OpenOperationStore(testConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	return store
}

func writeQueuedOperation(t *testing.T, store *OperationStore, id, action, runID, status string, requestedAt time.Time) {
	t.Helper()
	operation := &Operation{
		ID:          id,
		Action:      action,
		RunID:       runID,
		Status:      status,
		RequestedAt: requestedAt,
	}
	if err := store.write(operation); err != nil {
		t.Fatal(err)
	}
}

func TestQueuedByRunEmpty(t *testing.T) {
	if got := QueuedByRun(nil); len(got) != 0 {
		t.Fatalf("QueuedByRun(nil) = %+v", got)
	}
	if got := QueuedByRun(queuedTestStore(t)); len(got) != 0 {
		t.Fatalf("QueuedByRun(store vazio) = %+v", got)
	}
}

func TestQueuedByRunOrderAndFirstPerRun(t *testing.T) {
	store := queuedTestStore(t)
	t1 := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	t2 := t1.Add(time.Minute)
	t3 := t1.Add(2 * time.Minute)
	writeQueuedOperation(t, store, "op-a1", ActionResume, "run-a", StatusQueued, t1)
	writeQueuedOperation(t, store, "op-b1", ActionMerge, "run-b", StatusQueued, t2)
	writeQueuedOperation(t, store, "op-a2", ActionRefine, "run-a", StatusQueued, t3)

	got := QueuedByRun(store)
	if len(got) != 2 {
		t.Fatalf("QueuedByRun = %+v", got)
	}
	if info := got["run-a"]; info.Position != 1 || info.Action != ActionResume || info.OperationID != "op-a1" {
		t.Fatalf("run-a = %+v", info)
	}
	if info := got["run-b"]; info.Position != 2 || info.Action != ActionMerge || info.OperationID != "op-b1" {
		t.Fatalf("run-b = %+v", info)
	}
}

func TestQueuedByRunTieBreakByID(t *testing.T) {
	store := queuedTestStore(t)
	requestedAt := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	writeQueuedOperation(t, store, "op-bbb", ActionMerge, "run-b", StatusQueued, requestedAt)
	writeQueuedOperation(t, store, "op-aaa", ActionResume, "run-a", StatusQueued, requestedAt)

	got := QueuedByRun(store)
	if info := got["run-a"]; info.Position != 1 || info.OperationID != "op-aaa" {
		t.Fatalf("run-a = %+v", info)
	}
	if info := got["run-b"]; info.Position != 2 || info.OperationID != "op-bbb" {
		t.Fatalf("run-b = %+v", info)
	}
}

func TestQueuedByRunSkipsNonQueued(t *testing.T) {
	store := queuedTestStore(t)
	t1 := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	writeQueuedOperation(t, store, "op-running", ActionResume, "run-running", StatusRunning, t1)
	writeQueuedOperation(t, store, "op-queued", ActionRefine, "run-queued", StatusQueued, t1.Add(time.Minute))

	got := QueuedByRun(store)
	if len(got) != 1 {
		t.Fatalf("QueuedByRun = %+v", got)
	}
	if info := got["run-queued"]; info.Position != 1 || info.Action != ActionRefine {
		t.Fatalf("run-queued = %+v", info)
	}
	if _, ok := got["run-running"]; ok {
		t.Fatalf("operação running entrou no mapa: %+v", got)
	}
}

func TestQueuedByRunNineAndTen(t *testing.T) {
	store := queuedTestStore(t)
	base := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	for i := 1; i <= 10; i++ {
		writeQueuedOperation(t, store,
			fmt.Sprintf("op-%03d", i),
			ActionResume,
			fmt.Sprintf("run-%02d", i),
			StatusQueued,
			base.Add(time.Duration(i)*time.Minute),
		)
	}

	got := QueuedByRun(store)
	if info := got["run-09"]; info.Position != 9 {
		t.Fatalf("run-09 = %+v", info)
	}
	if info := got["run-10"]; info.Position != 10 {
		t.Fatalf("run-10 = %+v", info)
	}
}

func TestQueuedByRunEmptyRunIDConsumesPosition(t *testing.T) {
	store := queuedTestStore(t)
	t1 := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	writeQueuedOperation(t, store, "op-parent", ActionResumeAll, "", StatusQueued, t1)
	writeQueuedOperation(t, store, "op-a", ActionResume, "run-a", StatusQueued, t1.Add(time.Minute))

	got := QueuedByRun(store)
	if len(got) != 1 {
		t.Fatalf("QueuedByRun = %+v", got)
	}
	if _, ok := got[""]; ok {
		t.Fatalf("operação sem RunID entrou no mapa: %+v", got)
	}
	if info := got["run-a"]; info.Position != 2 {
		t.Fatalf("run-a = %+v", info)
	}
}
