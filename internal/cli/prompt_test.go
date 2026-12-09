package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/donwellus/aiw/internal/pause"
)

func writePromptTestConfig(t *testing.T, root, codebasePath string) {
	t.Helper()
	yaml := "engines:\n  fake:\n    driver: fake\ndefaults:\n  engine: fake\nsources:\n  folder:\n    driver: folder\n    path: ./tasks\n"
	yaml += "default_source: folder\n"
	if codebasePath != "" {
		yaml += "codebase:\n  path: " + codebasePath + "\n"
	}
	path := filepath.Join(root, ".aiw", "config.yaml")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(yaml), 0o644); err != nil {
		t.Fatal(err)
	}
}

func writeInvalidPrompt(t *testing.T, repo string) string {
	t.Helper()
	dir := filepath.Join(repo, ".aiw", "prompts")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "implement.md")
	if err := os.WriteFile(path, []byte("{{ .NaoExiste }}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestEntrypointsRejectInvalidPrompt(t *testing.T) {
	t.Run("daemon com --repo", func(t *testing.T) {
		root := t.TempDir()
		writePromptTestConfig(t, root, "")
		repo := t.TempDir()
		promptPath := writeInvalidPrompt(t, repo)

		cmd := NewRoot()
		cmd.SetArgs([]string{"--root", root, "daemon", "--repo", repo})
		err := cmd.Execute()
		if err == nil {
			t.Fatal("daemon com prompt inválido deveria falhar")
		}
		if !strings.Contains(err.Error(), promptPath) || !strings.Contains(err.Error(), "NaoExiste") {
			t.Fatalf("erro sem caminho/motivo: %v", err)
		}
	})

	t.Run("work via codebase.path", func(t *testing.T) {
		root := t.TempDir()
		repo := t.TempDir()
		writePromptTestConfig(t, root, repo)
		promptPath := writeInvalidPrompt(t, repo)

		cmd := NewRoot()
		cmd.SetArgs([]string{"--root", root, "work"})
		err := cmd.Execute()
		if err == nil {
			t.Fatal("work com prompt inválido deveria falhar")
		}
		if !strings.Contains(err.Error(), promptPath) || !strings.Contains(err.Error(), "NaoExiste") {
			t.Fatalf("erro sem caminho/motivo: %v", err)
		}
	})

	t.Run("run via codebase.path", func(t *testing.T) {
		root := t.TempDir()
		repo := t.TempDir()
		writePromptTestConfig(t, root, repo)
		promptPath := writeInvalidPrompt(t, repo)

		cmd := NewRoot()
		cmd.SetArgs([]string{"--root", root, "run", "--task", "tasks/001.md"})
		err := cmd.Execute()
		if err == nil {
			t.Fatal("run com prompt inválido deveria falhar")
		}
		if !strings.Contains(err.Error(), promptPath) || !strings.Contains(err.Error(), "NaoExiste") {
			t.Fatalf("erro sem caminho/motivo: %v", err)
		}
	})

	t.Run("run com --repo vence codebase", func(t *testing.T) {
		root := t.TempDir()
		sourceRepo := t.TempDir()
		overrideRepo := t.TempDir()
		writePromptTestConfig(t, root, sourceRepo)
		writeInvalidPrompt(t, sourceRepo)
		overridePath := writeInvalidPrompt(t, overrideRepo)

		cmd := NewRoot()
		cmd.SetArgs([]string{"--root", root, "run", "--repo", overrideRepo, "--task", "tasks/001.md"})
		err := cmd.Execute()
		if err == nil {
			t.Fatal("run com prompt inválido no --repo deveria falhar")
		}
		if !strings.Contains(err.Error(), overridePath) {
			t.Fatalf("erro deveria nomear o --repo (%s): %v", fmt.Sprint(overridePath), err)
		}
	})

	t.Run("resume via codebase.path", func(t *testing.T) {
		root := t.TempDir()
		repo := t.TempDir()
		writePromptTestConfig(t, root, repo)
		promptPath := writeInvalidPrompt(t, repo)

		cmd := NewRoot()
		cmd.SetArgs([]string{"--root", root, "resume", "run-inexistente"})
		err := cmd.Execute()
		if err == nil {
			t.Fatal("resume com prompt inválido deveria falhar")
		}
		if !strings.Contains(err.Error(), promptPath) || !strings.Contains(err.Error(), "NaoExiste") {
			t.Fatalf("erro sem caminho/motivo: %v", err)
		}
		if _, statErr := os.Stat(filepath.Join(root, ".aiw", "state")); !os.IsNotExist(statErr) {
			t.Fatalf("state deveria permanecer inexistente, stat=%v", statErr)
		}
	})

	t.Run("resume --all preserva pausa global", func(t *testing.T) {
		root := t.TempDir()
		repo := t.TempDir()
		writePromptTestConfig(t, root, repo)
		promptPath := writeInvalidPrompt(t, repo)
		dataDir := filepath.Join(root, ".aiw")
		if err := pause.Set(dataDir, "teste"); err != nil {
			t.Fatal(err)
		}

		cmd := NewRoot()
		cmd.SetArgs([]string{"--root", root, "resume", "--all"})
		err := cmd.Execute()
		if err == nil {
			t.Fatal("resume --all com prompt inválido deveria falhar")
		}
		if !strings.Contains(err.Error(), promptPath) || !strings.Contains(err.Error(), "NaoExiste") {
			t.Fatalf("erro sem caminho/motivo: %v", err)
		}
		if !pause.Active(dataDir) {
			t.Fatal("pausa global não deveria ser removida")
		}
		if _, statErr := os.Stat(filepath.Join(root, ".aiw", "state")); !os.IsNotExist(statErr) {
			t.Fatalf("state deveria permanecer inexistente, stat=%v", statErr)
		}
	})

	t.Run("merge via codebase.path", func(t *testing.T) {
		root := t.TempDir()
		repo := t.TempDir()
		writePromptTestConfig(t, root, repo)
		promptPath := writeInvalidPrompt(t, repo)

		cmd := NewRoot()
		cmd.SetArgs([]string{"--root", root, "merge", "run-inexistente"})
		err := cmd.Execute()
		if err == nil {
			t.Fatal("merge com prompt inválido deveria falhar")
		}
		if !strings.Contains(err.Error(), promptPath) || !strings.Contains(err.Error(), "NaoExiste") {
			t.Fatalf("erro sem caminho/motivo: %v", err)
		}
	})

	t.Run("pr adopt via codebase.path", func(t *testing.T) {
		root := t.TempDir()
		repo := t.TempDir()
		writePromptTestConfig(t, root, repo)
		promptPath := writeInvalidPrompt(t, repo)

		cmd := NewRoot()
		cmd.SetArgs([]string{"--root", root, "pr", "adopt", "run-inexistente", "https://github.com/owner/repo/pull/1"})
		err := cmd.Execute()
		if err == nil {
			t.Fatal("pr adopt com prompt inválido deveria falhar")
		}
		if !strings.Contains(err.Error(), promptPath) || !strings.Contains(err.Error(), "NaoExiste") {
			t.Fatalf("erro sem caminho/motivo: %v", err)
		}
	})
}
