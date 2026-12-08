package github

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/donwellus/aiw/internal/netcheck"
)

func TestExecRunner(t *testing.T) {
	dir := t.TempDir()
	script := "#!/bin/sh\necho \"gh-called: $*\"\n"
	if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	out, err := ExecRunner("")(context.Background(), "api", "graphql")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), "gh-called: api graphql") {
		t.Fatalf("stdout = %q", out)
	}

	out, err = ExecRunner("gh")(context.Background(), "pr", "view")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), "gh-called: pr view") {
		t.Fatalf("stdout = %q", out)
	}
}

func TestExecRunnerClassifiesNetworkError(t *testing.T) {
	dir := t.TempDir()
	script := "#!/bin/sh\necho 'error connecting to api.github.com' >&2\nexit 1\n"
	if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	_, err := ExecRunner("gh")(context.Background(), "api", "graphql")
	if err == nil {
		t.Fatal("esperado erro")
	}
	if !netcheck.IsNetwork(err) {
		t.Fatalf("erro deveria ser classificado como rede: %v", err)
	}
	if !strings.Contains(err.Error(), "error connecting to api.github.com") {
		t.Fatalf("erro sem detalhe da saída: %v", err)
	}
}

func TestExecRunnerPermanentError(t *testing.T) {
	dir := t.TempDir()
	script := "#!/bin/sh\necho 'HTTP 401: Bad credentials' >&2\nexit 1\n"
	if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	_, err := ExecRunner("gh")(context.Background(), "api", "repos/o/r")
	if err == nil {
		t.Fatal("esperado erro")
	}
	if netcheck.IsNetwork(err) {
		t.Fatalf("erro permanente não deveria ser de rede: %v", err)
	}
}
