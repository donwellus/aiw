package daemonrestart

import (
	"bytes"
	"encoding/json"
	"os"
	"testing"

	"github.com/donwellus/aiw/internal/config"
)

func TestRestartStateFilesEndWithNewline(t *testing.T) {
	cfg := &config.Config{Root: t.TempDir()}
	state := State{ID: "restart-1", Status: StatusRunning}
	if err := writeStateRaw(cfg, state); err != nil {
		t.Fatal(err)
	}
	for name, path := range map[string]string{
		"state":  StatePath(cfg, state.ID),
		"latest": restartsDir(cfg) + "/latest.json",
	} {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("lendo %s: %v", name, err)
		}
		if !bytes.HasSuffix(data, []byte("\n")) || bytes.HasSuffix(data, []byte("\n\n")) || !json.Valid(data) {
			t.Fatalf("%s inválido/sem newline: %q", name, data)
		}
	}
}
