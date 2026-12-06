package engine

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/netcheck"
)

func TestExecClassifiesNetworkError(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "engine.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\necho 'error connecting to api.github.com' >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	eng, err := NewExec("net", config.EngineConfig{Driver: "exec", Command: []string{"sh", script}})
	if err != nil {
		t.Fatal(err)
	}
	result, err := eng.Run(context.Background(), Request{Workdir: dir, Prompt: "x", Stage: "intake"})
	if err == nil || !netcheck.IsNetwork(err) {
		t.Fatalf("esperava erro de rede, obtive %v", err)
	}
	if result.Command == "" {
		t.Fatal("result deveria ser preservado")
	}
}

func TestExecPermanentErrorNotNetwork(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "engine.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\necho 'HTTP 401: Bad credentials' >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	eng, err := NewExec("net", config.EngineConfig{Driver: "exec", Command: []string{"sh", script}})
	if err != nil {
		t.Fatal(err)
	}
	_, err = eng.Run(context.Background(), Request{Workdir: dir, Prompt: "x", Stage: "intake"})
	if err == nil || netcheck.IsNetwork(err) {
		t.Fatalf("esperava erro permanente, obtive %v", err)
	}
}
