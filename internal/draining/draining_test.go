package draining

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestWriteReadActiveClear(t *testing.T) {
	dir := t.TempDir()
	if Active(dir) {
		t.Fatal("não deveria estar ativo inicialmente")
	}
	state := State{RequestID: "req", PID: 42, RequesterPID: 7, Reason: "stop", RequestedAt: time.Now().UTC()}
	if err := Write(dir, state); err != nil {
		t.Fatal(err)
	}
	if !Active(dir) {
		t.Fatal("deveria estar ativo")
	}
	got, ok := Read(dir)
	if !ok || got.RequestID != "req" || got.PID != 42 || got.Reason != "stop" {
		t.Fatalf("state = %+v ok=%v", got, ok)
	}
	if err := Clear(dir); err != nil {
		t.Fatal(err)
	}
	if Active(dir) {
		t.Fatal("deveria estar inativo após Clear")
	}
	if err := Clear(dir); err != nil {
		t.Fatalf("Clear deveria ser idempotente: %v", err)
	}
}

func TestReadInvalidJSON(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Dir(Path(dir)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(Path(dir), []byte("not-json"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, ok := Read(dir); ok {
		t.Fatal("JSON inválido deveria ser tratado como ausente")
	}
	if !Active(dir) {
		t.Fatal("arquivo inválido ainda existe")
	}
}

func TestLockExclusive(t *testing.T) {
	dir := t.TempDir()
	lock, err := AcquireLock(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := AcquireLock(dir); err == nil {
		t.Fatal("segundo lock deveria falhar")
	}
	lock.Release()
	if _, err := os.Stat(LockPath(dir)); !os.IsNotExist(err) {
		t.Fatalf("lock deveria ter sido removido: %v", err)
	}
	next, err := AcquireLock(dir)
	if err != nil {
		t.Fatalf("lock deveria ser reutilizável: %v", err)
	}
	next.Release()
}

func TestReconcileRemovesDivergentPID(t *testing.T) {
	dir := t.TempDir()
	if err := Write(dir, State{PID: 100}); err != nil {
		t.Fatal(err)
	}
	if err := Reconcile(dir, 200); err != nil {
		t.Fatal(err)
	}
	if Active(dir) {
		t.Fatal("drain de PID divergente deveria ser removido")
	}
	if err := Write(dir, State{PID: 200}); err != nil {
		t.Fatal(err)
	}
	if err := Reconcile(dir, 200); err != nil {
		t.Fatal(err)
	}
	if !Active(dir) {
		t.Fatal("drain do próprio PID deveria ser preservado")
	}
}
