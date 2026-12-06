package cli

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/control"
	"github.com/donwellus/aiw/internal/pipeline"
	"github.com/donwellus/aiw/internal/state"
)

func TestCheckNetworkOnceUnavailableDoesNotFail(t *testing.T) {
	cfg := &config.Config{Root: t.TempDir()}
	store, err := state.Open(cfg.StateDir())
	if err != nil {
		t.Fatal(err)
	}
	ops, err := control.OpenOperationStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	probe := func(ctx context.Context) error { return errors.New("dial tcp: i/o timeout") }
	info := checkNetworkOnce(context.Background(), cfg, probe, store, ops)
	if info.Available {
		t.Fatalf("esperava indisponível: %+v", info)
	}
	if info.LastError == "" || info.Attempts == 0 {
		t.Fatalf("info = %+v", info)
	}
}

func TestCheckNetworkOnceEnqueuesRecovery(t *testing.T) {
	cfg := &config.Config{Root: t.TempDir()}
	store, err := state.Open(cfg.StateDir())
	if err != nil {
		t.Fatal(err)
	}
	ops, err := control.OpenOperationStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	run := &pipeline.RunState{
		ID:     "run-net",
		Status: "waiting_network",
		Stage:  "intake",
		Network: &pipeline.NetworkState{
			Operation:   "engine",
			Attempts:    1,
			LastError:   "error connecting to api.github.com",
			NextRetryAt: now.Add(-time.Minute),
			UpdatedAt:   now,
		},
	}
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	if err := store.Put(state.TaskRecord{Source: "folder", ID: "net", Status: "waiting_network", RunID: run.ID}); err != nil {
		t.Fatal(err)
	}
	probe := func(ctx context.Context) error { return nil }
	info := checkNetworkOnce(context.Background(), cfg, probe, store, ops)
	if !info.Available {
		t.Fatalf("esperava disponível: %+v", info)
	}
	if !ops.HasActive(control.ActionResume, run.ID) {
		t.Fatal("esperava resume enfileirado")
	}
	if _, err := filepath.Glob(filepath.Join(cfg.RunsDir(), run.ID, "events.jsonl")); err != nil {
		t.Fatal(err)
	}
}

func TestCheckNetworkOnceNilProbeIsUnknown(t *testing.T) {
	cfg := &config.Config{Root: t.TempDir()}
	store, err := state.Open(cfg.StateDir())
	if err != nil {
		t.Fatal(err)
	}
	ops, err := control.OpenOperationStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	run := &pipeline.RunState{
		ID:     "run-net-nil",
		Status: "waiting_network",
		Stage:  "intake",
		Network: &pipeline.NetworkState{
			Operation:   "engine",
			Attempts:    1,
			LastError:   "error connecting to api.github.com",
			NextRetryAt: now.Add(-time.Minute),
			UpdatedAt:   now,
		},
	}
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	if err := store.Put(state.TaskRecord{Source: "folder", ID: "net-nil", Status: "waiting_network", RunID: run.ID}); err != nil {
		t.Fatal(err)
	}
	info := checkNetworkOnce(context.Background(), cfg, nil, store, ops)
	if info.Available {
		t.Fatalf("sem probe não pode afirmar rede disponível: %+v", info)
	}
	if info.LastError == "" {
		t.Fatalf("esperava estado desconhecido explícito: %+v", info)
	}
	if ops.HasActive(control.ActionResume, run.ID) {
		t.Fatal("sem probe não deve enfileirar recuperação cegamente")
	}
}

func TestCollectNetworkWaitRespectsEnabled(t *testing.T) {
	off := false
	networkErr := errors.New("dial tcp 1.2.3.4:443: i/o timeout")
	if collectNetworkWait(&config.Config{Network: config.NetworkConfig{Enabled: &off}}, networkErr) {
		t.Fatal("enabled:false não pode tratar coleta como espera de rede")
	}
	cfg := &config.Config{Root: t.TempDir()}
	if !collectNetworkWait(cfg, networkErr) {
		t.Fatal("enabled (default) deveria tratar erro de rede como espera")
	}
	if collectNetworkWait(cfg, errors.New("HTTP 401: Bad credentials")) {
		t.Fatal("erro permanente não pode ser espera de rede")
	}
}

func TestBuildNetworkProbeUsesDefaultRepoForExec(t *testing.T) {
	cfg := &config.Config{
		Root:          t.TempDir(),
		DefaultSource: "folder",
		Sources:       map[string]config.SourceConfig{"folder": {Driver: "folder"}},
		Defaults:      config.Defaults{Engine: "exec"},
		Engines:       map[string]config.EngineConfig{"exec": {Driver: "exec"}},
		Workspace:     config.WorkspaceConfig{DefaultRepo: "demo"},
		Network:       config.NetworkConfig{Timeout: config.Duration(time.Second)},
	}
	probe := buildNetworkProbe(cfg, "folder", "")
	if probe == nil {
		t.Fatal("esperava probe derivado de workspace.default_repo para engine exec")
	}
	if got := buildNetworkProbe(cfg, "folder", t.TempDir()); got == nil {
		t.Fatal("esperava probe com repo explícito")
	}
}

func TestDaemonStatsSnapshotNetwork(t *testing.T) {
	cfg := &config.Config{Root: t.TempDir()}
	store, err := state.Open(cfg.StateDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Put(state.TaskRecord{Source: "folder", ID: "1", Status: "waiting_network", RunID: "run-1"}); err != nil {
		t.Fatal(err)
	}
	stats := newDaemonStats(time.Minute, 1, "folder", cfg.DataDir())
	stats.setNetwork(&control.NetworkHealthInfo{Enabled: true, Available: false, LastError: "i/o timeout"})
	snapshot := stats.snapshot(store)
	if snapshot["network"] == nil {
		t.Fatal("snapshot sem network")
	}
	if snapshot["waiting_network"] != 1 {
		t.Fatalf("waiting_network = %v", snapshot["waiting_network"])
	}
}
