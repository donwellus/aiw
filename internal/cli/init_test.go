package cli

import (
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/donwellus/aiw/prompts"
)

func TestInitCreatesPromptsReadme(t *testing.T) {
	t.Run("cria README canônico", func(t *testing.T) {
		root := t.TempDir()
		cmd := NewRoot()
		cmd.SetArgs([]string{"--root", root, "init"})
		cmd.SetOut(io.Discard)
		cmd.SetErr(io.Discard)
		if err := cmd.Execute(); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(root, ".aiw", "prompts", "README.md")
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("README de prompts ausente: %v", err)
		}
		if string(data) != prompts.ReadmeMarkdown {
			t.Fatal("README criado difere de prompts.ReadmeMarkdown")
		}
	})

	t.Run("não sobrescreve sem --force", func(t *testing.T) {
		root := t.TempDir()
		path := filepath.Join(root, ".aiw", "prompts", "README.md")
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("LOCAL-CUSTOM\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		cmd := NewRoot()
		cmd.SetArgs([]string{"--root", root, "init"})
		cmd.SetOut(io.Discard)
		cmd.SetErr(io.Discard)
		if err := cmd.Execute(); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if string(data) != "LOCAL-CUSTOM\n" {
			t.Fatalf("README existente foi sobrescrito: %q", data)
		}
	})

	t.Run("--force sobrescreve", func(t *testing.T) {
		root := t.TempDir()
		path := filepath.Join(root, ".aiw", "prompts", "README.md")
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("LOCAL-CUSTOM\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		cmd := NewRoot()
		cmd.SetArgs([]string{"--root", root, "init", "--force"})
		cmd.SetOut(io.Discard)
		cmd.SetErr(io.Discard)
		if err := cmd.Execute(); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if string(data) != prompts.ReadmeMarkdown {
			t.Fatal("--force deveria reescrever o README canônico")
		}
	})
}
