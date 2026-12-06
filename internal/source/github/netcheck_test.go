package github

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/donwellus/aiw/internal/netcheck"
)

func TestDriverRunClassifiesNetworkError(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "gh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\necho 'could not resolve host: api.github.com' >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	driver := &Driver{ghBin: script}
	stdout, err := driver.run(context.Background(), "issue", "list")
	if err == nil || !netcheck.IsNetwork(err) {
		t.Fatalf("esperava erro de rede, obtive %v", err)
	}
	if stdout == nil {
		t.Fatal("stdout deveria ser preservado")
	}
}

func TestDriverRunPermanentError(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "gh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\necho 'HTTP 401: Bad credentials' >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	driver := &Driver{ghBin: script}
	_, err := driver.run(context.Background(), "issue", "list")
	if err == nil || netcheck.IsNetwork(err) {
		t.Fatalf("esperava erro permanente, obtive %v", err)
	}
}
