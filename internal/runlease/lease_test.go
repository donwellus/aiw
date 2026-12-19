package runlease

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/state"
)

func TestAcquireMatchesControlLeasePathAndSerializes(t *testing.T) {
	cfg := &config.Config{Root: t.TempDir(), Defaults: config.Defaults{ClaimTTL: config.Duration(time.Hour)}}
	guard, ok, err := Acquire(cfg, "run-1", "", "", "")
	if err != nil || !ok {
		t.Fatalf("Acquire: %v %v", ok, err)
	}
	lockPath := filepath.Join(cfg.DataDir(), "control", "locks", "runs", "run-1.lock")
	if _, err := os.Stat(lockPath); err != nil {
		t.Fatalf("lease não está no caminho do OperationStore: %v", err)
	}
	if _, ok, err := Acquire(cfg, "run-1", "", "", ""); err != nil || ok {
		t.Fatalf("segundo Acquire deveria ser recusado: %v %v", ok, err)
	}
	guard.Release()
	second, ok, err := Acquire(cfg, "run-1", "", "", "")
	if err != nil || !ok {
		t.Fatalf("Acquire após release: %v %v", ok, err)
	}
	second.Release()
}

func TestAcquireRespectsGlobalLockAndClaim(t *testing.T) {
	cfg := &config.Config{Root: t.TempDir(), Defaults: config.Defaults{ClaimTTL: config.Duration(time.Hour)}}
	global := filepath.Join(cfg.DataDir(), "control", "locks", "global.lock")
	if err := os.MkdirAll(filepath.Dir(global), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(global, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := Acquire(cfg, "run-1", "", "", ""); err != nil || ok {
		t.Fatalf("lease global deveria bloquear: %v %v", ok, err)
	}
	if err := os.Remove(global); err != nil {
		t.Fatal(err)
	}
	guard, ok, err := Acquire(cfg, "run-2", "folder:T", "folder", "T")
	if err != nil || !ok {
		t.Fatalf("Acquire com claim: %v %v", ok, err)
	}
	guard.Release()
	// claim de tarefa ocupado por outro ator bloqueia mesmo sem lease de controle
	store, err := state.Open(cfg.StateDir())
	if err != nil {
		t.Fatal(err)
	}
	claim, acquired, err := store.ClaimByKey("folder:T", "folder", "T", "run-other", time.Hour)
	if err != nil || !acquired {
		t.Fatalf("claim: %v %v", acquired, err)
	}
	defer func() { _ = claim.Release() }()
	if _, ok, err := Acquire(cfg, "run-2", "folder:T", "folder", "T"); err != nil || ok {
		t.Fatalf("claim ativo deveria bloquear: %v %v", ok, err)
	}
}
