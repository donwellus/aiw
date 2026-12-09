package control

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/config"
)

func TestLeaseGlobalAndRunAreMutuallyExclusive(t *testing.T) {
	store, err := OpenOperationStore(testConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := store.AcquireLease(""); err != nil || !ok {
		t.Fatalf("lease global: %v %v", ok, err)
	}
	if ok, err := store.AcquireLease("run-1"); err != nil || ok {
		t.Fatalf("lease por run deveria falhar com global ativo: %v %v", ok, err)
	}
	store.ReleaseLease("")
	if ok, err := store.AcquireLease("run-1"); err != nil || !ok {
		t.Fatalf("lease por run: %v %v", ok, err)
	}
	if ok, err := store.AcquireLease(""); err != nil || ok {
		t.Fatalf("lease global deveria falhar com lease por run ativo: %v %v", ok, err)
	}
	store.ReleaseLease("run-1")
}

func TestLeaseConcurrentGlobalVsRun(t *testing.T) {
	store, err := OpenOperationStore(testConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 200; i++ {
		var wg sync.WaitGroup
		var global, run bool
		wg.Add(2)
		go func() {
			defer wg.Done()
			global, _ = store.AcquireLease("")
		}()
		go func() {
			defer wg.Done()
			run, _ = store.AcquireLease("run-1")
		}()
		wg.Wait()
		if global && run {
			t.Fatalf("iteração %d: lease global e por run adquiridos simultaneamente", i)
		}
		if global {
			store.ReleaseLease("")
		}
		if run {
			store.ReleaseLease("run-1")
		}
	}
}

func TestLeaseOrphanExpires(t *testing.T) {
	cfg := testConfig(t)
	cfg.Defaults.ClaimTTL = config.Duration(50 * time.Millisecond)
	if _, err := OpenOperationStore(cfg); err != nil {
		t.Fatal(err)
	}
	lockPath := filepath.Join(cfg.DataDir(), "control", "locks", "runs", "run-x.lock")
	if err := os.WriteFile(lockPath, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Second)
	if err := os.Chtimes(lockPath, old, old); err != nil {
		t.Fatal(err)
	}
	// Segundo store simula restart: não há entrada em held, então o lease
	// órfão além do TTL deve ser podado ao adquirir.
	store, err := OpenOperationStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := store.AcquireLease("run-x"); err != nil || !ok {
		t.Fatalf("lease órfão deveria ser recuperado: %v %v", ok, err)
	}
}

func TestAcquireRunUnderGlobalRequiresGlobal(t *testing.T) {
	cfg := testConfig(t)
	store, err := OpenOperationStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.leases.acquireRunUnderGlobal("run-1"); !errors.Is(err, errGlobalLeaseRequired) {
		t.Fatalf("sem global: err = %v, esperado errGlobalLeaseRequired", err)
	}
	if ok, err := store.AcquireLease(""); err != nil || !ok {
		t.Fatalf("lease global: %v %v", ok, err)
	}
	if _, err := store.leases.acquireRunUnderGlobal(""); !errors.Is(err, ErrInvalidRunID) {
		t.Fatalf("run vazia: err = %v, esperado ErrInvalidRunID", err)
	}

	other, err := OpenOperationStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := other.leases.acquireRunUnderGlobal("run-1"); !errors.Is(err, errGlobalLeaseRequired) {
		t.Fatalf("outra instância sem global: err = %v", err)
	}

	if ok, err := store.leases.acquireRunUnderGlobal("run-1"); err != nil || !ok {
		t.Fatalf("lease da run sob global: %v %v", ok, err)
	}
	store.ReleaseLease("run-1")
	store.ReleaseLease("")
}

func TestLeaseInvalidRunID(t *testing.T) {
	store, err := OpenOperationStore(testConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, runID := range []string{"../x", "a/b", "."} {
		if _, err := store.AcquireLease(runID); !errors.Is(err, ErrInvalidRunID) {
			t.Fatalf("run_id %q: err = %v, esperado ErrInvalidRunID", runID, err)
		}
	}
	entries, err := os.ReadDir(filepath.Join(store.Dir(), "..", "locks"))
	if err == nil {
		for _, entry := range entries {
			if entry.Name() != "runs" && entry.Name() != "global.lock" {
				t.Fatalf("arquivo inesperado em locks: %s", entry.Name())
			}
		}
	}
}
