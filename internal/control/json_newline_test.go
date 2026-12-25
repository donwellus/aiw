package control

import (
	"bytes"
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/config"
)

func assertJSONFileNewline(t *testing.T, name, path string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("lendo %s: %v", name, err)
	}
	if !bytes.HasSuffix(data, []byte("\n")) || bytes.HasSuffix(data, []byte("\n\n")) {
		t.Fatalf("%s sem exatamente um newline final: %q", name, data)
	}
	if !json.Valid(data) {
		t.Fatalf("%s não é JSON válido: %q", name, data)
	}
}

func TestControlJSONWritersEndWithNewline(t *testing.T) {
	cfg := testConfig(t)
	store, err := OpenOperationStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	operation, err := store.Enqueue(ActionResume, "run-json-newline", map[string]any{"auto": true})
	if err != nil {
		t.Fatal(err)
	}
	assertJSONFileNewline(t, "operation", store.path(operation.ID))

	if err := WriteDaemonInfo(cfg, DaemonInfo{
		PID:         123,
		StartedAt:   time.Now().UTC(),
		Interval:    "1m",
		HeartbeatAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	assertJSONFileNewline(t, "daemon.json", DaemonPath(cfg))
}

func TestLeaseMetadataEndsWithNewline(t *testing.T) {
	cfg := &config.Config{Root: t.TempDir()}
	leases, err := newRunLeases(cfg)
	if err != nil {
		t.Fatal(err)
	}
	acquired, err := leases.Acquire("run-lease-newline")
	if err != nil || !acquired {
		t.Fatalf("Acquire: acquired=%v err=%v", acquired, err)
	}
	path, err := leases.path("run-lease-newline")
	if err != nil {
		t.Fatal(err)
	}
	assertJSONFileNewline(t, "lease", path)
}
